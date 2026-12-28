package allocator

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// membershipAllocator is an allocator without inputs on a clock of the
// test's own, for the tests of the member list alone.
func membershipAllocator(t *testing.T, settle time.Duration) (*Allocator, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	return New(nil, Options{Settle: settle, Clock: clock, Logger: testutil.QuietLogger(t)}), clock
}

// lastSequence is the last sequence stamp gave.
var lastSequence atomic.Uint64

// stamp gives hb the instance "test", when it names none, and the next
// sequence, when it has none: what a replica's client sets.
func stamp(hb allocapi.Heartbeat) allocapi.Heartbeat {
	if hb.Instance == "" {
		hb.Instance = "test"
	}
	if hb.Sequence == 0 {
		hb.Sequence = lastSequence.Add(1)
	}
	return hb
}

// beat sends a heartbeat of each member, saying the bundle it has.
func beat(t *testing.T, a *Allocator, members ...string) {
	t.Helper()
	for _, name := range members {
		// As an exporter does, it says the bundle it has in force: the one
		// the allocator holds for it, taken at once.
		var generation string
		if b := a.Bundle(name); b != nil {
			generation = b.Generation
		}
		if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: name, Advertise: advertiseOf(name), Generation: generation})); err != nil {
			t.Fatal(err)
		}
	}
}

// advertiseOf is the address a member named name heartbeats with: its name,
// with what no host name holds, as a name some tests give to see it escaped
// has, written as a hyphen, and port 9115.
func advertiseOf(name string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, name) + ":9115"
}

// keepBeating moves the clock on by d in steps of a heartbeat interval, the
// members heartbeating at each.
func keepBeating(t *testing.T, a *Allocator, clock *fakeClock, d time.Duration, members ...string) {
	t.Helper()
	for step := time.Duration(0); step < d; step += allocapi.DefaultHeartbeatInterval {
		clock.Advance(min(allocapi.DefaultHeartbeatInterval, d-step))
		beat(t, a, members...)
	}
}

func effective(a *Allocator) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.settled {
		return nil
	}
	return slices.Clone(a.effective)
}

func memberChanges(a *Allocator) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.memberChanges
}

// The first member list forms once the members have held for the settle
// time, and not before: a heartbeat a moment before is too soon.
func TestTheFirstMemberListFormsAfterTheSettleTime(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "r1", "r2")
	clock.Advance(15*time.Second - time.Millisecond)
	if got := effective(a); got != nil {
		t.Fatalf("the member list formed before the settle time: %v", got)
	}
	clock.Advance(time.Millisecond)
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("got the member list %v, want [r1 r2]", got)
	}
	if memberChanges(a) != 0 {
		t.Errorf("forming the first member list counted %d changes", memberChanges(a))
	}
}

// Without a settle time, the first member list still waits a heartbeat
// interval from the start, so every replica has been heard from: an
// allocator that restarts does not hand out shares from the first replica
// it hears.
func TestTheFirstMemberListWaitsAHeartbeatInterval(t *testing.T) {
	a, clock := membershipAllocator(t, 0)
	beat(t, a, "r1")
	clock.Advance(allocapi.DefaultHeartbeatInterval / 2)
	beat(t, a, "r2")
	if got := effective(a); got != nil {
		t.Fatalf("the member list formed before a heartbeat interval: %v", got)
	}
	clock.Advance(allocapi.DefaultHeartbeatInterval / 2)
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("got the member list %v, want [r1 r2]", got)
	}
}

// The first member list waits the heartbeat interval configured, not the
// default one: a shorter one forms it sooner, and a longer one later, so a
// replica heartbeating at the longer interval is heard first.
func TestTheFirstMemberListWaitsTheConfiguredHeartbeatInterval(t *testing.T) {
	for _, interval := range []time.Duration{4 * time.Second, 30 * time.Second} {
		clock := newFakeClock()
		a := New(nil, Options{HeartbeatInterval: interval, Clock: clock, Logger: testutil.QuietLogger(t)})
		beat(t, a, "r1")
		clock.Advance(interval - time.Millisecond)
		if got := effective(a); got != nil {
			t.Errorf("%s: the member list formed before a heartbeat interval: %v", interval, got)
		}
		clock.Advance(time.Millisecond)
		if got := effective(a); !slices.Equal(got, []string{"r1"}) {
			t.Errorf("%s: got the member list %v a heartbeat interval after the start, want [r1]", interval, got)
		}
		a.BeginShutdown()
	}
}

