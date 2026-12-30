package exporter

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A probe and a static target scrape count in http_exporter_scrapes_total
// when they end, with their outcome: one in progress is no failure, which
// scrapes less successes would read it as.
func TestAScrapeInProgressIsNotCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testutil.CaptureLogs(t)
		release := make(chan struct{})
		fetch.RequestTypes["waits"] = &fetch.RequestType{
			Name: "waits", Fields: []string{"path"}, TargetFields: []string{"path"},
			Requester: fetchOnly(func(context.Context, string, *model.Collector, fetch.RequestOverrides, http.Header) (*fetch.HTTPResponse, error) {
				<-release
				return &fetch.HTTPResponse{StatusCode: http.StatusOK, Body: []byte("1")}, nil
			}),
		}
		defer delete(fetch.RequestTypes, "waits")
		off := false
		static, shared, alone := testutil.Collector("static", "text"), testutil.Collector("shared", "text"), testutil.Collector("alone", "text")
		alone.Coalesce = &off
		collectors := []model.Collector{static, shared, alone}
		for i := range collectors {
			collectors[i].Request = model.RequestConfig{Type: "waits", Path: "/data"}
		}
		server := newStaticServer(t, &model.Config{Collectors: collectors}, &model.StaticTargetFile{
			Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{{Name: "one", Collector: "static", Target: "waits://data"}},
		})
		counts := func(when string, want uint64) {
			t.Helper()
			for _, c := range collectors {
				got := server.statsFor(c.Name).snapshot()
				if got.probes != want || got.success != want {
					t.Errorf("%s: %s has %d scrapes and %d successes, want %d of each", when, c.Name, got.probes, got.success, want)
				}
			}
		}
		go server.scrapeStaticTargets(t.Context(), 0)
		for _, name := range []string{"shared", "alone"} {
			go server.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/probe?collector="+name+"&target=waits://data", nil))
		}
		synctest.Wait()
		counts("in progress", 0)
		close(release)
		synctest.Wait()
		counts("ended", 1)
	})
}

// A probe that shares no trip panics on its caller's goroutine, and still
// counts as the failure it is.
func TestAPanickedProbeOfItsOwnTripIsCounted(t *testing.T) {
	testutil.CaptureLogs(t)
	fetch.RequestTypes["panics"] = &fetch.RequestType{
		Name: "panics", Fields: []string{"path"}, TargetFields: []string{"path"},
		Requester: fetchOnly(func(context.Context, string, *model.Collector, fetch.RequestOverrides, http.Header) (*fetch.HTTPResponse, error) {
			panic("boom")
		}),
	}
	defer delete(fetch.RequestTypes, "panics")
	off := false
	c := testutil.Collector("broken", "text")
	c.Request, c.Coalesce = model.RequestConfig{Type: "panics", Path: "/data"}, &off
	server := newStaticServer(t, &model.Config{Collectors: []model.Collector{c}}, &model.StaticTargetFile{
		Interval: model.Duration(time.Minute), Targets: []model.StaticTarget{{Name: "one", Collector: "broken", Target: "panics://data"}},
	})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		probeOnce(t, server, "/probe?collector=broken&target=panics://data", nil)
	}()
	if got := server.statsFor("broken").snapshot(); got.probes != 1 || got.success != 0 {
		t.Errorf("%d scrapes and %d successes, want 1 and 0", got.probes, got.success)
	}
}
