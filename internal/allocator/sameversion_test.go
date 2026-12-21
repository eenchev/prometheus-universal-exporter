package allocator

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// With --members.same-version, a replica of another version than the
// allocator's, or one whose heartbeats say none, is kept out of the member
// list: it stays listed, its answer names the version required, it is
// counted, the page says so, and it is logged once, and once more when it
// runs the allocator's version and is a member again.
func TestAReplicaOfAnotherVersionIsKeptOut(t *testing.T) {
	clock := newFakeClock()
	logs := testutil.CaptureLogs(t)
	a := New(nil, Options{Settle: time.Second, Clock: clock, Logger: slog.Default(), Version: "2.5.0", SameVersion: true})
	send := func(member, version string) allocapi.HeartbeatReply {
		t.Helper()
		reply, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: member, Advertise: member + ":9115", Version: version}))
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	for range 4 {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		send("same", "2.5.0")
		send("older", "2.4.0")
		send("unsaid", "")
	}
	if got := effective(a); !slices.Equal(got, []string{"same"}) {
		t.Errorf("members %v, want same alone", got)
	}
	if reply := send("older", "2.4.0"); reply.RequiredVersion != "2.5.0" {
		t.Errorf("the older replica is told it needs %q", reply.RequiredVersion)
	}
	if reply := send("same", "2.5.0"); reply.RequiredVersion != "" {
		t.Errorf("a replica of the allocator's version is told it needs %q", reply.RequiredVersion)
	}
	status := a.Status()
	for _, m := range status.Members.List {
		if want := m.ID != "same"; m.OtherVersion != want || !m.Live {
			t.Errorf("member %s: other version %v, live %v", m.ID, m.OtherVersion, m.Live)
		}
	}
	if status.Members.RequiredVersion != "2.5.0" {
		t.Errorf("the status requires %q", status.Members.RequiredVersion)
	}
	var metrics strings.Builder
	if err := a.WriteMetrics(&metrics); err != nil || !strings.Contains(metrics.String(), "pue_allocator_members_other_version 2\n") {
		t.Errorf("not counted (%v):\n%s", err, metrics.String())
	}
	rec := httptest.NewRecorder()
	a.serveStatusPage(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	for _, want := range []string{`<p class="notice" id="members-other-version">`, `<a href="?member=older"><strong>older</strong></a>, version <code>2.4.0</code>`,
		`<strong>unsaid</strong></a>, which says no version`, `the allocator's version, <code>2.5.0</code>`, `>kept out: other version</span>`,
		`<code class="version bad" title="2.4.0">2.4.0</code>`, `<code class="version" title="2.5.0">2.5.0</code>`, `, other version</text>`, `version <code>2.5.0</code> only</span>`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	keptOut := func() int { return strings.Count(logs.String(), "its version is not the allocator's") }
	if n := keptOut(); n != 2 {
		t.Errorf("kept out logged %d times, want once for each of older and unsaid:\n%s", n, logs)
	}
	for range 4 {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		send("same", "2.5.0")
		send("older", "2.5.0")
		send("unsaid", "")
	}
	if got := effective(a); !slices.Equal(got, []string{"older", "same"}) {
		t.Errorf("members %v once older runs 2.5.0", got)
	}
	if n := keptOut(); n != 2 || !strings.Contains(logs.String(), `"msg":"a replica runs the allocator's version; it is a member again","member":"older"`) {
		t.Errorf("the return is not logged once:\n%s", logs)
	}
}

// Without --members.same-version, the default, a replica's version is
// shown and nothing else: every version is a member.
func TestAReplicaOfAnotherVersionIsAMemberByDefault(t *testing.T) {
	a, clock := membershipAllocator(t, time.Second)
	a.version = "2.5.0"
	for range 4 {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		for member, version := range map[string]string{"same": "2.5.0", "older": "2.4.0", "unsaid": ""} {
			reply, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: member, Advertise: member + ":9115", Version: version}))
			if err != nil || reply.RequiredVersion != "" {
				t.Fatalf("%s: %+v, %v", member, reply, err)
			}
		}
	}
	if got := effective(a); !slices.Equal(got, []string{"older", "same", "unsaid"}) {
		t.Errorf("members %v, want all three", got)
	}
	status := a.Status()
	if status.Members.RequiredVersion != "" {
		t.Errorf("the status requires %q", status.Members.RequiredVersion)
	}
	for _, m := range status.Members.List {
		if m.OtherVersion {
			t.Errorf("%s is said to be of another version", m.ID)
		}
	}
}

// A member that moves from one other version to another is logged again;
// one whose build also lacks a type is kept out for both, its line saying
// both; and a version too long, or with a control character, is none.
func TestAReplicaOfAnotherVersionIsLoggedForEachVersion(t *testing.T) {
	clock := newFakeClock()
	logs := testutil.CaptureLogs(t)
	a := New(nil, Options{Settle: time.Second, Clock: clock, Logger: slog.Default(), Version: "2.5.0", SameVersion: true})
	a.mu.Lock()
	a.inputs = &Inputs{Config: &model.Config{Collectors: []model.Collector{{Name: "router", Request: model.RequestConfig{Type: "gnmi"}}}}}
	a.mu.Unlock()
	for _, version := range []string{"2.4.0", "2.4.0", "2.4.1"} {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: "r", Advertise: "r:9115", Version: version, RequestTypes: []string{"http"}})); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logs.String(), "its version is not the allocator's"); n != 2 || !strings.Contains(logs.String(), `"version":"2.4.1"`) {
		t.Errorf("logged %d times, want once for each version:\n%s", n, logs)
	}
	m := a.Status().Members.List[0]
	text, tip, class := memberEdgeText(m)
	if !strings.HasSuffix(text, ", other version") || !strings.Contains(tip, "it runs 2.4.1, not the allocator's version") || !strings.Contains(tip, "its build lacks gnmi") || class != "down" {
		t.Errorf("the line says %q, %q, %q", text, tip, class)
	}
	for _, version := range []string{strings.Repeat("9", maxVersionBytes+1), "2.5.0\n"} {
		if got := keptVersion(version); got != "" {
			t.Errorf("version %q is kept as %q", version, got)
		}
	}
	if got := keptVersion("2.5.0+dirty"); got != "2.5.0+dirty" {
		t.Errorf("a version is kept as %q", got)
	}
}

// While no member of the list is live, probes go to the live members, but
// never to one kept out for its version or its build.
func TestProbesNeverGoToAMemberKeptOut(t *testing.T) {
	a, clock := membershipAllocator(t, time.Second)
	a.version, a.sameVersion = "2.5.0", true
	send := func(member, version string) {
		t.Helper()
		if _, err := a.Heartbeat(stamp(allocapi.Heartbeat{Member: member, Advertise: member + ":9115", Version: version})); err != nil {
			t.Fatal(err)
		}
	}
	for range 4 {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		send("same", "2.5.0")
		send("older", "2.4.0")
	}
	for range 4 {
		clock.Advance(allocapi.DefaultHeartbeatInterval)
		send("older", "2.4.0")
	}
	a.mu.Lock()
	got := a.routing(&ProbeJob{})
	a.mu.Unlock()
	if len(got) != 0 {
		t.Errorf("with the member list's only member gone, probes go to %v, want none", got)
	}
}
