package exporter

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The text format wants the lines of a metric in one group. A set that has
// a metric's series apart is written with them together: the metrics in the
// order each first appears, each under one HELP and TYPE, those of its first
// series, with its series in the order the set has them, a histogram's and a
// summary's lines among them. Nothing is sorted. Such a set was written in
// its own order, a metric's later series without a HELP or TYPE after
// another metric's, which a strict reader of the format refuses.
func TestTheTextFormatWritesAMetricsSeriesTogether(t *testing.T) {
	at := int64(1700000000000)
	set := &model.MetricSet{Metrics: []model.Metric{
		{Name: "host_cpu", Help: "CPU", Type: model.GaugeMetricType, Value: 1, Labels: map[string]string{"host": "web02"}},
		{Name: "host_mem", Type: model.GaugeMetricType, Value: 2, Labels: map[string]string{"host": "web02"}},
		{Name: "host_cpu", Help: "another help", Type: model.GaugeMetricType, Value: 3, Labels: map[string]string{"host": "web01"}},
		{Name: "wait", Help: "Waits", Type: model.HistogramMetricType, Labels: map[string]string{"q": "b"}, Timestamp: &at,
			Histogram: &model.Histogram{Buckets: []model.Bucket{{UpperBound: 1, CumulativeCount: 2}}, Sum: 3, Count: 4}},
		{Name: "host_mem", Help: "Memory", Type: model.GaugeMetricType, Value: 4, Labels: map[string]string{"host": "web01"}},
		{Name: "took", Type: model.SummaryMetricType, Summary: &model.Summary{Quantiles: []model.Quantile{{Quantile: 0.5, Value: 1}}, Sum: 2, Count: 3}},
		{Name: "wait", Type: model.HistogramMetricType, Labels: map[string]string{"q": "a"},
			Histogram: &model.Histogram{Buckets: []model.Bucket{{UpperBound: 1, CumulativeCount: 1}}, Sum: 1, Count: 1}},
		{Name: "host_cpu", Type: model.GaugeMetricType, Value: 5},
		{Name: "requests_total", Type: model.CounterMetricType, Value: 6},
	}}
	const want = `# HELP host_cpu CPU
# TYPE host_cpu gauge
host_cpu{host="web02"} 1
host_cpu{host="web01"} 3
host_cpu 5
# TYPE host_mem gauge
host_mem{host="web02"} 2
host_mem{host="web01"} 4
# HELP wait Waits
# TYPE wait histogram
wait_bucket{le="1",q="b"} 2 1700000000000
wait_bucket{le="+Inf",q="b"} 4 1700000000000
wait_sum{q="b"} 3 1700000000000
wait_count{q="b"} 4 1700000000000
wait_bucket{le="1",q="a"} 1
wait_bucket{le="+Inf",q="a"} 1
wait_sum{q="a"} 1
wait_count{q="a"} 1
# TYPE took summary
took{quantile="0.5"} 1
took_sum 2
took_count 3
# TYPE requests_total counter
requests_total 6
`
	before := fmt.Sprint(set.Metrics)
	if got := string(appendMetricSet(nil, set)); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// After text that is in the buffer already, which is kept.
	if got := string(appendMetricSet([]byte("# before\n"), set)); got != "# before\n"+want {
		t.Errorf("after other text: got\n%s", got)
	}
	if fmt.Sprint(set.Metrics) != before {
		t.Error("writing the set changed it")
	}
	if err := parseExposition([]byte(want)); err != nil {
		t.Errorf("the answer does not parse: %v", err)
	}
}

