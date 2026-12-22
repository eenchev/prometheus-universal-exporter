package exporter

import (
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// OTLP export is best-effort: a failed export never fails a probe. Best-effort
// is not the same as silent, though. An endpoint that went away, a token that
// expired or a collector that answers 429 for hours would otherwise show only
// as warnings in the log and as data missing from the backend, where nobody
// looks for a cause. These self-metrics say how exports are going, for as long
// as OTLP is enabled:
//
//	http_exporter_otlp_exports_total{result}
//	http_exporter_otlp_export_retries_total
//	http_exporter_otlp_points_sent_total
//	http_exporter_otlp_points_dropped_total
//	http_exporter_otlp_export_duration_seconds
//	http_exporter_otlp_last_export_success_timestamp_seconds
//
// An export is one delivery of everything pending, its retries included,
// however many requests it is sent in, so a retried export that got through
// is one success, and one that ran out of retries, or of which the endpoint
// refused a request, is one failure. They are exported over OTLP too, so the backend
// learns of a failed export at the next one that gets through.
//
// With otlp.unready_after_failures set, consecutive failures also make the
// exporter unready (readiness.go). They are counted per endpoint: a reload
// that points OTLP somewhere else starts the count again, so a new endpoint
// is not held responsible for the old one's failures.

type otlpStatus struct {
	mu                  sync.Mutex
	successes, failures uint64
	retries             int
	// sent counts the data points the endpoint accepted.
	sent int
	// dropped counts the data points given up on, by why
	// (otlpDropReason); http_exporter_otlp_points_dropped_total is their
	// sum.
	dropped      [otlpDropReasons]int
	lastDuration time.Duration
	lastSuccess  time.Time
	// consecutiveFailures counts the exports to endpoint since the last
	// success.
	consecutiveFailures int
	endpoint            string
	// history is what the status page shows of the exports to endpoint
	// (otlpstatuspage.go). Like consecutiveFailures, it starts again when a
	// reload points OTLP somewhere else. It is a few values: one error text
	// of at most model.MaxFailureBytes and at most
	// model.MaxOTLPUnreadyAfterFailures times, whatever the exports.
	history otlpHistory
	// now is time.Now unless a test sets a clock of its own, to tell the
	// failures of a run apart by more than the page's second.
	now func() time.Time
}

// otlpDropReason is why data points were given up on.
type otlpDropReason int

const (
	// otlpDropRefused: the endpoint refused a request with an answer that
	// is not retried, a redirect included.
	otlpDropRefused otlpDropReason = iota
	// otlpDropRejected: the endpoint accepted a request but rejected some
	// of its points in its partialSuccess.
	otlpDropRejected
	// otlpDropPendingCap: the oldest waiting past otlp.max_pending_points.
	otlpDropPendingCap
	// otlpDropShutdown: those of the last export before exiting, which
	// failed.
	otlpDropShutdown
	otlpDropReasons
)

// otlpExport is how one export went, as the status page shows it: when it
// began, how long it took with its retries, how many requests of it were
// sent and how many data points they carried, what the endpoint rejected of
// them in a partialSuccess, and how many retries it made.
type otlpExport struct {
	started  time.Time
	duration time.Duration
	requests int
	points   int
	rejected int64
	retries  int
}

// otlpHistory is what the status page keeps of the exports to one endpoint.
type otlpHistory struct {
	// last is the last export, ok whether it got through; zero before the
	// first.
	last otlpExport
	ok   bool
	// lastSuccess is when the last export that got through ended.
	lastSuccess time.Time
	// errorText is the shown error of the last failed export, which
	// failedAt began, kept through the successes after it.
	errorText string
	failedAt  time.Time
	// failureEnds are the end times of the failed exports in the current run
	// of failures, oldest first, up to model.MaxOTLPUnreadyAfterFailures of
	// them. It is empty after a success. Under otlp.unready_after_failures N,
	// the exporter is unready from the end of the Nth, whatever N a reload
	// sets during the run. An N below the run's length names a kept failure;
	// an N above it leaves the exporter ready. N is at most the bound, so
	// failures past it can never be the one the exporter is unready from, and
	// are not kept: at most a thousand times, whatever the run's length.
	failureEnds []time.Time
}

// unreadySince is when the exporter became unready under
// otlp.unready_after_failures unreadyAfter, by the failures of the current
// run; zero while it is ready by them.
func (h *otlpHistory) unreadySince(unreadyAfter int) time.Time {
	if unreadyAfter <= 0 || unreadyAfter > len(h.failureEnds) {
		return time.Time{}
	}
	return h.failureEnds[unreadyAfter-1]
}

// record records an export to endpoint, which failed with err unless err is
// nil.
func (o *otlpStatus) record(endpoint string, export otlpExport, err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if endpoint != o.endpoint {
		o.endpoint, o.consecutiveFailures, o.history = endpoint, 0, otlpHistory{}
	}
	now := time.Now()
	if o.now != nil {
		now = o.now()
	}
	o.lastDuration = export.duration
	o.retries += export.retries
	h := &o.history
	h.last, h.ok = export, err == nil
	if err == nil {
		o.successes++
		o.lastSuccess, h.lastSuccess = now, now
		o.consecutiveFailures = 0
		h.failureEnds = nil
		return
	}
	o.failures++
	o.consecutiveFailures++
	// Only the text is kept, shown as the page shows it, so no error value
	// outlives the export.
	h.errorText = shownOTLPError(err)
	h.failedAt = export.started
	if len(h.failureEnds) < model.MaxOTLPUnreadyAfterFailures {
		h.failureEnds = append(h.failureEnds, now)
	}
}

// accept counts data points the endpoint accepted.
func (o *otlpStatus) accept(points int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent += points
}

// drop counts data points given up on, and why.
func (o *otlpStatus) drop(points int, why otlpDropReason) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.dropped[why] += points
}

