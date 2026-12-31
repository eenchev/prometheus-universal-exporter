package gcpmonitoring

import (
	"context"
	"encoding/json"
	"errors"
	"math"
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
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// With scope scope, one read of a scoping project gives the series of
// every project its metrics scope monitors, each with its own project_id.
func TestScopeScopeReadsEveryMonitoredProject(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Scopes["eu-monitoring"] = []string{"prod-a", "prod-b"}
		a.Series = append(a.Series, gcpmonitoringtest.Gauge("prod-b", "compute.googleapis.com/instance/cpu/utilization", "gce_instance", map[string]string{"instance_name": "db-1"}, 0.5, at(5*time.Minute)))
	})
	doc := scrapeDoc(t, gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.Scope = scopeScope }), "projects/eu-monitoring", nil)
	var projects []string
	for _, s := range doc.Series {
		projects = append(projects, s.ProjectID)
	}
	slices.Sort(projects)
	if !slices.Equal(projects, []string{"prod-a", "prod-b"}) {
		t.Errorf("projects %v, want each series' own", projects)
	}
	for _, call := range api.Calls() {
		if strings.Contains(call.Query.Get("filter"), "project =") {
			t.Errorf("scope scope read %q", call.Query.Get("filter"))
		}
	}
}

// A project is read through its region's scoping project as a target of
// the scoping project, with scope scope and a filter of the project.
func TestAProjectIsReadThroughItsScopingProjectWithAFilter(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Descriptors["eu-monitoring"] = a.Descriptors["prod-a"]
		a.Scopes["eu-monitoring"] = []string{"prod-a", "prod-b"}
		a.Series = append(a.Series, gcpmonitoringtest.Gauge("prod-b", "compute.googleapis.com/instance/cpu/utilization", "gce_instance", nil, 0.5, at(5*time.Minute)))
	})
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Scope = scopeScope
		r.Metrics = []Metric{{Prefix: "compute.googleapis.com/", Filter: `project = "{{param_project}}"`}}
	})
	doc := scrapeDoc(t, c, "projects/eu-monitoring", map[string]string{"param_project": "prod-a"})
	if len(doc.Series) != 1 || doc.Series[0].ProjectID != "prod-a" {
		t.Fatalf("series %+v, want prod-a's alone", doc.Series)
	}
	for _, call := range api.Calls() {
		if !strings.HasPrefix(call.Path, "/v3/projects/eu-monitoring/") {
			t.Errorf("called %s", call.Path)
		}
	}
}

// A prefix, a type and a filter may hold placeholders, whose values may not
// change the filter.
func TestPlaceholdersChooseWhatIsRead(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Prefix: "{{param_prefix}}", Filter: `resource.labels.zone = starts_with("{{param_zone}}")`}}
	})
	doc := scrapeDoc(t, c, "prod-a", map[string]string{"param_prefix": "compute.googleapis.com/instance/cpu/", "param_zone": "europe-"})
	if len(doc.Types) != 1 {
		t.Fatalf("types %+v, want the cpu type alone", doc.Types)
	}
	calls := api.Calls()
	if f := calls[len(calls)-1].Query.Get("filter"); !strings.Contains(f, `(resource.labels.zone = starts_with("europe-"))`) {
		t.Errorf("filter %q", f)
	}
	if _, err := scrape(t, c, "prod-a", map[string]string{"param_prefix": "compute.googleapis.com/", "param_zone": `x") OR metric.type = starts_with("`}); err == nil || !strings.Contains(err.Error(), "could change it") {
		t.Errorf("err=%v, want the value refused", err)
	}
}

// A filled placeholder is held to what a written value is, so a parameter
// cannot make a call name another path of the API.
func TestFilledPlaceholdersAreHeldToWrittenValues(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Type: "{{param_type}}"}}
		r.UserProject = "{{param_user}}"
	})
	for _, params := range []map[string]string{
		{"param_type": "../../../v1/projects/x/secrets", "param_user": "billing-1"},
		{"param_type": "compute.googleapis.com/instance/cpu/utilization", "param_user": "../billing"},
		{"param_type": "compute.googleapis.com/instance/%2e%2e", "param_user": "billing-1"},
	} {
		if _, err := scrape(t, c, "prod-a", params); err == nil || !strings.Contains(err.Error(), "once its placeholders are filled") && !strings.Contains(err.Error(), "placeholders filled") {
			t.Errorf("%v: err=%v, want the value refused", params, err)
		}
	}
	for _, call := range api.Calls() {
		if strings.Contains(call.Path, "..") || strings.Contains(call.Path, "secrets") {
			t.Errorf("called %s", call.Path)
		}
	}
}

