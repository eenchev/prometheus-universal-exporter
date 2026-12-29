package exporter

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A collector usually stands for one backend, or one kind of backend, and
// each probe of it is a request that backend has to answer. Coalescing
// (probeflight.go) already makes identical probes share one request. But
// probes of different targets or with different parameters each make their
// own. A burst of them, such as many targets of one collector scraped at
// the same moment or a slow backend making them pile up, would reach the
// backend with no bound at all. max_concurrent_probes bounds the trips a
// collector makes at once: its requests or file reads, with the decoding
// and transforms after them.
//
// A probe over the limit is answered 503 Service Unavailable at once, rather
// than queued behind the others: Prometheus has a scrape timeout, and an
// answer saying why beats one that never comes. A static target over the
// limit waits for a free slot within its scrape budget instead, since nothing
// is waiting on it. Probes answered from the cache or by sharing another
// probe's request make no trip and take no slot.

// DefaultMaxConcurrentProbes is the limit of a collector that sets none.
const DefaultMaxConcurrentProbes = 32

// maxConcurrentProbes is a collector's limit.
func maxConcurrentProbes(c *model.Collector) int {
	if c.MaxConcurrentProbes > 0 {
		return c.MaxConcurrentProbes
	}
	return DefaultMaxConcurrentProbes
}

// maxConcurrentStaticTrips is a collector's limit for the scrapes of static
// targets. Of a collector that sets none, as many may be made at once as the
// static target file lets, which bounds them already and shares them between
// the collectors (staticslots.go): with thousands of targets, the default
// alone would leave some waiting for a slot turn after turn.
func (s *Server) maxConcurrentStaticTrips(c *model.Collector) int {
	limit := maxConcurrentProbes(c)
	if c.MaxConcurrentProbes <= 0 {
		limit = max(limit, int(s.staticConcurrency.Load()))
	}
	return limit
}

// --probe.max-concurrent bounds the trips of every collector together, since
// each holds a response body, its decoded form and its series in memory
// while it runs: without it, many collectors each within their own limit
// could still hold more than the process has. A probe over it is answered 503
// too, and a static target scrape waits for a slot, as with a collector's
// own limit. 0 leaves the process unbounded.

// Static target scrapes waiting for a slot wait in line. A freed slot is
// handed to the first waiter it can serve: one whose collector is under its
// own limit, while the process is under --probe.max-concurrent. Waking every
// waiter to race for it instead would wake them all on every release when
// many targets wait, and a waiter whose collector is still full could keep
// one whose collector is not from ever being woken.

// tripLimiter counts the trips in progress per collector and in all.
type tripLimiter struct {
	mu       sync.Mutex
	inFlight map[string]int
	// total is the trips in progress of every collector; ceiling, when
	// positive, bounds it.
	total, ceiling int
	// waiting is the static target scrapes waiting for a slot, in the order
	// they began to wait.
	waiting []*tripWaiter
}

// tripWaiter is a scrape waiting for a slot. granted is closed once a slot
// was taken for it.
type tripWaiter struct {
	collector string
	limit     int
	granted   chan struct{}
}

// tripLimitError is a trip refused for a full limit: its collector's
// max_concurrent_probes, or --probe.max-concurrent when byExporter.
type tripLimitError struct {
	message    string
	byExporter bool
	err        error
}

func (e *tripLimitError) Error() string {
	if e.err == nil {
		return e.message
	}
	return fmt.Sprintf("%s, and none finished in time: %v", e.message, e.err)
}

func (e *tripLimitError) Unwrap() error { return e.err }

func newTripLimiter() *tripLimiter {
	return &tripLimiter{inFlight: map[string]int{}}
}

// setMax sets the process-wide limit; 0 leaves it unbounded.
func (l *tripLimiter) setMax(ceiling int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ceiling = ceiling
	l.grantLocked()
}

// fullLocked says why no slot is free for collector, nil when one is.
func (l *tripLimiter) fullLocked(collector string, limit int) *tripLimitError {
	if l.inFlight[collector] >= limit {
		return &tripLimitError{message: fmt.Sprintf("collector %s already has %d trips to its targets in progress, its max_concurrent_probes", collector, limit)}
	}
	if l.ceiling > 0 && l.total >= l.ceiling {
		return &tripLimitError{message: fmt.Sprintf("the exporter already has %d trips to targets in progress, its --probe.max-concurrent", l.ceiling), byExporter: true}
	}
	return nil
}

func (l *tripLimiter) takeLocked(collector string) {
	l.inFlight[collector]++
	l.total++
}

// tryAcquire takes a slot for a collector if one is free, or says why none
// is.
func (l *tripLimiter) tryAcquire(collector string, limit int) *tripLimitError {
	l.mu.Lock()
	defer l.mu.Unlock()
	if full := l.fullLocked(collector, limit); full != nil {
		return full
	}
	l.takeLocked(collector)
	return nil
}

