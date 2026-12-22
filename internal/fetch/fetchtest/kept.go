package fetchtest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Relay is a TCP relay to a server, which counts the connections made
// through it and cuts them as a server that closes them does.
type Relay struct {
	Addr string

	mu    sync.Mutex
	conns map[net.Conn]*atomic.Bool
	made  int
}

// NewRelay relays to upstream until the test ends.
func NewRelay(t testing.TB, upstream string) *Relay {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &Relay{Addr: listener.Addr().String(), conns: map[net.Conn]*atomic.Bool{}}
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			cut := &atomic.Bool{}
			r.mu.Lock()
			r.conns[conn] = cut
			r.made++
			r.mu.Unlock()
			serving.Go(func() { r.relay(conn, upstream, cut) })
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		r.Cut()
		serving.Wait()
	})
	return r
}

func (r *Relay) relay(conn net.Conn, upstream string, cut *atomic.Bool) {
	defer func() {
		_ = conn.Close()
		r.mu.Lock()
		delete(r.conns, conn)
		r.mu.Unlock()
	}()
	server, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", upstream)
	if err != nil {
		return
	}
	back := make(chan struct{})
	go func() {
		defer close(back)
		_, _ = io.Copy(conn, server)
		_ = conn.Close()
	}()
	buffer := make([]byte, 32<<10)
	for {
		n, err := conn.Read(buffer)
		if err != nil || cut.Load() {
			break
		}
		if _, err := server.Write(buffer[:n]); err != nil {
			break
		}
	}
	_ = conn.Close()
	_ = server.Close()
	<-back
}

// Made is how many connections were made, and Open how many are open.
func (r *Relay) Made() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.made
}

// Open is how many connections are open.
func (r *Relay) Open() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.conns)
}

// Cut closes every connection.
func (r *Relay) Cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for conn := range r.conns {
		_ = conn.Close()
	}
}

// CutAtNext closes each connection once the client sends anything more on
// it.
func (r *Relay) CutAtNext() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, cut := range r.conns {
		cut.Store(true)
	}
}

// Kept is a request type's kept connections as CheckKept checks them.
type Kept struct {
	// Collector keeps its connections, and Target writes the target at
	// host:port.
	Collector *model.Collector
	Target    func(addr string) string
	// Server is the server's host:port.
	Server string
	// Passing are the keys of the document that may differ from one scrape
	// to the next, at any depth.
	Passing []string
	// Many says how many connections a scrape uses, 1 when left out.
	Many int
	// Ended is how many of the Many are ended with the scrape that made
	// them, as the one that asks for a server's endpoints is.
	Ended int
	// Beside is how many more a scrape makes to the server itself, not
	// through the address of the target.
	Beside int
}

func (k Kept) scrape(ctx context.Context, c *model.Collector, addr string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, k.Target(addr), c, fetch.RequestOverrides{}, nil)
	if err != nil {
		return "", err
	}
	var doc any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		return "", fmt.Errorf("%w in %s", err, resp.Body)
	}
	k.settle(doc)
	out, err := json.Marshal(doc)
	return string(out), err
}

// settle drops the passing keys of doc.
func (k Kept) settle(doc any) {
	switch v := doc.(type) {
	case map[string]any:
		for _, key := range k.Passing {
			delete(v, key)
		}
		for _, inner := range v {
			k.settle(inner)
		}
	case []any:
		for _, inner := range v {
			k.settle(inner)
		}
	}
}

