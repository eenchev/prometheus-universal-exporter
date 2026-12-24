package fetch

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Google's access tokens, for the gcp secret store and the gcpmonitoring
// request type. Where the exporter runs on Google Cloud, with Workload
// Identity on GKE or a service account attached to the machine, the
// metadata server gives one, and nothing is configured. A service
// account's key file is used in its place: the credentials_file of the
// store or the collector, or the one the GOOGLE_APPLICATION_CREDENTIALS
// environment variable names. A JWT signed with the key is exchanged for a
// token (RFC 7523). Nothing but the standard library is used.

const (
	gcpMetadataHost = "metadata.google.internal"
	gcpJWTGrant     = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	// GCPCloudPlatformScope is the scope a token is asked for when the
	// caller needs every API, as Secret Manager's reads do.
	GCPCloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	// GCPMonitoringReadScope is the scope of Cloud Monitoring's reads.
	GCPMonitoringReadScope = "https://www.googleapis.com/auth/monitoring.read"
	// gcpTokenTimeout bounds a token request whose caller's context has no
	// deadline; one that has, a scrape's or a secret store's timeout, is
	// bounded by it alone, so a store's timeout bounds its token request as
	// it bounds its read.
	gcpTokenTimeout = 30 * time.Second
)

// GCPTokens gives the access token requests to Google carry, the one kept
// while it lasts. A token is kept until a minute before it expires (tokenKept).
type GCPTokens struct {
	credentialsFile, scope string
	client                 *http.Client

	// asking is held by the request that asks for a token, so the others
	// wait for the one token, each no longer than its own deadline.
	asking chan struct{}

	mu      sync.Mutex
	token   string
	expires time.Time
}

func newGCPTokens(credentialsFile, scope string, client *http.Client) *GCPTokens {
	return &GCPTokens{credentialsFile: credentialsFile, scope: scope, client: client, asking: make(chan struct{}, 1)}
}

// sharedGCPTokens are the token sources of SharedGCPTokens, by key file and
// scope.
var sharedGCPTokens = struct {
	mu      sync.Mutex
	sources map[[2]string]*GCPTokens
}{sources: map[[2]string]*GCPTokens{}}

// SharedGCPTokens is the token source of a key file, "" for the metadata
// server or GOOGLE_APPLICATION_CREDENTIALS, and a scope, shared by every
// collector that names the same two, so they ask for one token, not one
// each.
func SharedGCPTokens(credentialsFile, scope string) (*GCPTokens, error) {
	sharedGCPTokens.mu.Lock()
	defer sharedGCPTokens.mu.Unlock()
	key := [2]string{credentialsFile, scope}
	if tokens := sharedGCPTokens.sources[key]; tokens != nil {
		return tokens, nil
	}
	client, err := secretClient(model.TLSConfig{}, 0)
	if err != nil {
		return nil, err
	}
	tokens := newGCPTokens(credentialsFile, scope, client)
	sharedGCPTokens.sources[key] = tokens
	return tokens, nil
}

// ForgetSharedGCPTokens drops the shared token sources of the scope whose
// key files keep does not keep, the files no collector in force names.
// Those of other scopes, a secret store's, stay.
func ForgetSharedGCPTokens(scope string, keep func(credentialsFile string) bool) {
	sharedGCPTokens.mu.Lock()
	defer sharedGCPTokens.mu.Unlock()
	for key := range sharedGCPTokens.sources {
		if key[1] == scope && !keep(key[0]) {
			delete(sharedGCPTokens.sources, key)
		}
	}
}

// Forget drops token, after Google refused it with 401, so the next
// request asks for another. A newer one that another request refused at the
// same time has asked for meanwhile is kept.
func (g *GCPTokens) Forget(token string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.token == token {
		g.token = ""
	}
}

// current is the token kept, false when there is none that lasts.
func (g *GCPTokens) current() (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.token, g.token != "" && secretNow.Get()().Before(g.expires)
}

