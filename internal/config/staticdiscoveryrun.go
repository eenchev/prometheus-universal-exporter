package config

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The exporter asks the sources of its static target file's
// discovered_targets itself (staticdiscovery.go). Each source is asked every
// refresh interval, from the moment the file that has it is put in force.
// An answer that differs from the source's last puts the file's targets in
// force again, with those the entries make of every source's last answer,
// as a reload of the static target file would, under the lock every reload
// takes. A failure keeps the source's last answer, as the allocator keeps
// it. A source that has not answered yet gives no targets.

// discoverySourceState is a source being asked.
type discoverySourceState struct {
	// entry is the inline entry the source is of, "" for an observer.
	key, entry string
	source     model.DiscoverySource
	// files is what a file_sd source keeps of its files between asks.
	files discovery.Files
	// next is when it is asked again, and running says it is being asked.
	next    time.Time
	running bool
	// found is its last answer, answered whether it gave one.
	found    []discovery.Target
	answered bool
	// lastErr is the text of its last failure, "" after an answer, and
	// failure the failure in force, logged once while it stays the same.
	lastErr             string
	failure             fetch.FailureOnce
	successes, failures uint64
	lastSuccess         time.Time
}

// staticDiscovery is the manager's sources, by key, and what the last
// expansion checked and left out.
type staticDiscovery struct {
	mu      sync.Mutex
	sources map[string]*discoverySourceState
	wake    chan struct{}
	// checks and skipped are the expansion's, read and written under the
	// manager's reloadMu.
	checks  discoveryChecks
	skipped string
	// pending is the rules' evaluation that made pendingFile, and
	// pendingLeftOut what its expansion left out, noted once that file is
	// in force (takePending) as leftOut.
	pendingFile    *model.StaticTargetFile
	pending        *ruleEvaluation
	pendingLeftOut []string
	leftOut        []string
	// rules is the last evaluation of the file's rules, and ruleErrors
	// counts each rule's failures over every evaluation, by name.
	rules      *ruleEvaluation
	ruleErrors map[string]uint64
}

// discoveryNow is the clock of the sources' schedule; a test sets it.
var discoveryNow = time.Now

