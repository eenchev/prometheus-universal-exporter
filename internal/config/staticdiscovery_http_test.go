//go:build !select_request_types || request_type_http

package config

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"gopkg.in/yaml.v3"
)

// discoveringTargets is a static target file of one written target and an
// entry of two dns_sd sources asking server, the second of A records.
func discoveringTargets(server string) string {
	return `interval: 1m
targets:
  - name: ta
    collector: a
    target: http://a.invalid
discovered_targets:
  - name: node
    collector: a
    target_template: http://{{address}}/metrics
    interval: 30s
    labels:
      team: infra
    discovery:
      - dns_sd:
          names: [_metrics._tcp.nodes.test]
          server: ` + server + `
          refresh_interval: 1s
        labels:
          service: __meta_dns_name
      - name: legacy
        dns_sd:
          names: [legacy.nodes.test]
          type: A
          port: 9100
          server: ` + server + `
          refresh_interval: 1s
`
}

// targetNames are the names and targets of f's targets.
func targetNames(f *model.StaticTargetFile) []string {
	var out []string
	for _, t := range f.Targets {
		out = append(out, t.Name+" "+t.Target)
	}
	return out
}

// A static target file's discovered_targets entry of dns_sd sources is read
// by the exporter: its sources named, the first by its kind and place, and
// the entry checked as a target at a sample address, with the file's
// interval under its own. A file of entries alone needs no targets.
func TestTheExporterReadsADNSSDEntry(t *testing.T) {
	f, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", discoveringTargets("127.0.0.1:53")))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Targets) != 1 || f.Written != 1 || len(f.Discovered) != 1 {
		t.Fatalf("targets %v, written %d, entries %d", targetNames(f), f.Written, len(f.Discovered))
	}
	e := f.Discovered[0]
	if e.Name != "node" || e.Sources[0].Name != "dns_sd_0" || e.Sources[1].Name != "legacy" || e.Sources[0].DNSSD.Type != "SRV" || e.Sample.Target != "http://192.0.2.1:9100/metrics" || e.Sample.Interval != model.Duration(30*time.Second) || e.Sample.Labels["team"] != "infra" {
		t.Errorf("entry %+v", e)
	}
	cfg := loadText(t, oneCollector)
	if err := ValidateStaticTargetsAgainst(f, cfg); err != nil {
		t.Errorf("against the configuration: %v", err)
	}
	alone, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", "interval: 1m\n"+discoveringTargets("127.0.0.1:53")[strings.Index(discoveringTargets(""), "discovered_targets:"):]))
	if err == nil {
		err = ValidateStaticTargets(alone)
	}
	if err != nil || len(alone.Targets) != 0 || len(alone.Discovered) != 1 {
		t.Errorf("a file of entries alone: %v, %+v", err, alone)
	}
}