// A member is live for three of the configured heartbeat intervals after
// its last heartbeat, and no longer: with a 2s interval it stops being live
// at 6s, not at the default 30s, and the member list loses it the settle
// time after that.
func TestAMemberIsDroppedAfterThreeConfiguredHeartbeatIntervals(t *testing.T) {
	clock := newFakeClock()
	a := New(nil, Options{Settle: 5 * time.Second, HeartbeatInterval: 2 * time.Second, Clock: clock, Logger: testutil.QuietLogger(t)})
	t.Cleanup(a.BeginShutdown)
	beat(t, a, "r1", "r2")
	clock.Advance(5 * time.Second)
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("got the member list %v, want [r1 r2]", got)
	}
	beat(t, a, "r1", "r2")
	clock.Advance(6*time.Second - time.Millisecond)
	if live, _ := isLive(a, "r2"); !live {
		t.Fatal("r2 stopped being live before three heartbeat intervals")
	}
	beat(t, a, "r1")
	clock.Advance(time.Millisecond)
	if live, _ := isLive(a, "r2"); live {
		t.Fatal("r2 is still live three heartbeat intervals after its last heartbeat")
	}
	clock.Advance(5*time.Second - time.Millisecond)
	beat(t, a, "r1")
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("r2 left the member list before the settle time: %v", got)
	}
	clock.Advance(time.Millisecond)
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("got the member list %v, want [r1]", got)
	}
}

// A member that joins changes the member list once its heartbeats have held
// for the settle time.
func TestAJoiningMemberTakesEffectAfterTheSettleTime(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "r1")
	keepBeating(t, a, clock, 20*time.Second, "r1")
	beat(t, a, "r2")
	keepBeating(t, a, clock, 10*time.Second, "r1", "r2")
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("the joining member took effect within the settle time: %v", got)
	}
	keepBeating(t, a, clock, 10*time.Second, "r1", "r2")
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("got the member list %v, want [r1 r2]", got)
	}
	if memberChanges(a) != 1 {
		t.Errorf("counted %d member list changes, want 1", memberChanges(a))
	}
}

// A member whose heartbeats stop leaves the live members after the member
// TTL, and the member list the settle time after that.
func TestASilentMemberLeavesAfterTheTTLAndTheSettleTime(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "r1", "r2")
	keepBeating(t, a, clock, 20*time.Second, "r1", "r2")
	keepBeating(t, a, clock, allocapi.MemberTTL(allocapi.DefaultHeartbeatInterval)+10*time.Second, "r1")
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("the silent member left before its TTL and the settle time: %v", got)
	}
	keepBeating(t, a, clock, 10*time.Second, "r1")
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("got the member list %v, want [r1]", got)
	}
}

// shutDown sends the heartbeat of a member that shuts down.
func shutDown(t *testing.T, a *Allocator, member string) {
	t.Helper()
	if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: member, Advertise: advertiseOf(member), ShuttingDown: true})); err != nil {
		t.Fatal(err)
	}
}

// A member shutting down leaves the live members and the member list at once,
// without waiting for its TTL or the settle time.
func TestAMemberShuttingDownLeavesAtOnce(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "r1", "r2")
	keepBeating(t, a, clock, 20*time.Second, "r1", "r2")
	shutDown(t, a, "r2")
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("got the member list %v right after r2 shut down, want [r1]", got)
	}
	// Its later heartbeats while it stops change nothing.
	shutDown(t, a, "r2")
	if got := memberChanges(a); got != 1 {
		t.Errorf("counted %d member list changes, want 1", got)
	}
}

// A member shutting down takes the whole proposed list into force, with a
// member that joined within the settle time, as each new replica of a rollout
// has when the old one it replaces is stopped.
func TestAMemberShuttingDownHandsOverToAMemberJustJoined(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "old1", "old2")
	keepBeating(t, a, clock, 20*time.Second, "old1", "old2")
	for i, want := range [][]string{{"new1", "old2"}, {"new1", "new2"}} {
		clock.Advance(time.Second)
		beat(t, a, fmt.Sprintf("new%d", i+1))
		shutDown(t, a, fmt.Sprintf("old%d", i+1))
		if got := effective(a); !slices.Equal(got, want) {
			t.Fatalf("got the member list %v after replacement %d, want %v", got, i+1, want)
		}
	}
	keepBeating(t, a, clock, time.Minute, "new1", "new2")
	if got := memberChanges(a); got != 2 {
		t.Errorf("counted %d member list changes, want one for each replica replaced", got)
	}
}

