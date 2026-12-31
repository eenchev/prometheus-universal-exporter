package kafka

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/kafkatest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// kafkaAskedOf counts the requests of api each broker was sent since from.
func kafkaAskedOf(k *kafkatest.Cluster, from int, api int16) map[int32]int {
	n := map[int32]int{}
	for _, a := range k.Asked()[from:] {
		if a.API == api {
			n[a.Broker]++
		}
	}
	return n
}

// A coordinator that speaks OffsetFetch v8 is asked the offsets of all its
// groups at once, and one that does not, a Kafka older than 3.0, those of
// each group, to the same document. A group it refuses, and one its answer
// leaves out, have an error, and the others their lag. More than
// kafkaGroupsPerRequest are asked in several requests.
func TestAKafkaCoordinatorIsAskedItsGroupsOffsetsAtOnce(t *testing.T) {
	k := kafkaCluster3(t, false)
	k.Edit(func(c *kafkatest.Cluster) {
		for i := range 5 {
			c.Groups = append(c.Groups, kafkatest.Group{Name: fmt.Sprint("more", i), Protocol: "consumer", State: "Empty", Coordinator: 2, Offsets: map[string]map[int32]int64{"payments": {0: int64(i)}, "orders": {1: 50, 0: 99}}})
		}
		c.Groups = append(c.Groups, kafkatest.Group{Name: "refused", Protocol: "consumer", State: "Empty", Coordinator: 2, OffsetsError: kafkatest.GroupAuthorization})
	})
	docs := []string{}
	for _, versions := range []map[int16][2]int16{nil, {kafkatest.OffsetFetch: {1, 7}}} {
		forgetKafkaClusters()
		k.Edit(func(c *kafkatest.Cluster) { c.Versions = versions })
		from := len(k.Asked())
		doc, err := kafkaDoc(t, kafkaCollector(t, nil), k.Brokers[0].Addr)
		if err != nil {
			t.Fatal(err)
		}
		if g := kafkaGroup(t, doc, "refused"); g.Error != `fetching the offsets of group "refused": GROUP_AUTHORIZATION_FAILED` || !slices.Contains(doc.Errors, g.Error) || *g.State != "Empty" {
			t.Errorf("refused %s, errors %q", kafkaJSON(t, g), doc.Errors)
		}
		docs = append(docs, kafkaJSON(t, doc.Groups))
		want := map[int32]int{1: 1, 2: 1, 3: 1}
		if versions != nil {
			want[2] = 7
		}
		if got := kafkaAskedOf(k, from, kafkatest.OffsetFetch); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("OffsetFetch sent %v by broker, want %v", got, want)
		}
	}
	if docs[0] != docs[1] {
		t.Errorf("asked at once\n%s\nand one by one\n%s", docs[0], docs[1])
	}

	k.Edit(func(c *kafkatest.Cluster) {
		c.Versions = nil
		c.Groups[len(c.Groups)-1].OffsetsError = -1
		for i := range kafkaGroupsPerRequest {
			c.Groups = append(c.Groups, kafkatest.Group{Name: fmt.Sprintf("g%04d", i), Coordinator: 3, Offsets: map[string]map[int32]int64{"payments": {0: 7}}})
		}
	})
	from := len(k.Asked())
	doc, err := kafkaDoc(t, kafkaCollector(t, nil), k.Brokers[0].Addr)
	if err != nil {
		t.Fatal(err)
	}
	if g := kafkaGroup(t, doc, "refused"); g.Error != `fetching the offsets of group "refused": not in the coordinator's answer` {
		t.Errorf("a group the answer leaves out: %s", kafkaJSON(t, g))
	}
	if g := kafkaGroup(t, doc, "g0499"); len(g.Topics) != 1 || *g.Topics[0].Lag != 0 {
		t.Errorf("the last group: %s", kafkaJSON(t, g))
	}
	if got := kafkaAskedOf(k, from, kafkatest.OffsetFetch); got[3] != 2 || got[2] != 1 {
		t.Errorf("OffsetFetch sent %v by broker, want broker 3 twice", got)
	}
}

