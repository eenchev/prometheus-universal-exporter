# Exporter Specification — Errors, Limits and Self-Metrics

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

# 19. Missing keys and error handling

Error behavior MUST be explicit and configurable.

Recommended collector configuration:

```yaml
error_handling:
  on_fetch_error: fail
  on_decode_error: fail
  on_transform_error: fail
  allow_missing_keys: false
```

The policies MUST be:

```text
fail     fail the probe at that stage
log      carry on and log the failure at warning level
ignore   carry on, logging the failure only at debug level
```

The policies MUST apply alike to a probe and to a static target's scrape
(§ 42.14). A probe carrying on MUST be answered exactly as a probe whose trip
went through whole and produced no series is answered, by the same writer:
`200` with an empty exposition in the format the request asks for (§ 21) —
the text format's `Content-Type`, or the OpenMetrics one of the version asked
for and `# EOF` — with `X-Content-Type-Options: nosniff` and `Vary: Accept`,
compressed as any answer of `/probe` is (§ 23), and to `HEAD` the same
headers. An exposition is identified by its `Content-Type`: the answer MUST
NOT be sent without one, or as OpenMetrics without `# EOF`. That MUST hold
for every stage the policies cover, under `log` and `ignore` alike, and
probes sharing the trip (§ 42.13a) MUST each get the format they asked for.
While the collector sets `cache.stale_if_error` the answer MUST hold the two
freshness gauges every answer of the collector has (§ 42.13.1),
`http_exporter_result_stale` 0 and `http_exporter_result_age_seconds` 0, and
nothing else. A trip that carried on is no result: it MUST NOT be stored in
the response cache, where an earlier result MUST stay as it was, and MUST NOT
be queued for OTLP; and it is no failure: it MUST NOT be answered with a
stale result, the failed stage MUST be counted in the self-metrics as under
`fail`, and the probe MUST count in `http_exporter_scrape_success_total`,
unless the collector sets `report_failures`, which makes such a probe a
failure (§ 19.5). A
debug probe (§ 42.17) MUST report the stage as failed and carried on past,
and that a probe would have been answered `200` with no series of the
collector's. A
static target scrape carrying on produces `http_exporter_target_up` 1 and no
collector metrics — its health series alone, without the freshness gauges —
counts as a success, and is logged at warning level under
`log` as `static target stage failed; continuing` — through the failure log
(§ 25.1), and without logging the target as recovered, since the stage still
failed. A metric rule with `error_mode: fail` (§ 18.1) MUST fail the scrape of
either whatever `on_transform_error` says. Failing to read target credentials,
the concurrency limit (§ 42.13b) and validation of the result are not stages
these policies cover, and always fail.

`on_fetch_error` MUST govern failing to obtain the response, whatever the
request type (§ 5.1): for `http` a transport failure or a non-success status,
for `localfile` a file that cannot be read. It is named for the stage rather
than for one type, so it reads the same on every collector.

This is the vocabulary `error_mode` uses (§ 18.1). The value MUST be written
in lower case and without blanks around it, as the schemas take it; anything
else, `LOG` and ` log ` included, MUST be rejected naming the collector, the
key and the accepted values.

### 19.1 Distinguish failure types

These MUST be treated as different classes:

1. HTTP failure
2. HTTP non-success status
3. Response-size limit exceeded
4. Decode/parse failure
5. Transform failure
6. Missing key/field
7. Metric validation failure
8. Cardinality/limit failure
9. Python execution failure

These classes that have self-metrics of their own — a response over the size
limit (`http_exporter_series_limit_exceeded_total`), a value the response did
not contain (`http_exporter_missing_keys_total`) and a Python failure
(`http_exporter_script_errors_total`) — MUST be told apart by the kind of the
error, set where the error is made and read with `errors.Is`, and never by
searching the error's text: an error that merely mentions "missing", "response
size" or "python" MUST NOT raise those counters, and rewording a message MUST
NOT stop one being counted. A value the response did not contain is any
required value a rule could not find: a jq or yq value, a CSV column, a CSV
response without a row, a regex that matched no text, an XPath or CSS selector
that matched no nodes, a prometheus rule that matched no metric, and an
`items` expression that selected nothing.

### 19.2 Missing keys

With:

```yaml
allow_missing_keys: false
```

accessing an absent field required by a metric SHOULD cause that metric or scrape to fail according to the selected error policy. For a declared metric that policy is the rule's `error_mode` (§ 18.1): `ignore` and `log` omit the metric, and `fail` fails the scrape.

With:

```yaml
allow_missing_keys: true
```

missing optional fields SHOULD result in omitted metrics rather than an entire scrape failure.

### 19.3 Per-metric requiredness

Support or plan to support:

```yaml
metrics:
  - name: important_metric
    required: true

  - name: optional_metric
    required: false
```

This overrides collector defaults where appropriate. A metric that is not
required is never a failure when its value is absent, so its `error_mode` does
not apply; `required` decides whether an absent value is a failure at all, and
`error_mode` decides what a failure does.

Neither setting makes anything else a missing value: a body the decoder
cannot read MUST still be a decode error with `allow_missing_keys: true`, and
a value that is present but invalid — text that is not a number, a label
that is an object or an array — MUST still be the rule's error, by its
`error_mode` (§ 18.1), never an absent value left out without one. The one
exception is § 11's: an XPath expression that computes a value, whose
string that is not a number is the rule's missing value.

### 19.4 What a failed probe's caller is answered

Whoever may call `/probe` may name the target and the collector's request
parameters, so what the target answered MUST NOT reach a failed probe's
answer. The answer — the text after `collector <name> <stage> failed: `, and
`error` in the JSON object of a rule under `fail` — MUST be the failure's
text as a probe's caller is told it (`model.CallerText`):

- every value of the answer a failure quotes (`model.Quoted`, `Bare`,
  `Shown` and `ShownAs` in an error made by `model.Errorf`) MUST be
  replaced by `[withheld; in the exporter's log]`, the rest of the text as
  it reads; a value may name what the caller is told of it instead
  (`QuotedValue.ForCaller`);
- an error marked as the operator's (`model.WithOperatorDetail`) MUST be
  replaced by the text it gives the caller, wherever it is in the chain;
- when a wrapper rewrote the text of an error that has something to
  withhold, so that its text is not found in the whole, the answer MUST be
  `what failed is in the exporter's log`, not the rewritten text.

These MUST be withheld so: an XML syntax error's names and entities (each
form `xmlcut.go` reads, its words kept), a TOML parser message that quotes a
token, a jq program's error on the answer (`the jq program failed on the
answer: [withheld; in the exporter's log]`), the start of a Graphite
server's answer that is not render JSON (not that it is empty), a `tcp`
server's greeting that its collector's `greeting` does not match, or that
the server cut short, and what Go's
HTTP client quotes of an answer that is no HTTP (`malformed HTTP response`,
`malformed HTTP status code`, `malformed HTTP version` and the `malformed
MIME header` forms, the text after Go's words withheld), for a target's
request and a login's. A Python script's error MUST be answered as the
exception's type, ` at line <n> of the script` for the innermost frame of
the script when there is one, and `; the rest is in the exporter's log`, and
as `[withheld; in the exporter's log]` when its exception's line names no
type; what a worker wrote to stderr MUST be withheld, its error answered
with `; what it wrote to stderr is in the exporter's log` (or `what it had
written`, of a start that was stopped). An error over `model.MaxFailureBytes`
MUST keep what the caller is told of it when it is cut (§ 25), cut to the
same bound. The names of valid series are not values of the answer the
failure withholds: a successful probe answers them.

The addresses of the exporter's side of the network MUST be withheld from
the caller of any request type's failed fetch, read from the errors' types
as the failure log reads them (§ 25): the address a connection was made
from (`*net.OpError`'s `Source`), the whole of what a connection to a proxy
failed with (a `proxyconnect` error: the proxy's address, the name it is
reached by, its certificate), the whole of a SOCKS proxy's failure (a
`socks connect` error: the proxy's address, written where the source's
would be, and what its handshake said, told as `socks connect tcp:
[withheld; in the exporter's log]`), what a proxy said in refusing a tunnel (§
42.15b), the path of the Unix socket a request went to (a `*net.OpError` of a
`unix` network's `Addr`, § 42.15b), the name server a lookup asked (`*net.DNSError`'s `Server`), and the source
address in a resolver's exchange or a gRPC status as those write it. The
address the connection went to MUST stay. An error that rewrites the text
of the one it wraps, as the redaction of URLs does, MUST tell the caller
the wrapped error's caller text rewritten alike (`model.TextRewriter`).

The exporter's log, a debug probe's report and, with `web.ui.debug: full`,
the status page MUST show each failure whole.

### 19.5 Failed probes reported as series

A collector MAY set `report_failures: true`, a key of the collector beside
`error_handling`, `cache` and `failure_backoff`, `false` when left out. Every
probe of such a collector that its target was asked for, or answered for from
the response cache, MUST be answered `200` with an exposition, in the format
the request asks for (§ 21), and never `502`. Its answer MUST hold, after the
collector's own series, the gauges `http_exporter_probe_success`, `1` when the
probe succeeded and `0` when it failed, and
`http_exporter_probe_elapsed_seconds`, the probe's own duration, from its
request to its answer being ready, the duration its
`http_exporter_probe_duration_seconds{kind="probe"}` observation is; and, on
a failure alone, `http_exporter_probe_failed_stage{stage}` `1`, naming the
stage the failure is counted and logged in: `http` (whatever failed in reaching
an `http` target, its name, its connection or its TLS handshake),
`http_status`, `decode`, `transform`, `validation`, `metric` (a rule with
`error_mode: fail`), a request type's own fetch stage (`dns`, `tls`,
`file`, `grpc` and the others, § 5.1), or `panic` (a probe whose trip
panicked, in whatever stage, § 6.1a). The probe series MUST carry no label but
`stage`, and nothing of the failure's text: what a failed probe's caller is
told (§ 19.4) MUST NOT be answered at all. A failed probe MUST answer no
series of the collector's and no freshness gauges (§ 42.13.1).

A probe MUST be a failure to the series exactly when it is one of these:

- a stage under `fail` failed, a rule under `error_mode: fail` failed,
  `failure_backoff` kept the trip from the target (its fetch stage), or the
  trip panicked (`panic`): success MUST be `0` whenever the self-metrics
  count the probe failed, whether or not a stage's error failed it;
- a stage failed and `error_handling` carried on past it (`log`,
  `ignore`): the answer MUST hold what a probe carrying on holds (§ 19) and
  success `0` with the stage, and the probe MUST be a failure wherever the
  exporter counts or records it, as any failure below is: no count in
  `http_exporter_scrape_success_total`, `failed` with its error on the
  status page, answered with the last good result under
  `cache.stale_if_error`, and a failed probe's trace (§ 42.1c), whose
  `error.type` MUST be the stage, under the `errors` sampling. It MUST be
  logged as its policy says, at warning level under `log` and not above
  debug under `ignore`, and MUST NOT be cached or queued for OTLP. A rule
  under `error_mode` `log` or `ignore` that misses its value fails no stage,
  and the probe MUST stay a success;
- `cache.stale_if_error` answered the last good result in place of a failed
  trip: the stale series and freshness gauges MUST be answered with success
  `0` and the stage of the trip's failure.

A probe answered from the response cache MUST be a success. A probe the
target policy refused (`403`), one the concurrency limit turned away (`503`),
one whose caller went away and a mistake of the caller's (`400`) MUST be
answered as without the key. A failure MUST be
logged, counted in the self-metrics, kept from the response cache and from
the OTLP export, and recorded on the status page as without the key; the
status page MUST give its status as `200` and its series as those answered.
A failed probe's trace (§ 42.1c) MUST give `http.response.status_code`
`200` and, as its `error.type`, the stage that failed, never the status
the probe would have been answered without the key; a stale result
standing in keeps `stale`, and a probe `failure_backoff` kept from the
target `backoff`, as without the key.
The response cache MUST keep, and the OTLP export (§ 42.1) MUST export, the
collector's series alone, never the probe series; probes sharing a trip (§
42.13a) MUST each answer their own duration from the one result, which MUST
NOT be changed. A debug probe (§ 42.17) MUST say that a probe would have
answered `200` with the probe series, and show them; where the last good
result stands in for the failure, it MUST say that the probe would have
answered that result, its age and its being stale, with success `0` and the
stage, not the failure's own answer. Static targets MUST NOT be changed by
the key: a static target's scrape has `http_exporter_target_up` (§ 42.14).

A rule, or a derived family that is not hidden (§ 18.1), of a collector with
`report_failures` exported under one of the three names, after
`metrics_prefix` and `name_escaping`, MUST be refused at load, naming the
collector, the metric and the name; a series of one of the names a Python
script or a `prometheus` transform makes on the scrape MUST fail the
`validation` stage, as a freshness gauge's name does (§ 42.13.1). A collector
without the key MUST take such names as before.

