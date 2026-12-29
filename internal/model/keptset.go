package model

import (
	"strings"
	"unsafe"
)

// KeepMetricSet returns a copy of in to be kept after its scrape, and about
// how many bytes of memory the copy takes.
//
// The copy shares nothing with in, not even its text. A name or a label's value
// that a decoder cut out of a response is a part of that response in memory,
// so keeping ten bytes of it would keep all of it. A text that comes again,
// as names and most labels do in every series, is copied once.
func KeepMetricSet(in MetricSet) (MetricSet, int) {
	k := setKeeper{texts: map[string]string{}}
	out := MetricSet{Metrics: make([]Metric, 0, len(in.Metrics)), Partial: in.Partial}
	k.size = len(in.Metrics) * int(unsafe.Sizeof(Metric{}))
	for _, metric := range in.Metrics {
		out.Metrics = append(out.Metrics, k.metric(metric))
	}
	return out, k.size
}

// smallResponseBytes is a response not worth copying anything out of.
const smallResponseBytes = 4 << 10

// Unpin copies in when its text is a small part of the response it was made
// from, of responseBytes, and otherwise returns it as it is. A result waits
// far longer than its scrape (a static target's until the next one, a point of
// an OTLP export until it is sent), and a label's value cut out of a page of
// a megabyte would hold the page meanwhile (KeepMetricSet). A result that is
// most of its response is left, as a copy would only take more. The second
// value is about how many bytes the copy takes, as KeepMetricSet says, and 0
// for a result that was not copied.
func Unpin(in MetricSet, responseBytes int) (MetricSet, int) {
	if responseBytes < smallResponseBytes {
		return in, 0
	}
	room := responseBytes / 4
	for i := range in.Metrics {
		m := &in.Metrics[i]
		room -= len(m.Name) + len(m.Help)
		for name, value := range m.Labels {
			room -= len(name) + len(value)
		}
		if room < 0 {
			return in, 0
		}
	}
	return KeepMetricSet(in)
}

// setKeeper copies the series of one set and adds up what they take.
type setKeeper struct {
	texts map[string]string
	size  int
}

// keptTextBytes is what the rounding of a text's allocation adds at most, for
// most texts.
const keptTextBytes = 16

// keptLabelsBytes is about the room a map of n labels takes, as Go makes its
// maps: 48 bytes for the map, and for each place 33, eight places up to eight
// labels and beyond that a power of two of which at most 7/8 is used.
func keptLabelsBytes(n int) int {
	switch {
	case n == 0:
		return 48
	case n <= 8:
		return 48 + 288
	}
	places := 16
	for places*7/8 < n {
		places *= 2
	}
	return 48 + 64 + places*36
}

func (k *setKeeper) text(s string) string {
	if s == "" {
		return ""
	}
	if kept, ok := k.texts[s]; ok {
		return kept
	}
	kept := strings.Clone(s)
	k.texts[kept] = kept
	k.size += len(kept) + keptTextBytes
	return kept
}

func (k *setKeeper) labels(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for name, value := range in {
		out[k.text(name)] = k.text(value)
	}
	k.size += keptLabelsBytes(len(in))
	return out
}

func (k *setKeeper) exemplar(in *Exemplar) *Exemplar {
	if in == nil {
		return nil
	}
	out := *in
	out.TraceID, out.SpanID, out.Labels = k.text(in.TraceID), k.text(in.SpanID), k.labels(in.Labels)
	k.size += int(unsafe.Sizeof(out))
	return &out
}

func (k *setKeeper) metric(in Metric) Metric {
	labels := in.Labels
	in.Labels = nil
	out := CloneMetric(in)
	out.Name, out.Help, out.Labels, out.Exemplar = k.text(in.Name), k.text(in.Help), k.labels(labels), k.exemplar(in.Exemplar)
	if out.Timestamp != nil {
		k.size += int(unsafe.Sizeof(*out.Timestamp))
	}
	if in.OpenMetrics != nil {
		family := *in.OpenMetrics
		family.Unit = k.text(family.Unit)
		out.OpenMetrics = &family
		k.size += int(unsafe.Sizeof(family))
	}
	if h := out.Histogram; h != nil {
		k.size += int(unsafe.Sizeof(*h)) + cap(h.Buckets)*int(unsafe.Sizeof(Bucket{}))
		for i := range h.Buckets {
			h.Buckets[i].Exemplar = k.exemplar(h.Buckets[i].Exemplar)
		}
		h.InfExemplar = k.exemplar(h.InfExemplar)
		if h.Exponential != nil {
			k.size += int(unsafe.Sizeof(*h.Exponential)) + cap(h.Exponential.Counts)*8
		}
	}
	if s := out.Summary; s != nil {
		k.size += int(unsafe.Sizeof(*s)) + cap(s.Quantiles)*int(unsafe.Sizeof(Quantile{}))
	}
	return out
}
