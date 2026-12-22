package allocator

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// The status page draws this instance, its peers and the members that
// heartbeat to it as a diagram, laid out here (topologyOf) and drawn as SVG
// by the page's template. This instance is in the middle, its peers on the
// left and the members on the right, each joined to it by a line. The
// leader, the instance that asks the discovery sources, is drawn filled in
// the accent colour and says "leader"; so is this instance when it runs
// without --peers. The other allocator instances are purple, the members
// grey. A member heartbeats every instance, so its line says how long ago
// its last heartbeat to this instance came, on a follower's page as on the
// leader's; a peer's line says how long ago this instance last checked it.
// So a follower draws the whole too, from what it hears and holds itself
// (Status.heard), and goes on drawing it while the leader does not answer.
// Its members' boxes open no view, which is on the leader's page alone.
// A line is dashed, and its text says why, for an overdue heartbeat, a
// member silent, gone, shutting down, kept out for the request types its
// build lacks or for running another version, heartbeating from two exporters or refusing its bundle,
// and a peer whose last check failed, down or never checked. Of more than
// topologyMost members, those not well are drawn first (shownMembers). With
// the spread, a member's box has two more lines, the static targets it owns
// and the probe targets routed to it, and its share of their weight, red
// for an overloaded member (memberShare). The members
// table, the peers table and the spread's table say the same in text. Below
// them, a column draws what has gone in the last Options.ShowGone (gone.go),
// at most goneMost of each, grey when it stopped on purpose and red when it
// was lost. No table has those: the diagram's label names them.

// The diagram's sizes, in pixels: a node's box, the hub's, the gaps a line
// spans between the peers and the hub and between the hub and the members,
// and the latter when there are no peers (topologyAlone), a row's height
// and the margin. Three columns fit the page's 860px. A member's line's
// text, such as "shutting down, 59m59s ago", is longer than a peer's, so
// its gap is the wider. topologyMost is the most members drawn, and
// topologyNameMax the most characters of a box's line.
const (
	topologyNodeW = 170
	topologyNodeH = 40
	// topologyPeerH is a peer's box: "Target Allocator", its role and its
	// address.
	topologyPeerH = 54
	// topologyShareH is what a member's two lines of its targets and its
	// share of their weight add to its box when the page has the spread.
	topologyShareH    = 28
	topologyHubW      = 180
	topologyHubH      = 64
	topologyPeerGap   = 134
	topologyMemberGap = 190
	topologyAlone     = 250
	topologyRowH      = 48
	topologyMargin    = 8
	// topologyTitleH is the band above the boxes that names each column.
	topologyTitleH  = 12
	topologyMost    = 50
	topologyNameMax = 22
	// topologyLabelGap is the room between a line's text and the box it
	// leads to.
	topologyLabelGap = 8
)

// topologyView is the diagram: its size, its hub (this instance), and a
// node and a line for each peer and member. MoreMembers are the members
// left out beyond topologyMost, which the table lists, and MoreNotWell how
// many of them are not well.
type topologyView struct {
	Width, Height int
	Hub           topologyNode
	Peers         []topologyNode
	Members       []topologyNode
	// Gone are the boxes of what has gone, under the peers' and the
	// members', and MoreGone the texts for those of it left out.
	Gone     []topologyNode
	MoreGone []topologyText
	// GoneFor is how long those are drawn.
	GoneFor     string
	MoreMembers int
	MoreNotWell int
	// MoreX and MoreY are where the text saying how many more members
	// there are ends.
	MoreX, MoreY int
	// Label is the diagram's text alternative. Follows says this instance
	// follows a leader, whose page has the members' table and views, and
	// from which it has the discovered targets.
	Label   string
	Follows bool
	// HasLeader says a box is the leader's: none is before the instances
	// have checked each other.
	HasLeader bool
	// HasShares says the members' boxes give their shares of the targets.
	HasShares bool
	// FocusX and FocusY are the middle of the leader's box, or of this
	// instance's while none leads, which the page scrolls the diagram's
	// window to at first and on Reset.
	FocusX, FocusY int
	// Titles name the columns, as the pipeline map of OTEL SwissKnife
	// does, in the band at the top.
	Titles []topologyTitle
}

// topologyText is a line of text of the diagram and where it starts.
type topologyText struct {
	X, Y int
	Text string
}

