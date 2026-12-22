package transform

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// PythonPool keeps the Python workers that run collector scripts, idle ones
// ready for the next run of the same script, and counts what they do for the
// self-metrics.
type PythonPool struct {
	mu      sync.Mutex
	idle    map[string][]*pythonWorker
	started atomic.Int64
	// stats are kept per collector, under mu. They cost a map lookup per run,
	// and are published only with the python group of the self-metrics
	// (exporter/groupmetrics.go). They belong to a collector for as long as
	// it stays: a reload that removes it retires them (Retire), and a
	// collector added again under the name gets new ones, from zero.
	stats map[string]*PythonStats
	// departed holds what was counted for the collectors whose statistics were
	// retired, plus what their runs and workers have counted since. It is
	// shown under no collector, and is part of the pool's whole count
	// (PoolSnapshot), which therefore never goes backwards. It is also the
	// statistics of a run whose collector was removed before the run took any
	// (Departed).
	departed PythonStats
	// busy counts the workers of each key that are running a script, and
	// obsolete holds the keys a reload dropped while some of their workers
	// were busy; those are stopped when they finish.
	busy     map[string]int
	obsolete map[string]bool
	// closed pools keep no worker: an idle one is stopped at once, and a busy
	// one when it finishes.
	closed bool
	// maxWorkers, when positive, bounds how many workers are alive at once
	// (starting, busy or idle), across all collectors (--python.max-workers).
	// live counts them. waiting holds the runs waiting for a worker, in line.
	// A worker going idle or stopping wakes only the first of them, which any
	// such change lets through: it takes the idle worker, evicts it, or starts
	// one in place of the stopped worker. This avoids every waiter racing for
	// it.
	maxWorkers int
	live       int
	waiting    []chan struct{}
	// maxIdle is how many workers of a script are kept idle
	// (--python.max-idle-workers), and IdleTimeout how long one is kept
	// (--python.idle-timeout); both are read under mu.
	maxIdle     int
	idleTimeout time.Duration
	// start starts a worker: startPythonWorker. It is a field so a test can
	// give the pool a stand-in whose start-up takes the time the test says,
	// rather than what an interpreter takes on the machine as it is loaded.
	start func(ctx context.Context, spec pythonSpec) (*pythonWorker, error)
	// leastScriptTimeout, when positive, is the least time a script is given,
	// whatever its limits.script_timeout (SetLeastScriptTimeout). It is for
	// the tests, as start is.
	leastScriptTimeout atomic.Int64
	// startTimeout is how long an interpreter the pool starts may take to
	// say it is ready: pythonStartupTimeout, but in the tests
	// (SetStartTimeout).
	startTimeout atomic.Int64
}

// Why a worker stopped, and how a run ended: bounded sets, so they can be
// label values.
const (
	pythonStopTimeout     = "timeout"
	pythonStopDeadline    = "deadline"
	pythonStopCrash       = "crash"
	pythonStopOutputLimit = "output_limit"
	pythonStopCancelled   = "cancelled"
	pythonStopRetired     = "retired"
	pythonStopSurplus     = "surplus"
	pythonStopIdle        = "idle"
	pythonStopReload      = "reload"
	pythonStopEvicted     = "evicted"

	pythonRunOK          = "ok"
	pythonRunScriptError = "script_error"
	pythonRunTimeout     = "timeout"
	pythonRunDeadline    = "deadline"
	pythonRunOutputLimit = "output_limit"
	pythonRunFailed      = "failed"
)

// PythonStopReasons and PythonRunOutcomes are every reason a worker stops and
// every way a run ends, so each has a series from the start.
var (
	PythonStopReasons = []string{pythonStopTimeout, pythonStopDeadline, pythonStopCrash, pythonStopOutputLimit, pythonStopCancelled, pythonStopRetired, pythonStopSurplus, pythonStopIdle, pythonStopReload, pythonStopEvicted}
	PythonRunOutcomes = []string{pythonRunOK, pythonRunScriptError, pythonRunTimeout, pythonRunDeadline, pythonRunOutputLimit, pythonRunFailed}
)

