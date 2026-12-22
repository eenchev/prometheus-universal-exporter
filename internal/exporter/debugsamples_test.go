package exporter

import (
	"math"
	"strconv"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// debugSample is one row of the Collectors page's series table, as the page
// reads it from a run's series (samplesOf in pages/debug-lib.js):
//
//   - Name: the sample's name, with its suffix for a histogram or summary;
//   - Metric: the name of its metric, which the metric lint's findings name
//     (transform.LintFinding.Metric), so the page puts a finding beside the
//     series it is about;
//   - Type: the metric's type, as its TYPE line says;
//   - Labels: including a bucket's le and a quantile's quantile;
//   - Value: as the text format writes it, including NaN, +Inf and a count's
//     whole number.
type debugSample struct {
	Name   string            `json:"name"`
	Metric string            `json:"metric"`
	Type   string            `json:"type"`
	Labels map[string]string `json:"labels,omitempty"`
	Value  string            `json:"value"`
}

// debugSamples is the rows the page's table should read from the text of
// set: they are made from the set itself, never by parsing the text, so
// that the page's reading is checked against the series and not against
// itself (debuglib_test.go). They are in the order appendMetricSet writes
// them: metric by metric; a histogram's buckets ascending, then its +Inf
// bucket, _sum and _count; a summary's quantiles ascending, then _sum and
// _count.
func debugSamples(set *model.MetricSet) []debugSample {
	var e expositionWriter
	var out []debugSample
	add := func(m model.Metric, suffix, own, ownValue, value string) {
		labels := make(map[string]string, len(m.Labels)+1)
		for k, v := range m.Labels {
			labels[k] = v
		}
		if own != "" {
			labels[own] = ownValue
		}
		if len(labels) == 0 {
			labels = nil
		}
		out = append(out, debugSample{Name: m.Name + suffix, Metric: m.Name, Type: string(m.Type), Labels: labels, Value: value})
	}
	float := func(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
	count := func(n uint64) string { return strconv.FormatUint(n, 10) }
	for _, i := range seriesByFamily(set) {
		m := set.Metrics[i]
		switch {
		case m.Histogram != nil:
			for _, x := range e.ascendingBuckets(m.Histogram.Buckets) {
				if !math.IsInf(x.UpperBound, 1) {
					add(m, "_bucket", "le", float(x.UpperBound), count(x.CumulativeCount))
				}
			}
			if inf, has := m.Histogram.InfBucket(); has {
				add(m, "_bucket", "le", "+Inf", count(inf))
			}
			if !m.Histogram.NoSum {
				add(m, "_sum", "", "", float(m.Histogram.Sum))
			}
			if !m.Histogram.NoCount {
				add(m, "_count", "", "", count(m.Histogram.Count))
			}
		case m.Summary != nil:
			for _, x := range e.ascendingQuantiles(m.Summary.Quantiles) {
				add(m, "", "quantile", float(x.Quantile), float(x.Value))
			}
			if !m.Summary.NoSum {
				add(m, "_sum", "", "", float(m.Summary.Sum))
			}
			if !m.Summary.NoCount {
				add(m, "_count", "", "", count(m.Summary.Count))
			}
		default:
			add(m, "", "", "", float(m.Value))
		}
	}
	return out
}
