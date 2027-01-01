package transform

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

func passThrough(t *testing.T, derived ...model.DerivedRule) model.Collector {
	t.Helper()
	c := model.Collector{Name: "node", Decoder: model.DecoderConfig{Type: "prometheus"}, Transform: model.TransformConfig{Type: "prometheus"}, Derived: derived}
	if err := CheckDerived(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

// histogramLines writes each histogram series of name in one line: its labels, its
// buckets, its sum and its count, - for one it does not have.
func histogramLines(set *model.MetricSet, name string) []string {
	var lines []string
	for _, m := range set.Metrics {
		if m.Name != name || m.Histogram == nil {
			continue
		}
		parts := []string{fmt.Sprint(m.Labels)}
		for _, b := range m.Histogram.Buckets {
			parts = append(parts, fmt.Sprintf("%g:%d", b.UpperBound, b.CumulativeCount))
		}
		sum, count := fmt.Sprint(m.Histogram.Sum), strconv.FormatUint(m.Histogram.Count, 10)
		if m.Histogram.NoSum {
			sum = "-"
		}
		if m.Histogram.NoCount {
			count = "-"
		}
		lines = append(lines, strings.Join(parts, " ")+" sum "+sum+" count "+count)
	}
	return lines
}

func expositionHistogram(labels string, one, inf int, sum string) string {
	return fmt.Sprintf("h_bucket{%[1]s,le=\"1\"} %[2]d\nh_bucket{%[1]s,le=\"+Inf\"} %[3]d\nh_sum{%[1]s} %[4]s\nh_count{%[1]s} %[3]d\n", labels, one, inf, sum)
}

// An entry reads the sum and the count of a histogram and of a summary the
// target has, and those of a histogram an earlier entry added up; the
// average of one that counted nothing is no series.
func TestDerivedEntriesReadSumsAndCounts(t *testing.T) {
	c := passThrough(t,
		model.DerivedRule{Name: "average", Ratio: []string{"h_sum", "h_count"}},
		model.DerivedRule{Name: "summary_average", Ratio: []string{"s_sum", "s_count"}},
		model.DerivedRule{Name: "merged", Hidden: true, Sum: []string{"h"}, By: by("region")},
		model.DerivedRule{Name: "region_average", Ratio: []string{"merged_sum", "merged_count"}},
		model.DerivedRule{Name: "requests", Sum: []string{"h_count"}, By: by()},
	)
	body := "# TYPE h histogram\n" + expositionHistogram(`pod="a",region="eu"`, 1, 2, "6") + expositionHistogram(`pod="b",region="eu"`, 0, 2, "10") + expositionHistogram(`pod="c",region="us"`, 0, 0, "0") +
		"# TYPE s summary\ns{quantile=\"0.5\"} 1\ns_sum 9\ns_count 3\n"
	set, failures, err := derivedScrape(t, c, body)
	if err != nil || len(failures) != 0 {
		t.Fatal(err, failures)
	}
	wantSeries(t, set, `average{pod="a",region="eu"} 3`, `average{pod="b",region="eu"} 5`, `summary_average{} 3`, `region_average{region="eu"} 4`, `requests{} 4`)
	noSeries(t, set, "merged")
	if lines := seriesLines(set); slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, `average{pod="c"`) || strings.Contains(l, `average{region="us"`)
	}) {
		t.Errorf("an average of nothing: %v", lines)
	}
	if err := set.Validate(model.Limits{}); err != nil {
		t.Error(err)
	}
}

// A histogram's sum by labels adds up each bucket, the sum and the count,
// leaving the target's histograms as they were. A set whose histograms
// differ in their bounds makes none, and is the entry's failure.
func TestADerivedSumAddsHistogramsUpByLabels(t *testing.T) {
	c := passThrough(t, model.DerivedRule{Name: "merged", Description: "All", Sum: []string{"h"}, By: by("region")})
	odd := "h_bucket{pod=\"e\",region=\"us\",le=\"2\"} 1\nh_bucket{pod=\"e\",region=\"us\",le=\"+Inf\"} 1\nh_sum{pod=\"e\",region=\"us\"} 2\nh_count{pod=\"e\",region=\"us\"} 1\n"
	body := "# TYPE h histogram\n" + expositionHistogram(`pod="a",region="eu"`, 1, 2, "6") + expositionHistogram(`pod="b",region="eu"`, 3, 4, "10") +
		expositionHistogram(`pod="c",region="us"`, 1, 1, "1") + odd +
		expositionHistogram(`pod="d",region="nan"`, 1, 1, "NaN") +
		"h_bucket{pod=\"f\",region=\"bare\",le=\"1\"} 1\nh_bucket{pod=\"f\",region=\"bare\",le=\"+Inf\"} 2\n"
	set, failures, err := derivedScrape(t, c, body)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"map[region:eu] 1:4 +Inf:6 sum 16 count 6",
		"map[region:nan] 1:1 +Inf:1 sum - count 1",
		"map[region:bare] 1:1 +Inf:2 sum - count -",
	}
	if got := histogramLines(set, "merged"); !slices.Equal(got, want) {
		t.Errorf("merged\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := histogramLines(set, "h")[0]; got != "map[pod:a region:eu] 1:1 +Inf:2 sum 6 count 2" {
		t.Errorf("the target's own became %s", got)
	}
	if len(failures) != 1 || failures[0].Metric != "merged" || !strings.Contains(failures[0].First.Error(), `different buckets (one has le="1" and another has not)`) {
		t.Errorf("failures %+v", failures)
	}
	if err := set.Validate(model.Limits{}); err != nil {
		t.Error(err)
	}
}

