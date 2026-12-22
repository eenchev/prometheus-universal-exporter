package allocator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// The instances elect their leader by majority, so there are never two.
//
// An instance leads while it holds the votes of a majority of the instances
// (quorumOf), its own included. An instance votes for one instance at a time,
// and its vote holds for a while (voteHold) in which it votes for no other.
// The leader asks for the votes anew every round. It counts each only for the
// lease (voteLease), which is shorter than what the voter holds it for, and
// runs from before the request was sent. So a leader that is cut off stops
// leading by its own clock before any of its voters may vote for another
// instance. Two majorities share an instance, whose one vote goes to one of
// them. So of two halves of an even number of instances, neither leads.
//
// Votes are kept in memory. A process that has just started may have voted
// before a restart, so it votes only once such a vote has run out
// (startElection). The exception is the instance that says it holds that
// vote: the process before voted for no other.
//
// What it does not cover: the number of instances is what --peers.count says,
// and a pod's identity is its address. When Kubernetes replaces pods on nodes
// it cannot reach, which may run on, there are more instances than that, and
// those cut off may be a majority too (docs/ALLOCATOR.md).

// election is an instance's part in the elections. peers.mu guards it.
type election struct {
	// quorum is how many instances a leader needs, as of the last round.
	// electable says at least as many were live in it.
	quorum    int
	electable bool
	// ballot is this instance's vote, and votesFrom when it first votes.
	ballot    ballot
	votesFrom time.Time
	// votes are those this instance holds, by the voter's address, each
	// with the time until which it counts here. sequence numbers this
	// instance's requests for them.
	votes    map[netip.AddrPort]time.Time
	sequence uint64
	// leaseUntil is until when the votes make a majority, and leaseTimer
	// ends the leading then (watchLease).
	leaseUntil time.Time
	leaseTimer Timer
	// lacking says the last round found fewer instances live than a leader
	// needs, and none leading. Only the round touches it.
	lacking bool
}

// ballot is an instance's vote: for the instance id until a time.
type ballot struct {
	id string
	// sequence is that of the last request of id heeded, so a request that
	// arrives after a later one is known for late.
	sequence uint64
	until    time.Time
}

// maxVoteHold bounds what a request asks a vote to hold for: a little over
// voteHold of the longest timings.
const maxVoteHold = time.Hour

// noLeaderYet is how far off the first member list is put while no leader
// has been elected (firstSettle).
const noLeaderYet = 24 * time.Hour

// voteLease is how long a vote counts for the instance that asked for it: as
// long as the failure threshold's rounds take, each up to a check interval
// and a check timeout, and a lookup that hangs. A leader so outlasts as many
// failed rounds as an instance may fail checks.
func (o PeerOptions) voteLease() time.Duration {
	if o.lease > 0 {
		return o.lease
	}
	return time.Duration(o.FailureThreshold)*(o.CheckInterval+o.CheckTimeout) + o.CheckTimeout
}

// voteHold is how long the voter holds it: a tenth longer, more than two
// clocks drift apart meanwhile.
func (o PeerOptions) voteHold() time.Duration {
	lease := o.voteLease()
	return lease + lease/10
}

// quorumOf is how many instances a leader needs: a majority of count, the
// instances there should be, or of those found when they are more, as while
// a rolling update runs a new instance beside the old ones.
func quorumOf(count, found int) int { return max(count, found, 1)/2 + 1 }

// startElection readies an instance that has just started: with more than one
// instance, it votes once a vote its address gave before a restart has run
// out.
func (p *peers) startElection() {
	p.votes = map[netip.AddrPort]time.Time{}
	if p.o.Count > 1 {
		p.votesFrom = p.a.clock.Now().Add(p.o.voteHold())
	}
}

// leads reports whether this instance leads at now: it was elected, and its
// votes have not run out. Every use of the leading asks it, so an instance
// whose process or machine was suspended for longer than that does not lead
// for a moment once it runs on. The wall clock is asked too, since Go's
// monotonic clock may stand still in a suspended machine. Called under mu.
func (p *peers) leads(now time.Time) bool {
	return p.leading && !p.a.leaving.Load() && unexpired(now, p.leaseUntil)
}

