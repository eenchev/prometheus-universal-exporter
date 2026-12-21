# Target requests — Retries, statuses, timings and uptime probes

This is a part of [Target requests](REQUESTS.md), whose
[Contents](REQUESTS.md#contents) lists the sections of every part.

---

## Retries

Retries are configured in the collector, and a
[static target](STATIC-TARGETS.md) may replace any of their keys:

```yaml
request:
  retry:
    attempts: 2            # retries after the initial request, at most 10
    backoff: 1s            # the most the wait before the first retry may be
    max_backoff: 10s       # the most any wait may be (optional)
    attempt_timeout: 3s    # the most time one attempt may take (optional)
```

**Waits.** The wait before a retry doubles at each retry, and each is a
random time from half to all of it: with `backoff: 1s`, the first retry
waits 0.5–1s, the second 1–2s, the third 2–4s, and no wait is longer than
`max_backoff` when it is set. The randomness spreads out the retries of
many probes that failed at the same moment, so that a target that comes
back is not sent all of them at once. `backoff: 0s`, the default, retries at
once.

**Time per attempt.** Without `attempt_timeout`, one attempt may take all
the time the probe has, and a target that hangs leaves none for a retry:
`attempts: 2` is then one attempt. With it, an attempt that runs out of its
`attempt_timeout`, before the answer or while its body is read, is retried
as a failed connection is, and the error of the last one says that its
`attempt_timeout` ended it. Set it to a share of the probe's time, such as
the scrape timeout divided by `attempts + 1`.

**The probe's deadline.** Retries share the timeout of the scrape or target,
so they never extend it. A retry that could not end in time is not made:
when the wait and an attempt as long as the last one would not end before
the deadline, the request ends at once with what the last attempt got. Its
error, or the failed `http_status` stage of its answer, says why:

```
received HTTP status 503, not retried: a wait of 3.2s and an attempt as long as the last, 1.4s, would not end within the 2.1s left of the probe's time
```

**The retry budget.** A collector's retries, those of its probes and static
targets together, are bounded by its requests: over the last 10 seconds, at
most `ratio` of its requests, and `min_per_second` more for each second,
whatever its requests. A request is what may be retried: each HTTP request,
page and chain step, each gRPC call, each connection of a type that
[retries its connections](#retrying-connections) and each
[DNS question](DNS.md#the-question). When most of a collector's targets
fail at once, their retries so stop multiplying what they are sent, while a
single target that fails is still retried. It is on by default:

```yaml
request:
  retry:
    attempts: 2
    budget:
      ratio: 0.2          # the default: a fifth of the requests may be retried
      min_per_second: 1   # the default: and one retry a second whatever the requests
```

- A retry past the budget is not made, and the request ends at once with
  what its last attempt got: `not retried: the collector's retry budget is
  spent: 14 retries in the last 10s, of 20 requests, the most retry.budget
  allows (ratio 0.2, min_per_second 1)`.
- `http_exporter_retries_refused_total{collector}` counts those.
- `ratio: 10` refuses no retry made within 10 seconds of its request,
  since a request makes at most 10; one made later, after long waits, is
  counted against the requests sent since and `min_per_second`. `ratio: 0`
  with `min_per_second: 0` refuses them all. Both are at most 10.
- The budget is the collector's: a static target cannot set its own. A
  reload starts every collector's budget afresh. A
  [debug probe](DEBUGGING.md#debug-probes) is held to the budget as it
  stands, and spends none of it.

The exporter retries transport failures and the HTTP statuses that
`retry.statuses` lists. By default these are the transient ones: `408`,
`425`, `429` and `5xx`. Other HTTP statuses are returned immediately.

- Three failures are not retried, because the same request would fail in the
  same way: a target that the collector's lists
  [refuse](REQUESTS-CONNECTIONS.md#restricting-targets), response headers over
  [their bound](REQUESTS.md#compression-and-the-response-size), and a host
  name that does not exist (`NXDOMAIN`), whose error ends `not retried: the
  name does not resolve`. A lookup the resolver could not answer for now,
  `SERVFAIL` or a timeout, is retried.
- An HTTP/2 connection closed for a protocol error before the answer's
  headers were read is retried once, on a new connection, because the error
  may be for the answer of another request on that connection. The second
  such error ends the request.
- A connection that breaks while the body is being read (reset, or closed
  before the length it promised) counts as a transport failure and is
  retried too, unless the probe's time has run out. A
  [debug probe](DEBUGGING.md#debug-probes) shows such an attempt as its
  status followed by `then the body broke off`.
- A `401` to a collector that
  [logs in](AUTHENTICATION.md#logging-in-to-a-target) is sent once more with
  the token of a new login, whatever the method. That does not count as an
  attempt of `retry.attempts`, and it is made within the probe's deadline.

Only requests with an idempotent method are retried (`GET`, `HEAD`,
`OPTIONS`, `TRACE`, `PUT` and `DELETE`), because sending a `POST` or `PATCH`
again may repeat its effect. When a target is known to handle a repeated
`POST` safely, allow it:

```yaml
request:
  method: POST
  retry:
    attempts: 2
    non_idempotent: true   # retry this POST too
```

Without it, a `POST` collector with `retry.attempts` is logged as a
configuration warning at startup, and its failed requests are not retried.

- No probe parameter sets a retry: whoever can reach `/probe` cannot make a
  trip retry more often, or sooner, than its collector or static target
  says.
- `attempts` is at most 10, in the configuration and in a static target.
- `http_exporter_retries_total{collector, reason}` counts the retries sent,
  by why: `status` (an answer the collector retries), `timeout` (an attempt
  that ran out of time), `connection` (a connection that could not be made
  or broke), `protocol` (an HTTP/2 protocol error) and `dns` (a host name the
  resolver could not look up for now). A debug probe shows,
  below each request that was retried, the wait taken, `then waited 742ms,
  retry.backoff`, and below the last one why it was not retried.

When a shutdown, or the probe's caller going away, cuts short the wait
before a retry, the probe still reports what the target last answered. A
`503` remains a failed `http_status` stage with the target's body in the
log and `http_exporter_scrape_http_status_code` at 503 (in the
[`details` group](SELF-METRICS.md#groups), off by default). After a failed
connection, the error is that connection error, with a note that the wait
before the retry was cut short. A retry the deadline could not hold is not
waited for at all, as above.

A status that the collector [accepts](#accepting-other-statuses) is its
answer and is not retried, even a `503`.

`retry.statuses`, for `http`, `graphite`, `jmx` and `gcpmonitoring` collectors, sets which statuses
are retried. It is written like
[`accept_status`](#accepting-other-statuses): statuses from 100 to 599 and
classes such as `5xx`. An entry that is neither is refused with the same
message. A list replaces the default set instead of adding to it, so include
the default statuses that should still be retried. This example is for a
service that answers `404` while it is still starting, and whose `5xx` are
retried as before:

```yaml
request:
  retry:
    attempts: 3
    backoff: 2s
    statuses: [404, 408, 425, 429, "5xx"]   # 404 added to the default
```

This example is for a target whose `500` and `501` mean that the request
itself is wrong, which another attempt cannot change, and whose gateway
errors are worth a retry:

```yaml
request:
  retry:
    attempts: 2
    statuses: [429, 502, 503, 504]   # 500 and 501 are no longer retried
```

- An empty list, `statuses: []`, retries no status at all, but a connection
  that failed, or broke while its body was read, is still retried.
  `attempts: 0` is what turns retries off completely.
- An empty block, `retry: {}`, is a retry written with every key left at
  its default: for `http`, no retry, as no block is. A type that retries
  when the collector writes no block, as `gcpmonitoring` does, takes it for
  no retry; the file's
  [`defaults`](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file)
  still give it the retry keys they set.
- An entry whose every status the collector accepts is refused when the
  configuration loads, because an accepted status is the answer and that
  entry could never be retried: `retry.statuses: [503]` with
  `accept_status: ["2xx", 503]`, and `retry.statuses: [200]` with no
  `accept_status`, which accepts every 2xx.
- A class of which only some statuses are accepted is allowed, and the
  others are retried: with `retry.statuses: ["5xx"]` and
  `accept_status: ["2xx", 503]`, a `503` is the answer and any other `5xx`
  is retried.
- Any other status may be listed, including a 2xx that `accept_status`
  leaves out and a 3xx that is not followed.
- `retry.statuses` without `attempts` changes nothing until a static
  target's `retry.attempts` sets some, as with `backoff`.
- A [static target](STATIC-TARGETS.md) may replace it with its own
  `retry.statuses`. No probe parameter sets it.
- `--dry-run` lists a collector's `retry.statuses` under `request_policies`,
  and a [debug probe](DEBUGGING.md#debug-probes) says, below its
  requests, how often and on which statuses its request is retried.

A `grpc` collector retries by gRPC status code instead, with `retry.codes`
(`[UNAVAILABLE]` by default), and has no `non_idempotent`, `statuses` or
`retry_after`. A call that ran out of its `attempt_timeout` is retried
whatever `retry.codes` lists. `retry.codes` is refused for every other type,
and `retry.statuses` and `retry.retry_after` are refused for `grpc`. See
[gRPC](GRPC.md#errors-and-retries).

### Retrying connections

The types that reach a server over TCP and speak its own protocol retry the
connections they make: `tcp`, `redis`, `tlscert`, `ldap`, `sshfile`,
`sshexec` and `sql`, and the opt-in `whois`, `mongodb`, `kafka`, `smtp`,
`modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `amqp`, `nats`,
`modbusrtu` (through a gateway), `solarmanv5`, `opcua` and `gnmi`. A
connection, over TCP or a `tcp` collector's `unix_socket`, is made again,
after the same waits and within the probe's deadline as above, when:

- it could not be made: refused, or not made within `attempt_timeout`;
- the server closed or reset it during its TLS handshake made at once (but
  for `sql`, whose drivers make their own), or the SSH handshake of
  `sshfile` and `sshexec`;
- the server closed it before it greeted, for `smtp`, `imap`, `pop3` and
  `ftp`, whose servers speak first.

```yaml
request:
  type: redis
  retry:
    attempts: 2
    backoff: 200ms
    attempt_timeout: 2s   # each attempt to connect, handshake and greeting included
```

- Only connecting is retried, up to the point where the client has sent the
  server nothing but its handshake. A connection that was made is the
  connection: a failure on it, such as a protocol error or an answer cut
  short, ends the scrape, since the exchange may have changed something on
  the server.
- A name that does not exist, a target the collector's lists refuse, a
  certificate that does not verify, a handshake the server refuses and an
  account it does not take are not retried: they would fail the same way. A
  STARTTLS handshake, made after the client spoke, is not retried either.
- These types take `attempts`, `backoff`, `max_backoff`, `attempt_timeout`
  and `budget`; `codes`, `statuses`, `non_idempotent` and `retry_after` are
  refused.
- The UDP types (`ntp`, `snmp`, `radius`, `sip`, `ipmi`) make no connection
  to retry, and have no `retry`; nor does a `tcp` collector over UDP retry.
- `attempts` is the retries of the whole scrape: a `kafka` scrape that
  reaches several brokers, or an `ftp` one that opens a data connection,
  shares them among its connections.
- A connection made apart from the scrape that asked for it, as `sshfile`
  and `sshexec` make theirs to keep, stops being retried at that scrape's
  deadline.
- A `tcp` collector's [`connect_only`](TCP.md#checking-that-a-port-is-open)
  check retries a port that refuses, and reports it closed only once its
  retries refused too.
- Each connection made again counts in `http_exporter_retries_total`, as
  `connection`, `timeout` or `dns`, and the retry budget bounds them as it
  bounds every retry.
- The `dns` type retries a question instead: see
  [DNS](DNS.md#the-question).

### Waiting as Retry-After asks

A target that rate-limits or is briefly down often says when to come back,
in a `Retry-After` header on its `429` or `503`. The exporter ignores the
header unless a collector enables it with `retry.retry_after`, for `http`
and `graphite` collectors. Without it every retry waits for `backoff`,
whatever the target says:

```yaml
request:
  retry:
    attempts: 2
    backoff: 1s          # still the wait after a failed connection
    retry_after: true    # a retried 429 or 503 waits what its Retry-After asks
```

With it, an answer that is retried (its status is listed in
`retry.statuses`, it is not accepted, and an attempt is left) waits for the
time that its `Retry-After` gives instead of `backoff`. A target that
answers

```
HTTP/1.1 429 Too Many Requests
Retry-After: 3
```

is asked again 3 seconds later.

- The value is a number of seconds, digits only, or an HTTP date such as
  `Wed, 21 Oct 2026 07:28:00 GMT`. The exporter waits until that date by its
  own clock, not by the answer's `Date` header. A date in the past means no
  wait.
- A value that is neither (`soon`, `-1`, `1.5`, `+3`) is ignored, and the
  wait is `backoff`, as without the header.
- A status that is not retried is the answer, whatever its `Retry-After`. So
  is the answer of the last attempt.
- The wait after a failed connection, which has no answer to carry the
  header, is still `backoff`.
- The `401` that is resent with the token of a new
  [login](AUTHENTICATION.md#logging-in-to-a-target) is not affected.

The probe's deadline bounds the wait, and there is no other bound:
`max_backoff` bounds the backoff alone. A
`Retry-After` that asks for longer than the probe has left is not waited for
at all, because the retry could not be sent in time and the probe would fail
in the same way later. The answer is then immediately the probe's answer: a
failed `http_status` stage whose error says why it was not retried:

```
received HTTP status 503, not retried: its Retry-After asks for 2m0s, longer than the 9.2s left of the probe's time
```

A [static target](STATIC-TARGETS.md) may set `retry.retry_after` to either
value, which replaces the collector's. No probe parameter sets it.
`--dry-run` lists it under `request_policies` as `retry_after: true`. A
[debug probe](DEBUGGING.md#debug-probes) says in its retry line that the
`Retry-After` of a retried answer replaces the backoff. Below each request
that was retried it shows the wait taken and why, `then waited 3s, as
Retry-After asked`, or `then waited 742ms, retry.backoff; the answer has no
Retry-After`, and below the last one why it was not retried.

## Accepting other statuses

A response is decoded when its status is 2xx. Any other status fails the
scrape in the `http_status` stage. Some targets answer with a useful body
under another status: a health endpoint that reports its checks with `503`,
or an API that answers `404` with a JSON body for an empty queue.
`accept_status` lists the statuses whose answers are decoded, for `http` and
`graphite` collectors:

```yaml
request:
  type: http
  path: /health
  accept_status: ["2xx", 503]   # statuses from 100 to 599, or classes such as 2xx
transform:
  type: jq
metrics:
  - name: app_healthy
    expression: 'if $status == 200 then 1 else 0 end'
  - name: app_check_up
    items: .checks[]
    expression: 'if .ok then 1 else 0 end'
    labels:
      - name: check
        expression: .name
```

Listing statuses replaces the default, so write `2xx` to keep the successful
ones.

- A status written as a number is the status that YAML reads, however it is
  written: `503.0`, `5.03e2`, `0x1F7`, `+503` and `0503` are all 503, as
  they are for the [schema](CONFIGURATION.md#editor-support).
- In quotes it is text, and is held to what the schema accepts: the three
  digits of a status, `"503"`, or a class, `"5xx"` or `"5XX"`.
- These are refused, with an error that names the collector or the static
  target and the entry: text with a sign, leading zeros or blanks (`"+503"`,
  `"0503"` or `" 503 "`), `"503.0"`, a number with a fraction such as
  `503.5`, and a number outside 100 to 599 such as `6e2`.
- An accepted status is not [retried](#retries), and an entry of
  `retry.statuses` that is accepted as a whole is refused.

**Reading the status and headers.** jq and yq rules read the status as
`$status` and the headers as `$headers`, an object of lower-case header
names, each with its values joined by `, `: `$headers["retry-after"]`. A
Python script has them as `response.status_code` and `response.headers`,
which keeps each header's values as a list under its canonical name
(`response.headers["Retry-After"]`). `response.header("retry-after")` joins
them with `, ` as `$headers` does. For a `grpc` collector `$status` is the
call's status code, `0` for `OK` (see
[`accept_codes`](GRPC.md#errors-and-retries)). For a `localfile` or
`sshfile` collector, which has no status, it is `null`.

`accept_status: [any]` accepts every status from 100 to 599. It is for a
collector that reports whatever the target answers instead of failing on
some of it, such as an uptime check whose rules compare `$status`:

```yaml
request:
  type: http
  method: HEAD
  accept_status: [any]   # every status from 100 to 599 is decoded
```

With [`decoder.type: none`](DECODERS.md#no-decoder) beside it, no body
is decoded either, so an empty or HTML answer causes no failure.

- `any` is written alone and in lower case. Beside another entry
  (`[any, 503]`) or as `ANY`, it is refused when the configuration loads, as
  the schema refuses it.
- A status above 599, which some servers send, still fails in the
  `http_status` stage.
- Because an accepted status is not retried, `retry.statuses` with entries
  is refused beside `[any]` (an empty list is allowed), and a retry is made
  only on a failed connection. `retry.statuses` itself takes no `any`.
- A redirect that `follow_redirects` follows is followed as before, and the
  status of the answer that it leads to is the one accepted.
- A [static target](STATIC-TARGETS.md) may set its own `[any]`, or replace
  the collector's `[any]` with a list.

A `101 Switching Protocols` has no body: what follows it on the connection
is the protocol that the server switched to. Its answer is only the status
and the headers. The connection is closed immediately, unread, and never
kept for another request, so the frames of a
[WebSocket endpoint](#websocket-endpoints) are not read as a body until the
probe's deadline.

## Timings, TLS and the final URL

In addition to `$status` and `$headers`, jq and yq rules of an `http` or
`graphite` collector can read facts about the request other than its answer.
A Python script has the same on its `response`:

| jq and yq | Python | What it is |
| --- | --- | --- |
| `$timings` | `response.timings` | How long the request's phases took, in seconds |
| `$tls` | `response.tls` | The TLS connection the request was sent on, and the target's certificate |
| `$url` | `response.url` | Where the request went, after the redirects it followed |
| `$redirects` | `response.redirects` | How many redirects it followed, `0` for none |
| `$http_version` | `response.http_version` | The version of HTTP the answer came in: `"1.0"`, `"1.1"` or `"2"` |
| `$remote_ip` | `response.remote_ip` | The IP address the request's connection was made to |

```yaml
transform:
  type: jq
metrics:
  - name: app_request_seconds
    items: '$timings | to_entries[] | select(.value != null)'
    expression: .value
    labels:
      - name: phase
        expression: .key
```

`$timings` is an object with five numbers of seconds, measured on the
request with Go's `net/http/httptrace`:

| Key | The time |
| --- | --- |
| `dns` | to look the target's name up |
| `connect` | to connect to it, from the first address tried to the one that took the connection |
| `tls` | for the TLS handshake |
| `first_byte` | from the request's start, when it asked for a connection, to the first byte of the answer |
| `total` | from the request's start to the end of reading the body |

A phase that the request did not have is `null`, not `0`:

- On a connection kept from an earlier request there is no lookup,
  connection or handshake. [`new_connection`](REQUESTS-CONNECTIONS.md#connections) gives every
  request all three.
- Over plain HTTP there is no handshake.
- To an IP address or over a [Unix socket](REQUESTS-CONNECTIONS.md#over-a-unix-socket) there is no
  lookup.
- Through a [proxy](REQUESTS-CONNECTIONS.md#proxies) the lookup and the connection are the proxy's,
  and the handshake is the target's through the tunnel. A connection to an
  `https://` proxy is made by the exporter itself, and its handshake is not
  timed.

A request is timed only when something can read its timings: when a jq or yq
text of the collector names `$timings` or `$remote_ip` (which the same trace
provides), when the collector runs a Python script, and in a
[debug probe](DEBUGGING.md#debug-probes) or on the Collectors page, whose
report shows them. The trace costs every request a few allocations, which a
collector that reads none of it does not pay.

The values belong to one request: the one whose status is `$status`.

- For a [retried](#retries) request, that is the last attempt.
- For a [redirect](REQUESTS-CONNECTIONS.md#redirects-and-http2), it is the request that the
  redirect led to, not the one redirected. A redirect to another host
  therefore has its own lookup, connection and handshake.
- For a [paginated](REQUESTS-PAGINATION.md#pagination) collector, it is the first page, or the
  page whose status failed the scrape.
- A
  [revalidated response](RUNNING.md#revalidating-expired-responses)
  has the values of the conditional request, whose `304` is answered with
  the cached status and body.
- A probe that the [response cache](RUNNING.md#response-caching)
  answers runs no rule. Its series are those of the scrape that filled the
  cache, including the timings.

`$tls` is `null` over plain HTTP. Otherwise it is an object that describes
the connection on which the answer of the same request came, and the
certificate that the target presented on it. It contains nothing secret:

| Key | What it is |
| --- | --- |
| `tls_version` | The TLS version, `"TLS 1.2"` or `"TLS 1.3"` |
| `cipher_suite` | The cipher suite, by its IANA name, `"TLS_AES_128_GCM_SHA256"` |
| `server_name` | The name sent as SNI: the URL's host or `tls.server_name`; `""` when none was sent, as to an IP address |
| `verified` | Whether the exporter verified the chain: `false` under `insecure_skip_verify`, which is the only way a chain that does not verify is answered |
| `not_before`, `not_after` | The target's certificate's validity, in Unix seconds |
| `subject_cn`, `issuer_cn` | The common names of its subject and its issuer |

The names and values are those of the document of the
[`tlscert` type](TLSCERT.md#the-document), so a rule reads the two in the
same way. `$tls.not_after` is when the certificate that the target serves
expires, which is what an uptime check alerts on. A chain's intermediates
and roots, and a certificate on a port that does not speak HTTP, are covered
by the `tlscert` type. Through an `https://` proxy, a plain HTTP request has
no `$tls`: the connection it came on is the proxy's.

`$url` is the URL of the same request: the target's or, with
[`follow_redirects`](REQUESTS-CONNECTIONS.md#redirects-and-http2), the URL that the redirects led
to. `$redirects` is how many redirects were followed to get there: `0`
without `follow_redirects` or when the target answered directly.

`$url` is shown as a target is shown in a log line:

- Its userinfo and its fragment are left out.
- The value of a query parameter whose name looks like a credential's is
  `<redacted>`: `token`, `api_key`, `password`, `sig`, `code` and `ticket`
  (which the redirect back from a login carries), and similar names
  ([the rule](LOGGING.md#repeated-failures)).
- The value of a path parameter with such a name, after a `;` or an escaped
  `%3B`, is `<redacted>` too. A servlet's session is carried in the path in
  this way when cookies are off: `/app;jsessionid=<redacted>`.
- A debug report shows `$url` as the rules read it, with its escapes kept,
  and with every query value that the configuration did not set masked as
  well.

Every other parameter, and every segment of the path, is kept as it was
sent. A label of `$url` is therefore only as safe as that rule:

- An order number, a tenant or an e-mail address in a parameter with another
  name is kept.
- A URL that carries a parameter chosen by a redirect, such as a login
  page's `?next=`, produces a series for every value.
- A secret that is a whole segment of the path, such as a bot's token in
  `/bot123456:AAE…/getMe`, has no name to recognise it by and is kept.

Where that matters, keep only the URL's path,
`$url | split("?")[0] | split(";")[0]`, which ends it before its query and
its first path parameter, and put `$url` in a label only for sites whose
paths carry no secret.

`$http_version` is the version of HTTP in which the answer of the same
request came, `"1.0"`, `"1.1"` or `"2"`, as blackbox_exporter's
`probe_http_version` writes it. It is `"2"` only where
[`enable_http2`](REQUESTS-CONNECTIONS.md#redirects-and-http2) let the request negotiate it.

`$remote_ip` is the IP address that the request's connection was made to,
whether the connection was kept from an earlier request or made for this
one: `"203.0.113.7"` or `"2001:db8::7"`. It is the address that the name
resolved to, in the family that the connection used
([Address families](REQUESTS-CONNECTIONS.md#address-families)).

- Through a [proxy](REQUESTS-CONNECTIONS.md#proxies) the connection is made
  to the proxy's address, which is not an address of the target. It is then
  the address that the proxy was asked to connect to, and `null` with
  [`proxy_resolve: proxy`](REQUESTS-CONNECTIONS.md#who-looks-the-name-up),
  where the proxy was asked for the name. It is `null` over a
  [Unix socket](REQUESTS-CONNECTIONS.md#over-a-unix-socket), which has no address.
- A name with several addresses, or one that moves, gives a value for each.
  `$remote_ip` in a label therefore produces a series for every address at
  which the site was reached. The [uptime recipe](#uptime-probes) keeps only
  the family, `4` or `6`.

`$timings`, `$tls`, `$url`, `$redirects`, `$http_version` and `$remote_ip`
are `null` for every other request type, and on a response pasted on the
[Collectors page](DEBUGGING.md#debugging-on-the-collectors-page). Every jq and yq program has
the variables, so a rule that reads them loads whatever the collector's
type. A pagination's `next` and a login's `token` expression read them as
`null` too. The report of a
[debug probe](DEBUGGING.md#debug-probes) and the Collectors page show their
values under the response's status, in that order, with the query values of
`$url` masked as the report's request lines mask them.

## Uptime probes

An uptime check of HTTP and HTTPS sites, which is the job of the `http`
prober of
[blackbox_exporter](https://github.com/prometheus/blackbox_exporter), is one
collector:
[`configs/config.uptime.example.yaml`](../configs/config.uptime.example.yaml).

```yaml
collectors:
  - name: site
    report_failures: true
    request:
      type: http
      method: HEAD
      follow_redirects: true
      new_connection: true
      accept_status: [any]
    decoder:
      type: none
    transform:
      type: jq
    metrics:
      - name: site_up
        expression: 'if $status >= 200 and $status < 300 then 1 else 0 end'
      - name: site_http_status_code
        expression: $status
      - name: site_http_duration_seconds
        items: '$timings | to_entries[] | select(.value != null)'
        expression: .value
        labels:
          - name: phase
            expression: .key
      - name: site_http_redirects
        expression: $redirects
      - name: site_http_version
        expression: '$http_version | tonumber'
      - name: site_ip_protocol
        expression: '$remote_ip | if . == null then null elif contains(":") then 6 else 4 end'
        required: false   # none through a proxy asked for the name
      - name: site_http_ssl
        expression: 'if $tls == null then 0 else 1 end'
      - name: site_tls_cert_expiry_timestamp_seconds
        expression: $tls.not_after
        required: false   # none over plain HTTP
      - name: site_tls_version_info
        items: '$tls | select(. != null)'
        expression: "1"
        required: false
        labels:
          - name: version
            expression: .tls_version
          - name: cipher_suite
            expression: .cipher_suite
```

What each key does:

- [`report_failures: true`](FAILURES.md#reporting-failed-probes-as-metrics)
  answers a failed probe (a name that does not resolve, a refused
  connection, a timeout, a certificate that does not verify) with `200`,
  `http_exporter_probe_success 0` and the stage that failed, instead of
  `502` and no sample.
- `method: HEAD` requests no body. A site that refuses `HEAD` answers `405`.
  Use `GET` there; its body is read, up to `max_response_bytes`, and
  discarded.
- [`follow_redirects: true`](REQUESTS-CONNECTIONS.md#redirects-and-http2) follows the site's
  redirects, so the status is that of the final destination, and
  `$redirects` counts them.
- [`new_connection: true`](REQUESTS-CONNECTIONS.md#connections) makes every probe, and every
  request of its redirects, connect anew. Each one looks up the name,
  connects and verifies the certificate that the site serves now, and times
  all three. On a connection kept from the last probe, a site that moved to
  another address, or that now serves a certificate that does not verify,
  would still answer `site_up 1`, with the old certificate in `$tls`, until
  the connection closed.
- [`accept_status: [any]`](#accepting-other-statuses) makes every status the
  answer, so a `503` is `site_up 0` with its status instead of a failed
  probe.
- [`decoder.type: none`](DECODERS.md#no-decoder) reads no body. The
  rules read `$status` and the variables of
  [Timings, TLS and the final URL](#timings-tls-and-the-final-url), never
  the document.
- `required: false` on the TLS rules: over plain HTTP `$tls` is `null`, and
  those series are left out instead of being reported as missing values. The
  same applies to `site_ip_protocol` through a proxy asked for the name,
  where `$remote_ip` is `null`.
- `site_ip_protocol` is the family of the address at which the site was
  reached, read from [`$remote_ip`](#timings-tls-and-the-final-url), and not
  the address itself. A site behind several addresses, or one whose address
  changes, would produce a series for each address in a label. Where the
  address is needed, an info series for it takes one more rule,
  `expression: "1"` with a label of `$remote_ip`, at that cost.

Prometheus names each site as the probe's target:

```yaml
scrape_configs:
  - job_name: site
    metrics_path: /probe
    params:
      collector: [site]
    static_configs:
      - targets:
          - https://www.example.com
          - https://shop.example.com/health
          - http://intranet.example.internal
    relabel_configs:
      - source_labels: [__address__]
        target_label: __param_target
      - source_labels: [__param_target]
        target_label: instance
      - target_label: __address__
        replacement: exporter.example:8080
```

With the Prometheus Operator, the sites are a `Probe`, as for
blackbox_exporter, and the chart renders one for each of its `probes`
entries. See [Probes](PROMETHEUS-OPERATOR.md#probes), and the chart README's
[Uptime probes](../charts/prometheus-universal-exporter/README.md#uptime-probes)
for a complete values file.

These are the series of one probe of `https://example.com`, which redirected
once, to `https://www.example.com/`:

```text
site_up 1
site_http_status_code 200
site_http_duration_seconds{phase="connect"} 0.011
site_http_duration_seconds{phase="dns"} 0.004
site_http_duration_seconds{phase="first_byte"} 0.071
site_http_duration_seconds{phase="tls"} 0.024
site_http_duration_seconds{phase="total"} 0.072
site_http_redirects 1
site_http_version 1.1
site_ip_protocol 6
site_http_ssl 1
site_tls_cert_expiry_timestamp_seconds 1767225599
site_tls_version_info{cipher_suite="TLS_AES_128_GCM_SHA256",version="TLS 1.3"} 1
http_exporter_probe_success 1
http_exporter_probe_elapsed_seconds 0.149
```

| Series | What it says |
| --- | --- |
| `site_up` | `1` when the site answered with a `2xx` status, after its redirects; `0` for any other status. Absent from a probe that failed. |
| `site_http_status_code` | The status of the answer, after the redirects. |
| `site_http_duration_seconds{phase}` | How long each phase of the answered request took ([`$timings`](#timings-tls-and-the-final-url)): `dns`, `connect` and `tls` each on its own, and `first_byte` and `total` from the request's start. A phase the request did not have, such as `tls` over plain HTTP, or `dns` to an IP address, has no series; with `new_connection` every probe has the other two. |
| `site_http_redirects` | How many redirects were followed. |
| `site_http_version` | The version of HTTP the site answered in, after its redirects: `1.1`, `2`, or `1` for HTTP/1.0. |
| `site_ip_protocol` | `4` or `6`: the IP version of the address the answered request's connection was made to. Absent through a proxy. |
| `site_http_ssl` | `1` when the answered request was made over TLS. |
| `site_tls_cert_expiry_timestamp_seconds` | When the certificate the site served on this probe's connection expires, in Unix seconds; alert on it less `time()`. |
| `site_tls_version_info{version,cipher_suite}` | The TLS version of the connection, `TLS 1.2` or `TLS 1.3`, and the cipher suite it settled on, by its IANA name, so an alert can name a site still on an old version or a weak suite. |
| `http_exporter_probe_success` | `1` when the probe got an answer, whatever its status; `0` when it failed, with `http_exporter_probe_failed_stage{stage}` naming the stage. |
| `http_exporter_probe_elapsed_seconds` | How long the whole probe took, the redirects included. |

A site is down when either series says so: `http_exporter_probe_success ==
0` (no answer at all) or `site_up == 0` (an answer that is not a `2xx`).
Both carry the job's and the target's labels, so
`http_exporter_probe_success == 0 or site_up == 0` lists the sites that are
down.

### WebSocket endpoints

A WebSocket endpoint is up when it accepts the handshake (RFC 6455): a `GET`
that asks to upgrade, which the endpoint answers with `101 Switching
Protocols` and the `Sec-WebSocket-Accept` of the key. That is a separate
`http` collector, with the handshake's headers as its request headers:

```yaml
collectors:
  - name: websocket
    report_failures: true
    request:
      type: http
      method: GET
      headers:
        Connection: Upgrade
        Upgrade: websocket
        Sec-WebSocket-Version: "13"
        Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==   # any 16 bytes in base64
      new_connection: true
      accept_status: [101]
    decoder:
      type: none
    transform:
      type: jq
    metrics:
      - name: websocket_up
        expression: 'if $status == 101 and $headers["sec-websocket-accept"] == "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" then 1 else 0 end'
      - name: websocket_http_status_code
        expression: $status
```

- The four headers are sent as written. `Connection` and `Upgrade` are
  hop-by-hop headers, which a collector's `headers` may set (a probe's
  `header_` parameters never forward them). A request that asks for a
  WebSocket is sent over HTTP/1.1, even under
  [`enable_http2`](REQUESTS-CONNECTIONS.md#redirects-and-http2) to a server that speaks HTTP/2,
  because HTTP/2 has no `Upgrade`.
- The key is any 16 bytes in base64, the same on every probe. It determines
  the `Sec-WebSocket-Accept` that the endpoint answers with: the base64 of
  the SHA-1 of the key followed by `258EAFA5-E914-47DA-95CA-C5AB0DC85B11`.
  The key above is RFC 6455's own example, whose answer is
  `s3pPLMBiTxaQ9kYGzzhZRbK+xOo=`. For another key,
  `printf '%s' "<key>258EAFA5-E914-47DA-95CA-C5AB0DC85B11" | openssl sha1
  -binary | base64` gives it. A rule that compares it distinguishes a
  WebSocket server from something that answers `101` without having read the
  key.
- [`accept_status: [101]`](#accepting-other-statuses) accepts the `101` as
  the answer and fails the probe on any other status, in the `http_status`
  stage, which `report_failures` reports. With `accept_status: [any]`,
  another status is `websocket_up 0` with its status instead.
- The `101` is the answer: only the headers. The connection is closed
  immediately, unread, so the probe ends as soon as the handshake is
  answered, however long the endpoint would keep sending.
- An endpoint behind `wss://` is the same with an `https://` target; the
  handshake is made over TLS.

The exporter checks only the handshake. It sends and reads no message.

### Compared with blackbox_exporter

This table lists the series of blackbox_exporter's `http` prober and its
address-family settings, with the equivalent here:

| blackbox_exporter | Here | Differences |
| --- | --- | --- |
| `probe_success` | `http_exporter_probe_success`, and `site_up` | `probe_success` is `0` for a status outside `valid_status_codes`, `2xx` by default; here a probe with an answer succeeds, and `site_up` judges its status, so the two together say what `probe_success` does. |
| `probe_duration_seconds` | `http_exporter_probe_elapsed_seconds` | The same: the whole probe. |
| `probe_http_status_code` | `site_http_status_code` | The same: the status after the redirects. |
| `probe_http_duration_seconds{phase}` | `site_http_duration_seconds{phase}` | blackbox_exporter's phases, `resolve`, `connect`, `tls`, `processing` and `transfer`, are consecutive and summed over every request of the redirects. Here they are of the answered request alone; `dns`, `connect` and `tls` are its `resolve`, `connect` and `tls`, and `first_byte` and `total` run from its start, so `processing` is `first_byte` less the three before it and `transfer` is `total` less `first_byte`. Both connect anew for every request, blackbox_exporter always and this collector by its `new_connection`, so both time a lookup, a connection and a handshake on every probe. A phase that did not happen, `tls` over plain HTTP or `dns` to an IP address, has no series, where blackbox_exporter reports `0`. |
| `probe_ssl_earliest_cert_expiry` | `site_tls_cert_expiry_timestamp_seconds` | blackbox_exporter's is the earliest expiry of the chain the site presented; here it is the site's own certificate's. Both are of the certificate the site presents now, on the probe's own connection. A [`tlscert`](TLSCERT.md) collector reads the whole chain, `chain.earliest_not_after`. |
| `probe_http_redirects` | `site_http_redirects` | The same. |
| `probe_http_version` | `site_http_version` | The same: `1.1` or `2`, of the last request. |
| `probe_ip_protocol` | `site_ip_protocol` | The same, `4` or `6`, but of the address the answered request's connection was made to, where blackbox_exporter's is of the address it resolved the target's name to; the two differ only after a redirect to another host. Through a proxy it has no series here. `probe_ip_addr_hash` has no counterpart: `$remote_ip` is the address itself. |
| `probe_http_ssl` | `site_http_ssl` | The same: whether the last request was made over TLS. |
| `probe_tls_version_info{version}` | `site_tls_version_info{version}` | The same, `TLS 1.3`, with the cipher suite as a label beside it. |
| `preferred_ip_protocol`, `ip_protocol_fallback` (settings of the module) | [`ip_family`](REQUESTS-CONNECTIONS.md#address-families) (a key of the request, and a probe parameter) | `preferred_ip_protocol: ip4` with `ip_protocol_fallback: true` is `prefer_ip4`, and with `false` it is `ip4`; `ip6` alike. blackbox_exporter prefers `ip6` by default, and falls back only when the name has no address of the family it prefers; `prefer_ip6` falls back too when none of those addresses takes the connection. Left out here, a site is connected to over either family, as Go connects. |

Other series of blackbox_exporter have no rule above, but can be read from
what is available: `probe_http_content_length` is
`$headers["content-length"] | tonumber`, and
`probe_http_last_modified_timestamp_seconds` is
`$headers["last-modified"] | parse_time` (see the
[value-parsing helpers](METRICS.md#value-parsing-helpers)).

What this collector does not do:

- No ICMP: an `http` collector does not ping. A host's reachability is a
  connection to one of its ports, or the echoes of the [`icmp`](ICMP.md)
  type.
- No raw TCP: a port that speaks something other than HTTP is for the
  [`tcp`](TCP.md) type, and a name's records for the [`dns`](DNS.md) type.
- One certificate: the chain's intermediates and roots, a chain that does
  not verify and the reason, and a TLS port that does not speak HTTP are for
  the [`tlscert`](TLSCERT.md) type.
- No body check: blackbox_exporter's `fail_if_body_matches_regexp` is a
  `GET` with a decoder and a rule that reads the body, in a separate
  collector.

## One connection per scrape

`ldap`, `redis` and `tcp` collectors make a connection for each scrape and
close it when the scrape is over. They do not keep one between scrapes, as
`http`, `grpc`, `sql`, `sshfile` and `sshexec` do.

A scrape of these types sends a few requests, at most seconds apart. A
connection kept between scrapes, which are a minute or more apart, would
need its own keepalive, idle timeout and limit, like the kept connections of
the other types, and a way to distinguish a connection that the server
closed while idle from one that failed. A scrape would gain nothing visible
from this: each scrape costs a TCP handshake, a TLS handshake over TLS, and
for `ldap` a bind, which is a few milliseconds compared with the scrape's
interval. Exported traces show the cost as the `connection.*` spans of the
scrape's first request
([Traces of slow requests](OTLP.md#traces-of-slow-requests)).
