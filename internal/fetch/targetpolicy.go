package fetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unicode"
	"weak"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// A collector's request.allowed_targets and request.denied_targets say which
// hosts its requests may reach, whoever names the target. A probe's target
// parameter comes from whoever can reach /probe, and a redirect comes from
// the target itself. Each entry is a host name, a glob of one (such as
// *.example.com), an IP address, or a CIDR network (such as 10.0.0.0/8).
//
// A request is refused when its host, or an address it resolves to, is
// denied. When allowed_targets is set, it is also refused unless its host,
// or every address it resolves to, is allowed. Names are checked against the
// host as written, before the request and again on every redirect.
// Addresses are checked where they are known without a second lookup:
//   - A direct connection to the target is checked against the address it
//     was made to. That is the one address that matters, and it also
//     catches a name that resolves differently from one lookup to the next.
//   - Behind a proxy the exporter connects to the proxy, not the target. So
//     it resolves the target's name itself before the request and checks
//     those addresses instead. If the exporter cannot look up a name, the
//     proxy resolves it, as for any client behind a proxy. The exception is
//     when the collector's own lists name addresses or networks, since those
//     rules could then not be enforced.

// TargetRefusedError is a request refused by the collector's
// allowed_targets or denied_targets. The exporter answers it 403.
type TargetRefusedError struct {
	Host   string
	Reason string
}

func (e *TargetRefusedError) Error() string {
	return fmt.Sprintf("target %s refused: %s", e.Host, e.Reason)
}

// ErrTargetRefused matches every TargetRefusedError with errors.Is.
var ErrTargetRefused = errors.New("target refused")

// Is makes every TargetRefusedError match ErrTargetRefused.
func (e *TargetRefusedError) Is(target error) bool { return target == ErrTargetRefused }

// TargetPolicy is a compiled pair of lists, and the addresses refused by
// default.
type TargetPolicy struct {
	AllowNames, denyNames []string
	AllowNets, DenyNets   []netip.Prefix
	// implicitDeny is the cloud metadata addresses the allowed networks do
	// not list: refused whatever the lists say otherwise. implicitDenyNames
	// is the same of their names, metadataNames that allowed_targets does
	// not list as they are written.
	implicitDeny      []netip.Prefix
	implicitDenyNames []string
}

