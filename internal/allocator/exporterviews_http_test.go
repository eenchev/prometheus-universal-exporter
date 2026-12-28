//go:build !select_request_types || request_type_http

package allocator

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

const chainConfig = `collectors:
  - name: builds
    request:
      type: http
      path: /api/json
      extract: {id: {json: .id}}
      then:
        - {name: detail, path: "/build/{{chain.id}}"}
    transform: {type: jq}
    metrics:
      - {name: v, expression: .value}
`

// askedOf heartbeats as member and returns the heartbeat, and the digests of
// the views the allocator says it has, nil when it does not ask for them.
func askedOf(t *testing.T, a *Allocator, member string) (allocapi.Heartbeat, map[string]string) {
	t.Helper()
	hb := stamp(allocapi.Heartbeat{Member: member, Advertise: advertiseOf(member), StaticTargetsPath: "/static-targets"})
	reply, err := a.Heartbeat(hb)
	if err != nil {
		t.Fatal(err)
	}
	return hb, reply.Views
}

// postParts heartbeats as member and posts parts, as an exporter does.
func postParts(t *testing.T, a *Allocator, member string, parts map[string]any) {
	t.Helper()
	hb, held := askedOf(t, a, member)
	v := allocapi.Views{Member: member, Instance: hb.Instance, Sequence: hb.Sequence, Parts: map[string]allocapi.ViewPart{}}
	for name, value := range parts {
		part, err := allocapi.PackPart(value, held[name])
		if err != nil {
			t.Fatal(err)
		}
		v.Parts[name] = part
	}
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if rec := postViews(a, body); rec.Code != http.StatusNoContent {
		t.Fatalf("the post is answered %d: %s", rec.Code, rec.Body)
	}
}

func postViews(a *Allocator, body []byte) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	a.Handler("").ServeHTTP(rec, httptest.NewRequest(http.MethodPost, allocapi.ViewsPath, bytes.NewReader(body)))
	return rec
}

func tripOf(at time.Time, target string, failed bool) allocapi.ChainTrips {
	class := "ok"
	if failed {
		class = "failed"
	}
	return allocapi.ChainTrips{Trips: []allocapi.ChainTrip{{Collector: "builds", At: at.UTC().Format(time.RFC3339), Target: target, Requests: 2, Failed: failed,
		Blocks: []allocapi.ChainBlock{{Class: class, Lines: []string{"first  GET /api/json <b>"}}}}}}
}

