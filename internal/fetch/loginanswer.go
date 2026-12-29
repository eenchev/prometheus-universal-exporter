//go:build !select_request_types || request_type_http || request_type_graphite

package fetch

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"github.com/itchyny/gojq"
)

// loginAnswerLimit bounds what is read of a login's answer: a token is a few
// kilobytes at most, and an answer of more is no login answer.
const loginAnswerLimit = 1 << 20

// jsonLogin posts the fields of l to u and reads the token from the answer.
func jsonLogin(ctx context.Context, client *http.Client, l *model.LoginConfig, u *url.URL, start time.Time) (loginToken, error) {
	body := make(map[string]string, len(l.Fields)+len(l.FieldFiles))
	var secrets []string
	maps.Copy(body, l.Fields)
	for _, name := range model.SortedKeys(l.FieldFiles) {
		value, err := ReadCredentialFile(l.FieldFiles[name])
		if err != nil {
			return loginToken{}, fmt.Errorf("reading login.field_files.%s: %w", name, err)
		}
		if value == "" {
			return loginToken{}, fmt.Errorf("login.field_files.%s file %s is empty", name, l.FieldFiles[name])
		}
		body[name] = value
		secrets = append(secrets, value)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return loginToken{}, err
	}
	// u is login.url from the configuration, resolved against the target
	// (loginURL). logIn checks the request against the collector's target
	// policy (withTargetPolicy) before sending it. A probe cannot set or
	// change it.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(payload)) // #nosec G704 -- the configured login URL, checked against the target policy
	if err != nil {
		return loginToken{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req) // #nosec G704 -- the configured login URL, checked against the target policy
	if err != nil {
		return loginToken{}, WithAnswerWithheld(redact.URLErrors(err))
	}
	answer, readErr := io.ReadAll(io.LimitReader(resp.Body, loginAnswerLimit+1))
	_ = resp.Body.Close()
	if readErr != nil {
		return loginToken{}, fmt.Errorf("reading the login's answer: %w", redact.URLErrors(readErr))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return loginToken{}, answeredError(resp.StatusCode, resp.Header.Get("Location") != "", answer, secrets...)
	}
	if len(answer) > loginAnswerLimit {
		return loginToken{}, fmt.Errorf("the login's answer is larger than %d bytes", loginAnswerLimit)
	}
	return loginAnswerToken(ctx, l, resp, answer, start)
}

// loginAnswer is an answer that values are read from: a login's, or that of a
// step of a chain. It is decoded as JSON once, however many values are read
// from it.
type loginAnswer struct {
	resp     *http.Response
	body     []byte
	decoded  bool
	document any
	err      error
}

// errNotJSON is the error of an answer that is not JSON, which each reader
// words for itself.
var errNotJSON = errors.New("the answer is not JSON")

// json is the answer's JSON document, a byte order mark before it passed over.
func (a *loginAnswer) json() (any, error) {
	if !a.decoded {
		a.decoded = true
		decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(a.body, utf8BOM)))
		decoder.UseNumber()
		if decoder.Decode(&a.document) != nil {
			a.err = errNotJSON
		}
	}
	return a.document, a.err
}

// utf8BOM is the byte order mark some servers begin a UTF-8 answer with.
var utf8BOM = []byte("\ufeff")

// loginAnswerToken reads the token, and its lifetime, from a login's answer
// as the login's token, token_header, token_cookie and expires_in say.
func loginAnswerToken(ctx context.Context, l *model.LoginConfig, resp *http.Response, answer []byte, start time.Time) (loginToken, error) {
	answered := &loginAnswer{resp: resp, body: answer}
	var token loginToken
	switch {
	case l.TokenHeader != "":
		token.value = resp.Header.Get(l.TokenHeader)
		if token.value == "" {
			return loginToken{}, fmt.Errorf("the login's answer has no %s header, which login.token_header names", http.CanonicalHeaderKey(l.TokenHeader))
		}
	case l.TokenCookie != "":
		for _, cookie := range resp.Cookies() {
			if cookie.Name != l.TokenCookie {
				continue
			}
			// The last cookie of the name is the one a browser keeps. A
			// server that starts a new session may first delete the old
			// one's, with an empty value, or one such as "deleted" that
			// expired long ago: neither that value nor its expiry is the
			// token's. One deleted after it was set is no token either.
			token = loginToken{}
			if cookie.Value == "" {
				continue
			}
			lifetime, lasts := TokenSeconds(float64(cookie.MaxAge))
			switch {
			case cookie.MaxAge < 0:
				continue
			case lasts:
				token.expires = start.Add(lifetime)
			case !cookie.Expires.IsZero():
				// A day's grace is for a server whose clock is behind.
				if cookie.Expires.Before(start.Add(-24 * time.Hour)) {
					continue
				}
				token.expires = cookie.Expires
			}
			token.value = cookie.Value
		}
		if token.value == "" {
			return loginToken{}, fmt.Errorf("the login's answer sets no cookie %s, which login.token_cookie names", l.TokenCookie)
		}
	default:
		// What the expression gave is the token, or text near it: an
		// error says what kind of value it was, never the value.
		value, kind, err := answered.jq(ctx, l.Token)
		if err != nil {
			return loginToken{}, notJSONOr(err, fmt.Errorf("login.token %q %w", l.Token, err))
		}
		text, ok := value.(string)
		if !ok || text == "" {
			return loginToken{}, fmt.Errorf("login.token %q gave %s; it must give the token, text that is not empty", l.Token, kind)
		}
		token.value = text
	}
	if l.ExpiresIn != "" {
		value, kind, err := answered.jq(ctx, l.ExpiresIn)
		if err != nil {
			return loginToken{}, notJSONOr(err, fmt.Errorf("login.expires_in %q %w", l.ExpiresIn, err))
		}
		if value != nil {
			seconds, ok := TokenSeconds(value)
			if !ok {
				return loginToken{}, fmt.Errorf("login.expires_in %q gave %s; it must give the token's lifetime in seconds, a number above 0, or null when the answer does not say", l.ExpiresIn, kind)
			}
			token.expires = start.Add(seconds)
		}
	}
	return token, nil
}

