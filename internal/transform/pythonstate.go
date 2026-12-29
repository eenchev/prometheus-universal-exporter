package transform

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A script that counts what is new since it last ran (lines of a log, the
// tickets after the last one it saw) has to remember where it was. But a
// script's names are gone when it ends: a worker runs the scripts of every
// target of its collector in turn, and is stopped and started as the
// exporter sees fit. So a collector with transform.state: true gives each
// of its scripts a dict named state, which the exporter keeps from one run
// to the next. What the script leaves in it is what its next run for the
// same target finds there.
//
// The state lives in the exporter's memory, keyed by collector, script
// and the trip's owner (WithStateOwner). A pre-script and a transform each have
// their own, as does each target, each set of parameters it is probed with
// and each caller whose credential or tenant is forwarded to it. It is JSON of at most MaxPythonStateBytes when written out. A script
// that leaves more, or leaves what JSON cannot carry, fails. What a failed
// script left is not kept. Neither is what the script of a debug probe
// left, which reads the state and changes nothing. A scrape answered from
// the response cache runs no script, so it changes no state.
//
// It is not kept across a restart, and in allocator mode each replica has
// its own. A script has to cope with an empty one, as on its first run. The
// exporter keeps at most pythonStatesKept states (the ones used last), beside
// two for each static target, its pre-script's and its transform's, and at
// most pythonStateBytesKept bytes of them. So targets that
// are gone do not stay, and the states of many targets do not add up.

// mostPythonStates is how many states are kept: static targets are scraped in
// turn, and were there more of them than states, each script would find its own
// dropped for another's.
func mostPythonStates() int { return pythonStatesKept + 2*fetch.StaticTargets() }

// MaxPythonStateBytes is the most a script's state may be, as JSON.
const MaxPythonStateBytes = 64 << 10

// pythonStatesKept is how many states the exporter keeps beside those of the
// static targets (mostPythonStates), and pythonStateBytesKept how many bytes of them, as JSON, all together.
const (
	pythonStatesKept     = 4096
	pythonStateBytesKept = 64 << 20
)

// pythonStateKey says whose a state is: the collector's script, a
// pre-script or a transform, for the owner of the trip (WithStateOwner), as
// the last success a script reads is.
type pythonStateKey struct{ collector, what, owner string }

type stateOwnerKey struct{}

// WithStateOwner returns a context whose scripts keep their state for owner,
// which is one for each target, set of parameters and caller of a collector:
// what a script kept of one caller's answer is not another's to read.
func WithStateOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, stateOwnerKey{}, owner)
}

func stateOwner(ctx context.Context) string {
	owner, _ := ctx.Value(stateOwnerKey{}).(string)
	return owner
}

// pythonStateStore keeps the states of the scripts that have one, each as
// the JSON the worker wrote, and when it was last read or written, by the
// count of those.
type pythonStateStore struct {
	mu    sync.Mutex
	kept  map[pythonStateKey]*pythonStateEntry
	clock uint64
	// bytes is the length of the states kept, together.
	bytes int
	// dropped is how many states of each collector went to keep the
	// states within their bounds.
	dropped map[string]uint64
	// followed says the collectors of the configuration in force are
	// known (FollowPythonStates), and keeping is those of them that keep
	// a state, each with the stay it is in: a script of no other leaves
	// one, and neither does a run begun in an earlier stay (stayOf).
	followed bool
	keeping  map[string]uint64
	// stays numbers the stays begun since the first following.
	stays uint64
}

type pythonStateEntry struct {
	json string
	used uint64
}

// pythonStates are the states of the exporter's scripts.
var pythonStates = &pythonStateStore{kept: map[pythonStateKey]*pythonStateEntry{}}

// get is the state kept under key, as JSON: an empty object when none is.
func (s *pythonStateStore) get(key pythonStateKey) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.kept[key]
	if entry == nil {
		return "{}"
	}
	s.clock++
	entry.used = s.clock
	return entry.json
}

// stayOf is the stay collector's states are in, which a run reads before
// it starts and gives put when it ends.
func (s *pythonStateStore) stayOf(collector string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keeping[collector]
}

