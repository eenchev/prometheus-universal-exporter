package exporter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// A debug probe, /probe?...&debug=true, makes one trip to the target and
// answers with a plain-text report of it instead of the metrics. The report
// shows the requests sent, the response, each stage and how long it took, the
// series each metric got, the rules that carried on without theirs, what was
// logged, and what a probe would have answered. It is for finding out, from a
// browser or curl, why a collector does not give what it should. The Collectors
// page's runs (debugpage.go) are the same trip, made by the same function
// (runDebug), and answered as JSON.
//
// It shows a target's response, so it answers only with web.ui.debug: full and
// is otherwise refused with 403 (debuglevel.go). The target policy, the trip
// limits and web.basic_auth apply as to any probe. A debug probe always goes
// to the target, alone, and leaves nothing behind. It:
//   - neither reads nor fills the response cache;
//   - shares no trip with an identical probe;
//   - records no self-metric but http_exporter_debug_runs_total;
//   - queues nothing for OTLP;
//   - logs its failures to its report instead of the exporter's log, where
//     they would count in the failure log's view of what is failing
//     (failurelog.go).
//
// Its scripts, though, run in the collector's Python workers, whose series
// count what the workers did, a debug probe's runs among them
// (pythonstats.go). Its report always answers 200, whatever the probe would
// have answered, and it says what that is.
//
// The trace rides in the trip's context (probeTraceFrom), so the stages of
// collect, several frames down, record into it. A trip without one records
// nothing and logs as it always does (tripFailed, tripRecovered, tripDebug).
//
// Credentials are kept out of the report. These are never shown
// (internal/redact): request and response header values under a name that
// reads as a credential, every query value, a URL's userinfo, and request
// bodies.

// probeDebugParam turns a probe into a debug probe.
const probeDebugParam = "debug"

// debugBodyLimit is how much of the response body a report shows.
const debugBodyLimit = 64 << 10

// The target, and a script, decide how long the parts of a report are. The
// request a redirect led to is for the URL its Location named, which can be
// most of a megabyte. A response header's value, and the message of a gRPC
// status the collector accepts, are as long as the target sends them, and
// there are as many headers as it sends. A metric's name is as long as the
// response. The report wrote each whole, in one line. It is read by a person,
// in a browser or a terminal, and is built whole in memory. So apart from the
// body, which has its own bound (debugBodyLimit), no line of it is longer than
// debugLineLimit. A longer one is shown by its start and its length, as a
// failure's text is (model.CutMark). This is done to the lines after they are
// written, whatever section wrote them and whatever they hold (cutLongLines).
// A report without such a line pays only for reading it. Four things are
// bounded before that: where the line says more after them, where the length
// that tells the reader something is theirs and not the line's, or where they
// have no end:
//
//   - the URL of a request is shown as a failure shows one, by its first
//     debugURLLimit bytes and its length, and how the request ended is said
//     after it;
//   - a metric's name in the Transform section is shown as a failure shows
//     one, by its first debugNameLimit bytes and its length, and its count is
//     said after it, so the section is no longer than limits.max_metrics such
//     lines;
//   - a header's value is shown by its first debugHeaderValueLimit bytes and
//     its length, and is not copied whole to be cut;
//   - of the headers of a request or a response, the first debugHeaderLimit
//     are listed, and then how many there are.
//
// Redaction happens before any cut, so a cut shows nothing that redaction
// hides. No cut ends inside the <redacted> that stands for a credential,
// where the part shown would read as the start of one (shownHead).

// debugLineLimit is how long a line of a report may be, apart from the body.
// It is above every line whose parts the exporter already bounds, which must
// not be cut twice: a failure's text, 2,000 bytes with its own length at its
// end (model.MaxFailureBytes), in the sentence or log line that quotes it; and
// the log line of what a script printed, its first 4,096 characters.
const debugLineLimit = 8 << 10

// debugURLLimit and debugNameLimit are how much of a request's URL and of a
// metric's name a report shows: what a failure's text shows of one
// (fetch/urlcut.go, model.Validate).
const (
	debugURLLimit  = 512
	debugNameLimit = 200
)

