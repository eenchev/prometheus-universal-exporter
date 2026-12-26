package fetch

import (
	"container/list"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
)

// The idle connections of every pool are counted together against the files
// the process may open (openfiles.go): those of the http transports, of the
// types that keep connections (keptconns.go), each a pool of its own, and of
// the grpc type. A bound for each pool alone would add up to more files than
// there are once enough types or settings are in use. Past the bound the one
// idle for the longest is closed, whichever pool has it.
//
// Left out are the connections that have limits of their own: those of sql
// (max_targets and max_idle_per_target) and of ssh (max_open_connections),
// and an mqtt subscription, which is in use between scrapes too. Those and
// the ones in use are bounded together with these in socketbudget.go.

// idleConns are the idle connections, idle for the longest first, and how
// many take leave of their servers before they are closed.
var idleConns = struct {
	mu      sync.Mutex
	oldest  *list.List
	leaving int
}{oldest: list.New()}

// IdlePlace is an idle connection's place among those of every pool.
type IdlePlace struct {
	at    *list.Element
	close func(*IdlePlace)
}

// KeepIdle counts a connection that has become idle, until its place is left
// (Leave). Past the bound it has the connection idle for the longest closed:
// its close is called with its place, from a goroutine of its own, so the
// caller may hold a lock that close takes. The connection may be in use
// again by then, so close first checks that the place is still its.
func KeepIdle(closeIdle func(*IdlePlace)) *IdlePlace {
	most := maxIdleConns(openFilesLimit.Get()())
	place := &IdlePlace{close: closeIdle}
	idleConns.mu.Lock()
	defer idleConns.mu.Unlock()
	place.at = idleConns.oldest.PushBack(place)
	for most > 0 && idleConns.oldest.Len() > most {
		first := idleConns.oldest.Remove(idleConns.oldest.Front()).(*IdlePlace) //nolint:errcheck,forcetypeassert // the list holds nothing else
		go first.close(first)
	}
	SocketIdle()
	return place
}

// oldestIdle takes the connection idle for the longest from the list, for
// its close to be called; nil when none is idle.
func oldestIdle() *IdlePlace {
	idleConns.mu.Lock()
	defer idleConns.mu.Unlock()
	first := idleConns.oldest.Front()
	if first == nil {
		return nil
	}
	return idleConns.oldest.Remove(first).(*IdlePlace) //nolint:errcheck,forcetypeassert // the list holds nothing else
}

// Leave ends the count of a connection that is in use again or closed. A nil
// place, or one already left, is left as it is.
func (p *IdlePlace) Leave() {
	if p == nil {
		return
	}
	idleConns.mu.Lock()
	defer idleConns.mu.Unlock()
	// Of an element no longer in the list, Remove does nothing.
	idleConns.oldest.Remove(p.at)
}

// mayTakeLeave says whether a connection that is not idle any more may take
// leave of its server before it is closed, and counts it until tookLeave.
// Servers that do not answer hold such connections open for a while
// (netPartingWait), and while idle ones are closed for one another all the
// time these add up. So with the idle ones they may be a quarter more than the
// bound, and past that, or while a scrape waits for a connection to be
// closed, one is closed without a goodbye.
func mayTakeLeave() bool {
	if socketsShort() {
		return false
	}
	most := maxIdleConns(openFilesLimit.Get()())
	idleConns.mu.Lock()
	defer idleConns.mu.Unlock()
	if most > 0 && idleConns.oldest.Len()+idleConns.leaving >= most+max(most/4, 1) {
		return false
	}
	idleConns.leaving++
	return true
}

func tookLeave() {
	idleConns.mu.Lock()
	defer idleConns.mu.Unlock()
	idleConns.leaving--
}

// httpConn is a connection of an http transport, which counts it while no
// request uses it. net/http has a bound for each transport alone, and tells
// when a request gets a connection, but not when an HTTP/2 one is idle again.
// So idleCounter counts the requests on it. A connection whose request was
// given up while it was made, or got another one meanwhile, is kept for the
// next request too, and counts as idle from then on (connUse).
type httpConn struct {
	net.Conn

	mu   sync.Mutex
	uses int
	// used says a request has had the connection.
	used bool
	// place is set while the connection is idle, closed once it is closed,
	// and givenUp when that was for another one's sake.
	place           *IdlePlace
	closed, givenUp bool
}

// countedDialer is dial, its connections counted while they are idle.
func countedDialer(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return countedConn(ctx, conn), nil
	}
}

// countedConn is conn, made by the dial of ctx, counted while it is idle.
func countedConn(ctx context.Context, conn net.Conn) *httpConn {
	counted := &httpConn{Conn: conn}
	if use, ok := ctx.Value(connUseKey{}).(*connUse); ok {
		use.dialed(counted)
	}
	return counted
}

// NetConn is the connection within, as a tls.Conn's is (BoundUnacked).
func (c *httpConn) NetConn() net.Conn { return c.Conn }

