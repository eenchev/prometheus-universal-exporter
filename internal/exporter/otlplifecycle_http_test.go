//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// silentEndpoint takes requests and answers none until the test ends.
func silentEndpoint(t *testing.T) string {
	t.Helper()
	ended := make(chan struct{})
	server := testutil.OwnServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-ended:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(ended) })
	return server.URL
}

// endsWithin runs work, and fails the test when it has not ended by limit.
func endsWithin(t *testing.T, limit time.Duration, what string, work func()) time.Duration {
	t.Helper()
	began, done := time.Now(), make(chan struct{})
	go func() { defer close(done); work() }()
	select {
	case <-done:
		return time.Since(began)
	case <-time.After(limit):
		t.Fatalf("%s had not ended after %s", what, limit)
		return 0
	}
}

// An export whose budget ran out while it was built, as that of very many
// points can, still has a limit on its attempt: an endpoint that takes the
// connection and never answers does not hold it, and with it the exporter's
// exit, forever.
func TestAnOTLPAttemptPastItsBudgetIsStillBounded(t *testing.T) {
	server := otlpServer(t, silentEndpoint(t))
	cfg := server.manager.Get().OTLP
	for _, late := range []time.Duration{0, time.Second} {
		var err error
		endsWithin(t, 30*time.Second, "an attempt whose budget ran out before it", func() {
			_, _, err = server.deliverOTLP(context.Background(), cfg, []byte("{}"), time.Now().Add(-late))
		})
		if err == nil {
			t.Error("an endpoint that never answers is a success")
		}
	}
}

// A Retry-After of a date in the far future, longer than a duration can
// say, is longer than any budget: the export gives up and keeps its points
// rather than waiting for it.
func TestARetryAfterOfAFarDateIsNotWaitedFor(t *testing.T) {
	fastRetries(t)
	endpoint := newOTLPEndpoint(t, http.StatusServiceUnavailable)
	endpoint.header.Set("Retry-After", "Fri, 31 Dec 9999 23:59:59 GMT")
	server := otlpServer(t, endpoint.server.URL)
	queueProbeMetric(server, "kept_value", 1)
	endsWithin(t, 30*time.Second, "an export told to retry in the year 9999", func() {
		server.exportOTLP(context.Background(), 5*time.Second)
	})
	if v, ok := pendingValue(server, "kept_value"); !ok || v != 1 || endpoint.count() != 1 {
		t.Errorf("kept %v %v after %d attempts, want the point kept after one", v, ok, endpoint.count())
	}
}

// cumulativePoint is what a test reads of a sum's, histogram's or summary's
// data point.
type cumulativePoint struct {
	Start    string           `json:"startTimeUnixNano"`
	Time     string           `json:"timeUnixNano"`
	Count    string           `json:"count"`
	AsDouble *json.RawMessage `json:"asDouble"`
}

// deliveredPoints are the points of name in the i-th export the endpoint got.
func (e *otlpEndpoint) deliveredPoints(t *testing.T, i int, name string) []cumulativePoint {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	var payload struct {
		ResourceMetrics []struct {
			ScopeMetrics []struct {
				Metrics []struct {
					Name                    string
					Sum, Histogram, Summary struct {
						AggregationTemporality int
						DataPoints             []cumulativePoint
					}
				}
			}
		}
	}
	if err := json.Unmarshal(e.bodies[i], &payload); err != nil {
		t.Fatal(err)
	}
	var out []cumulativePoint
	for _, r := range payload.ResourceMetrics {
		for _, s := range r.ScopeMetrics {
			for _, m := range s.Metrics {
				if m.Name == name {
					out = slices.Concat(out, m.Sum.DataPoints, m.Histogram.DataPoints, m.Summary.DataPoints)
				}
			}
		}
	}
	return out
}