// PythonStats is one collector's worker statistics, as a run counts in them.
// A run takes them once, when its trip begins, and counts in them and no
// others however the run ends. A worker counts in the statistics of the run
// that started it for as long as it lives, and serves only runs that count
// in them (acquire). So a run or worker that outlives its collector, removed
// by a reload, is counted nowhere a collector shows. Nor is it counted for a
// collector added again under the name, which has its own statistics and
// its own workers. Every worker a collector's series show is one whose start
// they counted, and whose stop they will count.
type PythonStats struct {
	// pool is the pool that keeps them, and never changes. retired says the
	// collector they belonged to is gone (Retire); what counts in them is
	// then counted in the pool's departed. retired is read and set under the
	// pool's mu, like the counts.
	pool           *PythonPool
	retired        bool
	starting, busy int
	starts         uint64
	startFailures  uint64
	stops          map[string]uint64
	runs           map[string]uint64
}

// pythonPoolRef is the exporter's worker pool. It is behind an atomic pointer
// only so that each test can run against its own pool (IsolatePythonWorkers).
// The counts a test checks are then its own, whatever ran before it, in
// whatever order, however often.
var pythonPoolRef atomic.Pointer[PythonPool]

func init() { pythonPoolRef.Store(newPythonPool()) }

// PythonWorkers returns the worker pool.
func PythonWorkers() *PythonPool { return pythonPoolRef.Load() }

// IsolatePythonWorkers puts a fresh worker pool in place of the current one
// and returns what puts the previous pool back, stopping the fresh pool's
// workers. It is for tests, which read the pool's counts, and must not run in
// parallel with anything else using the pool.
func IsolatePythonWorkers() (restore func()) {
	pool := newPythonPool()
	previous := pythonPoolRef.Swap(pool)
	return func() {
		pythonPoolRef.Store(previous)
		pool.shutdown()
	}
}

// shutdown stops the pool's idle workers and keeps no more; a worker still
// busy stops when it finishes.
func (p *PythonPool) shutdown() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for key, workers := range p.idle {
		for _, worker := range workers {
			p.stopLocked(worker)
		}
		delete(p.idle, key)
	}
}

func newPythonPool() *PythonPool {
	pool := &PythonPool{idle: map[string][]*pythonWorker{}, stats: map[string]*PythonStats{}, busy: map[string]int{}, obsolete: map[string]bool{}, start: startPythonWorker, maxIdle: PythonDefaultMaxIdleWorkers, idleTimeout: PythonDefaultIdleTimeout}
	pool.departed = PythonStats{pool: pool, retired: true, stops: map[string]uint64{}, runs: map[string]uint64{}}
	pool.startTimeout.Store(int64(pythonStartupTimeout))
	return pool
}

// SetLeastScriptTimeout gives every script the pool runs at least this long,
// whatever its limits.script_timeout; 0 holds each to its own again. It is
// for tests. A one-millisecond script overruns the default 100ms on a busy
// enough machine, such as a test runner under the race detector alongside
// other packages' tests. A test that is not about the timeout then fails
// because of it. Such a test runs against a pool that gives its scripts a
// minute, which a slow machine makes slower but never fails. A test of the
// timeout itself sets 0.
func (p *PythonPool) SetLeastScriptTimeout(least time.Duration) {
	p.leastScriptTimeout.Store(int64(least))
}

// SetStartTimeout sets how long an interpreter the pool starts may take to
// say it is ready, which is ten seconds in the exporter. It is for tests. On
// a busy enough machine, an interpreter that starts in a tenth of a second
// can take more than the ten, and a test that is not about the start then
// fails because of it. Such a test runs against a pool that gives the start
// a minute, as it gives a script (SetLeastScriptTimeout). A test of the
// limit itself sets a short one, and starts something that never says it is
// ready.
func (p *PythonPool) SetStartTimeout(limit time.Duration) {
	p.startTimeout.Store(int64(limit))
}

