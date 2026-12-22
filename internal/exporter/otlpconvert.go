package exporter

import (
	"maps"
	"math"
	"strconv"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// otlpPayloadPoints is how many data points a payload carries.
func otlpPayloadPoints(payload otlpPayload) int {
	n := 0
	for r := range payload.ResourceMetrics {
		for _, scope := range payload.ResourceMetrics[r].ScopeMetrics {
			for m := range scope.Metrics {
				n += otlpMetricPoints(scope.Metrics[m])
			}
		}
	}
	return n
}

// otlpMetricPoints is how many data points a metric has.
func otlpMetricPoints(m otlpMetric) int {
	switch {
	case m.ExponentialHistogram != nil:
		return len(m.ExponentialHistogram.DataPoints)
	case m.Histogram != nil:
		return len(m.Histogram.DataPoints)
	case m.Summary != nil:
		return len(m.Summary.DataPoints)
	case m.Sum != nil:
		return len(m.Sum.DataPoints)
	case m.Gauge != nil:
		return len(m.Gauge.DataPoints)
	}
	return 0
}

// otlpMetricPoint is the j'th data point of a metric.
func otlpMetricPoint(m otlpMetric, j int) any {
	switch {
	case m.ExponentialHistogram != nil:
		return m.ExponentialHistogram.DataPoints[j]
	case m.Histogram != nil:
		return m.Histogram.DataPoints[j]
	case m.Summary != nil:
		return m.Summary.DataPoints[j]
	case m.Sum != nil:
		return m.Sum.DataPoints[j]
	}
	return m.Gauge.DataPoints[j]
}

// otlpMetricPart is a metric with its data points from up to to alone: none,
// written [], for from equal to to.
func otlpMetricPart(m otlpMetric, from, to int) otlpMetric {
	switch {
	case m.ExponentialHistogram != nil:
		h := *m.ExponentialHistogram
		h.DataPoints = h.DataPoints[from:to:to]
		m.ExponentialHistogram = &h
	case m.Histogram != nil:
		h := *m.Histogram
		h.DataPoints = h.DataPoints[from:to:to]
		m.Histogram = &h
	case m.Summary != nil:
		summary := *m.Summary
		summary.DataPoints = summary.DataPoints[from:to:to]
		m.Summary = &summary
	case m.Sum != nil:
		sum := *m.Sum
		sum.DataPoints = sum.DataPoints[from:to:to]
		m.Sum = &sum
	case m.Gauge != nil:
		gauge := *m.Gauge
		gauge.DataPoints = gauge.DataPoints[from:to:to]
		m.Gauge = &gauge
	}
	return m
}

func otlpAttributesForLabels(labels map[string]string) []otlpAttribute {
	out := make([]otlpAttribute, 0, len(labels))
	for _, k := range model.SortedKeys(labels) {
		out = append(out, otlpAttribute{Key: k, Value: otlpValue{StringValue: labels[k]}})
	}
	return out
}

// otlpPoints converts a metric set to OTLP metrics. Series of one family
// become the data points of one metric, in the order the family first
// appears: a gauge, a monotonic cumulative sum for a counter, a non-monotonic
// one for an OpenMetrics info or stateset, a cumulative histogram, or a
// summary. start gives a cumulative point its start time; nil omits it.
//
// Some families have a series with values their type does not allow
// (typedValues): a counter that is NaN or negative, a histogram whose bucket
// counts fall or whose +Inf bucket and _count differ, a summary with a
// quantile of 1.5. Such a family cannot be a monotonic sum, histogram or
// summary in OTLP either: a bucket's own count would be negative, a histogram
// point has one count, and OTLP quantiles lie within 0 to 1 and are not
// negative as OpenMetrics' are. It is exported as gauges under its samples'
// names, with the series and values the exposition formats write. That is
// OTLP's form of OpenMetrics' unknown, which such a family is written as
// there (planOpenMetrics). Every point is then valid, none left out.
//
// It converts the series as the set holds them. own is where the exporter's
// own series begin in the set, after the series that waited in the queue
// (exportOTLP). keep, when set, is called for every point before it is made,
// with the point's series (by its place in the set), the name the exposition
// writes the point under, and the name, kind and attributes it would be
// exported with. A point keep refuses is left out, and its series' start time
// is not requested.
//
// shared reports that two points of the result may be the same to a receiver
// (one metric's, with the same attributes), or that a name is two metrics of
// different kinds in it. otlpMetricsWith then examines it. shared is decided
// without looking at any point's attributes, only at where a metric's points
// come from. Series of one name and type that follow each other in the set
// form a run. Series of a run differ in their labels, as the keys they waited
// under and the exporter's own series do. So a metric whose points all come
// from one run, each exported under its series' own name with its labels as
// attributes, has no two alike. shared is set where a metric gets a point
// from a second run, where a name is exported as a second kind, and where a
// histogram or summary is exported as gauges under its samples' names, with
// le or quantile among the attributes.
func otlpPoints(set model.MetricSet, own int, otel bool, now string, start func(m model.Metric, at string) string, keep func(series int, source, name string, shape otlpShape, attributes []otlpAttribute) bool) (out []otlpMetric, shared bool) {
	// Where the metric of a name is in out, and the run that made it.
	type place struct{ at, run int }
	index := map[string]place{}
	run := 0
	// metric is the metric of a name and a shape that a point is added to.
	// A name first seen, or reused with another kind or unit, is a new
	// metric, so points of different shapes are never mixed in one.
	metric := func(name, help string, shape otlpShape) *otlpMetric {
		p, seen := index[name]
		if seen && otlpKind(out[p.at]) == shape.kind && out[p.at].Unit == shape.unit {
			shared = shared || p.run != run
			return &out[p.at]
		}
		shared = shared || seen
		index[name] = place{at: len(out), run: run}
		out = append(out, newOTLPMetric(name, help, shape))
		return &out[len(out)-1]
	}
	untyped := untypedFamilies(set)
	var e expositionWriter
	for i, m := range set.Metrics {
		if i == 0 || i == own || m.Name != set.Metrics[i-1].Name || m.Type != set.Metrics[i-1].Type {
			run++
		}
		at := now
		if m.Timestamp != nil {
			at = otlpPointTime(*m.Timestamp)
		}
		attributes := otlpAttributesForLabels(m.Labels)
		// gaugeOf adds a gauge's point, which the exposition writes under
		// source.
		gaugeOf := func(source, name, unit string, attributes []otlpAttribute, value float64) {
			shape := otlpShape{kind: otlpKindGauge, unit: unit}
			if keep != nil && !keep(i, source, name, shape, attributes) {
				return
			}
			v := otlpDouble(value)
			g := metric(name, m.Help, shape).Gauge
			g.DataPoints = append(g.DataPoints, otlpNumberDataPoint{Attributes: attributes, TimeUnixNano: at, AsDouble: &v})
		}
		// gauge adds the point of a sample of a family exported as gauges,
		// which keeps the name the exposition writes it under, and has no
		// unit, whatever otlp.metric_names says.
		gauge := func(name string, attributes []otlpAttribute, value float64) {
			gaugeOf(name, name, "", attributes, value)
		}
		kind := otlpKindOf(m)
		if kind != otlpKindGauge && untyped[m.Name] {
			// The lines the text format writes for the series, each a gauge.
			shared = shared || kind != otlpKindSum
			e.untypedGauges(m, kind, attributes, gauge)
			continue
		}
		name, unit := otlpNameOf(m.Name, kind, otel)
		if unit == "" {
			unit = otlpUnitCode(m.Unit())
		}
		shape := otlpShape{kind: kind, unit: unit}
		if keep != nil && kind != otlpKindGauge && !keep(i, m.Name, name, shape, attributes) {
			continue
		}
		if kind == otlpKindGauge {
			gaugeOf(m.Name, name, unit, attributes, m.Value)
			continue
		}
		startAt := ""
		switch {
		case !otlpStarts(kind):
		case m.Created != 0:
			// One of the exporter's own series, which says when it began to
			// count (selfcreated.go).
			startAt = strconv.FormatInt(m.Created*int64(time.Millisecond), 10)
		case start != nil:
			startAt = start(m, at)
		}
		addOTLPPoint(metric(name, m.Help, shape), kind, m, attributes, at, startAt)
	}
	return out, shared
}

// addOTLPPoint adds the point of m to metric, of kind, any but a gauge:
// taken at at, counted from startAt where the kind has a start.
func addOTLPPoint(metric *otlpMetric, kind int, m model.Metric, attributes []otlpAttribute, at, startAt string) {
	switch kind {
	case otlpKindExponentialHistogram:
		point := otlpExponentialHistogramPoint(m, attributes, at)
		point.StartTimeUnixNano = startAt
		metric.ExponentialHistogram.DataPoints = append(metric.ExponentialHistogram.DataPoints, point)
	case otlpKindHistogram:
		point := otlpHistogramPoint(m, attributes, at)
		point.StartTimeUnixNano = startAt
		metric.Histogram.DataPoints = append(metric.Histogram.DataPoints, point)
	case otlpKindSummary:
		point := otlpSummaryPoint(m, attributes, at)
		point.StartTimeUnixNano = startAt
		metric.Summary.DataPoints = append(metric.Summary.DataPoints, point)
	case otlpKindSum:
		v := otlpDouble(m.Value)
		point := otlpNumberDataPoint{Attributes: attributes, StartTimeUnixNano: startAt, TimeUnixNano: at, AsDouble: &v}
		if m.Exemplar != nil && m.Type == model.CounterMetricType {
			point.Exemplars = []otlpExemplar{otlpExemplarOf(m.Exemplar, at)}
		}
		metric.Sum.DataPoints = append(metric.Sum.DataPoints, point)
	case otlpKindUpDownSum:
		v := otlpDouble(m.Value)
		metric.Sum.DataPoints = append(metric.Sum.DataPoints, otlpNumberDataPoint{Attributes: attributes, TimeUnixNano: at, AsDouble: &v})
	}
}

// untypedGauges adds, with gauge, the points of the lines the text format
// writes for a series of a family exported as gauges: a histogram's buckets,
// sum and count, a summary's quantiles, sum and count, or the one value.
func (e *expositionWriter) untypedGauges(m model.Metric, kind int, attributes []otlpAttribute, gauge func(name string, attributes []otlpAttribute, value float64)) {
	switch kind {
	case otlpKindHistogram:
		for _, b := range e.ascendingBuckets(m.Histogram.Buckets) {
			if !math.IsInf(b.UpperBound, 1) {
				gauge(m.Name+"_bucket", otlpAttributesWith(m.Labels, "le", strconv.FormatFloat(b.UpperBound, 'g', -1, 64)), float64(b.CumulativeCount))
			}
		}
		if inf, has := m.Histogram.InfBucket(); has {
			gauge(m.Name+"_bucket", otlpAttributesWith(m.Labels, "le", "+Inf"), float64(inf))
		}
		if !m.Histogram.NoSum {
			gauge(m.Name+"_sum", attributes, m.Histogram.Sum)
		}
		if !m.Histogram.NoCount {
			gauge(m.Name+"_count", attributes, float64(m.Histogram.Count))
		}
	case otlpKindSummary:
		for _, q := range e.ascendingQuantiles(m.Summary.Quantiles) {
			gauge(m.Name, otlpAttributesWith(m.Labels, "quantile", strconv.FormatFloat(q.Quantile, 'g', -1, 64)), q.Value)
		}
		if !m.Summary.NoSum {
			gauge(m.Name+"_sum", attributes, m.Summary.Sum)
		}
		if !m.Summary.NoCount {
			gauge(m.Name+"_count", attributes, float64(m.Summary.Count))
		}
	default:
		gauge(m.Name, attributes, m.Value)
	}
}

// untypedFamilies returns the names of a set's families that have a series
// whose values its type does not allow (typedValues). These are exported as
// gauges. It is nil when there are none, as nearly always. The decision is
// per family, as in OpenMetrics, so that a name is one kind of metric in an
// export.
func untypedFamilies(set model.MetricSet) map[string]bool {
	var untyped map[string]bool
	for _, m := range set.Metrics {
		if !typedValues(m) {
			if untyped == nil {
				untyped = map[string]bool{}
			}
			untyped[m.Name] = true
		}
	}
	return untyped
}

// otlpAttributesWith is otlpAttributesForLabels with one more attribute, a
// bucket's le or a quantile, set over a label of that name, as the
// exposition writes it.
func otlpAttributesWith(labels map[string]string, name, value string) []otlpAttribute {
	with := make(map[string]string, len(labels)+1)
	maps.Copy(with, labels)
	with[name] = value
	return otlpAttributesForLabels(with)
}

const (
	otlpKindGauge = iota
	otlpKindSum
	otlpKindHistogram
	otlpKindSummary
	otlpKindExponentialHistogram
	// otlpKindUpDownSum is a non-monotonic sum: a gauge an OpenMetrics
	// target wrote as an info or a stateset, as OpenTelemetry's Prometheus
	// compatibility exports them.
	otlpKindUpDownSum
)

// otlpKindNames are the kinds as a log line names them.
var otlpKindNames = [...]string{otlpKindGauge: "gauge", otlpKindSum: "sum", otlpKindHistogram: "histogram", otlpKindSummary: "summary", otlpKindExponentialHistogram: "exponential histogram", otlpKindUpDownSum: "non-monotonic sum"}

// otlpStarts reports whether a point of kind carries a start time: a
// counter's sum, a histogram and a summary, which count up from it. A gauge
// and a non-monotonic sum go up and down, so a reset cannot be told from
// their values, and they have none.
func otlpStarts(kind int) bool {
	return kind != otlpKindGauge && kind != otlpKindUpDownSum
}

// otlpKindOf is the OTLP kind a metric is exported as. A histogram or summary
// type without its data is exported as a gauge of its value. A gauge read
// from an OpenMetrics info or stateset family (model.GaugeKind) is a
// non-monotonic sum, whatever its values, as OpenTelemetry's Prometheus
// compatibility has it, so that a family's series are of one kind.
func otlpKindOf(m model.Metric) int {
	switch {
	case m.Type == model.GaugeMetricType && m.Kind() != "":
		return otlpKindUpDownSum
	case m.Type == model.HistogramMetricType && m.Histogram != nil && m.Histogram.Exponential != nil:
		return otlpKindExponentialHistogram
	case m.Type == model.HistogramMetricType && m.Histogram != nil:
		return otlpKindHistogram
	case m.Type == model.SummaryMetricType && m.Summary != nil:
		return otlpKindSummary
	case m.Type == model.CounterMetricType:
		return otlpKindSum
	}
	return otlpKindGauge
}

func otlpKind(m otlpMetric) int {
	switch {
	case m.ExponentialHistogram != nil:
		return otlpKindExponentialHistogram
	case m.Histogram != nil:
		return otlpKindHistogram
	case m.Summary != nil:
		return otlpKindSummary
	case m.Sum != nil && !m.Sum.IsMonotonic:
		return otlpKindUpDownSum
	case m.Sum != nil:
		return otlpKindSum
	}
	return otlpKindGauge
}

func newOTLPMetric(name, help string, shape otlpShape) otlpMetric {
	out := otlpMetric{Name: name, Description: help, Unit: shape.unit}
	switch shape.kind {
	case otlpKindExponentialHistogram:
		out.ExponentialHistogram = &otlpExponentialHistogram{AggregationTemporality: otlpCumulative}
	case otlpKindHistogram:
		out.Histogram = &otlpHistogram{AggregationTemporality: otlpCumulative}
	case otlpKindSummary:
		out.Summary = &otlpSummary{}
	case otlpKindSum:
		out.Sum = &otlpSum{AggregationTemporality: otlpCumulative, IsMonotonic: true}
	case otlpKindUpDownSum:
		out.Sum = &otlpSum{AggregationTemporality: otlpCumulative}
	default:
		out.Gauge = &otlpGauge{}
	}
	return out
}

// otlpHistogramPoint turns Prometheus's cumulative buckets into OTLP's
// per-bucket counts, in ascending order of bounds, whatever order the
// source had them in. The +Inf bucket, if present, is not a bound: the
// count above the highest finite bound is the count minus the last finite
// bucket's cumulative count. The histogram's values are allowed by its type
// (typedValues): its bounds are numbers, its +Inf bucket's count is its
// _count where it has both, and its cumulative counts never fall, up to that
// count. So each bucket's own count is its cumulative count minus the one
// before, and they add up to the count, as OTLP requires.
func otlpHistogramPoint(m model.Metric, attributes []otlpAttribute, at string) otlpHistogramDataPoint {
	h := m.Histogram
	var e expositionWriter
	buckets := e.ascendingBuckets(h.Buckets)
	count, _ := h.InfBucket()
	point := otlpHistogramDataPoint{
		Attributes:     attributes,
		TimeUnixNano:   at,
		Count:          strconv.FormatUint(count, 10),
		BucketCounts:   make([]string, 0, len(buckets)+1),
		ExplicitBounds: make([]otlpDouble, 0, len(buckets)),
	}
	// OTLP's sum is optional, so a histogram read without a _sum is sent
	// without one rather than with a sum of 0.
	if !h.NoSum {
		sum := otlpDouble(h.Sum)
		point.Sum = &sum
	}
	var previous uint64
	for _, b := range buckets {
		if math.IsInf(b.UpperBound, 1) {
			continue
		}
		point.ExplicitBounds = append(point.ExplicitBounds, otlpDouble(b.UpperBound))
		point.BucketCounts = append(point.BucketCounts, strconv.FormatUint(b.CumulativeCount-previous, 10))
		previous = b.CumulativeCount
	}
	point.BucketCounts = append(point.BucketCounts, strconv.FormatUint(count-previous, 10))
	point.Exemplars = otlpExemplars(h, at)
	return point
}

// otlpExponentialHistogramPoint is a histogram's exponential buckets as an
// OTLP point, at the scale they were recorded at: OTLP takes every scale from
// -10 to 20, and the recorder keeps them within 160 buckets.
func otlpExponentialHistogramPoint(m model.Metric, attributes []otlpAttribute, at string) otlpExponentialHistogramDataPoint {
	h, x := m.Histogram, m.Histogram.Exponential
	sum := otlpDouble(h.Sum)
	point := otlpExponentialHistogramDataPoint{
		Attributes:   attributes,
		TimeUnixNano: at,
		Count:        strconv.FormatUint(h.Count, 10),
		Sum:          &sum,
		Scale:        x.Scale,
		ZeroCount:    strconv.FormatUint(x.ZeroCount, 10),
		Positive:     otlpExponentialSet{Offset: x.Offset, BucketCounts: make([]string, 0, len(x.Counts))},
	}
	for _, count := range x.Counts {
		point.Positive.BucketCounts = append(point.Positive.BucketCounts, strconv.FormatUint(count, 10))
	}
	if h.Count > 0 {
		low, high := otlpDouble(x.Min), otlpDouble(x.Max)
		point.Min, point.Max = &low, &high
	}
	point.Exemplars = otlpExemplars(h, at)
	return point
}

// otlpSummaryPoint is a summary as an OTLP point. OTLP's summary has no way
// to leave out its count or its sum, which a field left unset is 0 of, so a
// summary read without a _count or a _sum is sent with 0 for it.
func otlpSummaryPoint(m model.Metric, attributes []otlpAttribute, at string) otlpSummaryDataPoint {
	s := m.Summary
	point := otlpSummaryDataPoint{Attributes: attributes, TimeUnixNano: at, Count: "0"}
	if !s.NoCount {
		point.Count = strconv.FormatUint(s.Count, 10)
	}
	if !s.NoSum {
		point.Sum = otlpDouble(s.Sum)
	}
	var e expositionWriter
	for _, q := range e.ascendingQuantiles(s.Quantiles) {
		point.QuantileValues = append(point.QuantileValues, otlpQuantileValue{Quantile: otlpDouble(q.Quantile), Value: otlpDouble(q.Value)})
	}
	return point
}