---

# 20. Resource and cardinality limits

The exporter MUST have configurable safety limits.

At minimum:

```yaml
limits:
  max_response_bytes: 10485760
  max_metrics: 10000
  max_series_per_metric: 0      # unbounded
  max_document_nodes: 0         # unbounded
  max_labels_per_metric: 20
  max_label_value_length: 500
  max_metric_name_length: 200
  max_label_name_length: 200
  script_timeout: 100ms
  max_cache_entries: 1000
  max_expression_memory: 256MiB
```

The response a collector reads MUST be bounded by `limits.max_response_bytes`,
10 MiB when it is not set, the only key that sets it; a negative value
MUST be refused, and so MUST a value from 1 to 1023 bytes, naming the
collector, the key, the value and the least, 1KiB: a size without a unit is a
number of bytes, and a limit under a kibibyte is one whose unit was left out
(`max_response_bytes: 10` for 10 MiB), which fails every scrape. The bound MUST be held to one byte under the largest 64-bit
number, for every request type, so that the largest value that can be written
reads the whole answer rather than none of it. An HTTP answer whose `Content-Length` is over the bound MUST
be refused before its body is read, the error giving that size; one without
it MUST be refused once reading passes the bound, and the error MUST NOT give
a size it does not know. A `HEAD` answer's `Content-Length` MUST NOT be held
against it. The bound MUST count the answer decompressed: `Accept-Encoding`
is the exporter's own, so one in a collector's or a static target's
`request.headers` MUST be refused at load, and one the probe carries MUST NOT
be forwarded; listed in `forward_headers`, it MUST be refused at load
(§ 42.4).

An answer without a `Content-Length`, a chunked or a compressed one, SHOULD
be read into a buffer the size of the last such answer of the same collector
and target, with an eighth more, rather than into buffers grown as it comes.
That size is a hint only: an answer longer than it MUST be read whole within
the bound and one shorter MUST be the bytes that came. The hints MUST take a
bounded amount of memory whatever targets are probed, MUST NOT make a first
buffer of more than 4 MiB or the bound, and an answer much shorter than its
buffer MUST NOT keep the buffer: the response, which the cache may hold,
holds little more than its body. A `HEAD` answer and one whose
`Content-Length` is 0 have no body, and MUST be read without the hint; an
empty body MUST leave the hint as it was.

A probe's cache and coalescing key MUST write the length of every list before
it — the query's parameters, each parameter's values, the headers and each
header's values — so where one list ends and the next begins is part of the
key, and MUST treat header names without regard to case.

A trip cancelled because every probe waiting for it went away MUST NOT be
reported as a failure of the target: nothing logged, no stale answer counted
or queued for OTLP. One cancelled while its transform ran MUST NOT be counted
as a failed transform either — in `http_exporter_transform_errors_total`,
`http_exporter_missing_keys_total`, `http_exporter_script_errors_total` or
against the rule it was at — since the error that ended the transform is the
cancellation; what the trip had done by then, its request and its decode,
MUST stay counted.

`max_series_per_metric`, when above 0, MUST bound the series of one metric
name, as the rules, or a prometheus transform's `rename`, name them before
`metrics_prefix`, counted as `max_metrics` counts them: a scrape that makes
one past it MUST stop there and fail as `max_metrics` fails, with `metric
"X" has N series, more than limits.max_series_per_metric M`.

`max_document_nodes`, when above 0, MUST bound the values a decoded
document holds: objects, arrays and scalars of JSON, NDJSON, protobuf's
JSON, YAML, TOML, INI, logfmt and influx; nodes and attributes of XML and
HTML, the declaration the XML parser adds and the document among them; and
the cells of CSV's rows, its header not counted. The json decoder MUST count
each value before it makes it and stop at the first past the limit, also
when it reads a body to detect its format; the others MAY count the parsed
document before any rule reads it. A document past it MUST fail the scrape
in the `decode` stage as a limit exceeded, counted in
`http_exporter_series_limit_exceeded_total`, with `the document holds more
than M values, its limits.max_document_nodes; raise the limit, or ask the
target for less`.

`max_metrics` MUST bound the memory of a scrape as well as its size: every
transform MUST stop at the first series past it, and the prometheus decoder
at the first series its transform would pass on past it (§ 14.1), rather
than build every series the response describes and count them afterwards.
The error MUST read `metric count N exceeds limit M`, as the count afterwards
reads, where N is then M+1, followed, when a transform's rules or derived
entries made the series, by `; metric "X" made K of them, the most`, naming
the metric name with the most of the counted series, the one past the limit
among them, the first by name of those with as many; it MUST be the scrape's `validation` stage failure,
counted in `http_exporter_series_limit_exceeded_total`, whatever
`error_handling` says. The limit MUST travel with the transform's context,
spanning every rule of the collector, not in a global. A regex rule MUST ask
for at most one more match than the limit has room for, and for more only
when matches made no series; a jq `items` expression's items MUST be taken
as the program produces them, and so MUST the values of a jq rule without
`items`, which MUST make the labels of a series when it makes the series and
of no value it does not keep, and MUST fail with the same error as one with
`items`. A value that makes no series MUST take no room. A jq rule without
`items` that fails as a whole after it made series — its program failing part
of the way, a label's values not pairing — MUST drop them and give their room
back, as a rule with `items` does. Room made for the series of a jq rule
whose `items` are counted beforehand SHOULD be made once for it and the
rules after it over the same `items`, and MUST NOT be more than the limit
leaves. A python transform's answer is bounded by
`max_output_bytes`, and its metrics MUST be counted before they are read.

The room is held by the series a scrape keeps, and by nothing else once a
rule has ended: when a transform ends, the series counted MUST be those it
returns, whatever its rules carried on without and whichever of them failed
as a whole, and a rule MUST find all the room that the series kept before
it leave. This holds for the prometheus decoder too, which MUST NOT count a
series its transform may carry on without (§ 14.1). While a rule runs, the
series it has made count: a rule that makes more than the limit has room
for MUST end the scrape with the limit's error at the first series past it,
also when the rule would have failed as a whole further on and given them
up, and MUST NOT go on through the response to find that out. The rules of
a transform run one after another, so the count needs no lock.

`max_expression_memory`, a size (§ 5.0a), 256 MiB when it is left out or 0
and at least 1 MiB otherwise, bounds what the exporter's heap may grow by
while a `jq` or `yq` transform of the collector runs, which the probe's time
does not bound. A transform past it MUST be stopped, and MUST fail as a whole
as a limit exceeded, whatever the `error_mode` of the rule it was at, naming
that rule, the key and the limit; no series of it is kept and nothing is
counted against the rule. The failure MUST be the probe's `validation`
stage and MUST be counted in `http_exporter_series_limit_exceeded_total`,
whatever `error_handling` says, as a scrape past `max_metrics` is. What is held to the limit MUST be what is live,
not what was made and let go of. The memory measured is the process's, so a
transform MAY be stopped for what other scrapes hold beside it, and MAY hold
up to twice the limit before it is stopped; it MUST NOT be stopped for
holding less than the limit when nothing else grows. A transform that ends
within 20 milliseconds MUST cost no measurement. A transform stopped for its
time MUST still fail as one, with the deadline's error. A text
of more bytes than the limit, an array of more items than a sixteenth of
it, or an object of more keys than a forty-eighth of it, that an operator
or a builtin function gives MUST stop the
transform when it is made, whatever the heap holds and however long the
transform has run: so MUST a text doubled at every step be stopped when it
first passes the limit. A value of the limit exactly MUST NOT, and
neither MUST a value the function was given, the value itself, a part of
it, or an item or a value of an array or an object it was given, as an
index, a slice, `getpath`, `max` and `tostring` of a text give: a
transform MUST NOT be stopped for reading a large value of its input. The
expressions that run outside a transform, `request.pagination.items` and
`request.pagination.next` on each page and a login's `token`,
`expires_in` and a step's `extract.json` on its answers, MUST be held to
the same limit in the same way: one past it MUST fail the scrape as a
limit exceeded, where a failed request does, counted in
`http_exporter_series_limit_exceeded_total`, naming its key and the
limit. The watch of an expression MUST end with it, however it ended. A
debug probe's report MUST say, among its logs, what a `jq` or `yq`
transform held at its most over what was held before it, and the limit; a
probe that is no debug probe MUST ask for no measurement to say it.
Each scrape stopped at this limit, a transform's or another expression's,
MUST also be counted in `http_exporter_expression_memory_exceeded_total`,
and a scrape another limit rejected MUST NOT. Watches that ask for a
measurement while one is being taken MUST be given the next one's, and
MUST NOT be given one that began before they asked.

`max_cache_entries` bounds the number of live cache entries a single collector
may hold. It MUST default to a finite value and MUST be enforced by evicting
expired entries first and then the entries closest to expiry.

Implementation may also add:

- Maximum header size
- Maximum body size
- Maximum JSON/YAML nesting depth
- Maximum regex input size
- Maximum regex execution time
- Maximum Python instructions/CPU time
- Maximum transformation output size

The exporter MUST reject or safely terminate processing when limits are exceeded.

---

# 21. Prometheus metric validation

Before exposition, validate:

- Metric name syntax
- Label name syntax
- Label cardinality limits
- Duplicate metric definitions
- Duplicate label names
- Type consistency
- Numeric values
- Invalid NaN/Inf behavior according to Prometheus client conventions

