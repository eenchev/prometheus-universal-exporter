package grpc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// grpc calls reuse their connections, as HTTP requests reuse their
// transports (internal/fetch/transport.go). There is one grpc.ClientConn per target and TLS
// settings, kept across probes, and it multiplexes every call to that target
// over one HTTP/2 connection. A certificate or key replaced on disk gets a
// new connection at the next call.
//
// A connection no call has held for TransportIdleTTL, 5 minutes, is closed
// and forgotten by a timer of its own. grpc-go keeps reconnecting a
// connection whose server is gone, every few seconds (grpcBackoff). Left to
// the next call to its target, such a connection would redial a target
// nobody asks about any more for as long as no call came.
//
// At most maxGRPCConnections are kept, and one more for each static target
// (fetch.StaticTargets). A probe chooses its target, so without a bound every
// target ever probed would be redialled until its timer ends. A new connection past the bound closes the one no call has
// held for longest. Those no call holds also count, with the idle connections
// of every other pool, against the files the process may open
// (internal/fetch/idlebudget.go). A connection a call holds is never closed under it, so
// while calls hold more than the bound, that many are kept.
//
// A connection can die silently. A node that lost power, or a firewall or
// NAT that dropped its entry, sends neither FIN nor RST, and grpc-go keeps
// believing the connection is ready. Every call on it would wait out its
// whole deadline. So when a call's own deadline ends it on a connection
// grpc-go calls ready, the call drops the connection (drop), and the next
// probe makes a new one. An http request that timed out has its connection
// closed the same way. Client keepalive pings would find the dead
// connection too. But a server with grpc-go's default enforcement policy
// answers pings sent more often than every five minutes with GOAWAY, so
// they are not sent.
//
// A connection is shared by the probes calling its target at the same time,
// so one the cache forgets is not closed under them. Each call holds it
// (get) until it ends (release), as does a reflection question in flight. A
// forgotten connection is closed when the last of them has ended.
//
// A connection is made through the proxy the environment names
// (HTTPS_PROXY, NO_PROXY), which grpc-go reads itself.

// grpcConnKey is what a connection depends on.
type grpcConnKey struct {
	// dial is the server's host:port.
	dial     string
	tls      bool
	settings model.TLSConfig
	// policy is the collector's allowed_targets and denied_targets, which
	// every connection is checked against; nil for none. proxied says the
	// connection goes through a proxy, whose address is not the server's.
	policy  *fetch.TargetPolicy
	proxied bool
	// pinned says the proxy is asked for each address of the server that
	// the connection checked rather than the name (grpcProxyDialer).
	pinned bool
}

type grpcConnEntry struct {
	stamp    string
	conn     *grpc.ClientConn
	lastUsed time.Time
	// refusal is the last connection the policy refused, nil once one is
	// made; grpc-go reports a dialer's error to the call only as
	// UNAVAILABLE, with the reason as text.
	refusal *atomic.Pointer[fetch.TargetRefusedError]
	// waits tells whether grpc-go's dial waits for a socket. socket counts
	// the connection of an entry whose dials are grpc-go's own.
	waits  *fetch.SocketWaits
	socket *fetch.Socket
	// calls is how many calls hold the connection now. retired says the
	// cache has forgotten it, so it is closed when the last of them ends.
	calls   int
	retired bool
	// idle closes the connection when no call has held it for the cache's
	// idle time. It runs while no call holds it. released counts the times
	// the last hold ended. So a timer that fires as a call takes the
	// connection leaves it be, even once that call has let it go again.
	idle     *time.Timer
	released uint64
	// place counts it among every pool's idle connections meanwhile.
	place *fetch.IdlePlace
	// phases are those of the connection grpc-go last made, its dial and
	// TLS handshake, until a call takes them (grpcPhases.take).
	phases *grpcPhases
}

