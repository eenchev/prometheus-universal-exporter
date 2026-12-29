package exporter

import (
	"cmp"
	"encoding/binary"
	"slices"
	"time"
	"unique"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The latest result of every static target is held until its next scrape, and
// an exporter may have tens of thousands of targets, millions of series. As
// model.Metric, each series takes over a hundred bytes and its label map
// several hundred more. So a result is held in a form made for that:
//
//   - The labels all of a target's series carry, static_target and the
//     target's own, are held once for the target.
//   - What the same series of another target, or of the next scrape, has too,
//     is held once for the process (package unique): a family's name, type and
//     help, and the labels a series has besides the target's.
//   - What few series have, a timestamp, an exemplar, buckets or quantiles, is
//     apart.
//
// A plain series then takes 24 bytes. The endpoint writes its answer from this
// form (staticview.go); metricSet turns it back into the series it was made
// from. A storedResult never changes: reads and the next scrape share it.
type storedResult struct {
	name string
	// shared are the labels every series carries, by name in order, except
	// a series whose own labels are whole (ownLabels).
	shared   []labelPair
	families []storedFamily
	series   []storedSeries
	// fetched is when the data came from the target, for the series of its
	// age (resultAgeMetric), and zero for a result without one.
	fetched time.Time
	// utf8Names says a metric or label name is not classic.
	utf8Names bool
}

type labelPair struct{ name, value string }

func compareLabelPairs(a, b labelPair) int { return cmp.Compare(a.name, b.name) }

// familyInfo is what the series of a family have in common.
type familyInfo struct {
	name, help string
	typ        model.MetricType
	// openMetrics says openMetricsInfo is there: a series may have an empty
	// one.
	openMetrics     bool
	openMetricsInfo model.OpenMetricsFamily
}

func familyInfoOf(m *model.Metric) familyInfo {
	info := familyInfo{name: m.Name, help: m.Help, typ: m.Type}
	if m.OpenMetrics != nil {
		info.openMetrics, info.openMetricsInfo = true, *m.OpenMetrics
	}
	return info
}

// storedFamily is consecutive series of one family, up to series[end], the
// first after those of the family before it.
type storedFamily struct {
	info unique.Handle[familyInfo]
	end  int
	// unfit and offKind say that a series cannot be of the family's type, or
	// of its kind of gauge, in OpenMetrics (openMetricsUnfit, gaugeOfKind).
	unfit, offKind bool
}

type storedSeries struct {
	own   unique.Handle[string]
	value float64
	more  *storedMore
}

// storedMore is what few series have.
type storedMore struct {
	timestamp *int64
	histogram *model.Histogram
	summary   *model.Summary
	created   int64
	exemplar  *model.Exemplar
}

// storeStaticResult is set, the result of the target named name with labels,
// in the form it is held in. Every series is labelled static_target with the
// name, over any label of that name it had. set is left alone.
func storeStaticResult(name string, labels map[string]string, set *model.MetricSet, fetched time.Time) *storedResult {
	r := &storedResult{name: name, fetched: fetched, shared: make([]labelPair, 0, len(labels)+1), series: make([]storedSeries, 0, len(set.Metrics))}
	r.shared = append(r.shared, labelPair{config.StaticTargetLabel, name})
	for k, v := range labels {
		// A label written "" is the label left out (withTargetLabels).
		if v != "" && k != config.StaticTargetLabel {
			r.shared = append(r.shared, labelPair{k, v})
			r.utf8Names = r.utf8Names || !model.ValidLabelName(k)
		}
	}
	slices.SortFunc(r.shared, compareLabelPairs)
	var (
		own  ownLabels
		last familyInfo
	)
	for _, i := range seriesByFamily(set) {
		m := &set.Metrics[i]
		if info := familyInfoOf(m); len(r.families) == 0 || info != last {
			last = info
			r.families = append(r.families, storedFamily{info: unique.Make(info)})
			r.utf8Names = r.utf8Names || !model.ValidMetricName(m.Name)
		}
		stored := storedSeries{own: own.of(m.Labels, labels, r), value: m.Value}
		if m.Timestamp != nil || m.Histogram != nil || m.Summary != nil || m.Created != 0 || m.Exemplar != nil {
			stored.more = &storedMore{timestamp: m.Timestamp, histogram: m.Histogram, summary: m.Summary, created: m.Created, exemplar: m.Exemplar}
		}
		r.series = append(r.series, stored)
		f := &r.families[len(r.families)-1]
		f.end = len(r.series)
		f.unfit = f.unfit || openMetricsUnfit(m)
		f.offKind = f.offKind || !gaugeOfKind(*m)
	}
	r.families = slices.Clip(r.families)
	return r
}

// ownLabels writes the labels a series has besides those its target's series
// share, as one text: a byte, then each label by name in order, name and
// value each after its length. The byte is ownWhole for a series that lacks a
// shared label or has another value for it, as one that the collector gave a
// label of the target's: the text then has all its labels.
type ownLabels struct {
	pairs []labelPair
	text  []byte
}

const (
	ownBesideShared = 0
	ownWhole        = 1
)

func (o *ownLabels) of(series, target map[string]string, r *storedResult) unique.Handle[string] {
	o.pairs = o.pairs[:0]
	shared := 1
	for k, v := range series {
		if k == config.StaticTargetLabel {
			continue
		}
		if v != "" && len(target) > 0 {
			if of, has := target[k]; has && of == v {
				shared++
				continue
			}
		}
		o.pairs = append(o.pairs, labelPair{k, v})
	}
	kind := byte(ownBesideShared)
	if shared != len(r.shared) {
		kind = ownWhole
		o.pairs = o.pairs[:0]
		for k, v := range series {
			if k != config.StaticTargetLabel {
				o.pairs = append(o.pairs, labelPair{k, v})
			}
		}
		o.pairs = append(o.pairs, labelPair{config.StaticTargetLabel, r.name})
	}
	slices.SortFunc(o.pairs, compareLabelPairs)
	o.text = append(o.text[:0], kind)
	for _, p := range o.pairs {
		r.utf8Names = r.utf8Names || !model.ValidLabelName(p.name)
		o.text = binary.AppendUvarint(o.text, uint64(len(p.name)))
		o.text = append(o.text, p.name...)
		o.text = binary.AppendUvarint(o.text, uint64(len(p.value)))
		o.text = append(o.text, p.value...)
	}
	return unique.Make(string(o.text))
}

// nextOwn cuts the first name or value off own labels' text.
func nextOwn(text string) (part, rest string) {
	var size uint64
	for i, shift := 0, 0; i < len(text); i, shift = i+1, shift+7 {
		size |= uint64(text[i]&0x7f) << shift
		if text[i] < 0x80 {
			text = text[i+1:]
			break
		}
	}
	return text[:size], text[size:]
}

// labels puts the labels of the i-th series in pairs, by name in order.
func (r *storedResult) labels(pairs []labelPair, i int) []labelPair {
	text := r.series[i].own.Value()
	shared := r.shared
	if text[0] == ownWhole {
		shared = nil
	}
	pairs = pairs[:0]
	for text = text[1:]; text != ""; {
		var p labelPair
		p.name, text = nextOwn(text)
		p.value, text = nextOwn(text)
		for len(shared) > 0 && shared[0].name < p.name {
			pairs, shared = append(pairs, shared[0]), shared[1:]
		}
		pairs = append(pairs, p)
	}
	return append(pairs, shared...)
}

// start is where the series of the family'th family begin.
func (r *storedResult) start(family int) int {
	if family == 0 {
		return 0
	}
	return r.families[family-1].end
}

// metric is the i-th series, of a family with info, without its labels. The
// age of the result's data is as of now, unless now is zero.
func (r *storedResult) metric(info *familyInfo, i int, now time.Time) model.Metric {
	stored := &r.series[i]
	m := model.Metric{Name: info.name, Help: info.help, Type: info.typ, Value: stored.value}
	if info.openMetrics {
		m.OpenMetrics = &info.openMetricsInfo
	}
	if more := stored.more; more != nil {
		m.Timestamp, m.Histogram, m.Summary, m.Created, m.Exemplar = more.timestamp, more.histogram, more.summary, more.created, more.exemplar
	}
	if info.name == resultAgeMetric && !r.fetched.IsZero() && !now.IsZero() {
		m.Value = max(now.Sub(r.fetched).Seconds(), 0)
	}
	return m
}

// appendMetrics appends the series of the family'th family as they were
// before they were stored, each with a label map of its own.
func (r *storedResult) appendMetrics(metrics []model.Metric, family int, now time.Time) []model.Metric {
	info := r.families[family].info.Value()
	var pairs []labelPair
	for i := r.start(family); i < r.families[family].end; i++ {
		m := r.metric(&info, i, now)
		pairs = r.labels(pairs, i)
		m.Labels = make(map[string]string, len(pairs))
		for _, p := range pairs {
			m.Labels[p.name] = p.value
		}
		metrics = append(metrics, m)
	}
	return metrics
}

// metricSet is the series of the result, family by family, its data's age as
// of now, or as stored with a zero now.
func (r *storedResult) metricSet(now time.Time) model.MetricSet {
	var set model.MetricSet
	if r == nil {
		return set
	}
	for f := range r.families {
		set.Metrics = r.appendMetrics(set.Metrics, f, now)
	}
	return set
}
