package testutil

import (
	"context"
	"maps"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Target is a target that answers every request with status, a
// Content-Type of contentType when it is not empty, and body, whatever was
// asked. It is closed when the test ends.
func Target(t testing.TB, status int, contentType, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(answering(status, nil, contentType, body))
	t.Cleanup(server.Close)
	return server
}

// Serving is a Target that answers 200 with body, of contentType when it
// is not empty.
func Serving(t testing.TB, contentType, body string) *httptest.Server {
	t.Helper()
	return Target(t, http.StatusOK, contentType, body)
}

// OwnServer is an httptest server of handler, closed when the test ends,
// whose URL has a path of its own: a request under it reaches handler with
// that path taken off, as http.StripPrefix takes it, and any other request
// is answered 404 and never reaches handler. A client an earlier test left
// running can reach a port the system gave out again, as one did in CI, so
// a target that counts its requests, or answers the first otherwise than the
// rest, takes them from its own test alone.
func OwnServer(t testing.TB, handler http.Handler) *httptest.Server {
	t.Helper()
	own := ownPath(t)
	server := httptest.NewServer(http.StripPrefix(own, handler))
	t.Cleanup(server.Close)
	server.URL += own
	return server
}

// ownPath is a path no other test's server has: the test's name and the
// time, made safe for a URL.
func ownPath(t testing.TB) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, t.Name())
	return "/" + name + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// CountedTarget is a Target that counts the requests it is sent, its own
// test's alone: an OwnServer, whose URL has a path of its own.
func CountedTarget(t testing.TB, status int, contentType, body string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var requests atomic.Int64
	answer := answering(status, nil, contentType, body)
	server := OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		answer(w, r)
	}))
	return server, &requests
}

// Failing is a target that refuses every request as http.Error does: status,
// a Content-Type of text/plain, and text with a new line.
func Failing(t testing.TB, status int, text string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, text, status)
	}))
	t.Cleanup(server.Close)
	return server
}

// TLSServing is a Serving target over TLS, with the certificate httptest
// makes (server.Client() trusts it).
func TLSServing(t testing.TB, contentType, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewTLSServer(answering(http.StatusOK, nil, contentType, body))
	t.Cleanup(server.Close)
	return server
}

// HeaderTarget is a Target that answers with the headers given besides.
func HeaderTarget(t testing.TB, status int, header http.Header, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(answering(status, header, "", body))
	t.Cleanup(server.Close)
	return server
}

// SlowTarget is a Target that answers each request after delay.
func SlowTarget(t testing.TB, delay time.Duration, status int, contentType, body string) *httptest.Server {
	t.Helper()
	answer := answering(status, nil, contentType, body)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

// answering is a handler that answers every request with status, header,
// a Content-Type of contentType when it is not empty, and body.
func answering(status int, header http.Header, contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		maps.Copy(w.Header(), header)
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
		if body != "" {
			_, _ = w.Write([]byte(body))
		}
	}
}

// Switch is a target whose answer the test changes between requests, and
// that counts the requests it is sent.
type Switch struct {
	*httptest.Server
	requests atomic.Int64
	answer   atomic.Pointer[switchAnswer]
	first    *switchAnswer
}

type switchAnswer struct {
	status      int
	contentType string
	body        string
	// failing says the answer is http.Error's of body.
	failing bool
}

