package exporter

import (
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The Collectors page's helpers that touch no element of the page
// (pages/debug-lib.js), run under Node as the page runs them.

// runDebugLib runs script after the page's helpers under Node and returns
// what it printed. A test is skipped where Node is not installed.
func runDebugLib(t *testing.T, script string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed: the Collectors page's helpers are run under Node")
	}
	cmd := exec.Command(node, "-")
	cmd.Stdin = strings.NewReader(pageFile("debug-lib.js") + "\n" + script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return string(out)
}

// pageSamples is what the page's table makes of series, the text a run
// answered (samplesOf).
func pageSamples(t *testing.T, series string) []debugSample {
	t.Helper()
	text, err := json.Marshal(series)
	if err != nil {
		t.Fatal(err)
	}
	out := runDebugLib(t, "process.stdout.write(JSON.stringify(samplesOf("+string(text)+")));")
	var samples []debugSample
	if err := json.Unmarshal([]byte(out), &samples); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return samples
}

// The table's rows are read from the series' text, which a run sends once,
// and are the rows the series themselves make (debugSamples), whatever the
// names, labels and values are: a histogram's and a summary's lines, a
// name that is not classic, quoted, label values with every character the
// text escapes and the braces and commas it does not, NaN and ±Inf, a
// timestamp, a metric's series apart, and no labels at all.
func TestTheDebugPagesTableIsReadFromTheSeriesText(t *testing.T) {
	stamp := int64(1700000000000)
	set := &model.MetricSet{Metrics: []model.Metric{
		{Name: "temp", Help: "Temperature, \\ and \n.", Type: model.GaugeMetricType, Value: 21.5, Labels: map[string]string{"room": "kitchen"}},
		{Name: "jobs_total", Type: model.CounterMetricType, Value: 3},
		{Name: "temp", Type: model.GaugeMetricType, Value: math.NaN(), Labels: map[string]string{"room": `a "quoted", {braced} = \ back` + "\nline"}},
		{Name: "latency_seconds", Type: model.HistogramMetricType, Labels: map[string]string{"path": "/"}, Histogram: &model.Histogram{Buckets: []model.Bucket{{UpperBound: math.Inf(1), CumulativeCount: 6}, {UpperBound: 0.5, CumulativeCount: 4}}, Sum: 2.25, Count: 6}},
		{Name: "rpc_seconds", Type: model.SummaryMetricType, Summary: &model.Summary{Quantiles: []model.Quantile{{Quantile: 0.9, Value: 0.3}, {Quantile: 0.5, Value: 0.1}}, Sum: 7, Count: 40}},
		{Name: "http.server.duration", Type: model.GaugeMetricType, Value: math.Inf(-1), Labels: map[string]string{"http.method": "GET", "code": "200"}},
		{Name: "stamped", Type: model.UntypedMetricType, Value: 1e-9, Timestamp: &stamp},
		{Name: "big", Type: model.UntypedMetricType, Value: math.Inf(1)},
	}}
	series := string(debugExposition(set))
	if !strings.Contains(series, `{"http.server.duration",code="200","http.method"="GET"} -Inf`) {
		t.Fatalf("the text does not quote the names that are not classic:\n%s", series)
	}
	got, want := pageSamples(t, series), debugSamples(set)
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("the page reads\n%s\nwant\n%s\nof\n%s", gotJSON, wantJSON, series)
	}
	if got := pageSamples(t, ""); len(got) != 0 {
		t.Errorf("no series read as %+v", got)
	}
	// Read a page at a time, the pages cut between a metric's samples, the
	// rows are the same: the metric and type of the TYPE line before carry
	// over to the next page.
	text, err := json.Marshal(series)
	if err != nil {
		t.Fatal(err)
	}
	out := runDebugLib(t, `const text = `+string(text)+`, at = { metric: "", type: "untyped" }, lines = text.split("\n"), rows = [];
for (let i = 0; i < lines.length; i += 3) for (const row of samplesOf(lines.slice(i, i + 3).join("\n") + "\n", at)) rows.push(row);
process.stdout.write(JSON.stringify(rows));`)
	if out != string(wantJSON) {
		t.Errorf("read a page at a time:\n%s\nwant\n%s", out, wantJSON)
	}
}

