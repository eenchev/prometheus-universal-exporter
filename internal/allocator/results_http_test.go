//go:build !select_request_types || request_type_http

package allocator

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// tell sends a heartbeat of member with results, of the bundle it is to
// have, or of generation when it is set.
func tell(t *testing.T, a *Allocator, member, generation string, results *allocapi.TargetResults) {
	t.Helper()
	if generation == "" {
		generation = a.Bundle(member).Generation
	}
	hb := allocapi.Heartbeat{Member: member, Advertise: advertiseOf(member), Generation: generation, StaticTargetsPath: "/static-targets", Results: results}
	if _, err := a.Heartbeat(stamp(hb)); err != nil {
		t.Fatal(err)
	}
}

func counted(results []ResultCount) string {
	var out []string
	for _, r := range results {
		out = append(out, fmt.Sprintf("%s %d", r.Result, r.Count))
	}
	return strings.Join(out, ", ")
}

// The members tell how the last scrapes of their static targets went, and
// the allocator shows each target's: on the status page, those that need
// attention first, with the first error and a link to the exporter; and in
// the views of an entry and of a member. A target a member of the current
// bundle does not list succeeded.
func TestTheScrapeResultsOfEveryTargetAreShown(t *testing.T) {
	p := writeInputs(t, testConfig, discoveredStatic, "")
	testutil.WriteIn(t, filepath.Dir(p.StaticTargets), "nodes.yaml", discoveredNodes)
	a, _ := settledAllocator(t, mustLoad(t, p), "r1", "r2")
	t.Cleanup(a.BeginShutdown)
	a.refreshDiscovery(context.Background())
	h := a.Handler("")

	s := statusOf(t, h, "")
	if s.Scrapes == nil || len(s.Scrapes.Results) != 0 || !slices.Equal(s.Scrapes.Unreported, []string{"r1", "r2"}) {
		t.Fatalf("before any result, the scrapes are %+v", s.Scrapes)
	}
	owned := map[string][]string{}
	list := entryViewOf(t, h, "entry=node").Targets
	if counted(list.Results) != "not reported 3" {
		t.Errorf("before any result, the entry counts %v", list.Results)
	}
	for _, target := range list.List {
		owned[target.Member] = append(owned[target.Member], target.Name)
	}
	// The last by name fails, so it is listed first only for its result.
	bad := list.List[2]
	other := map[string]string{"r1": "r2", "r2": "r1"}[bad.Member]
	at := "2026-12-26T08:00:00Z"
	tell(t, a, bad.Member, "", &allocapi.TargetResults{
		Counts: map[string]int{allocapi.ResultFailed: 1, allocapi.ResultSuccess: len(owned[bad.Member]) - 1},
		Targets: []allocapi.TargetResult{
			{Name: bad.Name, Result: allocapi.ResultFailed, Error: "the target answered <b>503</b>\nretry", At: at, Failures: 4},
		},
	})
	tell(t, a, other, "", &allocapi.TargetResults{Counts: map[string]int{allocapi.ResultSuccess: len(owned[other]) + 1}})

	v := entryViewOf(t, h, "entry=node")
	first := v.Targets.List[0]
	page := "http://" + advertiseOf(bad.Member) + "/static-targets/status"
	want := ScrapeResult{Result: allocapi.ResultFailed, Error: "the target answered <b>503</b> retry", At: at, Failures: 4, StatusPage: page}
	if first.Name != bad.Name || first.Scrape != want {
		t.Errorf("the first target is %+v, want %+v", first, want)
	}
	if got := counted(v.Targets.Results); got != "failed 1, success 2" || v.Targets.List[1].Scrape.Result != allocapi.ResultSuccess || v.Spread.Problems != 1 {
		t.Errorf("the entry counts %s, %d problems: %+v", got, v.Spread.Problems, v.Targets.List)
	}
	if f := entryViewOf(t, h, "entry=node&filter=FAILED"); f.Targets.Matching != 1 {
		t.Errorf("filtered by result, the list is %+v", f.Targets)
	}
	m := memberViewOf(t, h, "member="+bad.Member, "")
	if m.Static.List[0].Name != bad.Name || m.Static.List[0].Scrape != want {
		t.Errorf("the member's first target is %+v", m.Static.List[0])
	}

	s = statusOf(t, h, "")
	if got := counted(s.Scrapes.Results); len(s.Scrapes.Unreported) != 0 || !strings.HasPrefix(got, "failed 1, success ") || s.Scrapes.ProblemsTotal != 1 ||
		len(s.Scrapes.Problems) != 1 || s.Scrapes.Problems[0].Entry != "node" || s.Scrapes.Problems[0].Member != bad.Member {
		t.Errorf("the scrapes are %+v", s.Scrapes)
	}
	requireIn(t, ask(h, "/metrics", "").Body.String(), `pue_allocator_static_target_results{result="failed"} 1`+"\n",
		`pue_allocator_static_target_results{result="partial"} 0`+"\n", fmt.Sprintf(`pue_allocator_static_target_results{result="success"} %d`+"\n", len(owned["r1"])+len(owned["r2"])))
	pill := `<a href="` + page + `" title="the status page of the exporter that scrapes it"><span class="pill error">failed</span></a> <span class="bad nowrap">4 in a row</span>`
	for _, path := range []string{"/", "/?entry=node", "/?member=" + bad.Member} {
		requireIn(t, ask(h, path, "").Body.String(), pill, `the target answered &lt;b&gt;503&lt;/b&gt; retry`)
	}
	requireIn(t, ask(h, "/", "").Body.String(), `<section class="card" id="scrapes">`, `<a href="?entry=node">node</a>`)
	if strings.Contains(ask(h, "/", "").Body.String(), `id="lookup"`) {
		t.Error("the lookup is shown though no collector reads several items")
	}
}

