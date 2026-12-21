package mailauth

import (
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // G501: CRAM-MD5 (RFC 2195) is HMAC-MD5, which a server may speak alone
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// How the types that log in to a mail server (smtp, imap and pop3) choose
// their login. request.auth names the mechanism. plain, login and cram-md5
// use request.username and request.password_file. xoauth2 and oauthbearer
// use request.username and request.xoauth2, which says where the OAuth 2.0
// access token comes from.

// The mechanisms request.auth names.
const (
	AuthPlain       = "plain"
	AuthLogin       = "login"
	AuthCRAMMD5     = "cram-md5"
	AuthXOAuth2     = "xoauth2"
	AuthOAuthBearer = "oauthbearer"

	// The grants request.xoauth2 gets a token with at token_url.
	netGrantRefreshToken      = model.XOAuth2GrantRefreshToken
	netGrantClientCredentials = model.XOAuth2GrantClientCredentials

	// netOAuthAnswerLimit is the most of a token endpoint's answer that is
	// read: a token and its lifetime are a few kilobytes.
	netOAuthAnswerLimit = 64 << 10
)

// netAuthMechanisms are the mechanisms every mail type speaks, as
// request.auth names them.
var netAuthMechanisms = []string{AuthPlain, AuthLogin, AuthCRAMMD5, AuthXOAuth2, AuthOAuthBearer}

// AuthWithToken says whether a mechanism sends an access token, and no
// password.
func AuthWithToken(mechanism string) bool {
	return mechanism == AuthXOAuth2 || mechanism == AuthOAuthBearer
}

// CheckLogin checks a collector's auth, xoauth2, username and
// password_file against one another. It fills in auth: xoauth2 for a
// collector that sets only the block. sends says in a refusal why a
// password needs a name: "AUTH sends both". more are the mechanisms the
// type supports besides netAuthMechanisms, each with a password.
func CheckLogin(x *model.Collector, sends string, more ...string) error {
	r := &x.Request
	if r.Auth != "" && !slices.Contains(netAuthMechanisms, r.Auth) && !slices.Contains(more, r.Auth) {
		spoken := append(slices.Clone(more), netAuthMechanisms...)
		return fmt.Errorf("collector %q request.auth %q is not %s or %s", x.Name, r.Auth, strings.Join(spoken[:len(spoken)-1], ", "), spoken[len(spoken)-1])
	}
	if r.XOAuth2 != nil && r.Auth == "" {
		r.Auth = AuthXOAuth2
	}
	withToken := AuthWithToken(r.Auth)
	switch {
	case withToken && r.XOAuth2 == nil && !x.RequestNotMade:
		return fmt.Errorf("collector %q request.auth is %s without request.xoauth2, which says where the access token comes from: token_file, or token_url with refresh_token_file or grant: client_credentials", x.Name, r.Auth)
	case !withToken && r.XOAuth2 != nil:
		return fmt.Errorf("collector %q sets request.xoauth2, but request.auth is %s; leave auth out, or write xoauth2 or oauthbearer", x.Name, r.Auth)
	case withToken && r.PasswordFile != "":
		return fmt.Errorf("collector %q sets request.password_file beside xoauth2, which logs in with an access token and no password", x.Name)
	case (withToken || r.PasswordFile != "" || r.Auth != "") && r.Username == "":
		return fmt.Errorf("collector %q logs in without request.username; name the account, for Gmail the mailbox's address", x.Name)
	case r.Username != "" && !withToken && r.PasswordFile == "" && !x.RequestNotMade:
		return fmt.Errorf("collector %q sets request.username without request.password_file; %s, so name the file of the password, or request.xoauth2 for a token", x.Name, sends)
	}
	if o := r.XOAuth2; o != nil {
		if err := checkNetXOAuth2(o); err != nil {
			return fmt.Errorf("collector %q %w", x.Name, err)
		}
	}
	return nil
}

// CheckTargetLogin checks a static target's own account against how its
// collector logs in. A collector that logs in with a token sends no
// password, so a target's password_file would be read and never sent, and
// is refused. The target's username alone is the mailbox the collector's
// token logs in to, as many application tokens allow (WithTargetAccount).
func CheckTargetLogin(c *model.Collector, t *model.StaticTarget) error {
	if (c.Request.XOAuth2 != nil || AuthWithToken(c.Request.Auth)) && t.Request.PasswordFile != "" {
		return fmt.Errorf("request.password_file is set, but collector %q logs in with xoauth2, which sends its access token and no password; name the target's mailbox with request.username alone, or give it a collector of its own", c.Name)
	}
	return fetch.CheckNetTargetAccount(t)
}

// checkNetXOAuth2 requires request.xoauth2 to have one source of the
// token: a file, or a grant with its endpoint and client. The refresh
// token grant needs its refresh token, and the client credentials grant
// its secret.
func checkNetXOAuth2(o *model.XOAuth2Config) error {
	grant := o.Grant != "" || o.TokenURL != "" || o.ClientID != "" || o.ClientIDFile != "" || o.ClientSecretFile != "" || o.RefreshTokenFile != "" || len(o.Scopes) > 0
	switch {
	case o.Grant != "" && !slices.Contains(model.XOAuth2Grants, o.Grant):
		return fmt.Errorf("request.xoauth2.grant %q is not %s", o.Grant, model.Choices(model.XOAuth2Grants))
	case o.TokenFile != "" && grant:
		return errors.New("request.xoauth2 sets token_file beside the keys of a grant; the token comes from the file or from token_url, not both")
	case o.TokenFile != "":
		return nil
	case o.TokenURL == "":
		return errors.New("request.xoauth2 names neither token_file nor token_url; say where the access token comes from")
	case o.Grant == netGrantClientCredentials && o.RefreshTokenFile != "":
		return errors.New("request.xoauth2 sets refresh_token_file beside grant: client_credentials, which asks for a token with the client's id and secret alone")
	case o.Grant == netGrantClientCredentials && o.ClientSecretFile == "":
		return errors.New("request.xoauth2 sets grant: client_credentials without client_secret_file, the secret the endpoint knows the client by")
	case o.Grant != netGrantClientCredentials && o.RefreshTokenFile == "":
		return errors.New("request.xoauth2 sets token_url without refresh_token_file, the refresh token the endpoint trades for an access token; an application's own token is grant: client_credentials")
	case (o.ClientID == "") == (o.ClientIDFile == ""):
		return errors.New("request.xoauth2 needs one of client_id and client_id_file")
	}
	u, err := url.Parse(o.TokenURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("request.xoauth2.token_url %q is not an https:// URL of a token endpoint, without credentials or a fragment", fetch.RedactText(o.TokenURL))
	}
	return nil
}

// XOAuth2Credential is what an XOAUTH2 login sends, before base64.
func XOAuth2Credential(user, token string) string {
	return "user=" + user + "\x01auth=Bearer " + token + "\x01\x01"
}

// OAuthBearerCredential is what an OAUTHBEARER login sends, before
// base64 (RFC 7628 § 3.1): the account as the authorization identity, with
// its = and , escaped as in RFC 5801, the server's host and port, and the
// token.
func OAuthBearerCredential(user, hostPort, token string) string {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		host, port = hostPort, ""
	}
	message := "n,a=" + strings.NewReplacer("=", "=3D", ",", "=2C").Replace(user) + ",\x01host=" + host
	if port != "" {
		message += "\x01port=" + port
	}
	return message + "\x01auth=Bearer " + token + "\x01\x01"
}

