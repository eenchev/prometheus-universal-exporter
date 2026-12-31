package kafka

import (
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/kafkatest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// kafkaClock sets the clock the offsets are read by, and empties the
// histories, for the test.
func kafkaClock(t *testing.T) *time.Time {
	t.Helper()
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	kafkaHistories.Lock()
	kafkaHistories.clusters = map[string]*kafkaClusterHistory{}
	kafkaHistories.Unlock()
	kafkaNow.Set(func() time.Time { return at })
	t.Cleanup(func() {
		kafkaNow.Set(time.Now)
		kafkaHistories.Lock()
		kafkaHistories.clusters = map[string]*kafkaClusterHistory{}
		kafkaHistories.Unlock()
	})
	return &at
}

// kafkaSeconds is a lag in seconds as the document writes it.
func kafkaSeconds(v *float64) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprint(*v)
}

// A group's lag in seconds is how long ago the first message it has not
// read was written, as the scrapes of the partition say: null at the first
// scrape of a partition that lags; interpolated between the two scrapes
// around the committed offset; at the partition's rate before the oldest
// scrape kept; 0 for a partition read to the end; and a topic's the
// longest of its partitions', null while one that lags has none. Another
// collector keeps its own history, and a partition whose offset goes back
// starts again.
func TestAKafkaGroupLagsInSeconds(t *testing.T) {
	at := kafkaClock(t)
	k := kafkaCluster3(t, false)
	scrape := func(c *model.Collector, newest, committed int64) (partition, topic string) {
		t.Helper()
		k.Edit(func(c *kafkatest.Cluster) {
			c.Topics[0].Partitions[0].Newest = newest
			c.Groups[0].Offsets["orders"][0] = committed
		})
		doc, err := kafkaDoc(t, c, k.Brokers[0].Addr)
		if err != nil {
			t.Fatal(err)
		}
		orders := doc.Groups[1].Topics[0]
		if doc.Groups[1].Group != "billing" || orders.Partitions[1].LagSeconds == nil || *orders.Partitions[1].LagSeconds != 0 || orders.Partitions[2].LagSeconds != nil {
			t.Fatalf("billing %s", kafkaJSON(t, doc.Groups[1]))
		}
		return kafkaSeconds(orders.Partitions[0].LagSeconds), kafkaSeconds(orders.LagSeconds)
	}
	c := kafkaCollector(t, nil)
	for i, step := range []struct {
		after             time.Duration
		newest, committed int64
		partition, topic  string
	}{
		{0, 100, 90, "null", "null"},
		// Offsets 100 to 159 were written over the minute: 120 at 21s.
		{time.Minute, 160, 120, "39", "39"},
		// Not written to for a minute: 95 is before the oldest scrape, at the
		// rate of 60 messages in 120s, 4 messages before offset 99.
		{time.Minute, 160, 95, "128", "128"},
		{0, 160, 160, "0", "0"},
		// The partition was made again: its history starts again.
		{time.Minute, 5, 2, "null", "null"},
	} {
		*at = at.Add(step.after)
		if partition, topic := scrape(c, step.newest, step.committed); partition != step.partition || topic != step.topic {
			t.Errorf("step %d: partition %s, topic %s; want %s, %s", i, partition, topic, step.partition, step.topic)
		}
	}
	other := kafkaCollector(t, nil)
	other.Name = "other"
	*at = at.Add(time.Minute)
	if partition, _ := scrape(other, 50, 10); partition != "null" {
		t.Errorf("another collector's first scrape: %s", partition)
	}
}

