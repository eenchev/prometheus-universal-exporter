//go:build !select_request_types || request_type_http || request_type_graphite

package fetch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// request.login reaches a target that issues its own token, instead of one
// the operator can put in a file. Before the request, the exporter logs in
// and sends the returned token on the request. By default it goes in
// Authorization as a bearer token, unless the login says otherwise. There
// are two kinds of login:
//
//   - json posts a JSON object to the login URL. The object holds the fields
//     written in the configuration and those read from files (field_files).
//     The token is read from the response: from its body with a jq
//     expression (token), from a response header (token_header), or from a
//     cookie the response sets (token_cookie), which is then sent back as
//     that cookie.
//   - oauth2 asks a token endpoint for a token with golang.org/x/oauth2's
//     clientcredentials, using the client credentials grant (RFC 6749 § 4.4).
//     It can also use the refresh token grant (§ 6), with the refresh token
//     read from refresh_token_file. That grant is for an API that acts on a
//     user's account after the user consented once, such as Gmail's or
//     Microsoft Graph's mail.
//
// Only the configuration decides where a login goes, never a probe.
// login.url is either absolute and fixed for the collector, or a path from
// the root resolved against the target's scheme, host and port. Those are
// the only parts a probe chooses. A relative login.url is also sent with the
// request's Host override (hostOverride): the virtual host asked for on a
// target reached by its IP address. An absolute one names its own host and
// is not. In both cases the login request:
//   - is held to the collector's allowed_schemes, allowed_targets and
//     denied_targets, like the request;
//   - follows no redirect;
//   - is sent with login.tls, or the collector's request.tls, never with
//     changes from a probe parameter or a static target's
//     request.insecure_skip_verify.
//
// The secrets are read from their files at each login, so the next login
// uses a rotated one.
//
// loginCache keeps a token per collector, login, URL it was sent to and Host
// it was sent with, until shortly before it expires. It is refreshed when a
// tenth of its life is left or 30 seconds are left, whichever comes first,
// and never later than half way through it. A token whose response gives no
// lifetime is kept for login.ttl, or, without it, until the target refuses
// it. Probes that need the same token while it is being fetched wait for
// that one login. When a target answers 401, the token used is dropped and
// the request is sent once more with a token from a new login. That retry is
// not one of request.retry's attempts and is made within the probe's
// deadline.

// loginStage names the stage a failed login is reported under, in logs, the
// probe's answer and a debug report.
const loginStage = "login"

// loginOf is the login a request of c makes: a static target's own, when it
// sets one, else the collector's, else none.
func loginOf(c *model.Collector, overrides RequestOverrides) *model.LoginConfig {
	if overrides.Login != nil {
		return overrides.Login
	}
	return c.Request.Login
}

// loginURL is where l is sent for a request to target: login.url when it is
// absolute, and otherwise login.url, a path from the root (checkLoginURL),
// on the target's scheme, host and port; nothing else of the target is kept.
func loginURL(l *model.LoginConfig, target string) (*url.URL, error) {
	ref, err := url.Parse(l.URL)
	if err != nil {
		return nil, errors.New("request.login.url is not a URL")
	}
	if ref.IsAbs() {
		return ref, nil
	}
	base, err := url.Parse(normalizeTarget(target))
	if err != nil || base.Host == "" {
		return nil, errors.New("the target is not a URL the login's relative request.login.url can be resolved against")
	}
	if !strings.HasPrefix(l.URL, "/") {
		return nil, errors.New("request.login.url is neither absolute nor a path from the root")
	}
	return (&url.URL{Scheme: base.Scheme, Host: base.Host}).ResolveReference(ref), nil
}

// relativeLoginURL says whether login.url is a path resolved against the
// target (loginURL) rather than an absolute URL.
func relativeLoginURL(l *model.LoginConfig) bool {
	ref, err := url.Parse(l.URL)
	return err == nil && !ref.IsAbs()
}

// firstLoginURL is the login whose url is where l goes first: l, or, for
// a steps login, its first step's.
func firstLoginURL(l *model.LoginConfig) *model.LoginConfig {
	if l.Type == "steps" && len(l.Steps) > 0 {
		return &model.LoginConfig{URL: l.Steps[0].URL}
	}
	return l
}

// stepsTargetKey separates the tokens of a steps login l at two targets. It
// is needed when the first step's url, which is the login's place in the
// key, is absolute and another step's url is a path resolved against the
// target. It returns the target's scheme, host and port, or "" for every
// other login.
func stepsTargetKey(l *model.LoginConfig, target string) string {
	if l.Type != "steps" || relativeLoginURL(firstLoginURL(l)) || !relativeLogin(l) {
		return ""
	}
	base, err := loginURL(&model.LoginConfig{URL: "/"}, target)
	if err != nil {
		return ""
	}
	return "\x00" + base.String()
}