// debugHeaderValueLimit is how much of a header's value a report shows, and
// debugHeaderLimit is how many headers of a request or response it lists. Both
// are several times what an API sends, and a small part of what fits in the
// megabyte that a response's headers may take.
const (
	debugHeaderValueLimit = 1 << 10
	debugHeaderLimit      = 100
)

// probeDebugRequested reads the debug parameter: absent or false is a
// normal probe.
func probeDebugRequested(query url.Values) (bool, error) {
	values, given := query[probeDebugParam]
	if !given {
		return false, nil
	}
	value := strings.TrimSpace(values[len(values)-1])
	if value == "" {
		return true, nil
	}
	debug, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("the %s parameter must be true or false, not %q", probeDebugParam, value)
	}
	return debug, nil
}

// probeTrace is what a debug probe's trip recorded. response is the response
// as the target sent it (sentResponse). convertedFrom is the encoding its body
// was converted from before it was decoded, or empty when it was not
// converted.
type probeTrace struct {
	mu            sync.Mutex
	logs          bytes.Buffer
	logger        *slog.Logger
	requests      *fetch.RequestTrace
	steps         []traceStep
	response      *fetch.HTTPResponse
	convertedFrom string
	decoded       string
	transform     *model.MetricSet
	failures      []transform.RuleFailure
	// derivedAbsent are the operands of each derived entry that had no
	// series (transform.RuleReport.DerivedAbsent).
	derivedAbsent map[string][]string
	// otlpRecords are the run's log lines as OTLP log records, for a run
	// of the Collectors page while the log export is on; nil otherwise.
	otlpRecords *debugLogRecords
	// chain is how the requests of a chained collector's trip went, nil
	// for a trip that made no chain (chaindiagram.go).
	chain *fetch.ChainReport
	// connection says whether the trip used a kept connection, "" for a
	// collector that keeps none (debugConnection).
	connection string
}

// sentResponse is a copy of a response as it was fetched. A report shows it
// after the decode has converted the response's body to UTF-8 and rewritten
// its Content-Type to say so (decode/textencoding.go). The decode replaces the
// body instead of changing its bytes, so the copy shares them. Only a trip
// that is reported keeps the body the target sent, and only for a converted
// body is that a second one. A directory's files are copied the same way.
func sentResponse(r *fetch.HTTPResponse) *fetch.HTTPResponse {
	if r == nil {
		return nil
	}
	sent := *r
	sent.Headers = r.Headers.Clone()
	if r.Directory != nil {
		directory := *r.Directory
		directory.Files = slices.Clone(r.Directory.Files)
		for i, f := range directory.Files {
			directory.Files[i].Response = sentResponse(f.Response)
		}
		sent.Directory = &directory
	}
	return &sent
}

// traceStep is one stage of the trip.
type traceStep struct {
	stage, outcome, note string
	start                time.Time
	took                 time.Duration
}

type probeTraceKey struct{}

// newProbeTraceOf returns a trace, and a context carrying it and the request
// trace it reads the requests from. Its log, when records is given, also
// makes each line the OTLP log record the log export would make of it, for
// the Collectors page's OTLP tab (debugotlp.go). traceID, when set, is what
// each line shows as its trace_id (logtraceid.go).
func newProbeTraceOf(ctx context.Context, records *debugLogRecords, traceID string) (context.Context, *probeTrace) {
	t := &probeTrace{otlpRecords: records}
	var handler slog.Handler = slog.NewTextHandler(lockedWriter{t}, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	})
	if traceID != "" {
		handler = traceIDHandler{Handler: handler, fixed: traceID}
	}
	if records != nil {
		handler = &otlpLogHandler{run: records, base: handler}
	}
	t.logger = slog.New(handler)
	ctx, t.requests = fetch.WithRequestTrace(ctx)
	ctx = transform.WithRuleLogger(ctx, t.logger)
	// A debug probe says what its transform took of memory, beside the
	// limits, which is how a limit is chosen.
	ctx = transform.WithMemoryMeasured(ctx)
	return context.WithValue(ctx, probeTraceKey{}, t), t
}

// probeTraceFrom is the trace of the trip ctx is for, nil for a trip that is
// not a debug probe's.
func probeTraceFrom(ctx context.Context) *probeTrace {
	t, _ := ctx.Value(probeTraceKey{}).(*probeTrace)
	return t
}

