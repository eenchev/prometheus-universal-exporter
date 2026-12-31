package allocator

import (
	"bufio"
	"cmp"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// The status of an allocator instance is for people who have no Prometheus
// to ask, or who want it all on one page. It covers the instance itself, its
// peers and the leader, the members, how the targets are spread over them,
// and the discovery sources. StatusPath serves it as JSON, and the status
// page (statuspage.go) renders the same. It is built from what the allocator
// already keeps for its work and its metrics, so the page and /metrics never
// disagree.

// Status is the answer at StatusPath.
type Status struct {
	// GeneratedAt is when the status was taken, RFC 3339 in UTC.
	GeneratedAt string         `json:"generated_at"`
	Instance    InstanceStatus `json:"instance"`
	// Peers is nil without --peers.
	Peers *PeersStatus `json:"peers"`
	// Partial says the instance does not lead (a follower): it leaves
	// the members, the spread and the discovery sources to the leader, and
	// Members, Spread and Sources are nil.
	Partial bool `json:"partial"`
	// Follower is what a follower holds of its leader and serves on its
	// own, nil on the leader and without --peers (FollowerStatus).
	Follower *FollowerStatus `json:"follower,omitempty"`
	Members  *MembersStatus  `json:"members"`
	Spread   *SpreadStatus   `json:"spread"`
	// Scrapes is how the last scrapes of the static targets went, nil
	// without any and on a follower.
	Scrapes *ScrapesStatus `json:"scrapes,omitempty"`
	Sources []SourceStatus `json:"sources"`
	// Rules are the discovery rules of the input files, the static target
	// file's and then the probe targets file's, each with what it made at
	// the last expansion; none without them (observers.go).
	Rules []discovery.RuleStatus `json:"rules,omitempty"`
	// LeftOut is what the inputs in force left out of what the sources
	// found, a sentence each, with what reads as a credential masked.
	LeftOut []string `json:"left_out,omitempty"`
	// SharedRates are the rate_limits entries with share: cluster, each
	// with its whole rate and the share each member takes of it.
	SharedRates []SharedRate `json:"shared_rates,omitempty"`
	// SelfMetrics is what the instance publishes of itself: the groups of
	// /metrics and the OTLP export of them (selfmetrics.go).
	SelfMetrics *SelfMetricsStatus `json:"self_metrics"`
	// heard and heardSpread are a follower's own members, by the
	// heartbeats it receives, and how the targets it holds are spread over
	// them. Only the page's diagram has them (topologyOf): the status as
	// JSON leaves them to the leader, as Partial says.
	heard       *MembersStatus
	heardSpread *SpreadStatus
	// gone is what has gone of late and now when the status was taken, for
	// the page's diagram alone too (gone.go).
	gone     goneStatus
	showGone time.Duration
	now      time.Time
}

// SharedRate is a rate_limits entry with share: cluster: its whole rate,
// and each member's part of it, its capacity over the members' total.
type SharedRate struct {
	Name              string             `json:"name"`
	Hosts             []string           `json:"hosts"`
	RequestsPerSecond float64            `json:"requests_per_second"`
	Members           []SharedRateMember `json:"members"`
}

// SharedRateMember is a member's part of a SharedRate.
type SharedRateMember struct {
	Member            string  `json:"member"`
	Share             float64 `json:"share"`
	RequestsPerSecond float64 `json:"requests_per_second"`
}

// sharedRatesLocked are the entries of the configuration in force with
// share: cluster, as the members in effect share them.
func (a *Allocator) sharedRatesLocked() []SharedRate {
	if a.inputs == nil || a.inputs.Config == nil {
		return nil
	}
	rates := a.rateSharesLocked()
	var out []SharedRate
	for _, e := range a.inputs.Config.RateLimits {
		if e.Share != fetch.RateLimitShareCluster {
			continue
		}
		r := SharedRate{Name: e.Name, Hosts: e.Hosts, RequestsPerSecond: e.RateLimit.RequestsPerSecond, Members: []SharedRateMember{}}
		for i, m := range a.effective {
			if rates[i] > 0 {
				r.Members = append(r.Members, SharedRateMember{Member: m, Share: rates[i], RequestsPerSecond: rates[i] * e.RateLimit.RequestsPerSecond})
			}
		}
		out = append(out, r)
	}
	return out
}

// InstanceStatus is the instance answering.
type InstanceStatus struct {
	// Address is the instance's address among its peers when it is known, and
	// else its --web.listen-address. ID is its process's id (newInstanceID).
	Address  string `json:"address"`
	ID       string `json:"id"`
	Version  string `json:"version"`
	Revision string `json:"revision"`
	// StartedAt is when the instance started, RFC 3339 in UTC, and
	// UptimeSeconds how long ago.
	StartedAt     string  `json:"started_at"`
	UptimeSeconds float64 `json:"uptime_seconds"`
	// Ready is what /ready answers: false once the instance shuts down.
	Ready bool `json:"ready"`
	// WatchIntervalSeconds is --config.watch-interval, how often the input
	// files are read again for changes; 0 for files read once, at the
	// start.
	WatchIntervalSeconds float64 `json:"watch_interval_seconds"`
}

// PeersStatus is the instance's part among its peers.
type PeersStatus struct {
	// Role is leader or follower, or deciding while no instance leads, as
	// before the first round.
	Role string `json:"role"`
	// Leader is the leader's address, "self" while this instance leads
	// without knowing its own, "" while no instance leads.
	Leader string `json:"leader"`
	// ExpectedInstances are how many there should be (PeerOptions.Count),
	// and Quorum how many of them a leader needs live, itself included, 0
	// before the first round. HasQuorum says as many are live.
	ExpectedInstances int  `json:"expected_instances"`
	Quorum            int  `json:"quorum"`
	HasQuorum         bool `json:"has_quorum"`
	// Discovering says this instance asks its discovery sources, and
	// AddressKnown that it knows its own address.
	Discovering  bool `json:"discovering"`
	AddressKnown bool `json:"address_known"`
	// CheckIntervalSeconds, CheckTimeoutSeconds, FailureThreshold and
	// SnapshotTimeoutSeconds are the peers' timings (PeerOptions).
	CheckIntervalSeconds   float64 `json:"check_interval_seconds"`
	CheckTimeoutSeconds    float64 `json:"check_timeout_seconds"`
	FailureThreshold       int     `json:"failure_threshold"`
	SnapshotTimeoutSeconds float64 `json:"snapshot_timeout_seconds"`
	// LiveInstances are the live instances, this one included.
	LiveInstances int    `json:"live_instances"`
	LeaderChanges uint64 `json:"leader_changes"`
	// SnapshotAgeSeconds is pue_allocator_snapshot_age_seconds.
	// SnapshotTaken says the instance has fetched a snapshot.
	// HoldsLeaderState says it leads, or held what the leader's snapshot
	// holds after its last fetch.
	SnapshotAgeSeconds float64 `json:"snapshot_age_seconds"`
	SnapshotTaken      bool    `json:"snapshot_taken"`
	HoldsLeaderState   bool    `json:"holds_leader_state"`
	// SnapshotFailuresInARow are the fetches of the leader's snapshot that
	// failed since the last that did not.
	SnapshotFailuresInARow int    `json:"snapshot_failures_in_a_row"`
	CheckFailures          uint64 `json:"check_failures"`
	SnapshotFailures       uint64 `json:"snapshot_failures"`
	// Instances are every address of the peers, this instance's included,
	// in the order the leader is chosen by.
	Instances []PeerStatus `json:"instances"`
	// OTLPShared are the live instances, by address, that push their own
	// metrics over OTLP under one identity, a list for each identity that
	// more than one has.
	OTLPShared [][]string `json:"otlp_shared,omitempty"`
	// Metrics are the series of the peers' families in /metrics, as
	// /metrics has them.
	Metrics []MetricSample `json:"metrics"`
}

// PeerStatus is one address of the peers.
type PeerStatus struct {
	Address string `json:"address"`
	// Self says it is this instance, and Leader that it is the leader.
	Self   bool `json:"self"`
	Leader bool `json:"leader"`
	// Live says the instance answered and has not failed FailureThreshold
	// checks in a row since; this instance is always live.
	Live bool `json:"live"`
	// ID, Discovering and AddressKnown are the instance's last answer.
	ID           string `json:"id,omitempty"`
	Discovering  bool   `json:"discovering"`
	AddressKnown bool   `json:"address_known"`
	// LastCheck is when it was last checked, RFC 3339 in UTC, and
	// LastCheckAgeSeconds how long ago; "" and 0 for this instance.
	LastCheck           string  `json:"last_check,omitempty"`
	LastCheckAgeSeconds float64 `json:"last_check_age_seconds,omitempty"`
	// Failures are the checks in a row it failed.
	Failures int `json:"failures"`
	// CheckFailures are all the checks it failed since this instance
	// started, and LastFailure when the last of them did, RFC 3339 in UTC,
	// LastFailureAgeSeconds ago, for LastFailureError. BeforeFirstAnswer
	// says it had not yet answered this instance then, as one that is
	// starting has not.
	CheckFailures         uint64  `json:"check_failures"`
	LastFailure           string  `json:"last_failure,omitempty"`
	LastFailureAgeSeconds float64 `json:"last_failure_age_seconds,omitempty"`
	LastFailureError      string  `json:"last_failure_error,omitempty"`
	BeforeFirstAnswer     bool    `json:"last_failure_before_first_answer,omitempty"`
	// stoppedAge is, for the page's diagram, how many seconds ago it answered
	// that it is shutting down, when that was its last answer; stopped says so.
	stopped    bool
	stoppedAge float64
}

// Failing reports whether an instance failed its last check.
func (s *PeersStatus) Failing() bool {
	return slices.ContainsFunc(s.Instances, func(p PeerStatus) bool { return p.Failures > 0 })
}

// FailuresElsewhere are the failed checks of addresses that are not listed:
// those that left --peers, or another address of an instance listed.
func (s *PeersStatus) FailuresElsewhere() uint64 {
	n := s.CheckFailures
	for i := range s.Instances {
		n -= min(n, s.Instances[i].CheckFailures)
	}
	return n
}

// MetricSample is one series of /metrics and its value, as written there.
type MetricSample struct {
	Series string `json:"series"`
	Value  string `json:"value"`
}

// MembersStatus are the members the allocator knows.
type MembersStatus struct {
	// Formed says the member list has formed; before, no bundle and no
	// service discovery answer is served.
	Formed bool `json:"formed"`
	// InList are the members of the member list allocation uses, and Live
	// the live members.
	InList int `json:"in_list"`
	Live   int `json:"live"`
	// HeartbeatIntervalSeconds is --members.heartbeat-interval, and
	// MemberTTLSeconds how long a member is live after its last heartbeat,
	// three intervals.
	HeartbeatIntervalSeconds float64 `json:"heartbeat_interval_seconds"`
	MemberTTLSeconds         float64 `json:"member_ttl_seconds"`
	// SettleSeconds is --members.settle, how long a changed member list must hold
	// before targets move.
	SettleSeconds float64 `json:"settle_seconds"`
	// RequiredVersion is the allocator's version with
	// --members.same-version, which a member must run to be in the member
	// list; empty without it.
	RequiredVersion string `json:"required_version,omitempty"`
	// List is every member known, by id.
	List []MemberStatus `json:"list"`
	// OTLPShared are the live members that push over OTLP under one
	// identity (allocapi.Heartbeat's OTLPIdentity), a list of names for
	// each identity that more than one has.
	OTLPShared [][]string `json:"otlp_shared,omitempty"`
}

// MemberStatus is one member.
type MemberStatus struct {
	ID string `json:"id"`
	// Address is the host:port its heartbeats advertise, and
	// StaticTargetsPath where it serves its static targets, its status
	// page at it followed by /status, as its last heartbeat said.
	Address           string `json:"address"`
	StaticTargetsPath string `json:"static_targets_path,omitempty"`
	// LastHeartbeat is when its last heartbeat came, RFC 3339 in UTC, and
	// LastHeartbeatAgeSeconds how long ago.
	LastHeartbeat           string  `json:"last_heartbeat"`
	LastHeartbeatAgeSeconds float64 `json:"last_heartbeat_age_seconds"`
	// Late says it is live but its last heartbeat is more than one and a
	// half heartbeat intervals old: one is overdue, and it stops being
	// live when its TTL runs out.
	Late bool `json:"late"`
	// Live says it is heard from within the member TTL and not shutting
	// down; InList that it is in the member list.
	Live         bool `json:"live"`
	InList       bool `json:"in_list"`
	ShuttingDown bool `json:"shutting_down"`
	// SameName says another process heartbeats under the member's name
	// too: two exporters were given one name, and each scrapes the
	// member's share.
	SameName bool `json:"same_name,omitempty"`
	// Generation is the generation of the bundle it reports in force,
	// Current the one it is to have; UpToDate says they are the same.
	Generation string `json:"generation"`
	Current    string `json:"current"`
	UpToDate   bool   `json:"up_to_date"`
	// Refused is the generation of the last bundle it reported refusing,
	// while it reports it.
	Refused string `json:"refused,omitempty"`
	// MissingRequestTypes are the request types of the configuration's
	// collectors its build lacks, as its heartbeats say its types: while
	// there are any, it is kept out of the member list.
	MissingRequestTypes []string `json:"missing_request_types,omitempty"`
	// Version is the build version its heartbeats say, empty when they
	// say none. OtherVersion says it is kept out of the member list for
	// it: with --members.same-version, it is not the allocator's.
	Version      string `json:"version,omitempty"`
	OtherVersion bool   `json:"other_version,omitempty"`
	// Draining are the static targets it keeps for one of their intervals
	// after they moved to another member.
	Draining int `json:"draining"`
	// Capacity is the capacity its last heartbeat said, within the bounds
	// the allocator holds it to. CapacityInList is the one the member list
	// places by. A changed capacity becomes CapacityInList once it has held
	// for the settle time. It is 0 for a member not in the list.
	Capacity       float64 `json:"capacity"`
	CapacityInList float64 `json:"capacity_in_list,omitempty"`
}

// SpreadStatus is how the targets are spread over the members.
type SpreadStatus struct {
	// Members are the members of the member list, and any other live
	// member a probe is routed to, by id.
	Members []SpreadMember `json:"members"`
	// Total is the sum over the members, Average the same divided by their
	// number, and Imbalance the most a member has divided by Average: 1
	// for targets spread evenly, 0 when there are none.
	Total     SpreadCounts `json:"total"`
	Average   SpreadCounts `json:"average"`
	Imbalance SpreadCounts `json:"imbalance"`
	// TotalWeight is the members' weights added up, as Total adds up their
	// targets, and Capacity is their capacities added up. BalanceFactor is
	// --allocation.balance-factor. MaxLoadRatio is the highest LoadRatio of a
	// member: 1 for weight spread in proportion to capacity, 0 when there is
	// none. Overloaded counts the members that are overloaded.
	TotalWeight   SpreadCounts `json:"total_weight"`
	Capacity      float64      `json:"capacity"`
	BalanceFactor float64      `json:"balance_factor"`
	MaxLoadRatio  float64      `json:"max_load_ratio"`
	Overloaded    int          `json:"overloaded"`
	// Heavy are the units, the targets of one shard key, that weigh more
	// than the fair share of the member of the largest capacity: each fills
	// the member it is on, whatever the balance factor.
	Heavy []HeavyUnit `json:"heavy"`
	// Jobs are the probe jobs, in file order, each with how its targets
	// are spread: one column of the members' table each would not fit a
	// page beside a few jobs.
	Jobs []JobSpread `json:"jobs"`
	// Static are the static targets grouped by where they came from: first
	// the targets the file writes, then each discovered_targets entry's, in
	// file order. Each group has how its targets are spread over the member
	// list, as Jobs do. A static target and a probe target are told apart by
	// where each is, and a static target's origin by its row.
	Static []StaticSpread `json:"static"`
	// The targets of each kind, by whether the files write them or a
	// discovery source found them, and the sources that found them.
	StaticWritten    int      `json:"static_written"`
	StaticDiscovered int      `json:"static_discovered"`
	StaticSources    []string `json:"static_sources"`
	ProbeListed      int      `json:"probe_listed"`
	ProbeDiscovered  int      `json:"probe_discovered"`
	ProbeSources     []string `json:"probe_sources"`
}

// StaticSpread is the static targets of one origin and how they are spread
// over the member list. Entry is the discovered_targets entry that made them,
// or "" for those the file writes. The rest is as in a JobSpread, with
// Members counting the targets each member owns.
type StaticSpread struct {
	Entry string `json:"entry"`
	// Rule says Entry is a discovery rule, not a discovered_targets entry.
	Rule      bool        `json:"rule,omitempty"`
	Targets   int         `json:"targets"`
	Weight    float64     `json:"weight"`
	Members   []JobMember `json:"members"`
	Min       int         `json:"min"`
	Average   float64     `json:"average"`
	Max       int         `json:"max"`
	Imbalance float64     `json:"imbalance"`
	Uneven    bool        `json:"uneven"`
	Sources   []JobSource `json:"sources"`
	// Problems are the targets whose last scrape needs attention, of those
	// their members told of.
	Problems int `json:"problems"`
}

// SpreadMember is one member's targets.
type SpreadMember struct {
	Member string `json:"member"`
	SpreadCounts
	// Capacity is the capacity it is placed by: its capacity in the member
	// list, or, for a live member outside it that a probe is routed to,
	// its last heartbeat's.
	Capacity float64 `json:"capacity"`
	// Weight is its targets' weight, as SpreadCounts counts them: a static
	// target that moved weighs on its new owner, and on the member that
	// keeps it draining only in Draining.
	Weight SpreadCounts `json:"weight"`
	// FairShare is the weight it would have if the static and probe weight
	// of every member were spread in proportion to capacity: that weight
	// times its capacity over theirs. LoadRatio is its static and probe
	// weight over FairShare, or 0 when FairShare is 0. Overloaded says it is
	// above BalanceFactor, which only a unit too heavy for any member's room
	// causes.
	FairShare  float64 `json:"fair_share"`
	LoadRatio  float64 `json:"load_ratio"`
	Overloaded bool    `json:"overloaded"`
}

// HeavyUnit is a unit heavier than a fair share: the targets of one shard
// key, their weight together and the member they are on.
type HeavyUnit struct {
	ShardKey string  `json:"shard_key"`
	Weight   float64 `json:"weight"`
	Member   string  `json:"member"`
}

// SpreadCounts count a member's targets, or a sum, an average or an
// imbalance of them. Static is the static targets it owns, Draining those it
// keeps draining, Probe the probe targets service discovery routes to it, and
// Total all of them.
type SpreadCounts struct {
	Static   float64 `json:"static"`
	Draining float64 `json:"draining"`
	Probe    float64 `json:"probe"`
	Total    float64 `json:"total"`
}

// JobSpread is how one probe job's targets are spread over the members its
// probes are routed among (routing). Those are the members a target of the
// job can go to. So a member among them that gets none of the job's targets
// counts, with 0, where a member outside them would not.
type JobSpread struct {
	Job       string `json:"job"`
	Collector string `json:"collector"`
	// Targets are the job's targets, listed and discovered, and Weight
	// their weight.
	Targets int     `json:"targets"`
	Weight  float64 `json:"weight"`
	// Members are the members it is routed among, by id, each with the
	// targets routed to it; none while no member is live or the member
	// list has not formed.
	Members []JobMember `json:"members"`
	// Min, Average and Max are the fewest, the mean and the most targets
	// of a member of Members, and Imbalance is Max divided by Average: 1
	// for targets spread evenly, 0 when there are none.
	Min       int     `json:"min"`
	Average   float64 `json:"average"`
	Max       int     `json:"max"`
	Imbalance float64 `json:"imbalance"`
	// Uneven says Max is further above Average than hashing puts a
	// member's targets by chance (uneven): Imbalance alone says little of
	// a job of few targets, which hashing seldom spreads evenly.
	Uneven bool `json:"uneven"`
	// Sources are the job's discovery sources, in the order of the
	// status's; none for a job whose file lists every target.
	Sources []JobSource `json:"sources"`
}

// JobMember is the targets of a probe job routed to one member.
type JobMember struct {
	Member  string  `json:"member"`
	Targets int     `json:"targets"`
	Weight  float64 `json:"weight"`
}

// JobSource is one discovery source of a probe job, as SourceStatus has
// it.
type JobSource struct {
	Name   string `json:"name"`
	Type   string `json:"type"`
	Result string `json:"result"`
}

// uneven reports whether most, the most targets of a job that a member has,
// is further above the average of routed targets over members than hashing
// puts a member's targets by chance. It must be above by unevenTargets or
// more, and by unevenDeviations or more standard deviations of a member's
// count, which is binomial: √(routed × p × (1 − p)) with p = 1/members.
//
// Hashing spreads a few targets unevenly as often as not: 3 over 3 members
// are all on one member in one placement of nine. So a rule of the evenest
// split alone (Max half again as many as the targets over the members rounded
// up) marked 78% of random placements of 3 over 3 and 96% of 8 over 4.
//
// Of random placements, this rule marks none of 2 over 2 or 3 over 3, where
// no member can be 3 above the average. It marks 1.6% of 4 over 4, 1.7% of 8
// over 4, 0.4% of 6 over 3, 1.6% of 20 over 4, 1.1% of 100 over 4 and 1.8% of
// 1000 over 10. It never marks a member only one or two over the evenest
// split, since the average rounded up is less than one above the average. It
// marks every job of 4 targets or more over 4 members that has all of them on
// one member.
func uneven(most, routed, members int) bool {
	if members == 0 {
		return false
	}
	p := 1 / float64(members)
	above := float64(most) - float64(routed)*p
	return above >= unevenTargets && above >= unevenDeviations*math.Sqrt(float64(routed)*p*(1-p))
}

// unevenTargets and unevenDeviations are how far above the average a
// job's most must be for the job to be uneven (uneven).
const (
	unevenTargets    = 3
	unevenDeviations = 3
)

// SourceStatus is one discovery source.
type SourceStatus struct {
	Name string `json:"name"`
	// Kind is probe or static, Owner the probe job or discovered_targets
	// entry, and Type the source's kind, file_sd, http_sd, kubernetes,
	// dns_sd, gcp_projects, bacnet_who_is, opcua_find_servers or
	// solarman_scan. What is what it asks for, in a few words, its kind
	// first, as the exporter's status page says it (discovery.Describe).
	Kind  string `json:"kind"`
	Owner string `json:"owner"`
	Type  string `json:"type"`
	What  string `json:"what"`
	// Result is ok, failing (it keeps the targets of its last good answer)
	// or pending (it has not answered yet); Error is the last failure's
	// text while it fails, with what reads as a credential masked.
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
	// Found are the targets, or an observer's endpoints, of its last good
	// answer.
	Found int `json:"found"`
	// RefreshIntervalSeconds is how often it is asked: its refresh_interval,
	// or --discovery.refresh-interval for a source that sets none, or its
	// kind's default. For what a follower took from the leader's snapshot
	// (From snapshot), it is the leader's, since the leader asks it.
	RefreshIntervalSeconds float64 `json:"refresh_interval_seconds"`
	// LastRefresh is when it was last asked or taken from the leader's
	// snapshot, LastSuccess when that last succeeded, RFC 3339 in UTC, ""
	// for never.
	LastRefresh           string  `json:"last_refresh,omitempty"`
	LastRefreshAgeSeconds float64 `json:"last_refresh_age_seconds,omitempty"`
	LastSuccess           string  `json:"last_success,omitempty"`
	// From is own when what it holds is this instance's own discovery, snapshot
	// when it came from the leader's snapshot, "" before either.
	From string `json:"from,omitempty"`
	// WeightFallbacks are the targets it found whose owner's weight_label
	// gave no weight, which take the owner's weight.
	WeightFallbacks int `json:"weight_fallbacks"`
	// OtherVersion says the leader's last snapshot held an observer's
	// endpoints in another version's format, which this instance did not
	// take: it keeps what it held.
	OtherVersion bool `json:"other_version,omitempty"`
	// ReadBy are the rules that read an observer's endpoints, in file
	// order, each with its file: static or probe.
	ReadBy []discovery.RuleRef `json:"read_by,omitempty"`
}

// FollowerStatus is the part of a follower's status that its leader's page
// has not: what it holds of the leader's snapshot, and the exporters it
// hears from itself. Every exporter heartbeats every instance and fetches
// its bundle from any, and Prometheus asks any for service discovery; so a
// follower whose member list is shorter than the leader's, or which holds
// fewer targets, answers some of them differently.
type FollowerStatus struct {
	// Sources are the discovery sources of the input files, SourcesHeld
	// those whose targets this instance holds from the leader's snapshot,
	// and Targets how many targets those hold.
	Sources     int `json:"sources"`
	SourcesHeld int `json:"sources_held"`
	Targets     int `json:"targets"`
	// Own are the sources whose targets are of this instance's own discovery,
	// from when it led, and OwnTargets how many those hold: the page alone
	// says so.
	Own        int `json:"-"`
	OwnTargets int `json:"-"`
	// Members are those in this instance's own member list, and Live the
	// exporters whose heartbeats it hears; Formed says its list has formed.
	Members int  `json:"members"`
	Live    int  `json:"live"`
	Formed  bool `json:"formed"`
}

// Status is the status of the allocator now. An instance that does not lead
// (a follower) gives its own part and its peers' alone
// (Partial).
func (a *Allocator) Status() Status {
	now := a.clock.Now()
	s := Status{GeneratedAt: now.UTC().Format(time.RFC3339), now: now, showGone: a.ui.Load().GoneFor()}
	a.mu.Lock()
	ready := a.inputs != nil && !a.stopped
	s.Peers = a.peersStatusLocked(now)
	s.gone = a.goneLocked(now)
	s.Partial = s.Peers != nil && s.Peers.Role != "leader"
	fallbacks := map[string]int{}
	if s.Partial {
		s.heard, s.heardSpread = a.membersStatusLocked(now), a.spreadLocked()
		s.Follower = &FollowerStatus{Members: s.heard.InList, Live: s.heard.Live, Formed: s.heard.Formed}
	}
	if !s.Partial {
		s.Members = a.membersStatusLocked(now)
		s.Spread = a.spreadLocked()
		s.Scrapes = a.scrapesLocked(s.Members.List)
		s.SharedRates = a.sharedRatesLocked()
		if a.inputs != nil {
			for _, text := range a.inputs.leftOut {
				s.LeftOut = append(s.LeftOut, redact.Text(text))
			}
		}
		if a.inputs != nil {
			for _, f := range a.inputs.fallbacks {
				fallbacks[f.kind+"/"+f.owner+"/"+f.source]++
			}
		}
	}
	a.mu.Unlock()

	s.Instance = InstanceStatus{Address: a.address, ID: a.id, Version: a.version, Revision: a.revision,
		StartedAt: a.started.UTC().Format(time.RFC3339), UptimeSeconds: ageSeconds(now.Sub(a.started).Seconds()), Ready: ready,
		WatchIntervalSeconds: a.watchInterval.Seconds()}
	s.SelfMetrics = a.selfMetricsStatus(now, s.Peers)
	if s.Peers != nil {
		for _, c := range s.Peers.Instances {
			if c.Self {
				s.Instance.Address = c.Address
			}
		}
	}
	if s.Follower != nil {
		for _, src := range a.sourcesStatus(now) {
			s.Follower.Sources++
			switch src.From {
			case "snapshot":
				s.Follower.SourcesHeld++
				s.Follower.Targets += src.Found
			case "own":
				s.Follower.Own++
				s.Follower.OwnTargets += src.Found
			}
		}
	}
	if !s.Partial {
		s.Rules = a.rulesStatus()
		s.Sources = a.sourcesStatus(now)
		for i := range s.Sources {
			src := &s.Sources[i]
			src.WeightFallbacks = fallbacks[src.Kind+"/"+src.Owner+"/"+src.Name]
			if src.Kind != observerKind {
				continue
			}
			for _, r := range s.Rules {
				if slices.Contains(r.Observers, src.Owner) {
					src.ReadBy = append(src.ReadBy, discovery.RuleRef{Name: r.Name, File: r.File})
				}
			}
		}
		sourcesOfJobs(s.Spread, s.Sources)
	}
	return s
}

// ageSeconds is d, in seconds, to the millisecond, never below 0.
func ageSeconds(d float64) float64 {
	return max(float64(int64(d*1000))/1000, 0)
}

// whenAndAge is t, RFC 3339 in UTC, and how long before now it was, in
// seconds; "" and 0 for a t that never was.
func whenAndAge(t, now time.Time) (when string, age float64) {
	if t.IsZero() {
		return "", 0
	}
	return t.UTC().Format(time.RFC3339), ageSeconds(now.Sub(t).Seconds())
}

// membersStatusLocked is the members. Called under a.mu.
func (a *Allocator) membersStatusLocked(now time.Time) *MembersStatus {
	out := &MembersStatus{Formed: a.settled, List: []MemberStatus{},
		HeartbeatIntervalSeconds: a.heartbeatInterval.Seconds(), MemberTTLSeconds: a.memberTTL.Seconds(), SettleSeconds: a.settle.Seconds()}
	if a.settled {
		out.InList = len(a.effective)
	}
	if a.sameVersion {
		out.RequiredVersion = a.version
	}
	draining := map[string]int{}
	for key := range a.draining {
		draining[key.member]++
	}
	capsInList := make(map[string]int64, len(a.effective))
	for i, id := range a.effective {
		capsInList[id] = a.effectiveCaps[i]
	}
	for id, m := range a.members {
		capacityInList, inList := capsInList[id]
		ms := MemberStatus{ID: id, Address: m.advertise, StaticTargetsPath: m.staticTargetsPath, LastHeartbeat: m.lastSeen.UTC().Format(time.RFC3339),
			LastHeartbeatAgeSeconds: ageSeconds(now.Sub(m.lastSeen).Seconds()), Live: a.live(m, now),
			InList: a.settled && inList, ShuttingDown: m.shuttingDown, Generation: m.generation,
			Refused: a.refusals[id], MissingRequestTypes: a.missingTypes(m), Version: m.version, OtherVersion: a.otherVersion(m),
			Draining: draining[id], Capacity: float64(m.capacity) / milli}
		if ms.InList {
			ms.CapacityInList = float64(capacityInList) / milli
		}
		if b := a.bundleLocked(id); b != nil {
			ms.Current = b.Generation
		}
		ms.UpToDate = ms.Current != "" && ms.Generation == ms.Current
		ms.SameName = a.twice(m, now)
		ms.Late = ms.Live && now.Sub(m.lastSeen) > a.heartbeatInterval*3/2
		if ms.Live {
			out.Live++
		}
		out.List = append(out.List, ms)
	}
	sort.Slice(out.List, func(i, j int) bool { return out.List[i].ID < out.List[j].ID })
	out.OTLPShared = a.otlpGroupsLocked(now)
	return out
}

// spreadLocked is how the targets are spread over the members, as /metrics
// counts them, and their weights alike. A static target counts for its
// owner in the member list, and a probe target for the member service
// discovery routes it to. Called under a.mu.
func (a *Allocator) spreadLocked() *SpreadStatus {
	out := &SpreadStatus{Members: []SpreadMember{}, Jobs: []JobSpread{}, Heavy: []HeavyUnit{}, BalanceFactor: float64(a.balanceFactor) / milli, StaticSources: []string{}, ProbeSources: []string{}}
	loads := a.loadsLocked()
	out.Jobs = append(out.Jobs, loads.jobs...)
	out.Static = a.staticSpreadLocked()
	for _, s := range out.Static {
		if s.Entry == "" {
			out.StaticWritten += s.Targets
		} else {
			out.StaticDiscovered += s.Targets
		}
	}
	if in := a.inputs; in != nil && in.Probes != nil {
		for i := range in.Probes.Jobs {
			j := &in.Probes.Jobs[i]
			out.ProbeDiscovered += len(j.labelsOf)
			out.ProbeListed += len(j.Targets) - len(j.labelsOf)
		}
	}
	for _, name := range loads.names {
		l := loads.rows[name]
		r := SpreadMember{Member: name, Capacity: float64(l.capacity) / milli,
			SpreadCounts: SpreadCounts{Static: float64(l.static), Draining: float64(l.draining), Probe: float64(l.probe)},
			Weight:       SpreadCounts{Static: float64(l.staticWeight) / milli, Draining: float64(l.drainingWeight) / milli, Probe: float64(l.probeWeight) / milli},
			FairShare:    float64(l.fair) / milli, Overloaded: l.overloaded}
		r.Total = r.Static + r.Draining + r.Probe
		r.Weight.Total = r.Weight.Static + r.Weight.Draining + r.Weight.Probe
		if l.fair > 0 {
			r.LoadRatio = float64(l.staticWeight+l.probeWeight) / float64(l.fair)
		}
		out.Members = append(out.Members, r)
		out.Capacity += r.Capacity
		out.MaxLoadRatio = max(out.MaxLoadRatio, r.LoadRatio)
		if r.Overloaded {
			out.Overloaded++
		}
	}
	for _, h := range a.currentPlan().heavy {
		out.Heavy = append(out.Heavy, HeavyUnit{ShardKey: h.key, Weight: float64(h.weight) / milli, Member: h.member})
	}

	var most SpreadCounts
	for _, r := range out.Members {
		add := func(sum, top *float64, v float64) {
			*sum += v
			*top = max(*top, v)
		}
		add(&out.Total.Static, &most.Static, r.Static)
		add(&out.Total.Draining, &most.Draining, r.Draining)
		add(&out.Total.Probe, &most.Probe, r.Probe)
		add(&out.Total.Total, &most.Total, r.Total)
		out.TotalWeight.Static += r.Weight.Static
		out.TotalWeight.Draining += r.Weight.Draining
		out.TotalWeight.Probe += r.Weight.Probe
		out.TotalWeight.Total += r.Weight.Total
	}
	n := float64(len(out.Members))
	average := func(v float64) float64 {
		if n == 0 {
			return 0
		}
		return v / n
	}
	imbalance := func(top, sum float64) float64 {
		if avg := average(sum); avg > 0 {
			return top / avg
		}
		return 0
	}
	out.Average = SpreadCounts{Static: average(out.Total.Static), Draining: average(out.Total.Draining),
		Probe: average(out.Total.Probe), Total: average(out.Total.Total)}
	out.Imbalance = SpreadCounts{Static: imbalance(most.Static, out.Total.Static), Draining: imbalance(most.Draining, out.Total.Draining),
		Probe: imbalance(most.Probe, out.Total.Probe), Total: imbalance(most.Total, out.Total.Total)}
	return out
}

// memberLoad is one member's targets and their weight, in thousandths: those
// it owns, those it keeps draining, and the probes routed to it. It also has
// its capacity, its fair share of the static and probe weight of every
// member, and whether that weight is above the balance factor times it.
type memberLoad struct {
	static, draining, probe                   int
	staticWeight, drainingWeight, probeWeight int64
	capacity, fair                            int64
	overloaded                                bool
	// units are the weights of the units it holds, owned or routed to it,
	// by shard key. They tell a member over its bound by more than whole
	// units explain (overloaded) from one that holds a unit too heavy for
	// any member's room.
	units map[string]int64
}

// loads are every member's memberLoad, by name, and the names in order:
// the members of the member list, and any other live member a probe is
// routed to; and each probe job's spread, in file order.
type loads struct {
	rows  map[string]*memberLoad
	names []string
	jobs  []JobSpread
}

// loadsLocked works out loads from the placement, the draining targets
// and service discovery's routing, as the status, the metrics and a
// member's view count them. Called under a.mu.
func (a *Allocator) loadsLocked() loads {
	out := loads{rows: map[string]*memberLoad{}}
	plan := a.currentPlan()
	row := func(name string) *memberLoad {
		r := out.rows[name]
		if r == nil {
			r = &memberLoad{capacity: plan.capOf[name], units: map[string]int64{}}
			if _, in := plan.capOf[name]; !in {
				if m := a.members[name]; m != nil {
					r.capacity = m.capacity
				} else {
					r.capacity = milli
				}
			}
			out.rows[name] = r
		}
		return r
	}
	for _, name := range a.effective {
		row(name)
	}
	in := a.inputs
	if in != nil && len(a.effective) > 0 {
		for i := range in.shardKeys {
			r := row(plan.owner[in.shardKeys[i]])
			r.static++
			r.staticWeight += in.staticWeight(i)
			r.units[in.shardKeys[i]] += in.staticWeight(i)
		}
		for key := range a.draining {
			r := row(key.member)
			r.draining++
			if i, ok := in.targetIndex[key.target]; ok {
				r.drainingWeight += in.staticWeight(i)
			}
		}
	}
	if in != nil && in.Probes != nil {
		for i := range in.Probes.Jobs {
			j := &in.Probes.Jobs[i]
			js, owners, weights := a.jobSpreadLocked(j)
			// A job's targets count towards the members' rows once the
			// member list has formed, as the static targets do.
			if len(a.effective) > 0 {
				for _, m := range js.Members {
					r := row(m.Member)
					r.probe += m.Targets
					r.probeWeight += weights[m.Member]
				}
				for _, target := range j.Targets {
					if owner := owners[target]; owner != "" {
						row(owner).units[shardKeyOf(j, target)] += j.weightOfTarget(target)
					}
				}
			}
			out.jobs = append(out.jobs, js)
		}
	}
	for name := range out.rows {
		out.names = append(out.names, name)
	}
	sort.Strings(out.names)
	var total, capacity int64
	capOf := make(map[string]int64, len(out.names))
	for _, name := range out.names {
		r := out.rows[name]
		total += r.staticWeight + r.probeWeight
		capacity += r.capacity
		capOf[name] = r.capacity
	}
	bounds := boundsOf(out.names, capOf, capacity, total, a.balanceFactor)
	for _, name := range out.names {
		r := out.rows[name]
		r.fair = fairShare(total, r.capacity, capacity)
		r.overloaded = isOverloaded(r.staticWeight+r.probeWeight, bounds[name], r.units)
	}
	return out
}

// jobSpreadLocked is how j's targets are spread over the members it is
// routed among, the member each target is routed to, "" for none, and the
// weight routed to each member, in thousandths. Called under a.mu.
func (a *Allocator) jobSpreadLocked(j *ProbeJob) (JobSpread, map[string]string, map[string]int64) {
	out := JobSpread{Job: j.Name, Collector: j.shownCollector(), Targets: len(j.Targets), Members: []JobMember{}, Sources: []JobSource{}}
	pool := a.routing(j)
	owners := a.routeJob(j, pool)
	counts := make(map[string]int, len(pool))
	weights := make(map[string]int64, len(pool))
	var total int64
	for _, target := range j.Targets {
		w := j.weightOfTarget(target)
		total += w
		if owner := owners[target]; owner != "" {
			counts[owner]++
			weights[owner] += w
		}
	}
	out.Weight = float64(total) / milli
	for _, name := range pool {
		out.Members = append(out.Members, JobMember{Member: name, Targets: counts[name], Weight: float64(weights[name]) / milli})
	}
	if len(out.Members) == 0 {
		return out, owners, weights
	}
	routed := 0
	out.Min = out.Members[0].Targets
	for _, m := range out.Members {
		routed += m.Targets
		out.Min, out.Max = min(out.Min, m.Targets), max(out.Max, m.Targets)
	}
	out.Average = float64(routed) / float64(len(out.Members))
	if out.Average > 0 {
		out.Imbalance = float64(out.Max) / out.Average
		out.Uneven = uneven(out.Max, routed, len(out.Members))
	}
	return out, owners, weights
}

// sourcesOfJobs puts each probe job's discovery sources of sources in its
// spread.
func sourcesOfJobs(sp *SpreadStatus, sources []SourceStatus) {
	if sp == nil {
		return
	}
	// A rule's sources are its observers, of the job or the entry it is.
	feeds := func(kind, owner string, s SourceStatus) bool {
		if s.Kind == observerKind {
			return slices.Contains(s.ReadBy, discovery.RuleRef{Name: owner, File: kind})
		}
		return s.Kind == kind && s.Owner == owner
	}
	for i := range sp.Jobs {
		for _, s := range sources {
			if feeds("probe", sp.Jobs[i].Job, s) {
				sp.Jobs[i].Sources = append(sp.Jobs[i].Sources, JobSource{Name: s.Name, Type: s.Type, Result: s.Result})
			}
		}
	}
	// And each discovered_targets entry's, and the names of the sources
	// of each kind of target, for the page's summary.
	for i := range sp.Static {
		for _, s := range sources {
			if sp.Static[i].Entry != "" && feeds("static", sp.Static[i].Entry, s) {
				sp.Static[i].Sources = append(sp.Static[i].Sources, JobSource{Name: s.Name, Type: s.Type, Result: s.Result})
			}
		}
	}
	for _, s := range sources {
		// A source the file names not, as the sources table shows it.
		name := s.Name
		if name == "" {
			name = "an unnamed " + s.Type
		}
		switch s.Kind {
		case observerKind:
			// An observer is named in the summary of each kind of target
			// a rule of it makes.
			for _, r := range s.ReadBy {
				if r.File == discovery.FileProbe && !slices.Contains(sp.ProbeSources, name) {
					sp.ProbeSources = append(sp.ProbeSources, name)
				} else if r.File != discovery.FileProbe && !slices.Contains(sp.StaticSources, name) {
					sp.StaticSources = append(sp.StaticSources, name)
				}
			}
		case "probe":
			sp.ProbeSources = append(sp.ProbeSources, name)
		default:
			sp.StaticSources = append(sp.StaticSources, name)
		}
	}
}

// staticSpreadLocked is the static targets of the inputs in force, by
// origin, with each origin's spread over the member list as the placement
// owns them. The targets the file writes come first, then each entry's in
// file order. An entry that found none is left out. Called under a.mu.
func (a *Allocator) staticSpreadLocked() []StaticSpread {
	in := a.inputs
	if in == nil || in.Targets == nil {
		return []StaticSpread{}
	}
	plan := a.currentPlan()
	order := []string{""}
	for _, e := range in.entries {
		order = append(order, e.name)
	}
	if in.rules != nil && in.rules.static != nil {
		order = append(order, in.rules.static.Names()...)
	}
	groups := map[string]*StaticSpread{}
	counts := map[string]map[string]int{}
	weights := map[string]map[string]int64{}
	for i := range in.Targets.Targets {
		origin := ""
		if i < len(in.origins) {
			origin = in.origins[i]
		}
		g := groups[origin]
		if g == nil {
			g = &StaticSpread{Entry: origin, Rule: in.rules != nil && in.rules.staticNames[origin], Members: []JobMember{}, Sources: []JobSource{}}
			groups[origin], counts[origin], weights[origin] = g, map[string]int{}, map[string]int64{}
		}
		w := in.staticWeight(i)
		g.Targets++
		g.Weight += float64(w) / milli
		if owner := plan.owner[in.shardKeys[i]]; owner != "" {
			counts[origin][owner]++
			weights[origin][owner] += w
		}
	}
	problems := a.problemsOfLocked(plan)
	out := []StaticSpread{}
	for _, origin := range order {
		g := groups[origin]
		if g == nil {
			continue
		}
		for _, name := range a.effective {
			g.Members = append(g.Members, JobMember{Member: name, Targets: counts[origin][name], Weight: float64(weights[origin][name]) / milli})
		}
		if len(g.Members) > 0 {
			owned := 0
			g.Min = g.Members[0].Targets
			for _, m := range g.Members {
				owned += m.Targets
				g.Min, g.Max = min(g.Min, m.Targets), max(g.Max, m.Targets)
			}
			g.Average = float64(owned) / float64(len(g.Members))
			if g.Average > 0 {
				g.Imbalance = float64(g.Max) / g.Average
				g.Uneven = uneven(g.Max, owned, len(g.Members))
			}
		}
		g.Problems = problems[origin]
		out = append(out, *g)
	}
	return out
}

// sourcesStatus is every discovery source, in the order of /metrics.
func (a *Allocator) sourcesStatus(now time.Time) []SourceStatus {
	a.dmu.Lock()
	defer a.dmu.Unlock()
	out := make([]SourceStatus, 0, len(a.sources))
	for _, s := range a.sources {
		st := SourceStatus{Name: s.spec.cfg.Name, Kind: s.spec.kind, Owner: s.spec.owner, Type: s.spec.cfg.kind(),
			What: discovery.Describe(&s.spec.cfg.DiscoverySource), RefreshIntervalSeconds: s.interval().Seconds()}
		st.Result, st.Error = discovery.SourceResult(s.ok, s.lastErr), redact.Text(s.lastErr)
		if s.ok {
			st.Found = len(s.found)
			st.From = "own"
			if s.fromSnapshot {
				st.From = "snapshot"
			}
		}
		st.LastRefresh, st.LastRefreshAgeSeconds = whenAndAge(s.refreshed, now)
		st.LastSuccess, _ = whenAndAge(s.lastGood, now)
		st.OtherVersion = s.otherVersion
		out = append(out, st)
	}
	slices.SortFunc(out, func(x, y SourceStatus) int {
		return cmp.Or(cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.Owner, y.Owner), cmp.Compare(x.Name, y.Name))
	})
	return out
}

