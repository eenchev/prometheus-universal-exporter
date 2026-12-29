package fetch

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// A credential is read from a file at each scrape, by the key that names the
// file: password_file, bearer_token_file, community_file and the rest. Where
// a secret may not be written to disk, the same key holds a reference to a
// secret store instead of a path:
//
//	password_file: secret://vault-prod/secret/data/db#password
//
// A reference is secret://, then the name of an entry of secret_stores, then
// the secret's path in the store. ?version= picks a version other than the
// current one, by its number or id, and ?stage= the version that carries a
// staging label, in a store that has them. #field picks one field of a secret
// that holds several.
// Every credential the exporter reads through ReadCredentialFile can be read
// this way. The files it opens otherwise, certificates and private keys among
// them, cannot, and a reference in one of their keys is refused when the
// configuration loads (SecretReferences.Check).
//
// A store has a type: HashiCorp Vault, Google Cloud Secret Manager or AWS
// Secrets Manager. Each type is in its own file that registers it
// (SecretStoreType: secretstore_vault.go, secretstore_gcp.go,
// secretstore_aws.go). A further type is another such file. Everything here
// is the same for every type.
//
// What a store answered is kept in memory, by secret, for cache_ttl. While it
// is fresh, a scrape costs the store nothing, and the fields of one secret
// cost one request. If the store cannot be asked after that, the kept secret
// is used for max_stale more, logged once and counted, since a store that is
// down for a minute should not stop every collector that reads from it. Past
// that, and for a secret never read, the read fails, and so does its scrape.
// A store that failed is not asked again for the same secret for
// secretRetryAfter. Reads in between fail at once, or use the kept secret.
//
// A store that takes the request and does not answer it is as good as down.
// A read that has a kept secret it may use waits for the store no longer than
// secretPatience, and none does while the store is known to be slow. The
// request goes on by itself, within the entry's timeout, and what it gives is
// kept for the reads after it.

const (
	// SecretReferencePrefix is what a reference to a secret store starts
	// with, in a key that names a credential file.
	SecretReferencePrefix = "secret://"

	secretDefaultCacheTTL = 5 * time.Minute
	secretDefaultMaxStale = time.Hour
	secretDefaultTimeout  = 5 * time.Second
	secretMaxTimeout      = time.Minute
	// secretRetryAfter is how long a store that failed for a secret is
	// not asked for it again.
	secretRetryAfter = 5 * time.Second
	// secretDefaultPatience is secretPatience's value.
	secretDefaultPatience = time.Second
	// secretsKept is how many secrets a store keeps before those no longer
	// of use are looked for (sweepLocked). The configuration alone names
	// secrets, so those it reads are all kept, however many.
	secretsKept = 1024
	// secretBytesKept is how many bytes the secrets of a store take before
	// those no longer of use are looked for, however few there are: one may
	// be as large as secretMaxAnswer.
	secretBytesKept = 16 << 20
	// secretMaxAnswer is the most bytes of a store's answer that are read.
	secretMaxAnswer = 1 << 20
)

// IsSecretReference reports whether the value of a key that names a
// credential file is a reference to a secret store.
func IsSecretReference(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), SecretReferencePrefix)
}

// SecretReference is a reference as a store is asked for it: the store it
// names, the secret's path there, the version asked for, or the staging label
// of it, both "" for the current one, and the field, "" for the secret whole.
type SecretReference struct {
	Store, Path, Version, Stage, Field string
}

// secretStoreNamePattern is the name an entry of secret_stores may have,
// which a reference writes as a URL's host.
var secretStoreNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// parseSecretRef reads secret://store/path[?version=v|?stage=s][#field].
func parseSecretRef(value string) (SecretReference, error) {
	written := strings.TrimSpace(value)
	rest, ok := strings.CutPrefix(written, SecretReferencePrefix)
	if !ok {
		return SecretReference{}, fmt.Errorf("%q is not a reference to a secret store; one is written %sstore/path#field", value, SecretReferencePrefix)
	}
	// Which secret is read is the configuration's to say: a placeholder
	// would let a probe choose one, and the target it is sent to.
	if strings.Contains(rest, "{{") {
		return SecretReference{}, fmt.Errorf("%q has a placeholder; a reference to a secret store is used as it is written", written)
	}
	var ref SecretReference
	if i := strings.LastIndexByte(rest, '#'); i >= 0 {
		rest, ref.Field = rest[:i], rest[i+1:]
		if ref.Field == "" {
			return SecretReference{}, fmt.Errorf("%q ends in # and names no field after it", written)
		}
	}
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		query, err := url.ParseQuery(rest[i+1:])
		ref.Version, ref.Stage = query.Get("version"), query.Get("stage")
		if err != nil || len(query) != 1 || len(query["version"])+len(query["stage"]) != 1 || ref.Version+ref.Stage == "" {
			return SecretReference{}, fmt.Errorf("%q has the query %q; a reference takes one of ?version=, the version of the secret to read, and ?stage=, the staging label of it", written, rest[i+1:])
		}
		rest = rest[:i]
	}
	ref.Store, ref.Path, _ = strings.Cut(rest, "/")
	switch {
	case !secretStoreNamePattern.MatchString(ref.Store):
		return SecretReference{}, fmt.Errorf("%q names no secret store; a reference is written %sstore/path#field, the store by its name in secret_stores", written, SecretReferencePrefix)
	case strings.Trim(ref.Path, "/") == "":
		return SecretReference{}, fmt.Errorf("%q names no secret; after the store comes the secret's path in it", written)
	case model.HasControl(ref.Path + ref.Version + ref.Stage + ref.Field):
		return SecretReference{}, fmt.Errorf("%q has a control character", written)
	}
	ref.Path = strings.Trim(ref.Path, "/")
	return ref, nil
}

