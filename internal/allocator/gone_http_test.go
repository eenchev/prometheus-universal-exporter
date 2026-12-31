//go:build !select_request_types || request_type_http

package allocator

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// goneAllocator is an allocator that draws the gone for 10 minutes. Its member
// TTL is 12s.
func goneAllocator(t *testing.T) (*Allocator, *fakeClock) {
	t.Helper()
	clock := newFakeClock()
	a := New(nil, Options{HeartbeatInterval: 4 * time.Second, Clock: clock, Logger: testutil.QuietLogger(t)})
	setShowGone(a, 10*time.Minute)
	t.Cleanup(a.BeginShutdown)
	return a, clock
}

// goneBoxes are the boxes of what has gone, each its key, its class and its
// line's text, and nil without a diagram.
func goneBoxes(a *Allocator) []string {
	v := topologyOf(a.Status())
	if v == nil {
		return nil
	}
	var out []string
	for _, n := range v.Gone {
		out = append(out, n.Key+" "+n.Edge.Class+" "+n.Edge.Text)
	}
	return out
}

func wantGone(t *testing.T, what string, a *Allocator, want ...string) {
	t.Helper()
	if got := goneBoxes(a); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%s: drawn as gone %q, want %q", what, got, want)
	}
}

// An exporter that stopped is drawn grey and one that stopped answering red,
// each with when it was last heard from, without a heartbeat to bring it
// about, until web.ui.show_gone is over. They are no members: the status, its
// JSON and the metrics have none of them.
func TestTheDiagramDrawsExportersThatWent(t *testing.T) {
	a, clock := goneAllocator(t)
	beat(t, a, "r1", "r2")
	clock.Advance(4 * time.Second)
	shutDown(t, a, "r1")
	if v := topologyOf(a.Status()); !v.Members[0].Stopped || v.Members[0].Down || v.Members[0].Edge.Class != "stopped" {
		t.Errorf("a member shutting down is drawn %+v", v.Members[0])
	}
	clock.Advance(time.Minute)
	wantGone(t, "after a minute", a, "member:r2 down gone, 1m4s ago", "member:r1 stopped stopped, 1m ago")
	s := a.Status()
	if len(s.Members.List) != 0 || s.Members.Live != 0 {
		t.Errorf("the gone are members still: %+v", s.Members)
	}
	h := a.Handler("")
	if body, err := json.Marshal(s); err != nil || strings.Contains(string(body), `"r1"`) {
		t.Errorf("the status as JSON names the gone (%v): %s", err, body)
	}
	if metrics := ask(h, "/metrics", "").Body.String(); strings.Contains(metrics, `"r1"`) || strings.Contains(metrics, `"r2"`) {
		t.Errorf("the metrics name the gone:\n%s", metrics)
	}
	requireIn(t, ask(h, "/", "").Body.String(), `<g class="node down" data-node="member:r2">`, `<g class="node stopped" data-node="member:r1">`,
		"went in the last 10m: r2 gone, r1 stopped;", "What went in the last 10m stays drawn:")
	clock.Advance(10 * time.Minute)
	wantGone(t, "after 11 minutes", a)
}

// An exporter that comes back, under its name or under another at its
// address, takes the place of its old box.
func TestAnExporterThatComesBackIsNoLongerGone(t *testing.T) {
	a, clock := goneAllocator(t)
	beat(t, a, "r1", "r2")
	clock.Advance(time.Minute)
	if got := goneBoxes(a); len(got) != 2 {
		t.Fatalf("drawn as gone %q, want both", got)
	}
	beat(t, a, "r1")
	if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: "renamed", Advertise: advertiseOf("r2")})); err != nil {
		t.Fatal(err)
	}
	wantGone(t, "with both back", a)
}

// Without web.ui.show_gone nothing that went is drawn or remembered.
func TestNothingGoneIsDrawnWhenOff(t *testing.T) {
	a, clock := goneAllocator(t)
	setShowGone(a, 0)
	beat(t, a, "r1")
	clock.Advance(time.Minute)
	wantGone(t, "off", a)
	if len(a.goneMembers) != 0 {
		t.Errorf("remembered %v", a.goneMembers)
	}
}