// What is kept of a partition is bounded: past kafkaHistoryPoints, every
// other point of the older half goes, the oldest and the newest kept; a
// partition not written to keeps the first and the last scrape at its
// offset; a scrape no later than the last is not kept, nor does its lower
// offset start the partition again. Only the partitions wanted have their
// points returned. A partition or a
// cluster not read for kafkaHistoryIdle is dropped, and past
// kafkaMaxHistories clusters, or kafkaMaxHistoryPartitions partitions over
// them, the least recently read goes.
func TestTheKafkaOffsetHistoryIsBounded(t *testing.T) {
	kafkaClock(t)
	start := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
	p := &kafkaPartitionHistory{}
	for i := range 1000 {
		p.add(int64(i*10), start.Add(time.Duration(i)*time.Second), kafkaHistoryPoints)
		if len(p.points) > kafkaHistoryPoints {
			t.Fatalf("%d points after %d scrapes", len(p.points), i+1)
		}
	}
	if p.points[0].offset != 0 || p.points[len(p.points)-1].offset != 9990 {
		t.Errorf("kept %v to %v", p.points[0], p.points[len(p.points)-1])
	}
	for i := 1; i < len(p.points); i++ {
		if p.points[i].at <= p.points[i-1].at || p.points[i].offset <= p.points[i-1].offset {
			t.Errorf("points %d and %d out of order", i-1, i)
		}
	}
	idle := &kafkaPartitionHistory{}
	for i := range 5 {
		idle.add(7, start.Add(time.Duration(i)*time.Minute), kafkaHistoryPoints)
	}
	idle.add(7, start, kafkaHistoryPoints)
	if len(idle.points) != 2 || idle.points[0].at != start.UnixNano() || idle.points[1].at != start.Add(4*time.Minute).UnixNano() {
		t.Errorf("a partition not written to: %v", idle.points)
	}
	// A scrape that read the offsets before the last kept, as one running
	// beside another can, changes nothing, though its offsets are lower.
	beside := &kafkaPartitionHistory{}
	beside.add(100, start, kafkaHistoryPoints)
	beside.add(105, start.Add(2*time.Second), kafkaHistoryPoints)
	beside.add(103, start.Add(time.Second), kafkaHistoryPoints)
	if len(beside.points) != 2 || beside.points[1].offset != 105 {
		t.Errorf("an older scrape: %v", beside.points)
	}
	key := kafkaPartitionKey{"orders", 0}
	kafkaRecord("a", map[kafkaPartitionKey]int64{key: 1, {"gone", 0}: 1}, start, nil)
	kafkaRecord("a", map[kafkaPartitionKey]int64{key: 2}, start.Add(kafkaHistoryIdle/2), nil)
	if got := kafkaRecord("a", map[kafkaPartitionKey]int64{key: 3, {"other", 0}: 3}, start.Add(kafkaHistoryIdle+time.Second), map[kafkaPartitionKey]bool{key: true}); len(got) != 1 || len(got[key]) != 3 {
		t.Errorf("the points of the partitions wanted: %v", got)
	}
	kafkaHistories.Lock()
	kept := len(kafkaHistories.clusters["a"].partitions)
	kafkaHistories.Unlock()
	if kept != 2 {
		t.Errorf("%d partitions kept, want the two read in the hour", kept)
	}
	later := start.Add(3 * kafkaHistoryIdle)
	for i := range kafkaMaxHistories + 5 {
		kafkaRecord(fmt.Sprint("cluster ", i), map[kafkaPartitionKey]int64{key: 1}, later.Add(time.Duration(i)*time.Second), nil)
	}
	kafkaHistories.Lock()
	_, first := kafkaHistories.clusters["cluster 0"]
	_, last := kafkaHistories.clusters[fmt.Sprint("cluster ", kafkaMaxHistories+4)]
	_, stale := kafkaHistories.clusters["a"]
	clusters := len(kafkaHistories.clusters)
	kafkaHistories.Unlock()
	if clusters != kafkaMaxHistories || first || !last || stale {
		t.Errorf("%d clusters kept, the first %v, the last %v, the idle one %v", clusters, first, last, stale)
	}
	// Past kafkaMaxHistoryPartitions partitions over every cluster, the
	// least recently read clusters go, the one being read kept.
	wide := func(n int) map[kafkaPartitionKey]int64 {
		offsets := make(map[kafkaPartitionKey]int64, n)
		for i := range n {
			offsets[kafkaPartitionKey{"t", int32(i)}] = 1 //nolint:gosec // a test's few partitions
		}
		return offsets
	}
	much := later.Add(time.Hour)
	for i := range 6 {
		kafkaRecord(fmt.Sprint("wide ", i), wide(kafkaMaxHistoryPartitions/5), much.Add(time.Duration(i)*time.Second), nil)
	}
	kafkaHistories.Lock()
	partitions := 0
	for _, h := range kafkaHistories.clusters {
		partitions += len(h.partitions)
	}
	_, oldestWide := kafkaHistories.clusters["wide 0"]
	_, newestWide := kafkaHistories.clusters["wide 5"]
	kafkaHistories.Unlock()
	if partitions > kafkaMaxHistoryPartitions || oldestWide || !newestWide {
		t.Errorf("%d partitions kept, the oldest cluster %v, the newest %v", partitions, oldestWide, newestWide)
	}
}

