package gcpmonitoring

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// regionAPI is a stand-in whose scoping project, eu-monitoring, monitors n
// projects, each with a series of each of types types.
func regionAPI(t *testing.T, n, types int) *gcpmonitoringtest.API {
	t.Helper()
	api := gcpmonitoringtest.Start(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.PageSize = 1000
		a.Numbers = map[string]string{"eu-monitoring": "100000"}
		for i := range n {
			id := fmt.Sprintf("shop-%04d", i)
			a.Scopes["eu-monitoring"] = append(a.Scopes["eu-monitoring"], id)
			a.Numbers[id] = strconv.Itoa(200000 + i)
		}
		for i := range types {
			name := fmt.Sprintf("compute.googleapis.com/instance/t%03d", i)
			a.Descriptors["eu-monitoring"] = append(a.Descriptors["eu-monitoring"], gcpmonitoringtest.Descriptor{Type: name, Kind: "GAUGE", ValueType: "DOUBLE", Active: true})
			for _, p := range append([]string{"eu-monitoring"}, a.Scopes["eu-monitoring"]...) {
				a.Series = append(a.Series, gcpmonitoringtest.Gauge(p, name, "gce_instance", map[string]string{"instance_name": "web"}, 1, at(time.Minute)))
			}
		}
	})
	return api
}

// The shards of a scoping project together read every series once: a type's
// in one shard, and, of an entry with shard_by project, in the shard of its
// project. The calls for the types are split, not multiplied.
func TestTheShardsOfATargetReadEverySeriesOnce(t *testing.T) {
	freshState(t)
	const projects, types, shards = 250, 12, 4
	api := regionAPI(t, projects, types)
	heavy := "compute.googleapis.com/instance/t000"
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Scope = scopeScope
		r.Metrics = []Metric{{Type: heavy, ShardBy: shardByProject}, {Prefix: "compute.googleapis.com/"}}
	})
	seen := map[string]int{}
	for i := range shards {
		target := fmt.Sprintf("projects/eu-monitoring/shards/%dof%d", i+1, shards)
		doc := scrapeDoc(t, c, target, nil)
		if doc.Target != target || len(doc.Errors) > 0 {
			t.Fatalf("target %s, errors %v", doc.Target, doc.Errors)
		}
		ofHeavy := 0
		for _, s := range doc.Series {
			seen[s.Type+" "+s.ProjectID]++
			if s.Type == heavy {
				ofHeavy++
			}
		}
		if ofHeavy < 30 || ofHeavy > 100 {
			t.Errorf("shard %d has %d of the %d projects of the type split by project", i+1, ofHeavy, projects+1)
		}
	}
	if want := (projects + 1) * types; len(seen) != want {
		t.Errorf("%d series read, want %d", len(seen), want)
	}
	for key, n := range seen {
		if n != 1 {
			t.Errorf("%s was read %d times", key, n)
		}
	}
	reads := map[string]int{}
	for _, call := range api.Calls() {
		if strings.HasSuffix(call.Path, "/timeSeries") {
			reads[typeOf(call.Query.Get("filter"))]++
		}
		if call.Path != "/v3/projects/eu-monitoring/timeSeries" && call.Path != "/v3/projects/eu-monitoring/metricDescriptors" && call.Path != "/v1/locations/global/metricsScopes/eu-monitoring" {
			t.Errorf("called %s", call.Path)
		}
	}
	for typ, n := range reads {
		if want := map[bool]int{true: shards, false: 1}[typ == heavy]; n != want {
			t.Errorf("%s was read with %d calls, want %d", typ, n, want)
		}
	}
}

func typeOf(filter string) string {
	_, rest, _ := strings.Cut(filter, `metric.type = "`)
	typ, _, _ := strings.Cut(rest, `"`)
	return typ
}

