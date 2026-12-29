package exporter

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// otlpRequests are the requests of one export, in the order they are sent.
// It holds each request's body. With several requests, it also records the
// last request that carries each series' points, indexed by the series'
// place among the export's resources and within its resource's set. An
// export of one request records none. A series is accounted for by that request
// alone. A series with points in two requests (a histogram exported as
// gauges under its samples' names) is kept again when the later one fails.
// A series with no point sent, left out for another written later
// (otlpMetricsWith), belongs to the first request. points are the data points
// of each request, which the status page counts for the requests sent.
type otlpRequests struct {
	bodies [][]byte
	last   [][]int
	points []int
}

// otlpRequestsOf builds the requests that send resources to the endpoint.
// An export of up to otlp.batch_max_size data points and otlp.batch_max_bytes
// bytes of JSON, which is nearly every export, is one request holding every
// resource (otlpPayloadOf). A larger export is split (splitOTLP). Its points
// are then walked again to find which series each request carries
// (otlpPointSources), so that a failed request is accounted for by the series
// of its own points.
func (s *Server) otlpRequestsOf(cfg model.OTLPConfig, resources []otlpResourceSet) (otlpRequests, error) {
	payload, now := s.otlpPayloadOf(cfg, resources)
	if len(payload.ResourceMetrics) == 0 {
		return otlpRequests{}, nil
	}
	maxPoints, maxBytes := otlpBatchBounds(cfg)
	if otlpPayloadPoints(payload) <= maxPoints {
		raw, err := json.Marshal(payload)
		if err != nil {
			return otlpRequests{}, fmt.Errorf("encoding the export: %w", err)
		}
		if len(raw) <= maxBytes {
			body, err := compressOTLP(raw, cfg.Compression)
			if err != nil {
				return otlpRequests{}, fmt.Errorf("encoding the export: %w", err)
			}
			return otlpRequests{bodies: [][]byte{body}, points: []int{otlpPayloadPoints(payload)}}, nil
		}
	}
	split, err := splitOTLP(payload, maxPoints, maxBytes)
	if err != nil {
		return otlpRequests{}, fmt.Errorf("encoding the export: %w", err)
	}
	requests := otlpRequests{bodies: make([][]byte, len(split)), last: make([][]int, len(resources)), points: make([]int, len(split))}
	for r := range resources {
		requests.last[r] = make([]int, len(resources[r].Set.Metrics))
	}
	// The resources that have a place in the payload, in its order, and the
	// series of each of their points.
	var made []int
	var sources []otlpPointSources
	for r := range resources {
		if len(resources[r].Set.Metrics) > 0 {
			made = append(made, r)
			sources = append(sources, otlpPointSources{index: map[string]int{}})
			resource := resources[r]
			resource.otelNames = cfg.MetricNames == model.OTLPMetricNamesOTel
			otlpMetricsWith(resource, now, nil, &sources[len(sources)-1])
		}
	}
	for k, pieces := range split {
		for _, piece := range pieces {
			requests.points[k] += piece.to - piece.from
			series := sources[piece.resource].of[piece.metric]
			for _, i := range series[piece.from:piece.to] {
				requests.last[made[piece.resource]][i] = k
			}
		}
		raw, err := json.Marshal(otlpPayloadPart(payload, pieces))
		if err != nil {
			return otlpRequests{}, fmt.Errorf("encoding the export: %w", err)
		}
		if requests.bodies[k], err = compressOTLP(raw, cfg.Compression); err != nil {
			return otlpRequests{}, fmt.Errorf("encoding the export: %w", err)
		}
	}
	return requests, nil
}

// otlpBatchBounds are otlp.batch_max_size and otlp.batch_max_bytes, their
// defaults where they are unset.
func otlpBatchBounds(cfg model.OTLPConfig) (maxPoints, maxBytes int) {
	maxPoints, maxBytes = cfg.BatchMaxSize, int(min(cfg.BatchMaxBytes, math.MaxInt32))
	if maxPoints <= 0 {
		maxPoints = model.DefaultOTLPBatchMaxSize
	}
	if maxBytes <= 0 {
		maxBytes = model.DefaultOTLPBatchMaxBytes
	}
	return maxPoints, maxBytes
}