// wakeDiscovery tells DiscoveryLoop the sources changed.
func (m *Manager) wakeDiscovery() {
	m.discovery.mu.Lock()
	if m.discovery.wake == nil {
		m.discovery.wake = make(chan struct{}, 1)
	}
	wake := m.discovery.wake
	m.discovery.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

// fileSource is a source of a static target file: its key, and the inline
// entry it is of, "" for an observer.
type fileSource struct {
	key, entry string
	*model.DiscoverySource
}

// fileSources are the sources of f's entries, then f's observers.
func fileSources(f *model.StaticTargetFile) []fileSource {
	var out []fileSource
	for i := range f.Discovered {
		e := &f.Discovered[i]
		for j := range e.Sources {
			out = append(out, fileSource{key: discoverySourceKey(e, &e.Sources[j]), entry: e.Name, DiscoverySource: &e.Sources[j]})
		}
	}
	for i := range f.Observers {
		out = append(out, fileSource{key: observerSourceKey(&f.Observers[i]), DiscoverySource: &f.Observers[i]})
	}
	return out
}

// syncDiscovery makes the sources asked those of f's entries: a source
// whose key f keeps goes on with what it found, a new one is asked at once,
// and one f no longer has is dropped. A new source of the same entry (or an
// observer), kind and name as one dropped, one whose settings the reload
// changed, starts with what that one found and its counts, as the
// allocator's does (syncSources): its targets stay in force until it
// answers itself. reloadMu is held.
func (m *Manager) syncDiscovery(f *model.StaticTargetFile) {
	sources := fileSources(f)
	m.discovery.mu.Lock()
	wanted := map[string]bool{}
	for _, s := range sources {
		wanted[s.key] = true
	}
	replaced := map[string]*discoverySourceState{}
	for key, s := range m.discovery.sources {
		if !wanted[key] {
			replaced[sourceIdentity(s.entry, &s.source)] = s
		}
	}
	kept := map[string]*discoverySourceState{}
	for _, source := range sources {
		s := m.discovery.sources[source.key]
		if s == nil {
			s = &discoverySourceState{key: source.key, entry: source.entry, source: *source.DiscoverySource, next: discoveryNow()}
			if old := replaced[sourceIdentity(source.entry, source.DiscoverySource)]; old != nil {
				// Its failure is left behind: the new settings' first
				// failure is logged, even one of the same text.
				s.found, s.answered = old.found, old.answered
				s.successes, s.failures, s.lastSuccess = old.successes, old.failures, old.lastSuccess
			}
		}
		kept[source.key] = s
	}
	changed := len(kept) != len(m.discovery.sources)
	for key := range kept {
		if m.discovery.sources[key] == nil {
			changed = true
		}
	}
	m.discovery.sources = kept
	m.discovery.mu.Unlock()
	if changed {
		m.wakeDiscovery()
	}
}

// sourceIdentity is what stays of a source whose settings change: its
// entry ("" for an observer), its kind and its name.
func sourceIdentity(entry string, d *model.DiscoverySource) string {
	return entry + "\x00" + discovery.Kind(d) + "\x00" + d.Name
}

// discovered is f with the targets its entries make of every source's last
// answer, checked against c, logging what is left out once while it stays
// the same. Its rules' evaluation is kept for the file it returns, and
// noted, in the self-metrics, the status and the logs, once that file is in
// force (install), not before: a reload may yet refuse it. reloadMu is held.
func (m *Manager) discovered(f *model.StaticTargetFile, c *model.Config) *model.StaticTargetFile {
	if f == nil || len(f.Discovered) == 0 && f.Rules == nil {
		return f
	}
	found := map[string][]discovery.Target{}
	byIdentity := map[string][]discovery.Target{}
	m.discovery.mu.Lock()
	for key, s := range m.discovery.sources {
		if s.answered {
			found[key] = s.found
			byIdentity[sourceIdentity(s.entry, &s.source)] = s.found
		}
	}
	m.discovery.mu.Unlock()
	// A source a reload changes, not yet synced, has what the source it
	// replaces found (syncDiscovery).
	for _, source := range fileSources(f) {
		if _, has := found[source.key]; !has {
			if old, had := byIdentity[sourceIdentity(source.entry, source.DiscoverySource)]; had {
				found[source.key] = old
			}
		}
	}
	out, skipped, checks := expandDiscovered(f, found, c, m.discovery.checks)
	rules, ruleSkipped := expandRules(f, out, found, c, m.discovery.checks, checks, nil)
	skipped = append(skipped, ruleSkipped...)
	m.discovery.checks = checks
	m.discovery.mu.Lock()
	m.discovery.pendingFile, m.discovery.pending, m.discovery.pendingLeftOut = out, rules, skipped
	m.discovery.mu.Unlock()
	if text := strings.Join(skipped, "; "); text != m.discovery.skipped {
		m.discovery.skipped = text
		for _, s := range skipped {
			m.logger.Warn("discovered target left out", "reason", s)
		}
	}
	return out
}

// DiscoveryLoop asks the sources of the static target file in force until
// ctx ends, each on its own refresh interval and each ask within its
// timeout, and puts the targets in force again when an answer changes.
func (m *Manager) DiscoveryLoop(ctx context.Context) {
	m.wakeDiscovery()
	m.discovery.mu.Lock()
	wake := m.discovery.wake
	m.discovery.mu.Unlock()
	var running sync.WaitGroup
	defer running.Wait()
	for {
		now := discoveryNow()
		next := now.Add(time.Hour)
		var due []*discoverySourceState
		m.discovery.mu.Lock()
		for _, s := range m.discovery.sources {
			switch {
			case s.running:
			case !now.Before(s.next):
				s.running = true
				due = append(due, s)
			case s.next.Before(next):
				next = s.next
			}
		}
		m.discovery.mu.Unlock()
		for _, s := range due {
			running.Go(func() { m.askSource(ctx, s) })
		}
		timer := time.NewTimer(next.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-wake:
			timer.Stop()
		}
	}
}

// askSource asks s once, keeps its answer, and puts the targets in force
// again when the answer is a change.
func (m *Manager) askSource(ctx context.Context, s *discoverySourceState) {
	limit := s.source.MaxTargets
	if limit == 0 {
		limit = DefaultMaxDiscoveredTargets
	}
	refresh, _ := discoveryRefresh(&s.source)
	var found []discovery.Target
	var err error
	if s.entry == "" {
		found, err = discovery.Observe(ctx, &s.source, &s.files, refresh, discoveryTimeout(&s.source), limit, m.logger)
	} else {
		found, err = discovery.Refresh(ctx, &s.source, &s.files, refresh, discoveryTimeout(&s.source), limit, m.logger)
	}
	if ctx.Err() != nil {
		return
	}
	m.discovery.mu.Lock()
	s.running = false
	s.next = discoveryNow().Add(refresh)
	current := m.discovery.sources[s.key] == s
	changed := false
	switch {
	case err != nil:
		s.failures++
		s.lastErr = err.Error()
		if s.failure.New(err) {
			if s.entry == "" {
				m.logger.Warn("observer failed; its last answer stays", "observer", s.source.Name, "error", err)
			} else {
				m.logger.Warn("discovery source failed; its last answer stays", "entry", s.entry, "source", s.source.Name, "error", err)
			}
		}
	default:
		s.successes++
		s.lastSuccess, s.lastErr = discoveryNow(), ""
		if s.failure.Ended() {
			if s.entry == "" {
				m.logger.Info("an observer answers again", "observer", s.source.Name)
			} else {
				m.logger.Info("a discovery source answers again", "entry", s.entry, "source", s.source.Name)
			}
		}
		changed = !s.answered || !slices.EqualFunc(s.found, found, func(a, b discovery.Target) bool {
			return a.Address == b.Address && mapsEqual(a.Labels, b.Labels)
		})
		s.found, s.answered = found, true
	}
	m.discovery.mu.Unlock()
	m.wakeDiscovery()
	if current && changed {
		m.rediscover()
	}
}

// rediscover puts the static target file in force again with what the
// sources last found, when that changes its targets.
func (m *Manager) rediscover() {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	f := m.StaticTargetFile()
	if f == nil || len(f.Discovered) == 0 && f.Rules == nil {
		return
	}
	out := m.discovered(f, m.Get())
	// Every key of a target counts: a rule's from_annotations or params can
	// change a target's collector, interval, path or parameters while its
	// name, address and labels stay the same.
	if reflect.DeepEqual(out.Targets, f.Targets) {
		// The same targets: the file in force stays, and its rules'
		// evaluation, of what the sources found now, is noted.
		m.noteRules(m.takePending(out))
		return
	}
	m.install(discoveryTrigger, nil, out)
}

// discoveryTrigger is what a change of the discovered targets is logged as,
// as a reload's trigger is. It is no reload: the reload status and its
// self-metrics leave it out.
const discoveryTrigger = "discovery"

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// discoveryHelp is the help of the discovery families: the
// discovered_targets entries' sources' and the observers'.
var discoveryHelp = map[string]string{
	"http_exporter_discovery_targets":                        "Targets each source of the static target file's discovered_targets last found.",
	"http_exporter_discovery_refreshes_total":                "Asks of each source of the static target file's discovered_targets, by result: success or failure.",
	"http_exporter_discovery_last_success_timestamp_seconds": "Unix time each source of the static target file's discovered_targets last answered; 0 for one that never has.",
	"http_exporter_observer_endpoints":                       "Endpoints each observer of the static target file last found, by type.",
	"http_exporter_observer_refreshes_total":                 "Asks of each observer of the static target file, by result: success or failure.",
	"http_exporter_observer_last_success_timestamp_seconds":  "Unix time each observer of the static target file last answered; 0 for one that never has.",
}

// discoveryMetric is a sample of a discovery family, its labels as name
// and value pairs.
func discoveryMetric(name string, kind model.MetricType, value float64, labels ...string) model.Metric {
	l := make(map[string]string, len(labels)/2)
	for i := 0; i+1 < len(labels); i += 2 {
		l[labels[i]] = labels[i+1]
	}
	return model.Metric{Name: name, Help: discoveryHelp[name], Type: kind, Value: value, Labels: l}
}

// sourceFamilies are the refreshes and last-success families of sources,
// named after prefix, each sample labelled with labels of its source.
func sourceFamilies(sources []*discoverySourceState, prefix string, labels func(*discoverySourceState) []string) (refreshes, last []model.Metric) {
	for _, s := range sources {
		l := labels(s)
		refreshes = append(refreshes,
			discoveryMetric(prefix+"refreshes_total", model.CounterMetricType, float64(s.failures), append(slices.Clone(l), "result", "failure")...),
			discoveryMetric(prefix+"refreshes_total", model.CounterMetricType, float64(s.successes), append(slices.Clone(l), "result", "success")...))
		at := 0.0
		if !s.lastSuccess.IsZero() {
			at = model.ScrapeTimestamp(s.lastSuccess)
		}
		last = append(last, discoveryMetric(prefix+"last_success_timestamp_seconds", model.GaugeMetricType, at, l...))
	}
	return refreshes, last
}

// DiscoveryMetrics renders the sources' state, one family at a time: the
// entries' sources by entry and source, then the observers by name and
// the rules (ruleMetricsLocked).
func (m *Manager) DiscoveryMetrics() []model.Metric {
	m.discovery.mu.Lock()
	defer m.discovery.mu.Unlock()
	var entries, observers []*discoverySourceState
	for _, s := range m.discovery.sources {
		if s.entry == "" {
			observers = append(observers, s)
		} else {
			entries = append(entries, s)
		}
	}
	slices.SortFunc(entries, func(a, b *discoverySourceState) int {
		return cmp.Or(strings.Compare(a.entry, b.entry), strings.Compare(a.source.Name, b.source.Name))
	})
	slices.SortFunc(observers, func(a, b *discoverySourceState) int { return strings.Compare(a.source.Name, b.source.Name) })
	var targets []model.Metric
	for _, s := range entries {
		targets = append(targets, discoveryMetric("http_exporter_discovery_targets", model.GaugeMetricType, float64(len(s.found)), "entry", s.entry, "source", s.source.Name))
	}
	refreshes, last := sourceFamilies(entries, "http_exporter_discovery_", func(s *discoverySourceState) []string {
		return []string{"entry", s.entry, "source", s.source.Name}
	})
	out := append(append(targets, refreshes...), last...)
	return append(out, m.ruleMetricsLocked(observers)...)
}