// A type the API refuses is one of the document's errors, the others read;
// a 429 with nothing read, or every read refused, fails the scrape.
func TestARefusedTypeIsAnErrorAndA429OfEverythingFailsTheScrape(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, nil)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.RefuseRead["compute.googleapis.com/instance/disk/read_ops_count"] = http.StatusForbidden
	})
	doc := scrapeDoc(t, c, "prod-a", nil)
	if len(doc.Series) != 1 || len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0], "answered 403: REFUSED refused by the test") {
		t.Fatalf("series %d, errors %v", len(doc.Series), doc.Errors)
	}
	if n := collectorCount("gcp", "http_exporter_gcpmonitoring_refused_calls_total"); n != 1 {
		t.Errorf("%v refused calls counted, want 1", n)
	}
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.RefuseRead["compute.googleapis.com/instance/cpu/utilization"] = http.StatusTooManyRequests
	})
	if _, err := scrape(t, c, "prod-a", nil); err == nil || !strings.Contains(err.Error(), "answered 429") {
		t.Errorf("err=%v, want the 429 to fail the scrape", err)
	}
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.RefuseRead["compute.googleapis.com/instance/cpu/utilization"] = http.StatusForbidden
	})
	if _, err := scrape(t, c, "prod-a", nil); err == nil || !strings.Contains(err.Error(), "every read failed") {
		t.Errorf("err=%v, want every read refused to fail the scrape", err)
	}
}

// A 429 stops the reads still to come, which would be refused as it was,
// and the status page's row of the target says so.
func TestA429StopsTheReadsToCome(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.Concurrency = 1 })
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.RefuseRead["compute.googleapis.com/instance/cpu/utilization"] = http.StatusTooManyRequests
	})
	if _, err := scrape(t, c, "prod-a", nil); err == nil || !strings.Contains(err.Error(), "answered 429") {
		t.Fatalf("err=%v, want the 429 to fail the scrape", err)
	}
	status.mu.Lock()
	row := status.targets[targetKey{"gcp", "projects/prod-a", "compute.googleapis.com/"}]
	status.mu.Unlock()
	if row == nil || len(row.errors) != 1 || !strings.Contains(row.errors[0], "answered 429") {
		t.Errorf("status row %+v, want the scrape's 429", row)
	}
	if rows := targetsTable(map[string]bool{"gcp": true}, now).Rows; len(rows) != 1 || rows[0][7].Text != "–" {
		t.Errorf("rows %+v, want no weight suggested by a failed scrape", rows)
	}
	for _, call := range api.Calls() {
		if strings.HasSuffix(call.Path, "/timeSeries") && strings.Contains(call.Query.Get("filter"), "read_ops_count") {
			t.Errorf("read %s after the 429", call.Query.Get("filter"))
		}
	}
}

// A token Google refuses is dropped and another asked for, once.
func TestARefusedTokenIsAskedAgain(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, nil)
	scrapeDoc(t, c, "prod-a", nil)
	api.Edit(func(a *gcpmonitoringtest.API) { a.RejectToken = "token-1" })
	listingsNow.Set(func() time.Time { return now.Add(2 * time.Hour) })
	if doc := scrapeDoc(t, c, "prod-a", nil); len(doc.Errors) > 0 || len(doc.Series) != 1 {
		t.Fatalf("errors %v", doc.Errors)
	}
	if api.Tokens != 2 {
		t.Errorf("%d tokens, want a second after the first was refused", api.Tokens)
	}
}

// user_project is sent on every call as X-Goog-User-Project.
func TestTheUserProjectIsSentOnEveryCall(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	scrapeDoc(t, gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.UserProject = "projects/central" }), "prod-a", nil)
	for _, call := range api.Calls() {
		if call.Header.Get("X-Goog-User-Project") != "central" {
			t.Errorf("%s sent %q", call.Path, call.Header.Get("X-Goog-User-Project"))
		}
	}
}

