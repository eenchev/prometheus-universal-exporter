# Exporter Specification — Caching

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 42.13 Collector response caching

Each collector MUST support a `cache` mapping with two Go durations, and
`revalidate` (§ 42.13.2):

```yaml
collectors:
  - name: expensive_api
    request:
      type: http
    cache:
      ttl: 60s
      stale_if_error: 5m
    limits:
      max_cache_entries: 1000
```

When `ttl` is greater than zero and a probe repeats a request the exporter has
already served within that interval, the exporter MUST return the stored
result and MUST NOT contact the target again. Omitting `cache`, or both of its
keys, or setting them to `0s` MUST disable caching for that collector, which is
the default. A negative value, an unknown key, and a `cache` that is not a
mapping MUST be rejected during configuration validation; a single duration
such as `cache: 60s` MUST be refused with a message showing the mapping form.

The cache MUST be in-memory and process-local. It MUST NOT be written to disk
and MUST NOT be shared between exporter replicas. Cached entries are lost on
restart, which is expected and MUST NOT be treated as an error.

An entry MUST be served only for a request that matches the stored request
exactly. The cache key MUST be a fingerprint covering at least:

- the collector name and the full effective collector definition;
- the `target` value;
- every `/probe` parameter the collector's request type accepts (its
  declared overrides), including `method`, `path`, `timeout`, `body`,
  `insecure_skip_verify` and every `param_<name>`, with all values; and
- every header forwarded to the target, including a forwarded `Authorization`
  value and those given as `header_<name>` parameters.

The key MUST NOT cover a parameter that changes nothing sent: one no request
type accepts, which the probe ignores (`debug` among them), or a
`header_<name>` parameter for a header the collector does not forward. Probes
differing only in such parameters are the same request, and MUST share a
cache entry and a trip (§ 42.13a); otherwise a caller could fill the cache
with copies of one result, evicting the entries `stale_if_error` falls back
on, by adding parameters of its own. A collector whose definition cannot be
fingerprinted has no key: its probes MUST be neither cached nor shared.

The key MUST cover a probe's parameters as the probe reads them, not as the
caller wrote them: the method upper-cased and trimmed, a duration as a
duration, a boolean as a boolean, a number as a number, and a `param_<name>`
left empty as one not given. `method=get` and `method=GET`, `timeout=5s` and
`timeout=5000ms` MUST be one key, one cache entry and one shared trip; a
parameter given more than once is refused before a key is made (§ 3.2). A
static target's scrape and the probe making the same request MUST still share
an entry. A static target whose own parameters use a clock placeholder, such
as `{{date}}`, MUST NOT share a key with a probe that sends the placeholder's
text: the exporter fills in the first and sends the second as it is.

The presence and the absence of a parameter, a header, or a credential MUST
produce different keys. Every list the key is built from — a parameter's
values, a header's values, and a static target's own sections (`targets`,
`metadata`, `retry_codes`, `retry_statuses`) — MUST be written with its length, so a value that
reads like the next item cannot move a boundary and make two different
requests share a key. A probe that supplies no credential, no forwarded
header, or no TLS override therefore MUST NOT be able to read an entry stored
by a probe that supplied one, and two probes presenting different credentials
MUST NOT share an entry. This is a confidentiality requirement: a cached result
may only ever be returned to a probe that would send the target the very same
request.

A stored entry MUST be the cache's own copy of the result, taken when it is
stored. Hits MAY share that copy rather than copy it again, provided nothing
changes a stored entry and a reader that adds series to what it read, as the
freshness series do, never writes into the entry's storage.

Because the collector definition is part of the key, a configuration reload
MUST retire every entry cached under the previous definition. A loaded
configuration is never changed in place — a reload publishes a new one — so
the definition's fingerprint SHOULD be worked out once per collector and
configuration and remembered, rather than on every probe: encoding a large
collector costs far more than the rest of the key. A collector that is not
one of the current configuration's own MUST be fingerprinted afresh. Credentials read
from files at request time are covered only through their configured paths, so
a rotated credential file takes effect for a cached request once the entry
expires; deployments that rotate credentials faster than the cache interval
SHOULD shorten `cache` accordingly.

Only a fully successful probe MAY be cached. Requests that fail at the HTTP,
decode, transform, or validation stage MUST NOT be stored.

