package transform

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// What a collector's derived entries (derived.go) read of histograms and
// summaries. An entry computes with numbers, and a histogram x has two: the
// x_sum and the x_count it is written with, which an entry reads by those
// names, as it does a summary's. A histogram whole is read by one operation,
// sum with by, which adds its series up into one histogram per set of values
// of the labels, bucket by bucket.

// derivedMayBeHistogram reports whether d's series may be histograms: it is
// one by its type, or a sum with by of a family only a scrape shows the type
// of, which CheckDerived leaves without one.
func derivedMayBeHistogram(d *model.DerivedRule) bool {
	return d.Type == model.HistogramMetricType || d.Type == "" && d.By != nil
}

// derivedHistogramOf finds the entry that may be a histogram written as the
// series named name, as x for x_sum.
func derivedHistogramOf(entries []model.DerivedRule, name string) (index int, ok bool) {
	for i := range entries {
		if e := &entries[i]; e.Name != "" && derivedMayBeHistogram(e) {
			for _, suffix := range model.SeriesSuffixes(model.HistogramMetricType) {
				if name == e.Name+suffix {
					return i, true
				}
			}
		}
	}
	return 0, false
}

// derivedSuffixed splits an operand that is a series of a histogram or a
// summary, one a rule or an earlier entry is known to make, into its name
// and the suffix.
func derivedSuffixed(x *model.Collector, operand string, ruleTypes map[string]model.MetricType, earlier map[string]int) (base, suffix string, ok bool) {
	for _, suffix := range model.SeriesSuffixes(model.HistogramMetricType) {
		base, cut := strings.CutSuffix(operand, suffix)
		if !cut {
			continue
		}
		t := ruleTypes[base]
		if i, isEntry := earlier[base]; isEntry {
			t = x.Derived[i].Type
		}
		return base, suffix, slices.Contains(model.SeriesSuffixes(t), suffix)
	}
	return "", "", false
}

// derivedOperandType is the type of the series operand names, "" where only
// a scrape shows it. A python collector's rule is not what makes its series,
// so its number types say nothing certain.
func derivedOperandType(x *model.Collector, operand string, ruleTypes map[string]model.MetricType, earlier map[string]int) model.MetricType {
	if i, ok := earlier[operand]; ok {
		return x.Derived[i].Type
	}
	if t, ok := ruleTypes[operand]; ok {
		if x.Transform.Type == "python" && len(model.SeriesSuffixes(t)) == 0 {
			return ""
		}
		return t
	}
	if _, _, ok := derivedSuffixed(x, operand, ruleTypes, earlier); ok {
		return model.GaugeMetricType
	}
	return ""
}

// derivedTypeProblem says why d cannot read operand, a family of type t, and
// what to write instead; "" when it can, or when t is not known.
func derivedTypeProblem(d *model.DerivedRule, operand string, t model.MetricType) string {
	switch {
	case t == model.SummaryMetricType && d.By != nil:
		return fmt.Sprintf("%q, a summary, whose quantiles cannot be added up; read %q or %q, which are numbers", operand, operand+"_sum", operand+"_count")
	case t == model.SummaryMetricType:
		return fmt.Sprintf("%q, a summary, which has no one value to compute with; read %q or %q, which are numbers", operand, operand+"_sum", operand+"_count")
	case t == model.HistogramMetricType && d.By == nil:
		return fmt.Sprintf("%q, a histogram, which has no one value to compute with; read %q or %q, which are numbers, or add its series up into one histogram per label with sum: [%s] and by", operand, operand+"_sum", operand+"_count", operand)
	case t == model.HistogramMetricType && d.Type != "" && d.Type != model.HistogramMetricType:
		return fmt.Sprintf("%q, a histogram, so its sum is a histogram and not a %s; take type out, or read %q or %q, which are numbers", operand, d.Type, operand+"_sum", operand+"_count")
	case t != "" && t != model.HistogramMetricType && d.Type == model.HistogramMetricType:
		return fmt.Sprintf("%q, whose series are numbers, so its sum is not a histogram; take type out, or set it to gauge, counter or untyped", operand)
	}
	return ""
}

