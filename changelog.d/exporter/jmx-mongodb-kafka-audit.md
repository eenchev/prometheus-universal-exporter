### What changed for you

- `kafka`: a group's `lag` and `lag_seconds` on a topic are `null` while the
  newest offset of a partition it has committed to cannot be read, as when
  the partition's leader is down. They were those of the other partitions,
  so a group's lag seemed to fall, even to 0, when a broker failed. Alert on
  the series missing too, or on the partitions offline.
- `mongodb`: `collections` and `indexes` have time series collections too,
  whose `count` is `null`: a rule that reads `.count` selects those that
  have one, as in the [example](examples/mongodb/config.yaml).

### Fixed

- `jmx`: a pattern that matched more than 1,001 MBeans, as `*:*` does on a
  busy Kafka broker, lost the others without an error. All are read, up to
  the 10,000 past which the scrape fails.
- `jmx`: an entry whose quoted value has an escaped `*` or `?`, such as
  `app:name="a\*b"`, failed every scrape, and an MBean that two entries name
  with its properties in another order was read twice.
- `mongodb`: a secondary's databases, collections and indexes were never
  read: it answered `listDatabases` with `NotPrimaryNoSecondaryOk`.
- `mongodb`: every scrape of a `mongos` failed with `replSetGetStatus is not
  supported through mongos`. So did one of any server that refuses a
  command without an error code.
- `mongodb`: a sharded collection's `indexes` was the number of its indexes
  times that of its shards.
- `mongodb`: a flag in one pattern of `databases`, such as `(?i)`, applied to
  the patterns after it too.
- `mongodb`: an arbiter's scrape no longer has an error for the databases an
  arbiter does not hold.
- `kafka`: `kafka_version_at_least` tells Kafka 4.3 and 4.4.
