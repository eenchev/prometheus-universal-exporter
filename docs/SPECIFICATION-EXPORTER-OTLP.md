# Exporter Specification — OTLP

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

# 42. Dedicated self-health endpoint, OTLP, and deployment controls

The exporter MUST expose exporter self-health metrics separately from target
probe output. The dedicated endpoint MUST be configurable, for example:

```text
--web.self-metrics-path=/self-metrics
```

The default path MUST be `/self-metrics`, and the self-metrics MUST be served
at the configured path and nowhere else: one endpoint to scrape and protect,
with no alias. A deployment that wants the conventional `/metrics` sets
`--web.self-metrics-path=/metrics`. The path MUST be one fixed path of plain
segments — no query, fragment, trailing slash or pattern syntax — and a path
another endpoint uses (`/`, `/probe`, `/health`, `/ready`, `/collectors`,
`/endpoints`, `/-/reload`, `/debug`, `/debug/run`, `/debug/decode`, `/debug/series`,
`/debug/collector`, `/debug/otlp`, `/debug/otlp-test`) MUST be a command-line error (exit 2, before `--dry-run` or
startup) rather than moved aside.
The endpoint MUST NOT require `target` or `collector` query parameters and
MUST expose configuration, scrape, decode, transform, Python, limit, status,
duration, response-size, and emitted-series health metrics.

The chart values and monitors that expose this endpoint are specified in
[SPECIFICATION-CHART.md](SPECIFICATION-CHART.md) § 42.

## 42.1 OTLP export

The exporter SHOULD support optional OTLP/HTTP metrics export. When enabled,
configuration MUST include an OTLP endpoint and SHOULD support headers,
timeout, interval, TLS verification settings, service name, and resource
attributes.

`otlp.enabled` is the block's switch, and a block that sets any other key
MUST say it: `true` turns the export on, and `false` keeps the settings
without using or checking them. An `otlp` block with other keys and no
`enabled`, or an `enabled` left empty, MUST be refused when the configuration
loads, naming the block, the keys it sets, the line and both ways out —
settings without the switch would be ignored without a word, the endpoint
nothing is exported to. An empty block, `{}`, and none, need no switch; a
block written with no value at all is a key with no value, refused as
every such key is (§ 24.2). The same
rule MUST hold for `web.basic_auth` (§ 42.5), and for any block added later
that does nothing until an `enabled` key turns it on. The configuration
schema MUST say so, each other key of such a block requiring `enabled`
(`dependentRequired`). A key a merge key supplies counts as said (§ 24.2a),
unless the block sets it itself: an `enabled` the block leaves empty is the
one read, whatever a merged mapping says.

`otlp.interval` MUST control the export cadence and SHOULD default to 30
seconds. The interval MUST be that of the configuration in force: when a
reload, or an allocator's bundle (§ 42.14d), puts one in force, the next export
of the metrics, of the log records (`otlp.logs.interval`, § 42.1b) and of
the spans (`otlp.traces.interval`, § 42.1c) MUST be an interval of the new
configuration after the last export of each ended, and at once when that is
past, not when a wait armed with the interval before runs out. The exporter MUST buffer the latest general metric value for each
metric/label set between exports and include an exporter self-health snapshot
in each interval export. `otlp.timeout` MUST bound each export request and
SHOULD default to 5 seconds.

What an enabled export sends and connects with MUST be checked when the
configuration loads, by the checks a collector's request gets (§ 4), rather
than failing every export:

- `otlp.headers` names MUST be valid header names, none set twice in
  different case, and their values MUST hold no control character other than
  a tab; a name in `{{...}}` is no header name.
- `otlp.tls.cert_file` and `key_file` MUST be set together, and the files the
  `tls` block names — `ca_file`, `cert_file`, `key_file` — MUST be readable
  and hold a certificate or key, since the export needs them from its first
  request.
- `otlp.interval` MUST be at least `1s`, and `otlp.timeout` MUST NOT be
  negative; a shorter or negative interval MUST be refused naming the value
  and the least, not replaced by the default.
- `otlp.resource_attributes` MUST NOT set `service.name`, which
  `otlp.service_name` sets: the resource would carry the key twice. The error
  MUST point at `service_name`. The same MUST hold for a static target's
  `otlp.resource_attributes` (§ 42.14).

An attribute of `otlp.resource_attributes` written `""` MUST be the
attribute left out, as a `transform.labels` value written `""` is the label
left out (§ 6): the resource MUST NOT carry it. An export MUST NOT hold an
attribute without a value, on a resource or on a data point; a data point's
attributes are its series' labels, none of which is empty (§ 18.1).

Both metric classes MUST be exportable through the same OTLP exporter:

1. general metrics emitted by `/probe`; and
2. exporter self-health metrics from the dedicated self-health endpoint.

OTLP export MUST be best-effort by default. An OTLP destination failure MUST
NOT turn a successful Prometheus probe into a failed probe. OTLP requests MUST
have bounded timeouts and MUST NOT log authorization headers or credentials.

The implementation MAY use the OTLP/HTTP JSON representation. Gauge,
counter, histogram and summary data, labels, timestamps, descriptions, and
resource attributes MUST be preserved:

- A gauge MUST be an OTLP gauge, and a counter a monotonic sum with cumulative
  temporality. A gauge read from an OpenMetrics `info` or `stateset` family
  (§ 14.1) MUST be a non-monotonic sum with cumulative temporality, whatever
  its values, and its points MUST NOT carry a start time.
- In the JSON representation every enum MUST be written as its number, as
  the OTLP/JSON encoding requires, never as its name: `aggregationTemporality`
  MUST be `2`, cumulative, and a log record's `severityNumber` a number.
- A histogram MUST be an OTLP histogram with cumulative temporality, its count
  and sum — without the sum, which OTLP allows, when it was read from a target
  without a `_sum` (§ 14.1) — and its buckets converted from Prometheus's
  cumulative counts to OTLP's per-bucket counts: the finite upper bounds, in ascending order, as
  explicit bounds, and one count more than bounds, the last being everything
  above the highest bound — Prometheus's `+Inf` bucket, which MUST NOT appear
  as a bound. The per-bucket counts MUST add up to the count.
