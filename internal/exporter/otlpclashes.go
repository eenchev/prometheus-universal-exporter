package exporter

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// otlpNameClash is a name that the writers of one resource export, in one
// export, as metrics of different kinds, or (under otlp.metric_names: otel)
// as the name of metrics with different Prometheus names. The kind the
// latest writer wrote is exported. Points of the other kinds, listed in
// leftOut, are not. Within that kind, the Prometheus name the latest writer
// wrote (source) is exported. Points of the other names, sourcePoints of
// the names in leftOutSources, are not.
type otlpNameClash struct {
	name    string
	kept    otlpShape
	leftOut []otlpShape
	points  int

	source         string
	leftOutSources []string
	sourcePoints   int
}

// otlpPointSources records the series the points of a resource's metrics
// come from: of[m][j] is the place in the resource's set of the series of
// the j'th point of the m'th metric. index and kinds are what otlpPoints
// keeps to find the metric, by name and kind, that a point is added to.
type otlpPointSources struct {
	index  map[string]int
	shapes []otlpShape
	of     [][]int
	// leftOut are the points the export leaves out for another written
	// later, in the order they would have been made, which the Collectors page
	// lists (debugotlp.go).
	leftOut []otlpLeftOutPoint
}

// otlpLeftOutPoint is a point an export leaves out (otlpMetricsWith). It is
// of the series'th series of the resource's set, which the exposition writes
// under source, and is exported as name, with shape and attributes. why
// says which rule left it out.
type otlpLeftOutPoint struct {
	series       int
	source, name string
	shape        otlpShape
	attributes   []otlpAttribute
	why          otlpLeftOutReason
}

// otlpLeftOutReason is which of otlpMetricsWith's rules left a point out.
type otlpLeftOutReason int

const (
	// otlpLeftOutKind: its name is exported as another kind or unit, that
	// of the point of the name written last.
	otlpLeftOutKind otlpLeftOutReason = iota
	// otlpLeftOutName: its name is exported for another Prometheus name,
	// under otlp.metric_names: otel.
	otlpLeftOutName
	// otlpLeftOutReplaced: a point of the same metric with the same
	// attributes was written later.
	otlpLeftOutReplaced
)

// add says that the next point made is of the series'th series, for the
// metric of name and shape, found as otlpPoints finds it.
func (o *otlpPointSources) add(series int, name string, shape otlpShape) {
	at, seen := o.index[name]
	if !seen || o.shapes[at] != shape {
		at = len(o.of)
		o.index[name] = at
		o.shapes = append(o.shapes, shape)
		o.of = append(o.of, nil)
	}
	o.of[at] = append(o.of[at], series)
}

