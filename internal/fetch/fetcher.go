package fetch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// HTTPResponse is what a fetch returned, whatever the request type. It holds
// a status, headers and a body. For a localfile collector reading a
// directory, it holds the files it read instead. Target and Collector say
// what was fetched, and Duration how long it took.
type HTTPResponse struct {
	StatusCode int
	// NoStatus says the answer has no status of its own, as a local file's
	// has not: StatusCode is only what lets it through the status check.
	NoStatus bool
	// GRPCCode is a grpc call's status code: 0 for OK, or a code the
	// collector accepts (request.accept_codes).
	GRPCCode  *int
	Headers   http.Header
	Body      []byte
	Target    string
	Collector string
	Duration  time.Duration
	// RedirectWithheld says where the answer came from when a redirect led
	// there and the request's headers were not sent to it. That happens when the
	// host is neither the request's own origin nor one of the collector's
	// request.redirect_trusted_hosts (redirecttrust.go). The text is the one the
	// error of a failing status continues with: "from <host>, where a redirect
	// led: ...". It is "" otherwise.
	RedirectWithheld string
	// NotRetried says why an answer with a retried status was not retried
	// though attempts were left, in the words its failing status's error
	// continues with. Under request.retry.retry_after, this is when its
	// Retry-After asked for a wait longer than the probe's time left. "" otherwise.
	NotRetried string
	// Partial says what an answer made of many calls lacks, since some of
	// them failed or were not made: how many came back and the first error,
	// such as "11 of 53 read: ...". It is "" for a whole answer.
	Partial string
	// Directory is set instead of Body by a localfile collector reading a
	// directory: every file it read, each to be decoded on its own.
	Directory *DirectoryRead
	// Rows is a sql collector's answer: the rows its statement returned. Each
	// row is a map of its columns to their values. A column whose value is NULL
	// is left out. Body holds the same rows as JSON, for whatever shows an
	// answer. The decoder passes Rows to the transforms unchanged
	// (internal/fetch/sql).
	Rows []any
	// NamedRows is, of a sql collector of several statements
	// (request.statements), each one's rows, as Rows are, by its name; Rows
	// and Columns are then nil.
	NamedRows map[string]any
	// Columns holds the names of a sql collector's columns, in the statement's
	// order. It includes a column that is NULL in every row, which no row of Rows
	// has. A csv rule that reads such a column then reads empty cells, not a
	// column missing from the answer.
	Columns []string
	// Pages is what an http collector's request.pagination fetched: each page
	// requested, and whether it stopped at max_pages with another page still to
	// come. Body is then the pages merged into one document, and Headers are the
	// first page's. When a page after the first was answered with a status the
	// collector does not accept, StatusCode, Headers and Body are that page's
	// instead (pagination.go). Pages is nil without request.pagination.
	Pages *PagesRead
	// Chain is how the requests of an http collector's chain went, nil for
	// a collector without request.then (chain.go).
	Chain *ChainReport
	// Conditional says the request carried the validators of a cached response
	// (revalidate.go). NotModified says the target answered it with 304 Not
	// Modified. The response is then the cached one, with its status and body,
	// and its headers updated from the 304's.
	Conditional, NotModified bool
	// url is the URL the answer came from, the last redirect's.
	url string
	// Trip is what the request an http or graphite collector's answer
	// came from was besides its answer (HTTPTrip); nil for every other
	// request type, and for a response the Collectors page was given.
	Trip *HTTPTrip
}

// PagesRead is what request.pagination fetched for one trip.
type PagesRead struct {
	// Pages is every page asked for, in order, the first included.
	Pages []PageRead
	// MoreLeft says the trip stopped at request.pagination.max_pages while
	// the last page named another, or, for page and offset, held items.
	MoreLeft bool
	// Merged says the response is every page, all accepted, merged into one
	// document, or the first page alone when it was the only one. When unset,
	// the response is the last page's, whose status the collector does not
	// accept.
	Merged bool
}

// PageRead is one page request.pagination asked for: its URL, its status and
// the size of its body.
type PageRead struct {
	URL    string
	Status int
	Bytes  int
}