A label name starting with `__` MUST fail validation, and MUST be refused at
load wherever the configuration names one (a rule's labels,
`transform.labels`, `rename_labels`, a static target's labels): Prometheus
refuses `__name__` in what it scrapes and drops the rest. A histogram with a
label `le` of its own, and a summary with a label `quantile` of its own, MUST
fail validation naming the series and the label, whatever gave it the label —
a rule, `transform.labels` or a script — since its buckets or quantiles carry
that label and the series would be written with it on `_sum` and `_count`,
which no parser reads as intended; on a series of another type both MUST be
labels like any other. Series that differ
only in a label with an empty value MUST be duplicates, since Prometheus reads
such a label as absent, and the error MUST say so. The error for a duplicate
MUST name the series' labels, sorted, at most ten of them and the start of a
long value; a probe's caller MUST be told their names and not their values.

A label name longer than `limits.max_label_name_length` (200 bytes by default,
the default of `limits.max_metric_name_length`; 0 or left out is the default,
a negative value MUST be refused at load) MUST fail validation as a metric
name longer than `limits.max_metric_name_length` does: the scrape's
`validation` stage failure, counted in
`http_exporter_series_limit_exceeded_total`, whatever `error_handling` and a
rule's `error_mode` say, whatever gave the series the label — a rule,
`transform.labels`, `transform.rename_labels`, a script's `labels`, a series a
`prometheus` transform passes through — and measured as the scrape exposes it,
after `name_escaping`. A label name MUST be checked after its metric's name,
so a series with both names too long fails on the metric's, and after the
label name is found to be a label name, before anything else about the label:
of a label whose name is too long and whose value is too long, the name MUST
be named. `le` and `quantile`, which a histogram's buckets and a summary's
quantiles carry, are label names too and MUST fail validation under a limit
shorter than they are. A label name the configuration writes longer than the
limit, as the scrape would expose it — a rule's label, a key of `transform.labels`, what `transform.rename_labels` renames to — MUST
be refused at load, naming the collector, the label, its length and the
limit; a rule's label or a key of `transform.labels` that
`transform.rename_labels` renames or `transform.remove_labels` removes is not
exposed under that name and MUST NOT be held to the limit by it, nor to
anything else the scrape holds an exposed name to (§ 21.1). A static
target's label, which goes on its collector's series past
the validation, MUST be refused when the target file is checked against the
configuration, naming the target, the label, the limit and the collector;
so MUST a target whose collector's limit is shorter than a label the
exporter itself adds to the target's series past the validation —
`static_target` on every series, 13 bytes, and `collector` and `target` on
its health series — naming the target, the label, its length, the limit and
the collector. A label the exporter adds before the validation, the `file`
of a collector that reads a directory, MUST fail the scrape when it is
longer than the limit, as any label does.

A family named like a series of a histogram or a summary — `foo_bucket`,
`foo_sum` or `foo_count` next to a histogram `foo`, `foo_sum` or `foo_count`
next to a summary `foo` — MUST fail validation naming both, since the
exposition would hold two families of one name.

What would fail this validation on every scrape, whatever the target
answers, MUST instead be refused when the configuration loads, naming the
collector and the metric: two rules of one collector giving one metric name
different types (rules giving it the same type feed one family and MUST be
accepted; a `prometheus` rule without a `type` is not compared); a rule named
as a series of another rule's histogram or summary; a `description` longer
than `limits.max_help_length`; and a static label value, of a rule or of
`transform.labels`, longer than `limits.max_label_value_length`, unless the
label is cut at the scrape — it has `truncate: true`, or a rule of the name
its series have sets `truncate: true` on a label of that name — a
`value_map` maps the value to a shorter one, or `remove_labels` drops it. A `python` transform's rules make no series, so only
its `transform.labels` are checked. A value that holds placeholders
(§ 42.10c) MUST be measured with each replaced by its default, and by
nothing where it has none, and its refusal MUST say so. Where a `value_map`
of the rule's name maps such a value of a rule's label, it MUST be measured
as mapped: a `"*"` entry longer than the limit, which every value the probe
gives that the map does not list becomes, MUST be refused whatever the
defaults, naming the entry; a longer entry the map lists MUST be refused only
where the value with its defaults is that entry's key, and otherwise MUST be
accepted, the scrape of a probe that gives the key failing validation. A
`prometheus` rule without a name keeps each series' own name, which the
value maps and the cuts go by: its static label, a constant or one with
placeholders, MUST be measured as it is, for the names no rule has, and
besides, by the rules above, as the `value_map` and the `truncate: true` of
each other rule's name that its `expression` matches make it, the name matched
as the scrape matches it — the pattern unanchored unless it anchors itself,
against the name the target wrote, before `metrics_prefix` and
`name_escaping` — and its refusal MUST name the metric whose map it is.
So MUST a collector whose series carry more labels than
`limits.max_labels_per_metric` before the target says anything: the labels of
`transform.labels` and a rule's static labels, each name counted once, as
`remove_labels` and `rename_labels` leave them, the refusal naming the
collector, or the rule where its static labels take the count over, the
count and the limit. Only labels every series has MUST be counted: not a
value with placeholders, which a probe may fill with nothing, not a static
label of a name a `value_map` of the collector may map to `""`, and not the
labels the exporter adds past the validation, such as a static target's. A
`python` transform's rules make no series, so only its `transform.labels`
are counted. A collector refused for anything else of this paragraph MUST be
refused for it as it was.

A scrape that fails validation for a limit of its series MUST say which and
what to change: the metric, what is over the limit and by how much, the limit
and its key, and the remedy. A label value over the limit MUST read `metric
"M" label "L" value is N bytes, longer than limits.max_label_value_length
MAX; a label one of the collector's rules gives can be cut to fit with
truncate: true on that label, or raise limits.max_label_value_length`: the
check knows no collector, the names are those the scrape exposes (after
`metrics_prefix` and `transform.rename_labels`), and the label MAY be one no
rule gives, as a directory's `file`, so the message MUST NOT tell the operator
to set a key that may not exist; more labels than the limit, `metric "M" has
N labels, more than limits.max_labels_per_metric MAX; drop labels it does not
need or raise limits.max_labels_per_metric`; a help text over it, `metric
"M" help is N bytes, longer than limits.max_help_length MAX; shorten it or
raise limits.max_help_length`; and a label name over it, `metric "M" label
name "L" is longer than limits.max_label_name_length MAX; rename the label
with transform.rename_labels, or raise limits.max_label_name_length`, the
name shown as a metric name over its limit is. Lengths MUST be in bytes, as
the limits are.

Metric names SHOULD be normalized only when explicitly configured; silent surprising renaming is undesirable. A collector's `metrics_prefix` (§ 5.0a) is such explicit configuration, and validation applies to the prefixed names.

The exposition MUST be served as `text/plain; version=0.0.4; charset=utf-8`,
with `X-Content-Type-Options: nosniff`: label values and help come from
scraped targets, and a browser MUST show any markup in them as text rather
than render it.

Every answer — `/probe`, fresh or from the cache, the static targets
endpoint and the self-metrics, in the text format and in OpenMetrics — MUST
have the series of a family together, under one `HELP` and one `TYPE`, those
of the family's first series: the families in the order each first appears,
and a family's series in the order they were made. Series MUST NOT be
sorted. That MUST hold whatever order a collector's series come in — rules
of one name with another rule between them, a script that emits a family's
series apart, a `prometheus` collector whose rules, `transform.rename` or
`name_escaping` give two source families one name — and a set that has
every family's series together MUST be written in its own order, at no cost
for the check beyond a comparison a series. A `csv` collector with several
rules MUST read its rows in order, each by every rule, so that the first
failure of a rule, the logged failures and the series limit are those of
that order,
and SHOULD keep its series rule by rule, each rule's in the order of the
rows; it MUST do so when `limits.max_metrics` has room for a series of every
row for every rule and every row has the columns of the first, as decoded
rows do and rows a pre-script left may not. What is found in the finished
set is found in the order the series are kept in: the duplicate series
validation names (§ 21) and the first metric of a warning of repaired UTF-8
(§ 6) are then those of the earliest rule that has one, whatever row it
is on. OTLP MUST carry all the points
of a family in one metric (§ 42).

`/probe`, the self-metrics and the static targets endpoint MUST answer in
OpenMetrics 1.0.0 instead, as `application/openmetrics-text; version=1.0.0;
charset=utf-8` (or `version=0.0.1` when only that is asked for) with `nosniff`,
when the request's `Accept` gives `application/openmetrics-text` of version
1.0.0, 0.0.1 or none a higher quality than any of `text/plain`, `text/*` and
`*/*`; a tie, no `Accept`, or only types the exporter does not write MUST get
the text format. Every such answer MUST carry `Vary: Accept`. Probes sharing
one trip to the target (§ 42.13a) MUST each get the format they asked for. The
OpenMetrics answer MUST hold the same series as the text one, written as
OpenMetrics requires: a family's series together, in the order the family
first appears; a counter's family named without `_total` and its samples with
it; `untyped` as `unknown`; HELP with `\`, `\n` and `\"` escaped; timestamps in
seconds; `le` and `quantile` values as canonical floats (`1.0`); and `# EOF`
last. A family read as an OpenMetrics `info` or `stateset` (§ 14.1) MUST be
written as one while each of its series fits the type, an `info`'s named
`foo_info`, `foo` not empty, of the value 1, a `stateset`'s of 0 or 1 with a
label of the family's name, and while no other family claims an `info`'s
`foo`; else it MUST be written as the gauge it is in the text format, which
has neither type. An `info` `foo` claims `foo` and `foo_info`, and gives way
before a counter does. A family's unit (§ 14.1) MUST be written as its
`# UNIT` while all its series have it and the family's name ends in `_` and
the unit, and never for an `info` or a `stateset`; the text format MUST NOT
write units. No `_created` sample MUST be written for a series read from a target,
since the exporter does not know when a target's counter started; the
exporter's own counters, histograms and summaries have one where the
configuration asks for it (§ 22.1b).
No name MUST be claimed by two OpenMetrics families, where a family claims its
name and its type's sample names (a counter `foo`: `foo`, `foo_total`,
`foo_created`; a histogram `foo`: `foo`, `foo_bucket`, `foo_count`, `foo_sum`,
`foo_created`; a summary `foo`: `foo`, `foo_count`, `foo_sum`, `foo_created`;
a gauge or `unknown` family: its name). Where the natural forms above would
claim a name twice, the families involved MUST be written as `unknown` under
the sample names the text format gives them, so either format yields the same
series, and independently of the order they appear in: first every counter
whose claims meet another family's becomes the `unknown` family of its own
name; then every histogram or summary whose claims still meet another's
becomes one `unknown` family per sample name (`foo_bucket`, `foo_sum`,
`foo_count`; or `foo`, `foo_sum`, `foo_count`); gauges and `unknown` families
keep their type unless their name is one of those sample names, when they and
the lines of that name share one `unknown` family.
A counter named exactly `_total`, whose family would have no name, MUST be
written as the `unknown` family `_total`. Every other counter's sample MUST
be its family's name and the plain text `_total`, and its family the
counter's name without a `_total` it ends in, whatever the name is: a
strict OpenMetrics parser, and the exporter's own reader (§ 14.1), find a
counter's sample only under that name. That holds for a name
`name_escaping: values` wrote (§ 21.1), where the `_total` of the original
name reads `__total`, as Prometheus writes such a counter:
`U__my_2e_requests__total` MUST be the family `U__my_2e_requests_` with the
sample `U__my_2e_requests__total`, and the counter `U__my_2e_errors` the
family of that name with the sample `U__my_2e_errors_total`. The suffix MUST
NOT be cut or added in escaped form.
A series' timestamp MUST end every line of it: a plain sample's, and each
bucket, quantile, `_sum` and `_count` line of a histogram or a summary.
A histogram or a summary read from a target without a `_sum` or without a
`_count` (§ 14.1) MUST be written without that line, in both formats, and
MUST NOT be given a sum or a count of 0. A histogram's `+Inf` bucket MUST be
written with the count the target gave that bucket, and its `_count` with
the count the target gave that, also when the two differ; a histogram read
with a `_count` and no `+Inf` bucket MUST be given the bucket with that
count, and one read with neither MUST be written with neither. In
OpenMetrics, where a histogram has both
or neither, a histogram family with a series that has one of the two MUST be
written as `unknown` families under its sample names, as a family that gives
way is, and an `unknown` family that would hold no line MUST NOT be written.
A histogram's buckets MUST be written in ascending order of their upper
bounds, with a bound that is not a number first and `+Inf` last, and a
summary's quantiles in ascending order, in both formats, in whatever order
they were read; the metric set an answer is written from MUST NOT be
reordered.
The text format MUST pass on every value a target wrote for a series (§ 14.1).
The OpenMetrics answer MUST be one a strict OpenMetrics parser accepts, so a
family with a series whose values OpenMetrics does not allow its type MUST be
written as `unknown` families under its sample names, as a family that gives
way is, with the same series and values as the text format. Those series are:
a counter that is NaN or negative; a histogram whose `_sum` is NaN or
negative, that has a `_sum` and a bucket with a negative bound, that has a
bound that is NaN, whose cumulative bucket counts fall from one bound to the
next higher or exceed its `+Inf` bucket's, whose `+Inf` bucket and `_count`
differ, or that has neither of the two (§ 14.1); and a summary whose `_sum` is
NaN or negative, with a quantile
that is NaN or outside 0 to 1, or with a negative value for a quantile. A
counter or a `_sum` of `+Inf`, a quantile's value of NaN, and any value of a
gauge or an untyped series MUST NOT cost a family its type, and a family with
no such series MUST keep its type unless it gives way over a name. The choice
MUST be made for the family, since a family has one type, and before any
family gives way over a name, so that the rule on claimed names holds for
what is written.

### 21.1 UTF-8 names

The exposition MUST use classic names only: `[a-zA-Z_:][a-zA-Z0-9_:]*` for
metrics and `[a-zA-Z_][a-zA-Z0-9_]*` for labels. A collector's
`name_escaping` MUST say what happens to any other name a transform produces,
including one a `prometheus` transform passes through from a UTF-8 target and
one a Python script or pre-script emits:

- `fail`, the default, MUST fail the scrape in validation, and when the name
  is valid UTF-8 the error MUST name it and say to set `name_escaping`, for a
  metric name and a label name alike;
- `underscores` MUST replace every character a classic name may not have at
  its position, including a leading digit and, in a label name, `:`, with `_`;
- `values` MUST write `U__`, then the name with `_` doubled, every character
  classic at its position kept, every other rune as `_`, its code point in
  lower-case hexadecimal and `_`, and invalid UTF-8 as `_FFFD_` — Prometheus's
  value encoding escaping, which it can reverse.

Any other value MUST be rejected when the configuration loads. A classic name
MUST NOT be changed by either scheme, and label values MUST NOT be escaped.
Escaping MUST happen after `metrics_prefix` is joined, in the one place every
transform's output passes through, so it applies to probes, static targets
and each file of a directory alike. A label map shared among metrics MUST NOT
be changed in place. Two labels of one series that escape to one name MUST fail
the scrape naming both, and two metrics that do so are duplicate series and
fail as such.

A name a collector's configuration writes — a rule's `name` and the `name`
of each of its labels, under every transform, a key of `transform.labels`,
and what `transform.rename` and `transform.rename_labels` rename to — MUST
be held, when the configuration loads, to what a scrape of that collector
holds a name to, and MUST be exported by the same escaping, in that one
place, and by no second one:

- under `fail`, written, left out or written `""`, a name that is not
  classic could only fail every scrape, so it MUST be refused at load, in
  the words it was, and where it is valid UTF-8 and not blanks alone the
  error MUST say as the scrape's does that `name_escaping` `underscores` or
  `values` would export it escaped;
- under `underscores` and `values` it MUST load, whatever characters it
  has, and its series MUST be exported under the name that scheme gives a
  target's same name, with `metrics_prefix` joined first, in the text
  format, in OpenMetrics and over OTLP alike.

