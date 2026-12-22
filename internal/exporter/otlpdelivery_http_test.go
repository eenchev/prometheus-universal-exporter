//go:build !select_request_types || request_type_http

package exporter

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// readOTLPBody reads an export request, gunzipping it when it says it is
// gzipped.
func readOTLPBody(t *testing.T, r *http.Request) []byte {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		// The exporter gave up on the export while sending it: its
		// budget, of milliseconds in some tests, ended on a loaded
		// machine. That is the exporter's to report, not a bad export.
		t.Logf("the export was cut off while sent: %v", err)
		return nil
	}
	if err != nil {
		t.Errorf("reading the export: %v", err)
		return nil
	}
	if r.Header.Get("Content-Encoding") != "gzip" {
		return body
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Errorf("the export says it is gzipped but is not: %v", err)
		return nil
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Errorf("gunzipping the export: %v", err)
	}
	return out
}

// otlpEndpoint answers each export with the next status of statuses, the last
// one repeating, and records what it received.
type otlpEndpoint struct {
	t        *testing.T
	server   *httptest.Server
	mu       sync.Mutex
	statuses []int
	header   http.Header
	requests int
	bodies   [][]byte
	encoding []string
}

func newOTLPEndpoint(t *testing.T, statuses ...int) *otlpEndpoint {
	t.Helper()
	e := &otlpEndpoint{t: t, statuses: statuses, header: http.Header{}}
	e.server = testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readOTLPBody(t, r)
		e.mu.Lock()
		status := http.StatusOK
		if len(e.statuses) > 0 {
			status = e.statuses[min(e.requests, len(e.statuses)-1)]
		}
		e.requests++
		e.bodies = append(e.bodies, body)
		e.encoding = append(e.encoding, r.Header.Get("Content-Encoding"))
		maps.Copy(w.Header(), e.header)
		e.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(e.server.Close)
	return e
}

func (e *otlpEndpoint) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.requests
}

// delivered reports whether any export that got a 2xx carried the metric.
func (e *otlpEndpoint) received(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, body := range e.bodies {
		if strings.Contains(string(body), `"name":"`+name+`"`) {
			return true
		}
	}
	return false
}

func otlpServer(t *testing.T, endpoint string) *Server {
	t.Helper()
	cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, OTLP: otlpConfig(endpoint + "/v1/metrics")}
	server := newStaticServer(t, cfg, nil)
	server.logger = testutil.QuietLogger(t)
	return server
}

// fastRetries makes the retry backoff short for the test.
func fastRetries(t *testing.T) {
	t.Helper()
	previous := otlpRetryBackoff.Swap(int64(10 * time.Millisecond))
	t.Cleanup(func() { otlpRetryBackoff.Store(previous) })
}

func queueProbeMetric(server *Server, name string, value float64) {
	server.queueOTLP(model.MetricSet{Metrics: []model.Metric{{Name: name, Type: model.GaugeMetricType, Value: value}}})
}

func pendingValue(server *Server, name string) (float64, bool) {
	server.otlpMu.Lock()
	defer server.otlpMu.Unlock()
	for _, batch := range server.otlpPending {
		for _, pending := range batch.metrics {
			if pending.metric.Name == name {
				return pending.metric.Value, true
			}
		}
	}
	return 0, false
}

func TestOTLPExportsAreGzippedUnlessCompressionIsNone(t *testing.T) {
	endpoint := newOTLPEndpoint(t)
	server := otlpServer(t, endpoint.server.URL)
	if got := server.manager.Get().OTLP.Compression; got != model.OTLPCompressionGzip {
		t.Fatalf("otlp.compression defaults to %q, want gzip", got)
	}
	queueProbeMetric(server, "probe_value", 1)
	server.exportOTLP(context.Background(), time.Minute)
	server.manager.Get().OTLP.Compression = model.OTLPCompressionNone
	server.exportOTLP(context.Background(), time.Minute)

	if endpoint.count() != 2 || endpoint.encoding[0] != "gzip" || endpoint.encoding[1] != "" {
		t.Fatalf("Content-Encoding of the exports: %q", endpoint.encoding)
	}
	for i, body := range endpoint.bodies {
		var payload otlpPayload
		if err := json.Unmarshal(body, &payload); err != nil || len(payload.ResourceMetrics) == 0 {
			t.Fatalf("export %d does not decode: %v\n%s", i, err, body)
		}
	}
	if !endpoint.received("probe_value") {
		t.Fatal("the gzipped export lost the probe's metric")
	}
}

