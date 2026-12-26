package exporter

import (
	"reflect"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A static target's label written "" is the label left out, as a
// transform.labels value written "" is: it was added to every series of the
// target that did not have the label, and to the target's health series, as
// team="". Now it adds nothing, to either; a series that has the label from
// its collector keeps it, as it did, and a label with a value is added as
// it was.
func TestAnEmptyStaticTargetLabelIsLeftOff(t *testing.T) {
	set := model.MetricSet{Metrics: []model.Metric{
		{Name: "demo", Labels: map[string]string{"region": "from-metric"}},
		{Name: "bare"},
	}}
	out := withTargetLabels(set, map[string]string{"team": "", "region": "", "zone": "a"})
	for i, want := range []map[string]string{{"region": "from-metric", "zone": "a"}, {"zone": "a"}} {
		if got := out.Metrics[i].Labels; !reflect.DeepEqual(got, want) {
			t.Errorf("%s has the labels %v, want %v", out.Metrics[i].Name, got, want)
		}
	}
	target := model.StaticTarget{Name: "eu", Target: "http://a.example", Labels: map[string]string{"team": "", "zone": "a", "collector": "other"}}
	health := staticTargetHealthMetrics(target, &model.Collector{Name: "text"}, 1, false, 0.5, time.Time{})
	if len(health.Metrics) != 3 {
		t.Fatalf("%d health series", len(health.Metrics))
	}
	for _, m := range health.Metrics {
		if want := map[string]string{"collector": "text", "static_target": "eu", "target": "http://a.example", "zone": "a"}; !reflect.DeepEqual(m.Labels, want) {
			t.Errorf("%s has the labels %v, want %v", m.Name, m.Labels, want)
		}
	}
}
