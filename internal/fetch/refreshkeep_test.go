package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// refreshLogin makes one login with the refresh token file, whose endpoint
// answers next in its place, and says which token it sent.
func refreshLogin(t *testing.T, file, keep, next string) string {
	t.Helper()
	turn, err := TakeRefreshTurn(context.Background(), "https://idp.example/token", "", file, keep)
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release()
	turn.Answered(next)
	return turn.Token
}

// A refresh token the endpoint answered in place of the file's outlives a
// restart in the keep file, readable by the exporter's user alone, until the
// operator's file holds another.
func TestAKeepFileHoldsTheRefreshTokenThatReplacedTheFiles(t *testing.T) {
	ResetRefreshTokens()
	t.Cleanup(ResetRefreshTokens)
	keep := filepath.Join(t.TempDir(), "login.json")
	sent := []string{refreshLogin(t, "rt-file", keep, "rt-1"), refreshLogin(t, "rt-file", keep, "")}
	info, err := os.Stat(keep)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the keep file: %v, %v", info, err)
	}
	raw, _ := os.ReadFile(keep)
	if !strings.Contains(string(raw), `"value": "rt-1"`) || strings.Contains(string(raw), "rt-file") || strings.Contains(string(raw), "idp.example") {
		t.Fatalf("the keep file holds:\n%s", raw)
	}
	ResetRefreshTokens()
	sent = append(sent, refreshLogin(t, "rt-file", keep, "rt-2"), refreshLogin(t, "rt-new", keep, "rt-3"))
	ResetRefreshTokens()
	sent = append(sent, refreshLogin(t, "rt-new", keep, ""), refreshLogin(t, "rt-file", keep, ""))
	if want := []string{"rt-file", "rt-1", "rt-1", "rt-new", "rt-3", "rt-2"}; !slices.Equal(sent, want) {
		t.Errorf("sent %v, want %v", sent, want)
	}
}

// Another exporter that writes the keep file is followed; a token a login
// without keep_file was answered is newer than the one the file held, and is
// written to it; and a file that could not be written is written at the next
// login.
func TestAKeepFileIsSharedAndCaughtUp(t *testing.T) {
	ResetRefreshTokens()
	t.Cleanup(ResetRefreshTokens)
	keep := filepath.Join(t.TempDir(), "login.json")
	refreshLogin(t, "rt-file", keep, "rt-1")
	key := refreshGrantKey("https://idp.example/token", "", "rt-file")
	if err := keepFiles.write(keep, key, keptLogin{Kept: map[string]loginValue{keptRefreshToken: {Text: "rt-other"}}}); err != nil {
		t.Fatal(err)
	}
	if sent := refreshLogin(t, "rt-file", keep, ""); sent != "rt-other" {
		t.Errorf("sent %q, want the token another exporter wrote", sent)
	}

	held := func() string {
		saved, _ := keepFiles.read(keep, key)
		return saved.Kept[keptRefreshToken].Text
	}
	ResetRefreshTokens()
	refreshLogin(t, "rt-file", "", "rt-newer")
	if sent := refreshLogin(t, "rt-file", keep, ""); sent != "rt-newer" || held() != "rt-newer" {
		t.Errorf("sent %q, the file holds %q; want the newer token in both", sent, held())
	}
	// A login without keep_file that rotates it again writes it too.
	if refreshLogin(t, "rt-file", "", "rt-newest"); held() != "rt-newest" {
		t.Errorf("the file holds %q, want rt-newest", held())
	}

	previous := refreshKeepWarning.Get()
	warned := 0
	refreshKeepWarning.Set(func(string, error) { warned++ })
	t.Cleanup(func() { refreshKeepWarning.Set(previous) })
	directory := filepath.Join(t.TempDir(), "later")
	keep = filepath.Join(directory, "login.json")
	refreshLogin(t, "rt-late", keep, "rt-5")
	if warned != 1 {
		t.Fatalf("warned %d times of a file it cannot write, want 1", warned)
	}
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	key = refreshGrantKey("https://idp.example/token", "", "rt-late")
	if sent := refreshLogin(t, "rt-late", keep, ""); sent != "rt-5" || held() != "rt-5" || warned != 1 {
		t.Errorf("sent %q, the file holds %q, warned %d times; want rt-5 written at the next login", sent, held(), warned)
	}
}

