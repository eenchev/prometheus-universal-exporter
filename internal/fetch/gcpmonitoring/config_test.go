package gcpmonitoring

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// A collector's keys are checked when it loads, each mistake named.
func TestARequestIsCheckedWhenItLoads(t *testing.T) {
	for _, tc := range []struct {
		edit func(*model.Collector, *GCPMonitoringConfig)
		want string
	}{
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Metrics = nil }, "metrics is required"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Metrics = []Metric{{}} }, "needs one of prefix"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Metrics = []Metric{{Type: "nope"}} }, "is no metric type"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics = []Metric{{Type: "compute.googleapis.com/../x"}}
		}, "is no metric type"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Metrics = []Metric{{Prefix: "../"}} }, "no start of a metric type"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Scope = "all" }, "scope is \"all\""},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.APIURL = "https://u:p@monitoring.example" }, "without credentials, query or fragment"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.UserProject = "Not A Project" }, "is no project"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Lookback = "-1s" }, "want a duration above zero"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.IngestDelay = "soon" }, "ingest_delay is \"soon\""},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.MetadataLabels = []string{"zone"} }, "is no label of a series' metadata"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.Timestamps = true }, "timestamps is for format stackdriver_exporter"},
		{func(c *model.Collector, r *GCPMonitoringConfig) {
			c.Request.Format, c.Decoder.Type = formatStackdriver, "json"
		}, "answers Prometheus text"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics[0].Aggregation = &Aggregation{Reducer: "REDUCE_SUM"}
		}, "aggregation needs an aligner"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics[0].Aggregation = &Aggregation{Aligner: "ALIGN_NONE", Reducer: "REDUCE_SUM"}
		}, "needs an aligner other than ALIGN_NONE"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics[0].Aggregation = &Aggregation{Aligner: "ALIGN_MEAN", AlignmentPeriod: model.Duration(10 * time.Minute)}
		}, "longer than request.lookback"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics[0].Aggregation = &Aggregation{Aligner: "ALIGN_MEAN", AlignmentPeriod: model.Duration(time.Minute), GroupBy: []string{"zone"}}
		}, "group_by needs a reducer"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics[0].Aggregation = &Aggregation{Aligner: "ALIGN_MEAN", AlignmentPeriod: model.Duration(30 * time.Second)}
		}, "shorter than 1m0s"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) { r.MetadataLabels = []string{"system.machine_type"} }, "add metadata.system_labels.machine_type to the aggregation.group_by"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics = append(r.Metrics, Metric{Type: "compute.googleapis.com/instance/uptime"})
		}, "metrics[1] reads nothing: metrics[0], compute.googleapis.com/, reads its types already"},
		{func(_ *model.Collector, r *GCPMonitoringConfig) {
			r.Metrics = []Metric{{Type: "a.googleapis.com/b", Filter: `resource.labels.zone = "a"`}, {Type: "a.googleapis.com/b", Filter: `resource.labels.zone = "b"`}}
		}, "metrics[1] reads nothing"},
	} {
		c := &model.Collector{Name: "gcp", Request: model.RequestConfig{Type: fetch.RequestTypeGCPMonitoring}}
		own := GCPMonitoringConfig{Metrics: []Metric{{Prefix: "compute.googleapis.com/"}}}
		tc.edit(c, &own)
		c.Request.Own = own
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("err=%v, want %q", err, tc.want)
		}
	}
}

// An entry that reads less than one before it could is not refused: the
// narrower first, a type whose name goes on from another's, one a
// placeholder fills, and a recording rule's type, whose name has colons.
func TestEntriesThatEachReadAreTaken(t *testing.T) {
	for _, metrics := range [][]Metric{
		{{Type: "compute.googleapis.com/instance/uptime"}, {Prefix: "compute.googleapis.com/"}},
		{{Type: "compute.googleapis.com/instance/uptime"}, {Type: "compute.googleapis.com/instance/uptime_total"}},
		{{Prefix: "compute.googleapis.com/"}, {Prefix: "{{param_prefix}}"}},
		{{Type: "prometheus.googleapis.com/job:up:sum/gauge"}},
	} {
		c := &model.Collector{Name: "gcp", Request: model.RequestConfig{Type: fetch.RequestTypeGCPMonitoring, Own: GCPMonitoringConfig{Metrics: metrics}}}
		if err := fetch.ValidateRequest(c); err != nil {
			t.Errorf("%v: %v", metrics, err)
		}
	}
}

