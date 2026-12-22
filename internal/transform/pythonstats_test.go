package transform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A collector's worker statistics follow a reload (PythonStats, Retire): the
// tests here hold the pool to it with workers that have no interpreter, so
// that a run is held where the test says, at its worker's start or in its
// script, for as long as the test says, and released by the test. The
// exporter's own tests make the reloads (exporter/pythonstats_http_test.go).

// fakeWorker is a worker with no process, which a pool driven by hand starts,
// lends, takes back and stops as it does any other: nothing is ever run in
// it.
func fakeWorker(spec pythonSpec) *pythonWorker {
	return &pythonWorker{collector: spec.Collector, key: spec.key(), cmd: &exec.Cmd{}, lines: make(chan pythonLine, 1), exited: make(chan struct{}), stderr: &tailBuffer{max: pythonStderrTail}}
}

// scriptedOK is the answer of a script that ran and emitted nothing.
const scriptedOK = `{"ok": true, "metrics": []}`

// scriptedWorkers stand in for the interpreters of a pool. A worker takes a
// request as an interpreter does, says it has it, and answers that the
// script emitted nothing. While holdStarts is set, a start says on starts
// that it has begun and goes on when it is told how it ends; while holdRuns
// is set, a run says on runs that its script is running and ends when it is
// given the answer.
type scriptedWorkers struct {
	holdStarts, holdRuns atomic.Bool
	starts               chan chan error
	runs                 chan chan string
}

// scriptWorkers gives the pool stand-ins for its interpreters.
func scriptWorkers(pool *PythonPool) *scriptedWorkers {
	s := &scriptedWorkers{starts: make(chan chan error, 64), runs: make(chan chan string, 64)}
	pool.start = func(_ context.Context, spec pythonSpec) (*pythonWorker, error) {
		if s.holdStarts.Load() {
			ends := make(chan error)
			s.starts <- ends
			if err := <-ends; err != nil {
				return nil, err
			}
		}
		requestRead, requestWrite, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		worker := fakeWorker(spec)
		worker.requests = requestWrite
		go func() {
			// Stopping the worker closes its requests, which ends this.
			defer closeFiles(requestRead)
			requests := bufio.NewReader(requestRead)
			for {
				if _, err := requests.ReadString('\n'); err != nil {
					return
				}
				worker.lines <- pythonLine{data: []byte(pythonRequestTaken)}
				answer := scriptedOK
				if s.holdRuns.Load() {
					held := make(chan string)
					s.runs <- held
					answer = <-held
				}
				worker.lines <- pythonLine{data: []byte(answer)}
			}
		}()
		return worker, nil
	}
	return s
}

// runScripted runs the collector's transform script in the pool in place, in
// a goroutine of its own, and returns where its error arrives when it ends.
func runScripted(name string) <-chan error {
	done := make(chan error, 1)
	go func() {
		c := workerCollector(name, `metric(name="v", value=1)`)
		r := &fetch.HTTPResponse{StatusCode: 200, Body: []byte("x"), Headers: http.Header{}}
		_, err := executePython(context.Background(), "python3", c.Transform.Script, &decode.Decoded{Kind: "text", Data: "x", Raw: r.Body}, r, c)
		done <- err
	}()
	return done
}

// noWorkerStatistics fails the test unless nothing is counted under the
// collector's name: no worker starting, busy or idle, none started, failed
// to start or stopped, and no run.
func noWorkerStatistics(t *testing.T, where string, pool *PythonPool, collector string) {
	t.Helper()
	got := pool.Snapshot(collector)
	if got.Starting != 0 || got.Busy != 0 || got.Idle != 0 || got.Starts != 0 || got.StartFailures != 0 || len(got.Stops) != 0 || len(got.Runs) != 0 {
		t.Errorf("%s: %+v is counted under %s, want nothing", where, got, collector)
	}
}

