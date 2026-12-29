package mailauth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The credentials of the SASL mechanisms are what their RFCs' own examples
// are: CRAM-MD5's answer to RFC 2195's challenge, and OAUTHBEARER's
// message of RFC 7628, the account as the authorization identity with its
// = and , escaped, then the host, the port and the token. A challenge that
// is not base64 is said to be none.
func TestTheSASLCredentialsAreTheirRFCsExamples(t *testing.T) {
	challenge := base64.StdEncoding.EncodeToString([]byte("<1896.697170952@postoffice.reston.mci.net>"))
	if got, err := CRAMMD5Response("tim", "tanstaaftanstaaf", challenge); err != nil || got != "dGltIGI5MTNhNjAyYzdlZGE3YTQ5NWI0ZTZlNzMzNGQzODkw" {
		t.Errorf("CRAM-MD5: %q, %v", got, err)
	}
	if _, err := CRAMMD5Response("tim", "x", "not base64!"); err == nil {
		t.Error("a challenge that is not base64 was answered")
	}
	want := "n,a=user@example.com,\x01host=server.example.com\x01port=143\x01auth=Bearer vF9dft4qmTc2Nvb3RlckBhbHRhdmlzdGEuY29tCg==\x01\x01"
	if got := OAuthBearerCredential("user@example.com", "server.example.com:143", "vF9dft4qmTc2Nvb3RlckBhbHRhdmlzdGEuY29tCg=="); got != want {
		t.Errorf("OAUTHBEARER: %q", got)
	}
	if got := OAuthBearerCredential("a=b,c", "[2001:db8::1]:993", "t"); got != "n,a=a=3Db=2Cc,\x01host=2001:db8::1\x01port=993\x01auth=Bearer t\x01\x01" {
		t.Errorf("OAUTHBEARER with = and , in the account: %q", got)
	}
	if got, _ := base64.StdEncoding.DecodeString(OAuthBearerEnd); string(got) != "\x01" {
		t.Errorf("what ends a refused OAUTHBEARER is %q", got)
	}
}

// grant_type: client_credentials asks the endpoint for an application's own
// token, with the client's id and secret and no refresh token, and keeps
// it as the refresh token grant's is kept. The block is held to what the
// grant needs: its secret, no refresh token, a grant there is.
func TestAnApplicationsTokenComesFromTheClientCredentialsGrant(t *testing.T) {
	asked := 0
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		_ = r.ParseForm()
		if r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Has("refresh_token") || r.PostForm.Get("client_id") != "app" || r.PostForm.Get("client_secret") != "app-secret" || r.PostForm.Get("scope") != "https://outlook.office365.com/.default" {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, `{"access_token":"app.token","expires_in":3599,"token_type":"Bearer"}`)
	}))
	defer endpoint.Close()
	saved := OAuthClient.Get()
	OAuthClient.Set(endpoint.Client())
	t.Cleanup(func() { OAuthClient.Set(saved) })
	grant := &model.XOAuth2Config{GrantType: "client_credentials", TokenURL: endpoint.URL + "/token", ClientID: "app", ClientSecretFile: testutil.WriteFile(t, "secret", "app-secret\n"), Scopes: []string{"https://outlook.office365.com/.default"}}
	if err := checkNetXOAuth2(grant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Tokens.Forget("app", grant) })
	for range 2 {
		if token, err := AccessToken(context.Background(), "app", grant); err != nil || token != "app.token" {
			t.Fatalf("token %q, %v", token, err)
		}
	}
	if asked != 1 {
		t.Errorf("the endpoint was asked %d times, want once for two scrapes", asked)
	}
	for want, o := range map[string]model.XOAuth2Config{
		"grant_type: client_credentials without client_secret_file":        {GrantType: "client_credentials", TokenURL: "https://login.example.com/token", ClientID: "app"},
		"refresh_token_file beside grant_type: client_credentials":         {GrantType: "client_credentials", TokenURL: "https://login.example.com/token", ClientID: "app", ClientSecretFile: "/s", RefreshTokenFile: "/r"},
		`grant_type "password" is not refresh_token or client_credentials`: {GrantType: "password", TokenURL: "https://login.example.com/token", ClientID: "app"},
		"keep_file beside grant_type: client_credentials":                  {GrantType: "client_credentials", TokenURL: "https://login.example.com/token", ClientID: "app", ClientSecretFile: "/s", KeepFile: "/k"},
		`keep_file "k" is not an absolute path`:                            {TokenURL: "https://login.example.com/token", ClientID: "app", RefreshTokenFile: "/r", KeepFile: "k"},
		"token_file beside the keys of a grant":                            {GrantType: "client_credentials", TokenFile: "/t"},
		"an application's own token is grant_type: client_credentials":     {TokenURL: "https://login.example.com/token", ClientID: "app", ClientSecretFile: "/s"},
	} {
		if err := checkNetXOAuth2(&o); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if err := checkNetXOAuth2(&model.XOAuth2Config{GrantType: "refresh_token", TokenURL: "https://login.example.com/token", ClientID: "app", RefreshTokenFile: "/r"}); err != nil {
		t.Errorf("the refresh token grant, named: %v", err)
	}
}

