//go:build !select_request_types || request_type_http

package allocator

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// sourceInterval is the refresh_interval_seconds the status of a gives the
// source named name, and where what it holds came from.
func sourceInterval(a *Allocator, name string) (float64, string) {
	for _, s := range a.sourcesStatus(a.clock.Now()) {
		if s.Name == name {
			return s.RefreshIntervalSeconds, s.From
		}
	}
	return -1, ""
}

// A follower shows, for a source it takes from the leader's snapshot, how
// often the leader asks it, not its own setting, which nothing asks at:
// during a rolling update that changes the source's refresh_interval from 1h
// to 30m, the new follower of an old leader shows 1h. The interval is part
// of the snapshot's digest, so the follower still agrees with the leader,
// and when the leader's changes, the next fetch takes the new one.
func TestAFollowerShowsTheLeadersRefreshInterval(t *testing.T) {
	srv := stableSD(t)
	old := twoJobs(srv.URL, false)
	changed := strings.Replace(old, "refresh_interval: 1h", "refresh_interval: 30m", 1)
	pa, pb := writeInputs(t, testConfig, "", old), writeInputs(t, testConfig, "", old)
	ca, cb := newPeerInstance(t, pa, nil), newPeerInstance(t, pb, nil)
	paths := map[*peerInstance]Paths{ca: pa, cb: pb}
	leader, follower := sortedPair(ca, cb)
	reload := func(c *peerInstance, text string) {
		t.Helper()
		if err := os.WriteFile(paths[c].ProbeTargets, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if !c.a.Reload(paths[c]) {
			t.Fatal("the reload was refused")
		}
	}
	reload(follower, changed)
	usePeers(leader, follower)
	leader.round()
	follower.round()
	testutil.WaitFor(t, "the leader to discover", func() bool { return len(jobTargets(leader.a, "websites")) == 1 })
	follower.round()
	follower.round()
	if got, from := sourceInterval(follower.a, "cmdb"); got != 3600 || from != "snapshot" {
		t.Errorf("the follower shows the source asked every %vs, from %q; want 3600, the leader's, from the snapshot", got, from)
	}
	if got, _ := sourceInterval(leader.a, "cmdb"); got != 3600 {
		t.Errorf("the leader shows the source asked every %vs, want 3600", got)
	}
	_, held := follower.a.snapshotOf()
	_, leaders := leader.a.snapshotOf()
	if held != leaders {
		t.Error("the follower holding the leader's targets and interval has another digest than the leader's snapshot")
	}
	reload(leader, strings.Replace(old, "refresh_interval: 1h", "refresh_interval: 20m", 1))
	follower.round()
	if got, _ := sourceInterval(follower.a, "cmdb"); got != 1200 {
		t.Errorf("after the leader's interval changed to 20m the follower shows %vs, want 1200", got)
	}
}

// sourceTimes is the last_refresh and last_success the status of a gives
// the source named name.
func sourceTimes(a *Allocator, name string) (string, string) {
	for _, s := range a.sourcesStatus(a.clock.Now()) {
		if s.Name == name {
			return s.LastRefresh, s.LastSuccess
		}
	}
	return "", ""
}

// A follower dates a source it takes from the leader's snapshot by its last
// fetch, also one answered 304 because nothing changed, and gives it a last
// success: its status page does not show the source as refreshed only once,
// at the start, and never succeeding, while the leader's shows it asked
// moments ago.
func TestAFollowerDatesWhatItTakesByItsLastFetch(t *testing.T) {
	srv := stableSD(t)
	text := twoJobs(srv.URL, false)
	pa, pb := writeInputs(t, testConfig, "", text), writeInputs(t, testConfig, "", text)
	ca, cb := newPeerInstance(t, pa, nil), newPeerInstance(t, pb, nil)
	leader, follower := sortedPair(ca, cb)
	usePeers(leader, follower)
	leader.round()
	follower.round()
	testutil.WaitFor(t, "the leader to discover", func() bool { return len(jobTargets(leader.a, "websites")) == 1 })
	follower.round()
	follower.round()
	first, success := sourceTimes(follower.a, "cmdb")
	if first == "" || success != first {
		t.Fatalf("after taking the snapshot the follower shows last_refresh %q, last_success %q; want both the time of the fetch", first, success)
	}
	follower.clock.Advance(time.Minute)
	follower.round()
	again, success := sourceTimes(follower.a, "cmdb")
	if again == first || success != again {
		t.Errorf("a minute later, after a fetch answered 304, the follower shows last_refresh %q (was %q), last_success %q; want both the new fetch's time", again, first, success)
	}
}

// An instance that led before it followed asked its sources itself. When
// they found what the leader's did, the leader answers its first fetch, and
// every one after, 304: what it holds is the leader's from then on, and its
// page counts every source as held, not "0 of 1".
func TestAnInstanceThatLedHoldsTheLeadersSourcesAfterA304(t *testing.T) {
	srv := stableSD(t)
	text := twoJobs(srv.URL, false)
	pa, pb := writeInputs(t, testConfig, "", text), writeInputs(t, testConfig, "", text)
	leader, follower := sortedPair(newPeerInstance(t, pa, nil), newPeerInstance(t, pb, nil))
	usePeers(leader, follower)
	for _, c := range []*peerInstance{leader, follower} {
		c.a.setDiscovering(true)
		testutil.WaitFor(t, "the instance to discover", func() bool { return len(jobTargets(c.a, "websites")) == 1 })
	}
	leader.round()
	follower.round()
	follower.round()
	if got, from := sourceInterval(follower.a, "cmdb"); got != 3600 || from != "snapshot" {
		t.Errorf("the follower shows the source asked every %vs, from %q; want 3600, from the snapshot", got, from)
	}
	if f := statusOf(t, follower.a.Handler(""), "").Follower; f == nil || f.Sources == 0 || f.SourcesHeld != f.Sources || f.Targets == 0 {
		t.Errorf("the follower's own part is %+v; want every source held, with its targets", f)
	}
}
