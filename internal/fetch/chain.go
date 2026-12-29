//go:build !select_request_types || request_type_http

package fetch

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// An http collector with request.then makes a chain of requests per trip,
// all to its one target: its own request, the chain's first, named first,
// then each step of request.then in order. A request reads values from its
// answer (request.extract, a step's extract), which the later steps send as
// {{chain.<name>}} (chaintemplate.go). A step with for_each makes one
// request per entry of a list value, a fan-out, concurrency at a time and
// at most max_items of them.
//
// Every request is one the collector's own code makes (fetch), with the
// collector's credentials, signing, TLS settings, proxy, retries, rate
// limits and target policy. What the chain adds goes through the context
// (chainreport.go): every request and redirect keeps to the target's
// origin, the requests share a cookie jar, and a login logs in again at
// most once per trip. The whole chain shares one budget, the trip's
// deadline: a probe's timeout bounds the chain, not each request.
//
// The trip's response is the last step's answer (answer: last), or one
// JSON document of every answer (answer: all), keyed by step name, with
// the first request's status and headers. The response carries a
// ChainReport of how each step went, and a failed chain's error is a
// ChainError, which carries it too.

// chainRun is one trip of a chain.
type chainRun struct {
	ctx       context.Context
	target    string
	c         *model.Collector
	overrides RequestOverrides
	forwarded http.Header
	own       HTTPConfig
	// origin is the first request's URL.
	origin *url.URL
	// values are the values read so far, by name.
	values map[string]chainValueRead
	// unread are the values, not optional, that a skipped step would have
	// read, each with that step's name (skips).
	unread map[string]string
	report *ChainReport
	// document is the document of answer: all as it is built, without the
	// brace that ends it (addAnswer), and kept the bytes of the bodies it holds.
	document bytes.Buffer
	kept     int64
	// valueBytes counts the bytes of the values read so far, as text, which are held
	// to the response limit together (keepValue).
	valueBytes atomic.Int64
	// hold counts the memory the trip's answers take (answermemory.go): what is
	// kept of them, the values read and, for answer: last, the last answer, of
	// lastBytes bytes.
	hold      *AnswerHold
	lastBytes int64
	// pasted are the answers pasted on the Collectors page, by step name, for a
	// chain run on them (pastedChain); nil for one that asks the target.
	pasted map[string]*HTTPResponse
}

// ask sends a request of the chain, c's with overrides, and returns its
// answer: the target's, or the one pasted for the step.
func (r *chainRun) ask(ctx context.Context, c *model.Collector, overrides RequestOverrides, forwarded http.Header) (*HTTPResponse, error) {
	if r.pasted == nil {
		return FetchOverHTTP(ctx, r.target, c, overrides, forwarded)
	}
	countChainRequest(ctx)
	step := chainStepOf(ctx).name
	pasted, ok := r.pasted[step]
	if !ok {
		return nil, errors.New("no answer was pasted for it")
	}
	if limit := ResponseLimit(c); int64(len(pasted.Body)) > limit {
		return nil, model.MarkError(fmt.Errorf("response size %d exceeds limit %d", len(pasted.Body), limit), model.ErrLimitExceeded)
	}
	answerHoldOf(ctx).Add(int64(len(pasted.Body)))
	answer := *pasted
	answer.Headers = pasted.Headers.Clone()
	if u, err := requestURL(r.target, c, overrides); err == nil {
		answer.Trip = &HTTPTrip{URL: u}
	}
	return &answer, nil
}

// chainValueRead is a value read from an answer: its value, text or a
// number or, for a json value, a list; its text, as a placeholder writes it,
// rendered once for all the requests that send it; the URL of the answer it came from,
// against which a relative link is resolved; whether it is secret; and
// whether it was found, which an optional one may not be.
type chainValueRead struct {
	value  any
	text   string
	from   *url.URL
	secret bool
	found  bool
}

// fetchChain makes the requests of a chain and returns the trip's
// response.
func fetchChain(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, forwarded http.Header) (*HTTPResponse, error) {
	// The probe's timeout covers every request, so it is applied once,
	// here, and not again by each request's fetch.
	if overrides.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overrides.Timeout)
		defer cancel()
		overrides.Timeout = 0
	}
	ctx = expr.WithMemoryLimit(ctx, c.Limits.MaxExpressionMemory)
	return runChain(ctx, target, c, overrides, forwarded, nil)
}

// runChain makes a chain's requests, or reads the answers pasted for them.
func runChain(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, forwarded http.Header, pasted map[string]*HTTPResponse) (*HTTPResponse, error) {
	own := httpRequest(c)
	origin, err := ResolveRequestURL(target, c, overrides)
	if err != nil {
		return nil, err
	}
	r := &chainRun{ctx: withChainTrip(ctx, origin), target: target, c: c, overrides: overrides, forwarded: forwarded, own: own, origin: origin, values: map[string]chainValueRead{}, unread: map[string]string{}, pasted: pasted, hold: answerHoldOf(ctx)}
	r.report = &ChainReport{Answer: c.Answer}
	first := ChainStepReport{Name: model.ChainFirst, Method: ConfiguredMethod(c), State: ChainStepNotReached}
	if overrides.Method != "" {
		first.Method = overrides.Method
	}
	r.report.Steps = append(r.report.Steps, first)
	for _, step := range own.Then {
		r.report.Steps = append(r.report.Steps, ChainStepReport{Name: step.Name, Method: step.Method, State: ChainStepNotReached, When: step.When, ForEach: step.ForEach != "", OnItemError: step.OnItemError})
	}
	start := time.Now()
	response, err := r.run()
	if response != nil {
		response.Chain = r.report
		response.Duration = time.Since(start)
	}
	return response, err
}

