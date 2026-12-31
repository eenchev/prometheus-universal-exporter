# Exporter Specification — Project

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

# 28. Suggested configuration examples

## 28.1 JSON + jq

```yaml
collectors:
  - name: app_json
    request:
      type: http
      method: GET
      path: /api/status

    decoder:
      type: json

    transform:
      type: jq
    metrics:
      - name: application_requests_total
        description: Total application requests
        type: counter
        error_mode: log
        labels: []
        expression: .requests
```

## 28.2 YAML + yq

```yaml
collectors:
  - name: app_yaml
    request:
      type: http
      path: /status.yaml

    decoder:
      type: yaml

    transform:
      type: yq
    metrics:
      - name: application_requests_total
        description: Total application requests
        type: counter
        error_mode: log
        labels: []
        expression: '.status.requests'
```

## 28.3 XML + XPath

```yaml
collectors:
  - name: app_xml
    request:
      type: http
      path: /status.xml

    decoder:
      type: xml

    transform:
      type: xpath
    metrics:
      - name: application_requests_total
        description: Total application requests
        type: counter
        error_mode: log
        labels: []
        expression: '/status/requests'
```

## 28.4 CSV

```yaml
collectors:
  - name: app_csv
    request:
      type: http
      path: /status.csv

    transform:
      type: csv
    metrics:
      - name: server_cpu
        description: Server CPU utilization
        type: gauge
        error_mode: log
        expression: cpu
        labels:
          - name: server
            expression: server
```

## 28.5 HTML + CSS selector

```yaml
collectors:
  - name: app_html
    request:
      type: http
      path: /status

    decoder:
      type: html

    transform:
      type: css
    metrics:
      - name: server_cpu
        description: Server CPU utilization
        type: gauge
        error_mode: log
        items: '#servers tr:has(td)'
        expression: 'td:nth-child(2)'
        labels:
          - name: server
            expression: 'td:nth-child(1)'
```

A simple tag extraction is also valid by setting `expression: h1` in a metric
declaration.

## 28.6 Prometheus input

```yaml
collectors:
  - name: vendor_prometheus
    request:
      type: http
      path: /metrics

    transform:
      type: prometheus
    metrics:
      - name: vendor_requests_total
        description: Vendor HTTP requests
        type: counter
        error_mode: log
        labels: []
        expression: '^vendor_requests_total$'
```

## 28.7 Plain text + regex

```yaml
collectors:
  - name: legacy_text
    request:
      type: http
      path: /status

    transform:
      type: regex
    metrics:
      - name: application_connections
        description: Current application connections
        type: gauge
        error_mode: log
        labels: []
        expression: 'Connections:\s+(\d+)'
```

## 28.8 Python pre-script with declared metrics

The preferred shape when Python is only needed to parse the response. The
pre-script returns structured data and the metrics are declared exactly as they
are for every other transform:

```yaml
collectors:
  - name: weird_vendor
    request:
      type: http
      path: /status

    transform:
      type: jq
      libraries:
        - lxml
        - python-dateutil

      pre_script: |
        import re

        data = {"workers": [{"name": m.group(1), "cpu": int(m.group(2))}
                            for m in re.finditer(r"Worker (\S+) CPU: (\d+)%",
                                                 response.text)]}
    metrics:
      - name: vendor_worker_cpu
        description: Worker CPU utilization
        type: gauge
        error_mode: log
        expression: .workers[].cpu
        labels:
          - name: worker
            expression: .workers[].name
```

## 28.9 Python transform

For collectors whose metric names are not known until the response is read. The
script emits through `metric(...)` and the `metrics` array is omitted:

```yaml
collectors:
  - name: dynamic_vendor
    request:
      type: http
      path: /status

    transform:
      type: python
      libraries:
        - lxml
        - python-dateutil

      script: |
        import re

        for line in response.text.splitlines():
            match = re.match(r"(\w+)\s*=\s*(\d+)", line)
            if match:
                metric(
                    name="vendor_" + match.group(1).lower(),
                    type="gauge",
                    value=float(match.group(2)),
                )
```

## 28.10 Status page: a status as a label

A status is text; it MUST be exposed as a single series per thing that has a
status, with the value `1` and the current status as a label. A status that
does not apply MUST NOT have a series — no `0` series for the other possible
values — so an alert selects on the label alone. When a status changes, its old
series ends and a new one starts. Counts, such as incidents by impact, are not
statuses: a count of `0` is a real value and MUST still be exported. The
per-component and per-group metrics MUST use `items` (§ 18.2), so each label is
evaluated against its own component and `$root` reaches the rest of the page.

`examples/config.grafanastatus.json-test.yaml` is the reference: a collector
for any Atlassian Statuspage page, demonstrated against
<https://status.grafana.com>, reading `/api/v2/summary.json`. It MUST expose:

| Metric | Labels | Value |
| --- | --- | --- |
| `statuspage_info` | `page`, `time_zone` | Always 1 |
| `statuspage_status` | `indicator` (`none`, `minor`, `major`, `critical`) | 1, one series, labelled with the page's current indicator |
| `statuspage_component_status` | `component_id`, `component`, `group`, `cloud_provider`, `cloud_zone`, `status` (`operational`, `degraded_performance`, `partial_outage`, `major_outage`, `under_maintenance`) | 1, one series per component, labelled with its current status; components that are groups are excluded; `group` is absent for a component in no group |
| `statuspage_component_incident_info` | `component_id`, `component`, `group`, `cloud_provider`, `cloud_zone`, `status`, `incident`, `incident_status`, `impact`, `message` | 1, only for a component that is not operational |
| `statuspage_component_group_status` | `group`, `status` | 1, one series per group, labelled with its current status |
| `statuspage_unresolved_incidents` | `impact` | Unresolved incidents with that impact |
| `statuspage_scheduled_maintenances` | `status` (`scheduled`, `in_progress`, `verifying`) | Maintenances in that status |
| `statuspage_next_maintenance_start_timestamp_seconds` | none | Start of the earliest scheduled maintenance; absent when none is scheduled |
| `statuspage_updated_timestamp_seconds` | none | When the page was last updated |

`cloud_provider` and `cloud_zone` MUST be parsed from the component name, which
on status.grafana.com takes the forms `AWS Ireland - prod-eu-west-6`,
`AWS Ireland - prod-eu-west-6: API`, `AWS East (VA) prod-us-east-1` and
`Azure US Central - us-central2`: the provider is the leading `AWS`, `Azure`,
`GCP` or `GCS`, as written, and the zone is the lowercase token, containing a
digit, that ends the name or precedes a `: service` suffix. A name that does not
start with a provider MUST leave both off the series. A test MUST cover every form, and
names that carry neither, including `Federal Cloud - AWS US Gov West`.

The page's name MUST appear only on `statuspage_info`. Prometheus labels every
probed series with its target (`instance`), which already distinguishes pages,
so the name on every series would only add bytes.

`statuspage_component_incident_info` MUST name, for a component that is not
operational, the most recently updated unresolved incident or maintenance in
progress or verifying that lists it, and carry that event's latest update (by
`display_at`) as `message`, with whitespace collapsed to single spaces and
`truncate: true` (§ 18.1) cutting it to `limits.max_label_value_length`, which
the collector sets to 300. Maintenance that is only scheduled MUST NOT count. A
component with no such event MUST still have the series, without the event
labels. The message MUST NOT be a label on `statuspage_component_status`: it
changes with every update, and each change would start a new status series and
reset any alert on the status, though the status itself had not changed.

Component names are not unique — status.grafana.com lists the same region under
most product groups, and a few names repeat within one group — so
`component_id` MUST be a label; without it the scrape fails on duplicate series.

It MUST be covered, as part of the opt-in external suite (§ 34.31a), by tests
against a trimmed capture of the real summary
(`testdata/json/grafana-status-summary.json`) that keeps grouped and ungrouped
components, repeated names within a group, a component in outage, an unresolved
incident with several updates, and maintenances both scheduled and in progress;
by a case with nothing scheduled; by a component down with only a scheduled
maintenance or nothing behind it; by a long, multi-line, non-ASCII update; and
by an opt-in external case (§ 34.31a).

---

# 30. CLI

Provide clear CLI flags, for example:

```text
--config.file=/etc/exporter/config.yaml
--web.listen-address=:8080
--web.self-metrics-path=/self-metrics
--web.static-targets-path=/static-targets
--python.path=/usr/local/bin/python3
--static-targets.file=/etc/exporter/static-targets.yaml
--config.watch-interval=60s
--print-schema=config
--print-schema=collector-file
--probe.timeout-offset=500ms
--probe.default-timeout=30s
--probe.max-timeout=5m
--probe.max-concurrent=0
--python.max-workers=0
--python.max-idle-workers=1
--python.idle-timeout=2m
--runtime.memory-limit-ratio=0
--web.enable-lifecycle
--web.debug=off
--web.shutdown-timeout=15s
--web.shutdown-delay=0s
--version
```

