//go:build (linux || darwin) && (!select_request_types || request_type_http)

package exporter

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// The bound of all connections under load (internal/fetch/socketbudget.go):
// the exporter of connectionbudget_http_test.go, asked for several times more
// connections at once than it may make.

const (
	// limitFiles is how many files the exporter may have open, so it may
	// have half as many connections to targets.
	limitFiles       = 144
	limitConnections = limitFiles / 2
	// limitProbes is how many probes are in progress at a time. Each has a
	// connection to the exporter, so they are fewer than its other half.
	limitProbes = 40
	// limitItems is how many requests each fan-out makes at once.
	limitItems = 16
	// limitFanOuts is how many targets the fan-outs have: probes of one at
	// the same time share their requests.
	limitFanOuts = 24
)

// limitKinds make kinds only this test has, beside budgetKinds.
var limitKinds []func(t *testing.T) []*budgetKind

// limitFanOut is an http collector whose probes each make limitItems
// requests at once, to a name, of a server slow enough that they add up.
func limitFanOut(t *testing.T) *budgetKind {
	t.Helper()
	kind := &budgetKind{name: "fan_out", held: newHeldAnswers()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/list":
			items := make([]string, limitItems)
			for i := range items {
				items[i] = strconv.Itoa(i)
			}
			_, _ = io.WriteString(w, "["+strings.Join(items, ",")+"]")
		case "/item/hold":
			kind.held.wait(r.Context().Done())
			_, _ = io.WriteString(w, "1")
		default:
			time.Sleep(10 * time.Millisecond)
			_, _ = io.WriteString(w, "1")
		}
	}))
	t.Cleanup(server.Close)
	kind.server = server.Listener.Addr().String()
	kind.request = fmt.Sprintf("type: http\n      path: /list\n      extract:\n        items: {json: .}\n      then:\n        - name: item\n          for_each: items\n          path: /item/{{param_hold:value}}\n          query: {n: '{{each}}'}\n          concurrency: %d\n    answer: all", limitItems)
	kind.metric, kind.series = "expression: '[.item[].body] | add'", fmt.Sprintf("fan_out_value %d", limitItems)
	kind.target = func(addr string) string { return "http://" + strings.Replace(addr, "127.0.0.1", "localhost", 1) }
	return kind
}

// selfMetric is the value of a self-metric without labels.
func (x *budgetExporter) selfMetric(t *testing.T, name string) int {
	t.Helper()
	text, err := x.get(http.MethodGet, "/self-metrics")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(text, "\n") {
		if value, ok := strings.CutPrefix(line, name+" "); ok {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatal(err)
			}
			return int(n)
		}
	}
	t.Fatalf("no %s in the self-metrics", name)
	return 0
}

