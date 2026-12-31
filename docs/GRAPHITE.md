# Graphite

The `graphite` request type asks a Graphite render API (graphite-web,
carbonapi, or anything that answers `/render` the same way) for the series
of one or more Graphite expressions. The `graphite` decoder turns what comes
back into a document that jq, yq or a Python script maps to Prometheus
metrics, with the same rules, limits, caching and error policies as any
other collector.

The exporter pulls, and so does this: it asks Graphite what it already holds.
It does not accept carbon's pushed lines on a port. A job that writes carbon
lines to a file can be read with a [`localfile` collector](#carbon-lines-from-a-file)
instead.

## A collector

```yaml
collectors:
  - name: graphite_app
    request:
      type: graphite
      targets:
        - app.*.requests.count
        - "seriesByTag('name=cpu.load', 'env={{param_env:prod}}')"
    decoder:
      graphite:
        max_age: 5m
    transform:
      type: jq
    metrics:
      - name: app_requests
        description: Requests per interval, as statsd flushed them
        items: .series[] | select(.segments[0] == "app")
        expression: .value
        required: false
        labels:
          - name: host
            expression: .segments[1]
      - name: cpu_load
        items: .series[] | select(.path == "cpu.load")
        expression: .value
        required: false
        labels:
          - name: env
            expression: .tags.env
```

The probe's `target` is the Graphite server, as an `http` collector's target
is its host:

```text
/probe?target=graphite.internal:8080&collector=graphite_app&param_env=staging
  -> GET http://graphite.internal:8080/render?target=app.*.requests.count
         &target=seriesByTag('name=cpu.load','env=staging')&from=-15min&until=now&format=json
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `graphite`. |
| `targets` | — | **Required.** The Graphite expressions to render, each sent as a `target` parameter. May use [placeholders](#placeholders). |
| `from` | `-15min` | The start of the window, as Graphite writes a time: `-1h`, `-30min`, Unix seconds, `18:00_20260924`. See [The window](#the-window). |
| `until` | `now` | The end of the window. |
| `path` | `/render` | Joined onto the target, for a Graphite served under a prefix or behind a proxy such as Grafana's. |
| `query` | — | Further render parameters, such as [`maxDataPoints`](#the-window). `target`, `from`, `until` and `format` are the type's own and refused here. |
| `headers`, credentials, `login`, `tls`, `retry`, `follow_redirects`, `redirect_trusted_hosts`, `enable_http2`, `new_connection`, `ip_family`, `allowed_schemes`, `accept_status`, `allowed_targets`, `denied_targets`, `forward_authorization`, `forward_headers`, `rate_limit`, `proxy_url`, `proxy_basic_auth`, `proxy_resolve` | as for `http` | The request is an `http` request in everything but its URL; see [Target requests](REQUESTS.md), [A collector's own proxy](REQUESTS-CONNECTIONS.md#a-collectors-own-proxy) for `proxy_url` and [Authentication](AUTHENTICATION.md), and [Logging in to a target](AUTHENTICATION.md#logging-in-to-a-target) for `login`. |

The probe's target is the Graphite server. A query that it carries is sent
as written, before `query` and the type's own parameters, except for a pair
that names `target`, `from`, `until` or `format`, in any case, which is
dropped: those belong to the collector. A probe whose target is
`graphite:8080/?target=secret.*` therefore asks for the collector's
expressions and no other, in the collector's window, as JSON.

The request is a `GET`; `method` and `body` are refused, as is any key of
another request type. When the expressions together are too long for a URL
that every proxy passes (over 2 KiB encoded), the same parameters go as a
form with `POST` instead, which graphite-web and carbonapi read alike. The
`POST` is retried as a `GET` would be, because it only reads, and the per-request
`http_method` label says `POST`. With `follow_redirects`, a `301` or `302`,
such as one from `http` to `https`, has the form posted again to
[a trusted destination](REQUESTS-CONNECTIONS.md#what-a-followed-redirect-carries). Which method a collector uses depends only
on its expressions, so it never changes from one scrape to the next.

Every expression is checked when the configuration loads — not empty, its
quotes closed, its brackets balanced, and listed once — so a typo stops the
exporter instead of failing every scrape. `\` escapes the next character, as
in Graphite: `'it\'s'` is one string, and `disk.o\'neil` asks for the series
`disk.o'neil`. Graphite's functions are
not checked: graphite-web and carbonapi differ, and an unknown function is the
render API's to refuse, which fails the probe with Graphite's own message.

The answer must be render JSON, a list of series. Anything else — the login
page of a proxy in front of Graphite, an error in JSON — fails the probe
saying Graphite did not answer with render JSON, and how its answer starts.

The same `/probe` parameters as for `http` apply (`path`, `timeout`,
`insecure_skip_verify`, `follow_redirects`, `enable_http2`, `new_connection`,
`ip_family`, `header_<name>` and `param_<name>`), plus `from` and `until`, which replace the window for that
probe: `params: {from: [-1h]}` on a monitor. `method` and `body` get a
`400`, and so do `from` and `until` for a collector of another type.

## Placeholders

An expression may hold [`{{param_<name>}}` placeholders](REQUESTS-PATH-PARAMETERS.md#path-parameters),
filled from the probe's `param_<name>`, or the default after the colon:
`{{param_env:prod}}`. A placeholder with no default that the probe does not
fill fails the probe with `400` before Graphite is asked, as does a
`param_<name>` that no placeholder uses. The collector's fixed label values,
`transform.labels` and a rule's static `value`, take placeholders too ([In
label values](REQUESTS-PATH-PARAMETERS.md#in-label-values)).

A value lands inside a Graphite expression, which has no escaping, so it may
hold only what a path node or a tag value is made of: letters, digits and
`_ - . : @ % + ~`.

- Anything else (a quote, a comma, a bracket, a `*`) is refused with `400`,
  because it could change the expression instead of filling a value in it:
  `x'),sumSeries('y` would otherwise add a series that nobody configured.
- A default is held to the same rule when the configuration loads:
  `{{param_env:prod*}}` stops the exporter at startup, because every probe
  that left `param_env` out would be refused.
- The rule belongs to the expression: a parameter that fills only a label
  value is written as given, and one that fills both is held to the rule.

## The series document

Whatever Graphite answers is decoded into one document:

```json
{"series": [
  {"path": "app.web01.requests.count",
   "segments": ["app", "web01", "requests", "count"],
   "tags": {"name": "app.web01.requests.count"},
   "value": 42,
   "time": 1727000000,
   "points": [[40, 1726999940], [42, 1727000000]]}
]}
```

| Field | What it is |
| --- | --- |
| `path` | The series' name as Graphite answered it, without tags: its path, or what a function such as `alias()` named it. |
| `segments` | `path` split on dots, so a rule can label by position: `.segments[1]`. |
| `tags` | The series' tags, as the render API gives them, or as a tagged name (`cpu.load;env=prod`) writes them. Always holds `name`, the path when the render API's tags leave it out. |
| `value` | The points reduced to one value by [`decoder.graphite.value`](#which-value): the newest point by default. |
| `time` | The newest point's time, in Unix seconds. Only for rules to read: samples are exported without a timestamp, like every collector's. |
| `points` | Every point with a value, `[value, time]`, oldest first, for a rule that wants more than `value`. |

Some series and points are left out of the document:

- A point without a value is left out: `null`, which Graphite writes for an
  interval that nothing was written in. So is an infinite point, which
  graphite-web writes as `1e9999` or `-1e9999`.
- A series left with no point at all is left out, instead of failing a rule
  on every scrape as a series without a value. So is a series older than
  [`max_age`](#which-value).
- A series answered twice (the same path, tags and points, because two
  expressions both matched it) is kept only once.

A series with the same path but other points, from different functions, is
kept: give it a different name with `alias()` so that the rules can tell the
two apart.

What is left out is counted in the collector's
[self-metrics](SELF-METRICS.md), `http_exporter_decoder_series_left_out_total`,
and logged at debug level with how many for each reason. A metric that is
missing because its series was left out can therefore be told apart from
one that nobody wrote.

## Mapping series to metrics

Map the series with [`items`](METRICS.md#metrics-per-item): each rule
selects the series it is about and reads `.value`, with labels from the
segments or the tags, as the example above does. A series no rule selects is
not exported.

Set `required: false` on these rules, as the examples do. When Graphite has
nothing for a rule's series — a host that stopped writing, every series older
than `max_age` — its `items` select nothing, and a required rule logs a
missing value on every scrape. With `required: false` the rule produces no
series, which is what Prometheus should see: the series is gone. Rules are `gauge` unless they say otherwise; most Graphite series
fed by statsd are per-interval values rather than running totals, so keep
`type: counter` for those that only ever grow.

A Python transform reads the same document from `data`:

```yaml
collectors:
  - name: graphite_peaks
    request:
      type: graphite
      targets: [app.*.requests.count]
      from: -1h
    transform:
      type: python
      script: |
        for s in data["series"]:
            peak = max(value for value, _ in s["points"])
            metric(name="app_requests_peak", value=peak, labels={"host": s["segments"][1]})
```

For an answer the series document does not suit, set `decoder.type: json`, and
the render API's JSON reaches the rules as Graphite sent it.

## Which value

`decoder.graphite` sets how the decoder reduces a series:

```yaml
decoder:
  graphite:
    value: max    # last (default), max, min, avg or sum over the window's points
    max_age: 5m   # leave out a series whose newest point is older
```

| Key | Default | Notes |
| --- | --- | --- |
| `value` | `last` | `last` is the newest point, what a dashboard shows. `max`, `min`, `avg` and `sum` reduce every point in the window. |
| `max_age` | off | A series whose newest point is older is left out. Without it, a host that stopped writing keeps exporting its last value for as long as the window reaches back. |
| `invalid_lines` | `fail` | Carbon lines only: `fail` fails the decode on a line that cannot be read, naming it; `skip` [leaves it out](#carbon-lines-from-a-file). |

`decoder.graphite` applies to the `graphite` decoder, and a collector whose
`decoder.type` names another is refused at startup; with `auto` it applies to
the responses read as Graphite series. The `graphite` decoder is for `jq`,
`yq` and `python` transforms, which read the document; any other transform
with it is refused too.

## The window

The window, `-15min` to `now` by default, must hold at least one point with
a value for every series that you map. Graphite answers `null` for an
interval that nothing was written in yet, and for the current, unfinished
interval of a series stored at a coarse resolution. A window of a few
minutes over a series stored every five or ten minutes, or one that a
statsd flush writes late, can therefore hold nothing but nulls. Fifteen
minutes covers one-minute and five-minute resolutions; for coarser ones, set
`from` to a few intervals back. The window decides what `value` can reach,
and [`max_age`](#which-value) how old the newest point may be, so a wide
window does not keep a stale series alive.

A long window returns every point in it, which is wasted on `value: last` and
can reach `max_response_bytes` for many series. `maxDataPoints` asks Graphite
to consolidate each series to at most that many points:

```yaml
request:
  type: graphite
  targets: [app.*.requests.count]
  from: -24h
  query:
    maxDataPoints: "24"
```

Consolidation averages each bucket by default — Graphite's
`consolidateBy()` changes that — so it changes what `points`, and `value`
other than `last`, see. It is not set unless you set it.

## Carbon lines from a file

The `graphite` decoder also reads carbon's plaintext lines, so a job that
writes them to a file — instead of to carbon, or as well — can be read with a
[`localfile`](LOCALFILE.md) collector:

```text
backup.web01.duration_seconds 42 1727000000
backup.web02.duration_seconds 17 1727000000
queue.depth;env=prod 7 1727000000
```

```yaml
collectors:
  - name: backups
    request:
      type: localfile
      root: /var/lib/metrics
      path: backup.graphite
    decoder:
      graphite:
        max_age: 26h
    transform:
      type: jq
    metrics:
      - name: backup_duration_seconds
        items: .series[] | select(.segments[0] == "backup")
        expression: .value
        required: false
        labels:
          - name: host
            expression: .segments[1]
```

A file ending in `.graphite` or `.carbon` is read this way with
`decoder.type` `auto`, and so is a file with another extension in which
every line is a carbon line: a path, a value and a timestamp, with some path
holding a dot or a tag. `decoder.type: graphite` reads any file this way.

Each line is `<path> <value> <timestamp>`, the timestamp in Unix seconds.

- A line without a timestamp, or with `-1`, is taken as written now, as
  carbon takes it.
- A timestamp in milliseconds (anything from 10¹¹, the year 5138 in
  seconds) is refused, naming the line, instead of being read as a time
  thousands of years away that no `max_age` would ever call stale.
- The value and the timestamp are numbers
  [as a rule reads them](METRICS.md#what-counts-as-a-number): `1_000`
  and `0x1p-2` are not numbers, and a line with one is not a carbon line.
  Nor is a line whose timestamp is `NaN` or infinite, which is no time.
- Lines of one path, with the same tags in any order, are one series with a
  point per line, so for a file that is appended to, `last` gives its
  newest line.
- Blank lines and lines starting with `#` are skipped. Any other line that
  is not a carbon line fails the scrape, naming the line.
- `NaN` and infinite values are left out, as Graphite's `null` is.

A file that a job appends to can end in a line that the job is still
writing, and one torn line then fails the whole file.
`decoder.graphite.invalid_lines: skip` leaves such lines out instead and
reads the rest. Skipped lines are counted in
`http_exporter_decoder_lines_skipped_total` and logged at warn level with
the first of them: once, and then sparingly while they keep being skipped,
as for a failing target. A read that skips none again logs that it did.

## Static targets

A [static target](STATIC-TARGETS.md) of a `graphite` collector is scraped by
the exporter on its interval. Its `target` is the Graphite server's URL.
Under `request` it may set:

- `path`, `timeout`, `insecure_skip_verify`, `follow_redirects`,
  `enable_http2`, `new_connection`, `ip_family`, `retry` and static
  `headers`;
- the credential keys (`basic_auth`, `bearer_token`,
  `bearer_token_file`);
- its own [`login`](AUTHENTICATION.md#logging-in-to-a-target),
  [`rate_limit`](REQUESTS-PAGINATION.md#rate-limiting),
  [`accept_status`](REQUESTS-RETRIES.md#accepting-other-statuses) and
  [`tls` block](STATIC-TARGETS.md#credentials-and-tls-of-a-target);
- its own `targets`, `from` and `until`, which replace the collector's.

For example:

```yaml
interval: 1m
targets:
  - name: staging
    collector: graphite_app
    target: http://graphite.internal:8080
    params:
      param_env: staging
  - name: databases
    collector: graphite_app
    target: http://graphite.internal:8080
    request:
      targets: [db.*.connections]
      from: -15min
```

A target's own `targets` are sent as written, so they cannot hold
placeholders; the collector's are filled from the target's `params`. With
[caching](RUNNING.md#response-caching), each target's own `targets`,
`from` and `until` are part of its cache key, so targets asking one server for
different series never share a result.

## Building without it

`graphite` is a request type like the others, carried by every build and the
published image. A build with
[`REQUEST_TYPES`](CONFIGURATION.md#choosing-request-types-at-build-time) that
leaves it out cannot load a `graphite` collector; the `graphite` decoder is
always there, so carbon lines in a file can be read by a build of `localfile`
alone.

## Specification

This is the `graphite` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `graphite` collector asks a Graphite render API — graphite-web, carbonapi or
anything answering `/render` alike — for the series of one or more Graphite
expressions. The probe's `target` is the Graphite server, required, and
checked as an `http` target is. The exporter MUST NOT accept pushed carbon
lines: it only pulls. Its keys:

| Key | Default | Rule |
| --- | --- | --- |
| `targets` | none | **Required**, at least one. Graphite expressions, each sent as a `target` query parameter. |
| `from` | `-15min` | The window's start, sent as `from`. Wide enough to hold a point of a series stored at one- or five-minute resolution. |
| `until` | `now` | The window's end, sent as `until`. |
| `path` | `/render` | As `http`'s. |
| `query`, `headers`, `basic_auth`, `bearer_token` / `bearer_token_file`, `login`, `forward_authorization`, `forward_headers`, `tls`, `retry`, `follow_redirects`, `redirect_trusted_hosts`, `enable_http2`, `new_connection`, `ip_family`, `allowed_schemes`, `accept_status`, `allowed_targets`, `denied_targets`, `rate_limit`, `proxy_url`, `proxy_basic_auth`, `proxy_resolve` | as `http` | With `http`'s rules. |

- The request MUST be `http`'s in everything but its URL — the same transport,
  credentials, retries, limits and proxy — and a `GET`; `method` and `body`
  MUST be rejected. The method MUST be left unset in the configuration, so a
  configuration validated again does not read as one that sets it.
- The URL MUST be the target with `path`, `query`, then every expression as a
  `target` parameter, `from`, `until` and `format=json`. `request.query` MUST
  NOT set `target`, `from`, `until` or `format`, in any case. A pair of the
  target's own query naming one of the four, in any case and however the name
  is escaped, MUST be dropped, so a probe's target can neither add an
  expression nor change the window or the format; a pair in which a `;` sets
  one MUST be dropped too.
- When the expressions a request carries, as configured and URL-encoded with
  `&target=` each, exceed 2048 bytes, the request MUST instead be a `POST` of
  the same parameters as an `application/x-www-form-urlencoded` body, with no
  query in the URL, retried as a `GET` would be, and posted again by a
  followed `301` or `302`. The `http_method` label MUST
  say which method, decided by the expressions alone, so it never changes
  between scrapes of one collector or static target.
- Every expression MUST be checked at load: not empty, no control character,
  quotes closed and brackets balanced, a quoted bracket not counted and a
  backslash, inside quotes or out, escaping the character after it; an expression
  listed twice, surrounding whitespace aside, MUST be refused naming both.
  Graphite functions MUST NOT be checked, since render APIs differ in them.
  `from` and `until` MUST NOT hold whitespace.
- An expression MAY hold `{{param_<name>}}` placeholders (§ 42.10a), filled
  as in the path, defaults, missing and unused parameters included. A value
  MUST hold only letters, digits and `_ - . : @ % + ~`; any other value MUST be
  refused with `400` before Graphite is contacted, since an expression has no
  escaping and a quote, comma, bracket or glob could change it.
- It MUST accept the `/probe` parameters `path`, `timeout`,
  `insecure_skip_verify`, `follow_redirects`, `enable_http2`, `new_connection`,
  `ip_family`, `header_<name>`, `param_<name>`, and `from` and `until`,
  which replace the window for the probe; an empty one, or one holding
  whitespace, MUST be answered `400`, and so must either for a collector of
  another type. A static target using a `graphite` collector MAY set `path`,
  `timeout`, `insecure_skip_verify`, `follow_redirects`, `enable_http2`,
  `new_connection`, `ip_family`, `retry`, `headers`, the basic and bearer credential keys, `accept_status`,
  `login`, `rate_limit`, and `targets`, `from` and `until`, which replace the collector's. A static target's
  `targets` MUST be checked like the collector's, repeats included, and MUST
  NOT hold placeholders. Its `from` and `until` MUST enter its cache key as
  the probe parameters of the same name, so it shares cached results with a
  probe asking for the same window; its `targets`, which no probe can set,
  MUST enter it in a section a probe's key never has, so two targets asking
  one server for different series never share a cached result, and a probe
  never reads one.
- `decoder.type` left unset or `auto` MUST be `graphite` (§ 15a); `json`
  MAY be set to read the answer as Graphite sent it.
