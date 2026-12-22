//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// In allocator mode the Collectors page names the static targets of the
// collector chosen that other exporters scrape, each with the exporter that
// has it linked to its Collectors page with the target chosen; the page's own
// share stays what it offers to run. A collector with no target in the
// share says so, not that no target uses it, and the allocator failing to
// answer leaves the page as it is outside allocator mode.
func TestTheDebugPageLinksTheExporterThatScrapesAStaticTarget(t *testing.T) {
	server := staticTargetsPageServer(t)
	server.SetAllocatorStatus(func() AllocatorStatus { return AllocatorStatus{URL: "http://pue-allocator:9116", Member: "exporter-1"} })
	owners := map[string]allocapi.Owners{
		"rooms": {Collector: "rooms", Targets: []allocapi.OwnedTarget{
			{Name: "burgas", Member: "exporter-2", Address: "127.0.0.1:8182"},
			{Name: "ruse", Member: "exporter-3", Address: "bad/host:1"},
			{Name: "sofia", Member: "exporter-1", Address: "127.0.0.1:8181"},
			{Name: "varna", Member: "exporter-1", Address: "127.0.0.1:8181"},
			{Name: "vidin"},
		}},
		"lonely": {Collector: "lonely", Targets: []allocapi.OwnedTarget{{Name: "pleven", Member: "exporter-2", Address: "127.0.0.1:8182"}}},
	}
	var fail error
	server.SetStaticTargetOwners("exporter-1", func(_ context.Context, collector string) (allocapi.Owners, error) {
		return owners[collector], fail
	})

	rooms := getPage(t, server, "/collectors?collector=rooms")
	requireContains(t, rooms,
		`<option value="sofia">`, `<option value="varna">`,
		`<span id="static-note">2 static targets on this exporter.</span></p>`,
		// Beside its own they show where one is chosen.
		`<div id="static-elsewhere" hidden>`,
		`<tr data-target="burgas"><td>burgas</td><td><a href="http://127.0.0.1:8182/collectors?static_target=burgas">exporter-2</a></td></tr>
<tr data-target="ruse"><td>ruse</td><td>exporter-3</td></tr>
<tr data-target="vidin"><td>vidin</td><td><span class="muted">none for now</span></td></tr>
</tbody>`, `<p class="note" id="static-elsewhere-more" hidden></p>`)
	lonely := getPage(t, server, "/collectors?collector=lonely")
	requireContains(t, lonely,
		`<input type="radio" name="mode" value="static" id="mode-static" disabled> Scrape a static target`,
		`id="static-notes"><span id="static-note">None on this exporter: others scrape them, as listed below.</span></p>`,
		`<div id="static-elsewhere">`, `<tr data-target="pleven"><td>pleven</td><td><a href="http://127.0.0.1:8182/collectors?static_target=pleven">exporter-2</a></td></tr>`)
	requireContains(t, debugPageScript(lonely), `function showElsewhere(elsewhere) {`, `said.href = t.href;`, `  showElsewhere(elsewhere);`, `setInterval(readMoves, 1000);`)

	response := getPath(server, http.MethodGet, "/debug/collector?name=lonely")
	var answer struct {
		Elsewhere *debugElsewhere `json:"elsewhere"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Elsewhere == nil || len(answer.Elsewhere.Targets) != 1 || answer.Elsewhere.Targets[0] != (debugElsewhereTarget{Name: "pleven", Member: "exporter-2", Href: "http://127.0.0.1:8182/collectors?static_target=pleven"}) {
		t.Errorf("/debug/collector?name=lonely answers elsewhere %+v", answer.Elsewhere)
	}

	fail = errors.New("the allocator is away")
	requireContains(t, getPage(t, server, "/collectors?collector=lonely"),
		`id="static-notes"><span id="static-note">No static target uses lonely.</span></p>`, `<div id="static-elsewhere" hidden>`)
	if body := getPath(server, http.MethodGet, "/debug/collector?name=lonely").Body.String(); strings.Contains(body, `"elsewhere"`) || !strings.Contains(body, `"elsewhere_unknown":true`) {
		t.Errorf("with the allocator away /debug/collector answers %s", body)
	}
}

// The page names at most elsewhereShown targets of other exporters, and
// counts the rest.
func TestTheDebugPageCountsTheOtherExportersTargetsPastItsBound(t *testing.T) {
	server := staticTargetsPageServer(t)
	var many allocapi.Owners
	for i := range elsewhereShown + 3 {
		many.Targets = append(many.Targets, allocapi.OwnedTarget{Name: "t" + string(rune('a'+i)), Member: "exporter-2", Address: "127.0.0.1:8182"})
	}
	server.SetStaticTargetOwners("exporter-1", func(context.Context, string) (allocapi.Owners, error) { return many, nil })
	server.SetAllocatorStatus(func() AllocatorStatus { return AllocatorStatus{} })
	got, known := server.staticElsewhere(context.Background(), "lonely", nil)
	if !known || got == nil || len(got.Targets) != elsewhereShown || got.More != 3 {
		t.Fatalf("the targets elsewhere are %+v", got)
	}
	requireContains(t, getPage(t, server, "/collectors?collector=lonely"), `<p class="note" id="static-elsewhere-more">and 3 more</p>`)
}

// Outside allocator mode there is no such table.
func TestTheDebugPageOutsideAllocatorModeHasNoOtherExporters(t *testing.T) {
	if page := getPage(t, staticTargetsPageServer(t), "/collectors?collector=rooms"); strings.Contains(page, `id="static-elsewhere`) || !strings.Contains(page, "function showElsewhere() {}") {
		t.Error("the page has a table of other exporters' static targets")
	}
}
