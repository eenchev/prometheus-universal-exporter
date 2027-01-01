package transform

import (
	"maps"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A prometheus rule's labels are read from the series as the target wrote
// it: two labels trade values, and one set before another reads it changes
// nothing of what is read.
func TestAPrometheusRulesLabelsReadTheTargetsLabels(t *testing.T) {
	c := model.Collector{
		Name: "node", Decoder: model.DecoderConfig{Type: "prometheus"}, Transform: model.TransformConfig{Type: "prometheus"},
		Metrics: []model.MetricRule{{Name: "up", Labels: []model.LabelRule{
			{Name: "src", Expression: "dst"}, {Name: "dst", Expression: "src"},
			{Name: "zone", Value: "fixed"}, {Name: "target_zone", Expression: "zone"},
			{Name: "none", Expression: "fixed_name"},
		}}},
	}
	set, _, err := derivedScrape(t, c, "up{src=\"a\",dst=\"b\",zone=\"eu\"} 1\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"src": "b", "dst": "a", "zone": "fixed", "target_zone": "eu"}
	if got := set.Metrics[0].Labels; !maps.Equal(got, want) {
		t.Errorf("labels %v, want %v", got, want)
	}
}
