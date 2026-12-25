package gcpmonitoring

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A collector with promql: PromQL instant queries of the target project
// through Cloud Monitoring's Prometheus API.

const (
	cpuQuery  = "sum by (zone) (compute_googleapis_com:instance_cpu_utilization)"
	upQuery   = `up{job="web"}`
	queryPath = "/v1/projects/scope-eu/location/global/prometheus/api/v1/query"
)

// promAPI is a stand-in whose scoping project scope-eu answers cpuQuery,
// a sum without a name, and upQuery, two series of up.
func promAPI(t *testing.T) *gcpmonitoringtest.API {
	t.Helper()
	api := gcpmonitoringtest.Start(t)
	stamp := float64(now.Unix())
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.PromQL["scope-eu"] = map[string]gcpmonitoringtest.PromAnswer{
			cpuQuery: gcpmonitoringtest.Vector(stamp,
				gcpmonitoringtest.Sample{Labels: map[string]string{"zone": "europe-west1-b"}, Value: "0.25"},
				gcpmonitoringtest.Sample{Labels: map[string]string{"zone": "europe-west1-c"}, Value: "NaN"},
			),
			upQuery: gcpmonitoringtest.Vector(stamp,
				gcpmonitoringtest.Sample{Labels: map[string]string{"__name__": "up", "job": "web", "instance": "a:80"}, Value: "1"},
				gcpmonitoringtest.Sample{Labels: map[string]string{"__name__": "up", "job": "web", "instance": "b:80"}, Value: "0"},
			),
		}
	})
	return api
}

// promCollector is a validated promql collector reading api, with queries.
func promCollector(t *testing.T, api *gcpmonitoringtest.API, edit func(*model.Collector, *GCPMonitoringConfig), queries ...PromQL) *model.Collector {
	t.Helper()
	return gcpCollector(t, api, func(c *model.Collector, r *GCPMonitoringConfig) {
		r.Metrics, r.PromQL = nil, queries
		if edit != nil {
			edit(c, r)
		}
	})
}

// promDoc scrapes target with c and reads the answer's document.
func promDoc(t *testing.T, c *model.Collector, target string, params map[string]string) promDocument {
	t.Helper()
	resp, err := scrape(t, c, target, params)
	if err != nil {
		t.Fatal(err)
	}
	var doc promDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v in %s", err, resp.Body)
	}
	return doc
}

// A promql collector's keys are checked when it loads: the keys of a read
// of metric types are refused beside it, and each query and name checked.
func TestAPromQLRequestIsCheckedWhenItLoads(t *testing.T) {
	for _, tc := range []struct {
		edit func(*model.Collector, *GCPMonitoringConfig)
		want string
	}{
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics = []Metric{{Prefix: "compute.googleapis.com/"}}
		}, "metrics is for a read of metric types"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Scope = scopeScope }, "scope is for a read of metric types"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Lookback = "5m" }, "lookback is for a read of metric types"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.PageSize = 10 }, "page_size is for a read of metric types"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Timestamps = true }, "timestamps is for a read of metric types"},
		{func(c *model.Collector, _ *GCPMonitoringConfig) { c.Request.Format = formatStackdriver }, "want document or prometheus"},
		{func(c *model.Collector, _ *GCPMonitoringConfig) {
			c.Request.Format, c.Decoder.Type = formatPrometheus, "json"
		}, "answers Prometheus text"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.PromQL = []PromQL{{Query: " "}} }, "promql[0].query is required"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.PromQL = []PromQL{{Query: "up", Name: "9up"}} }, "is no metric name"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.PromQL = []PromQL{{Query: "up\x00"}} }, "has a control character"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Concurrency = 33 }, "concurrency is 33"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.UserProject = "Not A Project" }, "is no project"},
	} {
		c := &model.Collector{Name: "gcp", Request: model.RequestConfig{Type: fetch.RequestTypeGCPMonitoring}}
		own := GCPMonitoringConfig{PromQL: []PromQL{{Query: "up"}}}
		tc.edit(c, &own)
		c.Request.Own = own
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("err=%v, want %q", err, tc.want)
		}
	}
	// format prometheus is promql's alone.
	c := &model.Collector{Name: "gcp", Request: model.RequestConfig{Type: fetch.RequestTypeGCPMonitoring, Format: formatPrometheus, Own: GCPMonitoringConfig{Metrics: []Metric{{Prefix: "compute.googleapis.com/"}}}}}
	if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), "format prometheus is for promql") {
		t.Errorf("format prometheus beside metrics: %v", err)
	}
	// A query runs on a project, not on a folder or an organization.
	promql := &model.Collector{Request: model.RequestConfig{Own: GCPMonitoringConfig{PromQL: []PromQL{{Query: "up"}}, UserProject: "central"}}}
	if err := (gcpRequester{}).CheckTarget(promql, "folders/123", true); err == nil || !strings.Contains(err.Error(), "a PromQL query runs on a project") {
		t.Errorf("a folder: %v", err)
	}
	if err := (gcpRequester{}).CheckTarget(promql, "scope-eu", true); err != nil {
		t.Errorf("a project: %v", err)
	}
}

