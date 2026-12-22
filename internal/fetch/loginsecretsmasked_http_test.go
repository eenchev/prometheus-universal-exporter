//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A server that refuses a login may answer with what it was sent, a form
// with its fields filled in again, under names of its own: the secrets the
// login sent, and the values its steps read, are masked in the answer the
// error shows, as they are and as a form or JSON writes them, while a value the
// configuration writes, which is no secret, stays.
func TestTheSecretsALoginSentAreMaskedInARefusalsAnswer(t *testing.T) {
	freshLogins(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			_, _ = io.WriteString(w, `nonce=n0nce-read`)
		default:
			sent, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `<input name="j_user" value="me@example.com"><input name="j_pw" value="hunter2 & co"> {"pw":"hunter2 \u0026 co"} you sent `+string(sent))
		}
	}))
	defer server.Close()
	files := secretFiles(t, map[string]string{"password": "hunter2 & co"})
	for name, login := range map[string]model.LoginConfig{
		"steps": {Type: "steps", Values: map[string]string{"username": "me@example.com"}, SecretFiles: files, Token: "token", Steps: []model.LoginStep{
			{URL: "/page", Extract: map[string]model.LoginExtract{"nonce": {Regex: `nonce=(\S+)`}}},
			{URL: "/signin", Form: map[string]string{"u": "{{login.username}}", "p": "{{login.password}}", "n": "{{login.nonce}}"}, Extract: map[string]model.LoginExtract{"token": {JSON: ".token"}}},
		}},
		"json": {Type: "json", URL: "/signin", Fields: map[string]string{"username": "me@example.com"}, FieldFiles: files, Token: ".token"},
	} {
		c := loginCollector(t, login)
		_, err := FetchCollector(context.Background(), server.URL+"/data", c, RequestOverrides{}, nil)
		if err == nil {
			t.Fatalf("%s: the login was not refused", name)
		}
		text := err.Error()
		for _, secret := range []string{"hunter2", "n0nce-read", " co", "+co"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s: the error shows %s: %s", name, secret, text)
			}
		}
		if !strings.Contains(text, "HTTP status 403") || !strings.Contains(text, `value="me@example.com"`) || !strings.Contains(text, `value="<redacted>"`) {
			t.Errorf("%s: the error is %s", name, text)
		}
		logins.reset()
	}
}

// A secret is masked however the answer writes it, and whole when another
// secret is part of it.
func TestASecretIsMaskedAsAnswersWriteIt(t *testing.T) {
	const secret = `p"w'/<é> &+x`
	for _, body := range []string{
		secret,
		`p%22w%27%2F%3C%C3%A9%3E+%26%2Bx`,
		`p%22w%27%2f%3c%c3%a9%3e%20%26%2bx`,
		`p\"w'/\u003cé\u003e \u0026+x`,
		`p\"w'/<é> &+x`,
		`p\"w'\/<é> &+x`,
		`p&#34;w&#39;/&lt;é&gt; &amp;+x`,
		`p&quot;w&#039;/&lt;é&gt; &amp;+x`,
		`p&quot;w&#x27;/&lt;é&gt; &amp;+x`,
	} {
		if got := string(withoutSecrets([]byte("sent ["+body+"]"), []string{secret})); got != "sent [<redacted>]" {
			t.Errorf("%s is shown as %s", body, got)
		}
	}
	if got := string(withoutSecrets([]byte("pw=admin-2026!"), []string{"admin", "admin-2026!"})); got != "pw=<redacted>" {
		t.Errorf("a secret that begins with another is shown as %s", got)
	}
}
