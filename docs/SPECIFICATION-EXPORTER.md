# Prometheus Universal Exporter — Exporter Specification

This is the specification for the exporter itself: its endpoints, configuration,
decoders, transforms, limits, logging, CLI, container image and tests. The Helm
chart that deploys it has its own specification in
[SPECIFICATION-CHART.md](SPECIFICATION-CHART.md), and each request type but
`http` has its section of § 5.1 on its own page, `<TYPE>.md`, under
*Specification*, listed under
[The other request types](#the-other-request-types).

Section numbers are the ones this specification has always used, and they did not
change when it was split. Each document therefore keeps its own sections' numbers
and skips the other's, so a reference to § 33.13 or § 42.8 still points at the
same requirement it always did. A section that carried requirements for both is
present in both documents under the same number, each holding only its own half
and linking the other. The request types' specifications hold no numbers of
their own but the ones they took with them: § 5.1a, reading a directory, is
in `localfile`'s, and § 9a, gRPC answers as JSON, in `grpc`'s.

Sections about the repository as a whole — purpose, implementation order,
acceptance criteria, CI gates, documentation requirements — stay here, and name
the chart document where a chart requirement belongs to it.

The specification is in parts, a file each, in the order of its sections:

- § 1–5: Purpose, design, target discovery, the HTTP fetcher and collector configuration: this page
- [§ 6–15a: Response formats and decoders](SPECIFICATION-EXPORTER-DECODERS.md)
- [§ 16–18: Python, jq and yq transforms, and the transformation model](SPECIFICATION-EXPORTER-TRANSFORMS.md)
- [§ 19–23: Errors, limits, metric validation, self-metrics and health endpoints](SPECIFICATION-EXPORTER-METRICS.md)
- [§ 24–27: Configuration lifecycle, logging, security and concurrency](SPECIFICATION-EXPORTER-OPERATIONS.md)
- [§ 28–41: Examples, CLI, image, tests, documentation and acceptance criteria](SPECIFICATION-EXPORTER-PROJECT.md)
- [§ 42–42.3: Self-health endpoint, OTLP export and CSV transformation](SPECIFICATION-EXPORTER-OTLP.md)
- [§ 42.4–42.9: Authentication, target credentials, secret stores and OTLP TLS](SPECIFICATION-EXPORTER-AUTHENTICATION.md)
- [§ 42.10–42.10d: Per-scrape request overrides, path parameters and placeholders](SPECIFICATION-EXPORTER-REQUEST-OVERRIDES.md)
- [§ 42.12: CI, container, and chart releases](SPECIFICATION-EXPORTER-RELEASES.md)
- [§ 42.13–42.13c: Response caching, shared probes, probe limits and back-off](SPECIFICATION-EXPORTER-CACHING.md)
- [§ 42.14: Static targets](SPECIFICATION-EXPORTER-STATIC-TARGETS.md)
- [§ 42.15: Redirect following and HTTP/2 negotiation](SPECIFICATION-EXPORTER-REDIRECTS.md)
- [§ 42.15a: Environment variable expansion in configuration](SPECIFICATION-EXPORTER-ENVIRONMENT.md)
- [§ 42.16: Automated dependency updates](SPECIFICATION-EXPORTER-DEPENDENCY-UPDATES.md)
- [§ 42.17: Debugging collectors](SPECIFICATION-EXPORTER-DEBUGGING.md)

## 1. Purpose

Build a production-grade Prometheus exporter written in Go that converts what a source that was never meant for Prometheus answers — an HTTP API, a gRPC service, a Graphite server, a file on the exporter's host, on another host over SSH or in an S3 bucket, a SQL database, a Redis or Valkey server, a service that answers a line sent over TCP, an LDAP directory, a DNS name, a TLS certificate, a Kubernetes object — into Prometheus metrics.

The exporter is intended for systems that expose useful operational/status data — over HTTP, gRPC or SQL, in files, in DNS, in their certificates or in the Kubernetes API — but do not provide suitable Prometheus metrics.

The exporter MUST:

- Discover targets through Prometheus Operator `ServiceMonitor` / `PodMonitor` rather than hardcoding target URLs in the exporter configuration.
- Select a configured `collector` through a Prometheus scrape parameter, e.g. `/probe?target=<TARGET>&collector=<COLLECTOR>`.
- Reach its sources itself, each through a request type (§ 5.1): HTTP/HTTPS endpoints, including authentication, custom headers, TLS configuration, timeouts, and HTTP methods (`http`); gRPC methods (`grpc`); Graphite's render API (`graphite`); files on the exporter's host (`localfile`) or on another over SSH (`sshfile`); a command's output on another host over SSH (`sshexec`); SQL databases (`sql`); DNS lookups (`dns`); TLS handshakes (`tlscert`); NTP servers' time (`ntp`); Kubernetes API listings (`kubernetes`); objects in S3 (`s3file`); the INFO and read-only commands of Redis and Valkey servers (`redis`); the answers of text-protocol services to a line sent over TCP, over UDP or a Unix socket, and whether a port takes a connection (`tcp`); searches of LDAP directories (`ldap`); the echo replies of hosts pinged over ICMP (`icmp`); the objects and tables of SNMP agents, v1, v2c and v3 (`snmp`); and, in a build that asks for them, mail servers' sessions (`smtp`), Modbus TCP devices' registers (`modbus`), MQTT brokers' topics (`mqtt`), WebSocket endpoints' messages (`websocket`), files on FTP servers (`ftp`), the mailboxes of a mail account over IMAP (`imap`) and a mailbox over POP3 (`pop3`), a login against a RADIUS server (`radius`), the registration of a domain (`whois`), a SIP server that answers (`sip`), the queues of an AMQP broker (`amqp`), a NATS server and its JetStream (`nats`), a Kafka cluster and its consumer groups' lag (`kafka`), the sensors, chassis, event log and power draw of a server's BMC over IPMI 2.0 (`ipmi`), a MongoDB server's status, replica set and databases (`mongodb`), and a JVM's MBeans through its Jolokia agent (`jmx`), Google Cloud Monitoring's metrics (`gcpmonitoring`), Modbus RTU devices on RS-485 (`modbusrtu`), the properties of BACnet/IP devices (`bacnet`), the values of an OPC UA server's nodes (`opcua`), inverters through their Solarman loggers (`solarmanv5`), chronyd's tracking, sources and server statistics (`chrony`), and a network device's state read with gNMI's Get (`gnmi`).
- Support multiple response decoders as first-class peers.
- Support JSON, NDJSON, server-sent events, YAML, TOML, INI, XML, CSV, HTML, logfmt, Prometheus exposition format, plain text, Graphite, InfluxDB line protocol, binary layouts, protobuf messages, and Python.
- Support jq transformations for JSON.
- Support yq transformations for YAML.
- Support XPath for XML/HTML.
- Support CSS selectors for HTML.
- Support regex-based extraction for plain text.
- Support full Python as a first-class decoder/transformation mechanism, not merely as a fallback.
- Normalize all decoder output into a common internal metric representation before Prometheus exposition.
- Provide explicit handling for fetch failures, an HTTP status or any other request type's, decoding failures, transformation failures, and missing fields/keys.
- Protect against excessive response size, execution time, metric count, label count, and other cardinality/resource abuse.
- Expose exporter self-metrics for scrape, decode, transform, and configuration health.

The design MUST remain extensible so additional request types, decoders or transformation engines can be added without changing the other layers or the Prometheus output layer.

---

## 2. Core design principle

Separate the system into these conceptual layers:

```text
Prometheus Operator
        |
        | target + collector
        v
     /probe
        |
        v
  Request type
 (http, grpc, sql, ...)
        |
        v
    Response
        |
        v
    Decoder
        |
        v
 Decoded Object
        |
        v
 Transformer / Metric Extraction
        |
        v
  []Metric / MetricSet
        |
        v
 Validation / Limits
        |
        v
 Prometheus exposition
```

Important:

- A request type is a first-class component: it reaches the source and hands
  the decoder a response, which every type's later layers share (§ 5.1).
- A decoder is a first-class component.
- Python is a first-class transform, not a decoder or fallback.
- Prometheus is a first-class decoder capable of converting an existing Prometheus endpoint into the internal metric model and then applying optional filtering/renaming/label transformations.
- No decoder should emit Prometheus text directly. All decoders MUST produce a common internal representation.

---

## 3. Target discovery and scrape API

### 3.1 No hardcoded targets

The exporter configuration MUST contain collectors only. It MUST NOT contain a list of target URLs.

Example:

```yaml
collectors:
  - name: elasticsearch_cluster
    request:
      type: http
    ...
  - name: legacy_application
    request:
      type: http
    ...
```

### 3.2 Probe endpoint

Implement:

```text
GET /probe?target=<TARGET>&collector=<COLLECTOR>
```

Parameters:

- `target`: the target address/URL supplied by Prometheus relabeling. What it
  may be is the collector's request type's to say (§ 5.1): `http` requires it;
  `localfile` accepts a file or directory under its root, or no target at all.
- `collector`: required collector name.
- `method`: optional request method override (`GET`, `POST`, `PUT`, `PATCH`,
  `DELETE`, or `HEAD`).
- `path`: optional request path override.
- `timeout`: optional positive Go duration controlling the underlying target
  request for this scrape.
- `body`: optional opaque request body override. It MUST be treated as raw
  text and MUST NOT require JSON encoding.
- `insecure_skip_verify`: optional boolean override for the collector's target
  TLS setting. When `true`, the target request MUST disable server certificate
  verification for this scrape only.
- `follow_redirects`: optional boolean overriding whether the target request
  follows HTTP redirect statuses.
- `enable_http2`: optional boolean overriding whether the target request may
  negotiate HTTP/2.
- `new_connection`: optional boolean overriding whether every request of the
  probe is sent on a connection of its own (§ 42.15b).
- `ip_family`: optional `ip4`, `ip6`, `prefer_ip4` or `prefer_ip6`
  overriding the address family the probe's requests connect over
  (§ 42.15b).

When the selected collector enables caching, the exporter MUST serve a stored
result instead of contacting the target while a cached entry for the identical
request is still valid. Section 42.13 defines caching.

The exporter MUST reject missing or unknown collector names with a useful error.

`/probe` MUST accept `GET` and `HEAD`; `HEAD` runs the probe in full and
answers its status and headers without the body. Any other method MUST be
answered `405 Method Not Allowed` with `Allow: GET, HEAD`, before the target
is contacted or the probe counted in the self-metrics. Authentication, where
configured (§ 42.5), is checked first. The `method` parameter above is the
target request's method and is unrelated.

Invalid request overrides MUST return a client error. When `timeout` is absent,
the exporter MUST use the incoming scrape request context as the target request
deadline rather than a collector-configured timeout.

`target`, `collector` and every parameter the collector's request type accepts
MUST be given at most once: a probe that gives one of them more than once MUST
be answered `400` naming the parameter, before the target is contacted or the
probe counted, rather than read for one of its values. `header_<name>` is the
exception: every value of it is forwarded (§ 42.4). The value of `target`,
`collector` and of every parameter the request type accepts, `header_<name>`
and `param_<name>` among them, MUST be at most 8 KiB (8192 bytes); a longer
one MUST be answered `400` naming the parameter and the limit, without
repeating the value, so what the exporter keeps about a probe after
answering it — a failure log entry (§ 25.1), a tracked request (§ 22.1) — is
bounded by what a probe may name. A value of a `header_<name>` parameter for a
header the collector forwards (§ 42.4) that holds a control character other
than tab MUST be answered `400` naming the parameter, before the target is
contacted or the probe counted, as a configured header value with one is
refused at load; it MUST NOT be sent, retried or logged as the target's
failure. So MUST an `http`, `graphite` or `jmx` target that holds a control
character within the blanks around it, which no URL holds. A parameter no
request type accepts MUST stay
ignored, repeated or long as it may be.

#### 3.2a Probe deadline

When a probe carries `X-Prometheus-Scrape-Timeout-Seconds`, as Prometheus sends
on every scrape, the exporter MUST bound the trip to the target — the request or
file read, decoding, transforms and scripts — by that timeout less
`--probe.timeout-offset`, which MUST default to 500ms and MUST reject a
negative value as a command-line error (exit 2, before `--dry-run` or startup).
A timeout above `--probe.max-timeout`, which MUST default to 5 minutes and
MUST reject a value that is not positive as a command-line error, MUST count
as it, never overflowing, and the error of a budget that runs out MUST then
say the timeout was capped.
When the offset would leave less than half the timeout, the probe MUST keep
half. When the budget runs out the probe MUST fail in the stage that was
running, and the error MUST say that the probe's budget, with its length, ran
out, so Prometheus receives the reason before its own timeout. A budget that
runs out while a metric rule is evaluated MUST fail the probe in the
`transform` stage whatever the rule's `error_mode` (§ 18.1). A missing,
unparseable, non-positive or non-finite header — `Inf` in any spelling, as
`NaN` — MUST leave the probe unbounded by it, and so bounded by
`--probe.default-timeout` below; it MUST NOT count as the longest timeout. A
positive finite header MUST always give a budget, however small: one that
rounds to no time at all, such as `1e-10`, MUST end the probe at once rather
than count as no header. The `timeout` parameter keeps bounding the request alone; the
earlier deadline wins.

A probe without a usable header, as from curl, a script or the collectors
page without its script, MUST be bounded the same way by
`--probe.default-timeout`, whatever `timeout` parameter it gives: the
parameter bounds the request within that budget and MUST NOT lift it. The flag MUST default to 30s,
MUST reject a negative value as a command-line error like the offset, and
leaves such a probe unbounded at 0. Its error MUST name that flag rather than
Prometheus's scrape timeout, so a probe that ran out says which deadline it
had. A target that accepts the connection and never answers MUST NOT be able
to hold a probe, and its collector's `max_concurrent_probes` slot, for ever. A cache hit needs no budget, and identical probes that
share one trip (§ 42.13a) share the budget of the probe that started it, but
one with a longer budget MUST go again when the trip ran out of that one.
Static targets are not affected.

The `insecure_skip_verify` override MUST take precedence over
`request.tls.insecure_skip_verify` for the individual scrape. Invalid boolean
values MUST return HTTP 400 before the target is contacted. Disabling
certificate verification is an explicit security trade-off and MUST be
documented as unsafe for general use.

The collector MAY configure retries as follows:

```yaml
request:
  retry:
    attempts: 2
    backoff: 1s
    max_backoff: 10s
    attempt_timeout: 3s
```

`attempts` counts retries after the initial request, defaults to zero and
MUST be at most 10, in a collector and a static target; no probe parameter
sets a retry. The wait before retry `n`, the first being 0, MUST be a random
time from half to all of `backoff` doubled `n` times, and at most
`max_backoff` when that is set; `backoff` defaults to zero, no wait.
`attempt_timeout`, when set, MUST bound each attempt: one that runs out of
it, before the answer or while its body is read, MUST be retried as a
transport failure is, and its error MUST say that its `attempt_timeout`
ended it. Before each retry the exporter MUST compare the wait and the last
attempt's duration with the time left: when together they would not end
before the deadline, the retry MUST NOT be made, the last attempt's answer
or error MUST be the request's at once, and it MUST say that it was not
retried, with the wait, the attempt's duration and the time left. The
exporter SHOULD
retry transport failures and the HTTP statuses `retry.statuses` lists, which
are, when it is left out, the transient statuses `408`, `425`, `429`, and
`500` through `599`. Other HTTP statuses MUST be returned without retrying.
The types that reach a server over TCP in a protocol of its own (`tcp`,
`redis`, `tlscert`, `ldap`, `whois`, `sshfile`, `sshexec`, `sql`, `mongodb`,
`kafka`, `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`,
`amqp`, `nats`, `modbusrtu` through a gateway, `solarmanv5`, `opcua` and
`gnmi`) MUST take `retry` with `attempts`, `backoff`,
`max_backoff`, `attempt_timeout` and `budget` alone, in a collector and a
static target (`budget` in a collector alone), and MUST make a TCP
connection, or a `tcp` collector's Unix socket, again when it could not be
made, when the server closed or reset it during the TLS or SSH handshake
made at once, and, for `smtp`, `imap`, `pop3` and `ftp`, when the server
closed it before its greeting — each attempt bounded by `attempt_timeout` —
but not for a name that does not exist, a refused target, a certificate
that does not verify, a handshake or account the server refuses, nor for
anything after the client sent the server more than its handshake. The
retries of all of a scrape's connections together MUST be at most
`attempts`, and a connection made apart from the scrape that asked for it
MUST NOT be retried past that scrape's deadline.
A host name that does not exist (`NXDOMAIN`) MUST NOT be retried by any
type, and the error MUST say so; a lookup the resolver could not answer
for now MUST be retried as a failed connection is.
Every collector of a type with `retry` MUST have a retry budget,
`retry.budget`, a collector's alone: over the last 10 seconds, its retries,
those of its probes and static target scrapes together, MUST be at most
`ratio` (0.2 by default) of its requests plus `min_per_second` (1 by
default) for each of the seconds, each from 0 to 10. A request is what may
be retried: an HTTP request, page or chain step, a gRPC call, a connection
of a type that retries its connections, or a DNS question. A retry past it MUST NOT be
made, the request ending at once with what its last attempt got and saying
that the budget is spent.
`retry.statuses`, for `http`, `graphite` and `jmx`, MUST be written and checked as
`accept_status` is (§ 5.1, `http`), statuses from 100 to 599 and classes such as
`5xx`, refused in the same words, and MUST NOT take `any`; a list MUST replace the default set, not add
to it, and an empty list MUST retry no status while a transport failure is
still retried. An entry every status of which the collector accepts — the
`accept_status` in force, every 2xx without one, every status from 100 to 599
with `[any]` — MUST be refused when the
configuration loads, naming the collector, or the static target, and the
entry, since it could never take effect; a class only some of whose statuses
are accepted MUST be taken, and an accepted status MUST NOT be retried.
`retry.statuses` MUST be refused for `grpc`, in a collector and a static
target, as `retry.codes` is for every other type; a static target's MUST
replace its collector's whole, and no probe parameter sets it. A debug report
of a request with retries MUST say, after its requests, how often, how far
apart and on what it is retried, and MUST show below each request retried
the wait taken and why, or why it was not retried.
`retry.retry_after`, for `http`, `graphite` and `jmx`, MUST default to off, and off,
a `Retry-After` header MUST NOT change any wait. On, the wait before retrying
an answer of a retried status — one `retry.statuses` lists, that is not
accepted, with an attempt left — MUST be what its `Retry-After` asks for in
place of `backoff`: delta-seconds, one or more digits, or an HTTP date (RFC
9110, section 10.2.3), taken from the exporter's clock when the answer is
read, a date already past asking for no wait. A value that is neither — a
sign, a fraction, a date that does not parse — MUST be ignored and `backoff`
waited. When the wait asked would end at or after the request's deadline,
the exporter MUST NOT wait: that answer MUST be the request's answer at
once, and its `http_status` failure MUST say that it was not retried, with
the wait asked and the time left. The wait after a transport failure MUST
NOT read the header, and the resend of a login's `401` (§ 42.6a) MUST stay
as it is. `retry.retry_after` MUST be refused for `grpc`, in a collector and
a static target, as `retry.non_idempotent` is; a static target's MUST
replace its collector's and be part of its cache key, and no probe parameter
sets it. A debug report MUST say in its retry line that a `Retry-After`
replaces the backoff, and MUST show below each request retried under it the
wait taken and why — as `Retry-After` asked, or `retry.backoff` and why the
header was not used — or why it was not retried.
A refused target (§ 26.1) and response headers over their bound (§ 4) MUST
NOT be retried. An HTTP/2 connection closed for a protocol error before the
response's headers were read (§ 4) MUST be retried once, as one of
`attempts`, and MUST NOT be retried again when the retry ends the same way.
A connection that breaks while the body is read — a reset, a body shorter than
its `Content-Length` — MUST be retried as a transport failure is, unless the
probe's deadline is what ended the read, and a debug report MUST show the
attempt's status followed by the read error.
The retry loop MUST share the incoming scrape or explicit target timeout. When
a shutdown or the caller ends the wait before a retry, the
exporter MUST keep what it received: after a retryable status, that response,
so the failure is reported in the `http_status` stage with the status and the
body; after a transport failure, that failure's error, saying the wait was cut
short. A bare deadline error MUST NOT replace them.
Only a request whose method is idempotent — `GET`, `HEAD`, `OPTIONS`, `TRACE`,
`PUT` or `DELETE` — MUST be retried, unless `retry.non_idempotent` is set, since
sending a `POST` or `PATCH` again may repeat what it did; this holds for a
method a probe parameter chooses too. A collector with `retry.attempts` and a
non-idempotent method, without `retry.non_idempotent`, MUST be reported as a
configuration warning. When a target answers with a status outside `2xx`, the
logged failure SHOULD carry the start of the body, at most 256 bytes on one
line, and the probe's answer MUST NOT. What in it reads as a credential — a
`Bearer` or `Basic` credential, a JSON Web Token, and the value of a field or
parameter whose name reads as a credential's by the one rule for a name
(§ 42.17), a JSON field's written as a string in JSON, its quotes escaped,
among them, and the text or CDATA content of an XML element whose local
name reads as one — MUST be masked before it is logged, including one the 256-byte
cut runs through.

The exporter MUST validate and normalize the target according to collector request configuration.

#### 3.2b Kept connections

A collector of the `amqp`, `gnmi`, `kafka`, `ldap`, `mongodb`, `mqtt`,
`nats`, `opcua` or `redis` type MAY set `keep_connection`, `false` by
default, and with it `idle_timeout`, `5m` by default, which MUST be refused at
load without it, as MUST a negative one. Without `keep_connection` a scrape
MUST make its connection and close it. With it:

- A scrape that failed on no connection MUST leave it open, logged in, and a
  later scrape of the same collector and target MUST use it, making and
  logging in to no other. A scrape MUST read the same document either way,
  but for what tells how long connecting took.
- A connection MUST be used by one scrape at a time, and scrapes at the same
  time MUST NOT wait for each other below `connections.max_per_target`.
  (`mqtt`'s is read by all, as its page says.)
- A connection the server closed, or on which it sent what no scrape asked
  for and the protocol does not provide for, MUST be closed at once and given
  to no scrape. A scrape that fails on a connection of an earlier one MUST ask again
  once, on a new one, within its deadline, unless its time is over or an
  answer passed a limit.
- However a connection ended (closed, reset, in the middle of an answer, or
  silent), the scrape after the one that met it MUST make another. A scrape
  that ran out of time MUST close its connection. Where the system can, a
  connection on which what was sent went unacknowledged for 3 seconds MUST be
  given up. The same holds of the connections `http`, `grpc`, `sql`,
  `sshfile` and `sshexec` keep; an HTTP/2 connection that was silent for 5
  seconds MUST be pinged, and closed when no answer came within 5 more.
- A connection MUST be used only by a scrape whose account, credential files'
  contents, `tls` block and its files, target lists and type's own login keys
  are those it was made with.
- It MUST be closed, taking leave of the server as the protocol does, once no
  scrape has used it for `idle_timeout` (`0` for never), once a configuration
  no longer has its collector so, and at shutdown, which it MUST NOT hold up
  for more than two seconds.
- With `connections.max_per_target` (`0`, no limit, by default) that many at
  most MUST be open to one target of a collector, for `kafka` to one broker,
  in use, idle or being made. A scrape that finds no room MUST close an idle
  one it cannot use, or wait for one within its deadline, and then fail saying
  the limit. While it waits it MUST NOT hold idle connections others wait for.
- Those idle MUST be at most `connections.max_idle_per_target` (`8`, `0` for
  none) for one target of a collector and, with the idle connections of every
  other type's and `http`'s pools, a quarter of the files the process may
  open. Those taking leave of their servers MUST be at most a quarter more
  with the idle ones; past that a connection MUST be closed without it.
- `connections` MUST be refused without `keep_connection`, by `mqtt`, with a
  negative value, and with a key of `sql`'s other than these two. A static
  target MAY set both for itself.
- A debug run MUST make a connection of its own and leave the kept ones
  alone, unless it is a static target's that asks for them
  ([Debugging](SPECIFICATION-EXPORTER-DEBUGGING.md)).

### 3.3 Prometheus Operator integration

The project MUST provide working examples for both `ServiceMonitor` and `PodMonitor`.

The examples MUST use relabeling to:

1. Preserve the discovered target in `__param_target`.
2. Set the Prometheus `instance` label from the target.
3. Rewrite `__address__` to the exporter service address.
4. Pass the collector name through `params.collector`.

Example conceptual flow:

```text
Pod/Service
    |
    v
PodMonitor/ServiceMonitor
    |
    v
Prometheus
    |
    +--> target=<pod-or-service-address>
    +--> collector=<configured-collector>
    |
    v
Generic exporter /probe
```

### 3.4 Multiple collectors over one exporter

A single exporter deployment MUST be able to serve many collectors and many discovered targets concurrently.

---

## 4. HTTP fetcher

The HTTP fetcher is owned by the Go exporter. Python code MUST NOT perform HTTP requests as part of normal operation.

Support:

- GET
- POST
- PUT if needed by collector configuration
- Configurable request path
- Query parameters
- Request body
- Custom headers
- Authentication
- HTTP basic authentication
- Optional file-backed basic authentication credentials
- Bearer token authentication
- A login before the request, whose token is sent on it: a JSON login or the
  OAuth 2.0 client credentials or refresh token grant (§ 42.6a)
- TLS CA configuration
- Configurable target certificate verification, including an explicit
  `insecure_skip_verify` opt-out
- Optional client certificates if practical
- Fixed-delay retries for transient target request failures
- Per-scrape timeout override through the probe request parameter
- Configurable maximum response size
- Configurable redirect following, disabled by default
- Configurable HTTP/2 negotiation, disabled by default
- HTTP status handling

Example:

```yaml
request:
  type: http
  method: GET
  path: /api/status
  query:
    detail: full
  headers:
    Accept: application/json
  body: |
    raw request body for a POST or PUT
```

Target URL and collector request path MUST be combined safely.

A target without a scheme MUST be treated as `http`. Service discovery
produces `__address__` as a bare `host:port`, and monitors pass it through as
the target, so this is the common case. The decision MUST be made on the text —
no `://` means no scheme — before the target is parsed, because a URL parser
rejects `10.0.0.5:8080` outright and reads `legacy.example:8080` as the scheme
`legacy.example`. Only a `://` before the first `/`, `?` or `#` of the target
MUST count as a scheme's: `h:8080/login?next=http://other/` has no scheme and
MUST be requested as `http`, its query unchanged. IPv6 literals in brackets and credentials in the userinfo
MUST survive. `allowed_schemes` MUST apply to the result, so a bare target is
never upgraded to `https`, and to the URL of every redirect followed: a
redirect to a scheme the collector does not allow MUST fail the request,
naming the scheme, before it is followed.

When neither `request.path` nor a `path` probe parameter is given, the target
MUST be requested exactly as given, including any path it carries. A path
ending in `/` MUST keep one trailing slash and never gain a second: `path: /`
on `http://h:5066` or `http://h:5066/` requests `/`, not `//`, which a Go
server redirects or refuses.

A percent-escape written in a request path — `%` and two hexadecimal digits,
in `request.path`, the `path` probe parameter or a static target's
`request.path` — MUST be sent as written, neither decoded nor escaped again:
`path: /projects/group%2Fproject` requests `/projects/group%2Fproject`.
Everything else in the path MUST be escaped as a path, and a `%` that begins
no escape MUST be sent as `%25`. An escaped dot segment (`%2E%2E`) MUST be sent
as written and MUST NOT be resolved. The escapes of the target's own path MUST
be kept likewise.

The target's own query MUST be sent byte for byte as it was written: a bare
key MUST NOT gain a `=`, a pair containing `;` MUST NOT be dropped, and the
pairs MUST NOT be reordered or escaped anew; only a space, a double quote,
`<`, `>` and a byte outside ASCII, which cannot be sent as they are, MUST be
percent-escaped where they stand. `request.query` MUST be appended
after it, encoded, and the parameters a request type builds itself after
that. A name both the target's query and `request.query` carry MUST be sent
twice, the target's first. A pair of the target's query naming a parameter
the request type builds itself (§ 5.1, `graphite`) MUST be dropped, every
other pair left as written.

A response's status line and headers MUST be bounded at 1 MiB, apart from
the body's bound (§ 20). A response over it MUST fail the request. Over
HTTP/1 the failure MUST be a limit error that says the headers were too
large, and MUST NOT be retried. Over HTTP/2 it MUST be that same limit
error, not retried either, where
the client reports the headers as too large, which it does for a header list
it reads to its end; a header list still arriving when it passes the bound
makes the client close the connection with the protocol error it reports for
any answer that breaks HTTP/2, which cannot be told from one, and every
request waiting on that connection is handed the same error. A request
whose HTTP/2 connection is closed for a protocol error before its response's
headers are read MUST therefore be retried once, within the collector's
`retry` settings (one of `retry.attempts`, after `retry.backoff`, and not
at all with `attempts: 0`), and the retry MUST be sent on a connection of
its own, one made for it, which no other request is put on and which is
closed once the answer is read, so that a request which only shared the
connection with the answer that closed it is answered, also when the request
that drew that answer is retried at the same moment: the two retries MUST
NOT meet on one connection again. A request that draws the error a second
time MUST NOT be retried again, whatever `retry.attempts` leaves. Where the
request ends with that error it MUST fail as a transport failure, not a
limit error, and its error MUST say that response headers over the bound end
this way.

Rendering a target for a log line or an error body MUST never fail, whatever
the probe sent. A target that cannot be parsed MUST be withheld rather than
echoed, since the credentials in it could not be located to redact them.

The exporter MUST expose HTTP response status and request duration in its self-metrics.

---

## 5. Collector configuration

Recommended top-level structure:

```yaml
rate_limits: []   # optional; rate limits per host for every collector (§ 5.1, http)
defaults: {}      # optional; what this file's collectors take for keys they do not set (§ 5.0b)
collectors:
  - name: example
    metrics_prefix: example   # optional
    name_escaping: fail       # optional: fail, underscores or values
    request:
      type: http
      ...
    decoder:
      ...
    transform:
      ...
    metrics: []
    error_handling:
      ...
    limits:
      ...
    cache:
      ttl: 60s
    coalesce: true   # optional; identical probes in flight share a request (§ 42.13a)
    max_concurrent_probes: 32   # optional; trips to the targets at once (§ 42.13b)
```

A collector MUST have a unique name. Uniqueness MUST hold across the
configuration's `collectors` and every collector file (§ 5.0): a name defined
twice, in one file or in two, MUST be refused at startup, by `--dry-run` and on
reload, with an error naming the collector and both files it was defined in.

### 5.0 Collector files

The configuration MAY list further files of collectors under `collector_files`:

```yaml
collector_files:
  - shared.yaml
  - collectors.d/*.yaml
```

- Each entry MUST be a non-empty path or glob pattern. A relative entry MUST be
  resolved against the directory of the configuration file, not the working
  directory, so a configuration means the same wherever the exporter is started
  from. A plain path MUST exist and MUST NOT be a directory. A pattern MAY match
  nothing, so an empty directory of collector files is valid.
- A file matched by more than one entry MUST be read once, and the
  configuration file itself MUST NOT be read as a collector file.
- A collector file MUST be a mapping whose only keys are `collectors`, holding a
  non-empty list, and `defaults` (§ 5.0b). Any other key — the exporter-wide `web` and `otlp` settings,
  a nested `collector_files`, a misspelling — MUST be an error naming the file,
  the key and its line, so a file of collectors can never change exporter-wide
  behaviour. An empty file and an empty list MUST be errors. Unknown keys inside
  a collector MUST be rejected exactly as in the configuration.
- The collectors MUST be merged in a defined order: the configuration's own,
  then each entry's files in the order listed, a pattern's matches in file name
  order. The merged list MUST then be validated as one: defaults, the rule
  checks of § 24.2 and the Python checks of § 16 apply to a collector from a
  file exactly as to one written in the configuration.
- A mistake validation finds in a collector that a collector file defines
  MUST name that file in its text, as `collector file <path>: collector ...`,
  at startup, in `--dry-run` and on reload, since that file, not the
  configuration listing it, is the one to edit. The log line of a rejected
  reload MUST carry as `file` the collector file when every mistake of the
  reload is in that one collector file — an error of reading it included —
  and the configuration file otherwise. A problem the Python checks of § 16
  find with such a collector is a mistake of that kind and MUST be reported
  the same way, at startup, in `--dry-run` and on reload, in the order of
  the collectors; which file a problem belongs to MUST NOT be read out of
  the problem's text.
- With `collector_files`, the configuration's own `collectors` MAY be omitted;
  the merged list MUST NOT be empty.
- `${NAME}` expansion (§ 42.15a) MUST apply to collector files whenever it
  applies to the configuration.

### 5.0b Defaults for the collectors of a file

The configuration file and each collector file MAY have a top-level
`defaults` block, which gives the collectors of that file, and of no other,
the keys of it they do not set themselves:

- `defaults` MUST take exactly the keys of `request.tls`, `request.retry`,
  `request.allowed_targets`,
  `request.denied_targets`, `request.proxy_url`,
  `request.proxy_basic_auth`, `request.proxy_resolve`, `limits`,
  `error_handling`, `failure_backoff` and `cache`, each of the kind a
  collector's takes. A
  collector that writes a `proxy_url` of its own MUST leave out the
  `proxy_basic_auth` the block gives it when the block sets
  `proxy_url` too, whatever proxy it names or `direct`: those credentials
  are for the block's proxy alone, and MUST NOT be sent to another. Given
  without a `proxy_url`, the block's credentials MUST go to the collectors
  that name their own proxies, and a collector that writes `proxy_url:
  direct` MUST leave them out. A collector leaving the credentials out MUST
  NOT list `request.proxy_basic_auth` under `--dry-run`'s
  `details.collector_defaults`, and credentials no collector takes MUST be
  refused as a key that applies to no collector, saying that each collector
  names its own proxy or goes direct. A collector with a `request.unix_socket`
  or a `request.fastcgi` (§ 42.15b) MUST take none of `proxy_url`, `proxy_basic_auth` and
  `proxy_resolve` from the block, and a block's proxy key that only such collectors would take
  MUST be refused as one that applies to no collector, saying so. One that writes the credentials itself
  beside `direct` MUST be refused. A collector that writes `proxy_url:
  direct` MUST NOT take the block's `proxy_resolve`, one that writes
  `proxy_resolve` itself beside `direct` MUST be refused, and a block's
  `proxy_resolve` that only such collectors would take MUST be refused as
  one that applies to no collector, saying that each goes direct. Any other key — of a
  collector, of a request type's own, `request.type`, or of nothing — and a
  value of the wrong kind MUST be refused when the configuration loads, at
  startup, by `--dry-run` and on reload, naming the key and its line, and the
  collector file when it is in one.
- A collector MUST take a key of the block exactly when it does not write
  the key itself, at every depth, whatever value it writes but `""`, which
  is the key left out, in the collector and in the block alike: one that writes
  `limits.max_metrics` keeps the block's other limits. A list MUST be one key,
  replaced whole and never joined. A `request.tls`, `request.retry` or
  `failure_backoff` written in the block, even empty, MUST be taken as
  written by a collector that does not write it; one that writes its own
  still takes the block's keys of it that it does not write. A collector that writes `failure_backoff` with
  `enabled: false` MUST take none of the block's `failure_backoff` keys, and
  the block's own `failure_backoff.enabled: false` MUST be refused as
  `defaults.failure_backoff.enabled ...`. What a merge key (`<<`) brings in MUST count as
  written where it is merged, as the decoder reads it.
- A key of `request` MUST be given only to the collectors whose request type
  takes it (§ 5.1), and a key of `retry` only where it applies to the type, so
  collectors of several types can share a file. A key of the block that no
  collector of the file takes — because no type of theirs takes it, or each
  collector that would take it writes it or turns `failure_backoff` off — MUST
  be refused naming the key and why, since a setting nothing uses would be
  silently ignored, and a key of a `request.tls`, `request.retry` or
  `failure_backoff` block refused so MUST NOT be refused again on its own; so MUST a
  `defaults` block in a configuration file that defines no collectors of its
  own. The defaults of one file MUST NOT reach the collectors of another.
- The block MUST be given before the collectors are validated, and a
  collector MUST be validated, fingerprinted (§ 42.13) and compared on a
  reload (§ 24.1a) with the values it took as if it had written them: moving
  a value from every collector into `defaults` MUST change no collector, and
  changing a default MUST change each collector that takes it. A value of
  the block that is wrong whatever collector takes it — a limit out of its
  range, an unknown error policy, retry attempts or backoff out of range, a
  `failure_backoff` or `cache` value the collector checks refuse — MUST be
  refused once, as `defaults.<key> ...`, and not once for each collector,
  and the block then given to none; the collectors of its file MUST then not
  be validated, since without the block they would be refused for values it
  gives them. A problem validation finds with one collector in a value it
  took, and a warning it gives about one, MUST end by saying so, as `(<key>
  comes from the defaults of the file)`. The problems with the block's keys
  and values of the wrong kind MUST all be reported, in the order of the
  file, those of the blocks that check their own keys among the others.
- The request keys a collector takes MUST follow its own in the order its
  request block's keys are checked in (§ 5.1), in the order the block has
  them, so that of several keys refused the error names one the collector
  writes first, the same at every load.
- `--dry-run` MUST list under `details.collector_defaults`, for each
  collector that took any, the keys it took (§ 30.1). `${NAME}` expansion
  (§ 42.15a) MUST apply to the block as to the rest of its file, and the
  target allocator's bundle (§ 42.14d) MUST carry the files as written,
  `defaults` and all. A collector
  written on the Collectors page MUST refuse a `defaults` key, which is a key of
  a file.

### 5.0a Metrics prefix

A collector MAY set `metrics_prefix`. When set, the exporter MUST join it with
`_` to the front of every metric the collector exports: `metrics_prefix:
grafana` and a metric `statuspage_status` export `grafana_statuspage_status`.
Unset or empty, names MUST be exported exactly as declared.

The prefix MUST match `^[a-zA-Z][a-zA-Z0-9]*(_[a-zA-Z0-9]+)*$`: a letter, then
letters and digits in parts joined by single underscores. This rules out a
leading underscore (names beginning `__` are reserved by Prometheus), a trailing
one (the joining `_` would double it), `__` anywhere, `:` (reserved for
recording rules), a leading digit, and anything outside ASCII letters, digits
and `_`. The exporter adds the separator rather than expecting it in the
prefix, so a prefix is a name fragment and cannot produce a malformed name.

An invalid prefix MUST be rejected at startup, on reload and by `--dry-run`,
with a message naming the collector, the rule, an example, and that the
separator is added. A prefix that leaves no room for a name within
`limits.max_metric_name_length`, and a declared metric whose prefixed name
exceeds that limit, MUST be rejected the same way, as a rule's name without a
prefix that exceeds it is (§ 21.1); a name only known at scrape time MUST be
checked against the limit with every other exported name (§ 21).

The prefix MUST be applied in one place, to the output of whichever transform
ran — declared metrics, names emitted by a Python script, and names passed
through or renamed by a `prometheus` transform alike — and before the limits
are checked, the result is cached, or it is written to `/probe` or queued for
OTLP, so every consumer sees the same names. A histogram or summary keeps its
family under the prefixed name. The response cache MUST be keyed on the
collector definition including the prefix. The exporter's own `http_exporter_*`
metrics, including static target health metrics, MUST NOT be prefixed. Logs
and probe errors MUST name a metric rule as configured, without the prefix.

### 5.0a Sizes

Every setting that is a number of bytes — `limits.max_response_bytes`, `limits.max_output_bytes`,
`limits.max_script_memory` and
`request.max_total_bytes` — MUST accept a YAML number that is a whole number
of bytes, or a string of
a number, optionally with a fraction, followed by an optional space and unit:
`B`; `kB`, `MB`, `GB`, `TB` as powers of 1000; `KiB`, `MiB`, `GiB`, `TiB` as
powers of 1024. The unit MUST be case insensitive, the `B` MAY be left out, and
a fraction of a unit MUST be rounded down to whole bytes. Anything else MUST
fail to load naming the value and its line, and MUST NOT be read as some
other size or as the default: a negative number, as a YAML number or in a
string; an exponent in a string, or an unknown unit; a number with a fraction
and no unit,
such as `1.5`; and a size of 2^63 bytes or more, with a unit (`8388608TiB`)
or without, which is past what a size holds; and a string with space before
or after the size. A whole number of bytes MUST be read exactly, up to
2^63 - 1. A number YAML reads as one — written without quotes — MUST be the
whole number of bytes it equals however it is written: with an exponent
(`1e6`, `2.5e8`), with a fraction of zero (`1048576.0`) and with a sign
(`+1e6`), as a key of a whole number reads it (§ 24.2) and as a schema takes
it, which is handed the number and not its spelling. It MUST be read by its
digits and not as the floating-point number nearest to it:
`9007199254740993.0` is that many bytes, `9.223372036854775807e18` is the
largest size, and a fraction too small for a floating-point number to hold
is one. A number with a fraction (`1.5`, `1e-1`), a negative one (`-1e3`),
one of 2^63 or more (`1e19`), infinity and not-a-number MUST be refused,
and so MUST the same spellings in quotes:
text is held to the pattern, so `"1e3"` and `"1.0"` are no size. A whole
number written with a point or an exponent that no size holds MUST be
refused for what it is, with the message of the same number written as an
integer and shown as it is written: one under 0 (`-1e3`, `-1.0`) as
negative, and one of 2^63 or more (`1e19`, `9223372036854775808.0`) as too
large, neither as a spelling that is no size or as a number with a
fraction. Zero is not negative whatever its sign (`-0.0`), and a negative
number with a fraction (`-1.5`) is refused as the spelling it is. Reading a
number this way MUST NOT change what any other spelling is read as or
refused with, which a
test MUST show against the reading as it was over generated spellings.
The configuration schema MUST accept both forms for these
settings, and its pattern for the string MUST accept exactly the strings
the exporter does but for the range, which the exporter alone checks; a
test MUST hold the pattern and the exporter to the same verdict over a
table of spellings. The schemas and the exporter MUST give one verdict on a
number too, in every way YAML writes one, at every size key of the
configuration and of a collector file, which a test MUST find by the
pattern, but for what a schema cannot tell of the number it is handed: its
range, and a fraction written past the digits a floating-point number
holds, such as `1.00000000000000000001`, which reaches a schema as a whole
number and which the exporter MUST refuse.

### 5.1 Request types

Every collector MUST declare `request.type`, which selects how it reaches its
data. `http`, `localfile`, `graphite`, `grpc`, `sshfile`, `sql`, `dns`,
`tlscert`, `ntp`, `s3file`, `kubernetes`, `redis`, `tcp`, `ldap`, `sshexec`,
`icmp` and `snmp` are implemented, and so are the opt-in `smtp`,
`modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `radius`, `whois`, `sip`, `amqp`, `nats`, `kafka`, `ipmi`, `mongodb`, `jmx`, `gcpmonitoring`, `modbusrtu`, `bacnet`, `opcua`, `solarmanv5`, `chrony` and `gnmi`. The
type MUST be required rather than defaulted, so that no configuration means
`http` by accident. A missing type
MUST be rejected at startup and on reload with a message naming the collector,
stating that the type is required, listing the supported types and showing
`type: http` — or, in a build that left `http` out (below), the first of the
types it carries, never one the build would then refuse; an unknown type MUST
be rejected with the supported types listed.
The value MUST be written in lower case and without blanks around it, as the
schemas take it (§ 24.3): one written otherwise, `HTTP` or ` http `, MUST be
rejected, the message saying how the type it spells is written.

Each type MUST own, and the implementation MUST keep in one registry:

- the request keys it accepts. A key set on a collector that its type does not
  accept MUST be rejected, naming the key and the type, so a configuration can
  never carry a setting that is silently ignored. Keys MUST be checked before
  the type fills in defaults, so a default is never mistaken for something the
  author wrote. Of several keys a request block sets that its type does not
  take — keys of the common part, keys of other types, a key of `retry` that
  applies to other types, and unknown keys — the error MUST name the first in
  the file, whatever refuses each: an unknown key after a key the type does
  not take is refused once that key is gone, and one before it as an unknown
  key (§ 24.2a). The first in the file is the one on the earlier line, or
  further left on the same line; a key a merge key brings in is where its
  anchor has it. So MUST a collector file's, and so MUST each check that
  refuses several keys alike name the first in the file, never in an order
  that changes from one load to the next: `keepalive_interval` and
  `idle_timeout` negative, the credential files blank or with a
  placeholder, `label_selector` and `field_selector` blank, a login's
  `token` and `expires_in` blank, and a login's keys of the other type;
- the `/probe` parameters it accepts (§ 42.10). A parameter that some type
  accepts but the collector's type does not MUST be rejected with
  `400 Bad Request` naming the parameter and the type, before the target is
  contacted. A parameter no type accepts is not an override and MUST be ignored,
  as it always has been, since a monitor may carry parameters of its own;
- the keys a static target's `request` block may set (§ 42.14). A key its
  collector's type does not accept MUST be rejected at startup naming the
  target, the key, the collector and the type, and of several such keys, a
  key of `retry` among them, the first in the file. An unknown key is refused
  when the file is read, before its collector is known (§ 24.2a);
- its own validation — required keys, defaults and cross-key rules;
- its own fetch. Decoding, transforms, error policies, limits, caching and
  exposition MUST be shared by every type, so a new type adds only how bytes
  are obtained;
- what a target is for it: whether a probe or static target may leave
  `target` out, how a target is checked — a probe's failing check answered with
  `400` before anything is fetched, a static target's at load — how a target
  is shown in logs, error bodies and the `target` label of static target health
  series, the `url` and `http_method` labels of its per-request self-metrics
  (§ 22.1), and the name of the stage a failed fetch is reported under.

Every key of the request block, and of a static target's request block, MUST
be accepted by at least one type, and a test MUST enforce it, so a key cannot be
added without deciding which types it belongs to.

#### Selecting request types at build time

Which request types a binary carries MUST be decided at build time, so a build
can leave out types it does not need together with the code and libraries only
they use. A default build — no tags, and the published image — MUST carry every
type but the opt-in ones. An opt-in type is one few deployments would want
in the binary, for the libraries it links or for what it speaks: `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `radius`, `whois`, `sip`, `amqp`, `nats`, `kafka`, `ipmi`, `mongodb`, `jmx`, `gcpmonitoring`, `modbusrtu`, `bacnet`, `opcua`, `solarmanv5`, `chrony` and `gnmi`. No build
MAY carry an opt-in type unless asked for it by its tag, and the source MUST
list the opt-in types.

- Each type MUST live in a package of its own, `internal/fetch/<name>`,
  which registers it from `init` when it is imported, and whose files carry
  no request-type constraint. The one file that decides whether a build has
  the type MUST be `internal/requesttypes/<name>.go`, which imports the
  package and carries exactly the constraint
  `//go:build !select_request_types || request_type_<name>`, or, for an
  opt-in type, exactly `//go:build request_type_<name>`, so that its tag
  adds it to a default build and to a selective one alike. `http`, the type
  `internal/fetch`'s pipeline is built around, is the one exception: it
  registers from `internal/fetch/requesttype_http.go`, which MUST carry the
  same constraint as its `internal/requesttypes/http.go`. Code and imports
  that only some types need, and that `internal/fetch` holds, MUST live
  behind the constraint naming those types; code that a type package shares
  with others but `internal/fetch` does not need MUST live in a package of
  its own that only those types import, so that a build without them links
  none of it.
- What the rest of the exporter knows of a type MUST be part of the type's
  registration (`fetch.RequestType`): what every type does as its
  `Requester` interface (validating a request, fetching, checking,
  labelling and displaying a target), and what only some types have, or
  what the core needs to know, as a field of its own, such as the
  self-metric families its collectors have, its target hint, its decoder,
  its rule in the configuration schema, the templated parts of its request
  and whether the Collectors page writes it. The core (package `main`,
  `internal/config`, `internal/decode`, `internal/exporter` and
  `internal/transform`) MUST read these from the registry and MUST NOT name
  a request type, so that adding a type touches its own files and the build
  wiring alone. A test MUST find no `RequestType<Name>` constant and no
  string literal that is a request type's name in the core's non-test
  files, but for an exact allowlist of the same words meaning something
  else, each with its reason. The encoding of a templated field of one
  type, which filters it takes and whether a probe's overrides replace it
  MUST be registered by that type for the field's kind, not keyed by the
  field's place in the shared template code, and a test MUST find no
  comparison of a templated field's place with a literal in a file of
  `internal/fetch` every build compiles.
- A request key that only one type accepts MUST be that type's own: read
  into a struct its registration declares, behind the type's constraint,
  so that a build without the type does not carry it. The request block's
  common part MUST hold only `type` and the keys that several types accept,
  and a test MUST enforce it. Two types MAY each have an own key of one name,
  read into the same Go type. The configuration MUST stay as it is written,
  a type's own keys flat beside the common ones under `request`. Every build
  MUST know the own keys of every type of the tree, from a catalogue
  generated from a build with every type: a key of a type the build left out,
  set under another type, MUST be rejected as a key the type does not accept,
  in the same words as in a build with every type, and the configuration
  schema MUST describe it as that build's does.
- Code that some types share and others do not MUST be linked only by the
  builds that have one of them: in a package of its own that only those
  types import, such as what `smtp`, `imap` and `pop3` share of a login
  (`internal/fetch/mailauth`), or, in `internal/fetch`, behind a constraint
  naming each type that uses it, such as the rules and the logins of a
  request made over HTTP, which `http`, `graphite` and `jmx` share and
  `graphite` and `jmx` reach through `fetch.HTTPParts`, set only in a build
  with one of them; a build with `jmx` and neither of the others has no
  logins, which `jmx` does not take, and links nothing they need.
- A library only one type uses MUST be imported only by its package, or by
  files behind that type's constraint, so a build without the type does not
  link it; a test
  MUST list the packages a build of each other type links and find none of
  it. The gRPC and protobuf modules are `grpc`'s alone,
  `golang.org/x/crypto/ssh` is `sshfile`'s and `sshexec`'s, and
  `github.com/pkg/sftp` `sshfile`'s alone: only those types' packages and
  the packages only they import MAY import one, and the stand-in SSH server
  of their tests (`internal/sshtest`) only tests, and the test MUST also find
  each type's modules in a build of that type and in the default build. What
  `sshfile` and `sshexec` share — the SSH connection, its keys and its
  target — MUST live in a package only the two import
  (`internal/fetch/sshclient`), which imports no SFTP, so
  that a build of one carries none of the other's own code. The
  database drivers are `sql`'s, each imported only by its own file of
  `internal/fetch/sql`, an opt-in one behind its `sql_driver_<name>` tag (§ 5.1,
  `sql`), and the test MUST find none of them in a build without `sql`, the
  three default drivers and none of the opt-in ones in a build with it, the
  default build included, and an opt-in driver's modules — Snowflake's AWS
  and Azure SDKs and Apache Arrow among them — only in a build that asks for
  that driver. `dns`, `tlscert`, `ntp`, `kubernetes`, `redis`, `tcp`, `ldap`, `icmp`, `snmp`, `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `radius`, `whois`, `sip`, `amqp`, `nats`, `kafka`, `ipmi`, `mongodb`, `jmx`, `bacnet`, `opcua`, `solarmanv5` and `chrony` MUST
  import nothing outside the standard library and the module's own packages
  — no Kubernetes, Redis or LDAP client library, the stand-in servers of
  `redis`'s and `ldap`'s tests (`internal/redistest`, `internal/ldaptest`)
  and of `tcp`'s and `snmp`'s (`internal/testutil`) included — and the test MUST find none of the other
  types' modules in a build of any of them, and in a build of `tcp`, `ntp`, `snmp` or an opt-in type alone but `gnmi`, which links grpc-go and `google.golang.org/protobuf` as `grpc` does, no
  package a build of no request type lacks but the standard library's. The AWS SDK's modules, `github.com/aws/aws-sdk-go-v2` and
  `github.com/aws/smithy-go`, are `s3file`'s among the types: the test MUST
  find them in a build of `s3file` alone and its S3 client and
  configuration in the default build, and none of them in a build of any
  other one type, nor in a build of every type but `s3file`; the `snowflake` driver links the
  AWS SDK too, which only its own build may.
- A build with `-tags select_request_types` MUST carry only the types named by
  `request_type_<name>` tags. One that names none MUST fail to compile, which
  `requesttype_none.go` does with the constraint
  `select_request_types && !request_type_<a> && !request_type_<b> ...`
  listing every type.
- The source MUST keep a list of every type in the tree, whether or not the
  build carries it. A collector naming a type that exists but was left out of
  the build MUST be rejected with a message saying so, listing the types the
  build carries and naming the tag that would include it, and, for an opt-in
  type, saying that it is one, which the default build and the published
  image leave out, and naming `OPT_IN_REQUEST_TYPES`; a name that is no
  type at all keeps the unknown-type message.
- `tools/request-type-tags.sh` MUST turn a comma-separated `REQUEST_TYPES` list
  into those tags, printing nothing for an empty list and failing on a name
  that is not a type in the tree, and a second list, `SQL_DRIVERS`, into the
  `sql_driver_<name>` tags of the `sql` type's opt-in drivers, failing on a
  name that is no opt-in driver of the tree — a default driver included —
  and on drivers with a `REQUEST_TYPES` that leaves `sql` out, and a third
  list, `OPT_IN_REQUEST_TYPES`, into the `request_type_<name>` tags of
  opt-in types, added to the default build's types or to those
  `REQUEST_TYPES` lists, failing on a name that is no opt-in type of the
  tree, a type of every build included. `REQUEST_TYPES` MUST take an opt-in
  type as any other. The Dockerfile's `REQUEST_TYPES`, `SQL_DRIVERS` and
  `OPT_IN_REQUEST_TYPES` build arguments and the Makefile's variables of
  those names MUST all use it.
- `make new-request-type NAME=<name>`, with `OPT_IN=1` for an opt-in type,
  MUST add a request type to the tree with `tools/new-request-type.sh`,
  POSIX `sh`, `sed` and `awk` that macOS's run: it MUST refuse a name that
  is not lowercase letters and digits starting with a letter, or that is a
  type of the tree, before it writes anything; and it MUST write the type's
  file, under its constraint, with a `Requester` whose `Fetch` answers that
  the type is not implemented yet and an empty struct of its own keys, the
  type's tests in `internal/fetch`, `internal/exporter` and its table of
  schema rows, which pass, and `docs/<NAME>.md` with the sections of the
  other types' pages, and add the type to every list in the tree that names
  each type, then run `make schemas`. What it writes MUST put the article
  the name is read with before it, "an" before an initialism whose first
  letter's name starts with a vowel sound or a word starting with a vowel
  (`an ntp collector`, `TestAnNTP…`), "a" otherwise, an initialism being a
  Go name with two capitals or more at its start or a name without a
  vowel; `ARTICLE=a` or `ARTICLE=an` MUST override it. A type of the default
  build MUST be added to the documentation's lists that name the default
  build's types and then the opt-in ones after the last of the default
  build's, and an opt-in type last; the sorted lists of a default build's
  types the documentation quotes from the exporter's messages MUST name a
  type of the default build. Each place left to a person MUST say `TODO(<name>)`, and
  the script MUST end by printing what is left, pointing to the list in
  `docs/DEVELOPMENT.md` of the prose that names the types, which it cannot
  write. A test MUST fail while a `TODO(<name>)` of a type of the tree, or
  the not-implemented failure in the type's file, is left anywhere in the
  tree. A test MUST run it on a
  copy of the tree, for an opt-in type and a type of every build, and find
  that the copy builds and vets in the default build, with every opt-in
  type and with each new type alone, that the generated tests pass, that
  the tests comparing the lists of the types pass, that the article and
  the places in the lists are as above, and that the test of what is left
  fails in it. `make ci` MUST NOT run it.
- The types the binary carries MUST appear on the startup log line and in the
  `--dry-run` report (§ 30.1), and the `sql` type's drivers on the startup
  log line, as `sql_drivers`, empty in a build without the type.
- CI MUST vet and build each single-type selection as well as the default
  build, so no type depends on code only another type compiles;
  `make build-request-types`, which `make ci` includes, MUST run the same
  commands. `make build` MUST build the main package into
  `bin/prometheus-universal-exporter`, with the tags of `REQUEST_TYPES`, and
  the documentation that gives it MUST say where the binary lands, and MUST
  warn when `./prometheus-universal-exporter` or `./pue-allocator`, which
  a plain `go build` leaves in the repository root and `.gitignore` MUST
  ignore, is there. `make run EXAMPLE=<name>` MUST build as `make build`
  does, with the opt-in request types the example's files name on a
  `type: <name>` line added to `OPT_IN_REQUEST_TYPES`, so that the binary
  it runs is never older than the tree, and MUST then print the URL of the
  landing page, of `/static-targets/status` for every example, saying it
  shows the static targets' last scrapes for an example with static targets
  and the recent probes always, and of the first probe that the comment
  opening the example's configuration gives as `curl '<url>/probe?<query>'`,
  on `HOST:PORT`, when the collector it names is one of the example's (none
  otherwise) and its target is one a local run can reach — a host of
  `localhost`, `127.0.0.1` or `[::1]`, or a DNS name with a dot that is no
  placeholder: not one whose first label ends in `-host`, not an IP address
  but the loopback ones, not under `example.com`, `example.net`,
  `example.org` or the top-level domains `example`, `invalid`, `test`,
  `local`, `localhost`, `internal`, `lan`, `home`, `corp` or `svc` — and
  otherwise a hint, the same probe with `<your target>` for its target, and
  run `bin/prometheus-universal-exporter` with
  the example's configuration, its static target file when it has one, the
  listen address `HOST:PORT`, `127.0.0.1:8080` unless the command line sets
  them, and the flags of `ARGS`. A bare IPv6 `HOST` MUST be bracketed, in
  the listen address and the URLs (`[::1]:8080`), an already bracketed one
  kept; for `HOST=0.0.0.0` and `HOST=::` the URLs MUST be on `localhost`
  and `[::1]`, which a browser on the same machine can open, and the run
  MUST say the exporter listens on every interface; an empty `HOST` MUST
  fail with a message before anything is built. An example's name MUST come from the tree
  (`tools/run-example.sh`): a directory under `examples/` is named by the
  directory, its configuration being its `config.yaml` and its other YAML
  files its static target file and collector files, which MUST NOT be
  taken for a second configuration, `examples/config.<name>.<anything>.yaml`
  by `<name>`, and a name two examples share MUST fail, as MUST every use
  of the script, `list` among them, while the tree has a directory of YAML
  without a `config.yaml` or with two static target files; `make run` without `EXAMPLE` MUST list
  the names and exit non-zero, and an unknown name MUST fail before
  anything is built. `make ci` MUST NOT reach `run`. CI MUST
  also vet, build and test (the `internal/fetch` package) a build with every
  opt-in `sql` driver, which `make build-sql-drivers` and
  `make test-sql-drivers`, which `make ci` includes, MUST run the same; CI
  MUST lint that build with golangci-lint too, as `make lint-sql-drivers`,
  which `make ci` includes, does; a test MUST keep these lists naming every
  opt-in driver of the tree. CI MUST likewise vet, build, lint and test (the
  `internal/fetch`, `internal/exporter` and `test/repository` packages) a build with every
  opt-in type beside the default build's types, as `make
  build-opt-in-types`, `make lint-opt-in-types` and `make
  test-opt-in-types`, which `make ci` includes, do, and a test MUST keep
  their lists naming every opt-in type of the tree, and, while the tree has
  none, saying so and stopping; each single-type
  selection, an opt-in type's included, is vetted, built, linted (§ 34.33)
  and tested as below.
- Every single-type selection MUST pass its tests, and CI MUST run them:
  `go test` once under each selection's tags, over the exporter's packages
  when they are to run (§ 34.33), which `make test-request-types` runs over
  every package locally and `make ci` includes. A test that needs a request type —
  its configuration names the type, it stands in for a target of the type,
  or it asserts what only a build with the type does — MUST say so with a
  build constraint on its file, `!select_request_types || request_type_<name>`,
  with `(request_type_<a> && request_type_<b>)` in place of the one type
  where it needs two, and `!select_request_types` alone where it holds only
  with every type; it MUST NOT be skipped at run time instead. A test of one
  type MUST NOT carry a constraint of two for the sake of a row or an
  assertion that contrasts the type with another: what needs the type alone
  MUST be a test in a file with the type's constraint, which the type's own
  selection runs, and the contrast a test of its own in a file with the
  constraint it needs — the other type alone, or the two together where it
  holds only with both built. A test that holds whatever the build carries
  MUST stay without a constraint, so every selection runs it, and a test
  helper MUST be compiled exactly where something that calls it is.
- A build that left a type out MUST behave as if the type did not exist,
  apart from the message above for a collector that names it: a `/probe`
  parameter that only left-out types accept is a parameter no type accepts
  and MUST be ignored as one, and the schema the binary prints (§ 24.3)
  lists only its own types. The committed schemas are those of a default
  build, of every type but the opt-in ones and the sql type's default
  drivers alone, and the test that compares them with what the code
  generates MUST run in that build alone, not in one with an opt-in type or
  sql driver, whose schema names that type or driver as its loader takes it.
  An opt-in type's request keys are struct keys, in every build's schema;
  the default build's test that every request key belongs to a type MUST
  know them without the type, and a test in a build with the type MUST keep
  that list the type's own.

#### `http`

`type` is the only required key. Everything else is optional:

| Key | Default | Rule |
| --- | --- | --- |
| `method` | `GET` | One of GET, POST, PUT, PATCH, DELETE, HEAD, in upper case or lower case, as the schemas take it, and sent in upper case; `Get`, and a method with blanks around it, MUST be refused naming the methods. A static target's `method` alike. |
| `path` | none | Joined onto the target URL; may carry path parameters (§ 42.10a). Empty is valid, since the target URL may carry the whole path. A percent-escape in it MUST be sent as written (§ 4). |
| `query` | none | Query parameters added to the request, after the target's own query (§ 4). A name MUST NOT be empty or hold a control character, either of which MUST be refused at load; any other name is sent escaped. |
| `headers` | none | Headers sent to the target. |
| `body` | none | Raw request body. |
| `basic_auth` | none | `username` or `username_file`, and `password` or `password_file`: one of each pair at most, and no bearer token beside it. A file MUST be read at every request. A username with a colon MUST be refused (§ 42.6). |
| `bearer_token` / `bearer_token_file` | none | Mutually exclusive, and exclusive with basic authentication. |
| `login` | none | A login made before the request, whose token is sent on it (§ 42.6a). |
| `forward_authorization` | `false` | Forward the probe's `Authorization` header (§ 42.4). |
| `forward_headers` | none | Allowlist for `header_<name>` probe parameters (§ 42.4). |
| `tls` | verify | CA, client certificate and `insecure_skip_verify` (§ 42.9). |
| `retry` | none | `attempts`, from 0 to 10, `backoff`, `max_backoff` and `attempt_timeout`, each non-negative (§ 3.2a); `non_idempotent`; `statuses`, the statuses retried, `408`, `425`, `429` and `5xx` when left out; `retry_after`, off by default, waiting a retried answer's `Retry-After` in place of `backoff` (§ 3.2a). |
| `follow_redirects` | `false` | § 42.15. |
| `redirect_trusted_hosts` | none | Hosts a followed redirect may carry the request's headers, credentials and body to, and present its TLS client certificate to, besides its own origin (§ 42.15c). |
| `enable_http2` | `false` | § 42.15. |
| `new_connection` | `false` | Every request on a connection of its own, closed after its answer (§ 42.15b). |
| `ip_family` | both | The address family the requests connect over: `ip4`, `ip6`, `prefer_ip4` or `prefer_ip6` (§ 42.15b). |
| `allowed_schemes` | `http`, `https` | Schemes a target may use. Each entry MUST be `http` or `https`, in any case; any other, including an empty one and one with a space or `://` around it, MUST be refused at load naming the collector and the entry. |
| `accept_status` | every 2xx | A static target MAY set its own, replacing the collector's for it, checked at load and part of its cache key; so MAY a `grpc` target for `accept_codes`. Statuses whose answers are decoded: numbers from 100 to 599 and classes such as `2xx`, written as YAML numbers or strings, or `any` as the only entry, which MUST accept every status from 100 to 599 and no other; any other entry, `any` beside another entry and `any` in another case MUST be refused at load, naming the collector or the static target, and the schemas MUST refuse them too. An entry YAML reads as a number MUST be the status it equals however it is written — with a point, an exponent, in hex or octal, with a sign or leading zeros: `503.0`, `5.03e2`, `0x1F7`, `0o767`, `+503` and `0503` are 503 — read by its digits, as a schema reads it, in the configuration, a collector file and the static target file; an entry in quotes MUST be read as the text it is, and MUST be taken exactly when the schemas' pattern `^[1-5][xX][xX]$|^[1-5][0-9][0-9]$` takes it: a status's three digits or a class in either case; `"503.0"`, and text with a sign, leading zeros or blanks (`"0503"`, `"+503"`, `" 503 "`), MUST be refused at load with a message naming the entry and that form. The same holds for `retry.statuses`, a collector's and a static target's. A response with another status MUST fail in the `http_status` stage, and an accepted status MUST NOT be retried. |
| `allowed_targets`, `denied_targets` | none | Hosts, globs, addresses and networks its requests may and may not reach (§ 26.1). |
| `pagination` | none | Fetch the further pages of a paginated answer and merge them into one document (below). |
| `stream` | none | Read an answer that may never end for `window` (5s) or until `messages` have come (Answers that never end, below). |
| `extract`, `then` | none | Read values from the answer, and make up to 12 more requests to the same target that send them (Chained requests, below). |
| `rate_limit` | none | The most requests a second sent to one origin of the collector's targets (below). |
| `proxy_url` | the environment's | The proxy every request of the collector goes through, or `direct` (§ 42.15b). |
| `proxy_basic_auth` | none | The files of the username and the password sent to `proxy_url` (§ 42.15b). |
| `proxy_resolve` | `exporter` | Behind a proxy, whether the proxy is asked for the address the exporter looked the target up at and checked, `exporter`, or for the name, `proxy` (§ 26.1). |
| `fastcgi` | none | Send the requests as FastCGI requests to the URL's host and port, or `unix_socket`, in place of HTTP (§ 42.15b). |
| `unix_socket` | none | The absolute path of the Unix domain socket every request of the collector is sent over in place of a TCP connection to the URL's host (§ 42.15b). The `http` type's and `tcp`'s (§ 5, `tcp`), and of the request's common part. |

It MUST accept these `/probe` parameters: `method`, `path`, `timeout`, `body`,
`insecure_skip_verify`, `follow_redirects`, `enable_http2`, `new_connection`,
`ip_family`, `header_<name>` and `param_<name>`. A static
target using an `http` collector MAY set `method`, `path`, `body`, `timeout`,
`insecure_skip_verify`, `follow_redirects`, `enable_http2`, `new_connection`,
`ip_family`, `retry`, `headers`,
the basic and bearer credential keys, `accept_status`, `login` and
`rate_limit`. No probe parameter MAY set or change `login` or `rate_limit`.
Neither a probe parameter nor a static target MAY set `proxy_url`,
`proxy_basic_auth` or `proxy_resolve`, nor `unix_socket`, which `defaults` MUST NOT set
either.

##### Pagination

`request.pagination` MUST fetch the pages of a paginated answer after the
first and merge them into one JSON document, which the decoder, the
transform and the limits MUST read as the trip's one answer: the first page,
with the array `items` names holding the items of every page, in order. It
is the `http` type's alone, and neither a static target nor a probe
parameter MAY set or change it. Its keys:

| Key | Default | Rule |
| --- | --- | --- |
| `type` | none | Required: `link`, `next_url`, `cursor`, `page` or `offset`, in lower case and without blanks around it; any other spelling MUST be refused naming the five. |
| `items` | none | Required: a jq path to the array of a page's items, such as `.items` or `.`. An expression that is not one path of keys and indexes — evaluated against `null` at load, it fails or names other than one place — MUST be refused at load. |
| `next` | none | Required with `next_url` and `cursor`, refused with the others: a jq expression over the page, with `$status` and `$headers` bound as in a rule, giving the next URL or cursor. |
| `param` | none | Required with `cursor`, `page` and `offset`, refused with the others: the query parameter the cursor, page number or offset is sent in. A name with a control character, and a `request.query` key that is the same name in any case, MUST be refused at load. |
| `start` | 1 for `page`, 0 for `offset` | `page` and `offset` only, not negative: the first page's number or offset, sent on the first page. `start: 0` with `page` MUST number the pages from 0. |
| `size` | the items received | `offset` only, not negative: how far the offset moves from one page to the next. `0` MUST be taken as the key left out, beside any type, the offset moving on by the items the page held. |
| `max_pages` | 10 | From 1 to 1000: the most pages one trip fetches, the first included. |

A key that does not apply to the type MUST be refused at load naming it and
how the type finds its next page, and so MUST `pagination` with method
`HEAD`, whose answers have no body. Every refusal MUST name the collector.
The pages are read as JSON: a collector with `pagination` MUST decode with
`json`, a `decoder.type` left out or `auto` MUST become `json`, and any other
MUST be refused at load.

The next page MUST be: for `link`, the target of the `Link` header's link
whose first `rel` lists `next`, compared without regard to case (RFC 8288),
a comma or semicolon inside a quoted value separating nothing and a malformed
link skipped without hiding the others; for `next_url`, the URL `next` gives;
both resolved against the URL the page that names them was read from, where
its redirects led unless they left the target's origin, without a fragment. For `cursor`, it MUST be the URL of the page before with `param`
set to the text `next` gives, a number as its text; for `page`, `param` one
more than the page before's, from `start`; for `offset`, `param` moved on
from `start` by the number of items the page before held, or by `size`. A
parameter of the target's query or of a next URL that is `param` in any case
MUST be dropped where `param` is set, and `param` MUST be sent last. `next`
giving `null`, `false` or `""` MUST end the pages, more than one value or
another kind MUST fail the trip, the expression's values read no further
than the second and its run ended by the trip's deadline, and a login's
`token` and `expires_in` expressions likewise by the second value and the
login's deadline, so that an expression without end holds no trip, and so MUST items that are neither an array
nor missing or `null`, which are no items.

The pages MUST end at the first that names no next page — no `rel="next"`,
no next URL or cursor, or, for `page` and `offset`, no items — or at
`max_pages`. A trip that stops at `max_pages` while the last page named
another page, or for `page` and `offset` held items, MUST NOT fail: its
answer MUST be the pages fetched, the trip MUST be counted in
`http_exporter_pagination_max_pages_reached_total` and logged at warn level
through the failure log (§ 25.1), with the pages and `max_pages`, and the end of
it logged when a trip of that collector and target fetches every page again.
Every page fetched by a trip that ends with an answer MUST be counted in
`http_exporter_pages_fetched_total` (§ 22).

Every page MUST be a request of the collector's own, made as the first is:
the same method, body, headers, credentials, forwarded headers, TLS
settings, retries, redirect rules and target policy (§ 26.1), the policy
checked on each page's connections. A next page whose scheme, host or port
— a port left out being its scheme's — is not the first page's MUST fail the
trip before it is asked for, since it would be sent the target's
credentials, and so MUST a next page whose URL a page of the trip already
had, and, for `page` and `offset`, a page whose items, not none, are those of
the page before it. The trip MUST fail too where `items` leads to no place on
the first page to put the merged items. The one exception is the virtual host of the request's `Host` override,
a collector's `request.headers` `Host` or a static target's, the latter
replacing the former: a next page with the first page's scheme, the
`Host`'s host (in any case) and the `Host`'s port, its scheme's when the
`Host` names none, MUST be fetched from the first page's host and port, with
the same `Host`, and MUST NOT be fetched by looking the virtual host up; a
next page on another port or scheme of it MUST still fail the trip. The probe's `timeout` and the trip's deadline MUST cover every page
together. The response limit (§ 20) MUST hold each page, the pages' bodies
added up, failing the trip after the page that takes them past it, and the
merged document, each failure a limit failure (`ErrLimitExceeded`).

A first page that is not JSON, or answered with a status the collector does
not accept, MUST be the answer as it came, failing in the `decode` or the
`http_status` stage as without pagination. A later page answered with such
a status MUST be the trip's answer, with its status, headers and body,
failing in the `http_status` stage with an error that names its number and
its URL, with credential query values masked:
`received HTTP status 503 on page 3 of request.pagination, <url>`. A later
page that is not JSON, or whose request failed, MUST fail the trip naming
the page. An answer of one page MUST be the page byte for byte; the merged
document of several MUST be written again as JSON, each number as it was
written, the first page's status and headers, without its
`Content-Length`.

##### Answers that never end

`request.stream` MUST read the body of an answer whose status the collector
accepts until `messages` (1 to 10000; no bound when left out or 0) have come,
`window` (not negative; 5s when left out or 0) has passed since its headers,
or the server ends it, and MUST then end the request. The window MUST end
within nine tenths of the time the attempt has left. A message is an event
with data in an answer of `Content-Type: text/event-stream`, and otherwise a
line that is not blank. When the exporter ends the reading, the answer MUST
be the whole messages that came, no more than `messages`, and MUST be empty
when none came, which is no failure of the request. An answer the server ends
MUST be kept as it came. A connection that breaks MUST fail the request as
without `stream`, and messages past the response limit (§ 20) MUST fail it as
a limit failure naming both keys, also when the last of `messages` is the one
that passes it. What came after the last of `messages` MUST NOT count. No connection MAY outlive the scrape. It is
the `http` type's alone, and the load MUST refuse it with method `HEAD`, with
`decoder.type: none`, and beside `pagination` or `then`.

##### Chained requests

`request.then` MUST make, after the collector's own request, the chain's
first, named `first`, 1 to 12 more requests in order, all to the target's
origin, each able to send values read from the answers before it. It is the
`http` type's alone; any other type MUST refuse it, and neither a static
target nor a probe parameter MAY set or change `then`, `extract` or
`answer`.

A step's keys are `name` (required, `^[a-z_][a-z0-9_]*$`, unique, not
`first`), `when`, `method` (`GET`, `HEAD`, `POST`, `PUT` or `PATCH`; `GET`, or
`POST` with a body, when left out), `path` or `url`, `query`, `headers`,
at most one of `body`, `form` and `json`, `accept_status`, `extract`,
`forwarded_headers` (`true`), and for a fan-out `for_each`, `concurrency` (1 to 16, 4), `max_items` (1 to
1000, 100) and `on_item_error` (`fail` or `skip`, `fail`). The load MUST
refuse, naming the collector, the step and the key: a step past the
twelfth; a name taken twice or not of the pattern; a `path` with a scheme
or a host; a `url` that is not one `{{chain.<name>}}` placeholder alone;
two bodies; `concurrency`, `max_items` or `on_item_error` without
`for_each`; a second step with `for_each`; `for_each` naming a value that is
not a `json` value of an earlier step; a header named `Authorization` or
the one the login sends its token in; more than 16 values in a step's
`extract`, a value read twice, and a value read from more than one place;
a `{{chain.<name>}}` sent, or a `$chain.<name>` read by a `when`, before a
step reads the value, and a value no step sends, fans out over or reads in
its `when`; a `when` that does not compile, that reads a variable other than
`$chain.<name>` and `$params`, or that is on the last step under
`answer: last`; `{{each}}`, `{{each.<field>}}` and
`{{each_index}}` outside a fan-out step; `then` beside `pagination`,
`redirect_trusted_hosts` or `cache.revalidate: true`; and `answer` without
`then`. The schemas MUST refuse the same where JSON Schema can say it. The
same checks MUST run under `--dry-run`, which MUST list each step with the
values it reads and sends.

A value MUST be read as a `steps` login reads one (`regex`, `json`, `form`,
`header` or `cookie`), a `json` value MAY also be a list. A value not found
or empty MUST fail the step naming the step and the value, unless it is
`optional`, when it MUST be the empty text. A value MUST be written into
its place escaped as that place needs, as a probe parameter's is: one path
segment in `path`, a query value in `query`, as written in a header, by its
filter in `body`. No value MAY be written to the log but in the URL of a
request logged at debug level, and a `secret` one MUST be shown as `***`
wherever a URL, a header, an answer's start, an error, a span or a debug
report would show it.

A step's `when`, a jq expression over the values read so far, `null` for one
not found, and the probe's parameters, MUST be evaluated once, before the
step. `true` MUST make the step and `false` skip it; anything else, and an
expression that fails, MUST fail the step without a request, its error
quoting no `secret` value. A skipped step MUST make no request, MUST NOT be
counted, and MUST be `null` in the document of `answer: all`, a fan-out `[]`,
and left out of `$steps`; the debug report and the diagram MUST show it as
skipped. A later step that sends a value it would have read MUST fail without
a request, naming both, unless the value is `optional`; a `for_each` over one
MUST make no request.

Every request of a chain, redirects included, MUST go to the target's
origin. A link a step sends as its `url` MUST be resolved against the URL of
the answer it came from, and one to another origin MUST fail the step in
the `target_policy` stage. A redirect to another origin MUST be refused the
same way, for the first request too. A `request.login` MAY go to its own
URL.

A fan-out MUST make one request per entry, no more than `concurrency` at
once and of the first `max_items` entries; a cut MUST NOT fail the trip,
and MUST be counted in `http_exporter_chain_items_cut_total` and logged at
warn level through the failure log. Under `fail`, the first item that fails
MUST fail the trip, and the items still running MUST be cancelled; under
`skip`, it MUST be kept in the document as `{"each": …, "error": …}` and
counted, and the items that failed MUST be summed in one warning per trip.
An empty list MUST make no request, and the values the step reads MUST then
be empty lists. An item whose entry has no value for a placeholder the step
sends, or an empty one in its `path`, MUST fail without a request, and so MUST
a step whose `path` sends an `optional` value that was not found. The
answers kept for `answer: all` MUST be held to `max_response_bytes` as they
come, and a fan-out that passes it MUST fail the trip, under `skip` too. The
values a trip reads MUST be held to `max_response_bytes` together in the same
way, whatever `answer` is, and the headers and URLs held of a fan-out's items
to 16 MiB together.

The trip's response MUST be the last step's answer under `answer: last`,
the default, and under `answer: all` one JSON document keyed by step name,
each `{"status": …, "body": …}` or for a fan-out a list in item order; the
decoder MUST then be `json`, and `$status` and `$headers` the first
request's. Neither a fan-out nor a step with `when` MAY be the last step
under `answer: last`.

The chain MUST share one budget, the trip's deadline; a probe's `timeout`
MUST bound the chain. A step that fails MUST fail the trip in the stage its
request's failure has, its error starting with `step "<name>"`, and for a
fan-out item with its place, entry and the number of items. Every request
MUST carry the collector's credentials and be signed as the collector signs,
and the forwarded headers, but a step with `forwarded_headers: false` MUST
carry of those a forwarded `Authorization` and `Host` alone;
a login MUST log in again for a refused token at most once per trip, and
every fan-out item refused that token MUST be sent again with the new one; a
trip whose login failed MUST NOT log in again; the
steps of a trip MUST share a cookie jar that starts empty. A chain MUST be
one trip to the cache, shared probes and `failure_backoff`, and its result
MUST NOT be revalidated. Each step MUST be counted by `collector` and `step`
in `http_exporter_chain_requests_total`,
`http_exporter_chain_step_failures_total` and, for a fan-out,
`http_exporter_chain_items` (§ 22), and with the per-request self-metrics
`http_exporter_chain_step_duration_seconds`. The debug report, the Collectors
page and the chained collectors' page MUST show the chain step by step, the pages as a
workflow diagram in which each state has its word as well as its colour, and
a fan-out's cancelled items are counted apart from those that went through.
A page of its own (`?view=chains` of the status page), linked under *Insights* while
a collector is chained, MUST show each chained collector's last trip that was not a
debug run, and say whether a static target's scrape, naming it, or a probe
made it, with its target as the log shows it. With several chained collectors
a dropdown MUST choose the one shown, marking those whose last trip failed and
starting at the first of them, and a refresh MUST keep the choice; without
JavaScript all of them MUST show. In allocator mode this page and those of
the request types MUST NOT be linked, and MUST name the Target Allocator's,
which shows every exporter's.

A table with column headings on any page of the exporter or the Target
Allocator MUST show at most its first 15 rows, of those a filter leaves, with
a button that shows 15 more at each press and how many of the rows are shown.
A refresh MUST keep how far a table was extended, a link to a row beyond those
shown MUST extend the table to it, and without JavaScript every row MUST show.

##### Rate limiting

`request.rate_limit` MUST bound how fast the collector asks one origin of its
targets. It is the `http`, `graphite` and `jmx` types' alone; a collector of any
other type that sets it MUST be refused at load as setting a key that does
not apply to its type. Its keys:

- `requests_per_second`, **required**: a number greater than 0; 0, a
  negative number, NaN and an infinity MUST be refused at load, naming the
  collector and the key.
- `burst`: how many requests MAY be sent at once after a pause, at least 1;
  0 or less MUST be refused at load. Left out, it MUST be 1, filled in when
  the configuration loads.

- The limit MUST be kept for each pair of collector and origin — the scheme,
  the host in lower case, and the port, the scheme's own when the URL leaves
  it out — so that two collectors asking one host are limited apart and one
  collector's requests never wait on another's. A static target's own
  `rate_limit` MUST replace the collector's for its requests, both keys
  together, `burst` 1 when it leaves it out, and MUST have a limit of its
  own for each origin, apart from the one the collector's other targets
  share there.
- Every request sent MUST take a turn, against the origin it is sent to:
  each attempt of `retry`, each page of `pagination`, each hop of a followed
  redirect, once the redirect's checks have passed, and each request of a
  `login`. A turn MUST come at once while the bucket, which holds `burst`
  turns and fills again at `requests_per_second`, has one, and otherwise
  when it fills enough for one.
- A request whose turn would come at or past its deadline — the probe's or
  the scrape's, with the probe's `timeout`, or a login's own — MUST fail at
  once, without waiting, with an error naming the limit, the origin, the
  wait and the time left, and MUST NOT be retried:
  `rate limit of 2 requests per second for http://legacy.example:80 would
  delay the request past its deadline: it would wait 1.5s for its turn, and
  800ms is left; ...`. A wait cut short MUST give its turn back.
- A debug run's requests (§ 42.17) MUST take their turns as any other's, and
  MUST NOT be counted in the collector's self-metrics (§ 22).
- The buckets MUST be bounded: one that has filled again MAY be forgotten,
  holding nothing a new one would not, and no more than 10,000, and one for
  each static target, MUST be kept,
  the least recently used forgotten first beyond that. A reload MUST forget
  the buckets of the collectors it removed, and the exporter's shutdown
  every bucket.

###### Rate limits per host

The top-level `rate_limits` list MUST bound how fast the `http` and
`graphite` requests of every collector together ask a host. Each entry has:

- `name`, **required**: a name as a collector's is (§ 5), unique among the
  entries; an entry without one, with an invalid one, or with the name of
  another MUST be refused at load.
- `hosts`, **required**, at least one: host names, matched in any case and
  without a final dot; IP addresses, matched in canonical form, an IPv6 one
  with or without brackets; and `*.example.com` wildcards, which MUST match
  every subdomain of `example.com`, at any depth, and MUST NOT match
  `example.com` itself. An IPv4 address mapped into IPv6 MUST be matched, in
  an entry and in a request's URL, as the IPv4 address. A request's IPv6 zone
  MUST be ignored. An internationalised name MUST be matched in its `xn--`
  form, the only form a request that takes a turn names it in, since a
  request whose host has a character outside ASCII is refused before it is
  sent (§ 26.1). A host with a scheme, a port, a path, a `*` anywhere but a
  leading `*.`, a wildcard over an IP address, an IPv6 zone, or a character
  outside ASCII, the last refused naming the character and saying to write
  the `xn--` form, MUST be refused at load. A host, in canonical form —
  `::ffff:10.0.0.1` and `10.0.0.1` one host, as `XN--BCHER-KVA.example.` and
  `xn--bcher-kva.example` are — MUST be listed once across every entry;
  listed twice it MUST be refused at load, naming both entries. A host that a
  wildcard of an earlier entry matches — an exact name or a narrower wildcard
  under it — MUST be refused at load, naming both entries and saying to list
  the narrower entry first, since the later entry could never apply to it;
  listed before the broader wildcard it MUST be accepted. A host that a
  wildcard of its own entry matches MUST be accepted.
- `rate_limit`, **required**: the keys of `request.rate_limit`, checked as
  they are and refused at load as they would be, naming the entry, `burst`
  filled in as 1 when left out.

- An entry MUST match a request by the host of its URL alone, on every port
  and scheme. The first entry, in the list's order, whose hosts match MUST
  apply; a request MUST take a turn under at most one entry.
- Every `http`, `graphite` and `jmx` request that `request.rate_limit` counts — each
  attempt, page, followed redirect hop, against the host it goes to, and
  login request — MUST take a turn from the bucket of the entry its host
  matches, one bucket for each entry whichever of its hosts a request goes
  to, from any collector, probe or static target, in addition to the turn
  it takes under its collector's or static target's own `rate_limit`, after
  it. The turn MUST be taken, waited for and refused as under
  `request.rate_limit`, with an error naming the entry and the host:
  `rate limit of 5 requests per second of rate_limits entry "billing_api"
  for api.billing.example would delay the request past its deadline: ...`.
  A request refused under one limit MUST give back the turn it took under
  the other.
- Requests of every other type MUST NOT take a turn under an entry.
- A debug run's requests MUST take their turns, and MUST NOT be counted in
  the entries' self-metrics (§ 22).
- A reload MUST keep the bucket of an entry it leaves as it was, its name,
  hosts and `rate_limit` alike, and MUST start an entry it changes from a
  full bucket. It MUST forget the bucket and the counts of an entry it
  removes, and the exporter's shutdown every bucket and count.
- The entries in force MUST be those of the latest configuration in force:
  of two reloads close together, the entries of the earlier MUST NOT be put
  in force after those of the later, however the two followings interleave.
  So MUST the collectors and static targets in force that the request types
  keeping connections across scrapes, and the collectors' own
  `request.rate_limit`, follow.
- An entry's bucket MAY be kept by each exporter process alone: several
  replicas, behind the allocator (§ 42.14d) or otherwise, MAY together ask
  an entry's hosts up to their number times its `requests_per_second`.
  NOTE: per-process buckets are intended, as they need no state shared
  between replicas; the documentation MUST say so and how to keep within a
  quota.

#### The other request types

Every request type but `http` has its section of § 5.1 on its own page,
under *Specification*, so that a change to one type is a change to one
page. Each holds what is the type's alone — its keys, what a target is for
it, its fetch and what it answers — and is held to the rules above, which
every type shares, as it is to the rest of this specification:

- [`amqp`](AMQP.md#specification)
- [`bacnet`](BACNET.md#specification)
- [`chrony`](CHRONY.md#specification)
- [`dns`](DNS.md#specification)
- [`ftp`](FTP.md#specification)
- [`gcpmonitoring`](GCPMONITORING.md#specification)
- [`gnmi`](GNMI.md#specification)
- [`graphite`](GRAPHITE.md#specification)
- [`grpc`](GRPC.md#specification)
- [`icmp`](ICMP.md#specification)
- [`imap`](IMAP.md#specification)
- [`ipmi`](IPMI.md#specification)
- [`jmx`](JMX.md#specification)
- [`kafka`](KAFKA.md#specification)
- [`kubernetes`](KUBERNETES.md#specification)
- [`ldap`](LDAP.md#specification)
- [`localfile`](LOCALFILE.md#specification)
- [`modbus`](MODBUS.md#specification)
- [`modbusrtu`](MODBUSRTU.md#specification)
- [`mongodb`](MONGODB.md#specification)
- [`mqtt`](MQTT.md#specification)
- [`nats`](NATS.md#specification)
- [`ntp`](NTP.md#specification)
- [`opcua`](OPCUA.md#specification)
- [`pop3`](POP3.md#specification)
- [`radius`](RADIUS.md#specification)
- [`redis`](REDIS.md#specification)
- [`s3file`](S3FILE.md#specification)
- [`sip`](SIP.md#specification)
- [`smtp`](SMTP.md#specification)
- [`snmp`](SNMP.md#specification)
- [`solarmanv5`](SOLARMANV5.md#specification)
- [`sql`](SQL.md#specification)
- [`sshexec`](SSHEXEC.md#specification)
- [`sshfile`](SSHFILE.md#specification)
- [`tcp`](TCP.md#specification)
- [`tlscert`](TLSCERT.md#specification)
- [`websocket`](WEBSOCKET.md#specification)
- [`whois`](WHOIS.md#specification)
