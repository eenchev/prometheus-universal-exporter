package allocator

import (
	"cmp"
	"net/netip"
	"slices"
	"strconv"
	"time"
)

// The status page's diagram goes on drawing an exporter or an allocator
// instance for Options.ShowGone after this instance let go of it, so that
// someone who comes to look at a gap sees what was there. What has gone is
// for the diagram alone: it is no member and no peer, and it counts in no
// list, share, choice of a leader or metric, nor is it in the status as JSON.
// Each instance remembers what it saw go itself, and nothing across a
// restart.

// DefaultShowGone is how long the diagram draws what has gone by default, and
// MaxShowGone the longest it can be told to.
const (
	DefaultShowGone = time.Hour
	MaxShowGone     = 24 * time.Hour
)

// goneKept bounds the exporters, and the allocator instances, remembered as
// gone, the first gone being forgotten first: a heartbeat may name any
// member, and a rollout renames them all.
const goneKept = 1000

// goneInstance is an exporter or an allocator instance that has gone. ID is
// the member's, or the allocator instance's process's. Heard is when it was
// last heard from, and At when this instance let go of it, from which
// Options.ShowGone runs. Stopped says that it stopped on purpose, drawn grey:
// it said that it was shutting down or, Left, an allocator instance left the
// addresses of --peers while it still answered, as a pod does that is deleted
// before the next check hears it shutting down. Any other is lost, as after a
// crash, and drawn red.
type goneInstance struct {
	ID, Address   string
	Stopped, Left bool
	Heard, At     time.Time
}

// how is the word for how g went.
func (g goneInstance) how() string {
	if g.Stopped {
		return "stopped"
	}
	return "gone"
}

// name is what the diagram's text alternative calls g.
func (g goneInstance) name(peer bool) string {
	if peer {
		return g.Address
	}
	return g.ID
}

// goneStatus is what the diagram draws as gone (Status.gone), those lost
// first and then the last to go first.
type goneStatus struct {
	Members, Peers []goneInstance
}

// noteGone remembers g under key for keep, and forgets those older.
func noteGone[K comparable](gone map[K]goneInstance, key K, g goneInstance, keep time.Duration) {
	if keep <= 0 {
		return
	}
	for k, old := range gone {
		if g.At.Sub(old.At) >= keep {
			delete(gone, k)
		}
	}
	delete(gone, key)
	if len(gone) >= goneKept {
		var first K
		var at time.Time
		for k, old := range gone {
			if at.IsZero() || old.At.Before(at) {
				first, at = k, old.At
			}
		}
		delete(gone, first)
	}
	gone[key] = g
}

// forgetMember drops the member name, and remembers it as gone. Called under
// a.mu.
func (a *Allocator) forgetMember(name string, m *member, now time.Time) {
	g := goneInstance{ID: name, Address: m.advertise, Stopped: m.shuttingDown, Heard: m.lastSeen, At: now}
	noteGone(a.goneMembers, name, g, a.showGone)
	delete(a.members, name)
	delete(a.refusals, name)
}

// noteGonePeers remembers the peers of p.known that known, the next round's,
// no longer has, and forgets those that are back. A peer that never answered
// was only an address, and one at two addresses is remembered once. Called under p.mu.
func (p *peers) noteGonePeers(known map[netip.AddrPort]*peerState, now time.Time) {
	for addr := range known {
		delete(p.gone, addr)
	}
	for addr, st := range p.known {
		if known[addr] != nil || st.self || st.sameAs.IsValid() || st.answered.IsZero() {
			continue
		}
		g := goneInstance{ID: st.answer.ID, Address: addr.String(), Stopped: st.shutting || st.fails == 0, Left: !st.shutting, Heard: st.answered, At: now}
		noteGone(p.gone, addr, g, p.a.showGone)
	}
}

// goneLocked is what has gone in the last Options.ShowGone. One that came back under
// another name is not among it: a live member at the address of a gone one,
// or an allocator instance whose process answers at another address. Called
// under a.mu.
func (a *Allocator) goneLocked(now time.Time) goneStatus {
	var out goneStatus
	at := map[string]bool{}
	for _, m := range a.members {
		if a.live(m, now) {
			at[m.advertise] = true
		}
	}
	out.Members = goneList(a.goneMembers, now, a.showGone, func(g goneInstance) bool { return at[g.Address] })
	if p := a.peers; p != nil {
		p.mu.Lock()
		defer p.mu.Unlock()
		ids := map[string]bool{a.id: true}
		for _, st := range p.known {
			if st.live {
				ids[st.answer.ID] = true
			}
		}
		out.Peers = goneList(p.gone, now, a.showGone, func(g goneInstance) bool { return ids[g.ID] })
	}
	return out
}

// goneList are those of gone to draw, without those that are back.
func goneList[K comparable](gone map[K]goneInstance, now time.Time, keep time.Duration, back func(goneInstance) bool) []goneInstance {
	var out []goneInstance
	for _, g := range gone {
		if now.Sub(g.At) < keep && !back(g) {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(x, y goneInstance) int {
		return cmp.Or(cmp.Compare(x.how(), y.how()), y.At.Compare(x.At), cmp.Compare(x.ID, y.ID), cmp.Compare(x.Address, y.Address))
	})
	return out
}

// goneMost is the most gone boxes a column of the diagram draws: a rollout
// leaves as many behind as it starts.
const goneMost = 5

// shownGone are the gone that a column draws, and the text for the rest, ""
// for none.
func shownGone(gone []goneInstance) (shown []goneInstance, more string) {
	if len(gone) <= goneMost {
		return gone, ""
	}
	lost := 0
	for _, g := range gone[goneMost:] {
		if !g.Stopped {
			lost++
		}
	}
	more = "and " + strconv.Itoa(len(gone)-goneMost) + " more stopped"
	if lost > 0 {
		more = "and " + strconv.Itoa(len(gone)-goneMost) + " more, " + strconv.Itoa(lost) + " gone"
	}
	return gone[:goneMost], more
}

// goneNode is the box of g, without its place and its line. A lost one is
// drawn red, as what is not live is, and a stopped one grey.
func goneNode(g goneInstance, peer bool) topologyNode {
	n := topologyNode{Name: cutName(g.ID), FullName: g.ID, Sub: cutName(g.Address), Key: "member:" + g.ID}
	if peer {
		n = topologyNode{Name: "Target Allocator", FullName: g.Address, Sub: g.how(), Note: cutName(g.Address), Key: "peer:" + g.Address, Allocator: true}
	}
	n.Stopped, n.Down = g.Stopped, !g.Stopped
	return n
}

// goneEdgeText is a gone box's line's text, what its tooltip says after the
// moment it was last heard from, and its class. A stopped peer's box says how
// it went, for which its line has no room.
func goneEdgeText(g goneInstance, peer bool, now time.Time) (text, tip, class string) {
	ago := longAge(now.Sub(g.Heard)) + " ago"
	text, tip, class = g.how()+", "+ago, ", the last heartbeat", "stopped"
	if peer {
		tip = ", the last answer"
		if g.Stopped {
			text = ago
		}
	}
	switch {
	case !g.Stopped:
		class = "down"
		tip += "; it stopped answering without saying that it was shutting down, as after a crash"
	case g.Left:
		tip += "; it left the addresses of --peers while it still answered"
	default:
		tip += "; it said that it was shutting down"
	}
	return text, tip, class
}

// longAge is age, in whole minutes from an hour on.
func longAge(d time.Duration) string {
	if d >= time.Hour {
		d = d.Truncate(time.Minute)
	}
	return age(d.Seconds())
}