// lockedWriter writes to a trace's log buffer under its lock.
type lockedWriter struct{ t *probeTrace }

func (w lockedWriter) Write(p []byte) (int, error) {
	w.t.mu.Lock()
	defer w.t.mu.Unlock()
	return w.t.logs.Write(p)
}

// step records a stage; t may be nil.
func (t *probeTrace) step(stage, outcome string, start time.Time, took time.Duration, note string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.steps = append(t.steps, traceStep{stage: stage, outcome: outcome, note: note, start: start, took: took})
}

// record applies change to the trace under its lock; t may be nil.
func (t *probeTrace) record(change func(*probeTrace)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	change(t)
}

// converted records the encoding the decode converted the response's body
// from, which the report shows beside the body the target sent. t may be nil.
// decoded is what the decode gave, or nil when it failed; the encoding is then
// the one the collector's own decoder type would have had converted.
func (t *probeTrace) converted(c *model.Collector, decoded *decode.Decoded) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.response == nil {
		return
	}
	kind := c.Decoder.Type
	if decoded != nil {
		kind = decoded.Kind
	}
	t.convertedFrom = decode.ConvertedFrom(t.response, c, kind)
}

// tripFailed logs a failure of a trip to the failure log, or for a debug
// probe only to its report. read is the configuration in which the trip read
// its collector. The failure log remembers nothing of a collector that no
// longer stands (failedFor).
func (s *Server) tripFailed(ctx context.Context, read configRead, level slog.Level, key subjectKey, msg, stage string, err error, attrs ...any) {
	if t := probeTraceFrom(ctx); t != nil {
		t.failed(ctx, level, msg, err, attrs...)
		return
	}
	s.failures.failedFor(ctx, read, s.logger, level, key, msg, stage, err, attrs...)
}

// failed logs a failure of a debug probe's trip to its report, which is
// under no key: the failure log is told nothing of it.
func (t *probeTrace) failed(ctx context.Context, level slog.Level, msg string, err error, attrs ...any) {
	if err != nil {
		attrs = append(attrs, "error", err)
	}
	t.logger.Log(ctx, level, msg, attrs...)
}

// ruleFailed is tripFailed for the failure of a rule of the trip or file
// whose key is trip. The rule is told apart by its metric name, expression
// and items. The failure log is told which trip the rule belongs to, instead
// of reading it from a key, and it makes the rule's key itself when it first
// remembers the failure (ruleFailedFor). It returns the bytes of the key that
// a failure of the rule is remembered under, or nothing when there is none. A
// debug probe's failure is remembered nowhere. For one, it returns the key an
// earlier scrape's failure is remembered under, which is asked for without a
// key (rememberedRule).
func (s *Server) ruleFailed(ctx context.Context, read configRead, level slog.Level, trip subjectKey, metric, expression, items, msg, stage string, err error, attrs ...any) string {
	if t := probeTraceFrom(ctx); t != nil {
		key, _ := s.failures.rememberedRule(trip, metric, expression, items)
		t.failed(ctx, level, msg, err, attrs...)
		return key
	}
	return s.failures.ruleFailedFor(ctx, read, s.logger, level, trip, metric, expression, items, msg, stage, err, attrs...)
}

// tripRecovered is tripFailed's recovery: a debug probe has nothing to
// recover from, and says nothing.
func (s *Server) tripRecovered(ctx context.Context, read configRead, key subjectKey, msg string, attrs ...any) {
	if probeTraceFrom(ctx) != nil {
		return
	}
	s.failures.recoveredFor(ctx, read, s.logger, key, msg, attrs...)
}

// tripDebug logs at debug level, to a debug probe's report when it is one.
func (s *Server) tripDebug(ctx context.Context, msg string, attrs ...any) {
	if t := probeTraceFrom(ctx); t != nil {
		t.logger.DebugContext(ctx, msg, attrs...)
		return
	}
	s.logger.DebugContext(ctx, msg, attrs...)
}

