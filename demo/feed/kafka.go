package main

// The shop's Kafka cluster, three brokers that speak enough of Kafka's
// protocol for the demo's kafka collector, at the versions the collector
// sends. Its topics are the shop's events:
//
//   - orders, a partition a warehouse: an event for each order the
//     warehouse has to fulfil;
//   - parcels, a partition a warehouse: one for each parcel its line packed;
//   - payments, a partition a payment provider: one for each transaction.
//
// A consumer group's committed offsets are the world's counts too
// (fulfilment.go): the packing lines have read the orders they packed, so
// their lag is the orders that MySQL says wait to be packed, and the
// dispatch job has read the parcels it shipped, so its lag is the parcels
// in the warehouses' Redis queues. The ledger follows the payments 45
// seconds behind, and the reports job reads the orders and the payments once
// an hour, on the hour, and is gone in between.

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"net"
	"slices"
	"time"
)

const (
	// kafkaPort is the first broker's, the others' the ports after it.
	kafkaPort     = 9092
	kafkaBrokers  = 3
	ledgerDelay   = 45
	reportsPeriod = 3600
)

// kafkaTopic is a topic: at is how many messages its partition p was
// written by t seconds of the world, and retention how long, in seconds, it
// keeps them.
type kafkaTopic struct {
	name       string
	partitions int
	retention  float64
	at         func(p int, t float64) int
}

var kafkaTopics = []kafkaTopic{
	{"orders", len(warehouses), 7 * 86400, func(p int, t float64) int { return fulfilmentAt(warehouses[p], t).ordered }},
	{"parcels", len(warehouses), 3 * 86400, func(p int, t float64) int { return fulfilmentAt(warehouses[p], t).packed }},
	{"payments", len(providers), 14 * 86400, func(p int, t float64) int { return providerPayments(t)[providers[p].id] }},
}

// kafkaGroup is a consumer group: the topics it reads, its members, which
// share each topic's partitions, and committed, its offset of a topic's
// partition at t seconds of the world.
type kafkaGroup struct {
	name, state string
	members     int
	topics      []string
	committed   func(topic kafkaTopic, p int, t float64) int
}

var kafkaGroups = []kafkaGroup{
	{"packing-lines", "Stable", len(warehouses), []string{"orders"}, func(_ kafkaTopic, p int, t float64) int {
		return fulfilmentAt(warehouses[p], t).packed
	}},
	{"dispatch-job", "Stable", len(warehouses), []string{"parcels"}, func(_ kafkaTopic, p int, t float64) int {
		return fulfilmentAt(warehouses[p], t).shipped
	}},
	{"ledger", "Stable", 1, []string{"payments"}, func(topic kafkaTopic, p int, t float64) int {
		return topic.at(p, t-ledgerDelay)
	}},
	{"reports", "Empty", 0, []string{"orders", "payments"}, func(topic kafkaTopic, p int, t float64) int {
		return topic.at(p, math.Floor(t/reportsPeriod)*reportsPeriod)
	}},
}

func kafkaTopicNamed(name string) (kafkaTopic, bool) {
	i := slices.IndexFunc(kafkaTopics, func(t kafkaTopic) bool { return t.name == name })
	if i < 0 {
		return kafkaTopic{}, false
	}
	return kafkaTopics[i], true
}

// kafkaLeader is the broker, from 1, that leads partition i of a topic, and
// that coordinates group i.
func kafkaLeader(i int) int { return i%kafkaBrokers + 1 }

// kafkaWritten is when the message at offset of a partition was written, in
// seconds of the world, no later than now: the first moment the partition
// had more messages than offset.
func kafkaWritten(topic kafkaTopic, p, offset int, now float64) float64 {
	before, after := 0.0, now
	for after-before > 0.001 {
		if mid := (before + after) / 2; topic.at(p, mid) > offset {
			after = mid
		} else {
			before = mid
		}
	}
	return after
}

