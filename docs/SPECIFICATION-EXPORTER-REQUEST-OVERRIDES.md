# Exporter Specification — Request Overrides

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 42.10 Per-scrape request overrides

Collector target requests MAY configure TLS verification and trust material:

```yaml
request:
  tls:
    ca_file: /etc/prometheus/tls/ca.crt
    cert_file: /etc/prometheus/tls/client.crt
    key_file: /etc/prometheus/tls/client.key
    insecure_skip_verify: false
```

`request.tls.insecure_skip_verify` MUST default to `false`. When set to
`true`, only server certificate verification is disabled; TLS remains enabled
and the exporter MUST retain TLS 1.2 or newer. This setting SHOULD be avoided
unless the target's certificate cannot be validated through configured or
system trust roots.

`request.tls.server_name` MUST set the name the certificate is checked against,
and the SNI sent, for a target addressed by something its certificate does not
name. A `Host` in `request.headers`, or in a static target's, MUST be the
host the request is sent with, as Go sends only the request's own host and
ignores a `Host` header. A literal header value holding a control character
other than tab MUST be refused at load, collector and static target alike,
since it could never be sent. So MUST an inline `bearer_token`, sent as the
`Authorization` header or the `authorization` metadata, and an inline
`basic_auth` `username` or `password`, which RFC 7617 does not let hold one,
of a collector and a static target of every type that takes them, naming
the key and the character and never the value, and saying that a line break
at the end is usually one the Secret or the variable ended with and that the
key's `_file` form trims it. A credential file is read at the request and
trimmed (§ 42.6).

A `request.path` of an `http`, `graphite` or `jmx` collector MUST NOT hold `?` or `#`:
it is joined onto the target as a path, so they would be sent escaped. It
MUST be refused at load naming `request.query`, and so must a static target's
`request.path`; a `path` probe parameter holding either MUST be answered `400`.
A `localfile` path names a file and MAY hold both. A static `http` target
whose scheme `allowed_schemes` does not allow MUST be refused at load, and so
MUST a static `http`, `graphite` or `jmx` target whose URL's port is 0 or past
65535, naming the port and not the URL, which may carry credentials, as a
`grpc` or `sshfile` target's port out of that range is.

Joining `request.path` onto a target MUST keep the target's own escapes, so a
`%2F` inside a segment is sent as written rather than decoded into a new
segment. A header name that is not an HTTP token, and two names equal once
canonicalised, MUST be refused at load, in a collector and a static target. A
`tls` block setting only one of `cert_file` and `key_file` MUST be refused at
load.

The collector configuration MUST support a raw `request.body` value for
requests whose method accepts a body. The value MUST be sent as provided and
MUST NOT be restricted to JSON. The collector configuration MUST NOT contain a
`request.timeout` field.

The `/probe` endpoint MUST accept these optional query parameters for a
single scrape:

```text
method=<GET|POST|PUT|PATCH|DELETE|HEAD>
path=<request path>
timeout=<positive Go duration>
body=<raw request body>
insecure_skip_verify=<true|false>
follow_redirects=<true|false>
enable_http2=<true|false>
new_connection=<true|false>
ip_family=<ip4|ip6|prefer_ip4|prefer_ip6>
```

No parameter sets the collector's `request.retry`: whoever can reach `/probe`
MUST NOT be able to make a trip retry more often, or sooner, than its
collector or static target says.

When supplied, these parameters MUST override the selected collector's
`request.method`, `request.path`, and `request.body`. The `timeout` parameter
MUST bound the target request with a child context of the incoming scrape
context. When it is absent, the target request MUST use the incoming scrape
context directly, so the Prometheus scrape timeout is the effective request
deadline. The `insecure_skip_verify` parameter MUST override
`request.tls.insecure_skip_verify` only for the current target request. Invalid
methods, timeout values, or boolean values MUST return HTTP 400 before the
target is contacted. Disabling certificate verification is an explicit
security trade-off and MUST be documented as unsafe for general use.

The chart values that render these overrides onto a monitor are specified in
[SPECIFICATION-CHART.md](SPECIFICATION-CHART.md) § 42.10.

## 42.10a Path parameters

