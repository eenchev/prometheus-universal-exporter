package gcpmonitoring

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The status page's section is there only with a gcpmonitoring collector in
// force. It counts each project billed's calls, 429s and series over
// the last minute and hour, with the series billed in a month at the last
// hour's rate, and names no price; the rate limits the
// calls are held to, with this instance's share; each target's last
// scrape; and each listing kept, with a refresh that failed.
func TestTheStatusSection(t *testing.T) {
	freshState(t)
	statusNow.Set(func() time.Time { return now })
	t.Cleanup(func() { statusNow.Set(time.Now) })
	api := computeAPI(t)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.UserProject = "central" })
	if section := statusSection([]model.Collector{{Name: "web", Request: model.RequestConfig{Type: fetch.RequestTypeHTTP}}}, now); section != nil {
		t.Fatalf("a section without a gcpmonitoring collector: %+v", section)
	}
	scrapeDoc(t, c, "prod-a", nil)
	listingsNow.Set(func() time.Time { return now.Add(2 * time.Hour) })
	api.Edit(func(a *gcpmonitoringtest.API) { a.RefuseList["compute.googleapis.com/"] = http.StatusTooManyRequests })
	if doc := scrapeDoc(t, c, "prod-a", nil); len(doc.Errors) != 1 {
		t.Fatalf("errors %v, want the listing kept in force", doc.Errors)
	}
	host := strings.TrimPrefix(api.URL, "http://")
	host = host[:strings.LastIndex(host, ":")]
	fetch.FollowHostRateLimits([]model.HostRateLimit{{Name: "cloud_monitoring", Hosts: []string{host}, Share: fetch.RateLimitShareCluster, RateLimit: model.RateLimitConfig{RequestsPerSecond: 10, Burst: new(10)}}})
	fetch.SetRateShare(0.5)
	t.Cleanup(func() { fetch.FollowHostRateLimits(nil); fetch.SetRateShare(1) })
	section := statusSection([]model.Collector{*c}, now)
	if section == nil || len(section.Tables) != 5 {
		t.Fatalf("section %+v", section)
	}
	text := func(rows [][]fetch.StatusCell) [][]string {
		var out [][]string
		for _, row := range rows {
			var cells []string
			for _, cell := range row {
				cells = append(cells, cell.Text)
			}
			out = append(out, cells)
		}
		return out
	}
	projects := text(section.Tables[3].Rows)
	// Three calls of each scrape, a listing of the second refused; two
	// series returned, but four reads billed, one of each returning none:
	// four series an hour are 2,880 a month.
	if want := [][]string{{"projects/central", "6", "6", "1", "2", "2880"}}; !slices.EqualFunc(projects, want, slices.Equal) {
		t.Errorf("projects %v, want %v", projects, want)
	}
	// The entry's whole rate, the half this instance takes, and the five
	// calls at once that gives, none used since the entry came in force.
	if limits := text(section.Tables[4].Rows); !slices.EqualFunc(limits, [][]string{{"cloud_monitoring", "10", "50.0%", "5", "5", "0, 0"}}, slices.Equal) {
		t.Errorf("rate limits %v", limits)
	}
	targets := text(section.Tables[0].Rows)
	if len(targets) != 1 || targets[0][0] != "gcp" || targets[0][1] != "projects/prod-a" || targets[0][3] != "2 of 2" || targets[0][5] != "3" {
		t.Errorf("targets %v", targets)
	}
	// Billed to user_project, not to the target, so the row says to which.
	if note := section.Tables[0].Rows[0][5].Note; note != "billed to projects/central" {
		t.Errorf("the calls' note %q", note)
	}
	for _, table := range section.Tables {
		if table.Title == "" || table.Caption == "" {
			t.Errorf("table %s has no title or no caption", table.Name)
		}
	}
	listing := section.Tables[2].Rows
	if len(listing) != 1 || listing[0][1].Text != "compute.googleapis.com/" || listing[0][2].Text != "2" || !listing[0][5].Bad || !strings.Contains(listing[0][5].Text, "429") {
		t.Errorf("listings %+v", listing)
	}
}

// A target's row of the status page goes a day after its last scrape, so
// a target that discovery no longer finds keeps nothing.
func TestAGoneTargetKeepsNothing(t *testing.T) {
	freshState(t)
	statusNow.Set(func() time.Time { return now })
	t.Cleanup(func() { statusNow.Set(time.Now) })
	recordTarget(targetKey{"gcp", "projects/gone", ""}, &document{}, "projects/gone", staticTarget{})
	statusNow.Set(func() time.Time { return now.Add(25 * time.Hour) })
	recordTarget(targetKey{"gcp", "projects/here", ""}, &document{}, "projects/here", staticTarget{})
	status.mu.Lock()
	_, kept := status.targets[targetKey{"gcp", "projects/gone", ""}]
	status.mu.Unlock()
	if kept {
		t.Error("the row of a target unscraped for a day is kept")
	}
}