// An entry split by project names 100 projects a call at most, and is read
// so by a target that is no shard too, its reads one of the document's
// types each.
func TestAReadSplitByProjectNamesAHundredProjectsAtMost(t *testing.T) {
	freshState(t)
	api := regionAPI(t, 250, 1)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Scope, r.Metrics = scopeScope, []Metric{{Prefix: "compute.googleapis.com/", ShardBy: shardByProject}}
	})
	doc := scrapeDoc(t, c, "projects/eu-monitoring", nil)
	var named []int
	for _, r := range doc.Types {
		named = append(named, r.Projects)
	}
	if len(doc.Series) != 251 || !slices.Equal(named, []int{100, 100, 51}) {
		t.Errorf("%d series, reads of %v projects", len(doc.Series), named)
	}
	for _, call := range api.Calls() {
		if f := call.Query.Get("filter"); strings.Contains(f, `"000"`) {
			t.Errorf("a deleted project was named: %s", f)
		}
	}
	// The kept listing of the monitored projects is a row of the status page.
	found := false
	for _, row := range listingsTable(time.Now()).Rows {
		found = found || (row[0].Text == "projects/eu-monitoring" && row[1].Text == "monitored projects" && row[2].Text == "251")
	}
	if !found {
		t.Errorf("no row of the 251 monitored projects in %+v", listingsTable(time.Now()).Rows)
	}
}

// What a target's shard may be, and what an entry split by project needs.
func TestAShardIsChecked(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, nil)
	for target, want := range map[string]string{
		"projects/prod-a/shards/1of8":    "",
		"prod-a/shards/8of8":             "",
		"projects/prod-a/shards/9of8":    "is not from 1of8 to 8of8",
		"projects/prod-a/shards/0of8":    "is not <number>of<shards>",
		"projects/prod-a/shards/1of2000": "of 1000 shards at most",
		"projects/prod-a/shards/":        "is not <number>of<shards>",
		"folders/12/shards/1of8":         "scope own reads one project's series",
	} {
		err := gcpRequester{}.CheckTarget(c, target, false)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", target, err, want)
		}
	}
	split := func(a *Aggregation) Metric {
		return Metric{Prefix: "compute.googleapis.com/", ShardBy: shardByProject, Aggregation: a}
	}
	for _, tc := range []struct {
		scope string
		m     Metric
		want  string
	}{
		{scopeOwn, split(nil), "scope own reads one project"},
		{scopeScope, Metric{Prefix: "a.b/", ShardBy: "zone"}, "want type or project"},
		{scopeScope, split(&Aggregation{Aligner: "ALIGN_MEAN", Reducer: "REDUCE_SUM"}), "needs resource.labels.project_id"},
		{scopeScope, split(&Aggregation{Aligner: "ALIGN_MEAN", Reducer: "REDUCE_SUM", GroupBy: []string{"resource.labels.project_id"}}), ""},
		{scopeScope, split(&Aggregation{Aligner: "ALIGN_MEAN"}), ""},
	} {
		err := checkShardBy("metrics[0]", tc.scope, tc.m)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: %v, want %q", tc.m, err, tc.want)
		}
	}
	folder := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Scope, r.UserProject, r.Metrics = scopeScope, "prod-a", []Metric{split(nil)}
	})
	if err := (gcpRequester{}).CheckTarget(folder, "folders/12", false); err == nil || !strings.Contains(err.Error(), "shard_by project") {
		t.Errorf("a folder split by project: %v", err)
	}
}

// The queries of a promql collector are split over a target's shards.
func TestPromQLQueriesAreSplitOverTheShards(t *testing.T) {
	freshState(t)
	api := gcpmonitoringtest.Start(t)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = nil
		for i := range 5 {
			q := fmt.Sprintf("q%d", i)
			r.PromQL = append(r.PromQL, PromQL{Query: q, Name: q})
			api.Edit(func(a *gcpmonitoringtest.API) {
				if a.PromQL["prod-a"] == nil {
					a.PromQL["prod-a"] = map[string]gcpmonitoringtest.PromAnswer{}
				}
				a.PromQL["prod-a"][q] = gcpmonitoringtest.Vector(1, gcpmonitoringtest.Sample{Value: "1"})
			})
		}
	})
	for part, want := range map[string]string{"1of2": "q0 0,q2 2,q4 4", "2of2": "q1 1,q3 3"} {
		doc := promDoc(t, c, "projects/prod-a/shards/"+part, nil)
		var got []string
		for _, s := range doc.Series {
			got = append(got, fmt.Sprint(s.Name, " ", s.Query))
		}
		if strings.Join(got, ",") != want {
			t.Errorf("shard %s: %v, want %s", part, got, want)
		}
	}
	if err := (gcpRequester{}).CheckTarget(c, "projects/prod-a/shards/1of6", false); err == nil || !strings.Contains(err.Error(), "no more shards than queries") {
		t.Errorf("more shards than queries: %v", err)
	}
}

