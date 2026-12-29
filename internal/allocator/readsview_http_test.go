//go:build !select_request_types || request_type_http

package allocator

import (
	"slices"
	"strings"
	"testing"
)

const namesConfig = `collectors:
  - name: shop
    metrics_prefix: eu
    request: {type: http}
    transform: {type: jq}
    metrics:
      - {name: orders_total, type: counter, expression: .orders}
  - name: billing
    request: {type: http}
    transform: {type: jq}
    metrics:
      - {name: invoices, type: gauge, expression: .n}
  - name: node
    request: {type: http}
    decoder: {type: prometheus}
    transform: {type: prometheus}
`

const namesTargets = `interval: 5m
targets:
  - {name: shop_1, collector: shop, target: http://127.0.0.1:1}
  - {name: node_1, collector: node, target: http://127.0.0.1:2}
  - {name: node_2, collector: node, target: http://127.0.0.1:3}
`

// A metric of any collector is found by the name Prometheus has it under. A
// target that chooses its metrics' names is listed as one that may have it,
// apart from those that surely do.
func TestWhoReadsAMetricOfAnyCollector(t *testing.T) {
	probes := "probe_jobs:\n  - name: shops\n    collector: shop\n    targets: [http://127.0.0.1:4]\n"
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, namesConfig, namesTargets, probes)), "r1", "r2")
	h := a.Handler("")
	view := func(name string) ReadsView { return statusViewOf[ReadsView](t, h, "reads="+name, "") }
	pageOf := func(name string) string {
		return strings.ReplaceAll(ask(h, "/?reads="+name, "").Body.String(), "<wbr>", "")
	}
	names := func(targets []ReadsTarget) (out []string) {
		for _, target := range targets {
			out = append(out, target.Name+target.Job)
		}
		return out
	}

	v := view("eu_orders_total")
	if v.Total != 2 || !slices.Equal(names(v.Targets), []string{"shop_1", "shops"}) || v.Targets[0].By != "metrics[0]" || v.Targets[0].Member == "" || v.Targets[0].Scrape == nil {
		t.Fatalf("the view is %+v", v)
	}
	if v.MayTotal != 2 || !slices.Equal(names(v.May), []string{"node_1", "node_2"}) || !slices.Equal(v.MayOf, []ReadsCollector{{Collector: "node", Targets: 2}}) {
		t.Errorf("the targets that may have it are %+v", v)
	}
	page := pageOf("eu_orders_total")
	requireIn(t, page, `id="reads-targets"`, `<strong>shop_1</strong>`, `<code>shop</code> metrics[0]`, `2 more targets may have a metric of this name too, which only a scrape settles: <code>node</code> (2).`)
	if strings.Contains(page, `id="reads-may"`) {
		t.Error("the targets that may have it are listed though some surely do")
	}
	// The form stays above the answer, with what was asked in it.
	if form := strings.Index(page, `id="lookup"`); form < 0 || strings.Index(page, `id="readers"`) < form {
		t.Error("the answer is not below the form")
	}
	requireIn(t, page, `<input name="reads" required value="eu_orders_total"`)

	if v = view("node_load1"); v.Total != 0 || v.MayTotal != 2 || v.Asked != 3 {
		t.Errorf("of a name only the targets know, the view is %+v", v)
	}
	requireIn(t, pageOf("node_load1"), `The configuration alone names no target that reads <strong>node_load1</strong>`, `id="reads-may"`, `<strong>node_2</strong>`, `the target chooses its metrics&#39; names`)
	if v = view("invoices"); v.Total != 0 || !slices.Equal(v.Unused, []string{"billing"}) {
		t.Errorf("of a collector without targets, the view is %+v", v)
	}
	requireIn(t, pageOf("invoices"), `<code>billing</code> exports it, but no target of this allocator uses that collector.`)
	requireIn(t, pageOf("no/such"), `<p id="none-read">No target reads <strong>no/such</strong>`, `None of the 3 collectors has it`)

	// Without a metric the page is the form alone.
	page = pageOf("")
	requireIn(t, page, `<title>Identify metric source · PUE Target Allocator</title>`, `<label>Metric name <input name="reads" required value="" placeholder="eu_orders_total"`,
		`<a href="./?reads=" aria-current="page">Identify metric source</a>`, `href="v1/status"`)
	if strings.Contains(page, `id="readers"`) {
		t.Error("the page answers though no metric was asked for")
	}
	// The status page links it under Insights and has no card of it.
	page = ask(h, "/", "").Body.String()
	requireIn(t, page, `data-group="Insights"><a href="./?reads=">Identify metric source</a>`)
	if strings.Contains(page, `name="reads"`) {
		t.Error("the status page still has the lookup")
	}
	if discovery, sources, results := strings.Index(page, `id="discovery"`), strings.Index(page, `id="sources"`), strings.Index(page, `id="scrapes"`); discovery < 0 || sources < discovery || results < sources {
		t.Error("the results are not below the targets and their discovery")
	}
}

// Find the exporter, as Explain and Search all, swaps the answer in, as a
// refresh does, rather than load the page again, and keeps the URL, the title and the links to the JSON of
// the metric asked for.
func TestFindTheExporterKeepsThePage(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, namesConfig, namesTargets, "")), "r1")
	page := ask(a.Handler(""), "/?reads=", "").Body.String()
	requireIn(t, page, `form.matches(".reads") ? ["reads", "part"] : ["endpoint"]`, `askInPlace($("filter"), ["filter"]);`, `history.pushState(null, "", url);`, `addEventListener("popstate", () => {`,
		`<a class="btn" href="v1/status" data-json>JSON</a>`,
		// The refresh controls are there before a metric is asked for, so
		// nothing of the frame appears with the answer.
		`<form class="refresh" id="refresh" method="get">`)
	fragment := ask(a.Handler(""), "/?reads=eu_orders_total&format=fragment", "").Body.String()
	requireIn(t, fragment, `id="readers"`, `value="eu_orders_total"`)
	if strings.Contains(fragment, "<html") {
		t.Error("the fragment is a whole page")
	}
}

// Only the leader answers which target a metric comes from, so a follower's
// pages do not link the lookup.
func TestAFollowerDoesNotLinkIdentifyMetricSource(t *testing.T) {
	leader, follower, _ := leaderAndFollower(t)
	for _, path := range []string{"/", "/endpoints"} {
		requireIn(t, ask(leader.a.Handler(""), path, "").Body.String(), `<a href="./?reads=">Identify metric source</a>`)
		if page := ask(follower.a.Handler(""), path, "").Body.String(); strings.Contains(page, "?reads=") || strings.Contains(page, `data-group="Insights"`) {
			t.Errorf("the follower's %s links the lookup, or has an empty Insights group", path)
		}
	}
}