// loadText is the configuration of text.
func loadText(t *testing.T, text string) *model.Config {
	t.Helper()
	cfg, err := Load(testutil.WriteFile(t, "config.yaml", text))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// What an entry may not be is refused when the file loads, or, for what
// needs the configuration, when it is checked against it.
func TestADNSSDEntryIsChecked(t *testing.T) {
	base := discoveringTargets("127.0.0.1:53")
	// without is base cut before the entry's discovery, and entry the entry
	// alone.
	without, _, _ := strings.Cut(base, "    discovery:")
	_, entry, _ := strings.Cut(base, "discovered_targets:\n")
	for want, text := range map[string]string{
		"has no discovery":                                            without,
		"discovery must not be empty":                                 without + "    discovery: []\n",
		"must set exactly one of file_sd, http_sd":                    without + "    discovery:\n      - name: x\n",
		`entry "node" is defined twice`:                               base + entry,
		`begins with entry "node"'s name and _`:                       base + strings.Replace(entry, "  - name: node", "  - name: node_eu", 1),
		"target is set, but an entry's targets":                       strings.Replace(base, "    target_template:", "    target: http://x.invalid\n    target_template:", 1),
		"weight is read by the target allocator":                      strings.Replace(base, "    interval: 30s", "    weight: 2", 1),
		"has no {{address}}":                                          strings.Replace(base, "http://{{address}}/metrics", "http://fixed/metrics", 1),
		"dns_sd.port is set for type SRV":                             strings.Replace(base, "          names: [_metrics._tcp.nodes.test]", "          names: [_metrics._tcp.nodes.test]\n          port: 80", 1),
		`labels sets "__x"`:                                           strings.Replace(base, "          service: __meta_dns_name", "          __x: __meta_dns_name", 1),
		"refresh_interval 500ms is under the least":                   strings.Replace(base, "refresh_interval: 1s", "refresh_interval: 500ms", 1),
		"line 7: name is written true, which YAML reads as a boolean": strings.Replace(base, "  - name: node", "  - name: true", 1),
		"line 18: a source has no key refresh; it has name, labels, max_targets and one of file_sd": strings.Replace(base, "        labels:\n          service", "        refresh: 1s\n        labels:\n          service", 1),
		"line 17: dns_sd has no key ports": strings.Replace(base, "          refresh_interval: 1s\n        labels:", "          ports: 1\n        labels:", 1),
	} {
		_, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", text))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	// An http collector needs a URL: without a template, the address is no
	// target of it, which the check against the configuration says.
	f, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", strings.Replace(base, "    target_template: http://{{address}}/metrics\n", "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateStaticTargetsAgainst(f, loadText(t, oneCollector)); err == nil || !strings.Contains(err.Error(), `discovered_targets entry "node", checked with the address 192.0.2.1:9100 in place of a discovered one: target "node":`) {
		t.Errorf("an entry its collector refuses: %v", err)
	}
}

// The targets an entry makes of what its sources found come after the
// file's own: named <entry>_<address>, or the address's digest when the file
// writes that name; with the entry's target, its labels over the source's
// (none starting with __), and its other keys; an address two sources give
// taken once, from the first; and one the checks refuse left out, saying
// why.
func TestAnEntryMakesTargetsOfWhatItsSourcesFound(t *testing.T) {
	f, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", strings.Replace(discoveringTargets("127.0.0.1:53"), "  - name: ta\n", "  - name: node_10_0_0_2_3A9100\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	e := &f.Discovered[0]
	found := map[string][]discovery.Target{
		discoverySourceKey(e, &e.Sources[0]): {
			{Address: "10.0.0.1:9100", Labels: map[string]string{"service": "_metrics._tcp.nodes.test", "team": "web", "__meta_dns_name": "_metrics._tcp.nodes.test"}},
			{Address: "10.0.0.2:9100"},
			{Address: "bad host:9100"},
		},
		discoverySourceKey(e, &e.Sources[1]): {{Address: "10.0.0.1:9100", Labels: map[string]string{"other": "x"}}},
	}
	out, skipped, _ := expandDiscovered(f, found, loadText(t, oneCollector), discoveryChecks{})
	names := targetNames(out)
	want := []string{"node_10_0_0_2_3A9100 http://a.invalid", "node_10_0_0_1_3A9100 http://10.0.0.1:9100/metrics", "node_" + discovery.HashedAddress("10.0.0.2:9100") + " http://10.0.0.2:9100/metrics"}
	if !slices.Equal(names, want) {
		t.Errorf("targets %q, want %q", names, want)
	}
	if one := out.Targets[1]; one.Labels["team"] != "infra" || one.Labels["service"] != "_metrics._tcp.nodes.test" || one.Labels["other"] != "" || one.Interval != model.Duration(30*time.Second) || len(one.Labels) != 2 {
		t.Errorf("target %+v", one)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], `discovered_targets entry "node": target "http://bad host:9100/metrics" from bad host:9100:`) {
		t.Errorf("skipped %q", skipped)
	}
	if out.Written != 1 || len(f.Targets) != 1 {
		t.Errorf("the file read is changed: %d written, %d targets", out.Written, len(f.Targets))
	}
}