// A 429 part way, or the scrape's time for reading ending, keeps what was
// read, says how much was not, and counts it.
func TestAScrapeCutShortKeepsWhatItRead(t *testing.T) {
	freshState(t)
	api := regionAPI(t, 1, 10)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.Scope, r.Concurrency = scopeScope, 1 })
	api.Edit(func(a *gcpmonitoringtest.API) { a.RefuseReadsAfter = 4 })
	doc := scrapeDoc(t, c, "projects/eu-monitoring", nil)
	if len(doc.Series) != 8 || len(doc.Types) != 10 || len(doc.Errors) != 2 || !strings.Contains(doc.Errors[1], "answered 429") ||
		!strings.Contains(doc.Errors[0], "5 of 10 not read, as the scrape was cut short: Cloud Monitoring answered 429") {
		t.Errorf("%d series, %d types, errors %q", len(doc.Series), len(doc.Types), doc.Errors)
	}
	if n := collectorCount("gcp", "http_exporter_gcpmonitoring_failed_reads_total"); n != 6 {
		t.Errorf("%v failed reads counted, want 6", n)
	}
	api.Edit(func(a *gcpmonitoringtest.API) { a.RefuseReadsAfter, a.Delay = 0, 300*time.Millisecond })
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, "projects/eu-monitoring", c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	doc = document{}
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatal(err)
	}
	if n := len(doc.Series); n == 0 || n >= 20 || !strings.Contains(strings.Join(doc.Errors, "\n"), "not read, as the scrape was cut short") {
		t.Errorf("past the deadline: %d series, errors %q", n, doc.Errors)
	}
}

// The shards of a target are rows in the order of their numbers, and say no
// project is billed but where it is another than the one they are of.
func TestTheTargetsTableOrdersShardsByNumber(t *testing.T) {
	freshState(t)
	var want []string
	for _, target := range []string{"projects/eu-monitoring/shards/10of16", "projects/eu-monitoring/shards/2of16", "projects/eu-monitoring/shards/1of16", "projects/eu-monitoring"} {
		recordTarget(targetKey{"gcp", target, "x"}, &document{}, "projects/eu-monitoring", staticTarget{})
	}
	for _, row := range targetsTable(map[string]bool{"gcp": true}, time.Now()).Rows {
		want = append(want, row[1].Text)
		if row[5].Note != "" {
			t.Errorf("%s: the calls' note %q", row[1].Text, row[5].Note)
		}
	}
	if !slices.Equal(want, []string{"projects/eu-monitoring", "projects/eu-monitoring/shards/1of16", "projects/eu-monitoring/shards/2of16", "projects/eu-monitoring/shards/10of16"}) {
		t.Errorf("rows %v", want)
	}
}

// A type that the listing lacks, as one a monitored project alone defines,
// is read all the same.
func TestATypeTheListingLacksIsRead(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	custom := "custom.googleapis.com/shop/orders"
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Series = append(a.Series, gcpmonitoringtest.Gauge("prod-a", custom, "global", nil, 7, at(time.Minute)))
	})
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.Metrics = []Metric{{Type: custom}} })
	doc := scrapeDoc(t, c, "prod-a", nil)
	if len(doc.Series) != 1 || doc.Series[0].Kind != "GAUGE" || doc.Series[0].Value != 7 || len(doc.Errors) != 0 {
		t.Errorf("%+v", doc)
	}
}

// A shard whose type nothing has says so and succeeds, as other shards read
// on; of an entry split by project it says nothing, since the projects of
// another shard may have the type.
func TestAShardWithoutItsTypesSucceeds(t *testing.T) {
	freshState(t)
	api := regionAPI(t, 4, 1)
	for shardBy, want := range map[string]int{shardByType: 1, shardByProject: 0} {
		c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Scope, r.Metrics = scopeScope, []Metric{{Type: "custom.googleapis.com/shop/none", ShardBy: shardBy}}
		})
		n := 0
		for i := range 2 {
			doc := scrapeDoc(t, c, fmt.Sprintf("projects/eu-monitoring/shards/%dof2", i+1), nil)
			n += len(doc.Errors)
		}
		if n != want {
			t.Errorf("shard_by %s: %d errors over the shards, want %d", shardBy, n, want)
		}
	}
}

