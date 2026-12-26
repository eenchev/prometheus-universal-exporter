//go:build request_type_gcpmonitoring && (!select_request_types || request_type_http)

package exporter

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/gcpmonitoringtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

const (
	partialCPU  = "compute.googleapis.com/instance/cpu/utilization"
	partialDisk = "compute.googleapis.com/instance/disk/read_ops_count"
)

// partialServer is an exporter with one gcpmonitoring static target, eu, of
// two metric types, one of which the stand-in refuses, and its log.
func partialServer(t *testing.T) (*Server, *gcpmonitoringtest.API, *bytes.Buffer) {
	t.Helper()
	api := gcpmonitoringtest.Start(t)
	at := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	api.Edit(func(a *gcpmonitoringtest.API) {
		a.Descriptors["prod-a"] = []gcpmonitoringtest.Descriptor{
			{Type: partialCPU, Kind: "GAUGE", ValueType: "DOUBLE", Active: true},
			{Type: partialDisk, Kind: "GAUGE", ValueType: "DOUBLE", Active: true},
		}
		a.Series = []gcpmonitoringtest.Series{
			gcpmonitoringtest.Gauge("prod-a", partialCPU, "gce_instance", nil, 0.25, at),
			gcpmonitoringtest.Gauge("prod-a", partialDisk, "gce_instance", nil, 7, at),
		}
		a.RefuseRead[partialDisk] = http.StatusForbidden
	})
	cfg, err := config.Load(testutil.WriteIn(t, t.TempDir(), "config.yaml", `collectors:
  - name: partial_gcp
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
        labels:
          - name: type
            expression: .type
`))
	if err != nil {
		t.Fatal(err)
	}
	file := &model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{{Name: "eu", Collector: "partial_gcp", Target: "prod-a"}}}
	if err := config.ValidateStaticTargets(file); err != nil {
		t.Fatal(err)
	}
	manager := config.NewManager(cfg, "", testutil.QuietLogger(t))
	manager.SetTargets("", file)
	var logs bytes.Buffer
	server := NewServer(manager, "python3", slog.New(slog.NewTextHandler(&logs, nil)))
	server.SetDebug(DebugFull)
	// A process has one configuration in force; the request type still
	// follows that of the test before.
	fetch.FollowConfiguration(cfg.Collectors, file.Targets)
	return server, api, &logs
}

// A scrape that read only a part is up, and says so in a gauge of its own, in
// one line of the log until it reads everything again, and to the allocator.
func TestAPartialScrapeIsMeasuredAndLogged(t *testing.T) {
	server, api, logs := partialServer(t)
	if got := server.StaticResults(); got.Counts[allocapi.ResultNotScraped] != 1 || len(got.Targets) != 1 || got.Targets[0].Name != "eu" {
		t.Errorf("before the first scrape the results are %+v", got)
	}
	series := `{collector="partial_gcp",static_target="eu",target="projects/prod-a"} `
	scrape := func(partial string) {
		t.Helper()
		server.scrapeStaticTargets(context.Background(), 0)
		requireContains(t, getPath(server, http.MethodGet, "/static-targets").Body.String(), "http_exporter_target_up"+series+"1\n", "http_exporter_target_partial"+series+partial+"\n")
	}
	scrape("1")
	scrape("1")
	if n := strings.Count(logs.String(), "only a part was read"); n != 1 || !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "1 of 2 read") {
		t.Errorf("%d lines of the partial scrapes, want one:\n%s", n, logs)
	}
	got := server.StaticResults()
	if got.Counts[allocapi.ResultPartial] != 1 || len(got.Targets) != 1 || got.Targets[0].Result != allocapi.ResultPartial || !strings.Contains(got.Targets[0].Error, "403") || got.Targets[0].At == "" {
		t.Errorf("the results are %+v", got)
	}
	api.Edit(func(a *gcpmonitoringtest.API) { a.RefuseRead = map[string]int{} })
	scrape("0")
	if n := strings.Count(logs.String(), "everything is read again"); n != 1 {
		t.Errorf("%d lines of the recovery, want one:\n%s", n, logs)
	}
	if got := server.StaticResults(); got.Counts[allocapi.ResultSuccess] != 1 || len(got.Targets) != 0 {
		t.Errorf("the results are %+v once all is read", got)
	}
}

// The Cloud Monitoring page has each metric type of a target's last scrape in
// a table that filters and sorts.
func TestTheStatusPageHasTheMetricTypes(t *testing.T) {
	server, _, _ := partialServer(t)
	server.scrapeStaticTargets(context.Background(), 0)
	page := getPage(t, server, "/static-targets/status?view=gcpmonitoring")
	requireContains(t, page, `<table class="typed" id="gcpmonitoring-types" data-sortable="metric types"`, `<input id="gcpmonitoring-types-filter" type="search"`,
		`<th role="columnheader" data-sort="text">Metric type or query</th>`, `<th role="columnheader" data-sort="num">Series</th>`, `data-label="Series" data-value="1"><span class="v">1</span></td>`)
	_, table, _ := strings.Cut(page, `id="gcpmonitoring-types"`)
	if refused, read := strings.Index(table, partialDisk), strings.Index(table, partialCPU); refused < 0 || read < refused {
		t.Errorf("the type refused is at %d and the one read at %d, want it first", refused, read)
	}
}

// A debug run of one metric type reads it alone, whether of a target or of a
// static target, and is refused of a collector whose scrape has no parts.
func TestADebugRunOfOneMetricType(t *testing.T) {
	server, _, logs := partialServer(t)
	post := func(run map[string]any) (int, debugAnswer) {
		body, _ := json.Marshal(run)
		request := httptest.NewRequest(http.MethodPost, "/debug/run", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Debug-Run", "run")
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		var answer debugAnswer
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return recorder.Code, answer
	}
	for name, run := range map[string]map[string]any{
		"target":        {"configured": "partial_gcp", "target": "prod-a", "only": partialCPU},
		"static target": {"configured": "partial_gcp", "static_target": "eu", "only": " " + partialCPU + " "},
	} {
		code, answer := post(run)
		if code != http.StatusOK || !answer.OK || answer.Partial || !strings.Contains(answer.Series, `type="`+partialCPU+`"} 0.25`) || strings.Contains(answer.Series, partialDisk) {
			t.Errorf("%s: %d %+v", name, code, answer)
		}
		if !strings.Contains(answer.Report, "metric type "+partialCPU+" alone") {
			t.Errorf("%s: the report does not say what was read:\n%s", name, answer.Report)
		}
	}
	if _, answer := post(map[string]any{"configured": "partial_gcp", "target": "prod-a", "only": partialDisk}); answer.OK || !strings.Contains(answer.Report, "403") {
		t.Errorf("a run of the type refused: %+v", answer)
	}
	if strings.Contains(logs.String(), "only a part was read") {
		t.Errorf("a debug run was logged as a scrape:\n%s", logs)
	}
	if code, answer := post(map[string]any{"configured": "partial_gcp", "body": "{}", "only": partialCPU}); code != http.StatusBadRequest || !strings.Contains(answer.Error, "pasted response") {
		t.Errorf("a pasted response: %d %+v", code, answer)
	}
	page, form := debugFormPage(t, server, "partial_gcp")
	if form.ReadItem != "Metric type" || !strings.Contains(page, `<label for="only" id="only-label">Metric type to debug alone (optional)</label>`) {
		t.Errorf("the form is %+v", form)
	}
}