// notJSONOr is the error of a login whose expression failed with err: that its
// answer is not JSON, which no expression can help, or else said.
func notJSONOr(err, said error) error {
	if errors.Is(err, errNotJSON) {
		return errors.New("the login's answer is not JSON")
	}
	return said
}

// answeredError is the error of a login answered with a non-2xx status. It
// holds the status and the start of the server's response, with anything
// that looks like a credential masked. A redirect is named as one, since it
// is not followed.
//
// The server's response is for the operator only. An identity provider's
// refusal may name the user, the client or the directory it asked. A probe's
// caller gets only the status and where to find the rest
// (model.WithOperatorDetail).
//
// sent holds the secrets the login sent or read along the way. A server may
// answer a refused login with what it was sent, such as a form with its
// fields filled in again. The password then appears under whatever name the
// page uses, which no name-based rule would mask.
func answeredError(status int, redirect bool, body []byte, sent ...string) error {
	if redirect || status >= 300 && status < 400 {
		return fmt.Errorf("the login was answered with the redirect %d, which a login does not follow; login.url must be the URL that answers the login itself", status)
	}
	answered := fmt.Sprintf("the login was answered with HTTP status %d", status)
	if excerpt := loginExcerpt(withoutSecrets(body, sent)); excerpt != "" {
		return CredentialStatus(status, model.WithOperatorDetail(fmt.Errorf("%s: %s", answered, excerpt), answered+loginAnswerLogged))
	}
	return CredentialStatus(status, errors.New(answered))
}

// loginSecretLeast is the shortest secret masked in a login's answer: a
// shorter one is in any text by chance.
const loginSecretLeast = 4

