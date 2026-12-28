// Package allocator is the target allocator, cmd/pue-allocator. It serves
// every exporter replica in allocator mode its configuration and its share of
// the static targets as one bundle. Through HTTP service discovery, it serves
// Prometheus the probe targets already pointed at a replica.
//
// Replicas make themselves known with heartbeats (allocapi.Heartbeat). The
// members whose heartbeats keep coming form the member list, which takes
// effect once it has held for the settle time. Every target is placed on one
// member of it by its weight and the members' capacities. The placement is
// rendezvous hashing weighted by capacity with bounded loads (placement.go),
// which with every weight and capacity alike is allocapi.Owner's. The
// allocator keeps nothing on disk: the same input files and the same
// heartbeats give the same bundles and the same answers, on a restarted
// allocator or on a second one beside it. See docs/ALLOCATOR.md.
package allocator

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/webguard"
)

// DefaultSettle is how long a changed member list has to hold before it
// takes effect: a replica restarting inside it comes back before anything
// moves, and keeps its share.
const DefaultSettle = 15 * time.Second

// DefaultMaxMembers is how many live members the allocator takes by default:
// a heartbeat may name any member, so without a bound each new name would
// add one, and with it a bundle to build and keep.
const DefaultMaxMembers = 1000

// Options are an Allocator's settings.
type Options struct {
	// Settle is how long a changed member list must hold before it takes
	// effect; 0 takes it at once.
	Settle time.Duration
	// MaxMembers is how many live members the allocator takes: a heartbeat
	// of a member it does not know is refused (ErrTooManyMembers) while
	// that many are live. 0 takes DefaultMaxMembers.
	MaxMembers int
	// Logger is where the allocator logs; slog's default when nil.
	Logger *slog.Logger
	// Clock is the allocator's time; the wall clock when nil. Tests give
	// one of their own.
	Clock Clock
	// HeartbeatInterval is how often the replicas are to heartbeat. Every
	// heartbeat reply says it. A member not heard from for
	// allocapi.MemberTTL of it is dropped. 0 takes
	// allocapi.DefaultHeartbeatInterval. The command line keeps it within
	// allocapi's bounds.
	HeartbeatInterval time.Duration
	// MaxDiscoveredTargets bounds the targets of one discovery source's
	// answer, for a source that sets no max_targets; 0 takes
	// DefaultMaxDiscoveredTargets.
	MaxDiscoveredTargets int
	// Address is --web.listen-address, Version and Revision are the build's,
	// and WatchInterval is --config.watch-interval (0 for files read once).
	// The status shows them (Status). The watch itself is the command's
	// (WatchLoop).
	Address, Version, Revision string
	WatchInterval              time.Duration
	// BalanceFactor is --allocation.balance-factor, how far above its fair
	// share a member's load may go (placement.go); 0 takes
	// DefaultBalanceFactor. The command line keeps it within
	// MinBalanceFactor and MaxBalanceFactor.
	BalanceFactor float64
	// SameVersion is --members.same-version: a replica whose version is
	// not Version is kept out of the member list (otherVersion).
	SameVersion bool
	// ShowGone is --web.show-gone, how long the status page's diagram draws
	// an exporter or an allocator instance after it went (gone.go); 0 draws
	// none.
	ShowGone time.Duration
	// SelfMetrics is --self-metrics.file's, SelfMetricsFile its
	// path: which groups /metrics publishes, and the OTLP export of them,
	// which the command runs.
	SelfMetrics     SelfMetricsConfig
	SelfMetricsFile string
	// RuntimeMetrics, when set, appends the process's go_ and process_
	// series to /metrics in the runtime group, in the text format.
	RuntimeMetrics func(b []byte) []byte
	// OTLPStatus, when set, is how the command's OTLP export of /metrics
	// goes, for the otlp group and the status page.
	OTLPStatus func() OTLPExportStatus
}