// grpcPhases are the phases of a connection grpc-go makes, timed by the
// dialer and the credentials the exporter gives it. The next call on the
// connection takes them as its own: it is the call that made grpc-go
// connect. The name's lookup is done by grpc-go's resolver, apart from any
// call, and is not among them.
type grpcPhases struct {
	mu      sync.Mutex
	pending []fetch.TracedPhase
}

// add adds a phase that ended now.
func (p *grpcPhases) add(name string, start time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if name == "connection.connect" {
		// A new connection's phases begin anew.
		p.pending = nil
	}
	p.pending = append(p.pending, fetch.TracedPhase{Name: name, Start: start, End: time.Now()})
}

// take returns the phases held that began at since or after, and holds
// none: those of a connection grpc-go made before the call began, as it
// reconnects on its own, are none of the call's.
func (p *grpcPhases) take(since time.Time) []fetch.TracedPhase {
	p.mu.Lock()
	defer p.mu.Unlock()
	phases := p.pending
	p.pending = nil
	if len(phases) > 0 && phases[0].Start.Before(since) {
		return nil
	}
	return phases
}

// timedCredentials are a connection's TLS credentials, the handshake timed.
type timedCredentials struct {
	credentials.TransportCredentials
	phases *grpcPhases
}

func (c timedCredentials) ClientHandshake(ctx context.Context, authority string, conn net.Conn) (net.Conn, credentials.AuthInfo, error) {
	start := time.Now()
	tlsConn, info, err := c.TransportCredentials.ClientHandshake(ctx, authority, conn)
	if err == nil {
		c.phases.add("connection.tls", start)
	}
	return tlsConn, info, err
}

// Clone keeps the timing, which grpc-go's clone of the credentials would
// leave out.
func (c timedCredentials) Clone() credentials.TransportCredentials {
	return timedCredentials{TransportCredentials: c.TransportCredentials.Clone(), phases: c.phases}
}

// timedDialer is dial, each connection it makes counted among the
// exporter's, and timed once there is room for it. waits is told of the wait.
func timedDialer(dial func(context.Context, string) (net.Conn, error), phases *grpcPhases, waits *fetch.SocketWaits) func(context.Context, string) (net.Conn, error) {
	counted := fetch.SocketDial(func(ctx context.Context, _, address string) (net.Conn, error) {
		start := time.Now()
		conn, err := dial(ctx, address)
		if err == nil {
			phases.add("connection.connect", start)
			fetch.BoundUnacked(conn)
		}
		return conn, err
	})
	return func(ctx context.Context, address string) (net.Conn, error) {
		return counted(waits.In(ctx), "tcp", address)
	}
}

type grpcConnCache struct {
	mu      sync.Mutex
	entries map[grpcConnKey]*grpcConnEntry
	// idleTime and most are how long a connection no call holds is kept,
	// and how many are kept, TransportIdleTTL and maxGRPCConnections when
	// zero; the tests set shorter ones.
	idleTime time.Duration
	most     int
}

// maxGRPCConnections bounds the connections kept, across collectors: a
// probe chooses the target, and each target is a connection.
const maxGRPCConnections = 1000

// grpcConns are the connections kept. A test gives a probe a cache of its
// own (a synctest bubble's), so it is a hook.Var, and a call takes the
// cache once, when it starts (grpcCall.conns).
var grpcConns = hook.New(&grpcConnCache{entries: map[grpcConnKey]*grpcConnEntry{}})

