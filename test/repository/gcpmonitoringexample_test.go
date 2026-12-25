//go:build request_type_gcpmonitoring

package repository

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/exporter"
	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// examples/gcpmonitoring reads a regional scoping project, in a build with
// the type: every type under the prefix a target names, of every project
// the scope monitors, in stackdriver_exporter's names; and load balancers'
// requests a second, aligned as a rate and summed in Cloud Monitoring, a
// series for each project, rule and response class, as Google answers an
// aligned read: a GAUGE of doubles. Its static targets load against its
// collectors.
func TestTheGCPMonitoringExampleReadsARegion(t *testing.T) {
	api := gcpmonitoringtest.Start(t)
	end := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339) // within the 5m read
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Scopes["eu-monitoring"] = []string{"prod-a", "prod-b"}
		a.Descriptors["prod-a"] = []gcpmonitoringtest.Descriptor{
			{Type: "compute.googleapis.com/instance/cpu/utilization", Kind: "GAUGE", ValueType: "DOUBLE", Unit: "10^2.%", Description: "CPU utilization.", Active: true},
			{Type: "loadbalancing.googleapis.com/https/request_count", Kind: "DELTA", ValueType: "INT64", Unit: "1", Active: true},
		}
		lb := func(project string, rate float64) gcpmonitoringtest.Series {
			return gcpmonitoringtest.Series{Project: project, JSON: map[string]any{
				"metric":     map[string]any{"type": "loadbalancing.googleapis.com/https/request_count", "labels": map[string]any{"response_code_class": "200"}},
				"resource":   map[string]any{"type": "https_lb_rule", "labels": map[string]any{"forwarding_rule_name": "prod-web"}},
				"metricKind": "GAUGE", "valueType": "DOUBLE",
				"points": []any{map[string]any{"interval": map[string]any{"endTime": end}, "value": map[string]any{"doubleValue": rate}}},
			}}
		}
		a.Series = []gcpmonitoringtest.Series{
			gcpmonitoringtest.Gauge("prod-a", "compute.googleapis.com/instance/cpu/utilization", "gce_instance", map[string]string{"instance_name": "web-1"}, 0.25, end),
			gcpmonitoringtest.Gauge("prod-b", "compute.googleapis.com/instance/cpu/utilization", "gce_instance", map[string]string{"instance_name": "db-1"}, 0.5, end),
			lb("prod-a", 2), lb("prod-b", 0.5),
		}
	})
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	raw, err := os.ReadFile("examples/gcpmonitoring/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The stand-in in place of Google's API.
	written := strings.ReplaceAll(string(raw), "      type: gcpmonitoring\n", "      type: gcpmonitoring\n      api_url: "+api.URL+"\n")
	if err := os.WriteFile(path, []byte(written), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := config.LoadStaticTargets("examples/gcpmonitoring/static-targets.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := config.ValidateStaticTargets(targets); err != nil {
		t.Fatal(err)
	}
	if err := config.ValidateStaticTargetsAgainst(targets, cfg); err != nil {
		t.Fatal(err)
	}
	exp := exporter.NewServer(config.NewManager(cfg, path, testutil.QuietLogger(t)), "python3", testutil.QuietLogger(t))
	probe := func(query string) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		exp.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/probe?"+query, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, recorder.Code, recorder.Body)
		}
		return recorder.Body.String()
	}
	body := probe("collector=gcp_regional&target=projects/eu-monitoring&param_prefix=compute.googleapis.com/instance/")
	for _, want := range []string{
		`stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization{instance_name="web-1",project_id="prod-a",unit="10^2.%",zone="europe-west1-b"} 0.25`,
		`stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization{instance_name="db-1",project_id="prod-b",unit="10^2.%",zone="europe-west1-b"} 0.5`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("no %q in\n%s", want, body)
		}
	}
	body = probe("collector=gcp_lb_requests&target=projects/eu-monitoring")
	for _, want := range []string{
		`gcp_https_lb_requests_per_second{code_class="200",forwarding_rule="prod-web",project="prod-a"} 2`,
		`gcp_https_lb_requests_per_second{code_class="200",forwarding_rule="prod-web",project="prod-b"} 0.5`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("no %q in\n%s", want, body)
		}
	}
	// The shards of a scope together return each series once, and one that no
	// type falls to answers with none.
	const shards = 8
	var all strings.Builder
	empty := 0
	for i := range shards {
		part := probe(fmt.Sprintf("collector=gcp_scope&target=projects/eu-monitoring/shards/%dof%d", i+1, shards))
		if !strings.Contains(part, "stackdriver_") {
			empty++
		}
		all.WriteString(part)
	}
	for _, instance := range []string{"web-1", "db-1"} {
		if n := strings.Count(all.String(), `instance_name="`+instance+`"`); n != 1 {
			t.Errorf("%s is in %d shards' answers, want 1", instance, n)
		}
	}
	if empty != shards-1 {
		t.Errorf("%d of %d shards returned nothing, want all but one", empty, shards)
	}
	for _, call := range api.Calls() {
		if strings.HasSuffix(call.Path, "/timeSeries") && strings.Contains(call.Query.Get("filter"), "request_count") && (call.Query.Get("aggregation.crossSeriesReducer") != "REDUCE_SUM" || call.Query.Get("aggregation.perSeriesAligner") != "ALIGN_RATE") {
			t.Errorf("the load balancers were read without their reducer: %v", call.Query)
		}
	}
}