// run makes the chain's requests, each step after the one before.
func (r *chainRun) run() (*HTTPResponse, error) {
	first, done, err := r.first()
	if err != nil || done {
		return first, err
	}
	last := first
	for i, step := range r.own.Then {
		report := &r.report.Steps[i+1]
		skipped, err := r.skips(step, report)
		if err != nil {
			return nil, err
		}
		if skipped {
			continue
		}
		var response *HTTPResponse
		if step.ForEach != "" {
			response, done, err = r.fanOut(step, report)
		} else {
			response, done, err = r.single(step, report)
		}
		if err != nil || done {
			return response, err
		}
		if response != nil {
			last = response
		}
	}
	if r.c.Answer == model.ChainAnswerAll {
		return r.documentOf(first)
	}
	return last, nil
}

// first makes the chain's first request, the collector's own. done says
// the trip ends with the response, which is the first answer, with a
// status the collector does not accept.
func (r *chainRun) first() (response *HTTPResponse, done bool, err error) {
	report := &r.report.Steps[0]
	state := &chainStepState{name: model.ChainFirst, requests: new(atomic.Int64)}
	report.Started = time.Now()
	response, err = r.ask(withChainStep(r.ctx, state), r.c, r.overrides, r.forwarded)
	report.Duration, report.Requests = time.Since(report.Started), int(state.requests.Load())
	report.URL = redact.URL(r.origin, redact.MaskCredentialQueryValues)
	if err != nil {
		return nil, true, r.failed(report, err)
	}
	r.answered(report, response)
	if !AcceptedStatus(r.c, r.overrides, response.StatusCode) {
		return r.refusedStatus(report, response, -1, 0, ""), true, nil
	}
	err = r.read(report, r.own.Extract, response)
	r.masked(report, response)
	if err != nil {
		return nil, true, r.failed(report, err)
	}
	if err := r.keep(report, response); err != nil {
		return nil, true, r.failed(report, err)
	}
	report.State = ChainStepOK
	return response, false, nil
}

// single makes a step that is no fan-out.
func (r *chainRun) single(step model.ChainStep, report *ChainStepReport) (response *HTTPResponse, done bool, err error) {
	report.Started = time.Now()
	if err := cmp.Or(r.checkSkippedValues(step), r.checkPathValues(step)); err != nil {
		return nil, true, r.failed(report, err)
	}
	params := r.params()
	state := &chainStepState{name: step.Name, requests: new(atomic.Int64)}
	response, shown, err := r.send(withChainStep(r.ctx, state), step, params)
	report.Duration, report.Requests, report.URL = time.Since(report.Started), int(state.requests.Load()), shown
	if err != nil {
		return nil, true, r.failed(report, err)
	}
	r.answered(report, response)
	if !stepAccepts(r.c, r.overrides, step, response.StatusCode) {
		return r.refusedStatus(report, response, -1, 0, ""), true, nil
	}
	err = r.read(report, step.Extract, response)
	r.masked(report, response)
	if err != nil {
		return nil, true, r.failed(report, err)
	}
	if err := r.keep(report, response); err != nil {
		return nil, true, r.failed(report, err)
	}
	report.State = ChainStepOK
	return response, false, nil
}

// maskedStart is how much of an answer's start is searched for secret
// values: more than its excerpt, which could otherwise end within one and
// show the part of it before the end.
const maskedStart = 64 << 10

// masked writes the secret values a step read as *** in what its report
// shows of its answer: the start of its body and its headers.
func (r *chainRun) masked(report *ChainStepReport, response *HTTPResponse) {
	n := min(len(response.Body), maskedStart)
	start := string(response.Body[:n])
	if shown := maskSecrets(r.ctx, start); shown != start {
		report.Excerpt = chainExcerpt(append([]byte(shown), response.Body[n:]...))
	}
	report.Headers = maskHeaderSecrets(r.ctx, report.Headers)
}

// answered notes a step's answer in its report.
func (r *chainRun) answered(report *ChainStepReport, response *HTTPResponse) {
	report.Status, report.Headers, report.Bytes, report.Trip = response.StatusCode, response.Headers, len(response.Body), response.Trip
	report.Excerpt = chainExcerpt(response.Body)
}

// chainExcerpt is the start of an answer, as a debug report shows it.
func chainExcerpt(body []byte) string {
	return model.CutTo(string(body), 512, false)
}

// stepAccepts reports whether a step takes status as an answer: by its own
// accept_status, or the collector's.
func stepAccepts(c *model.Collector, overrides RequestOverrides, step model.ChainStep, status int) bool {
	if step.AcceptStatus != nil {
		sc := *c
		sc.Request.AcceptStatus = step.AcceptStatus
		overrides.AcceptStatus = nil
		return AcceptedStatus(&sc, overrides, status)
	}
	return AcceptedStatus(c, overrides, status)
}

// refusedStatus is the trip's response when a step, or an item of a
// fan-out, is answered with a status it does not accept: that answer,
// which the exporter fails as such, its error starting with the step.
func (r *chainRun) refusedStatus(report *ChainStepReport, response *HTTPResponse, item, items int, each string) *HTTPResponse {
	report.State = ChainStepFailed
	if report.Error == "" {
		report.Error = fmt.Sprintf("received HTTP status %d", response.StatusCode)
	}
	r.where(report.Name, item, items, each)
	return response
}