// metadataAddrs are the cloud metadata services, and the agents beside them,
// which hand out the credentials of the machine, the task or the pod the
// exporter runs as: AWS, GCP, Azure, OpenStack and most others answer at
// 169.254.169.254, and over IPv6 AWS also at fd00:ec2::254, GCP at
// fd20:ce::254, Oracle Cloud at fd00:c1::a9fe:a9fe, and OpenStack and Hetzner
// at fe80::a9fe:a9fe; Scaleway answers at 169.254.42.42 and fd00:42::42; AWS's ECS
// gives a task's role at 169.254.170.2, and EKS Pod Identity a pod's at
// 169.254.170.23 and fd00:ec2::23; Alibaba Cloud answers at
// 100.100.100.200. Every collector refuses them unless its allowed_targets
// lists them by address or network, since a probe's target is chosen by
// whoever can reach /probe.
var metadataAddrs = []netip.Prefix{
	netip.MustParsePrefix("169.254.169.254/32"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
	netip.MustParsePrefix("fd20:ce::254/128"),
	netip.MustParsePrefix("fd00:c1::a9fe:a9fe/128"),
	netip.MustParsePrefix("fe80::a9fe:a9fe/128"),
	netip.MustParsePrefix("169.254.42.42/32"),
	netip.MustParsePrefix("fd00:42::42/128"),
	netip.MustParsePrefix("169.254.170.2/32"),
	netip.MustParsePrefix("169.254.170.23/32"),
	netip.MustParsePrefix("fd00:ec2::23/128"),
	netip.MustParsePrefix("100.100.100.200/32"),
}

// metadataNames are the names the cloud metadata services answer at, which
// resolve to metadataAddrs where they run: GCP's metadata.google.internal,
// metadata.goog and metadata, and AWS's instance-data and
// instance-data.ec2.internal. They are refused by name too, unless
// allowed_targets lists the name itself, not a glob that matches it. A
// name is otherwise checked by its addresses only where the exporter looks
// it up, and a proxy that looks a name up itself (request.proxy_resolve:
// proxy) could reach the service under it.
var metadataNames = []string{"metadata.google.internal", "metadata.goog", "metadata", "instance-data", "instance-data.ec2.internal"}

// hostGlob is what an entry that is a name, or a glob of one, is made of. It
// takes what a host a request can reach may be written with, which is more
// than a registered domain: an underscore, and a hyphen first or last.
var hostGlob = regexp.MustCompile(`^[a-z0-9*?_-]([a-z0-9*?_.-]*[a-z0-9*?_-])?$`)

// OutsideASCIIPattern matches a character outside ASCII, which no entry of
// request.allowed_targets or request.denied_targets may hold. It is for the
// configuration's JSON Schema: an entry is written in ASCII, like a host
// (CanonicalHost). The exporter refuses entries that break its other rules.
const OutsideASCIIPattern = `[^\x00-\x7F]`

// CompileTargetPolicy reads the two lists. With both empty the policy still
// refuses the cloud metadata addresses.
func CompileTargetPolicy(allowed, denied []string) (*TargetPolicy, error) {
	return compileTargetPolicy("request.", allowed, denied)
}

// CheckDeniedTargets checks the configuration's own denied_targets, which
// every collector whose target is a host is held to (MergeDeniedTargets).
func CheckDeniedTargets(denied []string) error {
	_, err := compileTargetPolicy("", nil, denied)
	return err
}

// MergeDeniedTargets adds the configuration's denied_targets to the
// collector's own, before it is validated: a collector cannot drop them,
// and its allowed_targets cannot lift them, as denied_targets wins. An
// s3file collector's lists name buckets, not hosts, and are left alone.
func MergeDeniedTargets(c *model.Collector, denied []string) {
	rt := RequestTypes[c.Request.Type]
	if len(denied) == 0 || rt == nil || !rt.Takes("denied_targets") || rt.Name == RequestTypeS3File {
		return
	}
	own := slices.Clone(c.Request.DeniedTargets)
	for _, entry := range denied {
		if !slices.Contains(own, entry) {
			own = append(own, entry)
		}
	}
	c.Request.DeniedTargets = own
}

// compileTargetPolicy is CompileTargetPolicy, the keys its errors name
// after keyPrefix.
func compileTargetPolicy(keyPrefix string, allowed, denied []string) (*TargetPolicy, error) {
	p := &TargetPolicy{}
	for _, list := range []struct {
		key   string
		items []string
		names *[]string
		nets  *[]netip.Prefix
	}{
		{"allowed_targets", allowed, &p.AllowNames, &p.AllowNets},
		{"denied_targets", denied, &p.denyNames, &p.DenyNets},
	} {
		for _, raw := range list.items {
			// An entry is held to the rules of a host (CanonicalHost). An
			// entry with a character outside ASCII would match no host a
			// request is made to. Or, where lower-casing turns the character
			// into a letter (the Kelvin sign into k), it would match a host
			// other than the one written.
			if r, found := outsideASCII(raw); found {
				return nil, fmt.Errorf("%s%s entry %q has %#U, %s", keyPrefix, list.key, raw, r, writtenInASCII)
			}
			entry := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
			entry = strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]")
			switch {
			case entry == "":
				return nil, fmt.Errorf("%s%s has an empty entry", keyPrefix, list.key)
			case strings.Contains(entry, "/"):
				prefix, err := netip.ParsePrefix(entry)
				if err != nil {
					return nil, fmt.Errorf("%s%s entry %q is not a CIDR network such as 10.0.0.0/8: %w", keyPrefix, list.key, raw, err)
				}
				*list.nets = append(*list.nets, prefix.Masked())
			default:
				if addr, err := netip.ParseAddr(entry); err == nil {
					addr = addr.Unmap()
					*list.nets = append(*list.nets, netip.PrefixFrom(addr, addr.BitLen()))
					continue
				}
				if !hostGlob.MatchString(entry) {
					return nil, fmt.Errorf("%s%s entry %q is not a host name, a glob of one such as *.example.com, an IP address or a CIDR network; give the host alone, without a scheme, port or path", keyPrefix, list.key, raw)
				}
				*list.names = append(*list.names, entry)
			}
		}
	}
	for _, metadata := range metadataAddrs {
		if _, listed := matchesAddr(p.AllowNets, metadata.Addr()); !listed {
			p.implicitDeny = append(p.implicitDeny, metadata)
		}
	}
	for _, name := range metadataNames {
		if !slices.Contains(p.AllowNames, name) {
			p.implicitDenyNames = append(p.implicitDenyNames, name)
		}
	}
	return p, nil
}

// targetPolicies are the policies in use, by their lists. It holds them
// weakly: a policy is kept by the configuration in force (followedPolicies)
// and by the connections made under it, and goes with the last of them. So
// neither reloads nor the debug page's edited collectors add up.
var targetPolicies sync.Map // "allowed\x00denied" -> weak.Pointer[TargetPolicy]

// followedPolicies are the policies of the configuration in force, kept so
// that a scrape does not compile its collector's again.
var followedPolicies atomic.Pointer[[]*TargetPolicy]

// followPolicies keeps the policies of collectors, now in force, and no
// longer those of the configuration before.
func followPolicies(collectors []model.Collector) {
	policies := make([]*TargetPolicy, len(collectors))
	for i := range collectors {
		policies[i] = PolicyOf(&collectors[i])
	}
	followedPolicies.Store(&policies)
}

