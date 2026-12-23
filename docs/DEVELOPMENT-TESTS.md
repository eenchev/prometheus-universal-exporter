# Development — Running and writing the tests

This is a part of [Development](DEVELOPMENT.md), whose
[Contents](DEVELOPMENT.md#contents) lists the sections of every part.

---

## Running the tests

There are two tiers. While you write a change, run the quick one:

```sh
make test-quick                                   # every package
go test -short ./internal/fetch/                  # one package
go test -short -run 'Login' ./internal/fetch/     # the tests you are working on
```

It runs each test once, without the race detector, and leaves out two kinds
of test: the scaffold's test, which builds a copy of the tree, and every
test that calls `tier.Slow(t)` (`internal/testutil/tier`) as its first line,
which `-short` skips.

- A test is marked slow when it takes a second or more on its own: the tests
  that compare a parser with an oracle over many generated inputs, render
  the chart with helm, or run a schedule on the real clock.
- About two hundred of some 4,400 tests are slow. The quick tier takes a few
  minutes, where `make test`, which runs the suite three times, twice under
  the race detector, takes far longer.

The quick tier is not a gate. Before you push, run `make test`, or `make ci`
for everything that CI runs. CI runs every test, including the slow ones, on
every change, and neither `make test` nor any workflow passes `-short` (a
test checks this). A new test that takes a second or more starts with
`tier.Slow(t)`; a fast one leaves it out, so that the quick tier still
covers what it covers.

## Repeatable tests

Every test must pass however many times it runs and in whatever order.
`make test` checks this with
`go test -race -count=2 -shuffle=on -timeout 20m ./...`, and CI with the
same command over each side's packages (see the CI section below): twice on
a push to `main` or of a tag, and once on a pull request, where the two race
jobs were the longest of a run.

- A failure there names the seed that it used; run it again with
  `-shuffle=<seed>`.
- The time limit is per package. The command names it because `go test`'s
  own ten minutes are meant for one run without the race detector. A test
  keeps the Makefile and `ci.yml` running the same command.

**Refused connections.** A test that needs a TCP address where nothing
answers uses `testutil.RefusingAddress`: a socket bound to the address that
never listens, so every connection is refused immediately and no other
socket can get the port while the test runs. The address of a closed
listener is no substitute. The next server that asks for any free port may
get it, and a test that waited for a refused connection then reached that
server instead; a redirect to it once went round ten times in CI.

**Shared state** is what breaks repeatability. The Python worker pool is one
example: its counts (starts, runs, stops, idle workers) would carry over
from test to test.

- A test that runs Python calls `requirePython(t)`, which also gives it its
  own pool and stops that pool's workers when the test ends. A test that
  uses the pool without an interpreter calls `usePythonPool(t)`.
- Tests therefore must not use `t.Parallel`, which the swap assumes. The one
  exception is `test/repository`, which swaps no pool: its tests that render
  the chart, each of which spends most of its time waiting for `helm`, are
  made parallel by `requireHelm(t)`, and run beside each other once the
  package's other tests are done.

What the pool counts for a collector belongs to the collector only while
the collector exists
([self-metrics](SELF-METRICS.md#python-workers)):

- A run counts in the statistics that its trip took for the collector it
  read (`transform.PythonStats`, passed on with the script timer), and a
  worker in those of the run that started it.
- A reload that removes the collector retires them (`PythonPool.Retire`,
  called where the exporter drops the collector's own statistics).
- A worker belongs to its statistics for as long as it lives, although the
  pool keeps workers by the collector's name and script, which a re-added
  collector has too. `acquire` gives a run only an idle worker of the
  statistics that the run counts in, and `Retire` and `release` stop the
  workers whose statistics are retired, so none is idle for a re-added
  collector to be given.
- Nothing in the pool therefore counts by a collector's name. A new place
  that counts takes the run's or the worker's statistics and counts through
  `countedLocked`, which sends what is retired to the pool's own count.
- A test of what is counted, and under which name, needs no interpreter.
  `scriptWorkers` and `fakeWorker` (`internal/transform/pythonstats_test.go`)
  stand in for workers whose start and script the test holds and releases.
  `noInterpreter` (`internal/exporter/pythonstats_http_test.go`) is a
  `python3` that passes the load-time check and fails every worker's start,
  which is counted like any other.

**Package variables a test sets** are shared too. A clock, a file system
call or a time to wait that a test sets in place of the real one is read by
work that can outlive the test: a login that goes on after its request, a
dial net/http makes in the background, a client's or a discovery's loop.
Another test that sets the variable meanwhile races with that read.

- Such a variable is a `hook.Var` (`internal/hook`): `hook.New(time.Now)`,
  read with `Get` and set with `Set`, atomically, whose return puts the
  value before back, for `t.Cleanup(x.Set(...))`. `fetch.SetResolveHost`,
  `fetch.SetProxyOverride` and the proxy's TLS roots do the same for theirs.
- Better still is a value the work is handed: a goroutine that outlives its
  caller takes what it needs from the caller when it starts, as a login
  takes its clock, so a test's later setting cannot reach it.
- A test sets a `hook.Var` with `Set`, never by assigning it: `x =
  hook.New(...)` in a test makes a new Var the code no longer shares, and
  is a plain write the race detector reports.
- A cache a test starts from empty is emptied in place, under its lock
  (`transports.reset()`, `rateLimits.reset()`, `whoisReferrals.reset()`),
  not replaced; a test that needs a cache of its own, as a synctest bubble
  does, sets a `hook.Var` holding it (`grpcConns`).
- No package variable of the code is assigned by a test but a version the
  build sets with `-ldflags`; `TestTestsSetNoPlainPackageVariable`
  (`test/repository`) keeps it so.

**Allocations** are shared in the same way. `testing.AllocsPerRun` and
`runtime.MemStats` count the allocations of every goroutine, not only those
of the function that a test measures. A test server still closing its
connections, a timer, a worker of the Python pool and the garbage collector
itself (which starts its workers at the first collection of the process and
empties `sync.Pool` at every collection) allocate meanwhile, more so under
the race detector, in a shuffled run and on a busy machine. A bound of 4
allocations for a function that makes 1 has seen 12 in CI, and a test that
ran first in its process counted the collector's workers as its own.

The other goroutines can only add to a count, never subtract from it. A test
that bounds or compares allocations or allocated bytes therefore measures
them only through `internal/testutil/alloctest`, which measures several
times and takes the minimum, with a collection before each measurement:

- `AllocsAtMost` and `BytesAtMost`, for a test with a bound, stop at the
  first measurement within the bound, so a quiet machine pays for only one;
- `Allocations`, for a count without a bound (one that another count is
  compared with exactly), is the minimum of five;
- `Once` is a single measurement, for a cost of which a test takes only a
  fraction to bound another, and which takes too long to measure five
  times.

A test (`TestAllocationsAreMeasuredOnlyThroughAlloctest`) fails for a test
file outside `internal/testutil` that calls `testing.AllocsPerRun` or reads
the allocation counters of `runtime.MemStats` or of a benchmark's result
itself.

**Stack size** is also counted for the whole process, and depends on the
garbage collector as well. A goroutine that outgrows its stack is given a
larger one, and the old one is released immediately only while no collection
is running. During a collection it is kept until the collection ends, so a
call that ended before the collection did was measured with every stack it
had outgrown in addition to its current one: 24 MB and 32 MB for a stack of
16, on a machine busy enough for a collection to last from the stack's last
doubling to the end of the call. That was a failure of `internal/decode`
that nobody could repeat on a quiet machine.

A test that bounds a stack therefore measures it with no collection running,
as `yamlStackOf` does (`yamlkeysdepth_test.go`): it turns the collector off,
finishes the collection in progress, runs the call on its own goroutine, and
turns the collector back on. The measurement is then the goroutine's stack to
the byte (16 MB, 4 MB or nothing), whatever else the machine does.

The race detector changes what is allocated. Under it, `sync.Pool`, in which
`fmt` and the regexp and XPath engines keep their working memory, returns
only some of what it is given, and some allocations are larger. A bound that
is tight in a plain build can simply be wrong there. Measure a new
allocation test under `-race` too. Where its bound does not hold there with
room to spare, the test skips its allocation assertions when
`alloctest.RaceDetector` says that the detector is on
(`t.Skip("the race detector changes what is allocated")`, or a return before
the counts where the test checks other things as well), and its comment says
so.

**Time** is the other thing that breaks repeatability. CI runs the suite
under the race detector on two cores, with another package's tests running
beside it, and there a millisecond's work has taken seconds. A test
therefore waits for the event it is about, never for a length of time: it
polls a condition with `testutil.WaitFor`, or reads a channel that a hook or
its test server closes, under a bound of half a minute that only ends a
hang.

- Where a test has to run against one of the exporter's own timeouts, choose
  the values so that a slow machine makes the test slower and never fails
  it. What must not happen is given a long time not to happen in, and what
  must happen has no bound other than the hang's.
- A test does not assert that something took less than some time. It
  asserts an order, a count, or that something took at least a given time.
- A sleep is for a test server's own slowness, for a clock that has to read
  later, or for giving something time not to happen. It is not a way to let
  something else get ahead.
- The two tests that hold the static target loop to its interval on the real
  clock (`statictargetcadence_test.go`) are the exception: they compare a
  time with a multiple of the interval, each next to a test of the same
  schedule on its own clock.
- A test of what happens at a deadline ends the deadline itself, once what
  must come before it has happened (`testutil.DeadlineEndedByHand`). Where
  the deadline has to be on the clock (a timeout of the configuration, a
  share of it that a scrape keeps back), `testutil.GrowDeadline` starts with
  a short one and doubles it for as long as the test fails, up to some 20
  seconds: a slow machine takes more tries, and wrong code fails them all.
- A deadline that nothing is meant to reach is half a minute or more, so a
  short one belongs to the one step that is about it, not to a whole test: a
  200ms `otlp.timeout` for the sake of a test's last step failed its first.
- A goroutine that a test reads a channel from closes or sends on it however
  it ends. A fake device that waited for a connection held its test for good
  when the scrape gave up before it connected.
- A test of a schedule whose requests stay in memory runs in a
  `testing/synctest` bubble, where the times are exact
  (`internal/allocclient`). What waits on the network, as an
  `httptest.Server` does, is made outside the bubble, or its clock stops.
- Work whose size makes the point (a million values, a quadratic that shows)
  is sized with `alloctest.UnlessRaced`, for it takes ten times as long
  under the race detector.

Two helpers apply that rule to what many tests share.

- **Script timeout.** A Python script has a minute in every test, whatever
  its `limits.script_timeout`. `TestMain` in the packages that run scripts,
  and `usePythonPool` on each fresh pool, set it
  (`PythonPool.SetLeastScriptTimeout`), because a script of a millisecond
  has overrun the default 100ms on a busy machine. A test of the timeout
  itself calls `holdScriptsToTheirTimeout(t)`, and its script never ends, so
  the timeout is what stops it however slow the machine is.
- **Interpreter start.** An interpreter also has a minute to start in, where
  the exporter gives it ten seconds, which one start on a busy machine has
  exceeded. The same two places set it (`PythonPool.SetStartTimeout`), and
  `holdScriptsToTheirTimeout` leaves it, because a test of the script's
  timeout starts an interpreter like any other. A test of the start's own
  limit sets a short one and starts a stand-in for `python3` that never
  reports that it is ready (`pythonstart_test.go`).
- Neither setter may be called outside a test, which a repository test
  checks (`TestOnlyTestsGiveScriptsALeastTime`).

**gRPC ports.** A test's gRPC server never listens on a port that another
had in the same process (`grpctest.Start`, and `grpctest.Listen` for
anything else that a test has the exporter call as a gRPC target). The
exporter keeps a connection per address and a reflection answer per
connection for minutes, and the kernel hands out a freed port again, so a
server on a reused port was answered for by what was kept from the previous
one. A test of a server that comes back gives the connection an hour to wait
by itself and the call a minute to connect in (`connectionsWaitAnHour`,
`callsWaitForAConnection`), so that only what the test is about reconnects,
however long it takes.

**TLS handshake and request headers.** Two more of the exporter's
ten-second limits apply to tests that are not about them:

- the TLS handshake with a target, for every test of an `https` target (15
  tests of `internal/fetch` and 20 of `internal/exporter` fail when a
  handshake has a nanosecond);
- the time that a client has to send a request's headers in, for every test
  that calls the exporter's HTTP server over a real connection: four tests
  of `internal/exporter`, and the eight of the main package that run the
  exporter in a child process.

Both are half a minute in the tests, the bound of a hang. `TestMain` of
`internal/fetch` and of `internal/exporter` sets the first
(`fetch.SetTLSHandshakeTimeout`), and `TestMain` of `internal/exporter` and
the child process of the main package's tests set the second
(`exporter.SetReadHeaderTimeout`).

- A test of either limit sets a short one against something that never
  ends: a target that accepts the connection and never answers the
  handshake (`internal/fetch/tlshandshake_http_test.go`), and a client that
  never ends its headers (`TestAClientThatNeverEndsItsHeadersIsDropped`).
- Each also reads the limit where the code put it (the pool's
  `TLSHandshakeTimeout`, and the read deadline on the exporter's side of the
  connection), so that a limit other than the one set fails the test
  immediately and not by its length.
- The exporter's own values are asserted with nothing set
  (`TestATLSHandshakeHasTenSecondsInTheExporterAndHalfAMinuteInTheTests`,
  `TestHTTPServerTimeouts`), and neither setter may be called outside a test
  (`TestOnlyTestsGiveScriptsALeastTime`).

**gRPC connect.** The twenty seconds that an attempt to connect to a grpc
target has (`grpcConnectTimeout` in `internal/fetch/grpc/grpcconn.go`: the TCP
connection, the TLS handshake and the server's answer to the HTTP/2
preface) are such a limit too, for every test that calls a grpc server: 22
tests of `internal/fetch` and 6 of `internal/exporter` fail or hang when an
attempt has a nanosecond, and a server whose preface came 21 seconds late
failed `TestGRPCHealthNeedsNoDescriptors`.

- It is half a minute in the tests as well, set by `TestMain` of both
  packages (`fetch.SetGRPCConnectTimeout`, next to the handshake's setter in
  `internal/fetch/transport.go`, where a build without the grpc request type
  has it too). The main package's child process calls no grpc target. The
  waits between attempts (`grpcBackoff`) keep the exporter's values.
- The test of the limit sets 200 milliseconds against a target that accepts
  the connection and never answers the preface
  (`TestAGRPCTargetThatNeverAnswersThePrefaceIsGivenUpAtTheConnectLimit`),
  and shortens the wait before the next attempt with it. grpc-go gives an
  attempt the longer of the two, so under the exporter's wait of a second,
  the second would be what the attempt gets, and under the hour of a test
  that makes a connection wait before it retries (`connectionsWaitAnHour`),
  an attempt gets the hour, whatever the limit.
- What a connection is made with when nothing is set, the exporter's values
  one for one, is asserted
  (`TestAnAttemptToConnectHasTwentySecondsInTheExporterAndHalfAMinuteInTheTests`),
  and the setter is restricted to tests like the others.
- The other limits of a grpc call are not under half a minute: a reflection
  query has thirty seconds, the dialer of a collector with a target policy
  thirty, and a call its request's own timeout, and no keepalive pings are
  sent. The second that a call waits for a connection that had failed
  (`reconnectWait`) decides no test that is not about it: with a nanosecond
  two tests fail, both about the wait itself and on their own clock
  (`synctest`), and the tests of a server that comes back give it a minute
  (`callsWaitForAConnection`).

**Deadlines** are where a test most easily waits for a length of time:
something has to have happened when the deadline passes, and a deadline on
the machine's clock allows exactly that long. Three approaches keep the
clock out of it, in this order of preference:

- **The test ends the deadline itself**, once it has seen what had to come
  first. `testutil.DeadlineEndedByHand` gives a context that ends like one
  whose deadline has passed, when the test says so.
  - The tests of a directory read that is cut short end it once the hook that
    holds a file's read has been called (`localfile_reads_test.go`).
  - A test whose reads or runs have to overlap holds each until all of them
    are there, where a sleep in each only made it likely
    (`TestLocalDirectoryReadsFilesConcurrently`, `leaveIdleWorkers`, and the
    burst of `TestPythonWorkersAreCappedProcessWide`, whose two starts wait
    until the other four runs wait for a worker).
  - What a test's server does once the client has read something, it does when
    the client has read it. The target that resets a connection in the middle
    of an answer waits for the client's side of the connection to have read
    the start (`startRead` in `internal/fetch/samefailure_http_test.go`). A
    test server that answers after the probe has given up is held until it has
    (`grpctest.Options.ReflectionHold`, the relay's `holdAnswers`), not for a
    length of time.
- **The code runs on the test's own clock** (`testing/synctest`), where
  nothing tells the test that the earlier step is over. That clock stands
  still while any goroutine of the test is working or waiting for the
  network, and moves on when all of them wait for the clock or for each
  other. A deadline on it passes when the fetch has got as far as it can by
  itself, and the test asserts the time taken to the nanosecond
  (`onItsOwnClock` in `internal/fetch/fetcher_test.go`,
  `TestGRPCEachRetryOfACallWithoutAConnectionDialsAgain`, the stand-in
  workers of `internal/transform`).
  - What the test talks to is started outside that clock, because a server
    waits for connections for as long as it runs and would hold the clock.
  - An HTTP target answers with `Connection: close`, because a connection
    kept open is one still being read from.
  - What would outlive the test with the clock's time or timers in it (a
    connection pool, a gRPC connection) is kept in the test's own cache, and
    the gRPC connection is closed before the clock is left.
  - Code that only computes never lets such a clock move, so this is not for
    a jq program or a real Python script.
- **A short deadline on the machine's clock, retried**, where neither is
  possible, as with a real interpreter or a jq program that must be running
  when the deadline passes. The test looks at how the run ended: when it
  ended because the earlier step had not been reached, the test runs it
  again with twice the time, up to about sixteen seconds
  (`TestRuleFailuresBeforeTheDeadlineAreKept`,
  `TestPythonRunCutByTheProbesDeadlineIsNotATimeout`, and the alarm of
  `TestPythonWorkerKilledByItsOwnAlarmIsReplaced`). A slow machine pays for
  the longer runs, and a quiet one only for the first.

A context that only keeps a test from hanging lasts a minute, like the
deadline of a probe that must be answered. Ten seconds, and five, were what
a request that must succeed had on a machine that once took longer than
that to start an interpreter.

**The exporter's own limits** are handled the same way wherever a test runs
against one. What is meant to get through has half a minute, the bound of a
hang, instead of the exporter's seconds:

- a static target scrape that a test makes itself (`scrapeStaticTargets`
  with a budget of 0);
- an OTLP export and each of its attempts (`otlpConfig`, whose `timeout` is
  half a minute);
- a probe with a `timeout` parameter;
- a target of the scrape loop, whose interval ends its scrape and is
  therefore minutes long, with a name whose first scrape is due immediately
  (`soonScraped`).

Other cases:

- **A budget within which something has to happen first** (the target has to
  answer, for the deadline to pass inside a rule or in the wait before a
  retry; an attempt has to end, for there to be time for another). The test
  starts with a short budget and repeats the round with twice the budget and
  a new exporter, up to half a minute, for as long as the round itself shows
  that the budget ran out too early
  (`TestADeadlineInsideARuleFailsTheProbe`,
  `TestAProbeWhoseRetryRunsOutOfTimeReportsTheTargetsAnswer`). What shows
  that must be something that no failure of what the test is about can look
  like. `TestUnreachableOTLPEndpoint` repeats a round without a retry, which
  is what it is about: an exporter that does not retry makes none in any
  round, immediately, and fails the test at the last round.
- **A cached result** that a second probe is to find is not left to be found
  within its `cache.ttl` on the machine's clock. The test reads the ttl from
  the entry and moves the entry ahead (`ageEntries` with a negative age), as
  it moves one back to expire it
  (`TestThePrometheusDemoExampleAnswersARepeatedScrapeFromMemory`, whose
  example keeps a result for fifteen seconds).
- **Static target scrapes during something else.** A test that wants scrapes
  of static targets while something else happens makes them itself
  (`scrapeStaticTargets`) beside the loop. The loop looks for a reload when
  a scrape is due and once a second besides, and a target that a reload
  restarts before its first scrape was due waits again, so reloads a few
  milliseconds apart leave the loop one scrape or two
  (`TestProbesScrapesAndReloadsTogetherLeaveOnlyWhatIsInForce`).
- **The shutdown delay.** A test that has the exporter do something during
  its `--web.shutdown-delay` runs it in a child process that stays in the
  delay, once it is over, until the test releases it
  (`exporterProcess.endDelay` in `shutdown_http_test.go`). The child replaces
  the wait, `waitOutShutdownDelay` in `main.go`, which is a variable for that
  purpose only and which only a test may set
  (`TestOnlyTestsHoldTheShutdownDelay`).
- **A configuration watch tick that reloaded nothing.** Such a tick logs
  nothing, so the test has nothing of the exporter's to wait for. Its child
  reports when each tick is over, after whatever the tick logged
  (`config.SetWatchTicked`, set by the child for `helperSaysTicksEnv` in
  `shutdown_test.go`, and restricted to tests by
  `TestOnlyTestsGiveScriptsALeastTime`), and the test reads the child's
  lines in order (`watchstartup_grpc_test.go`). What that test has the
  child's interpreter wait on is a named pipe whose two ends the test holds,
  not a file polled in a loop, and the child leads a process group that the
  test ends, so a test that fails midway leaves nothing running.
- **A deadline that the exporter sets on a connection** is read from the
  connection, not waited out (`notedConn` in
  `internal/exporter/answerwrite_test.go`).

What a test leaves behind in its own server follows the same rule. A client
that was stopped while it dialed leaves connections whose handshake the
server reads later. A test that counts what its server sees therefore ends
them first, on the server too: `namedServer.done` in
`internal/fetch/wirename_test.go` closes what the test's dialer made and
waits for the server to have closed each. A handshake read late was counted
with the next case's, and occasionally failed that case with the previous
case's name.

**Time under the race detector** is limited in the tests too. Code runs
several times slower there and the command runs every test twice, so a test
over tens of thousands of generated documents, or a body of megabytes, costs
minutes there that it does not cost a plain run. Two packages once took most
of the ten minutes that `go test` gave them.

- A test whose time depends on the size of its input names both sizes with
  `alloctest.UnlessRaced(plain, raced)` (a count of generated cases, the
  length of a body, the rounds of a loop, one row in so many of a table that
  is multiplied out), or branches on `alloctest.RaceDetector`
  (`raceDetector` in the packages that have the constant).
- The plain run keeps the size that makes the test thorough. The run under
  the detector uses a smaller one of the same kind and checks everything
  that the plain run checks: no test is skipped there and no assertion left
  out. A text or count expected of the larger input is computed from the
  size, and a floor on what a generated corpus held (so many documents
  refused, so many with an alias) is scaled with the corpus and never
  dropped.
- Where a test is about a bound in the code, the smaller input still
  exceeds it. A test of concurrency keeps its goroutines and reduces rounds.
- Where an input cannot shrink, because it is at a bound, and the slow part
  is an oracle that the test compares with, the result under the detector
  may be checked against the answer that the oracle is known to give, as
  long as the plain run asks the oracle itself
  (`yamlkeysaliasdepth_test.go`, where the YAML library takes seconds over a
  chain of aliases at the depth limit).
- A test that waits on the clock or on a Python process does not get faster
  this way and is left as it is.

Aim for a second under the detector. To see where a package's time goes:

```sh
go test -race -count=1 -json ./internal/decode |
  jq -r 'select(.Action == "pass" and .Test != null and (.Test | contains("/") | not)) | "\(.Elapsed)\t\(.Test)"' |
  sort -rn | head -20
```

**Python versions.** The Python tests run `python3` from `PATH`. Every
workflow that runs the suite (CI, the exporter release and the Dockerfile
update) installs the Python that the image ships, the Dockerfile's
`PYTHON_VERSION`, with the libraries that the image ships at the
Dockerfile's versions (`lxml`, `PyYAML`, `python-dateutil`; PyYAML is also
what `tools/check-manifests.py` reads with), and a test keeps each workflow
reading them.

- Run them with that version locally too. The sandbox depends on what the
  standard library imports, and that changes between releases: from 3.12,
  `zoneinfo` loads `sysconfig`, which imports the blocked `threading`, so a
  sandbox change can pass on 3.11 and fail in the image.
- The tests in `internal/transform/pythonversions_test.go`, and the tests of
  how a script's error is cut in `scripterrorcut_test.go`, also run the
  worker with `python3.12` and `python3.13` from `PATH`, each where it is
  installed, and skip the other with a message saying it is not, which
  `go test -v` shows.
- To run the whole suite with another interpreter, put a `python3` that is
  that interpreter first on `PATH`
  (`mkdir -p /tmp/py && ln -s /usr/bin/python3.13 /tmp/py/python3 &&
  PATH=/tmp/py:$PATH go test . ./internal/transform/ ./internal/exporter/`).
  Those three packages pass this way with 3.11, 3.12 and 3.13, and a test of
  a library that the interpreter lacks is skipped with what is missing.
- A test that expects the text of a traceback compares it without the
  markers that 3.13 draws under a source line (`withoutMarkers`, on both
  sides). A new test should do the same instead of holding one release's
  text.

**Test-only Python modules.** Some tests use a Python module that the image
does not ship. The tests named `TestTheStrictOpenMetricsParser…`, and the
self-metrics tests that end in a subtest `the strict reference parser`, pass
the exporter's OpenMetrics answers to the strict parser of
`prometheus_client`. The module is pinned in
`test/python/requirements.txt`, the one place for modules that only the
tests use:

```sh
python3 -m pip install -r test/python/requirements.txt
```

Where `python3` does not have the module, those tests are skipped with a
message saying what is missing, so the suite runs on a machine without it.

- The workflows that run the suite (CI, the release and the Dockerfile
  update) install the file and set `STRICT_OPENMETRICS_PARSER=required` for
  the job. With that variable set, to any value, a missing module or a
  missing `python3` fails those tests instead, so a green run there has run
  them. Set it locally to check the same.
- The rules that the parser checks are also written out in Go next to the
  tests (`strictOpenMetricsError`) and checked by tests that run everywhere;
  the module confirms that they are the parser's.
- Dependabot proposes new versions of the pinned module, and CI runs the
  suite on a change to the file.

## Tests of a build with only some request types

A build can include only some request types
([Choosing request types at build time](CONFIGURATION.md#choosing-request-types-at-build-time)),
and such a build's tests have to pass as the default build's do.
`make test-request-types` runs the suite once for each type built on its
own. CI runs the same over the exporter's packages, each type in its own
job, and `make ci` includes it. One of them by hand:

```sh
go test -tags "$(sh tools/request-type-tags.sh localfile)" ./...
```

A test that needs a request type says so with a build constraint on its
file, the same one that the type's own code carries:

```go
//go:build !select_request_types || request_type_http
```

That applies to every test whose configuration names the type (`type: http`,
or `testutil.MinimalConfig` and `testutil.Collector`, which are http
collectors), that starts a stand-in for a target of the type, or that
asserts what only a build with the type does, such as a probe parameter of
http's being refused for a collector of another type.

- A test that needs two types names both,
  `!select_request_types || (request_type_http && request_type_localfile)`,
  as the tests that load `configs/config.example.yaml` do.
- A test that holds only with every type, such as the comparison of the
  committed schemas with what the code generates, carries
  `!select_request_types` alone.
- A test is never skipped at run time for a type that the build lacks: the
  constraint states what the test needs where it can be read, and vetting a
  single-type build compiles exactly the tests that the build runs.

A test of one type that contrasts it with another is split into two tests,
so that the type's own build runs what is about the type.
`TestGRPCValidation` checks what a grpc collector's request must be and runs
wherever grpc is built. The row that was its contrast, an http collector
refused `retry.codes`, is a separate test in a file with the constraint that
row needs.

- That constraint is the other type alone where the row only configures the
  other type (`TestTheKeysOfOtherTypesDoNotApplyToHTTP`).
- It is both types together only where the assertion holds with both built
  and not otherwise, as for a `method` probe parameter refused for a
  graphite collector: without http in the build, `method` is a parameter
  that no type knows (`TestAGraphiteProbeRefusesAProbeParameterOfHTTPs`).
- One row that needs a second type never puts the whole test behind a
  constraint of two types.

Tests that hold whatever the build includes stay in a file without a
constraint, so every build runs them.

- Where a file's tests are of both kinds, those that need a type are in a
  file next to it named for the type: `cache_test.go` and
  `cache_http_test.go`, `retryafter_test.go` and
  `retryafter_graphite_test.go`.
- A helper lives where everything that calls it is compiled:
  `helpers_test.go` for every build, `helpers_http_test.go` for a build with
  http, `helpers_http_or_localfile_test.go` for a build with either.
- A helper compiled into a build in which nothing calls it is reported as
  unused by the linter when it runs with that build's tags
  (`golangci-lint run --enable-only unused --build-tags "$(sh
  tools/request-type-tags.sh grpc)"`), which `make lint-request-types` does
  for every type, and CI in each type's job. Only the unused check runs
  there: the other linters see the same code in the builds with every
  type, which `make lint` and the opt-in lints check.

### Opt-in request types

Every request type in the tree is in the default build. A type may instead
be opt-in, for a type whose libraries few deployments want in the binary.
`make new-request-type NAME=<name> OPT_IN=1` makes one, whose package
`internal/requesttypes/<name>.go` imports under its own tag only,

```go
//go:build request_type_<name>
```

and nothing else of it carries a request-type tag. A build therefore
includes it only when its tag is given.

- `sh tools/request-type-tags.sh '' '' <name>`, from the third argument,
  `OPT_IN_REQUEST_TYPES`, adds it to the default build's types, and
  `REQUEST_TYPES` may name it like any type.
- It is listed in `optInRequestTypes` (`internal/fetch`), and a build without
  it refuses a configuration that names it, with an error that says how to
  build one with it.
- Each type built on its own includes it, in the loops of
  `make build-request-types` and `make test-request-types` and in CI's matrix
  over the request types.
- The build with every opt-in type next to the default build's types is
  vetted, built, tested (`internal/fetch`, `internal/exporter` and
  `test/repository`) and linted
  by `make build-opt-in-types`, `make test-opt-in-types` and
  `make lint-opt-in-types`, as CI does, and a test keeps their lists naming
  every opt-in type in the tree. With none, the lists are empty, and the
  targets and CI's steps say so and stop.
- The default build's tests know an opt-in type's request keys without the
  type (`optInRequestKeys`, `internal/fetch`). Its schema rows are compiled
  in the default build, which checks that every constrained key of the
  schemas has a row, and compared with the exporter's verdicts against the
  schema that the binary generates in a build with the type
  (`built: true`), because the committed schemas, the default build's, do
  not have the type.

### The discovery rules

The discovery rules ([Discovery rules](DISCOVERY-RULES.md)) are an opt-in
feature rather than a request type, built in under the `discovery_rules`
tag: `internal/config/discoveryrules.go` imports
`internal/discovery/rules` under that tag alone, which registers itself as
`discovery.Rules`. Every other build leaves `discovery.Rules` nil, and the
exporter and the allocator refuse `observers` and a rule, saying which tag
builds them in.

- `sh tools/request-type-tags.sh '' '' '' discovery_rules`, from the fourth
  argument, adds the tag, and `make build DISCOVERY_RULES=1` and the
  Dockerfile's `DISCOVERY_RULES` build argument pass it.
- The package itself, and its tests, are built in every build, as an
  opt-in request type's are; the exporter's and the allocator's tests of
  the rules are in files built under the tag
  (`internal/config/staticrules_http_test.go`,
  `internal/allocator/rules_http_test.go`), and those of a build without it
  in files built without it.
- `make build-discovery-rules` and `make lint-discovery-rules` vet, build
  and lint the build with the tag, every package, as CI does.
  `make test-discovery-rules` tests the packages whose tests link the rules
  in that build, `sh tools/ci-packages.sh discovery-rules "$tags"`, and of
  the repository's checks those of the rules
  (`test/repository/discoveryrules_test.go`): every other package compiles
  to the same code with the tag or without it, so the default build's run
  of its tests stands for both. CI runs them in a job of their own,
  `discovery-rules`, beside `build`.
- The schemas describe the rules' keys only in a build with the tag: the
  committed ones are the default build's, and the tests that compare them
  with the generated ones run without the tag
  (`test/repository/schema_fullbuild_test.go`).

### The sql request type

The `sql` type's drivers each live in their own file of its package,
`internal/fetch/sql/sqldriver_<name>.go`: `mysql`, `postgres` and
`sqlserver` with no tag, built whenever the type is, and `oracle`,
`clickhouse`, `snowflake` and `vertica` under their own tag alone,

```go
//go:build sql_driver_oracle
```

which `tools/request-type-tags.sh` produces from its second argument, the
`SQL_DRIVERS` list: `sh tools/request-type-tags.sh '' oracle,snowflake`.
With `snowflake` it also adds gosnowflake's `minicore_disabled`, which keeps
its native library out (a test of the snowflake driver fails in a build
without it).

- A test of an opt-in driver carries its tag too, and runs in the build with
  every opt-in driver. `make build-sql-drivers` and `make test-sql-drivers`
  vet, build and test that build, and `make lint-sql-drivers` lints it with
  golangci-lint (no other lint run compiles the drivers, and a build with
  more packages can give the analyses more to see). CI runs them, and
  `make ci` includes them. A test keeps their lists naming every opt-in
  driver in the tree.
- That build's snowflake driver takes a few minutes to compile the first
  time.

The tests of the query path reach the stand-in database of `internal/sqltest`
through the type's pools and connectors, with only the driver replaced
(`sqlConnectHook` in the package, `fetch.UseSQLTestDriver` from others), and
wait for the pools' events (`sqlPoolEvent`), not for time.

The tests against real databases (`TestLiveSQL`, `internal/fetch/sql`) are
skipped unless a variable names a database (`PUE_TEST_POSTGRES`,
`PUE_TEST_MYSQL`, `PUE_TEST_SQLSERVER` as `host:port`, each with `_USER` and
`_PASSWORD`), and `make test-sql-live` runs them. CI does not run them: its
`sql-live` job, which ran them against PostgreSQL, MySQL and SQL Server
service containers, is commented out in `.github/workflows/ci.yml` for now.
Locally:

```sh
docker run -d -p 5432:5432 -e POSTGRES_PASSWORD=pw postgres:17
PUE_TEST_POSTGRES=127.0.0.1:5432 PUE_TEST_POSTGRES_USER=postgres PUE_TEST_POSTGRES_PASSWORD=pw make test-sql-live
```

The gnmi type's interoperability test (`TestInteropGNMI`,
`internal/fetch/gnmi`) is skipped unless `PUE_TEST_GNMI_TARGET` names a
`gnmi_target` binary, Google's gNMI reference target. `make
test-gnmi-interop` builds it at `GNXI_VERSION` and runs the test, with the
target on 127.0.0.1; the workflow `gnmi-interop.yml` runs it on demand and
weekly, not on every push ([gNMI](GNMI.md#interoperability)).

`FuzzVerticaStatementSplitting` (`internal/fetch/sql`, under the vertica tag)
checks the refusal of a `vertica` statement with several parts against the
driver's splitting, against `verticaParts`, and against a separate reading
of the server's rules written in the test, on any text and on two statements
joined by a `;`. Its seed corpus, the cases of the vertica statement tests,
runs as a test in the build with every opt-in driver, as the run of
`./internal/fetch/` by CI and by `make test-sql-drivers` does. To fuzz it:

```sh
go test -tags "$(sh tools/request-type-tags.sh '' vertica)" -run '^$' \
  -fuzz FuzzVerticaStatementSplitting -fuzztime 60s ./internal/fetch/sql/
```

A failing input is written under `internal/fetch/sql/testdata/fuzz/`. Add it to
the seeds in the test (`verticaFuzzSeeds`) instead of committing that file.

## Test data

The files under `testdata/` are what the tests read, with a directory per
format and `testdata/chart` for the chart's files. A fixture is written in
the shape that its source writes or documents, not captured from it, and
the test that reads it says what it stands for.

`testdata/csv` holds CSV in the shapes that it comes in. The `csvfixtures`
tests read each file at three levels:

- the rows that it decodes into (`internal/decode/csvfixtures_test.go`);
- the series, the failures and the log lines of a collector's rules over it
  (`internal/transform/csvfixtures_test.go`);
- whole probes: of an `http` collector at a stand-in that sends the file
  with one `Content-Type` or another, and of a `localfile` collector reading
  the file or a directory of them
  (`internal/exporter/csvfixtures_probe_test.go` and
  `csvfixtures_localfile_test.go`). Every series of each answer is asserted,
  in the order it is answered, in the text format and, where the two differ,
  in OpenMetrics.

A table of 5,000 rows, for the limits, is generated by the test that reads
it.

What the user documentation tells a reader to expect of a file or a page
([Reading CSV](DECODERS.md#reading-csv-what-to-expect),
[Reading HTML](METRICS.md#reading-html-what-to-expect)) is checked line
by line, over small bodies written in the test, by
`internal/transform/csvfixtures_expect_test.go` and
`internal/exporter/htmlfixtures_expect_test.go`. The table of what a
`Content-Type` names is checked by `internal/decode/detectformat_test.go`. A
line added to either table gets its case there.

| File | What it stands for |
| --- | --- |
| `status.csv` | The specification's own example: a header and two rows. |
| `tickets-rfc4180.csv` | A helpdesk's ticket export as RFC 4180 writes it: CRLF line ends, and fields with commas, doubled quotes and line breaks in quotes. |
| `inventory-semicolon.csv` | A stock list as a spreadsheet saves it with a German or Bulgarian locale: semicolons between the fields, and numbers with a decimal comma in quotes. |
| `stock-padded-quotes.csv` | A stock list as a report writer lays it out: semicolons between the fields, every text in quotes and padded with blanks after the closing quote to its column's width, numbers to the right. Read with `trim_space`. |
| `sensors.tsv` | A data logger's tab-separated readings, with empty fields in the middle of rows and at their end, and fields padded with spaces. |
| `queues-pipe.txt` | A query's result as `psql -A` prints it: fields separated by a pipe, and a footer counting the rows. |
| `accounts-colon.txt` | Accounts in the form of `/etc/passwd`: no header, fields separated by a colon. |
| `readings-noheader.csv` | What a data logger appends to its file: no header, a reading a line. |
| `cities-utf8-bom.csv` | A list of cities with headers and values in Cyrillic, accented Latin, Greek, CJK and emoji, as a spreadsheet's "CSV UTF-8" saves it, with a byte order mark. |
| `cities-utf16le-bom.csv` | The same list as a spreadsheet's "Unicode text": UTF-16, little-endian, with a byte order mark. |
| `cities-utf16be.csv` | The same list in UTF-16, big-endian, without a byte order mark. |
| `oblasti-utf8.csv` | The Bulgarian part of such a list, in UTF-8 without a byte order mark. |
| `oblasti-windows-1251.csv` | The same Bulgarian list as an older system writes it, in windows-1251. |
| `communes-iso-8859-1.csv` | The French part of such a list in ISO 8859-1. |
| `nodes-space-aligned.txt` | A cluster tool's table: columns aligned with spaces, numbers to the right, a note of several words in quotes. |
| `hosts-trailing-delimiter.csv` | An export that ends every line, the header's too, with the delimiter. |
| `jobs-short-rows.csv` | A scheduler's report whose writer stops a row at its last value: rows with fewer fields than the header. |
| `jobs-blank-lines.csv` | The same report with blank lines between the rows and after them, and one line of blanks. |
| `jobs-no-final-newline.csv` | The same report without a line end after its last row. |
| `jobs-unquoted-comma.csv` | The same report with a job whose name has a comma and no quotes around it: a row with a value past the header's last column, which fails the decode. |
| `usage-duplicate-columns.csv` | A capacity report whose header names two pairs of columns alike. |
| `usage-unnamed-column.csv` | A capacity report saved from a spreadsheet with an empty header cell above a column of values. |
| `numbers.csv` | The ways exports write a number, and what they write in place of one. |
| `backups-times.csv` | A backup tool's report, each column's time written another way. |
| `usgs-all-hour.csv` | The USGS earthquake feed's `all_hour.csv`, in its documented columns, for `examples/config.usgs.csv-test.yaml`. |
| `service-status.csv` | A fleet's status export: a row per service and host, its state in words, counters and gauges. |
| `volumes-cr.csv` | A storage report as a spreadsheet's "CSV (Macintosh)" saves it: every line ends with a carriage return alone, and a note in quotes has one inside it. |
| `scale-mixed-line-ends.txt` | A balance's log that several tools appended to: no header, semicolons between the fields, texts in quotes padded with blanks, and lines that end with a carriage return alone, with CRLF and with a line feed. Read with `trim_space`. |

Several of them are written in a way that an editor would undo (CRLF line
ends, lone carriage returns, a byte order mark, UTF-16 and legacy encodings,
blanks at the end of a line, no final line end), and a test checks that each
still is. A file added to `testdata/csv` goes in this table and in the list
of `internal/decode/csvfixtures_test.go`, which fails until it is in both.