// SetMaxWorkers bounds the workers alive at once, of every collector
// together; 0 leaves them unbounded.
func (p *PythonPool) SetMaxWorkers(limit int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxWorkers = limit
	// A higher limit may let every waiter through.
	for len(p.waiting) > 0 {
		p.notifyLocked()
	}
}

// ValidateMaxWorkers refuses a negative --python.max-workers.
func ValidateMaxWorkers(limit int) error {
	if limit < 0 {
		return fmt.Errorf("--python.max-workers must not be negative, got %d", limit)
	}
	return nil
}

// SetMaxIdleWorkers is how many workers of each script are kept idle once
// their runs end; 0 keeps none, so each worker stops when its run ends. It
// bounds the workers that go idle after it is set, and is set before the
// exporter runs any script.
func (p *PythonPool) SetMaxIdleWorkers(limit int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxIdle = limit
}

// ValidateMaxIdleWorkers refuses a negative --python.max-idle-workers.
func ValidateMaxIdleWorkers(limit int) error {
	if limit < 0 {
		return fmt.Errorf("--python.max-idle-workers must not be negative, got %d", limit)
	}
	return nil
}

// SetIdleTimeout is how long an idle worker is kept unused before it is
// stopped.
func (p *PythonPool) SetIdleTimeout(timeout time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.idleTimeout = timeout
}

// ValidateIdleTimeout refuses a --python.idle-timeout under a second.
func ValidateIdleTimeout(timeout time.Duration) error {
	if timeout < pythonLeastIdleTimeout {
		return fmt.Errorf("--python.idle-timeout must be at least %s, got %s; --python.max-idle-workers=0 keeps no worker idle", pythonLeastIdleTimeout, timeout)
	}
	return nil
}

// ReapInterval is how often ReapLoop should check the idle workers: every
// minute, or every half the idle timeout when that is shorter, so a worker
// is stopped at most half its timeout late, rather than a minute late for a
// timeout of a few seconds.
func (p *PythonPool) ReapInterval() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return min(pythonWorkerReapInterval, p.idleTimeout/2)
}

// notifyLocked wakes the first run waiting for a worker; mu is held.
func (p *PythonPool) notifyLocked() {
	if len(p.waiting) == 0 {
		return
	}
	first := p.waiting[0]
	p.waiting = p.waiting[1:]
	close(first)
}

// stopLocked stops a worker that is no longer counted as busy or idle, and
// frees its place; mu is held.
func (p *PythonPool) stopLocked(worker *pythonWorker) {
	worker.stop()
	p.live--
	p.notifyLocked()
}

// statsLocked returns a collector's statistics, creating them; mu is held.
func (p *PythonPool) statsLocked(collector string) *PythonStats {
	st := p.stats[collector]
	if st == nil {
		st = &PythonStats{pool: p, stops: map[string]uint64{}, runs: map[string]uint64{}}
		p.stats[collector] = st
	}
	return st
}

// Stats returns the statistics kept under a collector's name, creating them
// if there are none. The caller must know that the collector of that name is
// the one a run belongs to. A name alone does not say that, since a reload
// may have removed the collector and another may have brought one back. The
// exporter asks while it holds what a reload retires a collector's
// statistics under, for a trip whose collector has existed since the trip
// read it (exporter/pythonstats.go), and hands them to the trip's runs
// (WithScriptTimer). A run that is handed none asks by its collector's name
// when it begins, as every run did.
func (p *PythonPool) Stats(collector string) *PythonStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statsLocked(collector)
}

// Departed returns the statistics of a run whose collector a reload removed
// before the run took any. They are retired from the start, so what the run
// counts is shown under no collector, leaves nothing under the collector's
// name, and is counted for the pool as a whole.
func (p *PythonPool) Departed() *PythonStats { return &p.departed }

