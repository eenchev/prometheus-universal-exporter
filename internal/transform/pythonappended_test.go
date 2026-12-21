package transform

import (
	"math"
	"strings"
	"testing"
)

// An entry a script appends to metrics itself is read as metric(...) reads
// its arguments: a float label is written by its value and an int keeps
// every digit, and a string is the number Python's float makes of it.
func TestAnAppendedMetricIsReadAsMetricReadsIt(t *testing.T) {
	requirePython(t)
	set, err := runWorkerScript(t, workerCollector("appended", `labels = {"whole": 1.0, "zero": -0.0, "large": 1e16, "tiny": 1e-7, "huge": 1e21,
    "id": 1500000000000000001, "nan": float("nan"), "on": True}
values = ["1e400", "-1e400", "1_000", " 12 ", True]
for i, value in enumerate(values):
    metric(name="m%d" % i, value=value, labels=labels, timestamp=1767323045500)
for i, value in enumerate(values):
    metrics.append({"name": "m%d" % i, "value": value, "labels": labels, "timestamp": 1767323045500})`))
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Metrics) != 10 {
		t.Fatalf("%d series, want 10", len(set.Metrics))
	}
	for i := range 5 {
		called, appended := set.Metrics[i], set.Metrics[i+5]
		if called.Value != appended.Value || *called.Timestamp != *appended.Timestamp {
			t.Errorf("%s: metric() reads %v at %d, the entry %v at %d", called.Name, called.Value, *called.Timestamp, appended.Value, *appended.Timestamp)
		}
		for name, want := range called.Labels {
			if got := appended.Labels[name]; got != want {
				t.Errorf("%s label %s = %q in the entry, %q by metric()", called.Name, name, got, want)
			}
		}
	}
	if !math.IsInf(set.Metrics[5].Value, 1) || !math.IsInf(set.Metrics[6].Value, -1) || set.Metrics[7].Value != 1000 {
		t.Errorf("the values are %v, %v and %v", set.Metrics[5].Value, set.Metrics[6].Value, set.Metrics[7].Value)
	}
	if labels := set.Metrics[5].Labels; labels["whole"] != "1" || labels["large"] != "10000000000000000" || labels["id"] != "1500000000000000001" {
		t.Errorf("the labels are %q", labels)
	}
}

// What metric(...) refuses, an appended entry is refused for too: a
// timestamp that reads as seconds, as a number of any kind, and a value in
// hexadecimal form.
func TestAnAppendedMetricIsRefusedAsMetricRefusesIt(t *testing.T) {
	requirePython(t)
	for entry, want := range map[string]string{
		`{"name": "m", "value": 1, "timestamp": 1767323045}`:                     `metric "m" timestamp 1767323045 reads as seconds since the epoch; a timestamp is milliseconds, so multiply it by 1000`,
		`{"name": "m", "value": 1, "timestamp": 1767323045.5}`:                   `metric "m" timestamp 1767323045.5 reads as seconds since the epoch`,
		`{"name": "m", "value": 1, "labels": {"a": 1}, "timestamp": 1767323045}`: `metric "m" timestamp 1767323045 reads as seconds since the epoch`,
		`{"name": "m", "value": "0x1p-2"}`:                                       `metric "m" value "0x1p-2" is not a number`,
	} {
		_, err := runWorkerScript(t, workerCollector("refused", "metrics.append("+entry+")"))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v\nwant %s", entry, err, want)
		}
	}
	// The bounds: what is before them and after is milliseconds.
	if set, err := runWorkerScript(t, workerCollector("bounds", `metrics.append({"name": "a", "value": 1, "timestamp": 999999999})
metrics.append({"name": "b", "value": 1, "timestamp": 100000000000})`)); err != nil || len(set.Metrics) != 2 {
		t.Errorf("timestamps outside what reads as seconds: %v", err)
	}
}

// Buckets or quantiles a pre-script leaves as anything but a list fail it,
// saying what they are to be; they were dropped, and the series exported by
// its sum and count alone.
func TestAPreScriptsBucketsMustBeAList(t *testing.T) {
	for _, tc := range []struct {
		series map[string]any
		want   string
	}{
		{map[string]any{"name": "h", "type": "histogram", "buckets": map[string]any{"1": 2}, "sum": 4, "count": 3}, `h buckets are an object with 1 key, not a list of {"le": <number>, "count": <number>}`},
		{map[string]any{"name": "s", "type": "summary", "quantiles": "0.5", "sum": 4, "count": 3}, `s quantiles are "0.5", not a list of {"quantile": <number>, "value": <number>}`},
	} {
		_, err := prometheusFromPython(map[string]any{"metrics": []any{tc.series}})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v\nwant %s", tc.series, err, tc.want)
		}
		// None, as a missing key, is a series without them.
		for _, key := range []string{"buckets", "quantiles"} {
			if tc.series[key] != nil {
				tc.series[key] = nil
			}
		}
		if _, err := prometheusFromPython(map[string]any{"metrics": []any{tc.series}}); err != nil {
			t.Errorf("%v: %v", tc.series, err)
		}
	}
}