// A series the API returns twice keeps its newest point and is counted;
// two series apart by a label stay apart, whatever their values hold.
func TestDuplicatesKeepTheNewestPointAndDistinctSeriesStayApart(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	cpu := "compute.googleapis.com/instance/cpu/utilization"
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Series = []gcpmonitoringtest.Series{
			gcpmonitoringtest.Gauge("prod-a", cpu, "gce_instance", map[string]string{"a": "x"}, 1, at(6*time.Minute)),
			gcpmonitoringtest.Gauge("prod-a", cpu, "gce_instance", map[string]string{"a": "x"}, 2, at(5*time.Minute)),
			gcpmonitoringtest.Gauge("prod-a", cpu, "gce_instance", map[string]string{"a": "x|b:y"}, 3, at(5*time.Minute)),
			gcpmonitoringtest.Gauge("prod-a", cpu, "gce_instance", map[string]string{"a": "x", "b": "y"}, 4, at(5*time.Minute)),
		}
	})
	doc := scrapeDoc(t, gcpCollector(t, api, nil), "prod-a", nil)
	var values []float64
	for _, s := range doc.Series {
		values = append(values, float64(s.Value))
	}
	slices.Sort(values)
	if !slices.Equal(values, []float64{2, 3, 4}) || doc.Duplicates != 1 {
		t.Errorf("values %v, %d duplicates; want 2, 3 and 4, and 1", values, doc.Duplicates)
	}
	if got := collectorCount("gcp", "http_exporter_gcpmonitoring_duplicate_series_total"); got != 1 {
		t.Errorf("duplicates counted %v", got)
	}
}

// A STRING series is no sample: it is left out and counted.
func TestAStringSeriesIsDroppedAndCounted(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Series[0].JSON["points"] = []any{map[string]any{"interval": map[string]any{"endTime": at(5 * time.Minute)}, "value": map[string]any{"stringValue": "RUNNING"}}}
	})
	doc := scrapeDoc(t, gcpCollector(t, api, nil), "prod-a", nil)
	if len(doc.Series) != 0 || doc.Dropped != 1 || collectorCount("gcp", "http_exporter_gcpmonitoring_dropped_series_total") != 1 {
		t.Errorf("series %+v, dropped %d", doc.Series, doc.Dropped)
	}
}

// With an aggregation, a read asks it, its window aligned to the alignment
// period.
func TestAnAggregatedReadIsAligned(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	scrapeNow.Set(func() time.Time { return now.Add(30 * time.Second) })
	scrapeDoc(t, gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.IngestDelay = "0s"
		r.Metrics = []Metric{{Type: "compute.googleapis.com/instance/cpu/utilization", Aggregation: &Aggregation{
			AlignmentPeriod: model.Duration(time.Minute), Aligner: "ALIGN_MEAN", Reducer: "REDUCE_SUM", GroupBy: []string{"resource.labels.zone"},
		}}}
	}), "prod-a", nil)
	calls := api.Calls()
	q := calls[len(calls)-1].Query
	if q.Get("interval.endTime") != at(0) || q.Get("interval.startTime") != at(5*time.Minute) || q.Get("aggregation.alignmentPeriod") != "60s" ||
		q.Get("aggregation.perSeriesAligner") != "ALIGN_MEAN" || q.Get("aggregation.crossSeriesReducer") != "REDUCE_SUM" || q.Get("aggregation.groupByFields") != "resource.labels.zone" {
		t.Errorf("query %v", q)
	}
}

// A scrape reads concurrency types at once, no more.
func TestAScrapeReadsConcurrencyTypesAtOnce(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	// Reads long enough that the second starts while the first is read
	// on a loaded machine.
	api.Edit(func(a *gcpmonitoringtest.API) { a.Delay = 500 * time.Millisecond })
	scrapeDoc(t, gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.Concurrency = 1 }), "prod-a", nil)
	if api.MaxInFlight != 1 {
		t.Errorf("%d reads at once, want 1", api.MaxInFlight)
	}
	api.Edit(func(a *gcpmonitoringtest.API) { a.MaxInFlight = 0 })
	scrapeDoc(t, gcpCollector(t, api, func(c *model.Collector, _ *GCPMonitoringConfig) { c.Name = "four" }), "prod-a", nil)
	if api.MaxInFlight != 2 {
		t.Errorf("%d reads at once, want both types", api.MaxInFlight)
	}
}