// where notes where the trip failed, in the report and on the request the
// trace failed on, so its span carries the failure.
func (r *chainRun) where(step string, item, items int, each string) {
	markTripFailed(r.ctx, step, item+1)
	r.report.FailedStep = step
	r.report.Failed = fmt.Sprintf("step %q", step)
	if item >= 0 {
		r.report.FailedItem, r.report.Items = item+1, items
		r.report.Failed = fmt.Sprintf("step %q item %d of %d (%q)", step, item+1, items, model.CutTo(each, 64, false))
	}
}

// failed notes in the report that a step failed with err, and returns the
// trip's error, which starts with the step. A fan-out's item that fails
// notes its own place (itemFailed).
func (r *chainRun) failed(report *ChainStepReport, err error) error {
	err = r.shownError(err)
	report.State = ChainStepFailed
	if RanOut(r.ctx, err) {
		report.State, report.Deadline = ChainStepTimedOut, "the trip's deadline"
	}
	if report.Error == "" {
		report.Error = model.CutTo(err.Error(), model.MaxFailureBytes, false)
	}
	r.where(report.Name, -1, 0, "")
	return &ChainError{Report: r.report, err: err}
}

// shownError is err as the chain shows it: a placeholder of a value named
// as the configuration writes it, {{chain.id}} and not the parameter it is
// filled in through, and each value marked secret written as ***.
func (r *chainRun) shownError(err error) error {
	if err == nil {
		return nil
	}
	shown := func(text string) string { return maskSecrets(r.ctx, chainNames.Replace(text)) }
	text := shown(err.Error())
	if text == err.Error() {
		return err
	}
	return &chainShownError{text: text, shown: shown, err: err}
}

// chainShownError is an error with the text the chain shows of it, which
// is still the error it wraps (errors.Is).
type chainShownError struct {
	text  string
	shown func(string) string
	err   error
}

func (e *chainShownError) Error() string { return e.text }

func (e *chainShownError) Unwrap() error { return e.err }

// RewriteText is what the chain shows of a text of the error, so that a
// probe's caller is told what of it is for them (model.CallerText).
func (e *chainShownError) RewriteText(text string) string { return e.shown(text) }

// chainNames writes the parameters a chain fills its placeholders through
// (chaintemplate.go) as the placeholders the configuration writes.
var chainNames = strings.NewReplacer(chainParamPrefix+"chain_", "chain.", chainParamPrefix+"each__", "each.", chainParamPrefix+"each_index", "each_index", chainParamPrefix+"each", "each")

// params are the parameters a step's placeholders are filled from: the
// probe's, but those of the names the chain keeps for itself, and the
// values read so far.
func (r *chainRun) params() map[string]string {
	params := make(map[string]string, len(r.overrides.Params)+len(r.values))
	for name, value := range r.overrides.Params {
		if !strings.HasPrefix(name, chainParamPrefix) {
			params[name] = value
		}
	}
	for name, value := range r.values {
		params[chainValueParam(name)] = value.text
	}
	return params
}

// reportedBytes is how much of a value, or of a fan-out's entry, a report
// keeps: more than any page or log shows of one, and little enough that the
// report of a chain's last trip, which the status page holds, stays small.
const reportedBytes = 512

// reportedText is the text of a value as a report keeps it: its start, and
// *** for a secret one, which is never kept.
func reportedText(text string, secret bool) string {
	if secret {
		return "***"
	}
	// A copy, or the start would keep the whole text in memory.
	return strings.Clone(model.CutTo(text, reportedBytes, false))
}

// ownValue is a value read from an answer that keeps no more than itself in
// memory: a text jq cut from a longer one, or a form's field, is otherwise a
// part of the whole answer, and a fan-out holds the values of up to 1000.
func ownValue(v any) any {
	switch v := v.(type) {
	case string:
		return strings.Clone(v)
	case json.Number:
		return json.Number(strings.Clone(v.String()))
	case []any:
		out := make([]any, len(v))
		for i, entry := range v {
			out[i] = ownValue(entry)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, field := range v {
			out[strings.Clone(name)] = ownValue(field)
		}
		return out
	}
	return v
}

// keepValue is a value read from an answer as the trip keeps it, and its
// text. The values of a trip are held to the response limit together, as they
// are read: a fan-out may read one from each of 1000 answers, whose sizes are
// limited one by one.
func (r *chainRun) keepValue(value any) (any, string, error) {
	text := chainText(value)
	if limit := ResponseLimit(r.c); r.valueBytes.Add(int64(len(text))) > limit {
		return nil, "", model.MarkError(fmt.Errorf("the values the chain reads, with this answer's, exceed the response limit %d together", limit), model.ErrLimitExceeded)
	}
	value = ownValue(value)
	if own, ok := value.(string); ok {
		text = own
	}
	return value, text, nil
}

// chainText is a value as a placeholder writes it: text as it is, a number
// as JSON writes it, and a list or an object as its JSON text.
func chainText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	}
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return ""
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// send sends a step's request with params, and returns its answer and
// the URL it was sent to, masked.
func (r *chainRun) send(ctx context.Context, step model.ChainStep, params map[string]string) (*HTTPResponse, string, error) {
	sc, overrides, err := r.stepRequest(step, params)
	if err != nil {
		return nil, "", err
	}
	shown := ""
	if u, err := requestURL(r.target, sc, overrides); err == nil {
		shown = redact.URL(u, redact.MaskCredentialQueryValues)
	}
	response, err := r.ask(ctx, sc, overrides, stepForwarded(step, r.forwarded))
	return response, maskSecrets(r.ctx, shown), err
}