// SecretDocument is a secret as its store answered it. Text is the whole of a
// secret that is one value. Fields are the fields of a secret that is several
// values, as a Vault secret is. A store gives one of the two. A text secret
// that is a JSON object also has its members as fields.
type SecretDocument struct {
	Text   string
	Fields map[string]any
}

// size is about how many bytes of memory the document takes.
func (d SecretDocument) size() int64 {
	size := int64(len(d.Text))
	if d.Fields != nil {
		size += secretValueSize(d.Fields)
	}
	return size
}

// secretValueBytes is about what each value of a document takes beside its
// text: its place in its map or list, with the key's string.
const secretValueBytes = 32

// secretValueSize is about how many bytes a value read from JSON takes.
func secretValueSize(value any) int64 {
	size := int64(secretValueBytes)
	switch v := value.(type) {
	case string:
		size += int64(len(v))
	case json.Number:
		size += int64(len(v))
	case []any:
		for _, item := range v {
			size += secretValueSize(item)
		}
	case map[string]any:
		for name, field := range v {
			size += int64(len(name)) + secretValueSize(field)
		}
	}
	return size
}

// value is the field asked for, or the secret whole.
func (d SecretDocument) value(ref SecretReference, written string) (string, error) {
	if ref.Field == "" {
		if d.Fields != nil {
			return "", fmt.Errorf("%s names no field, and the secret has several: write the one to read after a #, as %s#password", written, written)
		}
		return strings.TrimSpace(d.Text), nil
	}
	fields := d.Fields
	if fields == nil {
		if err := json.Unmarshal([]byte(d.Text), &fields); err != nil || fields == nil {
			return "", fmt.Errorf("%s names the field %q, and the secret is not a JSON object of fields", written, ref.Field)
		}
	}
	found, ok := fields[ref.Field]
	if !ok {
		return "", fmt.Errorf("%s names the field %q, which the secret does not have", written, ref.Field)
	}
	switch v := found.(type) {
	case string:
		return strings.TrimSpace(v), nil
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case json.Number:
		return v.String(), nil
	case bool:
		return strconv.FormatBool(v), nil
	}
	return "", fmt.Errorf("%s names the field %q, which is not text, a number or a boolean", written, ref.Field)
}

// SecretBackend is one store of a type, made from its entry. It asks the
// store for a secret within ctx, which carries the entry's timeout. It
// returns the whole secret, every field of it, whatever field the reference
// names, since the answer is kept for the other fields too. Several scrapes
// may call it at once. State of its own, such as a login or a token, it
// keeps in memory.
type SecretBackend interface {
	Read(ctx context.Context, ref SecretReference) (SecretDocument, error)
}

// secretBackendRetired is a SecretBackend that keeps connections. It is told
// when a reload took its store away or replaced it, to close the idle ones
// and those still in use once they are idle; a read may still follow.
type secretBackendRetired interface{ retired() }

// SecretStoreType is a kind of secret store: a value of secret_stores[].type.
// Each type registers itself from its own secretstore_<name>.go file
// (RegisterSecretStoreType). Everything else is the same for every type: the
// references, the cache, the use of a secret past its time, the counts, and
// the checks of a configuration and the schema. That code asks the type only
// what follows.
//
// To add one: write secretstore_<name>.go with the type's SecretBackend
// and its registration. Give model.SecretStore a field for each key the
// type takes that no type takes yet, and list the keys in Keys. Describe
// them in KeyRules. Test it against a stand-in of the store. Write its
// section of docs/AUTHENTICATION.md and its rule of the specification's
// § 42.6c. docs/DEVELOPMENT.md has the steps.
type SecretStoreType struct {
	// Name is the value of type.
	Name string
	// Keys are the entry keys the type takes, besides those every type
	// takes (secretCommonKeys). Each is given by its yaml name, and a block
	// such as auth or tls by its own name. An entry that sets another
	// type's key is refused, naming it.
	Keys []string
	// Check holds an entry to the type's rules when the configuration
	// loads: the keys it requires and what each may be. Its error follows
	// the entry's name, as "has no address; ...". Unset, every entry is
	// taken. A type this build is without returns why, for every entry.
	Check func(e *model.SecretStore) error
	// New makes the store of a checked entry. timeout is the most one
	// request to the store may take, for the type's HTTP client
	// (secretClient). It reaches nothing: the first read does.
	New func(e model.SecretStore, timeout time.Duration) (SecretBackend, error)
	// FieldRequired says a secret of the type is fields and never one
	// value, so a reference without a #field is refused at load.
	FieldRequired bool
	// CheckReference holds a reference to the type's rules when the
	// configuration loads: what its version or stage may be. Its error
	// follows the reference's key. Unset, any version is taken and a stage
	// is refused, since most stores have none.
	CheckReference func(ref SecretReference) error
	// KeyRules is what the configuration schema says about the type's
	// keys, by each key's path under an entry (auth.method): its
	// description, which starts with the type's name, and its allowed
	// values, pattern or required keys. A key two types take is described
	// by both.
	KeyRules func() map[string]map[string]any
}

