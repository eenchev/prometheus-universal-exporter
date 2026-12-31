package gcpmonitoring

import (
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// With format stackdriver_exporter, the answer is Prometheus text in the
// names stackdriver_exporter gives, so its dashboards and alerts read the
// same series: stackdriver_<resource type>_<metric type>, each part
// normalized as it normalizes one, its words in lower case joined by
// underscores, a word ending where letters turn to digits, digits to
// letters or lower case to upper: k8s_container is k_8_s_container. So compute.googleapis.com/instance/cpu/utilization
// of a gce_instance is stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization.
//
// A series' labels are its metric's labels, then its resource's, a
// resource label of a name a metric label has already being left out, as
// stackdriver_exporter leaves it out; then unit, the metric's unit, and the
// metadata labels asked for, metadata_system_<name> and
// metadata_user_<name>. A label's name is kept as Google writes it, as
// stackdriver_exporter keeps it, but for a character Prometheus text cannot
// hold (labelName).
//
// GAUGE and DELTA are gauges, a DELTA its newest point's change, and
// CUMULATIVE a counter. A DISTRIBUTION is a histogram, its sum the mean
// times the count. A family's help is its type's description, the
// first a scrape met for its name, so one name never has two. A comment
// line before it names the Cloud Monitoring type and resource type it is
// of, and for a histogram the names its samples are written in, which the
// decoders pass over and the Collectors page's Response shows: the map from
// stackdriver_exporter's names back to Google's.

// The kinds of character normalize parts words by.
const (
	otherChar = iota
	lowerChar
	upperChar
	digitChar
)

func charKind(c byte) int {
	switch {
	case c >= 'a' && c <= 'z':
		return lowerChar
	case c >= 'A' && c <= 'Z':
		return upperChar
	case c >= '0' && c <= '9':
		return digitChar
	}
	return otherChar
}

// normalize is a metric's or a resource's type as stackdriver_exporter
// normalizes it, which splits it as fatih/camelcase does: a run of lower
// case letters, of upper case ones or of digits is a word, but the last
// upper case letter before a lower case one begins its word, as in
// HTTPServer, http_server. Any other character parts words.
func normalize(name string) string {
	var b strings.Builder
	before := otherChar
	for i := range len(name) {
		kind := charKind(name[i])
		if kind != otherChar {
			starts := kind != before && (before != upperChar || kind != lowerChar)
			if kind == upperChar && before == upperChar && i+1 < len(name) && charKind(name[i+1]) == lowerChar {
				starts = true
			}
			if starts && b.Len() > 0 {
				b.WriteByte('_')
			}
			b.WriteByte(name[i])
		}
		before = kind
	}
	return strings.ToLower(b.String())
}

// labelName is a label's name as Google writes it, each character that
// Prometheus text cannot hold an underscore. One that Prometheus would
// refuse, or that the answer gives another meaning, le, a bucket's bound,
// and unit, the metric's, has label_ before it.
func labelName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r > 0x7f || charKind(byte(r)) == otherChar { //nolint:gosec // G115: at most 0x7f
			return '_'
		}
		return r
	}, name)
	if name == "" {
		return ""
	}
	if name == "le" || name == "unit" || strings.HasPrefix(name, "__") || charKind(name[0]) == digitChar {
		return "label_" + name
	}
	return name
}

// familyName is the name of a series' family.
func familyName(s *series) string {
	return "stackdriver_" + normalize(s.ResourceType) + "_" + normalize(s.Type)
}

// promType is a series' Prometheus type.
func promType(s *series) string {
	switch {
	case s.Distribution != nil:
		return "histogram"
	case strings.HasPrefix(s.Kind, "CUMULATIVE"):
		return "counter"
	}
	return "gauge"
}

// exposition is the series as Prometheus text, a family at a time, in
// name order. A series whose family has another type, which two metric
// types normalized to one name can give, is left out, and so is one whose
// labels, normalized, are those of a series written before, which a
// resource label left out for a metric label's name can give: Prometheus
// would take the two for one series, and the scrape's check refuses it. left
// is how many were left out.
func exposition(all []series, timestamps bool) (text []byte, left int) {
	type family struct {
		typ, help string
		series    []*series
		of        map[string]bool
	}
	families := map[string]*family{}
	for i := range all {
		s := &all[i]
		name, typ := familyName(s), promType(s)
		f := families[name]
		if f == nil {
			f = &family{typ: typ, help: s.help, of: map[string]bool{}}
			families[name] = f
		}
		if f.typ != typ {
			left++
			continue
		}
		f.series = append(f.series, s)
		f.of[s.Type+" of "+s.ResourceType] = true
	}
	var b fetch.PromText
	for _, name := range model.SortedKeys(families) {
		f := families[name]
		help := f.help
		if help == "" {
			help = "Cloud Monitoring's " + f.series[0].Type + "."
		}
		of := strings.Join(model.SortedKeys(f.of), ", ")
		if f.typ == "histogram" {
			of += ", written " + name + "_bucket, " + name + "_sum and " + name + "_count"
		}
		b.Comment("Cloud Monitoring's " + of)
		b.Family(name, help, f.typ)
		written := map[string]bool{}
		for _, s := range f.series {
			labels := labelsOf(s)
			sig := signature(labels)
			if written[sig] {
				left++
				continue
			}
			written[sig] = true
			var ms int64
			if timestamps && !s.EndTime.IsZero() {
				ms = s.EndTime.UnixMilli()
			}
			if s.Distribution == nil {
				b.Sample(name, labels, float64(s.Value), ms)
				continue
			}
			for _, bk := range s.Distribution.Buckets {
				b.Sample(name+"_bucket", append(labels[:len(labels):len(labels)], fetch.Label{Name: "le", Value: fetch.PromValue(bk.LE)}), bk.Count, ms)
			}
			b.Sample(name+"_sum", labels, float64(s.Distribution.Sum), ms)
			b.Sample(name+"_count", labels, s.Distribution.Count, ms)
		}
	}
	return b.Bytes(), left
}

// signature is a series' labels as Prometheus tells series apart: those
// of a value, an empty label being none.
func signature(labels []fetch.Label) string {
	var b strings.Builder
	for _, l := range labels {
		if l.Value != "" {
			b.WriteString(l.Name)
			b.WriteByte(0xff)
			b.WriteString(l.Value)
			b.WriteByte(0xfe)
		}
	}
	return b.String()
}

// labelsOf is a series' labels, in the order the comment above gives.
func labelsOf(s *series) []fetch.Label {
	var out []fetch.Label
	seen := map[string]bool{}
	add := func(name, value string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		out = append(out, fetch.Label{Name: name, Value: value})
	}
	for _, k := range model.SortedKeys(s.MetricLabels) {
		add(labelName(k), s.MetricLabels[k])
	}
	for _, k := range model.SortedKeys(s.ResourceLabels) {
		add(labelName(k), s.ResourceLabels[k])
	}
	add("unit", s.Unit)
	for _, k := range model.SortedKeys(s.MetadataLabels) {
		add(labelName("metadata_"+k), s.MetadataLabels[k])
	}
	return out
}