// PolicyOf is the collector's compiled policy: every collector has one,
// since the cloud metadata addresses are refused by default. The lists were
// checked at load, so an error here cannot happen. The same lists always give
// the same policy for as long as anything has it, even to probes that compile
// it at once: the policy is part of the key a connection is shared under, so
// a second one would make a second connection, and a gRPC server a second
// reflection question.
func PolicyOf(c *model.Collector) *TargetPolicy {
	key := strings.Join(c.Request.AllowedTargets, "\x01") + "\x00" + strings.Join(c.Request.DeniedTargets, "\x01")
	kept, found := targetPolicies.Load(key)
	if found {
		if p := kept.(weak.Pointer[TargetPolicy]).Value(); p != nil { //nolint:errcheck,forcetypeassert // the map holds nothing else
			return p
		}
	}
	p, err := CompileTargetPolicy(c.Request.AllowedTargets, c.Request.DeniedTargets)
	if err != nil {
		return nil
	}
	made := weak.Make(p)
	for {
		if found {
			// The one kept is gone, and its entry about to be.
			if targetPolicies.CompareAndSwap(key, kept, made) {
				break
			}
			targetPolicies.CompareAndDelete(key, kept)
		}
		if kept, found = targetPolicies.LoadOrStore(key, made); !found {
			break
		}
		if other := kept.(weak.Pointer[TargetPolicy]).Value(); other != nil { //nolint:errcheck,forcetypeassert // the map holds nothing else
			return other
		}
	}
	runtime.AddCleanup(p, func(key string) { targetPolicies.CompareAndDelete(key, made) }, key)
	return p
}

// validateTargetPolicy checks a collector's lists at load.
func validateTargetPolicy(c *model.Collector) error {
	if _, err := CompileTargetPolicy(c.Request.AllowedTargets, c.Request.DeniedTargets); err != nil {
		return err
	}
	return nil
}

func matchesName(globs []string, host string) (string, bool) {
	for _, glob := range globs {
		if ok, _ := path.Match(glob, host); ok {
			return glob, true
		}
	}
	return "", false
}

// matchesAddr finds the network of nets that addr is in. A zone, as in
// fe80::1%eth0, says which interface reaches the address, not which address
// it is, so it is dropped. netip.Prefix.Contains never matches a zoned
// address, so a zoned address would slip past every rule.
func matchesAddr(nets []netip.Prefix, addr netip.Addr) (netip.Prefix, bool) {
	addr = addr.Unmap().WithZone("")
	for _, prefix := range nets {
		if prefix.Contains(addr) {
			return prefix, true
		}
	}
	return netip.Prefix{}, false
}

// nat64 is the well-known prefix of RFC 6052. An address in it holds an IPv4
// address in its last four bytes, which a NAT64 gateway translates and
// forwards to. On a network with such a gateway, as in a cloud's IPv6-only
// subnet, 64:ff9b::a00:1 reaches 10.0.0.1.
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

// translated is the IPv4 address a NAT64 gateway makes of addr, when addr
// is in the well-known prefix.
func translated(addr netip.Addr) (netip.Addr, bool) {
	addr = addr.Unmap().WithZone("")
	if !nat64.Contains(addr) {
		return netip.Addr{}, false
	}
	b := addr.As16()
	return netip.AddrFrom4([4]byte(b[12:])), true
}

// refusedBy finds the network of nets that refuses addr: one that contains
// addr, or one that contains the IPv4 address a NAT64 gateway would forward
// it to. So a rule against an IPv4 network also holds for the same host
// written in the form the gateway reaches.
func refusedBy(nets []netip.Prefix, addr netip.Addr) (netip.Prefix, bool) {
	if prefix, in := matchesAddr(nets, addr); in {
		return prefix, true
	}
	if v4, ok := translated(addr); ok {
		return matchesAddr(nets, v4)
	}
	return netip.Prefix{}, false
}

// CheckName applies the name rules to host and says whether its name alone
// allows it, so its addresses need not be.
func (p *TargetPolicy) CheckName(host string) (nameAllowed bool, err error) {
	if glob, denied := matchesName(p.denyNames, host); denied {
		return false, &TargetRefusedError{Host: host, Reason: fmt.Sprintf("it matches %q in request.denied_targets", glob)}
	}
	_, allowed := matchesName(p.AllowNames, host)
	return allowed, nil
}

// checkHostName is CheckName for a host a request is about to reach, whose
// name is refused too when it is a cloud metadata service's (metadataNames).
// A dns collector's question and an s3file collector's bucket are names
// nothing connects to, held to CheckName alone.
func (p *TargetPolicy) checkHostName(host string) (bool, error) {
	if slices.Contains(p.implicitDenyNames, host) {
		return false, &TargetRefusedError{Host: host, Reason: "it is a cloud metadata service's name, refused unless request.allowed_targets lists it"}
	}
	return p.CheckName(host)
}