// secretStoreTypes are the types registered, by name.
var secretStoreTypes = map[string]*SecretStoreType{}

// secretCommonKeys are the keys of an entry that every type takes.
var secretCommonKeys = []string{"name", "type", "cache_ttl", "max_stale", "timeout"}

// RegisterSecretStoreType adds a type; its file's init calls it.
func RegisterSecretStoreType(t *SecretStoreType) {
	if t.Name == "" || t.New == nil || secretStoreTypes[t.Name] != nil {
		panic("fetch: a secret store type without a name or a constructor, or registered twice: " + t.Name)
	}
	secretStoreTypes[t.Name] = t
}

// SecretStoreTypeNames are the values of secret_stores[].type, in order.
func SecretStoreTypeNames() []string {
	names := model.SortedKeys(secretStoreTypes)
	return names
}

// SecretStoreKeyRules is what the configuration schema says of the keys of
// the registered types (SecretStoreType.KeyRules), by each key's path under
// an entry. The descriptions of a key that several types take are joined,
// in the order of the types' names.
func SecretStoreKeyRules() map[string]map[string]any {
	rules := map[string]map[string]any{}
	for _, name := range SecretStoreTypeNames() {
		t := secretStoreTypes[name]
		if t.KeyRules == nil {
			continue
		}
		for key, rule := range t.KeyRules() {
			had, shared := rules[key]
			if !shared {
				rules[key] = rule
				continue
			}
			first, _ := had["description"].(string)
			second, _ := rule["description"].(string)
			had["description"] = strings.TrimSpace(first + " " + second)
		}
	}
	return rules
}

// secretEntryKeys are those of them that e sets.
func secretEntryKeys(e *model.SecretStore) []string {
	var set []string
	v := reflect.ValueOf(e).Elem()
	t := v.Type()
	for i := range t.NumField() {
		key, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		if key != "" && key != "-" && !slices.Contains(secretCommonKeys, key) && !v.Field(i).IsZero() {
			set = append(set, key)
		}
	}
	return set
}

// secretStore is an entry of secret_stores in force: its backend, the
// secrets it has read, and what it has counted.
type secretStore struct {
	entry    model.SecretStore
	backend  SecretBackend
	cacheTTL time.Duration
	maxStale time.Duration
	timeout  time.Duration

	mu   sync.Mutex
	kept map[string]*secretKept
	// sweepAt is how many are kept at the next sweep, never fewer than
	// secretsKept, and sweepAtBytes how many bytes they take then, never
	// fewer than secretBytesKept.
	sweepAt      int
	sweepAtBytes int64
	// bytes is about how much memory the secrets kept take.
	bytes atomic.Int64

	// slow says the store let the last request that told outlast
	// secretPatience: a read with a secret it may use does not wait for it.
	slow atomic.Bool

	requests, failures, stale atomic.Uint64
	since                     time.Time
}

// secretKept is one secret of a store: the document last read and when,
// the failure of the last request for it and when, and the request for it
// being made, nil for none. mu is held to read and change these, never while
// the store is asked.
type secretKept struct {
	mu       sync.Mutex
	document SecretDocument
	read     time.Time
	err      error
	failed   time.Time
	call     *secretCall
	// size is what the document counts in its store's bytes, and dropped
	// says a sweep took the secret out of the store: a read that found it
	// before may still ask for it, and what that gives is not the store's.
	size    int64
	dropped bool
}

// secretCall is a request for a secret, shared by the reads that wait for
// it. Its document and err are set before done is closed.
type secretCall struct {
	done     chan struct{}
	document SecretDocument
	err      error
}

// secretStoresInForce are the stores of the configuration in force, by
// name.
var secretStoresInForce atomic.Pointer[map[string]*secretStore]

// secretStoresBeside are stores that no store in force has the name of: those
// of a configuration about to be put in force (PrepareSecretStores), and those
// the last one took away. A trip reads its credentials with the configuration
// it began with, which for a moment around a reload is not the one whose
// stores are in force: a scrape of a new collector would find its store
// missing, and one that began before the reload its store gone. They are
// neither counted nor shown.
type secretStoresBeside struct{ coming, gone map[string]*secretStore }

var (
	secretStoresNear atomic.Pointer[secretStoresBeside]
	// secretStoresMu is held to change either; reads take neither.
	secretStoresMu sync.Mutex
)