// otlpMetricsWith converts what one resource has in an export to OTLP metrics
// (otlpPoints), as if written by one writer: the series that waited in the
// queue, each with its place in it, and after them the exporter's own, for
// its own resource.
//
// To a receiver, a point belongs to a stream: its resource, its metric (name
// and kind) and its attributes. Each stream has one writer. Two points of one
// stream in a request are one too many: the receiver keeps either, or refuses
// the request. Two metrics of one name and different kinds are a conflict it
// settles as it likes. The queue holds a series once, by its name, type and
// labels (otlpMetricKey), which is not what it is exported as. A gauge and an
// untyped series of one name and labels are one gauge's point twice. So are
// the h_bucket of a histogram h exported as gauges and a gauge h_bucket with
// that le, and a probe series named and labelled like one of the exporter's
// own. A name one probe makes a gauge and another a counter is two metrics of
// one name. One set a probe answers with has none of these
// (MetricSet.Validate); two sets under one resource can. What a series is
// exported as is not known when it is queued: a family is exported as gauges
// when any of its series in the export has values its type does not allow
// (untypedFamilies), and the exporter's own series never wait. So it is
// settled here, where the points are made, by the queue's rule: the later
// replaces the earlier.
//
//   - Of the kinds a name is exported as, the kind of the point written last
//     is exported, and no point of another kind. These are reported, to be
//     logged (logOTLPNameClashes).
//   - Of the Prometheus names a name is exported for, the one of the point
//     written last is exported, and no point of another, among the points of
//     the exported kind. These are reported too. Under otlp.metric_names:
//     otel there can be more than one, where x_seconds and x_seconds_total,
//     or requests and requests_total, are both counters. Two series are one
//     stream only where the exposition writes them under one name. Two that
//     it does not are two series to Prometheus. One metric of the export
//     would merge them where their labels are the same, and a receiver could
//     not tell them apart where they are not.
//   - Of the points of one metric with the same attributes, the one written
//     last is exported, silently, as a later scrape's point replaces a
//     series' point in the queue.
//
// Written last means queued last. The exporter's own series are written after
// every queued one, at the export. Of two written at once, the later in the
// set counts as written last.
//
// Nearly no export has any of this, and it is then built once, as before
// (otlpPoints). Only where that reports that two points may be one are the
// points walked again to find those to leave out, and, if there are any, a
// third time without them. A start time is then requested twice for the same
// point, which gets the same one. A cumulative point left out has still
// counted as a point of its series for the start times, a count the series
// had (otlpStartTimes).
//
// Given sources, it says in them what series each point it makes is of. A
// point is made after keep is asked of it, and only then, so sources are told
// of a point where keep says yes.
func otlpMetricsWith(resource otlpResourceSet, now string, start func(m model.Metric, at string) string, sources *otlpPointSources) ([]otlpMetric, []otlpNameClash) {
	set, own, otel := resource.Set, len(resource.seqs), resource.otelNames
	var keep func(series int, source, name string, shape otlpShape, attributes []otlpAttribute) bool
	if sources != nil {
		keep = func(series int, _, name string, shape otlpShape, _ []otlpAttribute) bool {
			sources.add(series, name, shape)
			return true
		}
	}
	out, shared := otlpPoints(set, own, otel, now, start, keep)
	if !shared {
		return out, nil
	}
	points := otlpMadePoints(resource, now)
	leftOut, why, clashes := otlpLeftOutOf(points)
	if leftOut == nil {
		return out, nil
	}
	n := 0
	if sources != nil {
		*sources = otlpPointSources{index: map[string]int{}}
		for k := range points {
			if leftOut[k] {
				p := &points[k]
				sources.leftOut = append(sources.leftOut, otlpLeftOutPoint{series: p.series, source: p.source, name: p.name, shape: p.shape, attributes: p.attributes, why: why[k]})
			}
		}
	}
	out, _ = otlpPoints(set, own, otel, now, start, func(series int, _, name string, shape otlpShape, _ []otlpAttribute) bool {
		n++
		if leftOut[n-1] {
			return false
		}
		if sources != nil {
			sources.add(series, name, shape)
		}
		return true
	})
	return out, otlpClashList(clashes)
}

// otlpMadePoint is a point an export would have, as otlpMetricsWith weighs
// it: the metric's name and the Prometheus name it is of, its identity
// among the points of its kind (otlpPointIdentity), its shape, when its
// series was written (seqs; the exporter's own series last) and which
// series of the set it is of.
type otlpMadePoint struct {
	name, source, identity string
	shape                  otlpShape
	written                int64
	series                 int
	attributes             []otlpAttribute
}

// otlpMadePoints is every point the export of resource would have, in the
// order they are made in.
func otlpMadePoints(resource otlpResourceSet, now string) []otlpMadePoint {
	own := len(resource.seqs)
	var points []otlpMadePoint
	otlpPoints(resource.Set, own, resource.otelNames, now, nil, func(series int, source, name string, shape otlpShape, attributes []otlpAttribute) bool {
		written := int64(math.MaxInt64)
		if series < own {
			written = resource.seqs[series]
		}
		points = append(points, otlpMadePoint{name: name, source: source, identity: otlpPointIdentity(name, attributes), shape: shape, written: written, series: series, attributes: attributes})
		return false
	})
	return points
}