// acquire waits in line for a slot until ctx ends.
func (l *tripLimiter) acquire(ctx context.Context, collector string, limit int) error {
	l.mu.Lock()
	full := l.fullLocked(collector, limit)
	if full == nil {
		l.takeLocked(collector)
		l.mu.Unlock()
		return nil
	}
	w := &tripWaiter{collector: collector, limit: limit, granted: make(chan struct{})}
	l.waiting = append(l.waiting, w)
	l.mu.Unlock()
	select {
	case <-w.granted:
		return nil
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case <-w.granted:
		// Granted as the context ended: the slot is given back.
		l.releaseLocked(collector)
	default:
		l.waiting = slices.DeleteFunc(l.waiting, func(x *tripWaiter) bool { return x == w })
	}
	full = l.fullLocked(collector, limit)
	if full == nil {
		full = &tripLimitError{message: fmt.Sprintf("collector %s waited for a trip slot", collector)}
	}
	full.err = ctx.Err()
	return full
}

// grantLocked hands free slots to the waiters, in line, that they can serve.
func (l *tripLimiter) grantLocked() {
	kept := l.waiting[:0]
	for _, w := range l.waiting {
		if l.fullLocked(w.collector, w.limit) == nil {
			l.takeLocked(w.collector)
			close(w.granted)
			continue
		}
		kept = append(kept, w)
	}
	clear(l.waiting[len(kept):])
	l.waiting = kept
}

// release frees a collector's slot, for the first waiter it can serve.
func (l *tripLimiter) release(collector string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.releaseLocked(collector)
}

func (l *tripLimiter) releaseLocked(collector string) {
	l.inFlight[collector]--
	l.total--
	if l.inFlight[collector] <= 0 {
		delete(l.inFlight, collector)
	}
	l.grantLocked()
}

// count reports a collector's trips in progress.
func (l *tripLimiter) count(collector string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.inFlight[collector]
}

// waitingCount reports the static target scrapes waiting in line for a
// slot.
func (l *tripLimiter) waitingCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.waiting)
}

// totals reports the trips in progress of every collector and the
// process-wide limit.
func (l *tripLimiter) totals() (inFlight, ceiling int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total, l.ceiling
}

// ValidateMaxConcurrent refuses a negative --probe.max-concurrent.
func ValidateMaxConcurrent(limit int) error {
	if limit < 0 {
		return fmt.Errorf("--probe.max-concurrent must not be negative, got %d", limit)
	}
	return nil
}

// UnboundedProbesWarning is what startup warns of when --probe.max-concurrent
// leaves the trips of all collectors together unbounded and /probe asks no
// credential of cfg's web.basic_auth: whoever reaches it can then hold every
// collector's max_concurrent_probes slots, and their answers, in memory at
// once. "" when either bounds them, and for no configuration.
func UnboundedProbesWarning(limit int, cfg *model.Config) string {
	if limit > 0 || cfg == nil || cfg.Web.BasicAuth != nil && cfg.Web.BasicAuth.Enabled {
		return ""
	}
	return "--probe.max-concurrent is 0 and /probe asks for no credential (web.basic_auth): whoever reaches it can start as many trips at once as every collector's max_concurrent_probes allows together; set --probe.max-concurrent, or web.basic_auth, on an exporter others can reach"
}

// SetMaxConcurrent bounds the trips of all collectors together; 0 leaves
// them unbounded.
func (s *Server) SetMaxConcurrent(limit int) { s.trips.setMax(limit) }

// countRejection counts a trip refused for a full limit under the limit
// that refused it.
func countRejection(x *serverStats, err error) {
	var full *tripLimitError
	if errors.As(err, &full) && full.byExporter {
		x.rejectedByExporter++
		return
	}
	x.rejected++
}

// tripTotalMetrics are the exporter-wide trip series: every collector's
// trips in progress, which --probe.max-concurrent bounds, and that limit, 0
// for none.
func (s *Server) tripTotalMetrics() []model.Metric {
	inFlight, ceiling := s.trips.totals()
	return []model.Metric{
		ownMetric("http_exporter_trips_in_flight", model.GaugeMetricType, float64(inFlight), nil),
		ownMetric("http_exporter_trips_max_concurrent", model.GaugeMetricType, float64(ceiling), nil),
	}
}

// connectionMetrics are the series of the connections to targets of every
// request type together (fetch/socketbudget.go), and of the memory their
// answers take (fetch/answermemory.go).
func connectionMetrics() []model.Metric {
	open, most, waiting, failed := fetch.SocketCounts()
	held, room, queued, unmet := fetch.AnswerMemoryCounts()
	var out []model.Metric
	for _, one := range []struct {
		name  string
		kind  model.MetricType
		value float64
	}{
		{"http_exporter_connections_open", model.GaugeMetricType, float64(open)},
		{"http_exporter_connections_max", model.GaugeMetricType, float64(most)},
		{"http_exporter_connections_waiting", model.GaugeMetricType, float64(waiting)},
		{"http_exporter_connection_wait_failures_total", model.CounterMetricType, float64(failed)},
		{"http_exporter_response_memory_bytes", model.GaugeMetricType, float64(held)},
		{"http_exporter_response_memory_max_bytes", model.GaugeMetricType, float64(room)},
		{"http_exporter_response_memory_waiting", model.GaugeMetricType, float64(queued)},
		{"http_exporter_response_memory_wait_failures_total", model.CounterMetricType, float64(unmet)},
	} {
		out = append(out, ownMetric(one.name, one.kind, one.value, nil))
	}
	return out
}