// Status is the answer's status as rules read it, $status in jq and yq and
// response.status_code in Python: the HTTP status, a grpc call's status code,
// or nil for an answer without one, such as a local file's.
func (r *HTTPResponse) Status() any {
	switch {
	case r == nil || r.NoStatus:
		return nil
	case r.GRPCCode != nil:
		return *r.GRPCCode
	case r.StatusCode != 0:
		return r.StatusCode
	}
	return nil
}

// GraphiteContentType is the Content-Type a local file of carbon plaintext
// lines is given by its extension, .graphite or .carbon, so decoder.type auto
// reads it with the graphite decoder.
const GraphiteContentType = "text/x-graphite"

// FetchOverHTTP performs one HTTP request of c to target: the request of
// an http collector, and of a graphite one, whose requests are HTTP
// requests (internal/fetch/graphite).
func FetchOverHTTP(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, forwarded ...http.Header) (*HTTPResponse, error) {
	// A static target's own tls block replaces the collector's for every
	// request of the trip: its pages, its redirects, which are judged by
	// the client certificate it presents, and its login.
	c = withTargetTLS(c, overrides)
	u, err := requestURL(target, c, overrides)
	if err != nil {
		return nil, err
	}
	transport, followRedirects := tripTransport(c, overrides)
	// The connection pool is shared by every request made with the same TLS
	// and HTTP/2 settings (transport.go). So a static target with its own tls
	// block gets its own pool, and a connection made with one client
	// certificate never carries a request that must present another.
	client, err := HTTPClient(withProxy(transport, c), followRedirects, 0)
	if err != nil {
		return nil, err
	}
	if trip := chainTripOf(ctx); trip != nil {
		// The steps of a chain share the trip's cookies (chain.go).
		client.Jar = trip.jar
	}
	// The collector's allowed_targets and denied_targets, checked here, on
	// every redirect and on every connection the request makes, with the
	// transport's own idea of what goes through a proxy.
	var proxy func(*http.Request) (*url.URL, error)
	if transport := baseTransport(client.Transport); transport != nil {
		proxy = transport.Proxy
	}
	ctx, err = withTargetPolicy(ctx, c, u, proxy, overrides.TLS != nil, transport.ipFamily)
	if err != nil {
		// The request is not sent; the timeline and the trace show why.
		TraceUnsent(ctx, requestMethod(c, overrides), u.String(), nil, time.Now(), "error: "+err.Error(), nil, 0)
		return nil, err
	}
	if guard, ok := ctx.Value(PolicyGuardKey{}).(*PolicyGuard); ok {
		guard.formPost = overrides.FormPost
	}
	// Every request the trip sends from here on, its login's, its
	// redirects' and its retries' among them, waits for its turn under the
	// rate limit (ratelimit.go).
	ctx = withRateLimit(ctx, c, overrides)
	requestContext := ctx
	cancel := func() {}
	if overrides.Timeout > 0 {
		requestContext, cancel = context.WithTimeout(ctx, overrides.Timeout)
	}
	defer cancel()
	// The request's deadline, the probe's or its own, is passed to its dials as
	// a value, because net/http keeps values where it drops the deadline. A
	// prefer_ip4 or prefer_ip6 dial gives the first family half of the time
	// left (ipfamily.go).
	requestContext = withDialDeadline(requestContext)
	t := &httpTrip{ctx: requestContext, target: target, c: c, overrides: overrides, forwarded: forwarded, u: u, client: client, proxy: proxy}
	if err := t.prepare(); err != nil {
		return nil, err
	}

	// Its time for the room is the request's, as its time for a connection is.
	answered, err := answerHoldOf(requestContext).Request(requestContext)
	if err != nil {
		return nil, err
	}
	defer answered()

	// The login is made, or its token taken from those kept, once the
	// target has passed the collector's policy, so a target the policy
	// refuses never has a login made for it.
	if t.login, err = startLogin(ctx, target, c, overrides, forwarded, hostOverride(t.headers, forwarded...)); err != nil {
		return nil, err
	}
	if overrides.Authorization != "" {
		t.authorization = overrides.Authorization
	} else if !t.login.sends("Authorization") {
		// A static target's login sent in Authorization replaces the
		// collector's credential, as the target's own credential does.
		if t.authorization, err = CollectorAuthorization(c, forwarded...); err != nil {
			return nil, err
		}
	}
	// A cached response is revalidated only by a request that may be
	// conditional (Revalidable) and that neither the collector nor the probe
	// has made conditional itself. No method counts as GET, as for a graphite
	// request, which leaves request.method unset.
	t.cached = revalidationFrom(ctx)
	if t.cached != nil && (overrides.pageURL != nil || (t.method != "" && t.method != http.MethodGet && t.method != http.MethodHead) || setsConditional(t.headers, forwarded)) {
		t.cached = nil
	}
	if t.cached != nil {
		// Its redirects are as conditional as it is (conditionalHop).
		t.ctx = context.WithValue(t.ctx, conditionalKey{}, t.cached)
	}
	return t.send()
}

