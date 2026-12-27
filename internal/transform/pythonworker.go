package transform

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// PythonLibraries are the third-party libraries the image installs, under the
// names a collector may declare them by: the package name or the import name.
var PythonLibraries = map[string]bool{"lxml": true, "PyYAML": true, "yaml": true, "python-dateutil": true, "dateutil": true}

// Python scripts run in long-lived worker interpreters, not in a fresh
// process per scrape. Starting CPython and importing lxml, PyYAML or dateutil
// takes tens to hundreds of milliseconds, while a typical collector script
// runs in well under one. A worker pays the start-up once and then serves
// scrape after scrape.
//
// Isolation. A worker only ever runs one collector's scripts. Workers are
// pooled per collector, interpreter, declared libraries, output limit and
// script text. So a script cannot see or disturb another collector's state,
// and a reloaded script gets fresh workers instead of inheriting the old
// one's module state. Each run gets a fresh set of globals. The same sandbox
// as before is installed once, at start-up, before any script runs.
//
// Protocol. Requests go to the worker on file descriptor 3 and answers come
// back on file descriptor 4, one JSON document per line. Neither is stdin or
// stdout, so a script that prints, or reads stdin, cannot corrupt the stream.
// Its output is captured per run, as before. The worker's stdin and stdout
// are /dev/null, and stderr is kept, bounded, for error messages.
//
// A worker that has read and parsed a request says so on a line of its own
// before it runs the script, and then answers with the result
// (pythonWorker.call).
//
// Time. limits.script_timeout bounds the run of a script. Its clock starts
// when the worker says it has the request. It does not bound:
//   - the interpreter's start, which, with importing the collector's
//     declared libraries, has its own budget;
//   - handing the worker the request, which takes as long as the response
//     is large. That is bounded by the probe's deadline, and by
//     pythonHandoverTimeout where that is later or there is none.
// A script that overruns is not interrupted inside the interpreter, because
// Python cannot do that reliably. Instead the worker is killed, and the next
// scrape starts another. A script that the probe's deadline ends first is
// stopped the same way, but reported and counted as that, not as overrunning
// script_timeout.
//
// Lifetime. A worker that fails in any way is discarded. A healthy one is
// reused up to pythonWorkerMaxRuns times, so a slow leak in a script or a
// library cannot grow without bound. Once a burst of concurrent scrapes has
// passed, at most --python.max-idle-workers are kept per pool. The default is
// one, since each is a process of 11 MB or more that a collector scraped one
// at a time never uses. 0 keeps none, and each worker stops when its run
// ends. Idle workers are stopped after --python.idle-timeout, two minutes by
// default. This is checked every PythonPool.ReapInterval whether or not
// anything runs Python, so a collector nobody scrapes any more does not keep
// its interpreters. Two minutes is twice the longest scrape interval in
// common use: a collector scraped every minute or more often keeps its one
// worker warm through a late or a missed scrape, instead of paying for an
// interpreter's start every time.
//
// A reload at once stops the idle workers of scripts it removed or changed,
// and stops those still busy when they finish. It does the same for the
// workers of a collector it removed, whose statistics are retired
// (PythonStats), even if a later reload has brought the collector back as it
// was by then: that one starts workers of its own.
//
// An idle worker can die: the kernel may kill it for memory, and a script
// can arm a signal that outlives its run. A worker found dead when it is
// taken from the pool is replaced. One that turns out dead before it took
// the request, when nothing of the script has run, costs the scrape another
// worker instead of a failure (PythonPool.run).
//
// When the exporter exits, an idle worker sees its request pipe close and
// exits too. A busy one is not reading the pipe, and when the exporter is
// killed nobody is left to stop it. So every worker also watches for the
// process that started it: a launcher thread checks once a second whether
// its parent is still that process, and ends the worker when it is not. The
// worker does this itself, instead of asking the kernel to signal it when
// its parent dies, because that request is tied to the exporter thread that
// started the worker, which the Go runtime may end long before the exporter
// does.

