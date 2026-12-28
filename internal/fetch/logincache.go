//go:build !select_request_types || request_type_http || request_type_graphite

package fetch

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// maxLoginEntries bounds the tokens kept, across collectors, beside one for
// each static target that logs in (mostLogins): a collector whose login.url is
// relative logs in to each target it is asked about, and a probe chooses the
// target.
const maxLoginEntries = 1000

// staticLogins is how many static targets in force log in. The operator
// chose them, and scrapes them in turn: were there more of them than tokens
// kept, each would find its own dropped for another's, and log in at every
// scrape.
var staticLogins atomic.Int64

// mostLogins is how many logins' tokens, and values of steps, are kept.
func mostLogins() int { return maxLoginEntries + int(staticLogins.Load()) }

// maxLoginValueBytes bounds a token, and the values a steps login keeps, all
// together. Both are kept for each login, and a target that is logged in to
// writes them. Few servers take a header as long as this.
const maxLoginValueBytes = 64 << 10

// loginTimeout bounds a login. A login is shared by every request that needs
// its token while it runs, so it has its own bound instead of the deadline of
// the request that started it. Otherwise a probe with a short timeout, or a
// debug probe, would cut it short for every waiting request. Each of those
// still returns at its own deadline.
var loginTimeout = hook.New(30 * time.Second)

// loginPatience is how long a request that has an unexpired token waits for
// the login that is to replace it, or half the time it has left when that is
// less, before it is sent with the token it has.
var loginPatience = hook.New(2 * time.Second)

// loginNow is the clock a token's lifetime is read by; a test sets it.
var loginNow = hook.New(time.Now)

// loginRefreshMargin is the least of a token's life kept back for its
// refresh, unless that is more than half of it (loginRefreshAt).
const loginRefreshMargin = 30 * time.Second

// loginCache holds the tokens logins gave, and how many logins each
// collector made and how many failed, for its self-metrics.
type loginCache struct {
	mu      sync.Mutex
	entries map[string]*loginEntry
	made    map[string]uint64
	failed  map[string]uint64
	// refreshed counts the logins of each collector that a steps login's
	// refresh_steps made (loginsteps.go).
	refreshed map[string]uint64
}

// loginEntry is one token kept, or being fetched.
type loginEntry struct {
	collector   string
	fingerprint string
	// value is the header value the token makes, "" while there is none;
	// expires and refresh are when it expires and when it is fetched
	// again, zero when its life is not known.
	value            string
	expires, refresh time.Time
	// call is the login in progress, nil when none is.
	call *loginCall
	used time.Time
}

// loginCall is one login, which every request needing its token waits for.
type loginCall struct {
	done  chan struct{}
	value string
	err   error
	// counted says the login is counted in the collector's self-metrics:
	// made for a request that is no debug run's, or waited for by one.
	counted bool
	// slow says a request has waited loginPatience for it: those that have
	// an unexpired token wait for it no more.
	slow bool
}

var logins = &loginCache{entries: map[string]*loginEntry{}, made: map[string]uint64{}, failed: map[string]uint64{}, refreshed: map[string]uint64{}}

// chainLogin is how the logins made for one trip of a chain (chain.go) went,
// which its requests share through their context.
type chainLogin struct {
	mu sync.Mutex
	// err is the failure of one of them. A trip whose login failed makes no
	// other: the items of a fan-out under on_item_error: skip would each log
	// in again with what was just refused, and a server may lock an account
	// for that.
	err error
}

type chainLoginKey struct{}