// A page over the response limit is asked for again half as long, which the
// type's later pages and scrapes keep.
func TestAPageOverTheResponseLimitIsHalved(t *testing.T) {
	freshState(t)
	api := regionAPI(t, 40, 1)
	c := gcpCollector(t, api, func(co *model.Collector, r *GCPMonitoringConfig) {
		r.Scope = scopeScope
		co.Limits.MaxResponseBytes = 3 << 10
	})
	for i := range 2 {
		doc := scrapeDoc(t, c, "projects/eu-monitoring", nil)
		if len(doc.Series) != 41 || len(doc.Errors) != 0 {
			t.Fatalf("scrape %d: %d series, errors %v", i, len(doc.Series), doc.Errors)
		}
	}
	refused := 0
	last := ""
	for _, call := range api.Calls() {
		if size := call.Query.Get("pageSize"); strings.HasSuffix(call.Path, "/timeSeries") && size != last {
			refused++
			last = size
		}
	}
	// 10000 halved to 9, which stays the size.
	if refused != 11 || last != "9" {
		t.Errorf("%d page sizes, the last %s", refused, last)
	}
}

// No token fails the scrape at once, whatever was read.
func TestARefusedTokenFailsAScrapePartWay(t *testing.T) {
	failures := []error{nil, &apiError{status: http.StatusUnauthorized}, &notMade{&apiError{status: http.StatusUnauthorized}}}
	if err := failedWhole(t.Context(), failures, 1, func(int) string { return "reading x" }, "read"); err == nil {
		t.Error("a refused token left the scrape in force")
	}
	failures[1] = &apiError{status: http.StatusTooManyRequests}
	if err := failedWhole(t.Context(), failures, 1, func(int) string { return "reading x" }, "read"); err != nil {
		t.Errorf("a 429 after a read: %v", err)
	}
}

// A type that appears after the first listing is read by one shard once
// descriptor_ttl has passed, 5 minutes unless set, and of two collectors
// that share a listing the shorter descriptor_ttl holds.
func TestANewTypeIsReadOnceTheListingExpires(t *testing.T) {
	const name, target = "compute.googleapis.com/instance/brand_new", "projects/eu-monitoring/shards/%dof4"
	for _, test := range []struct {
		title      string
		first, ttl time.Duration // of the collector that lists first, and of the one that reads
		want       time.Duration
	}{
		{"by default", 0, 0, 5 * time.Minute},
		{"as set", 2 * time.Minute, 2 * time.Minute, 2 * time.Minute},
		{"sooner than the collector that listed", time.Hour, time.Minute, time.Minute},
	} {
		t.Run(test.title, func(t *testing.T) {
			freshState(t)
			api := regionAPI(t, 2, 3)
			with := func(ttl time.Duration) *model.Collector {
				return gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
					r.Scope, r.DescriptorTTL = scopeScope, model.Duration(ttl)
				})
			}
			first, c := with(test.first), with(test.ttl)
			for i := range 4 {
				scrapeDoc(t, first, fmt.Sprintf(target, i+1), nil)
			}
			api.Edit(func(a *gcpmonitoringtest.API) {
				a.Descriptors["eu-monitoring"] = append(a.Descriptors["eu-monitoring"], gcpmonitoringtest.Descriptor{Type: name, Kind: "GAUGE", ValueType: "DOUBLE", Active: true})
				a.Series = append(a.Series, gcpmonitoringtest.Gauge("shop-0000", name, "gce_instance", nil, 1, at(time.Minute)))
			})
			read := func(after time.Duration) (shards int) {
				listingsNow.Set(func() time.Time { return now.Add(after) })
				for i := range 4 {
					if slices.ContainsFunc(scrapeDoc(t, c, fmt.Sprintf(target, i+1), nil).Series, func(s series) bool { return s.Type == name }) {
						shards++
					}
				}
				return shards
			}
			if n := read(test.want - time.Second); n != 0 {
				t.Errorf("%d shards read the type before the listing expired", n)
			}
			if n := read(test.want); n != 1 {
				t.Errorf("%d shards read the type once the listing expired, want one", n)
			}
		})
	}
}
