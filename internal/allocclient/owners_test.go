package allocclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// Owners asks the allocator's owners endpoint for one collector, with the
// token, and reads its answer; an answer other than 200 is an error that
// quotes what the allocator said.
func TestOwnersAsksTheAllocatorForACollectorsStaticTargets(t *testing.T) {
	var asked, auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked, auth = r.URL.Path+"?"+r.URL.RawQuery, r.Header.Get("Authorization")
		if r.URL.Query().Get("collector") == "gone" {
			http.Error(w, "not settled", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(allocapi.Owners{Collector: "rooms", Targets: []allocapi.OwnedTarget{{Name: "sofia", Member: "exporter-2", Address: "10.0.0.2:9115"}}})
	}))
	t.Cleanup(server.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t, newFakeAllocator(t), t.TempDir(), func(o *Options) { o.URL, o.TokenFile = server.URL, token })
	owners, err := c.Owners(context.Background(), "rooms")
	if err != nil {
		t.Fatal(err)
	}
	if asked != allocapi.OwnersPath+"?collector=rooms" || auth != "Bearer tok" {
		t.Errorf("asked %q with %q", asked, auth)
	}
	if len(owners.Targets) != 1 || owners.Targets[0] != (allocapi.OwnedTarget{Name: "sofia", Member: "exporter-2", Address: "10.0.0.2:9115"}) {
		t.Errorf("the owners are %+v", owners)
	}
	if _, err := c.Owners(context.Background(), "gone"); err == nil || !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "not settled") {
		t.Errorf("a 503 gave %v", err)
	}
}
