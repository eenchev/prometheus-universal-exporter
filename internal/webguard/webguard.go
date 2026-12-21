// Package webguard holds the checks that the exporter and the Target
// Allocator make of where a browser's request comes from: whether a page of
// another site made it (CrossSite), and whether the name the browser
// reached the server by can be one that DNS rebinding hands an attacker
// (Hosts).
package webguard

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// A browser states where a request comes from in Sec-Fetch-Site, but only
// to a potentially trustworthy URL: one of https, or of localhost or a
// loopback address. The exporter and the allocator serve plain HTTP, so a
// browser that reaches them at a pod's address, a node's or an intranet
// name sends none, and a check of that header alone lets every page of
// every site through. What a browser sends to any URL is Origin, on every
// request that is not a GET or a HEAD (a form posted from another site
// included) and on every request a script makes to another origin. So when
// Sec-Fetch-Site is missing, Origin decides: a request whose Origin is not
// the server's own is from another site.
//
// The server's own origin is the request's Host, or a host that a reverse
// proxy in front of it names in X-Forwarded-Host, as a proxy that rewrites
// the Host does. A proxy that serves https makes the browser send
// Sec-Fetch-Site, so it is only a proxy of plain HTTP that both rewrites the
// Host and leaves X-Forwarded-Host out whose own pages would be refused.

// CrossSite says whether a browser marked r as made by a page of another
// site, or of another origin of the same site, and says how in why: by its
// Sec-Fetch-Site (cross-site or same-site), or, without one, by an Origin
// that is not the server's. A request without either header (Prometheus,
// curl, a typed address, a link's click over plain HTTP) is not.
func CrossSite(r *http.Request) (why string, cross bool) {
	site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	switch site {
	case "cross-site", "same-site":
		return "Sec-Fetch-Site: " + site, true
	case "same-origin", "none":
		return "", false
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return "", false
	}
	if sameOrigin(origin, r.Host, r.Header.Values("X-Forwarded-Host")) {
		return "", false
	}
	return "Origin: " + shorten(origin), true
}

// sameOrigin says whether origin, an Origin header's value, is host's, the
// request's Host, or one of forwarded's, X-Forwarded-Host values (each may
// list several, comma-separated). The names are compared without letter
// case, and the ports always: an origin is its scheme, name and port, so
// http://pue.example:8081 is not the origin of a request to pue.example. A
// side that gives no port has its scheme's default, 80 for http and 443 for
// https; a Host or an X-Forwarded-Host without one is taken as the
// browser's scheme's default, the port a URL without one reaches.
func sameOrigin(origin, host string, forwarded []string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		// "null", from a sandboxed frame, a file or a data: URL, is no
		// origin of the server's.
		return false
	}
	candidates := []string{host}
	for _, value := range forwarded {
		for part := range strings.SplitSeq(value, ",") {
			candidates = append(candidates, strings.TrimSpace(part))
		}
	}
	defaultPort := map[string]string{"http": "80", "https": "443"}[u.Scheme]
	originHost, originPort := splitHostPort(u.Host)
	if originPort == "" {
		originPort = defaultPort
	}
	for _, candidate := range candidates {
		h, p := splitHostPort(candidate)
		if p == "" {
			p = defaultPort
		}
		if h != "" && strings.EqualFold(h, originHost) && p == originPort {
			return true
		}
	}
	return false
}

// splitHostPort splits a Host header's host and port, the port "" when it
// gives none, the brackets of an IPv6 address taken off.
func splitHostPort(hostport string) (host, port string) {
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		return strings.TrimSuffix(h, "."), p
	}
	return strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(hostport, "["), "]"), "."), ""
}

// shorten keeps what is quoted back of a header to 200 bytes.
func shorten(s string) string {
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}

// DNS rebinding: a page of the attacker's site, attacker.example, whose DNS
// name the attacker then points at the address of a server on the visitor's
// network or machine. The browser takes the page's requests to that server
// for requests to the page's own origin: they are same-origin, so the page
// reads their answers, sends any header, and no Sec-Fetch-Site or Origin
// tells them from the server's own pages. Without a credential that the
// browser holds for the server's real name (the exporter's Basic Auth, the
// allocator's token), the server answers them. What gives them away is the
// Host, the attacker's name.
//
// The attacker needs a name that the visitor's resolver asks the attacker
// about: a name under a public suffix. So Hosts refuses a Host that is such
// a name, unless it is listed. It takes, unlisted, what no attacker can
// answer for: an IP address, localhost and names under it, a name of one
// label (completed by the resolver's search domains), and names under the
// suffixes kept for private networks: local (mDNS, and Kubernetes'
// cluster.local), svc (a Kubernetes Service's short name), internal, lan,
// home, home.arpa, intranet, corp and private (RFC 6762, appendix G, and
// RFC 8375).

// privateSuffixes are the suffixes of names that no attacker on the
// internet answers for.
var privateSuffixes = []string{"localhost", "local", "svc", "internal", "lan", "home", "home.arpa", "intranet", "corp", "private"}

// Hosts is the names a server answers a request by, besides the ones that
// cannot be rebound: the entries of --web.allowed-hosts, each a name or a
// glob of one, *.example.com, which matches the names under example.com.
type Hosts struct {
	names    map[string]bool
	suffixes []string
}

// ParseHosts reads --web.allowed-hosts: names or globs, comma-separated,
// without a scheme, a port or a path.
func ParseHosts(raw string) (*Hosts, error) {
	h := &Hosts{names: map[string]bool{}}
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(entry), "."))
		if entry == "" {
			continue
		}
		name, glob := strings.CutPrefix(entry, "*.")
		if !validName(name) {
			return nil, fmt.Errorf("--web.allowed-hosts entry %q is not a host name or a glob of one such as *.example.com; give the name alone, without a scheme, a port or a path", entry)
		}
		if glob {
			h.suffixes = append(h.suffixes, "."+name)
		} else {
			h.names[name] = true
		}
	}
	return h, nil
}

// validName says whether name is a DNS name: labels of letters, digits,
// hyphens and underscores, separated by dots.
func validName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || strings.ContainsFunc(label, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_'
		}) {
			return false
		}
	}
	return true
}

// ErrRebindable is a Host that Allow refuses.
var ErrRebindable = errors.New("host not allowed")

// Allow says whether a request whose Host is host may be answered by a
// server that holds no credential: nil when host cannot be rebound or is
// listed, an error that says what to do otherwise.
func (h *Hosts) Allow(host string) error {
	name, _ := splitHostPort(host)
	name = strings.ToLower(name)
	if name == "" {
		// HTTP/1.0 without a Host: no browser sends it.
		return nil
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return nil
	}
	if !strings.Contains(name, ".") {
		return nil
	}
	for _, suffix := range privateSuffixes {
		if name == suffix || strings.HasSuffix(name, "."+suffix) {
			return nil
		}
	}
	if h != nil {
		if h.names[name] {
			return nil
		}
		for _, suffix := range h.suffixes {
			if strings.HasSuffix(name, suffix) {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: %s", ErrRebindable, shorten(name))
}
