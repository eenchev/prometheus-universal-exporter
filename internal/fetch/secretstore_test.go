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
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// storesInForce checks entries and puts them in force for the test, with a
// clock the test moves.
func storesInForce(t *testing.T, entries ...model.SecretStore) *time.Time {
	t.Helper()
	if err := ValidateSecretStores(entries); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	secretNow.Set(func() time.Time { return now })
	FollowSecretStores(nil)
	FollowSecretStores(entries)
	t.Cleanup(func() {
		secretNow.Set(time.Now)
		FollowSecretStores(nil)
	})
	return &now
}

// vaultStandIn is a Vault server of one KV version 2 secret, secret/data/db,
// and one of version 1, legacy/db, which a token it gave at a kubernetes or
// approle login reads.
type vaultStandIn struct {
	*httptest.Server
	mu sync.Mutex
	// logins and reads count the requests; down answers every one with
	// 503; revoked refuses the tokens given so far.
	logins, reads int
	down          bool
	revoked       map[string]bool
	namespaces    []string
	password      string
}

func startVault(t *testing.T) *vaultStandIn {
	t.Helper()
	v := &vaultStandIn{revoked: map[string]bool{}, password: "s3cret"}
	v.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.namespaces = append(v.namespaces, r.Header.Get("X-Vault-Namespace"))
		if v.down {
			http.Error(w, `{"errors":["Vault is sealed"]}`, http.StatusServiceUnavailable)
			return
		}
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/v1/auth/kubernetes/login", "/v1/auth/approle/login":
			var login map[string]string
			_ = json.Unmarshal(body, &login)
			kubernetes := login["role"] == "exporter" && login["jwt"] == "service-account-jwt"
			approle := login["role_id"] == "role-1" && login["secret_id"] == "secret-id-1"
			if !kubernetes && !approle {
				http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
				return
			}
			v.logins++
			_, _ = fmt.Fprintf(w, `{"auth":{"client_token":"token-%d","lease_duration":3600}}`, v.logins)
		case "/v1/secret/data/db", "/v1/legacy/db":
			token := r.Header.Get("X-Vault-Token")
			if !strings.HasPrefix(token, "token-") && token != "root" || v.revoked[token] {
				http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
				return
			}
			v.reads++
			// A version deleted, or destroyed, is answered 404 with its
			// metadata, as Vault answers it.
			if version := r.URL.Query().Get("version"); version == "8" || version == "9" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = fmt.Fprintf(w, `{"data":{"data":null,"metadata":{"deletion_time":"2026-12-24T15:38:06Z","destroyed":%t,"version":%s}}}`, version == "9", version)
				return
			}
			if r.URL.Path == "/v1/legacy/db" {
				_, _ = fmt.Fprintf(w, `{"data":{"password":%q}}`, v.password)
				return
			}
			_, _ = fmt.Fprintf(w, `{"data":{"data":{"password":%q,"port":5432,"version":%q},"metadata":{"version":3}}}`, v.password+"\n", r.URL.Query().Get("version"))
		default:
			http.Error(w, `{"errors":[]}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(v.Close)
	return v
}

func (v *vaultStandIn) counts() (logins, reads int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.logins, v.reads
}

func (v *vaultStandIn) set(change func(*vaultStandIn)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	change(v)
}

func kubernetesVault(t *testing.T, v *vaultStandIn, edit func(*model.SecretStore)) model.SecretStore {
	t.Helper()
	jwt := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(jwt, []byte("service-account-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := model.SecretStore{Name: "vault-prod", Type: "vault", Address: v.URL, Auth: &model.SecretStoreAuth{Method: "kubernetes", Role: "exporter", JWTFile: jwt}}
	if edit != nil {
		edit(&e)
	}
	return e
}

// A key that names a credential file reads a reference from its store: the
// field of the secret, without the whitespace around it. The exporter logs
// in once, and a secret read is kept for cache_ttl: its fields, and reads
// of it within that time, cost the store nothing; after it the store is
// asked again, and what it holds then is what is read.
func TestACredentialIsReadFromVaultAndKept(t *testing.T) {
	vault := startVault(t)
	now := storesInForce(t, kubernetesVault(t, vault, func(e *model.SecretStore) { e.Namespace = "team-a" }))
	const ref = "secret://vault-prod/secret/data/db#password"
	for range 3 {
		if got, err := ReadCredentialFile(ref); err != nil || got != "s3cret" {
			t.Fatalf("%q, %v", got, err)
		}
	}
	if got, err := ReadCredentialFile("secret://vault-prod/secret/data/db#port"); err != nil || got != "5432" {
		t.Fatalf("a number of the secret: %q, %v", got, err)
	}
	if logins, reads := vault.counts(); logins != 1 || reads != 1 {
		t.Fatalf("%d logins and %d reads, want one of each", logins, reads)
	}
	if got, err := ReadCredentialFile("secret://vault-prod/secret/data/db?version=2#version"); err != nil || got != "2" {
		t.Fatalf("a version: %q, %v", got, err)
	}
	vault.set(func(v *vaultStandIn) { v.password = "rotated" })
	*now = now.Add(4 * time.Minute)
	if got, _ := ReadCredentialFile(ref); got != "s3cret" {
		t.Fatalf("within cache_ttl the store was asked again: %q", got)
	}
	*now = now.Add(2 * time.Minute)
	if got, err := ReadCredentialFile(ref); err != nil || got != "rotated" {
		t.Fatalf("past cache_ttl: %q, %v", got, err)
	}
	if logins, _ := vault.counts(); logins != 1 {
		t.Fatalf("%d logins; the token is kept for its lease", logins)
	}
	vault.mu.Lock()
	for _, namespace := range vault.namespaces {
		if namespace != "team-a" {
			t.Errorf("a request without the namespace: %q", vault.namespaces)
			break
		}
	}
	vault.mu.Unlock()
	if got, err := ReadCredentialFile("secret://vault-prod/legacy/db#password"); err != nil || got != "rotated" {
		t.Fatalf("a KV version 1 secret: %q, %v", got, err)
	}
	counts := SecretStoreCounts()
	if len(counts) != 1 || counts[0].Name != "vault-prod" || counts[0].Requests != 4 || counts[0].Failed != 0 || counts[0].Stale != 0 {
		t.Errorf("counts %+v", counts)
	}
}

// When the store cannot be asked past cache_ttl, the secret read before is
// used, and counted, for max_stale more, the store asked again no sooner
// than a few seconds after it failed; past max_stale the read fails, as
// does the read of a secret never read. A token Vault refuses is replaced
// by logging in again, once.
func TestASecretKeptIsUsedWhileTheStoreIsDown(t *testing.T) {
	vault := startVault(t)
	stale := model.Duration(10 * time.Minute)
	now := storesInForce(t, kubernetesVault(t, vault, func(e *model.SecretStore) { e.MaxStale = &stale }))
	const ref = "secret://vault-prod/secret/data/db#password"
	if _, err := ReadCredentialFile(ref); err != nil {
		t.Fatal(err)
	}
	vault.set(func(v *vaultStandIn) { v.down = true })
	*now = now.Add(6 * time.Minute)
	for range 3 {
		if got, err := ReadCredentialFile(ref); err != nil || got != "s3cret" {
			t.Fatalf("with the store down: %q, %v", got, err)
		}
	}
	if c := SecretStoreCounts()[0]; c.Requests != 2 || c.Failed != 1 || c.Stale != 3 {
		t.Errorf("counts %+v, want the store asked once more, and three stale reads", c)
	}
	if _, err := ReadCredentialFile("secret://vault-prod/legacy/db#password"); err == nil || !strings.Contains(err.Error(), "reading secret://vault-prod/legacy/db: vault answered 503: Vault is sealed") {
		t.Errorf("a secret never read: %v", err)
	}
	*now = now.Add(10 * time.Minute)
	if _, err := ReadCredentialFile(ref); err == nil || !strings.Contains(err.Error(), "vault answered 503") {
		t.Errorf("past max_stale: %v", err)
	}
	vault.set(func(v *vaultStandIn) { v.down, v.revoked["token-1"] = false, true })
	*now = now.Add(time.Minute)
	if got, err := ReadCredentialFile(ref); err != nil || got != "s3cret" {
		t.Fatalf("after the token was revoked: %q, %v", got, err)
	}
	if logins, _ := vault.counts(); logins != 2 {
		t.Errorf("%d logins, want a second for the token refused", logins)
	}
}

// heldStore is a store of one secret whose requests, while it is held, wait
// until they are let go or out of time.
type heldStore struct {
	mu    sync.Mutex
	held  chan struct{}
	asked atomic.Int64
}

func (h *heldStore) hold(held chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held = held
}

func (h *heldStore) Read(ctx context.Context, _ SecretReference) (SecretDocument, error) {
	n := h.asked.Add(1)
	h.mu.Lock()
	held := h.held
	h.mu.Unlock()
	if held != nil {
		select {
		case <-held:
		case <-ctx.Done():
			return SecretDocument{}, ctx.Err()
		}
	}
	return SecretDocument{Text: fmt.Sprintf("secret-%d", n)}, nil
}

// A store that takes a request and does not answer it holds up no read that
// has a secret it may use: the first waits for secretPatience, the others not
// at all, and all share one request. What the request gives in the end is
// kept. A request that runs out of time is a failure, and the store is then
// asked again without a wait. A secret never read waits for the store.
func TestAStoreThatHangsHoldsUpNoReadWithASecretKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := &heldStore{}
		s := &secretStore{backend: backend, cacheTTL: time.Minute, maxStale: time.Hour, timeout: 30 * time.Second, kept: map[string]*secretKept{}}
		read := func(want string, least, most time.Duration) {
			t.Helper()
			began := time.Now()
			got, err := s.document(SecretReference{Store: "s", Path: "p"})
			if took := time.Since(began); err != nil || got.Text != want || took < least || took > most {
				t.Fatalf("%q, %v after %s; want %q after %s to %s", got.Text, err, took, want, least, most)
			}
		}
		held := make(chan struct{})
		backend.hold(held)
		time.AfterFunc(10*time.Second, func() { close(held) })
		read("secret-1", 10*time.Second, 10*time.Second)

		held = make(chan struct{})
		backend.hold(held)
		time.Sleep(2 * time.Minute)
		read("secret-1", secretDefaultPatience, secretDefaultPatience)
		for range 3 {
			read("secret-1", 0, 0)
		}
		if n := backend.asked.Load(); n != 2 {
			t.Fatalf("the store was asked %d times, want one request the reads share", n)
		}
		close(held)
		synctest.Wait()
		read("secret-2", 0, 0)

		// Out of time: a failure, after which it is asked again behind the
		// reads, until it answers.
		backend.hold(make(chan struct{}))
		time.Sleep(2 * time.Minute)
		read("secret-2", secretDefaultPatience, secretDefaultPatience)
		time.Sleep(time.Minute)
		if n := s.failures.Load(); n != 1 {
			t.Fatalf("%d failures, want the request that ran out of time", n)
		}
		// The store answers only once the read is over: a request free to
		// answer at once might do so before the read looks.
		held = make(chan struct{})
		backend.hold(held)
		read("secret-2", 0, 0)
		close(held)
		synctest.Wait()
		backend.hold(nil)
		read("secret-4", 0, 0)
		if requests, stale := s.requests.Load(), s.stale.Load(); requests != 4 || stale != 6 {
			t.Errorf("%d requests and %d stale reads, want 4 and 6", requests, stale)
		}
		// A store that answers at once again is waited for.
		time.Sleep(2 * time.Minute)
		read("secret-5", 0, 0)
	})
}

// A vault store logs in with a token, of a file or of VAULT_TOKEN, and
// with an AppRole; a login Vault refuses, a secret that is not there and a
// field it does not have each fail the read, saying which.
func TestTheWaysAVaultStoreLogsIn(t *testing.T) {
	vault := startVault(t)
	tokenFile := filepath.Join(t.TempDir(), "vault-token")
	if err := os.WriteFile(tokenFile, []byte("root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VAULT_TOKEN", "root")
	t.Setenv("VAULT_SECRET_ID", "secret-id-1")
	storesInForce(t,
		model.SecretStore{Name: "by-file", Type: "vault", Address: vault.URL, Auth: &model.SecretStoreAuth{Method: "token", TokenFile: tokenFile}},
		model.SecretStore{Name: "by-env", Type: "vault", Address: vault.URL, Auth: &model.SecretStoreAuth{Method: "token"}},
		model.SecretStore{Name: "by-approle", Type: "vault", Address: vault.URL, Auth: &model.SecretStoreAuth{Method: "approle", RoleID: "role-1"}},
		model.SecretStore{Name: "wrong-role", Type: "vault", Address: vault.URL, Auth: &model.SecretStoreAuth{Method: "approle", RoleID: "role-2"}},
	)
	for _, store := range []string{"by-file", "by-env", "by-approle"} {
		if got, err := ReadCredentialFile("secret://" + store + "/secret/data/db#password"); err != nil || got != "s3cret" {
			t.Errorf("%s: %q, %v", store, got, err)
		}
	}
	for ref, want := range map[string]string{
		"secret://wrong-role/secret/data/db#password":        "vault refused the approle login at auth/approle (403): permission denied",
		"secret://by-file/secret/data/other#password":        "vault has no secret at secret/data/other (404); for a KV version 2 mount the path has data/ after the mount",
		"secret://by-file/secret/data/db?version=8#password": "version 8 of the secret at secret/data/db is deleted in vault; undelete it, or name another version with ?version=",
		"secret://by-file/secret/data/db?version=9#password": "version 9 of the secret at secret/data/db is destroyed in vault; name another version with ?version=",
		"secret://by-file/secret/data/db#user":               `names the field "user", which the secret does not have`,
		"secret://nowhere/secret/data/db#password":           `names the secret store "nowhere", and secret_stores has none of that name`,
	} {
		if _, err := ReadCredentialFile(ref); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", ref, err, want)
		}
	}
}

// A gcp store reads the payload of a secret's version with an access token
// of the metadata server, or one a service account's key is exchanged for,
// the request for it signed with the key; the payload is the credential,
// or, with a field, a member of the JSON object it is.
func TestACredentialIsReadFromGoogleSecretManager(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path)
		mu.Unlock()
		switch {
		case r.URL.Path == "/computeMetadata/v1/instance/service-accounts/default/token" && r.Header.Get("Metadata-Flavor") == "Google":
			_, _ = io.WriteString(w, `{"access_token":"metadata-token","expires_in":3600}`)
		case r.URL.Path == "/token":
			_ = r.ParseForm()
			parts := strings.Split(r.PostForm.Get("assertion"), ".")
			if len(parts) != 3 || r.PostForm.Get("grant_type") != gcpJWTGrant {
				http.Error(w, "no assertion", http.StatusBadRequest)
				return
			}
			digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
			claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
			if rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature) != nil || !strings.Contains(string(claims), `"iss":"exporter@demo.iam.gserviceaccount.com"`) {
				http.Error(w, "bad signature", http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"key-token","expires_in":3600}`)
		case strings.HasPrefix(r.URL.Path, "/v1/projects/demo/secrets/"):
			if auth := r.Header.Get("Authorization"); auth != "Bearer metadata-token" && auth != "Bearer key-token" {
				http.Error(w, `{"error":{"code":401,"message":"no token","status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized)
				return
			}
			payload := map[string]string{
				"/v1/projects/demo/secrets/api-token/versions/latest:access": "tok-123\n",
				"/v1/projects/demo/secrets/api-token/versions/4:access":      "tok-old",
				"/v1/projects/demo/secrets/db/versions/latest:access":        `{"user":"monitor","password":"p4ss"}`,
			}[r.URL.Path]
			if payload == "" {
				http.Error(w, `{"error":{"code":404,"message":"Secret not found","status":"NOT_FOUND"}}`, http.StatusNotFound)
				return
			}
			_, _ = fmt.Fprintf(w, `{"name":"x","payload":{"data":%q}}`, base64.StdEncoding.EncodeToString([]byte(payload)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(google.Close)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyJSON, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "exporter@demo.iam.gserviceaccount.com", "private_key_id": "k1",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "token_uri": google.URL + "/token"})
	keyFile := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(keyFile, keyJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(google.URL, "http://"))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	storesInForce(t,
		model.SecretStore{Name: "gcp", Type: "gcp", Project: "demo", Endpoint: google.URL},
		model.SecretStore{Name: "gcp-key", Type: "gcp", Project: "demo", Endpoint: google.URL, CredentialsFile: keyFile},
	)
	for ref, want := range map[string]string{
		"secret://gcp/api-token":           "tok-123",
		"secret://gcp/api-token?version=4": "tok-old",
		"secret://gcp/db#password":         "p4ss",
		"secret://gcp-key/api-token":       "tok-123",
	} {
		if got, err := ReadCredentialFile(ref); err != nil || got != want {
			t.Errorf("%s: %q, %v; want %q", ref, got, err, want)
		}
	}
	for ref, want := range map[string]string{
		"secret://gcp/missing":       "secret manager answered 404: NOT_FOUND Secret not found",
		"secret://gcp/api-token#key": `names the field "key", and the secret is not a JSON object of fields`,
		"secret://gcp/a/b":           "a gcp reference names the secret alone",
	} {
		if _, err := ReadCredentialFile(ref); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", ref, err, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	tokens := 0
	for _, path := range asked {
		if strings.HasSuffix(path, "/token") {
			tokens++
		}
	}
	if tokens != 2 {
		t.Errorf("%d requests for a token, want one of each store: %q", tokens, asked)
	}
}

// secret_stores is checked when the configuration loads: a name a
// reference can write, a type, the keys the type needs and none of
// another's.
func TestSecretStoresAreCheckedAtLoad(t *testing.T) {
	minus := model.Duration(-time.Second)
	vault := func(edit func(*model.SecretStore)) []model.SecretStore {
		e := model.SecretStore{Name: "vault", Type: "vault", Address: "https://vault.example.com:8200", Auth: &model.SecretStoreAuth{Method: "kubernetes", Role: "exporter"}}
		edit(&e)
		return []model.SecretStore{e}
	}
	for want, entries := range map[string][]model.SecretStore{
		"has no name":                              vault(func(e *model.SecretStore) { e.Name = "" }),
		"has an invalid name":                      vault(func(e *model.SecretStore) { e.Name = "my store" }),
		"is named twice":                           append(vault(func(*model.SecretStore) {}), vault(func(*model.SecretStore) {})...),
		"has no type; want aws, gcp or vault":      vault(func(e *model.SecretStore) { e.Type = "" }),
		`has the type "azure"`:                     vault(func(e *model.SecretStore) { e.Type = "azure" }),
		"has no address":                           vault(func(e *model.SecretStore) { e.Address = "" }),
		`has the address "vault.example.com:8200"`: vault(func(e *model.SecretStore) { e.Address = "vault.example.com:8200" }),
		"has no auth.method":                       vault(func(e *model.SecretStore) { e.Auth = nil }),
		`has the auth.method "ldap"`:               vault(func(e *model.SecretStore) { e.Auth.Method = "ldap" }),
		"no auth.role":                             vault(func(e *model.SecretStore) { e.Auth.Role = "" }),
		"sets auth.role_id, which auth.method kub": vault(func(e *model.SecretStore) { e.Auth.RoleID = "r" }),
		"no auth.role_id":                          vault(func(e *model.SecretStore) { e.Auth = &model.SecretStoreAuth{Method: "approle"} }),
		"sets auth.role, which auth.method token":  vault(func(e *model.SecretStore) { e.Auth.Method = "token" }),
		"auth.token_file that is a reference": vault(func(e *model.SecretStore) {
			e.Auth = &model.SecretStoreAuth{Method: "token", TokenFile: "secret://vault/a#b"}
		}),
		"sets project, which a store of type vaul": vault(func(e *model.SecretStore) { e.Project = "p" }),
		"has a cache_ttl of -1s":                   vault(func(e *model.SecretStore) { e.CacheTTL = &minus }),
		"has a max_stale of -1s":                   vault(func(e *model.SecretStore) { e.MaxStale = &minus }),
		"has a timeout of 2m0s":                    vault(func(e *model.SecretStore) { e.Timeout = model.Duration(2 * time.Minute) }),
		"has no project":                           {{Name: "g", Type: "gcp"}},
		"sets address, which a store of type gcp":  {{Name: "g", Type: "gcp", Project: "p", Address: "https://x"}},
		`has the endpoint "ftp://x"`:               {{Name: "g", Type: "gcp", Project: "p", Endpoint: "ftp://x"}},
		"sets project, which a store of type aws":  {{Name: "a", Type: "aws", Project: "p"}},
	} {
		if err := ValidateSecretStores(entries); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err=%v, want %q", err, want)
		}
	}
	if err := ValidateSecretStores(append(vault(func(*model.SecretStore) {}), model.SecretStore{Name: "g", Type: "gcp", Project: "p"})); err != nil {
		t.Error(err)
	}
}

// A reference is taken by a key that names a credential file, written as
// one and naming a store the configuration has; in a key whose file is
// opened as a file, in any other key, written badly or naming no store, it
// is refused, saying where.
func TestReferencesToSecretStoresAreChecked(t *testing.T) {
	stores := []model.SecretStore{{Name: "vault", Type: "vault"}, {Name: "gcp", Type: "gcp"}, {Name: "aws", Type: "aws"}}
	collector := func(edit func(*model.Collector)) *model.Collector {
		c := &model.Collector{Name: "c"}
		edit(c)
		return c
	}
	for want, c := range map[string]*model.Collector{
		"password_file: it names the secret store \"other\"":                                              collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://other/a#b" }),
		"password_file is secret://vault/a, which names no field":                                         collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://vault/a" }),
		"password_file: \"secret://vault/a#\" ends in # and names no field":                               collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://vault/a#" }),
		"password_file: \"secret://vault\" names no secret":                                               collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://vault" }),
		"has a placeholder; a reference to a secret store is used as it is written":                       collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://vault/{{param_team}}/db#password" }),
		"takes one of ?version=":                                                                          collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://gcp/a?v=1" }),
		"has the query \"version=1&stage=b\"":                                                             collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://aws/a?version=1&stage=b" }),
		"password_file: secret://gcp/a?stage=blue names a stage, which a store of type gcp does not have": collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://gcp/a?stage=blue" }),
		"a version id of AWS Secrets Manager has 32 to 64 characters; pick a stage":                       collector(func(c *model.Collector) { c.Request.PasswordFile = "secret://aws/a?version=AWSPREVIOUS" }),
		"ca_file is secret://vault/ca#pem, a reference to a secret store, and the key":                    collector(func(c *model.Collector) { c.Request.TLS.CAFile = "secret://vault/ca#pem" }),
		"private_key_file is secret://vault/k#key":                                                        collector(func(c *model.Collector) { c.Request.PrivateKeyFile = "secret://vault/k#key" }),
		// A key of the request type's own, one of an entry of a mapping whose
		// other entries are right, and one of a list's entry, each with its path.
		"request.secret_file: it names the secret store \"other\"": collector(func(c *model.Collector) {
			c.Request.Own = &struct {
				SecretFile string `yaml:"secret_file"`
			}{"secret://other/a#b"}
		}),
		"request.login.secret_files.b: it names the secret store \"other\"": collector(func(c *model.Collector) {
			c.Request.Login = &model.LoginConfig{SecretFiles: map[string]string{"a": "secret://vault/a#b", "b": "secret://other/a#b", "c": "secret://vault/a#c", "d": "secret://vault/a#d"}}
		}),
		"metrics[1].value_map_file is secret://vault/a#b": collector(func(c *model.Collector) {
			c.Metrics = []model.MetricRule{{}, {ValueMapFile: "secret://vault/a#b"}}
		}),
		"username is secret://vault/a#user, a reference to a secret store, which only ": collector(func(c *model.Collector) { c.Request.Username = "secret://vault/a#user" }),
	} {
		if err := NewSecretReferences(stores).Check("collector", "c", c); err == nil || !strings.Contains(err.Error(), want) || !strings.HasPrefix(err.Error(), `collector "c": `) {
			t.Errorf("err=%v, want %q", err, want)
		}
	}
	taken := collector(func(c *model.Collector) {
		c.Request.BasicAuth = &model.BasicAuth{UsernameFile: "secret://vault/secret/data/api#user", PasswordFile: "secret://vault/secret/data/api#password"}
		c.Request.ProxyBasicAuth = &model.ProxyBasicAuth{UsernameFile: "/run/proxy/user", PasswordFile: "secret://gcp/proxy-password"}
		c.Request.PasswordFile = "secret://vault/secret/data/db#password"
		c.Request.BearerTokenFile = " secret://gcp/api-token?version=3 "
		c.Request.ProxyBasicAuth.UsernameFile = "secret://aws/proxy?stage=AWSPREVIOUS#user"
		c.Request.TLS.CAFile = "/etc/ssl/ca.pem"
	})
	if err := NewSecretReferences(stores).Check("collector", "c", taken); err != nil {
		t.Error(err)
	}
}

// memoryStore is a secret store of a type a test registers: its secrets
// are those of its map, by path, and it counts how often it is asked.
type memoryStore struct {
	secrets map[string]SecretDocument
	asked   int
}

func (m *memoryStore) Read(_ context.Context, ref SecretReference) (SecretDocument, error) {
	m.asked++
	document, ok := m.secrets[ref.Path+ref.Version]
	if !ok {
		return SecretDocument{}, errors.New("no such secret")
	}
	return document, nil
}

// A further kind of store is a type registered with its keys, its check
// and its constructor, and nothing else: its entries are checked, a
// reference to one is read through it, with the cache, the fields and the
// counts every store has, an entry with a key that is not its type's is
// refused, and one whose secrets are fields requires a field of a
// reference.
func TestAFurtherSecretStoreTypeIsARegistration(t *testing.T) {
	store := &memoryStore{secrets: map[string]SecretDocument{
		"db":     {Fields: map[string]any{"password": "p4ss", "port": 5432.0}},
		"token":  {Text: " tok-1\n"},
		"token2": {Text: "tok-2"},
		"json":   {Text: `{"key":"abc","on":true}`},
	}}
	RegisterSecretStoreType(&SecretStoreType{
		Name: "memory",
		Keys: []string{"endpoint"},
		Check: func(e *model.SecretStore) error {
			if e.Endpoint == "" {
				return errors.New("has no endpoint")
			}
			return nil
		},
		New: func(model.SecretStore, time.Duration) (SecretBackend, error) { return store, nil },
	})
	RegisterSecretStoreType(&SecretStoreType{
		Name:          "fields",
		New:           func(model.SecretStore, time.Duration) (SecretBackend, error) { return store, nil },
		FieldRequired: true,
	})
	t.Cleanup(func() {
		delete(secretStoreTypes, "memory")
		delete(secretStoreTypes, "fields")
	})
	if names := SecretStoreTypeNames(); !reflect.DeepEqual(names, []string{"aws", "fields", "gcp", "memory", "vault"}) {
		t.Errorf("types %v", names)
	}
	for want, entry := range map[string]model.SecretStore{
		`secret_stores entry "m" has no endpoint`:                                       {Name: "m", Type: "memory"},
		`secret_stores entry "m" sets project, which a store of type memory does not t`: {Name: "m", Type: "memory", Endpoint: "x", Project: "p"},
		`secret_stores entry "f" sets endpoint, which a store of type fields does not`:  {Name: "f", Type: "fields", Endpoint: "x"},
		`has the type "other"; want aws, fields, gcp, memory or vault`:                  {Name: "o", Type: "other"},
	} {
		if err := ValidateSecretStores([]model.SecretStore{entry}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err=%v, want %q", err, want)
		}
	}
	entries := []model.SecretStore{{Name: "m", Type: "memory", Endpoint: "x"}, {Name: "f", Type: "fields"}}
	storesInForce(t, entries...)
	for ref, want := range map[string]string{
		"secret://m/db#password":     "p4ss",
		"secret://m/db#port":         "5432",
		"secret://m/token":           "tok-1",
		"secret://m/token?version=2": "tok-2",
		"secret://m/json#key":        "abc",
		"secret://m/json#on":         "true",
	} {
		for range 2 {
			if got, err := ReadCredentialFile(ref); err != nil || got != want {
				t.Errorf("%s: %q, %v; want %q", ref, got, err, want)
			}
		}
	}
	if store.asked != 4 {
		t.Errorf("the store was asked %d times for four secrets", store.asked)
	}
	if _, err := ReadCredentialFile("secret://m/db"); err == nil || !strings.Contains(err.Error(), "names no field, and the secret has several") {
		t.Errorf("a secret of fields read whole: %v", err)
	}
	if _, err := ReadCredentialFile("secret://m/missing"); err == nil || !strings.Contains(err.Error(), "reading secret://m/missing: no such secret") {
		t.Errorf("err=%v", err)
	}
	if c := SecretStoreCounts(); len(c) != 2 || c[1].Name != "m" || c[1].Requests != 5 || c[1].Failed != 1 {
		t.Errorf("counts %+v", c)
	}
	references := NewSecretReferences(entries)
	c := &model.Collector{Name: "c"}
	c.Request.PasswordFile = "secret://f/db"
	if err := references.Check("collector", "c", c); err == nil || !strings.Contains(err.Error(), "which names no field; a secret of its store is fields") {
		t.Errorf("err=%v", err)
	}
	c.Request.PasswordFile = "secret://m/token"
	if err := references.Check("collector", "c", c); err != nil {
		t.Error(err)
	}
}

// Every type of store registered says what the rest asks of it: a
// constructor, keys that are keys of an entry, and a description of each
// for the schema that names the type; and every key of an entry that is
// not every type's is some type's.
func TestEverySecretStoreTypeIsWhole(t *testing.T) {
	entryKeys := secretTypeKeys()
	taken := map[string]bool{}
	rules := SecretStoreKeyRules()
	for _, name := range SecretStoreTypeNames() {
		st := secretStoreTypes[name]
		if st.New == nil || st.KeyRules == nil {
			t.Errorf("%s: no constructor or no key rules", name)
			continue
		}
		own := st.KeyRules()
		for _, key := range st.Keys {
			taken[key] = true
			if !slices.Contains(entryKeys, key) {
				t.Errorf("%s takes the key %s, which model.SecretStore has no field for", name, key)
			}
			description, _ := own[key]["description"].(string)
			if !strings.HasPrefix(description, name) {
				t.Errorf("%s describes its key %s as %q; want a description that starts with the type's name", name, key, description)
			}
			if shared, _ := rules[key]["description"].(string); !strings.Contains(shared, description) {
				t.Errorf("the schema's description of %s, %q, has not %s's", key, shared, name)
			}
		}
		for key := range own {
			if top, _, _ := strings.Cut(key, "."); !slices.Contains(st.Keys, top) {
				t.Errorf("%s describes the key %s, which it does not take", name, key)
			}
		}
	}
	for _, key := range entryKeys {
		if !taken[key] {
			t.Errorf("model.SecretStore has the key %s, which no type of store takes", key)
		}
	}
}

// The files of a vault store's tls block are not opened when the
// configuration is checked, which a target allocator does without them:
// they are read when the store is first asked, a read failing for one that
// cannot be, and the store is reached once the file is there.
func TestAVaultStoresTLSFilesAreReadWhenItIsAsked(t *testing.T) {
	vault := startVault(t)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	t.Setenv("VAULT_TOKEN", "root")
	storesInForce(t, model.SecretStore{Name: "vault", Type: "vault", Address: vault.URL, Auth: &model.SecretStoreAuth{Method: "token"}, TLS: model.TLSConfig{CAFile: ca}})
	if _, err := ReadCredentialFile("secret://vault/secret/data/db#password"); err == nil || !strings.Contains(err.Error(), "tls: ") || !strings.Contains(err.Error(), "ca.pem") {
		t.Fatalf("with the CA file missing: %v", err)
	}
	if err := os.WriteFile(ca, []byte(testutil.SelfSigned(t, "vault").CertPEM), 0o600); err != nil {
		t.Fatal(err)
	}
	// The failure is not asked about again for a few seconds.
	now := secretNow.Get()().Add(10 * time.Second)
	secretNow.Set(func() time.Time { return now })
	if got, err := ReadCredentialFile("secret://vault/secret/data/db#password"); err != nil || got != "s3cret" {
		t.Fatalf("with the CA file in place: %q, %v", got, err)
	}
	// A renewed file is read again; the client is kept while none changes.
	b := (*secretStoresInForce.Load())["vault"].backend.(*vaultBackend)
	first, err := b.httpClient()
	if again, againErr := b.httpClient(); err != nil || againErr != nil || again != first {
		t.Errorf("the client was made anew with its files unchanged: %v, %v", err, againErr)
	}
	if err := os.WriteFile(ca, []byte(testutil.SelfSigned(t, "vault-renewed").CertPEM+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if renewed, err := b.httpClient(); err != nil || renewed == first {
		t.Errorf("the client was kept though its CA file changed: %v", err)
	}
	if err := ValidateSecretStores([]model.SecretStore{{Name: "v", Type: "vault", Address: "https://vault.example.com", Auth: &model.SecretStoreAuth{Method: "token"}, TLS: model.TLSConfig{CertFile: "/c.pem"}}}); err == nil || !strings.Contains(err.Error(), "tls sets only one of cert_file and key_file") {
		t.Errorf("a certificate without its key: %v", err)
	}
}

// A pod that mounts no service account token is told so when a vault
// store's kubernetes login looks for it.
func TestAVaultKubernetesLoginWithoutATokenSaysWhatToMount(t *testing.T) {
	if _, err := os.Stat(vaultServiceAccountToken); err == nil {
		t.Skip("this machine has a service account token")
	}
	vault := startVault(t)
	storesInForce(t, model.SecretStore{Name: "vault", Type: "vault", Address: vault.URL, Auth: &model.SecretStoreAuth{Method: "kubernetes", Role: "exporter"}})
	if _, err := ReadCredentialFile("secret://vault/secret/data/db#password"); err == nil || !strings.Contains(err.Error(), "the pod mounts no service account token") {
		t.Fatalf("err=%v", err)
	}
}

// What a store's refusal says is shown on one line with its control
// characters, an escape sequence among them, and its bytes that are not
// UTF-8 written as ?, as a broker's text is: it reaches a probe's answer,
// which a terminal may show.
func TestWhatAStoreSaysIsShownWithoutItsControlCharacters(t *testing.T) {
	for said, want := range map[string]string{
		"permission denied \x1b[31m\x07": "permission denied ?[31m?",
		"line one\r\nline two\tthree":    "line one line two three",
		"caf\xe9 \u0085next é":           "caf? next é",
		"":                               "nothing more",
	} {
		if got := secretStoreSaid([]byte(said)); got != want {
			t.Errorf("%q is shown as %q, want %q", said, got, want)
		}
	}
	if got := vaultSaid([]byte(`{"errors":["denied \u001b[2J"]}`)); got != "denied ?[2J" {
		t.Errorf("vault's errors are shown as %q", got)
	}
}

// Every secret the configuration reads is kept, however many: read in turn,
// more of them than secretsKept are each asked for once within cache_ttl.
// Those that nothing reads any more are dropped past max_stale.
func TestEverySecretReadIsKept(t *testing.T) {
	vault := startVault(t)
	now := storesInForce(t, kubernetesVault(t, vault, nil))
	many := secretsKept + 200
	read := func(from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			if _, err := ReadCredentialFile(fmt.Sprintf("secret://vault-prod/secret/data/db?version=%d#version", i+100)); err != nil {
				t.Fatal(err)
			}
		}
	}
	read(0, many)
	read(0, many)
	if _, reads := vault.counts(); reads != many {
		t.Errorf("%d secrets read twice asked the store %d times, want once each", many, reads)
	}
	*now = now.Add(secretDefaultCacheTTL + secretDefaultMaxStale + time.Second)
	read(many, 3*many)
	store := (*secretStoresInForce.Load())["vault-prod"]
	store.mu.Lock()
	defer store.mu.Unlock()
	if n := len(store.kept); n != 2*many {
		t.Errorf("%d secrets are kept, want the %d read since the others went stale", n, 2*many)
	}
}

// largeSecrets is a store of secrets of a mebibyte each.
type largeSecrets struct{}

func (largeSecrets) Read(_ context.Context, ref SecretReference) (SecretDocument, error) {
	return SecretDocument{Fields: map[string]any{"password": ref.Path, "bundle": strings.Repeat("x", 1<<20)}}, nil
}

// What a store's secrets take in memory is counted, and those of no more use
// are dropped once they take secretBytesKept together, though they are few.
func TestTheMemoryOfAStoresSecretsIsCounted(t *testing.T) {
	now := storesInForce(t, kubernetesVault(t, startVault(t), nil))
	store := (*secretStoresInForce.Load())["vault-prod"]
	store.backend = largeSecrets{}
	read := func(path string) {
		t.Helper()
		if _, err := ReadCredentialFile("secret://vault-prod/" + path + "#password"); err != nil {
			t.Fatal(err)
		}
	}
	held := func(secrets int) {
		t.Helper()
		least := int64(secrets) << 20
		if bytes := SecretStoreCounts()[0].Bytes; bytes < least || bytes > least+int64(secrets)<<10 {
			t.Errorf("%d secrets of a mebibyte take %d bytes", secrets, bytes)
		}
	}
	const many = secretBytesKept >> 20
	for i := range many {
		read(fmt.Sprint("old/", i))
	}
	held(many)
	// Read again, a secret takes the place of what was read before.
	*now = now.Add(secretDefaultCacheTTL + time.Second)
	read("old/0")
	held(many)
	*now = now.Add(secretDefaultCacheTTL + secretDefaultMaxStale)
	read("new")
	held(1)
	if n := len(store.kept); n != 1 {
		t.Errorf("%d secrets are kept, want the one in use", n)
	}
}
