package fetch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
)

// The file a login's keep_file names: what a steps login keeps
// (loginsteps.go), and the refresh tokens that replaced a file's
// (refreshtoken.go), so that both outlive a restart. It is outside the build
// tags of the types that log in, since the mail types send refresh tokens too.

// maxLoginEntries bounds the tokens kept, across collectors, beside one for
// each static target (mostLogins): a collector whose login.url is
// relative logs in to each target it is asked about, and a probe chooses the
// target.
const maxLoginEntries = 1000

// mostLogins is how many logins' tokens, and values of steps, are kept.
func mostLogins() int { return maxLoginEntries + StaticTargets() }

// loginNow is the clock a token's lifetime is read by; a test sets it.
var loginNow = hook.New(time.Now)

// loginValue is a value of a steps login: the text, and when it expires,
// zero when nothing says.
type loginValue struct {
	Text    string    `json:"value"`
	Expires time.Time `json:"expires,omitzero"`
	// Public says the value is one of login.values, which the
	// configuration writes and is no secret; every other is one a file
	// holds or a step read, and is masked in an answer shown.
	Public bool `json:"-"`
}

// keptLogin is what a keep file holds of one login: its token, when it
// expires, the values kept, and when it was written. Of a login with a
// refresh token it holds that token alone, as the value keptRefreshToken.
type keptLogin struct {
	Token   string                `json:"token,omitempty"`
	Expires time.Time             `json:"expires,omitzero"`
	Kept    map[string]loginValue `json:"kept,omitempty"`
	Written time.Time             `json:"written,omitzero"`
}

// keepFile is a keep file's content: the logins written to it, by a
// digest of their key, which names the collector, the login and its URL,
// or the endpoint and the refresh token of the operator's file (refreshGrantKey).
type keepFile struct {
	Logins map[string]keptLogin `json:"logins"`
}

// keepFiles reads and writes keep files, one at a time.
var keepFiles = &keepFileStore{}

type keepFileStore struct {
	mu sync.Mutex
}

// keepDigest is what a login's key is written as in a keep file.
func keepDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// read is what path holds of the login key; a file that is not there or
// cannot be read holds nothing, and the login is made.
func (k *keepFileStore) read(path, key string) (keptLogin, bool) {
	saved, ok, _ := k.look(path, key)
	return saved, ok
}

// look is read, which also says whether what the file holds is known: err is
// set for one that is there and cannot be read.
func (k *keepFileStore) look(path, key string) (saved keptLogin, ok bool, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	file, err := readKeepFile(path)
	if err != nil {
		if unreadable(err) {
			return keptLogin{}, false, err
		}
		return keptLogin{}, false, nil
	}
	saved, ok = file.Logins[keepDigest(key)]
	return saved, ok, nil
}

// unreadable reports whether err, of readKeepFile, is that of a file that is
// there and cannot be read, rather than of none, or of one that holds no JSON.
func unreadable(err error) bool {
	_, path := errors.AsType[*fs.PathError](err)
	return path && !errors.Is(err, fs.ErrNotExist)
}

// readKeepFile reads the keep file path.
func readKeepFile(path string) (keepFile, error) {
	var file keepFile
	raw, err := os.ReadFile(path) // #nosec G304 -- the configuration's keep_file
	if err != nil {
		return file, err
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return file, err
	}
	return file, nil
}

// write stores the login key's state in path and replaces the whole file:
// it writes a separate file beside it, readable only by the exporter's
// user, and renames it over path. Logins written to the file before are
// kept, except those whose token and kept values have all expired, which
// no login would use, and those written longest ago of more than a file may
// hold. Another exporter that shares the file writes it before or after, not
// between the reading and the renaming, so neither loses the other's login.
// While another holds the lock for longer than keepWriteWait, the file is left
// as it is and an error returned. saved is written as of its Written, now when
// that is zero.
func (k *keepFileStore) write(path, key string, saved keptLogin) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), keepWriteWait.Get())
	defer cancel()
	// Where nothing can be locked there is no error, and the file is written all
	// the same. An error says another exporter has the lock: to write now could
	// take the login it writes out of the file.
	unlock, err := lockBeside(ctx, path, "write")
	if err != nil {
		return fmt.Errorf("waiting for another exporter that writes the file, by the lock beside it: %w", err)
	}
	defer unlock()
	file, err := readKeepFile(path)
	if unreadable(err) {
		// The other logins it holds would be lost, a refresh token among
		// them that no login gives again.
		return err
	}
	if err != nil || file.Logins == nil {
		file = keepFile{Logins: map[string]keptLogin{}}
	}
	now := loginNow.Get()()
	for digest, other := range file.Logins {
		if keptExpired(other, now) {
			delete(file.Logins, digest)
		}
	}
	digest := keepDigest(key)
	if saved.Written.IsZero() {
		saved.Written = now
	}
	file.Logins[digest] = saved
	DropOldest(file.Logins, mostLogins(), func(l keptLogin) time.Time { return l.Written }, func(other string, _ keptLogin) bool { return other != digest })
	raw, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomically(path, raw)
}

// keptExpired reports whether nothing of a login a keep file holds would
// be used at now: its token has expired, or it has none, and so has every
// value kept. A token or a value that says no expiry is used.
func keptExpired(saved keptLogin, now time.Time) bool {
	if saved.Token != "" && (saved.Expires.IsZero() || now.Before(saved.Expires)) {
		return false
	}
	for _, value := range saved.Kept {
		if value.Expires.IsZero() || now.Before(value.Expires) {
			return false
		}
	}
	return true
}

// writeFileAtomically replaces path with raw, written beside it first.
func writeFileAtomically(path string, raw []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(raw); err != nil {
		_ = temp.Close()
		return err
	}
	// On the disk before it replaces the file: a machine that loses its power
	// would otherwise be left with an empty one.
	if err := errors.Join(temp.Sync(), temp.Close()); err != nil {
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return err
	}
	// The new name is on the disk too once its directory is. The file is in
	// place whatever comes of that, and some file systems sync no directory.
	if dir, err := os.Open(filepath.Dir(path)); err == nil { // #nosec G304 -- the directory of the configuration's keep_file
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

// CheckKeepFile checks a login's keep_file, the key where, when the
// configuration loads. refreshTokenFile is the login's refresh_token_file, ""
// without one.
func CheckKeepFile(where, path, refreshTokenFile string) error {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) {
		return fmt.Errorf("%s %q is not an absolute path; name the file the token and the values kept are written to", where, path)
	}
	if refreshTokenFile != "" && filepath.Clean(path) == filepath.Clean(refreshTokenFile) {
		return fmt.Errorf("%s is the refresh_token_file; name another file, since the exporter writes this one and you write that one", where)
	}
	return nil
}

// RefreshTokenLost is what a refresh token not written to a keep file costs
// (KeepFileWarnings).
const RefreshTokenLost = "a refresh token the endpoint answers would not be written, and a restart would send the one of refresh_token_file again"

// KeepFileWarnings says, for --dry-run, what of the keep file path a login
// would fail to write now: a directory that is not there, or is no
// directory. where names the key, and lost what a restart then loses.
func KeepFileWarnings(where, path, lost string) []string {
	if path == "" {
		return nil
	}
	dir := filepath.Dir(path)
	info, err := os.Stat(dir)
	switch {
	case err != nil:
		return []string{fmt.Sprintf("%s %s: its directory %s: %v; %s", where, path, dir, err, lost)}
	case !info.IsDir():
		return []string{fmt.Sprintf("%s %s: %s is no directory", where, path, dir)}
	}
	return nil
}