// Reads made at once each keep their own outcome and timings in a debug
// run's trace, in the order of the types read, rather than every one's
// landing on whichever was recorded last.
func TestReadsAtOnceAreEachTraced(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) { a.Delay = 500 * time.Millisecond })
	c := gcpCollector(t, api, nil)
	ctx, trace := fetch.WithRequestTrace(context.Background())
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := fetch.FetchCollector(ctx, "prod-a", c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if api.MaxInFlight != 2 {
		t.Fatalf("%d reads at once, want both types", api.MaxInFlight)
	}
	var reads []string
	for _, r := range trace.Requests() {
		if r.Outcome != "200 OK" || r.Duration < 500*time.Millisecond || r.Phases == nil {
			t.Errorf("%s was traced with outcome %q in %v and phases %v", r.URL, r.Outcome, r.Duration, r.Phases)
		}
		if strings.Contains(r.URL, "/timeSeries") {
			reads = append(reads, r.URL)
		}
	}
	if len(reads) != 2 || !strings.Contains(reads[0], "cpu%2Futilization") || !strings.Contains(reads[1], "read_ops_count") {
		t.Errorf("the reads traced are %q, want cpu/utilization's then read_ops_count's", reads)
	}
}

// A type sampled less often than lookback is read over a sample period, so
// its point is in the window; and the document says each type's kind,
// unit, sample period, ingest delay and window.
func TestASlowTypeIsReadOverItsSamplePeriod(t *testing.T) {
	freshState(t)
	api := gcpmonitoringtest.Start(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Descriptors["prod-a"] = []gcpmonitoringtest.Descriptor{
			{Type: "storage.googleapis.com/storage/total_bytes", Kind: "GAUGE", ValueType: "DOUBLE", Unit: "By", SamplePeriod: "300s", IngestDelay: "600s", Active: true},
		}
		a.Series = []gcpmonitoringtest.Series{
			gcpmonitoringtest.Gauge("prod-a", "storage.googleapis.com/storage/total_bytes", "gcs_bucket", nil, 42, at(14*time.Minute)),
		}
	})
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics, r.Lookback = []Metric{{Prefix: "storage.googleapis.com/"}}, "1m"
	})
	doc := scrapeDoc(t, c, "prod-a", nil)
	if len(doc.Series) != 1 {
		t.Errorf("series %+v, want the point 14m ago in a window of 5m ending 10m ago", doc.Series)
	}
	r := doc.Types[0]
	if r.Kind != "GAUGE" || r.Unit != "By" || r.SamplePeriod != "300s" || r.IngestDelay != "600s" || !r.End.Equal(now.Add(-10*time.Minute)) || !r.Start.Equal(now.Add(-15*time.Minute)) {
		t.Errorf("type %+v", r)
	}
}

// A lookback may be a placeholder, so a static target sets its own; a
// filled one is checked as a written one, and the alignment periods
// against it.
func TestALookbackPlaceholderSetsATargetsWindow(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Lookback = "{{param_lookback:5m}}"
		r.Metrics = []Metric{{Type: "compute.googleapis.com/instance/cpu/utilization", Aggregation: &Aggregation{Aligner: "ALIGN_MEAN", AlignmentPeriod: model.Duration(10 * time.Minute)}}}
	})
	doc := scrapeDoc(t, c, "prod-a", map[string]string{"param_lookback": "1h"})
	if r := doc.Types[0]; r.End.Sub(r.Start) != time.Hour {
		t.Errorf("window %s to %s, want an hour", r.Start, r.End)
	}
	if _, err := scrape(t, c, "prod-a", nil); err == nil || !strings.Contains(err.Error(), "longer than request.lookback") {
		t.Errorf("err=%v, want the default 5m refused under the 10m alignment period", err)
	}
	if _, err := scrape(t, c, "prod-a", map[string]string{"param_lookback": "soon"}); err == nil || !strings.Contains(err.Error(), "request.lookback, its placeholders filled") {
		t.Errorf("err=%v, want the filled lookback refused", err)
	}
}

// A failed call is an apiError naming the status and what Google said.
func TestGoogleSaid(t *testing.T) {
	err := error(&apiError{status: 403, said: fetch.GoogleSaid([]byte(`{"error":{"status":"PERMISSION_DENIED","message":"no\naccess"}}`))})
	if !errors.As(err, new(*apiError)) || err.Error() != "Cloud Monitoring answered 403: PERMISSION_DENIED no?access" {
		t.Errorf("%v", err)
	}
	if !errors.Is(err, fetch.ErrCredentialRefused) || errors.Is(&apiError{status: 503}, fetch.ErrCredentialRefused) {
		t.Error("a 403, and it alone, is a refused credential")
	}
}

