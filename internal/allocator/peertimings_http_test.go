//go:build !select_request_types || request_type_http

package allocator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// usePeersWith is usePeers with the timings of o.
func usePeersWith(o PeerOptions, instances ...*peerInstance) {
	var list []string
	for _, c := range instances {
		list = append(list, c.addr.String())
	}
	for _, c := range instances {
		o.Peers, o.Self, o.Token = list, c.addr, func() (string, error) { return peerToken, nil }
		o.lease = longLease
		c.a.UsePeers(o)
		c.votesAtOnce()
	}
}

// A follower whose leader stops answering leads after FailureThreshold
// failed checks, CheckInterval apart: with checks every 100ms and a
// threshold of 5, from 400ms after the leader's listener closes, four
// intervals after the first failed check, and within 2.5s, sooner than the
// defaults' three 2s rounds could. A busy machine may take longer, so a
// follower that did is let go and another pair tried.
func TestAFollowerLeadsAfterTheConfiguredFailedChecks(t *testing.T) {
	const interval, threshold, most = 100 * time.Millisecond, 5, 2500 * time.Millisecond
	var took time.Duration
	for range 5 {
		took = followerLeadsAfter(t, interval, threshold)
		if least := (threshold - 1) * interval; took < least {
			t.Fatalf("the follower led %s after the leader went, want no sooner than %s, %d intervals after the first failed check", took, least, threshold-1)
		}
		if took <= most {
			return
		}
	}
	t.Errorf("the follower led %s after the leader went, want within %s", took, most)
}

// followerLeadsAfter is how long after its leader went a follower that
// checks it every interval leads, threshold failed checks being its leader's
// end.
func followerLeadsAfter(t *testing.T, interval time.Duration, threshold int) time.Duration {
	t.Helper()
	srv := newSDServer(t)
	p := peerInputs(t, srv)
	leader, follower := sortedPair(newPeerInstance(t, p, nil), newPeerInstance(t, p, nil))
	usePeersWith(PeerOptions{CheckInterval: interval, CheckTimeout: 50 * time.Millisecond, FailureThreshold: threshold}, leader, follower)
	follower.leaderGone(t, leader.addr)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	leaderCtx, stopLeader := context.WithCancel(ctx)
	go leader.a.RunPeers(leaderCtx)
	testutil.WaitFor(t, "the leader to lead", leader.discovering)
	go follower.a.RunPeers(ctx)
	testutil.WaitFor(t, "the follower to take the leader's targets", func() bool {
		return leader.discovering() && !follower.discovering() && serves(follower, t, "first")
	})
	leader.server.Close()
	stopLeader()
	closed := time.Now()
	testutil.WaitFor(t, "the follower to lead", follower.discovering)
	return time.Since(closed)
}

// slowPeer is an instance that answers its check after delay, discovering
// and knowing its own address.
func slowPeer(t *testing.T, delay time.Duration) netip.AddrPort {
	t.Helper()
	srv := testutil.SlowTarget(t, delay, http.StatusOK, "", `{"id":"slow","discovering":true,"leading":true,"address_known":true}`)
	return netip.MustParseAddrPort(srv.Listener.Addr().String())
}

// A check is bounded by CheckTimeout: a peer of a lower address that
// answers after 300ms is not live with a timeout of 100ms, so the instance
// does not follow it, and with one of half a minute it is, so it does.
func TestACheckIsBoundedByTheConfiguredTimeout(t *testing.T) {
	p := writeInputs(t, testConfig, "", twoJobs(stableSD(t).URL, false))
	peer := slowPeer(t, 300*time.Millisecond)
	for timeout, role := range map[time.Duration]string{100 * time.Millisecond: "deciding", 30 * time.Second: "follower"} {
		c := newPeerInstance(t, p, nil)
		c.a.UsePeers(PeerOptions{Peers: []string{peer.String()}, Self: netip.MustParseAddrPort("127.255.255.254:1"), CheckTimeout: timeout, FailureThreshold: 1,
			Token: func() (string, error) { return peerToken, nil }})
		c.a.peers.round(context.Background())
		if got := c.a.Status().Peers.Role; got != role {
			t.Errorf("with a check timeout of %s the instance is %s, want %s", timeout, got, role)
		}
		c.a.peers.stopFetch()
	}
}