// otlpLeftOutOf says which of points an export leaves out, and why, and
// what each name that clashes is exported as: a point of a name exported as
// another kind or unit, or for another Prometheus name, than the point of
// the name written last; and of the points of one metric with the same
// attributes, every one but the one written last. leftOut is nil when no
// point is left out.
func otlpLeftOutOf(points []otlpMadePoint) (leftOut []bool, why []otlpLeftOutReason, clashes map[string]*otlpNameClash) {
	later := func(a, b int) bool {
		return points[a].written > points[b].written || points[a].written == points[b].written && a > b
	}
	// The point of each name written last, whose kind the name is exported
	// as, for the Prometheus name it is of.
	last := map[string]int{}
	for n := range points {
		if of, seen := last[points[n].name]; !seen || later(n, of) {
			last[points[n].name] = n
		}
	}
	leftOut, some := make([]bool, len(points)), false
	why = make([]otlpLeftOutReason, len(points))
	latest := map[string]int{}
	clashOf := func(p *otlpMadePoint) *otlpNameClash {
		if clashes == nil {
			clashes = map[string]*otlpNameClash{}
		}
		clash := clashes[p.name]
		if clash == nil {
			kept := &points[last[p.name]]
			clash = &otlpNameClash{name: p.name, kept: kept.shape, source: kept.source}
			clashes[p.name] = clash
		}
		return clash
	}
	for n := range points {
		p := &points[n]
		kept := &points[last[p.name]]
		if p.shape != kept.shape {
			leftOut[n], some, why[n] = true, true, otlpLeftOutKind
			clash := clashOf(p)
			if !slices.Contains(clash.leftOut, p.shape) {
				clash.leftOut = append(clash.leftOut, p.shape)
			}
			clash.points++
			continue
		}
		if p.source != kept.source {
			leftOut[n], some, why[n] = true, true, otlpLeftOutName
			clash := clashOf(p)
			if !slices.Contains(clash.leftOutSources, p.source) {
				clash.leftOutSources = append(clash.leftOutSources, p.source)
			}
			clash.sourcePoints++
			continue
		}
		earlier, seen := latest[p.identity]
		switch {
		case !seen:
			latest[p.identity] = n
		case later(n, earlier):
			leftOut[earlier], some, why[earlier] = true, true, otlpLeftOutReplaced
			latest[p.identity] = n
		default:
			leftOut[n], some, why[n] = true, true, otlpLeftOutReplaced
		}
	}
	if !some {
		return nil, nil, nil
	}
	return leftOut, why, clashes
}

// otlpClashList is clashes in the order of their names, each with the
// kinds and the Prometheus names it leaves out sorted.
func otlpClashList(clashes map[string]*otlpNameClash) []otlpNameClash {
	reported := make([]otlpNameClash, 0, len(clashes))
	for _, name := range model.SortedKeys(clashes) {
		slices.SortFunc(clashes[name].leftOut, func(a, b otlpShape) int {
			return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.unit, b.unit))
		})
		slices.Sort(clashes[name].leftOutSources)
		reported = append(reported, *clashes[name])
	}
	return reported
}

// otlpPointIdentity identifies a point of a resource among all others in an
// export that have the kind its name is exported as. It is the metric's
// name and each attribute's name and value, each preceded by its length
// (appendKeyPart), so nothing is read from their content.
func otlpPointIdentity(name string, attributes []otlpAttribute) string {
	b := appendKeyPart(nil, name)
	for _, a := range attributes {
		b = appendKeyPart(appendKeyPart(b, a.Key), a.Value.StringValue)
	}
	return string(b)
}

// errOTLPNameClash is what is logged of a name exported as two kinds.
var errOTLPNameClash = errors.New("two writers of one OTLP resource - probes, static targets, or the exporter with its own metrics - export this metric name as different kinds, and a name is one metric of one kind there; rename one of the metrics, or give a static target a resource of its own with its otlp.service_name or otlp.resource_attributes")

