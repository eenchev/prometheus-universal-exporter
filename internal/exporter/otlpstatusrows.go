package exporter

import (
	"strconv"
	"strings"
)

// The status page's OTLP section is one table with a row for each signal,
// the metrics, the log and the traces, so what the three share is written
// once: the columns' names, and the endpoint's address when it is one. The
// rows are made of the section as the JSON has it, which stays as it was.

// otlpSignalRow is a signal's row.
type otlpSignalRow struct {
	// ID is the row's anchor, Name what the page calls the signal.
	ID, Name string
	Enabled  bool
	// Path is where the signal goes: the rest of its endpoint after the
	// address the section's first line gives (otlpSharedAddress), or the
	// whole endpoint when the signals share none.
	Path, Interval string
	// LastExport is when the last export began, LastAge its age and
	// LastDetail what it carried; empty before the first. Idle says why
	// there is none yet, when that is known.
	LastExport, LastAge, LastDetail, Idle string
	Result                                string
	Failing                               bool
	Failures                              int
	// LastSuccess and its age are shown while the last export failed:
	// otherwise the last export is the last success.
	LastSuccess, LastSuccessAge string
	Succeeded, FailedAll        uint64
	// SinceStart is what else is counted of the exports since the start.
	SinceStart          string
	Pending, MaxPending int
	Dropped             int
	DroppedWhy          string
	LastError           string
	LastErrorAt         string
	LastErrorAge        string
	Recovered           *bool
}

// otlpSignalPaths are the OTLP/HTTP paths of the signals, in the rows'
// order.
var otlpSignalPaths = [...]string{"/v1/metrics", "/v1/logs", "/v1/traces"}

// SharedAddress is the address every signal that is on goes to, each at
// OTLP's own path under it, or empty when they share none.
func (d *OTLPStatusDetails) SharedAddress() string {
	shared, ok := strings.CutSuffix(d.Endpoint, otlpSignalPaths[0])
	if !ok ||
		d.Logs.Enabled && d.Logs.Endpoint != shared+otlpSignalPaths[1] ||
		d.Traces.Enabled && d.Traces.Endpoint != shared+otlpSignalPaths[2] {
		return ""
	}
	return shared
}

// SignalRows are the section's rows: the metrics, the log and the traces.
func (d *OTLPStatusDetails) SignalRows() []otlpSignalRow {
	shared := d.SharedAddress()
	path := func(endpoint string) string { return strings.TrimPrefix(endpoint, shared) }
	metrics := otlpSignalRow{ID: "otlp-metrics", Name: "Metrics", Enabled: true, Path: path(d.Endpoint), Interval: d.Interval,
		Failing: d.Failing, Failures: d.Failures, LastSuccess: d.LastSuccess, LastSuccessAge: d.LastSuccessAge,
		Succeeded: d.Succeeded, FailedAll: d.FailedAll, Pending: d.Pending, MaxPending: d.MaxPending, Dropped: d.Dropped,
		LastError: d.LastError, LastErrorAt: d.LastErrorAt, LastErrorAge: d.LastErrorAge, Recovered: d.LastErrorRecovered}
	if last := d.LastExport; last != nil {
		metrics.LastExport, metrics.LastAge, metrics.Result = last.Started, last.AgeText, last.Result
		parts := []string{countText(last.DataPoints, "data point")}
		if last.Rejected > 0 {
			parts = append(parts, strconv.FormatInt(last.Rejected, 10)+" rejected")
		}
		if last.Requests != 1 {
			parts = append(parts, countText(last.Requests, "request"))
		}
		if last.Retries > 0 {
			parts = append(parts, retriesText(last.Retries))
		}
		metrics.LastDetail = strings.Join(append(parts, "took "+last.DurationText), ", ")
	}
	metrics.SinceStart = reasonsText(reasonCount{d.Sent, "sent"})
	if d.Retries > 0 {
		metrics.SinceStart = strings.TrimPrefix(metrics.SinceStart+", "+retriesText(d.Retries), ", ")
	}
	metrics.DroppedWhy = reasonsText(
		reasonCount{d.DroppedBy.Refused, "refused"}, reasonCount{d.DroppedBy.Rejected, "rejected"},
		reasonCount{d.DroppedBy.PendingCap, "over the pending bound"}, reasonCount{d.DroppedBy.Shutdown, "of the last export at shutdown"})

	logs := otlpSignalRow{ID: "otlp-logs", Name: "Logs"}
	if l := d.Logs.OTLPLogsStatusDetails; d.Logs.Enabled && l != nil {
		logs.Enabled, logs.Path, logs.Interval = true, path(l.Endpoint), l.Interval
		logs.Pending, logs.MaxPending, logs.Dropped = l.Pending, l.MaxPending, l.Dropped
		logs.DroppedWhy = itemsDroppedText(l.DroppedBy.PendingCap, l.DroppedBy.Refused, l.DroppedBy.Shutdown)
		logs.setItemExports("log record", l.Succeeded, l.FailedAll, l.Sent, otlpShownHistory{
			LastExport: l.LastExport, LastExportAge: l.LastExportAge, LastResult: l.LastResult, LastItems: l.LastRecords,
			LastSuccess: l.LastSuccess, LastSuccessAge: l.LastSuccessAge, Failing: l.Failing, Failures: l.Failures,
			LastError: l.LastError, LastErrorAt: l.LastErrorAt, LastErrorAge: l.LastErrorAge, LastErrorRecovered: l.LastErrorRecovered,
		})
	}

	traces := otlpSignalRow{ID: "otlp-traces", Name: "Traces"}
	if t := d.Traces.OTLPTracesStatusDetails; d.Traces.Enabled && t != nil {
		traces.Enabled, traces.Path, traces.Interval = true, path(t.Endpoint), t.Interval
		traces.Pending, traces.MaxPending, traces.Dropped = t.Pending, t.MaxPending, t.Dropped
		traces.DroppedWhy = itemsDroppedText(t.DroppedBy.PendingCap, t.DroppedBy.Refused, t.DroppedBy.Shutdown)
		traces.setItemExports("span", t.Succeeded, t.FailedAll, t.Sent, otlpShownHistory{
			LastExport: t.LastExport, LastExportAge: t.LastExportAge, LastResult: t.LastResult, LastItems: t.LastSpans,
			LastSuccess: t.LastSuccess, LastSuccessAge: t.LastSuccessAge, Failing: t.Failing, Failures: t.Failures,
			LastError: t.LastError, LastErrorAt: t.LastErrorAt, LastErrorAge: t.LastErrorAge, LastErrorRecovered: t.LastErrorRecovered,
		})
		// No trace export while every trace was left out by the sampling
		// rules is as it should be, so the row says so.
		if t.TracesKept.Total() == 0 && t.TracesDropped.NotSampled > 0 {
			traces.Idle = "no trace met the sampling rules"
		}
	}
	return []otlpSignalRow{metrics, logs, traces}
}