// secretStoreNamed is the store of the configuration in force named name, or
// the one beside them, nil for none.
func secretStoreNamed(name string) *secretStore {
	// What moves from one to the other is in both for a moment
	// (FollowSecretStores), so it is found in the one read last.
	for range 2 {
		if stores := secretStoresInForce.Load(); stores != nil && (*stores)[name] != nil {
			return (*stores)[name]
		}
		if near := secretStoresNear.Load(); near != nil {
			if s := cmp.Or(near.coming[name], near.gone[name]); s != nil {
				return s
			}
		}
	}
	return nil
}

// secretNow is the clock of the stores' caches; a test sets it.
var secretNow = hook.New(time.Now)

// secretPatience is how long a read that has a kept secret it may use waits
// for the store before it uses that one.
var secretPatience = hook.New(secretDefaultPatience)

// readSecret is the credential a reference names, read from its store or
// from what the store answered within cache_ttl.
func readSecret(value string) (string, error) {
	ref, err := parseSecretRef(value)
	if err != nil {
		return "", err
	}
	written := strings.TrimSpace(value)
	store := secretStoreNamed(ref.Store)
	if store == nil {
		return "", fmt.Errorf("%s names the secret store %q, and secret_stores has none of that name", written, ref.Store)
	}
	document, err := store.document(ref)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", secretShown(ref), err)
	}
	secret, err := document.value(ref, secretShown(ref))
	if err != nil {
		return "", err
	}
	return secret, nil
}

// secretShown is a reference as a failure names it: without its field's
// value, which it never had, and whole, since nothing of it is secret.
func secretShown(ref SecretReference) string {
	shown := SecretReferencePrefix + ref.Store + "/" + ref.Path
	if ref.Version != "" {
		shown += "?version=" + ref.Version
	}
	if ref.Stage != "" {
		shown += "?stage=" + ref.Stage
	}
	return shown
}

// document is the secret of ref: the one kept while it is fresh, and
// otherwise the store's answer, or, when the store fails or does not answer
// within secretPatience, the one kept for as long as max_stale lets it be
// used. The reads that come while the store is asked share one request.
func (s *secretStore) document(ref SecretReference) (SecretDocument, error) {
	key := ref.Path + "\x00" + ref.Version + "\x00" + ref.Stage
	s.mu.Lock()
	kept := s.kept[key]
	if kept == nil {
		if len(s.kept) >= max(s.sweepAt, secretsKept) || s.bytes.Load() >= max(s.sweepAtBytes, secretBytesKept) {
			s.sweepLocked()
		}
		kept = &secretKept{}
		s.kept[key] = kept
	}
	s.mu.Unlock()

	kept.mu.Lock()
	now := secretNow.Get()()
	document := kept.document
	if !kept.read.IsZero() && now.Sub(kept.read) < s.cacheTTL {
		kept.mu.Unlock()
		return document, nil
	}
	usable := s.usable(kept, now)
	call := kept.call
	if call == nil {
		if err := kept.err; err != nil && now.Sub(kept.failed) < secretRetryAfter {
			kept.mu.Unlock()
			return s.staleOr(document, usable, err)
		}
		call = s.ask(kept, ref)
	}
	kept.mu.Unlock()

	if !usable {
		<-call.done
		return call.document, call.err
	}
	if !s.slow.Load() {
		waited := time.NewTimer(secretPatience.Get())
		defer waited.Stop()
		select {
		case <-call.done:
		case <-waited.C:
			s.slow.Store(true)
		}
	}
	select {
	case <-call.done:
		if call.err == nil {
			return call.document, nil
		}
	default:
	}
	return s.staleOr(document, true, nil)
}

// sweepLocked drops the secrets that no read would use, of references that a
// reload took away: past cache_ttl and max_stale, not being asked for, and
// not failed lately. The next sweep is at twice what is left, so the cost of
// one is spread over as many new secrets. s.mu is held.
func (s *secretStore) sweepLocked() {
	now := secretNow.Get()()
	for key, kept := range s.kept {
		// One whose lock is taken is in use.
		if !kept.mu.TryLock() {
			continue
		}
		if kept.call == nil && !s.usable(kept, now) && now.Sub(kept.failed) >= secretRetryAfter {
			delete(s.kept, key)
			kept.dropped = true
			s.bytes.Add(-kept.size)
		}
		kept.mu.Unlock()
	}
	s.sweepAt, s.sweepAtBytes = 2*len(s.kept), 2*s.bytes.Load()
}

// usable reports whether the secret kept may stand in at now for one the
// store does not give. kept.mu is held.
func (s *secretStore) usable(kept *secretKept, now time.Time) bool {
	return !kept.read.IsZero() && now.Sub(kept.read) < s.cacheTTL+s.maxStale
}

// staleOr is a read the store did not answer: the document kept, counted as
// a stale read, when it is usable, and otherwise err.
func (s *secretStore) staleOr(document SecretDocument, usable bool, err error) (SecretDocument, error) {
	if !usable {
		return SecretDocument{}, err
	}
	s.stale.Add(1)
	return document, nil
}