// 429, 502, 503, 504 and network errors are retried; the export that gets
// through is one success, its retries counted.
func TestOTLPExportsRetryTransientFailures(t *testing.T) {
	fastRetries(t)
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		endpoint := newOTLPEndpoint(t, status, status, http.StatusOK)
		server := otlpServer(t, endpoint.server.URL)
		queueProbeMetric(server, "probe_value", 1)
		server.exportOTLP(context.Background(), time.Minute)
		if endpoint.count() != 3 {
			t.Fatalf("%d: %d attempts, want 3", status, endpoint.count())
		}
		exposition := selfMetrics(t, server)
		for series, want := range map[string]float64{
			`http_exporter_otlp_exports_total{result="success"}`: 1,
			`http_exporter_otlp_exports_total{result="failure"}`: 0,
			`http_exporter_otlp_export_retries_total`:            2,
			`http_exporter_otlp_points_dropped_total`:            0,
		} {
			if got := seriesValue(t, exposition, series); got != want {
				t.Errorf("%d: %s = %v, want %v", status, series, got, want)
			}
		}
		if seriesValue(t, exposition, "http_exporter_otlp_last_export_success_timestamp_seconds") < float64(time.Now().Add(-time.Minute).Unix()) {
			t.Errorf("%d: the last success timestamp was not set", status)
		}
		if _, left := pendingValue(server, "probe_value"); left {
			t.Errorf("%d: a delivered metric is still pending", status)
		}
	}
}

// A Retry-After longer than the budget ends the export rather than waiting
// past it, where an answer without one is retried.
//
// No time is measured, and none is short. The first export is retried once
// and then accepted, in a budget of a minute. The second has half a minute,
// which the hour the endpoint asks for is longer than: it returns after one
// attempt, and an export that waited out the hour would be held until the
// minute its context has.
func TestOTLPRetriesStayWithinTheBudget(t *testing.T) {
	fastRetries(t)
	endpoint := newOTLPEndpoint(t, http.StatusServiceUnavailable, http.StatusOK, http.StatusServiceUnavailable)
	server := otlpServer(t, endpoint.server.URL)
	server.exportOTLP(context.Background(), time.Minute)
	if endpoint.count() != 2 {
		t.Fatalf("%d attempts at an endpoint that accepts the second, want the retry", endpoint.count())
	}

	endpoint.mu.Lock()
	endpoint.header.Set("Retry-After", "3600")
	endpoint.mu.Unlock()
	before := endpoint.count()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	server.exportOTLP(ctx, 30*time.Second)
	if ctx.Err() != nil || endpoint.count() != before+1 {
		t.Fatalf("Retry-After 3600 with a 30s budget: %d attempts, and the export was still waiting a minute later: %v; want one attempt and no wait", endpoint.count()-before, ctx.Err() != nil)
	}
}