- With `otlp.exponential_histograms`, a boolean that MUST default to false,
  the exporter's own duration histograms (§ 22) MUST be exported as OTLP
  exponential histograms instead, and nothing else: a histogram read from a
  target has classic buckets alone and stays an explicit-bucket histogram.
  Such a point MUST have cumulative temporality (`aggregationTemporality`
  `2`), its count, sum, `scale`, `zeroCount` (the observations of 0), its
  positive buckets as `positive.offset` and per-bucket `bucketCounts`, no
  negative buckets, and `min` and `max` once it has observed anything; the
  zero count and the bucket counts MUST add up to the count. Bucket `i` MUST
  hold the durations `v` with base^i < v <= base^(i+1), base being
  2^(2^-scale), mapped as OpenTelemetry's data model specifies: an exact
  power of two by its exponent, any other value as ceil(log2(v) × 2^scale)
  − 1. The recorder MUST start at scale 20 and keep at most 160 buckets, as
  OpenTelemetry's SDKs do by default, lowering the scale by as little as
  keeps every bucket within 160 whenever an observation would need more, by
  merging each 2^n neighbouring buckets into the bucket i >> n.
- A summary MUST be an OTLP summary with its count, sum and quantiles, and a
  summary without quantiles, such as `go_gc_duration_seconds` (§ 22.0a), MUST
  still carry its count and sum. OTLP's summary cannot leave either out, an
  unset field being 0, so a summary read from a target without a `_count` or a
  `_sum` is exported with 0 for it.
  A summary's quantiles MUST be exported in ascending order.
- A family with a series whose values its type does not allow — the value
  rules of § 21: a counter that is NaN or negative; a histogram whose `_sum`
  is NaN or negative or stands beside a negative bound, with a bound that is
  NaN, whose cumulative bucket counts fall or exceed its `+Inf` bucket's,
  whose `+Inf` bucket and `_count` differ, or that has neither; a summary
  whose `_sum` is NaN or negative, with a quantile that is NaN or outside 0
  to 1, or with a negative value for a quantile — cannot be a monotonic sum,
  a histogram or a summary in OTLP either, and MUST be exported as gauges
  under the names of its samples, with the series and values the text format
  writes: a counter as the gauge of its name; a histogram `h` as `h_bucket`
  with an `le` attribute, in ascending order and with `+Inf`, and `h_sum` and
  `h_count` where the series has them; a summary `s` as `s` with a `quantile`
  attribute, and `s_sum` and `s_count` likewise; `le` and `quantile` written
  as the text format writes them, over a label of the series' own by that
  name. Every series of the family in the export MUST be exported so, so that
  a name is one kind of metric in it; such a point MUST NOT be dropped for
  its values, and MUST NOT carry a start time. A family with no such series
  MUST keep its kind.
- A metric declared a histogram or summary but carrying no such data MUST be
  exported as a gauge of its value.
- Every series of a family MUST be a data point of one OTLP metric, not a
  metric of its own.
- NaN and the infinities MUST be encoded as the protobuf JSON mapping writes
  them — `"NaN"`, `"Infinity"`, `"-Infinity"` — since a JSON number cannot
  express them, and one such value MUST NOT fail the encoding of an export.
- A data point's time MUST be the time of its scrape or the
  timestamp its series carries, never the time of the export that sends it,
  and MUST survive the wait for the export and any retry. The scrape is the
  trip that fetched the value from the target: an answer from the response
  cache, fresh or stale (§ 42.13), of a probe or of a static target's scrape,
  MUST be exported as of the trip that filled the entry — the very time the
  trip's own export carried — not as of the answer. The series the exporter
  adds about the answer itself — `http_exporter_result_stale`,
  `http_exporter_result_age_seconds` and a static target's health metrics —
  MUST be as of the answer.
- A cumulative point — a counter's sum, a histogram, a summary — MUST carry a
  start time: the time of its series' first exported point, per resource, and
  of the first point after a reset, when its count or value, or the sum of a
  summary without a count, went down. A point older than the newest exported
  of its series MUST NOT be taken for a reset, and a point MUST NOT start after
  its own time. A
  series not exported for an hour MUST be forgotten and start again. The
  series remembered MUST be at most twice `otlp.max_pending_points` (its
  default when unset); past that, the series exported least recently MUST be
  forgotten first, and start again when it comes back. What is remembered of
  a series MUST NOT grow with its labels past 256 bytes of its resource,
  name, type and labels: a series that takes more MUST be remembered by a
  digest of them, SHA-256 or one as hard to make two series share, and a
  series MUST NOT have the start time of another. A gauge MUST NOT carry
  one, nor a non-monotonic sum. A cumulative point of one of the exporter's own series MUST instead
  start at the series' creation time (§ 22.1b), which the exporter knows, and
  need not be remembered.
- A resource MUST be told from every other by its service name and the name
  and value of each of its attributes, and a series of a resource by its
  name, its type and the name and value of each of its labels, whatever bytes
  they hold: a label's value is the target's and may be any text, an `=` or a
  NUL included, and a service name and an attribute's name and value are
  whatever the operator wrote. The series whose label `a` is `1`, a NUL and
  `b=2` is not the series whose labels are `a="1"` and `b="2"`, and the
  resource with the attribute `a=b` of the value `c` is not the one with the
  attribute `a` of the value `b=c`. Two resources that differ in any part
  MUST be exported as two, each with its own points and none of the other's,
  the exporter's own resource among them. Two series that differ in any part
  MUST both be exported: a point of one MUST NOT replace a waiting point of
  the other, and MUST NOT keep an undelivered point of the other from waiting
  again (§ 42.1a). Each MUST have its own start time and its own resets, also
  when the two are of different resources.