// from returns the series of pending whose last request is k or later. These
// are what the export has not delivered when request k fails for a retryable
// reason, or is not sent. pending are the export's resources without the
// exporter's own series, which come after a resource's queued series.
func (q otlpRequests) from(pending []otlpResourceSet, k int) []otlpResourceSet {
	if q.last == nil {
		return pending
	}
	var out []otlpResourceSet
	for r := range pending {
		var kept otlpResourceSet
		for i, m := range pending[r].Set.Metrics {
			if q.last[r][i] >= k {
				kept.Set.Metrics = append(kept.Set.Metrics, m)
				kept.seqs = append(kept.seqs, pending[r].seqs[i])
			}
		}
		if len(kept.Set.Metrics) > 0 {
			kept.Identity = pending[r].Identity
			out = append(out, kept)
		}
	}
	return out
}

// of is how many series of pending are sent last in request k: the points
// dropped when the endpoint refuses it.
func (q otlpRequests) of(pending []otlpResourceSet, k int) int {
	if q.last == nil {
		return countPoints(pending)
	}
	n := 0
	for r := range pending {
		for i := range pending[r].Set.Metrics {
			if q.last[r][i] == k {
				n++
			}
		}
	}
	return n
}

// otlpPayloadOf is the payload of every resource of an export with a series,
// and the time its points are exported at that have none of their own.
func (s *Server) otlpPayloadOf(cfg model.OTLPConfig, resources []otlpResourceSet) (otlpPayload, string) {
	now := strconv.FormatInt(time.Now().UnixNano(), 10)
	payload := otlpPayload{}
	s.otlpStarts.bound(cfg.MaxPendingPoints)
	for _, resource := range resources {
		if len(resource.Set.Metrics) == 0 {
			continue
		}
		key := resource.Identity.key()
		made, clashes := otlpResourceMetricsOf(cfg, resource, now, s.otlpStarts.forResource(key), nil)
		s.logOTLPNameClashes(resource.Identity, key, clashes)
		payload.ResourceMetrics = append(payload.ResourceMetrics, made)
	}
	return payload, now
}

// otlpResourceMetricsOf builds what an export sends for one resource: its
// attributes, the scope, and its metrics built under cfg's otlp.metric_names
// (otlpMetricsWith), plus the name clashes found among them. The export uses
// it for each resource of its payload. The Collectors page uses it for the
// resource of one run (debugotlp.go), so the page shows what the export would
// send without anything queued or remembered. start gives each cumulative
// point its start time. sources, when given, records which series each point
// belongs to and which points are left out.
func otlpResourceMetricsOf(cfg model.OTLPConfig, resource otlpResourceSet, now string, start func(m model.Metric, at string) string, sources *otlpPointSources) (otlpResourceMetrics, []otlpNameClash) {
	resource.otelNames = cfg.MetricNames == model.OTLPMetricNamesOTel
	metrics, clashes := otlpMetricsWith(resource, now, start, sources)
	return otlpResourceMetrics{Resource: otlpResource{Attributes: resource.Identity.attributes()}, ScopeMetrics: []otlpScopeMetrics{{Scope: otlpScopeOf(cfg), Metrics: metrics}}}, clashes
}

// deliverOTLP sends one request's body. It retries a network error, 429,
// 502, 503 or 504 (the responses the OTLP specification makes retryable)
// with exponential backoff, or after the Retry-After the endpoint asks for,
// while another attempt can start before deadline. Each attempt is bounded
// by otlp.timeout. Any other status is an otlpRefusedError and is not
// retried. It returns the number of retries made, and the partial success
// the endpoint reported when it accepted only part of the request.
func (s *Server) deliverOTLP(ctx context.Context, cfg model.OTLPConfig, body []byte, deadline time.Time) (int, otlpPartialSuccess, error) {
	return s.deliverOTLPOf(ctx, otlpMetricsSignal(s.logger), cfg, body, deadline)
}

