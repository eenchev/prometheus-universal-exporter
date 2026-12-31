package kafka

import (
	"fmt"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A target may name a part of its cluster: kafka1:9092/shards/3of8 is the
// third of eight (fetch.Shard). The shards of a cluster together report what
// the cluster's own target would, each series in one of them, so a cluster
// too large for one exporter is read by several: the Target Allocator places
// each shard as the target it is. A kafka_shards discovery source writes them
// out.
//
// What costs most of a cluster is its groups, whose offsets are a series for
// each partition of each topic they read, so the groups and the topics are
// split apart, each by the hash of its name:
//
//   - A group is one shard's, with its state, its members and its lag on every
//     topic, so the lag of a topic is summed whole. The shard asks the newest
//     offsets of the partitions its groups committed offsets of, whichever
//     shard the topic is.
//   - A topic is one shard's, with its partitions, their offsets, the disk it
//     takes and its settings.
//   - The brokers, which are the cluster's, are the first shard's.
//   - A partition of __consumer_offsets, whose commits request.offset_commits
//     counts, is one shard's by its number, and with it the commits of its
//     groups, as Kafka writes all of a group's to one.
//
// Every shard asks the cluster's metadata and each broker's list of groups,
// which are an answer each, unless request.metadata_ttl has those of one
// exporter share the metadata (kafkaview.go).

// kafkaShardDoc is the part of the cluster a document is of.
type kafkaShardDoc struct {
	Number int `json:"number"`
	Of     int `json:"of"`
}

// kafkaParse reads a target of c: the broker and the shard it names.
func kafkaParse(c *model.Collector, target string) (fetch.NetAddress, fetch.Shard, error) {
	broker, part, err := fetch.CutShard(target)
	if err != nil {
		return fetch.NetAddress{}, part, err
	}
	address, err := kafkaTarget{}.Syntax().Parse(c, broker)
	return address, part, err
}

// CheckTarget checks a collector's target.
func (kafkaRequester) CheckTarget(c *model.Collector, target string, _ bool) error {
	_, _, err := kafkaParse(c, target)
	return err
}

// Label is the url label of a request of target, its shard with it.
func (kafkaRequester) Label(target string, c *model.Collector, _ fetch.RequestOverrides) (string, error) {
	address, part, err := kafkaParse(c, target)
	if err != nil {
		return "", err
	}
	return part.Of(address.URL()), nil
}

// Display renders a target for logs and labels.
func (r kafkaRequester) Display(target string) string {
	broker, part, err := fetch.CutShard(target)
	if err != nil {
		return r.BrokerTarget.Display(target)
	}
	return part.Of(r.BrokerTarget.Display(broker))
}

// ofShard says, in a refusal, whose the topics or groups counted are.
func (k *kafkaCluster) ofShard() string {
	if k.part.Whole() {
		return ""
	}
	return fmt.Sprintf(" of shard %d of %d", k.part.Index+1, k.part.Count)
}

// moreShards is the advice of a refusal to split the cluster, or to split it
// further.
func (k *kafkaCluster) moreShards() string {
	if k.part.Whole() {
		return "split the cluster into shards"
	}
	return "split the cluster into more shards"
}

// trimToShard leaves the brokers to the first shard.
func (k *kafkaCluster) trimToShard(doc *kafkaDocument) {
	if !k.part.HasNumber(0) {
		doc.Brokers = []kafkaBrokerDoc{}
	}
}

// logDirsAsked is the brokers asked for their log directories, and the
// partitions each is asked the replicas of, by topic, nil for every one it
// holds. The shard that reports the brokers asks each for all, whose bytes
// make the broker's; another asks for its own topics' alone.
func (k *kafkaCluster) logDirsAsked(doc *kafkaDocument) ([]int32, map[int32]map[string][]int32) {
	if k.part.HasNumber(0) {
		return k.brokers, nil
	}
	partitions := map[int32]map[string][]int32{}
	for _, t := range doc.Topics {
		for _, p := range t.Partitions {
			for _, broker := range p.Replicas {
				if partitions[broker] == nil {
					partitions[broker] = map[string][]int32{}
				}
				partitions[broker][t.Name] = append(partitions[broker][t.Name], p.Partition)
			}
		}
	}
	var ids []int32
	for _, id := range k.brokers {
		if partitions[id] != nil {
			ids = append(ids, id)
		}
	}
	return ids, partitions
}