// A member that joins and shuts down again before it is in the member list
// changes nothing of it, not even for another member that is joining.
func TestAJoiningMemberShuttingDownDoesNotEndTheSettleTime(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "r1")
	keepBeating(t, a, clock, 20*time.Second, "r1")
	beat(t, a, "r2", "r3")
	shutDown(t, a, "r3")
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("got the member list %v, want [r1] until r2 has been live for the settle time", got)
	}
}

// When nobody else is live, a member shutting down has nobody to hand over
// to: the list stays, and changes once the members back, or others, have held
// for the settle time, so the first one back does not take every target.
func TestTheLastMemberShuttingDownKeepsTheListUntilTheSettleTime(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "r1")
	keepBeating(t, a, clock, 20*time.Second, "r1")
	shutDown(t, a, "r1")
	clock.Advance(5 * time.Second)
	beat(t, a, "n1")
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("got the member list %v when the first member is back, want [r1] still", got)
	}
	clock.Advance(5 * time.Second)
	beat(t, a, "n1", "n2")
	keepBeating(t, a, clock, 15*time.Second, "n1", "n2")
	if got := effective(a); !slices.Equal(got, []string{"n1", "n2"}) {
		t.Fatalf("got the member list %v, want [n1 n2]", got)
	}
}

// A member that restarts after a clean shutdown joins again as any member
// does: it is back in the list after the settle time.
func TestARestartedMemberJoinsAgainAfterTheSettleTime(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "r1", "r2")
	keepBeating(t, a, clock, 20*time.Second, "r1", "r2")
	shutDown(t, a, "r2")
	keepBeating(t, a, clock, 10*time.Second, "r1")
	beat(t, a, "r2")
	keepBeating(t, a, clock, 15*time.Second-time.Millisecond, "r1", "r2")
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("got the member list %v before the settle time, want [r1]", got)
	}
	keepBeating(t, a, clock, time.Millisecond, "r1", "r2")
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("got the member list %v, want [r1 r2]", got)
	}
}

// A member that is killed, saying nothing, and is back within its TTL and the
// settle time keeps its place: nothing moves.
func TestAMemberBackInsideTheSettleTimeKeepsItsPlace(t *testing.T) {
	a, clock := membershipAllocator(t, 15*time.Second)
	beat(t, a, "r1", "r2")
	keepBeating(t, a, clock, 20*time.Second, "r1", "r2")
	keepBeating(t, a, clock, allocapi.MemberTTL(allocapi.DefaultHeartbeatInterval)+10*time.Second, "r1")
	if ok, _ := isLive(a, "r2"); ok {
		t.Fatal("r2 is live past its TTL")
	}
	beat(t, a, "r2")
	keepBeating(t, a, clock, time.Minute, "r1", "r2")
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("got the member list %v, want [r1 r2]", got)
	}
	if memberChanges(a) != 0 {
		t.Errorf("a restart inside the settle time counted %d member list changes", memberChanges(a))
	}
}

// The heartbeat of a member shutting down that the allocator never heard
// from adds nothing.
func TestAShuttingDownHeartbeatOfAStrangerAddsNothing(t *testing.T) {
	a, clock := membershipAllocator(t, 0)
	beat(t, a, "r1")
	if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: "r2", Advertise: "r2:9115", ShuttingDown: true})); err != nil {
		t.Fatal(err)
	}
	clock.Advance(allocapi.DefaultHeartbeatInterval)
	if got := effective(a); !slices.Equal(got, []string{"r1"}) {
		t.Fatalf("got the member list %v, want [r1]", got)
	}
}

