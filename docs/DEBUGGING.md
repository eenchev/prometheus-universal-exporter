# Debugging collectors

How to see what a collector makes of a target before Prometheus does: the
metric lint's advice, the Collectors page and its debug probes, and
`--dry-run`, which checks the configuration without starting.

## Contents

- [Metric lint](#metric-lint)
  - [counter-total](#counter-total)
  - [unit-suffix](#unit-suffix)
  - [timestamp-value](#timestamp-value)
  - [reserved-suffix](#reserved-suffix)
  - [name-style](#name-style)
  - [missing-help](#missing-help)
  - [target-label](#target-label)
  - [unbounded-label](#unbounded-label)
  - [name-clash](#name-clash)
  - [Silencing a rule](#silencing-a-rule)
- [Debugging collectors](#debugging-collectors)
  - [Debugging on the Collectors page](#debugging-on-the-collectors-page)
  - [Dangerous debug mode](#dangerous-debug-mode)
  - [Debug probes](#debug-probes)
- [Dry run](#dry-run)

## Metric lint

The metric lint is advice about the series that a collector produces: names
that break Prometheus's
[naming conventions](https://prometheus.io/docs/practices/naming/), metrics
without a help text, labels that Prometheus sets itself or whose values look
unbounded, times in the wrong unit, and one name that two collectors produce
in different ways. The [dry run](#dry-run) lists what the configuration alone
shows. The [debug report](#debug-probes) and the
[Collectors page](#debugging-on-the-collectors-page) add what the series of a run show.

The lint is only advice. The dry run still passes (exit status `0`), and a
probe, a static target's scrape and a debug run answer the same with or
without it. Nothing else reports it: not startup, not a reload, not a probe.

Each finding names its collector, its rule by a stable id, and the metric by
the name it is exported under, with the collector's `metrics_prefix`:

```text
[counter-total] metric "jobs_done": a counter whose name does not end in _total is written as jobs_done in the Prometheus text format and as jobs_done_total in OpenMetrics, so its name depends on the format a scraper asks for; name it jobs_done_total
[unit-suffix] metric "poll_latency_ms": the unit ms is not a base unit; Prometheus names use base units, such as seconds, bytes and ratios from 0 to 1: convert the value with scale: 0.001 and name it poll_latency_seconds
```

| Rule | Where | Says |
| --- | --- | --- |
| `counter-total` | dry run, debug | A counter whose name does not end in `_total`; a gauge whose name does. |
| `unit-suffix` | dry run, debug | A unit that is not a base unit; a name that reads as a duration, a time or a size without its unit. |
| `timestamp-value` | debug only | A `_timestamp_seconds` metric whose value is in milliseconds or finer. |
| `reserved-suffix` | dry run, debug | A gauge whose name ends in `_bucket`, `_count`, `_sum` or `_created`. |
| `name-style` | dry run, debug | A name with capital letters, a colon, or the metric's type as its last word. |
| `missing-help` | dry run, debug | A metric without a help text. |
| `target-label` | dry run, debug | A label `job` or `instance`, which Prometheus sets itself. |
| `unbounded-label` | debug only | A label whose values in one run look like ids or times, or are more than 100. |
| `name-clash` | dry run, debug | A metric name another collector makes with another type, help or labels. |

The rules read the names that the configuration gives: a rule's `name`, and
the `name` of a [derived entry](METRICS.md#derived-series) that is not `hidden`, each
with the collector's `metrics_prefix`. A derived entry has the `type` it is
written with, or `gauge` without one. In a debug run the rules also read the
names of the series that the run produced. The names that a `python` script
produces, or that a `prometheus` rule without a `name` passes on, are
therefore linted there, although the dry run cannot know them. A finding
that both give is shown once.

### counter-total

The exporter does not add `_total` to a counter's name in the Prometheus
text format. A counter named `jobs_done` is the series `jobs_done` there and
`jobs_done_total` in [OpenMetrics](RUNNING.md#openmetrics), and the scraper chooses
the format.

- A rule of `type: counter` whose name does not end in `_total` is reported,
  with the name to give it. A word that says the same gives way to
  `_total`: `requests_count` and `total_requests` become `requests_total`.
- A rule of `type: gauge` whose name ends in `_total` is reported too: the
  suffix indicates a counter, and `rate()` over a gauge that decreases gives
  meaningless results.
- A rule of `type: untyped` is not reported. Neither is a `prometheus` rule
  without a `type`, which keeps the type of the series.

### unit-suffix

A name is read as its words, which are the parts between underscores, in any
letter case.

- **A unit that is not a base unit.** The name is reported with the name to
  give it and the
  [`scale`](METRICS.md#mapping-text-to-values-and-scaling-them) that converts
  the value:

  | Words | Base unit | `scale` |
  | --- | --- | --- |
  | `s`, `sec`, `secs` | `seconds` | none, only the name |
  | `ms`, `msec`, `msecs`, `millis`, `milliseconds` | `seconds` | `0.001` |
  | `us`, `usec`, `usecs`, `micros`, `microseconds` | `seconds` | `0.000001` |
  | `ns`, `nsec`, `nsecs`, `nanos`, `nanoseconds` | `seconds` | `0.000000001` |
  | `mins`, `minutes`; `hrs`, `hours`; `days`; `weeks` | `seconds` | `60`; `3600`; `86400`; `604800` |
  | `kb`, `kbytes`, `kilobytes`, and so for `mb`, `gb` and (`tb`, `terabytes`) | `bytes` | `1000`, `1000000`, ..., or the power of 1024 |
  | `kib`, `kibibytes`, and so for `mib`, `gib` and `tib` | `bytes` | `1024`, `1048576`, ... |
  | `kbps`, `mbps`, `gbps` | `bytes_per_second` | `125`, `125000`, `125000000` |
  | `percent`, `percentage`, `pct` | `ratio` | `0.01` |
  | `fahrenheit` | `celsius` | none; the value is `(F - 32) / 1.8` |
  | `milliwatts`; `kw`, `kilowatts`; `megawatts` | `watts` | `0.001`; `1000`; `1000000` |
  | `wh`, `kwh`, `mwh`, and `watt`, `kilowatt` or `megawatt` before `hours` | `joules` | `3600`, `3600000`, `3600000000` |
  | `millivolts`; `kilovolts` | `volts` | `0.001`; `1000` |
  | `milliamps`, `milliamperes` | `amperes` | `0.001` |
  | `khz`, `mhz`, `ghz`, `kilohertz`, `megahertz`, `gigahertz` | `hertz` | `1000`, `1000000`, `1000000000` |
  | `millimeters`; `centimeters`; `km`, `kilometers` (or `-metres`) | `meters` | `0.001`; `0.01`; `1000` |
  | `milligrams`; `kg`, `kilograms` | `grams` | `0.001`; `1000` |

  - `kb`, `mb`, `gb` and `tb` mean powers of 1000 in some sources and of
    1024 in others, such as `df -k` and `/proc/meminfo`. The finding gives
    both scales.
  - The advice is for what makes the value. A rule that has a `scale` is told
    to multiply it, a `python` script to convert in the script, a derived
    entry to convert what it is computed from, and a histogram that a
    `prometheus` transform passes on to convert in the target. A derived
    `ratio` named a percentage is only renamed, since it is from 0 to 1.
  - The unit may be before other words. It then moves to the end, except
    before `per`: `latency_ms_p99` becomes `latency_p99_seconds`, and
    `read_mb_per_second` becomes `read_bytes_per_second`. A name's first word
    is not a unit: `ms_teams_users`.
  - `us`, `ns` and `s` are as often something else. They are read as a unit
    only at the end of a name that reads as a duration (below):
    `request_latency_us` is reported, `requests_us` is not.
  - `minutes`, `hours`, `days` and `weeks` after a number or after `last`,
    `past`, `per` or `every` are a window, not a unit:
    `errors_last_24_hours` is not reported.
- **A time read with `time_format`.** The value is a Unix time in seconds, so
  a name without the word `seconds` is reported with the name
  `..._timestamp_seconds`.
- **A duration without a unit.** The words `duration`, `latency`, `elapsed`,
  `uptime`, `downtime` and `rtt` make a name read as a duration, unless its
  last word counts or names a state (`uptime_checks`, `latency_ok`). The
  words `age`, `time`, `runtime`, `lifetime`, `delay` and `jitter` do so only
  at the end, before words that say which value it is (`max`, `avg`, `p99`),
  or before words such as `to` and `since`: `request_time_max` and
  `time_to_first_byte` are reported, `time_zone` and `age_group` are not. A
  name that ends in `time` may also be a point in time, and is given both
  names, unless it is a counter's. `timeout`, `timeouts` and `times` count
  more often than they measure.
- **A point in time without a unit.** A name with `timestamp`, or one that
  ends as `created_at` and `expires_at` do, is given the name of a Unix time
  in seconds.
- **A size without a unit.** `memory` and `heap` at the end of a name or
  before words such as `used`, `free` and `limit`, and `disk`, `filesystem`,
  `swap` and `storage` before `used`, `usage`, `free`, `available`,
  `capacity` or `size`, read as a size. The finding gives the name in bytes
  and that of a ratio. `memory_errors` is not reported, and neither is
  `queue_size`, which counts items.

A name that says another unit, such as `memory_temperature_celsius`, is
missing none. The guesses are cautious on purpose: advice that is often wrong
is advice that nobody reads.

### timestamp-value

A metric named `..._timestamp_seconds` is a Unix time in seconds. In a debug
run, a gauge or an untyped metric of such a name whose value is 100000000000
(1e11) or more is reported: as seconds that is the year 5138, and it is
nearly always a time in milliseconds, which Java and JavaScript give, or
finer. The finding gives the factor that converts it.

### reserved-suffix

`_bucket`, `_count`, `_sum` and `_created` are what the text formats add to
the name of a histogram, a summary or a counter. A gauge named
`request_duration_seconds_count` therefore reads as a part of the metric
`request_duration_seconds`, and collides with one of that name. The finding
gives the name without the suffix. A counter is given its name by
[counter-total](#counter-total) instead.

### name-style

Prometheus names are in snake_case. A name is reported when it has a capital
letter, when it has a colon, which is kept for the series of recording rules,
and when its last word is the metric's own type, as in `queue_gauge`. The
names that a `prometheus` transform exports are not reported, because the
target chose their style, as in node_exporter's `node_memory_MemFree_bytes`.

### missing-help

A metric's help text is what Prometheus and Grafana show to someone who finds
it. A rule or a derived entry without a `description` is reported, and so is
a series of a `python` script without a `help`. The help of a `prometheus`
transform's series is the target's, so it is not.

### target-label

Prometheus gives every series it scrapes the labels `job` and `instance`. A
label of that name in the exporter's answer is stored as `exported_job` or
`exported_instance`, or, where the scrape sets `honor_labels: true`, replaces
Prometheus's own. The label is reported under the name that
`transform.rename_labels` leaves it. Where the scrape is meant to honor it,
silence the rule.

### unbounded-label

Each value of a label is a separate series, which Prometheus keeps for as
long as it keeps the metric. A label whose values keep changing (a request
id, a user, a time) therefore grows the number of series without bound. In a
debug run, each label of each metric is reported once when, among the run's
series:

- it has more than 100 distinct values, or else
- one of its values is a UUID (`5f0c6c2e-8a5b-4c1e-9d3f-2b7a1e0c9d48`), a
  hexadecimal string of 16 or more digits with or without `0x` or `sha256:`
  (a hash or an id), a text with a UUID in it (`/orders/5f0c...`), an e-mail
  address, a number of 10 or more digits (an id or a Unix time), or a date, an
  RFC 3339 time or an HTTP date (`2026-10-24`, `2026-10-24T09:14:05Z`,
  `2026-10-24 09:14:05.123+03:00`, `Sat, 24 Oct 2026 09:14:05 GMT`).

The finding quotes the first 64 bytes of the value.

- An address with its port, such as `10.0.0.7:9100`, is not reported: a
  target's address is the most common bounded label.
- The shape of a value is not held against a metric that has one series in
  the run, such as
  `build_info{revision="9fceb02d0ae598e95dc970b74767f19372d61af8"}`. One
  series cannot grow its metric's series within a scrape, and the one value
  of an info metric changes only when what it describes changes. Two series
  with such values are reported like any others.
- Nor is the shape of an id that all of the metric's series share, such as
  the serial number of the device they are read from. A date or a time they
  share is reported, since it is most often that of the answer and new on
  every scrape.
- The dry run sees no values, so it gives none of this advice.

### name-clash

Prometheus keeps one type and one help text for a metric name, and a query
over the series of two collectors that produce the same name mixes them. A
name that a collector's rules produce is therefore reported when a rule of
another collector produces it with:

- another type,
- another help text, where both rules have a `description`, or
- other label names. These are the rules' labels and `transform.labels`,
  after `transform.remove_labels` and `transform.rename_labels`. For a
  derived `sum` with `by` labels, they are its `by` labels and
  `transform.labels`, after the same two settings.

The clash is reported for each of the two collectors, and each report names
the other collector. Collectors that produce the name in one and the same way
share a finding, which names the first three and counts the rest. What one side cannot know is not compared:

- the names that a `python` script produces, or that a `prometheus` rule
  without a `name` passes on;
- the type that a `prometheus` rule without a `type` keeps;
- the labels of a `prometheus` transform's series, which are the target's;
- the labels of a rule with [`labels_from`](METRICS.md#labels-from-an-object),
  which are the item's;
- the labels of the series of a derived entry that uses a series operation,
  which are those of its operands' series.

The dry run compares every collector of the configuration. A debug run
compares the collector it runs with the others in force. A collector written
on the Collectors page is compared with every configured collector of another
name.

### Silencing a rule

A collector's `lint.ignore` lists, by id, the rules whose advice is not
given for it:

```yaml
collectors:
  - name: legacy
    lint:
      ignore: [unit-suffix, name-clash]
```

An id that belongs to no rule fails the configuration, like any wrong value,
so a misspelt id cannot silently silence nothing. `name-clash` is silenced
only for the collector that lists it: the other collector of the pair still
reports the clash and names it. The debug report says which rules a
collector silences.

## Debugging collectors

When a collector does not produce what it should, run it and read what
happened step by step: the requests, the response, each stage, what was
logged, and the series that a probe would have answered. One key of the
configuration, `web.ui.debug`, sets how much is available:

```yaml
web:
  ui:
    debug: full
    debug_until: 2027-01-02T18:00:00Z   # optional, a time to come: debugging ends then by itself
```

| `web.ui.debug` | What is served |
|---------------|----------------|
| `off`, the default | None of it: the [Collectors page](AUTHENTICATION.md#probing-from-the-browser), `/collectors`, only probes, and `debug=true` on `/probe` and `debug=<name>` on `/static-targets` are answered `403`. |
| `edit` | The [debug tools of the Collectors page](#debugging-on-the-collectors-page): a collector — the playground, written there, or one of the configuration by name — is run on a **pasted** response. Such a run fetches nothing, so it never shows more of a target than *Probe* does. `debug=true` and `debug=<name>` are still answered `403`. |
| `full` | Everything `edit` serves, and what shows a target's answer: on the page, a *Debug* button beside *Probe* that fetches a target through a configured collector or scraping a static target; [`/probe?...&debug=true`](#debug-probes); and [`/static-targets?debug=<name>`](STATIC-TARGETS.md#debugging-a-static-target). The [status page](ENDPOINTS.md#status-page) shows each error whole, with the values of the answer it quotes and what it holds for the operator alone, such as an [`sshexec`](SSHEXEC.md) command's stderr, which below `full` it leaves out as a probe's caller is answered ([What a failed probe's caller is told](FAILURES.md#what-a-failed-probes-caller-is-told)). |

A reload applies it, without touching anything else
([Switching the pages on and off](ENDPOINTS.md#switching-the-pages-on-and-off)).
Any other value is an error of the configuration. Every run is made by the same engine and reported in the same
terms, whichever way it was requested: as plain text by the two URLs, and as
JSON by the page, which shows the text report too. Each run is counted in
`http_exporter_debug_runs_total{kind, result}`
([Self-metrics](SELF-METRICS.md#debug-runs)), and in no collector's
self-metrics.

- Use `edit` where the people who can open the exporter's pages may write
  and try collectors but should not see what the targets answer: a debug
  run is only of what they paste.
- Turn `full` on while a collector is being fixed against its real target,
  and off again afterwards. A report shows what the target sent, and a
  secret under a header name that does not look like one, or in the body, is
  shown as the target sent it.

[Debugging](AUTHENTICATION.md#debugging-collectors) describes what each
level lets a visitor of the exporter's pages do.

A fourth level, `dangerous`, is `full` without the restrictions that protect
the server from the playground: see [Dangerous debug mode](#dangerous-debug-mode).

### Debugging on the Collectors page

With `web.ui.debug` at `edit` or `full`, `/collectors` also debugs a
collector. The list of the collectors then begins with the *Playground*,
and a collector chosen has its YAML beside its form. A debug run shows the
series that a probe would answer, a timeline of its requests and stages, the
advice of the [metric lint](#metric-lint), what was logged,
the requests sent, the response read and, folded away, the whole
[report](#debug-probes). What a [discovery rule](DISCOVERY-RULES.md) makes
of an endpoint is explained on the
[status page](STATIC-TARGETS.md#status-page) instead.

The buttons follow what is chosen:

| Input | Buttons |
| --- | --- |
| *Probe a target* through a configured collector | *Probe*, at every level, asks `/probe` as Prometheus does and shows its answer. *Debug*, at `full`, makes the same probe as `/probe?debug=true` would and shows the whole trip. |
| *Probe a target* with the playground, at `full` | *Debug* alone, as `/probe` runs only the configured collectors. |
| *Paste a response* or *Scrape a static target* | *Run* |

Nothing runs until one of them is pressed: not after an edit, and never when
the page opens. The page's address says what to open:

- `/collectors?collector=<name>` opens a collector, and
  `&target=<target>` fills its target in.
- `/collectors?playground=1` opens the playground.
- `/collectors?static_target=<name>`, at `full`, opens the collector of a
  static target with that target chosen.

The collector run is one of two:

- **The playground** is a collector written on the page: the YAML of one
  collector as it is written under `collectors:`, that is, a mapping that
  starts with `name`, without the dash.
  - It is read like a configuration's collectors: the same keys and the same
    checks. A mistake is reported in the words a load would use, with line
    numbers counted from the collector's first line.
  - `${NAME}` references are left as written, whatever `--config.expand-env`
    says.
  - It is never put in force, and its own request block never makes a
    request. It may be of any request type the build has. Its `request.type`
    only determines how its answer is read: its decoder, a `sql` collector's
    rows, or the JSON document that a `tlscert` handshake is turned into.
    The keys that a request needs in order to be made, such as an `sshfile`
    collector's `known_hosts_file` or a `grpc` collector's `proto_files`,
    are not required.
  - It takes no [defaults](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file).
    `defaults` is a key of a file and is refused here, as `collectors` is. A
    configured collector runs with the keys it took from its file's
    defaults.
- **Configured** is a collector of the configuration in force, chosen by
  name. It runs as configured, including its Python: the script is the
  operator's and reads whatever a target sends on every probe, which is what
  a pasted body stands for.

The editor shows the collector that runs. With *Playground* chosen in the
list, it holds the playground. That is the
example, an `http` collector, every time the page opens, and then whatever
was written, for as long as the page is open. Nothing of it is kept in the
browser. A configured collector chosen in the list is shown instead. It is read-only, because it runs as
configured:

- **As its file writes it.** Its keys are in the order of the file. Its
  `${NAME}` references are shown as written, not expanded. The keys that an
  anchor or a merge key (`<<`) gives it are written out, as the loader reads
  them. The file's comments are left out. A folded block scalar, such as a
  `statement: >-` of several lines, is shown on the lines the file uses, not
  folded into one, like a literal one (`|`). The keys it takes from its
  file's [defaults](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file) are added where
  it would write them, each marked `# from the file's defaults`.
- **Without its credentials**, at `edit` as at `full`:
  - A value whose key looks like a credential's is shown as `<redacted>`:
    `bearer_token`, the `password` of `basic_auth`, or a header, query
    parameter or login field with such a name, by the same rule that
    withholds a header in a debug report.
  - Every path that a `*_file` key names is shown as `<redacted>` too; no
    page shows these paths.
  - A URL's userinfo and the values of its query parameters named like
    credentials are withheld.
  - Any other text of the request (a header's or a query parameter's value,
    an `http` body, a `grpc` message, a `tcp` send, a `redis` command's
    argument, a `sql` statement) is shown as `<redacted>` as a whole when
    something in it looks like a credential. The rule is the one that masks
    an error's text: `"password": "…"`, `token=…`, `Bearer …`, a URL's
    userinfo, `<password>…</password>`, or JSON written as a string in JSON
    (`\"password\":\"…\"`).
  - The same applies when the text logs in to a text protocol: `AUTH …`,
    `PASS …` or `APOP …` at the start of a line or after a `;`, IMAP's
    `a1 LOGIN user …`, Redis's `HELLO 3 AUTH user …`, or `AUTH` framed as
    RESP (`*2\r\n$4\r\nAUTH\r\n$7\r\n…`). A word that only begins like one,
    such as `author`, does not count. A folded block among these texts is
    then shown on one line.
  - A Python script is shown as written, except for what looks like a
    credential in it, which is masked like an error's text. Keep a script's
    credentials in a file that it reads.

*Edit a copy* makes the playground a copy of that YAML. The copy then runs
instead, under the rules for the playground.

- **What the copy leaves out.** The copy omits what the playground would
  refuse: every key of the request that ends in `_file` or `_files`
  (`tls.ca_file`, `password_file`, `bearer_token_file`, `known_hosts_file`,
  …) and a `login`. Each line is replaced by a comment that says what was
  dropped and why, such as
  `# tls.ca_file dropped: the playground reads no file of the server's (web.ui.debug: dangerous lets it)`.
  A block left empty, such as a `tls:` that held only `ca_file`, is dropped
  with it, so that the copy loads. A block written in flow style,
  `tls: {ca_file: /etc/ca.pem, server_name: api.example}`, is written out
  with one key per line so that the comment has its own line. A note above
  the editor lists what was left out.
- **Value maps.** The `value_map_file` of a metric rule or a label is left
  out in the same way. Write the entries it needs in `value_map`; without
  them the values are as the expression gives them.
- **Fetching.** A target probed, or a static target scraped, through the
  collector it was copied from is still fetched with the omitted keys.
- **Dangerous debug mode.** In
  [dangerous debug mode](#dangerous-debug-mode) a `login` is kept. The
  paths, which the page withholds, are still dropped, and each comment says
  to write the path in its place.
- **Python** is left in. The note says that a run of the copy is refused
  until the script is removed, as for any playground, except in dangerous
  debug mode.
- **`protobuf` descriptors.** The files of a
  [`protobuf` decoder](DECODERS.md#protobuf-responses) (`decoder.protobuf`) are also
  files of the server. A playground that names them is refused in the same
  way, and the note above the editor says so, so run a collector with that
  decoder by its name.
- **Redacted values.** Any other value shown as `<redacted>` must be left
  out or written again.
- **Request types.** A copy of a collector of any request type runs. A
  `tlscert` collector's copy reads a pasted handshake, or what `tls_cert`
  answers when a target is probed or a static target scraped through it.
- The page remembers which collector the playground was copied from, through
  edits, while it is open, and fetches a target through it.
- A collector opened again, or run, after a reload of the configuration
  shows its new YAML, which *Edit a copy* then copies.
- *Edit a copy* waits for the collector's YAML: it is disabled while the
  page reads it, and stays disabled when it could not be read. *Back to the
  example*, shown while the playground is a copy, restores the example.

**Line numbers and errors.** The editor numbers its lines in a gutter beside
the text, for a configured collector's YAML and for the playground. A line
longer than the editor is wide wraps, and its number stays beside its first
row however the text is scrolled. When a run of
the playground is refused with a mistake on a line (`line 7: unknown key
"bogus" in a metric rule`), each line that the error names is marked in the
gutter and with a band behind it. `line 7` in the error is a link that
selects that line in the editor. The marks disappear with the next edit.
The line of a `sql` collector's statement that the
[database refused](SQL.md#errors-and-self-metrics) is marked in the same way,
in a configured collector's YAML too: the editor scrolls to it, and the failed
stage links to it. A statement in a file or in quotes is not marked, nor is
one in a folded block (`>`) that has a blank line or a more indented one.

**Keys.** In the playground, Tab indents by two spaces, or indents the
selected lines, and Shift+Tab outdents them. To leave the editor with the
keyboard, press Esc, then Tab. Ctrl+Enter, or ⌘+Enter on a Mac, runs from
anywhere on the page, like *Run*, or probes, like *Probe*.

**Colours.** The YAML is coloured as it is typed: keys, strings, numbers,
booleans and `null`, comments, a list's dashes, punctuation, a block
scalar's indicator (`|`, `>-`) and its lines, anchors and aliases (`&a`,
`*a`), tags (`!!str`), and the exporter's own `{{param_<name>}}`
placeholders and `${NAME}` references. A `sql` collector's statement is
coloured as SQL: its keywords, strings, numbers, comments and the
placeholders of its `args`. Each has its own colour in either
theme. A value that the page withholds, `<redacted>`, is shown muted. The
colouring is a layer behind the text, which remains the browser's own, so
undo, Tab, input methods and paste work as in any text box.

**Folding.** A block (a key with lines indented under it, a list item that
continues below, or a block scalar) folds with the ▾ button beside its line
number.

- The first line of a folded block ends with the number of lines it hides,
  `… 12 lines`. A click on that unfolds it.
- The other lines keep their numbers, so the gutter skips the hidden ones. A
  line that an error names and that is folded away is marked on the line of
  its fold.
- Tab reaches one of the buttons (the one last used, or else the first). The
  arrow keys, Home and End move to the others. Enter or Space folds or
  unfolds.
- *Expand all* and *Collapse all* above the editor unfold or fold every
  block.
- A configured collector's YAML folds in place. The playground cannot be
  edited while one of its blocks is folded,
  because a text box cannot hide its own lines. Folding it therefore shows
  it read-only, like a configured collector's. A click on its text, Enter,
  or *Expand all* unfolds it and puts the caret where it was clicked.
- *Run*, *Copy as*, *Edit a copy* and the lines that an error names always
  use the whole YAML, folded or not.

**Pick values.** In the playground, *Pick values* beside *Body* shows a
pasted body with its values as buttons. Press a value, and a form below has
the metric that would read it. *Add metric* writes the rule after the
collector's others, and the lines it wrote are marked in the editor. *Undo*
takes it out again. A body pasted whole opens in *Pick values* by itself;
*Text* shows it as it was pasted. On a phone the response comes first and
the YAML below it.

| Body | Shown as | The rule reads the value with |
| --- | --- | --- |
| JSON, YAML, NDJSON, logfmt, INI, TOML, server-sent events | a tree | a jq path |
| CSV | a table | its column; other columns become labels |
| The rows of a `sql` collector's query, pasted as the JSON a run shows: a list, or an object of each of several statements' lists | a table for a `csv` transform, which reads a list alone, a tree for `jq` | its column, or a jq path |
| XML | its elements | an XPath expression |
| HTML | its elements | an XPath expression, or a CSS selector |
| Any other text | its lines | a regular expression |

While the collector has no rules, *Format* follows what is pasted, and
writes `decoder.type`, `transform.type` and, for a CSV that needs it,
`decoder.csv` into the YAML. Choose another format there if the guess is
wrong. With the example's answer there, choosing a format shows the example
in it. Once there are rules, the body is read as the collector reads it.
Prometheus text needs no rules: *Run* gives all its metrics.

To pick from what a target answers, probe it through a configured collector
with *Debug*, and press *Pick values* beside *Response* in the output. The
playground becomes a copy of that collector, and the answer its pasted body.

- **Every item or one.** For a value in a list, in an element that repeats or
  in a line like others, the metric has a series for each item, or for the
  one picked alone. An object whose entries are alike, such as `{"web": {"cpu": 0.5}, "db": {"cpu": 0.7}}`, offers a series for
  every key too. That comes first where the keys are codes or ids, as in
  `{"by_code": {"200": 9, "404": 3}}`: the metric has the label `code`. A CSV
  rule always has a series for every row.
- **Labels.** The form offers the fields that name an item, those of the
  lists around it and those of the whole answer. It chooses, for each list,
  the first that tells its items apart, or more of them where no single one
  does. While two series would have the same
  labels, *Add metric* is disabled.
- **What a value becomes.** A number, a number written as text, `true` and
  `false` are the value. A date (`2026-10-03`) or an RFC 3339 time is read
  with [`time_format`](METRICS.md#reading-a-date-or-a-time-as-the-value). Any
  other text goes in a label of a series whose value is `1`
  ([Turning a status into metrics](METRICS.md#turning-a-status-into-metrics)).
- **Missing values.** When some items of the answer lack the value, the rule
  has `required: false`.
- *Gives* shows the series the answer would give, in the metrics format, with
  `{}` after the name of a series without labels. The page works them out
  itself, and *Run* gives them as the exporter makes them.
- **Values already added.** A ✓ marks the values that the collector's rules
  read. A metric that is there already cannot be added again.
- **Several at once.** Press more values to pick them beside the first, and
  press one again to leave it out. A list below the body then has the metric
  of each: press a name there to change that metric's name, type, labels or
  items in its form. One button adds them all, and *Undo* takes them all
  out again. *Clear all* picks none.
- **Finish the collector.** Once a metric is added, write the collector's name
  and, for `http`, its path on the target there. They go into the YAML. A URL
  pasted as the path leaves its path. *Copy as a collectors file* copies the
  YAML as a whole [collector file](CONFIGURATION-FILES.md), ready to save and
  name under `collector_files`.
- The first metric picked from an answer of your own takes the place of the
  example's, if the example was not edited.

A collector with a `python` transform, one whose decoder is `protobuf` or
`binary`, one with
[`request.then`](REQUESTS-PAGINATION.md#chained-requests) and one whose
`metrics` are written on one line, are edited by hand. A response longer than
the debug report shows cannot be picked from; paste it instead.

The collector reads one of three responses:

- **A pasted response**: a body of up to 1 MiB, its `Content-Type`, a status
  (200 unless given) and other headers. No request is made.
  - The body starts as the example's answer with the example playground, and
    empty with a configured collector or a copy of one. A body that has been
    edited is kept whichever collector is chosen.
  - The status must be one that the collector's `request.accept_status`
    accepts, and the body is held to the collector's response limit, as a
    fetched response would be.
  - The page asks for a status and headers only for an `http` or `graphite`
    collector, whose answers are HTTP responses, and for a `Content-Type`
    only where it can choose the decoder. The body's placeholder says what
    to paste: what the target answers, a file's content or, for the types
    that build their own answer, the JSON document that a run's *Response*
    shows.
  - For the playground, these fields follow the `request.type` written in
    the editor as it is typed, in block style (`request:` with `type: sql`
    under it) or in flow style (`request: {type: sql}`). With no type
    written, or a type the build does not have, the page asks as for `http`,
    and the run says what is wrong. Text typed in a field that the type
    hides is kept for when the field is shown again, and is not sent.
  - A response pasted for a `localfile` collector that reads a directory is
    read as one file.
  - A `sql` collector's response is its rows, pasted as JSON in the form
    that a run's *Response* shows: a list of objects with each row's columns
    by name, `[{"state": "open", "jobs": 3}]`. A whole number is read as an
    integer, `true` and `false` as 1 and 0, and `null` leaves the column out
    of its row, as `NULL` does. Of a collector of several
    [`statements`](SQL.md#several-statements), it is an object of each one's
    list by its name, `{"jobs": [{"state": "open", "n": 3}], "oldest": []}`,
    with every statement in it. Anything else is refused with `400`.

  The other headers are rows of a name and a value, starting with one empty
  row. *+ Add header* adds a row and *×* removes one. A blank row is not
  sent. A name may be repeated, in any letter case, as a response may repeat
  a header: the run has each value, in the order of the rows. A row with a
  value and no name, or with a name that is not an HTTP token (letters,
  digits and ``!#$%&'*+.^_`|~-``), is marked on the row with the reason,
  `Header name "Bad Name" is not one HTTP allows.`, and the run is not sent.
  The server checks again what it receives. The rows are kept when another
  collector is chosen.
- **A target** (*Probe a target* on the page), at `full` only. It is fetched
  exactly as `/probe?debug=true` fetches it, through a configured collector:
  the one chosen, or the one the playground was copied from. The fetch uses
  that collector's request block,
  [`allowed_targets` and `denied_targets`](REQUESTS-CONNECTIONS.md#restricting-targets),
  credentials, `accept_status` and
  [`max_concurrent_probes`](RUNNING.md#limiting-concurrent-probes), and the probe
  parameters entered on the page.
  - The playground decodes and transforms what the collector it was copied
    from fetched; see below for what the page asks for.
  - A playground that was not copied from a configured collector, such as
    the example, has nothing to fetch through, so *Probe a target* is not
    offered with it.
  - A collector that runs on what another collector fetched can read only
    what a collector of its own request type fetches, because it reads that
    type's answer. A copy whose type was changed is refused (`400`).
- **A static target's scrape**, at `full` only. It is made once, as the
  schedule makes it: with the target's own settings and credentials, its
  interval as the budget and its labels on the series, as
  [`/static-targets?debug=<name>`](STATIC-TARGETS.md#debugging-a-static-target)
  makes it, through the target's own collector. Nothing is published.
  - The target is chosen from a list of the static targets scraped through
    the collector that a target is fetched through: the configured one
    chosen, or the one the playground was copied from. Each is shown as its
    name and its target, `sofia — https://api.open-meteo.com`, with any
    credential in the address withheld as the
    [status page](ENDPOINTS.md#status-page) withholds it.
  - The list is read again whenever that collector changes, so it follows a
    reload of the static target file.
  - With no static target of that collector, or none at all, *Scrape a
    static target* is offered disabled, with a note that says so. The
    example playground, copied from no collector, scrapes none, as it
    fetches none.
  - In [allocator mode](ALLOCATOR.md) an exporter holds only its own share
    of the static targets, so it lists only those. Directly below the
    choice of input a table, *Static targets on other exporters*, has the
    collector's other static targets, each with the exporter that scrapes
    it, whose name links its own page with that target chosen. It shows while *Scrape a static
    target* is chosen, and for a collector with no target in this exporter's
    share, of which the page says *None on this exporter* above the table.
  - The Target Allocator is asked for them (`/v1/owners`) when the page
    opens, whenever the collector changes, and every 30 seconds while the
    page is in view, so targets that move between exporters change place in
    both lists. The rest of the page does not wait for it: while it is
    asked, the table's place says so, and when it does not answer within 2
    seconds, that it did not, with *Try again*. A table already shown stays
    as it is.
  - A playground says whose static targets it lists: *Static targets of
    tls_cert, the collector this playground was copied from.*
  - For a collector with
    [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), a switch,
    *(Re)use a persistent connection*, off when the page opens. Off, the run
    makes a connection of its own, whose connecting and login the timeline
    then shows, and leaves the one kept between scrapes alone. On, it uses
    the kept one, as the next scrape will, or makes it when there is none
    yet, and leaves it open. The output says which it did.
  - The scrape is read by the collector chosen (the target's own) or by the
    playground (a copy of it that may have been edited).
  - `/collectors?static_target=<name>` opens the page with that target and
    its collector chosen.

What the page asks for follows the request type of the relevant collector.
For a pasted response that is the collector run (for the playground, the
type its editor writes). For a target it is the collector that the target is
probed through. Each type declares its own fields, so a build without a type
shows nothing of it:

| Request type | Target, as the page labels and hints it |
| --- | --- |
| `http` | URL: `https://host:port` |
| `graphite` | Graphite URL: `https://graphite:8080` |
| `grpc` | Server: `host:port, grpc://host:port or grpcs://host:port` |
| `sql` | Database server: `host or host:<the driver's port>`, such as `host:5432`; Account for `snowflake` |
| `dns` | Name to resolve: `example.com`, the server being `request.server` or the system's resolver; Address to resolve for `PTR` |
| `ntp` | NTP server: `host or host:123` |
| `icmp` | Host: `host` |
| `snmp` | Agent: `host or host:161` |
| `tlscert` | Server: `host or host:443`, or the `starttls` protocol's port |
| `sshfile`, `sshexec` | SSH host: `host or host:22` |
| `localfile` | File, or Directory when `request.path` names the file or `files` reads a directory: under its root, optional |
| `kubernetes` | none: the field is left out, and the page says *This collector names its own target.* |
| `s3file` | Bucket: `the bucket, or s3://bucket` |
| `redis` | Server: `host, host:port or rediss://host:port` |
| `tcp` | Server: `host:port` |
| `ldap` | LDAP server: `host, host:port or ldaps://host:port` |

The probe parameters are rows of a name and a value, like the headers.

- There is a row for each of the collector's own `{{param_<name>}}`
  placeholders, with its name filled in and its value empty. An empty value
  takes the default, which is shown greyed in the box (nothing for a
  placeholder without a default).
- *+ Add parameter* adds a row. Its name box suggests the other parameters
  that the type takes from a probe, with `header_<name>` for each header it
  forwards.
- A row with an empty value is not sent, by *Probe*, by a run or in what
  *Copy as* gives.
- A pasted response is offered the rows too, for a collector whose
  placeholders or expressions read a parameter. No request is made, so only
  a parameter that a label value needs must be filled in, or for a
  [chain](REQUESTS-PAGINATION.md#chained-requests), whose steps' URLs are
  shown, every one without a default.
- With a playground copied from a collector, the request takes that
  collector's parameters, and the labels and expressions take the
  playground's own: add a row for one that an edit reads.
- The page marks on its row what `/probe` would refuse: a value with no
  name; `target`, `collector` or `debug`, which the page sets itself; and a
  repeated parameter, `Probe parameter path is given 2 times; give it
  once.`, except for a `header_<name>`, each value of which is forwarded.
  The run is then not sent.
- Choosing another collector builds the rows again and keeps what was typed
  for a name that the new collector also takes.
- A collector that takes no parameters, such as a `dns` collector without a
  placeholder, is offered no rows, and the page says *This collector takes
  no probe parameters.*
- The page reads each collector's form again with its YAML from
  `/debug/collector`, so it follows a reload.

A collector with `forward_authorization` also gets a *Target credential*, a
bearer token or a username and password, sent with *Probe* and *Debug* alike
([Probing from the browser](AUTHENTICATION.md#probing-from-the-browser)).
The report shows it as `<redacted>`.

*Debug* probes the target as `/probe?debug=true` would, through the collector
chosen. In a playground copied from one, the page says so: *Probed through
status_json, the collector this playground was copied from.*

*Copy as*, below the parameters, gives the probe in the form used to request
it from the exporter outside the page. It is built from the current form and
rebuilt as the target and the rows change:

- **URL**: the `/probe` URL. It is absolute and resolved against the page's
  own address, so a path prefix in front of the exporter is kept. It has
  `collector`, `target` and each filled parameter row (a repeated
  `header_<name>` once for each row), URL-encoded:
  `http://exporter:8080/probe?collector=status_json&target=http%3A%2F%2Fapi%3A8080&param_city=sofia`.
- **curl**: `curl -s` and the URL in single quotes.
- **scrape_config**: a Prometheus job for the collector and the target, the
  multi-target job of
  [the `localfile` page](LOCALFILE.md#scraping-with-prometheus). The
  parameters are under `params`, the target is moved into the `target`
  parameter and `instance`, and the exporter is scraped at the host and port
  that the page was opened at. Inside a cluster, use its service's address
  instead. Its `metrics_path` is the literal path, `/my pfx/probe` behind a
  prefix with a space, not `/my%20pfx/probe`, because Prometheus escapes the
  path itself. A collector that names its own target, such as a
  `kubernetes` collector, gets the exporter as the job's target and no
  `target` parameter. Every value is a single-quoted YAML scalar.
- **Debug report URL**: the URL with `debug=true`, the
  [debug probe](#debug-probes).

- The buttons are disabled, with a note that says why, while a target that
  the collector needs is empty or a parameter row is wrong. A `localfile`
  collector that can do without one is copied without it.
- With the playground as a copy of a collector, they probe through the
  collector it was copied from, as configured. `/probe` runs only the
  configured collectors, so the playground's edits are not part of what is
  copied, and the page says so.
- A button shows what it copies in a box, so the text can be selected where
  the browser does not let the page use the clipboard, and says *Copied the
  curl command.* when it did. Clicking the same button again hides the box.
- With `web.basic_auth` on, curl gets `-u USER`, which asks for the
  password, and the job gets a commented `basic_auth` to fill in. The
  credential is never on the page.
- *Scrape a static target* offers *Copy as* too: its
  `/static-targets?targets=<name>` URL and the curl command for it.

The series of a run are shown as a table, or as the Prometheus text that a
probe would answer. *Table* and *Text* switch between them, and the browser
keeps the choice. The text is the whole answer, byte for byte. The table has
a row for each sample. A histogram's buckets, `_sum` and `_count`, and a
summary's quantiles, each have their own row, with `le` and `quantile` among
the labels. The columns are `name`, one column for each label name that any
row has (in alphabetical order), `value` as the text writes it (`NaN`,
`+Inf`), and `type` from the metric's `# TYPE`:

- **Sorting**: a click on a column's header sorts by it, and a second click
  reverses the order. `value`, `le` and `quantile` sort as numbers, and a
  row without the label sorts last in either direction.
- **Filtering**: the filter box keeps the rows whose name, `label=value` or
  value contains its text, in any letter case, and *Metric* keeps the rows
  of one metric. The page says how many rows are left, `3 of 12 rows`. A
  histogram or a summary is one series in the run's result and several rows
  here.
- **Lint**: a [metric lint](#metric-lint) finding is shown on the rows of
  the metric it names, in a `lint` column, as its rule, which opens to show
  the advice. A series does not record the rule that produced it, so a
  finding is matched by the metric's name: every row of that metric has it.
  A finding about a metric with no row (a rule that produced no series) is
  listed above the table. The *Lint* section below still lists every
  finding.
- **Size**: at most 2000 rows are drawn, so that a large answer leaves the
  page responsive. Beyond that the page says so, and the filter narrows the
  rows. The text has all of them, and so does the CSV export.
- **A large run**: a run whose series are more than 1 MiB of text, some ten
  thousand series, brings the first megabyte of them, and the page says
  how much it has of how much: `The page has 1.0 MB of the run's 7.2 MB of
  series, 14583 series`. *Load the next page* and *Load them all* bring the
  rest, a megabyte at a time, into the table, its filter and the text.
  *Export the series as CSV* and *Copy the report* load the rest first. The
  exporter holds a run's further series for 10 minutes, the most recent
  64 MiB of them; a run whose series are more than that shows its first
  megabyte alone, and a [debug probe](#debug-probes) has them all. Once it
  no longer holds them, the page says so, and the CSV and the report have
  the series the page has.

What a target sent is put in the table as text, never as HTML. On a narrow
screen the table scrolls sideways in its own box, and the page itself never
does: on a phone the collector's and the response's panels stack.

**Running and cancelling.** *Run* sends the run, and a run started while
another is in progress replaces it. *Cancel*, beside *Run*, is enabled while
a run is in progress and stops it; the page then says `Cancelled after 1250
ms: the run was stopped, not failed`, which is not a failure of the
collector. A run with no answer within the timeout plus 5 seconds is given
up on, and says so. A static target's scrape is bounded by the target's
interval instead, and a pasted response waits for no target and gets the
time the page starts with, 10 seconds or a shorter `--probe.max-timeout`, so
the page offers a timeout only to probe a target.

**Whose result it is.** Above the output, a line says what the result shown
was made of: the collector (configured, the playground, or a copy of one),
what it ran on (a pasted response and its size, a target and the names of
its probe parameters, or a static target), and when it ran. Once the
collector, the response, the target or a parameter changes, the output is
marked *Stale*: it stays in sight, dimmed, until a run answers again. A run
that fails, times out or is cancelled leaves the result shown as it was, and
says so. Changing the inputs back to the result's clears the mark.

**Copy and export.** Below the result's line:

- *Copy the report* copies the whole [debug report](#debug-probes).
- *Copy the response body* copies the body as the *Response* section shows
  it, cut at its limit as there, for a body that is text.
- *Copy the collector's YAML* copies the YAML that the run sent, the
  playground's, or a configured collector's as the page showed it, with its
  credentials withheld.
- *Export the series as CSV* saves the table's rows as the filter, the
  *Metric* chosen and the sort leave them, every one of them however many
  the table draws: a header of `name`, each label name and `value` and
  `type`, then a row a line. The file is RFC 4180 CSV in UTF-8 with a byte
  order mark, so a spreadsheet reads it as such. A cell with a comma, a
  quote, a line break or blanks at its ends is quoted. A name, label or
  type that begins with `=`, `+`, `-`, `@`, a tab or a carriage return is
  written after a single quote, so that a spreadsheet opening the file runs
  no formula a target wrote; a value is written as the text writes it.

Each acts on the result shown, not on the page as it stands since: a stale
result's report, body and YAML are those that made it. What the result has
none of is disabled.

**Timeline.** *Timeline* lays out a run's requests, and then what the
exporter did with the answer, from the run's start, a row each. A request's
row has:

- a bar from the request's start to its end, red for a request that failed
  or was answered with a status of 400 or more, or with a reply that
  refused it (an smtp or ftp reply of 400 or more, an imap `NO` or `BAD`, a
  pop3 `-ERR`);
- the phases it timed drawn in it, `dns`, `connect` and `tls` (for another
  type, its connection's lookup, connection and TLS or SSH handshake, or a
  database's TLS handshake and login; a datagram type's lookup alone), and
  its first byte as a mark;
- beside it, its outcome, its time, when it began, each phase's time, and
  why an HTTP request has no time for the others, which are never drawn as
  0: `reused an open connection, so no dns or connect`, `no dns: the target
  is an IP address`, or `ended before any phase finished`, as when the
  connection was refused;
- between two requests, the time no request was in flight, with what the
  trip waited for when the report says, `then waited 211ms, retry.backoff`;
  requests sent at once, as a chain's fan-out sends them, have no gap
  between them while any of them is still waiting for its answer.

Retries, redirects, a login's requests, pages and a chain's steps are rows
of their own, named as the *Requests* section names them. Below the rows,
the answered request's [`$timings`](REQUESTS-RETRIES.md#timings-tls-and-the-final-url),
`$http_version`, `$remote_ip`, `$tls`, `$redirects` and `$url`, with why it
has no time for a phase, such as `no tls (plain HTTP)`.

After the requests, each stage of the run has a row: `decode`, `transform`
and `validation`, with how it ended, how long it took and its note, such as
`45 series`. A stage that failed is red, bar and words, and says why; of a
statement that a database refused, the line it names is a button that
selects that line in the editor. The stage that made the requests, `http`
or the type's own, is said on the request's row when there is one request,
and has a row above them when there are several. A run on a pasted response
has its stages alone. The *OTLP* tab has the same stages as spans, so
*Timeline* is left out there while it shows them.

**When the exporter does not answer.** A run, reading a collector or its
static targets, and an OTLP endpoint test each read the exporter's answer as
JSON. What answers instead, such as a proxy's `502` page or a sign-in in
front of the exporter, is reported as what it is: `The run answered 502 Bad
Gateway with text/html, not the JSON the page asks for; a proxy in front of
the exporter may not have reached it: 502 Bad Gateway nginx`, the text of
the answer cut short.

With [OTLP](OTLP.md) enabled, a third tab, *OTLP*, shows what the next
export would send of the run's series. It is there for every kind of run: a
pasted response, a fetched target or a static target's scrape, with a
configured collector or with the playground. The export's own code produces
it, so it shows what the export does and is not a description of it. The ⓘ
beside each heading explains its part; a note in sight is about this run,
such as a target whose scrapes are not exported:

- **Resource and scope.**
  - A probe's points are under the exporter-wide resource
    (`otlp.service_name` and `otlp.resource_attributes`) with the
    `collector` and `target` attributes of `otlp.probe_attributes`. The
    playground's points are shown as a probe of it would have them.
  - A static target's scrape is under the target's own resource: its
    `otlp.labels_as_resource` are moved to it, and its name is its
    `service.instance.id` with `otlp.instance_id`. This is shown also when
    the target does not set `export_via_otlp`, which the tab then says.
  - With `otlp.exporter_instance` on, every resource also carries its
    attribute, with the value in force, and the ⓘ says what it is.
  - The scope is the name and version of `otlp.scope`.
- **Data points.** There is a row for each point, with its Prometheus name
  and its OTLP name (they differ under `otlp.metric_names: otel`), its kind
  (`gauge`, `sum (cumulative, monotonic)`, `sum (cumulative,
  non-monotonic)`, `histogram (cumulative)` or `summary`), its unit, its
  attributes and its value.
  - A histogram has its count, sum and average under its row, and a bar for
    each bucket with the range of values it counts, its count and its share.
    OTLP counts each value in one bucket, so the counts add up to the
    histogram's. Prometheus' `le` buckets, which the *Table* and *Text* tabs
    show, each include the buckets below them.
  - A summary has its count, sum, average and quantiles there.
  - With more than five histograms and summaries, these start folded.
  - A row that the export changed has a badge that opens to show why: a
    family exported as gauges because its bucket counts fall or a counter is
    NaN, an OpenMetrics `info` or `stateset` exported as a non-monotonic
    sum, `_total` removed, the unit `s` from `_seconds`, a label moved to
    the resource, or an attribute added.
  - A click on a column's header sorts the table, and the filter keeps the
    rows that contain its text. It sorts like the series table and every
    other sortable table of the exporter's and the allocator's pages:
    numbers by value, and text alphabetically with the numbers in it by
    value (`node2` before `node10`), ignoring letter case.
- **Left out.** These are the points that the export would leave out: a name
  exported as two kinds or, under `otel` naming, for two Prometheus names.
  They are shown with the warning that the export logs for them. Only the
  run's own points are checked against one another. Those of other probes
  and static targets in the same export, and the exporter's own series, are
  not part of the run.
- **Request body.** This is the `ExportMetricsServiceRequest`, folded away.
  Its points have the run's time in whole milliseconds, like an export's.
  The export sends it on one line, gzipped unless `otlp.compression: none`.
  - It is shown as a tree. Each object and array folds behind a ▸/▾ button,
    which the keyboard reaches too. A folded node shows how many keys or
    items it has and the value of its `name` or `key`,
    `{…} 2 keys · pue-playground`. A folded attribute shows its key and
    value, `{…} service.name = "pue-playground"`, so the attributes of the
    resource and of each point can be read without unfolding them.
  - Keys, strings, numbers, booleans and `null` each have their own colour
    in either theme.
  - The tree opens four levels below the top, down to each resource's
    attributes and the scope's metrics. *Expand all* and *Collapse all* open
    every node or fold all but the top.
  - A node's contents are built when it is first opened. A body of thousands
    of points therefore shows immediately, and *Expand all* goes one level
    at a time without blocking the page. A node with many items, such as an
    array of 200000 points, fills in a couple of thousand items per frame
    while the page stays responsive. A node that cannot be shown says so.
  - *Copy* copies the body as indented JSON, which the tree is built from.
  - A cumulative point (a counter's sum, a histogram, a summary) starts at
    its own time, as at a series' first export.
    The export remembers when each series started, and a run neither reads
    nor changes that.
- **Log records**, with [`otlp.logs`](OTLP.md#the-exporters-own-log) on.
  Each line that the run logged is shown as the record that the log export
  would make of it: its time, severity, body and attributes.
  - Records below `otlp.logs.level` are marked as not exported. The
    `ExportLogsServiceRequest` of the rest is shown like the metrics' body,
    with one tree per request when there are more records than one request
    holds.
  - A probe logs a failure as `probe failed`, where a run says `debug run
    failed`, and logs a repeated failure once and then every five minutes.
  - With `otlp.traces` on, each record shows the trace and the span that it
    would be linked to. A run's record is never linked
    ([Linking metrics, logs and traces](OTLP.md#on-the-collectors-page)).
- **Spans**, with [`otlp.traces`](OTLP.md#traces-of-slow-requests) on. These
  are the spans that the trace export would make of the run, produced by the
  export's own code: the probe's or the scrape's span, each stage's and each
  request's.
  - They are shown as a tree, with each span's start, duration, a bar of its
    time within the run's time, its status and its attributes.
  - The `ExportTraceServiceRequest` that they would be sent in is shown like
    the metrics' body.
  - The tab says whether a probe or a scrape that took as long and ended in
    the same way as the run would be exported, and by which rule, or why no
    rule would keep it: `otlp.traces.threshold`, `otlp.traces.errors`,
    `otlp.traces.parent_based` (a run has no caller's `traceparent`) and
    `otlp.traces.sample_ratio`, with the randomness of the run's trace id
    compared against the threshold. `otlp.traces.max_per_second` is not
    applied, and the line says so for a trace that is kept.
  - The run's own trace is never exported. With `otlp.traces.propagate`, the
    run's requests carry its `traceparent`, which their request lines show.
    It is unsampled (`00`) and has no `th` in its `tracestate`, because the
    trace is never exported.

Nothing of a run reaches the export: nothing is queued, no start time is
remembered, the export's self-metrics and status are unchanged, and nothing
is sent.

The OTLP endpoint test has a page of its own, `/debug/otlp`, which the
sidebar of every page links under *OTLP* (*Test the endpoints*) while
`web.ui.debug` is on and `otlp.enabled` has an endpoint. Testing the endpoint
is independent of a run, so it is not on the Collectors page. Without OTLP export
the sidebar has no *OTLP* group, and the page, opened by its address, says
there is nothing to test.

- At `full` it offers *Test the metrics endpoint*, with `otlp.logs` also
  *Test the logs endpoint*, and with `otlp.traces` also *Test the traces
  endpoint*.
- A test sends one empty export (`{"resourceMetrics":[]}`,
  `{"resourceLogs":[]}` or `{"resourceSpans":[]}`) to the endpoint that the
  configuration names, with `otlp.headers`, `otlp.tls`, `otlp.compression`
  and `otlp.timeout`. It is sent once and never retried.
- The page shows the status, the time taken, and the full error of the
  connection, of TLS or of a timeout.
- It shows the headers sent. Each header of `otlp.headers` is shown by name
  only, with its value as `<redacted>` whatever the header is called. The
  `Content-Type` and `Content-Encoding` that the export sets are shown as
  sent.
- It shows the answer's headers and body, its `partialSuccess`, and how an
  export would treat the answer: as a success, a retry or a refusal.
- A test counts in none of the export's self-metrics and changes nothing
  that the status page shows.
- One test runs at a time. Another one requested meanwhile is answered
  `429`.
- At `edit` the buttons are disabled.

The playground is restricted beyond reading the response, because what it is
given runs on the server. [`web.ui.debug: dangerous`](#dangerous-debug-mode)
lifts these restrictions:

- **Python is never run.** A collector with `transform.type: python` or a
  `pre_script` is refused, at `full` as at `edit`. Put it in the
  configuration and run it by name.
- **Its request block is inert**, whatever its type. No run makes a request
  with it, so a `sql`, `tlscert` or `localfile` playground reaches no
  database, host or file. A pasted response is decoded as it is, and a
  target is fetched, or a static target scraped, only through a configured
  collector.
- **No file of the server's.** Every request key that ends in `_file` or
  `_files`, of any type, is refused: `request.bearer_token_file`, the
  `request.tls` files, an `sshfile` collector's `known_hosts_file`, a `grpc`
  collector's `protoset_file`, the `statement_file` of an entry of a `sql`
  collector's `statements`. A `request.login`, which reads its secrets
  from files, is refused too. The refusal names them in the order the
  collector has them. A pasted response needs no credential, and a fetched
  target gets the configured collector's.

**Limits.** A run may take as long as a probe: the timeout on the page, or
for a pasted response the one the page starts with, sent as Prometheus's
scrape timeout, or a static target's interval. The
page takes no timeout longer than `--probe.max-timeout`, 5 minutes by
default, since a probe is given no longer. A run sent to `/debug/run`
without a scrape timeout, as from a script, gets `--probe.default-timeout`,
or, when that is `0`, 30 seconds within `--probe.max-timeout`: a run is
never unbounded. At most 4 runs of
the page are in progress at once; one more is answered `503`.

**Side effects.** A run fills no cache and is answered from none. It reads
only what a debug probe reads of the cache: a configured collector's stale
result and the response it would
[revalidate](RUNNING.md#revalidating-expired-responses). It counts in no collector's
self-metrics, except the
[Python worker series](SELF-METRICS.md#python-workers) of a configured
collector's script. It logs one `debug run served` line at `info`, which the
OTLP log export does not take.

The page is behind `web.basic_auth` when that is configured.
[Debugging](AUTHENTICATION.md#debugging-collectors) describes how a run is
protected from being sent by another site.

To show a body to pick from that is not JSON or plain text, the page posts it
with the collector to `POST /debug/decode`, which answers what the
collector's decoder reads in it. It makes no request to a target.

The page posts each run to `POST /debug/run` as JSON, which a script can do
too:

```sh
curl -s http://exporter:8080/debug/run \
  -H 'Content-Type: application/json' -H 'X-Debug-Run: run' \
  -d '{"collector": "name: x\nrequest: {type: http}\ndecoder: {type: json}\ntransform: {type: jq}\nmetrics: [{name: up, type: gauge, expression: .up}]\n", "body": "{\"up\": 1}"}'
```

The editor reads a configured collector from
`GET /debug/collector?name=<name>`, which answers it as JSON:

- `name`;
- `yaml`, the YAML as the page shows it;
- `from_defaults`, the keys it took from its file's defaults;
- at `full`, `static_targets`: the static targets scraped through it, each
  with a `name` and its `target` as the list shows it, or `[]` for none;
- `form`, what the page asks for to run it: `request_type`; `answer`, the
  body's placeholder; `content_type` and `http_answer`, whether it asks for
  a `Content-Type` and for a status and headers; `target_label` and
  `target_hint`, or `no_target`; `params`, its own probe parameters, each
  with a `name` and its `default`; and `other_params`, the names of the
  others it takes. `params` and `other_params` are each left out when it
  takes none. `read_item` and `read_item_hint` name what a run may read alone
  (`only`) and show one, left out for a collector whose scrape is read whole.

With `&elsewhere=1`, at `full` in allocator mode, it answers instead the
collector's static targets that other exporters scrape: `elsewhere`, left out
when there are none, with `targets` (each a `name`, `member` and `href`) and
`more`, how many are left out; or `elsewhere_unknown` when the Target Allocator
does not answer within 2 seconds.

A name that the configuration does not have is answered `404` with `error`.

**One item alone.** A scrape of a [`gcpmonitoring`](GCPMONITORING.md)
collector reads many metric types, each billed. *Metric type to debug alone*,
for a fetched target and for a static target's scrape, reads one and nothing
else ([Debugging one metric type](GCPMONITORING.md#debugging-one-metric-type)).
A script sends it as `only`. A run of a collector that reads whole, or of a
pasted response, is refused with it.

**What a run sends.** A run sends the collector and one response:

- the collector: `collector` (the YAML) or `configured` (a name);
- the response, as one of:
  - `body` with `content_type`, `status` and `headers`, and for a
    [chain](REQUESTS-PAGINATION.md#chained-requests) `steps`: the answer pasted for
    each step after the first, a JSON body by step name, a fan-out step's
    used for every item. A name that is no step of the chain is refused;
    `params` may be given with it as well;
  - `target` with `params` and, for `collector`, `request_from`: the
    configured collector to fetch through, which the page fills with the one
    the playground was copied from;
  - `static_target`, without `params`. With `reuse_connection: true` the run
    uses the connection that the target's collector keeps between scrapes, or
    makes one to keep, as the page's switch does. It is refused for a
    collector without
    [`keep_connection`](REQUESTS-CONNECTIONS.md#kept-connections), and with
    any other source.

`headers` and `params` are objects of names. Each name has a string, or a
list of strings for a name given more than once,
`{"X-Trace": ["one", "two"]}`. A pasted response then has the header once
for each value, with at most 100 values in all. A `header_<name>` parameter
forwards each value. Any other parameter given twice is refused, as `/probe`
refuses it.

**What it answers.** The answer is `200` with:

- `ok`, and `verdict` (what a probe would have answered);
- `series` (Prometheus text), which the page's table reads its rows from.
  Series of more than 1 MiB are answered a page at a time: `series` is the
  first page, whole lines, and `series_more` has `bytes`, what they come to
  in all, `next`, where the next page begins, and `id`, under which the
  exporter holds them for 10 minutes, left out when they are more than its
  64 MiB. `GET /debug/series?id=<id>&from=<next>`, with `X-Debug-Run`,
  answers the next page as `series`, whole lines, and `next`, left out
  after the last; series no longer held are answered `410`, a `from` where
  no page begins `400`;
- `requests`, `response`, `stages` and `notes`; a request a chain made has
  its `step`, and a fan-out item's its `item`. A request sent has its
  `start_ms` and `duration_ms`, from the run's start, and the `phases` it
  timed, each a `name` with its `start_ms` and `end_ms`; `failed` when it
  failed or was answered with a status of 400 or more, or with a reply that
  refused it (an smtp or ftp reply of 400 or more, an imap `NO` or `BAD`, a
  pop3 `-ERR`), and its `attempt` under `request.retry`, from 0. A stage
  has its `stage`, `outcome`, `took` and `note`, its `start_ms` and
  `duration_ms` as a request has, and `fetch` when it is the one that made
  the requests;
- for a chain, `chain`: `diagram`, the workflow diagram as the elements the
  page makes of it (each a `tag`, its `attrs`, `text` and `children`), and
  `steps`, each step's details by its `id`, `title` and `lines`;
- `connection`, only for a collector with `keep_connection`: whether the run
  used the kept connection, made one to keep, or left it alone; and for an
  `mqtt` collector with `persistent_session`: that the run had a session of
  its own;
- `lint`, the findings of the [metric lint](#metric-lint), each with its
  `collector`, `rule`, `metric` and `message`;
- `report`, the text report without the series of its last section:
  `report_series: true` says that the whole report is `report` followed by
  `series`. A debug probe's report cuts a series' line longer than 8 KiB;
  here it is whole;
- `otlp`, only with OTLP enabled: what the *OTLP* tab shows.

The answer, and the page itself, are gzipped for a client that asks
(`Accept-Encoding: gzip`), as browsers do, at `--web.gzip-level`.

`otlp` has `metric_names`, `resource` (each a `key` and `value`),
`resource_notes`, `resource_help`, `scope`, `points` (each with `prometheus`,
`name`, `kind`, `unit`, `attributes`, `value`, `notes` and, for a histogram
or a summary, `distribution`), `left_out` (each with its `reason`),
`clashes`, `notes`, `help` and `body`. `notes` are about this run, and `help`
explains what holds for every run. A `distribution` has `count`, `sum`, and
`buckets` (each with `over`, `up_to` and its own `count`) or `quantiles`
(each with `quantile` and `value`). `otlp` also has:

- with `otlp.logs`, `logs`: `level`, `records` (each with `time`,
  `severity_number`, `severity_text`, `body`, `attributes`, `exported`,
  `note` and, with `otlp.traces`, `trace_id`, `span_id` and `link`), `notes`,
  `help` and `body`;
- with `otlp.traces`, `traces`: `threshold`, `errors`, `parent_based`,
  `sample_ratio`, `max_per_second`, `took`, `failed`, `exported`, `reason`
  when it would be exported (as `sampling.reason` names it), `why`, `spans`
  (each with `name`, `kind`, `depth`, `start_ms`, `duration_ms`, `status`
  and `attributes`), `notes`, `help` and `body`.

A refused collector is answered `422` with `error`, a malformed run `400`, a
run that is too large `413`, and a fetch or a scrape below `full` `403`.
With `web.ui.debug: dangerous` an answer also has `dangerous: true`.

The endpoint test is `POST /debug/otlp-test` with `X-Debug-Run` and a JSON
body `{"signal": "metrics"}`, `{"signal": "logs"}` or
`{"signal": "traces"}`. It is answered with `ok`, `signal`, `endpoint`,
`sent`, `body`, `status`, `took`, `failure`, `outcome`, `partial_success`,
`headers`, `response` and `notes`. Each refusal has `error`: `403` below
`full`; `409` with the export off, or for `logs` with `otlp.logs` off or
`traces` with `otlp.traces` off; and `429` while another test runs.

### Dangerous debug mode

`web.ui.debug: dangerous`, off by default, lets the playground do what a
configured collector does. It is for writing a collector whose script or
files cannot otherwise be tried without putting it in the configuration. It
shows everything `full` shows. The exporter logs at `warn` when it starts with it on.

It takes effect only in an exporter that starts with it. A reload that sets
it gives `full` instead and logs that at `warn`, so a change of a file never
lets the pages of a running exporter run code. One that takes it out ends it
until the next start, as `debug_until` does.

The playground then:

- **Runs Python**, both a `python` transform and a `pre_script`, as a
  configured collector's script runs. It uses the same worker pool and
  [sandbox](PYTHON.md), which blocks opening files and sockets but does not
  stop a script written to escape it. It is held to the same limits
  (`limits.script_timeout`, `max_script_memory`, `max_output_bytes`,
  `--python.max-workers`) and to the run's deadline. Its runs count only in
  the pool-wide [Python worker series](SELF-METRICS.md#python-workers),
  under no collector's name. Its worker is stopped once it has run, which
  those series count as a stop for a reload.
- **Names the server's files**: any request key that ends in `_file` or
  `_files`, and `request.login`, are accepted.
- **Makes its own request**: *Probe a target* with a playground that is not
  a copy of a configured collector fetches the target through the
  playground's own request block, as a probe of a configured collector
  would, with the `allowed_targets`, `denied_targets` and credentials that
  it writes. The playground is then checked as a load checks a request, and
  the files that a request needs are required.
  - This is what makes its files useful: a `localfile` playground reads a
    file under the `root` it names, a `bearer_token_file` or a TLS file is
    read for the request it is sent with, and a `sql` playground connects to
    the database it names.
  - A copy of a configured collector still fetches through that collector,
    whose credentials the copy does not have, and a pasted response still
    makes no request.
  - *Copy as* copies no probe of the playground's own request, because
    `/probe` runs only the configured collectors.

`${NAME}` references are still left as written. The environment is where a
deployment keeps its secrets, and a collector written on the page can name a
file instead.

The Collectors page then shows a red banner, on the list and on every
collector, in place of the playground's usual note, the bar of every page
carries a *Dangerous debug mode* badge, and `/debug/run` answers
`dangerous: true`. Whoever can open the page can run code on the server,
read any file that the exporter's user can read through a playground's
request, and reach any host that the exporter can reach. Use this mode on
your own machine, or in a debugging session that no one else can reach, and
never on a shared deployment
([Debugging](AUTHENTICATION.md#debugging-collectors)).

### Debug probes

At `full`, add `&debug=true` to a probe and read the report in a browser or
with curl:

```sh
curl 'http://exporter:8080/probe?collector=app_json&target=https://api.example.com&debug=true'
```

```text
Debug probe of collector "app_json", target https://api.example.com
Took 184ms. A probe would have answered 502: metric queue_len failed: ...
A debug probe skips the response cache, shares no trip, records no self-metric but http_exporter_debug_runs_total and exports nothing over OTLP.

Requests
  1. GET https://api.example.com/v1/status?tenant=<redacted>&view=full -> 200 OK in 162ms
     Accept: application/json
     Authorization: <redacted>

Response
  Status 200 OK
  Size 3174 bytes, 0% of the response limit, 10485760 bytes
  Headers
    Content-Type: application/json
  Body: 3174 bytes
    {"workers":[{"name":"a","state":"1"}, ...

Stages
  http         ok            162ms  status 200, 3174 bytes
  decode       ok              3ms  json
  transform    failed         10ms  metric queue_len: metric "queue_len" value is missing

Transform
  ...

Logs
  level=ERROR msg="probe failed" collector=app_json ...

Lint
  [counter-total] metric "jobs_done": a counter whose name does not end in _total is written as jobs_done in the Prometheus text format and as jobs_done_total in OpenMetrics, ...

Metrics a probe would have served
  none
```

The report lists:

- **Requests:** every request that the trip sent, including retries and
  redirects, with its headers and how it ended.
  - A redirect is listed with the headers it was sent. A redirect to a host
    that is neither the request's origin nor in
    [`redirect_trusted_hosts`](REQUESTS-CONNECTIONS.md#what-a-followed-redirect-carries)
    also has a line that names the headers it was not sent: `not sent:
    Authorization, X-Api-Key — the redirect leads to a host that is not the
    origin the request was made to and is not in
    request.redirect_trusted_hosts`.
  - A `grpc` call is listed with its method, metadata and status code. A
    `localfile` read, which sends nothing, is listed as the file it reads. A
    URL longer than 512 bytes is listed by its first 512.
  - For a request that is retried, the list ends with how: `Retries: up to
    2, the first after half to all of 1s, each next one up to twice as long,
    on a failed connection and on an answer of 404, 408, 425, 429, 5xx that
    is not accepted.`, from the collector's
    [`retry`](REQUESTS-RETRIES.md#retries) or the static target's. Each
    retried request has a line with the wait taken, `then waited 742ms,
    retry.backoff`, and the last one why it was not retried when the
    probe's time could not hold the retry.
  - Under [`retry.retry_after`](REQUESTS-RETRIES.md#waiting-as-retry-after-asks) the
    line adds that the `Retry-After` of such an answer replaces the backoff.
    Each retried request has a line with the wait taken and why, `then
    waited 3s, as Retry-After asked`, or with why it was not retried: `not
    retried: its Retry-After asks for 2m0s, longer than the 9.2s left of the
    probe's time`.
  - A request that waited for its turn under
    [`request.rate_limit`](REQUESTS-PAGINATION.md#rate-limiting) has a line with how
    long and why: `sent after waiting 500ms for its turn under the rate
    limit of 2 requests per second for http://legacy.example:80`. So has one
    that waited under an entry of
    [`rate_limits`](REQUESTS-PAGINATION.md#rate-limits-per-host): `sent after waiting
    200ms for its turn under the rate limit of 5 requests per second of
    rate_limits entry "billing_api" for api.billing.example`.
- **Response:** the status, the headers (the first 100, each value by its
  first 1,024 bytes) and the body, up to 64 KiB, as the target sent them.
  The `Content-Type` is the target's own, not the `charset=utf-8` that the
  rules see after the body is [converted](DECODERS.md#character-encodings). A body in
  another encoding is listed with its size as sent and what it was converted
  from, `Body: 3174 bytes in windows-1251, converted to UTF-8 before
  decoding and shown here as UTF-8`, and is shown as the same text in UTF-8,
  because the report is UTF-8. A body that is not text is shown only by its
  length, and a directory as its files.
- **Stages:** each stage with how long it took and how it ended. A stage
  whose `error_handling` carried on says so.
- **Transform:** the series that each metric got, the rules that got none,
  and the rules that carried on without some of their series. Each of the
  last is listed separately with how many and its first error, and with its
  expression where several rules export its metric name. A `prometheus` rule
  without a name is listed as `rule without a name`, and a metric's name
  longer than 200 bytes by its first 200.
- **Logs:** everything that the trip logged at any level, whatever
  `--log.level` is, including what a Python script printed. With
  [`--log.trace-id`](LOGGING.md#trace-ids), each line ends with the run's
  trace id. It also shows
  the memory that the transform used, beside the limit that it is held to:
  - for the expressions of a `jq` or `yq` transform, the peak that they held
    ([`limits.max_expression_memory`](RUNNING.md#memory)), measured with garbage
    collections that a normal scrape does not spend;
  - for a Python script, the most address space that its worker has had
    ([`limits.max_script_memory`](PYTHON.md#how-scripts-run)).
- **Lint:** the advice of the [metric lint](#metric-lint) on the collector
  and on the series that the run produced, one finding per line, or `none`,
  and the rules that the collector's `lint.ignore` silences. It changes
  nothing of what a probe answers.
- **Metrics:** the exposition that a probe would have served and, before the
  report, the status that a probe would have answered. Where
  `cache.stale_if_error` would have answered with the last good result, the
  report says so.
- **Backoff:** where [`failure_backoff`](FAILURES.md#backing-off-from-failing-targets)
  is backing off from the target, a line under the first two says so, with
  the failures and the time of the next try: `The target is backing off
  after 3 consecutive failed scrapes (failure_backoff): probes and scrapes
  fail without contacting it until 2026-10-23T09:14:05Z. This run contacted
  it all the same, and changes nothing of that.` The debug probe contacts the
  target whatever the backoff says. Its outcome does not start, lengthen or
  end a backoff.

A target can make most of this arbitrarily long: the URL that a redirect led
to, a header's value, the message of a gRPC status, a metric's name. A
report is read by a person and is built whole in memory. Everything in it
except the body therefore has a bound, and whatever is cut says so with its
full length, as a long [error](LOGGING.md#repeated-failures) does:

```text
  2. GET http://10.0.0.7/LLLLLLLL... (921645 bytes) (redirect) -> 200 OK in 3ms
    X-Trace: hhhhhhhh... (1046528 bytes)
    ... (5003 headers)
    queue_depth_aaaaaaaa... (1048577 bytes): 1
```

- **A line** longer than 8,192 bytes is shown by its first 8,192 bytes, cut
  between two characters, followed by `... (N bytes)`, the length of the
  whole line. This applies to every line of the report except the body's:
  the first line with a long target, a log line, or a line of the
  exposition. The bound is larger than the bounds that already apply. An
  error cut at its 2,000 bytes therefore keeps its own length in the line
  that quotes it, and the 4,096 characters that the log keeps of what a
  script printed are shown whole.
- **The body** keeps its own bound, 64 KiB, and its lines are shown as they
  are, however long.
- **A target's text**, in the body, a header, a status line's reason or a
  reply that a request's outcome quotes, is shown with its control
  characters escaped, an escape sequence as `\x1b[2J` and a carriage return
  as `\r`, and the bytes that are not UTF-8 as `\xe9`, so the report is the
  UTF-8 text its `Content-Type` says, which a terminal shows rather than
  acts on. A tab is kept, and so is the carriage return that ends a body's
  line of CRLF. The exposition is not escaped: it is what a probe serves, to
  the byte.
- **A request's URL** is shown by its first 512 bytes and **a metric's
  name** in the Transform section by its first 200, as an error shows them,
  each with its length. How the request ended and how many series the metric
  got therefore remain on the line.
- **A header's value** is shown by its first 1,024 bytes and its length.
  **The headers** of a request or a response are listed up to the first 100,
  in the order of their names, followed by how many there are.
- **A line of the exposition** that is cut is no longer valid exposition, so
  the section then starts with `Lines longer than 8192 bytes are cut below
  (3 of them), so this is not valid exposition as it stands; a probe serves
  them whole.` Only the report is cut. The answer of the probe itself, the
  line that says what a probe would have answered, the response cache, the
  self-metrics and what is exported over OTLP are the same as without a
  debug probe.

What the report redacts (listed below) is withheld before anything is cut,
and no cut ends inside a `<redacted>`. The number of lines is bounded by the
collector's own limits. The Transform section has a line for each metric
name and the exposition one for each series, up to `limits.max_metrics`. A
directory has a line for each file read, up to `request.max_files`, and one
for each file skipped.

A [static target](STATIC-TARGETS.md#debugging-a-static-target) is debugged
at `/static-targets?debug=<name>`, and the [Collectors page](#debugging-on-the-collectors-page)
shows the same report for its runs.

The report always answers `200` with `text/plain`, whatever the probe would
have answered. It takes the same parameters as the probe. For `debug`,
`true`, `1` or an empty value turn it on, and `false` or `0` leave the probe
as it is. Any other value is answered `400`.

A debug probe always goes to the target and leaves nothing behind:

- **Cache.** It is not answered from the response cache and does not fill
  it. It only reads the stale result that a probe would have answered with,
  and the response that a probe would
  [revalidate](RUNNING.md#revalidating-expired-responses), and sends the same
  conditional request without refreshing the entry.
- **Sharing.** It does not share an identical probe in flight.
- **Export and self-metrics.** It is not exported over OTLP and not counted
  in the self-metrics, except `http_exporter_debug_runs_total`. That is the
  meaning of the report's line "records no self-metric but
  http_exporter_debug_runs_total". One more thing is counted: a Python
  script that it runs is run by the collector's workers, and the
  [Python worker series](SELF-METRICS.md#python-workers) count what the
  workers did, including a debug probe's runs.
- **Log.** Its failures go to its report, not to the exporter's log. The log
  records only one `probe debug report served` line at `info` (for a debug
  scrape, `static target debug report served`), on stderr only: the
  [log export](OTLP.md#the-exporters-own-log) does not take it.
- **Limits.** The target's
  [`allowed_targets` and `denied_targets`](REQUESTS-CONNECTIONS.md#restricting-targets),
  [`max_concurrent_probes` and `--probe.max-concurrent`](RUNNING.md#limiting-concurrent-probes)
  and [the probe's deadline](RUNNING.md#probe-deadlines) apply as they do to any
  probe.
- **Panics.** A trip that panics (a bug in a request type, a decoder or a
  transform) is reported as the `500` that a probe would have answered,
  `probe failed: the scrape panicked; the exporter's log has the panic`. The
  panic's message is in the report's log, with a URL's userinfo and anything
  else in it that looks like a credential withheld. The panic is logged with
  its stack, and its slot is released as after any other trip.

Below `web.ui.debug: full`, `debug=true` is answered `403` before the target
is contacted. When `web.basic_auth` is configured, a debug probe needs the
same credentials as a probe. The report and the page's JSON both redact:

- every query value in the errors that quote a URL. In the requests listed,
  every query value is masked except those that the collector's
  configuration sets literally in its file: a value of `request.query`
  without a placeholder (`view=full` above), a `graphite` collector's
  expressions without placeholders, `from`, `until` and `format=json`, and a
  `kubernetes` listing's `limit` and selectors. These stay masked:
  - a value that a probe parameter or a placeholder gives
    (`tenant={{param_tenant}}` above);
  - a value that a `${NAME}` reference expanded to, which comes from the
    environment;
  - the target's own query, and a static target's own keys;
  - the API server's `continue` token;
  - the value of any parameter whose name looks like a credential's (below);
  - a pair next to a `;`, which a server may split.

  The query is otherwise shown as it was sent: each pair in its position and
  as it was written, including a pair with a `;` or a malformed escape
  ([how a query is masked](LOGGING.md#repeated-failures));
- a URL's userinfo;
- the values of request and response headers whose names look like
  credentials ([the rule](LOGGING.md#repeated-failures) that the logs
  follow). That is a name with a word that contains, in any letter case,
  `auth`, `cookie`, `token`, `secret`, `password`, `passwd`, `passphrase`,
  `passcode`, `key`, `session`, `signature`, `credential` or `jwt`, unless
  the word is an ordinary one that only contains it, such as `author`,
  `authority`, `monkey`, `keyboard` or `tokenizer`. It is also a name with
  `sig`, `pwd`, `pw`, `pass`, `sid`, `hmac` or `otp` as a whole word, as in
  `X-Sig` or `X-Db-Pwd`. A query parameter's name also counts with `code`
  (OAuth's authorization code) or `ticket` (a CAS ticket) as a whole word;
- the value of a path parameter whose name would count for a query
  parameter, `/app;jsessionid=<redacted>`, in every URL shown;
- the URL of a header that carries one (`Location`, `Content-Location`,
  `Refresh` and each `<…>` of `Link`), masked like a request line's: every
  query value and a credential's path parameter. A redirect's
  `Location: /app;jsessionid=<redacted>?code=<redacted>` therefore shows
  where it led without what it carried.

Request bodies are not shown. A secret under any other header name, or in
the response itself, is shown as the target sent it.

## Dry run

`--dry-run` answers "would this start?" without starting anything. It runs
the same validation as startup, prints a JSON report on stdout, and exits:

| Exit status | Meaning |
| --- | --- |
| `0` | Every check passed; the exporter would start with these files and flags. |
| `1` | At least one check failed; the report says which, and why. |
| `2` | The command line itself could not be parsed, or a flag is invalid — a `--web.listen-address` that is not `host:port`, such as a bare `9115`, a negative duration or limit, a `--config.watch-interval` over `24h` — so nothing was checked. |

```sh
prometheus-universal-exporter --dry-run --config.file=config.yaml
prometheus-universal-exporter --dry-run \
  --config.file=config.yaml --static-targets.file=static-targets.yaml
```

It checks everything that startup checks, including that every expression
compiles (see
[Checked when the configuration loads](CONFIGURATION.md#checked-when-the-configuration-loads)).

The advice of the [metric lint](#metric-lint) on the configuration is listed
under `details.lint` of the `config` entry, each finding with its
`collector`, `rule`, `metric` and `message`. It is also logged at WARN as
`metric lint`, with the same content as `collector`, `rule`, `metric` and
`advice`. It never fails the check, so a configuration with advice exits
`0`:

```json
"lint": [
  {"collector": "legacy", "rule": "unit-suffix", "metric": "poll_latency_ms", "message": "the unit ms is not a base unit; ..."}
]
```

The `config` entry's `details` also list:

- **`details.collector_files`**: the [collector files](CONFIGURATION-FILES.md#collector-files)
  that the configuration read. A collector name defined twice fails the
  check.
- **`details.collector_defaults`**: each collector that took keys from its
  file's [defaults](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file), by name, with
  the keys it took in the order of the block, such as
  `{"payments_api": ["request.allowed_targets", "limits.max_metrics"]}`. Its
  values are the collector's, wherever they are written, and
  `request_policies` shows them as they will be applied.
- **`details.request_policies`**: each collector that sets
  `allowed_targets`, `denied_targets`, `accept_status`, `accept_codes`,
  `retry.statuses`, `retry.retry_after`, `pagination`, `then`, `login` or
  `rate_limit`, by name, with those settings as they will be applied:
  - `2XX` as `2xx`, and `not_found` as `NOT_FOUND`;
  - `retry.statuses` as `retry_statuses`, including `[]`;
  - `retry.retry_after` as `retry_after: true`;
  - a `pagination` with its defaults, including `max_pages: 10`;
  - a [chain](REQUESTS-PAGINATION.md#chained-requests) as `chain`: its `answer`, and
    each request in order, the first included, with its `name`, `method`,
    `path` or `url`, its `when`, a fan-out's `for_each`, `concurrency`, `max_items`
    and `on_item_error`, a step's `forwarded_headers` when it sets it, and
    the values it `reads` and `sends`;
  - a `login` with the `header` and `prefix` that its token is sent with;
  - a `rate_limit` with its `burst`.

  A list that lets through more or less than intended, a pagination that
  asks the target for more pages than intended, or a token sent where it was
  not intended to go is therefore visible before it is deployed. A login is
  shown with the files that its secrets are read from, never with their
  content, and a field or endpoint parameter whose name looks like a
  credential's is shown without its value
  ([Logging in to a target](AUTHENTICATION.md#logging-in-to-a-target)).

  Every `http` and `graphite` collector is listed there too, with how it
  connects: `unix_socket`, the socket that it sends its requests over, or
  `proxy`, the proxy in force. The proxy is its `proxy_url` (its own or from
  its file's `defaults`), `direct`, or `environment` for a collector that
  names none and therefore follows `HTTP_PROXY`, `HTTPS_PROXY` and
  `NO_PROXY`. The files of `proxy_basic_auth` are shown, never their
  content, and never what the environment names, which may hold a password
  ([A collector's own proxy](REQUESTS-CONNECTIONS.md#a-collectors-own-proxy)).
  Beside a proxy other than `direct`, `proxy_resolve` is shown when the
  collector sets it, its own or from `defaults`
  ([Who looks the name up](REQUESTS-CONNECTIONS.md#who-looks-the-name-up)).

**Files read at a scrape.** The dry run also reads the files that an
[`sshfile`](SSHFILE.md#a-collector) collector, and a static target of one,
reads when it connects (its private key, passphrase, password and
`known_hosts` files), as a connection would read them. Startup does not do
this. What a scrape would fail on now is listed under `details.warnings` of
the `config` entry, or of the `static_targets` entry for a target's own
files, and logged. It does not fail the check, because a file may be put in
place after the exporter starts.

The same is done for the files of every type that reads one at a scrape,
both a collector's files and those that a static target sets itself:

- a [`sql`](SQL.md#a-collector) collector: the password, private key and TLS
  files;
- a [`redis`](REDIS.md#static-targets) or [`ldap`](LDAP.md#static-targets)
  collector: the password and TLS files;
- a [`tcp`](TCP.md#static-targets), [`grpc`](GRPC.md#tls),
  [`tlscert`](TLSCERT.md) or, with `transport: tls`,
  [`dns`](DNS.md#dns-over-tls) collector: the TLS files;
- a [`kubernetes`](KUBERNETES.md) collector: the token and TLS files;
- an [`s3file`](S3FILE.md) collector: the credential files;
- an [`snmp`](SNMP.md#versions-and-accounts) collector: the community and
  password files;
- an [`sshexec`](SSHEXEC.md) collector: the key, password and `known_hosts`
  files, as for `sshfile`;
- an `http` or `graphite` collector: its `tls` files, the secret files of
  its [`login`](AUTHENTICATION.md#logging-in-to-a-target) and the files of
  the login's own `tls` block.

The dry run takes the same flags as a real start, and they matter:

- `--config.file` and `--static-targets.file` choose what is checked.
- `--config.expand-env` and `--static-targets.expand-env` decide whether
  `${NAME}` references are expanded in each file. A check run where a
  referenced variable is not set therefore fails, exactly as startup would.
- `--python.path` is the interpreter that the Python scripts are compiled
  with.
- `--config.watch-interval` is reported when it is not `0`.

It never binds a port, starts a watch or contacts a target.

The report lists one entry per startup step, in the order startup runs them:

```json
{
  "status": "failed",
  "request_types": ["http"],
  "checks": [
    {
      "check": "config",
      "file": "config.yaml",
      "status": "ok",
      "details": {"collectors": ["app_json", "legacy_text"], "otlp_enabled": false, "config_expand_env": false,
        "request_policies": {"app_json": {"proxy": "environment"}, "legacy_text": {"proxy": "environment"}}}
    },
    {
      "check": "python_scripts",
      "file": "config.yaml",
      "status": "failed",
      "errors": ["collector app_json pre_script must produce its result in a variable named 'data'; assign to data or mutate it in place. ..."]
    },
    {
      "check": "static_targets",
      "file": "static-targets.yaml",
      "status": "failed",
      "errors": ["target \"legacy_eu\" sets export_via_otlp, which needs OTLP export; set otlp.enabled: true and otlp.endpoint, or leave the target to the static targets endpoint"],
      "details": {"targets": ["legacy_eu", "legacy_us"], "static_targets_expand_env": false}
    }
  ]
}
```

| `check` | Present | What it validates |
| --- | --- | --- |
| `config` | always | The configuration file and its collector files load and are valid, and no collector name is defined twice. With [`otlp.exporter_instance`](OTLP.md#the-exporter-instance) on, `details.otlp_exporter_instance` has its `attribute` and its `value` as startup resolves it: the host name, or in allocator mode the `--allocator.member` name, when the file writes none. |
| `python_scripts` | always | Every pre-script and `python` transform compiles, and every pre-script produces `data`. Each faulty script is its own entry in `errors`, which names the [collector file](CONFIGURATION-FILES.md#collector-files) of a collector defined in one. A configuration without Python needs no interpreter and passes with `"scripts": 0`. |
| `config_watch` | with `--config.watch-interval` | Reports the interval under `details.interval`. A negative one is a command-line error (exit 2) before the check, so this entry does not fail. |
| `static_targets` | with `--static-targets.file` | The [static target file](STATIC-TARGETS.md) is valid on its own, and against the configuration: every collector exists, and a target with `export_via_otlp` has OTLP export enabled. `details.targets` names the targets the file writes, and `details.discovered_targets`, when it has some, its [entries](STATIC-TARGETS.md#discovering-targets), each checked at a sample address; their targets are found once the exporter runs. |

Each entry's `status` is `ok`, `failed` with `errors`, or `skipped` with a
`reason` when it depends on a step that failed. The Python scripts cannot be
read from a configuration that did not load, and a target file that is valid
on its own cannot be paired with such a configuration. A skipped check
counts as not passing, and the report still shows it, so the report is never
shorter because something went wrong. The top-level `status` is `ok` only
when every entry is. `request_types` lists the request types that the binary
was built with (see
[Choosing request types at build time](CONFIGURATION.md#choosing-request-types-at-build-time)).

stderr carries one JSON log line per check (`configuration check passed` at
INFO, `skipped` at WARN, `failed` at ERROR with its errors) and a final
`configuration check complete`, so a job's log reads like the exporter's
own. `--log.level` reduces the log and never changes the report. Pipe the
report through `jq` in CI:

```sh
prometheus-universal-exporter --dry-run --config.file=config.yaml \
  | jq -e '.status == "ok"'
```

The container image runs the same way, with the files mounted:

```sh
docker run --rm -v "$PWD:/config:ro" \
  ghcr.io/eenchev/prometheus-universal-exporter:latest \
  --dry-run --config.file=/config/config.yaml
```

In Kubernetes, run it as a Job or an init container, not as the exporter
itself. A pod started with `--dry-run` validates and exits instead of
serving, which is why the Helm chart rejects it in `extraArgs`.