// derivedBucketAdvice goes on after the operand that names the buckets of
// the histogram base.
func derivedBucketAdvice(base string) string {
	return fmt.Sprintf("the buckets of the histogram %q, which an entry does not read by themselves; read %q or %q, or add the histogram up with sum: [%s] and by", base, base+"_sum", base+"_count", base)
}

// derivedSuffixTaken is derivedTaken of a histogram that would be written as
// series of a name the scrape's series have; nil for any other entry.
func derivedSuffixTaken(d *model.DerivedRule, series []model.Metric, taken map[string]bool) error {
	if d.Hidden || len(series) == 0 {
		return nil
	}
	for _, suffix := range model.SeriesSuffixes(series[0].Type) {
		if taken[d.Name+suffix] {
			return fmt.Errorf("derived %q is a histogram, which is written as %q too, the name of a family the scrape's series have already; give the entry another name", d.Name, d.Name+suffix)
		}
	}
	return nil
}

// shareSuffixed gives the later entries the series that d's histograms are
// written as, where they read them, and takes those names where d is
// exported, so that no later entry is exported under one.
func shareSuffixed(d *model.DerivedRule, series []model.Metric, families map[string][]model.Metric, taken map[string]bool) {
	if len(series) == 0 {
		return
	}
	for _, suffix := range model.SeriesSuffixes(series[0].Type) {
		name := d.Name + suffix
		if _, read := families[name]; read {
			var family []model.Metric
			for i := range series {
				family = appendSuffixed(family, &series[i], suffix)
			}
			families[name] = family
		}
		if _, exported := taken[name]; exported && !d.Hidden {
			taken[name] = true
		}
	}
}

// appendSuffixed appends to family what the histogram or summary m is
// written as under its name and suffix: its sum or its count, unless its
// source gave none. For _bucket it is m itself, under its own name, by which
// deriveEntry tells that an entry asks for buckets and says so.
func appendSuffixed(family []model.Metric, m *model.Metric, suffix string) []model.Metric {
	if suffix == "_bucket" {
		return append(family, *m)
	}
	var sum float64
	var count uint64
	var noSum, noCount bool
	switch {
	case m.Histogram != nil:
		sum, count, noSum, noCount = m.Histogram.Sum, m.Histogram.Count, m.Histogram.NoSum, m.Histogram.NoCount
	case m.Summary != nil:
		sum, count, noSum, noCount = m.Summary.Sum, m.Summary.Count, m.Summary.NoSum, m.Summary.NoCount
	default:
		return family
	}
	value, missing := sum, noSum
	if suffix == "_count" {
		value, missing = float64(count), noCount
	}
	if missing {
		return family
	}
	return append(family, model.Metric{Name: m.Name + suffix, Type: model.GaugeMetricType, Value: value, Labels: m.Labels})
}

