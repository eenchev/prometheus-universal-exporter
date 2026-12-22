package exporter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The log export and the trace export are two signals sent the same way: a
// queue of items (log records, spans) that a loop drains every interval and
// sends in requests, with counts and a record of the exports for the
// self-metrics and the status page. What they share is here; each keeps its
// queue, which is cut differently (a trace's spans are kept together), and
// how its items are written into a request.

// otlpItemDropReason is why items of a signal were given up on.
type otlpItemDropReason int

const (
	// otlpItemDropPendingCap: the queue had no room for them under the
	// signal's bound (otlp.logs.max_pending_records,
	// otlp.traces.max_pending_spans).
	otlpItemDropPendingCap otlpItemDropReason = iota
	// otlpItemDropRefused: the endpoint refused a request with an answer
	// that is not retried, or rejected some items of one it accepted.
	otlpItemDropRefused
	// otlpItemDropShutdown: those of the last export before exiting, which
	// failed.
	otlpItemDropShutdown
	otlpItemDropReasons
)

// otlpSignalState is what a signal counts since the start, for the status
// page and the self-metrics, and its record of the exports to the endpoint
// in force; a reload that changes the endpoint starts the record again. mu
// guards it and the signal's queue.
type otlpSignalState struct {
	mu                  sync.Mutex
	sent                int
	dropped             [otlpItemDropReasons]int
	successes, failures int
	endpoint            string
	history             otlpSignalHistory
}

// otlpSignalHistory is the status page's record of a signal's exports to
// one endpoint.
type otlpSignalHistory struct {
	lastStarted time.Time
	lastOK      bool
	lastItems   int
	lastSuccess time.Time
	failures    int
	errorText   string
	failedAt    time.Time
}

// drop counts items given up on.
func (st *otlpSignalState) drop(items int, why otlpItemDropReason) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.dropped[why] += items
}

// droppedLocked is every item given up on, under mu.
func (st *otlpSignalState) droppedLocked() int {
	n := 0
	for _, items := range st.dropped {
		n += items
	}
	return n
}

// record records an export of items to endpoint, of which sent got
// through, that failed with err unless err is nil.
func (st *otlpSignalState) record(endpoint string, started time.Time, items, sent int, err error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if endpoint != st.endpoint {
		st.endpoint, st.history = endpoint, otlpSignalHistory{}
	}
	st.sent += sent
	h := &st.history
	h.lastStarted, h.lastOK, h.lastItems = started, err == nil, items
	if err == nil {
		st.successes++
		h.lastSuccess, h.failures = time.Now(), 0
		return
	}
	st.failures++
	h.failures++
	h.errorText, h.failedAt = shownOTLPError(err), started
}

// counterMetrics are the signal's exports by result, under exports, and its
// items sent and dropped, under sent and dropped.
func (st *otlpSignalState) counterMetrics(exports, sent, dropped string) []model.Metric {
	st.mu.Lock()
	defer st.mu.Unlock()
	return []model.Metric{
		otlpCounter(exports, st.successes, map[string]string{"result": "success"}),
		otlpCounter(exports, st.failures, map[string]string{"result": "failure"}),
		otlpCounter(sent, st.sent, nil),
		otlpCounter(dropped, st.droppedLocked(), nil),
	}
}

// otlpCounter is the exporter's counter name with value and labels.
func otlpCounter(name string, value int, labels map[string]string) model.Metric {
	return model.Metric{Name: name, Help: exporterMetricHelp[name], Type: model.CounterMetricType, Value: float64(value), Labels: labels}
}

// otlpShownHistory is a signal's record of its exports to endpoint as the
// status page shows it as of now: nothing of an export to another endpoint
// than the one in force.
type otlpShownHistory struct {
	LastExport, LastResult, LastSuccess, LastError, LastErrorAt, LastErrorAge string
	LastExportAge, LastSuccessAge                                             string
	LastItems, Failures                                                       int
	Failing                                                                   bool
	LastErrorRecovered                                                        *bool
}