// CheckKept holds a request type to what request.keep_connection promises
// of every type: scrapes use one connection and read the same document as
// without the key; one that the server closed, before a scrape or as it
// asks, is replaced within the scrape; scrapes at the same time do not mix;
// and the exporter's shutdown leaves no connection open. Without the key,
// each scrape makes a connection and leaves none.
func CheckKept(t *testing.T, k Kept) {
	t.Helper()
	fetch.CloseConnections()
	t.Cleanup(fetch.CloseConnections)
	relay := NewRelay(t, k.Server)
	many := max(k.Many, 1)
	scrape := func(c *model.Collector, when string) string {
		t.Helper()
		doc, err := k.scrape(t.Context(), c, relay.Addr)
		if err != nil {
			t.Fatalf("a scrape %s failed: %v", when, err)
		}
		return doc
	}
	made := func(when string, want int) {
		t.Helper()
		if got := relay.Made(); got != want {
			t.Fatalf("%s, %d connections were made, want %d", when, got, want)
		}
	}
	counted := func(open, count int) {
		t.Helper()
		var o int
		var m uint64
		waitFor(t, fmt.Sprintf("%d connections counted open and %d made", open, count), func() bool {
			o, m = fetch.CollectorConnections(k.Collector.Request.Type, k.Collector.Name)
			return o == open && m == uint64(count) //nolint:gosec // a few
		})
	}

	own := *k.Collector
	own.Request.KeepConnection = false
	alone := scrape(&own, "without keep_connection")
	scrape(&own, "without keep_connection")
	before := relay.Made()
	if before < 2*many {
		t.Errorf("two scrapes without keep_connection made %d connections", before)
	}
	waitFor(t, "the connections of scrapes without keep_connection to close", func() bool { return relay.Open() == 0 })
	counted(0, 0)

	for i := range 4 {
		if kept := scrape(k.Collector, "with keep_connection"); kept != alone {
			t.Fatalf("scrape %d on a kept connection read\n%s\nand one on its own\n%s", i, kept, alone)
		}
	}
	made("after four scrapes", before+many)
	counted(many-k.Ended+k.Beside, many-k.Ended+k.Beside)

	relay.Cut()
	counted(k.Beside, many-k.Ended+k.Beside)
	if doc := scrape(k.Collector, "after the server closed the connection"); doc != alone {
		t.Errorf("a scrape after the server closed the connection read\n%s", doc)
	}
	made("after the server closed the connection", before+2*many)

	relay.CutAtNext()
	if doc := scrape(k.Collector, "as the server closed the connection"); doc != alone {
		t.Errorf("a scrape as the server closed the connection read\n%s", doc)
	}
	scrape(k.Collector, "after it")
	made("after the server closed the connection as a scrape asked", before+3*many)

	var all sync.WaitGroup
	for range 6 {
		all.Go(func() {
			for range 15 {
				doc, err := k.scrape(t.Context(), k.Collector, relay.Addr)
				if err != nil || doc != alone {
					t.Errorf("a scrape beside others read %s, %v", doc, err)
					return
				}
			}
		})
	}
	all.Wait()
	if got := relay.Made(); got > before+(3+6)*many {
		t.Errorf("six scrapes at a time made %d connections", got-before-3*many)
	}

	fetch.CloseConnections()
	waitFor(t, "every connection to close at shutdown", func() bool { return relay.Open() == 0 })
}

// CheckKeptLogin has a kept connection replaced once change has changed the
// file of a credential, and not before.
func CheckKeptLogin(t *testing.T, k Kept, change func()) {
	t.Helper()
	fetch.CloseConnections()
	t.Cleanup(fetch.CloseConnections)
	relay := NewRelay(t, k.Server)
	for i, want := range []int{1, 1, 2, 2} {
		if i == 2 {
			change()
		}
		if _, err := k.scrape(t.Context(), k.Collector, relay.Addr); err != nil {
			t.Fatalf("scrape %d failed: %v", i, err)
		}
		if got := relay.Made(); got != want*max(k.Many, 1) {
			t.Fatalf("after scrape %d, %d connections were made, want %d", i, got, want)
		}
	}
}

// CheckKeptFields has a request type refuse idle_timeout without
// keep_connection.
func CheckKeptFields(t *testing.T, c model.Collector) {
	t.Helper()
	second := model.Duration(time.Second)
	c.Request.KeepConnection, c.Request.IdleTimeout = false, &second
	if err := fetch.ValidateRequest(&c); err == nil || !strings.Contains(err.Error(), "request.idle_timeout without request.keep_connection") {
		t.Errorf("idle_timeout alone: %v", err)
	}
	c.Request.KeepConnection = true
	if err := fetch.ValidateRequest(&c); err != nil {
		t.Errorf("idle_timeout with keep_connection: %v", err)
	}
}

// waitFor waits for a condition that a server or a close in the background
// brings about.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