// request.max_groups and max_partitions raise or lower what a scrape
// reports, and neither may be out of its bounds.
func TestAKafkaScrapesLimitsAreSet(t *testing.T) {
	k := kafkaCluster3(t, false)
	set := func(groups, partitions int) *model.Collector {
		return kafkaCollector(t, func(_ *model.Collector, r *KafkaConfig) { r.MaxGroups, r.MaxPartitions = groups, partitions })
	}
	if _, err := kafkaDoc(t, set(3, 4), k.Brokers[0].Addr); err != nil {
		t.Errorf("at the limits: %v", err)
	}
	if _, err := kafkaDoc(t, set(2, 0), k.Brokers[0].Addr); err == nil || !strings.Contains(err.Error(), "3 consumer groups are chosen, more than the 2 a scrape reports; raise request.max_groups, split the cluster into shards,") {
		t.Errorf("past max_groups: %v", err)
	}
	if _, err := kafkaDoc(t, set(0, 3), k.Brokers[0].Addr); err == nil || !strings.Contains(err.Error(), "the chosen topics have 4 partitions, more than the 3 a scrape reports; raise request.max_partitions,") {
		t.Errorf("past max_partitions: %v", err)
	}
	if _, err := kafkaDoc(t, set(0, 0), k.Brokers[0].Addr+"/shards/1of1"); err != nil {
		t.Errorf("a cluster of one shard: %v", err)
	}
	k.Edit(func(c *kafkatest.Cluster) {
		c.Groups = append(c.Groups, kafkatest.Group{Name: "crowded", Coordinator: 1}, kafkatest.Group{Name: "crowded2", Coordinator: 1})
		c.Groups = append(c.Groups, kafkatest.Group{Name: "x", Coordinator: 1})
	})
	refused := 0
	for i := range 2 {
		if _, err := kafkaDoc(t, set(2, 0), fmt.Sprintf("%s/shards/%dof2", k.Brokers[0].Addr, i+1)); err != nil {
			refused++
			if want := fmt.Sprintf("consumer groups of shard %d of 2 are chosen, more than the 2 a scrape reports; raise request.max_groups, split the cluster into more shards,", i+1); !strings.Contains(err.Error(), want) {
				t.Errorf("a shard past max_groups: %v", err)
			}
		}
	}
	if refused == 0 {
		t.Error("six groups in two shards, and neither past two")
	}
	for want, own := range map[string]KafkaConfig{
		"request.max_groups is -1; want 1 to 100000":           {MaxGroups: -1},
		"request.max_groups is 100001":                         {MaxGroups: 100001},
		"request.metadata_ttl is negative":                     {MetadataTTL: -1},
		"request.max_partitions is 1000001; want 1 to 1000000": {MaxPartitions: 1000001},
	} {
		c := &model.Collector{Name: "kafka", Request: model.RequestConfig{Type: fetch.RequestTypeKafka, Own: own}}
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err=%v, want %q", err, want)
		}
	}
}

// kafkaShardedCluster is a cluster of three brokers with twelve topics of
// two partitions, each replica of which takes a byte, twelve groups that each
// committed offsets of four topics, and four partitions of
// __consumer_offsets.
func kafkaShardedCluster(t *testing.T) *kafkatest.Cluster {
	t.Helper()
	forgetKafkaClusters()
	k := kafkatest.New(t, 3, false)
	k.Edit(func(c *kafkatest.Cluster) {
		retention := "1000"
		held := map[int32]int64{1: 1, 2: 1}
		for i := range 12 {
			c.Topics = append(c.Topics, kafkatest.Topic{Name: fmt.Sprintf("t%02d", i), Configs: map[string]*string{"retention.ms": &retention}, Partitions: []kafkatest.Partition{
				{Leader: 1, Replicas: []int32{1, 2}, ISR: []int32{1, 2}, Newest: 100, Oldest: 10, Sizes: held},
				{Leader: 2, Replicas: []int32{2, 1}, ISR: []int32{2, 1}, Newest: 50, Sizes: held},
			}})
			offsets := map[string]map[int32]int64{}
			for j := range 4 {
				offsets[fmt.Sprintf("t%02d", (i+j*5)%12)] = map[int32]int64{0: int64(90 + i), 1: int64(45 + j)}
			}
			offsets["t00"] = map[int32]int64{0: 130} // past its end
			c.Groups = append(c.Groups, kafkatest.Group{Name: fmt.Sprintf("g%02d", i), Protocol: "consumer", State: "Stable", Members: 1, Coordinator: int32(i%3) + 1, Offsets: offsets})
		}
		c.Topics = append(c.Topics, kafkatest.Topic{Name: "__consumer_offsets", Internal: true, Partitions: slices.Repeat([]kafkatest.Partition{{Leader: 3, Replicas: []int32{3}, ISR: []int32{3}}}, 4)})
	})
	return k
}