// shownLocked is the record of the exports to endpoint, under mu.
func (st *otlpSignalState) shownLocked(endpoint string, now time.Time) otlpShownHistory {
	var shown otlpShownHistory
	if st.endpoint != endpoint {
		return shown
	}
	h := st.history
	if !h.lastStarted.IsZero() {
		shown.LastExport, shown.LastResult, shown.LastItems = h.lastStarted.UTC().Format(time.RFC3339), statusFailed, h.lastItems
		shown.LastExportAge = shortDuration(max(now.Sub(h.lastStarted), 0))
		if h.lastOK {
			shown.LastResult = statusSuccess
		}
	}
	if !h.lastSuccess.IsZero() {
		shown.LastSuccess = h.lastSuccess.UTC().Format(time.RFC3339)
		shown.LastSuccessAge = shortDuration(max(now.Sub(h.lastSuccess), 0))
	}
	shown.Failures, shown.Failing, shown.LastError = h.failures, h.failures > 0, h.errorText
	if !h.failedAt.IsZero() {
		shown.LastErrorAt = h.failedAt.UTC().Format(time.RFC3339)
		shown.LastErrorAge = shortDuration(max(now.Sub(h.failedAt), 0))
	}
	shown.LastErrorRecovered = errorRecovered(shown.LastError, !shown.Failing)
	return shown
}

// otlpItemRequest is one request of a signal's export: its body, and which
// of the export's items it carries, from up to to.
type otlpItemRequest struct {
	body     []byte
	from, to int
}

// otlpItemExport is one export of a signal's drained items.
type otlpItemExport struct {
	signal otlpSignal
	// key is what the signal's failures are remembered under in the
	// failure log.
	key   subjectKey
	state *otlpSignalState
	// target is the configuration the export is sent with, its endpoint
	// the signal's.
	target model.OTLPConfig
	// items is how many items were drained, requests the requests made of
	// them and err why they could not be made.
	items    int
	requests []otlpItemRequest
	err      error
	// requeue puts the items from the from-th on back in the queue.
	requeue func(from int)
	// name is the signal as the log names it, log or trace, noun its items
	// in the messages, log records or spans, and attr in the attributes'
	// names, records or spans.
	name, noun, attr string
}

// otlpSignalLastAttempt is the least time the last export of the logs and
// of the traces at shutdown is given, however long the metrics' took.
const otlpSignalLastAttempt = time.Second

// exportOTLPItems sends an export's requests one after another, retrying
// within budget, as the metrics' export does:
//   - items not delivered for a reason worth retrying wait for the next
//     export, before the items queued since;
//   - items the endpoint refused outright are dropped and counted, and the
//     export goes on with the next request;
//   - at shutdown, when last says there is no next export, what is left is
//     dropped and counted.
//
// The outcome is logged with the signal's logger, which the log export
// never takes.
func (s *Server) exportOTLPItems(ctx context.Context, x otlpItemExport, budget time.Duration, last bool) {
	start := time.Now()
	deadline := start.Add(budget)
	err := x.err
	sent, retries := 0, 0
	// rest is where the items not delivered begin, x.items when every one
	// was; failure is why the export failed: the error that left items
	// undelivered, or else the last refusal.
	rest := x.items
	var failure error
	var partial otlpPartialSuccess
	for k := 0; err == nil && k < len(x.requests); k++ {
		request := x.requests[k]
		if k > 0 && time.Until(deadline) < otlpMinAttempt {
			err = fmt.Errorf("the %s export ran out of time after %d of its %d requests", x.name, k, len(x.requests))
			rest = request.from
			break
		}
		var tries int
		var answer otlpPartialSuccess
		tries, answer, err = s.deliverOTLPOf(ctx, x.signal, x.target, request.body, deadline)
		retries += tries
		if err != nil && ctx.Err() != nil {
			// Shutting down: the last export sends these.
			x.requeue(request.from)
			return
		}
		count := request.to - request.from
		if err == nil {
			rejected := int(min(answer.rejected, int64(count)))
			sent += count - rejected
			if rejected > 0 || answer.message != "" {
				partial.rejected += int64(rejected)
				if answer.message != "" {
					partial.message = answer.message
				}
				x.state.drop(rejected, otlpItemDropRefused)
			}
			continue
		}
		var refused *otlpRefusedError
		if errors.As(err, &refused) {
			x.state.drop(count, otlpItemDropRefused)
			failure, err = err, nil
			continue
		}
		rest = request.from
	}
	if err != nil {
		failure = err
	}
	x.state.record(x.target.Endpoint, start, x.items, sent, failure)
	s.logOTLPItemExport(x, failure, partial, rest, retries, last)
}