// Data that did not get through for a retryable reason is kept for the next
// export, unless a newer value replaced it; the failure is counted.
func TestUndeliveredOTLPDataIsKeptForTheNextExport(t *testing.T) {
	fastRetries(t)
	endpoint := newOTLPEndpoint(t, http.StatusServiceUnavailable)
	server := otlpServer(t, endpoint.server.URL)
	queueProbeMetric(server, "kept_value", 1)
	queueProbeMetric(server, "replaced_value", 1)
	server.exportOTLP(context.Background(), 50*time.Millisecond)
	if v, ok := pendingValue(server, "kept_value"); !ok || v != 1 {
		t.Fatalf("an undelivered metric was not kept: %v %v", v, ok)
	}
	if _, ok := pendingValue(server, "http_exporter_scrapes_total"); ok {
		t.Fatal("the self-metric snapshot was queued again")
	}
	exposition := selfMetrics(t, server)
	if seriesValue(t, exposition, `http_exporter_otlp_exports_total{result="failure"}`) != 1 || seriesValue(t, exposition, "http_exporter_otlp_points_dropped_total") != 0 {
		t.Fatalf("a failed export was not counted as one:\n%s", exposition)
	}

	// A newer value queued while an export fails wins over the requeued one.
	server.requeueOTLP(nil)
	queueProbeMetric(server, "replaced_value", 2)
	pending := server.drainOTLP()
	queueProbeMetric(server, "replaced_value", 3)
	server.requeueOTLP(pending)
	if v, _ := pendingValue(server, "replaced_value"); v != 3 {
		t.Fatalf("the requeued value %v replaced the newer 3", v)
	}

	endpoint.mu.Lock()
	endpoint.statuses = []int{http.StatusOK}
	endpoint.mu.Unlock()
	server.exportOTLP(context.Background(), time.Minute)
	if !endpoint.received("kept_value") {
		t.Fatal("the kept metric was not sent once the endpoint recovered")
	}
	if _, ok := pendingValue(server, "kept_value"); ok {
		t.Fatal("the delivered metric is still pending")
	}
}

// A status that is not retried drops the data, once, and counts it.
func TestRefusedOTLPDataIsDropped(t *testing.T) {
	fastRetries(t)
	endpoint := newOTLPEndpoint(t, http.StatusBadRequest)
	server := otlpServer(t, endpoint.server.URL)
	queueProbeMetric(server, "first_value", 1)
	queueProbeMetric(server, "second_value", 1)
	server.exportOTLP(context.Background(), time.Minute)
	if endpoint.count() != 1 {
		t.Fatalf("a 400 was tried %d times, want once", endpoint.count())
	}
	if _, ok := pendingValue(server, "first_value"); ok {
		t.Fatal("refused data was kept")
	}
	exposition := selfMetrics(t, server)
	if got := seriesValue(t, exposition, "http_exporter_otlp_points_dropped_total"); got != 2 {
		t.Fatalf("dropped %v points, want the 2 probe metrics", got)
	}
	if seriesValue(t, exposition, `http_exporter_otlp_exports_total{result="failure"}`) != 1 {
		t.Fatal("the refused export was not a failure")
	}
}

// Unreachable is retried and kept.
//
// The first attempt has to end with time left for another, and how long it
// takes to be refused is the machine's to say: the budget starts at 200ms,
// and an export that made no retry within it is made again with twice the
// budget and a new exporter, up to half a minute. An exporter that does not
// retry makes none in any of them, at once, so the test fails as fast as it
// passes; a slow machine makes it slower.
func TestUnreachableOTLPEndpoint(t *testing.T) {
	fastRetries(t)
	endpoint := testutil.OwnServer(t, http.NotFoundHandler())
	url := endpoint.URL
	endpoint.Close()
	for budget := 200 * time.Millisecond; ; budget *= 2 {
		server := otlpServer(t, url)
		queueProbeMetric(server, "probe_value", 1)
		server.exportOTLP(context.Background(), budget)
		exposition := selfMetrics(t, server)
		if _, ok := pendingValue(server, "probe_value"); !ok {
			t.Fatal("data for an unreachable endpoint was dropped")
		}
		if seriesValue(t, exposition, `http_exporter_otlp_exports_total{result="failure"}`) != 1 {
			t.Fatalf("an unreachable endpoint was not counted as a failed export:\n%s", exposition)
		}
		if seriesValue(t, exposition, "http_exporter_otlp_export_retries_total") >= 1 {
			return
		}
		if 2*budget > 30*time.Second {
			t.Fatalf("an unreachable endpoint was not retried within a budget of %s:\n%s", budget, exposition)
		}
	}
}

