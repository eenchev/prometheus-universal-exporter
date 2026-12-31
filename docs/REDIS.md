# Redis and Valkey

The `redis` request type reads a Redis or Valkey server (they speak the same
protocol). It hands the server's `INFO`, and the replies of read-only
commands that the collector lists, such as the length of a queue, to `jq`,
`yq` or `python` as one JSON document. Use it where a server's own numbers,
or the size of what an application keeps in it, are what you want as
metrics, and a dedicated exporter would be one more thing to run:

- memory used against `maxmemory`, clients connected and blocked, hits and
  misses, evictions, from `INFO`;
- the backlog of a job queue kept in a list, a sorted set or a stream, with
  `LLEN`, `ZCOUNT` or `XINFO GROUPS`;
- the replicas of a primary and how far behind each is, from
  `INFO replication`;
- the primary a Sentinel names now, whichever server that is, and what the
  Sentinel knows of it ([Sentinel](#sentinel)).

It needs nothing outside Go's standard library.

## A collector

```yaml
collectors:
  - name: redis
    request:
      type: redis
      password_file: /var/run/secrets/redis/password
      info_sections: [clients, memory, stats, keyspace]
    transform:
      type: jq
    metrics:
      - name: redis_connected_clients
        description: Clients connected to the server
        expression: .info.clients.connected_clients
      - name: redis_memory_used_bytes
        description: Memory the server has allocated
        expression: .info.memory.used_memory
      - name: redis_memory_max_bytes
        description: The server's maxmemory, 0 for no limit
        expression: .info.memory.maxmemory
      - name: redis_memory_used_ratio
        description: Memory used as a share of maxmemory, 0 without a limit
        expression: '.info.memory | if .maxmemory > 0 then .used_memory / .maxmemory else 0 end'
      - name: redis_keyspace_hits_total
        type: counter
        expression: .info.stats.keyspace_hits
      - name: redis_keyspace_misses_total
        type: counter
        expression: .info.stats.keyspace_misses
      - name: redis_keyspace_hit_ratio
        description: Hits as a share of lookups since the server started
        expression: '.info.stats | (.keyspace_hits + .keyspace_misses) as $all | if $all > 0 then .keyspace_hits / $all else 0 end'
      - name: redis_db_keys
        description: Keys of each database
        items: '.info.keyspace | to_entries[]'
        expression: .value.keys
        labels:
          - name: db
            expression: .key
```

```text
/probe?collector=redis&target=redis-master.cache:6379
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `redis`. |
| `username` | the default user | An [ACL user](https://redis.io/docs/latest/operate/oss_and_stack/management/security/acl/), logged in as with `AUTH username password`. Only with `password_file`. |
| `password_file` | none | The file of the password, read at every scrape, its surrounding whitespace taken off. Without it no `AUTH` is sent, for a server that wants none. |
| `db` | `0` | The logical database, selected with `SELECT` after the login; what the keys of `commands` are read from. |
| `info_sections` | INFO's default sections | The sections of `INFO` read, such as `[server, memory, keyspace]`, each with an `INFO` of its own, which every version of Redis takes. Left out, `INFO` alone, the server's default sections, unless `commands` is set: see [What a scrape reads](#what-a-scrape-reads). |
| `commands` | none | Read-only commands whose replies the document holds besides: see [Commands](#commands). |
| `tls` | none | Speak TLS, verifying the server: see [TLS](#tls). |
| `limits.max_response_bytes` | `10MiB` | The most bytes of the server's replies to one scrape's commands, together: see [Limits](#limits). |
| `allowed_targets`, `denied_targets` | none | The servers the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on the connection. |
| `retry` | — | A connection that could not be made is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |
| `keep_connection` | `false` | Keep the connection between scrapes: see [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections). |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `connections.max_per_target` | `0` | With `keep_connection`, the most connections open to one target at once; a scrape beyond waits for one within its deadline. `0` is no limit. |
| `connections.max_idle_per_target` | `8` | With `keep_connection`, how many connections to one target stay open between scrapes. `0` keeps none. |

No other request key applies, and setting one is a startup error. No
password is written in the configuration: there is no `password` key. The
decoder is `json`, whether `decoder.type` is left out or set to it; any other
decoder, and a transform that does not read JSON, is refused when the
configuration loads. Use `jq`, `yq` or `python`.

## The target

The probe's `target` is the server: `host`, `host:port`, `[v6]:port`, or a
`redis://` or `rediss://` URL of one, port 6379 when it names none. It is
required. A user, a password, a database or a query in the target is refused
with `400` — the database is `db`, the account `username` — and so is any
other scheme. `allowed_targets` and `denied_targets` are matched against the
host before the connection is made and against the address it is made to,
and the cloud metadata service is refused without them, as for `http`.

## TLS

`rediss://`, or a `tls` block, makes the scrape speak TLS, the server's
certificate verified against the system's roots and `tls.ca_file`, for the
name `tls.server_name` or else the target's host. The block is
[the one `http` takes](REQUESTS-PAGINATION.md#tls): `cert_file` and `key_file` present a
client certificate, to a server started with `tls-auth-clients yes`, and
`insecure_skip_verify` skips the verification. A bare `host:port` with a
`tls` block speaks TLS, and a `tls` block, even an empty one, counts:
`tls: {}` asks for TLS verified against the system's roots, and the label
is `rediss://`. `redis://` with a `tls` block, empty or not, is refused, the
two saying opposite things.

```yaml
request:
  type: redis
  tls:
    ca_file: /etc/exporter/redis-ca.pem
  password_file: /var/run/secrets/redis/password
```

## Sentinel

With `sentinel`, the target is a Sentinel instead of the server.

1. The scrape asks the Sentinel which server is the primary of
   `sentinel.master` now, with `SENTINEL GET-MASTER-ADDR-BY-NAME`, and what
   it knows of it, with `SENTINEL MASTER`. This uses a connection of its
   own, closed before the primary is dialed.
2. It then reads that server as it reads any target, `INFO` and the
   commands, logged in with the collector's `username` and `password_file`.

After a failover, the next scrape reads the new primary, whatever Sentinel
the target names.

```yaml
request:
  type: redis
  password_file: /var/run/secrets/redis/password     # the servers'
  info_sections: [replication, memory]
  sentinel:
    master: mymaster                                 # as sentinel monitor names it
    password_file: /var/run/secrets/redis/sentinel   # the Sentinel's requirepass, if any
```

The document holds `sentinel` beside `info`: each field `SENTINEL MASTER`
answers, a number as a JSON number as `INFO`'s are, and `address`, the
`host:port` the primary was read at.

```json
{"sentinel": {"name": "mymaster", "ip": "10.0.0.5", "port": 6379, "flags": "master",
  "num-slaves": 2, "num-other-sentinels": 2, "quorum": 2, "address": "10.0.0.5:6379", "...": "..."},
 "info": {"replication": {"role": "master", "connected_slaves": 2, "...": "..."}}}
```

```yaml
metrics:
  - name: redis_sentinel_known_replicas
    expression: .sentinel["num-slaves"]
  - name: redis_sentinel_primary_down
    expression: if (.sentinel.flags | test("o_down")) then 1 else 0 end
```

The Sentinel logs in with `sentinel.username` and `sentinel.password_file`,
not the servers' account: a Sentinel's `requirepass` is its own. Without
`sentinel.password_file` no `AUTH` is sent to it. `master` is required, is
written as `sentinel monitor` names it, and takes no placeholder;
`username` needs `password_file` beside it.

A master that the Sentinel does not know fails the scrape, saying so. So does
a server that says it is a replica: a Sentinel cut off from the others, or
asked in the middle of a failover, still names the primary before, whose
numbers would pass for the primary's. The role is read from `INFO`, and
`INFO replication` is sent for it when the collector's own sections lack it.
An account that may not run `INFO` is not told the role, and the server is
then read at the Sentinel's word.

- The primary that the Sentinel names is held to `allowed_targets` and
  `denied_targets` as the target is, before it is dialed and at the address
  dialed, and the cloud metadata service is refused. A refused primary is
  never connected to.
- Over TLS (`rediss://` or a `tls` block), both connections speak TLS. The
  primary's certificate is verified for `tls.server_name`, or else for the
  address that the Sentinel answered, most often an IP address. Set
  `tls.server_name` when the servers' certificates name a host.
- The Sentinel's replies and the primary's are read against the response
  limit together.

## What a scrape reads

A scrape makes one connection, logs in with `AUTH` when `password_file` is
set, selects `db` with `SELECT` when it is not `0`, and sends, each answered
before the next:

- `INFO <section>` for each of `info_sections`, or `INFO` alone when neither
  `info_sections` nor `commands` is set;
- each of `commands`, in order;
- with `sentinel`, `INFO replication`, when no `INFO` before it told the
  server's role.

A collector of `commands` alone therefore sends no `INFO`; give it
`info_sections` too for both. The connection is closed when the scrape is
over, or with `keep_connection` kept for the next one, logged in and with its
database selected ([Kept connections](REQUESTS-CONNECTIONS.md#kept-connections)).

The answer is a JSON document:

```json
{
  "info": {
    "memory": {"used_memory": 1048576, "maxmemory": 4194304, "used_memory_human": "1.00M", "mem_fragmentation_ratio": 1.25},
    "keyspace": {"db0": {"keys": 12, "expires": 3, "avg_ttl": 1500}},
    "replication": {"role": "master", "connected_slaves": 1, "slave0": {"ip": "10.0.0.2", "port": 6379, "state": "online", "offset": 1234, "lag": 0}, "master_repl_offset": 1240}
  },
  "commands": {"queue": 42}
}
```

- `info` holds each section by its heading in lower case, `_` for a blank,
  each an object of its `name:value` lines. It is there when `INFO` was sent.
- A value that is a number is a JSON number, written exactly as the server
  wrote it, so a 64-bit counter keeps every digit. `1.00M`, `55.12%`,
  `7.2.4`, `00000000` and an identifier such as `1234e567` stay text.
- A value that `INFO` writes for people, such as `used_memory_human`, has
  the number beside it, `used_memory`, which is the one to read. Where a
  reply has only such text, the
  [value-parsing helpers](METRICS.md#value-parsing-helpers) read it:
  `parse_bytes` reads `1.00M` as 1048576, and `parse_percent` reads `55.12%`
  as 0.5512.
- A value made of `name=value` pairs joined by commas (a keyspace line, a
  replica's `slave0` line, every `cmdstat_<command>` line of
  `commandstats`) is an object of them, each value read the same way.
- The `modules` section writes a `module:` line for each module loaded, so
  `.info.modules.module` is a list of them, of one module too:
  `[{"name": "search", "ver": 80002, ...}]`. A server without modules has
  none.
- `commands` holds each command's reply under its `name`. It is there when
  `commands` was set.

A section named in `info_sections` that the server does not have, which it
answers with nothing, fails the scrape naming it: `INFO everything` lists
those it has.

## Commands

`commands` lists read-only commands, each with a `name` its reply is put
under, letters, digits and `_`, and the command and its arguments as a list:

```yaml
commands:
  - name: emails_queued
    command: [LLEN, "queue:emails"]
  - name: delayed_due
    command: [ZCOUNT, delayed, "-inf", "{{param_now:+inf}}"]
  - name: groups
    command: [XINFO, GROUPS, events]
```

The command and its subcommand are matched in any case. An argument is sent
as one bulk string, exactly as written, so a key with a blank or a quote in
it needs no escaping, and YAML's numbers, as in `[ZCOUNT, q, 0, 100]`, are
sent as the text that they are written as. An argument may hold
`{{param_name}}` placeholders, filled from the probe's `param_<name>`
parameters, as a path's are ([Path parameters](REQUESTS-PATH-PARAMETERS.md#path-parameters)),
with any value. The command's name and subcommand may not hold
placeholders.

Only these commands are taken, with the arguments after the name, or the
name and subcommand, that each takes; anything else is refused when the
configuration loads:

| Command | Arguments | Reply in the document |
| --- | --- | --- |
| `DBSIZE`, `LASTSAVE`, `SLOWLOG LEN` | none | a number |
| `ROLE` | none | a list |
| `CLUSTER INFO` | none | an object of its lines, read as INFO's values are |
| `GET`, `STRLEN`, `TYPE`, `TTL`, `PTTL`, `LLEN`, `SCARD`, `ZCARD`, `HLEN`, `XLEN`, `MEMORY USAGE`, `OBJECT ENCODING`, `OBJECT FREQ`, `OBJECT IDLETIME`, `OBJECT REFCOUNT` | a key | a number, or text, or `null` for a key that is not there |
| `HGETALL`, `XINFO STREAM` | a key | an object of the names and values |
| `XINFO GROUPS` | a key | a list of objects, one for each consumer group |
| `XINFO CONSUMERS` | a key and a group | a list of objects, one for each consumer |
| `LINDEX`, `SISMEMBER`, `ZSCORE`, `HGET`, `HEXISTS`, `XPENDING` | a key and one more | as the server answers |
| `ZCOUNT`, `ZLEXCOUNT` | a key, a minimum and a maximum | a number |
| `EXISTS`, `PFCOUNT` | one key or more | a number |
| `HMGET` | a key and one field or more | a list |

These commands read, and answer no more than what they read. No command
writes, lists keys (`KEYS`, `SCAN`), dumps a collection without a bound
(`LRANGE`, `SMEMBERS`), blocks (`BLPOP`, `XREAD`), or shows the server's
settings, including a password, or its other clients (`CONFIG GET`,
`CLIENT LIST`).

A reply is mapped kind by kind: an integer as a number, a string as text, a
nil as `null`, and an array as a list. A string reply is never read as a
number, so a counter kept with `INCR` and read with `GET` is `"17"`, which
`jq`'s `tonumber` reads. An error reply, such as `WRONGTYPE`, fails the
scrape with the command and the server's words.

## Examples

A job queue kept in a list, one collector for every queue, the queue named by
the probe:

```yaml
  - name: queue_length
    request:
      type: redis
      commands:
        - name: length
          command: [LLEN, "queue:{{param_queue}}"]
    transform:
      type: jq
    metrics:
      - name: redis_queue_length
        description: Jobs waiting in the queue
        expression: .commands.length
        labels:
          - name: queue
            value: "{{param_queue}}"
```

```text
/probe?collector=queue_length&target=redis-master.cache:6379&param_queue=emails
```

The replicas of a primary, and how far behind each one is, in seconds since
it last answered and in bytes of the replication stream, from
`INFO replication`; on a replica, how long ago it heard from its primary:

```yaml
  - name: replication
    request:
      type: redis
      info_sections: [replication]
    transform:
      type: jq
    metrics:
      - name: redis_connected_replicas
        expression: .info.replication.connected_slaves // 0
      - name: redis_replica_lag_seconds
        description: Seconds since each replica last acknowledged the primary
        items: '.info.replication | to_entries[] | select(.key | test("^slave[0-9]+$")) | .value'
        expression: .lag
        labels:
          - name: replica
            expression: '"\(.ip):\(.port)"'
      - name: redis_replica_behind_bytes
        description: Bytes of the replication stream each replica has yet to acknowledge
        items: '.info.replication as $r | $r | to_entries[] | select(.key | test("^slave[0-9]+$")) | .value | .behind = $r.master_repl_offset - .offset'
        expression: .behind
        labels:
          - name: replica
            expression: '"\(.ip):\(.port)"'
      - name: redis_master_last_io_seconds
        description: On a replica, seconds since its primary last sent anything
        expression: .info.replication.master_last_io_seconds_ago
        required: false
```

The consumer groups of a stream, each one's pending messages:

```yaml
  - name: stream_groups
    request:
      type: redis
      db: 2
      commands:
        - name: groups
          command: [XINFO, GROUPS, events]
    transform:
      type: jq
    metrics:
      - name: redis_stream_group_pending
        items: .commands.groups[]
        expression: .pending
        labels:
          - name: group
            expression: .name
```

## Static targets

A [static target](STATIC-TARGETS.md) of a `redis` collector names the server
as its `target`, which it requires, and may set under its `request`
`timeout`, `retry`, `connections` and its own account and TLS settings: `username` and
`password_file`, and `tls`. The database and the commands are the
collector's, and `params` fills its placeholders:

```yaml
interval: 30s
targets:
  - name: cache_primary
    collector: redis
    target: redis-master.cache:6379
  - name: emails_queue
    collector: queue_length
    target: rediss://queues.internal:6380
    params:
      param_queue: emails
  - name: tenant_cache
    collector: redis
    target: tenant.cache:6379
    request:
      username: tenant_exporter
      password_file: /etc/exporter/redis/tenant-password
      tls:
        ca_file: /etc/exporter/redis/tenant-ca.pem
```

One collector therefore serves servers that each take a password of their
own.

- **Account.** A target's `password_file` replaces the collector's. It is
  the password of the collector's user, or of the target's own `username`,
  which replaces the collector's and needs the target's own `password_file`.
  A `username` without it is refused when the file loads, because the
  collector's password is not another user's. A target that names neither
  logs in with the collector's account.
- **TLS.** A target's `tls` replaces the collector's whole block: a key that
  it leaves out is not taken from the collector's. Written, even as
  `tls: {}`, it asks for TLS. A `redis://` target asks for plaintext, so the
  two together are refused when the file loads. A target cannot turn off
  the TLS that its collector asks for.
- **Files.** Its password and TLS files are read at each scrape, as the
  collector's are, and by [`--dry-run`](DEBUGGING.md#dry-run), which
  warns about them under the target's name. The debug report shows its
  `AUTH user ***`.
- None of these keys holds a placeholder, and no probe parameter sets them:
  a probe always logs in as the collector does.
- A target's account and block are part of its
  [cache key](RUNNING.md#response-caching), so targets that log in
  differently never share an answer or a trip to the server.

## Limits

Everything that the server answers a scrape is read against
`limits.max_response_bytes`, 10 MiB when it is not
set, counted in the bytes of the replies as they come off the connection.

- A string whose declared length is past what is left fails the scrape
  before a byte of it is read. No more is held for a string than the server
  has sent of it, so a broken or hostile server's `$1000000000` costs the
  bytes that came, never a gigabyte. An array whose elements could not fit
  fails the same way. Either case counts in
  `http_exporter_series_limit_exceeded_total` as an exceeded limit.
- Arrays nest at most 16 deep, and a line of a reply, other than a string's
  data, is at most 64 KiB. A server past either, or one that does not answer
  in RESP2 at all, fails the scrape, saying that it is not a RESP2 reply.

The document that the replies make is held to the same limit. JSON writes a
control character as six bytes (`\u0001`) and a quote or a backslash as
two, so replies within the limit can make a document past it. That also
fails the scrape as an exceeded limit, saying how large the document was.

The connection, the TLS handshake and every command end at the probe's
deadline: its `timeout`, or the scrape's, 30 seconds without one. A server
that stops answering fails the scrape at the deadline, with the deadline's
error and the command that the scrape was waiting on.

## Errors and self-metrics

A failed scrape is reported in the `redis` stage and follows
`error_handling.on_fetch_error`, naming the command and what went wrong:
`AUTH exporter ***: the server answered: WRONGPASS invalid username-password
pair or user is disabled.`, `connecting to redis-master.cache:6379: ...`. A
server the target lists refuse counts in
`http_exporter_targets_refused_total`, answered `403`. Transforms see no
status (`$status` is `null`, Python's `response.status_code` `None`) and
the header `Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows each command in its
request section — `AUTH` with its password as `***`, `SELECT`, each `INFO`
and command — and the kind of each reply, or the error:

```text
Requests
  1. AUTH redis://redis-master.cache:6379/2 -> the simple string OK in 1ms
     Redis-Command: AUTH exporter ***
  2. SELECT redis://redis-master.cache:6379/2 -> the simple string OK in 1ms
     Redis-Command: SELECT 2
  3. XINFO redis://redis-master.cache:6379/2 -> an array of 2 elements in 1ms
     Redis-Command: XINFO GROUPS events
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics),
a scrape is labelled `url="redis://host:port/db"` (`rediss://` over TLS) and:

- `http_method="INFO"` when it sends `INFO` alone;
- `http_method="COMMANDS"` when it sends the collector's commands alone;
- `http_method="INFO+COMMANDS"` when it sends the `INFO`s of
  `info_sections` and the commands.

## Limitations

- **RESP2 only.** The client never sends `HELLO 3`, and every Redis and
  Valkey server answers RESP2 to a client that does not.
- **No cluster routing.** A collector reads the server that its target
  names, or the primary that its Sentinel names. Each of a cluster's nodes
  is a target, and a command on a key that another node holds fails with
  the `MOVED` error.
- **Text values only.** The document is JSON, whose strings are text. A
  reply holding bytes that are not UTF-8 (a serialized object, a compressed
  value, a counter written in binary, or a hash field with such a name)
  fails the scrape, naming the command, instead of being put in the
  document with U+FFFD in place of those bytes. Read such a key's size or
  kind instead, with `STRLEN`, `TYPE` or `OBJECT ENCODING`.
- **No `CONFIG GET`, `CLIENT LIST` or `LATENCY`.** What they show beyond
  `INFO` holds secrets or other clients' addresses.

## Troubleshooting

| The scrape says | Do |
| --- | --- |
| `INFO: the server answered: NOAUTH Authentication required.` | The server wants a password: set `password_file`. |
| `AUTH ***: the server answered: WRONGPASS ...` | The password, or the user: an ACL user needs `username`. |
| `AUTH ***: the server answered: ERR AUTH <password> called without any password configured ...` | The server wants none: take `password_file` out. |
| `GET session:1: the reply holds bytes that are not UTF-8 text, ...` | The key holds binary data: read its size or kind (see [Limitations](#limitations)). |
| `the document of the replies is ... bytes as JSON, larger than the response limit ...` | The replies hold control characters JSON escapes: raise `max_response_bytes`, or ask for less. |
| `... sends CONFIG, which is not among the read-only commands a redis collector may send` | Only the [listed commands](#commands) are taken. |
| `INFO keyspace ...: the server answered no section` | The section's name: `INFO everything` lists those the server has. |
| `the Sentinel names ... as the primary of ..., and that server says it is a replica ...` | A failover is under way, and the next scrapes read the new primary. If it lasts, that Sentinel is cut off from the others: check it, or name another as the target. |
| `LLEN ...: the server answered: WRONGTYPE ...` | The key holds another kind of value: `TYPE` says which. |
| `... the replies are larger than the response limit ...` | Raise `max_response_bytes`, or ask for fewer sections or smaller replies. |
| `TLS handshake with ...: ... certificate signed by unknown authority` | Name the server's CA in `tls.ca_file`. |
| `... a reply begins with "H", which no RESP2 reply does` | The target is not a Redis server: the port, or `rediss://` for a server that speaks TLS. |

## Specification

This is the `redis` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `redis` collector reads a Redis or Valkey server, which speak the same
protocol: its INFO, and the replies of read-only commands its configuration
lists, handed to the transforms as one JSON document. Its keys:

| Key | Default | Rule |
| --- | --- | --- |
| `username` | none | An ACL user, logged in as with `AUTH username password`. No blank, control character or placeholder; only with `password_file`. |
| `password_file` | none | The file of the password `AUTH` sends. Not blanks alone. Without it no `AUTH` is sent. |
| `db` | `0` | The logical database, selected with `SELECT` after the login; at least 0. `0`, the database a connection starts in, MUST send no `SELECT`. |
| `info_sections` | INFO's default sections | Sections of INFO, each lower-case letters and `_`, each named once. |
| `commands` | none | Entries of `name` and `command`, the reply of each put under its name. |
| `sentinel` | none | `master`, required, not blanks, with no blank at an end, control character or placeholder; `username`, only with `password_file`, and `password_file`, not blanks alone: the Sentinel's own account. |
| `tls` | none | As `http`'s; written, even empty (`tls: {}`), the scrape speaks TLS. |
| `allowed_targets`, `denied_targets` | as `http` | |
| `retry` | — | `attempts`, `backoff`, `max_backoff`, `attempt_timeout` and `budget` (SPECIFICATION-EXPORTER.md § 3.2a): connecting alone MUST be retried, as [Retrying connections](REQUESTS-RETRIES.md#retrying-connections) says; its other keys MUST be refused. |
| `keep_connection`, `idle_timeout` | `false`, `5m` | Keep the connection between scrapes (SPECIFICATION-EXPORTER.md § 3.2b); `idle_timeout` MUST be refused without `keep_connection`, and when negative. |
| `connections.max_per_target`, `connections.max_idle_per_target` | `0`, `8` | The bounds of the connections kept (SPECIFICATION-EXPORTER.md § 3.2b); MUST be refused without `keep_connection`, and when negative, as MUST the other keys of `connections`, which are `sql`'s. |

- The client MUST speak RESP2 and MUST NOT send `HELLO`; it MUST link no
  Redis client library.
- `password_file` MUST be read at every scrape, not at load, its
  surrounding whitespace taken off; a file that is missing, unreadable or
  empty MUST fail the scrape naming the key and the file, never its
  content. `--dry-run` MUST read it, and the `tls` block's files when the
  block is set, and list what a scrape would fail on as warnings of the
  `config` check.
- A scrape MUST send, in order, `AUTH` when `password_file` is set,
  `SELECT` when `db` is not `0`, then `INFO <section>` for each entry of
  `info_sections`, one command each, or `INFO` alone when `info_sections`
  and `commands` are both unset, and then each entry of `commands`. A
  collector with `commands` and no `info_sections` MUST send no `INFO` but
  the one `sentinel` asks for the role with.
  Each command MUST be answered before the next is sent. An error reply to
  any of them MUST fail the scrape with the command and the server's text,
  `AUTH`'s password written `***`.
- A `commands` entry's `name` MUST be letters, digits and `_`, not starting
  with a digit, and unique among the collector's entries. Its `command`
  MUST name one of these, by name or by name and subcommand, in any case,
  with the arguments after it each allows, and MUST be refused at load
  otherwise, the refusal listing them: `DBSIZE`, `LASTSAVE`, `ROLE`,
  `SLOWLOG LEN`, `CLUSTER INFO` (none); `GET`, `STRLEN`, `TYPE`, `TTL`,
  `PTTL`, `LLEN`, `SCARD`, `ZCARD`, `HLEN`, `HGETALL`, `XLEN`,
  `XINFO STREAM`, `XINFO GROUPS`, `MEMORY USAGE`, `OBJECT ENCODING`,
  `OBJECT FREQ`, `OBJECT IDLETIME`, `OBJECT REFCOUNT` (a key); `LINDEX`,
  `SISMEMBER`, `ZSCORE`, `HGET`, `HEXISTS`, `XPENDING`, `XINFO CONSUMERS`
  (two); `ZCOUNT`, `ZLEXCOUNT` (three); `EXISTS`, `PFCOUNT` (one or more);
  `HMGET` (two or more). No command that writes, lists keys, dumps a
  collection without a bound, blocks, or shows the server's settings or
  other clients (`CONFIG GET`, `CLIENT LIST`) MAY be among them. An
  argument after the command's name and subcommand MAY hold
  `{{param_name}}` placeholders, filled from the probe and sent as one
  bulk string whatever it holds; a placeholder in the name or the
  subcommand MUST be refused at load.
- The answer MUST be a JSON document of `info`, present when INFO was
  sent, an object of each section by its heading in lower case with `_`
  for a blank, each an object of its `name:value` lines; and `commands`,
  present when commands were sent, each reply under its entry's name. A
  value of INFO that is a JSON number MUST be one, written as the server
  wrote it, whatever its size; one made of `name=value` pairs joined by
  commas, such as a keyspace line, MUST be an object of them, each value
  read the same way; any other, digits with an exponent among them, MUST be
  its text. The `module` lines of the `modules` section MUST be a list, one
  entry each. A command's reply MUST
  be: an integer a number, a simple or bulk string its text, a nil `null`,
  an array a list; `HGETALL`'s and `XINFO STREAM`'s an object of their
  names and values, `XINFO GROUPS`'s and `XINFO CONSUMERS`'s a list of such
  objects, and `CLUSTER INFO`'s an object of its lines read as INFO's are.
  A section named in `info_sections` that the server answers with no
  section MUST fail the scrape naming it.
- The replies of a scrape MUST be read against the response limit
  together, counted in their bytes as they come off the connection. A bulk
  string's declared length past what the limit has left MUST fail the
  scrape before a byte of it is read, and no more MUST be held for one than
  the server has sent of it; an array's declared length MUST fail it when
  its elements, at three bytes each, could not fit; arrays MUST NOT nest
  deeper than 16, nor a line other than a bulk string's data be longer than
  64 KiB. Each failure past the limit MUST be a limit exceeded; a reply
  that is no RESP2 reply MUST fail the scrape saying so.
- With `sentinel`, the target MUST be read as a Sentinel: on a connection
  of its own, logged in with `sentinel.username` and
  `sentinel.password_file` (read at every scrape, as `password_file` is,
  and by `--dry-run`), never the collector's, the scrape MUST send
  `SENTINEL GET-MASTER-ADDR-BY-NAME <master>` then
  `SENTINEL MASTER <master>`, close or keep that connection, and read the server
  at the address answered as it reads a target, with the collector's
  account. A nil or empty answer MUST fail the scrape saying the Sentinel
  knows no primary of that name; an answer that is no address and port
  MUST fail it saying so. A server whose INFO gives its role as `slave` MUST
  fail the scrape saying the Sentinel named a replica; `INFO replication`
  MUST be sent after the scrape's own commands when none of them gave the
  role, and an error reply to it MUST be ignored. The primary MUST be held to the target lists
  as the target is, before it is dialed and at the address dialed, and
  one refused MUST never be connected to. Over TLS both connections MUST
  speak it, the primary's certificate verified for `tls.server_name` or
  else the address answered. The document MUST hold `sentinel`, an
  object of `SENTINEL MASTER`'s fields, each value read as an INFO value
  is, and `address`, the `host:port` read. The Sentinel's replies and the
  primary's MUST be held to the response limit together.
- The target MUST be `host`, `host:port`, `[v6]:port`, or a `redis://` or
  `rediss://` URL of one, port 6379 when it names none, with no user,
  path, query or other scheme, which MUST be answered `400` before
  anything is sent, as a static target's is refused at load. It is
  required. `rediss://`, or a written `tls` block, an empty one (`tls: {}`)
  as much as one with keys, MUST make the scrape speak TLS, verifying the
  certificate against `tls.server_name` or the target's host, with the
  system roots and `ca_file`'s; `redis://` with a written `tls` block MUST
  be refused. The target lists
  MUST be applied to the host before the connection and to the address
  connected to, as `http`'s are, a refused one answered `403`, counted in
  `http_exporter_targets_refused_total`, and never connected to.
- Each scrape MUST make its own connection and close it when the scrape
  is over, unless `keep_connection` keeps it, and the Sentinel's. The connection, the TLS handshake and every read and write MUST
  end at the scrape's deadline, 30 seconds without one, or when it is
  cancelled, and a scrape ended so MUST fail with the deadline's error.
- A failed scrape MUST be reported in the `redis` stage. The decoder MUST
  be `json`, as for `grpc`; another decoder, and a transform other than
  `jq`, `yq` and `python`, MUST be refused at load.
- A debug probe's request section MUST show each command sent, `AUTH` and
  `SELECT` among them, by its name and `redis://host:port/db` (`rediss://`
  over TLS), with the command's words in a `Redis-Command` header,
  `AUTH`'s password as `***`, and the reply's kind, or the error, as its
  outcome. The per-request `url` label MUST be `redis://host:port/db` or
  `rediss://host:port/db`, and `http_method` MUST be `INFO` for a
  collector without `commands`, `COMMANDS` for one with `commands` and no
  `info_sections`, and `INFO+COMMANDS` for one with both.
- A reply holding bytes that are not UTF-8 — a bulk or simple string, a
  name of a reply's pairs, `CLUSTER INFO`'s or `INFO`'s text — MUST fail the
  scrape, naming the command, and MUST NOT be put in the document with
  U+FFFD in place of those bytes.
- The document MUST be held to the response limit as the replies are: one
  whose JSON is larger than the limit MUST fail the scrape as a limit
  exceeded, saying the document's size.
- A static target MAY set `timeout`, `retry`, `connections`, its own account, `username` and
  `password_file`, and its own `tls` block (§ 42.14); a probe MAY set
  `timeout` and `param_<name>`. A target's `password_file` MUST replace the
  collector's, as the password of the collector's `username`, or of the
  target's own, which MUST replace the collector's; a target's `username`
  without its own `password_file`, and a `redis://` target with its own
  `tls` block, MUST be refused at load.
