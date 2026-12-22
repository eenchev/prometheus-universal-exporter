//go:build !select_request_types || request_type_http

package allocator

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// An instance answers its peers' checks, and /ready, while a change of its
// inputs is being put in force, which holds every one of its locks for as
// long as it takes: with many targets that is longer than the checks wait,
// and the leader would move at every change. A shutdown that begins
// meanwhile is told at once too.
func TestAnInstanceAnswersItsPeersWhileItIsBusy(t *testing.T) {
	leader, _, _ := leaderAndFollower(t)
	a := leader.a
	a.reloadMu.Lock()
	a.mu.Lock()
	a.dmu.Lock()
	unlock := func() {
		a.dmu.Unlock()
		a.mu.Unlock()
		a.reloadMu.Unlock()
	}
	ask := func(path string) (int, string) {
		t.Helper()
		answer := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, path, http.NoBody)
			r.Header.Set("Authorization", "Bearer "+peerToken)
			a.Handler(peerToken).ServeHTTP(w, r)
			answer <- w
		}()
		select {
		case w := <-answer:
			return w.Code, w.Body.String()
		case <-time.After(5 * time.Second):
			unlock()
			t.Fatalf("GET %s waits for a change being put in force", path)
			return 0, ""
		}
	}
	if code, body := ask(PeerPath); code != http.StatusOK || !strings.Contains(body, `"discovering":true`) {
		t.Errorf("a busy leader answers its peers %d %s", code, body)
	}
	if code, _ := ask("/ready"); code != http.StatusOK {
		t.Errorf("a busy leader answers /ready %d", code)
	}
	stopped := make(chan struct{})
	go func() {
		a.BeginShutdown()
		close(stopped)
	}()
	testutil.WaitFor(t, "a busy instance to say it is shutting down", func() bool { return !a.Ready() })
	if code, _ := ask(PeerPath); code != http.StatusServiceUnavailable {
		t.Errorf("a busy instance shutting down answers its peers %d", code)
	}
	unlock()
	<-stopped
}

// pollSnapshot asks c for its snapshot as a follower holding what etag names
// does, to be held for wait, and gives the answer's status once it comes.
func pollSnapshot(t *testing.T, c *peerInstance, etag, wait string) <-chan int {
	t.Helper()
	code := make(chan int, 1)
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.server.URL+SnapshotPath+"?wait="+wait, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+peerToken)
	r.Header.Set("If-None-Match", `"`+etag+`"`)
	go func() {
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			code <- 0
			return
		}
		_ = resp.Body.Close()
		code <- resp.StatusCode
	}()
	return code
}

// A fetch of the snapshot that names what the leader holds is held until the
// leader holds something else, for the wait it asks for at most; one that
// names anything else is answered at once, and a wait that is no duration is
// refused.
func TestASnapshotFetchIsHeldUntilTheSnapshotChanges(t *testing.T) {
	leader, _, srv := leaderAndFollower(t)
	_, etag := leader.a.snapshotOf()
	if code := <-pollSnapshot(t, leader, etag, "soon"); code != http.StatusBadRequest {
		t.Errorf("a wait that is no duration is answered %d", code)
	}
	if code := <-pollSnapshot(t, leader, "other", "30s"); code != http.StatusOK {
		t.Errorf("a fetch naming another snapshot is answered %d", code)
	}

	held := pollSnapshot(t, leader, etag, "30s")
	testutil.WaitFor(t, "the fetch to be held", func() bool { return leader.clock.pending(leader.clock.Now().Add(30 * time.Second)) })
	select {
	case code := <-held:
		t.Fatalf("a fetch naming the leader's snapshot is answered %d at once", code)
	default:
	}
	srv.free()
	leader.a.refreshDiscovery(context.Background())
	if code := <-held; code != http.StatusOK {
		t.Errorf("once the snapshot changed the fetch is answered %d", code)
	}

	_, etag = leader.a.snapshotOf()
	held = pollSnapshot(t, leader, etag, "40s")
	testutil.WaitFor(t, "the fetch to be held", func() bool { return leader.clock.pending(leader.clock.Now().Add(40 * time.Second)) })
	keepBeating(t, leader.a, leader.clock, 40*time.Second, "r1", "r2")
	if code := <-held; code != http.StatusNotModified {
		t.Errorf("after its wait the fetch is answered %d", code)
	}

	held = pollSnapshot(t, leader, etag, "50s")
	testutil.WaitFor(t, "the fetch to be held", func() bool { return leader.clock.pending(leader.clock.Now().Add(50 * time.Second)) })
	leader.a.BeginShutdown()
	if code := <-held; code != http.StatusNotModified {
		t.Errorf("as the leader shuts down the fetch is answered %d", code)
	}
}

