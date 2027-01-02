package allocator

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// Instances of the allocator that discover run as peers (--peers). They find
// each other by a DNS name or a list and elect one leader by majority
// (election.go). Only the leader asks the discovery sources. Every
// other instance (a follower) takes what the leader found from its snapshot
// (SnapshotPath) instead of asking the sources itself. So every instance
// expands the same input files with the same discovered targets, and serves
// the same bundles, of the same generations, and the same service discovery
// answers. See "Instances with discovery" in docs/ALLOCATOR.md.

// The paths instances ask each other on, under the API's token.
const (
	// PeerPath answers whether the instance is up, and which process it is.
	PeerPath = "/v1/peer"
	// VotePath takes a request for the instance's vote (election.go).
	VotePath = "/v1/peer/vote"
	// SnapshotPath answers what the instance's discovery sources found.
	SnapshotPath = "/v1/peer/snapshot"
	// instanceIDHeader names the allocator process answering a snapshot
	// request, so a follower can verify the sender on a 304 response too,
	// which has no body.
	instanceIDHeader = "X-Pue-Instance-Id"
)

// The timings of the peers are PeerOptions' CheckInterval, CheckTimeout,
// SnapshotTimeout and FailureThreshold, from --peers.check-interval,
// --peers.check-timeout, --peers.snapshot-timeout and
// --peers.failure-threshold.
//
// Every check interval, an instance resolves its peers, every name at once
// within one check timeout, and asks each at PeerPath within the check
// timeout. The leader, or an instance standing for it, then asks those that
// answered for their votes, within one more. A round therefore takes at most
// two check timeouts, and the leader's three. A follower
// also keeps a fetch of the leader's snapshot open: the leader holds it for
// snapshotWait while the follower holds what the leader does, and answers at
// once when that changes. The answer then has the snapshot timeout. A
// snapshot holds what every source found and may be megabytes, while a check
// is a few bytes. A fetch cut short would leave the follower on its last
// snapshot for as long as the snapshot stays that large. The fetch runs beside the rounds, one at a time
// (snapshotFetch), so a leader that hangs while it writes its snapshot delays
// no check. The follower keeps checking every check interval. As soon as the
// checks say so, it leads or follows another instance, which cancels the fetch.
//
// An instance that answered stays live until FailureThreshold checks in a row
// have failed, so one slow answer does not move the leader. An instance that
// answers that it is shutting down stops being live at once. A follower whose
// snapshot fetches fail as many times in a row says so once, and keeps
// serving the snapshot it fetched last.
const (
	DefaultPeerCheckInterval    = 2 * time.Second
	DefaultPeerCheckTimeout     = time.Second
	DefaultPeerSnapshotTimeout  = 30 * time.Second
	DefaultPeerFailureThreshold = 3
)

// snapshotWait is how long the leader holds a follower's fetch that names
// what the leader holds. It bounds how long a difference that the leader does
// not tell of goes unseen, and how old a snapshot that is up to date looks.
const snapshotWait = 10 * time.Second

// The bounds of the peers' timings. The command line holds the timings to them.
//   - A check interval of at least 500ms keeps the rounds and a follower's
//     snapshot requests from loading the instances and their DNS. Each round
//     is a lookup of every --peers name and a request to every peer.
//   - A check interval of at most 1m keeps a failover (the failure
//     threshold's intervals) within minutes. It also keeps the shutdown delay
//     (an interval plus two check timeouts) under 3m, which the grace period
//     of the chart's allocator pods covers.
//   - A check timeout of at least 100ms gives a check across a cluster's
//     network room to answer. A check timeout below the interval keeps
//     each of a round's two steps, its lookups and its checks, shorter than
//     the wait between rounds.
//   - The failure threshold is from 1, where one failed check moves the
//     leader, to 20, where a leader that stopped answering leads on for 20
//     intervals.
//   - The snapshot timeout is at least the check timeout, since a snapshot is
//     at least as large as a check's answer. It is at most 5m: how long one
//     fetch from a hanging leader keeps a follower from fetching again.
const (
	MinPeerCheckInterval    = 500 * time.Millisecond
	MaxPeerCheckInterval    = time.Minute
	MinPeerCheckTimeout     = 100 * time.Millisecond
	MaxPeerFailureThreshold = 20
	MaxPeerSnapshotTimeout  = 5 * time.Minute
)

// ShutdownDelay is how long an instance among peers keeps serving after
// BeginShutdown, with its PeerPath answering 503, before its server stops.
// It covers one round of every peer: a check that was on its way when the
// shutdown began (a check timeout), the wait for the next round (the check
// interval), and that round's lookups of --peers (a check timeout) before
// it checks again. So each peer sees that it is shutting down, and the next
// instance leads at once.
func (o PeerOptions) ShutdownDelay() time.Duration {
	o = o.withDefaults()
	return o.CheckInterval + 2*o.CheckTimeout
}

// withDefaults is o with each timing left zero at its default.
func (o PeerOptions) withDefaults() PeerOptions {
	if o.CheckInterval == 0 {
		o.CheckInterval = DefaultPeerCheckInterval
	}
	if o.CheckTimeout == 0 {
		o.CheckTimeout = DefaultPeerCheckTimeout
	}
	if o.SnapshotTimeout == 0 {
		o.SnapshotTimeout = DefaultPeerSnapshotTimeout
	}
	if o.FailureThreshold == 0 {
		o.FailureThreshold = DefaultPeerFailureThreshold
	}
	if o.Count == 0 {
		o.Count = len(o.Peers)
	}
	if o.SnapshotWait == 0 {
		o.SnapshotWait = snapshotWait
	}
	return o
}

// maxSnapshotBytes bounds a snapshot's body: what every source found, a
// source's own answer being bounded at maxDiscoveryAnswerBytes, so that
// bound for each of the instance's sources, and for one when it has none.
func (a *Allocator) maxSnapshotBytes() int {
	a.dmu.Lock()
	defer a.dmu.Unlock()
	return max(len(a.sources), 1) * maxDiscoveryAnswerBytes
}

// PeerOptions are the settings of the peers.
type PeerOptions struct {
	// Peers are the instances, each a host:port: a name resolved to all its
	// addresses every CheckInterval, as the chart's headless Service's, or
	// an IP address. ParsePeers reads --peers into them.
	Peers []string
	// Count is how many instances there should be, --peers.count, of which
	// a leader needs a majority (election.go). Left zero, it is the number
	// of Peers, which is right when each is one instance's address.
	Count int
	// Self is this instance's address as its peers reach it. Left zero, the
	// instance finds itself among the addresses it resolved by asking them:
	// the one answering with its own instance is itself.
	Self netip.AddrPort
	// Token gives the bearer token sent to the peers, the instances sharing
	// the API's; nil sends none.
	Token func() (string, error)
	// Resolve looks a peer's host name up; net.DefaultResolver.LookupHost
	// when nil.
	Resolve func(ctx context.Context, host string) ([]string, error)
	// Client asks the peers. When nil, a client with no proxy is used. Each
	// request is bounded through its context by CheckTimeout, or by
	// SnapshotTimeout and the leader's wait for a snapshot. So Client needs
	// no timeout of its own, which would cut a snapshot short.
	Client *http.Client
	// CheckInterval, CheckTimeout, SnapshotTimeout and FailureThreshold are
	// the peers' timings: --peers.check-interval, --peers.check-timeout,
	// --peers.snapshot-timeout and --peers.failure-threshold. Each one left
	// zero takes its default (DefaultPeerCheckInterval, ...). The command line
	// holds them to their bounds (MinPeerCheckInterval, ...).
	CheckInterval    time.Duration
	CheckTimeout     time.Duration
	SnapshotTimeout  time.Duration
	FailureThreshold int
	// SnapshotWait is how long a fetch of the leader's snapshot asks to be
	// held: snapshotWait when 0. A test that runs the rounds by hand makes
	// it negative, for fetches answered at once.
	SnapshotWait time.Duration
	// lease is how long a vote lets its instance lead (voteLease) when not
	// 0: a test that moves its clock by hand between rounds makes it long.
	lease time.Duration
}

