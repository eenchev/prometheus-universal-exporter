package transform

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Asked what exports a metric's name, a collector answers with the rule or
// the entry that does, that only a scrape settles it, or that nothing of it
// can, by its prefix, its filters and its script.
func TestMetricSource(t *testing.T) {
	rules := func(edit func(*model.Collector), metrics ...model.MetricRule) model.Collector {
		c := model.Collector{Transform: model.TransformConfig{Type: "jq"}, Metrics: metrics}
		if edit != nil {
			edit(&c)
		}
		return c
	}
	of := func(edit func(*model.Collector)) model.Collector { return rules(edit) }
	jq := rules(func(c *model.Collector) {
		c.Derived = []model.DerivedRule{{Name: "hidden_part", Hidden: true}, {Name: "ratio"}}
	}, model.MetricRule{Name: "orders_total", Type: model.CounterMetricType}, model.MetricRule{Name: "took_seconds", Type: model.HistogramMetricType}, model.MetricRule{Name: "size", Type: model.SummaryMetricType})
	prefixed := rules(func(c *model.Collector) { c.MetricsPrefix, c.NameEscaping = "eu", NameEscapingUnderscores }, model.MetricRule{Name: "http.requests"})
	utf8 := rules(func(c *model.Collector) { c.MetricNameValidationScheme = model.NameValidationUTF8 }, model.MetricRule{Name: "http.requests"})
	passing := of(func(c *model.Collector) { c.Transform.Type, c.MetricsPrefix = "prometheus", "node" })
	filtered := of(func(c *model.Collector) {
		c.Transform = model.TransformConfig{Type: "prometheus", Include: []string{"^node_"}, Exclude: []string{"^node_scrape_"}, Rename: map[string]string{"node_load1": "load"}}
	})
	matching := rules(func(c *model.Collector) { c.Transform.Type = "prometheus" }, model.MetricRule{Name: "up_time"}, model.MetricRule{Expression: "^go_gc_duration_seconds$"})
	python := func(script string) model.Collector {
		return of(func(c *model.Collector) { c.Transform.Type, c.Transform.Script = "python", script })
	}
	plain := python("# each metric\nmetric(name='a_total', value=1)\nmetric (\"b\", value=2)\n")
	built := python("metric('a_total', value=1)\nfor k in data: metric('x_' + k, value=data[k])\n")
	appended := python("metric('a_total', value=1)\nmetrics.append({'name': k})\n")

	for _, test := range []struct {
		what, name string
		c          model.Collector
		by, note   string // by "" for a name ruled out, note "" for a sure one
	}{
		{"a rule", "orders_total", jq, "metrics[0]", ""},
		{"a histogram's buckets", "took_seconds_bucket", jq, "metrics[1]", ""},
		{"a summary's count", "size_count", jq, "metrics[2]", ""},
		{"a summary's buckets", "size_bucket", jq, "", ""},
		{"a counter's sum", "orders_total_sum", jq, "", ""},
		{"an entry", "ratio", jq, "derived[1]", ""},
		{"a hidden entry", "hidden_part", jq, "", ""},
		{"another name", "orders", jq, "", ""},
		{"no name", "", jq, "", ""},
		{"prefixed and escaped", "eu_http_requests", prefixed, "metrics[0]", ""},
		{"without its prefix", "http_requests", prefixed, "", ""},
		{"a UTF-8 name", "http.requests", utf8, "metrics[0]", ""},
		{"a UTF-8 name as escaped for a scraper", "U__http_2e_requests", utf8, "metrics[0]", ""},
		{"passed through", "node_x", passing, "transform", "the target chooses"},
		{"passed through without the prefix", "x", passing, "", ""},
		{"no metric's name", "compute.googleapis.com/x", passing, "", ""},
		{"included", "node_cpu_seconds_total", filtered, "transform", "the target chooses"},
		{"not included", "go_threads", filtered, "", ""},
		{"excluded", "node_scrape_seconds", filtered, "", ""},
		{"renamed", "load", filtered, "transform.rename", "node_load1"},
		{"the name before the rename", "node_load1", filtered, "", ""},
		{"a prometheus rule", "up_time", matching, "metrics[0]", ""},
		{"a rule by expression", "go_gc_duration_seconds_count", matching, "metrics[1]", "expression matches"},
		{"no rule's expression", "go_threads", matching, "", ""},
		{"a script's plain name", "a_total", plain, "transform.script", ""},
		{"another of its names", "b", plain, "transform.script", ""},
		{"none of its names", "c", plain, "", ""},
		{"a name it may build", "x_y", built, "transform.script", "the script chooses"},
		{"a name it may append", "c", appended, "transform.script", "the script chooses"},
	} {
		got, ok := MetricSource(&test.c, test.name)
		if ok != (test.by != "") || got.By != test.by || ok && got.Sure != (test.note == "") || !strings.Contains(got.Note, test.note) {
			t.Errorf("%s, %q: %+v, %v", test.what, test.name, got, ok)
		}
	}
	if got, _ := MetricSource(&passing, "node_x"); got.Read != "x" {
		t.Errorf("the name read is %q", got.Read)
	}
	if got, _ := MetricSource(&filtered, "load_sum"); got.Read != "node_load1_sum" {
		t.Errorf("the renamed name read is %q", got.Read)
	}
}
