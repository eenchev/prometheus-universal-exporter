package mailauth

import (
	"bytes"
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
		return fmt.Errorf("collector %q request.auth is %s without request.xoauth2, which says where the access token comes from: token_file, or token_url with refresh_token_file or grant_type: client_credentials", x.Name, r.Auth)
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
	grant := o.GrantType != "" || o.TokenURL != "" || o.ClientID != "" || o.ClientIDFile != "" || o.ClientSecretFile != "" || o.RefreshTokenFile != "" || o.KeepFile != "" || len(o.Scopes) > 0
	switch {
	case o.GrantType != "" && !slices.Contains(model.XOAuth2Grants, o.GrantType):
		return fmt.Errorf("request.xoauth2.grant_type %q is not %s", o.GrantType, model.Choices(model.XOAuth2Grants))
	case o.TokenFile != "" && grant:
		return errors.New("request.xoauth2 sets token_file beside the keys of a grant; the token comes from the file or from token_url, not both")
	case o.TokenFile != "":
		return nil
	case o.TokenURL == "":
		return errors.New("request.xoauth2 names neither token_file nor token_url; say where the access token comes from")
	case o.GrantType == netGrantClientCredentials && o.RefreshTokenFile != "":
		return errors.New("request.xoauth2 sets refresh_token_file beside grant_type: client_credentials, which asks for a token with the client's id and secret alone")
	case o.GrantType == netGrantClientCredentials && o.ClientSecretFile == "":
		return errors.New("request.xoauth2 sets grant_type: client_credentials without client_secret_file, the secret the endpoint knows the client by")
	case o.GrantType != netGrantClientCredentials && o.RefreshTokenFile == "":
		return errors.New("request.xoauth2 sets token_url without refresh_token_file, the refresh token the endpoint trades for an access token; an application's own token is grant_type: client_credentials")
	case o.GrantType == netGrantClientCredentials && o.KeepFile != "":
		return errors.New("request.xoauth2 sets keep_file beside grant_type: client_credentials, which has no refresh token to keep")
	case (o.ClientID == "") == (o.ClientIDFile == ""):
		return errors.New("request.xoauth2 needs one of client_id and client_id_file")
	}
	u, err := url.Parse(o.TokenURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("request.xoauth2.token_url %q is not an https:// URL of a token endpoint, without credentials or a fragment", fetch.RedactText(o.TokenURL))
	}
	if o.KeepFile != "" {
		return fetch.CheckKeepFile("request.xoauth2.keep_file", o.KeepFile, o.RefreshTokenFile)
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

// maxTokenEntries bounds the grants whose tokens are kept. The configuration
// in force has far fewer, or its static targets each have one, which are kept
// beside them (fetch.StaticTargets); those of a debug run's edited collectors
// come on top until the next reload.
const maxTokenEntries = 1000

// mostTokens is how many grants' tokens are kept.
func mostTokens() int { return maxTokenEntries + fetch.StaticTargets() }

// netTokenCache keeps, for each collector and grant (netTokenKey), the
// access token the token endpoint answered. An entry is there while it holds
// one, or while a scrape uses it. A reload drops those the configuration no
// longer has (Follow). The refresh token an endpoint answers in place of the
// file's is kept apart, for every collector that sends the same one
// (fetch.TakeRefreshTurn).
type netTokenCache struct {
	mu      sync.Mutex
	entries map[string]*netTokenEntry
}

// netTokenEntry is what is kept for one grant. Its fields are the cache's
// to lock, asking excepted.
type netTokenEntry struct {
	// token is the access token, kept until shortly before it expires.
	token netToken
	// asking is a channel of one place that the scrape asking the endpoint
	// takes. The others wait for its token.
	asking chan struct{}
	// users are the scrapes that ask or wait. The entry stays while there
	// are any.
	users int
	// stale says the configuration in force no longer has the grant: the
	// entry goes with its last user.
	stale bool
	used  time.Time
}

type netToken struct {
	value   string
	expires time.Time
}

// kept is the token kept for key while it lasts.
func (c *netTokenCache) kept(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[key]
	if e == nil || time.Until(e.token.expires) <= netTokenMargin {
		return "", false
	}
	e.used = time.Now()
	return e.token.value, true
}

// ask waits for the scrape asking for key's token, if one is, and takes its
// place until release is called.
func (c *netTokenCache) ask(ctx context.Context, key string) (e *netTokenEntry, release func(), err error) {
	c.mu.Lock()
	e = c.entries[key]
	if e == nil {
		c.trimLocked(mostTokens() - 1)
		e = &netTokenEntry{asking: make(chan struct{}, 1)}
		c.entries[key] = e
	}
	e.users++
	e.used = time.Now()
	c.mu.Unlock()
	select {
	case e.asking <- struct{}{}:
		return e, func() {
			<-e.asking
			c.leave(key, e)
		}, nil
	case <-ctx.Done():
		c.leave(key, e)
		return nil, nil, fmt.Errorf("waiting for the access token another scrape asks for: %w", ctx.Err())
	}
}

// leave takes a user off e, and drops e after its last one when nothing is
// kept in it or the configuration no longer has it. More entries than are kept
// may have been in use at once, so those that are too many go then.
func (c *netTokenCache) leave(key string, e *netTokenEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.users--
	c.dropLocked(key, e)
	c.trimLocked(mostTokens())
}

// dropLocked drops e when no scrape uses it and it is stale or empty.
func (c *netTokenCache) dropLocked(key string, e *netTokenEntry) {
	if e.users == 0 && (e.stale || e.token.value == "") {
		delete(c.entries, key)
	}
}

// trimLocked drops entries until at most most are left, the ones used longest
// ago first, but none that a scrape uses.
func (c *netTokenCache) trimLocked(most int) {
	used := func(e *netTokenEntry) time.Time { return e.used }
	fetch.DropOldest(c.entries, most, used, func(_ string, e *netTokenEntry) bool { return e.users == 0 })
}

// answered keeps the access token the endpoint answered for e, when it says
// how long it lasts.
func (c *netTokenCache) answered(e *netTokenEntry, access netToken) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !access.expires.IsZero() {
		e.token = access
	}
}

// Follow drops what is kept for the grants that no collector in force has: of
// a collector removed, or whose request.xoauth2 changed. One a scrape is
// asking for goes when the scrape is done, unless a reload brings it back
// before (fetch.RequestType.Follow).
func (c *netTokenCache) Follow(collectors []model.Collector, _ []model.StaticTarget) {
	wanted := map[string]bool{}
	for i := range collectors {
		if o := collectors[i].Request.XOAuth2; o != nil {
			wanted[netTokenKey(collectors[i].Name, o)] = true
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, e := range c.entries {
		e.stale = !wanted[key]
		c.dropLocked(key, e)
	}
}

// Reset forgets every token, for the exporter's shutdown.
func (c *netTokenCache) Reset() {
	c.Follow(nil, nil)
	fetch.ResetRefreshTokens()
}

// Tokens are the tokens got at a token_url, kept by collector and grant.
var Tokens = &netTokenCache{entries: map[string]*netTokenEntry{}}

// netTokenMargin is how long before its expiry a token is fetched again.
const netTokenMargin = time.Minute

func netTokenKey(collector string, o *model.XOAuth2Config) string {
	return strings.Join([]string{collector, o.GrantType, o.TokenURL, o.ClientID, o.ClientIDFile, o.ClientSecretFile, o.RefreshTokenFile, o.KeepFile, strings.Join(o.Scopes, " ")}, "\x00")
}

// Forget drops the access token kept, after a server refused it, so the next
// scrape asks for another. The refresh token to ask with is kept.
func (c *netTokenCache) Forget(collector string, o *model.XOAuth2Config) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := netTokenKey(collector, o)
	if e := c.entries[key]; e != nil {
		e.token = netToken{}
		c.dropLocked(key, e)
	}
}

// OAuthClient makes the token request; tests replace it.
var OAuthClient = hook.New(&http.Client{Transport: fetch.CountedDefaultTransport(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})

// tokenRequestTimeout bounds asking the token endpoint.
const tokenRequestTimeout = 30 * time.Second

// AccessToken is the access token an XOAUTH2 or OAUTHBEARER login
// sends: what token_file holds, read at every scrape, or what the grant
// answers, kept until a minute before it expires.
//
// The endpoint is asked apart from the scrape, within tokenRequestTimeout, so
// one whose deadline comes first leaves the answer to the next: an endpoint
// that rotates refresh tokens has then replaced the one sent, and an answer
// not read would lose the new one.
func AccessToken(ctx context.Context, collector string, o *model.XOAuth2Config) (string, error) {
	if o.TokenFile != "" {
		return fetch.RequiredCredential("request.xoauth2.token_file", o.TokenFile)
	}
	key := netTokenKey(collector, o)
	if token, ok := Tokens.kept(key); ok {
		return token, nil
	}
	entry, release, err := Tokens.ask(ctx, key)
	if err != nil {
		return "", err
	}
	if token, ok := Tokens.kept(key); ok {
		release()
		return token, nil
	}
	type result struct {
		token string
		err   error
	}
	asked := make(chan result, 1)
	go func() {
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenRequestTimeout)
		defer cancel()
		var token netToken
		err := fetch.PanicToError(func() (err error) {
			token, err = requestToken(detached, o)
			return err
		})
		if err == nil {
			Tokens.answered(entry, token)
		}
		// The entry is let go before the scrape has its answer, so that
		// nothing after the scrape finds it still in use.
		release()
		asked <- result{token.value, err}
	}()
	select {
	case r := <-asked:
		return r.token, r.err
	case <-ctx.Done():
		err := fmt.Errorf("asking %s for an access token: %w", fetch.RedactText(o.TokenURL), ctx.Err())
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return "", err
	}
}

// requestToken asks the token endpoint for an access token.
func requestToken(ctx context.Context, o *model.XOAuth2Config) (netToken, error) {
	var turn *fetch.RefreshTurn
	form := url.Values{"grant_type": {netGrantRefreshToken}}
	if o.GrantType == netGrantClientCredentials {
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
		value, err := fetch.RequiredCredential("request.xoauth2."+file.name, file.path)
		if err != nil {
			return netToken{}, err
		}
		if file.key == "refresh_token" {
			if turn, err = fetch.TakeRefreshTurn(ctx, o.TokenURL, "", value, o.KeepFile); err != nil {
				return netToken{}, err
			}
			defer turn.Release()
			value = turn.Token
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
	// The login that needs the token waits on the mail server's connection.
	req, err := http.NewRequestWithContext(fetch.HoldingSocket(ctx), http.MethodPost, o.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return netToken{}, fmt.Errorf("request.xoauth2.token_url %s: %w", shown, fetch.RedactURLErrors(err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	fetch.TraceRequest(ctx, http.MethodPost, shown, http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}, "", false)
	// Its phases are timed as an http request's are, when the trip records
	// its requests.
	var trip *fetch.TripTrace
	if fetch.Tracing(ctx) {
		trip = fetch.NewTripTrace(ctx, time.Now())
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), trip.Hooks()))
	}
	resp, err := OAuthClient.Get().Do(req) // #nosec G704 -- the configuration's token endpoint
	if err != nil {
		trip.RecordPhases()
		err = fmt.Errorf("asking %s for an access token: %w", shown, fetch.NetFailure(ctx, fetch.RedactURLErrors(err)))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return netToken{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, netOAuthAnswerLimit))
	if err != nil {
		err = fmt.Errorf("reading the answer of %s: %w", shown, fetch.NetFailure(ctx, err))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return netToken{}, err
	}
	fetch.TraceAnswer(ctx, resp.Status, resp.StatusCode >= 400)
	var answer struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		// ExpiresIn is a number, or the text of one, as some endpoints
		// write it.
		ExpiresIn   any    `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(bytes.TrimPrefix(raw, []byte("\ufeff")), &answer)
	if resp.StatusCode != http.StatusOK || answer.AccessToken == "" {
		why := answer.Error
		if answer.Description != "" {
			why += ": " + answer.Description
		}
		if why == "" {
			why = "no access_token in its answer"
		}
		return netToken{}, turn.Refused(answer.Error, model.Errorf("the token endpoint %s answered HTTP status %d, %s", shown, resp.StatusCode, model.Bare(fetch.NetShown(why))))
	}
	access := netToken{value: answer.AccessToken}
	if lifetime, ok := fetch.TokenSeconds(answer.ExpiresIn); ok {
		access.expires = time.Now().Add(lifetime)
	}
	if turn != nil {
		turn.Answered(answer.RefreshToken)
	}
	return access, nil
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
	return append(warnings, fetch.KeepFileWarnings(fmt.Sprintf("collector %q: request.xoauth2.keep_file", c.Name), o.KeepFile, fetch.RefreshTokenLost)...)
}

// CodeGrant is how a user's sign-in gets the refresh token of the collector's
// request.xoauth2 (fetch.RequestType.CodeGrant).
func CodeGrant(c *model.Collector) (*fetch.CodeGrant, error) {
	o := c.Request.XOAuth2
	if o == nil || o.RefreshTokenFile == "" {
		return nil, fmt.Errorf("collector %q has no request.xoauth2 with a refresh_token_file, the refresh token a sign-in gets", c.Name)
	}
	grant := &fetch.CodeGrant{TokenURL: o.TokenURL, ClientID: o.ClientID, Scopes: o.Scopes, RefreshTokenFile: o.RefreshTokenFile, Do: OAuthClient.Get().Do}
	var err error
	if o.ClientIDFile != "" {
		if grant.ClientID, err = fetch.RequiredCredential("request.xoauth2.client_id_file", o.ClientIDFile); err != nil {
			return nil, err
		}
	}
	if o.ClientSecretFile != "" {
		if grant.ClientSecret, err = fetch.RequiredCredential("request.xoauth2.client_secret_file", o.ClientSecretFile); err != nil {
			return nil, err
		}
	}
	return grant, nil
}
