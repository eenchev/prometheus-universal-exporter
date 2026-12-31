# MQTT

The `mqtt` request type reads messages from an MQTT broker: a scrape
connects, subscribes to the collector's topics, and hands the transforms
the messages that came, as a JSON document. Use it for what devices and
services publish — sensor readings, a status topic, a broker's `$SYS`
statistics — without a bridge in between.

It stays a pull. Prometheus scrapes the exporter, the exporter asks the
broker, and the answer is what the broker sent on the collector's
subscriptions. Nothing is published, and nothing that a collector did not
subscribe to reaches the exporter. The type speaks MQTT 3.1.1, which every
broker speaks.

The type is opt-in: the default build and the published image leave it out
(see [Building with mqtt](#building-with-mqtt)).

## Building with mqtt

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=mqtt              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=mqtt -t exporter:mqtt .
go build -tags "$(sh tools/request-type-tags.sh '' '' mqtt)" .
```

The build tag is `request_type_mqtt`. A build without the type refuses a
configuration with an `mqtt` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: sensors
    request:
      type: mqtt
      topics: [sensors/+/temperature]
      username: exporter
      password_file: /etc/exporter/mqtt-password
    transform:
      type: jq
    metrics:
      - name: sensor_temperature_celsius
        items: .messages[]
        expression: .json.celsius
        labels:
          - name: sensor
            expression: .topic | split("/")[1]
      - name: sensor_reading_age_seconds
        items: .messages[]
        expression: .age_seconds
        labels:
          - name: sensor
            expression: .topic | split("/")[1]
```

```text
/probe?collector=sensors&target=mqtts://broker.example.com
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `mqtt`. |
| `topics` | — | **Required.** Up to 64 topic filters, with `+` for one level and `#` for the rest: `sensors/+/temperature`, `plant/#`. May contain `{{param_name}}` placeholders. |
| `qos` | `0` | The QoS subscribed at, 0 or 1. |
| `window` | `1s` | How long a scrape reads after subscribing. |
| `max_messages` | `1000` | Reading ends once this many messages have come, before the window has passed. |
| `username`, `password_file` | — | The account. The file is read at each connection. |
| `client_id` | made for each connection | The client identifier. |
| `persistent_session` | `false` | The broker keeps the session between scrapes (see [Between scrapes](#between-scrapes)). |
| `keep_connection` | `false` | The exporter keeps the connection between scrapes. |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `keep_alive` | `30s` | The keep alive told to the broker, which counts it in whole seconds. |
| `tls` | — | How the broker's certificate is verified, and a client certificate, as for [any type that speaks TLS](REQUESTS-PAGINATION.md#tls). |
| `limits.max_response_bytes` | `10MiB` | The most the messages of a scrape may be, together. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |
| `retry` | — | A connection that could not be made is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |

A probe takes `timeout` and `param_<name>` parameters, which fill the
placeholders of `topics` and the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). A value written into a topic is
one level of it: a value with a `/`, `+` or `#` is refused, so a probe reads
no topic that the collector did not write.

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

## The target

The target is `host`, `host:port`, `mqtt://host:port` or
`mqtts://host:port`: port 1883, and 8883 for `mqtts://`, which is TLS. A
target without a scheme is TLS too when the collector has a `tls` block,
beside which `mqtt://` is refused, and so it is beside a static target's own. A
path, a user or another scheme is refused with `400` before anything is
sent. MQTT over WebSocket is not spoken.

`mqtt://` is plaintext, the password with it, as MQTT sends it: use
`mqtts://` wherever the network is not yours.

## The document

```json
{
  "messages": [
    {"topic": "sensors/boiler/temperature", "payload": "{\"celsius\":71.5}", "json": {"celsius": 71.5}, "qos": 0, "retained": true, "age_seconds": 0.94}
  ],
  "connection": {"kept": false, "new": true, "session_present": false, "age_seconds": 1.01, "received": 1, "dropped": 0}
}
```

`payload` is the message as text, and `json` the same parsed when it is
JSON, a bare number such as `21.5` included. A payload that is not UTF-8
is in `payload_base64` in their place. `retained` says the broker sent the
message as the topic's retained one, on subscribing. `age_seconds` is how
long ago the exporter received it.

## Between scrapes

Three ways of reading, by what the collector sets.

**Neither key (the default).** Each scrape connects, subscribes, reads for
`window`, and disconnects. It sees each topic's retained message, which the
broker sends on subscribing, and whatever is published within the window.
Nothing stays connected between scrapes. This suits topics whose publishers
set the retain flag, which is what the flag is for. Set `max_messages` to
the number of topics, and a scrape ends as soon as it has them all.

**`persistent_session: true`**, with a `client_id` and `qos: 1`. Each scrape
still connects and disconnects, but the broker keeps the session: what is
published at QoS 1 while no scrape is connected is queued by the broker and
delivered to the next scrape. `messages` then holds every message since the
last scrape, in order, for a transform that counts or sums them. Topics
that you add to the collector are subscribed to at its next scrape, and
those that you remove are unsubscribed from. A broker does not say what a
session is subscribed to, so the first scrape after the exporter starts
subscribes to all of the topics again, and the broker sends their retained
messages (`retained` is `true`) once more. A topic removed while the
exporter was stopped stays with the session. The broker's queue has a limit of its own, and the session outlives the
collector: a broker keeps queueing for a `client_id` that never returns,
until its session expiry clears it.

**`keep_connection: true`.** The first scrape makes the connection and waits
`window` for the first messages. The connection then stays, and the exporter
remembers the last message of each topic that comes on it, for up to
`max_messages` topics. A scrape answers at once from what is remembered:
`messages` holds one entry per topic, sorted by topic, each with `count`,
how many messages of the topic came on this connection. This suits topics
published without the retain flag more often than a scrape's window would
catch.

```yaml
request:
  type: mqtt
  topics: [telemetry/#]
  keep_connection: true
  idle_timeout: 10m
```

There is one kept connection for each collector, broker, account and set
of topics, with placeholders filled.

- It is pinged twice in each `keep_alive`, and made again by the next scrape
  when it has ended.
- It is closed when no scrape has used it for `idle_timeout`, when a reload
  removes its collector or changes how it connects or reads (its topics,
  account, `tls`, `client_id`, `qos`, `keep_alive`, `max_messages`,
  `idle_timeout`, response limit or target policy), and at shutdown. A scrape
  that is waiting out its `window` as the reload comes is answered first.
- `connection.new` is `true` on the scrape that made it. `received` counts
  its messages, and `dropped` those of topics beyond `max_messages` or
  beyond `max_response_bytes`, counted as the document holds them.
- What is remembered is held in memory only: a restart begins again.
- The exporter keeps at most 256 such connections, and at most 64 MiB of
  messages on all of them together. Messages past that count as `dropped`.

A [debug run](DEBUGGING.md#debugging-on-the-collectors-page) of a collector
with `keep_connection` makes a connection of its own, without the
`client_id`, with which the broker would close the kept one. *(Re)use a
persistent connection* has a static target's run read the kept one. A run of
a collector with `persistent_session` has a session of its own too, which the
broker does not keep: it reads the retained messages and what comes within
the window, and leaves what is queued to the next scrape.

With several replicas of the exporter, leave `client_id` out. A broker takes
one connection per client identifier at a time, and two replicas with the
same one cut each other off, scrape after scrape. For the same reason,
`persistent_session`, which needs a fixed `client_id`, is for one exporter
only.

## Static targets

A [static target](STATIC-TARGETS.md) of an `mqtt` collector is a broker,
written as a probe's target is. Its `request` may set `timeout` and `retry`, and
`username`, `password_file` and `tls` for a broker with an account or a
certificate authority of its own.

## Limits

A scrape ends at its deadline, the probe's `timeout` or the scrape
timeout, and after 30 seconds when it has neither; `window` ends within
nine tenths of the time left, so keep it under the scrape timeout. The
messages of a scrape together, a single packet and the document are held
to `max_response_bytes`, and more fails the scrape as a limit exceeded.

## Errors and self-metrics

A broker that refuses the connection or a subscription fails the scrape,
saying which:

```text
CONNECT of mqtts://broker.example.com:8883: the broker refused the connection: not authorized
SUBSCRIBE of mqtts://broker.example.com:8883: the broker refused the subscription to "plant/#"; the account may not read it
```

A scrape in which no message came succeeds, with `messages` empty: make
the metric a required one, or alert on its absence. The password is in no
error, log line or debug report.

With `web.self_metrics.groups.per_request`, a scrape is labelled with
`mqtt://host:port` or `mqtts://host:port` and `SUBSCRIBE`. A collector's
kept connections are `http_exporter_mqtt_connections`, and those it made
`http_exporter_mqtt_connects_total`; a counter that keeps rising is a
connection that does not last.

## Limitations

- MQTT 3.1.1. MQTT 5's properties, shared subscriptions and reason codes
  are not spoken; a v5 broker serves v3.1.1 clients.
- QoS 0 and 1. A subscription at QoS 2 is not made.
- Nothing is published, a last will included.
- MQTT over WebSocket is not spoken.

## Troubleshooting

- **`messages` is empty**: the topics have no retained message, and
  nothing was published within `window`. Have the publisher set the retain
  flag, or use `keep_connection`.
- **`the broker closed the connection; another client with the same
  client_id takes a connection over`**: two clients share the collector's
  `client_id`; leave it out, or give each its own.
- **`identifier rejected`**: the broker wants a client identifier of its
  own form, or shorter; set `client_id`.
- **`http_exporter_mqtt_connects_total` keeps rising**: the broker ends
  the connection; see its log. A `keep_alive` longer than the broker
  allows, or a load balancer that drops idle connections sooner than half
  of it, are the usual reasons.

## Specification

This is the `mqtt` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `mqtt` collector subscribes to topics of an MQTT 3.1.1 broker and hands
the messages that came to the transforms as a JSON document. It MUST need
nothing outside Go's standard library, MUST be opt-in
(`request_type_mqtt`), and MUST publish nothing: the only packets it sends
are CONNECT, SUBSCRIBE, PUBACK, PINGREQ and DISCONNECT.

| Key | Default | Rule |
| --- | --- | --- |
| `topics` | — | **Required.** 1 to 64 topic filters, none twice; `#` only as the whole last level, `+` only as a whole level. Each MAY hold placeholders. |
| `qos` | `0` | 0 or 1. |
| `window` | `1s` | Not negative. |
| `max_messages` | `1000` | 1 to 100000. |
| `client_id` | made for each connection | At most 256 bytes, no control character or placeholder. |
| `persistent_session` | `false` | MUST need `client_id`; not beside `keep_connection`. |
| `keep_connection` | `false` | |
| `keep_alive` | `30s` | Not negative; told to the broker in whole seconds, a part of one counted as one, and 65535 at most. |

Of the common part it takes `username`, `password_file` (only beside
`username`), `tls`, `retry`, `allowed_targets`,
`denied_targets` and `idle_timeout` (only beside `keep_connection`, not
negative, 5m when left out, 0 never closing an idle connection); a static target's request block takes
`timeout`, `retry`, `username`, `password_file` and `tls`.

- A target MUST be `host`, `host:port`, `mqtt://host:port` or
  `mqtts://host:port`, port 1883, and 8883 for `mqtts://`. `mqtts://`, and
  a target without a scheme of a collector with a `tls` block, MUST be
  TLS. Anything else, and `mqtt://` beside a `tls` block, MUST be refused, a
  probe's with `400` before anything is sent.
- A placeholder's value written into a topic MUST be one level: empty, or
  with a `/`, `+`, `#` or control character, it MUST fail the scrape before
  anything is sent.
- A connection MUST be made with protocol level 4, the keep alive, the
  client identifier, the collector's own or `pue-` and 16 random
  hexadecimal digits, and clean session set unless `persistent_session`. A
  debug run of a collector with `persistent_session`, or that uses no kept
  connection, MUST take an identifier of its own and a clean session.
  A CONNACK that refuses MUST fail the scrape with its code's meaning,
  a code MQTT 3.1.1 does not define not being told to a probe's caller
  (§ 19.4).
  The topics MUST then be subscribed at `qos` in one SUBSCRIBE. When the
  broker said a session was present, only those that this process has not
  subscribed the session to MUST be, those it has and the collector no
  longer names MUST be unsubscribed from, and no message past
  `max_messages` MUST be acknowledged. A subscription the broker refuses
  MUST fail the scrape naming its topic. A message of QoS 1 MUST be
  acknowledged.
- Without `keep_connection`, a scrape MUST make its own connection, read
  until `window` has passed since it subscribed or `max_messages` have
  come, send DISCONNECT and close; with `persistent_session`, it MUST first
  read, without acknowledging, what the broker still sends, until the broker
  closes or a second has passed, so that no acknowledgement is lost. The window MUST end within nine tenths
  of the time the scrape has left, and one longer than half `keep_alive`
  MUST be pinged through. `messages` MUST be every message in the
  order it came.
- With `keep_connection`, the first scrape of a collector, broker, account
  and topics MUST make the connection and wait `window`; later scrapes
  MUST answer at once from what came on it, one that finds it ended
  MUST make it again, and one that waits for another scrape to make it
  MUST give up at its own deadline. The exporter MUST keep the last message of each
  topic, of at most `max_messages` topics and the response limit in bytes
  as the document holds them, and of 64 MiB over all kept connections,
  counting what it could not keep as `dropped`; MUST send a PINGREQ every
  half `keep_alive`, and give the connection up when the broker sent
  nothing for one and a half; MUST close it with DISCONNECT once no scrape
  has used it for `idle_timeout`, when a configuration no longer has its
  collector with `keep_connection` or has it with other settings than the
  connection was made with, but not before the scrape that made it has its
  answer, and at shutdown; and MUST keep at most
  256 such connections, a scrape that would make another failing.
  `messages` MUST be sorted by topic, each with `count`, the messages of
  its topic that came.
- The answer MUST be a JSON document of `messages`, each with `topic`,
  `payload` when it is UTF-8 and `payload_base64` when not, `json` when the
  payload is JSON, `qos`, `retained` and `age_seconds`; and `connection`,
  with `kept`, `new`, `session_present`, `age_seconds`, `received` and
  `dropped`. The decoder MUST be `json`. `$tls` MUST describe a TLS
  connection's certificate.
- A packet larger than the response limit, messages that together pass it
  on a scrape's own connection, and a document that passes it MUST fail
  the scrape as a limit exceeded. The deadline MUST bound a scrape, 30
  seconds when none is set.
- The password MUST be in no error, log line, trace or debug report. The
  per-request `url` label MUST be `mqtt://host:port` or `mqtts://host:port`
  and `http_method` `SUBSCRIBE`. The connections kept and made MUST be the
  collector's `http_exporter_mqtt_connections` and
  `http_exporter_mqtt_connects_total` (§ 22).
