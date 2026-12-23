package fetchtest

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
)

// Relay is a TCP relay to a server, which counts the connections made
// through it and cuts them as a server that closes them does.
type Relay struct {
	Addr string

	mu    sync.Mutex
	conns map[net.Conn]*relayed
	made  int
}

// relayed is what is to become of a connection: cut closes it once the
// client sends anything more, halve once the server's next answer has begun,
// and silent has it pass nothing on, and say nothing, for good.
type relayed struct{ cut, halve, silent atomic.Bool }

// NewRelay relays to upstream until the test ends.
func NewRelay(t testing.TB, upstream string) *Relay {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &Relay{Addr: listener.Addr().String(), conns: map[net.Conn]*relayed{}}
	var serving sync.WaitGroup
	serving.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			fate := &relayed{}
			r.mu.Lock()
			r.conns[conn] = fate
			r.made++
			r.mu.Unlock()
			serving.Go(func() { r.relay(conn, upstream, fate) })
		}
	})
	t.Cleanup(func() {
		_ = listener.Close()
		r.Cut()
		serving.Wait()
	})
	return r
}

func (r *Relay) relay(conn net.Conn, upstream string, fate *relayed) {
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
		defer func() { _ = conn.Close() }()
		answer := make([]byte, 32<<10)
		for {
			n, err := server.Read(answer)
			if err != nil {
				return
			}
			switch {
			case fate.silent.Load():
				continue
			case fate.halve.Load():
				_, _ = conn.Write(answer[:n/2])
				return
			}
			if _, err := conn.Write(answer[:n]); err != nil {
				return
			}
		}
	}()
	buffer := make([]byte, 32<<10)
	for {
		n, err := conn.Read(buffer)
		if err != nil || fate.cut.Load() {
			break
		}
		if fate.silent.Load() {
			continue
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

// each does what to every connection open.
func (r *Relay) each(what func(net.Conn, *relayed)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for conn, fate := range r.conns {
		what(conn, fate)
	}
}

// Cut closes every connection.
func (r *Relay) Cut() { r.each(func(conn net.Conn, _ *relayed) { _ = conn.Close() }) }

// Reset resets every connection, as a server does that was killed with
// something unread.
func (r *Relay) Reset() {
	r.each(func(conn net.Conn, _ *relayed) {
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetLinger(0)
		}
		_ = conn.Close()
	})
}

// CutAtNext closes each connection once the client sends anything more on
// it.
func (r *Relay) CutAtNext() { r.each(func(_ net.Conn, fate *relayed) { fate.cut.Store(true) }) }

// CutMidAnswer closes each connection in the middle of the next answer.
func (r *Relay) CutMidAnswer() { r.each(func(_ net.Conn, fate *relayed) { fate.halve.Store(true) }) }

// Silence has every connection pass nothing on any more and stay open, as
// one that a firewall forgot. The connections made after it work.
func (r *Relay) Silence() { r.each(func(_ net.Conn, fate *relayed) { fate.silent.Store(true) }) }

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
	// Settles is how long after a scrape met a connection that ended the
	// next comes (CheckReopens).
	Settles time.Duration
}

func (k Kept) scrape(ctx context.Context, c *model.Collector, addr string) (string, error) {
	return k.scrapeWithin(ctx, c, addr, 2*time.Minute)
}

func (k Kept) scrapeWithin(ctx context.Context, c *model.Collector, addr string, most time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, most)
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

	// However else a connection ends, the scrape that meets it asks on a
	// new one.
	for how, end := range map[string]func(){"reset it": relay.Reset, "closed it in the middle of an answer": relay.CutMidAnswer} {
		end()
		for range 2 {
			if doc := scrape(k.Collector, "after the server "+how); doc != alone {
				t.Errorf("a scrape after the server %s read\n%s", how, doc)
			}
		}
	}
	// One that says nothing any more costs the scrape that waits on it, and
	// no other.
	relay.Silence()
	if _, err := k.scrapeWithin(t.Context(), k.Collector, relay.Addr, 300*time.Millisecond); err == nil {
		t.Error("a scrape on a connection that went silent read a document")
	}
	for range 2 {
		if doc := scrape(k.Collector, "after one whose connection went silent"); doc != alone {
			t.Errorf("a scrape after one whose connection went silent read\n%s", doc)
		}
	}

	// Six scrapes that take turns on one connection each wait for the five
	// others; under the race detector on a busy machine fewer rounds of it
	// are enough to wait for.
	rounds := alloctest.UnlessRaced(15, 5)
	atOnce := func(c *model.Collector) {
		t.Helper()
		var all sync.WaitGroup
		for range 6 {
			all.Go(func() {
				for range rounds {
					doc, err := k.scrape(t.Context(), c, relay.Addr)
					if err != nil || doc != alone {
						t.Errorf("a scrape beside others read %s, %v", doc, err)
						return
					}
				}
			})
		}
		all.Wait()
	}
	before = relay.Made()
	atOnce(k.Collector)
	if got := relay.Made() - before; got > 6*many {
		t.Errorf("six scrapes at a time made %d connections", got)
	}
	// With one connection to a target they take turns on it, a scrape that
	// uses several too.
	one := 1
	single := *k.Collector
	single.Request.Connections = &model.Connections{MaxPerTarget: &one}
	before = relay.Made()
	atOnce(&single)
	if got := relay.Made() - before; k.Ended == 0 && got > many {
		t.Errorf("six scrapes at a time with max_per_target 1 made %d connections, want %d", got, many)
	}
	if waited, failed := fetch.CollectorConnectionLimit(k.Collector.Request.Type, k.Collector.Name); waited == 0 || failed != 0 {
		t.Errorf("%d scrapes are counted that waited at max_per_target and %d that failed", waited, failed)
	}

	fetch.CloseConnections()
	waitFor(t, "every connection to close at shutdown", func() bool { return relay.Open() == 0 })
}