// Allocator holds the inputs in force, the members, the member list that
// allocation uses and the bundles made from them.
type Allocator struct {
	mu     sync.Mutex
	clock  Clock
	logger *slog.Logger
	settle time.Duration
	// allowedHosts is --web.allowed-hosts, set before Handler (server.go).
	allowedHosts *webguard.Hosts
	// heartbeatInterval is Options.HeartbeatInterval, and memberTTL the
	// member TTL of it.
	heartbeatInterval, memberTTL time.Duration
	// longestHeard is the longest interval a heartbeat said
	// (allocapi.Heartbeat.IntervalSeconds) before the first member list
	// formed: the longest that the instances its replica finds told it. It is
	// kept within allocapi's bounds. A heartbeat that says none has no say
	// (firstSettle).
	longestHeard time.Duration
	// firstHeard is when the first heartbeat came, the zero time before:
	// the instance had been found by then (firstSettle).
	firstHeard time.Time
	// maxMembers bounds the live members; full says a heartbeat was
	// refused for it since the last new member was taken, so the refusals
	// are logged once while the allocator stays full.
	maxMembers int
	full       bool
	// started is when the allocator began to listen for heartbeats: the
	// first member list takes effect no sooner than a heartbeat interval
	// after it, so every replica has been heard from by then.
	started time.Time
	inputs  *Inputs
	members map[string]*member
	// goneMembers are the members forgotten of late, by name, for the
	// status page's diagram alone (gone.go).
	goneMembers map[string]goneInstance
	// showGone is Options.ShowGone.
	showGone time.Duration
	// proposed are the live members, sorted, and proposedAt is when they last
	// changed. effective is the member list that allocation uses. It becomes
	// proposed once proposed has held for the settle time. settled says it
	// has been formed at least once; before that the allocator knows nothing
	// to answer with.
	proposed   []string
	proposedAt time.Time
	effective  []string
	settled    bool
	// awaitSources says the first member list waits for every discovery
	// source's first answer, or failure, here or in a leader's snapshot,
	// for at most sourcesWait after the start, once the sources are asked
	// (StartDiscovery, RunPeers). sourcesHeard says every one has been.
	// awaitLeader says it also waits, however long, for the instances to
	// have elected a leader, from when sourcesWait then runs
	// (awaitFirstLeader).
	awaitSources, sourcesHeard bool
	awaitLeader                bool
	sourcesWait                time.Duration
	// proposedCaps and effectiveCaps are the capacities of the members of
	// proposed and of effective, in their order, in thousandths. A capacity
	// is part of the member list. A change of one takes effect once it has
	// held for the settle time, as a member's coming or going does.
	proposedCaps, effectiveCaps []int64
	// balanceFactor is Options.BalanceFactor in thousandths, and plan is the
	// placement made last (planFor). heavy are the units, by key, that the
	// last placement found heavier than a fair share. They are logged once
	// while they stay so.
	balanceFactor int64
	plan          *placement
	heavy         map[string]bool
	// fallbacksTotal counts the discovered targets whose weight_label gave
	// no weight, as they begin to fall back. fallingBack are those of the
	// inputs in force. fallbackLogged are the sources and reasons logged, once
	// while any of their targets falls back. The last two change under
	// reloadMu, the counts under mu.
	fallbacksTotal map[fallbackKey]uint64
	// ruleErrors counts each discovery rule's failures over every
	// expansion, by rule (observers.go).
	ruleErrors     map[string]uint64
	fallingBack    map[weightFallback]bool
	fallbackLogged map[string]bool
	// draining are the static targets a member has lost and keeps for one
	// of the target's intervals, until the time they map to.
	draining map[drainKey]drain
	// drainSeq counts the drains' incarnations (renew).
	drainSeq uint64
	// bundles are the bundles of the effective members, and joining the
	// bundle of any other member: the configuration with no static
	// targets.
	bundles map[string]*allocapi.Bundle
	joining *allocapi.Bundle
	// collectorsOf are the collectors of the configuration that each recent
	// bundle generation carries. Service discovery uses them to route a probe
	// only to a member whose bundle has its collector. The generations kept
	// are those of the bundles held and those that live members report.
	collectorsOf map[string]map[string]bool
	// sharesOf are the static targets, by name, that each recent bundle
	// generation holds, kept for the same generations as collectorsOf. A
	// drain ends once the target's new owner reports a generation that
	// holds it (handedOver).
	sharesOf map[string]map[string]bool
	// changed is closed, and replaced, whenever a bundle changes, which
	// wakes the long polls waiting for one.
	changed chan struct{}
	// timer is the next wake (wake), and stopping is closed by
	// BeginShutdown.
	timer    Timer
	stopping chan struct{}
	stopped  bool
	// serving says the allocator has inputs, and leaving that it is
	// shutting down, for Ready: without mu, which a change of the inputs
	// holds for as long as it takes to put it in force. An instance that
	// answered its peers' checks only after that would be taken for one
	// that stopped answering, and the leader would move.
	serving, leaving atomic.Bool
	// built is what each bundle of bundles was made from, by member, so a
	// rebuild makes only those whose share or files changed (builtFrom).
	built map[string]builtFrom
	// refusals are the bundle generations each member last reported it
	// refused, so each refusal is logged once.
	refusals map[string]string
	// What /metrics counts.
	reloadsOK, reloadsFailed, memberChanges, membersRefused uint64
	// reloadMu serializes reloads; refusal is the refusal in force, so the
	// same refusal at every check is logged and counted once.
	reloadMu sync.Mutex
	refusal  fetch.FailureOnce
	// base are the input files in force, as read. inputs are base with the
	// discovered targets added (Inputs.expand). checked are the discovered
	// static targets last checked. lastSkipped is what the last expansion
	// left out, logged once while it stays the same. All three change under
	// reloadMu.
	base        *Inputs
	checked     map[string]checkedTarget
	lastSkipped string
	// dmu guards the discovery sources and what they found; it is taken
	// after mu or reloadMu, never before.
	dmu              sync.Mutex
	sources          map[string]*sourceState
	maxDiscovered    int
	discoveryStopped bool
	// discovering is changed under dmu, and read without it where a peer's
	// check or a round must not wait for a source's answer being taken.
	discovering atomic.Bool
	// snapshotNews is closed, and replaced, when the snapshot may have
	// changed (noteSnapshot), which wakes the followers' fetches held for
	// it. snapshotMu guards it alone.
	snapshotMu   sync.Mutex
	snapshotNews chan struct{}
	// id names the allocator's process, for an instance to know itself
	// among its peers; peers are those, nil without --peers.
	id string
	// otlpIdentity is what the instance's own metrics are sent as over OTLP
	// (OTLPResource), empty while they are not.
	otlpIdentity string
	peers        *peers
	// address, version, revision and watchInterval are Options'.
	address, version, revision string
	watchInterval              time.Duration
	// sameVersion is Options.SameVersion.
	sameVersion bool
	// selfMetrics, selfMetricsFile, runtimeMetrics and otlpStatus are
	// Options' (selfmetrics.go).
	selfMetrics     SelfMetricsConfig
	selfMetricsFile string
	runtimeMetrics  func(b []byte) []byte
	otlpStatus      func() OTLPExportStatus
}

type member struct {
	// capacity is what its last heartbeat said, within allocapi's bounds,
	// in thousandths.
	capacity  int64
	advertise string
	// staticTargetsPath is where the replica serves its static targets,
	// as its last heartbeat said (allocapi.Heartbeat).
	staticTargetsPath string
	lastSeen          time.Time
	generation        string
	shuttingDown      bool
	// instance and sequence are those of the last heartbeat applied, and
	// retired the instance before it, so a late heartbeat is known.
	instance, retired string
	sequence          uint64
	// retiredAt is when the process before the current one was replaced.
	// twiceAt is when a heartbeat of that process last came long enough
	// after that to be no late one (twice); two processes then heartbeat
	// under the one name. twiceLogged says this was logged, once while it lasts.
	retiredAt, twiceAt time.Time
	twiceLogged        bool
	// requestTypes are the request types its build includes, as its last
	// heartbeat said, nil when it said none; missingLogged are those of
	// the configuration's collectors it lacks, as last logged.
	requestTypes  []string
	missingLogged string
	// version is the build version its last heartbeat said, empty when it
	// said none; versionLogged is "other:" and the version last logged as
	// kept out for, empty while it is not (logKeptOut).
	version, versionLogged string
	// otlpIdentity is what its last heartbeat said its OTLP export is sent
	// as, empty when it said none.
	otlpIdentity string
	// results are how the last scrapes of its static targets went, as its
	// last heartbeat said, nil when it said none (results.go).
	results *memberResults
	// views are the parts of its views, as it last posted them with the
	// heartbeat of viewsSequence, nil before it did (exporterviews.go).
	views         map[string]allocapi.ViewPart
	viewsSequence uint64
}

