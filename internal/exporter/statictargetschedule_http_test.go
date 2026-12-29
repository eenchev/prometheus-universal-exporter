//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// The loop scrapes each target on its own interval and queues the results,
// with no export running: the export does not decide when targets are scraped.
//
// A scrape is counted where the loop begins it (slotWaitHook), not at the
// target: the fast target's interval of 40ms ends its scrapes too, and one
// that a machine busy enough has not sent within it is a scrape the loop
// made all the same, on the interval, which the target would not count.
func TestStaticTargetsAreScrapedOnTheirOwnIntervals(t *testing.T) {
	var fast, slow atomic.Int64
	hook := func(name string) {
		if name == "fast" {
			fast.Add(1)
		} else {
			slow.Add(1)
		}
	}
	slotWaitHook.Store(&hook)
	t.Cleanup(func() { slotWaitHook.Store(nil) })
	target := testutil.Serving(t, "", "value=1\n")
	cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, OTLP: otlpConfig("http://collector.invalid/v1/metrics")}
	if err := config.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	// Built directly: validation holds intervals to at least a second, which
	// would make this test slow.
	file := &model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{
		{Name: "fast", Collector: "text", Target: target.URL + "/fast", Interval: model.Duration(40 * time.Millisecond)},
		{Name: "slow", Collector: "text", Target: target.URL + "/slow", Interval: model.Duration(time.Hour)},
	}}
	manager := config.NewManager(cfg, "", testutil.QuietLogger(t))
	manager.SetTargets("", file)
	server := NewServer(manager, "python3", slog.Default())
	server.logger = testutil.QuietLogger(t)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.StaticScrapeLoop(ctx)
	}()
	testutil.WaitFor(t, "the fast target to be scraped several times", func() bool { return fast.Load() >= 4 })
	cancel()
	<-done
	if got := slow.Load(); got > 1 {
		t.Errorf("the hourly target was scraped %d times", got)
	}
	if results := server.staticTargetResults(); len(results) == 0 || results[0].name != "fast" {
		t.Errorf("the scrapes published %+v, want the fast target's result for the static targets endpoint", results)
	}
	// Neither target sets export_via_otlp, so nothing waits for an export.
	if _, ok := pendingValue(server, "http_exporter_target_up"); ok {
		t.Error("a target without export_via_otlp was queued for OTLP")
	}
}

// The export loop only delivers: it scrapes no target.
//
// The loop is stopped while it exports every 20ms, so the export in flight
// then is cut short, as the loop's stop cuts one (§ 42.1a): the last export
// at shutdown, FlushOTLP's, sends its data. The endpoint may then read a
// body that broke off, which is no export and fails nothing; only exports
// that arrived whole are counted.
func TestTheExportLoopDoesNotScrape(t *testing.T) {
	target, requests := testutil.CountedTarget(t, http.StatusOK, "", "value=1\n")
	var exports atomic.Int64
	endpoint := testutil.OwnServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err == nil {
			exports.Add(1)
		}
	}))
	t.Cleanup(endpoint.Close)
	server := newStaticServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, OTLP: otlpConfig(endpoint.URL)},
		&model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{{Name: "t", Collector: "text", Target: target.URL}}})
	// Shorter than a configuration may set, which is 1s at the least, so a
	// few exports do not take the test seconds; set before the loop starts.
	server.manager.Get().OTLP.Interval = model.Duration(20 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.OTLPExportLoop(ctx)
	}()
	testutil.WaitFor(t, "a few exports", func() bool { return exports.Load() >= 3 })
	cancel()
	<-done
	if got := requests.Load(); got != 0 {
		t.Fatalf("the export loop scraped the target %d times", got)
	}
}