A probe's budget comes from its caller's `X-Prometheus-Scrape-Timeout-Seconds`
(§ 3) and is no part of the key. A successful result that holds only what came
before that budget ended — a stream, a WebSocket or an MQTT read window it
ended early, NTP samples not taken, a kubelet not waited for — is cut short,
and MUST be stored apart from the whole result of the same request, with the
budget it had. It MUST answer, fresh or stale, only a probe whose budget is no
longer than that. It MUST NOT replace a whole result, and a whole result MUST
replace it. A caller asking for little time could otherwise have every other
probe answered with less than the target has.

### 42.13.1 Serving stale results when the target fails

`stale_if_error` MUST keep each stored result for that long after its `ttl`
runs out. A result past its `ttl` is stale: it MUST NOT answer a probe that the
target could answer, only one whose trip fails, as RFC 5861's
`stale-if-error` does for HTTP caches. A trip fails when the probe would
otherwise be answered with an error: the target cannot be reached or times
out, answers a status outside 2xx, its response cannot be decoded, transformed
or validated, a metric rule with `error_mode: fail` has no value, or the
collector is at `max_concurrent_probes`. Such a probe MUST be answered `200`
with the stored result of the identical request (the same cache key), if one
is within `stale_if_error`, instead of the error. The failure MUST still be
logged and counted in the self-metrics as it would have been, and the answer
MUST NOT count in `http_exporter_scrape_success_total`. An error policy that
carries on (`log`, `ignore`) is not a failure. `ttl` MAY be `0s` with
`stale_if_error` set: every probe then goes to the target, and the last good
result is kept only to stand in for a failure. A collector whose definition
changes MUST NOT serve a result stored under the previous one.

A trip that failed because the target refused its credential — HTTP `401` or
`403`, or gRPC `UNAUTHENTICATED` or `PERMISSION_DENIED`, whichever request
type made the request, and the answer to `request.login`'s own request or to a
WebSocket handshake included — MUST NOT be answered
with a stale result, by a probe or a static target's scrape: the credential
may have been revoked, and the stored result was given to another. Nor MUST
a trip `failure_backoff` (§ 42.13c) keeps from a target whose last failed
trip was such a refusal, until a trip to it fails otherwise or succeeds.
Nor MUST a
trip the collector's `allowed_targets` or `denied_targets` refused (§ 26.1),
answered `403`, whether before the request or on a redirect: the target may
not be reached, and no earlier result stands in for it. A debug probe or
debug scrape (§ 42.17) MUST report either as having no stale result. The entry
MUST stay stored, to stand in for a later failure of another kind.

So that a stale answer never passes for a fresh one, while `stale_if_error` is
set every answer of the collector MUST carry two gauges of the exporter's own,
without labels, after the collector's metrics:

```text
http_exporter_result_stale        1 for a stale result standing in for a failed trip, else 0
http_exporter_result_age_seconds  seconds since the answered result was fetched from the target
```

The age MUST be 0 for a result just fetched and the stored entry's age for a
cached answer, fresh or stale. On the static targets endpoint (§ 42.14), which
serves a target's last result until its next scrape, the age MUST be worked
out at every read of the endpoint, from when the result's data came from the
target, so it says how old the data is when it is read. A result in which a rule produced either name
MUST fail validation, since the names would clash; without `stale_if_error`
the names are free and the gauges are not added. They MUST NOT count against
`limits.max_metrics`. Samples of a stale answer carry no timestamps of their
own, so Prometheus stores them at the time of the scrape.

Each stale answer MUST be counted in
`http_exporter_cache_stale_served_total{collector}` and logged at warn level
with the result's age, sparingly like repeated failures (§ 25), with a line
when the collector answers with a fresh result again. Identical probes sharing
a trip (§ 42.13a) MUST share the stale answer. A static target (§ 42.14)
whose scrape fails MUST export the stale result, with its target labels and
the two gauges, under its OTLP resource, while `http_exporter_target_up` stays
`0`, since the target was not scraped; a probe answered stale and exported
over OTLP exports the answer as served. `http_exporter_cache_entries` MUST
count stale entries, and `limits.max_cache_entries` MUST evict by the end of
the stale window.

Stored metric sets MUST be copied when written and when read, so a cached entry
can never be mutated by the probe that produced it or by a later reader, and
concurrent probes MUST be safe.