// setItemExports writes the exports of a signal that sends items, log
// records or spans, into its row: h is their record, noun what one is.
func (r *otlpSignalRow) setItemExports(noun string, succeeded, failed, sent int, h otlpShownHistory) {
	r.LastExport, r.LastAge, r.Result, r.LastDetail = h.LastExport, h.LastExportAge, h.LastResult, countText(h.LastItems, noun)
	r.LastSuccess, r.LastSuccessAge, r.Failing, r.Failures = h.LastSuccess, h.LastSuccessAge, h.Failing, h.Failures
	r.LastError, r.LastErrorAt, r.LastErrorAge, r.Recovered = h.LastError, h.LastErrorAt, h.LastErrorAge, h.LastErrorRecovered
	r.Succeeded, r.FailedAll, r.SinceStart = uint64(max(succeeded, 0)), uint64(max(failed, 0)), reasonsText(reasonCount{sent, "sent"})
}

// itemsDroppedText is why log records or spans were dropped.
func itemsDroppedText(pendingCap, refused, shutdown int) string {
	return reasonsText(reasonCount{pendingCap, "over the pending bound"}, reasonCount{refused, "refused or rejected"}, reasonCount{shutdown, "of the last export at shutdown"})
}

// Total is the traces kept, whatever the rule.
func (k otlpTracesKept) Total() int { return k.Slow + k.Error + k.Parent + k.Ratio }

// Total is the traces dropped whole, whatever the reason.
func (d otlpTracesDropped) Total() int { return d.NotSampled + d.Rate + d.Queue }

// reasonCount is a count and the word it is written with.
type reasonCount struct {
	n   int
	why string
}

// reasonsText writes the counts that are not 0, such as what was dropped by
// reason, and is empty when all are.
func reasonsText(reasons ...reasonCount) string {
	var parts []string
	for _, r := range reasons {
		if r.n > 0 {
			parts = append(parts, strconv.Itoa(r.n)+" "+r.why)
		}
	}
	return strings.Join(parts, ", ")
}

// countText is n of what noun names, an "s" added unless it is one.
func countText(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return strconv.Itoa(n) + " " + noun
}

func retriesText(n int) string {
	if n == 1 {
		return "1 retry"
	}
	return strconv.Itoa(n) + " retries"
}