A collector's `request.path` MAY contain placeholders bound from the probe, so
one collector serves targets whose paths differ only by a per-scrape value:

```yaml
request:
  path: /api/{{param_tenant}}/v{{param_version:2}}/status
```

A placeholder MUST be written `{{param_<name>}}` or
`{{param_<name>:<default>}}`, where `<name>` is one or more letters, digits or
underscores. It MUST be filled from the `/probe` query parameter of exactly the
same name, `param_<name>`. The shared `param_` prefix keeps these parameters
disjoint from the probe's own (`target`, `collector`, `path`, `method`,
`timeout`, `body`, `header_*`, the retry and transport overrides), so no name
needs to be reserved.

`{{` MUST always open a placeholder in `request.path`. A path that contains `{{`
not forming a well-formed placeholder — unclosed, a name without the `param_`
prefix or with other characters, or a default containing `{` or `}` — MUST be
rejected at startup and on reload with a message naming the collector. A default
containing a brace almost always means an environment reference left unexpanded,
and the message MUST say to run with `--config.expand-env`. A literal `}}` with
no opening `{{` is ordinary text.

For each placeholder, the value MUST be the probe parameter when it is given and
non-empty, otherwise the default when one is written, otherwise the probe MUST
fail with `400 Bad Request` naming the parameter, before the target is contacted
and before anything is counted against it. An empty probe value MUST be treated
as not given. A default MAY be empty, `{{param_suffix:}}`, and then binds
nothing.

