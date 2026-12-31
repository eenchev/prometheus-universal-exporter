# NATS

The `nats` request type asks a NATS server, over the client protocol,
whether it answers and how fast, and, with JetStream, how the account's
streams and consumers stand. It hands the answer to the transforms as a JSON
document. Use it where the server's monitoring port (8222) is closed but a
client may connect; where that port is open, an `http` collector reads more
from it.

The type is opt-in: the default build and the published image leave it out
(see [Building with nats](#building-with-nats)).

## Building with nats

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=nats              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=nats -t exporter:nats .
go build -tags "$(sh tools/request-type-tags.sh '' '' nats)" .
```

The build tag is `request_type_nats`. A build without the type refuses a
configuration with a `nats` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: nats
    request:
      type: nats
      username: monitor
      password_file: /etc/exporter/nats-password
      jetstream: true
      streams: [ORDERS]
      consumers: [ORDERS/billing]
    transform:
      type: jq
    metrics:
      - name: nats_rtt_seconds
        description: The round trip of a PING
        expression: .rtt_seconds
        labels:
          - name: version
            expression: .info.version
      - name: nats_stream_messages
        description: Messages held by the stream
        items: .streams[] | select(.found)
        expression: .info.state.messages
        labels:
          - name: stream
            expression: .name
      - name: nats_consumer_pending
        description: Messages the consumer has yet to be delivered
        items: .consumers[] | select(.found)
        expression: .info.num_pending
        labels:
          - name: stream
            expression: .stream
          - name: consumer
            expression: .name
```

```text
/probe?collector=nats&target=nats1.example.com
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `nats`. |
| `jetstream` | `false` | Ask the account's JetStream state. Required for `streams` and `consumers`. |
| `streams` | — | The streams asked about, by name, at most 100. |
| `consumers` | — | The consumers asked about, each written `stream/consumer`, at most 100. |
| `username`, `password_file` | — | The user logged in as, both or neither. The file is read at each scrape. |
| `bearer_token_file` | — | A token logged in with, in place of a user and a password. The file is read at each scrape. |
| `tls` | — | How the server's certificate is verified, and a client certificate, as for [any type that speaks TLS](REQUESTS-PAGINATION.md#tls), when the connection is TLS (see [The target](#the-target)). |
| `limits.max_response_bytes` | `10MiB` | The most bytes of one answer of the JetStream API. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on the address the connection is made to. |
| `retry` | — | A connection that could not be made is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |
| `keep_connection` | `false` | Keep the connection between scrapes: see [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections). |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `connections.max_per_target` | `0` | With `keep_connection`, the most connections open to one target at once; a scrape beyond waits for one within its deadline. `0` is no limit. |
| `connections.max_idle_per_target` | `8` | With `keep_connection`, how many connections to one target stay open between scrapes. `0` keeps none. |

No other request key applies, and setting one is a startup error. The
names and the account take no placeholder. A probe takes `timeout` and
`param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values).

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

## The target

The target is the server: `host` or `host:port`, port 4222 when it names
none; `nats://host`, for plaintext; or `tls://host`, for TLS. A target
without a scheme is TLS when the collector has a `tls` block, and plaintext
otherwise. `nats://` beside a `tls` block is refused. A path, a query, a user or
another scheme is refused with `400` before anything is sent, a static
target's when it loads.

A NATS connection starts in plaintext, and the server says whether it is to
be TLS. The connection is turned to TLS when the server requires it, and
when the target asks for it, by `tls://` or the `tls` block. When the server
then offers no TLS, the scrape fails, so a credential is not sent in the
clear to a server expected to be secure. To a server that does not require
TLS, with a target that does not ask for it, the user's password or the token goes as the protocol
sends it: in the clear.

## What a scrape does

A scrape connects, reads the server's `INFO`, turns to TLS as above, logs
in with `CONNECT`, and times a `PING` to its `PONG`. With `jetstream` it
then asks the JetStream API for the account's state, and for each stream
and consumer named, with requests that read and change nothing
(`$JS.API.INFO`, `$JS.API.STREAM.INFO.<stream>`,
`$JS.API.CONSUMER.INFO.<stream>.<consumer>`). No message is published to a
subject of yours, and nothing is consumed.

## The document

```json
{
  "host": "nats1.example.com",
  "port": 4222,
  "address": "192.0.2.20:4222",
  "tls": false,
  "info": {"server_id": "NB3X...", "server_name": "n1", "version": "2.10.18", "max_payload": 1048576, "jetstream": true, "cluster": "east"},
  "connect_seconds": 0.004,
  "rtt_seconds": 0.0006,
  "jetstream": {"memory": 0, "storage": 2048, "streams": 1, "consumers": 1, "limits": {"max_memory": -1, "max_storage": -1}},
  "jetstream_error": "",
  "streams": [
    {"name": "ORDERS", "found": true, "error": "", "info": {"config": {"name": "ORDERS"}, "state": {"messages": 120, "bytes": 4096, "first_seq": 1, "last_seq": 120, "consumer_count": 1}}}
  ],
  "consumers": [
    {"stream": "ORDERS", "name": "billing", "found": true, "error": "", "info": {"num_pending": 7, "num_ack_pending": 2, "num_redelivered": 0, "num_waiting": 1}}
  ],
  "duration_seconds": 0.009
}
```

- `info` is the server's `INFO` as it sent it, without its nonce: its
  name, version, limits and, in a cluster, the cluster's name.
- `rtt_seconds` is the round trip of a `PING` after the login, and
  `connect_seconds` how long it took to connect and log in.
- `jetstream` is the account's JetStream state as the API answers it, and
  each stream's and consumer's `info` is the API's answer for it, as the API
  writes it, so a rule can read any field of it. Without `jetstream: true`,
  `jetstream` is `null` and the lists are empty.
- **An account without JetStream is not a failure**: `jetstream` is `null`,
  `jetstream_error` says why, and no stream or consumer is asked about.
- **A stream or a consumer the server does not have is not a failure**:
  its `found` is false and its `info` `null`. One the API refused for
  another reason has `found` false and what it said in `error`: a stream
  whose servers are down (`500 stream is offline`), or one the account may not
  ask about (`Permissions Violation for Publish to
  "$JS.API.STREAM.INFO.ORDERS"`). A rule that says a stream is missing should
  read `(.found | not) and .error == ""`.
- **The streams and consumers are asked about at once.** In a cluster the
  server that leads each answers, half a second late about one that is offline
  and not at all while a leader is being chosen. Shortly before the scrape's
  deadline, what is not answered yet has `found` false and the `error` `no
  answer within the scrape's time`, and the scrape has the others.

## Static targets

A [static target](STATIC-TARGETS.md) of a `nats` collector names the
server, and may set `timeout`, `retry` and `connections` under its `request`:

```yaml
interval: 1m
targets:
  - name: nats_1
    collector: nats
    target: nats1.example.com
  - name: nats_2
    collector: nats
    target: tls://nats2.example.com
```

## Limits

A scrape is bounded by its deadline, the probe's `timeout` or the scrape's
own, 30 seconds when neither is set. An answer of the JetStream API larger
than the response limit, `limits.max_response_bytes`, fails the scrape. A collector names at most
100 streams and 100 consumers, and a line of the protocol is read up to
1 MiB.

## Errors and self-metrics

A failed request is reported in the `nats` stage and follows
`error_handling.on_fetch_error`, naming the server. Causes include a server
that cannot be reached, a TLS handshake that failed, an answer that is not
from a NATS server, a login that it did not accept
(`nats1.example.com:4222 refused: Authorization Violation`), an answer past
the response limit, and a credential file that cannot be read or is empty.
A host that the target lists refuse counts in
`http_exporter_targets_refused_total` and is answered `403`. Transforms see
no status (`$status` is `null`, and Python's `response.status_code` is
`None`) and the header `Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows the request with how
it ended:

```text
Requests
  1. PING nats://nats1.example.com:4222 -> PONG after 600µs in 9ms
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a request is labelled `url="nats://nats1.example.com:4222"`, `tls://` for a
target that asks for TLS, and `http_method="PING"`.

## Limitations

- **A user and a password, or a token.** NKeys, credentials files and
  account JWTs, which sign the server's nonce, are not spoken; a server
  that takes nothing else refuses the login.
- **TLS after `INFO`.** A server set to begin with the TLS handshake
  (`handshake_first`) is not spoken to.
- **The client port, not the monitoring port.** Connections, routes,
  subscriptions and the server's memory are `/varz` and its neighbours on
  port 8222, which an `http` collector reads.
- **Streams and consumers are named, not discovered.** The account's
  counts of them are in `jetstream`.
- **One server is asked.** In a cluster, each server is a target; the
  JetStream answers are the cluster's whichever is asked.

## Troubleshooting

- **`refused: Authorization Violation`.** The account or the token is
  wrong, or the server wants an NKey or a credentials file.
- **`jetstream_error` says nothing answers the JetStream API.** JetStream
  is not enabled on the server, or not for the account logged in with.
- **`Permissions Violation for Publish`.** The account needs permission to
  publish to `$JS.API.INFO`, and to `$JS.API.STREAM.INFO.<stream>` and
  `$JS.API.CONSUMER.INFO.<stream>.<consumer>` of what the collector names.
  `Permissions Violation for Subscription`, which fails the scrape, says that
  it needs to subscribe to `_INBOX.>` as well.
- **A consumer has `found` false.** Its name is the durable's, written
  after its stream's and a slash; an ephemeral consumer has a name the
  server made, which changes.
- **`offers no TLS, which the target, with tls://, or request.tls asks for`.**
  The server has no TLS
  configured; write the target `nats://host`, or give the server a
  certificate.

## Specification

This is the `nats` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `nats` collector asks a NATS server, the probe's `target`, over the
client protocol, whether it answers and, with JetStream, how the streams
and consumers it names stand, and hands the answer to the transforms as a
JSON document. It MUST need nothing outside Go's standard library, and
MUST be opt-in, built only under the tag `request_type_nats`.

| Key | Default | Rule |
| --- | --- | --- |
| `jetstream` | `false` | Ask the JetStream API. |
| `streams` | — | At most 100 names, none twice; each 1 to 255 bytes with no blank, `.`, `*`, `>`, `/`, `\` or control character. Refused without `jetstream`. |
| `consumers` | — | At most 100, none twice, each `stream/consumer` of two such names. Refused without `jetstream`. |
| `username`, `password_file` | — | Both or neither; the file is read at each scrape, and an empty one fails it. |
| `bearer_token_file` | — | A token, read at each scrape; refused beside `username` or `password_file`. |
| `tls` | — | As for `http` (§ 42.14), used when the connection is TLS; `cert_file` and `key_file` together. |
| `limits.max_response_bytes` | § 20 | The most bytes of one message the server delivers. |
| `allowed_targets`, `denied_targets` | — | As for `http`, on the server's name before the connection and on the address it is made to (§ 26.1). |
| `retry` | — | `attempts`, `backoff`, `max_backoff`, `attempt_timeout` and `budget` (SPECIFICATION-EXPORTER.md § 3.2a): connecting alone MUST be retried, as [Retrying connections](REQUESTS-RETRIES.md#retrying-connections) says; its other keys MUST be refused. |
| `keep_connection`, `idle_timeout` | `false`, `5m` | Keep the connection between scrapes (SPECIFICATION-EXPORTER.md § 3.2b); `idle_timeout` MUST be refused without `keep_connection`, and when negative. |
| `connections.max_per_target`, `connections.max_idle_per_target` | `0`, `8` | The bounds of the connections kept (SPECIFICATION-EXPORTER.md § 3.2b); MUST be refused without `keep_connection`, and when negative, as MUST the other keys of `connections`, which are `sql`'s. |

- Any other request key MUST be refused at load, and so MUST a placeholder
  in the account's keys. A probe MUST take `timeout` and `param_<name>`
  parameters, and a static target's request block `timeout` and `retry`.
- A target MUST be `host`, `host:port`, `nats://host[:port]` or
  `tls://host[:port]`, port 4222. Another scheme, a path, a query or a
  user MUST be refused, a probe's with `400` before anything is sent and a
  static target's at load.
  The plaintext scheme, `nats://`, beside a `tls` block MUST be refused
  alike.
- A scrape MUST be one connection, a kept one with `keep_connection`, on
  which the server's `PING` MUST be answered between scrapes. A new
  connection's first line, the server's `INFO`, MUST be read first;
  what begins otherwise MUST fail the scrape as no NATS server. The
  connection MUST be turned to TLS, before anything is sent, when `INFO`
  says `tls_required`, or the target's scheme is `tls`, or the target has
  no scheme and the collector a `tls` block, verifying the target's host
  unless `tls.server_name` names another; a target that asks for TLS so, of
  a server whose `INFO` says neither `tls_required` nor `tls_available`
  MUST fail the scrape with nothing sent.
- `CONNECT` MUST carry the user and password, or the token as
  `auth_token`, or neither, with `verbose` false, `headers` and
  `no_responders` true, and MUST be followed by a `PING`; an `-ERR` MUST
  fail the scrape with what it said, and so MUST a connection closed in
  place of the `PONG`. A second `PING` MUST be timed to its `PONG` as
  `rtt_seconds`. A `PING` of the server's MUST be answered, and its `+OK`
  and later `INFO` passed over.
- With `jetstream`, the scrape MUST subscribe to an inbox of its own, of
  96 random bits, and ask `$JS.API.INFO`, then
  `$JS.API.STREAM.INFO.<stream>` for each stream and
  `$JS.API.CONSUMER.INFO.<stream>.<consumer>` for each consumer, all of
  these at once, each with an empty payload. It MUST publish to no other
  subject. An answer MUST be taken for the request whose reply subject it
  came to.
- An answer to `$JS.API.INFO` that is a status `503`, no responders, or
  the API's `error`, an `-ERR` that refuses the account the subject, and no
  answer in time MUST leave `jetstream` `null` and set
  `jetstream_error`, MUST NOT fail the scrape, and MUST end the asking:
  `streams` and `consumers` MUST then be `[]`. An `error` in answer to a
  stream or a consumer MUST give its entry `found: false` and `info: null`,
  MUST NOT fail the scrape, and MUST set the entry's `error` to the code
  and description unless the code is `404`. An `-ERR` that refuses the account
  the subject of a stream or a consumer MUST do the same with its text. One
  not answered a tenth of the scrape's time before its deadline, at most a
  second, MUST have the `error` `no answer within the scrape's time`, and the
  connection MUST NOT be kept.
- A message larger than the response limit MUST fail the scrape wrapping
  the limit's error (§ 20), before it is read; a line longer than 1 MiB,
  and an answer of the API that is no JSON, MUST fail it. What the server
  said MUST be shown with its control characters replaced, credentials
  masked, and at most 200 bytes of it.
- The scrape's deadline — the probe's `timeout`, the scrape's own, 30
  seconds when neither is set — MUST bound the whole scrape.
- The answer MUST be a JSON document of `host`, `port`, `address` (the
  address connected to), `tls`, `info` (the `INFO` as sent, without
  `nonce`), `connect_seconds` (to the first `PONG`), `rtt_seconds`,
  `jetstream` (the answer to `$JS.API.INFO` as sent, or `null`),
  `jetstream_error`, `streams` (each `name`, `found`, `error`, `info`),
  `consumers` (each `stream`, `name`, `found`, `error`, `info`) and
  `duration_seconds`. An `info` of a stream or a consumer MUST be the
  API's answer as sent.
- The decoder MUST be `json`, as for `grpc`; another decoder, and a
  transform other than `jq`, `yq` and `python`, MUST be refused at load.
- A failure MUST be reported in the `nats` stage. The scrape MUST be one
  request of a debug report and of an exported trace, shown as `PING` and
  `nats://host:port`, `tls://` for a target that asks for TLS, never with the
  password or the token. The per-request `url` label MUST be the same address,
  and `http_method` MUST be `PING`.
- `--dry-run` MUST warn of a password file, a token file, and the tls
  files of a collector that names any, that cannot be read, and MUST NOT
  fail on them.