// stepForwarded are the forwarded headers a step sends: every one, or with
// forwarded_headers: false only those that are no header of the probe's
// choosing: a forwarded Authorization (forward_authorization), the
// collector's credential, and a forwarded Host, which keeps the step on the
// first request's virtual host.
func stepForwarded(step model.ChainStep, forwarded http.Header) http.Header {
	if step.ForwardedHeaders == nil || *step.ForwardedHeaders || forwarded == nil {
		return forwarded
	}
	kept := http.Header{}
	for name, values := range forwarded {
		if strings.EqualFold(name, "Authorization") || strings.EqualFold(name, "Host") {
			kept[name] = values
		}
	}
	return kept
}

// stepRequest is the collector and the overrides a step's request is made
// with: the collector's own, with the step's path or link, method, query,
// headers, body and accepted statuses, and the probe's overrides that the
// first request alone takes left out.
func (r *chainRun) stepRequest(step model.ChainStep, params map[string]string) (*model.Collector, RequestOverrides, error) {
	at := "step " + strconv.Quote(step.Name)
	sc := *r.c
	sc.Request = r.c.Request
	overrides := r.overrides
	overrides.Method, overrides.Body, overrides.Params = "", nil, params
	if step.Path != "" || step.URL != "" {
		overrides.Path, overrides.PathSet = "", false
	}
	if step.Path != "" {
		path, _, err := rewriteChainRefs(at+" path", step.Path)
		if err != nil {
			return nil, overrides, err
		}
		sc.Request.Path = path
	}
	if step.URL != "" {
		link, err := r.link(step)
		if err != nil {
			return nil, overrides, err
		}
		overrides.pageURL = link
	}
	query, err := rewrittenValues(at+" query", step.Query)
	if err != nil {
		return nil, overrides, err
	}
	sc.Request.Query = query
	headers, err := rewrittenValues(at+" headers", step.Headers)
	if err != nil {
		return nil, overrides, err
	}
	sc.Request.Headers = mergedHeaders(r.c.Request.Headers, headers)
	body, contentType, err := stepBody(at, step, params)
	if err != nil {
		return nil, overrides, err
	}
	if contentType != "" && !hasHeader(headers, "Content-Type") {
		// A form or a JSON body says what it is, over a Content-Type the
		// collector sets for its own body; the step's own header wins.
		sc.Request.Headers = mergedHeaders(sc.Request.Headers, map[string]string{"Content-Type": contentType})
	}
	if body != "" {
		overrides.Body = &body
	}
	own := r.own
	own.Method, own.Body, own.Pagination, own.Extract, own.Then = step.Method, "", nil, nil, nil
	sc.Request.Own = own
	if step.AcceptStatus != nil {
		sc.Request.AcceptStatus = step.AcceptStatus
		overrides.AcceptStatus = nil
	}
	if overrides.pageURL != nil && len(query) > 0 {
		// A link's query is kept as it is written, and the step's added to
		// it, each in place of one of the same name.
		u := *overrides.pageURL
		rendered, err := RenderedValues(query, "query", at+" query.", params)
		if err != nil {
			return nil, overrides, err
		}
		added := url.Values{}
		for name, value := range rendered {
			added.Set(name, value)
		}
		u.RawQuery = joinQuery(withoutQueryKeys(u.RawQuery, added), added.Encode())
		overrides.pageURL = &u
	}
	return &sc, overrides, nil
}

// rewrittenValues is a step's header or query values, their chain
// placeholders rewritten.
func rewrittenValues(where string, values map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(values))
	for name, value := range values {
		rewritten, _, err := rewriteChainRefs(where+"."+name, value)
		if err != nil {
			return nil, err
		}
		out[name] = rewritten
	}
	return out, nil
}

// mergedHeaders is the collector's headers with a step's added, each
// replacing one of the same name.
func mergedHeaders(collector, step map[string]string) map[string]string {
	out := make(map[string]string, len(collector)+len(step)+1)
	maps.Copy(out, collector)
	for name, value := range step {
		for other := range out {
			if strings.EqualFold(other, name) {
				delete(out, other)
			}
		}
		out[name] = value
	}
	return out
}

// hasHeader reports whether headers sets name, in any case.
func hasHeader(headers map[string]string, name string) bool {
	for other := range headers {
		if strings.EqualFold(other, name) {
			return true
		}
	}
	return false
}

// stepBody is a step's body with its placeholders filled in, and the
// Content-Type of a form or a JSON body.
func stepBody(at string, step model.ChainStep, params map[string]string) (body, contentType string, err error) {
	switch {
	case step.Body != "":
		rewritten, _, err := rewriteChainRefs(at+" body", step.Body)
		if err != nil {
			return "", "", err
		}
		body, err = TemplateField{at + " body", rewritten, "body"}.Render(params)
		return body, "", err
	case step.Form != nil:
		rendered, err := renderedStepValues(at+" form", step.Form, params)
		if err != nil {
			return "", "", err
		}
		form := url.Values{}
		for name, value := range rendered {
			form.Set(name, value)
		}
		return form.Encode(), "application/x-www-form-urlencoded", nil
	case step.JSON != nil:
		rendered, err := renderedStepValues(at+" json", step.JSON, params)
		if err != nil {
			return "", "", err
		}
		encoded, err := json.Marshal(rendered)
		if err != nil {
			return "", "", fmt.Errorf("%s json: %w", at, err)
		}
		return string(encoded), "application/json", nil
	}
	return "", "", nil
}