`--runtime.memory-limit-ratio`, 0 by default or from 0.1 to 1, MUST set the Go
memory limit at startup to that share of the container's memory limit, and
log both. The limit MUST be read along the process's own cgroup, as
`/proc/self/cgroup` names it — v2 `memory.max`, and v1
`memory.limit_in_bytes` under the memory controller — from that cgroup up to
the root, the smallest found being the one in force, so it is found with a
cgroup namespace, where the path is `/`, and without one, where the root holds
the host's `max`. It MUST be set before the
configuration and target files are read. `pue-allocator` MUST take the same
flag, with the same rules. Without a container limit, at 0, or with `GOMEMLIMIT` set in the
environment, it MUST leave the limit alone, logging why for the first and
last. A value outside 0 to 1 MUST be a command-line error, also with
`--dry-run`, and so MUST one above 0 and below 0.1, with a message saying
the floor and that below it the Go runtime spends its time collecting
garbage: such a limit leaves the Go heap almost nothing.

`--web.shutdown-timeout` bounds how long a `SIGTERM` or `SIGINT` waits for the
probes in progress, 15 seconds by default, longer than a typical scrape timeout; a value that is not positive MUST be
refused as a malformed command line. The wait MUST be for the requests to the
exporter in progress alone — the probes, and any other request being
answered — and not for work the exporter started on its own: the static
target scrapes in flight are cut short as it begins (below), and the
configuration watch, the reload loop and the Python worker reaping stop then
and are not waited for. When it runs out, the connections still
open MUST be closed, which MUST be logged at `error` with the timeout and the
number of probes and of other requests given up on, before the last
OTLP export (§ 42.1a) and a clean exit, `0`.
The line logged as the graceful shutdown begins MUST say what it waits for —
the number of probes in progress, and of other requests when there are any,
in words and as the attributes `probes` and `other_requests` — and the
timeout, or, with nothing in progress, that there is nothing to wait for, in
which case the exporter MUST NOT wait. It MUST name the last OTLP
export only when OTLP export is enabled with an endpoint, the only case in
which one is sent. While the wait goes on, the exporter MUST log, every 5
seconds and no more often, what it still waits for and the time left, so a
shutdown run from a terminal never looks hung.

A second `SIGTERM` or `SIGINT`, from the first signal on, the delay below
included, MUST end the process at once, without waiting for the probes or
the last OTLP export, after logging one line that says so and how many probes
and other requests it leaves unfinished. The process MUST then end by that
signal's default action, so it reports itself killed by the signal (a shell's
`130` for `SIGINT`, `143` for `SIGTERM`) rather than exiting `0`; a process
started with that signal ignored, which the default action does not end, MUST
exit with that status, 128 and the signal's number, within a second. `SIGTERM` and
`SIGINT` MUST behave the same throughout.

`--web.shutdown-delay` is how long a `SIGTERM` or `SIGINT` keeps serving before
that graceful shutdown begins, 0 by default, which begins it at once. From the
signal on, `/ready` MUST answer `503` with the reason `the exporter is shutting
down`, while `/probe`, the self-metrics path and `/health` MUST
keep answering as before, so a load balancer or a Kubernetes Service stops
sending probes before the listener closes rather than having them refused.
Connections MUST NOT be kept alive past their current request during the
delay, so clients reconnect to another instance. The exporter MUST log the
delay when it starts one. A second signal during the delay MUST end the process
at once, as during the shutdown timeout, with the same line. A negative value MUST be refused as a
malformed command line.

Static targets (§ 42.14) MUST keep being scraped during the delay, while their
endpoint is still served. When the delay ends no static target scrape MUST
start, and one waiting for a slot MUST give up without logging advice about
`concurrency`; one that comes by a slot as the delay ends, or after, MUST NOT
begin either. Those in flight MUST be cut short as the delay ends, and MUST NOT
be waited for: what they would publish is served by this process alone, which
is stopping, and a target that does not answer would hold the shutdown for
all of `--web.shutdown-timeout`. One cut short
MUST publish nothing — on the endpoint or over OTLP, so the last OTLP export
goes without it — and MUST NOT be logged as
a failure, or at any level above `debug`: the target did not fail, so it MUST NOT be reported down, and its
last result stands.

`--version` prints the build information of § 22.0d and exits 0.

`--healthcheck` is a container health check for an image without `curl` or
`wget`. It MUST send one `GET /ready`, or with `--healthcheck=health` one
`GET /health`, to the exporter at `--web.listen-address`, and exit 0 when it
answers `200` and 1 otherwise: another status, a redirect, which it MUST NOT
follow, a refused connection, or no answer within 5 seconds. On failure it
MUST write one JSON line to stderr naming the URL and the status with the
answer's body on one line, or the error. A listen address with an empty host
or a wildcard, IPv4, IPv6 or IPv4-mapped, MUST be asked on `127.0.0.1`, which
a `[::]` listener answers too and which works on a host without IPv6, and any
other host as written, with an IPv6 zone escaped in the URL as `%25`; a named
port MUST be asked by its number. It MUST NOT bind the listen address, read the
configuration or static target files, start any loop, or send credentials,
since § 23's endpoints are never authenticated, and MUST NOT use a proxy from
the environment. A value other than `ready` or `health` MUST be a
command-line error, exit 2; the other flags MUST be checked as at a start, so
a container's own arguments can be given with it. The image MUST declare a
`HEALTHCHECK` running it, in exec form, at the listen address of its `CMD`.

`--print-schema=config` prints the configuration file's JSON Schema and exits, and
`--print-schema=collector-file` the schema of a collector file (§ 24.3).

`--static-targets.file` is optional and selects the static target document
defined in section 42.14, and `--web.static-targets-path` where its targets are
served (§ 42.14a). `--print-schema=static-targets` prints the document's schema
and exits, like the other schema flags.

`--python.path` selects the interpreter used by the `python` transform. It MUST
default to an interpreter resolvable through `PATH` and MUST accept an absolute
path so a deployment can point at a specific interpreter.

Optional:

```text
--log.level=info
--log.trace-id
```

Logs MUST always be JSON, one object per line (docs/LOGGING.md); there MUST
NOT be a flag selecting another format. No document MAY name an exporter flag
the exporter does not have.

The exact flag names can follow Prometheus ecosystem conventions.

### 30.1 Configuration check

`--dry-run` MUST validate what startup would load and exit, without binding the
listen address, starting the configuration watch or the OTLP loop, or contacting
any target. It exists so a pipeline, a pre-deploy hook or an init container can
ask whether a configuration would start without starting it.

The check MUST run the same validation functions startup runs, in startup's
order, and MUST honour the flags that change what startup loads:
`--config.file`, `--static-targets.file`, `--config.expand-env`,
`--static-targets.expand-env`, `--python.path`,
and `--config.watch-interval`. A malformed flag, such as
a `--web.listen-address` that is not `host:port` with a TCP port or a
`--config.watch-interval` that is not from `0` to `24h`, MUST be a
command-line error (exit 2) before the check. A configuration that
`--dry-run` passes MUST start with the same files and flags, and one it fails MUST
be refused by startup; a test MUST pin this agreement for every failure the
check can report.

The steps MUST be:

- `config` — the configuration file and its collector files (§ 5.0) load and
  validate, including the rule checks of § 24.2 and the uniqueness of collector
  names; the collector files read are listed under `details.collector_files`;
  each collector that took keys from its file's `defaults` (§ 5.0b) is listed
  under `details.collector_defaults` with the keys it took, in the block's
  order;
  each collector that sets `allowed_targets`, `denied_targets`,
  `accept_status`, `accept_codes`, `retry.statuses`, `retry.retry_after`,
  `pagination`, `login` or `rate_limit` is listed under `details.request_policies` with
  those settings as normalised for use, `retry.statuses` as
  `retry_statuses`, an empty list as `[]`, `retry.retry_after` as
  `retry_after: true`, a `pagination` with its defaults filled in, a
  `rate_limit` with its `burst` filled in, a `login` with the header
  and prefix its token is sent with filled in and the values of its
  `fields` and `endpoint_params` whose names read as credentials' withheld
  (§ 42.6a); every collector whose type takes `proxy_url` (`http`,
  `graphite`) MUST be listed there with how it connects: `unix_socket`, the
  socket's path, when it sets one, and else `proxy`, the proxy in force —
  its `proxy_url`, its own or from its file's `defaults`, `direct`, or
  `environment` when it names none — with `proxy_basic_auth`'s paths
  and never the contents of its files, and, beside a proxy other than
  `direct`, the `proxy_resolve` it sets; the environment's proxy settings
  MUST NOT be printed, since a proxy URL there may hold credentials;
  the metric
  lint's findings on the configuration (§ 30.1a) are listed under
  `details.lint`, each an object of `collector`, `rule`, `metric` and
  `message`, and each logged at WARN as `metric lint`, and do not fail the
  check;
