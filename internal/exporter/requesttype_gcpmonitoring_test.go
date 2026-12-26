//go:build request_type_gcpmonitoring

package exporter

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
)

// A gcpmonitoring collector's probe gives the series its jq rules read from
// the document of the series Cloud Monitoring answered, the prefix chosen
// by a probe parameter and a label filled from another; the verbose
// self-metrics label the scrape with the project and READ, and count the
// calls and the series returned; one of format stackdriver_exporter passes
// stackdriver_exporter's names on through a prometheus transform; and a
// python transform reads the document as data.
func TestAGCPMonitoringCollectorProbe(t *testing.T) {
	api := gcpmonitoringtest.Start(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Descriptors["prod-a"] = []gcpmonitoringtest.Descriptor{{Type: "compute.googleapis.com/instance/cpu/utilization", Kind: "GAUGE", ValueType: "DOUBLE", Unit: "10^2.%", Description: "CPU utilization.", Active: true}}
		a.Series = []gcpmonitoringtest.Series{gcpmonitoringtest.Gauge("prod-a", "compute.googleapis.com/instance/cpu/utilization", "gce_instance", map[string]string{"instance_name": "web-1"}, 0.25, time.Now().Add(-2*time.Minute).UTC().Format(time.RFC3339))}
	})
	server := labelServer(t, `web:
  self_metrics:
    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}
collectors:
  - name: gcp
    request:
      type: gcpmonitoring
      api_url: `+api.URL+`
      metrics:
        - prefix: "{{param_prefix}}"
    transform:
      type: jq
    metrics:
      - name: gcp_cpu_utilization
        items: .series[]
        expression: .value
        labels:
          - name: project
            expression: .project_id
          - name: region
            value: "{{param_region}}"
  - name: stackdriver
    request:
      type: gcpmonitoring
      api_url: `+api.URL+`
      format: stackdriver_exporter
      metrics:
        - prefix: compute.googleapis.com/
    transform:
      type: prometheus
  - name: python
    request:
      type: gcpmonitoring
      api_url: `+api.URL+`
      metrics:
        - prefix: compute.googleapis.com/
    transform:
      type: python
      script: |
        metric(name="gcp_series", type="gauge", value=len(data["series"]))
    metrics: []
`)
	checkTypeProbe(t, server, typeProbe{
		query:     "/probe?collector=gcp&target=projects/prod-a&param_prefix=compute.googleapis.com/&param_region=eu",
		series:    `gcp_cpu_utilization{project="prod-a",region="eu"} 0.25`,
		refused:   "/probe?collector=gcp&target=Not%20A%20Project&param_prefix=x&param_region=eu",
		refusedAs: "a target that is no project",
		scrape:    `http_exporter_scrapes_total{collector="gcp",http_method="READ",url="projects/prod-a"} 1`,
	})
	metrics := probeOnce(t, server, "/self-metrics", nil).Body.String()
	for _, line := range []string{`http_exporter_gcpmonitoring_calls_total{collector="gcp"} 2`, `http_exporter_gcpmonitoring_series_returned_total{collector="gcp"} 1`} {
		if !strings.Contains(metrics, line+"\n") {
			t.Errorf("no %s", line)
		}
	}
	if recorder := probeOnce(t, server, "/probe?collector=stackdriver&target=prod-a", nil); recorder.Code != http.StatusOK || strings.Join(seriesLines(recorder.Body.String()), "\n") != `stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization{instance_name="web-1",project_id="prod-a",unit="10^2.%",zone="europe-west1-b"} 0.25` {
		t.Errorf("stackdriver_exporter: %d\n%s", recorder.Code, recorder.Body)
	}
	checkPythonProbe(t, server, "/probe?collector=python&target=prod-a", `gcp_series 1`)
}