// peersStatusLocked is the instance's part among its peers, nil without
// --peers. Called under a.mu, as writePeerMetrics, which writes the
// metrics from it.
func (a *Allocator) peersStatusLocked(now time.Time) *PeersStatus {
	p := a.peers
	if p == nil {
		return nil
	}
	discovering := a.discovering.Load()
	p.mu.Lock()
	defer p.mu.Unlock()
	sentAs := map[string][]string{}
	st := &PeersStatus{Role: p.role(now), ExpectedInstances: p.o.Count, Quorum: p.quorum, Discovering: discovering, AddressKnown: p.self.IsValid(),
		LiveInstances: 1, LeaderChanges: p.leaderChanges, SnapshotTaken: p.took, SnapshotFailuresInARow: p.snapshotFails,
		CheckFailures: p.checkFailures, SnapshotFailures: p.snapshotFailures, Instances: []PeerStatus{},
		CheckIntervalSeconds: p.o.CheckInterval.Seconds(), CheckTimeoutSeconds: p.o.CheckTimeout.Seconds(),
		FailureThreshold: p.o.FailureThreshold, SnapshotTimeoutSeconds: p.o.SnapshotTimeout.Seconds()}
	leading, decided := st.Role == "leader", st.Role != "deciding"
	if decided {
		st.Leader = "self"
		if p.leader.IsValid() {
			st.Leader = p.leader.String()
		}
	}
	st.HoldsLeaderState = leading || (p.took && !p.snapshotAt.IsZero() && p.differ == 0)
	if !leading {
		since := p.snapshotAt
		if since.IsZero() {
			since = a.started
		}
		st.SnapshotAgeSeconds = max(now.Sub(since).Seconds(), 0)
	}
	selfListed := false
	for addr, ps := range p.known {
		if ps.sameAs.IsValid() {
			// Another address of an instance that is listed.
			continue
		}
		c := PeerStatus{Address: addr.String(), Self: ps.self, Leader: decided && p.sameInstance(addr, p.leader), Failures: ps.fails}
		if ps.self {
			selfListed = true
			c.Live, c.ID, c.Discovering, c.AddressKnown = true, a.id, discovering, true
			c.Leader = leading
		} else {
			c.Live, c.ID, c.Discovering, c.AddressKnown = ps.live, ps.answer.ID, ps.answer.Discovering, ps.answer.AddressKnown
			if ps.live {
				st.LiveInstances++
			}
			c.LastCheck, c.LastCheckAgeSeconds = whenAndAge(ps.checked, now)
			if c.CheckFailures = ps.failures; ps.failures > 0 {
				c.LastFailure, c.LastFailureAgeSeconds = whenAndAge(ps.failedAt, now)
				c.LastFailureError, c.BeforeFirstAnswer = ps.failedErr, ps.failedFirst
			}
			if c.stopped = ps.shutting; c.stopped {
				_, c.stoppedAge = whenAndAge(ps.answered, now)
			}
		}
		st.Instances = append(st.Instances, c)
		if !ps.self && ps.live {
			sentAs[ps.answer.OTLPIdentity] = append(sentAs[ps.answer.OTLPIdentity], c.Address)
		}
	}
	sentAs[a.otlpIdentity] = append(sentAs[a.otlpIdentity], addrText(p.self))
	st.OTLPShared = sharedGroups(sentAs)
	if !selfListed {
		// An instance that does not know its own address is listed too, so the
		// list always shows it.
		st.Instances = append(st.Instances, PeerStatus{Address: addrText(p.self), Self: true, Leader: leading, Live: true,
			ID: a.id, Discovering: discovering, AddressKnown: p.self.IsValid()})
	}
	sort.Slice(st.Instances, func(i, j int) bool {
		x, errX := netip.ParseAddrPort(st.Instances[i].Address)
		y, errY := netip.ParseAddrPort(st.Instances[j].Address)
		if errX != nil || errY != nil {
			return errX == nil
		}
		return comparePeers(x, y) < 0
	})
	st.HasQuorum = st.Quorum > 0 && st.LiveInstances >= st.Quorum
	var b strings.Builder
	writePeerFamilies(&b, func(string, string, string) {}, st)
	sc := bufio.NewScanner(strings.NewReader(b.String()))
	for sc.Scan() {
		series, value, _ := strings.Cut(sc.Text(), " ")
		st.Metrics = append(st.Metrics, MetricSample{Series: series, Value: value})
	}
	return st
}

