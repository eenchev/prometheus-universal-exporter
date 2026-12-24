//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// In allocator mode the Collectors page names the static targets of the
// collector chosen that other exporters scrape, each with the exporter that
// has it linked to its Collectors page with the target chosen; the page's own
// share stays what it offers to run. A collector with no target in the
// share says so, not that no target uses it, and the allocator failing to
// answer is said, not taken for none.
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

	// The page comes without them and says only what it holds; its script
	// asks for them.
	requireContains(t, getPage(t, server, "/collectors?collector=rooms"),
		`<option value="sofia">`, `<option value="varna">`,
		`<span id="static-note">2 static targets on this exporter.</span></p>`,
		`<div id="static-elsewhere" data-state="known" hidden>`, `<tbody id="static-elsewhere-rows"></tbody>`)
	lonely := getPage(t, server, "/collectors?collector=lonely")
	requireContains(t, lonely,
		`<input type="radio" name="mode" value="static" id="mode-static" disabled> Scrape a static target`,
		`id="static-notes"><span id="static-note">No static targets on this exporter.</span></p>`)
	requireContains(t, debugPageScript(lonely), `function showElsewhere(elsewhere) {`, `said.href = t.href;`, `url.searchParams.set("elsewhere", "1");`, `setInterval(readMoves, 1000);`)

	want := []debugElsewhereTarget{
		{Name: "burgas", Member: "exporter-2", Href: "http://127.0.0.1:8182/collectors?static_target=burgas"},
		{Name: "ruse", Member: "exporter-3"}, {Name: "vidin"},
	}
	if got := askElsewhere(t, server, "rooms"); got.Unknown || got.Elsewhere == nil || !slices.Equal(got.Elsewhere.Targets, want) {
		t.Errorf("the static targets of rooms on other exporters are %+v, want %+v", got, want)
	}
	if got := askElsewhere(t, server, "halls"); got.Unknown || got.Elsewhere != nil {
		t.Errorf("halls, which no other exporter has a target of, answers %+v", got)
	}

	fail = errors.New("the allocator is away")
	if got := askElsewhere(t, server, "lonely"); !got.Unknown || got.Elsewhere != nil {
		t.Errorf("with the allocator away lonely answers %+v", got)
	}
}

// askElsewhere is what /debug/collector answers of the static targets of the
// collector name on other exporters.
func askElsewhere(t *testing.T, server *Server, name string) debugElsewhereAnswer {
	t.Helper()
	response := getPath(server, http.MethodGet, "/debug/collector?name="+name+"&elsewhere=1")
	var answer debugElsewhereAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK || answer.Name != name {
		t.Fatalf("/debug/collector?name=%s&elsewhere=1: %d %s (%v)", name, response.Code, response.Body, err)
	}
	return answer
}

// An allocator that is slow holds up neither the page nor a collector's YAML:
// only the question about other exporters asks it.
func TestTheCollectorsPageNeverWaitsForTheAllocator(t *testing.T) {
	server := staticTargetsPageServer(t)
	server.SetAllocatorStatus(func() AllocatorStatus { return AllocatorStatus{} })
	asked := 0
	server.SetStaticTargetOwners("exporter-1", func(context.Context, string) (allocapi.Owners, error) {
		asked++
		return allocapi.Owners{}, nil
	})
	getPage(t, server, "/collectors")
	getPage(t, server, "/collectors?collector=lonely")
	debugCollectorStaticTargets(t, server, "lonely")
	if asked != 0 {
		t.Errorf("the page and the collector's YAML asked the allocator %d times", asked)
	}
	askElsewhere(t, server, "lonely")
	if asked != 1 {
		t.Errorf("the question about other exporters asked the allocator %d times, want 1", asked)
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
	got, known := server.staticElsewhere(context.Background(), "lonely", nil)
	if !known || got == nil || len(got.Targets) != elsewhereShown || got.More != 3 {
		t.Fatalf("the targets elsewhere are %+v", got)
	}
}

// Outside allocator mode there is no such table.
func TestTheDebugPageOutsideAllocatorModeHasNoOtherExporters(t *testing.T) {
	if page := getPage(t, staticTargetsPageServer(t), "/collectors?collector=rooms"); strings.Contains(page, `id="static-elsewhere`) || !strings.Contains(page, "function followElsewhere() {}") {
		t.Error("the page has a table of other exporters' static targets")
	}
}