// relativeLogin reports whether a login of l goes to the target, that is,
// whether its url or the url of one of its steps is a path resolved against
// the target. Such a login is sent with the request's Host override, and its
// token is kept per target.
func relativeLogin(l *model.LoginConfig) bool {
	if l.Type != "steps" {
		return relativeLoginURL(l)
	}
	for _, steps := range [][]model.LoginStep{l.Steps, l.RefreshSteps} {
		for i := range steps {
			if relativeLoginURL(&model.LoginConfig{URL: steps[i].URL}) {
				return true
			}
		}
	}
	return false
}

// loginFingerprint identifies a login block: two that differ in anything
// keep tokens apart.
func loginFingerprint(l *model.LoginConfig) string {
	b, err := json.Marshal(l)
	if err != nil {
		return fmt.Sprintf("%p", l)
	}
	return string(b)
}

// loginTLS is the tls block a login of l for a request of c is made with:
// the login's own, and otherwise the request's, which is a static target's
// own block when it names one (withTargetTLS).
func loginTLS(c *model.Collector, l *model.LoginConfig) model.TLSConfig {
	if l.TLS != nil {
		return *l.TLS
	}
	return c.Request.TLS
}

// loginTokenFingerprint separates the tokens of l, for a request of c, from
// those of other logins. It covers the login block and the tls block the
// login uses. Two static targets that share a login block but have their own
// client certificates or CAs make two logins. So neither gets a token issued
// to the other's certificate, or one from a server its own roots would not
// have trusted.
func loginTokenFingerprint(c *model.Collector, l *model.LoginConfig) string {
	return loginFingerprint(l) + "\x00" + fmt.Sprintf("%#v", loginTLS(c, l))
}

// LoginFingerprint identifies a static target's login, for its key in the
// response cache: targets that log in differently share no answer.
func LoginFingerprint(l *model.LoginConfig) string {
	if l == nil {
		return ""
	}
	return loginFingerprint(l)
}

// requestLogin is the login of one request: the header its token is sent
// in, the value sent, and the token's place in the cache, to be dropped and
// fetched again when the target answers 401.
type requestLogin struct {
	header string
	value  string
	key    string
	renew  func(ctx context.Context, used string) (string, error)
	// renewed says the token has been fetched again once for this request.
	renewed bool
	// reloginOn are the statuses that refuse the token, 401 when empty.
	reloginOn []int
}

// refuses reports whether a target's answer of status refuses the token
// it was sent (login.relogin_on).
func (r *requestLogin) refuses(status int) bool {
	if r == nil {
		return false
	}
	if len(r.reloginOn) == 0 {
		return status == http.StatusUnauthorized
	}
	return slices.Contains(r.reloginOn, status)
}

// startLogin returns the login of a request of c to target, with its token
// taken from the cache or fetched. It returns nil when the request makes no
// login: the collector and the static target set none, or the request
// already carries the login's header from the static target or the probe,
// and that header is sent instead. host is the request's Host override
// (hostOverride). It is sent on a login with a relative URL, because that
// login goes to the target's address, where the requested virtual host is
// the one that logs it in.
func startLogin(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, forwarded []http.Header, host string) (*requestLogin, error) {
	l := loginOf(c, overrides)
	if l == nil {
		return nil, nil
	}
	header := LoginHeader(l)
	for _, headers := range forwarded {
		if len(headers.Values(header)) > 0 {
			return nil, nil
		}
	}
	u, err := loginURL(firstLoginURL(l), target)
	if err != nil {
		return nil, &StageError{Stage: loginStage, Err: err}
	}
	if !relativeLogin(l) {
		// An absolute login.url names the host it logs in at.
		host = ""
	}
	fingerprint := loginTokenFingerprint(c, l)
	// The Host is part of the key: two virtual hosts on one address are two
	// logins, and neither gets the other's token. The target is part of it
	// too for a steps login whose first step's url is absolute and a later
	// step's url is relative, since the first url alone cannot tell two
	// targets apart.
	key := c.Name + "\x00" + fingerprint + "\x00" + u.String() + "\x00" + host + stepsTargetKey(l, target)
	login := func(ctx context.Context) (loginToken, error) {
		return logIn(ctx, c, l, u, target, host, key)
	}
	shown := redact.URL(u, redact.MaskQueryValues)
	get := func(ctx context.Context) (string, error) {
		value, err := logins.get(ctx, key, c.Name, fingerprint, login)
		err = notTargetRefused(err)
		if err != nil {
			return "", &StageError{Stage: loginStage, Err: fmt.Errorf("login at %s failed: %w", shown, err)}
		}
		return value, nil
	}
	value, err := get(ctx)
	if err != nil {
		return nil, err
	}
	return &requestLogin{header: header, value: value, key: key, reloginOn: l.ReloginOn, renew: func(ctx context.Context, used string) (string, error) {
		logins.invalidate(key, used)
		return get(ctx)
	}}, nil
}