// writePeerFamilies writes the metrics of the peers from st, family
// writing each family's HELP and TYPE.
func writePeerFamilies(b *strings.Builder, family func(name, kind, help string), st *PeersStatus) {
	family("pue_allocator_peers", "gauge", "Allocator instances live among the peers, this one included.")
	fmt.Fprintf(b, "pue_allocator_peers %d\n", st.LiveInstances)
	family("pue_allocator_peers_needed", "gauge", "Allocator instances that must be live, this one included, for one to lead: a majority of --peers.count, or of the instances found when those are more. With fewer live, none leads. 0 before the first round of checks.")
	fmt.Fprintf(b, "pue_allocator_peers_needed %d\n", st.Quorum)
	family("pue_allocator_peer_up", "gauge", "1 for each other allocator instance among the peers that is live, by its address, 0 for one that has stopped answering.")
	for _, c := range st.Instances {
		if c.Self {
			continue
		}
		up := 0
		if c.Live {
			up = 1
		}
		fmt.Fprintf(b, "pue_allocator_peer_up{peer=\"%s\"} %d\n", escape(c.Address), up)
	}
	family("pue_allocator_is_leader", "gauge", "1 while this allocator instance leads its peers and asks the discovery sources, 0 while it follows the leader or none leads.")
	isLeader := 0
	if st.Role == "leader" {
		isLeader = 1
	}
	fmt.Fprintf(b, "pue_allocator_is_leader %d\n", isLeader)
	family("pue_allocator_leader", "gauge", "1, with the address of the instance this one takes for the leader; self when it leads and its own address is not known. No series while none leads.")
	if st.Leader != "" {
		fmt.Fprintf(b, "pue_allocator_leader{peer=\"%s\"} 1\n", escape(st.Leader))
	}
	family("pue_allocator_leader_changes_total", "counter", "Changes of the instance this one takes for the leader, after the first; losing it and finding the next is one.")
	fmt.Fprintf(b, "pue_allocator_leader_changes_total %d\n", st.LeaderChanges)
	family("pue_allocator_snapshot_age_seconds", "gauge", "Seconds since this instance last held the discovered targets of the leader's snapshot, having fetched it, or since its start before the first time; 0 while it leads.")
	fmt.Fprintf(b, "pue_allocator_snapshot_age_seconds %s\n", strconv.FormatFloat(st.SnapshotAgeSeconds, 'f', -1, 64))
	family("pue_allocator_peer_failures_total", "counter", "Requests to the peers that failed, by request: check, a peer's liveness, or snapshot, a follower's fetch of the leader's discovered targets.")
	fmt.Fprintf(b, "pue_allocator_peer_failures_total{request=\"check\"} %d\npue_allocator_peer_failures_total{request=\"snapshot\"} %d\n", st.CheckFailures, st.SnapshotFailures)
}

// isOverloaded reports whether a member of load, holding units, is over its
// bound because a unit is too heavy for the room any member has left, and
// not because the weight comes in whole units. That is a member that a unit
// too heavy for any member fills alone, or one still over its bound without
// its lightest unit. A bound is rounded down and units are whole, so at a
// balance factor of 1 the members' bounds add up to less than the weight. A
// member a little over its own bound, by less than a unit, is the placement
// working.
func isOverloaded(load, bound int64, units map[string]int64) bool {
	if load <= bound {
		return false
	}
	if len(units) <= 1 {
		return true
	}
	lightest := int64(-1)
	for _, w := range units {
		if lightest < 0 || w < lightest {
			lightest = w
		}
	}
	return load-lightest > bound
}