- An export MUST have one writer for each stream. To a receiver a data point
  is its resource's, its metric's — the name and the kind: gauge, sum,
  histogram or summary — and its attributes', and a name is one metric of
  one kind under a resource; what waits for an export is told apart as
  series, by name, type and labels, and two of those may be exported as one
  stream, or as one name of two kinds. One scrape's result has neither
  (§ 21); the results of two under one resource — two probes, a probe and
  a static target without a resource of its own, a probe and the exporter's
  own metrics — may. An export MUST NOT hold two data points of one metric
  of a resource with the same attributes, and MUST NOT hold two metrics of
  one name under a resource, by the rule of a waiting series, that the
  later replaces the earlier:
  - of the points that would be one metric's with the same attributes, the
    one written last MUST be exported and no other: a gauge and an untyped
    series of one name and labels; a sample of a family exported as gauges
    and a gauge of that sample's name and attributes, `le` or `quantile`
    among them; a probe's series and the one of the exporter's own it is
    named and labelled like. Nothing MUST be logged for it;
  - of the kinds a name of a resource would be exported as, the kind of the
    point written last MUST be exported, with every point of that kind, and
    no point of another kind, whatever the points' attributes, those of
    `otlp.probe_attributes` included. It MUST be logged as a warning that
    names the metric, the kind exported, the kinds and the number of points
    left out and the resource's service name, and says to rename a metric or
    to give a static target a resource of its own; as one repeated failure
    (§ 25.1) for the resource and the name, whichever kind is written last at
    each export, with no line when it ends;
  - of the Prometheus names, the names the exposition writes the points
    under, that a name of a resource would be exported for in the kind
    exported, which under `otlp.metric_names: otel` may be more than one —
    the counters `x_seconds` and `x_seconds_total` — the name of the point
    written last MUST be exported, with every point of it, and no point of
    another, whatever their attributes. It MUST be logged as a warning that
    names the metric, the Prometheus name exported, the Prometheus names and
    the number of points left out and the resource's service name, and says
    to rename a metric or to export with `metric_names: prometheus`; as one
    repeated failure for the resource and the name, apart from the name's
    clash of kinds, with no line when it ends.

  Written last is queued last, a point that waits again after a failed
  export keeping the place it was first queued with (§ 42.1a), and the
  exporter's own points, taken at the export, are written after every queued
  one. A point left out so is replaced, not dropped: it MUST NOT be counted
  in `http_exporter_otlp_points_dropped_total`. A cumulative point left out
  for another kind of its name MUST still be a point of its series to the
  start times, a count the series had: the series starts at the first point
  an export had of it, sent or left out, a count that fell in a point left
  out is a reset, and the series is forgotten an hour after the last. Two
  writers of one counter, histogram or summary — one name, type and labels —
  are one series to the start times: the lower count of one after the
  other's is a reset. A family is exported as gauges, as above, when any of
  its series in the export is one whose values its type does not allow,
  whichever writer's and whether or not that point is then left out. An
  export in which no two series can be one stream — every name of one type,
  no family exported as gauges, no series named like one of the exporter's
  own — MUST be what it was before this rule, byte for byte, and MUST be made
  in one pass over its series, as it was.

`otlp.metric_names` MUST name the export's metrics: `prometheus`, the
default and `""`, as the exposition writes them, with no unit; `otel` as
OpenTelemetry names them. Under `otel` a counter's name MUST lose a trailing
`_total`, and then a name, a histogram's or a summary's family name
included, MUST lose a unit suffix to the metric's `unit`: its last word after
a `_`, with something before it, when that is a unit the OpenTelemetry
Collector's Prometheus translator writes — `days` `d`, `hours` `h`,
`minutes` `min`, `seconds` `s`, `milliseconds` `ms`, `microseconds` `us`,
`nanoseconds` `ns`, `bytes` `By`, `kibibytes` `KiBy`, `mebibytes` `MiBy`,
`gibibytes` `GiBy`, `tibibytes` `TiBy`, `kilobytes` `KBy`, `megabytes`
`MBy`, `gigabytes` `GBy`, `terabytes` `TBy`, `meters` `m`, `volts` `V`,
`amperes` `A`, `joules` `J`, `watts` `W`, `grams` `g`, `celsius` `Cel`,
`hertz` `Hz`, `percent` `%`, `ratio` `1` — or its last three words when
they are such a unit but `ratio` and `percent`, `per`, and `second`,
`minute`, `hour` or `day`, which MUST be the unit `<unit>/s`, `/min`, `/h`
or `/d`. It MUST hold for the exporter's own metrics, the probes' and the
static targets' alike. A family exported as gauges under its samples' names
MUST keep those names and have no unit. Two names the translation makes one
MUST be one name to the rule of one writer below, a different unit making a
different kind of it, logged with the unit, and two Prometheus names of one
kind and unit two writers of the name, never merged into one metric. Any other value MUST be refused
when the configuration loads, in a block that is switched on.

`otlp.scope` MAY name the instrumentation scope of the export, its `name`
and `version`; left out, every metric and every log record (§ 42.1b) MUST be
under the scope named `prometheus-universal-exporter` without a version, as
before, and written, under the scope it names, the version left out where it
is empty. A `scope` written MUST have a `name`, and its name and its version MUST
NOT hold a control character; it MUST be refused otherwise when the
configuration loads, in a block that is switched on, by the exporter and the
schema alike. A static target MUST NOT set a scope of its own.

`otlp.exporter_instance` MAY name the exporter replica that sends the
export. It is a block `enabled` switches, as `otlp.logs` is (§ 42.1b): one
that sets another key without it MUST be refused, and one switched off, or
in an `otlp` block switched off, MUST be kept unchecked and MUST leave the
export what it was without the block, byte for byte. Switched on:

- Every resource the replica sends MUST carry the attribute
  `otlp.exporter_instance.attribute`, `pue.exporter.instance` when left out
  or written `""`, with its value: the exporter-wide resource of the probes'
  series and the exporter's own metrics, the resource of every static target
  exported over OTLP, with an `otlp` block of its own or without one, and
  the resource of the log records (§ 42.1b). It MUST be part of the
  resource's identity as every attribute is, and the rule of the writers of
  one resource MUST be unchanged.
- The value MUST be `otlp.exporter_instance.value` as written, `${NAME}`
  expanded with `--config.expand-env`; left out or `""`, the
  `--allocator.member` name in allocator mode, at each bundle and reload as
  at the start, and otherwise the host name. It MUST be resolved when the
  configuration loads, at the start and at each reload; a host name that
  cannot be read, or is empty, with no value written MUST refuse the
  configuration, saying to set the value. The target allocator, which is no
  replica, MUST leave the value as written.