// ask begins a request to the store for the secret of ref, whose kept.mu is
// held. It runs apart from the read that began it, which may not wait for
// its end, and is bounded by the store's timeout.
func (s *secretStore) ask(kept *secretKept, ref SecretReference) *secretCall {
	call := &secretCall{done: make(chan struct{})}
	kept.call = call
	// The request may outlive the read, so its clock is taken here, not by
	// the goroutine once a test has set another.
	clock, patience := secretNow.Get(), secretPatience.Get()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
		defer cancel()
		began := time.Now()
		var document SecretDocument
		err := PanicToError(func() (err error) {
			document, err = s.backend.Read(ctx, ref)
			return err
		})
		s.finish(kept, call, ref, document, err, clock(), time.Since(began) >= patience)
	}()
	return call
}

// finish keeps what a request for the secret of ref gave at now, and hands it
// to the reads waiting. slow says it took longer than secretPatience: a store
// that failed so is not waited for at the next request either, and one that
// answered, or failed at once, is.
func (s *secretStore) finish(kept *secretKept, call *secretCall, ref SecretReference, document SecretDocument, err error, now time.Time, slow bool) {
	kept.mu.Lock()
	defer kept.mu.Unlock()
	s.requests.Add(1)
	s.slow.Store(err != nil && slow)
	first := kept.err == nil
	if err == nil {
		if !first {
			slog.Default().Info("a secret store answers again", "store", s.entry.Name, "secret", secretShown(ref))
		}
		kept.document, kept.read, kept.err = document, now, nil
		if !kept.dropped {
			size := document.size()
			s.bytes.Add(size - kept.size)
			kept.size = size
		}
	} else {
		s.failures.Add(1)
		kept.err, kept.failed = err, now
		if first && s.usable(kept, now) {
			slog.Default().Warn("a secret store could not be read; the secret read before is used until it is max_stale past its cache_ttl", "store", s.entry.Name, "secret", secretShown(ref), "read", kept.read.UTC().Format(time.RFC3339), "error", err.Error())
		}
	}
	call.document, call.err = document, err
	kept.call = nil
	close(call.done)
}

// secrets is how many secrets the store keeps that a read would use: read,
// and within cache_ttl and max_stale of it.
func (s *secretStore) secrets() int {
	now := secretNow.Get()()
	s.mu.Lock()
	kept := make([]*secretKept, 0, len(s.kept))
	for _, k := range s.kept {
		kept = append(kept, k)
	}
	s.mu.Unlock()
	n := 0
	for _, k := range kept {
		k.mu.Lock()
		if s.usable(k, now) {
			n++
		}
		k.mu.Unlock()
	}
	return n
}

// ValidateSecretStores checks secret_stores: each entry a name of its own
// that a reference can write, a type, the keys its type needs and none of
// another's, and durations that bound something. Every mistake is reported.
func ValidateSecretStores(entries []model.SecretStore) error {
	var errs []error
	names := map[string]bool{}
	for i := range entries {
		e := &entries[i]
		at := fmt.Sprintf("secret_stores entry %q", e.Name)
		switch {
		case e.Name == "":
			at = fmt.Sprintf("secret_stores entry %d", i+1)
			errs = append(errs, fmt.Errorf("%s has no name; name it, as a reference names it: %sname/path#field", at, SecretReferencePrefix))
		case !secretStoreNamePattern.MatchString(e.Name):
			errs = append(errs, fmt.Errorf("%s has an invalid name: letters, digits, hyphens and underscores, starting with a letter or a digit", at))
		case names[e.Name]:
			errs = append(errs, fmt.Errorf("%s is named twice; each entry's name must be unique", at))
		}
		names[e.Name] = true
		if err := checkSecretStore(e); err != nil {
			errs = append(errs, fmt.Errorf("%s %w", at, err))
		}
	}
	return model.JoinProblems(errs...)
}

// checkSecretStore holds an entry to what every type is held to, and to
// its type: the type is one this build knows, the entry sets no key of
// another type, and the type's own rules take it.
func checkSecretStore(e *model.SecretStore) error {
	switch {
	case e.CacheTTL != nil && *e.CacheTTL < 0:
		return fmt.Errorf("has a cache_ttl of %s; it is how long a secret read is used before the store is asked again, 0 to ask at every read", time.Duration(*e.CacheTTL))
	case e.MaxStale != nil && *e.MaxStale < 0:
		return fmt.Errorf("has a max_stale of %s; it is how long past cache_ttl a secret is used while the store cannot be asked, 0 for never", time.Duration(*e.MaxStale))
	case e.Timeout < 0 || time.Duration(e.Timeout) > secretMaxTimeout:
		return fmt.Errorf("has a timeout of %s; it bounds one request to the store, at most %s, 5s when left out", time.Duration(e.Timeout), secretMaxTimeout)
	case e.Type == "":
		return fmt.Errorf("has no type; want %s", model.Choices(SecretStoreTypeNames()))
	}
	t := secretStoreTypes[e.Type]
	if t == nil {
		return fmt.Errorf("has the type %q; want %s, in lower case", e.Type, model.Choices(SecretStoreTypeNames()))
	}
	for _, key := range secretEntryKeys(e) {
		if !slices.Contains(t.Keys, key) {
			return fmt.Errorf("sets %s, which a store of type %s does not take", key, e.Type)
		}
	}
	if t.Check == nil {
		return nil
	}
	return t.Check(e)
}

