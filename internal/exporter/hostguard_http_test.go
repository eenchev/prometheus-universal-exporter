//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/webguard"
)

// Over plain HTTP, to an address that is neither localhost nor https, a
// browser sends no Sec-Fetch-Site. A form that a page of another site posts
// to /-/reload, or a script's request to /probe, then carries only its
// Origin, and is refused by it, before the configuration is reloaded or the
// target contacted, with Basic Auth on or off. The exporter's own pages,
// whose Origin is the exporter's, and clients that send none pass.
func TestRequestsOfAnotherSiteAreRefusedByTheirOriginOverPlainHTTP(t *testing.T) {
	target, contacted := testutil.CountedTarget(t, http.StatusOK, "", "up 1\n")
	for _, auth := range []bool{true, false} {
		web := ""
		if auth {
			web = "web:\n  basic_auth:\n    enabled: true\n    username: exporter\n    password: secret\n"
		}
		r := newReloadable(t, web+testutil.CollectorsDocument("first"), "")
		r.server.SetLifecycle(true)
		r.server.SetDebug(DebugFull)
		r.write(r.path, web+testutil.CollectorsDocument("first", "second"))
		send := func(request *http.Request, origin string) *httptest.ResponseRecorder {
			request.Host = "10.0.0.5:8080"
			if auth {
				request.SetBasicAuth("exporter", "secret")
			}
			if origin != "" {
				request.Header.Set("Origin", origin)
			}
			recorder := httptest.NewRecorder()
			r.server.Handler().ServeHTTP(recorder, request)
			return recorder
		}
		for name, request := range crossSiteRequests(r.server, target.URL) {
			for _, origin := range []string{"http://attacker.example", "null", "http://10.0.0.5:9090"} {
				if recorder := send(request(), origin); recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "Origin: ") {
					t.Errorf("auth %v: %s with Origin %s answered %d: %s", auth, name, origin, recorder.Code, recorder.Body)
				}
			}
		}
		if got := contacted.Load(); got != 0 {
			t.Errorf("auth %v: the target was contacted %d times by refused requests", auth, got)
		}
		if got := len(r.manager.Get().Collectors); got != 1 {
			t.Errorf("auth %v: %d collectors in force after refused reloads, want 1", auth, got)
		}
		for name, request := range crossSiteRequests(r.server, target.URL) {
			for _, origin := range []string{"http://10.0.0.5:8080", ""} {
				if recorder := send(request(), origin); recorder.Code == http.StatusForbidden || recorder.Code == http.StatusUnauthorized {
					t.Errorf("auth %v: %s with Origin %q answered %d: %s", auth, name, origin, recorder.Code, recorder.Body)
				}
			}
		}
		contacted.Store(0)
	}
}

// A page of another site that DNS rebinding pointed at the exporter reaches
// it by the page's own name. Without Basic Auth, every endpoint but /health
// and /ready refuses that Host with 403, before the target is contacted or
// the configuration reloaded, unless --web.allowed-hosts lists it; an
// address, localhost and internal names pass. With Basic Auth, which the
// browser holds for no such name, the credential decides.
func TestWithoutBasicAuthARebindableHostIsRefused(t *testing.T) {
	target, contacted := testutil.CountedTarget(t, http.StatusOK, "", "up 1\n")
	hosts, err := webguard.ParseHosts("pue.example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, auth := range []bool{false, true} {
		web := ""
		if auth {
			web = "web:\n  basic_auth:\n    enabled: true\n    username: exporter\n    password: secret\n"
		}
		r := newReloadable(t, web+testutil.CollectorsDocument("first"), "")
		r.server.SetLifecycle(true)
		r.server.SetDebug(DebugFull)
		r.server.SetAllowedHosts(hosts)
		r.write(r.path, web+testutil.CollectorsDocument("first", "second"))
		send := func(request *http.Request, host string) *httptest.ResponseRecorder {
			request.Host = host
			if auth {
				request.SetBasicAuth("exporter", "secret")
			}
			recorder := httptest.NewRecorder()
			r.server.Handler().ServeHTTP(recorder, request)
			return recorder
		}
		for name, request := range crossSiteRequests(r.server, target.URL) {
			for _, host := range []string{"rebind.attacker.example:8080", "localhost.attacker.example"} {
				recorder := send(request(), host)
				refused := recorder.Code == http.StatusForbidden && strings.Contains(recorder.Body.String(), "DNS rebinding")
				if refused == auth {
					t.Errorf("auth %v: %s by %s answered %d: %s", auth, name, host, recorder.Code, recorder.Body)
				}
			}
		}
		if got := contacted.Load(); !auth && got != 0 {
			t.Errorf("the target was contacted %d times by refused requests", got)
		}
		if got := len(r.manager.Get().Collectors); !auth && got != 1 {
			t.Errorf("%d collectors in force after refused reloads, want 1", got)
		}
		for _, path := range []string{"/health", "/ready"} {
			if recorder := send(httptest.NewRequest(http.MethodGet, path, nil), "rebind.attacker.example"); recorder.Code != http.StatusOK {
				t.Errorf("auth %v: %s by a rebindable name answered %d", auth, path, recorder.Code)
			}
		}
		for name, request := range crossSiteRequests(r.server, target.URL) {
			for _, host := range []string{"10.0.0.5:8080", "localhost:8080", "pue:8080", "pue.monitoring.svc:8080", "pue.example.com"} {
				if recorder := send(request(), host); recorder.Code == http.StatusForbidden || recorder.Code == http.StatusUnauthorized {
					t.Errorf("auth %v: %s by %s answered %d: %s", auth, name, host, recorder.Code, recorder.Body)
				}
			}
		}
		contacted.Store(0)
	}
}

// The pages tell a browser that they are HTML, whatever it would sniff, and
// send no Referer to the documentation they link.
func TestPagesSendNoReferrerAndNoSniff(t *testing.T) {
	r := newReloadable(t, testutil.CollectorsDocument("first"), "")
	for _, path := range []string{"/", "/collectors"} {
		recorder := httptest.NewRecorder()
		r.server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options %q", path, got)
		}
		if got := recorder.Header().Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("%s: Referrer-Policy %q", path, got)
		}
	}
}
