// Package allocapi is the protocol between the target allocator
// (cmd/pue-allocator) and an exporter in allocator mode: the heartbeat that
// a replica sends, the bundle of configuration files that it is served, the
// paths they travel on, and the rendezvous hash that decides which replica
// owns a target. Both sides import it, so they cannot disagree on a field or
// on an owner.
//
// A bundle is a small tree of files, keyed by their path relative to the
// bundle's root: the main configuration at ConfigFile, its collector files
// beside it at the relative paths that its collector_files entries name,
// and this replica's share of the static targets at StaticTargetsFile. The
// replica writes the tree into its cache directory and loads it there just
// as it loads mounted files, so a bundle is checked by the same loader, and
// a restart resumes from the cache directory.
package allocapi

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The paths of the allocator's API.
const (
	HeartbeatPath = "/v1/heartbeat"
	BundlePath    = "/v1/bundle"
	// SDPathPrefix is followed by the probe job's name: /v1/sd/<job>.
	SDPathPrefix = "/v1/sd/"
	// OwnersPath answers, for ?collector=<name>, which member scrapes each
	// static target of that collector (Owners). An exporter's Collectors page
	// asks it for the targets its own share leaves out, to link the
	// exporter that has them.
	OwnersPath = "/v1/owners"
	// ViewsPath takes a replica's Views, which it posts when the reply to
	// its heartbeat asks for them (HeartbeatReply.Views).
	ViewsPath = "/v1/views"
)

// Owners is what OwnersPath answers: the static targets of one collector
// and the member that owns each, by name. A target the member list leaves
// to no member has no Member.
type Owners struct {
	Collector string        `json:"collector"`
	Targets   []OwnedTarget `json:"targets"`
}

// OwnedTarget is one static target and its owner.
type OwnedTarget struct {
	Name string `json:"name"`
	// Member is the owner's id, and Address the host:port it advertises,
	// as its heartbeats give them. Address is "" when it is not a plain
	// host:port (ValidAddress), so it can always be put in a URL.
	Member  string `json:"member,omitempty"`
	Address string `json:"address,omitempty"`
}

// The timings that both sides follow. The allocator has one heartbeat
// interval, its --members.heartbeat-interval (DefaultHeartbeatInterval unless set),
// and states it in every HeartbeatReply. A replica heartbeats at the
// interval it was last told, DefaultHeartbeatInterval until then. The
// allocator drops a member that it has not heard from for MemberTTL of its
// interval (TTLIntervals intervals), so a member survives two lost
// heartbeats in a row. The interval is a single setting, the allocator's, so
// the replicas cannot heartbeat more slowly than the allocator expects.
const (
	DefaultHeartbeatInterval = 10 * time.Second
	// MinHeartbeatInterval and MaxHeartbeatInterval bound the interval. The
	// allocator refuses one outside them, and a replica takes an announced
	// one outside them as the nearest bound, so a bogus answer can neither
	// make it heartbeat without pause nor fall silent for longer than any
	// allocator waits.
	MinHeartbeatInterval = time.Second
	MaxHeartbeatInterval = 2 * time.Minute
	TTLIntervals         = 3
)

// MemberTTL is how long an allocator heartbeating at interval waits for a
// member's heartbeat before it drops the member.
func MemberTTL(interval time.Duration) time.Duration { return TTLIntervals * interval }

// ClampHeartbeatInterval is seconds, an announced heartbeat interval, as a
// duration between MinHeartbeatInterval and MaxHeartbeatInterval: one
// below them, NaN included, is the least, and one above them the most.
func ClampHeartbeatInterval(seconds float64) time.Duration {
	if !(seconds >= MinHeartbeatInterval.Seconds()) {
		return MinHeartbeatInterval
	}
	if seconds > MaxHeartbeatInterval.Seconds() {
		return MaxHeartbeatInterval
	}
	return time.Duration(seconds * float64(time.Second))
}