// unexpired reports whether until is still to come at now, by both clocks.
func unexpired(now, until time.Time) bool {
	return now.Before(until) && now.Round(0).Before(until.Round(0))
}

// role is this instance's: leader, follower, or deciding while no instance
// leads. Called under mu.
func (p *peers) role(now time.Time) string {
	switch {
	case p.leads(now):
		return "leader"
	case p.decided && !p.leading:
		return "follower"
	default:
		return "deciding"
	}
}

// leaderAmong is the live peer that leads: one that answered the last check
// before one that did not, whose answer is older, and then the lowest.
func leaderAmong(others []livePeer) (netip.AddrPort, bool) {
	var found *livePeer
	for i := range others {
		if o := &others[i]; o.answer.Leading && (found == nil || (!found.fresh && o.fresh)) {
			found = o
		}
	}
	if found == nil {
		return netip.AddrPort{}, false
	}
	return found.addr, true
}

// stands reports whether this instance, being electable while none leads,
// asks for the votes, or leaves it to one of others. The electable instance
// of the lowest address (livePeer.place) stands. One that does not know its own address cannot
// be placed among them: it stands only when no other knows its own, and then
// that of the lowest id does. waited says the instances that do not vote yet
// count as electable, as they all are when they start together.
func stands(self netip.AddrPort, id string, others []livePeer, waited bool) bool {
	for _, o := range others {
		switch {
		case !o.answer.Electable || (o.answer.Waiting && !waited):
		case o.answer.AddressKnown && (!self.IsValid() || comparePeers(o.place, self) < 0):
			return false
		case !o.answer.AddressKnown && !self.IsValid() && o.answer.ID < id:
			return false
		}
	}
	return true
}

// voteRequest asks an instance for its vote for the instance ID, or gives it
// back when HoldSeconds is 0.
type voteRequest struct {
	ID       string `json:"id"`
	Sequence uint64 `json:"sequence"`
	// HoldSeconds is how long the voter votes for no other instance.
	HoldSeconds float64 `json:"hold_seconds"`
	// Held says the asker holds an unexpired vote from the voter's address,
	// so a voter that has just started knows whom it voted for before.
	Held bool `json:"held"`
}

// voteAnswer is the answer to it.
type voteAnswer struct {
	Granted bool `json:"granted"`
}

// vote answers a request for this instance's vote, its own requests
// included. Called under mu.
func (p *peers) vote(r voteRequest, now time.Time) bool {
	if p.a.leaving.Load() || (r.ID == p.ballot.id && r.Sequence <= p.ballot.sequence) {
		return false
	}
	if r.HoldSeconds <= 0 {
		if r.ID != p.ballot.id {
			return false
		}
		p.ballot = ballot{id: r.ID, sequence: r.Sequence}
		return true
	}
	if r.ID != p.ballot.id && (now.Before(p.ballot.until) || p.leads(now)) {
		return false
	}
	if now.Before(p.votesFrom) && !r.Held {
		return false
	}
	until := now.Add(min(time.Duration(min(r.HoldSeconds, maxVoteHold.Seconds())*float64(time.Second)), maxVoteHold))
	if r.ID == p.ballot.id && p.ballot.until.After(until) {
		// What it was promised before still holds.
		until = p.ballot.until
	}
	p.ballot = ballot{id: r.ID, sequence: r.Sequence, until: until}
	return true
}

// serveVote answers POST /v1/peer/vote. Like servePeer, it waits for none of
// the allocator's locks.
func (a *Allocator) serveVote(w http.ResponseWriter, r *http.Request) {
	if !a.Ready() {
		http.Error(w, "the allocator is shutting down", http.StatusServiceUnavailable)
		return
	}
	var request voteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil || request.ID == "" {
		http.Error(w, "the body is not a request for a vote: a JSON object with id, sequence, hold_seconds and held", http.StatusBadRequest)
		return
	}
	p := a.peers
	if p == nil {
		// Alone, it leads itself.
		writeJSON(w, voteAnswer{})
		return
	}
	p.mu.Lock()
	granted := p.vote(request, a.clock.Now())
	p.mu.Unlock()
	writeJSON(w, voteAnswer{Granted: granted})
}

