### What changed for you

- `examples/kafka`: `kafka_brokers` is written only for a document that has
  brokers, which one of a [shard](docs/KAFKA.md#shards) but the first has not.

### New

- `kafka`: a cluster too large for one exporter can be split into
  [shards](docs/KAFKA.md#shards), which the
  [Target Allocator](docs/ALLOCATOR.md) spreads over its exporters. The new
  `kafka_shards` discovery source writes them out, as targets such as
  `kafka1.example.com:9092/shards/3of8`. Each group, topic and broker is in
  one shard, so nothing is counted twice, and a group's lag on a topic stays
  whole. Nothing is split unless you configure it.
- `kafka`: `request.max_groups` and `request.max_partitions` set how many
  groups and partitions a scrape may read. They were fixed at 1,000 and
  10,000, which remain the [defaults](docs/KAFKA.md#limits).
- `kafka`: `ahead`, beside a group's `lag`, is how far its committed offsets
  are [past the end of the topic](docs/KAFKA.md#the-document), as after the
  topic lost messages or was made again, when `lag` reads 0.
- `examples/kafka`: `kafka_consumergroup_state`, the state each group is in,
  and `kafka_consumergroup_ahead_sum`.

### Fixed

- `kafka`: with Kafka 3.0 and later, the committed offsets of up to 500
  groups are asked for in one request, not one group at a time, so a cluster
  of many groups is read faster and loads its brokers less.
- `kafka`: of clusters with more than 50,000 partitions together, some never
  had a `lag_seconds`, as each one's scrape dropped what was kept of
  another. Each partition now keeps fewer offsets instead, up to 400,000
  partitions.
