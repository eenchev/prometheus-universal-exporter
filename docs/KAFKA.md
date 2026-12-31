# Kafka

The `kafka` request type asks a Kafka cluster, over Kafka's own protocol,
how it stands:

- its brokers;
- its topics, with each partition's leader, replicas and offsets;
- the Kafka release its brokers are, as far as the requests they speak
  tell;
- its consumer groups, with their state, members, the partitions their
  members are assigned, and lag, in messages and in seconds;
- when asked, the disk each broker and each topic takes, the topics'
  settings, such as their retention, and how often each group commits its
  offsets, read in Kafka's own topic of them.

It hands the answer to the transforms as one JSON document.

It writes nothing, and reads no message but, with `offset_commits`, the
records of Kafka's own `__consumer_offsets`, and, with `lag_timestamps`,
the header of the record batch at each lagging group's committed offset.
Every other request it sends is
an admin request that a monitoring tool sends, and `examples/kafka` writes the series
of [kafka_exporter](https://github.com/danielqsj/kafka_exporter) from it.

The type is opt-in: the default build and the published image leave it out
(see [Building with kafka](#building-with-kafka)).

## Building with kafka

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=kafka              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=kafka -t exporter:kafka .
go build -tags "$(sh tools/request-type-tags.sh '' '' kafka)" .
```

The build tag is `request_type_kafka`. A build without the type refuses a
configuration with a `kafka` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type adds
no dependency: the protocol and the SASL logins are written in the
exporter. The `AWS_MSK_IAM` login signs with the AWS SDK that the `s3file`
request type links, so it is in the builds that have both, as the default
build with `kafka` added does (see [Amazon MSK with IAM](#amazon-msk-with-iam)).

## A collector

```yaml
collectors:
  - name: kafka
    request:
      type: kafka
      username: monitor
      password_file: /etc/exporter/kafka-password
      sasl_mechanism: SCRAM-SHA-512
      exclude_groups: ['console-consumer-.*']
    transform:
      type: jq
    metrics:
      - name: kafka_brokers
        description: Brokers in the cluster
        expression: .brokers | length
      - name: kafka_topic_under_replicated_partitions
        description: Partitions with fewer replicas in sync than they have
        items: .topics[]
        expression: .under_replicated
        labels:
          - name: topic
            expression: .name
      - name: kafka_consumergroup_lag_sum
        description: Messages a group has yet to consume, by topic
        items: .groups[] | .topics[] | select(.lag != null)
        expression: .lag
        labels:
          - name: consumergroup
            expression: .group
          - name: topic
            expression: .topic
```

```text
/probe?collector=kafka&target=kafka1.example.com:9092
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `kafka`. |
| `username`, `password_file` | — | The account of a PLAIN or SCRAM login, both or neither. The file is read at each scrape. |
| `bearer_token_file` | — | The token of an OAUTHBEARER login, in place of an account. The file is read at each scrape. |
| `sasl_mechanism` | see notes | `PLAIN`, `SCRAM-SHA-256`, `SCRAM-SHA-512`, `OAUTHBEARER` or `AWS_MSK_IAM`. Left out, `PLAIN` with a username, `OAUTHBEARER` with a token file, and no login without either. |
| `region` | see notes | The region an `AWS_MSK_IAM` login signs for, such as `eu-west-1`. Left out, the region in the target's MSK name, else the AWS SDK's configuration's, such as `AWS_REGION`. Set only with `AWS_MSK_IAM`. |
| `include_topics`, `exclude_topics` | every topic | Regular expressions ([RE2](https://github.com/google/re2/wiki/Syntax)), at most 100 each. A topic is reported when its whole name matches one of `include_topics`, or that key is left out, and none of `exclude_topics`. |
| `internal_topics` | `false` | Report Kafka's own topics too, such as `__consumer_offsets`. Without it they are left out whatever `include_topics` says. |
| `include_groups`, `exclude_groups` | every group | The same, for consumer groups. |
| `log_dirs` | `false` | Ask every broker for its log directories and the size of each replica in them (`DescribeLogDirs`): each broker's `log_dirs` and `disk_bytes`, each topic's `disk_bytes` and each partition's `size_bytes`. The login needs the `DESCRIBE` permission on the cluster. |
| `topic_configs` | — | The names of the settings of each chosen topic to report in its `configs`, such as `retention.ms`, `retention.bytes` and `cleanup.policy`, at most 100 (`DescribeConfigs`). The login needs the `DESCRIBE_CONFIGS` permission on the topics. |
| `offset_commits` | `false` | Read the groups' offset commits in Kafka's own topic, `__consumer_offsets`, and count them by group and topic in `offset_commits` ([Offset commits](#offset-commits)). The login needs the `READ` permission on that topic. |
| `lag_timestamps` | `false` | Read a lagging group's `lag_seconds` from the time the message at its committed offset was written, in place of the estimate from the scrapes' offsets ([Lag in seconds](#lag-in-seconds)). The login needs the `READ` permission on the topics. |
| `tls` | — | How each broker's certificate is verified, and a client certificate, as for [any type that speaks TLS](REQUESTS-PAGINATION.md#tls), over TLS (see [The target](#the-target)). |
| `max_groups` | `1000` | The most chosen groups a scrape reads, up to 100,000; more fail it ([Limits](#limits)). `0` is the default. |
| `max_partitions` | `10000` | The same, for the partitions of the chosen topics, up to 1,000,000. |
| `metadata_ttl` | `0` | For [shards](#shards): how long the cluster's metadata is kept and shared by the shards one exporter reads, such as `5m` ([Sharing the metadata](#sharing-the-metadata)). `0` shares nothing. |
| `limits.max_response_bytes` | `10MiB` | The most bytes the brokers' answers come to, together, in one scrape. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). They apply to every broker, by the name the cluster gives it and by the address it is reached at. |
| `retry` | — | A connection that could not be made is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |
| `keep_connection` | `false` | Keep the connection between scrapes: see [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections). |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `connections.max_per_target` | `0` | With `keep_connection`, the most connections open to one broker at once; a scrape beyond waits for one within its deadline. `0` is no limit. |
| `connections.max_idle_per_target` | `8` | With `keep_connection`, how many connections to one broker stay open between scrapes. `0` keeps none. |

No other request key applies, and setting one is a startup error. The
patterns, the account, the token's file, the region and the settings'
names take no placeholder. A setting's name is lower case letters,
digits, `.`, `_` and `-`, as Kafka's are, and one named twice is refused. A probe
takes `timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values).

A pattern matches a whole name: `orders` matches the topic `orders` and not
`orders.eu`, which `orders.*` matches. A pattern that does not compile, an
empty one or one longer than 1,000 characters is refused when the
configuration loads.

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

## The target

The target is a broker of the cluster, to begin with: `host` or
`host:port`, port 9092 when it names none; `kafka://host:port`, for
plaintext; or `tls://host:port` for a listener that speaks TLS. A target
without a scheme is TLS when the collector has a `tls` block, beside which
`kafka://` is refused. A path, a query, a user or
another scheme is refused with `400` before anything is sent, and a static
target's is refused when it loads. The one path a target may have is
`/shards/<number>of<shards>`, a [shard](#shards) of the cluster.

The scrape reaches every other broker at the address the cluster's metadata
gives it: the listener's advertised host and port. Those must be reachable
from the exporter, as from any Kafka client.

- Over TLS, every connection is TLS, and each broker's certificate is
  verified for its own host, or for `tls.server_name` when that is set.
- Without TLS, a PLAIN login's password and an OAUTHBEARER token go in the
  clear, as Kafka's `SASL_PLAINTEXT` listeners take them. A SCRAM login
  never sends the password.

## What a scrape does

1. It connects to the target and asks which versions of each request the
   broker speaks (`ApiVersions`). It then logs in (`SaslHandshake`,
   `SaslAuthenticate`) when the collector has an account or a token.
2. It asks for the cluster's metadata (`Metadata`): the brokers, the
   controller, the topics, and each partition's leader, replicas, replicas
   in sync and offline replicas.
3. It asks every broker for the consumer groups that it coordinates
   (`ListGroups`). It then asks the broker that listed each chosen group,
   its coordinator, for the group's state and members (`DescribeGroups`)
   and for its committed offsets (`OffsetFetch`), of up to 500 groups in a
   request with Kafka 3.0 and later, and of a group at a time before. A group that
   `DescribeGroups` describes as dead is asked again with
   `ConsumerGroupDescribe`, when its coordinator speaks it: Kafka 4 answers
   so of a group of its new consumer protocol (KIP-848,
   `group.protocol=consumer`).
4. It asks each partition's leader for the partition's newest and oldest
   offsets (`ListOffsets`). It does so after the committed offsets, so that
   a lag read at once is not negative.
5. With `log_dirs`, it asks every broker for its log directories and its
   replicas' sizes (`DescribeLogDirs`).
6. With `topic_configs`, it asks the target's broker for the settings of
   the chosen topics (`DescribeConfigs`).
7. With `offset_commits`, it asks each leader of a partition of
   `__consumer_offsets` for what the partition gained since the scrape
   before (`Fetch`), and counts the commits in it
   ([Offset commits](#offset-commits)).

With `lag_timestamps`, step 4 also asks each leader for the record batch at
each lagging group's committed offset of its partitions (`Fetch`), of which
it reads the header.

Each broker is reached on its own connection, logged in like the first.
The brokers are asked at once, and every connection is closed when the
scrape ends, or with `keep_connection` kept for the next one
([Kept connections](REQUESTS-CONNECTIONS.md#kept-connections)).

Each request is sent at the version a Kafka 2.1 client sends: Metadata v7,
ListOffsets v4, OffsetFetch v5, DescribeGroups v2, ListGroups v2,
ApiVersions v2, DescribeConfigs v2, DescribeLogDirs v1 and Fetch v4. A
broker is asked to speak the last three only when the collector sends them. Kafka 4 keeps
those versions and removed the older ones, so one version of each reaches
every broker from 2.1 on, and Redpanda and the cloud services that speak
Kafka's protocol too. Two requests more are sent only to a coordinator that
says it speaks them:

- OffsetFetch v8, in v5's place, which asks for many groups at once: Kafka
  3.0 and later.
- ConsumerGroupDescribe v0: Kafka 3.7 and later.

## The document

```json
{
  "address": "192.0.2.10:9092",
  "tls": false,
  "cluster_id": "MkU3OEVBNTcwNTJENDM2Qg",
  "shard": null,
  "kafka_version_at_least": "3.9",
  "controller": 1,
  "brokers": [
    {"id": 1, "host": "kafka1.example.com", "port": 9092, "rack": "eu-1a", "controller": true, "leader_of": 41, "replicas": 120,
     "log_dirs": [{"dir": "/var/lib/kafka/data", "bytes": 52428800, "error": ""}], "disk_bytes": 52428800}
  ],
  "topics": [
    {"name": "orders", "internal": false, "error": "", "partition_count": 3, "replication_factor": 3,
     "offline": 0, "under_replicated": 1, "not_preferred_leader": 1, "messages": 160,
     "disk_bytes": 3145728, "configs": {"retention.ms": "604800000", "cleanup.policy": "delete"},
     "partitions": [
       {"partition": 0, "leader": 1, "replicas": [1, 2, 3], "isr": [1, 2, 3], "offline_replicas": [],
        "preferred_leader": true, "under_replicated": false, "offline": false, "newest": 100, "oldest": 10,
        "size_bytes": 1048576, "error": ""}
     ]}
  ],
  "groups": [
    {"group": "billing", "protocol_type": "consumer", "group_protocol": "classic", "state": "Stable", "members": 2, "coordinator": 2, "error": "",
     "assignments": [{"topic": "orders", "members": 2, "partitions": 3}],
     "topics": [
       {"group": "billing", "topic": "orders", "committed_sum": 145, "lag": 10, "ahead": 0, "lag_seconds": 42.5,
        "partitions": [{"partition": 0, "committed": 90, "lag": 10, "ahead": 0, "lag_seconds": 42.5, "error": ""}]}
     ]}
  ],
  "offset_commits": [{"group": "billing", "topic": "orders", "commits": 1250}],
  "errors": [],
  "duration_seconds": 0.021
}
```

**The cluster.** `kafka_version_at_least` is the newest Kafka release whose
requests, at their versions, the target's broker speaks, as its answer to
`ApiVersions` lists them: each release raises the versions of some requests
or adds some, and a broker speaks those of its own release and of every one
before. It is `"2.1"` for a broker that speaks none of 2.2's. 3.4 raised no
request a client sends, and 4.1's share groups are a preview a cluster turns
on, so a broker of 3.4 reads as `"3.3"` and one of 4.1 as `"4.0"`. A broker
that is not Apache Kafka's, such as Redpanda's or a cloud service's, reads
as the release whose requests it speaks.

`shard` is `null`, or, for a target that is a [shard](#shards), which one:
`{"number": 3, "of": 8}`.

**Brokers.**

- `leader_of` and `replicas` count the partitions that a broker leads and
  holds a replica of, over every topic, chosen or not.
- `rack` is `null` for a broker without one.
- With `log_dirs`, `log_dirs` lists the broker's log directories, each with
  the bytes its replicas take, and `disk_bytes` adds them up. A directory
  with an error, such as `KAFKA_STORAGE_ERROR` for a disk that failed, has
  `bytes: null` and holds nothing in the sum. Both are `null` without the
  key, and for a broker that could not be asked, which `errors` names.
  The bytes are what Kafka's logs take, every topic's, not what the disk
  holds besides.

**Topics.** These are the chosen topics, by name.

- `offline` counts the partitions without a leader.
- `under_replicated` counts the partitions with fewer replicas in sync than
  they have.
- `not_preferred_leader` counts the partitions led by a broker other than
  the first of their replicas, which a leader election moves back.
- `messages` is the newest offset minus the oldest over the partitions.
  This is what the topic holds, less what compaction removed. It is `null`
  when a partition's offsets are missing.
- A partition's `newest` and `oldest` are `null` while it is offline, or
  when its leader could not be asked; `error` then says why.
- A topic that the metadata refused, such as one the account may not
  describe, has its `error`, for example `TOPIC_AUTHORIZATION_FAILED`, and
  no partitions.
- With `log_dirs`, a topic's `disk_bytes` is what all its replicas take,
  copies that a broker is moving to another directory included, and a
  partition's `size_bytes` is what its leader's replica takes. A topic's
  is `null` when a broker that holds one of its replicas could not be
  asked, or has it in a directory with an error, and a partition's when its
  leader did not list it.
- With `topic_configs`, `configs` maps each setting named to its value as
  a string, as Kafka works it out: the topic's own, else the broker's
  default. A setting that Kafka does not show, such as a password, or does
  not know is `null`. `configs` is `null` without the key, and for a topic
  whose settings were refused, which `errors` names.

A setting's name has dots, so a rule reads it with brackets, and its value
is a string, which `tonumber` turns into a number. `retention.ms` is `-1`
for a topic kept for ever:

```yaml
      - name: kafka_topic_retention_seconds
        description: How long a topic keeps its messages, -0.001 for ever
        items: .topics[] | select(.configs["retention.ms"] != null)
        expression: (.configs["retention.ms"] | tonumber) / 1000
        labels:
          - name: topic
            expression: .name
```

**Groups.** These are the chosen groups, by name, with every topic of
theirs that is chosen.

- `group_protocol` is the rebalance protocol the group runs: `classic`, or
  `consumer` for Kafka 4's (KIP-848), and `""` when its coordinator
  described it neither way. A share group and a group of Kafka Streams' own
  protocol, whose `protocol_type` is `share` and `streams`, are described
  neither way: their `state` and `members` are `null`, with no `error`. A `consumer` group's `state` is one of Kafka's
  for it, such as `Stable`, `Reconciling`, `Assigning` or `Empty`.

- `lag` is the newest offset minus the committed one, and a topic's `lag`
  is the sum over its partitions. A committed offset past the newest reads
  as no lag, `0`.
- `ahead` is how far a committed offset is past the partition's newest one,
  else `0`, and a topic's is the sum over its partitions; both are `null`
  where `lag` is. An `ahead` that stays above `0` says that the partition
  lost messages the group had read, as when a broker without the last ones
  became its leader, that its topic was deleted and made again, or that the
  offset was set too far. The group's lag then reads `0`, though a consumer
  that starts at such an offset is sent where its `auto.offset.reset` says,
  to read everything again or to skip what is there. The newest offsets are asked after the committed
  ones, so commits made meanwhile do not show in it.
- A partition that the group has committed nothing to has `committed: -1`
  and `lag: null`, and counts in no sum. A topic's `lag` is `null`
  when none of its partitions has a lag, and, with its `lag_seconds`, while
  the newest offset of one that the group has committed to is missing, as
  when its leader is down: the sum of the others would read as the group
  having caught up.
- `lag_seconds` is how long ago the first message that the group has not
  read was written. A topic's is its slowest partition's. See
  [Lag in seconds](#lag-in-seconds).
- `coordinator` is the ID of the broker that listed the group.
- `assignments` are the chosen topics the group's members are given
  partitions of: for each, how many members, and how many partitions in
  all. A `classic` group's are read in each member's assignment, as the
  consumer protocol writes it; one an assignor writes otherwise is passed
  over. A `consumer` group's are its members' current assignment, not
  the one they are moving to. `assignments` is `[]` for a group whose
  members are given nothing, such as an empty one, and `null` for a group
  that was not described, or whose `protocol_type` is not `consumer`.
- A group whose coordinator could not be asked, or that it refused to
  describe, such as one the account may not describe, has its `error`, and
  `state` and `members` are `null`. Its committed offsets and lag are kept
  when the coordinator gave them.

**Errors.** A scrape that reaches the target but not every other broker does
not fail. What the missing broker would have said is missing from the
document. `errors` lists each broker that could not be asked, each group
that could not be described, each broker that listed no log directory and
each topic whose settings were refused, as a sentence naming the broker,
the group or the topic and the request. A partition whose offsets are missing says why in
its own `error`. The groups that a missing
broker coordinates are missing too, since only it lists them. A broker that
does not answer, as one whose host is gone or whose process hangs, is given up
after half of the time the scrape has left, and a connection to it that is not
made after `retry.attempt_timeout`, when that is less, so that the others are
still reported.
Partitions of `__consumer_offsets` without a leader are among `errors` too: no
broker lists the groups kept in them. A rule such
as `.errors | length` tells a partial answer apart.

## Offset commits

A group's committed offsets say where it stands; how often it commits says
that it is alive. Kafka keeps every commit as a record of its own topic,
`__consumer_offsets`, whose key is the group, the topic and the partition.
With `offset_commits`, each scrape reads what each partition of that topic
gained since the scrape before (`Fetch`), and counts the commits by group
and topic:

```json
  "offset_commits": [{"group": "billing", "topic": "orders", "commits": 1250}],
```

- The counts are counters. The first scrape of a cluster starts each
  partition at its newest offset and counts nothing; each later one adds
  what was committed since. They are kept in memory by collector, target and
  cluster ID, as the offsets of [Lag in seconds](#lag-in-seconds) are, and
  an exporter that starts again starts them again from 0, as Prometheus's
  `rate()` expects of a counter.
- Only the chosen groups and topics are counted
  (`include_groups`, `exclude_groups`, `include_topics`, `exclude_topics`).
  A deletion of a commit, a group's own metadata and a transaction's marker
  are not commits. A commit made in a transaction counts when it is written,
  also when the transaction is aborted later.
- A scrape reads at most 4 MiB of a leader's partitions of the topic, and
  1 MiB of a partition, and of all the leaders together about half of what
  the [response limit](CONFIGURATION.md) leaves; one that stops short leaves the rest for the next
  scrape, which goes on from there, and asks first for the partitions that
  waited longest, so a busy partition does not keep the others unread.
- Scrapes of the same cluster by the same collector read the topic one at
  a time, so that two at once, as from two Prometheus servers, do not
  count the same commits twice.
- A record batch compressed with gzip is read, and one compressed
  otherwise (snappy, lz4, zstd) is passed over, naming its compression
  among `errors`: Kafka writes the topic uncompressed unless
  `offsets.topic.compression.codec` says otherwise. A batch that does not
  match its CRC is passed over too.
- A partition whose log no longer holds the offset read to, as after the
  topic was cut while the exporter was not reading, says so among `errors`,
  and is read again from its newest offset.
- A leader that could not be asked is among `errors`, and its partitions
  are read on from where they stopped at the next scrape.

```yaml
      - name: kafka_consumergroup_offset_commits_total
        type: counter
        items: .offset_commits[]
        expression: .commits
        labels:
          - name: consumergroup
            expression: .group
          - name: topic
            expression: .topic
```

`rate(kafka_consumergroup_offset_commits_total[5m]) == 0` finds a group that
stopped committing while it lags.

## Lag in seconds

Kafka does not say when an offset was written: `ListOffsets` gives a
partition's newest offset now. So the exporter keeps, in memory, the
newest offset of each partition at each scrape and when it read it, and
works out `lag_seconds` from them:

- The committed offset lies between two scrapes' newest offsets. The time
  it was written is taken as a straight line between those two scrapes,
  and `lag_seconds` is the time since then.
- The committed offset is older than every scrape kept. The time is taken
  from the rate at which the partition was written over the scrapes kept.
- A partition that the group has read to the end lags `0` seconds.
- `lag_seconds` is `null` at the first scrape of a partition that lags,
  and while the partition is not written to over the scrapes kept, since
  no time or rate is known yet. A topic's is `null` while one of its
  partitions that lags has none.

The estimate is as fine as the scrapes are frequent: with one scrape a
minute, a message's time is known to within about a minute. What is kept
is by collector, target and cluster ID, at most 64 points a partition, the
older ones thinned as more come, so that they reach further back: about
1 KiB a partition. With more than 50,000 partitions over all the clusters
each keeps fewer, down to 8 with 400,000, so that all of them together take
about 50 MiB. A partition or a cluster not read for an hour is
dropped, and so is the least recently read cluster past 100 clusters,
and one more for each static target, or 400,000 partitions over them all. A scrape that read its offsets before the
last one kept, as one running beside it can, adds nothing. A restart, or another replica of the
exporter, starts with nothing kept. A partition whose newest offset goes
back, as when its topic is deleted and made again, starts again.

### From the messages' timestamps

The estimate is as fine as the scrapes are frequent, and knows nothing
at a first scrape or after a restart. With `lag_timestamps`, a scrape asks
each leader, for each partition a group lags on, for the message at the
group's committed offset, and reads when it was written from the header
of its record batch: the batch's first record's time, or, for a topic of
`message.timestamp.type=LogAppendTime`, the time the broker appended it.
`lag_seconds` is the time since then, by the exporter's clock, `0` for a
time past it, as a producer's clock ahead of the exporter's gives:

- **Exact from the first scrape,** as the message says, to within the
  producer's batch: a record later in the batch was written no earlier,
  a few milliseconds at most with the producer's usual `linger.ms`.
- **Compacted topics too.** When compaction took the record at the
  committed offset out, the broker answers the next batch, whose first
  record is the first that the group has not read, and its time is taken.
- **Little to read.** The time is in the batch's header, which no
  compression covers, but a broker answers a batch whole or not at all. So
  each partition is asked for 1 KiB first, and those whose batch is larger
  again for four times as much, and so on: a request or a few a leader, and
  one more for each further group at another offset of one of its
  partitions. All the leaders' batches together take about half of what
  the response limit leaves; the partitions past it keep the estimate.
- **Needs the `READ` permission on the topics,** which reading the
  committed offsets did not.

A partition whose message cannot be read so keeps the estimate: one whose
log no longer holds the committed offset, its retention past it; one of a
batch of message format v0 or v1, or without a time; and one the broker
refuses, or that the response limit left no room for, which is one of `errors`, counted, with the first refusal:
`the message at 3 of the groups' committed offsets could not be read,
their lag_seconds estimated; the first: orders partition 0:
TOPIC_AUTHORIZATION_FAILED`. A leader that fails is one of `errors` too.

Without `lag_timestamps` the messages are not read: a scrape reads no
message but, with `offset_commits`, `__consumer_offsets`'s.

## Amazon MSK with IAM

An MSK cluster with IAM access control takes logins on its listener of
port 9098, over TLS:

```yaml
collectors:
  - name: msk
    request:
      type: kafka
      sasl_mechanism: AWS_MSK_IAM
      log_dirs: true
    transform:
      type: jq
    metrics:
      - name: kafka_brokers
        expression: .brokers | length
```

```text
/probe?collector=msk&target=tls://b-1.prod.abc123.c2.kafka.eu-west-1.amazonaws.com:9098
```

The login is OAUTHBEARER's, and its token is a URL presigned with AWS
Signature Version 4 for the action `kafka-cluster:Connect`, as AWS's
`aws-msk-iam-sasl-signer` libraries make it. The broker checks the
signature and the IAM policy of the credentials that signed it. A token is
made at each scrape and is good for 15 minutes.

- **The credentials** are those that the AWS SDK's default chain finds, as
  for an [s3file collector](S3FILE.md): a role for the service account,
  EKS Pod Identity, the instance's role, or the environment. The policy
  needs `kafka-cluster:Connect`, `kafka-cluster:DescribeCluster`,
  `kafka-cluster:DescribeTopic` and `kafka-cluster:DescribeGroup` on the
  cluster, its topics and its groups, and
  `kafka-cluster:DescribeTopicDynamicConfiguration` for `topic_configs`.
- **The region** is `region`, else the one in the target's name, as
  `eu-west-1` is in `b-1.prod.abc123.c2.kafka.eu-west-1.amazonaws.com`,
  provisioned or serverless, else the AWS SDK's configuration's.
- **The target** must be written `tls://`, or without a scheme beside a
  `tls` block: the token is a credential, and
  MSK takes it over TLS only.
- `username`, `password_file` and `bearer_token_file` are refused beside
  it.

A build without the `s3file` request type has no AWS SDK, and refuses
`AWS_MSK_IAM` when the configuration loads, saying so.

## Static targets

A [static target](STATIC-TARGETS.md) of a `kafka` collector names a broker
of its cluster, and may set `timeout`, `retry` and `connections` under its `request`. One target is
one cluster:

```yaml
interval: 30s
targets:
  - name: kafka_eu
    collector: kafka
    target: kafka1.eu.example.com:9092
    labels:
      cluster: eu
  - name: kafka_us
    collector: kafka
    target: tls://kafka1.us.example.com:9093
    labels:
      cluster: us
```

A cluster too large for one exporter is split into [shards](#shards)
instead, each a target.

## Shards

By default a target is its whole cluster, which one exporter reads. A
cluster of thousands of groups can be read by several exporters instead:
the target `kafka1.example.com:9092/shards/3of8` is the third of eight
shards, which together report what `kafka1.example.com:9092` does. Nothing
is split unless a target says so, and the collector is the same either way.

A `kafka_shards` discovery source writes the shards out, in the static
target file or a probe job, and the
[Target Allocator](ALLOCATOR.md) spreads them over its exporters, as it does
any target, and spreads them again when an exporter comes or goes:

```yaml
interval: 30s
discovered_targets:
  - name: kafka
    collector: kafka
    discovery:
      - kafka_shards:
          targets: [kafka1.example.com:9092]
          shards: 8
    labels:
      cluster: prod
```

This makes the static targets `kafka_kafka1_example_com_3A9092_S1of8` to
`_S8of8`. An exporter without the allocator reads the same file, and then
all the shards itself.

| `kafka_shards` key | Notes |
| --- | --- |
| `targets` | **Required.** A broker of each cluster to split, `host`, `host:port` or `tls://host:port`, up to 100. |
| `shards` | **Required.** How many shards each is split into, 1 to 1,000. |

The source asks nothing, so it has neither `refresh_interval` nor
`timeout`. Each target has the labels `__meta_kafka_shard_target` (the
broker as `targets` has it), `__meta_kafka_shard_target_host`
(`kafka1.example.com`), `__meta_kafka_shard` (`3`) and
`__meta_kafka_shards` (`8`).

What each shard reports:

- **Groups.** A group is in one shard, by the hash of its name, with its
  state, its members and its offsets on every topic. So a group's lag on a
  topic is whole in one series, and a sum over the shards counts it once.
- **Topics.** A topic is in one shard, by the hash of its name, with its
  partitions, offsets, disk and settings.
- **Brokers.** The first shard alone has them; `brokers` is `[]` in the
  others. A metric of the brokers as a whole, such as their number, needs
  `items: select(.brokers != [])`, or it reads `0` in the other shards, as
  [the example](../examples/kafka/config.yaml) shows. `controller`,
  `cluster_id` and `kafka_version_at_least` are in every shard.
- **Offset commits.** Each partition of `__consumer_offsets` is read by one
  shard, by its number, so each commit is counted once. A group's commits are
  thus not always in the shard that has the group.
- **Errors.** Each shard has the errors of what it asked, so a broker that
  is down is among those of every shard. `kafka_scrape_errors` of the
  example has the label `shard`: take its max over the shards, not its sum.

Every shard asks for the cluster's metadata and each broker's list of
groups, unless the shards [share the metadata](#sharing-the-metadata). The rest, which is most of a large cluster's cost, is split:
describing the groups, their committed offsets, the topics' offsets, and the
series made of them.

- **How many shards.** Enough that each stays within `limits.max_metrics`
  and scrapes well within its interval, and at least one for each exporter;
  two or three for each spread more evenly.
- **While a shard moves,** the exporter that had it and the one that takes it
  both serve it, for one of its intervals or so, so that no series has a gap
  ([Handover](ALLOCATOR.md#members-and-allocation)). A sum over the exporters
  counts it twice in that time, and so does one over two exporters that read
  the same target. Take the max of each series first, by the labels that tell
  it apart, and sum then:
  `sum by (cluster, consumergroup) (max by (cluster, consumergroup, topic) (kafka_consumergroup_lag_sum))`.
  Of a counter, take the rate first. The
  [Kafka dashboard](../dashboards/README.md#kafka-clusters) reads every series
  so.
- **One broker of each cluster.** Two brokers of one cluster in `targets`, or
  a shard beside the whole cluster, report the cluster twice. For a cluster
  that is read while the broker named is down, name a host that resolves to
  several of its brokers, such as a bootstrap Service.
- **Another number of shards** makes other targets, whose series have
  another `static_target`, and moves most groups and topics to other shards.
- **A shard that moves** to another exporter starts there without the
  offsets kept for `lag_seconds`, which is `null` until the second scrape
  unless `lag_timestamps` is set, and its commit counts start again from
  `0`, also when it comes back to an exporter that had it before.

### Sharing the metadata

The metadata of 200,000 partitions is about 10 MB, which every shard asks the
same broker for at every scrape. With `request.metadata_ttl`, the shards that
one exporter reads share it:

```yaml
collectors:
  - name: kafka
    request:
      type: kafka
      metadata_ttl: 5m
```

One shard reads it, the others wait for it, and it is kept for so long. Each
other shard then asks only the metadata of its own topics, at every scrape, so
their leaders, replicas and offsets are as new as without the key.

- **A new topic** shows up to `metadata_ttl` late. Nothing else is late: when
  the leader of another shard's topic has moved, the scrape asks who leads it
  now, so that no lag is missing.
- **The lists of groups** are not shared. Each shard asks every broker for its
  own at every scrape, as a broker that has just started lists only the groups
  it has loaded so far.
- **The first shard** reads the whole metadata at every scrape, as it reports
  the brokers and how many partitions each leads.
- **One collector, broker and login** share: another login may be shown other
  topics. Exporters do not share with each other, and a target that
  is no shard ignores the key.
- **`limits.max_response_bytes`** counts the shared metadata for every shard, so
  that no shard fails or passes by which came first.
- **Memory:** an exporter keeps the last one read, about three times the size
  of the answer, and others while together they were read from less than
  32 MiB.

An exporter that reads one shard saves too, as the metadata is kept from one of
its scrapes to the next.

## Limits

A scrape is bounded by these:

- **Its deadline:** the probe's `timeout`, or the scrape's own, 30 seconds
  when it is not set.
- **The response limit,** `limits.max_response_bytes`: the brokers' answers together may come to no
  more than this, or the scrape fails.
- **Partitions and groups:** `request.max_partitions` partitions of the
  chosen topics, 10,000 unless set, and `request.max_groups` chosen groups,
  1,000 unless set. More fail the scrape, saying to
  narrow the patterns, raise the key or split the cluster into
  [shards](#shards). A shard counts its own groups and topics alone.
- **Series:** the collector's [`limits.max_metrics`](CONFIGURATION.md), 10,000
  unless set. The example writes seven for each partition of each topic, so a
  large cluster reaches this limit first. The rules it has commented out, a
  group's [offset and lag by partition](#kafka_exporters-series), write two
  more for each partition of each topic that a group reads: with 3,000 groups
  that read 5 topics of 20 partitions each, 792,000 series in place of
  192,000, and an exporter that took 1.4 GB in place of 0.6 GB.
- **The transform's memory:** `limits.max_expression_memory`, 256 MiB unless
  set, which rules that make an item of each of several hundred thousand
  partitions, as those two do, pass.
  [Shards](#shards) keep each document small, rather than one exporter large.
- **`log_dirs`:** each broker lists every replica it holds, of every topic,
  chosen or not, and those answers count in the response limit. Raise the
  limit for a cluster of many partitions.
- **SCRAM's iterations:** a login hashes the password at most 100,000 times,
  as a broker asks. Kafka itself asks at most 16,384.

## Errors and self-metrics

A failed request is reported in the `kafka` stage and follows
`error_handling.on_fetch_error`, naming the broker. Causes include:

- a target that cannot be reached, or a TLS handshake that failed;
- an answer that is not Kafka's protocol;
- a broker older than Kafka 2.1:
  `kafka1:9092 speaks Metadata v0 to v5, not v7, which the kafka type sends; it needs Kafka 2.1 or later`;
- a login that it refused:
  `kafka1:9092 refused the SCRAM-SHA-512 login of "monitor": Authentication failed during authentication due to invalid credentials with SASL mechanism SCRAM-SHA-512`;
- a mechanism that it does not take, naming those it does;
- answers past the response limit, or too many partitions or groups;
- a credential file that cannot be read or is empty.

A target that the target lists refuse fails the scrape, is answered `403`
and counts in `http_exporter_targets_refused_total`. Another broker that they
refuse is one of the document's `errors`, and the scrape goes on without
it.
Transforms see no status (`$status` is `null`, and Python's
`response.status_code` is `None`) and the header
`Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows the scrape with how it
ended:

```text
Requests
  1. METADATA kafka://kafka1.example.com:9092 -> 3 brokers, 12 topics, 4 groups in 21ms
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a request is labelled `url="kafka://kafka1.example.com:9092"`, `tls://` for
a target that is TLS, and `http_method="METADATA"`.

## kafka_exporter's series

[`examples/kafka`](../examples/kafka/config.yaml) writes the series of
kafka_exporter from the document, with the same names and labels:

- `kafka_brokers` and `kafka_broker_info`;
- `kafka_topic_partitions`;
- each partition's offsets, replicas, leader and replication
  (`kafka_topic_partition_*`);
- each group's offsets and lag by topic (`kafka_consumergroup_current_offset_sum`,
  `kafka_consumergroup_lag_sum`) and its members. While a partition's leader is
  down, the lag of a group that has committed to it has no series: alert on it
  missing too, or on `kafka_scrape_errors` and the partitions without a leader.

It leaves two out, a group's offset and lag by partition,
`kafka_consumergroup_current_offset` and `kafka_consumergroup_lag`, which are
most of the series of a large cluster ([Limits](#limits)). Their rules are in
the file, commented out: take the `#` off for a dashboard or an alert of
kafka_exporter's that reads them, or to see which partition lags. They write
`-1` for a partition without a committed offset, as kafka_exporter does, and
no lag while the partition's leader is down.

It writes four series that kafka_exporter does not:

- `kafka_consumergroup_lag_seconds`, each group's lag in seconds by topic,
  from a partition's second scrape on;
- `kafka_consumergroup_ahead_sum`, how far a group's committed offsets are
  past the end of a topic, `0` unless it lost messages;
- `kafka_consumergroup_state`, `1` for the `state` each group is in;
- `kafka_scrape_errors`, the length of `errors`.

Its dashboards and alerts read them as they read its own, but for the two
left out and for a cluster in [shards](#shards): a dashboard that picks one `instance` shows only the
shards that exporter reads. [`dashboards/examples/kafka.json`](../dashboards/README.md#kafka-clusters)
shows a cluster read either way. Its
`--topic.filter`, `--topic.exclude`, `--group.filter` and `--group.exclude`
are `include_topics`, `exclude_topics`, `include_groups` and
`exclude_groups`. Its `--offset.show-all=false` is a rule's
`select(.members > 0)`.

One exporter reads many clusters, each a target, and the
[target allocator](ALLOCATOR.md) spreads them over replicas, where
kafka_exporter runs a process for each cluster. Some of what it does is not
done here: see [Limitations](#limitations).

## Limitations

- **No Kerberos (GSSAPI) login.** It would need a Kerberos library. A
  cluster that takes nothing else cannot be read.
- **Kafka 2.1 or later.** An older broker is refused, saying so.
- **Offsets kept in ZooKeeper are not read.** Only consumers older than
  Kafka 0.9 commit there, and Kafka 4 has no ZooKeeper.
- **Lag in seconds is an estimate** from the scrapes, which starts again
  with the exporter, unless `lag_timestamps` reads the messages' own
  timestamps (see [Lag in seconds](#lag-in-seconds)).

## Troubleshooting

- **`closed the connection while reading the answer to ApiVersions … a
  target of one is written tls://host:port`.** The listener speaks TLS;
  write the target with `tls://`, or give the collector a `tls` block.
- **`closed the connection while reading the answer to Metadata`.** The
  broker takes only logged-in clients; set the account or the token, and
  `sasl_mechanism`.
- **`takes no SASL login on this listener`.** The listener is Kafka's
  `PLAINTEXT` or `SSL` one, which takes no login; leave the account and
  the token out, or reach the `SASL_PLAINTEXT` or `SASL_SSL` listener,
  which is often on another port. With `AWS_MSK_IAM`, the listener is one
  of MSK's without IAM access control: reach port 9098 of a cluster that has
  it turned on.
- **`refused the OAUTHBEARER login of the token: {"status":"invalid_token"}`.**
  The broker does not take the token: it has expired, or it was issued
  for another audience or by an issuer the broker does not trust. The
  token file is read at each scrape, so a renewed token is used at the
  next.
- **`does not take the SASL mechanism PLAIN …; it takes SCRAM-SHA-512`.**
  Set `sasl_mechanism` to one it takes.
- **`does not take the SASL mechanism OAUTHBEARER, which AWS_MSK_IAM logs in
  with`.** The listener is not MSK's IAM one: reach port 9098, and turn on
  IAM access control for the cluster.
- **`refused the AWS_MSK_IAM login of the AWS credentials`.** The broker
  does not take the signature or the policy: the credentials lack
  `kafka-cluster:Connect` on the cluster, the region is not the cluster's
  (set `region`), or the exporter's clock is more than five minutes
  off.
- **`listed no log directories`.** Kafka answers so a login without the
  `DESCRIBE` permission on the cluster; grant it, or leave `log_dirs` out.
- **`lag_seconds` is `null` while `lag` is not.** The partition has been
  scraped once, or has not been written to since it was first scraped:
  see [Lag in seconds](#lag-in-seconds). `lag_timestamps` reads it from
  the messages instead.
- **`errors` says `did not answer ListGroups within 14.9s`, or another
  request.** The broker took the connection and then said nothing: its process
  hangs, or it is overloaded. When it is only slow, give the scrape a longer
  `timeout`, half of which one broker may take.
- **`errors` says `connecting to kafka-0.kafka-headless:9092`.** The
  brokers advertise names that the exporter cannot resolve or reach: run it
  where the brokers' advertised listeners are reachable, or give the
  cluster a listener that advertises such names.
- **A group is missing.** Only its coordinator lists it: when that broker
  cannot be reached, `errors` names it. Kafka also forgets a group that
  has no members once its committed offsets expire
  (`offsets.retention.minutes`, a week by default).
- **`lag` is `null`.** The group has committed no offset of the partition,
  or the partition has no leader that could be asked, which its `offline`
  or its `error` under `topics` says. A topic's is `null` while one such
  partition's newest offset is missing.

## Specification

This is the `kafka` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `kafka` collector asks a Kafka cluster, through the broker that is the
probe's `target`, over Kafka's protocol, for its brokers, its topics'
partitions and offsets, and its consumer groups' state, members and
committed offsets, and hands the answer to the transforms as a JSON
document. It MUST need nothing outside Go's standard library and, for the
`AWS_MSK_IAM` login only, the AWS SDK that the `s3file` type links, and MUST be
opt-in, built only under the tag `request_type_kafka`. It MUST read no
message but, with `offset_commits`, the records of `__consumer_offsets`,
and, with `lag_timestamps`, the headers of the batches at the groups'
committed offsets, and MUST send no request that changes the cluster.

| Key | Default | Rule |
| --- | --- | --- |
| `sasl_mechanism` | see rule | `PLAIN`, `SCRAM-SHA-256`, `SCRAM-SHA-512`, `OAUTHBEARER` or `AWS_MSK_IAM`, or `""`, the key left out. Left out, `PLAIN` with a `username`, `OAUTHBEARER` with a `bearer_token_file`, and no login without either. `OAUTHBEARER` without `bearer_token_file`, `AWS_MSK_IAM` with `username`, `password_file` or `bearer_token_file`, `AWS_MSK_IAM` in a build without `s3file`, and another mechanism without `username`, MUST be refused. |
| `region` | see rule | The region an `AWS_MSK_IAM` login signs for: lower case letters, digits and `-`. Left out, the region of a target named `….kafka.<region>.amazonaws.com` or `….kafka-serverless.<region>.amazonaws.com`, or the same under `.amazonaws.com.cn` or `.amazonaws.eu`, else the AWS SDK's configuration's. Refused without `AWS_MSK_IAM`. |
| `username`, `password_file` | — | Both or neither; the file is read at each scrape, and an empty one fails it. |
| `bearer_token_file` | — | A token, read at each scrape; refused beside `username` or `password_file`, and with a placeholder. |
| `include_topics`, `exclude_topics`, `include_groups`, `exclude_groups` | — | At most 100 regular expressions each, each 1 to 1,000 bytes and one that compiles (RE2), as a list's MUST together. A name is chosen when it matches one of the include list whole, or that list is left out, and none of the exclude list. |
| `internal_topics` | `false` | Choose the topics the metadata marks internal too. |
| `max_groups`, `max_partitions` | `1000`, `10000` | The most chosen groups, and partitions of the chosen topics, of a scrape: at most 100,000 and 1,000,000. `0` is the default, and a negative one MUST be refused. |
| `metadata_ttl` | `0` | How long the shards of a cluster share its metadata; `0` is not at all. A negative one MUST be refused. |
| `log_dirs` | `false` | Ask every broker for its log directories (DescribeLogDirs). |
| `offset_commits` | `false` | Read the records of `__consumer_offsets` (Fetch) and count the offset commits in them. |
| `lag_timestamps` | `false` | Read `lag_seconds` from the headers of the batches at the groups' committed offsets (Fetch). |
| `topic_configs` | — | At most 100 distinct names of topics' settings, each 1 to 100 bytes of `a-z`, `0-9`, `.`, `_` and `-`, beginning with a letter or a digit, to ask of the chosen topics (DescribeConfigs). |
| `tls` | — | As for `http` (§ 42.14), used over TLS, on every connection; `cert_file` and `key_file` together. |
| `limits.max_response_bytes` | § 20 | The most bytes the answers of one scrape come to, together. |
| `allowed_targets`, `denied_targets` | — | As for `http` (§ 26.1), on the target's name, on each other broker's name before its connection, and on every address a connection is made to. |
| `retry` | — | `attempts`, `backoff`, `max_backoff`, `attempt_timeout` and `budget` (SPECIFICATION-EXPORTER.md § 3.2a): connecting alone MUST be retried, as [Retrying connections](REQUESTS-RETRIES.md#retrying-connections) says; its other keys MUST be refused. |
| `keep_connection`, `idle_timeout` | `false`, `5m` | Keep the connection between scrapes (SPECIFICATION-EXPORTER.md § 3.2b); `idle_timeout` MUST be refused without `keep_connection`, and when negative. |
| `connections.max_per_target`, `connections.max_idle_per_target` | `0`, `8` | The bounds of the connections kept (SPECIFICATION-EXPORTER.md § 3.2b); MUST be refused without `keep_connection`, and when negative, as MUST the other keys of `connections`, which are `sql`'s. |

- Any other request key MUST be refused at load, and so MUST a placeholder
  in the account's keys. A probe MUST take `timeout` and `param_<name>`
  parameters, and a static target's request block `timeout`, `retry` and
  `connections`.
- A target MUST be `host`, `host:port`, `kafka://host[:port]` or
  `tls://host[:port]`, port 9092, and may be followed by
  `/shards/<i>of<n>`. `tls`, or no scheme and a `tls` block of
  the collector, MUST be TLS, and nothing else. Another scheme, another path, a query or a
  user MUST be refused, a probe's with `400` before anything is sent and a
  static target's at load.
  The plaintext scheme, `kafka://`, beside a `tls` block MUST be refused
  alike.
- Every request MUST be sent at one version: Metadata 7, ListOffsets 4,
  OffsetFetch 8 of up to 500 groups at once where the broker speaks it, 5 of each group otherwise, DescribeGroups 2, ListGroups 2, ConsumerGroupDescribe 0, DescribeConfigs 2,
  DescribeLogDirs 1, Fetch 4, ApiVersions 2, SaslHandshake 1, and SaslAuthenticate 1 where the broker
  speaks it, 0 otherwise. Each request MUST carry the client ID
  `prometheus-universal-exporter`, and each answer's correlation ID MUST be
  the request's.
- Every connection MUST first send ApiVersions. A broker that refuses it,
  or that does not speak each version above that the scrape sends, MUST
  fail what was to be asked of it, the refusal naming the request, the
  versions the broker speaks and Kafka 2.1. DescribeLogDirs,
  DescribeConfigs and Fetch MUST be required only of a collector that sends them. A first answer whose size is
  over 64 KiB MUST be read as no Kafka broker. A connection closed in place
  of that answer MUST fail saying that a TLS listener is written
  `tls://host:port`.
- With a mechanism, every connection MUST log in after ApiVersions, by
  SaslHandshake and SaslAuthenticate. A mechanism that the broker does not
  take MUST fail it, naming those it does, and a listener that takes none
  MUST fail it saying so. PLAIN MUST send the user and the password
  (RFC 4616), and OAUTHBEARER the token (RFC 7628): an answer to the token
  that is not empty is the broker's error, which the client MUST end with
  `%x01` and MUST fail the login with. SCRAM MUST follow RFC 5802 with
  SHA-256 or SHA-512: a nonce of 24 random bytes, a user's `=` and `,`
  escaped. It MUST refuse a server nonce that does not extend the
  client's, more than 100,000 iterations, and a server signature that does
  not match. A refused login MUST say what the broker said and
  MUST NOT show the password or the token.
- `AWS_MSK_IAM` MUST ask SaslHandshake for `OAUTHBEARER` and send, as its
  token, the base64url without padding of the URL
  `https://kafka.<region>.amazonaws.com/?Action=kafka-cluster%3AConnect`
  presigned with Signature Version 4 for the service `kafka-cluster`, with
  `X-Amz-Expires=900`, the signed header `host`, the hash of an empty
  payload, the session token in the query, and an unsigned `User-Agent`
  of the client ID added after. The credentials MUST be those of the AWS
  SDK's default chain, and the token MUST be made once a scrape. A target
  that is not TLS MUST fail the scrape before anything is sent, and a
  region known neither way MUST fail it naming `region`.
- A scrape MUST ask the target the cluster's metadata for every topic,
  without creating one. It MUST then ask every broker the metadata lists
  for the groups it coordinates, then the broker that listed each chosen
  group for its description and its committed offsets of every topic, and
  MUST NOT send FindCoordinator. A group that DescribeGroups describes with
  the state `Dead`, or as GROUP_ID_NOT_FOUND, MUST be asked again with
  ConsumerGroupDescribe 0, a flexible version, of a coordinator whose
  ApiVersions lists it, and only of such a coordinator: a group it
  describes is of the `consumer` protocol, and one it does not find keeps
  DescribeGroups' answer. A failure of that request MUST be the error of
  the groups it asked about alone, the others keeping their offsets. Only after those MUST it ask each leader
  of a chosen topic's partition that has a leader for the partition's
  newest (-1) and oldest (-2) offsets, uncommitted records read. With
  `log_dirs` it MUST then ask every broker DescribeLogDirs for every topic,
  and with `topic_configs` it MUST then ask the target's broker
  DescribeConfigs of every chosen topic for the names given, without
  synonyms. With `offset_commits` it MUST then ask each leader of a
  partition of `__consumer_offsets`, whether or not that topic is chosen:
  for a partition it has no offset of, the newest (ListOffsets -1), and for
  the others the records from that offset (Fetch, uncommitted records
  read, at most 1 MiB a partition, and of a leader at most 4 MiB and its
  share of the response limit: half of what the scrape's answers have left
  of it, in equal parts among the leaders asked). Each
  broker MUST be asked on a connection of its own, at the address the
  metadata gives it; a broker whose address no connection can use MUST
  fail what is asked of it, as a broker that cannot be reached does. The
  brokers MAY be asked at once, and every connection MUST be closed when
  the scrape ends, but for those `keep_connection` keeps. A kept one MUST
  NOT be used once the session lifetime the broker answered the login with
  is nearly over.
- The target that cannot be reached, refused, or that fails its login or
  its metadata MUST fail the scrape. A failure of another broker MUST NOT
  fail it: what the broker would have answered MUST be missing, the
  partitions it leads MUST have their `error`, its groups their `error`,
  and `errors` MUST hold a sentence for it naming the broker. `errors` MUST
  hold one counting the partitions of `__consumer_offsets` without a leader,
  whose groups no broker lists. So MUST a
  group that its coordinator refused to describe or to give the offsets
  of, which keeps its `error`. The
  connection to a broker that is not the target, its login included, and each
  request to it, MUST take at most half of the time the scrape has left when
  it is begun, and a broker that did not answer a request in it MUST NOT be
  asked again in the scrape. The
  scrape's deadline running out, and the response limit, MUST fail the
  scrape whatever was being asked.
- The answers of a scrape together larger than the response limit MUST
  fail it wrapping the limit's error (§ 20), before the answer that passes
  it is read. More than 10,000 partitions of the chosen topics, or more
  than 1,000 chosen groups, or than `max_partitions` and `max_groups` when
  those are set above 0, up to 1,000,000 and 100,000, MUST fail it, saying to
  narrow the patterns, raise the key or split the cluster into shards, a
  shard's own alone being counted. An
  answer that does not decode, or whose arrays claim more items than its
  bytes hold, MUST fail what was asked as no Kafka protocol. What a broker
  said MUST be shown with its control characters replaced, credentials
  masked, and at most 200 bytes of it.
- The scrape's deadline — the probe's `timeout`, the scrape's own, 30
  seconds when neither is set — MUST bound the whole scrape.
- The answer MUST be a JSON document of these, each list sorted by its
  name, ID or index:
  - `address` (the address of the target's connection), `tls`,
    `cluster_id`, `controller`, and `shard`, `null` or the target's
    `number` and `of`;
  - `brokers`: each `id`, `host`, `port`, `rack`, `controller`, and
    `leader_of` and `replicas`, counted over every topic, and `log_dirs`
    (each `dir`, `bytes`, `null` for a directory with an error, and
    `error`) and `disk_bytes` (their bytes summed), both `null` without
    `log_dirs` or when the broker did not answer;
  - `topics`, the chosen ones: each `name`, `internal`, `error`,
    `partition_count`, `replication_factor` (the most replicas of a
    partition), `offline`, `under_replicated`, `not_preferred_leader` (a
    leader other than the first replica, offline partitions not counted),
    `messages` (newest minus oldest summed, `null` when a partition lacks
    them), `disk_bytes` (the bytes of every replica and of every copy being
    moved, `null` without `log_dirs` or when a broker holding a replica did
    not answer, or did not list it and has a directory with an error), `configs` (each name given to its value, `null` for one
    the broker did not show, marked sensitive or did not know; the whole
    `null` without `topic_configs` or when the topic's settings were
    refused, which MUST be among `errors`), and `partitions`: each `partition`, `leader` (-1 for none),
    `replicas`, `isr`, `offline_replicas`, `preferred_leader`,
    `under_replicated` (fewer in sync than replicas), `offline`, `newest`,
    `oldest`, `size_bytes` (the leader's replica's, not a copy being moved,
    `null` when not listed) and `error`;
  - `groups`, the chosen ones: each `group`, `protocol_type`,
    `group_protocol` (`classic`, `consumer`, or `""` when neither request
    described it, as MUST be for one of the type `share` or `streams` that
    DescribeGroups answers as dead or not found, its `state` and `members`
    `null` and its `error` empty), `state`, `members`, `coordinator` (the broker that listed it), `error`, and
    `topics`, the chosen topics it committed offsets of: each `group`,
    `topic`, `committed_sum` (of the offsets of 0 or more), `lag` (`null`
    when no partition has one), `ahead` (summed alike), `lag_seconds` (the most of its partitions',
    `null` while a partition with a lag has none), all three `null` while a
    partition of the topic with a committed offset has no newest or no
    oldest offset, and `partitions`: each
    `partition`, `committed` (-1 for none), `lag`, `ahead`, `lag_seconds` and
    `error`;
  - `kafka_version_at_least`, the newest release of `2.2` to `4.4` whose
    requests, at the versions it raised them to or added them at, the
    target's broker lists in its answer to ApiVersions, with every release
    before it; `"2.1"` when there is none. 3.4 and 4.1 MUST NOT be
    answered: they read as 3.3 and 4.0;
  - in each group, before `topics`, `assignments`: the chosen topics its
    members are assigned partitions of, each `topic`, `members` (those
    assigned one or more) and `partitions` (summed over them), `[]` when
    there are none, `null` for a group not described or whose
    `protocol_type` is not `consumer`. A `classic` group's MUST be read in
    each member's assignment as the consumer protocol writes it (a
    version, the topics with their partitions, user data), a member whose
    assignment does not read so MUST be left out; a `consumer` group's MUST
    be its members' current assignment, not their target;
  - `offset_commits`, with `offset_commits` and `null` without: each
    `group`, `topic` and `commits`, chosen ones only;
  - `errors` and `duration_seconds`.
- A partition's `lag` MUST be its newest offset minus the committed one,
  and 0 when that is negative, when `ahead` MUST be what it is below 0, and
  0 otherwise. Both MUST be `null` with no committed offset or
  no newest offset.
- A target `<broker>/shards/<i>of<n>`, 1 ≤ i ≤ n ≤ 1000, MUST report a shard
  of the cluster, and one without it the whole. A name's shard MUST be its
  hash's, the same in every exporter. The shard MUST report the chosen groups
  that are its own, each with every chosen topic it committed offsets of,
  whichever shard has the topic, asking the newest offsets that takes; the
  chosen topics that are its own; and the commits in the partitions of
  `__consumer_offsets` whose number modulo n is i - 1. The first shard alone
  MUST report `brokers`, `[]` in the others. The shards of a cluster together
  MUST report what the whole does, each group, topic, broker and commit
  once.
- With `metadata_ttl`, a scrape of a shard, `n` above 1, MAY take the names of
  the topics, and the leaders of other shards' topics, from metadata that
  another scrape of the same collector, broker and login read at most
  `metadata_ttl` before, and nothing else. The first shard MUST read it itself.
  The others MUST ask the metadata of their own chosen topics and of
  `__consumer_offsets`, and when the cluster ID is not that shared, the whole
  MUST be read again. A partition of another shard's topic whose newest offset
  the shared leader did not give, or that is not among the shared, MUST be
  asked again of the leader the metadata then names, and what that made good
  MUST NOT be among `errors`. One scrape reads while the others wait, each for
  half of its time at most, after which it reads it itself. The answer MUST
  count in the response limit of every scrape that has it, and those kept MUST
  come to 32 MiB at most, but for the last read.
- A partition's `lag_seconds` MUST be estimated from the newest offsets of
  the scrapes before, kept in memory by collector, target and cluster ID
  with the time each was read: 0 when the committed offset is the newest
  or past it; else the time since the offset was passed, interpolated
  linearly between the two scrapes kept around it; else, before the oldest
  kept, extrapolated at the rate of the scrapes kept; `null` with no
  committed offset, no newest offset, one scrape kept, or no rate. A
  newest offset lower than the last kept MUST start the partition's
  history again. At most 64 points a partition MUST be kept, or, with more than
  50,000 partitions over all the clusters, 3,200,000 points divided by their
  number, 8 at least, the older half thinned past it; a partition or a cluster not read for an hour MUST
  be dropped, and past 100 clusters, and one more for
  each static target, or 400,000 partitions over them the
  least recently read but the one being read. Offsets read before the
  last point kept MUST be ignored.
- With `lag_timestamps`, after the newest offsets, a scrape MUST ask each
  leader, with Fetch v4 (max_wait_ms 0, min_bytes 0, uncommitted records
  read), for each distinct partition and committed offset that a chosen
  group lags on, each partition at most once a request and further offsets
  of it in further requests. A broker answers no batch cut short, but for
  the first of a request, which it answers whole: partition_max_bytes MUST
  be 1 KiB at first, and the partitions answered no records after the first
  that was answered some MUST be asked again, with four times as much
  unless max_bytes cut the answer. max_bytes MUST be 4 MiB or, when less, what
  is left of the leader's share of the response limit, as for
  `offset_commits`; the partitions left when none is MUST keep the
  estimate and be counted among those refused below. The
  first record batch answered MUST be of message format v2 and end at or
  after the offset, the batch that holds it or, past a record compaction
  took out, the next; its base timestamp, or its max timestamp when its attributes
  say LogAppendTime, MUST give the partition's `lag_seconds`: the seconds
  from it to the scrape's time of the newest offsets, 0 when negative. A
  partition whose answer gives no such batch, or whose timestamp is
  negative, or that answers OFFSET_OUT_OF_RANGE, MUST keep the estimate;
  one answering another error MUST keep it too, and `errors` MUST then
  hold one entry counting them, with the first's topic, partition and
  error. A leader that fails MUST be among `errors`.
- `offset_commits` MUST count the records of `__consumer_offsets` whose key
  is of version 0 or 1, an offset commit, and whose value is not null; a
  group's metadata (key version 2), a deletion and a control batch MUST
  NOT be counted. A record batch MUST be of message format v2 and match
  its CRC-32C, and MUST be uncompressed or gzip; another batch MUST be
  passed over, its offset and why among `errors`, and the partition read
  on past it. A message of format v0 or v1 MUST be passed over so, read on
  from the offset after its own. A batch cut short at the end of the answer MUST be left for
  the next scrape. A leader's partitions MUST be asked in the order of the
  scrape that last read each on, or found it read to its end, the oldest
  first, as a broker answers the first batch of the first partition whole
  and fills its bounds in that order. Scrapes that keep the same state MUST
  read the topic one at a time, each from where the one before stopped. The
  offset read to of each partition, and the counts,
  MUST be kept in memory by collector, target and cluster ID, dropped as
  the newest offsets of `lag_seconds` are, both when the static target is
  in force no more, and the commits' also when it comes into force; the
  first scrape MUST start each partition at its newest offset and count
  nothing. A partition that
  answers OFFSET_OUT_OF_RANGE MUST be among `errors` and started again at
  its newest offset by the next scrape. A leader that fails MUST be among
  `errors` and its partitions read on from where they stopped. Past
  100,000 groups and topics counted a cluster, a new one MUST NOT be
  counted and `errors` MUST say to narrow the patterns.
- The decoder MUST be `json`, as for `grpc`; another decoder, and a
  transform other than `jq`, `yq` and `python`, MUST be refused at load.
- A failure MUST be reported in the `kafka` stage. The scrape MUST be one
  request of a debug report and of an exported trace, shown as `METADATA`
  and `kafka://host:port`, `tls://` for a target that is TLS, with the
  brokers, topics and groups it found, never with the password or the
  token. The per-request `url` label MUST be the same address, and
  `http_method` MUST be `METADATA`.
- `--dry-run` MUST warn of a password file, a token file, and the tls
  files of a collector that names any, that cannot be read, and MUST NOT
  fail on them.