// A target a member does not list is not said to have succeeded when the
// member cannot know: its bundle is an earlier one, or its list was cut.
func TestAnUntoldResultIsNoSuccess(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, testConfig, staticTargets(3), "")), "r1")
	h := a.Handler("")
	results := func() string { return counted(memberViewOf(t, h, "member=r1", "").Static.Results) }
	tell(t, a, "r1", "", &allocapi.TargetResults{Counts: map[string]int{allocapi.ResultSuccess: 3}})
	if got := results(); got != "success 3" {
		t.Errorf("all well, the results are %s", got)
	}
	tell(t, a, "r1", "", &allocapi.TargetResults{Counts: map[string]int{allocapi.ResultFailed: 3}, Unlisted: 3})
	if got := results(); got != "not reported 3" {
		t.Errorf("with a cut list, the results are %s", got)
	}
	if s := statusOf(t, h, "").Scrapes; s.ProblemsTotal != 3 || len(s.Problems) != 0 {
		t.Errorf("with a cut list, the status has %+v", s)
	}
	tell(t, a, "r1", "an-earlier-one", &allocapi.TargetResults{Counts: map[string]int{allocapi.ResultSuccess: 3}})
	if got := results(); got != "not reported 3" {
		t.Errorf("of an earlier bundle, the results are %s", got)
	}
}

// Whoever may heartbeat writes the results, so what is kept of them is held
// to what an exporter says.
func TestKeptResultsAreHeldToTheirForm(t *testing.T) {
	kept := keptResults(&allocapi.TargetResults{
		Counts: map[string]int{"failed": 2, "odd": 5, "success": -1},
		Targets: []allocapi.TargetResult{
			{Name: "a", Result: "odd"},
			{Name: "b", Result: allocapi.ResultPartial, Error: strings.Repeat("x", 4000) + "\x1b", At: "yesterday", Failures: -3},
			{Name: "c", Result: allocapi.ResultFailed, Error: "http://user:hunter2@host/"},
		},
		Unlisted: -1,
	})
	if len(kept.counts) != 1 || kept.counts["failed"] != 2 || len(kept.targets) != 2 || kept.unlisted != 0 {
		t.Errorf("kept %+v", kept)
	}
	if b := kept.targets["b"]; len(b.Error) > allocapi.MaxResultErrorBytes || strings.Contains(b.Error, "\x1b") || b.At != "" || b.Failures != 0 {
		t.Errorf("kept %+v", b)
	}
	if c := kept.targets["c"]; strings.Contains(c.Error, "hunter2") {
		t.Errorf("a credential is kept: %q", c.Error)
	}
	if keptResults(nil) != nil {
		t.Error("no results are kept as some")
	}
}

// The status page lists the first problems of many, and counts them all.
func TestTheProblemsOfTheStatusAreBounded(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, testConfig, staticTargets(60), "")), "r1")
	results := &allocapi.TargetResults{Counts: map[string]int{allocapi.ResultPartial: 59, allocapi.ResultFailed: 1}}
	names := share(t, a, "r1")
	for i, name := range names {
		r := allocapi.TargetResult{Name: name, Result: allocapi.ResultPartial, Error: "2 of 9 reads failed"}
		if i == len(names)-1 {
			r.Result = allocapi.ResultFailed
		}
		results.Targets = append(results.Targets, r)
	}
	tell(t, a, "r1", "", results)
	h := a.Handler("")
	s := statusOf(t, h, "").Scrapes
	if s.ProblemsTotal != 60 || len(s.Problems) != maxProblems || s.Problems[0].Result != allocapi.ResultFailed {
		t.Errorf("%d problems, %d listed, the first %+v", s.ProblemsTotal, len(s.Problems), s.Problems[0])
	}
	requireIn(t, ask(h, "/", "").Body.String(), `The first 50 of 60 that need attention`, `<span class="pill warn">partial</span>`)
}