- The attribute MUST NOT be blanks alone, `service.name` or a key of
  `otlp.resource_attributes`, written `""` or not, and neither the attribute
  nor the value MUST hold a control character; the configuration MUST be
  refused otherwise, by the exporter and, but for the keys of
  `otlp.resource_attributes`, the schema alike. A static target exported
  over OTLP whose own `otlp.resource_attributes`, written `""` or not, or
  `otlp.labels_as_resource` name the attribute, or that sets
  `otlp.instance_id` while the attribute is `service.instance.id`, MUST be
  refused naming the target. `service.instance.id` MUST otherwise be taken.
- The start's `starting exporter` line MUST carry
  `otlp_exporter_instance_attribute` and `otlp_exporter_instance` when the
  configuration it starts with has the block on, `--dry-run` MUST list them
  under `details.otlp_exporter_instance` of the `config` check, resolved as
  startup resolves them, and the status page's OTLP section (§ 42.14a) MUST
  show them.

Probe results MUST be queued under the exporter-wide resource, a series known
by its name, type and labels, so a later probe's point for the same series
replaces an earlier one's. With `otlp.probe_attributes: true`, every point a
probe queues MUST carry a `collector` attribute and, when the probe named a
target, a `target` attribute holding the target as logs show it, without
credentials, so probes of different targets or collectors are exported apart;
a label of the series' own by either name MUST be kept. Off, the default,
nothing MUST be added.

### 42.1a Delivery

Export requests MUST be gzipped, with `Content-Encoding: gzip`, unless
`otlp.compression` is `none`; `gzip` MUST be the default, and any other value
MUST be rejected when the configuration loads, in a block that is switched
on (§ 24.3).

An export MUST be sent in requests of at most `otlp.batch_max_size` data
points, 8192 by default, whose bodies hold at most `otlp.batch_max_bytes` of
JSON before compression, 4MiB by default; a negative `batch_max_size`, and a
`batch_max_bytes` under 64KiB, MUST be rejected when the configuration loads,
in a block that is switched on, 0 being the default of either. An export
within both MUST be the one request it would be without them. One over
either MUST be split in the order of its resources, their metrics and their
data points, each request taking as many as fit within both before the next
is begun; a request MUST carry the resource and the scope of each of its data
points, and the metric — name, kind, description — of each, written again in
every request a resource or a metric goes on in. A data point that is over
`batch_max_bytes` alone MUST be sent in a request of its own. The requests of
an export MUST be sent one after another, each with its own retries, and a
request after the first MUST NOT be started when the export has no time left
for an attempt.

A request that fails with a network error, `429`, `502`, `503` or `504` — the
responses the OTLP/HTTP specification makes retryable — MUST be retried with
exponential backoff, 1 second doubling up to 16, or after the delay a
`Retry-After` header gives in seconds or as an HTTP date. With
`otlp.retry_jitter` J, from 0 to 1 (0 by default; outside it the
configuration MUST be refused once the block is switched on), each backoff
wait W MUST be a random wait from W×(1−J) to W; a `Retry-After` delay MUST
be waited in full. `otlp.timeout` MUST
bound each attempt. Retries MUST stop when another attempt could not start
within `otlp.interval` of the export's start, so one export never runs into the
next, and MUST stop at once when the exporter shuts down.

When the retries of a request run out, or no time is left to send it, the
export MUST stop, and the data points of that request and of every request of
the export not yet sent MUST be kept for the next export, except where a
newer value of the same series has been queued since; those of the requests
the endpoint accepted before it MUST NOT be kept, and the self-metric
snapshot MUST NOT be kept, since the next export takes a new one. A 3xx
response MUST NOT be followed (§ 42.15 rule 9): it is a misconfigured
endpoint, refused as below, and its warning MUST say that the redirect was
not followed, name `otlp.endpoint` as what to change, and carry the status
and, as `location_host`, the host its `Location` leads to (`no host` when it
names none), never a header's value. Any other
non-2xx response MUST NOT be retried, and the data points of that request,
and only those, MUST be dropped rather than kept, since the endpoint would
refuse them again; the export MUST go on with its next request. Each refused
request MUST be logged as a warning with the number of data points dropped
and the start of the response body, where the endpoint says why. Every
failed export MUST be counted (§ 22.0c), and logged as a warning with the
retries made as a repeated failure: in full the first time, and while it
fails the same way, the text it is recognised by (`model.SameFailureText`,
without the local port a connection was made from) unchanged, again only
every five minutes, the repeats in between at debug level; the first
export that gets through after it MUST be logged as recovered.

A 2xx JSON response MAY carry a `partialSuccess` with `rejectedDataPoints`,
written as a string or a number, and an `errorMessage`, for the request it
answers. Rejected data points MUST be counted in `http_exporter_otlp_points_dropped_total` and logged as a
warning with the count and the message, and MUST NOT be sent again; the export
is still a success. A message with no rejected data points MUST be logged as a
warning. A response that is empty, not JSON, or has no `partialSuccess` is a
full success.

On `SIGTERM` or `SIGINT`, the export loop MUST keep running through
`--web.shutdown-delay`, as the static targets keep being scraped, and the
exporter MUST then stop accepting requests, let the probes in progress finish,
stop the export loop, and make one last export, bounded by `otlp.timeout`, of everything pending — including the data
of an export the shutdown cut short — with a last self-metric snapshot, before
it exits. Static targets MUST NOT be scraped again for it. When that last
export fails, there is no next export to keep its data points for: they MUST
be dropped, counted in `http_exporter_otlp_points_dropped_total` (§ 22.0c),
and the warning MUST say that they are dropped and how many; a failed export
before the shutdown MUST still keep its data points as above. The shutdown MUST
be logged, and once it has begun a second `SIGTERM` or `SIGINT` MUST end the
process at once, without waiting for the probes or the last export. A
`SIGHUP` MUST keep reloading until the process exits, and MUST NOT end it.

