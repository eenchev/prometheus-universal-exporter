//go:build !select_request_types || request_type_http

package exporter

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// What following a reload is to do is worked out before the statistics lock
// is taken, and only done under it (reconcile.go): the tests here hold that
// it does what it did when all of it was done under the lock, that the lock
// is not held while a collector's definition is encoded, and what becomes of
// a following another caller, or another reload, overtakes.

// followTarget is a target that answers value=42, or 500 while failing is
// set, and counts the requests it got. A request that finds a gate waits
// there until the gate is released, having said that it arrived: so a test
// holds a probe at its target.
type followTarget struct {
	*httptest.Server
	requests atomic.Int64
	failing  atomic.Bool
	gate     atomic.Pointer[followGate]
}

type followGate struct{ arrived, release chan struct{} }

func newFollowTarget(t *testing.T) *followTarget {
	t.Helper()
	target := &followTarget{}
	target.Server = testutil.OwnServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		target.requests.Add(1)
		if gate := target.gate.Swap(nil); gate != nil {
			close(gate.arrived)
			<-gate.release
		}
		if target.failing.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("value=42\n"))
	}))
	t.Cleanup(target.Close)
	return target
}

// followCollectors are the collectors a generated configuration has some of,
// and followStatics the static targets a generated file has some of, the
// first always.
var (
	followCollectors = []string{"a", "b", "c", "d", "e"}
	followStatics    = []string{"s1", "s2", "s3", "s4"}
)

// followStatic is a static target of a generated file: its collector, and
// which of its definitions it has.
type followStatic struct {
	collector string
	variant   int
}

// followCase is a generated configuration, and the static target file with
// it: which of its definitions each collector there has, and each static
// target.
type followCase struct {
	collectors map[string]int
	statics    map[string]followStatic
}

// document is the configuration file of c, with verbose self-metrics or
// without. The collectors a and b keep their results under cache.ttl and c
// under cache.stale_if_error, so a reload has cached results to drop; a
// definition differs from another of the collector in its metric's name.
func (c followCase) document(verbose bool) string {
	var b strings.Builder
	if verbose {
		b.WriteString("web:\n  self_metrics:\n    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}\n")
	}
	b.WriteString("collectors:\n")
	for _, name := range followCollectors {
		variant, there := c.collectors[name]
		if !there {
			continue
		}
		collector := strings.Replace(testutil.CollectorYAML(name), name+"_value\n", fmt.Sprintf("%s_value_%d\n", name, variant), 1)
		switch name {
		case "a", "b":
			collector = strings.Replace(collector, "    transform:\n", "    cache:\n      ttl: 1h\n    transform:\n", 1)
		case "c":
			collector = strings.Replace(collector, "    transform:\n", "    cache:\n      stale_if_error: 1h\n    transform:\n", 1)
		}
		b.WriteString(collector)
	}
	return b.String()
}

// staticsDocument is the static target file of c, each target at the target
// of its collector; a definition differs from another of the target in a
// label.
func (c followCase) staticsDocument(targets map[string]*followTarget) string {
	var b strings.Builder
	b.WriteString("interval: 1m\ntargets:\n")
	for _, name := range followStatics {
		if static, there := c.statics[name]; there {
			fmt.Fprintf(&b, "  - name: %s\n    collector: %s\n    target: %s\n    labels:\n      definition: \"%d\"\n", name, static.collector, targets[static.collector].URL, static.variant)
		}
	}
	return b.String()
}

// followRig is a server over a configuration file and a static target file
// the test rewrites.
type followRig struct {
	t       *testing.T
	verbose bool
	static  bool
	dir     string
	manager *config.Manager
	server  *Server
	targets map[string]*followTarget
	// logs is what the manager and the server logged (lockedBuffer).
	logs *lockedBuffer
}

