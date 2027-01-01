package allocator

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// sourceState is a running discovery source and what it last found.
type sourceState struct {
	spec  sourceSpec
	limit int
	// cancel stops its refresh loop; nil while none runs.
	cancel context.CancelFunc
	// files is what a file_sd source keeps of its files between refreshes.
	files discovery.Files
	// The rest is guarded by Allocator.dmu. found is the last good answer
	// and ok says there is one: a source that never answered has no
	// targets, and one that fails keeps those of its last good answer.
	// hold sets it, with groups, found as target groups, and digest, the
	// digest of those: worked out once here, and not each time the snapshot
	// is asked for or the inputs are expanded.
	found  []discovered
	groups []TargetGroup
	digest string
	ok     bool
	// endpoints are an observer's, which found encodes.
	endpoints []discovery.Endpoint
	// lastErr is the text of its failure since its last answer, "" after
	// an answer, as the status shows it, and failure the failure in force,
	// logged once while it stays the same.
	lastErr   string
	failure   fetch.FailureOnce
	successes uint64
	failures  uint64
	lastGood  time.Time
	// refreshed is when the source was last asked here, or its targets
	// last taken from the leader's snapshot, whatever came of it, and
	// fromSnapshot says what the source holds came from the snapshot.
	refreshed    time.Time
	fromSnapshot bool
	// leaderRefresh is how often the leader asks the source, as its last
	// snapshot taken said, 0 when it said none.
	leaderRefresh time.Duration
	// otherVersion says the leader's last snapshot held the observer's
	// endpoints in a format of another version, which was not taken.
	otherVersion bool
}

// interval is how often what the source holds is renewed. When it came from
// the leader's snapshot and the snapshot said one, it is the leader's
// interval, since the leader is who asks it then, whatever this instance's
// own settings of it say. Otherwise it is the source's own.
func (s *sourceState) interval() time.Duration {
	if s.fromSnapshot && s.leaderRefresh > 0 {
		return s.leaderRefresh
	}
	return s.spec.cfg.refresh()
}

// hold makes found what the source found.
func (s *sourceState) hold(found []discovered) {
	s.found, s.ok = found, true
	s.groups = discovery.GroupsOf(found)
	s.digest = groupsDigest(s.groups)
}

// groupsDigest names groups by what they hold.
func groupsDigest(groups []TargetGroup) string {
	text, _ := json.Marshal(groups)
	return allocapi.Generation(map[string]string{"groups": string(text)})
}

// fetch asks the source once; logger takes what is logged on the way.
func (s *sourceState) fetch(ctx context.Context, logger *slog.Logger) ([]discovered, error) {
	d := &s.spec.cfg
	switch {
	case d.observer:
		return observe(ctx, d, &s.files, s.limit, logger)
	default:
		return discovery.Refresh(ctx, &d.DiscoverySource, &s.files, d.refresh(), d.timeout(), s.limit, logger)
	}
}

// syncSources makes the sources run those of in. A source whose owner and
// configuration stay keeps running, with what it found. One no longer in in
// stops, and a new one starts. A new source may replace one of the same
// kinds, owner and name, a source whose settings a reload changed. It then
// starts with what the old one found, and with its counts. So its targets
// stay in force until it answers itself, rather than leaving every share
// and coming back a refresh later. Any other new source starts with nothing
// found. Called under reloadMu.
func (a *Allocator) syncSources(in *Inputs) {
	a.dmu.Lock()
	defer a.dmu.Unlock()
	want := map[string]bool{}
	for _, spec := range in.sources {
		want[spec.key] = true
	}
	replaced := map[string]*sourceState{}
	for key, s := range a.sources {
		if !want[key] {
			if s.cancel != nil {
				s.cancel()
			}
			delete(a.sources, key)
			replaced[s.spec.identity()] = s
		}
	}
	for _, spec := range in.sources {
		if a.sources[spec.key] != nil {
			continue
		}
		limit := spec.cfg.MaxTargets
		if limit == 0 {
			limit = a.maxDiscovered
		}
		s := &sourceState{spec: spec, limit: limit}
		if old := replaced[spec.identity()]; old != nil {
			// The failure text is left behind: the new settings' first
			// failure is logged, even one of the same text.
			s.found, s.ok, s.endpoints = old.found, old.ok, old.endpoints
			s.groups, s.digest = old.groups, old.digest
			s.successes, s.failures, s.lastGood = old.successes, old.failures, old.lastGood
			s.refreshed, s.fromSnapshot, s.leaderRefresh = old.refreshed, old.fromSnapshot, old.leaderRefresh
		}
		a.sources[spec.key] = s
		if a.discovering.Load() {
			a.startSource(s)
		}
	}
	// The gcp_projects sources' tokens are shared by key file
	// (fetch.SharedGCPTokens) while a source names it.
	files := map[string]bool{}
	for _, spec := range in.sources {
		if g := spec.cfg.GCPProjects; g != nil {
			files[g.CredentialsFile] = true
		}
	}
	fetch.ForgetSharedGCPTokens(discovery.GCPReadOnlyScope, func(file string) bool { return files[file] })
}