The cache MUST also be bounded in bytes over all collectors, since whoever may
call `/probe` names the targets: the series, their text and the kept responses
(§ 42.13.2) together MUST NOT take more than a quarter of the memory limit,
the smaller of the container's (as `--runtime.memory-limit-ratio` reads it)
and the Go runtime's, or 512 MiB without one. When a store would exceed it,
the collector whose entries take the most MUST give up its entries in the
order below, until the cache fits, so that probes of one collector cannot push
out another's smaller share. A result larger than the bound MUST be stored
without its response, and not at all when it is still larger; the probe MUST
be answered with it all the same. The log MUST warn of unexpired results
dropped so, naming the collector and the bound, at most once an hour. Stored
text MUST be a copy, so that a label's value does not keep in memory the
response it was read from.

The cache MUST be bounded per collector by `limits.max_cache_entries`. When the
limit is exceeded, the exporter MUST drop expired entries first and then the
entries closest to expiry — by the end of the stale window, not of `ttl` —
the smaller key first among entries expiring at the same instant. Every store
keeps the bound under the cache's lock, so it MUST NOT look at or sort every
entry of the collector: the work of a store MUST grow no faster than the
logarithm of the collector's entries, times the entries it removes.

The exporter MUST expose per-collector cache self-metrics:

```text
http_exporter_cache_hits_total
http_exporter_cache_misses_total
http_exporter_cache_entries
http_exporter_cache_stale_served_total
```

A probe answered from the cache, including one that finds it filled while it
waits to start its trip, MUST count as a hit; a probe whose trip goes to the
target MUST count as a miss; a probe answered by sharing another's trip MUST
count as neither, and as coalesced. A probe or a static target scrape that
finds no cache entry and is then turned away by a concurrency limit (§ 42.13b),
and a static target scrape the shutdown cuts short while it waits for a slot,
MUST NOT count as a miss; one turned away MUST count only as rejected, as
§ 42.13b says.

A probe and a static target scrape MUST be counted in
`http_exporter_scrapes_total` when they end, at once with
`http_exporter_scrape_success_total`, so that one in progress does not read as
a failure in the difference of the two. A scrape the shutdown cuts short MUST
count in neither.

A cache hit MUST count as a successful scrape in `http_exporter_scrapes_total`
and `http_exporter_scrape_success_total`, and the cached metrics MUST still be queued
for OTLP export. Target-request self-metrics such as
`http_exporter_scrape_http_status_code` and
`http_exporter_scrape_response_bytes` describe the last real target request and
MUST NOT be altered by a cache hit.

### 42.13.2 Revalidating expired responses

An `http` or `graphite` collector that caches MUST keep, with each stored
result, the response it was made from — status, headers and body as the
target sent them, before the decode converted the body or rewrote a header —
when that response carried an `ETag` or a `Last-Modified` header, its status
was 2xx other than `206`, the request
was sent with `GET`, `HEAD` or no method of its own, the collector has no
`request.pagination`, and `cache.revalidate` is not `false`. `revalidate` is
a boolean key of the `cache` mapping and MUST default to `true`. A paginated
collector's response is pages merged into one, which no page's validator
speaks for, and MUST be neither kept nor revalidated. Another method MUST NOT
be made conditional: a matching `If-None-Match` on it asks for `412
Precondition Failed` (RFC 9110 § 13.1.2); a `graphite` request sent as a form
with `POST`, because its expressions are too long for a URL, is such a
request. A response with another status, which `accept_status` may accept, MUST
NOT be kept: a server compares validators only where it would answer 2xx (RFC
9110 § 13.2.1), so a 304 speaks for the resource and never for its error page,
and a target that recovered could go on looking failed.

When an entry with a kept response is no longer fresh, the next trip of its
cache key MUST send `If-None-Match` with the kept `ETag` value exactly as
received, a weak one included, and `If-Modified-Since` with the kept
`Last-Modified` value exactly as received, each when the response had it.
Every attempt of the request MUST carry them: a retry, and the request sent
again after a `401` made `request.login` log in again (§ 42.6a). A request
that `request.headers` or a forwarded header already makes conditional MUST
be sent as configured and its answer MUST NOT be taken for a revalidation.

The validators MUST be sent only to the URL the kept response came from, which
after a redirect is the last one: a request to another URL, whether the first
of the trip or one a redirect leads to, MUST be sent without them. A 304 from
a URL that was sent none is a 304 to a request that was not conditional.

