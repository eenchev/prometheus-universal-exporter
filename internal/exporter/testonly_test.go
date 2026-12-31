package exporter

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// Put stores a private copy of set under key, which readers then share, fresh for ttl and then kept
// stale for StaleIfError more. When both are zero the collector does not
// cache and nothing is stored.
func (c *responseCache) Put(key, collector string, set model.MetricSet, ttl, staleIfError time.Duration, maxEntries int, now time.Time) {
	c.PutFor(configRead{}, key, collector, set, 0, nil, 0, ttl, staleIfError, maxEntries, now)
}

// cloneMetricSet returns a deep copy of in, which a test may change without
// affecting in.
func cloneMetricSet(in model.MetricSet) model.MetricSet {
	out := model.MetricSet{Metrics: make([]model.Metric, 0, len(in.Metrics)), Partial: in.Partial}
	for _, metric := range in.Metrics {
		out.Metrics = append(out.Metrics, model.CloneMetric(metric))
	}
	return out
}

// probeCacheKey is probeCacheKeyWith of the collector's fingerprint, for the
// tests.
func probeCacheKey(c *model.Collector, target string, query url.Values, forwarded http.Header, own ...string) string {
	return probeCacheKeyWith(collectorFingerprint(c), c, target, query, forwarded, own...)
}

// forgetCollectors drops what is remembered about collectors a reload removed
// or changed.
func (f *failureLog) forgetCollectors(names map[string]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgetCollectorsLocked(names)
}

// otlpMetricsOf is otlpMetricsWith without the sources, for the tests.
func otlpMetricsOf(resource otlpResourceSet, now string, start func(m model.Metric, at string) string) ([]otlpMetric, []otlpNameClash) {
	return otlpMetricsWith(resource, now, start, nil)
}

// otlpMetrics is otlpMetricsOf of a set alone, for the tests.
func otlpMetrics(set model.MetricSet, now string, start func(m model.Metric, at string) string) []otlpMetric {
	out, _ := otlpMetricsOf(otlpResourceSet{Set: set}, now, start)
	return out
}

// encodeOTLP renders the payload as JSON, gzipped unless compression is none.
func encodeOTLP(payload otlpPayload, compression string) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return compressOTLP(raw, compression)
}

// add queues a trace's spans, or drops and counts them all when they do not
// fit under limit.
func (t *otlpTraces) add(spans []otlpQueuedSpan, limit int) {
	_ = t.addWhileOn(spans, limit, nil)
}

// decideTrace is decideTraceOf of a trace of its own, or the caller's, for
// the tests.
func decideTrace(cfg model.OTLPConfig, elapsed time.Duration, failed bool, parent traceParent) traceDecision {
	id := parent.traceID
	if !parent.ok {
		id = newTraceID()
	}
	return decideTraceOf(cfg, elapsed, failed, parent, id)
}

// newProbeTrace is newProbeTraceOf without the log records, for the tests.
func newProbeTrace(ctx context.Context) (context.Context, *probeTrace) {
	return newProbeTraceOf(ctx, nil, "")
}

// do runs work for key, or joins the run already in flight for it. shared
// reports whether the result came from another caller's run. err is only this
// caller's own context ending while it waited; the work's failures are in the
// result.
func (f *probeFlights) do(ctx context.Context, key flightKey, work func(context.Context) *probeResult) (result *probeResult, shared bool, err error) {
	result, shared, _, err = f.doTraced(ctx, key, false, work)
	return result, shared, err
}

// inFlight reports how many distinct probes are running, for tests.
func (f *probeFlights) inFlight() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.flights)
}

// dropCollectors removes the cached results of the named collectors, and
// reports how many.
func (c *responseCache) dropCollectors(names map[string]bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dropCollectorsLocked(names)
}

// statsFor returns the statistics of one request, creating them on first use.
// It returns nil once the limit is reached, so a caller updating a new request
// simply records nothing while requests already tracked keep updating.
func (t *requestTracker) statsFor(key requestKey) *serverStats {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.adoptLocked(key, newServerStats(t.now()))
}

// existing returns the statistics of a request already tracked, marking it
// used, or nil when the request is not tracked.
func (t *requestTracker) existing(key requestKey) *serverStats {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.existingLocked(key)
}

// selfMetricNames lists the per-collector families in exposition order.
func selfMetricNames() []string {
	names := make([]string, 0, len(selfMetricDescriptors))
	for _, d := range selfMetricDescriptors {
		names = append(names, d.Name)
	}
	return names
}

// heldBy is how many slots collector holds, for the tests.
func (s *staticSlots) heldBy(collector string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[collector]
}

// scrapeTarget is scrapeTargetSince at the generation cfg is in force at,
// if it is, for the tests.
func (s *Server) scrapeTarget(ctx context.Context, cfg *model.Config, target model.StaticTarget) {
	s.scrapeTargetSince(ctx, cfg, s.generationOf(cfg), target)
}

// plan is planFollowed without a followed configuration, for the tests.
func (s *targetSchedule) plan(cfg *model.Config, targets []model.StaticTarget, now time.Time) (due, skipped []dueTarget, next time.Time) {
	return s.planFollowed(cfg, targets, nil, now)
}

// statusRefreshText is d as the page and its URL write it
// (pagekit.RefreshText).
func statusRefreshText(d time.Duration) string { return pagekit.RefreshText(d) }

// generationOf is the generation of cfg when it is the configuration in
// force, and noGeneration when it is not: for a caller that has just read
// cfg and did not read its generation with it.
func (s *Server) generationOf(cfg *model.Config) uint64 {
	if followed := s.reconcile(); followed.config == cfg {
		return followed.generation
	}
	return noGeneration
}

// namedSet is a target's result, for the tests of what the static targets
// endpoint makes of it.
type namedSet struct {
	name string
	set  model.MetricSet
}

// mergedStaticTargets is the series the endpoint would serve of results.
func (s *Server) mergedStaticTargets(results []namedSet) model.MetricSet {
	stored := make([]*storedResult, 0, len(results))
	for _, result := range results {
		stored = append(stored, storeStaticResult(result.name, nil, &result.set, time.Time{}))
	}
	return s.mergeStaticTargets(stored).metricSet(time.Time{})
}

// SetDebug puts level in web.ui of the configuration in force, as an
// exporter that started with it has it. The configuration is the test's
// own; call it before the server is used, and again after a reload.
func (s *Server) SetDebug(level DebugLevel) {
	ui := &s.manager.Get().Web.UI
	ui.Debug = level.String()
	s.dangerous.open.Store(level == DebugDangerous)
	s.dangerous.last = *ui
}

// SetStatusRefresh puts d in web.ui of the configuration in force.
func (s *Server) SetStatusRefresh(d time.Duration) {
	s.manager.Get().Web.UI.StatusRefresh = statusRefreshText(d)
}