// debugProbe is one run of the debug engine (runDebug): a debug probe, a
// debug scrape of a static target or a run of the Collectors page, as its handler
// resolved it.
type debugProbe struct {
	upstreamProbe
	requestURL, method string
	// kind is what asked for the run, which says how it is logged and
	// counted (http_exporter_debug_runs_total).
	kind debugKind
	// staleKey is the key a probe's stale answer would come from, empty when
	// the collector has none.
	staleKey string
	// static is the static target a debug scrape is of, nil for a probe
	// (serveStaticTargetDebug).
	static *model.StaticTarget
	// generation is that of the configuration the collector was read in,
	// which says whose the worker statistics are that the probe's scripts
	// count in (pythonStatsSince).
	generation uint64
	// pasted is the response a run of the Collectors page decodes instead of
	// fetching one: no request is made (collectJob.pasted).
	pasted *fetch.HTTPResponse
	// pastedSteps are the answers pasted for the steps of a chain, by step
	// name (collectJob.pastedSteps).
	pastedSteps map[string]*fetch.HTTPResponse
	// requester, when set, is the configured collector whose request block
	// fetches the target while collector decodes and transforms what it
	// fetched (collectJob.requester); nil when collector makes its own.
	requester *model.Collector
	// edited is set when collector is the Collectors page's own, read from the
	// YAML it sent rather than taken from the configuration in force.
	edited bool
	// source, for a run of the Collectors page, says what the run read: a pasted
	// response, a target or a static target's scrape. Empty for a debug
	// probe or scrape.
	source string
	// backingOff says, when it is set, that failure_backoff is backing off
	// from the target the probe or scrape run would make (backoff.go),
	// which the run itself contacts all the same.
	backingOff string
	// reuseConnection has the run use the connection its collector keeps
	// between scrapes, or make one to keep.
	reuseConnection bool
}

// whose is what a report is of, in its first line.
func (p debugProbe) whose() string {
	if p.kind == debugKindPage {
		edited := ""
		if p.edited {
			edited = "edited "
		}
		return fmt.Sprintf("Debug run of %scollector %q, on %s", edited, p.collector.Name, p.source)
	}
	if p.static != nil {
		return fmt.Sprintf("Debug scrape of static target %q, collector %q, target %s", p.static.Name, p.collector.Name, orNone(p.logTarget))
	}
	return fmt.Sprintf("Debug probe of collector %q, target %s", p.collector.Name, orNone(p.logTarget))
}

// slotOf is the collector whose trip slot a run takes: the one that makes
// the request. A pasted response is no trip to anything, and takes none.
func (p debugProbe) slotOf() *model.Collector {
	switch {
	case p.pasted != nil:
		return nil
	case p.requester != nil:
		return p.requester
	}
	return p.collector
}

// debugReport is what one run of the debug engine found: the run, the trace
// of its trip, what a probe or the scrape would have answered, and the series
// it would have served. The text renderer (report) writes it for
// /probe?debug=true and /static-targets?debug=<name>. The JSON renderer
// (debugAnswerOf) writes it for the Collectors page.
type debugReport struct {
	probe   debugProbe
	trace   *probeTrace
	verdict string
	answer  *model.MetricSet
	// ok is set when the trip went through whole: every stage succeeded
	// and none carried on.
	ok   bool
	took time.Duration
	// lint is the metric lint's advice on the collector and the series
	// the run made (transform.LintRun).
	lint []transform.LintFinding
	// started is when the run began, failed says it failed as a probe or a
	// scrape fails, and spans is the record of its trace, for a run of the
	// Collectors page while otlp.traces is on; nil otherwise (otlptraces.go).
	started time.Time
	failed  bool
	spans   *tripSpans
}

// text is the report as plain text.
func (r *debugReport) text() []byte {
	return r.trace.report(r.probe, r.verdict, r.answer, r.took, r.lint)
}

// head is the report without its series, of which it says "none" when there
// are none: the Collectors page sends them beside it.
func (r *debugReport) head() []byte {
	var b bytes.Buffer
	r.trace.reportHead(&b, r.probe, r.verdict, r.answer, 0, r.took, r.lint)
	return b.Bytes()
}