// Retire drops the statistics kept under the names of collectors a reload
// removed. They are no longer shown, a collector added again under one of
// the names starts from zero, and nothing is kept for a name that does not
// come back. What they had counted stays counted for the pool as a whole.
// So does what the runs and workers still holding them count from now on
// (a run that waits for a worker, runs its script or ends, and a worker
// stopped when its run ends): under no collector's name.
//
// No idle worker outlives its statistics. Workers idle now are stopped
// here, for the reload that removed their collector (pythonStopReload),
// unless the reload already stopped them (Retain, which the configuration
// manager calls before the exporter retires anything): a run of the removed
// collector may have left one since. A busy worker is stopped when its run
// ends (release).
func (p *PythonPool) Retire(collectors map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	retired := false
	for name := range collectors {
		st := p.stats[name]
		if st == nil {
			continue
		}
		delete(p.stats, name)
		st.retired, retired = true, true
		p.departed.starting += st.starting
		p.departed.busy += st.busy
		p.departed.starts += st.starts
		p.departed.startFailures += st.startFailures
		for reason, n := range st.stops {
			p.departed.stops[reason] += n
		}
		for outcome, n := range st.runs {
			p.departed.runs[outcome] += n
		}
	}
	if retired {
		p.stopRetiredLocked()
	}
}

// stopRetiredLocked stops the idle workers whose statistics are retired; mu
// is held.
func (p *PythonPool) stopRetiredLocked() {
	for key, workers := range p.idle {
		kept := workers[:0]
		for _, worker := range workers {
			if worker.stats.retired {
				p.stopLocked(worker)
				p.departed.stops[pythonStopReload]++
				continue
			}
			kept = append(kept, worker)
		}
		if len(kept) == 0 {
			delete(p.idle, key)
		} else {
			p.idle[key] = kept
		}
	}
}

// StatsKept is how many collectors the pool keeps statistics for. It is for
// tests, which hold it to the collectors there are: the names a reload
// removed must not add up.
func (p *PythonPool) StatsKept() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.stats)
}

// countedLocked is where what a run or a worker of st counts is counted: in
// st, and in the pool's departed once st is retired; mu is held.
func (p *PythonPool) countedLocked(st *PythonStats) *PythonStats {
	if st.retired {
		return &p.departed
	}
	return st
}

// statsOf returns the statistics a run of collector counts in: carried (the
// ones its trip was handed) when they belong to this pool, and otherwise the
// ones kept under the collector's name. A test may have put another pool in
// place since a trip was handed its own (IsolatePythonWorkers).
func (p *PythonPool) statsOf(carried *PythonStats, collector string) *PythonStats {
	if carried != nil && carried.pool == p {
		return carried
	}
	return p.Stats(collector)
}

// recordRun counts how a run ended, in the statistics the run took when it
// began. The pool cannot tell a script's own error from a successful answer,
// so the caller, which reads the answer, records it.
func (p *PythonPool) recordRun(st *PythonStats, outcome string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.countedLocked(st).runs[outcome]++
}

// run sends one request to a worker for spec and returns its answer line and
// how long the script ran, without starting a worker or handing it the
// request. A pooled worker that turns out to have died while idle, before it
// took the request, is replaced by another, so its death fails no scrape. A
// just-started worker that dies is the failure it looks like.
func (p *PythonPool) run(ctx context.Context, spec pythonSpec, payload []byte, timeout time.Duration) ([]byte, time.Duration, error) {
	for {
		worker, reused, err := p.acquire(ctx, spec)
		if err != nil {
			return nil, 0, err
		}
		line, ran, err := worker.call(ctx, payload, timeout)
		if err == nil {
			// For a caller that asked (WithMemoryMeasured): read while
			// the worker is this run's, before another may be handed it.
			if peak, asked := ctx.Value(workerPeakKey{}).(*int64); asked {
				*peak = workerPeakBytes(worker.cmd.Process.Pid)
			}
			p.release(spec, worker)
			return line, ran, nil
		}
		p.discard(worker, stopReason(err))
		if gone := (pythonWorkerGone{}); reused && errors.As(err, &gone) {
			continue
		}
		return nil, ran, err
	}
}