// loginFailed is the failure of a login made for the trip of the chain ctx's
// request belongs to, nil outside a chain.
func loginFailed(ctx context.Context) error {
	l, ok := ctx.Value(chainLoginKey{}).(*chainLogin)
	if !ok {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

// noteLogin notes how a login made for the trip of the chain ctx's request
// belongs to ended.
func noteLogin(ctx context.Context, err error) {
	l, ok := ctx.Value(chainLoginKey{}).(*chainLogin)
	if !ok || err == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = err
}

// loginRefreshAt is when a token obtained at start that expires at expires
// is fetched again: when a tenth of its life is left, or 30 seconds,
// whichever is more, but never before half its life has passed.
func loginRefreshAt(start, expires time.Time) time.Time {
	life := expires.Sub(start)
	margin := min(max(life/10, loginRefreshMargin), life/2)
	return expires.Add(-margin)
}

// get returns the token kept under key while it is fresh. Otherwise it makes
// the login, once for all requests that ask while it runs. The login runs
// apart from the request that started it, within loginTimeout, so a probe
// that goes away, or whose deadline is near, leaves it to the others still
// waiting. Each waits within its own deadline. If a login fails while the
// kept token has not expired, that token stays in use, and the failure is
// counted as a failed login. A login that takes longer than loginPatience
// holds up no request while the kept token lasts: they are sent with it, and
// the login goes on.
func (c *loginCache) get(ctx context.Context, key, collector, fingerprint string, login func(context.Context) (loginToken, error)) (string, error) {
	c.mu.Lock()
	now := loginNow.Get()()
	e := c.entries[key]
	if e == nil {
		c.evictLocked()
		e = &loginEntry{collector: collector, fingerprint: fingerprint}
		c.entries[key] = e
	}
	e.used = now
	if e.value != "" && (e.refresh.IsZero() || now.Before(e.refresh)) {
		value := e.value
		c.mu.Unlock()
		return value, nil
	}
	call := e.call
	counted := !debugRun(ctx)
	if call == nil {
		// The trip of a chain whose login failed makes no other.
		if err := loginFailed(ctx); err != nil {
			value, ok := e.unexpired(now)
			c.mu.Unlock()
			if ok {
				return value, nil
			}
			return "", err
		}
		call = &loginCall{done: make(chan struct{})}
		e.call = call
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), loginTimeout.Get())
		// The login may outlive the request that began it, so its clock
		// is taken here, not read by the goroutine once a test has set
		// another.
		clock := loginNow.Get()
		go func() {
			defer cancel()
			start := clock()
			var token loginToken
			err := PanicToError(func() (err error) {
				token, err = login(detached)
				return err
			})
			// Before the login ends, so no request of the trip finds
			// neither a login in progress nor its failure.
			noteLogin(ctx, err)
			c.finish(e, call, start, clock(), token, err)
		}()
	}
	// A debug run uses and fills the token kept, which is the collector's,
	// but its login is not counted (§ 42.17), unless a request that is no
	// debug run's waits for it too.
	if counted && !call.counted {
		call.counted = true
		c.made[collector]++
	}
	if value, ok := e.unexpired(now); ok && call.slow {
		c.mu.Unlock()
		return value, nil
	}
	c.mu.Unlock()
	patience := loginPatience.Get()
	if deadline, ok := ctx.Deadline(); ok {
		patience = min(patience, time.Until(deadline)/2)
	}
	waited := time.NewTimer(patience)
	defer waited.Stop()
	for {
		select {
		case <-call.done:
			// The login may be one that another trip began.
			noteLogin(ctx, call.err)
			return call.value, call.err
		case <-ctx.Done():
			return "", context.Cause(ctx)
		case <-waited.C:
			// The token is read again: a target may have refused it
			// meanwhile, and then the login alone gives another.
			c.mu.Lock()
			value, ok := e.unexpired(loginNow.Get()())
			call.slow = call.slow || ok && patience >= loginPatience.Get()
			c.mu.Unlock()
			if ok {
				return value, nil
			}
		}
	}
}

// unexpired is the entry's token while it has not expired, fresh or due.
func (e *loginEntry) unexpired(now time.Time) (string, bool) {
	return e.value, e.value != "" && (e.expires.IsZero() || now.Before(e.expires))
}

