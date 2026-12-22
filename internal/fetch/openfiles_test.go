package fetch

import (
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The idle connections of a pool take a quarter of the files the process may
// open, at least one, and have no bound where the limit is not known.
func TestIdleConnectionsAreBoundedByTheOpenFilesLimit(t *testing.T) {
	for limit, want := range map[uint64]int{0: 0, 1: 1, 1024: 256, 20000: 5000, math.MaxUint64: math.MaxInt32} {
		if got := maxIdleConns(limit); got != want {
			t.Errorf("with %d files a pool keeps %d idle connections, want %d", limit, got, want)
		}
	}
}

// Past the bound a pool closes the connection idle for the longest, so
// targets that are each scraped once do not hold a file each.
func TestAPoolClosesIdleConnectionsPastTheBound(t *testing.T) {
	defer openFilesLimit.Set(func() uint64 { return 2 * idleConnShare })()
	transport, err := newTransportCache().get(TransportSettings{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer transport.CloseIdleConnections()

	closed := make(chan int, 3)
	for i := range 3 {
		target := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		target.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed {
				closed <- i
			}
		}
		target.Start()
		defer target.Close()
		resp, err := (&http.Client{Transport: transport}).Get(target.URL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	select {
	case first := <-closed:
		if first != 0 {
			t.Errorf("the connection to target %d was closed, not the one idle for the longest", first)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("three idle connections stayed open with room for two")
	}
	if n := len(closed); n != 0 {
		t.Errorf("%d more connections were closed than the bound asks", n)
	}
}