// A heartbeat without a member, a host:port to probe it at, an instance or
// a sequence is refused.
func TestAHeartbeatWithoutMemberOrAddressIsRefused(t *testing.T) {
	a, _ := membershipAllocator(t, 0)
	for _, hb := range []allocapi.Heartbeat{
		{Member: "", Advertise: "a:1"},
		{Member: "  ", Advertise: "a:1"},
		{Member: "a\nb", Advertise: "a:1"},
		{Member: "a", Advertise: ""},
		{Member: "a", Advertise: "a"},
		{Member: "a", Advertise: ":9115"},
		{Member: "a", Advertise: "a:"},
		{Member: "a", Advertise: "a:http"},
		{Member: "a", Advertise: "a:0"},
		{Member: "a", Advertise: "a:65536"},
		{Member: "a", Advertise: "a:99999"},
		{Member: "a", Advertise: "a:+80"},
		{Member: "a", Advertise: "a:-1"},
		{Member: "a", Advertise: "a:0x50"},
		{Member: "a", Advertise: "http://a:80"},
		{Member: "a", Advertise: "a b:80"},
		{Member: "a", Advertise: "user@a:80"},
		{Member: "a", Advertise: "a:1", Instance: strings.Repeat("i", 65)},
	} {
		if _, err := a.Heartbeat(stamp(hb)); !errors.Is(err, ErrBadHeartbeat) {
			t.Errorf("%+v: got %v, want it refused", hb, err)
		}
	}
	for _, hb := range []allocapi.Heartbeat{
		{Member: "a", Advertise: "a:1", Sequence: 1},
		{Member: "a", Advertise: "a:1", Instance: "i"},
	} {
		if _, err := a.Heartbeat(hb); !errors.Is(err, ErrBadHeartbeat) {
			t.Errorf("%+v: got %v, want it refused", hb, err)
		}
	}
	for _, advertise := range []string{"[::1]:9115", "a:1", "a:65535"} {
		if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: "a", Advertise: advertise})); err != nil {
			t.Errorf("a heartbeat advertising %s was refused: %v", advertise, err)
		}
	}
}

// The allocator takes as many live members as its bound: the heartbeat of a
// new member beyond it is refused, logged once and counted, while the
// members it has keep heartbeating and a member shutting down is no new
// one. A member whose heartbeats stopped frees its place once its TTL has
// run out, though it stays in the member list for the settle time.
func TestNewMembersBeyondTheBoundAreRefused(t *testing.T) {
	clock := newFakeClock()
	logs := testutil.CaptureLogs(t)
	a := New(nil, Options{Settle: 15 * time.Second, MaxMembers: 2, Clock: clock, Logger: slog.Default()})
	beat(t, a, "r1", "r2")
	keepBeating(t, a, clock, 20*time.Second, "r1", "r2")
	for range 3 {
		if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: "r3", Advertise: "r3:9115"})); !errors.Is(err, ErrTooManyMembers) {
			t.Fatalf("a third member of two allowed: got %v, want ErrTooManyMembers", err)
		}
	}
	if got := strings.Count(logs.String(), "refusing the heartbeats of new members"); got != 1 {
		t.Errorf("the refusals were logged %d times, want once:\n%s", got, logs)
	}
	var metrics strings.Builder
	if err := a.WriteMetrics(&metrics); err != nil || !strings.Contains(metrics.String(), "pue_allocator_members_refused_total 3\n") {
		t.Errorf("the refusals are not counted 3 (%v):\n%s", err, metrics.String())
	}
	beat(t, a, "r1", "r2")
	if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: "r4", Advertise: "r4:9115", ShuttingDown: true})); err != nil {
		t.Errorf("the shutting-down heartbeat of a stranger was refused: %v", err)
	}
	keepBeating(t, a, clock, allocapi.MemberTTL(allocapi.DefaultHeartbeatInterval), "r1")
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2"}) {
		t.Fatalf("got the member list %v before the settle time, want [r1 r2]", got)
	}
	if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: "r3", Advertise: "r3:9115"})); err != nil {
		t.Fatalf("r3 was refused after r2's TTL ran out: %v", err)
	}
	keepBeating(t, a, clock, 20*time.Second, "r1", "r3")
	if got := effective(a); !slices.Equal(got, []string{"r1", "r3"}) {
		t.Errorf("got the member list %v, want [r1 r3]", got)
	}
	if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: "r5", Advertise: "r5:9115"})); !errors.Is(err, ErrTooManyMembers) {
		t.Errorf("a new member beyond the bound again: got %v, want ErrTooManyMembers", err)
	}
	if got := strings.Count(logs.String(), "refusing the heartbeats of new members"); got != 2 {
		t.Errorf("a refusal after a new member was taken was not logged again: %d lines", got)
	}
}