const (
	// pythonStartupTimeout is how long an interpreter may take to say it is
	// ready: every pool's start timeout, which only a test changes
	// (PythonPool.SetStartTimeout).
	pythonStartupTimeout = 10 * time.Second
	// pythonHandoverTimeout is how long a worker may take to read and parse a
	// request when the probe's deadline does not end it sooner. It is far
	// longer than the largest response takes, and short enough that a worker
	// that has stopped reading does not hold a scrape without a deadline forever.
	pythonHandoverTimeout = 30 * time.Second
	pythonWorkerMaxRuns   = 1000
	// PythonDefaultMaxIdleWorkers is the default of --python.max-idle-workers.
	PythonDefaultMaxIdleWorkers = 1
	// PythonDefaultIdleTimeout is the default of --python.idle-timeout.
	PythonDefaultIdleTimeout = 2 * time.Minute
	// pythonLeastIdleTimeout is the shortest --python.idle-timeout: below a
	// second the reaper would wake all the time for workers that hardly
	// outlive their run, which --python.max-idle-workers=0 does outright.
	pythonLeastIdleTimeout = time.Second
	// pythonWorkerReapInterval is how often, at most, idle workers are
	// checked against the idle timeout (PythonPool.ReapInterval).
	pythonWorkerReapInterval = time.Minute
	pythonStderrTail         = 4096
	pythonDefaultMaxOutput   = 1 << 20
)

var (
	errPythonTimeout        = errors.New("python script timed out")
	errPythonOutputTooLarge = errors.New("python output exceeds limit")
)

// pythonDeadlineError is a run the probe's deadline ended, rather than
// limits.script_timeout: started says whether the script had started, and
// ran for how long it had run.
type pythonDeadlineError struct {
	started bool
	ran     time.Duration
}

func (e pythonDeadlineError) Error() string {
	return "the probe's deadline ended the python script"
}

// Unwrap makes the error the deadline it is.
func (e pythonDeadlineError) Unwrap() error { return context.DeadlineExceeded }

// pythonWorkerGone is a worker found dead before it took a request, so that
// nothing of the script has run and another worker can run it.
type pythonWorkerGone struct{ err error }

func (e pythonWorkerGone) Error() string { return e.err.Error() }

func (e pythonWorkerGone) Unwrap() error { return e.err }

// pythonRequestTaken is the line a worker writes when it has read and parsed
// a request, before it runs the script.
const pythonRequestTaken = `{"started": true}`

// The other lines a worker cannot do without, as the launcher writes them,
// with the ", " and ": " separators json.dumps uses: the line saying it is
// ready, the answer to a transform's script that emitted no metric and
// printed nothing, and the answer to a pre-script that printed nothing and
// left None in data.
const (
	pythonReadyLine          = `{"ok": true, "ready": true}`
	pythonEmptyMetricsAnswer = `{"ok": true, "log": "", "metrics": []}`
	pythonNoDataAnswer       = `{"ok": true, "log": "", "data": null}`
)

// MinPythonOutputBytes is the smallest value a set limits.max_output_bytes
// may have: 38 bytes. That is the longest of the lines every worker must get
// through the limit, without the line break, which is not counted
// (readAnswers).
//   - Under 27 bytes the worker's ready line does not fit, so no worker
//     starts and every scrape fails as a failed start.
//   - From 27 bytes a worker starts and says of each request that it has it
//     (17 bytes), and its errors are cut to fit (failed). An answer is not
//     cut. The shortest answer a pre-script gets is 34 bytes with a
//     one-digit number left in data, 35 with {}, [] or "", and 37 with
//     None. The shortest a transform's script gets is the 38 of no metric.
//
// Those figures are for a script that prints nothing; what it prints is in
// the answer's log. So under a smaller limit a transform's script could only
// fail, and a pre-script could leave in data nothing written longer than
// None. The configuration is refused with such a limit when it loads
// (config.Validate), and also by the schema where the size is a number.
//
// The loader holds this floor, not the worker and not the pool. A worker
// runs under whatever limit it is given and cuts an error to it, which the
// tests of that rely on. A test holds the constant to what the launcher
// writes, so it cannot fall behind when an answer gains or loses a key.
const MinPythonOutputBytes = max(len(pythonReadyLine), len(pythonRequestTaken), len(pythonEmptyMetricsAnswer), len(pythonNoDataAnswer))