// The shards of a cluster together report what its own target does, each
// topic, group and broker, and each group and topic's commits, in one of
// them, and a group's lag of a topic whole, whichever shard the topic is.
// Each asks a coordinator about its own groups alone, and only the brokers
// that hold its topics for their disk.
func TestTheShardsOfAKafkaCluster(t *testing.T) {
	k := kafkaShardedCluster(t)
	c := kafkaCollector(t, func(_ *model.Collector, r *KafkaConfig) {
		r.LogDirs, r.OffsetCommits, r.TopicConfigs = true, true, []string{"retention.ms"}
	})
	const shards = 3
	targets := []string{k.Brokers[0].Addr}
	for i := range shards {
		targets = append(targets, fmt.Sprintf("%s/shards/%dof%d", k.Brokers[0].Addr, i+1, shards))
	}
	scrape := func() (whole kafkaDocument, parts []kafkaDocument) {
		for i, target := range targets {
			doc, err := kafkaDoc(t, c, target)
			if err != nil || len(doc.Errors) > 0 {
				t.Fatalf("%s: %v, %q", target, err, doc.Errors)
			}
			if i == 0 {
				whole = doc
			} else {
				parts = append(parts, doc)
			}
		}
		return whole, parts
	}
	scrape()
	k.Edit(func(c *kafkatest.Cluster) {
		for i := range c.Topics[12].Partitions {
			p := &c.Topics[12].Partitions[i]
			p.Batches = []kafkatest.Batch{kafkatest.CommitBatch(0, 0, false, kafkatest.Commit{Group: fmt.Sprintf("g%02d", i), Topic: "t01"})}
			p.Newest = 1
		}
	})
	from := len(k.Asked())
	whole, parts := scrape()
	if whole.Shard != nil || len(whole.Topics) != 12 || len(whole.Groups) != 12 || len(whole.OffsetCommits) != 4 {
		t.Fatalf("the whole %s", kafkaJSON(t, whole))
	}
	var together kafkaDocument
	for i, part := range parts {
		if part.Shard == nil || *part.Shard != (kafkaShardDoc{i + 1, shards}) || len(part.Topics) == 0 || len(part.Groups) == 0 || *part.ClusterID != *whole.ClusterID {
			t.Errorf("shard %d: %s", i+1, kafkaJSON(t, part))
		}
		if (len(part.Brokers) > 0) != (i == 0) {
			t.Errorf("shard %d has %d brokers", i+1, len(part.Brokers))
		}
		together.Brokers = append(together.Brokers, part.Brokers...)
		together.Topics = append(together.Topics, part.Topics...)
		together.Groups = append(together.Groups, part.Groups...)
		together.OffsetCommits = append(together.OffsetCommits, part.OffsetCommits...)
	}
	slices.SortFunc(together.Topics, func(a, b kafkaTopicDoc) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(together.Groups, func(a, b kafkaGroupDoc) int { return strings.Compare(a.Group, b.Group) })
	slices.SortFunc(together.OffsetCommits, func(a, b kafkaCommitDoc) int { return strings.Compare(a.Group, b.Group) })
	for what, pair := range map[string][2]any{
		"brokers": {together.Brokers, whole.Brokers}, "topics": {together.Topics, whole.Topics}, "commits": {together.OffsetCommits, whole.OffsetCommits},
		"groups": {withoutSeconds(together.Groups), withoutSeconds(whole.Groups)},
	} {
		if got, want := kafkaJSON(t, pair[0]), kafkaJSON(t, pair[1]); got != want {
			t.Errorf("the shards' %s\n%s\nwant\n%s", what, got, want)
		}
	}
	if g := kafkaGroup(t, whole, "g00"); *g.Topics[0].Ahead != 30 || *g.Topics[0].Lag != 0 || *g.Topics[0].Partitions[0].Ahead != 30 {
		t.Errorf("g00's commit past the end of t00: %s", kafkaJSON(t, g.Topics[0]))
	}
	// Broker 3 holds none of the topics: the whole and the first shard,
	// which reports it, ask it for its disk, and the others do not.
	if got := kafkaAskedOf(k, from, kafkatest.DescribeLogDirs); got[3] != 2 || got[1] != shards+1 {
		t.Errorf("DescribeLogDirs sent %v by broker", got)
	}

	// A topic of another shard whose leader is down leaves the lag of the
	// groups that committed to it unknown, as in the whole.
	k.Edit(func(c *kafkatest.Cluster) { c.Topics[1].Partitions[1].Leader = -1 })
	whole, parts = scrape()
	together.Groups = nil
	for _, part := range parts {
		together.Groups = append(together.Groups, part.Groups...)
	}
	slices.SortFunc(together.Groups, func(a, b kafkaGroupDoc) int { return strings.Compare(a.Group, b.Group) })
	if got, want := kafkaJSON(t, withoutSeconds(together.Groups)), kafkaJSON(t, withoutSeconds(whole.Groups)); got != want || !strings.Contains(got, `"lag":null,"ahead":null`) {
		t.Errorf("with a leader down, the shards' groups\n%s\nwant\n%s", got, want)
	}
}

// withoutSeconds is groups without their lag in seconds, which turns on when
// each target was scraped.
func withoutSeconds(groups []kafkaGroupDoc) []kafkaGroupDoc {
	for i := range groups {
		for j := range groups[i].Topics {
			t := &groups[i].Topics[j]
			t.LagSeconds = nil
			for m := range t.Partitions {
				t.Partitions[m].LagSeconds = nil
			}
		}
	}
	return groups
}

// A target names a shard after its broker, whose label and name in logs keep
// it; one that is no shard is refused, saying how one is written.
func TestAKafkaShardsTarget(t *testing.T) {
	c := kafkaCollector(t, nil)
	for target, want := range map[string]string{
		"Kafka1/shards/3of8":            "kafka://kafka1:9092/shards/3of8",
		"tls://kafka1:9093/shards/1of1": "tls://kafka1:9093/shards/1of1",
	} {
		if got, err := fetch.RequestLabelFor(target, c, fetch.RequestOverrides{}); err != nil || got != want {
			t.Errorf("%s: label %q, %v; want %q", target, got, err, want)
		}
	}
	if got := (kafkaRequester{}).Display("kafka1:9092/shards/3of8"); !strings.HasSuffix(got, "kafka1:9092/shards/3of8") {
		t.Errorf("shown as %q", got)
	}
	for target, want := range map[string]string{
		"kafka1:9092/shards/9of8":    "is not from 1of8 to 8of8",
		"kafka1:9092/shards/0of8":    "is not <number>of<shards>, such as kafka1:9092/shards/1of8",
		"kafka1:9092/shards/1of1001": "of 1000 shards at most",
		"kafka1:9092/parts/1of8":     "",
	} {
		if err := fetch.CheckTarget(c, target, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", target, err, want)
		}
	}
	ctx, trace := fetch.WithRequestTrace(context.Background())
	k := kafkaShardedCluster(t)
	if _, err := fetch.FetchCollector(ctx, k.Brokers[0].Addr+"/shards/2of3", c, fetch.RequestOverrides{Timeout: 10 * time.Second}, nil); err != nil {
		t.Fatal(err)
	}
	if entries := trace.Requests(); len(entries) != 1 || !strings.HasSuffix(entries[0].URL, "/shards/2of3") {
		t.Errorf("traced %+v", entries)
	}
}

// With more partitions than leave each its 64 points, each keeps fewer, so
// that large clusters keep their history beside each other.
func TestTheKafkaOffsetHistoryOfLargeClustersIsThinned(t *testing.T) {
	for partitions, want := range map[int]int{0: 64, 50_000: 64, 100_000: 32, 400_000: 8, 1_000_000: 8} {
		if got := kafkaPointsEach(partitions); got != want {
			t.Errorf("%d partitions keep %d points each, want %d", partitions, got, want)
		}
	}
	p, start := &kafkaPartitionHistory{}, time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	for i := range 100 {
		most := kafkaHistoryPoints
		if i >= 80 {
			most = kafkaLeastHistoryPoints
		}
		p.add(int64(i), start.Add(time.Duration(i)*time.Second), most)
		if len(p.points) > most {
			t.Fatalf("%d points after %d scrapes, want %d at most", len(p.points), i+1, most)
		}
	}
	if p.points[0].offset != 0 || p.points[len(p.points)-1].offset != 99 || !slices.IsSortedFunc(p.points, func(a, b kafkaOffsetPoint) int { return int(a.offset - b.offset) }) {
		t.Errorf("kept %v", p.points)
	}
}