// CheckAddr applies the address rules to one address host resolves to.
func (p *TargetPolicy) CheckAddr(host string, addr netip.Addr, nameAllowed bool) error {
	if prefix, denied := refusedBy(p.DenyNets, addr); denied {
		return &TargetRefusedError{Host: host, Reason: fmt.Sprintf("its address %s is in %s in request.denied_targets", addr.Unmap(), prefix)}
	}
	if _, metadata := refusedBy(p.implicitDeny, addr); metadata {
		return &TargetRefusedError{Host: host, Reason: fmt.Sprintf("its address %s is a cloud metadata service's, refused unless request.allowed_targets lists it", addr.Unmap())}
	}
	if nameAllowed || len(p.AllowNames)+len(p.AllowNets) == 0 {
		return nil
	}
	if _, allowed := matchesAddr(p.AllowNets, addr); !allowed {
		return &TargetRefusedError{Host: host, Reason: fmt.Sprintf("neither it nor its address %s is in request.allowed_targets", addr.Unmap())}
	}
	return nil
}

// NeedsAddrs says whether host's addresses have to be looked at.
func (p *TargetPolicy) NeedsAddrs(nameAllowed bool) bool {
	return len(p.DenyNets)+len(p.implicitDeny) > 0 || (!nameAllowed && len(p.AllowNames)+len(p.AllowNets) > 0)
}

// hasAddressRules says whether the collector's own lists name an address or
// a network. The cloud metadata addresses, refused by default, are not the
// collector's own.
func (p *TargetPolicy) hasAddressRules() bool {
	return len(p.AllowNets)+len(p.DenyNets) > 0
}

// Check applies the policy to host before a request: its name, then, with
// resolve, every address it resolves to. It returns whether the name alone
// allowed it. Without resolve the addresses are left to the connection
// (CheckConnection).
func (p *TargetPolicy) Check(ctx context.Context, host string, resolve bool) (bool, error) {
	return p.CheckHost(ctx, host, resolve, false)
}

// CheckHost is check, and with ownDial the check of a driver that dials by
// itself (checkOwnDial), for which a failed lookup fails.
func (p *TargetPolicy) CheckHost(ctx context.Context, host string, resolve, ownDial bool) (bool, error) {
	host, err := CanonicalHost(host)
	if err != nil {
		return false, err
	}
	nameAllowed, err := p.checkHostName(host)
	if err != nil || !p.NeedsAddrs(nameAllowed) {
		return nameAllowed, err
	}
	// An address written as the target needs no lookup, so it is checked
	// before anything is sent, proxy or not.
	if addr, literal := LiteralAddr(host); literal {
		return nameAllowed, p.CheckAddr(host, addr, nameAllowed)
	}
	if !resolve {
		return nameAllowed, nil
	}
	addrs, err := ResolveHost(ctx, host)
	if err != nil && ownDial {
		return nameAllowed, fmt.Errorf("%s has to be looked up here to hold its addresses to the target lists before the driver, which dials by itself, connects, and the lookup failed: %w", host, err)
	}
	if err != nil {
		return nameAllowed, p.Unresolved(host, nameAllowed, err)
	}
	for _, addr := range addrs {
		if err := p.CheckAddr(host, addr, nameAllowed); err != nil {
			return nameAllowed, err
		}
	}
	return nameAllowed, nil
}

// CheckPinned is Check for a host whose request goes through a proxy that
// is asked for an address rather than the name (request.proxy_resolve:
// exporter, proxypin.go). The name is always looked up here, and a name that
// cannot be is not sent: the proxy would otherwise look it up itself, and
// reach whatever its own resolver says, a metadata service's address
// included. It returns the address the proxy is asked for, one the host was
// found at and checked. An IPv4 one comes first, as a proxy is likelier to
// reach it, and a host written as an address is that address.
func (p *TargetPolicy) CheckPinned(ctx context.Context, host string) (bool, netip.Addr, error) {
	host, err := CanonicalHost(host)
	if err != nil {
		return false, netip.Addr{}, err
	}
	nameAllowed, err := p.checkHostName(host)
	if err != nil {
		return false, netip.Addr{}, err
	}
	addrs := []netip.Addr{}
	if addr, literal := LiteralAddr(host); literal {
		addrs = append(addrs, addr)
	} else if addrs, err = ResolveHost(ctx, host); err == nil && len(addrs) == 0 {
		err = errors.New("no address")
	}
	if err != nil {
		return nameAllowed, netip.Addr{}, fmt.Errorf("the request goes through a proxy, which is asked for the address of %s that the exporter looked up and checked (request.proxy_resolve: exporter), and the lookup failed: %w; with request.proxy_resolve: proxy the proxy looks the name up itself", host, err)
	}
	pin := addrs[0].Unmap()
	for _, addr := range addrs {
		if err := p.CheckAddr(host, addr, nameAllowed); err != nil {
			return nameAllowed, netip.Addr{}, err
		}
		if addr = addr.Unmap(); addr.Is4() && !pin.Is4() {
			pin = addr
		}
	}
	return nameAllowed, pin.WithZone(""), nil
}

