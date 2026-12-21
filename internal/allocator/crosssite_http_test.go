//go:build !select_request_types || request_type_http

package allocator

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/webguard"
)

// A heartbeat a browser marks as made by another site's page, or another
// origin of the same site, is refused with 403, with a token and without:
// a form posted from such a page would otherwise add a member, and name
// where Prometheus sends its probes. A GET so marked is answered, since it
// changes nothing and the exporter's status page links to the allocator's
// view of its member; and a client that is no browser passes.
func TestTheAllocatorRefusesRequestsOfOtherSitesPages(t *testing.T) {
	p := writeInputs(t, testConfig, staticTargets(5), "")
	a := New(mustLoad(t, p), Options{Clock: newFakeClock(), Logger: testutil.QuietLogger(t)})
	url := serve(t, a, "")
	heartbeat := `{"member":"evil","advertise":"203.0.113.9:80","instance":"i","sequence":1}`
	for _, site := range []string{"cross-site", "same-site", "Cross-Site"} {
		resp, body := post(t, url+"/v1/heartbeat", heartbeat, "Sec-Fetch-Site", site, "Content-Type", "text/plain")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "page of another site") {
			t.Errorf("a heartbeat marked %s: got %s %s, want 403", site, resp.Status, body)
		}
		for _, path := range []string{"/", "/?member=r1", "/metrics", "/v1/status"} {
			if resp, _ := get(t, url+path, "Sec-Fetch-Site", site); resp.StatusCode != http.StatusOK {
				t.Errorf("GET %s marked %s: got %s, want 200", path, site, resp.Status)
			}
		}
	}
	if live := a.Status().Members.Live; live != 0 {
		t.Errorf("the refused heartbeats made %d live members", live)
	}
	for _, site := range []string{"same-origin", "none"} {
		if resp, _ := post(t, url+"/v1/heartbeat", `{"member":"own","advertise":"10.0.0.2:9115","instance":"i","sequence":1}`, "Sec-Fetch-Site", site); resp.StatusCode != http.StatusOK {
			t.Errorf("a heartbeat marked %q: got %s, want 200", site, resp.Status)
		}
	}
	if resp, _ := post(t, url+"/v1/heartbeat", heartbeat); resp.StatusCode != http.StatusOK {
		t.Errorf("a heartbeat of a client that is no browser: got %s", resp.Status)
	}
	// With a token the refusal comes before it is asked for.
	if resp, _ := post(t, serve(t, a, "secret")+"/v1/heartbeat", heartbeat, "Sec-Fetch-Site", "cross-site"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("with a token: got %s, want 403", resp.Status)
	}
}

// Over plain HTTP a browser sends no Sec-Fetch-Site to an allocator reached
// at an address or an intranet name; a heartbeat posted by a page of another
// site then carries only its Origin, and is refused by it. The allocator's
// own origin and a client that sends none pass.
func TestTheAllocatorRefusesAHeartbeatOfAnotherOrigin(t *testing.T) {
	p := writeInputs(t, testConfig, staticTargets(5), "")
	a := New(mustLoad(t, p), Options{Clock: newFakeClock(), Logger: testutil.QuietLogger(t)})
	url := serve(t, a, "")
	heartbeat := `{"member":"evil","advertise":"203.0.113.9:80","instance":"i","sequence":1}`
	for _, origin := range []string{"http://attacker.example", "null", "http://127.0.0.1:1"} {
		if resp, body := post(t, url+"/v1/heartbeat", heartbeat, "Origin", origin, "Content-Type", "text/plain"); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "Origin: ") {
			t.Errorf("a heartbeat of Origin %s: got %s %s, want 403", origin, resp.Status, body)
		}
	}
	if live := a.Status().Members.Live; live != 0 {
		t.Errorf("the refused heartbeats made %d live members", live)
	}
	if resp, body := post(t, url+"/v1/heartbeat", heartbeat, "Origin", url); resp.StatusCode != http.StatusOK {
		t.Errorf("a heartbeat of the allocator's own origin: got %s %s", resp.Status, body)
	}
}

// Without a token, an allocator refuses a Host that DNS rebinding could
// have pointed at it, unless --web.allowed-hosts lists it; /health,
// /healthz and /ready, an address, localhost and internal names pass. With
// a token, which the browser holds for no such name, the token decides.
func TestAnAllocatorWithoutATokenRefusesARebindableHost(t *testing.T) {
	p := writeInputs(t, testConfig, staticTargets(5), "")
	hosts, err := webguard.ParseHosts("allocator.example.com")
	if err != nil {
		t.Fatal(err)
	}
	a := New(mustLoad(t, p), Options{Clock: newFakeClock(), Logger: testutil.QuietLogger(t)})
	a.SetAllowedHosts(hosts)
	heartbeat := `{"member":"evil","advertise":"203.0.113.9:80","instance":"i","sequence":1}`
	send := func(handler http.Handler, method, path, host, token string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(heartbeat))
		r.Host = host
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code == http.StatusForbidden && !strings.Contains(w.Body.String(), "DNS rebinding") {
			t.Errorf("%s %s by %s: 403 that is not the rebinding refusal: %s", method, path, host, w.Body)
		}
		return w.Code
	}
	open := a.Handler("")
	for _, host := range []string{"rebind.attacker.example:9116", "svc.attacker.example"} {
		if code := send(open, http.MethodPost, "/v1/heartbeat", host, ""); code != http.StatusForbidden {
			t.Errorf("a heartbeat by %s answered %d, want 403", host, code)
		}
		for _, path := range []string{"/", "/v1/status", "/metrics"} {
			if code := send(open, http.MethodGet, path, host, ""); code != http.StatusForbidden {
				t.Errorf("GET %s by %s answered %d, want 403", path, host, code)
			}
		}
		for _, path := range []string{"/health", "/healthz", "/ready"} {
			if code := send(open, http.MethodGet, path, host, ""); code != http.StatusOK {
				t.Errorf("GET %s by %s answered %d, want 200", path, host, code)
			}
		}
		if code := send(a.Handler("secret"), http.MethodGet, "/v1/status", host, "secret"); code != http.StatusOK {
			t.Errorf("with a token, GET /v1/status by %s answered %d, want 200", host, code)
		}
	}
	if live := a.Status().Members.Live; live != 0 {
		t.Errorf("the refused heartbeats made %d live members", live)
	}
	for _, host := range []string{"10.0.0.2:9116", "localhost:9116", "pue-allocator.monitoring.svc:9116", "allocator.example.com"} {
		if code := send(open, http.MethodGet, "/v1/status", host, ""); code != http.StatusOK {
			t.Errorf("GET /v1/status by %s answered %d, want 200", host, code)
		}
	}
}

// The status page sends no Referer to the documentation it links.
func TestTheStatusPageSendsNoReferrer(t *testing.T) {
	p := writeInputs(t, testConfig, staticTargets(5), "")
	a := New(mustLoad(t, p), Options{Clock: newFakeClock(), Logger: testutil.QuietLogger(t)})
	resp, _ := get(t, serve(t, a, "")+"/")
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy %q, want no-referrer", got)
	}
}
