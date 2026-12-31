package kafka

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
)

// request.offset_commits: the consumer groups' offset commits, as Kafka
// keeps them, in its own topic, __consumer_offsets. A commit there is a
// record whose key is the group, the topic and the partition, and OffsetFetch
// gives only the last of them; reading the topic counts every one, so a
// group that commits, and how often, shows. KMinion reads it so.
//
// A scrape reads what each partition of the topic gained since the scrape
// before, from where that one stopped (Fetch v4, Kafka 0.11 on), and counts
// the commits by group and topic. Where each partition stopped and the
// counts are kept by cluster, as the offsets' history of the lag in seconds
// is (kafkalag.go), so the counts are counters: the first scrape of a
// cluster starts each partition at its newest offset and counts from there,
// and an exporter that starts again starts again from 0. A scrape reads at
// most kafkaCommitsBytes of a leader's partitions of the topic, and no more
// than the leader's share of the response limit (kafkaBudget.share), and a later
// one goes on from where it stopped, asking first for the partitions that
// waited longest to be read on. Scrapes of the same cluster read the topic
// one at a time, as two reading the same records at once would each count
// them.

// The topic Kafka keeps the groups' offsets in.
const kafkaOffsetsTopic = "__consumer_offsets"

var kafkaFetch = kafkaAPI{1, "Fetch", 4, false}

// kafkaCommitsBytes bounds what one scrape reads of a leader's partitions of
// the topic, every partition together, and kafkaCommitsPartitionBytes of one
// partition (Fetch's max_bytes and partition_max_bytes). A broker fills the
// bounds in the order the partitions are asked in, answers the first batch
// of the first partition that has one whole however large, cuts the
// others where the bounds end, and answers nothing of one whose next batch
// the bounds do not hold. So the partitions are asked in the order they
// were last read on (kafkaCommitState.moved): one left behind, or whose
// batch did not fit, is asked first at the next scrape, and none waits for
// ever behind partitions that always have more. The tests set smaller ones.
var (
	kafkaCommitsBytes          = hook.New[int32](4 << 20)
	kafkaCommitsPartitionBytes = hook.New[int32](1 << 20)
)

const (
	// kafkaMaxCommitCounts bounds the group and topic pairs counted of a
	// cluster; a pair past it is not counted, and the scrape says so.
	kafkaMaxCommitCounts = 100_000
	// kafkaMaxRecords bounds the records of one batch, as a batch of
	// kafkaCommitsPartitionBytes holds far fewer: a count past it is no
	// batch Kafka writes.
	kafkaMaxRecords = 1 << 20
)

// kafkaCommitKey is a group and a topic it commits offsets of.
type kafkaCommitKey struct {
	group, topic string
}

// kafkaCommitState is what is kept of a cluster's offsets topic: where each
// partition was read to, the commits counted by group and topic, and when it
// was last read. moved is the scrape, by its number in scrapes, at which each
// partition was last read on or found read to its end. reading is held by
// the scrape that reads the topic, one at a time, and only it reads or
// changes the rest.
type kafkaCommitState struct {
	next    map[int32]int64
	counts  map[kafkaCommitKey]int64
	moved   map[int32]int64
	scrapes int64
	reading chan struct{}
}

// kafkaCommitStates are the clusters' states.
var kafkaCommitStates = newKafkaClusters[*kafkaCommitState]()

// kafkaCommitDoc is the commits counted of a group and a topic.
type kafkaCommitDoc struct {
	Group   string `json:"group"`
	Topic   string `json:"topic"`
	Commits int64  `json:"commits"`
}

