//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// get serves one request through the exporter's handler.
func get(server *Server, method, target, acceptEncoding string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, nil)
	if acceptEncoding != "" {
		request.Header.Set("Accept-Encoding", acceptEncoding)
	}
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	return recorder
}

func TestProbeMetricsAndSelfMetricsAreGzippedWhenAccepted(t *testing.T) {
	target := testutil.Serving(t, "text/plain", "value=42\n")
	server, _ := newCacheTestServer(t, testutil.Collector("app", "text"))
	probe := "/probe?collector=app&target=" + url.QueryEscape(target.URL)
	for _, path := range []string{probe, "/self-metrics"} {
		plain := get(server, http.MethodGet, path, "")
		if plain.Code != http.StatusOK || plain.Header().Get("Content-Encoding") != "" {
			t.Fatalf("%s without Accept-Encoding: %d, Content-Encoding %q", path, plain.Code, plain.Header().Get("Content-Encoding"))
		}
		if plain.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s: Vary %q, want Accept-Encoding", path, plain.Header().Get("Vary"))
		}
		zipped := get(server, http.MethodGet, path, "gzip, deflate, br")
		if zipped.Code != http.StatusOK || zipped.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s with gzip: %d, Content-Encoding %q", path, zipped.Code, zipped.Header().Get("Content-Encoding"))
		}
		if zipped.Header().Get("Vary") != "Accept-Encoding" || zipped.Header().Get("Content-Length") != "" {
			t.Errorf("%s with gzip: Vary %q, Content-Length %q", path, zipped.Header().Get("Vary"), zipped.Header().Get("Content-Length"))
		}
		if got, want := zipped.Header().Get("Content-Type"), plain.Header().Get("Content-Type"); got != want {
			t.Errorf("%s: Content-Type %q compressed, %q plain", path, got, want)
		}
		body := gunzip(t, zipped.Body.Bytes())
		if path == probe {
			if body != plain.Body.String() || !strings.Contains(body, "demo_value 42") {
				t.Errorf("the decompressed probe differs from the plain one:\n%s\n---\n%s", body, plain.Body.String())
			}
		} else if !strings.Contains(body, "http_exporter_") {
			t.Errorf("%s decompressed has no self-metrics:\n%s", path, body)
		}
		for _, refused := range []string{"gzip;q=0", "identity"} {
			if r := get(server, http.MethodGet, path, refused); r.Header().Get("Content-Encoding") != "" {
				t.Errorf("%s with Accept-Encoding %q was compressed", path, refused)
			}
		}
		if r := get(server, http.MethodHead, path, "gzip"); r.Header().Get("Content-Encoding") != "" {
			t.Errorf("HEAD %s was compressed", path)
		}
	}
}

func TestErrorAnswersAreGzippedToo(t *testing.T) {
	server, _ := newCacheTestServer(t, testutil.Collector("app", "text"))
	r := get(server, http.MethodGet, "/probe?target=http://127.0.0.1:1", "gzip")
	if r.Code != http.StatusBadRequest || r.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("status %d, Content-Encoding %q", r.Code, r.Header().Get("Content-Encoding"))
	}
	if body := gunzip(t, r.Body.Bytes()); !strings.Contains(body, "collector") {
		t.Errorf("the decompressed error is %q", body)
	}
	if !strings.HasPrefix(r.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("Content-Type %q", r.Header().Get("Content-Type"))
	}
}

