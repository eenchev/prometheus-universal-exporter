//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// What a heartbeat says of the static targets counts each result, lists
// those that are not well, and is bounded, saying how many it leaves out. A
// collector whose scrape is read whole has no partial series, and its debug
// run reads none alone.
func TestTheStaticResultsAreBounded(t *testing.T) {
	good, _ := testutil.CountedTarget(t, http.StatusOK, "text/plain", "value=42\n")
	bad := testutil.Failing(t, http.StatusServiceUnavailable, strings.Repeat("unavailable ", 50))
	file := &model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{{Name: "good", Collector: "text", Target: good.URL}}}
	const failing = 300
	for i := range failing {
		file.Targets = append(file.Targets, model.StaticTarget{Name: fmt.Sprintf("%s_%03d", strings.Repeat("n", 40), i), Collector: "text", Target: bad.URL})
	}
	server := newStaticServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}}, file)
	server.scrapeStaticTargets(context.Background(), 0)
	got := server.StaticResults()
	if got.Counts[allocapi.ResultSuccess] != 1 || got.Counts[allocapi.ResultFailed] != failing || len(got.Targets) == 0 || got.Unlisted == 0 || len(got.Targets)+got.Unlisted != failing {
		t.Errorf("counts %v, %d listed and %d not", got.Counts, len(got.Targets), got.Unlisted)
	}
	body, err := json.Marshal(got)
	if err != nil || len(body) > allocapi.MaxResultsBytes+200 {
		t.Errorf("the results are %d bytes, %v", len(body), err)
	}
	if first := got.Targets[0]; first.Failures != 1 || !strings.Contains(first.Error, "503") || len(first.Error) > allocapi.MaxResultErrorBytes {
		t.Errorf("the first is %+v", first)
	}
	if page := getPath(server, http.MethodGet, "/static-targets").Body.String(); strings.Contains(page, "http_exporter_target_partial") {
		t.Error("a collector that is read whole has a partial series")
	}
}
