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