// A counter, a histogram and a summary whose export fails are sent again by
// the next with the time they were scraped and the start they had; one that
// a newer point replaced meanwhile goes as the newer alone, under the same
// start; and a reset between the two exports starts it again.
func TestUndeliveredCumulativePointsKeepTheirTimes(t *testing.T) {
	fastRetries(t)
	endpoint := newOTLPEndpoint(t, http.StatusOK, http.StatusServiceUnavailable, http.StatusOK, http.StatusOK)
	server := otlpServer(t, endpoint.server.URL)
	names := map[string]string{"c_total": "counter", "h": "histogram", "s": "summary"}
	queue := func(n uint64, at time.Time, only ...string) {
		for name, kind := range names {
			if len(only) == 0 || slices.Contains(only, name) {
				ms := at.UnixMilli()
				m := cumulativeKinds[kind](n)
				m.Timestamp = &ms
				server.queueOTLP(model.MetricSet{Metrics: []model.Metric{m}})
			}
		}
	}
	base := time.UnixMilli(1_790_000_000_000)
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	queue(5, at(0))
	server.exportOTLP(context.Background(), time.Minute) // delivered
	queue(9, at(1))
	server.exportOTLP(context.Background(), 5*time.Millisecond) // fails, one attempt
	queue(12, at(2), "h")
	server.exportOTLP(context.Background(), time.Minute) // delivered
	queue(1, at(3))
	server.exportOTLP(context.Background(), time.Minute) // delivered, a reset
	if endpoint.count() != 4 {
		t.Fatalf("%d requests, want 4", endpoint.count())
	}
	for name := range names {
		second := at(1)
		if name == "h" {
			second = at(2)
		}
		for _, want := range []struct {
			export      int
			start, time time.Time
		}{{0, at(0), at(0)}, {1, at(0), at(1)}, {2, at(0), second}, {3, at(3), at(3)}} {
			got := endpoint.deliveredPoints(t, want.export, name)
			if len(got) != 1 || got[0].Start != otlpPointTime(want.start.UnixMilli()) || got[0].Time != otlpPointTime(want.time.UnixMilli()) {
				t.Errorf("%s in export %d is %+v, want one point from %s at %s", name, want.export, got, otlpPointTime(want.start.UnixMilli()), otlpPointTime(want.time.UnixMilli()))
			}
		}
	}
}

// The last exports at shutdown, with metrics, traces and logs all on, end
// within otlp.timeout and the second each of the spans and the log records
// has at least, whether the endpoint never answers, refuses connections or
// asks for a retry; and what they did not deliver is counted dropped.
func TestTheLastOTLPExportsOfEverySignalEndInTime(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String()
	_ = listener.Close()
	busy := newOTLPEndpoint(t, http.StatusServiceUnavailable)
	const timeout = time.Second
	for name, endpoint := range map[string]string{"never answers": silentEndpoint(t), "refuses connections": closed, "asks for a retry": busy.server.URL} {
		t.Run(name, func(t *testing.T) {
			slow := testutil.SlowTarget(t, 10*time.Millisecond, http.StatusOK, "text/plain", "value=3\n")
			server, logger, stderr := logExportServer(t, newLogReceiver(t), func(o *model.OTLPConfig) {
				o.Endpoint, o.Logs.Endpoint = endpoint+"/v1/metrics", endpoint+"/v1/logs"
				o.Traces = model.OTLPTracesConfig{Enabled: true, Endpoint: endpoint + "/v1/traces", Threshold: model.Duration(time.Millisecond)}
				o.Timeout = model.Duration(timeout)
			})
			if r := probeOnce(t, server, "/probe?collector=text&target="+url.QueryEscape(slow.URL), nil); r.Code != http.StatusOK {
				t.Fatalf("%d %s", r.Code, r.Body)
			}
			logger.Info("a line to export")
			spans := server.otlpTraces.pending()
			if spans == 0 {
				t.Fatal("no span waits")
			}
			// The bound of the documentation, and room for a busy machine.
			const bound = timeout + 2*otlpSignalLastAttempt
			took := endsWithin(t, bound+30*time.Second, "the last exports", server.FlushOTLP)
			if took > bound+5*time.Second {
				t.Errorf("the last exports took %s, want no more than about %s", took, bound)
			}
			details := otlpDetails(t, server)
			if details.Logs.DroppedBy.Shutdown == 0 || details.Traces.DroppedBy.Shutdown != spans {
				t.Errorf("%d log records and %d spans are counted dropped at shutdown, want some and all %d", details.Logs.DroppedBy.Shutdown, details.Traces.DroppedBy.Shutdown, spans)
			}
			if got := seriesValue(t, selfMetrics(t, server), "http_exporter_otlp_points_dropped_total"); got == 0 {
				t.Error("no data point is counted dropped")
			}
			for _, signal := range []string{"the last OTLP export before", "the last OTLP trace export before", "the last OTLP log export before"} {
				if !strings.Contains(stderr.String(), signal) {
					t.Errorf("stderr does not say that %s exiting failed", signal)
				}
			}
		})
	}
}