// SwitchTarget is a Switch that answers status, of contentType when it is
// not empty, and body until the test says otherwise.
func SwitchTarget(t testing.TB, status int, contentType, body string) *Switch {
	t.Helper()
	s := &Switch{first: &switchAnswer{status: status, contentType: contentType, body: body}}
	s.answer.Store(s.first)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		a := s.answer.Load()
		if a.failing {
			http.Error(w, a.body, a.status)
			return
		}
		answering(a.status, nil, a.contentType, a.body)(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// Answer makes the target answer status and body, of its Content-Type, from
// the next request on.
func (s *Switch) Answer(status int, body string) {
	s.answer.Store(&switchAnswer{status: status, contentType: s.first.contentType, body: body})
}

// Fail makes the target refuse as Failing does, from the next request on.
func (s *Switch) Fail(status int, text string) {
	s.answer.Store(&switchAnswer{status: status, body: text, failing: true})
}

// Recover makes the target answer as it was made to, from the next request
// on.
func (s *Switch) Recover() { s.answer.Store(s.first) }

// Requests is how many requests the target has been sent.
func (s *Switch) Requests() int64 { return s.requests.Load() }

// Held is a target that holds some of its requests until the test releases
// them.
type Held struct {
	*httptest.Server
	// Arrived has a value for every request that reaches the target, held or
	// not, in the order they arrive, up to 1024 the test has not read. A
	// request that comes while it is full is not told of, so a test that
	// never reads it does not stop the target.
	Arrived  <-chan struct{}
	requests atomic.Int64
	release  func()
	mu       sync.Mutex
	paths    []string
}

// Paths are the paths of the requests the target has been sent, in the
// order they arrived. A test that holds the target to a number of requests
// counts those of its own path: a port is given again, and a process that
// still asks whoever had it before sends its requests here.
func (h *Held) Paths() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.paths)
}

// HeldTarget is a Held that answers 200, of contentType when it is not
// empty, and body: at once, except to the requests hold says to hold, by
// their number from 1, which it answers when Release is called. A held
// request whose client goes away is not answered. The target is released
// when the test ends, before it is closed.
func HeldTarget(t testing.TB, contentType, body string, hold func(request int64) bool) *Held {
	t.Helper()
	arrived, held := make(chan struct{}, 1024), make(chan struct{})
	var once sync.Once
	h := &Held{Arrived: arrived, release: func() { once.Do(func() { close(held) }) }}
	answer := answering(http.StatusOK, nil, contentType, body)
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := h.requests.Add(1)
		h.mu.Lock()
		h.paths = append(h.paths, r.URL.Path)
		h.mu.Unlock()
		select {
		case arrived <- struct{}{}:
		default:
		}
		if hold(n) {
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		answer(w, r)
	}))
	t.Cleanup(func() {
		h.Release()
		h.Close()
	})
	return h
}

// Release answers the held requests, and every later one at once.
func (h *Held) Release() { h.release() }

// Requests is how many requests the target has been sent.
func (h *Held) Requests() int64 { return h.requests.Load() }

// HoldAll makes a HeldTarget hold every request.
func HoldAll(int64) bool { return true }

// HoldFirst makes a HeldTarget hold its first request alone.
func HoldFirst(request int64) bool { return request == 1 }

// HoldAfter makes a HeldTarget answer its first n requests at once and hold
// every later one.
func HoldAfter(n int64) func(int64) bool { return func(request int64) bool { return request > n } }

// FreeTCPAddress is an address of 127.0.0.1 nothing listens on over TCP, for
// a process the test starts to listen on, or for a connection to be refused
// at. Its port is below the range the system gives a socket bound to port
// 0, as ClosedUDPPort's is, so that no other test's socket, of this package
// or of another run beside it, takes it before the process listens or the
// connection is refused.
func FreeTCPAddress(t testing.TB) string {
	t.Helper()
	for range 100 {
		port := 20000 + mathrand.IntN(12000) //nolint:gosec // G404: a port to try, no secret
		listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			// Taken; try another.
			continue
		}
		addr := listener.Addr().String()
		_ = listener.Close()
		return addr
	}
	t.Fatal("no TCP port from 20000 to 32000 is free on 127.0.0.1")
	return ""
}

// ClosedUDPPort is an address of 127.0.0.1 nothing listens on over UDP, so
// that a datagram sent to it is refused at once. Its port is below the
// range the system gives a socket bound to port 0 (from 32768 on Linux,
// from 49152 on macOS). A datagram socket can be given the very port it
// sends to, as one was in CI: it then reads its own question, and times out
// where a refusal was meant. And no other test's socket, bound to port 0,
// takes the port in the meantime.
func ClosedUDPPort(t testing.TB) string {
	t.Helper()
	for range 100 {
		port := 20000 + mathrand.IntN(12000) //nolint:gosec // G404: a port to try, no secret
		conn, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			// Taken; try another.
			continue
		}
		addr := conn.LocalAddr().String()
		_ = conn.Close()
		return addr
	}
	t.Fatal("no UDP port from 20000 to 32000 is free on 127.0.0.1")
	return ""
}
