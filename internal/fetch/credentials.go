package fetch

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The credential keys, basic_auth, bearer_token and bearer_token_file, mean
// the same for every type that sends them: an Authorization header over HTTP,
// the authorization metadata over gRPC.

// CollectorAuthorization is RequestAuthorization for a request that also
// carries forwarded headers: a static target's own, or those a probe
// forwards. An Authorization among them is sent instead of the collector's,
// so the collector's is not built at all. A static target with its own
// credential must not fail because the collector's credential file, which
// it never sends, is missing or empty.
func CollectorAuthorization(c *model.Collector, forwarded ...http.Header) (string, error) {
	for _, headers := range forwarded {
		for name, values := range headers {
			if len(values) > 0 && strings.EqualFold(name, "Authorization") {
				return "", nil
			}
		}
	}
	return RequestAuthorization(c)
}

// CheckBasicUsername refuses a Basic credential's username that holds a
// colon. The credential is the username and the password joined by a colon
// (RFC 7617), and a server splits it at the first one. A username with a
// colon reaches the server as a shorter username plus a password that
// starts with the rest of it. The server then refuses it on every scrape,
// or the exporter's own web.basic_auth never matches it. The value itself
// is never shown.
func CheckBasicUsername(username string) error {
	if strings.Contains(username, ":") {
		return errors.New(`holds a colon (":"), which ends the username of a Basic credential (RFC 7617): the server reads the username up to it and the rest as the start of the password, so a Basic username cannot hold one`)
	}
	return nil
}

// CheckBasicAuth refuses a request.basic_auth, of a collector or a static
// target, that writes its username or its password both ways, or names a
// blank path. The files themselves are read at each request.
func CheckBasicAuth(b *model.BasicAuth) error {
	if b == nil {
		return nil
	}
	for _, half := range []struct{ key, value, file string }{{"username", b.Username, b.UsernameFile}, {"password", b.Password, b.PasswordFile}} {
		switch {
		case half.value != "" && half.file != "":
			return fmt.Errorf("request.basic_auth sets both %s and %s_file; use one", half.key, half.key)
		case half.file != "" && strings.TrimSpace(half.file) == "":
			return fmt.Errorf("request.basic_auth.%s_file is blank; write the path of the file, or leave it out", half.key)
		}
	}
	return nil
}

// basicCredential is the username and the password of a request.basic_auth,
// those of files read now.
func basicCredential(b *model.BasicAuth) (username, password string, err error) {
	if b == nil {
		return "", "", nil
	}
	username, password = b.Username, b.Password
	if b.UsernameFile != "" {
		if username, err = readBasicFile("username", b.UsernameFile); err != nil {
			return "", "", err
		}
		if err := CheckBasicUsername(username); err != nil {
			return "", "", fmt.Errorf("request.basic_auth.username_file %s %w", b.UsernameFile, err)
		}
	}
	if b.PasswordFile != "" {
		if password, err = readBasicFile("password", b.PasswordFile); err != nil {
			return "", "", err
		}
	}
	return username, password, nil
}

// readBasicFile reads a file of a request.basic_auth, half of which is the
// username or the password. An empty one is refused: the target would only
// refuse the credential.
func readBasicFile(half, path string) (string, error) {
	value, err := ReadCredentialFile(path)
	if err != nil {
		return "", fmt.Errorf("reading request.basic_auth.%s_file: %w", half, err)
	}
	if value == "" {
		return "", fmt.Errorf("request.basic_auth.%s_file %s is empty", half, path)
	}
	return value, nil
}

// RequestAuthorization is the Authorization value a collector's credential
// keys make, or "" when it sets none. Credential files are read on every
// call, so a rotated secret is picked up at the next request.
func RequestAuthorization(c *model.Collector) (string, error) {
	return authorization(c.Request.BasicAuth, c.Request.BearerToken, c.Request.BearerTokenFile)
}

// authorization is the Authorization value of the credential keys of a
// collector or a static target.
func authorization(basic *model.BasicAuth, token, tokenFile string) (string, error) {
	username, password, err := basicCredential(basic)
	if err != nil {
		return "", err
	}
	if username != "" || password != "" {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+password)), nil
	}
	if tokenFile != "" {
		value, err := ReadCredentialFile(tokenFile)
		if err != nil {
			return "", fmt.Errorf("reading bearer token file: %w", err)
		}
		if value == "" {
			return "", fmt.Errorf("bearer token file %s is empty", tokenFile)
		}
		token = value
	}
	if token != "" {
		return "Bearer " + token, nil
	}
	return "", nil
}
