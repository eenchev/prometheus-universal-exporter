//go:build !select_request_types || request_type_http

package exporter

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A probe of server-sent events that never end answers with the metrics of
// the events that came, read by the decoder their Content-Type names.
func TestAProbeReadsServerSentEvents(t *testing.T) {
	testutil.CaptureLogs(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: status\ndata: {\"running\":3}\n\nevent: status\ndata: {\"running\":4}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(target.Close)
	server := modeServer(t, model.Collector{
		Name:          "c",
		Request:       model.RequestConfig{Type: fetch.RequestTypeHTTP, Own: fetch.HTTPConfig{Stream: &fetch.StreamConfig{Messages: 2}}},
		Decoder:       model.DecoderConfig{Type: "auto"},
		Transform:     model.TransformConfig{Type: "jq"},
		ErrorHandling: model.ErrorHandling{OnFetchError: "fail", OnDecodeError: "fail", OnTransformError: "fail"},
		Limits:        model.Limits{MaxResponseBytes: 4096, MaxMetrics: 10},
		Metrics:       []model.MetricRule{{Name: "jobs_running", Type: model.GaugeMetricType, Expression: `[.[] | select(.event == "status")] | last | .json.running`}},
	})
	r := probe(t, server, url.QueryEscape(target.URL), "c")
	if r.Code != http.StatusOK {
		t.Fatalf("answered %d: %s", r.Code, r.Body)
	}
	assertContains(t, r.Body.String(), "jobs_running 4")
}