// ParsePeers reads --peers: host:port entries, comma-separated, each with
// a host and a decimal port from 1 to 65535.
func ParsePeers(raw string) ([]string, error) {
	var out []string
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if !allocapi.ValidAddress(entry) {
			return nil, fmt.Errorf("--peers entry %q is not a host:port with a port from 1 to 65535, such as pue-allocator.monitoring.svc:9116", entry)
		}
		out = append(out, entry)
	}
	return out, nil
}

// MaxPeerCount bounds --peers.count.
const MaxPeerCount = 1000

// CheckPeerCount checks --peers.count beside the entries of --peers: 0, for
// their number, only when each is an IP address, since a name may have any
// number of addresses, and otherwise no fewer than the entries.
func CheckPeerCount(peers []string, count int) error {
	if count < 0 || count > MaxPeerCount {
		return fmt.Errorf("--peers.count must be from 1 to %d, got %d", MaxPeerCount, count)
	}
	if count > 0 && count < len(peers) {
		return fmt.Errorf("--peers.count is %d, but --peers has %d entries: it is how many instances there are to be, all of them included", count, len(peers))
	}
	if count > 0 {
		return nil
	}
	for _, entry := range peers {
		host, _, _ := net.SplitHostPort(entry)
		if _, err := netip.ParseAddr(host); err != nil {
			return fmt.Errorf("--peers entry %q is a name, which may have any number of addresses: give --peers.count, how many instances there are to be, of which a leader needs a majority", entry)
		}
	}
	return nil
}

// ParseSelf reads --peers.self: an IP address, taking the port of
// listenAddress, or an IP address and a port. A name is refused, since a
// instance is told from its peers by the addresses its peers' names resolve to.
func ParseSelf(raw, listenAddress string) (netip.AddrPort, error) {
	if addr, err := netip.ParseAddr(raw); err == nil {
		_, port, err := net.SplitHostPort(listenAddress)
		n, perr := strconv.ParseUint(port, 10, 16)
		if err != nil || perr != nil || n == 0 {
			return netip.AddrPort{}, fmt.Errorf("--peers.self %q has no port, and --web.listen-address %q has none to take; write the address as ip:port", raw, listenAddress)
		}
		return netip.AddrPortFrom(addr.Unmap(), uint16(n)), nil
	}
	ap, err := netip.ParseAddrPort(raw)
	if err != nil || ap.Port() == 0 {
		return netip.AddrPort{}, fmt.Errorf("--peers.self %q is not an IP address, or an IP address and a port, such as 10.0.3.7 or 10.0.3.7:9116", raw)
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port()), nil
}

// comparePeers orders the instances' addresses. Without a leader, the
// electable instance with the lowest address stands. IPv4 addresses come before IPv6, each
// ordered by its bytes, then by port. The order is total, and every instance
// computes it the same way from the same addresses. So instances that see the
// same live peers agree on who stands.
func comparePeers(a, b netip.AddrPort) int { return a.Compare(b) }

// livePeer is a live peer and its last answer at PeerPath.
type livePeer struct {
	addr   netip.AddrPort
	answer peerAnswer
	// fresh says it answered the last check too.
	fresh bool
	// place is the lowest address it was found at, by which it is ordered.
	place netip.AddrPort
}

// peerState is what an instance knows of one of its peers.
type peerState struct {
	// live says the peer answered and has not failed FailureThreshold
	// checks in a row since; fails counts the checks it failed in a row.
	live  bool
	fails int
	// self says the address is this instance's own.
	self bool
	// sameAs is the address this instance takes the peer by when addr is
	// another address of it, invalid when it is not (markSame).
	sameAs netip.AddrPort
	// answer is the peer's last answer, and checked when it was last
	// checked, whatever the check's outcome; zero for this instance.
	answer  peerAnswer
	checked time.Time
	// answered is when it last answered, and shutting says that it then
	// answered that it is shutting down (noteGonePeers).
	answered time.Time
	shutting bool
	// failures counts every check it failed, and failedAt and failedErr are
	// when and why the last of them did; failedFirst says it had not yet
	// answered this instance then, as one that is starting has not.
	failures    uint64
	failedAt    time.Time
	failedErr   string
	failedFirst bool
}

// checkFailed is why a check of a peer failed, as the status page has it: the
// address asked, which is beside it there, is left out.
func (p *peers) checkFailed(err error) string {
	var request *url.Error
	if errors.As(err, &request) {
		if request.Timeout() {
			return "no answer within " + p.o.CheckTimeout.String()
		}
		err = request.Err
	}
	var dial *net.OpError
	if errors.As(err, &dial) && dial.Op == "dial" {
		// Which system call refused it says nothing more.
		var call *os.SyscallError
		if errors.As(dial.Err, &call) {
			return call.Err.Error()
		}
		return dial.Err.Error()
	}
	return redact.Text(err.Error())
}

// peers runs an instance's part among its peers.
type peers struct {
	a *Allocator
	o PeerOptions
	// resolved are the addresses each entry of o.Peers last resolved to,
	// and resolveErr the failure in force of each whose lookup fails,
	// logged once while it stays the same. Only the round touches them.
	resolved   map[string][]netip.AddrPort
	resolveErr map[string]*fetch.FailureOnce
	// fetch is the snapshot fetch running beside the rounds, or the last
	// one, which has ended; nil before the first. Only the round touches
	// it.
	fetch *snapshotFetch

	mu    sync.Mutex
	known map[netip.AddrPort]*peerState
	// gone are the peers that left known of late, for the status page's
	// diagram alone (gone.go).
	gone map[netip.AddrPort]goneInstance
	// self is this instance's address, invalid until it is known. rounds
	// counts the rounds, and selfMissing says the address was still not
	// known after FailureThreshold of them, which is logged once.
	self        netip.AddrPort
	rounds      int
	selfMissing bool
	// decided says there is a leader; leader is it, invalid when it is this
	// instance and its address is not known. leading says it is this
	// instance, which holds only until its votes run out (leads).
	// hadLeader says there was one at any time since the start.
	decided   bool
	leader    netip.AddrPort
	leading   bool
	hadLeader bool
	election
	// took says the instance has fetched a snapshot. snapshotAt is when it
	// last held what the leader's snapshot holds, after taking it or
	// finding it the same as its own; zero before the first time.
	// snapshotFails counts fetches that failed in a row, and stale says
	// that was logged; differ counts fetches in a row after which the instance
	// still held something else, and differLogged says that was logged.
	took          bool
	snapshotAt    time.Time
	snapshotFails int
	stale         bool
	differ        int
	differLogged  bool
	// retryLeader and retryAt hold the next fetch of a leader whose snapshot
	// fetches fail back until retryAt (fetchFailed).
	retryLeader netip.AddrPort
	retryAt     time.Time
	// What /metrics counts.
	checkFailures, snapshotFailures, leaderChanges uint64
}

