//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The Collectors page's table of a run's series (samplesOf) and the rename of
// its Probe a target radio.

// sampleLine is s written as the text format writes a sample line, its
// labels in name order.
func sampleLine(s debugSample) string {
	names := make([]string, 0, len(s.Labels))
	for name := range s.Labels {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(s.Name)
	if len(names) > 0 {
		b.WriteByte('{')
		for i, name := range names {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(name)
			b.WriteString(`="`)
			b.WriteString(s.Labels[name])
			b.WriteByte('"')
		}
		b.WriteByte('}')
	}
	return b.String() + " " + s.Value
}

// The page reads a run's series one sample at a time from the text: each with
// its name, the metric it is of, the metric's type, its labels and its value
// as the text writes it, a histogram's buckets, +Inf, _sum and _count and a
// summary's quantiles, _sum and _count each a sample, in the text's order.
func TestTheDebugPageAnswersEachSampleOfARun(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	written := "name: passthrough\nrequest: {type: http}\ntransform: {type: prometheus}\n"
	body := `# TYPE temp gauge
temp{room="kitchen"} 21.5
temp{room="attic"} NaN
# TYPE jobs_total counter
jobs_total 3
# TYPE latency_seconds histogram
latency_seconds_bucket{path="/",le="0.5"} 4
latency_seconds_bucket{path="/",le="+Inf"} 6
latency_seconds_sum{path="/"} 2.25
latency_seconds_count{path="/"} 6
# TYPE rpc_seconds summary
rpc_seconds{quantile="0.9"} 0.3
rpc_seconds{quantile="0.5"} 0.1
rpc_seconds_sum 7
rpc_seconds_count 40
# TYPE big untyped
big +Inf
`
	answer := postRun(t, server, map[string]any{"collector": written, "body": body, "content_type": "text/plain; version=0.0.4"}, http.StatusOK)
	if !answer.OK {
		t.Fatalf("the run failed: %+v", answer)
	}
	type row struct{ line, metric, typ string }
	var got []row
	for _, s := range pageSamples(t, answer.Series) {
		got = append(got, row{sampleLine(s), s.Metric, s.Type})
	}
	want := []row{
		{`temp{room="kitchen"} 21.5`, "temp", "gauge"},
		{`temp{room="attic"} NaN`, "temp", "gauge"},
		{`jobs_total 3`, "jobs_total", "counter"},
		{`latency_seconds_bucket{le="0.5",path="/"} 4`, "latency_seconds", "histogram"},
		{`latency_seconds_bucket{le="+Inf",path="/"} 6`, "latency_seconds", "histogram"},
		{`latency_seconds_sum{path="/"} 2.25`, "latency_seconds", "histogram"},
		{`latency_seconds_count{path="/"} 6`, "latency_seconds", "histogram"},
		{`rpc_seconds{quantile="0.5"} 0.1`, "rpc_seconds", "summary"},
		{`rpc_seconds{quantile="0.9"} 0.3`, "rpc_seconds", "summary"},
		{`rpc_seconds_sum 7`, "rpc_seconds", "summary"},
		{`rpc_seconds_count 40`, "rpc_seconds", "summary"},
		{`big +Inf`, "big", "untyped"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("samples:\n%v\nwant\n%v", got, want)
	}
	// The samples are the text's lines, in its order, to the character.
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(answer.Series), "\n") {
		if !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	var fromSamples []string
	for _, r := range got {
		fromSamples = append(fromSamples, r.line)
	}
	if !slices.Equal(lines, fromSamples) {
		t.Errorf("the samples are not the text's lines:\n%q\n%q", fromSamples, lines)
	}
	// A refused run has none.
	if refused := postRun(t, server, pasted("name: x\n", "{}"), http.StatusUnprocessableEntity); refused.Series != "" {
		t.Errorf("a refused run has series %q", refused.Series)
	}
}

// A lint finding names the metric it is about as the samples of that metric
// do, so the page puts it on their rows; a finding about a rule that gave no
// series names a metric no sample is of, and the page lists it above the
// table.
func TestTheDebugPagesLintFindingsNameTheMetricOfTheirSamples(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	written := `name: app
request: {type: http}
decoder: {type: json}
transform: {type: jq}
metrics:
  - {name: jobs, description: Jobs done, type: counter, expression: .jobs}
  - {name: idle, description: Idle, type: counter, items: '(.idle // [])[]', expression: .}
  - {name: queue_length, description: Jobs waiting, type: gauge, expression: .queue}
`
	answer := postRun(t, server, pasted(written, `{"jobs": 3, "queue": 2}`), http.StatusOK)
	of := map[string]bool{}
	samples := pageSamples(t, answer.Series)
	for _, s := range samples {
		of[s.Metric] = true
	}
	if !of["jobs"] || !of["queue_length"] || of["idle"] || len(samples) != 2 {
		t.Fatalf("samples %+v", samples)
	}
	byMetric := map[string]string{}
	for _, f := range answer.Lint {
		byMetric[f.Metric] = f.Rule
	}
	if byMetric["jobs"] != model.LintCounterTotal || byMetric["idle"] != model.LintCounterTotal {
		t.Fatalf("lint %+v", answer.Lint)
	}
	if _, found := byMetric["queue_length"]; found {
		t.Errorf("a finding on queue_length: %+v", answer.Lint)
	}
	script := debugPageScript(getPage(t, server, "/collectors?playground=1"))
	requireContains(t, script,
		`if (!metrics.has(f.metric)) { unplaced.push(f); continue; }`,
		`const findings = findingsOf.get(sample.metric);`,
		`", which no series is of: "`,
		`summary.title = findings.map((f) => "[" + f.rule + "] " + f.message).join("\n");`,
		`advice.textContent = "[" + f.rule + "] " + f.message;`)
}

// The page shows the series as a table by default and as the text beside
// it, the text's <pre> as it was; the table sorts by a header, filters by a
// box and by metric, says how many rows are left, draws at most 2000 and
// puts what a run answers in as text alone.
func TestTheDebugPageShowsTheSeriesAsATable(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	page := getPage(t, server, "/collectors?playground=1")
	requireContains(t, page,
		`<button type="button" role="tab" id="view-table" data-view="table" aria-controls="series-table-part" aria-selected="true">Table</button>`,
		`<button type="button" role="tab" id="view-text" data-view="text" aria-controls="series-text-part" aria-selected="false">Text</button>`,
		`<div id="series-text-part" role="tabpanel" aria-labelledby="view-text" hidden>
<pre id="series"></pre>
</div>`,
		`<input id="series-filter" type="search"`,
		`<select id="series-metric"><option value="">Every metric</option></select>`,
		`<div class="table-box" id="series-box" hidden><table class="series sortable" id="series-table">`,
		`.table-box { max-height: 520px; overflow: auto;`)
	script := debugPageScript(page)
	requireContains(t, script,
		`samples = answer.samples || [];`,
		`labelNames = [...names].sort();`,
		`sortDown = sortBy === column ? !sortDown : false;`,
		`const numberOf = (text) => text === "+Inf" ? Infinity : text === "-Inf" ? -Infinity : Number(text);`,
		`const numericLabels = new Set(["le", "quantile"]);`,
		`if (x === "" || y === "") return (x === "") - (y === "");`,
		`.toLowerCase();`,
		`$("series-filter").addEventListener("input", drawRows);`,
		`$("series-metric").addEventListener("change", drawRows);`,
		`rows.length + " of " + samples.length + " series"`,
		`const tableRows = 2000;`,
		`const drawn = rows.slice(0, tableRows);`,
		`"Showing the first " + tableRows + " of " + rows.length + "; filter to narrow. The text view has them all."`,
		`td.textContent = text;`,
		`store.setItem("debug.view", view)`,
		`const shown = refused ? "text" : view;`)
	if strings.Contains(script, "innerHTML") || strings.Contains(script, "insertAdjacentHTML") || strings.Contains(script, "outerHTML") {
		t.Error("the script writes HTML")
	}
}

// The response radio that probes a target says so: Probe a target, at full
// with a collector chosen and without; the radio's value and id, which the
// script and the URL's target= read, are as they were.
func TestTheDebugPageSaysProbeATarget(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	server.SetDebug(DebugFull)
	for _, path := range []string{"/collectors?playground=1", "/collectors?collector=rooms&target=http://x"} {
		page := getPage(t, server, path)
		requireContains(t, page, `value="fetch" id="mode-fetch"`, `> Probe a target</label>`, `to probe a target or scrape a static target.</p>`,
			`if (asked.get("target") !== null) $("target").value = asked.get("target");`)
		if strings.Contains(page, "Fetch a target") || strings.Contains(page, "to fetch a target") {
			t.Errorf("%s still says fetch a target", path)
		}
	}
	server.SetDebug(DebugEdit)
	requireContains(t, getPage(t, server, "/collectors?playground=1"), "A debug run of a target needs <code>web.ui.debug: full</code>")
}

// The series tables sort and mark as every sortable table of the pages
// does, with the code they share (pagekit.SortOrderScript and
// SortableStyle), and no copy of their own: text as it reads, the numbers
// in it by their value and a letter's case no matter, the headings marked
// by aria-sort and the marks the shared style's.
func TestTheDebugPagesTablesSortWithTheSharedCode(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	server.SetDebug(DebugFull)
	page := getPage(t, server, "/collectors?playground=1")
	requireContains(t, page, `<table class="series sortable" id="series-table">`,
		`table.sortable th:not(.num) button::after, table.sortable th.num button::before { content: "";`)
	script := debugPageScript(page)
	requireContains(t, script, `const textOrder = new Intl.Collator(undefined, {numeric: true, sensitivity: "base"}).compare;`,
		"order = textOrder(x, y);",
		`markSorted(heads, heads.find((th) => th.dataset.column === sortBy) || null, sortDown);`)
	for _, copied := range []string{"table.series th button::after", "x < y ? -1 : x > y ? 1 : 0", `setAttribute("aria-sort", th.dataset.column`} {
		if strings.Contains(page, copied) {
			t.Errorf("the page still has its own %q", copied)
		}
	}
}

// The result tabs follow the WAI-ARIA tabs pattern: the tab shown is the one
// stop of the Tab order, ← and → move to the previous and the next tab,
// around the ends, Home and End to the first and the last, each shown as
// the focus reaches it, and a key with a modifier is left to the browser.
func TestTheDebugPageResultTabsMoveWithTheArrowKeys(t *testing.T) {
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{roomsCollector("rooms")}})
	script := debugPageScript(getPage(t, server, "/collectors?playground=1"))
	requireContains(t, script,
		`tab.tabIndex = tab.dataset.view === shown ? 0 : -1;`,
		`const viewTabs = [...document.querySelectorAll("#views [data-view]")];`,
		`const to = { ArrowLeft: at - 1, ArrowRight: at + 1, Home: 0, End: viewTabs.length - 1 }[event.key];`,
		`if (to === undefined || event.altKey || event.ctrlKey || event.metaKey) return;`,
		`const next = viewTabs[(to + viewTabs.length) % viewTabs.length];`,
		"chooseView(next);\n    next.focus();")
}
