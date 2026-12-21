//go:build !select_request_types || request_type_http || request_type_graphite

package fetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// oauth2Login asks the token endpoint u for a token with the client
// credentials grant or the refresh token grant. The refresh token grant uses
// the same form request, with grant_type refresh_token and the refresh token
// added, which clientcredentials sends like its own (it allows another
// grant_type). A public client, with no secret, sends its id as a parameter.
func oauth2Login(ctx context.Context, client *http.Client, l *model.LoginConfig, u *url.URL, host string, start time.Time) (loginToken, error) {
	id := l.ClientID
	if l.ClientIDFile != "" {
		value, err := ReadCredentialFile(l.ClientIDFile)
		if err != nil {
			return loginToken{}, fmt.Errorf("reading login.client_id_file: %w", err)
		}
		if value == "" {
			return loginToken{}, fmt.Errorf("login.client_id_file %s is empty", l.ClientIDFile)
		}
		id = value
	}
	var secret string
	if l.ClientSecretFile != "" {
		value, err := ReadCredentialFile(l.ClientSecretFile)
		if err != nil {
			return loginToken{}, fmt.Errorf("reading login.client_secret_file: %w", err)
		}
		if value == "" {
			return loginToken{}, fmt.Errorf("login.client_secret_file %s is empty", l.ClientSecretFile)
		}
		secret = value
	}
	style := oauth2.AuthStyleInHeader
	if l.AuthStyle == "params" || secret == "" {
		style = oauth2.AuthStyleInParams
	}
	params := url.Values{}
	for name, value := range l.EndpointParams {
		params.Set(name, value)
	}
	var refresh oauth2Refresh
	if l.GrantType == "refresh_token" {
		var err error
		if refresh, err = oauth2RefreshToken(l, u, host); err != nil {
			return loginToken{}, err
		}
		params.Set("grant_type", "refresh_token")
		params.Set("refresh_token", refresh.sent)
	}
	config := clientcredentials.Config{ClientID: id, ClientSecret: secret, TokenURL: u.String(), Scopes: l.Scopes, EndpointParams: params, AuthStyle: style}
	token, err := config.Token(context.WithValue(ctx, oauth2.HTTPClient, client))
	if err != nil {
		var refused *oauth2.RetrieveError
		if errors.As(err, &refused) && refused.Response != nil {
			status := refused.Response.StatusCode
			if refused.ErrorCode != "" {
				return loginToken{}, oauth2RefusedError(status, refused.ErrorCode, refused.ErrorDescription, secret, refresh.sent)
			}
			return loginToken{}, answeredError(status, refused.Response.Header.Get("Location") != "", refused.Body, secret, refresh.sent)
		}
		// The library's own words: a connection that failed quotes the
		// URL, whose query values are masked; a token missing from the
		// answer says so.
		said := errors.New(RedactText(RedactURLErrors(err).Error()))
		var failed *url.Error
		if errors.As(err, &failed) || err.Error() == oauth2EmptyAnswer {
			// A failed connection's words quote the first line of an
			// answer that is no HTTP, as the target's do (answerquoted.go):
			// read before RedactText, which may mask Go's words.
			if told, quoted := toldOfGoQuoting(RedactURLErrors(err).Error()); quoted {
				return loginToken{}, model.WithOperatorDetail(said, told)
			}
			return loginToken{}, said
		}
		// Any other is an answer the library could not read, and its
		// words quote what in it could not be: the endpoint's text, which
		// is the operator's.
		return loginToken{}, model.WithOperatorDetail(said, "the token endpoint's answer could not be read as a token"+loginAnswerLogged)
	}
	if l.GrantType == "refresh_token" {
		refresh.answered(token.RefreshToken)
	}
	out := loginToken{value: token.AccessToken}
	if !token.Expiry.IsZero() {
		// The library reads expires_in against its own clock; the
		// lifetime is counted from when the login began, as a json
		// login's is.
		out.expires = start.Add(time.Until(token.Expiry))
	}
	return out, nil
}

// oauth2Refresh is the refresh token a login sends: the file's, or the
// one the endpoint answered a login of the same file with in its place,
// and where the login's key is kept.
type oauth2Refresh struct {
	key, file, sent string
}

// oauth2Rotated holds the refresh tokens that token endpoints returned in
// place of the ones sent, keyed by login block and endpoint. An endpoint that
// rotates refresh tokens (Microsoft's identity platform, and Okta and Auth0
// with rotation on) expects the new one from then on and may refuse the old.
// The new one is sent until the file changes, which means the operator put
// another one in place. The file itself is never written, since it lives in
// a Secret mounted read-only. At most maxLoginEntries are kept, as for
// tokens.
var oauth2Rotated = struct {
	sync.Mutex
	byLogin map[string]oauth2Rotation
}{byLogin: map[string]oauth2Rotation{}}

// oauth2Rotation is a refresh token answered in place of the file's.
type oauth2Rotation struct {
	file, current string
}

// oauth2RefreshToken reads the refresh token that a login of l sends to the
// endpoint u, at the virtual host host when it is not "". This is the file's
// token, unless that endpoint has since returned a replacement and the file
// still holds what it held then. A relative login.url is a different
// endpoint at each target, and at each virtual host of one, with its own
// refresh tokens.
func oauth2RefreshToken(l *model.LoginConfig, u *url.URL, host string) (oauth2Refresh, error) {
	file, err := ReadCredentialFile(l.RefreshTokenFile)
	if err != nil {
		return oauth2Refresh{}, fmt.Errorf("reading login.refresh_token_file: %w", err)
	}
	if file == "" {
		return oauth2Refresh{}, fmt.Errorf("login.refresh_token_file %s is empty", l.RefreshTokenFile)
	}
	r := oauth2Refresh{key: loginFingerprint(l) + "\x00" + u.String() + "\x00" + host, file: file, sent: file}
	oauth2Rotated.Lock()
	defer oauth2Rotated.Unlock()
	if rotation, ok := oauth2Rotated.byLogin[r.key]; ok && rotation.file == file {
		r.sent = rotation.current
	}
	return r, nil
}

// answered keeps the refresh token the endpoint answered, when it is
// another than the one sent, for the next login.
func (r oauth2Refresh) answered(token string) {
	if token == "" || token == r.sent {
		return
	}
	oauth2Rotated.Lock()
	defer oauth2Rotated.Unlock()
	if _, known := oauth2Rotated.byLogin[r.key]; !known && len(oauth2Rotated.byLogin) >= maxLoginEntries {
		clear(oauth2Rotated.byLogin)
	}
	oauth2Rotated.byLogin[r.key] = oauth2Rotation{file: r.file, current: token}
}

// oauth2EmptyAnswer is the library's error for an answer without a token,
// which quotes nothing of it.
const oauth2EmptyAnswer = "oauth2: server response missing access_token"
