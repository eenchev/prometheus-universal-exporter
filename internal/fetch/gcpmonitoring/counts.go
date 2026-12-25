package gcpmonitoring

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// A collector's calls are counted once, in its account: its totals, which
// its self-metrics give, and the last hour's of each project the calls are
// billed to, a minute each, which the status page's projects table sums
// over the collectors. So the page and the self-metrics never disagree.

// account is a collector's counts.
type account struct {
	calls, refused, series, unread, duplicates, dropped atomic.Int64

	mu      sync.Mutex
	charged map[string]*chargedCounts // by project billed
	// pages are the page sizes of the types whose pages passed the
	// response limit (pageSize).
	pages map[pageKey]int
}

// pageKey is a type read with a page_size and a response limit.
type pageKey struct {
	metricType string
	size       int
	limit      int64
}

// pageSize is the points a page of key's type is asked for: its page_size,
// or what an answer over the response limit cut it to before.
func (a *account) pageSize(key pageKey) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if size := a.pages[key]; size > 0 {
		return size
	}
	return key.size
}

// cutPage keeps size as the page size of key's type.
func (a *account) cutPage(key pageKey, size int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pages == nil {
		a.pages = map[pageKey]int{}
	}
	a.pages[key] = size
}

var accounts = struct {
	mu sync.Mutex
	of map[string]*account
}{of: map[string]*account{}}

// accountOf is a collector's account.
func accountOf(collector string) *account {
	accounts.mu.Lock()
	defer accounts.mu.Unlock()
	a := accounts.of[collector]
	if a == nil {
		a = &account{charged: map[string]*chargedCounts{}}
		accounts.of[collector] = a
	}
	return a
}

// keepAccounts drops the accounts of the collectors keep does not keep.
func keepAccounts(keep func(collector string) bool) {
	accounts.mu.Lock()
	defer accounts.mu.Unlock()
	for name := range accounts.of {
		if !keep(name) {
			delete(accounts.of, name)
		}
	}
}

// minute is the counts of this minute of project's calls; a project billed
// for the first time drops those no call has been billed to in an hour.
// Under a.mu.
func (a *account) minute(project string) *minuteCounts {
	now := statusNow.Get()()
	c := a.charged[project]
	if c == nil {
		for other, counts := range a.charged {
			if _, hour := counts.sums(now); hour.calls == 0 {
				delete(a.charged, other)
			}
		}
		c = &chargedCounts{}
		a.charged[project] = c
	}
	return c.at(now)
}

// call counts a call billed to project, as it is made.
func (a *account) call(project string) {
	a.calls.Add(1)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.minute(project).calls++
}

// answered counts a call billed to project that was answered status, when
// that is not 200.
func (a *account) answered(project string, status int) {
	if status == http.StatusOK {
		return
	}
	a.refused.Add(1)
	if status == http.StatusTooManyRequests {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.minute(project).refusals++
	}
}

// returned counts the series a read's call billed to project returned, and
// those it is billed for, one at least.
func (a *account) returned(project string, n int64) {
	a.series.Add(n)
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.minute(project)
	m.series += n
	m.billed += max(n, 1)
}

// chargedSums are each project's counts of the last minute and hour,
// summed over the collectors' accounts.
func chargedSums(now time.Time) map[string][2]minuteCounts {
	accounts.mu.Lock()
	all := make([]*account, 0, len(accounts.of))
	for _, a := range accounts.of {
		all = append(all, a)
	}
	accounts.mu.Unlock()
	out := map[string][2]minuteCounts{}
	for _, a := range all {
		a.mu.Lock()
		for project, c := range a.charged {
			minute, hour := c.sums(now)
			sum := out[project]
			sum[0].add(minute)
			sum[1].add(hour)
			out[project] = sum
		}
		a.mu.Unlock()
	}
	return out
}

// minuteCounts are a project's counts in one minute, or summed over more.
type minuteCounts struct {
	minute                  int64 // Unix minutes
	calls, series, refusals int64
	// billed are the series the reads are billed for: each call's series,
	// or one for a call that returned none.
	billed int64
}

func (m *minuteCounts) add(o minuteCounts) {
	m.calls += o.calls
	m.series += o.series
	m.refusals += o.refusals
	m.billed += o.billed
}

// chargedCounts are the counts of a project charged, a minute each, the
// last hour's.
type chargedCounts struct {
	minutes [60]minuteCounts
}

func (c *chargedCounts) at(now time.Time) *minuteCounts {
	minute := now.Unix() / 60
	m := &c.minutes[minute%60]
	if m.minute != minute {
		*m = minuteCounts{minute: minute}
	}
	return m
}

// sums are the counts of the last minute, and of the last hour.
func (c *chargedCounts) sums(now time.Time) (minute, hour minuteCounts) {
	current := now.Unix() / 60
	for _, m := range c.minutes {
		if m.minute <= current-60 || m.minute > current {
			continue
		}
		hour.add(m)
		if m.minute == current {
			minute = m
		}
	}
	return minute, hour
}

// collectorCount is the count of a family of a collector
// (fetch.RequestType.Counts).
func collectorCount(collector, family string) float64 {
	accounts.mu.Lock()
	a := accounts.of[collector]
	accounts.mu.Unlock()
	if a == nil {
		return 0
	}
	switch family {
	case "http_exporter_gcpmonitoring_calls_total":
		return float64(a.calls.Load())
	case "http_exporter_gcpmonitoring_refused_calls_total":
		return float64(a.refused.Load())
	case "http_exporter_gcpmonitoring_series_returned_total":
		return float64(a.series.Load())
	case "http_exporter_gcpmonitoring_failed_reads_total":
		return float64(a.unread.Load())
	case "http_exporter_gcpmonitoring_duplicate_series_total":
		return float64(a.duplicates.Load())
	case "http_exporter_gcpmonitoring_dropped_series_total":
		return float64(a.dropped.Load())
	}
	return 0
}