A bound value MUST occupy exactly one path segment: it MUST be escaped as a path
segment, so that `/`, `?`, `#`, spaces and non-ASCII characters are
percent-encoded rather than changing the structure of the URL, and binding MUST
happen after the path is joined and cleaned, so that cleaning cannot rewrite a
value. A `%` in a value MUST be escaped too, as `%25`, whatever follows it:
only an escape written in the path itself is sent as written (§ 4). The values `.` and `..` MUST be rejected with `400`, since escaping cannot
make them safe and a server resolving them would serve a different path; a
default of `.` or `..` MUST be rejected at load, naming the collector and the
parameter. A request type that holds a value to more MUST hold a default to
the same, by the same check: a `localfile` path (§ 5.1) MUST reject at load a
default that is `.` or `..` or holds `/`, `\` or NUL, naming the collector,
the parameter and the default.

The probe MUST also be rejected with `400` when a `param_` parameter is given
more than once, or when nothing of the collector uses it: its path, the
places of § 42.10b, or a label value (§ 42.10c). The latter is
almost always a misspelling, and with a default in place a misspelled parameter
would otherwise succeed against the default and report one tenant's data as
another's. A parameter an expression of the collector's rules reads as
`$params` (§ 17) is used too, and the refusal by a collector that has such
an expression MUST say that none reads the parameter. The refusal MUST name the places a placeholder of the collector
can stand in, which are those of its request type and its label values, and
no place its type does not have: the path, the body and the header and query
values of an `http` collector; the expressions, the path and the header and
query values of a `graphite` one; the message and the metadata values of a
`grpc` one; the path of a `localfile` one.

Path parameters MUST be bound only in the collector's `request.path`. A `path`
probe parameter replaces that path and MUST be used as given, and a `param_`
parameter sent with it that only the path used is unused and therefore
rejected.

Path parameters and environment references (§ 42.15a) MUST NOT overlap
syntactically. Environment references are expanded once, when the file is
read; path parameters are bound on every probe. They MUST compose, so a
default may be an environment reference expanded at load time:
`{{param_tenant:${DEFAULT_TENANT}}}`.

Every path parameter is part of the response cache key (§ 42.13), so two probes
differing only in a path parameter MUST NOT share a cache entry.

The per-request self-metrics `url` label (§ 22.1) MUST show a bound placeholder as
written, not its value. A value is typically a tenant or an account, which the
label already keeps out of the query string, and one series per value would be
unbounded.

A static target (§ 42.14) has no probe to supply a value; it MAY give
values under `params`, a map of `param_<name>` names to values, which fill the
collector's placeholders as the probe parameters of the same names would. Its
own values — `target`, `request.path`, `request.body` and header values —
MUST NOT contain a placeholder: they are sent as written, and one would reach
the target as text. The file MUST be refused when it loads, naming the target
and the field; in `request.path` any `{{` is refused, as in a collector's path,
and elsewhere `{{` followed by `param_`, spaces allowed between, so a JSON
body's own braces are not. The check MUST run after environment expansion
(§ 42.15a), so a placeholder a variable supplies is refused too. Every
placeholder of the collector — in its request's path, body, header and query
values, and in its label values (§ 42.10c) —
MUST be filled by `params` or a default, and every entry of `params` MUST fill
one and be a valid name; any other combination MUST be rejected at startup with
a message naming the target, the collector and the parameter. `params` MUST be
part of the target's cache key. A target's own `labels` are literal: a
placeholder there MUST NOT be filled.

## 42.10b Placeholders in the body, headers and query

An `http` collector's `request.body`, the values of `request.headers` and the
values of `request.query` MAY contain the placeholders of § 42.10a, filled by
the same probe parameters with the same defaults; a missing value, one given
twice and one no placeholder of the request or of a label value (§ 42.10c)
uses MUST be refused with `400` before the target is contacted. In these fields `{{` MUST open a placeholder
only when `param_` follows it, and `{{` followed by spaces and `param_` MUST be
rejected at load. Every `{{` that `param_` follows opens one, whatever
stands before it: a brace directly before a placeholder is text, so
`{{{param_x}}}` MUST be filled as `{`, the value and `}`, and
`{{{ param_x}}` MUST be rejected at load as `{{ param_x}}` is. A header
name or query name containing `{{` MUST be rejected at load. When the
`body` probe parameter replaces the body, its placeholders
MUST NOT be bound, and a parameter only they use is unused.

Each value MUST be written as its place requires:

- a header value MUST be refused with `400` when it contains a control
  character other than tab;
- a query value MUST be encoded as one query value;
- in the body, a placeholder MAY name a filter after its default,
  `{{param_name:default|filter}}`: `json` writes a JSON string, quoted and
  escaped; `number` writes the value only if it is a JSON number and MUST
  refuse it with `400` otherwise; `form` writes it URL form encoded; `xml`
  writes it as escaped XML text; `raw`, or no filter, writes it as given.

A filter MUST be rejected at load outside the body, and an unknown filter
anywhere. A default MUST be held to the rule of its place at load: one its
place refuses — a default that is no number under `number`, one with a
control character in a header or a gRPC metadata value, one a Graphite
expression cannot hold — MUST be rejected, naming the collector, the field
and the parameter, whether or not the field's other placeholders have
defaults. The values MUST NOT reach any self-metric label.

Placeholders are filled in the request's path (§ 42.10a), in the places
above and in the collector's fixed label values (§ 42.10c), and nowhere
else: a `{{param_...}}` in any other setting of a collector MUST be refused
at load, naming the field (§ 24.2).

## 42.10c Placeholders in label values

The two places a collector writes a fixed label value MAY contain the
placeholders of § 42.10a, filled by the same probe parameters: the values of
`transform.labels` (§ 6), and the `value` of a metric rule's static label,
under every transform whose rules take one, which is every transform but
`python` (§ 18.1). The same parameter MAY fill the request and a label.

```yaml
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

A value MUST be read as a header value is (§ 42.10b): any number of
`{{param_<name>}}` and `{{param_<name>:<default>}}` among text of its own,
`{{` opening a placeholder only when `param_` follows it, and every other
brace text, a brace directly before a placeholder among them:
`{{{param_dc}}}` filled with `ams` MUST be `{ams}`. `{{` followed by spaces
and `param_`, a placeholder left open or named otherwise, a default
containing a brace, and a filter MUST be rejected
at load, naming the collector and the value; the refusal of a filter MUST
say that a label value is written one way. The `value` of a label that also
sets `expression`, a label's name and a key of `transform.labels` are not
such values, and a placeholder there MUST be refused (§ 24.2).

A value MUST be filled as given, with nothing of it escaped: what a label
value may not hold bare is the exposition writers' to escape. A
parameter's value that is not valid UTF-8 MUST be refused with `400` naming
the parameter; nothing else about its characters is refused. A default that
is not valid UTF-8 MUST be refused when the collector is checked; no
configuration file can hold one, since a document that is not UTF-8 is
refused whole.

The probe's rules MUST be those of § 42.10a. A placeholder with no value and
no default MUST answer `400` naming the parameter and the value, before the
target is contacted and before anything is counted against it; an empty
probe value MUST count as not given; an empty default binds nothing. A
`param_` parameter that fills a label value is used, whatever the request
names: it MUST NOT be refused as unused, and a `path`, `body` or `message`
probe parameter, which takes away the request's use of a parameter, MUST NOT
take away a label's. A parameter no place uses MUST still be refused.

A label whose filled value is empty MUST be left off the series. For
`transform.labels` it is the value written `""` (§ 6): no label is added, and
a label of that name the series has is kept. For a rule's label it is the
label the rule does not set: the series has no such label from the rule,
and a series a `prometheus` rule passes on keeps the one it has.

Everything that reads a label's value MUST treat a filled value as the same
text written in the configuration: `limits.max_label_value_length` and a
label's `truncate`, the `value_map` of the rule's name, `remove_labels` and
`rename_labels` in their order, `name_escaping` and `metrics_prefix`,
`limits.max_labels_per_metric`, and the check for a series made twice. The
answer of a collector written with placeholders, probed with their values,
MUST be the answer of the collector written with the values.

The checks that hold a collector's rules against each other when the
configuration loads (§ 18.1, § 24.2) MUST compare a label's value as it is
written. Two rules that differ only in the placeholders of a label's value
are two rules; a probe that fills them alike makes one series twice, and
that scrape MUST fail as a duplicate series does. The check of a static
value's length MUST measure a value that holds placeholders with each
replaced by its default, and, where a `value_map` of the rule's name maps the
label, as that map makes it, a `"*"` entry being what any value not listed
becomes (§ 24.2).

A label whose value holds a placeholder is a static label in what may stand
beside its value: `required` and a `value_map` of its own MUST be refused at
load (§ 18.1), each for a reason that is true of a value the probe gives.
The refusal of `required` MUST say that the value comes from the probe and
that `required` is for a label read from the response, not that the value is
always there; the refusal of `value_map` MUST say that the probe is to give
the value wanted, or that the `value_map` of a label of that name which
another rule of the metric's name reads with an expression maps it, not that
the value it maps to be written. A constant's refusals MUST read as they
did.

A static target's `params` MUST fill the placeholders of a label value as
they fill the request's, and the target file MUST be held to both at load
(§ 42.10a). Every `param_` parameter is part of the response cache key
(§ 42.13) and of what makes two probes identical (§ 42.13a), so two probes
that differ only in a parameter a label takes MUST NOT get each other's
series: from a fresh cache entry, from a stale one answering a failed trip,
or from one request shared while both are in flight. The values MUST NOT
reach any self-metric label.

Whether a collector's label values hold placeholders MUST be decided when
the configuration loads, once, and the parsed values kept with it; a probe
of a collector that has none MUST do no more for the feature than see that,
and MUST allocate nothing for it. A probe of a collector that has some reads
a copy of the collector's labels with the values filled in; the collector's
own configuration, which its probes share, MUST NOT be written to. The
collectors page (§ 23) MUST list a label's parameters with the request's.

## 42.10d Clock placeholders

A clock placeholder MUST be accepted wherever a `{{param_<name>}}`
placeholder is (§ 42.10a, § 42.10b), in every request type, and MUST be
filled, at every scrape, with the time of that scrape. It is written
`{{name[~last_success(fallback)][:offset][/unit][@zone]}}`, the parts after
the name optional and in that order, and, where a filter may stand, MAY end
with one (§ 42.10b).

- **Formats.** `name` MUST be one of `date` (`2006-01-02`), `date_compact`
  (`20060102`), `date_eu` (`02.01.2006`), `date_us` (`01/02/2006`), `date_imap` (`2-Jan-2006`), `month`
  (`2006-01`), `year` (`2006`), `time` (`15:04:05`), `datetime` (RFC 3339,
  seconds), `datetime_ms` (RFC 3339, milliseconds, always three digits),
  `unix` (seconds since the epoch) and `unix_ms` (milliseconds).
- **Offset.** `+` or `-` and one or more amounts of `w`, `d`, `h`, `m` and
  `s`, each at most 100000. Weeks and days MUST move the calendar date in
  the zone, so that `-1d` is the day before also across a daylight saving
  change; hours, minutes and seconds MUST be elapsed time.
- **Truncation.** `d`, `h` or `m`: the start of the day, hour or minute in
  the zone, taken after the offset.
- **A zone's changes of clock.** A placeholder MUST write the moment it is
  in the hour a zone's clocks show twice when its summer time ends, in
  both passes of it: its `unix` MUST be the moment's, its `datetime` MUST
  carry the offset in force, and the start of its hour and of its minute
  MUST be in the same pass. An offset of hours, minutes or seconds alone
  MUST be elapsed time from that moment. The start of a day MUST be the
  first moment of that date in the zone: the earlier midnight where the
  clocks are set back over midnight, and, where they are set forward over
  it so that the day has no 00:00, the moment they first show that date,
  never an hour of the day before.
- **Zone.** An IANA time zone name, `UTC` or `Local`; UTC when left out.
  The exporter MUST carry the time zone database, so that a name is read
  where the host has none. `datetime` and `datetime_ms` MUST write the
  zone's offset, `Z` for UTC.
- **Load.** A clock placeholder written wrong (an offset, a truncation or a
  zone not as above, or the parts out of order) MUST be refused when the
  configuration loads, saying what is wrong. A format its place cannot
  write (`date` under `|number`, a `date_us` in a `localfile` path, a
  value a Graphite expression may not hold) MUST be refused at load as the
  same default would be, naming the clock placeholder. A name of a path
  placeholder that is neither `param_<name>` nor a clock format MUST be
  refused listing the clock formats. Outside the path, `{{` MUST open a
  clock placeholder only where a format's name follows it directly, then
  `}}`, `~`, `:`, `/`, `@` or `|`; `{{ date }}` and `{{dates}}` stay text.
- **One moment.** Every clock placeholder of a trip, wherever it stands and
  in a static target's parameter values, MUST be filled from one reading
  of the clock, taken when the trip starts; a retry and a page after the
  first MUST send the values the first request sent.
- **Since the last success.** `~last_success(fallback)` MUST start the
  placeholder from the time (as above) of the last successful trip of the
  same collector, static target (none for a probe), target, `method`, `path`,
  `body`, `message` and `param_<name>` parameters, and headers forwarded with
  the probe, which MUST NOT be kept readable, and, while none is known, from the trip's time
  moved by the fallback, which is required and is `-` and amounts as an
  offset's; the offset, truncation and zone MUST apply after either. A
  trip that fails, or carries on past a failed stage, a debug run and an
  answer from the response cache MUST keep no last success; a debug run
  MUST start from the one kept. The times MUST be kept in memory, for
  10,000 keys at most, the one kept longest ago forgotten past that, and a
  later time MUST NOT be replaced by an earlier one.
- **No probe parameter.** A clock placeholder MUST NOT be filled from a
  probe, MUST NOT make a probe parameter required or used (a `date` probe
  parameter is no `param_<name>` one), and MUST NOT be listed among a
  collector's parameters on the collectors page (§ 23).
- **A static target's parameters.** A value of a static target's `params`
  MAY hold clock placeholders, with text around them, filled in at each
  of its trips; the target's own value MUST NOT be written over. A value
  with a `{{param_<name>}}` placeholder, a filter, a clock placeholder
  written wrong, or a clock placeholder in a parameter that fills a label
  value of the collector (§ 42.10c), MUST be refused when the targets load,
  naming the target and the parameter. At load the value MUST be checked
  where the collector writes it as it is written at the moment the
  configuration's check uses for clock placeholders. A value with braces
  that open no clock placeholder MUST be sent as written.
- **Not in a label value.** A clock placeholder in a label value (§ 42.10c)
  MUST be refused at load, saying that it may stand in a request only.
- **Cache.** The clock MUST NOT be part of the response cache key: a cached
  answer is kept for its `cache.ttl`, and the documentation MUST say so. A
  request with a clock placeholder, the collector's or a static target's
  parameter's, MUST NOT be revalidated (§ 42.13.2): another day's validators
  could have the target answer `304` for a different request.