// otlpSignal tells the metrics, logs and traces exports apart. It gives the
// field in which the endpoint's partialSuccess counts rejected items, and the
// logger that retries are logged to. The exports of the exporter's own log
// and of its traces log to stderr only (otlplogs.go, otlptraces.go).
// Otherwise each retry of the log export would become a line to export.
type otlpSignal struct {
	kind   otlpSignalKind
	logger *slog.Logger
}

// otlpSignalKind is which of OTLP's signals an export sends.
type otlpSignalKind int

const (
	otlpSignalMetrics otlpSignalKind = iota
	otlpSignalLogs
	otlpSignalTraces
)

func otlpMetricsSignal(logger *slog.Logger) otlpSignal { return otlpSignal{logger: logger} }

// deliverOTLPOf is deliverOTLP for the signal, to cfg.Endpoint.
func (s *Server) deliverOTLPOf(ctx context.Context, signal otlpSignal, cfg model.OTLPConfig, body []byte, deadline time.Time) (int, otlpPartialSuccess, error) {
	timeout := time.Duration(cfg.Timeout)
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	tlsSettings := cfg.TLS
	for retries := 0; ; retries++ {
		// The first attempt is made even where building the request took
		// all of the budget. It has a limit then too: a client whose timeout
		// is not positive has none, and an endpoint that never answers would
		// hold the export, and at shutdown the exit, forever.
		attempt := min(timeout, max(time.Until(deadline), otlpMinAttempt))
		answer, err := s.sendOTLPOf(ctx, signal, cfg, tlsSettings, body, attempt)
		if err == nil || !answer.retryable {
			return retries, answer.partial, err
		}
		wait := answer.wait
		if wait <= 0 {
			wait = otlpJittered(otlpBackoff(retries), cfg.RetryJitter)
		}
		// Another attempt is only worth starting if it has time to finish.
		// The endpoint may ask for a wait as long as a duration can be, which
		// nothing can be added to.
		if time.Until(deadline)-otlpMinAttempt < wait {
			return retries, otlpPartialSuccess{}, err
		}
		signal.logger.Debug("retrying the OTLP export", "error", err, "retry", retries+1, "after", wait.String())
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return retries, otlpPartialSuccess{}, errors.Join(err, ctx.Err())
		case <-timer.C:
		}
	}
}

// otlpRetryBackoff is the wait before the first retry; each retry doubles it,
// up to otlpMaxBackoff. A variable, so tests need not wait a second, and an
// atomic one, since an export that outlives a test may read it while the
// next test sets it.
var otlpRetryBackoff = func() *atomic.Int64 {
	var d atomic.Int64
	d.Store(int64(time.Second))
	return &d
}()

const (
	otlpMaxBackoff = 16 * time.Second
	// otlpMinAttempt is the least time worth giving an attempt.
	otlpMinAttempt = 100 * time.Millisecond
)

func otlpBackoff(retries int) time.Duration {
	wait := time.Duration(otlpRetryBackoff.Load()) << min(retries, 8)
	return min(wait, otlpMaxBackoff)
}

// otlpJittered is wait less a random fraction of it, up to jitter
// (otlp.retry_jitter), so exporters whose exports failed together do not
// retry together.
func otlpJittered(wait time.Duration, jitter float64) time.Duration {
	if jitter <= 0 {
		return wait
	}
	return wait - time.Duration(otlpRandom.Get()()*jitter*float64(wait))
}

// otlpRandom gives a random number in [0, 1); tests set it.
var otlpRandom = hook.New(rand.Float64)

// otlpRefusedError is a response the endpoint will give again: the data is
// dropped rather than sent again. body is the start of the endpoint's
// explanation, for the log.
type otlpRefusedError struct {
	status int
	body   string
	// redirect is set for a 3xx answer, which is not followed; location is
	// the host its Location names, empty when it names none.
	redirect bool
	location string
}

func (e *otlpRefusedError) Error() string {
	if e.redirect {
		return fmt.Sprintf("the OTLP endpoint answered %d, a redirect to %s, which is not followed: set otlp.endpoint to the URL the export should go to", e.status, e.locationText())
	}
	return fmt.Sprintf("the OTLP endpoint answered %d", e.status)
}

