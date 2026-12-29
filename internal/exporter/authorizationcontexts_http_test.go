//go:build !select_request_types || request_type_http

package exporter

import (
	"bytes"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Two callers of one collector and target who are different to the target,
// by their forwarded Authorization or tenant header, share nothing the
// exporter keeps: no cached or stale result, no last success and no script's
// state.

// tenantCollector forwards what tells the tenants apart.
func tenantCollector(c model.Collector) model.Collector {
	c.Request.ForwardAuthorization = true
	c.Request.ForwardHeaders = []string{"X-Scope-OrgID"}
	return c
}

// tenants are callers that differ from the first in one thing each.
var tenants = map[string]http.Header{
	"a":               {"Authorization": {"Bearer token-of-a"}, "X-Scope-Orgid": {"1"}},
	"another token":   {"Authorization": {"Bearer token-of-b"}, "X-Scope-Orgid": {"1"}},
	"another scheme":  {"Authorization": {"Basic " + base64.StdEncoding.EncodeToString([]byte("a:b"))}, "X-Scope-Orgid": {"1"}},
	"another tenant":  {"Authorization": {"Bearer token-of-a"}, "X-Scope-Orgid": {"2"}},
	"no tenant":       {"Authorization": {"Bearer token-of-a"}},
	"no token":        {"X-Scope-Orgid": {"1"}},
	"nothing":         {},
	"the token moved": {"X-Scope-Orgid": {"Bearer token-of-a"}},
}

// A fresh result and a stale one answer the caller they were fetched for
// alone.
func TestAuthorizationContextsShareNoCachedResult(t *testing.T) {
	testutil.CaptureLogs(t)
	var down bool
	target := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		// 7 is the first tenant's alone.
		answer := "value=8\n"
		if r.Header.Get("Authorization") == "Bearer token-of-a" && r.Header.Get("X-Scope-Orgid") == "1" {
			answer = "value=7\n"
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer target.Close()
	for _, ttl := range []time.Duration{time.Hour, 0} {
		down = false
		c := tenantCollector(testutil.Collector("tenants", "text"))
		c.Cache = model.CacheConfig{TTL: model.Duration(ttl), StaleIfError: model.Duration(time.Hour)}
		server, _ := newCacheTestServer(t, c)
		path := probePath("tenants", target.URL, "")
		// The first tenant alone has a result when the target goes down.
		if got := probeOnce(t, server, path, tenants["a"]); got.Code != http.StatusOK {
			t.Fatalf("%d: %s", got.Code, got.Body)
		}
		down = true
		for name, header := range tenants {
			got := probeOnce(t, server, path, header)
			if name == "a" {
				if got.Code != http.StatusOK || seriesValue(t, got.Body.String(), "demo_value") != 7 {
					t.Errorf("ttl %s: the tenant is not answered with its own result: %d %s", ttl, got.Code, got.Body)
				}
				continue
			}
			if got.Code == http.StatusOK {
				t.Errorf("ttl %s, %s: answered with another's result:\n%s", ttl, name, got.Body)
			}
		}
	}
}

// One tenant's success moves no other's window: ~last_success starts each
// from its own.
func TestAuthorizationContextsShareNoLastSuccess(t *testing.T) {
	target := newWindowTarget(t)
	c := tenantCollector(testutil.Collector("window", "text"))
	c.Request.Query = map[string]string{"from": "{{unix_ms~last_success(-1h)}}", "to": "{{unix_ms}}"}
	server := modeServer(t, c)
	server.logger = testutil.QuietLogger(t)
	path := probePath("window", target.URL+"/w", "")
	window := func(header http.Header) time.Duration {
		t.Helper()
		if r := probeOnce(t, server, path, header); r.Code != http.StatusOK {
			t.Fatalf("%d: %s", r.Code, r.Body)
		}
		asked := target.last(t, "/w")
		return time.Duration(asked[1]-asked[0]) * time.Millisecond
	}
	for name, header := range tenants {
		if got := window(header); got != time.Hour {
			t.Errorf("%s: its first window is %s long, want the fallback's hour: another's success moved it, and what is older is never read", name, got)
		}
	}
	for name, header := range tenants {
		if got := window(header); got >= time.Hour {
			t.Errorf("%s: its second window is %s long, want one from its own last success", name, got)
		}
	}
	// Nothing kept holds a credential.
	for key := range server.lastSuccesses.at {
		if strings.Contains(key, "token-of") {
			t.Errorf("the key of a last success holds a credential: %q", key)
		}
	}
}

// A script's state is its caller's: what a script kept of one tenant's
// answer is not in the state the next one's run reads.
func TestAuthorizationContextsShareNoScriptState(t *testing.T) {
	requirePython(t)
	testutil.CaptureLogs(t)
	target := testutil.Serving(t, "text/plain", "x")
	c := tenantCollector(pythonCollector("counted", `state["runs"] = state.get("runs", 0) + 1
metric(name="runs", value=state["runs"])`))
	c.Transform.State = true
	server := modeServer(t, c)
	path := probePath("counted", target.URL, "")
	for want := 1.0; want <= 2; want++ {
		for name, header := range tenants {
			r := probeOnce(t, server, path, header)
			if r.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", name, r.Code, r.Body)
			}
			if got := seriesValue(t, r.Body.String(), "runs"); got != want {
				t.Errorf("%s: run %v read a state of %v runs, another's", name, want, got-1)
			}
		}
	}
}

// What is kept beside the cache is told apart by everything a probe changes
// of what it reads, with no two joined alike, and by a static target's name,
// whose credential may be changed without its losing what it kept.
func TestWhatIsKeptBesideTheCacheIsKeyedByTheWholeRequest(t *testing.T) {
	body, other := "a", "b"
	overrides := map[string]fetch.RequestOverrides{
		"nothing":           {},
		"a method":          {Method: "POST"},
		"an empty path":     {PathSet: true},
		"a path":            {PathSet: true, Path: "/a"},
		"a body":            {Body: &body},
		"another body":      {Body: &other},
		"a message":         {Message: &body},
		"a parameter":       {Params: map[string]string{"param_a": "1"}},
		"two parameters":    {Params: map[string]string{"param_a": "1", "param_b": "2"}},
		"one joined of two": {Params: map[string]string{"param_a": "1\x00param_b=2\x00"}},
	}
	seen := map[string]string{}
	is := func(name, key string) {
		if was, ok := seen[key]; ok {
			t.Errorf("%s and %s have one key", name, was)
		}
		seen[key] = name
	}
	for name, o := range overrides {
		is(name, tripIdentity("c", nil, "t", o, nil))
	}
	is("another target", tripIdentity("c", nil, "u", fetch.RequestOverrides{}, nil))
	is("another collector", tripIdentity("d", nil, "t", fetch.RequestOverrides{}, nil))
	is("two values", tripIdentity("c", nil, "t", fetch.RequestOverrides{}, http.Header{"X-A": {"1", "2"}}))
	is("two headers", tripIdentity("c", nil, "t", fetch.RequestOverrides{}, http.Header{"X-A": {"1"}, "X-B": {"2"}}))
	one, two := &model.StaticTarget{Name: "one"}, &model.StaticTarget{Name: "two"}
	is("a static target", tripIdentity("c", one, "t", fetch.RequestOverrides{}, nil))
	is("another static target", tripIdentity("c", two, "t", fetch.RequestOverrides{}, nil))
	rotated := tripIdentity("c", one, "t", fetch.RequestOverrides{}, http.Header{"Authorization": {"Bearer new"}})
	if seen[rotated] != "a static target" {
		t.Error("a static target whose token was changed lost what it kept")
	}
}

// Nothing the exporter shows or logs of its cache, of the probes it
// answered from it or of what it keeps beside it holds a forwarded
// credential.
func TestCacheDiagnosticsShowNoCredential(t *testing.T) {
	const token, password, tenant = "s3cr3t-token-value", "s3cr3t-pass-value", "s3cr3t-key-value"
	target := testutil.Serving(t, "text/plain", "value=42\n")
	c := testutil.Collector("shown", "text")
	c.Request.ForwardAuthorization = true
	c.Request.ForwardHeaders = []string{"X-Api-Key"}
	c.Cache = model.CacheConfig{TTL: model.Duration(time.Hour), StaleIfError: model.Duration(time.Hour)}
	server, _ := newCacheTestServer(t, c)
	server.SetDebug(DebugFull)
	var log bytes.Buffer
	server.logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+password))
	path := probePath("shown", target.URL, "")
	down := probePath("shown", "http://127.0.0.1:1", "")
	for _, header := range []http.Header{
		{"Authorization": {"Bearer " + token}},
		{"Authorization": {basic}},
		{"X-Api-Key": {tenant}},
	} {
		probeOnce(t, server, path, header)
		probeOnce(t, server, path, header)
		probeOnce(t, server, down, header)
		if r := probeOnce(t, server, path+"&debug=true", header); r.Code != http.StatusOK {
			t.Fatalf("a debug probe: %d %s", r.Code, r.Body)
		}
	}
	shown := map[string]string{"the log": log.String()}
	for name, header := range map[string]http.Header{"text": nil, "HTML": {"Accept": {"text/html"}}, "JSON": {"Accept": {"application/json"}}} {
		for _, page := range []string{"/", "/collectors", "/collectors?collector=shown", "/endpoints", "/self-metrics", "/ready"} {
			shown[page+" as "+name] = probeOnce(t, server, page, header).Body.String()
		}
	}
	for _, header := range []http.Header{{"Authorization": {"Bearer " + token}}, {"X-Api-Key": {tenant}}} {
		shown["a debug report as "+header.Get("Authorization")] = probeOnce(t, server, path+"&debug=true", header).Body.String()
	}
	server.cache.mu.Lock()
	for key := range server.cache.entries {
		shown["the key "+key] = key
	}
	server.cache.mu.Unlock()
	for where, text := range shown {
		for _, secret := range []string{token, password, tenant, strings.TrimPrefix(basic, "Basic "), url.QueryEscape(basic)} {
			if strings.Contains(text, secret) {
				t.Errorf("%s holds %q", where, secret)
			}
		}
	}
}
