package fetch

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

const reloadedSecret = "secret/data/db#password"

func readsFrom(t *testing.T, store string, want bool) {
	t.Helper()
	if got, err := ReadCredentialFile("secret://" + store + "/" + reloadedSecret); want != (err == nil && got == "s3cret") {
		t.Errorf("the store %s: %q, %v; want it read: %t", store, got, err, want)
	}
}

// A scrape reads its credentials with the configuration it began with, also
// around a reload: a store the reload adds is there once it is prepared,
// before it is in force, and one it takes away is there until the next
// reload. Neither is counted while it is not in force.
func TestAStoreIsReadAroundTheReloadThatAddsOrRemovesIt(t *testing.T) {
	vault := startVault(t)
	named := func(name string) []model.SecretStore {
		return []model.SecretStore{kubernetesVault(t, vault, func(e *model.SecretStore) { e.Name = name })}
	}
	old, renamed := named("old"), named("new")
	storesInForce(t, old...)
	readsFrom(t, "new", false)

	PrepareSecretStores(renamed)
	readsFrom(t, "old", true)
	readsFrom(t, "new", true)
	if counts := SecretStoreCounts(); len(counts) != 1 || counts[0].Name != "old" {
		t.Errorf("a store that is only prepared is counted: %+v", counts)
	}
	logins, _ := vault.counts()

	FollowSecretStores(renamed)
	readsFrom(t, "new", true)
	readsFrom(t, "old", true)
	if after, _ := vault.counts(); after != logins {
		t.Errorf("the reload logged in %d times more, though the store it prepared had", after-logins)
	}
	if counts := SecretStoreCounts(); len(counts) != 1 || counts[0].Name != "new" {
		t.Errorf("a store that was taken away is counted: %+v", counts)
	}

	FollowSecretStores(renamed)
	readsFrom(t, "new", true)
	readsFrom(t, "old", false)

	// What was prepared and never put in force does not stay.
	PrepareSecretStores(old)
	FollowSecretStores(renamed)
	readsFrom(t, "old", false)
}

// A store that a reload takes away or changes leaves no connection open to
// its server.
func TestAStoreAReloadReplacesClosesItsConnections(t *testing.T) {
	vault := startVault(t)
	var mu sync.Mutex
	open := map[net.Conn]bool{}
	counted := httptest.NewUnstartedServer(vault.Config.Handler)
	counted.Config.ConnState = func(c net.Conn, state http.ConnState) {
		mu.Lock()
		defer mu.Unlock()
		if state == http.StateClosed {
			delete(open, c)
		} else {
			open[c] = true
		}
	}
	counted.Start()
	t.Cleanup(counted.Close)
	count := func(want int) {
		t.Helper()
		got := -1
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			mu.Lock()
			got = len(open)
			mu.Unlock()
			if got == want {
				return
			}
		}
		t.Errorf("%d connections to the store's server are open, want %d", got, want)
	}
	entry := kubernetesVault(t, vault, func(e *model.SecretStore) { e.Address = counted.URL })
	storesInForce(t, entry)
	readsFrom(t, entry.Name, true)
	count(1)
	for _, ttl := range []model.Duration{model.Duration(time.Minute), model.Duration(2 * time.Minute), model.Duration(3 * time.Minute)} {
		entry.CacheTTL = &ttl
		FollowSecretStores([]model.SecretStore{entry})
		readsFrom(t, entry.Name, true)
		count(1)
	}
	FollowSecretStores(nil)
	count(0)
}
