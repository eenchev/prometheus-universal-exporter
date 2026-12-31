# Exporter Specification — Static Targets

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 42.14 Static targets

The exporter MAY be started with an optional static target document:

```text
--static-targets.file=/etc/prometheus-universal-exporter/static-targets.yaml
```

The document lists fully specified requests that the exporter scrapes itself,
each on its own interval, and serves together on the static targets endpoint
for Prometheus to scrape:

```yaml
interval: 1m
targets:
  - name: legacy_eu
    collector: legacy_text
    target: http://legacy.eu.example:8080
    interval: 30s
    request:
      method: GET
      path: /status
      body: ""
      timeout: 5s
      insecure_skip_verify: false
      retry:
        attempts: 2
        backoff: 2s
      headers:
        X-Tenant: team-a
      bearer_token_file: /var/run/prometheus-universal-exporter/target-auth/token
    labels:
      region: eu
    export_via_otlp: true
    otlp:
      service_name: legacy-app
      resource_attributes:
        deployment.environment: production
```

`interval` MUST be required, and so MUST `targets` that is not empty, or
`discovered_targets`, or both; a document without them MUST be refused. A
`discovered_targets` entry (§ 42.14d), of every kind of source, MUST be
read as the allocator reads it, its keys, its checks at load and the
names, targets and labels of the targets it makes the allocator's; `weight`
or `weight_label` on an entry MUST be refused, naming the allocator. A
source of `gcp_projects`, `gcp_shards`, `kafka_shards`, `bacnet_who_is`,
`opcua_find_servers` or `solarman_scan` MUST be refused, by the exporter and the allocator alike,
by a build without `gcpmonitoring`, `kafka`, `bacnet`, `opcua` or `solarmanv5`, the
type whose targets it finds, saying how to build with it. An entry whose
sources are all `gcp_projects` MUST be checked at load with
`projects/sample-project`, one whose sources are `gcp_shards` and
`gcp_projects`, a `gcp_shards` first, or `kafka_shards` alone, with the first source's first shard, and one whose sources are all `solarman_scan`
with `solarmanv5://192.0.2.1:8899/1`, in place of `192.0.2.1:9100`. The
exporter MUST ask each source when the file that has it is put in force
and then every refresh interval, each ask within its timeout. An
answer that differs from the source's last MUST put the file's targets in
force again with those the entries make of every source's last answer, as
a reload of the file does, under the lock every reload takes, without
counting a reload or changing the last reload's summary. A failure MUST keep
the source's last answer, and be logged once while the text it is
recognised by (`model.SameFailureText`, without the port it asked from)
stays the same;
a source that has not answered MUST give no targets; a reload that keeps an
entry's name and a source's settings MUST keep what the source found, and
put its targets in force with the file; one that changes a source's
settings but keeps its entry, kind and name MUST start the new source, and
an observer whose kind and name it keeps, with what the old one found and
its counts, its targets in force with the file, and ask it at once. A
discovered target that the checks
refuse, or whose name another target has, MUST be left out, and logged once
while the reason stays the same. Each source MUST be reported by `entry`
and `source` in `http_exporter_discovery_targets`,
`http_exporter_discovery_refreshes_total{result}` and
`http_exporter_discovery_last_success_timestamp_seconds`.
`--print-schema=static-targets` MUST
print the document's JSON Schema, and the committed
`configs/static-targets.schema.json` MUST be that output (§ 24.3). Every
target MUST name a configured collector; an unknown collector MUST be rejected
at startup and at reload. A target MAY set `params`, the values of its
collector's placeholders (§ 42.10a). The keys a target's `request` block may
set are those its collector's request type accepts (§ 5.1); any other key MUST
be rejected at startup naming the target, the key, the collector and the type.
What its `target` may be is also the type's: an `http` target MUST be an
absolute URL, and a `localfile` target MAY be left out and MUST otherwise lie
under the collector's `root`. A target does not declare a type of its own: it
inherits its collector's.

The target document MUST be reloadable on the same terms as the exporter
configuration: an invalid document MUST be rejected with the previous document
left in force.

Within what its type accepts, a target MUST accept every per-scrape parameter
the `/probe` endpoint accepts — for `http`, `method`, `path`, `body`,
`timeout`, `insecure_skip_verify`, `retry.attempts`, and `retry.backoff` — with
the same semantics, overriding the collector's own request settings for that
target only. An `http`, `graphite` or `jmx` target MUST also accept static
request `headers`, and an `http`, `graphite`, `jmx` or `grpc` target its own target
credentials, as inline or file-backed basic authentication or a bearer
token; an `sshfile` or `sql` target MAY instead name its own user and key
or password files, a `redis` target its own `username` and `password_file`
and an `ldap` target its own `bind_dn` and `password_file`, as § 5.1 says
for each. A `redis`, `ldap`, `tcp`, `sql`, `grpc`, `http`, `graphite` or
`jmx` target MAY name its own `tls` block, which MUST replace the collector's whole
block for that target, no key of the collector's being taken for a key it
leaves out; written, even as `tls: {}`, it MUST ask for TLS, so a target MAY
ask for TLS its collector does not but MUST NOT leave out TLS its collector
asks for. For `http`, `graphite` and `jmx`, whose URL's scheme decides whether TLS
is spoken, `tls: {}` MUST verify with the system roots alone, a block on an
`http://` target MUST be taken as the collector's is, and the target's block
MUST be the one every request of the target's trips is made with: its
pages, every hop of a followed redirect, whose client certificate rule
(§ 42.15c, rule 5a) MUST apply with the target's certificate, and its
login, unless the login block has a `tls` of its own; beside it the
target's `insecure_skip_verify` MUST be refused at load. A target's own
account and `tls` block MUST be checked at load as the collector's are —
cert and key files both or neither, a `username` or `bind_dn` with its
`password_file`, a target address that asks for plaintext refused beside a
block of its own — MUST NOT hold a placeholder, and MUST NOT be settable by
any probe parameter. They MUST be part of every key that tells the target's
requests apart: its cache key, the key of the trip it shares with identical
requests, `failure_backoff`'s key, and the key of every connection kept for
it, a `sql` pool, a `grpc` connection, an `sshfile` connection or an `http`
connection pool (§ 42.15b), and, for `http`, `graphite` and `jmx`, the key of the
login token kept for it, so two targets that differ in them never share an
answer, a trip, a backoff, a connection or a token. Their files MUST be read when the scrape needs them, as the
collector's are, and by `--dry-run`, which MUST warn under the target's name
of one a scrape would fail on; a debug report MUST mask a target's password
as it masks the collector's. A request that carries an
`Authorization` of its own — a static target's credential, or one a probe
forwards — sends it instead of the collector's, and the collector's
credential files MUST NOT be read for it: a missing or empty one MUST fail
only the requests that would have sent it. Because the document is
operator configuration rather than caller input, these headers are applied
directly and MUST NOT be filtered through the collector's
`request.forward_headers` allowlist.

Each target MAY declare `labels`, which the exporter MUST add to every metric
that target produces. A label the collector already extracted MUST NOT be
overwritten, and a target's `le` MUST NOT be added to a histogram, nor its
`quantile` to a summary, whose buckets and quantiles carry that label. A
label written `""` MUST be the label left out, as a `transform.labels` value
written `""` is (§ 6): it MUST be added to no series of the target, its
health series included.
`static_target` MUST be refused as a target label, since the
endpoint sets it, and so MUST `job` and `instance`, which Prometheus sets when
it scrapes the endpoint and which, kept with `honor_labels`, a target's would
replace. A target's label longer than its collector's
`limits.max_label_name_length`, and a target whose collector's limit is
shorter than `static_target`, 13 bytes, which the endpoint adds past the
collector's validation, MUST be refused when the file is checked against the
configuration (§ 21).

Each target MUST be scraped on its own `interval`, independent of when
Prometheus scrapes the static targets endpoint and of the OTLP export
interval. A target's `interval` MUST default to the file's `interval`, MUST be
at least one second, and MUST NOT be shorter than the target's
`request.timeout`; the file's `interval` MUST be at least one second too.
Retries the least of whose waits — half of each wait's most, `backoff`
doubled at each retry up to `max_backoff`, of the target's `request.retry`
or else its collector's — reach the target's interval MUST be refused naming
the target, since the scrape ends with its interval and the last retries
could never be made.
A target new to the schedule — at startup, or added or changed in any way by
a reload: its address, request, params, labels or interval, or anything in
the definition of its collector — MUST be first
scraped within ten seconds, or within its interval if
that is shorter, so it does not stay absent from the endpoint, or served as
a definition no longer in force made it, for up to an
interval. So MUST a target that is defined as it was when the schedule last
looked, with its collector, where reloads followed since (§ 24.1a) changed
either and changed it back, or removed either and brought it back: a scrape
of it in flight read what a reload retired and publishes nothing, so the
target, in force anew, MUST have a first scrape of its own, made once that
scrape has ended, and only one. A target that did not change, of a collector
whose definition did
not change, MUST keep its place in the schedule through a reload. Its scrapes MUST then keep a fixed cadence, which SHOULD be offset
within its interval by a stable hash of its name so targets are spread over
it, starting at its first point no sooner than one whole interval after the
first scrape was due and sooner than two; with an interval of ten seconds or
less the first scrape is due at a point of the cadence, so the second scrape
MUST be due one interval after it. The interval MUST be counted from the
time the first scrape was due and not from the moment the scheduler came to
start it, which is always a little later: counted from that moment, the
point one interval on is never far enough, and every such target is scraped
a second time only two intervals after the first. Only for a first scrape
that was put off, because a scrape begun on the target's old definition
still ran, and for one the scheduler came to start more than a tenth of the
interval after it was due, as after the process was held up, MUST the
interval be counted from when the first scrape began: counted from a time
that far back the cadence would start while the first scrape may still run,
or in the past, and a second scrape be cut short, lost, or made at once.
The first scrape, which has its interval to end in, has then
ended when the cadence starts, so that the first turn of the cadence
waits for no scrape and has a whole interval, and a target whose scrapes take
most of their interval is not cut short after a start or a reload. A scrape
MUST be bounded by its interval, and two scrapes of one target MUST NOT run
at once. A turn that comes while the target's last scrape still runs — a
scrape that used its whole interval ends just after the next turn has come —
MUST NOT be given up: it MUST wait for that scrape, start as soon as it has
ended, without waiting for a further interval, and end by the turn after it
— a budget of the steady cadence, which the first scrape runs into by no
more than the scheduler started it late, a tenth of the interval at most —
so a target that never answers is scraped once per interval, each scrape
failing, and one that answers again is seen within one interval. A turn MUST
be skipped, and logged as `static target scrape skipped`, only when it is
lost: the scrape it waited for was still running when the turn after it
came, the newer turn then waiting in its place, or no scrape slot came free
(below). A failed scrape MUST NOT by itself log a skipped one. The first
scrape of a target a reload changed, due while a scrape begun on its old
definition runs, MUST likewise wait for that scrape, neither skipped nor
overlapping it, and be made when it ends. A scrape that
starts after skipped ones MUST end their run in the failure log. A scrape that runs out
of its interval MUST fail saying so: that the scrape ran out of its interval's
budget, not only that a deadline was exceeded. A result
of a target a reload removed while its scrape was in flight MUST NOT be
published or exported, nor that of a target a reload changed, or whose
collector it removed or changed, meanwhile (§ 24.1a). The exporter
MUST scrape at most the document's `concurrency` targets at once, and MUST
refuse a negative one; unset or 0 MUST mean twice the scrapes the targets'
intervals make due in a second, rounded up, and at least 8; a target due while all are busy
MUST wait for a slot within its interval and be skipped, logged, if none
frees. A reload that changes `concurrency` MUST apply to the scrapes that
start after it and to those waiting. The slots MUST be shared between the
collectors the document names: a collector MUST be able to take a slot
while it holds fewer than its share, `concurrency` divided by the number of
collectors, at least one; beyond its share it MUST take one only while one
stays free for every other collector holding none, half the slots at most; a slot freed MUST go to
the waiting target whose collector holds the fewest, the first to wait of
those. A
panic during a static target scrape MUST NOT end the process: it MUST be
logged with its stack and end that scrape as failed, with
`http_exporter_target_up` 0, leaving the other targets' scrapes unaffected.
Retries MUST follow the collector's `request.retry`, each key a target's
`request.retry` sets replacing the collector's and each it leaves out keeping
it; no probe parameter sets a retry. Static target scrapes MUST run through the same
fetch, decode, and transform path as `/probe`, including the collector's
cache, limits, and validation. A static target scrape and a `/probe` request
that would produce a byte-for-byte identical request MUST share cache entries,
which requires the cache key to be derived from the same request fingerprint.

Static targets MUST NOT be reachable through `/probe`, and MUST NOT appear on
the self-metrics path.

Each static target scrape MUST produce a health result with that target's
labels:

```text
http_exporter_target_up
http_exporter_target_scrape_duration_seconds
http_exporter_target_last_success_timestamp_seconds
```

A target of a request type whose scrape may succeed without all it was to
read MUST also produce `http_exporter_target_partial`, 1 for such a scrape
and else 0, a failed one's included; a target of any other type MUST NOT.
Without them a failing target is absent and cannot be distinguished from a
target that was never configured. A target that names no target, as one of a
`localfile` collector may, MUST have no `target` label on them rather than
one with an empty value (§ 18.1), and a label of the target's own named
`target` MUST NOT take its place. The last success timestamp MUST be the Unix
time of the target's last successful scrape, kept through later failures, and
0 until one succeeds, so how long a target has given nothing new can
be alerted on. A failed scrape MUST produce the health
result with `http_exporter_target_up` set to zero and MUST NOT produce
collector metrics for that target, except the last good result, marked stale,
under `cache.stale_if_error` (§ 42.13): the metrics an earlier scrape
produced MUST NOT go on being served as the target's after a scrape of it
failed. A turn that publishes nothing — one skipped, or a scrape a shutdown
cut short — MUST leave the result of the last scrape that ended as it was.
The documentation MUST say what the endpoint serves in each of the three
cases. Whether a failed stage fails the
scrape is the collector's `error_handling` to say, as on a probe (§ 19).

### 42.14a The static targets endpoint

The exporter MUST serve the latest result of every static target — its
metrics with its labels, or its stale result, and its health result — at
`--web.static-targets-path`, which MUST default to `/static-targets`:

