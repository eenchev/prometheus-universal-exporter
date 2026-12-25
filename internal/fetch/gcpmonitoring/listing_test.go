package gcpmonitoring

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A scrape lists the types under each prefix, every page, only those with
// recent data, reads each with a token, the project's filter and a window
// ending the type's ingest delay ago, and answers the newest point of each
// series with its project.
func TestAScrapeListsAPrefixAndReadsEachActiveType(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	doc := scrapeDoc(t, gcpCollector(t, api, nil), "projects/prod-a", nil)
	if len(doc.Errors) > 0 {
		t.Fatal(doc.Errors)
	}
	if len(doc.Series) != 1 || doc.Series[0].ProjectID != "prod-a" || doc.Series[0].Value != 0.25 || doc.Series[0].MetricLabels["instance_name"] != "web-1" {
		t.Fatalf("series %+v", doc.Series)
	}
	var types []string
	for _, r := range doc.Types {
		types = append(types, r.Type)
	}
	if want := []string{"compute.googleapis.com/instance/cpu/utilization", "compute.googleapis.com/instance/disk/read_ops_count"}; !slices.Equal(types, want) {
		t.Errorf("types read %v, want %v: the inactive one is not", types, want)
	}
	var lists, reads int
	for _, call := range api.Calls() {
		if call.Header.Get("Authorization") != "Bearer token-1" {
			t.Errorf("%s carried %q", call.Path, call.Header.Get("Authorization"))
		}
		switch call.Path {
		case "/v3/projects/prod-a/metricDescriptors":
			lists++
			if call.Query.Get("activeOnly") != "true" {
				t.Errorf("listed without activeOnly: %v", call.Query)
			}
		case "/v3/projects/prod-a/timeSeries":
			reads++
			if !strings.Contains(call.Query.Get("filter"), `project = "prod-a"`) {
				t.Errorf("read %q without the project", call.Query.Get("filter"))
			}
			if strings.Contains(call.Query.Get("filter"), "cpu/utilization") && call.Query.Get("interval.endTime") != at(4*time.Minute) {
				t.Errorf("the window ends at %s, want the ingest delay of 240s before now", call.Query.Get("interval.endTime"))
			}
		}
	}
	if lists != 1 || reads != 2 || doc.Calls != 3 {
		t.Errorf("%d listings, %d reads, %d calls; want 1, 2 and 3", lists, reads, doc.Calls)
	}
}

// A listing of many types is read page after page.
func TestAListingFollowsItsPages(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) { a.PageSize = 1 })
	doc := scrapeDoc(t, gcpCollector(t, api, nil), "prod-a", nil)
	if len(doc.Types) != 2 {
		t.Fatalf("types %+v, want both active types over two pages", doc.Types)
	}
}

// active_only false lists every type.
func TestActiveOnlyFalseListsEveryType(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	doc := scrapeDoc(t, gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.ActiveOnly = new(bool) }), "prod-a", nil)
	if len(doc.Types) != 3 {
		t.Fatalf("types %+v, want all three", doc.Types)
	}
}

// A listing is kept for descriptor_ttl and shared by the collectors and
// targets that list the same prefix of the same project; once expired it
// is made again, and a refresh that fails keeps the listing before in
// force, saying so, for a minute before it is tried again.
func TestAListingIsKeptSharedAndRefreshed(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	listed := func() int {
		n := 0
		for _, call := range api.Calls() {
			if strings.HasSuffix(call.Path, "/metricDescriptors") {
				n++
			}
		}
		return n
	}
	one := gcpCollector(t, api, nil)
	other := gcpCollector(t, api, func(c *model.Collector, _ *GCPMonitoringConfig) { c.Name = "other" })
	scrapeDoc(t, one, "prod-a", nil)
	scrapeDoc(t, other, "projects/prod-a", nil)
	if listed() != 1 {
		t.Fatalf("%d listings, want one shared", listed())
	}
	listingsNow.Set(func() time.Time { return now.Add(2 * time.Hour) })
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.RefuseList["compute.googleapis.com/"] = http.StatusServiceUnavailable
	})
	doc := scrapeDoc(t, one, "prod-a", nil)
	if listed() != 2 || len(doc.Types) != 2 || len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0], "listing compute.googleapis.com/ failed, and the listing of") {
		t.Fatalf("%d listings, types %+v, errors %v", listed(), doc.Types, doc.Errors)
	}
	// The failed refresh is not tried again by every target at once, but
	// after a minute.
	scrapeDoc(t, other, "prod-a", nil)
	if listed() != 2 {
		t.Errorf("%d listings, want the failed one kept in force for a minute", listed())
	}
	listingsNow.Set(func() time.Time { return now.Add(2*time.Hour + 2*time.Minute) })
	scrapeDoc(t, other, "prod-a", nil)
	if listed() != 3 {
		t.Errorf("%d listings, want it tried again after a minute", listed())
	}
}