// isLive reports whether name is a live member, and the address it
// advertises.
func isLive(a *Allocator, name string) (bool, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.members[name]
	if m == nil {
		return false, ""
	}
	return a.live(m, a.clock.Now()), m.advertise
}

// A heartbeat that reaches the allocator after a later one of the same
// replica process, as one the replica gave up waiting for may, is answered
// but changes nothing: arriving after the heartbeat saying the replica
// shuts down, it does not make the member live again, whether the member
// is still in the member list or already left it. A restarted replica, a
// new instance counting from 1, is taken, and a late heartbeat of the
// process it replaced is not.
func TestALateHeartbeatDoesNotUndoALaterOne(t *testing.T) {
	for _, settle := range []time.Duration{15 * time.Second, 0} {
		a, clock := membershipAllocator(t, settle)
		send := func(hb allocapi.Heartbeat) {
			t.Helper()
			hb.Member = "r2"
			if hb.Advertise == "" {
				hb.Advertise = "old:9115"
			}
			if _, err := a.Heartbeat(hb); err != nil {
				t.Fatal(err)
			}
		}
		beat(t, a, "r1")
		send(allocapi.Heartbeat{Instance: "old", Sequence: 7})
		keepBeating(t, a, clock, 20*time.Second, "r1")
		send(allocapi.Heartbeat{Instance: "old", Sequence: 8})
		send(allocapi.Heartbeat{Instance: "old", Sequence: 10, ShuttingDown: true})
		if ok, _ := isLive(a, "r2"); ok {
			t.Fatalf("settle %s: r2 is live after it said it shuts down", settle)
		}
		keepBeating(t, a, clock, settle, "r1")
		if got := effective(a); !slices.Equal(got, []string{"r1"}) {
			t.Fatalf("settle %s: got the member list %v the settle time after r2 shut down, want [r1]", settle, got)
		}
		for _, sequence := range []uint64{9, 10, 3} {
			send(allocapi.Heartbeat{Instance: "old", Sequence: sequence})
			if ok, _ := isLive(a, "r2"); ok {
				t.Fatalf("settle %s: a late heartbeat of sequence %d made r2 live again", settle, sequence)
			}
		}
		send(allocapi.Heartbeat{Instance: "new", Sequence: 1, Advertise: "new:9115"})
		if ok, advertise := isLive(a, "r2"); !ok || advertise != "new:9115" {
			t.Fatalf("settle %s: the restarted r2 was not taken: live %v at %s", settle, ok, advertise)
		}
		send(allocapi.Heartbeat{Instance: "old", Sequence: 11, Advertise: "old:9115"})
		if _, advertise := isLive(a, "r2"); advertise != "new:9115" {
			t.Errorf("settle %s: a late heartbeat of the replaced process was applied: r2 at %s", settle, advertise)
		}
		send(allocapi.Heartbeat{Instance: "new", Sequence: 2, Advertise: "new:9115", ShuttingDown: true})
		if ok, _ := isLive(a, "r2"); ok {
			t.Errorf("settle %s: the restarted r2 is live after it said it shuts down", settle)
		}
	}
}