// errOTLPNamesMerged is what is logged of a name exported for two
// Prometheus names.
var errOTLPNamesMerged = errors.New("otlp.metric_names: otel exports these Prometheus metric names of one OTLP resource under one name, and a name is one metric there, whose points of the two would be one stream where their labels are the same; rename one of the metrics, or export with otlp.metric_names: prometheus")

// What is logged of a name exported as two kinds, and of one exported for
// two Prometheus names, which the Collectors page says of the points left out.
const (
	otlpNameClashMessage   = "OTLP metric name written as two kinds under one resource; the data points of the kind written earlier are left out of the export"
	otlpNamesMergedMessage = "OTLP metric name written for two Prometheus metric names under one resource; the data points of the name written earlier are left out of the export"
)

// logOTLPNameClashes logs each name of a resource that an export had as two
// kinds, or for two Prometheus names, once and then as a repeat
// (failureLog), naming whichever was written last at each export. The line
// shows names as an error does (model.ShownName). The clash is remembered
// under the whole name, with kind and Prometheus-name clashes kept apart.
func (s *Server) logOTLPNameClashes(identity otlpResourceIdentity, resource string, clashes []otlpNameClash) {
	for _, clash := range clashes {
		if len(clash.leftOutSources) > 0 {
			s.failures.failed(s.logger, slog.LevelWarn, otlpNameMergeKey(resource, clash.name),
				otlpNamesMergedMessage, "otlp", errOTLPNamesMerged, append(otlpNamesMergedAttrs(clash), "service_name", identity.ServiceName)...)
		}
		if len(clash.leftOut) == 0 {
			continue
		}
		s.failures.failed(s.logger, slog.LevelWarn, otlpNameClashKey(resource, clash.name),
			otlpNameClashMessage, "otlp", errOTLPNameClash, append(otlpKindsClashAttrs(clash), "service_name", identity.ServiceName)...)
	}
}

// otlpNamesMergedAttrs are the attributes the line of a name exported for
// two Prometheus names has, but its resource's service name.
func otlpNamesMergedAttrs(clash otlpNameClash) []any {
	names := make([]string, 0, len(clash.leftOutSources))
	for _, source := range clash.leftOutSources {
		names = append(names, model.ShownName(source))
	}
	return []any{"metric", model.ShownName(clash.name), "prometheus_name", model.ShownName(clash.source), "left_out_prometheus_name", strings.Join(names, ", "), "left_out_points", clash.sourcePoints}
}

// otlpKindsClashAttrs are the attributes the line of a name exported as
// two kinds has, but its resource's service name.
func otlpKindsClashAttrs(clash otlpNameClash) []any {
	kinds := make([]string, 0, len(clash.leftOut))
	for _, shape := range clash.leftOut {
		kinds = append(kinds, shape.String())
	}
	return []any{"metric", model.ShownName(clash.name), "kind", clash.kept.String(), "left_out_kind", strings.Join(kinds, ", "), "left_out_points", clash.points}
}

// otlpNameClashLines are the lines an export logs of a clash, as the Collectors
// page shows them: the message, the attributes as key=value and the error.
func otlpNameClashLines(clash otlpNameClash) []string {
	line := func(message string, attrs []any, err error) string {
		var b strings.Builder
		b.WriteString(message)
		for k := 0; k+1 < len(attrs); k += 2 {
			fmt.Fprintf(&b, " %v=%v", attrs[k], attrs[k+1])
		}
		return b.String() + ": " + err.Error()
	}
	var lines []string
	if len(clash.leftOutSources) > 0 {
		lines = append(lines, line(otlpNamesMergedMessage, otlpNamesMergedAttrs(clash), errOTLPNamesMerged))
	}
	if len(clash.leftOut) > 0 {
		lines = append(lines, line(otlpNameClashMessage, otlpKindsClashAttrs(clash), errOTLPNameClash))
	}
	return lines
}
