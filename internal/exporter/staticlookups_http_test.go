//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// A scrape of a static target that ends asks whether its target is in force
// where the names of the file followed are noted, and a read of the verbose
// self-metrics finds the collector of every static target where the
// configuration followed keeps its place (statictargetsendpoint.go,
// requeststats.go). The tests here hold that both are told what going
// through the targets and the collectors told them, through reloads too,
// and, by counting the times either is gone through and never by time, that
// neither is gone through for a scrape or for a read.

// A scrape of a static target and a read of the verbose self-metrics look
// nothing up by going through the targets or the collectors. Of 60
// collectors with a static target each and verbose self-metrics, of 240,
// and of 60 with five targets each (12, 48 and 12 under the race
// detector): the first read of the self-metrics goes through the
// collectors of the configuration the exporter started with once, to note
// where each is by its name, and the next not at all, where each read went
// through them once for every static target; the scrape of the last static
// target goes through the targets not at all when it ends, where it went
// through them once, and neither does a read of the static targets
// endpoint that names that target, which did so once too. A reload that
// removes half the collectors and adds as many, their targets with them,
// goes through the collectors of its configuration once and through the
// targets of its file once, to note their names, and the read, the scrape
// and the named read after it go through neither. The requests the read
// finds for the static targets are one for each collector.
func TestAScrapeAndAVerboseReadGoThroughNeitherTheTargetsNorTheCollectors(t *testing.T) {
	tier.Slow(t)
	testutil.CaptureLogs(t)
	target := testutil.Serving(t, "text/plain", "value=42\n")
	collectors, targets := countCollectorScans(t), countTargetScans(t)
	// counting runs do and says how many times the collectors and the
	// targets were gone through meanwhile.
	counting := func(do func()) (int64, int64) {
		collectors.Store(0)
		targets.Store(0)
		do()
		return collectors.Load(), targets.Load()
	}
	n := alloctest.UnlessRaced(60, 12)
	for _, size := range []struct{ collectors, each int }{{n, 1}, {4 * n, 1}, {n, 5}} {
		what := fmt.Sprintf("%d collectors with %d static targets each", size.collectors, size.each)
		names := [2][]string{followBenchNames(0, size.collectors), followBenchNames(size.collectors/2, size.collectors)}
		const verbose = "web:\n  self_metrics:\n    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}\n"
		documents := [2]string{verbose + cachedDocument(names[0]...), verbose + cachedDocument(names[1]...)}
		files := [2]string{targetsOfEach(names[0], size.each, target.URL), targetsOfEach(names[1], size.each, target.URL)}
		r := newReloadable(t, documents[0], files[0])
		// look is a read of the verbose self-metrics, the scrape of the
		// last static target and a read of the static targets endpoint that
		// names it, each with the times it went through the collectors and
		// the targets.
		look := func(when string, readCollectors int64) {
			t.Helper()
			byCollectors, byTargets := counting(func() { selfMetrics(t, r.server) })
			if byCollectors != readCollectors || byTargets != 0 {
				t.Errorf("%s, %s: a read of the verbose self-metrics went through the collectors %d times and the targets %d times, want %d and not at all", what, when, byCollectors, byTargets, readCollectors)
			}
			// The targets of a collector, all at one address, share a request.
			if got := r.server.staticRequestKeys(); len(got) != size.collectors {
				t.Errorf("%s, %s: the static targets have %d requests, want %d, one for each collector", what, when, len(got), size.collectors)
			}
			followed := r.server.followedInForce()
			static := staticTargetsOf(followed.targets)
			last := static[len(static)-1]
			byCollectors, byTargets = counting(func() {
				r.server.scrapeTargetSince(context.Background(), followed.config, followed.generation, last)
			})
			if len(publishedOf(r.server, last.Name)) == 0 {
				t.Fatalf("%s, %s: the scrape of the last static target published nothing", what, when)
			}
			if byCollectors != 0 || byTargets != 0 {
				t.Errorf("%s, %s: the scrape of the last static target went through the collectors %d times and the targets %d times, want neither at all", what, when, byCollectors, byTargets)
			}
			byCollectors, byTargets = counting(func() {
				if named := probeOnce(t, r.server, r.server.staticTargetsEndpoint()+"?"+staticTargetsParam+"="+last.Name, nil); named.Code != http.StatusOK || !strings.Contains(named.Body.String(), `static_target="`+last.Name+`"`) {
					t.Fatalf("%s, %s: the read of the static targets endpoint that names the last target was answered %d: %s", what, when, named.Code, named.Body)
				}
			})
			if byCollectors != 0 || byTargets != 0 {
				t.Errorf("%s, %s: a read of the static targets endpoint that names a target went through the collectors %d times and the targets %d times, want neither at all", what, when, byCollectors, byTargets)
			}
		}
		look("at the start", 1)
		look("at the start, again", 0)
		for reload := 1; reload <= 2; reload++ {
			byCollectors, byTargets := counting(func() { r.reloadBoth(documents[reload%2], files[reload%2]) })
			if byCollectors != 1 || byTargets != 1 {
				t.Errorf("%s: reload %d went through the collectors %d times and the targets %d times, want each once", what, reload, byCollectors, byTargets)
			}
			look(fmt.Sprintf("after reload %d", reload), 0)
		}
	}
}

// countTargetScans counts, until the test ends, the times the targets of a
// static target file are gone through, to tell whether one has a name or to
// note the names they have (targetsScannedHook).
func countTargetScans(t *testing.T) *atomic.Int64 {
	t.Helper()
	scans := &atomic.Int64{}
	hook := func() { scans.Add(1) }
	t.Cleanup(targetsScannedHook.Set(hook))
	return scans
}
