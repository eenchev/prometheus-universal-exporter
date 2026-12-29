//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// size reports how many tokens c keeps.
func (c *loginCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// freshLogins forgets every token and count kept, before and after the
// test, and gives the test a clock of its own, which it moves with the
// function returned.
func freshLogins(t *testing.T) (advance func(time.Duration)) {
	t.Helper()
	logins.reset()
	var offset atomic.Int64
	loginNow.Set(func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	t.Cleanup(func() {
		settleLogins(t)
		loginNow.Set(time.Now)
		logins.reset()
	})
	return func(d time.Duration) { offset.Add(int64(d)) }
}

// settleLogins waits for the logins still being made, which a request that
// gave up on one leaves running, so that none of them is still making its
// requests when the next test sets what requests read.
func settleLogins(t *testing.T) {
	t.Helper()
	logins.mu.Lock()
	var calls []*loginCall
	for _, e := range logins.entries {
		if e.call != nil {
			calls = append(calls, e.call)
		}
	}
	logins.mu.Unlock()
	for _, call := range calls {
		select {
		case <-call.done:
		case <-time.After(loginTimeout.Get() + 5*time.Second):
			t.Error("a login was still being made long after its deadline")
		}
	}
}

// loginCollector is an http collector logging in with l, validated.
func loginCollector(t *testing.T, l model.LoginConfig) *model.Collector {
	t.Helper()
	c := testutil.Collector("api", "text")
	c.Request.Login = &l
	if err := ValidateRequest(&c); err != nil {
		t.Fatal(err)
	}
	return &c
}

// secretFiles writes each secret to a file of its own and returns the
// field_files naming them.
func secretFiles(t *testing.T, secrets map[string]string) map[string]string {
	t.Helper()
	files := map[string]string{}
	for name, value := range secrets {
		files[name] = testutil.WriteFile(t, name, value+"\n")
	}
	return files
}

// loginServer is a target that answers its login at /login, with the body
// answer gives for the login's JSON body, and answers /data with value=1
// to a request carrying the header want gives, 401 otherwise.
type loginServer struct {
	*httptest.Server
	logins   atomic.Int64
	requests atomic.Int64
	mu       sync.Mutex
	bodies   []map[string]string
}

func newLoginServer(t *testing.T, answer func(w http.ResponseWriter, n int64), accepted func(r *http.Request) bool) *loginServer {
	t.Helper()
	s := &loginServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			n := s.logins.Add(1)
			var body map[string]string
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil {
				http.Error(w, "not a JSON login", http.StatusBadRequest)
				return
			}
			s.mu.Lock()
			s.bodies = append(s.bodies, body)
			s.mu.Unlock()
			answer(w, n)
		default:
			s.requests.Add(1)
			if !accepted(r) {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, "value=1")
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// tokenAnswer answers a login with the token tok<n>, the login's number,
// lasting expiresIn seconds when it is above 0.
func tokenAnswer(expiresIn int) func(w http.ResponseWriter, n int64) {
	return func(w http.ResponseWriter, n int64) {
		answer := map[string]any{"access_token": fmt.Sprintf("tok%d", n)}
		if expiresIn > 0 {
			answer["expires_in"] = expiresIn
		}
		_ = json.NewEncoder(w).Encode(answer)
	}
}

func bearer(token string) func(r *http.Request) bool {
	return func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+token }
}

// A json login posts its fields, those from files read and trimmed, reads
// the token with its jq expression and sends it as a bearer token; the
// token is kept, so a second request makes no second login, and a login
// is counted for the collector.
func TestJSONLoginSendsTheTokenFromTheBodyAndKeepsIt(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, tokenAnswer(3600), bearer("tok1"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", ExpiresIn: ".expires_in",
		Fields: map[string]string{"tenant": "acme"}, FieldFiles: secretFiles(t, map[string]string{"username": "metrics", "password": "s3cret"})})
	for range 2 {
		response, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("fetch: %v, %+v", err, response)
		}
	}
	if n := server.logins.Load(); n != 1 {
		t.Errorf("made %d logins for two requests, want 1: the token is kept", n)
	}
	want := map[string]string{"tenant": "acme", "username": "metrics", "password": "s3cret"}
	if fmt.Sprint(server.bodies[0]) != fmt.Sprint(want) {
		t.Errorf("the login posted %v, want %v", server.bodies[0], want)
	}
	if made, failed := logins.counts("api"); made != 1 || failed != 0 {
		t.Errorf("counted %d logins, %d failed; want 1 and 0", made, failed)
	}
}

// A token read from a header of the login's answer is sent in the header
// login.header names, after login.prefix; one read from a cookie the login
// sets is sent back as that cookie, and lasts as long as the cookie's
// Max-Age.
func TestJSONLoginTakesTheTokenFromAHeaderOrACookie(t *testing.T) {
	advance := freshLogins(t)
	empty := ""
	header := newLoginServer(t, func(w http.ResponseWriter, n int64) {
		w.Header().Set("X-Subject-Token", fmt.Sprintf("subject%d", n))
		w.WriteHeader(http.StatusCreated)
	}, func(r *http.Request) bool {
		return r.Header.Get("X-Auth-Token") == "subject1" && r.Header.Get("Authorization") == ""
	})
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", TokenHeader: "x-subject-token", Header: "X-Auth-Token", Prefix: &empty, FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	if response, err := FetchCollector(context.Background(), header.URL+"/data", c, RequestOverrides{}, nil); err != nil || response.StatusCode != http.StatusOK {
		t.Errorf("token from a header: %v, %+v", err, response)
	}

	cookie := newLoginServer(t, func(w http.ResponseWriter, n int64) {
		http.SetCookie(w, &http.Cookie{Name: "other", Value: "x"})
		// A session of before is deleted first, as PHP does.
		http.SetCookie(w, &http.Cookie{Name: "SESSION", Value: "deleted", Expires: time.Unix(1, 0), MaxAge: -1})
		http.SetCookie(w, &http.Cookie{Name: "SESSION", Value: "deleted", Expires: time.Unix(1, 0)})
		http.SetCookie(w, &http.Cookie{Name: "SESSION", Value: fmt.Sprintf("s%d", n), MaxAge: 600})
	}, func(r *http.Request) bool {
		session, err := r.Cookie("SESSION")
		return err == nil && strings.HasPrefix(session.Value, "s") && r.Header.Get("Authorization") == ""
	})
	c = loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", TokenCookie: "SESSION", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	for range 2 {
		if response, err := FetchCollector(context.Background(), cookie.URL+"/data", c, RequestOverrides{}, nil); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("token from a cookie: %v, %+v", err, response)
		}
	}
	if n := cookie.logins.Load(); n != 1 {
		t.Errorf("made %d cookie logins, want 1", n)
	}
	// Ten minutes less a tenth of them, and the session is fetched again.
	advance(9*time.Minute + time.Second)
	if _, err := FetchCollector(context.Background(), cookie.URL+"/data", c, RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if n := cookie.logins.Load(); n != 2 {
		t.Errorf("made %d cookie logins once the cookie's Max-Age was nearly over, want 2", n)
	}
}

// A cookie the login's answer sets and then deletes is no token, whether the
// deletion has an empty value or another: the login fails, and the deleted
// session is not sent.
func TestJSONLoginTakesNoTokenFromACookieDeletedAfterwards(t *testing.T) {
	for name, deletion := range map[string]string{
		"empty with Max-Age=0": "SESSION=; Max-Age=0",
		"empty alone":          "SESSION=",
		"a value that expired": "SESSION=deleted; Expires=Thu, 01 Jan 1970 00:00:00 GMT",
	} {
		t.Run(name, func(t *testing.T) {
			freshLogins(t)
			server := newLoginServer(t, func(w http.ResponseWriter, _ int64) {
				w.Header().Add("Set-Cookie", "SESSION=old-token; Max-Age=600")
				w.Header().Add("Set-Cookie", deletion)
			}, func(*http.Request) bool { return true })
			c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", TokenCookie: "SESSION", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
			if _, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), "the login's answer sets no cookie SESSION") {
				t.Errorf("err=%v, want the deleted cookie to be none", err)
			}
			if n := server.requests.Load(); n != 0 {
				t.Errorf("%d requests were sent with a deleted session", n)
			}
		})
	}
}