A `prometheus` rule's `name` without an `expression` MUST match the
target's metric of that name as it is written, whole, and a `python` rule's
`name` and its labels' names the script's series and labels as the script
gives them. What a rule says of its series MUST find them by the names as
written, before they are escaped: a label's `value_map`, `truncate`,
`remove_labels` and what `rename_labels` renames. A log line, a probe's
error and the rule's failures among the self-metrics MUST name a rule as it
is written; a debug probe's lists of series and of the rules that gave none
(§ 42.17) are of exported names.

Whatever `name_escaping` is: a name of nothing but blanks MUST be refused,
being neither the key left out nor a name; a metric name MUST NOT be
exported beginning with `__` and a label name MUST NOT either, so a name
written so MUST be refused as it was, and one that `underscores` would
export so, such as `1_x`, MUST be refused under `underscores`, the error
naming what it is exported as, and taken under `values`; and a static
target's `labels` (§ 42.14) MUST be classic names, being added to what the
collector exported after its names were escaped. A rule's label or a key of
`transform.labels` that `transform.rename_labels` renames or
`transform.remove_labels` removes is an exception to all of this but the
blanks: the scrape renames and removes before it escapes the names and
validates the series, so such a name is never exported, and it MUST load
whatever its characters, `__tmp`, and `a.b` under `fail`, alike, while the
name a rename gives MUST be held to everything above; one that neither takes
off MUST be refused in the words it was. A rule's name, of every transform,
`prometheus` and `python` rules among them, exported longer than
`limits.max_metric_name_length` MUST be refused at load, since every series
of it would fail validation: the name as it is exported, after
`metrics_prefix` and escaped by `name_escaping`, measured as the scrape
measures it, a histogram's or a summary's family name and not the names of
its samples. The error MUST name the collector, the rule, the length and
the limit, and say to shorten the name or raise the limit; with a
`metrics_prefix` (§ 6) it MUST quote the name as it is exported, in the
words it always had. A `prometheus` rule without a `name` has no name to
measure. Two rules whose names differ
as written and are one name once escaped are not the same rule to the load
(§ 18.1), which compares what is written: they MUST load, and a scrape that
has both fails as it does of two such names of a target.

#### 21.1a `metric_name_validation_scheme`

A collector's `metric_name_validation_scheme` MUST be `legacy`, the default
when it is left out or written `""`, or `utf8`, Prometheus's names; any other
value MUST be refused when the configuration loads, naming the two. Under
`legacy` everything above holds. Under `utf8`:

- a metric or label name that is valid UTF-8 and not blanks alone MUST be
  taken, at load and at every scrape, under `name_escaping` `fail` too,
  which then fails nothing; `name_escaping` `underscores` and `values` MUST
  still escape what they escape, in the one place above, before the answer
  is written. The `__` prefix, the length limits and the blanks MUST be
  held to as under `legacy`;
- a name that is not classic MUST be kept as it is until an answer is
  written, and every answer that has one — `/probe`, the static targets
  endpoint — MUST write it as the media range it answers (§ 21) asks by its
  `escaping` parameter: `allow-utf-8` in Prometheus 3's quoted syntax, a
  metric's name first inside the braces as `{"name",…}`, a label's as
  `"name"="value"`, and a family's in HELP and TYPE as `"name"`, with `\`,
  `"` and newline escaped as in a label value, in the text format and in
  OpenMetrics alike; `underscores` as `underscores` above; `values` as
  `values` above; and `dots` with `.` as `_dot_`, `_` as `__` and every
  other character a classic name may not have at its position as `__`. A
  label name that `underscores` or `dots` would write starting with `__`
  MUST be written as `values` writes it instead. A
  range without the parameter, or with another value, MUST be answered as
  `underscores`, Prometheus's default. A classic name MUST NOT be escaped
  under any of them, `dots` included, label values MUST NOT be, and a
  histogram's or summary's family name MUST be escaped before its `_bucket`,
  `_sum` and `_count` are joined, as Prometheus's Go client escapes a
  family. Two labels of one series that one escaping makes one name MUST be
  written as one label, the same in every answer: with the value of the one
  whose name is classic, or, of two escaped, of the first in order;
- such an answer's `Content-Type` MUST end with `; escaping=` and the
  escaping it was written with. An answer of classic names alone MUST be
  written, and typed, as under `legacy`, without the parameter. The static
  targets endpoint MUST tell the two apart by the names its stored results
  hold, not by the configuration in force: a result scraped under `utf8`
  and kept through a reload that takes its collector to `legacy` MUST be
  written as the scraper asks until the target is scraped again.

A debug report's text of an answer (§ 42.17) MUST write a name that is not
classic quoted, as it is. The OTLP export (§ 42.1) MUST send such a name as
it is, OTLP names being free text.

---

# 22. Exporter self-metrics

Expose exporter health metrics on the self-metrics path (§ 42), `/self-metrics` by default.

At minimum:

```text
http_exporter_scrapes_total
http_exporter_scrape_success_total
http_exporter_scrape_duration_seconds
http_exporter_probe_duration_seconds
http_exporter_scrape_http_status_code
http_exporter_scrape_grpc_status_code
http_exporter_scrape_response_bytes

http_exporter_decode_success_total
http_exporter_parse_errors_total

http_exporter_transform_errors_total
http_exporter_missing_keys_total

http_exporter_script_errors_total
http_exporter_script_duration_seconds
http_exporter_python_states
http_exporter_python_state_bytes
http_exporter_python_states_dropped_total

http_exporter_metrics_emitted_total
http_exporter_invalid_utf8_total
http_exporter_decoder_series_left_out_total
http_exporter_decoder_lines_skipped_total
http_exporter_pages_fetched_total
http_exporter_pagination_max_pages_reached_total
http_exporter_series_limit_exceeded_total
http_exporter_expression_memory_exceeded_total

http_exporter_logins_total
http_exporter_login_failures_total
http_exporter_retries_total
http_exporter_retries_refused_total

http_exporter_rate_limit_waits_total
http_exporter_rate_limit_refused_total
http_exporter_host_rate_limit_waits_total
http_exporter_host_rate_limit_refused_total
http_exporter_secret_store_requests_total
http_exporter_secret_store_failures_total
http_exporter_secret_store_stale_reads_total
http_exporter_secret_store_secrets
http_exporter_secret_store_bytes

http_exporter_cache_hits_total
http_exporter_cache_misses_total
http_exporter_cache_entries
http_exporter_cache_stale_served_total

http_exporter_backoff_skipped_total
http_exporter_targets_backing_off

http_exporter_probes_coalesced_total
http_exporter_probes_in_flight
http_exporter_probes_rejected_total
http_exporter_probes_rejected_exporter_limit_total
http_exporter_targets_refused_total
http_exporter_sshfile_connections
http_exporter_sshfile_connects_total
http_exporter_sshfile_limit_waits_total
http_exporter_sshfile_limit_failures_total
http_exporter_sshexec_connections
http_exporter_sshexec_connects_total
http_exporter_sshexec_limit_waits_total
http_exporter_sshexec_limit_failures_total
http_exporter_mqtt_connections
http_exporter_mqtt_connects_total
http_exporter_amqp_connections
http_exporter_amqp_connects_total
http_exporter_amqp_limit_waits_total
http_exporter_amqp_limit_failures_total
http_exporter_gnmi_connections
http_exporter_gnmi_connects_total
http_exporter_gnmi_limit_waits_total
http_exporter_gnmi_limit_failures_total
http_exporter_ldap_connections
http_exporter_ldap_connects_total
http_exporter_ldap_limit_waits_total
http_exporter_ldap_limit_failures_total
http_exporter_mongodb_connections
http_exporter_mongodb_connects_total
http_exporter_mongodb_limit_waits_total
http_exporter_mongodb_limit_failures_total
http_exporter_nats_connections
http_exporter_nats_connects_total
http_exporter_nats_limit_waits_total
http_exporter_nats_limit_failures_total
http_exporter_opcua_connections
http_exporter_opcua_connects_total
http_exporter_opcua_limit_waits_total
http_exporter_opcua_limit_failures_total
http_exporter_redis_connections
http_exporter_redis_connects_total
http_exporter_redis_limit_waits_total
http_exporter_redis_limit_failures_total
http_exporter_kafka_connections
http_exporter_kafka_limit_waits_total
http_exporter_kafka_limit_failures_total
http_exporter_sql_connections
http_exporter_sql_idle_connections
http_exporter_sql_targets
http_exporter_sql_connects_total
http_exporter_sql_keepalive_failures_total
http_exporter_sql_limit_waits_total
http_exporter_sql_limit_failures_total
http_exporter_sql_rows
http_exporter_trips_in_flight
http_exporter_trips_max_concurrent
http_exporter_connections_open
http_exporter_connections_max
http_exporter_static_targets_scrape_seconds_total
http_exporter_probes_seconds_total
http_exporter_answer_bytes_total
http_exporter_answer_sent_bytes_total

http_exporter_build_info
http_exporter_collector_config_valid
http_exporter_static_targets
http_exporter_static_targets_exported_via_otlp

http_exporter_config_last_reload_successful
http_exporter_config_last_reload_success_timestamp_seconds
http_exporter_config_reloads_total

http_exporter_rule_failures_total

http_exporter_otlp_exports_total
http_exporter_otlp_export_retries_total
http_exporter_otlp_points_sent_total
http_exporter_otlp_points_dropped_total
http_exporter_otlp_export_duration_seconds
http_exporter_otlp_last_export_success_timestamp_seconds

http_exporter_debug_runs_total
```

Labels should include `collector` and, where appropriate, `target`.