// droppedLocked is every data point given up on, under mu.
func (o *otlpStatus) droppedLocked() int {
	n := 0
	for _, points := range o.dropped {
		n += points
	}
	return n
}

// failing reports the exports to endpoint that have failed since the last
// success; none when the last exports went elsewhere.
func (o *otlpStatus) failing(endpoint string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	if endpoint != o.endpoint {
		return 0
	}
	return o.consecutiveFailures
}

// otlpStatusMetrics renders the export status while OTLP is enabled, one
// family at a time.
func (s *Server) otlpStatusMetrics() []model.Metric {
	cfg := s.manager.Get().OTLP
	if !cfg.Enabled || cfg.Endpoint == "" {
		return nil
	}
	o := s.otlp
	o.mu.Lock()
	defer o.mu.Unlock()
	metric := func(name string, typ model.MetricType, value float64, labels map[string]string) model.Metric {
		return model.Metric{Name: name, Help: exporterMetricHelp[name], Type: typ, Value: value, Labels: labels}
	}
	return []model.Metric{
		metric("http_exporter_otlp_exports_total", model.CounterMetricType, float64(o.successes), map[string]string{"result": "success"}),
		metric("http_exporter_otlp_exports_total", model.CounterMetricType, float64(o.failures), map[string]string{"result": "failure"}),
		metric("http_exporter_otlp_export_retries_total", model.CounterMetricType, float64(o.retries), nil),
		metric("http_exporter_otlp_points_sent_total", model.CounterMetricType, float64(o.sent), nil),
		metric("http_exporter_otlp_points_dropped_total", model.CounterMetricType, float64(o.droppedLocked()), nil),
		metric("http_exporter_otlp_export_duration_seconds", model.GaugeMetricType, o.lastDuration.Seconds(), nil),
		metric("http_exporter_otlp_last_export_success_timestamp_seconds", model.GaugeMetricType, model.ScrapeTimestamp(o.lastSuccess), nil),
	}
}
