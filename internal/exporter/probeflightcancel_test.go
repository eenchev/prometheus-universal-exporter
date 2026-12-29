package exporter

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"sync"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Cancellation of the probes that share a trip (probeflight.go), driven by
// channels alone: no step waits for a time to pass.

// heldWork is work that says it runs, with its context, and ends when let go.
type heldWork struct {
	started chan context.Context
	release chan struct{}
	result  *probeResult
}

func newHeldWork(status int) *heldWork {
	return &heldWork{started: make(chan context.Context, 1), release: make(chan struct{}), result: &probeResult{status: status, ok: true}}
}

func (h *heldWork) run(ctx context.Context) *probeResult {
	h.started <- ctx
	<-h.release
	return h.result
}

type flightOutcome struct {
	result *probeResult
	shared bool
	err    error
}

// join has a caller of key wait in a goroutine of its own, and returns once
// it is one of want waiters.
func join(t *testing.T, flights *probeFlights, key flightKey, work func(context.Context) *probeResult, want int) (leave context.CancelFunc, outcome <-chan flightOutcome) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	out := make(chan flightOutcome, 1)
	go func() {
		result, shared, err := flights.do(ctx, key, work)
		out <- flightOutcome{result, shared, err}
	}()
	testutil.WaitFor(t, "the caller to wait", func() bool {
		flights.mu.Lock()
		defer flights.mu.Unlock()
		flight := flights.flights[key]
		return flight != nil && flight.waiters == want
	})
	return cancel, out
}

// A caller that leaves, the one that started the work or one that joined,
// is told so at once and takes nothing from the others: the work's context
// stands, and every caller left gets the one result.
func TestAWaiterLeavingLeavesTheWorkToTheOthers(t *testing.T) {
	for _, leaves := range []int{0, 1} {
		flights, key, work := newProbeFlights(), flightKey{probe: "key"}, newHeldWork(http.StatusOK)
		var leave [3]context.CancelFunc
		var outcome [3]<-chan flightOutcome
		for i := range leave {
			leave[i], outcome[i] = join(t, flights, key, work.run, i+1)
		}
		ctx := <-work.started
		leave[leaves]()
		if got := <-outcome[leaves]; !errors.Is(got.err, context.Canceled) || got.result != nil {
			t.Fatalf("caller %d left and got %+v", leaves, got)
		}
		if ctx.Err() != nil {
			t.Fatalf("caller %d leaving cancelled the work of the others: %v", leaves, ctx.Err())
		}
		close(work.release)
		for i := range outcome {
			if i == leaves {
				continue
			}
			if got := <-outcome[i]; got.err != nil || got.result != work.result || got.shared != (i > 0) {
				t.Errorf("caller %d of the work caller %d left got %+v", i, leaves, got)
			}
		}
		if flights.inFlight() != 0 {
			t.Error("the finished flight was left behind")
		}
	}
}

// The last caller leaving cancels the work, and a caller that arrives
// afterwards, while the cancelled work has still not ended, starts afresh
// rather than wait for a cancelled result. The cancelled work ending then
// neither answers the new caller nor removes its flight, which a third one
// still joins.
func TestACallerAfterTheLastLeftStartsAfresh(t *testing.T) {
	flights, key := newProbeFlights(), flightKey{probe: "key"}
	abandoned, fresh := newHeldWork(http.StatusTeapot), newHeldWork(http.StatusOK)
	leaveFirst, first := join(t, flights, key, abandoned.run, 1)
	leaveSecond, second := join(t, flights, key, abandoned.run, 2)
	ctx := <-abandoned.started
	leaveFirst()
	<-first
	if ctx.Err() != nil {
		t.Fatal("the work was cancelled with a caller left")
	}
	leaveSecond()
	<-second
	// The last caller cancels the work before it is told that it left.
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("the last caller left and the work's context is %v", ctx.Err())
	}
	if flights.inFlight() != 0 {
		t.Fatal("the cancelled work can still be joined")
	}

	_, third := join(t, flights, key, fresh.run, 1)
	freshCtx := <-fresh.started
	flights.mu.Lock()
	running := flights.flights[key]
	flights.mu.Unlock()
	close(abandoned.release)
	// The cancelled work ends: its goroutine has no other sign outside.
	for range 100 {
		runtime.Gosched()
	}
	flights.mu.Lock()
	kept := flights.flights[key] == running
	flights.mu.Unlock()
	if !kept || freshCtx.Err() != nil {
		t.Fatalf("the cancelled work's end took the new flight: kept %t, its context %v", kept, freshCtx.Err())
	}
	_, fourth := join(t, flights, key, fresh.run, 2)
	close(fresh.release)
	if got := <-third; got.err != nil || got.shared || got.result != fresh.result {
		t.Errorf("the caller after the last left got %+v", got)
	}
	if got := <-fourth; got.err != nil || !got.shared || got.result != fresh.result {
		t.Errorf("the caller that joined it got %+v", got)
	}
}

// Work that ends at the moment its callers leave answers each of them once,
// with the result or with its leaving, never with neither; the work runs
// once for each flight, and none is left behind.
func TestCompletionAndCancellationAtOnce(t *testing.T) {
	flights, key := newProbeFlights(), flightKey{probe: "key"}
	for round := range 2000 {
		work := newHeldWork(http.StatusOK)
		ctx, leave := context.WithCancel(context.Background())
		var callers sync.WaitGroup
		outcomes := make([]flightOutcome, 3)
		for i := range outcomes {
			callers.Go(func() {
				caller := ctx
				if i == 2 && round%2 == 0 {
					// One that stays gets a whole result in either order.
					caller = context.Background()
				}
				outcomes[i].result, outcomes[i].shared, outcomes[i].err = flights.do(caller, key, func(ctx context.Context) *probeResult {
					select {
					case work.started <- ctx:
					default:
					}
					<-work.release
					return work.result
				})
			})
		}
		<-work.started
		start := make(chan struct{})
		callers.Go(func() { <-start; leave() })
		callers.Go(func() { <-start; close(work.release) })
		close(start)
		callers.Wait()
		for i, got := range outcomes {
			if got.err == nil && got.result != work.result || got.err != nil && (got.result != nil || !errors.Is(got.err, context.Canceled)) {
				t.Fatalf("round %d: caller %d got %+v", round, i, got)
			}
			if i == 2 && round%2 == 0 && got.err != nil {
				t.Fatalf("round %d: the caller that stayed got %v", round, got.err)
			}
		}
	}
	testutil.WaitFor(t, "every flight to end", func() bool { return flights.inFlight() == 0 })
}
