//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A scrape or a probe whose answer lacks some of what it was to read
// (fetch.HTTPResponse.Partial) is no failure, and is not shown as a whole
// success either: its row says partial and what was not read, a probe
// answered from the cache with such a result as well, and so does a debug
// run. The next whole scrape is a success again.
func TestAPartialScrapeIsShownAsOne(t *testing.T) {
	server := statusTargets(t)
	server.SetDebug(DebugFull)
	const partial = "11 of 53 read: 42 of 53 not read, as the scrape was cut short: its time ran out"
	fetchFrom, whole := server.fetchCollector, false
	server.fetchCollector = func(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
		resp, err := fetchFrom(ctx, target, c, overrides, forwarded)
		if resp != nil && !whole {
			resp.Partial = partial
		}
		return resp, err
	}
	var ok model.StaticTarget
	for _, target := range server.manager.StaticTargets() {
		if target.Name == "ok" {
			ok = target
		}
	}
	server.scrapeTarget(t.Context(), server.manager.Get(), ok)
	row := statusRow(t, server, "ok")
	if row.Result != statusPartial || row.Failing || row.Failures != 0 || row.Partial != partial || row.Recent[len(row.Recent)-1].Result != statusPartial {
		t.Errorf("row %+v", row)
	}
	if page := statusJSON(t, server, "/static-targets/status"); page.Partial != 1 || page.Rows[page.Failing].Name != "ok" {
		t.Errorf("%d partial, and after the %d failing rows comes %s", page.Partial, page.Failing, page.Rows[page.Failing].Name)
	}
	page := getPage(t, server, "/static-targets/status")
	requireContains(t, page, `<span class="pill warn">partial</span>`)
	requireContains(t, page, `">!</span>`)
	requireContains(t, page, `<span class="sub">1 partial</span>`)
	requireContains(t, page, partial)
	requireContains(t, page, `<span class="muted">11 of 53 read</span>`)

	if r := getPath(server, http.MethodGet, "/probe?collector=text&target="+url.QueryEscape(ok.Target)); r.Code != http.StatusOK {
		t.Fatalf("probe %d %s", r.Code, r.Body)
	}
	probes := statusJSON(t, server, "/static-targets/status").Probes
	if len(probes) != 1 || probes[0].Result != probePartial || probes[0].Failing || probes[0].Partial != partial || probes[0].LastError != "" {
		t.Errorf("probes %+v", probes)
	}
	if report := getPath(server, http.MethodGet, "/static-targets?debug=ok").Body.String(); !strings.Contains(report, "target up 1 with 1 series; partial, "+partial) {
		t.Errorf("the debug scrape says nothing of what is missing:\n%.600s", report)
	}

	whole = true
	server.scrapeTarget(t.Context(), server.manager.Get(), ok)
	if row := statusRow(t, server, "ok"); row.Result != statusSuccess || row.Partial != "" {
		t.Errorf("after a whole scrape: %+v", row)
	}
}

// A result kept in the cache keeps what it lacks, so a cached answer is not
// taken for a whole one.
func TestACachedPartialResultStaysPartial(t *testing.T) {
	set := model.MetricSet{Metrics: []model.Metric{{Name: "v", Value: 1}}, Partial: "1 of 2 read"}
	cloned, _ := model.KeepMetricSet(set)
	result := probeResult{metrics: &cloned, ok: true, outcome: probeCached}
	if got := result.recentProbe(time.Now(), false); got.result != probePartial || got.partial != set.Partial {
		t.Errorf("%+v", got)
	}
}
