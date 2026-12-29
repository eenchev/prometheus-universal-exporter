package fetch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
)

// The connections of every request type are counted together against the
// files the process may open (openfiles.go), from before each is made until
// it is closed: those being made, those in use and those idle between
// scrapes. At the bound (maxSockets) a scrape that needs another one waits
// for it within its deadline, and then fails saying so (SocketLimitError).
// Without the bound, enough slow targets at once took every file there was,
// and then not only their scrapes failed: the exporter could accept no
// connection either, so its /health stopped answering.
//
// What is counted is sockets, not requests: HTTP/2 requests that share a
// connection count once. A connection being made to a name counts twice, as
// its lookup asks for both address families at once, on a socket each, and a
// dial to a name with both races them.
//
// While a scrape waits, connections that are idle are closed to make room,
// the one idle for the longest first (makeSocketRoom). A connection in use
// is never closed for another.
//
// A scrape that waits while it has a connection already could wait for ever
// for others that do the same. So it goes before those that have none, as it
// is closer to giving back what it has, and it gives up after
// heldSocketWait (HoldingSocket). The requests of a fan-out have one
// connection each and none while they wait.
//
// The limits that protect a target, such as max_per_target, and those that
// bound memory, such as --probe.max-concurrent, are apart from this one. The
// exporter's connections to its allocator are not counted: they are few, and
// in the part of the files that is left.

const (
	// heldSocketWait is how long a scrape that has a connection waits for
	// another.
	heldSocketWait = 2 * time.Second
	// mostSocketWait is how long a connection made for no scrape's deadline
	// is waited for.
	mostSocketWait = 30 * time.Second
	// nameSockets is how many sockets a lookup, or a connection being made
	// to a name, may have open at once.
	nameSockets = 2
)

// socketsMost is how many sockets may be open at once, 0 for no bound.
var socketsMost = hook.New(func() int { return maxSockets(openFilesLimit.Get()()) })

// SetSockets has the exporter make most connections at once, whatever the
// process may open, until restore is called. It is for tests.
func SetSockets(most int) (restore func()) {
	return socketsMost.Set(func() int { return most })
}

// socketBudget counts the sockets.
type socketBudget struct {
	mu sync.Mutex
	// open are the sockets open and those set aside to be opened.
	open int
	// waiting are the scrapes that wait, in the order they are served:
	// those that have a connection already first.
	waiting []*socketWait
	failed  uint64
}

// socketWait is a wait for sockets; granted is closed once it has them.
type socketWait struct {
	sockets int
	holding bool
	granted chan struct{}
}

var sockets socketBudget

// SocketCounts are the connections open, with those being made, the most
// there may be (0 for no bound), the scrapes waiting for one, and how many
// waits ended without.
func SocketCounts() (open, most, waiting int, failed uint64) {
	sockets.mu.Lock()
	defer sockets.mu.Unlock()
	return sockets.open, socketsMost.Get()(), len(sockets.waiting), sockets.failed
}

// ErrSocketLimit is what a SocketLimitError is.
var ErrSocketLimit = errors.New("too many connections open")

// SocketLimitError is the failure of a scrape that got no connection because
// the exporter has as many as it may. It says nothing of the target.
type SocketLimitError struct {
	most    int
	holding bool
	err     error
}

func (e *SocketLimitError) Error() string {
	const remedy = "raise the files the exporter may open (ulimit -n), or scrape fewer targets at once"
	if e.holding && e.err == nil {
		return fmt.Sprintf("the exporter has %d connections open or being made, the most it makes, and none was free within %s for a scrape that has one already; %s", e.most, heldSocketWait, remedy)
	}
	return fmt.Sprintf("the exporter has %d connections open or being made, the most it makes, and none was free in time: %v; %s", e.most, e.err, remedy)
}

func (e *SocketLimitError) Unwrap() error { return e.err }

// Is says the error is ErrSocketLimit.
func (e *SocketLimitError) Is(target error) bool { return target == ErrSocketLimit }

type holdingSocketKey struct{}

// HoldingSocket marks ctx as that of a scrape that has a connection open and
// keeps it while it makes another, as FTP does for a file's data.
func HoldingSocket(ctx context.Context) context.Context {
	return context.WithValue(ctx, holdingSocketKey{}, true)
}