The data points waiting for export MUST be bounded by `otlp.max_pending_points`,
100000 by default, a negative value being rejected. Past it, the oldest MUST be
dropped — points kept from failed exports before any queued since, and among
those the older first, a point keeping its age through every failed export
that queues it again — down to nine tenths of the limit, so that dropping is
not repeated on every point; they MUST be counted (§ 22.0c) and logged as a
warning. Replacing the value of a series already waiting MUST NOT count as a
new point. A point waiting MUST keep, besides its labels, no more than 256
bytes to know its series by, a digest of a longer series as a start time is
kept by (§ 42.1), and its resource's points MUST be exported in the order
of their series' keys still. With `otlp.probe_attributes`, the points of one
probe MUST share one copy of its target attribute, and MUST NOT keep any
more of the probe's request than that copy.

### 42.1b The exporter's own log

With `otlp.logs.enabled` true in an `otlp` block switched on, the exporter
MUST export its own log lines as OTLP log records, besides writing them to
stderr as it does without it, and MUST NOT add a dependency for it.
`otlp.logs` is a block `enabled` switches (§ 42.1): one that sets another key
without it MUST be refused, and one switched off, or in an `otlp` block
switched off, MUST be kept unchecked, by the exporter and the schema alike.

- The records MUST be sent as OTLP/HTTP JSON `ExportLogsServiceRequest`s to
  `otlp.logs.endpoint`, which left out MUST be `otlp.endpoint` with its
  trailing `/v1/metrics` made `/v1/logs`; an `otlp.endpoint` without that
  path and no `otlp.logs.endpoint` MUST be refused when the configuration
  loads. The requests MUST carry the `otlp` block's headers, TLS and
  compression, be bounded by its timeout, be retried, refused and dropped by
  the rules of § 42.1a, and be split by `otlp.batch_max_size` records and
  `otlp.batch_max_bytes` of JSON. A redirect MUST NOT be followed.
- Each record MUST be under the resource the exporter's own metrics are
  under (`otlp.service_name`, `otlp.resource_attributes` and, switched on,
  `otlp.exporter_instance`, § 42.1), and the scope
  they are under (`otlp.scope`, § 42.1), and carry the
  line's time, the time it was taken as its observed time, the OTLP severity
  number of its slog level — DEBUG 5, INFO 9, WARN 13, ERROR 17, a level
  between them as far from theirs, within 1 to 24 — with the level's name as
  the severity text, the message as its body, and the line's attributes,
  each a string, an int, a double or a bool as its value is, and an
  attribute of a group named after the group and a dot. A value JSON has no
  number for, a whole number past an int, a duration, a time and an error
  MUST be strings. A record MUST have each attribute key once, as OTLP
  requires: of a key given twice — by `With` and by the line, or by a group
  and a name its dot makes alike — the value given last, where the key was
  first given. A value whose `Error` or `String` panics MUST be the string
  `<nil>` when it is a nil pointer and `!PANIC: ` and the panic otherwise, as
  slog's handlers write it, and the line MUST be logged and exported.
- Only the lines at or above `otlp.logs.level` — `debug`, `info`, `warn` or
  `error`, in any case, `info` by default, any other value refused — MUST be
  exported, whatever `--log.level` writes to stderr.
- Logging MUST NOT wait for the export: the records waiting MUST be bounded
  by `otlp.logs.max_pending_records`, 10000 by default, a negative value
  refused, and a line that finds the bound reached MUST be dropped and
  counted (§ 22.0c). They MUST be sent every `otlp.logs.interval`, 5 seconds
  by default and at least 1 second, in the background. What an export could
  not deliver for a reason worth retrying MUST wait for the next export,
  before the lines logged since, the oldest dropped past the bound.
- What the export logs of itself MUST NOT be exported, so that a failing
  collector cannot feed the export lines about itself: it MUST be written to
  stderr alone, and logged as a repeated failure (§ 25), once and then at
  most every five minutes, with a recovery line when an export gets through
  again.
- A reload that switches `otlp.logs` off MUST stop taking lines at once and
  drop those waiting; one that switches it on MUST take the lines logged
  from then on.
- At shutdown, after the metrics' last export (§ 42.1a), the records waiting
  MUST be sent in a last export within what is left of the same
  `otlp.timeout`, and at least a second; when it fails its records MUST be
  dropped and counted. No line logged after it is exported.
- The log export MUST NOT change readiness (§ 23), and its state MUST be on
  the status page (§ 42.14a).
- With `otlp.traces` on too (§ 42.1c), a record of a line logged during a
  probe or a scrape, its own or a shared trip's, MUST carry the trace's
  `traceId`, the `spanId` of the innermost stage span whose times hold the
  line's time, else the probe's or the scrape's span, and `flags` 1, the
  sampled bit, when the trace was exported by the time the export takes the
  record from its queue, and none of them otherwise: a trace dropped, or
  not yet decided, MUST NOT be linked, then or later. A stage's failure
  MUST be logged before the stage ends. A trace's ids MUST be made when the
  probe or the scrape begins, so that the line, which waits in the queue,
  is linked to the spans made of them at its end. The lines on stderr MUST
  carry no trace or span id, but for the trace id that `--log.trace-id`
  adds (§ 25), which MUST NOT change the records.

### 42.1c Traces of slow requests

With `otlp.traces.enabled` true in an `otlp` block switched on, the exporter
MUST export a trace of each `/probe` request and each scheduled static
target scrape that took `otlp.traces.threshold` or longer, with
`otlp.traces.errors` of each that failed whatever it took, with
`otlp.traces.parent_based` of each probe whose caller sampled it, and of an
`otlp.traces.sample_ratio` share of the rest, at most
`otlp.traces.max_per_second` a second, and MUST NOT add a dependency for
it. `otlp.traces` is a block `enabled` switches (§ 42.1), as
`otlp.logs` is (§ 42.1b).

