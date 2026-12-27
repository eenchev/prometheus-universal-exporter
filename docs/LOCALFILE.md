# Local files

The `localfile` request type reads a file from the exporter's own filesystem
instead of calling a URL. Everything after the read is the same as for `http`:
the file is decoded, transformed and exposed by the same collector rules, with
the same limits, caching and error policies.

Use it for what writes metrics, or a status, to disk rather than serving it:

- the `.prom` files a cron job or batch run leaves for node_exporter's textfile
  collector;
- a JSON, YAML, CSV or XML status file an appliance, an agent or a deployment
  writes;
- a file of Graphite carbon lines, `path value timestamp`, from a job that
  used to send them to carbon (see [Graphite](GRAPHITE.md#carbon-lines-from-a-file));
- a small file under `/proc` or `/sys` that is mounted into the container.

## A collector

```yaml
collectors:
  - name: textfile
    request:
      type: localfile
      root: /var/lib/node_exporter/textfile_collector
      path: batch.prom
      max_age: 1h
    transform:
      type: prometheus
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `localfile`. |
| `root` | — | **Required.** The absolute directory the collector may read under. Nothing outside it can be read. `/` is refused. |
| `path` | — | The file, relative to `root` and to the target. May use [path parameters](REQUESTS-PATH-PARAMETERS.md#path-parameters). |
| `max_age` | off | Refuse a file last modified longer ago than this. |
| `limits.max_response_bytes` | `10MiB` | The most that is read of one file; a larger file fails the scrape. |
| `files` | — | Read a whole directory instead of one file: the [file name patterns](#reading-a-directory) to read. Not with `path`. |
| `max_files` | `100` | With `files`: the most files one scrape reads. |
| `max_total_bytes` | `64MiB` | With `files`: the most one scrape reads across every file. A [size](CONFIGURATION-FILES.md#sizes), with or without a unit. |

No other request key applies, and setting one — `method`, `headers`, a
credential — is a startup error, as it is for any key that belongs to another
request type. `root` is not checked for existence when the configuration loads,
so a volume that is mounted after the exporter starts works; a scrape before
then fails with a clear error.

## Which file is read

The file is `root` / target / `path`:

| Probe | File read |
| --- | --- |
| `/probe?collector=textfile` | `root/batch.prom` |
| `/probe?collector=textfile&target=nightly` | `root/nightly/batch.prom` |
| `/probe?collector=textfile&path=backup.prom` | `root/backup.prom` |

`target` is optional. It names a file or a directory under `root`, and may
be written relative to `root`, as an absolute path inside it, or as a
`file://` URL of one: `nightly`,
`/var/lib/node_exporter/textfile_collector/nightly` and
`file:///var/lib/node_exporter/textfile_collector/nightly` are the same
target.

- A `file://` URL is read as a URL, with percent-escapes decoded:
  `file:///var/lib/node_exporter/textfile_collector/a%20b.prom` is the file
  `a b.prom`, and a `%` that is part of a file's name is written `%25`.
- The two plain forms are paths and are taken as written.

With a target that names the file, `path` can be left out of the collector:

```yaml
  - name: any_textfile
    request:
      type: localfile
      root: /var/lib/node_exporter/textfile_collector
    transform:
      type: prometheus
```

```text
/probe?collector=any_textfile&target=backup.prom
```

A target, `path` or path parameter that would lead outside `root` (`..`, an
absolute path elsewhere, a symbolic link pointing out) is refused: a target
with `400 Bad Request` before anything is read, and a `path` or path
parameter as a failed scrape.

A path parameter fills exactly one file or directory name. It may not
contain `/` or `\`, nor be `.` or `..`. A placeholder's default is held to
the same rule when the configuration loads, because every probe that left
the parameter out would fail on it: `collector "files" request.path: the
default of param_dir is "..", which no probe could use (path parameter
param_dir must not be ".."), so every probe that leaves param_dir out would
fail; change the default`. An empty default, `{{param_sub:}}`, adds nothing
to the path and loads.

The `/probe` parameters that apply are `path`, `timeout` and `param_<name>`.
Any parameter that belongs only to `http`, such as `method` or `header_<name>`,
is refused with `400`.

A `param_<name>` also fills a placeholder in the collector's fixed label
values, `transform.labels` and a rule's static `value` ([In label
values](REQUESTS-PATH-PARAMETERS.md#in-label-values)). The rule of one file name is the
path's: a parameter that fills only a label is written as given, `/` and
all, and one that fills both is held to it.

## Scraping with Prometheus

Prometheus asks the exporter; the file never needs a URL of its own. With a
fixed `path`, no target is needed at all:

```yaml
scrape_configs:
  - job_name: textfile
    metrics_path: /probe
    params:
      collector: [textfile]
    static_configs:
      - targets: ['exporter.example:8080']
```

To scrape several files through one collector, list them as targets and move
each into the `target` parameter, as for any probe:

```yaml
scrape_configs:
  - job_name: status_files
    metrics_path: /probe
    params:
      collector: [any_textfile]
    static_configs:
      - targets: [backup.prom, rotate.prom]
    relabel_configs:
      - source_labels: [__address__]
        target_label: __param_target
      - source_labels: [__param_target]
        target_label: instance
      - target_label: __address__
        replacement: exporter.example:8080
```

## Static targets

A [static target](STATIC-TARGETS.md) of a `localfile` collector reads the file
on the exporter's own timer and serves the result on the static targets
endpoint, and over OTLP with `export_via_otlp`. `target` is optional, and only
`path` and `timeout` may be set under its `request`:

```yaml
interval: 1m
targets:
  - name: nightly_backup
    collector: any_textfile
    target: backup.prom
    labels:
      task: backup
  - name: batch
    collector: textfile
```

## Reading a directory

With `files`, a collector reads every file of a directory whose name matches
one of the patterns, the way node_exporter's textfile collector reads its
directory:

```yaml
collectors:
  - name: textfiles
    request:
      type: localfile
      root: /var/lib/node_exporter/textfile_collector
      files: ["*.prom"]
      max_age: 1h
    transform:
      type: prometheus
```

Each file is decoded, transformed and checked on its own, as if it were the
only one, and its series get a `file` label with its name. Next to them the
answer carries, for every file read:

```text
backup_last_success_timestamp_seconds{file="backup.prom"} 1.7901e+09
jobs_total{file="batch.prom",queue="default"} 7
localfile_mtime_seconds{file="backup.prom"} 1.7901e+09
localfile_mtime_seconds{file="batch.prom"} 1.7901e+09
localfile_mtime_seconds{file="broken.prom"} 1.7901e+09
localfile_scrape_error{file="backup.prom"} 0
localfile_scrape_error{file="batch.prom"} 0
localfile_scrape_error{file="broken.prom"} 1
localfile_files_skipped 0
```

| Series | Meaning |
| --- | --- |
| `localfile_mtime_seconds{file}` | When the file was last modified, as node_exporter's `node_textfile_mtime_seconds`. Reported for every file whose modification time could be read, including one that failed. |
| `localfile_scrape_error{file}` | `1` when the file was left out — it could not be read, decoded or transformed, or it broke a rule below — and `0` otherwise. |
| `localfile_files_skipped` | Matching files not read because the directory had more than `max_files`. |

**One bad file does not sink the rest.** A file that fails at any stage is
left out on its own: its series are missing, its `localfile_scrape_error`
reads `1`, and the reason is logged as a warning naming the file and the
stage. Every other file's series are answered, and the probe succeeds.

- The collector's self-metrics count the failure as usual: a malformed file
  in `http_exporter_parse_errors_total`, an oversized one in
  `http_exporter_series_limit_exceeded_total`.
- A metric rule with `error_mode: fail` fails its file, not the probe.
- A rule with `error_mode: log` is [logged](LOGGING.md) for each file
  separately, with the `file`: `metric extraction failed` once and then as a
  repeat, and `metric extraction recovered` when that file has its value
  again, whatever the file is named.

Alert on a file left out:

```promql
localfile_scrape_error == 1
time() - localfile_mtime_seconds > 3600
```

A file is also left out when:

- a series of it already has a `file` label, which would collide with the one
  added, or is named like one of the series above;
- a metric of it has a different type than the same metric in a file read
  before it, since one answer declares a metric's type once. Files are read in
  name order, so the first by name wins.

A directory that is missing, or a target that names a file rather than a
directory, fails the probe in the `file` stage, following
`error_handling.on_fetch_error`. An empty directory, or one with nothing
matching, is an answer with no series but `localfile_files_skipped`.

### Which files

The patterns use [Go's `path.Match` syntax](https://pkg.go.dev/path#Match) —
`*`, `?`, `[a-z]` — and match names in the directory, not below it:
subdirectories are not read, and a pattern cannot contain `/`. A name starting
with a dot matches only a pattern that starts with one, as in a shell, so the
hidden temporary files many writers rename into place are not read half-written.
With `*.prom`, a temporary `batch.prom.$$` is not read either.

The directory is `root`, or the directory under it that the probe's or
static target's `target` names: `/probe?collector=textfiles&target=nightly`
reads `root/nightly`. There is no file to name, so the `path` and
`param_<name>` probe parameters, and `request.path` in a static target, are
refused.

A directory collector whose
[label values hold placeholders](REQUESTS-PATH-PARAMETERS.md#in-label-values) does have
something for a `param_<name>` to fill. It takes the parameters that its
labels name, for the series of every file, refuses any other as unused, and
still refuses `path`. A static target gives them under `params`.

Any file that a collector can decode can be read this way, not only `.prom`.
Each file's decoder is chosen as for one file: from its extension with
`decoder.type: auto`, or the collector's `decoder.type`. The collector's one
transform applies to every file, so a directory read by one collector should
hold files of one shape: `*.prom` passed through, `*.json` status files with
`jq`, or `*.txt` or `*.log` lines with `regex`:

```yaml
  - name: status_files
    request:
      type: localfile
      root: /var/lib/app/status
      files: ["*.json"]
    transform:
      type: jq
    metrics:
      - name: app_queue_depth
        type: gauge
        expression: .queue.depth
```

### Limits

A directory is easy to fill, so reading one is bounded:

- **`max_files`**, 100 by default. Files are taken in name order, and the rest
  are skipped, counted in `localfile_files_skipped` and logged as a warning
  naming how many matched and the first one skipped. They get no series of
  their own, so the `file` label never has more than `max_files` values.
- **The response limit for each file**, `limits.max_response_bytes`,
  10 MiB when it is not set. A larger file is
  refused from its size, before it is opened, so a 1 GiB file costs a `stat`,
  not a read.
- **`max_total_bytes`** across the files of one scrape, 64 MiB by default. A
  file that would go past it is refused in the same way, and later, smaller
  files are still read.

- **The listing**, at most ten times `max_files` entries, and at least 1000,
  whatever they are. A directory with more is listed only that far, in the
  order the filesystem returns entries, and a warning says so; the files
  considered are those found by then. Keep other files out of the directory,
  or raise `max_files`.

Which files are read is decided from their sizes, in name order, before any is
read. A file that grows after that, past what `max_total_bytes` leaves it, fails
alone rather than taking the scrape past the total.

A refused file is a failed file: it is logged, its `localfile_scrape_error`
reads `1` and its `localfile_mtime_seconds` is reported. `max_age` applies to
each file, and `limits.max_metrics` to the whole answer.

Files are read four at a time, and answered in name order, whichever
finished first. Reading the directory counts as one read for the
[bounds on reads](#what-it-takes-from-node_exporter): if a probe gives up on
it while it is still running, it is one of the collector's four abandoned
reads. It ends with the probe's `timeout` or deadline.

**A deadline does not lose what was read.**

- The files read by then are answered.
- A file still being read, or not reached, fails on its own:
  `localfile_scrape_error` is `1`, its mtime is reported when it was taken,
  and a log line says that it was not read before the deadline. No further
  file is started.
- An answer cut short this way is not cached, because `cache.ttl` would go
  on serving the files that it did not reach as failed. The next probe reads
  the directory again.
- A read that the exporter's shutdown cut short, on a static target,
  publishes nothing and logs no failure, like any static target scrape that
  the shutdown ends.

Only a directory that could not even be listed in time fails the probe.

## Formats

With `decoder.type` unset or `auto`, the file's extension chooses the
decoder, and anything else is recognised from its content. Unset, and not
implied by the transform, it is logged as a configuration warning at startup:
set it to the decoder the files need, or to `auto` to keep choosing by
extension.

| Extension | Decoded as |
| --- | --- |
| `.prom` | Prometheus text, as node_exporter's textfile collector expects |
| `.json` | JSON |
| `.yaml`, `.yml` | YAML |
| `.xml` | XML |
| `.csv` | CSV |
| `.html`, `.htm` | HTML |
| `.graphite`, `.carbon` | Graphite carbon lines, into [series](GRAPHITE.md#the-series-document) |
| `.ndjson`, `.jsonl` | [NDJSON](DECODERS.md#ndjson-logfmt-toml-and-ini), one JSON value on each line |
| `.toml` | [TOML](DECODERS.md#ndjson-logfmt-toml-and-ini) |

A file with another extension whose every line is a carbon line — a path, a
value and a timestamp, some path with a dot or a tag — is read as Graphite
series too. A `.ini` file, a logfmt log and a file of [InfluxDB line
protocol](DECODERS.md#influxdb-line-protocol), as Telegraf's `file`
output writes, are read with `decoder.type: ini`, `logfmt` or `influx`: no
extension says any of them.

`decoder.type` overrides the choice, as for `http`. Left to the extension,
the decoder must be one the transform reads
([which transform reads which decoder](CONFIGURATION.md#collectors)):
a `request.path`, a static target's `request.path` or a `files` pattern
ending in `.csv` with a `jq` transform is refused when the configuration
loads, `collector "meters" decodes with csv, chosen by the extension of its
request.path "meters.csv" as decoder.type is auto, which its jq transform
cannot read: …`, as `decoder.type: csv` would be, since every read of it
would fail. A `jq` or `yq` transform with a `pre_script` may read any file.
An extension a placeholder or a glob character can change, as in
`a.{{param_ext}}`, and a file named by the probe's `path` parameter are
checked when the file is read. A file
declares no encoding: one in anything but UTF-8 needs `decoder.charset`, such
as `windows-1252`, unless it starts with a byte order mark (see
[Character encodings](DECODERS.md#character-encodings)). A
`.prom` file with `transform.type: prometheus` is passed through, and
`include`, `exclude`, `rename` and the
[collector-wide labels](METRICS.md#collector-wide-labels) apply as usual.

Transforms and Python scripts see the file as a response without a status
(`$status` is `null` in jq and yq, and `response.status_code` is `None` in
Python) and with three headers: `Content-Type` from the extension,
`Content-Length`, and `Last-Modified`, the file's modification time. A
pre-script can use the last one to publish the file's age.

## What it takes from node_exporter

Reading files written by other programs has pitfalls that node_exporter's
textfile collector learned about first. The `localfile` type builds the lessons
in:

- **One directory, chosen by the operator.** A scrape can only read under
  `root`, whatever a probe asks for. The confinement is enforced by the
  operating system through Go's `os.Root`, so `..` and symbolic links cannot
  step outside it. A symbolic link is followed only when it is relative and
  stays inside `root`; an absolute link is refused even when it points inside,
  because where it leads depends on where `root` is mounted. Give each
  collector the narrowest directory that holds its files.
- **Only regular files.** A directory, device, socket or named pipe is
  refused without being read, and files are opened non-blocking, so a named
  pipe can never hang a scrape the way it would hang a plain `cat`.
- **No torn reads.** A writer that rewrites a file in place can be caught
  half-way. A file whose size or modification time changes while it is read is
  read again, and a scrape fails rather than export a mix of two versions if it
  changes a second time. Write the file atomically instead — to a temporary file
  in the same directory, renamed into place:

  ```sh
  generate_metrics > /var/lib/node_exporter/textfile_collector/batch.prom.$$ &&
    mv /var/lib/node_exporter/textfile_collector/batch.prom.$$ \
       /var/lib/node_exporter/textfile_collector/batch.prom
  ```

  The collector reads only the file it names, so the temporary file is never
  read half-written.
- **Stale files are visible.** A job that has stopped leaves its last values in
  place, and they would be exported forever. `max_age` turns that into a failed
  scrape — a `502` that Prometheus records as `up` 0 for the probe — and the
  modification time is also available to transforms.
- **Bounded reads.** A read stops at the collector's response limit, and a
  probe returns when its `timeout` or Prometheus's scrape timeout ends, even
  if the file lives on a network filesystem that has stopped answering (see
  [Probe deadlines](RUNNING.md#probe-deadlines)). A read cannot be
  cancelled, though, so the read itself goes on, abandoned by its probe.
  - A collector may have at most four such abandoned reads. Once four have
    not returned, a probe fails at once (`collector "textfile" already has 4
    file reads that have not returned`) instead of adding another, and reads
    resume as the filesystem answers.
  - Reads whose probe is still waiting for them are not counted, so any
    number of probes may read a filesystem that answers at the same time.
- **Least privilege.** The published image runs as the unprivileged user
  `exporter`, so the files must be readable by it. A file that it may not
  read fails the scrape with `permission denied` instead of being skipped
  silently.

A collector with `path` reads one file per probe. One with `files` reads a
[whole directory](#reading-a-directory) as node_exporter does, each file
checked on its own and labelled with its name, so a broken file is named and
fails on its own.

## Errors and self-metrics

A failed read is reported in the `file` stage — `collector textfile file
failed: file /var/lib/.../batch.prom does not exist` — and follows
`error_handling.on_fetch_error`, the policy for failing to obtain a response, as
for an `http` collector. A
file over the size limit counts in `http_exporter_series_limit_exceeded_total`.
`http_exporter_scrape_http_status_code` reads `200` after a successful read,
with the [`details` group](SELF-METRICS.md#groups); by default
`http_exporter_localfile_files_read_total` and `_bytes_read_total` count
what the collector read.

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics),
a file read is labelled with its `file://` URL, path parameters kept as their
placeholders, and `http_method="READ"`; a directory read with the directory's
URL, ending in `/`. The path is escaped as a URL's is, a space as `%20`, and
so is the `READ` line of a debug report:

```text
http_exporter_scrapes_total{collector="textfile",http_method="READ",url="file:///var/lib/node_exporter/textfile_collector/batch.prom"} 12
```

## In Kubernetes

Mount the directory into the exporter's pod read-only with the chart's
`extraVolumes` and `extraVolumeMounts`. A volume shared with the job that
writes the files, such as a PersistentVolumeClaim, works wherever the pod
runs. A `hostPath` reads the directory of whichever node the pod is
scheduled on, so pin the pod to that node:

```yaml
extraVolumes:
  - name: textfile
    hostPath:
      path: /var/lib/node_exporter/textfile_collector
      type: Directory
extraVolumeMounts:
  - name: textfile
    mountPath: /var/lib/node_exporter/textfile_collector
    readOnly: true
```

The chart's read-only root filesystem is unaffected, since the exporter only
reads.

## Specification

This is the `localfile` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `localfile` collector reads a file from the exporter's own filesystem. It
exists for what writes metrics or a status to disk rather than serving it —
above all the Prometheus text files batch jobs leave for node_exporter's
textfile collector — and follows that collector's practice.

| Key | Default | Rule |
| --- | --- | --- |
| `root` | none | **Required.** An absolute directory, stored cleaned. The filesystem root MUST be refused. Its existence is not checked at load, so a volume mounted later works. |
| `path` | none | Relative to `root` and the target; MUST NOT be absolute or lead outside with `..`. May carry path parameters (§ 42.10a). |
| `max_age` | off | Non-negative duration. A file last modified longer ago MUST fail the scrape, naming its age and the limit. |
| `limits.max_response_bytes` | `10MiB` | As for `http`; with `files`, the limit of each file. |
| `files` | none | A list of file name patterns, `path.Match` syntax. Setting it makes the collector read a directory (§ 5.1a). MUST NOT be combined with `path`; a pattern MUST NOT be empty, contain `/`, `\` or NUL, or be malformed. |
| `max_files` | 100 | With `files` only; not negative. |
| `max_total_bytes` | 64 MiB | With `files` only; not negative. A size (§ 5.0a). |

`max_files` or `max_total_bytes` without `files` MUST be rejected, naming the
key, the first in the file when both are set.

The file read MUST be `root` / target / `path`:

- `target` MAY be left out, by a probe and by a static target. When given it
  MUST be a path relative to `root`, an absolute path inside `root`, or a
  `file://` URL of one, and a target leading outside `root` MUST be refused —
  a probe with `400` before anything is read, a static target at load. A
  `file://` URL MUST carry an absolute path, and its path MUST be
  percent-decoded before it is read and before it is held to these rules, so
  `file:///srv/a%20b.prom` names the file `a b.prom` and a `%` of a file's
  own name is written `%25`; a `%` that does not begin an escape MUST be
  refused the same way, saying so. The two plain forms are paths, not URLs,
  and MUST be taken as written.
- A `path` probe parameter replaces `request.path` and is held to the same
  rules. A path parameter value MUST be a single file or directory name: `/`,
  `\`, NUL, `.` and `..` MUST be refused, in a probe's value as a failed
  scrape and in a placeholder's default at load (§ 42.10a).
- When neither names a file the scrape MUST fail saying so.

Every read MUST be confined to `root` by the operating system (Go's
`os.Root`), so that neither `..` nor a symbolic link can reach outside it
whatever the probe asks for. A symbolic link MAY be followed only while it
stays inside `root`; an absolute link MUST be refused. Only regular files MUST
be read: a directory, device, socket or named pipe MUST be refused before it is
read, and files MUST be opened non-blocking so a named pipe cannot hang a
scrape. The read MUST stop at the collector's response limit and fail beyond
it, counted as a limit error. A file whose size or modification time changes
while it is read MUST be read again, and the scrape MUST fail, advising an
atomic rename, if it changes a second time. A read MUST NOT hold a probe past
its `timeout`, budget (§ 3.2a) or context, even when the filesystem does not
answer. Because a read cannot be cancelled, the reads of one collector that are
still in progress after their probe has given up on them — abandoned reads —
MUST be capped, at four. A probe that finds the cap reached MUST fail at once,
without starting a read, saying the filesystem is not answering, and an
abandoned read MUST stop counting when it returns. A read whose probe is still
waiting for it MUST NOT count: probes of a filesystem that answers MUST NOT be
refused for being many, whatever their number. The reads in progress MAY
therefore pass the cap by the probes that were waiting when the filesystem
stopped answering, which `limits.max_concurrent_probes` bounds.

A successful read MUST be presented to the shared pipeline as a response with
status `200` and the headers `Content-Type`, chosen from the extension
(`.prom` as Prometheus text version 0.0.4, `.json`, `.yaml`/`.yml`, `.xml`,
`.csv`, `.html`/`.htm`) so `decoder.type: auto` picks the decoder,
`Content-Length`, and `Last-Modified`, the file's modification time. A
decoder so picked for the file the configuration names MUST be held at load
to the transform's table, as the decoders specification says. A failed
read MUST be reported in the `file` stage and follow `on_fetch_error`. A file
that does not exist, and one the exporter may not read, MUST each be named as
such.

It MUST accept these `/probe` parameters: `path`, `timeout` and
`param_<name>`. A static target using a `localfile` collector MAY set
`path` and `timeout`. Its per-request self-metrics MUST carry the file's `file://`
URL, its path escaped as a URL's path is (a space as `%20`, a `?` as `%3F`, a
`#` as `%23`), with path parameters as their placeholders, as `url`, and a
debug report's request line MUST show that URL; `READ` MUST be
`http_method`, so they are never mistaken for the per-collector series, which
carry no method.

A collector with `path`, or none, reads one file per probe. Merging files MUST
happen only as § 5.1a specifies, where each file is checked on its own and
named, never as one concatenated exposition, which would hide which file a
broken series came from and fail every file's metrics when one is malformed.

#### 5.1a Reading a directory

A `localfile` collector with `files` MUST read the directory `root` / target —
`root` when the target is left out — and every entry directly in it whose name
matches one of the patterns. Subdirectories MUST NOT be read, and a name
starting with `.` MUST match only a pattern starting with `.`. A missing
directory, or a target naming something other than a directory, MUST fail the
scrape in the `file` stage under `on_fetch_error`. There is no file to name, so
the `path` and `param_<name>` probe parameters MUST be refused with `400`, and
`request.path` in a static target at load, each saying why. A collector whose
label values hold placeholders (§ 42.10c) has those for a `param_<name>` to
fill: its probes MUST be held to the placeholders' own rule instead — a
parameter a label names accepted, for the series of every file, and any other
refused with `400` as unused — and `path` MUST stay refused.

The directory MUST be listed in batches, and the listing MUST stop after ten
times `max_files` entries, and at least 1000, whatever they are, logging a
warning with how many were listed; only the files found by then are
considered.

Matching files MUST be taken in name order, at most `max_files` of them; the
rest MUST NOT be read or looked at, and MUST be counted and logged as a warning
with how many matched and the first skipped. Every file taken MUST be read by
the rules for one file above — confined to `root`, only regular files,
non-blocking, re-read when it changes under the read — and additionally:

- Which files are read MUST be decided from their sizes, in name order, before
  any is read, so the choice does not depend on which read finishes first.
- A file larger than the response limit MUST be refused from its size, before
  it is opened.
- A file that would take the bytes read in this scrape past `max_total_bytes`
  MUST be refused in the same way; later files that fit MUST still be read.
- What `max_total_bytes` leaves after the files chosen MUST be shared among
  them as room to grow, and a file that grows past its size plus its share
  before it is read MUST fail alone, so a scrape never reads more than
  `max_total_bytes`.
- `max_age` MUST apply to each file.

The files chosen MUST be read four at a time, and answered in name order
whichever finished first.

The whole directory read MUST be one read for the cap on abandoned reads,
counted only when its probe has given up on it, and MUST end with the probe's
`timeout`, budget or context. When it ends before the read is done, the files
read by then MUST be answered, and each file still being read or not yet
reached MUST fail alone with an error saying it was not read before the
deadline, its modification time reported when it had been taken; no further
file MUST be started. Only a directory not listed in time MUST fail the probe.
An answer cut short this way MUST NOT be cached, since the cache would go on
serving the files not reached as failed. When the exporter's shutdown cut it
short, on a static target, it MUST be dropped like any static target scrape the
shutdown aborts: nothing published and no failure logged.

Each file read MUST then be decoded, transformed and validated on its own, as a
response of its own with the headers a single file gets, so its decoder follows
its extension under `decoder.type: auto`. Its series MUST be given a label
`file` with its name. A file MUST be left out, alone, when it could not be read
or was refused, when decoding, the transform or validation fails — including a
metric rule with `error_mode: fail` — when a series of it already has a `file`
label or bears one of the names below, or when one of its metrics has another
type than the same metric in a file taken before it. A left-out file MUST NOT
fail the probe: it MUST be logged as a warning with the file, the stage and the
error, and counted in the collector's self-metrics as the stage's failure
would be, and every other file's series MUST be answered. The series of a
family MUST stay one contiguous block, declared once.

The answer MUST also carry, as gauges with help text:

```text
localfile_mtime_seconds{file}   modification time, for every file whose time was read
localfile_scrape_error{file}    1 for a left-out file, 0 for every other file taken
localfile_files_skipped         the files beyond max_files
```

A file beyond `max_files` MUST NOT get a series of its own, so the `file`
label never has more than `max_files` values. `limits.max_metrics` MUST apply to the whole answer. The per-request
`url` label MUST be the directory's `file://` URL ending in `/`. Static
targets MUST read directories the same way.
