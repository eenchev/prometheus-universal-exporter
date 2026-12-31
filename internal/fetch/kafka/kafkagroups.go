package kafka

import (
	"fmt"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// consumerGroups asks a coordinator, by ConsumerGroupDescribe v0 (Kafka 3.7
// on), the state and members of the groups at indexes that DescribeGroups
// described as dead or did not find, which are those of Kafka 4's consumer
// protocol (KIP-848). A group it does not find either is one of the
// classic protocol that is gone, and keeps what DescribeGroups said.
func consumerGroups(conn *kafkaConn, groups []kafkaGroupDoc, indexes []int, chosen map[string]bool) error {
	w := kafkaWriter{}
	w.compactArray(len(indexes))
	at := map[string]int{}
	for _, i := range indexes {
		w.compactString(groups[i].Group)
		at[groups[i].Group] = i
	}
	w.bool(false) // include_authorized_operations
	w.noTags()
	r, err := conn.roundTrip(kafkaConsumerGroupDescribe, kafkaConsumerGroupDescribe.version, w.b)
	if err != nil {
		return err
	}
	r.int32() // throttle_time_ms
	for n := r.compactArray(20); n > 0; n-- {
		code := r.int16()
		said, _ := r.compactNullableString()
		name, state := r.compactString(), r.compactString()
		r.int32()         // group_epoch
		r.int32()         // assignment_epoch
		r.compactString() // assignor_name
		members := r.compactArray(30)
		assigned := kafkaAssigned{}
		for range members {
			r.compactString()         // member_id
			r.compactNullableString() // instance_id
			r.compactNullableString() // rack_id
			r.int32()                 // member_epoch
			r.compactString()         // client_id
			r.compactString()         // client_host
			for t := r.compactArray(1); t > 0; t-- {
				r.compactString() // subscribed_topic_names
			}
			r.compactNullableString() // subscribed_topic_regex
			member := map[string]int{}
			for target := range 2 { // assignment, target_assignment
				for t := r.compactArray(19); t > 0; t-- {
					r.take(16) // topic_id
					topic := r.compactString()
					partitions := r.compactArray(4)
					for range partitions {
						r.int32()
					}
					if target == 0 {
						member[topic] += partitions
					}
					r.skipTags()
				}
				r.skipTags()
			}
			assigned.add(member)
			r.skipTags()
		}
		r.int32() // authorized_operations
		r.skipTags()
		i, ok := at[name]
		if !ok || r.err != nil || code == 69 { // GROUP_ID_NOT_FOUND: not of the consumer protocol
			continue
		}
		g := &groups[i]
		g.GroupProtocol, g.State, g.Members, g.Assignments, g.Error = "consumer", nil, nil, nil, ""
		if code != 0 {
			if said == "" {
				said = kafkaError(code)
			}
			g.Error = fmt.Sprintf("describing group %q: %s", name, fetch.BrokerSaid(said))
			continue
		}
		g.State, g.Members, g.Assignments = &state, &members, assigned.of(chosen)
	}
	r.skipTags()
	return conn.decoded(kafkaConsumerGroupDescribe, r)
}

// kafkaOffsetFetchGroups is OffsetFetch at the version, flexible, that asks
// many groups' offsets at once, which Kafka 3.0 and later speak.
var kafkaOffsetFetchGroups = kafkaAPI{9, "OffsetFetch", 8, true}

// committed asks a coordinator the offsets that the groups at indexes
// committed, of every topic, and keeps those of the chosen topics: in one
// request of a coordinator that speaks it, and else in one for each group.
func committed(conn *kafkaConn, groups []kafkaGroupDoc, indexes []int, chosen map[string]bool) error {
	if conn.speaks(kafkaOffsetFetchGroups) {
		return committedAtOnce(conn, groups, indexes, chosen)
	}
	for _, i := range indexes {
		if err := committedOf(conn, &groups[i], chosen); err != nil {
			return err
		}
	}
	return nil
}

// committedOf asks the offsets g committed (OffsetFetch v5).
func committedOf(conn *kafkaConn, g *kafkaGroupDoc, chosen map[string]bool) error {
	w := kafkaWriter{}
	w.string(g.Group)
	w.array(-1) // every topic
	r, err := conn.roundTrip(kafkaOffsetFetch, kafkaOffsetFetch.version, w.b)
	if err != nil {
		return err
	}
	r.int32() // throttle_time_ms
	for n := r.array(6); n > 0; n-- {
		t := kafkaGroupTopicDoc{Group: g.Group, Topic: r.string(), Partitions: []kafkaGroupPartitionDoc{}}
		for m := r.array(18); m > 0; m-- {
			p := kafkaGroupPartitionDoc{Partition: r.int32(), Committed: r.int64()}
			r.int32()          // committed_leader_epoch
			r.nullableString() // metadata
			if code := r.int16(); code != 0 {
				p.Error = kafkaError(code)
			}
			t.Partitions = append(t.Partitions, p)
		}
		if chosen[t.Topic] {
			g.Topics = append(g.Topics, t)
		}
	}
	code := r.int16()
	if err := conn.decoded(kafkaOffsetFetch, r); err != nil {
		return err
	}
	g.committedEnd(code)
	return nil
}

// committedAtOnce asks the offsets that the groups at indexes committed in
// one request (OffsetFetch v8). A group the coordinator refuses has an error
// of its own, as has one its answer leaves out.
func committedAtOnce(conn *kafkaConn, groups []kafkaGroupDoc, indexes []int, chosen map[string]bool) error {
	w := kafkaWriter{}
	w.compactArray(len(indexes))
	at := make(map[string]int, len(indexes))
	for _, i := range indexes {
		w.compactString(groups[i].Group)
		w.compactArray(-1) // every topic
		w.noTags()
		at[groups[i].Group] = i
	}
	w.bool(false) // require_stable: the offsets of a transaction under way do not hold it up
	w.noTags()
	r, err := conn.roundTrip(kafkaOffsetFetchGroups, kafkaOffsetFetchGroups.version, w.b)
	if err != nil {
		return err
	}
	r.int32() // throttle_time_ms
	for n := r.compactArray(5); n > 0; n-- {
		name := r.compactString()
		var topics []kafkaGroupTopicDoc
		for m := r.compactArray(3); m > 0; m-- {
			topic := r.compactString()
			count := r.compactArray(20)
			t := kafkaGroupTopicDoc{Group: name, Topic: topic, Partitions: make([]kafkaGroupPartitionDoc, 0, count)}
			for range count {
				p := kafkaGroupPartitionDoc{Partition: r.int32(), Committed: r.int64()}
				r.int32()                 // committed_leader_epoch
				r.compactNullableString() // metadata
				if code := r.int16(); code != 0 {
					p.Error = kafkaError(code)
				}
				r.skipTags()
				t.Partitions = append(t.Partitions, p)
			}
			r.skipTags()
			if chosen[topic] {
				topics = append(topics, t)
			}
		}
		code := r.int16()
		r.skipTags()
		if i, asked := at[name]; asked && r.err == nil {
			delete(at, name)
			groups[i].Topics = append(groups[i].Topics, topics...)
			groups[i].committedEnd(code)
		}
	}
	r.skipTags()
	if err := conn.decoded(kafkaOffsetFetchGroups, r); err != nil {
		return err
	}
	for _, i := range at {
		if groups[i].Error == "" {
			groups[i].Error = fmt.Sprintf("fetching the offsets of group %q: not in the coordinator's answer", groups[i].Group)
		}
	}
	return nil
}

// committedEnd ends the reading of the offsets g committed, which its
// coordinator answered with code: they are sorted, and a refusal is g's
// error unless it has one.
func (g *kafkaGroupDoc) committedEnd(code int16) {
	if code != 0 && g.Error == "" {
		g.Error = fmt.Sprintf("fetching the offsets of group %q: %s", g.Group, kafkaError(code))
	}
	slices.SortFunc(g.Topics, func(a, b kafkaGroupTopicDoc) int { return strings.Compare(a.Topic, b.Topic) })
	for _, t := range g.Topics {
		slices.SortFunc(t.Partitions, func(a, b kafkaGroupPartitionDoc) int { return int(a.Partition - b.Partition) })
	}
}

// kafkaAssigned is what a group's members are given, by topic: how many
// members, and how many partitions in all.
type kafkaAssigned map[string]*kafkaAssignmentDoc

// add takes a member's assignment: its partitions, by topic.
func (a kafkaAssigned) add(member map[string]int) {
	for topic, partitions := range member {
		if partitions == 0 {
			continue
		}
		d := a[topic]
		if d == nil {
			d = &kafkaAssignmentDoc{Topic: topic}
			a[topic] = d
		}
		d.Members++
		d.Partitions += partitions
	}
}

// classic takes a member's assignment as a group of the classic protocol
// with consumers writes it, the consumer protocol's: its version, then each
// topic and its partitions, then what the assignor adds, which is not read.
// One that does not read so, as another assignor may write, is passed
// over.
func (a kafkaAssigned) classic(raw []byte) {
	if len(raw) == 0 {
		return
	}
	r := kafkaReader{b: raw}
	r.int16() // version
	member := map[string]int{}
	for n := r.array(6); n > 0; n-- {
		topic := r.string()
		partitions := r.array(4)
		for range partitions {
			r.int32()
		}
		member[topic] += partitions
	}
	if r.err == nil {
		a.add(member)
	}
}

// of is the assignments of the chosen topics, by name.
func (a kafkaAssigned) of(chosen map[string]bool) []kafkaAssignmentDoc {
	out := []kafkaAssignmentDoc{}
	for topic, d := range a {
		if chosen[topic] {
			out = append(out, *d)
		}
	}
	slices.SortFunc(out, func(x, y kafkaAssignmentDoc) int { return strings.Compare(x.Topic, y.Topic) })
	return out
}