// The names of --peers are looked up at once, all within one check timeout:
// with a timeout of 200ms, three names that never answer, one of them with
// a lookup that does not heed its context, are all being looked up when the
// first gives up, so they take one timeout, not three, and
// a name that answers is resolved all the same. A name that failed keeps
// the addresses it resolved to last.
func TestThePeersNamesAreLookedUpAtOnceWithinOneCheckTimeout(t *testing.T) {
	p := writeInputs(t, testConfig, "", twoJobs(stableSD(t).URL, false))
	c := newPeerInstance(t, p, nil)
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	var answer atomic.Bool
	answer.Store(true)
	// waiting is the lookups of a round that do not answer, and least how
	// many there were when one of them gave up.
	type round struct{ waiting, least atomic.Int32 }
	var current atomic.Pointer[round]
	const timeout = 200 * time.Millisecond
	c.a.UsePeers(PeerOptions{
		Peers:        []string{"slow-a.test:9116", "slow-b.test:9116", "deaf.test:9116", "fast.test:9116", "10.0.0.9:9116"},
		Self:         netip.MustParseAddrPort("127.255.255.254:1"),
		CheckTimeout: timeout,
		Resolve: func(ctx context.Context, host string) ([]string, error) {
			r := current.Load()
			switch {
			case host == "deaf.test":
				r.waiting.Add(1)
				<-hang
				return nil, errors.New("too late")
			case host == "fast.test" && answer.Load():
				return []string{"10.0.0.7"}, nil
			case host == "fast.test":
				return nil, errors.New("no such host")
			}
			r.waiting.Add(1)
			<-ctx.Done()
			if together := r.waiting.Load(); together < r.least.Load() {
				r.least.Store(together)
			}
			return nil, ctx.Err()
		},
	})
	want := []netip.AddrPort{netip.MustParseAddrPort("10.0.0.7:9116"), netip.MustParseAddrPort("10.0.0.9:9116"), netip.MustParseAddrPort("127.255.255.254:1")}
	for _, answers := range []bool{true, false} {
		answer.Store(answers)
		r := &round{}
		r.least.Store(3)
		current.Store(r)
		start := time.Now()
		got := c.a.peers.resolve(context.Background())
		took := time.Since(start)
		if took < timeout || r.least.Load() != 3 {
			t.Errorf("the lookups took %s, %d names being looked up as one gave up; want all 3 for one check timeout, %s", took, r.least.Load(), timeout)
		}
		if !slices.Equal(got, want) {
			t.Errorf("with fast.test answering %v the peers are %v, want %v", answers, got, want)
		}
	}
}

// A snapshot fetch is bounded by SnapshotTimeout: a leader that writes its
// snapshot after 600ms is not taken with a timeout of 200ms, the failure
// counted, and a follower of FailureThreshold 2 logs that it cannot fetch
// the snapshot after its second failed fetch, not its first.
func TestASnapshotFetchIsBoundedByTheConfiguredTimeoutAndThreshold(t *testing.T) {
	srv := stableSD(t)
	p := writeInputs(t, testConfig, "", twoJobs(srv.URL, false))
	c := newPeerInstance(t, p, nil)
	id, _ := json.Marshal(mustLoad(t, p).sources[0].identity())
	body := `{"id":"leader","discovering":true,"sources":{` + string(id) + `:{"answered":true,"groups":[{"targets":["slow.example:80"],"labels":null}]}}}`
	leader := fakeLeader(t, body, 600*time.Millisecond)
	c.a.UsePeers(PeerOptions{Peers: []string{leader.String()}, Self: netip.MustParseAddrPort("127.255.255.254:1"),
		CheckTimeout: 100 * time.Millisecond, SnapshotTimeout: 200 * time.Millisecond, FailureThreshold: 2,
		Token: func() (string, error) { return peerToken, nil }})
	const stale = "the leader's discovered targets cannot be fetched"
	for i := 1; i <= 2; i++ {
		// A failed fetch puts the next one off (fetchFailed).
		for c.a.peers.backingOff(leader) {
			c.clock.Advance(DefaultPeerCheckInterval)
		}
		c.round()
		if got := jobTargets(c.a, "websites"); slices.Contains(got, "https://slow.example:80/health") {
			t.Fatalf("fetch %d: the follower took the slow snapshot", i)
		}
		if logged := strings.Contains(c.logs.String(), stale); logged != (i == 2) {
			t.Errorf("after %d failed fetches the follower logged %q: %v", i, stale, logged)
		}
	}
	hasLine(t, c, `pue_allocator_peer_failures_total{request="snapshot"} 2`+"\n")
}