`http_exporter_scrape_http_status_code` MUST be the status of the most recent
response, and `0` after a fetch that got none. `http_exporter_scrape_grpc_status_code`
MUST exist only for `grpc` collectors, so an exporter without them has no
series of it: the status code of the most recent call, `0` for `OK`, and `-1`
before the first call or after a scrape that made none.
`http_exporter_sshfile_connections`, a gauge, and
`http_exporter_sshfile_connects_total`, a counter, MUST exist only for
`sshfile` collectors, labelled `collector`, with no per-request series: the
connections the collector's scrapes use that are open now, a connection
collectors share counted for each, and the connections its scrapes have made
since the exporter started, every one made again included; a connection
whose making was cancelled — at the exporter's shutdown, at a reload, at
`max_open_connections`, or once no scrape waited for one the cache had
forgotten — or whose collector a reload removed while it was made, MUST NOT
be counted, and one the cache forgot while a scrape waited for it, which
that scrape then reads on, MUST be counted. `http_exporter_sshfile_limit_waits_total` and
`http_exporter_sshfile_limit_failures_total`, counters, MUST exist only for
`sshfile` collectors, labelled `collector`, with no per-request series: the
scrapes that waited for room at the collector's `max_open_connections`, and
those that failed there, `0` for a collector without the limit. The four
MUST be exported over OTLP as every other self-metric, and the counts MUST
start at 0 at the exporter's shutdown and be forgotten with a collector a
reload removes. `http_exporter_sshexec_connections`,
`http_exporter_sshexec_connects_total`,
`http_exporter_sshexec_limit_waits_total` and
`http_exporter_sshexec_limit_failures_total` MUST be the same of `sshexec`
collectors, and exist only for them.
`http_exporter_mqtt_connections`, a gauge, and
`http_exporter_mqtt_connects_total`, a counter, MUST exist only for `mqtt`
collectors, in a build with the type, labelled `collector`, with no
per-request series: the connections the collector keeps open with
`keep_connection`, and those it has made to keep. The same MUST exist only
for collectors of their type, `0` without `keep_connection`:
`http_exporter_amqp_connections` and `http_exporter_amqp_connects_total`,
`http_exporter_gnmi_connections` and `http_exporter_gnmi_connects_total`,
`http_exporter_ldap_connections` and `http_exporter_ldap_connects_total`,
`http_exporter_mongodb_connections` and `http_exporter_mongodb_connects_total`,
`http_exporter_nats_connections` and `http_exporter_nats_connects_total`,
`http_exporter_opcua_connections` and `http_exporter_opcua_connects_total`,
`http_exporter_redis_connections` and `http_exporter_redis_connects_total`,
and `http_exporter_kafka_connections`, a gauge alone, the connections a
`kafka` collector made being in `http_exporter_kafka_broker_connects_total`.
Each of these types, `mqtt` aside, MUST also have
`http_exporter_<type>_limit_waits_total` and
`http_exporter_<type>_limit_failures_total`, counters with the same labels:
the scrapes that waited for a connection at
`connections.max_per_target` before they had one, and those that failed
there, none having been free before their deadline; `0` without the limit.
`http_exporter_sql_connections`, `http_exporter_sql_idle_connections` and
`http_exporter_sql_targets`, gauges, and `http_exporter_sql_connects_total`,
`http_exporter_sql_keepalive_failures_total`,
`http_exporter_sql_limit_waits_total` and
`http_exporter_sql_limit_failures_total`, counters, MUST exist only for `sql`
collectors, labelled `collector`, with no per-request series: the
connections the collector's pools have open, those of them idle, the targets
it has pools open for (each server or account once, whatever databases and
accounts it reached there), the connections they made, its failed keepalive pings, and its scrapes that
waited at `max_per_target` and that failed there or at `max_targets`; and
`http_exporter_sql_rows`, a gauge, the rows its last successful statement
returned, `0` before one. They MUST be exported over OTLP as every other
self-metric, and the counts MUST start at 0 at the exporter's shutdown and be
forgotten with a collector a reload removes. A `sql` collector's refused
targets count in `http_exporter_targets_refused_total`, and so do an `s3file`
collector's refused buckets, a `dns` collector's refused names, and a
`tlscert`, `redis`, `tcp` or `ldap` collector's refused servers; each of these types MUST
have its series there, `0` before a refusal.
`http_exporter_pages_fetched_total` and
`http_exporter_pagination_max_pages_reached_total`, counters, MUST exist only
for `http` collectors, `0` for one without `request.pagination`, per
collector and per request with the per-request series: the pages `request.pagination`
fetched in trips that ended with an answer, the first of each included, and
the trips that stopped at `max_pages` with another page to come (§ 5.1,
`http`). `http_exporter_logins_total` and
`http_exporter_login_failures_total`, counters, MUST exist only for `http`
and `graphite` collectors, `0` for one without `request.login`, per
collector and with no per-request series: the logins the collector's login,
or a static target's own, made, and those of them that failed (§ 42.6a). The
counts MUST start at 0 at the exporter's shutdown and be forgotten with a
collector a reload removes. `http_exporter_rate_limit_waits_total` and
`http_exporter_rate_limit_refused_total`, counters, MUST exist only for
`http`, `graphite`, `jmx` and `gcpmonitoring` collectors, `0` for one without `request.rate_limit`,
per collector and with no per-request series, never labelled by target or
origin: the requests the collector's rate limit, or a static target's own,
made wait for their turn, and those it refused for a turn past their
deadline (§ 5.1, `http`). The counts MUST start at 0 at the exporter's
shutdown and be forgotten with a collector a reload removes.
`http_exporter_retries_total`, a counter, MUST exist only for the collectors
of the types that take `request.retry`, per collector and with no
per-request series, labelled `reason`, a series of each reason from 0: the
retries sent, those that waited out their wait, by why: `status` (an answer,
or a gRPC status code, the collector retries), `timeout` (an attempt that
ran out of its `retry.attempt_timeout` or the connection's time), `connection`
(a connection that could not be made or broke), `protocol` (an HTTP/2
connection closed for a protocol error) or `dns` (a host name the resolver
could not look up for now). A retry not made, for the deadline, the retry
budget or a wait cut short, MUST NOT be counted.
`http_exporter_retries_refused_total`, a counter, MUST exist for the same
collectors, per collector and with no per-request series, from 0: the
retries the collector's retry budget refused. The counts MUST start at
0 at the exporter's start and be forgotten with a collector a reload
removes.
`http_exporter_host_rate_limit_waits_total` and
`http_exporter_host_rate_limit_refused_total`, counters, MUST be
exporter-wide, labelled `rule` with the name of an entry of `rate_limits`
and no `collector` label, a series of each for every entry in force from 0:
the requests of every collector that the entry made wait for their turn,
and those it refused for a turn past their deadline, a debug run's not
counted (§ 5.1, `http`, Rate limits per host). They MUST be exported over
OTLP as every other self-metric. An entry's counts MUST be kept across a
reload that keeps an entry of its name, changed or not, forgotten with an
entry a reload removes, and start at 0 at the exporter's shutdown; their
created time MUST be the exporter's start for an entry it started with, and
when the reload put it in force for one a reload added.
`http_exporter_secret_store_requests_total`,
`http_exporter_secret_store_failures_total` and
`http_exporter_secret_store_stale_reads_total`, counters, MUST be
exporter-wide, labelled `store` with the name of an entry of
`secret_stores` and no `collector` label, a series of each for every entry
in force from 0, kept and created as those of an entry of `rate_limits`
are: the requests made to the store for a secret, those that failed, and
the credentials read from a secret past its `cache_ttl` because the store
could not be asked (§ 42.6c). `http_exporter_secret_store_secrets`, a gauge
labelled likewise, MUST be the secrets the store keeps that a credential
may still be read from, and `http_exporter_secret_store_bytes`, a gauge
labelled likewise, about how many bytes of memory all it holds take.
`http_exporter_python_states` and `http_exporter_python_state_bytes`,
gauges, and `http_exporter_python_states_dropped_total`, a counter, MUST
exist for every collector that sets `transform.state` and for no other,
labelled `collector`, from 0: the states kept of its scripts, their bytes
as JSON together, and the states of its scripts dropped to keep all states
within their bounds, created as the collector's other counters are (§ 16).
`http_exporter_backoff_skipped_total`, a counter, per collector and per
request with the per-request series, and `http_exporter_targets_backing_off`, a gauge,
per collector with no per-request series, MUST exist for every collector,
`0` for one without `failure_backoff`: the probes and static target scrapes
that failed without contacting their target because the collector was
backing off from it, and the targets it keeps its trips from now (§ 42.13c).
A debug run MUST NOT be counted in either.
`http_exporter_probe_duration_seconds`, a histogram, MUST be published
whatever the groups say, in `core`, labelled `collector` and `kind` and by
nothing else, never by target: `kind="probe"` MUST observe every probe of
the collector, one answered from the response cache or by sharing another
probe's request (§ 42.13a) included, for the duration
`http_exporter_scrape_duration_seconds` takes of it, to the answer being
ready; `kind="static"` every static target scrape of the collector, for the
same duration its gauge takes. Every configured collector MUST have its
`kind="probe"` series, empty until its first probe, and its
`kind="static"` series exactly while a static target of the file in force
names it. A debug run MUST NOT be observed. The buckets, the exponential
buckets, the native histogram of the protobuf answer and the exemplars
MUST be those of the scrape-time histogram (§ 22.1a), the exemplar of a
probe or a scrape whose trace was exported, and its creation time that of
the collector's counters (§ 22.1b).
`http_exporter_answer_bytes_total` and
`http_exporter_answer_sent_bytes_total`, counters, MUST be exporter-wide,
with no `collector` label, labelled `endpoint` with `probe`, `self_metrics`
and `static_targets`, the endpoints whose answers are compressed (§ 23), a
series of each for every endpoint from 0 from the exporter's start, with or
without static targets, and its created time the exporter's start. The
first MUST count the bytes the endpoint's handler wrote, before
compression, and the second those written on to the client, after it, gzip's
header and trailer included; an answer sent uncompressed — at
`--web.gzip-level` 0, to a client that does not accept gzip, to `HEAD`, or a
`204` or `304` — MUST add the same to both. Every answer of the endpoints
MUST be counted, errors and refusals included, and a write that fails or is
cut short MUST count what the writer it was written to took. They MUST be
counted in the middleware that compresses the answers, with no lock taken
for a write, and an answer added to them once, when it is done, so that an
answer of the self-metrics never holds its own bytes and the next answer
holds them exactly. Counting an answer sent uncompressed MUST allocate
nothing: the writer that counts it MUST be reused from answer to answer, not
made for each, and a test MUST hold an uncompressed answer through the
middleware to what it allocates without the counting. They MUST be exported over OTLP as every other
self-metric.

Names MUST follow the Prometheus conventions: a counter's name MUST end in
`_total`, and nothing else's may. Every family's name, type, help and value
MUST come from one definition, from which one set of self-metrics is built and
both rendered as text on the self-metrics path and exported over
OTLP, so a family cannot be one type in one place and another type elsewhere.
In the text, each family MUST be one contiguous block — its `HELP` and `TYPE`
once, then every series of it, the per-collector ones followed by the
per-request ones (§ 22.1) — as the exposition format requires.
A test MUST check each of these properties on a rendered exposition.

### 22.0b Configuration reload status

A rejected reload leaves the last valid configuration in force (§ 24), which
changes nothing visible while the change somebody made is not running. The
exporter MUST therefore publish, under the names Prometheus uses for the same
purpose:

```text
http_exporter_config_last_reload_successful{file}                 gauge
http_exporter_config_last_reload_success_timestamp_seconds{file}  gauge
http_exporter_config_reloads_total{file, result}                  counter
```

`file` MUST be `config` for the configuration file with its collector files, and
`static_targets` for the static target document, reported only when one is
configured. Loading at startup MUST count as a successful load, setting the
first two; `http_exporter_config_reloads_total` MUST count only reloads after
startup, with `result` `success` or `failure`, both published from the start.
A rejected reload MUST set `http_exporter_config_last_reload_successful` to 0
and leave the timestamp at the last success, and a reload of one file MUST NOT
change the other's series. The watch's try at every tick of a file refused
because a file it reads could not be read (§ 24.1) MUST count a failure only
when it is refused otherwise than the last time.

`http_exporter_collector_config_valid` MUST read 1 for every collector of the
configuration in force: a configuration that fails validation is never loaded,
so it has no collectors to read 0 for, and a rejected reload leaves the previous
collectors at 1. Its `HELP` MUST say so rather than suggest the value can report
an invalid collector; the reload status above is where a rejected change shows.

### 22.0c OTLP export status

OTLP export is best-effort (§ 42.1), which MUST NOT mean silent. While OTLP
export is enabled, and only then, the exporter MUST publish:

```text
http_exporter_otlp_exports_total{result}                   counter
http_exporter_otlp_export_retries_total                    counter
http_exporter_otlp_points_sent_total                       counter
http_exporter_otlp_points_dropped_total                    counter
http_exporter_otlp_export_duration_seconds                 gauge
http_exporter_otlp_last_export_success_timestamp_seconds   gauge
```

An export is one delivery of everything pending, its retries included,
however many requests it is sent in (§ 42.1a):
`http_exporter_otlp_exports_total` MUST count it once, with `result`
`success` when the endpoint accepted every request and `failure` when it did
not, both published from the start. Retries of every request MUST be counted
in `http_exporter_otlp_export_retries_total`, and the data points of the
requests the endpoint accepted, less those it rejected, in
`http_exporter_otlp_points_sent_total`. Data points dropped because the
endpoint refused them, because an export it accepted rejected them
(`partialSuccess`, § 42.1a), because they were the oldest waiting past
`otlp.max_pending_points` (§ 42.1a), or because the last export at shutdown
failed (§ 42.1a), MUST be counted in
`http_exporter_otlp_points_dropped_total`; data points kept for the next
export MUST NOT be. The duration MUST be that of the most recent export,
every request and retry included, and the timestamp that of the last export that got through,
0 before the first. An export cut short by shutdown MUST NOT be counted, since
the last export delivers its data. These families MUST be part of the one
self-metric set, so they are also exported over OTLP.

While the export of the exporter's own log is on as well (`otlp.logs`,
§ 42.1b), and only then, the exporter MUST publish:

```text
http_exporter_otlp_log_exports_total{result}     counter
http_exporter_otlp_log_records_sent_total        counter
http_exporter_otlp_log_records_dropped_total     counter
```

A log export is one delivery of the records waiting, however many requests
it is sent in, counted once by `result` as an export of metrics is; an
interval with no record waiting MUST make none. The records the endpoint
accepted MUST be counted as sent, less those it rejected in a
`partialSuccess`. A record dropped because it found
`otlp.logs.max_pending_records` waiting, because it was the oldest past it
after a failed export, because the endpoint refused its request or rejected
it, or because the last log export at shutdown failed, MUST be counted as
dropped; records kept for the next export MUST NOT be.

While the export of traces is on as well (`otlp.traces`, § 42.1c), and only
then, the exporter MUST publish:

```text
http_exporter_otlp_trace_exports_total{result}   counter
http_exporter_otlp_spans_sent_total              counter
http_exporter_otlp_spans_dropped_total           counter
http_exporter_otlp_traces_kept_total{reason}     counter
http_exporter_otlp_traces_dropped_total{reason}  counter
```

counted as the log export's are: a span of a trace that found no room for
all of its spans under `otlp.traces.max_pending_spans`, those of the oldest
traces dropped whole past it after a failed export or a reload that lowers
it, those of a request the endpoint refused or rejected,
and those of a failed last trace export at shutdown MUST be counted as
dropped; spans kept for the next export MUST NOT be. The traces counters
MUST count whole traces, not spans: `kept` each trace the sampling rules
kept and the rate cap let through to the queue, by `reason` `slow`, `error`,
`parent` or `ratio`; `dropped` each trace dropped whole, by `reason`
`not_sampled` (kept by no rule), `rate` (over `otlp.traces.max_per_second`)
or `queue` (kept, and with no room under `otlp.traces.max_pending_spans`
when queued or put back by a failed export). Every reason MUST be served
while the export is on, 0 until it counts one.

### 22.0d Build information