// The files of a bundle that have a fixed place. AllocationFile holds the
// placement settings that differ from the allocator's defaults
// (--allocation.balance-factor), and is left out with the defaults. It is in
// the bundle so that two allocator instances that place with different
// settings serve bundles of different generations, instead of shares that
// differ while their generations claim to be the same. The exporter does
// not read it.
const (
	ConfigFile        = "config.yaml"
	StaticTargetsFile = "static-targets.yaml"
	AllocationFile    = "allocation.yaml"
	// RateShareFile holds the member's share of the rate of each
	// rate_limits entry with share: cluster: the weight placed on it over
	// that placed on every member. It is left out of a configuration without
	// such an entry, and of a joining member's bundle.
	RateShareFile = "rate-share.yaml"
)

// RateShareText is the text of a bundle's RateShareFile for share.
func RateShareText(share float64) string {
	return "# This member's share of the rate of each rate_limits entry with share: cluster.\nshare: " + strconv.FormatFloat(share, 'g', -1, 64) + "\n"
}

// ParseRateShare reads RateShareText's text: a share in (0, 1].
func ParseRateShare(text string) (float64, error) {
	for line := range strings.SplitSeq(text, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "share:"); ok {
			share, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil || !(share > 0 && share <= 1) {
				return 0, fmt.Errorf("%s has the share %q; want a number above 0 and at most 1", RateShareFile, strings.TrimSpace(value))
			}
			return share, nil
		}
	}
	return 0, fmt.Errorf("%s has no share", RateShareFile)
}

// A replica's capacity (--allocator.capacity) is its share of the targets'
// weight relative to the other members: a member of capacity 2 gets about
// twice the weight of one of capacity 1. The exporter refuses a capacity
// outside MinCapacity and MaxCapacity on its command line, and the
// allocator clamps a heartbeat's capacity to the nearest bound, so no
// heartbeat can claim nearly every target. A heartbeat that states none
// gets DefaultCapacity.
const (
	DefaultCapacity = 1.0
	MinCapacity     = 0.1
	MaxCapacity     = 100.0
)

// CapacityMilli is a heartbeat's capacity in thousandths, as the allocator
// places by it: 0 (no capacity stated) is DefaultCapacity, anything below
// MinCapacity, NaN included, is MinCapacity, anything above MaxCapacity is
// MaxCapacity, and any other value is rounded to the thousandth.
func CapacityMilli(capacity float64) int64 {
	switch {
	case capacity == 0:
		capacity = DefaultCapacity
	case !(capacity >= MinCapacity):
		capacity = MinCapacity
	case capacity > MaxCapacity:
		capacity = MaxCapacity
	}
	return int64(math.Round(capacity * 1000))
}