// Close closes the connection, which is then not idle any more.
func (c *httpConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.place.Leave()
	c.place = nil
	c.mu.Unlock()
	return c.Conn.Close()
}

// take counts one more request on the connection. It is false for one that
// was given up just before, on which nothing can be sent.
func (c *httpConn) take() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uses++
	c.used = true
	c.place.Leave()
	c.place = nil
	return !c.givenUp
}

// release ends a request on the connection. stays says that the connection
// may be used again after it.
func (c *httpConn) release(stays bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uses--
	if c.uses == 0 && stays && !c.closed {
		c.place = KeepIdle(c.giveUp)
	}
}

// leftOver counts the connection as idle if no request has had it: the one
// it was made for no longer waits for it.
func (c *httpConn) leftOver() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.used && !c.closed && c.place == nil {
		c.place = KeepIdle(c.giveUp)
	}
}

// giveUp closes the connection, idle since it took place, for another one.
// It holds the lock while it does, so a request that gets the connection
// meanwhile (take) has sent nothing on it.
func (c *httpConn) giveUp(place *IdlePlace) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.place != place {
		return
	}
	c.place = nil
	c.closed, c.givenUp = true, true
	_ = c.Conn.Close()
}

// httpConnOf is the httpConn under conn, a transport's connection, nil for
// none.
func httpConnOf(conn net.Conn) *httpConn {
	for {
		if counted, ok := conn.(*httpConn); ok {
			return counted
		}
		within, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			return nil
		}
		conn = within.NetConn()
	}
}

// idleCounter sends requests on next, an http transport, and counts them on
// their connections (httpConn).
type idleCounter struct{ next http.RoundTripper }

func (t idleCounter) wrapped() http.RoundTripper { return t.next }

// idleCounterTries is how often a request is sent whose connection was given
// up as the request got it.
const idleCounterTries = 3

// RoundTrip sends req. When the connection it got had just been given up,
// nothing of it was sent, so it is sent again, whatever its method.
func (t idleCounter) RoundTrip(req *http.Request) (*http.Response, error) {
	for try := 1; ; try++ {
		use := &connUse{}
		ctx := context.WithValue(req.Context(), connUseKey{}, use)
		resp, err := t.next.RoundTrip(req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: use.waits, GotConn: use.got})))
		if err == nil {
			// A connection that the answer closes, or takes over, is not
			// idle after it.
			use.stays = !resp.Close && resp.StatusCode != http.StatusSwitchingProtocols
			if resp.Body == http.NoBody {
				use.end()
			} else {
				resp.Body = countedBody{ReadCloser: resp.Body, use: use}
			}
			return resp, nil
		}
		use.stays = true
		if !use.end() || try == idleCounterTries || req.Context().Err() != nil {
			return nil, err
		}
		if req.Body != nil && req.Body != http.NoBody {
			if req.GetBody == nil {
				return nil, err
			}
			body, bodyErr := req.GetBody()
			if bodyErr != nil {
				return nil, err
			}
			again := *req
			again.Body = body
			req = &again
		}
	}
}

// connUseKey is the key of a request's connUse in its context, which
// net/http hands to the dial it makes for the request.
type connUseKey struct{}

// connUse is a request's use of a connection.
type connUse struct {
	mu   sync.Mutex
	conn *httpConn
	// waiting says the request waits for a connection, and made are those
	// dialed for it meanwhile. A dial goes on when the request is given up
	// or gets another connection, and net/http keeps what it makes.
	waiting bool
	made    []*httpConn
	// lost says the connection had been given up when the request got it.
	lost  bool
	stays bool
}

// waits is called when the request begins to wait for a connection.
func (u *connUse) waits(string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.waiting = true
}

// dialed takes a connection dialed for the request.
func (u *connUse) dialed(conn *httpConn) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.made = append(u.made, conn)
	if !u.waiting {
		u.settleLocked()
	}
}

// settleLocked ends the wait: what was dialed for the request and is not
// its connection is left over.
func (u *connUse) settleLocked() {
	u.waiting = false
	for _, conn := range u.made {
		conn.leftOver()
	}
	u.made = nil
}

// got is called with the request's connection, and again when net/http sends
// it on another because the first was gone.
func (u *connUse) got(info httptrace.GotConnInfo) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn != nil {
		u.conn.release(true)
	}
	if u.conn = httpConnOf(info.Conn); u.conn != nil {
		u.lost = !u.conn.take()
	}
	u.settleLocked()
}

// end ends the use, once, and reports whether its connection was lost.
func (u *connUse) end() (lost bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn != nil {
		u.conn.release(u.stays)
		u.conn = nil
	}
	u.settleLocked()
	return u.lost
}

// countedBody is an answer's body, whose close ends the use of the
// connection.
type countedBody struct {
	io.ReadCloser
	use *connUse
}

func (b countedBody) Close() error {
	err := b.ReadCloser.Close()
	b.use.end()
	return err
}