- `python_scripts` — every Python script compiles and every pre-script produces
  `data` (§ 16), with each faulty script reported as its own error. A
  configuration without Python MUST pass without needing an interpreter;
- `config_watch` — only when `--config.watch-interval` is not `0`, reporting the
  interval under `details.interval` (a negative one never reaches the check);
- `static_targets` — only when `--static-targets.file` is set, that the file is
  valid on its own and against the configuration (§ 42.14).

`--version`, `--healthcheck`, `--print-schema`, `--dry-run` and
`--login.authorize` (§ 42.6a), of the exporter and, the first three, of the allocator, each do one thing and exit: more than one of
them on a command line MUST be a command-line error (exit 2) naming them, and
so MUST a `--print-schema` value that names no schema, listing those there
are.

The report MUST be a single JSON document on stdout:

```json
{"status": "ok|failed", "request_types": ["http"], "checks": [{"check": "...", "file": "...", "status": "ok|failed|skipped", "errors": ["..."], "reason": "...", "details": {}}]}
```

`request_types` MUST list the request types the binary was built with (§ 5.1),
so a configuration can be checked against the build that will run it.

A step whose input failed to load MUST be reported as `skipped` with a `reason`
rather than omitted, so a report never looks shorter because something went
wrong; the Python step is skipped when the configuration did not load, and the
target step when the target file is valid on its own but the configuration did
not load. A skipped step MUST count as not passing. An `ok` step SHOULD carry
`details` saying what it loaded — collector names, target names, the number of
scripts — so a passing report still says what it passed. The top-level `status`
MUST be `ok` only when every step is `ok`.

Every line on stderr MUST be JSON (§ 25): one log line per step, at INFO when it
passed, WARN when skipped and ERROR with its errors when it failed, and a final
summary line. `--log.level` MUST affect only the log, never the report.

The exit status MUST be `0` when the report's status is `ok` and `1` otherwise.
A command line that cannot be parsed checks nothing, so it MUST exit `2` —
distinguishing "your command is wrong" from "your configuration is wrong" —
and MUST report the problem as a JSON log line rather than plain text. `-h`
MUST print usage to stdout and exit `0`. An argument that is not a flag is
such a command line, at a start as with `--dry-run`: the exporter takes none,
and the flags after one would be left unread, so it MUST exit `2` with
`unexpected argument "<argument>"; flags take --name=value` rather than run
with half its flags.

### 30.1a Metric lint

The metric lint MUST be advice about the series a collector makes, given by
`--dry-run` (§ 30.1) and by every debug run (§ 42.17), and nowhere else. It
MUST NOT change `--dry-run`'s exit status or a check's status, nor what a
probe, a static target's scrape or a debug run answers, caches, counts or
exports. Each finding MUST name the collector, its rule by its id and the
metric by its exported name, with the collector's `metrics_prefix`. The
rules and their ids MUST be:

- `counter-total`: a rule of type `counter` whose name does not end in
  `_total`, since the exporter writes it without the suffix in the text
  format and with it in OpenMetrics (§ 21), with the name to give it, in
  which `_total` takes the place of a last `count` or `totals` or of an
  earlier `total`; and a rule of type `gauge` whose name ends in `_total`.
- `unit-suffix`: a name with a word that is a unit but not a base unit, of
  those `docs/DEBUGGING.md` lists (Metric lint, unit-suffix), with the name to
  give it and the conversion that what makes the value can do: a rule's
  `scale`, a change of the `scale` it has, the script, the target, or for a
  derived entry its operands. The advice for `kb`, `mb`, `gb` and `tb` and
  their long forms MUST give the scale of 1024 beside that of 1000. The unit
  MUST NOT be read from a name's first word when it has others; from `us`,
  `ns` or `s` other than at the end of a name that reads as a duration; nor
  from `minutes`, `hours`, `days` or `weeks` after a number, `last`, `past`,
  `per` or `every`; and a power before `hours` MUST be read as an energy.
  Else a rule with a `time_format` and no `scale` whose name lacks `seconds`;
  else a name that says no unit and reads as a duration, a point in time or a
  size, by the words that document gives. A counter MUST NOT be called a
  point in time. No other word MAY make it fire.
- `timestamp-value`, in a debug run only: a gauge or an untyped metric whose
  name ends in `_timestamp_seconds` with a finite value of 1e11 or more, once
  per metric, with the factor that converts it.
- `reserved-suffix`: a gauge whose name ends in `_bucket`, `_count`, `_sum` or
  `_created`.
- `name-style`: a name with a capital letter or a colon, or whose last word is
  its type. It MUST NOT be applied to the names of a `prometheus` transform,
  nor to a name escaped as `U__`.
- `missing-help`: a rule or a derived entry without a `description`, and in a
  debug run a `python` script's series without a help. It MUST NOT be applied
  to a `prometheus` transform.
- `target-label`: a label `job` or `instance`, as `transform.remove_labels`
  and `transform.rename_labels` leave the labels.