// tripTransport is how the connections of a request of c are made, and
// whether it follows redirects: the collector's settings, with a static
// target's or a probe's overrides of them.
func tripTransport(c *model.Collector, overrides RequestOverrides) (TransportSettings, bool) {
	settings := TransportSettings{
		TLS:         c.Request.TLS,
		EnableHTTP2: c.Request.EnableHTTP2,
		policy:      PolicyOf(c),
		// new_connection sends every request of the trip on a connection
		// made for it, from a pool that keeps none (transport.go).
		newConnections: c.Request.NewConnection,
		// ip_family is the family every connection of the trip is made over
		// (ipfamily.go).
		ipFamily: c.Request.IPFamily,
	}
	if overrides.InsecureSkipVerify != nil {
		settings.TLS.InsecureSkipVerify = *overrides.InsecureSkipVerify
	}
	// Go only negotiates HTTP/2 on a custom transport when it is asked to,
	// so this defaults to the protocol the exporter has always used. It
	// applies to HTTPS targets: cleartext HTTP/2 is not negotiated.
	if overrides.EnableHTTP2 != nil {
		settings.EnableHTTP2 = *overrides.EnableHTTP2
	}
	if overrides.NewConnection != nil {
		settings.newConnections = *overrides.NewConnection
	}
	if overrides.IPFamily != "" {
		settings.ipFamily = overrides.IPFamily
	}
	followRedirects := c.Request.FollowRedirects
	if overrides.FollowRedirects != nil {
		followRedirects = *overrides.FollowRedirects
	}
	return settings, followRedirects
}

// httpTrip is one request of an http or graphite collector, with its
// retries: what fetch has settled before the first attempt is sent.
type httpTrip struct {
	// ctx is the request's context: the probe's, or the shorter one of a
	// timeout of its own.
	ctx       context.Context
	target    string
	c         *model.Collector
	overrides RequestOverrides
	forwarded []http.Header
	u         *url.URL
	client    *http.Client
	proxy     func(*http.Request) (*url.URL, error)

	method, body, contentType string
	headers                   map[string]string
	retry                     model.RetryConfig
	login                     *requestLogin
	authorization             string
	cached                    *CachedResponse

	start time.Time
	limit int64
	// protocolErrors counts the attempts that ended with their HTTP/2
	// connection closed for a protocol error before the answer's headers.
	protocolErrors int
}

// prepare settles the request's method, body, headers and retry.
func (t *httpTrip) prepare() error {
	var err error
	t.method, t.body = methodBody(t.c)
	if t.overrides.Method != "" {
		t.method = t.overrides.Method
	}
	if t.overrides.Body != nil {
		t.body = *t.overrides.Body
	} else if HasPathParams(t.body) {
		if t.body, err = (TemplateField{"request.body", t.body, "body"}).Render(t.overrides.Params); err != nil {
			return err
		}
	}
	if t.headers, err = RenderedValues(t.c.Request.Headers, "header", "request.headers.", t.overrides.Params); err != nil {
		return err
	}
	t.retry = RetryOf(t.c, t.overrides)
	if t.overrides.FormPost {
		// The query, the type's own parameters and request.query alike,
		// goes in the body. The request only reads, so it is retried as a
		// GET would be.
		t.method, t.body, t.contentType = http.MethodPost, t.u.RawQuery, "application/x-www-form-urlencoded"
		t.u.RawQuery = ""
		t.retry.NonIdempotent = true
	}
	if !t.retry.NonIdempotent && !IdempotentMethod(t.method) {
		t.retry.Attempts = 0
	}
	return nil
}