// renderedStepValues is a step's form or json values with their
// placeholders filled in, each value as text.
func renderedStepValues(where string, values map[string]string, params map[string]string) (map[string]string, error) {
	rewritten, err := rewrittenValues(where, values)
	if err != nil {
		return nil, err
	}
	return RenderedValues(rewritten, "arg", where+".", params)
}

// link is the URL a step's url names: the link a step read, resolved
// against the answer it came from, which must have the target's origin.
func (r *chainRun) link(step model.ChainStep) (*url.URL, error) {
	name := chainURLPattern.FindStringSubmatch(step.URL)[1]
	value := r.values[name]
	text := value.text
	from := value.from
	if from == nil {
		from = r.origin
	}
	parsed, err := url.Parse(strings.TrimSpace(text))
	if err != nil || text == "" {
		return nil, fmt.Errorf("the value %q is not a link: %q", name, shownValue(value, text))
	}
	link := from.ResolveReference(parsed)
	if !sameOrigin(r.origin, link) {
		onHost, err := onVirtualHost(r.c, r.overrides, r.forwarded, r.origin, link)
		if err != nil {
			return nil, err
		}
		if onHost == nil {
			return nil, fmt.Errorf("the link %q leads to another origin than the target's, %s; a chain asks one target only: %w", shownLink(value, link), originOf(r.origin), ErrTargetRefused)
		}
		link = onHost
	}
	link.RawQuery = sendableQuery(link.RawQuery)
	return link, nil
}

// shownValue is a value as an error may quote it: *** when it is secret.
func shownValue(value chainValueRead, text string) string {
	if value.secret {
		return "***"
	}
	return model.CutTo(text, 128, false)
}

// shownLink is a link as an error may quote it: its query masked, and ***
// when the value is secret.
func shownLink(value chainValueRead, link *url.URL) string {
	if value.secret {
		return "***"
	}
	return redact.URL(link, redact.MaskQueryValues)
}

// read reads the values of a step's extract from its answer. The values
// after one that fails are read too, so a secret one among them is masked in
// what the report shows of the answer.
func (r *chainRun) read(report *ChainStepReport, extract map[string]model.ChainExtract, response *HTTPResponse) error {
	decoded, failed := roomToRead(r.ctx, r.hold, extract, response)
	if failed != nil {
		// No value is read, so a secret one in the answer is not known: the
		// report shows nothing of it.
		report.Excerpt, report.Headers = "", nil
		return failed
	}
	defer decoded()
	answer := answerOf(response)
	for _, name := range model.SortedKeys(extract) {
		e := extract[name]
		value, found, err := extractChainValue(r.ctx, name, e, answer)
		if err != nil {
			failed = cmp.Or(failed, err)
			continue
		}
		value, text, err := r.keepValue(value)
		if err != nil {
			failed = cmp.Or(failed, err)
			continue
		}
		var from *url.URL
		if response.Trip != nil {
			from = response.Trip.URL
		}
		r.values[name] = chainValueRead{value: value, text: text, from: from, secret: e.Secret, found: found}
		if e.Secret && found {
			chainTripOf(r.ctx).keepSecret(value)
		}
		report.Values = append(report.Values, ChainValueReport{Name: name, Text: reportedText(text, e.Secret), Secret: e.Secret, Found: found})
	}
	return failed
}

// roomToRead takes the room in hold to decode an answer that a json value of
// extract is read from, which done gives back once the values are read.
func roomToRead(ctx context.Context, hold *AnswerHold, extract map[string]model.ChainExtract, response *HTTPResponse) (done func(), err error) {
	for _, e := range extract {
		if e.JSON != "" {
			size := len(response.Body)
			return func() { hold.Add(-int64(size) * decodedBytes) }, hold.Work(ctx, size)
		}
	}
	return func() {}, nil
}

// holdKept has the trip's hold count what the chain keeps after a step.
func (r *chainRun) holdKept() {
	r.hold.Settle(r.kept + r.valueBytes.Load() + r.lastBytes)
}

// answerOf is a step's answer as values are read from it.
func answerOf(response *HTTPResponse) *loginAnswer {
	return &loginAnswer{resp: &http.Response{StatusCode: response.StatusCode, Header: response.Headers}, body: response.Body}
}

// extractChainValue reads the value name of an answer, as a steps login reads
// one (extractLoginValue), but a json value may be a list, true or false too.
// found is false for an optional value that is missing or empty; any other is
// an error, which says what was not found, never what was.
func extractChainValue(ctx context.Context, name string, e model.ChainExtract, answer *loginAnswer) (value any, found bool, err error) {
	if e.JSON == "" {
		// The only error is a value not found.
		read, notFound := extractLoginValue(ctx, e.Place(), answer, time.Now())
		value, found = read.Text, notFound == nil
	} else {
		var kind string
		value, kind, err = answer.jq(ctx, e.JSON)
		if errors.Is(err, errNotJSON) {
			return nil, false, errors.New("the answer is not JSON, which a json value is read from")
		}
		if err != nil {
			return nil, false, fmt.Errorf("the json value %q %w", e.JSON, err)
		}
		switch value.(type) {
		case nil, string, json.Number, bool, []any:
			found = value != nil && value != ""
		default:
			return nil, false, fmt.Errorf("the json value %q gave %s; it must give text, a number, true or false, or a list", e.JSON, kind)
		}
	}
	if !found && !e.Optional {
		return nil, false, fmt.Errorf("value %q was not found in the answer", name)
	}
	return value, found, nil
}