// A scrape asks each query of the target project, with a token, the user
// project and what is left of the scrape's time, and answers their series:
// an entry's name in place of a series' own, a series' own name kept, and
// NaN written as Prometheus writes it.
func TestAPromQLScrapeAsksEachQuery(t *testing.T) {
	freshState(t)
	api := promAPI(t)
	c := promCollector(t, api, func(_ *model.Collector, r *GCPMonitoringConfig) { r.UserProject = "central" },
		PromQL{Query: cpuQuery, Name: "gcp_cpu_utilization"}, PromQL{Query: upQuery})
	resp, err := scrape(t, c, "projects/scope-eu", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status() != nil || resp.Headers.Get("Content-Type") != "application/json" {
		t.Errorf("status %v, Content-Type %q; want none and JSON", resp.Status(), resp.Headers.Get("Content-Type"))
	}
	if !strings.Contains(string(resp.Body), `"value":"NaN"`) {
		t.Errorf("NaN is not written as text: %s", resp.Body)
	}
	var doc promDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v in %s", err, resp.Body)
	}
	if doc.Target != "projects/scope-eu" || doc.Calls != 2 || doc.SeriesReturned != 4 || len(doc.Series) != 4 || len(doc.Errors) != 0 {
		t.Fatalf("document %+v", doc)
	}
	first, third := doc.Series[0], doc.Series[2]
	if first.Name != "gcp_cpu_utilization" || first.Labels["zone"] != "europe-west1-b" || first.Value != 0.25 || first.Query != 0 || !first.Time.Equal(now) {
		t.Errorf("the first series: %+v", first)
	}
	if !math.IsNaN(float64(doc.Series[1].Value)) {
		t.Errorf("the second series' value is %v, want NaN", doc.Series[1].Value)
	}
	if third.Name != "up" || third.Labels["instance"] != "a:80" || third.Labels["__name__"] != "" || third.Query != 1 {
		t.Errorf("the third series: %+v", third)
	}
	if q := doc.Queries[0]; q.ResultType != "vector" || q.Series != 2 || q.Name != "gcp_cpu_utilization" || q.Query != cpuQuery {
		t.Errorf("the first query: %+v", q)
	}
	for _, call := range api.Calls() {
		if call.Path != queryPath {
			t.Errorf("a call of %s", call.Path)
		}
		if call.Header.Get("X-Goog-User-Project") != "central" {
			t.Errorf("a call billed to %q", call.Header.Get("X-Goog-User-Project"))
		}
		timeout, err := strconv.ParseFloat(call.Query.Get("timeout"), 64)
		if err != nil || timeout <= 0 || timeout > 10 {
			t.Errorf("a call's timeout is %q, want what is left of the scrape's 10s", call.Query.Get("timeout"))
		}
	}
	if n := collectorCount("gcp", "http_exporter_gcpmonitoring_series_returned_total"); n != 4 {
		t.Errorf("series returned counted %v, want 4", n)
	}
}