// The request for a token is one of the scrape's trace, a debug report's
// timeline, with the phases of its connection; one the endpoint refuses is
// failed, as an HTTP request answered 400 or more is, and the trace shows
// neither the client's secret nor a token.
func TestATokenRequestIsTraced(t *testing.T) {
	refuse := true
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, `{"access_token":"app.token","expires_in":3599}`)
	}))
	defer endpoint.Close()
	saved := OAuthClient.Get()
	OAuthClient.Set(endpoint.Client())
	t.Cleanup(func() { OAuthClient.Set(saved) })
	grant := &model.XOAuth2Config{GrantType: "client_credentials", TokenURL: endpoint.URL + "/token", ClientID: "app", ClientSecretFile: testutil.WriteFile(t, "secret", "app-secret\n")}
	t.Cleanup(func() { Tokens.Forget("app", grant) })
	for _, refused := range []bool{true, false} {
		refuse = refused
		ctx, trace := fetch.WithRequestTrace(context.Background())
		_, err := AccessToken(ctx, "app", grant)
		requests := trace.Requests()
		if (err != nil) != refused || len(requests) != 1 || requests[0].Method != http.MethodPost || requests[0].Failed != refused || len(requests[0].Phases) == 0 {
			t.Errorf("refused %v: %v, %+v", refused, err, requests)
		}
		if shown := fmt.Sprint(requests); strings.Contains(shown, "app-secret") || strings.Contains(shown, "app.token") {
			t.Errorf("the trace shows a secret: %s", shown)
		}
	}
}

// An endpoint that rotates refresh tokens is sent the one it answered last,
// each of them once though several scrapes need a token together, until the
// file holds another.
func TestARotatedRefreshTokenIsSentNext(t *testing.T) {
	var mu sync.Mutex
	valid, asked := "file-1", 0
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mu.Lock()
		defer mu.Unlock()
		if r.PostForm.Get("refresh_token") != valid {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		asked++
		valid = fmt.Sprintf("rotated-%d", asked)
		_, _ = fmt.Fprintf(w, `{"access_token":"access-%d","expires_in":3600,"refresh_token":%q}`, asked, valid)
	}))
	defer endpoint.Close()
	saved := OAuthClient.Get()
	OAuthClient.Set(endpoint.Client())
	t.Cleanup(func() { OAuthClient.Set(saved) })
	file := testutil.WriteFile(t, "refresh", "file-1\n")
	grant := &model.XOAuth2Config{TokenURL: endpoint.URL, ClientID: "app", RefreshTokenFile: file}
	t.Cleanup(func() { Tokens.Forget("rotating", grant) })
	want := func(token string) {
		t.Helper()
		if got, err := AccessToken(context.Background(), "rotating", grant); err != nil || got != token {
			t.Fatalf("token %q, %v; want %q", got, err, token)
		}
	}
	var scrapes sync.WaitGroup
	for range 8 {
		scrapes.Go(func() {
			if got, err := AccessToken(context.Background(), "rotating", grant); err != nil || got != "access-1" {
				t.Errorf("token %q, %v", got, err)
			}
		})
	}
	scrapes.Wait()
	Tokens.Forget("rotating", grant)
	want("access-2")
	mu.Lock()
	valid = "file-2"
	mu.Unlock()
	if err := os.WriteFile(file, []byte("file-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	Tokens.Forget("rotating", grant)
	want("access-3")
}

// rotatingEndpoint is a token endpoint that takes each refresh token once,
// the first file-1, and answers the next. Each request waits for hold when it
// is not nil, once it has said so on arrived.
func rotatingEndpoint(t *testing.T, arrived, hold chan struct{}) *model.XOAuth2Config {
	t.Helper()
	var mu sync.Mutex
	valid, asked := "file-1", 0
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if hold != nil {
			arrived <- struct{}{}
			<-hold
		}
		mu.Lock()
		defer mu.Unlock()
		if r.PostForm.Get("refresh_token") != valid {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		asked++
		valid = fmt.Sprintf("rotated-%d", asked)
		_, _ = fmt.Fprintf(w, "\ufeff"+`{"access_token":"access-%d","expires_in":3600,"refresh_token":%q}`, asked, valid)
	}))
	t.Cleanup(endpoint.Close)
	saved := OAuthClient.Get()
	OAuthClient.Set(endpoint.Client())
	t.Cleanup(func() { OAuthClient.Set(saved) })
	Tokens.Reset()
	t.Cleanup(Tokens.Reset)
	return &model.XOAuth2Config{TokenURL: endpoint.URL, ClientID: "app", RefreshTokenFile: testutil.WriteFile(t, "refresh", "file-1\n")}
}

