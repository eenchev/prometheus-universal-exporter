//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The answers of the trips in progress may take half of the memory there is.
func TestAnswersMayTakeHalfOfTheMemory(t *testing.T) {
	for limit, want := range map[int64]int64{1 << 29: 1 << 28, 0: answerMemoryDefault} {
		if got := answerMemory(t.TempDir(), limit); got != want {
			t.Errorf("with a limit of %d the answers may take %d, want %d", limit, got, want)
		}
	}
}

// A trip whose answer finds no room in time says so, is no failure of the
// target's to failure_backoff, and gives back what it took.
func TestATripWithoutRoomForItsAnswerIsNoFailureOfTheTarget(t *testing.T) {
	defer fetch.SetAnswerMemory(400_000)()
	_, busy := fetch.HoldAnswers(t.Context())
	defer busy.Release()
	busy.Add(390_000)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"value":1}`)
	}))
	defer server.Close()
	c := testutil.Collector("api", "json")
	c.Transform = model.TransformConfig{Type: "jq"}
	c.Metrics = []model.MetricRule{{Name: "value", Type: "gauge", Expression: ".value"}}
	s := modeServer(t, c)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	result := s.collect(ctx, collectJob{collector: &c, target: server.URL, display: server.URL, rec: s.recorderFor(s.statsFor(c.Name), c.Name, "", "")})
	if result.err == nil || !strings.Contains(result.err.Error(), "give the exporter more memory") {
		t.Errorf("the trip ended with %v", result.err)
	}
	if got := outcomeOf(result, 0); got != backoffUnknown {
		t.Errorf("the trip counts as %v to failure_backoff, want unknown", got)
	}
	if held, _, waiting, _ := fetch.AnswerMemoryCounts(); held != 390_000 || waiting != 0 {
		t.Errorf("%d bytes are counted and %d wait after the trip, want 390000 and 0", held, waiting)
	}
}