// The requests the brokers answer, by their key in Kafka's protocol, each at
// the one version the collector sends.
const (
	kafkaFetch          = 1
	kafkaListOffsets    = 2
	kafkaMetadata       = 3
	kafkaOffsetFetch    = 9
	kafkaDescribeGroups = 15
	kafkaListGroups     = 16
	kafkaAPIVersions    = 18
)

var kafkaAnswered = map[int]int{kafkaFetch: 4, kafkaListOffsets: 4, kafkaMetadata: 7, kafkaOffsetFetch: 8, kafkaDescribeGroups: 2, kafkaListGroups: 2, kafkaAPIVersions: 2}

// kafkaSpoken are the requests the brokers say they speak, each its key and
// its oldest and newest version: those of a broker of Kafka 4.0 by which a
// client tells its release. Only kafkaAnswered's are answered.
var kafkaSpoken = [][3]int{
	{0, 3, 12}, {kafkaFetch, 4, 17}, {kafkaListOffsets, 1, 10}, {kafkaMetadata, 0, 13}, {8, 2, 9}, {kafkaOffsetFetch, 1, 9},
	{10, 0, 6}, {11, 2, 9}, {kafkaDescribeGroups, 0, 6}, {kafkaListGroups, 0, 5}, {kafkaAPIVersions, 0, 4}, {24, 0, 5}, {29, 1, 3},
	{35, 1, 4}, {37, 0, 3}, {43, 0, 2}, {44, 0, 1}, {47, 0, 0}, {48, 0, 1}, {50, 0, 0}, {60, 0, 2}, {61, 0, 0}, {65, 0, 0}, {75, 0, 0},
}

// Kafka's error codes the brokers answer.
const (
	kafkaOffsetOutOfRange = 1
	kafkaUnknownTopic     = 3
	kafkaNotLeader        = 6
	kafkaNotCoordinator   = 16
)

// serveKafka answers the requests of a connection to a broker, one after
// another. It ends the connection on one it does not know.
func serveKafka(broker int) func(net.Listener) error {
	return func(l net.Listener) error {
		return accept(l, func(conn net.Conn) {
			for {
				var size [4]byte
				if _, err := io.ReadFull(conn, size[:]); err != nil {
					return
				}
				n := binary.BigEndian.Uint32(size[:])
				if n < 10 || n > 1<<20 {
					return
				}
				frame := make([]byte, n)
				if _, err := io.ReadFull(conn, frame); err != nil {
					return
				}
				_ = conn.SetDeadline(time.Now().Add(time.Minute))
				answer, err := kafkaAnswer(broker, frame, worldSeconds())
				if err != nil {
					return
				}
				if _, err := conn.Write(answer); err != nil {
					return
				}
			}
		})
	}
}

// kafkaAnswer is a broker's answer, with its length in front, to a request
// at t seconds of the world.
func kafkaAnswer(broker int, frame []byte, t float64) ([]byte, error) {
	r := &kafkaIn{b: frame}
	api, version := r.i16(), r.i16()
	correlation := r.i32()
	r.str() // client_id
	if answered, ok := kafkaAnswered[api]; !ok || version != answered {
		return nil, errors.New("not a request the demo's Kafka answers")
	}
	w := &kafkaOut{}
	w.i32(correlation)
	switch api {
	case kafkaAPIVersions:
		w.i16(0)
		w.i32(len(kafkaSpoken))
		for _, s := range kafkaSpoken {
			w.i16(s[0])
			w.i16(s[1])
			w.i16(s[2])
		}
		w.i32(0) // throttle_time_ms
	case kafkaMetadata:
		w.metadata()
	case kafkaListGroups:
		w.listGroups(broker)
	case kafkaDescribeGroups:
		w.describeGroups(broker, r)
	case kafkaOffsetFetch:
		w.offsetFetch(broker, r, t)
	case kafkaListOffsets:
		w.listOffsets(broker, r, t)
	case kafkaFetch:
		w.fetch(broker, r, t)
	}
	if r.short {
		return nil, io.ErrUnexpectedEOF
	}
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(w.b))), w.b...), nil // #nosec G115 -- a few KiB
}