// checkSecretStoreURL holds a store's address or endpoint to an http or
// https URL of a host, without credentials, query or fragment.
func checkSecretStoreURL(key, value string) error {
	if value == "" {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("has the %s %q; want an http or https URL of the server, such as https://vault.example.com:8200, without credentials or a query", key, value)
	}
	return nil
}

// newSecretStore makes the store of a checked entry.
func newSecretStore(e model.SecretStore) (*secretStore, error) {
	s := &secretStore{entry: e, cacheTTL: secretDefaultCacheTTL, maxStale: secretDefaultMaxStale, timeout: secretDefaultTimeout, kept: map[string]*secretKept{}}
	if e.CacheTTL != nil {
		s.cacheTTL = time.Duration(*e.CacheTTL)
	}
	if e.MaxStale != nil {
		s.maxStale = time.Duration(*e.MaxStale)
	}
	if e.Timeout > 0 {
		s.timeout = time.Duration(e.Timeout)
	}
	t := secretStoreTypes[e.Type]
	if t == nil {
		return s, fmt.Errorf("secret_stores has no type %q in this build", e.Type)
	}
	var err error
	s.backend, err = t.New(e, s.timeout)
	if err == nil && s.backend == nil {
		err = fmt.Errorf("the %s secret store made no store of its entry", e.Type)
	}
	return s, err
}

// madeSecretStore is newSecretStore of a checked entry, which has no error to
// give: a read from a store that could not be made says what is wrong with it.
func madeSecretStore(e model.SecretStore) *secretStore {
	s, err := newSecretStore(e)
	if err != nil {
		s.backend = failedBackend{err: err}
	}
	return s
}

// PrepareSecretStores makes the stores that entries, of a configuration a
// reload is about to put in force, add to those in force, so that its first
// scrape finds them. FollowSecretStores then puts the same ones in force.
func PrepareSecretStores(entries []model.SecretStore) {
	secretStoresMu.Lock()
	defer secretStoresMu.Unlock()
	var inForce map[string]*secretStore
	if p := secretStoresInForce.Load(); p != nil {
		inForce = *p
	}
	next := secretStoresBeside{coming: map[string]*secretStore{}}
	if near := secretStoresNear.Load(); near != nil {
		next.gone = near.gone
	}
	for i := range entries {
		if inForce[entries[i].Name] == nil {
			next.coming[entries[i].Name] = madeSecretStore(entries[i])
		}
	}
	secretStoresNear.Store(&next)
}

// FollowSecretStores puts the configuration's secret_stores entries in
// force. A store that a reload left unchanged is kept, with the secrets it
// has read and its login. A store it changed starts anew and reads each
// secret again. A store's counts are kept while a store of its name is in
// force.
//
// A store it takes away is kept until the next reload for the scrapes that
// began before this one.
func FollowSecretStores(entries []model.SecretStore) {
	secretStoresMu.Lock()
	defer secretStoresMu.Unlock()
	// What a reload prepared and never put in force is dropped here.
	next := secretStoresBeside{gone: map[string]*secretStore{}}
	coming := map[string]*secretStore{}
	if near := secretStoresNear.Load(); near != nil {
		coming = near.coming
	}
	var before map[string]*secretStore
	if p := secretStoresInForce.Load(); p != nil {
		before = *p
	}
	var replaced []*secretStore
	stores := make(map[string]*secretStore, len(entries))
	for i := range entries {
		e := entries[i]
		was := before[e.Name]
		if was != nil && reflect.DeepEqual(was.entry, e) {
			stores[e.Name] = was
			continue
		}
		s := coming[e.Name]
		if s == nil || !reflect.DeepEqual(s.entry, e) {
			s = madeSecretStore(e)
		}
		switch {
		case was != nil:
			s.requests.Store(was.requests.Load())
			s.failures.Store(was.failures.Load())
			s.stale.Store(was.stale.Load())
			s.since = was.since
			replaced = append(replaced, was)
		case before != nil:
			s.since = time.Now()
		}
		stores[e.Name] = s
	}
	for name, was := range before {
		if stores[name] == nil {
			next.gone[name] = was
			replaced = append(replaced, was)
		}
	}
	// Before the stores in force change, so that no name is in neither.
	secretStoresNear.Store(&secretStoresBeside{coming: coming, gone: next.gone})
	secretStoresInForce.Store(&stores)
	secretStoresNear.Store(&next)
	for _, was := range replaced {
		if b, ok := was.backend.(secretBackendRetired); ok {
			b.retired()
		}
	}
	// The gcp stores' tokens are shared (SharedGCPTokens) while a store
	// names their key file.
	files := map[string]bool{}
	for _, e := range entries {
		if e.Type == "gcp" {
			files[e.CredentialsFile] = true
		}
	}
	ForgetSharedGCPTokens(GCPCloudPlatformScope, func(file string) bool { return files[file] })
}

// failedBackend is the backend of a store that could not be made.
type failedBackend struct{ err error }

