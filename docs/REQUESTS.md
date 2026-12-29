# Target requests

This page describes the request that an `http` collector (one with
`request.type: http`, see
[request types](CONFIGURATION.md#request-types)) makes to the discovered
target. It is not about the scrape that Prometheus makes of the exporter.

- A `graphite` collector makes the same request, with a URL built for the
  Graphite render API ([Graphite](GRAPHITE.md)).
- A `grpc` collector makes a gRPC call instead, under its own rules, which
  are described in [gRPC](GRPC.md). Its credentials, TLS keys and probe
  placeholders work as they do here.
- A token that the target issues at its own login, an OAuth 2.0 token of the
  client credentials grant, or one of a user's refresh token, is fetched
  with `request.login`. It is described with the other target credentials in
  [Logging in to a target](AUTHENTICATION.md#logging-in-to-a-target).

Each setting is on a collector's `request` block. Most can be overridden for
a single scrape through a `/probe` query parameter, which is what a
monitor's `params` map renders into.

## Contents

This page is in parts, a file each; the list below holds the sections of all
of them, in order.

- [The request URL](#the-request-url)
  - [The Host header](#the-host-header)
  - [Compression and the response size](#compression-and-the-response-size)
  - [Answers that never end](#answers-that-never-end)
- [Path parameters](REQUESTS-PATH-PARAMETERS.md#path-parameters)
  - [In the body, headers and query](REQUESTS-PATH-PARAMETERS.md#in-the-body-headers-and-query)
  - [In label values](REQUESTS-PATH-PARAMETERS.md#in-label-values)
  - [In expressions](REQUESTS-PATH-PARAMETERS.md#in-expressions)
  - [Dates and times](REQUESTS-PATH-PARAMETERS.md#dates-and-times)
  - [Since the last success](REQUESTS-PATH-PARAMETERS.md#since-the-last-success)
- [Redirects and HTTP/2](REQUESTS-CONNECTIONS.md#redirects-and-http2)
  - [What a followed redirect carries](REQUESTS-CONNECTIONS.md#what-a-followed-redirect-carries)
- [Restricting targets](REQUESTS-CONNECTIONS.md#restricting-targets)
- [Connections](REQUESTS-CONNECTIONS.md#connections)
  - [The most connections at once](REQUESTS-CONNECTIONS.md#the-most-connections-at-once)
  - [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections)
  - [Address families](REQUESTS-CONNECTIONS.md#address-families)
  - [Proxies](REQUESTS-CONNECTIONS.md#proxies)
  - [A collector's own proxy](REQUESTS-CONNECTIONS.md#a-collectors-own-proxy)
  - [Who looks the name up](REQUESTS-CONNECTIONS.md#who-looks-the-name-up)
  - [Over a Unix socket](REQUESTS-CONNECTIONS.md#over-a-unix-socket)
  - [FastCGI](REQUESTS-CONNECTIONS.md#fastcgi)
- [Retries](REQUESTS-RETRIES.md#retries)
  - [Retrying connections](REQUESTS-RETRIES.md#retrying-connections)
  - [Waiting as Retry-After asks](REQUESTS-RETRIES.md#waiting-as-retry-after-asks)
- [Accepting other statuses](REQUESTS-RETRIES.md#accepting-other-statuses)
- [Timings, TLS and the final URL](REQUESTS-RETRIES.md#timings-tls-and-the-final-url)
- [Uptime probes](REQUESTS-RETRIES.md#uptime-probes)
  - [WebSocket endpoints](REQUESTS-RETRIES.md#websocket-endpoints)
  - [Compared with blackbox_exporter](REQUESTS-RETRIES.md#compared-with-blackbox_exporter)
- [One connection per scrape](REQUESTS-RETRIES.md#one-connection-per-scrape)
- [Pagination](REQUESTS-PAGINATION.md#pagination)
- [Chained requests](REQUESTS-PAGINATION.md#chained-requests)
  - [The keys of a step](REQUESTS-PAGINATION.md#the-keys-of-a-step)
  - [Values and placeholders](REQUESTS-PAGINATION.md#values-and-placeholders)
  - [A step made on a condition](REQUESTS-PAGINATION.md#a-step-made-on-a-condition)
  - [One target only](REQUESTS-PAGINATION.md#one-target-only)
  - [The answer](REQUESTS-PAGINATION.md#the-answer)
  - [Time, retries and the response limit](REQUESTS-PAGINATION.md#time-retries-and-the-response-limit)
  - [Credentials, logins and cookies](REQUESTS-PAGINATION.md#credentials-logins-and-cookies)
  - [What a chain does not take](REQUESTS-PAGINATION.md#what-a-chain-does-not-take)
  - [Errors, self-metrics and the debug report](REQUESTS-PAGINATION.md#errors-self-metrics-and-the-debug-report)
- [Rate limiting](REQUESTS-PAGINATION.md#rate-limiting)
  - [Rate limits per host](REQUESTS-PAGINATION.md#rate-limits-per-host)
- [TLS](REQUESTS-PAGINATION.md#tls)

## The request URL

The URL requested is the probe's `target` with the collector's
`request.path` joined onto it and `request.query` added after the target's
own query.

**Scheme.** A target without a scheme is `http`. This is the normal case:
Prometheus service discovery produces `__address__` as a bare `host:port`,
and the chart's monitors pass it through as the target. `10.0.0.5:8080`,
`legacy.example:8080` and `[fd00::5]:9000` therefore all mean `http://`.

- A target that needs HTTPS says so, `https://secure.example:8443`, or a
  relabeling rule adds the scheme.
- A scheme comes before the path, the query and the fragment, so a `://`
  later in the target belongs to them:
  `app.example:8080/login?next=http://other/` has no scheme and is `http`.
- `allowed_schemes` applies to the result, so a collector that allows only
  `https` rejects a bare target instead of upgrading it.
- A static target's scheme is checked when the file loads, so a scheme that
  the collector does not allow stops the exporter instead of failing every
  scrape.
- `allowed_schemes` itself holds `http`, `https` or both, in any letter
  case. Any other entry (`htps`, `ftp`, `https://`, one with a space around
  it, an empty one) would refuse every target, and stops the exporter at
  startup instead.

**Host.** The target's host is an IP address or a name written in ASCII:
letters, digits, `.`, `-` and `_`. An internationalised name is written in
its `xn--` form, `xn--bcher-kva.example` for `bücher.example`. A target
whose host has any other character is refused with `403` before anything is
sent ([Restricting targets](REQUESTS-CONNECTIONS.md#restricting-targets) explains why).

**Path.** `request.path` is optional. Without it, and without a `path` probe
parameter, the target is requested exactly as given:
`http://legacy.example:8080` requests `/`, and
`http://legacy.example:8080/api/status` requests `/api/status`.

- A target that has a path keeps it, and `request.path` is appended after
  it, with the target's escapes kept as written: `http://h/a%2Fb` with
  `path: /x` requests `/a%2Fb/x`, not `/a/b/x`.
- A trailing slash is kept, once: `path: /` requests the root, `/`, whether
  or not the target ends in `/`.
- Nothing warns about a missing path. A target that serves nothing at `/`
  fails the probe with its own status, or returns a page that the metric
  rules cannot read.

A path is only a path. It is joined onto the target and cleaned (`a//b` and
`a/../b` become `a/b` and `b`). It cannot hold a query or a fragment, which
would be sent escaped as `%3F` and `%23` and would request a path that does
not exist. `request.path: /status?format=json` is refused at startup. A
`path` probe parameter or a static target's `request.path` that holds `?` or
`#` is refused too, with a `400` or at load. Put query parameters under
`request.query`:

```yaml
request:
  type: http
  path: /status
  query:
    format: json
```

**Escapes in a path.** A `%` followed by two hexadecimal digits in
`request.path`, in a `path` probe parameter or in a static target's
`request.path` is an escape that you wrote, and is sent as written.

- `path: /api/v4/projects/group%2Fproject` requests exactly that. The `%2F`
  is neither decoded into a second segment nor escaped again into `%252F`.
- Everything else is escaped as a path requires: a space as `%20`, `é` as
  `%C3%A9`. A `%` that begins no escape is a percent sign and is sent as
  `%25`: `/100%/x` requests `/100%25/x`.
- To send the three characters `%2F` literally, write `%252F`.
- An escaped `.` or `..` (`%2E%2E`) is sent as written too and is not
  resolved as a parent directory.
- In the `path` probe parameter, the escape is what the exporter reads after
  it decodes the probe's own URL. A monitor therefore writes
  `path=/api/group%252Fproject` on the wire, which the `params` of a
  Prometheus scrape configuration do for it.

**The target's own query.** A query that the target carries is sent byte for
byte as it was written. A bare key stays bare (`?debug`), a pair with a `;`
in it stays (`?a=1;b=2`), and the pairs keep their order and their escapes
(`?z=a%20b&a=1`). Only what could not be sent at all is escaped, in place: a
space as `%20`, a double quote, `<`, `>` and characters outside ASCII.

`request.query` is appended after it, encoded, in name order. A name that
both carry is sent twice, the target's first: `http://h/x?format=xml` with
`query: {format: json}` requests `/x?format=xml&format=json`. Which of the
two a server reads is the server's choice, so leave the name out of one of
them. (A `graphite` collector's own parameters are the exception: see
[Graphite](GRAPHITE.md#a-collector).)

### The Host header

A `Host` under `request.headers`, or a static target's, is the host that the
request is sent with. A virtual host can therefore be reached through an IP
address or an ingress:

```yaml
request:
  type: http
  headers:
    Host: status.internal.example
```

```text
/probe?target=10.0.0.5:8080&collector=legacy_text
  -> GET http://10.0.0.5:8080/status   Host: status.internal.example
```

For HTTPS, the certificate is still checked against the address that the
target names; set [`tls.server_name`](REQUESTS-PAGINATION.md#tls) to the virtual host too.

These are refused at startup, for a collector and a static target alike:

- a header value that holds a control character other than tab, such as a
  line break pasted into a token, because it could never be sent;
- a `bearer_token` or a `basic_auth` credential that holds one, and a
  `basic_auth` username that holds a colon, which a target would read as the
  end of the username
  ([Authentication](AUTHENTICATION.md#credentials-in-the-configuration));
- a header name that is not valid, such as one with a space;
- two names that are the same header in different letter case, `X-Tenant`
  and `x-tenant`, of which a scrape would otherwise send either one.

### Compression and the response size

The exporter itself asks every target for gzip and decompresses the answer,
so `Accept-Encoding` belongs to the exporter. One under `request.headers`, a
collector's or a static target's, is refused at startup, because with it set
Go would hand the decoder the compressed bytes. One that the probe carries
is never forwarded (Prometheus sends `Accept-Encoding: gzip` on every
scrape), and listing it in `forward_headers` is refused at startup.

`limits.max_response_bytes`, 10 MiB when it is not set, counts the answer as the decoder gets it, decompressed.

- An answer whose `Content-Length` is over the limit is refused before its
  body is read: `response size 5000 exceeds limit 1024`.
- An answer without a `Content-Length` is refused once reading passes the
  limit, `response size exceeds limit 1024`, because its size is then
  unknown.
- The `Content-Length` of a `HEAD` answer is the size of a body that it does
  not have, and is not held against it. Having no body, it is refused at
  load beside `decoder.type` `json` or `xml`, which fail on an empty one;
  use `none` (see [No decoder](DECODERS.md#no-decoder)).
- There is no "no limit". The largest value that can be written,
  `9223372036854775807`, is held one byte lower and reads the whole answer.
- There is no limit under 1 KiB either. A size without a unit is a number of
  bytes, and `max_response_bytes: 10`, written for 10 MiB, would fail every
  scrape. A limit from 1 to 1023 bytes is therefore refused at startup:

```text
collector "api" limits.max_response_bytes is 10 bytes, under the least, 1KiB; a size without a unit is a number of bytes, so write the unit, such as 10MiB, or leave it out, or 0, for the default, 10MiB
```

The limit bounds the body. The response's status line and headers
have their own bound, 1 MiB, which no setting changes. A target that sends
more fails the scrape as a limit does (`the response headers are larger than
1048576 bytes, the most the exporter reads of a response's headers`) and is
not retried, because it would send them again.

Over HTTP/2 ([`enable_http2`](REQUESTS-CONNECTIONS.md#redirects-and-http2)) the bound is the same,
but the error is that one, with its single attempt, only when the headers
arrive whole before they are found too large, as headers that repeat one
value do.

- Headers that pass the bound while more are still arriving make Go's HTTP/2
  client close the connection. What it then reports does not mention
  headers; it is what it reports for any answer that breaks the protocol.
- The exporter cannot tell the two cases apart, so it does not call it a
  limit. Every request that still waits for its answer on that connection
  gets the same error, whatever its own answer would have been.
- A request that gets this error is therefore retried once, as one of its
  [`retry.attempts`](REQUESTS-RETRIES.md#retries), on a connection made for it alone and closed
  after its answer. A request that only shared the connection gets its
  answer there, even when the request whose headers closed the connection is
  retried at the same moment.
- A request that gets the error a second time is not retried again, however
  many attempts are left. Its scrape fails as a failed request: `connection
  error: PROTOCOL_ERROR: the HTTP/2 connection was closed over what the
  target sent, as the connection before it was, so the request is not
  retried again; an answer whose headers are larger than 1048576 bytes, the
  most the exporter reads of a response's headers, ends this way over
  HTTP/2, so look at the size of the target's response headers first`.
- With `retry.attempts: 0`, the default, there is no retry, as for any
  failure, and the error says that the connection was closed `in answer to
  this request or to another on the same connection`. A collector that
  shares a target with one whose headers may be over the bound needs
  `retry.attempts` of at least 1 to get past it.

### Answers that never end

Some endpoints keep the answer open and send to it as things happen:
server-sent events (`text/event-stream`), and watch APIs, which send a JSON
value on each line. Read as any other answer, one of these fails the scrape
at its timeout. `request.stream` reads it for a while, ends the request, and
makes what came the answer:

```yaml
collectors:
  - name: prometheus_notifications
    request:
      type: http
      path: /api/v1/notifications/live
      accept_status: [200]
      stream:
        window: 2s
    transform:
      type: jq
    metrics:
      - name: prometheus_notifications_active
        expression: '[.[].json] | group_by(.text) | map(last | select(.active)) | length'
```

Prometheus sends an event for each notification that is active when the
client connects, and one more, with `active` false, when it is over, so the
last event of each text counts. It answers 204 when all its subscriber slots,
16 by default, are taken. That is a 2xx, which would be read as no
notifications, so `accept_status` makes it a failure.

| Key | Default | Meaning |
| --- | --- | --- |
| `window` | `5s` | How long the answer is read, from its headers on. |
| `messages` | no bound | Reading ends once this many messages have come, before the window has passed. At most 10000. |

`stream: {}` reads for 5 seconds. Reading ends with whichever comes first:
the window, the number of messages, or the server ending the answer.

- **A message** is an event in a `text/event-stream` answer. A comment, which
  servers send to keep the connection open, is none. In any other answer it
  is a line that is not blank.
- **Only whole messages are read.** One still arriving when reading ends is
  left out. An answer the server ends itself is kept as it came.
- **No message is no failure.** The answer is then empty, which the `sse` and
  `ndjson` decoders read as an empty list.
- **The window ends in time.** It is cut to nine tenths of the time the
  scrape has left, or its attempt with `retry.attempt_timeout`. Without
  `messages`, every scrape of an endless answer takes the whole window.
- **The response limit still holds.** Messages that pass
  `max_response_bytes` before reading ends fail the scrape; lower `messages`
  or `window`, or raise the limit.
- **An answer with a status the collector does not accept** is read whole, as
  without `stream`.
- **Every scrape connects anew.** What is sent between two scrapes is not
  seen, so `stream` suits an endpoint that sends the present state when a
  client connects, as Prometheus's notifications and a Kubernetes watch do.
- A server that sends its headers only with its first message is waited for
  until the scrape's timeout, and fails it when none comes.

The [`sse` decoder](DECODERS.md#server-sent-events) reads server-sent events,
and is chosen by their `Content-Type`. A watch API often answers with
`application/json`, so name the decoder:

```yaml
request:
  type: http
  path: /api/v1/pods
  query:
    watch: "1"
  stream:
    window: 2s
decoder:
  type: ndjson
```

A watch begins with an `ADDED` line for each object there is. An object that
changes or goes while the answer is read adds a `MODIFIED` or `DELETED` line,
so count the `ADDED` ones, not all lines, for the objects there were.

`stream` is refused at startup with method `HEAD`, with `decoder.type: none`,
and beside `pagination` or `then`. To check only that the endpoint answers,
use [`decoder.type: none`](DECODERS.md#no-decoder) without `stream`.
