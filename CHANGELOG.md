# Changelog

What each release changes for the people who run it. The exporter and the Helm
chart are released separately ([Releases](docs/RELEASING.md)), so each has
sections of its own: `## exporter X.Y.Z` and `## chart X.Y.Z`, newest first.
A section's text is its GitHub Release's description.

What is not released yet is in [`changelog.d`](changelog.d/README.md), a file
for each pull request; a release combines the files into its own section here.
Each section begins with `### What changed for you`: what someone upgrading
has to do or will notice, such as a renamed configuration key, a changed
default, something removed or a changed metric, or "Nothing; you can upgrade
without changes." when there is nothing. `### New` and `### Fixed` follow when
they have lines.

## chart 2.28.0

### What changed for you

- Deploys exporter 2.28.0: read its `### What changed for you` before
  upgrading.
- `server.debug`, `server.statusRefresh` and `allocator.showGone` are gone.
  Set `web.ui.debug`, `web.ui.status_refresh` and `web.ui.show_gone` in
  `config.yaml` instead. A release that still sets one fails to render.

### New

- With `server.configWatchInterval`, or with the target allocator, a change of
  `web.ui` alone rolls no pod: the pods switch their web pages and debug tools
  in place
  ([Switching the web pages](charts/prometheus-universal-exporter/README.md#switching-the-web-pages)).

## exporter 2.28.0

### What changed for you

- The image no longer holds OpenSSL. A Python script there has no
  `hashlib.pbkdf2_hmac`, `hashlib.scrypt` or hashes that only OpenSSL brings,
  such as RIPEMD-160. MD5, SHA-1, SHA-2, SHA-3, BLAKE2 and `hmac` work as
  before.
- The settings of the web pages moved from flags into the configuration,
  under `web.ui`. `--web.debug=full` is now `web: {ui: {debug: full}}`,
  `--web.status-refresh` is `web.ui.status_refresh`, and the allocator's
  `--web.show-gone` is `web.ui.show_gone` of the configuration it serves. The
  three flags are gone, and an exporter or an allocator started with one
  stops.
- `web.ui.debug: dangerous` takes effect only in an exporter that starts with
  it. A reload that sets it gives `full`.
- A reload names `web.basic_auth`, `web.self_metrics` and `web.ui` among the
  settings it changed, instead of `web`.

### New

- The web pages and the debug tools can be switched on and off in a running
  exporter and allocator, by a reload of the configuration that touches
  nothing else. `web.ui.enabled: false` serves no pages, and
  `web.ui.debug_until` ends debugging at a time by itself
  ([Switching the pages on and off](docs/ENDPOINTS.md#switching-the-pages-on-and-off)).

### Fixed

- OpenSSL's vulnerabilities no longer affect the image. Only Python's modules
  used it, and the sandbox keeps scripts from TLS; the exporter's own TLS is
  Go's.

## chart 2.27.0

### What changed for you

- Deploys exporter 2.27.0: read its `### What changed for you` before
  upgrading.

### New

- `server.logTraceId` renders the exporter's `--log.trace-id`, which writes
  the trace id on each log line of a probe or a static target scrape. Off by
  default; it needs an exporter image that has the flag.

## exporter 2.27.0

### What changed for you

- Nothing; you can upgrade without changes.

### New

- `--log.trace-id`, off by default, writes the trace id of its probe or
  static target scrape on each log line of one, as `trace_id`, so that the
  lines of one probe can be found together, with or without `otlp.traces`.
  *Logged* on the Collectors page and debug reports show it too
  ([Trace ids](docs/LOGGING.md#trace-ids)).
- The *Timeline* of a debug run on the Collectors page has the run's stages
  as bars after its requests, decode, transform and validation, with their
  notes and a failure in red. It replaces the *Stages* list, and runs on a
  pasted response have one too
  ([Debugging on the Collectors page](docs/DEBUGGING.md#debugging-on-the-collectors-page)).

### Fixed

- With `otlp.logs` and `otlp.traces`, a few lines of a probe or a scrape were
  exported without the ids of their exported trace: a target that starts to
  back off, a panic, what a Python script printed, and some debug lines. The
  Collectors page's *OTLP* tab showed its memory lines without them too.
- A `sql` collector's statement that never ran, as its database could not be
  connected to, is shown with the time spent on trying. A database that never
  answered was a request of 0 ms in a run's timeline, in the debug report and
  in an exported trace's span.
- With `otlp.logs` and `otlp.traces`, what a run of the Collectors page logged
  to the exporter's own log, such as a login that could not be refreshed, was
  linked to the run's trace, which is never exported.

## chart 2.26.1

### What changed for you

- Deploys exporter 2.26.1: read its `### What changed for you` before
  upgrading.

## exporter 2.26.1

### What changed for you

- Nothing; you can upgrade without changes.

### New

- On the *Collectors* page, clicking the selected *Copy as* button again hides
  the box with the copied text
  ([Debugging on the Collectors page](docs/DEBUGGING.md#debugging-on-the-collectors-page)).

## chart 2.26.0

### What changed for you

- Deploys exporter 2.26.0: read its `### What changed for you` before
  upgrading.

### New

- `allocator.staticTargets`, `allocator.probeTargets` and
  `staticTargets.config` take the `kafka_shards` discovery source, which
  splits a large Kafka cluster over the exporters
  ([Shards](docs/KAFKA.md#shards)), in an image built with the `kafka`
  request type.

## exporter 2.26.0

### What changed for you

- `http`: with `pagination` of `type: page` or `offset`, a page that holds the
  same items as the one before it fails the scrape. A target that does not
  know `param`, or that answers its last page again past the end, had its
  items counted up to `max_pages` times. For the second kind, use
  `type: cursor` ([Pagination](docs/REQUESTS-PAGINATION.md#pagination)).
- `ftp`: a file is asked for its size and time again once it is read. One that
  changed meanwhile is read once more, and fails the scrape when it changes
  again; it was answered in part before.
- `websocket`: with `read_messages` over 1, a server that closes for an error
  before any message, as one that refuses the token does with status 1008,
  fails the scrape. The answer was an empty list, as from a server with
  nothing to say.
- `bacnet`: a request the device refuses is made again in halves, down to the
  point it refuses, so a point that is unknown or too long no longer takes
  others with it, and `points_per_request` need not be found by trial. A
  rejected or aborted request failed the whole scrape before.
- `opcua`: the `openssl` command of the [documentation](docs/OPCUA.md#security)
  made a certificate that servers on the .NET stack and Eclipse Milo refuse
  though it is trusted. Make it again with the new command if yours does.
- `kafka`: a group's `lag` and `lag_seconds` on a topic are `null` while the
  newest offset of a partition it has committed to cannot be read, as when
  the partition's leader is down. They were those of the other partitions,
  so a group's lag seemed to fall, even to 0, when a broker failed. Alert on
  the series missing too, or on the partitions offline.
- `mongodb`: `collections` and `indexes` have time series collections too,
  whose `count` is `null`: a rule that reads `.count` selects those that
  have one, as in the [example](examples/mongodb/config.yaml).
- `examples/kafka` no longer writes `kafka_consumergroup_lag` and
  `kafka_consumergroup_current_offset`, a group's lag and offset by partition.
  The sums by topic stay. On a cluster of 3,000 groups this makes 192,000
  series in place of 792,000, and takes less than half of the memory. If a
  dashboard or an alert made for kafka_exporter reads the two, take the `#`
  off their rules [in the file](docs/KAFKA.md#kafka_exporters-series).
- `examples/kafka`: `kafka_brokers` is written only for a document that has
  brokers, which one of a [shard](docs/KAFKA.md#shards) but the first has not.
- `amqp`: a queue whose node is down has an `error`, as `404 NOT_FOUND - queue
  'orders' in vhost '/' process is stopped by supervisor`, and one of a node
  just lost `no answer within the scrape's time`. A rule that says whether the
  broker has a queue should leave out those with an `error`, as in the
  [example](docs/AMQP.md#a-collector), and one that asks for a RabbitMQ
  cluster's queues should alert on `error` too. Both count in
  `http_exporter_amqp_queue_errors_total`.
- `nats`: a stream or consumer that is not answered about in time, or that the
  account may not ask about, has `found: false` and an `error`, where it failed
  the scrape.
- `sql` with `mysql`: a `TIMESTAMP` column on a server whose time zone is not
  UTC was wrong by the zone's offset, and is now the instant it holds. Take
  out what corrects for it in your rules and alerts. A `DATETIME`, and
  `NOW()`, hold no zone and are read as UTC as before:
  [Dates and time zones](docs/SQL.md#dates-and-time-zones) says how to
  convert one.
- `redis` with `sentinel`: a scrape fails while the server that the Sentinel
  names says it is a replica. Its numbers were given as the primary's.
- `sql` with `clickhouse`: a statement past a limit of the account's fails,
  also when the account's profile has `read_overflow_mode`,
  `result_overflow_mode`, `timeout_overflow_mode` or another of them set to
  `break`. The answer was cut there without an error, so a count of a large
  table was that of a part of it.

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
- [`dashboards/examples/kafka.json`](dashboards/README.md#kafka-clusters): a
  Grafana dashboard of the Kafka clusters that `examples/kafka` reads. It counts
  every series once, also for a cluster in shards while one moves between
  exporters.
- `examples/kafka`: `kafka_consumergroup_state`, the state each group is in,
  and `kafka_consumergroup_ahead_sum`.
- `kafka`: `request.metadata_ttl` lets the [shards](docs/KAFKA.md#shards) of a
  cluster that one exporter reads
  [share the cluster's metadata](docs/KAFKA.md#sharing-the-metadata), which
  each otherwise asks a broker for at every scrape. Off unless you set it. A
  new topic then shows up to that much later; leaders, replicas, offsets and
  lag are as new as without it.

### Fixed

- `http`: a relative link to the next page is resolved against the URL a
  redirect led to, not the one asked for.
- `http`: pages whose items had no place on the first page, such as
  `.data[0].rows` where `data` was empty there, lost the items of every page
  without an error. The scrape fails and says so.
- `s3file`: a store that lists a prefix in part without saying how to ask for
  the rest, as one without ListObjectsV2 does, fails the scrape. The other
  objects were missing without an error.
- `gcpmonitoring`: series left out of `format: stackdriver_exporter`, since
  they become another series under its names, are counted in
  `http_exporter_gcpmonitoring_dropped_series_total` and named on the *GCP
  Cloud Monitoring* page.
- `gcpmonitoring`: a distribution with a count and no bucket counts has its
  `+Inf` bucket alone, not buckets of 0 that put every value past the last
  bound.
- Docs: the `offset` example of pagination had `size`, which skips items when
  an API answers fewer than it is asked for.
- `opcua`: a date before 1678 or after 2262 was read as another date. Servers
  write 9999-12-31 for a time that never comes, which came out as a day in
  1816.
- OTLP export: an exemplar whose time is far off, as a target that writes it
  in milliseconds instead of seconds gives, could be sent with a negative
  time, for which a receiver refuses the whole request. It is now sent with
  its point's time.
- `http` with `request.fastcgi`: an application that stopped in the middle of
  its answer until the timeout failed with "use of closed network
  connection". The error now says that the time ran out.
- `bacnet`: a date that stands for several days, such as the last day of a
  month, was read as a date that does not exist, such as `2024-12-32`. It is
  now `null`.
- `opcua`: a server that refuses a whole Read, because it takes fewer nodes at
  once or cannot write one node's value, failed the scrape. The Read is made
  again in halves, and only the node it was refused for is `null`.
- `opcua`: nodes whose IDs came to more than 64 KiB together failed every
  scrape. The request is sent in several chunks, up to the size the server
  takes.
- `opcua`: many of the server's statuses, such as `BadCertificateUseNotAllowed`,
  were told by their number, and are by their name.
- `grpc`, `gnmi`: every call failed on a server that compresses its answers
  with gzip.
- `grpc` and the `protobuf` decoder: one `Timestamp` or `Duration` out of
  JSON's range, unset `google.protobuf.Value` or `Value` that is not a finite
  number failed the whole answer. It is `null`, or the text `"NaN"`,
  `"Infinity"` or `"-Infinity"` ([The answer](docs/GRPC.md#the-answer)).
- `gnmi`: the error of a device that refuses `encoding` or `data_type` with
  `INVALID_ARGUMENT` names them, and not the paths alone.
- `graphite`: with `follow_redirects`, a `301` or `302`, such as one from
  `http` to `https`, lost the expressions of a collector whose expressions are
  too long for a URL, and the probe failed. The form is now posted again, to
  the hosts a `307` is followed to.
- `graphite`: an expression with an escaped character in a path, such as
  `disk.o\'neil.used`, was refused at startup.
- `graphite` decoder: a tagged series with a quote or a bracket in its name,
  such as `mem.o'neil;env=prod`, had its tags left in `path` and `segments`.
- `graphite` decoder: with a Graphite that gives no tags, such as graphite-web
  before 1.1, one series that `alias()` named with a `;`, such as
  `CPU; load`, failed the whole scrape. With one that gives empty tags, the
  tags in a series' name were lost.
- `graphite` decoder: a tag called `name` on a carbon line replaced the
  series' name.
- `graphite` decoder: `value: avg` was infinite when the points' sum was too
  large for a float, and `max_age` left out a point whose time was too far off
  for the clock, though it was in the future.
- `graphite`: a static target's blank `from` or `until` was sent as it is
  instead of using the collector's.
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
- `examples/kafka`: while a partition's leader was down,
  `kafka_consumergroup_lag_sum` was `0`, as if the group had caught up, and
  the partition's `kafka_consumergroup_lag` was `-1`, as if nothing were
  committed. Both series are now missing until the lag is known again.
- `kafka`: a broker that takes connections and then hangs no longer fails the
  whole scrape, and with it every [shard](docs/KAFKA.md#shards). It has half of
  the time the scrape has left, and is then [among `errors`](docs/KAFKA.md#the-document),
  with the request it did not answer.
- `kafka_shards` refuses `kafka1:9092` beside `kafka://kafka1:9092`, one broker
  written twice, whose cluster was reported twice.
- `kafka`: with `offset_commits`, a static target that left an exporter during
  a scrape and came back within the hour could count the commits another
  exporter had counted.
- `kafka`: a scrape failed while the host of another broker than the
  target's was gone, as it waited for that broker until its time ran out.
  The rest of the cluster is now reported, and the broker is among `errors`.
- `kafka`: while partitions of `__consumer_offsets` have no leader, the
  consumer groups kept in them are missing, and `errors` now says so.
- `kafka`: with `offset_commits`, a static target that the Target Allocator
  moved to another exporter and back within the hour counted the commits that
  the other had counted.
- `examples/kafka`: a cluster without consumer groups, or without a lag in
  seconds, no longer logs a failed metric at every scrape.
- `kafka`: with Kafka 3.0 and later, the committed offsets of up to 500
  groups are asked for in one request, not one group at a time, so a cluster
  of many groups is read faster and loads its brokers less.
- `kafka`: of clusters with more than 50,000 partitions together, some never
  had a `lag_seconds`, as each one's scrape dropped what was kept of
  another. Each partition now keeps fewer offsets instead, up to 400,000
  partitions.
- `amqp`: a queue whose RabbitMQ node was down read as one the broker does not
  have.
- `amqp`: for about a minute after a node of a RabbitMQ cluster was lost,
  every scrape of the others failed at its deadline when it named one classic
  queue of that node. The other queues are answered about now.
- `nats`: a stream or consumer whose servers were down took a scrape half a
  second each, so 20 of them took 10 seconds. All are asked about at once.
- `nats`: a stream or consumer the account has no permission to ask about
  failed the scrape, with every other one's answer.
- `mqtt`: with `persistent_session`, a scrape that ended at `max_messages`
  could lose its last acknowledgements, so the broker sent up to all of its
  messages again to the next scrape, which counted them twice.
- `sql` with `mysql`: a server's `sql_select_limit` cut a statement's rows
  without an error. It no longer applies to the exporter's connections, and
  `request.max_rows` fails the scrape as documented.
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

## chart 2.25.1

### What changed for you

- Deploys exporter 2.25.1: read its `### What changed for you` before
  upgrading.

## exporter 2.25.1

### What changed for you

- Nothing; you can upgrade without changes.

### New

- Going from one page of the exporter or the Target Allocator to another is
  smoother: the browser swaps the two in one step, a page is asked for as its
  link is pressed, and the sidebar stays scrolled as far as it was. The demo,
  which shows the pages in a frame, no longer shows an empty page in between.

## chart 2.25.0

### What changed for you

- Deploys exporter 2.25.0: read its `### What changed for you` before
  upgrading.

## exporter 2.25.0

### What changed for you

- A panel of the Grafana dashboards without data says why, in place of *No
  data*: the feature no collector picked uses, the self-metric group that is
  off and what turns it on, or that there is nothing to show.
- `http_exporter_scrapes_total` counts a probe or a static target scrape when
  it ends, no longer when it starts, and leaves out a static target scrape that
  the shutdown cuts short.

### New

- The log and the debug report name the line of the SQL statement that a
  database refused, and its hint: `at line 47, column 16 of the statement;
  hint: Perhaps you meant to reference the column "o.total"`. For PostgreSQL,
  SQL Server, Oracle and Vertica; the others name a line in their own message
  where they have one. The Collectors page marks the line in its editor
  ([Errors](docs/SQL.md#errors-and-self-metrics)).
- Each entry of a `sql` collector's `statements` may name a `statement_file`
  in place of its `statement`
  ([Several statements](docs/SQL.md#several-statements)).
- The Collectors page colours a `sql` collector's statement as SQL.
- An unknown key that looks misspelt is refused with the key that was probably
  meant: `line 3: unknown key "heders" in request (did you mean "headers"?)`.
- The errors of a metric's invalid `type`, of a jq path to a key with a dash in
  it (`.free-space`, written `.["free-space"]`), and of an XPath that ends too
  soon say what to write.

### Fixed

- `http_exporter_jmx_unread_attributes_total` counts the attributes that
  Jolokia 2.1 answers as `Unsupported`. Before, it stayed at 0 with it, and
  the text was taken for the attribute's value.
- `http_exporter_sql_keepalive_failures_total` counts the idle connections
  that the driver finds broken as the keepalive takes them, as PostgreSQL's
  and MySQL's do. Before, a connection the server had closed was often made
  again without being counted.
- An exporter that waits more than 5 seconds for another one's write of a
  shared `keep_file` leaves the file as it is and logs a warning. Before, it
  wrote the file without the lock, and either could drop the other's login
  from it.
- Text of several lines that begins with a blank line keeps it on the
  Collectors page, in *Edit a copy*, and in the labels and parameters of the
  static targets that the Target Allocator hands out and discovery finds.
  Before, the first blank line was lost.
- A YAML mistake in a configuration, collector or static target file, or in the
  Collectors page's editor, is reported at the line it is on, with what is
  mostly behind it. Before, a line indented wrongly was reported as `line 1: did
  not find expected key`, the start of the block around it, however far down it
  was, and an unknown anchor without a line.
- *Paste a response* refuses `null` for a `sql` collector. Before, it was
  taken for a statement that returned no rows, which is `[]`.
- Slow probes that succeed no longer show as failures while they are in
  progress in the dashboards' "Failed probes" panels and in the failure rate
  of the [self-metrics docs](docs/SELF-METRICS.md#collector-metrics): scrapes
  and successes are now counted together.
- The documented alert on Python workers that are not reused can fire: its two
  sides had different labels and never matched
  ([Python workers](docs/SELF-METRICS.md#python-workers)).
- The dashboards' duration panels no longer list collectors without probes in
  their legends, and panels whose series are all zero no longer have an axis
  that ends at 100.
- *Paste a response* on the Collectors page works for a `sql` collector with
  several `statements`: it reads the object of each statement's rows that a
  run's *Response* shows. It took only a list of rows before, which such a
  collector's rules cannot read
  ([Several statements](docs/SQL.md#several-statements)).

## chart 2.24.0

### What changed for you

- Deploys exporter 2.24.0: read its `### What changed for you` before
  upgrading.

## exporter 2.24.0

### What changed for you

- The image has no shell, no package manager and no other command. It holds
  Python, the exporter and the few Debian packages they need, so a scan finds
  far less in it, and it is about a third smaller. `kubectl exec` into a shell
  no longer works, nor does an exec probe or `preStop` hook that runs a shell
  command: use `kubectl debug`
  ([What the image contains](docs/DEPENDENCIES.md#what-the-image-contains)).
  Python scripts cannot import `sqlite3`, `readline`, `curses` or `dbm` any
  more. An image built `FROM` this one cannot `RUN` a shell command: build it
  `FROM` a base of your own and copy the exporter into it.
- A login with [`keep_file`](docs/AUTHENTICATION.md#keeping-the-token-across-restarts)
  holds a lock on a hidden file beside it while it runs, and a shutdown waits
  for it within `--web.shutdown-timeout`.
- A few configuration errors read a little differently: one about a `grpc`
  method starts with `request.method:`, and one about a username of `nats` or
  `sip` with `request.username`, as those of the other types do.
- `~last_success`, `$last_success` and a Python script's
  [`state`](docs/PYTHON.md#state-between-runs) are kept for each forwarded
  `Authorization` and other forwarded header apart. A probe whose forwarded
  token is changed starts from the fallback and an empty state; a static
  target keeps both.
- The cloud metadata services' other addresses are refused too, unless
  `allowed_targets` lists them
  ([Restricting targets](docs/REQUESTS-CONNECTIONS.md#restricting-targets)):
  `fd20:ce::254` (GCP), `fd00:c1::a9fe:a9fe` (Oracle Cloud),
  `fe80::a9fe:a9fe` (OpenStack, Hetzner), `169.254.42.42` and `fd00:42::42`
  (Scaleway).

### New

- The self-metrics `http_exporter_response_memory_bytes`,
  `http_exporter_response_memory_max_bytes`,
  `http_exporter_response_memory_waiting` and
  `http_exporter_response_memory_wait_failures_total`, in the `capacity` group,
  show how much memory the answers of the scrapes in progress take
  ([Queues](docs/SELF-METRICS.md#queues)).
- Every key of the configuration and static target schemas has a description,
  which an editor shows beside it: `limits`, `tls`, `transform`, `retry` and
  others had none.

### Fixed

- Many scrapes with large answers at once, or a few that read many pages or fan
  out, no longer take more memory than the exporter has and have it killed.
  What the answers of all scrapes in progress take is held to half of the
  memory limit, and a scrape, or a request of a fan-out, that needs more waits
  for room within its deadline ([Memory](docs/RUNNING.md#memory)).
- The start page says when the last reload of the configuration or of the
  static target file was refused, and that an earlier one is still in force. It
  kept showing the reload before that, or none.
- An `ipmi` scrape reads the other sensors when the BMC refuses to give one
  sensor's record, and names that record among `errors`. It read no sensor.
- A `kafka` collector with `AWS_MSK_IAM` finds the region in the broker names of
  the AWS European Sovereign Cloud, under `amazonaws.eu`.
- Exporters that share a login's `keep_file` on one volume no longer send the
  same refresh token twice, nor drop each other's logins from the file.
  Before, an identity provider that takes each refresh token once locked them
  out.
- Of two `keep_file`s that hold a refresh token of the same login, the newer
  token is sent after a restart; before, the older one could be, and replaced
  the newer.
- A `keep_file` that could not be read for a while no longer brings a used
  refresh token back.
- A value that `refresh_steps` replaced is kept when a later one of the steps
  fails, and when the write of `keep_file` failed.
- A refresh token answered while the exporter shuts down is written before it
  exits.
- What reads as a credential is now masked whole in response excerpts in the
  log, the probe's answer, the pages and the traces: a quoted value with
  blanks or punctuation in it, a list, an `Authorization` header of any
  scheme, every pair of a `Cookie` header, an HTML form's inputs, and JSON
  escaped in an HTML page.
- An exporter in [allocator mode](docs/ALLOCATOR.md) that starts from its
  cached configuration no longer scrapes static targets before it knows it is
  in that mode.
- A request that waits for another's login to a `vault` secret store gives up
  at its own deadline, instead of when that login ends.
- Tenants that probe one collector and target with credentials or tenant
  headers of their own no longer share a script's `state`, nor the start of a
  `~last_success` window, which made one tenant's scrape skip what another's
  had just asked for.
- An OTLP endpoint that answers `Retry-After` with a date centuries ahead no
  longer stops the export, and the exporter's exit, for good; seconds past what
  can be counted are no longer read as none.
- An OTLP export that took its whole time to build has a limit on its request
  again; an endpoint that never answered could hold it, and the exit, forever.
- An older data point exported after a newer one, such as a cached answer's, is
  no longer taken for a counter's reset, nor sent with a start after its own
  time; and a summary without a `_count` starts again when its `_sum` falls.

## chart 2.23.0

### What changed for you

- Deploys exporter 2.23.0: read its `### What changed for you` before
  upgrading.
- `autoscaling.enabled: true` without `allocator.enabled: true` now fails
  rendering, with `type: hpa` and with `type: keda`. Without the target
  allocator every pod scrapes every static target, so each pod the autoscaler
  added repeated the work instead of sharing it. Enable the allocator, or turn
  autoscaling off and set `replicaCount`
  ([Autoscaling needs the allocator](charts/prometheus-universal-exporter/README.md#autoscaling-needs-the-allocator)).

### New

- `extraArgs` refuses the exporter's `--login.authorize` and the flags that go
  with it, as it does every flag that does one thing and exits
  ([Extra volumes and arguments](charts/prometheus-universal-exporter/README.md#extra-volumes-and-arguments)).

## exporter 2.23.0

### What changed for you

- *Identify metric source*, *Chained collectors* and *GCP Cloud Monitoring* are
  under *Insights*, a group of their own above Help in the sidebar, instead of
  under Help.

### New

- A value of `extract` read with `json` may be `true` or `false`, which a step's
  `when` takes as it is and a placeholder sends as text
  ([Chained requests](docs/REQUESTS-PAGINATION.md#chained-requests)).
- `keep_file` on an `oauth2` login with `grant_type: refresh_token`, and on the
  mail types' `request.xoauth2`, keeps the refresh token that the service
  answers in place of the one sent, so a restart sends the new one. It is for
  services that take each refresh token once
  ([Rotated refresh tokens](docs/AUTHENTICATION.md#rotated-refresh-tokens)).
- `when` on a step of `request.then` makes the step only when a jq expression
  over the values read so far gives `true`, such as
  `$chain.state == "asleep"`
  ([A step made on a condition](docs/REQUESTS-PAGINATION.md#a-step-made-on-a-condition)).
- `--login.authorize=<collector>` gets a login's first refresh token by a
  sign-in in a browser and writes it to the login's `refresh_token_file`
  ([Signing in in a browser](docs/AUTHENTICATION.md#signing-in-in-a-browser)).
- On a phone, the steps of a chain are cards with text of full size, in place of
  the workflow diagram shrunk to the page. The debug report gives each step's
  `when`.

### Fixed

- A reload that changes only settings, such as `otlp` or `web`, no longer says
  `no changes` in the log and on the start page: both name the settings that
  changed ([What a reload changed](docs/RUNNING.md#what-a-reload-changed)).
- A reload that adds, removes or renames an entry of `secret_stores` no longer
  fails the scrapes that read a secret at that moment.
- A reload that changes or removes an entry of `secret_stores` closes its
  connections to the store. Each such reload left some open for a minute and a
  half.
- An exporter started with more static targets than one of its caches holds
  otherwise keeps room for all of them from its start. It did so only after the
  first reload, and until then could log in, connect or read a schema again at
  each scrape.
- A mail collector's scrape that ended before the token endpoint answered lost
  the answer, and with it the refresh token that had replaced the one sent. The
  endpoint is now asked apart from the scrape, as an `oauth2` login's is, and the
  next scrape has the token.
- An answer of a login that began with a byte order mark was refused as no JSON.
- A step of `request.then` that set `Cookie` beside a login with `token_cookie`
  loaded, and its cookie was never sent. It is refused when the configuration
  loads, as every header that carries the login's token is.
- The answer to a probe left out the whole reason when a chain's error held a
  `secret` value and a part for the operator alone. It now gives the caller's
  part, with the secret masked.
- A debug run of a mail collector that asked for a token could wait on
  `--limits.max-active-connections` for the connection it held itself.
- A refresh token that the endpoint takes no more (`invalid_grant`) is reported
  with what to do about it.
- A trip that fans out over many items reads each answer as JSON once, however
  many values are read from it, and builds the document of `answer: all` in one
  pass: 200 items of 4 KiB take about half the time and memory.

## chart 2.22.0

### What changed for you

- Deploys exporter 2.22.0: read its `### What changed for you` before
  upgrading.
- With the target allocator, a `replicaCount` or `autoscaling.maxReplicas`
  above `allocator.maxMembers` fails rendering. The allocator refused the pods
  beyond it, which ran without any targets.

### New

- `autoscaling.type: keda` renders a KEDA ScaledObject instead of the
  HorizontalPodAutoscaler. It scales the exporters on the same targets, the
  static targets per pod under the target allocator among them, and queries
  Prometheus itself, so no metrics adapter is needed
  ([Scaling with KEDA](charts/prometheus-universal-exporter/README.md#scaling-with-keda)).
- The notes after an install warn when autoscaling reads metrics for which the
  release renders no monitor.

### Fixed

- A `params` entry of a monitor whose name YAML reads as something else, such
  as `"010"` or `"no"`, keeps its name.
- `autoscaling.maxReplicas: null` fails rendering with a message, instead of
  being refused when it is applied.
- The notes warn about a `podDisruptionBudget.minAvailable` of
  `autoscaling.maxReplicas` or more, which blocks every node drain.
- An empty `targetAuth.secretKey`, or another key or file name of the
  credential, fails rendering with a message naming it.

## exporter 2.22.0

### What changed for you

- `gcpmonitoring` collectors list their metric types every 5 minutes instead
  of every hour, so a new Google Cloud metric is read within 5 minutes. Set
  `request.descriptor_ttl: 1h` to list as rarely as before
  ([New metric types](docs/GCPMONITORING.md#new-metric-types)).
- A static target file that sets no `concurrency` now has as many targets
  scraped at once as they need, twice the scrapes due in a second and at
  least 8, instead of 8 always. A collector that sets no
  `max_concurrent_probes` no longer holds its static targets to 32 at once.
  With thousands of targets, scrapes were skipped for want of a slot. Set
  `concurrency` to keep to a fixed number
  ([Scraping](docs/STATIC-TARGETS.md#scraping)).
- The static targets' status page lists up to 1,000 targets, the failing ones
  first. Search all, or `?filter=`, looks through every target, and
  `?format=json` has them all ([Status page](docs/STATIC-TARGETS.md#status-page)).

### New

- `http_exporter_secret_store_bytes`, about how many bytes of memory the
  secrets of each secret store take ([Self-metrics](docs/SELF-METRICS.md)),
  with a panel on the exporter's dashboard. A store now also looks for secrets
  it no longer needs once they take 16 MiB, not only once there are 1,024.
- What 100,000 targets on a few exporters take, and what to set for them
  ([Many targets](docs/STATIC-TARGETS.md#many-targets)).

### Fixed

- After more than 1,000 logins at once, the tokens, refresh tokens and
  `xoauth2` tokens kept stayed as many as that burst had made. They are back
  within their bound as soon as the logins end, and after a reload that
  removes many static targets.
- Publishing a static target's result makes fewer copies of its series: for a
  target of 1,000 series with few different label sets, about a third less CPU
  time and memory allocated down by almost two thirds. A small result of a
  large response is no longer copied a second time for the cache.
- `gcpmonitoring` collectors that share a listing of metric types but set
  different `descriptor_ttl`s keep it for the shortest of them. The one that
  listed first decided for all.
- A FastCGI application's answer with a `Location` header and no `Status` is a
  redirect, `302`, as CGI has it. It was read as an empty `200`.
- The debug report, the debug page and the chain diagram show how long a fast
  request took in microseconds, no longer as `0s`.
- The chain diagram keeps the blanks of an answer it shows.
- The tables of the status, GCP Cloud Monitoring and Target Allocator pages
  need no sideways scrolling in a window 1,440 pixels wide, and a metric type
  breaks at its slashes.
- Messages no longer say `1 rows`, `1 datagrams` or `connecting: connecting to`.
- A Modbus `count` or `address` near the largest whole number is refused
  instead of overflowing.
- An exporter with tens of thousands of static targets takes about a quarter
  of the memory: with 33,000 targets of 33 series, about 0.8 GB at its
  highest instead of 3.3 GB. `/static-targets` is answered in 1 second
  instead of 5, and is no longer put together in memory first.
- An exporter reads a large share of targets with a third of the memory and
  in less than half the time. Under a memory limit, the 50,000 targets left
  after an exporter shut down were taken over in 4 seconds instead of 15.

## chart 2.21.0

### What changed for you

- Deploys exporter 2.21.0: read its `### What changed for you` before
  upgrading.

## exporter 2.21.0

### What changed for you

- The Target Allocator places targets by another hash, so the upgrade moves
  static targets and probes between exporters once. During a rollout with
  several allocator instances, those of the old and the new version place
  targets differently until the last one is replaced
  ([Members and allocation](docs/ALLOCATOR.md#members-and-allocation)).

### New

- The Target Allocator keeps up with many more exporters. With 1,000 exporters,
  1,000 collectors and 100,000 static targets, a heartbeat takes 0.2 ms instead
  of 16 ms, and placing every target for the first time 0.65 s instead of 14 s.
- A configuration of thousands of collectors loads in a third less time.
- Probes no longer wait while an OTLP export puts the waiting points in order,
  which they noticed with very many of them.
- A static target's result no longer keeps the whole page it was read from in
  memory, as a regex rule's did. With 50 targets of 1 MB pages, the exporter's
  heap went from 56 MB to 4 MB.
- Points that wait for an OTLP export take about a third less memory.

### Fixed

- A client that read the Target Allocator's `/metrics` slowly held up every
  heartbeat meanwhile.
- An exporter that refused a configuration with thousands of mistakes sent the
  allocator a heartbeat too large to be read, and dropped out of its members.
  The heartbeat now carries the first 4 KiB of what is wrong, and the exporter's
  log all of it.
- With more than 1,000 static targets that log in (`request.login`), the
  exporter dropped the tokens of some for others', and logged in at every
  scrape. Every static target now keeps its token, and what its `steps` login
  keeps.
- With more than 10,000 static targets down, their failures filled the log at
  every scrape, those of one collector did not back off (`failure_backoff`), and
  `~last_success` placeholders could start from their fallback again. The
  exporter now remembers these for every static target.
- The Target Allocator's *Identify metric source* page shows *Refresh* and
  *Auto-refresh* from the start, not only once a metric is looked up.
- The Status page's line on the Target Allocator's bundle reads
  *Configuration bundle is generation …* instead of *The bundle in force is
  generation …*.
- With thousands of static targets, the exporter forgot what it keeps of some
  for others', and asked again at every scrape. It now has room for every
  static target's Python `state` (more than 4,096 states), rotated refresh
  token and mail access token (1,000), gRPC connection and reflection answer
  (1,000), IPMI sensor records (1,000), Kafka history (100 clusters), and rate
  limit (10,000).
- A secret store of more than 1,024 secrets had them all forgotten and read
  again, and none left to use while the store was down. Every secret the
  configuration reads is now kept.
- A `derived` metric named like a series of a histogram or summary the target
  exports, such as `latency_seconds_count`, failed the whole scrape. Now only
  that metric is left out, and reported.
- The debug report says *1 record* or *1 message*, not *1 records*.

## chart 2.20.0

### What changed for you

- Deploys exporter 2.20.0: read its `### What changed for you` before
  upgrading.

### Fixed

- `off` without quotes in a values file works for `server.debug` and
  `server.statusRefresh`. YAML reads it as `false`, which the chart refused.
- `0` without quotes in a values file works for `server.configWatchInterval`,
  `server.probeTimeoutOffset`, `server.probeDefaultTimeout`,
  `allocator.settle`, `allocator.configWatchInterval` and
  `allocator.showGone`, as documented. The chart refused it.
- An invalid `server.configWatchInterval` fails rendering with the allocator
  too, where it was ignored.

## exporter 2.20.0

### What changed for you

- In allocator mode the exporter no longer has the *Chained collectors* and
  *GCP Cloud Monitoring* pages: they are on the leading Target Allocator
  instance, for every exporter at once. An exporter that reads its own files
  keeps them.
- *Pick values* in the playground has no *Pick several* slider: press one
  value or several. Each of several has its whole form, with its type,
  labels and items, and one button adds them all; *Clear all* picks none.
  Pressing another value no longer replaces the one picked; press a value
  again to leave it out ([Pick
  values](docs/DEBUGGING.md#debugging-on-the-collectors-page)).

### New

- The Target Allocator's leader shows *Chained collectors* and *GCP Cloud
  Monitoring* under Help while the configuration has such collectors: each
  chain's last trip on each exporter, the Google Cloud tables with the
  exporter of each row, and what is billed added up over the exporters.
  Exporters send only what changed, compressed
  ([Chained collectors and Google Cloud](docs/ALLOCATOR-RESULTS.md#chained-collectors-and-google-cloud)).

### Fixed

- *Find the exporter*, *Explain* and *Search all* on the Target Allocator's
  pages update the answer in place instead of loading the whole page again,
  and keep the auto-refresh chosen. The browser's Back and Forward step
  through what was asked.
- A Target Allocator follower no longer links *Identify metric source*, which
  only the leader answers.
- `starttls: true` on an `ldap`, `smtp`, `tcp` or `tlscert` collector is told
  the values that request type takes, not those of every type. The same goes
  for other keys whose values differ between request types.
- An unknown key or a wrong kind of value inside a block such as `login`,
  `xoauth2`, `rate_limit`, `decoder.binary` or an entry of `steps` is
  reported by the block's name in the file. The message named an internal
  type before, and for `discovered_targets` printed a whole one.

## chart 2.19.0

### What changed for you

- Deploys exporter 2.19.0: read its `### What changed for you` before
  upgrading.
- Values follow the exporter's renamed flags, and the old ones are refused:
  - `server.watchConfig` and `server.watchConfigInterval` are one value,
    `server.configWatchInterval`, such as `60s`. Empty, the default, does not
    watch the configuration.
  - `server.debugDangerous: true` is `server.debug: dangerous`.

## exporter 2.19.0

### What changed for you

- Several flags are renamed or merged, and the old names are refused:

  | Before | Now |
  | --- | --- |
  | `--config.watch` with `--config.watch-interval=1m` | `--config.watch-interval=1m`; `0`, the default, does not watch |
  | `--web.debug=full` with `--web.debug.dangerous` | `--web.debug=dangerous` |
  | `--static-targets-file` | `--static-targets.file` |
  | `--config.schema` | `--print-schema=config` |
  | `--config.collector-file-schema` | `--print-schema=collector-file` |
  | `--static-targets-file-schema` | `--print-schema=static-targets` |

- Two of `--version`, `--healthcheck`, `--print-schema` and `--dry-run`
  together are refused, where one of them was silently left out.
- Target Allocator: so are several of its flags:

  | Before | Now |
  | --- | --- |
  | `--static-targets-file` | `--static-targets.file` |
  | `--probe-targets-file` | `--probe-targets.file` |
  | `--self-metrics.config-file` | `--self-metrics.file` |
  | `--settle` | `--members.settle` |
  | `--heartbeat.interval` | `--members.heartbeat-interval` |
  | `--static-targets-file-schema` | `--print-schema=static-targets` |
  | `--probe-targets-file-schema` | `--print-schema=probe-targets` |
  | `--self-metrics-file-schema` | `--print-schema=self-metrics` |

- A collector's `response` block is gone. Its `charset`, `csv`, `yaml`,
  `graphite`, `binary` and `protobuf` settings are in `decoder`, beside the
  decoder's `type`, and its `namespaces` are in `transform`
  ([Decoders](docs/DECODERS.md)).
- `request.max_response_bytes` is gone: a collector's own limit is
  `limits.max_response_bytes`, which already said the same.
- `basic_auth_file` is merged into `basic_auth`, which takes `username` or
  `username_file`, and `password` or `password_file`. So a user name may be
  written out beside a password file.
  `proxy_basic_auth_file` is `proxy_basic_auth`, with `username_file` and
  `password_file` ([Authentication](docs/AUTHENTICATION.md)).
- `transform.required_libs` is gone: it was a second name of
  `transform.libraries`.
- Keys that named one thing differently in each request type have one name:

  | Request type | Before | Now |
  | --- | --- | --- |
  | `ldap` | `start_tls: true` | `starttls: required` |
  | `smtp` | `starttls_mode` | `starttls` |
  | `smtp`, `imap`, `pop3` | `grant` of `xoauth2` | `grant_type` |
  | `snmp`, also in a static target | `request_timeout`, `retries` | `resend_interval`, `resends` |
  | `kafka` | `aws_region` | `region` |
  | `sip` | `sip_transport` | `transport` |
  | `whois` | `whois_server` | `server` |
  | `websocket` | `send_text` | `send` |
  | `ipmi` | `reads` | `reports` |

### Fixed

- A reference to a secret store that names no store of `secret_stores`, or that
  stands in a key that takes none, is refused when the configuration loads in
  every key: one in a key that only some request types have, such as `radius`'s
  `secret_file` or `snmp`'s `community_file`, was only warned of, and of several
  in one mapping, such as `login.secret_files`, only one was checked. The
  message gives the key's whole path, such as
  `collectors[2].request.password_file`.
- On the Collectors page, choosing or detecting a format for Pick values writes
  a collector that loads when its `decoder` or `transform` is written on one
  line, as in `decoder: {type: csv}`, or starts with a comment, and takes out
  the settings that only the format before took, such as `decoder.yaml` or
  `transform.namespaces`.
- A refresh of a status page leaves the keyboard focus on a wide table that is
  being scrolled in browsers that do not focus a scrolling box by themselves.
- Four messages of a `kubernetes` collector name `limits.max_response_bytes`,
  the key that raises the limit, rather than one that is gone.
- A refresh of the status pages, by hand or every 30 seconds, leaves you where
  you were: the keyboard focus stays on the same tab, heading or link, a wide
  table stays scrolled sideways, and an opened chain stays open.
- On the Collectors page, a timeout below zero left a run at "Running…" for
  good; the default is used instead. Debug with no target, where the collector
  needs one, asks for it as Probe does, and a refused run no longer shows empty
  Stages and Debug report sections.
- The browser's tab and history name the collector opened on the Collectors
  page.
- A theme chosen in one tab applies to the other open tabs at once.
- Typing more than one letter in a dropdown finds the option that starts with
  them (`30` finds 30s, not 30m), and the command palette says when nothing
  matches.
- The Target Allocator's page no longer says that all discovery sources answer
  while some have not answered yet, and says "1 owned by each" instead of "1 to
  1 owned by each".
- Smaller fixes of the pages: the debug links look like links, the names in a
  row line up with its other cells, labels break less often, and a tooltip
  keeps the description a field has for screen readers.

## chart 2.18.1

### What changed for you

- Deploys exporter 2.18.1: read its `### What changed for you` before
  upgrading.

## exporter 2.18.1

### What changed for you

- Nothing; you can upgrade without changes.

### Fixed

- Target Allocator: an instance that comes to lead just after its start takes
  the discovered targets from whichever other instance holds them. It asked
  only the one of the lowest address, which may have just started too or not
  answer. With a discovery source down at that moment, it then served bundles
  without the source's targets until the source answered.
- Target Allocator:
  - A static target whose `name` is written empty has the same name on every
    replica as in the whole file. Each replica named it by its place in its own
    share, so two replicas could have different targets of one name.
  - `targets`, `discovered_targets` and `observers` that a top-level merge key
    (`<<`) brings into the static target file are read as those written out.
    The allocator refused such a file.
- An exporter whose cache directory could not take a bundle no longer reports
  that failure after the allocator goes back to the bundle in force, and puts
  that bundle's files back if they were not.
- Discovery rules see both endpoints of a Kubernetes port that is served over
  TCP and UDP under one number, such as DNS's 53 or HTTP/3's 443. Only the one
  declared first was seen, so a rule that matched the other by its `port_name`
  or `protocol` found nothing.
- Pick values on the Collectors page:
  - CSV with a line break in a quoted cell is known as CSV, and its columns can
    be picked. A label keeps the blanks around its text in *Gives*, as it does
    in a run.
  - In HTML read with CSS selectors, a value whose place is told by an
    attribute with a space in it, such as `title="CPU load"`, can be picked;
    pressing it did nothing.
  - A value beside a no-break space, in text, HTML or XML, gives its series. The
    rule written matched nothing.
  - A value under a `<dt>` with line breaks around its text gives its series.
  - A date that does not exist, such as `2026-02-30`, and a number past a
    64-bit float's range are taken as text, as the exporter cannot read them.
  - Of a list whose entries nothing tells apart, such as `[0.5, 0.6]`, the value
    picked is offered alone, instead of series that clash.
  - Down, Up, Home and End stay among the rows shown of a long table; past
    them, the focus was lost.
  - A collector written in braces is refused with the reason, instead of being
    made into YAML that does not load.
- Pick values on the Collectors page:
  - In a list whose entries are not all alike, such as numbers or `null` between
    objects, or objects that lack what the others have, the rule written reads
    the entries that have the value. jq failed on the first that had not, and
    the run gave no series at all.
  - A YAML or TOML answer with an infinity or NaN in it can be picked from. One
    such value kept the page from showing any. `NaN` and `Inf` are now offered
    as the numbers they are to the exporter, in every format.
  - An entry whose label would be a list or an object is counted as one that
    gives no series, as in a run.
- The playground finds the names of a chain's steps also where a dash has more
  than one space after it, or a line of its own, and takes no other list's
  names for them.
- Target Allocator: a box dragged in the diagram while the page refreshes stays
  under the pointer. It jumped to a corner.

## chart 2.18.0

### What changed for you

- Deploys exporter 2.18.0: read its `### What changed for you` before
  upgrading.

## exporter 2.18.0

### What changed for you

- The Target Allocator's status page has six cards instead of eleven. The
  members and what each carries are one table; *Peers*, *This instance*,
  *Self-metrics* and, on a follower, *From the leader* are one card, *Allocator
  instances*, its details folded; and the targets by origin, the probe jobs, the
  discovery sources and the discovery rules are four tabs of *Targets and
  discovery*. A new tile counts the static targets that failed. The rows of the
  average per member and the imbalance are gone from the page and stay in
  `/v1/status`.
- *Who reads this metric?* is no longer a card of the Target Allocator's status
  page. It is a page of its own, *Identify metric source*, under Help in the
  sidebar of every page. Links to an answer, `/?reads=<metric>`, keep working
  ([Who reads a metric](docs/ALLOCATOR-RESULTS.md#who-reads-a-metric)).
- *Gives* in *Pick values* shows the series in the metrics format, with their
  `# HELP` and `# TYPE` lines and `{}` after the name of one without labels.
- *Chained collectors* and *GCP Cloud Monitoring* are no longer sections of the
  exporter's status page. Each is a page of its own, linked under Help in the
  sidebar while the configuration has such collectors. The JSON is unchanged but
  for the order of the Cloud Monitoring tables
  ([Status page](docs/ENDPOINTS.md#status-page)).

### New

- The web pages follow the text size set in the browser, and on phones whose
  browser supports it the system's: texts, controls and the widths at which
  the layout changes all scale with it.
- The web pages show chosen tabs, pills, dots, notices and charts in Windows'
  contrast themes, and quieter texts and borders stand out more when the
  system asks for more contrast.
- A table of more than 15 rows, on every page of the exporter and the Target
  Allocator, shows the first 15 with a button that shows 15 more at each press.
- With several chained collectors, the *Chained collectors* page has a
  dropdown that chooses the one shown. It says whose last trip failed and
  starts at the first of them
  ([Status page](docs/ENDPOINTS.md#status-page)).
- The Overview says how many static targets failed their last scrape, and has
  a tile that says whether the OTLP export is on or failing. Its self-metric
  groups are folded away.
- The Collectors page says *from the allocator* once under its list instead of
  beside each collector. A member's page on the Target Allocator lists its probe
  targets once, and has no card for draining targets while there are none.
- *Pick values* in the Collectors page's playground reads more than JSON:
  YAML, NDJSON, logfmt, INI and TOML as a tree, CSV and the rows of a query as
  a table, XML and HTML as their elements, and other text as its lines. Press
  a value and the page writes the jq path, the column, the XPath expression,
  the CSS selector or the regular expression that reads it. Paste an answer,
  and the page finds its format and sets the decoder and the transform
  ([Debugging on the Collectors page](docs/DEBUGGING.md#debugging-on-the-collectors-page)).
- The status page has the static targets and the recent probes as two tabs of
  one card. On a phone each is a block that shows its last error, which needed
  scrolling sideways before.

### Fixed

- The keyboard's focus no longer goes under the bar at the top of the web
  pages, or behind the open menu on a phone.
- A tooltip stays while the pointer is on it, so its text can be read and
  selected.
- Screen readers are told which option a dropdown's filter is at, the
  sidebar's groups are named, and each filter form has a name of its own.
- Small links in the tables, column headings and ⓘ buttons are at least 24
  pixels high, and a tile's value wraps instead of being cut off.

## chart 2.17.0

### What changed for you

- Deploys exporter 2.17.0: read its `### What changed for you` before
  upgrading.
- `server.probeMaxConcurrent` is now `64` and `server.pythonMaxWorkers` `24`,
  where both were unlimited: a burst of large answers or of Python scripts
  could have a pod of the default 512Mi killed for its memory. A probe past 64
  trips at once is answered `503`, and a script past 24 waits for a worker.
  Raise both with `resources.limits.memory`, and `server.pythonMaxWorkers` when
  there are more than 24 Python collectors; `0` removes a limit
  ([Limiting concurrent probes](docs/RUNNING.md#limiting-concurrent-probes)).

## exporter 2.17.0

### What changed for you

- The exporter now has at most as many connections to targets open at once as
  half of the files it may open (`ulimit -n`), of every request type together.
  At the limit it closes idle connections, then has a scrape wait within its
  deadline, and a scrape that gets none fails, saying so. An exporter that
  needs more connections at once than that needs a higher `ulimit -n`
  ([The most connections at once](docs/REQUESTS-CONNECTIONS.md#the-most-connections-at-once)).
- The exporter's heartbeats to the Target Allocator say how its static
  targets' last scrapes went. Update the allocator and the exporters
  together to see every result
  ([Scrape results](docs/ALLOCATOR-RESULTS.md#scrape-results)).
- The views of a member, an entry and a rule on the allocator's page, and
  their JSON, list the targets that need attention first, then by name.
- A `gcpmonitoring` static target has one series more,
  `http_exporter_target_partial`.
- The GCP Cloud Monitoring section of the exporter's status page, and of its
  JSON, has a fifth table, *Metric types*.

### New

- Self-metrics and two dashboard panels for the connections to targets:
  `http_exporter_connections_open`, `http_exporter_connections_max`,
  `http_exporter_connections_waiting` and
  `http_exporter_connection_wait_failures_total`
  ([Queues](docs/SELF-METRICS.md#queues)).
- Measured advice for `--probe.max-concurrent` and `--python.max-workers`: what
  answers of each size take, and how to choose both for a memory limit
  ([Limiting concurrent probes](docs/RUNNING.md#limiting-concurrent-probes)).
- The Target Allocator's status page shows how the last scrape of every
  static target went, whichever exporter has it: the count of each result,
  and the targets that failed or read only a part first, with the error and
  a link to the exporter's status page. The views of a member, an entry and
  a rule show each target's result, and filter by it
  ([Scrape results](docs/ALLOCATOR-RESULTS.md#scrape-results)).
- *Who reads this metric?* on the Target Allocator's status page: give a
  metric's name, of any request type, and it shows the targets that the
  metric comes from, their collector, their exporter and how their last
  scrape went, without asking a target anything. Targets that choose their
  metrics' names themselves are listed as ones that may have it. It takes a
  Google Cloud metric type too, and names the shard that reads it
  ([Who reads a metric](docs/ALLOCATOR-RESULTS.md#who-reads-a-metric)).
- `http_exporter_target_partial` is 1 while a static target's last scrape
  succeeded without all it was to read. Such a target counts as up, so alert
  on `http_exporter_target_partial == 1` too. The exporter also logs such a
  scrape as a warning, and once when everything is read again
  ([Errors and self-metrics](docs/GCPMONITORING.md#errors-and-self-metrics)).
- The status page lists each Google Cloud metric type, or PromQL query, of a
  target's last scrape, with its series, its time and its error
  ([The status page](docs/GCPMONITORING.md#the-status-page)).
- A debug run may read one metric type alone, billed for that one instead of
  the whole scope
  ([Debugging one metric type](docs/GCPMONITORING.md#debugging-one-metric-type)).
- The *Peers* card of the Target Allocator's status page says which instance
  failed a check, when and why, and whether it answers again. The count of
  failed checks is red only while an instance fails
  ([Status page](docs/ALLOCATOR.md#status-page)).
- *Pick values* in the Collectors page's playground writes metrics for you:
  press a value in a pasted JSON answer, or in what a target answered, and
  the page adds the rule that reads it, for one item or for every item of a
  list, with the labels that tell the series apart. Add several values at
  once, give the collector its name and path, and copy it as a collector file
  ([Debugging on the Collectors page](docs/DEBUGGING.md#debugging-on-the-collectors-page)).
- `pue_allocator_static_target_results{result}`, on the Target Allocator's
  `/metrics`, counts the static targets by how their last scrape went, over
  all the exporters, and its dashboard has a panel of them
  ([Scrape results](docs/ALLOCATOR-RESULTS.md#scrape-results)).

### Fixed

- A burst of scrapes that needed more connections than the process may open
  files no longer fails with `too many open files`, nor keeps the exporter
  from answering `/health`.
- A Google Cloud shard that the Target Allocator moved to another exporter
  stayed on the status page of the old one, its errors included, for up to a
  day.
- The GCP Cloud Monitoring section of the exporter's status page keeps
  long metric types and shard names whole, or breaks them at a slash or an
  underscore, gives errors more room, and is easier to read on a phone. Its
  Targets table shows the first two entries of a long list, and the rest on a
  click.

## chart 2.16.0

### What changed for you

- Deploys exporter 2.16.0: read its `### What changed for you` before
  upgrading.

### New

- `allocator.staticTargets`, `allocator.probeTargets` and
  `staticTargets.config` take the `gcp_shards` discovery source, which splits
  a Google Cloud scoping project over the exporters
  ([Shards](docs/GCPMONITORING.md#shards)).

## exporter 2.16.0

### What changed for you

- A `gcpmonitoring` scrape cut short by a `429` or its deadline no longer
  loses what it had read. It succeeds with those series, and says among the
  document's `errors` and on the status page how many reads were not made.
  Prometheus text has no `errors`: watch
  `http_exporter_gcpmonitoring_failed_reads_total`
  ([Errors and self-metrics](docs/GCPMONITORING.md#errors-and-self-metrics)).

### New

- The status page shows a scrape or a probe that succeeded without all it was
  to read as `partial`, with what was not read, and the Collectors page's runs
  and the debug reports say so. Such a `gcpmonitoring` scrape had looked like a
  full success ([Status page](docs/STATIC-TARGETS.md#status-page)).
- A Google Cloud scoping project of hundreds of projects can be read by many
  exporters together. A `gcpmonitoring` target such as
  `projects/eu-monitoring/shards/3of16` reads one part of it, and the new
  `gcp_shards` discovery source writes the parts out for the Target Allocator
  to spread. `shard_by: project` splits the types with the most series by
  monitored project ([Shards](docs/GCPMONITORING.md#shards)).
- `http_exporter_gcpmonitoring_failed_reads_total` counts the listings, reads
  and queries of a `gcpmonitoring` collector that failed or were not made, and
  the type's dashboard shows it ([Self-metrics](docs/SELF-METRICS.md)).
- `gcpmonitoring` scrapes read less: answers come without indentation, only
  the newest point of a series is decoded, and prefixes are listed at once
  rather than one after another
  ([What a scrape reads](docs/GCPMONITORING.md#what-a-scrape-reads)).
- The web pages say when an answer is late. After 0.3 seconds, *Probe*, *Debug*,
  the OTLP endpoint test and a collector's YAML show placeholder lines where the
  answer will be, the first three with the seconds waited. *Refresh* on the
  status pages of the exporter and the Target Allocator, and the buttons that
  load a run's further series, show a spinner
  ([Debugging on the Collectors page](docs/DEBUGGING.md#debugging-on-the-collectors-page)).

### Fixed

- In allocator mode with `--web.debug=full`, opening a collector on the
  Collectors page no longer waits up to 2 seconds for a Target Allocator that is
  slow or away. The page and the collector's YAML come at once, and the static
  targets on other exporters follow when the allocator answers, with *Try again*
  when it does not
  ([Debugging on the Collectors page](docs/DEBUGGING.md#debugging-on-the-collectors-page)).
- A `gcpmonitoring` `type` that the scoping project's listing lacks, as a
  custom type defined in a monitored project may be, is read. It was only
  reported as missing
  ([What a scrape reads](docs/GCPMONITORING.md#what-a-scrape-reads)).
- A `gcpmonitoring` read whose page is larger than the response limit is asked
  for in smaller pages. It failed at every scrape
  ([The keys](docs/GCPMONITORING.md#a-collector)).
- A `gcpmonitoring` prefix of very many metric types no longer fails to list
  because the page is larger than the response limit
  ([Limits](docs/GCPMONITORING.md#limits)).
- An `ipmi` collector with `sel_entries` no longer loses the event log for good
  once the BMC no longer has the last entry the exporter read, deleted or
  overwritten by newer ones. Every scrape after that said `requested sensor,
  data or record not present`; the log is now read again whole
  ([The event log](docs/IPMI.md#the-event-log)).
- An `ipmi` event log never added to or never erased, whose BMC answers the
  time 0, now has `null` as `last_add_timestamp` or `last_erase_timestamp`,
  not 1970 ([The document](docs/IPMI.md#the-document)).
- An `ntp` scrape of a chronyd that is not synchronised yet now says so. It
  said that the server answered a Kiss-o'-Death of an unknown code
  ([The request and its reply](docs/NTP.md#the-request-and-its-reply)).
- An `ntp` reply without a receive timestamp is ignored rather than read as an
  offset of years, and a Kiss-o'-Death without timestamps is reported by its
  code rather than waited past
  ([The request and its reply](docs/NTP.md#the-request-and-its-reply)).
- `sshfile` and `sshexec` take a host whose `known_hosts_file` line writes its
  name with upper-case letters, as OpenSSH does. They said that the host was
  not in the file ([Host keys](docs/SSHFILE.md#host-keys)).
- An `s3file` object stored with `Content-Encoding: gzip` is now decompressed.
  It failed to decode
  ([What a read asks of the store](docs/S3FILE.md#what-a-read-asks-of-the-store)).
- An `s3file` read of an archived object, such as one in GLACIER, now says that
  it is archived, rather than that the credentials lack a permission, and a
  read of a bucket in another region names the region to set
  ([Troubleshooting](docs/S3FILE.md#troubleshooting)).
- An `ipmi` scrape that a BMC refuses with an answer of only a status now says
  why, such as that the BMC does not offer the `cipher_suite`. It said that the
  answer did `not name this console's session`
  ([Errors and self-metrics](docs/IPMI.md#errors-and-self-metrics)).
- A long `snmp` walk no longer takes memory far beyond its answer. Every value
  read with SNMPv1 kept 64 KiB in memory until the scrape ended: an exporter
  that walked 6,000 values took 460 MB, and takes 54 MB now
  ([SNMP](docs/SNMP.md)).
- An `snmp` agent that answers an object with an empty value no longer fails the
  whole scrape: an empty number or address is `null`, and an empty identifier
  `0.0`. Nor does an SNMPv2c agent that answers `noSuchName`, or an agent that
  answers it without saying for which object when only one was asked
  ([SNMP](docs/SNMP.md)).
- An `snmp` scrape with SNMPv3 no longer fails when the agent's answer about its
  clock arrives twice ([SNMPv3](docs/SNMP.md#snmpv3)).
- A `gcpmonitoring` collector can group by, and take as `metadata_labels`, user
  labels whose name holds `-`, `.` or `/`, such as `app.kubernetes.io/name`
  ([Google Cloud Monitoring](docs/GCPMONITORING.md)).
- A `gcpmonitoring` scrape that waits for another scrape's listing or access
  token now stops at its own deadline. The wait for a token is also bounded for
  the `gcp` secret store and Google Cloud project discovery
  ([Limits](docs/GCPMONITORING.md#limits)).
- Listings of Google Cloud metric types that no collector reads any more are
  dropped a day after they expire, and never more than 10,000 are kept
  ([Limits](docs/GCPMONITORING.md#limits)).
- A `bacnet` point whose text is in a character set the exporter does not read
  is now `null` and named in `errors`. It failed the whole scrape
  ([Limitations](docs/BACNET.md#limitations)).
- A `websocket` scrape whose server closes without sending a message now shows
  the status and reason the server gave. It said that no message came within
  `read_window` ([Troubleshooting](docs/WEBSOCKET.md#troubleshooting)).
- A secret store that accepts a request and does not answer it no longer holds
  up scrapes that have a previously read secret. They wait at most 1 second,
  then use that secret for as long as `max_stale` allows. Before, each waited
  for the store's whole `timeout`, 5 seconds, and could fail
  ([Secret stores](docs/AUTHENTICATION.md#secret-stores)).
- Reading a deleted or destroyed version of a Vault secret now says so. The
  error said that Vault has no secret at the path
  ([HashiCorp Vault](docs/AUTHENTICATION.md#hashicorp-vault)).
- An `aws` secret store in the AWS European Sovereign Cloud (`eusc-de-east-1`)
  is now asked at `amazonaws.eu`, and one in an AWS isolated region at that
  region's domain, without an `endpoint`
  ([AWS Secrets Manager](docs/AUTHENTICATION.md#aws-secrets-manager)).

## chart 2.15.0

### What changed for you

- Deploys exporter 2.15.0: read its `### What changed for you` before
  upgrading.

### Fixed

- `goMemLimit`, on by default, now holds for the Target Allocator's container
  too, as a share of `allocator.resources.limits.memory`. With tens of
  thousands of targets the allocator could grow past its memory limit and be
  killed: with 25,000 it peaked at 356 MiB when measured, and at 234 MiB with
  the Go memory limit of the default 256Mi.

## exporter 2.15.0

### What changed for you

- A `sql` collector on SQL Server or Snowflake takes queries only, as one on
  Oracle does. Neither database has a read-only transaction, so a statement
  that committed could write. On SQL Server a statement must be one query that
  begins with `SELECT` or `WITH`: `EXEC` of a stored procedure, `DECLARE` and a
  second statement are now refused when the configuration loads. On Snowflake
  it must begin with `SELECT`, `WITH`, `SHOW` or `DESCRIBE`
  ([The statement](docs/SQL.md#the-statement)).

### New

- The Target Allocator takes `--runtime.memory-limit-ratio`, as the exporter
  does, so Go collects garbage harder as the heap nears the container's memory
  limit instead of growing past it
  ([Running it](docs/ALLOCATOR.md#running-it)).

### Fixed

- The exporter sets its Go memory limit before it reads its configuration and
  static targets, no longer after, so reading large files keeps to it too.
- On the Target Allocator's page, the This instance tile no longer cuts off
  Leader or Follower in a window about 1,000 pixels wide.
- In Chrome and Edge on a Mac, the web pages' shortcut hints now say ⌘ as they
  do in Safari and Firefox, no longer Ctrl.
- On a phone, the Collectors page shows a configured collector's YAML above
  the Input card instead of between it and the Output, so a run's result
  starts right below the Input card.
- The documented `request.stream` collector for Prometheus's notifications
  always reported 0. It now counts the active ones, and fails when Prometheus
  has no subscriber slot free instead of reporting 0
  ([Answers that never end](docs/REQUESTS.md#answers-that-never-end)).
- On an iPhone, a tap into a field of the web pages no longer zooms the page
  in and leaves it wider than the screen.
- The fold arrows of the JSON viewer sit on their lines, no longer below them.
- A dropdown whose options are wider than its button no longer runs off a
  phone's screen, and a probe parameter's name is no longer cut off.
- On the status page, a chained target's row starts with its name as the other
  rows do, with its chain below, and a probe's status and series count no
  longer break over four lines on a phone.
- In a run's result, the value column's heading stands over its numbers, and
  a log record's time stays on one line.

## chart 2.14.0

### What changed for you

- Deploys exporter 2.14.0: read its `### What changed for you` before
  upgrading.
- With the target allocator, a stopping exporter pod now keeps serving for
  longer, 45 seconds with the defaults, so that a rollout costs no probe and
  no static target scrape. `server.shutdownDelay` is empty by default and
  worked out from `allocator.scrapeConfig.refreshInterval` and
  `staticTargets.monitor.interval`; without the allocator it is still `5s`.
  An empty value used to leave the flag out: use `0s` for no delay
  ([Shutting down](charts/prometheus-universal-exporter/README.md#shutting-down)).
- The allocator's static targets are read by a `PodMonitor` instead of a
  `ServiceMonitor`, which changes the `job` label that Prometheus adds. Your
  Prometheus's `podMonitorSelector` must select it, or set
  `staticTargets.monitor.type: service`.

### Fixed

- A release whose name begins with a digit, such as `123`, installs: its
  objects are named `pue-123-prometheus-universal-exporter`, as Kubernetes
  refuses a Service whose name begins with a digit. A `fullnameOverride` that
  begins with one fails rendering and says why, instead of failing halfway
  through the install.
- With the target allocator, Prometheus kept probing a stopping exporter pod
  after it was gone, until it next asked the allocator for the targets, and
  recorded failed probes in every rollout.

## exporter 2.14.0

### What changed for you

- A chain's step whose `path` sends an `optional` value that was not found
  fails with an error that names the placeholder. It was sent as empty text, so
  `/jobs/{{chain.id}}` asked for `/jobs/` and read its answer as the job's
  ([Values and placeholders](docs/REQUESTS-PAGINATION.md#values-and-placeholders)).
- The values a chain reads are held to `max_response_bytes` together, under
  `answer: last` too. A fan-out could hold up to 1000 values of that size each.
  A chain that reads more than the limit fails and says so; raise the limit for
  it ([Time, retries and the response limit](docs/REQUESTS-PAGINATION.md#time-retries-and-the-response-limit)).
- An exporter in allocator mode that is stopped and is back under the same
  name within `--settle` no longer keeps its static targets: the other
  replicas scrape them meanwhile, and it gets a share again `--settle` later.
  One that is killed, or cannot be reached for a while, keeps them as before.

### New

- Up to 16 idle connections to one host are kept between scrapes, where it was
  8. A fan-out with a `concurrency` above 8, or several scrapes of one host at
  the same time, no longer makes some of its connections anew each time.

### Fixed

- An exporter that waits for the target allocator's first configuration no
  longer warns at startup that `/probe` asks for no credential, which it could
  not know yet. It warns once the configuration has come, if that sets no
  `web.basic_auth`.
- A fan-out holds no more of an answer than what it reads. A value read with
  `form`, a part jq cut from a longer text, and an answer with much white space
  around it each kept the whole answer in memory until the trip ended.
- The headers of a fan-out's answers are held to 16 MiB together. They were
  bounded only one by one, at 1 MiB each.
- A fan-out renders the values it sends once, not again for each item. Over
  1000 entries of 1 KB this took 1 GB of allocations and half a second.
- A fan-out over a large list marked `secret` no longer spends its time masking
  it: 1000 entries took 30 seconds of CPU, and now take a quarter of a second.
- A trip of a chain whose new login fails makes no other. Under
  `on_item_error: skip`, the items left each logged in again with the same
  password, for which a server may lock the account.
- The status page's record of a chain's last trip keeps the start of each value
  and entry. It kept them whole, whatever their size.
- Two kinds of connection were left out of the bound on idle connections
  ([Connections](docs/REQUESTS-CONNECTIONS.md#connections)), and could use up
  the files the exporter may open (`ulimit -n`) while targets were slow: those
  of `http` scrapes that timed out while the connection was being made, and
  those closed for others whose servers do not answer the goodbye (`amqp` and
  `opcua` with `keep_connection`).
- A reload that changes an `mqtt` collector with `keep_connection` no longer
  fails a scrape of it that is waiting for its first messages.
- `gnmi` with `request.keep_connection` now and then ended a connection it had
  just made as if the device had closed it, and made another for the next
  scrape.
- With the target allocator, replacing an exporter left its static targets
  unscraped for up to about 30 seconds, since they moved only `--settle` after
  it had said it was stopping, and it dropped them itself at once. They now
  move the moment it says so, and it scrapes and serves its last share until
  `--web.shutdown-delay` has passed
  ([Handover](docs/ALLOCATOR.md#members-and-allocation)).

## chart 2.13.1

### What changed for you

- Deploys exporter 2.13.1: read its `### What changed for you` before
  upgrading.

### Fixed

- A release named as a word YAML reads as something else, such as `true`,
  installs, and so do `nameOverride` and `namespaceOverride` with such a word
  or digits: the names, namespaces and labels were not written as strings. A
  release name or a `fullnameOverride` that begins with a digit is still
  refused by Kubernetes, which allows no Service of such a name.

## exporter 2.13.1

### What changed for you

- A fan-out item whose entry has no value for a placeholder the step sends
  (`{{each.id}}` of an entry without `id`), or an empty one in the `path`,
  fails with an error that names the placeholder. It was sent as empty text,
  so `/jobs/{{each.id}}` asked for `/jobs/` and read its answer as the
  entry's ([Values and placeholders](docs/REQUESTS-PAGINATION.md#values-and-placeholders)).
- `pue_allocator_weight_label_fallbacks_total` is in the Target Allocator's
  self-metric group `allocation`, as its docs say; it was switched on and off
  with `discovery`.
- An `sql` collector with the `oracle` driver takes queries only: a statement
  that does not begin with `SELECT` or `WITH`, or whose `WITH` declares a
  PL/SQL function or procedure, is now a startup error. Oracle's read-only
  transaction did not stop these: `DROP`, `TRUNCATE`, `CREATE` and a PL/SQL
  block with a `COMMIT` took effect at every scrape
  ([The statement](docs/SQL.md#the-statement)).

### Fixed

- A number that jq computes, such as `{json: .id + 1}` or `{json: .jobs | length}`,
  can be read by a chain's `extract` and a `steps` login. It was refused with
  "gave a number; it must give text, a number or a list".
- Fan-out items refused one expired token at the same time share the trip's
  one new login and are all sent again. All but the first failed.
- A fan-out under `answer: all` stops once its answers pass
  `max_response_bytes` together. They were all kept in memory first, up to
  1000 answers of that size.
- The values a fan-out reads over an empty list are empty lists. A later step
  sent them as empty text, which broke a JSON body.
- A value marked `secret` is masked where it was still shown in a debug
  report: `{{each.<field>}}` of a secret list, a secret that begins with
  another one, and the start of an answer whose step failed on another value
  or that was cut within the secret.
- A step's `query` beside `url` leaves the rest of the link's query as it is
  written. Pairs with a `;` or an odd `%` were dropped.
- An answer that starts with a UTF-8 byte order mark is read as JSON by a
  chain's steps.
- The workflow diagram and the text report count the items cancelled when
  another failed apart from those that went through, always show the item
  that failed, and no longer say "and -4 more".
- A fan-out cut short because the client went away says so, not that the
  deadline came.
- The [Grafana dashboards](dashboards/README.md):
  - *All* no longer takes in what a variable does not list: the resource
    panels showed every program in the same Prometheus, and a request type's
    dashboard the probes of every type's collectors.
  - The Target Allocator's *Instance* lists its followers, not only the
    leader, and its rows are its self-metric groups.
  - The links between the exporter's and the allocator's dashboards no longer
    carry a job and instance the other one does not have.
  - The numbers of collectors and static targets no longer turn red at 80.
  - *Kept out of the members* shows the exporters of another version too.
  - Panels of the time since something show nothing before it first happens,
    not 56 years.
  - Values of different units in one panel have an axis each, observers have
    a panel for each, shares end at 100%, and the request types' byte counts
    are in bytes per second.
  - *Builds* shows the sql drivers, the chain panels have descriptions, and
    discovery lookups are told apart by entry, or by kind and owner.
- A scrape with the `oracle` driver ends at its deadline when the server
  accepts what it is sent and does not answer. It waited until the server
  answered or the connection broke, long after Prometheus had given up. The
  same bound now holds for every `sql` driver but `vertica`, which had its
  own, and for keepalive pings.
- In allocator mode, the Collectors page's table *Static targets on other
  exporters* is directly below the choice of input, where its note points,
  and no longer at the foot of the panel.
- Beside a taller card, the Collectors page's code windows (the collector's
  YAML and the pasted response) fill their own card instead of leaving its
  foot empty.
- The Collectors page offers the timeout only to probe a target. A pasted
  response, which waits for none, no longer shows it, and its run has the
  default limit.
- Idle connections can no longer use up the files the exporter may open
  (`ulimit -n`) when several request types keep connections, or `http`
  collectors have different connection settings. Each pool was held to a
  quarter of the limit by itself; now all of them together are, `grpc`'s
  included ([Connections](docs/REQUESTS-CONNECTIONS.md#connections)). With a
  low limit and many targets, fewer connections are reused than before: raise
  the limit to more than four times the number of targets to keep one to each.
- Reloads that change `allowed_targets` or `denied_targets`, and debug runs
  with edited lists, no longer leave the old lists in memory.
- An answer read with `request.stream.messages` whose last message passes
  `max_response_bytes` fails with the error that names the `request.stream`
  keys to change, not with the general one.

## chart 2.13.0

### What changed for you

- Deploys exporter 2.13.0: read its `### What changed for you` before
  upgrading.
- With a discovery source, the allocator's leader needs a majority of
  `allocator.replicas`. With the default of 2, no new targets are discovered
  while either pod is missing, and the ones known are served on. Set 3 for
  discovery to go on with one missing. Change the number in the values, not
  with `kubectl scale`.
- With an odd `allocator.replicas` from 3 and a discovery source, a rollout
  now stops an old allocator pod before it starts the new one.

### New

- `allocator.showGone` sets how long the allocator's diagram goes on drawing a
  pod that stopped or stopped answering (`--web.show-gone`), `1h` by default.

## exporter 2.13.0

### What changed for you

- `pue-allocator` with `--peers`: a leader now needs a majority of the
  instances, 2 of 2, 2 of 3 or 3 of 4. With two instances, no new targets are
  discovered while either is missing, and the ones known are served on. Run
  three for discovery to go on with one missing.
- `--peers.count`, how many instances there are to be, is required when an
  entry of `--peers` is a name.
- A leader stays when an instance of a lower address comes.
- A failed login no longer brings out the last good result of
  `cache.stale_if_error`. That goes for a `401` or `403` to `request.login`'s
  own request, to a `websocket` handshake, and to a `gnmi`, `kubernetes`,
  `gcpmonitoring` or `s3file` request. Such probes fail, as those of `http`
  collectors did.
- The response cache takes at most a quarter of the memory limit, the
  container's or `GOMEMLIMIT`, or 512 MiB without one, over all collectors.
  Past that, the collector whose results take the most gives up those closest
  to expiry, and the log says so. A long `cache.ttl` and probes of many targets
  could use up the memory, since only the number of entries was bounded.
- A response kept to be revalidated is dropped an hour after its result
  expired. It was kept until `limits.max_cache_entries` was reached.
- The messages that all `mqtt` connections with `keep_connection` hold are
  bounded at 64 MiB together. Past that, messages are dropped and counted in
  the document's `connection.dropped`.
- A login fails when its token, or the values `login.keep` names together, are
  over 64 KiB.
- `/debug/run`, for a script that posts runs:
  - `report` never holds the run's series, also when a line of them is over
    8 KiB: the whole report is `report` followed by `series` whenever
    `report_series` is true.
  - An answer in `steps` for a step the chain does not have, or for a
    collector without a chain, is refused with `400`. It was ignored.
- A `kafka`, `nats`, `amqp` or `mongodb` collector with a `tls` block now
  speaks TLS to a target written without a scheme, `amqp` on port 5671. For
  plaintext, take the `tls` block out.
- The first scrape of an `mqtt` collector with `persistent_session` after the
  exporter starts subscribes to its topics again, and the broker sends their
  retained messages once more.
- A target that asks for plaintext with `mqtt://`, `ws://`, `nats://`,
  `amqp://`, `mongodb://`, `kafka://` or `ftp://` is refused when its
  collector, or the static target itself, has a `tls` block. It went out in
  the clear, the password with it, and the block was ignored. Use the scheme
  with TLS or leave the scheme out; for plaintext, take the `tls` block out.
- The error for a duplicate series says more after the metric's name: its
  labels, or `without labels`. Change an alert that matches the whole text.
- The Collectors page no longer says *Static targets of …, the collector
  chosen.*
- A debug run of an `mqtt` collector with `keep_connection` makes a connection
  of its own instead of using the kept one.
- An `opcua` node, a `bacnet` point or a `modbus`, `modbusrtu` or
  `solarmanv5` read that the device answers with an error no longer fails the
  scrape. Its value is `null`, the document's new `errors` list says why, and
  the other values are kept. The scrape still fails when none could be read,
  or the device does not answer. To alert on one bad sensor, export
  `.errors | length`. Write a flag as `.running`, not
  `if .running then 1 else 0 end`, which turns an unread one into 0. No node,
  point or read may be named `errors`.
- The [metric lint](docs/DEBUGGING.md#metric-lint) of `--dry-run` and the
  Collectors page has five more rules, and a more careful `unit-suffix`. It
  is still only advice: nothing fails because of it. Silence a rule for a
  collector with `lint.ignore`.
- A label that `transform.remove_labels` or `transform.rename_labels` names,
  and that the collector does not produce, is logged as a configuration
  warning.
- A debug run of an `mqtt` collector with `persistent_session` has a session
  of its own. It used to take the messages the broker had queued for the next
  scrape, and to cut off a scrape in progress.

### New

- `pue_allocator_peers_needed`, how many instances a leader needs. The
  allocator's pages and `/v1/status` say when no instance leads and why.
- The Target Allocator's diagram goes on drawing exporters and allocator
  instances that went, with when they were last heard from: grey for those
  that stopped, red for those that stopped answering, as after a crash.
  `--web.show-gone` says for how long, `1h` by default, at most `24h`, `0` for
  not at all ([Status page](docs/ALLOCATOR.md#status-page)). One that is
  shutting down is now grey too, no longer red.
- The Status pages of the exporter and of the Target Allocator warn when two
  or more exporters, or two or more allocators, send OTLP under the same
  identity, so that their series overwrite each other. They name the others
  and the setting to change. Exporters without an allocator do not know of
  each other, so they cannot warn.
- On an exporter with an allocator, the Collectors page lists the static
  targets that other exporters scrape in a small table, which updates in
  place as targets move.
- `duplicate metric series` names the labels of the series, so the rule or
  the row that made it twice can be found. The answer to a probe has the
  labels' names, and the exporter's log their values too.
- `request.stream` on an `http` collector reads an answer that never ends,
  such as server-sent events or a watch API, for a `window` or until a number
  of `messages` has come, and makes metrics of what came
  ([Answers that never end](docs/REQUESTS.md#answers-that-never-end)). Such an
  answer failed the scrape at its timeout before.
- The `sse` decoder reads server-sent events into a list for `jq`, `yq` and
  Python, and is chosen for `Content-Type: text/event-stream`
  ([Server-sent events](docs/DECODERS.md#server-sent-events)).
- **Persistent connections.** `amqp`, `gnmi`, `kafka`, `ldap`, `mongodb`,
  `nats`, `opcua` and `redis` collectors can keep their connection, logged in,
  between scrapes: `keep_connection: true`, off by default, with
  `idle_timeout`, as `mqtt` has. One the server closed is replaced within the
  same scrape ([Kept connections](docs/REQUESTS-CONNECTIONS.md#kept-connections)).
  `connections.max_per_target` and `connections.max_idle_per_target`, `sql`'s
  keys, bound how many are open to a target and how many stay open.
- `http_exporter_<type>_connections` and `http_exporter_<type>_connects_total`
  count them for each type (`kafka` has the first), and
  `http_exporter_<type>_limit_waits_total` and
  `http_exporter_<type>_limit_failures_total` the scrapes that waited or
  failed at `max_per_target`, on the types' dashboards.
- On the Collectors page, a static target's debug run has a switch to use or
  reuse a persistent connection, off by default. The result says whether the run
  reused it, made it, or left it alone.
- Lint rules `missing-help` (no `description`), `target-label` (a label `job`
  or `instance`, which Prometheus sets itself), `reserved-suffix` (a gauge
  named `_count`, `_sum`, `_bucket` or `_created`), `name-style` (capital
  letters, a colon, the type in the name) and `timestamp-value` (a
  `_timestamp_seconds` value in milliseconds).
- `unit-suffix` knows more units (terabytes, network speeds, power, energy,
  Fahrenheit, frequency, length, mass and others), units before a name's last
  word (`latency_ms_p99`), and rules with a `time_format`.
- `unbounded-label` recognises e-mail addresses, texts with a UUID in them,
  image digests and HTTP dates.
- The status page's GCP Cloud Monitoring section has its explanations behind
  ⓘ buttons, a title on each table, and fits a phone's screen.
- **Web pages, tidied up.** The status page's tables have a scrape's result
  next to its target, so a phone shows it without scrolling, and the Target
  Allocator's pages show roles and the state of a bundle as pills. With no
  leader, the notice that says so is red on every page of the Target Allocator.

### Fixed

- A network split between Target Allocator instances could give each side a
  leader, and the discovered targets then flipped between the two
  ([Electing the leader](docs/ALLOCATOR.md#electing-the-leader)).
- `ipmi` keeps at most 400,000 sensor and event log records of each kind over
  all targets. A thousand targets with very long lists could take gigabytes.
- The response cache and the requests that identical probes share:
  - A probe with a short scrape timeout failed the probes that shared its
    request, however much time they had. They now ask the target again.
  - A result that the scrape's deadline cut short, such as an MQTT read
    window or an HTTP stream that ended early, was cached for every probe. A
    caller with a tiny scrape timeout could leave the others with an empty
    result for the whole `ttl`. It now answers only probes with no more time.
  - A probe sending the text `{{date}}` as a parameter could store its answer
    as that of a static target whose own parameter is that placeholder.
  - After a redirect, the `ETag` of the last page was sent to every URL on
    the way, and a `304` from another page brought the old page back.
  - An error page that `accept_status` accepts was revalidated. A target that
    had recovered could go on looking down for as long as it answered `304`.
- The Collectors page's debug tools:
  - A collector whose request needs a probe parameter, such as
    `{{param_tenant}}`, can be run on a pasted response, which makes no
    request. Parameters can be filled in for a pasted response too, for the
    labels and expressions that read them.
  - A playground copied from a collector can add a parameter that its labels
    or expressions read, or take one out, and still be run on a target. Both
    were refused.
  - The answer of a run with tens of thousands of series is bounded. Its
    OTLP tab shows the first 2000 data points and says how many there are,
    where 60,000 series took 56 MB, and the report no longer repeats series
    with a line over 8 KiB.
  - *Edit a copy* leaves out a `value_map_file`, with a comment in its place,
    and says beforehand that a copy with `response.protobuf`'s files is
    refused. Such a copy failed with no word of why.
  - A parameter row left empty is not sent by *Debug*, as it is not by
    *Probe*, and is not in what *Copy as* gives. An empty `ip_family` failed
    the run.
  - *Copy as* works without a target for a collector that can do without one,
    such as `localfile`.
  - *Probe* pressed while a debug run is in progress no longer has its status
    replaced by the run's, nor its *Cancel* disabled.
  - A result is marked stale also when another collector is opened from the
    list, or when an input changed while the run was in progress.
  - A collector opened again after a configuration reload shows its new YAML,
    and *Edit a copy* copies that. It showed the YAML read first until the
    page was loaded again.
  - A static target's scrape is given the target's interval to answer. The
    page gave up after its own timeout plus 5 seconds.
- `kafka`, `nats`, `amqp` and `mongodb` ignored the `tls` block for a target
  without a scheme and said nothing of it. A password or a token could go to
  the server in the clear.
- `whois` read no expiry date from the registries of `.edu`, `.hk`, `.il`,
  `.ir`, `.mo`, `.pt`, `.th`, `.tk`, `.tr` and `.tw`, nor a `.fi` date with a
  one-digit day or month.
- `whois` reported unregistered domains as registered for registries that say
  so in other words, those of `.hk`, `.int`, `.it`, `.nz`, `.top` and `.tw`
  among them.
- `kubernetes` with `kubelet`: four nodes that did not answer kept every other
  node from being asked, and the scrape failed. Slow nodes no longer count
  among the four asked at a time.
- `mqtt` with `persistent_session`: a topic added to the collector was not
  subscribed to while the broker kept the session. A topic removed is now
  unsubscribed from.
- A `file_sd` file that did not change was parsed again at every refresh.
- `jq` and `yq` expressions that compare long lists, as `.a - .b`, `contains`
  and `index` do, stop when the probe's time is spent. They ran on for
  minutes and held a core.
- `reduce` in `jq` and `yq` no longer copies its whole result at every step
  when it adds to an object or a list, as `. + {($x): 1}` and `.[$x] += 1`
  do, nor does `INDEX`. An object of 5,000 keys took more than a second; one
  of 100,000 now takes about a tenth of one.
- `css` selectors with `:nth-child`, `:nth-last-child` and their `of-type`
  forms no longer count all rows for each row. A table of 40,000 rows did not
  finish in 30 seconds and now takes milliseconds.
- Stored results of static targets share their label sets. A target with
  node_exporter's kind of metrics takes about half the memory.
- With `--config.expand-env`, an environment variable with a control
  character in a block value (`|` or `>`) made the whole file unreadable. The
  error now names the variable, never its value, and says to quote it.
- The two tables of "Probe targets routed" on an allocator member's page line
  up, and read as blocks on a phone.
- With `enable_http2`, scrapes no longer keep failing on a connection the
  target dropped without a word: it is pinged, and replaced.
- An `sshfile` or `sshexec` scrape that met a connection the host had reset
  connects again, and one that follows a host gone silent no longer waits on
  the dead connection.
- On Linux, `http`, `grpc`, `sql`, `sshfile`, `sshexec` and `mqtt` give
  up a connection that vanished after 3 seconds instead of at the scrape's
  deadline.
- `unit-suffix` gave wrong advice: `scale: 1000` for kilobytes that are 1024
  bytes, as `df -k` prints; seconds for `kilowatt_hours`, for a window such as
  `errors_last_24_hours` and for `memory_mb_used`, which became
  `memory_mb_used_bytes`; a `scale` for a Python script and for a rule that
  has one; and a duration or a size for `time_zone_offset` and
  `memory_errors_total`.
- `counter-total` suggested `requests_count_total`; it is now `requests_total`.
- `unbounded-label` no longer reports an id that all of a metric's series
  share, such as a device's serial number.
- `name-clash` read chained `rename_labels`, removed labels, an empty
  `transform.labels` value and `labels_from` wrongly, and gave one finding for
  each other collector even where they all produce the name alike.
- The `sshexec`, USGS and Open-Meteo examples export base units, as the lint
  asks.
- An exporter with more targets than files it may open (`ulimit -n`) no longer
  runs out of them. Each target's idle connection held one for 90 seconds, so
  scrapes failed with `too many open files`, and `/health` and the pages could
  stop answering for a minute. The idle connections of collectors with
  the same connection settings now take at most a quarter of the limit.
- The static targets path writes only the format it is asked for. It wrote the
  text format and OpenMetrics both, after every scrape. With 20,000 targets of
  40 series, an answer after new results takes about 1.5 to 2 seconds instead
  of 2.7 to 4.4, and the exporter's peak memory is 1.9 GB instead of 3.2 GB,
  with the fix above.
- The exporter's and the Target Allocator's pages are gzipped for a browser.
  The status page of 20,000 static targets is 1.2 MB on the wire instead of
  22 MB, at every refresh. `--web.gzip-level=0` sends the exporter's as they
  are.
- **Security:** with `request.fastcgi` and a `document_root`, dots in a
  probe's target (`/../../x.php`) no longer name a script outside of the root.
- A Cloud Monitoring answer with a negative or a vast number of histogram
  buckets no longer ends the exporter: the series is left out.
- A panic while a discovery source is asked, or in an item of a chain's
  fan-out, is a failure of that source or scrape, and no longer ends the
  exporter or the Target Allocator.
- Target Allocator instances found at two addresses each, as with a `--peers`
  name that has IPv4 and IPv6 addresses, elect a leader: each is counted,
  shown and asked for its vote once.
- An `amqp` collector with `keep_connection` that asks about a queue that is
  not there no longer uses up the connection's channels, which made it connect
  again.
- A label that `solarman_scan` or `opcua_find_servers` read from a device in no
  UTF-8 no longer spoils the metrics it is on.
- A Target Allocator that led before no longer says it discovered *0 targets*
  under From the leader: it counts those found while it led.
- `xpath` rules and labels follow a newer XPath engine (antchfx/xpath 1.4.1):
  - `last()` counts the nodes of its own step, for each element the step
    starts at, after another condition (`//b/a[@x][last()]`, which gave the
    last one of the whole document alone) and on every axis (`@*[last()]` and
    `ancestor::*[last()]` gave nothing).
  - `string()`, `number()`, `name()` and the other functions that take one
    node of several take the first in the document: `name(ancestor::*)` is the
    outermost element's name, where it was the nearest one's.

## chart 2.12.0

### What changed for you

- Deploys exporter 2.12.0: read its `### What changed for you` before
  upgrading.

## exporter 2.12.0

### What changed for you

- `xpath` rules and labels follow a newer XPath engine (antchfx/xpath 1.4.0),
  which keeps closer to the XPath standard:
  - In `number(//v)`, `//v * 1` and a `sum()`, the text `1_000` and `0x1p-2`
    is not a number. It was read as 1000 and 0.25.
  - In `number(//v)`, `//v * 1` and a `sum()` inside a larger expression,
    `+5` and `Inf` are not numbers either. Select the node itself, or use a
    `sum()` on its own, to have them read.
  - A `sum()` in a predicate, such as `//row[sum(v) > 10]`, is NaN when one of
    its nodes is not a number, so the predicate is false. It left such nodes
    out before.
  - A union such as `//a | //b` gives its nodes in the document's order.
  - A namespace declaration (`xmlns`, `xmlns:x`) in XML is not an attribute:
    `//@*` and `../@xmlns` do not select it.
  - An expression with too many or too few arguments, such as
    `sum(//a, //b)`, is refused at load.
- `redis` gives `.info.modules.module` as a list, with an entry for each
  module loaded. It held the last one alone. An identifier in `INFO` that
  looks like a number with an exponent, such as a `redis_build_id` of
  `1234e56789012345`, is text.
- `gcpmonitoring` with `format: stackdriver_exporter` writes the names
  stackdriver_exporter writes, so some series are renamed:
  - A metric's name has an underscore where letters turn to digits and lower
    case to upper: `stackdriver_k8s_container_...`, of every GKE metric, is
    `stackdriver_k_8_s_container_...`.
  - A label keeps the case Google gives it: `instanceId`, not `instanceid`. A
    label of the series' own named `unit` is `label_unit`, and `unit` is the
    metric's unit.
- A `gcpmonitoring` collector is refused at load for what could never work:
  an `alignment_period` under 60s, which Google refuses; a `metadata_labels`
  entry that no `group_by` names, which Google leaves out of its answer; and
  an entry of `metrics` whose types an entry before it reads already, which
  was passed over without a word.

### New

- The collector editor wraps long lines on every screen, as it did on phones,
  instead of cutting them off at its edge until scrolled sideways.
- The Collectors page has less empty space above its cards: the collector
  opened and its type are on the heading's own row, above its cards.
- The note that says which static targets a collector has, and why *Scrape a
  static target* is unavailable, is directly below that choice.
- *Endpoints* comes before *Documentation* in the sidebar's Help group.
- The status page's *OTLP export* card has a folded *Settings* list: the
  timeout, batch size, compression and the other settings in force, with the
  defaults marked. It is read only and shows no header, credential or
  resource attribute value. The JSON has the same under `otlp.settings`.
- `http_exporter_otlp_points_sent_total` counts the data points the OTLP
  endpoint accepted, as the log records and spans sent are counted. The
  status page shows it in the *Metrics* row, and the Grafana dashboard in a
  *Data points* panel beside the dropped ones.
- The diagram on a Target Allocator follower's status page is whole: it
  draws the exporters too, each with its targets, its share of their weight
  and its last heartbeat to the follower. It left them to the leader's page.
  The rest of the follower's page, its `/metrics` and `/v1/status` stay as
  they were.

### Fixed

- `gcpmonitoring` keeps the series of a read that Cloud Monitoring says is
  incomplete, and reads its other pages. It dropped the pages to come, and
  with one type failed the scrape. A read with regions that did not answer
  (`unreachable`) is among the `errors`; nothing said so before.
- A `gcpmonitoring` scrape that cannot get a token fails at once. It asked
  for one again for each prefix and type.
- `gcpmonitoring` takes a `type` or `prefix` with a colon, as Managed Service
  for Prometheus names the types of recording rules
  (`prometheus.googleapis.com/job:up:sum/gauge`).
- When Google refuses a token to several requests at once, one new token is
  asked for, not one for each: `gcpmonitoring`, the `gcp` secret store and
  the `gcp_projects` source.
- A `sum()` inside a larger `xpath` expression, such as
  `sum(//v) div count(//v)`, takes numbers with blanks around them. The rule
  had no value over them.
- `count(//div//td) * 2`, and a `count()` or `sum()` in a predicate, count a
  node in nested markup once, not once for each `div` around it.
- A refresh token that an endpoint rotates (Microsoft, Okta, Auth0) is sent
  once. Collectors, an `http` and a mail one too, `scopes` or static targets
  sharing one `refresh_token_file` sent it side by side, in an `oauth2` login as
  in the mail types' `xoauth2`, and an endpoint that watches for reuse revoked
  it. The rotated token is now shared, and a reload that changes the login
  keeps it.
- A login endpoint that hangs no longer fails probes whose kept token is still
  valid. After 2 seconds they are sent with it, and the login goes on.
- A `jwt` login with `lifetime: 1h` is accepted by Google. Its JWT lasted 30
  seconds more than the hour allowed.
- A token that a login's answer gives as `Bearer ...`, as a `token_header` of
  `Authorization` often does, is no longer sent as `Bearer Bearer ...`.
- An `oauth1` step of a `steps` login is signed correctly when one parameter's
  name begins with another's, such as `ticket` and `ticket2`, and when the
  request has a `Host` override.
- A mail type's `xoauth2` token is kept when the endpoint writes `expires_in`
  as text. The endpoint was asked at every scrape.
- The answer of a refused login, as the log shows it, masks a secret written
  with HTML's or a URL's escapes, and one that holds another secret.
- `kafka` with `lag_timestamps` reads every partition's message. Kafka
  answered one partition of each broker, and the others silently kept the
  estimate.
- `kafka` with `offset_commits` catches up with a backlog. One larger than
  the response limit, on a cluster of three brokers or more, failed every
  scrape from then on.
- `kafka` no longer says that a share group or a Kafka Streams group of
  Kafka 4 is a `classic` group, `Dead`, with no members. Its `state` and
  `members` are `null`.
- An `AWS_MSK_IAM` login finds the region in the name of a broker in China
  (`.amazonaws.com.cn`).
- An `ftp`, `smtp`, `imap` or `pop3` server that never answers the goodbye
  (`QUIT`, `LOGOUT`) no longer holds a finished scrape until its timeout. It
  is given a second.
- `ftp` takes a login by client certificate (reply 232), and a reply of
  several lines that ends with its code alone. It waited for more of the
  latter until the timeout.
- `icmp` counts an echo that a firewall or a router refuses, such as with
  ICMPv6's "administratively prohibited", as lost. It failed the scrape.
- `icmp` never gives a negative round trip, which a very near host's could be,
  and fails a scrape that ended before it sent an echo. It said no echo was
  lost.
- `snmp` ends a walk where a v2c or v3 agent answers `noSuchName`,
  `noSuchObject` or `noSuchInstance` in place of the end. It failed the
  scrape.
- An `ldap`, `redis`, `s3file`, `localfile`, `grpc`, `sshfile` or `sshexec`
  target may have its scheme in capitals, as in `LDAPS://`, like the other
  types' targets.
- `s3file` reads from Google Cloud Storage. Each request signed a header that
  Google rewrites, and was answered `SignatureDoesNotMatch`.
- `s3file` with `files` reads each object of a MinIO, Ceph or R2 bucket once.
  It took each for changed since the listing, as their listings give
  fractions of a second, and read it again.
- `s3file` with `checksums: required` refuses an object uploaded in parts
  whose store does not say so, as its checksum is not checked. It takes one
  with a SHA-512, MD5 or xxHash checksum.
- `ntp` with several servers or `samples` answers in time when one of them
  does not. The scrape failed at its deadline.
- `ntp` with `samples` sends them all to one address of the server's name. A
  pool's name gave another server for each, whose spread was taken for
  jitter. A Kiss-o'-Death after a good reply fails the scrape, as documented,
  and `samples` counts the requests sent.
- `sql` columns read as the database writes them:
  - A 32-bit float (`real`, MySQL's `FLOAT`, ClickHouse's `Float32`) of 0.1 is
    `0.1`. It was `0.10000000149011612`.
  - A MySQL `BIT` is its number. It was raw bytes, which failed the rule.
  - A MySQL zero date, `0000-00-00`, has no value, as `NULL` has none. It was
    a time in the year 1.
  - A SQL Server `UNIQUEIDENTIFIER` is its text. It failed the scrape.
  - ClickHouse's integers of 128 and 256 bits, `LowCardinality(Nullable(...))`
    and `Dynamic` columns are read. They failed the scrape.
  - A ClickHouse `Array(UInt8)`, and a `String` that is no UTF-8, fail the
    scrape and name the column. They were garbled text.
- A `mysql` statement that ends its transaction, such as `DROP TABLE` or
  `CREATE TABLE` on MariaDB or a stored procedure with a `COMMIT`, is refused.
  It wrote to the database although statements run read-only.
- YAML keys of more than 64 bits, such as 20-digit identifiers, keep every
  digit. They were rounded, and two close ones failed the scrape as one key
  written twice.
- `text/x-yaml` and content types ending in `+yaml` select the `yaml` decoder.
- `contains(@x, 5)`, `starts-with(@x, 5)` and `substring(@x, '2')` convert
  their arguments as XPath says. They failed the rule.
- On a wide screen the labels of the Target Allocator's "This instance" table
  fill their column again, with no gap in the shading before the values.
- The Playground's explanation in the list of collectors lines up with the
  other rows when the collectors come from the Target Allocator.
- A slow CSS selector is stopped when the probe's time is up. One that counts
  or looks back over the rows, such as `tr:nth-child(2n)`, took 20 seconds or
  more over a table of 40,000 rows, long after Prometheus had given up.
- A CSS selector matches elements alone. `:contains('5')` on its own, or after
  another selector, matched the text in an element too, and a rule then failed
  because one element was two matches.
- The `ini` decoder reads a file whose lines end with a carriage return alone.
  The whole file was one line to it.

## chart 2.11.0

### What changed for you

- Deploys exporter 2.11.0: read its `### What changed for you` before
  upgrading.

## exporter 2.11.0

### What changed for you

- A secret of an `aws` secret store is read by its stage with `?stage=`, such
  as `secret://aws/prod/db?stage=AWSPREVIOUS#password`. `?version=` takes a
  version id alone, and a stage in it is refused at load.
- `response.namespaces` is checked at load: an empty prefix, a prefix no
  expression can write (`a:b`, `1a`) and a URI with blanks around it are
  refused. They loaded before, and never matched anything.

### New

- The sortable tables' headings are quiet buttons with drawn chevrons, in the
  look of the pages' dropdowns, and are easier to tap on a phone. The arrow
  characters they had show as emoji on some phones.
- The Target Allocator takes less CPU and memory with many targets. A change
  writes only the targets it changes and makes only the bundles whose share
  changed, and an allocator with nothing to do no longer writes its whole
  snapshot at every check.
- A follower takes a change of the leader's discovered targets at once,
  instead of at its next check. The `pue_allocator_snapshot_age_seconds` of a
  follower that is up to date therefore reaches about 12 seconds with the
  default timings, where it stayed near 2.
- An exporter with many static targets takes less CPU. It looked at every
  target each time one came due; with 20,000 targets scraped every minute that
  took most of a core.
- An exporter puts a new bundle from the Target Allocator in force in about
  half the time, and a Target Allocator with many discovered targets starts
  with about half the CPU. Large configuration, collector and static target
  files load faster too.

### Fixed

- A Target Allocator instance answers its peers' checks and `/ready` while it
  puts a change in force. With 100,000 targets the checks failed meanwhile,
  and the leader changed for a few seconds.
- The *Timeline* of a debug run says why a request has no `dns`, `connect` or
  `tls`: it reused an open connection, its target is an IP address, or it is
  plain HTTP. It said "not timed", which read as a missing measurement.
- A staging label of 32 characters or more was sent to AWS Secrets Manager as
  a version id, so the secret was not found.
- A slow XPath expression is stopped when the probe's time is up. It ran to
  its end, which over a large document could take minutes after Prometheus
  had given up, and held one of the `max_concurrent_probes`.
- An `xpath` rule takes each node once in nested markup. For `//div//td`, a
  cell inside two nested `div`s made the same series twice, which failed the
  scrape. `count(//div//td)` and `sum(//div//td)` no longer count it twice
  either, in a rule or a label.
- An `xpath` rule or label that selects a comment, such as `//comment()`,
  reads what the comment says. It was a missing value.
- Labels of a rule that selects attributes read the right one of two that
  have the same name and value but different prefixes, as in
  `a:id="1" b:id="1"`. Both read the first, and the scrape could fail with a
  duplicate series.
- A login that reads its token from a cookie (`token_cookie`, or a step's
  `cookie`) no longer takes the value of a cookie that the same answer
  deletes afterwards.
- The OAuth 2.0 tokens of `request.xoauth2` (`smtp`, `imap` and `pop3`) are
  dropped when a reload removes the collector or changes the block, and at
  most 1,000 are kept. They stayed in memory until a restart.
- The OTLP tab of a run's result is shorter, above all on a phone: its
  explanations are behind the ⓘ beside each heading, and only notes about
  this run stay in sight.
- The Collectors page says how a configured collector's YAML is shown, and
  what *Edit a copy* does, behind the ⓘ beside *Collector*, and how probe
  parameters are filled in behind the one beside *Probe parameters*. The
  line that names the shown configuration is right above the editor.
- Every other long explanation on the exporter's and the Target Allocator's
  pages is behind an ⓘ too, such as those of *Recent probes*, *Timeline* and
  the allocator's target filter, and so is the status page's line on
  `?format=json`.
- An ⓘ opens on hover with a mouse, and stays open after a click.
- An ⓘ popover near the bottom of the window opens above its button, and one
  taller than the window scrolls, instead of being cut off.
- The OTLP tab shows a histogram as a bar for each bucket, with its range,
  count and share, in place of one line that ran past the table's edge and
  labelled each bucket's own count `≤`, as if it included the buckets below.
  A summary's quantiles are a small table. In the run's JSON answer, both
  moved from the point's `value` to its new `distribution`.
- The Collectors page opens a collector at once. It waited up to 150 ms for
  the collector's YAML and then faded the whole page out and in, which on a
  phone read as a lag and a redraw. The YAML and the static targets now come
  in beside the form without moving it.

## chart 2.10.0

### What changed for you

- Deploys exporter 2.10.0: read its `### What changed for you` before
  upgrading.
- `server.debug` adds its tools to the Collectors page, `/collectors`: the
  exporter has no `/debug` page any more.

### Fixed

- The values schema refuses every path the exporter does for
  `selfMetrics.path` and the static targets' path, such as `/endpoints` and
  `/debug/otlp`.

## exporter 2.10.0

### What changed for you

- The debug page is now part of the Collectors page. `/debug` is gone
  (`404`), and *Debug* left the top bar: a bookmark of
  `/debug?collector=<name>` becomes `/collectors?collector=<name>`, one of
  `/debug?static_target=<name>` `/collectors?static_target=<name>`, and the
  playground is `/collectors?playground=1`. `--web.debug` and
  `--web.debug.dangerous` keep their meaning, and with the flag off the
  page still probes. `/debug/otlp` stays where it was.
- The Collectors page opens on a list of the collectors instead of a card
  with a form for each; choosing one opens its form. `/collectors#collector-<name>`
  still leads to the collector, in the list.
- A link of another site to `/collectors?target=<target>` is refused, as
  one to the debug page was.
- The Target Allocator no longer answers `/healthz`: probe `/health`, as the
  chart does.
- `details.deprecations` left the `--dry-run` report: no spelling is
  deprecated, and a key that goes is removed at once.

### New

- The Collectors page lists every collector with its type and transform and
  a filter box. The collector chosen has an address of its own to bookmark,
  `/collectors?collector=<name>`; on a wide screen the list stays beside it,
  on a phone it gives way to the collector. *← All collectors* leads back,
  and the page changes between the two in one short motion, or at once with
  the system's *reduce motion* setting.
- The top bar of the exporter's and the Target Allocator's pages spans the
  whole width, with the side menu below it, so it no longer moves when the
  side menu is folded. On a phone the side menu opens below the bar, too, and
  ☰ closes it again.
- At `--web.debug=full` *Probe* and *Debug* sit side by side on one form,
  with the same target and parameters.
- A debug run takes a target credential for a collector with
  `forward_authorization`, as a probe does; the report shows it as
  `<redacted>`.
- The Collectors page asks for request parameters as rows: one for each
  parameter of the collector's configuration, its name filled in and its
  default greyed in its value, with *+ Add parameter* for the others the
  collector takes.
- The status page's *OTLP export* card is about a quarter as long: a row for
  each of metrics, logs and traces instead of a table for each, with a *Last
  error* column, the address they share written once and trace sampling
  folded away. On a phone each signal is a short block, and the card moves
  smoothly between the two as the window is resized. The JSON is unchanged.

### Fixed

- The pages no longer draw a card's long explanation for a moment before it
  moves behind its ⓘ, which pushed the page down and up again as it opened.
- A long text that scrolls, such as a run's *Response*, can be scrolled with
  the keyboard.
- The Collectors page showed a collector whose request is written on one
  line, as `{type: http, path: /metrics}`, as YAML that does not parse when
  it took a key from its file's `defaults`, and *Edit a copy* copied it so.
- `decoder.type: protobuf` failed on a `google.protobuf.Any` whose message is
  in the files the collector names; it reads it, as a `grpc` answer does.
- `decoder.type: influx` dropped the backslash of `\=` in a measurement, where
  line protocol escapes only a comma and a blank.
- A Target Allocator follower that led for a moment before it followed said
  on its status page that it held 0 of its discovery sources, though it held
  what the leader does.
- In allocator mode the static targets status page and
  `http_exporter_allocator_last_sync_timestamp_seconds` were up to 30s behind
  while nothing changed: a heartbeat answered with the bundle in force now
  counts as heard from too.
- A table row under the pointer is shaded whole on the exporter's and the
  Target Allocator's pages: a row with a name at its start, such as the Status
  page's Last error, left the name unshaded.
- A metric a Python script appends to `metrics` itself is read as `metric(...)`
  reads one, where some of it was not: a float label had Python's spelling
  (`1.0`, `1e+16`), a timestamp in seconds was exported as one of January 1970,
  and a value of `"0x1p-2"` was a number and one of `"1e400"` was none.
- A `prometheus` pre-script that left a histogram's `buckets` or a summary's
  `quantiles` as anything but a list, such as a dict of bounds, exported the
  series without them; it fails, saying what they are to be.
- `decoder.type: graphite` read the tags of a carbon line whose path holds a
  quote or a bracket, as `disk.o'neil;dc=a`, as part of its path, gave a
  `null` tag of the render API the value `<nil>`, and passed over what follows
  the list of series; that now fails the scrape.
- `decoder.type: binary` read a run of bytes that are not UTF-8 as one U+FFFD
  instead of one for each.
- `kubernetes.port` of a discovery source refused a Service's port name longer
  than 15 characters; Kubernetes allows 63.
- A `file_sd` file of several YAML documents lost the targets of all but the
  first, and JSON target groups followed by a stray bracket were taken. Both
  are refused now, naming the reason.
- The `pod` role of discovery rules did not see the ports of native sidecars
  (init containers with `restartPolicy: Always`).
- The exporter logs that a discovery source or an observer answers again, as
  the Target Allocator does.
- A login with `token_cookie` logged in at every scrape when the server first
  deleted an older cookie of the same name, as PHP does, or set a `Max-Age` of
  centuries.
- Mail logins (`smtp`, `imap`, `pop3`) with `xoauth2` kept sending the file's
  refresh token after the endpoint had replaced it, and asked for one token
  per scrape at once, which an endpoint that rotates refresh tokens refuses.
- An error of a refused `oauth2` login could show the client secret or the
  refresh token in the log when the endpoint repeated it in its answer.
- `request.aws_sigv4` works with S3 and OpenSearch Serverless: it sends the
  `X-Amz-Content-Sha256` they require, and signs S3's paths as they are sent.
- `request.signature` signs `{{path}}` as `/`, as it is sent, for a URL
  without a path.
- A `vault` secret store kept using the certificates it started with after its
  `tls` files were renewed.
- `?version=` of an `aws` secret store takes a staging label of your own, not
  only those that start with `AWS`.
- The Target Allocator takes `bearer` in any letter case in `Authorization`.
- `--web.self-metrics-path` and `--web.static-targets-path` took `/endpoints`,
  whose page then hid the metrics, and `/debug/otlp`. Both are refused now.
- The *Chain step duration* panel of the exporter dashboard has a description.

## chart 2.9.1

### What changed for you

- Deploys exporter 2.9.1: read its `### What changed for you` before
  upgrading.
- The allocator's grace period grows by a check timeout when it is above
  Kubernetes' 30 seconds, as an allocator instance among peers now keeps
  serving a check timeout longer when it stops; a set
  `allocator.terminationGracePeriodSeconds` must cover it.

## exporter 2.9.1

### What changed for you

- An allocator instance among peers keeps serving for a check interval
  plus two check timeouts when it stops, 4s by default instead of 3s, so
  its peers' lookups of `--peers` are covered too.
- The *Documentation* button left the top bar of the exporter's and the
  Target Allocator's pages: it is under *Help* in the side menu, on every
  screen, with the new *Endpoints* page. The exporter's landing page no
  longer lists the endpoints; `/endpoints` does.
- In allocator mode, the static targets status page's note on which
  targets it shows is behind the *Static targets* ⓘ.

### New

- In allocator mode the debug page names the static targets of the
  collector chosen that other exporters scrape, each exporter linked to its
  own debug page with the target chosen, instead of saying that no static
  target uses the collector. The Target Allocator answers it at
  `GET /v1/owners?collector=<name>`.
- A dropdown of more than 8 options, such as the debug page's *Collector to
  run*, opens with a filter box.
- `/endpoints` on the exporter and the Target Allocator says what each
  endpoint does.

### Fixed

- A Target Allocator follower could keep a drain that ended sooner than
  the leader's: when a target returned to the member draining it and moved
  away again between two snapshot fetches, the snapshot's digest stayed
  the same and the follower was answered `304`. Each drain now carries an
  incarnation that is part of the digest, so the follower takes the new
  deadline.
- The Target Allocator looks the names of `--peers` up at once, all
  within one check timeout, so slow or failing names no longer make a
  round of checks, and a failover, much longer than the check interval.

## chart 2.9.0

### What changed for you

- Deploys exporter 2.9.0: read its `### What changed for you` before
  upgrading.
- `allocator.leaderOnly` is gone, and the values schema refuses it: a
  Target Allocator follower always serves only its own metrics. Remove it
  from your values.
- `server.statusRefresh` takes `off` or `30s` to `24h`; a shorter value
  fails rendering, so raise it to `30s` or more.
- The chart needs Helm 3.22 or later, Helm 4 included.

### New

- CI checks that Helm 3.22, the oldest supported, renders the same
  manifests as Helm 4. The chart's description, which Artifact Hub shows,
  names the kinds of source rather than an out-of-date list of them.

## exporter 2.9.0

### What changed for you

- A Target Allocator follower now always serves only its own metrics: the
  reloads of its input files, the peers' families, and its `runtime` and
  `otlp` groups. The members, the allocation and the discovery sources are
  in the leader's `/metrics` (and its OTLP export) alone, whatever
  `--self-metrics.config-file` switches on, so a `sum` over the instances
  counts each once. `pue-allocator --peers.leader-only`, which asked for
  this, is gone and refused as an unknown flag, and so is the chart's
  `allocator.leaderOnly`: remove them from your command line or values.
  `/v1/status` no longer has `peers.leader_only`.
- An exporter in allocator mode no longer publishes the `discovery`
  self-metrics integration, even when `web.self_metrics.groups` switches it
  on: the Target Allocator asks the discovery sources and publishes what
  they found.
- The status pages' auto-refresh is never shorter than 30s: the choices are
  Off, 30s, 1m, 5m, 15m, 30m and 1h, and a shorter `?refresh=`, such as a
  bookmark's `?refresh=5s`, refreshes every 30s. `--web.status-refresh` and
  the chart's `server.statusRefresh` take `off` or `30s` to `24h`: a shorter
  value is refused, so raise it to `30s` or more. A Target Allocator page
  asks for its instance's role no more often than every 5s.
- The exporter's overview is shorter: its tiles link to the collectors, the
  static targets, the discovered targets and the Target Allocator's view of
  the member, a failing discovery source is a banner, and *What the
  endpoints do* is folded. The Target Allocator's *Members*, *Targets* and
  OTLP lines are one-line summaries.

### New

- A Target Allocator follower's status page is short: it leaves the
  members, the targets and the discovery sources to the leader's, and has a
  card of its own, *From the leader*: the leader, the snapshot and its
  fetches, the targets it holds of the discovery sources, and the exporters
  it hears from. `/v1/status` gives the same as `follower`. Its
  *Self-metrics* card leaves out the groups it does not publish and says
  why.
- Every page of a Target Allocator with peers notices a change of role
  within a round of the peers' checks (5s to 15s), with auto-refresh on or
  off, and loads itself again: a follower that comes to lead shows the
  whole page, and its `/metrics` the whole, at once.
- On a phone the Target Allocator's diagram is first drawn fitted, whole
  in its window, below 50% if it must be; zoom in from there. The window
  keeps its first height, so zooming changes the drawing, not the window.
- The exporter's *Self-metrics* card leaves out the `allocator`
  integration when the exporter runs on its own, as it leaves out
  `discovery` in allocator mode.
- Every release's image is scanned with Grype for known vulnerabilities in
  all it holds, its Debian and Python packages too, before it is published:
  a critical vulnerability with a fix available stops the release. The
  published image is scanned again every Monday, and high findings are
  reported for review ([Vulnerability scanning of the image](docs/RELEASING.md#vulnerability-scanning-of-the-image)).

### Fixed

- The debug page's result tabs (**Table**, **Text**, **OTLP**) move with
  ← → Home and End, as the WAI-ARIA tabs pattern has them, and only the tab
  shown is a Tab stop.
- An axe-core audit of every page found three problems, now fixed: links in
  running text are underlined, where the dark theme told them by color
  alone; a cut long value's screen reader name now starts with its visible
  text; and
  a box that scrolls sideways on a phone can be scrolled from the keyboard.
  The debug editor's fold buttons are 24 px square, its lines 24 px high.
  The audit is recorded in docs/ACCESSIBILITY.md.
- The *Self-metrics* card of a Target Allocator instance that does not
  lead, and of an exporter in allocator mode, no longer lists the
  `discovery` group: neither asks the discovery sources itself.
- A Target Allocator follower's *Peers* card read "0 failed in all, and 0
  checks"; it now says how many checks of the peers failed. An instance's
  address there is no longer broken inside its port on a phone.
- The exporter and the Target Allocator took a request whose `Origin` named
  their host on another port, such as `http://pue.example:8081` for
  `Host: pue.example`, as one of their own pages' when the `Host` or the
  `X-Forwarded-Host` gave no port. A `Host` without a port is now the port of
  the `Origin`'s scheme, 80 or 443, and another port is refused as another
  site's.

## chart 2.8.0

### What changed for you

- Deploys exporter 2.8.0: read its `### What changed for you` before
  upgrading.

### New

- `server.allowedHosts` sets the exporter's `--web.allowed-hosts`, with
  `ingress.hosts`' names added when `ingress.enabled`.
- `allocator.selfMetrics` renders the Target Allocator's
  `--self-metrics.config-file`: which groups of its `/metrics` are
  published, and an OTLP export of them.

## exporter 2.8.0

### What changed for you

- An exporter without Basic Auth, and a Target Allocator without a token,
  now answer `403` to a request whose `Host` is a public DNS name, such as
  `pue.example.com`, to stop DNS rebinding. IP addresses, `localhost`, names
  of one label and names under `svc`, `cluster.local`, `internal` and the
  other private suffixes still work, so Prometheus, the exporters and
  `kubectl port-forward` are not affected. If you open an exporter without
  Basic Auth by such a name, list it with the new `--web.allowed-hosts`
  (also on the allocator), or turn on Basic Auth.

### New

- The Overview page has a *Self-metrics* card: which groups of the
  exporter's own metrics are published, each on or off and whether
  `web.self_metrics.groups` sets it or it is at its default, the request
  types switched off, and whether the OTLP export sends them too. It only
  shows the configuration in force.
- The Target Allocator's *This instance* tile says, beside *Ready*, whether
  the instance is the *Leader* or a *Follower* (*Choosing* before its first
  round of checks); an instance without `--peers` leads. Its second line
  gives the live instances.
- On the Target Allocator's diagram, each peer's box says *Target
  Allocator* above its role and address, as this instance's does.
- The Target Allocator publishes the `go_` and `process_` series, and its
  metrics come in groups, as the exporter's do: `core`, always, and
  `allocation`, `discovery`, `peers`, `runtime` and `otlp`, which the new
  `--self-metrics.config-file` switches on or off. The same file's `otlp`
  block, the exporter's for metrics alone, sends every series of
  `/metrics` over OTLP, each instance under its own `service.instance.id`.
  Its status page has a read-only *Self-metrics* card, `/v1/status` a
  `self_metrics` object, and `--self-metrics-file-schema` prints the file's
  schema, `configs/allocator-self-metrics.schema.json`. The chart renders
  the file from the new `allocator.selfMetrics`, and the allocator's
  dashboard has *Resources* and *OTLP export* rows.
- `--web.allowed-hosts`, on the exporter and the Target Allocator: the names,
  besides those that cannot be rebound, by which a browser may reach them
  while they ask for no credential. The chart sets it from the new
  `server.allowedHosts`, with `ingress.hosts`' names added when
  `ingress.enabled`.
- The Target Allocator's diagram has its zoom just below it, and the
  button that set it back is now *Fit*: it zooms the diagram to fit the
  window, at most to 100%. The zoom hint is not shown on phones, and the
  band above the boxes is smaller.

### Fixed

- A Target Allocator follower showed each discovery source it takes from
  the leader as refreshed only when the leader's snapshot last changed, and
  as never succeeding. It now dates the source by its last fetch of the
  snapshot, also one answered `304` because nothing changed, and gives it
  a last success.
- The refusal of requests that pages of other sites make depended on
  `Sec-Fetch-Site`, which browsers send only over `https` and to
  `localhost`. Over plain HTTP, at a pod's address or an intranet name, a
  page of another site could post a form to `/-/reload` or a heartbeat to an
  allocator. Without that header, a request whose `Origin` is not the
  exporter's or the allocator's own is now refused the same way.
- Without Basic Auth, a page of another site could reach an exporter on the
  visitor's machine or network through DNS rebinding, run probes and read
  their answers, open the debug page and, with `--web.debug.dangerous`, run
  code on that machine. Such requests are now refused by their `Host`.
- The exporter's pages send `X-Content-Type-Options: nosniff`, and both the
  exporter's and the allocator's pages send `Referrer-Policy: no-referrer`,
  so a link to the documentation does not tell another site their address.
- At `--web.debug=full`, **Debug** on the collectors page of a collector
  that names its own target, such as a `kubernetes` one, opened the debug
  page waiting for a pasted response, and **Run** failed on the empty one.
  It now fetches the collector's own target.

## chart 2.7.1

### What changed for you

- Deploys exporter 2.7.1: read its `### What changed for you` before
  upgrading.

## exporter 2.7.1

### What changed for you

- Nothing; you can upgrade without changes.

### Fixed

- A static target that moves to another exporter replica stays with its old
  owner until the new owner reports having it in force, then one more
  interval, at most 5 minutes past its interval. Before, the old owner gave
  it up one interval after the move even when the new owner could not fetch
  its bundle yet, over a bad connection or during a backoff, leaving the
  target unscraped meanwhile.
- The Target Allocator gzips bundles, service discovery answers and the peers'
  snapshots for clients that accept gzip, as the exporter, Prometheus and the
  other instances do, so a changed bundle or snapshot sends a fifth or less
  of the bytes.
- A follower whose fetch of the leader's snapshot fails now waits longer
  before each next try (2s, 4s, 8s and so on up to 30s, with the default
  check interval) instead of fetching, and being sent, a snapshot it cannot
  take every check interval.
- An exporter whose bundle requests fail waits a random time from half to all
  of its backoff, so replicas that lost the allocator together do not all
  retry at the same moment.
- A Python script with `transform.state: true` that never reads `params`
  now keeps a state for each set of probe parameters, as documented: two
  static targets of one address with different `param_` values no longer
  share, and overwrite, one state.
- The Target Allocator's diagram names its own node "Target Allocator", as
  the rest of the pages do.
- The debug page's run hint reads "Ctrl+Enter runs" with its space again.
- The Target Allocator's diagram zoom control is borderless, like the rest of
  the page's toolbars, and its hint says pinching works too.

## chart 2.7.0

### What changed for you

- Deploys exporter 2.7.0: read its `### What changed for you` before
  upgrading.

## exporter 2.7.0

### What changed for you

- The web pages fit a phone better: the top bar keeps the ☰ button, the name and the theme button on one line with a smaller logo, the side menu's drawer reaches the bottom of the screen, the debug page's editors wrap their lines and have no resize grip, and keyboard hints are hidden.
- The Collectors page no longer says that debugging is on, and where the collectors come from the Target Allocator is behind the heading's ⓘ. The Target Allocator's page has no "Status" link in its top bar.

### New

- The web pages have ⓘ help popovers, and a page to test the OTLP endpoint,
  linked from the side menu while OTLP export is enabled. The side menu
  folds on a wide screen too, and keyboard hints name ⌘ on a Mac and Ctrl
  elsewhere.
- The Overview's Configuration card has tabs for what the last reload
  changed and what is in force, with a pill for each change.
- The Target Allocator's page shows its diagram first, which the mouse wheel
  zooms, its own version among this instance's facts, and the static targets
  and probe jobs spreads as two tabs of one card.
- A [live demo](https://pue.interesting.services) of the web pages: a recording of one Target Allocator and two exporters with synthetic data ([demo](docs/DEMO.md)).

## chart 2.6.1

### What changed for you

- Deploys exporter 2.6.1: read its `### What changed for you` before
  upgrading.

## exporter 2.6.1

### What changed for you

- Nothing; you can upgrade without changes.

### Fixed

- The web pages line up on phones and tablets: a dropdown is as tall as the
  fields and buttons beside it on a touch screen, the debug page's response
  modes no longer drop a mode onto a second row, a summary tile's note wraps
  instead of being cut off, five summary tiles fit one row on a tablet, the
  allocator's member page no longer draws stray lines under a phone's last
  target, and a long name in the Overview's table of what a reload changed
  no longer pushes past the card. The side menu fits a phone's visible
  height, and the Overview gives the last reload's time in the browser's
  time, as the other pages do.

## chart 2.6.0

### What changed for you

- Deploys exporter 2.6.0: read its `### What changed for you` before
  upgrading.

## exporter 2.6.0

### What changed for you

- A Python transform no longer sees the exporter's environment: `os.environ`
  keeps only `PATH`, `LD_LIBRARY_PATH`, `TZ`, `LANG`, `LANGUAGE`, the `LC_`
  variables and `MALLOC_ARENA_MAX`. A script that read a variable directly
  must get the value from the collector instead, for example as a `${VAR}`
  reference expanded into the script with `--config.expand-env`.
- The web pages of the exporter and the Target Allocator have a new design:
  a top bar with the logo, a chip for each page and a theme button in place
  of the theme dropdown; a side menu with the endpoints, a drawer on a phone; cards, summary tiles, status pills
  and banners. The landing page is now called *Overview*. Nothing a client
  reads changes.

### New

- The web pages have a skip link to the content, a ⌘K or Ctrl+K command
  palette of the pages, the views and the endpoints, dropdowns and tooltips
  of their own in the pages' style, and larger controls on a touch screen. See [Accessibility and keyboard](docs/ACCESSIBILITY.md).
- On a member of a Target Allocator, the Overview and `/collectors` say that
  the configuration comes from the allocator, with its address, the bundle
  in force and a link to the member's view there.
- [Security](docs/SECURITY.md) and [Accessibility and keyboard](docs/ACCESSIBILITY.md)
  pages: what protects the endpoints, the credentials and the machine, and
  how the web pages work with the keyboard, screen readers and both themes.

### Fixed

- An exporter in allocator mode that started with the bundle in its cache
  directory reported no bundle in force: `http_exporter_allocator_generation_info`
  was missing until the allocator sent a new bundle.

## chart 2.5.2

### What changed for you

- Deploys exporter 2.5.2: read its `### What changed for you` before
  upgrading.

### New

- The chart's `icon` is the project's logo, which Artifact Hub shows beside
  the chart.
- Artifact Hub shows each chart version's changelog: the chart's release
  writes the version's section of this file into the
  `artifacthub.io/changes` annotation.

## exporter 2.5.2

### What changed for you

- Nothing; you can upgrade without changes.

### New

- Grafana dashboards of the self-metrics, in `dashboards/`: one of the
  exporter, a row per group of `web.self_metrics.groups` to collapse when
  the group is off, one per request type with families of its own, and one
  of the target allocator. Each takes its data source, jobs and instances
  from variables, so it shows one instance or many
  ([Grafana dashboards](dashboards/README.md)).

## chart 2.5.1

### What changed for you

- Deploys exporter 2.5.1: read its `### What changed for you` before
  upgrading.

### New

- The chart's `allocator.sameVersion`, `false` by default, renders
  `--members.same-version`.

## exporter 2.5.1

### What changed for you

- Some targets that reached the wrong host, or one the target lists could
  not judge, are refused, a static target's when the file loads: a
  host ending in two or more dots, such as `metadata.google.internal..`, a
  bracket alone as the host, and an `sshfile`, `sshexec` or `grpc` port not
  written as a plain number, such as `022` or `+22` (see Fixed).
- A configuration whose collectors could never scrape is now refused when it
  loads, at startup and on a reload, where it loaded before and then failed
  every scrape: a file collector whose file's extension picks a decoder its
  transform cannot read, a `jmx` or `gcpmonitoring` collector answering
  Prometheus text to a transform that cannot read it, and `method: HEAD`
  with `decoder.type: json` or `xml` (see Fixed). `--dry-run` names each.
- Some keys the exporter took as left out, or as nothing, are now refused
  when the configuration loads: `request.success_exit_codes: []` of an
  `sshexec` collector, which ran with `[0]`, `request.ports: []` of a `tcp`
  collector, and a `request.username` of blanks alone, which some types
  sent as the account's name. A target written in brackets that are not an
  IPv6 address's, such as `[a` or `[example.com]`, is refused too (see
  Fixed).
- An exporter in allocator mode whose `--allocator.advertise` is not a host
  name or an IP address with a port from 1 to 65535, such as
  `http://exporter-0:8080`, now stops at startup, and the allocator refuses
  such an address in a heartbeat or a `--peers` entry (see Fixed).

### New

- An exported trace of a chained `http` collector has a `chain.step` span
  for each step, under the fetch, holding the spans of the step's requests,
  with `pue.chain.step`, a fan-out's `pue.chain.items`, and the trip's
  failure when it failed on the step
  ([Chained requests](docs/REQUESTS-PAGINATION.md#errors-self-metrics-and-the-debug-report)).
- A restarted target allocator with discovery sources waits, before it
  forms its first member list, for each source's first answer or failure,
  asked itself or taken from the leader's snapshot, for no longer than the
  longest of their `timeout`s (with `--peers`, plus the time to find the
  leader and fetch its snapshot). It used to serve at once without the
  sources' targets, so a restart of a lone allocator took every discovered
  target from the replicas and the probe jobs until each source answered
  ([Members and allocation](docs/ALLOCATOR.md#members-and-allocation)).
- `pue-allocator --members.same-version`, off by default, keeps every
  exporter whose version is not the allocator's out of the member list:
  it stays listed, its version and `kept out: other version` shown on the
  allocator's page and in its diagram, but gets no targets and no probes.
  The allocator logs it and counts it in
  `pue_allocator_members_other_version`, and the exporter logs it, says it
  on its static target status page and in
  `http_exporter_allocator_required_version{version}`. The exporters'
  heartbeats say their version, and the allocator's page shows each
  member's ([Exporters of another version](docs/ALLOCATOR.md#exporters-of-another-version)).

### Fixed

- What a secret store's refusal said, which a scrape's failure quotes, kept
  its control characters, such as an escape sequence, and its bytes that are
  not UTF-8, into a probe's answer and the status page. They are written as
  `?`, as a broker's text is.

- An OTLP endpoint that refused the metrics export, such as with `401` or a
  redirect, or answered it with a `partialSuccess`, was warned of at every
  export, every `otlp.interval`, while a refused log or trace export, and a
  metrics export that failed, are warned of once and then every five
  minutes. It is now a repeated failure as they are, and the export that
  gets through again is logged as recovered
  ([Delivery](docs/OTLP.md#delivery)).

- `--allocator.advertise` took `http://exporter-0:8080`, a host with a space,
  a slash or an `@`, and a port of `0`, past `65535` or by name, though the
  allocator then refused its every heartbeat over a port and handed
  Prometheus an address it cannot probe for the rest. The exporter now stops
  at startup on such an address, and the allocator refuses a heartbeat and
  a `--peers` entry whose host is no host name or IP address
  ([Heartbeats](docs/ALLOCATOR.md#heartbeats)).

- A debug report, of `/probe?debug=true` and `/static-targets?debug=<name>`,
  wrote a target's text as it came: an escape sequence or a carriage return
  in an HTTP status line's reason, in a reply that a request's outcome
  quotes, such as an `ftp` server's, or in a body that is UTF-8 text reached
  a terminal reading the report with `curl`, which acted on it, and a
  header's bytes that are not UTF-8 made the report no UTF-8 text, though
  its `Content-Type` says it is. They are escaped, as `\x1b[2J`, `\r` and
  `\xe9`; the exposition the report ends with is not
  ([Debug probes](docs/DEBUGGING.md#debug-probes)).

- A target the collector's `allowed_targets` or `denied_targets` refused
  showed no request in a debug run's timeline and no span in an exported
  trace, for most types. It is now a request not sent, failed, with the
  refusal as its outcome: the `http` request, `dns` lookup, `grpc` call or
  `s3file` read it was for, or a `CONNECT` of the type's scheme and the host
  ([Restricting targets](docs/REQUESTS-CONNECTIONS.md#restricting-targets)).
- A `grpc` call whose method the reflection service did not tell, as when
  the server could not be reached, showed no request at all, nor did its
  retries. Each attempt is now a request not sent, with why.
- An `opcua` connection that could not be made showed no request; it is a
  `CONNECT`, not sent, with its error.
- A `redis` command whose reply the document could not take, such as an
  `INFO` answered with an array, was shown as answered, not failed, though
  it failed the scrape. It is failed, with the scrape's error as its
  outcome.

- An `ftp` collector's `RETR` request, in a debug run's timeline and its
  span in an exported trace, ended at the server's `150` reply, leaving the
  download and its closing `226` reply out of every request, and
  `ftp.bytes` was told on the `QUIT` span. `RETR` now lasts until the
  closing reply, its outcome tells both replies and the bytes read, and
  `ftp.bytes` is on its span.
- A `redis` connection that failed, was refused by the target lists or
  failed its TLS handshake showed no request at all, nor did a retried
  attempt. Each attempt is now a `CONNECT` request, not sent, with its
  error and the phases it went through, as an `ldap` bind's is.
- A `localfile` collector's read is now a `READ` request of its file or
  directory, with `localfile.files` and `localfile.bytes`, as an `sshfile`
  or `s3file` read is; it showed no request and had no span.
- An `s3file` read's `READ` request now begins before its client and
  credentials are set up, and holds each `GET`, `HEAD` and list call to the
  endpoint as a request of its own, with its status and its connection's
  phases. Its span told the bucket as `server.address`; it tells none now,
  and each call's span tells the endpoint's host and port.
- A `grpc` call's span was named `POST`; it is named after its service and
  method, such as `acme.queue.v1.QueueService/GetStats`, and tells
  `rpc.system`, `rpc.service` and `rpc.method`, as OpenTelemetry's
  conventions for RPCs have it. A `gnmi` Get's is `gnmi.gNMI/Get`.

- The configuration schema, which an editor checks a file against,
  flagged keys the exporter takes: `pagination.max_pages`, a chain step's
  `concurrency` and `max_items`, `bacnet`'s `points_per_request` and
  `ipmi`'s `cipher_suite` written `0`, which is the default; a `dns`
  `record_type` of blanks alone; and a `grpc` `rpc` or a `dns_sd` name
  with blanks around it.
  It now takes them. It also refuses more of what the exporter refuses: an
  `otlp` block switched on without an `endpoint`, or with one, or a `logs`
  or `traces` one, that is no `http://` or `https://` URL; a `scale` of
  `0`; a relative `request.root`; an `allowed_schemes` entry other than
  `http` or `https`; and a `files` pattern, an `allowed_targets` or
  `denied_targets` entry, or a static target's `collector`, of blanks
  alone.
- An `sshexec` collector's `success_exit_codes: []` loaded and ran as if
  left out, with `[0]`, and a `tcp` collector's `ports: []` as if left out,
  though the schema refused both; both are refused, saying to list the
  codes or ports or leave the key out. A `request.username` of blanks
  alone, which the schema refused, was sent as the account's name by the
  types that read it without a check of their own, such as `amqp`, `nats`,
  `kafka` and `mongodb`; it is refused for every type.
- A target in brackets that held no IPv6 address, such as `[a`, `a]`,
  `[example.com]` or `[127.0.0.1]`, had its brackets dropped and was judged
  by the target lists as what was left; it is refused.
- A `bacnet_who_is` or `solarman_scan` source whose `broadcast` named
  port 0, or an `opcua_find_servers` source whose URL did, was taken, and
  every ask then failed to send; it is refused. A `listen` address of port
  0, any port, is still taken.
- A `kubernetes` collector's requests had no status in a debug run's
  timeline or an exported trace: one answered 403, 404, 429 or 500 was
  drawn as a success, and its span had no `http.response.status_code`, no
  error status and no `error.type`. A page whose body broke off, or that
  was over the bound, after its 200 OK was not failed either, and a page
  asked for again after a 429 had no `retry.attempt`. Each is now shown and
  exported as an HTTP request is. A request of any type whose type took it
  for a failed one is now an error span whatever its status.
- A `chrony` `SOURCE_DATA` whose source is named by an `NTP_SOURCE_NAME`
  lasted, in the timeline and its span, until that request ended too, the
  two drawn over each other; it ends at its reply. A command sent again
  before its reply came was shown as one longer request; it now says
  `(sent N times)`, and its span tells `chrony.request.resend_count`.
- A chained `http` collector's fan-out under `on_item_error: fail`: the
  items in flight when another item failed the step were drawn red in the
  debug page's timeline and exported as error spans, though only cancelled,
  and the step's failure went to the span of the last request in the list,
  often one of those, rather than the item that failed. A cancelled item's
  request now says `cancelled: another item failed first`, is drawn grey,
  and its span has no error, only that note; the request the trip failed on
  is drawn red and its span has the trip's failure, whatever its answer,
  as when a value it should give was missing from a 200 OK.
- An `icmp` collector pinging a link-local IPv6 address with its zone,
  such as `fe80::1%eth0`, dropped the zone and could not connect the
  socket; the zone names the interface the echoes go out on.
- An OTLP log or trace export whose `partialSuccess` held a message and
  rejected nothing was logged as rejecting records or spans, with
  `rejected_records` 0; it is logged as the endpoint's warning, as a
  metrics export's is. A later request of the same export that rejected
  some without a message no longer drops the earlier one's.
- While no member of the target allocator's member list was live, service
  discovery routed probes to every live exporter, those it keeps out of
  the list for a build lacking request types of the configuration's
  collectors included, which would fail them; it routes them only to
  exporters not kept out, and to none when every one is.
- A `localfile`, `sshfile`, `s3file` or `ftp` collector without a
  `decoder.type` whose `request.path`, `request.files` pattern or static
  target `request.path` ends in an extension that picks a decoder its
  transform cannot read, such as `meters.csv` with `jq` or `a.json` with
  `xpath`, loaded and then failed every scrape with `transform "jq" cannot
  map response format "csv"`; it is refused when the configuration loads,
  as that `decoder.type` written out is, the message saying the extension
  chose it.
- A `jmx` collector with `format: jmx_exporter`, or a `gcpmonitoring` one
  with `format: stackdriver_exporter` or `prometheus`, without a
  `decoder.type` and with a transform that cannot read Prometheus text,
  such as `jq` without a `pre_script` or `xpath`, loaded and then failed
  every scrape; it is refused when the configuration loads.
- An `http` collector, or a static target, sending `method: HEAD` with
  `decoder.type: json` or `xml` loaded and then failed every scrape on the
  empty body (`JSON decode: EOF`); it is refused when the configuration
  loads, the message advising `decoder.type: none`.
- Under `metric_name_validation_scheme: utf8`, a scraper asking for
  `escaping=underscores` (or none) or `escaping=dots` could get a label
  name starting with `__`: `é_name__` became `__name__`, which every
  Prometheus parser refuses, failing the scrape, and `_é` or `é` became
  `__`. Such a name is now written as `values` escapes it, starting with
  `U__` ([Keeping UTF-8 names](docs/METRICS.md#keeping-utf-8-names)).
- A carbon line whose timestamp is `NaN` or infinite was left out as a
  series without points, its value lost without an error; it now fails the
  decode, naming the line, or is skipped and counted under
  `invalid_lines: skip`.
- Probes whose `target` differed only in blanks around it, such as
  `%20host:8080` and `host:8080`, sent the same request but had keys of
  their own: each went to the target past `cache.ttl`, took a cache entry
  of its own, shared no trip and backed off apart. The blanks are now left
  out of the target, as the request leaves them out.
- A static target whose `params` entry was empty sent the same request as
  the probe without that `param_<name>`, but did not share its cache entry
  or `failure_backoff` state with it; an empty entry is now keyed as one not
  given, as a probe's empty `param_<name>` is.
- A host ending in more than one dot, such as `metadata.google.internal..`,
  was judged with only its last dot left out, so neither the cloud metadata
  names nor a `denied_targets` entry such as `*.internal` matched it, and a
  proxy that looks names up itself was sent it; it is refused.
- A target, or a `dns` collector's or `dns_sd` discovery's `server`,
  written as a bracket alone, `[` or `]`, was read as an empty host and
  dialed as the local machine; it is refused.
- An `sshfile`, `sshexec` or `grpc` target whose port was not written as a
  number is, such as `host:022` or `host:+22`, was taken, and then dialed
  and looked up in `known_hosts` as written; it is refused, as other
  types refuse it.
- A BACnet I-Am, as `bacnet_who_is` discovery reads it, holding a boolean
  where a number belongs could panic the reading; it is passed over.
- The `dns` type lower-cased names as Unicode text, so a record of a name
  with the Kelvin sign was taken for one of the same name with a `k`, and a
  byte that is no UTF-8 grew to three; names are compared as DNS compares
  them, ASCII letters alone in either case.
- An IMAP mailbox whose name holds U+FFFD was shown in its modified UTF-7
  form, as one that is not text; it is shown as its name.
- With `--config.expand-env` or `--static-targets.expand-env`, a variable
  whose value starts with a blank, or is empty, at the start of a line of a
  block value (`|` or `>`) silently changed the block, its blanks taken for
  indentation or its last line dropped; that is refused, saying to quote the
  reference. A value holding DEL, a C1 control or U+FFFF made the
  file fail to load, and one holding NEL lost it to a line break; each is
  written escaped.
- An OTLP endpoint whose `partialSuccess` said it rejected more data points
  than the request held had all of them counted in
  `http_exporter_otlp_points_dropped_total` and on the status page; no more
  than the request's are, as a log or trace export already counted.
- A Python run of a collector with `transform.state` that a reload removed,
  or took the key from, and that ended after a later reload had put the
  collector back, left its state for the collector back under the name,
  which then did not start from an empty one; such a run leaves nothing.
- A trip of a chained collector that a reload changed or removed, ending
  after the reload, was drawn on the status page as the collector's (or its
  static target's) last trip, the old definition's steps shown for the new
  one until its next trip; it is not.
- jq and yq expressions run on gojq 0.12.21, which fixes, among others:
  comparisons of large integers with floats, which now compare exactly,
  in `contains` and `inside` too; a data race in `delpaths` when queries ran
  concurrently on the same value; `isfinite` of NaN, now `false`;
  `transpose` of null elements; and `@base64d` with characters after the
  padding. A format string is now allowed as an object key or an index,
  `@base32` included.

## chart 2.5.0

### What changed for you

- Deploys exporter 2.5.0: read its `### What changed for you` before
  upgrading.

### New

- `staticTargets.rbac.create`, on by default, lets the exporter's
  ServiceAccount list what its own `kubernetes` discovery sources and
  observers list, and mounts its token
  ([Discovering targets](docs/STATIC-TARGETS.md#discovering-targets)).
- `server.probeMaxTimeout` renders `--probe.max-timeout`, the longest
  scrape timeout a probe is given; the chart refuses to render a zero one,
  or a `server.probeDefaultTimeout` longer than it, or than the exporter's
  5 minutes when it is left out
  ([Probe deadlines](docs/RUNNING.md#probe-deadlines)).
- `allocator.livenessProbe` and `allocator.readinessProbe` set the timings
  of the target allocator's probes, as `livenessProbe` and `readinessProbe`
  set the exporter's, with the same defaults.
- The chart README says what the `modbusrtu`, `bacnet`, `opcua` and
  `solarmanv5` collectors need of a pod: the ports to let out, that a serial
  port is not reachable from one, and that broadcast discovery stays on the
  pod network.

## exporter 2.5.0

### What changed for you

- Behind a proxy, the environment's or a collector's `proxy_url`, the
  exporter asks the proxy to connect to the address it looked the target up
  at and checked, never to the name: a `CONNECT` tunnel for an `http`
  target as for an `https` one, a SOCKS5 connection to the address. A
  proxy's own resolver can no longer lead a name to the metadata service of
  its machine. A name the exporter cannot look up now fails the request
  (`the lookup failed; with request.proxy_resolve: proxy the proxy looks the
  name up itself`), where it was left to the proxy. A collector behind a
  proxy that must look the names up itself, that allows targets by name
  alone, or that tunnels to port 443 alone, sets the new
  `request.proxy_resolve: proxy`, in the collector or in its file's
  `defaults`; `http`, `graphite`, `jmx`, `gcpmonitoring` and `grpc` take it,
  and a collector that writes `proxy_url: direct` does not take it from
  `defaults` and is refused if it sets it.
  `$remote_ip` is the address the proxy was asked for, where it was `null`.
- A probe is given at most 5 minutes, `--probe.max-timeout`, however long
  the scrape timeout it is sent says, where it was given up to an hour:
  whoever reaches `/probe` sends that header. Raise the flag for a
  Prometheus job whose `scrape_timeout` is longer. A
  `--probe.default-timeout` longer than it is refused at startup, and the
  Timeout field of the debug and collectors pages, which took up to 600
  seconds, takes no more than it.
- The self-metrics are published in groups, which `web.self_metrics.groups`
  switches ([Groups](docs/SELF-METRICS.md#groups)), and fewer are published
  by default.
  - `web.self_metrics.verbose` is gone: write `groups: {per_request: true}`
    for the per-request series, and `histograms`, `python` or `answers` for
    what it also published. `resource_metrics_enabled` is gone too: write
    `groups: {runtime: false}`. A configuration with either key is refused.
  - Off by default now, the `details` group: the last scrape's
    `scrape_duration_seconds`, `scrape_http_status_code`,
    `scrape_grpc_status_code` and `scrape_response_bytes`, and
    `decode_success_total`, `metrics_emitted_total`,
    `script_duration_seconds` and `sql_rows`. Write `groups: {details: true}`
    for them; `probe_duration_seconds` has every probe's duration.
  - Off by default now, the `answers` group: `answer_bytes_total` and
    `answer_sent_bytes_total`.
  - A collector has the cache, `failure_backoff`, login, rate limit and
    pagination families only while it uses them, where it had them at `0`.
  - On by default now, published with `verbose` alone before:
    `trips_waiting` and `python_pool_runs_waiting`.
  - Each request type's own families, and each integration's (OTLP, the
    allocator, discovery, secret stores, debug runs), can be switched off by
    name: `groups: {types: {sql: false}, integrations: {allocator: false}}`.
    A type switched on that the build leaves out, such as `kafka: true` in
    the default build, is refused at startup, with how to build with it.
- The `retry_attempts` and `retry_backoff` probe parameters are gone:
  whoever reached `/probe` could make a trip retry up to ten times. A
  probe sending them is no longer answered `400` for a collector of
  another type, and the parameters change nothing; set
  `request.retry` in the collector, or in a static target.
- The wait between retries doubles at each retry and is a random time from
  half to all of it: `backoff: 2s` waits 1–2s before the first retry, 2–4s
  before the second. Set `retry.max_backoff` to bound the waits.
- A retry the probe's time cannot hold, its wait and an attempt as long as
  the last, is not made: the request ends at once with what the last
  attempt got, and its error says `not retried: a wait of 1.6s and an
  attempt as long as the last, 900ms, would not end within the 1.2s left of
  the probe's time`, where it waited until the deadline cut the wait short.
- A debug probe shows below every retried request the wait taken, `then
  waited 742ms, retry.backoff`, where it did only under
  `retry.retry_after`, and its retry line says how the waits grow.
- Every collector with retries has a retry budget, `request.retry.budget`,
  on by default: over the last 10 seconds its retries may be at most a fifth
  of its requests, plus one a second. A retry past it is not made, the
  request ending with what its last attempt got, and counts in the new
  `http_exporter_retries_refused_total`. `budget: {ratio: 10}` never refuses
  one, since a request retries at most 10 times.
- A host name that does not exist (`NXDOMAIN`) is no longer retried by
  `http`, `graphite`, `jmx` or `gcpmonitoring` collectors, and the error
  ends `not retried: the name does not resolve`.
- A static target whose retries' waits fill its interval is refused by the
  least those waits come to, half of each growing wait: `attempts: 3` with
  `backoff: 20s` waits at least 1m10s, where it was counted as 1m.
- A scrape past `limits.max_metrics` names the metric that made the most
  of its series: `metric count 10001 exceeds limit 10000; metric "orders"
  made 9200 of them, the most`, where the error ended at the limit; a rule
  that matched the old text whole needs the new end.
- Every collector whose target is a host refuses more of the services that
  hand out credentials, as it refused `169.254.169.254`: AWS ECS's task
  credentials at `169.254.170.2`, EKS Pod Identity's agent at
  `169.254.170.23` and `fd00:ec2::23`, and Alibaba Cloud's metadata at
  `100.100.100.200`, unless its `allowed_targets` lists them by address.
- The GCP Cloud Monitoring section of the status page names no price and
  no cost: its projects table keeps the series billed in a month at the
  last hour's rate, the unit Google bills reads by, to multiply by the
  price the billing account pays, which a list price fixed in the
  exporter could not know and would let go stale.
- A `gcpmonitoring` collector's answer has no status of its own, as the
  answers made of many calls have none: `$status` is `null` and Python's
  `response.status_code` `None`, where they were `200`.
- A `gcpmonitoring` collector's `api_url` with credentials in it, and a
  `gcp_projects` source's `api_url` with a query or a fragment, are refused
  at load, as `gcpmonitoring` refused a query or a fragment already.
- The names of the cloud metadata services, `metadata.google.internal`,
  `metadata.goog`, `metadata`, `instance-data` and
  `instance-data.ec2.internal`, are refused by name, whatever they resolve
  to, unless `allowed_targets` lists the name itself.
- `POST /debug/run` no longer answers `samples`: the debug page reads the
  table's rows from `series`, which it was a copy of. Its `report` leaves
  out its last section, the series, when it is `series` to the byte, and
  `report_series: true` says to put `series` after it. A script that read
  either reads `series` instead. The answer, and the debug page, are
  gzipped for a client that asks, as a browser does.

### New

- The opt-in `chrony` request type reads chronyd's view of the time over its
  command protocol, on its command port or Unix socket, as chronyc and
  chrony_exporter do: its tracking (offset, frequency, skew, stratum, leap
  status, root delay and dispersion), its sources and their statistics, and
  its server statistics, in `reports`, handed to the transforms as a JSON
  document ([chrony](docs/CHRONY.md)).
- The opt-in `gnmi` request type reads a network device's state with gNMI's
  Get: the paths a collector names, in JSON_IETF, JSON, PROTO, ASCII or
  BYTES, flattened into leaves with their paths and list keys for the
  transforms, with the account as gRPC metadata, sent over plaintext only
  with `allow_plaintext`, TLS, a traced Get and
  `http_exporter_gnmi_gets_total` ([gNMI](docs/GNMI.md)).
- Three opt-in request types for industrial and building systems, none
  adding a module to the build:
  - `modbusrtu` reads Modbus RTU devices on an RS-485 line, through a
    serial port of the exporter's machine (`request.serial`, with Linux's
    RS-485 mode for a UART) or an RTU-over-TCP gateway, with `modbus`'s
    `read` and `unit`
    ([Modbus RTU](docs/MODBUSRTU.md)).
  - `bacnet` reads properties of BACnet/IP devices with
    ReadPropertyMultiple, MS/TP devices behind a router too
    (`bacnet://router/<network>:<mac>`) ([BACnet](docs/BACNET.md)).
  - `opcua` reads the values of an OPC UA server's nodes over a channel of
    policy None or Basic256Sha256, signed or signed and encrypted,
    anonymously or with a user name ([OPC UA](docs/OPCUA.md)).

  Each has its own self-metric counters, and a debug run's timeline and an
  exported trace show each request and its connection's phases. The
  target allocator finds their targets with two new sources:
  `bacnet_who_is`, a Who-Is broadcast, and `opcua_find_servers`, a
  discovery server's FindServers
  ([Sources](docs/ALLOCATOR.md#sources)).
- The opt-in `solarmanv5` request type reads an inverter's registers
  through its Solarman Wi-Fi or LAN logger, as Deye, Sunsynk, Sofar and many
  others ship, on the home network without the vendor's cloud: `modbus`'s
  `read` and `unit`, Modbus RTU frames wrapped in Solarman's protocol V5 on
  port 8899, the target the logger and its serial number
  (`host/<serial>`) ([Solarman V5](docs/SOLARMANV5.md)). The target
  allocator's `solarman_scan` source finds the loggers of a network with
  their own broadcast scan, serial numbers included.
- An exporter on its own asks every kind of discovery source the target
  allocator asks, in its static target file's `discovered_targets`:
  `file_sd`, `http_sd`, `kubernetes`, `gcp_projects`, `bacnet_who_is`,
  `opcua_find_servers` and `solarman_scan` beside `dns_sd`, with the same
  keys and checks, and `file_sd`, `http_sd` and `kubernetes` observers, and
  rules of `from_annotations`, beside `dns_sd` ones
  ([Discovering targets](docs/STATIC-TARGETS.md#discovering-targets)). Its
  status page says what each source asks for, as the allocator's now does.
  A source that finds one request type's targets is refused at startup by a
  build without that type, the exporter's or the allocator's, saying how to
  build with it.
- The target allocator keeps an exporter whose build lacks a request type
  of the configuration's collectors, which would refuse every bundle, out of
  its member list, so its share goes to the others: the exporters' heartbeats
  say their build's types, and the allocator logs it, shows it on the
  member, counts it in `pue_allocator_members_missing_request_types`, names
  the exporters kept out at the top of its status page, and tells the
  exporter, which logs how to build with the types, says them on its static
  target status page and in `http_exporter_allocator_missing_request_type`.
- Every request type has self-metric counters of its own,
  `http_exporter_<type>_<what>_total`, in its `types.<type>` group: the
  answers of `http`, `graphite`, `jmx`, `gcpmonitoring` and `kubernetes` by
  status class and the redirects `http` followed, `grpc` calls by status
  code, `dns` answers by response code, the files and bytes `localfile`,
  `s3file` and `ftp` read, the commands of `redis`, `mongodb`, `smtp`,
  `imap` and `pop3` and those refused, and more of each type
  ([Request types' own counters](docs/SELF-METRICS.md#request-types-own-counters)).
- The debug page: *Cancel* stops the run in progress; a line says what the
  result shown was made of and when, and the result is marked *Stale* once
  the collector, the response, the target or a parameter changes; the
  report, the response body and the collector's YAML can be copied, and
  the series table exported as CSV; *Timeline* lays out the run's requests,
  their timed phases and the waits between them; an answer that is not the
  exporter's JSON, such as a proxy's error page, is reported as what it is;
  and on a phone the page no longer scrolls sideways. A run's requests in
  `/debug/run` have `start_ms`, `duration_ms`, `phases`, `failed` and
  `attempt` for it.
- A debug page run with more than 1 MiB of series answers the first
  MiB, and the page loads the rest on demand, a MiB at a time,
  from the new `GET /debug/series`; the exporter holds them for 10
  minutes, up to 64 MiB of runs' series in all.
- `request.retry.attempt_timeout` bounds each attempt, so a target that
  hangs leaves time for a retry; an attempt that runs out of it is retried.
- `request.retry.max_backoff` bounds the growing wait between retries.
- `tcp`, `redis`, `tlscert`, `ldap`, `whois`, `sshfile`, `sshexec`, `sql`,
  `mongodb`, `kafka`, `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`,
  `pop3`, `amqp` and `nats` collectors take `request.retry`, and make a
  connection again that could not be made, that the server closed during
  its TLS or SSH handshake, or, for `smtp`, `imap`, `pop3` and `ftp`, before
  it greeted; each attempt within `attempt_timeout`, and `attempts` the
  retries of the whole scrape.
- `dns` collectors take `request.retry`, and ask a question again that no
  server answered or that ended with `SERVFAIL`.
- `http_exporter_retries_total{collector, reason}` counts the retries sent,
  by `status`, `timeout`, `connection`, `protocol` or `dns`.
- `limits.max_series_per_metric` bounds the series of one metric name, so a
  label filled from IDs fails the scrape at that metric, by its name, before
  it takes the room of the others
  ([Memory](docs/RUNNING.md#memory)).
- `limits.max_document_nodes` bounds the values a decoded response holds,
  whatever its bytes: the json decoder stops at the first past it, before it
  makes it, so a body of empty arrays or objects costs no more than the
  limit ([Memory](docs/RUNNING.md#memory)).
- A debug probe, on the page and in its report, gives the response's size
  beside the collector's response limit, and RUNNING.md how the limits
  combine into what a scrape can cost.
- The configuration's top-level `denied_targets` holds every collector
  whose target is a host, and one run on the debug page: it is added to
  each one's own, which can neither drop nor lift it, such as the private
  networks and loopback for an exporter whose `/probe` others can call;
  behind a proxy, a target the exporter cannot look up is then refused
  ([Restricting targets](docs/REQUESTS-CONNECTIONS.md#restricting-targets)).
- `--probe.max-timeout` sets the longest scrape timeout a probe is given, 5
  minutes by default, and startup warns when `--probe.max-concurrent` is 0 and `/probe` asks for no
  credential ([Probe deadlines](docs/RUNNING.md#probe-deadlines)).
- A `kafka` collector with `lag_timestamps` reads a lagging group's
  `lag_seconds` from the time the message at its committed offset was
  written, as its record batch's header says, exact from the first scrape
  on, in place of the estimate from the scrapes' offsets
  ([From the messages' timestamps](docs/KAFKA.md#from-the-messages-timestamps)).
- A `mongodb` collector reads how often each index was used with
  `index_stats` (`$indexStats`), the time the server spent on each
  collection with `top`, and asks for its answers compressed with
  `compression: zlib` ([Index use](docs/MONGODB.md#index-use),
  [Time by collection](docs/MONGODB.md#time-by-collection),
  [Compression](docs/MONGODB.md#compression)).
- An `ipmi` collector with `sel_entries` in `reads` reads the event log's
  entries: the newest 100, each with its sensor, its type and, of a
  threshold, its severity, and every entry counted by sensor type, a scrape
  reading only the entries added since the one before
  ([The event log](docs/IPMI.md#the-event-log)).
- A `gcpmonitoring` collector asks PromQL queries of a project with
  `promql` in place of `metrics`, through Cloud Monitoring's Prometheus
  API: each query one call that reads every project of the project's
  metrics scope, its series under their own names or the entry's `name`,
  answered as a JSON document or, with `format: prometheus`, as Prometheus
  text ([PromQL queries](docs/GCPMONITORING.md#promql-queries)).
- A `jmx` collector's document names, in each MBean's `unread`, the
  attributes the agent could not read, and counts them over every MBean in
  `unread_attributes`, where one an entry did not name in `attributes`
  left no trace.
- `otlp.retry_jitter`, a fraction from 0 to 1, leaves a random part, up to
  that fraction, out of each backoff wait between an export request's
  retries, so replicas whose exports failed together do not retry together; 0, the default, waits
  exactly as before, and a `Retry-After` is waited in full
  ([Delivery](docs/OTLP.md#delivery)).

### Fixed

- A `discovered_targets` entry or probe job of a `whois` collector was
  refused at load, by the allocator as by the exporter: it was checked with
  an address in place of a discovered one, which is no domain, and no
  `target_template` can make one. A `whois` entry is checked with a domain,
  `example.com`, so domains from a `file_sd` or `http_sd` source are taken.
- The debug page's timeline did not mark a refused command failed: an
  `smtp` or `ftp` reply of 400 or more, an `imap` `NO` or `BAD`, a `pop3`
  `-ERR`, or a refused `xoauth2` token request read as an ordinary answer.
  And an `ldap` or `sip` (TCP or TLS) connection that could not be made
  showed a request with no outcome or timing; it shows as its first
  operation, failed, with the time spent connecting.
- The exporter's explanation of a discovery rule (the static targets page's
  `?rule=…&endpoint=…`) said a rule made a target that a
  target written under `targets:` with the same name kept out: the
  explanation dropped every target whose name began with the rule's, where
  the rule itself skips such a target as `name_clash`.
- A target of `.`, `.:25` or `smtp://.:25` was taken by the types that
  reach a host over TCP or UDP: the dot stripped left no host, which the
  connection made the local host, and no name entry of the target lists
  matched it. A host that is a dot alone is refused.
- A new connection of most request types was not timed: in a debug run's
  timeline and an exported trace, the time it took to make was shown as
  nothing, or as part of the request's bar without a phase.
  - `sql`: the first statement on a connection made for the scrape now
    begins with it: `connection.connect`, and `connection.handshake` for the
    driver's TLS handshake and login.
  - `smtp`, `imap`, `pop3`, `ftp`, `modbus`, `mqtt`, `websocket`, `amqp`,
    `kafka`, `mongodb`, `nats`, `sip`, `whois` and `dns` over TCP or TLS:
    the name's lookup, the connection and the TLS handshake, and STARTTLS's
    handshake on the request that asked for it.
  - `ipmi`, `ntp`, `radius`, `snmp` and `sip` over UDP: the name's lookup.
  - `kubernetes` timed its requests for an exported trace alone, and now
    for a debug run too; the `xoauth2` token request of `smtp`, `imap` and
    `pop3` is timed as an `http` request is.
- A `gcpmonitoring` collector's reads made at once (`concurrency`, and
  `promql` queries) were traced as one: in a debug run every read but the
  last was listed as not sent, its outcome and timings given to another,
  and an exported trace's spans had the same fault. Each read now keeps its
  own, in the order of the types read.
- An `http` collector with `request.fastcgi` was refused at load when its
  file's `defaults` named a proxy, which it took and cannot use. It takes
  none of the proxy keys from `defaults`, as one with `unix_socket` does.
- An `https://` proxy that `HTTPS_PROXY` or `HTTP_PROXY` names was greeted
  with the target's TLS settings, its client certificate shown to the
  proxy. It is greeted as a collector's `https://` `proxy_url` is: verified
  against the system's roots, without a client certificate.
- A `dns` question over UDP that no server answered was sent again and
  again, as fast as the exporter could, in the moments before the probe's
  deadline; it is now sent every 2 seconds up to the deadline, and no more.
- A `mongodb` login with SCRAM-SHA-256 prepares the password with
  SASLprep, as MongoDB's drivers do, so that a password with characters
  other than ASCII's, which the server prepared so when the user was made,
  logs in; one SASLprep refuses fails the scrape before the login.
- `gcpmonitoring`: a point whose value is NaN or an infinity, which Cloud
  Monitoring's JSON writes `"NaN"` or `"Infinity"`, made the whole page of
  its type's read unreadable, and every series of the type was lost; it is
  now read, and written `"NaN"`, `"+Inf"` or `"-Inf"` in the document and
  bare in Prometheus text.
- A `mongodb` scrape that stops reading a cursor at its bound of 1,000
  documents closes it with `killCursors`, where the server kept it open
  until its own timeout, ten minutes, at every scrape.
- The GCP Cloud Monitoring section of the status page keeps at most 10,000
  targets, those scraped longest ago going first, where targets whose
  prefixes a probe parameter filled piled up for a day; its targets table
  says "Types or queries read" and "Slowest read".
- A `gcpmonitoring` listing of a prefix that never succeeded, such as one
  a probe parameter filled, no longer leaves its lock behind for good.
- `gcpmonitoring` with `format: stackdriver_exporter`: a name or a label
  made of a letter outside ASCII, as a user label's key in another script,
  failed the whole scrape as text Prometheus cannot read; such a letter
  now parts words as any other character does.
- Of two Kubernetes or Google Cloud project labels whose names sanitize to
  one meta label, as `app.tier` and `app_tier`, the target allocator's
  `kubernetes` and `gcp_projects` sources took either at random at each
  refresh; they now take the later in the names' order every time.
- An `mqtt` collector with `keep_connection` whose `idle_timeout` was
  shorter than its `window` closed the connection as unused while the
  scrape that made it was still reading it, failing that scrape with "ended
  as soon as it was made"; the window is now no idle time.
- A reload that kept an `mqtt` collector with `keep_connection` but changed
  its topics, account, `tls`, `client_id`, `qos`, `keep_alive`,
  `max_messages`, `idle_timeout`, response limit or target policy left the
  connection made under the old settings open, subscribed and pinged, until
  `idle_timeout`, and with `idle_timeout: 0` until the collector was
  removed; it is now closed at the reload. One that a scrape was making as
  the reload came, of a collector removed or changed, was kept for good with
  `idle_timeout: 0`; it is now closed once that scrape has read it.
- A collector that asks over UDP (`snmp`, `radius`, `ntp`, `sip`, `ipmi`,
  `bacnet`, `chrony`, or `tcp` with `udp: true`) sent its request to a
  broadcast address or a multicast group a probe named as its target, such as
  `255.255.255.255` or the pod network's own broadcast address, and so its
  SNMP community or RADIUS request to every host of the network; such a
  target is now refused (`403`) before anything is sent.
- An `mqtt`, `websocket`, `smtp`, `imap`, `pop3`, `ftp` or `redis` scrape
  read its `password_file` (`websocket`: its `bearer_token_file`) before it
  held the target to `allowed_targets` and `denied_targets`, so a refused
  target with a missing or unreadable file failed on the file; the target is
  now checked first, as the other types do, and is reported as refused.
- On the static target status page, a chained collector's diagram below the
  table drew its arrows without arrowheads while a chained target's diagram
  in the table was folded away: every diagram named its arrowhead by one
  shared id. Each arrow now draws its own.

## chart 2.4.0

### What changed for you

- Deploys exporter 2.4.0: read its `### What changed for you` before
  upgrading.
- The target allocator's liveness probe asks `/health`, the exporter's name
  for it, where it asked `/healthz`, which the allocator still answers.

### New

- `healthProbes.mode: exec` runs the target allocator's own check too,
  `/bin/pue-allocator --healthcheck`, in its container
  ([Probes](charts/prometheus-universal-exporter/README.md#probes)).

## exporter 2.4.0

### What changed for you

- The `gcpmonitoring` section of the status page is titled GCP Cloud
  Monitoring, and the Target Allocator's diagram gives each exporter's
  static targets and probe targets apart, `9 static · 3 probe`, with its
  share of their weight on a line of its own.
- The target allocator counts each failure of a discovery source or an
  observer in `pue_allocator_discovery_refreshes_total{result="failure"}`
  and `pue_allocator_observer_refreshes_total{result="failure"}`, as the
  exporter counts its own, where a failure that stayed the same was counted
  once: while a source keeps failing the series now rise at each refresh,
  and an alert on their rate fires for as long as it fails. A failure is
  still logged once.
- A `retry: {}` block with no key is now taken as written: a request type
  that has no retry, such as `dns`, refuses it at load, as it refuses any
  other retry key, where it was let through.
- A `defaults` block whose `request.retry` applies to no collector of the
  file is refused as a whole, `defaults.request.retry applies to no
  collector of the file`, as a `request.tls` block is, where each of its
  keys was named.

### New

- `pue-allocator --healthcheck` asks a running allocator whether it is
  ready, or with `--healthcheck=health` whether it is alive, and exits `0`
  or `1`, as the exporter's `--healthcheck` does, for a container health
  check in an image without curl. The allocator answers `/health`, the
  exporter's name for it, as well as `/healthz`.
- An opt-in `ipmi` request type reads a server's BMC over IPMI 2.0 on the
  LAN (RMCP+, cipher suites 17 and 3): every sensor with its value, unit
  and state, the chassis's power and faults, the BMC's firmware, the event
  log's fill and DCMI's power draw, what ipmi_exporter reports, with
  nothing to install and only the standard library. The sensors' records
  are kept while the BMC's repository is unchanged, so a scrape asks for
  the readings alone ([IPMI](docs/IPMI.md)), and
  [examples/ipmi](examples/ipmi/config.yaml) writes ipmi_exporter's series.
- An opt-in `mongodb` request type reads a MongoDB server over its own wire
  protocol, with a SCRAM-SHA-256 or SCRAM-SHA-1 login: its hello,
  serverStatus and replica set status, each database's dbStats and, with
  `collection_stats`, each collection's storage stats, what
  mongodb_exporter reports, with only the standard library and no driver
  ([MongoDB](docs/MONGODB.md)); [examples/mongodb](examples/mongodb/config.yaml)
  writes mongodb_exporter's series.
- An opt-in `jmx` request type reads a JVM's MBeans through its Jolokia
  agent, in one bulk request: every MBean or those `mbeans` lists, by
  ObjectName or pattern, with all their attributes or those listed. Its
  answer is a document of the MBeans and a sample of each number among
  their attributes, or, with `format: jmx_exporter`, those samples as
  Prometheus text named as jmx_exporter names them without rules
  ([JMX](docs/JMX.md)); [examples/jmx](examples/jmx/config.yaml) has both.
- An opt-in `gcpmonitoring` request type reads Google Cloud Monitoring's
  metrics, as stackdriver_exporter does, with a project, a folder or an
  organization as a probe's target, so the Target Allocator spreads
  projects over instances and each static target is read at its own point
  in its interval. A collector names every type under a `prefix`, or one
  `type`, with a filter and a server-side `aggregation`; `scope: scope`
  reads every project a scoping project monitors with one call per type;
  listings of a prefix are kept and shared, only types with recent data
  are read, a 429 or 503 is retried as Google's Retry-After asks, a target
  may set its own `lookback`, and distributions are histograms. The answer
  is a JSON document, or Prometheus text in stackdriver_exporter's names
  with `format: stackdriver_exporter`. The status page shows each project
  billed's calls and series, with what a month of them costs at the list
  price, and the `weight` each target's series suggest for the Target
  Allocator ([Google Cloud Monitoring](docs/GCPMONITORING.md));
  [examples/gcpmonitoring](examples/gcpmonitoring/config.yaml) reads three
  regional scoping projects.
- The Target Allocator's `gcp_projects` discovery source lists the active
  Google Cloud projects under folders or organizations with Resource
  Manager's `projects.search`, each a target `projects/<ID>` with its
  labels, for `gcpmonitoring` collectors
  ([Sources](docs/ALLOCATOR.md#sources)).
- A `rate_limits` entry with `share: cluster` sets the whole cluster's rate:
  each exporter in allocator mode takes the part of it that the weight
  placed on it is of the whole, which the Target Allocator hands it in its
  bundle and its status page shows
  ([Rate limits per host](docs/REQUESTS-PAGINATION.md#rate-limits-per-host)).
- `tlscert`: the document says the group the key exchange used,
  `key_exchange`, such as `X25519MLKEM768`, and whether it is a
  post-quantum hybrid of ML-KEM, `key_exchange_post_quantum`, so a series
  per target can say whether a server negotiates post-quantum key exchange
  ([The document](docs/TLSCERT.md#the-document)).
- `kafka`: the document says the Kafka release of the cluster, as far as
  the requests its broker speaks tell, `kafka_version_at_least`, such as
  `"3.9"` ([The document](docs/KAFKA.md#the-document)).
- `kafka`: each consumer group says the chosen topics its members are
  assigned partitions of, with how many members and partitions, in
  `assignments`.
- `kafka`: with `request.offset_commits`, a scrape reads Kafka's
  `__consumer_offsets` topic and counts each group's offset commits by
  topic in `offset_commits`, a counter whose rate says whether a group
  still commits ([Offset commits](docs/KAFKA.md#offset-commits)). The
  login needs the `READ` permission on that topic.

### Fixed

- A link from another page to an exporter's page that only shows what it
  has (the landing page, `/collectors`, the self-metrics, the static
  targets and their status page) is opened when clicked, where it was
  refused as any request from another site: the Target Allocator's links
  to its replicas' static targets, on another port, could never be
  followed. A link to anything that acts (a probe, the debug page, a static
  target's debug scrape, a reload) is still refused, as is every request
  another page makes without a click.
- A scrape cancelled while `snmp`, `dns` over UDP, `radius`, `sip` or
  `ipmi` waited for an answer to send again, or while `mqtt`, `websocket`
  or `amqp` read in a window, ended at once only when the cancellation
  came after the wait began; one that came just before it waited out the
  resend or the window.
- A `gcp` secret store's token request was bounded by 30 seconds whatever
  the store's `timeout`; it is bounded by the store's `timeout`, as the
  read is.
- The target allocator kept the token of a `gcp_projects` source's key
  file after a reload left no source naming it, for as long as it ran.
- What the target allocator, or another of its instances, answers a
  failed request with is logged as a broker's answer is: its control
  characters replaced and at most 200 bytes of it, where control
  characters were logged as they came, and an instance logged up to 4 KiB
  of a peer's answer.
- `grpc`: probes of a collector that start at the same moment, before any
  of its probes has run, share one connection and one reflection question,
  as later probes do, where each could open a connection of its own and ask
  the reflection service again.
- A failure that keeps happening the same way is logged once, where one
  whose error names the local port a question or a connection was made
  from, another every time, was logged again at every try: a `dns_sd`
  discovery source's failing name server, of the exporter or the target
  allocator; a `--peers` name whose lookups time out or whose name server
  fails, at each `--peers.check-interval`; a failing sync with the target
  allocator in allocator mode (`--allocator.url`), at each try of the
  bundle and of each heartbeat; and a connection reset of an OTLP export
  of the logs or traces.
- An OTLP export of the metrics that keeps failing is logged as a
  [repeated failure](docs/LOGGING.md#repeated-failures), once and then
  every five minutes, with `OTLP export recovered` when one gets through,
  as the log and trace exports were already, where it was logged at every
  `otlp.interval`.
- The target allocator's status page and `/v1/status` show a failing
  source's error as it is, where they showed the text it is recognised
  by, with `#` in place of the port a connection or a question was made
  from.
- The exporter no longer lists, or warns of, an endpoint that an
  `exclusive` discovery rule took from a later rule as left out, as the
  target allocator already did not; the later rule still counts it among
  its skips (`exclusive`).

## chart 2.3.0

### What changed for you

- Deploys exporter 2.3.0: read its `### What changed for you` before
  upgrading.

### New

- The chart takes [discovery rules](docs/DISCOVERY-RULES.md) for an image
  built with them: probe job rules in `allocator.probeJobs`, observers in
  `allocator.observers`, and the observers of
  `allocator.staticTargets.data`, and grants a `kubernetes` observer `list`
  on its role's objects alone
  ([Target allocator](charts/prometheus-universal-exporter/README.md#target-allocator)).

## exporter 2.3.0

### What changed for you

- In the target allocator's `/v1/status`, a discovery source's count of
  what it last found is `found`, not `targets`, as the exporter's status
  names it; its `error` masks what reads as a credential.
- Building the image yourself needs BuildKit, `docker build`'s builder since
  Docker 23; the legacy builder (`DOCKER_BUILDKIT=0`) can no longer build it.
  A rebuild after a change to the sources recompiles only the packages that
  changed, and a change outside them (the docs, the tests, the chart)
  rebuilds nothing.
- [Target requests](docs/REQUESTS.md) and the
  [exporter](docs/SPECIFICATION-EXPORTER.md) and
  [chart](docs/SPECIFICATION-CHART.md) specifications are in parts, a file
  each, which the first page lists; nothing in them was removed. So are
  [Configuration](docs/CONFIGURATION.md) and
  [Development](docs/DEVELOPMENT.md). A bookmark to one of their sections
  now opens the first page, where its part is listed.

### New

- **Discovery without the target allocator.** The static target file's
  `discovered_targets` entries of `dns_sd` sources are read by the exporter
  itself: it looks the names up, SRV, A or AAAA, on each source's refresh
  interval, and puts the targets they make in force beside the file's own
  as they change, with the allocator's names, labels and checks. Each
  source is in the self-metrics as `http_exporter_discovery_targets`,
  `http_exporter_discovery_refreshes_total` and
  `http_exporter_discovery_last_success_timestamp_seconds`
  ([Discovering targets by DNS](docs/STATIC-TARGETS.md#discovering-targets)).
  A discovered target's name keeps `/` readable, as `_2F`, where it was
  hashed before.
  The landing page sums up the file's discovery: its `discovered_targets`
  entries and sources, its rules and observers, the targets they make and
  the sources failing. The status page lists each `dns_sd` source, an
  entry's or an observer, with what it feeds, what it last found, when it
  is asked next and its last error, names a failing one at the top, lists
  what discovery left out, and marks each target with the entry or rule
  that made it (`discovery_sources`, `discovery_left_out` and
  `discovered_by` in its JSON); a form there explains a rule's match. The
  allocator's status page, too, names a failing discovery source at its
  top and lists what discovery left out under the sources (`left_out` in
  `/v1/status`), as the log says it once.
- **Discovery rules, opt-in.** [Discovery rules](docs/DISCOVERY-RULES.md)
  come in a build with the `discovery_rules` tag (`make build
  DISCOVERY_RULES=1`, or the image built with
  `--build-arg DISCOVERY_RULES=1`): `observers` find endpoints, the pods,
  ports, Services or nodes of a cluster, the records of DNS names or
  the targets of `file_sd` and `http_sd`, and a `discovered_targets` entry
  or a probe job with `observers`, `match`, `when` or `from_annotations` is
  a rule, which makes a target of each endpoint of its observers it matches
  by `match`, a jq `when` or the pods' and Services' annotations, its
  fields filled into the target, labels and parameters.
  With the target allocator only the leader asks the observers and every
  instance makes the same targets; `shard_key: endpoint` keeps a pod's
  ports on one replica, and `weight_template` reads a target's weight. The
  exporter alone takes `dns_sd` observers. An observer is asked every 10
  seconds unless it says otherwise. The status pages list the observers and
  rules, the allocator's with a view of each rule, and explain a match in
  place, credentials withheld; each has its self-metrics.
  The published image and a build without the tag refuse them, naming the
  tag.
- The [status page](docs/ENDPOINTS.md#status-page)'s chained collectors say
  what made each one's last trip: a scrape of a static target, named, or a
  probe, with its target. Its *Recent probes* say that debug probes and the
  debug page's runs are not listed, where an empty section looked as if
  they had been lost.
- An opt-in `kafka` request type reads a Kafka cluster over Kafka's own
  protocol: its brokers, topics, partitions and offsets, and each consumer
  group's state, members and lag, logging in with PLAIN, SCRAM or
  OAUTHBEARER, over TLS or not, from Kafka 2.1 on. It adds no dependency.
  `examples/kafka` writes kafka_exporter's series from it, so its dashboards
  and alerts keep working ([Kafka](docs/KAFKA.md)).
- `kafka`: each group's lag in seconds, `lag_seconds`, by partition and by
  topic: how long ago the first message the group has not read was written,
  estimated from the scrapes' newest offsets
  ([Lag in seconds](docs/KAFKA.md#lag-in-seconds)). `examples/kafka`
  writes it as `kafka_consumergroup_lag_seconds`.
- `kafka`: `log_dirs: true` reports the disk each broker's log directories,
  each topic and each partition take, and `topic_configs` the topics'
  settings it names, such as `retention.ms` and `cleanup.policy`.
- `kafka`: groups of Kafka 4's consumer protocol (KIP-848,
  `group.protocol=consumer`) have their state and members, asked with
  `ConsumerGroupDescribe`, and each group says its `group_protocol`.
- `kafka`: `sasl_mechanism: AWS_MSK_IAM` logs in to Amazon MSK with IAM,
  signing with the credentials the AWS SDK finds, in the builds that have
  the `s3file` type ([Amazon MSK with IAM](docs/KAFKA.md#amazon-msk-with-iam)).
- The allocator's status page diagram gives each exporter's targets and its
  share of their weight on its box, such as `12 targets · 34%`, and draws an
  overloaded exporter's box in red.
- A target's OpenMetrics exemplars, on its counters and its histograms'
  buckets, are kept: `/probe` and static targets write them in OpenMetrics,
  and the OTLP export carries them, a `trace_id` and a `span_id` as the
  exemplar's trace and span. Before, they were skipped.
- A target's OpenMetrics `info` and `stateset` families are written as
  `info` and `stateset` again in OpenMetrics answers, and its `# UNIT` lines
  are kept: OpenMetrics answers write them, and the OTLP export gives the
  series the unit, `s` for `seconds`. Before, both were gauges and units
  were dropped.
- The OTLP export sends a target's OpenMetrics `info` and `stateset`
  families as non-monotonic sums, as OpenTelemetry's Prometheus
  compatibility does, where they were gauges.

### Fixed

- The allocator's status page says a failing discovery source keeps its
  last answer whenever it has one, an answer that found nothing too, where
  it said so only of one that found targets.
- The [kubernetes](docs/KUBERNETES.md) page's example of each container's
  ephemeral storage request loads: its `items` program is quoted, where its
  `{namespace: ...}` written bare made the file invalid YAML.
- An `http` or `graphite` probe whose target holds a control character, such
  as a NUL, is answered `400` before anything is sent, as a bad parameter is.
  It was answered `502` and logged, counted and backed off from as the
  target's failure.
- Debug page: a chain step's details lay its answer out as the *Response*
  panel does, its headers then, after a blank line, its body, where the
  headers were indented as request headers are and the body was labelled
  `answer:`. The status reads `200 OK`, as in the other panels.
- `sql` with `keepalive.check: ping`: a keepalive round that started too
  late to take an idle connection within its interval, as on a busy
  exporter, counted a failure in `http_exporter_sql_keepalive_failures_total`
  though no ping was sent. It is now skipped.

## chart 2.2.0

### What changed for you

- Deploys exporter 2.2.0: read its `### What changed for you` before
  upgrading. With `allocator.enabled` in a cluster whose pods have IPv6
  addresses, the exporter pods now start, where each stopped at once on
  the `--allocator.advertise` the chart writes from the pod's IP.

### Fixed

- Chart: an empty block in a values file, such as `ingress:` or
  `autoscaling:` with every key under it commented out, is a null to Helm,
  which removes the chart's defaults under it, and rendering failed with
  `nil pointer evaluating interface {}.enabled`, naming no key. It now
  fails naming the block and saying what to do
  ([Values](charts/prometheus-universal-exporter/README.md#values)).

## exporter 2.2.0

### What changed for you

- In a request's body, header, query and type's own templated values, a
  `{{` followed directly by the name of a clock format (`{{date}}`,
  `{{unix_ms|number}}`, `{{time:-1h}}` and the rest below) is now a clock
  placeholder and is filled in, where it was sent as text. A body that
  must send such text literally writes it otherwise, for example with a
  space after the braces, `{{ date }}`, which stays text.
- A static target's `params` value that holds a clock placeholder, such as
  `param_day: "{{date}}"`, is now filled in at each scrape, where it was
  sent as text; one that holds a `{{param_...}}` placeholder is refused
  when the targets load.
- A `json` or `oauth2` login whose answer says no lifetime now keeps a
  token that is a JSON Web Token until its `exp` claim, when that is after
  the login, where it was kept for `ttl`, or until the target refused it.
- A rule that names a label twice is now refused when the configuration
  loads, as `collector "c" metric "m" has two labels named "env"`, where the
  later of the two was the one a series got and the earlier was lost unsaid.
  Remove one of them, or give it another name.
- A `jq` or `yq` transform is now stopped when the exporter's memory has
  grown by more than `limits.max_expression_memory` while it ran, 256 MiB
  unless set, and its scrape fails as a limit exceeded. So are the jq
  expressions of a pagination and of a login, and so is an expression
  that makes one text, list or object larger than the limit, the moment it
  does. A
  collector whose expressions build more than that at once sets the limit
  higher; `http_exporter_expression_memory_exceeded_total` counts the
  scrapes it stopped.
- A whole number beyond 64 bits in a YAML answer, such as an identifier of
  thirty digits, now keeps every digit, as it does in JSON, where it was
  rounded to a float: a label made of one changes from
  `1.2345678901234568e+29` to the digits the target wrote.
- `metric(...)` now fails the script for a `timestamp` that reads as
  seconds, such as `time.time()`, saying to multiply it by 1000: it was
  exported as a moment of January 1970. A timestamp is milliseconds, or a
  `datetime` with a time zone.

### New

- **Chained requests.** An `http` collector can make up to 13 requests per
  trip, all to its one target: its own, then up to 12 steps under
  `request.then`. A step sends values read from earlier answers
  (`request.extract`, sent as `{{chain.<name>}}`), and a step with
  `for_each` makes one request per entry of a list, within `concurrency`
  and `max_items`. The trip's response is the last step's answer, or with
  `answer: all` one JSON document of every answer. Every request and
  redirect keeps to the target's origin. Four self-metrics count the steps
  by name, jq reads each step as `$steps` and Python as `steps`, a step
  with `forwarded_headers: false` is sent none of the probe's forwarded
  headers but `Authorization` and `Host`, and the
  debug page and the status page draw the chain as a workflow, with the
  failed or timed-out step in red. See
  [Chained requests](docs/REQUESTS-PAGINATION.md#chained-requests).
- **A diagram on the target allocator's status page.** The page draws the
  instance, its peers and the exporter replicas that heartbeat to it. The
  leader is the filled box, the other allocator instances purple and the
  replicas grey. Each line says how long ago the replica's last heartbeat
  to this instance came, or how long ago the instance last checked the
  peer.
  A replica that is late, silent or shutting down, two replicas under one
  member name, or a peer that is down or whose last check failed, has a
  dashed red line. The diagram scrolls in a window of a fixed height and
  zooms with its buttons, or with Ctrl and the mouse wheel or a pinch.
  See [Status page](docs/ALLOCATOR.md#status-page).
- **Querying InfluxDB.** An `http` collector can send InfluxDB an InfluxQL
  or a Flux query and read the answer: the JSON of `/query` with the `jq`
  transform, and the annotated CSV of `/api/v2/query` with the `csv`
  transform. The new `response.csv.comment` leaves out the lines that begin
  with a character, such as the `#` of the annotation lines, and reads the
  header that annotated CSV writes again for a later table. See
  [Querying InfluxDB](docs/DECODERS.md#querying-influxdb).
- **Getting started and How do I….** [Getting started](docs/GETTING-STARTED.md)
  takes you from nothing to Prometheus scraping a first metric in about 15
  minutes, and [How do I…](docs/HOW-DO-I.md) finds the page of the
  reference for a task. Both are linked from the README.
- **Clock placeholders.** `{{date}}`, `{{datetime}}`, `{{unix}}` and eight
  more formats write the time of the scrape wherever a `{{param_...}}`
  placeholder may stand, in every request type: an API's daily summary
  for today, a history window from yesterday's midnight, a timestamp in
  milliseconds. An offset (`{{date:-1d}}`, `{{datetime:-1d12h}}`), a
  truncation to the start of the day, hour or minute (`{{datetime:-1d/d}}`)
  and a time zone (`{{date@Europe/Sofia}}`) are each optional. See
  [Dates and times](docs/REQUESTS-PATH-PARAMETERS.md#dates-and-times).
  Every clock placeholder of a scrape is of one moment, and a retry sends
  the same values; a request with one is not revalidated, since another
  day's validators say nothing of today's answer.
- **Since the last success.** `{{datetime~last_success(-1h)}}` starts from
  the time of the last successful scrape of the same collector, target and
  parameters, or an hour back while there is none, so that
  `from={{datetime~last_success(-1h)}}&to={{datetime}}` asks for each
  stretch of time once, with no gap and no overlap, however often or
  seldom the target is scraped. A failed scrape moves nothing. See
  [Since the last success](docs/REQUESTS-PATH-PARAMETERS.md#since-the-last-success).
- **A login of several steps.** `request.login.type: steps` logs in to a
  site no one request logs in to: a list of requests sharing a cookie jar,
  each reading values from its answer — with a regex, a jq expression, a
  form field, a header or a cookie — that later steps send as
  `{{login.<name>}}`, one of them the token. A step can be signed with
  OAuth 1.0a. `keep` and `refresh_steps` make later tokens of a long-lived
  value without signing in again, and `keep_file` keeps the token and those
  values across restarts. `http_exporter_login_refreshes_total` counts the
  refreshes. See [A login of several steps](docs/AUTHENTICATION.md#a-login-of-several-steps).
- **A token's own expiry, and `relogin_on`.** A login whose answer says no
  lifetime keeps a token that is a JSON Web Token until its `exp` claim,
  before `ttl`; `relogin_on: [401, 403]` takes a `403`, or another `4xx`,
  for a token the target no longer takes, for every kind of login.
- **Clock placeholders in a static target's parameters.**
  `params: {param_day: "{{date@America/New_York}}"}` gives each static
  target of one collector its own day. See
  [Dates and times in a parameter](docs/STATIC-TARGETS.md#dates-and-times-in-a-parameter).
- **Two exporters under one member name are said.** Two exporters given one
  `--allocator.member`, or two hosts of one host name, were one member to
  the target allocator: both took its bundle and scraped its share, every
  target twice, and nothing said so. The allocator now logs it, marks the
  member on the status page and in `/v1/status`, counts it in
  `pue_allocator_members_same_name`, and tells both exporters, which log it
  too ([Members and allocation](docs/ALLOCATOR.md#members-and-allocation)).
- **Nine opt-in request types**, each written with the standard library
  alone, in no default build and not in the published image: build with
  `make build OPT_IN_REQUEST_TYPES=smtp,modbus,mqtt,websocket,ftp,imap,pop3,radius,whois`,
  or the image's `OPT_IN_REQUEST_TYPES` build argument, naming those you
  want. Together they add about 0.6 MB to the binary.
- **[`smtp`](docs/SMTP.md)** holds a mail server's session up to, and never
  including, the message: the greeting, the extensions `EHLO` lists,
  `STARTTLS`, a login with `PLAIN`, `LOGIN`, `CRAM-MD5`, `XOAUTH2` or
  `OAUTHBEARER` (Gmail with an app password or a refresh token, a
  Microsoft 365 service account with
  [its application's token](docs/SMTP.md#an-applications-own-token)), and
  the server's answers to
  `MAIL FROM` and `RCPT TO`, as a JSON document.
- **[`modbus`](docs/MODBUS.md)** reads holding and input registers, coils
  and discrete inputs over Modbus TCP, as numbers of the type and byte
  order each read names: `u16` to `f64`, strings and bits.
- **[`mqtt`](docs/MQTT.md)** subscribes to topics of an MQTT 3.1.1 broker
  and reads the retained messages and those published within a window.
  `persistent_session` has the broker queue what a scrape missed, and
  `keep_connection` keeps the connection between scrapes and answers with
  the last message of each topic.
- **[`websocket`](docs/WEBSOCKET.md)** connects to a `ws://` or `wss://`
  endpoint, optionally sends one message, and reads one message as a body
  for any decoder, or several as a JSON list.
- **[`ftp`](docs/FTP.md)** reads one file from an FTP server, over
  plaintext, explicit TLS (`ftpes://`) or FTPS, as `localfile` and
  `sshfile` read theirs.
- **[`$params`](docs/REQUESTS-PATH-PARAMETERS.md#in-expressions)**: a jq or yq expression
  reads the probe's parameters by name, as in
  `items: .queues[] | select(.name == $params.queue)`, so one collector
  answers for the queue, tenant or region each probe asks about.
- **[`labels_from`](docs/METRICS.md#labels-from-an-object)** gives a
  series a label for each key of an object the response holds, as
  `labels_from: .metadata.labels` does for a Kubernetes object's labels,
  where the names cannot be listed beforehand.
- **`response.yaml.documents: list`** reads a YAML body of several
  documents, such as a stream of manifests, as a list of them, where a
  second document was always refused.
- jq and yq expressions have the names of jq that the engine left out, so a
  [program written for jq](docs/METRICS.md#programs-written-for-jq)
  loads as it is: `debug`, `stderr`, `input_line_number`, `input_filename`,
  `toarray`, `have_literal_numbers`, `have_decnum`, and the formats
  `@base32` and `@base32d`.
- **[`imap`](docs/IMAP.md)**, an opt-in request type, logs in to a mail
  account and counts the messages, unread messages and size of its
  mailboxes, by name or by pattern, and its quota: a mailbox's numbers
  with a name and a password, and no API. Its
  [`counts`](docs/IMAP.md#counting-messages-by-a-search) count the
  messages that match a search, such as
  `UNANSWERED BEFORE {{date_imap:-1d}}`, `FLAGGED` or `FROM "{{param_sender}}"`,
  in a mailbox opened read-only, and with `oldest` say when the oldest of
  them arrived, for how long it has waited; no message's text is fetched.
  It logs in as `smtp` does: a Workspace account that takes OAuth alone
  with [`xoauth2`](docs/IMAP.md#gmail), the block an `smtp` collector
  takes.
- **[`pop3`](docs/POP3.md)**, an opt-in request type, logs in to a mailbox
  over POP3 and reads how many messages it holds and their size, and with
  `list` the size of the largest, with nothing fetched. It logs in by
  `USER` and `PASS`, `APOP`, or SASL `PLAIN`, `LOGIN`, `CRAM-MD5`,
  `XOAUTH2` or `OAUTHBEARER`, as [`auth`](docs/POP3.md#logging-in) names
  or the server offers.
- **[`radius`](docs/RADIUS.md)**, an opt-in request type, asks a RADIUS
  server to authenticate an account, with PAP or CHAP, or with
  `mode: status-server` whether it is alive, and reads whether the account
  was accepted, how long the reply took and how many times the request was
  sent. A rejected account is an answer, not a failure. Requests carry a
  Message-Authenticator, and a reply is taken only when the shared secret
  verifies it.
- **[`whois`](docs/WHOIS.md)**, an opt-in request type, reads a domain's
  registration from its registry's WHOIS server: when it expires, its
  registrar, status and name servers, with every line of the answer by its
  key. The registry is the one IANA names for the top-level domain, or
  `whois_server`. Cache it for hours: registries limit how often they are
  asked.
- **[`decoder.type: protobuf`](docs/DECODERS.md#protobuf-responses)**
  reads a body that is one protobuf message, described by `.proto` files
  or a descriptor set as a `grpc` request's are, and hands it to `jq`, `yq`
  or `python` as the JSON a `grpc` answer is. It is in every build that
  has the `grpc` request type.
- **[Secret stores](docs/AUTHENTICATION.md#secret-stores)**: a credential
  is read from HashiCorp Vault, Google Cloud Secret Manager or AWS Secrets
  Manager instead of a file, where a secret may not be written to disk.
  The stores are named in `secret_stores`, and any key that names a
  credential file takes a reference to one,
  `password_file: secret://vault-prod/secret/data/db#password`. A secret is
  kept in memory for `cache_ttl`, 5m, and used for `max_stale` more, 1h,
  while its store is down. Vault logs in with Kubernetes auth, a token or
  an AppRole; Google and AWS use the workload's own identity. Each store's
  requests, failures, stale reads and secrets kept are
  [self-metrics](docs/SELF-METRICS.md#secret-stores). No dependency is
  added.
- **[`transform.state: true`](docs/PYTHON.md#state-between-runs)** gives a
  Python script a dict, `state`, that is kept between its runs for a
  target, so a script can tell what changed since the last scrape: a
  counter's increase, a value seen before, when something was first seen.
  It is kept in memory, at most 64 KiB a script and target, lost at a
  restart and dropped when a reload removes the collector;
  `http_exporter_python_states` and its two companions say what
  is kept of a collector's states, and how many were dropped.
- A static target of an `smtp`, `imap` or `pop3` collector that logs in
  with a token names its own mailbox with `username` alone, so one
  application's token watches many mailboxes.
- The clock format `{{date_imap}}` writes a date as an IMAP search takes
  it, `9-Nov-2026`.
- A Python script reads the probe's parameters as
  [`params`](docs/REQUESTS-PATH-PARAMETERS.md#in-expressions), in a `python` transform and
  in a `pre_script`, as a jq expression reads `$params`.
- A script and a jq expression read when the scrape began and when the
  last one that succeeded did, as
  [`scrape_time` and `last_success`](docs/PYTHON.md#what-a-script-has) and
  `$scrape_time` and `$last_success`: the seconds since the last good
  scrape, or the age of what the target reports, without a clock of the
  script's own.
- `metric(...)` takes a `Decimal`, a `Fraction` or a numpy number as a
  value, a `datetime` with a time zone as a `timestamp`, and `bytes` as a
  label value.
- [`labels_from`](docs/METRICS.md#labels-from-an-object) works on a
  rule without `items` too, where its object's keys are labels of every
  series of the rule.
- jq's `debug` and `stderr` show their values in a
  [debug probe's report](docs/METRICS.md#programs-written-for-jq)
  and on the debug page, with the rule and the expression, so what an
  expression makes part of the way can be seen without rewriting the rule.
- The configuration guide says which unquoted YAML scalars read as numbers
  (`017` as 15, `1.10` as 1.1) and what to do about a label made of one.
- A [debug probe's report](docs/DEBUGGING.md#debug-probes) says what
  the transform took of memory beside its limit: what a `jq` or `yq`
  transform's expressions held at their most, and the most address space a
  Python script's worker has had. A limit is set from that.
- A Python script has `response.ok`, whether the status is a success, and
  [`log(message, level="info")`](docs/PYTHON.md#what-a-script-has), which
  writes a line of the exporter's log at `debug`, `info`, `warning` or
  `error`, where `print` is seen at debug level only. What a script
  logged before it failed is written with its failure, and the last 1,024
  characters of what it printed, in the failure's own line.
- **The last reload as a table.** The home page shows what the last reload
  changed as a table, a row for the collectors or static targets added,
  removed or changed, with how many and their names, where it wrote them
  all in one sentence.
- **[`sip`](docs/SIP.md), an opt-in request type**, asks a SIP server, a
  proxy or a PBX, whether it answers: one OPTIONS request over UDP, TCP or
  TLS, sent again over UDP while no response comes, with the status, how
  long it took and what the server says of itself as a JSON document. A
  response is an answer whatever its status, and a Digest challenge is
  answered with `username` and `password_file`, MD5 or SHA-256. Build it
  with `OPT_IN_REQUEST_TYPES=sip`; it adds no dependency.
- **[`amqp`](docs/AMQP.md), an opt-in request type**, asks an AMQP 0-9-1
  broker, such as RabbitMQ, how deep its queues are over the protocol
  itself, for a broker whose management API is closed: each queue named
  with its ready messages and its consumers, and what the broker says of
  itself, as a JSON document. A queue the broker does not have is
  `exists: false`, not a failure, and nothing is published, consumed or
  created. Build it with `OPT_IN_REQUEST_TYPES=amqp`; it adds no
  dependency.
- **[`nats`](docs/NATS.md), an opt-in request type**, asks a NATS server
  over the client protocol: its INFO, the round trip of a PING, and, with
  `jetstream: true`, the account's JetStream state and that of the
  `streams` and `consumers` named, as a JSON document. It logs in with a
  user and a password or a token, and turns to TLS when the server
  requires it or the target says `tls://`. Build it with
  `OPT_IN_REQUEST_TYPES=nats`; it adds no dependency.
- **[`decoder.type: influx`](docs/DECODERS.md#influxdb-line-protocol)**
  reads InfluxDB line protocol, as Telegraf writes it to a file, into a
  list of points for `jq`, `yq` and `python`: each with its measurement,
  its tags, its fields by their types and its timestamp.
- **[`value_map_file`](docs/METRICS.md#mapping-text-to-values-and-scaling-them)**
  reads a rule's or a label's value map from a YAML or JSON file, so a long
  table of codes and their names is written once and shared by rules;
  entries of the `value_map` beside it win, and an edit of the file reloads
  the configuration under `--config.watch`.
- **[A service account's login](docs/AUTHENTICATION.md#a-service-accounts-key)**:
  `login.type: jwt` signs a JWT with a private key, RSA, elliptic curve or
  Ed25519, or a Google service account's JSON key file, and exchanges it
  for a token. It opens Google's APIs, such as Sheets, Analytics and
  BigQuery, and GitHub Apps to an `http` collector.
- **[Signed requests](docs/AUTHENTICATION.md#signing-requests)**:
  `request.signature` signs each request of an `http` collector with an
  HMAC of a shared secret over a payload made of the request, its query,
  body, path or headers, sent in a header or a query parameter, as
  exchanges and payment APIs ask.
- **[AWS APIs](docs/AUTHENTICATION.md#signing-requests-for-aws)**:
  `request.aws_sigv4` signs each request of an `http` collector with AWS
  Signature Version 4, with the credentials the SDK's chain finds or a
  static access key, so a collector reads CloudWatch, SQS, Cost Explorer
  and the rest. In the builds that have `s3file`.

### Fixed

- The static targets status page could scroll sideways on a narrow
  screen though its table scrolls in a box of its own: the text a recent
  scrape's marks keep for screen readers, out of sight, sat beyond the
  page's edge. It now stays within the table's box.
- Allocator mode: a heartbeat made just after a bundle went in force, as
  the one a replica sends at once when it shuts down, named the generation
  before it, or none, so the Target Allocator's status could show a
  replica shutting down on a bundle it had left. A heartbeat now names the
  generation that answers probes.
- A `limits.max_script_memory` smaller than the Python interpreter itself
  holds, which one built from source can be at 40 MiB, failed every script
  with a `MemoryError` that named the limit alone. Each scrape now says
  what the interpreter holds and what to set, and a limit under what the
  bare interpreter holds is refused when the configuration loads.
- Target Allocator: an allocator run without `--web.token-file` took a
  heartbeat from any page open in a browser on its network, since a form
  posted from another site's page is a request like any other: such a page
  could add a member and name the address Prometheus is sent to for its
  probes. A heartbeat a browser marks as another site's is now answered
  `403`. The chart always sets a token, and is not affected
  ([API](docs/ALLOCATOR.md#api)).
- Chart: with `allocator.enabled` in a cluster whose pods have IPv6
  addresses, every exporter pod stopped at its start with
  `--allocator.advertise "fd00::12:8080" must be host:port`: the chart
  writes the flag from the pod's IP, which Kubernetes gives without
  brackets. The exporter now takes an IPv6 address written so.
- With `cache.stale_if_error` and `failure_backoff` together, a target that
  refused the credential, `401` or `403`, was answered for with the last
  good result after all: the refusal itself was not, but once the target
  was backed off from, the probes kept from it were, for as long as
  `stale_if_error` lasts, so a revoked token went on reading what it was
  given before. Those probes, and a static target's scrapes, now fail as
  the refusal did
  ([Serving the last good result](docs/RUNNING.md#serving-the-last-good-result-when-the-target-fails)).
- `denied_targets` and the default refusal of the cloud metadata service
  did not hold for an IPv4 address written as a NAT64 gateway reaches it:
  on an IPv6-only network with one, `64:ff9b::a00:1` reached `10.0.0.1`
  past `denied_targets: [10.0.0.0/8]`. An address in `64:ff9b::/96` is now
  refused when its IPv4 address is
  ([Restricting targets](docs/REQUESTS-CONNECTIONS.md#restricting-targets)).
- `sshexec`: a probe could make `..` a path component of an argument out of
  values that are none alone, `param_a=.` and `param_b=.` in
  `/srv/{{param_a}}{{param_b}}`, or `.` beside a dot the configuration
  wrote, and so name a file outside the directory the argument is written
  under. Such a probe is answered `400`, as one whose value is `..` is
  ([The command](docs/SSHEXEC.md#the-command)).
- `sshexec`: a command that wrote past the response limit under a forced
  command, which OpenSSH does not end, left its session open on the kept
  connection, one more at every scrape, until the host refused another
  session and every scrape of the host failed. Its connection is now
  retired, as at a deadline ([Limits](docs/SSHEXEC.md#limits)).
- A `json` or `steps` login a server refused by answering with what it was
  sent — a sign-in form with its fields filled in again, a body echoed —
  had the password in the exporter's log, and with `--web.debug=full` on
  the status page and in a debug report, when the answer named it
  otherwise than as a credential (`j_pw`, `value="..."`). The secrets a
  login reads from its files and the values its steps read are now masked
  wherever a refusal's answer repeats them
  ([When a login fails](docs/AUTHENTICATION.md#when-a-login-fails)).
- Target Allocator: with `--peers`, `/metrics` wrote the sample of
  `pue_allocator_is_leader` under the `# TYPE` line of
  `pue_allocator_leader`, so a parser that holds to the text format took
  both for series without a type. Each now stands under its own.
- Target Allocator: an exporter that refused a bundle kept reporting the
  refusal after the allocator's files were put back as they were, so the
  allocator's status showed the member up to date and refusing a bundle at
  once, for as long as nothing else changed; and it asked for the whole
  bundle again every few seconds instead of waiting for a change. The
  refusal now leaves its heartbeats as soon as the allocator serves the
  bundle it has in force
  ([Heartbeats](docs/ALLOCATOR.md#heartbeats)).
- A `sql` scrape that took from its pool a connection PostgreSQL had ended
  while it was idle — `idle_session_timeout`, `pg_terminate_backend` —
  failed with `SQLSTATE 57P05` or `57P01`, and with a timeout shorter than
  the scrape interval every other scrape did. The scrape now closes that
  connection and makes another
  ([Connections](docs/SQL.md#connections)).
- A pre-script that changed `data` through another name — the usual
  `for row in data["rows"]: row["cpu"] = ...`, `rows = data["rows"]` and
  then `rows.append(...)`, or a function of its own handed `data` — was
  refused at startup as one that produces no `data`, though it does. Such
  scripts now load
  ([Reshaping a response](docs/PYTHON.md#reshaping-a-response-instead-of-writing-a-python-transform)).
- A `sql` collector whose `database` had a placeholder default that is no
  database name, `{{param_db:a b}}`, loaded, and answered `400` to every
  probe that left the parameter out. It is refused when the configuration
  loads, as such a default is in every other place.
- A PostgreSQL `timetz` column reached the rules as text, `13:45:30+02`,
  where a time of day is its seconds since midnight, as a `time` column's
  was: the driver names the type by a number, which the exporter did not
  read.
- A panic where a fetch does part of its work on the side — the servers of
  an `ntp` scrape, the addresses of an `icmp` one, the ports of a `tcp`
  check, the requests of a `kubernetes` scrape, a file or a directory being
  read, a command run over SSH, a login, a gRPC reflection question — would
  end the exporter, with every token and every result it held. It now
  fails that scrape alone, answered `500` as any scrape that panicked is,
  and is logged with its stack.
- A `jq` or `yq` expression that built without end, such as a definition
  that calls itself, or a list of tens of millions, took memory until the
  kernel ended the exporter, and every collector's scrapes with it: the
  probe's time bounded how long it ran, and nothing how much it held. It is
  now stopped at [`limits.max_expression_memory`](docs/RUNNING.md#memory).
- A help text a Python script gave only a later series of a metric was
  left out, since a metric's help is written with its first series. Every
  series of the name now has it.
- A set, `bytes`, a date or a `Decimal` a script left in `data` or in
  `metrics` failed the scrape with the frames of Python's `json` module,
  which named nothing of the script's. It now fails in one line that names
  the kind and what to make of it.
- `metric(...)` given a whole number too large for a float failed with the
  interpreter's `OverflowError`; it now names the metric.

## chart 2.1.0

### What changed for you

- Deploys exporter 2.1.0: read its `### What changed for you` before
  upgrading. The image now carries every request type, and some label
  values a target's URL gave are now `<redacted>`, which makes new series.
- Chart: `Chart.yaml`'s description names every source the image reads, and
  the README no longer tells you to build an image of your own for the
  `s3file`, `redis`, `tcp`, `ldap` and `sshexec` collectors; its ICMP and
  SNMP collectors section shows the `podSecurityContext.sysctls` an `icmp`
  collector may need
  ([ICMP and SNMP collectors](charts/prometheus-universal-exporter/README.md#icmp-and-snmp-collectors)).

### New

- The chart's `preStop` and `allocator.preStop` set the exporter's and the
  allocator's container `lifecycle.preStop` hook, one of `exec`, `httpGet`
  and `sleep`; a sleep's seconds are added to the grace period the chart
  renders and requires. `allocator.terminationGracePeriodSeconds` sets the
  allocator pods' grace period, which must cover its peers' shutdown delay
  and its exit ([Shutting down](charts/prometheus-universal-exporter/README.md#shutting-down)).
- Chart: `kubernetesAccess.extraRules` adds RBAC rules of your own, with
  their verbs, to the exporter's Role or ClusterRole; `*` and the core
  group's secrets need `allowBroadExtraRules`
  ([Kubernetes collectors](charts/prometheus-universal-exporter/README.md#kubernetes-collectors)).
- The chart's `allocator.balanceFactor` sets the allocator's
  `--allocation.balance-factor`, from 1 to 10 with at most three decimals;
  empty keeps the allocator's 1.25
  ([chart README](charts/prometheus-universal-exporter/README.md)).
- The chart runs `allocator.replicas` allocator pods, 2 by default, with a
  discovery source too, as peers of the allocator's headless Service, rolled
  out one at a time, where it ran one pod and refused more.
- The chart's `allocator.heartbeatInterval` sets the allocator's
  `--heartbeat.interval`, and the allocator Deployment's `minReadySeconds`
  is `max(allocator.settle, 2m)` plus it, so a new allocator pod counts as
  available only once its first member list has formed and reached the
  exporter pods, also during a rollout that shortens the interval, whose
  old value the chart cannot know.

## exporter 2.1.0

### What changed for you

- The default build and the published image carry every request type:
  `s3file`, `redis`, `tcp`, `ldap` and `sshexec` are no longer opt-in, and
  the new `icmp` and `snmp` are in them too, so their collectors run on the
  image as it is, and a build that names one in `OPT_IN_REQUEST_TYPES` now
  fails, saying the type is in every build: leave the variable empty. The
  binary is some 7 MB larger, the AWS SDK's S3 client most of it; a build
  that must not carry a type leaves it out with `REQUEST_TYPES`
  ([Choosing request types at build time](docs/CONFIGURATION.md#choosing-request-types-at-build-time)).
- The static target file's `concurrency` slots are shared between its
  collectors: a collector whose targets hang can no longer hold every slot
  and leave the others' targets skipped. Beyond its share, `concurrency`
  divided by the collectors, a collector leaves a slot free for each other
  collector holding none, half the slots at most
  ([Static targets](docs/STATIC-TARGETS.md)).
- A `dns` collector asks its question with a client of its own rather than
  Go's resolver. A `SERVFAIL`, `REFUSED` or other response code is now the
  document's `rcode` rather than a failed scrape, so a rule that relied on
  the failure reads `.rcode`; `/etc/hosts` is no longer read, its names
  asked of the server like any other; and each answer has a `ttl`
  ([The question](docs/DNS.md#the-question)).
- A `kubernetes` collector lists its namespaces at once, four at a time,
  rather than one after another; the document keeps them in the order
  `namespaces` names them. Its requests, and the allocator's listings of
  EndpointSlices, carry the `User-Agent`
  `prometheus-universal-exporter/<version>` (`pue-allocator/<version>`)
  in place of Go's.
- A `kubernetes` collector of the core group's `secrets` is refused whole
  still, but loads with `metadata_only: true`
  ([Secrets](docs/KUBERNETES.md#secrets)).
- The debug page's series and OTLP tables sort text as the status pages'
  do, the numbers in it by their value and a letter's case no matter.
- A `sql` collector with `driver: sqlserver` runs its statement in a
  transaction that is rolled back after it, with `SET LOCK_TIMEOUT` set to
  the scrape's time left; one with `driver: mysql` sets
  `max_execution_time` (MySQL 5.7.8 and later) or `max_statement_time`
  (MariaDB 10.1.1 and later) to it, in its read-only transaction, after
  asking the server's version once on each connection. A statement that
  cannot run in a transaction, or that the server now ends at that limit,
  fails where it ran before; one the limit ends fails as the scrape's
  deadline ([Databases over SQL](docs/SQL.md#the-statement)).
- A label built from `$url`, the static targets endpoint's `target` label
  and the OTLP `target` attribute show `<redacted>` where they showed the
  value of a query parameter with `code`, `ticket`, `sid`, `otp` or `hmac`
  as a word of its name (`code`, `country_code`, `promo_code`, `user_sid`),
  and of a path parameter whose name reads as a credential's
  (`;jsessionid=`, `;sid=`, after `;` or `%3B`). A target or a URL with one
  makes a new series, and the old one goes stale: adjust the queries,
  recording rules and alerts that matched the old values. Where the query
  does not matter, keep a label to the path with
  `$url | split("?")[0] | split(";")[0]`
  ([Logging](docs/LOGGING.md#repeated-failures)).
- The status page writes a duration as Go does with every unit that is zero
  left out: an interval of `1m`, an age of `35m` and a threshold of `2h`
  where it wrote `1m0s`, `35m0s` and `2h0m0s`. The JSON keeps Go's form
  and its seconds ([Status page](docs/ENDPOINTS.md#status-page)).
- `pue-allocator --settle` takes at most `1h`, and the chart's
  `allocator.settle` fails rendering beyond it, where any duration was
  taken: the targets of a replica gone without a word stay with it,
  unscraped, for the settle time after its member TTL. An allocator started
  with a longer settle time exits 2; set `1h` or less
  ([Members and allocation](docs/ALLOCATOR.md#members-and-allocation)).
- The target allocator bounds each member's load at
  `--allocation.balance-factor`, 1.25 by default, times its fair share, and
  places static and probe targets in one pass: with a few targets a member,
  some that rendezvous hashing put on a member already over its bound go to
  another, and the targets of one shard key, static or probe, stay on one
  member. With many targets a member the bound seldom binds and nothing
  moves: a thousand over five members are placed as before, every one. Give
  `--allocation.balance-factor=10` for hashing alone, for up to 10 members
  ([Weights and capacity](docs/ALLOCATOR.md#weights-and-capacity)).
- A `collector_files` entry of the allocator's configuration that would
  match `allocation.yaml`, such as `a*.yaml`, is refused at load, as one
  matching `static-targets.yaml` is: the bundle may carry a file of that
  name. Narrow the entry, for example to a directory of collector files.

### New

- An `oauth2` login takes `grant_type: refresh_token` with a
  `refresh_token_file`: the exporter trades a user's refresh token for an
  access token, so the Gmail API and other Google and Microsoft APIs that
  act for a user can be scraped. `client_secret_file` is optional with it,
  for a public client, and a refresh token the endpoint rotates is used
  until the file changes
  ([A user's refresh token](docs/AUTHENTICATION.md#a-users-refresh-token)).
- An `snmp` request type reads SNMP agents, as snmp_exporter does:
  `get` reads objects one by one and `walk` walks tables whole, each by a
  name of the collector's and its numeric identifier, the columns of a
  table merged into rows by their index, with no MIB read. It speaks v1,
  v2c and v3, v3 with every security level, HMAC of MD5, SHA and SHA-2,
  and DES, AES-128 and both ways of AES-192 and AES-256, and needs nothing
  outside the standard library. `request_timeout` and `retries` set how
  long each request waits and how many times it is sent again, and a
  static target may set its own, beside its own community or v3 user
  ([SNMP agents](docs/SNMP.md)).
- A `tcp` collector checks that a port takes a connection with
  `connect_only: true`: it dials, makes the TLS handshake with a `tls`
  block, and closes, sending and reading nothing, and answers a JSON
  document of `open`, the address reached and how long the connection and
  the handshake took. A port that refuses, does not answer within
  `connect_timeout` or fails the handshake is `"open": false` with the
  reason, not a failed scrape, so the series is 0 or 1
  ([Checking that a port is open](docs/TCP.md#checking-that-a-port-is-open)).
- With `ports: [22, 443, 5432]` such a collector dials each port of the
  target's host at once, so one target covers a host; docs/TCP.md shows it
  beside an `icmp` ping of the same host
  ([Several ports of a host](docs/TCP.md#several-ports-of-a-host)).
- docs/KUBERNETES.md has an example of each node's conditions, disk
  pressure among them, and its allocatable against its capacity
  ([Examples](docs/KUBERNETES.md#examples)).
- docs/GRPC.md shows the health service's `List`, every service's status in
  one call, built in as `Check` is
  ([Health checks](docs/GRPC.md#health-checks)).
- An `ldap` collector binds as its TLS client certificate with
  `sasl_external: true` (SASL EXTERNAL), with no password file
  ([A client certificate](docs/LDAP.md#a-client-certificate)).
- An `s3file` collector's `checksums` sets how an object's checksum is
  checked: `when_present`, the default, `required` or `off`
  ([Checksums](docs/S3FILE.md#checksums)).
- A `dns` collector asks for a name's DNSSEC signatures, `record_type:
  RRSIG`, each with its expiry and the seconds it has left, and asks over
  TLS with `transport: tls` (RFC 7858)
  ([DNSSEC signatures](docs/DNS.md#dnssec-signatures),
  [DNS over TLS](docs/DNS.md#dns-over-tls)).
- Exported traces time the connections of `tcp`, `tlscert`, `ldap`,
  `redis`, `sshexec`, `sshfile` and `grpc` requests, as an http request's
  are: `connection.dns`, `connection.connect` and `connection.tls`, or
  `connection.handshake` for SSH, under the request's span
  ([Traces of slow requests](docs/OTLP.md#traces-of-slow-requests)).
- A `dns` collector answers each record's TTL, the response code as
  `rcode`, the answer's AA, RA and AD bits, and records of `SOA`, `CAA` and
  `DNSKEY` ([The document](docs/DNS.md#the-document)).
- A `grpc` collector calls a server streaming method with
  `stream_messages`, reading its stream until the server ends it or that many
  messages have come, the health service's `Watch` among them
  ([Server streaming](docs/GRPC.md#server-streaming)).
- A `redis` collector reads the primary a Sentinel names with `sentinel`:
  its target is the Sentinel, asked which server is the primary of
  `sentinel.master` now, and the document's `sentinel` holds what the
  Sentinel knows of it, its flags, replicas and quorum
  ([Sentinel](docs/REDIS.md#sentinel)).
- A `tcp` collector speaks a conversation with `steps`, each a `send` and
  the `until` its answer matches, as SMTP's `EHLO` then `QUIT`
  ([A conversation](docs/TCP.md#a-conversation)).
- An `ldap` collector follows an attribute answered in ranges, as Active
  Directory answers a large group's `member;range=0-1499`, and holds every
  value under `member`.
- An `ntp` collector sends a server `samples` requests, `sample_interval`
  apart, and answers the one of the least delay with the jitter of their
  offsets; a target may name several servers by commas, compared by the
  median and spread of their offsets
  ([Several samples](docs/NTP.md#several-samples),
  [Several servers](docs/NTP.md#several-servers)).
- An `icmp` collector pings every address of a name with `all_addresses`,
  each in the document's `addresses` and the top of all of them together
  ([Every address](docs/ICMP.md#every-address)).
- A `tlscert` collector's document has `ocsp`, the OCSP response the server
  stapled: its status, `good`, `revoked` or `unknown`, whether the issuer
  signed it for the certificate, its updates, and a revocation's time and
  reason ([The document](docs/TLSCERT.md#the-document)).
- A `sql` collector runs several statements with `statements`, each with its
  name, its statement and its own `args` and `arg_types`, in order on one
  connection; the document holds each one's rows under its name
  ([Several statements](docs/SQL.md#several-statements)).
- `kubernetes` collectors ask the nodes' kubelets for their Summary API
  with `kubelet: stats/summary`: what each pod, container and volume uses
  of CPU, memory and file systems, ephemeral storage among them, directly
  or with `kubelet_via_api_server` through the API server, the nodes whose
  kubelet answered none in the document's `failed`. The chart's
  `kubernetesAccess.kubelet` grants `get` on `nodes/stats` or `nodes/proxy`
  ([Kubelet statistics](docs/KUBERNETES.md#kubelet-statistics)).
- `metadata_only: true` lists the objects' metadata alone, a
  `PartialObjectMetadataList`, kubectl's last-applied annotation taken out
  ([Metadata alone](docs/KUBERNETES.md#metadata-alone)).
- `parse_quantity`, in jq, yq and Python, reads a Kubernetes quantity in its
  base unit: `250m` is 0.25, `2Gi` 2147483648
  ([Value-parsing helpers](docs/METRICS.md#value-parsing-helpers)).
- A `kubernetes` collector's page answered `429 Too Many Requests` is asked
  for again, up to three times, after the wait its `Retry-After` asks for,
  within the scrape's time; a listing whose `continue` token expired goes
  on with the token the `410` carries, or starts over once.
- An exported trace's `kubernetes` request spans have the DNS, connect, TLS
  and first-byte phases under them, as an HTTP request's do.
- A trace's HTTP request span has its phases under it: `http.first_byte`,
  and within it `http.dns`, `http.connect` and `http.tls`, the times
  `$timings` measures ([Traces of slow requests](docs/OTLP.md#traces-of-slow-requests)).
- A `sql` collector's `statement_file` names a file holding its statement,
  read when the configuration loads and at each reload, an edit of it
  reloading with `--config.watch`; a file that is no statement file is
  refused, saying why ([A statement in a file](docs/SQL.md#a-statement-in-a-file)).
- A `sql` collector's `arg_types` binds each of its `args` as `text`, `int`,
  `float` or `bool`, for a statement that takes no text there, such as
  `LIMIT ?` on MySQL before 8.0.22; a value not of its type is refused when the
  configuration or the static target file loads, or answered `400`
  ([Typed args](docs/SQL.md#typed-args)).
- The exporter's and the allocator's pages show an outline on what the
  keyboard focuses, give search boxes and selects a border that can be seen
  (3:1), tell a screen reader each ✓ ✗ strip as its counts and its latest
  result, and announce a filter's count of the rows it keeps
  ([Endpoints](docs/ENDPOINTS.md)).
- The exporter's status page and the allocator's pages show each moment in
  the browser's time, with UTC and how long ago in its tooltip; without
  JavaScript they show UTC as before ([Endpoints](docs/ENDPOINTS.md)).
- An exporter in allocator mode says its `--web.static-targets-path` in its
  heartbeats, and a member's view on the allocator's page links the
  member's own status page and, of each static target it owns or keeps
  draining, the series it serves of it
  ([A member's targets](docs/ALLOCATOR.md#a-members-targets)).
- The allocator's page has a view of each `discovered_targets` entry,
  `/?entry=<name>`, as a probe job has: its sources, how its targets are
  spread over the members and which member owns each, linked from the static
  targets table and the discovery sources' Feeds column; `/v1/status?entry=`
  serves it as JSON
  ([A discovered_targets entry's targets](docs/ALLOCATOR.md#a-discovered_targets-entrys-targets)).
- With `--web.debug=full`, a recent probe on the status page links its
  debug report, the probe sent again with `&debug=true`, when the page shows
  it as it was sent ([Recent probes](docs/ENDPOINTS.md#recent-probes)).
- On the status page each static target's collector links its section of
  the collectors page, and in allocator mode the page names the member,
  linked to the allocator's view of it, the bundle in force and since when,
  and when the allocator was last heard from; the JSON has them as
  `allocator` ([Status page](docs/STATIC-TARGETS.md#status-page)).
- The status page's static targets table sorts by a column's heading and
  has a filter of name, collector, target, labels or result, kept through a
  refresh ([Status page](docs/STATIC-TARGETS.md#status-page)).
- Each static target's row on the status page has a strip of its last 10
  scrapes, ✓ ✗ ~ …, as the recent probes have, and the JSON has them as
  `recent` ([Status page](docs/STATIC-TARGETS.md#status-page)).
- The allocator's status page tells static targets from probe targets: it
  says what each kind is and how many of each the files write and the
  sources found, groups the members table's columns under the two kinds in
  the bars' colours, adds a static targets table, of the written targets
  and each `discovered_targets` entry, beside the probe jobs table, and
  says which kind each discovery source feeds
  ([Status page](docs/ALLOCATOR.md#status-page)).
- On the status page a scraped static target's name links to its own
  series, `/static-targets?targets=<name>`, and with `--web.debug=full` a
  *debug* link beside it scrapes it once now and reports each stage
  ([Status page](docs/STATIC-TARGETS.md#status-page)).
- The `tcp` type speaks UDP (`udp: true`: one datagram sent, the
  first back is the answer) and over a Unix socket (`unix_socket`, as an
  `http` collector's), and binary protocols: `send_hex` writes the request's
  bytes, and `answer_bytes` ends an answer of a known length, as Modbus
  TCP's ([Text protocols over TCP](docs/TCP.md#over-udp)).
- An `http` collector speaks FastCGI with `request.fastcgi`, to a port or
  a `unix_socket`, so PHP-FPM's status and ping pages, which PHP-FPM serves
  over FastCGI alone, are read as any HTTP answer
  ([FastCGI](docs/REQUESTS-CONNECTIONS.md#fastcgi)).
- An `icmp` request type pings a host on an unprivileged ICMP
  socket, as `ping` does, and answers how many echoes came back, the loss
  and the round trips as a JSON document; a host that answers nothing is a
  loss of 1, not a failed scrape ([Ping over ICMP](docs/ICMP.md)).
- `decoder.type: binary` reads a binary answer by the layout of
  `response.binary`, integers, floats, strings and lists of them, into a
  document jq, yq and Python read by the fields' names
  ([Binary answers](docs/DECODERS.md#binary-answers)).
- Weighted allocation: a target's `weight`, a static target file's or a
  probe targets file's `default_weight`, a `discovered_targets` entry's or
  a probe job's `weight`, and `weight_label`, a discovery label whose value
  is a discovered target's own weight, say what each target takes of a
  replica, and the exporter's `--allocator.capacity`, from 0.1 to 100, what
  a replica takes against the others; the allocator places the targets by
  weighted rendezvous hashing with bounded loads, so each member's weight
  follows its capacity. A discovered weight that is no weight falls back on
  its owner's, logged once and counted in
  `pue_allocator_weight_label_fallbacks_total`, and one that moves less
  than 20% is ignored. Every weight is 1 and every capacity 1 unless set
  ([Weights and capacity](docs/ALLOCATOR.md#weights-and-capacity)). The
  exporter refuses a static target file with the weights, naming the
  allocator, as it does `discovered_targets`.
- `pue-allocator --allocation.balance-factor`, from 1 to 10, 1.25 by
  default: how far above its fair share of the weight a member's load may
  go. A factor other than the default travels in every bundle, so instances
  of different factors serve different generations
  ([Weights and capacity](docs/ALLOCATOR.md#weights-and-capacity)).
- The allocator's `/metrics` has `pue_allocator_assigned_weight`,
  `pue_allocator_member_capacity`, `pue_allocator_member_load_ratio` and
  `pue_allocator_overloaded_members`, the members a unit too heavy for
  any member's room puts over their bound, not those a whole unit puts a
  little over it, and `/v1/status` each member's
  capacity, weight, fair share and load ratio, each job's and target's
  weight, and the units heavier than a fair share, which are also logged
  once ([Metrics](docs/ALLOCATOR.md#metrics)).
- The allocator's status page shows each member's capacity, and in the
  Targets table its weight, the weight it keeps draining, its fair share
  and a bar of its weight with its fair share marked, the overloaded
  members marked and the units heavier than a fair share named in a
  warning; the probe jobs table, a member's view and a job's view give each
  job's and each target's weight, and the discovery sources table how many
  weights fell back ([Status page](docs/ALLOCATOR.md#status-page)).
- `request.ip_family` on an `http` or `graphite` collector chooses the
  address family its requests connect over, as blackbox_exporter's
  `preferred_ip_protocol` and `ip_protocol_fallback` do: `ip4` or `ip6`
  alone, failing when the target has no address of it, or `prefer_ip4` or
  `prefer_ip6` first and the other after, the first given half of the
  time left so that one that never answers leaves the other its half of
  the same probe. Left out, either family, as
  before. A probe parameter and a static target set it too; it is refused
  beside a `unix_socket` or a proxy, which chooses the family itself
  ([Address families](docs/REQUESTS-CONNECTIONS.md#address-families)).
- jq and yq rules of `http` and `graphite` collectors read `$http_version`,
  the version of HTTP the answer came in, `"1.0"`, `"1.1"` or `"2"`, and
  `$remote_ip`, the IP address the request's connection was made to, `null`
  through a proxy or over a Unix socket; a Python script has them as
  `response.http_version` and `response.remote_ip`, and a debug report
  shows them after `$redirects`. The uptime example and recipe answer
  `site_http_version` and `site_ip_protocol`, blackbox_exporter's
  `probe_http_version` and `probe_ip_protocol`
  ([Timings, TLS and the final URL](docs/REQUESTS-RETRIES.md#timings-tls-and-the-final-url)).
- [WebSocket endpoints](docs/REQUESTS-RETRIES.md#websocket-endpoints): the uptime
  recipe checks a WebSocket endpoint's handshake with an `http` collector,
  its request carrying the upgrade's headers and a rule comparing the
  `Sec-WebSocket-Accept` it answers with.
- Allocator instances with a discovery source run side by side as peers:
  `pue-allocator --peers` names every instance, itself included, a name
  resolving to all of them or a list, and `--peers.self` the instance's own
  address. The live instance of the lowest address leads and alone asks the
  discovery sources; the others fetch what it found every 2 seconds, beside
  their checks of the leader so a leader that hangs while it answers does
  not hold them up, and serve the same bundles and targets, and when it
  goes, telling the others for 3 seconds before it stops, the next instance
  leads at once from the targets it took last, and after three failed
  checks when it stops answering. `--peers.check-interval` (2s, from 500ms
  to 1m), `--peers.check-timeout` (1s, below the interval),
  `--peers.failure-threshold` (3, from 1 to 20) and
  `--peers.snapshot-timeout` (30s, up to 5m) set those timings, which the
  status page and `/v1/status` show; the chart sets them from
  `allocator.peerCheckInterval`, `allocator.peerCheckTimeout`,
  `allocator.peerFailureThreshold` and `allocator.peerSnapshotTimeout`,
  refused without a discovery source, and gives the allocator's pods a
  grace period that covers the wait at their stop. New metrics say which
  instance leads, which instances are up (`pue_allocator_peer_up{peer}`) and
  how long a follower has not held the leader's targets ([Instances with
  discovery](docs/ALLOCATOR.md#instances-with-discovery)).
- `pue-allocator` serves a status page at `/`: the instance, its peers and the
  leader, the members and their bundles, how the targets are spread over
  the members, with the average and the imbalance, a table of the probe
  jobs, each with its targets, the members it is routed among, the fewest,
  average and most a member has, the imbalance, marked where the most is
  further above the average than hashing puts targets by chance, and its
  discovery sources, sortable by any column and with a filter box, and
  the discovery sources, refreshing itself as the exporter's status page
  does and writing a duration as it does, `1m` and `1h30s`; and the same
  as JSON at `/v1/status`. Each member links to its own
  view, `/?member=<id>` and `/v1/status?member=<id>`: the static targets it
  owns and drains, with where they moved, and the probe targets routed to
  it by job, credentials withheld, with a filter box and at most 1000
  targets a list ([A member's targets](docs/ALLOCATOR.md#a-members-targets)).
  Each probe job links to its own view, `/?job=<name>` and
  `/v1/status?job=<name>`: its collector, labels, params (credentials
  withheld) and sources, the targets each member has with a bar, and each
  target with the member it is routed to and its labels, its source
  labels (`__meta_…`) left out unless *Show source labels* (`?meta=1`) asks
  for them, filtered and bounded as a member's ([A probe job's
  targets](docs/ALLOCATOR.md#a-probe-jobs-targets)). A
  browser gives `--web.token-file`'s token as the password of Basic auth,
  which the page, `/v1/status` and `/metrics` take beside the bearer token
  ([Status page](docs/ALLOCATOR.md#status-page)).
- `pue-allocator --discovery.refresh-interval`: how often a discovery source
  that sets no `refresh_interval` is asked, whatever its kind, from 1s to
  24h; left out, each kind keeps its own default. The chart sets it from
  `allocator.discoveryRefreshInterval`, and the allocator's
  `--config.watch-interval`, now at most 24h too, from the new
  `allocator.configWatchInterval`, refusing at rendering a value over 24h.
  The status page shows how often the input files are read, the settle
  time and each source's interval, on a follower the leader's, who asks it,
  and the allocator docs list every delay
  between a change and the exporters with the setting of each ([How fast
  changes reach the
  exporters](docs/ALLOCATOR.md#how-fast-changes-reach-the-exporters)).
- `pue-allocator --peers.leader-only`: only the leader serves the whole of
  `/metrics` and of the status page, and the other instances the peers'
  metrics and their own peer state alone, so a Prometheus scraping every
  instance has one instance's series of the allocation; the chart's
  `allocator.leaderOnly` sets it with a discovery source
  ([Leader-only metrics](docs/ALLOCATOR.md#leader-only-metrics)).
- `pue-allocator --heartbeat.interval`, 10s by default, from 1s to 2m: how
  often the replicas heartbeat, which the allocator says in every heartbeat
  answer (`heartbeat_interval_seconds`) and the exporter heartbeats at from
  its next heartbeat on, the shortest when instances of the allocator
  differ; a member is dropped after three intervals, where the interval was
  fixed at 10s and the member TTL at 30s. The exporter heartbeats each
  instance on a schedule of its own, giving up on a heartbeat after 5s or
  the interval when that is shorter, so an instance that hangs makes the
  replica late to no other, and looks up the instances' addresses at the
  interval in force, a new one taking effect at once. Each heartbeat says
  the longest interval the instances the replica finds said
  (`interval_seconds`), once one has said one, each instance told apart by
  the name its answer carries (`instance`), so instances answering one
  address in turn keep their own say; an instance's first member list waits
  the longest any says after the first heartbeat it hears, so an instance
  started with a shorter interval than the instances before it hears the
  replicas on the old interval first, also when the lookups find it late
  and when the first it hears started after it. The
  status page shows both and marks a member whose heartbeat is overdue
  ([Members and allocation](docs/ALLOCATOR.md#members-and-allocation)).

### Fixed

- `--dry-run` read the `tls` files of an `http` or `graphite` static
  target's own block, but not those of the collector's block, nor of a
  login's own `tls`. It now reads them too, and warns of one a request or a
  login would fail on ([Dry run](docs/DEBUGGING.md#dry-run)).
- A pagination `next`, `items` or login `token` / `expires_in` jq
  expression that never ended, or gave values without end, held its trip,
  its slots and a CPU for ever; it now ends at the trip's (or login's)
  deadline, and is refused at its second value.
- An exporter in allocator mode whose lookup of the allocator's addresses
  failed sent no heartbeat until one succeeded, and fell out of the member
  list after the member TTL though every instance was up. It now heartbeats the
  addresses it resolved to last
  ([Members and allocation](docs/ALLOCATOR.md#members-and-allocation)).
- `pue-allocator` logged an `http_sd` source's failure, and refused a
  `url` that is not an `http` or `https` URL, with the URL as written, a
  token in its query, `?access_token=…`, shown in clear. The values of query
  parameters whose names read as credentials' are now masked there, as a
  target is in a log line, and on the new status page; a `url` that is no
  URL at all is no longer shown ([Sources](docs/ALLOCATOR.md#sources)).
- `$url`, a target in a log line, the static targets endpoint's `target`
  label, the OTLP `target` attribute, a debug report and an error showed a
  session id in the URL's path, `/app;jsessionid=…`, and OAuth's `code` and
  CAS's `ticket` in its query, which the redirect back from a login carries.
  The value of a path parameter whose name reads as a credential's is now
  masked, `/app;jsessionid=<redacted>`, after an escaped `;`, `%3B`, too,
  and `code`, `ticket`, `sid`, `hmac` and `otp` are credentials' names, each
  as a whole word: `code` and `ticket` of a query or path parameter alone, a
  URL's in a logged body among them, the others of a header and a field in a
  logged body too. A query parameter of a country's or a promotion's code,
  `country_code`, is masked as well
  ([Logging](docs/LOGGING.md#repeated-failures)). A debug report and the
  debug page showed a redirect's `Location`, and `Content-Location`,
  `Refresh` and `Link`, as they came; their URL is now masked as a request
  line's is ([Debug probes](docs/DEBUGGING.md#debug-probes)).
- An answer `101 Switching Protocols`, as a WebSocket endpoint gives an
  `http` collector that asks for the upgrade, had what followed it on the
  connection, the WebSocket's frames, read as its body until the probe's
  deadline, which failed the probe. It is now the status and the headers
  alone, and its connection is closed at once.

## exporter 2.0.0

### What changed for you

- The self-metrics have a histogram more of each collector, always:
  `http_exporter_probe_duration_seconds{collector,kind}`, 16 more lines of
  the text format a collector, and 16 more for one a static target names.
- A Prometheus that asks for its protobuf format first, as it does when it
  scrapes native histograms, gets the self-metrics in protobuf, with
  `http_exporter_collector_scrape_duration_seconds` carrying native buckets
  beside its classic ones; it got OpenMetrics before. Every other scraper
  gets what it got. `web.self_metrics.native_histograms: false` answers it in
  OpenMetrics again.
- Fewer Python workers stay idle, for less long: after a burst of scrapes one
  worker of each collector's script stays idle, rather than four, and an idle
  worker stops after two minutes unused, rather than five. Each is a CPython
  process of about 11 MB, 17 MB with lxml, so ten Python collectors keep
  about 110 to 170 MB in idle workers rather than 440 to 680 MB. Two minutes
  is twice a scrape interval of a minute, so a collector scraped every minute
  or more often still keeps its worker warm. `--python.max-idle-workers` and
  `--python.idle-timeout` bring the old behaviour back (`4` and `5m`).
- The `go_` and `process_` resource metrics are published on the
  self-metrics endpoint by default: reading them no longer stops the world,
  because the memory statistics now come from `runtime/metrics` and the
  garbage collection pauses from `runtime/debug.ReadGCStats` instead of
  `runtime.ReadMemStats`. Set `web.self_metrics.resource_metrics_enabled:
  false` to leave them out. `go_gc_duration_seconds` now carries the
  quantiles 0, 0.25, 0.5, 0.75 and 1 beside its `_sum` and `_count`, as in
  client_golang. The series names, types and help texts are as before.
- The JSON schemas refuse more of what the exporter refuses, so an editor now
  marks it: durations and sizes under the exporter's least (`script_timeout`
  under 1ms, `max_script_memory` under 32MiB, intervals under 1s, a zero
  `failure_backoff` duration), a client certificate without its key or a key
  without its certificate, two credentials in one request, a pagination key of
  another paging type, `grpc` descriptor files beside the wrong source, and a
  `python` transform without a `script`.
- A key that takes one of a few words takes them only as the schemas write
  them: `request.type`, `transform.type`, `decoder.type`, the
  `error_handling` policies and a rule's `error_mode`,
  `request.pagination.type`, `request.descriptors` and `response.graphite`'s
  `value` and `invalid_lines` in lower case and without blanks around them
  (`log`, not `LOG`; `type: http`, not `HTTP`), and `request.method` in upper
  case or lower case (`GET` or `get`, not `Get`). A configuration that writes
  one otherwise is refused, naming the words taken: write them in lower case.
  The static target file's schema now takes a `method` in lower case, as the
  exporter does.
- An entry of `accept_status` or `retry.statuses` written in quotes is taken
  only as the schemas take it: a status's three digits (`"503"`) or a class
  (`"5xx"`). Text with a sign, leading zeros or blanks, such as `"+503"`,
  `"0503"` or `" 503 "`, is refused when the configuration loads; write
  `503`. An unquoted number is read as before.
- The schemas refuse an entry of a `grpc` collector's or target's
  `retry.codes` and `accept_codes` that names no gRPC status code, or `OK`,
  as the exporter does, so an editor now marks it.
- `starttls` on an `ldap` collector is refused as a key `ldap` does not take,
  pointing to `start_tls: true`; `start_tls` on a `tcp` or `tlscert` collector
  points to `starttls` and its protocols.
- The image declares a `HEALTHCHECK`, so Docker shows the container
  `healthy` while the exporter is ready. A container started with another
  `--web.listen-address` needs `--health-cmd` with it, and the target
  allocator run from the image needs `--no-healthcheck`.
- The debug page calls the collector written on it the playground, and runs
  only when *Run* is pressed: *Run as you type* is gone. *Probe a target*
  probes through the configured collector chosen, or, with the playground,
  through the one it was copied from with *Edit a copy*; the *Fetch through*
  list is gone, and a playground copied from none cannot fetch. *Scrape a
  static target* is a list of the static targets of that same collector,
  each shown with its address, credentials withheld, in place of a name to
  type, and follows reloads; `/debug?static_target=<name>` chooses the
  target and its collector. The pasted body starts empty with a configured
  collector, the example's answer only with the example.
- The exporter's pages show the project's logo as their browser-tab icon.
- The status page shows a long error — and a long target, labels or probe
  parameters — as its first 160 characters or three lines with *Show all*,
  which opens the whole text in a box over the page; the page does not
  refresh while the box is open. On the debug page *Run* stands level with
  the timeout box beside it, and the status page's Refresh button and
  auto-refresh selector are one height, centred on one line.
- A `SIGTERM` or `SIGINT` no longer waits for the static target scrapes in
  flight: they are cut short at once, logging nothing above `debug`, so a
  target that does not answer no longer holds Ctrl-C up for all of
  `--web.shutdown-timeout`. The last OTLP export goes without what those
  scrapes would have queued. Probes in progress are still waited for, and the
  log now says how many, for how long at most, what is still awaited every 5
  seconds, and what it gave up on when the timeout runs out. A second signal
  logs `second signal: exiting now, …` before the process ends by it, as
  before. The line the shutdown begins with now reads
  `shutting down: waiting for 1 probe in progress, at most 15s; …`, or
  `shutting down: no probes in progress; exiting`.
- The debug page no longer keeps the playground, its body or the collector
  it was copied from in the browser between visits. A collector run on what
  another collector fetches, through `request_from` or a static target,
  must now be of that collector's request type (`400` otherwise), where it
  had to be an `http` collector before.
- The debug page's *Test the metrics endpoint*, *Test the logs endpoint* and
  *Test the traces endpoint* are in a panel of their own below *Output*,
  *OTLP endpoints*, there before anything has run, rather than at the
  bottom of the *OTLP* tab.
- The OTLP export writes `aggregationTemporality` as the number `2` where it
  wrote the name `AGGREGATION_TEMPORALITY_CUMULATIVE`: the OTLP/JSON encoding
  requires an enum's number, which every receiver accepts. A receiver or a
  test that matched the request body's text sees the number now.

### New

- jq and yq rules of `http` and `graphite` collectors read `$timings`, how
  long the request's phases took in seconds — `dns`, `connect`, `tls`,
  `first_byte` and `total` — measured on the request that was answered,
  with `null` for a phase it did not have, such as the handshake over plain
  HTTP or the connection a kept one spared; a Python script has the same as
  `response.timings`, and a debug probe's report shows it under the status.
  Every jq and yq program has the variable, `null` for other request types
  ([Timings, TLS and the final URL](docs/REQUESTS-RETRIES.md#timings-tls-and-the-final-url)).
- jq and yq rules of `http` and `graphite` collectors read `$tls`, the TLS
  connection the answer came on — `tls_version`, `cipher_suite`, `server_name`,
  `verified`, and the target certificate's `not_before`, `not_after`,
  `subject_cn` and `issuer_cn` — so an uptime check alerts on the
  certificate's expiry without a `tlscert` collector beside it; `null` over
  plain HTTP. A Python script has it as `response.tls`
  ([Timings, TLS and the final URL](docs/REQUESTS-RETRIES.md#timings-tls-and-the-final-url)).
- [Uptime probes](docs/REQUESTS-RETRIES.md#uptime-probes) puts an uptime check of
  HTTP and HTTPS sites together, as blackbox_exporter's `http` prober makes
  it: one collector, shipped as `configs/config.uptime.example.yaml`, the
  Prometheus job, what each series means, and a table of blackbox_exporter's
  series with what answers each here. The collector connects anew on every
  probe (`new_connection`), so a site's new address or a certificate that
  no longer verifies is seen at once, as blackbox_exporter sees it.
- `request.new_connection: true` on an `http` or `graphite` collector sends
  every request — each retry and each followed redirect too — on a
  connection of its own, closed after its answer, so each looks the name up,
  connects and verifies the certificate the target serves now, and
  `$timings` has its lookup, connection and handshake; a probe parameter and
  a static target set it too
  ([Connections](docs/REQUESTS-CONNECTIONS.md#connections)).
- jq and yq rules of `http` and `graphite` collectors read `$url`, where the
  request went after its redirects, without its userinfo and with credential
  query values `<redacted>` as a target in a log line, and `$redirects`, how
  many redirects were followed; a Python script has them as `response.url`
  and `response.redirects`
  ([Timings, TLS and the final URL](docs/REQUESTS-RETRIES.md#timings-tls-and-the-final-url)).
- `report_failures: true` on a collector answers every probe of it `200`
  with an exposition, never `502`: `http_exporter_probe_success` 1 or 0,
  `http_exporter_probe_elapsed_seconds`, and on a failure
  `http_exporter_probe_failed_stage{stage}` naming the stage, `panic` for a
  probe that panicked, with nothing of the error. With `method: HEAD`, `accept_status: [any]` and
  `decoder.type: none` it is an uptime check that alerts on a value, as
  blackbox_exporter's `probe_success`. Failures are logged and counted in
  the self-metrics as before, and a probe `error_handling` carried on past
  a failed stage is one: counted no success, shown failed on the status
  page, answered by `cache.stale_if_error`'s last good result and traced
  as failed, where without the key it is a success; a failed probe's trace
  has the stage as its `error.type`, not a status; static targets, which have
  `http_exporter_target_up`, are not changed
  ([Reporting failed probes as metrics](docs/FAILURES.md#reporting-failed-probes-as-metrics)).
- `decoder.type: none` reads no body: jq and yq rules read `null` with
  `$status` and `$headers`, and a Python script's `data` is `None`, so an
  uptime check with `method: HEAD` no longer reads an empty or HTML body as
  YAML to get at the status, and a body that is no document fails nothing.
  A `regex`, `csv`, `css`, `xpath` or `prometheus` transform, and
  `response.charset`, are refused beside it
  ([No decoder](docs/DECODERS.md#no-decoder)).
- `request.accept_status: [any]` accepts every status from 100 to 599, so
  an uptime check decodes whatever the target answers and its rules compare
  `$status`, instead of listing `["1xx", "2xx", "3xx", "4xx", "5xx"]`; it is
  written alone, and `retry.statuses` with entries is refused beside it,
  since an accepted status is not retried
  ([Accepting other statuses](docs/REQUESTS-RETRIES.md#accepting-other-statuses)).
- With `otlp.traces`, the request spans of dns, sql, grpc, ntp, ldap,
  tlscert, redis, sshfile and s3file collectors tell how the request ended
  in attributes the exporter works out of the answer, never the target's
  text: the record type and the records' count, the rows and columns
  returned (`db.response.returned_rows`) and whether the connection was
  kept, `rpc.grpc.status_code`, the stratum, offset and delay, the LDAP
  result code and a page's entries, the TLS version, cipher and leaf's
  expiry (`tls.protocol.version`, `tls.cipher`, `tls.server.not_after`)
  with the certificates' count and whether they verified, a Redis reply's
  type and size, and the files or objects read and their bytes
  ([Traces of slow requests](docs/OTLP.md#traces-of-slow-requests)).
- `otlp.traces.propagate: true` sends a kubernetes collector's requests to
  the API server the `traceparent` and `tracestate` an HTTP target's
  request carries, so an API server traced with `APIServerTracing` makes
  its spans of the listing children of the exporter's.
- `http_exporter_probe_duration_seconds`, a histogram of every collector's
  probe durations (`kind="probe"`) and static target scrape durations
  (`kind="static"`, for a collector a static target names), as
  `http_exporter_scrape_duration_seconds` measures them, cache hits and
  shared probes included, published with or without verbose self-metrics,
  never by target ([Probe durations](docs/SELF-METRICS.md#probe-durations)).
  It has the buckets of the verbose trip histogram, which stays, its native
  and exponential buckets, and, with `otlp.traces`, exemplars of the
  exported traces of probes and scrapes.
- `metric_name_validation_scheme: utf8` on a collector, Prometheus 3's
  setting: the collector keeps UTF-8 metric and label names such as
  `http.server.duration` as they are, and each answer writes them as its
  scraper's `Accept` asks — quoted (`{"http.server.duration"} 1`) for
  `escaping=allow-utf-8`, escaped by `underscores` (the default), `dots` or
  `values` otherwise — with the escaping in its `Content-Type`. The default,
  `legacy`, is the classic names and `name_escaping` as before.
- Native and exponential histograms of the exporter's own scrape durations:
  `http_exporter_collector_scrape_duration_seconds` keeps its durations in
  exponential buckets too, which follow the durations observed (scale 20
  down to whatever fits 160 buckets, as OpenTelemetry's SDKs do). The
  self-metrics write them as a native histogram, schema 3 at most, in
  Prometheus's protobuf format (`web.self_metrics.native_histograms`, on by
  default), and the OTLP export sends them as an exponential histogram with
  `otlp.exponential_histograms: true`.
- Metrics, logs and traces linked, with `otlp.traces` on
  ([Linking metrics, logs and traces](docs/OTLP.md#linking-metrics-logs-and-traces)).
  With `otlp.logs` too, a log record of a line a probe or a static target
  scrape logged, such as `probe failed`, carries its trace's `traceId`, the
  `spanId` of the stage it was logged in and `flags` 1, when that trace was
  exported by the time the record is sent; stderr's lines are as before.
  With verbose self-metrics, each bucket of
  `http_exporter_collector_scrape_duration_seconds` has as its exemplar the
  latest trip of an exported trace, in OpenMetrics, protobuf (classic and
  native) and OTLP. `otlp.traces.propagate: true` sends each HTTP, graphite
  and gRPC request to a target a W3C `traceparent` under its span's id, the
  sampled flag set where `parent_based` or `sample_ratio` has already kept
  the trace (never for a debug page run, whose trace is not exported), and
  with the trace export off passes a probe's caller's `traceparent` and
  `tracestate` on as they came; a `traceparent` in `request.headers`,
  `request.metadata` or forwarded is sent as it is, a `tracestate` set there
  without one is dropped, and a login carries none.
- Sampling rules for `otlp.traces`, tried after `threshold` and `errors`:
  `parent_based: true` exports the trace of a probe whose caller's
  `traceparent` is sampled, and `sample_ratio` a share, 0 to 1, of the rest,
  decided from the trace id as OpenTelemetry's consistent probability
  sampling decides it, the kept traces' spans carrying `ot=th:<threshold>`
  in their `traceState` before the caller's `tracestate`.
  `max_per_second` caps every trace kept, a token bucket in which traces
  sampled by the caller or the ratio leave half the tokens to slow and
  failed ones. The probe's span says why in `sampling.reason`; the traces
  kept and dropped are counted by reason in
  `http_exporter_otlp_traces_kept_total` and
  `http_exporter_otlp_traces_dropped_total` and on the status page, and the
  debug page's *OTLP* tab says which rule would keep a run's trace, or why
  none would. A caller's `tracestate` is now carried on the spans of its
  probe's trace. Without the new keys the export is as it was.
- Traces of slow requests over OTLP: with `otlp.traces` switched on, each
  probe and static target scrape that took `otlp.traces.threshold` (1s by
  default) or longer, and with `otlp.traces.errors: true` each that failed,
  is exported as a trace to the collector's `/v1/traces`: a span for the
  probe or the scrape, and under it one for each stage of its trip — the
  cache, the wait for a slot, the fetch, the decode, the Python scripts, the
  transform, the validation — and one for each request it sent, every retry,
  redirect, page and login, by OpenTelemetry's conventions, credentials and
  query values withheld. A caller's `traceparent` is continued. The traces
  go under the probes' and the static targets' resources with
  `otlp.exporter_instance` and `otlp.scope`, wait in a queue bounded by
  `otlp.traces.max_pending_spans`, cost a probe nothing while the block is
  off, and are counted in `http_exporter_otlp_trace_exports_total`,
  `http_exporter_otlp_spans_sent_total` and
  `http_exporter_otlp_spans_dropped_total` and on the status page's *Trace
  export* part. The debug page's *OTLP* tab shows a run's spans as a tree
  with their times and whether the export would send them, and tests the
  traces endpoint; a run is never exported. See
  [Traces of slow requests](docs/OTLP.md#traces-of-slow-requests).

- `otlp.exporter_instance` names the exporter replica that sends the OTLP
  export, as one more attribute of every resource it sends: the probes',
  the exporter's own metrics', every static target's and the log records'.
  The attribute is `pue.exporter.instance` unless `attribute` names another,
  and the value is `value`, or, left out, the `--allocator.member` name in
  allocator mode and the host name, a pod's name, otherwise. An attribute
  the resource has already — `service.name`, a key of
  `otlp.resource_attributes`, a static target's own attribute, a label it
  moves to the resource, or `service.instance.id` beside its `instance_id` —
  is refused. The status page's OTLP section, the debug page's OTLP tab,
  `--dry-run` and the start's line show it; off, the default, the export is
  as before. See
  [The exporter instance](docs/OTLP.md#the-exporter-instance).
- The debug page's collector editor colours the YAML as it is typed — keys,
  strings, numbers, booleans, comments, a list's dashes, block scalars,
  anchors, tags, `{{param_<name>}}` placeholders and `${NAME}` references,
  and a withheld value muted — in either theme, the text staying the
  browser's own, with undo, Tab and paste. A block folds behind a button in
  the gutter, which the keyboard reaches too, its first line saying how many
  lines it hides and the gutter keeping each line's number, with *Expand
  all* and *Collapse all*; the playground is read-only while a block of it
  is folded, and a click on its text edits it there.
- The debug page has an *OTLP* tab beside *Table* and *Text*, with
  `otlp.enabled`: what the next export would send of a run's series, made by
  the export's own code — the resource, the scope, each data point with its
  OTLP name, kind, unit, attributes, value and what was changed of it, the
  points left out and why, and the request's JSON as a tree that folds,
  coloured, with *Expand all* and *Collapse all*, a folded attribute
  reading `service.name = "…"` — and with `otlp.logs` the
  run's log lines as log records. Nothing of a run is exported. At
  `--web.debug=full` it tests the endpoint with one empty export, sent once
  with the export's headers, TLS, compression and timeout
  (`POST /debug/otlp-test`).
- `--python.max-idle-workers` (the chart's `server.pythonMaxIdleWorkers`),
  `1` by default, says how many workers of each collector's script stay idle
  after a burst of concurrent scrapes; `0` keeps none, each worker stopping
  when its run ends. `--python.idle-timeout` (`server.pythonIdleTimeout`),
  `2m` by default and at least `1s`, says how long an idle worker is kept
  unused. Idle workers are checked every minute, or every half the timeout
  when that is shorter. See
  [Idle workers and memory](docs/PYTHON.md#how-scripts-run).
- `--web.debug.dangerous` (the chart's `server.debugDangerous`), with
  `--web.debug=full` only, lets the debug page's playground run Python, name
  the server's files and probe a target with its own request, for writing a
  collector on a machine of one's own; never on a shared deployment.
- The pages' bar has a *Theme* picker: *Auto*, the default, follows the
  browser's light or dark preference, and *Light* or *Dark* holds whatever it
  prefers, kept in the browser for every page.
- `--healthcheck` asks a running exporter whether it is ready (`/ready`), or
  with `--healthcheck=health` alive (`/health`), and exits 0 or 1, for a
  container health check in an image without `curl`.
- `request.unix_socket` sends an `http` collector's requests over a Unix
  domain socket, such as Docker's `/var/run/docker.sock` or a php-fpm status
  socket, as `curl --unix-socket` does; the URL's host is still the `Host`
  header. A path longer than the system allows (107 bytes on Linux, 103 on
  macOS) is refused when the configuration loads.
- `--dry-run` lists how each `http` and `graphite` collector connects under
  `request_policies`: its `unix_socket`, or the `proxy` in force — its
  `proxy_url`, from its own request or its file's `defaults`, `direct`, or
  `environment` when it follows `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` —
  with the paths of `proxy_basic_auth_file`, never the credentials.
- `otlp.logs` sends the exporter's own log lines over OTLP as well, to the
  collector its metrics go to (`/v1/logs`), from `otlp.logs.level` up, with
  the `otlp` block's headers, TLS and retries; stderr is written as before.
  Logging never waits for it: a line that finds `max_pending_records` waiting
  is dropped and counted (`http_exporter_otlp_log_*`), and the status page
  shows the log export. It never makes the exporter unready.
- The status page has a Refresh button and an auto-refresh selector, as a
  Grafana dashboard has: `Off`, or every `5s` to `1h`, kept in the URL as
  `?refresh=30s`, refreshing the page's content in place, pausing while the
  tab is hidden, and saying once, beside the controls and in the browser's
  time, the time the data shown is of, or that a refresh failed.
  `--web.status-refresh`, and the chart's `server.statusRefresh`, set the
  interval a URL without one gets; off by default.
- `otlp.metric_names: otel` names the OTLP export's metrics as OpenTelemetry
  does: a counter without its `_total`, and a unit suffix such as `_seconds`
  or `_bytes_per_second` moved into the metric's unit (`s`, `By/s`). The
  default, `prometheus`, keeps the names as they are.
- `otlp.scope` sets the instrumentation scope's name and version of the
  exported metrics and log records; left out, it is
  `prometheus-universal-exporter` without a version, as before.
- A static target's `otlp.labels_as_resource` moves labels of its own from
  every exported data point to its OTLP resource, and `otlp.instance_id: true`
  gives the resource `service.instance.id`, the target's name.
- The debug page shows a run's series as a table, beside the Prometheus
  text: a row for each sample, a column for each label, the value and the
  type, sorted by a column's header, filtered by text and by metric, and the
  metric lint's advice on the rows of the metric it is about. The text view
  is the whole answer, as before, and `/debug/run` answers the series one
  sample at a time as `samples`. The response radio that probes a target is
  now called *Probe a target*. A pasted response's headers and the probe
  parameters are rows of a name and a value, added with *+ Add header* or
  *+ Add parameter* and removed with *×*, in place of a text box of lines:
  a row is checked as the server would check it and marked with why, the
  collector's own `{{param_<name>}}` parameters are rows to start with,
  their defaults shown, and the others it takes are suggested as names. A
  run's `headers` and `params` take a list of values for a repeated name.
  *Copy as* gives a probe of the form as its `/probe` URL, a `curl` command,
  a Prometheus `scrape_config` for the collector and the target, and the
  debug probe's URL, and a static target as its `/static-targets` URL and
  `curl` command; no credential is put in them.
- The debug page's editor numbers its lines in a gutter beside the text, and
  marks the lines a refusal of the playground names, in the gutter and with
  a band behind each; `line 7` in the error is a link that selects the line.
  In the playground Tab indents by two spaces and Shift+Tab outdents (Esc,
  then Tab, leaves the editor), and Ctrl+Enter or ⌘+Enter runs from
  anywhere on the page.

### Fixed

- A field, header or query parameter named `author`, `authority`,
  `keyboard` and the like is no longer masked as a credential: a name is now
  read by its words, split at punctuation and at a change to upper case,
  and an ordinary word that only holds `auth`, `key` or `token` (`author`,
  `authors`, `authority`, `monkey`, `keyboard`, `keyword`, `tokenizer`, …)
  no longer counts, so `author: Bob` and `<author>Bob</author>` are shown.
  `Authorization`, `X-Auth-Token`, `apikey`, `authToken` and the rest are
  masked as before.
- The debug page's JSON viewer opens an array of any size: one of more
  than some 100000 items, such as a body of 200000 points, threw
  `RangeError` and stayed empty for good, and near the top of the body left
  the last run's tree in the box. Items are now made a couple of thousand a
  frame, and a node or a body that cannot be shown says so.
- A trip shared by identical probes is in the trace of every probe that
  used it: when the probe that started it was left by its caller, the
  trip's spans were in no trace, the probes that joined it had only their
  `shared_trip` span, and the one that left had a request span without a
  status and the message that it waited for an identical probe's trip,
  which it had started. Each probe now has a copy of the trip's spans; one
  whose caller left has what the trip had done by then, a request still
  unanswered marked `request.unfinished`, and a message that says whose
  trip it was.
- A probe or a scrape that ended after a reload switched `otlp.traces` off
  is no longer queued, to be sent if a later reload switches the export on
  again before the next export.

- A trace's spans no longer carry text the target sent that the log never
  shows: the CLIENT span of a tcp or sshexec request that went through had
  the server's greeting, or the command's whole stderr, as `request.outcome`,
  and a failed request the reason of its HTTP status line. A span now has,
  of a request that went through, only numbers its request type works out
  (`tcp.greeting.bytes`, `tcp.greeting.matched`, `tcp.answer.bytes`,
  `process.exit.code`, `sshexec.stdout.bytes`, `sshexec.stderr.bytes`), and
  of a failure what the log line of that failure says.
- A failed trace export, or a reload lowering `otlp.traces.max_pending_spans`,
  no longer cuts the oldest trace waiting span by span, which exported the
  rest of it without its root or its stages: the oldest traces are dropped
  whole.
- A probe whose caller read its answer slowly is no longer taken for a slow
  probe by `otlp.traces.threshold`: it is timed, and its span ends, when its
  answer is ready, as its duration in the self-metrics is.
- A new `otlp.interval`, `otlp.logs.interval` or `otlp.traces.interval` is
  followed at once: a reload that shortened one waited out the old interval
  first, turning the export on waited up to 30 seconds, and an exporter in
  allocator mode made its first export about 30 seconds after its first
  bundle, whatever its interval said. The next export is now an interval of
  the new configuration after the last one.
- The debug page's OTLP endpoint test shows every `otlp.headers` value as
  `<redacted>`, by its name alone: a vendor's API key under a name that
  does not read as a credential's, `x-honeycomb-team` or `uptrace-dsn`, was
  shown as sent.
- The debug page's configured view and *Edit a copy* withhold a request
  body that writes a credential as an XML element, `<password>…</password>`,
  its text or its CDATA, or as JSON written as a string in JSON
  (`\"password\":\"…\"`); the log masks both in a target's error body too.
- The debug page withholds a `tcp` send that logs in with IMAP's
  `a1 LOGIN user …`, Redis's `HELLO 3 AUTH user …`, `AUTH` framed as RESP,
  or `AUTH …` after a `;`.
- The debug page's *OTLP* tab writes a run's points at whole milliseconds,
  as the export does, not in nanoseconds.
- The line that a debug probe or a debug scrape was served is written to
  stderr alone and no longer reaches the OTLP log export.
- The status page no longer shows the last error of a static target whose
  last scrape succeeded as if it still failed beside `success` and 0
  failures: the error stays, muted, under *Earlier failure, recovered since*,
  with when it was and how long ago. The recent probes and the OTLP, log and
  trace exports' last error follow the same rule, and the JSON says it with
  `last_error_recovered`.
- The debug page no longer shows a credential written in free text of a
  configured collector's request, in its view or in *Edit a copy*: an `http`
  body, a `grpc` message, a `tcp` send (`AUTH …`, `PASS …`), a `redis`
  command's argument, a `sql` statement or argument, a query parameter's
  value, a folded block among them, is shown `<redacted>` whole when
  something in it reads as a credential.
- *Edit a copy* of a collector whose `tls` or other block is written on one
  line (`tls: {ca_file: /etc/ca.pem, server_name: api}`) loads: the comment
  for the dropped file stands on a line of its own, where a stand-in key was
  left that the playground refused.
- *Edit a copy* of a `grpc` collector with `descriptors: proto` or
  `protoset` loads: the playground, which makes no request, no longer asks
  for the `proto_files` or `protoset_file` the copy leaves out.
- *Edit a copy* is disabled until the collector's YAML is read, so it no
  longer copies the page's `Reading the configuration…` line or an error.
- *Copy as* *scrape_config* writes `metrics_path` as the path reads
  (`/my pfx/probe`), which Prometheus escapes once, not escaped twice.
- The status page no longer swaps its content under the long-text box when
  a refresh already on its way answers while the box is open; the answer is
  shown when it closes, and focus goes back to *Show all*.
- The collectors page's *Debug* link no longer keeps a target cleared from
  the form since it was last followed.
- The debug page's `Ctrl+Enter runs` hint is level with *Run* and the
  timeout's box.
- The debug page asks for what the chosen collector's request type takes,
  not for an HTTP target: the target as the type names it, with an example
  of its forms (`SSH host`, `host or host:22`; `Name to resolve`,
  `example.com`), no target field for a collector that names its own
  (`kubernetes`), the collector's own `{{param_...}}` parameters with their
  defaults, or a note that it takes none, and, for a pasted response, what
  the type's answer is, with a status and headers only for `http` and
  `graphite`. A response pasted for a `sql` collector is read as its rows,
  a JSON list of objects, where it gave no series before. The collectors
  page labels and hints each target the same way.
- The problems of a one-line block (`defaults: {...}`, a collector's
  `request`, `otlp`, `web.basic_auth`) are said in the order of the keys on
  the line.
- An answer sent uncompressed no longer allocates for the answer-size
  counters.
- A `cache`, `failure_backoff` or `request.tls` block, and a static target's
  `request`, say every unknown key and value of the wrong kind they hold, not
  only their first unknown key; a mistake in a `cache` or `failure_backoff`
  no longer hides the problems in the rest of the file.
- The schemas take `request.pagination.size: 0`, which the exporter reads
  as `size` left out: the offset moves on by the items each page held.
- Reading a scraper's `Accept-Encoding` header no longer allocates on every
  scrape.
- GitHub Releases are described from `CHANGELOG.md` instead of a list of pull
  requests.
- The status page has the bar the other pages have at their top: back to the
  landing page, the other pages and the documentation. Every HTML page now
  carries the same bar, the page shown marked.
- The debug page shows the configured collector chosen as YAML, as its file
  writes it, read-only, with its credentials and file paths withheld and the
  keys it takes from its file's defaults marked, instead of the example,
  which it does not run; *Edit a copy* writes it on the page. A link from
  `/collectors` opens the page with it shown.
- The debug page's playground may be of any request type the build has, so
  *Edit a copy* of a `tlscert`, `sql`, `dns` or other collector now runs: on
  a pasted answer of that type, or on what the collector it was copied from
  answers for a target or a static target. Before, every run of such a copy
  was refused with `422: ... a collector written on the debug page is an
  http collector`. The playground's request block still makes no request,
  and a playground with a `*_file` key, a `login` or Python is still
  refused.
- The debug page opens with the example playground every time, not with
  what was written or copied on it at an earlier visit; *Back to the
  example* puts it back in place of a copy.
- A pasted response asks for a `Content-Type`, a status and headers only
  when the playground's `request.type`, as the editor writes it, is `http`
  or `graphite`, and its placeholder says what that type's answer is; the
  fields follow the type as it is typed.
- *Scrape a static target* says whose static targets it lists: the
  collector chosen, or the one the playground was copied from.
- A `localfile` read's `READ` line in a debug report, and its verbose `url`
  label, show the file's `file://` URL escaped as a URL is: a space in the
  path is `%20`, where it was shown as a literal space, and a `?` or a `#`
  in a file's name no longer reads as a query or a fragment. The `sftp://`
  URL of an `sshfile` read, the `s3://` URL of an `s3file` object and the
  database of a `sql` statement's URL are escaped the same way.
- The debug page shows a configured collector's folded block scalar, such
  as a `statement: >-` written over several lines, over the lines its file
  writes it on, where it was folded into one long line that ran off the
  right of the editor.
- A debug report's request lines, on `/probe?debug=true` and the debug page,
  show the values of the query parameters the collector's configuration
  sets as its file writes them, where every value was `<redacted>`: a
  `graphite` collector's `target`, `from`, `until` and `format=json`, an
  `http` collector's `request.query` values without placeholders and a
  `kubernetes` listing's `limit` and selectors. A value a probe parameter,
  a placeholder or a `${NAME}` reference gives, the target's own query and
  any parameter whose name reads as a credential's stay masked, as every
  query value of an error, which a probe's caller is told, does.
- *Edit a copy* of a configured collector that names files (`tls.ca_file`,
  `password_file`, `bearer_token_file`, `known_hosts_file`, …) or logs in
  gives a playground that loads: those lines are left out, each replaced by
  a comment saying why, with a block they leave empty, and a note above the
  editor lists them. It was refused until they were deleted by hand.
- `--healthcheck` with `--web.listen-address=[::]:PORT` asks `127.0.0.1`,
  which the exporter's `[::]` listener answers too, where it asked `[::1]`
  and failed on a host without IPv6, so `healthProbes.mode: exec` restarted
  the pod for ever. A named port (`:http`) and an IPv6 zone
  (`[fe80::1%eth0]:8080`) give a URL the check can ask, where it could not.
- With `otlp.metric_names: otel` two counters that are one name there, such
  as `x_seconds` and `x_seconds_total`, or `requests` and `requests_total`,
  are no longer merged into one metric that kept one point of the two where
  their labels were alike: the one written last is exported, and the other
  is left out and logged as a warning, `OTLP metric name written for two
  Prometheus metric names under one resource`, as a name of two kinds is.
- The OTLP log export sends each attribute key of a record once, the value
  given last, where `logger.With("a", 1)` and a line's own `a` gave two
  attributes `a`; and a value whose `Error` or `String` panics, as a nil
  error's may, is `<nil>` or `!PANIC: …`, as on stderr, where it took the
  exporter down.

## chart 2.0.0

### What changed for you

- Deploys exporter 2.0.0, a major release: read its
  `### What changed for you` before upgrading, since configuration that
  1.8.0 took may now be refused when it loads, such as an upper-case
  `request.type` or a quoted `accept_status` entry like `"+503"`.

### New

- The chart's `healthProbes.mode: exec` runs the liveness and readiness
  probes as the exporter's `--healthcheck` in the container instead of HTTP
  GETs from the kubelet.
- The chart's `probes` renders a Prometheus Operator `Probe` for each entry,
  as blackbox_exporter's uptime checks are declared: its prober the
  exporter's Service at `/probe`, the entry's `collector` sent as the
  `collector` parameter, and its `targets`, a list of URLs, or the Ingresses
  its `ingress` selects, as the targets. Empty by default, so nothing is
  rendered and the Probe CRD is needed only with an entry.
- `server.pythonMaxIdleWorkers` and `server.pythonIdleTimeout` set the
  exporter's `--python.max-idle-workers` and `--python.idle-timeout`,
  `server.debugDangerous` its `--web.debug.dangerous`, and
  `server.statusRefresh` its `--web.status-refresh`; each is left out when
  empty or false, so the exporter's default applies.

## exporter 1.8.0

### What changed for you

- Answers of `/probe`, the self-metrics and the static targets are gzipped at
  level 1 instead of 6: a few percent bigger and about a third faster to make.
  `--web.gzip-level` sets the level, 0 to answer uncompressed.
- A failed probe's answer no longer quotes what the target answered: a value
  a decoder could not read, a database's message (the caller is told its error
  code), an identity provider's refusal and an `sshexec` command's stderr are
  replaced by `[withheld; in the exporter's log]`. The log and the debug report
  keep the whole text. A probe that panicked is answered a fixed text.
- The status page shows a probe's or a static target's error as the probe's
  caller is told it; the whole text only with `--web.debug=full`.
- A `vertica` statement the driver would not prepare is refused, and the SQL
  page says a Vertica server can read the exporter's files through its driver:
  hold `vertica` collectors to trusted servers with `allowed_targets`.

### New

- A top-level `defaults` block, in the configuration file and in each collector
  file, gives that file's collectors every key they do not write themselves;
  `failure_backoff: {enabled: false}` turns off a backoff the defaults give.
- `rate_limits`: limits per host, shared by every `http` and `graphite`
  collector.
- `request.proxy_url` and `request.proxy_basic_auth_file`: a proxy of the
  collector's own for `http` and `graphite`, or `direct`.
- Static targets may carry their own credentials and `tls` block (`redis`,
  `ldap`, `tcp`, `sql`, `grpc`, `http`, `graphite`).
- A status page for the static targets at `/static-targets/status`
  (`?format=json` for scripts), with the recent probes and the OTLP export.
- `derived`: sum, difference and ratio series computed from a collector's own
  series, under every transform.
- Metric lint: advice about the series a collector makes, in `--dry-run` and
  every debug run.
- The `ntp` request type, in the default build, and the opt-in `sshexec`
  request type, which runs a fixed command on a host over SSH.
- `tcp`: `request.greeting` for services that speak first, `request.starttls`
  (smtp, imap, pop3, ftp), `request.document` for a JSON document of the
  exchange, and `X-Tcp-*` timing headers on every answer.
- `tlscert`: `request.starttls` reads a mail or FTP server's certificate.
- Self-metrics `http_exporter_answer_bytes_total` and
  `http_exporter_answer_sent_bytes_total`, by endpoint, before and after
  compression.

### Fixed

- A static target removed at a reload is forgotten then, so one brought back
  starts as not yet scraped; a scrape skipped by `failure_backoff` no longer
  shows as a failed one on the status page.
- `tcp`: a race between the TLS handshake and the deadline, and a `send` its
  placeholders leave empty, now refused with 400.

## chart 1.8.0

### What changed for you

- Deploys exporter 1.8.0.
- Rendering fails when `ingress.enabled`, or a `service.type` of `NodePort` or
  `LoadBalancer`, exposes the exporter without `webAuth`, or with a rendered
  configuration whose `web.basic_auth` does not read the mounted password.
  Enable `webAuth`, or set `exposure.allowWithoutWebAuth: true` when callers
  authenticate elsewhere.

### New

- `server.gzipLevel` sets `--web.gzip-level`.