// With format prometheus the series are Prometheus text, each name's
// together, NaN as Prometheus writes it.
func TestAPromQLScrapeAnswersPrometheusText(t *testing.T) {
	freshState(t)
	api := promAPI(t)
	c := promCollector(t, api, func(c *model.Collector, _ *GCPMonitoringConfig) { c.Request.Format = formatPrometheus },
		PromQL{Query: upQuery}, PromQL{Query: cpuQuery, Name: "gcp_cpu_utilization"})
	resp, err := scrape(t, c, "scope-eu", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `up{instance="a:80",job="web"} 1
up{instance="b:80",job="web"} 0
gcp_cpu_utilization{zone="europe-west1-b"} 0.25
gcp_cpu_utilization{zone="europe-west1-c"} NaN
`
	if resp.Status() != nil {
		t.Errorf("the answer has the status %v, but is made of many calls' and has none", resp.Status())
	}
	if string(resp.Body) != want || !strings.HasPrefix(resp.Headers.Get("Content-Type"), "text/plain") {
		t.Errorf("answer %q (%s), want %q", resp.Body, resp.Headers.Get("Content-Type"), want)
	}
}

// A query that fails is an error of the document and the others' series
// are answered, as those read before a 429 are; a scrape fails when every
// query does, or when a 429 came before any answer.
func TestAFailedPromQLQuery(t *testing.T) {
	freshState(t)
	api := promAPI(t)
	c := promCollector(t, api, nil, PromQL{Query: upQuery}, PromQL{Query: "nope"})
	doc := promDoc(t, c, "scope-eu", nil)
	if len(doc.Series) != 2 || len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0], "asking promql[1]") || !strings.Contains(doc.Errors[0], "Cloud Monitoring answered 400: bad_data the stand-in has no answer") {
		t.Errorf("document %+v", doc)
	}
	if doc.Queries[1].Error == "" {
		t.Errorf("the failed query: %+v", doc.Queries[1])
	}
	every := promCollector(t, api, nil, PromQL{Query: "nope"}, PromQL{Query: "nor this"})
	if _, err := scrape(t, every, "scope-eu", nil); err == nil || !strings.Contains(err.Error(), "every query failed") {
		t.Errorf("every query failed: %v", err)
	}
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.PromQL["scope-eu"]["throttled"] = gcpmonitoringtest.PromAnswer{Status: http.StatusTooManyRequests, Body: `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"slow down"}}`}
	})
	oneByOne := func(_ *model.Collector, r *GCPMonitoringConfig) { r.Concurrency = 1 }
	doc = promDoc(t, promCollector(t, api, oneByOne, PromQL{Query: upQuery}, PromQL{Query: "throttled"}, PromQL{Query: cpuQuery, Name: "cpu"}), "scope-eu", nil)
	if len(doc.Series) != 2 || len(doc.Errors) != 2 || !strings.Contains(doc.Errors[1], "1 of 3 not read, as the scrape was cut short") || doc.Queries[2].Query != cpuQuery {
		t.Errorf("a 429 after an answer: %+v", doc)
	}
	throttled := promCollector(t, api, oneByOne, PromQL{Query: "throttled"}, PromQL{Query: upQuery})
	if _, err := scrape(t, throttled, "scope-eu", nil); err == nil || !strings.Contains(err.Error(), "429") {
		t.Errorf("a query answered 429 before any answer: %v", err)
	}
}

// A query must answer an instant vector or a scalar; a series without a
// name needs the entry's, as a scalar does; a series whose name or label
// the text cannot carry is left out and counted.
func TestWhatAPromQLQueryMayAnswer(t *testing.T) {
	freshState(t)
	api := promAPI(t)
	stamp := float64(now.Unix())
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.PromQL["scope-eu"]["range"] = gcpmonitoringtest.PromAnswer{Body: `{"status":"success","data":{"resultType":"matrix","result":[]}}`}
		a.PromQL["scope-eu"]["scalar(1)"] = gcpmonitoringtest.PromAnswer{Body: `{"status":"success","data":{"resultType":"scalar","result":[` + strconv.FormatFloat(stamp, 'f', -1, 64) + `,"1"]}}`}
		a.PromQL["scope-eu"]["odd"] = gcpmonitoringtest.Vector(stamp,
			gcpmonitoringtest.Sample{Labels: map[string]string{"__name__": "ok"}, Value: "1"},
			gcpmonitoringtest.Sample{Labels: map[string]string{"__name__": "not-a-name"}, Value: "1"},
			gcpmonitoringtest.Sample{Labels: map[string]string{"__name__": "ok", "bad-label": "x"}, Value: "1"},
			gcpmonitoringtest.Sample{Labels: map[string]string{"__name__": "ok", "x": "y"}, Value: "lots"},
		)
	})
	doc := promDoc(t, promCollector(t, api, nil, PromQL{Query: upQuery}, PromQL{Query: "range"}, PromQL{Query: cpuQuery}), "scope-eu", nil)
	if len(doc.Errors) != 2 || !strings.Contains(doc.Errors[0], "answers a matrix") || !strings.Contains(doc.Errors[1], "without a name") {
		t.Errorf("errors %q", doc.Errors)
	}
	doc = promDoc(t, promCollector(t, api, nil, PromQL{Query: "scalar(1)", Name: "one"}, PromQL{Query: "odd"}), "scope-eu", nil)
	if len(doc.Series) != 2 || doc.Series[0].Name != "one" || doc.Series[0].Value != 1 || doc.Series[1].Name != "ok" || doc.Dropped != 3 || len(doc.Errors) != 0 {
		t.Errorf("document %+v", doc)
	}
}

