package exporter

import (
	"testing"
)

// The address the signals share is written once and each row gives its own
// path; signals that go to different places are each written whole.
func TestTheOTLPRowsShareTheirAddress(t *testing.T) {
	details := func(metrics, logs, traces string) *OTLPStatusDetails {
		d := &OTLPStatusDetails{Endpoint: metrics}
		if logs != "" {
			d.Logs = otlpLogsSection{Enabled: true, OTLPLogsStatusDetails: &OTLPLogsStatusDetails{Endpoint: logs}}
		}
		if traces != "" {
			d.Traces = otlpTracesSection{Enabled: true, OTLPTracesStatusDetails: &OTLPTracesStatusDetails{Endpoint: traces}}
		}
		return d
	}
	for _, c := range []struct {
		name, metrics, logs, traces, shared string
		paths                               [3]string
	}{
		{"one address", "http://c:4318/v1/metrics", "http://c:4318/v1/logs", "http://c:4318/v1/traces", "http://c:4318", [3]string{"/v1/metrics", "/v1/logs", "/v1/traces"}},
		{"metrics alone", "http://c:4318/v1/metrics", "", "", "http://c:4318", [3]string{"/v1/metrics", "", ""}},
		{"traces elsewhere", "http://c:4318/v1/metrics", "http://c:4318/v1/logs", "http://t:4318/v1/traces", "", [3]string{"http://c:4318/v1/metrics", "http://c:4318/v1/logs", "http://t:4318/v1/traces"}},
		{"a path of its own", "http://c/otlp?token=<redacted>", "", "", "", [3]string{"http://c/otlp?token=<redacted>", "", ""}},
	} {
		d := details(c.metrics, c.logs, c.traces)
		if got := d.SharedAddress(); got != c.shared {
			t.Errorf("%s: the shared address is %q, want %q", c.name, got, c.shared)
		}
		for i, row := range d.SignalRows() {
			if row.Path != c.paths[i] || row.Enabled != (c.paths[i] != "") {
				t.Errorf("%s: the row %s is enabled %v at %q, want %q", c.name, row.Name, row.Enabled, row.Path, c.paths[i])
			}
		}
	}
}

// While no trace met the sampling rules, the traces' row says why nothing
// was exported; with one kept it does not.
func TestTheTracesRowSaysWhyNoneWasExported(t *testing.T) {
	traces := &OTLPTracesStatusDetails{TracesDropped: otlpTracesDropped{NotSampled: 313}}
	d := &OTLPStatusDetails{Traces: otlpTracesSection{Enabled: true, OTLPTracesStatusDetails: traces}}
	if got := d.SignalRows()[2].Idle; got != "no trace met the sampling rules" {
		t.Errorf("with every trace left out by the rules the row says %q", got)
	}
	traces.TracesKept.Slow = 1
	if got := d.SignalRows()[2].Idle; got != "" {
		t.Errorf("with a trace kept the row says %q", got)
	}
}