// Whatever an endpoint the page asks answers, the page says what it was:
// JSON of the exporter's, a refusal with its error included, is read; JSON
// with a failure's status and no error, an HTML page of a proxy or a
// sign-in, plain text and JSON that is not, each an error that names the
// endpoint, the status and the type, with a bounded excerpt of the text
// and no parser's complaint.
func TestTheDebugPageSaysWhatAnEndpointAnswered(t *testing.T) {
	out := runDebugLib(t, `
const cases = [
  ["json", new Response('{"ok":true}', { status: 200, headers: { "Content-Type": "application/json" } })],
  ["refused", new Response('{"error":"line 3: unknown key"}', { status: 422, statusText: "Unprocessable Entity", headers: { "Content-Type": "application/json; charset=utf-8" } })],
  ["failed json", new Response('{"message":"no"}', { status: 500, statusText: "Internal Server Error", headers: { "Content-Type": "application/json" } })],
  ["proxy page", new Response("<html><head><style>p{}</style><script>var x=1</script></head><body><!-- upstream web-7 --><h1>502 Bad Gateway</h1><p>nginx &amp; co</p>" + "x".repeat(5000) + "</body></html>", { status: 502, statusText: "Bad Gateway", headers: { "Content-Type": "text/html" } })],
  ["sign-in", new Response("Unauthorized", { status: 401, statusText: "Unauthorized", headers: { "Content-Type": "text/plain" } })],
  ["broken json", new Response('{"ok":', { status: 200, headers: { "Content-Type": "application/json" } })],
  ["no type", new Response(null, { status: 404, statusText: "Not Found" })],
  ["array", new Response("[1]", { status: 200, headers: { "Content-Type": "application/json" } })],
];
(async () => {
  const out = {};
  for (const [name, response] of cases) {
    try {
      out[name] = { answer: await answerOf(response, "The run") };
    } catch (error) {
      out[name] = { error: error.message, kind: error.name, status: error.status };
    }
  }
  process.stdout.write(JSON.stringify(out));
})();
`)
	type result struct {
		Answer map[string]any `json:"answer"`
		Error  string         `json:"error"`
		Kind   string         `json:"kind"`
		Status int            `json:"status"`
	}
	var got map[string]result
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got["json"].Answer["ok"] != true || got["refused"].Answer["error"] != "line 3: unknown key" {
		t.Errorf("JSON of the exporter's: %+v, %+v", got["json"], got["refused"])
	}
	for name, want := range map[string][]string{
		"failed json": {"The run answered 500 Internal Server Error"},
		"proxy page":  {"The run answered 502 Bad Gateway with text/html, not the JSON the page asks for", "a proxy in front of the exporter may not have reached it", ": 502 Bad Gateway nginx & co xxx"},
		"sign-in":     {"The run answered 401 Unauthorized with text/plain", "web.basic_auth", ": Unauthorized"},
		"broken json": {"The run answered 200 with JSON that could not be read"},
		"no type":     {"The run answered 404 Not Found with no Content-Type", "web.ui.debug"},
		"array":       {"The run answered 200 with JSON that is no object"},
	} {
		r := got[name]
		if r.Kind != "AnswerError" || r.Answer != nil {
			t.Errorf("%s: %+v, want an AnswerError", name, r)
			continue
		}
		for _, part := range want {
			if !strings.Contains(r.Error, part) {
				t.Errorf("%s: %q lacks %q", name, r.Error, part)
			}
		}
		if strings.Contains(r.Error, "Unexpected token") || strings.Contains(r.Error, "<") || strings.Contains(r.Error, "web-7") || len(r.Error) > 600 {
			t.Errorf("%s: %q", name, r.Error)
		}
	}
	if !strings.HasSuffix(got["proxy page"].Error, "…") || got["proxy page"].Status != 502 {
		t.Errorf("the excerpt is not bounded: %+v", got["proxy page"])
	}
}

