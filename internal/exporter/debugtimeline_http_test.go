//go:build (request_type_amqp || request_type_kafka || request_type_mqtt || request_type_nats || request_type_websocket) && (!select_request_types || request_type_http)

package exporter

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// timelineEntry is a request a debug run's timeline is to show; an outcome
// ending in "…" is the beginning of the request's.
type timelineEntry struct{ method, url, outcome string }

// checkDebugTimeline runs collector, of the configuration yaml, against
// target, a name, and checks the run's requests, the Collectors page's timeline,
// are want, in order, each with when it began and how long it took, the
// first with its connection's phases, the name's lookup and the connect,
// inside its bar, and the others with none; that a run against unreachable,
// a port nobody listens on, shows the first request failed, with no phases;
// and that secret is in neither answer.
func checkDebugTimeline(t *testing.T, yaml, collector, target, unreachable, secret string, want []timelineEntry) {
	t.Helper()
	cfg, err := config.Load(testutil.WriteIn(t, t.TempDir(), "config.yaml", yaml))
	if err != nil {
		t.Fatal(err)
	}
	server := debugPageServer(t, cfg)
	server.SetDebug(DebugFull)
	answer := postRun(t, server, map[string]any{"configured": collector, "target": target}, http.StatusOK)
	if !answer.OK || len(answer.Requests) != len(want) {
		t.Fatalf("the run: ok %v, requests %+v, error %s", answer.OK, answer.Requests, answer.Error)
	}
	for i, w := range want {
		r := answer.Requests[i]
		if r.Method != w.method || r.URL != w.url || !sameOutcome(r.Outcome, w.outcome) || r.Failed || r.StartMS == nil || r.DurationMS == nil {
			t.Fatalf("request %d: %+v, want %+v", i, r, w)
		}
		if i > 0 && *r.StartMS < *answer.Requests[i-1].StartMS+*answer.Requests[i-1].DurationMS {
			t.Errorf("%s began at %vms, before %s ended", r.Method, *r.StartMS, answer.Requests[i-1].Method)
		}
		var names []string
		for _, phase := range r.Phases {
			names = append(names, phase.Name)
			if phase.StartMS < *r.StartMS || phase.EndMS > *r.StartMS+*r.DurationMS {
				t.Errorf("%s's phase %s runs from %vms to %vms, outside its bar", r.Method, phase.Name, phase.StartMS, phase.EndMS)
			}
		}
		if wantPhases := map[bool]string{true: "connection.dns connection.connect"}[i == 0]; strings.Join(names, " ") != wantPhases {
			t.Errorf("%s's phases are %v, want %q", r.Method, names, wantPhases)
		}
	}
	failing := postRun(t, server, map[string]any{"configured": collector, "target": unreachable}, http.StatusOK)
	if failing.OK || len(failing.Requests) != 1 {
		t.Fatalf("the failing run: ok %v, requests %+v", failing.OK, failing.Requests)
	}
	if r := failing.Requests[0]; r.Method != want[0].method || !r.Failed || !strings.HasPrefix(r.Outcome, "error: ") || r.StartMS == nil || r.DurationMS == nil || len(r.Phases) != 0 {
		t.Errorf("the failing run's request: %+v", r)
	}
	// The stage that made the requests spans them, and the page draws it
	// with them.
	for _, run := range []debugAnswer{answer, failing} {
		stage, last := run.Stages[0], run.Requests[len(run.Requests)-1]
		if !stage.Fetch || (stage.Outcome == "ok") != run.OK || stage.StartMS > *run.Requests[0].StartMS || stage.StartMS+stage.DurationMS+0.002 < *last.StartMS+*last.DurationMS {
			t.Errorf("the stage %+v of the requests %+v", stage, run.Requests)
		}
	}
	if secret != "" {
		for _, a := range []debugAnswer{answer, failing} {
			if b, _ := json.Marshal(a); strings.Contains(string(b), secret) {
				t.Errorf("the secret is in the run's answer: %s", b)
			}
		}
	}
}

// localhostOf is addr, an address of 127.0.0.1, named localhost.
func localhostOf(t *testing.T, addr string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	return "localhost:" + port
}

// unreachableAddr is localhost at a port nobody listens on while the test
// runs: not a closed listener's, which another test's server can be given.
func unreachableAddr(t *testing.T) string {
	t.Helper()
	return localhostOf(t, testutil.RefusingAddress(t))
}

// sameOutcome says outcome is want, or begins with want's beginning when want
// ends in "…".
func sameOutcome(outcome, want string) bool {
	if beginning, cut := strings.CutSuffix(want, "…"); cut {
		return strings.HasPrefix(outcome, beginning)
	}
	return outcome == want
}