// keep keeps a step's answer for the document of answer: all.
func (r *chainRun) keep(report *ChainStepReport, response *HTTPResponse) error {
	defer r.holdKept()
	if r.c.Answer != model.ChainAnswerAll {
		r.lastBytes = int64(len(response.Body))
		return nil
	}
	body, err := documentBody(report.Method, response.Body)
	if err != nil {
		return err
	}
	if r.kept += int64(len(body)); r.kept > ResponseLimit(r.c) {
		return r.documentTooLarge()
	}
	r.addAnswer(report.Name, func(b *bytes.Buffer) {
		_, _ = fmt.Fprintf(b, `{"status":%d,"body":%s}`, response.StatusCode, body)
	})
	// The document has the answer now, and stands for it.
	response.Body = nil
	return nil
}

// addAnswer adds a step's answer to the document of answer: all, under the
// step's name, which is letters, digits and _: write writes its JSON.
func (r *chainRun) addAnswer(step string, write func(*bytes.Buffer)) {
	separator := byte('{')
	if r.document.Len() > 0 {
		separator = ','
	}
	r.document.WriteByte(separator)
	r.document.WriteString(strconv.Quote(step))
	r.document.WriteByte(':')
	write(&r.document)
}

// documentTooLarge is the error of a chain whose answers together pass the
// response limit, which bounds the document of answer: all as it is built.
func (r *chainRun) documentTooLarge() error {
	return model.MarkError(fmt.Errorf("the document of answer: all, with this answer, exceeds the response limit %d", ResponseLimit(r.c)), model.ErrLimitExceeded)
}

// documentBody is an answer's body as the document of answer: all holds
// it: null for a HEAD request's, otherwise the JSON without the white space
// between its parts. It shares no memory with the answer.
func documentBody(method string, body []byte) ([]byte, error) {
	if method == http.MethodHead {
		return []byte("null"), nil
	}
	body = bytes.TrimPrefix(body, utf8BOM)
	var compact bytes.Buffer
	compact.Grow(len(body))
	if json.Compact(&compact, body) != nil {
		return nil, errors.New("the answer is not JSON, which answer: all makes one JSON document of")
	}
	if compact.Len() < len(body)*3/4 {
		// Much white space went: what is held is about what is counted.
		return bytes.Clone(compact.Bytes()), nil
	}
	return compact.Bytes(), nil
}

// documentOf is the trip's response under answer: all: the first answer,
// with a JSON document of every answer, keyed by step name, as its body.
func (r *chainRun) documentOf(first *HTTPResponse) (*HTTPResponse, error) {
	r.document.WriteByte('}')
	if limit := ResponseLimit(r.c); int64(r.document.Len()) > limit {
		return nil, model.MarkError(model.Errorf("the document of answer: all comes to %d bytes, which exceeds the response limit %d", model.Size(r.document.Len()), limit), model.ErrLimitExceeded)
	}
	response := *first
	response.Body = r.document.Bytes()
	response.Headers = first.Headers.Clone()
	response.Headers.Del("Content-Length")
	response.Headers.Del("Content-Encoding")
	response.Headers.Set("Content-Type", "application/json")
	return &response, nil
}

