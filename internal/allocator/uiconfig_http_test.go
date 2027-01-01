//go:build !select_request_types || request_type_http

package allocator

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// The allocator's pages follow web.ui of the configuration it serves, at
// each reload of its files, and nothing else moves with it: the API is
// served on, every member keeps its targets with no handover, and a bundle
// differs in the configuration's text alone.
func TestTheAllocatorsPagesFollowTheConfiguration(t *testing.T) {
	p := writeInputs(t, testConfig, `interval: 1m
targets:
  - {name: a, collector: demo, target: "http://a.example"}
  - {name: b, collector: demo, target: "http://b.example"}
  - {name: c, collector: other, target: "http://c.example"}
  - {name: d, collector: other, target: "http://d.example"}
`, "")
	a, _ := settledAllocator(t, mustLoad(t, p), "r1", "r2")
	handler := a.Handler("")
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	files := map[string]map[string]string{"r1": a.Bundle("r1").Files, "r2": a.Bundle("r2").Files}
	for _, step := range []struct {
		ui      string
		page    int
		refresh bool
		gone    string
	}{
		{"web: {ui: {enabled: false}}\n", 404, false, "1h"},
		{"web: {ui: {status_refresh: 5m, show_gone: 10m}}\n", 200, true, "10m"},
		{"", 200, false, "1h"},
	} {
		if err := os.WriteFile(p.Config, []byte(step.ui+testConfig), 0o600); err != nil {
			t.Fatal(err)
		}
		if !a.Reload(p) {
			t.Fatalf("%q: not reloaded", step.ui)
		}
		for path, want := range map[string]int{"/": step.page, "/?member=r1": step.page, EndpointsPath: step.page, StatusPath: 200, "/metrics": 200, "/health": 200, "/ready": 200, allocapi.BundlePath + "?member=r1": 200} {
			if got := get(path).Code; got != want {
				t.Errorf("%q: %s answered %d, want %d", step.ui, path, got, want)
			}
		}
		if got := strings.Contains(get("/").Body.String(), `content="300"`); got != step.refresh {
			t.Errorf("%q: the page refreshes every 5m: %v", step.ui, got)
		}
		if got := topologyOf(a.Status()); got != nil && got.GoneFor != step.gone {
			t.Errorf("%q: what has gone is drawn for %s, want %s", step.ui, got.GoneFor, step.gone)
		}
		if len(a.draining) != 0 {
			t.Errorf("%q: targets are handed over: %v", step.ui, a.draining)
		}
		for member, before := range files {
			after := maps.Clone(a.Bundle(member).Files)
			if after[allocapi.ConfigFile] != step.ui+testConfig {
				t.Errorf("%q: %s is served another configuration", step.ui, member)
			}
			after[allocapi.ConfigFile] = before[allocapi.ConfigFile]
			if !maps.Equal(after, before) {
				t.Errorf("%q: the bundle of %s changed beside the configuration: %v", step.ui, member, slices.Sorted(maps.Keys(after)))
			}
		}
	}
}
