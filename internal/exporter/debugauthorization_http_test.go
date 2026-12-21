//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A debug run of a target forwards the credential given for it, for a
// collector with request.forward_authorization, as a probe forwards its
// Authorization header, and the report withholds it. The run's own
// Authorization header is never the target's. One given to a collector that
// forwards none, or with a pasted response, is refused.
func TestADebugRunForwardsTheTargetsCredential(t *testing.T) {
	var got []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(debugExampleBody))
	}))
	defer target.Close()
	forwards := roomsCollector("forwards")
	forwards.Request.ForwardAuthorization = true
	server := debugPageServer(t, &model.Config{Collectors: []model.Collector{forwards, roomsCollector("rooms")}})
	server.SetDebug(DebugFull)

	request := runRequest(t, map[string]any{"configured": "forwards", "target": target.URL, "authorization": "Bearer s3cret-token"})
	request.Header.Set("Authorization", "Basic ZXhwb3J0ZXI6cHc=")
	recorder := serve(server, request)
	if strings.Contains(recorder.Body.String(), "s3cret-token") {
		t.Errorf("the answer shows the credential: %s", recorder.Body)
	}
	if answer := readAnswer(t, recorder, http.StatusOK); !answer.OK {
		t.Fatalf("the run: %+v", answer)
	}
	request = runRequest(t, map[string]any{"configured": "forwards", "target": target.URL})
	request.Header.Set("Authorization", "Basic ZXhwb3J0ZXI6cHc=")
	readAnswer(t, serve(server, request), http.StatusOK)
	if len(got) != 2 || got[0] != "Bearer s3cret-token" || got[1] != "" {
		t.Errorf("the target was sent %q, want the credential given, then none", got)
	}

	for want, run := range map[string]map[string]any{
		"does not forward one":      {"configured": "rooms", "target": target.URL, "authorization": "Bearer x"},
		"a pasted response needs":   {"configured": "forwards", "body": "{}", "authorization": "Bearer x"},
		"has the control character": {"configured": "forwards", "target": target.URL, "authorization": "Bearer x\ny"},
	} {
		if answer := postRun(t, server, run, http.StatusBadRequest); !strings.Contains(answer.Error, want) {
			t.Errorf("answered %q, want %q", answer.Error, want)
		}
	}
}