// topologyTitle is a column's name and where it starts.
type topologyTitle struct {
	X    int
	Text string
}

// topologyNode is a box of the diagram and the line that joins it to the
// hub. Name is its first line, cut to topologyNameMax characters, and
// FullName, its tooltip, what it was cut from; the hub's Name is "Target
// Allocator", as a peer's is, and its FullName this instance's whole
// address. Sub is its second line, and Note the third of the hub and of a
// peer, the instance's address cut to fit. Member is the member's ID, whose
// view the box opens, "" for the hub, a peer and every box of an instance
// that does not lead, which serves no view. Allocator marks a peer, an allocator instance drawn apart
// from the members, Master the leader, and Down a peer or member not live,
// or shutting down. Stopped marks one that stopped on purpose, or is
// shutting down, drawn grey.
type topologyNode struct {
	X, Y, W, H     int
	Name, FullName string
	Sub, Note      string
	Member         string
	Allocator      bool
	Master, Down   bool
	Stopped        bool
	// Targets and Share are a member's third and fourth lines, the
	// static and probe targets it holds and its share of their weight
	// (memberShare), "" when the page has no spread; ShareTip is what its
	// tooltip adds to FullName, and Over marks a member that is overloaded.
	Targets, Share, ShareTip string
	Over                     bool
	Edge                     *topologyEdge
	// Key names the node for the page's script, which lets a box be
	// dragged: hub, peer:<address> or member:<id>.
	Key string
}

// topologyEdge is a line from the hub to a node, and its text, put along
// it near the node, where the lines are furthest apart (edgeOf). LX and LY
// are where the text is anchored and Anchor how, start or end, so that it
// ends short of the node's box. Class is "", late,
// down or stopped. At is the
// moment of the last heartbeat or check, RFC 3339 in UTC, "" for a peer
// never checked, and Tip what the tooltip says after it; the page's script
// writes the moment in the browser's time (pagekit.LocalTimesScript).
type topologyEdge struct {
	X1, Y1, X2, Y2 int
	// To is the key of the node the edge leads to (topologyNode.Key); the
	// page's script moves its end when the node is dragged. Width is its
	// stroke, wider for a member that holds more of the weight, as the
	// pipeline map's lines are for more items.
	To        string
	Width     string
	LX, LY    int
	Anchor    string
	Text, Tip string
	At        string
	Class     string
}

// NameY, SubY, TargetsY and ShareY are the baselines of a node's lines,
// and MidX its middle, where they are centred.
func (n topologyNode) NameY() int    { return n.Y + 17 }
func (n topologyNode) SubY() int     { return n.Y + 32 }
func (n topologyNode) TargetsY() int { return n.Y + 47 }
func (n topologyNode) ShareY() int   { return n.Y + 61 }
func (n topologyNode) MidX() int     { return n.X + n.W/2 }

// TextX is where a node's lines start: they are left-aligned in the box.
func (n topologyNode) TextX() int { return n.X + 10 }

// D is the edge as an SVG path: a curve that leaves the hub and reaches the
// node level, as the pipeline map's lines do.
func (e topologyEdge) D() string {
	mid := (e.X1 + e.X2) / 2
	return fmt.Sprintf("M%d,%d C%d,%d %d,%d %d,%d", e.X1, e.Y1, mid, e.Y1, mid, e.Y2, e.X2, e.Y2)
}