// With keep_file, the refresh token the endpoint answered in place of the
// file's is sent after a restart.
func TestAKeepFilesRefreshTokenIsSentAfterARestart(t *testing.T) {
	grant := rotatingEndpoint(t, nil, nil)
	grant.KeepFile = filepath.Join(t.TempDir(), "login.json")
	for _, want := range []string{"access-1", "access-2", "access-3"} {
		if got, err := AccessToken(context.Background(), "rotating", grant); err != nil || got != want {
			t.Fatalf("token %q, %v; want %q", got, err, want)
		}
		Tokens.Reset()
	}
	grant.KeepFile = "/nonexistent/login.json"
	if warnings := XOAuth2FileWarnings(&model.Collector{Name: "mail", Request: model.RequestConfig{XOAuth2: &model.XOAuth2Config{KeepFile: grant.KeepFile}}}, nil); len(warnings) != 1 || !strings.Contains(warnings[0], "request.xoauth2.keep_file /nonexistent/login.json") {
		t.Errorf("the dry run's warnings: %q", warnings)
	}
}

// An http collector's oauth2 login and a mail collector's xoauth2 that send
// one refresh token to one endpoint share it: the mail collector sends the
// token the http one was answered, and the other way round. The endpoint's host
// named again as the virtual host is the same endpoint.
func TestAMailCollectorSendsTheRefreshTokenAnotherLoginWasAnswered(t *testing.T) {
	grant := rotatingEndpoint(t, nil, nil)
	if _, err := AccessToken(context.Background(), "imap", grant); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(grant.TokenURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"", u.Host} {
		turn, err := fetch.TakeRefreshTurn(context.Background(), u.String(), host, "file-1", "")
		if err != nil {
			t.Fatal(err)
		}
		if turn.Token != "rotated-1" {
			t.Errorf("host %q: the login would send %q, want rotated-1", host, turn.Token)
		}
		turn.Release()
	}
}

// Two collectors that log in with the same refresh token, as an imap and an
// smtp one of a mailbox do, send each of an endpoint's refresh tokens once
// between them: an endpoint that sees one twice revokes them all.
func TestCollectorsOfOneRefreshTokenTakeTurns(t *testing.T) {
	grant := rotatingEndpoint(t, nil, nil)
	sending := *grant
	sending.Scopes = []string{"smtp"}
	var scrapes sync.WaitGroup
	for range 4 {
		scrapes.Go(func() {
			if _, err := AccessToken(context.Background(), "imap", grant); err != nil {
				t.Error(err)
			}
		})
		scrapes.Go(func() {
			if _, err := AccessToken(context.Background(), "smtp", &sending); err != nil {
				t.Error(err)
			}
		})
	}
	scrapes.Wait()
	// A reload that changes the grant keeps the refresh token.
	changed := *grant
	changed.Scopes = []string{"mail"}
	Tokens.Follow(mailCollector(&changed), nil)
	if token, err := AccessToken(context.Background(), "mail", &changed); err != nil || token != "access-3" {
		t.Errorf("after a reload: token %q, %v; want access-3", token, err)
	}
}