// The CSV of the series table is RFC 4180: a header, then a row a line, in
// CRLF, after a byte order mark; a cell with a comma, a quote, a line break
// or blanks at its ends in quotes, its quotes doubled; a label a row lacks
// empty; a target's text that a spreadsheet would read as a formula after a
// single quote, while a value, which the exporter writes, is as it is.
func TestTheDebugPagesCSVIsEscaped(t *testing.T) {
	out := runDebugLib(t, `process.stdout.write(JSON.stringify(csvOf([
  { name: "temp", labels: { room: 'a "b", c', note: "two\nlines" }, value: "-1.5", type: "gauge" },
  { name: "temp", labels: { room: "=HYPERLINK(\"x\")" }, value: "+Inf", type: "gauge" },
  { name: "up", value: "NaN", type: "untyped" },
  { name: "x", labels: { room: " padded " }, value: "1", type: "gauge" },
], ["note", "room"])));`)
	var csv string
	if err := json.Unmarshal([]byte(out), &csv); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := "\ufeffname,note,room,value,type\r\n" +
		"temp,\"two\nlines\",\"a \"\"b\"\", c\",-1.5,gauge\r\n" +
		"temp,,\"'=HYPERLINK(\"\"x\"\")\",+Inf,gauge\r\n" +
		"up,,,NaN,untyped\r\n" +
		"x,,\" padded \",1,gauge\r\n"
	if csv != want {
		t.Errorf("the CSV is\n%q\nwant\n%q", csv, want)
	}
}

