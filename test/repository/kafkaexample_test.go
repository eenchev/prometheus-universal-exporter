//go:build request_type_kafka

package repository

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/exporter"
	"github.com/eenchev/prometheus-universal-exporter/internal/kafkatest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// examples/kafka writes a cluster's series as kafka_exporter does, in a
// build with the type: the brokers and each one's address and ID; each
// topic's partitions, and each partition's newest and oldest offsets, its
// replicas in sync and in all, its leader and whether it is the preferred
// one, and whether it is under-replicated; each group's committed offset
// and lag by topic, how far it is past the topic's end, its members and its
// state. Kafka's own topics and the console consumers' groups are left out,
// and no rule of it fails. A group's lag in seconds, by topic, is written from
// the second scrape on. The committed offset and lag by partition, -1 for a
// partition a group committed none of, are written once their rules'
// # is taken off, as here.
func TestTheKafkaExampleWritesKafkaExportersSeries(t *testing.T) {
	const path = "examples/kafka/config.yaml"
	cfg, err := config.Load(kafkaExampleByPartition(t, path))
	if err != nil {
		t.Fatal(err)
	}
	k := kafkatest.New(t, 2, false)
	k.Edit(func(c *kafkatest.Cluster) {
		c.Topics = []kafkatest.Topic{
			{Name: "orders", Partitions: []kafkatest.Partition{
				{Leader: 1, Replicas: []int32{1, 2}, ISR: []int32{1, 2}, Newest: 120, Oldest: 20},
				{Leader: 1, Replicas: []int32{2, 1}, ISR: []int32{1}, Newest: 30},
			}},
			{Name: "__consumer_offsets", Internal: true, Partitions: []kafkatest.Partition{{Leader: 1, Replicas: []int32{1}, ISR: []int32{1}}}},
		}
		c.Groups = []kafkatest.Group{
			{Name: "billing", Protocol: "consumer", State: "Stable", Members: 3, Coordinator: 2, Offsets: map[string]map[int32]int64{"orders": {0: 113, 1: -1}}},
			{Name: "console-consumer-4711", Protocol: "consumer", State: "Empty", Coordinator: 1, Offsets: map[string]map[int32]int64{"orders": {0: 1}}},
		}
	})
	exp := exporter.NewServer(config.NewManager(cfg, path, testutil.QuietLogger(t)), "python3", testutil.QuietLogger(t))
	recorder := httptest.NewRecorder()
	exp.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/probe?collector=kafka&target="+k.Brokers[0].Addr, nil))
	body := recorder.Body.String()
	if recorder.Code != http.StatusOK {
		t.Fatalf("%d %s", recorder.Code, body)
	}
	_, port1, _ := net.SplitHostPort(k.Brokers[0].Addr)
	p0, p1 := `{partition="0",topic="orders"}`, `{partition="1",topic="orders"}`
	g0, g1 := `{consumergroup="billing",partition="0",topic="orders"}`, `{consumergroup="billing",partition="1",topic="orders"}`
	for _, want := range []string{
		"kafka_brokers 2", `kafka_broker_info{address="127.0.0.1:` + port1 + `",id="1"} 1`,
		`kafka_topic_partitions{topic="orders"} 2`,
		"kafka_topic_partition_current_offset" + p0 + " 120", "kafka_topic_partition_oldest_offset" + p0 + " 20",
		"kafka_topic_partition_current_offset" + p1 + " 30", "kafka_topic_partition_oldest_offset" + p1 + " 0",
		"kafka_topic_partition_in_sync_replica" + p1 + " 1", "kafka_topic_partition_replicas" + p1 + " 2",
		"kafka_topic_partition_leader" + p1 + " 1", "kafka_topic_partition_leader_is_preferred" + p0 + " 1", "kafka_topic_partition_leader_is_preferred" + p1 + " 0",
		"kafka_topic_partition_under_replicated_partition" + p0 + " 0", "kafka_topic_partition_under_replicated_partition" + p1 + " 1",
		"kafka_consumergroup_current_offset" + g0 + " 113", "kafka_consumergroup_current_offset" + g1 + " -1",
		"kafka_consumergroup_lag" + g0 + " 7", "kafka_consumergroup_lag" + g1 + " -1",
		`kafka_consumergroup_current_offset_sum{consumergroup="billing",topic="orders"} 113`,
		`kafka_consumergroup_lag_sum{consumergroup="billing",topic="orders"} 7`,
		`kafka_consumergroup_members{consumergroup="billing"} 3`,
		`kafka_consumergroup_state{consumergroup="billing",state="Stable"} 1`,
		`kafka_consumergroup_ahead_sum{consumergroup="billing",topic="orders"} 0`,
		"kafka_scrape_errors 0",
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("no %q in\n%s", want, body)
		}
	}
	for _, absent := range []string{"__consumer_offsets", "console-consumer", "rule_failures", "kafka_consumergroup_lag_seconds"} {
		if strings.Contains(body, absent) {
			t.Errorf("%q in\n%s", absent, body)
		}
	}
	// A group's lag in seconds is known from the second scrape of a
	// partition that has been written to since the first.
	time.Sleep(20 * time.Millisecond)
	k.Edit(func(c *kafkatest.Cluster) { c.Topics[0].Partitions[0].Newest = 220 })
	recorder = httptest.NewRecorder()
	exp.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/probe?collector=kafka&target="+k.Brokers[0].Addr, nil))
	body = recorder.Body.String()
	if !regexp.MustCompile(`(?m)^kafka_consumergroup_lag_seconds\{consumergroup="billing",topic="orders"\} (0\.\d*[1-9]\d*|[1-9][\d.]*)$`).MatchString(body) {
		t.Errorf("no lag in seconds in\n%s", body)
	}
	// A committed offset past the end of the topic lags nothing, and is that
	// far ahead. Of the shards of the cluster, one has the brokers, and one
	// each group.
	k.Edit(func(c *kafkatest.Cluster) { c.Groups[0].Offsets["orders"][0] = 250 })
	var scraped strings.Builder
	for _, shard := range []string{"1of2", "2of2"} {
		recorder = httptest.NewRecorder()
		exp.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/probe?collector=kafka&target="+k.Brokers[0].Addr+"/shards/"+shard, nil))
		scraped.WriteString(recorder.Body.String())
	}
	both := scraped.String()
	for _, want := range []string{`kafka_consumergroup_lag_sum{consumergroup="billing",topic="orders"} 0`, `kafka_consumergroup_ahead_sum{consumergroup="billing",topic="orders"} 30`, "kafka_brokers 2", `kafka_topic_partitions{topic="orders"} 2`} {
		if n := strings.Count(both, want+"\n"); n != 1 {
			t.Errorf("the shards have %q %d times, want once, in\n%s", want, n, both)
		}
	}
	// While a partition has no leader, the lag of a group that committed to
	// it is not known: its series go, rather than say that nothing is
	// committed or that the group has caught up. A group that committed
	// nothing keeps its -1 and 0.
	k.Edit(func(c *kafkatest.Cluster) {
		c.Topics[0].Partitions[1].Leader = -1
		c.Groups[0].Offsets["orders"] = map[int32]int64{0: 220, 1: 10}
		c.Groups = append(c.Groups, kafkatest.Group{Name: "idle", Protocol: "consumer", State: "Empty", Coordinator: 1, Offsets: map[string]map[int32]int64{"orders": {0: -1, 1: -1}}})
	})
	recorder = httptest.NewRecorder()
	exp.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/probe?collector=kafka&target="+k.Brokers[0].Addr, nil))
	body = recorder.Body.String()
	for _, want := range []string{
		"kafka_consumergroup_lag" + g0 + " 0", "kafka_consumergroup_current_offset" + g1 + " 10",
		`kafka_consumergroup_lag{consumergroup="idle",partition="1",topic="orders"} -1`,
		`kafka_consumergroup_lag_sum{consumergroup="idle",topic="orders"} 0`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("with a leader down, no %q in\n%s", want, body)
		}
	}
	for _, absent := range []string{"kafka_consumergroup_lag" + g1, `kafka_consumergroup_lag_sum{consumergroup="billing"`, "rule_failures"} {
		if strings.Contains(body, absent) {
			t.Errorf("with a leader down, %q in\n%s", absent, body)
		}
	}
}

// kafkaExampleByPartition is a copy of the example at path with the # taken
// off the rules of a group's offset and lag by partition, which the example as
// it is does not have.
func kafkaExampleByPartition(t *testing.T, path string) string {
	t.Helper()
	shipped, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range shipped.Collectors[0].Metrics {
		if rule.Name == "kafka_consumergroup_lag" || rule.Name == "kafka_consumergroup_current_offset" {
			t.Errorf("the example writes %s, a series for each partition of each group, without being asked", rule.Name)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	on := false
	for line := range strings.Lines(string(data)) {
		on = (on || strings.HasPrefix(line, "      # - name: ")) && strings.HasPrefix(line, "      #")
		if on {
			line = "      " + strings.TrimPrefix(strings.TrimPrefix(line, "      #"), " ")
		}
		out = append(out, line)
	}
	return testutil.WriteIn(t, t.TempDir(), "config.yaml", strings.Join(out, ""))
}
