# Target requests — Path parameters

This is a part of [Target requests](REQUESTS.md), whose
[Contents](REQUESTS.md#contents) lists the sections of every part.

---

## Path parameters

A collector's `request.path` can carry placeholders that the scrape fills
in. One collector can then serve targets whose paths differ only by a value
that the scrape knows, such as a tenant, a region or an API version:

```yaml
collectors:
  - name: legacy_text
    request:
      type: http
      path: /api/{{param_tenant}}/v{{param_version:2}}/status
```

```text
/probe?target=http://legacy.us.example:8080&collector=legacy_text&param_tenant=acme
  -> GET http://legacy.us.example:8080/api/acme/v2/status
```

A placeholder is `{{param_<name>}}`, and it is filled by the probe parameter
of exactly the same name, `param_<name>`. Names are letters, digits and
underscores after `param_`. The prefix keeps them separate from the probe's
own parameters (`target`, `collector`, `path`, `method` and the rest), so no
name is reserved.

**Defaults.** Anything after a colon is the default: `{{param_version:2}}`
binds `2` when the probe does not supply `param_version`. The default is
optional.

- A placeholder with no default that the probe does not supply fails the
  probe with `400 Bad Request`, which names the parameter, before the target
  is contacted. A request sent with the placeholder unfilled would reach a
  path that nobody configured.
- An empty value (`param_tenant=`) counts as not supplied, so it takes the
  default, or fails if there is none.
- An explicit empty default, `{{param_suffix:}}`, is allowed and binds
  nothing.

**Escaping.** A value is always one path segment.

- It is escaped, so `a/b` is sent as `a%2Fb` and does not become two
  segments. `?`, `#`, spaces and non-ASCII characters are escaped in the
  same way.
- A `%` in a value is always a percent sign, so `50%2F` is sent as
  `50%252F`. An escape written in the path around the placeholder is
  [sent as written](REQUESTS.md#the-request-url).
- The values `.` and `..` are rejected with `400`, because a server that
  resolves them would serve a different path from the one configured.
- Defaults are escaped in the same way, and a default of `.` or `..` stops
  the exporter at startup, because no probe could use it.
- A `localfile` or `sshfile` path holds a default to the same rules as a
  value, so a default with `/` or `\` in it
  [stops the exporter too](LOCALFILE.md#which-file-is-read).

**Mistakes are errors, not fallbacks.** A `param_` parameter that the
collector does not use, in its path or in another place that takes
placeholders, is rejected with `400`. So is one given twice. The first is
almost always a misspelling: with `{{param_tenant:acme}}`, a probe that
sends `param_tenat=globex` would otherwise succeed against the default
tenant and report `acme`'s numbers as `globex`'s.

**Scope.** Placeholders are bound in the collector's `request.path`, for an
`http` collector in its
[body, header values and query values](#in-the-body-headers-and-query), and
in the collector's [fixed label values](#in-label-values).

- A `path` probe parameter replaces the whole path and is used exactly as
  given, and a `body` probe parameter replaces the body in the same way. A
  `param_` parameter that only they would have used then has nothing to fill
  and is rejected. One that also fills a label value still has that to fill,
  and is accepted.
- `{{` always opens a placeholder in `request.path`. Anything that is not a
  well-formed `{{param_<name>}}` or `{{param_<name>:<default>}}` stops the
  exporter at startup, with an error that names the collector.

**Environment variables.** Placeholders use `{{…}}` so that they never
collide with the `${NAME}` references that
[`--config.expand-env`](CONFIGURATION-FILES.md#environment-variables) substitutes.
The environment is read once, when the file is loaded; path parameters are
bound on every probe. The two can be combined, so a default can come from
the environment:

```yaml
path: /api/{{param_tenant:${DEFAULT_TENANT}}}/status
```

With `--config.expand-env` off, that reference is left unexpanded in the
default, and the exporter refuses to start instead of binding
`${DEFAULT_TENANT` and leaving a stray brace in the path.

**Caching and self-metrics.** Every probe parameter is part of the response
cache key, so two tenants never share a cached result. The per-request
self-metrics label a request with the placeholder, not the value:
`url="http://legacy.us.example:8080/api/{{param_tenant}}/v{{param_version:2}}/status"`.
The value is a tenant or an account, which labels already keep out of the
query string, and one series per value would be unbounded.

**Static targets.** A [static target](STATIC-TARGETS.md) is scraped on the
exporter's own timer, with no probe to supply a value, so it gives its
values under `params`:

```yaml
targets:
  - name: acme_checkout
    collector: graphql_status
    target: https://api.example
    params:
      param_tenant: acme
      param_service: checkout
```

Every placeholder of the collector, in its request or in a
[label value](#in-label-values), must then be filled, by `params` or by a
default, and every entry of `params` must fill one. Otherwise the exporter
refuses to start, with an error that names the target, the collector and the
parameter. The target's own `request` block (its `path`, `body` and
`headers`) is literal and cannot use placeholders, and neither can its own
`labels`.

From a Prometheus Operator monitor, the values go in `params` like any other
probe parameter:

```yaml
params:
  collector: [legacy_text]
  param_tenant: [acme]
```

### In the body, headers and query

The same placeholders work in an `http` collector's `request.body`, in the
values of `request.headers` and in the values of `request.query`. They are
filled by the same probe parameters, with the same defaults, and refused
with the same `400` when one is missing or unused. One collector can then
talk to a GraphQL or JSON-RPC endpoint, or to an API that takes its tenant
in a header:

```yaml
collectors:
  - name: graphql_status
    request:
      type: http
      method: POST
      path: /graphql
      headers:
        Content-Type: application/json
        X-Tenant: "{{param_tenant}}"
      query:
        region: "{{param_region:eu}}"
      body: '{"query": "query($s: String!, $n: Int!) { status(service: $s, limit: $n) { up } }", "variables": {"s": {{param_service|json}}, "n": {{param_limit:10|number}}}}'
```

```text
/probe?target=https://api.example&collector=graphql_status&param_tenant=acme&param_service=checkout
  -> POST https://api.example/graphql?region=eu
     X-Tenant: acme
     {"query": "…", "variables": {"s": "checkout", "n": 10}}
```

**Each place has its encoding.** A value is written in the form that its
place requires, so a probe parameter fills in a value and cannot change the
structure of the request:

| Where | Written as |
| --- | --- |
| Header value | As given; a value with a control character, such as a line break, is refused with `400`, so it can never end the header and start another. |
| Query value | Encoded as a query value: `us&x=1` stays one value and adds no parameter. |
| Body, `{{param_x\|json}}` | A JSON string, quoted and escaped: `a "b"` becomes `"a \"b\""`. |
| Body, `{{param_x\|number}}` | A JSON number, refused with `400` unless it is one: `12; DROP` is not. |
| Body, `{{param_x\|form}}` | URL form encoded, for `application/x-www-form-urlencoded` bodies. |
| Body, `{{param_x\|xml}}` | Escaped XML text, for SOAP and other XML bodies. |
| Body, `{{param_x}}` or `{{param_x\|raw}}` | Exactly as given. Use it only where the template itself is the structure and the value comes from your own monitors. |
| gRPC `message`, `metadata` value | The body's filters in the message, which is JSON, so only `\|json`, `\|number` and `\|raw`; a metadata value as a header value. See [gRPC](GRPC.md#placeholders). |
| Graphite target | As given, and only letters, digits and `_ - . : @ % + ~`; anything else — a quote, a comma, a bracket, a glob — is refused with `400`, since Graphite expressions have no escaping. See [Graphite](GRAPHITE.md#placeholders). |

The filter follows the default, if there is one:
`{{param_limit:10|number}}`. Filters exist only in the body. A header or
query value has one encoding and always gets it, so a filter there stops the
exporter at startup.

A default is held to the same rules as a value, when the configuration
loads. A default that its place refuses (`{{param_limit:ten|number}}`, a
header default with a line break in it, a glob as the default of a Graphite
expression) stops the exporter at startup, with an error that names the
collector, the field and the parameter. If it were loaded, it would answer
`400` to every probe that left the parameter out, and blame the probe for
the configuration's mistake.

**The body's own braces.** In a body, a header value or a query value, `{{`
opens a placeholder only when `param_` follows it, because a body may
contain its own braces. `{{ param_x }}` with spaces is refused at startup
instead of being sent as text. A brace before a placeholder is a brace:
`{{{param_x}}}` is sent as `{`, the value and `}`, which a list in a
Graphite expression needs, `app.{{{param_host}},db}.cpu`. Header names and
query names cannot hold placeholders.

**Only there.** Placeholders are filled in the places above, in a `sql`
collector's `database` and `args` ([SQL](SQL.md)), in the collector's
[fixed label values](#in-label-values), and nowhere else. A `{{param_...}}`
in any other setting of a collector would be used as written: the token
would be sent with the braces in it, and the value mapped to
`{{param_region}}`. Such settings are `bearer_token`, `basic_auth`, a
credential or TLS file, `tls.server_name`, a `value_map`, a label's name, a
`rename_labels` target, and a prometheus transform's `include` and
`exclude`. A placeholder there therefore stops the exporter at startup, with
an error that names the field:

```text
collector "api" request.bearer_token has a {{param_...}} placeholder, which is not filled in there and would be used as written; a probe's parameters fill placeholders only in the request's path, body, header and query values, a grpc message and metadata values, a graphite collector's targets, a sql collector's database and args, and the label values of transform.labels and of a metric rule's static label
```

To send a token that the probe supplies, put it in a header value:
`headers: {Authorization: "Bearer {{param_token}}"}`.

Three kinds of field are written in their own language and are not searched
for placeholders, because the same characters belong to that language there:

- Python, in `transform.script` and `transform.pre_script`, where an
  f-string writes a literal brace as two (`f"{{param_x}}"`);
- a metric's `items` and `expression` and a label's `expression`, where a jq
  string or a regex may hold the text;
- a metric's `description`, which may say that the path takes
  `{{param_tenant}}`.

None of them is filled in either: a placeholder written in an expression is
evaluated as the text it is.

The values are part of the response cache key, like every probe parameter.
The per-request self-metrics never carry them: the `url` label has no query
string, and the body and headers are not labels at all.

### In label values

A placeholder is also filled in the two places where a collector writes a
fixed label value: the values of
[`transform.labels`](METRICS.md#collector-wide-labels), and the
`value` of a metric rule's static label. One collector can then label its
series with a value that only the scrape knows, such as the tenant it was
asked about or the region that a monitor stands for:

```yaml
collectors:
  - name: tenant_status
    request: {type: http, path: "/api/{{param_tenant}}/status"}
    transform:
      type: jq
      labels:
        tenant: "{{param_tenant}}"
        region: "{{param_region:eu}}"
    metrics:
      - name: status_up
        expression: .up
        labels:
          - {name: source, value: "api-{{param_tenant}}"}
```

```text
/probe?target=https://api.example&collector=tenant_status&param_tenant=acme
  -> GET https://api.example/api/acme/status
     status_up{region="eu",source="api-acme",tenant="acme"} 1
```

<!-- request-types: all -->
One parameter may fill the request and the labels alike, as `param_tenant`
does here, or a label alone, in a collector whose request has no placeholder
at all. It works with every request type — `http`, `grpc`, `graphite`,
`localfile`, `sshfile`, `sql`, `dns`, `tlscert`, `ntp`, `kubernetes`,
`s3file`, `redis`, `tcp`, `ldap`, `sshexec`, `icmp` and `snmp`, and the opt-in `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `radius`, `whois`, `sip`, `amqp`, `nats`, `kafka`, `ipmi`, `mongodb`, `jmx`, `gcpmonitoring`, `modbusrtu`, `bacnet`, `opcua`, `solarmanv5`, `chrony` and `gnmi` — and under every transform: `transform.labels` are applied
after every transform, a `python` one included, and a rule's `value` is
filled wherever a rule's label has one, which is every transform but
`python`, whose rules [set no label
value](METRICS.md#long-label-values). A `python` script reads the
parameters itself, as [`params`](#in-expressions).

<!-- /request-types -->

**Written as in a header value.** A label value holds `{{param_<name>}}` or
`{{param_<name>:<default>}}`, any number of them, among the value's own
text: `rack: "{{param_dc}}/{{param_rack:r1}}"`. `{{` opens a placeholder
only when `param_` follows it, so any other braces are text and are exported
as written. A brace before a placeholder is a brace, so `"{{{param_dc}}}"`
filled with `ams` is `{ams}`. Two things stop the exporter at startup, with
an error that names the collector and the label: `{{ param_x }}` with a
space after the braces, and a filter, because a label value is written in
one way, as it is given:

```text
collector "tenant_status" transform.labels.tenant placeholder {{param_tenant|json}} has a filter; a label value is written one way, as it is given, so write the placeholder without a |, which a default cannot hold either
```

A label's name cannot hold a placeholder. Neither can the `value` of a label
that also sets `expression`, which is refused whatever its value says. A
label with a placeholder in its `value` takes neither `required`, which is
for a label that an expression reads from the response, nor its own
`value_map`, like every label with a `value`. Either have the probe send the
value that is wanted, or set the `value_map` on a label of that name that
another rule of the same metric name reads with an expression: that maps the
label for every rule of that name.

**As given.** Nothing of a value is escaped when it is filled in, and
nothing is refused for the characters it holds. The exposition formats
escape a quote, a backslash and a line break where they write a label, as
for any label. The only value refused is text that is not valid UTF-8, which
no label value may be: such a probe is answered `400` with an error that
names the parameter.

**The probe's rules are the request's.** A placeholder with no value and no
default answers `400`, with an error that names the parameter and the label,
before the target is contacted:

```text
transform.labels.tenant needs param_tenant, which the probe did not supply and which has no default; add &param_tenant=<value> to the probe, or give it a default as {{param_tenant:<default>}}
```

An empty value (`param_tenant=`) counts as not supplied, so it takes the
default, or fails if there is none. An explicit empty default,
`{{param_suffix:}}`, binds nothing. A label whose whole value is then empty
is left off the series, like a label with an empty value everywhere else:

- For `transform.labels`, the label is left out. A series that has its own
  label of that name keeps it, where a non-empty value would replace it.
- For a rule's label, the rule does not set the label. The series has none,
  and a series that a `prometheus` rule passes on keeps the label of that
  name that the target gave it.

**Used, and unused.** A parameter that fills a label is used, so it is not
refused as unused even when the request names no placeholder. A `path`,
`body` or `message` probe parameter that replaces a templated part of the
request removes the request's use of a parameter, never a label's. A
parameter that no place uses is still answered `400`, as is one given twice.

**The same as the text written.** Everything that reads a label's value
treats a filled value exactly like the same text written in the
configuration:

- `limits.max_label_value_length`. A longer value fails the scrape in the
  validation, unless the label is cut:
  [`truncate: true`](METRICS.md#long-label-values) on it, or on the
  label of that name in another rule of the metric's name, cuts it, after
  any `value_map`;
- `remove_labels` and `rename_labels` and their order;
- a `value_map` of the rule's name;
- `name_escaping`;
- `limits.max_labels_per_metric`;
- the check for a series made twice.

**When the configuration loads**, rules are compared as they are written
([Two rules that are the same rule](CONFIGURATION.md#two-rules-that-are-the-same-rule)).
Two rules that differ only by `value: "{{param_a}}"` and
`value: "{{param_b}}"` are two rules, and load. A probe that gives both
parameters the same value makes them the same series, and that scrape fails
like any scrape with a duplicate series, `validation failed: duplicate
metric series "status_up"`.

The only length check that can be made at load time is made on the value as
a probe without parameters fills it: each placeholder is replaced by its
default, or by nothing where it has none. A value that is too long by its
own text and defaults would fail every probe that leaves the parameters out:

```text
collector "tenant_status" transform.labels "tenant" is 612 bytes once its placeholders take their defaults, longer than limits.max_label_value_length 500, so every series of a probe that gives them no other value would fail validation; shorten the text or the defaults, or raise the limit
```

Where a `value_map` of the rule's name maps a rule's label, the value is
measured after the map. A `"*"` entry longer than the limit is what every
value that the probe gives and the map does not list becomes. It is
therefore refused whatever the defaults are, unless the label is cut at the
scrape (`truncate: true` on it, or on the label of that name in any rule of
the metric's name):

```text
collector "tenant_status" metric "status_up" label "tenant" value holds {{param_...}} placeholders, and the value_map of the metric's name maps every value it does not list, by its "*" entry, to 612 bytes, longer than limits.max_label_value_length 500, so every series of a probe that gives a value not listed would fail validation; shorten the "*" entry or take it out, set truncate: true on the label, or raise the limit
```

A longer entry that the map lists is refused only where the defaults give
its key, because every probe that leaves the parameters out then gives it.
Otherwise the configuration loads, and a probe that gives that key fails its
scrape in the validation, like a probe that gives any long value.

**Static targets.** The `params` of a [static target](STATIC-TARGETS.md)
fill a label's placeholders exactly as they fill the request's, and the file
is held to both when it loads: every placeholder of the collector, in the
request or in a label, must be filled by `params` or a default, and every
entry of `params` must fill one. The target's own `labels` stay literal.

**Caching.** Every probe parameter is part of the
[response cache](RUNNING.md#response-caching) key, and of what makes
two probes [identical](RUNNING.md#identical-probes-share-one-request),
whether it fills the request or only a label. Two probes that differ only in
a label's parameter never get each other's series: not from the cache, not
as the stale result that `cache.stale_if_error` answers a failed trip with,
and not by sharing one request while both are in flight.

**Cardinality.** Each distinct value is a separate set of series in
Prometheus. The values should therefore come from the `params` of your own
monitors (a known list of tenants or regions) and not from whoever can reach
`/probe`. The exporter itself keeps a value only where it keeps any probe's
parameters and series, each within a bound:

- in the response cache, which `limits.max_cache_entries` bounds;
- in the [failure log](LOGGING.md#repeated-failures), which remembers a
  failing probe, with its parameters, until it recovers or has not failed
  for an hour, for at most 10,000 failing things;
- with the [OTLP export](OTLP.md) on, in the data points that wait for the
  next export, which [`otlp.max_pending_points`](OTLP.md#delivery) bounds;
- with the OTLP export on, in the start times of the exported counters,
  histograms and summaries. Each is kept until its series has not been
  exported for an hour. There are at most twice `otlp.max_pending_points` of
  them, each identified by at most 256 bytes of its series, or by a digest
  of a longer series.

The per-request self-metrics never carry a value. A collector whose label values
hold no placeholder pays nothing for the feature. One that has some makes a
copy of its labels for each probe.

### In expressions

A `jq` or `yq` expression of a metric rule reads the probe's parameters as
`$params`, an object with each `param_<name>` that the probe gave, by name:

```yaml
metrics:
  - name: queue_jobs
    items: .queues[] | select(.name == $params.queue)
    expression: .jobs
    labels:
      - name: region
        expression: $params.region // "eu"
```

```text
/probe?collector=queues&target=https://broker.example&param_queue=mail
```

A value is text. A parameter that the probe did not give, or gave empty, is
`null`, so an expression states what happens without it, as `// "eu"` does
above.

- A collector accepts the parameters that its expressions read by name,
  `$params.queue` or `$params["queue"]`, in addition to those that its
  placeholders name. Any other is refused as
  [a mistake](#path-parameters).
- A collector whose expression reads `$params` in another way, as a whole or
  by a computed name, accepts any parameter.
- A [static target's `params`](STATIC-TARGETS.md) are read in the same way,
  and probes that differ in a parameter are cached separately.
- `$params` is `null` in the expressions of pagination and logins.

A Python script (a `python` transform's or a `pre_script`) reads the same
parameters as `params`, a dict with each one by name:

```yaml
transform:
  type: python
  script: |
    for queue in data["queues"]:
        if params.get("queue") in (None, queue["name"]):
            metric(name="queue_jobs", value=queue["jobs"], labels={"queue": queue["name"]})
```

A collector accepts the parameters that its script reads as
`params["queue"]` or `params.get("queue")`, and any parameter when the
script uses `params` in another way, as a whole or with a computed name.

### Dates and times

Many APIs need a date or a time in the request: the day of a daily summary,
the start of a history window, the hour of an electricity price. A clock
placeholder writes the time of the scrape. It can stand wherever a
`{{param_<name>}}` placeholder can, in any request type:

```yaml
collectors:
  - name: daily_summary
    request:
      type: http
      path: /usersummary/daily/{{date@Europe/Sofia}}
      query:
        from: "{{datetime:-1d/d}}"
        to: "{{datetime/d}}"
```

A scrape at 22:30 UTC on 9 November 2026 requests
`/usersummary/daily/2026-11-10?from=2026-11-08T00:00:00Z&to=2026-11-09T00:00:00Z`
(the query values are encoded like every query value): in Sofia, it is
already the 10th.

A clock placeholder is the name of its format, followed by these optional
parts in this order: a [last success](#since-the-last-success) to start
from, an offset, a truncation and a time zone:
`{{name[~last_success(fallback)][:offset][/unit][@zone]}}`.

| Name | Writes, at 22:30:15.25 UTC on 9 November 2026 |
| --- | --- |
| `date` | `2026-11-09` |
| `date_compact` | `20261109` |
| `date_eu` | `09.11.2026` |
| `date_us` | `11/09/2026` |
| `date_imap` | `9-Nov-2026`, as an IMAP search writes a date |
| `month` | `2026-11` |
| `year` | `2026` |
| `time` | `22:30:15` |
| `datetime` | `2026-11-09T22:30:15Z`, RFC 3339 |
| `datetime_ms` | `2026-11-09T22:30:15.250Z`, RFC 3339 with milliseconds |
| `unix` | `1794263415`, seconds since 1970 |
| `unix_ms` | `1794263415250`, milliseconds since 1970 |

**Offset.** After a colon, `+` or `-` and one or more amounts of `w`
(weeks), `d` (days), `h`, `m` and `s`: `{{date:-1d}}` is yesterday,
`{{date:+1w}}` is a week from today, and `{{datetime:-1d12h}}` is a day and
a half ago. Weeks and days are calendar days in the zone, so `-1d` is
yesterday's date even on the day when summer time starts or ends. Hours,
minutes and seconds are elapsed time. An amount is at most 100000.

**Truncation.** After a slash, `d`, `h` or `m`: the start of the day, hour
or minute that the moment falls in, in the zone, applied after the offset.
`{{datetime:-1d/d}}` is midnight at the start of yesterday, and `{{unix/h}}`
is the start of this hour, in seconds.

**Time zone.** After an at sign, an IANA name such as `Europe/Sofia` or
`America/New_York`, `UTC`, or `Local`, the zone that the exporter runs in.
It is UTC when left out. The zone decides which day it is and how `datetime`
writes its offset: `{{datetime@Europe/Sofia}}` is
`2026-11-10T00:30:15+02:00`. The exporter includes the time zone database,
so every name works in a container without one.

**Filters.** In a body, a clock placeholder takes a filter as a
`{{param_...}}` placeholder does: `"day": {{date|json}}` writes
`"day": "2026-11-09"`, and `"since": {{unix_ms:-1h|number}}` writes a
number. A format that its place cannot write is refused when the
configuration loads, as a default would be: `{{date|number}}`, and a
`date_us` in a `localfile` path, whose slashes would be directories.

**One moment per scrape.** Every clock placeholder of a scrape uses one
moment, read when the scrape starts. `{{date}}` in the path and
`{{datetime}}` in a query value are of the same day even a second before
midnight, and a retry and a later page send the values that the first
request sent.

**Not a probe parameter.** No probe gives a clock placeholder a value, the
collectors page asks for none, and a probe parameter named `date` has
nothing to do with the request.

- A [static target](STATIC-TARGETS.md#dates-and-times-in-a-parameter) may
  write clock placeholders into the values of its own `params`.
- A clock placeholder may not stand in a [label value](#in-label-values): a
  label that changes with the clock is a new series every day, hour or
  second.
- Like a `{{param_...}}` placeholder, it is recognised outside a path only
  when the name follows the two braces directly, so `{{ date }}` and
  `{{dates}}` in a body are text.

**Caching.** A [cached](RUNNING.md#response-caching) answer is kept
for its `cache.ttl` whatever the clock says. A collector whose request asks
for today's date, cached for an hour, may therefore answer with yesterday's
data for the first hour of the day. Keep the TTL short compared with the
unit that the request changes by.

A cached answer is not
[revalidated](RUNNING.md#revalidating-expired-responses) when its
request holds a clock placeholder, the collector's or a static target's. The
validators of yesterday's answer say nothing about today's, and a target
asked with `If-Modified-Since` would answer today's request with `304`,
which would keep yesterday's answer for it. The `url` label of the per-request
self-metrics keeps a placeholder of the path as it is written.

### Since the last success

An API that answers with what happened in a window of time (activities,
events, log lines, orders) is best asked for each stretch of time once: from
where the last successful scrape ended, to now. `~last_success`, after a
clock placeholder's name, starts the placeholder from the time of the last
successful scrape of the same collector, target and parameters, instead of
from the time of the current scrape:

```yaml
collectors:
  - name: new_events
    request:
      type: http
      path: /api/events
      query:
        from: "{{datetime~last_success(-1h)}}"
        to: "{{datetime}}"
```

The first scrape asks for the last hour, which is the fallback in the
parentheses. Each scrape after a successful one asks from the `to` that the
successful one sent. The time of a scrape is read once, when it starts, so
the windows meet with no gap and no overlap. A scrape that fails, or that
carries on past a failed stage under `error_handling`, moves nothing, and
the next scrape asks for its time again.

- **The fallback is required**: `-` and amounts like an offset's,
  `~last_success(-1h)`, `~last_success(-1d)`. It is where the window starts
  while there is no last success: on the first scrape of a target, of a new
  value of a parameter, and after the exporter starts, because the times are
  kept in memory. A reload keeps them.
- **The other parts apply after it.** `{{datetime~last_success(-1h):-5m}}`
  starts five minutes before the last success, which gives an overlap for an
  API whose events arrive late. `{{date~last_success(-1d)@Europe/Sofia}}` is
  the day of the last success, in Sofia. Truncate both ends in the same way,
  or the windows overlap or leave gaps: a `from` of
  `{{datetime~last_success(-1h)/m}}` meets a `to` of `{{datetime/m}}`.
- **Each target has its own.** A probe's last success is that of its
  collector, target, `method`, `path`, `body`, `message` and `param_<name>`
  parameters, and of the headers forwarded with it, so each of two tenants or
  credentials has its own; a probe whose forwarded token is changed starts
  from the fallback. A static target
  has its own, and a parameter value of the target may hold `~last_success`
  too. A [debug](AUTHENTICATION.md#debugging-collectors) run starts from the
  last success and stores none. An answer from the
  [response cache](RUNNING.md#response-caching) is not a scrape and
  moves nothing.
- **One asker for each window.** A window is given once, to whichever scrape
  succeeded. Two Prometheus servers that probe the same target each get
  every other window. Each of several exporter replicas behind one Service
  keeps its own last success, so their windows overlap. In either case, make
  the target a [static target](STATIC-TARGETS.md): the exporter asks on its
  own schedule, once, and every Prometheus reads the same answer. With the
  [target allocator](ALLOCATOR.md), a static target that moves to another
  replica starts there from its fallback, as after a restart.
- **What a success is.** A scrape succeeds when it is answered with metrics.
  A `HEAD` of `/probe`, which runs the probe and reads no body, therefore
  moves the window. So does a scrape in which a rule failed under
  `error_mode: log` or `ignore` and its metric was left out. Give a rule
  whose window must not be lost
  [`error_mode: fail`](METRICS.md#when-a-metric-cannot-be-extracted),
  which fails the scrape and keeps the window for the next one.
- **There is no cap.** A target that failed for a day is asked for the whole
  day at its next success. The exporter keeps the last success of at most
  10,000 collectors, targets and parameters. Beyond that it forgets the one
  stored longest ago, which then starts from its fallback.