// Heartbeat is what a replica sends to HeartbeatPath every heartbeat
// interval.
type Heartbeat struct {
	// Member is the replica's id: its pod name, or --allocator.member.
	Member string `json:"member"`
	// Advertise is host:port Prometheus should send this replica's probes to.
	Advertise string `json:"advertise"`
	// Instance names the replica's process. It is random and made at
	// startup, so a restarted replica of the same Member can be told apart
	// from the previous one.
	//
	// Sequence counts the process's heartbeats from 1, in the order they
	// are built. A heartbeat can reach the allocator after a later one, when
	// the replica gave up waiting for it and sent the next. The allocator
	// applies a heartbeat only when its Sequence is greater than the last
	// one applied for the same Instance, so a late heartbeat cannot undo a
	// later one, and a member shutting down is not made live again by an
	// earlier heartbeat. A heartbeat of another Instance is applied whatever
	// its Sequence, since a restarted replica counts from 1 again, except
	// one of the Instance that it replaced, which has ended.
	Instance string `json:"instance"`
	Sequence uint64 `json:"sequence"`
	// ShuttingDown is set from the first signal on. The replica stops being
	// live at once, not a member TTL after its heartbeats stop, so no probe
	// is routed to it any more. If another member is live, it leaves the
	// member list and its static targets move at once too, without the
	// allocator's settle time, while the replica still scrapes them until
	// it stops.
	ShuttingDown bool `json:"shutting_down,omitempty"`
	// Generation is the generation of the bundle the replica has in force,
	// empty before its first.
	Generation string `json:"generation,omitempty"`
	// Refused names the bundle generation the replica could not load, and
	// why; its last good bundle stays in force.
	Refused *Refusal `json:"refused,omitempty"`
	// IntervalSeconds is the longest heartbeat interval, in seconds, that
	// the allocator instances found by the replica stated in their last
	// answers. It is left out until one has stated an interval, because the
	// replica's starting default belongs to no instance. The replica
	// heartbeats at the shortest of them, so this may be longer. A newly
	// started allocator instance with a shorter interval than the earlier
	// instances learns from it how long the replicas still on the older
	// interval may take to reach it, and forms its first member list no
	// sooner.
	IntervalSeconds float64 `json:"interval_seconds,omitempty"`
	// Capacity is the replica's --allocator.capacity, its share of the
	// targets' weight against the other members'; left out, the allocator
	// takes DefaultCapacity (CapacityMilli).
	Capacity float64 `json:"capacity,omitempty"`
	// StaticTargetsPath is the path the replica serves its static targets
	// at, --web.static-targets-path, its status page at it followed by
	// /status: the allocator's page links them at Advertise.
	StaticTargetsPath string `json:"static_targets_path,omitempty"`
	// RequestTypes are the request types the replica's build includes. A
	// replica whose build lacks a type of the configuration's collectors
	// cannot load the configuration: the allocator keeps it out of the
	// member list, so its share goes to the others, and says so in its
	// answer (HeartbeatReply.MissingRequestTypes). Left out, the replica's
	// types are not known, and it is taken.
	RequestTypes []string `json:"request_types,omitempty"`
	// Version is the replica's build version, as its --version prints it.
	// An allocator run with --members.same-version keeps a replica of
	// another version, or of none said, out of the member list
	// (HeartbeatReply.RequiredVersion).
	Version string `json:"version,omitempty"`
	// OTLPIdentity is what the replica's OTLP export is sent as
	// (model.OTLPConfig.Identity), a digest, empty while it sends none. Live
	// members of one identity push their series to one backend as one
	// writer, which the allocator tells them (HeartbeatReply.OTLPShared).
	OTLPIdentity string `json:"otlp_identity,omitempty"`
	// Results is how the last scrapes of the replica's static targets went,
	// those of the bundle of Generation. Left out before the first bundle.
	Results *TargetResults `json:"results,omitempty"`
}

// The results of a static target's last scrape, as an exporter's status page
// and the allocator's pages show them.
const (
	ResultSuccess = "success"
	// ResultPartial is a scrape that succeeded without all it was to read.
	ResultPartial = "partial"
	ResultFailed  = "failed"
	// ResultStale is a scrape that failed, for which the last good result is
	// served (cache.stale_if_error).
	ResultStale = "stale result served"
	// ResultBackoff is a scrape that failure_backoff kept from the target.
	ResultBackoff = "skipped by backoff"
	// ResultNotScraped is a target whose first scrape has not ended.
	ResultNotScraped = "not yet scraped"
)

// Results are the results a target may have, those that need attention
// first, in the order pages show them.
var Results = []string{ResultFailed, ResultStale, ResultBackoff, ResultPartial, ResultNotScraped, ResultSuccess}

// ResultRank is a result's place in Results, and the last for one it lacks.
func ResultRank(result string) int {
	if i := slices.Index(Results, result); i >= 0 {
		return i
	}
	return len(Results)
}

// TargetResults are the results of a replica's static targets. Targets lists
// those whose last scrape was not a whole success, in the order of Results,
// so a replica whose targets are well says little. It is bounded
// (MaxResultsBytes): Unlisted is how many more there are. A target of the
// replica's that is not listed, while none is unlisted, succeeded.
type TargetResults struct {
	// Counts are the targets of each result, those of none left out.
	Counts   map[string]int `json:"counts,omitempty"`
	Targets  []TargetResult `json:"targets,omitempty"`
	Unlisted int            `json:"unlisted,omitempty"`
}