// commits reads, with request.offset_commits, what each partition of the
// offsets topic gained since the last scrape of the cluster, counts the
// commits of the chosen groups and topics in it, and writes every count
// into doc. A partition that could not be read is among doc's errors, and
// is read again from where it stopped at the next scrape.
func (k *kafkaCluster) commits(doc *kafkaDocument, failed func(error) bool) error {
	if !kafkaRequest(k.c).OffsetCommits {
		return nil
	}
	own := kafkaRequest(k.c)
	groupInclude, groupExclude := kafkaPattern(own.IncludeGroups), kafkaPattern(own.ExcludeGroups)
	topicInclude, topicExclude := kafkaPattern(own.IncludeTopics), kafkaPattern(own.ExcludeTopics)
	counted := func(c kafkaCommitKey) bool {
		return kafkaChosen(c.group, groupInclude, groupExclude) && kafkaChosen(c.topic, topicInclude, topicExclude)
	}
	cluster := k.clusterKey(doc)
	byLeader := map[int32][]int32{}
	for _, p := range k.offsetsTopic {
		// A group's commits are all in one partition of the topic, so the
		// shards count each once.
		if p.Leader >= 0 && k.part.HasNumber(int(p.Partition)) {
			byLeader[p.Leader] = append(byLeader[p.Leader], p.Partition)
		}
	}
	kafkaCommitStates.Lock()
	state := kafkaCommitStates.of(cluster, kafkaNow.Get()(), func() *kafkaCommitState {
		return &kafkaCommitState{next: map[int32]int64{}, counts: map[kafkaCommitKey]int64{}, moved: map[int32]int64{}, reading: make(chan struct{}, 1)}
	})
	kafkaCommitStates.trim(cluster, nil)
	kafkaCommitStates.Unlock()
	select {
	case state.reading <- struct{}{}:
		defer func() { <-state.reading }()
	case <-k.ctx.Done():
		return k.ctx.Err()
	}
	// The brokers' reads below read next and moved at once, and change
	// them only when all have ended (add).
	next, moved := state.next, state.moved
	state.scrapes++
	scrape := state.scrapes

	var mu sync.Mutex
	found := map[kafkaCommitKey]int64{}
	read := map[int32]int64{}
	var restart []int32
	var notes []string
	most := int32(min(int64(kafkaCommitsBytes.Get()), k.budget.share(len(byLeader)))) //nolint:gosec // at most the first, an int32
	for broker, err := range k.each(slices.Sorted(maps.Keys(byLeader)), func(broker int32, conn *kafkaConn) error {
		var start, ask []int32
		for _, p := range byLeader[broker] {
			if _, known := next[p]; known {
				ask = append(ask, p)
			} else {
				start = append(start, p)
			}
		}
		// The partition that waited longest to be read on first: the
		// broker fills the bounds in this order.
		slices.SortStableFunc(ask, func(a, b int32) int { return cmp.Compare(moved[a], moved[b]) })
		if len(start) > 0 {
			keys := make([]kafkaPartitionKey, len(start))
			for i, p := range start {
				keys[i] = kafkaPartitionKey{kafkaOffsetsTopic, p}
			}
			newest, err := listOffsets(conn, keys, -1)
			if err != nil {
				return err
			}
			mu.Lock()
			for _, p := range start {
				if o := newest[kafkaPartitionKey{kafkaOffsetsTopic, p}]; o.err == "" {
					read[p] = o.offset
				} else {
					notes = append(notes, fmt.Sprintf("reading %s partition %d of broker %d: %s", kafkaOffsetsTopic, p, broker, o.err))
				}
			}
			mu.Unlock()
		}
		if len(ask) == 0 {
			return nil
		}
		got, err := fetchCommits(conn, ask, next, most)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for p, part := range got {
			if part.err != "" {
				notes = append(notes, fmt.Sprintf("reading %s partition %d of broker %d: %s", kafkaOffsetsTopic, p, broker, part.err))
			}
			if part.next >= 0 {
				read[p] = part.next
			}
			if part.restart {
				restart = append(restart, p)
			}
			for c, n := range part.commits {
				if counted(c) {
					found[c] += n
				}
			}
		}
		return nil
	}) {
		err = fmt.Errorf("reading %s of broker %d: %w", kafkaOffsetsTopic, broker, err)
		if failed(err) {
			return err
		}
	}
	for _, note := range notes {
		if failed(errors.New(note)) {
			return k.ctx.Err()
		}
	}
	if state.add(read, restart, found, scrape) {
		failed(fmt.Errorf("the offset commits of more than %d groups and topics are counted; narrow request.include_groups or request.include_topics", kafkaMaxCommitCounts))
	}
	doc.OffsetCommits = state.of(counted)
	return nil
}