// A refusal is logged once however often it is reported, and again when
// the same bundle is refused after the replica reported none: a heartbeat
// without a refusal says the one before is over.
func TestARefusalIsLoggedAgainAfterOneIsOver(t *testing.T) {
	clock := newFakeClock()
	logs := testutil.CaptureLogs(t)
	a := New(nil, Options{Clock: clock, Logger: slog.Default()})
	refused := &allocapi.Refusal{Generation: "g2", Error: "bad"}
	for _, hb := range []allocapi.Heartbeat{
		{Generation: "g1", Refused: refused},
		{Generation: "g1", Refused: refused},
		{Generation: "g3"},
		{Generation: "g3", Refused: refused},
		{Generation: "g3", Refused: refused},
	} {
		hb.Member, hb.Advertise = "r1", "r1:9115"
		if _, err := a.Heartbeat(stamp(hb)); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Count(logs.String(), "a replica refused its bundle"); got != 2 {
		t.Errorf("the refusals were logged %d times, want twice:\n%s", got, logs)
	}
}

// The refusal of a replica kept out for the request types its build lacks
// is not blamed on the configuration: the log that it is kept out says to
// fix the build.
func TestTheRefusalOfAKeptOutReplicaDoesNotBlameTheConfiguration(t *testing.T) {
	clock := newFakeClock()
	logs := testutil.CaptureLogs(t)
	a := New(nil, Options{Clock: clock, Logger: slog.Default()})
	a.mu.Lock()
	a.inputs = inputsOf(
		model.Collector{Name: "router", Request: model.RequestConfig{Type: "gnmi"}},
	)
	a.mu.Unlock()
	for _, member := range []string{"plain", "full"} {
		types := []string{"http"}
		if member == "full" {
			types = append(types, "gnmi")
		}
		hb := allocapi.Heartbeat{Member: member, Advertise: member + ":9115", RequestTypes: types, Refused: &allocapi.Refusal{Generation: "g1", Error: "bad"}}
		if _, err := a.Heartbeat(stamp(hb)); err != nil {
			t.Fatal(err)
		}
	}
	var blamed []string
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "fix the configuration the allocator serves") {
			blamed = append(blamed, line)
		}
	}
	if len(blamed) != 1 || !strings.Contains(blamed[0], `"member":"full"`) {
		t.Errorf("the configuration was blamed for %d refusals, want full's alone:\n%s", len(blamed), logs)
	}
}

// An instance started with a shorter --members.heartbeat-interval, 5s, than the
// instances before it said, 40s, hears each replica first at the replica's
// next heartbeat on the old interval. The first replica's heartbeat says 40s,
// so the first member list waits 40s after the start, by which every replica
// has been heard, rather than forming after the settle time of those heard
// first and changing as the rest arrive.
func TestTheFirstMemberListWaitsTheIntervalTheReplicasHeartbeatAt(t *testing.T) {
	clock := newFakeClock()
	a := New(nil, Options{Settle: 15 * time.Second, HeartbeatInterval: 5 * time.Second, Clock: clock, Logger: testutil.QuietLogger(t)})
	t.Cleanup(a.BeginShutdown)
	at := func(interval time.Duration, members ...string) {
		t.Helper()
		for _, name := range members {
			if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: name, Advertise: name + ":9115", IntervalSeconds: interval.Seconds()})); err != nil {
				t.Fatal(err)
			}
		}
	}
	// r1's heartbeat on the old interval comes 1s after the start; it
	// heartbeats every 5s from then on.
	clock.Advance(time.Second)
	at(40*time.Second, "r1")
	for range 5 {
		clock.Advance(5 * time.Second)
		at(5*time.Second, "r1")
	}
	// 26s after the start, past the settle time of r1 alone: r2 and r3,
	// still on the old interval, have not been heard.
	if got := effective(a); got != nil {
		t.Fatalf("the first member list formed of %v before r2 and r3 were heard", got)
	}
	clock.Advance(4 * time.Second)
	at(40*time.Second, "r2", "r3")
	at(5*time.Second, "r1")
	for range 2 {
		clock.Advance(5 * time.Second)
		at(5*time.Second, "r1", "r2", "r3")
	}
	if got := effective(a); got != nil {
		t.Fatalf("the first member list formed of %v before 40s", got)
	}
	clock.Advance(5 * time.Second)
	at(5*time.Second, "r1", "r2", "r3")
	if got := effective(a); !slices.Equal(got, []string{"r1", "r2", "r3"}) || memberChanges(a) != 0 {
		t.Errorf("40s after the start got the member list %v after %d changes, want [r1 r2 r3] as the first", got, memberChanges(a))
	}
	// An interval said outside allocapi's bounds is brought within them:
	// a bogus one cannot hold the first list back for longer than 2m.
	b := New(nil, Options{Settle: time.Second, HeartbeatInterval: 5 * time.Second, Clock: clock, Logger: testutil.QuietLogger(t)})
	t.Cleanup(b.BeginShutdown)
	if _, err := b.Heartbeat(stamp(allocapi.Heartbeat{Member: "r1", Advertise: "r1:9115", IntervalSeconds: 1e9})); err != nil {
		t.Fatal(err)
	}
	for range 23 {
		clock.Advance(5 * time.Second)
		beat(t, b, "r1")
	}
	if got := effective(b); got != nil {
		t.Errorf("115s after the start of an instance told 1e9s the member list formed: %v", got)
	}
	clock.Advance(5 * time.Second)
	if got := effective(b); !slices.Equal(got, []string{"r1"}) {
		t.Errorf("2m after the start of an instance told 1e9s the member list is %v, want [r1]", got)
	}
}

