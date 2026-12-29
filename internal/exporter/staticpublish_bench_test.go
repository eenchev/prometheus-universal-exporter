package exporter

import (
	"strconv"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// What the end of a static target's scrape costs beside the trip: its
// target's labels given, its health series added, and the result labelled
// and stored for the endpoint.
func BenchmarkStaticResultPublished(b *testing.B) {
	c := &model.Collector{Name: "node"}
	target := model.StaticTarget{Name: "a", Target: "http://a.example", Collector: "node", Labels: map[string]string{"team": "core", "zone": "a"}}
	for name, sets := range map[string]int{"few label sets": 20, "a label set each": 1000} {
		result := model.MetricSet{}
		for i := range 1000 {
			result.Metrics = append(result.Metrics, model.Metric{Name: "demo_" + strconv.Itoa(i), Type: model.GaugeMetricType, Value: 1, Labels: map[string]string{"device": strconv.Itoa(i % sets)}})
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				set := withTargetLabels(result, target.Labels)
				health := staticTargetHealthMetrics(target, c, 1, false, 0.1, time.Time{}).Metrics
				published := append(append(make([]model.Metric, 0, len(set.Metrics)+len(health)), set.Metrics...), health...)
				storeStaticResult(target.Name, target.Labels, &model.MetricSet{Metrics: published}, time.Time{})
			}
		})
	}
}
