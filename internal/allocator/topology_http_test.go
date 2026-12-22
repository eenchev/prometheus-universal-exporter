//go:build !select_request_types || request_type_http

package allocator

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The status page draws this instance, which leads when it runs without
// peers, filled, and a line to each member saying how long ago its last
// heartbeat came: dashed and marked for one overdue, grey for one shutting down. Its
// tooltip begins with the moment, which the page's script writes in the
// browser's time. A member's box leads to its view, its ID escaped as a
// query value, and every name is escaped.
func TestTheStatusPageDrawsTheMembersAroundTheLeader(t *testing.T) {
	clock := newFakeClock()
	a := New(nil, Options{HeartbeatInterval: 4 * time.Second, Clock: clock, Logger: testutil.QuietLogger(t)})
	t.Cleanup(a.BeginShutdown)
	odd := `r<img src=x>`
	beat(t, a, "r1", "r2", odd, "a&b#c")
	clock.Advance(7 * time.Second)
	beat(t, a, "r1", "a&b#c")
	if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: odd, Advertise: "x:1", ShuttingDown: true})); err != nil {
		t.Fatal(err)
	}
	h := a.Handler("")
	s := statusOf(t, h, "")
	page := ask(h, "/", "").Body.String()
	r1, r2 := memberOf(t, s, "r1"), memberOf(t, s, "r2")
	requireIn(t, page, `<section class="card" id="diagram">
<h2>Diagram</h2>`,
		`<g class="node hub master" data-node="hub">`, `>Target Allocator</text>`, `>this instance</text>`,
		`<a href="?member=r1"><g class="node" data-node="member:r1"><title>r1: 0 static targets owned and 0 probe targets routed, and no member holds any weight</title>`, `class="targets">0 static · 0 probe</text>`, `class="share">no weight</text>`,
		`<a href="?member=a%26b%23c">`,
		`<text class="edge-label" data-to="member:r1" x="`, `<title data-at="`+r1.LastHeartbeat+`">`+r1.LastHeartbeat+`, the last heartbeat</title>0s ago</text>`,
		`<text x="8" y="14" class="column-title">This instance</text>`, `class="column-title">Members</text>`, `"></path><path class="edge-flow" d="M`,
		`<path class="edge late"`, `<title data-at="`+r2.LastHeartbeat+`">`+r2.LastHeartbeat+`, the last heartbeat; a heartbeat is overdue</title>7s ago, overdue</text>`,
		`const tip = mark.localName === "title" ? "textContent" : "title";`,
		`<path class="edge stopped"`, `>shutting down, 0s ago</text>`, `<g class="node stopped" data-node="member:`,
		`r&lt;img src=x&gt;`, "<figcaption data-help data-doc=\"https://github.com/eenchev/prometheus-universal-exporter/blob/main/docs/ALLOCATOR.md#status-page\">This instance leads; the boxes under Members are the exporters. Each line gives the time since the last heartbeat. Moving dots mark a line that is well; dashed red needs attention, and the line says why. An exporter's last two lines are its static targets, which it owns, and its probe targets, which service discovery routes to it, and its share of their weight, in red when it is overloaded.</figcaption>")
	if strings.Contains(page, "<img src=x>") {
		t.Error("a member's name is written unescaped")
	}
}