// With request.lag_timestamps, a lagging group's lag in seconds is the
// time since the record batch holding its committed offset was written, as
// the batch's header says: its first record's time, or, of a topic of
// LogAppendTime, the broker's; none for a time past the scrape. Each leader
// is asked once for each partition and offset, two groups at two offsets of
// one partition in two requests. An offset compaction took out is the next
// batch's. A partition whose log no longer holds the offset, or whose batch
// does not say, keeps the estimate, null at a first
// scrape; one the broker refuses does too, and is one error of the
// document. Without the key no Fetch is sent.
func TestAKafkaGroupLagsFromItsMessages(t *testing.T) {
	at := kafkaClock(t)
	ms := func(ago time.Duration) int64 { return at.Add(-ago).UnixMilli() }
	k := kafkaCluster3(t, false)
	k.Edit(func(c *kafkatest.Cluster) {
		c.Topics[0].Partitions[0].Batches = []kafkatest.Batch{
			kafkatest.MessageBatch(10, 70, ms(time.Hour), ms(50*time.Minute), false),
			kafkatest.MessageBatch(80, 20, ms(30*time.Second), ms(20*time.Second), false),
		}
		c.Groups = append(c.Groups, kafkatest.Group{Name: "replay", Protocol: "consumer", State: "Empty", Coordinator: 2, Offsets: map[string]map[int32]int64{"orders": {0: 20}}})
	})
	scrape := func(c *model.Collector) kafkaDocument {
		t.Helper()
		doc, err := kafkaDoc(t, c, k.Brokers[0].Addr)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	lags := func(doc kafkaDocument) []string {
		var out []string
		for _, g := range doc.Groups {
			for _, topic := range g.Topics {
				for _, p := range topic.Partitions {
					out = append(out, fmt.Sprintf("%s/%s/%d=%s", g.Group, topic.Topic, p.Partition, kafkaSeconds(p.LagSeconds)))
				}
			}
		}
		return out
	}
	fetches := func(before int) int {
		n := 0
		for _, a := range k.Asked()[before:] {
			if a.API == kafkatest.Fetch {
				n++
			}
		}
		return n
	}
	c := kafkaCollector(t, func(_ *model.Collector, own *KafkaConfig) { own.LagTimestamps = true })
	asked := len(k.Asked())
	doc := scrape(c)
	// audit's offset 3 of payments is before its oldest, 7: the estimate,
	// null at a first scrape.
	want := "audit/payments/0=null billing/orders/0=30 billing/orders/1=0 billing/orders/2=null locked/orders/0=0 replay/orders/0=3600"
	// locked's error is DescribeGroups', as without the key.
	if got := strings.Join(lags(doc), " "); got != want || len(doc.Errors) != 1 {
		t.Fatalf("lags %s, errors %q; want %s", got, doc.Errors, want)
	}
	if billing := doc.Groups[1].Topics[0]; billing.Topic != "orders" || kafkaSeconds(billing.LagSeconds) != "30" {
		t.Errorf("billing's orders lag %s, want its slowest partition's", kafkaSeconds(billing.LagSeconds))
	}
	// Broker 1 leads orders 0, asked at 90 and at 20; broker 2 payments 0.
	if n := fetches(asked); n != 3 {
		t.Errorf("%d Fetch requests, want 3", n)
	}

	k.Edit(func(c *kafkatest.Cluster) {
		c.Topics[0].Partitions[0].Batches[1] = kafkatest.MessageBatch(80, 20, ms(time.Hour), ms(5*time.Second), true)
		c.Topics[0].Partitions[0].Batches[0] = kafkatest.MessageBatch(10, 70, ms(-time.Minute), ms(-time.Minute), false)
	})
	doc = scrape(c)
	if got := strings.Join(lags(doc), " "); !strings.Contains(got, "billing/orders/0=5 ") || !strings.Contains(got, "replay/orders/0=0") {
		t.Errorf("LogAppendTime and a time ahead of the scrape: %s", got)
	}

	// Compaction took the records at 80 to 89 out: the batch answered for
	// 90 is the next, whose first record is the first billing has not read.
	k.Edit(func(c *kafkatest.Cluster) {
		c.Topics[0].Partitions[0].Batches[1] = kafkatest.MessageBatch(95, 5, ms(12*time.Second), ms(10*time.Second), false)
	})
	if got := strings.Join(lags(scrape(c)), " "); !strings.Contains(got, "billing/orders/0=12 ") {
		t.Errorf("a compacted offset: %s", got)
	}

	k.Edit(func(c *kafkatest.Cluster) { c.Topics[0].Partitions[0].FetchError = kafkatest.TopicAuthorization })
	*at = at.Add(time.Minute)
	doc = scrape(c)
	if len(doc.Errors) != 2 || !strings.Contains(doc.Errors[1], "the message at 2 of the groups' committed offsets could not be read, their lag_seconds estimated; the first: orders partition 0: TOPIC_AUTHORIZATION_FAILED") {
		t.Errorf("errors %q", doc.Errors)
	}
	if got := strings.Join(lags(doc), " "); !strings.Contains(got, "billing/orders/0=null") {
		t.Errorf("a refused partition is not estimated: %s", got)
	}

	asked = len(k.Asked())
	scrape(kafkaCollector(t, nil))
	if n := fetches(asked); n != 0 {
		t.Errorf("%d Fetch requests without lag_timestamps", n)
	}
}

// A batch's header says when its messages were written: the producer's
// time, or the broker's under LogAppendTime; a batch of an older message
// format, one that ends before the offset, one cut short and one without a
// time say nothing.
func TestTheTimeABatchHeaderSays(t *testing.T) {
	header := func(magic byte, attributes uint16, base int64, lastDelta int32, first, most int64) []byte {
		b := binary.BigEndian.AppendUint64(nil, uint64(base)) //nolint:gosec // a test's
		b = append(b, make([]byte, 8)...)                     // batch length, leader epoch
		b = append(b, magic, 0, 0, 0, 0)                      // magic, crc
		b = binary.BigEndian.AppendUint16(b, attributes)
		b = binary.BigEndian.AppendUint32(b, uint32(lastDelta)) //nolint:gosec // a test's
		b = binary.BigEndian.AppendUint64(b, uint64(first))     //nolint:gosec // a test's
		return binary.BigEndian.AppendUint64(b, uint64(most))   //nolint:gosec // a test's
	}
	for name, c := range map[string]struct {
		records []byte
		offset  int64
		at      int64
		ok      bool
	}{
		"the producer's time":       {header(2, 0, 100, 9, 1000, 2000), 105, 1000, true},
		"the broker's time":         {header(2, 0x08, 100, 9, 1000, 2000), 109, 2000, true},
		"a later batch":             {header(2, 0, 100, 9, 1000, 2000), 90, 1000, true},
		"a batch before the offset": {header(2, 0, 100, 9, 1000, 2000), 110, 0, false},
		"message format v1":         {header(1, 0, 100, 9, 1000, 2000), 105, 0, false},
		"no time":                   {header(2, 0, 100, 9, -1, 2000), 105, 0, false},
		"cut short":                 {header(2, 0, 100, 9, 1000, 2000)[:42], 105, 0, false},
	} {
		if at, ok := kafkaBatchTime(c.records, c.offset); at != c.at || ok != c.ok {
			t.Errorf("%s: %d %v, want %d %v", name, at, ok, c.at, c.ok)
		}
	}
}

// A broker answers nothing of a partition whose batch does not fit in the
// bytes asked for, but for the first of a request. So the partitions a
// leader answers nothing of are asked for again with more: every one's lag
// is its message's, large batches and small, and one that has no batch at
// the offset ends the asking. A leader whose batches fill its share of the
// response limit leaves the rest estimated, and says how many.
func TestEveryPartitionOfALeaderLagsFromItsMessage(t *testing.T) {
	at := kafkaClock(t)
	k := kafkaCluster3(t, false)
	counts := []int{20_000, 10, 3_000, 0, 500, 9_000, 60_000}
	k.Edit(func(c *kafkatest.Cluster) {
		wide := kafkatest.Topic{Name: "wide"}
		offsets := map[int32]int64{}
		for i, count := range counts {
			p := kafkatest.Partition{Leader: 1, Replicas: []int32{1}, ISR: []int32{1}, Newest: int64(max(count, 1))}
			if count > 0 {
				p.Batches = []kafkatest.Batch{kafkatest.MessageBatch(0, count, at.Add(-time.Duration(i+1)*time.Minute).UnixMilli(), at.UnixMilli(), false)}
			}
			wide.Partitions = append(wide.Partitions, p)
			offsets[int32(i)] = 0 //nolint:gosec // a few partitions
		}
		c.Topics = append(c.Topics, wide)
		c.Groups = []kafkatest.Group{{Name: "all", Protocol: "consumer", State: "Empty", Coordinator: 2, Offsets: map[string]map[int32]int64{"wide": offsets}}}
	})
	scrape := func(limit model.ByteSize) (lags []string, errs []string) {
		t.Helper()
		c := kafkaCollector(t, func(c *model.Collector, own *KafkaConfig) {
			c.Limits.MaxResponseBytes, own.LagTimestamps = limit, true
		})
		doc, err := kafkaDoc(t, c, k.Brokers[0].Addr)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range kafkaGroup(t, doc, "all").Topics[0].Partitions {
			lags = append(lags, kafkaSeconds(p.LagSeconds))
		}
		return lags, doc.Errors
	}
	lags, errs := scrape(0)
	if got := strings.Join(lags, " "); got != "60 120 180 null 300 360 420" || len(errs) != 0 {
		t.Errorf("lags %s, errors %q", got, errs)
	}
	// The first batch, answered whole, takes more than the share.
	lags, errs = scrape(300 << 10)
	if lags[0] != "60" || len(errs) != 1 || !strings.Contains(errs[0], "of the groups' committed offsets could not be read, their lag_seconds estimated; the first: wide partition ") || !strings.Contains(errs[0], "broker 1's share of the response limit; raise limits.max_response_bytes") {
		t.Errorf("held to a small limit: lags %v, errors %q", lags, errs)
	}
}
