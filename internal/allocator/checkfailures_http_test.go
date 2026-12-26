//go:build !select_request_types || request_type_http

package allocator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// The status page names the instance whose check failed, when and why, and
// marks it only while the instance fails: once it answers again, the count
// stays, unmarked.
func TestAFailedCheckSaysWhichInstanceWhenAndWhy(t *testing.T) {
	leader := newPeerInstance(t, writeInputs(t, testConfig, "", ""), nil)
	follower := newPeerInstance(t, writeInputs(t, testConfig, "", ""), nil)
	usePeers(leader, follower)
	h := follower.a.Handler("")
	page := func() string { return ask(h, "/", "").Body.String() }
	peer := func() PeerStatus {
		t.Helper()
		for _, p := range statusOf(t, h, "").Peers.Instances {
			if p.Address == leader.addr.String() {
				return p
			}
		}
		t.Fatal("the leader is not listed")
		return PeerStatus{}
	}
	if strings.Contains(page(), `id="check-failures"`) {
		t.Error("failed checks are listed before any")
	}

	// It answers 504 while it starts.
	leader.failPeer.Store(true)
	follower.round()
	p := peer()
	if p.Failures != 1 || p.CheckFailures != 1 || p.LastFailure == "" || !p.BeforeFirstAnswer || !strings.Contains(p.LastFailureError, "504 Gateway Timeout: slow") {
		t.Errorf("a peer failing from the start is %+v", p)
	}
	requireIn(t, page(), `<span class="bad">1 failed check</span>`, `<span class="addr">`+leader.addr.String()+`</span> <span class="pill error">failing</span>`,
		`>0s ago</time>: <span class="why">`+PeerPath+` answered 504 Gateway Timeout: slow</span> <span class="muted">(it had not answered yet, so it was likely still starting)</span>`)

	leader.failPeer.Store(false)
	follower.clock.Advance(time.Minute)
	follower.round()
	if p = peer(); p.Failures != 0 || p.CheckFailures != 1 || p.LastFailureAgeSeconds != 60 {
		t.Errorf("a peer that answers again is %+v", p)
	}
	again := page()
	requireIn(t, again, `· 1 failed check ·`, `<span class="pill ok">answers again</span> <span class="nowrap">1 failed check</span>, <time class="ago"`, `>1m ago</time>`)
	if strings.Contains(again, `<span class="bad">1 failed check`) {
		t.Error("the count is marked though the peer answers again")
	}

	leader.server.Close()
	follower.round()
	if p = peer(); p.CheckFailures != 2 || p.BeforeFirstAnswer || p.LastFailureError != "connection refused" {
		t.Errorf("a peer that is gone is %+v", p)
	}
	requireIn(t, page(), `<span class="nowrap">2 failed checks</span>, the last <time`)
}

// A check that runs out of time says how long it waited.
func TestACheckThatRunsOutOfTimeSaysHowLongItWaited(t *testing.T) {
	c := newPeerInstance(t, writeInputs(t, testConfig, "", ""), nil)
	usePeers(c)
	c.a.peers.o.CheckTimeout = 20 * time.Millisecond
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	t.Cleanup(slow.Close)
	_, err := c.a.peers.check(context.Background(), netip.MustParseAddrPort(slow.Listener.Addr().String()))
	if err == nil {
		t.Fatal("the check did not fail")
	}
	if got := c.a.peers.checkFailed(err); got != "no answer within 20ms" {
		t.Errorf("it says %q", got)
	}
}