// topologyOf lays out the diagram of s, nil when there is neither a peer
// nor a member to draw.
func topologyOf(s Status) *topologyView {
	if s.Partial {
		s.Members, s.Spread = s.heard, s.heardSpread
	}
	var members []MemberStatus
	if s.Members != nil {
		members = s.Members.List
	}
	var peers []PeerStatus
	if s.Peers != nil {
		for _, p := range s.Peers.Instances {
			if !p.Self {
				peers = append(peers, p)
			}
		}
	}
	goneMembers, moreGoneMembers := shownGone(s.gone.Members)
	gonePeers, moreGonePeers := shownGone(s.gone.Peers)
	hasMembers, hasPeers := len(members)+len(goneMembers) > 0, len(peers)+len(gonePeers) > 0
	if !hasMembers && !hasPeers {
		return nil
	}
	v := &topologyView{Follows: s.Partial && s.Peers.Role == "follower"}
	shown := shownMembers(members)
	v.MoreMembers = len(members) - len(shown)
	for _, m := range members {
		if !memberWell(m) {
			v.MoreNotWell++
		}
	}
	for _, m := range shown {
		if !memberWell(m) {
			v.MoreNotWell--
		}
	}
	// What has gone is below the live, and the texts for what is left out
	// below that, where no line runs.
	memberRows := len(shown) + len(goneMembers)
	moreRow := memberRows
	if v.MoreMembers > 0 {
		memberRows++
	}
	if moreGoneMembers != "" {
		memberRows++
	}
	peerRows := len(peers) + len(gonePeers)
	if moreGonePeers != "" {
		peerRows++
	}
	// With the spread, a member's box has two more lines, and the rows are
	// as much higher.
	memberH, rowH := topologyNodeH, topologyRowH
	if s.Spread != nil && s.Members != nil {
		memberH, rowH = topologyNodeH+topologyShareH, topologyRowH+topologyShareH
	}
	// A peer's box has a third line, its address, under its name and role,
	// as the hub's has.
	if hasPeers {
		rowH = max(rowH, topologyPeerH+topologyRowH-topologyNodeH)
	}
	rows := max(memberRows, peerRows, 1)
	inner := max(rows*rowH, topologyHubH+rowH/2)
	v.Height = inner + 2*topologyMargin + topologyTitleH
	top := topologyMargin + topologyTitleH

	hubX, membersX := topologyMargin, topologyMargin+topologyHubW+topologyAlone
	if hasPeers {
		hubX = topologyMargin + topologyNodeW + topologyPeerGap
		membersX = hubX + topologyHubW + topologyMemberGap
	}
	v.Width = membersX + topologyNodeW + topologyMargin
	if !hasMembers {
		v.Width = hubX + topologyHubW + topologyMargin
	}
	hubY := top + (inner-topologyHubH)/2
	v.Hub = topologyNode{X: hubX, Y: hubY, W: topologyHubW, H: topologyHubH, Name: "Target Allocator", FullName: s.Instance.Address, Key: "hub"}
	v.Hub.Sub, v.Hub.Master = hubRole(s.Peers)
	v.Hub.Note = cutName(s.Instance.Address)
	hubMidY := hubY + topologyHubH/2

	// rowY is the top of a box h high in row i of a column of n rows, the
	// column centred beside the hub.
	rowY := func(i, n, h int) int {
		first := top + (inner-n*rowH)/2
		return first + i*rowH + (rowH-h)/2
	}
	for i, p := range peers {
		n := peerNode(p, v.Follows)
		n.Y = rowY(i, peerRows, topologyPeerH)
		n.join(hubX, hubMidY, n.X+n.W)
		v.Peers = append(v.Peers, n)
	}
	for i, m := range shown {
		n := memberNode(m, s, memberH)
		n.X, n.Y = membersX, rowY(i, memberRows, memberH)
		n.join(hubX+topologyHubW, hubMidY, membersX)
		v.Members = append(v.Members, n)
	}
	if v.MoreMembers > 0 {
		// The text, longer than a box is wide, ends at the diagram's right
		// edge, below the last member's box, where no line runs.
		v.MoreX, v.MoreY = v.Width-topologyMargin, rowY(moreRow, memberRows, memberH)+memberH/2+4
	}
	v.drawGone(gonePeers, moreGonePeers, true, func(i, h int) int { return rowY(len(peers)+i, peerRows, h) }, topologyMargin, hubX, hubMidY, s.now)
	// The members' text for those left out is the column's last row.
	v.drawGone(goneMembers, moreGoneMembers, false, func(i, h int) int {
		if i == len(goneMembers) {
			return rowY(memberRows-1, memberRows, h)
		}
		return rowY(len(shown)+i, memberRows, h)
	}, membersX, hubX+topologyHubW, hubMidY, s.now)
	v.GoneFor = pagekit.Duration(s.showGone)
	v.Titles = topologyTitles(hubX, membersX, hasPeers, hasMembers)
	v.Label = topologyLabel(s, len(peers), len(members))
	v.HasShares = memberH > topologyNodeH && len(v.Members) > 0
	v.HasLeader = v.Hub.Master
	v.FocusX, v.FocusY = v.Hub.MidX(), v.Hub.Y+v.Hub.H/2
	for _, p := range v.Peers {
		if p.Master && !v.HasLeader {
			v.HasLeader = true
			v.FocusX, v.FocusY = p.MidX(), p.Y+p.H/2
		}
	}
	return v
}