func (b failedBackend) Read(context.Context, SecretReference) (SecretDocument, error) {
	return SecretDocument{}, b.err
}

// SecretStoreCount is what a store of secret_stores has counted: requests
// made to it for a secret, those that failed, and reads answered with a
// secret past its cache_ttl because the store could not be asked. It also
// holds when counting began, the zero time meaning since the exporter started.
type SecretStoreCount struct {
	Name                    string
	Requests, Failed, Stale uint64
	// Secrets is how many secrets the store keeps now, read and not yet
	// past the time one may be used.
	Secrets int
	// Bytes is about how much memory the secrets it holds take, those no
	// longer usable and not yet dropped included.
	Bytes int64
	Since time.Time
}

// SecretStoreCounts are the counts of the stores in force, by name.
func SecretStoreCounts() []SecretStoreCount {
	p := secretStoresInForce.Load()
	if p == nil {
		return nil
	}
	counts := make([]SecretStoreCount, 0, len(*p))
	for name, s := range *p {
		counts = append(counts, SecretStoreCount{Name: name, Requests: s.requests.Load(), Failed: s.failures.Load(), Stale: s.stale.Load(), Secrets: s.secrets(), Bytes: s.bytes.Load(), Since: s.since})
	}
	slices.SortFunc(counts, func(a, b SecretStoreCount) int { return strings.Compare(a.Name, b.Name) })
	return counts
}

// secretFileKeys are the keys that name a file the exporter opens as a
// file, not through ReadCredentialFile. They are certificates and keys,
// which the TLS and SSH libraries read; descriptors and statements, which
// are not credentials; and the file a login keeps its token in. A reference
// to a secret store in one of them is refused.
var secretFileKeys = []string{"ca_file", "cert_file", "key_file", "kubelet_ca_file", "private_key_file", "known_hosts_file", "protoset_file", "proto_files", "statement_file", "keep_file", "collector_files", "value_map_file"}

// SecretReferences checks the references to secret stores in a
// configuration or a static target file against the stores it was made
// with (SecretReferences.Check), by each store's type.
type SecretReferences map[string]string

// NewSecretReferences is the check against stores.
func NewSecretReferences(stores []model.SecretStore) SecretReferences {
	names := make(SecretReferences, len(stores))
	for i := range stores {
		names[stores[i].Name] = stores[i].Type
	}
	return names
}

// Check finds every reference to a secret store in v (a configuration, a
// static target or a part of one). It reports what is wrong with the first
// one a read would not take: one not written as a reference, one that names
// a store the configuration does not have, or one in a key whose file is
// not read as a credential. what and name describe v for the error: the
// configuration, or target and its name.
func (names SecretReferences) Check(what, name string, v any) error {
	key, written, err := names.walk(reflect.ValueOf(v), "")
	if err == nil {
		return nil
	}
	where := what
	if name != "" {
		where = fmt.Sprintf("%s %q", what, name)
	}
	if written == "" {
		return fmt.Errorf("%s: %s: %w", where, key, err)
	}
	return fmt.Errorf("%s: %s is %s, %w", where, key, written, err)
}

// The refusals of a reference that is one, which Check says after the key
// and the reference.
var (
	errSecretFileKey  = errors.New("a reference to a secret store, and the key names a file that is opened as one: a secret store holds the passwords and tokens the exporter reads at a scrape, not certificates, keys or descriptors")
	errSecretOtherKey = errors.New("a reference to a secret store, which only a key that names a credential file takes, such as password_file")
	errSecretNoField  = errors.New("which names no field; a secret of its store is fields, so write the one to read after a #, as secret://store/path#password")
)

// secretFieldKeysOf keeps, by struct type, the yaml key of each field, "-"
// for one that holds nothing a reference could be in, and "" for one whose
// keys are written beside the struct's own, as those of a request type's
// (model.RequestConfig.Own): reading a field's tag
// allocates, and a file of a thousand targets is walked target by target.
var secretFieldKeysOf sync.Map

var requestConfigType = reflect.TypeFor[model.RequestConfig]()

func secretFieldKeys(t reflect.Type) []string {
	if kept, ok := secretFieldKeysOf.Load(t); ok {
		return kept.([]string)
	}
	keys := make([]string, t.NumField())
	for i := range keys {
		field := t.Field(i)
		keys[i], _, _ = strings.Cut(field.Tag.Get("yaml"), ",")
		switch field.Type.Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Struct, reflect.Slice, reflect.Array, reflect.Map, reflect.String:
		default:
			keys[i] = "-"
		}
		if !field.IsExported() {
			keys[i] = "-"
		}
		if t == requestConfigType && field.Name == "Own" {
			keys[i] = ""
		}
	}
	secretFieldKeysOf.Store(t, keys)
	return keys
}

// joinKeyPath is the path of the key at, which is within the one at key: at
// may itself be a path, one that starts with an entry of a list, or "".
func joinKeyPath(key, at string) string {
	if key == "" || at == "" || at[0] == '[' {
		return key + at
	}
	return key + "." + at
}