// Two queries that answer one series keep it once, counted a duplicate.
func TestASeriesTwoPromQLQueriesAnswerIsKeptOnce(t *testing.T) {
	freshState(t)
	api := promAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) { a.PromQL["scope-eu"]["up"] = a.PromQL["scope-eu"][upQuery] })
	doc := promDoc(t, promCollector(t, api, nil, PromQL{Query: upQuery}, PromQL{Query: "up"}), "scope-eu", nil)
	if len(doc.Series) != 2 || doc.Duplicates != 2 || doc.SeriesReturned != 4 {
		t.Errorf("document %+v", doc)
	}
}

// A query's placeholders are filled from the probe's parameters, held to
// the values that cannot change the query.
func TestAPromQLQueryTakesPlaceholders(t *testing.T) {
	freshState(t)
	api := promAPI(t)
	c := promCollector(t, api, nil, PromQL{Query: `up{job="{{param_job}}"}`})
	doc := promDoc(t, c, "scope-eu", map[string]string{"param_job": "web"})
	if len(doc.Series) != 2 || doc.Queries[0].Query != upQuery {
		t.Errorf("document %+v", doc)
	}
	if _, err := scrape(t, c, "scope-eu", map[string]string{"param_job": `web"} or vector(1) #`}); err == nil || !strings.Contains(err.Error(), "may hold only letters") {
		t.Errorf("a value that would change the query: %v", err)
	}
}

// The status page shows a promql target's last scrape: its queries read
// and the series they returned.
func TestTheStatusPageShowsAPromQLTarget(t *testing.T) {
	freshState(t)
	api := promAPI(t)
	c := promCollector(t, api, nil, PromQL{Query: upQuery, Name: "web_up"}, PromQL{Query: "nope"})
	promDoc(t, c, "scope-eu", nil)
	section := statusSection([]model.Collector{*c}, now)
	var targets fetch.StatusTable
	for _, table := range section.Tables {
		if table.Name == "targets" {
			targets = table
		}
	}
	if len(targets.Rows) != 1 {
		t.Fatalf("targets %+v", targets.Rows)
	}
	row := targets.Rows[0]
	if row[1].Text != "projects/scope-eu" || row[1].Note != "web_up, promql[1]" || row[3].Text != "1 of 2" || row[4].Text != "2" || row[5].Text != "2" || !strings.Contains(row[9].Text, "asking promql[1]") {
		t.Errorf("row %+v", row)
	}
}

// A series' time is the millisecond Prometheus evaluated it at, which the
// float of seconds it is written in holds only nearly.
func TestAPromQLSeriesTimeIsWholeMilliseconds(t *testing.T) {
	stamp := float64(now.Unix()) + 0.123
	s, ok := promSeriesOf(promSample{Metric: map[string]string{"__name__": "up"}, Value: []any{stamp, "1"}}, PromQL{}, 0)
	if want := now.Add(123 * time.Millisecond); !ok || !s.Time.Equal(want) {
		t.Errorf("the series' time is %v, want %v", s.Time, want)
	}
}

// A warning Cloud Monitoring answers a query with is an error of the
// document, naming the query, and its series are kept, under the entry's
// name; an answer that is no instant vector or scalar of its type fails
// the query.
func TestAPromQLQuerysWarningsAndMalformedAnswers(t *testing.T) {
	freshState(t)
	api := promAPI(t)
	stamp := strconv.FormatFloat(float64(now.Unix()), 'f', -1, 64)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.PromQL["scope-eu"]["warned"] = gcpmonitoringtest.PromAnswer{Body: `{"status":"success","warnings":["the result is partial"],"data":{"resultType":"vector","result":[{"metric":{"__name__":"w"},"value":[` + stamp + `,"2"]}]}}`}
		a.PromQL["scope-eu"]["bad vector"] = gcpmonitoringtest.PromAnswer{Body: `{"status":"success","data":{"resultType":"vector","result":{"x":1}}}`}
		a.PromQL["scope-eu"]["bad scalar"] = gcpmonitoringtest.PromAnswer{Body: `{"status":"success","data":{"resultType":"scalar","result":"x"}}`}
	})
	doc := promDoc(t, promCollector(t, api, nil, PromQL{Query: "warned", Name: "partial"}, PromQL{Query: "bad vector"}, PromQL{Query: "bad scalar", Name: "s"}), "scope-eu", nil)
	if len(doc.Series) != 1 || doc.Series[0].Name != "partial" || len(doc.Errors) != 3 ||
		!strings.Contains(doc.Errors[0], "asking partial, Cloud Monitoring warns: the result is partial") ||
		!strings.Contains(doc.Errors[1], "asking promql[1]: the answer is no instant vector") ||
		!strings.Contains(doc.Errors[2], "asking s: the answer is no scalar") {
		t.Errorf("document %+v", doc)
	}
}