// A call is counted on the status page where the self-metrics count it,
// as it is made, so a call that gets no answer is counted by both.
func TestTheStatusPageCountsTheCallsTheSelfMetricsCount(t *testing.T) {
	freshState(t)
	statusNow.Set(func() time.Time { return now })
	t.Cleanup(func() { statusNow.Set(time.Now) })
	api := computeAPI(t)
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.APIURL = gone.URL })
	if _, err := scrape(t, c, "prod-a", nil); err == nil {
		t.Fatal("a scrape of an API that does not answer succeeded")
	}
	calls := collectorCount("gcp", "http_exporter_gcpmonitoring_calls_total")
	rows := projectsTable(now).Rows
	if calls == 0 || len(rows) != 1 || rows[0][2].Text != strconv.FormatFloat(calls, 'f', 0, 64) {
		t.Errorf("self-metrics count %v calls, the status page %v", calls, rows)
	}
}

// A project no call has been billed to for an hour goes when another is
// billed for the first time, so projects that come and go keep nothing.
func TestAProjectNoLongerBilledGoes(t *testing.T) {
	freshState(t)
	statusNow.Set(func() time.Time { return now })
	t.Cleanup(func() { statusNow.Set(time.Now) })
	accountOf("gcp").call("projects/gone")
	statusNow.Set(func() time.Time { return now.Add(2 * time.Hour) })
	accountOf("gcp").call("projects/here")
	status.mu.Lock()
	_, kept := accountOf("gcp").charged["projects/gone"]
	status.mu.Unlock()
	if kept {
		t.Error("a project unbilled for an hour is kept")
	}
}

// Two targets of one scoping project that read different prefixes, as the
// regional layout's, are rows of their own on the status page.
func TestTargetsOfOneProjectAndTwoPrefixesAreRowsOfTheirOwn(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Prefix: "{{param_prefix}}"}}
	})
	scrapeDoc(t, c, "prod-a", map[string]string{"param_prefix": "compute.googleapis.com/instance/cpu/"})
	scrapeDoc(t, c, "prod-a", map[string]string{"param_prefix": "compute.googleapis.com/instance/disk/"})
	rows := targetsTable(map[string]bool{"gcp": true}, now).Rows
	if len(rows) != 2 || rows[0][1].Note != "compute.googleapis.com/instance/cpu/" || rows[1][1].Note != "compute.googleapis.com/instance/disk/" {
		t.Errorf("rows %+v, want one for each prefix", rows)
	}
}

// The weight a target's series suggest is one for each 100 series, from 1
// to the allocator's most.
func TestAWeightIsSuggestedFromTheSeries(t *testing.T) {
	for series, want := range map[int64]int64{0: 1, 1: 1, 100: 1, 101: 2, 5000: 50, 10_000_000: 1000} {
		if got := weightOf(series); got != want {
			t.Errorf("%d series suggest %d, want %d", series, got, want)
		}
	}
}