func newFollowRig(t *testing.T, verbose, static bool, targets map[string]*followTarget, first followCase) *followRig {
	t.Helper()
	r := &followRig{t: t, verbose: verbose, static: static, dir: t.TempDir(), targets: targets, logs: &lockedBuffer{}}
	logger := slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.write("config.yaml", first.document(verbose))
	cfg, err := config.Load(r.path("config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r.manager = config.NewManager(cfg, r.path("config.yaml"), logger)
	r.manager.SetPythonPath("python3")
	if static {
		r.manager.SetTargets(r.path("targets.yaml"), r.staticsFile(first))
	}
	r.server = NewServer(r.manager, "python3", logger)
	return r
}

func (r *followRig) path(name string) string { return filepath.Join(r.dir, name) }

func (r *followRig) write(name, body string) {
	r.t.Helper()
	if err := os.WriteFile(r.path(name), []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// staticsFile writes the static target file of c and reads it as the
// exporter reads the file it starts with.
func (r *followRig) staticsFile(c followCase) *model.StaticTargetFile {
	r.t.Helper()
	r.write("targets.yaml", c.staticsDocument(r.targets))
	file, err := config.LoadStaticTargets(r.path("targets.yaml"))
	if err == nil {
		err = config.ValidateStaticTargets(file)
	}
	if err == nil {
		err = config.ValidateStaticTargetsAgainst(file, r.manager.Get())
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return file
}

// follow follows what the manager holds and did not tell of.
func (r *followRig) follow() {
	r.server.reconcile()
}

// reload puts c in force. alone, when the collectors of c are those in
// force, puts its static target file in force alone, without the manager
// telling of it, so that it is followed with the configuration it was
// followed with; otherwise both files are read again, as SIGHUP reads them.
func (r *followRig) reload(c followCase, alone bool) {
	r.t.Helper()
	if alone && r.static {
		r.manager.SetTargets(r.path("targets.yaml"), r.staticsFile(c))
		r.follow()
		return
	}
	r.write("config.yaml", c.document(r.verbose))
	if r.static {
		r.write("targets.yaml", c.staticsDocument(r.targets))
	}
	if err := r.manager.Reload(config.ReloadTriggerSignal); err != nil {
		r.t.Fatal(err)
	}
}

// countFingerprints counts, until the test ends, the collectors' definitions
// encoded, and those of them encoded while the statistics lock of the server
// was held: by whom, the count does not say, and in these tests it is the
// reload alone that takes it.
func countFingerprints(t *testing.T, server *Server) (encoded, locked *atomic.Int64) {
	t.Helper()
	encoded, locked = &atomic.Int64{}, &atomic.Int64{}
	hook := func() {
		encoded.Add(1)
		if !server.statsMu.TryLock() {
			locked.Add(1)
			return
		}
		server.statsMu.Unlock()
	}
	t.Cleanup(fingerprintedHook.Set(hook))
	return encoded, locked
}

// Following a reload encodes no collector's definition while it holds the
// statistics lock, which every probe takes to find its collector's
// statistics, and encodes each collector of the configuration it follows
// once and none of the configuration it had followed, whose fingerprints it
// kept: so a reload of 100 collectors (10 under the race detector) that
// leaves them as they were, changes every one, or removes half and adds as
// many, with a static target file read again or without one, encodes 100
// definitions, where it encoded as many again, all of them under the lock.
// The first reload after the start also encodes the collectors it started
// with that no probe had asked for, those the reload kept: before the lock
// is taken as well.
func TestFollowingAReloadEncodesNoCollectorUnderTheStatisticsLock(t *testing.T) {
	tier.Slow(t)
	n := alloctest.UnlessRaced(100, 10)
	for _, shape := range followBenchShapes {
		for _, static := range []bool{false, true} {
			where := fmt.Sprintf("%s, a static target file %v", shape.name, static)
			var targets strings.Builder
			if static {
				// Of the collectors every configuration here has.
				targets.WriteString("interval: 1m\ntargets:\n")
				for _, name := range followBenchNames(n/2, n/2) {
					fmt.Fprintf(&targets, "  - name: t_%s\n    collector: %s\n    target: http://127.0.0.1:9/%s\n", name, name, name)
				}
			}
			documents := [2]string{shape.first(n), shape.second(n)}
			r := newReloadable(t, documents[0], targets.String())
			encoded, locked := countFingerprints(t, r.server)
			for reload := 1; reload <= 3; reload++ {
				encoded.Store(0)
				before := r.server.followed.Load().generation
				r.reloadTo(documents[reload%2])
				if followed := r.server.followed.Load(); followed.generation != before+1 || followed.config != r.manager.Get() {
					t.Fatalf("%s: reload %d left generation %d followed, the configuration in force %v, want generation %d of it", where, reload, followed.generation, followed.config == r.manager.Get(), before+1)
				}
				if locked.Load() != 0 {
					t.Fatalf("%s: reload %d encoded %d collectors' definitions while the statistics lock was held, want none", where, reload, locked.Load())
				}
				if got := encoded.Load(); reload > 1 && got != int64(n) {
					t.Errorf("%s: reload %d encoded %d collectors' definitions, want %d, each collector of the new configuration once", where, reload, got, n)
				} else if reload == 1 && got > int64(2*n) {
					t.Errorf("%s: the first reload encoded %d collectors' definitions, want at most %d, each collector of both configurations once", where, got, 2*n)
				}
			}
		}
	}
}

// A static target file reloaded alone, the configuration as it was, encodes
// no collector's definition at all: the collectors are those followed.
func TestFollowingAStaticTargetFileAloneEncodesNoCollector(t *testing.T) {
	testutil.CaptureLogs(t)
	targets := map[string]*followTarget{}
	for _, name := range followCollectors {
		targets[name] = newFollowTarget(t)
	}
	first := followCase{collectors: map[string]int{"a": 0, "b": 0}, statics: map[string]followStatic{"s1": {collector: "a"}}}
	r := newFollowRig(t, false, true, targets, first)
	encoded, _ := countFingerprints(t, r.server)
	before := r.server.followed.Load()
	first.statics = map[string]followStatic{"s1": {collector: "b", variant: 1}, "s2": {collector: "a"}}
	r.reload(first, true)
	followed := r.server.followed.Load()
	if followed.generation != before.generation+1 || followed.targets != r.manager.StaticTargetFile() || followed.targetsDefined["s1"] != followed.generation || followed.defined["a"] != before.defined["a"] {
		t.Fatalf("the static target file alone left generation %d followed, its file in force %v, targets defined %v and collectors defined %v", followed.generation, followed.targets == r.manager.StaticTargetFile(), followed.targetsDefined, followed.defined)
	}
	if encoded.Load() != 0 {
		t.Errorf("following the static target file alone encoded %d collectors' definitions, want none", encoded.Load())
	}
}

// holdFirstFollowing holds the first following that is worked out from now
// on where it has been worked out and the statistics lock is not yet taken;
// reached is closed when it is there, and resume lets it go on. worked
// counts the followings worked out, that one and the later ones, which are
// not held.
func holdFirstFollowing(t *testing.T) (reached <-chan struct{}, resume func(), worked *atomic.Int64) {
	t.Helper()
	there, held := make(chan struct{}), make(chan struct{})
	worked = &atomic.Int64{}
	var once sync.Once
	hook := func() {
		if worked.Add(1) == 1 {
			close(there)
			<-held
		}
	}
	followPlannedHook.Set(hook)
	resume = func() { once.Do(func() { close(held) }) }
	t.Cleanup(func() {
		resume()
		followPlannedHook.Set(func() {})
	})
	return there, resume, worked
}

// A reload holds no lock a probe needs while it works out what following it
// is to do: a probe that comes then, and a read of the self-metrics, are
// answered before the reload's following ends. They find the configuration
// in force not yet followed, as a probe always could between the reload
// putting it in force and following it, and follow it themselves, with the
// fingerprints the reload has worked out: the probe is answered by the new
// configuration, the cached results of the collector the reload changed are
// dropped, and the reload then finds its following made, one generation and
// not two.
func TestAProbeIsAnsweredWhileAReloadWorksOutItsFollowing(t *testing.T) {
	target := testutil.SwitchTarget(t, http.StatusOK, "text/plain", "value=42\n")
	r := newReloadable(t, cachedDocument("kept", "changed"), "")
	for _, name := range []string{"kept", "changed"} {
		if outcome := probeOnce(t, r.server, probePath(name, target.URL, ""), nil); outcome.Code != http.StatusOK {
			t.Fatalf("the probe of %s before the reload was answered %d: %s", name, outcome.Code, outcome.Body)
		}
	}
	before := r.server.followed.Load()
	reached, resume, worked := holdFirstFollowing(t)
	r.write(r.path, strings.Replace(cachedDocument("kept", "changed"), "changed_value", "renamed_value", 1))
	reloaded := make(chan error, 1)
	go func() { reloaded <- r.manager.Reload(config.ReloadTriggerSignal) }()
	<-reached
	if r.server.followed.Load() != before || r.manager.Get() == before.config {
		t.Fatal("where the reload has worked out its following, the new configuration is not in force, or is followed already")
	}
	if !r.server.statsMu.TryLock() {
		t.Fatal("the reload holds the statistics lock where it has worked out its following and not yet made it")
	}
	r.server.statsMu.Unlock()
	if outcome := probeOnce(t, r.server, probePath("changed", target.URL, ""), nil); outcome.Code != http.StatusOK || !strings.Contains(outcome.Body.String(), "renamed_value 42") || target.Requests() != 3 {
		t.Fatalf("the probe that came while the reload worked out its following was answered %d after %d requests, want by the new definition, from its target, the third request: %s", outcome.Code, target.Requests(), outcome.Body)
	}
	followed := r.server.followed.Load()
	if followed.config != r.manager.Get() || followed.generation != before.generation+1 || followed.defined["kept"] != before.defined["kept"] || followed.defined["changed"] != followed.generation {
		t.Fatalf("the probe left generation %d followed, the configuration in force %v, collectors defined %v, want generation %d of it, the collector kept as it was and the changed one from then", followed.generation, followed.config == r.manager.Get(), followed.defined, before.generation+1)
	}
	if shown := selfMetrics(t, r.server); !strings.Contains(shown, `http_exporter_scrapes_total{collector="changed"} 2`) || !strings.Contains(shown, `http_exporter_cache_entries{collector="changed"} 1`) || !strings.Contains(shown, `http_exporter_cache_entries{collector="kept"} 1`) {
		t.Fatalf("the self-metrics read while the reload worked out its following do not show the changed collector's two probes, its one cached result, of the new definition, and the kept collector's:\n%s", shown)
	}
	select {
	case err := <-reloaded:
		t.Fatalf("the reload returned (%v) before its following was let go on", err)
	default:
	}
	resume()
	if err := <-reloaded; err != nil {
		t.Fatal(err)
	}
	if after := r.server.followed.Load(); after != followed {
		t.Fatalf("the reload followed again what the probe had followed: generation %d, want %d", after.generation, followed.generation)
	}
	// The reload's own, and the probe's; the read of the self-metrics found
	// the configuration followed.
	if worked.Load() != 2 {
		t.Errorf("%d followings were worked out, want 2: the reload's and the probe's", worked.Load())
	}
	if held := cachedOf(r.server, "kept"); held != 1 {
		t.Errorf("the collector the reload kept has %d cached results, want the 1 it had", held)
	}
}

// A following that another reload overtakes, between its being worked out
// and the lock being taken, is not made: it was of a configuration no longer
// in force. It is worked out again, of the configuration in force then and
// from the one still followed, so the two reloads are followed as one, as
// two with no use of the state between them always were: a collector the
// first removed and the second brought back as it was is one that stayed,
// with its cached result, and one the second changed has none.
func TestAFollowingAnotherReloadOvertakesIsWorkedOutAgain(t *testing.T) {
	testutil.CaptureLogs(t)
	stays, back, changes := cachingCollector("stays", time.Hour), cachingCollector("back", time.Hour), cachingCollector("changes", time.Hour)
	changed := cachingCollector("changes", time.Hour)
	changed.Limits.MaxResponseBytes = 2048
	server, _ := newCacheTestServer(t, stays, back, changes)
	set := model.MetricSet{Metrics: []model.Metric{{Name: "demo_value", Type: model.GaugeMetricType, Value: 1}}}
	for _, name := range []string{"stays", "back", "changes"} {
		server.cache.Put(name+"-result", name, set, time.Hour, 0, 0, time.Now())
	}
	before := server.followed.Load()
	reached, resume, worked := holdFirstFollowing(t)
	reloadTo(t, server, stays, changes)
	first := server.manager.Get()
	done := make(chan *followedConfig, 1)
	go func() { done <- server.reconcile() }()
	<-reached
	reloadTo(t, server, stays, back, changed)
	resume()
	followed := <-done
	if followed != server.followed.Load() || followed.config != server.manager.Get() || followed.config == first || followed.generation != before.generation+1 {
		t.Fatalf("the following left generation %d, of the configuration in force %v, of the one overtaken %v, want generation %d of the one in force", followed.generation, followed.config == server.manager.Get(), followed.config == first, before.generation+1)
	}
	if worked.Load() != 2 {
		t.Errorf("%d followings were worked out, want 2: the one overtaken and the one made", worked.Load())
	}
	for name, want := range map[string]uint64{"stays": before.generation, "back": before.generation, "changes": followed.generation} {
		if followed.defined[name] != want {
			t.Errorf("the collector %s is defined from generation %d, want %d", name, followed.defined[name], want)
		}
	}
	for name, want := range map[string]int{"stays": 1, "back": 1, "changes": 0} {
		if held := cachedOf(server, name); held != want {
			t.Errorf("the collector %s has %d cached results, want %d", name, held, want)
		}
	}
}
