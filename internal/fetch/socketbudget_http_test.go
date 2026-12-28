//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// An http request that ran out of time while its dial waited for a socket
// says so, on a pool that keeps connections and on one that keeps none, and
// its dial waits no longer.
func TestAnHTTPRequestSaysThatItWaitedForASocket(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/hold" {
			arrived <- struct{}{}
			<-release
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	defer boundSockets(t, 1)()
	for name, newConnection := range map[string]bool{"kept": false, "new": true} {
		c := &model.Collector{Name: "sockets_" + name, Request: model.RequestConfig{Type: RequestTypeHTTP, NewConnection: newConnection}}
		held := make(chan error, 1)
		go func() {
			_, err := FetchOverHTTP(t.Context(), server.URL+"/hold", c, RequestOverrides{})
			held <- err
		}()
		// Not until a socket is open: that can be the idle connection of the
		// round before, which the next request may close and win its place.
		<-arrived
		_, err := FetchOverHTTP(t.Context(), server.URL+"/other", c, RequestOverrides{Timeout: 100 * time.Millisecond})
		if !errors.Is(err, ErrSocketLimit) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: a request that got no connection failed with %v", name, err)
		}
		for waiting := 1; waiting > 0; time.Sleep(time.Millisecond) {
			_, _, waiting, _ = SocketCounts()
		}
		release <- struct{}{}
		if err := <-held; err != nil {
			t.Errorf("%s: the request in progress: %v", name, err)
		}
		// The connection is idle now, and another target's request closes it.
		if _, err := FetchOverHTTP(t.Context(), server.URL+"/again", c, RequestOverrides{Timeout: 30 * time.Second}); err != nil {
			t.Errorf("%s: afterwards: %v", name, err)
		}
	}
}

// The wait of a dial ends with the request it is for, whose end net/http
// does not tell it.
func TestADialEndsWithItsRequest(t *testing.T) {
	defer boundSockets(t, 1)()
	synctest.Test(t, func(t *testing.T) {
		seat, err := TakeSocket(t.Context(), "192.0.2.1:80")
		if err != nil {
			t.Fatal(err)
		}
		request, cancel := context.WithCancel(t.Context())
		waits := &SocketWaits{ctx: request}
		failed := make(chan error, 1)
		go func() {
			_, err := SocketDial(pipeDial)(waits.In(t.Context()), "tcp", "192.0.2.1:80")
			failed <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-failed; !errors.Is(err, context.Canceled) {
			t.Errorf("the dial of a request that ended failed with %v", err)
		}
		seat.Leave()
		wantSockets(t, 0, 0)
	})
}