// metadata writes the brokers, and every topic with its partitions, each on
// all three brokers and all of them in sync.
func (w *kafkaOut) metadata() {
	w.i32(0) // throttle_time_ms
	w.i32(kafkaBrokers)
	for id := 1; id <= kafkaBrokers; id++ {
		w.i32(id)
		w.str("127.0.0.1")
		w.i32(kafkaPort + id - 1)
		w.i16(-1) // rack: null
	}
	w.str("shop-events")
	w.i32(1) // the controller
	w.i32(len(kafkaTopics))
	for _, topic := range kafkaTopics {
		w.i16(0)
		w.str(topic.name)
		w.i8(0) // not internal
		w.i32(topic.partitions)
		for p := range topic.partitions {
			w.i16(0)
			w.i32(p)
			w.i32(kafkaLeader(p))
			w.i32(0) // leader_epoch
			for range 2 {
				// The replicas, the leader first, and those in sync.
				w.i32(kafkaBrokers)
				for i := range kafkaBrokers {
					w.i32(kafkaLeader(p + i))
				}
			}
			w.i32(0) // no offline replicas
		}
	}
}

func (w *kafkaOut) listGroups(broker int) {
	w.i32(0) // throttle_time_ms
	w.i16(0)
	var mine []string
	for i, g := range kafkaGroups {
		if kafkaLeader(i) == broker {
			mine = append(mine, g.name)
		}
	}
	w.i32(len(mine))
	for _, name := range mine {
		w.str(name)
		w.str("consumer")
	}
}

func (w *kafkaOut) describeGroups(broker int, r *kafkaIn) {
	w.i32(0) // throttle_time_ms
	n := r.count()
	w.i32(n)
	for range n {
		name := r.str()
		i := slices.IndexFunc(kafkaGroups, func(g kafkaGroup) bool { return g.name == name })
		if i < 0 || kafkaLeader(i) != broker {
			w.i16(kafkaNotCoordinator)
			w.str(name)
			w.str("")
			w.str("")
			w.str("")
			w.i32(0)
			continue
		}
		g := kafkaGroups[i]
		w.i16(0)
		w.str(name)
		w.str(g.state)
		w.str("consumer")
		w.str("range")
		w.i32(g.members)
		for m := range g.members {
			w.str(g.name + "-" + string(rune('a'+m)))
			w.str(g.name)
			w.str("/127.0.0.1")
			w.bytes(nil) // what it subscribes to
			w.bytes(kafkaAssignment(g, m))
		}
	}
}

// kafkaAssignment is the partitions of group g's member m, as Kafka's
// consumers write them: every topic's shared out in turn.
func kafkaAssignment(g kafkaGroup, m int) []byte {
	w := &kafkaOut{}
	w.i16(0)
	w.i32(len(g.topics))
	for _, name := range g.topics {
		topic, _ := kafkaTopicNamed(name)
		var mine []int
		for p := range topic.partitions {
			if p%g.members == m {
				mine = append(mine, p)
			}
		}
		w.str(name)
		w.i32(len(mine))
		for _, p := range mine {
			w.i32(p)
		}
	}
	w.i32(-1) // user_data: null
	return w.b
}

