//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// scrapeTimeoutOf is the header of a Prometheus that waits that long.
func scrapeTimeoutOf(seconds string) http.Header {
	return http.Header{scrapeTimeoutHeader: {seconds}}
}

// A static target's {{date}} is filled in from the clock, while a probe that
// gives the same text sends it as it is: two requests, and two entries, or a
// probe could put its answer in the static target's place.
func TestAClockPlaceholderDoesNotShareAnEntryWithItsText(t *testing.T) {
	testutil.CaptureLogs(t)
	var asked []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Query().Get("day"))
		_, _ = io.WriteString(w, "value=1")
	}))
	t.Cleanup(target.Close)
	c := testutil.Collector("daily", "text")
	c.Cache.TTL = model.Duration(time.Minute)
	c.Request.Query = map[string]string{"day": "{{param_day}}"}
	cfg := &model.Config{Collectors: []model.Collector{c}}
	file := &model.StaticTargetFile{Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{{Name: "t", Collector: "daily", Target: target.URL, Params: map[string]string{"param_day": "{{date}}"}}}}
	server := newStaticServer(t, cfg, file)
	probeOnce(t, server, probePath("daily", target.URL, "&param_day=%7B%7Bdate%7D%7D"), nil)
	server.scrapeStaticTargets(context.Background(), 0)
	if len(asked) != 2 || asked[0] != "{{date}}" || asked[1] != time.Now().UTC().Format(time.DateOnly) {
		t.Fatalf("the target was asked for the days %q, want the probe's text and then today", asked)
	}
}

// A probe that shared the trip of one with less time is not failed by it.
func TestAShorterBudgetDoesNotFailTheProbesThatShareIt(t *testing.T) {
	testutil.CaptureLogs(t)
	target := newGatedTarget(t, http.StatusOK, "value=42\n")
	c := testutil.Collector("slow", "text")
	c.Cache.StaleIfError = model.Duration(time.Minute)
	server := flightServer(t, c)
	server.SetTimeoutOffset(0)
	path := probePath("slow", target.URL, "")
	short := probeAsync(t.Context(), server, path, scrapeTimeoutOf("0.3"))
	waitForWaiters(t, server, 1)
	long := []<-chan probeOutcome{
		probeAsync(t.Context(), server, path, scrapeTimeoutOf("20")),
		probeAsync(t.Context(), server, path, scrapeTimeoutOf("20")),
	}
	waitForWaiters(t, server, 3)
	if got := <-short; got.code != http.StatusBadGateway {
		t.Fatalf("the short probe answered %d: %s", got.code, got.body)
	}
	waitForWaiters(t, server, 2)
	target.open()
	for _, probe := range long {
		if got := <-probe; got.code != http.StatusOK || !strings.Contains(got.body, "demo_value 42") {
			t.Errorf("a probe with 20s answered %d: %s", got.code, got.body)
		}
	}
	// The two that had the time shared the trip made for them.
	if n := target.requests.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

// A stream read for less than its window, for want of time, is cached for
// the probes with no more time than that, and replaces no whole answer.
func TestAnAnswerCutShortAnswersNoProbeWithMoreTime(t *testing.T) {
	testutil.CaptureLogs(t)
	var requests atomic.Int64
	target := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "{\"n\":1}\n")
		w.(http.Flusher).Flush()
		select {
		case <-time.After(600 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "{\"n\":2}\n")
	}))
	t.Cleanup(target.Close)
	c := testutil.Collector("events", "text")
	c.Cache = model.CacheConfig{TTL: model.Duration(time.Minute), StaleIfError: model.Duration(time.Minute)}
	c.Metrics = []model.MetricRule{{Name: "demo_events", Type: model.GaugeMetricType, Expression: `"n":(\d+)`}}
	c.Metrics[0].Expression = `(?s).*"n":(\d+)`
	testutil.EditCollectorOwn(&c, func(r *fetch.HTTPConfig) {
		r.Stream = &fetch.StreamConfig{Messages: 2, Window: model.Duration(5 * time.Second)}
	})
	server := modeServer(t, c)
	server.SetTimeoutOffset(0)
	path := probePath("events", target.URL, "")
	ask := func(seconds, want string, trips int64) {
		t.Helper()
		if r := probeOnce(t, server, path, scrapeTimeoutOf(seconds)); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "demo_events "+want+"\n") {
			t.Fatalf("with %ss: %d, want %s: %s", seconds, r.Code, want, r.Body)
		}
		if n := requests.Load(); n != trips {
			t.Fatalf("with %ss: %d requests so far, want %d", seconds, n, trips)
		}
	}
	ask("0.3", "1", 1)
	ask("0.3", "1", 1)
	ask("0.2", "1", 1)
	ask("20", "2", 2)
	ask("0.3", "2", 2)
	// Once the whole answer is stale, a cut one does not take its place as
	// what stands in for a failure.
	outOfDate(server, false)
	ask("0.3", "1", 3)
	target.Close()
	ask("20", "2", 3)
}