// add moves each partition's cursor to where it was read to, at scrape,
// drops those to start again, and adds the commits found to the counts. It
// says whether a group and topic was not counted for the cap.
func (s *kafkaCommitState) add(read map[int32]int64, restart []int32, found map[kafkaCommitKey]int64, scrape int64) bool {
	for p, offset := range read {
		s.next[p] = offset
		s.moved[p] = scrape
	}
	for _, p := range restart {
		delete(s.next, p)
		delete(s.moved, p)
	}
	full := false
	for c, n := range found {
		if _, known := s.counts[c]; !known && len(s.counts) >= kafkaMaxCommitCounts {
			full = true
			continue
		}
		s.counts[c] += n
	}
	return full
}

// of is the counts of the groups and topics counted, sorted.
func (s *kafkaCommitState) of(counted func(kafkaCommitKey) bool) []kafkaCommitDoc {
	out := make([]kafkaCommitDoc, 0, len(s.counts))
	for c, n := range s.counts {
		if counted(c) {
			out = append(out, kafkaCommitDoc{Group: c.group, Topic: c.topic, Commits: n})
		}
	}
	slices.SortFunc(out, func(a, b kafkaCommitDoc) int {
		return cmp.Or(strings.Compare(a.Group, b.Group), strings.Compare(a.Topic, b.Topic))
	})
	return out
}

// kafkaCommitPart is what was read of a partition of the offsets topic: the
// commits by group and topic, the offset to read from next, -1 when it did
// not move, and why it could not be read on, "" when it could. restart says
// the log no longer holds the offset it was read to: it is started again
// from its newest offset, as a partition not read before is.
type kafkaCommitPart struct {
	commits map[kafkaCommitKey]int64
	next    int64
	err     string
	restart bool
}

// fetchCommits asks a leader what its partitions of the offsets topic hold
// from where each was read to (Fetch v4), at most most bytes of them, and
// counts the commits in it.
func fetchCommits(conn *kafkaConn, partitions []int32, from map[int32]int64, most int32) (map[int32]kafkaCommitPart, error) {
	w := kafkaWriter{}
	w.int32(-1)   // replica_id: a client
	w.int32(0)    // max_wait_ms: what there is now
	w.int32(0)    // min_bytes
	w.int32(most) // max_bytes
	w.int8(0)     // isolation_level: read uncommitted
	w.array(1)
	w.string(kafkaOffsetsTopic)
	w.array(len(partitions))
	for _, p := range partitions {
		w.int32(p)
		w.int64(from[p])
		w.int32(kafkaCommitsPartitionBytes.Get())
	}
	r, err := conn.roundTrip(kafkaFetch, kafkaFetch.version, w.b)
	if err != nil {
		return nil, err
	}
	r.int32() // throttle_time_ms
	out := map[int32]kafkaCommitPart{}
	for n := r.array(6); n > 0; n-- {
		topic := r.string()
		for m := r.array(30); m > 0; m-- {
			p := r.int32()
			code := r.int16()
			end := r.int64() // high_watermark
			r.int64()        // last_stable_offset
			for a := r.array(16); a > 0; a-- {
				r.int64() // producer_id
				r.int64() // first_offset
			}
			records := r.bytes()
			if r.err != nil || topic != kafkaOffsetsTopic {
				continue
			}
			part := kafkaCommitPart{next: -1}
			switch code {
			case 0:
				part = readCommits(records, from[p])
				if part.next < 0 && part.err == "" && from[p] >= end {
					part.next = from[p] // read to its end: it waits for nothing
				}
			case 1: // OFFSET_OUT_OF_RANGE: the log was cut past it; start again at its end
				part.err = "OFFSET_OUT_OF_RANGE: the log no longer holds the offset read to; counting starts again at its newest offset"
				part.restart = true
			default:
				part.err = kafkaError(code)
			}
			out[p] = part
		}
	}
	if err := conn.decoded(kafkaFetch, r); err != nil {
		return nil, err
	}
	return out, nil
}

// readCommits reads record batches of the offsets topic that begin at or
// before from: the commits in them, and the offset after the last batch
// read whole. A batch cut short at the end of what the broker sent is read
// at the next scrape.
func readCommits(records []byte, from int64) kafkaCommitPart {
	part := kafkaCommitPart{commits: map[kafkaCommitKey]int64{}, next: -1}
	for len(records) >= 12 {
		base := int64(binary.BigEndian.Uint64(records))   //nolint:gosec // the field's bits
		size := int(binary.BigEndian.Uint32(records[8:])) //nolint:gosec // checked against what is left
		if 12+size > len(records) {
			break // cut short
		}
		batch := records[12 : 12+size]
		records = records[12+size:]
		last, err := readCommitBatch(batch, base, from, part.commits)
		if err != nil {
			part.err = err.Error()
			// The batch is passed over, as it cannot be read again better.
		}
		part.next = last + 1
	}
	return part
}

