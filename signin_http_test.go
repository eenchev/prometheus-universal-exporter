//go:build !select_request_types || request_type_http

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// signInService is a service a user signs in at: its token endpoint exchanges
// the code c-1 once, for the challenge the browser was sent with, and answers
// answer. asked is the last exchange's form and its Basic credential.
type signInService struct {
	*httptest.Server
	mu        sync.Mutex
	challenge string
	asked     url.Values
	basic     string
}

func newSignInService(t *testing.T, answer string) *signInService {
	t.Helper()
	s := &signInService{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		s.mu.Lock()
		defer s.mu.Unlock()
		id, secret, _ := r.BasicAuth()
		s.asked, s.basic = r.PostForm, id+":"+secret
		digest := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("code") != "c-1" || base64.RawURLEncoding.EncodeToString(digest[:]) != s.challenge {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error": "invalid_grant", "error_description": "code c-9 is spent"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(s.Close)
	return s
}

// output is what a command has printed so far.
type output struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

// signInRun is a --login.authorize in progress: the URL it printed, its
// terminal and its exit status.
type signInRun struct {
	page     *url.URL
	terminal *io.PipeWriter
	out      *output
	logs     *output
	status   chan int
}

func startSignIn(t *testing.T, service *signInService, config string, flags ...string) *signInRun {
	t.Helper()
	args := append([]string{"--config.file=" + testutil.WriteFile(t, "config.yaml", config), "--login.authorize=car", "--login.authorize-url=https://sso.example/authorize?prompt=consent"}, flags...)
	o, status, ok := parseCommandLine(args, io.Discard, io.Discard)
	if !ok {
		t.Fatalf("the command line was refused with %d", status)
	}
	stdin, terminal := io.Pipe()
	t.Cleanup(func() { _ = terminal.Close() })
	run := &signInRun{terminal: terminal, out: &output{}, logs: &output{}, status: make(chan int, 1)}
	go func() { run.status <- runSignIn(o, stdin, run.out, slog.New(slog.NewJSONHandler(run.logs, nil)), nil) }()
	testutil.WaitFor(t, "the URL", func() bool { return strings.Contains(run.out.String(), "here.\n") || len(run.status) > 0 })
	printed := regexp.MustCompile(`(?m)^https://sso\.example/.*$`).FindString(run.out.String())
	page, err := url.Parse(printed)
	if err != nil || printed == "" {
		t.Fatalf("no URL in %q; %s", run.out, run.logs)
	}
	service.mu.Lock()
	service.challenge = page.Query().Get("code_challenge")
	service.mu.Unlock()
	run.page = page
	return run
}

func (r *signInRun) ended(t *testing.T) int {
	t.Helper()
	select {
	case status := <-r.status:
		return status
	case <-time.After(20 * time.Second):
		t.Fatalf("the sign-in has not ended: %s", r.out)
		return 0
	}
}

func signInConfig(t *testing.T, service *signInService, login string) (config, tokenFile string) {
	t.Helper()
	dir := t.TempDir()
	tokenFile = filepath.Join(dir, "refresh")
	secret := testutil.WriteFile(t, "secret", "s3cret&\n")
	return fmt.Sprintf(`collectors:
  - name: car
    request:
      type: http
      login:
        type: oauth2
        url: %s/token
        client_id: app
        client_secret_file: %s
        grant_type: refresh_token
        refresh_token_file: %s
        scopes: [read, offline_access]
%s    transform: {type: jq}
    metrics:
      - {name: car_up, expression: "1"}
`, service.URL, secret, tokenFile, login), tokenFile
}

// The browser comes back to the port the exporter listens on: the code is
// exchanged as the login asks its endpoint, and the refresh token is in the
// login's file, for the exporter's user alone, and printed nowhere.
func TestASignInInABrowserWritesTheRefreshToken(t *testing.T) {
	service := newSignInService(t, `{"access_token": "at", "refresh_token": "rt-1"}`)
	config, tokenFile := signInConfig(t, service, "        endpoint_params: {audience: https://api.example}\n")
	run := startSignIn(t, service, config)
	query := run.page.Query()
	for name, want := range map[string]string{"prompt": "consent", "response_type": "code", "client_id": "app", "scope": "read offline_access", "code_challenge_method": "S256"} {
		if query.Get(name) != want {
			t.Errorf("%s is %q in the URL, want %q", name, query.Get(name), want)
		}
	}
	back := query.Get("redirect_uri")
	if !regexp.MustCompile(`^http://127\.0\.0\.1:[1-9][0-9]*/$`).MatchString(back) {
		t.Fatalf("the redirect URL %q", back)
	}
	visit := func(query string) int {
		t.Helper()
		resp, err := http.Get(back + query)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	// Another page's request to the port does not end the sign-in.
	if a, b := visit("favicon.ico"), visit("?code=evil&state=guess"); a != http.StatusNotFound || b != http.StatusBadRequest {
		t.Errorf("other requests were answered %d and %d", a, b)
	}
	if status := visit("?code=c-1&state=" + url.QueryEscape(query.Get("state"))); status != http.StatusOK {
		t.Errorf("the answer was answered %d", status)
	}
	if status := run.ended(t); status != 0 {
		t.Fatalf("exit status %d: %s", status, run.logs)
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil || strings.TrimSpace(string(raw)) != "rt-1" {
		t.Fatalf("the file holds %q, %v", raw, err)
	}
	if info, err := os.Stat(tokenFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file's mode: %v, %v", info, err)
	}
	if said := run.out.String() + run.logs.String(); strings.Contains(said, "rt-1") || strings.Contains(said, "s3cret") || strings.Contains(said, "c-1") {
		t.Errorf("a secret was printed: %s", said)
	}
	if service.basic != "app:s3cret%26" || service.asked.Get("client_secret") != "" || service.asked.Get("audience") != "https://api.example" || service.asked.Get("redirect_uri") != back || service.asked.Get("grant_type") != "authorization_code" {
		t.Errorf("the exchange sent %v with %q", service.asked, service.basic)
	}
}

// With a redirect URL that is no address of this machine, the URL the browser
// ended at is pasted into the terminal; --login.token-file names another file.
func TestTheURLABrowserEndedAtIsPasted(t *testing.T) {
	service := newSignInService(t, `{"refresh_token": "rt-2"}`)
	config, tokenFile := signInConfig(t, service, "        auth_style: params\n")
	other := filepath.Join(t.TempDir(), "elsewhere")
	run := startSignIn(t, service, config, "--login.redirect-url=https://app.example/callback", "--login.token-file="+other)
	state := run.page.Query().Get("state")
	for _, line := range []string{"", "c-1", "https://app.example/callback?code=c-1&state=old", "https://app.example/callback?code=c-1&state=" + state} {
		_, _ = fmt.Fprintln(run.terminal, line)
	}
	if status := run.ended(t); status != 0 {
		t.Fatalf("exit status %d: %s", status, run.logs)
	}
	if raw, _ := os.ReadFile(other); string(raw) != "rt-2\n" {
		t.Errorf("the file holds %q", raw)
	}
	if _, err := os.Stat(tokenFile); err == nil {
		t.Error("the login's own file was written too")
	}
	for _, want := range []string{"That is not the URL the browser ended at", "its state is another"} {
		if !strings.Contains(run.out.String(), want) {
			t.Errorf("no %q in %s", want, run.out)
		}
	}
	if service.asked.Get("client_secret") != "s3cret&" {
		t.Errorf("the exchange sent %v", service.asked)
	}
}

// What goes wrong is said, and leaves the file as it was.
func TestASignInThatFailsSaysWhy(t *testing.T) {
	for name, tc := range map[string]struct{ answer, pasted, want string }{
		"refused":          {`{}`, "error=access_denied&error_description=the+user+said+no", "the service refused the sign-in: access_denied: the user said no"},
		"spent code":       {`{}`, "code=c-9", "answered HTTP status 400, invalid_grant: code *** is spent"},
		"no refresh token": {`{"access_token": "secret-at"}`, "code=c-1", "answered an access token and no refresh token; ask for offline access"},
		"no code":          {`{}`, "session=1", "the service's answer holds no code"},
	} {
		t.Run(name, func(t *testing.T) {
			service := newSignInService(t, tc.answer)
			config, tokenFile := signInConfig(t, service, "")
			if err := os.WriteFile(tokenFile, []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			run := startSignIn(t, service, config)
			_, _ = fmt.Fprintf(run.terminal, "%s?%s&state=%s\n", run.page.Query().Get("redirect_uri"), tc.pasted, run.page.Query().Get("state"))
			if status := run.ended(t); status != 1 || !strings.Contains(run.logs.String(), tc.want) || strings.Contains(run.logs.String(), "secret-at") {
				t.Errorf("exit status %d: %s\nwant %s", status, run.logs, tc.want)
			}
			if raw, _ := os.ReadFile(tokenFile); string(raw) != "old" {
				t.Errorf("the file holds %q", raw)
			}
		})
	}
}

// A sign-in that could not end well is refused before the user signs in.
func TestASignInIsCheckedBeforeItBegins(t *testing.T) {
	service := newSignInService(t, `{}`)
	config, _ := signInConfig(t, service, "")
	page := "--login.authorize-url=https://sso.example/authorize"
	for _, tc := range []struct {
		config, want string
		flags        []string
		status       int
	}{
		{config, "names the collector to sign in for", []string{page}, 2},
		{config, "needs --login.authorize-url", []string{"--login.authorize=car"}, 2},
		{config, "is not an https:// URL", []string{"--login.authorize=car", "--login.authorize-url=http://sso.example/"}, 2},
		{config, "has the port 0", []string{"--login.authorize=car", page, "--login.redirect-url=https://app.example:0/"}, 2},
		{config, "each does one thing and exits", []string{"--login.authorize=car", page, "--dry-run"}, 2},
		{config, `no collector \"bike\"`, []string{"--login.authorize=bike", page}, 1},
		{config, "the refresh token could not be written", []string{"--login.authorize=car", page, "--login.token-file=/nonexistent/refresh"}, 1},
		{strings.Replace(config, service.URL+"/token", "/token", 1), "is a path, which is another endpoint at each target", []string{"--login.authorize=car", page}, 1},
		{strings.NewReplacer("        grant_type: refresh_token\n", "", regexp.MustCompile(`(?m)^        refresh_token_file: .*\n`).FindString(config), "").Replace(config), "sends no refresh token", []string{"--login.authorize=car", page}, 1},
	} {
		var logs output
		args := append([]string{"--config.file=" + testutil.WriteFile(t, "config.yaml", tc.config)}, tc.flags...)
		if status := run(args, io.Discard, &logs); status != tc.status || !strings.Contains(logs.String(), tc.want) {
			t.Errorf("%v: exit status %d: %s\nwant %d, %s", tc.flags, status, logs.String(), tc.status, tc.want)
		}
	}
}
