//go:build request_type_kafka

package allocator

import (
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The allocator, built with the opt-in kafka type as the exporters it serves
// are, takes its collectors, static targets and probe jobs, a shard of a
// cluster among them, and refuses a URL. The shards that a kafka_shards
// source writes out are targets of their own, which the members share, named
// so that they sort by number, with the broker's port written.
func TestTheAllocatorTakesKafkaCollectors(t *testing.T) {
	collectors := `collectors:
  - name: kafka
    request: {type: kafka}
    transform: {type: jq}
    metrics:
      - name: v
        expression: .brokers | length
`
	targets := "interval: 1m\ntargets:\n  - name: eu\n    collector: kafka\n    target: "
	checkAllocatorTakes(t, optInInputs{
		collectors: collectors,
		targets:    targets + "kafka1:9092/shards/1of2\n",
		probes:     "probe_jobs:\n  - name: clusters\n    collector: kafka\n    targets: ['kafka1:9092', 'kafka2:9092/shards/2of2']\n",
		refused:    targets + "https://kafka1\n",
		why:        "kafka1",
	})
	dir := t.TempDir()
	in, err := LoadInputs(Paths{
		Config:        testutil.WriteIn(t, dir, "main.yaml", collectors),
		StaticTargets: testutil.WriteIn(t, dir, "targets.yaml", "interval: 1m\ndiscovered_targets:\n  - name: eu\n    collector: kafka\n    discovery:\n      - kafka_shards:\n          targets: [Kafka1.example.com]\n          shards: 12\n        labels: {cluster: __meta_kafka_shard_target_host, shard: __meta_kafka_shard}\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	source := in.sources[0]
	found, err := discovery.Refresh(t.Context(), &source.cfg.DiscoverySource, nil, time.Minute, time.Second, 100, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, skipped, _ := in.expand(sourcesFound{targets: map[string][]discovered{source.key: found}}, nil)
	if len(out.Targets.Targets) != 12 || len(skipped) > 0 {
		t.Fatalf("%d targets, left out %v", len(out.Targets.Targets), skipped)
	}
	if first := out.Targets.Targets[0]; first.Target != "kafka1.example.com:9092/shards/1of12" || first.Name != "eu_kafka1_example_com_3A9092_S01of12" || first.Labels["cluster"] != "kafka1.example.com" || first.Labels["shard"] != "1" {
		t.Errorf("the first shard: %+v", first)
	}
	if _, err := discovery.Refresh(t.Context(), &source.cfg.DiscoverySource, nil, time.Minute, time.Second, 11, nil); err == nil || !strings.Contains(err.Error(), "makes 12 shards, more than the 11") {
		t.Errorf("past max_targets: %v", err)
	}
}

// A kafka_shards source's settings are checked when its file loads.
func TestAKafkaShardsSourceIsChecked(t *testing.T) {
	many := make([]string, 101)
	for _, tc := range []struct {
		k    KafkaShardsConfig
		want string
	}{
		{KafkaShardsConfig{Shards: 2}, "targets must not be empty"},
		{KafkaShardsConfig{Targets: many, Shards: 2}, "has 101 entries, more than 100"},
		{KafkaShardsConfig{Targets: []string{"kafka1"}}, "shards is 0; want 1 to 1000"},
		{KafkaShardsConfig{Targets: []string{"kafka1"}, Shards: 1001}, "want 1 to 1000"},
		{KafkaShardsConfig{Targets: []string{"http://kafka1"}, Shards: 2}, "is no broker"},
		{KafkaShardsConfig{Targets: []string{"kafka1/shards/1of2"}, Shards: 2}, "is no broker"},
		{KafkaShardsConfig{Targets: []string{"kafka1:70000"}, Shards: 2}, "has a port that is not from 1 to 65535"},
		{KafkaShardsConfig{Targets: []string{"kafka1", "Kafka1:9092"}, Shards: 2}, "lists Kafka1:9092 twice"},
		{KafkaShardsConfig{Targets: []string{"kafka1", "kafka://kafka1"}, Shards: 2}, "lists kafka://kafka1 twice"},
		{KafkaShardsConfig{Targets: []string{"kafka1", "tls://kafka2:9093", "[fd00::1]:9092", "10.0.0.1"}, Shards: 2}, ""},
	} {
		k := tc.k
		err := checkDiscovery([]DiscoveryConfig{{DiscoverySource: model.DiscoverySource{KafkaShards: &k}}}, "/", 0)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%+v: %v, want %q", tc.k, err, tc.want)
		}
	}
}