// seriesByFamily lists the places of a set's series metric by metric, the
// metrics in the order each first appears and each one's series in the
// set's order; of a set that has them so already, every place in turn.
func TestSeriesByFamilyKeepsTheOrderOfFirstAppearance(t *testing.T) {
	for names, want := range map[string][]int{
		"":              {},
		"a":             {0},
		"a a b b c":     {0, 1, 2, 3, 4},
		"a b a b":       {0, 2, 1, 3},
		"c b a c b a c": {0, 3, 6, 1, 4, 2, 5},
		"a b b a c a":   {0, 3, 5, 1, 2, 4},
	} {
		set := &model.MetricSet{}
		for name := range strings.FieldsSeq(names) {
			set.Metrics = append(set.Metrics, model.Metric{Name: name})
		}
		if got := seriesByFamily(set); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", names, got, want)
		}
	}
}

// Every way a set is given out has each metric's series together, whatever
// order the set has them in: the text format and OpenMetrics, each under one
// TYPE line; the static targets endpoint, which merges its targets' sets
// family by family; and OTLP, whose metric holds all the points of its
// family. Each has the families in the order they first appear and a
// family's series in the set's order.
func TestEveryOutputHasAMetricsSeriesTogether(t *testing.T) {
	set := model.MetricSet{Metrics: []model.Metric{
		{Name: "host_cpu", Type: model.GaugeMetricType, Value: 1, Labels: map[string]string{"host": "web01"}},
		{Name: "host_restarts_total", Type: model.CounterMetricType, Value: 2, Labels: map[string]string{"host": "web01"}},
		{Name: "host_cpu", Type: model.GaugeMetricType, Value: 3, Labels: map[string]string{"host": "web02"}},
		{Name: "host_restarts_total", Type: model.CounterMetricType, Value: 4, Labels: map[string]string{"host": "web02"}},
	}}
	const text = `# TYPE host_cpu gauge
host_cpu{host="web01"} 1
host_cpu{host="web02"} 3
# TYPE host_restarts_total counter
host_restarts_total{host="web01"} 2
host_restarts_total{host="web02"} 4
`
	if got := string(appendMetricSet(nil, &set)); got != text {
		t.Errorf("the text format:\n%s\nwant\n%s", got, text)
	}
	const openMetrics = `# TYPE host_cpu gauge
host_cpu{host="web01"} 1
host_cpu{host="web02"} 3
# TYPE host_restarts counter
host_restarts_total{host="web01"} 2
host_restarts_total{host="web02"} 4
# EOF
`
	if got := string(appendOpenMetrics(&set)); got != openMetrics {
		t.Errorf("OpenMetrics:\n%s\nwant\n%s", got, openMetrics)
	}

	registerFixtureType(t)
	merged := pathServer(t, fixtureCollector()).mergedStaticTargets([]namedSet{{name: "fleet", set: set}})
	const static = `# TYPE host_cpu gauge
host_cpu{host="web01",static_target="fleet"} 1
host_cpu{host="web02",static_target="fleet"} 3
# TYPE host_restarts_total counter
host_restarts_total{host="web01",static_target="fleet"} 2
host_restarts_total{host="web02",static_target="fleet"} 4
`
	if got := string(appendMetricSet(nil, &merged)); got != static {
		t.Errorf("the static targets endpoint:\n%s\nwant\n%s", got, static)
	}

	var points []string
	for _, metric := range otlpMetrics(set, "1", nil) {
		switch {
		case metric.Gauge != nil:
			for _, point := range metric.Gauge.DataPoints {
				points = append(points, fmt.Sprintf("gauge %s %v", metric.Name, float64(*point.AsDouble)))
			}
		case metric.Sum != nil:
			for _, point := range metric.Sum.DataPoints {
				points = append(points, fmt.Sprintf("sum %s %v", metric.Name, float64(*point.AsDouble)))
			}
		}
	}
	if want := []string{"gauge host_cpu 1", "gauge host_cpu 3", "sum host_restarts_total 2", "sum host_restarts_total 4"}; !slices.Equal(points, want) || len(otlpMetrics(set, "1", nil)) != 2 {
		t.Errorf("OTLP: %q, want the two metrics' points %q", points, want)
	}
}
