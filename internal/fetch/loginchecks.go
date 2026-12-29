//go:build !select_request_types || request_type_http || request_type_graphite

package fetch

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"golang.org/x/net/http/httpguts"
)

// The keys of each kind of login, for the message refusing another kind's.
var (
	jsonLoginKeys   = []string{"fields", "field_files", "token", "token_header", "token_cookie", "expires_in"}
	oauth2LoginKeys = []string{"client_id", "client_id_file", "client_secret_file", "grant_type", "refresh_token_file", "scopes", "endpoint_params", "auth_style", "keep_file"}
)

// loginKindKeys are the keys each kind of login takes of those only some
// kinds take; a steps login takes token and expires_in, as a json login
// does, as the names of values.
var loginKindKeys = map[string][]string{
	"json":   jsonLoginKeys,
	"oauth2": oauth2LoginKeys,
	"jwt":    append([]string{"token", "expires_in", "scopes"}, jwtLoginKeys...),
	"steps":  append([]string{"token", "expires_in"}, stepsLoginKeys...),
}

// oauth2OwnParams are the parameters of a token request the grant sets
// itself, which endpoint_params may not set.
var oauth2OwnParams = []string{"grant_type", "scope", "client_id", "client_secret", "refresh_token"}

// validateLogin checks a login block, request.login, when the
// configuration, or the static target file, loads. It writes nothing into l,
// which may be a static target's in force (CheckTargetRequest).
func validateLogin(l *model.LoginConfig, allowedSchemes []string, order []string) error {
	const where = "request.login"
	// Of several keys refused, the first in the file is named.
	order = loginKeyOrder(order)
	if !slices.Contains(model.LoginTypes, l.Type) {
		if l.Type == "" {
			return fmt.Errorf("%s has no type; write type: json, to post a JSON login and read the token from its answer, type: oauth2, for the OAuth 2.0 client credentials or refresh token grant, type: jwt, to sign a JWT with a key and exchange it for a token, or type: steps, for a login of several requests", where)
		}
		return fmt.Errorf("%s.type is %q; it is json, oauth2, jwt or steps", where, l.Type)
	}
	if l.Type != "steps" {
		if err := checkLoginURL(l.URL, allowedSchemes); err != nil {
			return fmt.Errorf("%s.url %w", where, err)
		}
	}
	set := setKeys(reflect.ValueOf(l).Elem())
	own := loginKindKeys[l.Type]
	for _, key := range model.InFileOrder(set, order) {
		if slices.Contains(own, key) {
			continue
		}
		for _, keys := range loginKindKeys {
			if slices.Contains(keys, key) {
				return fmt.Errorf("%s sets %s, which a login of type %s does not take", where, key, l.Type)
			}
		}
	}
	for i, status := range l.ReloginOn {
		if status < 400 || status > 499 {
			return fmt.Errorf("%s.relogin_on[%d] is %d; it lists the statuses, 4xx, a target answers a token it no longer takes with, such as 401 and 403", where, i, status)
		}
	}
	switch l.Type {
	case "steps":
		if err := checkStepsLogin(l, allowedSchemes, where); err != nil {
			return err
		}
	case "json":
		if err := checkJSONLogin(l, where, order); err != nil {
			return err
		}
	case "oauth2":
		if err := checkOAuth2Login(l, where); err != nil {
			return err
		}
	case "jwt":
		if err := checkJWTLogin(l, where, order); err != nil {
			return err
		}
	}
	if l.TTL < 0 {
		return fmt.Errorf("%s.ttl must not be negative", where)
	}
	if l.TokenCookie != "" && (l.Header != "" || l.Prefix != nil) {
		return fmt.Errorf("%s sets token_cookie and %s; a cookie the login set is sent back as the cookie it was, in the Cookie header", where, map[bool]string{true: "header", false: "prefix"}[l.Header != ""])
	}
	if l.Header != "" {
		if !httpguts.ValidHeaderFieldName(l.Header) {
			return fmt.Errorf("%s.header %q is not a header name; a name is letters, digits and !#$%%&'*+-.^_`|~, without spaces", where, l.Header)
		}
		// Every place that shows a request's headers withholds those whose
		// names read as a credential's (redact.CredentialName): a token sent in
		// another would be shown there.
		if !redact.CredentialName(l.Header) {
			return fmt.Errorf("%s.header %q does not read as a credential's name, so a debug report would show the token it carries; send it in Authorization, Cookie, or a header whose name has auth, token, key, session or the like in it, such as X-Auth-Token", where, l.Header)
		}
		switch http.CanonicalHeaderKey(l.Header) {
		case "Host", "Accept-Encoding", "Content-Length", "Content-Type", "Transfer-Encoding", "Connection":
			return fmt.Errorf("%s.header %q is no header to send a token in", where, l.Header)
		}
	}
	if l.Prefix != nil {
		if err := CheckHeaderValue(*l.Prefix); err != nil {
			return fmt.Errorf("%s.prefix %w", where, err)
		}
	}
	if l.TLS != nil {
		if err := CheckTLSSettings(*l.TLS); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
	}
	return nil
}