// Among peers the leader is the filled box: on the leader's page this
// instance, on a follower's the peer that leads. The other allocator
// instances are drawn apart from the members, in the allocator's colour,
// and the caption says each instance draws the heartbeats it receives,
// every exporter heartbeating every instance. A peer's line says how
// long ago this instance last checked it.
// A follower draws the exporters too, as it hears them itself, without
// links to their views, which are on the leader's page.
func TestTheDiagramFillsTheLeaderAmongPeers(t *testing.T) {
	leader, follower, _ := leaderAndFollower(t)
	for _, c := range []*peerInstance{leader, follower} {
		beat(t, c.a, "r1")
	}
	leaderPage := ask(leader.a.Handler(""), "/", "").Body.String()
	requireIn(t, leaderPage, `<g class="node hub master" data-node="hub">`, `>this instance, leader</text>`,
		`<g class="node allocator" data-node="peer:`+follower.addr.String()+`"><title>`+follower.addr.String()+`</title>`, `>follower</text>`,
		// A peer's box says what it is, as the hub's does, above its role and address.
		`class="name">Target Allocator</text><text x="18" y="`, `class="sub">follower</text><text x="18" y="`, `class="sub">`+follower.addr.String()+`</text></g>`, `, the last check</title>`,
		"<figcaption data-help data-doc=\"https://github.com/eenchev/prometheus-universal-exporter/blob/main/docs/ALLOCATOR.md#status-page\">The box in the accent leads; purple boxes are the other allocator instances, those under Members the exporters. Each exporter heartbeats every allocator instance; the exporters' lines are the heartbeats this instance receives. Each line gives the time since the last heartbeat or check. Moving dots mark a line that is well; dashed red needs attention, and the line says why. An exporter's last two lines are its static targets, which it owns, and its probe targets, which service discovery routes to it, and its share of their weight, in red when it is overloaded.</figcaption>",
		"Diagram: this instance, leader, 1 peer and 2 members;")
	followerPage := ask(follower.a.Handler(""), "/", "").Body.String()
	requireIn(t, followerPage, `<g class="node hub allocator" data-node="hub">`, `>this instance, follower</text>`,
		`<g class="node allocator master" data-node="peer:`+leader.addr.String()+`"><title>`+leader.addr.String()+`</title>`, `>leader</text>`)
	requireIn(t, followerPage, `aria-label="Diagram: this instance, follower, 1 peer and 2 members; the table below lists the peers, the leader&#39;s page the members."`,
		`, the last check; this instance has the discovered targets from it</title>`, `class="column-title">Members</text>`,
		`<g class="node" data-node="member:r1"><title>r1: `, `, the last heartbeat</title>0s ago</text>`,
		"The box in the accent leads; purple boxes are the other allocator instances, those under Members the exporters. Each exporter heartbeats every allocator instance; the exporters' lines are the heartbeats this instance receives. This instance has the discovered targets from the leader, so both give an exporter the same targets. Each line gives the time since the last heartbeat or check.")
	if strings.Contains(followerPage, `href="?member=`) {
		t.Error("a follower's diagram opens members' views, which it does not serve")
	}
	if strings.Contains(leaderPage, "This instance has the discovered targets") {
		t.Error("the leader's caption says it has its targets from a leader")
	}
	// The follower gives each exporter the targets and the share the
	// leader's page does.
	lt, ft := topologyOf(leader.a.Status()), topologyOf(follower.a.Status())
	if len(lt.Members) != 2 || len(ft.Members) != 2 {
		t.Fatalf("%d members on the leader's diagram, %d on the follower's, want 2", len(lt.Members), len(ft.Members))
	}
	for i, m := range lt.Members {
		if f := ft.Members[i]; f.Name != m.Name || f.Targets != m.Targets || f.Share != m.Share || f.Targets == "" {
			t.Errorf("member %s: %q, %q on the leader, %s: %q, %q on the follower", m.Name, m.Targets, m.Share, f.Name, f.Targets, f.Share)
		}
	}

	// A leader that stops answering: its line says so, and the exporters,
	// which the follower hears itself, stay drawn.
	follower.leaderGone(t, leader.addr)
	leader.failPeer.Store(true)
	follower.round()
	if v := topologyOf(follower.a.Status()); v.Hub.Master || len(v.Members) != 2 || v.Members[0].Edge.Class != "" || v.Peers[0].Edge.Class != "late" {
		t.Errorf("with a leader that failed a check the follower draws %+v", v)
	}
	// Once it is down the follower leads, and its page is the leader's.
	for range DefaultPeerFailureThreshold {
		follower.round()
	}
	if v := topologyOf(follower.a.Status()); !v.Hub.Master || v.Follows || len(v.Members) != 2 || v.Members[0].Member == "" || !v.Peers[0].Down {
		t.Errorf("the follower that came to lead draws %+v", v)
	}
}

// Of more than 50 exporters a follower draws 50 too, and says that the rest
// are on the leader's page, where the members' table is.
func TestAFollowersDiagramSendsTheRestToTheLeader(t *testing.T) {
	_, follower, _ := leaderAndFollower(t)
	for i := range 60 {
		beat(t, follower.a, fmt.Sprintf("exporter-%02d", i))
	}
	s := follower.a.Status()
	if v := topologyOf(s); len(v.Members) != topologyMost || v.MoreMembers != len(s.heard.List)-topologyMost {
		t.Fatalf("%d drawn, %d more", len(v.Members), v.MoreMembers)
	}
	page := ask(follower.a.Handler(""), "/", "").Body.String()
	requireIn(t, page, fmt.Sprintf(">and %d more on the leader's page, ", len(s.heard.List)-topologyMost))
}

// memberOf is the member id of the status s.
func memberOf(t *testing.T, s Status, id string) MemberStatus {
	t.Helper()
	for _, m := range s.Members.List {
		if m.ID == id {
			return m
		}
	}
	t.Fatalf("no member %q", id)
	return MemberStatus{}
}