// logOTLPItemExport logs how an export of x went, and drops or requeues
// the items from rest on, which were not delivered.
func (s *Server) logOTLPItemExport(x otlpItemExport, failure error, partial otlpPartialSuccess, rest, retries int, last bool) {
	logger := x.signal.logger
	left := x.items - rest
	attrs := []any{"endpoint", redactedOTLPEndpoint(x.target.Endpoint), x.attr, x.items, "retries", retries}
	switch {
	case failure != nil && left > 0 && last:
		x.state.drop(left, otlpItemDropShutdown)
		s.failures.failed(logger, slog.LevelWarn, x.key, "the last OTLP "+x.name+" export before exiting failed; its "+x.noun+" are dropped; this line is not exported", "export", failure, append(attrs, "dropped_"+x.attr, left)...)
	case failure != nil && left > 0:
		x.requeue(rest)
		s.failures.failed(logger, slog.LevelWarn, x.key, "OTLP "+x.name+" export failed; its "+x.noun+" are kept for the next export; this line is not exported", "export", failure, append(attrs, "kept_"+x.attr, left)...)
	case failure != nil:
		var refused *otlpRefusedError
		if errors.As(failure, &refused) && refused.body != "" {
			attrs = append(attrs, "response_body", refused.body)
		}
		s.failures.failed(logger, slog.LevelWarn, x.key, "OTLP endpoint refused a "+x.name+" export; its "+x.noun+" are dropped; this line is not exported", "refused", failure, attrs...)
	case partial.rejected == 0 && partial.message != "":
		s.failures.failed(logger, slog.LevelWarn, x.key, "OTLP endpoint accepted a "+x.name+" export with a warning; this line is not exported", "partial_success", errors.New(partial.message), attrs...)
	case partial.rejected > 0:
		why := partial.message
		if why == "" {
			why = "the OTLP endpoint gave no reason"
		}
		s.failures.failed(logger, slog.LevelWarn, x.key, "OTLP endpoint accepted a "+x.name+" export but rejected some of its "+x.noun+"; they are dropped; this line is not exported", "partial_success", errors.New(why), append(attrs, "rejected_"+x.attr, partial.rejected)...)
	default:
		s.failures.recovered(logger, x.key, "OTLP "+x.name+" export recovered; this line is not exported", "endpoint", redactedOTLPEndpoint(x.target.Endpoint))
	}
}

// otlpSignalEvery runs export every interval of the signal, which interval
// reads from the configuration in force, or every fallback while it reads
// none, until ctx ends.
func (s *Server) otlpSignalEvery(ctx context.Context, interval func(cfg model.OTLPConfig) model.Duration, fallback time.Duration, export func(cfg model.OTLPConfig, interval time.Duration)) {
	s.otlpEvery(ctx, func(cfg model.OTLPConfig) time.Duration { return otlpIntervalOr(interval(cfg), fallback) }, export)
}

// otlpIntervalOr is interval, or fallback where it is unset.
func otlpIntervalOr(interval model.Duration, fallback time.Duration) time.Duration {
	if d := time.Duration(interval); d > 0 {
		return d
	}
	return fallback
}

// debugRequestBodies is the bodies of requests as the Collectors page shows
// them, indented, one after another; notes gets a note, which says how many
// requests they are, when there are several of items.
func debugRequestBodies(requests []otlpItemRequest, items, export string, notes *[]string) string {
	bodies := make([]string, 0, len(requests))
	for _, request := range requests {
		var b bytes.Buffer
		if err := json.Indent(&b, request.body, "", "  "); err != nil {
			bodies = append(bodies, string(request.body))
			continue
		}
		bodies = append(bodies, b.String())
	}
	if len(requests) > 1 {
		*notes = append(*notes, fmt.Sprintf("The %s are more than one request holds: the %s export sends them in %d requests, one after another below.", items, export, len(requests)))
	}
	return strings.Join(bodies, "\n\n")
}