// readCommitBatch reads a record batch of base offset base, the batch after
// its offset and length: the commits of its records at from or later into
// counts. It returns the batch's last offset, which a batch that cannot be
// read still gives.
func readCommitBatch(batch []byte, base, from int64, counts map[kafkaCommitKey]int64) (int64, error) {
	// partition_leader_epoch int32, magic int8, crc uint32, then what the
	// crc is of: attributes int16, last_offset_delta int32, base and max
	// timestamps int64, producer_id int64, producer_epoch int16,
	// base_sequence int32, records count int32, records. A message of
	// format v0 or v1, as Kafka wrote before 0.11, has its magic where a
	// batch has, and its offset, the last of those it wraps, where a batch
	// has its base offset; it is passed over, at that offset.
	if len(batch) < 5 {
		return base, fmt.Errorf("a record batch of offset %d is %d bytes, shorter than its header", base, len(batch))
	}
	if magic := batch[4]; magic != 2 {
		return base, fmt.Errorf("a record batch of offset %d is of message format v%d, not v2, which Kafka writes from 0.11 on", base, magic)
	}
	if len(batch) < 49 {
		return base, fmt.Errorf("a record batch of offset %d is %d bytes, shorter than its header", base, len(batch))
	}
	last := base + int64(int32(binary.BigEndian.Uint32(batch[11:]))) //nolint:gosec // the field's bits
	crc := binary.BigEndian.Uint32(batch[5:])
	if crc32.Checksum(batch[9:], crc32.MakeTable(crc32.Castagnoli)) != crc {
		return last, fmt.Errorf("a record batch of offset %d does not match its CRC", base)
	}
	attributes := binary.BigEndian.Uint16(batch[9:])
	if attributes&0x20 != 0 { // a control batch: a transaction's marker
		return last, nil
	}
	count := int(int32(binary.BigEndian.Uint32(batch[45:]))) //nolint:gosec // the field's bits
	if count < 0 || count > kafkaMaxRecords {
		return last, fmt.Errorf("a record batch of offset %d claims %d records", base, count)
	}
	records := batch[49:]
	switch codec := attributes & 0x7; codec {
	case 0:
	case 1:
		z, err := gzip.NewReader(bytes.NewReader(records))
		if err != nil {
			return last, fmt.Errorf("a record batch of offset %d: gzip: %w", base, err)
		}
		records, err = io.ReadAll(io.LimitReader(z, 16<<20))
		if err != nil {
			return last, fmt.Errorf("a record batch of offset %d: gzip: %w", base, err)
		}
	default:
		return last, fmt.Errorf("a record batch of offset %d is compressed with %s, which the kafka type does not read; set offsets.topic.compression.codec to none or gzip", base, [...]string{2: "snappy", 3: "lz4", 4: "zstd", 5: "codec 5", 6: "codec 6", 7: "codec 7"}[codec])
	}
	r := kafkaReader{b: records}
	for range count {
		record := kafkaReader{b: r.varBytes()}
		record.int8()            // attributes
		record.varint()          // timestamp_delta
		delta := record.varint() // offset_delta
		key := record.varBytes()
		valueLength := record.varint() // -1: a tombstone, a commit deleted
		if r.err != nil || record.err != nil {
			return last, fmt.Errorf("a record batch of offset %d does not read as its records", base)
		}
		if base+delta < from || valueLength < 0 || key == nil {
			continue
		}
		k := kafkaReader{b: key}
		// Keys of version 0 and 1 are a commit's: the group, the topic and
		// the partition; version 2 is a group's metadata.
		if version := k.int16(); version != 0 && version != 1 {
			continue
		}
		c := kafkaCommitKey{group: k.string(), topic: k.string()}
		k.int32() // partition
		if k.err == nil {
			counts[c]++
		}
	}
	return last, nil
}
