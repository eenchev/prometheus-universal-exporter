# AMQP

The `amqp` request type asks an AMQP 0-9-1 broker (RabbitMQ and the brokers
that speak its protocol) how deep its queues are, over AMQP itself. It hands
the answer to the transforms as a JSON document: each queue's ready messages
and consumers, and what the broker says of itself. Use it where the broker's
management API is closed or not installed but a client may connect; where
the API is open, an `http` collector reads more from it.

The type is opt-in: the default build and the published image leave it out
(see [Building with amqp](#building-with-amqp)).

## Building with amqp

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=amqp              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=amqp -t exporter:amqp .
go build -tags "$(sh tools/request-type-tags.sh '' '' amqp)" .
```

The build tag is `request_type_amqp`. A build without the type refuses a
configuration with an `amqp` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: rabbit
    request:
      type: amqp
      username: monitor
      password_file: /etc/exporter/amqp-password
      queues: [orders, emails]
    transform:
      type: jq
    metrics:
      - name: amqp_queue_messages_ready
        description: Messages ready for delivery in the queue
        items: .queues[] | select(.exists)
        expression: .messages
        labels:
          - name: queue
            expression: .name
      - name: amqp_queue_consumers
        description: Consumers of the queue
        items: .queues[] | select(.exists)
        expression: .consumers
        labels:
          - name: queue
            expression: .name
      - name: amqp_queue_exists
        description: Whether the broker has the queue
        items: .queues[] | select(.error == "")
        expression: .exists
        labels:
          - name: queue
            expression: .name
```

```text
/probe?collector=rabbit&target=rabbit1.example.com
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `amqp`. |
| `queues` | — | The queues asked about, by name, at most 100, each at most 255 bytes. Left out, the scrape logs in and asks about none, which still says whether the broker takes the login and how long it took. |
| `vhost` | `/` | The virtual host opened, at most 255 bytes. |
| `username`, `password_file` | `guest` and `guest` | The account logged in with, both or neither. The file is read at each scrape. A broker out of the box takes `guest` from its own host alone. On RabbitMQ the account needs access to the virtual host and no permission in it. |
| `tls` | — | For a connection over TLS (see [The target](#the-target)), how the broker's certificate is verified, and a client certificate, as for [any type that speaks TLS](REQUESTS-PAGINATION.md#tls). |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on the address the connection is made to. |
| `retry` | — | A connection that could not be made is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |
| `keep_connection` | `false` | Keep the connection between scrapes: see [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections). |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `connections.max_per_target` | `0` | With `keep_connection`, the most connections open to one target at once; a scrape beyond waits for one within its deadline. `0` is no limit. |
| `connections.max_idle_per_target` | `8` | With `keep_connection`, how many connections to one target stay open between scrapes. `0` keeps none. |
| `heartbeat` | `1m` | With `keep_connection`, the heartbeat asked of the broker, in whole seconds from `5s`; the broker's own when that is shorter. `0` asks for none. |

No other request key applies, and setting one is a startup error. The
queues, the virtual host and the account take no placeholder. A probe takes
`timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values).

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

## The target

The target is the broker: `host` or `host:port`, on port 5672 when it names
none; `amqp://host`, for plaintext; or `amqps://host` for TLS, on port
5671. A target without a scheme is as `amqps://` when the collector has a
`tls` block, beside which `amqp://` is refused. A path, a query, a user or another scheme is refused with `400` before
anything is sent, and a static target's when it loads. The virtual host is
the collector's `vhost`, not a path of the target.

## What a scrape does

A scrape opens one connection, logs in with the PLAIN mechanism, opens the
virtual host, and declares each queue *passively*: the broker creates
nothing, and answers how many messages are ready in the queue and how many
consumers it has. The scrape then closes the connection as the protocol
requires, or with `keep_connection` leaves it open for the next one, with
heartbeats ([Kept connections](REQUESTS-CONNECTIONS.md#kept-connections)). Nothing is published, consumed or acknowledged.

A broker answers a queue it does not have by closing the channel, so each
queue after such a one is asked on a new channel of the same connection.

## The document

```json
{
  "host": "rabbit1.example.com",
  "port": 5672,
  "address": "192.0.2.10:5672",
  "tls": false,
  "vhost": "/",
  "product": "RabbitMQ",
  "version": "4.0.2",
  "platform": "Erlang/OTP 26.2.5",
  "cluster_name": "rabbit@rabbit1",
  "server_properties": {"product": "RabbitMQ", "version": "4.0.2"},
  "mechanisms": ["PLAIN", "AMQPLAIN"],
  "connect_seconds": 0.012,
  "queues": [
    {"name": "orders", "exists": true, "messages": 42, "consumers": 3, "error": ""},
    {"name": "emails", "exists": false, "messages": null, "consumers": null, "error": ""}
  ],
  "duration_seconds": 0.015
}
```

- `queues` has an entry for each queue named, in the order they are named.
  `messages` is the messages **ready** for delivery: those delivered to a
  consumer and not yet acknowledged are not among them, as the protocol
  does not say them.
- **A queue that the broker does not have is not a failure**: its `exists`
  is false and its counts are `null`, so a rule decides what a missing queue
  means. A queue that the broker would not answer about for another reason
  (an account without access to it, or a queue that another connection
  holds exclusively) has `exists` false and what the broker said in `error`.
  So has a queue of a cluster whose node is down: RabbitMQ answers about it
  with `404` too, as `404 NOT_FOUND - queue 'orders' in vhost '/' process is
  stopped by supervisor`. A rule that says a queue is missing should read
  `(.exists | not) and .error == ""`.
- **A queue that is not answered about in time does not hold up the others.**
  For about a minute after a node of a RabbitMQ cluster is lost, the broker
  says nothing about the classic queues on it. The others are then asked
  beside them, and shortly before the scrape's deadline those left have
  `exists` false and the `error` `no answer within the scrape's time`. When no
  queue was answered about, the scrape fails.
- `product`, `version`, `platform` and `cluster_name` are the broker's
  properties of those names, and `server_properties` every one of them
  that is text.
- `connect_seconds` is how long it took to connect, log in and open the
  virtual host.

## Static targets

A [static target](STATIC-TARGETS.md) of an `amqp` collector names the
broker, and may set `timeout`, `retry` and `connections` under its `request`:

```yaml
interval: 1m
targets:
  - name: rabbit_1
    collector: rabbit
    target: rabbit1.example.com
  - name: rabbit_2
    collector: rabbit
    target: amqps://rabbit2.example.com
```

## Limits

A scrape is bounded by its deadline, the probe's `timeout` or the scrape's
own, 30 seconds when neither is set. A collector names at most 100 queues,
and a frame of the broker's is read up to 1 MiB.

## Errors and self-metrics

A failed request is reported in the `amqp` stage and follows
`error_handling.on_fetch_error`, naming the broker. Causes include a broker
that cannot be reached, a TLS handshake that failed, an answer that is not
from an AMQP 0-9-1 broker, a login that it did not accept
(`rabbit1.example.com:5672 refused the login of monitor: 403
ACCESS_REFUSED ...`), a virtual host that it does not have or that the
account may not open, and a password file that cannot be read or is empty.
A host that the target lists refuse counts in
`http_exporter_targets_refused_total` and is answered `403`. Transforms see
no status (`$status` is `null`, and Python's `response.status_code` is
`None`) and the header `Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows the request with how
it ended:

```text
Requests
  1. DECLARE-PASSIVE amqp://rabbit1.example.com:5672 -> 2 queues asked of RabbitMQ 4.0.2 in 15ms
     Amqp-Vhost: /
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a request is labelled `url="amqp://rabbit1.example.com:5672"`, `amqps://`
over TLS, and `http_method="DECLARE-PASSIVE"`.

## Limitations

- **A quorum queue or a stream without its majority reads as empty.** RabbitMQ
  answers a passive declare of one with 0 messages and 0 consumers, as it does
  for an empty queue, and nothing in the protocol tells the two apart. Alert on
  the cluster's nodes too, each a target of its own.
- **AMQP 0-9-1 only.** AMQP 1.0, which Azure Service Bus, ActiveMQ Artemis
  and RabbitMQ's 1.0 listener speak, is another protocol and is not spoken.
- **PLAIN logins only.** A broker that offers only `EXTERNAL` or another
  mechanism fails the scrape, saying which it offers. A client certificate
  can be presented for TLS, but the login is still the account's.
- **Ready messages and consumers, no more.** Unacknowledged messages,
  rates, memory and the list of queues are the management API's; the
  protocol has no method for them. Queues are named, not discovered.
- **The password goes as the protocol sends it**, in the clear on an
  `amqp://` connection. Use `amqps://` across a network that is not yours.

## Troubleshooting

- **The broker closes the connection at the login.** The account or its
  password is wrong, or the account is `guest` from another host, which
  RabbitMQ refuses unless `loopback_users` is changed. Make an account for
  monitoring.
- **`refused the virtual host "/": 530 NOT_ALLOWED`.** The account has no
  access to the virtual host; grant it, or set `vhost` to the one it has.
- **A queue has `exists` false and an `error` of `405 RESOURCE_LOCKED`.**
  The queue is exclusive to another connection, and only that connection
  may ask about it.
- **`does not speak AMQP 0-9-1`.** The port is another protocol's: the
  management API's 15672, or an AMQP 1.0 listener.

## Specification

This is the `amqp` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `amqp` collector asks an AMQP 0-9-1 broker, the probe's `target`, about
the queues it names and hands the answer to the transforms as a JSON
document. It MUST need nothing outside Go's standard library, and MUST be
opt-in, built only under the tag `request_type_amqp`.

| Key | Default | Rule |
| --- | --- | --- |
| `queues` | — | At most 100 names, each of 1 to 255 bytes with no control character, none twice. |
| `vhost` | `/` | At most 255 bytes, no control character. |
| `username`, `password_file` | `guest`, `guest` | Both or neither; the file is read at each scrape, and an empty one fails it. |
| `tls` | — | As for `http` (§ 42.14), used over TLS; `cert_file` and `key_file` together. |
| `allowed_targets`, `denied_targets` | — | As for `http`, on the broker's name before the connection and on the address it is made to (§ 26.1). |
| `retry` | — | `attempts`, `backoff`, `max_backoff`, `attempt_timeout` and `budget` (SPECIFICATION-EXPORTER.md § 3.2a): connecting alone MUST be retried, as [Retrying connections](REQUESTS-RETRIES.md#retrying-connections) says; its other keys MUST be refused. |
| `keep_connection`, `idle_timeout` | `false`, `5m` | Keep the connection between scrapes (SPECIFICATION-EXPORTER.md § 3.2b); `idle_timeout` MUST be refused without `keep_connection`, and when negative. |
| `connections.max_per_target`, `connections.max_idle_per_target` | `0`, `8` | The bounds of the connections kept (SPECIFICATION-EXPORTER.md § 3.2b); MUST be refused without `keep_connection`, and when negative, as MUST the other keys of `connections`, which are `sql`'s. |
| `heartbeat` | `1m` | `0`, or whole seconds from 5 to 65535; MUST be refused without `keep_connection`. |

- Any other request key MUST be refused at load, and so MUST a placeholder
  in `queues`, `vhost`, `username` or `password_file`. A probe MUST take
  `timeout` and `param_<name>` parameters, and a static target's request
  block `timeout` and `retry`.
- A target MUST be `host`, `host:port`, `amqp://host[:port]` or
  `amqps://host[:port]`, port 5672, and 5671 for `amqps`. Another scheme, a
  path, a query or a user MUST be refused, a probe's with `400` before
  anything is sent and a static target's at load. An `amqps` target,
  and one without a scheme of a collector with a `tls` block, whose port is
  `amqps`'s, MUST be spoken to over TLS from the first byte, and no other.
  The plaintext scheme, `amqp://`, beside a `tls` block MUST be refused
  alike.
- A scrape MUST be one connection: the protocol header of 0-9-1,
  `Connection.Start-Ok` with the PLAIN mechanism and the capability
  `authentication_failure_close`, `Connection.Tune-Ok` with the broker's
  limits and no heartbeat, or with `keep_connection` the shorter of
  `heartbeat` and the broker's, `Connection.Open` of `vhost`, and, for each
  queue in the order named, `Queue.Declare` with the passive bit alone on a
  channel. It MUST send no other method but those that open and close a
  channel and close the connection, and heartbeats on a kept one: nothing MUST be published, consumed,
  acknowledged or declared other than passively.
- A queue's `Declare-Ok` MUST give its entry `exists: true` and its
  `messages` and `consumers`. A `Channel.Close` in its place MUST give
  `exists: false` with both `null`, MUST NOT fail the scrape, and MUST set
  the entry's `error` to the reply code and text unless it says that there is
  no such queue: the code `404`, whose text from RabbitMQ (`product`) MUST
  begin `NOT_FOUND - no queue`. The queues after it MUST be asked on another
  channel.
- When a queue is not answered about within a second, or a tenth of the
  scrape's time when that is less, the queues not asked yet MUST be asked
  about at once, each on a channel no other is asked on, as far as the
  broker's channels go. A tenth of the scrape's time before its deadline, at
  most a second, the queues not answered about MUST each have `exists: false`
  and the `error` `no answer within the scrape's time`, and the connection
  MUST NOT be kept. A scrape in which no queue was answered about MUST wait to
  its deadline and fail.
- A broker that offers no PLAIN mechanism, a `Connection.Close` in answer
  to the login or to the virtual host, a connection closed at the login,
  and an answer that is no AMQP 0-9-1 MUST each fail the scrape, saying
  which. What the broker said MUST be shown with its control characters
  replaced, credentials masked, and at most 200 bytes of it. A frame larger
  than 1 MiB MUST fail the scrape.
- The scrape's deadline — the probe's `timeout`, the scrape's own, 30
  seconds when neither is set — MUST bound the whole scrape.
- The answer MUST be a JSON document of `host`, `port`, `address` (the
  address connected to), `tls`, `vhost`, `product`, `version`, `platform`
  and `cluster_name` (the broker's properties of those names, `""` for one
  it does not send), `server_properties` (each of its properties that is
  text), `mechanisms`, `connect_seconds` (to the virtual host's opening),
  `queues` (each `name`, `exists`, `messages`, `consumers`, `error`) and
  `duration_seconds`. `queues` MUST be `[]` for a collector that names
  none.
- The decoder MUST be `json`, as for `grpc`; another decoder, and a
  transform other than `jq`, `yq` and `python`, MUST be refused at load.
- A failure MUST be reported in the `amqp` stage. The scrape MUST be one
  request of a debug report and of an exported trace, shown as
  `DECLARE-PASSIVE` and `amqp://host:port`, `amqps://` over TLS, with the
  virtual host and never the password. The per-request `url` label MUST be the
  same address, and `http_method` MUST be `DECLARE-PASSIVE`.
- `--dry-run` MUST warn of a password file, and of the tls files of a
  collector that names any, that cannot be read, and MUST NOT fail on them.