// pythonLibraryModules are the modules a declared library preloads. Importing
// them at start-up keeps their import time out of script_timeout, and lets a
// library that imports a module the sandbox blocks, such as threading, load
// before the sandbox is installed.
var pythonLibraryModules = map[string][]string{
	"lxml":            {"lxml", "lxml.etree", "lxml.html"},
	"PyYAML":          {"yaml"},
	"yaml":            {"yaml"},
	"python-dateutil": {"dateutil", "dateutil.parser", "dateutil.tz"},
	"dateutil":        {"dateutil", "dateutil.parser", "dateutil.tz"},
}

// pythonSpec says which workers a script may run in.
type pythonSpec struct {
	Path      string
	Collector string
	Modules   []string
	MaxOutput int
	// MaxMemory bounds the worker's address space (RLIMIT_AS); 0 leaves it
	// unbounded.
	MaxMemory int64
	Scripts   string // a digest of the collector's scripts
	// stats are the statistics the run counts in, when it took them as it
	// began (PythonPool.statsOf). A run that names none counts in those kept
	// under Collector. They play no part in which workers the script may run
	// in (key).
	stats *PythonStats
}

func pythonWorkerSpec(pythonPath string, c *model.Collector) pythonSpec {
	seen := map[string]bool{}
	var modules []string
	for _, lib := range c.Transform.Libraries {
		for _, module := range pythonLibraryModules[lib] {
			if !seen[module] {
				seen[module] = true
				modules = append(modules, module)
			}
		}
	}
	sort.Strings(modules)
	maxOutput := int(min(c.Limits.MaxOutputBytes, math.MaxInt32))
	if maxOutput <= 0 {
		maxOutput = pythonDefaultMaxOutput
	}
	digest := sha256.Sum256([]byte(c.Transform.PreScript + "\x00" + c.Transform.Script))
	return pythonSpec{Path: pythonPath, Collector: c.Name, Modules: modules, MaxOutput: maxOutput, MaxMemory: int64(c.Limits.MaxScriptMemory), Scripts: hex.EncodeToString(digest[:8])}
}

func (s pythonSpec) key() string {
	return strings.Join([]string{s.Path, s.Collector, strings.Join(s.Modules, ","), strconv.Itoa(s.MaxOutput), strconv.FormatInt(s.MaxMemory, 10), s.Scripts}, "\x00")
}

type pythonLine struct {
	data []byte
	err  error
}

type pythonWorker struct {
	collector string
	key       string
	cmd       *exec.Cmd
	requests  *os.File
	lines     chan pythonLine
	// exited is closed when the worker's process has ended.
	exited    chan struct{}
	stderr    *tailBuffer
	runs      int
	idleSince time.Time
	stopOnce  sync.Once
	// maxMemory is the worker's limits.max_script_memory, 0 for none.
	maxMemory int64
	// stats are the statistics the worker counts in: those of the run that
	// started it, which do not change while it lives. The pool sets them.
	stats *PythonStats
}

func startPythonWorker(ctx context.Context, spec pythonSpec) (*pythonWorker, error) {
	return startPythonWorkerRunning(ctx, spec, pythonWorkerLauncher)
}