// runDebug makes a run's trip, with its trace, and reports it. The caller has
// resolved everything the run needs and checked it as /probe checks a probe.
// A probe or a page's fetch is answered at once when the collector that makes
// the request is at its trip limit. A static target's scrape waits for a slot
// within its budget, as the scrape itself would.
func (s *Server) runDebug(ctx context.Context, p debugProbe) *debugReport {
	start := time.Now()
	// A run always contacts the target, and what it finds changes nothing
	// of failure_backoff's; its report only says whether the probes and
	// scrapes it stands for would have.
	p.backingOff = s.backoffs.describe(p.collector.Name, p.backoffKey)
	cfg := s.manager.Get().OTLP
	var records *debugLogRecords
	if p.kind == debugKindPage && otlpLogsOn(cfg) {
		records = &debugLogRecords{}
	}
	// Its ids are made now, as a probe's are, so that its log lines (and,
	// with otlp.traces.propagate, its requests) show the links a probe's
	// would carry (otlptraceslink.go). The run's trace is never exported,
	// and nothing is linked to it.
	var link *traceLink
	if p.kind == debugKindPage && otlpTracesOn(cfg) {
		link = newTraceLink(traceParent{})
		link.run = true
	}
	// What the trip logs to the exporter's own log says the id too.
	traceID := s.traceIDForLog(link, traceParent{})
	ctx, trace := newProbeTraceOf(withLogTraceID(ctx, traceID), records, traceID)
	// A run of the page records its trace as a probe or a scrape does, from
	// the requests its report records, for the OTLP tab to show the spans
	// the export would make of it; nothing of it is queued.
	var spans *tripSpans
	if link != nil {
		ctx, spans = withTripSpans(withTraceLink(ctx, link), trace.requests)
		spans.link = link
		ctx = withPropagation(ctx, cfg, link, traceParent{}, nil)
	}
	if p.budget > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.budget)
		defer cancel()
	}
	report := &debugReport{probe: p, trace: trace, started: start, spans: spans}
	var full error
	if slot := p.slotOf(); slot != nil {
		if p.static != nil {
			mark := time.Now()
			full = s.trips.acquire(ctx, slot.Name, maxConcurrentProbes(slot))
			if full != nil {
				spans.step("slot", "failed", mark, time.Now(), full.Error())
			} else {
				spans.step("slot", "ok", mark, time.Now(), "")
			}
		} else if limited := s.trips.tryAcquire(slot.Name, maxConcurrentProbes(slot)); limited != nil {
			full = errors.New(limited.message)
		}
	}
	if full != nil {
		report.failed = true
		report.verdict = "503: " + full.Error() + "; this probe was not sent"
		if p.static != nil {
			report.verdict = "target up 0: " + full.Error() + "; the scrape was not sent"
		}
	} else {
		report.verdict, report.answer, report.ok, report.failed = s.debugTrip(ctx, trace, p)
	}
	report.took = time.Since(start)
	report.lint = s.runLint(p, report.answer, trace)
	return report
}

// runLint is the metric lint's advice on a run: on its collector, against
// the configuration in force, and on the series a probe would have served,
// or, where it would have served none, those the transform made.
func (s *Server) runLint(p debugProbe, answer *model.MetricSet, trace *probeTrace) []transform.LintFinding {
	var conf *model.Config
	if followed := s.followed.Load(); followed != nil {
		conf = followed.config
	}
	set := answer
	if set == nil {
		trace.mu.Lock()
		set = trace.transform
		trace.mu.Unlock()
	}
	return transform.LintRun(p.collector, conf, set)
}

// serveDebugProbe makes the trip of a debug probe or a debug scrape, counts
// it and answers with its report as text.
func (s *Server) serveDebugProbe(w http.ResponseWriter, r *http.Request, p debugProbe) {
	report := s.runDebug(r.Context(), p)
	s.countDebugRun(p.kind, report.result())
	if p.static != nil {
		s.unexportedLogger().Info("static target debug report served", "static_target", p.static.Name, "collector", p.collector.Name)
	} else {
		s.unexportedLogger().Info("probe debug report served", "collector", p.collector.Name, "target", p.logTarget)
	}
	// The report holds what the target sent, its body included: a browser
	// must show it as text and never sniff it for HTML.
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(report.text()) //nolint:gosec // G705: text/plain with nosniff, never rendered as HTML
}