A `304 Not Modified` answer to the conditional request MUST be answered with
the kept response: its status and body, and its headers with every field the
304 sent replacing that field's values, as RFC 9111 § 4.3.4 says, except
`Content-Length`, `Content-Encoding`, `Transfer-Encoding`, `Content-Type`,
`Content-Range`, the hop-by-hop fields and those the 304's `Connection`
names, which MUST be kept as stored. The trip MUST then decode, transform and
validate that response as one just downloaded, the rules reading the kept
status (`$status`, `response.status_code`) and the updated headers, and on
success MUST store the new result with the updated response, fresh for
`ttl`. The 304 MUST NOT be checked against `accept_status`, and MUST NOT be
treated as a failed status. The exporter MUST NOT cache the rendered answer
in place of transforming again: only the download is saved. Any other answer
MUST be handled as an unconditional trip's: an accepted one replaces the
entry, a failing one fails the trip. A 304 to a request that was not made
conditional on a kept response MUST fail the trip in the `http_status` stage
with an error that says the request was not conditional on a cached
response, unless the collector accepts `304`.

An entry with a kept response MUST NOT be removed when its `ttl` and
`stale_if_error` have run out: it MUST answer no probe, and MUST stay for the
next trip to revalidate for one hour more, unless a new result replaces it, a
reload drops the collector's entries, or `limits.max_cache_entries` needs its
place, or the cache's bound in bytes does (§ 42.13.1). Over the
limit, expired entries MUST still go first, an expired entry kept for
revalidation among them. `http_exporter_cache_entries` MUST count it. An
entry without a kept response MUST expire as § 42.13 and § 42.13.1 say.

Revalidation and `stale_if_error` MUST compose in this order: a fresh entry
answers without a trip; past `ttl` the trip is conditional when the entry
kept a response; a 304 or an accepted new response answers fresh; a trip that
fails, the conditional request included, MUST be answered with the stale
result while it is within `stale_if_error` (§ 42.13.1), and with the failure
past it.

Each trip that revalidated MUST be counted in
`http_exporter_cache_revalidations_total{collector,result}`, a counter with a
series from zero for each `result` of every `http` and `graphite` collector:
`not_modified` for a 304 the kept response answered, `modified` for a new
response the collector accepted. It has no per-request series, and is exported over OTLP with the other self-metrics. After a 304,
`http_exporter_scrape_http_status_code` MUST be `304` and
`http_exporter_scrape_response_bytes` `0`, which describe what the target
sent. A debug probe's report (§ 42.17) MUST show the conditional headers
among the request's headers, and the request's outcome MUST say `304 Not
Modified` and that the cached body was reused, with its size and status.

## 42.13a Sharing identical probes in flight

A probe that arrives while an identical probe is already in flight MUST NOT
send its own request to the target. It MUST wait for the one in flight and
answer with an exact copy of its result: status, headers and body, a failure
included. Several Prometheus replicas probing the same target at the same
moment would otherwise each reach it, multiplying the load on a slow or
rate-limited endpoint.

- Identical MUST mean the response cache key (§ 42.13): the collector
  definition, the target, every probe parameter that makes the request and
  every forwarded header, credentials included. Probes that could get
  different answers MUST NOT share; probes differing only in parameters the
  key leaves out MUST. A probe without a key MUST NOT share. Nor MUST probes
  of different stays of a collector that reloads removed and brought back, or
  changed and changed back, while a trip was in flight (§ 24.1a).
- The shared request has the budget of the probe that started it. When it ran
  out of that budget, by failing or with a result cut short (§ 42.13), a
  waiting probe with a longer one MUST NOT be answered with it: it MUST go to
  the target again within what is left of its own budget, sharing that request
  with the others that do.
- It MUST work with the response cache off. With it on, the cache is checked
  first, and the shared request fills it once. The probe that starts a shared
  request MUST check the cache again before going to the target, since one that
  just finished may have filled it; an answer found so is a cache hit, queued
  for OTLP once, as a hit found before the shared request is.