- The spans MUST be sent as OTLP/HTTP JSON `ExportTraceServiceRequest`s to
  `otlp.traces.endpoint`, which left out MUST be `otlp.endpoint` with its
  trailing `/v1/metrics` made `/v1/traces`; an `otlp.endpoint` without that
  path and no `otlp.traces.endpoint` MUST be refused when the configuration
  loads. The requests MUST carry the `otlp` block's headers, TLS and
  compression, be bounded by its timeout, be retried, refused and dropped by
  the rules of § 42.1a, a `partialSuccess`'s `rejectedSpans` dropped and
  counted, and be split by `otlp.batch_max_size` spans and
  `otlp.batch_max_bytes` of JSON. A redirect MUST NOT be followed.
- `otlp.traces.threshold` MUST be 1 second by default and at least 1
  millisecond; `otlp.traces.errors` MUST be off by default. A probe MUST be
  timed, and its span MUST end, when its answer is ready, before it is
  written, as its duration in the self-metrics is: the time its caller takes
  to read the answer MUST NOT count. A failed probe
  is one answered with an error, with a stale result, or turned away by the
  concurrency limit, or one of a collector with `report_failures` that
  `error_handling` carried on past a failed stage (§ 19.5); a failed scrape
  one that left its target `up` 0.
- Which trace to export MUST be decided at the probe's or the scrape's end,
  from stages and requests recorded in memory as it went, by the code that
  times a debug run's stages: each stage once, for both. A trace
  not exported MUST be forgotten, its spans never made. While the export is
  off, a probe MUST record nothing and allocate nothing for it.
- A trace MUST be a span for the probe — SERVER, named `probe <collector>`,
  with `http.request.method`, `url.path`, `http.response.status_code` — or
  for the scrape — INTERNAL, named `scrape <static target>` — with
  `collector`, `target` as the log shows it, `static_target`,
  `request.type`, `series`, `response.bytes`, `cache.hit` and, when it
  failed, `error.type` and the status ERROR with its failure; under it an
  INTERNAL span for each stage the debug report names (the fetch, `files`,
  `decode`, `transform`, `validation`), for the cache's answer, the wait for
  a slot, an identical probe's shared trip and a stale answer, a `python`
  span within the transform of the scripts' time, and under the fetch's a
  CLIENT span, named by its method, for each request sent — each attempt of
  `request.retry`, each redirect, each page of `request.pagination`,
  each request of a chain and of the first 100 items of its fan-out,
  `request.login`'s login — with `http.request.method`, `url.full`,
  `server.address`, `server.port`, `http.response.status_code`,
  `http.request.resend_count`, `retry.attempt`, `pagination.page`,
  `pue.chain.step` and `pue.chain.item`, `redirect` and `login`, the last
  kept span of a step whose items were left out with
  `pue.chain.items_not_traced`, ERROR for a request that got no answer, or an
  answer its request type takes for a failure, or an HTTP answer of 400 or
  more, and a `rate_limit` span before a request that waited for its
  turn. Under an http, graphite or kubernetes request's CLIENT span (a
  listing's page, or a kubelet's summary) there MUST be an
  INTERNAL `http.first_byte` span from the request's start, when it asked
  for a connection, to the answer's first byte, and under it `http.dns`,
  `http.connect` and `http.tls` for the lookup, the connection and the
  handshake the request made, each only when it made it and none on a
  connection it reused, with the times `$timings` measures; a request that
  failed before its first byte MUST have the phases that went through under
  its own span. The phases MUST be timed while the trip is traced whether or
  not a rule reads `$timings`, and each request's MUST be its own, a
  redirect's not the request's before it, and a redirect the trip refused
  to follow, never sent, MUST have none. Under the CLIENT span of a tcp,
  tlscert, ldap, redis, sshexec, sshfile, grpc, sql, smtp, imap, pop3, ftp,
  modbus, mqtt, websocket, amqp, kafka, mongodb, nats, sip, whois, gnmi or
  dns request there MUST be
  INTERNAL `connection.dns`, `connection.connect` and `connection.tls`
  spans, `connection.handshake` for an SSH handshake or a database
  driver's TLS handshake and login, for the connection
  made for it, each only when it was made, and of a connection made again
  under `request.retry` those of the attempt that made it: of tcp's and tlscert's request,
  whose connection is made for it; of the first command, operation or
  call sent on an ldap or redis connection, a redis Sentinel's and its
  primary's each their own, and `connection.tls` of ldap's StartTLS that
  of the STARTTLS operation, an ldap or sip connection that could not be
  made being its first operation's span, ldap's `STARTTLS` or `BIND` and
  sip's `OPTIONS`, failed, from when connecting began; of the first request of the sshexec or
  sshfile scrape that began making its connection, none of another scrape
  that came to wait for it, and none on one kept; of the grpc call during
  which grpc-go made its connection, not one it made before the call, without
  `connection.dns`, the name's lookup being grpc-go's resolver's, and none
  on a connection kept or behind a proxy for `connection.connect`; of the
  first statement sent on a sql connection made for the scrape, none on
  one kept; of the `CONNECT` or `GET` request a connection made through
  the shared dialer was made for, a later STARTTLS's `connection.tls` of
  the request that asked for it, the first request sent on a sip or snmp
  connection, and a dns question's connection over TCP or TLS, none over
  UDP to an address. Of an ipmi, ntp, radius, chrony or snmp request, and a
  sip one over UDP, there MUST be `connection.dns` alone, for a name looked up. A
  request's span MUST begin no later than the phases under it. Trace and span ids MUST come from `crypto/rand` and be written in
  lowercase hex; times MUST be decimal nanoseconds.
- A probe whose request carries a readable W3C `traceparent` MUST continue
  its trace: its span of the header's trace id, the header's span its
  parent; its sampled flag MUST keep the trace only under `parent_based`,
  and the other rules MUST decide it as any other.