// A point whose value is NaN or an infinity, which Cloud Monitoring's JSON
// writes as proto3's does, "NaN" and "Infinity", is read with the other
// series of its type, not taken for an answer that is not the API's: the
// document writes it as Prometheus does, and so does the text.
func TestAPointOfNaNOrAnInfinityIsRead(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		for i, special := range []string{"NaN", "Infinity"} {
			s := gcpmonitoringtest.Gauge("prod-a", "compute.googleapis.com/instance/cpu/utilization", "gce_instance", map[string]string{"instance_name": "odd-" + strconv.Itoa(i)}, 0, at(5*time.Minute))
			s.JSON["points"].([]any)[0].(map[string]any)["value"] = map[string]any{"doubleValue": special}
			a.Series = append(a.Series, s)
		}
	})
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Type: "compute.googleapis.com/instance/cpu/utilization"}}
	})
	resp, err := scrape(t, c, "prod-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resp.Body), `"value":"NaN"`) || !strings.Contains(string(resp.Body), `"value":"+Inf"`) {
		t.Errorf("document %s", resp.Body)
	}
	var doc document
	if err := json.Unmarshal(resp.Body, &doc); err != nil || len(doc.Series) != 3 || len(doc.Errors) != 0 {
		t.Fatalf("%v, document %+v", err, doc)
	}
	text := gcpCollector(t, api, func(c *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Type: "compute.googleapis.com/instance/cpu/utilization"}}
		c.Request.Format = formatStackdriver
	})
	resp, err = scrape(t, text, "prod-a", nil)
	if err != nil || !strings.Contains(string(resp.Body), `instance_name="odd-0"`) || !strings.Contains(string(resp.Body), "} NaN\n") || !strings.Contains(string(resp.Body), "} +Inf\n") {
		t.Errorf("%v, text %s", err, resp.Body)
	}
}

// A value written null, as a distribution's mean may be, reads as a
// float64's would, as nothing, not as an answer that is not the API's.
func TestANullNumberReadsAsNothing(t *testing.T) {
	var d distribution
	if err := json.Unmarshal([]byte(`{"count": "0", "mean": null}`), &d); err != nil || d.Mean != 0 {
		t.Errorf("mean null: %v, %v", d.Mean, err)
	}
	var v number
	if err := json.Unmarshal([]byte(`"-Infinity"`), &v); err != nil || !math.IsInf(float64(v), -1) {
		t.Errorf("-Infinity: %v, %v", v, err)
	}
}

// A distribution's number of buckets is an answer's word: a negative or a
// vast one leaves the point out, without room made for it. A panic in a
// request made beside others is raised on the scrape's own goroutine, whose
// recovery it is.
func TestAnOddDistributionEndsNoProcess(t *testing.T) {
	for _, kind := range []string{"linearBuckets", "exponentialBuckets"} {
		for n, want := range map[string]bool{"-5": false, "2000000000000": false, "2": true} {
			var d distribution
			if err := json.Unmarshal([]byte(`{"count": "1", "bucketCounts": ["0", "1"], "bucketOptions": {"`+kind+`": {"numFiniteBuckets": `+n+`}}}`), &d); err != nil {
				t.Fatal(err)
			}
			if h, ok := histogramOf(&d); ok != want || (ok && len(h.Buckets) != 4) {
				t.Errorf("%s of %s buckets: %+v, %v", kind, n, h, ok)
			}
		}
	}
	raised := testutil.Caught(func() {
		_, _ = eachAtOnce(t.Context(), 3, 2, func(_ context.Context, i int) error {
			if i == 1 {
				panic("an odd answer")
			}
			return nil
		})
	})
	if p, ok := raised.(*fetch.GoroutinePanic); !ok || !strings.Contains(p.Error(), "an odd answer") {
		t.Errorf("raised %v", raised)
	}
}

