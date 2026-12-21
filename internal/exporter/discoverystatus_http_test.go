//go:build !select_request_types || request_type_http

package exporter

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The status page lists each source of the discovered_targets entries and
// which entry made each target;
// the landing page sums it up and names the failing sources.
func TestThePagesShowTheDiscovery(t *testing.T) {
	stub := testutil.NewDNSStub(t, testutil.DNSA("node.test", "127.0.0.1"), testutil.DNSA("node.test", "127.0.0.2"))
	path := testutil.WriteFile(t, "targets.yaml", `interval: 1m
targets:
  - name: node_127_0_0_2_3A9100
    collector: text
    target: http://written.test/
discovered_targets:
  - name: node
    collector: text
    target_template: http://{{address}}/metrics
    discovery:
      - dns_sd: {names: [node.test], type: A, port: 9100, server: "`+stub.Addr+`"}
  - name: gone
    collector: text
    target_template: http://{{address}}/
    discovery:
      - dns_sd: {names: [gone.test], type: A, port: 1, server: "127.0.0.1:1", timeout: 200ms}
`)
	cfg := &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}}
	if err := config.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	file, err := config.LoadStaticTargets(path)
	if err == nil {
		err = config.ValidateStaticTargets(file)
	}
	if err == nil {
		err = config.ValidateStaticTargetsAgainst(file, cfg)
	}
	if err != nil {
		t.Fatal(err)
	}
	manager := config.NewManager(cfg, "", testutil.QuietLogger(t))
	manager.SetTargets("", file)
	server := NewServer(manager, "python3", slog.Default())
	server.logger = testutil.QuietLogger(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { manager.DiscoveryLoop(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	testutil.WaitFor(t, "node to answer and gone to fail", func() bool {
		sources, _ := manager.DiscoveryStatus()
		// And the file with what node found is in force.
		return len(sources) == 2 && sources[0].Result == "failing" && sources[1].Result == "ok" && len(config.TargetOrigins(manager.StaticTargetFile())) == 2
	})

	page := statusJSON(t, server, "/static-targets/status")
	if s := page.DiscoverySources; len(s) != 2 || s[0].Owner != "gone" || s[0].Result != "failing" || s[0].Failures == 0 ||
		s[1].Owner != "node" || s[1].Kind != "static" || s[1].Name != "dns_sd_0" || s[1].Found != 2 || s[1].RecordType != "A" || s[1].Result != "ok" || s[1].Successes == 0 || s[1].LastSuccess == "" || s[1].NextAsk == "" {
		t.Errorf("sources %+v", s)
	}
	if page.DiscoveryLeftOut != nil {
		t.Errorf("left out %q", page.DiscoveryLeftOut)
	}
	by := map[string]*config.TargetOrigin{}
	for _, row := range page.Rows {
		by[row.Name] = row.DiscoveredBy
	}
	// The written target keeps its name; the entry's of the same address
	// takes another (discovery.Name).
	if o := by["node_127_0_0_1_3A9100"]; o == nil || *o != (config.TargetOrigin{Kind: config.OriginEntry, Name: "node"}) || by["node_127_0_0_2_3A9100"] != nil || len(by) != 3 {
		t.Errorf("origins %v", by)
	}
	requireContains(t, getPage(t, server, "/static-targets/status"),
		`<section class="card" id="discovery">
<h2>Discovery</h2>`, `<span class="muted">discovered by entry</span> <a href="#discovery">node</a>`,
		`<tr id="source-node/dns_sd_0">`, "static targets of the entry <strong>node</strong><br><span class=\"muted\">2 in force</span>",
		`<code>dns_sd A node.test</code>`, "2 targets", "not yet answered", "next ask in",
		`<p class="banner error" id="discovery-failing">Discovery is failing: <code>gone/dns_sd_0</code>.`)

	landing := getPage(t, server, "/")
	// The landing page's tile opens the sources; a failing one is a
	// banner above the cards.
	requireContains(t, landing,
		`<a class="tile link" id="discovery" href="static-targets/status#discovery" title="Each discovery source and rule"><span class="label">Discovered targets</span><span class="value"><span class="dot error" aria-hidden="true"></span> 2</span><span class="sub"><span class="bad">1 failing</span></span></a>`,
		`<p class="banner error" id="discovery-failing">Discovery failing: <code>gone/dns_sd_0</code>. <a href="static-targets/status#discovery">See the sources</a>.</p>`)
	if strings.Contains(landing, "left out") {
		t.Error("the landing page says something was left out")
	}
}

// A file that discovers nothing has no discovery on either page.
func TestThePagesLeaveOutAbsentDiscovery(t *testing.T) {
	server := staticServerFromFiles(t, t.TempDir(), "collectors:\n  - name: text\n    request: {type: http}\n    transform: {type: regex}\n    metrics: [{name: v, expression: 'v=(\\d+)'}]\n",
		"interval: 1m\ntargets:\n  - name: a\n    collector: text\n    target: http://a.test/\n")
	if strings.Contains(getPage(t, server, "/"), "<h2>Discovery</h2>") || strings.Contains(getPage(t, server, "/static-targets/status"), `id="discovery"`) {
		t.Error("a page shows discovery of a file without it")
	}
	if page := statusJSON(t, server, "/static-targets/status"); page.Rows[0].DiscoveredBy != nil || page.DiscoverySources != nil {
		t.Errorf("%+v", page)
	}
}