// addHistogramsUp adds the histograms of family up into one for each set of
// values of the labels d's by keeps: each bucket, the sum and the count.
//
// Only histograms of the same bounds can be added up. Where one lacks a
// bound another has, how many of its observations were under that bound is
// unknown, and any number written for it would be wrong. So a set whose
// histograms differ makes no series, the others make theirs, and the error
// says so. A sum or a count one histogram of a set does not have is left out
// of the result, as it would count only a part, and so is a sum that is not
// finite. Exemplars are not carried over.
func addHistogramsUp(d *model.DerivedRule, family []model.Metric) ([]model.Metric, error) {
	type total struct {
		bounds    []float64
		histogram *model.Histogram
		inf       uint64
		noInf     bool
		differs   bool
	}
	groups := groupsBy{by: *d.By, index: map[string]int{}}
	var totals []*total
	var err error
	for i := range family {
		h := family[i].Histogram
		if h == nil {
			continue
		}
		buckets := finiteBuckets(h)
		at := groups.of(&family[i])
		if at == len(totals) {
			bounds := make([]float64, len(buckets))
			own := make([]model.Bucket, len(buckets), len(buckets)+1)
			for j, b := range buckets {
				bounds[j], own[j].UpperBound = b.UpperBound, b.UpperBound
			}
			totals = append(totals, &total{bounds: bounds, histogram: &model.Histogram{Buckets: own}})
		}
		t := totals[at]
		if t.differs {
			continue
		}
		if !slices.EqualFunc(t.bounds, buckets, func(bound float64, b model.Bucket) bool { return bound == b.UpperBound }) {
			t.differs = true
			if err == nil {
				err = fmt.Errorf("derived sum adds up %q, whose histograms have different buckets (one has le=%q and another has not), so those of one set of by labels cannot be added up and are left out; give them the same buckets, or add to by a label that tells them apart", family[i].Name, differingBound(t.bounds, buckets))
			}
			continue
		}
		for j, b := range buckets {
			t.histogram.Buckets[j].CumulativeCount += b.CumulativeCount
		}
		inf, hasInf := h.InfBucket()
		t.inf += inf
		t.noInf = t.noInf || !hasInf
		t.histogram.Sum += h.Sum
		t.histogram.Count += h.Count
		t.histogram.NoSum = t.histogram.NoSum || h.NoSum
		t.histogram.NoCount = t.histogram.NoCount || h.NoCount
	}
	var out []model.Metric
	for i, t := range totals {
		if t.differs {
			continue
		}
		h := t.histogram
		if h.NoSum || math.IsNaN(h.Sum) || math.IsInf(h.Sum, 0) {
			h.Sum, h.NoSum = 0, true
		}
		if h.NoCount {
			h.Count = 0
		}
		if !t.noInf {
			h.Buckets = append(h.Buckets, model.Bucket{UpperBound: math.Inf(1), CumulativeCount: t.inf})
			if h.NoCount {
				h.Count = t.inf
			}
		}
		out = append(out, model.Metric{Name: d.Name, Help: d.Description, Type: model.HistogramMetricType, Labels: groups.labels[i], Histogram: h})
	}
	return out, err
}

// finiteBuckets are h's buckets but that of +Inf, which InfBucket gives, in
// the order of their bounds: h's own slice where it is that already, so the
// caller must not write to it.
func finiteBuckets(h *model.Histogram) []model.Bucket {
	buckets := h.Buckets
	if n := len(buckets); n > 0 && math.IsInf(buckets[n-1].UpperBound, 1) {
		buckets = buckets[:n-1]
	}
	if slices.ContainsFunc(buckets, func(b model.Bucket) bool { return math.IsInf(b.UpperBound, 1) }) {
		buckets = slices.DeleteFunc(slices.Clone(buckets), func(b model.Bucket) bool { return math.IsInf(b.UpperBound, 1) })
	}
	byBound := func(a, b model.Bucket) int { return cmp.Compare(a.UpperBound, b.UpperBound) }
	if !slices.IsSortedFunc(buckets, byBound) {
		buckets = slices.Clone(buckets)
		slices.SortFunc(buckets, byBound)
	}
	return buckets
}

// differingBound is the lowest bound that only one of the two has, both in
// order, as le writes it.
func differingBound(bounds []float64, buckets []model.Bucket) string {
	for i := 0; ; i++ {
		switch {
		case i >= len(bounds):
			return formatLE(buckets[i].UpperBound)
		case i >= len(buckets):
			return formatLE(bounds[i])
		case bounds[i] != buckets[i].UpperBound:
			return formatLE(min(bounds[i], buckets[i].UpperBound))
		}
	}
}

func formatLE(bound float64) string { return strconv.FormatFloat(bound, 'g', -1, 64) }