// A replica that has just started, not told an interval yet, says none in
// its heartbeats, and they do not change how long the first member list
// waits: heard first, it holds the list back neither for the 10s the
// client starts with nor at all, and a replica heard after it whose first
// heartbeat says the old 40s makes the list wait 40s after the first
// heartbeat, fresh's, which says the instance could be found by then, of the
// both of them and the one heard later.
func TestAHeartbeatSayingNoIntervalDoesNotChangeTheFirstWait(t *testing.T) {
	clock := newFakeClock()
	at := func(a *Allocator, interval time.Duration, members ...string) {
		t.Helper()
		for _, name := range members {
			if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: name, Advertise: name + ":9115", IntervalSeconds: interval.Seconds()})); err != nil {
				t.Fatal(err)
			}
		}
	}
	a := New(nil, Options{Settle: time.Second, HeartbeatInterval: 5 * time.Second, Clock: clock, Logger: testutil.QuietLogger(t)})
	t.Cleanup(a.BeginShutdown)
	clock.Advance(time.Second)
	at(a, 0, "fresh")
	clock.Advance(2 * time.Second)
	at(a, 40*time.Second, "old1")
	for range 7 {
		clock.Advance(5 * time.Second)
		at(a, 5*time.Second, "fresh", "old1")
	}
	// 38s after the start, old2 is heard on the old interval.
	at(a, 40*time.Second, "old2")
	if got := effective(a); got != nil {
		t.Fatalf("the first member list formed of %v before 40s", got)
	}
	clock.Advance(2 * time.Second)
	at(a, 5*time.Second, "fresh", "old1", "old2")
	if got := effective(a); got != nil {
		t.Fatalf("the first member list formed of %v 39s after the first heartbeat", got)
	}
	clock.Advance(time.Second)
	if got := effective(a); !slices.Equal(got, []string{"fresh", "old1", "old2"}) || memberChanges(a) != 0 {
		t.Errorf("40s after the first heartbeat got the member list %v after %d changes, want [fresh old1 old2] as the first", got, memberChanges(a))
	}
	// An instance that hears only heartbeats saying none waits its own
	// interval.
	b := New(nil, Options{Settle: time.Second, HeartbeatInterval: 5 * time.Second, Clock: clock, Logger: testutil.QuietLogger(t)})
	t.Cleanup(b.BeginShutdown)
	at(b, 0, "fresh")
	clock.Advance(4999 * time.Millisecond)
	if got := effective(b); got != nil {
		t.Fatalf("1ms before its 5s interval an instance formed the first member list %v", got)
	}
	clock.Advance(time.Millisecond)
	if got := effective(b); !slices.Equal(got, []string{"fresh"}) {
		t.Errorf("at its 5s interval an instance hearing no interval has the member list %v, want [fresh]", got)
	}
}

// A heartbeat's static targets path is kept only when the page can link
// it; any other is dropped and the heartbeat taken all the same, the
// member joining as any other: the path is for the page's links alone, and
// the exporter takes a --web.static-targets-path of any length.
func TestAHeartbeatsStaticTargetsPathIsKeptOnlyWhenLinkable(t *testing.T) {
	a, _ := membershipAllocator(t, 0)
	pathOf := func(member string) string {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.members[member].staticTargetsPath
	}
	for i, path := range []string{"static-targets", "/", "/a/../b", "/a/", "/a?b", "/a#b", "/a%2fb", "/a b", "/" + strings.Repeat("p", 256)} {
		member := "bad" + strconv.Itoa(i)
		if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: member, Advertise: "a:1", StaticTargetsPath: path})); err != nil {
			t.Errorf("a heartbeat saying the static targets path %q was refused: %v", path, err)
		} else if got := pathOf(member); got != "" {
			t.Errorf("the static targets path %q was kept as %q", path, got)
		}
	}
	for i, path := range []string{"/static-targets", "/a/b-c_d.e", "/" + strings.Repeat("p", 255)} {
		member := "good" + strconv.Itoa(i)
		if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: member, Advertise: "a:1", StaticTargetsPath: path})); err != nil || pathOf(member) != path {
			t.Errorf("the static targets path %q: %v, kept as %q", path, err, pathOf(member))
		}
	}
}

