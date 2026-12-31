//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// traceIDsOf are the trace_id of each of stderr's lines msg, "" for a line
// without one.
func traceIDsOf(t *testing.T, stderr *lockedBuffer, msg string) []string {
	t.Helper()
	var ids []string
	for line := range strings.SplitSeq(strings.TrimSpace(stderr.String()), "\n") {
		var fields struct {
			Msg     string `json:"msg"`
			TraceID string `json:"trace_id"`
		}
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		if fields.Msg == msg {
			ids = append(ids, fields.TraceID)
		}
	}
	if len(ids) == 0 {
		t.Fatalf("no line %q:\n%s", msg, stderr.String())
	}
	return ids
}

// With --log.trace-id, a probe's line on stderr carries its trace's id,
// exported or dropped, and its OTLP record is as it is without the flag: the
// id in its own field alone, and only of an exported trace.
func TestALineCarriesItsProbesTraceID(t *testing.T) {
	slow := testutil.SlowTarget(t, time.Second, http.StatusInternalServerError, "text/plain", "value=3\n")
	fast := testutil.Target(t, http.StatusInternalServerError, "text/plain", "value=3\n")
	receiver := newLogReceiver(t)
	server, stderr := linkedServer(t, receiver, 500*time.Millisecond, nil)
	server.SetLogTraceID(true)
	for _, target := range []string{slow.URL, fast.URL} {
		probeOnce(t, server, "/probe?collector=text&target="+url.QueryEscape(target), nil)
	}
	exportTracesNow(server)
	exportLogsNow(server)
	ids := traceIDsOf(t, stderr, "probe failed")
	if len(ids) != 2 || !hexTraceID.MatchString(ids[0]) || !hexTraceID.MatchString(ids[1]) || ids[0] == ids[1] {
		t.Fatalf("the two probes' lines have trace ids %q", ids)
	}
	spans := receiver.spans(t)
	if len(spans) == 0 || spans[0].TraceID != ids[0] {
		t.Errorf("the slow probe's line has trace id %q; its spans are %+v", ids[0], spans)
	}
	records := receiver.logRecords(t)
	for address, want := range map[string]string{slow.URL: ids[0], fast.URL: ""} {
		r := recordOf(t, records, "probe failed", strings.TrimPrefix(address, "http://"))
		if _, there := attributesOf(r)[logTraceIDKey]; there || r.TraceID != want {
			t.Errorf("the record has traceId %q, want %q, and attributes %+v", r.TraceID, want, r.Attributes)
		}
	}
}

// Without the trace export, the id is the caller's, or one made for the log.
func TestALineCarriesATraceIDWithoutTheTraceExport(t *testing.T) {
	target := testutil.Target(t, http.StatusInternalServerError, "text/plain", "value=3\n")
	server, stderr := linkedServer(t, newLogReceiver(t), time.Second, func(c *model.Config) {
		c.OTLP.Traces.Enabled = false
	})
	server.SetLogTraceID(true)
	const caller = "4bf92f3577b34da6a3ce929d0e0e4736"
	probe := "/probe?collector=text&target=" + url.QueryEscape(target.URL)
	probeOnce(t, server, probe, http.Header{"Traceparent": {"00-" + caller + "-00f067aa0ba902b7-01"}})
	if ids := traceIDsOf(t, stderr, "probe failed"); ids[0] != caller {
		t.Errorf("the line has trace id %q, want the caller's", ids[0])
	}
	// The next is the same failure, logged as a repeat, at debug only: of
	// another path, it is one of its own.
	probeOnce(t, server, probe+"&path=/other", nil)
	if ids := traceIDsOf(t, stderr, "probe failed"); len(ids) != 2 || !hexTraceID.MatchString(ids[1]) || ids[1] == caller {
		t.Errorf("the lines have trace ids %q, want a new one last", ids)
	}
}