- Every series MUST carry `static_target` with the target's name, so the same
  metric from two targets stays two series.
- Each family's series MUST be served together under one `HELP` and `TYPE`,
  as the text format requires. A family a target produces with a different
  type than an earlier target, in target name order, MUST be left out for that
  target and logged, sparingly like repeated failures (§ 25); the rest of both
  targets MUST be served. So MUST a family whose name is that of a series of
  an earlier target's histogram or summary — `x_bucket`, `x_sum` or `x_count`
  beside a histogram `x`, `x_sum` or `x_count` beside a summary `x` — and a
  histogram or summary one of whose series has the name of an earlier
  target's family, since the exposition would hold two families of one name;
  the log line MUST name the family it clashes with. A clash that a later
  read no longer finds MUST be
  logged as ended while its target is still served, and forgotten without a
  line when its target is gone, so a clash that comes back is logged anew.
- A target not yet scraped MUST be absent, and a target removed from the
  document MUST leave the endpoint with the reload. A scrape that read a
  target, or its collector, before a reload removed or changed it MUST
  publish nothing (§ 24.1a).
- Serving the endpoint MUST NOT contact a target: it reads what the targets'
  last scrapes left. A read MUST NOT change what is stored.
- Every read MUST serve the latest results, and each
  `http_exporter_result_age_seconds` as of the read. Results SHOULD be stored
  compactly, family names and labels that targets share only once, and the
  answer SHOULD be written as it is made, in pieces, so that neither a merged
  copy nor the whole answer is held in memory; a read whose client is gone
  SHOULD stop.
