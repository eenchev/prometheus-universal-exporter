# Writing metrics

How a collector's rules turn what it decoded into series: labels for the
whole collector, prefixes and UTF-8 names, metrics per item and labels from
an object, long label values and names, statuses, mapped and scaled values,
dates and times, the value-parsing helpers, histograms from a list of
values, derived series, conditional metrics and labels, and what happens
when a metric cannot be extracted. The keys of a rule are in
[Configuration](CONFIGURATION.md#collectors).

## Contents

- [Collector-wide labels](#collector-wide-labels)
- [Prefixing a collector's metrics](#prefixing-a-collectors-metrics)
- [UTF-8 names](#utf-8-names)
  - [Keeping UTF-8 names](#keeping-utf-8-names)
- [Metrics per item](#metrics-per-item)
  - [Steps of a chain](#steps-of-a-chain)
- [Labels from an object](#labels-from-an-object)
  - [The text of an HTML element](#the-text-of-an-html-element)
  - [Reading HTML: what to expect](#reading-html-what-to-expect)
- [Long label values](#long-label-values)
- [Long label names](#long-label-names)
- [Turning a status into metrics](#turning-a-status-into-metrics)
- [Mapping text to values and scaling them](#mapping-text-to-values-and-scaling-them)
  - [What counts as a number](#what-counts-as-a-number)
  - [Adding up nodes with `sum()`](#adding-up-nodes-with-sum)
- [Reading a date or a time as the value](#reading-a-date-or-a-time-as-the-value)
- [Value-parsing helpers](#value-parsing-helpers)
- [Programs written for jq](#programs-written-for-jq)
- [Histograms from a list of values](#histograms-from-a-list-of-values)
- [Derived series](#derived-series)
  - [Histograms and summaries in derived series](#histograms-and-summaries-in-derived-series)
  - [When derived series are computed](#when-derived-series-are-computed)
- [Conditional metrics and labels](#conditional-metrics-and-labels)
- [When a metric cannot be extracted](#when-a-metric-cannot-be-extracted)
  - [When the XPath engine fails on an expression](#when-the-xpath-engine-fails-on-an-expression)

## Collector-wide labels

Three `transform` settings change the labels of every metric a collector
exports, whatever its transform (jq, CSS, XPath, CSV, regex, Python or a
Prometheus passthrough). They are applied after the metric rules, in this
order:

```yaml
transform:
  type: jq
  labels:            # added to every metric
    environment: production
  remove_labels:     # dropped from every metric
    - internal_id
  rename_labels:     # renamed on every metric
    host: node
```

All renames are applied at once, from the labels as they were before any
rename, so they never chain: with `a: b` and `b: c`, `b` gets the value `a`
had and `c` the value `b` had. Two renames to the same label are refused at
startup.

A label that `remove_labels` or `rename_labels` names and that no rule nor
`transform.labels` gives, such as a misspelt one, is logged as a
configuration warning, since the setting does nothing. So is a rename of a
label that `remove_labels` removes first. The labels of a `python` script, a
`prometheus` transform or a `labels_from` are known only at a scrape, so a
collector with one is not checked.

A `transform.labels` value replaces a label of the same name that a rule, a
script or the target gave a series: with `labels: {site: dc1}`, a series a
rule labelled `site="rack1"` is exported with `site="dc1"`. A value written
`""` means the label is left out, as a key written `""` means the key is
left out ([Editor support](CONFIGURATION.md#editor-support)). `labels: {site: ""}` therefore
adds no label, and a series that has its
own `site` keeps it.

A `transform.labels` value may contain `{{param_<name>}}` placeholders, which
the probe's parameters fill as they fill the request's. One collector can
then label its series with a value only the scrape knows:

```yaml
transform:
  type: jq
  labels:
    tenant: "{{param_tenant}}"      # &param_tenant=acme -> tenant="acme"
    region: "{{param_region:eu}}"   # eu unless the probe says otherwise
```

A probe that omits a parameter without a default is answered `400` before
the target is contacted. A value filled with nothing (an empty default the
probe does not replace) means the label is left out, as `""` does. The rules
are in [In label values](REQUESTS-PATH-PARAMETERS.md#in-label-values).

A `prometheus` transform that passes metrics through without `metrics` rules
can also select and rename them: `include` and `exclude` are patterns a
metric name must, or must not, match, and `rename` maps source names to new
ones. With `metrics` rules, the rules select and name the metrics, so these
three keys are refused at startup there, as on any other transform, instead
of being ignored.

An entry of `include` or `exclude` is a regular expression, matched anywhere
in the name the target gives the metric, before `rename` and
`metrics_prefix`: `^node_` selects the names that start with `node_`, and
`load` those that contain `load`.

An entry that is the empty string, or only blanks, is refused at startup,
with an error that names the collector and the key. The empty pattern
matches every name, so `exclude: [""]` dropped every series and
`include: [""]` kept every one. A pattern of blanks matches only names that
contain those blanks, so `include: ["  "]` exported nothing, without an
error. Neither is what such an entry is meant to do; it is usually an empty
string, a string that picked up spaces, or a template that filled in
nothing. To match every name write `'.*'`, and to filter nothing leave the
key out. A pattern that does mean a blank, which a
[UTF-8 name](#utf-8-names) may contain, is written `'[ ]'` or `'\x20'` in
single quotes, where YAML leaves the backslash to the regular expression.

## Prefixing a collector's metrics

`metrics_prefix` puts a namespace in front of everything a collector exports.
The exporter joins it with `_`, so this collector

```yaml
collectors:
  - name: grafana_status
    metrics_prefix: grafana
    ...
    metrics:
      - name: statuspage_status
```

exports `grafana_statuspage_status`. The key is optional. Without it, names
are exactly as declared.

## UTF-8 names

Prometheus 3 lets a target name a metric or a label in any UTF-8, such as
`http.server.duration` or `{service.name="api"}`, as OpenTelemetry names do.
The exporter answers in the classic text format or OpenMetrics (see
[OpenMetrics](RUNNING.md#openmetrics)). Their names are limited to letters, digits,
`_` and, for metrics, `:`, which is also what older Prometheus servers,
recording rules and dashboards expect. A name outside that set can come from
a `prometheus` transform that passes a target through, from a Python script
or a pre-script, or from the collector itself, as a rule's name.
`name_escaping` decides what happens to it:

```yaml
collectors:
  - name: otel_app
    name_escaping: underscores   # fail (the default), underscores or values
    transform:
      type: prometheus
```

| `name_escaping` | `{"http.server.duration", "service.name"="api"} 0.25` becomes |
| --- | --- |
| `fail` (default) | a failed scrape: ``metric name "http.server.duration" is not a classic Prometheus name; set the collector's name_escaping to underscores or values to export it escaped`` |
| `underscores` | `http_server_duration{service_name="api"} 0.25` |
| `values` | `U__http_2e_server_2e_duration{U__service_2e_name="api"} 0.25` |

- `underscores` replaces every character a classic name cannot have with
  `_`, and a leading digit too. The result reads naturally but cannot be
  reversed.
- `values` is Prometheus's reversible encoding: `U__`, then the name with
  `_` doubled and every other character written as `_` + its hexadecimal
  code point + `_`. Prometheus 3 and its client libraries can turn it back
  into the original name.

These are the escaping schemes of the same names that Prometheus negotiates
with its targets. The third, `dots`, is not offered, because it rewrites
every name that has an underscore, including classic ones.

With either scheme:

- A classic name is never changed, and label values are never escaped,
  because they may hold any UTF-8.
- `metrics_prefix` is joined first, so a prefixed `values` name still starts
  with `U__`: `metrics_prefix: otel` gives
  `U__otel__http_2e_server_2e_duration`.
- Two names that escape to the same name (`a.b` and `a_b` with
  `underscores`) are not merged. Two such metrics are a duplicate series,
  and two such labels of one series fail the scrape with an error that names
  both.

The default is `fail`, so that a name never changes unless someone asked for
it.

The names that a collector writes itself are checked the same way when the
configuration loads: a rule's `name` and the `name` of each of its labels,
under every transform; the keys of `transform.labels`; and the names that
`transform.rename` and `transform.rename_labels` rename to. Each of them
leaves the transform together with the names that the response gave, and is
escaped with them.

The exception is a rule's label, or a key of `transform.labels`, that
`transform.rename_labels` renames or `transform.remove_labels` removes. The
renames and removals happen before the names are escaped and the series
validated, so such a name is never exported. It loads whatever its
characters, `a.b` under `fail` or `__tmp` alike, unless it is only blanks.
The name it is renamed to is subject to every rule here.

```yaml
collectors:
  - name: otel_app
    name_escaping: underscores
    request:
      type: http
    transform:
      type: jq
    metrics:
      - name: http.server.duration     # exported as http_server_duration
        expression: .duration
        labels:
          - name: service.name         # exported as service_name
            expression: .service
```

| `name_escaping` | A rule named `http.server.duration` with a label `service.name` |
| --- | --- |
| `fail` (default) | is refused at startup, since every scrape could only fail: ``collector "otel_app" metric "http.server.duration" has invalid label name "service.name"; set the collector's name_escaping to underscores or values to export it escaped``, and of the metric's name ``… is not a valid Prometheus metric name; use letters, digits, underscores and colons, not starting with a digit, or set the collector's name_escaping to underscores or values to export it escaped`` |
| `underscores` | loads, and exports `http_server_duration{service_name="api"}` |
| `values` | loads, and exports `U__http_2e_server_2e_duration{U__service_2e_name="api"}` |

A `prometheus` rule's `name` without an `expression` is the target's metric
of that name, matched whole as written, so under `underscores` or `values`,
`name: http.server.duration` passes that metric on. A `python` rule's `name`
and its labels' names are the script's, as the script gives them.

Settings that refer to a rule's series find them by the names as written,
before they are escaped: a label's `value_map`, `truncate: true`,
`transform.remove_labels` and the names `rename_labels` renames. Logs, probe
errors and the rule's failures in the self-metrics name the rule as it is
written.

Three things hold whatever `name_escaping` is:

- A name of only blanks is not a name.
- A name is never exported beginning with `__`, which Prometheus reserves.
  `__up` is refused as written. Under `underscores`, so is a name that the
  scheme would turn into one, such as `1_min.load`, whose leading digit
  becomes `_`; the error names both. `values`, which writes `U__` before
  every name it escapes, accepts it.
- A [static target](STATIC-TARGETS.md)'s `labels` are classic names. They are
  added to what the collector exported, after its names were escaped.

Two rules whose names differ as written but are one name once escaped, such
as `a.b` and `a_b` under `underscores`, load, because the load compares what
is written. Each scrape that has both then fails, for the duplicate series,
or the metric of two types, that two such names of a target are.

### Keeping UTF-8 names

`name_escaping` escapes a name once, for every scraper. Prometheus 3 can
take the name as it is and says so in its `Accept` header, while an older
server, or a dashboard written for escaped names, asks for an escaping. With
`metric_name_validation_scheme: utf8`, which is Prometheus's setting of the
same name, a collector keeps every name as it is, and each answer writes it
as its scraper asks:

```yaml
collectors:
  - name: otel_app
    metric_name_validation_scheme: utf8   # legacy (the default) or utf8
    transform:
      type: prometheus
```

| The scraper's `Accept` asks for | `{"http.server.duration", "service.name"="api"} 0.25` is answered as |
| --- | --- |
| `escaping=allow-utf-8`, as Prometheus 3 does | `{"http.server.duration","service.name"="api"} 0.25`, with `# HELP "http.server.duration" …` and `# TYPE "http.server.duration" gauge` |
| `escaping=underscores`, no escaping, or one the exporter does not know | `http_server_duration{service_name="api"} 0.25` |
| `escaping=dots` | `http_dot_server_dot_duration{service_dot_name="api"} 0.25` |
| `escaping=values` | `U__http_2e_server_2e_duration{U__service_2e_name="api"} 0.25` |

These are Prometheus's own escaping schemes, as its Go client writes them.
`underscores` and `values` work as under `name_escaping`. `dots` writes a dot
as `_dot_`, an underscore as `__`, and any other character a classic name
cannot have as `__`, so that the name can be read back.

- A classic name is written unchanged under all four schemes, including
  `dots`, and so is every label value.
- A label name that `underscores` or `dots` would write starting with `__`,
  which Prometheus reserves, is written as `values` escapes it, starting
  with `U__`: `é_name__` is `U___e9___name____` rather than `__name__`
  under `underscores`, and `é` is `U___e9_` rather than `__` under `dots`.
- The quoted form is written in OpenMetrics as in the text format. A
  histogram's `_bucket`, `_sum` and `_count` follow its family's name:
  `{"my.latency_bucket",le="0.1"}` quoted, `my_latency_bucket` under
  `underscores`.
- The answer's `Content-Type` ends with the escaping it was written with,
  such as `text/plain; version=0.0.4; charset=utf-8; escaping=allow-utf-8`.
- An answer whose names are all classic, which includes any answer of a
  `legacy` collector and the self-metrics, is written and typed without an
  escaping.
- A static target's result scraped under `utf8` keeps its names through a
  reload that returns the collector to `legacy`, until the target is scraped
  again. Until then the static targets endpoint writes them as the scraper
  asks.

Under `utf8`, a rule's name, its labels' names, the keys of
`transform.labels` and the names that `rename` and `rename_labels` produce
load whatever their UTF-8, as under `name_escaping` `underscores` and
`values`. A name of only blanks, a name beginning with `__` and the length
limits are still refused. `name_escaping` still applies first: `underscores`
or `values` escape a name for every scraper, which then finds nothing to
escape, and `fail`, the default, fails nothing under `utf8`. The default is
`legacy`, so that a name never changes unless someone asked for
it.

Further points:

- A target that escapes its names unless asked, as Prometheus' Go client
  does, has to be asked. Give the collector's request the header
  `Accept: text/plain;version=1.0.0;escaping=allow-utf-8`.
- Over [OTLP](OTLP.md) a name is sent as it is, because OTLP names are free
  text. `otlp.metric_names: otel` moves a unit suffix such as `_seconds`
  into the metric's unit, as it does for a classic name.
- Two names that differ only in characters an escaping replaces, such as
  `a.b` and `a_b`, are one name to a scraper that asks for that escaping.
  Two such metrics reach it as a duplicate series. Two such labels of one
  series reach it as one label, with the value of the classic name, `a_b`
  (when both names are escaped, the first in order wins). Keep such names
  distinct, or escape them once with `name_escaping`, which refuses them.

**What the prefix applies to.** `metrics_prefix` applies to every metric the
collector produces, whatever the transform: declared metrics, the names a
Python script passes to `metric(...)`, and the source names a `prometheus`
transform passes through or renames.

- A histogram or summary keeps its family, so `_bucket`, `_sum` and `_count`
  follow the prefixed name. Those names belong to the family. A separate
  metric named `foo_count` next to a histogram or summary `foo`, as a
  `rename` can produce, fails the scrape with an error that names both,
  because the exposition would hold two families of that name.
- `/probe`, OTLP export and static targets all see the same prefixed names.
  The response cache is keyed by the collector's definition, so a changed
  prefix never serves metrics cached under the old names.
- The exporter's own `http_exporter_*` metrics, including a static target's
  health metrics, describe the exporter, not the target, and are never
  prefixed.

A prefix must match `^[a-zA-Z][a-zA-Z0-9]*(_[a-zA-Z0-9]+)*$`: a letter first,
then letters and digits, in parts joined by single underscores.

| Prefix | |
| --- | --- |
| `grafana`, `vendor_eu`, `acme2` | Valid |
| `grafana_` | Invalid: the exporter adds the `_`, which would double it |
| `_grafana`, `a__b` | Invalid: names starting with `__` are reserved by Prometheus, and a double underscore anywhere reads as one |
| `grafana:cloud` | Invalid: `:` is reserved for recording rules |
| `1grafana`, `graf-ana` | Invalid: not a metric name |

An invalid prefix stops the exporter at startup, and `--dry-run` reports it
and names the collector. The same happens for a declared metric whose
prefixed name would be longer than `limits.max_metric_name_length` (200 by
default), and for a rule's name that exceeds the limit without a prefix
([Checked when the configuration loads](CONFIGURATION.md#checked-when-the-configuration-loads)).
A name produced at scrape time, by a Python script or a `prometheus`
transform, is checked against the same limit when the scrape happens.

Log lines and probe errors name a metric rule as it is written in the
configuration, without the prefix, so that it can be found in the file. The
prefix is added unconditionally: a rule already called `grafana_status`
becomes `grafana_grafana_status`. Remove the prefix from the rule names when
you add it to the collector.

## Metrics per item

A jq or yq metric can set `items`, which selects the things the metric is
about, such as servers, rows or components. The value and every label are
then evaluated once per item, with that item as `.` and the whole document
available as `$root`:

```yaml
metrics:
  - name: server_cpu
    description: CPU utilization per server
    type: gauge
    items: .servers[]
    expression: .cpu
    labels:
      - name: server
        expression: .name
      - name: site
        expression: $root.site
```

**Without `items`**, the value expression and each label expression run over
the whole document and are paired by position: the third value gets the
third label value. A label that yields one value applies it to every series,
and one that yields none leaves the label off.

Any other count would put values on the wrong series; for example, a label
that yields nothing for one server would shift every later label. The metric
therefore fails under its `error_mode`, with an error that says how many
values the label gave for how many series. The metric fails as a whole,
once: none of its series is exported, and one failure is counted and logged
for it (the label's, not an additional one for each value that could not be
read). Under `fail`, the scrape's error names the pairing mistake. The same
applies to anything else that fails the metric as a whole: its expression
failing at any of its values, a label expression failing, or a label value
that is an object or a list.

**With `items`** there is nothing to pair. A label that yields nothing for an
item is simply absent on that series.

- Per item, the value and each label must yield at most one value. Two is an
  error, because there is no way to tell which belongs to the series.
- A value that is missing or null for one item is that item's missing
  metric, handled by `required` and `error_mode` like any other: `log` drops
  that one series and keeps the rest.
- `items` that selects nothing is a missing metric when the metric is
  required, and produces nothing when it is not.

**Variables.** Every jq and yq expression has these variables:

- `$root`: the whole document. It works without `items` too, where it is the
  same document as `.`.
- `$status` and `$headers`: the response's HTTP status, and its headers by
  lower-case name, for a target whose status or headers say something the
  body does not (see
  [Accepting other statuses](REQUESTS-RETRIES.md#accepting-other-statuses)).
- `$timings`, `$tls`, `$url`, `$redirects`, `$http_version` and
  `$remote_ip` describe an `http` or `graphite` collector's request. They
  give how long the phases of the request took, the TLS connection it was
  sent on, where its redirects led, how many redirects there were, the
  version of HTTP that the answer came in, and the address that its
  connection was made to. Each is `null` for other types (see
  [Timings, TLS and the final URL](REQUESTS-RETRIES.md#timings-tls-and-the-final-url)).
- `$params`: the [probe's parameters](REQUESTS-PATH-PARAMETERS.md#in-expressions) by name.
- `$scrape_time` and `$last_success`: when the scrape began, and when the
  last successful scrape of the same target and parameters began, in seconds
  since the epoch. `$last_success` is `null` while there is none
  ([What a script has](PYTHON.md#what-a-script-has)), so
  `$scrape_time - $last_success` is how long ago that was.
- `$steps`: each request of an `http` collector's [chain](REQUESTS-PAGINATION.md#chained-requests),
  by step name, `null` without one (see [Steps of a chain](#steps-of-a-chain)).

### Steps of a chain

A collector with `request.then` makes a chain of requests per trip. The
rules read the trip's response as one answer: with `answer: last`, the
default, the last step's answer, and with `answer: all`, one JSON document
of every answer, keyed by step name. `$timings`, `$tls`, `$url`,
`$redirects`, `$http_version` and `$remote_ip` describe the last step under
`answer: last`, and the first request under `answer: all`.

`$steps` describes each request by step name, the first being `first`:

| Field | What it is |
| --- | --- |
| `status` | The answer's HTTP status, `null` for none. |
| `headers` | The answer's headers by lower-case name, as `$headers` has them, a value marked `secret` written as `***`. |
| `duration_seconds` | How long the step took. |
| `url` | The URL the step was sent to, the values of query parameters whose names read as credentials masked, and a value marked `secret` written as `***`. |
| `error` | For a fan-out item that failed, its error. |

A fan-out step is a list of these, one per item, in order. A step that was
not reached, or that its `when` skipped, is left out. A Python script reads the same as `steps`, a dict,
`None` without a chain:

```python
metric('jenkins_first_status', value=steps['first']['status'])
```

A `pre_script` runs once, on the whole response. The values that the steps
read are not handed to the transform: a value a rule needs is in the answer
it came from.

## Labels from an object

A rule can take its labels from an object of the response, such as the
labels of a Kubernetes object, where the names are the target's and cannot
be listed in advance. `labels_from` is an expression that gives the object.
Each key becomes a label, with the key's value as its value. With `items`,
the expression is evaluated for each item, for that item's series:

```yaml
name_escaping: underscores        # app.kubernetes.io/name -> app_kubernetes_io_name
metrics:
  - name: kube_pod_labels
    items: .items[]
    expression: "1"
    labels_from: .metadata.labels
    labels:
      - name: pod
        expression: .metadata.name
```

- A value is written as a label expression's value is: a number or a boolean
  as its text.
- A key whose value is `null` or empty produces no label, and neither does an
  item without the object. Anything else that is not an object, and a value
  that is an object or a list, is that item's failure, handled by the rule's
  `error_mode`.
- A label in the rule's `labels` replaces a key of the same name.
- The names are subject to [`name_escaping`](#utf-8-names) like every label
  name, so a name with a dot or a slash needs `underscores` or `values`.

The expression can reshape the object first, to give the names a prefix or
keep only some of them:

```yaml
labels_from: '.metadata.labels | with_entries(.key |= "label_" + .)'
labels_from: '.metadata.labels | with_entries(select(.key | startswith("app.")))'
```

Without `items`, the expression is evaluated once for the whole document,
and its keys are labels of every series of the rule. If it yields anything
other than an object of single values, the rule fails as a whole.

Every key is a label, so the target decides how many series a metric has.
Use `labels_from` only with objects whose keys are few and stable.

The `css` transform takes `items` too, for HTML tables and lists: `items`
selects the rows, and the expression and each label are selectors within one
row. Items may be nested, as with `items: li` over nested lists. Each
selector is matched once for all the items, so deep nesting costs only what
its size does.

Without `items`, the metric is one series. The value is the whole text of
the one element the expression selects, and an expression that matches
several elements is a failure of the rule, handled by its `error_mode`, with
an error that points to `items`. Its labels can only be static `value`
labels: a label that reads the page needs `items` and is refused at startup
without it.

```yaml
transform:
  type: css
metrics:
  - name: server_cpu
    items: '#servers tr:has(td)'   # the rows with cells, not the header row
    expression: td:nth-child(2)
    labels:
      - name: server
        expression: td:nth-child(1)
```

The rules are the same as for jq. Within a row, the value and each label
selector must match at most one element. A row without the value cell is
that row's missing metric, and a label selector that matches nothing leaves
the label off.

Quote a selector that contains a `#`, as above. In YAML, a `#` after a blank
starts a comment. Without quotes, `expression: body #proxy` is the selector
`body`, which loads and reads the whole page, and `expression: #proxy` is
not an expression at all: the key has nothing after its colon and is refused
for that reason.

### The text of an HTML element

Rules over HTML are written against what a browser's inspector shows, and
`css` and `xpath` read the text of an element accordingly. The text is the
text of everything inside the element, without comments and trimmed of
surrounding whitespace, with two exceptions:

- **Scripts and styles.** Text inside a `<script>` or a `<style>` is not part
  of the text of an element around it: `<td>6<script>track(6)</script></td>`
  reads `6`. A rule or a label that selects the `<script>` or the `<style>`
  itself, or a text node inside one, reads its text, so `script#state` and
  `//script[@type='application/ld+json']` still give the data a page keeps in
  a script. The same goes for a comment, which only `xpath` can select:
  `//td/comment()` reads what the comment says.
- **Templates.** The content of a `<template>` is not part of the document,
  as in a browser. Selectors, `items`, XPath expressions and labels match
  nothing inside one, so a placeholder row such as
  `<tr><td>{{name}}</td></tr>` is not a row of its table. The `template`
  element itself is present, and empty. A declarative shadow root is the
  exception. A browser renders the content of a `<template>` that has a
  `shadowrootmode` attribute (or the older `shadowroot`), so that content is
  kept, and read as ordinary elements inside the `template` element, which
  `p.shadow` and `//p` find.

Everything else in a page is read as written:

- An element hidden by an attribute or a style is in the document and has
  its text.
- The markup inside `<noscript>` and `<iframe>` is their text and contains
  no elements to select.
- The fallback inside an `<object>` consists of ordinary elements.
- `<pre>` and `<textarea>` keep their text.

Use the selector to exclude what a rule should not read, as in
`tr:not([hidden])` or `//tr[not(@hidden)]`.

This describes how the exporter reads the node that a rule or a label
selects. What an expression itself asks of the library follows the library's
rules. The XPath functions and comparisons (`string(.)`,
`normalize-space(.)`, `sum(//td)`, `td = '6'`) work on XPath's string value,
and `:contains()` searches all the text of an element, including a script's
and a style's. To `sum(//td)` the cell above is `6track(6)`, which is not a
number, so the sum has [no value](#adding-up-nodes-with-sum). An XML document
has no scripts, styles or templates, only elements with those names, which
are read like any other.

### Reading HTML: what to expect

A page is read as a browser's parser builds it, which is not always how its
source reads, and `css` and `xpath` differ in what they can express:

| The page, or the rule | What happens | What to do |
| --- | --- | --- |
| A table without `<tbody>` | The parser puts the rows in a `tbody` the page did not write, so `table > tr` and `/table/tr` match nothing — and `count(//table/tr)` is a quiet `0`. | `table tr` or `table > tbody > tr`; `//table//tr` or `//table/tbody/tr`. |
| `css` with `items`: the item is the value, as in `<li>12</li>` | The expression and the labels match beneath the item only, so `items: li` with `expression: li` is a missing value for every item. There is no selector for the item itself: `:scope` and a selector starting with `>` are refused when the configuration loads. | `xpath`, where the rule selects the nodes themselves: `//ul[@id='queues']/li`. |
| `css` with `items`: a label that stands above the rows, a heading over the table | It is beneath no row, so the label is left off without a word. | Make the item the element that holds both, where each holds one value; otherwise `xpath`, with `ancestor::div/h2`. |
| A row without the cell a rule reads | Under `css` `items` the row is an item whose value is missing, reported as the rule's `error_mode` and `required` say. An `xpath` rule selects the cells, so the row is never selected and nothing is reported. | `xpath` for rows that may lack the cell; `css` to be told of them. |
| Upper case in the page: `<TD ID="Load">` | Element and attribute names are lower case: `//TD` and `@ID` match nothing in XPath, while a selector's element name matches in any case. Values keep their case: `#load` does not match `id="Load"`. | Write names in lower case, and ids and classes as the page has them. |
| An inline `svg` or `math` | Their names keep their capitals: `//linearGradient` and `@viewBox` match and the lower-case forms do not. A selector lowers the names it is given, so `css` finds neither such an element nor such an attribute by name. An attribute with a prefix, `xlink:href`, is `href` to an expression: `@*[local-name()='href']`, not `name()='xlink:href'`; a label that is the one name, `@xlink:href`, reads it. | `xpath` with the names as the standard writes them; in `css`, an id, a class or the place: `svg > *:first-child`. |
| Label text over several lines | The blanks around it are trimmed and those inside it kept, line breaks and tabs included, in an element's text and in an attribute's value alike. | `normalize-space(.)` in `xpath`; `css` has no such function. |

## Long label values

Label values are limited by `limits.max_label_value_length`, 500 bytes by
default. A value over the limit fails the whole scrape, not just one series,
because a silently shortened value would be a surprise. The failure names
the metric, the label, the value's length in bytes and the limit, and gives
the two remedies: `metric "statuspage_incident" label "message" value is 812
bytes, longer than limits.max_label_value_length 500; a label one of the
collector's rules gives can be cut to fit with truncate: true on that label,
or raise limits.max_label_value_length`.

The metric and the label are named as the scrape exposes them: under the
collector's `metrics_prefix`, and with the name `transform.rename_labels`
gave the label. The label may be one that no rule gives, such as a directory
collector's `file`, or a label of a series that a `prometheus` transform
passes through unchanged. For those, raising the limit is the remedy. A
label that carries free text can ask to be cut instead:

```yaml
labels:
  - name: message
    expression: .latest_update
    truncate: true
```

A longer value is then cut to the limit, on a character boundary, and ends
in `…`, which counts towards the limit.

- A limit of 1 or 2 bytes has no room for the `…`, which is three bytes, so
  the value is cut without it. When the value's first character does not fit
  either (`日本` under a limit of 2), nothing is left, and the label is left
  off the series, like every label with an empty value.
- Truncation applies to declared metrics from every transform, including a
  `prometheus` rule without a `name`. It happens before any `metrics_prefix`
  is added and before `transform.rename_labels`, so a label keeps its
  `truncate: true` under the name a rename gives it.
- It happens after a label's
  [`value_map`](#mapping-text-to-values-and-scaling-them), for every kind of
  rule, so the exported value is the cut one, never a cut value mapped to a
  long one again.
- Like a `value_map`, `truncate: true` applies by the metric's name. Set on a
  label in one rule, it cuts that label on every series with the rule's
  name, including those of other rules with that name and those a
  `prometheus` rule without a `name` keeps under that name.
- Text that is not the UTF-8 it claims to be is
  [repaired](DECODERS.md#character-encodings) first, so a value cut to the limit stays
  within it.
- A static label whose value a
  [probe's parameter](REQUESTS-PATH-PARAMETERS.md#in-label-values) fills is measured as the
  filled text and, with `truncate: true`, cut as that text.

**Python scripts.** A `python` script's labels are cut the same way when a
rule of the collector names the script's metric and the label:
`metrics: [{name: up, labels: [{name: note, expression: note, truncate:
true}]}]` cuts the `note` label of the `up` series the script makes. The
rule makes no series itself, and its `expression` is not read. Without such
a rule, the script must cut the values itself, or the limit must be raised.

Naming a label to cut is all that a `python` rule's label does. One that
sets `value`, or that does not set `truncate: true`, is refused at startup:
the script's series would not get the constant, nor the label that an
`expression` there appears to read, and nothing would report it. A constant
for every series of the collector belongs under
[`transform.labels`](#collector-wide-labels), and one for some of them in the
script's `metric(..., labels={...})`. The rule itself only names the script's
series. Its `type`, `description`, `required` and `error_mode` are for the
script to set and are refused, as is a rule without a `name`. See
[What a rule of a `python` collector is for](PYTHON.md#what-a-rule-of-a-python-collector-is-for).

**Other limits on a series.** They report in the same way when a scrape fails
on them:

- More labels than `limits.max_labels_per_metric` (20 by default): `metric
  "M" has 24 labels, more than limits.max_labels_per_metric 20; drop labels
  it does not need or raise limits.max_labels_per_metric`.
- A help text over `limits.max_help_length`: `metric "M" help is 2100 bytes,
  longer than limits.max_help_length 2000; shorten it or raise
  limits.max_help_length`.
- A name over `limits.max_metric_name_length`: `invalid metric name "M":
  longer than limits.max_metric_name_length 200`. This is for a name the
  target or a script gives; a rule's own name over the limit is refused at
  startup.

## Long label names

A label's name is limited by `limits.max_label_name_length`, 200 bytes by
default, as a metric's name is by `limits.max_metric_name_length`.

- A name over the limit fails the whole scrape at validation, whatever gave
  the series the label (a series that a `prometheus` transform passes
  through, a script's `labels={...}`, a rule) and whatever `error_handling`
  says, as a metric name over its limit does. It counts in
  `http_exporter_series_limit_exceeded_total`: `metric "M" label name "L" is
  longer than limits.max_label_name_length 200; rename the label with
  transform.rename_labels, or raise limits.max_label_name_length`.
- A name longer than 200 bytes is shown by its first 200 bytes and its
  length, `"lll..."... (10485760 bytes)`, so a target that writes a label
  name of megabytes is neither served nor quoted in full.
- The name is measured as the scrape exposes it, after `name_escaping`.
- A series whose metric name is also over its limit fails on the metric
  name. A label whose name and value are both over their limits fails on
  the name.
- `le` and `quantile`, which a histogram's buckets and a summary's quantiles
  carry, are label names too. A limit under 2 bytes fails every histogram,
  and one under 8 fails every summary.
- The `file` label that a collector reading a directory adds is checked with
  the rest, and fails the scrape under a limit of 4 bytes.

Names written in the configuration are checked at startup:

- A label name in the configuration (a rule's label, a key of
  `transform.labels`, a `transform.rename_labels` target) that is over the
  limit as it would be exported is refused at startup.
- A rule's label or a key of `transform.labels` that
  `transform.rename_labels` renames or `transform.remove_labels` removes is
  not exported under that name. It is not checked against the limit (its
  new name is), nor against the character rules or the `__` that Prometheus
  reserves ([UTF-8 names](#utf-8-names)).
- A static target's label over its collector's limit is refused when the
  target file is loaded. So is every target of a collector whose limit is
  under 13 bytes, because the static targets endpoint adds `static_target`
  to each of its series, and `collector` and `target` to its health series,
  after the limit is checked.

## Turning a status into metrics

A status such as `operational` or `major_outage` is text, and a metric value
is a number. Put the text in a label and the value `1` on one series per
thing that has a status:

```yaml
- name: statuspage_component_status
  description: Status of a component, 1 with the current status as a label
  type: gauge
  items: .components[]
  expression: 1
  labels:
    - name: component
      expression: .name
    - name: status
      expression: .status
```

```promql
statuspage_component_status{status="major_outage"}
```

Only the current status has a series. When the status changes, the old
series ends and a new one starts, and Prometheus marks the old one stale on
the next scrape. The alternative is one series per possible status, `1` for
the current one and `0` for the rest. That keeps every series alive, at the
cost of one series per status per component. Choose it when you want `== 0`
comparisons or an unbroken history per status. Counts, such as incidents by
impact, are different: a `0` there is a real value, not a status that does
not apply, so keep it.

Keep free text, such as an incident's latest update, off such a series. Its
value changes whenever the text does, and every change starts a new series,
so an alert on the status would reset each time the page posts an update.
Put the text on a separate series that exists only while it matters, with
`truncate: true`, and join on it when you need it:

```promql
statuspage_component_status{status!="operational"}
  and on (component_id) statuspage_component_incident_info
```

[`examples/config.filebeat.json-test.yaml`](../examples/config.filebeat.json-test.yaml)
reads [Filebeat's monitoring endpoint](https://www.elastic.co/guide/en/beats/filebeat/current/http-endpoint.html)
(`/stats`, `/` and `/inputs/`) into `filebeat_*` metrics:

- Counters are exported as `_total`, and milliseconds and nanoseconds as
  seconds. Outcomes of one kind form one family with a label
  (`filebeat_output_events_total{outcome="failed"}`).
- The sections that only some Filebeats report use `error_mode: ignore`, so
  they are absent instead of failing the scrape.
- With the Kafka output, the example also reads the Kafka client's own
  metrics from `libbeat.outputs`, which other outputs do not have: bytes sent
  and received, requests in flight, and requests sent with their latency, as
  `filebeat_output_kafka_request_latency_seconds{quantile="0.99"}` and
  similar series.
- Its third collector, `filebeat_inputs`, reads `/inputs/`, an array with
  one object per running input, with `items: .[]`. It produces a series per
  input and metric, with the labels `id` and `input` (the type):
  - `filebeat_input_pipeline_events_total{id="nginx-access",input="filestream",outcome="published"}`
    for every input;
  - `filebeat_input_files_active`, and the file, message, byte and event
    counters, for `filestream` inputs;
  - `filebeat_input_processing_time_seconds{quantile="0.99"}` for the inputs
    that measure it. Filebeat reports that time as percentiles of a sample,
    not as buckets, so it is exported as gauges with a `quantile` label, not
    as a histogram.
- Every rule in that collector is `required: false`, because an input
  reports only the metrics of its type and a Filebeat may answer `[]`. What
  is not reported has no series, and nothing is logged.

[`examples/open-meteo/`](../examples/open-meteo/config.yaml) reads the current
weather of a place from [Open-Meteo](https://open-meteo.com), which needs no
API key. Its `config.yaml` takes the place from the probe (`latitude:
"{{param_latitude:42.6977}}"`, Sofia unless the probe says otherwise) and asks
for metres per second. It turns the answer into `weather_*` series that carry
the grid point the API answered for, with percentages as ratios and the
observation time as Unix seconds. A repeated probe of one place is answered
from memory for five minutes, and while the API is down the last result is
served, marked stale, for an hour (`cache.ttl`, `cache.stale_if_error`):

```sh
curl 'http://localhost:8080/probe?collector=open_meteo_current&target=https://api.open-meteo.com&param_latitude=43.2141&param_longitude=27.9147'
```

The [`static-targets.yaml`](../examples/open-meteo/static-targets.yaml) beside
it makes the exporter scrape three places itself, every ten minutes; see
[Static targets](STATIC-TARGETS.md#the-target-file).

[`examples/config.ecb.xml-test.yaml`](../examples/config.ecb.xml-test.yaml)
reads the [euro foreign exchange reference rates](https://www.ecb.europa.eu/stats/policy_and_exchange_rates/euro_reference_exchange_rates/html/index.en.html)
that the European Central Bank publishes every working day. The XML document
has every element in a namespace and the data in attributes.

- The collector gives the two namespaces its own prefixes with
  [`transform.namespaces`](DECODERS.md#xml-namespaces).
- One rule selects the `rate` attributes themselves,
  `//e:Cube[@currency]/@rate`, and reads each one's currency from the
  attribute beside it, `../@currency`.
- A second rule computes its value with `count(...)`.
- A third rule reads the day the rates are for, the `time` attribute, as a
  value with [`time_format`](#reading-a-date-or-a-time-as-the-value), so no
  series changes its labels from one day to the next.

```sh
curl 'http://localhost:8080/probe?collector=ecb_reference_rates&target=https://www.ecb.europa.eu'
```

```text
ecb_euro_reference_rate{currency="USD"} 1.1712
ecb_euro_reference_rates{sender="European Central Bank"} 29
ecb_euro_reference_rates_timestamp_seconds 1.7908992e+09
```

[`examples/config.scrapethissite.html-test.yaml`](../examples/config.scrapethissite.html-test.yaml)
reads an HTML page with the `css` transform:
[Countries of the World](https://www.scrapethissite.com/pages/simple/) on
scrapethissite.com, a site made for practising scraping. The page has one
`div.country` per country. [`items`](#metrics-per-item) selects those blocks,
and the population, the area and the country's name are selectors within one
block. The name is a [`required`](CONFIGURATION.md#collectors) label, so every country is a
series of each metric, named by the page itself:

```sh
curl 'http://localhost:8080/probe?collector=countries_html&target=https://www.scrapethissite.com'
```

```text
country_population{country="Andorra"} 84000
country_area{country="Andorra"} 468
```

[`examples/metar/`](../examples/metar/config.yaml) reads an airport's latest
weather report, its METAR, from the text file the US National Weather Service
keeps for every station in the world (`LBSF 030900Z 12004KT 9999 FEW043
BKN100 14/08 Q1021 NOSIG`), with the `text` decoder and one regex per metric.

- The station is a [path parameter](REQUESTS-PATH-PARAMETERS.md#path-parameters),
  `{{param_station:LBSF}}`.
- Every regex except one starts at the report's line, with the station's
  code in a group that a `station` label reads and the number further along
  in the group named `value`. The regex for the report's time starts at the
  line before it.
- A report may end with a forecast (`BECMG 27015G25KT 3000`) and with
  remarks, whose groups are written like the observation's own. Each rule
  therefore states where its group is and does not search the whole line:
  the wind directly after the station and the time, the visibility directly
  after the wind, the pressure directly after the temperature. A report with
  no gust, a variable wind or a wind in metres per second then gives no such
  series, and never the forecast's.
- A report omits what it has nothing to say about and writes some things in
  one of two ways, so the rules are `required: false`, and two rules may
  feed one metric. A temperature is read by one rule as `14` and by another,
  with `scale: -1`, as `M05`. A pressure in inches of mercury (`A3012`) is
  scaled to hectopascals beside the rule for `Q1021`. Knots become metres per
  second in the same way.
- The line before the report, `2026/10/03 09:00`, is when it was made.
  [`time_format: "2006/01/02 15:04"`](#reading-a-date-or-a-time-as-the-value)
  reads it as `metar_observation_timestamp_seconds`.

```sh
curl 'http://localhost:8080/probe?collector=metar&target=https://tgftp.nws.noaa.gov&param_station=EGLL'
```

The [`static-targets.yaml`](../examples/metar/static-targets.yaml) beside it
scrapes three airports every ten minutes, each adding its `city` label to the
`station` the collector reads from the report.

[`examples/config.mempool.json-test.yaml`](../examples/config.mempool.json-test.yaml)
reads three endpoints of [mempool.space](https://mempool.space/docs/api/rest)'s
REST API, which every self-hosted mempool instance also serves. Its three
collectors share one request through a YAML anchor:

- the recommended fee rates, one series per key of the answer with
  [`items: to_entries[]`](#metrics-per-item), with the keys renamed by a
  label's [`value_map`](#mapping-text-to-values-and-scaling-them);
- the backlog of unconfirmed transactions, with its fees scaled from
  satoshis to bitcoin;
- the height of the newest block, an answer that is only a number, read as
  text by a regex.

[`examples/config.promdemo.prometheus-test.yaml`](../examples/config.promdemo.prometheus-test.yaml)
passes a Prometheus server's own `/metrics` through, from the project's
[public demo server](https://prometheus.demo.prometheus.io) or any other. It
has no metrics rules. [`include` and `exclude`](#collector-wide-labels) keep
about two dozen families out of everything the server exposes, including a
whole histogram and a whole summary. `rename` gives the `process_*` and
`go_*` families, whose names every Go program exposes, names specific to the
server:

```sh
curl 'http://localhost:8080/probe?collector=prometheus_server&target=https://prometheus.demo.prometheus.io'
```

[`examples/config.grafanastatus.json-test.yaml`](../examples/config.grafanastatus.json-test.yaml)
is a complete collector for [status.grafana.com](https://status.grafana.com),
and for any page hosted on Atlassian Statuspage, because they all publish the
same `/api/v2/summary.json`:

```sh
curl 'http://localhost:8080/probe?collector=statuspage&target=https://status.grafana.com'
```

It exposes the page's overall indicator, every component and component group,
unresolved incidents by impact, scheduled maintenances by status, and the
start of the next maintenance. Component names repeat on that page: the same
region appears under most product groups, and occasionally twice in one
group. Each component series therefore also carries `component_id` and
`group`, which keeps the series distinct. The group is found through `$root`:

```yaml
- name: group
  expression: '.group_id as $id | first($root.components[] | select(.id == $id)) | .name'
```

The component series also carry `cloud_provider` and `cloud_zone`, parsed from
names such as `AWS Ireland - prod-eu-west-6: API` (`AWS`, `prod-eu-west-6`) with
jq's `capture`:

```yaml
- name: cloud_zone
  expression: 'first(.name | capture("^(?<provider>AWS|Azure|GCP|GCS) (?<location>.+?)(?: - | )(?<zone>[a-z][a-z0-9-]*[0-9])(?::|$)")) | .zone'
```

A component whose name carries neither, such as `Support Tickets`, matches
nothing and so has neither label.

For every component that is not operational, the example also exposes
`statuspage_component_incident_info`. Its labels name the incident or
maintenance in progress behind the status and carry that event's latest
update as `message`, collapsed to one line and cut to 300 bytes by
`truncate: true`. Maintenance that is only scheduled is not counted as the
cause. A component marked down with no event behind it still gets the
series, without those labels.

No series carries the page's name. Prometheus labels every series with the
target it probed (`instance`), which already distinguishes two pages.
`statuspage_info{page="Grafana Cloud"}` carries the name once, for
dashboards.

[`examples/tcp/`](../examples/tcp/config.yaml) reads three services that
report their statistics as text over TCP, with the [`tcp`](TCP.md) request
type: memcached's `stats` and `stats slabs`, read up to their `END` line,
ZooKeeper's `mntr` and `ruok`, and HAProxy's `show stat`. The first two are
read with regular expressions,
and HAProxy's CSV by its columns. Its
[`static-targets.yaml`](../examples/tcp/static-targets.yaml) scrapes a
memcached pair, a ZooKeeper ensemble and an HAProxy:

```sh
curl 'http://localhost:8080/probe?collector=memcached&target=localhost:11211'
```

## Mapping text to values and scaling them

When a status has an order, such as up, degraded and down, one number per
status is simpler than a series per status. `value_map` turns the text an
expression gives into the value, and `"*"` maps any value it does not list:

```yaml
- name: app_state
  description: 1 up, 0.5 degraded, 0 down, -1 anything else
  expression: 'state: (\w+)'
  value_map:
    up: 1
    degraded: 0.5
    down: 0
    "*": -1
```

The value is looked up as text:

- a regex capture, the text of a CSS element or an XPath node, or a CSV
  cell, without surrounding blanks;
- a jq or yq number as JSON writes it (`7`, `0.5`);
- a boolean as `true` or `false`.

Letter case matters. `"*"` catches numbers too. Without it, a value the map
does not list is read as a number, and one that is not a number fails the
rule with a message that says so.

The error shows the value as you would read it. Text is quoted and cut to
its first 64 bytes when it is longer: `metric "state": value "n/a" is not a
number; map text to numbers with value_map`. An object or an array is
described by what it is, not by its whole content: `value is an object with
2 keys, not a number`, `an array of 3 items`, `null`. That usually means the
expression stops one field short. A jq or yq boolean, `true` or `false`, is
read as `1` or `0`. The same words as text, in a CSV cell or an HTML
element, are [not numbers](#what-counts-as-a-number).

### What counts as a number

Text is a number when it is written as one:

- an integer or a decimal, with or without digits on either side of the
  point (`42`, `-17`, `007`, `3.14`, `.5`, `5.`);
- an exponent (`1.5e3`, `2E-3`) and a leading `+` or `-`;
- `NaN`, `Inf` and `Infinity` in any letter case, the last two with or
  without a sign.

Surrounding blanks do not matter. An integer too long for a float is read as
the nearest float: `9007199254740993` is `9007199254740992`. A number too
small for a float is `0` (`1e-400`). A number too large is not rounded to
infinity; it fails its rule (`value "1e400" is beyond the range of a 64-bit
float`). These rules apply equally to a CSV cell, a regex capture, the text
of a CSS element or an XPath node, and a jq or yq string.

Anything else is text and fails its rule as `value "..." is not a number`:

- a thousands separator (`1,234`, `1 234`, `1_000`) or a decimal comma
  (`1,5`);
- a percent sign or a unit (`85%`, `12.5 MB`), or a currency;
- hexadecimal, octal and binary (`0x1F`, `0x1p-2`, `0o17`, `0b101`);
- digits that are not ASCII;
- the words that exports write in place of a value: `N/A`, `-`, `null`, and
  `true`, `false`, `yes`, `no`, `on` and `off` written as text (a JSON or
  YAML boolean is `1` or `0`).

An empty cell is not a failure of this kind but a
[missing value](#when-a-metric-cannot-be-extracted).

The remedies are:

- The [value-parsing helpers](#value-parsing-helpers), which read a size, a
  duration, a time or a percentage written for people (`12.5 MB`, `1h2m`,
  `85%`) in a jq or yq expression or a Python script.
- `value_map`, for texts that stand for a value (`"N/A": 0`, `"yes": 1`,
  `"1_000": 1000`).
- A `pre_script`, which can rewrite a column before the rules read it: read
  `85%` with `parse_percent`, or turn `1.234,56` into `1234.56`.

`value_map` reads only the texts it lists, so it suits a handful of words,
not a column of decimal commas. That takes two lines of a pre-script:

```yaml
transform:
  type: csv
  pre_script: |
    for row in data:
        row["price"] = row["price"].replace(".", "").replace(",", ".")
```

Where an XPath function or operator computes a number (`number(//v)`,
`//v * 1`), the XPath engine converts the text. It reads decimal numbers
only, with a `-` and an exponent but no `+`: `+5`, `Inf`, `1_000` and
`0x1p-2` are not numbers to it. Select the node itself, `//v`, to have its
text read by the rules above.

An unquoted value of a YAML response is already a number before the exporter
reads any text, by YAML's own syntax: `v: 1_000` is 1000, `v: 0x10` is 16 and
`v: 017` is 15. Only a quoted YAML string, like a JSON string, is text to a
rule.

The numbers in the configuration itself follow YAML: `scale: 1_000` is 1000
there.

`NaN`, `Inf` and `Infinity` are numbers where a response writes them as the
text of a cell or an element. That is the value the source gives, and it is
exported, so `//v` over `<v>NaN</v>` is a series whose value is NaN. A NaN
that an XPath expression computes is different: `number(//v)` over
`<v>n/a</v>` is the XPath engine reporting that it could not read a number.
That is the rule's [missing value](#when-a-metric-cannot-be-extracted), with
the error `metric "v" XPath "number(//v)" computed NaN, not a number`. The
first is what the source says, and the second is what the engine says about
text that was not a number. An expression that is one `sum()` over nodes of
which one is `NaN` results in NaN and is computed, so it is a missing value
too. Such a `sum()` over infinities of one sign is that infinity, and is
exported.

`scale` multiplies the value, whether mapped or read as a number: `0.001`
for milliseconds to seconds, `100` for a fraction to a percentage. A scale
that is written as exactly one over a whole number, such as `0.001`,
`0.000000001`, `1e-9` or `0.5`, divides by that number instead. 412
milliseconds are then `0.412` seconds, not the `0.41200000000000003` that
multiplying by the binary approximation of `0.001` gives. A scale that only
comes close to such a number, such as `0.3333333333` or `1.5e-9`,
multiplies like any other:

```yaml
- name: api_latency_seconds
  expression: .latency_ms
  scale: 0.001
```

Both work in every transform with rules: `regex`, `css`, `xpath`, `csv`, `jq`
and `yq`.

A label takes a `value_map` too, from text to text, for example from a code
to its name, with `"*"` for any other value. Without a match and without
`"*"`, the value is kept as it is. A value mapped to `""` leaves the label
off:

```yaml
- name: worker_up
  items: .workers[]
  expression: 1
  labels:
    - name: state
      expression: .state
      value_map: {"1": running, "2": stopped, "0": "", "*": unknown}
```

Restrictions:

- A label's `value_map` needs a rule with a `name`, and an expression to
  map. It is refused on a static label, on a `python` rule and, when it maps
  a value to `""`, on a `required` label.
- A `prometheus` rule takes `scale`, for plain samples only (the bounds of a
  histogram or summary are values too), and not `value_map`, because its
  values are already numbers.
- A `python` script sets its values itself and takes neither.
- `scale` must be a finite number other than 0.

A map that is long, or shared by many rules, can go in a file.
`value_map_file` names one, on a rule or on a label, together with
`value_map` or in its place:

```yaml
- name: device_state
  items: .devices[]
  expression: .state
  value_map_file: /etc/exporter/maps/states.yaml
  labels:
    - name: site
      expression: .site_id
      value_map: {"0": unknown}
      value_map_file: /etc/exporter/maps/sites.yaml
```

- The file is a YAML or JSON mapping with one key and value per line
  (`"17": Frankfurt`), of at most 10,000 entries and 1 MiB. A rule's file
  maps to numbers, and a label's to text.
- It is read when the configuration loads and merged with the `value_map`
  beside it, whose entries take precedence. From then on the rule behaves as
  if the whole map were written in it.
- The path is absolute.
- With `--config.watch-interval`, an edit of the file reloads the configuration. A
  file that is missing or is not a mapping refuses the load, with an error
  that names the rule and the file.
- The [target allocator](ALLOCATOR.md) does not open the file. Mount it on
  every replica.
- A collector written on the [Collectors page](DEBUGGING.md#debugging-collectors) cannot name
  one, outside [dangerous debug mode](DEBUGGING.md#dangerous-debug-mode).

Rules with the same `name` make one metric, so a label they share must be
mapped the same way. Two such rules that give one label different
`value_map`s are refused at load, because the same value would read as two
names in one series. Give them one `value_map`, or different names. The map
applies by the series' name: a `prometheus` rule without a `name` keeps each
series' own name, and its series with a name that another rule has take that
rule's `value_map`, including its static labels. A label with
`truncate: true` is cut after it is mapped, so the exported value is within
the limit (see [Long label values](#long-label-values)).

### Adding up nodes with `sum()`

XPath defines the sum of text that is not a number as NaN. That does not say
which node it was, and a comparison hides it: `sum(//v) > 10` is then false.
The exporter therefore reads the nodes of a `sum()` itself, and a sum has a
value only when every node it adds up is a number. Blanks around a number do
not count:

- An expression that is one `sum(...)` and nothing else, such as
  `sum(//td[@class='bytes'])`, is added up by the exporter, which reads
  each node's text as it reads the text of a node a rule selects. A node that is not a number (`n/a`, `1,234`, `12 MB`, an empty
  cell) leaves the rule
  [missing its value](#when-a-metric-cannot-be-extracted), handled by
  `required` and `error_mode` like any missing value:
  `metric "bytes" HTML XPath "sum(//td[@class='bytes'])" cannot be computed:
  it adds up text that is not a number, first "n/a" (2 of 14 nodes)` (over
  XML the message says `XPath`). Exclude such nodes with a predicate, as in
  `sum(//td[@class='bytes'][number(.) = number(.)])`. Alternatively, select
  the nodes with a rule of their own, where `value_map` or a `pre_script`
  turns the text into numbers, and add the series up in PromQL.
- Where `sum()` is part of a larger expression, as in
  `sum(//v) div count(//v)` or `round(sum(//v))`, the engine computes it
  with the rest. The rule is missing its value when a node is not a number to
  the engine, which `+5` and `Inf` are not either: `metric "mean" XPath
  "sum(//v) div count(//v)" cannot be computed: sum(//v) adds up text that is
  not a number, first "n/a" (1 of 3 nodes)`.
- A label follows the same rule: `sum(../td)` is the sum of all its cells,
  and a label with a cell that is not a number cannot be read. A label has
  no missing value, so its series fails, as the metric's `error_mode` says,
  with an error that names the metric, the node and the label. The series of
  the other nodes are still produced.

This covers the calls of `sum()` that are evaluated where the expression is,
that is, outside every predicate.

- A `sum()` inside a predicate, as in `//row[sum(v) > 10]`, is evaluated by
  the engine for each node the predicate is applied to. With a node that is not
  a number it is NaN there, and the comparison is false.
- An argument that is a number or a string, not a node-set, is also left to
  the engine. `sum(count(//v))` is that number. A string, as in
  `sum(string(//v))` or `sum(translate(//v, ',', ''))`, is the number it
  reads as, with no surrounding blanks. On a string that is not a number
  the engine fails, which is
  [the rule's failure](#when-the-xpath-engine-fails-on-an-expression):
  `metric "v" XPath "sum(string(//v))" cannot be evaluated: the XPath engine
  failed on it: sum() function argument type must be a node-set or number`.
  Use `number(...)` for one value that may not be a number; that is then the
  rule's missing value.
- A prefix before the name is ignored, as the engine ignores it:
  `fn:sum(//v)` is `sum(//v)`, alone and as part of a larger expression.

The nodes of a sum are read whether or not the engine would actually
evaluate it, as on the right of an `or` whose left side is true. Where the
engine fails on reading them, as it does on a predicate that it cannot
evaluate over the response, the sum is left to the engine. The rule then has
its value when the engine never reaches the call, and fails when it does.

## Reading a date or a time as the value

A date or a time in a response, such as when a report was made, when a job
last ran or when a certificate expires, is worth a series whose value is
that time in Unix seconds. `time() - app_last_backup_timestamp_seconds` then
gives how long ago it was. `time_format` declares that the text an
expression gives is a time, and how it is written:

```yaml
- name: app_last_backup_timestamp_seconds
  expression: .backup.finished_at        # "2026-10-03 09:00:07"
  time_format: "2006-01-02 15:04:05"
  time_zone: Europe/Sofia
```

`time_format` is a name, in any letter case, or a layout:

- `rfc3339` reads `2026-10-03T09:00:00Z` and `2026-10-03T12:00:00.25+03:00`,
  with or without a fraction of a second.
- `rfc1123` reads the date of an HTTP header, `Sat, 03 Oct 2026 09:00:00 GMT`,
  and the same with a numeric zone, `+0300`.
- A layout is the reference time, `Mon Jan 2 15:04:05 MST 2006`, written the
  way the text writes its times. This is the convention of Go's `time`
  package, which Promtail and Telegraf also use for layouts. Each part of
  the reference time has its own number, so the layout shows where each part
  is:

| Part | Written in a layout as |
| --- | --- |
| Year | `2006`, or `06` for two digits |
| Month | `01`, `1`, `Jan` or `January` |
| Day | `02`, `2`, or `002` for the day of the year |
| Weekday | `Mon` or `Monday` |
| Hour | `15`, or `03` or `3` with `PM` |
| Minute | `04` |
| Second | `05`, which reads a fraction after the seconds too, of any length or none; `05.999999999` does the same, and `05.000` reads exactly three digits |
| Zone | `Z07:00` (`Z` or `+03:00`), `-0700`, `-07:00`, or `MST` for an abbreviation |

| Text | `time_format` |
| --- | --- |
| `2026-10-03` | `"2006-01-02"` |
| `2026/10/03 09:00` | `"2006/01/02 15:04"` |
| `03.10.2026 09:00:07` | `"02.01.2006 15:04:05"` |
| `Oct 3, 2026 9:00 PM` | `"Jan 2, 2006 3:04 PM"` |
| `20261003T090007Z` | `"20060102T150405Z07:00"` |

Quote a layout, so that YAML passes it on as text. The dots, the slashes, a
`T` between the date and the time, and any other text that is not one of the
parts above stand for themselves.

A part is a part wherever it appears, whatever was intended:

- the digits `1` to `5` and `01` to `06`, even inside a longer number, and
  `15`, `2006` and `002`;
- the names `Jan`, `January`, `Mon` and `Monday`;
- `PM`, `pm` and `MST`;
- `-07` and `Z07`;
- zeros or nines after a dot or a comma.

In `"Q4 2006-01-02"` the `4` is the minute, so the text may have any number
there. The `3` of `"… UTC+3"` is an hour, and the layout is refused because
it has no `PM` beside it. When the text has such digits or words around its
time, make the rule's expression return the time alone, as a regex capture
group does, and write the layout for that.

Fractions and two-digit years:

- A fraction of a second needs nothing in the layout: seconds written `05`
  read `07`, `07.5` and `07,123456` alike. Write `05` or, to the same
  effect, `05.999999999`.
- Zeros after the seconds stand for exactly that many digits: `05.000` reads
  `07.123` and neither `07` nor `07.5`.
- A two-digit year, `06`, is a year from 1969 to 2068: `69` to `99` are in
  the 1900s.

A layout is written without blanks before or after it, as the text is read
without its own. The hour of a 12-hour clock needs `PM` (or `pm`) in the
layout: `"2006-01-02 03:04:05"` could read no afternoon, so it is refused.
Write `15` for a 24-hour clock.

The value is the time in Unix seconds, with any fraction of a second kept.
[`scale`](#mapping-text-to-values-and-scaling-them) applies afterwards:
`1000` gives milliseconds. A time already written as a number of Unix
seconds needs no `time_format`, and one in milliseconds needs only
`scale: 0.001`.

**Time zones.**

- A text that names its zone or its offset from UTC is read by it, when the
  layout has the zone as one of its parts: `Z07:00`, `-0700`, `-07:00` or
  `MST`.
- A text that does not is read in `time_zone`, an IANA name such as
  `Europe/Sofia` or `America/New_York`, with the offset that zone has on
  that day, including summer time. Without `time_zone` it is read as UTC.
- A zone typed into the layout literally, as the text has it (the `Z` of
  `"2006-01-02T15:04:05Z"`, a `UTC` or a `GMT`), is text to match, not a
  zone. Such a text is therefore read in `time_zone` as well. Write `Z07:00`
  or `MST` in its place.
- The zones are built into the binary, so they are known in an image or on a
  host that has no zone files.
- An abbreviation in the text (`MST` in the layout) is read as one of
  `time_zone`'s own (`EET` and `EEST` with `Europe/Sofia`), or as `UTC` or
  `GMT`. `GMT+3` and `GMT-5`, that is `GMT` with a whole number of hours,
  are that many hours ahead of UTC or behind it. Any other abbreviation
  fails the rule, because an abbreviation alone does not determine an
  offset.

On the night the clocks change, a local time without a zone of its own is
one of two moments, or none. It is then read as Go's `time.Date` reads it,
by the offset before the change or the one after, with no guarantee of
which. In `Europe/Sofia`, `2026-10-25 03:30`, which the clocks show twice,
is read as the second occurrence, in winter time (01:30 UTC), and
`2026-03-29 03:30`, which they skip, as an hour after 02:30 (01:30 UTC). A
source that writes UTC or its offset has no such hour.

**What is read, and failures.** The text is read without its surrounding
blanks, like `value_map`'s. `time_format` works in every transform with
rules: on a regex capture, the text of a CSS element or an XPath node, a CSV
cell, and a jq or yq string.

- A jq or yq value that is not text, such as a number or an object, fails
  the rule with a message that says `time_format` reads text.
- An empty or absent text is a missing value, as for any rule.
- Text that is not a time in the format fails the rule, under its
  [`error_mode`](#when-a-metric-cannot-be-extracted), with an error that
  names the text and the format: `metric "app_last_backup_timestamp_seconds":
  value "never" is not a time in time_format "2006-01-02 15:04:05"; write
  the layout as the text writes the reference time, Mon Jan 2 15:04:05 MST
  2006`.

**Checks at load.** All of the following is
[checked when the configuration loads](CONFIGURATION.md#checked-when-the-configuration-loads):

- `time_format` and `value_map` cannot be combined, because each turns the
  text into the value. Neither a `python` nor a `prometheus` rule takes
  `time_format`.
- A layout must have a year, a month and a day. `15:04` alone is not a point
  in time, and `yyyy-mm-dd` or `%Y-%m-%d`, layouts of other conventions,
  contain no part of the reference time at all.
- A sample date, `2026-10-03`, or the name of another format, `iso8601`, is
  read as a layout too, with its digits as parts. It is refused for what
  that layout lacks or cannot read, with a message that ends by explaining
  what a layout is.

Either key written empty, `time_format: ""` or `time_zone: ""`, counts as
the key left out, like every optional key of free text in the configuration:

- A rule with `time_format: ""` reads its value as a number and may have a
  `value_map`.
- `time_zone: ""` is UTC beside a `time_format`, and has no effect without
  one.
- `time_format: ""` beside a `time_zone` that names a zone is refused as
  `time_zone` without `time_format`.

The [schema](CONFIGURATION.md#editor-support) describes each key the same way.

## Value-parsing helpers

Targets often write a value for people instead of as a number. Redis's
`used_memory_human` is `1.00M`, an API reports an uptime as `1h2m` and a
load as `55.12%`, a status page shows `Sat, 03 Oct 2026 09:00:00 GMT`, and a
Kubernetes object requests `250m` of CPU and `2Gi` of memory. Five helpers
read those forms, so that a rule does not need its own regular expression to
take them apart. In every jq and yq expression they are functions of their
input:

```yaml
- name: redis_memory_used_bytes
  expression: .info.memory.used_memory_human | parse_bytes   # "1.00M" -> 1048576
- name: app_uptime_seconds
  expression: .uptime | parse_duration                      # "1h2m3.5s" -> 3723.5
- name: app_last_backup_timestamp_seconds
  expression: .backup.finished_at | parse_time              # "2026-10-03T09:00:00Z" -> 1791018000
- name: app_cpu_ratio
  expression: .cpu | parse_percent                          # "55.12%" -> 0.5512
- name: kube_pod_container_memory_request_bytes
  expression: .resources.requests.memory | parse_quantity   # "2Gi" -> 2147483648
```

A [Python](PYTHON.md) script or pre-script has them as functions of the same
names, as in `parse_bytes(row["size"])`. The jq and Python versions give the
same number and fail with the same message for every input: both are tested
against one file of test vectors, `testdata/values/helpers.json`.

| Helper | Reads | Gives | Examples |
| --- | --- | --- | --- |
| `parse_bytes` | A size: a number, then blanks or none, then a unit or none | Bytes | `512` and `512B` → 512; `1.00M`, `1M` and `1 MiB` → 1048576; `1.5K` → 1536; `2.5 GB` → 2500000000; `1kB` → 1000 |
| `parse_duration` | A duration as Go writes one, as a clock, or in ISO 8601 | Seconds | `1h2m3.5s` → 3723.5; `500ms` → 0.5; `2d4h` → 187200; `01:02:03` → 3723; `1-02:03:04` → 93784; `PT1H2M3S` → 3723; `P1DT2H` → 93600 |
| `parse_time` | A date and time with its zone: RFC 3339, or an HTTP date | Unix seconds | `2026-10-03T09:00:00Z`, `2026-10-03T12:00:00.25+03:00` → 1791018000, 1791018000.25; `Sat, 03 Oct 2026 09:00:00 GMT` → 1791018000 |
| `parse_percent` | A number followed by `%` | A ratio | `55.12%` and `55.12 %` → 0.5512; `100%` → 1; `-3.5%` → -0.035 |
| `parse_quantity` | A [Kubernetes quantity](https://kubernetes.io/docs/reference/kubernetes-api/common-definitions/quantity/): a number, then a suffix or none | Its base unit: cores, bytes, a count | `250m` → 0.25; `2Gi` → 2147483648; `500M` → 500000000; `1e3` → 1000; `-100m` → -0.1 |

The exact rules for each:

- **A number** is digits, with or without a fraction after a dot (`3`, `3.5`,
  `.5`, `5.`), and at most 100 digits. It has no sign (except where
  `parse_duration`, `parse_percent` and `parse_quantity` accept one, below),
  no exponent such as `1e3` (except as `parse_quantity`'s suffix), no
  thousands separator and no decimal comma. Blanks around the whole text
  (spaces, tabs and line ends) are dropped, as a rule drops them around a
  value.
- **`parse_bytes`**: no unit and `B` are bytes; `KiB`, `MiB`, `GiB`, `TiB`,
  `PiB` and `EiB` are powers of 1024 (IEC); `kB`, `MB`, `GB`, `TB`, `PB` and
  `EB` are powers of 1000 (SI); and a bare letter, `K`, `M`, `G`, `T`, `P` or
  `E`, is a power of 1024, as Redis, `ls -h`, `df -h` and Java's `-Xmx` write
  sizes. The unit is read in any case, so `KB`, `kb` and `mib` are units too,
  and a lower-case `b` is bytes, not bits. Blanks between the number and the
  unit are allowed. A sign, an unknown unit (`1 Ki`, `1 KB/s`, `1 bytes`) or
  anything after the unit fails.
- **`parse_duration`**, in one of three forms:
  - as Go's `time.ParseDuration` reads it, with `d` for a day of 24 hours:
    numbers each followed by its unit, `ns`, `us` (or `µs`), `ms`, `s`, `m`,
    `h` or `d`, written together (`1h2m3.5s`, `1.5h`, `2d4h`), or `0` alone.
    Only this form takes a leading `-` or `+`, as Go's does: `-1.5s` is
    -1.5. The units are in lower case, and there are no blanks between the
    parts.
  - as a clock: `MM:SS`, `HH:MM:SS`, and with days `D-HH:MM:SS` or
    `D.HH:MM:SS`, as `ps -o etime`, Slurm and .NET write elapsed time, with a
    fraction of a second after the seconds (`01:02:03.250`). The first field
    is as long as it needs to be (`100:00:00` is 100 hours, `75:00` 75
    minutes); each after it is two digits, under 24 for the hours after days
    and under 60 for minutes and seconds. Two fields are minutes and
    seconds, not hours and minutes.
  - in ISO 8601: `P`, then weeks (`W`) and days (`D`), then `T` and hours
    (`H`), minutes (`M`) and seconds (`S`). Each part is optional, but at
    least one must be present. The parts are in that order and in upper
    case, and only the last part may have a fraction: `PT1H2M3S`, `P1DT2H`,
    `PT0.5S`, `P2W`. Years and months (`P1Y`, `P1M`) are refused, because
    they have no fixed length in seconds.
- **`parse_time`** reads
  - RFC 3339 and the ISO 8601 date and time that it is a form of, such as
    `2026-10-03T09:00:00Z`. Between the date and the time stands `T`, `t` or
    a blank. A fraction of a second is optional. The zone is `Z` (or `z`) or
    an offset: `+03:00`, `+0300` or `+03`;
  - the HTTP date of RFC 1123, `Sat, 03 Oct 2026 09:00:00 GMT`, with `GMT`,
    `UTC` or an offset such as `+0300`, the day in one digit or two, and
    the names of the day and the month in any case. The day of the week
    must be the date's.

  Any year from `0000` to `9999` is read, in the Gregorian calendar extended
  back before its adoption. A time before 1970 is negative:
  `1969-12-31T23:59:59Z` → -1.

  A date and time without a zone or an offset, `2026-10-03 09:00:00`, is
  refused instead of being read as UTC, because it does not identify one
  point in time. Seconds must be written and be under 60, and the date must
  exist (`2026-02-30` fails). To read a time in any other layout, use a
  rule's [`time_format`](#reading-a-date-or-a-time-as-the-value), which
  takes a layout and a `time_zone`, or `strptime` and `mktime` in jq. The
  helper reads only the two forms that carry their zone in the text.
- **`parse_percent`**: a number with or without a sign, optional blanks, and
  a `%`, which is required. It gives the ratio, a hundredth of the
  percentage, because Prometheus keeps ratios in their base unit, 0 to 1.
  `55.12%` is `0.5512`, consistent with the other ratios of a target, and a
  query needs no division by 100. Multiply by 100 with the rule's `scale` to
  keep the percentage.
- **`parse_quantity`**: a number with or without a sign, followed directly,
  with no blank, by a case-sensitive suffix, as Kubernetes writes CPU,
  memory, storage and counts:
  - `Ki`, `Mi`, `Gi`, `Ti`, `Pi` and `Ei` are powers of 1024.
  - `n`, `u`, `m`, `k`, `M`, `G`, `T`, `P` and `E` are powers of 1000, from
    a billionth to 10^18, so `m` is a thousandth and `M` a million.
  - `e3` or `E-3` (`e` or `E`, an optional sign, and one or two digits) is a
    power of ten.

  It gives the quantity in its base unit: `250m` of CPU is 0.25 cores, and
  `2Gi` of memory is 2147483648 bytes. `K`, a blank before the suffix, and
  anything after the suffix fail.

Each number is read exactly and rounded to a float once. `1.1GB` is
1100000000 and `0.1s0.2s` is 0.3, not 1100000000.0000002 and
0.30000000000000004, which multiplying and adding floats along the way would
give.

Each helper reads text. `parse_bytes`, `parse_duration` and `parse_quantity`
also accept a number (a JSON or YAML number in jq, an `int` or a `float` in
Python), treat it as bytes, seconds or a quantity already, and return it
unchanged, because an API that writes `"1.5K"` for one value may write
`1536` for another.

Anything else fails with a message that says what the helper reads, such as
`parse_time reads text, not a number`. That covers `null` (`None`), a
boolean, an object, an array, and a number given to `parse_time` or
`parse_percent`. Pass a field that a response may omit only when it is
present, as in `.uptime | values | parse_duration`, so that it is a
[missing value](#when-a-metric-cannot-be-extracted) instead of a failure.

Text that a helper cannot read fails like any other failing expression of
its transform:

- A jq or yq rule fails with the helper's error, under the rule's
  [`error_mode`](#when-a-metric-cannot-be-extracted). `try ... catch` and
  `?` catch it, as they catch any jq error.
- A Python script or pre-script gets a `ValueError` (a `TypeError` for input
  that is not text), which the script may catch and which otherwise fails it
  like any exception.

The message names the helper, quotes the text (cut to its first 64 bytes,
with its length, when it is longer) and says what to write:

```text
parse_bytes cannot read "12 KB/s" as a size: write a number, then optionally blanks and a unit: B, KiB to EiB, kB to EB, or K to E
parse_duration cannot read "P1M" as a duration: years and months have no fixed length in seconds
parse_time cannot read "2026-10-03 09:00:00" as a time: it names no zone or offset, so it is no single moment; add Z or an offset
parse_percent cannot read "55.12" as a percentage: write a number followed by %, such as 55.12%
parse_quantity cannot read "1K" as a quantity: write a number and a Kubernetes suffix or none: Ki to Ei, n, u, m, k, M to E, or an exponent such as e3
```

The helpers are gojq functions that the exporter adds, named so that none
hides a builtin of jq or gojq. They are available in every jq expression the
exporter evaluates, including those of [pagination](REQUESTS-PAGINATION.md#pagination)
and [logins](AUTHENTICATION.md#logging-in-to-a-target).

## Programs written for jq

The engine is [gojq](https://github.com/itchyny/gojq), which lacks a few
names that jq has. The exporter adds them, so a program written and tested
with `jq` loads unchanged:

| Name | Here |
| --- | --- |
| `debug`, `debug(message)`, `stderr` | Hand their input on. A scrape writes nothing of it: the exporter has no terminal, and a target's answer is not for its log. A [debug probe](DEBUGGING.md#debug-probes) and a run of the Collectors page show each value, as below. |
| `input_line_number`, `input_filename` | `0` and `null`: a program has one input, of no file. |
| `have_literal_numbers`, `have_decnum` | `true` and `false`: a whole number keeps every digit, and there are no decimal numbers. |
| `toarray` | Its input when that is an array, and otherwise an array of it. |
| `@base32`, `@base32d` | Encode text as base32, and decode it, padded or not, also in a string, as `@base32 "id=\(.id)"`. |

`input`, `inputs` and a module read with `import` or `include` are refused
when the configuration loads, because a program has exactly one input and no
files. `$ENV` and `env` are empty.

To see an intermediate value of an expression, put `debug` where the value
is and probe with `debug=true`, or run the collector on the Collectors page. Each
value is a line of the report's log, with its rule and its expression;
`debug(message)` shows the message instead.

```yaml
- name: queue_jobs
  items: .queues[] | debug
  expression: .jobs | debug("jobs of \(.)") | tonumber
```

```text
level=INFO msg="jq debug" rule="metric \"queue_jobs\"" expression=".queues[] | debug" value="{\"jobs\":\"7\",\"name\":\"mail\"}"
level=INFO msg="jq debug" rule="metric \"queue_jobs\"" expression=".jobs | debug(\"jobs of \\(.)\") | tonumber" value="\"jobs of 7\""
```

A value is written as JSON and cut after 1024 bytes, and a transform shows
its first hundred lines. A `debug` left in a rule costs a normal scrape
nothing.

## Histograms from a list of values

A response often lists things one by one: the requests of the last minute
with their durations, the files of a directory with their sizes, the jobs of
a queue with their ages. For such data a distribution is more useful than a
series per item, and cheaper to store. A rule of `type: histogram` with a
`histogram` block counts the values it reads into a histogram instead of
making each one a series, without a Python script:

```yaml
metrics:
  - name: request_duration_seconds
    description: Durations of the requests the target lists.
    type: histogram
    expression: .requests[].duration_ms
    scale: 0.001
    histogram:
      buckets: [0.005, 0.01, 0.05, 0.1, 0.5, 1, 5]
```

Nothing changes for a rule without the block: `type: histogram` without it is
still refused for every transform except `prometheus`. The block is accepted
by the `jq`, `yq`, `xpath`, `css`, `csv` and `regex` transforms. It is
refused on a `prometheus` rule, which passes on the target's histograms with
their own buckets, and on a `python` rule, whose script makes its series
itself.

**The values.** The values are the ones the rule would otherwise turn into
series, read in the same way:

- every value a `jq` or `yq` expression gives, or the one value of each item
  with `items`;
- the text of each node an XPath expression selects, or the one value it
  computes;
- each match of a regex;
- a column's cell in each row of a CSV;
- the text of each element a CSS selector matches within each item with
  `items` or, without `items`, of every element it matches. (A rule of
  another type refuses more than one such element, because nothing would
  distinguish their series.)

`value_map`, `time_format` and `scale` apply to each value before it is
counted, so the `scale: 0.001` above counts milliseconds in buckets of
seconds.

**The buckets.** `buckets` are the upper bounds of the histogram's buckets:
finite numbers in increasing order, each once, at most 100. The `+Inf`
bucket is added automatically. These are refused: `+Inf` written in the
list, a bound out of order or written twice, NaN, `-Inf`, an empty list, and
the block on a rule of any other type or of none.

- A value is counted in every bucket whose bound is greater than or equal to
  it, as Prometheus' `le` means (a value of exactly 0.1 is in `le="0.1"`),
  and in `+Inf`.
- The `_sum` is the sum of the values, after `scale`, and the `_count` is how
  many there were.
- An infinity is counted as client libraries count one: `-Inf` in every
  bucket, `+Inf` in the `+Inf` bucket alone.

The histogram is written like any other: a `_bucket` line for each bound and
for `+Inf`, then `_sum` and `_count`. If the example's target lists requests
of 3ms, 40ms and 2s, the result is:

```text
# HELP request_duration_seconds Durations of the requests the target lists.
# TYPE request_duration_seconds histogram
request_duration_seconds_bucket{le="0.005"} 1
request_duration_seconds_bucket{le="0.01"} 1
request_duration_seconds_bucket{le="0.05"} 2
request_duration_seconds_bucket{le="0.1"} 2
request_duration_seconds_bucket{le="0.5"} 2
request_duration_seconds_bucket{le="1"} 2
request_duration_seconds_bucket{le="5"} 3
request_duration_seconds_bucket{le="+Inf"} 3
request_duration_seconds_sum 2.043
request_duration_seconds_count 3
```

**Labels.** The labels apply to the histogram, not to each value. A static
label is on every histogram of the rule. A label read from the response
splits the values into one histogram for each distinct set of label values,
in the order in which each set first appears. `items` makes this natural: in
the example below, a CSV with one request per row gives a histogram of
durations per method:

```yaml
transform:
  type: csv
metrics:
  - name: request_duration_seconds
    type: histogram
    expression: duration_ms
    scale: 0.001
    labels:
      - name: method
        expression: method
    histogram:
      buckets: [0.01, 0.1, 1]
```

- A label with an empty value is not a label. Values whose labels differ
  only in such a label therefore belong to one histogram, as they are one
  series to Prometheus.
- The values are grouped by what the label expressions give. If a label's
  `value_map` or `truncate: true` makes two sets identical afterwards, the
  result is two histograms of one series, which fails the scrape as a
  duplicate series. Map such values in the expression instead.
- Two sets that differ are two histograms whatever bytes their values hold.
  A value that is not UTF-8 is grouped by its bytes as read, before the
  exporter repairs it.

**Values that cannot be counted** are handled by the rule's
[`error_mode`](#when-a-metric-cannot-be-extracted), like any rule's value.
That covers a value that is not a number; NaN, which belongs to no bucket and
would make the sum NaN permanently (`metric "request_duration_seconds":
value is NaN, which a histogram cannot count`); and a missing value, such as
a `null` among the durations, as `required` says. Under `log` and `ignore`
the histogram counts the other values, and under `fail` the scrape fails.

**An empty list** gives a histogram that counted nothing, with every bucket,
the `_sum` and the `_count` at 0. The series therefore exists whether or not
the target listed anything, and an empty list is not a missing value,
whatever `required` says. Empty lists are: a `jq` expression that gives no
value, `items` that select nothing, an XPath expression or a CSS selector
that selects nothing, a regex that matches nothing, and a CSV without rows.

- Only a rule whose labels are all static has such an empty histogram. A
  rule with a label read from the response has no labels to give a
  histogram of no values, so it produces none.
- A `jq` path into a key the response lacks, such as `.requests[]` on a
  document without `requests`, is not an empty list but an error of the
  expression, as for any rule.

**Limits.** Each histogram is one series for
[`limits.max_metrics`](RUNNING.md#memory), however many values it counts, so a list of
a hundred thousand durations costs one series. A rule whose labels split its
values into more histograms than the limit allows fails the scrape, like a
rule with too many series. The number of values a response can hold is
bounded by its size (`max_response_bytes`).

**Reading the histogram.** The histogram describes the values of this one
response. It is built anew on every scrape and carries nothing over from the
previous one. Its buckets and its `_count` therefore go down as well as up
when the target's list changes, which never happens to a histogram kept by
Prometheus' client libraries. `rate()` and `increase()` over it are
meaningless unless the target's list itself only grows. Read it as it is,
for example with `histogram_quantile(0.95,
request_duration_seconds_bucket)` for the 95th percentile of the listed
durations, summed by `le` across targets where needed.

It is exported as a `histogram`: in the text format, in
[OpenMetrics](RUNNING.md#openmetrics) (not as a `gaugehistogram`, which Prometheus
reads as gauges) and to [OTLP](OTLP.md), where it is a histogram data point
with the bounds and counts of each bucket. `--dry-run` checks the block as
startup does. A [debug probe](DEBUGGING.md#debug-probes) counts each histogram as one
series of its metric and shows it among the metrics as the probe answers it.

## Derived series

A target often counts things that a dashboard wants as a ratio or a total.
memcached counts the gets that found their item and those that did not, not
its hit ratio. A queue lists its items by shard, where the depth of each
queue is wanted. A collector's `derived` list computes series from the
collector's own series after its transform has produced them. It works the
same way under every transform (`regex`, `csv`, `xpath`, `css`, `jq`, `yq`,
`python` and `prometheus`), so no Python script or recording rule is needed:

```yaml
- name: memcached
  request:
    type: tcp
    send: "stats\r\n"
    terminator: "END\r\n"
  transform:
    type: regex
  metrics:
    - name: memcached_get_hits_total
      type: counter
      expression: '(?m)^STAT get_hits (\d+)\r$'
    - name: memcached_get_misses_total
      type: counter
      expression: '(?m)^STAT get_misses (\d+)\r$'
  derived:
    - name: memcached_gets_total
      type: counter
      hidden: true
      sum: [memcached_get_hits_total, memcached_get_misses_total]
    - name: memcached_get_hit_ratio
      description: The share of gets that found their item
      ratio: [memcached_get_hits_total, memcached_gets_total]
```

```text
# HELP memcached_get_hit_ratio The share of gets that found their item
# TYPE memcached_get_hit_ratio gauge
memcached_get_hit_ratio 0.9
```

[examples/tcp/config.yaml](../examples/tcp/config.yaml) has this for a real
memcached. Each entry has a `name`, an optional `description` (the help
text) and a `type`: `gauge` (the default), `counter` or `untyped`. It sets
exactly one operation, with a list of the names of the families it reads:

| Operation | Computes |
| --- | --- |
| `sum: [a, b, ...]` | `a + b + ...` of two families or more, series by series |
| `difference: [a, b]` | `a - b`, series by series |
| `ratio: [a, b]` | `a / b`, series by series |
| `sum: [a]` with `by: [l, ...]` | the series of `a` added up into one for each set of values of the labels `l, ...`, the other labels dropped |
| `sum: [a]` with `by: []` | every series of `a` added up into one series without labels |

```yaml
derived:
  - name: queue_depth
    sum: [queue_items]
    by: [queue]
```

A histogram or a summary is read by its sum and its count, as
[described below](#histograms-and-summaries-in-derived-series). `sum` with
`by` also adds up whole histograms.

**Matching.** "Series by series" means what PromQL does when it matches two
vectors one to one without `on` or `ignoring`. A series of `a` is paired with
the series of `b` that has exactly the same labels, names and values (a
label with an empty value is not a label), and the result has those labels.
A series without a partner in every other family produces no derived series.
Neither does a label set that two series of one family share, because it has
no single partner. To compute over families whose labels differ, first add
up the one with more labels `by` the labels of the other, in a hidden entry,
and read that entry.

**Order and hidden entries.** The entries are computed in order, and an
entry may read an earlier one as it reads a rule. An entry with
`hidden: true` is computed for the entries after it and not exported, like
the sum of hits and misses above, which
`memcached_commands_total{command="get"}` already exports. A hidden entry
that no later entry reads is refused.

**No number, no series.** A result that is NaN or infinite produces no
series. A `ratio` over 0, such as the hit ratio of a server that has had no
get yet, is left out instead of being exported as NaN, which no query can
use. This is not a failure: the target answered every value it was asked
for.

### Histograms and summaries in derived series

An entry computes with one number per series. A histogram or a summary `x`
has two, `x_sum` and `x_count`, and an entry reads them by those names. So
the average is their ratio:

```yaml
derived:
  - name: request_duration_average_seconds
    ratio: [request_duration_seconds_sum, request_duration_seconds_count]
```

A histogram that has counted nothing has no average, and makes no series.
What the average covers depends on who keeps the histogram:

- A [histogram from a list of values](#histograms-from-a-list-of-values) is
  made anew on each scrape, so this is the average of the current list.
- A histogram that the target keeps counts since the target started, so this
  is the average since then, and after a while it barely moves. For the
  average of the last 5 minutes, use Prometheus:
  `rate(request_duration_seconds_sum[5m]) / rate(request_duration_seconds_count[5m])`.

`sum` with `by` adds the histograms of many series up into one for each set
of values of the labels: each bucket, the sum and the count. A target that
has a histogram for every pod is then stored as one for every region:

```yaml
derived:
  - name: region_request_duration_seconds
    description: How long requests took, by region
    sum: [request_duration_seconds]
    by: [region]
```

The entry's type is `histogram`, which can be left out. Later entries can
read its `_sum` and `_count`. The original histogram is still exported. To
store only the result, drop the original in Prometheus with
`metric_relabel_configs`.

- Only histograms with the same bucket bounds can be added up. Where those
  of one set of `by` labels differ, that set makes no series, the other sets
  make theirs, and it is a failure of the entry, as described under
  "Names known only at run time" below.
- If one of the histograms has no `_sum` or no `_count`, the result has none
  either. A sum that is not finite is left out too.
- Exemplars are not carried over.
- The quantiles of a summary cannot be added up. Its `_sum` and `_count` can.

For a percentile, use `histogram_quantile` in Prometheus, over the original
or the added-up histogram.

### When derived series are computed

**Where in the scrape.** The entries read the series as the rules produced
them:

- after each rule's `value_map`, `scale` and `time_format`, the label value
  maps and [truncation](#long-label-values);
- before `transform.labels`, `remove_labels` and `rename_labels`,
  [`metrics_prefix`](#prefixing-a-collectors-metrics) and
  [`name_escaping`](#utf-8-names), which then apply to the derived series as
  to every other.

Consequently, an operand is written as the rule's `name` is written, without
the prefix, and a label in `by` as the rule's label is named, before any
rename. A derived series gets the collector's static labels whatever its
operands' labels were, and has no timestamp, whatever its operands had.

Each exported derived series counts against
[`limits.max_metrics`](RUNNING.md#memory). A scrape whose rules and derived entries
produce more fails, as one whose rules produce too many does. A hidden
entry's series are not counted. Derived series are cached, served to
[static targets](STATIC-TARGETS.md) and exported to [OTLP](OTLP.md) like any
other. A [debug probe](DEBUGGING.md#debug-probes) lists each family it got as
`memcached_get_hit_ratio: 1 (derived: ratio of memcached_get_hits_total,
memcached_gets_total)`, and lists the entries that got none separately from
the rules.

**Checked at load.**

- An entry's name must not be the name of a rule of the collector or of
  another entry, nor a `_bucket`, `_sum` or `_count` of a histogram or
  summary rule. It is subject to the rules' name checks and to
  `limits.max_metric_name_length` as exported, and its `description` to
  `limits.max_help_length`.
- Each operand is the name of a rule of the collector or of an earlier
  entry, for a counter, a gauge or an untyped family, or the `_sum` or
  `_count` of a histogram or a summary. A whole histogram is read only by
  `sum` with `by`, and its `_bucket` by no entry.
- `type: histogram` is allowed only on a `sum` with `by` of a histogram,
  which takes no other type.
- `sum` reads two or more families, and `difference` and `ratio` read two.
  `by` is allowed only with a `sum` of one family, with each label listed
  once.

**Names known only at run time.** The series of a `python` script and of a
`prometheus` pass-through are named at run time. Under those two transforms:

- An operand that no rule names is accepted and read from the series of that
  name that each scrape produces. `x_sum` and `x_count` are read from a
  histogram or a summary `x` here too. If a scrape shows a family to be a
  histogram or a summary that the entry cannot read, the entry produces no
  series. That is a failure of the entry under `error_mode: log`:
  [logged](#when-a-metric-cannot-be-extracted) once per failing target,
  counted in `http_exporter_rule_failures_total` under the entry's name
  (which every entry has from 0), and shown by a debug probe.
- The target or the script may also export a family with an entry's own
  name, which no load check can detect. The entry's series would then be
  duplicates of the target's, which fail the whole scrape. The entry
  therefore produces none, and the scrape keeps the target's family as it
  came. That is a failure of the entry, logged, counted and shown like the
  histogram operand above, and a later entry that reads it reads no series.
- An operand of which the scrape has no series (one the target leaves out
  while it has nothing to count, or a name no target ever exports) gives the
  entry no series. That is not a failure, because the absence may be what
  the target means. A debug probe lists the entry among those that got none,
  with the operand that had none, as `requests_failed_ratio (operand
  requests_failed_total: no series)`, including the operands of a hidden
  entry it reads.

## Conditional metrics and labels

There is no `when` key. Each transform already expresses in its own language
which values become series, and a second, shared condition language would
duplicate that. Put the condition where the transform reads the value.

**jq and yq.** `select(...)` keeps the items that match, and
`if ... then ... else empty end` gives a value only when a condition holds.
`$status` and `$headers` are available for conditions on the answer itself.
A rule whose condition can leave it without a value needs
`required: false`. Otherwise the absence is a missing value, logged under
`error_mode`:

```yaml
- name: queue_depth
  items: '.queues[] | select(.state == "active")'
  expression: .depth
  labels:
    - name: queue
      expression: .name
- name: queue_depth_total
  expression: 'if $status == 200 then .total else empty end'
  required: false
```

**XPath.** A predicate selects the nodes: `//queue[@state='active']/depth`,
with labels read relative to each node, such as `../@name`.

**CSS.** `items` takes any selector, including `:has()`, so the rows kept
are the ones that contain what the condition looks for:

```yaml
- name: queue_depth
  items: 'tr:has(td.state.active)'
  expression: td.depth
  labels:
    - name: queue
      expression: td.name
```

**Regex.** The pattern is the condition: only text it matches becomes a
series. `(?m)^(\d+) (\w+) up$` reads the lines of services that are up, with
the first group as the value and the second as the `service` label
(`expression: "2"`). Where the label comes first in the line, name the
value's group: `(?m)^(?P<service>\w+) up (?P<value>\d+)$`, with
`expression: service`. `$` matches before a line feed alone, so end the
pattern with `\r?$` where lines may end in CRLF.

**CSV.** A rule reads every row. To keep only some rows, filter them in a
[pre-script](PYTHON.md), which leaves the rows it keeps in `data`:

```yaml
transform:
  type: csv
  pre_script: |
    data = [row for row in data if row["state"] == "active"]
```

When the filter can remove every row, give the rules `required: false`, as
for a jq condition. A response without a row is a missing value for every
required rule.

**Python.** The script calls `metric(...)` for what it wants exported, under
any condition.

**Labels.** A label whose expression gives no value, or `null`, is left off
the series (`if .shared then .owner else null end` in jq). So is a label
whose [`value_map`](#mapping-text-to-values-and-scaling-them) maps its value
to `""`. A `required` label turns its absence into a failure of the rule
instead.

**Series that come and go.** A conditional series exists only while its
condition holds. When the condition stops holding, Prometheus marks the
series stale: `rate()` and `increase()` have gaps across it, an alert on its
value stops firing instead of resolving, and `absent()` is the only way to
see that it is gone. When the absence itself means something, such as a
queue that is not active, prefer one series that always exists, with `1`
and `0`:

```yaml
- name: queue_active
  items: .queues[]
  expression: 'if .state == "active" then 1 else 0 end'
  labels:
    - name: queue
      expression: .name
```

`value_map` does the same for text in every transform: `{active: 1, "*": 0}`.
Keep conditions for series whose absence means nothing, such as the depth of
a queue that does not exist yet. A test checks the examples in this section,
so they stay correct.

## When a metric cannot be extracted

Each metric sets what happens when its value cannot be produced, for example
when the expression matches nothing, the value is not a number, or a label
expression fails:

| `error_mode` | The failing metric | The rest of the probe | Logged |
| --- | --- | --- | --- |
| `ignore` | dropped | served — every metric that could be extracted, or an empty response if none could | no |
| `log` (default) | dropped | served, as with `ignore` | yes |
| `fail` | — | **not served**: the probe fails with a JSON error | yes |

```yaml
metrics:
  - name: service_up
    expression: .up
    error_mode: fail      # without this, the scrape means nothing
  - name: service_queue_depth
    expression: .queue.depth
    error_mode: log       # nice to have; carry on without it
```

**`ignore` and `log`** keep the scrape going, so a response carries whatever
could be extracted. That suits a metric that is useful but not essential:
one missing value does not cost you the others. When nothing at all can be
extracted, the probe still succeeds, with an empty body.

How `log` logs:

- It writes one warning per failing rule, however many series failed. A rule
  over a thousand-row table that misses its value on every row logs its
  first error with `"failures":1000`, not a thousand lines.
- A rule that fails the same way on every scrape of a target is logged once
  and then only as a [repeat](LOGGING.md#repeated-failures), and its
  recovery is logged when it works again. "The same way" ignores the
  position in the response: the row, node or item that its first error
  names, and a size that the error measured, may differ on every scrape.
- Several rules with one metric name, such as one for each column or path
  its series come from, are each logged, remembered and recovered
  separately. Their lines identify the rule by its `expression` and its
  `items`, beside the `metric` ([Logging](LOGGING.md)).
- Rules that are alike in name, expression and items, and that only their
  labels distinguish, are one rule to the log, which logs if either of them
  has `log`. (Rules alike in labels too are
  [the same rule](CONFIGURATION.md#two-rules-that-are-the-same-rule), which does not load.)

In both modes, the series that a rule had to drop are counted in
`http_exporter_rule_failures_total{collector, metric}`, by the rule's metric
name and so for the rules of one name together. A rule that keeps failing
can therefore be graphed and alerted on.

**`fail`** is for a metric without which the scrape is meaningless. A single
failing rule with `fail` fails the whole probe, even when every other metric
was extracted correctly, because the purpose of the mode is that a response
is either complete or an error, never silently partial. The probe answers
`502 Bad Gateway` with a JSON body that says which collector, which rule and
why:

```json
{"status":"error","stage":"metric","collector":"exchange_rates","metric":"exchange_rate","target":"https://api.frankfurter.dev/v1/latest","error":"metric \"exchange_rate\" value is missing"}
```

Prometheus only looks at the status, which marks the scrape as down (`up`
becomes 0). The body is for whoever runs the probe by hand, and credentials
in the target URL are redacted from it. A failed probe is never cached, so
the next scrape goes back to the target.

Modes are set per metric, so a collector can mix them. A `fail` rule that
succeeds does not fail the probe because a `log` rule beside it failed.

`fail` takes precedence over the collector's
`error_handling.on_transform_error`. That policy governs the transform as a
whole, such as a pre-script that raises or a response the transform cannot
read. `error_mode: fail` is a statement about one metric, so a lenient
`on_transform_error: ignore` does not turn it back into a partial success.

An optional metric (`required: false`, or a collector with
`error_handling.allow_missing_keys: true`) is not failing when its value is
absent. No mode applies to it, including `fail`: it is simply left out.

**What "absent" means.** A value is absent in the same way in every
transform:

- nothing matched: a jq expression or `items` that gave nothing, a regex
  that matched no text, a selector that matched no node, a `prometheus` rule
  that matched no metric of the response, or a `csv` rule over a response
  without a row;
- a null;
- text that is empty or only whitespace: an empty CSV cell, an empty JSON
  string, an empty XML element or HTML cell, or a regex group that captured
  nothing.

Text that is present but is not a number, such as `"up"`, is not absent. It
is a failure to read the value, which `required: false` does not excuse.

Where a rule or a label is not required, an absent value is left out
silently. That hides a column, a field or a cell that the response never
had, as well as one that is merely empty this time.

- A required `csv` rule distinguishes the two: `CSV column "x" is not in the
  response` and `CSV column "x" is empty in row 3`.
- A `csv` label that names a column the response does not have fails its
  rule, required or not, instead of being left off every series
  ([Reading CSV: what to expect](DECODERS.md#reading-csv-what-to-expect) lists what
  removes a column).
- A rule that is not required still reports nothing about a value's column
  that has disappeared.

While you write a collector, leave its rules required, so that a missing
column is reported, and read the header the target sends in a
[debug probe](DEBUGGING.md#debug-probes).

**Errors of `css` and `xpath` rules.** The error names the rule's metric
first. Where the failure belongs to one of the things the rule selected, it
also says which: an item of a `css` rule's `items`, or a node of those an
`xpath` rule selected, each counted from 0 in page order. For example:

- `metric "host_load" value is missing for node 3: HTML XPath
  "//td[@class='load']" selected a node without a value` is the fourth cell
  (over XML the expression is named `XPath`);
- `metric "host_load" node 3: value "n/a" is not a number` is its text;
- `metric "host_load" label "host" is missing for node 3` is a required
  label.

A `css` rule says `item 3` in the same places. The message reads the same in
the log, in a debug probe and in the answer of a failed probe.

A probe that runs out of time inside a rule is not that rule's failure, and
no mode applies to it. The probe fails as a whole (see
[Probe deadlines](RUNNING.md#probe-deadlines)).

### When the XPath engine fails on an expression

The XPath engine accepts some expressions at startup that it later cannot
evaluate, once a response contains what they fail on. Examples:

- `//a[matches(@x, @y)]`, as soon as an `a` has an `x`, because the second
  argument must be a string, `string(@y)`;
- `sum(string(//v))` over text that is not a number;
- `ends-with(//v, 1)` and `replace(//v, '(', '')`.

That is a failure of the rule whose expression or label it is, handled by
its `error_mode` like any other:

- The rule gives no series for that response, including those of the nodes
  before the one the engine failed at. The other rules give theirs.
- The failure is counted and logged as one failure of the rule, the
  engine's, whatever nodes of the rule failed before the engine did. Their
  failures are not counted in addition, in
  `http_exporter_rule_failures_total` or as missing values, and it is the
  engine's failure that is logged.

The error names the metric, the expression (for a label's expression, with
the label's name) and what the engine reported:

```text
metric "marked" XPath "//a[matches(@x, @y)]" cannot be evaluated: the XPath engine failed on it: matches() function second argument type must be string
metric "job_up" label "kind": XPath "ends-with(../@kind, 1)" cannot be evaluated: the XPath engine failed on it: ends-with() function argument type must be string
```

The text after `failed on it:` is the engine's own. Where it starts with
`runtime error:`, the fault is in the engine or in the exporter, not in an
argument. Write the expression another way.

The text after `runtime error:` may change with the response: `slice bounds
out of range [3:2]` has the length of a text in it, which is another over
another text. The log therefore treats such a failure as the same one
whatever follows, and suppresses its repeats.

With `--log.level=debug`, the stack of a runtime error is logged in a line
`the XPath engine failed with a runtime error`, with the collector and the
metric, under every `error_mode`, including `ignore`. A debug probe's
report, which shows the lines of every level, includes it too. The stack
appears in no error text and in no line of another level.
