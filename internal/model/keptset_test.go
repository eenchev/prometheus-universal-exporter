package model

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

// A kept set equals the one it was made of, and its text is no part of the
// response the text was cut out of.
func TestAKeptSetIsTheSameAndHoldsNoResponse(t *testing.T) {
	response := strings.Repeat("x", 1000) + "demo_value" + "eu-west" + "seconds"
	name, region, unit := response[1000:1010], response[1010:1017], response[1017:]
	at := int64(5)
	exemplar := &Exemplar{TraceID: name, Labels: map[string]string{"id": region}, Value: 1}
	in := MetricSet{Metrics: []Metric{
		{Name: name, Help: region, Type: GaugeMetricType, Value: 1, Labels: map[string]string{"region": region}, Timestamp: &at, OpenMetrics: &OpenMetricsFamily{Unit: unit}},
		{Name: name, Type: CounterMetricType, Exemplar: exemplar},
		{Name: "h", Type: HistogramMetricType, Histogram: &Histogram{Buckets: []Bucket{{UpperBound: 1, CumulativeCount: 2, Exemplar: exemplar}}, InfExemplar: exemplar}},
		{Name: "s", Type: SummaryMetricType, Summary: &Summary{Quantiles: []Quantile{{Quantile: 0.5, Value: 2}}}},
	}}
	out, _ := KeepMetricSet(in)
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("kept %+v\nof %+v", out, in)
	}
	from := uintptr(unsafe.Pointer(unsafe.StringData(response)))
	for _, text := range []string{out.Metrics[0].Name, out.Metrics[0].Help, out.Metrics[0].Labels["region"], out.Metrics[0].OpenMetrics.Unit, out.Metrics[1].Exemplar.TraceID, out.Metrics[2].Histogram.Buckets[0].Exemplar.Labels["id"]} {
		if p := uintptr(unsafe.Pointer(unsafe.StringData(text))); p >= from && p < from+uintptr(len(response)) {
			t.Errorf("%q is still a part of the response", text)
		}
	}
	out.Metrics[0].Labels["region"], *out.Metrics[0].Timestamp = "other", 6
	if in.Metrics[0].Labels["region"] != region || at != 5 {
		t.Error("a change of the kept set changed the one it was made of")
	}
}

// A result that is little of its response no longer holds the response, and
// one that is most of it, or is of a small response, is not copied.
func TestASmallResultLetsGoOfALargeResponse(t *testing.T) {
	response := strings.Repeat("x", 100_000) + "eu-west"
	set := MetricSet{Metrics: []Metric{{Name: "demo_value", Type: GaugeMetricType, Value: 1, Labels: map[string]string{"region": response[100_000:]}}}, Partial: "a page is missing"}
	held := func(out MetricSet) bool {
		return unsafe.StringData(out.Metrics[0].Labels["region"]) == unsafe.StringData(set.Metrics[0].Labels["region"])
	}
	if out, size := Unpin(set, len(response)); size <= 0 || held(out) || !reflect.DeepEqual(out, set) {
		t.Errorf("of a large response: %+v, a part of it still: %t", out, held(out))
	}
	for _, size := range []int{0, 50, smallResponseBytes - 1} {
		if out, copied := Unpin(set, size); copied != 0 || !held(out) {
			t.Errorf("of a response of %d bytes: copied", size)
		}
	}
	set.Metrics[0].Help = strings.Repeat("h", 50_000)
	if out, copied := Unpin(set, len(response)); copied != 0 || !held(out) {
		t.Error("half a response: copied")
	}
}

// The size a kept set is said to have is near what it takes, and not far
// below it, whatever its number of labels.
func TestAKeptSetsSizeIsNearWhatItTakes(t *testing.T) {
	for _, labels := range []int{0, 1, 8, 9, 20} {
		in := MetricSet{}
		for i := range 5000 {
			m := Metric{Name: "demo_value", Type: GaugeMetricType, Labels: map[string]string{}}
			for l := range labels {
				m.Labels[fmt.Sprintf("label_%d", l)] = fmt.Sprintf("value-%d-%d", i, l)
			}
			in.Metrics = append(in.Metrics, m)
		}
		heap := func() int64 {
			runtime.GC()
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			return int64(m.HeapAlloc)
		}
		out, size := KeepMetricSet(in)
		// What the heap loses when the set is let go, not what it gained since
		// it was made: what earlier tests left may go in between.
		remembered := heap()
		runtime.KeepAlive(out)
		taken := float64(remembered - heap())
		runtime.KeepAlive(in)
		if ratio := float64(size) / taken; ratio < 0.85 || ratio > 1.6 {
			t.Errorf("%d labels: said %d bytes, took %.0f", labels, size, taken)
		}
	}
}