func (e *otlpRefusedError) locationText() string {
	if e.location == "" {
		return "no host"
	}
	return e.location
}

// redirectHost is the host a redirect's Location names, resolved against the
// URL redirected, or empty when it names none.
func redirectHost(resp *http.Response) string {
	location, err := resp.Location()
	if err != nil {
		return ""
	}
	return location.Host
}

// otlpAnswer is how one attempt ended: whether a failure is worth retrying and
// how long the endpoint asked to wait first, if it did, and on success, what
// the endpoint said it rejected.
type otlpAnswer struct {
	retryable bool
	wait      time.Duration
	partial   otlpPartialSuccess
}

// otlpPartialSuccess is the partialSuccess of an ExportMetricsServiceResponse:
// the endpoint accepted the export but rejected some data points. rejected
// counts them and message says why. The endpoint may also send a message
// alone, as a warning. Both are zero for a full success.
type otlpPartialSuccess struct {
	rejected int64
	message  string
}

// otlpResponseLimit is the most of an answer's body read: an
// ExportMetricsServiceResponse or an error Status is far smaller.
const otlpResponseLimit = 1 << 20

// sendOTLPOf makes one attempt of an export of the signal.
func (s *Server) sendOTLPOf(ctx context.Context, signal otlpSignal, cfg model.OTLPConfig, tlsSettings model.TLSConfig, body []byte, timeout time.Duration) (otlpAnswer, error) {
	// One connection to the collector is reused across exports.
	// Redirects are not followed. Go would send otlp.headers (which carry
	// the endpoint's API keys and tenant) and the body to wherever the
	// endpoint points, including another host and plain http://. A redirect
	// means a misconfigured endpoint. It is refused below for the operator to fix.
	resp, err := postOTLP(ctx, cfg, tlsSettings, body, timeout)
	if err != nil {
		var unusable *otlpTLSError
		// A TLS configuration that cannot be used is no attempt, and gives
		// none to retry.
		return otlpAnswer{retryable: !errors.As(err, &unusable)}, err
	}
	return otlpAnswerOf(resp, signal.kind)
}

// otlpResponse is what the endpoint answered one request: its status, its
// headers and the start of its body.
type otlpResponse struct {
	status   int
	header   http.Header
	body     []byte
	location string
}

// otlpTLSError is otlp.tls that cannot be made a client of.
type otlpTLSError struct{ err error }

func (e *otlpTLSError) Error() string { return "OTLP TLS configuration: " + e.err.Error() }

func (e *otlpTLSError) Unwrap() error { return e.err }

// postOTLP sends body to cfg.Endpoint once, with the export's headers, TLS,
// compression and timeout, and reads the response. Both an export attempt
// (sendOTLPOf) and the Collectors page's endpoint test (debugotlptest.go) use it,
// so both are sent the same way.
func postOTLP(ctx context.Context, cfg model.OTLPConfig, tlsSettings model.TLSConfig, body []byte, timeout time.Duration) (otlpResponse, error) {
	client, err := fetch.HTTPClient(fetch.TransportSettings{TLS: tlsSettings, LargeBodies: true}, false, timeout)
	if err != nil {
		return otlpResponse{}, &otlpTLSError{err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return otlpResponse{}, redact.URLErrors(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.Compression != model.OTLPCompressionNone {
		req.Header.Set("Content-Encoding", "gzip")
	}
	for k, v := range cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		// Unreachable, reset, or timed out: the next attempt may get through.
		// Go's client quotes the endpoint in its error with the query as
		// written, which may contain a token. The error is logged and shown
		// on the status page with the URL's credentials withheld.
		return otlpResponse{}, redact.URLErrors(err)
	}
	// The body is read to the end, however little of it matters, so the
	// connection goes back to the pool for the next export.
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, otlpResponseLimit))
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, otlpResponseLimit))
	_ = resp.Body.Close()
	out := otlpResponse{status: resp.StatusCode, header: resp.Header, body: answer}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		out.location = redirectHost(resp)
	}
	return out, nil
}