// A target is a project, by its name or its ID alone, a folder or an
// organization; scope own reads a project alone, and a folder or an
// organization needs user_project, whose types are listed.
func TestATargetIsAProjectFolderOrOrganization(t *testing.T) {
	own := &model.Collector{Request: model.RequestConfig{Own: GCPMonitoringConfig{Scope: scopeOwn}}}
	scope := &model.Collector{Request: model.RequestConfig{Own: GCPMonitoringConfig{Scope: scopeScope, UserProject: "central"}}}
	if err := (gcpRequester{}).CheckTarget(&model.Collector{Request: model.RequestConfig{Own: GCPMonitoringConfig{Scope: scopeScope}}}, "folders/123", true); err == nil || !strings.Contains(err.Error(), "user_project") {
		t.Errorf("a folder without user_project: %v", err)
	}
	for target, ok := range map[string]bool{"projects/prod-a": true, "prod-a": true, "123456789": true, "example.com:legacy-1": true, "folders/123": false, "Prod": false, "projects/a b": false} {
		if err := (gcpRequester{}).CheckTarget(own, target, true); (err == nil) != ok {
			t.Errorf("%s: %v", target, err)
		}
	}
	for _, target := range []string{"folders/123", "organizations/456"} {
		if err := (gcpRequester{}).CheckTarget(scope, target, true); err != nil {
			t.Errorf("%s: %v", target, err)
		}
	}
}

// A collector whose retry sets no key sends a call answered 429 or 503
// again, twice, after what Retry-After asks; one that sets its own keeps it.
func TestAGCPMonitoringCollectorRetriesUnlessItSaysOtherwise(t *testing.T) {
	c := &model.Collector{Name: "gcp", Request: model.RequestConfig{Type: fetch.RequestTypeGCPMonitoring, Own: GCPMonitoringConfig{Metrics: []Metric{{Prefix: "compute.googleapis.com/"}}}}}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Request.Retry, defaultRetry) {
		t.Errorf("retry %+v, want %+v", c.Request.Retry, defaultRetry)
	}
	own := &model.Collector{Name: "gcp", Request: model.RequestConfig{Type: fetch.RequestTypeGCPMonitoring, Retry: model.RetryConfig{Attempts: 1}, Own: GCPMonitoringConfig{Metrics: []Metric{{Prefix: "compute.googleapis.com/"}}}}}
	if err := fetch.ValidateRequest(own); err != nil {
		t.Fatal(err)
	}
	if own.Request.Retry.Attempts != 1 || own.Request.Retry.RetryAfter {
		t.Errorf("retry %+v, want the collector's own", own.Request.Retry)
	}
}

// A collector that writes retry: {}, with no key, has no retry: what it
// wrote is told from a collector that writes none.
func TestAGCPMonitoringCollectorWritingAnEmptyRetryHasNone(t *testing.T) {
	for _, c := range []struct {
		request string
		want    model.RetryConfig
	}{
		{"{type: gcpmonitoring, metrics: [{prefix: compute.googleapis.com/}]}", defaultRetry},
		{"{type: gcpmonitoring, retry: {}, metrics: [{prefix: compute.googleapis.com/}]}", model.RetryConfig{Set: true}},
	} {
		var col model.Collector
		if err := yaml.Unmarshal([]byte("name: gcp\nrequest: "+c.request+"\n"), &col); err != nil {
			t.Fatalf("%s: %v", c.request, err)
		}
		if err := fetch.ValidateRequest(&col); err != nil {
			t.Fatalf("%s: %v", c.request, err)
		}
		if !reflect.DeepEqual(col.Request.Retry, c.want) {
			t.Errorf("%s: retry %+v, want %+v", c.request, col.Request.Retry, c.want)
		}
	}
}