// Many discovered targets are checked together, and come out as when each is
// checked on its own: the same targets, in the same order, and the same words
// for each that is refused.
func TestTargetsCheckedTogetherAreAsCheckedAlone(t *testing.T) {
	f, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", discoveringTargets("127.0.0.1:53")))
	if err != nil {
		t.Fatal(err)
	}
	e, c := &f.Discovered[0], loadText(t, oneCollector)
	var list []discovery.Target
	for i := range 2*DiscoveredTogether + 40 {
		address := fmt.Sprintf("10.0.%d.%d:9100", i/250, i%250)
		if i == DiscoveredTogether+3 {
			address = "bad host:9100"
		}
		list = append(list, discovery.Target{Address: address, Labels: map[string]string{"rack": "yes", "note": "a: 'b'\n#c", "n": strconv.Itoa(i)}})
	}
	found := map[string][]discovery.Target{discoverySourceKey(e, &e.Sources[0]): list}
	out, skipped, checks := expandDiscovered(f, found, c, discoveryChecks{})
	head := mappingOf(e.Head)
	alone := discoveryChecks{config: c, targets: map[string]discoveryCheck{}}
	candidates := discoveredCandidates(e, mappingOf(e.Keys), found, nil)
	for _, d := range candidates {
		target, err := CheckDiscoveredTarget(head, d.node)
		if err == nil {
			err = checkTargetsAgainst([]model.StaticTarget{*target}, c)
		}
		alone.targets[d.text] = discoveryCheck{target: target, err: err}
	}
	want, wantSkipped, _ := expandDiscovered(f, found, c, alone)
	if len(out.Targets) != len(f.Targets)+len(list)-1 || !reflect.DeepEqual(out.Targets, want.Targets) {
		t.Errorf("%d targets checked together differ from the %d checked alone", len(out.Targets), len(want.Targets))
	}
	if len(skipped) != 1 || !slices.Equal(skipped, wantSkipped) {
		t.Errorf("skipped %q, want %q", skipped, wantSkipped)
	}
	if good := checkCandidates(head, candidates, nil, c); len(good) != DiscoveredTogether+40 {
		t.Errorf("%d targets were found good together, want those of the two files without the refused one", len(good))
	}
	if left := checkCandidates(head, candidates, checks.targets, c); len(left) != 0 {
		t.Errorf("%d targets checked before were checked again", len(left))
	}
}