// startPythonWorkerRunning starts a worker that runs launcher, which is
// pythonWorkerLauncher but in the tests that compare it with what it was.
func startPythonWorkerRunning(ctx context.Context, spec pythonSpec, launcher string) (*pythonWorker, error) {
	modules, err := json.Marshal(append([]string{}, spec.Modules...))
	if err != nil {
		return nil, err
	}
	requestRead, requestWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	answerRead, answerWrite, err := os.Pipe()
	if err != nil {
		closeFiles(requestRead, requestWrite)
		return nil, err
	}
	// The worker outlives the scrape that starts it, so it must not be tied to
	// that scrape's context; stop() ends it. -B: the importer never writes
	// bytecode caches. Where a module's cache is missing or stale and its
	// directory is writable, it would otherwise try to write one through the
	// sandboxed _io.FileIO, whose refusal it does not expect, and the import
	// would fail. The worker is told how deep a decoded value nests, which is
	// how deep it writes what a pre-script leaves in data (deep_check); the
	// depth is stated once, with the decoders. It is also told how long an
	// answer may be, limits.max_output_bytes. It does not write an answer that
	// a list or a dict appears in so many times over that it is longer
	// (weigh), nor one whose strings make it longer (with its dicts' string
	// keys, where it looks at those), each counted as often as it is written,
	// nor a script's error, which it cuts to what is shown of one (failed).
	// The exporter measures the line it reads, as it did.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), spec.Path, "-I", "-B", "-c", launcher, string(modules), strconv.FormatInt(spec.MaxMemory, 10), strconv.Itoa(decode.MaxDepth), strconv.Itoa(spec.MaxOutput)) // #nosec G204 -- the interpreter is the operator's --python.path
	cmd.ExtraFiles = []*os.File{requestRead, answerWrite}                                                                                                                                                              // descriptors 3 and 4
	cmd.Env = pythonWorkerEnvironment(os.Environ())
	stderr := &tailBuffer{max: pythonStderrTail}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		closeFiles(requestRead, requestWrite, answerRead, answerWrite)
		return nil, err
	}
	// The child holds its own copies of these ends.
	closeFiles(requestRead, answerWrite)

	worker := &pythonWorker{collector: spec.Collector, key: spec.key(), cmd: cmd, requests: requestWrite, lines: make(chan pythonLine, 1), exited: make(chan struct{}), stderr: stderr, maxMemory: spec.MaxMemory}
	go worker.readAnswers(answerRead, spec.MaxOutput)
	go func() {
		_ = cmd.Wait()
		close(worker.exited)
	}()

	// The pool's limit, which is pythonStartupTimeout but in a test.
	limit := time.Duration(PythonWorkers().startTimeout.Load())
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case line, ok := <-worker.lines:
		switch {
		case !ok:
			return nil, worker.startEnded(ctx, timer.C)
		case line.err != nil:
			worker.stop()
			return nil, fmt.Errorf("the interpreter did not start: %w", worker.describe(line.err, ""))
		case !strings.Contains(string(line.data), `"ready": true`):
			// It answered, and is running: what it is stopped for is the
			// answer, which the exporter's worker never gives.
			worker.stop()
			return nil, worker.startFailure(model.Errorf("the interpreter did not start: its first answer was %s, not that it is ready, so it was stopped; --python.path must name a Python 3 interpreter that runs the exporter's worker", model.Quoted(line.data)))
		}
		return worker, nil
	case <-timer.C:
		return nil, worker.startOverran(limit)
	case <-ctx.Done():
		worker.stop()
		return nil, ctx.Err()
	}
}

// startEnded stops a worker whose answers ended before it said it was
// ready, and returns why its start failed: it exited. The reason is on its
// stderr, which is complete only once the process has been waited for. So it
// waits for that, until overrun (the start's own limit) or the scrape's end.
func (w *pythonWorker) startEnded(ctx context.Context, overrun <-chan time.Time) error {
	w.stop()
	select {
	case <-w.exited:
	case <-overrun:
	case <-ctx.Done():
	}
	return fmt.Errorf("the interpreter did not start: %w", w.describe(nil, ""))
}

// startOverran stops a worker that has not said it is ready within limit,
// and returns why its start failed. That reason states what was true when
// the limit ran out, so it is asked before the worker is stopped. Once
// stopped, every worker has exited, and an operator told so about one that
// was only slow would look for a crash that did not happen.
func (w *pythonWorker) startOverran(limit time.Duration) error {
	defer w.stop()
	select {
	case <-w.exited:
		return fmt.Errorf("the interpreter did not start within %s: %w", limit, w.describe(nil, ""))
	default:
	}
	return w.startFailure(fmt.Errorf("the interpreter did not start within %s: it was still running and had not said it was ready, so it was stopped; it did not crash: look at how busy the machine is and at how long the libraries the collector declares take to import", limit))
}

// startFailure returns err, the failure of a start that ended with the
// interpreter still running, with what the interpreter had written to
// stderr by then. How much that is depends on when it was stopped, so the
// failure is recognised without it (model.SameFailureText). A start that is
// too slow on every scrape is one failure to the log, however far each got.
func (w *pythonWorker) startFailure(err error) error {
	tail := strings.TrimSpace(w.stderr.String())
	if tail == "" {
		return err
	}
	const written = "; it had written to stderr: "
	// What it wrote is the operator's, as describe says.
	return model.WithOperatorDetail(
		model.SameFailureAs(fmt.Errorf("%w%s%s", err, written, shownStderr(tail)), model.SameFailureText(err)+written+model.MovingMark),
		model.CallerText(err)+"; what it had written to stderr is in the exporter's log")
}