// A listing that fails part way is never kept, nor its lock: the scrape
// says so, and the next one lists again from the start.
func TestAListingThatFailsPartWayIsNotKept(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) { a.PageSize, a.RefuseListFrom = 1, 1 })
	c := gcpCollector(t, api, nil)
	if _, err := scrape(t, c, "prod-a", nil); err == nil || !strings.Contains(err.Error(), "listing the types under compute.googleapis.com/") {
		t.Fatalf("err=%v, want the listing's failure", err)
	}
	listings.mu.Lock()
	locks := len(listings.locks)
	listings.mu.Unlock()
	if locks != 0 {
		t.Errorf("%d locks kept for listings never made", locks)
	}
	api.Edit(func(a *gcpmonitoringtest.API) { a.RefuseListFrom = 0 })
	if doc := scrapeDoc(t, c, "prod-a", nil); len(doc.Types) != 2 {
		t.Errorf("types %+v, want both, listed again", doc.Types)
	}
}

// One type is listed as a prefix of its own name, with or without data,
// once for the targets that read it at once, and read alone; a type the
// project does not have, and that a read finds nothing of, is an error.
func TestOneTypeIsListedAsAPrefixOfItsName(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	// Calls long enough that the four scrapes start while the first
	// listing is made, on a loaded machine.
	api.Edit(func(a *gcpmonitoringtest.API) { a.Delay = 500 * time.Millisecond })
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Type: "compute.googleapis.com/instance/uptime"}, {Type: "compute.googleapis.com/instance/none"}}
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			doc := scrapeDoc(t, c, "prod-a", nil)
			if len(doc.Types) != 2 || doc.Types[0].Error != "" || doc.Types[1].Error == "" || len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0], "has no metric type compute.googleapis.com/instance/none") {
				t.Errorf("types %+v, errors %v", doc.Types, doc.Errors)
			}
		})
	}
	wg.Wait()
	listed := 0
	for _, call := range api.Calls() {
		if strings.HasSuffix(call.Path, "/metricDescriptors") {
			listed++
			if call.Query.Get("activeOnly") != "" {
				t.Errorf("one type listed with activeOnly")
			}
		}
	}
	if listed != 2 {
		t.Errorf("%d listings, want one for each type", listed)
	}
}

// A folder is read with one call per type for every project under it, its
// types listed in user_project, since Cloud Monitoring lists a project's
// types alone.
func TestAFolderListsItsTypesInUserProject(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Descriptors["central"] = a.Descriptors["prod-a"]
		a.Scopes["folders/123"] = []string{"prod-a"}
	})
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.Scope, r.UserProject = scopeScope, "central" })
	doc := scrapeDoc(t, c, "folders/123", nil)
	if len(doc.Errors) > 0 || len(doc.Series) != 1 || doc.Series[0].ProjectID != "prod-a" {
		t.Fatalf("series %+v, errors %v", doc.Series, doc.Errors)
	}
	for _, call := range api.Calls() {
		if strings.HasSuffix(call.Path, "/metricDescriptors") && call.Path != "/v3/projects/central/metricDescriptors" {
			t.Errorf("listed in %s, want central", call.Path)
		}
	}
}
