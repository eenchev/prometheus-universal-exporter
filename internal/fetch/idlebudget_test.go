package fetch

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// openTo starts a server and returns its URL and how many connections it has
// open. It speaks TLS over HTTP/2, and with secure, which sets its TLS.
func openTo(t *testing.T, http2 bool, secure ...func(*tls.Config)) (string, func() int) {
	t.Helper()
	open := make(chan int, 1)
	open <- 0
	add := func(n int) { open <- <-open + n }
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			add(1)
		case http.StateClosed:
			add(-1)
		}
	}
	server.EnableHTTP2 = http2
	if http2 || len(secure) > 0 {
		server.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
		for _, set := range secure {
			set(server.TLS)
		}
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server.URL, func() int { n := <-open; open <- n; return n }
}

func idleGet(t *testing.T, client *http.Client, url string) *http.Response {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func readAnswer(t *testing.T, resp *http.Response) {
	t.Helper()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}

// The idle connections of several types' pools and of several http pools,
// over HTTP/1.1 and HTTP/2, stay within one bound together. Those idle for
// the longest are closed, and one in use never is.
func TestIdleConnectionsOfAllPoolsShareOneBound(t *testing.T) {
	const most = 5
	defer SetIdleConns(most)()
	var open []func() int
	total := func() (n int) {
		for _, count := range open {
			n += count()
		}
		return n
	}

	clients := map[bool][]*http.Client{}
	for _, http2 := range []bool{false, true} {
		for _, name := range []string{"a.example", "b.example"} {
			c := &model.Collector{}
			c.Request.DeniedTargets = []string{name}
			client, err := HTTPClient(TransportSettings{TLS: model.TLSConfig{InsecureSkipVerify: true}, EnableHTTP2: http2, policy: PolicyOf(c)}, false, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(baseTransport(client.Transport).CloseIdleConnections)
			clients[http2] = append(clients[http2], client)
		}
	}
	busyURL, busyOpen := openTo(t, true)
	busy := idleGet(t, clients[true][0], busyURL)
	if busy.ProtoMajor != 2 {
		t.Fatalf("the answer came over %s", busy.Proto)
	}

	pools := []*keptType{newKeptType(t, "", 0), newKeptType(t, "", 0), newKeptType(t, "", 0)}
	for range 3 {
		for _, k := range pools {
			s := newKeptServer(t)
			k.address.HostPort = s.Addr
			k.want(t, "1")
		}
		for http2, two := range clients {
			for _, client := range two {
				url, count := openTo(t, http2)
				open = append(open, count)
				readAnswer(t, idleGet(t, client, url))
			}
		}
	}
	idle := func() int {
		n := total()
		for _, k := range pools {
			kept, _ := k.counts("c")
			n += kept
		}
		return n
	}
	testutil.WaitFor(t, "the idle connections of all pools to come within the bound", func() bool { return idle() == most })
	if busyOpen() != 1 {
		t.Error("a connection in use was closed for idle ones")
	}

	// The last three are the last used, whichever pool they are in. Each one
	// has the one idle for the longest closed, which is the third pool's
	// first. Until it is closed a scrape may still use it.
	for _, k := range pools {
		k.want(t, "1")
		testutil.WaitFor(t, "the connection idle for the longest to be closed", func() bool { return idle() == most })
	}
	testutil.WaitFor(t, "the connections used last to be kept", func() bool {
		for _, k := range pools {
			if kept, _ := k.counts("c"); kept != 1 {
				return false
			}
		}
		return idle() == most
	})

	// Once its answer is read, the busy one is idle, and another goes.
	readAnswer(t, busy)
	testutil.WaitFor(t, "the bound to hold the connection that was in use", func() bool { return idle() == most-1 && busyOpen() == 1 })
}

// Connections that no request has had, because the one each was made for was
// given up during the TLS handshake, are idle ones: of all http pools
// together, over HTTP/1.1 and HTTP/2, no more than the bound are kept.
func TestConnectionsLeftOverByRequestsGivenUpAreWithinTheBound(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		const most, targets, pools = 3, 6, 3
		restore := SetIdleConns(most)
		var open []func() int
		var urls []string
		shake, began := make(chan struct{}), make(chan struct{}, targets*pools)
		for range targets {
			url, count := openTo(t, http2, func(config *tls.Config) {
				config.GetConfigForClient = func(*tls.ClientHelloInfo) (*tls.Config, error) {
					began <- struct{}{}
					<-shake
					return nil, nil //nolint:nilnil // no other configuration
				}
			})
			open, urls = append(open, count), append(urls, url)
		}
		var clients []*http.Client
		for i := range pools {
			c := &model.Collector{}
			c.Request.DeniedTargets = []string{fmt.Sprintf("left%d.example", i)}
			client, err := HTTPClient(TransportSettings{TLS: model.TLSConfig{InsecureSkipVerify: true}, EnableHTTP2: http2, policy: PolicyOf(c)}, false, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(baseTransport(client.Transport).CloseIdleConnections)
			clients = append(clients, client)
			for _, url := range urls {
				ctx, giveUp := context.WithCancel(t.Context())
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				ended := make(chan error, 1)
				go func() {
					resp, err := client.Do(req)
					if err == nil {
						_ = resp.Body.Close()
					}
					ended <- err
				}()
				<-began
				giveUp()
				if err := <-ended; !errors.Is(err, context.Canceled) {
					t.Fatalf("a request given up: %v", err)
				}
			}
		}
		close(shake)
		total := func() (n int) {
			for _, count := range open {
				n += count()
			}
			return n
		}
		testutil.WaitFor(t, "the connections left over to come within the bound", func() bool { return total() <= most })
		// Those kept are used, and a target without one gets another.
		for _, url := range urls {
			readAnswer(t, idleGet(t, clients[0], url))
		}
		testutil.WaitFor(t, "the connections to be within the bound after their use", func() bool { return total() == most })
		for _, client := range clients {
			baseTransport(client.Transport).CloseIdleConnections()
		}
		testutil.WaitFor(t, "the pools to be closed", func() bool { return total() == 0 })
		restore()
	}
}

// Connections that take leave of servers that do not answer are open for a
// while. With the idle ones they may be a quarter more than the bound: past
// that a connection is closed without a goodbye. Those a reload lets go of
// were idle, and all take leave.
func TestConnectionsThatTakeLeaveAreWithinTheBoundToo(t *testing.T) {
	const most, targets = 8, 30
	defer SetIdleConns(most)()
	k := newKeptType(t, "", 0)
	var goodbyes, ended atomic.Int64
	answer := make(chan struct{})
	k.change = func(_ *keptLine, kept *Kept) {
		kept.Goodbye = func(context.Context) {
			goodbyes.Add(1)
			<-answer
		}
		kept.End = func() { ended.Add(1) }
	}
	// All connections past the bound are given up while the first goodbyes
	// are not answered.
	for range targets {
		k.address.HostPort = newKeptServer(t).Addr
		k.want(t, "1")
	}
	testutil.WaitFor(t, "the connections past the bound to be given up", func() bool { return goodbyes.Load()+ended.Load() == targets-most })
	if n := goodbyes.Load(); n != most/4 {
		t.Errorf("%d connections take leave beside %d idle ones, want %d", n, most, most/4)
	}
	close(answer)
	testutil.WaitFor(t, "the goodbyes to end", func() bool { return ended.Load() == targets-most })
	k.follow(nil, nil)
	testutil.WaitFor(t, "a reload to end the idle connections", func() bool { return ended.Load() == targets })
	if n := goodbyes.Load(); n != most/4+most {
		t.Errorf("%d goodbyes, want one of each of the %d connections a reload let go of", n-most/4, most)
	}
}

// Every connection of a fan-out at its highest concurrency, 16, is kept, so
// the next scrape's makes none.
func TestTheConnectionsOfTheLargestFanOutAreKept(t *testing.T) {
	const atOnce = 16
	var mu sync.Mutex
	conns, waiting, all := map[string]bool{}, 0, make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Each is answered once all are there, so none can share a
		// connection with another.
		mu.Lock()
		conns[r.RemoteAddr] = true
		here := all
		if waiting++; waiting == atOnce {
			waiting, all = 0, make(chan struct{})
			close(here)
		}
		mu.Unlock()
		select {
		case <-here:
			_, _ = io.WriteString(w, "ok")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	c := &model.Collector{}
	c.Request.DeniedTargets = []string{"fanout.example"}
	client, err := HTTPClient(TransportSettings{policy: PolicyOf(c)}, false, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(baseTransport(client.Transport).CloseIdleConnections)
	for scrape := range 3 {
		var asked sync.WaitGroup
		for range atOnce {
			asked.Go(func() {
				resp, err := client.Get(server.URL)
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = resp.Body.Close() }()
				if _, err := io.Copy(io.Discard, resp.Body); err != nil {
					t.Error(err)
				}
			})
		}
		asked.Wait()
		mu.Lock()
		if len(conns) != atOnce {
			t.Errorf("%d connections were made by scrape %d, want %d", len(conns), scrape+1, atOnce)
		}
		mu.Unlock()
	}
}

type sender func(*http.Request) (*http.Response, error)

func (f sender) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// A request that gets a connection as it is given up is sent again, body and
// all, since nothing of it was sent. One that failed otherwise is not.
func TestARequestOnAConnectionJustGivenUpIsSentAgain(t *testing.T) {
	for _, givenUp := range []bool{true, false} {
		var bodies []string
		tracker := idleCounter{next: sender(func(req *http.Request) (*http.Response, error) {
			body, _ := io.ReadAll(req.Body)
			bodies = append(bodies, string(body))
			ours, theirs := net.Pipe()
			t.Cleanup(func() { _ = ours.Close(); _ = theirs.Close() })
			conn := &httpConn{Conn: ours}
			if len(bodies) > 1 {
				httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{Conn: conn})
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}
			if givenUp {
				conn.take()
				conn.release(true)
				conn.giveUp(conn.place)
			}
			httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{Conn: conn})
			return nil, errors.New("gone")
		})}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://target.example", strings.NewReader("hello"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tracker.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		want := map[bool]string{true: "hello hello", false: "hello"}[givenUp]
		if got := strings.Join(bodies, " "); got != want || (err == nil) != givenUp {
			t.Errorf("given up %v: sent %q with error %v, want %q", givenUp, got, err, want)
		}
	}
}