// finish records what a login begun at start gave, ending at end, and
// hands it to those waiting.
func (c *loginCache) finish(e *loginEntry, call *loginCall, start, end time.Time, token loginToken, err error) {
	c.mu.Lock()
	if err != nil {
		// A collector a reload removed meanwhile has no counts left to
		// raise (follow).
		if _, followed := c.made[e.collector]; followed && call.counted {
			c.failed[e.collector]++
		}
		if value, ok := e.unexpired(end); ok {
			call.value = value
		} else {
			call.err = err
		}
	} else {
		// A token read from a keep file is no login made.
		if token.kept && call.counted && c.made[e.collector] > 0 {
			c.made[e.collector]--
		}
		e.value, e.expires, e.refresh = token.value, token.expires, time.Time{}
		if !token.expires.IsZero() {
			e.refresh = loginRefreshAt(start, token.expires)
		}
		call.value = token.value
	}
	e.call = nil
	c.mu.Unlock()
	close(call.done)
}

// invalidate drops the token kept under key when it is used, the one a
// target refused; a newer one another request fetched meanwhile stays.
func (c *loginCache) invalidate(key, used string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[key]; e != nil && e.value == used {
		e.value, e.expires, e.refresh = "", time.Time{}, time.Time{}
	}
}

// evictLocked makes room for one more entry when the cache is full, by
// dropping the one used longest ago that no login is being made for.
func (c *loginCache) evictLocked() {
	if len(c.entries) < mostLogins() {
		return
	}
	used := func(e *loginEntry) time.Time { return e.used }
	if oldest, found := OldestEntry(c.entries, used, func(_ string, e *loginEntry) bool { return e.call == nil }); found {
		delete(c.entries, oldest)
	}
}

// follow drops the tokens of logins the configuration in force no longer
// has — a collector removed, or its login, or a static target's, or the tls
// block one is made with, changed — and the counts of the collectors it no longer has.
func (c *loginCache) follow(collectors []model.Collector, targets []model.StaticTarget) {
	wanted := map[string]map[string]bool{}
	names := map[string]bool{}
	byName := map[string]*model.Collector{}
	for i := range collectors {
		col := &collectors[i]
		names[col.Name] = true
		byName[col.Name] = col
		wanted[col.Name] = map[string]bool{}
		if col.Request.Login != nil {
			wanted[col.Name][loginTokenFingerprint(col, col.Request.Login)] = true
		}
	}
	// A static target logs in with its own login or the collector's, and
	// with its own tls block or the collector's.
	loggingIn := 0
	for i := range targets {
		col := byName[targets[i].Collector]
		if col == nil {
			continue
		}
		overrides := RequestOverrides{Login: targets[i].Request.Login, TLS: targets[i].Request.TLS}
		if l := loginOf(col, overrides); l != nil {
			wanted[col.Name][loginTokenFingerprint(withTargetTLS(col, overrides), l)] = true
			loggingIn++
		}
	}
	staticLogins.Store(int64(loggingIn))
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := map[string]bool{}
	for key, e := range c.entries {
		if !wanted[e.collector][e.fingerprint] {
			delete(c.entries, key)
			continue
		}
		kept[key] = true
	}
	// A steps login keeps its values as long as its token is kept.
	stepsStates.keepOnly(kept)
	for _, counts := range []map[string]uint64{c.made, c.failed, c.refreshed} {
		for name := range counts {
			if !names[name] {
				delete(counts, name)
			}
		}
	}
}

// reset forgets every token and count, for the exporter's shutdown: the
// counts are of the exporter's life, as every other self-metric's.
func (c *loginCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[string]*loginEntry{}
	c.made, c.failed, c.refreshed = map[string]uint64{}, map[string]uint64{}, map[string]uint64{}
	stepsStates.reset()
	staticLogins.Store(0)
	ResetRefreshTokens()
}

// refreshes reports how many logins of a collector refresh_steps made.
func (c *loginCache) refreshes(collector string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refreshed[collector]
}

// noteRefresh counts a login refresh_steps made for collector, when it is
// counted as the login is (get): not a debug run's alone.
func (c *loginCache) noteRefresh(ctx context.Context, collector string) {
	if debugRun(ctx) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// A collector a reload removed meanwhile has no counts left to raise.
	if _, followed := c.made[collector]; followed {
		c.refreshed[collector]++
	}
}

// counts reports how many logins a collector made and how many failed.
func (c *loginCache) counts(collector string) (made, failed uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.made[collector], c.failed[collector]
}