// workerPeakKey is the key a context holds, for run, where to write the
// most address space the worker that answered has had.
type workerPeakKey struct{}

func stopReason(err error) string {
	switch {
	case errors.Is(err, errPythonTimeout):
		return pythonStopTimeout
	case errors.As(err, &pythonDeadlineError{}):
		return pythonStopDeadline
	case errors.Is(err, errPythonOutputTooLarge):
		return pythonStopOutputLimit
	case errors.Is(err, context.Canceled):
		return pythonStopCancelled
	}
	return pythonStopCrash
}

// discard stops a busy worker and counts why.
func (p *PythonPool) discard(worker *pythonWorker, reason string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked(worker)
	st := p.countedLocked(worker.stats)
	st.busy--
	st.stops[reason]++
	p.unbusyLocked(worker.key)
}

// unbusyLocked counts a worker of key as no longer busy; mu is held.
func (p *PythonPool) unbusyLocked(key string) {
	p.busy[key]--
	if p.busy[key] <= 0 {
		delete(p.busy, key)
		delete(p.obsolete, key)
	}
}

// acquire gives a worker for spec: an idle one from the pool (reused then
// says so) or one it starts. The run counts in spec's statistics (the
// collector's by name, for a run that names none), and so does its worker:
// an idle worker belongs to the script and to the statistics its starting
// run counted its start in. Workers are kept by a key that carries the
// collector's name, and a name does not say whose a worker is once a reload
// has removed a collector and another has brought one back under it. A run
// of the re-added collector is not given a worker the removed collector
// started, whose stop its series would then count with no start. A
// still-running run of the removed collector, whose statistics are retired,
// is not given one the re-added collector started, which would leave that
// one's series with its stop never counted. Such a run finds no idle worker,
// since none outlives its statistics idle (Retire, release), and starts one,
// under the pool's limit like any other.
func (p *PythonPool) acquire(ctx context.Context, spec pythonSpec) (*pythonWorker, bool, error) {
	key := spec.key()
	p.mu.Lock()
	st := spec.stats
	if st == nil {
		st = p.statsLocked(spec.Collector)
	}
	p.reapLocked(time.Now())
	woken := false
	for {
		var worker *pythonWorker
		idle := p.idle[key]
		for i, w := range slices.Backward(idle) {
			// The one that went idle last, which is the last of them
			// wherever the script's workers are all of one collector's
			// statistics, as they are while the name has had one collector.
			if w.stats == st {
				worker = w
				p.idle[key] = append(idle[:i], idle[i+1:]...)
				break
			}
		}
		if worker != nil && worker.gone() {
			// It died while it was idle: stopped and counted as the crash
			// it was, and the next one, or a new one, serves the run.
			p.stopLocked(worker)
			p.countedLocked(worker.stats).stops[pythonStopCrash]++
			continue
		}
		if worker != nil {
			p.countedLocked(st).busy++
			p.busy[key]++
			p.mu.Unlock()
			return worker, true, nil
		}
		if p.maxWorkers <= 0 || p.live < p.maxWorkers || p.evictIdleLocked() {
			break
		}
		// Every worker the limit allows is starting or busy, so wait in line for
		// one to finish, within the run's own deadline. A woken waiter that still
		// finds none, because a run that never waited took it first, keeps its
		// place at the head of the line.
		wake := make(chan struct{})
		if woken {
			p.waiting = append([]chan struct{}{wake}, p.waiting...)
		} else {
			p.waiting = append(p.waiting, wake)
		}
		p.mu.Unlock()
		select {
		case <-wake:
			woken = true
		case <-ctx.Done():
			p.mu.Lock()
			select {
			case <-wake:
				// Woken as it gave up: the wake goes to the next in line.
				p.notifyLocked()
			default:
				p.waiting = slices.DeleteFunc(p.waiting, func(c chan struct{}) bool { return c == wake })
			}
			limit := p.maxWorkers
			p.mu.Unlock()
			return nil, false, fmt.Errorf("the exporter already runs %d Python workers, its --python.max-workers, and none was free in time: %w", limit, ctx.Err())
		}
		p.mu.Lock()
	}
	p.live++
	p.countedLocked(st).starting++
	p.mu.Unlock()

	p.started.Add(1)
	worker, err := p.start(ctx, spec)
	p.mu.Lock()
	defer p.mu.Unlock()
	// A reload may have retired the statistics while the worker started.
	counted := p.countedLocked(st)
	counted.starting--
	if err != nil {
		p.live--
		p.notifyLocked()
		counted.startFailures++
		return nil, false, err
	}
	worker.stats = st
	counted.starts++
	counted.busy++
	p.busy[key]++
	return worker, false, nil
}