// A token is fetched again before it expires: at 100 seconds, 30 seconds
// before, since a tenth of its life is less. A login that fails then, while
// the token has not expired, leaves the token in use and is counted as a
// failure; once it has expired, a failing login fails the request in the
// login stage.
func TestALoginIsMadeAgainBeforeTheTokenExpires(t *testing.T) {
	advance := freshLogins(t)
	var failing atomic.Bool
	server := newLoginServer(t, func(w http.ResponseWriter, n int64) {
		if failing.Load() {
			http.Error(w, "the login service is down", http.StatusServiceUnavailable)
			return
		}
		tokenAnswer(100)(w, n)
	}, func(r *http.Request) bool { return strings.HasPrefix(r.Header.Get("Authorization"), "Bearer tok") })
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: server.URL + "/login", Token: ".access_token", ExpiresIn: ".expires_in", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	get := func() error {
		_, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil)
		return err
	}
	if err := get(); err != nil {
		t.Fatal(err)
	}
	advance(69 * time.Second)
	if err := get(); err != nil || server.logins.Load() != 1 {
		t.Fatalf("at 69s: %v, %d logins; want the token kept", err, server.logins.Load())
	}
	advance(2 * time.Second)
	if err := get(); err != nil || server.logins.Load() != 2 {
		t.Fatalf("at 71s: %v, %d logins; want a second login, 30s before the token expires", err, server.logins.Load())
	}
	failing.Store(true)
	advance(71 * time.Second)
	if err := get(); err != nil {
		t.Fatalf("a failed refresh with the token still valid: %v; want the token kept in use", err)
	}
	if made, failed := logins.counts("api"); made != 3 || failed != 1 {
		t.Errorf("counted %d logins, %d failed; want 3 and 1", made, failed)
	}
	advance(30 * time.Second)
	err := get()
	var stage *StageError
	if err == nil || !errors.As(err, &stage) || stage.Stage != "login" || !strings.Contains(err.Error(), "HTTP status 503") {
		t.Errorf("a failed login with the token expired: %v; want a login stage failure naming the status", err)
	}
}

// A target that answers 401 has the token dropped and the request sent
// once more with a new one, whatever retry.attempts says, POST included;
// one that refuses the new token too is answered with its 401, and no third
// request is sent.
func TestA401IsAnsweredWithOneNewLogin(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, tokenAnswer(0), bearer("tok2"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	testutil.EditCollectorOwn(c, func(r *HTTPConfig) { r.Method = http.MethodPost })
	response, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("fetch: %v, %+v", err, response)
	}
	if server.logins.Load() != 2 || server.requests.Load() != 2 {
		t.Errorf("made %d logins and %d requests, want 2 of each", server.logins.Load(), server.requests.Load())
	}

	logins.reset()
	refusing := newLoginServer(t, tokenAnswer(0), func(*http.Request) bool { return false })
	response, err = FetchCollector(context.Background(), refusing.URL+"/data", c, RequestOverrides{}, nil)
	if err != nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("fetch: %v, %+v; want the 401", err, response)
	}
	if refusing.logins.Load() != 2 || refusing.requests.Load() != 2 {
		t.Errorf("made %d logins and %d requests of a target refusing every token, want 2 of each", refusing.logins.Load(), refusing.requests.Load())
	}
}

// A login that fails fails the request in the login stage, saying the
// status and the start of the answer, with what reads as a credential
// masked; the secrets the login sent are never in the error.
func TestAFailedLoginSaysWhyWithoutTheSecrets(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, func(w http.ResponseWriter, _ int64) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error": "locked", "password": "hunter2-echoed"}`)
	}, func(*http.Request) bool { return true })
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"username": "metrics-user", "password": "hunter2-echoed"})})
	_, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil)
	var stage *StageError
	if err == nil || !errors.As(err, &stage) || stage.Stage != "login" {
		t.Fatalf("got %v, want a login stage failure", err)
	}
	if !strings.Contains(err.Error(), "HTTP status 403") || !strings.Contains(err.Error(), "locked") {
		t.Errorf("the error %q does not say the status and the answer", err)
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "metrics-user") {
		t.Errorf("the error %q holds a secret of the login", err)
	}
	if server.requests.Load() != 0 {
		t.Error("the target was asked though the login failed")
	}
	// A token expression that fails says so without quoting what gojq
	// would: the answer's values.
	logins.reset()
	leaky := newLoginServer(t, func(w http.ResponseWriter, _ int64) {
		_, _ = io.WriteString(w, `{"access_token": "do-not-show-me"}`)
	}, func(*http.Request) bool { return true })
	c = loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token.value", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	_, err = FetchCollector(context.Background(), leaky.URL+"/data", c, RequestOverrides{}, nil)
	if err == nil || strings.Contains(err.Error(), "do-not-show-me") {
		t.Errorf("a token expression that fails: %v; want an error without the answer's values", err)
	}
}

// A login follows no redirect, and a redirect is named as one.
func TestALoginFollowsNoRedirect(t *testing.T) {
	freshLogins(t)
	other, elsewhere := testutil.CountedTarget(t, http.StatusOK, "", "")
	server := newLoginServer(t, func(w http.ResponseWriter, _ int64) {
		w.Header().Set("Location", other.URL+"/login")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}, func(*http.Request) bool { return true })
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	c.Request.FollowRedirects = true
	_, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "redirect 307") {
		t.Errorf("got %v, want the redirect named", err)
	}
	if elsewhere.Load() != 0 {
		t.Error("the login followed the redirect")
	}
}

// Requests that need a token while it is being fetched wait for the one
// login.
func TestConcurrentRequestsShareOneLogin(t *testing.T) {
	freshLogins(t)
	release := make(chan struct{})
	server := newLoginServer(t, func(w http.ResponseWriter, n int64) {
		<-release
		tokenAnswer(0)(w, n)
	}, bearer("tok1"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			response, err := FetchCollector(ctx, server.URL+"/data", c, RequestOverrides{}, nil)
			if err == nil && response.StatusCode != http.StatusOK {
				err = fmt.Errorf("status %d", response.StatusCode)
			}
			errs <- err
		})
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if n := server.logins.Load(); n != 1 {
		t.Errorf("made %d logins for 20 requests at once, want 1", n)
	}
}

// A relative login URL is resolved against each target, which is logged
// in to on its own; an absolute one goes where it says, held to the
// collector's denied_targets as a target is, and refused as a login, not
// as the target.
func TestALoginURLIsResolvedAgainstTheTargetAndHeldToThePolicy(t *testing.T) {
	freshLogins(t)
	first := newLoginServer(t, tokenAnswer(0), bearer("tok1"))
	second := newLoginServer(t, tokenAnswer(0), bearer("tok1"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	for _, server := range []*loginServer{first, second} {
		if response, err := FetchCollector(context.Background(), "http://user:pass@"+strings.TrimPrefix(server.URL, "http://")+"/data?x=1", c, RequestOverrides{}, nil); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("fetch: %v, %+v", err, response)
		}
	}
	if first.logins.Load() != 1 || second.logins.Load() != 1 {
		t.Errorf("logged in %d and %d times, want once to each target", first.logins.Load(), second.logins.Load())
	}

	logins.reset()
	target := testutil.Serving(t, "", "value=1")
	denied := testutil.Collector("api", "text")
	denied.Request.Login = &model.LoginConfig{Type: "json", URL: "http://idp.invalid/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})}
	denied.Request.DeniedTargets = []string{"idp.invalid"}
	if err := ValidateRequest(&denied); err != nil {
		t.Fatal(err)
	}
	_, err := FetchCollector(context.Background(), target.URL, &denied, RequestOverrides{}, nil)
	var stage *StageError
	if err == nil || !errors.As(err, &stage) || stage.Stage != "login" || errors.Is(err, ErrTargetRefused) || !strings.Contains(err.Error(), "idp.invalid") {
		t.Errorf("got %v, want a login stage failure for the refused login URL, not the target's refusal", err)
	}
}

// A login is made with login.tls, or the collector's tls, never with the
// insecure_skip_verify a probe or a static target sets for the target.
func TestALoginIgnoresTheProbesInsecureSkipVerify(t *testing.T) {
	freshLogins(t)
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { tokenAnswer(0)(w, 1) }))
	defer idp.Close()
	target := testutil.Serving(t, "", "value=1")
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: idp.URL + "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	insecure := true
	_, err := FetchCollector(context.Background(), target.URL, c, RequestOverrides{InsecureSkipVerify: &insecure}, nil)
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("got %v, want the login refused for the server's certificate", err)
	}
	c.Request.Login.TLS = &model.TLSConfig{InsecureSkipVerify: true}
	logins.reset()
	if _, err := FetchCollector(context.Background(), target.URL, c, RequestOverrides{}, nil); err != nil {
		t.Errorf("with login.tls.insecure_skip_verify: %v", err)
	}
}