// identity is what stays of a source whose settings change: the kind of
// its owner, the owner, its own kind and its name.
func (s sourceSpec) identity() string {
	return s.kind + "/" + s.owner + "/" + s.cfg.kind() + "/" + s.cfg.Name
}

// StartDiscovery starts a refresh loop for every discovery source, and for
// every source a reload adds later, each asking its source at once and then
// every refresh_interval. BeginShutdown stops them. An instance among peers
// (UsePeers) does not call it: RunPeers starts and stops the loops as the
// instance comes to lead and stops leading.
func (a *Allocator) StartDiscovery() {
	a.setDiscovering(true)
	a.awaitFirstAnswers(0)
}

// awaitFirstAnswers makes the first member list wait for every discovery
// source's first answer, or first failure, for at most the longest of their
// timeouts, plus extra, after the start: an ask ends within its source's
// timeout, and a follower hears of the leader's sources within extra
// (RunPeers). The allocator keeps nothing on disk, so a restarted one
// knows nothing of what its sources found; serving before they answer
// would take their targets from every bundle and service discovery answer
// until they do. Once the list has formed, it does nothing.
func (a *Allocator) awaitFirstAnswers(extra time.Duration) {
	heard, longest := a.sourcesAnswered()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.settled {
		return
	}
	a.awaitSources, a.sourcesHeard, a.sourcesWait = true, heard, max(a.sourcesWait, longest+extra)
	a.update()
}

// noteSourcesHeard tells the first member list's wait that a source was
// asked, or taken from a leader's snapshot.
func (a *Allocator) noteSourcesHeard() {
	heard, _ := a.sourcesAnswered()
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.awaitSources || a.settled || a.sourcesHeard == heard {
		return
	}
	a.sourcesHeard = heard
	a.update()
}

// sourcesAnswered says whether every source has been asked, or taken from
// a leader's snapshot, whatever came of it, and the longest of their
// timeouts.
func (a *Allocator) sourcesAnswered() (bool, time.Duration) {
	a.dmu.Lock()
	defer a.dmu.Unlock()
	heard, longest := true, time.Duration(0)
	for _, s := range a.sources {
		heard = heard && !s.refreshed.IsZero()
		longest = max(longest, s.spec.cfg.timeout())
	}
	return heard, longest
}

// holdsEverySource says whether every source has targets here: what it last
// found, or what a snapshot held of it.
func (a *Allocator) holdsEverySource() bool {
	a.dmu.Lock()
	defer a.dmu.Unlock()
	for _, s := range a.sources {
		if !s.ok {
			return false
		}
	}
	return true
}

// setDiscovering starts the refresh loops, or stops them, keeping what the
// sources found. Stopping them also stops the loops a follower runs of
// sources the leader lacks; its next snapshot starts them again. After
// BeginShutdown it does nothing.
func (a *Allocator) setDiscovering(on bool) {
	if a.discovering.Load() == on {
		// As at nearly every round of the peers, which then waits for no
		// source's answer being taken.
		return
	}
	a.dmu.Lock()
	defer a.dmu.Unlock()
	if a.discoveryStopped || a.discovering.Load() == on {
		return
	}
	a.discovering.Store(on)
	for _, s := range a.sources {
		switch {
		case on:
			// A follower may already ask a source the leader lacks
			// (takeSnapshot).
			if s.cancel == nil {
				a.startSource(s)
			}
		case s.cancel != nil:
			s.cancel()
			s.cancel = nil
		}
	}
}