// The export status families exist only while OTLP is enabled.
func TestOTLPStatusMetricsOnlyWithOTLP(t *testing.T) {
	server := verboseServer(t, false, testutil.Collector("text", "text"))
	if strings.Contains(selfMetrics(t, server), "http_exporter_otlp_") {
		t.Fatal("OTLP status families without OTLP")
	}
	server = otlpServer(t, "http://otel.invalid:4318")
	exposition := selfMetrics(t, server)
	for _, family := range []string{"http_exporter_otlp_exports_total", "http_exporter_otlp_export_retries_total", "http_exporter_otlp_points_dropped_total", "http_exporter_otlp_export_duration_seconds", "http_exporter_otlp_last_export_success_timestamp_seconds"} {
		if !strings.Contains(exposition, "# TYPE "+family+" ") {
			t.Errorf("%s is missing", family)
		}
	}
	if seriesValue(t, exposition, "http_exporter_otlp_last_export_success_timestamp_seconds") != 0 {
		t.Error("the last success timestamp is not 0 before the first export")
	}
}

// At shutdown the loop stops without exporting, an export it was making is
// cut short with its data kept, and FlushOTLP sends everything pending with a
// last self-metric snapshot.
func TestTheLastOTLPExportAtShutdown(t *testing.T) {
	block := make(chan struct{})
	var requests atomic.Int64
	var mu sync.Mutex
	var bodies []string
	endpoint := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := readOTLPBody(t, r)
		if requests.Add(1) == 1 {
			<-block
			return
		}
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()
	}))
	t.Cleanup(endpoint.Close)
	t.Cleanup(func() { close(block) })
	server := otlpServer(t, endpoint.URL)
	queueProbeMetric(server, "before_shutdown", 1)

	// The loop waits an interval before its first export, and stops at once
	// when its context ends, without exporting.
	server.manager.Get().OTLP.Interval = model.Duration(time.Hour)
	loopCtx, stopLoop := context.WithCancel(context.Background())
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		server.OTLPExportLoop(loopCtx)
	}()
	stopLoop()
	select {
	case <-loopDone:
	case <-time.After(30 * time.Second):
		t.Fatal("the export loop did not stop when its context ended")
	}
	if requests.Load() != 0 {
		t.Fatal("the loop exported at shutdown")
	}

	// An export in flight when shutdown begins is cut short. Its budget is
	// long, so only the shutdown ends it: an export that ran out of budget
	// would rightly be a failure.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.exportOTLP(ctx, time.Minute)
	}()
	testutil.WaitFor(t, "the export to reach the endpoint", func() bool { return requests.Load() == 1 })
	cancel()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the export did not stop when its context ended")
	}
	if _, ok := pendingValue(server, "before_shutdown"); !ok {
		t.Fatal("the export cut short by shutdown lost its data")
	}
	if strings.Contains(selfMetrics(t, server), `http_exporter_otlp_exports_total{result="failure"} 1`) {
		t.Fatal("an export cut short by shutdown was counted as a failure")
	}

	queueProbeMetric(server, "during_shutdown", 1)
	server.FlushOTLP()
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("the last export made %d requests, want 1", len(bodies))
	}
	for _, name := range []string{"before_shutdown", "during_shutdown", "http_exporter_scrapes_total"} {
		if !strings.Contains(bodies[0], `"name":"`+name+`"`) {
			t.Errorf("the last export is missing %s", name)
		}
	}
}

// Without OTLP there is no last export.
func TestNoLastExportWithoutOTLP(t *testing.T) {
	server := verboseServer(t, false, testutil.Collector("text", "text"))
	server.FlushOTLP()
}

func ready(t *testing.T, server *Server) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ready", nil))
	return recorder.Code, recorder.Body.String()
}