// Unresolved decides for a host behind a proxy that looks names up itself
// (request.proxy_resolve: proxy) when the exporter could not look up its
// name itself. That is normal for a host with no outside DNS,
// whose proxy resolves every name it is given. So it fails the request only
// when the collector's own lists name addresses or networks, because those
// rules cannot be applied to an address nobody here knows. Otherwise the
// name rules, already applied, are all there is, and the proxy resolves the
// name. The cloud metadata addresses are then refused by name and by address
// as written, not by what the proxy resolves a name to.
func (p *TargetPolicy) Unresolved(host string, nameAllowed bool, lookupErr error) error {
	if p.hasAddressRules() {
		return fmt.Errorf("the request goes through a proxy, so %s has to be looked up here to hold it to the addresses and networks in request.allowed_targets and denied_targets, or the configuration's denied_targets, and the lookup failed: %w", host, lookupErr)
	}
	if !nameAllowed && len(p.AllowNames) > 0 {
		return &TargetRefusedError{Host: host, Reason: "it is not in request.allowed_targets"}
	}
	return nil
}

// LiteralAddr returns the address that host is when it is written as one,
// which then needs no lookup. That is an IPv4 or IPv6 address as Go parses
// them, or an IPv4 address in an older form that resolvers, curl and proxies
// still accept: one number (2130706433), fewer than four parts (127.1), or
// parts in hexadecimal or octal (0x7f.0.0.1, 0177.0.0.1). Such a form would
// otherwise pass as a name and be turned into the address by its resolver.
func LiteralAddr(host string) (netip.Addr, bool) {
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr, true
	}
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return netip.Addr{}, false
	}
	var value uint64
	for i, part := range parts {
		base, digits := 10, part
		switch {
		case strings.HasPrefix(part, "0x"):
			base, digits = 16, part[2:]
		case len(part) > 1 && part[0] == '0':
			base, digits = 8, part[1:]
		}
		// ParseUint alone would take a sign, and an underscore with base 0.
		if digits == "" || strings.Trim(digits, "0123456789abcdef") != "" {
			return netip.Addr{}, false
		}
		n, err := strconv.ParseUint(digits, base, 32)
		if err != nil {
			return netip.Addr{}, false
		}
		// Every part but the last is one byte; the last fills the rest.
		rest := 8 * (4 - i)
		if i < len(parts)-1 {
			if n > 0xff {
				return netip.Addr{}, false
			}
			value |= n << (rest - 8)
			continue
		}
		if n >= 1<<rest {
			return netip.Addr{}, false
		}
		value |= n
	}
	return netip.AddrFrom4([4]byte{byte(value >> 24), byte(value >> 16), byte(value >> 8), byte(value)}), true
}

// HostResolver gives a host's addresses.
type HostResolver func(ctx context.Context, host string) ([]netip.Addr, error)

// HostLookup is ResolveHost's resolver, the system's (SystemResolveHost)
// unless a test sets another. It is a hook.Var because a check runs in work
// that outlives a test, such as net/http's background dials.
var HostLookup = hook.New[HostResolver](SystemResolveHost)

// ResolveHost is host's addresses: the address itself for an IP literal.
func ResolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	return HostLookup.Get()(ctx, host)
}

// SystemResolveHost is ResolveHost with the system's resolver, whatever a
// test set.
func SystemResolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")); err == nil {
		return []netip.Addr{addr}, nil
	}
	return LookupAddrs(ctx, "ip", host)
}