// A run that is under way when a reload removes its collector, and the
// collector's statistics are retired, counts under no collector's name,
// wherever it was then: waiting for a worker under --python.max-workers,
// starting its worker, or running its script. It leaves no statistics under
// the name, and where the collector has been added again by the time the run
// goes on, that one's are still at zero when the run has ended: its worker
// started, the worker busy, and the run's outcome are counted for the pool as
// a whole and for nothing else. The run leaves no worker idle: its worker is
// stopped when the run ends, for the reload, under no collector's name,
// whether the script is in use again by then or not, and the collector added
// again starts a worker of its own and counts from zero.
//
// The pool is called as the exporter calls it: a reload that removes the
// collector makes the scripts still in use the ones kept (Retain, by the
// configuration manager) and then retires the collector's statistics (Retire,
// where the server drops its own), and the reload that brings the collector
// back makes its script one of those kept again.
func TestARunUnderWayWhenItsStatisticsAreRetiredCountsUnderNoName(t *testing.T) {
	for _, state := range []string{"waiting for a worker", "starting its worker", "running its script"} {
		for _, back := range []bool{false, true} {
			where := fmt.Sprintf("a run %s, the collector added again %v", state, back)
			t.Run(where, func(t *testing.T) {
				usePythonPool(t)
				pool := PythonWorkers()
				workers := scriptWorkers(pool)
				// What the pool has counted for another collector when the
				// run begins, which stays that collector's, and the scripts
				// in use when the collector is removed.
				others := 0
				gone := pythonWorkerSpec("python3", workerCollector("gone", `metric(name="v", value=1)`)).key()
				inUse := map[string]bool{pythonWorkerSpec("python3", workerCollector("other", `metric(name="v", value=1)`)).key(): true}
				var ended <-chan error
				goOn := func() {}
				switch state {
				case "waiting for a worker":
					pool.SetMaxWorkers(1)
					workers.holdRuns.Store(true)
					other := runScripted("other")
					held := <-workers.runs
					ended = runScripted("gone")
					testutil.WaitFor(t, "the run to wait for a worker", func() bool { return pool.PoolSnapshot().Waiting == 1 })
					others = 1
					goOn = func() {
						held <- scriptedOK
						if err := <-other; err != nil {
							t.Fatal(err)
						}
						(<-workers.runs) <- scriptedOK
					}
				case "starting its worker":
					workers.holdStarts.Store(true)
					ended = runScripted("gone")
					starts := <-workers.starts
					goOn = func() { starts <- nil }
				case "running its script":
					workers.holdRuns.Store(true)
					ended = runScripted("gone")
					held := <-workers.runs
					goOn = func() { held <- scriptedOK }
				}
				before := pool.PoolSnapshot()
				pool.Retain(inUse)
				pool.Retire(map[string]bool{"gone": true})
				if got := pool.PoolSnapshot(); !reflect.DeepEqual(got, before) {
					t.Errorf("retiring a collector's statistics changed what the pool counts as a whole: %+v, was %+v", got, before)
				}
				noWorkerStatistics(t, "while the run is held", pool, "gone")
				kept := others
				if back {
					// The reload that adds the collector again keeps its
					// script, and the exporter makes statistics for it when
					// a trip of it first asks.
					inUse[gone] = true
					pool.Retain(inUse)
					pool.Stats("gone")
					kept++
				}
				goOn()
				if err := <-ended; err != nil {
					t.Fatal(err)
				}
				noWorkerStatistics(t, "when the run has ended", pool, "gone")
				if got := pool.StatsKept(); got != kept {
					t.Errorf("the pool keeps the statistics of %d collectors, want %d", got, kept)
				}
				// The run's worker was stopped when the run ended, for the
				// reload. The run that waited for a worker started its own
				// in the place of the other collector's, which had gone
				// idle and was evicted for it.
				want := pythonWorkerSnapshot{Starts: uint64(1 + others), Stops: map[string]uint64{pythonStopReload: 1}, Runs: map[string]uint64{pythonRunOK: uint64(1 + others)}}
				if others > 0 {
					want.Stops[pythonStopEvicted] = uint64(others)
				}
				if got := pool.PoolSnapshot(); !reflect.DeepEqual(got, want) {
					t.Errorf("the pool as a whole counts %+v, want %+v: the run's worker started, and stopped for the reload when the run ended", got, want)
				}
				if !back {
					return
				}
				workers.holdStarts.Store(false)
				workers.holdRuns.Store(false)
				pool.SetMaxWorkers(0)
				if err := <-runScripted("gone"); err != nil {
					t.Fatal(err)
				}
				want = pythonWorkerSnapshot{Idle: 1, Starts: 1, Stops: map[string]uint64{}, Runs: map[string]uint64{pythonRunOK: 1}}
				if got := pool.Snapshot("gone"); !reflect.DeepEqual(got, want) {
					t.Errorf("the collector added again counts %+v after its first run, want %+v", got, want)
				}
			})
		}
	}
}