// The scrape loop scrapes at most the file's concurrency at once.
//
// The target holds every scrape that reaches it, so the scrapes that have a
// slot stay at the target for as long as the test wants, and what is counted
// there is what the loop runs at once: two are seen there when all five have
// come for a slot, and the other three have a tenth of a second to show there
// without one, which they must not. The intervals are an hour, so no scrape
// ends before its target answers, and the names are ones whose first scrape
// is due at once (soonScraped). With an interval of 300ms a scrape is ended
// by it while the target, on a machine busy enough, has not yet counted the
// scrape as over, and the scrape that takes the slot is the third there.
func TestTheScrapeLoopKeepsToTheFilesConcurrency(t *testing.T) {
	const targets = 5
	var came, inFlight, most, scraped atomic.Int64
	hook := func(string) { came.Add(1) }
	slotWaitHook.Store(&hook)
	t.Cleanup(func() { slotWaitHook.Store(nil) })
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	target := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := inFlight.Add(1)
		for {
			seen := most.Load()
			if now <= seen || most.CompareAndSwap(seen, now) {
				break
			}
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		inFlight.Add(-1)
		scraped.Add(1)
		_, _ = w.Write([]byte("value=1\n"))
	}))
	// The scrapes are let go before the target is closed, also when the test
	// fails.
	t.Cleanup(func() {
		letGo()
		target.Close()
	})
	cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}}
	if err := config.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	file := &model.StaticTargetFile{Interval: model.Duration(time.Hour), Concurrency: 2}
	for _, name := range soonScraped(t, time.Hour, targets) {
		file.Targets = append(file.Targets, model.StaticTarget{Name: name, Collector: "text", Target: target.URL, Interval: model.Duration(time.Hour)})
	}
	manager := config.NewManager(cfg, "", testutil.QuietLogger(t))
	manager.SetTargets("", file)
	server := NewServer(manager, "python3", testutil.QuietLogger(t))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.StaticScrapeLoop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		letGo()
		<-done
	})
	testutil.WaitFor(t, "every scrape to come for a slot", func() bool { return came.Load() == targets })
	testutil.WaitFor(t, "the scrapes with a slot to reach the target", func() bool { return inFlight.Load() >= 2 })
	// A scrape that did not wait for a slot would be at the target by now,
	// or shortly.
	time.Sleep(100 * time.Millisecond)
	if got := inFlight.Load(); got != 2 {
		t.Fatalf("%d scrapes are at the target while it holds them all, want the file's concurrency, 2", got)
	}
	letGo()
	testutil.WaitFor(t, "every target to be scraped", func() bool { return scraped.Load() >= targets })
	cancel()
	<-done
	if got := most.Load(); got != 2 {
		t.Fatalf("at most %d scrapes ran at once, want the file's concurrency, 2", got)
	}
}

// A collector whose targets hang cannot take every slot of the file's
// concurrency: the scrapes of another collector, due after the hung ones
// came for theirs, still find one, and are scraped while the hung ones
// hold the rest.
func TestHungTargetsOfOneCollectorLeaveASlotForAnother(t *testing.T) {
	tier.Slow(t)
	slow := testutil.HeldTarget(t, "", "value=1\n", testutil.HoldAll)
	fast, fastScraped := testutil.CountedTarget(t, http.StatusOK, "", "value=1\n")
	cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("slow", "text"), testutil.Collector("fast", "text")}}
	if err := config.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	file := &model.StaticTargetFile{Interval: model.Duration(time.Hour), Concurrency: 4}
	for _, name := range soonScraped(t, time.Hour, 6) {
		file.Targets = append(file.Targets, model.StaticTarget{Name: name, Collector: "slow", Target: slow.URL + "/hung", Interval: model.Duration(time.Hour)})
	}
	hung := func() (scrapes int) {
		for _, path := range slow.Paths() {
			if path == "/hung" {
				scrapes++
			}
		}
		return scrapes
	}
	// The fast collector's target is due a little after the hung ones.
	later := ""
	for i := 0; later == ""; i++ {
		if name := fmt.Sprintf("web_%d", i); scheduleOffset(name, min(time.Hour, firstScrapeWindow)) > 300*time.Millisecond && scheduleOffset(name, min(time.Hour, firstScrapeWindow)) < 2*time.Second {
			later = name
		}
	}
	file.Targets = append(file.Targets, model.StaticTarget{Name: later, Collector: "fast", Target: fast.URL, Interval: model.Duration(time.Hour)})
	manager := config.NewManager(cfg, "", testutil.QuietLogger(t))
	manager.SetTargets("", file)
	server := NewServer(manager, "python3", testutil.QuietLogger(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.StaticScrapeLoop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		slow.Release()
		<-done
	})
	testutil.WaitFor(t, "the hung targets to hold the slots they may", func() bool { return hung() >= 3 })
	testutil.WaitFor(t, "the other collector's target to be scraped while they hang", func() bool { return fastScraped.Load() >= 1 })
	if got := hung(); got != 3 {
		t.Errorf("%d hung scrapes hold slots of four, want three, one left for the other collector; the requests were for %q", got, slow.Paths())
	}
}

// A file that sets no concurrency has one for the targets it has: their
// scrapes may take two seconds each before one waits for a slot.
func TestStaticTargetConcurrencyFollowsTheTargets(t *testing.T) {
	file := &model.StaticTargetFile{}
	for i := range 30000 {
		file.Targets = append(file.Targets, scheduled(strconv.Itoa(i), time.Minute))
	}
	if got := file.ScrapeConcurrency(); got != 1000 {
		t.Errorf("30,000 targets a minute: %d at once, want 1000", got)
	}
	file.Targets = file.Targets[:200]
	if got := file.ScrapeConcurrency(); got != 8 {
		t.Errorf("200 targets a minute: %d at once, want 8", got)
	}
	server := newStaticServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}}, nil)
	server.staticConcurrency.Store(1000)
	for limit, want := range map[int]int{0: 1000, 5: 5} {
		if got := server.maxConcurrentStaticTrips(&model.Collector{MaxConcurrentProbes: limit}); got != want {
			t.Errorf("a collector with max_concurrent_probes %d: %d trips, want %d", limit, got, want)
		}
	}
}