// pythonWorkerEnvironment is the environment a worker starts in: only the
// variables of the exporter's own that the interpreter itself may need
// (pythonWorkerVariables), plus MALLOC_ARENA_MAX=1 unless the operator has
// set that variable, in which case the operator's value stands. A script
// reads os.environ, and the exporter's environment holds what it was given
// for --config.expand-env, secrets among it; a value a script needs reaches
// it through the collector's configuration instead (params, or a reference
// expanded into the script).
//
// glibc gives a second thread its own malloc arena, and reserves 64 MiB of
// address space for it, used or not. A worker has a second thread (the one
// that watches its parent), and limits.max_script_memory bounds its address
// space. Without the variable, a ready worker holds about 82 MiB where its
// interpreter needs 17, and the difference is taken from what the limit
// leaves the script. With one arena both threads allocate from the same
// heap. Other C libraries and systems ignore the variable.
func pythonWorkerEnvironment(environ []string) []string {
	kept := make([]string, 0, len(pythonWorkerVariables)+1)
	arenas := false
	for _, entry := range environ {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || !pythonWorkerVariable(name) {
			continue
		}
		arenas = arenas || name == pythonArenaVariable
		kept = append(kept, entry)
	}
	if !arenas {
		kept = append(kept, pythonArenaVariable+"=1")
	}
	return kept
}

// pythonWorkerVariables are the variables a worker keeps from the
// exporter's environment: where programs and shared libraries are, the
// time zone and the locale (with every LC_ variable), and, on Windows, the
// system directory the interpreter cannot start without. The interpreter runs
// isolated (-I), so it reads no PYTHON variable anyway.
var pythonWorkerVariables = []string{"PATH", "LD_LIBRARY_PATH", "TZ", "LANG", "LANGUAGE", "SYSTEMROOT", pythonArenaVariable}

// pythonWorkerVariable reports whether a worker keeps the variable name.
func pythonWorkerVariable(name string) bool {
	if strings.HasPrefix(name, "LC_") {
		return true
	}
	if runtime.GOOS == "windows" {
		name = strings.ToUpper(name)
	}
	return slices.Contains(pythonWorkerVariables, name)
}

// pythonArenaVariable is the variable glibc reads the greatest number of
// malloc arenas from.
const pythonArenaVariable = "MALLOC_ARENA_MAX"

// readAnswers turns the answer stream into lines until the worker exits or
// writes a line longer than the output limit.
func (w *pythonWorker) readAnswers(answers *os.File, maxOutput int) {
	defer close(w.lines)
	defer closeFiles(answers)
	scanner := bufio.NewScanner(answers)
	scanner.Buffer(make([]byte, 0, min(4096, maxOutput+1)), maxOutput+1)
	for scanner.Scan() {
		w.lines <- pythonLine{data: append([]byte(nil), scanner.Bytes()...)}
	}
	if errors.Is(scanner.Err(), bufio.ErrTooLong) {
		w.lines <- pythonLine{err: errPythonOutputTooLarge}
	}
}

// gone reports, without waiting, whether an idle worker can no longer serve:
// its process has ended, or its answers have, or it wrote a line nobody asked
// for, after which its answers cannot be told from one another.
func (w *pythonWorker) gone() bool {
	select {
	case <-w.exited:
		return true
	case <-w.lines:
		return true
	default:
		return false
	}
}