// drawGone adds a column's gone boxes at x, joined to the hub's (hubX, hubY),
// and more, the text for those left out, in the row after them. rowY is the
// top of a box h high in the i-th of those rows.
func (v *topologyView) drawGone(gone []goneInstance, more string, peer bool, rowY func(i, h int) int, x, hubX, hubY int, now time.Time) {
	side, h := x, topologyNodeH
	if peer {
		side, h = x+topologyNodeW, topologyPeerH
	}
	for i, g := range gone {
		n := goneNode(g, peer)
		n.X, n.Y, n.W, n.H = x, rowY(i, h), topologyNodeW, h
		n.Edge = &topologyEdge{Width: "2", At: g.Heard.UTC().Format(time.RFC3339)}
		n.Edge.Text, n.Edge.Tip, n.Edge.Class = goneEdgeText(g, peer, now)
		n.join(hubX, hubY, side)
		v.Gone = append(v.Gone, n)
	}
	if more != "" {
		v.MoreGone = append(v.MoreGone, topologyText{X: x, Y: rowY(len(gone), 0) + 4, Text: more})
	}
}

// peerNode is the box of the peer p, and its line, without their
// heights in the diagram. follows says this instance follows a leader.
func peerNode(p PeerStatus, follows bool) topologyNode {
	n := topologyNode{X: topologyMargin, W: topologyNodeW, H: topologyPeerH, Allocator: true, Master: p.Leader, Down: !p.Live && !p.stopped, Stopped: p.stopped}
	n.Name, n.FullName, n.Note = "Target Allocator", p.Address, cutName(p.Address)
	n.Key = "peer:" + p.Address
	n.Sub = "follower"
	if p.Leader {
		n.Sub = "leader"
	}
	if p.stopped {
		n.Sub = "stopped"
	} else if !p.Live {
		n.Sub += ", down"
	}
	n.Edge = &topologyEdge{Width: "2", At: p.LastCheck}
	n.Edge.Text, n.Edge.Tip, n.Edge.Class = peerEdgeText(p)
	if p.Leader && follows {
		n.Edge.Tip += "; this instance has the discovered targets from it"
	}
	return n
}

// memberNode is the box, h high, of the member m of s, and its line, without
// their places.
func memberNode(m MemberStatus, s Status, h int) topologyNode {
	n := topologyNode{W: topologyNodeW, H: h, Down: !m.Live && !m.ShuttingDown, Stopped: m.ShuttingDown}
	n.Name, n.FullName, n.Sub = cutName(m.ID), m.ID, cutName(m.Address)
	if !s.Partial {
		n.Member = m.ID
	}
	n.Key = "member:" + m.ID
	if h > topologyNodeH {
		n.Targets, n.Share, n.ShareTip, n.Over = memberShare(s.Spread, m.ID)
	}
	n.Edge = &topologyEdge{Width: edgeWidth(s.Spread, m.ID), At: m.LastHeartbeat}
	n.Edge.Text, n.Edge.Tip, n.Edge.Class = memberEdgeText(m)
	return n
}

// join places n's line, from the hub's (x, y) to its side at x2 (edgeOf).
func (n *topologyNode) join(x, y, x2 int) {
	at := edgeOf(x, y, x2, n.Y+n.H/2)
	e := n.Edge
	e.X1, e.Y1, e.X2, e.Y2, e.LX, e.LY, e.Anchor, e.To = at.X1, at.Y1, at.X2, at.Y2, at.LX, at.LY, at.Anchor, n.Key
}

// topologyTitles name the columns there are: the peers' at the margin, this
// instance's at hubX and the members' at membersX.
func topologyTitles(hubX, membersX int, peers, members bool) []topologyTitle {
	var out []topologyTitle
	if peers {
		out = append(out, topologyTitle{X: topologyMargin, Text: "Peers"})
	}
	out = append(out, topologyTitle{X: hubX, Text: "This instance"})
	if members {
		out = append(out, topologyTitle{X: membersX, Text: "Members"})
	}
	return out
}