// The pages are gzipped for a browser, and served as they are at
// --web.gzip-level=0.
func TestThePagesAreGzippedWhenAccepted(t *testing.T) {
	server, _ := newCacheTestServer(t, testutil.Collector("app", "text"))
	pages := []string{"/", "/collectors", "/endpoints", "/static-targets/status", "/static-targets/status?format=json", "/static-targets/status?format=fragment"}
	for _, path := range pages {
		r := get(server, http.MethodGet, path, "gzip, deflate, br")
		if r.Code != http.StatusOK || r.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s: %d, Content-Encoding %q", path, r.Code, r.Header().Get("Content-Encoding"))
		}
		if body := gunzip(t, r.Body.Bytes()); body == "" {
			t.Errorf("%s decompresses to nothing", path)
		}
		if plain := get(server, http.MethodGet, path, ""); plain.Header().Get("Content-Encoding") != "" || plain.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s without gzip: Content-Encoding %q, Vary %q", path, plain.Header().Get("Content-Encoding"), plain.Header().Get("Vary"))
		}
	}
	server.SetGzipLevel(0)
	for _, path := range pages {
		if r := get(server, http.MethodGet, path, "gzip"); r.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s was compressed at level 0", path)
		}
	}
}

func TestHealthAndReadyAreNeverGzipped(t *testing.T) {
	server, _ := newCacheTestServer(t, testutil.Collector("app", "text"))
	for _, path := range []string{"/health", "/ready"} {
		r := get(server, http.MethodGet, path, "gzip")
		if r.Code != http.StatusOK || r.Header().Get("Content-Encoding") != "" || strings.Contains(strings.Join(r.Header().Values("Vary"), ","), "Accept-Encoding") {
			t.Errorf("%s: %d, Content-Encoding %q, Vary %q", path, r.Code, r.Header().Get("Content-Encoding"), r.Header().Get("Vary"))
		}
	}
}

// The exporter's Basic Auth credential from files (webauth.go).

func webAuthServer(t *testing.T, auth *model.ExporterBasicAuth) (*Server, error) {
	t.Helper()
	cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}, Web: model.WebConfig{BasicAuth: auth}}
	if err := config.Validate(cfg); err != nil {
		return nil, err
	}
	return NewServer(config.NewManager(cfg, "", testutil.QuietLogger(t)), "python3", testutil.QuietLogger(t)), nil
}

func selfMetricsAs(t *testing.T, server *Server, username, password string) int {
	t.Helper()
	header := http.Header{}
	if username != "" || password != "" {
		r, _ := http.NewRequest(http.MethodGet, "/", nil)
		r.SetBasicAuth(username, password)
		header = r.Header
	}
	return probeOnce(t, server, "/self-metrics", header).Code
}

