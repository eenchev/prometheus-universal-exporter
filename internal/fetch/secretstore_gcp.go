package fetch

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A gcp store reads a secret over Google Cloud Secret Manager's REST API. It
// reads the version asked for (latest unless the reference names one) of
// the secret the reference names in the store's project. The version's
// payload is the secret's text.
//
// The request carries an access token. Where the exporter runs on Google
// Cloud, with Workload Identity on GKE or a service account attached to the
// machine, the metadata server gives it one, and nothing is configured. A
// service account's key file is used in its place: credentials_file, or the
// one the GOOGLE_APPLICATION_CREDENTIALS environment variable names. A JWT
// signed with the key is exchanged for a token (RFC 7523). A token is kept
// in memory until a minute before it expires, shared with every reader of
// the same key file and scope (SharedGCPTokens, gcptoken.go).

const gcpSecretsEndpoint = "https://secretmanager.googleapis.com" //nolint:gosec // G101: the API's address, not a credential

func init() {
	RegisterSecretStoreType(&SecretStoreType{
		Name:  "gcp",
		Keys:  []string{"project", "credentials_file", "endpoint"},
		Check: checkGCPStore,
		New:   newGCPBackend,
		KeyRules: func() map[string]map[string]any {
			return map[string]map[string]any{
				"project":          {"description": "gcp, required: the Google Cloud project whose secrets are read."},
				"credentials_file": {"description": "gcp: a service account's key file, used in place of the metadata server's token; the GOOGLE_APPLICATION_CREDENTIALS environment variable names one when left out."},
				"endpoint":         {"description": "gcp: the URL of the API in place of the public one, such as a private endpoint."},
			}
		},
	})
}

// checkGCPStore holds a gcp entry to its keys.
func checkGCPStore(e *model.SecretStore) error {
	if err := checkSecretStoreURL("endpoint", e.Endpoint); err != nil {
		return err
	}
	if strings.TrimSpace(e.Project) == "" {
		return errors.New("has no project; name the Google Cloud project whose secrets are read")
	}
	if IsSecretReference(e.CredentialsFile) {
		return errors.New("has a credentials_file that is a reference to a secret store; the key a store is reached with is a file")
	}
	return nil
}

type gcpBackend struct {
	endpoint, project string
	client            *http.Client
	tokens            *GCPTokens
}

func (b *gcpBackend) retired() { b.client.CloseIdleConnections() }

func newGCPBackend(e model.SecretStore, timeout time.Duration) (SecretBackend, error) {
	client, err := secretClient(model.TLSConfig{}, timeout)
	if err != nil {
		return nil, err
	}
	// The store's token is the one every reader of its key file and scope
	// shares (SharedGCPTokens), as the gcp discovery's and gcpmonitoring's
	// are, so a reload, which makes the store anew, asks for none.
	tokens, err := SharedGCPTokens(e.CredentialsFile, GCPCloudPlatformScope)
	if err != nil {
		return nil, err
	}
	b := &gcpBackend{endpoint: strings.TrimRight(e.Endpoint, "/"), project: e.Project, client: client, tokens: tokens}
	if b.endpoint == "" {
		b.endpoint = gcpSecretsEndpoint
	}
	return b, nil
}

func (b *gcpBackend) Read(ctx context.Context, ref SecretReference) (SecretDocument, error) {
	if strings.Contains(ref.Path, "/") {
		return SecretDocument{}, fmt.Errorf("%q is not the name of a secret; a gcp reference names the secret alone, in the store's project", ref.Path)
	}
	version := ref.Version
	if version == "" {
		version = "latest"
	}
	address := b.endpoint + "/v1/projects/" + url.PathEscape(b.project) + "/secrets/" + url.PathEscape(ref.Path) + "/versions/" + url.PathEscape(version) + ":access"
	for attempt := 0; ; attempt++ {
		token, kept, err := b.tokens.Token(ctx)
		if err != nil {
			return SecretDocument{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
		if err != nil {
			return SecretDocument{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		status, body, err := secretHTTP(b.client, req)
		if err != nil {
			return SecretDocument{}, err
		}
		switch {
		case status == http.StatusOK:
			var answer struct {
				Payload struct {
					Data string `json:"data"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(body, &answer); err != nil {
				return SecretDocument{}, errors.New("secret manager's answer is not the JSON of a secret version")
			}
			data, err := base64.StdEncoding.DecodeString(answer.Payload.Data)
			if err != nil {
				return SecretDocument{}, errors.New("secret manager's answer has a payload that is not base64")
			}
			return SecretDocument{Text: string(data)}, nil
		case status == http.StatusUnauthorized && kept && attempt == 0:
			b.tokens.Forget(token)
			continue
		}
		return SecretDocument{}, fmt.Errorf("secret manager answered %d: %s", status, gcpSaid(body))
	}
}

// gcpSaid is the message of a Google API error, or the start of the answer.
func gcpSaid(body []byte) string {
	var answer struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) == nil && answer.Error.Message != "" {
		return secretStoreSaid([]byte(strings.TrimSpace(answer.Error.Status + " " + answer.Error.Message)))
	}
	return secretStoreSaid(body)
}