- An optional `targets` query parameter MUST narrow a read to the targets it
  names, given separated by commas, as the parameter repeated (as Prometheus
  renders a scrape config's `params`), or both; spaces around a name and empty
  names MUST be ignored. A name no target in force has MUST be answered `400`
  naming every such name, and so MUST a parameter that names no target,
  rather than an empty answer. A named target not yet scraped MUST be absent,
  as without the parameter. A narrowed read MUST serve exactly the lines of
  the named targets that a whole read would serve at that moment: the type
  clash rule above MUST be applied over every target, so which target keeps a
  clashing family, and what is logged about the clash, does not depend on
  the parameter.
- The endpoint MUST answer `GET` and `HEAD`, and `405` otherwise. It MUST be
  gzipped like `/probe` (§ 23) and protected by `web.basic_auth` like the
  self-metrics path (§ 42.5).
- The path MUST be one fixed path of plain segments, and MUST NOT be the
  self-metrics path or another endpoint's; otherwise the exporter MUST exit
  with status 2 before `--dry-run` or startup, as for the self-metrics path
  (§ 42).

The endpoint MUST be served, empty, without a static target document.

The exporter MUST serve a status page at the static targets path followed by
`/status`, `/static-targets/status` by default, for people who cannot ask
Prometheus: a section of the static targets and the recent probes, a tab for
each, then one of the OTLP export. Of the static targets:

- It MUST have one row per static target in force, for up to 1,000 of them,
  the failing ones first as below; with more it MUST say so and offer a
  search over all of them, `?filter=<text>`, which keeps the targets the
  filter box would, and the JSON form MUST have every target. A row has its
  name, its
  collector, its target as its health series show it (with any credential
  withheld, as in the logs), its labels, its interval and whether it sets
  `export_via_otlp`; and, once it has been scraped, when its last scrape
  began, how long ago, how long it took, and its result: `success`,
  `partial` (a scrape that succeeded without all its request type was to
  read), with what was not read, `failed`, `stale result served` (a failed scrape answered with the stale
  result under `cache.stale_if_error`) or `skipped by backoff` (a scrape
  `failure_backoff` kept from the target); and whether the response cache
  answered it. A target not yet scraped MUST be shown as `not yet scraped`.
  A scraped target's name MUST link to the endpoint narrowed to it,
  `?targets=<name>`, relative to the page, so the link holds under a prefix
  a proxy serves the exporter at, and one not yet scraped, of which the
  endpoint has nothing, MUST have no link; under `web.ui.debug: full`, and
  under no other level, a scraped target's row MUST link its debug scrape,
  `?debug=<name>`, beside its name. The links MUST follow
  `--web.static-targets-path`.
  A target whose collector or address a reload changed MUST be shown as not
  yet scraped until its own scrape.
- With JavaScript, the table MUST sort by a column whose heading is
  clicked, the other way at a second click, Interval, Last scrape, Recent
  (by the strip's scrapes that were no success) and Failures by their
  values and the rest as text with the numbers in it by value and case
  ignored, ties in the page's order; each heading MUST be a button with
  `aria-sort`. A filter box MUST keep the rows whose name, collector,
  target, labels or result hold its text, in any case, and say how many of
  the rows match, or that none does. The order and the filter MUST be kept
  through a refresh, the box keeping focus and caret. Without JavaScript
  the headings MUST be plain and the filter not shown. The allocator's
  probe jobs table MUST sort and filter with the same script.
- Each row MUST show a strip of the target's last 10 scrapes, oldest first,
  marked ✓ for `success`, ! for `partial`, ✗ for `failed`, ~ for `stale result served` and …
  for `skipped by backoff`, each with its start and result as its tooltip;
  the JSON MUST give them as `recent`, each with `at`, `duration_seconds`
  and `result`, `[]` for a target not yet scraped.
- Each row MUST show the consecutive failed scrapes, the error of the last
  failed scrape, kept through later successes, with when that scrape began,
  and, while `failure_backoff` keeps scrapes from the target, until when, or
  that the try after the wait is in progress, with the failures the backoff
  counts. A scrape skipped by backoff MUST be shown as its own result,
  `skipped by backoff`; it MUST NOT count as a consecutive failed scrape, and
  MUST leave the error of the last failed scrape, and when it began, as they
  were. The error MUST be the text the
  log has, except that below `web.ui.debug: full` it MUST be shown as a
  probe's caller is answered it (§ 19.4), without the values of the answer
  it quotes and what it holds for the operator alone (as an `sshexec`
  command's stderr), the page being read by whoever may call `/probe`, with every URL's credentials withheld, masked again for what
  reads as a credential, a URL's userinfo (`scheme://user:password@`)
  anywhere in it among that, and cut to the bound of a failure's text
  (§ 25); nothing else of a target's answer MAY be shown. A scrape that
  panicked MUST be shown with a fixed error saying so; the panic's text MUST
  NOT be shown, only logged.
- An error kept through a later success MUST NOT be shown as a failing
  one's: while the target's last scrape succeeded, the page MUST show it
  muted, under a label saying it is an earlier failure recovered since, with
  when its scrape began and how long ago, in the page's age format, and the
  long text's preview and whole text as any other's; an error of a target
  whose last scrape did not succeed MUST be shown as before. The JSON MUST
  say which with `last_error_recovered` beside `last_error`, `true` for the
  first and `false` otherwise, and leave it out with `last_error`. The same rule MUST hold for the recent
  probes' error, recovered while the latest probe succeeded (`success` or
  `cached`), and for the OTLP, log and trace exports' last error, recovered
  while the last export got through, each with its own
  `last_error_recovered`.
- A summary line MUST give the number of targets, of those failing, and of
  those not yet scraped; the failing targets MUST come first, each part in
  name order.
- A target that a `discovered_targets` entry or a discovery rule made MUST
  name it, linked to its section, and the JSON MUST give it as
  `discovered_by` (`kind` `entry` or `rule`, and `name`); a written target
  MUST have none. With `discovered_targets` entries or observers, a section
  MUST list each source, the entries' by entry and name and then the
  observers by name: what it feeds (an entry's targets, with how many are
  in force, or an observer's endpoints, with the rules that read them,
  `read_by`), what it asks (`what`; a `dns_sd` one's names and record type
  too), its refresh interval,
  what its last answer found or that it has not answered, when it last
  answered and when it is asked next, its asks answered and failed, and its
  last error while it has not answered since; and then what the targets in
  force left out, a reason a line, at most 20, the JSON giving them all as
  `discovery_left_out` and the sources as `discovery_sources`, each with
  the allocator's source fields (`name`, `kind`, `owner`, `type`, `result`,
  `error`, `found`, `last_success`, `refresh_interval_seconds`, `read_by`).
  A failing source MUST also be named at the top of the page. With rules, a
  form MUST ask for a rule and an endpoint's key and explain the match in
  place under it (`?rule=&endpoint=`, JSON with `&format=json`), keeping
  what was chosen and typed through a refresh. What a reload
  refuses MUST NOT show there. What reads as a credential MUST be masked.
- Every value MUST be HTML-escaped, and the page MUST be served as the
  other pages are (no caching, the pages' Content-Security-Policy).
- `?format=json` MUST serve the same rows and summary as JSON, and
  `?format=fragment` the page's content section alone, rendered by the
  page's template, with no controls or script, with the page's headers
  (`Content-Type: text/html; charset=utf-8`, `Cache-Control: no-store`, the
  pages' Content-Security-Policy and `X-Frame-Options: DENY`), behind the
  same Basic Auth and refusal of requests from other sites; another
  `format` MUST be answered `400`.
- The page MUST have a Refresh button, which without JavaScript MUST be a
  link reloading the page, and an auto-refresh selector offering `Off`,
  `5s`, `10s`, `30s`, `1m`, `5m`, `15m`, `30m` and `1h`. Its inline script
  MUST refresh by fetching the page's URL with `?format=fragment`,
  same-origin with credentials, and putting the answer in place of the
  content section; it MUST NOT start a refresh while one is waiting for its
  answer, MUST NOT refresh while the tab is hidden, MUST say the time the
  data shown is of once (beside the controls, hiding the content's own
  as-of line, which a page without JavaScript shows), and when a refresh
  fails MUST say so and keep the data shown.
- A value of free text past 160 characters or three lines — an error of a
  static target, of a probe, of the OTLP export or of the log export, a
  target, a static target's labels, a probe's parameters — MUST be shown as
  its start, ending in `…`, in a `<details>` whose summary is a control
  named by that start followed by `(show the whole <what it is>)`, for
  screen readers alone, and whose body is the whole text,
  so that without JavaScript the whole text is on the page; a shorter value
  MUST be shown whole, with no control. Both MUST be escaped as every value
  is. With JavaScript the control MUST open the whole text in a modal
  `<dialog>` outside the content a refresh swaps, by a listener on the
  content element, so that controls a refresh brings open it too; the text
  MUST be put in the dialog with `textContent`, never parsed as HTML; the
  dialog MUST close on its Close button, on Esc and on a click on its
  backdrop, MUST give focus back to the control that opened it, and MUST say
  the time its text is of. It MUST have no heading, its label naming the
  kind of text it holds (`The whole error`) for a screen reader. No refresh MUST swap the content while the
  dialog is open, one whose answer comes while it is open included: that
  answer MUST be held and swapped in when the dialog closes, after focus is
  given back, the control in its opener's place then taking focus; closing
  it MUST resume the refresh, at once if one fell due. `?format=fragment` MUST have the `<details>` and no dialog, and the
  JSON MUST be as it is, every value whole.
- Controls on one line MUST line up: the Refresh button, the auto-refresh
  selector and its label MUST be centred on one line at one height; on the
  Collectors page *Probe* and *Run* MUST have the height of the timeout box beside it and
  stand on its line, under the box's label, and on the Collectors
  page the fields of a row MUST stand on one line when one label wraps.
- The interval MUST be `?refresh=` when that is `off` or a duration in whole
  seconds from 30s to 24h, `30s` when it is a positive duration under 30s,
  and otherwise `web.ui.status_refresh`; another `?refresh=` MUST be
  ignored. The selector MUST offer nothing under 30s. An interval none of the selector's MUST be
  listed in it in its place by length. Choosing an interval MUST put it in
  the URL as `?refresh=`. With an interval, the page MUST reload itself on
  it without JavaScript (a `<meta http-equiv="refresh">` in `<noscript>`),
  and the selector MUST put the interval chosen in the URL through a form.
- `web.ui.status_refresh` MUST take `off` or a duration in whole seconds from
  30s to 24h, by default `off`; any other value, `0s` and the empty value
  among them, MUST be an error of the configuration.
- In allocator mode the page MUST say that it shows the targets the
  allocator gave this replica, and the probes this replica answered. It
  MUST name the member the replica is, linked to the allocator's view of
  it, `--allocator.url` followed by `/?member=<name>`; say the generation of
  the bundle in force, the one the probes are answered from, or that none
  is; say since when it is in force once the client has heard that the
  reload that put it in force returned, the start for the bundle the
  exporter started with, and say nothing of a time while the client's
  latest bundle is another; and say when the allocator was last heard from.
  The JSON MUST have them as `allocator`, with `member`, `member_view`,
  `generation`, `in_force_since` and `last_sync`, and the request types the
  allocator instances last said the build lacks as `missing_request_types`,
  the exporter's version as `version`, and the version the instances
  require of it as `required_version`, a value missing left out, and MUST NOT have `allocator` outside allocator mode.
- Each row's collector MUST link the collector on the collectors page,
  `?collector=<name>`, relative to the page.
- The page MUST be served with or without static targets in force; without
  them its static targets section MUST say that none are configured, and the
  JSON MUST have an empty `static_targets` array.
- It MUST answer `GET` and `HEAD`, and `405` otherwise with `Allow: GET,
  HEAD`, and MUST be protected by `web.basic_auth` like every endpoint but
  `/health` and `/ready`.
- What it keeps of a target MUST be one record replaced by each scrape, and
  MUST be forgotten with the target: when a reload, or a bundle from the
  allocator, puts in force static targets without it, whether or not the
  static targets endpoint is read, together with the target's stored result
  and last success. A target brought back under its name MUST be shown as
  not yet scraped, with no failures and no error, until its own scrape; a
  scrape of the removed target that ends after the removal MUST record
  nothing.
- A self-metrics path equal to the status page's path MUST make the exporter
  exit with status 2, as a self-metrics path equal to the static targets
  path does.

Of the recent probes:

- Every `/probe` the exporter answers MUST be recorded under its collector,
  its target as the logs show it (with any credential withheld) and its probe
  parameters that change the request, each value with what reads as a
  credential masked, a URL's userinfo in it among that, withheld whole when
  its parameter's name reads as a credential, and cut; forwarded headers
  MUST NOT be shown. A probe answered
  from the response cache MUST be recorded as `cached`, and one answered by
  another probe's trip (§ 42.13a) MUST be recorded and marked shared. A
  debug probe MUST NOT be recorded, nor a probe answered `400`, nor one whose
  caller went away before it was answered.
- Each probe MUST be recorded with when it began, how long it took, its
  result — `success`, `partial`, `cached`, `failed`, `refused by policy` (`403`),
  `rejected by limit` (`503`), `stale result served` or `backing off` — the
  HTTP status the exporter answered, the series it gave and its error, shown
  and cut as a static target's error is; a probe that panicked MUST be shown
  with the fixed error it was answered, the one a static target's scrape that
  panicked is shown with.
- Under `web.ui.debug: full`, and under no other level, a row whose target
  and parameters are shown as they were sent, none withheld, masked or cut,
  MUST link the probe sent again with `debug=true`: `probe?` relative to the
  page, with the collector, the target and the parameters; any other row
  MUST have no such link.
- The last 10 probes of each collector and target MUST be kept, and no more
  than 500 collectors and targets: a new one MUST make the one probed least
  recently forgotten. A target MUST be cut to 512 bytes and the parameters to
  512 bytes in all.
- Recording a probe MUST NOT redact or sort its parameters again, or make
  its probe key's query again, when a probe with the same cache key
  (§ 42.13) was recorded before: the key it is recorded under MUST be
  remembered by the cache key, for no more than 1,024 cache keys, so that a
  probe like one before it, a cache hit included, is recorded without an
  allocation. What is shown MUST be what the parameters make, the redaction
  and the cuts included.
- The page MUST have a row per collector and target with its latest probe's
  details, the results of its kept probes as a strip, oldest first, and the
  error of the latest failed probe kept with when it began; the rows failing
  their latest probe (any result but `success` and `cached`) MUST come first,
  each part in order of collector, target and parameters, under a summary
  line with the number of rows and of those failing. Every value MUST be
  HTML-escaped.
- `?format=json` MUST give `probe_keys`, `failing_probe_keys` and `probes`,
  an array with an object per row and, in it, the row's probes, oldest first.
- A reload MUST forget the recent probes of every collector it removes or
  changes, with the rest of the state kept per collector, and a probe of the
  old definition that ends after the reload MUST record nothing.

Of the OTLP export:

- With OTLP export off (`otlp.enabled` false, or no endpoint) the section
  MUST say so in one line, and the JSON's `otlp` MUST be `{"enabled":
  false}` alone.
- With it on, the section MUST show the endpoint with the URL's userinfo
  withheld and the values of query parameters named like credentials masked,
  as a target is shown, and MUST NOT show `otlp.headers`; the protocol, `http/json`;
  `otlp.interval`; and what the exports carry: the probes' results, the
  number of static targets with `export_via_otlp`, and the self-metrics.
- It MUST show, read only and folded at first, the settings the export is
  made with, each as the value in force with a default marked as one, and in
  the JSON as `settings`: the timeout, the batch bounds, the compression, the
  retry jitter, the service name, the scope, `metric_names`,
  `exponential_histograms`, `probe_attributes`, and, while the signal is on,
  `otlp.logs.level` and `otlp.traces.propagate`. Of `otlp.headers` it MUST
  give the number alone, of `otlp.resource_attributes` the names alone, and
  of `otlp.tls` only whether the certificate is verified and whether a client
  certificate is presented.
- It MUST show the last export to the endpoint: when it began, how long ago,
  how long it took, its result — `success`, `failed`, or `partial success`
  when the endpoint took it and rejected data points in its
  `partialSuccess`, with how many — the requests of it sent, the data points
  they carried and its retries; when the last export that got through
  ended, or that none has, which the page MAY leave out while the last
  export got through; and the failed exports in a row. With
  `otlp.unready_after_failures` set it MUST show the readiness `/ready`
  answers (§ 23), from the same reasons, not from the failed exports alone:
  `ready`, or `unready` with the reasons `/ready` gives, in the JSON as
  `unready_reasons`, so that it says unready while the exporter shuts down;
  and, when the failed exports are among the reasons, when the failed export
  that made it so ended — the Nth of the current run of
  failures under `otlp.unready_after_failures` N, whenever N was set: a
  reload that lowers N to the run's length or under MUST show the end of the
  new Nth failure at once, and one that raises it over the run's length
  `ready`. It MUST keep for that the end of each failure of the run up to
  the most N may be, 1000, and no more, whatever the run's length.
- It MUST show the error of the last failed export, one of which the
  endpoint refused a request included, with when that export began, kept
  through later successes, shown as a static target's error is: every URL's
  credentials withheld, masked again for what reads as a credential, and cut
  to the bound of a failure's text (§ 25). The error MUST NOT show the
  endpoint's userinfo or a credential in its query, and neither MUST the
  warning that logs it.
- It MUST show the data points waiting for the next export and
  `otlp.max_pending_points`; and, since the start, the data points sent,
  those dropped, in all and by why (refused, rejected in a `partialSuccess`, over
  `otlp.max_pending_points`, of the last export at shutdown), the retries,
  and the exports that succeeded and failed. These MUST be the counters
  `http_exporter_otlp_points_sent_total`,
  `http_exporter_otlp_points_dropped_total`,
  `http_exporter_otlp_export_retries_total` and
  `http_exporter_otlp_exports_total` are read from, and MUST equal them.
- What the page keeps of its own MUST be one record of the endpoint in
  force: the last export, the last failure's error and the ends of the
  current run's failures up to 1000, bounded whatever the exports. A reload that changes `otlp.endpoint` MUST show the new endpoint
  at once, without the old endpoint's last export, last success, failures
  or error, until the new endpoint's own export; the numbers since the start
  MUST go on.
- While the last export failed, a line at the top of the page MUST say OTLP
  export is failing, with the failed exports in a row and whether the
  exporter is unready.
- In allocator mode the section MUST say the exports are this replica's.
- With `otlp.exporter_instance` on, the section MUST show its attribute and
  the value in force (§ 42.1), and the JSON MUST have them as the `otlp`
  object's `exporter_instance`, `{"attribute": ..., "value": ...}`, left out
  while the block is off.
- With `otlp.logs` on, the section MUST show the log export (§ 42.1b): its
  endpoint with its credentials withheld as `otlp.endpoint`'s are, its level
  and interval, when the last log export began with its result and the
  records it carried, the last that got through, the failed log exports in
  a row, the last failure's error with when that export began, shown as an
  export's error is, the records waiting and `otlp.logs.max_pending_records`,
  and since the start the records dropped, in all and by why (over the
  bound, refused or rejected, of the last export at shutdown), the records
  sent and the log exports that succeeded and failed, from the counters of
  § 22.0c; nothing of readiness. In the JSON it MUST be the `otlp` object's
  `logs`, `{"enabled": false}` alone while `otlp.logs` is off, as the
  section MUST then say in one line. A reload that changes
  `otlp.logs.endpoint` MUST start its record again.
- With `otlp.traces` on, the section MUST show the trace export (§ 42.1c)
  as it shows the log export: its endpoint with its credentials withheld,
  its threshold, whether `errors` is on, its `parent_based`,
  `sample_ratio` and `max_per_second`, its interval, the traces kept by
  reason and dropped by reason since the start (§ 22.0c), its last export
  with its result and the spans it carried, the last that got through, the
  failed trace exports in a row, the last failure's error, the spans
  waiting and `otlp.traces.max_pending_spans`, and since the start the spans
  dropped, in all and by why, the spans sent and the trace exports that
  succeeded and failed; nothing of readiness. In the JSON it MUST be the
  `otlp` object's `traces`, `{"enabled": false}` alone while `otlp.traces`
  is off, as the section MUST then say in one line.
- The page MUST show the signals as rows of one table, the address they share
  written once, and on a narrow card as a block each; counts of 0 (retries,
  drops by why) MAY be left out of the page, not of the JSON. The change
  between the two layouts as the window is resized MUST be a short motion,
  and none with the system's reduce motion setting. A refresh MUST keep open
  what was unfolded.
- Every value MUST be HTML-escaped, and `?format=json` MUST give the section
  as `otlp`.

Every replica of the exporter scrapes every static target; running static
targets with more than one replica, or with autoscaling, contacts each target
once per replica and exports each target with `export_via_otlp` once per
replica, as duplicate series, and the chart MUST say so
(SPECIFICATION-CHART.md § 33.1).

### 42.14b Static targets over OTLP

A target MAY set `export_via_otlp`, which MUST default to `false`. A target
with it MUST also be delivered over OTLP: each scrape's result and health
result MUST be queued for export under the target's OTLP resource, and
delivered on `otlp.interval` like probe results (§ 42.1a). A target without it
MUST NOT be queued. The exporter MUST refuse to start when a target sets
`export_via_otlp` while `otlp.enabled` is false or no `otlp.endpoint` is
configured, naming the target, and a configuration reload that would put the
exporter into that state MUST be rejected with the last valid configuration
left in force. Static targets without `export_via_otlp` MUST NOT need OTLP
export.

Each target MAY declare `otlp.service_name` and `otlp.resource_attributes`,
only with `export_via_otlp`; set without it, the block MUST be refused rather
than ignored. These form the OTLP resource the target's metrics are exported
under. Both MUST default to the exporter-wide `otlp.service_name` and
`otlp.resource_attributes`, and per-target attributes MUST be merged over the
exporter-wide ones rather than replacing them. A target's attribute written
`""` MUST be the attribute left out (§ 42.1): it sets nothing, so the
exporter-wide attribute of that name MUST stay as it is. A target's
`otlp.resource_attributes` MUST NOT set `service.name`, which its
`otlp.service_name` sets; the file MUST be refused naming the target and
pointing at `service_name` (§ 42.1). The exporter MUST emit one
`resourceMetrics` entry per distinct resource in an export, so metrics from
targets with different identities are not conflated. Every series exported
over OTLP — the collector's metrics and the health result — MUST carry
`static_target`, as on the endpoint: targets sharing a resource, such as two
of one collector under the exporter-wide identity, would otherwise export the
same series, and one target's values would replace the other's.

A target MAY set `otlp.labels_as_resource`, a list of names of its own
`labels`, and `otlp.instance_id`, a boolean defaulting to `false`, only with
`export_via_otlp` like the rest of its `otlp` block. Each label named with a
value that is not empty MUST be an attribute of the target's resource, and
MUST be left out of every data point of the target exported over OTLP — its
collector's series and its health series — where the point's label of that
name has the target's value; a point whose own label of the name has another
value MUST keep it. `otlp.instance_id: true` MUST give the resource the
attribute `service.instance.id` with the target's name. Both MUST be part of
the resource's identity (§ 42.1): targets whose resources are alike in every
attribute MUST be one `resourceMetrics` entry, and targets that differ in one
MUST be two. The static targets endpoint MUST serve the labels as before.
The file MUST be refused, naming the target, for a name that is not among the
target's `labels`, a name given twice, a name that is an attribute of the
resource already — from the target's `otlp.resource_attributes` or the
exporter-wide ones, an attribute written `""` being none — and
`instance_id` beside a `service.instance.id` attribute; the static target
schema MUST refuse a name given twice. With `otlp.exporter_instance` on, the
target's resource MUST carry its attribute too, and the file MUST be refused
naming the target where the target's resource would have it already (§ 42.1). With neither key the export MUST be
what it was without them, byte for byte.

### 42.14c Static target self-metrics

Static target scrapes MUST be counted in the existing per-collector
self-metrics rather than in per-target series, so exporter self-metric
cardinality does not grow with the number of targets. The exporter MUST
expose `http_exporter_static_targets`, the number of targets loaded, and
`http_exporter_static_targets_exported_via_otlp`, the number with
`export_via_otlp`. For autoscaling, the exporter MUST expose the counters
`http_exporter_static_targets_scrape_seconds_total`, the seconds every static
target scrape took from its start to its end, waiting for a slot included and
a scrape whose result a reload superseded too, but not one the shutdown cut
short, and `http_exporter_probes_seconds_total`, the seconds every probe
counted in `http_exporter_scrapes_total` took until its answer was ready, a
cache hit, a shared probe and one a limit turned away included, but not a
debug probe or a request refused before it was counted. Each MUST add the
same duration as its collector's `http_exporter_scrape_duration_seconds`,
MUST be one series without labels, also without per-request self-metrics, and
MUST be exposed from the start at `0`, so that their rate, the average number
in progress, can be added up per pod. The document's reloads MUST be reported under
`file="static_targets"` (§ 22.0b).

A target MAY set `shard_key`, any text; the exporter MUST ignore it, and the
target allocator MUST allocate the target by it in place of its name
(§ 42.14d).

### 42.14d The target allocator

`pue-allocator`, built from `cmd/pue-allocator` with the request types and
the version of the exporter, into `bin/pue-allocator` by `make build` and
into the image at `/bin/pue-allocator`, MUST serve exporter replicas in
allocator mode their configuration and their share of the static targets,
and Prometheus the probe targets of its probe targets file, each pointed at a
replica. What the two sides exchange MUST be the types, paths, timings and
functions of `internal/allocapi`. It MUST keep nothing on disk: the same input
files and heartbeats MUST give the same bundles and answers. What discovery
sources find is input too, so instances with a discovery source MUST run as
peers (**Peers** below), of which only the leader asks the sources, and the
chart MUST run them so (SPECIFICATION-CHART.md § 33.10c).

**Inputs.** `--config.file` MUST be loaded and checked with the exporter's
configuration loader, `--static-targets.file` with the static target file's
loader and checks, against the configuration, and `--probe-targets.file` MUST
be a document of one key, `probe_jobs`, besides `x-` keys, whose jobs each
have a `name` (unique, `[A-Za-z0-9_][A-Za-z0-9_.-]*`), a `collector` of the
configuration, `targets` (not empty unless the job has `discovery`, each
once, each checked as a static target's `target` is for the collector), and
MAY have `discovery` and `target_template` (below), `params` (probe
parameters, checked as a probe checks them; `target`, `collector`, `debug`
and a name that makes no label name MUST be refused), `labels` (a label name,
not `instance` nor starting with `__`; `""` leaves the label out) and
`shard_key` (`target` or `address`; anything else MUST be refused). The
allocator MUST NOT open the files the configuration names
(`config.WithoutNamedFiles`): the `otlp.tls` files, the `web.basic_auth`
files and a grpc collector's `protoset_file` and `proto_files`, with what
they import, are checked by the replicas, which mount them; every other check
of the loader MUST be made, and a grpc collector whose descriptors come from
files, and the `message` of a static target using it, MUST then not be
checked against them. A
`collector_files` entry that is absolute or leaves the configuration's
directory MUST be refused, and so MUST a collector file whose path relative
to that directory is `config.yaml` or `static-targets.yaml` and an entry that
matches `static-targets.yaml`; so MUST a collector file whose path relative to
that directory begins with `..`, and an entry of more than one path element
whose first element begins with `..`, with `*`, `?`, `[` or `\`, or with a dot
and one of those, which on a replica could match the cache directory's own
names. The allocator MUST NOT expand `${NAME}`
references. Invalid inputs at the start MUST exit 1; files that change while
the start reads them MUST be read again after a pause of 1 second, up to 5
reads in all, and exit 1 only then. The files MUST be read
again every `--config.watch-interval` (`0` reads them once; from `0` to
`24h`, else exit 2); a change MUST be
put in force only when all are accepted, the last good inputs staying in
force otherwise, and one refusal MUST be logged and counted
(`pue_allocator_reloads_total{result="failure"}`) once while the text it
is recognised by (`model.SameFailureText`) stays the same. What is served MUST be the text
that was checked: files that change while they are checked MUST be read
again at the next check.

**Discovery.** A probe job's `discovery`, and an entry of the static target
file's `discovered_targets`, MUST be a list of sources each setting exactly
one of `file_sd`, `http_sd`, `kubernetes`, `dns_sd`, `gcp_projects`,
`gcp_shards`, `kafka_shards`, `bacnet_who_is`, `opcua_find_servers` and `solarman_scan`, decoded strictly, with an
optional `name` (`[A-Za-z0-9_][A-Za-z0-9_.-]*`, unique in the list, by default
`<kind>_<index>`), `labels` (a label name, not starting with `__` nor `job`,
`instance` or `static_target`, set to the value of the source label it
names) and `max_targets` (0 or more; 0 takes `--discovery.max-targets`,
default `10000`, at least `1`); `refresh_interval`, which `gcp_shards` and
`kafka_shards` lack, as they do `timeout`, MUST be at least `1s`,
and a source that sets none MUST be asked every `--discovery.refresh-interval`
when that is given (from `1s` to `24h`, else exit 2), whatever its kind, and
else every `1m` for `file_sd` and `http_sd` and `30s` for `kubernetes` and
`dns_sd`; a
`timeout` written longer than it MUST be refused, the refusal naming the
interval as the source's `refresh_interval` when it sets one, as `the
default refresh interval <d> (--discovery.refresh-interval)` when it came
from that flag, and as `<kind>'s default refresh interval <d>` else, and
one left out MUST be
`10s` or the `refresh_interval` when that is shorter. `file_sd.files` MUST
be paths or patterns ending in `.json`, `.yml` or `.yaml`, relative ones taken
from the directory of the file naming them, read again at every refresh.
`http_sd.url` MUST be an absolute `http` or `https` URL without credentials,
asked with `GET` and `X-Prometheus-Refresh-Interval-Seconds`, with an
optional `bearer_token_file` read again at every refresh and a `tls` block
(only for `https`: a written one, even empty, with an `http` URL MUST be
refused at load), without following redirects. The text of an `http_sd`
failure, logged, on the status page and in `/v1/status`, and of a `url` refused at load MUST give the URL with the values of
query parameters whose names read as credentials' masked
(`MaskCredentialQueryValues`), and a `url` that does not parse MUST NOT be
shown. Both MUST read a list of
`{targets, labels}` groups strictly, refusing an empty target and a label
that is no label name. `kubernetes` MUST list `discovery.k8s.io/v1`
EndpointSlices with HTTPS `GET` requests to `KUBERNETES_SERVICE_HOST` and
`KUBERNETES_SERVICE_PORT`, made by `internal/kubeapi` as the `kubernetes`
request type's are (§ 5.1), each with the `User-Agent`
`pue-allocator/<version>`, verified with the service account's `ca.crt`,
with its token read again at every listing, in pages of 100 (`limit=100`,
following each `continue` token), a page larger than 16 MiB asked for
again as § 5.1's `kubernetes` asks for a page larger than its response
limit (half the limit, down to 1, the rest of the listing keeping it, the
next listing starting at 100) and the fall to a smaller limit logged once
per listing at debug level, the whole listing, every page of every
namespace and every page asked for again, bounded by its `timeout`, in each of
`namespaces` (DNS-1123 labels; none lists the namespace of the service
account's `namespace` file) or, with `all_namespaces`, cluster-wide, by
`label_selector` (checked at load), taking only the slices whose
`addressType` is `address_type`'s, `IPv4` by default or `IPv6`, or every
slice with `any`, any other value refused at load; its targets MUST be each address of each
endpoint whose `ready` condition is true or unknown (every endpoint with
`include_not_ready`) at the slice's port named or numbered `port`, as
`host:port`, each once, with the meta labels `docs/ALLOCATOR.md` lists,
`__meta_kubernetes_endpointslice_address_type` among them. `dns_sd` MUST
take `names` (at least one, each a DNS name of at most 253 characters and
labels of 1 to 63, not an IP address nor holding `/?#@:[]`, written once,
compared and asked in lower case without a trailing dot), `type` (`SRV`, the
default, `A` or `AAAA`, any other value refused at load), `port` (1 to
65535, required for `A` and `AAAA`, refused for `SRV`) and an optional
`server` (`host` or `host:port`, port `53` by default, read as the `dns`
request type's `request.server`, § 5.1); it MUST look each name up, in list
order, as an absolute name with Go's resolver, sending every question to
`server` when it is set and to the system's nameservers otherwise, all the
names within its `timeout`, and MUST be built in every selection of request
types. Each SRV record MUST be a target at its target host, lower-cased and
without its trailing dot, and port, a record whose target is `.` none; each
A or AAAA record a target at its address (IPv4-mapped addresses written as
IPv4, IPv6 in brackets) and `port`. A name that does not exist or has no
records of the type MUST give no targets and MUST NOT be a failure; any
other lookup failure of any name MUST fail the answer. A target given twice,
under one name or several, MUST be taken once with the labels of the first
name in the list that gives it, and the targets MUST be sorted by address,
so that the same records give the same answer in any order. Each target
MUST have `__meta_dns_name`, the name asked, and an SRV target
`__meta_dns_srv_record_target` (the host of its address) and
`__meta_dns_srv_record_port`. An
answer larger than 16 MiB (for `kubernetes`, a page of one slice), with
more targets than its bound or that cannot be read MUST be a failure; a failing source MUST keep the targets of its last
good answer, one that never answered MUST add none, and each failure MUST be
counted (`pue_allocator_discovery_refreshes_total{result="failure"}`) and
logged once while the text it is recognised by (`model.SameFailureText`)
stays the same; the
status MUST show the failure's own text. A probe job's discovered target MUST be
its `target_template` (which MUST hold `{{address}}`, and MUST NOT be set
without `discovery`) with the address in place of `{{address}}`, or the
address without one; one listed already or that the collector refuses MUST
be left out. A `discovered_targets` entry MUST have a `name` of a static
target's name and `discovery`, MAY have `target_template` and `shard_key`
(only `address`), MUST NOT have `target`, and MUST be checked at load as a
static target of the file with `192.0.2.1:9100` for the address; each
discovered address MUST make a static target named `<name>_<address>`, the
address made only of `[a-z0-9.:\-\[\]]` and escaped to at most 128
characters written with each letter and digit as itself, `.` as `_` and
`:`, `-`, `[`, `]` as `_3A`, `_2D`, `_5B`, `_5D`, and any other address, or
one whose name a written target of the file has, written as its first 48
bytes lower-cased with each character but a letter or digit as `_`, then
`_X` and the first 16 hex digits of its SHA-256; a `gcp_shards` target's,
`projects/<id>/shards/<i>of<n>`, MUST be `<id>_S<i>of<n>` instead, `-` written
`_` and `<i>` with leading zeros to the digits of `<n>`, any other target
split, a `kafka_shards` broker among them, escaped before `_S`; the name MUST depend on the
entry, the address and the file alone, never on the other discovered
targets, and an entry whose `name` is another entry's followed by `_` MUST
be refused at load. The target's `target` MUST be made as a probe job's is,
its other keys MUST be the entry's and its shard key its name, or its
address with `shard_key: address`; one
the checks refuse MUST be left out, and what is left out logged once while
it stays the same. A `discovered_targets` file MAY leave `targets` out.
A discovered probe target's group MUST carry its source's labels that are
`__meta_` labels or label names but `job` and `instance`, under the job's
labels, a job label written `""` removing one; a discovered static target
MUST carry its source's labels but those starting with `__`, `job`,
`instance` and `static_target`, under the entry's labels. What the sources
find MUST be put in force as a reload is (handover, removal at once, a
bundle changing only with its share), and a reload MUST keep a source whose
owner and settings it leaves alone, with what it found. A source a reload
replaces with one of the same owner's kind, owner, source kind and name but
other settings MUST hand the new one what it found and its counts, so its
targets stay in force until the new source first answers, a failure before
then keeping them and being counted; a source of a new name or kind MUST
start with nothing found.

**Peers.** With `--peers`, `host:port` entries, comma-separated, each with a
host and a decimal port from 1 to 65535 (anything else MUST exit 2), an
instance MUST, at its start and then every check interval, `--peers.check-interval`, resolve each
entry to every address its host has (an IP address taken as it is, an
IPv4-mapped IPv6 address as IPv4; a lookup that fails keeping the addresses
of the last, logged once while the text it is recognised by
(`model.SameFailureText`, without the port it asked from) stays the same)
and ask every
address but its own at `GET /v1/peer` with the API's bearer token within
the check timeout, `--peers.check-timeout`, without a proxy. The lookups of a
round MUST run at once, all of them within one check timeout, a lookup that
has not answered by then failing even when the resolver does not heed its
deadline, so a round takes at most two check timeouts however many entries
are slow or fail. The peers' timings MUST be flags: `--peers.check-interval`
(default `2s`) from `500ms` to `1m`, `--peers.check-timeout` (default `1s`)
from `100ms` to less than the check interval, so each of a round's steps,
its lookups and its checks, stays shorter than the wait between two rounds,
`--peers.failure-threshold` (default 3) from 1 to 20, and
`--peers.snapshot-timeout` (default `30s`) from the check timeout to `5m`;
a value outside its bounds, and any of them without `--peers`, MUST exit 2
naming the flag, and every place that waits, counts failures or says a
timing (the rounds, the checks, the snapshot fetch, the logs, the status,
the page) MUST use the values in force, never the defaults. `--peers.self`, only with `--peers`
(exit 2 otherwise), MUST be an IP address, taking the port of
`--web.listen-address`, or an IP address and a port, and is the instance's
own address, a peer even when no entry resolves to it; without it, the
address whose answer names the instance's own process (a random instance
made at its start) MUST be taken for its own. A instance MUST be live once
it has answered, until the failure threshold's checks in a row have failed, and
MUST stop being live at once when it answers `503`, which `/v1/peer` MUST
answer from the first `SIGTERM` or `SIGINT`, the instance then serving its
API on, as it does during a shutdown otherwise, for its shutdown delay
(`PeerOptions.ShutdownDelay`: the check interval and two check timeouts,
a check under way, the wait and the next round's lookups, 4s with the
defaults) before its server shuts down, so
every peer's next check gets the `503` rather than a refused connection; and
otherwise its process's id (`id`), whether it discovers, whether it leads,
whether it knows its own address (each `true` without `--peers`), whether it
saw a majority live (`electable`) and whether it does not vote yet
(`waiting`). There
MUST never be two leaders: an instance MUST lead only while it holds the
votes of a majority, `n/2 + 1` rounded down, of the instances, its own
included, where `n` is the larger of `--peers.count` and the instances it
finds, its own included. The addresses that answer with one process id MUST be
taken for one instance, with one vote, and one that never answered for one of
its own. `--peers.count` MUST be from the entries of `--peers`
to 1000, MUST be given when an entry of `--peers` is a name, and is else the
number of entries; anything else, and the flag without `--peers`, MUST exit 2.
An instance MUST vote for one instance at a time, hold the vote for a tenth
longer than the asker counts it (the failure threshold times a check interval
and a check timeout, plus a check timeout, from before it asked), refuse every
other until then or until the vote is given back, and heed no request that
arrives after a later one of the same instance (`POST /v1/peer/vote`). An
instance of a count above 1 MUST NOT vote for as long after its start, itself
included, but for one that says it holds an unexpired vote of its address. The
leader MUST ask for the votes every round, stop leading when those of a
majority have run out, by the monotonic and by the wall clock, whatever its
round waits for, and give them back when it shuts down. While none of the live
instances leads, the lowest live instance that sees a majority live MUST ask
for the votes, ordered by `netip.AddrPort.Compare` (IPv4 before IPv6, then
by the address's bytes, then by port), one that does not know its own address
only when none that knows its own can, then by id; one that gets no majority
MUST give back those it got. A leader MUST NOT give way to a lower address.
With no leader no instance MUST ask the sources, and each MUST keep the
discovered targets it holds. An instance MUST log an error once when its own address is still not known
after the failure threshold's rounds. `--peers`'s help MUST say to list every
instance, this one included. Only the leader MUST run the discovery sources'
refresh loops; a follower MUST stop them, keeping what they found, and fetch
the leader's `GET /v1/peer/snapshot` with the token, a round starting a fetch
when none is under way, which MUST
answer every source of the instance's input files, whether it has answered
and what it last found, by the source's identity (the kind of its owner, the
owner, its kind and its name, not its settings), its targets written as
target groups, each run of targets of the same labels one group with its
labels once, as a file_sd or http_sd answer gives them, with an `ETag` of
its digest and `304` to an `If-None-Match` naming it. With a `wait`
parameter, a duration taken as a bundle request's is, such a request MUST be
held until the digest is another, which MUST be answered at once, or until
the wait is over or the instance shuts down, which MUST be answered `304`; a
drain that only ends MUST NOT end the wait, since it ends on the followers
too. A follower MUST ask for a wait of 10s and, a wait over without a change,
ask again at once; after a snapshot its next round MUST start the next fetch.
It MUST give up, without counting a failure, a held fetch that names what it
no longer holds, within a check interval. `/v1/peer` and `/ready` MUST be
answered while a change of the inputs is being put in force. The follower MUST
fetch the snapshot within the snapshot timeout, `--peers.snapshot-timeout`, besides the wait, its client having no shorter
timeout of its own, beside its rounds rather than within them, one fetch at
a time (a round that finds the fetch of the same leader still running MUST
NOT start another), so a leader that hangs while it writes its snapshot MUST
NOT delay any check; a fetch MUST be cancelled, and MUST put nothing in
force nor count as a failure, once the instance follows another instance,
leads or shuts down; and take a body of at most 16 MiB for each of its own
sources (16 MiB with none), and MUST name in `If-None-Match` the digest of
what it holds itself, computed as the leader's is, never the `ETag` it was
last given, so any difference, of a reload that reached one instance first
or of the follower's own sources while it led, is answered with the
snapshot. The follower MUST put each source the snapshot holds in force as
that source's answer would be, so the instances' bundle generations and
service discovery answers are equal, after the same checks (no empty target,
no label of no label name) and the same bound, its own `max_targets` of the
source or `--discovery.max-targets`: a source's targets refused MUST be the
source's failure, counted in
`pue_allocator_discovery_refreshes_total{result="failure"}` each time and
logged once while the text it is recognised by (`model.SameFailureText`)
stays the same, the source keeping what the follower holds, and MUST
keep what it holds of a source that has not answered on the leader. The
snapshot MUST list, as `draining`, the static targets the instance drains
because a change of the discovered targets moved them, each with its member
and the seconds left, and the drain's incarnation, which MUST change each
time the instance makes the drain, makes it again or puts it off and MUST
NOT change while it counts down; its digest MUST cover each such target,
member and incarnation but not the seconds, so a drain the leader ended and
made again for the same target and member between two fetches, which ends
later, MUST reach the follower; a follower taking a drain MUST take its
incarnation with it and keep it while it puts the drain off itself; it MUST be taken under the lock under which an answer
of a source is put in force, so it never holds an answer without the drains
the answer made. A follower taking a snapshot MUST drain those in place of
the drains of discovered targets it holds, even when the discovered targets
stay the same, keeping a target it drains for a member list or input files
that changed for the longer of the two, listed in its own snapshot and its
digest as the leader's drain while the leader's snapshot lists it (so a
follower holding the leader's targets and drains MUST NOT be told apart from
the leader by its own drain of one of them) and as its own drain after that,
and leaving out a drain on a member
not in its member list, of a target it lacks, or of one that member owns
there. A source
of the follower's that the snapshot lacks MUST be asked by the follower
itself, from a refresh loop of its own, until a snapshot has it (or a `304`
says the leader holds what the follower does), and only then stopped. A
follower that, having taken the snapshot, still holds something else MUST
NOT count it as taken for its snapshot's age, and MUST log so once after
the failure threshold's such fetches in a row and once when the two agree again. A
instance that comes to lead MUST start the loops with what its sources hold,
the snapshot it took last, so no discovered target leaves the bundles until
each source answers; one that leads without ever having taken a snapshot
MUST first take that of the lowest other live instance, if any, starting the
loops once that fetch ends, whether it succeeded or not. A follower whose
fetches fail MUST keep serving the snapshot it took last, count each
failure, and log once after the failure threshold's failures in a row and once when a
fetch succeeds again. A change of leader MUST be logged. Without `--peers` a
instance MUST ask its sources itself, from its start. With `--peers`, an
instance that does not lead, before its first round included, MUST answer
`/metrics` with `200`, whatever its self-metrics file switches on, and the
reloads of its own input files and the families of the peers alone
(`pue_allocator_reloads_total`, `pue_allocator_peers`,
`pue_allocator_peers_needed`,
`pue_allocator_peer_up`, `pue_allocator_is_leader`, `pue_allocator_leader`,
`pue_allocator_leader_changes_total`, `pue_allocator_snapshot_age_seconds`
and `pue_allocator_peer_failures_total`), with the runtime and otlp groups'
families while they are on, and no other family; `/v1/status`
with `partial` true, `members`, `spread` and `sources` `null` and
`follower` saying what it holds of the leader's snapshot and the exporters
it hears; and `/` with what it holds of the leader, this instance and its
peers alone, naming the leader's address, its Self-metrics leaving out
the `allocation` and `discovery` groups. The instance that leads MUST serve
the whole of each, so the instances' allocation is in one instance's
metrics, and each instance MUST follow its role at each request. Every page
of an instance with peers MUST ask `/?format=role`, which answers
`{"role": ...}`, every round of the checks, from 5s to 15s apart, while
it is shown, and load itself again when the role is not the one it was
drawn for. `docs/ALLOCATOR.md` MUST describe
the peers, their flags, timings and metrics, how long a failover takes
with the timings, how many instances a leader needs of how many, that with
two instances both are needed, and what the majority does not cover.

**Own metrics.** `--self-metrics.file` MUST name an optional YAML
file, read at the start, whose unknown keys stop the allocator with exit 1:
`groups` switches the groups `allocation`, `discovery`, `peers`, `runtime`
and `otlp` of `/metrics`, each on unless set `false`, the core families
always published; and `otlp`, the exporter's `otlp` block for metrics alone
(`logs`, `traces` and `probe_attributes` refused), with `service_name`
defaulting to `pue-allocator` and `service.instance.id` set to the
instance's ID unless the file sets it. While `otlp.enabled`, every series of
`/metrics` MUST be sent every `otlp.interval` and once more at shutdown, a
failed request not stopping the others of an export, a failure logged once
until an export succeeds again, and the export counted in
`pue_allocator_otlp_exports_total{result}`,
`pue_allocator_otlp_points_sent_total` and
`pue_allocator_otlp_last_export_success_timestamp_seconds`. The runtime group
MUST be the exporter's `go_` and `process_` series. The status page and
`/v1/status` (`self_metrics`) MUST show each group, on or off and why, read
only, and the export's counts.

**Schemas.** The repository MUST publish the JSON Schemas of the
allocator's own files in `configs/`, generated from the structs the
allocator decodes with rules by path, as the exporter's are (§ 24.3):
`configs/allocator-static-targets.schema.json`, the exporter's static target
file schema with `discovered_targets`, its entries declaring a static
target's keys but `target`, with `name` (required), `discovery` (required,
not empty), `target_template` and `shard_key` (only `address`), and the
static target file then valid with `targets` empty or left out; and
`configs/probe-targets.schema.json`, the probe targets file's; and
`configs/allocator-self-metrics.schema.json`, the self-metrics file's. A discovery
source MUST declare exactly the keys of the allocator's `DiscoveryConfig`,
with each kind's own, and require one kind. `pue-allocator
--print-schema=static-targets`, `--print-schema=probe-targets` and
`--print-schema=self-metrics` MUST print
them and exit 0, and `make schemas` MUST write them. The exporter's
`configs/static-targets.schema.json` MUST describe `discovered_targets` with
the same sources, and the keys of every kind of source in both schemas
MUST be held to the same rules.
A test MUST fail when a committed file differs from what the code generates,
when a schema's keys differ from the keys the allocator decodes, the probe
job's of the chart's values schema included (SPECIFICATION-CHART.md
§ 33.10c), when an example of `docs/ALLOCATOR.md` does not validate against
its schema, and when a schema accepts any of a set of invalid files.

**Members.** The allocator MUST take its heartbeat interval from
`--members.heartbeat-interval` (default `10s`), and MUST refuse one below `1s` or
above `2m` as a command-line error; the member TTL MUST be three intervals
(`allocapi.MemberTTL`), and no other setting of either MUST exist, on the
allocator or on the exporter. `--members.heartbeat-interval` MUST NOT be checked
against `--members.settle`: the two are independent. It MUST NOT change the timings of the
peers either, which check each other every `--peers.check-interval` whatever it is. A member MUST be live while its last heartbeat is younger than
the member TTL and did not say `shutting_down`; one that did MUST stop
being live at once. A heartbeat whose `sequence` is not greater than that of
the last heartbeat applied of its member with the same `instance`, or whose
`instance` is the one its member's current `instance` replaced, MUST be
answered as any other and change nothing; a heartbeat of another `instance`
MUST be applied whatever its `sequence`. A member not live MUST be kept,
with its `instance` and `sequence`, until its last heartbeat is
the member TTL old, so a heartbeat arriving after the one saying
`shutting_down` does not make it live again. A heartbeat of the `instance`
a member's current one replaced that does not say `shutting_down` and comes
more than the member TTL after the replacement is no late one: two
exporters heartbeat under one member name, each holds the member's bundle
and each scrapes its share. The allocator MUST then change nothing of the
member, MUST say `same_name` in the answers to both, MUST log it once
while it lasts, naming the member and both addresses, MUST show
`same_name` on the member in the status and on the status page, and MUST
count the member in `pue_allocator_members_same_name`, until no such
heartbeat has come for the member TTL. An exporter whose heartbeat is
answered `same_name` MUST log so, once while the answers keep saying it.
A heartbeat of an exporter that pushes over OTLP MUST say what its export is
sent as (`otlp_identity`), a digest of the endpoint's scheme, host and path,
the service name and the resource attributes, `otlp.exporter_instance`
included, and of no credential. A live member MUST be answered with the
other live members of its identity (`otlp_shared`). The status page of each
such exporter and that of the allocator MUST warn of them by name, and
neither MUST log it. Allocator instances MUST compare what their own metrics
are sent as alike, by `/v1/peer`, and warn on their pages. An exporter and an
allocator MUST NOT be compared.
A heartbeat MUST say the request types of the exporter's build
(`request_types`). A live member whose types lack one of the
configuration's collectors' MUST be kept out of the member list, MUST be
answered with those types (`missing_request_types`), logged once while they
stay the same, shown as `missing_request_types` in the status and on the
status page, and counted in `pue_allocator_members_missing_request_types`;
a heartbeat that says no types MUST be taken as of a build with every one.
An exporter so answered MUST log the types once as an error, saying how to
build with them, and once more when it is taken again, and while so
answered MUST say the types on its static target status page and in
`http_exporter_allocator_missing_request_type`. The types are those of
every instance's last answer together, so instances that disagree for a
while, as during a rollout, MUST NOT make the log repeat at each answer.
A heartbeat MUST say the exporter's version (`version`). With
`--members.same-version`, off by default, a live member whose version is
not the allocator's, compared as written, or that says none, MUST be kept
out of the member list as one lacking a type is, from the next member list
that takes effect, MUST be answered with the allocator's version
(`required_version`), logged once while its version stays the same and once
more when it is a member again, shown as `other_version` in the status and
as `kept out: other version` on the status page and in the diagram, and
counted in `pue_allocator_members_other_version`. An exporter so answered
MUST log both versions once as an error and once more when it is taken
again, and while so answered MUST say them on its static target status page
and in `http_exporter_allocator_required_version`. Without the flag the
version MUST NOT keep any member out. While no member of the member list
is live, probes MUST be routed only to live members not kept out, for
their build or their version, and to none when every one is.
A refusal a heartbeat reports
MUST be logged once while the member keeps reporting it, and again when it
reports one after a heartbeat without. A change of the live members MUST take effect when it has
held for `--members.settle` (default `15s`; from `0` to `1h`, else exit 2), so a
member live again within it keeps its share; the first member list MUST form only once the live members have
not changed for `--members.settle`, and MUST NOT form before a member is live,
before `max(--members.settle, --members.heartbeat-interval)` after the start, while a
discovery source of an instance that asks its sources, or follows a leader,
has neither answered nor failed, here or in the leader's snapshot, unless
the longest `timeout` of the sources has passed since the start (with
`--peers`, that and the snapshot timeout since the instance first found a
leader, before which it MUST NOT form), nor before
`I` after the first heartbeat heard, where `I` is the longest
`interval_seconds` a heartbeat heard before it formed said, brought within
`1s` and `2m`, 0 when none said one; a heartbeat without
`interval_seconds`, or with 0, MUST NOT change `I`, but counts as any other
for the first heartbeat heard. The first heartbeat comes once a replica has
found the instance, which a rollout's lookups do only some time after its
start, and since a replica says the longest interval the instances it finds
said (§ 42.14e), `I` after it covers the replicas still on an older, longer
interval for as long as an instance that said it is found. A member
that stops being live without a word MUST leave the member list only after
`--members.settle`, as any other change does. The first heartbeat of a member of the
member list that says `shutting_down` MUST put the live members in force as
the member list at once, those that joined within `--members.settle` included, unless
no member is live, when the list MUST stay until a change of the live members
has held for `--members.settle`. The allocator MUST take at most `--members.max`
(default `1000`, at least `1`) live members: the heartbeat of a member it
does not hold, not shutting down, while that many are live MUST be refused
and add nothing, logged once until a new member is taken again and counted;
a member no longer live MUST no longer count against the bound. Time
MUST be read through an injectable clock, so tests move it by hand.

**Allocation.** Every target MUST be placed on a member of the member list by
its shard key: a static target by its `shard_key`, or its name; a probe target
by its target, or with `shard_key: address` by the host and port it reaches
(a URL's host, `:80` or `:443` added for `http`/`https` without a port,
compared without case; anything else as written). The placement MUST be the
weighted placement of `docs/ALLOCATOR.md` "Weights and capacity": the targets
of one shard key, static and probe of every job, MUST be one unit, placed on
one member and weighing the sum of their weights; static and probe units MUST
be placed in one pass over the same members, a member's load being both;
the units MUST be taken in the order of the first 8 bytes of SHA-256 of
`unit`, a NUL and the key, and each MUST go to the member of the highest
weighted rendezvous score, its capacity over `-ln h` with `h` from
`allocapi.Score`, whose load with the unit is at most
`--allocation.balance-factor` times its fair share (the total weight times
its capacity over the members' capacity, rounded down), and when none has
room to the member of the least load for its capacity, the higher score
first; no unit MUST ever be left out. Of members of one capacity the order
MUST be `allocapi.Owner`'s. Weights, capacities and the factor MUST be held
in thousandths, and every sum, comparison and logarithm MUST be integer
arithmetic, ties broken by the hash and then the member's name, never by the
order of a map, so two instances of the same inputs and members MUST place
alike. `--allocation.balance-factor` MUST default to `1.25` and MUST be
refused as a command-line error outside `1` to `10` or with more than three
decimals; the bound MUST apply with or without weights and capacities. A
unit heavier than the fair share of the member of the largest capacity MUST
be logged once while it stays so and listed in `/v1/status` `spread.heavy`.
A probe whose placed member is not among the members it is routed among
(**API** below) MUST be placed among those, in the same order and by the same
rule, over the loads of the placement. A static target whose
owner changes while its old owner stays in the member list MUST stay in the
old owner's share for one of its intervals, its own or the file's, and then
leave it, whether a change of the member list, a reload of the input files
or a change of the discovered targets changed its owner (its `shard_key`
changed, say); a static target a reload removes MUST leave every share at
once. A follower MUST NOT work out the drains of a change of the discovered
targets it takes from the leader's snapshot: it MUST drain those the
snapshot lists, each for what is left of it there (**Peers** above), so
the instances serve identical bundles once the follower has taken the
snapshot, whatever order the leader's sources answered in.

**Bundles.** A member's bundle MUST be `allocapi.Bundle`, sealed: the
configuration at `config.yaml` and every collector file at its path
relative to the configuration's directory, as written, and, when its share
is not empty, `static-targets.yaml`, a static target file of the file's
top-level keys but `targets` and `x-` keys, and of the share, draining
targets included, in file order, each with its name written out and with
aliases and merge keys replaced by what they stand for, `weight` and
`default_weight` taken out. A member not in the member list MUST get the
configuration alone. With `--allocation.balance-factor` other than `1.25`
every bundle MUST also carry `allocation.yaml` (`allocapi.AllocationFile`)
saying `balance_factor`, so instances of different factors serve bundles of
different generations; a collector file whose path relative to the
configuration's directory is `allocation.yaml`, and a `collector_files`
entry that matches it, MUST be refused at load. With a `rate_limits` entry
of `share: cluster`, a member's bundle MUST carry `rate-share.yaml`
(`allocapi.RateShareFile`), `share:` the static and probe weight placed on
it over that placed on every member, each member counted for a weight of
at least 1, or, while no weight is placed, its capacity over the members'
total, and a joining member's MUST NOT; the exporter MUST take that part of each
such entry's rate and burst, the burst never under 1, and the whole rate
without the file or outside allocator mode. An exporter that restarts with
a bundle in its cache directory MUST take that bundle's part at the start,
since the allocator does not send the same generation again. The same refusal holds for a
collector file at `rate-share.yaml`.

**Weights.** A static target's `weight`, the static target file's and the
probe targets file's top-level `default_weight`, a `discovered_targets`
entry's and a probe job's `weight` MUST each be a YAML number above 0 and at
most 1000 (`MaxWeight`) with at most three decimals, and anything else MUST
be refused at load naming the file and the target, entry or job; a target,
entry or job without one MUST weigh its file's `default_weight`, else 1. A
written target's `weight_label`, a `weight_label` that is no label name, and
a probe job's without `discovery` MUST be refused. The allocator MUST take
`weight` and `default_weight` out of the static target file before the
exporter's loader reads it, and a share MUST carry neither; a file without
them MUST be read as written. A discovered target of an owner with
`weight_label` MUST weigh the value of that label of its source when it is
a weight, and its owner's weight otherwise (`missing`, `not_a_number`,
`out_of_range`, `too_many_decimals`), never left out for it; such a fallback
MUST be logged once for each kind, owner, source and reason while any
target falls back for it, and counted in
`pue_allocator_weight_label_fallbacks_total{kind,owner,reason}` as each
target begins to. A discovered weight within 20% of the weight in force for
the target at its address, both weights, MUST be replaced by the weight in
force in what the source keeps, so followers take it from the leader's
snapshot and every instance places alike. The schemas MUST declare
`weight`, `default_weight` and `weight_label`, a weight as a number above 0
and at most 1000; they MUST NOT say `multipleOf`, which editors work out in
floating point.

**Capacity.** A heartbeat's `capacity` MUST be taken in thousandths
(`allocapi.CapacityMilli`): 1 when it says none, `0.1` for one below it,
NaN included, and `100` for one above. A member's capacity MUST be part of
the member list: a changed capacity MUST take effect as a change of the
live members does, once it has held for `--members.settle`.

**API.** `POST /v1/heartbeat` MUST take an `allocapi.Heartbeat` and answer
an `allocapi.HeartbeatReply` with the generation of the member's bundle, `""`
before the member list has formed, `heartbeat_interval_seconds`, the
heartbeat interval in seconds, and `instance`, a random name of the
allocator's process made at its start, in every answer; a heartbeat without `member`, a
`host:port` `advertise` with a host and a decimal port from 1 to 65535, an
`instance` of 1 to 64 bytes or a `sequence` of 1 or more MUST be answered
`400`, a body over 64 KiB `413`, and one refused for
`--members.max` `429` with `Retry-After` of the member TTL in seconds, rounded up. `GET /v1/bundle?member=<id>`
MUST answer the bundle as JSON with its generation, quoted, as `ETag`, `304`
when `If-None-Match` names that generation, and `503` with `Retry-After`
until the member list has formed; with `wait=<duration>` (at most `60s`) a
request that has its bundle MUST be answered as soon as the bundle changes,
and `304` when the wait runs out or the allocator shuts down, a wait longer
than the HTTP server's read timeout included; a request without `member`, or with a `wait` that is no duration, MUST be answered
`400`. `GET /v1/sd/<job>` MUST answer Prometheus HTTP service discovery
JSON, one group per target, in file order, whose target is the routed
member's `advertise` and whose labels are the job's labels, `__param_<name>`
for each parameter, `__metrics_path__=/probe`, `__param_collector`,
`__param_target`, `instance` (the target) and `__meta_pue_allocator_member`,
and no `job` label; an unknown job MUST be answered `404`, and `503` while
the member list has not formed or no member is live. `GET /v1/owners?collector=<name>`
MUST answer, as JSON, the collector's static targets sorted by name, each
with the member that owns it and that member's `advertise` when it is a
valid `host:port`, and no target's address or settings; without
`collector` it MUST be answered `400`, and `503` until the member list has
formed. A probe MUST be routed
among the live members of the member list (all live members if none is),
narrowed to those whose heartbeat reports a bundle generation whose
configuration has the job's collector when any does. With
`--web.token-file`, every endpoint but `/health` and `/ready` MUST answer
`401` to a request without `Authorization: Bearer <token>`; an empty or
unreadable token file MUST stop the start. The file MUST be read again when
its modification time or size changes, so a rotated token is required from
the next request; a file that is empty or cannot be read after a change MUST
refuse every such request with `401` until it holds a token, the failure
logged once while it stays the same. `GET` and `HEAD` of `/`,
`/v1/status` and `/metrics`, and no other request, MUST also take the token
as the password of HTTP Basic auth, of any user name, compared in constant
time, and their `401` MUST carry a `Basic` challenge beside the `Bearer`
one, so a browser prompts; the token MUST NOT be taken from the URL. A
request that is no `GET` or `HEAD` and whose `Sec-Fetch-Site` is
`cross-site` or `same-site`, in any case, or that has no `Sec-Fetch-Site`
and an `Origin` that is not the allocator's (§ 42.5), MUST be answered `403`, before
the token is looked at and with none set, and MUST change nothing; a `GET`
so marked MUST be answered as any other, so that a link to the allocator's
page from another origin, as the exporter's status page has, opens it.
Without a token, every endpoint but `/health` and `/ready` MUST
answer `403` to a request whose `Host` the exporter would refuse without
Basic Authentication (§ 42.5, DNS rebinding), unless the allocator's
`--web.allowed-hosts` lists it. The allocator MUST serve plain HTTP only.

**Status page.** `GET /v1/status` MUST answer the instance's status as JSON,
calling an allocator process an instance and its process's id its `id`, no
key saying copy: under `instance` its address among its peers when known,
else `--web.listen-address`, its `id`, the build's version and revision, its
start and uptime, whether it is ready, and `--config.watch-interval` in
seconds (`watch_interval_seconds`, `0` for files read once), which the page
MUST show; under `peers`, with `--peers`
(else `null`), its role, the leader, the peers' timings in force
(`check_interval_seconds`, `check_timeout_seconds`, `failure_threshold`,
`snapshot_timeout_seconds`), which the page's Peers section MUST say, the
live instances (`live_instances`), how many there are to be
(`expected_instances`), how many a leader needs (`quorum`) and whether as many
are live (`has_quorum`), which the page MUST say when they are not,
the leader changes, the snapshot's age, whether it has taken one and holds
the leader's targets, its check and snapshot failures, every address of its
peers, its own included (`instances`), with liveness, the last answer's
`id`, discovering and address-known, the last check and the failures in a
row, and the series of the peers' metric families exactly as `/metrics`
writes them; the heartbeat interval, the member TTL and `--members.settle` in
seconds, which the page MUST show; every
member known with its address, last heartbeat, whether it is late (live,
with its last heartbeat more than one and a half heartbeat intervals old,
which the page MUST mark), whether it is live, in the member list and
shutting down, the generation it reports, the one it is to have, a refusal
it reports, the static targets it keeps draining, the capacity its last
heartbeat said and the one the member list places by; the spread, per member
of the member list and per other live member a probe is routed to, of the
static targets it owns as `pue_allocator_assigned` counts them, those it
drains, and the probe targets routed to it, with the totals, the average per
member and the imbalance (the most a member has divided by the average, `0`
with no target), and as much of their weight (`weight`, `total_weight`), a
moved static target's on its new owner and on the member draining it only
as draining, with each member's capacity, fair share, load ratio and whether
it is overloaded, the members' capacity, the balance factor, the highest load
ratio, the members overloaded and the units heavier than a fair share
(`heavy`); each probe job, in file order, with its collector, its
targets and their weight, the members it is routed among (`routing`), each
with the targets of the job routed to it, 0 included, and their weight, the
fewest, the average and the most of
those, the imbalance (the most divided by the average, `0` with no target),
uneven when the most is above the average by 3 targets or more and by 3
or more standard deviations of a member's count, √(targets × (1 −
1/members) ÷ members), so the noise of hashing a few targets is not
marked, and its discovery sources with their result; and every
discovery source with
its kind, owner, source kind, what it asks for (`what`, as the exporter's
page says it), result (`ok`, `failing` with its error, or
`pending`), the targets whose weight fell back on their owner's
(`weight_fallbacks`), which the page MUST show beside the result, targets, the interval it is asked at
(`refresh_interval_seconds`: its `refresh_interval`, else
`--discovery.refresh-interval`, else its kind's default; for a source whose
targets a follower took from the leader's snapshot, the leader's interval of
it, which the snapshot MUST carry per source and its digest MUST cover, so a
follower names the leader's interval it took and is told of a change of
it), which the page MUST show, a source's and its owner's names wrapping
rather than widening the table past the page, last refresh and last success, and whether what it
holds came from the instance's own discovery or the leader's snapshot. `GET
/` MUST render the same as an HTML page framed as the exporter's pages are
(§ 42.14a: the bar, naming it `Prometheus Universal Exporter · Target
Allocator`, with the theme button, the side menu, the logo as its icon, the same
`Content-Security-Policy`, `X-Frame-Options: DENY` and `Cache-Control:
no-store`), every value escaped, calling each allocator process an instance
and never a copy (`This instance`, the peers' `Instance` column, `(this
instance)`, `live instances`) and its process's random id its `Instance ID`
(`ID` beside each peer's address), with each member's capacity in the
members table where it is not 1, one its heartbeats changed shown as the one
in the list, an arrow and the new one until it takes effect, the members
table's columns fixed (member, state, last heartbeat, bundle, static targets
owned with those draining under them, probe targets routed, weight, fair share
and the bar, never a column per probe job), its last row the totals, the
members' version said once above it while all run one and in each row
otherwise, the origins, probe jobs, discovery sources and discovery rules
tabs of one section, that of the sources marked while one fails, the
section opening with what a static target and a probe target are, each
with its bar's colour, and how many of each the files write and the
sources found, the sources named, its legend naming the segments static
targets, owned and draining, and probe targets, routed, its weight
the static and probe weight the member is placed by, its bar drawn in CSS alone of the static, draining and probe weight
with the member's fair share marked on it, the highest load ratio said above
the table, an overloaded member's weight marked with a sentence
saying how many are and why, and each heavy unit named, with its shard key,
weight and member, in a warning above the table; a static targets table,
before the probe jobs table, of a row of the targets the static target file
writes and a row of each `discovered_targets` entry that found any, in file
order, with its targets, their weight, the members, min, average, max and
the imbalance of the row's targets each member owns, marked as a job's, and
the entry's sources, an entry's name linking its view (`?entry=<name>`);
a probe jobs table
of a row per job with the job, linked to its view, collector, targets,
their weight, members, min, average, max, the imbalance, marked where uneven, and the
sources with their result or `listed`, sorted by a column at a click on its
heading and the other way at a second, numbers by value, text with the
numbers in it by theirs and in any case (`job2` before `job10`), and ties in
file order, its headings plain until the script makes them buttons, so a
page without JavaScript shows no sort mark, a mark apart from its heading's
name, and filtered as a filter box is typed by the job, collector and
sources' names (`data-match`), with plain JavaScript, a refresh keeping the
order, the filter and the caret, and the exporter's status page's refresh controls, `?refresh=`
keeping the interval and `?format=fragment` answering the content alone,
without the bar; another `format` MUST be answered `400`. Each member's id
in the members table MUST link to its view, `GET /?member=<id>`,
framed as the page is, with a link back to it and refreshed as it is: the
member as the members have it; the static targets it owns as
`pue_allocator_assigned` counts them, by name, with collector, target,
labels (one written `""` left out), interval and weight; those it keeps
draining with the member each moved to, how much longer it drains and its
weight; and the probe targets routed to it, counted and weighed by job and
listed with job, collector and weight, in file order of the jobs and by
target; each weight in a column of its own, right-aligned, and the member's
capacity among its facts. A target MUST be shown as
`fetch.DisplayTarget` shows it for its collector, credentials withheld, and
a static target's `params` and `request` MUST NOT be shown. `?filter=<text>`
MUST cut each list to the targets whose name, target, collector, a label as
`name=value`, job or member moved to holds the text, in any case, before
each list is cut to its first 1000 (`MemberViewLimit`), each text on its
own; a filter MUST be trimmed of spaces, and one of spaces alone MUST be no
filter; each list MUST say how many it holds, how many match and, cut short,
how many are left out. The page MUST have a filter box, outside the content
a refresh swaps, that hides as it is typed the rows none of whose texts
`?filter=` matches holds it, which each row MUST carry joined by line feeds
(`data-match`), not the row's text, with plain JavaScript, and submits
`?filter=`. At a phone's width each row's cells MUST stack, each beside its
name, the name on the value's first line, also when the value's first label
wraps. `GET /v1/status?member=<id>` MUST answer the same as JSON
(`allocator.MemberView`). A member the allocator does not know MUST be
answered `404` as JSON, and the page and its fragment MUST answer `200`
saying so, the filter box hidden, so a view refreshing itself shows the
member gone; an empty `member` MUST be answered `400` on both. A follower
MUST NOT serve a member's targets: its view
names the leader and its JSON is `partial`, with the leader's address. A
member's view MUST link each probe job's name to the job's view. When the
member's last heartbeat said its static targets path, its view MUST link
its status page, `http://<address><path>/status`, beside its address, and
each static target it owns or keeps draining the series it serves of it,
`http://<address><path>?targets=<name>`; and no such link otherwise, nor
when the address would not be the URL's host alone (a `/`, an `@`, a `?`
in it). A heartbeat's `static_targets_path` other than a clean absolute
path of at most 256 bytes, not `/`, without `?`, `#`, `%`, `\`, spaces or
control characters, MUST be dropped and the heartbeat taken all the same:
the exporter takes a `--web.static-targets-path` of any length, and a
replica MUST NOT be kept out of the member list over a link. Each probe
job's view, `GET /?job=<name>`, MUST be framed, refreshed and filtered as a
member's view is: the job's collector, targets, their weight with the job's
weight or its `weight_label` (`job_weight`, `weight_label`), shard key, labels (one
written `""` left out), params, a param whose name reads as a credential's
(`redact.CredentialName`) as `<redacted>` and any other through
`redact.Text`, and discovery sources with their result and refresh
interval, a failing one's error on a line of its own; the members it
is routed among, linked to their views, with the targets of the job each
has, as the spread counts them, their weight and a bar, the most first; and
its targets by target, each shown as `fetch.DisplayTarget` shows it, with
the member `SD` routes it to, linked, the labels its source gave it but
those the job sets or takes away, and its weight, right-aligned. The page MUST leave out a target's source labels,
those whose names start with `__` (`__meta_…`), unless `?meta=1` asks for
them; a job with discovery sources MUST have a *Show source labels* box by
its filter that puts `?meta=1` in the URL, or takes it out, and refreshes
the content, so a refresh, which fetches the URL's fragment, keeps the
choice; a refresh waiting for another URL MUST be aborted for it and its
answer never swapped in, so the latest choice is the one shown, and a
refresh asked while one waits for the same URL MUST be left to that one. A
target MUST keep its line where it fits, its labels wrapping first.
`?filter=` MUST cut the targets to those whose target, member or a label
shown as `name=value` holds the text, before the first 1000, and a
row's `data-match`, which the box filters by as it is typed, MUST hold the
same, so a source label left out matches neither. `GET
/v1/status?job=<name>` MUST answer the same as JSON
(`allocator.JobView`), but with every label of a target, which its filter
matches; a job the probe targets file does not have MUST be
answered `404` as JSON and `200` saying so on the page and its fragment, the
filter box hidden; an empty `job` MUST be answered `400` on both; a follower
MUST name the leader and answer `partial`.
Each `discovered_targets` entry's row of the static targets table, and a
static source's Feeds cell, MUST link the entry's view, `GET
/?entry=<name>`, framed, refreshed and filtered as a job's view is: the
entry's targets, their weight, its shard key, labels (one written `""` left
out) and discovery sources with their result; the members of the member
list, linked, with the entry's targets each owns, as the spread counts them,
their weight and a bar, the most first; and its static targets, those whose last
scrape needs attention first and then by name,
each with that scrape's result, its target as `fetch.DisplayTarget` shows it, its collector, the
member that owns it, linked, its labels and its weight. `?filter=` MUST cut
the targets to those whose name, target, collector, a label as `name=value`,
result, error or member holds the text, before the first 1000, and a row's `data-match`
MUST hold the same. `GET /v1/status?entry=<name>` MUST answer the same as
JSON (`allocator.EntryView`); an entry the static target file does not have
MUST be answered `404` as JSON and `200` saying so on the page and its
fragment, the filter box hidden; an empty `entry` MUST be answered `400` on
both; a follower MUST name the leader and answer `partial`.
**Scrape results.** A heartbeat MUST say how the last scrapes of the
exporter's static targets went (`results`): the count of each result, and the
targets whose last scrape was no whole success, failed ones first, each with
its error as a probe's caller is told it, bounded to half of what the
allocator reads of a heartbeat, with how many are left out. The allocator MUST
hold what it keeps of them to that form, masking what reads as a credential.
The status page MUST show the count of each result over the members of the
list and the first 50 targets that need attention, each linking its
exporter's status page (`scrapes`), and a member's, an entry's and a rule's
view each target's result, those that need attention first. A target that its
member does not list MUST be shown as a success only when the member has its
current bundle in force and left nothing out, and else as `not reported`.
**Who reads a metric.** The sidebar of every allocator page MUST link,
under *Insights*, a page of its own, *Identify metric source*, `GET /?reads=`, with a form
that asks which targets a metric comes from, `GET /?reads=<metric>`, and
`GET /v1/status?reads=<metric>` as JSON (`allocator.ReadsView`), for the
collectors of every request type. The metric is found by the name it is
exported under (`transform.MetricSource`), and where a request type reads
several items a scrape, as metric types, also by an item's own name,
optionally narrowed by `part`. The answer MUST name each static and probe
target that reads it, by what of the collector's configuration, the member it
is on, linked with its status page, and its last result, or why the question
cannot be answered. Targets whose metrics' names only a scrape settles MUST be
told apart from those that surely read it, and a name the configuration rules
out for them MUST leave them out. The allocator MUST ask no target anything
for it. The JSON of an empty `reads` MUST be answered `400`; a follower MUST name the
leader and answer `partial`, and its sidebar MUST NOT have the *Insights*
group.
**Views.** While the configuration has a chained collector, or one of a
request type with a status page of its own, and this instance leads, every
page MUST link, under *Insights*, *Chained collectors* (`GET /?view=chains`) and the
request type's page (`GET /?view=<type>`), which show those of every member,
and `GET /v1/status?view=<name>` MUST answer the same as JSON
(`allocator.ViewStatus`), `404` for a view no collector has. A row MUST name
its exporter, rows of counts by project MUST be added up, and the members that
have told nothing yet MUST be named. Only then MUST a heartbeat's reply have
`views`, the digest of each part held of the member's; an exporter MUST answer
one with `POST /v1/views` (`allocapi.Views`): every part it has by name and
digest, and the content, gzip-compressed JSON, only of those whose digest
differs, and MUST post nothing when none does. A part MUST be at most 512 KiB
before it is compressed, rows beyond that being left out and counted. The
allocator MUST keep the parts compressed, in memory alone, drop those of a
member that goes or restarts, answer a malformed post `400` and one over 4 MiB
`413`, and mask in what it shows what reads as a credential. All take the token as the status page does. `docs/ALLOCATOR.md` MUST describe
the page, the member's view, the probe job's view, the JSON and how a browser gives the token, and
the chart README how to reach a pod's page and find the leader's.

**Metrics and health.** `/metrics` MUST expose `pue_allocator_members`,
`pue_allocator_targets{kind}`, `pue_allocator_assigned{member,kind}`,
`pue_allocator_targets_per_member{kind}` (the targets allocated to the
members, by kind, divided by the number of members; `0` with no member),
`pue_allocator_assigned_weight{member,kind}` (the weight of what
`pue_allocator_assigned` counts, a moved static target on its new owner
alone), `pue_allocator_member_capacity{member}`,
`pue_allocator_member_load_ratio{member}` (a member's static and probe
weight over its fair share), `pue_allocator_overloaded_members` (the members
whose weight is above the balance factor times their fair share because a
unit is too heavy for any member's room: still above it without their
lightest unit, or filled by one unit above it alone; a member above it by
less than its lightest unit, as whole units and bounds rounded down leave
one at a balance factor near 1, MUST NOT be counted, nor marked overloaded
in the status or on the status page),
`pue_allocator_weight_label_fallbacks_total{kind,owner,reason}`,
`pue_allocator_static_target_results{result}` (the static targets by the
result of their last scrape, as the heartbeats of the member list's exporters
told: `success`, `partial`, `failed`, `stale`, `backoff` or `not_scraped`,
each present, `0` included),
`pue_allocator_generation_info{member,generation}`,
`pue_allocator_reloads_total{result}`,
`pue_allocator_member_changes_total`,
`pue_allocator_members_refused_total`,
`pue_allocator_members_same_name`,
`pue_allocator_members_missing_request_types`,
`pue_allocator_members_other_version`, and for each discovery source, by
`kind`, `owner` and `source`, `pue_allocator_discovered_targets`,
`pue_allocator_discovery_refreshes_total{result}` and
`pue_allocator_discovery_last_success_timestamp_seconds`, and with
`--peers` `pue_allocator_peers` (the live instances, itself included),
`pue_allocator_peers_needed` (how many a leader needs),
`pue_allocator_peer_up{peer}` (`1` for each other address of the peers
that is live, `0` for one that is not),
`pue_allocator_is_leader`, `pue_allocator_leader{peer}` (the leader's
address, `self` while it leads without knowing its own),
`pue_allocator_leader_changes_total`, `pue_allocator_snapshot_age_seconds`
(since the instance last held what the leader's snapshot holds, having fetched
it, or the start before the first time; `0` while it leads) and `pue_allocator_peer_failures_total{request}` (`check` or
`snapshot`). The families' `HELP` texts, like the flags' help, MUST call an
allocator process an instance, never a copy, and every sample MUST stand
under its own family's `# TYPE` line. `/health` MUST answer `200`; `/ready`
`200` once the inputs are loaded and `503` from the first `SIGTERM` or
`SIGINT`, which MUST also end every long poll before the server shuts down.
The allocator's `--healthcheck` MUST ask its own `/ready`, or `/health` with
`--healthcheck=health`, as the exporter's does (§ 30), with the same code.

### 42.14e Allocator mode

With `--allocator.url`, the exporter MUST take its configuration, collector
files and static targets from the target allocator rather than from files of
its own (allocator mode), as the bundle of files the allocator serves it
(`internal/allocapi`). `--allocator.url` MUST be an `http://` URL with a
host and no user, query or fragment. `--allocator.cache-dir` MUST be given
with it. `--allocator.url` together with `--config.file` or
`--static-targets.file` given explicitly, and an `--allocator.` flag without
`--allocator.url`, MUST be command-line errors (exit status `2`) naming the
flags, at a start and with `--dry-run` alike. `--allocator.member` MUST
default to the host name, and `--allocator.advertise` to the
`--web.listen-address` host when it is one address that is neither loopback
nor unspecified, else to the host's first address that is neither loopback
nor link-local, IPv4 before IPv6, with the listen port; an
`--allocator.advertise` that is not `host:port` MUST be refused, and an IPv6
address written without brackets before the port, as a pod's IP is in
`$(POD_IP):8080`, MUST be taken as that address.
`--allocator.capacity` MUST default to 1, MUST be refused as a command-line
error outside `0.1` to `100` or with more than three decimals, and MUST be
said as `capacity` in every heartbeat. The
`--allocator.member` name MUST be the value of `otlp.exporter_instance` that
the bundle's configuration leaves out (§ 42.1).

The exporter MUST heartbeat (`POST /v1/heartbeat`, an `allocapi.Heartbeat`)
at once, every heartbeat interval, and at once after each bundle it
put in force or refused, to every address the URL's host resolves to, each at
the URL's port with the URL's host as its `Host` header, or to the host alone
when it is an IP address. Each address MUST be heartbeated on a schedule
of its own, so an instance that is slow to answer or hangs delays no heartbeat
to another; a heartbeat to one address, and the lookup of the addresses,
made at once and every heartbeat interval, MUST be given up on after 5
seconds or the heartbeat interval, whichever is shorter, and a lookup that
fails MUST keep the addresses it resolved to last. A heartbeat MUST carry the member, the advertised
address, its `--web.static-targets-path` as `static_targets_path`, the generation in force (empty before the first), the last refused
generation with its error until a later bundle is put in force,
`shutting_down` from the first `SIGTERM` or `SIGINT` on, the `instance`, a
random name made once at the exporter's start, the `sequence`, 1 for the
process's first heartbeat and one more for each heartbeat built after it, so
that a heartbeat given up on and arriving late is known for an old one, and
`interval_seconds`, once a reply has said a `heartbeat_interval_seconds`
other than 0, and MUST leave `interval_seconds` out before. `interval_seconds`
MUST be the longest of the intervals the last answer of each instance of
the allocator said, each brought within `1s` and `2m`, an instance being
the reply's `instance`, or the address answered at for a reply without
one; an instance's MUST be kept while heartbeats to its address fail, and
dropped when its address no longer resolves or its last answer is the
member TTL (`allocapi.MemberTTL`) of the longest of them, or of the
interval in force when that is longer, old; when none of them says one, it
MUST stay as it is. When it grows to an interval longer than any it was
before, the first time it is set included, a heartbeat MUST be sent to
every address at once, not at the next turn of the interval; when it grows
to one it was before, the same MUST happen only when the last time was at
least an interval ago, and when it shrinks it MUST wait for the next turn.
On the shutdown signal the
exporter MUST send one at once, bounded by 2 seconds, before
`--web.shutdown-delay` begins. Heartbeats to an address MUST be sent one at a time, each
built once the one before to it is back, so no heartbeat without `shutting_down`
can reach the allocator after the one with it: a heartbeat on its way at
the signal MUST be waited for, within the 2 seconds, and when it is not
back by then the heartbeat with `shutting_down` MUST follow as soon as it
is. From the shutdown signal on the exporter MUST NOT put another bundle in
force, one asked for before included, and MUST NOT count or log the request it
gives up as a failure, so it scrapes and serves its last share until
`--web.shutdown-delay` has passed. With `--allocator.token-file`, every request
MUST carry `Authorization: Bearer <token>`, the file read again for each.
A failure repeated at every try MUST be logged once, for each stage and,
for a heartbeat, for each address, until the text it is recognised by
(`model.SameFailureText`, without the local port a lookup or a connection
was made from) changes or the failure ends; each failure MUST be counted.

The heartbeat interval MUST be `allocapi.DefaultHeartbeatInterval`, 10
seconds, at the start, and the exporter MUST NOT have a setting of it. Of
the instances, as for `interval_seconds`, not dropped, whose last answer
came without error and with no heartbeat to its address failing since,
those whose reply said a `heartbeat_interval_seconds` other than 0 MUST make
the interval the shortest of them, each first brought within `1s` and `2m` (one
below, a negative one included, taken as `1s`, one above as `2m`), and the
next heartbeat to every address MUST follow that interval after the last
one to it, and the next lookup of the addresses that interval after the
last lookup ended, at once when that is past; when none says one, because every instance failed or none sends the
field, the interval MUST stay as it is. A change of the interval MUST be
logged, and only a change: instances answering one address in turn with
different intervals change nothing while each keeps its say.

The exporter MUST ask for its bundle with `GET
/v1/bundle?member=<member>&wait=30s`, with `If-None-Match: "<generation>"`
naming the last generation it fetched (put in force or refused), quoted as an
entity tag, and MUST take a `304`, or a bundle of that generation or of the
one in force, as no change. A `503` with a `Retry-After` of seconds, the
allocator's answer while it has no member list, MUST NOT be counted or logged
as a failure: the next request MUST follow after `Retry-After`, at least 1
second and at most 30, or sooner when a heartbeat reply names a generation
other than the last fetched. Which generation was last fetched MUST be read
when the heartbeat's replies are in, not when it was sent: a reply naming a
bundle fetched while it was on its way MUST NOT cut any wait short. A failed request or write MUST be tried again
after a wait doubling from 1 second to 30, which a heartbeat reply MUST NOT
cut short, so a failure that persists does not fetch the whole bundle at
every heartbeat; an answer without a change
that came within 1 second MUST wait 1 second before the next request, or
less when a heartbeat reply names a generation other than the last fetched,
so the exporter never asks as fast as the allocator answers.

A new bundle MUST be refused, before anything is written, when
`allocapi.CheckFiles` refuses it (a path that is not relative, leaves the
bundle's directory, or names a file that another path's whole leading
components also name, as `a` and `a/b` do, which no directory can hold; or
no `config.yaml`), when its generation is not
`allocapi.Generation` of its files, or when a top-level name begins with
`..`. Otherwise it MUST be written into a new directory of the cache
directory, files `0600` and directories `0700`, and checked there as a
reload would check it, the configuration and the static target file
together; a bundle that fails MUST be refused, its directory removed and the
files in force kept. A bundle that passes MUST be put in place by replacing
one symbolic link, `..data`, through which the cache directory's top-level
names link, under the configuration manager's reload lock and followed by a
reload of both files with the trigger `allocator` under the same lock, so no
reader opening a file through the cache directory finds files of two
generations, and no reload reads them half replaced. When that reload is
refused nonetheless, the previous files MUST be put back and reloaded, and
the bundle refused. When putting them back fails, the bundle MUST be counted
as a failure to write, neither refused nor taken as fetched, and tried
again, and before the next bundle is written the files in force MUST be put
back, and reloaded, under the reload lock. The other generations'
directories MUST be removed once a bundle is in force, and a refused
bundle's at once, but the directory `..data` names MUST never be removed
nor written again. With no generation in force, a bundle of the generation
`..data` names whose directory holds its files, as a cached bundle that did
not load at startup is when the allocator sends it again, MUST be checked
and reloaded in that directory, unwritten, so `config.yaml` stays readable
throughout and a refusal leaves the directory and `..data` as they were.
Every file MUST be synced before its directory, every directory of a
generation after the files and directories in it and before the swap, and
the cache directory after the new links are made, before `..data` is
replaced, and again after it is, so a restart after a crash finds the
generation before or the whole new one. A refused bundle MUST NOT be
fetched again until the allocator serves another generation. When that is
the generation in force, nothing MUST be written or reloaded, the refusal
MUST leave the heartbeats at once, and the next bundle request MUST name
the generation in force, so the allocator holds the request until it has
another bundle.

The manager MUST read `<cache-dir>/config.yaml` and
`<cache-dir>/static-targets.yaml` with the loader of file mode, so the
`--config.expand-env`, `--static-targets.expand-env` and `--config.watch-interval`
flags apply; an absent static target file MUST be a file without targets. At
startup, a bundle the exporter installed in the cache directory that loads
MUST be put in force at once, ready, whether or not the allocator answers.
Only a bundle the exporter installed is one: `..data` linking to
`..gen-<generation>`, whose files are a bundle of that generation, with each
of its top-level names linking through `..data`. Before anything reads the
cache directory, the other generations' directories and `..tmp-link`, left
by a write a crash or a kill cut short, MUST be removed, and without an
installed bundle also `..data`, the links through it, and `config.yaml` and
`static-targets.yaml`, such as files put there by hand; with one, a
`config.yaml` or `static-targets.yaml` that does not link through `..data`.
Other files MUST be left alone. Without an installed bundle, or with one
that does not load (logged as a warning), the exporter MUST hold an empty
configuration: `/health` MUST answer, `/ready` MUST answer `503` with `not
ready: no configuration yet: waiting for the allocator`, every other
endpoint — `/probe`, the self-metrics, the static targets endpoint, the
landing and collectors pages, the debug runs, and `/-/reload` —
MUST answer `503` with `no configuration yet: waiting for the allocator at
<url>` before anything else, whatever the method, since `web.basic_auth`
comes with the bundle and none of them MUST be served without the
credential the bundle may ask for; and no reload status (§ 22.0b) MUST be
reported until a configuration is in force. Only a reload that puts a configuration in force
MUST end that state. `--dry-run` with `--allocator.url` MUST check the
bundle in the cache directory, fail when there is none, fail a `config.yaml`
there that is not an installed bundle, and change nothing. On shutdown the
exporter MUST stop the allocator client once the probes have finished, and
wait for it, so a bundle being written is put in force or refused before
the process exits.

The exporter in allocator mode MUST expose, from its start:

```text
http_exporter_allocator_generation_info{generation}     gauge
http_exporter_allocator_last_sync_timestamp_seconds     gauge
http_exporter_allocator_sync_errors_total{stage}        counter
http_exporter_allocator_bundle_refused_total            counter
http_exporter_allocator_missing_request_type{request_type} gauge
http_exporter_allocator_required_version{version}       gauge
```

`generation_info` MUST be 1 for the generation of the bundle whose
configuration is in force, absent before the first: the generation MUST be
stored with the configuration, in the same step that puts it in force, so
from the moment a bundle's configuration answers probes and makes the
exporter ready the series names its generation, a refused bundle's never,
and a bundle put in force at startup from the cache directory names its
generation from the start. A heartbeat MUST name that generation too, the
one whose configuration answers probes when the heartbeat is made, and not
the one the client last finished putting in force: a reload returns to the
client a while after its configuration is in force, and a heartbeat made
in that while, as the one a shutdown sends at once, MUST NOT name the
generation before it, or none. The timestamp MUST be the last answer to a bundle request, 0 before
one; `stage` MUST be `heartbeat` (one per address a heartbeat failed for),
`fetch` or `write`, each from zero. An exporter outside allocator mode MUST
have none of them.

### 42.14f Discovery rules

The discovery rules MUST be built in only under the `discovery_rules` build
tag (`sh tools/request-type-tags.sh '' '' '' discovery_rules`,
`make build DISCOVERY_RULES=1`, the Dockerfile's `DISCOVERY_RULES`). A
build without it MUST refuse `observers` and a `discovered_targets` entry
or probe job with any of `observers`, `match`, `when` and
`from_annotations`, naming the tag; an inline
`discovered_targets` entry MUST be read as ever.

**Observers.** `observers` MUST be a top-level list of the static target
file and the probe targets file, each observer with a `name`, unique across
both files, and exactly one of `kubernetes`, `dns_sd`, `file_sd` and
`http_sd`, with that source's keys, `max_endpoints` in place of
`max_targets`. A `kubernetes` observer MUST take `role`: `pod`,
`endpointslice` (the default), `service` or `node`, and no `port`;
`address_type` MUST be the `endpointslice` role's alone. An observer that
no rule names MUST be refused. A `kubernetes` observer MUST list, never
watch, with `list` on its role's objects alone. An observer that sets no
`refresh_interval` MUST be asked every 10 seconds, unless
`--discovery.refresh-interval` sets the default.

**Endpoints.** An endpoint MUST have a `type`, a `key` that stays the same
while the endpoint does, and its observer, and the fields of its type
(docs/DISCOVERY-RULES.md#endpoints): a field without a value MUST be absent,
not empty, and an IPv6 host MUST be in brackets in `address`. A pod's key
MUST hold its UID. An observer's endpoints MUST be sorted by key, and one
not ready MUST be left out without `include_not_ready`.

**Rules.** A `discovered_targets` entry or a probe job with any of
`observers`, `match`, `when` and `from_annotations` MUST be a rule, which
MUST have `observers` and exactly one of `match`, `when` and
`from_annotations`. A probe job rule named as a static target file's rule
MUST be refused.
`match` MUST map field paths to a value, `~` and an RE2 expression anchored
to the whole value, a list of these, or a mapping of a map's keys; an
endpoint without a field MUST NOT match it. `when` MUST be a jq program
compiled at load, the endpoint matching when its first value is `true`; it
MUST be refused when it names `now`, `env`, `$ENV`, `input`, `inputs`,
`$__loc__`, `debug`, `stderr`, `input_filename`, `input_line_number`, a
function of the clock or a date, or imports a module, and each run MUST be
bounded in time and in the size of a value. A path or a placeholder that
reads a field no endpoint of the rule's observers has MUST be refused at
load, and so MUST a regular expression that does not compile.
`target_template` (`{{endpoint.address}}` by default), the values of
`labels` and `params`, and a static target's `request` strings MUST take
`{{endpoint.<path>}}` and `{{endpoint.<path>:-<default>}}`, filled in one
pass, and no other key MUST; a filter MUST be refused. An absent field
without a default MUST make no target (`unfilled`), and a target the checks
refuse none (`refused`). `labels_from_endpoint` MUST add `namespace`, `pod`,
`container`, `node` and `service` under the rule's own labels. `exclusive`
MUST take the endpoints the rule matches from every later rule, the static
target file's rules in file order before the probe targets file's.
`max_targets` MUST bound a rule's targets, `--discovery.max-targets` by
default, the rest skipped (`over_bound`). Each rule MUST be checked at load
with a sample endpoint of each type its observers find, `192.0.2.1:9100`,
or `svc.ns.svc:9100` for a service, the target it makes passing the checks
of a written target.

**Annotations.** `from_annotations: {prefix, collectors}` MUST read pod and
service endpoints alone: `<prefix>scrape: "true"` and `<prefix>collector`,
one of `collectors`, MUST be required, and a pod's `<prefix>port` MUST be a
port it declares; `<prefix>interval`, `<prefix>param.<name>` and an `http`
collector's `<prefix>path` MAY be given. The target MUST be the endpoint's
own host and port; annotations MUST NOT set a URL, a host, credentials or
labels, and any other annotation under the prefix MUST make no target and
count as the rule's error. The exporter alone MUST refuse it.

**Targets.** A target MUST be named `<rule>_` and its key escaped
(`discovery.Name`); a name another target has MUST make no target
(`name_clash`). A changed field MUST keep the name. A new endpoint MUST make
a target from the observer's answer that has it, and one no longer found or
matched MUST take it away at once; each change MUST be logged, and MUST NOT
count as a reload. A failed observer MUST keep its last good answer, and a
rule's failure on an endpoint MUST affect that endpoint alone. A reload that
changes only the rules MUST evaluate them again without asking an observer.

**The allocator.** Only the leader MUST ask the observers. Its snapshot MUST
carry each observer's endpoint documents in key order, of a format version;
an instance taking a snapshot of another version's format MUST keep what it
holds, log it once and show it. Every instance MUST evaluate the rules
itself, so that the same snapshot and files give byte-equal bundles,
generations and `/v1/sd` answers. `shard_key: endpoint` MUST allocate by the
endpoint's key without its port, and `weight_template` MUST give a target's
weight, a value that is no number above 0 falling back to the rule's.
Shares MUST hold plain static targets, without observers, rule keys or
placeholders. A probe job rule's targets MUST each carry its own
`__param_collector` and parameters.

**The exporter.** The exporter MUST take `dns_sd`, `file_sd`, `http_sd` and
`kubernetes` observers and rules of `match`, `when` or `from_annotations`,
and leave `shard_key` and `weight_template` out. It reads its rules before
it has the configuration they are checked against: it MUST check each
rule's sample targets, and the collectors `from_annotations` names, against
the configuration as an inline entry's sample is, and MUST make an
annotation's target by the request type of its collector in force.

**Status and metrics.** The allocator's status page and `/v1/status` MUST
list the rules, each linking its observers, and its observers among the
sources, each naming the rules that read it (`read_by`) and marking one
kept over a snapshot of another format, and what the inputs in force left
out (`left_out`), naming a failing source at the page's top; a rule's view,
and a probe job rule's, MUST give its status (`rule_status`) and a form
that explains a match in place, on the view with `&endpoint=<key>`;
`?rule=<name>` MUST be a static rule's view as an entry's is, and
`/v1/status?rule=<name>&endpoint=<key>` MUST explain one as JSON. The
exporter's status page MUST list its observers, among its sources, and
rules and explain one in place under its form (`?rule=&endpoint=`), and as
JSON with `&format=json`. An explanation or a
rule's error MUST withhold the value of a map key whose name reads as a
credential, and mask what reads as a credential in any other value.
`http_exporter_observer_endpoints` MUST count the endpoints by their type. The
allocator MUST serve `pue_allocator_observer_endpoints{observer,type}`,
`pue_allocator_observer_refreshes_total{observer,result}`,
`pue_allocator_observer_last_success_timestamp_seconds{observer}`,
`pue_allocator_rule_endpoints_matched{rule}`,
`pue_allocator_rule_targets{rule}`,
`pue_allocator_rule_endpoints_skipped{rule,reason}` (`unfilled`, `refused`,
`over_bound`, `name_clash`, `exclusive`) and
`pue_allocator_rule_errors_total{rule}`, and the exporter the same families
under `http_exporter_`. The schemas a build with the tag prints MUST
describe the rules' keys; the committed ones MUST be the default build's.
