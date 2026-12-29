//go:build !select_request_types || request_type_http || request_type_graphite

package fetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// oauth2Login asks the token endpoint u for a token with the client
// credentials grant or the refresh token grant. The refresh token grant uses
// the same form request, with grant_type refresh_token and the refresh token
// added, which clientcredentials sends like its own (it allows another
// grant_type). A public client, with no secret, sends its id as a parameter.
func oauth2Login(ctx context.Context, client *http.Client, l *model.LoginConfig, u *url.URL, host string, start time.Time) (loginToken, error) {
	id, secret, err := oauth2Client(l)
	if err != nil {
		return loginToken{}, err
	}
	style := oauth2.AuthStyleInHeader
	if l.AuthStyle == "params" || secret == "" {
		style = oauth2.AuthStyleInParams
	}
	params := url.Values{}
	for name, value := range l.EndpointParams {
		params.Set(name, value)
	}
	var turn *RefreshTurn
	sent := ""
	if l.GrantType == "refresh_token" {
		file, err := RequiredCredential("login.refresh_token_file", l.RefreshTokenFile)
		if err != nil {
			return loginToken{}, err
		}
		// A relative login.url is a different endpoint at each target, and
		// at each virtual host of one, with its own refresh tokens.
		if turn, err = TakeRefreshTurn(ctx, u.String(), host, file, l.KeepFile); err != nil {
			return loginToken{}, err
		}
		defer turn.Release()
		sent = turn.Token
		params.Set("grant_type", "refresh_token")
		params.Set("refresh_token", sent)
	}
	config := clientcredentials.Config{ClientID: id, ClientSecret: secret, TokenURL: u.String(), Scopes: l.Scopes, EndpointParams: params, AuthStyle: style}
	token, err := config.Token(context.WithValue(ctx, oauth2.HTTPClient, client))
	if err != nil {
		var refused *oauth2.RetrieveError
		if errors.As(err, &refused) && refused.Response != nil {
			status := refused.Response.StatusCode
			if refused.ErrorCode != "" {
				return loginToken{}, turn.Refused(refused.ErrorCode, oauth2RefusedError(status, refused.ErrorCode, refused.ErrorDescription, secret, sent))
			}
			return loginToken{}, answeredError(status, refused.Response.Header.Get("Location") != "", refused.Body, secret, sent)
		}
		// The library's own words: a connection that failed quotes the
		// URL, whose query values are masked; a token missing from the
		// answer says so.
		said := errors.New(redact.Text(redact.URLErrors(err).Error()))
		var failed *url.Error
		if errors.As(err, &failed) || err.Error() == oauth2EmptyAnswer {
			// A failed connection's words quote the first line of an
			// answer that is no HTTP, as the target's do (answerquoted.go):
			// read before redact.Text, which may mask Go's words.
			if told, quoted := toldOfGoQuoting(redact.URLErrors(err).Error()); quoted {
				return loginToken{}, model.WithOperatorDetail(said, told)
			}
			return loginToken{}, said
		}
		// Any other is an answer the library could not read, and its
		// words quote what in it could not be: the endpoint's text, which
		// is the operator's.
		return loginToken{}, model.WithOperatorDetail(said, "the token endpoint's answer could not be read as a token"+loginAnswerLogged)
	}
	if turn != nil {
		turn.Answered(token.RefreshToken)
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

// oauth2EmptyAnswer is the library's error for an answer without a token,
// which quotes nothing of it.
const oauth2EmptyAnswer = "oauth2: server response missing access_token"

// loginCodeGrant is how a user's sign-in gets the refresh token of the login
// of c (RequestType.CodeGrant).
func loginCodeGrant(c *model.Collector) (*CodeGrant, error) {
	l := c.Request.Login
	switch {
	case l == nil:
		return nil, fmt.Errorf("collector %q has no request.login; a sign-in gets the refresh token of a login of type oauth2 with grant_type: refresh_token", c.Name)
	case l.Type != "oauth2" || l.GrantType != "refresh_token":
		return nil, fmt.Errorf("the request.login of collector %q sends no refresh token; a sign-in gets the one of a login of type oauth2 with grant_type: refresh_token", c.Name)
	case relativeLogin(l):
		return nil, fmt.Errorf("the request.login.url of collector %q is a path, which is another endpoint at each target; write the token endpoint's whole URL for the sign-in", c.Name)
	}
	id, secret, err := oauth2Client(l)
	if err != nil {
		return nil, err
	}
	client, proxy, err := loginClient(c, l)
	if err != nil {
		return nil, err
	}
	return &CodeGrant{
		TokenURL: l.URL, ClientID: id, ClientSecret: secret, SecretInHeader: l.AuthStyle != "params",
		Scopes: l.Scopes, Params: l.EndpointParams, RefreshTokenFile: l.RefreshTokenFile,
		Do: func(req *http.Request) (*http.Response, error) {
			ctx, err := withTargetPolicy(req.Context(), c, req.URL, proxy, false, "")
			if err != nil {
				return nil, err
			}
			return client.Do(req.WithContext(ctx)) // #nosec G704 -- the configuration's token endpoint
		},
	}, nil
}

// oauth2Client is the client's id and secret of an oauth2 login, the secret
// "" for a public client.
func oauth2Client(l *model.LoginConfig) (id, secret string, err error) {
	id = l.ClientID
	if l.ClientIDFile != "" {
		if id, err = RequiredCredential("login.client_id_file", l.ClientIDFile); err != nil {
			return "", "", err
		}
	}
	if l.ClientSecretFile != "" {
		if secret, err = RequiredCredential("login.client_secret_file", l.ClientSecretFile); err != nil {
			return "", "", err
		}
	}
	return id, secret, nil
}