// An exporter that is asked for several times more connections than it may
// make, by probes of every type and fan-outs of many requests, while its
// configuration is reloaded, never runs out of files: every probe that has
// the time to wait for a connection is answered, one that has not fails
// saying why, /health is answered all the while, and afterwards nothing is
// open that is not counted.
func TestTheExporterKeepsToItsFilesUnderLoad(t *testing.T) {
	tier.Slow(t)
	type target struct {
		kind  *budgetKind
		relay *budgetRelay
	}
	fanOut := limitFanOut(t)
	kinds := []*budgetKind{fanOut}
	for _, of := range append(append([]func(*testing.T) []*budgetKind{}, budgetKinds...), limitKinds...) {
		kinds = append(kinds, of(t)...)
	}
	var targets []target
	for _, kind := range kinds {
		var addrs []string
		for range map[bool]int{true: limitFanOuts, false: 4}[kind == fanOut] {
			relay := newBudgetRelay(t, kind.server, nil)
			targets, addrs = append(targets, target{kind, relay}), append(addrs, relay.addr)
		}
		if kind.reached != nil {
			kind.reached(addrs)
		}
	}
	x := startBudgetExporter(t, budgetConfig(kinds, 0), limitFiles)
	before := x.filesAtRest(t)
	if most := x.selfMetric(t, "http_exporter_connections_max"); most != limitConnections {
		t.Fatalf("the exporter may have %d connections open, want %d", most, limitConnections)
	}

	loaded := make(chan struct{})
	var beside sync.WaitGroup
	every := func(what string, wait time.Duration, do func() error) {
		beside.Go(func() {
			for {
				if err := do(); err != nil {
					t.Errorf("%s: %v", what, err)
					return
				}
				select {
				case <-loaded:
					return
				case <-time.After(wait):
				}
			}
		})
	}
	reloads := 0
	every("a reload", 20*time.Millisecond, func() error {
		reloads++
		if err := os.WriteFile(x.path, []byte(budgetConfig(kinds, reloads/2)), 0o600); err != nil {
			return err
		}
		_, err := x.get(http.MethodPost, "/-/reload")
		return err
	})
	slowest := time.Duration(0)
	every("/health", 5*time.Millisecond, func() error {
		began := time.Now()
		_, err := x.get(http.MethodGet, "/health")
		slowest = max(slowest, time.Since(began))
		return err
	})
	mostOpen, mostWaiting, mostFiles := 0, 0, 0
	every("the self-metrics", 10*time.Millisecond, func() error {
		mostOpen = max(mostOpen, x.selfMetric(t, "http_exporter_connections_open"))
		mostWaiting = max(mostWaiting, x.selfMetric(t, "http_exporter_connections_waiting"))
		mostFiles = max(mostFiles, x.files(t))
		return nil
	})
	failed := atomic.Int64{}
	work := make(chan target)
	var load sync.WaitGroup
	for range limitProbes {
		load.Go(func() {
			for one := range work {
				if failed.Load() >= 5 {
					continue
				}
				if err := x.probe(one.kind, one.relay, false); err != nil {
					failed.Add(1)
					t.Error(err)
				}
			}
		})
	}
	asked := 0
	for range alloctest.UnlessRaced(8, 2) {
		for _, i := range rand.Perm(len(targets)) { //nolint:gosec // G404: an order, no secret
			// Every other probe is a fan-out.
			work <- targets[i]
			work <- targets[asked/2%limitFanOuts]
			asked += 2
		}
	}
	close(work)
	load.Wait()
	close(loaded)
	beside.Wait()
	t.Logf("%d probes, %d reloads: at most %d connections of %d, %d waiting, %d files of %d; /health within %s", asked, reloads, mostOpen, limitConnections, mostWaiting, mostFiles, limitFiles, slowest)
	if mostOpen > limitConnections {
		t.Errorf("%d connections were open, more than the %d there may be", mostOpen, limitConnections)
	}
	if mostWaiting == 0 {
		t.Error("no connection was waited for, so the load does not test the bound")
	}

	// Fan-outs that are not answered take every connection. Then a probe
	// that can wait does, and one that cannot fails, naming the limit.
	var probes sync.WaitGroup
	for i := range limitConnections/limitItems + 1 {
		probes.Go(func() {
			if err := x.probe(fanOut, targets[i].relay, true); err != nil {
				t.Errorf("held in progress: %v", err)
			}
		})
	}
	release := sync.OnceFunc(func() {
		close(fanOut.held.free)
		probes.Wait()
	})
	t.Cleanup(release)
	testutil.WaitFor(t, "every connection to be in use", func() bool { return fanOut.held.waiting.Load() >= limitConnections-1 })
	var refused sync.WaitGroup
	for i := limitFanOuts; i < len(targets); i += 4 {
		one := targets[i]
		refused.Go(func() {
			query := url.Values{"collector": {one.kind.name}, "target": {one.relay.addr}, "timeout": {"300ms"}}
			if one.kind.target != nil {
				query.Set("target", one.kind.target(one.relay.addr))
			}
			if _, err := x.get(http.MethodGet, "/probe?"+query.Encode()); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d connections open", limitConnections)) {
				t.Errorf("a probe of %s that got no connection: %v", one.kind.name, err)
			}
		})
	}
	refused.Wait()
	if n := x.selfMetric(t, "http_exporter_connection_wait_failures_total"); n == 0 {
		t.Error("the probes without a connection are not counted")
	}
	if _, err := x.get(http.MethodGet, "/health"); err != nil {
		t.Errorf("/health with every connection in use: %v", err)
	}
	probes.Go(func() {
		other := targets[limitFanOuts]
		if err := x.probe(other.kind, other.relay, false); err != nil {
			t.Errorf("a probe that waited: %v", err)
		}
	})
	testutil.WaitFor(t, "the probe to wait", func() bool { return x.selfMetric(t, "http_exporter_connections_waiting") > 0 })
	release()

	// What is open beside what was at first is counted, and the idle
	// connections are within their own bound. sql, ssh and mqtt have limits
	// of their own.
	files, open := 0, 0
	testutil.WaitFor(t, "every connection open to be counted", func() bool {
		files, open = x.files(t)-before, x.selfMetric(t, "http_exporter_connections_open")
		return files == open && open <= limitConnections
	})
	t.Logf("%d files at first, %d connections now", before, open)
	if logs := x.logs(t); strings.Contains(logs, syscall.EMFILE.Error()) || strings.Contains(logs, "panic") {
		t.Errorf("the exporter ran out of files, or panicked:\n%s", logs)
	}
}