// A member's own pages are linked only at an address that is the host of
// the URL alone: a / or an @ in a host:port a heartbeat advertised would
// send the link elsewhere.
func TestAMembersPagesAreLinkedOnlyAtItsOwnHost(t *testing.T) {
	for address, want := range map[string]string{
		"r1:9115":          "http://r1:9115/st/status",
		"[fd00::1]:9115":   "http://[fd00::1]:9115/st/status",
		"evil.example/x:1": "",
		"u@evil.example:1": "",
		"a?b:1":            "",
	} {
		m := &MemberStatus{Address: address, StaticTargetsPath: "/st"}
		if got := exporterStatus(m); got != want {
			t.Errorf("the status page of %s is %q, want %q", address, got, want)
		}
		if got := exporterSeries(m, "t"); (got == "") != (want == "") {
			t.Errorf("the series of %s is %q", address, got)
		}
	}
	if exporterStatus(&MemberStatus{Address: "r1:9115"}) != "" || exporterStatus(nil) != "" {
		t.Error("a member without a path is linked")
	}
}

// A replica whose build lacks a request type of the configuration's
// collectors, as its heartbeats say its types, would refuse every bundle:
// it is kept out of the member list, so its share goes to the others,
// told so in the answer to its heartbeat, and counted. Once its build has
// the type it is a member again. A replica that says no types is taken. The
// status page says who is kept out, and why.
func TestAReplicaLackingARequestTypeIsKeptOut(t *testing.T) {
	a, clock := membershipAllocator(t, time.Second)
	a.mu.Lock()
	a.inputs = inputsOf(
		model.Collector{Name: "web", Request: model.RequestConfig{Type: "http"}},
		model.Collector{Name: "inverter", Request: model.RequestConfig{Type: "solarmanv5"}},
	)
	a.mu.Unlock()
	send := func(member string, types ...string) allocapi.HeartbeatReply {
		t.Helper()
		reply, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: member, Advertise: member + ":9115", RequestTypes: types}))
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	for range 4 {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		send("full", "http", "solarmanv5")
		send("plain", "http")
		send("unsaid")
		send("nohttp", "solarmanv5")
	}
	if got := effective(a); !slices.Equal(got, []string{"full", "unsaid"}) {
		t.Errorf("members %v, want full and unsaid", got)
	}
	if reply := send("plain", "http"); !slices.Equal(reply.MissingRequestTypes, []string{"solarmanv5"}) {
		t.Errorf("the answer says %v missing", reply.MissingRequestTypes)
	}
	if reply := send("nohttp", "solarmanv5"); !slices.Equal(reply.MissingRequestTypes, []string{"http"}) {
		t.Errorf("the answer says %v missing of a build without http", reply.MissingRequestTypes)
	}
	if reply := send("full", "http", "solarmanv5"); reply.MissingRequestTypes != nil {
		t.Errorf("a full build is told %v missing", reply.MissingRequestTypes)
	}
	var metrics strings.Builder
	if err := a.WriteMetrics(&metrics); err != nil || !strings.Contains(metrics.String(), "pue_allocator_members_missing_request_types 2\n") {
		t.Errorf("not counted (%v):\n%s", err, metrics.String())
	}
	rec := httptest.NewRecorder()
	a.serveStatusPage(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, want := range []string{`<p class="notice" id="members-lacking-types">`, `<a href="?member=plain"><strong>plain</strong></a>, whose build lacks <code>solarmanv5</code>`, `whose build lacks <code>http</code>`, `>kept out</span>`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for range 4 {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		send("full", "http", "solarmanv5")
		send("plain", "http", "solarmanv5")
		send("unsaid")
	}
	if got := effective(a); !slices.Equal(got, []string{"full", "plain", "unsaid"}) {
		t.Errorf("members %v once plain has the type", got)
	}
}

// inputsOf are inputs of collectors alone.
func inputsOf(collectors ...model.Collector) *Inputs {
	return &Inputs{Config: &model.Config{Collectors: collectors}, requestTypes: requestTypesOf(collectors)}
}