// askVote asks the instance at addr for its vote, or gives it back.
func (p *peers) askVote(ctx context.Context, addr netip.AddrPort, r voteRequest) (bool, error) {
	body, err := json.Marshal(r)
	if err != nil {
		return false, err
	}
	resp, err := p.send(ctx, http.MethodPost, addr, VotePath, "", bytes.NewReader(body), p.o.CheckTimeout)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return false, err
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("%s answered %s", VotePath, resp.Status)
	}
	var answer voteAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return false, fmt.Errorf("%s answered no vote: %w", VotePath, err)
	}
	return answer.Granted, nil
}

// elect is a round's part in the election: the leader renews its votes, an
// instance that finds a leader follows it, and with none, the one that stands
// asks for the votes. It returns the leader, whether it is this instance, and
// whether there is one. place is the lowest address of this instance, which is
// at self. Only the round calls it.
func (p *peers) elect(ctx context.Context, self, place netip.AddrPort, others []livePeer) (leader netip.AddrPort, leading, decided bool) {
	now := p.a.clock.Now()
	p.mu.Lock()
	// This instance, and each other at one of its addresses.
	found := 1
	for _, st := range p.known {
		if !st.self && !st.sameAs.IsValid() {
			found++
		}
	}
	p.quorum = quorumOf(p.o.Count, found)
	p.electable = 1+len(others) >= p.quorum
	stand := p.leads(now)
	if !stand {
		leader, decided = leaderAmong(others)
		stand = !decided && p.electable && !now.Before(p.votesFrom) && stands(place, p.a.id, others, !p.hadLeader)
	}
	if !stand {
		giveBack := p.giveBack()
		p.mu.Unlock()
		giveBack()
		return leader, false, decided
	}
	// The vote of an instance no longer found counts no more: another may be
	// there in its place, and vote too. That of one found but not live does,
	// until it runs out: its address votes for no other before. A vote is
	// the instance's, whichever of its addresses it was asked at, so it
	// counts once.
	held := map[netip.AddrPort]time.Time{}
	for addr, until := range p.votes {
		st := p.known[addr]
		if st == nil || st.self || !unexpired(now, until) {
			continue
		}
		if st.sameAs.IsValid() {
			addr = st.sameAs
		}
		if until.After(held[addr]) {
			held[addr] = until
		}
	}
	p.votes = maps.Clone(held)
	p.sequence++
	request := voteRequest{ID: p.a.id, Sequence: p.sequence, HoldSeconds: p.o.voteHold().Seconds()}
	own := p.vote(request, now)
	p.mu.Unlock()
	lease := now.Add(p.o.voteLease())

	type result struct {
		granted bool
		err     error
	}
	results := make([]result, len(others))
	var wg sync.WaitGroup
	for i, o := range others {
		// One that did not answer this round's check is asked next round.
		if !own || !o.fresh {
			continue
		}
		wg.Go(func() {
			r := request
			r.Held = !held[o.addr].IsZero()
			results[i].granted, results[i].err = p.askVote(ctx, o.addr, r)
		})
	}
	wg.Wait()

	p.mu.Lock()
	until := []time.Time{}
	if own {
		until = append(until, lease)
	}
	for i, o := range others {
		switch r := results[i]; {
		case r.granted:
			p.votes[o.addr] = lease
		case own && o.fresh && r.err == nil:
			delete(p.votes, o.addr)
		}
	}
	for _, t := range p.votes {
		until = append(until, t)
	}
	// The votes make a majority until the quorum-th to run out does.
	slices.SortFunc(until, func(x, y time.Time) int { return y.Compare(x) })
	p.leaseUntil = time.Time{}
	switch {
	case !own || len(until) < p.quorum:
	case p.quorum == 1:
		// No other instance to be cut off from.
		p.leaseUntil = now.Add(1 << 62)
	default:
		p.leaseUntil = until[p.quorum-1]
	}
	wasLeading := p.leading
	p.leading = true
	if p.leads(p.a.clock.Now()) {
		p.mu.Unlock()
		return self, true, true
	}
	p.leading = false
	if wasLeading {
		p.decided = false
		p.leaderChanges++
	}
	giveBack := p.giveBack()
	p.mu.Unlock()
	giveBack()
	return netip.AddrPort{}, false, false
}

