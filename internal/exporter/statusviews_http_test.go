//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The sidebar links the chained collectors' page under Insights while there
// are some. The page marks its own link and not the status page's, refreshes as
// the status page does, and the status page no longer has what it shows.
func TestTheChainedCollectorsPageIsUnderInsights(t *testing.T) {
	testutil.CaptureLogs(t)
	const status = "/static-targets/status"
	server := landingServer(t, &model.Config{Collectors: []model.Collector{jenkinsCollector("chained", model.ChainItemSkip, false)}})
	requireContains(t, getPage(t, server, "/"), `<p class="group-title" aria-hidden="true">Insights</p>`+"\n"+`<div role="group" aria-label="Insights" data-group="Insights"><a href="static-targets/status?view=chains">Chained collectors</a></div>`+"\n"+`<p class="group-title" aria-hidden="true">Help</p>`, `data-group="Help"><a href="endpoints">Endpoints</a>`)
	page := getPage(t, server, status+"?view=chains")
	requireContains(t, page, "<title>Chained collectors · Prometheus Universal Exporter</title>", `?view=chains" aria-current="page">Chained collectors</a>`, `id="chain-chained"`)
	if n := strings.Count(page, `" aria-current="page">`); n != 1 || strings.Contains(page, `id="targets"`) {
		t.Errorf("the page marks %d links as itself, or has the status", n)
	}
	fragment := getPath(server, http.MethodGet, status+"?view=chains&format=fragment").Body.String()
	if !strings.Contains(fragment, `id="chain-chained"`) || strings.Contains(fragment, "<html") {
		t.Errorf("the fragment is not the page's content: %.300s", fragment)
	}
	if strings.Contains(getPage(t, server, status), `id="chains"`) {
		t.Error("the status page still has the chained collectors")
	}
}

// Without such a collector there is no link, and a page left open over a
// reload that removed the last one says so.
func TestAViewWithoutItsCollectorsSaysSo(t *testing.T) {
	server := statusTargets(t)
	if strings.Contains(getPage(t, server, "/"), "?view=") {
		t.Error("the sidebar links a view that no collector has")
	}
	for _, view := range []string{"chains", "gcpmonitoring", "nonsense"} {
		requireContains(t, getPage(t, server, "/static-targets/status?view="+view), `id="no-view"`)
	}
}