// send sends the request, and again for each retry, and returns its answer.
func (t *httpTrip) send() (*HTTPResponse, error) {
	t.start = time.Now()
	CountRequest(t.ctx)
	t.limit = ResponseLimit(t.c)
	// Timing a request's phases costs a trace of nine hooks per attempt. That
	// cost is skipped for a collector whose rules read neither $timings nor
	// $remote_ip, the address the trace sees the connection made to
	// (model.Collector.TimingsUnread). A debug run times them regardless of the
	// rules, since its report shows them. So does a trip exported as a trace,
	// whose requests' spans show them (TracedRequest.Phases).
	timed := !t.c.TimingsUnread || debugRun(t.ctx) || SpanTraced(t.ctx)
	for attempt := 0; attempt <= t.retry.Attempts; attempt++ {
		response, next, err := t.try(attempt, timed)
		switch {
		case err != nil:
			return nil, err
		case next == tryRelogin:
			// Sent again after a new login, which is no attempt of
			// request.retry.
			attempt--
		case next == tryDone:
			return response, nil
		}
	}
	// Every attempt returns or continues, and the last cannot continue.
	panic("unreachable")
}

// tryNext is what follows an attempt that returned no error.
type tryNext int

const (
	// tryDone: the attempt's answer, or error, is the request's.
	tryDone tryNext = iota
	// tryRetry: the attempt failed and is retried, after the wait.
	tryRetry
	// tryRelogin: the request is sent again with the token of a new login.
	tryRelogin
)

// try makes attempt, within its retry.attempt_timeout.
func (t *httpTrip) try(attempt int, timed bool) (*HTTPResponse, tryNext, error) {
	// Each attempt times its own requests: what the answer carries is
	// of the attempt that brought it (HTTPTrip).
	attemptStart := time.Now()
	attemptContext, cancel := AttemptContext(t.ctx, t.retry)
	defer cancel()
	// A stream's reading ends its request.
	var stop context.CancelCauseFunc
	if readsHTTPStream != nil && readsHTTPStream(t.c) {
		attemptContext, stop = context.WithCancelCause(attemptContext)
		defer stop(nil)
	}
	var timing *TripTrace
	if timed {
		timing = NewTripTrace(t.ctx, attemptStart)
		attemptContext = httptrace.WithClientTrace(attemptContext, timing.Hooks())
	}
	req, err := t.request(attemptContext, attempt)
	if err != nil {
		return nil, tryDone, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		// A redirect refused returns the answer that asked for it, which
		// its hop counted; a request that got none counts here.
		if resp == nil {
			CountType(t.ctx, "responses_total", "none", 1)
		}
		timing.RecordPhases()
		if err := t.failed(attemptContext, err, attempt, time.Since(attemptStart)); err != nil {
			return nil, tryDone, err
		}
		return nil, tryRetry, nil
	}
	traceHTTPOutcome(t.ctx, resp)
	CountType(t.ctx, "responses_total", StatusClass(resp.StatusCode), 1)
	body, readErr, closeErr, err := t.read(attemptContext, stop, resp)
	if err != nil {
		return nil, tryDone, err
	}
	// The body is counted (answermemory.go) for as long as the trip has it:
	// by whoever is given it, or no longer than this attempt.
	hold, counted := answerHoldOf(t.ctx), int64(len(body))
	defer func() { hold.Add(-counted) }()
	trip := timing.trip(resp, attemptStart, time.Now())
	// A connection through a proxy is to the proxy, whose address is
	// not the target's: $remote_ip is then the address the proxy was asked
	// for (proxypin.go), or null when it was asked for the name.
	if trip.RemoteIP.IsValid() && resp.Request != nil && ViaProxy(t.proxy, resp.Request.URL) {
		trip.RemoteIP = netip.Addr{}
		if guard, ok := t.ctx.Value(PolicyGuardKey{}).(*PolicyGuard); ok {
			if pin, pinned := guard.pinOf(resp.Request.URL.Hostname()); pinned {
				trip.RemoteIP = pin
			}
		}
	}
	if readErr != nil {
		readErr = attemptTimedOut(attemptContext, t.ctx, t.retry, redact.URLErrors(readErr))
		traceBodyError(t.ctx, readErr)
		// A connection that broke while the body was being read is
		// retried as one that broke before the answer began, unless the
		// probe's own time is what ran out.
		if attempt < t.retry.Attempts && t.ctx.Err() == nil {
			if waitErr := RetryingWait(t.ctx, RetryWait(t.retry, attempt), "retry.backoff", time.Since(attemptStart), FailureReason(readErr)); waitErr != nil {
				return nil, tryDone, fmt.Errorf("reading response: %w (%w)", readErr, waitErr)
			}
			return nil, tryRetry, nil
		}
		return nil, tryDone, fmt.Errorf("reading response: %w", readErr)
	}
	if closeErr != nil {
		return nil, tryDone, fmt.Errorf("closing response: %w", closeErr)
	}
	if int64(len(body)) > t.limit {
		// Reading stopped one byte past the limit, so the size is not
		// known and is not made up.
		return nil, tryDone, model.MarkError(fmt.Errorf("response size exceeds limit %d", t.limit), model.ErrLimitExceeded)
	}
	// A 401 to a request that logged in, or a status in login.relogin_on, means
	// the target refuses the token, which may have been revoked or expired
	// early. The token is dropped and the request is sent once more with a
	// token from a new login. This is not an attempt of request.retry, and it is
	// made within the request's deadline. A 401 from where a redirect led
	// without the token, to another origin, refused no token, and is handled
	// like any other answer.
	if t.login.refuses(resp.StatusCode) && t.login.carried(resp.Request) && mayRelogin(t.ctx, t.login.token()) {
		again, err := t.login.again(t.ctx)
		if err != nil {
			return nil, tryDone, err
		}
		if again {
			return nil, tryRelogin, nil
		}
	}
	if response, retried := t.answer(resp, body, trip, attempt, time.Since(attemptStart)); !retried {
		counted -= int64(len(response.Body))
		return response, tryDone, nil
	}
	return nil, tryRetry, nil
}

