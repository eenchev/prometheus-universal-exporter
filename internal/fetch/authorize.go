package fetch

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// The first refresh token of a login with the refresh token grant: a user
// signs in once in a browser and consents, the service sends the browser back
// to a redirect URL with a code, and the code is exchanged for the token
// (RFC 6749 § 4.1, the authorization code grant, with PKCE, RFC 7636). The
// command line's --login.authorize runs it; a scrape never does. It is outside
// the build tags of the types that log in, which each say how theirs asks its
// token endpoint (RequestType.CodeGrant).

// CodeGrant is what a collector's login says of its client and its token
// endpoint.
type CodeGrant struct {
	// TokenURL is the token endpoint.
	TokenURL string
	// ClientID and ClientSecret are the client's, the secret "" for a
	// public client.
	ClientID, ClientSecret string
	// SecretInHeader sends the id and the secret as a Basic credential,
	// not as parameters of the form.
	SecretInHeader bool
	Scopes         []string
	// Params are sent with the exchange, besides the grant's own.
	Params map[string]string
	// RefreshTokenFile is the login's refresh_token_file.
	RefreshTokenFile string
	// Do sends the exchange as the login's own requests are sent.
	Do func(*http.Request) (*http.Response, error)
}

// Authorization is one sign-in: what the browser is sent with and what the
// answer is checked against.
type Authorization struct {
	grant    *CodeGrant
	redirect string
	state    string
	verifier string
}

// CodeGrantOf is the code grant of c's login, or why it has none.
func CodeGrantOf(c *model.Collector) (*CodeGrant, error) {
	if rt := RequestTypeOf(c); rt != nil && rt.CodeGrant != nil {
		return rt.CodeGrant(c)
	}
	return nil, fmt.Errorf("collector %q has the request type %s, which has no login with a refresh token", c.Name, c.Request.Type)
}

// Authorize begins a sign-in whose answer comes to the URL redirect.
func (g *CodeGrant) Authorize(redirect string) *Authorization {
	return &Authorization{grant: g, redirect: redirect, state: rand.Text(), verifier: rand.Text() + rand.Text()}
}

// URL is the page to open in the browser: the service's authorization
// endpoint, whose own query is kept, with the request's parameters.
func (a *Authorization) URL(endpoint *url.URL) string {
	u := *endpoint
	query := u.Query()
	digest := sha256.Sum256([]byte(a.verifier))
	for name, value := range map[string]string{
		"response_type": "code", "client_id": a.grant.ClientID, "redirect_uri": a.redirect, "state": a.state,
		"code_challenge": base64.RawURLEncoding.EncodeToString(digest[:]), "code_challenge_method": "S256",
	} {
		query.Set(name, value)
	}
	if len(a.grant.Scopes) > 0 {
		query.Set("scope", strings.Join(a.grant.Scopes, " "))
	}
	u.RawQuery = query.Encode()
	return u.String()
}

// ErrOtherSignIn is an answer that is not this sign-in's.
var ErrOtherSignIn = errors.New("the answer is not this sign-in's: its state is another; open the URL printed last")

// Code is the code of the query of the redirect URL the browser was sent back
// to. ErrOtherSignIn leaves the sign-in waiting; any other error ends it.
func (a *Authorization) Code(query url.Values) (string, error) {
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(a.state)) != 1 {
		return "", ErrOtherSignIn
	}
	if refused := query.Get("error"); refused != "" {
		said := NetShown(refused)
		if description := query.Get("error_description"); description != "" {
			said += ": " + NetShown(description)
		}
		return "", fmt.Errorf("the service refused the sign-in: %s", said)
	}
	code := query.Get("code")
	if code == "" {
		return "", errors.New("the service's answer holds no code")
	}
	return code, nil
}

// maxTokenAnswer is the most of a token endpoint's answer that is read.
const maxTokenAnswer = 64 << 10

// RefreshToken exchanges code for the refresh token.
func (a *Authorization) RefreshToken(ctx context.Context, code string) (string, error) {
	g := a.grant
	form := url.Values{}
	for name, value := range g.Params {
		form.Set(name, value)
	}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", a.redirect)
	form.Set("code_verifier", a.verifier)
	header := g.SecretInHeader && g.ClientSecret != ""
	if !header {
		form.Set("client_id", g.ClientID)
		if g.ClientSecret != "" {
			form.Set("client_secret", g.ClientSecret)
		}
	}
	shown := redact.Text(g.TokenURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("the token endpoint %s: %w", shown, redact.URLErrors(err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if header {
		req.SetBasicAuth(url.QueryEscape(g.ClientID), url.QueryEscape(g.ClientSecret))
	}
	resp, err := g.Do(req)
	if err != nil {
		return "", fmt.Errorf("asking the token endpoint %s: %w", shown, redact.URLErrors(err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenAnswer))
	if err != nil {
		return "", fmt.Errorf("reading the answer of the token endpoint %s: %w", shown, err)
	}
	var answer struct {
		RefreshToken string `json:"refresh_token"`
		AccessToken  string `json:"access_token"`
		Error        string `json:"error"`
		Description  string `json:"error_description"`
	}
	// An answer that is no JSON leaves every field empty, which is said below.
	_ = json.Unmarshal(raw, &answer)
	switch {
	case resp.StatusCode != http.StatusOK || answer.Error != "":
		why := answer.Error
		if answer.Description != "" {
			why += ": " + answer.Description
		}
		if why == "" {
			why = "no error in its answer"
		}
		for _, secret := range []string{code, a.verifier, g.ClientSecret} {
			if secret != "" {
				why = strings.ReplaceAll(why, secret, "***")
			}
		}
		return "", fmt.Errorf("the token endpoint %s answered HTTP status %d, %s", shown, resp.StatusCode, NetShown(why))
	case answer.RefreshToken != "":
		return answer.RefreshToken, nil
	case answer.AccessToken != "":
		return "", fmt.Errorf("the token endpoint %s answered an access token and no refresh token; ask for offline access, by the login's scopes (such as offline_access) or by the authorization URL's query (such as access_type=offline&prompt=consent for Google), as the service documents it", shown)
	}
	return "", fmt.Errorf("the answer of the token endpoint %s holds no refresh token", shown)
}

// CheckTokenFile refuses a path a refresh token could not be written to, so
// that a user does not sign in for a token that is then lost.
func CheckTokenFile(path string) error {
	if IsSecretReference(path) {
		return fmt.Errorf("%s is in a secret store, which the exporter only reads; name a file to write the token to, and put it in the store", redact.Text(path))
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return fmt.Errorf("%s is a directory", path)
	}
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("the directory of %s cannot be written: %w", path, err)
	}
	return errors.Join(temp.Close(), os.Remove(temp.Name()))
}

// WriteTokenFile writes a refresh token to path, readable by the user the
// command runs as alone.
func WriteTokenFile(path, token string) error {
	raw := []byte(token + "\n")
	err := writeFileAtomically(path, raw)
	if err == nil {
		return nil
	}
	// A file mounted by itself, as a container's volume may be, cannot be
	// replaced, only written.
	if os.WriteFile(path, raw, 0o600) == nil {
		return nil
	}
	return err
}
