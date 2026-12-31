//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Reloads on demand: POST /-/reload with --web.enable-lifecycle, and SIGHUP
// (lifecycle.go).

// reloadable is a server over a configuration file the test can rewrite, and
// optionally a static target file.
type reloadable struct {
	t       *testing.T
	path    string
	targets string
	manager *config.Manager
	server  *Server
	// ui is web.ui of every configuration written (setDebug).
	ui string
}

func newReloadable(t *testing.T, conf string, targets string) *reloadable {
	t.Helper()
	dir := t.TempDir()
	r := &reloadable{t: t, path: filepath.Join(dir, "config.yaml")}
	r.write(r.path, conf)
	cfg, err := config.Load(r.path)
	if err != nil {
		t.Fatal(err)
	}
	r.manager = config.NewManager(cfg, r.path, testutil.QuietLogger(t))
	r.manager.SetPythonPath("python3")
	if targets != "" {
		r.targets = filepath.Join(dir, "targets.yaml")
		r.write(r.targets, targets)
		// Read and checked as the exporter reads the file it starts with
		// (main.go), so the targets in force have what the check fills in,
		// their interval among it, and the same file read again by a reload
		// leaves every target as it was.
		file, err := config.LoadStaticTargets(r.targets)
		if err == nil {
			err = config.ValidateStaticTargets(file)
		}
		if err == nil {
			err = config.ValidateStaticTargetsAgainst(file, cfg)
		}
		if err != nil {
			t.Fatal(err)
		}
		r.manager.SetTargets(r.targets, file)
	}
	r.server = NewServer(r.manager, "python3", testutil.QuietLogger(t))
	return r
}

// setDebug turns debugging on in the configuration in force and in the file,
// and in what the test reloads later.
func (r *reloadable) setDebug(level DebugLevel) {
	r.t.Helper()
	body, err := os.ReadFile(r.path)
	if err != nil {
		r.t.Fatal(err)
	}
	r.ui = "{debug: " + level.String() + "}"
	r.write(r.path, string(body))
	r.server.SetDebug(level)
}

func (r *reloadable) write(path, body string) {
	r.t.Helper()
	if path == r.path && r.ui != "" {
		if after, found := strings.CutPrefix(body, "web:\n"); found {
			body = "web:\n  ui: " + r.ui + "\n" + after
		} else {
			body += "\nweb: {ui: " + r.ui + "}\n"
		}
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *reloadable) request(method string, header http.Header) *httptest.ResponseRecorder {
	r.t.Helper()
	request := httptest.NewRequest(method, "/-/reload", nil)
	maps.Copy(request.Header, header)
	recorder := httptest.NewRecorder()
	r.server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func (r *reloadable) reloads(result string) float64 {
	r.t.Helper()
	return seriesValue(r.t, selfMetrics(r.t, r.server), `http_exporter_config_reloads_total{file="config",result="`+result+`"}`)
}

func TestReloadEndpointNeedsTheLifecycleFlag(t *testing.T) {
	r := newReloadable(t, testutil.CollectorsDocument("first"), "")
	recorder := r.request(http.MethodPost, nil)
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "--web.enable-lifecycle") {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body)
	}
	if r.reloads("success") != 0 || r.reloads("failure") != 0 {
		t.Fatal("a refused request reloaded")
	}
}