// otlpAnswerOf is what an export makes of the endpoint's answer: a success,
// with what its partialSuccess says the endpoint rejected; a 429, 502, 503
// or 504 to retry; or a refusal, a redirect among them, not retried.
func otlpAnswerOf(resp otlpResponse, kind otlpSignalKind) (otlpAnswer, error) {
	switch {
	case resp.status >= 200 && resp.status < 300:
		return otlpAnswer{partial: partialSuccessOf(resp.body, resp.header.Get("Content-Type"), kind)}, nil
	case resp.status == http.StatusTooManyRequests, resp.status == http.StatusBadGateway,
		resp.status == http.StatusServiceUnavailable, resp.status == http.StatusGatewayTimeout:
		return otlpAnswer{retryable: true, wait: retryAfter(resp.header.Get("Retry-After"), time.Now())}, fmt.Errorf("the OTLP endpoint answered %d", resp.status)
	case resp.status >= 300 && resp.status < 400:
		return otlpAnswer{}, &otlpRefusedError{status: resp.status, body: bodyExcerpt(resp.body), redirect: true, location: resp.location}
	default:
		return otlpAnswer{}, &otlpRefusedError{status: resp.status, body: bodyExcerpt(resp.body)}
	}
}

// partialSuccess reads the partialSuccess of a JSON export response. An
// answer that is empty, is not JSON, or does not carry one is a full success:
// the field is optional, and a protobuf answer is not read.
//
// It reads the response of the signal's export: an
// ExportMetricsServiceResponse, an ExportLogsServiceResponse, which counts
// what it rejected in rejectedLogRecords, or an ExportTraceServiceResponse,
// which counts it in rejectedSpans.
func partialSuccessOf(body []byte, contentType string, kind otlpSignalKind) otlpPartialSuccess {
	if len(bytes.TrimSpace(body)) == 0 || contentType != "" && !strings.Contains(strings.ToLower(contentType), "json") {
		return otlpPartialSuccess{}
	}
	var response struct {
		PartialSuccess struct {
			// OTLP/JSON writes an int64 as a string, and a number is
			// accepted too; json.Number reads either.
			RejectedDataPoints json.Number `json:"rejectedDataPoints"`
			RejectedLogRecords json.Number `json:"rejectedLogRecords"`
			RejectedSpans      json.Number `json:"rejectedSpans"`
			ErrorMessage       string      `json:"errorMessage"`
		} `json:"partialSuccess"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&response); err != nil {
		return otlpPartialSuccess{}
	}
	partial := otlpPartialSuccess{message: response.PartialSuccess.ErrorMessage}
	count := response.PartialSuccess.RejectedDataPoints
	switch kind {
	case otlpSignalLogs:
		count = response.PartialSuccess.RejectedLogRecords
	case otlpSignalTraces:
		count = response.PartialSuccess.RejectedSpans
	}
	if rejected, err := strconv.ParseInt(strings.Trim(string(count), `"`), 10, 64); err == nil && rejected > 0 {
		partial.rejected = rejected
	}
	return partial
}

// retryAfter reads a Retry-After header, in seconds or as an HTTP date; zero
// when there is none or it cannot be read.
func retryAfter(value string, now time.Time) time.Duration {
	if value = strings.TrimSpace(value); value == "" {
		return 0
	}
	wait, _ := fetch.ParseRetryAfter(value, now)
	return wait
}

