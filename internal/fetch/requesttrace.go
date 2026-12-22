package fetch

import (
	"context"
	"net/http"
	neturl "net/url"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A debug probe (/probe?debug=true) reports every request a trip sent: each
// attempt, each redirect followed and each gRPC call, with the headers as
// they went out and how each ended. The fetch functions record them in the
// context's RequestTrace, when there is one. A trip without one records
// nothing. Credentials are recorded as sent: the caller redacts them before
// showing anything.
//
// The trace of a probe or scrape exported over OTLP (otlp.traces) records
// the same requests for its spans, with WithSpanTrace: each one's method,
// URL, page, status and times. It records none of the headers, since no
// span shows them and copying every request's headers would be wasted.
// Such a trip is not a debug run (debugRun): it counts in every
// self-metric as it would without its trace.

// RequestTrace is the requests one trip sent, in order. spans says it is the
// trace of an exported trip's spans, which keeps no headers and is no debug
// run's.
type RequestTrace struct {
	mu       sync.Mutex
	requests []TracedRequest
	spans    bool
	// pending are the phases of a connection made before the request sent
	// on it was recorded, which the next request recorded is given
	// (TraceNextPhases).
	pending []TracedPhase
}

// TracedRequest is one request a trip sent.
type TracedRequest struct {
	Method string
	URL    string
	// Header is what went out, Host included when it was set.
	Header http.Header
	// Redirect is set on a request that followed a redirect.
	Redirect bool
	// Login is set on a request request.login made for its token, whose
	// body, holding the login's secrets, is never recorded (login.go).
	Login bool
	// Page is the page of request.pagination the request asked for, from
	// 1; 0 without request.pagination.
	Page int
	// Step is the step of a chain the request was made for, "" outside a
	// chain, and Item its fan-out item, from 1, 0 for none (chain.go).
	Step string
	Item int
	// Withheld names the headers of the first request that a redirect to a
	// host the collector does not trust was not sent (redirecttrust.go),
	// and WithheldWhy says why the redirect was not trusted.
	Withheld    []string
	WithheldWhy string
	// Outcome is how the request ended: a status, a gRPC code, or the
	// error, as a debug report shows it. It may quote what the target sent
	// (a greeting, a command's stderr, a status line's reason). A span
	// leaves the exporter as a log line does, so it never carries Outcome:
	// a span has Failed and Facts instead.
	Outcome string
	// Failed says the request got no answer, or an answer its request type
	// takes for a failure: an error, or a connection lost before it was
	// answered. An HTTP answer's failure is its Status.
	Failed bool
	// Cancelled says a chain's fan-out cancelled the request, in flight
	// when another item failed the step first under on_item_error: fail.
	// It is no failure of its own, and Failed is false.
	Cancelled bool
	// TripFailed says the trip failed on the request: the request of a
	// chain's step, or of a fan-out's item, that failed the step, whatever
	// its answer, as when a value it should have given was missing.
	TripFailed bool
	// Facts are what the request type tells about how the request ended,
	// for its span: numbers, yes-or-no answers and names from the
	// exporter's own vocabulary (a response code's, a TLS version's) worked
	// out from the answer. They are never text the target sent.
	Facts []TraceFact
	// Wait is "" by default. Under request.retry.retry_after, it is how
	// long the trip waited before retrying the request and why, or why it
	// was not retried when a Retry-After asked for longer than its time
	// left. Under request.rate_limit, it is how long the request waited for
	// its turn before it was sent.
	Wait     string
	Duration time.Duration
	// Status is the HTTP status of the answer to an HTTP request, 0 for
	// one that got none and for a request of another type.
	Status int
	// RateLimitWait is how long the request waited for its turn under
	// request.rate_limit before it was sent.
	RateLimitWait time.Duration
	// Attempt is which attempt of the request it is under request.retry,
	// from 0; a redirect, a login and a page each begin at 0.
	Attempt int
	// SpanID is the span id the request was sent under in its traceparent
	// (otlp.traces.propagate), which its CLIENT span is made with; zero
	// when it sent none of the exporter's.
	SpanID [8]byte
	// Phases are the timed phases of the request, or nil when none was
	// timed, as for a request on a connection kept from before. For an
	// HTTP request they are as $timings has them (HTTPTrip): the name
	// lookup, the connection and the TLS handshake, each only when the
	// request made it, and the time from the request's start to the
	// answer's first byte. For a connection another type made for the
	// request (ConnTiming): its lookup, connection and TLS or SSH
	// handshake, without first_byte.
	Phases  []TracedPhase
	started time.Time
}

// Started is when the request began: when it asked for a connection, or
// when the connection timed for it began, whichever was first.
func (r TracedRequest) Started() time.Time { return r.started }

// TracedPhase is one phase of a request, with when it began and ended. It
// is an http request's dns, connect, tls or first_byte, or a phase of a
// connection another type made for its request: connection.dns,
// connection.connect, connection.tls or connection.handshake (an SSH
// connection's, or a database's TLS handshake and login).
type TracedPhase struct {
	Name       string
	Start, End time.Time
}

// TraceFact is one fact of TracedRequest.Facts, under Key: an integer, a
// boolean, a floating-point number or a name, as Kind says.
type TraceFact struct {
	Key    string
	Kind   TraceFactKind
	Int    int64
	Bool   bool
	Double float64
	// Name is a word the exporter chose from a set of its own, such as the
	// name it maps a status code to: never text the target sent, which a
	// span does not carry.
	Name string
}

// TraceFactKind is which value of a TraceFact is its own.
type TraceFactKind uint8

// The kinds of TraceFact, which OTLP's attributes are of: intValue,
// boolValue, doubleValue and stringValue.
const (
	TraceFactInt TraceFactKind = iota
	TraceFactBool
	TraceFactDouble
	TraceFactName
)

// Start is when the request was sent: after any wait for its turn under
// request.rate_limit, which is no time the target took.
func (r TracedRequest) Start() time.Time { return r.started }

// RequestTraceKey holds a context's RequestTrace.
type RequestTraceKey struct{}

// PageKey holds, in the context of a request request.pagination makes, the
// page it asks for, which the trace records with it.
type PageKey struct{}

// WithRequestTrace returns a context whose trips record their requests in
// the returned trace.
func WithRequestTrace(ctx context.Context) (context.Context, *RequestTrace) {
	t := &RequestTrace{}
	return context.WithValue(ctx, RequestTraceKey{}, t), t
}

// WithSpanTrace returns a context whose trips record their requests in the
// returned trace as an exported trip's spans need them, without their
// headers, and are no debug run's.
func WithSpanTrace(ctx context.Context) (context.Context, *RequestTrace) {
	t := &RequestTrace{spans: true}
	return context.WithValue(ctx, RequestTraceKey{}, t), t
}

// SpanTraced reports whether ctx is an exported trip's (WithSpanTrace),
// whose requests' spans show their phases (TracedRequest.Phases).
func SpanTraced(ctx context.Context) bool {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	return ok && t.spans
}

// WithItemTrace returns ctx for a request sent at once with others, as the
// items of a chain's fan-out (chain.go) and a gcpmonitoring collector's
// reads are. Its requests are recorded in a trace of their own, since what
// is learned of a request is recorded on the last one recorded. merge adds
// them to the trip's trace, after the request ended. Without a trace, ctx is
// returned as it is.
func WithItemTrace(ctx context.Context) (_ context.Context, merge func()) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return ctx, func() {}
	}
	item := &RequestTrace{spans: t.spans}
	return context.WithValue(ctx, RequestTraceKey{}, item), func() {
		item.mu.Lock()
		requests := item.requests
		item.mu.Unlock()
		t.mu.Lock()
		t.requests = append(t.requests, requests...)
		t.mu.Unlock()
	}
}