func TestExporterCredentialsFromFiles(t *testing.T) {
	dir := t.TempDir()
	username := testutil.WriteIn(t, dir, "username", "exporter\n")
	password := testutil.WriteIn(t, dir, "password", "  s3cret\n")
	server, err := webAuthServer(t, &model.ExporterBasicAuth{Enabled: true, UsernameFile: username, PasswordFile: password})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		user, password string
		want           int
	}{
		{"exporter", "s3cret", http.StatusOK},
		{"exporter", "wrong", http.StatusUnauthorized},
		{"other", "s3cret", http.StatusUnauthorized},
		{"", "", http.StatusUnauthorized},
	} {
		if got := selfMetricsAs(t, server, tc.user, tc.password); got != tc.want {
			t.Errorf("%q/%q: %d, want %d", tc.user, tc.password, got, tc.want)
		}
	}
	// /health and /ready stay open.
	if code := probeOnce(t, server, "/health", nil).Code; code != http.StatusOK {
		t.Fatalf("/health: %d", code)
	}

	// A rotated Secret is picked up by the next request.
	if err := os.WriteFile(password, []byte("rotated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Second)
	if err := os.Chtimes(password, later, later); err != nil {
		t.Fatal(err)
	}
	if got := selfMetricsAs(t, server, "exporter", "rotated"); got != http.StatusOK {
		t.Fatalf("the rotated password was refused: %d", got)
	}
	if got := selfMetricsAs(t, server, "exporter", "s3cret"); got != http.StatusUnauthorized {
		t.Fatalf("the old password still works: %d", got)
	}

	// A file that goes away refuses every request rather than letting it in.
	if err := os.Remove(password); err != nil {
		t.Fatal(err)
	}
	if got := selfMetricsAs(t, server, "exporter", "rotated"); got != http.StatusInternalServerError {
		t.Fatalf("a missing password file answered %d", got)
	}
}

// An inline username with a password file, as the chart's Secret mount is used.
func TestExporterPasswordFileWithInlineUsername(t *testing.T) {
	password := testutil.WriteIn(t, t.TempDir(), "password", "s3cret")
	server, err := webAuthServer(t, &model.ExporterBasicAuth{Enabled: true, Username: "exporter", PasswordFile: password})
	if err != nil {
		t.Fatal(err)
	}
	if got := selfMetricsAs(t, server, "exporter", "s3cret"); got != http.StatusOK {
		t.Fatalf("%d", got)
	}
}

func TestExporterCredentialValidation(t *testing.T) {
	dir := t.TempDir()
	password := testutil.WriteIn(t, dir, "password", "s3cret")
	empty := testutil.WriteIn(t, dir, "empty", "\n")
	missing := filepath.Join(dir, "missing")
	for name, tc := range map[string]struct {
		auth model.ExporterBasicAuth
		want string
	}{
		"both passwords":   {model.ExporterBasicAuth{Username: "u", Password: "p", PasswordFile: password}, "both password and password_file"},
		"both usernames":   {model.ExporterBasicAuth{Username: "u", UsernameFile: password, Password: "p"}, "both username and username_file"},
		"no password":      {model.ExporterBasicAuth{Username: "u"}, "requires a password or password_file"},
		"no username":      {model.ExporterBasicAuth{Password: "p"}, "requires a username or username_file"},
		"missing file":     {model.ExporterBasicAuth{Username: "u", PasswordFile: missing}, "web.basic_auth.password_file " + missing + " cannot be read"},
		"empty file":       {model.ExporterBasicAuth{Username: "u", PasswordFile: empty}, "web.basic_auth.password_file " + empty + " is empty"},
		"missing username": {model.ExporterBasicAuth{UsernameFile: missing, Password: "p"}, "web.basic_auth.username_file"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.auth.Enabled = true
			_, err := webAuthServer(t, &tc.auth)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want %q", err, tc.want)
			}
		})
	}
	// Disabled, nothing is required or read.
	if _, err := webAuthServer(t, &model.ExporterBasicAuth{PasswordFile: missing}); err != nil {
		t.Fatalf("a disabled basic_auth was checked: %v", err)
	}
}