// Of a rollout's old replicas a column draws 5, those lost first, and says how
// many more there are; every box and text is inside the diagram, and the gone
// are below the live.
func TestARolloutLeavesAFewBoxes(t *testing.T) {
	a, clock := goneAllocator(t)
	beat(t, a, "lost")
	for i := range 20 {
		name := fmt.Sprintf("old-%02d", i)
		beat(t, a, name)
		shutDown(t, a, name)
	}
	clock.Advance(time.Minute)
	beat(t, a, "new-1", "new-2")
	v := topologyOf(a.Status())
	if len(v.Gone) != goneMost || v.Gone[0].Key != "member:lost" || len(v.MoreGone) != 1 || v.MoreGone[0].Text != "and 16 more stopped" {
		t.Fatalf("%d drawn, the first %s, and %+v", len(v.Gone), v.Gone[0].Key, v.MoreGone)
	}
	last := v.Members[1]
	for _, n := range v.Gone {
		if n.Y < last.Y+last.H || n.Y+n.H > v.Height || n.X+n.W > v.Width {
			t.Errorf("%s is at %d,%d, below %d in %dx%d", n.Key, n.X, n.Y, last.Y+last.H, v.Width, v.Height)
		}
		last = n
	}
	if y := v.MoreGone[0].Y; y < last.Y+last.H || y > v.Height {
		t.Errorf("the text for the rest is at %d, the last box ends at %d of %d", y, last.Y+last.H, v.Height)
	}
}

// What is remembered as gone is bounded, the first to go forgotten first.
func TestTheGoneRememberedAreBounded(t *testing.T) {
	gone := map[int]goneInstance{}
	start := time.Unix(1000, 0)
	for i := range goneKept + 5 {
		noteGone(gone, i, goneInstance{At: start.Add(time.Duration(i) * time.Millisecond)}, time.Hour)
	}
	if _, kept := gone[4]; len(gone) != goneKept || kept {
		t.Errorf("%d kept, the fifth among them: %v", len(gone), kept)
	}
}

// An allocator instance that leaves the addresses of --peers is drawn for a
// while: grey when it said that it was shutting down or still answered, red
// when its checks failed. One that never answered is not drawn, nor one whose
// process answers at another address, nor this instance's own old address, and
// one that is back is a peer again.
func TestTheDiagramDrawsAllocatorInstancesThatWent(t *testing.T) {
	a, clock := goneAllocator(t)
	a.UsePeers(PeerOptions{Peers: []string{"allocators:9116"}})
	addr := func(i int) netip.AddrPort { return netip.MustParseAddrPort(fmt.Sprintf("10.0.0.%d:9116", i)) }
	now := clock.Now()
	p := a.peers
	p.known = map[netip.AddrPort]*peerState{
		addr(1): {self: true},
		addr(2): {live: true, answered: now, answer: peerAnswer{ID: "two"}},
		addr(3): {fails: 3, answered: now, shutting: true, answer: peerAnswer{ID: "three"}},
		addr(4): {fails: 3, answered: now, answer: peerAnswer{ID: "four"}},
		addr(5): {fails: 9},
		addr(6): {live: true, answered: now, answer: peerAnswer{ID: "six"}},
	}
	next := map[netip.AddrPort]*peerState{addr(16): {live: true, answered: now, answer: peerAnswer{ID: "six"}}}
	p.noteGonePeers(next, now)
	p.known = next
	clock.Advance(5 * time.Second)
	wantGone(t, "after a round", a, "peer:10.0.0.4:9116 down gone, 5s ago", "peer:10.0.0.3:9116 stopped 5s ago", "peer:10.0.0.2:9116 stopped 5s ago")
	if n := len(a.Status().Peers.Instances); n != 2 {
		t.Errorf("%d instances among the peers, want this one and the one live", n)
	}
	p.noteGonePeers(map[netip.AddrPort]*peerState{addr(4): {}}, clock.Now())
	if _, still := p.gone[addr(4)]; still {
		t.Error("an address that is back is still gone")
	}
}

// A peer that said it is shutting down is grey while --peers still gives its
// address, and one that is down red.
func TestAPeerShuttingDownIsGrey(t *testing.T) {
	v := topologyOf(Status{Peers: &PeersStatus{Role: "leader", Instances: []PeerStatus{
		{Address: "a:1", LastCheck: "x", Failures: 3, stopped: true, stoppedAge: 7},
		{Address: "b:1", LastCheck: "x", Failures: 3}}}})
	if n := v.Peers[0]; n.Down || !n.Stopped || n.Sub != "stopped" || n.Edge.Class != "stopped" || n.Edge.Text != "7s ago" {
		t.Errorf("the one shutting down is drawn %+v, its line %+v", n, n.Edge)
	}
	if n := v.Peers[1]; !n.Down || n.Stopped || n.Edge.Class != "down" {
		t.Errorf("the one down is drawn %+v", n)
	}
}

// setShowGone has a draw what has gone for keep, as web.ui.show_gone says it.
func setShowGone(a *Allocator, keep time.Duration) {
	d := model.Duration(keep)
	a.ui.Store(&model.UIConfig{ShowGone: &d})
}