// debugLog is how a run's failures are logged, to its report: as a probe's,
// a static target's scrape's or a page run's.
func debugLog(p debugProbe) collectLog {
	switch {
	case p.kind == debugKindPage:
		return collectLog{
			failed: "debug run failed", continuing: "debug run stage failed; continuing", recovery: "debug run recovered",
			attrs: []any{"collector", p.collector.Name, "target", p.logTarget},
		}
	case p.static != nil:
		return collectLog{
			failed: "static target scrape failed", continuing: "static target stage failed; continuing", recovery: "static target recovered",
			attrs: []any{"target", p.static.Name, "collector", p.collector.Name, "address", p.logTarget},
		}
	}
	return collectLog{
		failed: "probe failed", continuing: "probe stage failed; continuing", recovery: "probe recovered",
		attrs: []any{"collector", p.collector.Name, "target", p.logTarget},
	}
}

// debugTrip makes a run's trip, holding the slot runDebug took for it. It
// says what the trip would have answered and whether it went through whole.
// The slot is given back however the trip ends. Otherwise a panic in a
// request type, a decoder or a transform would keep it for good, and after
// max_concurrent_probes such panics every probe of the collector would be
// refused. The panic is recovered, as a probe's is (probeFlights.run), and
// the report shows it.
func (s *Server) debugTrip(ctx context.Context, trace *probeTrace, p debugProbe) (verdict string, answer *model.MetricSet, ok, failed bool) {
	if slot := p.slotOf(); slot != nil {
		defer s.trips.release(slot.Name)
	}
	start := time.Now()
	defer func() {
		if recovered := recover(); recovered != nil {
			stack := string(debug.Stack())
			// The stack goes to the exporter's log, where a bug is reported
			// from; the report says what happened.
			// The report says what a probe would have answered, which is the
			// fixed text of probeFlights.run, and shows the panic in its log
			// with what reads as a credential withheld.
			trace.logger.ErrorContext(ctx, "probe panicked; its stack is in the exporter's log", "panic", redactedPanicText(recovered))
			s.logger.ErrorContext(ctx, "debug "+p.kind.String()+" panicked", "collector", p.collector.Name, "target", p.logTarget, "panic", panicText(recovered), "stack", stack)
			verdict, answer, ok, failed = "500: probe failed: "+errScrapePanicked.Error(), nil, false, true
			if p.static != nil {
				verdict = "target up 0: " + errScrapePanicked.Error()
			} else {
				// Under report_failures a probe that panicked is answered
				// as one that failed in the panic stage (probeFlights.run).
				verdict, answer = reportedVerdict(p.collector, collected{stage: stagePanicked, err: errScrapePanicked}, verdict, nil, "", time.Since(start))
			}
		}
	}()
	job := collectJob{
		collector: p.collector, target: p.target, overrides: p.overrides, headers: p.forwarded,
		display: p.logTarget, budget: p.budget, budgetSource: p.budgetSource,
		scrape: p.static != nil, static: p.static, log: debugLog(p),
		pasted: p.pasted, pastedSteps: p.pastedSteps, requester: p.requester,
		// It starts from the last success the same trip would, and keeps
		// none of its own (collect).
		lastSuccess: lastSuccessKey(p.collector, p.static, p.target, p.overrides, p.forwarded),
		// A debug probe revalidates the response the same probe would,
		// and shows the conditional request; it keeps nothing.
		revalidateKey: p.staleKey,
	}
	// An edited collector does not belong to the configuration whose workers
	// would count it. The Python it runs with web.ui.debug: dangerous counts only
	// for the pool as a whole, under no collector. Its worker is stopped once
	// it has run, leaving none idle.
	if !p.edited {
		job.python = s.pythonStatsSince(p.generation, p.collector)
	} else if runsPython(p.collector) {
		job.python = transform.PythonWorkers().Departed()
	}
	ctx, connected := debugConnection(ctx, p)
	result := s.collect(ctx, job)
	trace.record(func(t *probeTrace) { t.connection = connected() })
	verdict, answer, staleAge := s.debugVerdict(result, p)
	if p.static == nil {
		verdict, answer = reportedVerdict(p.collector, result, verdict, answer, staleAge, time.Since(start))
	}
	return verdict, answer, !result.failed() && !result.carriedOn && !result.aborted, result.failed() || result.aborted
}

