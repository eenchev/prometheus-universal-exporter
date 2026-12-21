package mailauth

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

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

// grant: client_credentials asks the endpoint for an application's own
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
	grant := &model.XOAuth2Config{Grant: "client_credentials", TokenURL: endpoint.URL + "/token", ClientID: "app", ClientSecretFile: testutil.WriteFile(t, "secret", "app-secret\n"), Scopes: []string{"https://outlook.office365.com/.default"}}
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
		"grant: client_credentials without client_secret_file":        {Grant: "client_credentials", TokenURL: "https://login.example.com/token", ClientID: "app"},
		"refresh_token_file beside grant: client_credentials":         {Grant: "client_credentials", TokenURL: "https://login.example.com/token", ClientID: "app", ClientSecretFile: "/s", RefreshTokenFile: "/r"},
		`grant "password" is not refresh_token or client_credentials`: {Grant: "password", TokenURL: "https://login.example.com/token", ClientID: "app"},
		"token_file beside the keys of a grant":                       {Grant: "client_credentials", TokenFile: "/t"},
		"an application's own token is grant: client_credentials":     {TokenURL: "https://login.example.com/token", ClientID: "app", ClientSecretFile: "/s"},
	} {
		if err := checkNetXOAuth2(&o); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	if err := checkNetXOAuth2(&model.XOAuth2Config{Grant: "refresh_token", TokenURL: "https://login.example.com/token", ClientID: "app", RefreshTokenFile: "/r"}); err != nil {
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
	grant := &model.XOAuth2Config{Grant: "client_credentials", TokenURL: endpoint.URL + "/token", ClientID: "app", ClientSecretFile: testutil.WriteFile(t, "secret", "app-secret\n")}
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