// memberShare is a member's third and fourth lines: the static targets it
// owns and the probe targets routed to it, told apart, and its share of
// their weight, the weight that LoadRatio weighs against the fair share;
// what its tooltip says of them, its fair share and the targets it keeps
// draining; and whether it is overloaded. A member the spread does not name
// holds none.
func memberShare(sp *SpreadStatus, id string) (targets, share, tip string, over bool) {
	var m SpreadMember
	for _, x := range sp.Members {
		if x.Member == id {
			m = x
			break
		}
	}
	targets = count(m.Static) + " static · " + count(m.Probe) + " probe"
	tip = count(m.Static) + " static target" + model.Plural(int(m.Static)) + " owned and " + count(m.Probe) + " probe target" + model.Plural(int(m.Probe)) + " routed, "
	if placed := sp.TotalWeight.Static + sp.TotalWeight.Probe; placed > 0 {
		share = percent(m.Weight.Static+m.Weight.Probe, placed) + " of the weight"
		tip += share + "; its fair share is " + percent(m.FairShare, placed)
	} else {
		share = "no weight"
		tip += "and no member holds any weight"
	}
	if m.Draining > 0 {
		tip += "; it also keeps " + count(m.Draining) + " draining"
	}
	if m.Overloaded {
		share += ", over"
		tip += "; overloaded, above " + weight(sp.BalanceFactor) + " times its fair share"
	}
	return targets, share, tip, m.Overloaded
}

// edgeWidth is a member's line's stroke: 2 for none of the weight, up to 6
// for all of it, as the pipeline map draws a line wider for more items.
func edgeWidth(sp *SpreadStatus, id string) string {
	if sp == nil {
		return "2"
	}
	placed := sp.TotalWeight.Static + sp.TotalWeight.Probe
	if placed <= 0 {
		return "2"
	}
	for _, m := range sp.Members {
		if m.Member == id {
			return strconv.FormatFloat(2+4*(m.Weight.Static+m.Weight.Probe)/placed, 'f', 1, 64)
		}
	}
	return "2"
}

// percent is part of whole as a whole percentage, "<1%" for a part above
// none that rounds to none.
func percent(part, whole float64) string {
	p := math.Round(part / whole * 100)
	if p == 0 && part > 0 {
		return "<1%"
	}
	return strconv.FormatFloat(p, 'f', 0, 64) + "%"
}

// hubRole is this instance's second line, and whether it leads: alone,
// without --peers, it does.
func hubRole(p *PeersStatus) (string, bool) {
	switch {
	case p == nil:
		return "this instance", true
	case p.Role == "leader":
		return "this instance, leader", true
	case p.Role == "follower":
		return "this instance, follower", false
	default:
		return "this instance, no leader", false
	}
}

// edgeOf is the line from the hub's (x1, y1) to a node's (x2, y2). Its
// text ends topologyLabelGap short of the node and runs back along the
// line towards the hub: above a line that rises towards the node, below
// one that falls, so the line, which nears the hub's height as the text
// goes, does not cross it.
func edgeOf(x1, y1, x2, y2 int) *topologyEdge {
	e := &topologyEdge{X1: x1, Y1: y1, X2: x2, Y2: y2, LX: x2 - topologyLabelGap, Anchor: "end"}
	if x2 < x1 {
		e.LX, e.Anchor = x2+topologyLabelGap, "start"
	}
	at := y1 + (y2-y1)*(e.LX-x1)/(x2-x1)
	if y2 > y1 {
		e.LY = at + 13
	} else {
		e.LY = at - 5
	}
	return e
}

