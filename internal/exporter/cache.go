package exporter

import (
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// cacheEntry is one collector result held until it expires. Until freshUntil
// it is fresh and answers repeats of its probe without a trip to the target.
// After that it is stale until expires, kept only to stand in for a trip that
// fails (cache.stale_if_error).
//
// An entry with a response is also kept past expires, for revalidateWithin,
// unless max_cache_entries pushes it out or a new result replaces it. It
// answers nothing: it is there for the next trip of its request to revalidate
// (revalidation).
type cacheEntry struct {
	key        string
	collector  string
	fetched    time.Time
	freshUntil time.Time
	expires    time.Time
	set        model.MetricSet
	// setBytes is about how much memory set takes (model.KeepMetricSet).
	setBytes int
	// response is the response the result was made from, kept when it
	// carried a validator and the collector revalidates (fetch.KeepResponse).
	response *fetch.CachedResponse
	// cut is the budget of the trip that made the result, when the trip ran
	// short of time and the result holds only what came within it
	// (collected.cut); 0 for a whole result.
	cut time.Duration
	// index is the entry's place in its collector's expiryHeap.
	index int
}

// revalidateWithin is how long after it expired an entry is kept for its
// response alone. A request made again and again is revalidated well within
// it. One never made again, such as a probe of yesterday's date, would hold
// its response for as long as the exporter runs.
const revalidateWithin = time.Hour

// The cache as a whole is bounded in bytes, by cacheMemory. max_cache_entries
// bounds each collector's number of entries alone, and an entry may be as large
// as the collector's limits let a result be, with a response as large as they
// let that be. Whoever may call /probe names the targets, so a long cache.ttl
// would otherwise let them fill the memory with results. Past the bound, the
// collector that holds the most gives up the entries closest to expiry, so a
// flood of one collector's targets does not push out the others' results.

const (
	// cacheMemoryShare is the part of the memory limit the cache may take, one
	// over it. The heap may grow to twice what is in use before the garbage
	// is collected, and the trips in progress need room too.
	cacheMemoryShare = 4
	// cacheMemoryDefault is the bound where there is no memory limit.
	cacheMemoryDefault = 512 << 20
	// cacheEntryBytes is about what an entry takes besides its result and its
	// response: itself, its key and its places in the map and the heap.
	cacheEntryBytes = 512
	// cacheFullRepeat is how often the log says that the bound took results
	// out of the cache.
	cacheFullRepeat = time.Hour
)

// cacheMemory is how many bytes the cache may hold: a quarter of the
// container's memory limit or of the Go runtime's (GOMEMLIMIT,
// --runtime.memory-limit-ratio), whichever is smaller.
func cacheMemory(root string, goLimit int64) int64 {
	limit := int64(math.MaxInt64)
	if container, _, ok := containerMemoryLimit(root); ok {
		limit = container
	}
	if goLimit > 0 {
		limit = min(limit, goLimit)
	}
	if limit == math.MaxInt64 {
		return cacheMemoryDefault
	}
	return limit / cacheMemoryShare
}

// gone reports whether the entry is of no more use at now: past its stale
// window, with no response left to revalidate.
func (e *cacheEntry) gone(now time.Time) bool {
	if e.response != nil {
		return !e.expires.Add(revalidateWithin).After(now)
	}
	return !e.expires.After(now)
}

// bytes is about how much memory the entry takes.
func (e *cacheEntry) bytes() int64 {
	return cacheEntryBytes + int64(e.setBytes) + responseBytes(e.response)
}

// responseBytes is about how much memory a kept response takes.
func responseBytes(r *fetch.CachedResponse) int64 {
	if r == nil {
		return 0
	}
	size := int64(cap(r.Body))
	for name, values := range r.Headers {
		size += int64(len(name)) + cacheHeaderBytes
		for _, value := range values {
			size += int64(len(value)) + cacheHeaderBytes
		}
	}
	return size
}

// cacheHeaderBytes is about what a header's name or value takes beside its
// text.
const cacheHeaderBytes = 32

// cutKey is the key a result that ran short of time is stored under, beside
// the whole result of the same request rather than in its place. A caller
// chooses its own budget, and with a small one it could otherwise replace the
// result every other probe is answered with, or falls back on.
func cutKey(key string) string { return key + "/cut" }

// responseCache is the process-local, in-memory probe cache. Entries are keyed
// by a fingerprint covering the collector definition and every element of the
// incoming probe request that makes the request to the target, so a cached
// result can only ever be served to a probe that would send the target the
// very same request. Nothing is written to disk and nothing is
// shared between exporter processes.
type responseCache struct {
	mu      sync.Mutex
	entries map[string]*cacheEntry
	// byCollector holds each collector's entries in the order they are
	// evicted in, so keeping one collector within its max_cache_entries
	// looks at its entries alone, and at the few it removes rather than at
	// every one. Every change to entries goes through putLocked,
	// removeLocked or dropCollectorLocked, which keep the two in step.
	byCollector map[string]*expiryHeap
	// used is about how many bytes each collector's entries take, total all
	// of them, and most what total may be (cacheMemory).
	used  map[string]int64
	total int64
	most  int64
	// full is told of a collector whose results the bound in bytes keeps out
	// or took out before they expired, at most once in cacheFullRepeat;
	// fullSaid is when it last was. It may be nil.
	full     func(collector string, most int64)
	fullSaid time.Time
}

func newResponseCache() *responseCache {
	return &responseCache{entries: map[string]*cacheEntry{}, byCollector: map[string]*expiryHeap{}, used: map[string]int64{}, most: cacheMemory("/", debug.SetMemoryLimit(-1))}
}

// countLocked adds delta bytes to what collector's entries take.
func (c *responseCache) countLocked(collector string, delta int64) {
	c.total += delta
	if c.used[collector] += delta; c.used[collector] == 0 {
		delete(c.used, collector)
	}
}

// fullLocked tells full of collector, when it is time to.
func (c *responseCache) fullLocked(collector string, now time.Time) {
	if c.full == nil || !c.fullSaid.IsZero() && now.Sub(c.fullSaid) < cacheFullRepeat {
		return
	}
	c.fullSaid = now
	c.full(collector, c.most)
}

// fitLocked keeps the cache within its bound in bytes (cacheMemory). The
// collector that holds the most gives up its entries in the order evictLocked
// does, until the cache fits.
func (c *responseCache) fitLocked(now time.Time) {
	for c.total > c.most {
		largest := ""
		for collector, used := range c.used {
			if largest == "" || used > c.used[largest] || used == c.used[largest] && collector < largest {
				largest = collector
			}
		}
		if largest == "" {
			return
		}
		first := (*c.byCollector[largest])[0]
		if first.expires.After(now) {
			c.fullLocked(largest, now)
		}
		c.removeLocked(first.key)
	}
}

// expiryHeap is a collector's entries as a min-heap in eviction order: the
// entry that expires soonest first, and of two expiring together the one with
// the smaller key. It implements heap.Interface.
type expiryHeap []*cacheEntry

func (h expiryHeap) Len() int { return len(h) }

func (h expiryHeap) Less(i, j int) bool {
	if h[i].expires.Equal(h[j].expires) {
		return h[i].key < h[j].key
	}
	return h[i].expires.Before(h[j].expires)
}

func (h expiryHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}

func (h *expiryHeap) Push(x any) {
	entry := x.(*cacheEntry)
	entry.index = len(*h)
	*h = append(*h, entry)
}

func (h *expiryHeap) Pop() any {
	old := *h
	entry := old[len(old)-1]
	old[len(old)-1] = nil
	*h = old[:len(old)-1]
	return entry
}

// putLocked stores entry under key, replacing any entry there.
func (c *responseCache) putLocked(key string, entry *cacheEntry) {
	c.removeLocked(key)
	entry.key = key
	c.countLocked(entry.collector, entry.bytes())
	c.entries[key] = entry
	entries := c.byCollector[entry.collector]
	if entries == nil {
		entries = &expiryHeap{}
		c.byCollector[entry.collector] = entries
	}
	heap.Push(entries, entry)
}

// removeLocked removes the entry under key, if there is one.
func (c *responseCache) removeLocked(key string) {
	entry, ok := c.entries[key]
	if !ok {
		return
	}
	delete(c.entries, key)
	c.countLocked(entry.collector, -entry.bytes())
	entries := c.byCollector[entry.collector]
	heap.Remove(entries, entry.index)
	if entries.Len() == 0 {
		delete(c.byCollector, entry.collector)
	}
}

// dropCollectorLocked removes every entry of collector, and reports how
// many there were.
func (c *responseCache) dropCollectorLocked(collector string) int {
	entries := c.byCollector[collector]
	if entries == nil {
		return 0
	}
	for _, entry := range *entries {
		delete(c.entries, entry.key)
		c.countLocked(collector, -entry.bytes())
	}
	delete(c.byCollector, collector)
	return entries.Len()
}

// Get returns a private copy of the cached metric set, and when it was
// fetched from the target, when a fresh entry exists for key. An entry past
// its freshness is a miss; one past its stale window too is removed.
//
// budget is how long the probe may take, 0 for as long as it needs. A result
// that ran short of time answers only a probe with no more time than its own
// trip had, which would get no more from the target.
func (c *responseCache) Get(key string, budget time.Duration, now time.Time) (model.MetricSet, time.Time, bool) {
	return c.lookup(key, budget, now, false)
}

// GetStale is Get for a trip that failed: it also returns an entry past its
// freshness, as long as it is within the collector's stale_if_error.
func (c *responseCache) GetStale(key string, budget time.Duration, now time.Time) (model.MetricSet, time.Time, bool) {
	return c.lookup(key, budget, now, true)
}

func (c *responseCache) lookup(key string, budget time.Duration, now time.Time, stale bool) (model.MetricSet, time.Time, bool) {
	if key == "" {
		return model.MetricSet{}, time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.answeringLocked(key, now, stale)
	if entry == nil {
		if entry = c.answeringLocked(cutKey(key), now, stale); entry == nil || budget <= 0 || budget > entry.cut {
			return model.MetricSet{}, time.Time{}, false
		}
	}
	// The entry's series are shared, not copied: nothing changes a stored
	// set after Put, and every reader that adds to one, as withFreshness
	// does, appends to a slice clipped to its length, so it gets a new
	// array rather than writing into the entry's.
	set := entry.set
	set.Metrics = slices.Clip(set.Metrics)
	return set, entry.fetched, true
}

// answeringLocked is the entry under key when it may answer at now, fresh or,
// with stale, within its stale window; nil when there is none.
func (c *responseCache) answeringLocked(key string, now time.Time, stale bool) *cacheEntry {
	entry := c.entries[key]
	switch {
	case entry == nil:
		return nil
	case entry.gone(now):
		c.removeLocked(key)
		return nil
	case !entry.expires.After(now):
		// Kept to be revalidated, not to answer (cacheEntry).
		return nil
	case !stale && !entry.freshUntil.After(now):
		return nil
	}
	return entry
}

// Revalidation returns the response of the entry under key to revalidate,
// when there is an entry that is no longer fresh and kept one.
func (c *responseCache) Revalidation(key string, now time.Time) *fetch.CachedResponse {
	if key == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || entry.freshUntil.After(now) || entry.gone(now) {
		return nil
	}
	return entry.response
}

// PutFor is Put for a trip that read its collector as read says. Nothing is
// stored when the collector no longer stands (configRead): since then a
// reload removed it or changed its definition, and dropped its entries. The
// result is that of a collector that is gone. A collector brought back under
// the name with the same definition would be answered with it, and it would
// count in the max_cache_entries of the collector now under the name.
//
// copied, when not 0, says that set is a copy that holds nothing of the
// response, of about so many bytes (model.Unpin): no one changes it any more,
// so it is kept as it is. Any other set is copied.
//
// response, when not nil, is kept with the result for revalidation. cut, when
// not 0, is the budget that the trip ran short of (cacheEntry.cut).
func (c *responseCache) PutFor(read configRead, key, collector string, set model.MetricSet, copied int, response *fetch.CachedResponse, cut, ttl, staleIfError time.Duration, maxEntries int, now time.Time) {
	if key == "" || ttl < 0 || staleIfError < 0 || ttl+staleIfError <= 0 {
		return
	}
	// Copied before the lock is taken, which every lookup waits for.
	kept, setBytes := set, copied
	if copied == 0 {
		kept, setBytes = model.KeepMetricSet(set)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !read.stands(collector) {
		return
	}
	if cut > 0 {
		key, response = cutKey(key), nil
	} else {
		// Every probe the cut result could answer has a whole one now.
		c.removeLocked(cutKey(key))
	}
	freshUntil := now.Add(ttl)
	entry := &cacheEntry{collector: collector, fetched: now, freshUntil: freshUntil, expires: freshUntil.Add(staleIfError), set: kept, setBytes: setBytes, response: response, cut: cut}
	if entry.bytes() > c.most {
		// The response is worth less than the result, which alone may fit.
		entry.response = nil
	}
	if entry.bytes() > c.most {
		// It would push out everything and still not fit.
		c.removeLocked(key)
		c.fullLocked(collector, now)
		return
	}
	c.putLocked(key, entry)
	c.evictLocked(collector, maxEntries, now)
	c.fitLocked(now)
}

// evictLocked keeps a collector within its configured entry budget. Expired
// entries are dropped first. If the collector is still over budget, the
// entries closest to expiry are removed, the smaller key first among entries
// expiring together. The collector's heap holds them in that order, so this
// looks only at the entries it removes, plus one more. It runs on every Put,
// under the one cache lock.
//
// An expired entry kept for revalidation stays while the collector is within
// its budget. It is the first to go once the collector is over budget, the
// oldest first. It may sit in front of expired entries without a response;
// those go when a lookup or Stats meets them, or when the budget reaches them.
func (c *responseCache) evictLocked(collector string, maxEntries int, now time.Time) {
	if maxEntries <= 0 {
		return
	}
	entries := c.byCollector[collector]
	for entries != nil && entries.Len() > 0 {
		first := (*entries)[0]
		if entries.Len() <= maxEntries && !first.gone(now) {
			return
		}
		// Removing the collector's last entry drops its heap.
		c.removeLocked(first.key)
		entries = c.byCollector[collector]
	}
}

// Stats sweeps expired entries and reports the entries held per collector,
// stale ones and those kept for revalidation included. Of the latter it lets
// go of the series, which answer nothing any more.
func (c *responseCache) Stats(now time.Time) map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := make(map[string]int, len(c.entries))
	for key, entry := range c.entries {
		if entry.gone(now) {
			c.removeLocked(key)
			continue
		}
		if !entry.expires.After(now) {
			c.countLocked(entry.collector, -int64(entry.setBytes))
			entry.set, entry.setBytes = model.MetricSet{}, 0
		}
		counts[entry.collector]++
	}
	return counts
}

// probeKeyQuery is a probe's request as its cache key holds it: collector and
// target, and the probe parameters as the probe read them
// (fetch.ParseRequestOverrides), not as the caller wrote them. Each is
// written one way: the method in upper case, a duration as Go prints it, a
// boolean as true or false, a whole number without padding. So method=get and
// method=GET, or timeout=5s and timeout=5000ms, make the same request and the
// same key. Keyed as written, every spelling of one request would be its own
// entry. A caller could then go to the target past cache.ttl, fill
// max_cache_entries with copies of one result (pushing out the entries
// cache.stale_if_error falls back on), and keep identical probes from sharing
// a trip (probeflight.go).
//
// Nothing else of the query is in the key. The probe ignores a parameter no
// request type knows, so &x=1, &x=2, ... are one request. A parameter given
// twice, of which the probe would read one value, is refused before a key is
// made (checkProbeParams). An empty param_<name> counts as not given, as it
// does where it is bound. header_<name> parameters are left out too: the
// forwarded ones are keyed as the headers they become (forwardedHeaders), and
// the rest are not sent.
//
// The values are written as targetCacheQuery writes a static target's, so a
// static target's scrape and the probe that makes the same request share an
// entry.
func probeKeyQuery(collector, target string, o fetch.RequestOverrides) url.Values {
	out := url.Values{"target": {target}, "collector": {collector}}
	for name, value := range o.Params {
		if value != "" {
			out.Set(name, value)
		}
	}
	if o.Method != "" {
		out.Set("method", o.Method)
	}
	if o.PathSet {
		out.Set("path", o.Path)
	}
	if o.Body != nil {
		out.Set("body", *o.Body)
	}
	if o.Message != nil {
		out.Set("message", *o.Message)
	}
	if o.Timeout > 0 {
		out.Set("timeout", o.Timeout.String())
	}
	for name, value := range map[string]*bool{
		"insecure_skip_verify": o.InsecureSkipVerify,
		"follow_redirects":     o.FollowRedirects,
		"enable_http2":         o.EnableHTTP2,
		"new_connection":       o.NewConnection,
	} {
		if value != nil {
			out.Set(name, strconv.FormatBool(*value))
		}
	}
	if o.IPFamily != "" {
		out.Set("ip_family", o.IPFamily)
	}
	if o.From != "" {
		out.Set("from", o.From)
	}
	if o.Until != "" {
		out.Set("until", o.Until)
	}
	return out
}

// probeCacheKey is the key of a probe of c in cfg, with the collector's
// fingerprint remembered for as long as cfg is the configuration
// (fingerprint.go).
func (s *Server) probeCacheKey(cfg *model.Config, c *model.Collector, target string, query url.Values, forwarded http.Header, own ...string) string {
	return probeCacheKeyWith(s.fingerprints.fingerprint(cfg, c), c, target, query, forwarded, own...)
}

// probeCacheKeyWith fingerprints a probe request, given the fingerprint of
// its collector's definition. The key covers the collector definition, the
// target, the query parameters that make the request (probeKeyQuery)
// including per-scrape overrides, and every header forwarded to the target,
// including a forwarded Authorization value. So a request that omits a
// credential, a header, or a TLS override produces a different key and can
// never read an entry populated by a request that supplied one. An empty
// result means the request must not be cached.
//
// own is what a static target sets that no probe parameter can: a graphite
// collector's targets (statictarget.go). It is written in its own section
// after the headers. A probe never writes that section, so a probe cannot be
// given a key that reads a result made with them.
func probeCacheKeyWith(fingerprint string, c *model.Collector, target string, query url.Values, forwarded http.Header, own ...string) string {
	if fingerprint == "" {
		return ""
	}
	digest := sha256.New()
	write := func(values ...string) {
		for _, value := range values {
			fmt.Fprintf(digest, "%d:", len(value))
			_, _ = io.WriteString(digest, value)
			_, _ = digest.Write([]byte{0})
		}
	}
	write("collector", c.Name, "definition", fingerprint, "target", target)
	// Every list is written with its length first, so where one list ends
	// and the next begins is part of the key: ?method=GET&path=/admin and
	// ?method=GET&method=path&method=/admin are different requests.
	write("query", strconv.Itoa(len(query)))
	queryKeys := model.SortedKeys(query)
	for _, key := range queryKeys {
		write(key, strconv.Itoa(len(query[key])))
		write(query[key]...)
	}
	headerValues := map[string][]string{}
	for name, values := range forwarded {
		canonical := http.CanonicalHeaderKey(name)
		headerValues[canonical] = append(headerValues[canonical], values...)
	}
	write("headers", strconv.Itoa(len(headerValues)))
	headerNames := model.SortedKeys(headerValues)
	for _, name := range headerNames {
		write(name, strconv.Itoa(len(headerValues[name])))
		write(headerValues[name]...)
	}
	if len(own) > 0 {
		write("own", strconv.Itoa(len(own)))
		write(own...)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

// collectorFingerprint hashes the effective collector definition so that a
// configuration reload retires every entry cached under the previous
// definition. An empty result disables caching for the collector.
func collectorFingerprint(c *model.Collector) string {
	if hook := fingerprintedHook.Load(); hook != nil {
		(*hook)()
	}
	encoded, err := yaml.Marshal(c)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// A collector's cache has two windows:
//
//	cache:
//	  ttl: 30s             # a result answers repeats of its probe for 30s
//	  stale_if_error: 5m   # and, for 5m more, a probe whose trip fails
//
// Within ttl a result is fresh: a repeat of its probe is answered from memory
// without a trip to the target. After it, the result is stale and is kept for
// stale_if_error longer, only to stand in for a trip that fails — the target
// is down, answers an error status, times out, or its response cannot be
// decoded, transformed or validated, or the collector is at its
// max_concurrent_probes. The probe is then answered 200 with the last
// successful result instead of an error, as RFC 5861's stale-if-error does for
// HTTP caches. ttl may be 0: every probe then goes to the target, and the last
// good result is kept only as a fallback.
//
// An answer served stale must not pass for a fresh one, so while
// stale_if_error is set every answer of the collector carries two series of
// its own, which no rule of the collector may produce:
//
//	http_exporter_result_stale        1 when the answer is a stale result
//	                                  standing in for a failed trip, else 0
//	http_exporter_result_age_seconds  how long ago the answered result was
//	                                  fetched from the target: 0 for a trip
//	                                  just made, the entry's age for a
//	                                  cached answer, fresh or stale; on the
//	                                  static targets endpoint, as of each
//	                                  read (statictargetsendpoint.go)
//
// The failure is still logged and counted as it would have been, and the
// collector's http_exporter_cache_stale_served_total counts the stale
// answers. A stale answer does not count as a success.

// The series every answer of a collector with stale_if_error carries.
const (
	resultStaleMetric = "http_exporter_result_stale"
	resultAgeMetric   = "http_exporter_result_age_seconds"
)

var resultFreshnessHelp = map[string]string{
	resultStaleMetric: "1 when this answer is the last successful result, served because the trip to the target failed (cache.stale_if_error), else 0.",
	resultAgeMetric:   "Seconds since the answered result was fetched from the target: 0 for a trip just made, the cache entry's age otherwise; on the static targets endpoint, as of the read.",
}

// withFreshness adds the freshness series to an answer of a collector with
// stale_if_error. fetched is when the result came from the target. It refuses
// a result that already has one of them, which the collector's rules made.
func withFreshness(set model.MetricSet, c *model.Collector, stale bool, fetched, now time.Time) (model.MetricSet, error) {
	if model.StaleIfError(c) <= 0 {
		return set, nil
	}
	if err := checkFreshnessNames(set); err != nil {
		return set, err
	}
	staleValue := 0.0
	if stale {
		staleValue = 1
	}
	age := now.Sub(fetched).Seconds()
	if age < 0 {
		age = 0
	}
	set.Metrics = append(set.Metrics,
		model.Metric{Name: resultStaleMetric, Help: resultFreshnessHelp[resultStaleMetric], Type: model.GaugeMetricType, Value: staleValue},
		model.Metric{Name: resultAgeMetric, Help: resultFreshnessHelp[resultAgeMetric], Type: model.GaugeMetricType, Value: age},
	)
	return set, nil
}

// checkFreshnessNames refuses a result that has a series of the names the
// freshness series use.
func checkFreshnessNames(set model.MetricSet) error {
	var clash []string
	seen := map[string]bool{}
	for _, m := range set.Metrics {
		if _, reserved := resultFreshnessHelp[m.Name]; reserved && !seen[m.Name] {
			seen[m.Name] = true
			clash = append(clash, m.Name)
		}
	}
	if len(clash) == 0 {
		return nil
	}
	sort.Strings(clash)
	return fmt.Errorf("the metric name %s is reserved for the series a collector with cache.stale_if_error adds itself", strings.Join(clash, " and "))
}