// UsePeers makes the allocator an instance among peers. RunPeers then decides
// whether it asks its discovery sources or takes the leader's snapshot. It is
// called before RunPeers and before the API is served. StartDiscovery is not
// called then.
func (a *Allocator) UsePeers(o PeerOptions) {
	if o.Resolve == nil {
		o.Resolve = net.DefaultResolver.LookupHost
	}
	if o.Client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		// The instances reach each other inside their network, never through
		// a proxy the environment names for the discovery sources.
		transport.Proxy = nil
		o.Client = &http.Client{Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if o.Self.IsValid() {
		o.Self = netip.AddrPortFrom(o.Self.Addr().Unmap(), o.Self.Port())
	}
	o = o.withDefaults()
	a.peers = &peers{a: a, o: o, resolved: map[string][]netip.AddrPort{}, resolveErr: map[string]*fetch.FailureOnce{},
		known: map[netip.AddrPort]*peerState{}, gone: map[netip.AddrPort]goneInstance{}, self: o.Self}
	a.peers.startElection()
}

// RunPeers runs the peers' rounds, the first at once and then every
// CheckInterval, until ctx ends or the allocator shuts down, which ends a
// snapshot fetch still running too.
func (a *Allocator) RunPeers(ctx context.Context) {
	defer a.peers.stopFetch()
	// Before the fetch is waited for, so the others can elect the next
	// leader at once.
	defer a.peers.resign()
	a.awaitFirstLeader()
	for {
		a.peers.round(ctx)
		timer := time.NewTimer(a.peers.o.CheckInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-a.stopping:
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// newInstanceID names the allocator's process, so an instance that asks
// its own address knows it is itself.
func newInstanceID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// resolve is the addresses of the peers: every address each entry resolves
// to, an entry whose lookup fails keeping those it resolved to last, and
// this instance's own when it is known.
//
// The names are looked up at once, all within one check timeout, so a round
// takes at most two check timeouts, its lookups' and its checks', however
// many names --peers lists and however many of them are slow to answer or
// fail. A lookup that has not answered when the check timeout is up has
// failed, even with a Resolve that does not heed its context.
func (p *peers) resolve(ctx context.Context) []netip.AddrPort {
	type lookup struct {
		hosts []string
		err   error
	}
	type entry struct {
		name string
		host string
		port uint16
		ip   netip.Addr
		// done gets the lookup's outcome, when the entry is a name.
		done chan lookup
	}
	lookupCtx, cancel := context.WithTimeout(ctx, p.o.CheckTimeout)
	defer cancel()
	entries := make([]entry, 0, len(p.o.Peers))
	for _, name := range p.o.Peers {
		host, portText, _ := net.SplitHostPort(name)
		port, _ := strconv.ParseUint(portText, 10, 16)
		e := entry{name: name, host: host, port: uint16(port)}
		if ip, err := netip.ParseAddr(host); err == nil {
			e.ip = ip.Unmap()
		} else {
			// Buffered, so a lookup that answers late, after the round has
			// given up on it, does not hang.
			e.done = make(chan lookup, 1)
			go func(host string, done chan<- lookup) {
				hosts, err := p.o.Resolve(lookupCtx, host)
				done <- lookup{hosts, err}
			}(host, e.done)
		}
		entries = append(entries, e)
	}

	seen := map[netip.AddrPort]bool{}
	if p.o.Self.IsValid() {
		seen[p.o.Self] = true
	}
	for _, e := range entries {
		var addrs []netip.AddrPort
		if e.done == nil {
			addrs = []netip.AddrPort{netip.AddrPortFrom(e.ip, e.port)}
		} else {
			var r lookup
			select {
			case r = <-e.done:
			case <-lookupCtx.Done():
				// Every lookup had the same time, and has answered by now
				// if it ever does within it.
				select {
				case r = <-e.done:
				default:
					r.err = fmt.Errorf("lookup %s: %w", e.host, lookupCtx.Err())
				}
			}
			addrs = p.noteLookup(e.name, e.port, r.hosts, r.err)
		}
		for _, addr := range addrs {
			seen[addr] = true
		}
	}
	out := make([]netip.AddrPort, 0, len(seen))
	for addr := range seen {
		out = append(out, addr)
	}
	sort.Slice(out, func(i, j int) bool { return comparePeers(out[i], out[j]) < 0 })
	return out
}

// noteLookup notes the outcome of the lookup of the --peers entry name, of
// port: the hosts it resolved to, or err. It returns the entry's addresses,
// those it resolved to last when the lookup failed. Only the round calls it.
func (p *peers) noteLookup(name string, port uint16, hosts []string, err error) []netip.AddrPort {
	if err != nil {
		failure := p.resolveErr[name]
		if failure == nil {
			failure = &fetch.FailureOnce{}
			p.resolveErr[name] = failure
		}
		if failure.New(err) {
			p.a.logger.Warn("the peers' name does not resolve; the addresses it resolved to last stay the peers", "peer", name, "error", err)
		}
		return p.resolved[name]
	}
	if failure := p.resolveErr[name]; failure != nil {
		p.a.logger.Info("the peers' name resolves again", "peer", name)
		delete(p.resolveErr, name)
	}
	var addrs []netip.AddrPort
	for _, h := range hosts {
		if ip, err := netip.ParseAddr(h); err == nil {
			addrs = append(addrs, netip.AddrPortFrom(ip.Unmap(), port))
		}
	}
	p.resolved[name] = addrs
	return addrs
}

// peerAnswer is the answer at PeerPath.
type peerAnswer struct {
	// ID is the instance's process's id (newInstanceID).
	ID string `json:"id"`
	// Discovering says the instance asks its discovery sources itself: it
	// leads, or runs without peers.
	Discovering bool `json:"discovering"`
	// Leading says the instance leads, by the votes of a majority, or runs
	// without peers. It leads before it discovers, while it first takes
	// another instance's snapshot (act).
	Leading bool `json:"leading"`
	// AddressKnown says the instance knows its own address, so it stands by
	// the order of the addresses (stands), or it runs without peers.
	AddressKnown bool `json:"address_known"`
	// Electable says the instance saw a majority of the instances live in
	// its last round, so it could lead, and Waiting that it does not vote
	// yet, having just started (startElection).
	Electable bool `json:"electable"`
	Waiting   bool `json:"waiting"`
	// OTLPIdentity is what the instance's own metrics are sent as over
	// OTLP (model.OTLPConfig.Identity), empty while they are not.
	OTLPIdentity string `json:"otlp_identity,omitempty"`
}

// errShuttingDown is a peer's answer that it is shutting down.
var errShuttingDown = errors.New("the instance is shutting down")

// get asks addr for path, with the token, If-None-Match etag when not "",
// within timeout, reading the body included.
func (p *peers) get(ctx context.Context, addr netip.AddrPort, path, etag string, timeout time.Duration) (*http.Response, error) {
	return p.send(ctx, http.MethodGet, addr, path, etag, nil, timeout)
}

// send is get with method and body.
func (p *peers) send(ctx context.Context, method string, addr netip.AddrPort, path, etag string, body io.Reader, timeout time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	req, err := http.NewRequestWithContext(ctx, method, "http://"+addr.String()+path, body)
	if err != nil {
		cancel()
		return nil, err
	}
	if p.o.Token != nil {
		token, err := p.o.Token()
		if err != nil {
			cancel()
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", `"`+etag+`"`)
	}
	resp, err := p.o.Client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// cancelBody ends a request's context once its body is closed.
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error {
	err := b.ReadCloser.Close()
	b.cancel()
	return err
}

// check asks addr whether it is up, and reports its answer.
func (p *peers) check(ctx context.Context, addr netip.AddrPort) (peerAnswer, error) {
	resp, err := p.get(ctx, addr, PeerPath, "", p.o.CheckTimeout)
	if err != nil {
		return peerAnswer{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return peerAnswer{}, err
	}
	switch {
	case resp.StatusCode == http.StatusServiceUnavailable:
		return peerAnswer{}, errShuttingDown
	case resp.StatusCode != http.StatusOK:
		return peerAnswer{}, fmt.Errorf("%s answered %s: %s", PeerPath, resp.Status, fetch.BrokerSaid(strings.TrimSpace(string(body))))
	}
	var answer peerAnswer
	if err := json.Unmarshal(body, &answer); err != nil || answer.ID == "" {
		return peerAnswer{}, fmt.Errorf("%s answered no instance ID", PeerPath)
	}
	return answer, nil
}

// round resolves the peers, checks each, chooses the leader and, as a
// follower, takes the leader's snapshot; as the leader it asks its
// discovery sources. With no leader it does neither.
func (p *peers) round(ctx context.Context) {
	addrs := p.resolve(ctx)
	p.mu.Lock()
	self := p.self
	p.mu.Unlock()

	type result struct {
		answer peerAnswer
		err    error
	}
	results := make([]result, len(addrs))
	var wg sync.WaitGroup
	for i, addr := range addrs {
		if addr == self {
			continue
		}
		wg.Go(func() {
			answer, err := p.check(ctx, addr)
			results[i] = result{answer, err}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}

	now := p.a.clock.Now()
	p.mu.Lock()
	known := make(map[netip.AddrPort]*peerState, len(addrs))
	for i, addr := range addrs {
		st := p.known[addr]
		if st == nil {
			st = &peerState{}
		}
		known[addr] = st
		r := results[i]
		if addr != self {
			st.checked = now
		}
		switch {
		case addr == self || r.answer.ID == p.a.id:
			st.self, st.live, st.fails = true, false, 0
			if !p.self.IsValid() {
				p.self, self = addr, addr
			}
		case r.err == nil:
			if !st.live && st.fails >= p.o.FailureThreshold {
				p.a.logger.Info("an allocator instance answers again", "peer", addr.String())
			}
			st.live, st.fails, st.answer = true, 0, r.answer
			st.answered, st.shutting = now, false
		default:
			st.fails++
			p.checkFailures++
			st.failures++
			st.failedAt, st.failedErr, st.failedFirst = now, p.checkFailed(r.err), st.answer.ID == ""
			if errors.Is(r.err, errShuttingDown) {
				st.fails = max(st.fails, p.o.FailureThreshold)
				st.shutting, st.answered = true, now
			}
			if st.live && st.fails >= p.o.FailureThreshold {
				st.live = false
				p.a.logger.Warn("an allocator instance stopped answering; it is no longer among the live instances", "peer", addr.String(), "error", r.err)
			}
		}
	}
	places := markSame(known, self)
	p.noteGonePeers(known, now)
	p.known = known
	p.rounds++
	if !self.IsValid() && p.rounds >= p.o.FailureThreshold && !p.selfMissing {
		p.selfMissing = true
		p.a.logger.Error("no address of --peers answers as this instance, so it cannot place itself among its peers: list every instance in --peers, this one included, or give --peers.self; meanwhile it stands for leader only when no instance that knows its address can", "peers", strings.Join(p.o.Peers, ","))
	}

	var others []livePeer
	for _, addr := range addrs {
		if st := known[addr]; st.live && !st.self && !st.sameAs.IsValid() {
			others = append(others, livePeer{addr, st.answer, st.fails == 0, places[addr]})
		}
	}
	wasDecided, wasLeading, wasLeader := p.decided, p.leading, p.leader
	p.mu.Unlock()

	leader, leading, decided := p.elect(ctx, self, places[self], others)
	if ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	if leading && !p.leads(p.a.clock.Now()) {
		// The votes ran out, or the shutdown began, since.
		leading, decided = false, false
	}
	// Leading, an instance whose own address became known has not changed
	// leader. Nor has a leader taken by another of its addresses.
	changed := decided != wasDecided || leading != wasLeading || (decided && !leading && !p.sameInstance(leader, wasLeader))
	if changed && p.decided {
		p.leaderChanges++
	}
	p.decided, p.leader, p.leading = decided, leader, leading
	leaderID := p.leaderIDOf(leader, decided, leading)
	first := decided && !p.hadLeader
	p.hadLeader = p.hadLeader || decided
	live, quorum := 1+len(others), p.quorum
	p.mu.Unlock()
	p.watchLease()

	if first {
		p.a.firstLeaderFound()
	}
	if changed || p.quorumNews(decided, live, quorum) {
		p.logLeader(self, leader, leading, decided, live, quorum)
	}
	if !decided {
		// Nobody leads: what the sources found last stays in force.
		p.stopFetch()
		p.a.setDiscovering(false)
		return
	}
	p.act(ctx, leader, leaderID, leading, !wasLeading, others)
}

// leaderIDOf returns the process id of the leader when following it.
// Called under mu.
func (p *peers) leaderIDOf(leader netip.AddrPort, decided, leading bool) string {
	if !decided || leading {
		return ""
	}
	if st := p.known[leader]; st != nil {
		return st.answer.ID
	}
	return ""
}

// markSame finds the addresses in known that are of one instance, as those of
// a name with both an IPv4 and an IPv6 address are: they answered with the
// same process id, or are this instance's own. It is counted and asked once,
// at one of them, the one that answers, or else the lowest, and this instance
// is at self. The others get that address in sameAs. It returns the lowest
// address of each instance by the one it is taken by, so that all the
// instances order them alike. Called under mu.
func markSame(known map[netip.AddrPort]*peerState, self netip.AddrPort) map[netip.AddrPort]netip.AddrPort {
	places := make(map[netip.AddrPort]netip.AddrPort, len(known))
	taken := map[string]netip.AddrPort{}
	addrs := slices.SortedFunc(maps.Keys(known), comparePeers)
	better := func(x, y *peerState) bool {
		if x.live != y.live {
			return x.live
		}
		return x.fails == 0 && y.fails != 0
	}
	for _, addr := range addrs {
		st := known[addr]
		st.sameAs = netip.AddrPort{}
		if st.self || st.answer.ID == "" {
			continue
		}
		if at, ok := taken[st.answer.ID]; !ok || better(st, known[at]) {
			taken[st.answer.ID] = addr
		}
	}
	for _, addr := range addrs {
		st, at := known[addr], addr
		switch {
		case st.self:
			at = self
		case st.answer.ID != "":
			at = taken[st.answer.ID]
		}
		if at != addr {
			st.sameAs = at
		}
		if _, ok := places[at]; !ok {
			places[at] = addr
		}
	}
	return places
}

// sameInstance reports whether the addresses x and y are of one instance.
// Called under mu.
func (p *peers) sameInstance(x, y netip.AddrPort) bool {
	a, b := p.known[x], p.known[y]
	return x == y || (a != nil && b != nil && (a.sameAs == y || b.sameAs == x || (a.sameAs.IsValid() && a.sameAs == b.sameAs)))
}

// logLeader logs who leads after a round that changed it, or why nobody does.
func (p *peers) logLeader(self, leader netip.AddrPort, leading, decided bool, live, quorum int) {
	switch {
	case leading:
		p.a.logger.Info("this allocator instance leads: it asks the discovery sources, and the other instances take what it finds", "self", addrText(self), "live_peers", live-1)
	case !decided && live < quorum:
		p.a.logger.Warn("no allocator instance leads: fewer are live than the majority a leader needs, so none asks the discovery sources, and this instance keeps the discovered targets it has", "live", live, "needed", quorum)
	case !decided:
		p.a.logger.Info("no allocator instance leads for the moment; the instances elect one", "live", live, "needed", quorum)
	default:
		p.a.logger.Info("this allocator instance follows: it takes the discovered targets of the leader in place of asking the discovery sources", "leader", leader.String(), "self", addrText(self))
	}
}

// act does what the round decided: leading, it asks its discovery sources,
// after taking its live peers' snapshots first when it comes to lead (comes)
// without targets of every source; following, it takes the leader's snapshot.
func (p *peers) act(ctx context.Context, leader netip.AddrPort, leaderID string, leading, comes bool, others []livePeer) {
	if leading {
		if comes && !p.a.holdsEverySource() {
			// An instance that leads before it ever followed (as one that
			// starts just when the leader goes may) starts from what the
			// other instances have. So its discovered targets do not leave
			// the bundles until its sources first answer. It asks its
			// sources once the fetches end, whether it took a snapshot or
			// not. One that does not answer the checks is not asked.
			var from []snapshotPeer
			for _, o := range others {
				if o.fresh {
					from = append(from, snapshotPeer{addr: o.addr, id: o.answer.ID})
				}
			}
			if len(from) > 0 {
				p.stopFetch()
				p.startSeed(ctx, from)
				return
			}
		}
		if f := p.fetch; f != nil && f.seed && f.running() {
			return
		}
		p.stopFetch()
		p.a.setDiscovering(true)
		return
	}
	if f := p.fetch; f != nil && !f.seed && f.addr == leader && f.id == leaderID && f.running() {
		// One fetch at a time: the leader's snapshot is still on its way.
		p.a.setDiscovering(false)
		return
	}
	if p.backingOff(leader) {
		// The leader's last fetches failed: the next waits (fetchFailed).
		p.a.setDiscovering(false)
		return
	}
	p.stopFetch()
	p.a.setDiscovering(false)
	p.startFetch(ctx, leader, leaderID)
}

// snapshotPeer is a peer whose snapshot is fetched, and the process id it
// answered with at PeerPath.
type snapshotPeer struct {
	addr netip.AddrPort
	id   string
}

// snapshotFetch is a fetch of a peer's snapshot. It runs beside the rounds,
// so a peer that is slow to write it, or hangs, delays no check. seed says
// it is the fetches of an instance coming to lead (startSeed), which asks its
// sources once they end; addr and id are not set then.
type snapshotFetch struct {
	addr   netip.AddrPort
	id     string
	seed   bool
	cancel context.CancelFunc
	done   chan struct{}
}

func (f *snapshotFetch) running() bool {
	select {
	case <-f.done:
		return false
	default:
		return true
	}
}

// stopFetch cancels the fetch running, if one is, and waits for it to end,
// so what it fetched from an instance that no longer leads is never put in
// force after the round moves on. A fetch cancelled ends at once.
func (p *peers) stopFetch() {
	if f := p.fetch; f != nil {
		f.cancel()
		<-f.done
	}
}

// startFetch fetches addr's snapshot beside the rounds. A follower's fetch
// is held by the leader until its snapshot changes, and goes on asking for as
// long as it does not. Once it brought a snapshot, the next round starts the
// next one. So a change reaches a follower at once, and changes that follow
// one another closely send it a snapshot at most every check interval.
func (p *peers) startFetch(ctx context.Context, addr netip.AddrPort, id string) {
	p.runFetch(ctx, &snapshotFetch{addr: addr, id: id}, func(ctx context.Context) {
		wait := max(p.o.SnapshotWait, 0)
		agreed, held, err := p.fetchSnapshot(ctx, addr, id, wait)
		for err == nil && held && ctx.Err() == nil {
			p.fetched(addr, agreed)
			agreed, held, err = p.fetchSnapshot(ctx, addr, id, wait)
		}
		switch {
		case ctx.Err() != nil:
			// Cancelled: the instance no longer follows addr, or shuts down.
		case errors.Is(err, errHoldsOther):
			// The next round's fetch names what it holds now.
		case err == nil:
			p.fetched(addr, agreed)
		default:
			p.fetchFailed(addr, err)
		}
	})
}

// startSeed fetches the snapshots of the instances at from beside the rounds,
// one after another until this instance holds targets of every source: one
// that has just started too has none. No fetch begins once the snapshot
// timeout has passed. This instance, coming to lead, then asks its sources.
func (p *peers) startSeed(ctx context.Context, from []snapshotPeer) {
	p.runFetch(ctx, &snapshotFetch{seed: true}, func(ctx context.Context) {
		began := time.Now()
		for _, peer := range from {
			if ctx.Err() != nil || p.a.holdsEverySource() || time.Since(began) >= p.o.SnapshotTimeout {
				break
			}
			// A failure leaves the new leader to the others, and to its
			// sources.
			_, _, _ = p.fetchSnapshot(ctx, peer.addr, peer.id, 0)
		}
		if ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		leading := p.leads(p.a.clock.Now())
		p.mu.Unlock()
		if leading {
			p.a.setDiscovering(true)
		}
	})
}

// runFetch runs fetch beside the rounds as f, the fetch running.
func (p *peers) runFetch(ctx context.Context, f *snapshotFetch, fetch func(context.Context)) {
	ctx, cancel := context.WithCancel(ctx)
	f.cancel, f.done = cancel, make(chan struct{})
	p.fetch = f
	go func() {
		defer close(f.done)
		defer cancel()
		fetch(ctx)
	}()
}

// maxSnapshotBackoff bounds the wait before the next fetch of a leader's
// snapshot after fetches of it failed (fetchFailed).
const maxSnapshotBackoff = 30 * time.Second

// fetchFailed notes a failed fetch of the leader addr's snapshot. The next
// fetch of it waits a check interval after the first failure in a row, and
// twice as long after each next one, up to maxSnapshotBackoff (or the check
// interval, when that is longer). A snapshot may be megabytes: one that
// cannot be had (larger than this instance takes, cut short by the snapshot
// timeout, or refused) would otherwise be asked for, and sent again, at
// every check interval. The checks go on every interval meanwhile, and a
// change of leader fetches the new leader's at once.
func (p *peers) fetchFailed(addr netip.AddrPort, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.snapshotFails++
	p.snapshotFailures++
	backoff := p.o.CheckInterval << min(p.snapshotFails-1, 8)
	backoff = min(backoff, max(maxSnapshotBackoff, p.o.CheckInterval))
	p.retryLeader, p.retryAt = addr, p.a.clock.Now().Add(backoff)
	if p.snapshotFails >= p.o.FailureThreshold && !p.stale {
		p.stale = true
		since := "never"
		if !p.snapshotAt.IsZero() {
			since = p.snapshotAt.UTC().Format(time.RFC3339)
		}
		p.a.logger.Warn("the leader's discovered targets cannot be fetched; this instance keeps serving those it took last", "leader", addr.String(), "last_snapshot", since, "error", err)
	}
}

// backingOff says the next fetch of leader's snapshot waits, after fetches
// of it failed (fetchFailed).
func (p *peers) backingOff(leader netip.AddrPort) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotFails > 0 && p.retryLeader == leader && p.a.clock.Now().Before(p.retryAt)
}

func addrText(addr netip.AddrPort) string {
	if !addr.IsValid() {
		return "unknown"
	}
	return addr.String()
}

// peerSnapshot is the answer at SnapshotPath. It holds every source of the
// instance's input files, by its identity (sourceSpec.identity), with what it
// found. The identity leaves out the source's settings. So instances whose
// input files differ only in a source's settings (as old and new pods do
// during a rolling update) still take each other's targets of it.
type peerSnapshot struct {
	ID          string                    `json:"id"`
	Discovering bool                      `json:"discovering"`
	Sources     map[string]snapshotSource `json:"sources"`
	// Draining are the static targets a change of the discovered targets
	// moved that drain on the instance, which a follower drains as the
	// leader does (takeDrains).
	Draining []snapshotDrain `json:"draining,omitempty"`
}

// snapshotDrain is a static target that drains on a member, for Seconds
// more: what is left of it, since the instances' clocks need not agree.
//
// Incarnation names the drain's deadline as the leader set it (renew): a
// new one each time the leader makes the drain, makes it again or puts it
// off. A follower takes it with the drain, so it is part of the digest
// while Seconds is not.
type snapshotDrain struct {
	Target      string  `json:"target"`
	Member      string  `json:"member"`
	Seconds     float64 `json:"seconds"`
	Incarnation string  `json:"incarnation,omitempty"`
}

// snapshotSource is one source in a snapshot: whether it has answered, and
// what its last good answer found, as target groups (discovery.GroupsOf). A group's
// labels are written once, as the source's answer has them, not once for each
// of its targets. Otherwise a file_sd file with one group of thousands of
// targets, each with kilobytes of labels, would turn a snapshot of a few
// hundred kilobytes into one of tens of megabytes.
type snapshotSource struct {
	Answered bool          `json:"answered"`
	Groups   []TargetGroup `json:"groups,omitempty"`
	// RefreshIntervalSeconds is how often the source is asked
	// (sourceState.interval). A follower shows it for what it took of the
	// source. It is part of the digest: a follower names the leader's
	// interval it took, so it is told of a change to it, as of the targets.
	RefreshIntervalSeconds float64 `json:"refresh_interval_seconds,omitempty"`
}

// fetchSnapshot takes addr's snapshot and puts what it found in force
// (takeSnapshot). wantID is the process id addr answered with at PeerPath;
// a response from another instance is refused, whether by the header on a
// 200 or 304 response or by the snapshot's own id. A 304 has no body, so
// an absent header is refused on 304; on 200 an absent header is accepted
// for rolling updates with older allocators and the body's id is verified.
//
// In If-None-Match, the fetch names the digest of what this instance holds,
// not of the snapshot it took last. So a 304 says the instance holds what
// the leader does. If anything made the two differ since (a reload that
// reached one first, or the instance's own sources answering while it led),
// the next fetch is answered with the snapshot and corrects it. agreed says
// the instance holds what the snapshot holds once it is taken.
//
// The leader holds the fetch for wait while it holds what the fetch names,
// and held says it did so to the end. What this instance holds may change
// meanwhile, which the fetch no longer names: it is then given up on, with
// errHoldsOther.
func (p *peers) fetchSnapshot(ctx context.Context, addr netip.AddrPort, wantID string, wait time.Duration) (agreed, held bool, err error) {
	_, holds := p.a.snapshotOf()
	path := SnapshotPath
	if wait > 0 {
		path += "?wait=" + wait.String()
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	asked, answered := time.Now(), make(chan struct{})
	var watch sync.WaitGroup
	if wait > 0 {
		watch.Go(func() { p.watchHeld(answered, holds, cancel) })
	}
	resp, err := p.get(ctx, addr, path, holds, wait+p.o.SnapshotTimeout)
	close(answered)
	watch.Wait()
	if errors.Is(context.Cause(ctx), errHoldsOther) {
		if err == nil {
			_ = resp.Body.Close()
		}
		return false, false, errHoldsOther
	}
	if err != nil {
		return false, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	// The wait is over: what is left of the answer has the snapshot timeout.
	timeout := time.AfterFunc(p.o.SnapshotTimeout, func() { cancel(context.DeadlineExceeded) })
	defer timeout.Stop()
	if resp.StatusCode != http.StatusNotModified && resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return false, false, fmt.Errorf("%s answered %s: %s", SnapshotPath, resp.Status, fetch.BrokerSaid(strings.TrimSpace(string(body))))
	}
	// A present header must match the leader this fetch was meant for,
	// catching a replacement before reading a 200 body or accepting a 304.
	gotID := resp.Header.Get(instanceIDHeader)
	if wantID != "" && gotID != "" && gotID != wantID {
		return false, false, fmt.Errorf("the snapshot is from instance %q, not %q", gotID, wantID)
	}
	if resp.StatusCode == http.StatusNotModified {
		// A 304 has no body, so an absent header cannot be verified.
		if wantID != "" && gotID == "" {
			return false, false, fmt.Errorf("the snapshot answered 304 with no instance ID, want %q", wantID)
		}
		// The leader holds what this instance does, so it has every source
		// this instance has: any this instance asked itself, the leader
		// lacking it, is the leader's to ask now.
		p.a.takeSnapshot(nil)
		return true, wait > 0 && time.Since(asked) >= wait, nil
	}
	limit := p.a.maxSnapshotBytes()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return false, false, cmp.Or(context.Cause(ctx), err)
	}
	if len(raw) > limit {
		return false, false, fmt.Errorf("the snapshot is larger than %d bytes, %d for each of this instance's discovery sources", limit, maxDiscoveryAnswerBytes)
	}
	var s peerSnapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return false, false, fmt.Errorf("the snapshot is not one an allocator serves: %w", err)
	}
	if wantID != "" && s.ID != wantID {
		return false, false, fmt.Errorf("the snapshot is from instance %q, not %q", s.ID, wantID)
	}
	p.a.takeSnapshot(&s)
	_, holds = p.a.snapshotOf()
	return holds == etagValue(resp.Header.Get("ETag")), false, nil
}

// errHoldsOther ends a held fetch of the leader's snapshot that names what
// this instance held before (watchHeld).
var errHoldsOther = errors.New("this instance no longer holds what its fetch names")

// watchHeld cancels a held fetch once this instance no longer holds what the
// fetch names, holds, as after a reload of its input files or the end of a
// drain. It looks every check interval, until the fetch is answered.
func (p *peers) watchHeld(answered <-chan struct{}, holds string, cancel context.CancelCauseFunc) {
	ticker := time.NewTicker(p.o.CheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-answered:
			return
		case <-ticker.C:
			if _, now := p.a.snapshotOf(); now != holds {
				cancel(errHoldsOther)
				return
			}
		}
	}
}

// fetched notes a snapshot fetched from the leader addr. After it, the
// instance holds what the leader holds when agreed. Only then is the
// snapshot's age reset. An instance whose input files have a source the
// leader's lack, or lack one the leader's have (as while a changed ConfigMap
// reaches one pod before the other), holds other targets. Until the two
// agree, its age grows, and this is logged once after FailureThreshold
// fetches in a row.
func (p *peers) fetched(addr netip.AddrPort, agreed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stale {
		p.a.logger.Info("the leader's discovered targets are fetched again", "leader", addr.String())
	}
	p.took, p.snapshotFails, p.stale = true, 0, false
	if agreed {
		if p.differLogged {
			p.a.logger.Info("this instance holds the leader's discovered targets again", "leader", addr.String())
		}
		p.snapshotAt, p.differ, p.differLogged = p.a.clock.Now(), 0, false
		return
	}
	p.differ++
	if p.differ >= p.o.FailureThreshold && !p.differLogged {
		p.differLogged = true
		since := "never"
		if !p.snapshotAt.IsZero() {
			since = p.snapshotAt.UTC().Format(time.RFC3339)
		}
		p.a.logger.Warn("this instance's discovered targets differ from the leader's snapshot, which it fetches: their input files differ in their discovery sources", "leader", addr.String(), "last_agreed", since)
	}
}

// takeSnapshot puts in force what the leader's snapshot holds of each source,
// in place of what the source found here, as an answer of the source would.
//   - A source the leader has that has not answered there keeps what this
//     instance holds. So a leader that has not yet heard from a source does
//     not take its targets away.
//   - A source the snapshot does not have at all is one the leader's input
//     files lack, as a new source is while a changed ConfigMap has not yet
//     reached the leader's pod. This instance asks it itself, from a refresh
//     loop of its own, until the snapshot has it. Taking nothing of it would
//     leave its targets out of this instance's bundles meanwhile.
//   - Static targets that the leader drains because a change of the
//     discovered targets moved them drain here too, for what is left of
//     their intervals there. They replace those the change would drain here
//     (takeDrains), even when the discovered targets stay the same.
//
// A nil snap stands for a snapshot of what this instance holds.
func (a *Allocator) takeSnapshot(snap *peerSnapshot) {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()
	var sources map[string]snapshotSource
	if snap != nil {
		sources = snap.Sources
	}
	changed := false
	a.dmu.Lock()
	for _, s := range a.sources {
		attrs := []any{"kind", s.spec.kind, "owner", s.spec.owner, "source", s.spec.cfg.Name}
		got, has := sources[s.spec.identity()]
		if snap == nil {
			got, has = snapshotSource{}, true
		}
		if !has {
			if s.cancel == nil && !a.discoveryStopped {
				a.logger.Info("the leader's snapshot has no such discovery source; this instance asks it itself until the snapshot has it", attrs...)
				a.startSource(s)
			}
			continue
		}
		if s.cancel != nil && !a.discovering.Load() {
			a.logger.Info("the leader's snapshot has the discovery source this instance asked itself; it takes the leader's targets of it again", attrs...)
			s.cancel()
			s.cancel = nil
		}
		if snap == nil {
			// A 304: what this instance holds of the source is what the
			// leader does, so it is taken again now, as a fetched snapshot's
			// would be, and the status page dates it as the leader's. That
			// is so too of what the source itself answered here, while this
			// instance led or before its first round. The refresh interval is
			// in the digest, so the leader's is the one held.
			if s.ok {
				if !s.fromSnapshot {
					s.leaderRefresh = s.interval()
					s.fromSnapshot = true
				}
				s.refreshed = a.clock.Now()
				s.lastGood = s.refreshed
			}
			continue
		}
		if !got.Answered {
			continue
		}
		// Checked and bounded as the source's own answer is, by this
		// instance's max_targets or --discovery.max-targets: a leader of other
		// settings, or no allocator at all, does not put more in force.
		found, err := discovery.Flatten(got.Groups, nil, s.limit)
		if err == nil {
			err = discovery.CheckGroups(got.Groups)
		}
		var endpoints []discovery.Endpoint
		current := true
		if err == nil && s.spec.kind == observerKind {
			endpoints, current = endpointsOf(found)
		}
		if !current {
			// An instance of another version writes its endpoints in
			// another format: what this one holds stays, until the two
			// agree again.
			if !s.otherVersion {
				s.otherVersion = true
				a.logger.Warn("the leader's snapshot holds an observer's endpoints in a format this instance does not read, from an allocator of another version; it keeps the endpoints it holds", append(attrs, "format", endpointLabel)...)
			}
			continue
		}
		s.otherVersion = false
		s.refreshed = a.clock.Now()
		if err != nil {
			a.sourceFailed(s, fmt.Errorf("the leader's snapshot of it is refused: %w", err))
			continue
		}
		a.sourceAnswered(s)
		s.lastGood = s.refreshed
		s.fromSnapshot = true
		// One beyond what a duration holds, which no allocator says, is
		// none.
		s.leaderRefresh = 0
		if x := got.RefreshIntervalSeconds; x > 0 && x < 1e9 {
			s.leaderRefresh = time.Duration(x * float64(time.Second))
		}
		if s.ok && sameDiscovered(s.found, found) {
			continue
		}
		s.hold(found)
		s.endpoints = endpoints
		changed = true
	}
	a.dmu.Unlock()
	defer a.noteSourcesHeard()
	switch {
	case snap != nil:
		if a.putInForce(a.base, true, snap) {
			a.logger.Info("discovered targets changed", a.currentInputs().logAttrs()...)
		}
	case changed:
		a.applyDiscoveryLocked()
	}
}

// takeDrains puts the drains of the leader's snapshot, list, in force. They
// replace the drains made by this instance's own changes of the discovered
// targets, each for what is left of it at the leader. It reports whether the
// draining targets changed. A target this instance drains for another reason
// (a member list or input files that changed) keeps draining, for the longer
// of the two. This instance's snapshot lists it as the leader's, so the two
// snapshots' digests agree. Its own drain takes over once the leader's leaves
// the snapshot. A drain is left out if it is on a member not in this
// instance's member list, or of a target it does not have or that member owns
// here: the two instances hold other member lists or input files for the
// moment, and serve other bundles anyway. Called under mu.
func (a *Allocator) takeDrains(list []snapshotDrain, now time.Time) bool {
	before := make(map[drainKey]bool, len(a.draining))
	for key, d := range a.draining {
		before[key] = true
		switch {
		case d.discovered && now.Before(d.own):
			a.draining[key] = newDrain(d.own, false)
		case d.discovered:
			delete(a.draining, key)
		}
	}
	for _, d := range list {
		// What is left of a drain is at most a target's interval; a
		// leader that says more, or none, is not taken at its word.
		if !(d.Seconds > 0 && d.Seconds < 1e9) || !slices.Contains(a.effective, d.Member) {
			continue
		}
		key := drainKey{d.Target, d.Member}
		until := now.Add(time.Duration(d.Seconds * float64(time.Second)))
		if own, ok := a.draining[key]; ok {
			// Listed as the leader's, so the two snapshots agree, and
			// kept for the longer of the two.
			if own.until.After(until) {
				until = own.until
			}
			taken := newDrain(until, true)
			taken.own, taken.incarnation, taken.taken = own.until, d.Incarnation, true
			a.draining[key] = taken
			continue
		}
		taken := newDrain(until, true)
		taken.incarnation, taken.taken = d.Incarnation, true
		a.draining[key] = taken
	}
	a.dropStaleDrains()
	changed := len(before) != len(a.draining)
	for key := range a.draining {
		changed = changed || !before[key]
	}
	return changed
}

// discoveredDrains are the drains a change of the discovered targets made,
// in order. Called under mu.
func (a *Allocator) discoveredDrains(now time.Time) []snapshotDrain {
	var out []snapshotDrain
	for key, d := range a.draining {
		if d.discovered {
			out = append(out, snapshotDrain{Target: key.target, Member: key.member, Seconds: max(d.until.Sub(now).Seconds(), 0), Incarnation: d.incarnation})
		}
	}
	slices.SortFunc(out, func(x, y snapshotDrain) int {
		return cmp.Or(cmp.Compare(x.Target, y.Target), cmp.Compare(x.Member, y.Member))
	})
	return out
}

// snapshotOf returns the allocator's snapshot and its digest. The digest is
// the ETag the snapshot is served with and the If-None-Match a follower
// names. Instances that hold the same discovered targets, and drain the same
// static targets moved by their changes, have the same digest. It is taken
// under reloadMu, under which a source's answer is put in force with the
// drains it makes. So the snapshot never holds an answer without them.
func (a *Allocator) snapshotOf() (peerSnapshot, string) {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()
	a.mu.Lock()
	drains := a.discoveredDrains(a.clock.Now())
	a.mu.Unlock()
	a.dmu.Lock()
	defer a.dmu.Unlock()
	s := peerSnapshot{ID: a.id, Discovering: a.discovering.Load(), Sources: map[string]snapshotSource{}, Draining: drains}
	digest := map[string]string{}
	if len(drains) > 0 {
		// What is left of each drain is not part of it: it changes from one
		// moment to the next, and the two instances' drains end alike. Its
		// incarnation is: a drain the leader made again for the same target
		// and member, or put off, ends later than the one a follower holds,
		// which a digest of the two names alone would not tell apart.
		keys := make([]string, len(drains))
		for i, d := range drains {
			keys[i] = d.Target + "\x00" + d.Member + "\x00" + d.Incarnation
		}
		// No source's identity begins with a NUL.
		digest["\x00draining"] = strings.Join(keys, "\n")
	}
	for _, src := range a.sources {
		id := src.spec.identity()
		entry := snapshotSource{Answered: src.ok, RefreshIntervalSeconds: src.interval().Seconds()}
		if src.ok {
			entry.Groups = src.groups
		}
		s.Sources[id] = entry
		digest[id] = fmt.Sprintf("%t %g %s", entry.Answered, entry.RefreshIntervalSeconds, src.digest)
	}
	return s, allocapi.Generation(digest)
}

// noteSnapshot wakes the followers' fetches held until the snapshot changes,
// each of which looks whether it did.
func (a *Allocator) noteSnapshot() {
	a.snapshotMu.Lock()
	defer a.snapshotMu.Unlock()
	close(a.snapshotNews)
	a.snapshotNews = make(chan struct{})
}

// snapshotChanges is closed when the snapshot next may have changed.
func (a *Allocator) snapshotChanges() <-chan struct{} {
	a.snapshotMu.Lock()
	defer a.snapshotMu.Unlock()
	return a.snapshotNews
}

// servePeer waits for none of the allocator's locks, which a change of the
// inputs holds for as long as it takes: an instance busy with one is up.
func (a *Allocator) servePeer(w http.ResponseWriter, _ *http.Request) {
	if !a.Ready() {
		// An instance shutting down is no candidate for leader any more: its
		// peers stop counting it at once rather than after FailureThreshold
		// checks.
		http.Error(w, "the allocator is shutting down", http.StatusServiceUnavailable)
		return
	}
	answer := peerAnswer{ID: a.id, Discovering: a.discovering.Load(), Leading: true, AddressKnown: true, OTLPIdentity: a.otlpIdentity}
	if p := a.peers; p != nil {
		now := a.clock.Now()
		p.mu.Lock()
		answer.Leading, answer.AddressKnown = p.leads(now), p.self.IsValid()
		answer.Electable, answer.Waiting = p.electable, now.Before(p.votesFrom)
		p.mu.Unlock()
	}
	writeJSON(w, answer)
}

// serveSnapshot answers GET /v1/peer/snapshot[?wait=<duration>]. An
// If-None-Match naming what the instance holds makes it a long poll, as
// serveBundle's is: it is answered once the instance holds something else,
// and is 304 after wait, or as the instance shuts down.
func (a *Allocator) serveSnapshot(w http.ResponseWriter, r *http.Request) {
	expired, stop, ok := a.waitOf(w, r)
	if !ok {
		return
	}
	defer stop()
	have := etagValue(r.Header.Get("If-None-Match"))
	for {
		changes := a.snapshotChanges()
		s, etag := a.snapshotOf()
		if etag != have {
			w.Header().Set("ETag", `"`+etag+`"`)
			w.Header().Set(instanceIDHeader, s.ID)
			writeJSONTo(w, r, s)
			return
		}
		select {
		case <-changes:
			continue
		case <-r.Context().Done():
			return
		case <-a.stopping:
		case <-expired:
		}
		w.Header().Set("ETag", `"`+etag+`"`)
		w.Header().Set(instanceIDHeader, s.ID)
		w.WriteHeader(http.StatusNotModified)
		return
	}
}

// writePeerMetrics writes the metrics of the peers, when there are.
// Called under a.mu.
func (a *Allocator) writePeerMetrics(b *strings.Builder, family func(name, kind, help string)) {
	if st := a.peersStatusLocked(a.clock.Now()); st != nil {
		writePeerFamilies(b, family, st)
	}
}