// expires_in is a number, or the text of one: the token is kept either way.
func TestALifetimeWrittenAsTextIsRead(t *testing.T) {
	for _, lifetime := range []string{`3600`, `"3600"`, `1e300`} {
		asked := 0
		endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			asked++
			_, _ = fmt.Fprintf(w, `{"access_token":"at","expires_in":%s}`, lifetime)
		}))
		saved := OAuthClient.Get()
		OAuthClient.Set(endpoint.Client())
		grant := &model.XOAuth2Config{TokenURL: endpoint.URL, ClientID: "app", GrantType: model.XOAuth2GrantClientCredentials, ClientSecretFile: testutil.WriteFile(t, "secret", "s3cret")}
		for range 2 {
			if token, err := AccessToken(context.Background(), "text", grant); err != nil || token != "at" {
				t.Errorf("%s: token %q, %v", lifetime, token, err)
			}
		}
		if asked != 1 {
			t.Errorf("expires_in %s: asked %d times, want 1", lifetime, asked)
		}
		OAuthClient.Set(saved)
		Tokens.Reset()
		endpoint.Close()
	}
}

func mailCollector(o *model.XOAuth2Config) []model.Collector {
	return []model.Collector{{Name: "mail", Request: model.RequestConfig{XOAuth2: o}}}
}

func tokenEntries() int {
	Tokens.mu.Lock()
	defer Tokens.mu.Unlock()
	return len(Tokens.entries)
}

// A reload keeps the tokens of a grant it left as it was, the rotated refresh
// token with them, and drops those of one it changed or removed.
func TestAReloadDropsTheTokensOfAGrantThatIsGone(t *testing.T) {
	grant := rotatingEndpoint(t, nil, nil)
	if token, err := AccessToken(context.Background(), "mail", grant); err != nil || token != "access-1" {
		t.Fatalf("token %q, %v", token, err)
	}
	same := *grant
	Tokens.Follow(mailCollector(&same), nil)
	Tokens.Forget("mail", grant)
	if token, err := AccessToken(context.Background(), "mail", grant); err != nil || token != "access-2" {
		t.Fatalf("after a reload that changed nothing: token %q, %v; want the rotated refresh token sent", token, err)
	}
	changed := *grant
	changed.Scopes = []string{"mail"}
	Tokens.Follow(mailCollector(&changed), nil)
	if n := tokenEntries(); n != 0 {
		t.Errorf("%d entries kept after the grant changed, want none", n)
	}
}

// A reload while a scrape asks for a token leaves its entry until the scrape
// is done: when the grant is back by then, what the endpoint answered is
// kept, and a second scrape waits instead of sending the same refresh token.
// When it is not, the entry goes with the scrape.
func TestAReloadDuringARefreshLosesNoRotatedToken(t *testing.T) {
	for _, back := range []bool{true, false} {
		t.Run(fmt.Sprintf("back %v", back), func(t *testing.T) {
			arrived, hold := make(chan struct{}, 2), make(chan struct{})
			grant := rotatingEndpoint(t, arrived, hold)
			var scrapes sync.WaitGroup
			scrape := func() {
				if token, err := AccessToken(context.Background(), "mail", grant); err != nil || token != "access-1" {
					t.Errorf("token %q, %v; want access-1", token, err)
				}
			}
			scrapes.Go(scrape)
			<-arrived
			Tokens.Follow(nil, nil)
			if n := tokenEntries(); n != 1 {
				t.Errorf("%d entries during the refresh, want 1", n)
			}
			want := 0
			if back {
				Tokens.Follow(mailCollector(grant), nil)
				scrapes.Go(scrape)
				want = 1
			}
			close(hold)
			scrapes.Wait()
			if n := tokenEntries(); n != want {
				t.Errorf("%d entries after the refresh, want %d", n, want)
			}
			if !back {
				return
			}
			Tokens.Forget("mail", grant)
			if token, err := AccessToken(context.Background(), "mail", grant); err != nil || token != "access-2" {
				t.Errorf("the next refresh: token %q, %v; want the rotated refresh token sent", token, err)
			}
		})
	}
}

