//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// In allocator mode the page of the chained collectors is the allocator's:
// no link leads to this exporter's, which names the allocator's, and the
// allocator is told of each collector's last trip.
func TestInAllocatorModeTheAllocatorHasTheChainedCollectorsPage(t *testing.T) {
	testutil.CaptureLogs(t)
	target := jenkinsTarget(t)
	server := landingServer(t, &model.Config{Collectors: []model.Collector{jenkinsCollector("chained", model.ChainItemSkip, false)}})
	server.SetAllocatorStatus(func() AllocatorStatus {
		return AllocatorStatus{URL: "http://pue-allocator:9116", Member: "exporter-1"}
	})
	trips := func() allocapi.ChainTrips { return server.ViewParts()[allocapi.ChainsPart].(allocapi.ChainTrips) }
	if got := trips(); len(got.Trips) != 0 {
		t.Errorf("before a trip the allocator is told %+v", got)
	}
	if r := probeOnce(t, server, "/probe?collector=chained&target="+url.QueryEscape(target.URL), nil); r.Code != http.StatusOK {
		t.Fatalf("answered %d: %s", r.Code, r.Body)
	}
	if strings.Contains(getPage(t, server, "/"), "?view=") {
		t.Error("the sidebar links the page")
	}
	page := getPage(t, server, "/static-targets/status?view=chains")
	requireContains(t, page, "<h1>Chained collectors</h1>", `id="view-at-allocator"`, `<a href="http://pue-allocator:9116/?view=chains">Chained collectors on the allocator</a>`)
	if strings.Contains(page, `id="chains"`) {
		t.Error("the exporter's page still has the chained collectors")
	}
	requireContains(t, getPage(t, server, "/static-targets/status?view=nonsense"), `id="no-view"`)
	got := trips()
	if len(got.Trips) != 1 || got.Trips[0].Collector != "chained" || got.Trips[0].Target != target.URL || got.Trips[0].Requests != 4 || len(got.Trips[0].Blocks) != 2 || !got.Trips[0].Blocks[1].Stacked {
		t.Errorf("the allocator is told %+v", got)
	}
}

// A configuration without a chained collector has no part for them.
func TestWithoutAChainedCollectorThereIsNoPartOfThem(t *testing.T) {
	if parts := statusTargets(t).ViewParts(); len(parts) != 0 {
		t.Errorf("the parts are %v", parts)
	}
}
