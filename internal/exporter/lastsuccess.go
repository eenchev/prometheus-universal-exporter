package exporter

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A clock placeholder with ~last_success starts from the time of the last
// successful trip of the same collector, target, parameters and caller
// (fetch/clockplaceholders.go). The exporter keeps that time (the clock the
// trip's placeholders were filled from) for each of them in memory. A start
// forgets them all, and each placeholder then starts from its fallback. A
// trip that fails, or carries on past a failed stage, keeps the last success
// it started from, so the next trip asks for that time again. A debug run
// reads the time and keeps nothing.

// maxLastSuccesses bounds what is kept beside a success for each static
// target: past it, the success kept longest ago is forgotten, its next trip
// starting from its fallback.
const maxLastSuccesses = 10000

// lastSuccesses is the time of the last successful trip of each key
// (lastSuccessKey). Its zero value is ready to use.
type lastSuccesses struct {
	mu sync.Mutex
	at map[string]time.Time
	// statics is how many static targets are in force.
	statics int
}

// followStatics tells of how many static targets are in force.
func (l *lastSuccesses) followStatics(statics int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.statics = statics
}

// get is the last success of key, zero when none is kept.
func (l *lastSuccesses) get(key string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at[key]
}

// record keeps now as the last success of key, unless a later one is kept
// already: of two trips of the same key at once, the one that started last
// ends where the next one starts.
func (l *lastSuccesses) record(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if kept, ok := l.at[key]; ok {
		if now.After(kept) {
			l.at[key] = now
		}
		return
	}
	if l.at == nil {
		l.at = map[string]time.Time{}
	}
	fetch.DropOldest(l.at, maxLastSuccesses+l.statics-1, func(at time.Time) time.Time { return at }, nil)
	l.at[key] = now
}

// lastSuccessKey is the key a last success is kept under: the collector and
// what tells its trips' answers apart (tripIdentity). It is "" for a trip
// whose placeholders and transform read no last success.
func lastSuccessKey(c *model.Collector, static *model.StaticTarget, target string, overrides fetch.RequestOverrides, forwarded http.Header) string {
	since := c.Clock.Since || c.TransformClock.Since
	if static != nil {
		since = since || fetch.TargetClockUse(static).Since
	}
	if !since {
		return ""
	}
	return tripIdentity(c.Name, static, target, overrides, forwarded)
}

// tripIdentity is a digest of whose answers a trip reads, for what is kept
// from one trip to the next beside the cache: the last success, and a
// script's state. It covers the collector's name, the static target's ("" for
// a probe), the target, the parameters, and what a probe changes of the
// request: its method, path, body and message, and the headers forwarded with
// it, a credential or a tenant among them. So two targets, or two tenants of
// one, each start from their own.
//
// A collector's definition is not in it, as its cache key's is, nor a static
// target's: what is kept outlives an edit of either, and a credential of
// theirs that is changed. How a probe asks, its timeout for one, is not in it
// either. Each part is written with its length, and none can be read back.
func tripIdentity(collector string, static *model.StaticTarget, target string, overrides fetch.RequestOverrides, forwarded http.Header) string {
	parts := make([]string, 0, 16)
	list := func(values ...string) { parts = append(append(parts, strconv.Itoa(len(values))), values...) }
	optional := func(value *string) {
		if value == nil {
			list()
			return
		}
		list(*value)
	}
	name := ""
	if static != nil {
		name = static.Name
	}
	list(collector, name, target, overrides.Method, strconv.FormatBool(overrides.PathSet), overrides.Path)
	optional(overrides.Body)
	optional(overrides.Message)
	list(model.SortedKeys(overrides.Params)...)
	for _, param := range model.SortedKeys(overrides.Params) {
		list(overrides.Params[param])
	}
	// A static target's name says whose its headers are.
	if static == nil {
		headers := model.SortedKeys(forwarded)
		list(headers...)
		for _, header := range headers {
			list(forwarded[header]...)
		}
	}
	digest := sha256.New()
	for _, part := range parts {
		_, _ = io.WriteString(digest, strconv.Itoa(len(part)))
		_, _ = digest.Write([]byte{':'})
		_, _ = io.WriteString(digest, part)
	}
	return hex.EncodeToString(digest.Sum(nil))
}