// TracePhases records phases on the last request recorded, the one being
// sent, unless it has them already.
func TracePhases(ctx context.Context, phases []TracedPhase) {
	if len(phases) == 0 {
		return
	}
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.requests); n > 0 && t.requests[n-1].Phases == nil {
		t.requests[n-1].Phases = phases
	}
}

// earlier is the earlier of a and b.
func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// debugRun reports whether ctx belongs to a debug run: a debug probe, a
// debug scrape of a static target or a Collectors page's fetch. Its trips
// record their requests (WithRequestTrace) and count in none of the
// collector's self-metrics (§ 42.17). An exported trip's trace
// (WithSpanTrace) is not a debug run.
func debugRun(ctx context.Context) bool {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	return ok && !t.spans
}

// Requests returns the requests recorded so far.
func (t *RequestTrace) Requests() []TracedRequest {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]TracedRequest(nil), t.requests...)
}

// TraceRequest records a request about to be sent.
func TraceRequest(ctx context.Context, method, url string, header http.Header, host string, redirect bool) {
	TraceRequestAt(ctx, method, url, header, host, redirect)
}

// TracedAt is a request recorded by TraceRequestAt. What is learned about
// it later is recorded on it, rather than on the last request recorded as
// the trace* functions do. Requests sent at once, such as a kubernetes
// collector's listings of several namespaces, each end at their own time.
// The zero TracedAt belongs to a trip without a trace and records nothing.
type TracedAt struct {
	t *RequestTrace
	i int
}