// memberEdgeText is a member's line's text, what its tooltip says after
// the moment of the last heartbeat, and its class. Each text says how long
// ago the last heartbeat came.
func memberEdgeText(m MemberStatus) (text, tip, class string) {
	ago := age(m.LastHeartbeatAgeSeconds) + " ago"
	tip = ", the last heartbeat"
	switch {
	case m.ShuttingDown:
		return "shutting down, " + ago, tip + "; the member said it is shutting down", "stopped"
	case !m.Live && m.InList:
		return "silent, " + ago, tip + "; the member is silent and leaves the member list", "down"
	case !m.Live:
		return "gone, " + ago, tip + "; the member has gone", "down"
	case m.Late:
		return ago + ", overdue", tip + "; a heartbeat is overdue", "late"
	case m.OtherVersion || len(m.MissingRequestTypes) > 0:
		text = ago + ", kept out"
		if m.OtherVersion {
			text = ago + ", other version"
			if m.Version == "" {
				tip += "; it says no version, and --members.same-version takes only the allocator's"
			} else {
				tip += "; it runs " + m.Version + ", not the allocator's version (--members.same-version)"
			}
		}
		if len(m.MissingRequestTypes) > 0 {
			tip += "; its build lacks " + strings.Join(m.MissingRequestTypes, ", ")
		}
		return text, tip + ", so it is kept out of the member list", "down"
	case m.SameName:
		return ago + ", two exporters", tip + "; two exporters heartbeat under this member name, and each scrapes its share", "late"
	case m.Refused != "":
		return ago + ", bundle refused", tip + "; it refused its last bundle and keeps the one before", "late"
	}
	return ago, tip, ""
}

// memberWell says a member's line is drawn plain, neither late nor down.
func memberWell(m MemberStatus) bool {
	_, _, class := memberEdgeText(m)
	return class == ""
}

// shownMembers are the members the diagram draws, in their order: all of
// them up to topologyMost, and of more, those not well first, so that the
// members left out, which only the table lists, are well while at most
// topologyMost are not.
func shownMembers(members []MemberStatus) []MemberStatus {
	if len(members) <= topologyMost {
		return members
	}
	keep := make([]bool, len(members))
	n := 0
	for _, well := range []bool{false, true} {
		for i, m := range members {
			if n < topologyMost && !keep[i] && memberWell(m) == well {
				keep[i] = true
				n++
			}
		}
	}
	shown := make([]MemberStatus, 0, topologyMost)
	for i, m := range members {
		if keep[i] {
			shown = append(shown, m)
		}
	}
	return shown
}

// peerEdgeText is a peer's line's text, what its tooltip says after the
// moment of the last check, and its class: late for a live peer whose last
// check failed, down for one not live or never checked.
func peerEdgeText(p PeerStatus) (text, tip, class string) {
	if p.LastCheck == "" {
		return "never checked", "this instance has not checked it yet", "down"
	}
	ago := age(p.LastCheckAgeSeconds) + " ago"
	tip = ", the last check"
	failed := "; " + strconv.Itoa(p.Failures) + " failed check" + model.Plural(p.Failures) + " in a row"
	switch {
	case p.stopped:
		return longAge(time.Duration(p.stoppedAge*float64(time.Second))) + " ago", tip + "; its last answer, as long ago as the line says, was that it is shutting down", "stopped"
	case !p.Live:
		return "down, " + ago, tip + failed, "down"
	case p.Failures > 0:
		// A check is made whatever its outcome: one that failed is no
		// answer, though the peer stays live until it fails
		// FailureThreshold in a row.
		return ago + ", failed", tip + failed, "late"
	}
	return ago, tip, ""
}

// cutName is name cut to topologyNameMax characters, with an ellipsis.
func cutName(name string) string {
	r := []rune(name)
	if len(r) <= topologyNameMax {
		return name
	}
	return string(r[:topologyNameMax-1]) + "…"
}

// topologyLabel is the diagram's text alternative.
func topologyLabel(s Status, peers, members int) string {
	role, _ := hubRole(s.Peers)
	label := "Diagram: " + role
	if peers > 0 {
		label += ", " + strconv.Itoa(peers) + " peer" + model.Plural(peers)
	}
	if s.Members != nil {
		label += " and " + strconv.Itoa(members) + " member" + model.Plural(members)
	}
	var went []string
	for _, column := range []struct {
		gone []goneInstance
		peer bool
	}{{s.gone.Peers, true}, {s.gone.Members, false}} {
		shown, more := shownGone(column.gone)
		for _, g := range shown {
			went = append(went, g.name(column.peer)+" "+g.how())
		}
		if more != "" {
			went = append(went, more)
		}
	}
	if len(went) > 0 {
		label += "; went in the last " + pagekit.Duration(s.showGone) + ": " + strings.Join(went, ", ")
	}
	if s.Partial {
		return label + "; the table below lists the peers, the leader's page the members."
	}
	return label + "; the tables below list the same."
}