// The diagram is drawn in a window of a fixed height that scrolls, and
// zooms: its buttons are hidden until the page's script shows them, so a
// page without JavaScript has no dead buttons. The script scales the
// drawing from the size the SVG keeps in data-width and data-height, by
// steps or around the pointer under the wheel, a wheel's lines
// counted in pixels, or Safari's pinch, which its wheel events, if any,
// do not zoom a second time, and keeps the zoom and the scroll over a
// refresh. At first and on Fit the window is scrolled to the
// leader's box, whose middle the SVG gives; Fit zooms to the window, at
// most to 100%. The zoom sits just below the window.
func TestTheDiagramScrollsAndZooms(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, testConfig, staticTargets(3), "")), "r1")
	t.Cleanup(a.BeginShutdown)
	page := ask(a.Handler(""), "/", "").Body.String()
	requireIn(t, page,
		`.topology-window { max-height: 480px; overflow: auto;`,
		// An overloaded member's box and its share line are red.
		".topology .node.over rect { stroke: var(--bad); stroke-width: 2; }", ".topology .node.over text.share { fill: var(--bad); font-weight: 600; }",
		`<div class="topology-zoom" role="group" aria-label="Zoom" hidden><button type="button" data-zoom="out" aria-label="Zoom out"`,
		`<button type="button" data-zoom="fit" title="Fit the whole diagram in the window, at most at 100%, and put the boxes back">Fit</button><span class="muted kbd-hint"><span class="off-mac">Zoom with the mouse wheel, or a trackpad's pinch, over the diagram</span><span class="on-mac">Zoom by scrolling, or pinching, over the diagram</span></span></div>`,
		// The zoom is below the window, and a button's word is not broken in two.
		".topology-zoom { display: flex; flex-wrap: wrap; justify-content: flex-end; align-items: center; gap: 2px; margin: 2px 0 0;", "</svg>\n</div>\n<div class=\"topology-zoom\"", ".topology-zoom button { flex: none; justify-content: center; white-space: nowrap; overflow-wrap: normal;",
		`<div class="topology-window" tabindex="0" role="region" aria-label="The diagram, which scrolls">`,
		`data-width="616" data-height="130" data-focus-x="98" data-focus-y="71">`,
		`<title>r1: 3 static targets owned and 0 probe targets routed, 100% of the weight; its fair share is 100%</title>`, `class="targets">3 static · 0 probe</text>`, `class="share">100% of the weight</text>`,
		"const zoomSteps = [0.5, 0.67, 0.8, 1, 1.25, 1.5, 2];",
		// A box can be dragged, its lines following it, kept over a
		// refresh and put back by Fit; on a touch screen after a hold.
		`data-from="hub" data-to="member:r1" data-x1="`, `<g class="node" data-node="member:r1">`,
		"const HOLD_MS = 400;", `placeMoved(after.querySelector("svg"));`, "moved.clear();",
		`content.addEventListener("touchmove", (event) => { if (grab) event.preventDefault(); }, {passive: false});`,
		`svg.setAttribute("width", Number(svg.getAttribute("data-width")) * zoom);`,
		"box.scrollLeft = at[0] * zoom - x;",
		`const box = !event.shiftKey && event.target.closest(".topology-window");`,
		"}, {passive: false});",
		"arrangeJobs(() => keepDiagram(() => {",
		"const wheelPixels = (event, box) => event.deltaY * [1, 16, box.clientHeight][event.deltaMode];",
		"zoomDiagram(zoom * Math.exp(-wheelPixels(event, box) * 0.002)",
		`content.addEventListener("gesturechange", (event) => {`, "zoomDiagram(pinchFrom * event.scale,",
		"if (pinchFrom) return;",
		`if (step === "fit") {`, "fitDiagram(content.querySelector(\".topology-window\"));\n      moved.clear();\n      placeMoved(content.querySelector(\"figure.topology svg\"));\n      onLeader(content.querySelector(\".topology-window\"));",
		"const fit = Math.min(1, box.clientWidth / Number(svg.getAttribute(\"data-width\")), high / Number(svg.getAttribute(\"data-height\")));",
		"if (!at) return onLeader(after);",
		// On a phone the diagram starts fitted, whole, below 50% if it
		// must, and zooming out stops there; on a larger screen at 100%.
		// The window keeps its first height, so a zoom never resizes it.
		`const phone = matchMedia("(max-width: 640px)");`, "if (phone.matches) fewest = Math.min(zoomSteps[0], fit);",
		"    if (phone.matches) fitDiagram(first);\n    else zoomDiagram(1);\n    holdWindow(first);\n    onLeader(first);",
		`box.style.height = windowHeight + "px";`, "if (windowHeight) holdWindow(after);",
		`zoomSteps.findLast((z) => z < zoom - 0.001) || fewest`)
}