// A static target's scrape has an id of its own.
func TestALineCarriesItsScrapesTraceID(t *testing.T) {
	target := testutil.Target(t, http.StatusInternalServerError, "text/plain", "value=3\n")
	server := tracesServer(t, newLogReceiver(t), time.Second, nil, &model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{
		{Name: "one", Collector: "text", Target: target.URL, Interval: model.Duration(time.Minute)},
	}})
	stderr := &lockedBuffer{}
	logs := NewOTLPLogs(slog.NewJSONHandler(stderr, nil))
	server.SetOTLPLogs(logs)
	server.logger = slog.New(logs.Handler())
	server.SetLogTraceID(true)
	server.scrapeStaticTargets(context.Background(), 0)
	if ids := traceIDsOf(t, stderr, "static target scrape failed"); !hexTraceID.MatchString(ids[0]) {
		t.Errorf("the scrape's line has trace id %q", ids[0])
	}
}

// A run of the Collectors page shows the id under Logged, the one its OTLP
// tab shows, on every line, and none without the flag.
func TestARunsLoggedLinesCarryItsTraceID(t *testing.T) {
	server, _ := linkedServer(t, newLogReceiver(t), time.Second, nil)
	server.SetDebug(DebugEdit)
	run := pasted("name: failing\nrequest:\n  type: http\ndecoder:\n  type: json\ntransform:\n  type: jq\nmetrics:\n  - name: m\n    type: gauge\n    expression: .state\n    error_mode: log\n", `{"state": "broken"}`)
	if notes := postRun(t, server, run, http.StatusOK).Notes; len(notes) == 0 || slices.ContainsFunc(notes, func(line string) bool { return strings.Contains(line, logTraceIDKey) }) {
		t.Errorf("without --log.trace-id, Logged has %q", notes)
	}
	server.SetLogTraceID(true)
	answer := postRun(t, server, run, http.StatusOK)
	records := answer.OTLP.Logs.Records
	if len(records) < 2 || len(answer.Notes) != len(records) {
		t.Fatalf("Logged has %q, the OTLP tab %+v", answer.Notes, records)
	}
	for i, line := range answer.Notes {
		if id := records[i].TraceID; !hexTraceID.MatchString(id) || id != records[0].TraceID || !strings.HasSuffix(line, " trace_id="+id) {
			t.Errorf("Logged has %q, the OTLP tab the trace id %q", line, id)
		}
	}
}

// A run that panics sends its reader to the exporter's log for the stack: the
// line there has the run's trace id, and its OTLP record is linked to
// nothing, as the run's trace is never exported.
func TestARunsLineOnStderrCarriesItsTraceID(t *testing.T) {
	fetch.RequestTypes["panics"] = &fetch.RequestType{
		Name: "panics", Fields: []string{"path"}, TargetFields: []string{"path"},
		Requester: fetchOnly(func(context.Context, string, *model.Collector, fetch.RequestOverrides, http.Header) (*fetch.HTTPResponse, error) {
			panic("boom")
		}),
	}
	t.Cleanup(func() { delete(fetch.RequestTypes, "panics") })
	receiver := newLogReceiver(t)
	server, stderr := linkedServer(t, receiver, time.Second, func(c *model.Config) {
		broken := testutil.Collector("broken", "text")
		broken.Request = model.RequestConfig{Type: "panics", Path: "/data"}
		c.Collectors = append(c.Collectors, broken)
	})
	server.SetDebug(DebugFull)
	server.SetLogTraceID(true)
	answer := postRun(t, server, map[string]any{"configured": "broken", "target": "panics://data"}, http.StatusOK)
	line := "debug page panicked"
	if id := traceIDsOf(t, stderr, line)[0]; !hexTraceID.MatchString(id) || !strings.Contains(strings.Join(answer.Notes, "\n"), " trace_id="+id) {
		t.Errorf("the line on stderr has trace id %q, Logged has %q", id, answer.Notes)
	}
	exportLogsNow(server)
	if r := recordOf(t, receiver.logRecords(t), line, ""); r.TraceID != "" {
		t.Errorf("the record is linked to the run's trace %q, which is never exported", r.TraceID)
	}
}