// An oauth2 login asks the token endpoint with the client credentials
// grant: the client's id and secret as a Basic credential by default, as
// form parameters with auth_style params, with the scopes and the endpoint
// parameters, and the token is kept for its expires_in.
func TestOAuth2LoginUsesTheClientCredentialsGrant(t *testing.T) {
	for _, style := range []string{"", "params"} {
		t.Run("auth_style="+style, func(t *testing.T) {
			advance := freshLogins(t)
			var tokens atomic.Int64
			var problems []string
			var mu sync.Mutex
			problem := func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				problems = append(problems, fmt.Sprintf(format, args...))
			}
			idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := tokens.Add(1)
				if err := r.ParseForm(); err != nil {
					problem("%v", err)
				}
				user, pass, basic := r.BasicAuth()
				switch style {
				case "params":
					if basic || r.PostForm.Get("client_id") != "exporter" || r.PostForm.Get("client_secret") != "very-secret" {
						problem("params style: basic %v, form %v", basic, r.PostForm)
					}
				default:
					if user != "exporter" || pass != "very-secret" || r.PostForm.Get("client_secret") != "" {
						problem("header style: %q %q, form %v", user, pass, r.PostForm)
					}
				}
				if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("scope") != "metrics:read admin" || r.PostForm.Get("audience") != "api" {
					problem("form %v", r.PostForm)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"access_token": "at%d", "token_type": "Bearer", "expires_in": 300}`, n)
			}))
			defer idp.Close()
			var refuseFirst atomic.Bool
			refuseFirst.Store(true)
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer at1" && refuseFirst.Load() {
					refuseFirst.Store(false)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer at") {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, "value=1")
			}))
			defer target.Close()
			files := secretFiles(t, map[string]string{"secret": "very-secret"})
			c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: idp.URL + "/oauth/token", ClientID: "exporter", ClientSecretFile: files["secret"],
				Scopes: []string{"metrics:read", "admin"}, EndpointParams: map[string]string{"audience": "api"}, AuthStyle: style})
			for range 2 {
				if response, err := FetchCollector(context.Background(), target.URL, c, RequestOverrides{}, nil); err != nil || response.StatusCode != http.StatusOK {
					t.Fatalf("fetch: %v, %+v", err, response)
				}
			}
			if n := tokens.Load(); n != 2 {
				t.Errorf("asked for %d tokens, want 2: one, and one more after the target's 401", n)
			}
			advance(271 * time.Second)
			if _, err := FetchCollector(context.Background(), target.URL, c, RequestOverrides{}, nil); err != nil {
				t.Fatal(err)
			}
			if n := tokens.Load(); n != 3 {
				t.Errorf("asked for %d tokens once 30s of the token's 300 were left, want 3", n)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, p := range problems {
				t.Error(p)
			}
		})
	}
}

// A token endpoint that refuses the client fails the request in the login
// stage with its status and RFC 6749 error code, and without the secret.
func TestAFailedOAuth2LoginSaysWhy(t *testing.T) {
	freshLogins(t)
	idp := testutil.Target(t, http.StatusUnauthorized, "application/json", `{"error": "invalid_client", "error_description": "client authentication failed"}`)
	files := secretFiles(t, map[string]string{"secret": "very-secret"})
	c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: idp.URL, ClientID: "exporter", ClientSecretFile: files["secret"]})
	_, err := FetchCollector(context.Background(), "http://127.0.0.1:1", c, RequestOverrides{}, nil)
	var stage *StageError
	if err == nil || !errors.As(err, &stage) || stage.Stage != "login" || !strings.Contains(err.Error(), "401, invalid_client: client authentication failed") || strings.Contains(err.Error(), "very-secret") {
		t.Errorf("got %v, want a login failure with the status and the code, without the secret", err)
	}
	if made, failed := logins.counts("api"); made != 1 || failed != 1 {
		t.Errorf("counted %d logins, %d failed; want 1 and 1", made, failed)
	}
}

// A static target's own credential in the login's header is sent instead,
// and no login is made; a static target's login replaces the collector's.
func TestAStaticTargetsCredentialOrLoginReplacesTheCollectors(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, tokenAnswer(0), func(r *http.Request) bool {
		return r.Header.Get("Authorization") == "Bearer own" || r.Header.Get("Authorization") == "Bearer tok1"
	})
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "http://login.invalid/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	target := model.StaticTarget{Name: "a", Collector: "api", Target: server.URL + "/data", Request: model.TargetRequestConfig{BearerToken: "own"}}
	headers, err := TargetHeaders(&target)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := FetchCollector(context.Background(), target.Target, c, TargetOverrides(&target), headers); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("a target with its own bearer token: %v, %+v", err, response)
	}
	target = model.StaticTarget{Name: "b", Collector: "api", Target: server.URL + "/data", Request: model.TargetRequestConfig{Login: &model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "q"})}}}
	if err := CheckTargetRequest(&target, c); err != nil {
		t.Fatal(err)
	}
	if response, err := FetchCollector(context.Background(), target.Target, c, TargetOverrides(&target), nil); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("a target with its own login: %v, %+v", err, response)
	}
	if server.logins.Load() != 1 || server.bodies[0]["password"] != "q" {
		t.Errorf("logged in %d times with %v, want once with the target's login", server.logins.Load(), server.bodies)
	}
}

// What a login block may not say is refused when the configuration loads,
// naming the collector and the key, and never showing a secret.
func TestALoginBlockIsCheckedWhenItLoads(t *testing.T) {
	files := map[string]string{"password": "/run/secrets/password"}
	json := func(change func(l *model.LoginConfig)) model.LoginConfig {
		l := model.LoginConfig{Type: "json", URL: "/login", Token: ".token", FieldFiles: files}
		change(&l)
		return l
	}
	oauth := func(change func(l *model.LoginConfig)) model.LoginConfig {
		l := model.LoginConfig{Type: "oauth2", URL: "https://idp.example/token", ClientID: "x", ClientSecretFile: "/run/secrets/client"}
		change(&l)
		return l
	}
	for _, tc := range []struct {
		login   model.LoginConfig
		request func(r *model.RequestConfig)
		want    string
	}{
		{json(func(l *model.LoginConfig) { l.Type = "" }), nil, "has no type"},
		{json(func(l *model.LoginConfig) { l.Type = "form" }), nil, `type is "form"`},
		{json(func(l *model.LoginConfig) { l.URL = "" }), nil, "url is required"},
		{json(func(l *model.LoginConfig) { l.URL = "https://user:pw@idp.example/login" }), nil, "holds credentials"},
		{json(func(l *model.LoginConfig) { l.URL = "//idp.example/login" }), nil, "names a host without a scheme"},
		{json(func(l *model.LoginConfig) { l.URL = "/login/{{param_x}}" }), nil, "has a placeholder"},
		{json(func(l *model.LoginConfig) { l.URL = "ftp://idp.example/login" }), nil, `the scheme "ftp"`},
		{json(func(l *model.LoginConfig) { l.URL = "http://idp.example/login" }), func(r *model.RequestConfig) { r.AllowedSchemes = []string{"https"} }, "http"},
		{json(func(l *model.LoginConfig) { l.TokenHeader = "X-Token" }), nil, "sets 2 of token, token_header and token_cookie"},
		{json(func(l *model.LoginConfig) { l.Token = "" }), nil, "sets 0 of token"},
		{json(func(l *model.LoginConfig) { l.Token = ".[" }), nil, "does not compile"},
		{json(func(l *model.LoginConfig) { l.FieldFiles = nil }), nil, "has no field_files"},
		{json(func(l *model.LoginConfig) { l.Fields = map[string]string{"password": "x"} }), nil, `the field "password" in both`},
		{json(func(l *model.LoginConfig) { l.ClientID = "x" }), nil, "sets client_id, which a login of type json does not take"},
		{json(func(l *model.LoginConfig) { l.Header = "X-Tenant" }), nil, "does not read as a credential's name"},
		{json(func(l *model.LoginConfig) { l.Header = "Bad Header" }), nil, "is not a header name"},
		{json(func(l *model.LoginConfig) { l.Token, l.TokenCookie, l.Header = "", "SID", "X-Auth" }), nil, "sets token_cookie and header"},
		{json(func(l *model.LoginConfig) { l.TTL = -1 }), nil, "ttl must not be negative"},
		{json(func(*model.LoginConfig) {}), func(r *model.RequestConfig) { r.BearerTokenFile = "/run/token" }, "which both send Authorization"},
		{json(func(*model.LoginConfig) {}), func(r *model.RequestConfig) { r.Headers = map[string]string{"authorization": "x"} }, "sets request.headers authorization"},
		{oauth(func(l *model.LoginConfig) { l.ClientIDFile = "/run/id" }), nil, "exactly one of client_id and client_id_file"},
		{oauth(func(l *model.LoginConfig) { l.ClientSecretFile = "" }), nil, "needs client_secret_file"},
		{oauth(func(l *model.LoginConfig) { l.EndpointParams = map[string]string{"grant_type": "password"} }), nil, "sets grant_type"},
		{oauth(func(l *model.LoginConfig) { l.Scopes = []string{"a b"} }), nil, "is no scope"},
		{oauth(func(l *model.LoginConfig) { l.AuthStyle = "auto" }), nil, `auth_style is "auto"`},
		{oauth(func(l *model.LoginConfig) { l.Token = ".x" }), nil, "sets token, which a login of type oauth2 does not take"},
		{oauth(func(l *model.LoginConfig) { l.GrantType = "password" }), nil, `grant_type is "password"; it is client_credentials, the default, or refresh_token`},
		{oauth(func(l *model.LoginConfig) { l.GrantType = "refresh_token" }), nil, "needs refresh_token_file with grant_type: refresh_token"},
		{oauth(func(l *model.LoginConfig) { l.RefreshTokenFile = "/run/refresh" }), nil, "sets refresh_token_file with the client credentials grant"},
		{oauth(func(l *model.LoginConfig) { l.GrantType, l.RefreshTokenFile = "client_credentials", "/run/refresh" }), nil, "sets refresh_token_file with the client credentials grant"},
		{oauth(func(l *model.LoginConfig) {
			l.GrantType, l.RefreshTokenFile, l.ClientSecretFile, l.AuthStyle = "refresh_token", "/run/refresh", "", "header"
		}), nil, "sets auth_style: header without client_secret_file"},
		{oauth(func(l *model.LoginConfig) {
			l.GrantType, l.RefreshTokenFile, l.EndpointParams = "refresh_token", "/run/refresh", map[string]string{"refresh_token": "x"}
		}), nil, "endpoint_params sets refresh_token, which the grant sets itself"},
		{oauth(func(l *model.LoginConfig) { l.KeepFile = "/var/lib/login.json" }), nil, "sets keep_file with the client credentials grant"},
		{oauth(func(l *model.LoginConfig) {
			l.GrantType, l.RefreshTokenFile, l.KeepFile = "refresh_token", "/run/refresh", "login.json"
		}), nil, `keep_file "login.json" is not an absolute path`},
		{oauth(func(l *model.LoginConfig) {
			l.GrantType, l.RefreshTokenFile, l.KeepFile = "refresh_token", "/run/refresh", "/run/./refresh"
		}), nil, "keep_file is the refresh_token_file"},
		{json(func(l *model.LoginConfig) { l.GrantType = "refresh_token" }), nil, "sets grant_type, which a login of type json does not take"},
		{json(func(l *model.LoginConfig) { l.RefreshTokenFile = "/run/refresh" }), nil, "sets refresh_token_file, which a login of type json does not take"},
	} {
		c := testutil.Collector("api", "text")
		login := tc.login
		c.Request.Login = &login
		if tc.request != nil {
			tc.request(&c.Request)
		}
		err := ValidateRequest(&c)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), `collector "api"`) {
			t.Errorf("%+v: got %v, want %q", tc.login, err, tc.want)
		}
	}
	// A login sent in a header of its own may stand beside a Basic
	// credential, which goes in Authorization.
	c := testutil.Collector("api", "text")
	c.Request.Login = &model.LoginConfig{Type: "json", URL: "/login", Token: ".token", FieldFiles: files, Header: "X-Auth-Token"}
	c.Request.BasicAuth = &model.BasicAuth{UsernameFile: "/run/u", PasswordFile: "/run/p"}
	if err := ValidateRequest(&c); err != nil {
		t.Errorf("a login in X-Auth-Token beside basic_auth: %v", err)
	}
	// A static target's login is held to the same, and to its own
	// credentials.
	target := model.StaticTarget{Name: "t", Collector: "api", Target: "http://a.example", Request: model.TargetRequestConfig{BearerToken: "own", Login: &model.LoginConfig{Type: "json", URL: "/login", Token: ".token", FieldFiles: files}}}
	if err := CheckTargetRequest(&target, &c); err == nil || !strings.Contains(err.Error(), "which both send Authorization") {
		t.Errorf("a target's login beside its bearer_token: %v", err)
	}
}

// A reload drops the tokens of a login the configuration no longer has, and
// the counts of a collector it no longer has.
func TestFollowingAConfigurationDropsTokensAndCounts(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, tokenAnswer(0), bearer("tok1"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	if _, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	logins.follow([]model.Collector{*c}, nil)
	if logins.size() != 1 {
		t.Fatalf("kept %d tokens of a collector in force, want 1", logins.size())
	}
	changed := *c
	changed.Request.Login = &model.LoginConfig{Type: "json", URL: "/login", Token: ".token", FieldFiles: c.Request.Login.FieldFiles}
	logins.follow([]model.Collector{changed}, nil)
	if logins.size() != 0 {
		t.Errorf("kept %d tokens of a login that changed, want 0", logins.size())
	}
	if made, _ := logins.counts("api"); made != 1 {
		t.Errorf("the collector's count is %d, want 1 kept", made)
	}
	logins.follow(nil, nil)
	if made, _ := logins.counts("api"); made != 0 {
		t.Errorf("the count of a removed collector is %d, want 0", made)
	}
}

// The tokens kept are bounded: past maxLoginEntries the one used longest
// ago is dropped.
func TestTheTokensKeptAreBounded(t *testing.T) {
	advance := freshLogins(t)
	login := func(context.Context) (loginToken, error) { return loginToken{value: "Bearer x"}, nil }
	for i := range maxLoginEntries + 5 {
		advance(time.Millisecond)
		if _, err := logins.get(context.Background(), strconv.Itoa(i), "api", "f", login); err != nil {
			t.Fatal(err)
		}
	}
	if n := logins.size(); n != maxLoginEntries {
		t.Errorf("kept %d tokens, want %d", n, maxLoginEntries)
	}
	logins.mu.Lock()
	_, first := logins.entries["0"]
	_, last := logins.entries[strconv.Itoa(maxLoginEntries+4)]
	logins.mu.Unlock()
	if first || !last {
		t.Errorf("kept the first: %v, the last: %v; want the oldest dropped", first, last)
	}
}

// Static targets that log in, however many, each keep their token, and what
// the steps of their login keep: scraped in turn, more of them than are kept
// would each find theirs dropped for another's, and log in at every scrape.
func TestEveryStaticTargetKeepsItsToken(t *testing.T) {
	advance := freshLogins(t)
	c := &model.Collector{Name: "api", Request: model.RequestConfig{Type: "http", Login: &model.LoginConfig{Type: "json", URL: "/login"}}}
	targets := make([]model.StaticTarget, maxLoginEntries+200)
	for i := range targets {
		targets[i] = model.StaticTarget{Name: strconv.Itoa(i), Collector: "api"}
	}
	FollowConfiguration([]model.Collector{*c}, targets)
	t.Cleanup(func() { FollowConfiguration(nil, nil) })
	fingerprint, made := loginTokenFingerprint(c, c.Request.Login), 0
	login := func(context.Context) (loginToken, error) { made++; return loginToken{value: "Bearer x"}, nil }
	for range 3 {
		for i := range targets {
			advance(time.Millisecond)
			if _, err := logins.get(context.Background(), strconv.Itoa(i), "api", fingerprint, login); err != nil {
				t.Fatal(err)
			}
			state := stepsStates.of(strconv.Itoa(i))
			state.last = "Bearer x"
		}
	}
	if made != len(targets) {
		t.Errorf("%d targets scraped 3 times logged in %d times, want once each", len(targets), made)
	}
	for i := range targets {
		if stepsStates.of(strconv.Itoa(i)).last == "" {
			t.Fatalf("what the steps of target %d's login keep is forgotten", i)
		}
	}
}

// A token, or what a steps login keeps, larger than any header fails the
// login: a target that is logged in to writes them, and they are kept.
func TestATokenLargerThanAHeaderIsRefused(t *testing.T) {
	long := strings.Repeat("x", maxLoginValueBytes)
	if _, err := finishLoginToken(&model.LoginConfig{}, loginToken{value: long}, time.Now()); err == nil || !strings.Contains(err.Error(), "more than the 65536 a token may have") {
		t.Errorf("a long token: %v", err)
	}
	if _, err := finishLoginToken(&model.LoginConfig{}, loginToken{value: long[:1000]}, time.Now()); err != nil {
		t.Errorf("a token of 1000 bytes: %v", err)
	}
	l := &model.LoginConfig{Token: "token", Keep: map[string]model.Duration{"a": 0, "b": 0}}
	values := map[string]loginValue{"token": {Text: "t"}, "a": {Text: long}, "b": {Text: "b"}}
	if _, err := stepsToken(l, values, time.Now()); err == nil || !strings.Contains(err.Error(), "the values login.keep names are 65537 bytes") {
		t.Errorf("long kept values: %v", err)
	}
}

// A debug trace records a login request marked as one, before the
// request it was made for, and never its body.
func TestALoginRequestIsTraced(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, tokenAnswer(0), bearer("tok1"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	ctx, trace := WithRequestTrace(context.Background())
	if _, err := FetchCollector(ctx, server.URL+"/data", c, RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	requests := trace.Requests()
	if len(requests) != 2 || !requests[0].Login || requests[1].Login || !strings.HasSuffix(requests[0].URL, "/login") || requests[0].Outcome != "200 OK" {
		t.Errorf("traced %+v, want the login and then the request", requests)
	}
}

// A shared login runs under its own bound, not the deadline of the request
// that began it: a request that gives up before the login ends leaves it to
// one still waiting, which gets the token within its own deadline, and the
// login is not counted as failed.
func TestASharedLoginOutlivesTheRequestThatBeganIt(t *testing.T) {
	freshLogins(t)
	answerLogin := make(chan struct{})
	server := newLoginServer(t, func(w http.ResponseWriter, n int64) {
		<-answerLogin
		tokenAnswer(0)(w, n)
	}, bearer("tok1"))
	release := sync.OnceFunc(func() { close(answerLogin) })
	defer release()
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	short, end := testutil.DeadlineEndedByHand()
	first := make(chan error, 1)
	go func() {
		_, err := FetchCollector(short, server.URL+"/data", c, RequestOverrides{}, nil)
		first <- err
	}()
	// The waiter asks once the first request's login is under way.
	testutil.WaitFor(t, "the first request's login", func() bool { return server.logins.Load() == 1 })
	type answered struct {
		response *HTTPResponse
		err      error
	}
	waiter := make(chan answered, 1)
	go func() {
		response, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{Timeout: 30 * time.Second}, nil)
		waiter <- answered{response, err}
	}()
	// Time for it to join the login.
	time.Sleep(50 * time.Millisecond)
	end()
	if err := <-first; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the first request: %v; want it to fail at its own deadline", err)
	}
	release()
	if got := <-waiter; got.err != nil || got.response.StatusCode != http.StatusOK {
		t.Errorf("the waiter got %v, %+v; want the token of the login the short request began", got.err, got.response)
	}
	if made, failed := logins.counts("api"); server.logins.Load() != 1 || made != 1 || failed != 0 {
		t.Errorf("made %d logins, counted %d made and %d failed; want one login, not failed", server.logins.Load(), made, failed)
	}
}

// A relative login.url is a path from the root, resolved against the
// target's scheme, host and port alone: the target's path and query choose
// neither where the secrets go nor a token of their own. One relative to the
// target's path is refused at load.
func TestARelativeLoginURLKeepsOnlyTheTargetsOrigin(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, tokenAnswer(0), bearer("tok1"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	for _, path := range []string{"/~mallory/x/data", "/other/data?y=2", "/data"} {
		if response, err := FetchCollector(context.Background(), server.URL+path, c, RequestOverrides{}, nil); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("fetch %s: %v, %+v", path, err, response)
		}
	}
	if server.logins.Load() != 1 || logins.size() != 1 {
		t.Errorf("made %d logins and kept %d tokens for three paths of one target, want one of each at /login", server.logins.Load(), logins.size())
	}
	for _, relative := range []string{"login", "./login", "../login", "?x=1"} {
		col := testutil.Collector("api", "text")
		col.Request.Login = &model.LoginConfig{Type: "json", URL: relative, Token: ".access_token", FieldFiles: map[string]string{"password": "/run/p"}}
		if err := ValidateRequest(&col); err == nil || !strings.Contains(err.Error(), "relative to the target's path") {
			t.Errorf("login.url %q: got %v, want it refused as relative to the target's path", relative, err)
		}
	}
}

// A 401 from where a redirect led without the token, another origin, is no
// refusal of the token: it is the answer, and no login is made again.
func TestA401FromARedirectWithoutTheTokenMakesNoNewLogin(t *testing.T) {
	freshLogins(t)
	elsewhere := testutil.Target(t, http.StatusUnauthorized, "", "")
	server := newLoginServer(t, tokenAnswer(0), func(r *http.Request) bool { return false })
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			server.Config.Handler.ServeHTTP(w, r)
			return
		}
		http.Redirect(w, r, elsewhere.URL+"/data", http.StatusFound)
	}))
	defer redirecting.Close()
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	c.Request.FollowRedirects = true
	response, err := FetchCollector(context.Background(), redirecting.URL+"/data", c, RequestOverrides{}, nil)
	if err != nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("fetch: %v, %+v; want the 401", err, response)
	}
	if n := server.logins.Load(); n != 1 {
		t.Errorf("made %d logins, want 1: the 401 came from a hop the token was not sent to", n)
	}
}

// A debug run's login is not counted in the collector's self-metrics, but
// the token it fetched is the collector's, kept for the requests after it.
func TestADebugRunsLoginIsNotCounted(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, tokenAnswer(0), bearer("tok1"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	ctx, _ := WithRequestTrace(context.Background())
	if _, err := FetchCollector(ctx, server.URL+"/data", c, RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if made, failed := logins.counts("api"); made != 0 || failed != 0 {
		t.Errorf("counted %d logins and %d failures of a debug run, want none", made, failed)
	}
	if _, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	if n := server.logins.Load(); n != 1 {
		t.Errorf("made %d logins, want 1: the debug run's token is kept for the collector", n)
	}

	logins.reset()
	failing := newLoginServer(t, func(w http.ResponseWriter, _ int64) { w.WriteHeader(http.StatusForbidden) }, bearer("tok1"))
	if _, err := FetchCollector(ctx, failing.URL+"/data", c, RequestOverrides{}, nil); err == nil {
		t.Fatal("a refused login succeeded")
	}
	if made, failed := logins.counts("api"); made != 0 || failed != 0 {
		t.Errorf("counted %d logins and %d failures of a debug run's failed login, want none", made, failed)
	}
}

// A relative login URL is sent with the request's Host override, the
// collector's or a static target's, so a target reached by its address logs
// in at the virtual host the request asks for, json and oauth2 alike, and
// the trace shows that Host; two virtual hosts on one address log in apart,
// neither sent the other's token. An absolute login URL keeps its own host.
func TestARelativeLoginIsSentWithTheHostOverride(t *testing.T) {
	freshLogins(t)
	var mu sync.Mutex
	var loginHosts []string
	var n atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login", "/token":
			mu.Lock()
			loginHosts = append(loginHosts, r.Host)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"access_token": "%s-%d", "token_type": "Bearer"}`, r.Host, n.Add(1))
		default:
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+r.Host+"-") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, "value=1")
		}
	}))
	t.Cleanup(server.Close)
	address := strings.TrimPrefix(server.URL, "http://")
	fetchAs := func(t *testing.T, c *model.Collector, forwarded http.Header) {
		t.Helper()
		response, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, forwarded)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("fetch: %v, %+v", err, response)
		}
	}
	reset := func() {
		logins.reset()
		mu.Lock()
		loginHosts = nil
		mu.Unlock()
	}
	password := secretFiles(t, map[string]string{"password": "p"})

	t.Run("json", func(t *testing.T) {
		reset()
		c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: password})
		c.Request.Headers = map[string]string{"Host": "a.example"}
		ctx, trace := WithRequestTrace(context.Background())
		if _, err := FetchCollector(ctx, server.URL+"/data", c, RequestOverrides{}, nil); err != nil {
			t.Fatal(err)
		}
		fetchAs(t, c, http.Header{"Host": {"b.example"}})
		fetchAs(t, c, nil)
		fetchAs(t, c, http.Header{"Host": {"b.example"}})
		if want := []string{"a.example", "b.example"}; fmt.Sprint(loginHosts) != fmt.Sprint(want) {
			t.Errorf("logged in at %v, want %v: once at each virtual host", loginHosts, want)
		}
		if requests := trace.Requests(); len(requests) != 2 || !requests[0].Login || requests[0].Header.Get("Host") != "a.example" {
			t.Errorf("traced %+v, want the login with Host: a.example", requests)
		}
	})
	t.Run("oauth2", func(t *testing.T) {
		reset()
		c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: "/token", ClientID: "exporter", ClientSecretFile: password["password"]})
		c.Request.Headers = map[string]string{"Host": "a.example"}
		fetchAs(t, c, nil)
		if want := []string{"a.example"}; fmt.Sprint(loginHosts) != fmt.Sprint(want) {
			t.Errorf("logged in at %v, want %v", loginHosts, want)
		}
	})
	t.Run("absolute", func(t *testing.T) {
		reset()
		c := loginCollector(t, model.LoginConfig{Type: "json", URL: server.URL + "/login", Token: ".access_token", FieldFiles: password})
		c.Request.Headers = map[string]string{"Host": "a.example"}
		// The token is the address's, which the virtual host refuses with
		// a 401, so the login is made twice; both are at the address.
		response, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil)
		if err != nil || response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("fetch: %v, %+v; want the virtual host's 401", err, response)
		}
		if want := []string{address, address}; fmt.Sprint(loginHosts) != fmt.Sprint(want) {
			t.Errorf("logged in at %v, want %v: the absolute URL's own host", loginHosts, want)
		}
	})
}

