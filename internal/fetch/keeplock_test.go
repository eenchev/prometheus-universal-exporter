//go:build darwin || linux

package fetch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Exporters that share a keep file each keep the logins the others write to
// it, and leave no lock behind.
func TestExportersThatShareAKeepFileLoseNoLogin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "login.json")
	const exporters, logins = 4, 20
	var wg sync.WaitGroup
	for e := range exporters {
		// A store of its own: another process has another mutex.
		store := &keepFileStore{}
		wg.Go(func() {
			for i := range logins {
				if err := store.write(path, fmt.Sprintf("%d-%d", e, i), keptLogin{Token: "t"}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	file, err := readKeepFile(path)
	if err != nil || len(file.Logins) != exporters*logins {
		t.Errorf("the file holds %d logins, %v; want %d", len(file.Logins), err, exporters*logins)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("beside the keep file: %v", entries)
	}
}

// A refresh token another exporter is trading is not sent: the login waits,
// and sends the one that replaced it.
func TestALoginWaitsForAnotherExportersTurn(t *testing.T) {
	ResetRefreshTokens()
	t.Cleanup(ResetRefreshTokens)
	keep := filepath.Join(t.TempDir(), "login.json")
	key := refreshGrantKey("https://idp.example/token", "", "rt-file")
	unlock, err := lockBeside(context.Background(), keep, keepDigest(key)[:16])
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := TakeRefreshTurn(short, "https://idp.example/token", "", "rt-file", keep); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("while another exporter has the turn: %v", err)
	}
	sent := make(chan string)
	go func() {
		turn, err := TakeRefreshTurn(context.Background(), "https://idp.example/token", "", "rt-file", keep)
		if err != nil {
			sent <- err.Error()
			return
		}
		// Before the test goes on: the next one counts the logins in progress.
		turn.Release()
		sent <- turn.Token
	}()
	other := &keepFileStore{}
	if err := other.write(keep, key, keptLogin{Kept: map[string]loginValue{keptRefreshToken: {Text: "rt-other"}}}); err != nil {
		t.Fatal(err)
	}
	unlock()
	if got := <-sent; got != "rt-other" {
		t.Errorf("sent %q, want the token the other exporter was answered", got)
	}
}

// The shutdown waits for a login whose endpoint may have replaced a refresh
// token until it is written, and none begins meanwhile.
func TestTheShutdownWaitsForTheRefreshTokenToBeWritten(t *testing.T) {
	ResetRefreshTokens()
	t.Cleanup(ResetRefreshTokens)
	keep := filepath.Join(t.TempDir(), "login.json")
	turn, err := TakeRefreshTurn(context.Background(), "https://idp.example/token", "", "rt-file", keep)
	if err != nil {
		t.Fatal(err)
	}
	ended, end := context.WithCancel(context.Background())
	end()
	if left := FinishKeptLogins(ended); left != 1 {
		t.Fatalf("%d logins left when the shutdown gave up, want 1", left)
	}
	if _, err := TakeRefreshTurn(context.Background(), "https://idp.example/token", "", "rt-another", keep); !errors.Is(err, errShuttingDown) {
		t.Errorf("a login begun during the shutdown: %v", err)
	}
	left := make(chan int)
	go func() { left <- FinishKeptLogins(context.Background()) }()
	turn.Answered("rt-1")
	turn.Release()
	if n := <-left; n != 0 {
		t.Errorf("%d logins left, want none", n)
	}
	ResetRefreshTokens()
	if sent := refreshLogin(t, "rt-file", keep, ""); sent != "rt-1" {
		t.Errorf("after the restart: sent %q, want rt-1", sent)
	}
}