// request is the request of an attempt, to be sent with ctx.
func (t *httpTrip) request(ctx context.Context, attempt int) (*http.Request, error) {
	var body io.Reader
	if t.body != "" {
		body = strings.NewReader(t.body)
	}
	req, err := http.NewRequestWithContext(ctx, t.method, t.u.String(), body)
	if err != nil {
		return nil, err
	}
	if t.contentType != "" {
		req.Header.Set("Content-Type", t.contentType)
	}
	for k, v := range t.headers {
		setRequestHeader(req, k, v)
	}
	for k, v := range t.overrides.TypeHeaders {
		req.Header.Set(k, v)
	}
	if t.authorization != "" {
		req.Header.Set("Authorization", t.authorization)
	}
	t.login.set(req)
	if len(t.forwarded) > 0 {
		for k, v := range t.forwarded[0] {
			if strings.EqualFold(k, "Accept-Encoding") {
				// Never forwarded (CheckHeaderNames says why): Prometheus
				// asks the exporter for gzip on every scrape, which is no
				// reason to ask the target.
				continue
			}
			if strings.EqualFold(k, "Host") {
				if len(v) > 0 {
					req.Host = v[len(v)-1]
				}
				continue
			}
			req.Header[k] = append([]string(nil), v...)
		}
	}
	// Set on every attempt, so a retry and the request sent again after a
	// new login are as conditional as the first.
	if t.cached.from(req.URL) {
		setConditional(req, t.cached)
	}

	// A request refused here is refused again on every attempt, so it ends
	// the trip.
	waited, err := waitRateLimit(t.ctx, req.URL)
	if err != nil {
		return nil, err
	}
	span := PropagateTrace(t.ctx, req.Header, false)
	// Signed last, over the request as it is sent (httpsign.go).
	if signHTTPRequest != nil {
		if err := signHTTPRequest(t.ctx, t.c, req, t.body); err != nil {
			return nil, err
		}
	}
	TraceRequest(t.ctx, req.Method, req.URL.String(), req.Header, req.Host, false)
	TraceSpanID(t.ctx, span)
	traceAttempt(t.ctx, attempt)
	countChainRequest(t.ctx)
	traceRateLimitWait(t.ctx, waited, false)
	return req, nil
}