// giveBack gives up the votes this instance holds or asked for, its own
// included, so another instance need not wait for them to run out. It
// returns what tells the voters, to call without mu, which waits for none of
// them: a voter that does not hear it holds its vote until it runs out.
// Called under mu, with this instance not leading.
func (p *peers) giveBack() func() {
	if p.ballot.id != p.a.id || p.ballot.until.IsZero() {
		return func() {}
	}
	p.sequence++
	p.ballot = ballot{id: p.a.id, sequence: p.sequence}
	p.votes, p.leaseUntil = map[netip.AddrPort]time.Time{}, time.Time{}
	request := voteRequest{ID: p.a.id, Sequence: p.sequence}
	var voters []netip.AddrPort
	for addr, st := range p.known {
		if st.live && !st.self && !st.sameAs.IsValid() {
			voters = append(voters, addr)
		}
	}
	return func() {
		for _, addr := range voters {
			go func() { _, _ = p.askVote(context.Background(), addr, request) }()
		}
	}
}

// resign ends the leading of an instance that shuts down, and gives its votes
// back.
func (p *peers) resign() {
	p.mu.Lock()
	if p.leading {
		p.leading, p.decided = false, false
	}
	if p.leaseTimer != nil {
		p.leaseTimer.Stop()
	}
	giveBack := p.giveBack()
	p.mu.Unlock()
	giveBack()
}

// watchLease arranges for an instance that leads to stop asking its discovery
// sources when its votes run out, though a round may hang then.
func (p *peers) watchLease() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.leaseTimer != nil {
		p.leaseTimer.Stop()
		p.leaseTimer = nil
	}
	if now := p.a.clock.Now(); p.leads(now) && p.quorum > 1 {
		p.leaseTimer = p.a.clock.AfterFunc(p.leaseUntil.Sub(now), p.leaseEnded)
	}
}

// leaseEnded ends the leading once the votes have run out.
func (p *peers) leaseEnded() {
	p.mu.Lock()
	if !p.leading || p.leads(p.a.clock.Now()) {
		p.mu.Unlock()
		return
	}
	p.leading, p.decided = false, false
	p.leaderChanges++
	p.mu.Unlock()
	p.a.logger.Warn("this allocator instance no longer leads: a majority of the instances did not renew their votes in time; it keeps the discovered targets it has")
	p.a.setDiscovering(false)
}

// quorumNews reports whether the round is the first, since a leader or a
// majority was last there, to find neither, which is logged once. Only the
// round calls it.
func (p *peers) quorumNews(decided bool, live, quorum int) bool {
	was := p.lacking
	p.lacking = !decided && live < quorum
	return p.lacking && !was
}

// awaitFirstLeader makes the first member list wait for the sources' first
// answers, as awaitFirstAnswers does, but only from when a leader has been
// elected, however long that takes. A restarted instance that finds no
// majority knows nothing of what the sources found: serving without it would
// take the discovered targets from every bundle, which the exporters
// otherwise keep.
func (a *Allocator) awaitFirstLeader() {
	a.mu.Lock()
	a.awaitLeader = !a.settled
	a.mu.Unlock()
	a.awaitFirstAnswers(a.peers.o.SnapshotTimeout)
}

// firstLeaderFound starts the wait for the sources' first answers: this
// instance asks them, or takes the leader's snapshot within the snapshot
// timeout.
func (a *Allocator) firstLeaderFound() {
	_, longest := a.sourcesAnswered()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.awaitLeader {
		a.awaitLeader = false
		a.sourcesWait = a.clock.Now().Sub(a.started) + longest + a.peers.o.SnapshotTimeout
		a.update()
	}
}