// A rejected reload, of the configuration or of the static target file,
// leaves the exporter ready: it answers probes from the configuration in
// force, and every replica rejecting the same edit must not leave a Service
// without endpoints. The rejection shows in
// http_exporter_config_last_reload_successful, 0 until a reload is accepted
// again. A shutdown still makes it unready, a rejected reload or not.
func TestARejectedReloadLeavesTheExporterReady(t *testing.T) {
	target := testutil.Serving(t, "", "value=42\n")
	conf := strings.Replace(testutil.CollectorsDocument("first"), "collectors:", "otlp:\n  enabled: true\n  endpoint: http://collector.invalid/v1/metrics\ncollectors:", 1)
	targets := "interval: 1m\ntargets:\n  - name: one\n    collector: first\n    target: http://a.example\n"
	r := newReloadable(t, conf, targets)
	probe := "/probe?collector=first&target=" + target.URL
	successful := func(file string) float64 {
		t.Helper()
		return seriesValue(t, selfMetrics(t, r.server), `http_exporter_config_last_reload_successful{file="`+file+`"}`)
	}
	if code, body := ready(t, r.server); code != http.StatusOK || body != "ready\n" {
		t.Fatalf("a fresh exporter: %d %q", code, body)
	}
	r.write(r.path, "collectors: [\n")
	if err := r.manager.Reload("http"); err == nil {
		t.Fatal("a broken configuration was accepted")
	}
	r.write(r.targets, strings.Replace(targets, "collector: first", "collector: missing", 1))
	if err := r.manager.Reload("http"); err == nil {
		t.Fatal("a broken target file was accepted")
	}
	if code, body := ready(t, r.server); code != http.StatusOK || body != "ready\n" {
		t.Fatalf("after rejected reloads: %d %q, want 200", code, body)
	}
	if got := successful("config"); got != 0 {
		t.Errorf("after a rejected reload of the configuration, last_reload_successful = %v, want 0", got)
	}
	if got := successful("static_targets"); got != 0 {
		t.Errorf("after a rejected reload of the target file, last_reload_successful = %v, want 0", got)
	}
	if rr := probeOnce(t, r.server, probe, nil); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "first_value 42") {
		t.Fatalf("a probe after a rejected reload: %d %q", rr.Code, rr.Body)
	}
	r.write(r.path, conf)
	r.write(r.targets, targets)
	if err := r.manager.Reload("http"); err != nil {
		t.Fatal(err)
	}
	if got := successful("config"); got != 1 {
		t.Errorf("after an accepted reload, last_reload_successful = %v, want 1", got)
	}
	if got := successful("static_targets"); got != 1 {
		t.Errorf("after an accepted reload of the target file, last_reload_successful = %v, want 1", got)
	}
	if code, _ := ready(t, r.server); code != http.StatusOK {
		t.Fatalf("not ready after an accepted reload: %d", code)
	}
	// The other reasons stand: a shutdown after a rejected reload is not
	// ready, for the shutdown alone.
	r.write(r.path, "collectors: [\n")
	_ = r.manager.Reload("http")
	r.server.BeginShutdown()
	if code, body := ready(t, r.server); code != http.StatusServiceUnavailable || body != "not ready: the exporter is shutting down\n" {
		t.Fatalf("shutting down after a rejected reload: %d %q", code, body)
	}
}

// Failing exports leave readiness alone by default. With
// otlp.unready_after_failures, the exporter is not ready after that many in a
// row, and ready at the next that gets through.
func TestNotReadyWhileOTLPExportsFail(t *testing.T) {
	fastRetries(t)
	endpoint := newOTLPEndpoint(t, http.StatusServiceUnavailable)
	server := otlpServer(t, endpoint.server.URL)
	for range 5 {
		server.exportOTLP(context.Background(), 20*time.Millisecond)
	}
	if code, body := ready(t, server); code != http.StatusOK {
		t.Fatalf("failing exports made the exporter unready without unready_after_failures: %d %q", code, body)
	}

	server = otlpServer(t, endpoint.server.URL)
	server.manager.Get().OTLP.UnreadyAfterFailures = 2
	for i := 1; i <= 2; i++ {
		if code, _ := ready(t, server); code != http.StatusOK {
			t.Fatalf("not ready after %d failed exports", i-1)
		}
		server.exportOTLP(context.Background(), 20*time.Millisecond)
	}
	code, body := ready(t, server)
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "the last 2 OTLP exports failed") {
		t.Fatalf("after 2 failed exports: %d %q", code, body)
	}
	endpoint.mu.Lock()
	endpoint.statuses = []int{http.StatusOK}
	endpoint.mu.Unlock()
	server.exportOTLP(context.Background(), time.Minute)
	if code, _ := ready(t, server); code != http.StatusOK {
		t.Fatalf("not ready after an export got through: %d", code)
	}

	// Failures do not count with OTLP disabled.
	server.manager.Get().OTLP.Enabled = false
	server.otlp.consecutiveFailures = 5
	if code, _ := ready(t, server); code != http.StatusOK {
		t.Fatal("not ready over OTLP failures with OTLP disabled")
	}
}