// failed handles an attempt that got no answer, err, after took: it returns
// nil when the attempt is to be made again, or the error the request fails
// with. attemptContext is the attempt's context.
func (t *httpTrip) failed(attemptContext context.Context, err error, attempt int, took time.Duration) error {
	// Go's error quotes the whole URL, request.query included, and of an
	// answer that is no HTTP, its first line, which a probe's caller is not
	// told (answerquoted.go).
	err = attemptTimedOut(attemptContext, t.ctx, t.retry, WithAnswerWithheld(redact.URLErrors(err)))
	TraceFailedOutcome(t.ctx, "error: "+err.Error())
	// Headers over the bound are over it on every attempt, and Go's own
	// words for it name neither the limit's reason nor what to do about it.
	if responseHeadersTooLarge(err) {
		return model.MarkError(fmt.Errorf("the response headers are larger than %d bytes, the most the exporter reads of a response's headers, whatever max_response_bytes allows its body; the target has to send fewer or smaller headers", MaxResponseHeaderBytes), model.ErrLimitExceeded)
	}
	// Over HTTP/2, the same answer usually ends as a connection the client
	// closed for a protocol error. That error says nothing about headers and
	// has other causes too, so it cannot be called a limit. Go hands that
	// one error to every request waiting on the connection, so the first one
	// may be caused by another request's answer. It is therefore retried
	// once, as one of the collector's retries, on a connection of its own
	// (onOwnConnection). The request whose answer closed the first
	// connection is retried at the same moment, and on a shared connection it
	// would close that one too. A second error is therefore caused by this
	// request's own answer. What broke the protocol twice is not sent again,
	// so the request ends there, and the error says where to look.
	if http2ProtocolError(err) {
		t.protocolErrors++
		if t.protocolErrors == 1 && attempt < t.retry.Attempts && t.ctx.Err() == nil {
			if waitErr := RetryingWait(t.ctx, RetryWait(t.retry, attempt), "retry.backoff", took, RetryProtocol); waitErr != nil {
				return fmt.Errorf("HTTP request failed: %w (%w)", err, waitErr)
			}
			t.client = onOwnConnection(t.client)
			return nil
		}
		closed := "in answer to this request or to another on the same connection, and the request had no retry left to be sent again on a new one"
		if t.protocolErrors > 1 {
			closed = "as the connection before it was, so the request is not retried again"
		}
		return fmt.Errorf("HTTP request failed: %w: the HTTP/2 connection was closed over what the target sent, %s; an answer whose headers are larger than %d bytes, the most the exporter reads of a response's headers, ends this way over HTTP/2, so look at the size of the target's response headers first", err, closed, MaxResponseHeaderBytes)
	}
	// Each of these is refused again on every attempt: a refused target, a
	// redirect that would send the body or show the client certificate to a
	// host that is not trusted, a request the rate limit would delay past the
	// deadline, and proxy credentials that could not be read. So is a name
	// that does not exist, which the error says.
	var redirectRefused *redirectRefusedError
	var proxyCredentials *proxyCredentialsError
	if attempt < t.retry.Attempts && t.ctx.Err() == nil && unresolvedName(err) {
		return fmt.Errorf("HTTP request failed: %w (%s)", err, unresolvedNote)
	}
	if attempt < t.retry.Attempts && t.ctx.Err() == nil && !errors.Is(err, ErrTargetRefused) && !errors.As(err, &redirectRefused) && !errors.Is(err, errRateLimitRefused) && !errors.As(err, &proxyCredentials) {
		if waitErr := RetryingWait(t.ctx, RetryWait(t.retry, attempt), "retry.backoff", took, FailureReason(err)); waitErr != nil {
			return fmt.Errorf("HTTP request failed: %w (%w)", err, waitErr)
		}
		return nil
	}
	return fmt.Errorf("HTTP request failed: %w", err)
}