// OAuthBearerEnd is what ends an OAUTHBEARER login the server refused:
// its refusal comes as a challenge that holds the error, which the client
// answers with one byte, %x01, here in base64 (RFC 7628 § 3.2.3).
const OAuthBearerEnd = "AQ=="

// CRAMMD5Response is the answer to a CRAM-MD5 challenge, both in
// base64 (RFC 2195): the account and the HMAC-MD5 of the challenge keyed
// by the password, in hexadecimal.
func CRAMMD5Response(user, password, challenge string) (string, error) {
	text, err := base64.StdEncoding.DecodeString(strings.TrimSpace(challenge))
	if err != nil {
		return "", errors.New("the challenge is not base64")
	}
	mac := hmac.New(md5.New, []byte(password))
	_, _ = mac.Write(text)
	return base64.StdEncoding.EncodeToString([]byte(user + " " + hex.EncodeToString(mac.Sum(nil)))), nil
}

// netTokenCache keeps the access token the refresh token grant gave each
// collector until shortly before it expires.
type netTokenCache struct {
	mu     sync.Mutex
	tokens map[string]netToken
	// rotated are the refresh tokens that endpoints answered in place of
	// the files', by the same key (netRotation).
	rotated map[string]netRotation
	// asking holds, for each key, a channel of one place that the scrape
	// asking the endpoint takes. The others wait for its token: an endpoint
	// that rotates refresh tokens takes one sent twice for a stolen one,
	// and revokes them all.
	asking map[string]chan struct{}
}

