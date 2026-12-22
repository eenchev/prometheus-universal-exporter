//go:build !select_request_types || (request_type_http && request_type_redis)

package exporter

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redistest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A debug run of a static target makes a connection of its own and leaves
// the kept one alone, unless it is asked to reuse it: then it makes one when
// there is none, which the next one uses, and its answer and its report say
// which it did. The page offers it of a collector with keep_connection only.
func TestADebugRunReusesTheKeptConnectionWhenAsked(t *testing.T) {
	// Another test's configuration, followed before, keeps none for this one.
	fetch.CloseConnections()
	t.Cleanup(fetch.CloseConnections)
	redis := redistest.New(t)
	redis.SetInfo(redistest.Section{Name: "Memory", Lines: []string{"used_memory:1048576"}})
	keeping := func(name string, keep bool) model.Collector {
		c := testutil.Collector(name, "json")
		c.Request = model.RequestConfig{Type: fetch.RequestTypeRedis, KeepConnection: keep}
		c.Transform.Type = "jq"
		c.Metrics = []model.MetricRule{{Name: "memory_used_bytes", Expression: ".info.memory.used_memory"}}
		return c
	}
	cfg := &model.Config{Collectors: []model.Collector{keeping("kept", true), keeping("alone", false)}}
	server := newStaticServer(t, cfg, &model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{
		{Name: "a", Collector: "kept", Target: redis.Addr}, {Name: "b", Collector: "alone", Target: redis.Addr},
	}})
	server.logger = testutil.QuietLogger(t)
	server.SetDebug(DebugFull)

	run := func(collector, target string, reuse bool, code int) debugAnswer {
		t.Helper()
		request := map[string]any{"configured": collector, "static_target": target}
		if reuse {
			request["reuse_connection"] = true
		}
		return postRun(t, server, request, code)
	}
	for i, step := range []struct {
		reuse      bool
		open, made int
		says       string
	}{
		{false, 0, 0, "made a connection of its own"},
		{true, 1, 1, "no persistent connection yet: the run made it"},
		{true, 1, 1, "reused the persistent connection"},
		{false, 1, 1, "made a connection of its own"},
	} {
		answer := run("kept", "a", step.reuse, http.StatusOK)
		if !answer.OK || !strings.Contains(answer.Connection, step.says) || !strings.Contains(answer.Report, answer.Connection+"\n") {
			t.Errorf("run %d: ok %v, connection %q, report\n%s", i, answer.OK, answer.Connection, answer.Report)
		}
		if open, made := fetch.CollectorConnections(fetch.RequestTypeRedis, "kept"); open != step.open || made != uint64(step.made) { //nolint:gosec // a few
			t.Errorf("after run %d, %d connections are open and %d made, want %d and %d", i, open, made, step.open, step.made)
		}
	}
	if answer := run("alone", "b", false, http.StatusOK); answer.Connection != "" {
		t.Errorf("a run of a collector that keeps no connection says %q", answer.Connection)
	}
	if answer := run("alone", "b", true, http.StatusBadRequest); !strings.Contains(answer.Error, "it has no request.keep_connection") {
		t.Errorf("reuse_connection of a collector that keeps none: %q", answer.Error)
	}
	if answer := postRun(t, server, map[string]any{"configured": "kept", "target": redis.Addr, "reuse_connection": true}, http.StatusBadRequest); !strings.Contains(answer.Error, "taken with static_target only") {
		t.Errorf("reuse_connection of a probe: %q", answer.Error)
	}

	const offered = `<div id="reuse-part">`
	if page := getPage(t, server, "/collectors?collector=kept"); !strings.Contains(page, offered) || !strings.Contains(page, `role="switch" id="reuse-connection" autocomplete="off" aria-describedby`) {
		t.Error("the page of a collector with keep_connection offers no switch, or one that is on")
	}
	if page := getPage(t, server, "/collectors?collector=alone"); strings.Contains(page, offered) {
		t.Error("the page of a collector without keep_connection offers the switch")
	}
}
