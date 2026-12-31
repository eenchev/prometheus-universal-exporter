# WebSocket

The `websocket` request type reads messages from a WebSocket endpoint. A
scrape makes the opening handshake, sends one text message when the
collector has one (a subscription or a query), reads the messages that the
collector asks for, and closes. Use it for services that publish their state
on a socket and have no HTTP endpoint for it: a status feed, a ticker, or a
GraphQL subscription's first result.

It stays a pull: a scrape connects, reads and closes, and no connection
outlives it.

The type is opt-in: the default build and the published image leave it out
(see [Building with websocket](#building-with-websocket)).

## Building with websocket

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=websocket              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=websocket -t exporter:websocket .
go build -tags "$(sh tools/request-type-tags.sh '' '' websocket)" .
```

The build tag is `request_type_websocket`. A build without the type refuses a
configuration with a `websocket` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: queue
    request:
      type: websocket
      send: '{"op":"stats","queue":{{param_queue|json}}}'
      bearer_token_file: /etc/exporter/feed-token
    decoder:
      type: json
    transform:
      type: jq
    metrics:
      - name: queue_depth
        expression: .depth
        labels:
          - name: queue
            value: "{{param_queue}}"
```

```text
/probe?collector=queue&param_queue=orders&target=wss://feed.example.com/ws
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `websocket`. |
| `send` | — | A text message sent once the handshake is made. May contain `{{param_name}}` placeholders, written with a filter as an [http body's](REQUESTS-PATH-PARAMETERS.md#in-the-body-headers-and-query) are: `\|json`, `\|number`, `\|form`, `\|xml` or `\|raw`. |
| `read_messages` | `1` | How many messages are read (see [The answer](#the-answer)). |
| `read_window` | `5s` | How long they are waited for. |
| `subprotocols` | — | The subprotocols offered, such as `[graphql-transport-ws]`. |
| `headers` | — | Headers of the handshake; values may contain placeholders. `Host`, `Upgrade`, `Connection` and the `Sec-WebSocket-` headers are the handshake's own. |
| `bearer_token_file` | — | A token sent as `Authorization: Bearer`, read at each scrape. |
| `tls` | — | How the server's certificate is verified, and a client certificate, as for [any type that speaks TLS](REQUESTS-PAGINATION.md#tls). |
| `limits.max_response_bytes` | `10MiB` | The most the messages read may be, together. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |
| `retry` | — | A connection that could not be made is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |

A probe takes `timeout` and `param_<name>` parameters, which fill the
placeholders of `send`, the header values and the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values).

## The target

The target is the endpoint's URL: `ws://host:port/path?query` or `wss://`,
ports 80 and 443. A target without a scheme is `ws://`, or `wss://` when
the collector has a `tls` block, beside which `ws://` is refused. A user, a
fragment or another scheme is refused with `400` before anything is sent.
Logs and labels show the URL without its query, which may hold a token.

## The answer

With `read_messages: 1`, the default, the answer is the first message, as
the server sent it, for whatever decoder reads it: JSON for `jq`, text for
`regex`, the Prometheus text format for `prometheus`. Set `decoder.type`
when the content does not tell. No message within `read_window` fails the
scrape.

With more, the answer is a JSON list of the messages that came before the
window passed or the server closed, fewer than asked or none included. A
server that sent none and closed for an error, with a status other than 1000
and 1001 or without a close frame, fails the scrape, which says the status:

```json
[
  {"payload": "{\"price\":101.5}", "json": {"price": 101.5}, "binary": false},
  {"payload_base64": "AAE=", "binary": true}
]
```

`payload` is a text message, `json` the same parsed when it is JSON, and
`payload_base64` a binary one. The decoder is then `json`.

A server that greets with a message before it answers, as many
subscription protocols do, needs `read_messages` to count the greeting:
read two, and take `.[1].json`.

## Static targets

A [static target](STATIC-TARGETS.md) of a `websocket` collector is an
endpoint's URL, written as a probe's target is. Its `request` may set
`timeout` and `retry`, and `tls` for a server with a certificate authority of its own.

A `discovered_targets` entry of the collector makes the URL of each address
its sources find with a `target_template`, which it needs, a host and port
being no WebSocket target:

```yaml
interval: 1m
discovered_targets:
  - name: queue
    collector: queue
    target_template: wss://{{address}}/ws
    params:
      param_queue: orders
    discovery:
      - dns_sd:
          names: [_feed._tcp.example.com]
```

## Limits

A scrape ends at its deadline, the probe's `timeout` or the scrape
timeout, and after 30 seconds when it has neither; `read_window` ends
within nine tenths of the time left. The messages read are held to
`max_response_bytes` together, and more fails the scrape as a limit
exceeded.

## Errors and self-metrics

The scrape fails when the handshake is not answered with a 101 as RFC 6455
requires (the error names the status that the server gave), when the server
chooses a subprotocol that was not offered, and when it sends a frame that
the protocol does not allow.

```text
the handshake with wss://feed.example.com:443/ws: the server answered HTTP status 401, not 101: it does not serve a WebSocket there, or refuses this client
```

With `web.self_metrics.groups.per_request`, a scrape is labelled with the endpoint's
URL without its query, and `SEND` or `READ`.

## Limitations

- One message is sent, as text. A protocol that needs an exchange of
  several, such as an acknowledgement before the subscription, is beyond
  it.
- No extension is offered, so no message is compressed
  (`permessage-deflate`).
- A redirect in answer to the handshake is not followed, and no proxy is
  used.
- `basic_auth` and `login` are not taken; send a header.

## Troubleshooting

- **`no message came ... within request.read_window`**: the server sends
  only when asked; set `send`, or a longer window.
- **`the server closed the WebSocket with status 4401, "Unauthorized"`**: the
  server refused what was asked; the status and the reason are its own. Check
  the credential, `subprotocols` and `send`.
- **`HTTP status 400` or `403`**: many servers check the `Origin` header;
  set it in `headers`.
- **`HTTP status 200`**: the path serves a page, not a socket; check the
  target's path.

## Specification

This is the `websocket` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `websocket` collector makes a WebSocket connection (RFC 6455) to the
probe's `target`, optionally sends one text message, reads the messages
the collector asks for, and closes. It MUST need nothing outside Go's
standard library, MUST be opt-in (`request_type_websocket`), and MUST keep
no connection beyond a scrape.

| Key | Default | Rule |
| --- | --- | --- |
| `send` | — | UTF-8. MAY hold placeholders, written with the filters of an `http` body. |
| `read_messages` | `1` | 1 to 10000. |
| `read_window` | `5s` | Not negative. |
| `subprotocols` | — | HTTP tokens, none twice. |

Of the common part it takes `headers`, whose values MAY hold placeholders
and whose names may not, and which MUST NOT set `Host`, `Upgrade`,
`Connection` or a `Sec-WebSocket-` header, nor `Authorization` beside
`bearer_token_file`;
`bearer_token_file`, `tls`, `retry`, `allowed_targets` and `denied_targets`. A static target's request block
takes `timeout`, `retry` and `tls`.

- A target MUST be `ws://host[:port][/path][?query]` or `wss://`, ports 80
  and 443, or the same without a scheme, which MUST be `wss` for a
  collector with a `tls` block and `ws` otherwise. A user, a fragment, a
  blank in the path, another scheme and `ws://` beside a `tls` block MUST be
  refused, a probe's with
  `400` before anything is sent.
- The handshake MUST be a `GET` of the target's path and query with
  `Upgrade: websocket`, `Connection: Upgrade`, `Sec-WebSocket-Version: 13`,
  a `Sec-WebSocket-Key` of 16 random bytes, the collector's headers, its
  bearer token and its subprotocols, and no extension. It MUST fail the
  scrape unless the answer is a 101 with `Upgrade: websocket`, `Connection`
  holding `Upgrade`, the `Sec-WebSocket-Accept` the key makes, no
  extension, and no subprotocol but one offered; when the answer's
  first line is not an HTTP status line, as soon as it has come; and when
  its status line and headers pass 64 KiB. What the server said — that
  line, an extension or a subprotocol it chose — MUST NOT be told to a
  probe's caller (§ 19.4); the status of an answer that is no 101 MUST be.
- Every frame sent MUST be masked with a random key. A frame received
  that is masked, has a reserved bit set, is a control frame longer than
  125 bytes or not final, is of an unknown opcode, continues no message or
  begins one inside another, and a text message that is not UTF-8, MUST
  fail the scrape. A ping MUST be answered with a pong of its payload. A
  message's frames MUST be put together.
- Reading MUST end when `read_messages` have come, `read_window` has
  passed since the handshake and the message sent, or the server closed;
  the window MUST end within nine tenths of the time the scrape has left.
  A close frame of status 1000 MUST then be sent, and the connection
  closed.
- With `read_messages: 1` the answer MUST be the message's payload as it
  came, of `Content-Type: application/octet-stream` when it is binary and
  for the decoder to detect otherwise; no message MUST fail the scrape,
  naming the window, or, when the server closed, the status and the reason
  its close frame gave. With more, no message MUST fail the scrape in the same
  way when the server closed with a status other than 1000 and 1001 or
  without a close frame, and the answer MUST otherwise be a JSON list, empty
  when none came, of the messages in order, each with `payload` or, of a binary
  one, `payload_base64`, `json` when a text payload is JSON, and `binary`;
  the decoder MUST then be `json`.
- The payloads of the messages together, and the list, MUST be at most the
  response limit, more failing as a limit exceeded. The deadline MUST
  bound the whole scrape, 30 seconds when none is set.
- The per-request `url` label and what a log shows of a target MUST leave the
  query out, which may hold a credential; `http_method` MUST be `SEND` for
  a collector with `send` and `READ` otherwise. `$tls` MUST describe
  a `wss` connection's certificate.