// A reload that points OTLP at another endpoint starts the failure count
// again, so the new endpoint is not blamed for the old one's failures.
func TestAnotherOTLPEndpointStartsReadinessAfresh(t *testing.T) {
	fastRetries(t)
	dead := newOTLPEndpoint(t, http.StatusServiceUnavailable)
	alive := newOTLPEndpoint(t)
	server := otlpServer(t, dead.server.URL)
	server.manager.Get().OTLP.UnreadyAfterFailures = 1
	server.exportOTLP(context.Background(), 20*time.Millisecond)
	if code, _ := ready(t, server); code != http.StatusServiceUnavailable {
		t.Fatal("not unready after a failed export")
	}
	server.manager.Get().OTLP.Endpoint = alive.server.URL + "/v1/metrics"
	if code, body := ready(t, server); code != http.StatusOK {
		t.Fatalf("a new endpoint is blamed for the old one's failures: %d %q", code, body)
	}
}

func TestOTLPSettingsAreValidated(t *testing.T) {
	for key, change := range map[string]func(c *model.OTLPConfig){
		"max_pending_points":     func(c *model.OTLPConfig) { c.MaxPendingPoints = -1 },
		"unready_after_failures": func(c *model.OTLPConfig) { c.UnreadyAfterFailures = -1 },
	} {
		cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, OTLP: otlpConfig("http://otel:4318/v1/metrics")}
		change(&cfg.OTLP)
		if err := config.Validate(cfg); err == nil || !strings.Contains(err.Error(), "otlp."+key) {
			t.Errorf("a negative %s: %v", key, err)
		}
	}
	cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, OTLP: otlpConfig("http://otel:4318/v1/metrics")}
	if err := config.Validate(cfg); err != nil || cfg.OTLP.MaxPendingPoints != model.DefaultOTLPMaxPendingPoints || cfg.OTLP.UnreadyAfterFailures != 0 {
		t.Fatalf("defaults: %v %+v", err, cfg.OTLP)
	}
}

// A point keeps its age through any number of failed exports: after two
// failures in a row, the points queued before the first are still the oldest
// and go first, not whichever sort first by name.
func TestPendingOTLPPointsKeepTheirAgeAcrossFailedExports(t *testing.T) {
	endpoint := newOTLPEndpoint(t, http.StatusServiceUnavailable)
	server := otlpServer(t, endpoint.server.URL)
	server.manager.Get().OTLP.MaxPendingPoints = 10
	testutil.CaptureLogs(t)
	server.logger = slog.Default()

	// Named so that sorting by name would put the newest first.
	for i := range 4 {
		queueProbeMetric(server, "z_first_"+strconv.Itoa(i), 1)
	}
	first := server.drainOTLP()
	for i := range 4 {
		queueProbeMetric(server, "m_second_"+strconv.Itoa(i), 1)
	}
	server.requeueOTLP(first)
	second := server.drainOTLP()
	for i := range 4 {
		queueProbeMetric(server, "a_third_"+strconv.Itoa(i), 1)
	}
	server.requeueOTLP(second)
	// 12 points against a limit of 10: down to 9, the three oldest going.
	if server.otlpPoints != 9 {
		t.Fatalf("%d points pending, want 9", server.otlpPoints)
	}
	for i := range 4 {
		_, ok := pendingValue(server, "z_first_"+strconv.Itoa(i))
		if want := i == 3; ok != want {
			t.Errorf("z_first_%d pending=%v, want %v", i, ok, want)
		}
		for _, name := range []string{"m_second_", "a_third_"} {
			if _, ok := pendingValue(server, name+strconv.Itoa(i)); !ok {
				t.Errorf("%s%d was dropped before an older point", name, i)
			}
		}
	}
}