// get returns the connection for key and holds it for the caller, who calls
// release when its call has ended. It makes the connection when there is
// none, or when a TLS file changed since it was made. grpc.NewClient does
// not dial: the connection is made at the first call, and made again after
// it breaks.
func (c *grpcConnCache) get(key grpcConnKey, now time.Time) (*grpcConnEntry, error) {
	stamp := ""
	if key.tls {
		stamp = fetch.TLSFilesStamp(key.settings)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry := c.entries[key]; entry != nil {
		if entry.stamp == stamp {
			entry.lastUsed = now
			entry.calls++
			entry.unidle()
			return entry, nil
		}
		// A call may still be using the old connection, which Close would
		// cancel; it is closed when the last such call has ended.
		delete(c.entries, key)
		c.retireLocked(entry)
	}
	phases := &grpcPhases{}
	creds := insecure.NewCredentials()
	if key.tls {
		cfg, err := fetch.TLSConfigOf(key.settings)
		if err != nil {
			return nil, err
		}
		creds = timedCredentials{TransportCredentials: credentials.NewTLS(cfg), phases: phases}
	}
	// An answer's headers and its trailers are each held to the bound an
	// http answer's headers are held to. grpc-go's own bound is 16 MiB, all
	// of it kept as the response's headers. The connection advertises the
	// bound and stops reading an answer past it (headerListTooLarge).
	options := []grpc.DialOption{grpc.WithTransportCredentials(creds), grpc.WithConnectParams(grpcConnectParams()), grpc.WithMaxHeaderListSize(fetch.MaxResponseHeaderBytes)}
	// Behind a proxy grpc-go's own dialer connects through it, which a
	// dialer of the exporter's would bypass; the call resolved and checked
	// the server's addresses instead.
	refusal := &atomic.Pointer[fetch.TargetRefusedError]{}
	waits := &fetch.SocketWaits{}
	ownDial := false
	switch {
	case key.policy != nil && key.pinned:
		// grpc-go then looks the name up itself, and the dialer checks
		// each address and asks the proxy for it.
		options = append(options, grpc.WithContextDialer(timedDialer(grpcProxyDialer(key.policy, key.dial, http.ProxyFromEnvironment, refusal), phases, waits)))
	case key.policy != nil && !key.proxied:
		options = append(options, grpc.WithContextDialer(timedDialer(grpcPolicyDialer(key.policy, key.dial, refusal), phases, waits)))
	case key.policy == nil && !fetch.ViaProxy(http.ProxyFromEnvironment, &url.URL{Scheme: "https", Host: key.dial}):
		// grpc-go's own dialer, timed; behind a proxy grpc-go's dialer
		// is left to connect through it.
		options = append(options, grpc.WithContextDialer(timedDialer(func(ctx context.Context, address string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", address)
		}, phases, waits)))
	default:
		ownDial = true
	}
	// grpc-go is always handed the dns:/// form. A bare host:port is read
	// as a URL first, so unix:8443, unix-abstract:8443 or passthrough:8443
	// would pick grpc-go's resolver of that name. That means a unix socket,
	// dialled by grpc-go itself whenever the exporter's dialer is not in use:
	// behind a proxy or with no allowed_targets. Under dns:/// the host is
	// only ever a name looked up over DNS, the name the policy checked.
	conn, err := grpc.NewClient("dns:///"+key.dial, options...)
	if err != nil {
		return nil, err
	}
	entry := &grpcConnEntry{stamp: stamp, conn: conn, lastUsed: now, refusal: refusal, calls: 1, phases: phases, waits: waits}
	if ownDial {
		entry.socket = fetch.CountSocket()
	}
	c.entries[key] = entry
	c.trimLocked()
	return entry, nil
}

// hold adds a hold on a connection its caller already holds, for work that
// outlives the caller's call; it ends with release as well.
func (c *grpcConnCache) hold(entry *grpcConnEntry) {
	c.mu.Lock()
	entry.calls++
	c.mu.Unlock()
}

// release ends a call's hold on a connection get returned, and closes the
// connection when the cache has forgotten it and no other call holds it.
// A connection the cache keeps waits its idle time for the next call, and
// when the cache keeps more than its bound, the one held longest ago is
// closed.
func (c *grpcConnCache) release(entry *grpcConnEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry.calls--
	if entry.calls > 0 {
		return
	}
	if entry.retired {
		entry.close()
		return
	}
	entry.released++
	released := entry.released
	if entry.idle != nil {
		entry.idle.Stop()
	}
	entry.idle = time.AfterFunc(c.idleTimeout(), func() { c.idleEnded(entry, released) })
	entry.place = fetch.KeepIdle(func(place *fetch.IdlePlace) { c.giveUpIdle(entry, place) })
	c.trimLocked()
}

// idleEnded closes a connection no call has held since its last hold ended
// for the idle time; released is which ending that was.
func (c *grpcConnCache) idleEnded(entry *grpcConnEntry, released uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry.retired || entry.calls > 0 || entry.released != released {
		return
	}
	c.forgetLocked(entry)
}

// giveUpIdle closes a connection no call has held since it took place, for
// another pool's.
func (c *grpcConnCache) giveUpIdle(entry *grpcConnEntry, place *fetch.IdlePlace) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry.place == place {
		c.forgetLocked(entry)
	}
}