// notTargetRefused returns err with ErrTargetRefused removed from its chain.
// When the collector's policy refuses the login's URL, the login failed, not
// the target, since the target was let through. So it is not counted or
// answered as refused. The text is kept, and so is what a probe's caller is
// told (model.CallerText). Copying only the text would lose that, and the
// caller would get what was meant for the operator alone.
func notTargetRefused(err error) error {
	if !errors.Is(err, ErrTargetRefused) {
		return err
	}
	text, shown := err.Error(), model.CallerText(err)
	copied := errors.New(text)
	if shown != text {
		return model.WithOperatorDetail(copied, shown)
	}
	return copied
}

// again drops the token the target refused and fetches another, once for
// the request: it reports whether the request is to be sent again with it.
func (r *requestLogin) again(ctx context.Context) (bool, error) {
	if r == nil || r.renewed {
		return false, nil
	}
	r.renewed = true
	value, err := r.renew(ctx, r.value)
	if err != nil {
		return false, err
	}
	r.value = value
	return true, nil
}

// token is the token the request carries, as it is sent.
func (r *requestLogin) token() string {
	if r == nil {
		return ""
	}
	return r.value
}

// set puts the token on req.
func (r *requestLogin) set(req *http.Request) {
	if r != nil {
		req.Header.Set(r.header, r.value)
	}
}

// carried reports whether req, the request a target answered — the last of
// its redirects — carried the request's token.
func (r *requestLogin) carried(req *http.Request) bool {
	if r == nil || req == nil {
		return false
	}
	for _, value := range req.Header.Values(r.header) {
		if value == r.value {
			return true
		}
		// A cookie may be sent beside others in the one Cookie header.
		if strings.EqualFold(r.header, "Cookie") {
			for cookie := range strings.SplitSeq(value, ";") {
				if strings.TrimSpace(cookie) == r.value {
					return true
				}
			}
		}
	}
	return false
}

// sends reports whether the request's login sends name, so the collector's
// own credential, which would send the same header, is left out.
func (r *requestLogin) sends(name string) bool {
	return r != nil && strings.EqualFold(r.header, name)
}

// loginToken is what a login gave: the value sent, and when it expires,
// zero when it does not say.
type loginToken struct {
	value   string
	expires time.Time
	// kept says the token was read from a steps login's keep_file: no
	// request was made, and it is counted as no login.
	kept bool
}

// loginClient is what the requests of c's login l are sent with, and the proxy
// they go through. No redirect is followed: the login's secrets go where the
// configuration says and nowhere a redirect would take them. The login goes
// through the collector's proxy, as its requests do.
func loginClient(c *model.Collector, l *model.LoginConfig) (*http.Client, func(*http.Request) (*url.URL, error), error) {
	client, err := HTTPClient(withProxy(TransportSettings{TLS: loginTLS(c, l), EnableHTTP2: c.Request.EnableHTTP2, policy: PolicyOf(c)}, c), false, 0)
	if err != nil {
		return nil, nil, err
	}
	var proxy func(*http.Request) (*url.URL, error)
	if transport := baseTransport(client.Transport); transport != nil {
		proxy = transport.Proxy
	}
	return client, proxy, nil
}

// logIn makes one login of l at u for a request of c, sent with the Host
// host when it is not "".
func logIn(ctx context.Context, c *model.Collector, l *model.LoginConfig, u *url.URL, target, host, key string) (loginToken, error) {
	// What a login's expressions may take on its answers is what a
	// transform's may.
	ctx = expr.WithMemoryLimit(ctx, c.Limits.MaxExpressionMemory)
	client, proxy, err := loginClient(c, l)
	if err != nil {
		return loginToken{}, err
	}
	start := loginNow.Get()()
	if l.Type == "steps" {
		// Each step goes where its url says, and is held to the policy
		// there (runLoginStep), the Host override sent with those that go
		// to the target.
		traced := *client
		traced.Transport = loginTracer{next: client.Transport}
		token, err := stepsLogin(ctx, &traced, c, l, target, host, key, start)
		if err != nil {
			return loginToken{}, err
		}
		return finishLoginToken(l, token, start)
	}
	// A login follows no redirect, so whose certificate it presents is
	// never a redirect's refusal to name.
	ctx, err = withTargetPolicy(ctx, c, u, proxy, false, "")
	if err != nil {
		return loginToken{}, err
	}
	traced := *client
	traced.Transport = loginTracer{next: client.Transport, host: host}
	var token loginToken
	switch l.Type {
	case "oauth2":
		token, err = oauth2Login(ctx, &traced, l, u, host, start)
	case "jwt":
		token, err = jwtLogin(ctx, &traced, l, u, start)
	default:
		token, err = jsonLogin(ctx, &traced, l, u, start)
	}
	if err != nil {
		return loginToken{}, err
	}
	return finishLoginToken(l, token, start)
}

