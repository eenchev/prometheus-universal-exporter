package repository

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/exporter"
)

// The chart's values schema refuses a self-metrics or static targets path
// that is another endpoint's, as the exporter does at its start: every path
// it lists is one the exporter refuses, and it lists the pages the
// exporter's links lead to.
func TestTheChartRefusesThePathsTheExporterServes(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(chartDir, "values.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]struct {
			Properties map[string]struct {
				Not struct {
					Enum []string `json:"enum"`
				} `json:"not"`
			} `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	for _, block := range []string{"selfMetrics", "staticTargets"} {
		refused := map[string]bool{}
		for _, path := range schema.Properties[block].Properties["path"].Not.Enum {
			refused[path] = true
			if _, err := exporter.SelfMetricsPath(path); err == nil {
				t.Errorf("%s.path refuses %s, which the exporter takes", block, path)
			}
		}
		for _, path := range []string{"/collectors", "/endpoints", "/debug", "/debug/run", "/debug/otlp"} {
			if !refused[path] {
				t.Errorf("%s.path takes %s, which the exporter refuses", block, path)
			}
		}
	}
}