// withoutSecrets is body with each of secrets masked, as it is and as a
// form, JSON or HTML writes it (writtenForms). The longest is masked first:
// masking a secret that is part of another, such as a password that begins
// with the user's name, would otherwise leave the rest of the longer one.
func withoutSecrets(body []byte, secrets []string) []byte {
	var written []string
	for _, secret := range secrets {
		if len(secret) >= loginSecretLeast {
			written = append(written, writtenForms(secret)...)
		}
	}
	slices.SortFunc(written, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	for _, text := range slices.Compact(written) {
		body = bytes.ReplaceAll(body, []byte(text), []byte("<redacted>"))
	}
	return body
}

// htmlQuotes are the ways pages write the quotes html.EscapeString writes as
// &#34; and &#39;.
var htmlQuotes = []*strings.Replacer{
	strings.NewReplacer(),
	strings.NewReplacer("&#34;", "&quot;"),
	strings.NewReplacer("&#34;", "&quot;", "&#39;", "&#039;"),
	strings.NewReplacer("&#34;", "&quot;", "&#39;", "&#x27;"),
	strings.NewReplacer("&#34;", "&quot;", "&#39;", "&apos;"),
	strings.NewReplacer("&#34;", "&quot;", "&#39;", "'"),
	strings.NewReplacer("&#34;", `"`, "&#39;", "'"),
}

// writtenForms is secret as it is, and as a server may write it in an
// answer: in a form or a URL, with a blank as + or %20 and its escapes in
// either case; in JSON, with or without the escapes of HTML's characters and
// of a slash; and in HTML.
func writtenForms(secret string) []string {
	forms := []string{secret}
	form := url.QueryEscape(secret)
	for _, escaped := range []string{form, strings.ReplaceAll(form, "+", "%20"), url.PathEscape(secret)} {
		forms = append(forms, escaped, percentEscape.ReplaceAllStringFunc(escaped, strings.ToLower))
	}
	var plain bytes.Buffer
	encoder := json.NewEncoder(&plain)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(secret)
	quoted, _ := json.Marshal(secret)
	for _, text := range []string{string(quoted), strings.TrimSpace(plain.String())} {
		text = strings.TrimSuffix(strings.TrimPrefix(text, `"`), `"`)
		forms = append(forms, text, strings.ReplaceAll(text, "/", `\/`))
	}
	page := html.EscapeString(secret)
	for _, quotes := range htmlQuotes {
		forms = append(forms, quotes.Replace(page))
	}
	return forms
}

// percentEscape is one escaped byte of a form or a URL.
var percentEscape = regexp.MustCompile(`%[0-9A-F]{2}`)

// loginAnswerLogged is what a probe's caller is told of the answer a
// refused login had: where it is.
const loginAnswerLogged = "; what it said is in the exporter's log"

// oauth2ErrorCodes are the error codes that RFC 6749 § 5.2 registers for a
// token endpoint's refusal. A probe's caller is told one of these. Any other
// code is the provider's own text and is for the operator only, like its
// error_description.
var oauth2ErrorCodes = map[string]bool{
	"invalid_request": true, "invalid_client": true, "invalid_grant": true,
	"unauthorized_client": true, "unsupported_grant_type": true, "invalid_scope": true,
}

// oauth2RefusedError is the error of a token endpoint that answered with an
// RFC 6749 error. It holds the status, the code and the start of the
// error_description. A probe's caller gets the status, the code if RFC 6749
// registers it, and where to find the rest.
func oauth2RefusedError(status int, code, description string, sent ...string) error {
	answered := fmt.Sprintf("the token endpoint answered HTTP status %d", status)
	text := answered + ", " + loginExcerpt(withoutSecrets([]byte(code), sent))
	if description != "" {
		text += ": " + loginExcerpt(withoutSecrets([]byte(description), sent))
	}
	shown := answered + " with an error code RFC 6749 does not register"
	if oauth2ErrorCodes[code] {
		shown = answered + ", " + code
		if description == "" {
			return errors.New(text)
		}
	}
	return model.WithOperatorDetail(errors.New(text), shown+loginAnswerLogged)
}

// loginExcerptBytes is how much of a refused login's answer its error shows.
const loginExcerptBytes = 256

// loginExcerpt is the start of a login's answer as its error shows it: on
// one line, with what reads as a credential masked (redact.Text), and cut.
func loginExcerpt(body []byte) string {
	if len(body) > 4*loginExcerptBytes {
		body = body[:4*loginExcerptBytes]
	}
	text := strings.Join(strings.Fields(strings.ToValidUTF8(string(body), " ")), " ")
	text = redact.Text(text)
	if len(text) > loginExcerptBytes {
		text = strings.ToValidUTF8(text[:loginExcerptBytes], "") + "…"
	}
	return text
}

// jq runs a jq expression on the answer, with $status and $headers as a rule
// has them. It returns the single value and its kind.
// Errors describe what went wrong without quoting the value, as gojq's own
// messages would, since the value may be the token.
func (a *loginAnswer) jq(ctx context.Context, expression string) (value any, kind string, err error) {
	page, err := a.json()
	if err != nil {
		return nil, "", err
	}
	code, err := expr.CompileJQ(expression)
	if err != nil {
		return nil, "", err
	}
	value, err = runJQOne(ctx, code, page, expr.JQBindings{Status: a.resp.StatusCode, Headers: jqHeaders(a.resp.Header)})
	if err != nil {
		return nil, "", err
	}
	return jqNumber(value), jsonKind(value), nil
}

// jqFailure is a program that failed on what it ran on. Its text leaves
// gojq's own message out, which would quote the value.
type jqFailure struct{ err error }

func (e *jqFailure) Error() string { return "failed on the answer" }

func (e *jqFailure) Unwrap() error { return e.err }

// runJQOne runs a compiled expression that must give one value on page.
func runJQOne(ctx context.Context, code *gojq.Code, page any, bindings expr.JQBindings) (value any, err error) {
	// Within the login's deadline, and no further than a second value,
	// which is enough to refuse it: an expression that never ends, or gives
	// values without end, holds no scrape for ever.
	ctx, ended := expr.WatchMemoryOf(ctx)
	defer func() { _ = ended() }()
	iterator := code.RunWithContext(ctx, page, bindings.Values(page)...)
	count := 0
	for count < 2 {
		v, ok := iterator.Next()
		if !ok {
			break
		}
		if failure, failed := v.(error); failed {
			if exceeded := ended(); exceeded != nil {
				return nil, model.MarkError(fmt.Errorf("was stopped: %w", exceeded), model.ErrLimitExceeded)
			}
			return nil, &jqFailure{failure}
		}
		if count == 0 {
			value = v
		}
		count++
	}
	if count != 1 {
		if count == 0 {
			return nil, errors.New("gave no value; it must give one")
		}
		return nil, errors.New("gave more than one value; it must give one")
	}
	return value, nil
}

// jqNumber is value with a number that jq computed, such as .id + 1 or a
// length, as its JSON text, as one read from the answer as it is already
// comes; any other value, and one JSON has no text for, as it is.
func jqNumber(value any) any {
	switch value.(type) {
	case int, float64, *big.Int:
		if text, err := json.Marshal(value); err == nil {
			return json.Number(text)
		}
	}
	return value
}