// stopDiscovery stops every refresh loop.
func (a *Allocator) stopDiscovery() {
	a.dmu.Lock()
	defer a.dmu.Unlock()
	a.discovering.Store(false)
	a.discoveryStopped = true
	for _, s := range a.sources {
		if s.cancel != nil {
			s.cancel()
			s.cancel = nil
		}
	}
}

// startSource starts s's refresh loop. Called under dmu.
func (a *Allocator) startSource(s *sourceState) {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() {
		for {
			found, err := a.askSource(ctx, s)
			// The answer is taken and put in force under reloadMu, as a
			// snapshot is served (snapshotOf), so no snapshot holds what a
			// source found without the targets it moved draining.
			a.reloadMu.Lock()
			if a.takeAnswer(ctx, s, found, err) {
				a.applyDiscoveryLocked()
			}
			a.reloadMu.Unlock()
			a.noteSourcesHeard()
			timer := time.NewTimer(s.spec.cfg.refresh())
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

// askSource asks s once.
func (a *Allocator) askSource(ctx context.Context, s *sourceState) ([]discovered, error) {
	attrs := []any{"kind", s.spec.kind, "owner", s.spec.owner, "source", s.spec.cfg.Name}
	return s.fetch(ctx, a.logger.With(attrs...))
}

// takeAnswer takes s's answer, found or err, and reports whether what it
// found changed.
func (a *Allocator) takeAnswer(ctx context.Context, s *sourceState, found []discovered, err error) bool {
	if ctx.Err() != nil {
		// Stopped meanwhile: the source is no longer in force.
		return false
	}
	a.dmu.Lock()
	defer a.dmu.Unlock()
	s.refreshed = a.clock.Now()
	if err != nil {
		a.sourceFailed(s, err)
		return false
	}
	a.sourceAnswered(s)
	s.successes++
	s.lastGood = s.refreshed
	s.fromSnapshot = false
	if s.ok {
		found = holdWeights(s.found, found, s.spec.weightLabel)
	}
	if s.ok && sameDiscovered(s.found, found) {
		return false
	}
	s.hold(found)
	if s.spec.kind == observerKind {
		// observe encoded them; they read back.
		s.endpoints, _ = endpointsOf(found)
	}
	return true
}

// sourceFailed counts a failure of s, an answer of its own or the
// leader's snapshot of it refused, and logs it once while it stays the
// same. Called under dmu.
func (a *Allocator) sourceFailed(s *sourceState, err error) {
	s.failures++
	s.lastErr = err.Error()
	if !s.failure.New(err) {
		return
	}
	attrs := []any{"kind", s.spec.kind, "owner", s.spec.owner, "source", s.spec.cfg.Name, "error", err}
	if s.ok {
		a.logger.Warn("a discovery source failed; the targets of its last good answer stay in force", attrs...)
	} else {
		a.logger.Warn("a discovery source failed and has never answered; it adds no targets until it does", attrs...)
	}
}

// sourceAnswered notes an answer of s taken, logging the end of a
// failure. Called under dmu.
func (a *Allocator) sourceAnswered(s *sourceState) {
	if s.failure.Ended() {
		a.logger.Info("a discovery source answers again", "kind", s.spec.kind, "owner", s.spec.owner, "source", s.spec.cfg.Name)
	}
	s.lastErr = ""
}

// sameDiscovered reports whether a and b are written alike in a snapshot,
// where a target of no labels and one of an empty set of them differ.
func sameDiscovered(a, b []discovered) bool {
	return slices.EqualFunc(a, b, func(x, y discovered) bool {
		return x.Address == y.Address && (x.Labels == nil) == (y.Labels == nil) && maps.Equal(x.Labels, y.Labels)
	})
}

// foundBySource is what every source that has answered found, by key.
func (a *Allocator) foundBySource() sourcesFound {
	a.dmu.Lock()
	defer a.dmu.Unlock()
	out := sourcesFound{targets: make(map[string][]discovered, len(a.sources)), digests: make(map[string]string, len(a.sources)), endpoints: map[string][]discovery.Endpoint{}}
	for key, s := range a.sources {
		if s.ok {
			out.targets[key], out.digests[key] = s.found, s.digest
			if s.spec.kind == observerKind {
				out.endpoints[key] = s.endpoints
			}
		}
	}
	return out
}

// sourcesFound is what the sources found, by source key: each one's
// targets, and an observer's endpoints, which its targets encode, decoded
// once as they were taken. digests are the digests of the targets
// (sourceState.hold), where they are known.
type sourcesFound struct {
	targets   map[string][]discovered
	digests   map[string]string
	endpoints map[string][]discovery.Endpoint
}

// applyDiscoveryLocked puts in force the input files in force with what
// the sources found now. Called under reloadMu.
func (a *Allocator) applyDiscoveryLocked() {
	if a.putInForce(a.base, true, nil) {
		a.logger.Info("discovered targets changed", a.currentInputs().logAttrs()...)
	}
}

func (a *Allocator) currentInputs() *Inputs {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.inputs
}

// putInForce puts base, with what the sources found added, in force, as a
// reload does. A static target that moves to another member is handed
// over, and one no longer there leaves every share at once. discovered says
// the change is one of the discovered targets. leader, when not nil, holds
// the drains of the leader's snapshot that the discovered targets come
// from. They are put in force in place of those the change would make here
// (takeDrains), even when the targets stay the same. It reports whether the
// inputs in force changed. Called under reloadMu.
func (a *Allocator) putInForce(base *Inputs, discovered bool, leader *peerSnapshot) bool {
	// Whatever comes of it: the fetches it wakes look at the snapshot once
	// reloadMu is free, when all of it is in force.
	defer a.noteSnapshot()
	in, skipped, checked := base.expand(a.foundBySource(), a.checked)
	a.checked = checked
	if text := strings.Join(skipped, "\n"); text != a.lastSkipped {
		a.lastSkipped = text
		if len(skipped) > 0 {
			shown := skipped
			if len(shown) > 10 {
				shown = shown[:10]
			}
			a.logger.Warn(fmt.Sprintf("%d discovered targets are left out", len(skipped)), "targets", shown)
		}
	}
	counts := a.noteFallbacks(in.fallbacks)
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, n := range counts {
		a.fallbacksTotal[key] += n
	}
	if in.outcomes != nil {
		for _, r := range in.outcomes.rules {
			a.ruleErrors[r.Name] += r.Errors
		}
		a.logRuleChanges(a.inputs, in)
	}
	same := a.inputs != nil && a.inputs.digest == in.digest
	if same && leader == nil {
		return false
	}
	old, now := a.inputs, a.clock.Now()
	if !same {
		a.inputs = in
		a.followUI(in)
		a.serving.Store(true)
	}
	if leader != nil {
		if !a.takeDrains(leader.Draining, now) && same {
			a.schedule()
			return false
		}
	} else {
		a.handOver(old, now, discovered)
	}
	a.rebuild()
	a.schedule()
	return !same
}

// sourceMetric is what /metrics shows of a source.
type sourceMetric struct {
	kind, owner, name   string
	found               int
	successes, failures uint64
	lastGood            time.Time
}

// sourceMetrics are the sources' sourceMetric, in order of kind, owner and
// name.
func (a *Allocator) sourceMetrics() []sourceMetric {
	a.dmu.Lock()
	defer a.dmu.Unlock()
	out := make([]sourceMetric, 0, len(a.sources))
	for _, s := range a.sources {
		found := 0
		if s.ok {
			found = len(s.found)
		}
		out = append(out, sourceMetric{kind: s.spec.kind, owner: s.spec.owner, name: s.spec.cfg.Name, found: found, successes: s.successes, failures: s.failures, lastGood: s.lastGood})
	}
	slices.SortFunc(out, func(x, y sourceMetric) int {
		return cmp.Or(cmp.Compare(x.kind, y.kind), cmp.Compare(x.owner, y.owner), cmp.Compare(x.name, y.name))
	})
	return out
}