// TraceRequestAt records a request about to be sent, as TraceRequest does,
// and returns where it is recorded.
func TraceRequestAt(ctx context.Context, method, url string, header http.Header, host string, redirect bool) TracedAt {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return TracedAt{}
	}
	// A value of a chain marked secret is never shown (chain.go).
	url = maskSecrets(ctx, url)
	if !t.spans {
		header = maskHeaderSecrets(ctx, header).Clone()
		if header == nil {
			header = http.Header{}
		}
		// Host is shown when it is not the URL's own, as a request.headers
		// Host or a forwarded one makes it.
		if u, err := neturl.Parse(url); host != "" && (err != nil || u.Host != host) {
			header.Set("Host", host)
		}
	} else {
		header = nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	page, _ := ctx.Value(PageKey{}).(int)
	request := TracedRequest{Method: method, URL: url, Header: header, Redirect: redirect, Page: page, started: time.Now()}
	if step := chainStepOf(ctx); step != nil {
		request.Step, request.Item = step.name, step.item
	}
	if t.pending != nil {
		// The connection the request is the first sent on, made before it
		// was recorded: its span begins with the connection.
		request.Phases, request.started = t.pending, earlier(request.started, t.pending[0].Start)
		t.pending = nil
	}
	t.requests = append(t.requests, request)
	return TracedAt{t: t, i: len(t.requests) - 1}
}

// TraceUnsent records a request that failed before it was sent, begun at
// since: the first operation of a connection that could not be made, so a
// debug report's timeline and the trip's spans show the time spent trying
// and why it failed, rather than nothing.
// phases are the connection's phases timed before it failed, and attempt
// which attempt of the connection it was under request.retry, from 0.
func TraceUnsent(ctx context.Context, method, url string, header http.Header, since time.Time, outcome string, phases []TracedPhase, attempt int) {
	at := TraceRequestAt(ctx, method, url, header, "", false)
	at.edit(func(r *TracedRequest) {
		r.started, r.Attempt = earlier(r.started, since), attempt
		if r.Phases == nil {
			r.Phases = phases
		}
	})
	at.Outcome(outcome, true)
}

// edit edits the request a is, under the trace's lock.
func (a TracedAt) edit(edit func(r *TracedRequest)) {
	if a.t == nil {
		return
	}
	a.t.mu.Lock()
	defer a.t.mu.Unlock()
	edit(&a.t.requests[a.i])
}

// Phases records the request's phases, unless it has them already
// (TracePhases).
func (a TracedAt) Phases(phases []TracedPhase) {
	if len(phases) > 0 {
		a.edit(func(r *TracedRequest) {
			if r.Phases == nil {
				r.Phases = phases
			}
		})
	}
}

// traceWithheld records the names of the headers the last request recorded,
// a redirect, was not sent, and why.
func traceWithheld(ctx context.Context, names []string, why string) {
	if len(names) == 0 {
		return
	}
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.requests); n > 0 {
		t.requests[n-1].Withheld, t.requests[n-1].WithheldWhy = names, why
	}
}

