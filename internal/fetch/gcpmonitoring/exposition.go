package gcpmonitoring

import (
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// With format stackdriver_exporter, the answer is Prometheus text in the
// names stackdriver_exporter gives, so its dashboards and alerts read the
// same series: stackdriver_<resource type>_<metric type>, each part
// normalized as it normalizes one, the words of letters and digits in lower
// case joined by underscores. So compute.googleapis.com/instance/cpu/utilization
// of a gce_instance is stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization.
//
// A series' labels are its metric's labels, then its resource's, a
// resource label of a name a metric label has already being left out, as
// stackdriver_exporter leaves it out; then unit, the metric's unit, and the
// metadata labels asked for, metadata_system_<name> and
// metadata_user_<name>. A label's name is normalized as a name is.
//
// GAUGE and DELTA are gauges, a DELTA its newest point's change, and
// CUMULATIVE a counter. A DISTRIBUTION is a histogram, its sum the mean
// times the count. A family's help is its type's description, the
// first a scrape met for its name, so one name never has two. A comment
// line before it names the Cloud Monitoring type and resource type it is
// of, and for a histogram the names its samples are written in, which the
// decoders pass over and the Collectors page's Response shows: the map from
// stackdriver_exporter's names back to Google's.

// normalize is a name as stackdriver_exporter normalizes it, but for a
// letter or a digit outside ASCII, which it keeps, making a name
// Prometheus text cannot hold, as a user label's key in another script
// would: here it parts words as any other character does.
func normalize(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
	})
	for i, w := range words {
		words[i] = strings.ToLower(w)
	}
	return strings.Join(words, "_")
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
// would take the two for one series, and the scrape's check refuses it.
func exposition(all []series, timestamps bool) []byte {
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
		if f.typ == typ {
			f.series = append(f.series, s)
			f.of[s.Type+" of "+s.ResourceType] = true
		}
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
	return b.Bytes()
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
		name = normalize(name)
		if name == "" {
			return
		}
		// le is a histogram's bucket bound, and a name may not begin with a
		// digit.
		if name == "le" || name[0] >= '0' && name[0] <= '9' {
			name = "label_" + name
		}
		if seen[name] {
			return
		}
		seen[name] = true
		out = append(out, fetch.Label{Name: name, Value: value})
	}
	for _, k := range model.SortedKeys(s.MetricLabels) {
		add(k, s.MetricLabels[k])
	}
	for _, k := range model.SortedKeys(s.ResourceLabels) {
		add(k, s.ResourceLabels[k])
	}
	add("unit", s.Unit)
	for _, k := range model.SortedKeys(s.MetadataLabels) {
		add("metadata_"+k, s.MetadataLabels[k])
	}
	return out
}
