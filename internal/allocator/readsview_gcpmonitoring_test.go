//go:build request_type_gcpmonitoring && (!select_request_types || request_type_http)

package allocator

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

const readsConfig = `collectors:
  - name: gcp
    request:
      type: gcpmonitoring
      scope: scope
      metrics:
        - type: compute.googleapis.com/instance/cpu/utilization
        - prefix: pubsub.googleapis.com/
          shard_by: project
    transform: {type: jq}
    metrics:
      - name: v
        items: .series[]
        expression: .value
`

const readsTargets = `interval: 5m
targets:
  - {name: s1, collector: gcp, target: projects/hub-one/shards/1of3}
  - {name: s2, collector: gcp, target: projects/hub-one/shards/2of3}
  - {name: s3, collector: gcp, target: projects/hub-one/shards/3of3}
`

// Asked who reads a metric type, the allocator names the shard that does and
// the exporter that scrapes it, with the result of its last scrape, from the
// configuration alone.
func TestWhoReadsAMetricType(t *testing.T) {
	probes := "probe_jobs:\n  - name: whole\n    collector: gcp\n    targets: [projects/other-one]\n"
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, readsConfig, readsTargets, probes)), "r1", "r2")
	h := a.Handler("")
	view := func(query string) ReadsView { return statusViewOf[ReadsView](t, h, query, "") }
	names := func(v ReadsView) (out []string) {
		for _, target := range v.Targets {
			out = append(out, target.Name+target.Job)
		}
		return out
	}

	const cpu = "compute.googleapis.com/instance/cpu/utilization"
	v := view("reads=" + cpu)
	if v.Total != 2 || len(v.Targets) != 2 || v.Targets[0].Kind != "static" || v.Targets[1].Job != "whole" || v.Asked != 1 {
		t.Fatalf("the view is %+v", v)
	}
	shard := v.Targets[0]
	if !strings.HasPrefix(shard.By, "metrics[0], type ") || shard.Member == "" || shard.Scrape == nil || v.Targets[1].Scrape != nil {
		t.Errorf("the shard is %+v", shard)
	}
	for _, m := range []string{"r1", "r2"} {
		results := &allocapi.TargetResults{Counts: map[string]int{}}
		if m == shard.Member {
			results.Targets = []allocapi.TargetResult{{Name: shard.Name, Result: allocapi.ResultPartial, Error: "HTTP 403 for " + cpu}}
		}
		tell(t, a, m, "", results)
	}
	// Where a long name may break is another test's (pagekit).
	pageOf := func(path string) string { return strings.ReplaceAll(ask(h, path, "").Body.String(), "<wbr>", "") }
	page := pageOf("/?reads=+" + cpu + "+")
	requireIn(t, page, `<title>Who reads `+cpu+` · PUE Target Allocator</title>`, `<strong>`+shard.Name+`</strong>`, `projects/hub-one/shards/`,
		`<a href="?member=`+shard.Member+`" title="the targets of `+shard.Member+`">`+shard.Member+`</a><br><span class="nowrap"><a href="http://`+advertiseOf(shard.Member)+`/static-targets/status"`,
		`<span class="pill warn">partial</span>`, `HTTP 403 for `+cpu, `probe job <a href="?job=whole">whole</a>`, `name="part"`, `href="v1/status?reads=compute.googleapis.com%2Finstance%2Fcpu%2Futilization"`)

	// By monitored project, every shard reads a part of the type; a number
	// leaves one, and the whole project's target beside it.
	const topic = "pubsub.googleapis.com/topic/send_request_count"
	if v = view("reads=" + topic); !slices.Equal(names(v), []string{"s1", "s2", "s3", "whole"}) || !strings.Contains(v.Targets[0].Note, "a part of the monitored projects") {
		t.Errorf("by project, the view is %+v", v)
	}
	if v = view("reads=" + topic + "&part=123456"); v.Total != 2 {
		t.Errorf("of one project, the view is %+v", v)
	}
	if v = view("reads=run.googleapis.com/request_count"); v.Total != 0 || len(v.Failures) != 0 {
		t.Errorf("of a type nothing reads, the view is %+v", v)
	}
	requireIn(t, pageOf("/?reads=run.googleapis.com/request_count"), `<p id="none-read">No target reads <strong>run.googleapis.com/request_count</strong>`)
	// The rule's own name is every target's, each of what it reads.
	if v = view("reads=v"); v.Total != 4 || v.Targets[0].By != "metrics[0]" || !strings.Contains(v.Targets[0].Note, "a metric type finds the target") {
		t.Errorf("of the rule's name, the view is %+v", v)
	}
	requireIn(t, ask(h, "/", "").Body.String(), `<section class="card" id="lookup">`, `<h2>Who reads this metric?</h2>`, `<label>Metric name or metric type <input name="reads" required`, `<label>Project number (optional)`)
	for _, path := range []string{"/?reads=", StatusPath + "?reads=+"} {
		if r := ask(h, path, ""); r.Code != http.StatusBadRequest {
			t.Errorf("%s answered %d", path, r.Code)
		}
	}
}