// traceBodyError adds to the last request's outcome that its body could not
// be read, so a debug report shows why an answer that began was retried.
func traceBodyError(ctx context.Context, err error) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.requests); n > 0 {
		r := &t.requests[n-1]
		r.Outcome += ", then the body broke off: " + model.CutTo(err.Error(), model.MaxFailureBytes, false)
		r.Duration = time.Since(r.started)
	}
}

// traceWait records, on the last request recorded, the wait before its
// retry or why it was not retried (TracedRequest.Wait).
func traceWait(ctx context.Context, wait string) {
	onLastRequest(ctx, func(r *TracedRequest) { r.Wait = joinWaits(r.Wait, wait) })
}

// onLastRequest calls change with the last request the trace of ctx has
// recorded, under the trace's lock; with none, nothing.
func onLastRequest(ctx context.Context, change func(r *TracedRequest)) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.requests); n > 0 {
		change(&t.requests[n-1])
	}
}

// TraceOutcome records how the last request recorded ended, unless its end
// is recorded already.
func TraceOutcome(ctx context.Context, outcome string) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.requests); n > 0 && t.requests[n-1].Outcome == "" {
		r := &t.requests[n-1]
		// An outcome is a status line or an error's text, either of which
		// the target can make as long as its headers may be: the report
		// shows no more of it than of any failure (model.MaxFailureBytes).
		r.Outcome, r.Duration = model.CutTo(outcome, model.MaxFailureBytes, false), time.Since(r.started)
	}
}

// TraceFailedOutcome is TraceOutcome of a request that failed: it got no
// answer, or lost its connection before one (TracedRequest.Failed).
func TraceFailedOutcome(ctx context.Context, outcome string) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	if n := len(t.requests); n > 0 && t.requests[n-1].Outcome == "" {
		t.requests[n-1].Failed = true
	}
	t.mu.Unlock()
	TraceOutcome(ctx, outcome)
}

// TraceAnswer is TraceOutcome of a request answered, failed when the answer
// refused it, as a mail or FTP server's reply of 400 or more, an IMAP NO or
// BAD or a POP3 -ERR does: the type's counterpart of an HTTP status of 400
// or more, which a debug report's timeline shows as failed.
func TraceAnswer(ctx context.Context, outcome string, refused bool) {
	if refused {
		TraceFailedOutcome(ctx, outcome)
	} else {
		TraceOutcome(ctx, outcome)
	}
}

// traceHTTPOutcome is TraceOutcome of an HTTP answer, whose status it
// records too.
func traceHTTPOutcome(ctx context.Context, resp *http.Response) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	if n := len(t.requests); n > 0 && t.requests[n-1].Outcome == "" {
		t.requests[n-1].Status = resp.StatusCode
	}
	t.mu.Unlock()
	TraceOutcome(ctx, resp.Status)
}

// traceAttempt records which attempt under request.retry the last request
// recorded is.
func traceAttempt(ctx context.Context, attempt int) {
	if attempt == 0 {
		return
	}
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.requests); n > 0 {
		t.requests[n-1].Attempt = attempt
	}
}

// TraceUnusable marks the last request recorded failed, with err as its
// outcome, though its answer was read and recorded: an answer the type
// cannot use, such as a reply of another kind than its command's, fails
// the scrape, and the request is what failed it.
func TraceUnusable(ctx context.Context, err error) {
	onLastRequest(ctx, func(r *TracedRequest) {
		r.Outcome, r.Failed = model.CutTo("error: "+err.Error(), model.MaxFailureBytes, false), true
	})
}

// traceOutcomeNote adds note to the outcome of the last request recorded,
// as a 304 that a cached response answered for says so (revalidate.go).
func traceOutcomeNote(ctx context.Context, note string) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if n := len(t.requests); n > 0 {
		t.requests[n-1].Outcome += note
	}
}

// ChainItemCancelled is what a fan-out's item, and its request, says when
// another item failed the step first under on_item_error: fail.
const ChainItemCancelled = "cancelled: another item failed first"
