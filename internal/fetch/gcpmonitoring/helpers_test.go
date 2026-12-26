package gcpmonitoring

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// now is the time the tests' scrapes are at.
var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// at is now minus ago, as the API writes a time.
func at(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }

// freshState forgets what the package keeps between scrapes and sets its
// clocks to now, until the test ends.
func freshState(t *testing.T) {
	t.Helper()
	reset := func() {
		listings.mu.Lock()
		listings.kept, listings.locks = map[listingKey]*listing{}, map[listingKey]chan struct{}{}
		listings.mu.Unlock()
		keepAccounts(func(string) bool { return false })
		fetch.ForgetSharedGCPTokens(fetch.GCPMonitoringReadScope, func(string) bool { return false })
		status.mu.Lock()
		status.targets, status.statics, status.types = map[targetKey]*targetStatus{}, nil, 0
		status.mu.Unlock()
	}
	reset()
	scrapeNow.Set(func() time.Time { return now })
	listingsNow.Set(func() time.Time { return now })
	t.Cleanup(func() {
		reset()
		scrapeNow.Set(time.Now)
		listingsNow.Set(time.Now)
	})
}

// gcpCollector is a validated collector reading api, edited by edit first.
func gcpCollector(t *testing.T, api *gcpmonitoringtest.API, edit func(*model.Collector, *GCPMonitoringConfig)) *model.Collector {
	t.Helper()
	// With retry: {}, so a refused call is not sent again.
	c := &model.Collector{Name: "gcp", Request: model.RequestConfig{Type: fetch.RequestTypeGCPMonitoring, Retry: model.RetryConfig{Set: true}}}
	own := GCPMonitoringConfig{APIURL: api.URL, Metrics: []Metric{{Prefix: "compute.googleapis.com/"}}}
	if edit != nil {
		edit(c, &own)
	}
	c.Request.Own = own
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// scrape scrapes target with c, with params as its probe parameters.
func scrape(t *testing.T, c *model.Collector, target string, params map[string]string) (*fetch.HTTPResponse, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{Params: params}, nil)
}

// scrapeDoc scrapes and reads the answer's document.
func scrapeDoc(t *testing.T, c *model.Collector, target string, params map[string]string) document {
	t.Helper()
	resp, err := scrape(t, c, target, params)
	if err != nil {
		t.Fatal(err)
	}
	var doc document
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v in %s", err, resp.Body)
	}
	return doc
}

// computeAPI is a stand-in with three compute types in project prod-a, one
// of them without recent data, and a series of each type that has.
func computeAPI(t *testing.T) *gcpmonitoringtest.API {
	t.Helper()
	api := gcpmonitoringtest.Start(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Descriptors["prod-a"] = []gcpmonitoringtest.Descriptor{
			{Type: "compute.googleapis.com/instance/cpu/utilization", Kind: "GAUGE", ValueType: "DOUBLE", Unit: "10^2.%", Description: "CPU utilization.", IngestDelay: "240s", Active: true},
			{Type: "compute.googleapis.com/instance/disk/read_ops_count", Kind: "DELTA", ValueType: "INT64", Unit: "1", Active: true},
			{Type: "compute.googleapis.com/instance/uptime", Kind: "GAUGE", ValueType: "DOUBLE", Unit: "s", Active: false},
		}
		a.Series = []gcpmonitoringtest.Series{
			gcpmonitoringtest.Gauge("prod-a", "compute.googleapis.com/instance/cpu/utilization", "gce_instance", map[string]string{"instance_name": "web-1"}, 0.25, at(5*time.Minute)),
		}
	})
	return api
}

// deltaSeries is a DELTA INT64 series with points of values at the ends
// given, newest first.
func deltaSeries(values []int, ends []string) gcpmonitoringtest.Series {
	points := make([]any, len(values))
	for i, v := range values {
		points[i] = map[string]any{"interval": map[string]any{"endTime": ends[i]}, "value": map[string]any{"int64Value": strconv.Itoa(v)}}
	}
	return gcpmonitoringtest.Series{Project: "prod-a", JSON: map[string]any{
		"metric": map[string]any{"type": "compute.googleapis.com/instance/disk/read_ops_count"}, "resource": map[string]any{"type": "gce_instance"},
		"metricKind": "DELTA", "valueType": "INT64", "points": points,
	}}
}

// distributionAPI is a stand-in with a DISTRIBUTION gauge of linear
// buckets: 1 below 0, 2 in [0,10), 3 in [10,20), 4 at or above 20.
func distributionAPI(t *testing.T) *gcpmonitoringtest.API {
	t.Helper()
	api := computeAPI(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Descriptors["prod-a"] = []gcpmonitoringtest.Descriptor{{Type: "loadbalancing.googleapis.com/https/total_latencies", Kind: "GAUGE", ValueType: "DISTRIBUTION", Unit: "ms", Description: "Latency.", Active: true}}
		a.Series = []gcpmonitoringtest.Series{{Project: "prod-a", JSON: map[string]any{
			"metric": map[string]any{"type": "loadbalancing.googleapis.com/https/total_latencies"}, "resource": map[string]any{"type": "https_lb_rule"},
			"metricKind": "GAUGE", "valueType": "DISTRIBUTION",
			"points": []any{map[string]any{"interval": map[string]any{"endTime": at(5 * time.Minute)}, "value": map[string]any{"distributionValue": map[string]any{
				"count": "10", "mean": 12.5,
				"bucketOptions": map[string]any{"linearBuckets": map[string]any{"numFiniteBuckets": 2, "width": 10, "offset": 0}},
				"bucketCounts":  []any{"1", "2", "3", "4"},
			}}}},
		}}}
	})
	return api
}

func itoaMillis(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }
