package grpc

import (
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The connections no call holds count among the idle ones of every pool: past
// the bound the one idle for the longest is closed, and one a call holds never
// is.
func TestGRPCIdleConnectionsAreWithinTheBoundOfAllPools(t *testing.T) {
	defer fetch.SetIdleConns(2)()
	c := &grpcConnCache{entries: map[grpcConnKey]*grpcConnEntry{}}
	get := func(name string) *grpcConnEntry {
		t.Helper()
		entry, err := c.get(grpcConnKey{dial: name + ".example:443"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	kept := func(name string) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.entries[grpcConnKey{dial: name + ".example:443"}] != nil
	}
	held := get("held")
	for _, name := range []string{"a", "b"} {
		c.release(get(name))
	}
	// a is used again, so another pool's connection takes b's place.
	c.release(get("a"))
	other := fetch.KeepIdle(func(*fetch.IdlePlace) { t.Error("the connection idle for the shortest was closed") })
	waitFor(t, "the connection idle for the longest to be closed", func() bool { return !kept("b") })
	if !kept("a") || !kept("held") {
		t.Error("a connection used later, or held, was closed")
	}
	other.Leave()
	c.release(held)
	c.release(get("a"))
	if !kept("a") || !kept("held") {
		t.Error("two idle connections were not kept with room for two")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.entries {
		c.forgetLocked(entry)
	}
}
