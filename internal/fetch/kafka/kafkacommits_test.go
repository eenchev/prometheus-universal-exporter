package kafka

import (
	"encoding/binary"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/kafkatest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// commitsOf is a document's offset commits, one "group/topic=commits" each.
func commitsOf(doc kafkaDocument) []string {
	out := []string{}
	for _, c := range doc.OffsetCommits {
		out = append(out, c.Group+"/"+c.Topic+"="+strconv.FormatInt(c.Commits, 10))
	}
	return out
}

// setOffsets gives __consumer_offsets its partitions, partition i led by
// broker leaders[i] and holding batches[i] from offset 0.
func setOffsets(k *kafkatest.Cluster, leaders []int32, batches ...[]kafkatest.Batch) {
	k.Edit(func(c *kafkatest.Cluster) {
		var partitions []kafkatest.Partition
		for i, b := range batches {
			p := kafkatest.Partition{Leader: leaders[i], Replicas: []int32{leaders[i]}, ISR: []int32{leaders[i]}, Batches: b}
			if len(b) > 0 {
				p.Newest = b[len(b)-1].Last + 1
			}
			partitions = append(partitions, p)
		}
		for i := range c.Topics {
			if c.Topics[i].Name == kafkaOffsetsTopic {
				c.Topics[i].Partitions = partitions
			}
		}
	})
}

// With request.offset_commits, a scrape reads what each partition of
// __consumer_offsets gained since the scrape before, of every leader, and
// counts the commits in it by group and topic, from the first scrape on: a
// commit's record of either key version, in a batch uncompressed or
// gzipped, counts; a deletion of one, a group's metadata and a control
// batch do not. The counts are kept from one scrape to the next, and a
// scrape that reads nothing new keeps them. A batch compressed otherwise is
// passed over and named among the errors, and those after it read; a
// partition whose log no longer holds the offset read to says so, and is
// read again from its newest offset. The groups and topics chosen are
// counted alone. Without the key Fetch is not sent and the document has no
// counts.
func TestAKafkaScrapeCountsTheOffsetCommits(t *testing.T) {
	k := kafkaCluster3(t, false)
	setOffsets(k, []int32{1, 2}, nil, nil)
	c := kafkaCollector(t, func(_ *model.Collector, own *KafkaConfig) { own.OffsetCommits = true })
	scrape := func(c *model.Collector) kafkaDocument {
		t.Helper()
		doc, err := kafkaDoc(t, c, k.Brokers[0].Addr)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	if doc := scrape(c); doc.OffsetCommits == nil || len(doc.OffsetCommits) != 0 || len(doc.Errors) != 1 {
		t.Fatalf("the first scrape: commits %v, errors %q", commitsOf(doc), doc.Errors)
	}

	orders := kafkatest.Commit{Group: "billing", Topic: "orders"}
	setOffsets(k, []int32{1, 2},
		[]kafkatest.Batch{
			kafkatest.CommitBatch(0, 0, false, orders, orders, kafkatest.Commit{Group: "audit", Topic: "payments"},
				kafkatest.Commit{Group: "billing", Topic: "orders", Tombstone: true}, kafkatest.Commit{Group: "billing", Metadata: true}),
			kafkatest.CommitBatch(5, 1, false, orders),
		},
		[]kafkatest.Batch{
			kafkatest.CommitBatch(0, 0, true, orders),
			kafkatest.CommitBatch(1, 0, false, kafkatest.Commit{Group: "billing", Topic: "payments"}),
		})
	want := []string{"audit/payments=1", "billing/orders=3", "billing/payments=1"}
	if got := commitsOf(scrape(c)); !slices.Equal(got, want) {
		t.Errorf("after the commits: %v, want %v", got, want)
	}
	if got := commitsOf(scrape(c)); !slices.Equal(got, want) {
		t.Errorf("a scrape that reads nothing new: %v, want %v", got, want)
	}

	k.Edit(func(cl *kafkatest.Cluster) {
		for i := range cl.Topics {
			if cl.Topics[i].Name == kafkaOffsetsTopic {
				p := &cl.Topics[i].Partitions[0]
				p.Batches = append(p.Batches, kafkatest.CommitBatch(6, 2, false, orders), kafkatest.CommitBatch(7, 0, false, orders))
				p.Newest = 8
				// Partition 1's log was cut past where it was read to.
				q := &cl.Topics[i].Partitions[1]
				q.Oldest, q.Newest, q.Batches = 10, 12, nil
			}
		}
	})
	doc := scrape(c)
	if got := commitsOf(doc); !slices.Equal(got, []string{"audit/payments=1", "billing/orders=4", "billing/payments=1"}) {
		t.Errorf("past a batch of snappy: %v", got)
	}
	joined := strings.Join(doc.Errors, "\n")
	if !strings.Contains(joined, "compressed with snappy, which the kafka type does not read") || !strings.Contains(joined, "partition 1 of broker 2: OFFSET_OUT_OF_RANGE") {
		t.Errorf("errors %q", doc.Errors)
	}
	k.Edit(func(cl *kafkatest.Cluster) {
		for i := range cl.Topics {
			if cl.Topics[i].Name == kafkaOffsetsTopic {
				q := &cl.Topics[i].Partitions[1]
				q.Batches = []kafkatest.Batch{kafkatest.CommitBatch(12, 0, false, kafkatest.Commit{Group: "billing", Topic: "payments"})}
				q.Newest = 13
			}
		}
	})
	if doc := scrape(c); !slices.Contains(commitsOf(doc), "billing/payments=1") || len(doc.Errors) != 1 {
		t.Errorf("started again at the newest offset, so the commit at it is not counted: %v, errors %q", commitsOf(doc), doc.Errors)
	}
	if doc := scrape(c); !slices.Contains(commitsOf(doc), "billing/payments=1") {
		t.Errorf("a scrape after it: %v", commitsOf(doc))
	}

	narrow := kafkaCollector(t, func(_ *model.Collector, own *KafkaConfig) {
		own.OffsetCommits, own.ExcludeGroups, own.ExcludeTopics = true, []string{"audit"}, []string{"payments"}
	})
	if got := commitsOf(scrape(narrow)); !slices.Equal(got, []string{"billing/orders=4"}) {
		t.Errorf("the chosen groups and topics alone: %v", got)
	}

	before := 0
	for _, a := range k.Asked() {
		if a.API == kafkatest.Fetch {
			before++
		}
	}
	if doc := scrape(kafkaCollector(t, nil)); doc.OffsetCommits != nil {
		t.Errorf("without the key: %v", commitsOf(doc))
	}
	after := 0
	for _, a := range k.Asked() {
		if a.API == kafkatest.Fetch {
			after++
		}
	}
	if after != before || before == 0 {
		t.Errorf("Fetch sent %d times before the scrape without the key and %d after", before, after)
	}
}

// legacyMessage is a message of format v1, as Kafka wrote before 0.11, at
// offset, with a key and a value of value bytes: its offset and size, then
// its crc, magic, attributes, timestamp, key and value.
func legacyMessage(offset int64, value int) []byte {
	msg := []byte{0, 0, 0, 0, 1, 0}
	msg = binary.BigEndian.AppendUint64(msg, 1_764_000_000_000) // the timestamp
	msg = binary.BigEndian.AppendUint32(msg, 1)
	msg = append(msg, 'k')
	msg = binary.BigEndian.AppendUint32(msg, uint32(value)) //nolint:gosec // a small value
	msg = append(msg, make([]byte, value)...)
	out := binary.BigEndian.AppendUint64(nil, uint64(offset))  //nolint:gosec // a small offset
	out = binary.BigEndian.AppendUint32(out, uint32(len(msg))) //nolint:gosec // a small message
	return append(out, msg...)
}

// A record batch that does not match its CRC is passed over and named, and
// the partition read on past it. So is a message of format v0 or v1, small
// or large, at its own offset: one smaller than a batch's header was taken
// for a batch cut short, and the partition read no further, and in a larger
// one the batch's last offset is not one.
func TestACorruptCommitBatchIsPassedOver(t *testing.T) {
	good := kafkatest.CommitBatch(0, 0, false, kafkatest.Commit{Group: "g", Topic: "t"})
	bad := kafkatest.CommitBatch(1, 0, false, kafkatest.Commit{Group: "g", Topic: "t"})
	bad.Raw[len(bad.Raw)-1] ^= 0xff
	part := readCommits(append(append([]byte{}, bad.Raw...), good.Raw...), 0)
	if !strings.Contains(part.err, "does not match its CRC") || part.commits[kafkaCommitKey{"g", "t"}] != 1 || part.next != 1 {
		t.Errorf("err %q, commits %v, next %d", part.err, part.commits, part.next)
	}
	for _, value := range []int{1, 200} {
		early := kafkatest.CommitBatch(4, 0, false, kafkatest.Commit{Group: "g", Topic: "t"})
		part = readCommits(append(append([]byte{}, early.Raw...), legacyMessage(5, value)...), 4)
		if !strings.Contains(part.err, "a record batch of offset 5 is of message format v1") || part.commits[kafkaCommitKey{"g", "t"}] != 1 || part.next != 6 {
			t.Errorf("a v1 message of %d bytes of value: err %q, commits %v, next %d", value, part.err, part.commits, part.next)
		}
	}
	// A batch cut short at the end is left for the next scrape.
	part = readCommits(good.Raw[:len(good.Raw)-3], 0)
	if part.next != -1 || len(part.commits) != 0 {
		t.Errorf("a batch cut short: next %d, commits %v", part.next, part.commits)
	}
}

// A broker fills a Fetch's bounds in the order of its partitions, answers
// the first batch of the first partition that has one whole, and cuts the
// others. So a partition that always has more to read would leave those
// asked after it unread for ever, and a batch larger than the bounds would
// be cut short at every scrape. The partition that waited longest to be
// read on is asked first: one left behind is read at the next scrape, its
// batch whole however large.
func TestAPartitionOfTheOffsetsTopicLeftBehindIsAskedFirst(t *testing.T) {
	orders := kafkatest.Commit{Group: "billing", Topic: "orders"}
	payments := kafkatest.Commit{Group: "audit", Topic: "payments"}
	size := int32(len(kafkatest.CommitBatch(0, 0, false, orders).Raw)) //nolint:gosec // a small batch
	t.Cleanup(kafkaCommitsBytes.Set(size))
	t.Cleanup(kafkaCommitsPartitionBytes.Set(size))

	k := kafkaCluster3(t, false)
	setOffsets(k, []int32{1, 1}, nil, nil)
	c := kafkaCollector(t, func(_ *model.Collector, own *KafkaConfig) { own.OffsetCommits = true })
	scrape := func() []string {
		t.Helper()
		doc, err := kafkaDoc(t, c, k.Brokers[0].Addr)
		if err != nil {
			t.Fatal(err)
		}
		return commitsOf(doc)
	}
	scrape()
	// Partition 0 gains a batch of one commit at every scrape, more than
	// the bounds take with what it has; partition 1 one batch of two
	// commits, larger than the bounds.
	var busy []kafkatest.Batch
	got := []string{}
	for i := range 4 {
		for len(busy) < i+2 {
			busy = append(busy, kafkatest.CommitBatch(int64(len(busy)), 0, false, orders))
		}
		setOffsets(k, []int32{1, 1}, busy, []kafkatest.Batch{kafkatest.CommitBatch(0, 0, false, payments, payments)})
		got = scrape()
	}
	if !slices.Contains(got, "audit/payments=2") || !slices.Contains(got, "billing/orders=3") {
		t.Errorf("after 4 scrapes: %v, want audit/payments=2 and billing/orders=3", got)
	}
}

// Scrapes of one cluster read its offsets topic one at a time: two reading
// the same records at once would each count them. The topic has one
// partition here, so a scrape sends one Fetch.
func TestScrapesOfAClusterReadItsOffsetCommitsOneAtATime(t *testing.T) {
	k := kafkaCluster3(t, false)
	setOffsets(k, []int32{1}, nil)
	c := kafkaCollector(t, func(_ *model.Collector, own *KafkaConfig) { own.OffsetCommits = true })
	if _, err := kafkaDoc(t, c, k.Brokers[0].Addr); err != nil {
		t.Fatal(err)
	}
	setOffsets(k, []int32{1}, []kafkatest.Batch{kafkatest.CommitBatch(0, 0, false, kafkatest.Commit{Group: "billing", Topic: "orders"})})

	// The first Fetch is held until the second scrape had time to send its
	// own.
	var fetches atomic.Int32
	held, release := make(chan struct{}), make(chan struct{})
	k.Edit(func(cl *kafkatest.Cluster) {
		cl.Wait = func(_ int32, api int16) {
			if api == kafkatest.Fetch && fetches.Add(1) == 1 {
				close(held)
				<-release
			}
		}
	})
	errs := make(chan error, 2)
	scrape := func() {
		_, err := kafkaDoc(t, c, k.Brokers[0].Addr)
		errs <- err
	}
	go scrape()
	<-held
	go scrape()
	deadline := time.Now().Add(500 * time.Millisecond)
	for fetches.Load() == 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	during := fetches.Load()
	close(release)
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	doc, err := kafkaDoc(t, c, k.Brokers[0].Addr)
	if err != nil {
		t.Fatal(err)
	}
	if got := commitsOf(doc); during != 1 || !slices.Equal(got, []string{"billing/orders=1"}) {
		t.Errorf("%d Fetches while the first was held; commits %v, want billing/orders=1", during, got)
	}
}

// What a scrape reads of the offsets topic is held to a share of the
// response limit, whatever waits there: a backlog larger than the limit on
// every leader is read over several scrapes, none of which fails, and is
// counted whole. Read at the bound of each leader alone, it would pass the
// limit at every scrape, and never be read on.
func TestABacklogOfOffsetCommitsStaysWithinTheResponseLimit(t *testing.T) {
	const limit = 64 << 10
	k := kafkaCluster3(t, false)
	leaders := []int32{1, 2, 3}
	setOffsets(k, leaders, nil, nil, nil)
	c := kafkaCollector(t, func(c *model.Collector, own *KafkaConfig) {
		c.Limits.MaxResponseBytes, own.OffsetCommits = limit, true
	})
	if _, err := kafkaDoc(t, c, k.Brokers[0].Addr); err != nil {
		t.Fatal(err)
	}
	commits := slices.Repeat([]kafkatest.Commit{{Group: "billing", Topic: "orders"}}, 100)
	var backlog []kafkatest.Batch
	size := 0
	for size < limit {
		b := kafkatest.CommitBatch(int64(len(backlog)*len(commits)), 0, false, commits...)
		backlog, size = append(backlog, b), size+len(b.Raw)
	}
	setOffsets(k, leaders, backlog, backlog, backlog)
	want := []string{"billing/orders=" + strconv.Itoa(3*len(backlog)*len(commits))}
	var got []string
	for scrapes := 0; scrapes < 40 && !slices.Equal(got, want); scrapes++ {
		doc, err := kafkaDoc(t, c, k.Brokers[0].Addr)
		if err != nil {
			t.Fatalf("scrape %d of the backlog: %v", scrapes+1, err)
		}
		got = commitsOf(doc)
	}
	if !slices.Equal(got, want) {
		t.Errorf("commits %v, want %v", got, want)
	}
}

// A static target that is in force no more, as a shard the target allocator
// gives to another exporter, is forgotten: when it comes back its commits
// are counted from then on, not those made meanwhile, which the other
// exporter counted. A target that stays keeps its counts.
func TestAStaticTargetThatLeftStartsItsCommitCountsAgain(t *testing.T) {
	k := kafkaCluster3(t, false)
	setOffsets(k, []int32{1}, nil)
	c := kafkaCollector(t, func(_ *model.Collector, own *KafkaConfig) { own.OffsetCommits = true })
	moves, stays := k.Brokers[0].Addr+"/shards/1of1", k.Brokers[0].Addr
	follow := func(targets ...string) {
		var in []model.StaticTarget
		for _, target := range targets {
			in = append(in, model.StaticTarget{Collector: c.Name, Target: target})
		}
		fetch.FollowConfiguration([]model.Collector{*c}, in)
	}
	t.Cleanup(func() {
		fetch.FollowConfiguration(nil, nil)
		// Else the pool of kept connections would keep none for the tests
		// after this one, whose collectors no configuration has.
		fetch.CloseConnections()
	})
	counts := func(target string) string {
		t.Helper()
		doc, err := kafkaDoc(t, c, target)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(commitsOf(doc), " ")
	}
	orders := kafkatest.Commit{Group: "billing", Topic: "orders"}
	first := kafkatest.CommitBatch(0, 0, false, orders)
	follow(moves, stays)
	counts(moves)
	counts(stays)
	setOffsets(k, []int32{1}, []kafkatest.Batch{first})
	if a, b := counts(moves), counts(stays); a != "billing/orders=1" || b != a {
		t.Fatalf("after a commit: %q and %q", a, b)
	}
	follow(stays)
	counts(moves) // a scrape that had begun before it left
	setOffsets(k, []int32{1}, []kafkatest.Batch{first, kafkatest.CommitBatch(1, 0, false, orders)})
	follow(stays, moves)
	if a, b := counts(moves), counts(stays); a != "" || b != "billing/orders=2" {
		t.Errorf("after one left and came back: %q and %q, want none and billing/orders=2", a, b)
	}
}