// netRotation is a refresh token answered in place of the file's, as an
// oauth2 login keeps it (fetch.oauth2Rotated): current is sent until the
// file holds something else than file, what it held then.
type netRotation struct {
	file, current string
}

// refreshToken is the refresh token to send for key: file, the file's, or
// the one the endpoint answered in its place.
func (c *netTokenCache) refreshToken(key, file string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.rotated[key]; ok && r.file == file {
		return r.current
	}
	return file
}

// kept is the token kept for key while it lasts.
func (c *netTokenCache) kept(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.tokens[key]
	return t.value, ok && time.Until(t.expires) > netTokenMargin
}

// ask waits for the scrape asking for key's token, if one is, and takes its
// place until release is called.
func (c *netTokenCache) ask(ctx context.Context, key string) (release func(), err error) {
	c.mu.Lock()
	place := c.asking[key]
	if place == nil {
		place = make(chan struct{}, 1)
		c.asking[key] = place
	}
	c.mu.Unlock()
	select {
	case place <- struct{}{}:
		return func() { <-place }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for the access token another scrape asks for: %w", ctx.Err())
	}
}

type netToken struct {
	value   string
	expires time.Time
}

// Tokens are the access tokens got at a token_url, kept by collector and
// grant until shortly before they expire.
var Tokens = &netTokenCache{tokens: map[string]netToken{}, rotated: map[string]netRotation{}, asking: map[string]chan struct{}{}}

// netTokenMargin is how long before its expiry a token is fetched again.
const netTokenMargin = time.Minute

func netTokenKey(collector string, o *model.XOAuth2Config) string {
	return strings.Join([]string{collector, o.Grant, o.TokenURL, o.ClientID, o.ClientIDFile, o.ClientSecretFile, o.RefreshTokenFile, strings.Join(o.Scopes, " ")}, "\x00")
}

func (c *netTokenCache) Forget(collector string, o *model.XOAuth2Config) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, netTokenKey(collector, o))
}

// OAuthClient makes the token request; tests replace it.
var OAuthClient = hook.New(&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})

