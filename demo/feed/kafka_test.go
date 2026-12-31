package main

import (
	"math"
	"testing"
)

// The Kafka cluster agrees with the fulfilment: the packing lines' lag is
// the orders that wait to be packed and the dispatch job's the parcels that
// wait to be shipped, and the payments' partitions add up to the orders. No
// group is ahead of its topic or behind its retention, and no offset ever
// goes down.
func TestKafkaAgreesWithTheFulfilment(t *testing.T) {
	const start = 40 * 86400
	before := map[string]int{}
	for at := float64(start); at < start+2*3600; at += 97 {
		waiting := map[string]int{}
		payments, placed := 0, allOrdersAt(at)
		for _, w := range warehouses {
			f := fulfilmentAt(w, at)
			waiting["packing-lines"] += f.ordered - f.packed
			waiting["dispatch-job"] += f.packed - f.shipped
		}
		lag := map[string]int{}
		for _, g := range kafkaGroups {
			for _, name := range g.topics {
				topic, known := kafkaTopicNamed(name)
				if !known {
					t.Fatalf("%s reads %s, which is no topic", g.name, name)
				}
				for p := range topic.partitions {
					newest, oldest, committed := topic.at(p, at), topic.at(p, at-topic.retention), g.committed(topic, p, at)
					if committed > newest || committed < oldest {
						t.Fatalf("%s committed %d of %s partition %d, which has %d to %d", g.name, committed, name, p, oldest, newest)
					}
					lag[g.name] += newest - committed
					for key, value := range map[string]int{name: newest, g.name + name: committed} {
						key += string(rune('0' + p))
						if value < before[key] {
							t.Fatalf("%s went from %d to %d", key, before[key], value)
						}
						before[key] = value
					}
				}
			}
		}
		topic, _ := kafkaTopicNamed("payments")
		for p := range topic.partitions {
			payments += topic.at(p, at)
		}
		if payments != placed {
			t.Fatalf("%d payments of %d orders", payments, placed)
		}
		for group, want := range waiting {
			if lag[group] != want {
				t.Fatalf("%s lags %d messages, %d wait", group, lag[group], want)
			}
		}
	}
}

// The first order a packing line has not read was placed as long ago as the
// lines take to pack one.
func TestKafkaTellsWhenAMessageWasWritten(t *testing.T) {
	const at = 40 * 86400.0
	topic, _ := kafkaTopicNamed("orders")
	for p, w := range warehouses {
		reg, _ := regionNamed(warehouseRegion(w))
		// The next order comes within one of the warehouse's intervals.
		every := 1/(reg.rate*warehouseShares[w]) + 1/reg.rate
		written := kafkaWritten(topic, p, fulfilmentAt(w, at).packed, at)
		if ago := at - written; ago > packDelay+0.01 || ago < packDelay-every || math.IsNaN(ago) {
			t.Errorf("%s's first order to pack was placed %.1f s ago, want at most %d", w, ago, packDelay)
		}
	}
}

// A request cut short, or one the brokers do not know, ends the connection
// and never takes more memory than it has bytes.
func FuzzKafkaRequests(f *testing.F) {
	for api, version := range kafkaAnswered {
		w := &kafkaOut{}
		w.i16(api)
		w.i16(version)
		w.i32(7)
		w.str("test")
		f.Add(append(w.b, 0, 2, 8, 'l', 'e', 'd', 'g', 'e', 'r', 0, 0, 0, 0))
		w.i32(1)
		w.str("orders")
		f.Add(append(w.b, make([]byte, 24)...))
	}
	f.Fuzz(func(t *testing.T, frame []byte) {
		for broker := 1; broker <= kafkaBrokers; broker++ {
			if answer, err := kafkaAnswer(broker, frame, 40*86400); err == nil && len(answer) < 8 {
				t.Fatalf("an answer of %d bytes", len(answer))
			}
		}
	})
}