func TestReloadEndpoint(t *testing.T) {
	r := newReloadable(t, testutil.CollectorsDocument("first"), "")
	r.server.SetLifecycle(true)

	if recorder := r.request(http.MethodGet, nil); recorder.Code != http.StatusMethodNotAllowed || recorder.Header().Get("Allow") != "POST, PUT" {
		t.Fatalf("GET: status=%d allow=%q", recorder.Code, recorder.Header().Get("Allow"))
	}

	// A new configuration is applied at once, with no watch.
	r.write(r.path, testutil.CollectorsDocument("first", "second"))
	recorder := r.request(http.MethodPost, nil)
	if recorder.Code != http.StatusOK || recorder.Body.String() != "configuration reloaded\n" {
		t.Fatalf("POST: status=%d body=%s", recorder.Code, recorder.Body)
	}
	if got := testutil.CollectorNames(r.manager.Get()); len(got) != 2 {
		t.Fatalf("collectors after reload: %v", got)
	}

	// An unchanged file is reloaded too, and PUT works as POST.
	if recorder := r.request(http.MethodPut, nil); recorder.Code != http.StatusOK {
		t.Fatalf("PUT: status=%d body=%s", recorder.Code, recorder.Body)
	}

	// A rejected one is answered 500 with the reason, and the previous one
	// stays in force.
	r.write(r.path, testutil.CollectorsDocument("dup", "dup"))
	recorder = r.request(http.MethodPost, nil)
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), `duplicate collector "dup"`) || !strings.Contains(recorder.Body.String(), "previous one stays in force") {
		t.Fatalf("rejected POST: status=%d body=%s", recorder.Code, recorder.Body)
	}
	if got := testutil.CollectorNames(r.manager.Get()); len(got) != 2 {
		t.Fatalf("a rejected reload replaced the configuration: %v", got)
	}
	if r.reloads("success") != 2 || r.reloads("failure") != 1 {
		t.Fatalf("reloads success=%v failure=%v", r.reloads("success"), r.reloads("failure"))
	}
}

// The static target file is reloaded with the configuration, and its
// rejection is reported.
func TestReloadEndpointCoversTheTargetFile(t *testing.T) {
	conf := strings.Replace(testutil.CollectorsDocument("text"), "collectors:", "otlp:\n  enabled: true\n  endpoint: http://collector.invalid/v1/metrics\ncollectors:", 1)
	targets := "interval: 1m\ntargets:\n  - name: one\n    collector: text\n    target: http://a.example\n"
	r := newReloadable(t, conf, targets)
	r.server.SetLifecycle(true)
	r.write(r.targets, targets+"  - name: two\n    collector: text\n    target: http://b.example\n")
	if recorder := r.request(http.MethodPost, nil); recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body)
	}
	if got := len(r.manager.StaticTargets()); got != 2 {
		t.Fatalf("targets after reload: %d", got)
	}
	r.write(r.targets, "interval: 1m\ntargets:\n  - name: one\n    collector: missing\n    target: http://a.example\n")
	recorder := r.request(http.MethodPost, nil)
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), "static target file") {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body)
	}
	if got := len(r.manager.StaticTargets()); got != 2 {
		t.Fatalf("a rejected target file replaced the targets: %d", got)
	}
}

// The endpoint is behind web.basic_auth like the others.
func TestReloadEndpointIsAuthenticated(t *testing.T) {
	conf := "web:\n  basic_auth:\n    enabled: true\n    username: exporter\n    password: secret\n" + testutil.CollectorsDocument("first")
	r := newReloadable(t, conf, "")
	r.server.SetLifecycle(true)
	if recorder := r.request(http.MethodPost, nil); recorder.Code != http.StatusUnauthorized {
		t.Fatalf("without credentials: %d", recorder.Code)
	}
	authorized := httptest.NewRequest(http.MethodPost, "/", nil)
	authorized.SetBasicAuth("exporter", "secret")
	if recorder := r.request(http.MethodPost, authorized.Header); recorder.Code != http.StatusOK {
		t.Fatalf("with credentials: %d %s", recorder.Code, recorder.Body)
	}
}

// SIGHUP reloads.
func TestSIGHUPReloads(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no SIGHUP on Windows")
	}
	r := newReloadable(t, testutil.CollectorsDocument("first"), "")
	r.write(r.path, testutil.CollectorsDocument("first", "second"))
	hup := ReloadSignals()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ReloadOn(ctx, hup, r.manager, testutil.QuietLogger(t))
	}()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	testutil.WaitFor(t, "SIGHUP to reload", func() bool { return len(r.manager.Get().Collectors) == 2 })
	cancel()
	<-done
}