// unidle ends the wait of a connection for its next call.
func (e *grpcConnEntry) unidle() {
	if e.idle != nil {
		e.idle.Stop()
	}
	e.place.Leave()
	e.place = nil
}

// trimLocked closes connections while the cache keeps more than its bound,
// each time the one no call holds that was used longest ago. Connections
// that calls hold are not counted out. They are closed when the last call
// ends, if the cache still keeps too many then.
func (c *grpcConnCache) trimLocked() {
	most := c.most
	if most <= 0 {
		most = maxGRPCConnections + fetch.StaticTargets()
	}
	for len(c.entries) > most {
		var oldest *grpcConnEntry
		for _, entry := range c.entries {
			if entry.calls == 0 && (oldest == nil || entry.lastUsed.Before(oldest.lastUsed)) {
				oldest = entry
			}
		}
		if oldest == nil {
			return
		}
		c.forgetLocked(oldest)
	}
}

// forgetLocked forgets a connection the cache keeps and retires it.
func (c *grpcConnCache) forgetLocked(entry *grpcConnEntry) {
	for key, kept := range c.entries {
		if kept == entry {
			delete(c.entries, key)
			break
		}
	}
	c.retireLocked(entry)
}

func (c *grpcConnCache) idleTimeout() time.Duration {
	if c.idleTime > 0 {
		return c.idleTime
	}
	return fetch.TransportIdleTTL
}

// drop forgets a connection that stopped answering, so the next call to its
// target makes a new one. The calls still holding it go on: one that is
// being answered is not cut off, and the connection is closed when the last
// of them ends. A connection already replaced is left alone: probes that
// time out together on one dead connection drop it once, and none of them
// drops the connection made after it.
func (c *grpcConnCache) drop(key grpcConnKey, entry *grpcConnEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries[key] != entry {
		return
	}
	delete(c.entries, key)
	c.retireLocked(entry)
}

// retireLocked marks a connection the cache has just forgotten, and closes
// it unless a call holds it; release closes it then.
func (c *grpcConnCache) retireLocked(entry *grpcConnEntry) {
	entry.retired = true
	entry.unidle()
	if entry.calls == 0 {
		entry.close()
	}
}

func (e *grpcConnEntry) close() {
	_ = e.conn.Close()
	e.socket.Leave()
}