// A follower takes a change of the leader's snapshot at once, not at its next
// check: with checks a minute apart, the leader's new targets are served
// within seconds.
func TestAFollowerTakesAChangeAtOnce(t *testing.T) {
	srv := newSDServer(t)
	p := peerInputs(t, srv)
	leader, follower := sortedPair(newPeerInstance(t, p, nil), newPeerInstance(t, p, nil))
	usePeersWith(PeerOptions{CheckInterval: time.Minute}, leader, follower)
	leader.round()
	testutil.WaitFor(t, "the leader to discover", func() bool {
		return serves(leader, t, "first") && len(allTargets(t, leader.a, "r1", "r2")) == 1
	})
	// The first fetch brings the snapshot, and ends.
	follower.round()
	if !serves(follower, t, "first") {
		t.Fatalf("the follower serves %v", follower.probeTargets(t))
	}
	follower.a.peers.round(t.Context())
	testutil.WaitFor(t, "the follower's fetch to be held", func() bool { return leader.clock.pending(leader.clock.Now().Add(snapshotWait)) })
	srv.free()
	leader.a.refreshDiscovery(t.Context())
	testutil.WaitFor(t, "the follower to serve the leader's new target", func() bool { return serves(follower, t, "later") })
}

// A follower that comes to hold something else than its held fetch names
// gives that fetch up, which is no failure, and its next round asks with
// what it holds now.
func TestAFollowerGivesUpAFetchThatNamesWhatItNoLongerHolds(t *testing.T) {
	srv := newSDServer(t)
	p := peerInputs(t, srv)
	leader, follower := sortedPair(newPeerInstance(t, p, nil), newPeerInstance(t, p, nil))
	usePeersWith(PeerOptions{CheckInterval: 100 * time.Millisecond}, leader, follower)
	leader.round()
	testutil.WaitFor(t, "the leader to discover", func() bool {
		return serves(leader, t, "first") && len(allTargets(t, leader.a, "r1", "r2")) == 1
	})
	follower.round()
	follower.a.peers.round(t.Context())
	testutil.WaitFor(t, "the follower's fetch to be held", func() bool { return leader.clock.pending(leader.clock.Now().Add(snapshotWait)) })

	fetch := follower.a.peers.fetch
	srv.free()
	follower.a.refreshDiscovery(t.Context())
	if !serves(follower, t, "later") {
		t.Fatalf("the follower's own source found %v", follower.probeTargets(t))
	}
	select {
	case <-fetch.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the fetch naming what the follower held before is still held")
	}
	follower.round()
	if !serves(follower, t, "first") {
		t.Errorf("the follower serves %v, want the leader's targets again", follower.probeTargets(t))
	}
	if strings.Contains(follower.metrics(t), `pue_allocator_peer_failures_total{request="snapshot"} 1`) {
		t.Error("a fetch given up on is counted as a failure")
	}
}