// PolicyGuard carries a request's policy to the connections it makes: the
// hosts it checked, and whether each one's name allowed it.
type PolicyGuard struct {
	Policy *TargetPolicy
	// proxy is the proxy function of the transport sending the request, so
	// the guard decides what goes through a proxy exactly as the transport
	// does, from the environment as the transport read it.
	proxy func(*http.Request) (*url.URL, error)
	mu    sync.Mutex
	Hosts map[string]bool
	// proxied is set once a host the request checked goes through a proxy,
	// whose own address a connection is then made to.
	proxied bool
	// schemes is the collector's request.allowed_schemes, which a redirect
	// must keep to as the first URL did: an https-only collector does not
	// follow a redirect to http:// and read the answer in plain text.
	schemes []string
	// trusted is the collector's request.redirect_trusted_hosts: the hosts,
	// besides the first URL's own origin, that a redirect may carry the
	// request's headers, credentials and body to. lastHop is what was
	// decided for the last redirect followed (redirecttrust.go).
	trusted []string
	lastHop redirectHop
	// clientCertificate says the request has a TLS client certificate, the
	// collector's or a static target's own, which every TLS connection of
	// the request presents. A redirect over https to an untrusted host is
	// then not followed. targetCertificate says the certificate is the
	// target's, so the refusal can say so.
	clientCertificate bool
	targetCertificate bool
	// Socket says the request goes to the collector's request.unix_socket
	// (unixsocket.go), so no connection is made to an address of the hosts
	// it checks.
	Socket bool
	// pinning says a host reached through a proxy is reached at the address
	// checked here (request.proxy_resolve: exporter), which pins holds for
	// each such host (proxypin.go).
	pinning bool
	pins    map[string]netip.Addr
	// tunnels are the tunnels through a proxy that the request's
	// connections to a host and port are made as (pinnedProxy).
	tunnels map[string]*proxyPin
	// ipFamily is the request's ip_family, "" for none (ipfamily.go). A host
	// reached through a proxy or over the socket is connected to by
	// something that chooses the family itself. Such a host is refused
	// instead of being reached over a family the request did not ask for.
	ipFamily string
	// formPost says the request is a query sent as a form
	// (RequestOverrides.FormPost), which a redirect sends again
	// (repostForm).
	formPost bool
}

// certificateOwner names whose client certificate the request presents.
func (g *PolicyGuard) certificateOwner() string {
	if g.targetCertificate {
		return "static target's"
	}
	return "collector's"
}

// NewPolicyGuard is a guard of the requests of one fetch to the target
// policy p, which a request type's connections are checked by.
func NewPolicyGuard(p *TargetPolicy) *PolicyGuard {
	return &PolicyGuard{Policy: p, Hosts: map[string]bool{}}
}

// PolicyGuardKey is the context key of a fetch's PolicyGuard, which the
// fetch's dialer finds its requests' guard by.
type PolicyGuardKey struct{}

// withTargetPolicy checks the host of u against the collector's policy and
// returns a context whose connections and redirects are checked too. c is
// the collector as the request uses it, with a static target's own tls block
// in place of the collector's (withTargetTLS). So a redirect is judged by
// the client certificate the request actually presents. ownTLS says that
// block is the target's. ipFamily is the request's ip_family, "" for none.
func withTargetPolicy(ctx context.Context, c *model.Collector, u *url.URL, proxy func(*http.Request) (*url.URL, error), ownTLS bool, ipFamily string) (context.Context, error) {
	guard := &PolicyGuard{Policy: PolicyOf(c), proxy: proxy, Hosts: map[string]bool{}, schemes: c.Request.AllowedSchemes, trusted: c.Request.RedirectTrustedHosts, clientCertificate: c.Request.TLS.CertFile != "", targetCertificate: ownTLS, Socket: CollectorPolicy(c).UnixSocket != "", ipFamily: ipFamily, pinning: c.Request.ProxyResolve != model.ProxyResolveProxy}
	if err := guard.Check(ctx, u); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, PolicyGuardKey{}, guard), nil
}

// Check applies the policy to the host of u, which the request is about to
// reach (the first host, or one a redirect names), and remembers it for the
// connections. Its addresses are resolved here only when a proxy is in
// between, and the one the proxy is then asked for kept (pinOf). Otherwise
// the connection checks the address it is made to.
func (g *PolicyGuard) Check(ctx context.Context, u *url.URL) error {
	if g.Policy == nil {
		// The lists were refused at load, so this cannot happen.
		return nil
	}
	host, err := CanonicalHost(u.Hostname())
	if err != nil {
		return err
	}
	proxied := ViaProxy(g.proxy, u)
	if g.ipFamily != "" && (proxied || g.Socket) {
		return fmt.Errorf("request.ip_family is %s, and the request to %s goes through a proxy, which looks the name up and chooses the family it connects over itself; leave ip_family out, or reach the target without a proxy (NO_PROXY, or proxy_url: direct)", g.ipFamily, host)
	}
	var nameAllowed bool
	var pin netip.Addr
	if proxied && g.pinning {
		nameAllowed, pin, err = g.Policy.CheckPinned(ctx, host)
	} else {
		nameAllowed, err = g.Policy.Check(ctx, host, proxied)
	}
	if err != nil {
		return err
	}
	if g.Socket {
		if err := g.Policy.overSocket(host, nameAllowed); err != nil {
			return err
		}
	}
	g.mu.Lock()
	g.Hosts[host] = nameAllowed
	g.proxied = g.proxied || proxied
	if pin.IsValid() {
		if g.pins == nil {
			g.pins = map[string]netip.Addr{}
		}
		g.pins[host] = pin
	}
	g.mu.Unlock()
	return nil
}