// The manager asks the sources of the file in force and puts the targets
// they find in force beside the file's own, without counting a reload; a
// change of the records changes them; a failure keeps the last answer and
// is counted; a reload of the file that keeps a source keeps what it found
// at once. The sources are in the self-metrics.
func TestTheManagerPutsTheDiscoveredTargetsInForce(t *testing.T) {
	stub := testutil.NewDNSStub(t,
		testutil.DNSSRV("_metrics._tcp.nodes.test", 0, 0, 9100, "node-a.test"),
		testutil.DNSA("legacy.nodes.test", "10.0.0.9"),
	)
	p := newPair(t, oneCollector, discoveringTargets(stub.Addr))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.manager.DiscoveryLoop(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor := func(want ...string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !slices.Equal(targetNames(p.manager.StaticTargetFile()), want) {
			if time.Now().After(deadline) {
				t.Fatalf("targets %q, want %q", targetNames(p.manager.StaticTargetFile()), want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFor("ta http://a.invalid", "node_node_2Da_test_3A9100 http://node-a.test:9100/metrics", "node_10_0_0_9_3A9100 http://10.0.0.9:9100/metrics")
	if successes, _ := p.reloads(ReloadFileStaticTargets); successes != 0 {
		t.Errorf("a discovery counted %d reloads", successes)
	}
	stub.SetRecords(testutil.DNSSRV("_metrics._tcp.nodes.test", 0, 0, 9200, "node-b.test"), testutil.DNSA("legacy.nodes.test", "10.0.0.9"))
	waitFor("ta http://a.invalid", "node_node_2Db_test_3A9200 http://node-b.test:9200/metrics", "node_10_0_0_9_3A9100 http://10.0.0.9:9100/metrics")
	stub.SetRcode(2) // SERVFAIL
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(metricsText(p.manager.DiscoveryMetrics()), `http_exporter_discovery_refreshes_total{entry="node",result="failure",source="dns_sd_0"} 1`) {
		if time.Now().After(deadline) {
			t.Fatalf("no failure counted: %s", metricsText(p.manager.DiscoveryMetrics()))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := targetNames(p.manager.StaticTargetFile()); len(got) != 3 {
		t.Errorf("a failure changed the targets: %q", got)
	}
	text := metricsText(p.manager.DiscoveryMetrics())
	for _, want := range []string{`http_exporter_discovery_targets{entry="node",source="dns_sd_0"} 1`, `http_exporter_discovery_targets{entry="node",source="legacy"} 1`, `http_exporter_discovery_last_success_timestamp_seconds{entry="node",source="legacy"}`} {
		if !strings.Contains(text, want) {
			t.Errorf("no %s in\n%s", want, text)
		}
	}
	// A reload of the file that keeps the sources keeps their targets.
	p.write(t, p.targetsAt, strings.Replace(discoveringTargets(stub.Addr), "  - name: ta\n", "  - name: tb\n", 1))
	if err := p.manager.Reload(ReloadTriggerSignal); err != nil {
		t.Fatal(err)
	}
	if got := targetNames(p.manager.StaticTargetFile()); len(got) != 3 || got[0] != "tb http://a.invalid" {
		t.Errorf("after a reload that keeps the sources: %q", got)
	}
	// One that changes a source's settings, while the name server fails,
	// starts the source with what it found under its old settings, as the
	// allocator does: its targets stay until it answers itself.
	changed := strings.Replace(discoveringTargets(stub.Addr), "  - name: ta\n", "  - name: tb\n", 1)
	changed = strings.Replace(changed, "          refresh_interval: 1s\n", "          refresh_interval: 2s\n", 1)
	p.write(t, p.targetsAt, changed)
	if err := p.manager.Reload(ReloadTriggerSignal); err != nil {
		t.Fatal(err)
	}
	if got := targetNames(p.manager.StaticTargetFile()); len(got) != 3 {
		t.Errorf("after a reload that changes a failing source's settings: %q", got)
	}
	if text := metricsText(p.manager.DiscoveryMetrics()); !strings.Contains(text, `http_exporter_discovery_targets{entry="node",source="dns_sd_0"} 1`) {
		t.Errorf("the changed source holds nothing:\n%s", text)
	}
}

// The exporter asks every kind of source the allocator asks: a file_sd
// source's files, named relative to the static target file, make targets
// as a dns_sd source's records do.
func TestTheManagerAsksAFileSDSource(t *testing.T) {
	p := newPair(t, oneCollector, `interval: 1m
discovered_targets:
  - name: node
    collector: a
    target_template: http://{{address}}/metrics
    discovery:
      - file_sd:
          files: [sd/*.json]
          refresh_interval: 1s
        labels:
          rack: rack
`)
	dir := filepath.Join(filepath.Dir(p.targetsAt), "sd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteIn(t, dir, "nodes.json", `[{"targets": ["10.0.0.7:9100"], "labels": {"rack": "r1"}}]`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.manager.DiscoveryLoop(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(10 * time.Second)
	for {
		f := p.manager.StaticTargetFile()
		if got := targetNames(f); slices.Equal(got, []string{"node_10_0_0_7_3A9100 http://10.0.0.7:9100/metrics"}) {
			if f.Targets[0].Labels["rack"] != "r1" {
				t.Errorf("labels %v", f.Targets[0].Labels)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("targets %q", targetNames(p.manager.StaticTargetFile()))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if text := metricsText(p.manager.DiscoveryMetrics()); !strings.Contains(text, `http_exporter_discovery_targets{entry="node",source="file_sd_0"} 1`) {
		t.Errorf("no source in\n%s", text)
	}
}

// A source whose name server refuses every question fails with another
// port in its error each time, and is logged once while it fails the same
// way; the status shows its last error.
func TestASourceFailingTheSameWayIsLoggedOnce(t *testing.T) {
	server := testutil.ClosedUDPPort(t)
	p := newPair(t, oneCollector, discoveringTargets(server))
	var logs bytes.Buffer
	var mu sync.Mutex
	p.manager.logger = slog.New(slog.NewJSONHandler(&lockedWriter{w: &logs, mu: &mu}, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.manager.DiscoveryLoop(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(metricsText(p.manager.DiscoveryMetrics()), `http_exporter_discovery_refreshes_total{entry="node",result="failure",source="legacy"} 3`) {
		if time.Now().After(deadline) {
			t.Fatalf("not three failures: %s", metricsText(p.manager.DiscoveryMetrics()))
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	text := logs.String()
	mu.Unlock()
	if !strings.Contains(text, "->"+server+": read: connection refused") {
		t.Skipf("the lookups failed otherwise than in a refused exchange:\n%s", text)
	}
	if n := strings.Count(text, `"source":"legacy"`); n != 1 {
		t.Errorf("the source legacy was logged %d times, want once:\n%s", n, text)
	}
	sources, _ := p.manager.DiscoveryStatus()
	for _, s := range sources {
		if s.Name == "legacy" && (s.Result != "failing" || !strings.Contains(s.Error, "->"+server)) {
			t.Errorf("the status shows %s, %q", s.Result, s.Error)
		}
	}
}

// lockedWriter writes to w under mu.
type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// metricsText is metrics one a line, name{labels} value, labels sorted.
func metricsText(metrics []model.Metric) string {
	var b strings.Builder
	for _, m := range metrics {
		labels := make([]string, 0, len(m.Labels))
		for _, name := range model.SortedKeys(m.Labels) {
			labels = append(labels, fmt.Sprintf("%s=%q", name, m.Labels[name]))
		}
		fmt.Fprintf(&b, "%s{%s} %s\n", m.Name, strings.Join(labels, ","), strconv.FormatFloat(m.Value, 'f', -1, 64))
	}
	return b.String()
}

// A file with discovered_targets reports a mistake in the rest of it at the
// line it is on, wherever the entries are, and an alias of an anchor reads
// as the anchor does, between the entries and the written targets either
// way.
func TestAFileWithEntriesReportsMistakesAtTheirLines(t *testing.T) {
	const entriesFirst = `interval: 1m
discovered_targets:
  - name: node
    collector: a
    target_template: http://{{address}}/metrics
    labels: &team
      team: infra
    discovery:
      - dns_sd: {names: [_metrics._tcp.nodes.test]}
  - name: other
    collector: a
    target_template: http://{{address}}/m
    labels: *team
    discovery:
      - dns_sd: {names: [other.test]}
targets:
  - name: ta
    labels: *team
    collector: a
    target: http://a.invalid
`
	f, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", entriesFirst))
	if err != nil {
		t.Fatalf("aliases of an entry's anchor: %v", err)
	}
	if f.Targets[0].Labels["team"] != "infra" || f.Discovered[1].Sample.Labels["team"] != "infra" {
		t.Errorf("aliases of an entry's anchor read as %v and %v", f.Targets[0].Labels, f.Discovered[1].Sample.Labels)
	}
	text := strings.Replace(entriesFirst, "    target: http://a.invalid\n", "    target: http://a.invalid\n    interval: soon\n", 1)
	if _, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", text)); err == nil || !strings.Contains(err.Error(), "line 21:") {
		t.Errorf("a written target's mistake after the entries: %v, want it at line 21", err)
	}
}

// A rule's target checked against one configuration is checked again
// against another, as an inline entry's is: a reload that removes its
// collector leaves it out.
func TestARuleTargetIsCheckedAgainstTheConfigurationInForce(t *testing.T) {
	before, after := loadText(t, oneCollector), loadText(t, strings.ReplaceAll(oneCollector, "name: a\n", "name: b\n"))
	var node yaml.Node
	if err := yaml.Unmarshal([]byte("name: x\ncollector: a\ntarget: http://a.invalid\n"), &node); err != nil {
		t.Fatal(err)
	}
	m := &discovery.Made{Node: node.Content[0]}
	checked := discoveryChecks{config: before, targets: map[string]discoveryCheck{}}
	host := &ruleHost{head: "interval: 1m\n", config: before, taken: map[string]bool{}, checks: discoveryChecks{}, now: checked, results: map[*discovery.Made]*model.StaticTarget{}}
	if err := host.Check(m); err != nil {
		t.Fatalf("against the first configuration: %v", err)
	}
	host = &ruleHost{head: "interval: 1m\n", config: after, taken: map[string]bool{}, checks: checked, now: discoveryChecks{config: after, targets: map[string]discoveryCheck{}}, results: map[*discovery.Made]*model.StaticTarget{}}
	if err := host.Check(m); err == nil {
		t.Error("a target checked against another configuration is taken as it was")
	}
}