// Of two keep files that were written one after the other, with a stop in
// between, the newer one's token is sent whichever login runs first, and the
// older is not written over it.
func TestTheNewerOfTwoKeepFilesIsSent(t *testing.T) {
	ResetRefreshTokens()
	t.Cleanup(ResetRefreshTokens)
	previous := loginNow.Get()
	t.Cleanup(func() { loginNow.Set(previous) })
	now := time.Now()
	loginNow.Set(func() time.Time { now = now.Add(time.Second); return now })
	older, newer := filepath.Join(t.TempDir(), "a.json"), filepath.Join(t.TempDir(), "b.json")
	refreshLogin(t, "rt-file", older, "rt-1")
	refreshLogin(t, "rt-file", newer, "")
	// The exporter starts again, and stops before the login of the older file.
	ResetRefreshTokens()
	refreshLogin(t, "rt-file", newer, "rt-2")
	ResetRefreshTokens()
	refreshLogin(t, "rt-file", older, "")
	if sent := refreshLogin(t, "rt-file", newer, ""); sent != "rt-2" {
		t.Errorf("sent %q, want the token answered last, rt-2", sent)
	}
	if sent := refreshLogin(t, "rt-file", older, ""); sent != "rt-2" {
		t.Errorf("sent %q for the login of the older file, want rt-2", sent)
	}
	key := refreshGrantKey("https://idp.example/token", "", "rt-file")
	for _, path := range []string{older, newer} {
		if saved, _ := keepFiles.read(path, key); saved.Kept[keptRefreshToken].Text != "rt-2" {
			t.Errorf("%s holds %q, want rt-2", filepath.Base(path), saved.Kept[keptRefreshToken].Text)
		}
	}
}

// A keep file that could not be read or written while the endpoint replaced a
// token does not bring the one before it back once it can be.
func TestAKeepFileReadAgainBringsNoOldTokenBack(t *testing.T) {
	ResetRefreshTokens()
	t.Cleanup(ResetRefreshTokens)
	previous := refreshKeepWarning.Get()
	refreshKeepWarning.Set(func(string, error) {})
	t.Cleanup(func() { refreshKeepWarning.Set(previous) })
	keep := filepath.Join(t.TempDir(), "login.json")
	refreshLogin(t, "rt-file", keep, "rt-1")
	raw, err := os.ReadFile(keep)
	if err != nil {
		t.Fatal(err)
	}
	// A directory in its place is there and cannot be read, whoever reads it.
	if err := errors.Join(os.Remove(keep), os.Mkdir(keep, 0o700)); err != nil {
		t.Fatal(err)
	}
	refreshLogin(t, "rt-file", keep, "rt-2")
	if err := errors.Join(os.Remove(keep), os.WriteFile(keep, raw, 0o600)); err != nil {
		t.Fatal(err)
	}
	if sent := refreshLogin(t, "rt-file", keep, ""); sent != "rt-2" {
		t.Errorf("sent %q, want rt-2, which replaced it", sent)
	}
}

// Past the most logins a keep file may hold, the one written longest ago goes.
func TestAKeepFileDropsTheLoginWrittenLongestAgo(t *testing.T) {
	previous := loginNow.Get()
	t.Cleanup(func() { loginNow.Set(previous) })
	path := filepath.Join(t.TempDir(), "login.json")
	now := time.Now()
	loginNow.Set(func() time.Time { return now })
	file := keepFile{Logins: map[string]keptLogin{}}
	for i := range mostLogins() {
		file.Logins[keepDigest(strings.Repeat("x", i+1))] = keptLogin{Token: "t", Written: now.Add(time.Duration(i-mostLogins()) * time.Minute)}
	}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomically(path, raw); err != nil {
		t.Fatal(err)
	}
	if err := keepFiles.write(path, "new", keptLogin{Token: "n"}); err != nil {
		t.Fatal(err)
	}
	_, oldest := keepFiles.read(path, "x")
	_, second := keepFiles.read(path, "xx")
	_, added := keepFiles.read(path, "new")
	if oldest || !second || !added {
		t.Errorf("the oldest is kept: %v, the second: %v, the new one: %v; want only the oldest gone", oldest, second, added)
	}
}

// A keep file that is there and cannot be read is not replaced: the tokens of
// the other logins in it would be lost. One that holds no JSON is.
func TestAKeepFileThatCannotBeReadIsNotReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "login.json")
	// A directory is there and cannot be read as a file, whoever reads it.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := keepFiles.write(path, "key", keptLogin{Token: "t"}); err == nil || !strings.Contains(err.Error(), "read") {
		t.Errorf("a keep file that cannot be read: %v", err)
	}
	path = filepath.Join(t.TempDir(), "login.json")
	if err := os.WriteFile(path, []byte("{cut"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := keepFiles.write(path, "key", keptLogin{Token: "t"}); err != nil {
		t.Errorf("a keep file that is no JSON: %v", err)
	}
}