// Reloads from every trigger at once do not interleave.
func TestConcurrentReloadsAreSerialized(t *testing.T) {
	r := newReloadable(t, testutil.CollectorsDocument("first"), "")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = r.manager.Reload(config.ReloadTriggerHTTP)
		}()
		go func() {
			defer wg.Done()
			_ = r.manager.Reload(config.ReloadTriggerSignal)
		}()
	}
	wg.Wait()
	if got := r.reloads("failure"); got != 0 {
		t.Fatalf("failures=%v", got)
	}
}

// A shutdown turns /ready to 503 at once, and leaves /health answering.
func TestBeginShutdownMakesTheExporterUnready(t *testing.T) {
	server, _ := newCacheTestServer(t, testutil.Collector("app", "text"))
	server.BeginShutdown()
	r := get(server, http.MethodGet, "/ready", "")
	if r.Code != http.StatusServiceUnavailable || !strings.Contains(r.Body.String(), "not ready: the exporter is shutting down") {
		t.Errorf("/ready: %d %q", r.Code, r.Body.String())
	}
	if r := get(server, http.MethodGet, "/health", ""); r.Code != http.StatusOK {
		t.Errorf("/health: %d", r.Code)
	}
}

// The landing page says that the last reload of a file was refused, until one
// is not, and leaves why to the log: the error may quote the file.
func TestTheLandingPageShowsARefusedReload(t *testing.T) {
	good, targets := testutil.CollectorsDocument("first"), "interval: 1m\ntargets:\n  - name: one\n    collector: first\n    target: http://a.example\n"
	r := newReloadable(t, good, targets)
	if strings.Contains(getPage(t, r.server, "/"), "efused") {
		t.Error("the page says a reload was refused before any")
	}
	r.write(r.path, good+"hunter2: 1\n")
	if err := r.manager.Reload(config.ReloadTriggerHTTP); err == nil {
		t.Fatal("an unknown key was accepted")
	}
	page := getPage(t, r.server, "/")
	requireContains(t, page, "Reload refused")
	requireContains(t, page, `<p class="banner error reload-refused">The configuration was refused when it was last reloaded, at <time datetime="`)
	if strings.Contains(page, "hunter2") {
		t.Error("the page quotes the refused file")
	}
	r.write(r.path, good)
	r.write(r.targets, "targets: 1\n")
	if err := r.manager.Reload(config.ReloadTriggerHTTP); err == nil {
		t.Fatal("a wrong static target file was accepted")
	}
	page = getPage(t, r.server, "/")
	requireContains(t, page, "The static target file was refused")
	if strings.Contains(page, "The configuration was refused") {
		t.Error("the page says the configuration is refused after it was reloaded")
	}
	r.write(r.targets, targets)
	if err := r.manager.Reload(config.ReloadTriggerHTTP); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(getPage(t, r.server, "/"), "efused") {
		t.Error("the page says a reload was refused after one that was not")
	}
}