// read reads and closes the body of resp. err refuses the answer before it
// is read; readErr and closeErr are what reading and closing it returned.
func (t *httpTrip) read(ctx context.Context, stop context.CancelCauseFunc, resp *http.Response) (body []byte, readErr, closeErr, err error) {
	// A Content-Length over the limit refuses the answer before a byte of it
	// is read. A HEAD answer's Content-Length is the size of a body it does
	// not have, so it is not held against it.
	if t.method != http.MethodHead && resp.ContentLength > t.limit {
		_ = resp.Body.Close()
		return nil, nil, nil, model.MarkError(model.Errorf("response size %d exceeds limit %d", model.Size(resp.ContentLength), t.limit), model.ErrLimitExceeded)
	}
	// The Content-Length is the length of the body as it is read here. Go
	// removes it from an answer it decompresses itself, the only kind that is
	// decompressed at all (CheckHeaderNames). A HEAD answer's Content-Length is
	// that of a body it does not have.
	declared := resp.ContentLength
	if t.method == http.MethodHead {
		declared = 0
	}
	switch {
	case resp.StatusCode == http.StatusSwitchingProtocols:
		// A 101 has no body. What follows it on the connection is the protocol it
		// switched to, such as WebSocket frames, which the server may send as
		// long as the connection is open. Go hands over the connection as the
		// body. It is closed unread, so the answer is just the status and headers,
		// and the probe ends at once instead of reading the protocol's traffic
		// until its deadline.
		body = []byte{}
	case stop != nil && AcceptedStatus(t.c, t.overrides, resp.StatusCode):
		// An answer of another status is an error's, which ends.
		body, readErr, closeErr, err = readHTTPStream(ctx, stop, t.c, resp, t.limit)
		if err == nil {
			answerHoldOf(ctx).Add(int64(len(body)))
		}
		return body, readErr, closeErr, err
	case declared > 0:
		body, readErr = readCounted(ctx, resp.Body, t.limit, declared, func(r io.Reader) ([]byte, error) { return ReadBody(r, t.limit, declared) })
	case t.method == http.MethodHead || resp.ContentLength == 0:
		// An answer that has no body, or says it has none, is read without
		// the hint of the last answer's size: a buffer of that size would be
		// made for nothing.
		body, readErr = readCounted(ctx, resp.Body, t.limit, 0, func(r io.Reader) ([]byte, error) { return readUnsizedBody(r, t.limit) })
	default:
		// Nothing says how long the body is, so the last answer of the same
		// collector and target does.
		body, readErr = readCounted(ctx, resp.Body, t.limit, 0, func(r io.Reader) ([]byte, error) {
			return readHintedBody(r, t.limit, bodySizeHintOf(t.c.Name, t.target))
		})
	}
	return body, readErr, resp.Body.Close(), nil
}

// answer is the request's answer from resp, whose body is body, unless
// retry says that the attempt, which took took, is to be made again for its
// status.
func (t *httpTrip) answer(resp *http.Response, body []byte, trip *HTTPTrip, attempt int, took time.Duration) (response *HTTPResponse, retry bool) {
	conditional := resp.Request != nil && conditionalOn(t.cached, resp.Request)
	if conditional && resp.StatusCode == http.StatusNotModified {
		// The cached response is current: it is the answer, as if it had
		// been downloaded again.
		traceOutcomeNote(t.ctx, notModifiedNote(t.cached))
		return &HTTPResponse{StatusCode: t.cached.StatusCode, Headers: revalidated(t.cached, resp.Header), Body: t.cached.Body, Target: t.target, Collector: t.c.Name, Duration: time.Since(t.start), Conditional: true, NotModified: true, Trip: trip, url: t.cached.URL}, false
	}
	response = &HTTPResponse{StatusCode: resp.StatusCode, Headers: resp.Header.Clone(), Body: body, Target: t.target, Collector: t.c.Name, Duration: time.Since(t.start), Conditional: conditional, Trip: trip}
	if resp.Request != nil {
		response.url = resp.Request.URL.String()
	}
	// The answer of a request a redirect led to says so when the redirect
	// left the collector's headers behind, so a 401 from there can be told
	// from one the target gave.
	if resp.Request != nil && resp.Request.Response != nil {
		response.RedirectWithheld = redirectWithheldFrom(t.ctx)
	}
	// An answer the collector accepts is its answer, not a failure to retry,
	// even a 503 it asked to read. The load refuses a retry.statuses entry
	// that is fully accepted (checkRetryStatuses). So this matters only when a
	// class is retried and some of its statuses are accepted, or for the
	// default set.
	if !retriedStatus(t.c, t.overrides, resp.StatusCode) || AcceptedStatus(t.c, t.overrides, resp.StatusCode) || attempt >= t.retry.Attempts {
		return response, false
	}
	// If the deadline, a shutdown or the caller cuts a wait short, what the
	// target answered is kept. The status and body say why the scrape failed,
	// while the bare context error would only say that time ran out.
	next := retryWait{wait: RetryWait(t.retry, attempt), why: "retry.backoff"}
	if t.retry.RetryAfter {
		next = retryAfterWait(t.ctx, resp.Header.Get("Retry-After"), next.wait, time.Now())
	}
	if next.giveUp != "" {
		// Waiting until the deadline would only fail the same way later,
		// with no answer to show for it.
		response.NotRetried = next.giveUp
		traceWait(t.ctx, "not retried: "+next.giveUp)
		return response, false
	}
	if err := RetryingWait(t.ctx, next.wait, next.why, took, RetryStatus); err != nil {
		if notRetried, ok := errors.AsType[NotRetriedError](err); ok {
			response.NotRetried = notRetried.Reason
		}
		return response, false
	}
	return nil, true
}