// CheckReopens has a request type that keeps connections its own way make
// another once the server ended one, however it did: the scrape that meets
// the end may fail, and the next one works. relay is to the server, and
// Collector and Target are all k needs, and Settles.
func CheckReopens(t *testing.T, relay *Relay, k Kept) {
	t.Helper()
	t.Cleanup(fetch.CloseConnections)
	for _, end := range []struct {
		how string
		end func()
	}{{"closed", relay.Cut}, {"reset", relay.Reset}, {"closed as a scrape asks", relay.CutAtNext}, {"closed in the middle of an answer", relay.CutMidAnswer}, {"silent", relay.Silence}} {
		if _, err := k.scrape(t.Context(), k.Collector, relay.Addr); err != nil {
			t.Fatalf("a scrape before the connection was %s failed: %v", end.how, err)
		}
		made := relay.Made()
		if _, err := k.scrape(t.Context(), k.Collector, relay.Addr); err != nil || relay.Made() != made {
			t.Fatalf("a second scrape made %d more connections, %v; want it on the first's", relay.Made()-made, err)
		}
		end.end()
		_, met := k.scrapeWithin(t.Context(), k.Collector, relay.Addr, time.Second)
		time.Sleep(k.Settles)
		if _, err := k.scrapeWithin(t.Context(), k.Collector, relay.Addr, 10*time.Second); err != nil {
			t.Errorf("the scrape after the one that met a connection %s (%v) failed too: %v", end.how, met, err)
		}
		if relay.Made() == made {
			t.Errorf("no connection was made after one was %s", end.how)
		}
	}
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
	less, two := -1, 2
	for want, conns := range map[string]*model.Connections{
		"request.connections.max_per_target must not be negative":      {MaxPerTarget: &less},
		"request.connections.max_idle_per_target must not be negative": {MaxIdlePerTarget: &less},
		"request.connections.max_targets, which only the sql type":     {MaxTargets: &two},
		"request.connections.idle_timeout, which only the sql type":    {IdleTimeout: &second},
	} {
		c.Request.Connections = conns
		if err := fetch.ValidateRequest(&c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q: %v", want, err)
		}
		target := &model.StaticTarget{Name: "t", Collector: c.Name, Request: model.TargetRequestConfig{Connections: conns}}
		if err := fetch.CheckTargetRequest(target, &c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("of a static target, want %q: %v", want, err)
		}
	}
	c.Request.Connections = &model.Connections{MaxPerTarget: &two, MaxIdlePerTarget: new(int)}
	target := &model.StaticTarget{Name: "t", Collector: c.Name, Request: model.TargetRequestConfig{Connections: c.Request.Connections}}
	if err := cmp.Or(fetch.ValidateRequest(&c), fetch.CheckTargetRequest(target, &c)); err != nil {
		t.Errorf("connections with keep_connection: %v", err)
	}
	c.Request.KeepConnection, c.Request.IdleTimeout = false, nil
	if err := fetch.ValidateRequest(&c); err == nil || !strings.Contains(err.Error(), "request.connections without request.keep_connection") {
		t.Errorf("connections alone: %v", err)
	}
	c.Request.Connections = nil
	if err := fetch.CheckTargetRequest(target, &c); err == nil || !strings.Contains(err.Error(), "has no request.keep_connection") {
		t.Errorf("a static target's connections alone: %v", err)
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