// debugConnection is the context of a run's trip, and what the trip did of
// the connections its collector keeps, or of the session its target keeps for
// it, asked once it is over. A run leaves them alone, so that it changes nothing for the scrapes and shows a whole
// trip, its connecting and login among it, unless it was asked to use them.
func debugConnection(ctx context.Context, p debugProbe) (context.Context, func() string) {
	through := p.slotOf()
	if through == nil {
		return ctx, func() string { return "" }
	}
	if !through.Request.KeepConnection {
		if says := fetch.OwnSession(through); says != "" {
			return fetch.WithOwnConnection(ctx), func() string { return says }
		}
		return ctx, func() string { return "" }
	}
	if !p.reuseConnection {
		return fetch.WithOwnConnection(ctx), func() string {
			return "The run made a connection of its own, and left the persistent one alone."
		}
	}
	ctx, report := fetch.WithKeptReport(ctx)
	return ctx, func() string {
		switch reused, made := report.Counts(); {
		case reused > 0 && made > 0:
			return fmt.Sprintf("The run reused %d persistent connections and made %d new, which it left open for later scrapes.", reused, made)
		case reused > 0:
			return "The run reused the persistent connection."
		case made > 0:
			return "There was no persistent connection yet: the run made it, and left it open for later scrapes."
		}
		return "There was no persistent connection, and the run made none."
	}
}

// partialNote is what a verdict adds of a result that lacks some of what the
// trip was to read; "" for a whole one.
func partialNote(set model.MetricSet) string {
	if set.Partial == "" {
		return ""
	}
	return "; partial, " + set.Partial
}

// debugVerdict is what a probe would have answered, as probeTrip and
// probeUpstream would answer it, and the series it would have served.
// staleAge is the age of the last good result that stands in for a failed
// trip, or empty when none does.
func (s *Server) debugVerdict(result collected, p debugProbe) (string, *model.MetricSet, string) {
	name := p.collector.Name
	if p.static != nil {
		verdict, answer := s.staticDebugVerdict(result, p)
		return verdict, answer, ""
	}
	var verdict string
	// failed is what the probe answers when no stale result stands in for
	// it: nothing but the verdict, but for a probe carrying on.
	var failed *model.MetricSet
	switch {
	case result.aborted:
		return "503: probe cancelled: the caller went away", nil, ""
	case result.metric != "":
		verdict = fmt.Sprintf("502: metric %s failed: %v", result.metric, result.err)
	case result.refused:
		verdict = fmt.Sprintf("403: collector %s refused the target: %v", name, result.err)
	case result.failed():
		verdict = fmt.Sprintf("502: collector %s %s failed: %v", name, result.stage, result.err)
	case result.carriedOn:
		// What probeTrip answers: nothing of the collector's. Under
		// report_failures the probe is a failure, which a stale result
		// answers for, as probeUpstream has it.
		answer := carriedOnAnswer(p.collector)
		verdict = "200 with no series of the collector's: a stage failed and error_handling carried on"
		if !p.collector.ReportFailures {
			return verdict, &answer, ""
		}
		failed = &answer
	default:
		answer := result.answer
		return fmt.Sprintf("200 with %d series", len(answer.Metrics)) + partialNote(answer), &answer, ""
	}
	if result.unauthorized {
		return verdict + " (no stale result: the target refused the credential)", failed, ""
	}
	if result.refused {
		return verdict + " (no stale result: the target policy refused the target)", nil, ""
	}
	if model.StaleIfError(p.collector) > 0 && p.staleKey != "" {
		now := time.Now()
		if cached, fetched, found := s.cache.GetStale(p.staleKey, p.budget, now); found {
			if answer, err := withFreshness(cached, p.collector, true, fetched, now); err == nil {
				age := now.Sub(fetched).Round(time.Second).String()
				return fmt.Sprintf("200 with the last good result, %s old, marked stale (cache.stale_if_error), instead of %s",
					age, verdict), &answer, age
			}
		}
	}
	return verdict, failed, ""
}
