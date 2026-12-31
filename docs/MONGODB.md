# MongoDB

The `mongodb` request type asks a MongoDB server, over MongoDB's own wire
protocol, what [mongodb_exporter](https://github.com/percona/mongodb_exporter)
reads of it, and hands the answers to the transforms as one JSON document:

- `hello`: the server's role, primary, secondary or `mongos`, and its
  replica set;
- `buildInfo`'s version;
- `serverStatus`: connections, operation counters, memory, WiredTiger's
  cache, locks, network, and the rest of what the server reports;
- `replSetGetStatus`: each member's state, health and last applied
  operation, as this server sees them;
- each database's size and `dbStats`;
- with `collection_stats`, each collection's storage stats: its documents,
  its size, the size on disk and the indexes;
- with `index_stats`, how often each index was used (`$indexStats`);
- with `top`, the time the server spent on each collection, by kind of
  operation (`top`).

It needs no driver and nothing to install, and logs in with SCRAM.
[examples/mongodb](../examples/mongodb/config.yaml) writes
mongodb_exporter's series under its names.

The type is opt-in: the default build and the published image leave it out
(see [Building with mongodb](#building-with-mongodb)).

## Building with mongodb

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=mongodb              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=mongodb -t exporter:mongodb .
go build -tags "$(sh tools/request-type-tags.sh '' '' mongodb)" .
```

The build tag is `request_type_mongodb`. A build without the type refuses a
configuration with a `mongodb` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
the standard library, and `golang.org/x/text`, which the default build has
already, for SASLprep; it adds no dependency.

## A collector

```yaml
collectors:
  - name: mongodb
    request:
      type: mongodb
      username: monitor
      password_file: /etc/exporter/mongodb-password
    transform:
      type: jq
    metrics:
      - name: mongodb_ss_connections
        items: '.server_status.connections | to_entries[] | select(.value | type == "number")'
        expression: .value
        labels:
          - name: conn_type
            expression: .key
      - name: mongodb_rs_members_health
        items: '.repl_set_status.members[]?'
        expression: .health
        labels:
          - name: member_idx
            expression: .name
      - name: mongodb_dbstats_dataSize
        items: '.databases[] | select(.stats != null)'
        expression: .stats.dataSize
        labels:
          - name: database
            expression: .name
```

```sh
curl 'http://localhost:8080/probe?collector=mongodb&target=db1.example.com'
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `mongodb`. |
| `username` | — | The user the scrape logs in as. Without it the scrape logs in as no one, which a server without access control takes. |
| `password_file` | — | **Required with `username`.** The file of the user's password, read at each scrape. It is never sent: SCRAM proves it. |
| `auth_source` | `admin` | With `username`: the database the user is of, where the login is made. |
| `auth_mechanism` | `SCRAM-SHA-256` | With `username`: `SCRAM-SHA-256`, or `SCRAM-SHA-1` for a user made without SHA-256 credentials, or a server before 4.0. |
| `databases` | all | Regular expressions (RE2) that a database's whole name matches to be read: its `dbStats` and, with `collection_stats`, its collections. At most 100. |
| `collection_stats` | `false` | Also list each chosen database's collections and read their storage stats (`$collStats`). See [Collections](#collections). |
| `index_stats` | `false` | Also list each chosen database's collections and read how often each index was used (`$indexStats`). See [Index use](#index-use). |
| `top` | `false` | Also read the time the server spent on each collection of the chosen databases, by kind of operation (`top`). See [Time by collection](#time-by-collection). |
| `compression` | `none` | `zlib` asks the server to send its answers compressed. See [Compression](#compression). |
| `tls` | — | For a connection over TLS (see [The target](#the-target)): the CA, the client certificate and `server_name`, as for [`redis`](REDIS.md). |
| `limits.max_response_bytes` | `10MiB` | The most the server's answers to one scrape may come to. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |
| `retry` | — | A connection that could not be made is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |
| `keep_connection` | `false` | Keep the connection between scrapes: see [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections). |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `connections.max_per_target` | `0` | With `keep_connection`, the most connections open to one target at once; a scrape beyond waits for one within its deadline. `0` is no limit. |
| `connections.max_idle_per_target` | `8` | With `keep_connection`, how many connections to one target stay open between scrapes. `0` keeps none. |

The decoder is `json`, and the transform `jq`, `yq` or `python`.

### The user

Give the exporter a user of its own, as mongodb_exporter asks:

```javascript
db.getSiblingDB("admin").createUser({
  user: "monitor",
  pwd: passwordPrompt(),
  roles: [{role: "clusterMonitor", db: "admin"}, {role: "read", db: "local"}]
})
```

`clusterMonitor` lets it run `serverStatus`, `replSetGetStatus`,
`listDatabases`, `dbStats`, `$collStats`, `$indexStats` and `top`, which is
all a scrape without `collection_stats` or `index_stats` asks.
`collection_stats` and `index_stats` also list each database's
collections, which needs `listCollections` on it: `read` on `local` lists
the oplog's, and `read` on the other databases it reads, or
`readAnyDatabase`, lists theirs. None of these roles can change anything.

A command the user may not run is one of the document's `errors`, and the
rest is read ([Errors](#errors-and-self-metrics)).

## The target

A probe's target is one server: `host`, `host:port` or `[v6]:port`, port
27017 when left out; `mongodb://host:port`, for plaintext; or
`tls://host:port` for a server that takes TLS. A target without a scheme is
TLS when the collector has a `tls` block, beside which `mongodb://` is
refused. A path, a query, a user, a list of hosts or
another scheme is refused with `400` before anything is sent, and a static
target's when it loads. Logs and the per-request self-metrics show it as
`mongodb://host:port` or `tls://host:port`.

A scrape speaks to that server alone, as a driver's direct connection does:
it does not find the replica set's other members, nor follow the primary.
Each member is a target of its own, so that each one's `serverStatus` is
read, as mongodb_exporter runs one exporter a member. A `mongos` is a
target too; it has no replica set status.

## What a scrape does

1. It connects and asks `hello`, or `isMaster` of a server before 4.4.2
   that does not know `hello`. Neither needs a login. With
   `compression: zlib`, it offers zlib.
2. With `username`, it logs in on `auth_source` with `auth_mechanism`
   (`saslStart`, `saslContinue`).
3. It asks `buildInfo` and `serverStatus`, and, but of a `mongos`,
   `replSetGetStatus`.
4. It asks `listDatabases`, and `dbStats` of each database that
   `databases` chooses.
   An arbiter, which holds no data, is not asked for them: its `databases`
   is `[]`.
5. With `collection_stats` or `index_stats`, it asks `listCollections` of
   each chosen database, and of each collection but views and system
   collections an `aggregate` of `$collStats` with `storageStats`, with
   `collection_stats`, and of `$indexStats`, with `index_stats`.
6. With `top`, it asks `top`.

A member of a replica set is told that a secondary may answer
(`$readPreference`, `primaryPreferred`), as drivers tell the server of a
direct connection, so a secondary is read as a primary is.

Every command goes on the one connection, which is closed when the scrape
ends, or with `keep_connection` kept, logged in, for the next one ([Kept
connections](REQUESTS-CONNECTIONS.md#kept-connections)). A scrape on a kept one asks `hello` again, so
a member that became the primary is told as one.

## The document

```json
{
  "host": "db1.example.com",
  "port": 27017,
  "address": "192.0.2.10:27017",
  "tls": false,
  "hello": {"isWritablePrimary": true, "setName": "rs0", "hosts": ["db1:27017", "db2:27017", "db3:27017"], "maxWireVersion": 21},
  "version": "7.0.14",
  "compression": "",
  "server_status": {"host": "db1", "uptime": 3600, "connections": {"current": 5, "available": 814},
                    "opcounters": {"insert": 12, "query": 40}, "mem": {"resident": 210}},
  "repl_set_status": {"set": "rs0", "myState": 1, "members": [
    {"name": "db1:27017", "stateStr": "PRIMARY", "health": 1, "optimeDate": 1700000000},
    {"name": "db2:27017", "stateStr": "SECONDARY", "health": 1, "optimeDate": 1699999990}
  ]},
  "databases": [
    {"name": "shop", "size_on_disk": 1048576, "empty": false,
     "stats": {"collections": 2, "objects": 1500, "dataSize": 640000, "storageSize": 819200, "indexSize": 77824}}
  ],
  "collections": [
    {"database": "shop", "name": "orders", "count": 1000, "size": 512000, "storage_size": 409600,
     "indexes": 1, "total_index_size": 36864, "index_sizes": {"_id_": 36864}}
  ],
  "indexes": [
    {"database": "shop", "collection": "orders", "name": "_id_", "accesses": 42, "since": 1700000000}
  ],
  "top": [
    {"database": "shop", "collection": "orders", "operations": {
      "total": {"seconds": 2.5, "count": 30}, "queries": {"seconds": 0.5, "count": 10}}}
  ],
  "errors": [],
  "duration_seconds": 0.012
}
```

- `hello`, `server_status`, `repl_set_status` and each database's `stats`
  are the server's answers as it gave them, but for `ok` and the metadata
  that every answer of a replica set carries (`$clusterTime`,
  `operationTime`). Their keys are MongoDB's, so a rule reads
  `.server_status.wiredTiger.cache["bytes currently in the cache"]` as the
  MongoDB manual names it.
- BSON reads into JSON so: numbers as numbers; a date as Unix seconds, such
  as `optimeDate`; a timestamp as its seconds, such as `optime.ts`; an
  ObjectId as its hex; binary data as base64; NaN, the infinities,
  decimal128, minKey and maxKey as `null`.
- `repl_set_status` is `null` on a server outside a replica set and on a
  `mongos`, which is no error.
- `databases` lists the chosen databases in `listDatabases`'s order.
  `stats` is `null` for one whose `dbStats` was refused.
- `collections` is `null` without `collection_stats`, `indexes` without
  `index_stats`, and `top` without `top`.
- `compression` is the compressor the answers came in: `zlib`, or `""`
  when none was asked for or the server took none.
- Each part is `null`, and `errors` says why, when the server refused its
  command.

## Collections

With `collection_stats`, `collections` lists each collection of each
chosen database, with what `$collStats` says of its storage:

- `count` is its documents, `null` for a time series collection, of which
  the server says none, `size` their bytes, and `storage_size` the
  bytes allocated to it on disk;
- `indexes` is how many it has, `total_index_size` their bytes, and
  `index_sizes` each one's by name.

Through a `mongos`, a sharded collection's are summed over its shards, but
`indexes`, which each shard has alike.

Views have no storage, and system collections, such as `system.users` or a
database's `system.profile`, are the server's own, whose stats
`clusterMonitor` may not read: both are left out.

A database of many collections makes many commands: one a collection, two
with `index_stats` too. A scrape reads at most 1,000 collections;
`databases` chooses the ones worth the cost.

## Index use

With `index_stats`, `indexes` lists each index of each collection of the
chosen databases, as `$indexStats` says of it: `accesses`, the operations
that used it, and `since`, in Unix seconds, when the count began, at the
server's start or the index's making. Through a `mongos`, an index's are
summed over the shards that hold it, since the earliest of theirs.
An index whose `accesses` stays flat is one that no query uses, which
slows every write for nothing:

```yaml
      - name: mongodb_indexstats_accesses_ops
        type: counter
        items: '.indexes[]?'
        expression: .accesses
        labels:
          - name: database
            expression: .database
          - name: collection
            expression: .collection
          - name: key_name
            expression: .name
```

## Time by collection

With `top`, `top` lists each collection of the chosen databases that the
server ran an operation on since it started, with the time it spent and the
operations, by kind: `total`, `read_lock`, `write_lock`, `queries`,
`getmore`, `insert`, `update`, `remove` and `commands`, each `seconds`
and `count`. Both are counters since the server started. A `mongos` does
not answer `top`, which leaves `top` `null` and is one of the `errors`; ask
it of the shards' members.

## Compression

With `compression: zlib`, `hello` offers zlib, and a server that takes it,
as a server from 4.2 on does unless its `net.compression.compressors`
leaves zlib out (3.6 and 4.0 take it only when it is listed there), is sent
every later command compressed and answers so (`OP_COMPRESSED`), but for
the login's. The answers take several times fewer bytes, `serverStatus`'s
above all, for more work of both sides: worth it over a slow or metered
link. The document's `compression` says whether the server
took it. snappy and zstd are not spoken: they would need libraries outside
the standard library. The response limit counts the answers' bytes
uncompressed.

## Static targets

A [static target](STATIC-TARGETS.md) of a `mongodb` collector names the
MongoDB server, `host`, `host:port` or `tls://host:port`, and may set
`timeout`, `retry` and `connections` under its `request`:

```yaml
interval: 1m
targets:
  - name: db1
    collector: mongodb
    target: db1.example.com
  - name: db2
    collector: mongodb
    target: db2.example.com
```

## Limits

A scrape is bounded by these:

- **Its deadline:** the probe's `timeout`, or the scrape's own, 30 seconds
  when it is not set.
- **The response limit,** `limits.max_response_bytes`: the server's answers together may come to no
  more than this, or the scrape fails. A message of more than 48 MB,
  MongoDB's own bound, is refused.
- **Databases and collections:** at most 1,000 chosen databases and 1,000
  collections are read, and `top` of at most 1,000 collections. More fail
  the scrape, saying to narrow `databases`.
- **SCRAM's iterations:** a login hashes the password at most 100,000
  times, as a server asks. MongoDB asks 15,000 for SHA-256 and 10,000 for
  SHA-1 by default.

## Errors and self-metrics

These fail the scrape in the `mongodb` stage, which follows
`error_handling.on_fetch_error`, naming the server:

- a server that cannot be reached, or does not answer before the deadline;
- a login the server refuses: `refused the SCRAM-SHA-256 login of "monitor"
  on admin: the user is not of that database, or the password is not the
  user's`;
- an answer that is not MongoDB's: `answered hello with a message of
  1347703880 bytes, which is not MongoDB's wire protocol`, as an HTTP
  server answers;
- a connection the server closes: `closed the connection while reading the
  answer to hello; a server that takes TLS alone closes a plaintext
  connection so, and a target of one is written tls://host:port`;
- answers past the response limit, which counts as a limit exceeded.

A command that the server answers with an error does not fail the scrape:
it is one of the document's `errors`, and leaves its part `null`. The error
says which command and why, and what to do of a refusal:

```text
db1.example.com:27017 answered serverStatus with error 13 Unauthorized: command serverStatus requires authentication; the server asks for a login, which request.username and password_file make
db1.example.com:27017 answered dbStats with error 13 Unauthorized: not authorized on shop to execute command { dbStats: 1 }; the user lacks a role the command needs, which docs/MONGODB.md#the-user lists
```

A rule such as `.errors | length` tells a partial answer apart. A host
that the target lists refuse counts in
`http_exporter_targets_refused_total` and is answered `403`. Transforms see
no status (`$status` is `null`, and Python's `response.status_code` is
`None`) and the header `Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows the scrape with how it
ended:

```text
Requests
  1. SERVERSTATUS mongodb://db1.example.com:27017 -> 2 databases, 0 errors in 12ms
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a scrape is labelled `url="mongodb://db1.example.com:27017"` and
`http_method="SERVERSTATUS"`.

## Limitations

- **One server a target.** A replica set's members, and a sharded
  cluster's `mongos` and shards, are targets of their own: no seed list,
  no server selection, no DNS seed list (`mongodb+srv://`).
- **SCRAM only.** x.509, LDAP (PLAIN), Kerberos and AWS IAM logins are not
  spoken. A SCRAM-SHA-256 password is prepared with SASLprep (RFC 4013), as
  the drivers do, by today's Unicode tables, and taking code points that
  Unicode 3.2 left unassigned; one that SASLprep refuses, such as one with
  a control character, fails the login before anything of it is sent.
- **zlib alone.** snappy and zstd compression are not spoken.
- **MongoDB 3.6 and later,** which speak OP_MSG. Earlier servers, past
  their end of life since 2021, are not read.
- **No profiler or current operations.** mongodb_exporter's profile and
  `currentOp` collectors are not read.
- **Read-only.** No command that writes is sent.

## Troubleshooting

- **The connection is closed at once.** The server takes TLS alone
  (`net.tls.mode: requireTLS`): write the target `tls://host:port`, or
  give the collector a `tls` block, with `ca_file` when its certificate is not of a public CA.
- **`refused the SCRAM-SHA-256 login`.** The password is not the user's, the
  user is of another database than `auth_source` (a user made in `shop` logs
  in on `shop`), or the user has SCRAM-SHA-1 credentials alone: set
  `auth_mechanism: SCRAM-SHA-1`.
- **`error 13 Unauthorized` among `errors`.** The user lacks a role:
  [The user](#the-user) lists them.
- **An arbiter's login fails.** An arbiter holds no users, so a server
  with access control refuses every login to one. Leave arbiters out of the
  targets; the other members' `repl_set_status` says how each arbiter does.
- **`repl_set_status` is `null` on a member.** The server is not started
  as a member of a replica set, or is a `mongos`.
- **A slow scrape with `collection_stats` or `index_stats`.** Each
  collection is a command of its own; narrow `databases`.

## Specification

This is the `mongodb` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `mongodb` collector connects to the probe's `target`, one MongoDB server,
over TCP or TLS, asks it with OP_MSG what the collector reads, and hands
the answers to the transforms as a JSON document. It MUST need nothing
outside Go's standard library but `golang.org/x/text`, MUST be opt-in, built only under the tag
`request_type_mongodb`, and MUST send no command that writes.

| Key | Default | Rule |
| --- | --- | --- |
| `username` | — | Optional; with it, the scrape MUST log in. |
| `password_file` | — | Required with `username`. Read at each scrape; an unreadable or empty file MUST fail the scrape. |
| `auth_source` | `admin` | Only with `username`; a database's name: 1 to 63 bytes, without a blank or any of `/\."$`. |
| `auth_mechanism` | `SCRAM-SHA-256` | Only with `username`; `SCRAM-SHA-256` or `SCRAM-SHA-1`. |
| `databases` | all | At most 100 RE2 expressions of 1 to 1,000 bytes, matched against a database's whole name. |
| `collection_stats`, `index_stats`, `top` | `false` | Booleans. |
| `compression` | `none` | `zlib` or `none`. |
| `tls` | — | As for `redis`, used over TLS. |
| `limits.max_response_bytes` | `10MiB` | The bound on all the answers of a scrape together. |
| `allowed_targets`, `denied_targets` | — | As for `http`, the host's name before connecting and the address connected to (§ 26.1). |
| `retry` | — | `attempts`, `backoff`, `max_backoff`, `attempt_timeout` and `budget` (SPECIFICATION-EXPORTER.md § 3.2a): connecting alone MUST be retried, as [Retrying connections](REQUESTS-RETRIES.md#retrying-connections) says; its other keys MUST be refused. |
| `keep_connection`, `idle_timeout` | `false`, `5m` | Keep the connection between scrapes (SPECIFICATION-EXPORTER.md § 3.2b); `idle_timeout` MUST be refused without `keep_connection`, and when negative. |
| `connections.max_per_target`, `connections.max_idle_per_target` | `0`, `8` | The bounds of the connections kept (SPECIFICATION-EXPORTER.md § 3.2b); MUST be refused without `keep_connection`, and when negative, as MUST the other keys of `connections`, which are `sql`'s. |

- Any other request key, and a placeholder in `username` or
  `password_file`, MUST be refused at load. A probe MUST take `timeout` and
  `param_<name>` parameters, and a static target's request block `timeout`
  and `retry`.
- A target MUST be `host`, `host:port`, `[v6]:port`, `mongodb://host:port`
  or `tls://host:port`, port 27017 when left out. One written `tls://`, and
  one without a scheme of a collector with a `tls` block, MUST be spoken to
  over TLS from the first byte, and no other. A path, a query, a user,
  another scheme, a list of hosts and a port outside 1–65535 MUST be
  refused, a probe's with `400` before anything is
  sent and a static target's at load. The plaintext scheme, `mongodb://`, beside a `tls` block MUST
  be refused alike.
- Every command MUST be an OP_MSG (opcode 2013) of flags 0 and one body
  section, the command's document with `$db`, the command's name its first
  element, and a request ID counted on from 1. To a server whose `hello`
  names a `setName`, every command but `hello`, `isMaster`, `saslStart` and
  `saslContinue` MUST carry `$readPreference` of the mode
  `primaryPreferred`. Once the server agreed on
  zlib, every command but `hello`, `isMaster`, `saslStart` and
  `saslContinue` MUST be sent as an OP_COMPRESSED (opcode 2012) of that
  OP_MSG, compressor 2, and an OP_COMPRESSED answer MUST be taken: one that
  wraps another opcode, says another compressor, more than 48,000,000
  bytes, or does not inflate to the size it says MUST fail the scrape as
  not MongoDB's wire protocol. An answer MUST be taken only
  when its length is 21 bytes to 48,000,000, its `responseTo` is the
  request's ID and its opcode OP_MSG. A checksum MUST be passed over. A
  checksum longer than what follows the flags, the more-to-come flag, a
  section that does not fit the message, an answer without a body section
  and a document that is not BSON MUST fail the scrape as not MongoDB's
  wire protocol.
- An answer whose `ok` is not 1 MUST be a command error of its `code`,
  `codeName` and `errmsg`, one without a `code` too. `ok`, `$clusterTime`, `operationTime`,
  `$gleStats`, `lastCommittedOpTime`, `$configServerState` and
  `$topologyTime` MUST be taken out of every other answer.
- A scrape MUST ask `hello` on `admin`, on a kept connection too, where no
  login MUST follow it, and `isMaster` when `hello` is
  answered with code 59; its failure MUST fail the scrape. With
  `compression: zlib`, either MUST carry `compression: ["zlib"]`, and the
  scrape MUST speak zlib only when the answer's `compression` lists it.
  With `username`
  it MUST then log in on `auth_source` with SCRAM (RFC 5802, RFC 7677)
  through `saslStart`, with `skipEmptyExchange`, and `saslContinue`, ending
  the conversation with an empty `saslContinue` when the server has not
  said it is done; SCRAM-SHA-256's password MUST be prepared with
  SASLprep (RFC 4013), and one SASLprep refuses MUST fail the scrape before
  the login; SCRAM-SHA-1's password MUST be the hex of MD5 over the
  user, `:mongo:` and the password. A server's signature that does not
  match, a nonce that does not extend the client's, and more than 100,000
  iterations MUST fail the scrape, as MUST a refused login, code 18 naming
  the user and `auth_source`.
- A scrape MUST then ask `buildInfo`, `serverStatus` and, unless `hello`'s
  `msg` is `isdbgrid`, a `mongos`'s, `replSetGetStatus` on `admin`,
  `listDatabases` with `nameOnly` false, unless `hello`'s `arbiterOnly` is
  true, when `databases` MUST be empty, and
  `dbStats` with `scale` 1 of each database that `databases` chooses, in
  `listDatabases`'s order. With `collection_stats` or `index_stats`, it
  MUST ask `listCollections` with `nameOnly` and a filter of
  `type: {"$in": ["collection", "timeseries"]}`, and of each collection whose name does not begin
  `system.` an `aggregate` of `$collStats` with `storageStats`, with
  `collection_stats`, and of `$indexStats`, with `index_stats`; with `top`,
  it MUST ask `top` on `admin` last. Each cursor it MUST follow
  with `getMore` until its ID is 0, or until it has given more than 1,000
  documents, when it MUST be closed with `killCursors`.
  `replSetGetStatus` answered with code 76 or 59 MUST leave
  `repl_set_status` `null` and be no error.
- A command error after the login MUST NOT fail the scrape: it MUST be
  among `errors`, naming the server, the command, the code and its name,
  and leave its part `null`; code 13 MUST add, without `username`, that
  the server asks for a login, and with it, that the user lacks a role,
  naming this page. A failure of the connection, an answer that is not
  MongoDB's, and the limits below MUST fail the scrape.
- More than 1,000 chosen databases, more than 1,000 collections in
  them, or `top` of more than 1,000 collections of them, MUST fail the
  scrape, saying to narrow `databases`. The answers'
  bytes together past the response limit, compressed ones counted as
  they inflate, MUST fail it as a limit exceeded.
  The scrape's deadline is the probe's `timeout`, the scrape's own, 30
  seconds when neither is set; past it the scrape MUST fail wrapping
  `context.DeadlineExceeded`. A connection the server closes MUST fail it
  with a hint that a target of a server that takes TLS alone is written
  `tls://`.
- BSON MUST be read into JSON values: a double as a number, NaN and the
  infinities as `null`; strings, symbols and code as strings; documents as
  objects and arrays as arrays, nested at most 128 deep; binary as base64;
  an ObjectId and a DBPointer's as hex; a boolean as one; a date as its
  Unix seconds; a regular expression as `/pattern/options`; int32 and
  int64 as integers; a timestamp as its seconds; null, undefined,
  decimal128, minKey and maxKey as `null`. Invalid UTF-8 MUST be replaced.
- The answer MUST be a JSON document of `host`, `port`, `address`, `tls`,
  `hello`, `version`, `server_status`, `repl_set_status`, `databases` (each
  `name`, `size_on_disk`, `empty` and `stats`, `stats` without its `db`),
  `collections` (each `database`, `name`, `count`, `size`,
  `storage_size`, `indexes`, `total_index_size` and `index_sizes`, summed
  over the documents `$collStats` gives, but `indexes`, the most of
  theirs, and `count` `null` when none has one), `indexes` (each `database`,
  `collection`, `name`, `accesses`, the sum of `accesses.ops` of the
  documents of the index's name, and `since`, the earliest
  `accesses.since`), `top` (each `database`, `collection` and
  `operations`, of `total`, `read_lock`, `write_lock`, `queries`,
  `getmore`, `insert`, `update`, `remove` and `commands` as `top` names
  them, each `seconds`, its microseconds over a million, and `count`),
  `compression`, `errors` and `duration_seconds`. `collections`, `indexes`
  and `top` MUST be `null` without their keys. Nothing of the password MUST be in it, in a failure
  or in a debug report.
- The decoder MUST be `json`, as for `grpc`; another decoder, and a
  transform other than `jq`, `yq` and `python`, MUST be refused at load.
- A failure MUST be reported in the `mongodb` stage. A debug probe's
  request section MUST show `SERVERSTATUS` and the target's label, with
  the number of databases and errors, or the error, as its outcome. The
  per-request `url` label MUST be `mongodb://host:port` or `tls://host:port`,
  and `http_method` MUST be `SERVERSTATUS`.
- `--dry-run` MUST warn of a password file, and of a file of a `tls`
  block, that a scrape would fail on.