// TargetResult is how the last scrape of one static target went. Error says
// why it failed, or what a partial one could not read, as a probe's caller is
// told it. Failures counts the failed scrapes in a row.
type TargetResult struct {
	Name     string `json:"name"`
	Result   string `json:"result"`
	Error    string `json:"error,omitempty"`
	At       string `json:"at,omitempty"`
	Failures int    `json:"failures,omitempty"`
}

// The bounds of a TargetResults: the bytes its Targets take in JSON, half of
// what the allocator reads of a heartbeat, and an error's text.
const (
	MaxResultsBytes     = 32 << 10
	MaxResultErrorBytes = 300
)

// OTLPShared are the live members that send their OTLP export under one
// identity with a replica, that replica left out: how many, and the names of
// the first of them, at most MaxOTLPSharedNames.
type OTLPShared struct {
	Others int      `json:"others"`
	Names  []string `json:"names"`
}

// MaxOTLPSharedNames bounds the names of an OTLPShared.
const MaxOTLPSharedNames = 3

// MaxRefusalBytes bounds a Refusal's Error. A configuration's errors are told
// together, one for each thing wrong with it, and a replica whose heartbeat
// they made larger than the allocator reads would be no member any more.
const MaxRefusalBytes = 4 << 10

// Refusal is a bundle a replica would not load. Error is at most
// MaxRefusalBytes.
type Refusal struct {
	Generation string `json:"generation"`
	Error      string `json:"error"`
}

// HeartbeatReply is the allocator's answer to a heartbeat.
type HeartbeatReply struct {
	// Generation is the generation of the bundle the allocator now holds
	// for the member; a replica whose bundle differs fetches it.
	Generation string `json:"generation"`
	// HeartbeatIntervalSeconds is the allocator's heartbeat interval, in
	// seconds, which the replica uses from its next heartbeat on. A replica
	// that hears it from several allocator instances takes the shortest, so
	// each instance hears it often enough. One that hears none, from an
	// allocator that does not state it, keeps its current interval.
	HeartbeatIntervalSeconds float64 `json:"heartbeat_interval_seconds,omitempty"`
	// Instance names the allocator process that answered. A replica keys
	// what each instance said by this name, not by the address it reached
	// the instance at. Behind one address (a Service's ClusterIP or a load
	// balancer), several instances may answer in turn, with different
	// intervals during a rollout; keyed by address, the stored value would
	// change at every answer. A reply without a name is keyed by its
	// address.
	Instance string `json:"instance,omitempty"`
	// SameName says the allocator hears another process heartbeat under
	// the replica's member name: two exporters were given one name, each
	// has the member's bundle, and each scrapes its share.
	SameName bool `json:"same_name,omitempty"`
	// OTLPShared are the other members that push over OTLP under the
	// replica's identity, left out while there are none.
	OTLPShared *OTLPShared `json:"otlp_shared,omitempty"`
	// MissingRequestTypes are the request types of the configuration's
	// collectors that the replica's build lacks (Heartbeat.RequestTypes).
	// While there are any, the replica is no member: it has no share of
	// the static targets and no probes are routed to it.
	MissingRequestTypes []string `json:"missing_request_types,omitempty"`
	// RequiredVersion is the allocator's version, said while it keeps the
	// replica out of the member list for running another one
	// (--members.same-version): the replica has no share of the static
	// targets and no probes are routed to it until it runs this version.
	RequiredVersion string `json:"required_version,omitempty"`
	// Views asks for the replica's Views: the instance that leads says it,
	// while its configuration has a collector with a view. It holds the
	// digest of each part of them the instance has, by the part's name, so
	// that the replica posts only what changed, and nothing when nothing
	// did. A new leader has none, and so is sent all of them.
	Views map[string]string `json:"views,omitzero"`
}

// Bundle is what BundlePath answers for one member.
type Bundle struct {
	Generation string            `json:"generation"`
	Files      map[string]string `json:"files"`
}