// The timeline of a run's requests draws the phases each timed and none it
// did not, saying why (missingPhases) rather than drawing them as 0, and a
// request never sent has no bar. The time between one request
// and the next is a row of its own, which says what the trip waited for
// when the request before says.
func TestTheDebugPagesTimelineShowsOnlyWhatWasTimed(t *testing.T) {
	out := runDebugLib(t, `process.stdout.write(JSON.stringify(waterfallOf([
  { method: "GET", url: "https://api.example/a", start_ms: 1, duration_ms: 50, wait: "then waited 20ms, retry.backoff",
    phases: [{ name: "dns", start_ms: 1, end_ms: 3 }, { name: "connect", start_ms: 3, end_ms: 6 }, { name: "tls", start_ms: 6, end_ms: 20 }, { name: "first_byte", start_ms: 1, end_ms: 45 }] },
  { method: "GET", url: "https://api.example/a", start_ms: 71, duration_ms: 9, attempt: 1,
    phases: [{ name: "first_byte", start_ms: 71, end_ms: 79 }] },
  { method: "GET", url: "http://plain.example/", start_ms: 80, duration_ms: 5, phases: [{ name: "connect", start_ms: 80, end_ms: 81 }, { name: "first_byte", start_ms: 80, end_ms: 84 }] },
  { method: "GET", url: "https://other.example/" },
  { method: "EXEC", url: "ssh://host/", start_ms: 90, duration_ms: 10, phases: [{ name: "connection.connect", start_ms: 90, end_ms: 92 }] },
])));`)
	var got struct {
		End  float64 `json:"end"`
		Rows []struct {
			Kind      string   `json:"kind"`
			Sent      bool     `json:"sent"`
			Start     *float64 `json:"start"`
			End       *float64 `json:"end"`
			FirstByte *float64 `json:"firstByte"`
			Wait      string   `json:"wait"`
			Missing   []string `json:"missing"`
			Phases    []struct {
				Name       string
				Start, End float64
			} `json:"phases"`
		} `json:"rows"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got.End != 100 || len(got.Rows) != 7 {
		t.Fatalf("the timeline: %s", out)
	}
	first, gap, retried, plain, unsent, ssh := got.Rows[0], got.Rows[1], got.Rows[2], got.Rows[3], got.Rows[4], got.Rows[6]
	if len(first.Phases) != 3 || first.FirstByte == nil || *first.FirstByte != 45 || len(first.Missing) != 0 {
		t.Errorf("the first request: %+v", first)
	}
	if gap.Kind != "gap" || *gap.Start != 51 || *gap.End != 71 || gap.Wait != "then waited 20ms, retry.backoff" {
		t.Errorf("the wait: %+v", gap)
	}
	if len(retried.Phases) != 0 || retried.FirstByte == nil || strings.Join(retried.Missing, "|") != "reused an open connection, so no dns, connect or tls" {
		t.Errorf("the request on a kept connection: %+v", retried)
	}
	if strings.Join(plain.Missing, "|") != "no dns lookup" {
		t.Errorf("the plain HTTP request: %+v", plain)
	}
	if unsent.Sent || unsent.Start != nil {
		t.Errorf("the request never sent: %+v", unsent)
	}
	if got.Rows[5].Kind != "gap" || ssh.Kind != "request" || len(ssh.Phases) != 1 || len(ssh.Missing) != 0 {
		t.Errorf("the SSH request: %+v, after %+v", ssh, got.Rows[5])
	}
}

// Requests sent at once, as a chain's fan-out sends them, end in another
// order than they are listed: the timeline's gap is the time no request was
// in flight, from the latest end so far, never from the end of a request
// listed last while one listed before it was still waiting for its answer.
func TestTheDebugPagesTimelineGapsWaitForEveryRequestInFlight(t *testing.T) {
	out := runDebugLib(t, `process.stdout.write(JSON.stringify(waterfallOf([
  { method: "GET", url: "ssh://host/a", start_ms: 0, duration_ms: 100, wait: "slow" },
  { method: "GET", url: "ssh://host/b", start_ms: 10, duration_ms: 10, wait: "fast" },
  { method: "GET", url: "ssh://host/c", start_ms: 30, duration_ms: 10 },
  { method: "GET", url: "ssh://host/d", start_ms: 150, duration_ms: 10 },
]).rows.map((row) => row.kind === "gap" ? [row.start, row.end, row.wait] : row.request.url)));`)
	want := `["ssh://host/a","ssh://host/b","ssh://host/c",[100,150,"slow"],"ssh://host/d"]`
	if strings.TrimSpace(out) != want {
		t.Errorf("the timeline's rows:\n got %s\nwant %s", out, want)
	}
}

// The run's stages are rows after its requests. The stage that made the
// requests is said on the row of a single one, has a row above several, and
// is a row like the others when no request was sent.
func TestTheDebugPagesTimelineHasTheRunsStages(t *testing.T) {
	const stages = `[{ stage: "http", outcome: "ok", fetch: true, start_ms: 0, duration_ms: 20 }, { stage: "decode", outcome: "ok", start_ms: 20, duration_ms: 1 }, { stage: "transform", outcome: "failed", start_ms: 21, duration_ms: 9 }]`
	const one, two = `{ method: "GET", url: "ssh://a", start_ms: 1, duration_ms: 9 }`, `{ method: "GET", url: "ssh://b", start_ms: 10, duration_ms: 9 }`
	for _, c := range []struct{ requests, want string }{
		{"[" + one + "]", `[30,"ssh://a+http","decode","transform"]`},
		{"[" + one + ", " + two + "]", `[30,"http","ssh://a","ssh://b","decode","transform"]`},
		{`[{ method: "GET", url: "ssh://a" }]`, `[30,"ssh://a","http","decode","transform"]`},
		{"undefined", `[30,"http","decode","transform"]`},
	} {
		out := runDebugLib(t, `const model = waterfallOf(`+c.requests+`, `+stages+`);
process.stdout.write(JSON.stringify([model.end, ...model.rows.map((row) => row.kind === "stage" ? row.stage.stage : row.request.url + (row.stage ? "+" + row.stage.stage : ""))]));`)
		if strings.TrimSpace(out) != c.want {
			t.Errorf("requests %s:\n got %s\nwant %s", c.requests, out, c.want)
		}
	}
}

// Why an HTTP request has no time for a phase: an answered one that made no
// connection reused an open one, whatever its status; a new connection to an
// address looked no name up; and one that failed or was cancelled ended
// first, which says nothing of a reused connection.
func TestTheDebugPagesTimelineSaysWhyAPhaseIsMissing(t *testing.T) {
	for _, c := range []struct {
		url, timed string
		ended      bool
		want       string
	}{
		{"http://127.0.0.1:8190/a", "first_byte", false, "reused an open connection, so no dns or connect"},
		{"http://api.example/", "first_byte", true, "reused an open connection, so no dns or connect"},
		{"https://api.example/", "first_byte", false, "reused an open connection, so no dns, connect or tls"},
		{"http://127.0.0.1:8190/a", "connect,first_byte", false, "no dns: the target is an IP address"},
		{"https://[::1]:8190/a", "connect,tls,first_byte", false, "no dns: the target is an IP address"},
		{"http://api.example/", "connect,first_byte", false, "no dns lookup"},
		{"https://api.example/", "dns,connect,tls,first_byte", false, ""},
		{"http://api.example/", "", false, "phases not timed"},
		{"http://127.0.0.1:1/", "", true, "ended before any phase finished"},
		{"https://api.example/", "dns", true, "ended before connect"},
		{"https://api.example/", "dns,connect", true, "ended before tls"},
		{"http://api.example/", "dns,connect", true, "ended before first byte"},
		{"ssh://host/", "", false, ""},
	} {
		out := runDebugLib(t, fmt.Sprintf(`process.stdout.write(missingPhases(%q, new Set(%q.split(",").filter(Boolean)), %t).join("|"));`, c.url, c.timed, c.ended))
		if out != c.want {
			t.Errorf("%s, timed %q, ended %t: got %q, want %q", c.url, c.timed, c.ended, out, c.want)
		}
	}
}

// A parameter left empty is not sent, by Probe, a run or what is copied; a
// header_<name> given again keeps the values it has.
func TestTheDebugPageSendsNoEmptyParameter(t *testing.T) {
	out := runDebugLib(t, pageFile("param-rows.js")+`
process.stdout.write(JSON.stringify(withoutEmpty({ param_a: "", param_b: "0", header_x: ["", "1", "2"], header_y: ["", "3"], header_z: ["", ""] })));
`)
	if want := `{"param_b":"0","header_x":["1","2"],"header_y":"3"}`; strings.TrimSpace(out) != want {
		t.Errorf("sent %s, want %s", out, want)
	}
}

// The page's runs: an answer is shown and becomes the result the inputs are
// compared with; a failure, a timeout or Cancel leaves the result shown as
// it was; Cancel aborts the run in progress and nothing when none is; a new
// run aborts the one before it, which then ends superseded, never shown, and
// so does a run dropped for a probe.
func TestTheDebugPagesRunsEndAsTheyShould(t *testing.T) {
	out := runDebugLib(t, `
const state = new RunState(), log = [];
const a = state.start("A", { target: "a" });
log.push(state.stale("A"), state.end(a, null), state.shown.key, state.stale("A"), state.stale("B"));
const b = state.start("B", {});
log.push(state.end(b, new TypeError("Failed to fetch")), state.shown.key, state.stale("B"));
log.push(state.cancel());
const c = state.start("C", {});
log.push(state.cancel(), c.controller.signal.aborted, state.end(c, new DOMException("Cancelled", "AbortError")), state.shown.key);
const d = state.start("D", {}), e = state.start("E", {});
log.push(d.controller.signal.aborted, state.end(d, new DOMException("x", "AbortError")), state.end(e, null), state.shown.key, state.running === null);
const f = state.start("F", {});
state.drop();
log.push(f.controller.signal.aborted, state.running === null, state.end(f, new DOMException("x", "AbortError")), state.shown.key);
state.drop();
log.push(stableKey({ b: [1, { y: 2, x: 1 }], a: "q" }) === stableKey({ a: "q", b: [1, { x: 1, y: 2 }] }));
process.stdout.write(JSON.stringify(log));
`)
	want := `[false,"answered","A",false,true,"failed","A",true,false,true,true,"cancelled","A",true,"superseded","answered","E",true,true,true,"superseded","E",true]`
	if strings.TrimSpace(out) != want {
		t.Errorf("the runs went\n%s\nwant\n%s", out, want)
	}
}