The exporter MUST publish `http_exporter_build_info`, a gauge of value 1 whose
labels are `version`, `revision`, `goversion`, `request_types`, the built
request types joined with commas, and `sql_drivers`, the `sql` type's built
drivers joined with commas, left out in a build without the type, whose
value would be empty. The version MUST be the one set at build time
with `-ldflags "-X main.version=…"` when set, else the module version Go stamps
into the binary, `(devel)` when there is none. The revision MUST be the git
commit Go stamps, with `-modified` appended when the checkout had changes, and
`unknown` when the build was not from git. `--version` MUST print the same
values on one line to stdout, the sql drivers left out as the label is, and
exit 0 (§ 30), and the startup log line
MUST carry the version and revision.

Avoid unbounded label values on exporter self-metrics.

Each family MUST be published with its own `HELP` text describing what that
family counts or measures. A shared placeholder such as "Exporter self metric"
MUST NOT be used: `HELP` is what a reader sees in a metric browser or in the raw
exposition, and repeating one line across every family documents nothing while
appearing to. The descriptions MUST come from a single source, so the text
exposition and the self-metrics delivered over OTLP carry the same text, and a
family exposed without a description MUST fail the repository's tests rather
than reach an operator undocumented.

The self-metrics path MUST NOT require a target query parameter. It MUST
answer `GET` and `HEAD`, as `/probe` and the static targets path do; any other
method MUST be answered `405 Method Not Allowed` with `Allow: GET, HEAD`,
before anything is gathered. Authentication, where configured (§ 42.5), is
checked first.

### 22.0 Self-metric groups

Every self-metric family MUST belong to exactly one group, and
`web.self_metrics.groups` MUST switch each group on or off, for the
self-metrics path and the OTLP export alike; a group the configuration leaves
out MUST keep its default. The groups and their defaults MUST be:

- `core`, always on and with no switch (`groups.core` MUST be refused):
  `http_exporter_scrapes_total`, `http_exporter_scrape_success_total`,
  `http_exporter_probe_duration_seconds`, `http_exporter_collector_config_valid`,
  `http_exporter_build_info`, the reload families and the static target counts;
- `errors`, on: the failure counters of the stages of a probe, the rule
  failures and the targets refused;
- `capacity`, on: trips and probes in progress, rejected, shared and waiting,
  and the seconds spent on them;
- `features`, on: the response cache, retries, `failure_backoff`, rate limits,
  logins, pagination, chains and Python state. A collector MUST have the
  families of the cache, `failure_backoff`, `request.login`,
  `request.rate_limit` and `request.pagination` only while it, or a static
  target of it for a login or a rate limit, uses them;
- `types.<request type>`, each on: a request type's own families, switched by
  the type's name under `groups.types`, which MUST refuse a name that is no
  request type of the source tree, and a type switched on (`true`) that the
  build leaves out, saying how to build with it; a type switched off MAY be
  one the build leaves out. Every request type MUST have counters of
  its own, `http_exporter_<type>_<what>_total`, labelled `collector` and a
  label of a fixed set of values where they are told apart, a series of each
  from zero for each collector of the type, counted where the type's
  requests count in the other families and never by a debug run;
- `integrations.otlp`, `integrations.allocator`, `integrations.discovery`,
  `integrations.secret_stores` and `integrations.debug`, each on: the families
  of each integration, present while it is in use;
- `runtime`, on: the resource metrics (§ 22.0a);
- `details`, off: the last scrape's duration, status codes and response size,
  the decodes, metrics emitted, script duration and `sql` rows;
- `python`, off, `histograms`, off, and `answers`, off: the families of
  § 22.1a and the answer sizes;
- `per_request`, off: the per-request series (§ 22.1).

A test MUST check that every family the exporter publishes belongs to a
group. A reload MUST be able to switch any group, and a group switched off
MUST drop its series rather than leave them exposed.

### 22.0a Resource metrics

The exporter MUST support publishing the standard `go_` and `process_` series
describing its own CPU and memory, as the `runtime` group, on by default;
`web.self_metrics.groups.runtime: false` MUST leave every one of them out.

The names, types, help texts and semantics MUST match what
`prometheus/client_golang` publishes, so an existing Go dashboard or alert works
against this exporter unchanged. That is the only reason to use the prefix at
all; a series named `go_goroutines` that means something else is worse than no
series.

Collecting them MUST NOT stop the world: the exporter MUST NOT call
`runtime.ReadMemStats` outside its tests. The memory series MUST be read from
`runtime/metrics`, every source in one `metrics.Read` per scrape, and computed
from the memory classes as client_golang's Go collector computes the
`runtime.MemStats` fields for Go 1.17 and later; `go_memstats_last_gc_time_seconds`
and `go_gc_duration_seconds` MUST come from `runtime/debug.ReadGCStats`. Because
nothing pauses the program they are on by default. The samples and the pause
history MUST be reused from one scrape to the next, so that overlapping scrapes
neither race on them nor allocate them again.

The runtime series MUST be available on every platform the exporter builds for.
Every `runtime/metrics` source MUST be requested by name and checked against the
descriptions the runtime gives (`metrics.All`); a series MUST be omitted when the
Go release in use does not describe one of its sources, so the exporter
publishes what its runtime actually offers rather than a fixed list a toolchain
upgrade could invalidate, and never a sum with a part missing.

The `process_` series MUST reflect the operating system's view of the process
and MUST be omitted where that view is unavailable. They MUST NOT be synthesised
from runtime accounting: `process_cpu_seconds_total` is CPU the process
consumed, while the runtime's total CPU class is GOMAXPROCS multiplied by wall
time and includes idle. Publishing one under the other's name is wrong in a way
that only appears when somebody trusts the graph.

Where a standard series cannot be produced faithfully it MUST be omitted rather
than approximated. `go_gc_duration_seconds` MUST be published as the summary
client_golang publishes: the quantiles 0, 0.25, 0.5, 0.75 and 1 of the recent
pauses, the total pause as its sum and the number of collections as its count.
It MUST NOT be published as two counters, which would give the family a type
client_golang does not give it.

`process_start_time_seconds` MUST be the same at every scrape of one process:
it MUST be worked out from the boot time the system reports and the process's
start since boot, not from the uptime and the time now, which would move it by
a fraction of a second between scrapes and read as a restart.

Publishing these alongside the exporter's own self-metrics MUST NOT declare any
metric family twice, and turning the setting off through a reload MUST drop the
series rather than leave them exposed.

### 22.1 Per-request self-metrics

The exporter MUST support an opt-in group, `per_request`, that republishes its
own metrics broken down by the individual request that produced them. It MUST
NOT remove or alter the per-collector series: the labelled series are
published in addition to them, so a dashboard built on the per-collector view
keeps working when the group is switched on.

Every self-metric family of section 22 MUST be republished with the labels
`collector`, `http_method` and `url`, except the families that describe the
collector rather than any request: `http_exporter_cache_entries`, which counts
what a collector's response cache holds, `http_exporter_probes_in_flight`,
which counts its trips in progress, and `http_exporter_targets_backing_off`,
which counts the targets its `failure_backoff` keeps its trips from
(§ 42.13c). The two labels are the request type's (§ 5.1): for `http` the
method and the URL described below, for `localfile` `READ` and the file's
`file://` URL.

In addition, the group MUST expose

```text
http_exporter_request_last_scrape_timestamp_seconds
```

carrying the same three labels: the moment the request was last collected, which
has no per-collector equivalent.

Because both shapes of a family are exposed at once, a query that selects a
family without constraining the labels matches the collector total and its
requests together. The documentation MUST state that `http_method=""` selects
the per-collector series and `http_method!=""` the per-request ones.

A counter MUST be raised on the collector and on the request through the same
path, so the two views cannot drift: the collector's total MUST equal the sum of
its requests' values for every counter, but for the probes and trips that start
no tracked combination, below, and the repository's tests MUST check this.

The group MUST be configured in the exporter configuration under
`web.self_metrics.groups.per_request` and MUST default to false. Because it is
configuration rather than a process flag, a reload MUST be able to turn it on
and off; turning it off MUST drop the per-request series rather than leaving
stale ones exposed. No labelled series, and none of the three indicators above
or below, may appear while the group is off.

The `url` label MUST carry only the scheme, host and path of the resolved
request. Userinfo credentials and the entire query string MUST be removed: a
collector's `request.query` or a probe parameter may carry a token or a tenant
identifier, and a metric label is persisted by Prometheus and passed to anything
federating from it. The label MUST be derived from the same resolution the real
request uses, so a label can never describe a URL that was not the one fetched,
except that a path parameter (§ 42.10a) MUST appear as its placeholder rather
than its value, for the same reason the query string is removed.
The request parameters MUST therefore be resolved before any counter is raised,
so a probe cannot be counted against the collector alone.

A request URL is an unbounded label value, which section 22 warns against, and
each combination now carries a whole metric family, so the number of tracked
combinations MUST be capped. The limit MUST be 1000 combinations. A request
already tracked MUST keep updating after the limit is reached; only new
combinations are refused. Reaching the limit MUST NOT be silent: the exporter
MUST expose

```text
http_exporter_request_series_capped
```

which reads 1 once the limit has been reached and 0 otherwise, so an operator
can alert on truncation without having to test for an absent series. Alongside
it the exporter MUST expose

```text
http_exporter_request_series_tracked
```

the number of combinations currently tracked, so an exporter with the per-request series that has not
been asked for anything yet reports an empty set rather than leaving the cap
indicator alone with nothing to explain it.

The slots MUST NOT be taken by requests the exporter never made: a probe whose
target the collector's `request.allowed_targets` or `denied_targets` refused
(§ 26.1) MUST NOT start a tracked combination, though it MUST keep updating one
already tracked, and it is counted on the collector as always. The same MUST
hold for a probe whose caller went away before it was answered, whether or not
the collector shares identical probes, and for a trip cancelled because every
probe waiting for it went away (§ 42.13a): neither got the target policy's
verdict. A trip that ends otherwise and was not refused MUST be counted on its
combination, starting it if it is not tracked yet, whichever probe started the
trip and whichever probes went away before its answer: what a trip shared by
identical probes counted — its cache miss, the target's status and bytes, its
decode, transform, validation and error counters, the series emitted, the time
of the scrape — MUST be on the combination the probes it answered are counted
on, once, and MUST NOT be kept with, and forgotten with, the probe that
started it. A collector's total is therefore the sum of its tracked
combinations' and of the probes and trips above that started none; with a
trip that answered a probe, the two differ only by the probes that went away,
in `http_exporter_scrapes_total`. A combination no
probe or static target scrape has asked for in the last hour MUST be dropped,
so a target probed once, or no longer probed, gives its slot back and does not
leave a series with a timestamp that never moves; the combinations of the
configured static targets MUST NOT expire, and MUST be dropped as soon as a
reload removes their target or changes its URL or method. Dropping
combinations MUST clear `http_exporter_request_series_capped` once there is
room again.

A metric family may be described only once in an exposition. The labelled series
MUST therefore join the family the per-collector block has already declared,
without a second `HELP` or `TYPE` line; only the families the per-request group
introduces may declare their own.

Static targets MUST be recorded the same way as probe requests. A static
target's request is fully described by the configuration, so its series MUST
exist from the first scrape of the self-metrics endpoint rather than only after
the target has been collected once, and MUST survive a reload that adds or keeps
the target. A request driven by `/probe` cannot be published in advance, because
its URL comes from the probe's own `target` parameter; it MUST appear the first
time that probe is served.

A request that is known but has not been scraped MUST report zero counters and a
timestamp of zero rather than the zero instant, which would otherwise read as a
scrape in 1970.

A response served from the collector response cache MUST NOT move the request's
last-scrape timestamp. No HTTP request is made, so the status, duration and
timestamp MUST keep describing the scrape that filled the cache; the cache hit
itself MUST still be counted, on the collector and on the request alike. This
applies to both `/probe` and static targets.

### 22.1a Histograms, Python workers, queues and the gzip level

The following families MUST be published in the groups their names say:
`http_exporter_collector_scrape_duration_seconds` in `histograms`, the
`http_exporter_python_` worker and pool families in `python`, but for
`http_exporter_python_pool_runs_waiting`, which with
`http_exporter_trips_waiting` is in `capacity`, and
`http_exporter_answer_gzip_level` in `answers`. None of them may appear while
its group is off, and every label value MUST come from a fixed set, so the
number of series is bounded by the number of configured collectors.

