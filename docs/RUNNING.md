# Running the exporter

How the exporter serves probes and runs over time: the OpenMetrics answer,
response caching and serving the last good result, identical probes that
share one request, concurrency limits, memory, probe deadlines, watching and
reloading the configuration, readiness and health checks, and shutting
down.

## Contents

- [OpenMetrics](#openmetrics)
- [Response caching](#response-caching)
  - [The cache's memory](#the-caches-memory)
  - [Serving the last good result when the target fails](#serving-the-last-good-result-when-the-target-fails)
  - [Revalidating expired responses](#revalidating-expired-responses)
- [Identical probes share one request](#identical-probes-share-one-request)
- [Limiting concurrent probes](#limiting-concurrent-probes)
- [Memory](#memory)
- [Probe deadlines](#probe-deadlines)
- [Watching the configuration](#watching-the-configuration)
  - [Descriptor files](#descriptor-files)
  - [Rejected reloads](#rejected-reloads)
- [Reloading on demand](#reloading-on-demand)
  - [What a reload changed](#what-a-reload-changed)
- [Readiness](#readiness)
  - [Health checks](#health-checks)
- [Shutting down](#shutting-down)

## OpenMetrics

`/probe`, `/self-metrics` and the static targets endpoint answer in
[OpenMetrics](https://github.com/prometheus/OpenMetrics/blob/main/specification/OpenMetrics.md)
1.0.0 when the scraper's `Accept` header prefers it, and otherwise in the
Prometheus text format, version 0.0.4. Prometheus 2 and 3 ask for OpenMetrics
first, so they get it. `curl`, a browser and any client that does not ask
get the text format. No configuration is needed. The answer's
`Content-Type` identifies the format, and the answer carries `Vary: Accept`.

In both formats, the series of a metric are written together under one
`HELP` and `TYPE`. The metrics appear in the order in which each first
appears, and a metric's series in the order in which they were produced (for
a `csv` rule, the order of the rows). Nothing is sorted. This holds whatever
order the series arrive in, for example with two rules of one name with
another rule between them, a script that emits a series of each metric row
after row, or a `prometheus` collector whose rules or `rename` give two of a
target's metrics one name. Each metric's series are answered as one group,
as the text format requires.

The two formats hold the same series, written as each requires, with one
difference in names: the samples of an OpenMetrics counter always end in
`_total`. A counter named `jobs_done_total` is the series `jobs_done_total`
in both, but one named `jobs_done` becomes `jobs_done_total` in OpenMetrics.
Name counters with `_total`, as Prometheus' naming conventions recommend,
and the names are the same whichever format a scraper requests; all of the
exporter's own counters follow this. In OpenMetrics, `untyped` is written as
`unknown`, timestamps are in seconds, `le` and `quantile` values are written
as floats (`1.0`), and the answer ends with `# EOF`. Prometheus reads both
formats the same way.

**Name clashes.** OpenMetrics forbids two families from claiming one name,
which the text format allows. A counter `foo_total` is the OpenMetrics
family `foo`, so beside a gauge `foo` the name would be used twice and
Prometheus would fail the scrape. The same applies to counters `jobs` and
`jobs_total`, and to a histogram `h` beside a gauge `h_count` (the
histogram's own `h_count` sample).

Families that would clash in this way are written as OpenMetrics `unknown`
families under exactly the names their samples have in the text format,
whichever comes first. The counter `foo_total` stays the series
`foo_total`, only without its counter type in OpenMetrics, and the gauge
`foo` stays a gauge. A counter gives way before a histogram or summary does.
A histogram or summary that still clashes is written as the `unknown`
families `h_bucket`, `h_sum` and `h_count` (for a summary, `s`, `s_sum` and
`s_count`). Every series is the same in both formats. Distinct names avoid
all of this and keep the types.

Two kinds of family have no OpenMetrics form of their own type, and are
written so that the answer stays valid:

- A counter named exactly `_total` would be a family with no name. It is
  written as the `unknown` family `_total`.
- A histogram that the target wrote with a `_sum` and no `_count`, or the
  reverse (see [Prometheus input](DECODERS.md#character-encodings)), is not an
  OpenMetrics histogram, which has both or neither. It is written as
  `unknown` families `h_bucket` and `h_sum` (or `h_count`), with the same
  series as in the text format.

A counter whose name was escaped by [`name_escaping: values`](METRICS.md#utf-8-names)
is written like any counter, and as Prometheus writes one. Its family is the
escaped name without a trailing `_total`, and its sample is the family with
`_total`, as plain text in both places. `my.errors`, exported as
`U__my_2e_errors`, is the family `U__my_2e_errors` with the sample
`U__my_2e_errors_total`. The escaping doubles every underscore, so
`my.requests_total` is exported as `U__my_2e_requests__total`, which is the
family `U__my_2e_requests_` with that same sample: the family keeps one of
the two underscores. A sample is always its family plus `_total`, which is
what lets an OpenMetrics reader (Prometheus, and this exporter's own
`prometheus` decoder) find the counter's sample in its family.

**Values OpenMetrics does not allow.** The text format lets a target write
values that OpenMetrics does not allow for a family of its type, and a strict
OpenMetrics parser refuses a whole answer because of one of them. The
exporter passes such values on in both formats: a negative counter that a
target wrote is neither refused nor left out. It keeps the OpenMetrics answer
valid in the same way as above. The family is written as `unknown` families
under its sample names, with the same series and values as in the text
format, and loses only a type that it does not conform to. A family has one
type, so the whole family is written this way when one of its series is:

- a counter that is `NaN` or negative (`+Inf` is a valid counter value);
- a histogram:
  - whose `_sum` is `NaN` or negative;
  - with a `_sum` and a bucket with a negative bound, which OpenMetrics
    allows only without a sum;
  - with a bound that is not a number, `le="NaN"`;
  - whose bucket counts decrease from one bound to the next higher, or whose
    highest bucket holds more than its `+Inf` bucket;
  - whose `+Inf` bucket and `_count` differ, as a target scraped between two
    of its updates writes them;
  - or with neither of the two (see [Prometheus input](DECODERS.md#character-encodings));
- a summary whose `_sum` is `NaN` or negative; one with a `quantile` outside
  0 to 1, such as percentiles written as `50` and `99`; or one with a negative
  value for a quantile. `NaN`, which a quantile is while nothing has been
  observed, is allowed.

A gauge and an untyped series may have any value. A target's counter
`jobs_total -5` is therefore `# TYPE jobs_total unknown` and `jobs_total -5`
in OpenMetrics, and a histogram `h` whose counts decrease is the `unknown`
families `h_bucket`, `h_sum` and `h_count`. A family whose values its type
allows always keeps the type. [OTLP export](OTLP.md#delivery) follows the
same rule, with gauges.

Order is not one of these cases. A histogram's buckets are written in
ascending order of `le`, with `+Inf` last, and a summary's quantiles in
ascending order, in both formats, whatever order the target wrote them in.

**Created timestamps.** OpenMetrics can give a counter, a histogram and a
summary a `_created` time, the time when it started counting. The exporter
writes none for what it reads from targets, on `/probe` and the static
targets endpoint: it cannot know when a target's counter started, and
OpenMetrics omits `_created` when it is not known. The exporter does know
the start time of its own counters, and writes it on the self-metrics
endpoint when `web.self_metrics.created_timestamps` is set; see
[Created timestamps](SELF-METRICS.md#created-timestamps).

To keep a Prometheus job on the text format, set its `scrape_protocols`:

```yaml
scrape_configs:
  - job_name: universal-exporter
    scrape_protocols: [PrometheusText0.0.4]
```

A Prometheus that asks for its protobuf format first, as it does when it
scrapes native histograms, gets OpenMetrics from `/probe` and the static
targets endpoint, which do not write protobuf. It gets protobuf from the
self-metrics endpoint, whose scrape-time histograms then also carry native
buckets; see [Native histograms](SELF-METRICS.md#native-histograms).

## Response caching

A collector may cache its results with `ttl`, a Go duration such as `60s`,
`1m`, or `3h`:

```yaml
collectors:
  - name: expensive_api
    request:
      type: http
    cache:
      ttl: 60s
    limits:
      max_cache_entries: 1000
```

While a cached result is younger than `ttl`, a repeat of the same probe is
answered from memory, and the target is not contacted again. Caching is off
by default. Omitting `cache` or setting `0s` disables it, and a negative
value is rejected at startup. `cache` is always a mapping: `cache: 60s` is
refused, with a message that shows the form to write instead.

The cache is in memory and local to the exporter process. Nothing is written
to disk, replicas do not share entries, and a restart empties it.

**The cache key.** A stored result is only ever returned to an identical
request. The key covers:

- the collector's name and its full effective configuration;
- the `target`;
- every `/probe` parameter the collector's request type accepts (`method`,
  `path`, `timeout`, `body`, `insecure_skip_verify`, `follow_redirects`,
  `enable_http2`, `new_connection`, `ip_family`, `message`, `from`, `until`
  and every `param_<name>`,
  whether it fills the request or only a
  [label value](REQUESTS-PATH-PARAMETERS.md#in-label-values));
- every header forwarded to the target, including a forwarded
  `Authorization` value and the `header_<name>` parameters that are
  forwarded.

Further rules:

- A parameter that changes nothing in what is sent is not part of the key:
  one that no request type knows, which a probe ignores, and a
  `header_<name>` for a header the collector does not forward. Probes that
  differ only in those share an entry, so a caller adding `&x=1`, `&x=2`,
  ... cannot fill the cache with copies of one result.
- The parameters are keyed as the probe reads them, not as they were
  written. `method=get` and `method=GET`, `timeout=5s` and `timeout=5000ms`,
  `insecure_skip_verify=TRUE` and `true` are one request and one entry. A
  parameter [given twice](CONFIGURATION.md#request-types) is refused, not keyed.
- Presence and absence differ. A probe that sends no credential, no
  forwarded header or no TLS override cannot read an entry stored by a probe
  that sent one, and two probes with different credentials never share an
  entry.
- The collector's definition is part of the key, so a configuration reload
  retires the entries cached under the previous definition.
- Credentials loaded from files are covered through their configured paths.
  A rotated credential file, or a secret changed in a
  [secret store](AUTHENTICATION.md#secret-stores), therefore applies to a
  cached request once the entry expires. Keep `cache` shorter than the rotation interval where that
  matters.

Only fully successful probes are cached; HTTP, decode, transform and
validation failures are not. A result that the scrape's deadline cut short,
such as the messages of an MQTT read window that ended early, answers only
probes with no more time than the one that got it. `limits.max_cache_entries` bounds each
collector's live entries and defaults to 1000. When the limit is reached,
expired entries are dropped first, then the ones closest to expiry. An
expired entry kept to be [revalidated](#revalidating-expired-responses)
counts towards the limit too.

### The cache's memory

Anyone who may call `/probe` can fill the cache by naming many targets, and a
long `ttl` keeps every result. The cache is therefore also bounded in bytes,
over all collectors: it takes at most a quarter of the memory limit, which is
the smaller of the container's limit and the Go memory limit (`GOMEMLIMIT` or
[`--runtime.memory-limit-ratio`](#memory)), or 512 MiB when there is
neither. A higher memory limit gives the cache more room.

Past the bound, the collector whose results take the most gives up those
closest to expiry. A flood of one collector's targets thus does not push out
the few results of another. Its dropped results are fetched again when they
are probed again, and `stale_if_error` has nothing to answer for them. The log
says so at most once an hour, as `the response cache is full`, with the
collector and the bound.

### Serving the last good result when the target fails

A target that is briefly unavailable (restarting, overloaded, behind an
unreliable network) fails its probes. Every series of the collector then
disappears from Prometheus for as long as the outage lasts, which breaks
graphs and fires absent-series alerts. `stale_if_error` keeps each result
for that much longer after `ttl`, and answers a probe whose trip fails with
the last successful result instead of the error:

```yaml
    cache:
      ttl: 30s
      stale_if_error: 5m
```

Within 30 seconds of a successful probe, repeats are answered from memory,
as described above. After that, the target is asked again. If it answers,
the new result is served and stored. If the trip fails and the last good
result of the same probe is less than 5m30s old, that result is answered
with `200`. A trip fails when the target is down, times out or answers an
error status, when its response cannot be decoded or transformed, when the
collector is at `max_concurrent_probes`, or when the collector is
[backing off](FAILURES.md#backing-off-from-failing-targets) from the target. After
5m30s, the failure is answered as usual. `ttl` may be `0s`: every probe then
goes to the target, and the last good result is kept only as a fallback.

Two kinds of failure are never answered with a stale result:

- **The target refuses the credential it was sent**: HTTP `401` or `403`, or
  gRPC `UNAUTHENTICATED` or `PERMISSION_DENIED`, from any request type, or
  the same answer to [`request.login`](AUTHENTICATION.md#logging-in-to-a-target)'s
  own request. A credential forwarded with
  `forward_authorization` is part of the cache key, but a token that has
  just been revoked would otherwise still be answered with the earlier
  result for as long as `stale_if_error` lasts. The probes that
  [`failure_backoff`](FAILURES.md#backing-off-from-failing-targets) keeps from the
  target after such a refusal are not answered stale either, because they
  stand for that refusal.
- **The collector's own
  [`allowed_targets` or `denied_targets`](REQUESTS-CONNECTIONS.md#restricting-targets)
  refuse the target**, answered `403`. The target's name now resolves, or a
  redirect now leads, to somewhere the collector may not go, and the refusal
  is the answer.

Such a probe fails as usual, and a static target's scrape publishes no stale
result. A fresh result within `ttl` is still answered from the cache without
asking the target, like any cached result.

A stale answer must never be mistaken for a fresh one. While
`stale_if_error` is set, every answer of the collector therefore carries two
series of the exporter's own:

```text
http_exporter_result_stale 0
http_exporter_result_age_seconds 0
```

- `http_exporter_result_stale` is `1` when the answer is the last good
  result standing in for a failed trip.
- `http_exporter_result_age_seconds` is how long ago the answered result was
  fetched from the target: `0` for a trip just made, and the entry's age for
  a cached answer. On the
  [static targets endpoint](STATIC-TARGETS.md), which serves each target's
  last result until its next scrape, the age is calculated at every read, so
  it shows how old the data is when Prometheus reads it. A target scraped
  every 10 minutes reads from `0` up to about `600` before its next scrape.

Watch these series instead of `up`, which stays `1` while stale results are
answered. `http_exporter_result_stale == 1` selects the targets that are
currently bridged by an old result.

The failure is still logged and counted in the self-metrics as it would have
been. A warning says that the last good result was answered and how old it
is, and `http_exporter_cache_stale_served_total` counts the stale answers. A
stale answer does not count in `http_exporter_scrape_success_total`. A
collector's rules must not produce either series name while `stale_if_error`
is set.

Samples are served without timestamps, so Prometheus stores the old values
at the time of each scrape: a counter stays flat, and a gauge repeats its
last value. Limit `stale_if_error` to outages you would rather bridge than
see: minutes, not hours. A changed collector definition never serves a
result stored under the old one. A [static target](STATIC-TARGETS.md) whose
scrape fails serves the last good result in the same way, marked stale,
while its `http_exporter_target_up` stays `0`.

Cache activity is visible per collector in the self-metrics as
`http_exporter_cache_hits_total`, `http_exporter_cache_misses_total`,
`http_exporter_cache_stale_served_total` and `http_exporter_cache_entries`,
which counts stale entries too. A cache hit counts as a successful scrape,
and cached metrics are still queued for OTLP export.
`http_exporter_scrape_http_status_code` and
`http_exporter_scrape_response_bytes`, of the [`details` group](SELF-METRICS.md#groups),
continue to describe the last real request to the target.

### Revalidating expired responses

The cache of an `http` or `graphite` collector also keeps, with each result,
the response it was produced from, when that response carried an `ETag` or
a `Last-Modified` header. Once the result is no longer fresh, the next trip
of the same probe asks the target whether the response is still current, as
RFC 9110 describes. It sends `If-None-Match` with the `ETag` exactly as
received, weak (`W/"..."`) or strong, and `If-Modified-Since` with the
`Last-Modified` exactly as received.

- A `304 Not Modified` answer means that the kept response is still current.
  Its body is used again, and the kept headers are updated from the 304's,
  as RFC 9111 § 4.3.4 specifies.
  - Each header that the 304 sends, such as `ETag`, `Last-Modified`,
    `Cache-Control`, `Expires` or `Date`, replaces the kept one. The
    exceptions are `Content-Length`, `Content-Encoding`,
    `Transfer-Encoding`, `Content-Type`, `Content-Range` and the connection's
    headers, which describe a body that the 304 does not have.
  - The trip then continues as if the response had just been downloaded. It
    is decoded and transformed again, with every rule seeing the original
    status (`$status` is `200`, not `304`) and the updated headers, and the
    new result is stored, fresh for `ttl`.
  - Only the download is saved; the series are produced anew on every trip.
- Any other answer is handled like any trip's answer: a new response that
  the collector accepts replaces the kept one, and a failing status fails
  the trip.

A 304 is never a failed status: it stands for the kept response, whose
status the collector accepted. A 304 to a request that was not conditional
on a kept response has nothing to stand for, and fails the probe as
`received HTTP status 304 Not Modified to a request that was not conditional
on a cached response`, unless `request.accept_status` accepts `304`, as
`[304]`, `["3xx"]` and `[any]` do. A request that the collector makes
conditional itself, with `If-None-Match` or `If-Modified-Since` in
`request.headers` or forwarded, is sent as configured, and its answer is not
treated as a revalidation.

An expired entry whose response has a validator is not dropped when its
`ttl` and `stale_if_error` have run out. It answers no probe, but stays for
the next trip to revalidate for another hour, unless a new result replaces it, a
reload changes or removes the collector, or `limits.max_cache_entries` needs its
place, in which case it is the first to go. It counts in
`http_exporter_cache_entries`. An entry without a validator is dropped when
it expires. The kept response holds the body as downloaded, up to
the collector's response limit, so each kept entry costs about the size of
its response in addition to its series. Both count towards the
[cache's memory](#the-caches-memory).

Revalidation and
[`stale_if_error`](#serving-the-last-good-result-when-the-target-fails) work
together, in this order:

1. A fresh result answers without a trip.
2. After `ttl`, the trip is conditional when the kept response has a
   validator.
3. A 304 or a new response answers with a fresh result.
4. A trip that fails (the conditional request answered `500`, or timed out)
   is answered with the stale result while it is within `stale_if_error`,
   and with the failure after that, even though the entry is still kept for
   the next revalidation.

Only a response that a single validator represents is revalidated:

- Its status must be 2xx, and not `206`. An error page that `accept_status`
  accepts is downloaded again each time, because a 304 never speaks for one.
- The validators go only to the URL that the response came from. When the
  target redirects, that is the last URL, and when it redirects somewhere
  else than before, the new URL is asked without them.
- It must have been fetched with `GET` or `HEAD`. That is the method of
  every `graphite` request except one too long for a URL, which is sent as a
  form with `POST`. A matching `If-None-Match` on another method asks the
  target for `412 Precondition Failed`, not a 304.
- A collector with [`request.pagination`](REQUESTS-PAGINATION.md#pagination) stores its
  pages merged into one response, which no single page's validator
  represents, so its responses are neither kept nor revalidated.

Every attempt of a conditional request carries the validators: a retry, and
the request sent again after a `401`, or a status in `relogin_on`, made
[`request.login`](AUTHENTICATION.md#logging-in-to-a-target) log in again.

Revalidation is on by default. A collector whose target sends validators it
does not honour can turn it off:

```yaml
    cache:
      ttl: 30s
      revalidate: false
```

`http_exporter_cache_revalidations_total{collector,result}` counts the trips
that revalidated a kept response, with `result="not_modified"` for a 304 and
`result="modified"` for a new response the collector accepted.
`http_exporter_scrape_http_status_code` shows `304` and
`http_exporter_scrape_response_bytes` `0` after a 304, since they describe
what the target sent; both are in the [`details` group](SELF-METRICS.md#groups), off by default. A [debug probe](DEBUGGING.md#debug-probes) sends the conditional
request the same probe would, and its report shows `If-None-Match` and
`If-Modified-Since` among the request's headers and the outcome as
`304 Not Modified; the cached body of <n> bytes was reused, with status 200`;
it refreshes nothing, so the entry stays as it was.

## Identical probes share one request

Several Prometheus replicas that scrape the same targets on the same
interval tend to probe at the same moment. When a probe arrives while an
identical one is already waiting on the target, it does not send its own
request. It waits for the request in flight and gets an exact copy of its
answer: the metrics, or the same error. A slow endpoint is then asked once
instead of once per replica, and a rate-limited one is not pushed over its
limit.

"Identical" means the same as for the response cache: the same collector
definition, target, probe parameters and forwarded headers, including
credentials. Two probes that could get different answers therefore never
share a request, and probes that differ only in parameters that change
nothing in what is sent still do. A `param_<name>` that fills a
[label value](REQUESTS-PATH-PARAMETERS.md#in-label-values) is a probe parameter like the
others: two probes that differ in it get different series and never share.

Sharing needs no cache. The cache helps the probes that arrive after one has
finished, and sharing helps the ones that arrive while it is still running.
With a cache, the probes that share a request fill the cache once.

The shared request belongs to no single probe. If the probe that started it
goes away, for example because its Prometheus timed out, the others still
get their answer. The request is cancelled only when every probe waiting on
it has gone. The request has the time of the probe that started it. If it runs
out of that time, the probes that have more ask the target again, together,
instead of failing with it.

The trip to the target is counted once in the self-metrics, however many
probes shared it. Every probe still counts in `http_exporter_scrapes_total`
and `http_exporter_scrape_success_total`, and each one that shared another's
request also counts in `http_exporter_probes_coalesced_total`. A failure is
logged once.

Sharing is on by default. A collector whose target must see every probe as a
separate request can turn it off:

```yaml
collectors:
  - name: counts_every_call
    coalesce: false
```

## Limiting concurrent probes

Identical probes share one request, but probes of different targets, or with
different parameters, each make their own, and all of a collector's targets
are often one backend. `max_concurrent_probes` limits how many trips to its
targets a collector makes at once:

```yaml
collectors:
  - name: inventory_api
    max_concurrent_probes: 8   # optional; 32 when omitted or 0
```

A trip is the request or file read, with the decoding and transforms that
follow it. A probe that would exceed the limit is not queued. It is answered
immediately with `503 Service Unavailable` (`collector inventory_api already
has 8 trips to its targets in progress, its max_concurrent_probes; this
probe was not sent`) and counted in `http_exporter_probes_rejected_total`.
`http_exporter_probes_in_flight` shows how close to the limit a collector
runs. Prometheus records the rejected scrape as `up` 0 with that reason, not
as a timeout.

- Probes that make no trip take no slot: one answered from the
  [response cache](#response-caching), one that
  [shares a request](#identical-probes-share-one-request) already in flight,
  and one [kept from a failing target](FAILURES.md#backing-off-from-failing-targets).
- A [static target](STATIC-TARGETS.md) shares its collector's limit, but
  waits for a free slot within its scrape budget instead of failing
  immediately, because nothing is waiting on its answer. If no slot frees up
  in time, the scrape fails in the `concurrency` stage. When the collector
  sets no limit, its static targets are not held to 32 but to the target
  file's [`concurrency`](STATIC-TARGETS.md#scraping), if that is more.
- The default, 32, is well above what one Prometheus usually sends a single
  backend at once. Lower it for a backend that cannot take many requests at
  a time, and raise it for a collector with many slow targets. A negative
  value is a configuration error.

Per-collector limits leave the process as a whole unbounded: twenty
collectors with a limit of 32 could hold 640 responses, and their series, in
memory at once. `--probe.max-concurrent` limits the trips of all collectors
together, on top of each collector's own limit:

```sh
prometheus-universal-exporter --probe.max-concurrent=64
```

With the flag at `0` and no [`web.basic_auth`](AUTHENTICATION.md#reaching-the-target), whoever
reaches `/probe` can start that many trips at once, so the exporter warns
of it at startup, or with the [target allocator](ALLOCATOR.md) when its first
configuration arrives:

```text
level=WARN msg="--probe.max-concurrent is 0 and /probe asks for no credential (web.basic_auth): whoever reaches it can start as many trips at once as every collector's max_concurrent_probes allows together; set --probe.max-concurrent, or web.basic_auth, on an exporter others can reach"
```

A probe over that limit is answered `503` in the same way, with a message
that names the flag (`the exporter already has 64 trips to targets in
progress, its --probe.max-concurrent; this probe was not sent`). It is
counted in `http_exporter_probes_rejected_exporter_limit_total`, separately
from the probes that its collector's own limit turned away. A static target
scrape waits for a slot. `http_exporter_trips_in_flight` shows how close to
the limit the exporter runs.

Static target scrapes that wait for a slot wait in line. A slot that frees
up goes to the first scrape in line that it can serve, that is, one whose
collector is under its own limit while the exporter is under
`--probe.max-concurrent`. A scrape waiting behind its own full collector
therefore never holds up another collector's. `0`, the default, leaves only
the per-collector limits, and a negative value is a command-line error.

**Choosing the limit.** The flag has no finite default, because the right one
depends on the memory the process may take, which outside a container nothing
says. The Helm chart does know it, and sets 64 trips and 24 Python workers for
its default of 512 MiB and half a core. What a trip takes depends most on the
size of the answer. In that pod, with answers of JSON from targets that all
answer in a tenth of a second, and every probe sent at once with 10 seconds
to finish:

| Answer | Trips at once | Most memory | Outcome |
| --- | --- | --- | --- |
| 5 KB, 50 series | 640 | 264 MB | all answered |
| 100 KB, 1,000 series | 640 | 234 MB | all answered, the last after 7 seconds |
| 300 KB, 3,000 series | 640 | 359 MB | nearly half ran out of time |
| 0.9 MB, 9,000 series | 64 | 390 MB | all answered, the last after 7 seconds |
| 0.9 MB, 9,000 series | 128 | 373 MB | all answered, the last after 7 seconds |
| 9 MB, one series | 8 | 255 MB | all answered in 2 seconds |
| 9 MB, one series | 16 | 375 MB | all answered in 3 seconds |
| 10 pages of 100 KB each | 64 | 349 MB | all answered, the last after 9 seconds |
| 5 KB, a Python transform | 64 | 512 MB | killed for its memory, by its Python workers |
| The same, `--python.max-workers=24` | 64 | 279 MB | 60 of 64 answered |

- **Memory.** One trip for each 8 MiB of the memory limit fits answers of up
  to about 1 MB: 32 at 256 MiB, 64 at 512 MiB and 128 at 1 GiB all stayed
  below their limit. Trips with larger answers, or many of them, wait for
  each other's [memory](#memory), so more trips at once take longer rather
  than more memory.
- **Python workers** are processes beside the Go heap, 11 MB each or more, so
  `--probe.max-concurrent` does not stand in for `--python.max-workers`. Give
  them about half of the memory, and at least one worker for each Python
  collector: with fewer, each scrape stops another collector's idle worker
  and starts its own, which took a scrape of a tenth of a second to more than
  two (see [Python](PYTHON.md#how-scripts-run)).
- **Scrapes at once** are the scrapes a second times the seconds each takes:
  1,000 targets scraped every 30 seconds that answer in half a second are 17.
  Targets that hang count for the whole of their timeout: 190 of them, at 10
  seconds each 30, fill 64 trips, and the probes of healthy targets are then
  refused. One collector's never can, with its 32. Where that is likely, and
  answers are small, raise the limit: a trip that waits for a small answer
  takes well under 1 MB.
- **CPU.** Trips past what the CPU can work through in a scrape's timeout only
  time out together. Refusing them at once leaves time for the others.
- **Files.** A limit on trips is none on connections, which have
  [their own](REQUESTS-CONNECTIONS.md#the-most-connections-at-once).

## Memory

The exporter's memory consists of the Go heap and the Python workers. The Go
heap holds responses, decoded documents and series while trips are in
progress, and the response cache. Each Python worker is a separate process.
`--probe.max-concurrent` bounds the trips, and the exporter itself what
their answers take together.
`--python.max-workers` and
[`limits.max_script_memory`](PYTHON.md#how-scripts-run) bound the second,
and `--python.max-idle-workers` and `--python.idle-timeout` set how many
workers are kept between scrapes, and for how long.

**The answers of all trips together.** One trip may hold many answers: the
pages of a [pagination](REQUESTS-PAGINATION.md#pagination), or those of the
16 requests a fan-out makes at once. The exporter therefore counts about how
much memory the answers of the trips in progress take, with what is decoded
of them and the requests under way, and keeps it to half of its memory
limit: the smaller of the container's limit and the Go memory limit
(`GOMEMLIMIT` or `--runtime.memory-limit-ratio`), or 1 GiB when there is
neither. There is nothing to set.

- A trip that needs more waits, within its deadline, for others to end.
  A fan-out then makes fewer requests at once, a pagination asks for its next
  page later, and an answer is read from its connection more slowly. The trip
  that began first goes first.
- A trip that needs more than that by itself is let through once the others
  are out of the way. `limits.max_response_bytes` bounds how much that is.
- A trip that gets no room in time fails in its fetch: `the answers of the
  scrapes in progress take about as much memory as the exporter gives them,
  268435456 bytes, and there was no room for this one in time: context
  deadline exceeded; give the exporter more memory, or scrape fewer targets
  with large answers at once`. That says nothing about the target, so it does
  not count for [`failure_backoff`](FAILURES.md#backing-off-from-failing-targets).
- The counts are estimates, seven bytes for each byte of an answer once it is
  decoded. An answer that is nothing but structure takes more, as "Decoded documents"
  below says.

`http_exporter_response_memory_bytes`,
`http_exporter_response_memory_waiting` and
`http_exporter_response_memory_wait_failures_total` show how near the limit
is ([Queues](SELF-METRICS.md#queues)).

**Expression memory.** A jq or yq expression can build far more than the
response it reads: `[range(40000000)]` holds gigabytes, and a definition
that calls itself never stops building. The probe's time limit does not
bound that. A `jq` or `yq` transform is therefore stopped when the
exporter's memory has grown by more than `limits.max_expression_memory`
while it ran (256 MiB unless set), and the scrape fails as a limit exceeded,
with an error that names the rule:

```text
the transform was stopped at metric "queue_jobs": the exporter's memory grew by more than limits.max_expression_memory, 268435456 bytes, while it ran; make the expression keep less at once, or raise the limit
```

The limit is a [size](CONFIGURATION-FILES.md#sizes) of at least 1 MiB. It applies to what the
transform holds, not to what it creates and releases.

- Go measures memory for the process, not for one scrape, so what other
  scrapes hold at the same time counts too. A transform is not checked in
  its first 20 milliseconds, within which nearly all finish, and one that
  runs longer may be stopped anywhere between the limit and twice the limit.
  Set the limit well above what the collector's answers need, and lower it
  only on an exporter that is short of memory.
- A [debug probe](DEBUGGING.md#debug-probes) reports the most that a transform's
  expressions held, as `jq transform memory` or `yq transform memory`, with
  `held_bytes` and `limit_bytes` among its logs. Use that to set the limit.
  Because it is the exporter's memory that is measured, probe when little
  else is being scraped.
- A single text, list or object larger than the whole limit stops its
  expression the moment an operator or a function creates it, without
  looking at the heap. An expression that doubles a text at every step is
  therefore stopped when the text first exceeds the limit, while holding
  that text, at most twice the limit, and the ones it was built from. A list
  counts as sixteen bytes per item and an object as forty-eight per key.
- A text, a list or an object that the answer itself holds was not created
  by the expression, however large it is, and reading it stops nothing. A
  copy of it, as `sort` and `tojson` make, does count.
- The failure is in the probe's `validation` stage and is counted in
  `http_exporter_series_limit_exceeded_total`, whatever `error_handling`
  says.
- The jq expressions of [pagination](REQUESTS-PAGINATION.md#pagination) and
  [logins](AUTHENTICATION.md#logging-in-to-a-target) run outside the
  transform and are subject to the same limit, on each page and on each of a
  login's answers. One that exceeds it fails the scrape as a limit exceeded,
  in the place where a failed request fails
  (`error_handling.on_fetch_error`), and is counted in the same metric. The
  error names its key, as `request.pagination.next ".." was stopped: the
  exporter's memory grew by more than limits.max_expression_memory, …`.

**Decoded documents.** A decoded document is larger than the response it was
read from, and the more of the response is structure, the larger the factor.
A response of only empty fields, list items or elements, which a faulty or
hostile target can send, takes tens of times its size in memory while its
scrape lasts. The bound on that is
[`max_response_bytes`](REQUESTS.md#compression-and-the-response-size)
(10 MiB unless set) times the scrapes in progress. For targets you do not
run, set it to what their answers need, and set `--probe.max-concurrent` to
what the memory allows. A [debug probe](DEBUGGING.md#debug-probes) shows an
answer's size beside its limit (`Size 3174 bytes, 0% of the response limit,
10485760 bytes`), from which to set it.

`limits.max_document_nodes` bounds the values a decoded document holds,
whatever its bytes: an object, an array or a scalar of JSON or YAML, an
element, an attribute or a text of XML and HTML, a cell of CSV, an entry
of TOML, INI, logfmt and influx. It is unbounded unless set; a few times
what the target's answers hold is a good value for one you do not run. A
document past it fails the scrape in the `decode` stage as a limit
exceeded, counted in `http_exporter_series_limit_exceeded_total`:
`the document holds more than 100000 values, its
limits.max_document_nodes; raise the limit, or ask the target for less`.

- The json decoder, of `json`, `ndjson` and `protobuf` alike, counts as it
  reads, and stops at the first value past the limit, before it makes it:
  a body of a million empty arrays costs no more than the limit's worth.
- The other decoders' values are counted once the document is parsed,
  before any rule reads it. The limit then bounds what the rules walk,
  and `max_response_bytes` what the parse takes.
- A Prometheus exposition and Graphite's series are bounded by
  `limits.max_metrics` as they are read; text, binary answers and `sql`
  rows are not counted.

**Series.** `limits.max_metrics` (10000 by default) bounds a scrape's series
as they are produced, not afterwards. Every transform stops at the first
series over the limit, and the scrape fails with `metric count 10001 exceeds
limit 10000; metric "orders" made 9200 of them, the most`: one over the
limit, because counting further would cost the memory the limit is meant to
save, and the metric that made the most of them, which need not be the one
that made the last. A failure the prometheus decoder stops at, before its
rules make their series, names none.

`limits.max_series_per_metric` bounds the series of one metric name, unset
by default: a label filled from user IDs or URLs then fails the scrape at
that metric, `metric "requests" has 501 series, more than
limits.max_series_per_metric 500`, before it takes the room of the others.
It is counted as `max_metrics` is, as the series are made, in the
`validation` stage and as a limit exceeded.

- A response of a million lines read with the regex `(\d+)` is refused after
  ten thousand and one series, not after a million. A jq rule produces a
  series, and its labels, as its expression gives each value, with or
  without `items`.
- The prometheus decoder keeps only the series its transform passes on
  (those its rules match, or that `include` and `exclude` select) and stops
  in the same way, so a large exposition of which a collector keeps a few
  series costs only what those few cost. With a `pre_script`, which receives
  every series, the decoder keeps them all, and the transform does the
  counting.
- A python transform's answer is bounded by `limits.max_output_bytes`, and
  its metrics are counted before they are read.
- The failure is in the probe's `validation` stage and is counted in
  `http_exporter_series_limit_exceeded_total`, whatever `error_handling`
  says.

What counts is the series the scrape keeps:

- An item that a rule carries on without, under `error_mode: log` or
  `ignore` (a value that is not a number, a required label that is
  missing), produces no series and uses none of the limit.
- A rule that fails as a whole after it has produced series (a jq program
  that fails part of the way, or an XPath expression the engine fails on)
  gives their share of the limit back. The rules after it have everything
  the limit leaves.
- A prometheus rule that carries on without a series that it cannot produce
  (because of its `type` or its `scale` on a histogram or a summary, or a
  required label that the series lacks) is counted the same way, by the
  series that it produces. The decoder stops only for the series that a rule
  is certain to pass on, and keeps the others that a rule matches; the
  transform counts those that it actually produces from them. If a rule
  matches twenty series and keeps five, the scrape passes under
  `max_metrics: 5`.
- One thing counts although it is not kept: a rule that produces more series
  than the limit has room for ends the scrape there, even if it would have
  failed as a whole later and released them all, because finding that out
  would mean producing every series the response describes.
- A rule with a [`histogram` block](METRICS.md#histograms-from-a-list-of-values)
  produces one series per histogram, counted when its first value arrives,
  and none for the values it counts.

**How the limits combine.** The limits multiply, and what a scrape can
cost is their product:

| What | Bound | Defaults |
| --- | --- | --- |
| The response, read | `max_response_bytes` | 10 MiB |
| The document, decoded | `max_document_nodes`, else tens of times the response | unbounded |
| The series | `max_metrics`, and `max_series_per_metric` of one name | 10,000 |
| A series' labels | `max_labels_per_metric` × (`max_label_name_length` + `max_label_value_length`) | 20 × 700 bytes |
| The answer to Prometheus | the series × their labels | about 140 MB at most |
| The cached results, all together | [a quarter of the memory limit](#the-caches-memory) | 512 MiB without a memory limit |
| The scrapes at once | `max_concurrent_probes` a collector, `--probe.max-concurrent` in all | 32 ([more for many static targets](STATIC-TARGETS.md#scraping)), unbounded (64 with the Helm chart) |

The defaults are generous, for targets you run. For a `/probe` whose
targets others choose, lower `max_response_bytes` and `max_metrics` to what
the answers need, set `max_document_nodes` and `--probe.max-concurrent`,
and keep the labels short: 1 MiB, 1,000 series of 10 labels of 100 bytes
and 16 scrapes at once is a few megabytes a scrape and tens of megabytes in
all.

**Go memory limit.** In a container with a memory limit,
`--runtime.memory-limit-ratio` sets the Go memory limit to a share of it.
The container's limit is read at startup from the container's own cgroup, as
`/proc/self/cgroup` names it, under cgroup v2 or v1, with or without a
cgroup namespace. The smallest limit on the way up to the root is used, so a
pod-level limit counts too:

```sh
prometheus-universal-exporter --runtime.memory-limit-ratio=0.8
```

The Go runtime then collects garbage more aggressively as its heap
approaches 80% of the container's limit, instead of growing past it into an
OOM kill. The remainder is left for the Python workers and the runtime's own
overhead. The startup log says what was set. The Target Allocator takes the
same flag.

- Without a container limit, the Go default stays, and `GOMEMLIMIT` in the
  environment takes precedence over the ratio.
- `0`, the default, leaves the limit off. The Helm chart sets `0.8`.
- Any other ratio must be at least `0.1`. A lower one is refused at startup
  and by `--dry-run`, because it would leave the Go heap almost nothing and
  the runtime would spend its time collecting garbage. Leaving room for the
  Python workers takes `0.5` to `0.95`.

`GOGC` in the environment is honoured as by any Go program. It is the
garbage collector's target: how far the heap may grow over the live data
before the next collection, 100 by default. Garbage collection is 13% to 22%
of the exporter's CPU. In measurements with `GOGC=400`, a probe of 5,000
series took 15% to 30% less time, in exchange for a heap that may grow to
about five times the live data between collections instead of two. With a
memory limit set as above, Go collects sooner as the heap approaches it, so
the higher target cannot push the process past the limit. The Helm chart
sets `GOGC` from `goGC.percent` (see
[the chart README](../charts/prometheus-universal-exporter/README.md#garbage-collector)).

## Probe deadlines

Prometheus states how long it will wait for each scrape in the
`X-Prometheus-Scrape-Timeout-Seconds` header: the job's `scrape_timeout`, or
a monitor's `scrapeTimeout`. A probe that takes longer is abandoned, and all
that Prometheus records is `up` 0 and a generic timeout. The reason the
probe was slow never reaches it.

A probe therefore gives itself that long, less `--probe.timeout-offset`
(500ms by default, as blackbox_exporter uses). When the time runs out, it
stops and answers with the reason while Prometheus is still waiting:

```text
collector legacy_text http failed: HTTP request failed: ... context deadline exceeded (the probe ran out of its 9.5s budget: Prometheus's scrape timeout less --probe.timeout-offset)
```

- A scrape timeout above `--probe.max-timeout`, 5 minutes by default,
  counts as that, and the error that the budget ran out says so (`the
  scrape timeout capped to --probe.max-timeout`). Whoever can reach
  `/probe` sends the header, and a timeout of years would hold a slot of
  `max_concurrent_probes` for as long as a target hangs. Raise the flag for
  a Prometheus job whose `scrape_timeout` is longer. It must be no shorter
  than `--probe.default-timeout`.
- A header that is not a positive, finite number (`0`, `-1`, `NaN`, `Inf`,
  text) is not a scrape timeout, and the probe is bounded like one without
  the header. A positive value is a budget however small: `1e-10` ends the
  probe immediately.
- The budget bounds the whole trip: the request or file read, decoding,
  transforms and Python scripts. The `timeout` probe parameter still bounds
  the request alone. Whichever ends first stops the probe.
- A budget that runs out while a metric rule is being evaluated (a jq or
  XPath expression or a CSS selector that takes too long, or a response with more nodes or rows than
  there is time to read) fails the probe in the `transform` stage. The error
  names the rule that it was at (`the transform was stopped at metric
  "queue_depth"`). It is not that rule's failure: its
  [`error_mode`](METRICS.md#when-a-metric-cannot-be-extracted) does not apply,
  including `ignore` and `log`, and nothing is counted against it. The series
  that the other rules produced are not answered or cached as if they were
  the whole response.
- An offset of half the scrape timeout or more would leave too little time,
  so a probe always keeps at least half.
- Without the header (a probe from `curl`, a script, or anything other than
  Prometheus), the probe gets `--probe.default-timeout`, 30s by default.
  This keeps a target that accepts the connection and never answers from
  holding the probe, and its collector's `max_concurrent_probes` slot,
  indefinitely. Its error names that flag instead. A `timeout` parameter
  bounds the request within that budget and cannot raise it: `timeout=1h`
  still ends after 30s, and the error says the parameter was capped. `0`
  leaves such a probe unbounded, and a negative value is a command-line
  error.
- A probe answered from the [response cache](#response-caching) needs no
  budget. Identical probes that
  [share one request](#identical-probes-share-one-request) share the budget
  of the probe that started it. If that runs out, a probe that has more time
  asks the target again.
- The offset covers writing the answer and the network between the exporter
  and Prometheus. Raise it if Prometheus still times out first. `0` uses the
  whole scrape timeout, and a negative value is a command-line error.

Once the exporter starts writing an answer, the client has 30 seconds to
read it, on every endpoint. An answer can be megabytes in size (a
passed-through exposition, the static targets, the per-request self-metrics, a
[debug report](DEBUGGING.md#debug-probes)). A client that asked for one and stopped
reading would otherwise hold the request, and the answer in memory, for as
long as it kept the connection open. After 30 seconds its connection is
closed, which is logged at `debug` level only. The time that a probe takes
to produce its answer does not count; that is the probe's budget, described
above.

Static targets are unaffected: their scrapes are bounded by their own
`interval` (see [Static targets](STATIC-TARGETS.md#scraping)).

## Watching the configuration

The exporter reads its configuration once at startup, and again on request
(see [Reloading on demand](#reloading-on-demand)). With `--config.watch-interval`, it
also re-reads the configuration file and, when one is configured, the static
target file whenever either changes on disk:

```sh
prometheus-universal-exporter \
  --config.file=config.yaml \
  --config.watch-interval=60s
```

`--config.watch-interval` is `0` by default: no polling loop runs, and a
changed file takes effect on a restart or a requested reload. A negative
interval, or one over `24h`, is a command-line error (exit 2), at startup and
with [`--dry-run`](DEBUGGING.md#dry-run) alike.

Changes are detected by modification time, size and permissions, not by
filesystem events. Any time other than the one last read is a change,
including an older one, as `cp -p`, `rsync -t` or a `mv` of a prepared file
leave it. So is a `chmod`, which may have made a file readable or
unreadable. The files are stamped before they are read, so an edit made
during the read is picked up by the next tick. Polling is deliberate:
Kubernetes republishes a mounted ConfigMap by atomically swapping the
`..data` symlink, which replaces the inode that a file-level event watch is
attached to, so such a watch would stop firing after the first change.

A reload that is rejected because a file could not be read is tried again at
every tick until the file can be read. That covers the configuration file, a
collector file or the static target file being missing, being a directory,
or being unreadable because of its permissions or a directory's. The other
of the two files is retried with it when it was rejected only for
disagreeing with it. The retry happens although nothing in the stamps
changed, because a file can become readable through its owner, an ACL or
the permissions of a parent directory, none of which the file's stamp
shows.

- The rejection is logged and counted once, like any other. A retry that
  fails in the same way logs nothing and counts nothing.
- A retry that fails in a different way (the file is now readable but
  invalid) is a separate rejection, logged and counted once. After that, the
  file is again read only when it changes.
- A reload rejected for what a file contains is not tried again until a file
  changes.

The watch covers the [collector files](CONFIGURATION-FILES.md#collector-files) too: an edited
collector file, a new file that matches a pattern, or a removed file
triggers a reload.

### Descriptor files

The watch also covers the statement files of the sql collectors in force,
`request.statement_file` and those of the entries of `request.statements` (see
[A statement in a file](SQL.md#a-statement-in-a-file)). The statement is
read when the configuration loads, so an edited file causes a reload at the
next tick, and a statement the file no longer contains is rejected as the
load would reject it.

It also covers the descriptor files of the grpc collectors in force: a
collector's `request.protoset_file` and `request.proto_files`, and the files
that those `.proto` files import, through any number of files. The
configuration is checked against them when it loads: the collector's `rpc`
must be a method they define, and its `message`, like a static target's
`request.message`, must fit that method's request type. A grpc collector
also re-reads the files itself at its next call once they change (see
[Descriptors](GRPC.md#descriptors)). But nothing would check the
configuration against the new files: a descriptor set replaced by one
without the method would only be noticed through failing probes, with the
last reload still reported as successful. So when one of these files
changes, appears or disappears, the next tick reloads, as it does for the
configuration file, and the configuration is read and checked again against
the files as they are now. There is no flag to turn this on or off; it is
part of `--config.watch-interval`.

When everything still fits, the reload is logged like any other, as
`configuration reloaded` with `"trigger":"watch"`, and counted as a
successful reload. The collectors are defined as before, so nothing is
dropped or restarted: their counters, their cached results, what the
[failure log](LOGGING.md#repeated-failures) remembers about them, and the
schedule of their static targets are kept. A result cached before the change
was produced with the old descriptors and is served until its
[`cache.ttl`](#response-caching) runs out.

When something no longer fits (the service no longer has the method, the
request type no longer has a field that the `message` sets, a `.proto` file
does not compile, an import is gone), the reload is rejected at that tick,
with the reason:

```json
{"level":"ERROR","msg":"configuration reload rejected","trigger":"watch","file":"/etc/exporter/config.yaml","error":"collector \"queue_stats\": the service acme.queue.v1.QueueService in protoset_file /etc/exporter/protos/queue.pb has no method GetStats; it has GetQueue, Watch","retried_when":"the configuration or a file it names changes"}
```

`http_exporter_config_last_reload_successful{file="config"}` then reads `0`
until a reload succeeds, so you can alert on a descriptor that broke a
collector from the tick that found it; see
[Configuration reloads](SELF-METRICS.md#configuration-reloads). The
configuration in force stays in force, but the old descriptors do not: the
collector reads the changed files at its next call whatever happened to the
reload. The calls that no longer fit them therefore fail, for the same
reason the reload was rejected, until the files are fixed. The rejected
reload is logged once and not tried again until a file changes again. The
tick after the files are fixed reloads, and is logged as a reload.

The [static target file](STATIC-TARGETS.md#reloading) is read and checked
again with the configuration when a target in force sets a `request.message`
for a collector that reads descriptor files, because the message is checked
against the same files. The watch does not determine which descriptor file
changed, so such a target file is also read for a file of a collector that
none of its targets uses, and is then found unchanged. A message that the
new files refuse is reported for the target file, on its own line and in its
own series:

```json
{"level":"ERROR","msg":"static target reload rejected","trigger":"watch","file":"/etc/exporter/targets.yaml","error":"target \"orders\": request.message does not fit acme.queue.v1.GetStatsRequest: (line 1:30): unknown field \"include_shards\"","retried_when":"the static target file, a file its check opens or the configuration changes"}
```

The configuration is then rejected with it, with an error that names the
same target, because the two take effect only as a pair that agrees. Both
stay as they were, and both are read again when the file changes once more.

- A target file without such a target is not read for a descriptor file.
  Neither is one whose own last reload was rejected: that one is read again
  for what its line names as `retried_when`.
- Where that line names the configuration (for example because the target
  file names a collector the configuration does not have), it means the
  configuration file, its collector files and, while the configuration is
  rejected too, the files for which the configuration is retried.
- A change to a descriptor file of the configuration in force reloads the
  configuration, which is what rejected the target file, and leaves the
  target file as it is. The descriptor files that the target file's own
  check opened are named separately, as `a file its check opens`, and do
  cause it to be read again.

**Which files are watched.** The set follows the configuration in force: a
reload that removes a grpc collector, or points it at other files, changes
the set from that reload on.

- An imported file is watched where `proto_import_paths` resolved it. The
  place in an earlier import path where it was looked for and not found is
  watched too, because a file that appears there is the one compiled from
  then on.
- A file of the same name in a later import path is never read and not
  watched. Neither are the locations of the well-known files
  (`google/protobuf/*.proto`), which are built in.

**What counts as a change.** A file has changed when its modification time,
its size or its permissions have changed, when it appeared or disappeared,
or when its path leads to another file. The last happens through a symbolic
link, which is how Kubernetes swaps in a new version of a mounted ConfigMap,
or because another file was renamed over it, which the file's device and
inode reveal even when the new file has the time, size and permissions of
the old one.

The reload checks the configuration against the descriptors as the
collectors read them, and a collector's call looks at its files in the same
way as the watch:

- A link pointed at a file with exactly the time and size of the old one,
  or a file renamed over by one with the same time, size and permissions,
  causes a reload, and the next call compiles the new file.
- A file whose permissions alone changed causes a reload too, and the next
  call reads it again. A file made unreadable by a `chmod` then fails the
  reload and that call with `permission denied`. That is also true of an
  unreadable file in an earlier import path: the file of that name in the
  next import path is not read instead, as it is when the file is missing
  there.
- The exporter running as root reads a file whatever its permissions, so
  there a `chmod` only makes the next call compile the files once more,
  successfully.

The device and inode are what the filesystem reports. On a filesystem that
gives an unchanged file a different inode number (a FUSE filesystem mounted
without `use_ino`, once the kernel has dropped the file from its cache, or
after the files are mounted again), the file counts as changed. The next
tick reloads, and the next call compiles the files again, once each time the
number changes. Nothing reads the files to decide otherwise, because that
would cost every call a read. On a filesystem that changed the number at
every look, every tick would reload and every call would compile.

**Cost.** The cost is one look at each of these files per tick. A tick that
finds them unchanged reads no file, compiles nothing and logs nothing.
However many of them changed since the last tick, there is one reload.

- Starting the exporter reloads nothing. The files are stamped when the
  configuration is first read, before it is checked against them, so a file
  edited while the exporter was starting is noticed by the first tick.
- A reload stamps them in the same way, before it validates what it read,
  however `request.type` and `descriptors` are written (`GRPC` is `grpc`).
  The `.proto` files are compiled at that point to learn what they import,
  and the validation uses that same compilation, so a startup and a reload
  compile no file twice unless it fails to compile.
- Without `--config.watch-interval` none of this happens: no descriptor file is
  stamped, and a startup or a reload reads them only to check the
  configuration.

### Rejected reloads

A rejected reload is not tried again until something changes, and is logged
once. More than the configuration can change, though. Loading it opens the
files that it names, and a reload that runs at the moment one of them is
being replaced is rejected because of that file alone: a certificate missing
while a Secret is rotated, or the new certificate in place before its key.
While a configuration is rejected, the watch therefore also covers the files
that it names and the load opens, as well as those of the configuration in
force:

- `otlp.tls.ca_file`, `cert_file` and `key_file`, when `otlp` is enabled;
- `web.basic_auth.username_file` and `password_file`, when it is enabled;
- a sql collector's `request.statement_file`, and those of its
  `request.statements`;
- a grpc collector's `request.protoset_file` and `request.proto_files`, and
  the files that those `.proto` files import, through any number of files.
  The configuration does not name the imported files, but the compile reads
  them. Each is watched where `proto_import_paths` resolved it. A missing
  one is watched in every place it was looked for, so a reload rejected for
  a missing import is tried again when the file appears. The place in an
  earlier import path where a file was looked for before it was found counts
  too, because a file that appears there is the one compiled from then on. A
  file of the same name in a later import path is never read and not
  watched. Neither are the well-known files (`google/protobuf/*.proto`),
  which are built in.

The next tick reloads when one of these files appears, disappears or
changes. A change is a different modification time, size or permissions, or
a path that leads to another file. The last happens through a symbolic link,
which is how Kubernetes swaps in a new version of a Secret, or because
another file was renamed over it, which its device and inode reveal.

- There is one reload however many of the files changed, and a reload that
  then succeeds is logged like any other.
- A tick that finds the files unchanged does nothing and logs nothing: it
  reads no file and compiles none.
- The descriptor files are watched as they were before the rejected reload
  read them. One that was fixed while that reload was still running (after
  it was read, before the reload was rejected) is therefore not treated as
  read: the next tick reloads.
- Once the configuration is in force, the watch covers only the
  [descriptor files](#descriptor-files) and no longer the certificates and
  credential files. Nothing in the configuration is checked against those,
  and the export and the exporter's own authentication each read their files
  again when they change.
- A collector's own credential and TLS files are read at each request, not
  when the configuration loads, and never reject a reload.

The [static target file](STATIC-TARGETS.md#reloading) is retried in the same
way. Checking it opens the `request.protoset_file` and `request.proto_files`
of the grpc collectors whose targets set a `request.message`, and the files
that those `.proto` files import, because the message is checked against
them. A reload of the target file at the moment such a file is being
replaced is therefore rejected because of that file alone.

- While the target file is rejected, the watch covers those files too: the
  imported ones as for the configuration, and each as it was before the
  check read it.
- The tick after one of them changes reads the target file again, although
  it is unchanged, and the configuration with it, because they are the
  configuration's [descriptor files](#descriptor-files). A tick that finds
  them unchanged does nothing and logs nothing.
- Once the target file is in force, they stay watched as the configuration's
  descriptor files are: a change to one reads both files again.
- A target file rejected for its own content (it is not YAML, or a target
  has no collector) opens no other file, and is read again when it changes.
- A target's own credential files (`request.bearer_token_file`,
  those of `request.basic_auth`) are read at each scrape and never reject a
  reload.

The watch does not relax any reload rule. These are all still rejected: an
invalid configuration, one that would disable OTLP while a loaded static
target sets `export_via_otlp`, a collector name defined twice, and a
pre-script that stops producing `data`. The last valid configuration stays
active, and the reason is logged with the rejected file's path as `file`
(`configuration reload rejected` or `static target reload rejected`).
`http_exporter_config_last_reload_successful` then reads `0` until a reload
succeeds, so you can alert on a change that did not take effect; see
[Configuration reloads](SELF-METRICS.md#configuration-reloads).

With the watch on, the line of a rejected reload also says, as
`retried_when`, what causes the watch to read that file again. It names only
what applies:

- The file itself: `the configuration changes`, which includes its collector
  files, or `the static target file changes`.
- With it, a file watched while the file is rejected, as above: `the
  configuration or a file it names changes`, or `the configuration, a file
  it names or a file one of those imports changes` when a `.proto` file it
  names imports others.
- The other of the two files, when this one was rejected only because it
  disagrees with the other as in force (for example, a target that names a
  collector the configuration does not have), so that a change to either may
  resolve it: `the static target file, a file its check opens or the
  configuration changes`.
- A file rejected because a file it reads could not be read adds that it is
  tried at every tick: `the configuration changes, and at every tick while a
  file it reads cannot be read`.

Without `--config.watch-interval` nothing is read again until a reload is requested,
and the line has no `retried_when`.

## Reloading on demand

A tool that has just written the configuration can reload the exporter
immediately instead of waiting for the watch, and learn whether the new
configuration was accepted:

```sh
kill -HUP "$(pidof prometheus-universal-exporter)"   # always available

curl -X POST http://exporter:8080/-/reload            # with --web.enable-lifecycle
```

Both reload the configuration with its collector files, and the static
target file, whether or not they changed, under the same rules as the watch.
`POST` (or `PUT`) `/-/reload` answers:

| Status | Meaning |
| --- | --- |
| `200` | Every file was accepted and is in force. |
| `500` | A file was rejected; the body says why, and the previous configuration stays in force. |
| `403` | The exporter was started without `--web.enable-lifecycle`. |
| `405` | Any method other than `POST` or `PUT`. |

The endpoint is off unless `--web.enable-lifecycle` is passed, as in
Prometheus. When `web.basic_auth` is configured, it needs the same
credentials as the other endpoints.

`SIGHUP` needs no flag and is safe to send at any time. One that arrives
while the exporter is still starting (reading its configuration and checking
its Python scripts) does not end the process: it waits, and the exporter
reloads once as soon as it has started.

In both cases the reload is logged with its trigger (`"trigger":"http"`,
`"sighup"` or `"watch"`) and counted in the
[reload self-metrics](SELF-METRICS.md#configuration-reloads). Reloads from
different triggers never interleave: one runs at a time.

### What a reload changed

Each file that a reload puts in force is logged with what it changed, under
`changes`. The `configuration reloaded` line names the collectors added,
removed and changed. The `static targets reloaded` line does the same for
the static targets. Both then name the other keys of their file that changed,
as `settings changed: otlp, web.ui` or
`static target settings changed: interval`. Each list is sorted, and a reload
without changes says `no changes`:

```json
{"level":"INFO","msg":"configuration reloaded","trigger":"sighup","collectors":12,"collector_files":3,"changes":"collectors added: queue_depth; collectors removed: legacy_status; collectors changed: weather"}
{"level":"INFO","msg":"static targets reloaded","trigger":"sighup","targets":40,"changes":"no changes"}
```

- A collector is changed when anything in its definition differs, in the
  configuration file or in a collector file, including a key that it takes
  from its file's [defaults](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file). The
  same condition drops its cached results (see
  [Response caching](#response-caching)).
- A static target is changed when anything in its entry differs, including
  the file's defaults that it takes.
- The settings of the configuration file are `denied_targets`, `otlp`,
  `rate_limits`, `secret_stores`, `web.basic_auth`, `web.self_metrics` and
  `web.ui`; those of the static target file
  are `concurrency` and `interval`.
- Each list names ten entries and counts the rest (`collectors added: a01,
  …, a10 and 30 more`), so a reload that replaces a whole file writes a line
  of bounded length.
- The line is the same whatever triggered the reload: the watch, `SIGHUP`,
  `/-/reload` or a bundle from the [target allocator](ALLOCATOR.md).
- A rejected reload puts nothing in force and changes nothing.

The landing page at `/` shows when the last reload put something in force,
and what it changed as a table that combines the changes of both files. It
has a row for each list, with what changed (collectors, static targets or the
settings of either file), how (added, removed or changed), how many, and the names: the first 10 and a
count of the rest. A reload that changed nothing says so in a sentence.
Before the first reload, the page says that the exporter has not been
reloaded since it started. The time of the last successful reload is
`http_exporter_config_last_reload_success_timestamp_seconds`
([Configuration reloads](SELF-METRICS.md#configuration-reloads)).

Whatever the trigger, the exporter's state follows the new configuration:

- A removed collector's [self-metrics](SELF-METRICS.md#collector-metrics)
  stop, together with those of its
  [Python workers](SELF-METRICS.md#python-workers), and what was kept about
  it is dropped.
- A changed collector's cached results are dropped, and its
  [static targets](STATIC-TARGETS.md#reloading) are scraped again within ten
  seconds.
- The configuration and the static target file take effect together, in one
  step: nothing ever runs with the new version of one and the old version of
  the other.

**Probes in flight.** A probe or a static target scrape that had read its
collector before the reload continues with the collector it read, and is
answered. When the reload removed that collector or changed its definition,
what such a late probe or scrape would leave under the collector's name is
discarded:

- Its result is not cached. A collector brought back under the name is
  therefore not answered with it within `cache.ttl` or
  `cache.stale_if_error`, and the result does not count toward the
  `limits.max_cache_entries` of the collector now under the name.
- Its failure or success does not count as a failure or a
  [recovery](LOGGING.md#repeated-failures) of that collector. The failure is
  logged at debug level only, marked `"superseded":true`.

A collector that the reload left unchanged caches and logs as before,
whichever configuration its probe had read.

This applies from the moment of the reload. Whether `/-/reload`, `SIGHUP` or
the watch made it, the reload itself drops the cached results of the
collectors it removed or changed and forgets their remembered failures
before it returns, so `/-/reload` answers when that is done.

- A failure that ends in the instant before the reload belongs to the time
  before it: it is logged as such and forgotten with the rest.
- A changed collector's remembered failures are forgotten like a removed
  one's. The first failure of the new definition is therefore logged in full
  as a first failure, and a static target that failed under the old
  definition and succeeds under the new one is not logged as recovered.
- A static target that the reload removed from the static target file, or
  changed there, is treated like one whose collector changed, although the
  collector is unchanged. Its remembered failures are forgotten. The failure
  of a scrape that had read it before the reload is logged at debug level
  only, marked `"superseded":true`. The success of such a scrape is not a
  recovery of the target now under the name.

**Publishing.** A static target's scrape that had read its target before a
reload removed or changed the target, or its collector, publishes nothing on
the
[static targets endpoint](STATIC-TARGETS.md#the-static-targets-endpoint) or
over OTLP, even when a target is back under the name unchanged.

- The endpoint keeps what it has of the target now under the name until that
  target's own first scrape replaces it. That scrape is made within ten
  seconds of the reload, or as soon as the earlier scrape has ended.
- This also applies when reloads in quick succession changed the target, or
  its collector, and changed it back, or removed it and brought it back.
- A target that the reload left unchanged, with its collector, is published
  as before.

**Shared probes.** Identical probes in flight
[share one trip](#identical-probes-share-one-request) only within one stay
of their collector. Suppose reloads changed a collector and changed it back,
or removed it and brought it back, while an earlier probe was at the target.
A new probe of that collector then makes its own trip, and its result is
cached and its failure logged like those of any probe of a collector in
force.

## Readiness

`/health` answers `200` for as long as the process runs. `/ready` answers
`200` when the exporter should be sent probes and `503` when it should not,
with one `not ready:` line per reason:

- With `otlp.unready_after_failures` set: that many consecutive OTLP exports
  to the current endpoint failed, including retries (see
  [Delivery](OTLP.md#delivery)). The exporter is ready again once an export
  succeeds. The setting is off by default, because an exporter whose exports
  fail still answers probes, and is at most 1000. It counts only the exports
  of metrics: failing exports of the exporter's own log
  ([`otlp.logs`](OTLP.md#the-exporters-own-log)) and of traces
  ([`otlp.traces`](OTLP.md#traces-of-slow-requests)) never make the exporter
  unready.
- The exporter received `SIGTERM` or `SIGINT` and is waiting for
  `--web.shutdown-delay` to pass before it stops; see
  [Shutting down](#shutting-down). It never becomes ready again.
- In [allocator mode](CONFIGURATION-FILES.md#configuration-from-the-target-allocator), no bundle
  from the allocator is in force yet: `not ready: no configuration yet:
  waiting for the allocator`. The exporter is ready once the first one is.

Neither endpoint needs credentials, so the reasons never include an error's
text. The log and the [self-metrics](SELF-METRICS.md) have the details.

A rejected reload, of the configuration or of the static target file, leaves
the exporter ready: it keeps answering probes from the configuration in
force. Every replica rejects the same ConfigMap edit, so making them unready
would leave the Service with no endpoints and fail every probe that the
exporter could still answer. The rejection is reported in other ways:

- `http_exporter_config_last_reload_successful` reads `0` until a reload of
  the file is accepted. Alert on this (see
  [Configuration reloads](SELF-METRICS.md#configuration-reloads)).
- The reload logs an `ERROR` line with the reason.
- `/-/reload` answers `500`.

In Kubernetes, a pod that is not ready is removed from its Service, and
Prometheus stops probing through it. `otlp.unready_after_failures` therefore
removes a pod from its Service while its OTLP endpoint fails, which also
stops Prometheus from probing through it. Set it only where OTLP delivery is
the pod's job.

### Health checks

The image has no `curl` or `wget`, so the exporter checks itself.
`--healthcheck` sends one `GET /ready` to the exporter that listens at
`--web.listen-address`. It exits `0` when the answer is `200` and `1`
otherwise, and logs one JSON line to stderr with the reason: the status and
the reasons from `/ready`, or the error of a failed connection.
`--healthcheck=health` requests `/health` instead, for a liveness check,
which stays `200` while the exporter is not ready.

```sh
prometheus-universal-exporter --healthcheck --web.listen-address=:8080
prometheus-universal-exporter --healthcheck=health --web.listen-address=:8080
```

- A listen address with no host, or with a wildcard (`0.0.0.0`, `[::]` or
  `[::ffff:0.0.0.0]`), is requested on `127.0.0.1`. The exporter's `[::]`
  listener answers IPv4 too, and listens on IPv4 only on a host without
  IPv6, where `[::1]` could not be reached.
- A name or a specific address is used as it is, including an IPv6 zone
  (`[fe80::1%eth0]:8080`), and a named port such as `:http` by its number.
- The check gives up after 5 seconds. It starts no server, reads no file and
  loads no configuration, so it takes a few milliseconds.
- The other flags are checked as at a start, so the container's own
  arguments can be given with it, but only the listen address is used.
- It sends no credentials, because `/health` and `/ready` never ask for
  them, even with `web.basic_auth` on, and it ignores `HTTP_PROXY`.

The image's `HEALTHCHECK` runs `--healthcheck` at `:8080`, the address its
`CMD` gives, so `docker ps` shows the container `healthy` while the exporter
is ready. A container started with another `--web.listen-address` needs a
health command of its own, such as `docker run --health-cmd
'/bin/prometheus-universal-exporter --healthcheck --web.listen-address=:9115'`,
and one running the [target allocator](ALLOCATOR.md#running-it) from the image
needs the allocator's own, which has the same flag: `docker run --health-cmd
'/bin/pue-allocator --healthcheck --web.listen-address=:9116'`, or
`--no-healthcheck`. Kubernetes ignores `HEALTHCHECK`; the Helm chart's
probes GET the endpoints, or run the check with
[`healthProbes.mode: exec`](../charts/prometheus-universal-exporter/README.md#probes).

## Shutting down

On `SIGTERM` or `SIGINT` the exporter first waits for `--web.shutdown-delay`
(0 by default). During the delay it still answers probes, but `/ready`
answers `503` (`not ready: the exporter is shutting down`), so a load
balancer or a Kubernetes Service takes it out of rotation before it stops
listening. Kubernetes takes a few seconds to remove a terminating pod from
its Service. Without the delay, probes that arrive in that gap are refused,
and Prometheus records failed scrapes on every rollout. The Helm chart sets
the delay to 5 seconds, or longer when Prometheus finds the pods through the
[allocator](ALLOCATOR.md). During the delay, static targets are still scraped
and the [OTLP export](OTLP.md#shutting-down) keeps running.

With the allocator, probes keep coming to a stopping exporter until Prometheus
has asked the allocator for the probe jobs' targets again, and the exporter's
[static targets move to the others](ALLOCATOR.md#members-and-allocation) while
it still scrapes them. Set the delay above Prometheus's `refresh_interval` of
those jobs by about 10 seconds, the time Prometheus takes to act on the answer.

After the delay, the exporter:

1. stops accepting connections;
2. cuts short the [static target](STATIC-TARGETS.md) scrapes in flight;
3. lets the probes in progress finish for up to `--web.shutdown-timeout`
   (15 seconds by default, long enough for a typical 10s scrape timeout),
   and any login that writes its
   [`keep_file`](AUTHENTICATION.md#keeping-the-token-across-restarts);
4. makes the [last OTLP export](OTLP.md#delivery) when OTLP is enabled. With
   [`otlp.traces`](OTLP.md#traces-of-slow-requests) it is followed by the
   last export of the waiting spans, and with
   [`otlp.logs`](OTLP.md#the-exporters-own-log) by the last export of its
   own log, within the same `otlp.timeout`, or for a second each where less
   of it is left: at most `otlp.timeout` and two seconds in all;
5. exits `0`.

The static target scrapes are not waited for. Their results are served only
by this exporter, which is stopping, so a target that does not answer would
only delay the shutdown. A scrape that is cut short publishes nothing and
logs nothing above `debug`. The target's last result stands, and the last
OTLP export goes without what that scrape would have queued.

Nothing else that the exporter runs on its own delays the shutdown. The
configuration watch stops when the shutdown begins. The
[allocator](ALLOCATOR.md) client, which keeps reporting that the replica is
shutting down, stops once the probes are done.

The log says what the shutdown waits for, and for how long at most:

```json
{"level":"INFO","msg":"shutting down: waiting for 2 probes in progress, at most 15s; a second signal exits at once","probes":2,"other_requests":0,"shutdown_timeout":"15s"}
{"level":"INFO","msg":"shutting down: still waiting for 1 probe in progress, 10s left","probes":1,"other_requests":0,"time_left":"10s"}
```

`other_requests` counts the requests in progress that are not probes, such
as a scrape of the self-metrics. The shutdown waits for those too.

- While it waits, the exporter logs every 5 seconds what it still waits for.
- With nothing in progress it logs `shutting down: no probes in progress;
  exiting`, or that it sends the last OTLP export, and does not wait.
- When the timeout runs out with probes still in progress, it logs an error
  that says it gave up on them and closed their connections. Prometheus
  records those as failed scrapes. The exporter still exits `0`: it stopped
  as requested, and a probe that was cut off is a failed scrape for
  Prometheus, not a failure of the exporter.

Keep the timeout at least as long as the longest scrape timeout of the
monitors that probe the exporter, so that a rollout does not cut probes off:

```sh
prometheus-universal-exporter --web.shutdown-delay=5s --web.shutdown-timeout=30s
```

In Kubernetes the pod must also be allowed to run that long. Its
`terminationGracePeriodSeconds`, 30 by default, must cover a preStop hook's
sleep, the delay, the timeout and the last OTLP export. The Helm chart's
`server.shutdownDelay` and `server.shutdownTimeout` set the flags, its
`preStop` sets the hook, and they raise the grace period to match.

A second `SIGTERM` or `SIGINT` during that time, including the delay, ends
the process immediately, without waiting for the probes or the export. This
covers the second Ctrl-C of an impatient operator and a supervisor that
signals twice.

- The exporter first logs one line, `second signal: exiting now, 1 probe in
  progress left unfinished`.
- The process is then ended by that signal, as an exporter that did not
  catch it would be: a shell reports `130` for `SIGINT` and `143` for
  `SIGTERM`, and Kubernetes reports the same exit codes.
- An exporter started with the signal ignored, as a script's background job
  is with `SIGINT`, exits with that same status instead, a second later.
- `SIGTERM` and `SIGINT` behave the same throughout.
- A `SIGHUP` during that time [reloads](#reloading-on-demand) as at any
  other time and does not end the process.