// offsetFetch writes every offset that each group asked for committed, at a
// version with compact lists and strings, their lengths varints one more than
// they are, and tagged fields, of which there are none, after each entry.
func (w *kafkaOut) offsetFetch(broker int, r *kafkaIn, t float64) {
	r.uvarint() // the header's tagged fields
	w.uvarint(0)
	w.i32(0) // throttle_time_ms
	n := max(r.uvarint()-1, 0)
	w.uvarint(n + 1)
	for ; n > 0 && !r.short; n-- {
		name := string(r.take(r.uvarint() - 1))
		r.uvarint() // topics: null, every one
		r.uvarint() // tagged fields
		w.compact(name)
		i := slices.IndexFunc(kafkaGroups, func(g kafkaGroup) bool { return g.name == name })
		if i < 0 || kafkaLeader(i) != broker {
			w.uvarint(1)
			w.i16(kafkaNotCoordinator)
			w.uvarint(0)
			continue
		}
		w.uvarint(len(kafkaGroups[i].topics) + 1)
		for _, name := range kafkaGroups[i].topics {
			topic, _ := kafkaTopicNamed(name)
			w.compact(name)
			w.uvarint(topic.partitions + 1)
			for p := range topic.partitions {
				w.i32(p)
				w.i64(kafkaGroups[i].committed(topic, p, t))
				w.i32(-1)    // leader_epoch
				w.uvarint(0) // metadata: null
				w.i16(0)
				w.uvarint(0)
			}
			w.uvarint(0)
		}
		w.i16(0)
		w.uvarint(0)
	}
	w.uvarint(0)
}

// kafkaError is why a broker does not answer about a topic's partition, 0
// when it does: it leads it.
func kafkaError(broker int, topic kafkaTopic, known bool, p int) int {
	switch {
	case !known || p < 0 || p >= topic.partitions:
		return kafkaUnknownTopic
	case kafkaLeader(p) != broker:
		return kafkaNotLeader
	}
	return 0
}

// listOffsets writes the newest or, for the time -2, the oldest offset of
// each partition asked for.
func (w *kafkaOut) listOffsets(broker int, r *kafkaIn, t float64) {
	r.i32() // replica_id
	r.i8()  // isolation_level
	w.i32(0)
	n := r.count()
	w.i32(n)
	for range n {
		name := r.str()
		topic, known := kafkaTopicNamed(name)
		w.str(name)
		m := r.count()
		w.i32(m)
		for range m {
			p := r.i32()
			r.i32() // current_leader_epoch
			at := t
			if r.i64() == -2 {
				at -= topic.retention
			}
			code, offset := kafkaError(broker, topic, known, p), -1
			if code == 0 {
				offset = topic.at(p, at)
			}
			w.i32(p)
			w.i16(code)
			w.i64(-1) // timestamp
			w.i64(offset)
			w.i32(0) // leader_epoch
		}
	}
}

// fetch writes the message at each partition's offset asked for, alone in a
// record batch, which carries the time it was written.
func (w *kafkaOut) fetch(broker int, r *kafkaIn, t float64) {
	for range 4 {
		r.i32() // replica_id, max_wait_ms, min_bytes and max_bytes
	}
	r.i8() // isolation_level
	w.i32(0)
	n := r.count()
	w.i32(n)
	for range n {
		name := r.str()
		topic, known := kafkaTopicNamed(name)
		w.str(name)
		m := r.count()
		w.i32(m)
		for range m {
			p, offset := r.i32(), r.i64()
			r.i32() // partition_max_bytes
			code, newest := kafkaError(broker, topic, known, p), -1
			var batch []byte
			if code == 0 {
				newest = topic.at(p, t)
				switch {
				case offset < topic.at(p, t-topic.retention) || offset > newest:
					code = kafkaOffsetOutOfRange
				case offset < newest:
					batch = kafkaBatch(offset, kafkaWritten(topic, p, offset, t))
				}
			}
			w.i32(p)
			w.i16(code)
			w.i64(newest)
			w.i64(newest)
			w.i32(-1) // aborted_transactions: null
			w.bytes(batch)
		}
	}
}