- `unbounded-label`, in a debug run only: a label of a metric with more
  than 100 distinct values among the run's series, or else with a value
  that is or contains a UUID, or is a hexadecimal string of 16 or more
  digits, an e-mail address, a number of 10 or more digits, or a date, an
  RFC 3339 time or an HTTP date, quoted by its first 64 bytes; once per label
  of a metric. The shape of a value MUST NOT be held against a metric of one
  series in the run, since one series cannot grow its metric's series within
  a scrape (an info metric's `revision="<git sha>"` is such a value), nor, but
  for a date or a time, against a label with one value in the run; the count
  of distinct values MUST be.
- `name-clash`: a metric name a collector's rules or derived entries make
  that a rule or a derived entry of another collector makes with another
  type, another help where both have a `description`, or other label names,
  the rules' and `transform.labels` as `transform.remove_labels` and
  `transform.rename_labels` leave them, and for a derived `sum` with `by`
  the labels of `by` and `transform.labels` so left; reported for each of
  the two, naming the other; other collectors that make the name alike share
  one finding, which names the first three and counts the rest. A side that cannot know one of these MUST NOT
  be compared by it: the names of a `python` script and of a `prometheus`
  rule without a `name`, the type of a `prometheus` rule without a `type`,
  the labels of a `prometheus` transform or of a rule with `labels_from`, and
  the labels of a derived
  entry's series by series operation (§ 18.1).

`--dry-run` MUST apply the rules to the names the configuration gives, a
rule's `name` and the `name` of each derived entry that is not `hidden`
(§ 18.1), of the `type` it is written with, `gauge` without one; and a debug run MUST apply them to those of its collector and
to the names of the series the run made too, showing a finding once.

A collector's `lint.ignore` MUST silence the rules it lists for that
collector, and MUST take the ids above only: another fails the
configuration, as any wrong value does.

A label that `transform.remove_labels` or `transform.rename_labels` names and
that no rule nor `transform.labels` gives, or that is both removed and
renamed, MUST be a configuration warning, at startup, on a reload and in
`--dry-run`, except in a collector with a `python` or `prometheus` transform
or a `labels_from`, whose labels are known only at a scrape.

---

# 31. Container image

Provide a production container image.

Requirements:

- Non-root runtime where possible.
- Minimal base image.
- CA certificates included.
- Python runtime and approved bundled Python libraries included if Python support is enabled.
- jq/yq dependencies available without requiring users to install them manually.
- Reproducible/pinned build dependencies.

The final runtime image MUST be self-contained for the documented supported feature set.

The runtime image MUST keep its known vulnerabilities to those without a fix:

- The build MUST run `apt-get upgrade`, so Debian security fixes land on the
  next rebuild rather than waiting for a new `python` base image.
- pip MUST be uninstalled once the bundled libraries are installed, together
  with the wheels `ensurepip` keeps. The exporter never installs a package at
  runtime (§32), so pip would only be attack surface, and its advisories would
  be reported against the image.
- Bundled Python libraries MUST be pinned at or above the first release that
  fixes a known vulnerability. `lxml` MUST be at least 6.1.0, which fixes
  CVE-2026-41066. That is a major version above 5.x, which the automated
  updater (§42.16) never crosses on its own.

Findings in Debian packages that have no fixed version yet cannot be fixed by
the image; they are resolved by rebuilding once Debian publishes a fix.

The whole runtime image MUST be scanned for known vulnerabilities, its OS and
Python packages included, by CI's image job, by the release before anything
is pushed, and weekly against the published `latest`. A critical
vulnerability with a fix available MUST fail the release and the weekly scan,
and MUST NOT fail CI, whose image is built from cached layers. Critical
vulnerabilities without a fix and high ones MUST be written to the run's
summary and raise a warning, and MUST NOT fail anything.

The image's build MUST keep what it can of its layers from one build to the
next:

- The build context MUST be the files the binaries are built from: the Go
  sources but the tests and the packages only tests import, the embedded
  pages, `go.mod`, `go.sum`, `third_party` and
  `tools/request-type-tags.sh`. A change to anything else then rebuilds no
  layer.
- The modules MUST be downloaded in a layer of `go.mod` and `go.sum` alone,
  before any build argument of the build stage is declared.
- `go build` MUST keep Go's build cache in a BuildKit cache mount, so a build
  recompiles the packages that changed and relinks, the link alone reading
  `REVISION`.
- Debian's updates MUST be installed in a layer of the `python` image alone,
  and the bundled libraries in one after it, so the update workflow's bump of
  a library (§42.16) installs nothing from Debian again.

Building the image therefore needs BuildKit, `docker build`'s builder since
Docker 23.

---

# 32. Dependency strategy for Python

Do NOT dynamically execute `pip install` during startup or scraping by default.

The supported Python dependencies should be bundled in the image and version-pinned at build time.

`transform.libraries` in a collector is used to declare/validate intended dependencies.

Document exact package versions in the project.

A future optional extension may support externally supplied Python environments, but this is out of scope for the initial implementation.

---

# 34. Testing requirements

The chart's tests, of its monitors and its Helm tests, are in
[SPECIFICATION-CHART.md](SPECIFICATION-CHART.md) § 34.

Testing is a first-class project requirement. The implementation MUST include a comprehensive automated test suite covering unit behavior, decoder behavior, configuration validation, integration with an HTTP test server, Prometheus exposition, Python execution, Kubernetes/Prometheus Operator integration, Helm rendering, resource limits, concurrency, security restrictions, and failure modes.

The repository MUST be testable with a standard, documented command such as:

```text
make test
```

or equivalent.

The test suite MUST be deterministic and MUST NOT require access to real third-party services or the public internet.

It MUST also be repeatable: every test MUST pass when the suite runs more than
once in one process and in a random order, and `make test` and CI MUST run it
with the race detector, twice, shuffled and with a limit for each package of at
least twenty minutes (`go test -race -count=2 -shuffle=on -timeout 20m`), by
one command that is the same in both, `make test` over every package and CI
over each side's packages when that side's tests are to run (§ 34.33). On a
pull request CI MAY run it once: the run of the push to `main` that merges
it, and of a tag, MUST run it twice.
A test MUST NOT depend on state another test, or an earlier run of itself, left
behind. Process-wide state a test reads counts from MUST be replaceable per
test: the Python worker pool MUST be reached through one replaceable reference,
each test that uses it MUST get a fresh pool, and that pool's workers MUST be
stopped when the test ends.

What the runtime counts of allocations is process-wide too, and cannot be
replaced: the goroutines other tests left running and the collector allocate
while a test measures a function, and can only add to its count. A test that
bounds or compares allocations or allocated bytes MUST therefore measure them
through `internal/testutil/alloctest` and MUST NOT call `testing.AllocsPerRun`
or read the allocation counters of `runtime.MemStats` or of a benchmark's
result itself. A measurement there MUST run the collector and let the other
goroutines run before it counts, and MUST be repeated, up to five times, with
the least taken: until one is within the bound, where the test gives one, and
five times where it gives none; a single measurement is allowed only for a cost
the test takes a fraction of to bound another by. The race detector changes
what is allocated, so each such test MUST be measured under it too, and where
its bound does not hold there with room to spare the test MUST skip its
allocation assertions under the race detector and say so in its comment.

How much stack a call takes is counted for the process too, and a stack a
goroutine has outgrown is kept until a collection in progress has ended. A
test that bounds the stack a call takes MUST measure it with no collection
running: it finishes the one in progress and lets none start until the call
has ended.

Nor MAY a test depend on how fast the machine is. A test MUST wait for the
event it is about — a condition it polls, a hook, a channel — and not for a
length of time, under a bound that only ends a hang. Where a test runs
against one of the exporter's own timeouts, its values MUST be chosen so that
a slower machine makes the test slower and does not fail it: what must not
happen is given long, and what must happen has no bound but the hang's. A
test MUST NOT assert that a measured duration is below a value; it asserts an
order, a count, or a least duration. Where something has to have happened
when a deadline passes, the test ends the deadline itself once it has seen
what had to come first, or runs the code on a clock of its own that stands
still while the code is at work, or runs again with twice the time for as
long as the deadline passed too early, up to the bound that ends a hang; a
deadline that is on the machine's clock and is not tried again MUST leave
the earlier step a second or more. The tests that hold the static target
loop to its interval on the real clock MAY compare a time with a multiple of
that interval, each beside a test of the same schedule on a clock of its own.
Two things many tests meet are held to this in one place. The worker pool a
test runs Python scripts in MUST leave each script at least a minute,
whatever its `limits.script_timeout`, unless the test is of that timeout and
says so, and MUST leave an interpreter a minute to start in, unless the test
is of that limit, which then starts what never becomes ready. And a test
server that the exporter calls as a `grpc` target MUST listen on a port no
such server of the test process had before, since the exporter keeps a
connection per address and a reflection answer per connection, and the
kernel gives a freed port out again. A test that has the exporter do
something within its `--web.shutdown-delay` MUST keep the exporter in the
delay until that is done, and MUST NOT rely on the delay being long enough;
the wait for the delay MUST be replaceable for that, and nothing but a test
MAY replace it. And the two limits of ten seconds that tests not about them
run under — the TLS handshake with a target, and the time a client has to
send a request's headers to the exporter in — MUST be half a minute in the
tests: each MUST be settable for that, nothing but a test MAY set either,
and a test of the limit itself MUST set a short one against something that
never ends, a target that never answers the handshake or a client that never
ends its headers. The twenty seconds an attempt to connect to a `grpc` target
has (§ 5.1, `grpc`) MUST be half a minute in the tests in the same way, in
every package whose tests call a `grpc` server, with the waits between
attempts left the exporter's: its setter MUST be there in a build without the `grpc`
request type too, since the tests are set up by the same code whatever was
built; the test of the limit MUST connect to a target that never answers the
HTTP/2 preface, with the wait before the next attempt shorter than the
limit, since an attempt has the longer of the two; and a test MUST hold what
a connection is made with when nothing is set to the exporter's values, one
for one.

A test MAY work on a smaller input when the tests are built with the race
detector, under which the suite runs twice and several times slower: fewer
generated cases, a shorter body, fewer rounds, or a part of a table that is
multiplied out. It MUST take that size through
`internal/testutil/alloctest` (`UnlessRaced`, `RaceDetector`), so that a run
without the detector works on the full size. Under the detector such a test
MUST still assert everything it asserts without: it MUST NOT be skipped
there, an expectation that depends on the size MUST be computed from it or
given for both sizes, a floor on what a generated corpus held MUST be scaled
with the corpus and MUST NOT be dropped, an input that is there to pass a
bound of the code MUST still pass it, and a test of concurrency MUST keep the
goroutines it runs together. Where an input cannot be smaller, because it is
at a bound, and what takes the time there is an oracle the test compares
with, the test MAY hold the result under the detector to the answer the
oracle is known to give, provided a run without the detector compares with
the oracle itself and the test's comment says so.

This chapter holds the rules the test suite as a whole is held to. It
names no test, keeps no record of the tests a change added, and lists no
area's cases: what each test checks is said by its name and its comment,
beside the code it holds, and a requirement a test holds the code to is
written once, where that requirement is, in the section of the feature.

A test of the `grpc` request type MUST run against an in-process gRPC server on a loopback
listener, with its service compiled from `.proto` sources at run time, so
that it needs neither the network nor `protoc`.

The suite MUST have two tiers. The whole suite, which `make test` and CI
run on every change, MUST run every test. A quick tier, `make test-quick`,
for while a change is being written, MUST run each test once, without the
race detector, under `go test -short`, and MUST leave out the scaffold's
test and every test that takes a second or more, each of which
MUST say so as its first line by calling `tier.Slow`
(`internal/testutil/tier`), which skips a test under `-short` alone.
What gates a change — `make test`, `make ci` and every job of CI — MUST NOT
pass `-short`, and a test MUST hold them to that.

## 34.1 Test layers

Use at least these test layers:

1. Unit tests for isolated Go packages and components.
2. Decoder/transformer tests using in-memory responses.
3. HTTP integration tests using local `httptest` servers.
4. End-to-end probe tests exercising `/probe` and validating the returned Prometheus exposition.
5. Configuration/reload tests.
6. Helm rendering and manifest validation tests.
7. Optional Kubernetes integration tests for rendered manifests and Prometheus Operator resources when a test cluster is available.

Tests SHOULD use fixtures and golden files for representative input/output combinations.

What the tests of an area MUST cover are the rules of its sections:

- Every MUST and MUST NOT of a feature's section, and every SHOULD the
  exporter follows, MUST be held by a test that fails without it, its
  failure cases included: each kind of malformed input, each invalid value of
  each key refused when the configuration loads, a bound at its limit and
  one past it, and every mode of a setting — each `error_mode`,
  `on_decode_error` and `on_transform_error` — checked for the probe's
  status, the series it answers, what is logged and the self-metrics.
- A failure MUST be checked where its caller meets it: a probe failure
  through `/probe`, for its status, its text and that the process carries
  on; a reload through the mechanism that triggers it — the signal, the file
  watch or `/-/reload`.
- The common metric model (§ 7) MUST be tested apart from every decoder,
  and every combination of a decoder and a transform the exporter supports
  end to end through `/probe`, for an exposition a Prometheus parser reads,
  which the test SHOULD parse rather than only compare as text.
- The HTML decoder's tests MUST include malformed and legacy HTML, since
  scraping pages never meant for it is what it is for.
- The Python sandbox (§ 16.5) MUST be held by tests that try what it
  forbids — a socket, a subprocess, `os.system`, starting a process or an
  executable — and find it refused, not by reading the code; and each
  library the runtime ships (§ 16.3) by a script that imports it and uses
  what it is shipped for, so that a library missing from the image fails the
  suite.
- A credential — an `Authorization` header, a password, a token — MUST NOT
  appear in a log line, a probe's answer or a self-metric, and a test that
  sends one MUST check that it does not.

## 34.2 Required test tooling

The Go test suite SHOULD use standard Go tooling where possible:

```text
go test ./...
go vet ./...
go test -race ./...
```

The repository SHOULD also provide linting and static analysis, for example:

```text
gofmt -w / gofmt -d
staticcheck ./...
```

or an equivalent configured toolchain.

CI MUST run, on every change, every test the change can affect — the repository's own checks and the tests of each side, the exporter's and the target allocator's, whose packages or the files their tests read changed (§ 34.33) — and MUST fail on test, build, vet, lint, or required Helm validation failures.

## 34.25 Concurrency and race tests

The exporter MUST support concurrent probes safely.

Test:

- Many simultaneous probes to one target.
- Many simultaneous probes to many targets.
- Simultaneous probes while configuration reload occurs.
- Simultaneous probes for different collectors.
- Python transform execution concurrently.
- jq/yq execution concurrently.
- One cached XPath expression, computing a value and selecting nodes, with
  computed and selected labels, evaluated by many scrapes at once under
  `-race`.

CI MUST run:

```text
go test -race ./...
```

or an equivalent race-detection suite.

## 34.26 Fuzz testing

Add Go fuzz tests for parsers and other components where practical, especially:

- JSON input.
- YAML input.
- XML input.
- CSV input.
- HTML input.
- Prometheus exposition input.
- Regex/text extraction.
- Metric-name/label validation.
- Configuration parsing.

Fuzzing MUST verify that malformed or adversarial input does not cause panics, uncontrolled resource use within configured limits, or process crashes.

Maintain a documented seed corpus of representative difficult inputs.

## 34.27 Security tests

Test at minimum:

- SSRF protections according to the documented target policy: a denied
  name, glob, address or network, an address outside `allowed_targets`, a
  redirect to a refused host, and a connection made to a refused address
  after the check are each refused, and a refused probe is answered `403`
  without contacting the target, also for `grpc`.
- Target URL validation.
- Disallowed schemes if only HTTP/HTTPS are intended.
- TLS verification behavior.
- Credential redaction.
- Python no-network restriction.
- Python no-process restriction.
- Response size limits.
- Script execution limits.
- Cardinality limits.
- Malicious HTML/XML/text input.
- XML parser configuration against dangerous external entity behavior where applicable.
- Safe handling of redirects to unexpected schemes/hosts according to policy.

Security tests MUST be runnable without internet access.

## 34.30 Container/image tests

Test the built container image for:

- Process starts successfully.
- `/health` returns healthy.
- `/ready` returns the expected readiness state.
- `/self-metrics` exposes exporter metrics, and `/metrics` answers `404`.
- `/probe` is reachable.
- Default configuration loads.
- Python transform execution is available.
- Every documented bundled Python library imports successfully.
- No runtime package installation is required.
- Expected filesystem permissions are respected.
- The image runs as a non-root user named by number, `USER 65532:65532`, so
  Kubernetes can verify `runAsNonRoot`; a test MUST check that the image's
  `USER` is numeric and that the chart's `podSecurityContext` runs the same user.

The image build MUST be reproducible and MUST pin dependency versions sufficiently for production use. A test MUST check the Dockerfile for the image contents §31 requires: no BeautifulSoup, pip removed, Debian updates applied, and `LXML_VERSION` at or above 6.1.0. The Dockerfile MUST expose the Go base version, Python base version, and each bundled Python dependency version as `ARG` variables with documented defaults, so builds can override them without editing the Dockerfile. The build stage MUST declare its build arguments (`VERSION`, `REVISION`, `TARGETOS`, `TARGETARCH`, `REQUEST_TYPES`, `OPT_IN_REQUEST_TYPES`, `SQL_DRIVERS`) after `go mod download`, not before it: every `RUN` after an `ARG` depends on its value, and `REVISION` changes with every commit, so an earlier declaration would make the module download miss the layer cache on every build. A test MUST check that no build-stage `ARG` precedes the module download.

## 34.31 End-to-end scenario matrix

The repository MUST include at least one complete end-to-end scenario for every supported response decoder and transform:

| Scenario | Input | Decoder | Transformation | Expected result |
|---|---|---|---|---|
| JSON API | JSON | json | jq | valid Prometheus metrics |
| YAML API | YAML | yaml | yq | valid Prometheus metrics |
| XML API | XML | xml | XPath | valid Prometheus metrics |
| CSV API | CSV | csv | extraction/transform | valid Prometheus metrics |
| HTML status page | HTML | html | CSS/XPath | valid Prometheus metrics |
| Existing metrics | Prometheus | prometheus | filter/rename | valid Prometheus metrics |
| Legacy endpoint | Plain text | text | regex | valid Prometheus metrics |
| Scripted endpoint | Plain text/decoded data | text/json/etc. | Python transform | valid Prometheus metrics |

Each scenario SHOULD include at least one failure case and one optional/missing-field case.

## 34.31a External endpoint tests

The repository ships demo configurations that describe real third-party
services. A stub replaying a captured response cannot detect that one of those
services has renamed a field or a column, so the configuration keeps passing
every local test while no longer working.

The repository MUST therefore include tests that probe those endpoints for real,
and they MUST be opt-in and skipped by default: the rest of the suite is
local-only and deterministic, and a suite that fails when someone else's service
is down teaches maintainers to ignore failures. The opt-in MUST be explicit, and
the skip message MUST say how to run them. They MUST NOT run in CI for the same
reason.

Each case MUST assert that the probe succeeded, that every metric the
configuration declares is present, and that the per-row or per-entry labels
survived, so a source that changes shape is reported rather than silently
producing an empty scrape. One case MUST cover the response cache against a real
response.

A demo configuration's detailed tests against a captured response MAY belong to
the same suite, as the status page's do (§ 28.10): they then follow the same
rules even though they need no network. The suite's files MUST be listed in one
place, every test in them MUST be named `TestExternal*` so that
`make test-external` (`-run TestExternal`) selects it, and each MUST start by
calling the opt-in check. A test in the default suite MUST enforce both, by
reading the source of the listed files.

Whether or not its service is probed for real, every example under
`examples/` MUST be covered by the default suite, at any depth: an example
may be one file or a directory holding a configuration, its `config.yaml`,
with the static target file and the collector files that go with it. The
tests that check every example — against the committed schemas, that it
loads, and that its scripts satisfy the contract — MUST take their list from
the directory tree rather than from a file name pattern or a written list,
telling a configuration from a static target file by its content, and MUST
fail on a YAML file there that is neither. In a directory the configuration
MUST be `config.yaml` alone: any other file of collectors there or below is a
collector file, checked as its configuration loads it and never as an
example of its own, and the tests MUST fail on one the configuration's
`collector_files` does not name, and on a directory of YAML without a
`config.yaml`. An
example's static target file MUST be valid against the configuration in its
directory, as startup checks the two. An example of a request type a build
leaves out MUST be skipped, for that reason alone, in that build, and one of
an opt-in type MUST be loaded, and checked against the schema the build
generates, in a build with its type, as CI's build with every opt-in type
runs the repository's tests; every other example is checked against the
committed schemas. An example SHOULD also be run in the
default suite against a local stand-in answering in the service's documented
shape, asserting every series and the request the collector sent, as the
Filebeat, Open-Meteo, ECB, METAR, mempool.space, Prometheus demo, Frankfurter,
USGS, scrapethissite.com and tcp examples are.

## 34.32 Regression tests

Every bug fixed in the project MUST add a regression test reproducing the bug before or alongside the fix.

Regression fixtures SHOULD be named with a descriptive issue/reference identifier where appropriate.

## 34.33 CI quality gates

CI MUST enforce at minimum:

```text
gofmt check
golangci-lint run
go test ./...
go test -race ./...
go vet ./...
build
helm lint
helm template for required scenarios
manifest schema validation where configured
```

Static analysis MUST be configured in the repository rather than left to each
developer, so a local run and a CI run agree. The configuration MUST pin the
linter version used by CI. Formatting MUST be checked rather than silently
rewritten: a CI step that reformats files without failing never reports a
violation, so the check MUST fail on unformatted sources and the repository MUST
stay gofmt-clean.

The repository MUST validate its own CI workflow definitions in a check that
runs locally, not only in CI. A workflow file that GitHub cannot parse produces
no jobs, so a check defined inside that workflow cannot report the failure in
the commit that causes it. The validation MUST reject duplicate mapping keys,
which a permissive YAML parser accepts silently, and MUST verify that each step
declares exactly one of `run` or `uses`. Changes under `.github/workflows` MUST
be part of the changed-path filter that runs this validation.

Findings that cannot be acted on MUST be suppressed narrowly and with a stated
reason — a per-line annotation or a specific rule exclusion — rather than by
disabling a linter wholesale. Security findings for settings the exporter
deliberately exposes, such as the documented `insecure_skip_verify` opt-out and
reads of operator-supplied file paths, fall in this category.

CI SHOULD use changed-path detection to avoid running unrelated suites:

- The repository's own tests (`test/repository`), vet, formatting, lint and
  build run when anything the repository tests read changes (§ 42.12): Go
  source and module files, the workflows, the chart, `configs`, `examples`,
  `testdata`, the docs and READMEs, the Dockerfile, `.dockerignore`, the
  Makefile, `tools`, the lint configuration, `test/python`, the Dependabot
  configuration, `.gitignore`, the git hooks, `LICENSE` and the Artifact Hub
  repository file. A test MUST fail for a file a string literal of
  `test/repository`'s sources names, from the repository root, that this
  filter does not match.
- The tests of the packages are split in two sides: the target allocator's,
  `cmd/pue-allocator` and `internal/allocator`, and the exporter's, every
  other package of the module but `test/repository`. CI MUST run a side's
  tests, plain, under the race detector and, for the exporter, under each
  single-type selection, when a file that side's tests need changed: a file
  of a package of the module its packages and their tests are built from
  (`go list -deps -test`), whatever its build tags, with its embedded and
  `testdata` files, a path outside its packages' directories their tests
  open, or what CI runs them with (the module files, the workflow, the
  scripts listing the packages and the tags, and for the exporter the
  Python the Dockerfile names and `test/python`). The package lists MUST be
  computed, not written out, so a new package lands on a side by itself, and
  every package of the module MUST be tested by exactly one side or be
  `test/repository`. A test MUST keep each side's path filter matching every
  file the side needs and no entry matching none of them, and every file a
  side's filter matches MUST be matched by the filter the setup steps run
  under. `make ci` MUST still run every test of every side.
- Helm lint and template scenarios run when chart files, or the `configs` and
  `testdata/chart` files they render, change.
- A change to none of these MAY complete without running either suite.

The path filter MUST evaluate the correct comparison base for both push and
pull-request workflows. CI MUST run on a push to the default branch and on a
pull request alone, not on a tag's push: a release waits for the run of its
commit's push to the default branch (SPECIFICATION-EXPORTER-RELEASES.md).

CI MAY run its checks in parallel jobs, and SHOULD run its slowest — the race
suite and the tests of each single-type selection — beside the rest rather
than after it. The linters (gofmt and golangci-lint) MUST run in a job of
their own and gopls check in another, the builds (vet, the default build,
darwin's and the one with the opt-in drivers) in a third and the build with
the opt-in request types in a fourth, the image's build in a fifth,
which MUST keep the image's layers in the GitHub Actions cache between runs,
the exporter's race suite in two, one for `internal/exporter` and one for
the rest of the exporter's side, whose two package lists MUST together be
that side, each package once, and each
single-type selection's vet and build in that selection's job of the
single-type matrix, not in a loop in one job: the job that runs the
repository's checks and the exporter's tests MUST NOT also run them. Each job
of that matrix MUST also lint its selection's build alone with golangci-lint's
`unused` check (`--enable-only unused`), at the version and action pin of the
linters' job, with the tags `tools/request-type-tags.sh` prints for the type,
under the `go` output: the linters' job lints builds that carry every type,
in which a helper only another type's code or tests call is used, so a helper
a single-type build leaves unused is reported nowhere else, while every other
linter sees the same code there. `make lint-request-types`, which
`make ci` includes, MUST lint the same builds, in a loop that reads the
types from the tree. The scaffold test, which builds a
copy of the tree with new request types (§ 5.1), MUST run in a job of its own
under the `go` output, and the step that runs the repository's checks MUST
skip it; `make ci` MUST skip it and run it the same way. A test that a go
command of CI or of `make ci` skips MUST be run by another command there, by
the same pattern over the same packages, under the same condition, and a test
MUST fail for one that is not. Every job that runs Go checks MUST start with the same setup
steps (checkout, the changed-path filter, Go, the image's Python with its
libraries and the test-only modules, the module download) and the same
environment; a job that sets up and runs neither Go nor Python, as the
image's build, MUST start with the same first of them, checkout, the filter
and the step of the outputs its steps read, and nothing of the rest. Every
job MUST gate its steps on that filter's outputs rather than with
a job-level condition, so that a job with nothing to do still succeeds under
its own name; a test MUST keep those setups identical, and MUST keep the
matrix of the single-type tests naming every request type of the tree.

The Go jobs' setup MUST restore the Go build cache and module cache of the
last push to the default branch before it downloads the modules: one cache
for every job but the two race jobs, which build everything with `-race` and
keep one each. Only a run of a push to the default branch MUST save them, as
the last step of the job that runs the repository's checks and of each race
job, so that pull requests read the default branch's caches and never crowd
them out. setup-go's own cache MUST be off in those jobs, and every test MUST
run rather than answer from the restored cache (`GOFLAGS=-count=1`): Go
tracks the files a test opens, not those helm or Python read for it. A test
MUST keep this so.

CI SHOULD additionally run fuzz smoke tests, image tests, and Kubernetes integration tests in a dedicated pipeline stage when infrastructure is available.

No feature should be considered complete if its relevant tests are absent or disabled.

## 34.34 Test fixtures and local development

The repository MUST include local fixtures for all supported formats under a clear test-data directory, for example:

```text
testdata/
  json/
  yaml/
  xml/
  csv/
  html/
  prometheus/
  text/
  python/
```

The project MUST document how to run the complete suite locally without external services.

The test suite SHOULD avoid time-dependent assertions and random network behavior. Where time is required, use injectable clocks or bounded assertions.

# 35. Documentation requirements

The repository MUST include documentation covering:

1. Architecture
2. Installation
3. Configuration
4. Collector authoring
5. Every supported response decoder and transform
6. jq examples
7. yq examples
8. XPath examples
9. CSS selector examples
10. Regex examples
11. Python transform API
12. Supported Python standard library
13. Supported bundled third-party Python libraries and exact versions
14. Unsupported Python libraries/capabilities
15. Error handling
16. `allow_missing_keys`
17. Resource/cardinality limits
18. Security model
19. ServiceMonitor example
20. PodMonitor example
21. Troubleshooting
22. Example collectors for JSON/YAML/XML/CSV/HTML/Prometheus/text/Python
23. Each request type other than `http`, on a page of its own: `localfile` in
    `docs/LOCALFILE.md`, covering its keys, which file is read, Prometheus and
    static target setups, formats, the node_exporter practices it follows,
    errors and self-metrics, and mounting files in Kubernetes
24. `grpc` in `docs/GRPC.md`: its keys, targets, the three descriptor sources
    with examples that load, the health check, the JSON mapping choices,
    placeholders, the status table and `retry.codes`, authentication and TLS,
    probe parameters, static targets, its self-metrics, gRPC-Web and Connect
    through `http`, and building without it, with the size it adds; its
    examples MUST be loaded and run by a repository test
25. Every other request type, each on a page of its own covering at least a
    collector's keys, the target, and static targets: `graphite` in
    `docs/GRAPHITE.md`, `sshfile` in `docs/SSHFILE.md`, `sql` in
    `docs/SQL.md`, `dns` in `docs/DNS.md`, `tlscert` in `docs/TLSCERT.md`,
    `ntp` in `docs/NTP.md`, `kubernetes` in `docs/KUBERNETES.md`, `s3file` in
    `docs/S3FILE.md`, `redis` in `docs/REDIS.md`, `tcp` in `docs/TCP.md`,
    `ldap` in `docs/LDAP.md`, `sshexec` in `docs/SSHEXEC.md`, `icmp` in `docs/ICMP.md` and `snmp` in `docs/SNMP.md`, and the opt-in `smtp` in `docs/SMTP.md`, `modbus` in `docs/MODBUS.md`, `mqtt` in `docs/MQTT.md`, `websocket` in `docs/WEBSOCKET.md`, `ftp` in `docs/FTP.md`, `imap` in `docs/IMAP.md`, `pop3` in `docs/POP3.md`, `radius` in `docs/RADIUS.md`, `whois` in `docs/WHOIS.md`, `sip` in `docs/SIP.md`, `amqp` in `docs/AMQP.md`, `nats` in `docs/NATS.md`, `kafka` in `docs/KAFKA.md`, `ipmi` in `docs/IPMI.md`, `mongodb` in `docs/MONGODB.md`, `jmx` in `docs/JMX.md`, `gcpmonitoring` in `docs/GCPMONITORING.md`, `modbusrtu` in `docs/MODBUSRTU.md`, `bacnet` in `docs/BACNET.md`, `opcua` in `docs/OPCUA.md`, `solarmanv5` in `docs/SOLARMANV5.md`, `chrony` in `docs/CHRONY.md`, `gnmi` in `docs/GNMI.md`, with `localfile` and `grpc` above and `http` in
    `docs/CONFIGURATION.md` and `docs/REQUESTS.md`. A test MUST find, for
    each `internal/requesttypes/<name>.go` but `http`'s, the page
    `docs/<NAME>.md`, named in this list and linked from the README's index
    and from the related pages of `docs/CONFIGURATION.md`. The collectors
    such a page shows, but those shown without a transform to show how a
    request is written, MUST load as written, and its static targets MUST
    load against them; a test MUST check every page of a type the build has
26. The target allocator, `pue-allocator`, in `docs/ALLOCATOR.md`
26a. A guide for a reader new to the exporter, `docs/GETTING-STARTED.md`,
    linked from the README's index: written plainly, in short sentences,
    it MUST take the reader from nothing to Prometheus scraping a first
    metric — running the exporter, a collector of a JSON API, a probe and
    its answer, Prometheus's scrape configuration of the probe pattern, and
    static targets — and its examples MUST be loaded and probed by a
    repository test, which MUST find the series the page shows. Beside it,
    `docs/HOW-DO-I.md`, linked from the README's index, MUST list tasks a
    reader comes with, each linked to the section of the reference that
    does it; its links, as every page's, MUST resolve.
27. Uptime probes of HTTP sites, in `docs/REQUESTS-RETRIES.md`, a part of
    `docs/REQUESTS.md`, linked from the README's index and from
    `docs/CONFIGURATION.md`: the collector of
    `configs/config.uptime.example.yaml` — `report_failures`, `method:
    HEAD`, `follow_redirects`, `new_connection`, `accept_status: [any]`, `decoder.type: none`,
    and jq rules of `$status`, `$timings`, `$tls` and `$redirects` — the
    Prometheus job that relabels each site into `target`, what each series
    means, a table of blackbox_exporter's `http` prober series with what
    answers each here and how they differ, and what it does not do (ICMP,
    raw TCP, the rest of the chain). The example MUST start with the
    configuration schema's modeline, match the schema, and be loaded and
    probed by a test against local sites answering `200`, `503`, a redirect
    and TLS, and a closed port, which MUST find the series the page
    documents and the example lint clean

A list in the documentation that stands for every request type — the keys of
each type in `docs/CONFIGURATION.md`, what a static target of each takes in
`docs/STATIC-TARGETS.md`, the types label placeholders work with in
`docs/REQUESTS-PATH-PARAMETERS.md` — MUST be marked with a line
`<!-- request-types: all -->` before it and a line `<!-- /request-types -->`
after it, and a test MUST find every type of the tree, the opt-in ones
included, named in each marked list as `` `name` ``, or in the form the
marker gives after `all`, such as
`"For `%s`"`. A list of the types of a default build, as the
`http_exporter_build_info` example in `docs/SELF-METRICS.md`, MUST be marked
`<!-- request-types: default -->`, and the test MUST find every type but the
opt-in ones in it, and no opt-in one. So a new request type fails the test
until each such list names it. The code layout of `docs/DEVELOPMENT.md` MUST
name every package `go list ./...` lists, and every file of the root
package that is not a test, which a test MUST check too.

A page too long to read as one — the two specifications,
`docs/REQUESTS.md`, `docs/CONFIGURATION.md` and `docs/DEVELOPMENT.md` —
MUST be kept in parts, a file each for a range of its sections,
`docs/<PAGE>-<PART>.md`, its sections keeping their numbers. The first file
MUST list every part in the order of its sections, each part MUST open with
a line linking the first file, and no page or part under `docs/` may be
longer than 2,500 lines; a test MUST check all three. A page, or a section of one, that
the code, the configuration examples, the schemas or the chart name as
`docs/<PAGE>.md#<anchor>` MUST exist, which a test MUST check too.

A sentence that says which request types take a key MUST name exactly the
types whose registration in `internal/fetch` lists it, and a test MUST read
the registrations and hold the sentence to them: the types that take
`allowed_targets` in § 26.1, the targets that take their own credentials in
§ 42.14 and `docs/STATIC-TARGETS.md`, and the types that take the `tls`
block in `docs/TLSCERT.md`. The formats of § 1 and the comment on
`model.DecoderConfig` MUST name every decoder of `decoder.type`, and
`docs/ENDPOINTS.md` MUST have a row for every path the server routes, the
self-metrics and static targets paths at their defaults, each held so by a
test.

The Python documentation MUST explicitly state that networking is owned by the exporter and that `requests`/`httpx` are unnecessary.

The documentation MUST be split by audience rather than gathered in one file.
The repository README is what someone reads before deciding to use the exporter
and while starting it for the first time, so it MUST carry only what serves
that: what the exporter is, how the probe pattern works, a minimal configuration
and the commands to run it, a short account of the endpoints, and an index of
everything else. It MUST NOT carry reference material — decoder and transform
detail, caching, transport settings, authentication models, operator manifests,
the table of endpoints and the table of command-line flags — because a README
that answers every question stops answering the first one. The endpoints, with
what each takes and answers, MUST live in `docs/ENDPOINTS.md`, and every flag
of the exporter, with its default, in `docs/FLAGS.md`, which a test MUST hold
to exactly the flags the exporter has; the README MUST link both and
name `--help`. The target allocator's flags MUST live on its own page,
`docs/ALLOCATOR.md`, which `docs/FLAGS.md` MUST link.

What the exporter is MUST cover every source it reads, not the first one it
learned. The README's opening MUST have a table of the sources it reads, with
one column for the default build and one for the opt-in build, and the table
MUST name every request type in the tree, in the column of the build that
includes it. A test MUST find each `internal/requesttypes/<name>.go`
named in the opening, and MUST fail for a request type it has no README name
for, so that a new type cannot ship while the README describes the exporter
without it.

Each subject above MUST live in a dedicated page under `docs/`, and the README's
index MUST link every one of them. The Helm chart's own README remains the
reference for chart values, per [SPECIFICATION-CHART.md](SPECIFICATION-CHART.md)
§ 33.13, and the repository README MUST
link to it rather than restate it. Documentation that moves MUST move whole: a
subject MUST have exactly one home, so that a reader who follows a link is not
sent back to a shorter version of what they just left.

The user documentation (the README, the pages under `docs/` other than these
specifications, and the chart's README) and the comments in the code MUST be
written in plain technical English, so that a reader whose first language is
not English can follow them:

- Short sentences that each say one thing. A long sentence is split rather
  than joined with semicolons or nested clauses.
- The subject first, the verb soon after it, and the active voice: "the
  exporter retries the request", not "the request is retried".
- Common words rather than rare or literary ones, and one name for one thing
  throughout.
- What something does before why it does it, and a list or a table where the
  text would otherwise run through many items.

Plain wording MUST NOT cost accuracy: every fact, number, limit and condition
stays. Error and log messages, configuration keys and anything the text quotes
keep their exact wording. A Go doc comment MUST start with the name it
documents followed by a space, as the linter requires.

## 35.1 Dashboards

The repository MUST ship Grafana dashboards of the self-metrics in
`dashboards/`, described in `dashboards/README.md`, and keep them up to
date as it keeps the documentation: a change that adds, renames or removes
a self-metric family, a request type's own family, an allocator metric or
a self-metric group, or changes a family's labels, MUST change the
dashboards in the same change, as it changes the docs.

- `dashboards/exporter.json` MUST have a row for each self-metric group of
  `web.self_metrics.groups` but `types`, its title ending in the group as
  that block names it, such as `· groups.details`, and each row MUST show
  only its group's families, so the row of a group that is off can be
  collapsed or removed. A row of a group that is off by default, or of an
  integration that is there only while it is used, MUST be collapsed.
- Each request type with families of its own MUST have
  `dashboards/types/<type>.json`, with the probes of its collectors and a
  row of its families, `· groups.types.<type>`; `dashboards/allocator.json`
  MUST show the target allocator's metrics.
- `dashboards/examples/kafka.json` MUST show the series of `examples/kafka`,
  by the variables `job`, `cluster`, `topic` and `consumergroup`, each series
  the max over the exporters that serve it before anything is summed, so that
  a shard two exporters serve at once is counted once. What follows of
  instances, self-metrics and All is not of it.
- Every dashboard MUST take its data source from a variable, and its job
  and instances from variables of many values, so that one dashboard shows
  one instance or many. Every query MUST hold each metric to them; a
  collector's series MUST be held to the per-collector side,
  `http_method=""`, or the per-request one, `http_method!=""`, so that a
  probe is not counted twice under `per_request`. What only the leading
  allocator instance publishes MUST be the max of the instances.
- All of a variable MUST be the values it lists, so that no other program's
  series and no other request type's collectors are shown, but for the
  collectors of `dashboards/exporter.json`, which lists every one. The
  allocator's instances MUST be listed by a family its followers publish too.
- The seconds since a time MUST leave out a time of `0`, which is of what has
  not happened yet, a stat MUST have one colour, a table of several queries
  MUST merge them, and every panel MUST have a description.
- A percentile MUST leave out the series of a histogram that observed nothing,
  and the axis of a time series that is all `0` MUST end near it, not at
  Grafana's 100.
- The dashboards MUST be generated, by `make dashboards`, and a test MUST
  fail when a file is not what the generator writes. Tests MUST hold every
  file to Grafana's dashboard model (a unique uid, the schema version, its
  variables, the grid, a query in each panel and the data source variable
  in each), every query to paired brackets and quotes, known functions and
  the dashboard's variables, every row to its group's families, and MUST
  find a panel for every family that `docs/SELF-METRICS.md` and the
  allocator's docs list, and none for a family they do not, so that a new
  family fails the tests until its panel is added.

---

# 36. Extensibility requirements

New decoders must be addable without modifying:

- HTTP client
- Prometheus exposition layer
- ServiceMonitor/PodMonitor discovery model
- common error handling
- common validation

A new decoder should implement the decoder interface and register itself.

Keep decoder-specific dependencies isolated.

---

# 37. Non-goals for initial version

Do NOT implement these unless required to support the core design:

- Arbitrary outbound network access from Python
- Runtime package installation
- General-purpose data science environment
- Database access from Python (databases are the `sql` request type, § 5.1)
- Reading MIBs: an `snmp` collector names its objects by number (§ 5.1, `snmp`)
- Kafka
- Protobuf-encoded HTTP responses (gRPC calls are a request type, § 5.1)
- GraphQL client logic
- Long-running background jobs per target other than the scrape loops of static targets

A non-goal MUST NOT name what the exporter does: when a feature listed here
is implemented, its entry is removed or narrowed to what is still left out,
and a test fails on an entry naming a request type of the tree or static
targets. The architecture should leave room for future decoders and request
types, but every source stays one request type that turns what it reads into
Prometheus metrics.

---

# 38. Recommended implementation order

Implement in this order:

1. Go HTTP server and `/probe`, `/self-metrics`, `/health`, `/ready`.
2. Collector configuration and validation.
3. HTTP fetcher.
4. Common metric model.
5. Text + regex decoder.
6. JSON + jq.
7. YAML + yq.
8. Prometheus decoder.
9. XML + XPath.
10. CSV decoder.
11. HTML decoder + CSS/XPath.
12. Python runtime/decoder.
13. Error policies and missing-key semantics.
14. Resource/cardinality limits.
15. Self-metrics.
16. Config reload.
17. ServiceMonitor/PodMonitor examples.
18. Helm chart and Helm validation.
19. Container image.
20. Full integration tests.
21. Documentation.

The implementation may change this order when necessary, but all listed capabilities are required for feature completeness.

---

# 39. Acceptance criteria

The implementation is considered complete when all of the following are true:

- A Prometheus Operator `ServiceMonitor` can discover targets and invoke `/probe` with a configured collector.
- A `PodMonitor` can do the same.
- No target URLs need to be hardcoded into the collector configuration.
- A collector can select its HTTP method, path, headers, authentication, TLS, request body, and other request properties.
- A probe request can override a collector's method, path, body, target-request timeout, target TLS certificate verification, retry count, or retry backoff for one scrape.
- JSON responses can be transformed using jq.
- YAML responses can be transformed using yq.
- XML responses can be transformed using XPath.
- HTML responses can be transformed using XPath and/or CSS selectors.
- CSV responses can be parsed and transformed.
- Plain text responses can be parsed with regex.
- Prometheus exposition responses can be decoded into the internal metric model and transformed.
- Python can be selected directly as a decoder/transformation mechanism.
- Python scripts can import the documented bundled third-party libraries without installing packages at runtime.
- Python has access to the fetched HTTP response but not arbitrary network/process execution.
- Missing keys can either fail the scrape or be ignored/treated as optional according to configuration.
- Parse and transformation errors have configurable behavior.
- Resource/cardinality limits are enforced.
- Self-metrics clearly identify scrape/decode/transform failures.
- Metrics emitted by every decoder/transform combination have consistent Prometheus behavior.
- The complete project builds reproducibly and includes tests, documentation, and a working Helm chart.
- Every supported response decoder and transform has automated unit and end-to-end coverage, including representative success and failure cases.
- Python transform execution, bundled library availability, sandbox restrictions, and execution limits are covered by automated tests.
- Missing-key and configurable error-policy semantics are covered by automated tests.
- Concurrency is covered by tests and the race detector passes.
- Parser/configuration fuzz tests exist for applicable components and do not expose panics in the maintained corpus.
- CI runs the required Go, build, Helm, and manifest-validation gates.
- The repository contains local test fixtures for JSON, YAML, XML, CSV, HTML, Prometheus, text, and Python scenarios.
- `helm lint` and representative `helm template` configurations pass for the repository chart.

---

# 40. Preferred project identity

Use the project name:

```text
prometheus-universal-exporter
```

Recommended repository/chart naming:

```text
prometheus-universal-exporter
charts/prometheus-universal-exporter
```

The exact Go module path may be chosen during implementation.

---

# 41. Final design summary

The resulting system should behave as a generic Prometheus adapter:

```text
                    Prometheus
                         |
                 ServiceMonitor/
                    PodMonitor
                         |
                         v
              /probe?collector=X
                       &target=Y
                         |
                         v
                 +---------------+
                 | Request type  |
                 | http, grpc,   |
                 | sql, files... |
                 +-------+-------+
                         |
                         v
                      Response
                         |
                         v
                 +---------------+
                 |    Decoder    |
                 +-------+-------+
                         |
       +-----------------+---------------------------+
       |        |        |        |        |          |
      JSON     YAML     XML      CSV      HTML      Prometheus
       |        |        |        |        |          |
      jq       yq      XPath     ...     CSS/XPath   native
       |        |        |        |        |          |
       +--------+--------+--------+--------+----------+
                         |
                         v
                      Python
                   (peer option,
                not fallback-only)
                         |
                         v
                    MetricSet
                         |
                         v
                validation/limits
                         |
                         v
               Prometheus exposition
```

The request types and decoders drawn are a sample: every request type of
§ 5.1 hands the decoder its response, and every decoder of §§ 9–15a and
§§ 6.0a and 6.0d — NDJSON, TOML, INI, logfmt, InfluxDB line protocol, plain text and Graphite besides those
drawn — feeds the same transforms. A static target (§ 42.14) enters at the
request type, as a probe does.

The central invariant is:

> **Any supported response format must be convertible into the same internal metric representation, after which validation, limits, self-observability, and Prometheus exposition are format-independent.**