// AccessToken is the access token an XOAUTH2 or OAUTHBEARER login
// sends: what token_file holds, read at every scrape, or what the grant
// answers, kept until a minute before it expires.
func AccessToken(ctx context.Context, collector string, o *model.XOAuth2Config) (string, error) {
	if o.TokenFile != "" {
		token, err := fetch.ReadCredentialFile(o.TokenFile)
		if err != nil {
			return "", fmt.Errorf("reading request.xoauth2.token_file: %w", err)
		}
		if token == "" {
			return "", fmt.Errorf("request.xoauth2.token_file %s is empty", o.TokenFile)
		}
		return token, nil
	}
	key := netTokenKey(collector, o)
	if token, ok := Tokens.kept(key); ok {
		return token, nil
	}
	release, err := Tokens.ask(ctx, key)
	if err != nil {
		return "", err
	}
	defer release()
	if token, ok := Tokens.kept(key); ok {
		return token, nil
	}
	refreshFile := ""
	form := url.Values{"grant_type": {netGrantRefreshToken}}
	if o.Grant == netGrantClientCredentials {
		form.Set("grant_type", netGrantClientCredentials)
	}
	for _, file := range []struct{ key, name, path string }{
		{"client_id", "client_id_file", o.ClientIDFile},
		{"client_secret", "client_secret_file", o.ClientSecretFile},
		{"refresh_token", "refresh_token_file", o.RefreshTokenFile},
	} {
		if file.path == "" {
			continue
		}
		value, err := fetch.ReadCredentialFile(file.path)
		if err != nil {
			return "", fmt.Errorf("reading request.xoauth2.%s: %w", file.name, err)
		}
		if value == "" {
			return "", fmt.Errorf("request.xoauth2.%s %s is empty", file.name, file.path)
		}
		if file.key == "refresh_token" {
			refreshFile, value = value, Tokens.refreshToken(key, value)
		}
		form.Set(file.key, value)
	}
	if o.ClientID != "" {
		form.Set("client_id", o.ClientID)
	}
	if len(o.Scopes) > 0 {
		form.Set("scope", strings.Join(o.Scopes, " "))
	}
	shown := fetch.RedactText(o.TokenURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("request.xoauth2.token_url %s: %w", shown, fetch.RedactURLErrors(err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	fetch.TraceRequest(ctx, http.MethodPost, shown, http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, "", false)
	// Its phases are timed as an http request's are, when the trip records
	// its requests.
	var trip *fetch.TripTrace
	if fetch.Tracing(ctx) {
		trip = fetch.NewTripTrace(ctx, time.Now())
		req = req.WithContext(httptrace.WithClientTrace(ctx, trip.Hooks()))
	}
	resp, err := OAuthClient.Get().Do(req) // #nosec G704 -- the configuration's token endpoint
	if err != nil {
		trip.RecordPhases()
		err = fmt.Errorf("asking %s for an access token: %w", shown, fetch.NetFailure(ctx, fetch.RedactURLErrors(err)))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, netOAuthAnswerLimit))
	if err != nil {
		err = fmt.Errorf("reading the answer of %s: %w", shown, fetch.NetFailure(ctx, err))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return "", err
	}
	fetch.TraceAnswer(ctx, resp.Status, resp.StatusCode >= 400)
	var answer struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiresIn    float64 `json:"expires_in"`
		Error        string  `json:"error"`
		Description  string  `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &answer)
	if resp.StatusCode != http.StatusOK || answer.AccessToken == "" {
		why := answer.Error
		if answer.Description != "" {
			why += ": " + answer.Description
		}
		if why == "" {
			why = "no access_token in its answer"
		}
		return "", model.Errorf("the token endpoint %s answered HTTP status %d, %s", shown, resp.StatusCode, model.Bare(fetch.NetShown(why)))
	}
	if refreshFile != "" && answer.RefreshToken != "" && answer.RefreshToken != form.Get("refresh_token") {
		Tokens.mu.Lock()
		Tokens.rotated[key] = netRotation{file: refreshFile, current: answer.RefreshToken}
		Tokens.mu.Unlock()
	}
	lifetime := time.Duration(answer.ExpiresIn * float64(time.Second))
	if lifetime > 0 {
		Tokens.mu.Lock()
		Tokens.tokens[key] = netToken{value: answer.AccessToken, expires: time.Now().Add(lifetime)}
		Tokens.mu.Unlock()
	}
	return answer.AccessToken, nil
}

// XOAuth2FileWarnings reads, for --dry-run, the files of request.xoauth2,
// which a scrape reads when it needs a token.
func XOAuth2FileWarnings(c *model.Collector, t *model.StaticTarget) []string {
	o := c.Request.XOAuth2
	if o == nil || t != nil {
		return nil
	}
	var warnings []string
	for _, file := range []struct{ name, path string }{
		{"token_file", o.TokenFile}, {"client_id_file", o.ClientIDFile}, {"client_secret_file", o.ClientSecretFile}, {"refresh_token_file", o.RefreshTokenFile},
	} {
		if file.path == "" {
			continue
		}
		value, err := fetch.ReadCredentialFile(file.path)
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("collector %q: request.xoauth2.%s: %v; a scrape would fail on it now (the file is read when a token is needed, so one put in place later is used then)", c.Name, file.name, err))
		case value == "":
			warnings = append(warnings, fmt.Sprintf("collector %q: request.xoauth2.%s %s is empty; a scrape would fail on it now", c.Name, file.name, file.path))
		}
	}
	return warnings
}