- The shared request's own work MUST be counted and logged once: its HTTP
  status, response bytes, decode, transform, validation and error counters, its
  log lines, its cache entry and its OTLP export. Every probe MUST still count
  in `http_exporter_scrapes_total` and, by the shared outcome,
  `http_exporter_scrape_success_total`, with its own duration. Each probe answered by
  another's request MUST increment `http_exporter_probes_coalesced_total` for
  its collector. The shared request's counts belong to none of the probes
  sharing it: per request (§ 22.1) they MUST be counted when it ends, whichever
  probe started it and whether or not that probe is still waiting.
- The shared request MUST run detached from the probe that started it, so that
  probe's client going away MUST NOT fail the others. It MUST be cancelled when
  every probe waiting on it has gone, and a probe arriving after that MUST start
  a new request rather than join the cancelled one.
- A panic in the shared work MUST answer the waiting probes with `500` and
  the fixed text of a probe that panicked (§ 6.1a) rather than stop the
  exporter.
- It MUST be on by default, and a collector MUST be able to turn it off with
  `coalesce: false`, for a target that must see every probe as a request.
- Static targets (§ 42.14) are scraped once per interval by the exporter
  itself and are not affected.

## 42.13b Limiting concurrent probes

A collector MAY set `max_concurrent_probes`, the number of trips to its
targets — the request or file read, with decoding and transforms — it makes at
once. Unset or `0` MUST mean 32; a negative value MUST be rejected at load.
Coalescing (§ 42.13a) bounds identical probes only, so without this probes of
many targets of one backend would reach it with no bound.

- A probe that would exceed the limit MUST be answered `503 Service
  Unavailable` at once, naming the collector and the limit, without contacting
  the target, and MUST be counted in `http_exporter_probes_rejected_total`. It
  MUST NOT be queued: Prometheus has a scrape timeout, and an immediate reason
  is better than none.
- A probe answered from the cache, or by sharing a request in flight, makes no
  trip and MUST NOT take a slot.
- A static target MUST share its collector's limit, and MUST wait for a slot
  within its scrape budget instead of failing at once; if none frees in time it
  MUST fail in the `concurrency` stage and be counted as rejected. Of a
  collector that sets no limit, static targets MUST be let take a slot while
  fewer than the larger of 32 and the document's concurrency (§ 42.14) are
  taken; its probes MUST keep to 32.
- A slot MUST be freed when the trip ends, and `http_exporter_probes_in_flight`
  MUST report the trips in progress per collector.
- `--probe.max-concurrent` MUST bound the trips of every collector together,
  on top of each collector's limit, since each trip holds a response and its
  series in memory. A probe over it MUST be answered `503` naming the flag and
  counted in `http_exporter_probes_rejected_exporter_limit_total`, apart from
  `http_exporter_probes_rejected_total`, which counts the collector's own
  limit; a static target MUST wait for a slot as for its collector's. `0`,
  the default, MUST leave only the per-collector limits, since what is right
  depends on a memory limit the exporter may not have; the Helm chart, which
  has one, sets a finite default in
  `server.probeMaxConcurrent`; a negative value
  MUST be a command-line error, also with `--dry-run`. With `0` and
  `web.basic_auth` not enabled, startup MUST log a warning saying that
  `/probe` is bounded only per collector and naming both.
  `http_exporter_trips_in_flight` MUST report the trips of every collector
  together, and `http_exporter_trips_max_concurrent` the limit.
- The memory the answers of all trips in progress take MUST be counted
  together, by estimate: the bytes of each answer read, of each page and
  fan-out item too, what is decoded of it, and each HTTP request under way. It
  MUST be bounded by half of the container's memory limit or the Go
  runtime's, whichever is smaller, or 1 GiB without either, with no setting.
  A trip that needs more MUST wait within its deadline, the oldest trip
  first, and MUST NOT wait for trips that themselves wait: one that needs
  more than the bound alone MUST still be answered. A trip that finds no room
  in time MUST fail in its fetch stage, saying so, and MUST NOT count as a
  failure of its target to `failure_backoff` (§ 42.13c). All that a trip took
  MUST be given back when it ends, however it ends.
- Static target scrapes waiting for a slot MUST wait in line, and a slot
  that frees MUST be handed to the first waiter it can serve under both its
  collector's limit and the exporter's, not broadcast to every waiter.

## 42.13c Backing off from failing targets

A collector MAY set `failure_backoff`, with `after`, `initial`, `max` and
`min_budget`, to stop contacting a target that keeps failing. A target that does not answer
holds a trip slot (§ 42.13b) until its timeout on every scrape, so without
it a few dead endpoints can keep the slots full.

