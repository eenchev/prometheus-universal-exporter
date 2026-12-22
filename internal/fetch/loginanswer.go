//go:build !select_request_types || request_type_http || request_type_graphite

package fetch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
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
		return loginToken{}, WithAnswerWithheld(RedactURLErrors(err))
	}
	answer, readErr := io.ReadAll(io.LimitReader(resp.Body, loginAnswerLimit+1))
	_ = resp.Body.Close()
	if readErr != nil {
		return loginToken{}, fmt.Errorf("reading the login's answer: %w", RedactURLErrors(readErr))
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return loginToken{}, answeredError(resp.StatusCode, resp.Header.Get("Location") != "", answer, secrets...)
	}
	if len(answer) > loginAnswerLimit {
		return loginToken{}, fmt.Errorf("the login's answer is larger than %d bytes", loginAnswerLimit)
	}
	return loginAnswerToken(ctx, l, resp, answer, start)
}

// loginAnswerToken reads the token, and its lifetime, from a login's answer
// as the login's token, token_header, token_cookie and expires_in say.
func loginAnswerToken(ctx context.Context, l *model.LoginConfig, resp *http.Response, answer []byte, start time.Time) (loginToken, error) {
	var document any
	decoded := false
	decode := func() (any, error) {
		if !decoded {
			decoder := json.NewDecoder(bytes.NewReader(answer))
			decoder.UseNumber()
			if err := decoder.Decode(&document); err != nil {
				return nil, errors.New("the login's answer is not JSON")
			}
			decoded = true
		}
		return document, nil
	}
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
			lifetime, lasts := loginSeconds(float64(cookie.MaxAge))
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
		page, err := decode()
		if err != nil {
			return loginToken{}, err
		}
		// What the expression gave is the token, or text near it: an
		// error says what kind of value it was, never the value.
		value, kind, err := jqOne(ctx, l.Token, page, resp)
		if err != nil {
			return loginToken{}, fmt.Errorf("login.token %q %w", l.Token, err)
		}
		text, ok := value.(string)
		if !ok || text == "" {
			return loginToken{}, fmt.Errorf("login.token %q gave %s; it must give the token, text that is not empty", l.Token, kind)
		}
		token.value = text
	}
	if l.ExpiresIn != "" {
		page, err := decode()
		if err != nil {
			return loginToken{}, err
		}
		value, kind, err := jqOne(ctx, l.ExpiresIn, page, resp)
		if err != nil {
			return loginToken{}, fmt.Errorf("login.expires_in %q %w", l.ExpiresIn, err)
		}
		if value != nil {
			seconds, ok := loginSeconds(value)
			if !ok {
				return loginToken{}, fmt.Errorf("login.expires_in %q gave %s; it must give the token's lifetime in seconds, a number above 0, or null when the answer does not say", l.ExpiresIn, kind)
			}
			token.expires = start.Add(seconds)
		}
	}
	return token, nil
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
		return model.WithOperatorDetail(fmt.Errorf("%s: %s", answered, excerpt), answered+loginAnswerLogged)
	}
	return errors.New(answered)
}

// loginSecretLeast is the shortest secret masked in a login's answer: a
// shorter one is in any text by chance.
const loginSecretLeast = 4

// withoutSecrets is body with each of secrets masked, as it is and as a
// form or JSON writes it.
func withoutSecrets(body []byte, secrets []string) []byte {
	for _, secret := range secrets {
		if len(secret) < loginSecretLeast {
			continue
		}
		quoted, _ := json.Marshal(secret)
		for _, written := range []string{secret, url.QueryEscape(secret), strings.TrimSuffix(strings.TrimPrefix(string(quoted), `"`), `"`)} {
			if bytes.Contains(body, []byte(written)) {
				body = bytes.ReplaceAll(body, []byte(written), []byte("<redacted>"))
			}
		}
	}
	return body
}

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
// one line, with what reads as a credential masked (RedactText), and cut.
func loginExcerpt(body []byte) string {
	if len(body) > 4*loginExcerptBytes {
		body = body[:4*loginExcerptBytes]
	}
	text := strings.Join(strings.Fields(strings.ToValidUTF8(string(body), " ")), " ")
	text = RedactText(text)
	if len(text) > loginExcerptBytes {
		text = strings.ToValidUTF8(text[:loginExcerptBytes], "") + "…"
	}
	return text
}

// jqOne runs a login's jq expression on its response, with $status and
// $headers as a rule has them. It returns the single value and its kind.
// Errors describe what went wrong without quoting the value, as gojq's own
// messages would, since the value may be the token.
func jqOne(ctx context.Context, expression string, page any, resp *http.Response) (value any, kind string, err error) {
	code, err := expr.CompileJQ(expression)
	if err != nil {
		return nil, "", err
	}
	// Within the login's deadline, and no further than a second value,
	// which is enough to refuse it: an expression that never ends, or gives
	// values without end, holds no scrape for ever.
	ctx, ended := expr.WatchMemoryOf(ctx)
	defer func() { _ = ended() }()
	iterator := code.RunWithContext(ctx, page, expr.JQBindings{Status: resp.StatusCode, Headers: jqHeaders(resp.Header)}.Values(page)...)
	count := 0
	for count < 2 {
		v, ok := iterator.Next()
		if !ok {
			break
		}
		if _, failed := v.(error); failed {
			if exceeded := ended(); exceeded != nil {
				return nil, "", model.MarkError(fmt.Errorf("was stopped: %w", exceeded), model.ErrLimitExceeded)
			}
			return nil, "", errors.New("failed on the login's answer")
		}
		if count == 0 {
			value = v
		}
		count++
	}
	if count != 1 {
		if count == 0 {
			return nil, "", errors.New("gave no value; it must give one")
		}
		return nil, "", errors.New("gave more than one value; it must give one")
	}
	return value, jsonKind(value), nil
}

// loginSeconds reads a lifetime in seconds: a number above 0, or text of
// one, as some servers write expires_in.
func loginSeconds(value any) (time.Duration, bool) {
	var seconds float64
	switch v := value.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		seconds = f
	case int:
		seconds = float64(v)
	case float64:
		seconds = v
	case *big.Int:
		f, _ := new(big.Float).SetInt(v).Float64()
		seconds = f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, false
		}
		seconds = f
	default:
		return 0, false
	}
	if math.IsNaN(seconds) || seconds <= 0 {
		return 0, false
	}
	// A lifetime too long for a duration is as good as none.
	if seconds > float64(math.MaxInt64/int64(time.Second)) {
		return time.Duration(math.MaxInt64), true
	}
	return time.Duration(seconds * float64(time.Second)), true
}