// fanOut makes a fan-out step: one request per entry of its list, up to
// max_items, concurrency at a time.
func (r *chainRun) fanOut(step model.ChainStep, report *ChainStepReport) (*HTTPResponse, bool, error) {
	report.Started = time.Now()
	list, ok := r.values[step.ForEach].value.([]any)
	if !ok && r.values[step.ForEach].value != nil {
		return nil, true, r.failed(report, fmt.Errorf("the value %q is not a list; for_each goes over a list", step.ForEach))
	}
	report.ItemsTotal = len(list)
	if err := cmp.Or(r.checkSkippedValues(step), r.checkPathValues(step)); err != nil && len(list) > 0 {
		return nil, true, r.failed(report, err)
	}
	if len(list) > step.MaxItems {
		report.ItemsCut = len(list) - step.MaxItems
		list = list[:step.MaxItems]
	}
	items := make([]chainItem, len(list))
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	turns := make(chan struct{}, step.Concurrency)
	var wg sync.WaitGroup
	var panicked GoroutinePanics
	var failedOnce sync.Once
	failedAt := -1
	requests := new(atomic.Int64)
	// Every item sends the same values read so far.
	params := r.params()
	// kept counts the bytes of the answers kept for answer: all, so they are
	// held to the response limit as they come, not once all are in memory.
	var kept, described atomic.Int64
	kept.Store(r.kept)
	for i, entry := range list {
		if ctx.Err() != nil {
			break
		}
		select {
		case turns <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		items[i].started = true
		wg.Go(func() {
			defer func() { <-turns }()
			defer panicked.Keep()
			done := r.item(ctx, step, i, entry, params, requests, &kept, &described)
			done.started = true
			items[i] = done
			if done.tooLarge || done.fails && step.OnItemError == model.ChainItemFail {
				failedOnce.Do(func() {
					failedAt = i
					cancel()
				})
			}
		})
	}
	wg.Wait()
	panicked.Raise()
	for i := range items {
		if items[i].merge != nil {
			items[i].merge()
		}
	}
	report.Duration, report.Requests = time.Since(report.Started), int(requests.Load())
	r.kept = kept.Load()
	r.holdKept()
	return r.fannedOut(step, report, items, list, failedAt)
}

// chainItem is one item of a fan-out: how it went, and what it read.
type chainItem struct {
	started bool
	report  ChainItemReport
	// entry is the entry as the list held it, and body the answer, for the
	// document of answer: all.
	entry any
	body  []byte
	// response is the answer of an item that fails the trip with its
	// status; no other is held, since a fan-out may have 1000 of them.
	response *HTTPResponse
	values   map[string]any
	// fails says the item failed; err is its error, nil for a status it
	// does not accept. cancelled says it was cancelled when another item
	// failed first.
	fails, cancelled bool
	err              error
	// tooLarge says that with the item's answer the trip holds more than it
	// may: the document of answer: all or the values read pass the response
	// limit, or the headers maxDescribedBytes. It fails the trip whatever
	// on_item_error says.
	tooLarge bool
	merge    func()
}

// passes notes in an item that with its answer the trip holds more than it
// may.
func (i *chainItem) passes(err error) chainItem {
	i.fails, i.tooLarge, i.err, i.report.Error = true, true, err, err.Error()
	return *i
}

// maxDescribedBytes bounds the headers and URLs a fan-out holds of its items
// for $steps, all together: 16 KiB for each of 1000 items, where one answer's
// headers alone may be 1 MiB (MaxResponseHeaderBytes).
const maxDescribedBytes = 16 << 20

// describedBytes is about how many bytes an item's URL and headers take. The
// URL is held twice, in the report and in the item's HTTPTrip.
func describedBytes(shown string, headers http.Header) int64 {
	n := 2 * len(shown)
	for name, values := range headers {
		n += len(name)
		for _, value := range values {
			n += len(value)
		}
	}
	return int64(n)
}

// item makes one item of a fan-out, its request filled from params and its
// entry. kept and described count, for every item, the bytes of the answers
// kept for answer: all and of the headers and URLs.
func (r *chainRun) item(ctx context.Context, step model.ChainStep, i int, entry any, params map[string]string, requests, kept, described *atomic.Int64) chainItem {
	// The entries of a secret list are shown as *** too.
	each := reportedText(chainText(entry), r.values[step.ForEach].secret)
	item := chainItem{report: ChainItemReport{Index: i, Each: each}, entry: entry, merge: func() {}}
	if err := checkEntry(step, entry); err != nil {
		item.fails, item.err, item.report.Error = true, err, err.Error()
		return item
	}
	params = maps.Clone(params)
	chainEachParams(params, entry, i)
	state := &chainStepState{name: step.Name, item: i + 1, requests: requests}
	ctx, item.merge = WithItemTrace(ctx)
	ctx, hold := HoldAnswerPart(ctx, i)
	defer hold.Release()
	start := time.Now()
	response, shown, err := r.send(withChainStep(ctx, state), step, params)
	item.report.Duration, item.report.URL = time.Since(start), shown
	if err != nil && ctx.Err() != nil && r.ctx.Err() == nil {
		// Cancelled, not failed: another item failed the fan-out first,
		// under on_item_error: fail.
		item.cancelled, item.report.Error = true, ChainItemCancelled
		cancelLastRequest(ctx, ChainItemCancelled)
		return item
	}
	if err != nil {
		err = r.shownError(err)
		item.fails, item.err, item.report.Error = true, err, model.CutTo(err.Error(), model.MaxFailureBytes, false)
		return item
	}
	item.report.Status, item.report.Headers, item.report.Bytes, item.report.Trip = response.StatusCode, response.Headers, len(response.Body), response.Trip
	if described.Add(describedBytes(shown, response.Headers)) > maxDescribedBytes {
		return item.passes(model.MarkError(fmt.Errorf("the headers of the step's answers, with this one's, exceed %d bytes together", maxDescribedBytes), model.ErrLimitExceeded))
	}
	if !stepAccepts(r.c, r.overrides, step, response.StatusCode) {
		item.fails, item.report.Error = true, fmt.Sprintf("received HTTP status %d", response.StatusCode)
		if step.OnItemError == model.ChainItemFail {
			item.response = response
		}
		return item
	}
	item.values = make(map[string]any, len(step.Extract))
	decoded, err := roomToRead(ctx, hold, step.Extract, response)
	if err != nil && ctx.Err() != nil && r.ctx.Err() == nil {
		item.cancelled, item.report.Error = true, ChainItemCancelled
		return item
	}
	if err != nil {
		item.fails, item.err, item.report.Error, item.report.Headers = true, err, err.Error(), nil
		return item
	}
	defer decoded()
	answer := answerOf(response)
	for _, name := range model.SortedKeys(step.Extract) {
		value, _, err := extractChainValue(ctx, name, step.Extract[name], answer)
		if err != nil && ctx.Err() != nil && r.ctx.Err() == nil {
			// The jq expression was stopped by the cancellation.
			item.cancelled, item.report.Error = true, ChainItemCancelled
			return item
		}
		if err != nil {
			item.fails, item.err, item.report.Error = true, err, err.Error()
			return item
		}
		if value, _, err = r.keepValue(value); err != nil {
			return item.passes(err)
		}
		item.values[name] = value
	}
	if r.c.Answer == model.ChainAnswerAll {
		body, err := documentBody(step.Method, response.Body)
		if err != nil {
			item.fails, item.err, item.report.Error = true, err, err.Error()
			return item
		}
		if kept.Add(int64(len(body))) > ResponseLimit(r.c) {
			return item.passes(r.documentTooLarge())
		}
		item.body = body
		r.hold.Add(int64(len(body)))
	}
	return item
}

// fannedOut ends a fan-out step: it reads the values its items read, as
// lists, keeps the answers for answer: all, and fails the trip when an
// item failed under on_item_error: fail.
func (r *chainRun) fannedOut(step model.ChainStep, report *ChainStepReport, items []chainItem, list []any, failedAt int) (*HTTPResponse, bool, error) {
	// A value of a fan-out is a list, an empty one over an empty list.
	values := make(map[string][]any, len(step.Extract))
	for name := range step.Extract {
		values[name] = make([]any, 0, len(items))
	}
	for i := range items {
		item := &items[i]
		if !item.started {
			continue
		}
		report.Items = append(report.Items, item.report)
		if item.report.Status != 0 {
			report.Status, report.Headers, report.Bytes = item.report.Status, item.report.Headers, item.report.Bytes
		}
		if item.fails {
			report.ItemsFailed++
			if report.Error == "" {
				report.Error = fmt.Sprintf("item %d of %d (%q): %s", i+1, len(list), model.CutTo(item.report.Each, 64, false), item.report.Error)
			}
		}
		for _, name := range model.SortedKeys(step.Extract) {
			values[name] = append(values[name], item.values[name])
		}
	}
	if len(report.Items) > 0 {
		report.URL = report.Items[0].URL
	}
	done, cut := 0, false
	ended := r.ctx.Err()
	for i := range items {
		if errors.Is(items[i].err, ErrAnswerMemory) {
			// What the time went on, which the deadline alone does not say.
			ended = items[i].err
		}
		if items[i].started && !items[i].fails && !items[i].cancelled {
			done++
		} else if !items[i].started || RanOut(r.ctx, items[i].err) || errors.Is(items[i].err, context.Canceled) {
			cut = true
		}
	}
	if errors.Is(r.ctx.Err(), context.Canceled) && cut {
		// The probe's client went away, or the exporter is shutting down.
		return nil, true, r.failed(report, fmt.Errorf("the trip was cancelled after %d of %d items: %w", done, len(list), r.ctx.Err()))
	}
	if r.ctx.Err() != nil && cut {
		// The deadline came before every item was answered; one that
		// comes after does not fail the fan-out.
		report.State, report.Deadline = ChainStepTimedOut, "the trip's deadline"
		err := fmt.Errorf("the trip's deadline came after %d of %d items: %w", done, len(list), ended)
		report.Error = err.Error()
		r.where(step.Name, -1, 0, "")
		return nil, true, &ChainError{Report: r.report, err: err}
	}
	if failedAt >= 0 {
		item := &items[failedAt]
		r.where(step.Name, failedAt, len(list), item.report.Each)
		report.State = ChainStepFailed
		if item.err == nil {
			return item.response, true, nil
		}
		if RanOut(r.ctx, item.err) {
			report.State, report.Deadline = ChainStepTimedOut, "the trip's deadline"
		}
		return nil, true, &ChainError{Report: r.report, err: item.err}
	}
	for _, name := range model.SortedKeys(step.Extract) {
		list, secret := values[name], step.Extract[name].Secret
		text := chainText(list)
		r.values[name] = chainValueRead{value: list, text: text, secret: secret, found: true}
		if secret {
			chainTripOf(r.ctx).keepSecret(list)
		}
		report.Values = append(report.Values, ChainValueReport{Name: name, Text: reportedText(text, secret), Secret: secret, Found: true})
	}
	for i := range report.Items {
		report.Items[i].Headers = maskHeaderSecrets(r.ctx, report.Items[i].Headers)
	}
	report.Headers = maskHeaderSecrets(r.ctx, report.Headers)
	if r.c.Answer == model.ChainAnswerAll {
		r.addAnswer(step.Name, func(b *bytes.Buffer) { writeItems(b, items) })
	}
	report.State = ChainStepOK
	if report.ItemsFailed > 0 {
		report.State = ChainStepFailed
	}
	return nil, false, nil
}

// writeItems writes a fan-out's items, all of them asked, as the document of
// answer: all holds them: a list of each one's entry with its answer or its
// error.
func writeItems(b *bytes.Buffer, items []chainItem) {
	b.WriteByte('[')
	for i := range items {
		item := &items[i]
		if i > 0 {
			b.WriteByte(',')
		}
		each, _ := json.Marshal(item.entry)
		if item.fails {
			said, _ := json.Marshal(item.report.Error)
			_, _ = fmt.Fprintf(b, `{"each":%s,"error":%s}`, each, said)
			continue
		}
		_, _ = fmt.Fprintf(b, `{"each":%s,"status":%d,"body":%s}`, each, item.report.Status, item.body)
	}
	b.WriteByte(']')
}

func init() { pastedChain = runPastedChain }

// runPastedChain runs a chain on answers pasted on the Collectors page: first is
// the first request's, and steps each step's by name, a fan-out step's
// used for every item. No request is sent. The report shows the URLs the
// chain would ask target for.
func runPastedChain(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, first *HTTPResponse, steps map[string]*HTTPResponse) (*HTTPResponse, error) {
	if target == "" {
		target = pastedTarget(c)
	}
	pasted := map[string]*HTTPResponse{model.ChainFirst: first}
	maps.Copy(pasted, steps)
	return runChain(ctx, target, c, overrides, nil, pasted)
}

// pastedTarget is the target the URLs of a chain run on pasted answers
// without one are shown on: a name that is no host's, under the first
// scheme the collector's allowed_schemes takes, http when it sets none or
// takes http.
func pastedTarget(c *model.Collector) string {
	scheme := "http"
	if schemes := c.Request.AllowedSchemes; len(schemes) > 0 && !slices.ContainsFunc(schemes, func(s string) bool { return strings.EqualFold(s, "http") }) {
		scheme = strings.ToLower(schemes[0])
	}
	return scheme + "://target.invalid"
}