- `after` MUST default to 3 and be at least 1, `initial` MUST default to
  `30s` and be a positive duration, and `max` MUST default to `10m`, or
  `initial` when that is longer, and MUST NOT be shorter than `initial`;
  `min_budget` MUST default to `1s` and be a positive duration; anything
  else MUST be refused at load, naming the collector and the key.
  Without `failure_backoff` every probe and scrape MUST contact the target,
  and so MUST it with `failure_backoff.enabled: false`, which MUST turn off
  the backoff a file's `defaults` give the collector (§ 5.0b) and MUST make
  the collector the same, compared on a reload and in its fingerprint
  (§ 42.13), as one without the block; its other keys MUST still be checked.
  `enabled` MUST default to true.
- A trip MUST count as failed for backoff when its fetch failed — the
  connection, a timeout, TLS, a status the collector does not accept, or the
  request type's own fetch error — whatever `error_handling.on_fetch_error`
  made of it. A decode, transform or validation failure MUST count as a
  success: the target answered. A trip the target policy refused (§ 26.1),
  one a trip limit turned away before it started (§ 42.13b) and one
  cancelled because every probe waiting for it went away or the exporter
  shut down MUST change nothing. Any success MUST forget the target.
- A trip whose fetch failed because the trip ran out of its budget — its
  context's deadline came, or the fetch error is that deadline's — MUST
  count as failed only when that budget was at least `min_budget`; below it
  the trip MUST change nothing, neither counting as a failure nor forgetting
  the failures before it. A probe's budget comes from its caller's
  `X-Prometheus-Scrape-Timeout-Seconds` (§ 3), which is no part of the key a target is told apart
  by, so a caller asking for less time than the target needs MUST NOT be
  able to back the target off for every probe and scrape sharing its state.
  A static target's scrape has its interval for a budget, and the floor MUST
  apply to it the same way. A failure that is not the deadline's — a
  refused connection, TLS, a status the collector does not accept, the
  target's own error, or the expiry of a timeout of the request's own such
  as the `timeout` parameter — MUST count whatever the budget.
- After `after` consecutive failed trips, the target's probes and static
  target scrapes MUST NOT contact it for `initial`. Each MUST fail at once in
  the fetch stage with an error naming the target, the consecutive failures
  and the time of the next try, RFC 3339 in UTC (`<target> is backing off
  after 3 consecutive failed scrapes; next try after
  2026-10-23T09:14:05Z`), and everything that applies to a failed fetch MUST
  apply to it: `error_handling.on_fetch_error`, `cache.stale_if_error`
  (§ 42.13.1), the failure log (§ 25.1), which MUST take its repeats for one
  failure, and a static target's `http_exporter_target_up` 0. It MUST take no
  trip slot, and MUST NOT change `http_exporter_scrape_http_status_code`,
  `http_exporter_scrape_response_bytes`, the scrape-time histogram or the
  last-scrape timestamp, which describe trips to the target.
- When the wait has passed, the next trip MUST go to the target, and only
  that one while it is in progress: a probe identical to it MUST share it as
  any probe shares a trip in flight (§ 42.13a), and any other trip of the
  target MUST fail at once as during the wait. Its failure MUST double the
  wait, up to `max`; its success MUST forget the target. A trip let through
  that ends without an outcome — turned away, cancelled, or panicking — MUST
  let the next trip go to the target.
- A target MUST be told apart as the response cache tells probes apart
  (§ 42.13): probes differing in a `param_<name>` or another parameter of
  the key MUST back off apart, and a static target and the identical probe
  MUST share one state.
- The targets remembered MUST be bounded per collector, at 10,000, the one
  that failed longest ago forgotten first, since probe targets come from the
  query string. A target MUST be forgotten when a trip to it succeeds, and a
  reload that removes or changes the collector MUST forget all of its
  targets (§ 24.1a); a trip of the collector as it was before such a reload
  MUST NOT record its outcome afterwards.
- A debug probe, debug scrape or run of the Collectors page MUST NOT ask or
  change the state, and MUST say in its report when the target is backing
  off (§ 42.17).
- `http_exporter_backoff_skipped_total` MUST count the trips that failed
  without contacting their target, and `http_exporter_targets_backing_off`
  the targets within their wait or with the trip after it in progress
  (§ 22).