// A run that has given its worker back when its collector's statistics are
// retired, and has not yet said how it ended, says it for the pool as a
// whole alone: the outcome is counted under no collector's name, and makes
// no statistics under the name. The worker it gave back, idle when the
// statistics are retired, is stopped with them, for the reload.
func TestARunEndingWhenItsStatisticsAreRetiredCountsItsOutcomeUnderNoName(t *testing.T) {
	usePythonPool(t)
	pool := PythonWorkers()
	pool.start = func(_ context.Context, spec pythonSpec) (*pythonWorker, error) { return fakeWorker(spec), nil }
	spec := pythonSpec{Path: "python3", Collector: "gone"}
	spec.stats = pool.statsOf(nil, "gone")
	worker, _, err := pool.acquire(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	pool.release(spec, worker)
	pool.Retire(map[string]bool{"gone": true})
	pool.recordRun(spec.stats, pythonRunScriptError)
	noWorkerStatistics(t, "when the run has ended", pool, "gone")
	if got := pool.StatsKept(); got != 0 {
		t.Errorf("the pool keeps the statistics of %d collectors, want none", got)
	}
	want := pythonWorkerSnapshot{Starts: 1, Stops: map[string]uint64{pythonStopReload: 1}, Runs: map[string]uint64{pythonRunScriptError: 1}}
	if got := pool.PoolSnapshot(); !reflect.DeepEqual(got, want) {
		t.Errorf("the pool as a whole counts %+v, want %+v: the worker started, and stopped for the reload, and the run ended in a script error", got, want)
	}
}

// A run that asks the pool for a worker only after its statistics were
// retired counts under no collector's name either, though the collector may
// have been added again by then: the second script of a trip whose
// collector was removed while its first ran, which counts in the statistics
// the trip took, and a run of a trip that read a collector removed before
// the trip took any, which is handed the pool's departed. Its worker's
// start, a start that fails, the worker stopped for a script that timed out
// and the run's outcome are counted for the pool as a whole, and the
// collector added again is still at zero. The run starts a worker of its
// own, though the script may no longer be in use, and leaves none idle: the
// worker is stopped when the run ends, for the reload that removed its
// collector, rather than kept until the idle timeout for a script nothing
// runs any more.
func TestARunBegunAfterItsStatisticsWereRetiredCountsUnderNoName(t *testing.T) {
	for _, took := range []string{"the collector's statistics, retired since", "the pool's departed"} {
		for _, ends := range []string{"well", "with its worker failing to start", "with its script timing out"} {
			t.Run(took+", ending "+ends, func(t *testing.T) {
				usePythonPool(t)
				pool := PythonWorkers()
				fails := ends == "with its worker failing to start"
				pool.start = func(_ context.Context, spec pythonSpec) (*pythonWorker, error) {
					if fails {
						return nil, errors.New("the interpreter did not start")
					}
					return fakeWorker(spec), nil
				}
				spec := pythonSpec{Path: "python3", Collector: "gone"}
				spec.stats = pool.Departed()
				if took != "the pool's departed" {
					spec.stats = pool.statsOf(nil, "gone")
					pool.Retire(map[string]bool{"gone": true})
				}
				pool.Stats("gone")
				want := pythonWorkerSnapshot{Stops: map[string]uint64{}, Runs: map[string]uint64{}}
				worker, _, err := pool.acquire(context.Background(), spec)
				switch ends {
				case "well":
					want.Starts, want.Stops[pythonStopReload], want.Runs[pythonRunOK] = 1, 1, 1
					pool.release(spec, worker)
					pool.recordRun(spec.stats, pythonRunOK)
				case "with its worker failing to start":
					if err == nil {
						t.Fatal("the worker started")
					}
					want.StartFailures, want.Runs[pythonRunFailed] = 1, 1
					pool.recordRun(spec.stats, pythonRunFailed)
				case "with its script timing out":
					want.Starts, want.Stops[pythonStopTimeout], want.Runs[pythonRunTimeout] = 1, 1, 1
					pool.discard(worker, pythonStopTimeout)
					pool.recordRun(spec.stats, pythonRunTimeout)
				}
				noWorkerStatistics(t, "when the run has ended", pool, "gone")
				if got := pool.PoolSnapshot(); !reflect.DeepEqual(got, want) {
					t.Errorf("the pool as a whole counts %+v, want %+v", got, want)
				}
				if got := pool.StatsKept(); got != 1 {
					t.Errorf("the pool keeps the statistics of %d collectors, want those of the collector added again", got)
				}
			})
		}
	}
}

// A script's run counts in the statistics its trip carries with its script
// timer, and asks for none by its collector's name: the runs of a trip that
// carries the pool's departed, as the trip of a collector a reload removed
// does, count under no name and leave nothing under the collector's, each in
// a worker it starts and leaves stopped, and those of a trip that carries a
// collector's statistics count there, under whatever name the run's own
// collector has, in a worker of those statistics. A run under a timer that
// carries none, or under no timer, counts under its collector's name, as
// every run did, in a worker of its collector's: it is not given the idle
// worker of the script that counts in the statistics the other trip carried.
func TestARunCountsInTheStatisticsItsTripCarries(t *testing.T) {
	usePythonPool(t)
	pool := PythonWorkers()
	scriptWorkers(pool)
	// The worker of the carried statistics and the collector's own are of
	// one script, and both stay idle.
	pool.SetMaxIdleWorkers(2)
	c := workerCollector("gone", `metric(name="v", value=1)`)
	r := &fetch.HTTPResponse{StatusCode: 200, Body: []byte("x"), Headers: http.Header{}}
	run := func(ctx context.Context) {
		t.Helper()
		if _, err := executePython(ctx, "python3", c.Transform.Script, &decode.Decoded{Kind: "text", Data: "x", Raw: r.Body}, r, c); err != nil {
			t.Fatal(err)
		}
	}
	departed, timer := WithScriptTimer(context.Background(), pool.Departed())
	run(departed)
	run(departed)
	noWorkerStatistics(t, "after the runs of a trip that carries the pool's departed", pool, "gone")
	if got := pool.StatsKept(); got != 0 {
		t.Errorf("the pool keeps the statistics of %d collectors after the runs of a removed collector, want none", got)
	}
	if got := pool.PoolSnapshot(); got.Starts != 2 || got.Runs[pythonRunOK] != 2 || got.Idle != 0 || got.Stops[pythonStopReload] != 2 {
		t.Errorf("the pool as a whole counts %+v, want two runs, each in a worker started and stopped", got)
	}
	if _, ran := timer.Seconds(); !ran {
		t.Error("the timer that carries statistics did not time the runs")
	}
	carried, _ := WithScriptTimer(context.Background(), pool.Stats("carried"))
	run(carried)
	noWorkerStatistics(t, "after the run of a trip that carries another's statistics", pool, "gone")
	if got := pool.Snapshot("carried"); got.Runs[pythonRunOK] != 1 || got.Idle != 1 || got.Starts != 1 {
		t.Errorf("the statistics the trip carries count %+v, want the run and the worker it started, idle", got)
	}
	bare, _ := WithScriptTimer(context.Background(), nil)
	run(bare)
	run(context.Background())
	if got := pool.Snapshot("gone"); got.Runs[pythonRunOK] != 2 || got.Idle != 1 || got.Starts != 1 {
		t.Errorf("the collector counts %+v after two runs that carried no statistics, want both, in one worker it started, idle", got)
	}
	if got := pool.Snapshot("carried"); got.Idle != 1 || got.Starts != 1 {
		t.Errorf("the statistics the trip carried count %+v once the collector's own runs have ended, want their worker idle still", got)
	}
}

// A worker that is idle when its collector's statistics are retired is
// stopped under no collector's name, for the reload that removed the
// collector: by the reload itself, which stops the workers of the scripts no
// longer in use before the statistics are retired, and its stop is then
// shown under no collector afterwards; or, where the reload left it, a run of
// the removed collector having given it back since, with the statistics. The
// stop is counted for the pool as a whole. The collector added again under
// the name, with the same script, has counted no stop and is given no worker
// of the removed collector: its first run starts one. The idle worker of a
// collector that stays is left as it is.
func TestTheStopOfARemovedCollectorsWorkerIsCountedForThePoolAlone(t *testing.T) {
	for _, stopped := range []string{"by the reload, before the statistics are retired", "with the statistics, where the reload left it"} {
		t.Run(stopped, func(t *testing.T) {
			usePythonPool(t)
			pool := PythonWorkers()
			pool.start = func(_ context.Context, spec pythonSpec) (*pythonWorker, error) { return fakeWorker(spec), nil }
			spec, stays := pythonSpec{Path: "python3", Collector: "gone"}, pythonSpec{Path: "python3", Collector: "stays"}
			var worker *pythonWorker
			for _, of := range []*pythonSpec{&spec, &stays} {
				of.stats = pool.statsOf(nil, of.Collector)
				started, _, err := pool.acquire(context.Background(), *of)
				if err != nil {
					t.Fatal(err)
				}
				pool.release(*of, started)
				if of == &spec {
					worker = started
				}
			}
			if got := pool.Snapshot("gone"); got.Idle != 1 || got.Starts != 1 {
				t.Fatalf("the collector counts %+v before it is removed, want a worker started and idle", got)
			}
			if stopped == "by the reload, before the statistics are retired" {
				pool.Retain(map[string]bool{stays.key(): true})
				if got := pool.Snapshot("gone").Stops[pythonStopReload]; got != 1 {
					t.Fatalf("the collector counts %d stops for the reload while it has its statistics, want 1", got)
				}
			}
			pool.Retire(map[string]bool{"gone": true})
			if got := pool.PoolSnapshot(); got.Stops[pythonStopReload] != 1 || len(got.Stops) != 1 || got.Idle != 1 {
				t.Errorf("the pool as a whole counts %+v, want the removed collector's worker stopped for the reload, and the other collector's idle", got)
			}
			// The reload that adds the collector again, as it was.
			pool.Retain(map[string]bool{stays.key(): true, spec.key(): true})
			again := pythonSpec{Path: "python3", Collector: "gone"}
			again.stats = pool.Stats("gone")
			noWorkerStatistics(t, "when the collector has been added again", pool, "gone")
			taken, reused, err := pool.acquire(context.Background(), again)
			if err != nil || reused || taken == worker {
				t.Fatalf("the collector added again was given the removed collector's worker (reused %v), or none: %v", reused, err)
			}
			want := pythonWorkerSnapshot{Starts: 1, Busy: 1, Stops: map[string]uint64{}, Runs: map[string]uint64{}}
			if got := pool.Snapshot("gone"); !reflect.DeepEqual(got, want) {
				t.Errorf("the collector added again counts %+v, want %+v", got, want)
			}
			want = pythonWorkerSnapshot{Starts: 1, Idle: 1, Stops: map[string]uint64{}, Runs: map[string]uint64{}}
			if got := pool.Snapshot("stays"); !reflect.DeepEqual(got, want) {
				t.Errorf("the collector that stayed counts %+v, want %+v", got, want)
			}
			if got := pool.PoolSnapshot(); got.Stops[pythonStopReload] != 1 || len(got.Stops) != 1 {
				t.Errorf("the pool as a whole counts the stops %v, want the one for the reload", got.Stops)
			}
		})
	}
}

// The pool keeps statistics for the collectors there are and no others: over
// reloads that each give the one collector another name, the statistics of
// every name it had are dropped, so what is kept does not grow with the
// reloads. What every one of them counted stays counted for the pool as a
// whole, which never counts less than it did. Asking what is counted under a
// name nothing is kept for keeps nothing for it either.
func TestTheStatisticsKeptDoNotGrowWithTheCollectorsRemoved(t *testing.T) {
	usePythonPool(t)
	pool := PythonWorkers()
	pool.start = func(_ context.Context, spec pythonSpec) (*pythonWorker, error) { return fakeWorker(spec), nil }
	const renames = 200
	var was pythonWorkerSnapshot
	for i := range renames {
		name := fmt.Sprintf("renamed_%d", i)
		spec := pythonSpec{Path: "python3", Collector: name}
		spec.stats = pool.statsOf(nil, name)
		worker, _, err := pool.acquire(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		pool.release(spec, worker)
		pool.recordRun(spec.stats, pythonRunOK)
		if got := pool.StatsKept(); got != 1 {
			t.Fatalf("the pool keeps the statistics of %d collectors while it has one, after %d renames", got, i)
		}
		// The reload: the script's workers are stopped, and the statistics
		// of the name the collector had are retired.
		pool.Retain(nil)
		pool.Retire(map[string]bool{name: true})
		noWorkerStatistics(t, "when the collector has another name", pool, name)
		whole := pool.PoolSnapshot()
		if whole.Starts < was.Starts || whole.Runs[pythonRunOK] < was.Runs[pythonRunOK] || whole.Stops[pythonStopReload] < was.Stops[pythonStopReload] {
			t.Fatalf("the pool as a whole counts %+v after %d renames, less than the %+v it counted", whole, i, was)
		}
		was = whole
	}
	if got := pool.StatsKept(); got != 0 {
		t.Errorf("the pool keeps the statistics of %d collectors after %d renames, want none", got, renames)
	}
	if was.Starts != renames || was.Runs[pythonRunOK] != renames || was.Stops[pythonStopReload] != renames || was.Idle != 0 || was.Busy != 0 {
		t.Errorf("the pool as a whole counts %+v, want %d workers started and stopped for the reload, and %d runs", was, renames, renames)
	}
}

// A run counts in the statistics its trip was handed only when they are the
// pool's it runs in: a test may have put another pool in place since, and
// the run then counts in those kept under its collector's name there, as a
// run does that was handed none.
func TestStatisticsOfAnotherPoolAreNotCountedIn(t *testing.T) {
	usePythonPool(t)
	former := PythonWorkers()
	carried := former.Stats("moved")
	usePythonPool(t)
	pool := PythonWorkers()
	if got := pool.statsOf(carried, "moved"); got == carried || got != pool.Stats("moved") {
		t.Error("a run counts in the statistics of a pool it does not run in")
	}
	own := pool.Stats("moved")
	if got := pool.statsOf(own, "other"); got != own {
		t.Error("a run does not count in the statistics its trip was handed")
	}
	if got := pool.statsOf(pool.Departed(), "moved"); got != pool.Departed() {
		t.Error("a run of a collector removed before it began does not count in the pool's departed")
	}
}

// Runs and reloads at once, under the race detector: runs of a collector
// that stays and of one that reloads remove and add again go on while the
// second's statistics are retired and made anew, and its script's workers
// stopped. Every run is counted once, for the pool as a whole; the collector
// that stays has counted every one of its own; and when all have ended no
// worker is counted as starting or busy.
func TestRunsAndRetiringTogetherCountEveryRunOnce(t *testing.T) {
	usePythonPool(t)
	pool := PythonWorkers()
	scriptWorkers(pool)
	const runners, each = 4, 25
	var running sync.WaitGroup
	failures := make(chan error, 2*runners*each)
	for range runners {
		for _, name := range []string{"kept", "gone"} {
			running.Go(func() {
				for range each {
					if err := <-runScripted(name); err != nil {
						failures <- err
					}
				}
			})
		}
	}
	stop, reloaded := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(reloaded)
		gone := pythonWorkerSpec("python3", workerCollector("gone", `metric(name="v", value=1)`)).key()
		kept := pythonWorkerSpec("python3", workerCollector("kept", `metric(name="v", value=1)`)).key()
		for {
			select {
			case <-stop:
				return
			default:
			}
			pool.Retain(map[string]bool{kept: true})
			pool.Retire(map[string]bool{"gone": true})
			pool.Retain(map[string]bool{kept: true, gone: true})
			pool.Stats("gone")
			pool.PoolSnapshot()
			pool.Snapshot("gone")
		}
	}()
	running.Wait()
	close(stop)
	<-reloaded
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	whole := pool.PoolSnapshot()
	if got := whole.Runs[pythonRunOK]; got != 2*runners*each || len(whole.Runs) != 1 {
		t.Errorf("the pool as a whole counts the runs %v, want %d that ended ok", whole.Runs, 2*runners*each)
	}
	if whole.Starting != 0 || whole.Busy != 0 {
		t.Errorf("the pool counts %d workers starting and %d busy when every run has ended", whole.Starting, whole.Busy)
	}
	if got := pool.Snapshot("kept").Runs[pythonRunOK]; got != runners*each {
		t.Errorf("the collector that stayed counts %d runs, want its %d", got, runners*each)
	}
	if got := pool.Snapshot("gone"); got.Runs[pythonRunOK] > runners*each || got.Starting != 0 || got.Busy != 0 {
		t.Errorf("the collector added again counts %+v, want no more runs than the %d of its name and no worker starting or busy", got, runners*each)
	}
	if got := pool.StatsKept(); got != 2 {
		t.Errorf("the pool keeps the statistics of %d collectors, want the two there are", got)
	}
}
