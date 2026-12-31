### What changed for you

- `examples/kafka` no longer writes `kafka_consumergroup_lag` and
  `kafka_consumergroup_current_offset`, a group's lag and offset by partition.
  The sums by topic stay. On a cluster of 3,000 groups this makes 192,000
  series in place of 792,000, and takes less than half of the memory. If a
  dashboard or an alert made for kafka_exporter reads the two, take the `#`
  off their rules [in the file](docs/KAFKA.md#kafka_exporters-series).

### Fixed

- `kafka`: a broker that takes connections and then hangs no longer fails the
  whole scrape, and with it every [shard](docs/KAFKA.md#shards). It has half of
  the time the scrape has left, and is then [among `errors`](docs/KAFKA.md#the-document),
  with the request it did not answer.
- `kafka_shards` refuses `kafka1:9092` beside `kafka://kafka1:9092`, one broker
  written twice, whose cluster was reported twice.
- `kafka`: with `offset_commits`, a static target that left an exporter during
  a scrape and came back within the hour could count the commits another
  exporter had counted.