// put keeps state, JSON, under key, the state of a run begun in stay
// (stayOf); an empty object is kept as none. When more than
// mostPythonStates are kept, or more than pythonStateBytesKept bytes of
// them, those used longest ago go until neither is.
func (s *pythonStateStore) put(key pythonStateKey, state string, stay uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A run that outlived its collector, which a reload removed, or took
	// the key from, leaves nothing for a collector added under the name,
	// even when it is added before the run ends.
	if since, keeping := s.keeping[key.collector]; s.followed && (!keeping || since != stay) {
		return
	}
	if was := s.kept[key]; was != nil {
		s.bytes -= len(was.json)
		delete(s.kept, key)
	}
	if state == "{}" {
		return
	}
	s.clock++
	s.kept[key] = &pythonStateEntry{json: state, used: s.clock}
	s.bytes += len(state)
	for len(s.kept) > mostPythonStates() || s.bytes > pythonStateBytesKept {
		var oldest pythonStateKey
		least := s.clock
		for k, entry := range s.kept {
			if entry.used < least {
				oldest, least = k, entry.used
			}
		}
		if least == s.clock {
			// Only the state just kept is left.
			return
		}
		s.bytes -= len(s.kept[oldest].json)
		delete(s.kept, oldest)
		if s.dropped == nil {
			s.dropped = map[string]uint64{}
		}
		s.dropped[oldest.collector]++
	}
}

// FollowPythonStates tells the states which collectors are in force now.
// The states of a collector that is gone, or no longer sets
// transform.state, are dropped with their count. So a collector added again
// under that name starts from an empty state and from zero. The states of a
// collector that a reload kept stay, whatever changed in its definition: an
// edited script finds what the previous one left.
func FollowPythonStates(collectors []model.Collector) {
	s := pythonStates
	s.mu.Lock()
	defer s.mu.Unlock()
	// A collector that keeps its states stays in its stay. One that begins
	// to keep them, being new, back or given the key, begins a stay, but
	// at the first following, which the runs begun before it are of.
	keeping := map[string]uint64{}
	for i := range collectors {
		name := collectors[i].Name
		if !collectors[i].Transform.State {
			continue
		}
		if since, kept := s.keeping[name]; kept || !s.followed {
			keeping[name] = since
			continue
		}
		s.stays++
		keeping[name] = s.stays
	}
	s.followed, s.keeping = true, keeping
	for key, entry := range s.kept {
		if _, kept := keeping[key.collector]; !kept {
			s.bytes -= len(entry.json)
			delete(s.kept, key)
		}
	}
	for collector := range s.dropped {
		if _, kept := keeping[collector]; !kept {
			delete(s.dropped, collector)
		}
	}
}

// PythonStateCount is what the exporter keeps of the states of a
// collector's scripts (transform.state): how many there are (one per
// script and owner), their total bytes as JSON, and how many
// it has dropped to stay within the bounds for all states. Each dropped
// state left a script to start from an empty one.
type PythonStateCount struct {
	States, Bytes int
	Dropped       uint64
}

// PythonStateCounts are the counts of the collectors that have states
// kept, or had one dropped, by name.
func PythonStateCounts() map[string]PythonStateCount {
	s := pythonStates
	s.mu.Lock()
	defer s.mu.Unlock()
	counts := make(map[string]PythonStateCount, len(s.dropped))
	for key, entry := range s.kept {
		count := counts[key.collector]
		count.States++
		count.Bytes += len(entry.json)
		counts[key.collector] = count
	}
	for collector, dropped := range s.dropped {
		count := counts[collector]
		count.Dropped = dropped
		counts[collector] = count
	}
	return counts
}

// checkPythonState reports what is wrong with the state a script left, as
// the worker wrote it. It must be a JSON object within MaxPythonStateBytes.
// The worker has ensured this, but it is checked here like anything read
// from a worker.
func checkPythonState(c *model.Collector, what, state string) error {
	if len(state) > MaxPythonStateBytes {
		return fmt.Errorf("python %s of collector %q left a state of %d bytes as JSON, and one may be %d; keep less in state", what, c.Name, len(state), MaxPythonStateBytes)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal([]byte(state), &object); err != nil || object == nil {
		return fmt.Errorf("python %s of collector %q left a state that is no JSON object", what, c.Name)
	}
	return nil
}
