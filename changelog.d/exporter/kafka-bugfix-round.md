### Fixed

- `kafka`: with `log_dirs`, a topic's `disk_bytes` dropped when a broker's disk
  failed, as if the topic had shrunk. It is now
  [`null`](docs/KAFKA.md#the-document) while a replica is on that disk.
- `kafka`: a topic's `messages` could be negative while its messages were
  deleted as fast as they were read, as Kafka Streams does with its
  repartition topics.
- `kafka`: patterns of `include_topics`, `exclude_topics`, `include_groups` or
  `exclude_groups` that compile one by one but not together, such as a `\Q`
  without its `\E`, were ignored, so every topic or group was reported. The
  configuration is now refused.