// call runs one request in the worker, and returns its answer line and how
// long the script ran.
//
// The request is handed over first: written, then read and parsed by the
// worker, which then says it has it (pythonRequestTaken). That takes as long
// as the response is large, so it is bounded by the probe's deadline, or by
// pythonHandoverTimeout when that comes first. It is not bounded by timeout
// (limits.script_timeout), whose clock starts when the worker has the
// request, so a trivial script given a large response does not time out. A
// worker that turns out dead before it has the request fails with
// pythonWorkerGone.
//
// What ends the wait for the answer tells what the run failed of:
//   - the script's own time: errPythonTimeout;
//   - the probe's deadline, where that comes first: a pythonDeadlineError;
//   - the probe being abandoned: the context's error.
func (w *pythonWorker) call(ctx context.Context, payload []byte, timeout time.Duration) ([]byte, time.Duration, error) {
	handover := time.Now().Add(pythonHandoverTimeout)
	probeDeadline, hasDeadline := ctx.Deadline()
	if hasDeadline && probeDeadline.Before(handover) {
		handover = probeDeadline
	}
	notTaken := func() error {
		if hasDeadline && !handover.Before(probeDeadline) {
			return pythonDeadlineError{}
		}
		return fmt.Errorf("the worker did not take the request within %s", pythonHandoverTimeout)
	}
	_ = w.requests.SetWriteDeadline(handover)
	for _, part := range [][]byte{payload, {'\n'}} {
		if _, err := w.requests.Write(part); err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				return nil, 0, notTaken()
			}
			return nil, 0, pythonWorkerGone{err: w.describe(err, "")}
		}
	}
	taken := time.NewTimer(time.Until(handover))
	defer taken.Stop()
	select {
	case line, ok := <-w.lines:
		switch {
		case !ok:
			return nil, 0, pythonWorkerGone{err: w.describe(nil, w.memoryHint())}
		case line.err != nil:
			return nil, 0, line.err
		case string(line.data) != pythonRequestTaken:
			// The worker could not read the request, and says why.
			return line.data, 0, nil
		}
	case <-taken.C:
		return nil, 0, notTaken()
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, 0, pythonDeadlineError{}
		}
		return nil, 0, ctx.Err()
	}

	// The script runs. Its own time ends it unless the probe's deadline
	// comes first, which then is what ended it.
	started := time.Now()
	var overrun <-chan time.Time
	if !hasDeadline || !probeDeadline.Before(started.Add(timeout)) {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		overrun = timer.C
	}
	select {
	case line, ok := <-w.lines:
		ran := time.Since(started)
		if !ok {
			return nil, ran, w.describe(nil, w.memoryHint())
		}
		if line.err != nil {
			return nil, ran, line.err
		}
		return line.data, ran, nil
	case <-overrun:
		return nil, time.Since(started), errPythonTimeout
	case <-ctx.Done():
		ran := time.Since(started)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, ran, pythonDeadlineError{started: true, ran: ran}
		}
		return nil, ran, ctx.Err()
	}
}

// describe explains why a worker failed, followed by hint and the end of
// what it wrote to stderr, which is where CPython reports a crash or a
// failed start. What it wrote is for the operator only: a script may print
// the data there, and a library may quote it in a warning. So a probe's
// caller is only told that it is in the exporter's log.
func (w *pythonWorker) describe(err error, hint string) error {
	message := "the interpreter exited"
	if err != nil {
		message = err.Error()
	}
	tail := strings.TrimSpace(w.stderr.String())
	if tail == "" {
		return errors.New(message + hint)
	}
	return model.WithOperatorDetail(errors.New(message+": "+shownStderr(tail)+hint), message+hint+"; what it wrote to stderr is in the exporter's log")
}

// memoryHint says, for a worker that died mid-run under a memory limit,
// that the limit may be the cause. A C library such as lxml that cannot
// allocate may end the interpreter instead of raising a MemoryError the
// script would report.
func (w *pythonWorker) memoryHint() string {
	if w.maxMemory <= 0 {
		return ""
	}
	return fmt.Sprintf(" (the worker runs under limits.max_script_memory, %d bytes; a library that runs out of memory can end the interpreter rather than raise MemoryError, so raise the limit if the script needs more)", w.maxMemory)
}

func (w *pythonWorker) stop() {
	w.stopOnce.Do(func() {
		closeFiles(w.requests)
		if w.cmd.Process != nil {
			_ = w.cmd.Process.Kill()
		}
	})
}

// closeFiles closes pipe ends whose close cannot usefully fail: each is
// either already handed to the child or being abandoned with the worker.
func closeFiles(files ...*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > b.max {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-b.max:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// pythonWorkerLauncher is the worker, pythonworker.py, which python3 -c
// runs. It opens its request and answer descriptors and preloads the
// declared libraries, then installs the sandbox — blocked modules, disabled
// process, file and descriptor functions — and only then answers that it is
// ready. Each request runs the script in fresh
// globals holding the same names scripts have always had, with stdout and
// stderr captured, and answers with the metrics, the data or the error.
//
//go:embed pythonworker.py
var pythonWorkerLauncher string
