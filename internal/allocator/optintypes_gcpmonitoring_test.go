//go:build request_type_gcpmonitoring

package allocator

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The allocator, built with the opt-in gcpmonitoring type as the exporters
// it serves are, takes its collectors, static targets and probe jobs: a
// project is a target it allocates as any other, and a URL is refused. A
// discovered_targets entry of gcp_projects sources is checked with a
// project in place of a discovered one, which a gcpmonitoring collector
// takes.
func TestTheAllocatorTakesGCPMonitoringCollectors(t *testing.T) {
	collectors := `collectors:
  - name: gcp
    request:
      type: gcpmonitoring
      metrics: [{prefix: compute.googleapis.com/}]
      credentials_file: MISSING/key.json
    transform: {type: jq}
    metrics:
      - name: v
        items: .series[]
        expression: .value
`
	targets := "interval: 5m\ntargets:\n  - name: eu\n    collector: gcp\n    target: "
	checkAllocatorTakes(t, optInInputs{
		collectors: collectors,
		targets:    targets + "projects/eu-monitoring\n",
		probes:     "probe_jobs:\n  - name: projects\n    collector: gcp\n    targets: [projects/prod-a, prod-b]\n",
		refused:    targets + "https://monitoring.googleapis.com\n",
		why:        "is no project, folder or organization",
	})
	dir := t.TempDir()
	p := Paths{
		Config:        testutil.WriteIn(t, dir, "main.yaml", collectors),
		StaticTargets: testutil.WriteIn(t, dir, "targets.yaml", "interval: 5m\ndiscovered_targets:\n  - name: eu\n    collector: gcp\n    discovery:\n      - gcp_projects:\n          parents: [folders/123]\n"),
	}
	if _, err := LoadInputs(p); err != nil {
		t.Errorf("a gcp_projects entry: %v", err)
	}
	// The shards of a scoping project are targets of their own, which the
	// members share, and an entry whose shards the collector refuses is
	// refused when the file loads.
	entry := "interval: 5m\ndiscovered_targets:\n  - name: eu\n    collector: gcp\n    discovery:\n      - gcp_shards:\n          targets: [%s]\n          shards: 64\n        labels: {scope: __meta_gcp_shard_target_id}\n"
	p.StaticTargets = testutil.WriteIn(t, dir, "shards.yaml", fmt.Sprintf(entry, "projects/eu-monitoring"))
	in, err := LoadInputs(p)
	if err != nil {
		t.Fatal(err)
	}
	source := in.sources[0]
	found, err := discovery.Refresh(t.Context(), &source.cfg.DiscoverySource, nil, time.Minute, time.Second, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, skipped, _ := in.expand(sourcesFound{targets: map[string][]discovered{source.key: found}}, nil)
	if len(out.Targets.Targets) != 64 || len(skipped) > 0 {
		t.Fatalf("%d targets, left out %v", len(out.Targets.Targets), skipped)
	}
	if first := out.Targets.Targets[0]; first.Target != "projects/eu-monitoring/shards/1of64" || first.Labels["scope"] != "eu-monitoring" {
		t.Errorf("the first shard: %+v", first)
	}
	if _, err := discovery.Refresh(t.Context(), &source.cfg.DiscoverySource, nil, time.Minute, time.Second, 63, nil); err == nil || !strings.Contains(err.Error(), "makes 64 shards, more than the 63") {
		t.Errorf("past max_targets: %v", err)
	}
	p.StaticTargets = testutil.WriteIn(t, dir, "shards.yaml", fmt.Sprintf(entry, "folders/12"))
	if _, err := LoadInputs(p); err == nil || !strings.Contains(err.Error(), "scope own reads one project's series") {
		t.Errorf("a folder's shards with scope own: %v", err)
	}
}