// grpcPolicyDialer connects to address, one the server's name resolved
// to, and checks the address it connected to against policy, recording a
// refusal in refused for the call to report as one.
func grpcPolicyDialer(policy *fetch.TargetPolicy, hostPort string, refused *atomic.Pointer[fetch.TargetRefusedError]) func(context.Context, string) (net.Conn, error) {
	host, _, _ := net.SplitHostPort(hostPort)
	host, hostErr := fetch.CanonicalHost(host)
	return func(ctx context.Context, address string) (net.Conn, error) {
		if hostErr != nil {
			if refusal, ok := errors.AsType[*fetch.TargetRefusedError](hostErr); ok {
				refused.Store(refusal)
			}
			return nil, hostErr
		}
		conn, err := (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", address)
		if err != nil {
			return nil, err
		}
		remote, ok := conn.RemoteAddr().(*net.TCPAddr)
		if !ok {
			return conn, nil
		}
		connected, ok := netip.AddrFromSlice(remote.IP)
		if !ok {
			return conn, nil
		}
		nameAllowed, err := policy.CheckName(host)
		if err == nil {
			err = policy.CheckAddr(host, connected, nameAllowed)
		}
		if err != nil {
			_ = conn.Close()
			if refusal, ok := errors.AsType[*fetch.TargetRefusedError](err); ok {
				refused.Store(refusal)
			}
			return nil, err
		}
		refused.Store(nil)
		return conn, nil
	}
}

// grpcProxyDialer is the dialer of a connection to hostPort through the
// environment's proxy, as proxy names it, which is asked for the address grpc-go looked the
// name up at once the policy has checked it, rather than for the name
// (fetch/proxypin.go). A refusal is stored in refused, as grpcPolicyDialer
// stores one.
func grpcProxyDialer(policy *fetch.TargetPolicy, hostPort string, proxy func(*http.Request) (*url.URL, error), refused *atomic.Pointer[fetch.TargetRefusedError]) func(context.Context, string) (net.Conn, error) {
	host, _, _ := net.SplitHostPort(hostPort)
	host, hostErr := fetch.CanonicalHost(host)
	return func(ctx context.Context, address string) (net.Conn, error) {
		err := hostErr
		if err == nil {
			err = checkGRPCAddress(policy, host, address)
		}
		if err != nil {
			if refusal, ok := errors.AsType[*fetch.TargetRefusedError](err); ok {
				refused.Store(refusal)
			}
			return nil, err
		}
		through, err := proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: hostPort}})
		if err == nil && through == nil {
			err = fmt.Errorf("the environment no longer names a proxy for %s", hostPort)
		}
		if err != nil {
			return nil, err
		}
		conn, err := fetch.DialThroughProxy(ctx, through, address, host)
		if err != nil {
			return nil, err
		}
		refused.Store(nil)
		return conn, nil
	}
}

// checkGRPCAddress holds address, an address and port grpc-go looked host
// up at, to the policy.
func checkGRPCAddress(policy *fetch.TargetPolicy, host, address string) error {
	ip, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return fmt.Errorf("the connection to %s is to %s, which is not an address the policy can hold it to", host, address)
	}
	nameAllowed, err := policy.CheckName(host)
	if err != nil {
		return err
	}
	return policy.CheckAddr(host, addr, nameAllowed)
}

// grpcBackoff keeps the wait between attempts to reconnect short. grpc-go's
// default grows to two minutes, and a connection that is waiting fails every
// call at once. So after a long outage, a server that is back would still be
// reported down for up to two minutes. Five seconds at most is as often as a
// probe could matter. A probe that finds the connection waiting also ends
// the wait, and so does each of its retries (reconnectNow). It is a variable
// for the tests of what ends that wait, which make it an hour.
var grpcBackoff = hook.New(backoff.Config{BaseDelay: time.Second, Multiplier: 1.6, Jitter: 0.2, MaxDelay: 5 * time.Second})

// grpcConnectTimeout is how long an attempt to connect to a target may
// take: the TCP connection, the TLS handshake and the server's answer to the
// HTTP/2 preface. A target that takes the connection and then says nothing
// is given up after it, and the calls waiting for the connection fail.
// grpc-go treats it as the least time for an attempt: an attempt gets the
// longer of this and the wait before the next one. Under grpcBackoff, this
// is therefore what an attempt has.
const grpcConnectTimeout = 20 * time.Second

// grpcConnectParams are how a connection made now connects and connects
// again: after the waits of grpcBackoff, each attempt within
// grpcConnectTimeout, or within what a test gave it instead
// (SetGRPCConnectTimeout).
func grpcConnectParams() grpc.ConnectParams {
	timeout := grpcConnectTimeout
	if limit := time.Duration(fetch.GRPCConnectLimit.Load()); limit > 0 {
		timeout = limit
	}
	return grpc.ConnectParams{Backoff: grpcBackoff.Get(), MinConnectTimeout: timeout}
}
