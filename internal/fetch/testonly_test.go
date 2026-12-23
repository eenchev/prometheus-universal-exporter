package fetch

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// size is how many buckets are kept.
func (s *rateLimiterSet) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.buckets)
}

// SetHTTP2Pings sets when an HTTP/2 connection is sent a ping and how long
// its answer may take, until the test ends. No pool built before is used
// meanwhile, nor one built meanwhile by a later test: a pool keeps the times
// it was built with.
func SetHTTP2Pings(t *testing.T, after, answer time.Duration) {
	t.Helper()
	transports.reset()
	t.Cleanup(transports.reset)
	t.Cleanup(http2PingAfter.Set(after))
	t.Cleanup(http2PingAnswer.Set(answer))
}

// Keys are every request key the type accepts: the keys of the common part
// it lists (Fields) and those of its own struct.
func (rt *RequestType) Keys() []string {
	return append(slices.Clip(rt.Fields), rt.OwnKeys()...)
}

// secretTypeKeys are the keys of an entry that are of a type of store, by
// their yaml names: the fields of model.SecretStore but those every type
// takes.
func secretTypeKeys() []string {
	var keys []string
	t := reflect.TypeFor[model.SecretStore]()
	for field := range t.Fields() {
		key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if key != "" && key != "-" && !slices.Contains(secretCommonKeys, key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// size reports how many transports are cached, for tests.
func (c *transportCache) size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// reset drops every transport, closing their idle connections, so the next
// request builds its own. A test starts from it: the cache is emptied in
// place, under its lock, since a request that outlives a test, such as a
// login going on after its own, may reach for it meanwhile.
func (c *transportCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.entries {
		entry.transport.CloseIdleConnections()
	}
	c.entries = map[TransportSettings]*cachedTransport{}
}