// The peers' part of the status gives the timings, and the page says them
// in its Peers section, a failure threshold of 1 in the singular.
func TestTheStatusGivesThePeerTimings(t *testing.T) {
	p := writeInputs(t, testConfig, "", twoJobs(stableSD(t).URL, false))
	for _, c := range []struct {
		o    PeerOptions
		want PeersStatus
		text string
	}{
		{PeerOptions{}, PeersStatus{CheckIntervalSeconds: 2, CheckTimeoutSeconds: 1, FailureThreshold: 3, SnapshotTimeoutSeconds: 30},
			"The instances check each other every 2s, each check within 1s, and an instance stops being live after 3 failed checks in a row; a follower fetches the leader's snapshot with each round of checks, a fetch within 30s."},
		{PeerOptions{CheckInterval: 750 * time.Millisecond, CheckTimeout: 250 * time.Millisecond, FailureThreshold: 1, SnapshotTimeout: 90 * time.Second},
			PeersStatus{CheckIntervalSeconds: 0.75, CheckTimeoutSeconds: 0.25, FailureThreshold: 1, SnapshotTimeoutSeconds: 90},
			"The instances check each other every 750ms, each check within 250ms, and an instance stops being live after 1 failed check in a row; a follower fetches the leader's snapshot with each round of checks, a fetch within 1m30s."},
	} {
		inst := newPeerInstance(t, p, nil)
		c.o.Peers, c.o.Self = []string{inst.addr.String()}, inst.addr
		inst.a.UsePeers(c.o)
		s := inst.a.Status().Peers
		if s.CheckIntervalSeconds != c.want.CheckIntervalSeconds || s.CheckTimeoutSeconds != c.want.CheckTimeoutSeconds || s.FailureThreshold != c.want.FailureThreshold || s.SnapshotTimeoutSeconds != c.want.SnapshotTimeoutSeconds {
			t.Errorf("%+v: the status gives %+v", c.o, s)
		}
		raw, _ := json.Marshal(s)
		for _, key := range []string{`"check_interval_seconds":`, `"check_timeout_seconds":`, `"failure_threshold":`, `"snapshot_timeout_seconds":`} {
			if !strings.Contains(string(raw), key) {
				t.Errorf("the status's peers have no %s: %s", key, raw)
			}
		}
		if page := ask(inst.a.Handler(""), "/", "").Body.String(); !strings.Contains(page, c.text) {
			t.Errorf("%+v: the page does not say %q", c.o, c.text)
		}
	}
}

// The shutdown delay is a check interval and two check timeouts, a peer's
// lookups of --peers and its check, the defaults' 4s when they are left
// zero.
func TestTheShutdownDelayIsAnIntervalAndTwoTimeouts(t *testing.T) {
	for _, c := range []struct {
		o    PeerOptions
		want time.Duration
	}{
		{PeerOptions{}, 4 * time.Second},
		{PeerOptions{CheckInterval: time.Minute, CheckTimeout: 59 * time.Second}, 178 * time.Second},
		{PeerOptions{CheckInterval: 500 * time.Millisecond, CheckTimeout: 100 * time.Millisecond}, 700 * time.Millisecond},
	} {
		o, want := c.o, c.want
		if got := o.ShutdownDelay(); got != want {
			t.Errorf("%+v: the shutdown delay is %s, want %s", o, got, want)
		}
	}
}