// The targets table keeps at most maxTargetRows rows, those scraped
// longest ago dropped first, as rows whose prefixes a probe parameter
// fills would otherwise pile up for a day.
func TestTheTargetsTableIsBounded(t *testing.T) {
	freshState(t)
	t.Cleanup(maxTargetRows.Set(2))
	statusNow.Set(func() time.Time { return now })
	t.Cleanup(func() { statusNow.Set(time.Now) })
	for i, reads := range []string{"a/", "b/", "c/"} {
		at := now.Add(time.Duration(i) * time.Minute)
		statusNow.Set(func() time.Time { return at })
		recordTarget(targetKey{"gcp", "projects/prod-a", reads}, &document{}, "projects/prod-a", staticTarget{})
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	if len(status.targets) != 2 || status.targets[targetKey{"gcp", "projects/prod-a", "a/"}] != nil {
		t.Errorf("rows %v, want b/ and c/", status.targets)
	}
}

// staticScrape scrapes target with c as the static target name.
func staticScrape(t *testing.T, c *model.Collector, name, target string, params map[string]string) {
	t.Helper()
	if _, err := fetch.FetchCollector(t.Context(), target, c, fetch.RequestOverrides{Params: params, StaticTarget: name}, nil); err != nil {
		t.Fatal(err)
	}
}

// targetsShown are the targets of the targets table, and of the types table.
func targetsShown(c *model.Collector) (targets, types []string) {
	for _, row := range targetsTable(map[string]bool{c.Name: true}, now).Rows {
		targets = append(targets, row[1].Text)
	}
	for _, row := range typesTable(map[string]bool{c.Name: true}, now).Rows {
		types = append(types, row[2].Text)
	}
	return targets, slices.Compact(slices.Sorted(slices.Values(types)))
}

// A static target the Target Allocator gave another instance, or that was
// changed, leaves the page at the reload, as does the row of a scrape that
// ends after it; a probe's row stays.
func TestAStaticTargetNoLongerHereLeavesTheStatusPage(t *testing.T) {
	freshState(t)
	statusNow.Set(func() time.Time { return now })
	t.Cleanup(func() { statusNow.Set(time.Now) })
	c := gcpCollector(t, computeAPI(t), nil)
	moved := model.StaticTarget{Name: "moved", Collector: "gcp", Target: "prod-a/shards/1of2"}
	stays := model.StaticTarget{Name: "stays", Collector: "gcp", Target: "prod-a/shards/2of2"}
	collectors := []model.Collector{*c}
	follow(collectors, []model.StaticTarget{moved, stays})
	staticScrape(t, c, moved.Name, moved.Target, nil)
	staticScrape(t, c, stays.Name, stays.Target, nil)
	scrapeDoc(t, c, "prod-a", nil)
	all := []string{"projects/prod-a", "projects/prod-a/shards/1of2", "projects/prod-a/shards/2of2"}
	if targets, _ := targetsShown(c); !slices.Equal(targets, all) {
		t.Fatalf("targets %v, want %v", targets, all)
	}
	left := []string{all[0], all[2]}
	follow(collectors, []model.StaticTarget{stays})
	if targets, types := targetsShown(c); !slices.Equal(targets, left) || slices.Contains(types, all[1]) {
		t.Errorf("targets %v and types of %v once the shard moved, want %v", targets, types, left)
	}
	staticScrape(t, c, moved.Name, moved.Target, nil)
	if targets, _ := targetsShown(c); !slices.Equal(targets, left) {
		t.Errorf("targets %v after a scrape that ended late, want %v", targets, left)
	}
	stays.Target = "prod-b"
	follow(collectors, []model.StaticTarget{stays})
	if targets, _ := targetsShown(c); !slices.Equal(targets, all[:1]) {
		t.Errorf("targets %v once the target was changed, want the probe's alone", targets)
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	if len(status.targets) != 1 || status.types != len(status.targets[targetKey{"gcp", all[0], "compute.googleapis.com/"}].types) {
		t.Errorf("%d rows and %d types are kept", len(status.targets), status.types)
	}
}

// A static target whose parameters changed has one row, of what it reads
// now.
func TestAStaticTargetHasOneRow(t *testing.T) {
	freshState(t)
	c := gcpCollector(t, computeAPI(t), func(_ *model.Collector, r *GCPMonitoringConfig) { r.Metrics = []Metric{{Prefix: "{{param_prefix}}"}} })
	for _, prefix := range []string{"compute.googleapis.com/instance/cpu/", "compute.googleapis.com/instance/disk/"} {
		staticScrape(t, c, "a", "prod-a", map[string]string{"param_prefix": prefix})
	}
	rows := targetsTable(map[string]bool{"gcp": true}, now).Rows
	if len(rows) != 1 || rows[0][1].Note != "compute.googleapis.com/instance/disk/" {
		t.Errorf("rows %+v, want one, of the last scrape", rows)
	}
}

// The types table has each type of a target's last scrape, those that failed
// first, then those that returned nothing, and is bounded on the page and in
// memory.
func TestTheTypesTable(t *testing.T) {
	freshState(t)
	t.Cleanup(func() { statusNow.Set(time.Now) })
	statusNow.Set(func() time.Time { return now })
	record := func(target string, reads ...typeRead) {
		recordTarget(targetKey{"gcp", target, ""}, &document{Types: reads}, target, staticTarget{})
	}
	record("projects/a", typeRead{Type: "x/few", Series: 1, Seconds: 0.1}, typeRead{Type: "x/none"}, typeRead{Type: "x/many", Series: 9}, typeRead{Type: "x/bad", Error: "403"},
		typeRead{Type: "x/few", Series: 2, Seconds: 0.2, Error: "a page failed"})
	shown := func() []string {
		var out []string
		for _, row := range typesTable(map[string]bool{"gcp": true}, now).Rows {
			out = append(out, row[0].Text+" "+row[3].Text)
		}
		return out
	}
	if got, want := shown(), []string{"x/few 3", "x/bad 0", "x/none 0", "x/many 9"}; !slices.Equal(got, want) {
		t.Errorf("types %v, want %v", got, want)
	}
	few := typesTable(map[string]bool{"gcp": true}, now).Rows[0]
	if few[4].Text != "300ms" || few[4].Note != "in 2 reads" || !few[6].Warn || few[6].Text != "a page failed" {
		t.Errorf("a type of two reads is shown as %+v", few)
	}
	t.Cleanup(maxTypesShown.Set(2))
	if table := typesTable(map[string]bool{"gcp": true}, now); len(table.Rows) != 2 || table.More != "The first 2 of 4 are shown." {
		t.Errorf("%d rows and %q", len(table.Rows), table.More)
	}
	t.Cleanup(maxTypeRows.Set(4))
	statusNow.Set(func() time.Time { return now.Add(time.Minute) })
	record("projects/b", typeRead{Type: "x/b", Series: 1})
	if got := shown(); !slices.Equal(got, []string{"x/b 1"}) {
		t.Errorf("types %v past the bound, want the newest target's", got)
	}
	if targets, _ := targetsShown(&model.Collector{Name: "gcp"}); len(targets) != 2 {
		t.Errorf("targets %v, want both", targets)
	}
}