// pinOf is the address the proxy is asked for in place of host, the name of
// a URL the guard checked, if it is to be (proxypin.go).
func (g *PolicyGuard) pinOf(host string) (netip.Addr, bool) {
	host, err := CanonicalHost(host)
	if err != nil {
		return netip.Addr{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	pin, ok := g.pins[host]
	return pin, ok
}

// overSocket decides for a host whose request goes to a Unix socket. The
// socket has no address of its own to check: the connection goes to the
// socket, never to what the host's name resolves to, so the name is not
// looked up. The name rules, and the address rules for a host written as an
// address, were already applied (check). What is left is a name that
// allowed_targets does not list by name. Nothing can show it is allowed, so
// it is refused, like a name behind a proxy that cannot be looked up
// (unresolved).
func (p *TargetPolicy) overSocket(host string, nameAllowed bool) error {
	if _, literal := LiteralAddr(host); literal || nameAllowed || len(p.AllowNames)+len(p.AllowNets) == 0 {
		return nil
	}
	return &TargetRefusedError{Host: host, Reason: "it is not in request.allowed_targets by name, and the request goes to request.unix_socket, whose connection has no address to hold to the list"}
}

// CanonicalHost returns host as the policy matches it, which is the name the
// request is made to: lower case and without a trailing dot. A host is an IP
// address or a name. A name may hold only what a name in the DNS, a hosts
// file or a container network can hold: letters, digits, '.', '-' and '_'.
// Within those it is dialed as written, for example an underscore as in
// my_service (a Docker Compose or Kubernetes name), or hyphens where a
// registered domain may not have them. So it is checked as written and not
// held to the rules of an internationalised name.
//
// A host with a character outside ASCII is refused, whatever it would
// convert to, because Go's HTTP client does not send it under one name:
//   - It dials, and names in the TLS handshake and in a proxy's CONNECT, the
//     mapped form (idna.Lookup: "ｏrigin.test", with a fullwidth o, becomes
//     origin.test, and so does "origin。test").
//   - It writes the Host header, an HTTP/2 :authority and the request line a
//     proxy reads in the unmapped form (idna.ToASCII: xn--rigin-qr33a.test,
//     xn--origintest-sh3i).
//
// A verdict on either form would judge a name that part of the request does
// not go to. An allowed name would cover a request that a proxy fetches
// from, or a shared server routes to, a name the lists never allowed. A
// denied one would be reached under a spelling the lists do not catch. Over
// HTTP/2 the two forms never even meet: the connection is stored under one
// and looked up under the other, so nothing is sent and the target is
// dialed again and again. So an internationalised name must be written in
// its ASCII form, starting with xn--, which Go sends everywhere as written
// (wirename_test.go shows all of it).
//
// Any other character refuses the host too. No resolver here would find
// such a name, but behind a proxy the proxy resolves it, and it may read the
// name differently from the policy. This applies above all to '%', which is
// how a URL's host carries an escape ("local%2568ost" parses to the host
// "local%68ost"). A proxy that decodes it once more asks for localhost, a
// name the policy never saw. The same goes for 169.254.169.254 with one
// digit written as an escape.
func CanonicalHost(host string) (string, error) {
	written := host
	inner, opened := strings.CutPrefix(host, "[")
	inner, closed := strings.CutSuffix(inner, "]")
	if opened || closed {
		// Brackets enclose an IPv6 address, both of them or neither.
		if addr, err := netip.ParseAddr(inner); err != nil || !addr.Is6() || !opened || !closed {
			return "", &TargetRefusedError{Host: written, Reason: "it has a bracket: brackets enclose an IPv6 address, as [2001:db8::1]"}
		}
	}
	host = inner
	if r, found := outsideASCII(host); found {
		return "", &TargetRefusedError{Host: host, Reason: fmt.Sprintf("it has %#U, %s", r, writtenInASCII)}
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return strings.ToLower(host), nil
	}
	if i := strings.IndexFunc(host, NotHostCharacter); i >= 0 {
		return "", &TargetRefusedError{Host: host, Reason: fmt.Sprintf("it has %q, a character that no host name or address has: a host is an IP address, or a name of letters, digits, '.', '-' and '_'", host[i:i+1])}
	}
	name := strings.ToLower(strings.TrimSuffix(host, "."))
	if name == "" && written != "" {
		// "." alone names no host; dialed, its empty name is the local
		// one.
		return "", &TargetRefusedError{Host: written, Reason: "it names no host: a host is an IP address, or a name of letters, digits, '.', '-' and '_'"}
	}
	if strings.HasSuffix(name, ".") {
		// Of two final dots or more only one goes, so the name would be
		// judged as neither the one written, which a proxy reads, nor the
		// one without its final dots, which a list names.
		return "", &TargetRefusedError{Host: host, Reason: "it ends in more than one dot: a name ends in one final dot or none"}
	}
	return name, nil
}

// outsideASCII finds the first character of s that is not ASCII; a byte that
// is no UTF-8 is one, and is returned as the replacement character.
func outsideASCII(s string) (rune, bool) {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return r, true
		}
	}
	return 0, false
}

