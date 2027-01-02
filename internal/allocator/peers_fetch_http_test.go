//go:build !select_request_types || request_type_http

package allocator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A leader that hangs while it writes its snapshot delays none of the
// follower's checks: the fetch runs beside the rounds, one at a time, so
// the follower sees the leader shutting down at its next check and leads at
// once, cancelling the fetch, rather than after SnapshotTimeout.
func TestAHangingSnapshotDoesNotDelayFailover(t *testing.T) {
	var shuttingDown atomic.Bool
	var fetches atomic.Int32
	cancelled := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == PeerPath {
			if shuttingDown.Load() {
				http.Error(w, "the allocator is shutting down", http.StatusServiceUnavailable)
				return
			}
			fmt.Fprint(w, `{"id":"leader","discovering":true,"leading":true,"address_known":true}`)
			return
		}
		fetches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"id":"leader",`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		cancelled <- struct{}{}
	}))
	t.Cleanup(srv.Close)
	leader := netip.MustParseAddrPort(srv.Listener.Addr().String())

	c := newPeerInstance(t, writeInputs(t, testConfig, "", twoJobs(stableSD(t).URL, false)), nil)
	followFake(c, leader)
	c.leaderGone(t, leader)
	round := func(when string) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			c.a.peers.round(context.Background())
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s, a round has not ended after 5s: it waits for the hanging snapshot", when)
		}
	}
	round("following the leader")
	hasLine(t, c, fmt.Sprintf("pue_allocator_leader{peer=%q} 1\n", leader.String()))
	testutil.WaitFor(t, "the fetch to reach the leader", func() bool { return fetches.Load() == 1 })
	round("with the snapshot fetch still running")
	if n := fetches.Load(); n != 1 {
		t.Errorf("the leader was asked for its snapshot %d times while the first fetch ran, want once", n)
	}
	shuttingDown.Store(true)
	round("the leader shutting down")
	hasLine(t, c, "pue_allocator_is_leader 1\n")
	testutil.WaitFor(t, "the new leader to ask its sources", c.discovering)
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Error("the fetch of the old leader's snapshot was not cancelled")
	}
	if strings.Contains(c.metrics(t), `pue_allocator_peer_failures_total{request="snapshot"} 1`) {
		t.Error("a fetch cancelled because the leader changed is counted as a failure")
	}
}

// A real instance puts its process id in instanceIDHeader on both 200 and 304
// snapshot responses, so a follower can verify who answered even with no body.
func TestServeSnapshotSendsInstanceIDHeader(t *testing.T) {
	leader, _, _ := leaderAndFollower(t)
	ask := func(etag string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, leader.server.URL+SnapshotPath, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+peerToken)
		if etag != "" {
			req.Header.Set("If-None-Match", `"`+etag+`"`)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp, resp.Header.Get(instanceIDHeader)
	}
	_, etag := leader.a.snapshotOf()
	for name, tc := range map[string]struct {
		etag string
		want int
	}{
		"200": {"other", http.StatusOK},
		"304": {etag, http.StatusNotModified},
	} {
		resp, got := ask(tc.etag)
		if resp.StatusCode != tc.want {
			t.Errorf("%s: status %d, want %d", name, resp.StatusCode, tc.want)
		}
		if got != leader.a.id {
			t.Errorf("%s: %s = %q, want %q", name, instanceIDHeader, got, leader.a.id)
		}
	}
}

// A snapshot fetch refuses an answer from a different instance than the leader
// elected for that fetch, whether by the header (on 200 or 304) or by the
// snapshot body. A 304 with no header is also refused because there is no body
// to verify; a 200 with no header is accepted if its body id matches.
func TestSnapshotFetchVerifiesLeaderIdentity(t *testing.T) {
	p := writeInputs(t, testConfig, "", twoJobs(stableSD(t).URL, false))
	id, _ := json.Marshal(mustLoad(t, p).sources[0].identity())
	refreshedAt := func(c *peerInstance) time.Time {
		c.a.dmu.Lock()
		defer c.a.dmu.Unlock()
		for _, s := range c.a.sources {
			return s.refreshed
		}
		return time.Time{}
	}
	bodyOf := func(instanceID, target string) string {
		return `{"id":"` + instanceID + `","discovering":true,"sources":{` + string(id) + `:{"answered":true,"groups":[{"targets":["` + target + `"],"labels":null}]}}}`
	}
	for _, tc := range []struct {
		name     string
		status   int
		headerID string
		body     string
		wantErr  bool
	}{
		{name: "200 wrong body id", status: http.StatusOK, body: bodyOf("replacement", "bad.example:80"), wantErr: true},
		{name: "200 missing body id", status: http.StatusOK, body: bodyOf("", "bad.example:80"), wantErr: true},
		{name: "200 wrong header id", status: http.StatusOK, headerID: "replacement", body: bodyOf("leader", "bad.example:80"), wantErr: true},
		{name: "304 wrong header id", status: http.StatusNotModified, headerID: "replacement", wantErr: true},
		{name: "304 absent header", status: http.StatusNotModified, wantErr: true},
		{name: "200 absent header matching body", status: http.StatusOK, body: bodyOf("leader", "ok.example:80")},
		{name: "200 matching header and body", status: http.StatusOK, headerID: "leader", body: bodyOf("leader", "ok.example:80")},
		{name: "304 matching header", status: http.StatusNotModified, headerID: "leader"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inFlight := make(chan struct{})
			release := make(chan struct{})
			var seeded atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == PeerPath {
					fmt.Fprint(w, `{"id":"leader","discovering":true,"leading":true,"address_known":true}`)
					return
				}
				if tc.status == http.StatusNotModified && !seeded.Load() {
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set(instanceIDHeader, "leader")
					fmt.Fprint(w, bodyOf("leader", "initial.example:80"))
					return
				}
				close(inFlight)
				<-release
				if tc.headerID != "" {
					w.Header().Set(instanceIDHeader, tc.headerID)
				}
				if tc.status == http.StatusNotModified {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			c := newPeerInstance(t, p, nil)
			followFake(c, netip.MustParseAddrPort(srv.Listener.Addr().String()))
			if tc.status == http.StatusNotModified {
				c.round()
				if got := jobTargets(c.a, "websites"); !slices.Equal(got, []string{"https://initial.example:80/health"}) {
					t.Fatalf("seed targets = %v", got)
				}
				c.clock.Advance(time.Minute)
				seeded.Store(true)
			}
			refreshedBefore := refreshedAt(c)
			c.a.peers.round(context.Background())
			<-inFlight
			// Simulate the leader process being replaced while the snapshot
			// fetch is in flight: close release so the replacement answers.
			close(release)
			if f := c.a.peers.fetch; f != nil {
				<-f.done
			}
			gotErr := strings.Contains(c.metrics(t), `pue_allocator_peer_failures_total{request="snapshot"} 1`)
			if gotErr != tc.wantErr {
				t.Fatalf("snapshot failure = %v, want %v; metrics:\n%s", gotErr, tc.wantErr, c.metrics(t))
			}
			switch {
			case tc.status == http.StatusNotModified && tc.wantErr:
				if after := refreshedAt(c); !after.Equal(refreshedBefore) {
					t.Errorf("304 from wrong instance updated refreshed from %v to %v", refreshedBefore, after)
				}
			case tc.status == http.StatusNotModified:
				if after := refreshedAt(c); !after.Equal(c.clock.Now()) {
					t.Errorf("valid 304 did not update refreshed: got %v, want %v", after, c.clock.Now())
				}
			case tc.wantErr:
				if got := jobTargets(c.a, "websites"); len(got) != 0 {
					t.Errorf("follower took targets %v from mismatched instance", got)
				}
			default:
				if got := jobTargets(c.a, "websites"); !slices.Equal(got, []string{"https://ok.example:80/health"}) {
					t.Errorf("follower serves %v, want ok.example:80", got)
				}
			}
		})
	}
}

// When the peer at the leader's address answers a later check with a new
// process id while an earlier fetch is still running, the round cancels that
// fetch (without counting a failure) and fetches from the new instance.
func TestRoundCancelsFetchWhenLeaderIDChangesAtSameAddress(t *testing.T) {
	p := writeInputs(t, testConfig, "", twoJobs(stableSD(t).URL, false))
	id, _ := json.Marshal(mustLoad(t, p).sources[0].identity())
	var replaced atomic.Bool
	firstStarted := make(chan struct{})
	firstCancelled := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == PeerPath {
			peerID := "first"
			if replaced.Load() {
				peerID = "second"
			}
			fmt.Fprintf(w, `{"id":%q,"discovering":true,"leading":true,"address_known":true}`, peerID)
			return
		}
		if !replaced.Load() {
			close(firstStarted)
			<-r.Context().Done()
			close(firstCancelled)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(instanceIDHeader, "second")
		fmt.Fprintf(w, `{"id":"second","discovering":true,"sources":{%s:{"answered":true,"groups":[{"targets":["second.example:80"],"labels":null}]}}}`, id)
	}))
	t.Cleanup(srv.Close)
	c := newPeerInstance(t, p, nil)
	followFake(c, netip.MustParseAddrPort(srv.Listener.Addr().String()))
	c.a.peers.round(context.Background())
	<-firstStarted
	replaced.Store(true)
	c.round()
	select {
	case <-firstCancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight fetch for old leader id was not cancelled")
	}
	if got := jobTargets(c.a, "websites"); !slices.Equal(got, []string{"https://second.example:80/health"}) {
		t.Errorf("follower serves %v, want second.example:80", got)
	}
	if strings.Contains(c.metrics(t), `pue_allocator_peer_failures_total{request="snapshot"} 1`) {
		t.Error("a fetch cancelled because the leader id changed is counted as a failure")
	}
}