// A refused login whose failure the login cache hands to every request
// waiting for it answers each request's caller the status alone: the mark
// that the provider's answer is the operator's is on the error they share.
func TestARefusedLoginSharedByRequestsKeepsItsAnswerFromEachCaller(t *testing.T) {
	freshLogins(t)
	release := make(chan struct{})
	server := newLoginServer(t, func(w http.ResponseWriter, _ int64) {
		<-release
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message": "user svc-metrics-7f3a is unknown to ldap://10.20.30.40:389"}`)
	}, func(*http.Request) bool { return true })
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	var wg sync.WaitGroup
	errs := make(chan error, 5)
	for range 5 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_, err := FetchCollector(ctx, server.URL+"/data", c, RequestOverrides{}, nil)
			errs <- err
		})
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err == nil || !strings.Contains(err.Error(), "svc-metrics-7f3a") {
			t.Fatalf("got %v, want the login's failure with the provider's answer", err)
		}
		shown := model.CallerText(err)
		if !strings.HasSuffix(shown, "the login was answered with HTTP status 401; what it said is in the exporter's log") || strings.Contains(shown, "svc-metrics") {
			t.Errorf("the caller is answered %q", shown)
		}
	}
	if n := server.logins.Load(); n != 1 {
		t.Errorf("made %d logins for 5 requests at once, want 1", n)
	}
}

