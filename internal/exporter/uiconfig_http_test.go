//go:build !select_request_types || request_type_http

package exporter

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// uiRig is an exporter of a configuration file whose web.ui a test rewrites
// and reloads.
type uiRig struct {
	t       *testing.T
	path    string
	rest    string
	manager *config.Manager
	server  *Server
	handler http.Handler
	logs    *bytes.Buffer
}

func newUIRig(t *testing.T, ui, rest string) *uiRig {
	t.Helper()
	r := &uiRig{t: t, rest: rest, logs: &bytes.Buffer{}}
	r.path = testutil.WriteFile(t, "config.yaml", ui+"\n"+rest)
	cfg, err := config.Load(r.path)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(r.logs, nil))
	r.manager = config.NewManager(cfg, r.path, logger)
	r.server = NewServer(r.manager, "python3", logger)
	r.handler = r.server.Handler()
	return r
}

func (r *uiRig) reload(ui string) {
	r.t.Helper()
	if err := os.WriteFile(r.path, []byte(ui+"\n"+r.rest), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := r.manager.Reload("test"); err != nil {
		r.t.Fatal(err)
	}
}

func (r *uiRig) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// want checks the status of each path, as "path status".
func (r *uiRig) want(what string, paths map[string]int) {
	r.t.Helper()
	for path, code := range paths {
		if got := r.get(path).Code; got != code {
			r.t.Errorf("%s: %s answered %d, want %d", what, path, got, code)
		}
	}
}

// Every reload applies web.ui to the handler that was made at the start:
// the pages go and come back, the debug tools with their level, and what is
// no page is served throughout.
func TestAReloadSwitchesThePagesAndTheDebugTools(t *testing.T) {
	r := newUIRig(t, "", testutil.MinimalConfig)
	pages := func(code int) map[string]int {
		return map[string]int{"/": code, "/collectors": code, "/endpoints": code, "/static-targets/status": code}
	}
	served := map[string]int{"/health": 200, "/ready": 200, "/self-metrics": 200, "/static-targets": 200, "/probe": 400, "/-/reload": 403}
	const tool, probe = "/debug/otlp", "/probe?collector=nobody&debug=true"
	for _, step := range []struct {
		ui                 string
		page, tools, debug int
	}{
		{"", 200, 404, 403},
		{"web: {ui: {enabled: false}}", 404, 404, 403},
		{"web: {ui: {enabled: false, debug: full}}", 404, 404, 403},
		{"web: {ui: {debug: edit}}", 200, 200, 403},
		{"web: {ui: {debug: full, status_refresh: 5m}}", 200, 200, 400},
		{"web: {ui: {debug: full, debug_until: 2020-01-02T03:04:05Z}}", 200, 404, 403},
		{"", 200, 404, 403},
	} {
		r.reload(step.ui)
		r.want(step.ui, pages(step.page))
		r.want(step.ui, served)
		r.want(step.ui, map[string]int{tool: step.tools, probe: step.debug})
		if refreshing := strings.Contains(r.get("/static-targets/status").Body.String(), `http-equiv="refresh" content="300"`); refreshing != strings.Contains(step.ui, "5m") {
			t.Errorf("%s: the status page refreshes every 5m: %v", step.ui, refreshing)
		}
	}
}

// debug_until switches debugging off with no reload and no request before.
func TestDebugUntilEndsDebuggingByItself(t *testing.T) {
	until := time.Now().Add(1500 * time.Millisecond).UTC()
	r := newUIRig(t, "web: {ui: {debug: full, debug_until: '"+until.Format(time.RFC3339Nano)+"'}}", testutil.MinimalConfig)
	r.want("before", map[string]int{"/debug/otlp": 200})
	time.Sleep(time.Until(until) + 10*time.Millisecond)
	r.want("after", map[string]int{"/debug/otlp": 404, "/": 200})
}

// dangerous is in force only from the start on: a reload that sets it gives
// full, also one that sets it again after another took it out or after it
// ended, and says so.
func TestAReloadCannotMakeDebuggingDangerous(t *testing.T) {
	const dangerous = "web: {ui: {debug: dangerous}}"
	refused := func(r *uiRig) bool { return strings.Contains(r.logs.String(), "dangerous was set by a reload") }

	r := newUIRig(t, "", testutil.MinimalConfig)
	r.reload(dangerous)
	if got := r.server.debugLevel(); got != DebugFull || !refused(r) {
		t.Errorf("a reload gave %s; logs:\n%s", got, r.logs)
	}

	r = newUIRig(t, dangerous, testutil.MinimalConfig)
	if got := r.server.debugLevel(); got != DebugDangerous || !strings.Contains(r.logs.String(), DebugDangerousWarning) {
		t.Errorf("the start gave %s; logs:\n%s", got, r.logs)
	}
	r.reload("web: {ui: {debug: dangerous, status_refresh: 30s}}")
	if got := r.server.debugLevel(); got != DebugDangerous || refused(r) {
		t.Errorf("a reload that kept it gave %s", got)
	}
	r.reload("web: {ui: {debug: edit}}")
	if got := r.server.debugLevel(); got != DebugEdit {
		t.Errorf("a reload to edit gave %s", got)
	}
	r.reload(dangerous)
	if got := r.server.debugLevel(); got != DebugFull || !refused(r) {
		t.Errorf("a reload that set it again gave %s", got)
	}

	for name, start := range map[string]string{
		"ended":     "web: {ui: {debug: dangerous, debug_until: 2020-01-02T03:04:05Z}}",
		"pages off": "web: {ui: {debug: dangerous, enabled: false}}",
	} {
		r = newUIRig(t, start, testutil.MinimalConfig)
		r.reload(dangerous)
		if got := r.server.debugLevel(); got != DebugFull {
			t.Errorf("%s at the start, a reload gave %s", name, got)
		}
	}
}

// In allocator mode without a cached bundle, the first bundle is what the
// exporter starts with.
func TestTheFirstBundleDecidesWhetherDebuggingIsDangerous(t *testing.T) {
	path := testutil.WriteFile(t, "config.yaml", "web: {ui: {debug: dangerous}}\n"+testutil.MinimalConfig)
	manager := config.NewAwaitingManager(path, testutil.QuietLogger(t))
	server := NewServer(manager, "python3", testutil.QuietLogger(t))
	if got := server.debugLevel(); got != DebugOff {
		t.Errorf("before the bundle: %s", got)
	}
	if err := manager.Reload("allocator"); err != nil {
		t.Fatal(err)
	}
	if got := server.debugLevel(); got != DebugDangerous {
		t.Errorf("after the first bundle: %s", got)
	}
}

// A reload of web.ui alone leaves the rest as it was: a cached answer is
// served on, a trip in progress ends and is counted in the same statistics,
// and no collector counts as changed.
func TestAReloadOfTheUIAloneDisturbsNothing(t *testing.T) {
	var trips atomic.Int64
	arrived, release := make(chan struct{}), make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(arrived)
			<-release
		}
		_, _ = w.Write([]byte(`{"v": ` + string(rune('0'+trips.Add(1))) + `}`))
	}))
	defer target.Close()
	r := newUIRig(t, "", "collectors:\n  - name: c\n    request: {type: http}\n    cache: {ttl: 1h}\n    transform: {type: jq}\n    metrics: [{name: v, expression: .v}]\n")
	if got := r.get("/probe?collector=c&target=" + target.URL).Body.String(); !strings.Contains(got, "v 1") {
		t.Fatalf("the first probe: %s", got)
	}
	slow := make(chan string)
	go func() { slow <- r.get("/probe?collector=c&target=" + target.URL + "/slow").Body.String() }()
	<-arrived
	before := r.server.followed.Load()
	for _, ui := range []string{"web: {ui: {debug: full}}", "web: {ui: {enabled: false}}", ""} {
		r.reload(ui)
	}
	close(release)
	if got := <-slow; !strings.Contains(got, "v 2") {
		t.Errorf("the probe in progress: %s", got)
	}
	for _, path := range []string{"", "/slow"} {
		r.get("/probe?collector=c&target=" + target.URL + path)
	}
	if got := trips.Load(); got != 2 {
		t.Errorf("%d trips; the reloads dropped a cached answer", got)
	}
	after := r.server.followed.Load()
	if after.defined["c"] != before.defined["c"] {
		t.Error("the collector counts as changed")
	}
	if last, _ := r.manager.LastReload(); last.Changes != "settings changed: web.ui" {
		t.Errorf("the reload says %q", last.Changes)
	}
}
