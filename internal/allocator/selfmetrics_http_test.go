//go:build !select_request_types || request_type_http

package allocator

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The self-metrics file switches each group of /metrics: a group it leaves
// out is on, core has no switch, the runtime group appends the go_ and
// process_ series the command gives, and the otlp group is there only while
// the metrics are sent over OTLP.
func TestTheSelfMetricsFileSwitchesTheGroupsOfTheMetrics(t *testing.T) {
	runtime := func(b []byte) []byte { return append(b, "# TYPE go_goroutines gauge\ngo_goroutines 7\n"...) }
	in := func() *Inputs { return mustLoad(t, writeInputs(t, testConfig, "", "")) }
	all := metricsOf(t, New(in(), Options{RuntimeMetrics: runtime}))
	for _, want := range []string{"pue_allocator_members ", "pue_allocator_targets{", "pue_allocator_discovered_targets", "go_goroutines 7\n"} {
		if !strings.Contains(all, want) {
			t.Errorf("with every group at its default the metrics lack %q", want)
		}
	}
	if strings.Contains(all, "pue_allocator_otlp_") {
		t.Error("the otlp group is published without an OTLP export")
	}
	cfg, err := ParseSelfMetrics([]byte("groups: {allocation: false, discovery: false, runtime: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	some := metricsOf(t, New(in(), Options{RuntimeMetrics: runtime, SelfMetrics: cfg}))
	for _, gone := range []string{"pue_allocator_targets{", "pue_allocator_assigned", "pue_allocator_discovered_targets", "go_goroutines"} {
		if strings.Contains(some, gone) {
			t.Errorf("with allocation, discovery and runtime off the metrics still have %q", gone)
		}
	}
	if !strings.Contains(some, "pue_allocator_members ") || !strings.Contains(some, "pue_allocator_reloads_total") {
		t.Error("the core group is not published with the other groups off")
	}

	cfg, err = ParseSelfMetrics([]byte("otlp: {enabled: true, endpoint: http://127.0.0.1:4318/v1/metrics}\n"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	status := func() OTLPExportStatus {
		return OTLPExportStatus{Successes: 3, Failures: 1, Points: 120, LastSuccess: at, LastAttempt: at}
	}
	sent := metricsOf(t, New(in(), Options{SelfMetrics: cfg, OTLPStatus: status}))
	for _, want := range []string{
		"pue_allocator_otlp_exports_total{result=\"failure\"} 1\npue_allocator_otlp_exports_total{result=\"success\"} 3\n",
		"pue_allocator_otlp_points_sent_total 120\n",
		"pue_allocator_otlp_last_export_success_timestamp_seconds 1797847200\n",
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("with an OTLP export the metrics lack %q", want)
		}
	}
}

// The file's otlp block is the exporter's, checked and defaulted as the
// configuration's, for the metrics alone; its keys are checked.
func TestTheSelfMetricsFileIsChecked(t *testing.T) {
	cfg, err := ParseSelfMetrics([]byte("otlp:\n  enabled: true\n  endpoint: http://collector:4318/v1/metrics\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OTLP.ServiceName != DefaultOTLPServiceName || cfg.OTLP.Interval != model.Duration(30*time.Second) || cfg.OTLP.Compression != model.OTLPCompressionGzip {
		t.Errorf("the otlp block's defaults are service %q, interval %s, compression %q", cfg.OTLP.ServiceName, time.Duration(cfg.OTLP.Interval), cfg.OTLP.Compression)
	}
	if empty, err := ParseSelfMetrics(nil); err != nil || empty.OTLP.Enabled {
		t.Errorf("an empty file gives %+v, %v; want every group at its default and no export", empty, err)
	}
	for text, want := range map[string]string{
		"groups: {runtme: false}\n": "field runtme not found",
		"otlp: {enabled: true, endpoint: http://c:4318/v1/metrics, logs: {enabled: true}}\n":  "the Target Allocator sends its metrics alone",
		"otlp: {enabled: true, endpoint: http://c:4318/v1/metrics, probe_attributes: true}\n": "makes no probes",
		"otlp: {enabled: true}\n": "otlp.endpoint is required",
	} {
		if _, err := ParseSelfMetrics([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q gives %v, want an error with %q", text, err, want)
		}
	}
}

// Each instance's export names its instance, unless the file does, so the
// instances of a cluster, reading one file, send their series apart.
func TestEachInstanceExportsUnderItsOwnID(t *testing.T) {
	cfg := model.OTLPConfig{ResourceAttributes: map[string]string{"deployment.environment": "prod"}}
	got := OTLPResource(cfg, "abc")
	if got.ResourceAttributes["service.instance.id"] != "abc" || got.ResourceAttributes["deployment.environment"] != "prod" {
		t.Errorf("the resource is %v", got.ResourceAttributes)
	}
	if _, set := cfg.ResourceAttributes["service.instance.id"]; set {
		t.Error("OTLPResource changed the file's own attributes")
	}
	cfg.ResourceAttributes["service.instance.id"] = "mine"
	if got := OTLPResource(cfg, "abc"); got.ResourceAttributes["service.instance.id"] != "mine" {
		t.Error("the file's own service.instance.id was replaced")
	}
}

// The status page's Self-metrics show, read only, each group on or off
// and why, and the OTLP export's numbers; the explanation is behind their
// heading's ⓘ.
func TestTheStatusPageShowsTheSelfMetricGroups(t *testing.T) {
	cfg, err := ParseSelfMetrics([]byte("groups: {discovery: false}\notlp: {enabled: true, endpoint: http://127.0.0.1:4318/v1/metrics, interval: 10s}\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := New(mustLoad(t, writeInputs(t, testConfig, "", "")), Options{SelfMetrics: cfg, SelfMetricsFile: "self.yaml",
		OTLPStatus: func() OTLPExportStatus { return OTLPExportStatus{Successes: 2, Points: 80} }})
	page := ask(a.Handler(""), "/", "").Body.String()
	requireIn(t, page, `<details class="sec" id="self-metrics">`, `<span class="count">4 of 6 groups, OTLP every 10s</span>`, "<p data-help", "Read only: this shows",
		"4 of 6 groups published at <a href=\"metrics\">/metrics</a> and over OTLP every 10s, as <code>pue-allocator</code>.",
		`<li><code>core</code><span class="pill ok">on</span><span class="how">always</span></li>`,
		`<li><code>allocation</code><span class="pill ok">on</span></li>`,
		`<li><code>discovery</code><span class="pill disabled">off</span><span class="how">set</span></li>`,
		`<li><code>peers</code><span class="pill disabled">off</span><span class="how">not in use</span></li>`,
		"<p class=\"otlp\">OTLP: <span class=\"muted\">no export yet</span> · 2 ok · 0 failed · 80 points</p>")
	st := a.Status().SelfMetrics
	if st == nil || st.GroupsOn != 4 || st.File != "self.yaml" || st.OTLP == nil || st.OTLP.IntervalSeconds != 10 {
		t.Errorf("/v1/status's self_metrics is %+v", st)
	}
}

// A follower takes the leader's discovered targets from its snapshot and
// asks no discovery source itself, and publishes neither the allocation nor
// the discovery group, so its card leaves them out and says why; the
// leader's keeps them. When the follower comes to lead, its card has them
// again.
func TestAFollowersSelfMetricsCardLeavesDiscoveryOut(t *testing.T) {
	pa, pb := writeInputs(t, testConfig, "", ""), writeInputs(t, testConfig, "", "")
	ca, cb := newPeerInstance(t, pa, nil), newPeerInstance(t, pb, nil)
	leader, follower := sortedPair(ca, cb)
	usePeers(leader, follower)
	leader.round()
	follower.round()
	names := func(c *peerInstance) []string {
		var out []string
		for _, g := range c.a.Status().SelfMetrics.Groups {
			out = append(out, g.Name)
		}
		return out
	}
	if got := names(leader); !slices.Contains(got, SelfMetricsDiscovery) {
		t.Errorf("the leader's card has the groups %v, without discovery", got)
	}
	if got := names(follower); !slices.Equal(got, []string{SelfMetricsCore, SelfMetricsPeers, SelfMetricsRuntime, SelfMetricsOTLP}) {
		t.Errorf("the follower's card has the groups %v, want core, peers, runtime and otlp", got)
	}
	page := ask(follower.a.Handler(""), "/", "").Body.String()
	for _, group := range []string{"discovery", "allocation"} {
		if strings.Contains(page, "<li><code>"+group+"</code>") {
			t.Errorf("the follower's status page shows the %s group", group)
		}
	}
	requireIn(t, page, `<p data-help="self-metrics-heading" id="self-metrics-follower">As a follower, this instance publishes its own series alone`, `<span class="muted">allocation and discovery: the leader's</span>`)
	if strings.Contains(ask(leader.a.Handler(""), "/", "").Body.String(), `id="self-metrics-follower"`) {
		t.Error("the leader's card says it follows")
	}
	follower.leaderGone(t, leader.addr)
	leader.failPeer.Store(true)
	for range DefaultPeerFailureThreshold {
		follower.round()
	}
	if got := names(follower); !slices.Contains(got, SelfMetricsAllocation) || !slices.Contains(got, SelfMetricsDiscovery) {
		t.Errorf("the follower that came to lead has the groups %v", got)
	}
}

// A follower's Allocator instances card counts its failed snapshot fetches and peer
// checks in a sentence, and does not break an instance's address inside its
// port.
func TestAFollowersInstancesCardCountsItsFailures(t *testing.T) {
	pa, pb := writeInputs(t, testConfig, "", ""), writeInputs(t, testConfig, "", "")
	ca, cb := newPeerInstance(t, pa, nil), newPeerInstance(t, pb, nil)
	leader, follower := sortedPair(ca, cb)
	usePeers(leader, follower)
	leader.round()
	follower.round()
	page := ask(follower.a.Handler(""), "/", "").Body.String()
	requireIn(t, page, "<p class=\"summary\">2 live, 2 needed · 0 leader changes · 0 failed checks · checked every 2s</p>", " · 0 failed fetches · ", `<td class="id"><span class="addr">`, "td.id .addr { white-space: nowrap; }")
}