// A change makes again only the bundles whose share it changes, and writes
// only the targets it changes: every other bundle is the one made before.
func TestAChangeMakesOnlyTheBundlesItChanges(t *testing.T) {
	groups := func(changed string, n int) string {
		var b strings.Builder
		for i := range n {
			label := "same"
			if i == 7 {
				label = changed
			}
			fmt.Fprintf(&b, "- targets: [\"n%02d.example:9100\"]\n  labels: {rack: %s}\n", i, label)
		}
		return b.String()
	}
	static := `interval: 30s
discovered_targets:
  - name: node
    collector: demo
    target_template: http://{{address}}/metrics
    discovery:
      - file_sd: {files: [nodes.yaml]}
`
	p := writeInputs(t, testConfig, static, "")
	dir := filepath.Dir(p.StaticTargets)
	testutil.WriteIn(t, dir, "nodes.yaml", groups("same", 40))
	members := []string{"r1", "r2", "r3", "r4"}
	a, _ := settledAllocator(t, mustLoad(t, p), members...)
	a.refreshDiscovery(t.Context())
	before := a.bundles
	plan := a.plan

	testutil.WriteIn(t, dir, "nodes.yaml", groups("other", 40))
	a.refreshDiscovery(t.Context())
	var again []string
	for _, m := range members {
		if a.bundles[m] != before[m] {
			again = append(again, m)
		}
	}
	if len(again) != 1 || !strings.Contains(a.bundles[again[0]].Files["static-targets.yaml"], "rack: other") {
		t.Errorf("the bundles of %v were made again, want that of the one member with the changed target", again)
	}
	if n := len(allTargets(t, a, members...)); n != 40 {
		t.Errorf("the bundles hold %d targets, want 40", n)
	}
	if &plan.units[0] != &a.plan.units[0] {
		t.Error("a changed label placed the targets anew")
	}

	// A new target changes every member's part of the total weight, which no
	// bundle says without a rate limit that the members share.
	before = a.bundles
	testutil.WriteIn(t, dir, "nodes.yaml", groups("other", 41))
	a.refreshDiscovery(t.Context())
	kept := 0
	for _, m := range members {
		if a.bundles[m] == before[m] {
			kept++
		}
	}
	if kept == 0 {
		t.Error("a new target made every bundle again")
	}
	if n := len(allTargets(t, a, members...)); n != 41 {
		t.Errorf("the bundles hold %d targets, want 41", n)
	}
}

// A share is written from the texts of its targets, each written on its own,
// and is the file its loader reads the same targets from, whatever they
// hold: comments, block scalars, anchors, and strings that look like
// something else.
func TestAShareIsWrittenFromItsTargetsTexts(t *testing.T) {
	static := `# the file
interval: 30s # each
concurrency: 4
x-common: &common
  team: web
targets:
  # the first
  - name: a
    collector: demo
    target: http://a.example
    labels: *common
    # after the first

  - name: b
    collector: demo
    target: http://b.example
    labels:
      text: |
        two
        lines
      number: "0123"
      colon: "a: b # c"
  - collector: demo # unnamed
    target: http://c.example
`
	in := mustLoad(t, writeInputs(t, testConfig, static, ""))
	a, _ := settledAllocator(t, in, "r1", "r2")
	if got := allTargets(t, a, "r1", "r2"); len(got) != 3 {
		t.Errorf("the shares hold %v, want the file's three targets", got)
	}
	text := renderShare(in.static.headText, in.static.itemsAt([]int{1, 0}))
	want := []string{"interval: 30s", "concurrency: 4", "\n  - name: b\n", "\n  - name: a\n", "      team: web\n", `number: "0123"`}
	for _, part := range want {
		if !strings.Contains(text, part) {
			t.Errorf("the share lacks %q:\n%s", part, text)
		}
	}
}

// Targets differing in anything their texts are made from are remembered
// apart, however their parts run together.
func TestCheckedTargetsAreRememberedApart(t *testing.T) {
	keys := map[string]bool{}
	list := []string{
		checkedKey("e", "n", "t", nil),
		checkedKey("en", "", "t", nil),
		checkedKey("e", "n", "t", map[string]string{"a": "b"}),
		checkedKey("e", "n", "t", map[string]string{"ab": ""}),
		checkedKey("e", "n", "t", map[string]string{"a": "", "b": ""}),
	}
	for _, key := range list {
		keys[key] = true
	}
	if len(keys) != len(list) {
		t.Errorf("%d targets have %d keys", len(list), len(keys))
	}
}