// DefaultResponseLimit is the response limit of a collector that does not set
// limits.max_response_bytes.
const DefaultResponseLimit = 10 << 20

// ResponseLimit is the most a collector reads from its target:
// limits.max_response_bytes, or 10 MiB when it is not set. Every request type
// reads through it.
//
// Each request type reads one byte past the limit to tell an answer of
// exactly the limit from a longer one. So the limit is at most
// MaxResponseLimit, one under the largest number. Otherwise a limit written
// as that number, meaning "no limit", would wrap around to a read of nothing.
func ResponseLimit(c *model.Collector) int64 {
	limit := c.Limits.MaxResponseBytes
	if limit <= 0 {
		limit = DefaultResponseLimit
	}
	return min(int64(limit), MaxResponseLimit)
}

// MaxResponseLimit is the largest response limit there is (ResponseLimit).
const MaxResponseLimit = math.MaxInt64 - 1

// signHTTPRequest signs a request of a collector that signs its requests,
// whose body is body, before it is sent; the http request type sets it
// (httpsign.go), and a build without the type signs none.
var signHTTPRequest func(ctx context.Context, c *model.Collector, req *http.Request, body string) error

// DirectoryRead is what reading a directory produced. It and FileRead live
// outside the localfile build tag because the probe and static target paths
// that consume them are shared by every request type.
type DirectoryRead struct {
	// Path is the directory, for logs.
	Path string
	// Files holds every matching file up to request.max_files, in name order.
	Files []FileRead
	// Matched counts the matching files; Skipped names those beyond
	// request.max_files, which were not looked at.
	Matched int
	Skipped []string
	// Bytes is how much was read across the files.
	Bytes int64
	// Listed counts the directory entries listed, and Truncated says the
	// listing stopped at its bound before the end of the directory.
	Listed    int
	Truncated bool
	// CutShort says the probe's deadline, or a shutdown, ended the read:
	// the files it had not read fail with that, and are no fault of theirs.
	CutShort bool
}

// FileRead is one file of a directory: a response to decode, or the reason
// there is none.
type FileRead struct {
	// Name is the file's name in the directory, its file label.
	Name     string
	ModTime  time.Time
	Response *HTTPResponse
	Err      error
}

// readsHTTPStream reports whether c reads its answer as a stream that may
// never end (request.stream), and readHTTPStream reads the body of resp so,
// as httpTrip.read does, ending the request made with ctx by stop. The http
// request type sets both (httpstream.go), and a build without the type reads
// no stream.
var (
	readsHTTPStream func(c *model.Collector) bool
	readHTTPStream  func(ctx context.Context, stop context.CancelCauseFunc, c *model.Collector, resp *http.Response, limit int64) (body []byte, readErr, closeErr, err error)
)