// A promql collector's probe gives its queries' series: as Prometheus
// text through a prometheus transform, and as a document through jq rules,
// the query chosen by a probe parameter.
func TestAGCPMonitoringPromQLProbe(t *testing.T) {
	api := gcpmonitoringtest.Start(t)
	stamp := float64(time.Now().Unix())
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.PromQL["scope-eu"] = map[string]gcpmonitoringtest.PromAnswer{
			`up{job="web"}`: gcpmonitoringtest.Vector(stamp, gcpmonitoringtest.Sample{Labels: map[string]string{"__name__": "up", "job": "web", "project_id": "prod-a"}, Value: "1"}),
			"sum(compute_googleapis_com:instance_cpu_utilization)": gcpmonitoringtest.Vector(stamp, gcpmonitoringtest.Sample{Labels: map[string]string{}, Value: "0.5"}),
		}
	})
	server := labelServer(t, `collectors:
  - name: promql
    request:
      type: gcpmonitoring
      api_url: `+api.URL+`
      format: prometheus
      promql:
        - query: up{job="{{param_job}}"}
        - query: sum(compute_googleapis_com:instance_cpu_utilization)
          name: gcp_cpu_utilization_sum
    transform:
      type: prometheus
  - name: promql_document
    request:
      type: gcpmonitoring
      api_url: `+api.URL+`
      promql:
        - query: sum(compute_googleapis_com:instance_cpu_utilization)
    transform:
      type: jq
    metrics:
      - name: gcp_queries
        expression: .queries | length
`)
	recorder := probeOnce(t, server, "/probe?collector=promql&target=projects/scope-eu&param_job=web", nil)
	want := "gcp_cpu_utilization_sum 0.5\n" + `up{job="web",project_id="prod-a"} 1`
	if got := strings.Join(seriesLines(recorder.Body.String()), "\n"); recorder.Code != http.StatusOK || got != want {
		t.Errorf("promql: %d\n%s\nwant\n%s", recorder.Code, recorder.Body, want)
	}
	if recorder := probeOnce(t, server, "/probe?collector=promql_document&target=scope-eu", nil); recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "without a name") {
		t.Errorf("a query whose series have no name: %d\n%s", recorder.Code, recorder.Body)
	}
	if recorder := probeOnce(t, server, "/probe?collector=promql&target=folders/123&param_job=web", nil); recorder.Code != http.StatusBadRequest {
		t.Errorf("a folder: %d\n%s", recorder.Code, recorder.Body)
	}
}

// The status page has a GCP Cloud Monitoring section with a gcpmonitoring
// collector: its projects billed, its targets' last scrapes and its
// listings, as HTML and as JSON.
func TestCloudMonitoringHasAPageUnderHelp(t *testing.T) {
	api := gcpmonitoringtest.Start(t)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Descriptors["prod-a"] = []gcpmonitoringtest.Descriptor{{Type: "compute.googleapis.com/instance/cpu/utilization", Kind: "GAUGE", ValueType: "DOUBLE", Active: true}}
		a.Series = []gcpmonitoringtest.Series{gcpmonitoringtest.Gauge("prod-a", "compute.googleapis.com/instance/cpu/utilization", "gce_instance", nil, 0.25, time.Now().Add(-2*time.Minute).UTC().Format(time.RFC3339))}
	})
	server := labelServer(t, `collectors:
  - name: status_gcp
    request:
      type: gcpmonitoring
      api_url: `+api.URL+`
      metrics:
        - prefix: compute.googleapis.com/
    transform:
      type: jq
    metrics:
      - name: v
        items: .series[]
        expression: .value
`)
	if recorder := probeOnce(t, server, "/probe?collector=status_gcp&target=prod-a", nil); recorder.Code != http.StatusOK {
		t.Fatalf("%d %s", recorder.Code, recorder.Body)
	}
	page := strings.ReplaceAll(probeOnce(t, server, "/static-targets/status?view=gcpmonitoring", nil).Body.String(), "<wbr>", "")
	for _, want := range []string{"<h1>GCP Cloud Monitoring</h1>\n<p data-help>", `<a href="../static-targets/status?view=gcpmonitoring" aria-current="page">GCP Cloud Monitoring</a>`, `aria-controls="gcpmonitoring-panel-3" aria-selected="false">Calls and limits</button>`, `<section class="card typed" id="gcpmonitoring"`, `<h2 id="gcpmonitoring-projects-title">Billing</h2>
<p data-help="gcpmonitoring-projects-title">`, `<table class="typed" id="gcpmonitoring-projects"`, `data-label="Project billed"><span class="v">projects/prod-a</span></td>`, `<table class="typed" id="gcpmonitoring-listings"`, `class="wide"><span class="v">compute.googleapis.com/<br><span class="muted">active only</span></span></td>`} {
		if !strings.Contains(page, want) {
			t.Errorf("no %s in the page", want)
		}
	}
	if body := probeOnce(t, server, "/static-targets/status?format=json", nil).Body.String(); !strings.Contains(body, `"type_sections":[{"type":"gcpmonitoring","id":"gcpmonitoring","title":"GCP Cloud Monitoring"`) {
		t.Errorf("no section in the JSON: %.400s", body)
	}
}