// The landing page shows when the last reload put something in force and
// what it changed, and says when there has been none.
func TestTheLandingPageShowsTheLastReload(t *testing.T) {
	targets := "interval: 1m\ntargets:\n  - name: one\n    collector: first\n    target: http://a.example\n"
	r := newReloadable(t, testutil.CollectorsDocument("first", "second"), targets)
	requireContains(t, getPage(t, r.server, "/"), "Not reloaded since the exporter started.")
	r.write(r.path, testutil.CollectorsDocument("first", "third"))
	r.write(r.targets, targets+"  - name: two\n    collector: third\n    target: http://b.example\n")
	if err := r.manager.Reload(config.ReloadTriggerHTTP); err != nil {
		t.Fatal(err)
	}
	last, _ := r.manager.LastReload()
	page := getPage(t, r.server, "/")
	at := last.At.UTC().Format(time.RFC3339)
	requireContains(t, page, `Last reloaded at <time datetime="`+at+`">`+at+"</time>. It changed:")
	for _, row := range []string{
		`<tr><td class="what"><span class="pill">Collectors</span></td><td><span class="pill ok">added</span></td><td class="num">1</td><td class="names"><code>third</code> </td></tr>`,
		`<tr><td class="what"><span class="pill">Collectors</span></td><td><span class="pill error">removed</span></td><td class="num">1</td><td class="names"><code>second</code> </td></tr>`,
		`<tr><td class="what"><span class="pill">Static targets</span></td><td><span class="pill ok">added</span></td><td class="num">1</td><td class="names"><code>two</code> </td></tr>`,
	} {
		requireContains(t, page, row)
	}
	if strings.Contains(page, "collectors added: third") {
		t.Error("the page gives the changes as a sentence beside the table")
	}
	if strings.Contains(page, "Not reloaded") {
		t.Error("the page says there was no reload after one")
	}
	if err := r.manager.Reload(config.ReloadTriggerHTTP); err != nil {
		t.Fatal(err)
	}
	page = getPage(t, r.server, "/")
	requireContains(t, page, ": no changes.")
	if strings.Contains(page, `<table class="changes">`) {
		t.Error("a reload that changed nothing has a table")
	}
}

// The configuration card has two tabs: what the last reload changed, and
// what is in force, the collectors and static targets named. Before any
// reload the in-force tab is the one selected.
func TestTheLandingPageShowsWhatIsInForce(t *testing.T) {
	targets := "interval: 1m\ntargets:\n  - name: one\n    collector: first\n    target: http://a.example\n"
	r := newReloadable(t, testutil.CollectorsDocument("first", "second"), targets)
	page := getPage(t, r.server, "/")
	requireContains(t, page,
		`<button type="button" role="tab" id="config-tab-changes" aria-controls="config-changes" aria-selected="false" tabindex="-1">What changed</button>`,
		`<button type="button" role="tab" id="config-tab-in-force" aria-controls="config-in-force" aria-selected="true">In force</button>`,
		`<tr><td class="what"><span class="pill">Collectors</span></td><td class="num">2</td><td class="names"><code>first</code> <code>second</code> </td></tr>`,
		`<tr><td class="what"><span class="pill">Static targets</span></td><td class="num">1</td><td class="names"><code>one</code> </td></tr>`)
	if err := r.manager.Reload(config.ReloadTriggerHTTP); err != nil {
		t.Fatal(err)
	}
	requireContains(t, getPage(t, r.server, "/"), `aria-controls="config-changes" aria-selected="true">What changed</button>`)
}

// A list of the table names ten and counts the rest, with how many changed
// in all.
func TestTheLandingPageCountsTheChangesItDoesNotName(t *testing.T) {
	const head = "interval: 1m\ntargets:\n  - name: base\n    collector: first\n    target: http://a.example\n"
	r := newReloadable(t, testutil.CollectorsDocument("first"), head)
	var targets strings.Builder
	targets.WriteString(head)
	for i := range 13 {
		fmt.Fprintf(&targets, "  - name: t%02d\n    collector: first\n    target: http://a.example\n", i)
	}
	r.write(r.targets, targets.String())
	if err := r.manager.Reload(config.ReloadTriggerHTTP); err != nil {
		t.Fatal(err)
	}
	page, _, _ := strings.Cut(getPage(t, r.server, "/"), `id="config-in-force"`)
	requireContains(t, page, `<td class="what"><span class="pill">Static targets</span></td><td><span class="pill ok">added</span></td><td class="num">13</td>`)
	requireContains(t, page, `<code>t09</code> <span class="more">and 3 more</span></td>`)
	if strings.Contains(page, "<code>t10</code>") {
		t.Error("the page names more than ten of a list")
	}
}