// The exporter's own Basic username holds no colon: a client's credential
// ends the username at the first one (RFC 7617), so the username could never
// be presented and every request was refused as unauthorised. One written in
// web.basic_auth.username, and one in its username_file, is refused when the
// configuration loads, naming the key; a username file rotated to one later
// refuses every request with 500, as a file that cannot be read does, rather
// than with 401 to the right credential. A password may hold one.
func TestTheExportersOwnBasicUsernameWithAColonIsRefused(t *testing.T) {
	dir := t.TempDir()
	colon := testutil.WriteIn(t, dir, "colon", "admin:ops\n")
	for name, tc := range map[string]struct {
		auth model.ExporterBasicAuth
		want string
	}{
		"written":   {model.ExporterBasicAuth{Username: "admin:ops", Password: "p"}, `web.basic_auth.username holds a colon (":")`},
		"in a file": {model.ExporterBasicAuth{UsernameFile: colon, Password: "p"}, `web.basic_auth.username_file ` + colon + ` holds a colon (":")`},
	} {
		tc.auth.Enabled = true
		if _, err := webAuthServer(t, &tc.auth); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want %q", name, err, tc.want)
		}
	}
	username := testutil.WriteIn(t, dir, "username", "exporter\n")
	server, err := webAuthServer(t, &model.ExporterBasicAuth{Enabled: true, UsernameFile: username, Password: "s3:cret"})
	if err != nil {
		t.Fatal(err)
	}
	if got := selfMetricsAs(t, server, "exporter", "s3:cret"); got != http.StatusOK {
		t.Fatalf("a password with a colon was refused: %d", got)
	}
	if err := os.WriteFile(username, []byte("export:er\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Second)
	if err := os.Chtimes(username, later, later); err != nil {
		t.Fatal(err)
	}
	if got := selfMetricsAs(t, server, "export:er", "s3:cret"); got != http.StatusInternalServerError {
		t.Fatalf("a username file rotated to a colon answered %d", got)
	}
}

// passThroughServer is an exporter with one collector, pass, that passes a
// target's exposition through.
func passThroughServer(t *testing.T, exposition string) (server *Server, probe string) {
	t.Helper()
	target := testutil.Serving(t, "text/plain; version=0.0.4", exposition)
	c := testutil.Collector("pass", "")
	c.Transform.Type, c.Metrics, c.Limits.MaxResponseBytes, c.Limits.MaxMetrics = "prometheus", nil, 64<<20, 100000
	server, _ = newCacheTestServer(t, c)
	return server, "/probe?collector=pass&target=" + url.QueryEscape(target.URL)
}

// Without --web.gzip-level a probe's answer is compressed at gzip's fastest
// level, 1, rather than at its default, 6.
func TestAProbeIsGzippedAtTheFastestLevelByDefault(t *testing.T) {
	server, probe := passThroughServer(t, variedExposition())
	plain := get(server, http.MethodGet, probe, "")
	zipped := get(server, http.MethodGet, probe, "gzip")
	if plain.Code != http.StatusOK || zipped.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d, Content-Encoding %q: %.300s", plain.Code, zipped.Header().Get("Content-Encoding"), plain.Body.String())
	}
	if gunzip(t, zipped.Body.Bytes()) != plain.Body.String() {
		t.Fatal("the compressed answer does not decompress to the plain one")
	}
	if fastest := zippedAt(1, plain.Body.String()).Body.Len(); zipped.Body.Len() != fastest {
		t.Errorf("%d bytes compressed, level 1 makes %d (level 6 %d)", zipped.Body.Len(), fastest, zippedAt(6, plain.Body.String()).Body.Len())
	}
}

// At --web.gzip-level=0 /probe, the self-metrics and the static targets are
// answered as they are to a client that accepts gzip, with no
// Content-Encoding, and without Vary: Accept-Encoding, as nothing varies with
// it.
// Level 9 makes a smaller probe answer than level 1.
func TestGzipLevelZeroAnswersUncompressed(t *testing.T) {
	server, probe := passThroughServer(t, variedExposition())
	plain := get(server, http.MethodGet, probe, "").Body.String()
	server.SetGzipLevel(0)
	for _, path := range []string{probe, "/self-metrics", "/static-targets"} {
		r := get(server, http.MethodGet, path, "gzip, deflate, br")
		if r.Code != http.StatusOK || r.Header().Get("Content-Encoding") != "" || strings.Contains(strings.Join(r.Header().Values("Vary"), ","), "Accept-Encoding") {
			t.Fatalf("%s: %d, Content-Encoding %q, Vary %q", path, r.Code, r.Header().Get("Content-Encoding"), r.Header().Get("Vary"))
		}
		if path == probe && r.Body.String() != plain {
			t.Errorf("the probe's answer at level 0 is not the plain one")
		}
	}
	server.SetGzipLevel(1)
	fastest := get(server, http.MethodGet, probe, "gzip")
	server.SetGzipLevel(9)
	smallest := get(server, http.MethodGet, probe, "gzip")
	if gunzip(t, smallest.Body.Bytes()) != plain || gunzip(t, fastest.Body.Bytes()) != plain {
		t.Fatal("an answer does not decompress to the plain one")
	}
	if smallest.Body.Len() >= fastest.Body.Len() {
		t.Errorf("level 9 made %d bytes and level 1 %d", smallest.Body.Len(), fastest.Body.Len())
	}
}