// What only a scrape shows an entry cannot read is the entry's failure, in
// words that say what to read; a sum by labels of numbers stays a gauge.
func TestDerivedEntriesThatCannotReadAHistogramSaySo(t *testing.T) {
	c := passThrough(t,
		model.DerivedRule{Name: "buckets", Sum: []string{"h_bucket"}, By: by()},
		model.DerivedRule{Name: "as_gauge", Type: model.GaugeMetricType, Sum: []string{"h"}, By: by()},
		model.DerivedRule{Name: "quantiles", Sum: []string{"s"}, By: by()},
		model.DerivedRule{Name: "as_histogram", Type: model.HistogramMetricType, Sum: []string{"up"}, By: by()},
		model.DerivedRule{Name: "clash", Sum: []string{"h"}, By: by()},
		model.DerivedRule{Name: "ups", Sum: []string{"up"}, By: by()},
	)
	body := "up 1\nclash_count 1\n# TYPE h histogram\n" + expositionHistogram(`pod="a"`, 1, 2, "6") + "# TYPE s summary\ns{quantile=\"0.5\"} 1\ns_sum 9\ns_count 3\n"
	set, failures, err := derivedScrape(t, c, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := set.Validate(model.Limits{}); err != nil {
		t.Error(err)
	}
	wantSeries(t, set, `ups{} 1`)
	if last := set.Metrics[len(set.Metrics)-1]; last.Type != model.GaugeMetricType {
		t.Errorf("ups is a %s", last.Type)
	}
	want := map[string]string{
		"buckets":      `reads "h_bucket", the buckets of the histogram "h"`,
		"as_gauge":     `take type out, or read "h_sum" or "h_count"`,
		"quantiles":    `whose quantiles cannot be added up; read "s_sum" or "s_count"`,
		"as_histogram": `whose series are numbers`,
		"clash":        `is written as "clash_count" too`,
	}
	if len(failures) != len(want) {
		t.Errorf("%d failures: %+v", len(failures), failures)
	}
	for _, f := range failures {
		if text := want[f.Metric]; text == "" || !strings.Contains(f.First.Error(), text) {
			t.Errorf("%s: %v, want %q", f.Metric, f.First, text)
		}
	}
}

// A rule's own histogram is known at load: its sum by labels is a histogram
// without a type written, and its average is of the current list.
func TestDerivedEntriesOfARulesHistogram(t *testing.T) {
	c := model.Collector{
		Name: "list", Decoder: model.DecoderConfig{Type: "json"}, Transform: model.TransformConfig{Type: "jq"},
		Metrics: []model.MetricRule{{Name: "d", Type: model.HistogramMetricType, Expression: ".[]", ErrorMode: model.ErrorModeLog, Histogram: &model.HistogramRule{Buckets: []float64{1, 5}}}},
		Derived: []model.DerivedRule{{Name: "all", Sum: []string{"d"}, By: by()}, {Name: "average", Ratio: []string{"all_sum", "all_count"}}},
	}
	if err := CheckDerived(&c); err != nil || c.Derived[0].Type != model.HistogramMetricType {
		t.Fatal(err, c.Derived[0].Type)
	}
	set, _, err := derivedScrape(t, c, `[1, 2, 9]`)
	if err != nil {
		t.Fatal(err)
	}
	wantSeries(t, set, `average{} 4`)
	if got := histogramLines(set, "all"); !slices.Equal(got, []string{"map[] 1:1 5:2 +Inf:3 sum 12 count 3"}) {
		t.Errorf("all %v", got)
	}
	if source, ok := MetricSource(&c, "all_bucket"); !ok || source.By != "derived[0]" {
		t.Errorf("all_bucket is from %+v", source)
	}
}

// Bounds are compared in order, whatever order a source wrote them in, and
// the source's buckets stay as they were.
func TestFiniteBucketsAreInOrder(t *testing.T) {
	h := &model.Histogram{Buckets: []model.Bucket{{UpperBound: math.Inf(1), CumulativeCount: 3}, {UpperBound: 2, CumulativeCount: 2}, {UpperBound: 1, CumulativeCount: 1}}}
	got := finiteBuckets(h)
	if len(got) != 2 || got[0].UpperBound != 1 || got[1].UpperBound != 2 || h.Buckets[1].UpperBound != 2 || len(h.Buckets) != 3 {
		t.Fatalf("%v of %v", got, h.Buckets)
	}
}