// otherVersion reports whether m is kept out of the member list for its
// version: with --members.same-version, one that is not the allocator's,
// or that its heartbeats do not say.
func (a *Allocator) otherVersion(m *member) bool {
	return a.sameVersion && m.version != a.version
}

// maxVersionBytes bounds the version a heartbeat says that the allocator
// keeps, logs and shows.
const maxVersionBytes = 128

// keptVersion is the version a heartbeat says, as the allocator keeps it:
// none when it is longer than maxVersionBytes or holds a control character,
// which no build's version does.
func keptVersion(v string) string {
	if len(v) > maxVersionBytes || strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return ""
	}
	return v
}

// keptOut reports whether m, live or not, is kept out of the member list:
// its build lacks a type of the configuration's collectors, or it runs
// another version than the allocator's under --members.same-version.
func (a *Allocator) keptOut(m *member) bool {
	return len(a.missingTypes(m)) > 0 || a.otherVersion(m)
}

// missingTypes are the request types of the configuration's collectors
// that m's build lacks, sorted: such a member would refuse every bundle.
// None when its heartbeats do not say its types.
func (a *Allocator) missingTypes(m *member) []string {
	if m.requestTypes == nil || a.inputs == nil {
		return nil
	}
	var missing []string
	for _, t := range a.inputs.requestTypes {
		if !slices.Contains(m.requestTypes, t) {
			missing = append(missing, t)
		}
	}
	return missing
}

// requestTypesOf are the request types of collectors, sorted, each once. A
// configuration has a few at most, however many collectors it has, and every
// heartbeat looks at them for every member (missingTypes).
func requestTypesOf(collectors []model.Collector) []string {
	types := map[string]bool{}
	for i := range collectors {
		types[collectors[i].Request.Type] = true
	}
	return slices.Sorted(maps.Keys(types))
}

// twice reports whether two processes heartbeat as m. That is so when a
// heartbeat of the process the current one replaced came within the last
// member TTL, and more than a member TTL after it was replaced. No merely
// late heartbeat does that. Each of the two has the member's bundle and
// scrapes its share.
func (a *Allocator) twice(m *member, now time.Time) bool {
	return !m.twiceAt.IsZero() && now.Sub(m.twiceAt) <= a.memberTTL
}

type drainKey struct{ target, member string }

// drain is how long a member keeps a static target it has lost, and whether
// a change of the discovered targets moved it. A follower takes these drains
// from the leader's snapshot (takeDrains) rather than working them out. The
// leader puts its sources' answers in force one at a time, as they come, and
// a target that one answer moves drains. A follower that takes several
// answers at once would not see the target move at all, or would see it move
// from elsewhere.
//
// A drain ends one of the target's intervals after the target moved, once
// its new owner has it: the owner's heartbeats say a bundle in force whose
// share holds the target (handedOver). Until the new owner has it, the drain
// is put off a heartbeat interval at a time, up to limit, MaxHandoverWait
// after it would have ended; once it has it then, the drain ends one of the
// target's intervals later, by when the new owner has scraped it. A new owner that is slow to fetch its bundle, over a bad connection
// or past a backoff, or that refuses it, would otherwise leave the target
// scraped by no one once the old owner gives it up: a gap in its series.
type drain struct {
	until, limit time.Time
	discovered   bool
	// own is set on a drain of the leader's snapshot that this instance also
	// drained for a reason of its own. It is when its own drain would end.
	// The drain is the leader's, and the snapshot and its digest list it as
	// the leader's. Its own drain takes over when the leader's leaves the
	// snapshot.
	own time.Time
	// handed is when the new owner was first seen to have the target in
	// force, zero until then, and extended says the drain was put off past
	// its interval before that.
	handed   time.Time
	extended bool
	// incarnation names this drain's deadline as the instance that set it
	// does: a new one each time the drain is made, made again or put off
	// (renew). A follower takes the leader's with the drain, and the
	// snapshot's digest holds it, so a drain the leader ended and made
	// again for the same target and member between two fetches, which
	// ends later, is not taken for the one the follower holds. It stays
	// the same while the drain counts down.
	incarnation string
	// taken says the drain is the leader's, taken from its snapshot: one
	// this instance puts off keeps the leader's incarnation, so the two
	// digests still agree.
	taken bool
}

// MaxHandoverWait is how much longer than one of its intervals a static target
// that moved keeps draining on its old owner while its new owner does not
// have it in force (drain).
const MaxHandoverWait = 5 * time.Minute

// newDrain is a drain that ends at until, once the target's new owner has it.
func newDrain(until time.Time, discovered bool) drain {
	return drain{until: until, limit: until.Add(MaxHandoverWait), discovered: discovered}
}

// startDrain is a new drain of this instance's own that ends at until,
// once the target's new owner has it, of a new incarnation. Called under
// mu.
func (a *Allocator) startDrain(until time.Time, discovered bool) drain {
	d := newDrain(until, discovered)
	a.renew(&d)
	return d
}

// renew gives d, whose deadline this instance has just set, a new
// incarnation, unless it is the leader's. Called under mu.
func (a *Allocator) renew(d *drain) {
	if d.taken {
		return
	}
	a.drainSeq++
	d.incarnation = a.id[:min(len(a.id), 12)] + "-" + strconv.FormatUint(a.drainSeq, 10)
}

