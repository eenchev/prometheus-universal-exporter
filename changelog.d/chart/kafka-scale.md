### New

- `allocator.staticTargets`, `allocator.probeTargets` and
  `staticTargets.config` take the `kafka_shards` discovery source, which
  splits a large Kafka cluster over the exporters
  ([Shards](docs/KAFKA.md#shards)), in an image built with the `kafka`
  request type.
