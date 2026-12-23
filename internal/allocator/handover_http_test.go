//go:build !select_request_types || request_type_http

package allocator

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// movedByReload is an allocator of r1, r2 and r3 whose reload has just moved
// the static target t0 (interval 30s) from was to is, and the generation of
// is's bundle before the reload.
func movedByReload(t *testing.T) (a *Allocator, clock *fakeClock, was, is, before string) {
	t.Helper()
	members := []string{"r1", "r2", "r3"}
	p := writeInputs(t, testConfig, shardKeyed(10, func(i int) string { return fmt.Sprintf("k%d", i) }), "")
	a, clock = settledAllocator(t, mustLoad(t, p), members...)
	was, _ = allocapi.Owner(members, "k0")
	moved := ""
	for i := range 100 {
		if owner, _ := allocapi.Owner(members, fmt.Sprintf("x%d", i)); owner != was {
			moved = fmt.Sprintf("x%d", i)
			break
		}
	}
	is, _ = allocapi.Owner(members, moved)
	before = a.Bundle(is).Generation
	testutil.WriteIn(t, filepath.Dir(p.Config), filepath.Base(p.StaticTargets), shardKeyed(10, func(i int) string {
		if i == 0 {
			return moved
		}
		return fmt.Sprintf("k%d", i)
	}))
	if !a.Reload(p) {
		t.Fatal("the changed file was not put in force")
	}
	if !slices.Contains(share(t, a, was), "t0") || !slices.Contains(share(t, a, is), "t0") {
		t.Fatalf("right after the reload t0 is with %s %v and %s %v, want both", was, share(t, a, was), is, share(t, a, is))
	}
	return a, clock, was, is, before
}

// beatStuck moves the clock on by d in steps of a heartbeat interval, every
// member heartbeating at each, stuck saying the bundle generation stuck, as a
// replica that cannot fetch its new bundle does, and the others the bundle
// they are to have.
func beatStuck(t *testing.T, a *Allocator, clock *fakeClock, d time.Duration, stuck, generation string, others ...string) {
	t.Helper()
	for step := time.Duration(0); step < d; step += allocapi.DefaultHeartbeatInterval {
		clock.Advance(min(allocapi.DefaultHeartbeatInterval, d-step))
		beat(t, a, others...)
		if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: stuck, Advertise: advertiseOf(stuck), Generation: generation})); err != nil {
			t.Fatal(err)
		}
	}
}

func othersThan(member string) []string {
	return slices.DeleteFunc([]string{"r1", "r2", "r3"}, func(m string) bool { return m == member })
}

// A static target that moved stays with its old owner past its interval while
// its new owner has not put a bundle holding it in force, as one that cannot
// fetch its bundle over a bad connection: otherwise nobody would scrape it.
// Once the new owner has it, the old owner keeps it one more interval, by
// when the new owner has scraped it, and then gives it up.
func TestAMovedTargetDrainsUntilItsNewOwnerHasIt(t *testing.T) {
	a, clock, was, is, before := movedByReload(t)
	beatStuck(t, a, clock, 2*time.Minute, is, before, othersThan(is)...)
	if !slices.Contains(share(t, a, was), "t0") {
		t.Fatalf("t0's old owner %s gave it up though its new owner %s never had it: %v", was, is, share(t, a, was))
	}
	// The new owner puts its bundle in force.
	beat(t, a, "r1", "r2", "r3")
	if !slices.Contains(share(t, a, was), "t0") {
		t.Fatalf("t0's old owner %s gave it up the moment its new owner had it, before it could scrape it", was)
	}
	keepBeating(t, a, clock, 20*time.Second, "r1", "r2", "r3")
	if !slices.Contains(share(t, a, was), "t0") {
		t.Fatalf("t0's old owner %s gave it up within its interval of the new owner having it", was)
	}
	keepBeating(t, a, clock, 20*time.Second, "r1", "r2", "r3")
	if slices.Contains(share(t, a, was), "t0") {
		t.Errorf("t0's old owner %s still has it an interval after its new owner has: %v", was, share(t, a, was))
	}
	if !slices.Contains(share(t, a, is), "t0") {
		t.Errorf("t0's new owner %s lost it: %v", is, share(t, a, is))
	}
}

// A new owner that never has the moved target (it refuses its bundles, or
// cannot fetch them) does not keep it on its old owner for ever: the drain
// ends MaxHandoverWait after its interval.
func TestAMovedTargetDrainsAtMostMaxHandoverWaitLonger(t *testing.T) {
	a, clock, was, is, before := movedByReload(t)
	beatStuck(t, a, clock, 30*time.Second+MaxHandoverWait-allocapi.DefaultHeartbeatInterval, is, before, othersThan(is)...)
	if !slices.Contains(share(t, a, was), "t0") {
		t.Fatalf("t0's old owner %s gave it up before MaxHandoverWait passed", was)
	}
	beatStuck(t, a, clock, 2*allocapi.DefaultHeartbeatInterval, is, before, othersThan(is)...)
	if slices.Contains(share(t, a, was), "t0") {
		t.Errorf("t0's old owner %s still has it MaxHandoverWait after its interval", was)
	}
}

// The targets of a replica that says it is shutting down are in the others'
// shares when its heartbeat is answered: with those that move between the
// replicas that stay, none is left out and none is lost.
func TestAReplicaShuttingDownHandsItsTargetsOverAtOnce(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, testConfig, staticTargets(30), "")), "r1", "r2", "r3")
	left := share(t, a, "r2")
	if len(left) == 0 {
		t.Fatal("r2 has no targets to hand over")
	}
	news := a.changes()
	shutDown(t, a, "r2")
	select {
	case <-news:
	default:
		t.Error("the bundle requests that are held were not answered")
	}
	others := append(share(t, a, "r1"), share(t, a, "r3")...)
	for i := range 30 {
		if name := fmt.Sprintf("t%03d", i); !slices.Contains(others, name) {
			t.Errorf("%s is in no share after r2 said it shuts down (r2 had it: %v)", name, slices.Contains(left, name))
		}
	}
}