// finishLoginToken is the token a login gave as it is sent and kept: with
// its prefix, and, when the answer said no lifetime, the one its JWT exp
// claim says, else ttl's.
func finishLoginToken(l *model.LoginConfig, token loginToken, start time.Time) (loginToken, error) {
	defaultExpiry(&token, l, start)
	// Some servers answer the token with its scheme, as an Authorization
	// header of their own does: the default prefix is not put before it again.
	if l.Prefix != nil || LoginPrefix(l) != bearerPrefix || len(token.value) < len(bearerPrefix) || !strings.EqualFold(token.value[:len(bearerPrefix)], bearerPrefix) {
		token.value = LoginPrefix(l) + token.value
	}
	if err := CheckHeaderValue(token.value); err != nil {
		return loginToken{}, errors.New("the token the login gave holds a control character, which a header may not hold")
	}
	if len(token.value) > maxLoginValueBytes {
		return loginToken{}, fmt.Errorf("the token the login gave is %d bytes, more than the %d a token may have", len(token.value), maxLoginValueBytes)
	}
	// Kept as a copy, since it may be a part of the whole answer in memory.
	token.value = strings.Clone(token.value)
	return token, nil
}

// loginTracer sends each login request with the Host host, when it is not
// "", and records it in a debug probe's trace, marked as a login. Its headers
// are recorded like any request's, under the rules that hide a credential's
// value, and its body never is. The Host is set here because both json and
// oauth2 login requests pass through here. A login follows no redirect, so
// every request it makes goes to the URL the Host belongs to.
type loginTracer struct {
	next http.RoundTripper
	host string
}

func (t loginTracer) wrapped() http.RoundTripper { return t.next }

func (t loginTracer) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.host != "" {
		req = req.Clone(req.Context())
		req.Host = t.host
	}
	// A login's request waits for its turn under the rate limit of the
	// trip that needed the token, as the trip's own requests do: it is a
	// request to its origin like any other.
	waited, err := waitRateLimit(req.Context(), req.URL)
	if err != nil {
		return nil, err
	}
	traceLogin(req.Context(), req.Method, req.URL, req.Header, req.Host)
	traceRateLimitWait(req.Context(), waited, false)
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		TraceFailedOutcome(req.Context(), "error: "+redact.URLErrors(err).Error())
		return nil, err
	}
	traceHTTPOutcome(req.Context(), resp)
	resp.Body = &bodyWithoutBOM{ReadCloser: resp.Body}
	return resp, nil
}

// bodyWithoutBOM is the body of a login's answer without a byte order mark
// before it, which the oauth2 library would take for no JSON.
type bodyWithoutBOM struct {
	io.ReadCloser
	rest *bufio.Reader
}

func (b *bodyWithoutBOM) Read(p []byte) (int, error) {
	if b.rest == nil {
		b.rest = bufio.NewReader(b.ReadCloser)
		if start, _ := b.rest.Peek(len(utf8BOM)); bytes.Equal(start, utf8BOM) {
			_, _ = b.rest.Discard(len(utf8BOM))
		}
	}
	return b.rest.Read(p)
}

// traceLogin records a login request about to be sent in a debug probe's
// trace (requesttrace.go).
func traceLogin(ctx context.Context, method string, u *url.URL, header http.Header, host string) {
	t, ok := ctx.Value(RequestTraceKey{}).(*RequestTrace)
	if !ok {
		return
	}
	if t.spans {
		// An exported trip's spans show no headers (requesttrace.go).
		header = nil
	} else {
		header = header.Clone()
		if header == nil {
			header = http.Header{}
		}
		// Host is shown when it is not the URL's own, as TraceRequest shows it.
		if host != "" && host != u.Host {
			header.Set("Host", host)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.requests = append(t.requests, TracedRequest{Method: method, URL: u.String(), Header: header, Login: true, started: time.Now()})
}