// What the OAuth library says of a token endpoint's answer it could not
// read quotes the answer, and is the operator's; that a connection failed,
// or that the answer had no token, is the library's own words, and the
// caller is answered them.
func TestAnOAuth2AnswerTheLibraryCannotReadIsTheOperators(t *testing.T) {
	for _, tc := range []struct {
		name, contentType, body, said, shown string
	}{
		{"unreadable", "application/x-www-form-urlencoded", "access_token=%zz", `invalid URL escape "%zz"`, "the token endpoint's answer could not be read as a token; what it said is in the exporter's log"},
		{"no token", "application/json", `{"token_type": "Bearer"}`, "missing access_token", "missing access_token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			freshLogins(t)
			idp := testutil.Serving(t, tc.contentType, tc.body)
			files := secretFiles(t, map[string]string{"secret": "very-secret"})
			c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: idp.URL, ClientID: "exporter", ClientSecretFile: files["secret"]})
			_, err := FetchCollector(context.Background(), "http://127.0.0.1:1", c, RequestOverrides{}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.said) {
				t.Fatalf("got %v, want the library's words %q", err, tc.said)
			}
			if shown := model.CallerText(err); !strings.HasSuffix(shown, tc.shown) {
				t.Errorf("the caller is answered %q, want it to end with %q", shown, tc.shown)
			}
		})
	}
	// A connection that failed is answered as it is.
	freshLogins(t)
	files := secretFiles(t, map[string]string{"secret": "very-secret"})
	c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: "http://127.0.0.1:1/token", ClientID: "exporter", ClientSecretFile: files["secret"]})
	_, err := FetchCollector(context.Background(), "http://127.0.0.1:1", c, RequestOverrides{}, nil)
	if err == nil || model.CallerText(err) != err.Error() {
		t.Errorf("a failed connection: %v, answered %q; want it answered as it is", err, model.CallerText(err))
	}
}

