//go:build !select_request_types || request_type_http

package repository

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/exporter"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The Prometheus example of REQUESTS.md's "Answers that never end" counts
// the notifications that are still active, of events as Prometheus 3.17
// sends them, and fails when Prometheus has no subscriber slot free.
func TestStreamExample(t *testing.T) {
	const (
		reload  = `data: {"text":"Configuration reload has failed.","date":"2026-12-23T22:00:37.99259047Z","active":true}` + "\n\n"
		started = `data: {"text":"Prometheus is shutting down and gracefully stopping all operations.","date":"2026-12-23T22:00:38Z","active":true}` + "\n\n"
		over    = `data: {"text":"Configuration reload has failed.","date":"2026-12-23T22:00:39Z","active":false}` + "\n\n"
	)
	conf := docBlock(t, docBlocks(t, "docs/REQUESTS.md", "yaml"), "collectors:\n  - name: prometheus_notifications\n")
	// The stub's answers are whole at once, so reading need not take long.
	short := strings.Replace(conf, "window: 2s", "window: 200ms", 1)
	if short == conf {
		t.Fatalf("the example has no window of 2s:\n%s", conf)
	}
	path := testutil.WriteIn(t, t.TempDir(), "config.yaml", short)
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("%v\n%s", err, conf)
	}
	server := exporter.NewServer(config.NewManager(cfg, path, testutil.QuietLogger(t)), "python3", testutil.QuietLogger(t))
	for _, test := range []struct {
		name, sent   string
		status, code int
		want         string
	}{
		{"none", "", http.StatusOK, http.StatusOK, "prometheus_notifications_active 0\n"},
		{"two", reload + started, http.StatusOK, http.StatusOK, "prometheus_notifications_active 2\n"},
		{"one of them over", reload + started + over, http.StatusOK, http.StatusOK, "prometheus_notifications_active 1\n"},
		{"no slot free", "", http.StatusNoContent, http.StatusBadGateway, "received HTTP status 204"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(test.status)
				if test.status == http.StatusNoContent {
					return
				}
				_, _ = io.WriteString(w, test.sent)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			defer stub.Close()
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/probe?collector=prometheus_notifications&target="+url.QueryEscape(stub.URL), nil))
			if body := recorder.Body.String(); recorder.Code != test.code || !strings.Contains(body, test.want) {
				t.Errorf("answered %d, want %d and %q:\n%s", recorder.Code, test.code, test.want, body)
			}
		})
	}
}