```text
http_exporter_collector_scrape_duration_seconds       histogram {collector}
http_exporter_python_workers                          gauge     {collector, state}
http_exporter_python_worker_starts_total              counter   {collector}
http_exporter_python_worker_start_failures_total      counter   {collector}
http_exporter_python_worker_stops_total               counter   {collector, reason}
http_exporter_python_runs_total                       counter   {collector, outcome}
http_exporter_python_pool_workers                     gauge     {state}
http_exporter_python_pool_worker_starts_total         counter
http_exporter_python_pool_worker_start_failures_total counter
http_exporter_python_pool_worker_stops_total          counter   {reason}
http_exporter_python_pool_runs_total                  counter   {outcome}
http_exporter_python_pool_runs_waiting                gauge
http_exporter_trips_waiting                           gauge
http_exporter_connections_waiting                     gauge
http_exporter_connection_wait_failures_total          counter
http_exporter_response_memory_bytes                   gauge
http_exporter_response_memory_max_bytes               gauge
http_exporter_response_memory_waiting                 gauge
http_exporter_response_memory_wait_failures_total     counter
http_exporter_answer_gzip_level                       gauge
```

`http_exporter_answer_gzip_level` MUST be `--web.gzip-level`, from `0` to
`9`, without a label, and MUST NOT be published while the `answers` group is off.

`http_exporter_trips_waiting` MUST be the static target scrapes waiting for a
trip slot, because their collector is at `max_concurrent_probes` or the
exporter at `--probe.max-concurrent` (a probe never waits, § 42.13b), and
`http_exporter_python_pool_runs_waiting` the script runs waiting for a worker
under `--python.max-workers`, `0` without that limit; neither carries a
`collector` label.

`http_exporter_connections_open` MUST be the connections to targets counted
against the limit of § 42.15b, `http_exporter_connections_max`
that limit, `0` for none, `http_exporter_connections_waiting` the dials
waiting for room under it and `http_exporter_connection_wait_failures_total`
those that found none in time; all four are in the `capacity` group and carry
no `collector` label.

`http_exporter_response_memory_bytes` MUST be the memory counted for the
answers of the trips in progress (§ 42.13b),
`http_exporter_response_memory_max_bytes` its bound,
`http_exporter_response_memory_waiting` the waits for room under it and
`http_exporter_response_memory_wait_failures_total` those that found none in
time; all four are in the `capacity` group and carry no `collector` label.

`http_exporter_collector_scrape_duration_seconds` MUST observe the duration of
every trip to the target, from sending the request to having validated metrics,
for `/probe` and static targets alike. A probe answered from the response
cache, or by sharing another probe's request (§ 42.13a), made no trip and MUST
NOT be observed. The buckets MUST be fixed at 0.005, 0.01, 0.025, 0.05, 0.1,
0.25, 0.5, 1, 2.5, 5, 10, 30 and 60 seconds, plus `+Inf`. Every configured
collector MUST have a histogram, empty until its first trip. Durations MUST only
be recorded while the `histograms` group is on, so turning it on does not publish a
history nobody asked to be kept. The same durations MUST also be kept in
exponential buckets (§ 42.1, `otlp.exponential_histograms`), which the
protobuf answer below writes as native histograms.

`web.self_metrics.native_histograms`, a boolean that MUST default to true,
MUST make the self-metrics endpoint answer in Prometheus's delimited protobuf
format, as `application/vnd.google.protobuf;
proto=io.prometheus.client.MetricFamily; encoding=delimited` with `nosniff`
and `Vary: Accept`, a request whose `Accept` gives that media type, with those
two parameters, a higher quality than any type the text format or OpenMetrics
answers (§ 21); a tie, or the setting false, MUST get the text formats as
before. Only the self-metrics endpoint MAY answer protobuf: `/probe` and the
static targets endpoint MUST NOT, since what they pass on has classic buckets
alone. The answer MUST be one length-delimited
`io.prometheus.client.MetricFamily` per family of the text answer, with its
name, help, type and every series, labels in order of their names; a series'
timestamp in `timestamp_ms`; and, with `web.self_metrics.created_timestamps`
and only then, a counter's, histogram's or summary's creation time in its
`created_timestamp`. A histogram MUST carry its classic buckets without the
`+Inf` one, which `sample_count` is, unless that bucket has an exemplar:
it MUST then be written last, as Prometheus's Go client writes it, with
`upper_bound` `+Inf`, `cumulative_count` the `sample_count` and the
exemplar. It MUST carry its `sample_count` and `sample_sum`, and, for the scrape-time
histogram and `http_exporter_probe_duration_seconds` (§ 22), its native
buckets too: `schema` the recorder's scale lowered to
at most 3 by merging buckets, `zero_threshold` 2^-128, `zero_count`, and
`positive_span` and `positive_delta` as Prometheus defines them, bucket `i`
of OpenTelemetry being Prometheus's `i+1`. The protobuf answer MUST be
written without `google.golang.org/protobuf`, which only the `grpc` request
type may link (§ 14.1).

With the trace export on (§ 42.1c), each bucket of the scrape-time
histogram, the `+Inf` one included, MUST keep as its exemplar the latest
trip observed in it whose trace was exported, and none of a trace dropped
or not yet decided: the trace id and the probe's or the scrape's span id,
as `trace_id` and `span_id`, the trip's duration and the time it was
observed; a trace exported after a later trip's MUST NOT replace it. A
trip shared by identical probes MUST be of the trace of the probe that
started it. OpenMetrics MUST write a bucket's exemplar after its count, as
`# {trace_id="…",span_id="…"} <value> <timestamp in seconds>`; protobuf in
the classic bucket's `exemplar`, the `+Inf` one's on a `+Inf` bucket
written for it, and, the same ones in the order of their
values, in the histogram's `exemplars`; the OTLP export on the histogram's
and the exponential histogram's points, as `exemplars` with `traceId`,
`spanId`, `asDouble` and `timeUnixNano`. The Prometheus text format MUST
NOT carry any, and no other self-metric MUST: the gauges of one probe's
duration can have none in OpenMetrics. A target's series carry the
exemplars it wrote (§ 14.1).

Its name MUST differ from `http_exporter_target_scrape_duration_seconds`, the
gauge a static target's health series carry on its endpoint and over OTLP
(§ 42.14): the two
would otherwise reach an OTLP backend as one name with two types.

The Python families MUST be published for every collector with a Python
transform or pre-script, and for no other. `state` MUST be one of `starting`,
`idle` and `busy`; `reason` one of `timeout`, `deadline`, `crash`, `output_limit`,
`cancelled`, `retired`, `surplus`, `idle`, `reload` and `evicted`; `outcome` one of `ok`,
`script_error`, `timeout`, `deadline`, `output_limit` and `failed`. `deadline` is
a run the probe's or scrape's deadline ended before `limits.script_timeout`
did, or before the worker had the request (§ 16.7). Every value of `reason`
and `outcome` MUST be published, zero included, so a rate can be taken before
the first event. The pool MUST keep these counts regardless of the `python` group,
since it maintains them anyway; only their publication depends on it.

The counts of a collector's Python workers are part of the state kept for
the collector, and MUST follow a reload as § 24.1a says of it: dropped when
a reload removes the collector, from zero for a collector added again under
the name, and kept by a collector that stays, whether or not its definition
changed. A run takes the statistics it counts in once, for the collector its
probe or scrape read, and a worker counts in those of the run that started
it, for as long as it lives: a run of a removed collector's script that is
waiting for a worker, running or ending when the statistics are dropped, one
that begins afterwards, and a worker of the removed collector that stops
afterwards, for whatever reason, MUST be counted under no collector, MUST
NOT be counted for a collector added again under the name, and MUST NOT
leave statistics under the name. The stop, for the reload, of the workers of
a collector that reload removed MUST be counted under no collector either.

A worker MUST serve only runs that count in the statistics it was started
for, though workers are kept by the collector's name and its script, and a
collector added again has both as the removed one had them. A worker of a
removed collector MUST NOT be given to a run of the collector added again
under the name, and a worker of the collector added again MUST NOT be given
to a run of the removed collector that is still under way: such a run MUST
start a worker of its own, within `--python.max-workers` as any other, whose
place under that limit it holds until it is stopped. A worker of a removed
collector MUST NOT be left idle: it MUST be stopped, with the reason
`reload`, when the collector's statistics are dropped if it is idle then,
and otherwise when its run ends, whether or not the script is in use again
by then, and whether the run began before the reload or after it, when the
script was no longer in use. So for every collector, after every event, the
workers started less the workers stopped, for every `reason` together, MUST
be the workers its `idle` and `busy` series count, and none of the three
`state` series is ever below zero.

One answer reads a collector's statistics before it reads what the
collector's Python workers counted. Where reloads between the two removed
the collector and added it again, the answer MUST NOT show what the workers
of the collector added again counted with the creation time (§ 22.1b) of the
collector it read: it MUST show that collector with its worker series at
zero.

The `http_exporter_python_pool_` families MUST report the Python execution pool
as a whole, with the same `state`, `reason` and `outcome` values. They MUST be
published whenever the `python` group is on, whether or not any collector uses Python,
so the pool's status can be monitored without knowing which collectors run
scripts. They MUST sum every collector the pool has served, including one a
reload has removed and what its runs and workers count once it is removed,
so a counter never decreases and dropping a collector's statistics changes
none of them. They MUST have names of their
own rather than being unlabelled series of the per-collector families, so that
summing a per-collector family never counts a run twice.

Each family MUST declare `HELP` and `TYPE` once, before its series, and MUST be
delivered over OTLP like the rest of the self-metrics.

---

### 22.1b Created timestamps

The exporter MUST know when each of its own counters, histograms and
summaries began to count, its creation time:

- the exporter's start, for a series that has counted since then: the
  counters of a collector of the configuration the exporter started with, its
  `http_exporter_rule_failures_total` series, its
  `http_exporter_collector_scrape_duration_seconds` and
  `http_exporter_probe_duration_seconds` histograms and the
  counters of its Python workers (§ 22.1a); the reload counters (§ 22.0b) and
  the OTLP ones (§ 22.0c); the `http_exporter_python_pool_` counters of
  § 22.1a, which the pool keeps whatever a reload does; and the `go_` and
  `process_` counters and summary (§ 22.0a).
  The exporter's start MUST be the start of its process, the very time
  `process_start_time_seconds` gives where the platform has it and the moment
  the exporter was loaded where it has not, and one value for the life of the
  process;
- the moment a collector's counters were made, for a collector a reload added,
  or removed and brought back (§ 24.1): its counters, rule failures,
  histogram and Python worker counters start from zero then;
- the start of the probe that got a request tracked, which of several probes
  of a request not yet tracked is the first to end, or the moment a static
  target's request was registered, for the per-request series
  (§ 22.1). A request dropped — not asked for within the hour, removed with
  its collector or its static target, or with the per-request group switched off — and
  tracked again MUST have a later time than it had, as it counts from zero
  again: when the probe that gets it tracked again began no later than a
  dropped request's creation time, the time MUST be the moment the request is
  tracked again, which is when that probe's counts become the series', and
  not the probe's start.

A series that goes on counting across a reload MUST keep its creation time,
and a creation time MUST NOT be later than anything the series has counted. A
creation time MUST NOT change while its series is tracked, so it is the same
in every answer and in every OTLP export: a probe that began before a
per-request series' creation time and ends after it adds its counts to the
series then, and MUST leave the time as it is. A trip to a target MUST be
observed in the scrape-time histogram that belongs to the counters the trip
counts in, so that a histogram holds no observation its collector's counters
do not, and none older than its creation time: a trip that counts in the
counters of a collector a reload has removed (§ 24.1a) is not observed in the
histogram of a collector brought back under the name. A histogram MUST have
its creation time in every answer it is in, the one during which a reload
added its collector included.

`web.self_metrics.created_timestamps`, a boolean that MUST default to false,
MUST make the self-metrics endpoint write the creation times in an OpenMetrics
answer: after each counter, histogram and summary series, in its family and
without a `TYPE` line of its own, one sample named as the family with
`_created`, with the series' labels and the time in seconds since the Unix
epoch — after a counter's `_total`, and after a histogram's or summary's
`_sum` and `_count`. A family written as `unknown` (§ 21) has no such sample,
which leaves out `go_memstats_alloc_bytes_total`, whose OpenMetrics family
would be named as the gauge `go_memstats_alloc_bytes` is. It is configuration,
so a reload MUST be able to turn it on and off. It is opt-in because a
Prometheus without its `created-timestamp-zero-ingestion` feature stores every
`_created` sample as one more series.

Nothing else MUST change with the setting: the text format's answer, which has
no `_created` sample, the format an `Accept` header is answered in, and every
answer of `/probe` and of the static targets endpoint, whose series are read
from targets and have no creation time, MUST be byte for byte what they are
without it. The exporter's own reader (§ 14.1) drops `_created` samples, so an
exporter probing another's self-metrics MUST give the same series with the
setting as without.

Over OTLP the creation time MUST be the start time of the series' cumulative
points (§ 42.1), whatever the setting.

# 23. Health endpoints

Implement:

```text
/
/collectors
/health
/ready
/self-metrics
/static-targets
/probe
```

Recommended behavior:

- `/`: an HTML landing page, as Prometheus exporters usually serve, naming the
  build and linking the endpoints and `/collectors`; with the lifecycle API
  on it MUST list `/-/reload` with every method the endpoint takes, `POST`
  and `PUT`, and no other. It MUST show when the last reload that put
  something in force did, and what it changed, as § 24.1a says it, and
  before the first that the exporter has not been reloaded since it
  started. It MUST link the status page (§ 42.14a), with static targets in
  force or without them, and MUST say how many static targets failed their
  last scrape, as that page counts them, and, while the OTLP export is on,
  whether it is failing. When the static target file in force has
  `discovered_targets` entries or discovery rules, it MUST say in a tile
  the targets they make, how many sources and rules there are, those not
  yet answered and whether anything was left out, linking their section of
  the status page, and name the sources and observers failing (at most five
  named, the rest counted) in a banner; without them it MUST have no such
  tile. Only `/` itself MUST be
  the page, for `GET` and `HEAD`; another unknown path MUST still answer `404`,
  and another method `405`.
- `/collectors`: an HTML page listing the collectors in force by name, request
  type and transform, a filter box keeping those that hold its text, each
  linked to `?collector=<name>`, the page with that collector chosen: a form
  that probes a target through it and shows the answer in place. Above 1100 px
  wide the list MUST stay beside the form; below, the form MUST take
  the list's place; either way with a link back to it. The change between
  the two MUST begin at once, waiting for no answer of the exporter, MUST be
  one motion of at most a quarter of a second, or none when the browser asks
  for reduced motion, and MUST NOT blank the page on the way. The collector's
  configuration and static targets, put in when they are answered, MUST NOT
  move the form. The list beside a form MUST scroll within the window, its
  filter and its count staying in sight. Choosing one MUST NOT load the
  page again, MUST change its address to the collector's own, and the
  browser's Back MUST undo it; without the page's script the links MUST do
  the same. A name the configuration does not have MUST show the list and
  say so. The form MUST
  offer a field for the target, required when the request type needs one,
  labelled and hinted as its request type names a target and shows its forms
  (§ 42.17), and left out, saying that the collector names its own target,
  for a type that takes none; a
  timeout, 10 seconds to start with, sent as the
  `X-Prometheus-Scrape-Timeout-Seconds` header so the probe answers with its
  own error, with the page giving up a few seconds after it; for each
  parameter the collector takes, in its request or in a label value
  (§ 42.10c), a row of a name and a value, checked as `/probe` checks
  them, its name filled in and its value required unless its
  placeholder has a default, which it shows as the value's placeholder, with
  a button removing the row and one adding a row whose name suggests the
  other parameters the type takes from a probe, a value left empty not being
  sent, and without the page's script the rows still sent as they are named;
  for each header in `request.forward_headers` that can be
  forwarded, sent as `header_<name>`; and, when `request.forward_authorization`
  is set, a bearer token or a username and password, sent to `/probe` as the
  `Authorization` header and never in the URL, and not at all when left
  blank. Credential fields MUST NOT be named form fields, so a submission
  without the page's script leaves them out. A credential the collector's configuration holds MUST be named by kind
  and its value MUST NOT appear on the page. A credential typed MUST be
  forgotten when another collector is chosen. With `web.ui.debug` at `edit` or
  `full`, and only then, the page MUST have the debug tools of § 42.17, which
  post their runs to `/debug/run` and a body to pick values from to
  `/debug/decode`, and read `/debug/series`, a large run's
  further series, and `/debug/collector`, a configured collector's YAML. A
  link of another site to the page with a `target` MUST be refused (§ 42.5).
- Both pages MUST be protected like `/probe` when the exporter's Basic
  Authentication is on (§ 42.5), since they list the collectors, MUST escape
  what they show, MUST NOT be cached, MUST NOT be framed by another site
  (`X-Frame-Options: DENY` and a `Content-Security-Policy` with
  `frame-ancestors 'none'`), since the collectors page takes credentials, and
  MUST lay out at phone width.
- Every HTML page the exporter serves MUST offer in its bar a theme button
  that goes from *Auto*, the default, to *Light*, to *Dark* and back,
  its name saying the theme in force and the next. *Auto* MUST follow the
  browser's light or dark preference, and *Light* and *Dark* MUST hold
  whatever the browser prefers, `color-scheme` included, so the browser's
  own controls match. The choice MUST be kept in the browser's local
  storage and hold on every page; where the storage cannot be used, the page
  MUST still work and the choice MUST hold until the page is left. Each page
  MUST set the choice kept, as the `data-theme` attribute of its `html`
  element, from a script in its head, before it is first drawn, and a part
  of a page a script swaps in, as the status page's fragment, MUST NOT touch
  it. Without JavaScript the button MUST be hidden and the pages MUST follow
  the browser.
- Every HTML page of the exporter and the allocator MUST show an outline in
  the accent's colour on what the keyboard focuses (`:focus-visible`); its
  text colours (`--text-primary`, `--text-secondary`, `--text-muted`,
  `--accent`, `--bad`, `--warn`, `--good`) MUST read at 4.5:1 or more on
  `--bg`, `--surface-1` and `--surface-2` in both themes, each status colour
  on its pill background (`--bad-bg`, `--warn-bg`, `--good-bg`) and
  `--on-accent` on `--accent` at 4.5:1 or more, and the accent and a
  field's border (`--field`: a search box, a select, a text area) at 3:1 or
  more on the surfaces; the allocator's bar colours MUST stand out
  at 3:1 or more from both. A strip of marks MUST be told to a screen reader
  as its counts by result, in the order each first came, and its latest
  result, the marks hidden from it (`aria-hidden`); a filter's count of the
  rows it keeps MUST be a polite live region.
- The status page and the allocator's pages MUST write each moment as a
  `<time>` whose `datetime` is RFC 3339 in UTC: with its text the moment
  itself, which a page without JavaScript shows as it is, and with
  JavaScript in the browser's time, the time of day alone today and the
  date with it otherwise, its tooltip UTC and how long ago or until; with
  `class="ago"` its text how long ago, as the server wrote it, and its
  tooltip the moment in the browser's time and in UTC, after its
  `data-note`. A strip mark's tooltip MUST begin with its moment
  (`data-at`), written in the browser's time with UTC after it by the
  script. The script MUST run on the content after each refresh too, and
  MUST be one, `pagekit.LocalTimesScript`, on both.
- Every HTML page the exporter serves — `/`, `/collectors`, `/debug/otlp` and
  the status page (§ 42.14a) — MUST carry the same bar at its top, over the
  whole width and not moving when the side menu below it is folded, once,
  with the same style: the logo and the exporter's name linking back to `/`, a
  chip for each page (*Overview*, *Status* and *Collectors*), the page shown marked
  `aria-current="page"`, the documentation and the theme button; and a side
  menu with the endpoints, below 900 px wide a drawer that opens below the
  bar without covering it, its ☰ button closing it again, with a skip link to
  the page's `main` before both. Its links MUST be relative to
  the page, so they hold behind a proxy's path prefix and from the status
  page under a static targets path of several segments. A part of a page
  that a page's script swaps in, as the status page's `?format=fragment`,
  MUST NOT carry the bar or the side menu.
- Every HTML page the exporter serves MUST have one icon, in its head: the
  project's logo, `docs/logo.svg`, byte for byte, as an `image/svg+xml`
  `data:` URL, which its `Content-Security-Policy` MUST let it load
  (`img-src data:`) and which needs no request. The copy the build embeds
  MUST be checked against `docs/logo.svg` by a test, so the two cannot
  drift apart.
- Every HTML page the exporter and the target allocator serve MUST write a
  duration it shows — an interval configured, a threshold, an age, how long
  something took — in Go's form with every unit that is zero left out:
  `1m`, `1m30s`, `2h` and `1h30s`, never `1m0s`, `2h0m0s` or `1h0m30s`; a
  fraction of a second MUST be kept (`1m0.5s`), one under a second MUST be
  written as Go writes it (`500ms`), and none as `0s`; an interval
  configured MUST NOT be cut to whole seconds, as an age, how long ago
  something was, may be. One helper (`pagekit.Duration`) MUST write them
  for both programs. The JSON answers
  MUST keep their values as they are: seconds as numbers, and a duration
  held as a string, as a static target's `interval`, in Go's form (`1m0s`).

- `/health`: process is alive. MUST answer `200` for as long as the process
  serves requests. Both endpoints are what `--healthcheck` asks (§ 30).
- `/ready`: the exporter should be sent probes. It MUST answer `503`, with OTLP
  export enabled and `otlp.unready_after_failures` set to N above 0, while the
  last N exports to the current endpoint failed (§ 42.1a), until one gets
  through; from a `SIGTERM` or `SIGINT` on, while the exporter shuts down
  (§ 30); in allocator mode, until a bundle is in force (§ 42.14e); `200`
  otherwise. `otlp.unready_after_failures` MUST default to 0,
  which never makes the exporter unready over OTLP: an exporter whose exports
  fail still answers probes, and a Kubernetes pod that is not ready stops
  receiving them. The failures MUST be counted per endpoint, so a reload that
  changes `otlp.endpoint` starts the count again, and a negative value, or
  one over 1000, MUST be rejected: the status page keeps when each failure
  of a run ended, up to the most the threshold may be, to say when the
  exporter became unready under any threshold (§ 42.14a). Failing exports of
  the exporter's own log (§ 42.1b) MUST NOT make it unready. A `503` body MUST name each reason on a line of its
  own starting `not ready:`, and MUST NOT include an error's text, since the
  endpoint is never authenticated and an error can quote a path, a URL or a
  line of the configuration. A rejected reload of the configuration or of the
  static target file MUST NOT make the exporter unready, for the reason OTLP
  failures do not by default: it keeps answering probes from the
  configuration in force, and every replica rejecting the same edit would
  otherwise leave a Service without endpoints. The rejection MUST stay
  visible in `http_exporter_config_last_reload_successful` (§ 22.0b), the
  reload's `ERROR` log line and the `500` of `/-/reload`.
- `/self-metrics`: exporter self-metrics by default; the path MUST be configurable (§ 42), and the self-metrics MUST be served at that one path only.
- `/static-targets`: the latest results of the static targets by default; the
  path MUST be configurable (§ 42.14a).
- `/probe`: execute a collector against a supplied target. A request without
  `collector` MUST answer `400` saying the collector parameter is required,
  with the URL's shape, and one without a target its collector's request type
  requires MUST answer `400` naming the collector and the request type. With
  `debug=true` and `web.ui.debug: full` it MUST answer a report of the trip
  instead (§ 42.17).

`/probe`, the self-metrics path and the static targets path MUST compress
their answer with gzip when the request's `Accept-Encoding` accepts `gzip` (or
`x-gzip`, or `*`, which `gzip` or `x-gzip` named overrides) with a non-zero quality — Prometheus asks for it on every scrape — and answer
uncompressed otherwise, and for `HEAD`. A compressed answer MUST carry
`Content-Encoding: gzip` and no `Content-Length`; each of these answers, compressed or
not, MUST carry `Vary: Accept-Encoding`. Errors are compressed like any other
answer. The HTML pages, and the status page's JSON and fragment, MUST be
compressed in the same way, and MUST NOT be counted in the answer metrics. `/health`, `/ready` and `/-/reload` MUST NOT be compressed: their
answers are a line or two, and a load balancer checking health may not decode
gzip.

The gzip level MUST be `--web.gzip-level`, by default `1` (the fastest): `1`
to `9` are gzip's levels, and an answer at any of them MUST decompress to the
bytes of the uncompressed answer. `0` MUST answer these paths uncompressed
whatever the request accepts, without `Content-Encoding` and without
`Vary: Accept-Encoding`, since the answer then does not vary with it. Any
other value MUST be refused as a malformed command line, with exit status 2,
at startup and with `--dry-run`. The level MUST NOT change how OTLP exports
are compressed (`otlp.compression`). The bytes of these answers, before and after
compression, MUST be counted by endpoint in the self-metrics (§ 22,
`http_exporter_answer_bytes_total`).

The exporter's own HTTP server MUST bound what a client can hold open: request
headers within 10 seconds, the whole request within 30 seconds, and an idle
keep-alive connection closed after two minutes. The tests MAY give the headers
another time (§ 34); the exporter MUST NOT, so that its servers have the 10
seconds. A request's line and headers
together MUST be bounded at 64 KiB, a longer request being answered `431`. It
MUST NOT have a write timeout counted from the request's arrival, which would
cut off a probe that legitimately takes as long as its scrape timeout.
Instead every endpoint MUST set a write deadline of 30 seconds, a named
constant, when it starts writing its answer, status line included: a client
that has not read the answer by then MUST be dropped — its connection closed
and its handler, with the rendered answer, released — and that MUST be logged
at debug level at most, being no failure of the exporter or of a target. The
deadline MUST be the answer's alone: the time the answer took to make MUST NOT
count against it, and it MUST NOT outlive the answer on a kept-alive
connection.