// The leader's page has the last trip of a chained collector on every
// exporter, those that failed first, and names the exporters that have not
// told theirs.
func TestTheAllocatorShowsTheChainedCollectorsOfEveryExporter(t *testing.T) {
	a, clock := settledAllocator(t, mustLoad(t, writeInputs(t, chainConfig, "", "")), "r1", "r2", "r3")
	h := a.Handler("")
	page := func(path string) string {
		t.Helper()
		rec := ask(h, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s answered %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	for _, path := range []string{"/", EndpointsPath} {
		if !strings.Contains(page(path), `<a href="./?view=chains">Chained collectors</a>`) {
			t.Errorf("%s does not link the page", path)
		}
	}
	now := clock.Now()
	postParts(t, a, "r1", map[string]any{allocapi.ChainsPart: tripOf(now, "http://one", false)})
	postParts(t, a, "r2", map[string]any{allocapi.ChainsPart: tripOf(now.Add(-time.Minute), "http://two", true)})
	html := page("/?view=chains")
	for _, want := range []string{"<title>Chained collectors · PUE Target Allocator</title>", `<a href="./?view=chains" aria-current="page">`, `id="chain-builds"`,
		`id="trip-builds/r2" open>`, `id="trip-builds/r1">`, "GET /api/json &lt;b&gt;", `id="unreported">Not reported yet by <a href="?member=r3">r3</a>`, "http://r1:9115/static-targets/status", `href="v1/status?view=chains"`} {
		if !strings.Contains(html, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	v := statusViewOf[ViewStatus](t, h, "view=chains", "")
	if len(v.Chains) != 1 || !v.Chains[0].Failed || len(v.Chains[0].Trips) != 2 || v.Chains[0].Trips[0].Member != "r2" || v.Chains[0].Trips[1].Target != "http://one" || len(v.Unreported) != 1 {
		t.Errorf("the JSON is %+v", v)
	}
	// A trip that ended by a clock that is ahead is not one to come, the
	// trips keep their order, and what reads as a credential is masked.
	postParts(t, a, "r1", map[string]any{allocapi.ChainsPart: tripOf(now.Add(time.Minute), "http://user:hunter2@one", true)})
	html = page("/?view=chains")
	if strings.Contains(html, "in 1m") || strings.Contains(html, "hunter2") {
		t.Error("the page shows a trip to come, or a password")
	}
	if v := statusViewOf[ViewStatus](t, h, "view=chains", ""); v.Members != 3 || v.Chains[0].Trips[0].Member != "r1" {
		t.Errorf("the trips are not by name: %+v", v)
	}
	postParts(t, a, "r1", map[string]any{allocapi.ChainsPart: tripOf(now, "http://one", false)})
	// What did not change is not sent again, and stays.
	postParts(t, a, "r1", map[string]any{allocapi.ChainsPart: tripOf(now, "http://one", false)})
	if _, held := askedOf(t, a, "r1"); len(held) != 1 {
		t.Errorf("the allocator says it has %v", held)
	}
	if v := statusViewOf[ViewStatus](t, h, "view=chains", ""); len(v.Chains[0].Trips) != 2 {
		t.Errorf("an unchanged part is lost: %+v", v)
	}
	// A restarted exporter has none until it tells them again.
	if _, err := a.Heartbeat(allocapi.Heartbeat{Member: "r2", Advertise: "r2:9115", Instance: "another", Sequence: 1}); err != nil {
		t.Fatal(err)
	}
	if v := statusViewOf[ViewStatus](t, h, "view=chains", ""); len(v.Chains[0].Trips) != 1 || len(v.Unreported) != 2 {
		t.Errorf("after a restart: %+v", v)
	}
}

// Without a chained collector the allocator links no such page, asks for
// nothing, and a page left open says so.
func TestTheAllocatorWithoutSuchCollectorsShowsNoView(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, testConfig, "", "")), "r1")
	h := a.Handler("")
	if strings.Contains(ask(h, "/", "").Body.String(), "?view=") {
		t.Error("the sidebar links a view that no collector has")
	}
	if _, held := askedOf(t, a, "r1"); held != nil {
		t.Errorf("the allocator asks for views: %v", held)
	}
	for _, view := range []string{"chains", "gcpmonitoring", "nonsense", ""} {
		if !strings.Contains(ask(h, "/?view="+view, "").Body.String(), `id="no-view"`) {
			t.Errorf("the page of %q does not say that nothing has it", view)
		}
	}
	if rec := ask(h, StatusPath+"?view=chains", ""); rec.Code != http.StatusNotFound {
		t.Errorf("the JSON is answered %d", rec.Code)
	}
}

// Before the member list has an exporter the page says so.
func TestAViewWithoutMembersSaysSo(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, chainConfig, "", "")))
	if !strings.Contains(ask(a.Handler(""), "/?view=chains", "").Body.String(), `id="no-members"`) {
		t.Error("the page does not say that there is no exporter")
	}
}

// A follower links no such page, asks for nothing, and names the leader.
func TestAFollowerLeavesTheViewsToTheLeader(t *testing.T) {
	leader, follower, _ := leaderAndFollower(t)
	views := mustLoad(t, writeInputs(t, chainConfig, "", "")).views
	for _, i := range []*peerInstance{leader, follower} {
		i.a.mu.Lock()
		i.a.inputs.views = views
		i.a.mu.Unlock()
	}
	if _, held := askedOf(t, leader.a, "r1"); held == nil {
		t.Error("the leader does not ask for the views")
	}
	if _, held := askedOf(t, follower.a, "r1"); held != nil {
		t.Error("the follower asks for the views")
	}
	h := follower.a.Handler("")
	if strings.Contains(ask(h, "/", "").Body.String(), "?view=") {
		t.Error("the follower links the page")
	}
	if v := statusViewOf[ViewStatus](t, h, "view=chains", ""); !v.Partial || v.Leader != leader.addr.String() {
		t.Errorf("the follower's view is %+v", v)
	}
	if !strings.Contains(ask(h, "/?view=chains", "").Body.String(), "This instance follows the leader") {
		t.Error("the follower's page does not name the leader")
	}
}

func TestViewsThatNoExporterPostsAreRefused(t *testing.T) {
	a, _ := settledAllocator(t, mustLoad(t, writeInputs(t, chainConfig, "", "")), "r1")
	for body, want := range map[string]int{
		"nonsense": http.StatusBadRequest,
		"{}":       http.StatusBadRequest,
		`{"member":"r1","instance":"i","sequence":1,"parts":{"chains":{"digest":""}}}`: http.StatusBadRequest,
		// Of another process than the member's: dropped.
		`{"member":"r1","instance":"other","sequence":99,"parts":{}}`: http.StatusNoContent,
		`"` + strings.Repeat("a", allocapi.MaxViewsBytes) + `"`:       http.StatusRequestEntityTooLarge,
	} {
		if rec := postViews(a, []byte(body)); rec.Code != want {
			t.Errorf("%.60s is answered %d, want %d", body, rec.Code, want)
		}
	}
	if v, _ := a.View("chains"); len(v.Unreported) != 1 {
		t.Errorf("the views of another process are taken: %+v", v)
	}
}