// An answer a redirect led to is revalidated where it came from: the
// validators of one URL say nothing of what another holds.
func TestARedirectedAnswerIsRevalidatedWhereItCameFrom(t *testing.T) {
	testutil.CaptureLogs(t)
	var today atomic.Value
	today.Store("/1")
	var conditional []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		since := r.Header.Get("If-Modified-Since")
		if since != "" {
			conditional = append(conditional, r.URL.Path)
		}
		if r.URL.Path == "/latest" {
			http.Redirect(w, r, today.Load().(string), http.StatusFound)
			return
		}
		// /2 is older than /1, as a release rolled back to is.
		modified := time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)
		if r.URL.Path == "/2" {
			modified = modified.AddDate(0, 0, -1)
		}
		if at, err := http.ParseTime(since); err == nil && !modified.After(at) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Last-Modified", modified.Format(http.TimeFormat))
		_, _ = fmt.Fprintf(w, "value=%s", r.URL.Path[1:])
	}))
	t.Cleanup(target.Close)
	c := testutil.Collector("latest", "text")
	c.Request.FollowRedirects = true
	c.Cache.TTL = model.Duration(time.Minute)
	server := modeServer(t, c)
	path := probePath("latest", target.URL+"/latest", "")
	for _, step := range []struct{ location, want, conditional string }{
		{"/1", "1", ""},
		{"/1", "1", "/1"},
		{"/2", "2", ""},
		{"/2", "2", "/2"},
	} {
		today.Store(step.location)
		outOfDate(server, true)
		conditional = nil
		r := probeOnce(t, server, path, nil)
		if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "demo_value "+step.want+"\n") {
			t.Fatalf("redirected to %s: %d %s", step.location, r.Code, r.Body)
		}
		if got := strings.Join(conditional, " "); got != step.conditional {
			t.Errorf("redirected to %s: conditional requests for %q, want %q", step.location, got, step.conditional)
		}
	}
}

// The validators of an error's page are the page's, not the resource's: a
// target that recovers would answer 304 to them, and look down for ever.
func TestAnErrorsPageIsNotRevalidated(t *testing.T) {
	testutil.CaptureLogs(t)
	var up atomic.Bool
	page := time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !up.Load() {
			w.Header().Set("Last-Modified", page.Format(http.TimeFormat))
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"value": 0}`)
			return
		}
		http.ServeContent(w, r, "health.json", page.AddDate(0, -1, 0), strings.NewReader(`{"value": 1}`))
	}))
	t.Cleanup(target.Close)
	c := revalidatingCollector("health", time.Minute)
	c.Request.AcceptStatus = []string{"200", "503"}
	server := modeServer(t, c)
	path := probePath("health", target.URL, "")
	if r := probeOnce(t, server, path, nil); !strings.Contains(r.Body.String(), "demo_value 0\n") {
		t.Fatalf("answered %d: %s", r.Code, r.Body)
	}
	up.Store(true)
	outOfDate(server, true)
	if r := probeOnce(t, server, path, nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "demo_value 1\n") {
		t.Fatalf("the recovered target answered %d: %s", r.Code, r.Body)
	}
}

// A login refused with 401 or 403 is the target refusing the credential, so
// no stale result answers for it; a login that fails otherwise is a failure
// like any other.
func TestARefusedLoginIsNotAnsweredStale(t *testing.T) {
	for status, stale := range map[int]bool{http.StatusUnauthorized: false, http.StatusForbidden: false, http.StatusServiceUnavailable: true} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			fetch.CloseConnections()
			t.Cleanup(fetch.CloseConnections)
			testutil.CaptureLogs(t)
			var revoked atomic.Bool
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/login" && revoked.Load():
					w.WriteHeader(status)
				case r.URL.Path == "/login":
					_, _ = io.WriteString(w, `{"access_token": "token", "expires_in": 3600}`)
				case revoked.Load():
					w.WriteHeader(http.StatusUnauthorized)
				default:
					_, _ = io.WriteString(w, "value=3")
				}
			}))
			t.Cleanup(target.Close)
			c := loginCollector(testutil.WriteFile(t, "password", "secret"))
			c.Cache.StaleIfError = model.Duration(time.Hour)
			server := modeServer(t, c)
			path := probePath("login_api", target.URL+"/data", "")
			if r := probeOnce(t, server, path, nil); r.Code != http.StatusOK {
				t.Fatalf("answered %d: %s", r.Code, r.Body)
			}
			revoked.Store(true)
			if r := probeOnce(t, server, path, nil); (r.Code == http.StatusOK) != stale {
				t.Fatalf("the login answered %d and the probe %d, want a stale answer %t: %s", status, r.Code, stale, r.Body)
			}
		})
	}
}