// Token is the token requests carry, the one kept while it lasts, which
// kept says.
func (g *GCPTokens) Token(ctx context.Context) (token string, kept bool, err error) {
	if token, ok := g.current(); ok {
		return token, true, nil
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, gcpTokenTimeout)
		defer cancel()
	}
	select {
	case g.asking <- struct{}{}:
		defer func() { <-g.asking }()
	case <-ctx.Done():
		return "", false, fmt.Errorf("waiting for the access token another request asks for: %w", ctx.Err())
	}
	if token, ok := g.current(); ok {
		return token, true, nil
	}
	file := g.credentialsFile
	if file == "" {
		file = os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")
	}
	var req *http.Request
	from := "the metadata server"
	if file != "" {
		from = "the token endpoint of " + file
		if req, err = gcpKeyRequest(ctx, file, g.scope); err != nil {
			return "", false, err
		}
	} else {
		host := os.Getenv("GCE_METADATA_HOST")
		if host == "" {
			host = gcpMetadataHost
		}
		address := "http://" + host + "/computeMetadata/v1/instance/service-accounts/default/token"
		if g.scope != GCPCloudPlatformScope {
			address += "?scopes=" + url.QueryEscape(g.scope)
		}
		//nolint:gosec // G704: the metadata server, or the one GCE_METADATA_HOST names, as Google's libraries read it
		if req, err = http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody); err != nil {
			return "", false, err
		}
		req.Header.Set("Metadata-Flavor", "Google")
	}
	status, body, err := secretHTTP(g.client, req)
	if err != nil {
		return "", false, fmt.Errorf("asking %s for an access token: %w; outside Google Cloud, name a service account's key with credentials_file", from, err)
	}
	var answer struct {
		AccessToken string  `json:"access_token"`
		ExpiresIn   float64 `json:"expires_in"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.AccessToken == "" {
		return "", false, fmt.Errorf("%s gave no access token (%d): %s", from, status, secretStoreSaid(body))
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.token = answer.AccessToken
	g.expires = secretNow.Get()().Add(tokenKept(time.Duration(answer.ExpiresIn * float64(time.Second))))
	return g.token, false, nil
}

// tokenKept is how long a token Google gives for lifetime is used: until a
// minute before it expires, or, for a token that lives two minutes or less,
// half its life, so a short-lived one is still kept a while.
func tokenKept(lifetime time.Duration) time.Duration {
	return lifetime - min(time.Minute, lifetime/2)
}

// gcpKeyRequest is the request that exchanges a JWT signed with a service
// account's key for an access token.
func gcpKeyRequest(ctx context.Context, file, scope string) (*http.Request, error) {
	raw, err := os.ReadFile(file) //nolint:gosec // G703: the store's credentials_file, which the configuration names
	if err != nil {
		return nil, fmt.Errorf("reading credentials_file: %w", err)
	}
	var key struct {
		Type         string `json:"type"`
		ClientEmail  string `json:"client_email"`
		PrivateKey   string `json:"private_key"`
		PrivateKeyID string `json:"private_key_id"`
		TokenURI     string `json:"token_uri"`
	}
	if err := json.Unmarshal(raw, &key); err != nil || key.Type != "service_account" || key.ClientEmail == "" || key.PrivateKey == "" {
		return nil, fmt.Errorf("credentials_file %s is not a service account's key, the JSON file with type service_account that Google Cloud gives for one", file)
	}
	if key.TokenURI == "" {
		key.TokenURI = "https://oauth2.googleapis.com/token"
	}
	block, _ := pem.Decode([]byte(key.PrivateKey))
	if block == nil {
		return nil, fmt.Errorf("credentials_file %s has a private_key that is not PEM", file)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		if parsed, err = x509.ParsePKCS1PrivateKey(block.Bytes); err != nil {
			return nil, fmt.Errorf("credentials_file %s has a private_key that is not an RSA key", file)
		}
	}
	signer, isRSA := parsed.(*rsa.PrivateKey)
	if !isRSA {
		return nil, fmt.Errorf("credentials_file %s has a private_key that is not an RSA key", file)
	}
	now := secretNow.Get()()
	encode := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	unsigned := encode(map[string]string{"alg": "RS256", "typ": "JWT", "kid": key.PrivateKeyID}) + "." +
		encode(map[string]any{"iss": key.ClientEmail, "scope": scope, "aud": key.TokenURI, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(rand.Reader, signer, crypto.SHA256, digest[:])
	if err != nil {
		return nil, fmt.Errorf("signing with the key of credentials_file: %w", err)
	}
	form := url.Values{"grant_type": {gcpJWTGrant}, "assertion": {unsigned + "." + base64.RawURLEncoding.EncodeToString(signature)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, key.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("credentials_file %s has the token_uri %q, which is no URL", file, key.TokenURI)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req, nil
}

// GoogleSaid is what a Google API's error answer says, its status and
// message, or an answer that is no such error, on one line and cut as
// BrokerSaid cuts it.
func GoogleSaid(body []byte) string {
	var answer struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) == nil && answer.Error.Message != "" {
		return BrokerSaid(strings.TrimSpace(answer.Error.Status + " " + answer.Error.Message))
	}
	return BrokerSaid(strings.Join(strings.Fields(string(body)), " "))
}
