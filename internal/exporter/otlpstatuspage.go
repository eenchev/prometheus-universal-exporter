package exporter

import (
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The status page's OTLP section says whether exports get through. It shows
// the endpoint, its last export and last success, the failures in a row,
// the readiness as /ready answers it, the last failure's error, and what
// waits, what was dropped and what was retried. It reads the counters the
// self-metrics read (otlpStatus) and the pending points. It keeps only what
// nothing else keeps: the last export's details and the last failure's
// error, as one record of the endpoint in force (otlpHistory). A reload that
// points OTLP elsewhere starts that record again, as it restarts the
// failures that make the exporter unready. So the page never blames the new
// endpoint for the old one's failures. The counters since the start, as the
// self-metrics have them, continue.

// statusPartialSuccess is the result of an export the endpoint accepted
// without some of its data points.
const statusPartialSuccess = "partial success"

// otlpProtocol is how the export is sent: OTLP/HTTP with a JSON body, the
// only protocol the exporter speaks.
const otlpProtocol = "http/json"

// otlpStatusSection is the page's OTLP section, and its object in the JSON:
// {"enabled": false} alone while OTLP export is off.
type otlpStatusSection struct {
	Enabled bool `json:"enabled"`
	*OTLPStatusDetails
}

// OTLPStatusDetails is the OTLP section while OTLP export is on. It is
// exported for encoding/json, which cannot set an embedded pointer to an
// unexported type when the page is read back.
type OTLPStatusDetails struct {
	// Endpoint is otlp.endpoint with its credentials withheld: the URL's
	// userinfo, and the values of query parameters named like credentials.
	// otlp.headers are never shown.
	Endpoint string           `json:"endpoint"`
	Protocol string           `json:"protocol"`
	Interval string           `json:"interval"`
	Exported otlpExportedKind `json:"exported"`
	// Allocator says the exports are this replica's.
	Allocator bool `json:"allocator_mode"`
	// ExporterInstance is the attribute otlp.exporter_instance gives every
	// resource the replica sends, and its value; nil while it is off.
	ExporterInstance *otlpExporterInstanceStatus `json:"exporter_instance,omitempty"`
	// SharedIdentity are the other exporters that push under this one's
	// identity, as the allocator hears them; nil while there are none, and
	// outside allocator mode, where nothing tells the exporter of them.
	SharedIdentity *OTLPShared `json:"shared_identity,omitempty"`
	// Failing says the last export to the endpoint failed.
	Failing     bool            `json:"failing"`
	LastExport  *otlpLastExport `json:"last_export,omitempty"`
	LastSuccess string          `json:"last_success,omitempty"`
	Failures    int             `json:"consecutive_failures"`
	// UnreadyAfter is otlp.unready_after_failures. When it is set, Readiness
	// is what /ready answers: ready, or unready for UnreadyReasons (the
	// reasons /ready gives), and since UnreadySince when the failed exports
	// caused it.
	UnreadyAfter   int      `json:"unready_after_failures,omitempty"`
	Readiness      string   `json:"readiness,omitempty"`
	UnreadyReasons []string `json:"unready_reasons,omitempty"`
	UnreadySince   string   `json:"unready_since,omitempty"`
	LastError      string   `json:"last_error,omitempty"`
	LastErrorAt    string   `json:"last_error_at,omitempty"`
	// LastErrorRecovered, given with LastError alone, says an export after
	// the one LastError is of, the last, got through.
	LastErrorRecovered *bool `json:"last_error_recovered,omitempty"`
	// Pending are the data points waiting for the next export, MaxPending
	// otlp.max_pending_points.
	Pending    int `json:"pending_points"`
	MaxPending int `json:"max_pending_points"`
	// Sent is http_exporter_otlp_points_sent_total.
	Sent int `json:"points_sent"`
	// Dropped is http_exporter_otlp_points_dropped_total, DroppedBy the
	// same by why.
	Dropped   int             `json:"points_dropped"`
	DroppedBy otlpDroppedKind `json:"points_dropped_by_reason"`
	Retries   int             `json:"retries"`
	Succeeded uint64          `json:"exports_succeeded"`
	FailedAll uint64          `json:"exports_failed"`
	// LastSuccessAge is LastSuccess as the page writes it, LastErrorAge
	// LastErrorAt.
	LastSuccessAge string `json:"-"`
	LastErrorAge   string `json:"-"`
	// Settings is what the export is made with (otlpsettings.go).
	Settings otlpSettings `json:"settings"`
	// Logs is the export of the exporter's own log (otlplogs.go).
	Logs otlpLogsSection `json:"logs"`
	// Traces is the export of the traces of slow and failed probes and
	// scrapes (otlptraces.go).
	Traces otlpTracesSection `json:"traces"`
}

// otlpTracesSection is the trace export's part of the OTLP section:
// {"enabled": false} alone while otlp.traces is off.
type otlpTracesSection struct {
	Enabled bool `json:"enabled"`
	*OTLPTracesStatusDetails
}

// OTLPTracesStatusDetails is the trace export's part while it is on,
// exported for encoding/json as OTLPStatusDetails is. Readiness is not among
// it: the trace export does not make the exporter unready.
type OTLPTracesStatusDetails struct {
	// Endpoint is otlp.traces.endpoint with its credentials withheld.
	Endpoint  string `json:"endpoint"`
	Threshold string `json:"threshold"`
	Errors    bool   `json:"errors"`
	// ParentBased, SampleRatio and MaxPerSecond are the other sampling
	// rules in force, SampleRatioText the ratio as the page writes it.
	ParentBased     bool    `json:"parent_based"`
	SampleRatio     float64 `json:"sample_ratio"`
	SampleRatioText string  `json:"-"`
	MaxPerSecond    int     `json:"max_per_second"`
	Interval        string  `json:"interval"`
	// TracesKept and TracesDropped are the whole traces kept and dropped
	// since the start, by why, as http_exporter_otlp_traces_kept_total and
	// http_exporter_otlp_traces_dropped_total count them.
	TracesKept    otlpTracesKept    `json:"traces_kept_by_reason"`
	TracesDropped otlpTracesDropped `json:"traces_dropped_by_reason"`
	// LastExport is when the last export began, LastResult how it went
	// and LastSpans the spans it carried.
	LastExport  string `json:"last_export,omitempty"`
	LastResult  string `json:"last_result,omitempty"`
	LastSpans   int    `json:"last_spans,omitempty"`
	LastSuccess string `json:"last_success,omitempty"`
	Failing     bool   `json:"failing"`
	Failures    int    `json:"consecutive_failures"`
	LastError   string `json:"last_error,omitempty"`
	LastErrorAt string `json:"last_error_at,omitempty"`
	// LastErrorRecovered, given with LastError alone, says an export after
	// the one LastError is of, the last, got through; LastErrorAge is
	// LastErrorAt's age as the page writes it.
	LastErrorRecovered *bool  `json:"last_error_recovered,omitempty"`
	LastErrorAge       string `json:"-"`
	// LastExportAge and LastSuccessAge are LastExport and LastSuccess as
	// the page writes them.
	LastExportAge  string `json:"-"`
	LastSuccessAge string `json:"-"`
	// Pending are the spans waiting, MaxPending
	// otlp.traces.max_pending_spans.
	Pending    int `json:"pending_spans"`
	MaxPending int `json:"max_pending_spans"`
	Sent       int `json:"spans_sent"`
	// Dropped is http_exporter_otlp_spans_dropped_total, DroppedBy the
	// same by why.
	Dropped   int                  `json:"spans_dropped"`
	DroppedBy otlpTraceDroppedKind `json:"spans_dropped_by_reason"`
	Succeeded int                  `json:"exports_succeeded"`
	FailedAll int                  `json:"exports_failed"`
}

// otlpTraceDroppedKind is the spans given up on, by why
// (otlpItemDropReason).
type otlpTraceDroppedKind struct {
	PendingCap int `json:"over_max_pending_spans"`
	Refused    int `json:"refused"`
	Shutdown   int `json:"last_export_at_shutdown"`
}

// otlpTracesKept is the traces kept, by the rule that kept them.
type otlpTracesKept struct {
	Slow   int `json:"slow"`
	Error  int `json:"error"`
	Parent int `json:"parent"`
	Ratio  int `json:"ratio"`
}

// otlpTracesDropped is the traces dropped whole, by why.
type otlpTracesDropped struct {
	NotSampled int `json:"not_sampled"`
	Rate       int `json:"rate"`
	Queue      int `json:"queue"`
}

// otlpTracesSectionFor is the trace export's part of the OTLP section with
// cfg in force, as of now.
func (s *Server) otlpTracesSectionFor(cfg model.OTLPConfig, now time.Time) otlpTracesSection {
	if !otlpTracesOn(cfg) {
		return otlpTracesSection{}
	}
	interval := otlpIntervalOr(cfg.Traces.Interval, model.DefaultOTLPTracesInterval)
	d := &OTLPTracesStatusDetails{Endpoint: redactedOTLPEndpoint(cfg.Traces.Endpoint), Threshold: otlpTraceThreshold(cfg).String(), Errors: cfg.Traces.Errors, Interval: interval.String(), MaxPending: otlpMaxPendingSpans(cfg),
		ParentBased: cfg.Traces.ParentBased, SampleRatio: cfg.Traces.SampleRatio, SampleRatioText: ratioText(cfg.Traces.SampleRatio), MaxPerSecond: cfg.Traces.MaxPerSecond}
	t := s.otlpTraces
	kept := func(r samplingReason) int { return int(t.tally.kept[r].Load()) }
	dropped := func(r traceDropReason) int { return int(t.tally.dropped[r].Load()) }
	d.TracesKept = otlpTracesKept{Slow: kept(keptSlow), Error: kept(keptError), Parent: kept(keptParent), Ratio: kept(keptRatio)}
	d.TracesDropped = otlpTracesDropped{NotSampled: dropped(traceDroppedNotSampled), Rate: dropped(traceDroppedRate), Queue: dropped(traceDroppedQueue)}
	t.mu.Lock()
	defer t.mu.Unlock()
	d.Pending, d.Sent, d.Succeeded, d.FailedAll = len(t.queue), t.sent, t.successes, t.failures
	d.Dropped = t.droppedLocked()
	d.DroppedBy = otlpTraceDroppedKind{PendingCap: t.dropped[otlpItemDropPendingCap], Refused: t.dropped[otlpItemDropRefused], Shutdown: t.dropped[otlpItemDropShutdown]}
	h := t.shownLocked(cfg.Traces.Endpoint, now)
	d.LastExport, d.LastResult, d.LastSpans, d.LastSuccess = h.LastExport, h.LastResult, h.LastItems, h.LastSuccess
	d.Failing, d.Failures, d.LastError, d.LastErrorAt = h.Failing, h.Failures, h.LastError, h.LastErrorAt
	d.LastErrorRecovered, d.LastErrorAge = h.LastErrorRecovered, h.LastErrorAge
	d.LastExportAge, d.LastSuccessAge = h.LastExportAge, h.LastSuccessAge
	return otlpTracesSection{Enabled: true, OTLPTracesStatusDetails: d}
}

// otlpLogsSection is the log export's part of the OTLP section:
// {"enabled": false} alone while otlp.logs is off.
type otlpLogsSection struct {
	Enabled bool `json:"enabled"`
	*OTLPLogsStatusDetails
}

// OTLPLogsStatusDetails is the log export's part while it is on, exported
// for encoding/json as OTLPStatusDetails is. Readiness is not among it: the
// log export does not make the exporter unready.
type OTLPLogsStatusDetails struct {
	// Endpoint is otlp.logs.endpoint with its credentials withheld.
	Endpoint string `json:"endpoint"`
	Level    string `json:"level"`
	Interval string `json:"interval"`
	// LastExport is when the last export began, LastResult how it went
	// and LastRecords the records it carried.
	LastExport  string `json:"last_export,omitempty"`
	LastResult  string `json:"last_result,omitempty"`
	LastRecords int    `json:"last_records,omitempty"`
	LastSuccess string `json:"last_success,omitempty"`
	Failing     bool   `json:"failing"`
	Failures    int    `json:"consecutive_failures"`
	LastError   string `json:"last_error,omitempty"`
	LastErrorAt string `json:"last_error_at,omitempty"`
	// LastErrorRecovered, given with LastError alone, says an export after
	// the one LastError is of, the last, got through; LastErrorAge is
	// LastErrorAt's age as the page writes it.
	LastErrorRecovered *bool  `json:"last_error_recovered,omitempty"`
	LastErrorAge       string `json:"-"`
	// LastExportAge and LastSuccessAge are LastExport and LastSuccess as
	// the page writes them.
	LastExportAge  string `json:"-"`
	LastSuccessAge string `json:"-"`
	// Pending are the records waiting, MaxPending
	// otlp.logs.max_pending_records.
	Pending    int `json:"pending_records"`
	MaxPending int `json:"max_pending_records"`
	Sent       int `json:"records_sent"`
	// Dropped is http_exporter_otlp_log_records_dropped_total, DroppedBy
	// the same by why.
	Dropped   int                `json:"records_dropped"`
	DroppedBy otlpLogDroppedKind `json:"records_dropped_by_reason"`
	Succeeded int                `json:"exports_succeeded"`
	FailedAll int                `json:"exports_failed"`
}

// otlpLogDroppedKind is the log records given up on, by why
// (otlpItemDropReason).
type otlpLogDroppedKind struct {
	PendingCap int `json:"over_max_pending_records"`
	Refused    int `json:"refused"`
	Shutdown   int `json:"last_export_at_shutdown"`
}

// otlpLogsSectionFor is the log export's part of the OTLP section with cfg
// in force, as of now.
func (s *Server) otlpLogsSectionFor(cfg model.OTLPConfig, now time.Time) otlpLogsSection {
	if s.otlpLogs == nil || !otlpLogsOn(cfg) {
		return otlpLogsSection{}
	}
	interval := otlpIntervalOr(cfg.Logs.Interval, model.DefaultOTLPLogsInterval)
	maxPending := cfg.Logs.MaxPendingRecords
	if maxPending <= 0 {
		maxPending = model.DefaultOTLPLogsMaxPendingRecords
	}
	d := &OTLPLogsStatusDetails{Endpoint: redactedOTLPEndpoint(cfg.Logs.Endpoint), Level: cfg.Logs.Level, Interval: interval.String(), MaxPending: maxPending}
	l := s.otlpLogs
	l.mu.Lock()
	defer l.mu.Unlock()
	d.Pending, d.Sent, d.Succeeded, d.FailedAll = len(l.queue), l.sent, l.successes, l.failures
	d.Dropped = l.droppedLocked()
	d.DroppedBy = otlpLogDroppedKind{PendingCap: l.dropped[otlpItemDropPendingCap], Refused: l.dropped[otlpItemDropRefused], Shutdown: l.dropped[otlpItemDropShutdown]}
	h := l.shownLocked(cfg.Logs.Endpoint, now)
	d.LastExport, d.LastResult, d.LastRecords, d.LastSuccess = h.LastExport, h.LastResult, h.LastItems, h.LastSuccess
	d.Failing, d.Failures, d.LastError, d.LastErrorAt = h.Failing, h.Failures, h.LastError, h.LastErrorAt
	d.LastErrorRecovered, d.LastErrorAge = h.LastErrorRecovered, h.LastErrorAge
	d.LastExportAge, d.LastSuccessAge = h.LastExportAge, h.LastSuccessAge
	return otlpLogsSection{Enabled: true, OTLPLogsStatusDetails: d}
}

// otlpExporterInstanceStatus is the attribute naming the replica on every
// resource it sends, with the value in force, as the configuration's check
// resolved it.
type otlpExporterInstanceStatus struct {
	Attribute string `json:"attribute"`
	Value     string `json:"value"`
}

// otlpExportedKind is what the exports carry.
type otlpExportedKind struct {
	Probes        bool `json:"probes"`
	StaticTargets int  `json:"static_targets"`
	SelfMetrics   bool `json:"self_metrics"`
}

// otlpDroppedKind is the data points given up on, by why (otlpDropReason).
type otlpDroppedKind struct {
	Refused    int `json:"refused"`
	Rejected   int `json:"rejected"`
	PendingCap int `json:"over_max_pending_points"`
	Shutdown   int `json:"last_export_at_shutdown"`
}

// otlpLastExport is the last export's line.
type otlpLastExport struct {
	Started    string  `json:"started"`
	Age        float64 `json:"age_seconds"`
	Duration   float64 `json:"duration_seconds"`
	Result     string  `json:"result"`
	Requests   int     `json:"requests"`
	DataPoints int     `json:"data_points"`
	Rejected   int64   `json:"rejected_points"`
	Retries    int     `json:"retries"`
	// AgeText and DurationText are Age and Duration as the page writes
	// them.
	AgeText      string `json:"-"`
	DurationText string `json:"-"`
}

// shownOTLPError is err as the status page shows it: its URLs' credentials
// withheld, what reads as a credential masked, and cut, as a static
// target's error is (shownStatusError).
func shownOTLPError(err error) string {
	return shownFailureText(boundedTripFailure(fetch.RedactURLErrors(err)).Error())
}

// otlpStatusSectionFor is the OTLP section with cfg in force, as of now.
// exportedTargets is how many of the static targets in force set
// export_via_otlp.
func (s *Server) otlpStatusSectionFor(cfg model.OTLPConfig, exportedTargets int, now time.Time) otlpStatusSection {
	if !cfg.Enabled || cfg.Endpoint == "" {
		return otlpStatusSection{}
	}
	interval := time.Duration(cfg.Interval)
	if interval <= 0 {
		interval = 30 * time.Second
	}
	maxPending := cfg.MaxPendingPoints
	if maxPending <= 0 {
		maxPending = model.DefaultOTLPMaxPendingPoints
	}
	d := &OTLPStatusDetails{
		Endpoint:     fetch.RedactURLString(cfg.Endpoint, fetch.MaskCredentialQueryValues),
		Protocol:     otlpProtocol,
		Interval:     interval.String(),
		Exported:     otlpExportedKind{Probes: true, StaticTargets: exportedTargets, SelfMetrics: true},
		Allocator:    s.allocatorStatus != nil,
		MaxPending:   maxPending,
		UnreadyAfter: max(cfg.UnreadyAfterFailures, 0),
		Settings:     s.otlpSettingsFor(cfg),
		Logs:         s.otlpLogsSectionFor(cfg, now),
		Traces:       s.otlpTracesSectionFor(cfg, now),
	}
	if e := cfg.ExporterInstance; e.Enabled && e.Attribute != "" && e.Value != "" {
		d.ExporterInstance = &otlpExporterInstanceStatus{Attribute: e.Attribute, Value: e.Value}
	}
	if s.allocatorStatus != nil {
		if shared := s.allocatorStatus().OTLPShared; shared.Others > 0 {
			d.SharedIdentity = &shared
		}
	}
	s.otlpMu.Lock()
	d.Pending = s.otlpPoints
	s.otlpMu.Unlock()

	o := s.otlp
	o.mu.Lock()
	d.Retries, d.Sent, d.Succeeded, d.FailedAll = o.retries, o.sent, o.successes, o.failures
	d.Dropped = o.droppedLocked()
	d.DroppedBy = otlpDroppedKind{Refused: o.dropped[otlpDropRefused], Rejected: o.dropped[otlpDropRejected], PendingCap: o.dropped[otlpDropPendingCap], Shutdown: o.dropped[otlpDropShutdown]}
	// The record of another endpoint, before the first export since a
	// reload changed it, is not this one's.
	var h otlpHistory
	var unreadySince time.Time
	if o.endpoint == cfg.Endpoint {
		h, d.Failures = o.history, o.consecutiveFailures
		// Read under mu: the next failure appends to the times.
		unreadySince = h.unreadySince(d.UnreadyAfter)
		h.failureEnds = nil
	}
	o.mu.Unlock()

	d.Failing = d.Failures > 0
	if !h.last.started.IsZero() {
		last := h.last
		e := &otlpLastExport{
			Started:  last.started.UTC().Format(time.RFC3339),
			Age:      max(now.Sub(last.started), 0).Seconds(),
			Duration: last.duration.Seconds(),
			Result:   statusFailed, Requests: last.requests, DataPoints: last.points, Rejected: last.rejected, Retries: last.retries,
			AgeText:      shortDuration(max(now.Sub(last.started), 0)),
			DurationText: shownScrapeDuration(last.duration),
		}
		switch {
		case h.ok && last.rejected > 0:
			e.Result = statusPartialSuccess
		case h.ok:
			e.Result = statusSuccess
		}
		d.LastExport = e
	}
	if !h.lastSuccess.IsZero() {
		d.LastSuccess = h.lastSuccess.UTC().Format(time.RFC3339)
		d.LastSuccessAge = shortDuration(max(now.Sub(h.lastSuccess), 0))
	}
	d.LastError = h.errorText
	if !h.failedAt.IsZero() {
		d.LastErrorAt = h.failedAt.UTC().Format(time.RFC3339)
		d.LastErrorAge = shortDuration(max(now.Sub(h.failedAt), 0))
	}
	// An export that got through resets the failures in a row, so none
	// with an error kept means a later export succeeded.
	d.LastErrorRecovered = errorRecovered(d.LastError, !d.Failing)
	if d.UnreadyAfter > 0 {
		// What /ready answers, from the same reasons, not from the failed
		// exports alone. The exporter is also unready while it shuts down
		// and, in allocator mode, before its first bundle. It is read after
		// o.mu is released, because notReadyReasons takes it.
		d.Readiness = "ready"
		if reasons := s.notReadyReasons(); len(reasons) > 0 {
			d.Readiness, d.UnreadyReasons = "unready", reasons
			if reasons[0] != shuttingDownReason && d.Failures >= d.UnreadyAfter && !unreadySince.IsZero() {
				d.UnreadySince = unreadySince.UTC().Format(time.RFC3339)
			}
		}
	}
	return otlpStatusSection{Enabled: true, OTLPStatusDetails: d}
}