// evictIdleLocked stops the idle worker unused for longest, of whatever
// script, to make room under --python.max-workers, and says whether there
// was one; mu is held.
func (p *PythonPool) evictIdleLocked() bool {
	var oldestKey string
	oldest := -1
	for key, workers := range p.idle {
		for i, worker := range workers {
			if oldest < 0 || worker.idleSince.Before(p.idle[oldestKey][oldest].idleSince) {
				oldestKey, oldest = key, i
			}
		}
	}
	if oldest < 0 {
		return false
	}
	workers := p.idle[oldestKey]
	worker := workers[oldest]
	workers = append(workers[:oldest], workers[oldest+1:]...)
	if len(workers) == 0 {
		delete(p.idle, oldestKey)
	} else {
		p.idle[oldestKey] = workers
	}
	p.stopLocked(worker)
	p.countedLocked(worker.stats).stops[pythonStopEvicted]++
	return true
}

func (p *PythonPool) release(spec pythonSpec, worker *pythonWorker) {
	worker.runs++
	if worker.runs >= pythonWorkerMaxRuns {
		p.discard(worker, pythonStopRetired)
		return
	}
	key := spec.key()
	p.mu.Lock()
	defer p.mu.Unlock()
	st := p.countedLocked(worker.stats)
	st.busy--
	obsolete := p.obsolete[key]
	p.unbusyLocked(key)
	if p.closed {
		p.stopLocked(worker)
		return
	}
	if obsolete || worker.stats.retired {
		// A reload removed or changed this script while it ran, or removed the
		// collector the worker was started for, whose statistics are retired.
		// The script may be in use again by a collector added again under the
		// name, and the worker does not belong to that one. So a run of a
		// removed collector that began late, when its script was no longer in
		// use, leaves no worker idle either. The stop is the reload's, counted
		// for the pool alone.
		p.stopLocked(worker)
		st.stops[pythonStopReload]++
		return
	}
	if len(p.idle[key]) >= p.maxIdle {
		p.stopLocked(worker)
		st.stops[pythonStopSurplus]++
		return
	}
	worker.idleSince = time.Now()
	p.idle[key] = append(p.idle[key], worker)
	p.notifyLocked()
}

// reapLocked stops workers idle for longer than the idle timeout, which also
// retires the workers of a script a reload replaced.
func (p *PythonPool) reapLocked(now time.Time) {
	for key, workers := range p.idle {
		kept := workers[:0]
		for _, worker := range workers {
			if now.Sub(worker.idleSince) > p.idleTimeout {
				p.stopLocked(worker)
				p.countedLocked(worker.stats).stops[pythonStopIdle]++
				continue
			}
			kept = append(kept, worker)
		}
		if len(kept) == 0 {
			delete(p.idle, key)
		} else {
			p.idle[key] = kept
		}
	}
}

// reapIdle stops the workers idle for longer than the idle timeout.
func (p *PythonPool) reapIdle(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reapLocked(now)
}

// ReapLoop stops idle workers on a timer until ctx ends, so they are stopped
// even when nothing asks for a worker any more.
func (p *PythonPool) ReapLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			p.reapIdle(now)
		}
	}
}