// kafkaBatch is a record batch of one empty message, at offset, written at t
// seconds of the world.
func kafkaBatch(offset int, t float64) []byte {
	written := int(epoch0.UnixMilli()) + int(t*1000)
	tail := &kafkaOut{}
	tail.i16(0) // attributes
	tail.i32(0) // last_offset_delta
	tail.i64(written)
	tail.i64(written)
	tail.i64(-1) // producer_id
	tail.i16(-1) // producer_epoch
	tail.i32(-1) // base_sequence
	tail.i32(1)  // records
	// The record's length, 6, as a varint; no attributes, no time or offset
	// past the batch's; a null key and a null value; no headers.
	tail.b = append(tail.b, 12, 0, 0, 0, 1, 1, 0)
	w := &kafkaOut{}
	w.i64(offset)
	w.i32(4 + 1 + 4 + len(tail.b)) // the batch after its length
	w.i32(0)                       // partition_leader_epoch
	w.i8(2)                        // magic
	w.b = binary.BigEndian.AppendUint32(w.b, crc32.Checksum(tail.b, crc32.MakeTable(crc32.Castagnoli)))
	return append(w.b, tail.b...)
}

// kafkaOut writes Kafka's fields.
type kafkaOut struct{ b []byte }

func (w *kafkaOut) i8(v int)  { w.b = append(w.b, byte(v)) }                          // #nosec G115 -- the field's bits
func (w *kafkaOut) i16(v int) { w.b = binary.BigEndian.AppendUint16(w.b, uint16(v)) } // #nosec G115 -- the field's bits
func (w *kafkaOut) i32(v int) { w.b = binary.BigEndian.AppendUint32(w.b, uint32(v)) } // #nosec G115 -- the field's bits
func (w *kafkaOut) i64(v int) { w.b = binary.BigEndian.AppendUint64(w.b, uint64(v)) } // #nosec G115 -- the field's bits
func (w *kafkaOut) str(s string) {
	w.i16(len(s))
	w.b = append(w.b, s...)
}

// uvarint writes a count or a length of the compact kind.
func (w *kafkaOut) uvarint(v int) { w.b = binary.AppendUvarint(w.b, uint64(v)) } // #nosec G115 -- never negative
func (w *kafkaOut) compact(s string) {
	w.uvarint(len(s) + 1)
	w.b = append(w.b, s...)
}
func (w *kafkaOut) bytes(b []byte) {
	w.i32(len(b))
	w.b = append(w.b, b...)
}

// kafkaIn reads a request's fields; short says that it ended before one.
type kafkaIn struct {
	b     []byte
	short bool
}

func (r *kafkaIn) take(n int) []byte {
	if n < 0 || n > len(r.b) {
		r.short, r.b = true, nil
		return make([]byte, 8)
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *kafkaIn) i8() int  { return int(int8(r.take(1)[0])) }                        // #nosec G115 -- the field's bits
func (r *kafkaIn) i16() int { return int(int16(binary.BigEndian.Uint16(r.take(2)))) } // #nosec G115 -- the field's bits
func (r *kafkaIn) i32() int { return int(int32(binary.BigEndian.Uint32(r.take(4)))) } // #nosec G115 -- the field's bits
func (r *kafkaIn) i64() int { return int(int64(binary.BigEndian.Uint64(r.take(8)))) } // #nosec G115 -- the field's bits

// uvarint reads a count or a length of the compact kind, none of which is
// past the bytes left by more than the one it is written larger by.
func (r *kafkaIn) uvarint() int {
	v, n := binary.Uvarint(r.b)
	if n <= 0 || v > uint64(len(r.b))+1 {
		r.short, r.b = true, nil
		return 0
	}
	r.b = r.b[n:]
	return int(v) // #nosec G115 -- at most the request's bytes
}

// str reads a string, "" for null.
func (r *kafkaIn) str() string {
	n := r.i16()
	if n < 0 {
		return ""
	}
	b := r.take(n)
	if r.short {
		return ""
	}
	return string(b)
}

// count reads how many entries a list has, no more than the bytes left.
func (r *kafkaIn) count() int {
	n := r.i32()
	if n < 0 || n > len(r.b) {
		r.short = r.short || n > len(r.b)
		return 0
	}
	return n
}