// New returns an allocator serving in.
func New(in *Inputs, opts Options) *Allocator {
	a := &Allocator{
		clock:             opts.Clock,
		logger:            opts.Logger,
		settle:            opts.Settle,
		heartbeatInterval: opts.HeartbeatInterval,
		maxMembers:        opts.MaxMembers,
		inputs:            in,
		members:           map[string]*member{},
		goneMembers:       map[string]goneInstance{},
		showGone:          opts.ShowGone,
		draining:          map[drainKey]drain{},
		bundles:           map[string]*allocapi.Bundle{},
		collectorsOf:      map[string]map[string]bool{},
		sharesOf:          map[string]map[string]bool{},
		changed:           make(chan struct{}),
		snapshotNews:      make(chan struct{}),
		stopping:          make(chan struct{}),
		refusals:          map[string]string{},
		sources:           map[string]*sourceState{},
		base:              in,
		maxDiscovered:     opts.MaxDiscoveredTargets,
		id:                newInstanceID(),
		address:           opts.Address,
		version:           opts.Version,
		revision:          opts.Revision,
		watchInterval:     opts.WatchInterval,
		sameVersion:       opts.SameVersion,
		selfMetrics:       opts.SelfMetrics,
		selfMetricsFile:   opts.SelfMetricsFile,
		runtimeMetrics:    opts.RuntimeMetrics,
		otlpStatus:        opts.OTLPStatus,
		balanceFactor:     factorMilli(opts.BalanceFactor),
		heavy:             map[string]bool{},
		fallbacksTotal:    map[fallbackKey]uint64{},
		ruleErrors:        map[string]uint64{},
	}
	if a.clock == nil {
		a.clock = realClock{}
	}
	if a.logger == nil {
		a.logger = slog.Default()
	}
	a.otlpIdentity = OTLPResource(a.selfMetrics.OTLP, a.id).Identity()
	if a.heartbeatInterval <= 0 {
		a.heartbeatInterval = allocapi.DefaultHeartbeatInterval
	}
	a.memberTTL = allocapi.MemberTTL(a.heartbeatInterval)
	if a.maxMembers <= 0 {
		a.maxMembers = DefaultMaxMembers
	}
	if a.maxDiscovered <= 0 {
		a.maxDiscovered = DefaultMaxDiscoveredTargets
	}
	a.started = a.clock.Now()
	a.proposedAt = a.started
	if in != nil {
		a.syncSources(in)
		a.inputs, _, a.checked = in.expand(sourcesFound{}, nil)
		a.serving.Store(true)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rebuild()
	a.schedule()
	return a
}

// ErrBadHeartbeat is the answer to a heartbeat that names no member, no
// address to probe it at, no instance or no sequence.
var ErrBadHeartbeat = errors.New("a heartbeat names its member, the host:port Prometheus sends its probes to, its instance and its sequence")

// ErrTooManyMembers is the answer to a heartbeat of a new member while the
// allocator has as many live members as it takes (Options.MaxMembers).
var ErrTooManyMembers = errors.New("the allocator has as many live members as --members.max allows")

// Heartbeat records hb and answers with the generation of the bundle the
// member is to have, or "" while the member list has not been formed. Some
// heartbeats are answered the same but change nothing: one older than the
// last applied of its member (allocapi.Heartbeat's Instance and Sequence),
// and one of a member shutting down that the allocator does not hold.
func (a *Allocator) Heartbeat(hb allocapi.Heartbeat) (allocapi.HeartbeatReply, error) {
	if err := checkHeartbeat(hb); err != nil {
		return allocapi.HeartbeatReply{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.settled && a.firstHeard.IsZero() {
		a.firstHeard = a.clock.Now()
	}
	if !a.settled && hb.IntervalSeconds != 0 {
		a.longestHeard = max(a.longestHeard, allocapi.ClampHeartbeatInterval(hb.IntervalSeconds))
	}
	m := a.members[hb.Member]
	if (m != nil && m.stale(hb)) || (m == nil && hb.ShuttingDown) {
		reply := a.replyLocked(hb.Member)
		// A heartbeat of the process that the member's current one replaced
		// is a late one for as long as a heartbeat may be on its way, and
		// the member TTL is longer than that. After that, the process is
		// alive: two exporters run under one name (as with two hosts of one
		// host name or a copied --allocator.member), each with the member's
		// bundle and each scraping its share. Both are told, and it is logged
		// once while it lasts.
		if now := a.clock.Now(); m != nil && hb.Instance == m.retired && !hb.ShuttingDown && now.Sub(m.retiredAt) > a.memberTTL {
			if !a.twice(m, now) {
				m.twiceLogged = false
			}
			m.twiceAt = now
			reply.SameName = true
			if !m.twiceLogged {
				m.twiceLogged = true
				a.logger.Warn("two exporters heartbeat under one member name: each has the member's bundle and scrapes its share of the static targets, and probes go to the one that started last; give each exporter a name of its own with --allocator.member", "member", hb.Member, "address", m.advertise, "other_address", hb.Advertise)
			}
		}
		return reply, nil
	}
	if m == nil {
		if n := a.liveCount(); n >= a.maxMembers {
			a.membersRefused++
			if !a.full {
				a.full = true
				a.logger.Warn("refusing the heartbeats of new members: the allocator has as many live members as --members.max allows; raise it, or find what sends heartbeats of new names", "member", hb.Member, "live_members", n, "max_members", a.maxMembers)
			}
			return allocapi.HeartbeatReply{}, fmt.Errorf("%w (%d); member %q is not taken until one of them stops heartbeating", ErrTooManyMembers, a.maxMembers, hb.Member)
		}
		a.full = false
		m = &member{}
		a.members[hb.Member] = m
		delete(a.goneMembers, hb.Member)
	}
	if m.instance != hb.Instance {
		m.retired, m.instance = m.instance, hb.Instance
		m.retiredAt, m.twiceAt, m.twiceLogged = a.clock.Now(), time.Time{}, false
		m.views, m.viewsSequence = nil, 0
	}
	// The first heartbeat that says so: the later ones of the same process
	// change nothing any more.
	leaves := hb.ShuttingDown && !m.shuttingDown && slices.Contains(a.effective, hb.Member)
	m.sequence = hb.Sequence
	m.advertise, m.lastSeen, m.generation, m.shuttingDown = hb.Advertise, a.clock.Now(), hb.Generation, hb.ShuttingDown
	m.capacity = allocapi.CapacityMilli(hb.Capacity)
	m.staticTargetsPath = linkablePath(hb.StaticTargetsPath)
	m.requestTypes = hb.RequestTypes
	m.version = keptVersion(hb.Version)
	m.otlpIdentity = keptOTLPIdentity(hb.OTLPIdentity)
	m.results = keptResults(hb.Results)
	switch {
	case hb.Refused == nil:
		// The replica keeps reporting a refusal until it puts a later
		// bundle in force, so one without is a refusal over: the next
		// one is news, even of the same generation.
		delete(a.refusals, hb.Member)
	case a.refusals[hb.Member] != hb.Refused.Generation:
		a.refusals[hb.Member] = hb.Refused.Generation
		// A replica whose build lacks a type of the configuration, or of
		// another version, may refuse it for that; update logs it is kept
		// out and why, so this would wrongly blame the configuration.
		if !a.keptOut(m) {
			a.logger.Warn("a replica refused its bundle and keeps its last good one; fix the configuration the allocator serves", "member", hb.Member, "generation", hb.Refused.Generation, "error", hb.Refused.Error)
		}
	}
	a.updateFor(leaves)
	reply := a.replyLocked(hb.Member)
	reply.SameName = a.twice(m, m.lastSeen)
	reply.Views = a.askViewsLocked(m)
	reply.OTLPShared = a.otlpSharedLocked(hb.Member, m, m.lastSeen)
	return reply, nil
}

// stale reports whether hb is older than the last heartbeat applied to m:
// of the same process and not counted past it, or of the process the
// current one replaced, which has ended.
func (m *member) stale(hb allocapi.Heartbeat) bool {
	if hb.Instance == m.instance {
		return hb.Sequence <= m.sequence
	}
	return hb.Instance == m.retired
}

// replyLocked is the answer to a heartbeat of member, which also tells the
// replica the heartbeat interval and the instance that answered.
func (a *Allocator) replyLocked(member string) allocapi.HeartbeatReply {
	reply := allocapi.HeartbeatReply{HeartbeatIntervalSeconds: a.heartbeatInterval.Seconds(), Instance: a.id}
	if m := a.members[member]; m != nil {
		reply.MissingRequestTypes = a.missingTypes(m)
		if a.otherVersion(m) {
			reply.RequiredVersion = a.version
		}
	}
	if b := a.bundleLocked(member); b != nil {
		reply.Generation = b.Generation
	}
	return reply
}

// Bundle is the bundle member is to have, and nil while the member list
// has not been formed: until then the allocator cannot tell a replica's
// share from nothing.
func (a *Allocator) Bundle(member string) *allocapi.Bundle {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bundleLocked(member)
}

func (a *Allocator) bundleLocked(member string) *allocapi.Bundle {
	if !a.settled {
		return nil
	}
	if b := a.bundles[member]; b != nil {
		return b
	}
	return a.joining
}

// changes is closed at the next change of any bundle.
func (a *Allocator) changes() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.changed
}

// Ready says the allocator serves: it has inputs, which it always has once
// made, and is not shutting down. It waits for no lock, so it answers while
// a change is being put in force.
func (a *Allocator) Ready() bool { return a.serving.Load() && !a.leaving.Load() }

// BeginShutdown makes /ready answer 503 and ends every long poll, so the
// HTTP server's graceful shutdown waits for none of them.
func (a *Allocator) BeginShutdown() {
	// Before the lock, so the peers hear of it though a change is being put
	// in force.
	a.leaving.Store(true)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopped {
		return
	}
	a.stopped = true
	a.stopDiscovery()
	close(a.stopping)
	if a.timer != nil {
		a.timer.Stop()
	}
}

// liveCount is how many members are live now. A member whose heartbeats
// stopped no longer counts once its TTL has run out, so it frees its place
// for a new one.
func (a *Allocator) liveCount() int {
	now := a.clock.Now()
	n := 0
	for _, m := range a.members {
		if a.live(m, now) {
			n++
		}
	}
	return n
}

// live reports whether m counts as a member at now: heard from within the
// member TTL, and not shutting down.
func (a *Allocator) live(m *member, now time.Time) bool {
	return !m.shuttingDown && now.Sub(m.lastSeen) < a.memberTTL
}

// logKeptOut logs, once each time it changes while m is live, why m is
// kept out of the member list (keptOut), and when it no longer is: its
// build lacks request types of the configuration's collectors, which would
// make it refuse its bundle, or it runs another version than the
// allocator's under --members.same-version.
func (a *Allocator) logKeptOut(name string, m *member, now time.Time) {
	if !a.live(m, now) {
		return
	}
	if text := strings.Join(a.missingTypes(m), ","); text != m.missingLogged {
		m.missingLogged = text
		if text != "" {
			a.logger.Error("a replica is kept out of the member list: its build lacks request types of the configuration's collectors, so it would refuse its bundle; build it with them (OPT_IN_REQUEST_TYPES for an opt-in type)", "member", name, "missing_request_types", text)
		} else {
			a.logger.Info("a replica's build has every request type of the configuration's collectors again; it is a member", "member", name)
		}
	}
	key := ""
	if a.otherVersion(m) {
		key = "other:" + m.version
	}
	if key != m.versionLogged {
		m.versionLogged = key
		if key != "" {
			a.logger.Error("a replica is kept out of the member list: its version is not the allocator's, and --members.same-version is on; run it at the allocator's version", "member", name, "version", m.version, "allocator_version", a.version)
		} else {
			a.logger.Info("a replica runs the allocator's version; it is a member again", "member", name, "version", m.version)
		}
	}
}

// forgettable reports whether the allocator lets go of the member name: it is
// not live and not in the member list. One shutting down is kept for the
// member TTL, though not live: a heartbeat it sent before, arriving late, is
// then known for what it is rather than taken as a new member's.
func (a *Allocator) forgettable(name string, m *member, now time.Time) bool {
	return !a.live(m, now) && !slices.Contains(a.effective, name) && now.Sub(m.lastSeen) >= a.memberTTL
}

// update brings the member list, the draining targets and the bundles up to
// the clock, and arranges the next wake. It is called under mu after
// every event: a heartbeat, a reload, a wake.
func (a *Allocator) update() { a.updateFor(false) }

// updateFor is update. handOver says that a member of the member list has just
// said that it is shutting down (handOverDue).
func (a *Allocator) updateFor(handOver bool) {
	now := a.clock.Now()
	var liveMembers []string
	for name, m := range a.members {
		a.logKeptOut(name, m, now)
		if a.live(m, now) && !a.keptOut(m) {
			liveMembers = append(liveMembers, name)
		} else if a.forgettable(name, m, now) {
			a.forgetMember(name, m, now)
		}
	}
	sort.Strings(liveMembers)
	caps := make([]int64, len(liveMembers))
	for i, name := range liveMembers {
		caps[i] = a.members[name].capacity
	}
	if !slices.Equal(liveMembers, a.proposed) || !slices.Equal(caps, a.proposedCaps) {
		a.proposed, a.proposedCaps, a.proposedAt = liveMembers, caps, now
	}
	rebuild, renewed := false, false
	if a.settleDue(now) || handOver && a.handOverDue() {
		a.takeEffect(now)
		rebuild, renewed = true, true
	}
	unconfirmed := 0
	for key, d := range a.draining {
		if d.handed.IsZero() {
			switch owner := a.ownerOf(key.target); {
			case owner == "" || owner == key.member:
				// Nobody to hand it to: dropped as dropStaleDrains does.
				d.until = now
			case a.handedOver(owner, key.target, now):
				d.handed = now
				if d.extended {
					// The new owner has it only now, past the drain's
					// interval: it scrapes it within one of its intervals
					// from now.
					d.until = now.Add(a.targetInterval(key.target))
					a.renew(&d)
					renewed = true
				}
			case now.Before(d.until):
			case now.Before(d.limit):
				// The new owner does not have it yet: drain on.
				d.until, d.extended = minTime(now.Add(a.heartbeatInterval), d.limit), true
				a.renew(&d)
				renewed = true
			default:
				unconfirmed++
			}
			a.draining[key] = d
		}
		if !now.Before(d.until) {
			delete(a.draining, key)
			rebuild = true
		}
	}
	// A member that the list just dropped is forgotten now, not at the next
	// heartbeat, which may never come.
	for name, m := range a.members {
		if a.forgettable(name, m, now) {
			a.forgetMember(name, m, now)
		}
	}
	if unconfirmed > 0 {
		a.logger.Warn("static targets that moved were given up by their old owners though their new owners never reported having them: their new owners cannot fetch or refuse their bundles, and the targets go unscraped until they do", "targets", unconfirmed, "waited", MaxHandoverWait)
	}
	if rebuild {
		a.rebuild()
	}
	if renewed {
		// A drain that only ended is no news: it ends on the followers by
		// their own clocks, and telling them would send each the whole
		// snapshot for it.
		a.noteSnapshot()
	}
	a.schedule()
}

// settleDue reports whether the proposed member list takes effect at now:
// it differs from the effective one, has held for the settle time, and, for
// the first one, is not empty and comes no sooner than firstSettle.
func (a *Allocator) settleDue(now time.Time) bool {
	if a.settled && a.proposedInEffect() {
		return false
	}
	if !a.settled && (len(a.proposed) == 0 || now.Before(a.firstSettle())) {
		return false
	}
	return !now.Before(a.proposedAt.Add(a.settle))
}

// handOverDue reports whether the proposed member list takes effect at once,
// without the settle time, because a member of the list in force has just said
// that it is shutting down. It does when another member is live to take the
// share. The one leaving keeps scraping its last bundle's share until it stops
// (allocclient.ShuttingDown), so the settle time would only leave the share
// unscraped from then on.
//
// The whole proposed list takes effect, with a member that joined less than
// the settle time ago. In a rollout, each new replica that is ready ends an
// old one. Without the new ones, the shares would go to the old replicas that
// are left, which leave next, and the last of them would be handed everything.
//
// When nobody else is live, there is nobody to hand the share to, and the
// list stays until another has held for the settle time. Replicas restarted
// all at once then form one list again when they are back, instead of the
// first one back taking every target.
func (a *Allocator) handOverDue() bool {
	return a.settled && len(a.proposed) > 0 && !a.proposedInEffect()
}

// firstSettle is the earliest time the first member list takes effect: the
// settle time or the instance's own heartbeat interval after the start,
// whichever is longer. It is also no sooner than the longest interval a
// replica heard from said, after the first heartbeat came.
//
// Suppose an instance starts with an interval shorter than the instances
// before it. Each replica hears it only at the replica's next lookup of the
// instances' addresses on the old interval after the instance could be
// found, which is later than its start. A headless Service lists it once it
// is ready, and the lookups see it later still. The first heartbeat comes
// once a replica found it. So by the old interval after that, every replica
// on the old interval has found it and heartbeated it at once.
//
// A replica says the longest interval the instances it finds said, not the
// shorter one it heartbeats at. So while an instance from before is found,
// every replica says the old interval, even one that started after this
// instance. The first list then waits for the others, rather than forming
// from those that happened to come first and changing as each of the rest
// arrives.
//
// A replica not told an interval yet (one that has just started) says none.
// The default it heartbeats at is no instance's and says nothing of how long
// the others take, so it does not count for the interval. Its heartbeat, like
// any, still says the instance can be found. It heartbeats again at once when
// the instances' answers tell it one. Replicas that started once no instance
// from before is found have none to learn the old interval from. Heard alone
// before this instance's own interval and the settle time have passed, they
// form the first list alone, and it changes as the others arrive.
//
// It also waits for the discovery sources (awaitFirstAnswers): a restarted
// allocator that formed its first list before they answered would serve
// bundles without their targets, which would leave every replica and
// come back once each source answers.
func (a *Allocator) firstSettle() time.Time {
	at := a.started.Add(max(a.settle, a.heartbeatInterval))
	if !a.firstHeard.IsZero() && a.firstHeard.Add(a.longestHeard).After(at) {
		at = a.firstHeard.Add(a.longestHeard)
	}
	if due := a.started.Add(a.sourcesWait); a.awaitSources && !a.sourcesHeard && due.After(at) {
		at = due
	}
	if a.awaitLeader && !a.sourcesHeard {
		// firstLeaderFound ends it; no clock does.
		at = a.clock.Now().Add(noLeaderYet)
	}
	return at
}

// proposedInEffect reports whether the proposed member list, with its
// capacities, is the effective one.
func (a *Allocator) proposedInEffect() bool {
	return slices.Equal(a.proposed, a.effective) && slices.Equal(a.proposedCaps, a.effectiveCaps)
}

// takeEffect makes the proposed member list the effective one. A static
// target that moves from a member still in the list keeps being that
// member's for one of its intervals, while its new owner already scrapes
// it, so its series has no gap.
func (a *Allocator) takeEffect(now time.Time) {
	before, was := a.effective, a.currentPlan()
	a.effective, a.effectiveCaps = slices.Clone(a.proposed), slices.Clone(a.proposedCaps)
	after, is := a.effective, a.currentPlan()
	if a.settled {
		a.memberChanges++
	}
	first := !a.settled
	a.settled = true
	if in := a.inputs; in != nil && in.Targets != nil && len(before) > 0 {
		for i := range in.Targets.Targets {
			t := &in.Targets.Targets[i]
			from, to := was.owner[in.shardKeys[i]], is.owner[in.shardKeys[i]]
			if from != to && slices.Contains(after, from) {
				a.draining[drainKey{t.Name, from}] = a.startDrain(now.Add(time.Duration(t.Interval)), false)
			}
		}
	}
	for key := range a.draining {
		if !slices.Contains(after, key.member) || a.ownerOf(key.target) == key.member {
			delete(a.draining, key)
		}
	}
	added, removed := difference(after, before), difference(before, after)
	if first {
		if a.awaitSources && !a.sourcesHeard {
			a.logger.Warn("member list formed before every discovery source answered; a source's targets are added once it does", "waited", a.sourcesWait)
		}
		a.logger.Info("member list formed", "members", after)
		return
	}
	a.logger.Info("member list changed", "members", after, "added", added, "removed", removed, "draining", len(a.draining))
}

// handOver handles a reload from old to the inputs in force. A static target
// that the reload moves to another member stays, for one of its intervals,
// in the share of the member that had it, as takeEffect does for a change of
// the member list: a changed shard_key moves a target as surely as a new
// member does. A target the new inputs no longer have drains nowhere, and
// neither does one that is back with the member draining it. discovered says
// the change is one of the discovered targets.
func (a *Allocator) handOver(old *Inputs, now time.Time, discovered bool) {
	in := a.inputs
	if a.settled && old != nil && old.Targets != nil && in.Targets != nil && len(a.effective) > 0 {
		before := a.planFor(old, a.effective, a.effectiveCaps)
		after := a.currentPlan()
		for i := range in.Targets.Targets {
			t := &in.Targets.Targets[i]
			j, ok := old.targetIndex[t.Name]
			if !ok {
				continue
			}
			was, is := before.owner[old.shardKeys[j]], after.owner[in.shardKeys[i]]
			if was != is {
				a.draining[drainKey{t.Name, was}] = a.startDrain(now.Add(time.Duration(t.Interval)), discovered)
			}
		}
	}
	a.dropStaleDrains()
}

// dropStaleDrains drops the draining targets the inputs in force no longer
// have, and those back with the member draining them.
func (a *Allocator) dropStaleDrains() {
	for key := range a.draining {
		if owner := a.ownerOf(key.target); owner == "" || owner == key.member {
			delete(a.draining, key)
		}
	}
}

// handedOver says the static target named target has reached owner, its new
// owner: the bundle that owner's heartbeats say is in force holds it.
func (a *Allocator) handedOver(owner, target string, now time.Time) bool {
	m := a.members[owner]
	return m != nil && a.live(m, now) && a.sharesOf[m.generation][target]
}

// targetInterval is the interval of the static target named name in the
// inputs in force, 0 when they have none of that name.
func (a *Allocator) targetInterval(name string) time.Duration {
	in := a.inputs
	if in == nil || in.Targets == nil {
		return 0
	}
	if i, ok := in.targetIndex[name]; ok {
		return time.Duration(in.Targets.Targets[i].Interval)
	}
	return 0
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// ownerOf is the effective member that owns the static target named name,
// "" when there is none.
func (a *Allocator) ownerOf(name string) string {
	in := a.inputs
	if in == nil || in.Targets == nil {
		return ""
	}
	i, ok := in.targetIndex[name]
	if !ok {
		return ""
	}
	return a.currentPlan().owner[in.shardKeys[i]]
}

// difference is what of a is not in b.
func difference(a, b []string) []string {
	out := []string{}
	for _, name := range a {
		if !slices.Contains(b, name) {
			out = append(out, name)
		}
	}
	return out
}

// schedule arranges the next wake: when a live member's TTL runs out, the
// proposed member list's settle time does, or a draining target's interval.
func (a *Allocator) schedule() {
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	if a.stopped {
		return
	}
	now := a.clock.Now()
	var next time.Time
	consider := func(at time.Time) {
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	for _, m := range a.members {
		// One shutting down is let go of then (forgettable).
		if at := m.lastSeen.Add(a.memberTTL); at.After(now) {
			consider(at)
		}
	}
	if !a.settled || !a.proposedInEffect() {
		if at := a.proposedAt.Add(a.settle); a.settled || len(a.proposed) > 0 {
			if !a.settled && at.Before(a.firstSettle()) {
				at = a.firstSettle()
			}
			consider(at)
		}
	}
	for _, d := range a.draining {
		consider(d.until)
	}
	if next.IsZero() {
		return
	}
	a.timer = a.clock.AfterFunc(max(next.Sub(now), 0), a.wake)
}

// wake is the timer's call.
func (a *Allocator) wake() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.stopped {
		a.update()
	}
}

// builtFrom is what a member's bundle was made from. The texts of the
// targets that a change leaves alone are the same strings, which compare by
// their addresses, so finding that a share did not change reads none of it.
type builtFrom struct {
	configFiles map[string]string
	head        string
	items       []string
	rate        float64
	bundle      *allocapi.Bundle
}

// rebuild brings the bundles up to the inputs, the effective member list and
// the draining targets, making again only those whose share or files
// changed, and wakes the long polls when one of them did.
func (a *Allocator) rebuild() {
	in := a.inputs
	if in == nil {
		return
	}
	// Made whatever the inputs hold, so a probe target too heavy for any
	// member is logged as the change is made (noteHeavy).
	plan := a.currentPlan()
	shares := map[string][]int{}
	if in.Targets != nil && len(a.effective) > 0 {
		for i := range in.Targets.Targets {
			owner := plan.owner[in.shardKeys[i]]
			shares[owner] = append(shares[owner], i)
		}
		for key := range a.draining {
			if i, ok := in.targetIndex[key.target]; ok {
				shares[key.member] = append(shares[key.member], i)
			}
		}
	}
	joining := a.bundleOf(builtFrom{configFiles: in.configFiles})
	changed := a.joining == nil || a.joining.Generation != joining.Generation || len(a.effective) != len(a.bundles)
	bundles, built := map[string]*allocapi.Bundle{}, map[string]builtFrom{}
	rates := a.rateSharesLocked()
	for i, name := range a.effective {
		share := shares[name]
		sort.Ints(share)
		share = slices.Compact(share)
		from := builtFrom{configFiles: in.configFiles, rate: rates[i]}
		if len(share) > 0 {
			from.head, from.items = in.static.headText, in.static.itemsAt(share)
		}
		if was, ok := a.built[name]; ok && was.rate == from.rate && was.head == from.head && slices.Equal(was.items, from.items) && maps.Equal(was.configFiles, from.configFiles) {
			from.bundle = was.bundle
		} else {
			from.bundle = a.bundleOf(from)
		}
		b := from.bundle
		bundles[name], built[name] = b, from
		if old := a.bundles[name]; old == nil || old.Generation != b.Generation {
			changed = true
		}
		if _, known := a.sharesOf[b.Generation]; !known {
			names := make(map[string]bool, len(share))
			for _, i := range share {
				names[in.Targets.Targets[i].Name] = true
			}
			a.sharesOf[b.Generation] = names
		}
	}
	a.bundles, a.built, a.joining = bundles, built, joining
	a.remember()
	if changed {
		close(a.changed)
		a.changed = make(chan struct{})
	}
}

// bundleOf is the bundle of from, the configuration and a share's static
// targets: without static-targets.yaml when the share is empty, since a
// static target file must hold a target. from.rate is the member's share of
// the rate of each rate_limits entry with share: cluster (rateSharesLocked);
// 0 without such an entry and for a joining member, whose bundle says none.
func (a *Allocator) bundleOf(from builtFrom) *allocapi.Bundle {
	files := make(map[string]string, len(from.configFiles)+1)
	maps.Copy(files, from.configFiles)
	if len(from.items) > 0 {
		files[allocapi.StaticTargetsFile] = renderShare(from.head, from.items)
	}
	if a.balanceFactor != factorMilli(DefaultBalanceFactor) {
		files[allocapi.AllocationFile] = allocationFile(a.balanceFactor)
	}
	if from.rate > 0 {
		files[allocapi.RateShareFile] = allocapi.RateShareText(from.rate)
	}
	b := &allocapi.Bundle{Files: files}
	b.Seal()
	return b
}

// rateSharesLocked are the members' shares of the cluster's rate limits,
// in a.effective's order: each one's weight as placed, static and probe,
// over the weight of every member, so a member's share follows the targets
// it scrapes. A member counts for a weight of at least 1, so one that holds
// none still has a share in its bundle, and does not take the whole rate.
// Before any target is placed, the shares are the members' capacities over
// the total; 0 for every one when there is none. They are 0 too when no
// entry has share: cluster: nearly every change of the targets changes every
// member's share, which would then make every bundle again for nothing.
func (a *Allocator) rateSharesLocked() []float64 {
	rates := make([]float64, len(a.effective))
	if !sharesRates(a.inputs.Config) {
		return rates
	}
	plan := a.currentPlan()
	if plan.total > 0 {
		var total int64
		for _, name := range a.effective {
			total += max(plan.load[name], milli)
		}
		for i, name := range a.effective {
			rates[i] = float64(max(plan.load[name], milli)) / float64(total)
		}
		return rates
	}
	var capacity int64
	for _, c := range a.effectiveCaps {
		capacity += c
	}
	for i := range rates {
		if capacity > 0 && i < len(a.effectiveCaps) {
			rates[i] = float64(a.effectiveCaps[i]) / float64(capacity)
		}
	}
	return rates
}

// sharesRates says the configuration has a rate_limits entry with share:
// cluster, whose rate the members share.
func sharesRates(cfg *model.Config) bool {
	if cfg == nil {
		return false
	}
	return slices.ContainsFunc(cfg.RateLimits, func(e model.HostRateLimit) bool { return e.Share == fetch.RateLimitShareCluster })
}

// remember notes the collectors of the bundles held, and forgets the
// generations neither held nor reported by a live member.
func (a *Allocator) remember() {
	keep := map[string]bool{a.joining.Generation: true}
	for _, b := range a.bundles {
		keep[b.Generation] = true
	}
	now := a.clock.Now()
	for _, m := range a.members {
		if a.live(m, now) && m.generation != "" {
			keep[m.generation] = true
		}
	}
	for generation := range keep {
		if _, known := a.collectorsOf[generation]; !known && a.isHeld(generation) {
			a.collectorsOf[generation] = a.inputs.collectors
		}
	}
	for generation := range a.collectorsOf {
		if !keep[generation] {
			delete(a.collectorsOf, generation)
		}
	}
	for generation := range a.sharesOf {
		if !keep[generation] {
			delete(a.sharesOf, generation)
		}
	}
}

func (a *Allocator) isHeld(generation string) bool {
	if a.joining.Generation == generation {
		return true
	}
	for _, b := range a.bundles {
		if b.Generation == generation {
			return true
		}
	}
	return false
}

// Reload reads the input files again and puts them in force when they
// changed and are accepted. Refused files leave the last good ones in
// force; a refusal is logged and counted once for as long as it stays the
// same. It reports whether the inputs in force changed.
func (a *Allocator) Reload(p Paths) bool {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()
	if s, err := takeSnapshot(p); err == nil && !a.refusal.Failing() && a.base != nil && a.base.digest == s.digest {
		return false
	}
	in, err := LoadInputs(p)
	if errors.Is(err, ErrChanged) {
		a.logger.Debug(err.Error() + "; they are read again at the next check")
		return false
	}
	if err != nil {
		if a.refusal.New(err) {
			a.mu.Lock()
			a.reloadsFailed++
			a.mu.Unlock()
			a.logger.Error("the allocator's input files were refused; the last good ones stay in force", "error", err)
		}
		return false
	}
	a.refusal.Ended()
	if a.base != nil && a.base.digest == in.digest {
		return false
	}
	a.base = in
	// What was checked was checked against the files in force before.
	a.checked = nil
	a.syncSources(in)
	a.putInForce(in, false, nil)
	a.mu.Lock()
	a.reloadsOK++
	a.mu.Unlock()
	a.logger.Info("input files reloaded", a.currentInputs().logAttrs()...)
	return true
}

// logAttrs describe the inputs in a log line.
func (in *Inputs) logAttrs() []any {
	static, probes := 0, 0
	if in.Targets != nil {
		static = len(in.Targets.Targets)
	}
	if in.Probes != nil {
		for i := range in.Probes.Jobs {
			probes += len(in.Probes.Jobs[i].Targets)
		}
	}
	return []any{"collectors", len(in.Config.Collectors), "collector_files", len(in.configFiles) - 1, "static_targets", static, "probe_targets", probes}
}

// LogAttrs describe the inputs in a log line, for the start's.
func (in *Inputs) LogAttrs() []any { return in.logAttrs() }

// WatchLoop reloads the inputs at every tick until done is closed.
func (a *Allocator) WatchLoop(done <-chan struct{}, ticks <-chan time.Time, p Paths) {
	for {
		select {
		case <-done:
			return
		case <-ticks:
			a.Reload(p)
		}
	}
}