// A login refused by the collector's target policy no longer reads as the
// target's refusal, and keeps what its caller is answered of it.
func TestALoginsPolicyRefusalKeepsWhatItsCallerIsAnswered(t *testing.T) {
	err := fmt.Errorf("%w: %w", ErrTargetRefused, model.WithOperatorDetail(errors.New("the provider said svc-metrics-7f3a"), "the provider's words are logged"))
	got := notTargetRefused(err)
	if errors.Is(got, ErrTargetRefused) || got.Error() != err.Error() {
		t.Errorf("got %v (refused %v), want the same text, not a target's refusal", got, errors.Is(got, ErrTargetRefused))
	}
	if shown := model.CallerText(got); strings.Contains(shown, "svc-metrics") || !strings.Contains(shown, "the provider's words are logged") {
		t.Errorf("the caller is answered %q", shown)
	}
}

// A login's token expression that never ends is ended by the login's
// deadline, and one that gives values without end is refused at its
// second.
func TestALoginExpressionThatNeverEndsEndsWithTheLogin(t *testing.T) {
	saved := loginTimeout.Get()
	t.Cleanup(func() { loginTimeout.Set(saved) })
	for token, want := range map[string]string{
		`def f: f; f`:              "failed on the answer",
		`.access_token, repeat(1)`: "gave more than one value",
	} {
		server := newLoginServer(t, tokenAnswer(0), bearer("tok1"))
		c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: token, FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
		// The login has to be answered within its time.
		testutil.GrowDeadline(t, 300*time.Millisecond, func(timeout time.Duration) error {
			freshLogins(t)
			loginTimeout.Set(timeout)
			_, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{Timeout: 5 * time.Minute}, nil)
			if err == nil || !strings.Contains(err.Error(), want) {
				return fmt.Errorf("%s: %w, want %s", token, err, want)
			}
			return nil
		})
	}
}

// An oauth2 login of grant_type refresh_token asks the token endpoint with
// the refresh token grant: the refresh token of its file, the client's id
// and secret, the scopes; a refresh token the endpoint answers in place of
// the one sent is sent at the next login, until the file holds another,
// which is sent then. A public client, with no secret, sends its id as a
// form parameter, and no Basic credential.
// A refresh token one token endpoint rotated is sent to that endpoint
// alone: a relative login.url is another endpoint at each target, whose
// tokens are its own.
func TestARotatedRefreshTokenIsSentToTheEndpointThatAnsweredIt(t *testing.T) {
	freshLogins(t)
	sent := map[string][]string{}
	var mu sync.Mutex
	host := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/token" {
				_ = r.ParseForm()
				mu.Lock()
				sent[name] = append(sent[name], r.PostForm.Get("refresh_token"))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"access_token": "at", "token_type": "Bearer", "expires_in": 300, "refresh_token": "rt-%s"}`, name)
				return
			}
			_, _ = io.WriteString(w, "value=1")
		}))
	}
	a, b := host("a"), host("b")
	defer a.Close()
	defer b.Close()
	files := secretFiles(t, map[string]string{"refresh": "rt-file"})
	c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: "/token", ClientID: "app", GrantType: "refresh_token", RefreshTokenFile: files["refresh"]})
	for _, target := range []string{a.URL, b.URL} {
		if _, err := FetchCollector(context.Background(), target, c, RequestOverrides{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sent["a"], []string{"rt-file"}) || !slices.Equal(sent["b"], []string{"rt-file"}) {
		t.Errorf("sent %v, want the file's refresh token to each endpoint", sent)
	}
}

// An oauth2 login with keep_file sends the refresh token that replaced the
// file's after a restart.
func TestAnOAuth2LoginSendsItsKeepFilesRefreshTokenAfterARestart(t *testing.T) {
	freshLogins(t)
	var mu sync.Mutex
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/token" {
			_, _ = io.WriteString(w, "value=1")
			return
		}
		_ = r.ParseForm()
		mu.Lock()
		defer mu.Unlock()
		sent = append(sent, r.PostForm.Get("refresh_token"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token": "at", "token_type": "Bearer", "expires_in": 300, "refresh_token": "rt-%d"}`, len(sent))
	}))
	defer server.Close()
	files := secretFiles(t, map[string]string{"refresh": "rt-file"})
	c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: "/token", ClientID: "app", GrantType: "refresh_token", RefreshTokenFile: files["refresh"], KeepFile: filepath.Join(t.TempDir(), "login.json")})
	for range 3 {
		if _, err := FetchCollector(context.Background(), server.URL, c, RequestOverrides{}, nil); err != nil {
			t.Fatal(err)
		}
		logins.reset()
		ResetRefreshTokens()
	}
	if want := []string{"rt-file", "rt-1", "rt-2"}; !slices.Equal(sent, want) {
		t.Errorf("sent %v, want %v", sent, want)
	}
	c.Request.Login.KeepFile = "/nonexistent/login.json"
	if warnings := FileWarnings(c, nil); len(warnings) != 1 || !strings.Contains(warnings[0], "request.login.keep_file /nonexistent/login.json") || !strings.Contains(warnings[0], "refresh token") {
		t.Errorf("the dry run's warnings: %q", warnings)
	}
}