- With `otlp.traces.propagate`, false by default, each HTTP request (a
  graphite one's, and each page's request of a kubernetes listing to the
  API server, too) and each gRPC call, as metadata, of a probe or a
  scrape MUST carry a W3C `traceparent` of its trace with a span id of the
  request's own, which its CLIENT span MUST then have, a redirect followed
  one of its own, and the `tracestate` its spans would carry if kept by the
  rule that has already kept it, else the caller's without a `th`. Its
  sampled flag MUST be `01` only where `parent_based` (the caller's flag)
  or `sample_ratio` (the trace id) has kept the trace when the request is
  sent, and `00` otherwise; a debug run's (§ 42.17), never exported, MUST
  be `00`. With the trace export off, a probe's caller's
  readable `traceparent`, and its readable `tracestate`, MUST be passed on
  as they came, no id made. A `traceparent` the request sets itself, in
  `request.headers`, `request.metadata` or a forwarded header, MUST be
  sent as it is, with no `tracestate` added; a `tracestate` it sets
  without a `traceparent` MUST be dropped, on an HTTP request and a gRPC
  call alike, wherever the exporter sends a `traceparent` of its own or of
  its caller's; a login's request MUST carry none. A trip shared by identical probes MUST be sent under the trace of
  the probe that started it, and only that probe's span of a request MAY
  have the id it was sent under. Without `propagate`, the exporter MUST
  NOT send a `traceparent` to its targets.
- A trace MUST be decided once, at its end, by these rules in this order,
  the first that keeps it naming why, and MUST be dropped when none does:
  `slow`, it took `otlp.traces.threshold` or longer; `error`, it failed,
  under `otlp.traces.errors`; `parent`, under `otlp.traces.parent_based`
  (off by default), the readable `traceparent` of its probe's caller has
  the sampled flag (`01`) set; `ratio`, its randomness is at least the
  rejection threshold `2^56 − round(sample_ratio × 2^56)`.
  `otlp.traces.sample_ratio` MUST be 0 by default, which keeps nothing by
  the ratio, and from 0 to 1, a value outside refused when the
  configuration loads; 1 MUST keep every trace. A trace's randomness MUST
  be the last 56 bits of its trace id — the caller's as it came, or the
  exporter's own from `crypto/rand` — or the caller's explicit randomness,
  `ot=rv` of 14 hex digits in its `tracestate`, where it sent one, so that
  the same trace id MUST be decided alike every time and as OpenTelemetry's
  consistent probability sampling decides it. There MUST be no
  per-collector or per-target rule.
- `otlp.traces.max_per_second`, 0 by default for no cap and refused when
  negative, MUST cap every trace the rules kept, slow and failed ones too,
  by a token bucket of as many tokens that fills at as many a second and
  starts full; a trace that finds no token MUST be dropped and counted as
  `rate`. A trace kept by `parent` or `ratio` MUST take a token only while
  half the bucket, rounded down, is left after it. The bucket MUST go by
  the exporter's clock and MUST NOT make a probe wait.
- The spans of a trace the ratio kept MUST carry, in `traceState`, the
  `ot` member with `th` the rejection threshold as 14 hex digits with the
  trailing zeros removed (`0` for 1), before the caller's `tracestate`
  members, the `ot` member's other fields kept and its `th` replaced, the
  members past 32 dropped from the right; those of a trace kept by
  `parent` MUST carry the caller's `tracestate` as it came; those of one
  kept as `slow` or `error` MUST carry it without a `th`. A `tracestate`
  that is not readable, or beside no readable `traceparent`, MUST NOT be
  propagated. With `parent_based` or `sample_ratio` on, the probe's or the
  scrape's span MUST carry `sampling.reason`, the rule that kept it; with
  neither, the export of a trace MUST be what it was without these rules,
  no `sampling.reason`, and no `traceState` without a caller's
  `tracestate`.
- A request's `url.full` MUST withhold its userinfo, every query value and
  its fragment, as an error in the log quotes a URL, and `target` the values
  of query parameters named like credentials, as the log shows a target; a
  span MUST carry no header and no body.
- A span MUST carry nothing the log does not. Of a request, a stage or a
  probe that went through it MUST carry no text the target sent — a tcp
  greeting, a command's stderr, an HTTP status line's reason, a request's
  outcome as a debug report tells it — but only numbers, yes-or-no
  answers and names of a set of the exporter's own that its request type
  works out of the answer, each attribute of its value's type (int,
  bool, double or string): for dns `dns.question.type`,
  `dns.answer.count` and, for a name not found, `dns.response.not_found`;
  for sql `db.response.returned_rows`, `sql.columns` and
  `sql.connection.reused`; for grpc `rpc.grpc.status_code`, the code's
  number; for ntp `ntp.stratum`, `ntp.offset_seconds` and
  `ntp.delay_seconds`; for ldap `ldap.result_code` of each operation the
  server answered and `ldap.search.entries` of each `SEARCH` page; for
  tlscert `tls.protocol.name`, `tls.protocol.version`, `tls.cipher`,
  `tlscert.key_exchange`, `tlscert.key_exchange.post_quantum`,
  `tls.server.not_after`, `tlscert.certificates`, `tlscert.verified`,
  `tlscert.ocsp.stapled`, `tlscert.ocsp.status` when a staple gives one,
  and `tlscert.leaf.days_until_expiry`; for redis `redis.reply.type` and a
  bulk string's `redis.reply.bytes` or an array's `redis.reply.elements`,
  never a reply's value; for sshfile `sshfile.files` and `sshfile.bytes`
  and for s3file `s3file.objects` and `s3file.bytes`, of the read that
  went through; for tcp
  `tcp.greeting.bytes`, `tcp.greeting.matched` and `tcp.answer.bytes`, for
  sshexec `process.exit.code`, `sshexec.stdout.bytes` and
  `sshexec.stderr.bytes`. Of a failure it MUST carry what the log line of
  that failure has: a failed stage's message, and that of the last request
  sent within a fetch stage that failed, MUST be the error the log line of
  the stage's failure has; an HTTP answer of 400 or more MUST say
  `received HTTP status <code>`; a request that failed and was sent again,
  or was followed by one that went through, MUST have no message, only its
  `error.type`.
- A probe's trace MUST be under the exporter-wide resource, a static
  target's under its own (`targetResource`, § 42.1), each with
  `otlp.exporter_instance` when it is on, and under `otlp.scope`, by the code
  that makes the metrics' resources and scope.
