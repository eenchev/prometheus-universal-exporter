package exporter

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The Target Allocator's own metrics go out as one resource, of its service
// name and attributes, each counter starting at the process's start; an
// endpoint's refusal is the export's error.
func TestExportOwnMetricsSendsOneResource(t *testing.T) {
	var got map[string]any
	refuse := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		zr, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		raw, _ := io.ReadAll(zr)
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	cfg := model.OTLPConfig{Enabled: true, Endpoint: srv.URL + "/v1/metrics", ServiceName: "pue-allocator", Compression: model.OTLPCompressionGzip,
		Timeout: model.Duration(time.Second), ResourceAttributes: map[string]string{"service.instance.id": "abc"}}
	started := time.Unix(1797840000, 0)
	metrics := []model.Metric{
		{Name: "pue_allocator_members", Help: "Members.", Type: model.GaugeMetricType, Value: 2},
		{Name: "pue_allocator_reloads_total", Help: "Reloads.", Type: model.CounterMetricType, Value: 3, Labels: map[string]string{"result": "success"}},
	}
	points, err := ExportOwnMetrics(context.Background(), cfg, metrics, started)
	if err != nil || points != 2 {
		t.Fatalf("the export sent %d points, %v; want 2, nil", points, err)
	}
	text, _ := json.Marshal(got)
	for _, want := range []string{`"key":"service.name","value":{"stringValue":"pue-allocator"}`, `"key":"service.instance.id","value":{"stringValue":"abc"}`,
		`"name":"pue_allocator_members"`, `"name":"pue_allocator_reloads_total"`, `"startTimeUnixNano":"1797840000000000000"`} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the export lacks %s: %s", want, text)
		}
	}
	refuse = true
	if _, err := ExportOwnMetrics(context.Background(), cfg, metrics, started); err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("a refused export gives %v, want the 400", err)
	}
}

// An export split into requests sends them all though one fails, and
// counts only the points the endpoint took.
func TestExportOwnMetricsSendsEveryRequestOfASplitExport(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests == 1 {
			http.Error(w, "no", http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	cfg := model.OTLPConfig{Enabled: true, Endpoint: srv.URL + "/v1/metrics", ServiceName: "pue-allocator", Timeout: model.Duration(time.Second), BatchMaxSize: 1}
	metrics := []model.Metric{
		{Name: "a", Help: "A.", Type: model.GaugeMetricType, Value: 1},
		{Name: "b", Help: "B.", Type: model.GaugeMetricType, Value: 2},
		{Name: "c", Help: "C.", Type: model.GaugeMetricType, Value: 3},
	}
	points, err := ExportOwnMetrics(context.Background(), cfg, metrics, time.Unix(1797840000, 0))
	if requests != 3 || points != 2 || err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("the export made %d requests, sent %d points, %v; want 3, 2 and the 400", requests, points, err)
	}
}

// AppendMetricsText writes the runtime series the allocator appends to its
// /metrics.
func TestTheRuntimeMetricsRenderForTheAllocator(t *testing.T) {
	text := string(AppendMetricsText(nil, RuntimeMetrics()))
	for _, want := range []string{"# TYPE go_goroutines gauge\ngo_goroutines ", "# TYPE go_gc_duration_seconds summary\n", "go_info{version=\""} {
		if !strings.Contains(text, want) {
			t.Errorf("the runtime text lacks %q", want)
		}
	}
}