// checkLoginURL checks login.url. It must be either an absolute http or https
// URL with a host and a scheme the collector allows, or a path from the root,
// with a query if needed, resolved against the target's scheme, host and
// port. A path relative to the target's own path is refused: a probe chooses
// that path, so it would choose where the secrets go and give each path its
// own token. Neither form may hold credentials, a fragment or a placeholder.
// The URL belongs to the configuration, and nothing from a probe goes in it.
func checkLoginURL(raw string, allowedSchemes []string) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("is required: the URL the login is sent to, absolute or a path resolved against the target")
	}
	if strings.Contains(raw, "{{") {
		return errors.New("has a placeholder; a login URL is written whole, and nothing of a probe's is put in it")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("is not a URL")
	}
	if u.User != nil {
		return errors.New("holds credentials; a login's secrets are read from files")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("has a fragment, which is never sent")
	}
	if u.Scheme == "" {
		if u.Host != "" || strings.HasPrefix(raw, "//") {
			return errors.New("names a host without a scheme; write an absolute URL, such as https://idp.example/token, or a path resolved against the target")
		}
		if !strings.HasPrefix(raw, "/") {
			return fmt.Errorf("%q is relative to the target's path; write a path from the root, such as /api/login, which is resolved against the target's scheme, host and port alone, or an absolute URL", redact.URL(u, redact.MaskQueryValues))
		}
		return nil
	}
	if u.Host == "" {
		return fmt.Errorf("%q has no host; write an absolute URL, such as https://idp.example/token, or a path resolved against the target", redact.URL(u, redact.MaskQueryValues))
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("has the scheme %q; a login is sent over http or https", u.Scheme)
	}
	return checkSchemeAllowed(allowedSchemes, strings.ToLower(u.Scheme))
}

// checkJSONLogin holds a json login's rules: the token read from exactly one
// place, its expressions compiling, and a body of named fields, one of them
// at least read from a file.
func checkJSONLogin(l *model.LoginConfig, where string, order []string) error {
	sources := 0
	for _, source := range []string{l.Token, l.TokenHeader, l.TokenCookie} {
		if source != "" {
			sources++
		}
	}
	if sources != 1 {
		return fmt.Errorf("%s sets %d of token, token_header and token_cookie; a json login reads its token from exactly one: the body, with a jq expression such as .access_token, a header of the answer, or a cookie it sets", where, sources)
	}
	if err := checkLoginExpressions(l, where, order); err != nil {
		return err
	}
	if l.TokenHeader != "" && !httpguts.ValidHeaderFieldName(l.TokenHeader) {
		return fmt.Errorf("%s.token_header %q is not a header name", where, l.TokenHeader)
	}
	if l.TokenCookie != "" && !httpguts.ValidHeaderFieldName(l.TokenCookie) {
		return fmt.Errorf("%s.token_cookie %q is not a cookie name; a name is letters, digits and !#$%%&'*+-.^_`|~", where, l.TokenCookie)
	}
	if len(l.FieldFiles) == 0 {
		return fmt.Errorf("%s has no field_files; a json login sends at least one secret, read from a file, such as field_files: {password: /var/run/secrets/login/password}", where)
	}
	for _, name := range model.SortedKeys(l.FieldFiles) {
		if name == "" {
			return fmt.Errorf("%s.field_files has a field without a name", where)
		}
		if strings.TrimSpace(l.FieldFiles[name]) == "" {
			return fmt.Errorf("%s.field_files.%s has no file; write the path of the file holding the value", where, name)
		}
		if _, ok := l.Fields[name]; ok {
			return fmt.Errorf("%s sets the field %q in both fields and field_files; set it once", where, name)
		}
	}
	for name := range l.Fields {
		if name == "" {
			return fmt.Errorf("%s.fields has a field without a name", where)
		}
	}
	return nil
}