// Logins that send one refresh token, of two collectors and with other
// scopes, are made one at a time, each with the token the endpoint answered
// last: an endpoint that sees one twice takes it for stolen.
func TestLoginsOfOneRefreshTokenTakeTurns(t *testing.T) {
	freshLogins(t)
	var mu sync.Mutex
	valid, asked := "rt-file", 0
	var refused []string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if sent := r.PostForm.Get("refresh_token"); sent != valid {
			refused = append(refused, sent)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		asked++
		valid = fmt.Sprintf("rt-%d", asked)
		_, _ = fmt.Fprintf(w, `{"access_token": "at", "token_type": "Bearer", "expires_in": 300, "refresh_token": %q}`, valid)
	}))
	defer idp.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "value=1") }))
	defer target.Close()
	files := secretFiles(t, map[string]string{"refresh": "rt-file"})
	var scrapes sync.WaitGroup
	for i := range 6 {
		c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: idp.URL + "/token", ClientID: "app", GrantType: "refresh_token", RefreshTokenFile: files["refresh"], Scopes: []string{fmt.Sprintf("scope%d", i/2)}})
		c.Name = fmt.Sprintf("c%d", i)
		scrapes.Go(func() {
			if _, err := FetchCollector(context.Background(), target.URL, c, RequestOverrides{}, nil); err != nil {
				t.Error(err)
			}
		})
	}
	scrapes.Wait()
	mu.Lock()
	defer mu.Unlock()
	if asked != 6 || len(refused) > 0 {
		t.Errorf("%d logins taken, want 6; sent again %v", asked, refused)
	}
}

// An answer of a login that begins with a byte order mark is JSON as well,
// and a refresh token the endpoint takes no more says what to do about it.
func TestALoginsAnswerMayBeginWithAByteOrderMark(t *testing.T) {
	freshLogins(t)
	var refuse atomic.Bool
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if refuse.Load() {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
			return
		}
		_, _ = io.WriteString(w, "\ufeff"+`{"access_token": "at", "token_type": "Bearer", "expires_in": 300}`)
	}))
	defer idp.Close()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "value=1") }))
	defer target.Close()
	files := secretFiles(t, map[string]string{"refresh": "rt-file"})
	c := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: idp.URL + "/token", ClientID: "app", GrantType: "refresh_token", RefreshTokenFile: files["refresh"]})
	if _, err := FetchCollector(context.Background(), target.URL, c, RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	freshLogins(t)
	refuse.Store(true)
	if _, err := FetchCollector(context.Background(), target.URL, c, RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), "put a new one in refresh_token_file") {
		t.Fatalf("a refresh token taken no more: %v", err)
	}
}

// The refresh tokens kept are bounded: past the bound the one used longest
// ago goes, never one in use. A login that gives up its wait leaves nothing.
func TestTheRefreshTokensKeptAreBounded(t *testing.T) {
	ResetRefreshTokens()
	t.Cleanup(ResetRefreshTokens)
	take := func(file string) *RefreshTurn {
		t.Helper()
		turn, err := TakeRefreshTurn(context.Background(), "https://idp.example", "", file, "")
		if err != nil {
			t.Fatal(err)
		}
		return turn
	}
	held := take("held")
	gaveUp, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := TakeRefreshTurn(gaveUp, "https://idp.example", "", "held", ""); err == nil {
		t.Error("a turn was given while another login had it")
	}
	take("unrotated").Release()
	for i := range maxRefreshGrants {
		turn := take(strconv.Itoa(i))
		turn.Answered("new")
		turn.Release()
	}
	if n := len(refreshGrants.byKey); n != maxRefreshGrants {
		t.Errorf("%d kept, want %d", n, maxRefreshGrants)
	}
	held.Answered("held-2")
	held.Release()
	first, second, last := take("0"), take("held"), take("999")
	if first.Token != "0" || second.Token != "held-2" || last.Token != "new" {
		t.Errorf("tokens %q, %q and %q, want 0, whose place was taken, held-2 and new", first.Token, second.Token, last.Token)
	}
	for _, turn := range []*RefreshTurn{first, second, last} {
		turn.Release()
	}
}

// A login endpoint that hangs holds up no request while the token kept has
// not expired: the requests are sent with it, and take the new one once the
// login has ended. A token the target refuses meanwhile is not sent again.
func TestAHangingLoginLeavesTheKeptTokenInUse(t *testing.T) {
	advance := freshLogins(t)
	saved := loginPatience.Get()
	loginPatience.Set(20 * time.Millisecond)
	t.Cleanup(func() { loginPatience.Set(saved) })
	hold := make(chan struct{})
	var accepted atomic.Value
	accepted.Store("tok1")
	server := newLoginServer(t, func(w http.ResponseWriter, n int64) {
		if n > 1 {
			<-hold
		}
		tokenAnswer(300)(w, n)
	}, func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+accepted.Load().(string) })
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", FieldFiles: secretFiles(t, map[string]string{"p": "pw"}), Token: ".access_token", ExpiresIn: ".expires_in"})
	fetch := func(timeout time.Duration) (int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		response, err := FetchCollector(ctx, server.URL, c, RequestOverrides{}, nil)
		if err != nil {
			return 0, err
		}
		return response.StatusCode, nil
	}
	if status, err := fetch(10 * time.Second); err != nil || status != http.StatusOK {
		t.Fatalf("status %d, %v", status, err)
	}
	advance(280 * time.Second)
	for range 3 {
		if status, err := fetch(10 * time.Second); err != nil || status != http.StatusOK {
			t.Fatalf("while the login hangs: status %d, %v", status, err)
		}
	}
	if n := server.logins.Load(); n != 2 {
		t.Errorf("%d logins, want the first and the one that hangs", n)
	}
	accepted.Store("tok2")
	if status, err := fetch(200 * time.Millisecond); err == nil {
		t.Errorf("the refused token was taken: status %d", status)
	}
	release()
	if status, err := fetch(10 * time.Second); err != nil || status != http.StatusOK {
		t.Errorf("after the login ended: status %d, %v", status, err)
	}
}

// A token the server answers with its scheme is not sent as Bearer Bearer; a
// prefix the login sets is sent as it is.
func TestATokenAnsweredWithItsSchemeIsSentOnce(t *testing.T) {
	prefix := "Token "
	for _, test := range []struct {
		answered, want string
		prefix         *string
	}{
		{"Bearer tok", "Bearer tok", nil},
		{"bearer tok", "bearer tok", nil},
		{"tok", "Bearer tok", nil},
		{"Bearer tok", "Token Bearer tok", &prefix},
	} {
		freshLogins(t)
		server := newLoginServer(t, func(w http.ResponseWriter, _ int64) { w.Header().Set("Authorization", test.answered) },
			func(r *http.Request) bool { return r.Header.Get("Authorization") == test.want })
		c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", FieldFiles: secretFiles(t, map[string]string{"p": "pw"}), TokenHeader: "Authorization", Prefix: test.prefix})
		if response, err := FetchCollector(context.Background(), server.URL, c, RequestOverrides{}, nil); err != nil || response.StatusCode != http.StatusOK {
			t.Errorf("answered %q: %v, %+v; want %q sent", test.answered, err, response, test.want)
		}
		logins.reset()
	}
}

