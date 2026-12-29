package exporter

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
)

// A read of the verbose self-metrics with more static targets than the
// tracker holds goes through the tracked requests at most once, however many
// of the static targets are left over: the tracker full of probed requests,
// then of static ones, and an hour later with the probed ones idle. Each
// static target left over was offered to the tracker, and each offer went
// through every request tracked, a thousand times a thousand at each read.
func TestAReadOfTheVerboseSelfMetricsGoesThroughTheTrackedRequestsAtMostOnce(t *testing.T) {
	var scans atomic.Int64
	count := func() { scans.Add(1) }
	t.Cleanup(requestsScannedHook.Set(count))

	tracker := newRequestTracker()
	now := time.Unix(1_700_000_000, 0)
	tracker.now = func() time.Time { return now }
	for i := range VerboseRequestSeriesLimit {
		tracker.statsFor(requestKey{Collector: "probed", URL: fmt.Sprintf("http://probed/%d", i), Method: "GET"})
	}
	static := map[requestKey]bool{}
	for i := range alloctest.UnlessRaced(2*VerboseRequestSeriesLimit, VerboseRequestSeriesLimit+100) {
		static[requestKey{Collector: "static", URL: fmt.Sprintf("http://static/%d", i), Method: "GET"}] = true
	}
	read := func(at string, wantStatic int) {
		t.Helper()
		scans.Store(0)
		tracker.setStatic(static)
		tracker.expire()
		samples, capped := tracker.Snapshot()
		got := 0
		for _, sample := range samples {
			if sample.Key.Collector == "static" {
				got++
			}
		}
		if got != wantStatic || len(samples) != VerboseRequestSeriesLimit || !capped {
			t.Fatalf("%s: %d requests tracked, %d static, capped=%v; want the tracker full with %d static", at, len(samples), got, capped, wantStatic)
		}
		if n := scans.Load(); n > 1 {
			t.Fatalf("%s: the read went through the tracked requests %d times, want at most once", at, n)
		}
	}
	read("full of probed requests", 0)
	read("full of probed requests, again", 0)
	now = now.Add(VerboseRequestIdleExpiry + time.Second)
	read("with the probed requests idle", VerboseRequestSeriesLimit)
	read("full of static requests", VerboseRequestSeriesLimit)
	now = now.Add(VerboseRequestIdleExpiry + time.Second)
	read("full of static requests an hour later", VerboseRequestSeriesLimit)
}
