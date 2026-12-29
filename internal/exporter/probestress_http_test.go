//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// stressedConfig is one of the two configurations TestProbesUnderReloads
// reloads between: every request asks for the version's own path, and every
// metric carries the version as a label.
func stressedConfig(version int) string {
	collector := func(name, cache string) string {
		return fmt.Sprintf(`  - name: %s
    request:
      type: http
      path: /v%d/{{param_id}}
      forward_authorization: true
      forward_headers: [X-Tenant]
%s    decoder: {type: json}
    transform: {type: jq}
    metrics:
      - name: seen
        expression: .seen
        labels: [{name: version, value: "%d"}]
`, name, version, cache, version)
	}
	return "collectors:\n" + collector("shared", "") + collector("cached", "    cache: {ttl: 15ms, stale_if_error: 30ms, revalidate: true}\n")
}

// Probes that share trips, are answered from the cache, give up at any moment
// and read a configuration that is being reloaded all the while each get the
// answer to their own question: of their own parameter, credential and
// forwarded header, asked and rendered by one configuration, and never by one
// that was replaced before the probe arrived. Once they are done, no trip,
// place or request to the target is left.
func TestProbesUnderReloads(t *testing.T) {
	testutil.CaptureLogs(t)
	var atTarget, requests atomic.Int64
	target := testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		atTarget.Add(1)
		defer atTarget.Add(-1)
		var version, id int
		if _, err := fmt.Sscanf(r.URL.Path, "/v%d/%d", &version, &id); err != nil {
			t.Errorf("the target was asked for %s", r.URL.Path)
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(time.Duration(rand.IntN(4)) * time.Millisecond):
		}
		if id == 3 {
			http.Error(w, "refused", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"seen": %d%d%s%s}`, version, id, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), r.Header.Get("X-Tenant"))
	}))
	t.Cleanup(target.Close)

	file := filepath.Join(t.TempDir(), "config.yaml")
	write := func(version int) {
		if err := os.WriteFile(file, []byte(stressedConfig(version)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(1)
	cfg, err := config.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	manager := config.NewManager(cfg, file, testutil.QuietLogger(t))
	server := NewServer(manager, "python3", testutil.QuietLogger(t))
	handler := server.Handler()

	// Reload n puts version 1+n%2 in force. begun and inForce are the last
	// one begun and the last one finished.
	var begun, inForce atomic.Int64
	var answered, gaveUp, failed atomic.Int64
	stop := make(chan struct{})
	var probers sync.WaitGroup
	for range 24 {
		probers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				collector := []string{"shared", "cached"}[rand.IntN(2)]
				id, credential, tenant := rand.IntN(4), 1+rand.IntN(2), 1+rand.IntN(2)
				ctx, cancel := context.WithCancel(t.Context())
				leaves := rand.IntN(3) == 0
				if leaves {
					ctx, cancel = context.WithTimeout(t.Context(), time.Duration(rand.IntN(3000))*time.Microsecond)
				}
				request := httptest.NewRequest(http.MethodGet, probePath(collector, target.URL, fmt.Sprintf("&param_id=%d", id)), nil).WithContext(ctx)
				request.Header.Set("Authorization", fmt.Sprintf("Bearer %d", credential))
				request.Header.Set("X-Tenant", strconv.Itoa(tenant))
				recorder := httptest.NewRecorder()
				before := inForce.Load()
				handler.ServeHTTP(recorder, request)
				after := begun.Load()
				left := ctx.Err() != nil
				cancel()
				body := recorder.Body.String()
				switch {
				case strings.Contains(body, "\nseen{"):
					right := false
					for reload := before; reload <= after && reload <= before+1; reload++ {
						version := 1 + reload%2
						right = right || strings.Contains(body, fmt.Sprintf("seen{version=\"%d\"} %d%d%d%d\n", version, version, id, credential, tenant))
					}
					if recorder.Code != http.StatusOK || id == 3 || !right {
						t.Errorf("%s of id %d, credential %d and tenant %d, between reloads %d and %d, was answered %d:\n%s", collector, id, credential, tenant, before, after, recorder.Code, body)
						return
					}
					answered.Add(1)
				case left:
					gaveUp.Add(1)
				case id == 3 && recorder.Code == http.StatusBadGateway:
					failed.Add(1)
				default:
					t.Errorf("%s of id %d, whose client stayed, was answered %d:\n%s", collector, id, recorder.Code, body)
					return
				}
			}
		})
	}
	for reload := range int64(80) {
		write(int(1 + (reload+1)%2))
		begun.Store(reload + 1)
		if err := manager.Reload(config.ReloadTriggerHTTP); err != nil {
			t.Error(err)
			break
		}
		inForce.Store(reload + 1)
		time.Sleep(time.Duration(rand.IntN(8)) * time.Millisecond)
	}
	close(stop)
	probers.Wait()
	if answered.Load() == 0 || gaveUp.Load() == 0 || failed.Load() == 0 {
		t.Fatalf("%d probes were answered, %d gave up and %d failed, want some of each", answered.Load(), gaveUp.Load(), failed.Load())
	}
	t.Logf("%d probes were answered, %d gave up and %d failed, on %d requests", answered.Load(), gaveUp.Load(), failed.Load(), requests.Load())
	testutil.WaitFor(t, "every trip to end", func() bool {
		server.flights.mu.Lock()
		flights := len(server.flights.flights)
		server.flights.mu.Unlock()
		trips, _ := server.trips.totals()
		return flights == 0 && trips == 0 && server.trips.waitingCount() == 0 && atTarget.Load() == 0
	})
}