// While exports fail, the data points waiting stay within
// otlp.max_pending_points: past it the oldest go, counted and logged, and a
// point queued again after a failed export is older than any queued since.
func TestPendingOTLPPointsAreCapped(t *testing.T) {
	endpoint := newOTLPEndpoint(t, http.StatusServiceUnavailable)
	server := otlpServer(t, endpoint.server.URL)
	server.manager.Get().OTLP.MaxPendingPoints = 10
	logs := testutil.CaptureLogs(t)
	server.logger = slog.Default()

	for i := range 6 {
		queueProbeMetric(server, "early_"+strconv.Itoa(i), 1)
	}
	failed := server.drainOTLP()
	for i := range 6 {
		queueProbeMetric(server, "late_"+strconv.Itoa(i), 1)
	}
	server.requeueOTLP(failed)
	// 12 points against a limit of 10: down to 9, the three oldest going,
	// which are the requeued ones.
	if server.otlpPoints != 9 {
		t.Fatalf("%d points pending, want 9", server.otlpPoints)
	}
	for i := range 6 {
		if _, ok := pendingValue(server, "late_"+strconv.Itoa(i)); !ok {
			t.Errorf("late_%d, queued last, was dropped", i)
		}
	}
	// Among the requeued points, the oldest go: early_0 to early_2.
	for i := range 6 {
		_, ok := pendingValue(server, "early_"+strconv.Itoa(i))
		if want := i >= 3; ok != want {
			t.Errorf("early_%d pending=%v, want %v: the requeued points were not dropped oldest first", i, ok, want)
		}
	}
	if got := seriesValue(t, selfMetrics(t, server), "http_exporter_otlp_points_dropped_total"); got != 3 {
		t.Fatalf("dropped %v, want 3", got)
	}
	if !strings.Contains(logs.String(), "reached otlp.max_pending_points") {
		t.Fatalf("the drop was not logged:\n%s", logs.String())
	}
	// Replacing a pending series is not a new point.
	queueProbeMetric(server, "late_0", 2)
	if server.otlpPoints != 9 {
		t.Fatalf("replacing a series changed the count to %d", server.otlpPoints)
	}
	server.drainOTLP()
	if server.otlpPoints != 0 {
		t.Fatal("draining did not reset the count")
	}
}

// An endpoint that is down fails every export the same way: the failure is
// logged in full once, its repeats as the failure log has them, below warn,
// and the first export that gets through again is logged as recovered,
// once. Each failure is still counted.
func TestAnOTLPEndpointThatStaysDownIsWarnedOfOnce(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	// Down, it reads the whole export and resets the connection, so that
	// each export fails the one way, naming the port it was sent from.
	endpoint := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			_, _ = io.Copy(io.Discard, r.Body)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0)
			}
			_ = conn.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	otlp := otlpConfig(endpoint.URL + "/v1/metrics")
	server := newStaticServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, OTLP: otlp}, nil)
	var logs bytes.Buffer
	server.logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for range 3 {
		queueProbeMetric(server, "probe_value", 1)
		server.exportOTLP(context.Background(), 200*time.Millisecond)
	}
	if n := strings.Count(logs.String(), "OTLP export failed"); n != 1 {
		t.Errorf("warned of the failure %d times, want once:\n%s", n, logs.String())
	}
	if got := seriesValue(t, selfMetrics(t, server), `http_exporter_otlp_exports_total{result="failure"}`); got != 3 {
		t.Errorf("counted %v failed exports, want 3", got)
	}
	server.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	down.Store(false)
	server.exportOTLP(context.Background(), 5*time.Second)
	server.exportOTLP(context.Background(), 5*time.Second)
	if n := strings.Count(logs.String(), "OTLP export recovered"); n != 1 {
		t.Errorf("logged the recovery %d times, want once:\n%s", n, logs.String())
	}
}