func TestOAuth2LoginUsesTheRefreshTokenGrant(t *testing.T) {
	for _, public := range []bool{false, true} {
		t.Run(fmt.Sprintf("public=%v", public), func(t *testing.T) {
			advance := freshLogins(t)
			var mu sync.Mutex
			var sent, problems []string
			var n atomic.Int64
			idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count := n.Add(1)
				mu.Lock()
				defer mu.Unlock()
				if err := r.ParseForm(); err != nil {
					problems = append(problems, err.Error())
				}
				user, pass, basic := r.BasicAuth()
				switch {
				case public && (basic || r.PostForm.Get("client_id") != "desktop-app" || r.PostForm.Has("client_secret")):
					problems = append(problems, fmt.Sprintf("public client: basic %v, form %v", basic, r.PostForm))
				case !public && (user != "desktop-app" || pass != "app-secret"):
					problems = append(problems, fmt.Sprintf("confidential client: %q %q", user, pass))
				}
				if r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("scope") != "https://www.googleapis.com/auth/gmail.readonly" {
					problems = append(problems, fmt.Sprintf("form %v", r.PostForm))
				}
				sent = append(sent, r.PostForm.Get("refresh_token"))
				w.Header().Set("Content-Type", "application/json")
				rotated := ""
				if count == 1 {
					rotated = `, "refresh_token": "rt-rotated"`
				}
				_, _ = fmt.Fprintf(w, `{"access_token": "at%d", "token_type": "Bearer", "expires_in": 300%s}`, count, rotated)
			}))
			defer idp.Close()
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer at") {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = io.WriteString(w, "value=1")
			}))
			defer target.Close()
			files := secretFiles(t, map[string]string{"secret": "app-secret", "refresh": "rt-file"})
			login := model.LoginConfig{Type: "oauth2", URL: idp.URL + "/token", ClientID: "desktop-app", ClientSecretFile: files["secret"],
				GrantType: "refresh_token", RefreshTokenFile: files["refresh"], Scopes: []string{"https://www.googleapis.com/auth/gmail.readonly"}}
			if public {
				login.ClientSecretFile = ""
			}
			c := loginCollector(t, login)
			fetch := func() {
				t.Helper()
				if response, err := FetchCollector(context.Background(), target.URL, c, RequestOverrides{}, nil); err != nil || response.StatusCode != http.StatusOK {
					t.Fatalf("fetch: %v, %+v", err, response)
				}
			}
			fetch()
			advance(271 * time.Second)
			fetch()
			if err := os.WriteFile(files["refresh"], []byte("rt-new\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			advance(271 * time.Second)
			fetch()
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"rt-file", "rt-rotated", "rt-new"}; !slices.Equal(sent, want) {
				t.Errorf("sent the refresh tokens %v, want %v", sent, want)
			}
			for _, p := range problems {
				t.Error(p)
			}
		})
	}
	missing := loginCollector(t, model.LoginConfig{Type: "oauth2", URL: "https://idp.example/token", ClientID: "x", GrantType: "refresh_token", RefreshTokenFile: "/nonexistent/refresh"})
	if warnings := FileWarnings(missing, nil); len(warnings) != 1 || !strings.Contains(warnings[0], "request.login.refresh_token_file") {
		t.Errorf("warnings %v", warnings)
	}
}

// A 401 whose new login fails fails the request in the login stage, with
// the login's own failure, rather than answering with the 401.
func TestA401WhoseNewLoginFailsFailsAsTheLogin(t *testing.T) {
	freshLogins(t)
	server := newLoginServer(t, func(w http.ResponseWriter, n int64) {
		if n > 1 {
			http.Error(w, `{"error": "locked"}`, http.StatusForbidden)
			return
		}
		tokenAnswer(0)(w, n)
	}, bearer("tok2"))
	c := loginCollector(t, model.LoginConfig{Type: "json", URL: "/login", Token: ".access_token", FieldFiles: secretFiles(t, map[string]string{"password": "p"})})
	_, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil)
	var stage *StageError
	if !errors.As(err, &stage) || stage.Stage != "login" || !strings.Contains(err.Error(), "HTTP status 403") {
		t.Fatalf("got %v, want the second login's failure", err)
	}
	if server.logins.Load() != 2 || server.requests.Load() != 1 {
		t.Errorf("made %d logins and %d requests, want 2 logins and 1 request", server.logins.Load(), server.requests.Load())
	}
}

// Each static target that logs in with a refresh token of its own keeps the
// one its endpoint answered in the file's place, however many there are: the
// file's, sent again, may be refused, or revoke what came of it.
func TestEveryStaticTargetKeepsItsRefreshToken(t *testing.T) {
	ResetRefreshTokens()
	targets := make([]model.StaticTarget, maxRefreshGrants+200)
	FollowConfiguration(nil, targets)
	t.Cleanup(func() { FollowConfiguration(nil, nil); ResetRefreshTokens() })
	for round, want := range []string{"file ", "new "} {
		for i := range targets {
			turn, err := TakeRefreshTurn(context.Background(), "https://idp.example", "", "file "+strconv.Itoa(i), "")
			if err != nil {
				t.Fatal(err)
			}
			if turn.Token != want+strconv.Itoa(i) {
				t.Fatalf("round %d: target %d sends %q", round+1, i, turn.Token)
			}
			turn.Answered("new " + strconv.Itoa(i))
			turn.Release()
		}
	}
}

// More logins at once than tokens are kept hold the cache past its bound, as
// none in progress is dropped, and it is back within the bound once they
// have ended, without another login to make room for. It stayed as large as
// the largest burst, since each entry added took one other's place.
func TestTheLoginsKeptAreBoundedAfterABurst(t *testing.T) {
	advance := freshLogins(t)
	const burst = maxLoginEntries + 300
	release := make(chan struct{})
	var asking, done sync.WaitGroup
	asking.Add(burst)
	for i := range burst {
		done.Go(func() {
			value, err := logins.get(context.Background(), strconv.Itoa(i), "api", "f", func(context.Context) (loginToken, error) {
				asking.Done()
				<-release
				return loginToken{value: "Bearer " + strconv.Itoa(i)}, nil
			})
			if err != nil || value != "Bearer "+strconv.Itoa(i) {
				t.Errorf("login %d gave %q, %v", i, value, err)
			}
		})
	}
	asking.Wait()
	if n := logins.size(); n != burst {
		t.Errorf("%d entries while %d logins are made, want each", n, burst)
	}
	close(release)
	done.Wait()
	if n := logins.size(); n != maxLoginEntries {
		t.Errorf("%d tokens kept after a burst of %d logins, want %d", n, burst, maxLoginEntries)
	}
	advance(time.Second)
	if _, err := logins.get(context.Background(), "one more", "api", "f", func(context.Context) (loginToken, error) { return loginToken{value: "Bearer x"}, nil }); err != nil {
		t.Fatal(err)
	}
	if n := logins.size(); n != maxLoginEntries {
		t.Errorf("%d tokens kept after one more, want %d", n, maxLoginEntries)
	}
}

// Once a reload takes the static targets away, the tokens kept for each of
// them go at the next login, all that are too many and not one.
func TestTheLoginsKeptFollowTheStaticTargets(t *testing.T) {
	freshLogins(t)
	c := model.Collector{Name: "api", Request: model.RequestConfig{Type: "http", Login: &model.LoginConfig{Type: "json", URL: "/login"}}}
	FollowConfiguration([]model.Collector{c}, make([]model.StaticTarget, 500))
	t.Cleanup(func() { FollowConfiguration(nil, nil) })
	fingerprint := loginTokenFingerprint(&c, c.Request.Login)
	take := func(key string) {
		t.Helper()
		if _, err := logins.get(context.Background(), key, "api", fingerprint, func(context.Context) (loginToken, error) { return loginToken{value: "Bearer x"}, nil }); err != nil {
			t.Fatal(err)
		}
		stepsStates.of(key)
	}
	for i := range maxLoginEntries + 500 {
		take(strconv.Itoa(i))
	}
	if n := logins.size(); n != maxLoginEntries+500 {
		t.Fatalf("%d tokens kept, want %d", n, maxLoginEntries+500)
	}
	FollowConfiguration([]model.Collector{c}, nil)
	take("one more")
	if tokens, states := logins.size(), len(stepsStates.byKey); tokens != maxLoginEntries || states != maxLoginEntries {
		t.Errorf("%d tokens and %d logins' values kept, want %d of each", tokens, states, maxLoginEntries)
	}
}

// More logins at once than refresh tokens are kept leave no more than are
// kept once they have ended.
func TestTheRefreshTokensKeptAreBoundedAfterABurst(t *testing.T) {
	ResetRefreshTokens()
	t.Cleanup(ResetRefreshTokens)
	const burst = maxRefreshGrants + 300
	kept := func() int {
		refreshGrants.Lock()
		defer refreshGrants.Unlock()
		return len(refreshGrants.byKey)
	}
	release := make(chan struct{})
	var asking, done sync.WaitGroup
	asking.Add(burst)
	for i := range burst {
		done.Go(func() {
			turn, err := TakeRefreshTurn(context.Background(), "https://idp.example", "", strconv.Itoa(i), "")
			asking.Done()
			if err != nil {
				t.Error(err)
				return
			}
			<-release
			turn.Answered("new")
			turn.Release()
		})
	}
	asking.Wait()
	if n := kept(); n != burst {
		t.Errorf("%d grants while %d logins use one each, want all", n, burst)
	}
	close(release)
	done.Wait()
	if n := kept(); n != maxRefreshGrants {
		t.Errorf("%d refresh tokens kept after a burst of %d logins, want %d", n, burst, maxRefreshGrants)
	}
}