// take counts n sockets more, waiting for them within ctx.
func (b *socketBudget) take(ctx context.Context, n int) error {
	most := socketsMost.Get()()
	waits, _ := ctx.Value(socketWaitsKey{}).(*SocketWaits)
	b.mu.Lock()
	if most <= 0 || len(b.waiting) == 0 && b.open+n <= most {
		b.open += n
		waits.set(false)
		b.mu.Unlock()
		return nil
	}
	holding, _ := ctx.Value(holdingSocketKey{}).(bool)
	w := &socketWait{sockets: min(n, most), holding: holding, granted: make(chan struct{})}
	at := len(b.waiting)
	if holding {
		if at = slices.IndexFunc(b.waiting, func(other *socketWait) bool { return !other.holding }); at < 0 {
			at = len(b.waiting)
		}
	}
	b.waiting = slices.Insert(b.waiting, at, w)
	b.grantLocked()
	b.mu.Unlock()
	go makeSocketRoom()

	waits.set(true)
	var requestDone <-chan struct{}
	if waits != nil && waits.ctx != nil {
		requestDone = waits.ctx.Done()
	}
	var tooLong <-chan time.Time
	if _, bounded := ctx.Deadline(); holding || !bounded && requestDone == nil {
		wait := mostSocketWait
		if holding {
			wait = heldSocketWait
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		tooLong = timer.C
	}
	failure := &SocketLimitError{most: most, holding: holding}
	select {
	case <-w.granted:
	case <-ctx.Done():
		failure.err = ctx.Err()
	case <-requestDone:
		failure.err = waits.ctx.Err()
	case <-tooLong:
		if !holding {
			failure.err = context.DeadlineExceeded
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-w.granted:
		// Granted, be it as the wait ended.
		waits.set(false)
		b.open += n - w.sockets
		return nil
	default:
	}
	b.waiting = slices.DeleteFunc(b.waiting, func(other *socketWait) bool { return other == w })
	b.failed++
	// A wait for more sockets than are free no longer holds up the next.
	b.grantLocked()
	return failure
}

// give counts n sockets fewer.
func (b *socketBudget) give(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.open -= n
	b.grantLocked()
}

// grantLocked serves the waits there is room for, in their order.
func (b *socketBudget) grantLocked() {
	most := socketsMost.Get()()
	for len(b.waiting) > 0 && (most <= 0 || b.open+b.waiting[0].sockets <= most) {
		b.open += b.waiting[0].sockets
		close(b.waiting[0].granted)
		b.waiting = slices.Delete(b.waiting, 0, 1)
	}
}

// socketsShort says a scrape waits for a connection.
func socketsShort() bool {
	sockets.mu.Lock()
	defer sockets.mu.Unlock()
	return len(sockets.waiting) > 0
}

// spareSockets are what closes an idle connection of a pool with limits of
// its own, whose idle connections are not among idleConns.
var spareSockets struct {
	mu    sync.Mutex
	pools []func() (closed bool)
}

// SpareSockets registers a pool of connections with limits of its own:
// closeIdle closes the connection of it that has been idle for longest, and
// says whether there was one. The pool calls SocketIdle when one becomes
// idle.
func SpareSockets(closeIdle func() (closed bool)) {
	spareSockets.mu.Lock()
	defer spareSockets.mu.Unlock()
	spareSockets.pools = append(spareSockets.pools, closeIdle)
}

// SocketIdle says a connection has become idle, which is closed when a
// scrape waits for one.
func SocketIdle() {
	if socketsShort() {
		go makeSocketRoom()
	}
}

// makeSocketRoom closes idle connections, the one idle for the longest
// first, while scrapes wait. One that is in use again by then stays, and is
// looked at again once it is idle (KeepIdle, SocketIdle).
func makeSocketRoom() {
	defer func() {
		if recovered := recover(); recovered != nil {
			_ = RecoveredPanic(recovered)
		}
	}()
	for socketsShort() {
		if place := oldestIdle(); place != nil {
			place.close(place)
			continue
		}
		spareSockets.mu.Lock()
		pools := slices.Clone(spareSockets.pools)
		spareSockets.mu.Unlock()
		if !slices.ContainsFunc(pools, func(closeIdle func() bool) bool { return closeIdle() }) {
			return
		}
	}
}

// socketsToReach is how many sockets connecting to address may have open at
// once: one for an address, more for a name (nameSockets).
func socketsToReach(network, address string) int {
	if strings.HasPrefix(network, "unix") {
		return 1
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	if _, err := netip.ParseAddr(host); err == nil || host == "" {
		return 1
	}
	return nameSockets
}

// SocketDial is dial, whose connections are counted from before they are
// made until they are closed. Every connection the exporter makes for a
// scrape is made through it, or counted with TakeSocket.
func SocketDial(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		seat, err := takeSeat(ctx, socketsToReach(network, address))
		if err != nil {
			return nil, err
		}
		conn, err := dial(ctx, network, address)
		if err != nil {
			seat.Leave()
			return nil, err
		}
		seat.Made()
		return seat.hold(conn), nil
	}
}

// Socket is a connection's place among those counted.
type Socket struct {
	mu      sync.Mutex
	sockets int
}

func takeSeat(ctx context.Context, n int) (*Socket, error) {
	if err := sockets.take(ctx, n); err != nil {
		return nil, err
	}
	return &Socket{sockets: n}, nil
}

// TakeSocket counts a connection to address that something else makes and
// closes, as a database's driver does, waiting for room within ctx. The
// caller says when it is made (Made) and closed (Leave).
func TakeSocket(ctx context.Context, address string) (*Socket, error) {
	return takeSeat(ctx, socketsToReach("tcp", address))
}

// CountSocket counts a connection whose making cannot wait.
func CountSocket() *Socket {
	sockets.mu.Lock()
	defer sockets.mu.Unlock()
	sockets.open++
	return &Socket{sockets: 1}
}

// Made says the connection is made, and is one socket from now on.
func (s *Socket) Made() { s.leaveBut(1) }

// Leave ends the count of the connection. A nil Socket, or one left already,
// is left as it is.
func (s *Socket) Leave() {
	if s != nil {
		s.leaveBut(0)
	}
}

func (s *Socket) leaveBut(kept int) {
	s.mu.Lock()
	over := s.sockets - kept
	if over > 0 {
		s.sockets = kept
	}
	s.mu.Unlock()
	if over > 0 {
		sockets.give(over)
	}
}

// hold is conn, leaving its place when it is closed. It keeps the methods of
// the connection's own type, by which net's resolver tells UDP from TCP and
// BoundUnacked finds the file.
func (s *Socket) hold(conn net.Conn) net.Conn {
	switch c := conn.(type) {
	case *net.TCPConn:
		return &tcpSocket{TCPConn: c, socket: s}
	case *net.UDPConn:
		return &udpSocket{UDPConn: c, socket: s}
	case *net.UnixConn:
		return &unixSocket{UnixConn: c, socket: s}
	}
	return &otherSocket{Conn: conn, socket: s}
}

type tcpSocket struct {
	*net.TCPConn

	socket *Socket
}

func (c *tcpSocket) Close() error {
	defer c.socket.Leave()
	return c.TCPConn.Close()
}

type udpSocket struct {
	*net.UDPConn

	socket *Socket
}

func (c *udpSocket) Close() error {
	defer c.socket.Leave()
	return c.UDPConn.Close()
}

type unixSocket struct {
	*net.UnixConn

	socket *Socket
}

func (c *unixSocket) Close() error {
	defer c.socket.Leave()
	return c.UnixConn.Close()
}

type otherSocket struct {
	net.Conn

	socket *Socket
}

func (c *otherSocket) Close() error {
	defer c.socket.Leave()
	return c.Conn.Close()
}

// LookupAddrs looks host's addresses up with the system's resolver, its
// sockets counted.
func LookupAddrs(ctx context.Context, network, host string) ([]netip.Addr, error) {
	seat, err := takeSeat(ctx, nameSockets)
	if err != nil {
		return nil, err
	}
	defer seat.Leave()
	return net.DefaultResolver.LookupNetIP(ctx, network, host)
}

// SocketWaits tells whether the dials of a request wait for a socket. It is
// for a request whose dials are made apart from it, as net/http and grpc-go
// make them: they tell a request that ran out of time nothing of its dial.
type SocketWaits struct {
	// ctx is the request's, whose end ends the wait of its dials; nil for
	// dials whose own context does.
	ctx context.Context
	// short says a dial waits for a socket, or that the last one got none.
	short atomic.Bool
}

type socketWaitsKey struct{}

// In is ctx for a dial of the request.
func (w *SocketWaits) In(ctx context.Context) context.Context {
	return context.WithValue(ctx, socketWaitsKey{}, w)
}

func (w *SocketWaits) set(short bool) {
	if w != nil {
		w.short.Store(short)
	}
}

// Explain is the failure of a request that failed with err while its dial
// waited for a socket, and err itself for any other.
func (w *SocketWaits) Explain(err error) error {
	if err == nil || !w.short.Load() || errors.Is(err, ErrSocketLimit) {
		return err
	}
	return &SocketLimitError{most: socketsMost.Get()(), err: err}
}

// socketWaiter sends requests on next, an http transport. The dial of a
// request waits for a socket no longer than the request waits for its
// connection, and a request that failed waiting for one says so.
type socketWaiter struct{ next http.RoundTripper }

func (t socketWaiter) wrapped() http.RoundTripper { return t.next }

// CloseIdleConnections closes the transport's idle connections, as the
// client's method of that name, which closes nothing without it, asks for.
func (t socketWaiter) CloseIdleConnections() {
	(&http.Client{Transport: t.next}).CloseIdleConnections()
}

func (t socketWaiter) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	waits := &SocketWaits{ctx: ctx}
	resp, err := t.next.RoundTrip(req.WithContext(waits.In(req.Context())))
	return resp, waits.Explain(err)
}

// CountedTransport is transport for a client of its own, its connections
// counted.
func CountedTransport(transport *http.Transport) http.RoundTripper {
	dial := transport.DialContext
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	transport.DialContext = SocketDial(dial)
	return socketWaiter{next: transport}
}

// CountedDefaultTransport is a transport of its own as http.DefaultTransport
// is, its connections counted.
func CountedDefaultTransport() http.RoundTripper {
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if shared, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = shared.Clone()
	}
	return CountedTransport(transport)
}