// checkLoginExpressions compiles the jq expressions a json or a jwt login reads
// its answer with, the first in the file first.
func checkLoginExpressions(l *model.LoginConfig, where string, order []string) error {
	expressions := map[string]string{"token": l.Token, "expires_in": l.ExpiresIn}
	for _, key := range model.InFileOrder([]string{"token", "expires_in"}, order) {
		expression := expressions[key]
		if expression == "" {
			continue
		}
		if strings.TrimSpace(expression) == "" {
			return fmt.Errorf("%s.%s is blank; write a jq expression such as .access_token, or leave the key out", where, key)
		}
		if _, err := expr.CompileJQ(expression); err != nil {
			return fmt.Errorf("%s.%s %q does not compile: %w", where, key, expression, err)
		}
	}
	return nil
}

// checkScopes refuses a scope that a request, which separates them by blanks,
// could not send.
func checkScopes(scopes []string, where string) error {
	for i, scope := range scopes {
		if scope == "" || strings.ContainsAny(scope, " \t\r\n\"\\") {
			return fmt.Errorf("%s.scopes[%d] %q is no scope; a scope is not empty and holds no blank, quote or backslash (RFC 6749 § 3.3)", where, i, scope)
		}
	}
	return nil
}

// checkOAuth2Login checks an oauth2 login's rules:
//   - the client id, in the configuration or a file;
//   - the client secret, in a file (a public client of the refresh token
//     grant has none);
//   - the grant, client_credentials or refresh_token; refresh_token needs a
//     refresh token in a file, client_credentials takes none and no
//     keep_file, where the token that replaces the file's is written;
//   - scopes without blanks, since blanks separate them in the request;
//   - no endpoint parameter that the grant sets itself;
//   - an auth_style the library has.
func checkOAuth2Login(l *model.LoginConfig, where string) error {
	if (l.ClientID == "") == (l.ClientIDFile == "") {
		return fmt.Errorf("%s needs exactly one of client_id and client_id_file", where)
	}
	switch l.GrantType {
	case "", "client_credentials":
		if l.RefreshTokenFile != "" {
			return fmt.Errorf("%s sets refresh_token_file with the client credentials grant, which sends none; set grant_type: refresh_token beside it", where)
		}
		if l.KeepFile != "" {
			return fmt.Errorf("%s sets keep_file with the client credentials grant, which has no refresh token to keep", where)
		}
		if strings.TrimSpace(l.ClientSecretFile) == "" {
			return fmt.Errorf("%s needs client_secret_file, the file holding the client's secret", where)
		}
	case "refresh_token":
		if strings.TrimSpace(l.RefreshTokenFile) == "" {
			return fmt.Errorf("%s needs refresh_token_file with grant_type: refresh_token, the file holding the refresh token the user's consent gave", where)
		}
		if l.ClientSecretFile != "" && strings.TrimSpace(l.ClientSecretFile) == "" {
			return fmt.Errorf("%s.client_secret_file is blanks alone; name the file of the client's secret, or leave it out for a public client", where)
		}
		if l.ClientSecretFile == "" && l.AuthStyle == "header" {
			return fmt.Errorf("%s sets auth_style: header without client_secret_file; a public client, which has no secret, sends its id as a parameter of the form, so leave auth_style out", where)
		}
		if l.KeepFile != "" {
			if err := CheckKeepFile(where+".keep_file", l.KeepFile, l.RefreshTokenFile); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("%s.grant_type is %q; it is client_credentials, the default, or refresh_token", where, l.GrantType)
	}
	if err := checkScopes(l.Scopes, where); err != nil {
		return err
	}
	for _, name := range model.SortedKeys(l.EndpointParams) {
		if name == "" {
			return fmt.Errorf("%s.endpoint_params has a parameter without a name", where)
		}
		if slices.Contains(oauth2OwnParams, name) {
			return fmt.Errorf("%s.endpoint_params sets %s, which the grant sets itself (scope from scopes, the client's from client_id and client_secret_file, the refresh token from refresh_token_file)", where, name)
		}
	}
	if l.AuthStyle != "" && !slices.Contains(model.LoginAuthStyles, l.AuthStyle) {
		return fmt.Errorf("%s.auth_style is %q; it is header, the client's id and secret as a Basic credential, the default, or params, as parameters of the form", where, l.AuthStyle)
	}
	return nil
}

// checkLoginBeside refuses a login whose header is also set by another
// credential or header of the same request: basic_auth or bearer_token next
// to a login sent in Authorization, or a request.headers entry (the
// collector's or a static target's) for the login's header. A reader of the
// configuration should not have to work out which of the two would be sent.
func checkLoginBeside(l *model.LoginConfig, basic, bearer bool, headers map[string]string, where string) error {
	header := LoginHeader(l)
	if header == "Authorization" && (basic || bearer) {
		return fmt.Errorf("sets %s and %s, which both send Authorization; use one, or send the login's token in a header of its own with login.header", where, map[bool]string{true: "basic_auth", false: "bearer_token"}[basic])
	}
	for name := range headers {
		if strings.EqualFold(name, header) {
			return fmt.Errorf("sets request.headers %s, which %s sends the token in; leave the header out", name, where)
		}
	}
	return nil
}

// loginKeyOrder is the keys of request.login in the order the file has
// them, of order, the request block's (model.RequestConfig.Order), which
// holds them as login.<key>.
func loginKeyOrder(order []string) []string {
	var keys []string
	for _, path := range order {
		if key, ok := strings.CutPrefix(path, "login."); ok {
			keys = append(keys, key)
		}
	}
	return keys
}

// validateCollectorLogin checks a collector's request.login.
func validateCollectorLogin(x *model.Collector) error {
	l := x.Request.Login
	if l == nil {
		return nil
	}
	if err := validateLogin(l, x.Request.AllowedSchemes, x.Request.Order); err != nil {
		return err
	}
	r := &x.Request
	if err := checkLoginBeside(l, r.BasicAuth != nil, r.BearerToken != "" || r.BearerTokenFile != "", r.Headers, "request.login"); err != nil {
		return err
	}
	return nil
}

// checkTargetLogin checks a static target's request.login, which replaces
// its collector's, against the target's own credentials and headers.
func checkTargetLogin(c *model.Collector, t *model.StaticTarget) error {
	l := t.Request.Login
	if l == nil {
		return nil
	}
	if err := validateLogin(l, c.Request.AllowedSchemes, t.Request.Order); err != nil {
		return err
	}
	r := &t.Request
	return checkLoginBeside(l, r.BasicAuth != nil, r.BearerToken != "" || r.BearerTokenFile != "", r.Headers, "request.login")
}

// loginFiles says what a login's files hold that a login would fail on now,
// for --dry-run (RequestType.CheckFiles): one missing, unreadable or empty.
func loginFiles(l *model.LoginConfig, who string) []string {
	if l == nil {
		return nil
	}
	files := map[string]string{"client_id_file": l.ClientIDFile, "client_secret_file": l.ClientSecretFile, "refresh_token_file": l.RefreshTokenFile, "signing_key_file": l.SigningKeyFile}
	for name, path := range l.FieldFiles {
		files["field_files."+name] = path
	}
	for name, path := range l.SecretFiles {
		files["secret_files."+name] = path
	}
	var warnings []string
	for _, key := range model.SortedKeys(files) {
		path := files[key]
		if path == "" {
			continue
		}
		value, err := ReadCredentialFile(path)
		switch {
		case err != nil:
			warnings = append(warnings, fmt.Sprintf("%s request.login.%s: %v; a login would fail on it now (the file is read at each login, so one put in place later is used then)", who, key, err))
		case value == "":
			warnings = append(warnings, fmt.Sprintf("%s request.login.%s %s is empty; a login would fail on it now", who, key, path))
		}
	}
	lost := "the token and the values kept would not be written, and each restart would log in again"
	if l.Type == "oauth2" {
		lost = RefreshTokenLost
	}
	return append(warnings, KeepFileWarnings(who+" request.login.keep_file", l.KeepFile, lost)...)
}

// checkLoginFiles is RequestType.CheckFiles of the types that log in: the
// files of the collector's login, or of the static target's when t is set.
func checkLoginFiles(c *model.Collector, t *model.StaticTarget) []string {
	if t != nil {
		return loginFiles(t.Request.Login, fmt.Sprintf("target %q", t.Name))
	}
	return loginFiles(c.Request.Login, fmt.Sprintf("collector %q", c.Name))
}