// A read Cloud Monitoring says is incomplete keeps the series that came,
// every page of them, and says what is missing among the errors; one that
// returned nothing failed.
func TestAnIncompleteReadKeepsWhatCame(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	cpu := "compute.googleapis.com/instance/cpu/utilization"
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Series = append(a.Series, gcpmonitoringtest.Gauge("prod-a", cpu, "gce_instance", map[string]string{"instance_name": "web-2"}, 0.5, at(5*time.Minute)))
		a.Incomplete = map[string]map[string]any{cpu: {"executionErrors": []any{map[string]any{"message": "a shard timed out"}}, "unreachable": []any{"us-east1"}}}
	})
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.Metrics, r.PageSize = []Metric{{Type: cpu}}, 1 })
	doc := scrapeDoc(t, c, "prod-a", nil)
	want := "reading " + cpu + ": the read is incomplete, as Cloud Monitoring says: a shard timed out; unreachable: us-east1"
	if len(doc.Series) != 2 || !slices.Equal(doc.Errors, []string{want}) || doc.Types[0].Error == "" {
		t.Errorf("%d series, errors %q; want 2 and %q", len(doc.Series), doc.Errors, want)
	}
	api.Edit(func(a *gcpmonitoringtest.API) { a.Series = nil })
	if _, err := scrape(t, c, "prod-a", nil); err == nil || !strings.Contains(err.Error(), "every read failed, the first with: the read is incomplete") {
		t.Errorf("err=%v, want an incomplete read of nothing to fail", err)
	}
}

// Without a token the scrape fails at once: no other type asks for one.
func TestNoTokenFailsTheScrapeAtOnce(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	asked := 0
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		http.Error(w, "no account", http.StatusNotFound)
	}))
	defer metadata.Close()
	c := gcpCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics = []Metric{{Prefix: "compute.googleapis.com/instance/cpu/"}, {Prefix: "compute.googleapis.com/instance/disk/"}}
	})
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(metadata.URL, "http://"))
	if _, err := scrape(t, c, "prod-a", nil); err == nil || !strings.Contains(err.Error(), "gave no access token (404)") {
		t.Errorf("err=%v, want the token's", err)
	}
	if asked != 1 {
		t.Errorf("asked for a token %d times, want once", asked)
	}
}

// With stackdriver_exporter's names, series that become one there are
// written once, and the others counted as left out.
func TestSeriesLeftOutOfTheTextAreCounted(t *testing.T) {
	freshState(t)
	api := computeAPI(t)
	cpu := "compute.googleapis.com/instance/cpu/utilization"
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Series = nil
		for _, zone := range []string{"a", "b"} {
			s := gcpmonitoringtest.Gauge("prod-a", cpu, "gce_instance", map[string]string{"zone": "all"}, 0.5, at(5*time.Minute))
			s.JSON["resource"] = map[string]any{"type": "gce_instance", "labels": map[string]any{"zone": zone}}
			a.Series = append(a.Series, s)
		}
	})
	c := gcpCollector(t, api, func(c *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics, c.Request.Format = []Metric{{Type: cpu}}, formatStackdriver
	})
	resp, err := scrape(t, c, "prod-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, left := strings.Count(string(resp.Body), "\nstackdriver_"), collectorCount(c.Name, "http_exporter_gcpmonitoring_dropped_series_total"); n != 1 || left != 1 {
		t.Errorf("%d samples and %v left out, want 1 and 1:\n%s", n, left, resp.Body)
	}
}

// A distribution that comes without its histogram has its count and its mean
// alone: buckets of 0 would say that every value is past the last bound.
func TestADistributionWithoutBucketCountsHasNoBuckets(t *testing.T) {
	for text, want := range map[string][]bucket{
		`{"count": "4", "mean": 2, "bucketOptions": {"explicitBuckets": {"bounds": [1, 5]}}}`:                             {{math.Inf(1), 4}},
		`{"count": "4", "mean": 2, "bucketOptions": {"explicitBuckets": {"bounds": [1, 5]}}, "bucketCounts": ["1", "3"]}`: {{1, 1}, {5, 4}, {math.Inf(1), 4}},
		`{"bucketOptions": {"explicitBuckets": {"bounds": [1, 5]}}}`:                                                      {{1, 0}, {5, 0}, {math.Inf(1), 0}},
	} {
		var d distribution
		if err := json.Unmarshal([]byte(text), &d); err != nil {
			t.Fatal(err)
		}
		if h, ok := histogramOf(&d); !ok || !slices.Equal(h.Buckets, want) {
			t.Errorf("%s has the buckets %v, want %v", text, h.Buckets, want)
		}
	}
}
