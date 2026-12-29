//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A trip that every probe left is cancelled, and what it read until then is
// not a result: it is not cached, for the next probe to be answered with,
// and moves no last success. A request type that keeps what came before its
// context ended (an mqtt collector with keep_connection, an ntp one with
// several samples) answers a cancelled fetch without an error, as the fetch
// here does.
func TestATripEveryProbeLeftCachesNothing(t *testing.T) {
	testutil.CaptureLogs(t)
	c := cachingCollector("partial", time.Hour)
	c.Request.Query = map[string]string{"from": "{{unix~last_success(-1h)}}"}
	server, _ := newCacheTestServer(t, c)
	reading, ended := make(chan struct{}, 1), make(chan struct{})
	first := true
	server.fetchCollector = func(ctx context.Context, target string, c *model.Collector, _ fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
		body := "value=42\n"
		if first {
			first = false
			reading <- struct{}{}
			<-ctx.Done()
			body = "value=1\n"
			defer close(ended)
		}
		return &fetch.HTTPResponse{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": {"text/plain"}}, Body: []byte(body), Target: target, Collector: c.Name}, nil
	}
	ctx, leave := context.WithCancel(context.Background())
	path := probePath("partial", "http://target.example", "")
	left := probeAsync(ctx, server, path, nil)
	<-reading
	leave()
	<-left
	<-ended
	// The trip has ended once it holds no slot any more.
	testutil.WaitFor(t, "the cancelled trip to end", func() bool {
		server.trips.mu.Lock()
		defer server.trips.mu.Unlock()
		return server.trips.total == 0
	})
	if held := cachedOf(server, "partial"); held != 0 {
		t.Errorf("%d results of a cancelled trip are cached", held)
	}
	server.lastSuccesses.mu.Lock()
	kept := len(server.lastSuccesses.at)
	server.lastSuccesses.mu.Unlock()
	if kept != 0 {
		t.Error("a cancelled trip is kept as the last success")
	}
	if next := probeOnce(t, server, path, nil); next.Code != http.StatusOK || seriesValue(t, next.Body.String(), "demo_value") != 42 {
		t.Errorf("the next probe is answered %d with what the cancelled trip read:\n%s", next.Code, next.Body)
	}
}

// A reload that changes the collector while probes share a trip leaves the
// trip to them, whoever of them leaves: those that stay are answered by the
// definition they read, nothing of it is cached under the one in force, and
// a probe that arrives after the reload makes a trip of its own.
func TestAReloadDuringASharedTripWithAProbeLeaving(t *testing.T) {
	testutil.CaptureLogs(t)
	target := newGatedTarget(t, http.StatusOK, "value=42\n")
	before, after := cachingCollector("x", time.Hour), cachingCollector("x", time.Hour)
	after.Metrics[0].Name = "renamed_value"
	server, _ := newCacheTestServer(t, before)
	path := probePath("x", target.URL, "")
	ctx, leave := context.WithCancel(context.Background())
	starter := probeAsync(ctx, server, path, nil)
	waitForWaiters(t, server, 1)
	joined := probeAsync(context.Background(), server, path, nil)
	waitForWaiters(t, server, 2)
	testutil.WaitFor(t, "the shared trip to reach the target", func() bool { return target.requests.Load() == 1 })
	reloadTo(t, server, after)
	selfMetrics(t, server)
	newer := probeAsync(context.Background(), server, path, nil)
	testutil.WaitFor(t, "the probe after the reload to reach the target", func() bool { return target.requests.Load() == 2 })
	leave()
	<-starter
	target.open()
	if got := <-joined; got.code != http.StatusOK || seriesValue(t, got.body, "demo_value") != 42 {
		t.Errorf("the probe left with the shared trip got %d:\n%s", got.code, got.body)
	}
	if got := <-newer; got.code != http.StatusOK || seriesValue(t, got.body, "renamed_value") != 42 {
		t.Errorf("the probe after the reload got %d:\n%s", got.code, got.body)
	}
	if target.cancelled.Load() != 0 {
		t.Error("a probe leaving, or the reload, cancelled a trip that others waited for")
	}
	if next := probeOnce(t, server, path, nil); target.requests.Load() != 2 || seriesValue(t, next.Body.String(), "renamed_value") != 42 {
		t.Errorf("the next probe made request %d and was answered:\n%s", target.requests.Load(), next.Body)
	}
}