- A debug run MUST NOT be exported, counted or take a token of the rate
  cap; with the export on, the Collectors page's OTLP tab MUST show the spans
  the export would make of a run, by the export's own code, and whether a
  probe or a scrape like it would be exported, by which rule, or why no
  rule would keep it, with the ratio's randomness and threshold when the
  ratio was tried, and that the rate cap is not taken by a run; its
  endpoint test MUST offer the traces endpoint, sent
  `{"resourceSpans":[]}`. A run MUST have trace ids, which its requests
  carry under `propagate` and its request lines show, with the sampled
  flag `00` and a `tracestate` without a `th`, whatever the rules would
  make of a probe's, since a run's trace is never exported; its log records MUST
  show the trace and the span they would be linked to, saying that a run's
  are not, and its log export body MUST carry none.
- A probe MUST NOT wait for the export: the spans waiting MUST be bounded
  by `otlp.traces.max_pending_spans`, 10000 by default, a negative value
  refused, and a trace that finds no room for all of its spans MUST be
  dropped whole and counted (§ 22.0c). They MUST be sent every
  `otlp.traces.interval`, 5 seconds by default and at least 1 second, in the
  background; what an export could not deliver for a reason worth retrying
  MUST wait for the next export, before the spans queued since. The queue
  MUST be kept as whole traces and MUST NOT be cut inside one: past the
  bound, after a failed export or a reload that lowers it, the oldest
  traces MUST be dropped whole and counted, the rest of a trace an export
  delivered the start of being a trace of its own.
- What the trace export logs of itself MUST be written to stderr alone, as
  the log export's lines are (§ 42.1b), as a repeated failure (§ 25).
- A reload that switches `otlp.traces` off MUST drop the spans waiting and
  stop the recording; one that switches it on MUST record the probes and
  scrapes from then on. A probe or a scrape that ends after a reload
  switched the export off MUST NOT be queued, whatever the configuration it
  began under said, and MUST be counted nowhere, so that a later reload
  switching the export on again sends nothing of it.
- A trip shared by identical probes MUST record its spans apart from any
  one probe's: every probe that used it MUST have the trip's stages and
  requests in its trace, with span ids of its own — the probe that started
  it under its probe span, one that joined it under its `shared_trip` span.
  A probe whose caller went away before the trip ended MUST end its trace
  with the status ERROR, `error.type` `abandoned` and a message beginning
  `the caller went away`, saying whether the probe started the trip or
  waited for an identical probe's, and MUST have what the trip had recorded
  by then, each request not yet answered ERROR, with `request.unfinished`
  `true`, ending when the probe did.
- At shutdown, after the metrics' last export (§ 42.1a) and before the log
  records' (§ 42.1b), the spans waiting MUST be sent within what is left of
  the same `otlp.timeout`, and at least a second; when it fails they MUST be
  dropped and counted.
- The trace export MUST NOT change readiness (§ 23), and its state MUST be
  on the status page (§ 42.14a).

## 42.2 CSV transformation

CSV MUST be usable without CSS or Python for the common case. The CSV decoder
MUST normalize header-based records, and a first-class `csv` transformation
MAY map a numeric column to a metric and named columns to labels:

```yaml
metrics:
  - name: server_cpu
    description: Server CPU utilization
    type: gauge
    error_mode: log
    expression: cpu
    labels:
      - name: server
        expression: server
transform:
  type: csv
```

With `decoder.csv.header: false`, a `csv` rule and its labels MUST name
columns by number, from 1, and a name — or `0`, or a number written with a
leading zero — MUST be refused at load.

A response has a column when any of its rows does: with a header row, a
column the header names, which every row then has, empty where the row is
shorter; without one, a number up to the length of the longest row; and of
rows a pre-script left, a key any row has. A row that lacks a column other
rows have holds an empty cell there.

A rule whose value is in a column the response does not have MUST be missing
its value on every row, with an error that says so and lists the columns the
response has — the names in order, at most twelve of them and the number of
the rest, each cut as a quoted value is, or for rows read by number how many
the longest has (`CSV column "used" is not in the response, whose columns
are "Used", "Host"; column names are matched exactly`). A name that equals
the one asked for once the blanks around both are trimmed and case is folded
MUST come before the others, so that the cut does not hide the name that
says what is wrong. A cell that is empty
in a column the response has MUST be a missing value that names the row,
counted from 1 without the header's line (`CSV column "used" is empty in row
3`). Both are missing values: `required` and `error_mode` decide, as for any
other. The rows MUST NOT be gone through for a column until a row lacks one
a rule names, and then once for that column.

A label read from an empty cell MUST be left off that series. A label naming
a column the response does not have MUST fail its rule instead, once for the
response however many rows it has, with an error naming the metric, the
label, the column and the columns the response has (`metric "used" label
"zone": CSV column "zone" is not in the response, whose columns are "host",
"used"; column names are matched exactly`). It is a failure and no missing
value: a rule that is not required and a label that is not required MUST
fail alike, the rule's `error_mode` decides what follows, as for a label
that cannot be read in the `xpath` transform, and the rule MUST make no
series of that response. A rule that finds no value in any row does not read
its labels, and reports the value.

A pre-script of a `csv` transform MUST be given the rows as the decoder made
them and MUST leave rows: `data` a list, of which a row that is a mapping
MUST be read by its keys and a row that is a list by number, from 1, so a
script may drop rows, change cells and add columns. Anything but a list left
in `data` MUST fail the transform, with an error that says what the script
left and what the transform reads (`python pre-script of a csv transform
left data as an object with 1 key; it must leave a list of rows, each row a
dict by column name or a list by column number`), rather than one that
speaks of the response. A row that is neither a mapping nor a list MUST fail
the transform too, naming the row's number, from 1, and what it is, rather
than be read as a row missing every column. Both MUST be script failures,
counted in `http_exporter_script_errors_total`, as what a pre-script of a
`css` or `xpath` transform leaves that is no markup is.

CSS remains a first-class transformation for HTML responses. It MUST NOT be
required for CSV responses and MUST NOT be used as the CSV transformation
name.

## 42.3 Additional tests and documentation

Tests MUST cover CSV transformation, OTLP payload shape, OTLP timeout/failure
behavior, and the guarantee that OTLP failures do not fail Prometheus probes.
The chart rendering these tests are the counterpart to is covered in
[SPECIFICATION-CHART.md](SPECIFICATION-CHART.md) § 42.3.