// walk is Check's: where in v the first reference is that a read would not
// take, as the path of its key within v, the reference when the refusal is
// said after it, and the refusal. key is the key v is the value of.
func (names SecretReferences) walk(v reflect.Value, key string) (at, written string, err error) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return "", "", nil
		}
		return names.walk(v.Elem(), key)
	case reflect.Struct:
		for i, name := range secretFieldKeys(v.Type()) {
			if name == "-" {
				continue
			}
			// The keys of an inline struct are written beside this one's.
			if at, written, err := names.walk(v.Field(i), cmp.Or(name, key)); err != nil {
				return joinKeyPath(name, at), written, err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if at, written, err := names.walk(v.Index(i), key); err != nil {
				return joinKeyPath(fmt.Sprintf("[%d]", i), at), written, err
			}
		}
	case reflect.Map:
		if v.Len() == 0 {
			return "", "", nil
		}
		// A mapping of text, as a target's params and labels are, is read
		// as one: walking it by reflection allocates for each target.
		if texts, ok := v.Interface().(map[string]string); ok {
			for name, value := range texts {
				if IsSecretReference(value) {
					_, written, err := names.walk(reflect.ValueOf(value), key)
					if err != nil {
						return name, written, err
					}
				}
			}
			return "", "", nil
		}
		for values := v.MapRange(); values.Next(); {
			if at, written, err := names.walk(values.Value(), key); err != nil {
				return joinKeyPath(values.Key().String(), at), written, err
			}
		}
	case reflect.String:
		value := v.String()
		if !IsSecretReference(value) {
			return "", "", nil
		}
		value = strings.TrimSpace(value)
		ref, err := parseSecretRef(value)
		switch {
		case slices.Contains(secretFileKeys, key):
			return "", value, errSecretFileKey
		case !strings.HasSuffix(key, "_file") && !strings.HasSuffix(key, "_files"):
			return "", value, errSecretOtherKey
		case err != nil:
			return "", "", err
		case names[ref.Store] == "":
			return "", "", fmt.Errorf("it names the secret store %q, and secret_stores has none of that name", ref.Store)
		case ref.Field == "" && secretStoreTypes[names[ref.Store]] != nil && secretStoreTypes[names[ref.Store]].FieldRequired:
			return "", value, errSecretNoField
		}
		if err := checkReferenceOfType(names[ref.Store], ref); err != nil {
			return "", "", err
		}
	}
	return "", "", nil
}

// checkReferenceOfType holds a reference to the rules of its store's type
// (SecretStoreType.CheckReference).
func checkReferenceOfType(name string, ref SecretReference) error {
	t := secretStoreTypes[name]
	switch {
	case t == nil:
		// The entry of an unknown type is refused itself.
		return nil
	case t.CheckReference != nil:
		return t.CheckReference(ref)
	case ref.Stage != "":
		return fmt.Errorf("%s names a stage, which a store of type %s does not have; pick a version with ?version=", secretShown(ref), name)
	}
	return nil
}

// secretHTTP makes one request to a store and returns the body of its
// answer, held to secretMaxAnswer, with its status.
func secretHTTP(client *http.Client, req *http.Request) (int, []byte, error) {
	resp, err := client.Do(req) //nolint:gosec // G704: the store the configuration names, or its cloud's token endpoint
	if err != nil {
		if asURL, ok := errors.AsType[*url.Error](err); ok {
			// Without the URL, which names the secret again and may carry
			// a query.
			err = asURL.Err
		}
		return 0, nil, fmt.Errorf("asking %s: %w", req.URL.Host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, secretMaxAnswer+1))
	if err != nil {
		return 0, nil, fmt.Errorf("reading the answer of %s: %w", req.URL.Host, err)
	}
	if len(body) > secretMaxAnswer {
		return 0, nil, fmt.Errorf("the answer of %s is larger than %d bytes", req.URL.Host, secretMaxAnswer)
	}
	return resp.StatusCode, body, nil
}

// secretStoreSaid is what a store's refusal says, for a failure: the
// start of it, on one line, its other control characters, such as an escape
// sequence, and its bytes that are not UTF-8 written as ?, as a broker's text
// is (BrokerSaid), with what reads as a credential masked.
func secretStoreSaid(body []byte) string {
	text := strings.Join(strings.Fields(string(body)), " ")
	if text == "" {
		return "nothing more"
	}
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(text, "?"))
	return model.CutTo(redact.Text(text), 300, false)
}

// secretClient is the HTTP client a store is asked with. It uses the default
// transport's proxy and dialing and the TLS settings given. It follows no
// redirect to another host, since a redirect is followed with the store's
// token. timeout covers the whole of one request.
func secretClient(tlsSettings model.TLSConfig, timeout time.Duration) (*http.Client, error) {
	transport := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if shared, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = shared.Clone()
	}
	if tlsSettings != (model.TLSConfig{}) {
		cfg, err := TLSConfigOf(tlsSettings)
		if err != nil {
			return nil, fmt.Errorf("tls: %w", err)
		}
		transport.TLSClientConfig = cfg
	}
	return &http.Client{
		Transport: CountedTransport(transport),
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 || req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}, nil
}
