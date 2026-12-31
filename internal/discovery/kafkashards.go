package discovery

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A kafka_shards source writes out the shards of the Kafka clusters that a
// kafka collector reads, <broker>/shards/<number>of<shards>, each a target of
// its own that the target allocator places by itself, as a gcp_shards source
// does of Google Cloud projects. It asks nothing and needs no credentials.
// What each shard reads is the request type's
// (internal/fetch/kafka/kafkashards.go).
//
// Each target has these labels: __meta_kafka_shard_target, the broker as
// the source names it; __meta_kafka_shard_target_host, its host alone;
// __meta_kafka_shard, the shard's number, from 1; and __meta_kafka_shards,
// how many there are.

// MaxKafkaClusters bounds kafka_shards.targets.
const MaxKafkaClusters = 100

// KafkaShardTarget is an entry of kafka_shards.targets.
var KafkaShardTarget = regexp.MustCompile(`^((kafka|tls)://)?([A-Za-z0-9._-]{1,253}|\[[0-9A-Fa-f:.]{2,45}\])(:[0-9]{1,5})?$`)

// CheckKafkaShards checks a kafka_shards source.
func CheckKafkaShards(k *model.KafkaShardsConfig) error {
	switch {
	case len(k.Targets) == 0:
		return errors.New("kafka_shards.targets must not be empty; name a broker of each cluster to split, such as kafka1.example.com:9092")
	case len(k.Targets) > MaxKafkaClusters:
		return fmt.Errorf("kafka_shards.targets has %d entries, more than %d", len(k.Targets), MaxKafkaClusters)
	case k.Shards < 1 || k.Shards > fetch.MaxShards:
		return fmt.Errorf("kafka_shards.shards is %d; want 1 to %d", k.Shards, fetch.MaxShards)
	}
	for i, t := range k.Targets {
		m := KafkaShardTarget.FindStringSubmatch(t)
		if m == nil {
			return fmt.Errorf("kafka_shards.targets[%d] %q is no broker; write host, host:9092 or tls://host:9093", i, t)
		}
		if port, _ := strconv.Atoi(strings.TrimPrefix(m[4], ":")); m[4] != "" && (port < 1 || port > 65535) {
			return fmt.Errorf("kafka_shards.targets[%d] %q has a port that is not from 1 to 65535", i, t)
		}
		if slices.ContainsFunc(k.Targets[:i], func(other string) bool { return kafkaListener(other) == kafkaListener(t) }) {
			return fmt.Errorf("kafka_shards.targets lists %s twice", t)
		}
	}
	return nil
}

// kafkaBroker is a broker as a shard's target names it: in lower case, as
// host names are compared, and with its port, 9092 when it names none.
func kafkaBroker(target string) string {
	target = strings.ToLower(target)
	if m := KafkaShardTarget.FindStringSubmatch(target); m != nil && m[4] == "" {
		target += ":9092"
	}
	return target
}

// kafkaListener is a broker without the scheme of plaintext, which a target
// may leave out.
func kafkaListener(target string) string {
	return strings.TrimPrefix(kafkaBroker(target), "kafka://")
}

// RefreshKafkaShards is every shard of k's clusters, with their labels, the
// labels mapping applied. More than limit is refused.
func RefreshKafkaShards(k *model.KafkaShardsConfig, mapping map[string]string, limit int) ([]Target, error) {
	return writeShards(k.Targets, k.Shards, mapping, limit, func(target string) (string, map[string]string) {
		host := strings.ToLower(KafkaShardTarget.ReplaceAllString(target, "$3"))
		return kafkaBroker(target), map[string]string{"__meta_kafka_shard_target": target, "__meta_kafka_shard_target_host": strings.Trim(host, "[]")}
	}, "__meta_kafka_shard")
}
