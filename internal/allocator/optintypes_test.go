//go:build (request_type_amqp && request_type_nats) || (request_type_radius && request_type_whois) || request_type_sip || request_type_gcpmonitoring || request_type_kafka

package allocator

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// optInInputs are the collectors of opt-in request types, as the allocator
// built with them reads them, with static targets and probe jobs of them.
// MISSING in collectors stands for a directory mounted on the replicas
// alone, which the allocator does not have.
type optInInputs struct {
	collectors, targets, probes string
	// refused is a static targets file the allocator refuses, with a
	// target that is none of its type's, and why.
	refused, why string
}

// checkAllocatorTakes checks that the allocator takes in's collectors,
// static targets and probe jobs, the files the collectors name being the
// replicas', and refuses in.refused.
func checkAllocatorTakes(t *testing.T, in optInInputs) {
	t.Helper()
	dir := t.TempDir()
	p := Paths{
		Config:        testutil.WriteIn(t, dir, "main.yaml", strings.ReplaceAll(in.collectors, "MISSING", filepath.Join(dir, "mounted-on-the-replicas"))),
		StaticTargets: testutil.WriteIn(t, dir, "targets.yaml", in.targets),
		ProbeTargets:  testutil.WriteIn(t, dir, "probes.yaml", in.probes),
	}
	loaded, err := LoadInputs(p)
	if err != nil {
		t.Fatal(err)
	}
	targets, jobs := strings.Count(in.targets, "\n  - name:"), strings.Count(in.probes, "\n  - name:")
	if len(loaded.Targets.Targets) != targets || len(loaded.Probes.Jobs) != jobs {
		t.Fatalf("got %d static targets and %d probe jobs, want %d and %d", len(loaded.Targets.Targets), len(loaded.Probes.Jobs), targets, jobs)
	}
	p.StaticTargets = testutil.WriteIn(t, dir, "refused.yaml", in.refused)
	if _, err := LoadInputs(p); err == nil || !strings.Contains(err.Error(), in.why) {
		t.Errorf("%v, want %q", err, in.why)
	}
}