// The cache holds maxTokenEntries at most: past it the entry used longest ago
// goes, but never one a scrape uses. An entry the endpoint gave nothing for,
// and one whose wait was given up, is not kept.
func TestTheTokensKeptAreBounded(t *testing.T) {
	c := &netTokenCache{entries: map[string]*netTokenEntry{}}
	start := time.Now()
	fill := func(key string, age time.Duration) func() {
		t.Helper()
		e, release, err := c.ask(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		c.answered(e, netToken{value: "t", expires: start.Add(time.Hour)})
		e.used = start.Add(-age)
		return release
	}
	inUse := fill("in use", 3*time.Hour)
	fill("oldest", 2*time.Hour)()
	for i := range maxTokenEntries {
		fill(strconv.Itoa(i), time.Hour)()
	}
	if n := len(c.entries); n != maxTokenEntries {
		t.Errorf("%d entries, want %d", n, maxTokenEntries)
	}
	if c.entries["in use"] == nil || c.entries["oldest"] != nil {
		t.Error("the entry evicted is not the one used longest ago that no scrape uses")
	}
	inUse()

	c = &netTokenCache{entries: map[string]*netTokenEntry{}}
	_, release, err := c.ask(context.Background(), "failed")
	if err != nil {
		t.Fatal(err)
	}
	given, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := c.ask(given, "failed"); err == nil {
		t.Error("a scrape whose time is up took the place of another")
	}
	release()
	if len(c.entries) != 0 {
		t.Errorf("%d entries kept for a grant that gave nothing", len(c.entries))
	}
}

// A login asks for its token while the mail server's connection is open, so
// at the exporter's limit of connections it does not wait for another one as
// long as logins that hold the others would have it.
func TestATokenRequestHoldsAConnection(t *testing.T) {
	defer fetch.SetSockets(1)()
	mail := fetch.CountSocket()
	defer mail.Leave()
	saved := OAuthClient.Get()
	OAuthClient.Set(&http.Client{Transport: fetch.CountedDefaultTransport()})
	t.Cleanup(func() { OAuthClient.Set(saved) })
	grant := &model.XOAuth2Config{GrantType: "client_credentials", TokenURL: "https://127.0.0.1:1/token", ClientID: "app", ClientSecretFile: testutil.WriteFile(t, "secret", "app-secret\n")}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if _, err := AccessToken(ctx, "app", grant); !errors.Is(err, fetch.ErrSocketLimit) || ctx.Err() != nil {
		t.Errorf("got %v", err)
	}
}

// More scrapes asking at once than tokens are kept leave no more than are
// kept once they have ended.
func TestTheTokensKeptAreBoundedAfterABurst(t *testing.T) {
	c := &netTokenCache{entries: map[string]*netTokenEntry{}}
	const burst = maxTokenEntries + 300
	release := make(chan struct{})
	var asking, done sync.WaitGroup
	asking.Add(burst)
	for i := range burst {
		done.Go(func() {
			e, leave, err := c.ask(context.Background(), strconv.Itoa(i))
			asking.Done()
			if err != nil {
				t.Error(err)
				return
			}
			<-release
			c.answered(e, netToken{value: "t", expires: time.Now().Add(time.Hour)})
			leave()
		})
	}
	asking.Wait()
	if n := len(c.entries); n != burst {
		t.Errorf("%d entries while %d scrapes ask, want each", n, burst)
	}
	close(release)
	done.Wait()
	if n := len(c.entries); n != maxTokenEntries {
		t.Errorf("%d tokens kept after a burst of %d, want %d", n, burst, maxTokenEntries)
	}
}

// A scrape whose deadline comes before the endpoint's answer loses neither the
// access token nor the refresh token that replaced the one sent: the next
// scrape has the first, and a login after it sends the second.
func TestAnAnswerAfterTheScrapesDeadlineIsKept(t *testing.T) {
	arrived, hold := make(chan struct{}, 4), make(chan struct{})
	grant := rotatingEndpoint(t, arrived, hold)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-arrived
		cancel()
	}()
	if _, err := AccessToken(ctx, "late", grant); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "for an access token") {
		t.Fatalf("a scrape given up: %v", err)
	}
	close(hold)
	for i, want := range []string{"access-1", "access-2"} {
		if token, err := AccessToken(context.Background(), "late", grant); err != nil || token != want {
			t.Fatalf("scrape %d after it: %q, %v, want %q", i+1, token, err, want)
		}
		Tokens.Forget("late", grant)
	}
	// A refresh token the endpoint takes no more needs a user.
	fetch.ResetRefreshTokens()
	if _, err := AccessToken(context.Background(), "late", grant); err == nil || !strings.Contains(err.Error(), "invalid_grant; the endpoint takes the refresh token no more: put a new one in refresh_token_file, such as with --login.authorize") {
		t.Errorf("a refresh token spent: %v", err)
	}
}