// Seal sets the bundle's generation from its files: the same files give
// the same generation, on every allocator.
func (b *Bundle) Seal() { b.Generation = Generation(b.Files) }

// Generation is the digest of a bundle's files: their paths and contents,
// in path order, each length-prefixed.
func Generation(files map[string]string) string {
	names := slices.Sorted(maps.Keys(files))
	h := sha256.New()
	var n [8]byte
	for _, name := range names {
		for _, part := range []string{name, files[name]} {
			binary.BigEndian.PutUint64(n[:], uint64(len(part)))
			h.Write(n[:])
			h.Write([]byte(part))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// CheckFiles refuses a bundle that has no main configuration, whose file
// paths could reach outside the directory it is written into, or that names
// a file also as a directory of another file (such as a and a/b), which no
// directory can hold.
func CheckFiles(files map[string]string) error {
	if _, ok := files[ConfigFile]; !ok {
		return fmt.Errorf("the bundle has no %s", ConfigFile)
	}
	for name := range files {
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
			return fmt.Errorf("the bundle names a file %q that is not a relative path", name)
		}
		if clean := path.Clean(name); clean != name || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("the bundle names a file %q outside its directory", name)
		}
	}
	// Checked after every name is known to be clean, so a prefix is one by
	// whole path components.
	for name := range files {
		for i := range len(name) {
			if name[i] != '/' {
				continue
			}
			if _, ok := files[name[:i]]; ok {
				return fmt.Errorf("the bundle names %q both as a file and as a directory of %q", name[:i], name)
			}
		}
	}
	return nil
}

// ErrNoMembers is Owner's answer when there is no member to own a key.
var ErrNoMembers = errors.New("no member to own the target")

// Hash is a member's or a key's part of a Score: the first 8 bytes of its
// SHA-256.
func Hash(name string) uint64 {
	sum := sha256.Sum256([]byte(name))
	return binary.BigEndian.Uint64(sum[:8])
}

// Score is the rendezvous weight of a member for a key, by the Hash of each:
// their exclusive or, mixed by the finalizer of SplitMix64, in which every
// bit of the result depends on every bit of both. A placement needs the score
// of every member for every key. So each name goes through SHA-256 once, and
// a pair takes a few multiplications.
func Score(member, key uint64) uint64 {
	x := member ^ key
	x = (x ^ x>>30) * 0xbf58476d1ce4e5b9
	x = (x ^ x>>27) * 0x94d049bb133111eb
	return x ^ x>>31
}

// Owner is the member with the highest Score for key, the lower name winning
// a tie: plain rendezvous hashing. Adding a member moves only the keys that
// it now wins; removing one moves only its own keys. The allocator does not
// call it. It places a target by its weight and the members' capacities,
// using capacity-weighted rendezvous hashing with bounded loads, which ranks
// members of one capacity by Score and, with every weight and capacity
// equal and enough room, picks Owner's member. Owner is what its tests check
// against.
func Owner(members []string, key string) (string, error) {
	if len(members) == 0 {
		return "", ErrNoMembers
	}
	best, bestScore, hash := "", uint64(0), Hash(key)
	for i, m := range members {
		s := Score(Hash(m), hash)
		if i == 0 || s > bestScore || (s == bestScore && m < best) {
			best, bestScore = m, s
		}
	}
	return best, nil
}

// ValidAddress says whether address is a host:port that a replica can be
// reached at, as it advertises it and as an allocator instance names
// another in --peers: the host a name of letters, digits, dots, hyphens and
// underscores, or an IP address, an IPv6 one in brackets, and the port a
// number from 1 to 65535. It is what Prometheus is sent as a probe's
// __address__, so a URL such as http://pod:8080, or a host with a space, a
// slash or an @, which would make it no address, is none.
func ValidAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "" || strings.TrimLeft(port, "0123456789") != "" {
		return false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		// An IPv6 address is written in brackets, and has no zone.
		return addr.Zone() == "" && addr.Is6() == strings.HasPrefix(address, "[")
	}
	return !strings.ContainsFunc(host, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_'
	})
}