// compressOTLP gzips a request's JSON unless compression is none.
func compressOTLP(raw []byte, compression string) ([]byte, error) {
	if compression == model.OTLPCompressionNone {
		return raw, nil
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// An export with more data points than otlp.batch_max_size, or more bytes of
// JSON than otlp.batch_max_bytes, is sent as several requests. A receiver
// refuses a request over its own limit (the OpenTelemetry Collector's
// OTLP/HTTP receiver over 20MiB, its gRPC receiver over 4MiB), and a refused
// request is dropped. So a single export of every waiting point would be
// dropped whole, at every interval, once there were enough points.
//
// Points are taken in export order: the resources, the metrics of each, the
// points of each metric. Each request is filled with as many points as fit
// within both limits before the next one starts. A request carries the
// resource and scope of each of its points, and the name, kind and
// description of each of their metrics. So a resource or metric that does
// not fit in one request is written again in the next. A point that alone
// would put its request over otlp.batch_max_bytes is sent alone, for the
// receiver to accept or refuse. A request's size is measured, not encoded,
// while it is filled: a request's JSON is the JSON of its parts, so its size
// is the exact sum of theirs.

// otlpPiece is what a request carries of one metric: its points from up to
// to, of the metric'th metric of the resource'th resource of the payload.
type otlpPiece struct {
	resource, metric, from, to int
}

// otlpPayloadPart is what one request carries of payload: its pieces, under
// the resources and scopes they are of.
func otlpPayloadPart(payload otlpPayload, pieces []otlpPiece) otlpPayload {
	part := otlpPayload{}
	for p, piece := range pieces {
		rm := &payload.ResourceMetrics[piece.resource]
		if p == 0 || pieces[p-1].resource != piece.resource {
			part.ResourceMetrics = append(part.ResourceMetrics, otlpResourceMetrics{Resource: rm.Resource, ScopeMetrics: []otlpScopeMetrics{{Scope: rm.ScopeMetrics[0].Scope}}})
		}
		scope := &part.ResourceMetrics[len(part.ResourceMetrics)-1].ScopeMetrics[0]
		scope.Metrics = append(scope.Metrics, otlpMetricPart(rm.ScopeMetrics[0].Metrics[piece.metric], piece.from, piece.to))
	}
	return part
}

// splitOTLP is the requests a payload is sent in, each within maxPoints data
// points and maxBytes bytes of JSON, as the pieces each is made of.
func splitOTLP(payload otlpPayload, maxPoints, maxBytes int) ([][]otlpPiece, error) {
	size := func(v any) (int, error) {
		b, err := json.Marshal(v)
		return len(b), err
	}
	empty, err := size(otlpPayload{ResourceMetrics: []otlpResourceMetrics{}})
	if err != nil {
		return nil, err
	}
	var requests [][]otlpPiece
	var pieces []otlpPiece
	used, points := empty, 0
	for r := range payload.ResourceMetrics {
		rm := &payload.ResourceMetrics[r]
		scope := rm.ScopeMetrics[0]
		resourceSize, err := size(otlpResourceMetrics{Resource: rm.Resource, ScopeMetrics: []otlpScopeMetrics{{Scope: scope.Scope, Metrics: []otlpMetric{}}}})
		if err != nil {
			return nil, err
		}
		for m := range scope.Metrics {
			metricSize, err := size(otlpMetricPart(scope.Metrics[m], 0, 0))
			if err != nil {
				return nil, err
			}
			n := otlpMetricPoints(scope.Metrics[m])
			for j := range n {
				pointSize, err := size(otlpMetricPoint(scope.Metrics[m], j))
				if err != nil {
					return nil, err
				}
				// What the point adds: itself, and what it needs before it in
				// the request, each part after another of its kind with a
				// comma between them.
				adds := func() int {
					switch last := len(pieces) - 1; {
					case last < 0:
						return resourceSize + metricSize + pointSize
					case pieces[last].resource != r:
						return 1 + resourceSize + metricSize + pointSize
					case pieces[last].metric != m:
						return 1 + metricSize + pointSize
					}
					return 1 + pointSize
				}
				if points > 0 && (points+1 > maxPoints || used+adds() > maxBytes) {
					requests = append(requests, pieces)
					pieces, used, points = nil, empty, 0
				}
				used += adds()
				points++
				if last := len(pieces) - 1; last >= 0 && pieces[last].resource == r && pieces[last].metric == m {
					pieces[last].to++
				} else {
					pieces = append(pieces, otlpPiece{resource: r, metric: m, from: j, to: j + 1})
				}
			}
		}
	}
	if len(pieces) > 0 {
		requests = append(requests, pieces)
	}
	return requests, nil
}