// Retain makes keys the scripts in use: idle workers of any other are stopped
// at once, and busy ones when they finish.
func (p *PythonPool) Retain(keys map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key := range keys {
		delete(p.obsolete, key)
	}
	for key, count := range p.busy {
		if count > 0 && !keys[key] {
			p.obsolete[key] = true
		}
	}
	for key, workers := range p.idle {
		if keys[key] {
			continue
		}
		for _, worker := range workers {
			p.stopLocked(worker)
			p.countedLocked(worker.stats).stops[pythonStopReload]++
		}
		delete(p.idle, key)
	}
}

// PythonWorkerKeys are the worker keys a configuration uses.
func PythonWorkerKeys(pythonPath string, c *model.Config) map[string]bool {
	keys := map[string]bool{}
	for i := range c.Collectors {
		x := &c.Collectors[i]
		if x.Transform.Type == "python" || x.Transform.PreScript != "" {
			path := pythonPath
			if path == "" {
				path = "python3"
			}
			keys[pythonWorkerSpec(path, x).key()] = true
		}
	}
	return keys
}

// pythonWorkerSnapshot is one collector's worker statistics at a moment.
type pythonWorkerSnapshot struct {
	Starting, Idle, Busy int
	// Waiting is the runs waiting for a worker, pool-wide only.
	Waiting               int
	Starts, StartFailures uint64
	Stops, Runs           map[string]uint64
}

// Snapshot copies the statistics kept under a collector's name and counts
// the idle workers that count in them. A name with nothing kept under it has
// counted nothing, and asking creates nothing under it: a reader may name a
// collector a reload has just removed.
func (p *PythonPool) Snapshot(collector string) pythonWorkerSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotLocked(p.stats[collector])
}

// Kept returns the statistics kept under a collector's name, or nil when
// there are none. It is for readers, and asking creates none. Like Stats, it
// is for callers that know the collector of that name is the one they mean
// (exporter/pythonstats.go).
func (p *PythonPool) Kept(collector string) *PythonStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats[collector]
}

// SnapshotOf is Snapshot for statistics a reader holds (Kept). The counts are
// read from them, whatever is kept under the collector's name by now, so a
// reader shows the counts of the collector it means. If they were retired
// after the reader took them, they are what they were then. If nil, or from
// another pool, they have counted nothing.
func (p *PythonPool) SnapshotOf(st *PythonStats) pythonWorkerSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	if st != nil && st.pool != p {
		st = nil
	}
	return p.snapshotLocked(st)
}

// snapshotLocked copies st and counts the idle workers that count in them;
// nil have counted nothing. mu is held.
func (p *PythonPool) snapshotLocked(st *PythonStats) pythonWorkerSnapshot {
	out := pythonWorkerSnapshot{Stops: map[string]uint64{}, Runs: map[string]uint64{}}
	if st == nil {
		return out
	}
	out.Starting, out.Busy, out.Starts, out.StartFailures = st.starting, st.busy, st.starts, st.startFailures
	maps.Copy(out.Stops, st.stops)
	maps.Copy(out.Runs, st.runs)
	for _, workers := range p.idle {
		for _, worker := range workers {
			if worker.stats == st {
				out.Idle++
			}
		}
	}
	return out
}

// PoolSnapshot sums the statistics of every collector the pool has served,
// including collectors a reload has since removed, whose counts the pool
// keeps together (departed), so its counters never go backwards.
func (p *PythonPool) PoolSnapshot() pythonWorkerSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := pythonWorkerSnapshot{Stops: map[string]uint64{}, Runs: map[string]uint64{}}
	out.Waiting = len(p.waiting)
	sum := func(st *PythonStats) {
		out.Starting += st.starting
		out.Busy += st.busy
		out.Starts += st.starts
		out.StartFailures += st.startFailures
		for reason, n := range st.stops {
			out.Stops[reason] += n
		}
		for outcome, n := range st.runs {
			out.Runs[outcome] += n
		}
	}
	for _, st := range p.stats {
		sum(st)
	}
	sum(&p.departed)
	for _, workers := range p.idle {
		out.Idle += len(workers)
	}
	return out
}