// writtenInASCII is what the refusal of a host, or of an entry of a list of
// hosts, with a character outside ASCII says after naming the character.
const writtenInASCII = "a character outside ASCII: write an internationalised name in its ASCII form, as xn--bcher-kva.example for bücher.example"

// NotHostCharacter says whether r is something no host name is written
// with (CanonicalHost).
func NotHostCharacter(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
		return false
	}
	return true
}

// checkRedirect applies a request's request.allowed_schemes and policy to
// the URL a redirect leads to.
func checkRedirect(ctx context.Context, u *url.URL) error {
	guard, ok := ctx.Value(PolicyGuardKey{}).(*PolicyGuard)
	if !ok {
		return nil
	}
	if err := checkSchemeAllowed(guard.schemes, u.Scheme); err != nil {
		return fmt.Errorf("redirect to %s refused: %w", redact.URL(u, redact.MaskQueryValues), err)
	}
	return guard.Check(ctx, u)
}

// ViaProxy says whether proxy, a transport's proxy function, sends a
// request to u through a proxy.
func ViaProxy(proxy func(*http.Request) (*url.URL, error), u *url.URL) bool {
	if override := ProxyOverride.Get(); override != nil {
		return override(u)
	}
	if proxy == nil {
		return false
	}
	through, err := proxy(&http.Request{URL: u, Header: http.Header{}})
	return err == nil && through != nil
}

// ProxyOverride is set by tests to decide what goes through a proxy
// instead; nil leaves it to the transport's proxy function.
var ProxyOverride = hook.New[func(*url.URL) bool](nil)

// CheckConnection applies a request's policy to the address that a
// connection to dialed, host:port, was made to. A dial to a host the request
// did not check is a dial to a proxy, whose target was already checked by
// name and resolved address. Such a dial when nothing the request checked
// goes through a proxy is refused, since what it reaches was never checked.
func CheckConnection(ctx context.Context, dialed string, conn net.Conn) error {
	guard, ok := ctx.Value(PolicyGuardKey{}).(*PolicyGuard)
	if !ok || guard.Policy == nil {
		return nil
	}
	host, _, err := net.SplitHostPort(dialed)
	if err != nil {
		host = dialed
	}
	host, err = CanonicalHost(host)
	if err != nil {
		return err
	}
	guard.mu.Lock()
	nameAllowed, checked := guard.Hosts[host]
	proxied := guard.proxied
	guard.mu.Unlock()
	if !checked {
		if proxied {
			return nil
		}
		return &TargetRefusedError{Host: host, Reason: "the connection is to a host the request did not check"}
	}
	// A UDP socket, as an ntp request's, is connected to one address too,
	// and only that address's datagrams are read from it.
	var remote net.IP
	switch a := conn.RemoteAddr().(type) {
	case *net.TCPAddr:
		remote = a.IP
	case *net.UDPAddr:
		remote = a.IP
	default:
		return nil
	}
	addr, ok := netip.AddrFromSlice(remote)
	if !ok {
		return nil
	}
	return guard.Policy.CheckAddr(host, addr, nameAllowed)
}

// notUnicast refuses a UDP target at a broadcast or multicast address,
// which a scrape's request would reach every host of a network at.
func notUnicast(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	return &TargetRefusedError{Host: host, Reason: "it is a broadcast or multicast address, which would send the request, and any community or secret in it, to every host of the network; a scrape asks one host"}
}

// PolicyDialer wraps dial so every connection is checked against the policy
// of the request that made it. A connection that could not be made is
// retried under the trip's retry, for a type that retries its connections
// (RetriedDial). A UDP connection to a broadcast or multicast address
// is refused (UDPDialer).
func PolicyDialer(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(ctx context.Context, network, address string) (net.Conn, error) {
	dial = RetriedDial(dial)
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		udp := strings.HasPrefix(network, "udp")
		if err != nil {
			// The one refusal of a UDP connection is of a broadcast address
			// to a socket that may not send to one (UDPDialer).
			if udp && errors.Is(err, syscall.EACCES) {
				return nil, notUnicast(address)
			}
			return nil, err
		}
		if a, ok := conn.RemoteAddr().(*net.UDPAddr); ok && udp && (a.IP.IsMulticast() || a.IP.Equal(net.IPv4bcast)) {
			_ = conn.Close()
			return nil, notUnicast(address)
		}
		if err := CheckConnection(ctx, address, conn); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
}
