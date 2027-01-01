# Exporter Specification — Transforms

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

# 16. Python transform

Python MUST be a first-class transform type.

It is not a fallback or a separate decoder. It MUST be documented alongside
the jq/yq, XPath, CSS, CSV, regex, and Prometheus transforms.

The configured response decoder runs before the Python transform. Python
scripts MUST operate only on data already fetched by the Go exporter.

Python MUST NOT need `requests`, `httpx`, `urllib3`, `socket`, or equivalent networking libraries.

### 16.1 Python inputs

Expose a clean response context, preferably:

```python
response.status_code
response.ok
response.headers
response.header(name, default=None)
response.body
response.text
response.json()
decoder.yaml()
```

Also expose:

```python
target
collector
```

Scripts can operate directly on the raw response or decoded structures.

A script, a transform's and a pre-script, MUST also have `scrape_time`, the
time its scrape began in seconds since the epoch, as a float, the moment
the request's clock placeholders are filled from, and `last_success`, that
of the last scrape of the same collector, target, parameters and forwarded
headers that succeeded, `None` while there is none; every jq program MUST have the two as
`$scrape_time` and `$last_success`, `null` for `None`. The exporter MUST keep
the last success for the targets of a collector whose scripts or rule
expressions name it, as for a clock placeholder that reads it, and MUST NOT
for any other; a scrape that fails, one answered from the cache and a debug
probe MUST keep none. Without a clock, as in a transform run outside a
scrape, both MUST be `None` and `null`.

With `transform.state: true` a script, a transform's and a pre-script,
MUST also have `state`, a dict that holds what the last run of the same
script that ended without failing left in it, for the same collector,
static target (none for a probe), target, method, path, body, message,
parameters and forwarded headers, and is empty when there was none; a pre-script and
a transform MUST each have their own. It MUST be kept as JSON, in memory
alone. A script MUST fail when it ends with `state` bound to anything but
a dict, holding what JSON cannot carry, or of more than 65,536 bytes
written out, and what it left MUST NOT be kept. A debug probe MUST read
the state and MUST NOT change it. The exporter MUST keep at most 4,096
states, two more for each static target, and 64 MiB of them, those used last. A reload MUST keep the states of
a collector it keeps, whatever of its definition changed, and MUST drop
those of a collector it removes or that no longer sets the key, with their
count of dropped states, so a collector added again under the name starts
from an empty state; a run such a reload found under way MUST NOT leave
one. Without the key a script MUST have no such name,
and the key on a collector that runs no Python script MUST be refused at
load.

`target` MUST be the target as given, credentials included; the
documentation MUST say so, and that a script printing it or labelling with it
exposes them.

`response.headers` MUST be each header's values as a list, by canonical name.
`response.header(name)` MUST return the values of the header of that name, in
any case, joined by `, `, as jq's `$headers` has them, and `default` when the
response has none.

`data` MUST be the decoded response: `None` for `none`; the document for JSON, YAML,
graphite, NDJSON, server-sent events, logfmt, TOML, INI and InfluxDB line protocol; the rows for CSV, dicts by header or lists without one; the body as
a string for text, HTML and XML; and, for Prometheus exposition,
`{"metrics": [...]}` with a dict per series of its `name`, `type`, `help`,
`labels`, and `value` — or a histogram's `buckets` (`le`, `count`), `sum` and
`count`, or a summary's `quantiles` (`quantile`, `value`), `sum` and `count` —
and its `timestamp` in milliseconds when it has one. A histogram or summary
read without a `_sum` or a `_count` MUST have no `sum` or `count` key, and one
a pre-script leaves without the key, or with `None` for it, MUST be read back
as having none; what a pre-script leaves MUST be checked as the decoder
checks a target's (§ 14.1): duplicate bounds or quantiles MUST fail the scrape
naming the series. A histogram's `count` and the `count` of the `+Inf` entry
of its `buckets` MUST each reach the script as the target wrote it, also when
they differ, and MUST each be read back as the script left it: a `count` that
is not the `+Inf` bucket's, and a histogram left with neither, MUST be passed
on as a target's is (§ 14.1), not refused. A histogram left with no
`buckets`, no `sum` and no `count`, and a summary left with no `quantiles`,
no `sum` and no `count`, which the decoder never reads from a target and a
misspelled key leaves, MUST fail the scrape, naming the series, the keys
such a series has and the keys it has; it MUST NOT be exported as a TYPE
line without a sample. NaN and the infinities
MUST reach a script as Python floats, and MUST come back as floats, in a
pre-script's `data` and in `metric(...)`, although JSON, which the exporter
and its workers exchange, has no form for them. The numbers of a worker's
answer MUST be read as the JSON decoder reads a response's, integers of any
length as integers, so an ID above 2^53 that a pre-script passes through keeps
every digit rather than being rounded to a float64.

### 16.2 Metric API

Expose a simple Python API such as:

```python
metric(
    name="server_cpu",
    type="gauge",
    value=72,
    labels={"server": "web01"}
)
```

Also provide useful helpers where appropriate:

```python
log(...)
fail(...)
```

The Python API MUST ultimately produce the same internal `MetricSet` as every other decoder.
`metric(...)` MUST take a value as the other transforms do — a number, a
numeric string, a boolean as 1 or 0 — and a number of another kind that
gives its float, as a `Decimal` or a `Fraction` does, and refuse anything
else naming the metric, a whole number too large for a float among it, as a
`ValueError` of the script's line; a timestamp MUST be milliseconds, a float
cut to whole milliseconds, and a non-finite one, or one beyond an int64 of
milliseconds, refused. A timestamp given to `metric(...)` as a `datetime`
with a time zone MUST be its moment, one without a zone MUST be refused,
and a number from 10^9 to under 10^11, which reads as seconds, MUST be
refused saying so. A label value of `bytes` MUST be their text as UTF-8,
what is not UTF-8 replaced. A series a script gave no help MUST have the
first help the script gave a series of its name. What a script leaves in
`data` or in `metrics` that JSON has no form for MUST fail the script in one
line naming its kind, without the frames of the worker's own modules, and
the worker MUST serve the next script. A
metric a script appends to `metrics` itself MUST be read the same way: its
value and timestamp as `metric(...)` reads them, `None` and a timestamp that
reads as seconds refused, its label values written as label text, a float by
its value (`1.0` is `1`), with `None` leaving the label off, and a missing
type `gauge`. A label a script gives as the empty string — to `metric(...)`,
in an entry it appends, or on a series a pre-script leaves a `prometheus`
transform — MUST be left off its series, as `None` is and as an expression
label with an empty value is (§ 18.1). It MUST be left off where the
script's answer is read, so that the rules of a `prometheus` transform,
`truncate`, the check for duplicate series, the text exposition and OTLP all
see the series without it: the rule is about the value the script gave. A
label a target's own exposition writes with an empty value is left off by
the decoder, with a pre-script or without one (§ 14.1), so a pre-script
that leaves `data` as it got it MUST change nothing of what the collector
answers but what `data` does not hold: exemplars, units, and that a family is
an OpenMetrics `info` or `stateset`. `buckets` or `quantiles` a pre-script
leaves that are not a list, `None` aside, MUST fail it. A name, type or help that is not a string (`None` for the type
or the help being none given), labels that are not a mapping, and an entry of
`metrics` that is not a mapping MUST fail the scrape with a message naming the
metric and the argument, whether given to `metric(...)` or appended; the
message MUST NOT be the JSON decoder's error about the exporter's own types.

A metric is flat: its name, type, value, help and timestamp are one value
each, and its labels a mapping of one value each. A list or a dict where one
value belongs — given to `metric(...)`, or in an entry appended to `metrics`,
or as such an entry — MUST fail the scrape as a script's failure (§ 16.7),
with a message that names the metric where it has a name, the part of it,
and what stands there by its kind and the number of its items, as a value is
named elsewhere (§ 18.1): `metric "m" help an array of 3 items is not a
string`, `metric "m" label "l" is an array of 3 values, not a single value;
select one, or join them with join(",")` for an entry, `metric 'm' help a
list of 3 items is not a string` from `metric(...)`. The message MUST be the
same whatever the list or the dict holds and however deep it nests, a list
that holds itself included: it MUST NOT be written out in the message, and
the failure MUST NOT be the interpreter's `RecursionError` or a traceback of
the worker's own frames. A key of an entry that no metric has MUST NOT be
read, whatever it holds.

A series typed `histogram` MUST have buckets and one typed `summary`
quantiles, and a series with either MUST have that type; a `prometheus` rule
MUST NOT give a histogram or summary another type, nor another series one of
theirs. A count of observations MUST be refused outside 0 to 2^64-1.

A pre-script of a transform reading HTML or XML (`css`, `xpath`) MUST leave
`data` a string, which is parsed again; anything else MUST fail the scrape
naming what the script left and that a `jq` or `yq` transform reads structured
data.

A pre-script of a `prometheus` transform MUST receive the series as
`{"metrics": [...]}`, as a Python transform does, and what it leaves MUST be
read back into series for the rules, anything not of that shape refused naming
the series. A series' `help` or `type` that is neither a string nor `None`,
and `labels` that are neither a mapping nor `None`, MUST fail the scrape as
a script's failure (§ 16.7), with a message naming the series, the key, what
stands there by its kind and the number of its items (§ 18.1) and what
belongs there: `data["metrics"][0]: up help 5 is not a string`,
`... up labels are an array of 1 item, not a mapping of label names to
values`. They MUST NOT be read as none given, which exported the series
without its help, untyped, or without its labels, as another series than
the script meant. `None` for one of the three MUST be none given, as the key
left out is, and of several the first MUST be reported, in the order type,
help, labels. A type that is a string and no metric type MUST be read as
written and refused by validation, as a rule's is. A label value a
pre-script left in a CSV row MUST be written as
label text, `None` leaving the label off.

What a script prints MUST be kept to its first 4 KiB, logged at debug level,
and counted against `limits.max_output_bytes` only as far as that. A script
MUST have `log(message, level="info")`, which writes the message, as text,
as a line of the exporter's log of its own at the level, `debug`, `info`,
`warning` or `error`, with the collector and the target as the logs show
one, in the order of the calls and
apart from what was printed; another level MUST fail the script. A run's
first 20 lines MUST be written, each by its first 1,024 characters and how
many more it had, whatever the script printed, and how many more lines
there were said in a line at `warning`. What a script logged before it
failed MUST be written so too, with its failure, and the last 1,024
characters of what it printed before it, with how many more came before
them and with what reads as a credential masked, as `printed` in the line
the failure is logged in and no line of its own, so that it is written
once and then as sparingly as the failure is while it repeats, where the
failure's line has the room for it under `limits.max_output_bytes`, and
what it logged alone where the line has the room for that only; the
failure MUST be what it is without them, and never cut for them.

`response.ok` MUST be whether the status is a success, an HTTP status of
200 to 299 or a `grpc` call's `0`, and `None` for an answer without a
status.

A script and a pre-script MUST have the value-parsing helpers of § 17,
`parse_bytes`, `parse_duration`, `parse_time`, `parse_percent` and
`parse_quantity`, as functions of one argument among the names they are
given, as `metric` and `fail` are. Each MUST give the same number as the jq
function of its name for every input, a `float`, or an `int` or a `float`
given to `parse_bytes`, `parse_duration` or `parse_quantity` back unchanged (a `bool` being no number), and MUST raise a
`ValueError` with exactly the jq function's message where that fails on
text, and a `TypeError` saying what the helper reads where it fails on
anything else. The exception MUST fail the script as any other does (§
16.7), the helper's own frames, which are the worker's, left out of the
traceback.

### 16.3 Python library model

Only a small curated set of third-party libraries should be bundled with the exporter.

The project MUST document supported versions and imports.

#### Always available: Python standard library

At minimum:

```text
base64
collections
csv
datetime
decimal
functools
hashlib
itertools
json
math
re
statistics
string
time
urllib.parse
xml.etree.ElementTree
```

The standard library MAY be broader than this list, subject to security constraints.

#### Bundled third-party libraries

Initial recommended set:

| Package | Import | Purpose |
|---|---|---|
| lxml | `lxml` | XML parsing, HTML parsing (`lxml.html`) and XPath |
| PyYAML | `yaml` | YAML parsing |
| python-dateutil | `dateutil` | Date/time parsing |

Do NOT bundle networking clients merely for Python convenience.

BeautifulSoup (`beautifulsoup4`) MUST NOT be bundled. `lxml.html` does its job,
and it could not run in the sandbox anyway: it imports `logging`, which imports
the blocked `threading` module. A collector that declares `beautifulsoup4` or
`bs4` MUST fail validation with a message that points to `lxml.html`.

Initially do NOT bundle general-purpose data science packages such as `pandas`, `numpy`, or `scipy` unless a concrete project requirement is later established.

### 16.4 `libraries`

The collector configuration MUST allow Python scripts to declare third-party dependencies.

Syntax:

```yaml
transform:
  type: python
  libraries:
    - lxml
    - PyYAML
  script: |
    import lxml.html
    from lxml import etree
    import yaml
```

These declarations are metadata/validation, not an instruction to perform `pip install` during a scrape. The declared libraries are also imported when a worker starts (§ 16.7), so their import time is not counted against `script_timeout`.

The exporter MUST validate that declared libraries are from the supported bundled set.

The exporter SHOULD fail collector configuration validation for unsupported libraries.

### 16.5 Python network/process restrictions

Python scripts MUST NOT have direct access to:

- outbound network sockets
- arbitrary process creation
- shell execution
- package installation
- arbitrary subprocesses
- unrestricted filesystem access

At minimum, prohibit/restrict:

```text
subprocess
os.system
socket
ctypes
multiprocessing
threading
```

The exact sandboxing mechanism is an implementation decision. Trusted collector configuration may permit a broader runtime than untrusted configuration, but the default should be conservative.

The worker's sandbox:

- MUST start the interpreter without writing bytecode caches (`-B`), as the
  script check does. Where a module's cache is missing or stale and its
  directory writable, the importer would otherwise write one through the
  replaced `_io.FileIO` below, whose refusal it does not expect, and the
  import would fail.
- MUST refuse importing, from anywhere, `socket`, `ssl`, `subprocess`,
  `ctypes`, `multiprocessing`, `threading`, `mmap`, `pty`, `pathlib`, `shutil`,
  `tempfile`, `urllib.request`, `urllib.error` and `urllib.robotparser`, and
  the C modules beneath them (`_socket`, `_ssl`, `_posixsubprocess`,
  `_ctypes`, `_multiprocessing`), and MUST remove them from `sys.modules`, so a
  module a declared library loaded is not reachable there.
- MUST refuse a script importing, itself, `posix`, `_io`, `_thread`, `select`,
  `selectors`, `fcntl`, `termios` and `importlib`, whose `import_module` would
  go around the import guard. The standard library may still import them, so
  modules such as `dataclasses` keep working. `posix` MUST also be removed from
  `sys.modules`.
- MUST replace `open`, `io.open`, `io.FileIO`, `_io.FileIO` and the `os`
  functions that start processes, open, list, change or remove files, or read,
  write, duplicate or close descriptors. `_io.open`, which the importer reads
  module source and bytecode with, MUST only open `.py` and `.pyc` files, for
  reading. All of them MUST still open time zone data for reading: files
  whose resolved path is under a directory of `zoneinfo.TZPATH` or the usual
  system zone directories, `python-dateutil`'s bundled zoneinfo or the
  `tzdata` package, and `/etc/localtime`, so named zones work; any other
  file, a path leaving those directories by `..` or a symlink included, MUST
  be refused. The image MUST ship the system's zone data. `zoneinfo` MUST
  be importable by a script on every supported Python: from 3.12 it loads
  `sysconfig`, which imports the blocked `threading`, so the worker MUST
  import `zoneinfo` before installing the sandbox and MUST then drop
  `sysconfig`'s reference to `threading`, so the blocked module is not left
  reachable through it.
- MUST import `tokenize` before installing the sandbox and MUST make the
  `open` it reads files with (`tokenize._builtin_open`) open only what
  `_io.open` does: `.py` and `.pyc` files and time zone data, for reading.
  A traceback reads a library frame's source line through `linecache` and
  `tokenize.open`, and that line MUST be shown on every supported Python;
  Python 3.13 imports `tokenize` only when `linecache` first reads a file,
  after the sandbox, where the read is refused. `tokenize.open` and
  `linecache` MUST NOT read any other file for a script.
- MUST start the worker with none of the exporter's environment but `PATH`,
  `LD_LIBRARY_PATH`, `TZ`, `LANG`, `LANGUAGE`, the `LC_` variables,
  `MALLOC_ARENA_MAX` and, on Windows, `SYSTEMROOT`, so a secret given to the
  exporter in a variable is not in a script's `os.environ`. A value a script
  needs MUST come through the collector's configuration.
- MUST run on the image's Python, 3.12, the supported one; the test suite
  MUST also run the sandbox, a library's traceback and how a script's error
  is cut on Python 3.13 where it is installed, and say where it is not.

A sandbox inside the interpreter guards against a script doing by mistake what
it should not; it is not a boundary against a script written to escape it,
since Python leaves too many ways to reach the objects it replaces. The
collector configuration MUST be trusted as the exporter's own code is, and the
container — a non-root user, a read-only root file system, and network policy —
is the boundary.

### 16.6 Python execution controls

Support configurable/default:

- Execution timeout
- Maximum output/metric count
- Memory/resource limits where technically feasible
- Error reporting with collector and script context

### 16.7 Python workers

Scripts MUST run in long-lived worker interpreters, not in a new process per
scrape: starting CPython and importing a library costs far more than running a
typical script.

- A worker MUST only run the scripts of one collector. Workers MUST be pooled
  per interpreter path, collector, declared libraries, output limit and script
  text, so no collector can see or disturb another's module state, and a
  reloaded script gets new workers.
- Each run MUST get fresh globals holding the names scripts have always had
  (`data`, `response`, `target`, `collector`, `metric`, `fail`, `Response`,
  `metrics`, `json`, `sys`, `os`, `io`, `contextlib`, `builtins`).
- Requests and answers MUST travel on dedicated descriptors (3 and 4), one JSON
  document per line, never on stdin or stdout, so a script that prints or reads
  stdin cannot corrupt the protocol. A script's stdout and stderr MUST be
  captured per run.
- The sandbox (§ 16.5) MUST be installed once per worker, after the declared
  libraries (§ 16.4) are imported and before any script runs. Declared libraries
  MUST be imported at start-up, so their import time is not the script's, and so
  a library that itself imports a module the sandbox blocks still loads.
- The response's body MUST be sent to a worker once: `response.text`,
  `response.body` and, where the script's `data` is the body as text, `data`
  MUST be one string in the worker, not a copy each in the request.
- The csv decoder's rows by header MUST be sent to a worker as the header's
  columns once and each row's cells, as long as the body, and the worker MUST
  make of them the list a script reads, a dict of every column the header
  names to its cell, `""` for a cell the row is short of; they MUST NOT be
  sent as that list written out, which is as long as the header times the
  rows. A request MUST be no longer than 32 times the response limit and
  `limits.max_output_bytes` together, and the script, and one longer MUST be
  refused while it is written, before it is written to its end and before
  any worker reads it, failing the transform or the pre-script with `python
  transform did not run: the response and the data decoded from it come to
  more than N bytes written out for the worker, ...`.
- The hand-over MUST NOT show in what a script is given, nor in what its
  answer is read as, however the lines are written and read. A request MUST
  carry `data` as the decoder made it: an object's keys in the order of their
  bytes, which is the order a script iterates a dict in, a float that is whole
  (`1.0`) as a whole number, a number the `json` decoder kept as text as text,
  and a byte that is not UTF-8 as U+FFFD. The bytes of a JSON response MUST
  NOT be handed to a worker in place of the decoded document, which a script
  would read as another: its keys in the target's order, `1.0` as a float,
  `1e400` as `inf`. A worker's answer MUST be the line it is when every value
  of it is walked for NaN and the infinities; a worker MAY write without that
  walk an answer of dicts, lists, tuples, strings, booleans, `None` and finite
  numbers, each of exactly that type, nested no deeper than half the
  interpreter's recursion limit less ten, and a transform's no deeper than
  its metrics' label values, and MUST walk any other it writes, so that
  `limits.max_output_bytes` bounds what it bounded. An answer MUST be read
  into the series, the
  data or the error it holds whichever way it is read: an entry of `metrics`
  that is not what `metric(...)` appends MUST be checked as § 16.2 says, a
  metric past `limits.max_metrics` MUST be refused before one that is wrong,
  and a line that is no answer MUST fail the run.
- The hand-over MUST NOT bound how deep `data` nests: a response that
  decodes MUST reach its script, and what a pre-script leaves in `data` MUST
  be read back, nested as deep as a decoder makes a value, whichever Python
  runs the script. That depth MUST be stated once, with the decoders — it is
  the one limit of them all, the 10,000 levels of a JSON document (§ 9), to
  which a YAML document is held as well (§ 10) — and whatever writes a
  request, reads an answer or runs in a worker MUST take it from there,
  counting the object its own line puts around `data` apart, so that no two
  of them are equal only by having been written alike. A worker's
  interpreter bounds how deep its `json` module
  follows a document: by the recursion limit, 1000, up to Python 3.11; from
  3.12 by a limit of its own on nested calls in C, 10,000 in a release build
  on Linux, which no script changes; from 3.14 by what the stack holds. Where
  `json` refuses a request, or what a pre-script left in `data`, for its
  depth, the worker MUST read or write it without a call for each level, into
  the value and the line `json` makes of what it does not refuse, and MUST
  NOT raise the interpreter's recursion limit to do so, which trades the
  error for the end of the interpreter. Every other request and answer MUST
  be read and written as it was. `data` a pre-script leaves nested deeper
  than a decoder makes a value, or holding itself, MUST fail the run as the
  script's failure, saying how deep `data` may nest; the worker MUST outlive
  it, as it does the deepest it carries. What a transform appends to
  `metrics` is not a response's and is not carried: a metric is flat
  (§ 16.2), and nothing is read of what is nested inside a list or a dict
  that stands where a metric has one value, or under a key no metric has.
  Metrics that the walk and `json` cannot follow for what a script nested in
  them, however deep or holding itself, MUST therefore be written without
  it, each item of such a list or dict as `null`, so that the entry is read,
  and refused or taken, as it is where the worker writes all of it; every
  other answer MUST be the line it was. The worker MUST outlive it and MUST
  NOT raise the recursion limit for it either, and MUST NOT look through a
  transform's answer level after level for what a script nested in it, which
  for a list holding itself twice is twice as much at each.
- A list or a dict that is in an answer more than once has no JSON form but
  its copy: it MUST be written each time it is met, so that `x = [1, 2];
  data = [x, x]` is read back as two lists. What an answer is written as can
  therefore be many times what its script built — lists that each hold the
  next twice, forty of them, are forty lists and 2^40 numbers written — and
  has no end where a list or a dict holds itself. A worker MUST NOT go
  through such an answer as it is written: whatever it does with an answer
  that holds a list or a dict more than once, or in itself, MUST take time
  and memory in proportion to what the script built, each list and dict gone
  through once however often it is there, or to `limits.max_output_bytes`,
  and to neither the depth of the answer nor the length it is written in.
  `data` that holds a list or a dict in itself MUST fail the run as the
  script's failure, with the message of `data` nested too deep, found where
  a walk that knows the lists and dicts it is inside of comes back to one of
  them, and so at the same cost whether it holds itself once or twice.
  `data` that holds a list or a dict more than once and cannot be written
  within `limits.max_output_bytes` whatever its values are — a byte for each
  value, a string's and a key's length for each — MUST fail the run as the
  script's failure, `python pre-script failed: OverflowError: what the
  script left in data is longer than limits.max_output_bytes (N bytes)
  written out, a list or a dict that is there more than once being written
  each time; leave less there, or raise limits.max_output_bytes`, without
  being written or copied out. A transform's `metrics` that hold such a list
  or dict MUST be written without what no metric has, as those the walk
  cannot follow are, an entry that is there many times made once; and where
  they are longer than the limit even so, the run MUST fail the same way,
  `... left in metrics ...`. The worker MUST outlive each of these. An
  answer that holds no list or dict twice MUST NOT be measured by the
  worker: it MUST be written as it was whatever its length, the walk that
  looks through it only counting its values, and one longer than
  `limits.max_output_bytes` MUST end as it did, with the output limit's
  error and its worker. An answer written before MUST be the line it was.
- A string that an answer holds many times is written each time too: a
  text of 100,000 characters that is the item of a list 5,000 times, the
  value of every key of a dict, or a label of every metric, is 500 MB
  written from 100 kB the script made. A worker MUST NOT make or write such
  an answer for the exporter to refuse. The walk that goes through an
  answer before it is written MUST add up the lengths of its strings, each
  as often as it is met and as long as it is, in characters: a string is
  written at least that long, whatever its characters are escaped as. Where
  the sum is more than `limits.max_output_bytes`, `data` and `metrics` MUST
  fail the run as the script's failure with the `OverflowError` of an
  answer that holds a list too often, to the letter, naming `data` or
  `metrics`, before any of it is written, and the worker MUST outlive it:
  whether the answer is plain, has a value that is no JSON beside the
  strings, or is nested deeper than the worker's own walk follows. The sum
  MUST be of what would be written: where a transform's `metrics` are
  written without what no metric has, what is left out MUST NOT count. It
  is of the strings that are values, of exactly the type `str`, and of the
  keys the next rule counts; numbers and punctuation MUST NOT count, so
  that the sum is never more than the answer is long and no answer the
  exporter would take is refused. An answer whose strings and counted keys
  are within the limit and which is longer than it written out — the sum
  exactly at the limit, or numbers alone — MUST end as it did, written,
  with the output limit's error and its worker; an answer of exactly
  `limits.max_output_bytes` MUST be taken; and an answer within the limit
  MUST be the line it was, byte for byte. An answer that is no script's
  `data` or `metrics` is not measured so: the worker's own word MUST be
  written as it is, and a script's error as the rule on it below says,
  never longer than the limit. Counting the strings MUST add no second walk
  of an answer: the cost is one addition for each string the walk meets.
- A key is written each time its dict is: a text of 100,000 characters
  that is the one key of each of 5,000 rows, or the name of a label of
  5,000 metrics, is 500 MB written from 100 kB the script made, and a
  worker MUST NOT make or write that either. But the walk MUST NOT add up
  the keys of every dict of every answer, which costs an answer half again
  of the look through it: the look at keys MUST cost an answer within the
  limit — metrics as `metric()` makes them, rows of short keys, and either
  where one dict the look passes has keys unlike the rest, many of them or
  one long one — no more than a twentieth of the calls the worker made for
  it before, and one the worker copies before it writes it no more than a
  tenth. The walk MUST look at the keys of a few dicts, chosen by where
  they stand in the answer. In an answer it writes as it is: of each level
  that has four values or more, and another level below it, the fourth
  value and every 61st after it, where that is a dict, a level being the
  values of the lists and dicts of the level above and the answer the
  first. In an answer it copies: of the dicts its copy is made of, in the
  order the copy finished them, a dict after the dicts inside it and the
  answer itself last, the fourth and every 61st after it. The lengths of
  the keys looked at MUST be taken as often as the level has values, or the
  copy dicts, for each one looked at: 4 times in a level of four values, 64
  times in one of 64, about 61 times in a long one, and never 61 times for
  a dict that stands among fewer values. Where the look found keys that are
  strings, and the keys taken so and the sum of the strings are together
  more than `limits.max_output_bytes`, or within 64 characters of it —
  which stand for the keys of the levels of fewer than four values, the
  answer's own among them — the worker MUST add up the keys of all the
  answer's dicts, each as often as it is written, and the answer MUST fail
  as one whose strings are too long does, with the same `OverflowError`,
  exactly when its keys and its strings are together more than the limit.
  That sum MUST be made once for an answer, MUST NOT go through the answer
  again a value at a time, MUST NOT add up again the keys of the dicts
  already looked at, and MUST stop where it is past the limit; an answer
  whose keys, taken so, are not that near the limit MUST NOT cost it. What
  writes an answer nested deeper than the worker's copy follows MUST add
  each key as it writes it. A key counts when it is a string, of the type
  `str` or of a class made of it, as long as it is in characters, whatever
  a class of the script's own says of its length, in all three; a key that
  is a number, a boolean or `None` MUST NOT count. The look MUST run
  nothing of the script's, and MUST NOT fail an answer the worker would
  have written: it MUST take a value for a dict and a key for a string by
  its type, not by what it answers when asked for its class. A mapping the
  copy has always gone through by its `items()` — a `weakref.proxy` of a
  dict, an object that gives the class of what it stands for as its own —
  and a dict with a key that is a number whose class says it is `str`, or
  raises when it is asked, MUST be written wherever they stand in the
  answer. The answer's own keys are among those counted: `ok`, `log`,
  `data` or `metrics`, and those the worker writes for each metric. So an
  answer whose keys and strings are exactly the limit MUST end as it did,
  with the output limit's error and its worker, and one character more MUST
  be the script's failure where the look passes its keys; and an answer in
  which the dicts looked at do not say its keys are long MAY be written and
  refused by the exporter, as before. That is one whose long keys are only
  where the look does not pass — the first three values of a level, a level
  of fewer than four values, the values between one looked at and the 61st
  after it (of rows of exactly 61 values, every value but the fourth of
  each row), the first three dicts of a copy — and one whose long keys are
  in so few of the dicts it does pass that, taken for the values around
  them, they stay within the limit. The same answer MUST end the same way
  each time: the look MUST NOT go by chance or by where a value lies in
  memory, and MUST NOT tell the dicts of a copy apart by their addresses,
  which one made for the copy and let go of gives to the next.
- A worker MUST say, with a line of its own before it runs the script, that
  it has read and parsed the request. `limits.script_timeout` MUST bound the
  run of a script from that line on: not the start of the interpreter, which
  has its own budget of 10 seconds, and not handing the worker the request,
  which MUST be bounded by the probe's deadline, and by 30 seconds where that
  is later or there is none. A script that overruns MUST fail the run with a
  timeout error naming the limit, and its worker MUST be killed. A worker
  pool MAY be told a least time to give every script whatever its limit,
  which the tests set on the pools they run scripts in (§ 34); the exporter
  MUST NOT set one, so that the limit is what the collector configures. The
  same holds for the start's budget: a pool MAY be told another, which the
  tests do, and the exporter MUST NOT, so that its start has the 10 seconds.
- A start that fails MUST say what was true of the interpreter when it
  failed, found out before the interpreter is stopped. One that had exited
  MUST be said to have exited, with the end of what it wrote to stderr, read
  once the process has been waited for. One still running when the budget
  ran out MUST be said to have been running and not ready, and that this is
  no crash but a busy machine or a slow import, with what it had written to
  stderr until then; it MUST NOT be said to have exited. One whose first
  answer is not that it is ready MUST be said to have answered that, the
  answer shown as a value is quoted in any error (§ 18.1), and what
  `--python.path` must name. What a running interpreter had written to
  stderr depends on when it was stopped, so the failure MUST be recognised
  without it (§ 25.1). Of what an interpreter wrote to stderr, at a start or
  when it died in a run, an error MUST show the last 1,500 bytes, from a
  character's start, after `... ` when it wrote more, so that the error is
  within the bound of every failure (§ 6) with where the interpreter said
  why it stopped, and with the hint about `limits.max_script_memory` that
  follows it, whole; stderr within that MUST be in the error as it was.
- A run that the probe's or scrape's deadline ends before
  `limits.script_timeout` does MUST be stopped the same way and MUST NOT be
  reported as a timeout of the script: its error MUST say that the probe's
  time ran out, how long the script had run and the `script_timeout` it had
  not reached, or that the script never ran when the deadline came while the
  request was handed over; it MUST be counted as a run of outcome `deadline`
  and a worker stopped for the reason `deadline` (§ 22.1a).
- A worker of the pool that died while idle MUST NOT fail a scrape. An idle
  worker whose process has ended MUST be found so when it is taken from the
  pool, stopped, counted with the reason `crash`, and replaced by the next
  idle worker or a new one. A worker from the pool that turns out dead before
  it said it has the request, when nothing of the script has run, MUST be
  replaced the same way and the request given to another; a worker just
  started that dies, or one that dies after it took the request, fails the
  run.
- A script error, including `SystemExit`, MUST fail that run with the Python
  error and leave the worker in service. The error MUST be the traceback of
  the script's own frames, the five innermost, so the failing line is always
  among them, each with its line of the script (`File "<collector-python>",
  line N, in f`), then the exception; the worker's own frames, those of the
  exporter's `metric` and `fail` included, MUST NOT appear, and a chained
  exception MUST be trimmed alike. A worker that exits, crashes, or writes
  an answer longer than `limits.max_output_bytes` MUST be discarded, and the next
  scrape MUST start another.
- A script's error of 1,500 bytes or fewer MUST be in the transform's error
  whole, as it was. A longer one — a message as long as the data, a source
  line of kilobytes, a chain of exceptions raised from one another, each
  written out — MUST be shown by what says most, in an error within the
  bound of every failure (§ 6) that is not cut again: each line by its first
  200 bytes and its length; from the exception's own line on, which is the
  first line after the last frame that is not indented, the lines that fit
  in 750 bytes, or in 1,500 where the text has no frame, and then how many
  lines that part had (`... (4001 lines)`) when some were left out; and
  before it the last lines that fit in what is left of the 1,500 bytes,
  after how many lines stood before the exception's own (`... (3613
  lines)`) when some were left out. Which lines are shown MUST be decided
  by their lengths with the mark in place of every length measured, and
  the failure MUST be recognised (§ 25.1) by the text with those marks, so
  that the same failure of a longer message, or of a longer chain that ends
  alike, is shown by the same lines and is one failure. The traceback is
  the text the interpreter's `traceback` module writes, and the lines of
  position markers it draws under a source line (`~~~~^^^^`), which Python
  3.13 draws under more lines than 3.12, MUST count as lines like any other:
  a release that draws more MAY show fewer frames of the same failure.
- A script's error MUST NOT be output over the limit, whatever its length:
  an exception whose text is longer than `limits.max_output_bytes` — a
  message as long as the response, a `KeyError` of a large key, a
  `SyntaxError` on a long line, exceptions raised from one another — MUST
  fail the run with the error the rule above makes of the whole traceback,
  recognised as that is, MUST be counted as a script's failure (the outcome
  `script_error`, § 22.1a) and MUST leave the worker in service. A worker
  MUST NOT write an error's line longer than the limit. An error of 16,384
  characters or fewer whose line is within the limit MUST be written whole,
  the line it was. Any other the worker MUST cut itself, by the rule above
  to the byte — the text trimmed of the space around it as the exporter
  trims it, its lines told by line feeds alone, lengths in bytes of UTF-8
  with half a surrogate pair as U+FFFD and the two halves of one as their
  character, as the exporter reads them — and MUST write as `shown` in place
  of `error`: the text in parts, each a string or a number that was
  measured (a line's length, how many lines a part had), which the exporter
  MUST write in its place and MUST leave out of what the failure is
  recognised by. The exporter MUST NOT make of `shown` more than it shows
  of an error: parts that come to more than 1,689 bytes — the longest the
  rule above shows, 1,500 bytes of lines, how many lines were left out
  before them and after, and nine numbers of nineteen digits — are no
  worker's, and MUST be shown as the text of an error of that length is; a
  part that is neither a string nor a number MUST be passed over.
  What is shown of an error is within 16 KiB however it is
  written, so an error that reached the exporter whole under a limit MUST
  still be reported as it was under that limit. Where the limit holds
  neither the whole error nor what is shown of it, the error MUST be what
  fits: what the rule above shows in half its 1,500 bytes, and half again
  down to none, which leaves out frames and lines of the message and keeps
  the exception's own line by its first 200 bytes; and where that line
  does not fit either, as many of its first characters as do. The
  `MemoryError` that names `limits.max_script_memory` MUST be written the
  same way. To cut an
  error a worker MUST NOT join, copy or encode it whole, one with halves of
  surrogate pairs in it no more than another: it MUST look at the
  pieces the traceback module hands out one at a time, those shorter than
  64 KiB joined until they come to that much, less than 128 KiB together,
  so that a message is held no more often
  than that module makes it. A worker MUST answer that the script failed
  whatever making the line of its error raises — a `MemoryError` where
  `limits.max_script_memory` does not hold the copy the traceback module
  makes of a message, an exception of a class that cannot be asked for its
  name: the error MUST then be `T: (the text of this error could not be
  written: F)`, T the type of the script's exception as a traceback names
  it, by its first 80 characters, or `an exception` where the type gives no
  name, and F the type of what was raised; under a limit too small for
  that, as many of its first characters as fit. Nothing of the answer MUST
  have been written before, what the attempt held MUST be let go of before
  that answer is made, the run MUST be counted as a script's failure and
  the worker MUST stay in service. A worker MUST NOT make ready at its
  start what cuts an error: it MUST do so when an error first needs to be
  cut, and an attempt that fails MUST leave it to be made for the next. An
  answer that is no error MUST end as it did:
  `metrics` or `data` longer than the limit with the output limit's error
  and their worker, or with the worker's own refusal.
- `limits.max_output_bytes`, a size (§ 5.0a), bounds the one line a worker
  answers a request with, without its line break; left out or `0` it MUST be
  1 MiB. Set, it MUST be at least 38 bytes, and a configuration that sets
  less MUST be refused when it loads — at startup, by `--dry-run` and on a
  reload, in a collector file as in the configuration — whatever the
  collector is, with a script, with a pre-script or with neither, since the
  key bounds nothing else: `collector "c" limits.max_output_bytes is 26, and
  a Python script that emits no metric answers in 38 bytes, so no
  transform's script could answer within it; set at least 38, or leave it
  out, or 0, for the default, 1MiB`, naming the collector, the key, the
  bytes the value comes to however it is written, the least and the
  default. 38 bytes is the least limit under
  which a worker starts and a script of either kind that has nothing to say
  answers, taken of a script that prints nothing, what a script prints being
  in its answer: the line a worker is ready with is 27 bytes, so under 27
  none starts and every scrape fails as a start that failed; the line it
  takes a request with is 17; a pre-script's answer is 34 bytes at its
  shortest, with a number of one digit left in `data`, 35 with `{}`, `[]` or
  `""` and 37 with `None`; and a transform's script that emits no metric
  answers in 38, `{"ok": true, "log": "", "metrics": []}`. The least is
  one, of the key: a limit of 34 to 37 bytes, under which a pre-script that
  leaves no more than that in `data` could have answered and no transform's
  script could, MUST be refused with the rest. A smaller limit once loaded,
  passed `--dry-run` and failed every scrape of a collector whose transform
  is a script, as output over the limit or as a start that failed. The
  least MUST be a constant beside the worker, worked out from those lines
  as the launcher writes them, and a test MUST hold it to the launcher: a
  real worker MUST answer with exactly those lines and MUST start and
  answer both kinds of script under the least, and a transform's script
  MUST fail as output over the limit under a byte less; and a stand-in that
  writes the same
  lines MUST be read under the least and refused under a byte less, the
  exporter measuring a line as the constant counts it. The loader holds the
  least and the worker and the pool MUST NOT: a worker MUST run under
  whatever limit it is given, cutting a script's error to it (above). The
  schemas MUST refuse a number from 1 to 37 at the key and take 0, and a
  size written as text that comes to that many bytes (§ 24.3).
- `limits.max_script_memory`, a size, MUST bound each of the collector's
  workers' address space (`RLIMIT_AS`), set after the declared libraries are
  imported. A script that needs more MUST fail the run with a `MemoryError`
  naming the limit and leave the worker in service. Under a limit that the
  interpreter's address space is already past when the limit would be set,
  the limit MUST NOT be set and every run MUST fail saying that the limit
  is less than what the interpreter holds, how much that is, and a limit
  to set, with the worker left in service. A limit that is not more than
  the interpreter that checks the scripts holds itself MUST be refused when
  the configuration loads, once for a collector, saying the same. A debug
  probe's report MUST say, among its logs, the most address space the
  worker that ran a script has had, and the limit. It MUST be at least 32MiB
  or `0`, the default, for none; a smaller one MUST be refused at load. A
  different limit MUST mean a different pool of workers. What counts against
  the limit is the interpreter, the preloaded libraries and what the script
  allocates, and nothing the worker reserves without using: a worker MUST be
  started with `MALLOC_ARENA_MAX=1` added to the exporter's environment, so
  that glibc does not reserve a second arena of 64 MiB for the thread that
  watches the worker's parent, unless the exporter's environment sets that
  variable, whose value MUST then be passed on unchanged. The variable MUST
  be set on every system, since those it means nothing to ignore it.
- `--python.max-workers` MUST bound the workers alive at once, starting, busy
  or idle, of every collector together. A run that finds no idle worker for its
  script while the limit is reached MUST stop the idle worker unused for
  longest, of any script, counting it with the reason `evicted`, and start its
  own; when every worker is busy it MUST wait in line for one within its own
  deadline and otherwise fail naming the flag, each worker that frees letting
  the first waiter through, and a waiter giving up passing its turn on. A
  worker that dies mid-run under `limits.max_script_memory` MUST say so in
  its error, since a C library out of memory can end the interpreter rather
  than raise `MemoryError`. `0`, the default, MUST leave the workers
  bounded only per pool; a negative value MUST be a command-line error.
- A healthy worker MUST be reused at most 1000 times; at most
  `--python.max-idle-workers` idle workers, 1 by default, MUST be kept per
  pool, a worker whose run ends with that many idle already being stopped with
  the reason `surplus`, and an idle worker unused for longer than
  `--python.idle-timeout`, 2 minutes by default, MUST be stopped with the
  reason `idle`. `--python.max-idle-workers=0` MUST keep no worker idle, each
  stopping when its run ends, and MUST NOT limit how many runs of a script run
  at once; a worker so stopped MUST free its place under
  `--python.max-workers` for a run waiting for one. A negative
  `--python.max-idle-workers` and an `--python.idle-timeout` under 1 second
  MUST be command-line errors (exit 2); neither has an upper bound. The
  default timeout is twice a scrape interval of a minute, so a collector
  scraped every minute or more often keeps its worker warm through a late or
  a missed scrape. Idle workers MUST be checked against the timeout on a
  timer, every minute or every half the timeout when that is shorter, and not
  only when a worker is next asked for, so a collector that is no longer
  scraped does not keep its interpreters.
- A reload that removes or changes a collector's script MUST stop that script's
  idle workers at once and each busy one when its run finishes, counting them
  with the stop reason `reload`; workers of scripts the reload keeps MUST be
  left alone. The workers of a collector a reload removed MUST be stopped so
  though a later reload has brought the collector back with the script it
  had by the time their runs finish (§ 22.1a).
- The time each script runs in its worker, as `limits.script_timeout`
  measures it — not starting a worker, nor handing it the request — MUST be
  kept per probe, the pre-script's and the python transform's together, and
  published as `http_exporter_script_duration_seconds` of the collector and of
  the request (§ 22).
- A worker MUST exit when the exporter does. Closing its request pipe ends an
  idle one. A worker busy in a script does not read the pipe, and an exporter
  that was killed stops no worker, so every worker MUST also watch for the
  process that started it — a thread of its own that checks about once a
  second whether its parent process is still the one it started with — and
  exit when it is not. The watch MUST be started, and running, before the
  memory limit and the sandbox are installed, MUST NOT depend on anything a
  script can replace, and MUST NOT make a module the sandbox blocks reachable
  by a script. It MUST NOT end while the worker lives: an error raised in
  it, such as the `MemoryError` of a look taken while a script holds all of
  `limits.max_script_memory`, MUST be passed over and the look taken again a
  second later. The exporter MUST NOT instead ask the kernel to signal the worker
  at its parent's death (`PR_SET_PDEATHSIG`), which follows the thread that
  started the worker, not the exporter.

---

# 17. jq / yq execution

jq and yq should be treated as first-class transformation engines.

The implementation may use embedded libraries or subprocesses depending on technical feasibility.

Do not require users to separately install jq/yq in the container unless explicitly documented.

Preferred behavior:

```yaml
decoder:
  type: json

transform:
  type: jq
metrics:
  - name: application_requests_total
    description: Total application requests
    type: counter
    error_mode: log
    expression: '.requests'
```

and:

```yaml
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

Execution MUST be bounded and failures MUST be reported as transform errors.

Expressions MUST be compiled once and reused by every scrape, not parsed and
compiled per evaluation: configuration validation compiles every jq, regular
expression, CSS selector and XPath expression a configuration holds (§ 24.2),
and scrapes run those programs. The compiled programs MUST be safe for
concurrent use, cached by expression text (and namespace bindings for XPath),
and bounded in number, so repeated reloads cannot grow the cache without limit.
The bound MUST keep the expressions in use compiled rather than empty the
cache when it is reached: each cache MUST keep two generations of at most
4096 expressions, or of as many as the configuration in force holds when that
is more, an expression found in the older moving to the recent one, so an
expression evaluated at least once per generation is never compiled again.

A jq or yq expression that is `.` or a field path alone — `.a`, `.a.b`,
`."a key".b`, as gojq parses it, without brackets, `?`, iteration or
interpolation — MAY be evaluated by looking the fields up directly, but MUST
give exactly what gojq gives: a field of an object its value, or `null`, and a
field of `null` `null`. Where a step is anything else, the program MUST run, so
the error is gojq's.

Every jq program MUST have the names of jq that gojq leaves to whoever embeds
it or does not have, so that a program written for jq loads: `debug`,
`debug(message)` and `stderr`, which MUST give their input and, in a
scrape, MUST NOT write it anywhere, while in a debug probe and a run of the
Collectors page each value they are given — `debug(message)`'s being the message
— MUST be a line of the report's log, with the function, the rule, the
expression and the value as JSON, a value cut after 1024 bytes and a
transform's lines after its first hundred, which one line MUST say; the
series MUST be what they are without the lines, and a program that calls
neither MUST be the one a scrape runs; `input_line_number`, 0; `input_filename`, `null`;
`toarray`, an array as it is and anything else as an array of it;
`have_literal_numbers`, `true`, and `have_decnum`, `false`; and the formats
`@base32` and `@base32d`, alone and before a string, whose interpolated
parts they encode and whose text they leave. `@base32d` MUST read text with
its padding or without, and MUST fail on text that is not base32. None of
the functions MUST be the name of a gojq builtin.

A jq program MUST stop when its probe's or scrape's time is spent, also inside
one function that compares each item of an array with each of another
(subtraction, `contains`, `inside`, `indices`, `index` and `rindex`), whose
results and errors MUST otherwise be gojq's. A `reduce` whose update adds to
its result with `. + {(k): v}`, `. + [v]`, `.[k] = v`, `.[k] += v` or
`.[k] |= f`, alone or in a pipe, an `if` or an `as` binding, MUST NOT copy the
result at every step, and MUST give what one that copies gives.

A jq program MUST reach none of the exporter's environment or files: `$ENV`
and `env` MUST be empty objects whatever the exporter was started with, and
`import`, `include` and `input`/`inputs` MUST NOT read a module, a file or any
input but the one the program is given (gojq is compiled with no environment
loader, module loader or input iterator).

Every jq program MUST have the value-parsing helpers `parse_bytes`,
`parse_duration`, `parse_time`, `parse_percent` and `parse_quantity`, each a
function of no
arguments reading its input, added as gojq custom functions (none MUST be
the name of a gojq builtin, which it would hide or be hidden by), and the
Python transform MUST have the same helpers (§ 16.2). The two MUST give the
same results, which MUST be tested against one file of vectors,
`testdata/values/helpers.json`, by the tests of both. Each helper MUST drop
spaces, tabs, carriage returns and line feeds around its text and nothing
else, and read a number as ASCII digits with an optional fraction after a
dot and at least one digit, no exponent, no separators, and at most 100
digits; it MUST read the number exactly and round the value it gives to the
nearest float once, so `1.1GB` is 1100000000 and `0.1s0.2s` 0.3.

- `parse_bytes` MUST read a number, blanks or none, and a unit or none, the
  unit's ASCII letters in any case: none and `B` bytes; `KiB` to `EiB`
  powers of 1024; `kB` to `EB` powers of 1000; and `K`, `M`, `G`, `T`, `P`
  and `E` alone powers of 1024. It MUST refuse a sign, any other unit and
  anything after the unit.
- `parse_duration` MUST give seconds of Go's duration syntax with `d` for 24
  hours (units `ns`, `us`, `µs`, `μs`, `ms`, `s`, `m`, `h`, `d`, case as
  written, no blanks, `0` alone), which alone MAY have a leading `+` or `-`;
  of a clock, `MM:SS`, `HH:MM:SS`, `D-HH:MM:SS` and `D.HH:MM:SS` with an
  optional fraction after the seconds, the first field of any length and
  each after it two digits, hours after days under 24 and minutes and
  seconds under 60; and of an ISO 8601 duration `PnWnDTnHnMnS` in upper
  case, each part optional but one there, a fraction on the last part only.
  It MUST refuse ISO 8601 years and months, saying they have no fixed length
  in seconds.
- `parse_time` MUST give Unix seconds, with the text's fraction of a second,
  of RFC 3339 (`T`, `t` or a blank between date and time, `Z`, `z`, `+HH:MM`,
  `+HHMM` or `+HH`) and of the RFC 1123 HTTP date with `GMT`, `UTC` or
  `+HHMM`, its names in any case and its weekday checked against the date.
  Every year from `0000` to `9999` MUST be read in the proleptic Gregorian
  calendar, a moment before 1970 as negative seconds and its weekday as
  that of its own date, alike in jq and in Python.
  It MUST refuse a date and time without a zone, saying it names no single
  moment, a second of 60 and a date that does not exist, and MUST NOT read
  any other layout: `time_format` and jq's `strptime` read those.
- `parse_percent` MUST read an optional sign, a number, blanks or none, and
  a `%` that MUST be there, and give the ratio, a hundredth of it, which is
  Prometheus's base unit.
- `parse_quantity` MUST read a Kubernetes quantity: an optional sign, a
  number, and, with no blank before it, a suffix in its case or none: `Ki`,
  `Mi`, `Gi`, `Ti`, `Pi` and `Ei` powers of 1024; `n`, `u`, `m`, `k`, `M`,
  `G`, `T`, `P` and `E` powers of 1000 from 10^-9 to 10^18; or `e` or `E`, a
  sign or none and one or two digits, a power of ten. It MUST give the
  quantity in its base unit, cores or bytes (`100m` 0.1, `2Gi` 2147483648),
  and MUST refuse any other suffix, `K` among them, and anything after it.

Each helper MUST read text; `parse_bytes`, `parse_duration` and
`parse_quantity` MUST give a number back unchanged, as being bytes,
seconds or a quantity already, and anything else
(`null`, a boolean, an object, an array, a number for `parse_time` and
`parse_percent`) MUST fail saying what the helper reads and what it was
given by its kind. Text a helper cannot read MUST fail with
`<helper> cannot read <text> as <what>: <what to write>`, the text quoted
and cut as a value of the response is (§ 18.1), as a jq error that fails the
rule under its `error_mode` as any jq error does and that `try` catches.

Every jq program MUST have `$root` bound to the whole decoded document, so an
expression evaluated against one item (§ 18.2) can reach the rest of it,
`$status` bound to the response's status, and `$headers` to its headers,
an object of lower-case names, each with its values joined by `, `. The
status MUST be the HTTP status for `http` and `graphite`, the call's status
code for `grpc`, `0` for `OK`, and `null` for `localfile`, which has none;
Python's `response.status_code` MUST be the same, `None` for `null`.

Every jq program MUST also have `$timings` bound, whatever the collector's
request type, so that a rule reading it compiles in every collector. For an
`http` or `graphite` collector it MUST be an object of `dns`, `connect`,
`tls`, `first_byte` and `total`, seconds as numbers, measured with
`net/http/httptrace` on the request whose status `$status` is: the last
attempt of a retried request, the request a followed redirect led to, the
first page of a paginated collector or the page whose status failed it, and
the conditional request of a revalidation answered `304`. `first_byte` MUST
run from the request's start, when it asks for a connection, to the
answer's first byte, and `total` from that start to the end of reading the
body. A phase the request did not have MUST be `null`, not `0`: no lookup,
connection or handshake on a reused connection, which `new_connection`
(§ 42.15b) leaves no request with, no handshake over plain
HTTP, no lookup to an IP address or a Unix socket, and no handshake the
exporter's own dialer makes to an `https://` proxy. `$timings` MUST be
`null` for every other request type, for a response pasted on the Collectors
page, and in a pagination's `next` and a login's `token` expression.
Python's `response.timings` MUST be the same, a dict with `None` for
`null`, and `None` whole where `$timings` is `null`. The phases MAY be left
unmeasured for a collector none of whose texts names `$timings` and that
runs no Python script, since no rule of it can read them, and names no
`$remote_ip` either, which the same trace sees; a debug run of it
MUST still measure them, since its report shows them. The values of
`$timings`, `$tls`, `$url`, `$redirects`, `$http_version` and `$remote_ip`
MAY likewise be made only for a program whose text names one of them.

Every jq program MUST also have `$tls` bound. For the request `$timings`
describes, sent over TLS, it MUST be an object of the connection the answer
came on, named and written as the `tlscert` document is: `tls_version`, the
TLS version (`"TLS 1.3"`); `cipher_suite`, the cipher suite's IANA name; `server_name`, the name sent as SNI, `""` for none;
`verified`, whether the exporter verified the chain, `false` under
`insecure_skip_verify`; `not_before` and `not_after`, the leaf's validity in
Unix seconds; and `subject_cn` and `issuer_cn`, the common names of the
leaf's subject and issuer. Nothing else of the connection, and nothing
secret, MUST be in it. It MUST be `null` over plain HTTP, a plain HTTP
request answered over a TLS connection to an `https://` proxy among them,
and wherever `$timings` is `null`. Python's `response.tls` MUST be the same.

Every jq program MUST also have `$url` and `$redirects` bound. For the
request `$timings` describes, `$url` MUST be its URL, where the followed
redirects led, rendered by the redaction a target shown in a log line has:
the value of each query parameter, and of each path parameter, whose name
reads as a credential's by the one rule for a name (§ 42.17) masked as
`<redacted>` where it stands, every other parameter and the path's segments
as they were sent, and the fragment left out; and its userinfo
MUST be left out, not shown as `redacted:redacted`. `$redirects` MUST be
the number of redirects followed to it, `0` for none. Both MUST be `null`
wherever `$timings` is. Python's `response.url` and `response.redirects`
MUST be the same.

Every jq program MUST also have `$params` bound. In the expressions of a
`jq` or `yq` transform's rules it MUST be an object of the parameters the
probe, or the static target, gave: each `param_<name>` that is not empty, by
`<name>`, as text, and the empty object when there is none, so a parameter
that was not given reads `null`. Elsewhere it MUST be `null`. A parameter
MUST count as used by a collector (§ 42.10a) when an expression of its rules —
`expression`, `items`, `labels_from` or a label's `expression` — reads it by
name, as `$params.<name>`, `$params."<name>"` or `$params["<name>"]`, and
every parameter MUST when one reads `$params` any other way; which, MUST be
found when the configuration loads. A parameter read by name MUST be listed
with those the collector takes, and never as required. A Python script, of a
`python` transform and of a `pre_script`, MUST have the same parameters as
`params`, a dict of text by name, empty when there is none; a parameter MUST
count as used when the script reads it as `params["<name>"]` or
`params.get("<name>")`, in either quote, and every parameter when the script
holds the word `params` any other way.

Every jq program MUST also have `$http_version` and `$remote_ip` bound. For
the request `$timings` describes, `$http_version` MUST be the version of
HTTP its answer came in, `"1.0"`, `"1.1"` or `"2"`, as blackbox_exporter's
`probe_http_version` writes it, whether or not the request was traced.
`$remote_ip` MUST be the IP address the request's connection was made to,
kept or new, as Go writes it, an IPv4 address mapped into IPv6 written as
IPv4; for a request through a proxy, whose connection is to the proxy, it
MUST be the address the proxy was asked to connect to
(`request.proxy_resolve: exporter`, § 26.1) and `null` when the proxy was
asked for the name; it MUST be `null` for one over a Unix socket, and for
one that was not traced. A collector whose texts name
`$remote_ip` MUST have its requests traced as one that names `$timings`
does. Both MUST be `null` wherever `$timings` is. Python's
`response.http_version` and `response.remote_ip` MUST be the same. A debug
probe's report and the Collectors page MUST show `$timings`, `$tls`, `$url`,
`$redirects`, `$http_version` and `$remote_ip`, in that order, as JSON not
escaped for HTML, under the response's status, `$url` with its query values
masked and its length cut as the report's request lines have a URL, and
otherwise as the rules read it: the URL MUST NOT be parsed and written
again, so its path's escapes are the ones `$url` has.

---

# 18. Transformation model

The preferred internal model is:

```text
HTTP response
    |
    v
Decoder
    |
    v
Decoded data
    |
    v
Transformer
    |
    v
MetricSet
```

This allows combinations such as:

```text
JSON + jq
JSON + Python
YAML + yq
YAML + Python
XML + XPath
XML + Python
CSV + Python
HTML + CSS
HTML + XPath
HTML + Python
Text + regex
Text + Python
Prometheus + native filter/transform
Prometheus + Python
```

Python does not need to be the only way to handle difficult cases.

---

## 18.1 Canonical metric declarations

All non-Python transformations MUST use one common collector-level `metrics`
array. A metric declaration MUST support these fields:

```yaml
metrics:
  - name: application_requests_total
    description: Total application requests
    type: counter
    error_mode: log
    labels:
      - name: environment
        expression: .environment
    expression: .requests
```

`name`, `description`, `type`, `labels`, `expression`, and `error_mode` are the
standard shape. `description` becomes the Prometheus HELP text. `type` MUST be one of
`gauge`, `counter`, `histogram`, `summary`, or `untyped`; omitted types default
to `gauge`, except on a `prometheus` rule, which MUST keep the type of each
series it passes through when it sets none. `histogram` and `summary` MUST be
refused at load on a rule of any other transform, since a rule reading one
value has no buckets or quantiles to expose, except `histogram` on a rule
with a `histogram` block (below), and the refusal of `histogram` on a rule of
a transform that takes the block MUST name the block as the way to count the
values in a histogram. Metric declarations MUST be placed on the collector, alongside
`transform`, rather than using transform-specific arrays such as `rules` or
`expressions`.

A rule of `type: histogram` MAY set a `histogram` block with `buckets`, the
upper bounds of its buckets, to count the values it reads in a histogram
instead of making each a series; nothing MUST change for a rule without the
block. The block MUST be taken by the `jq`, `yq`, `xpath`, `css`, `csv` and
`regex` transforms and refused at load on a `prometheus` rule and a `python`
rule, and on a rule of any other type or of none. `buckets` MUST be refused
at load when it is empty, longer than 100, holds a bound that is not finite
(`+Inf`, which every histogram has as its last bucket, refused saying so), or
holds a bound not greater than the one before it; a rule with the block MUST
NOT have a label named `le`. The values counted MUST be those the rule would
otherwise make series of, read as such a rule reads them — every value of a
`jq` or `yq` expression or one per item, each node an XPath expression
selects or the one value it computes, each match of a regex, a column's cell
in each row — and for a `css` rule without `items` the text of every element
its selector matches, which a rule of another type MUST refuse more than one
of; `value_map`, `time_format` and `scale` MUST apply to each value before it
is counted. A value MUST be counted in every bucket whose bound it is at most
and in `+Inf`, its scaled value added to the sum and 1 to the count; `-Inf`
MUST be counted in every bucket and `+Inf` in `+Inf` alone. NaN, a value that
is no number and a missing value MUST be handled by the rule's `error_mode`
and `required` as any rule's value is, the histogram counting the others
under `log` and `ignore`. The values of one set of label values, a label with
an empty value being none, MUST make one histogram, and two different sets
two whatever bytes the values hold, a value that is not UTF-8 among them;
the histograms are in the order of their first values, and each MUST take
one series of `limits.max_metrics` when its first value comes, and the
values none. A rule
that reads no value at all — an expression that gives none, items, nodes or
elements selected none, no match, no rows — MUST make one histogram of count
0 with every bucket and the sum 0 when its labels are all static, and none
otherwise, and MUST NOT count it as a missing value. The histogram MUST be
made anew from each response, counting nothing of the scrape before, and
MUST be exported as a histogram in the text format, OpenMetrics and OTLP, as
one read from a target is.

A rule MAY set `value_map`, a mapping of text to numbers, and `scale`, a
number. The value an expression gives — a regex capture, a CSS element's or
XPath node's text or computed value, a CSV cell, a jq or yq result — MUST be
looked up in `value_map` as text: without surrounding blanks, a number as JSON
writes it and a boolean as `true` or `false`, case-sensitively. A value it
lists MUST take the mapped number; any other MUST take the number mapped to
`"*"` when there is one, numbers included, and otherwise be read as a number
as without the map, failing the rule, naming `value_map`, when it is not one.
`scale` MUST then multiply the value, mapped or read; a `scale` that is
exactly one over a whole number of magnitude 2 or more, as `0.001` is
written — the scale being the float64 nearest to that reciprocal — MUST
divide by that number instead, so the result is the nearest number to the
exact quotient. A scale that only comes close to such a reciprocal, as
`0.3333333333` and `1.5e-9` do, MUST multiply. A label MAY set
`value_map` too, text to text, applied to the value its expression gives, as
text without surrounding blanks, with `"*"` for any other value; without a
match and without `"*"` the value MUST be kept, and a value mapped to `""`
MUST leave the label off. It MUST be applied to the series of its rule, by the
rule's name, before labels are truncated or renamed, and refused at load on a
static label, a `python` rule, a rule without a name, and, mapping to `""`, a
`required` label. Both MUST apply the same
way in the `regex`, `css`, `xpath`, `csv`, `jq` and `yq` transforms; on a
`prometheus` rule `scale` MUST multiply plain samples and fail the rule for a
histogram or summary, and `value_map` MUST be refused at load; a `python`
rule MUST refuse both at load. A `scale` of 0 or one that is not finite, and a
`value_map` key that is empty or has surrounding blanks, MUST be refused at
load.

A rule and a label MAY set `value_map_file`, the absolute path of a file
that holds a YAML or JSON mapping of at most 10,000 entries and 1 MiB, each
key and each value text, a number or a boolean. It MUST be read when the
configuration loads and joined with the `value_map` beside it, an entry
written there keeping its value, a rule's values read as numbers; every
rule of `value_map` MUST then hold of the map so made. A path that is
relative or holds a placeholder, a file that cannot be read, is no such
mapping, writes a key twice or maps a rule's value to what is no number
MUST refuse the load, naming the rule and the file and nothing the file
holds but a key. The file MUST be among those the watch stamps, so an edit
reloads the configuration, and its map MUST be part of the collector's
definition. A load that opens no named file, as the target allocator's is, MUST keep the key
and read nothing. A reference to a secret store there MUST be refused, and
so MUST the key on a collector written on the Collectors page outside dangerous
mode.

A rule MAY set `time_format`, and with it `time_zone`. The text its
expression gives, without surrounding blanks, MUST then be read as a time, and
the value MUST be that time in Unix seconds, as a float64 with its fraction of
a second, which `scale` MUST then multiply as it does any value. `time_format`
MUST be `rfc3339` (RFC 3339, with or without fractional seconds), `rfc1123`
(the HTTP date, `Mon, 02 Jan 2006 15:04:05 GMT`, and the same with a numeric
zone), either name in any case, or a layout: the reference time
`Mon Jan 2 15:04:05 MST 2006` written as the text writes its times, the
convention of Go's `time` package, Promtail and Telegraf, such as
`2006-01-02 15:04:05`. Seconds a layout writes `05`, or with nines after them
(`05.999`), MUST read a fraction of any length after the seconds, and none;
zeros after them (`05.000`) stand for exactly that many digits. Text in a
layout that is an element of the reference time is that element wherever it
stands, as the convention has it — the `4` of `Q4` is a minute — and a year
of two digits is one of 1969 to 2068. There MUST NOT be names for Unix
seconds or milliseconds: a number is read without `time_format`, with
`scale`. A text that gives its zone or offset MUST be read by it when the
layout has a zone element there (`Z07:00`, `-0700`, `-07:00`, `MST`); any
other, one whose zone the layout writes as plain text (`Z`, `UTC`) included,
MUST be read in `time_zone`, an IANA zone name, by the offset the zone has at
that time, and in UTC when `time_zone` is unset or `UTC`. A local time that
the zone's change of clocks gives twice or not at all is read by one of the
two offsets, as Go's `time.Date` reads it, and this specification does not
say which. The binary MUST carry the IANA zones (`time/tzdata`), so a zone is
known on a host without zone files. A zone the text names by an abbreviation
MUST be one of `time_zone`'s own, `UTC` or `GMT`, or `GMT` with a signed
whole number of hours (`GMT+3`, `GMT-5`), which MUST be read as that many
hours ahead of UTC or behind it whatever `time_zone` is; any other MUST fail
the rule rather than be read as UTC. It MUST work
the same way in the `regex`, `css`, `xpath`, `csv`, `jq` and `yq` transforms.
A value that is not text — a jq or yq number, boolean, object or array, an
XPath number — MUST fail the rule with an error saying `time_format` reads
text; text that is no time in the format MUST fail the rule, handled by its
`error_mode`, with an error that quotes the text, cut as a value that is no
number is, and the format, in the exporter's words and not the time
package's; an empty or absent text MUST stay a missing value. At load a
layout MUST be refused when it holds no element of the reference time, as
`yyyy-mm-dd` and `%Y-%m-%d` do, with an error showing the reference time and
an example; when it lacks a year, a month or a day, since a time without a
date has no Unix time, naming what it lacks; when it cannot read back a
time it writes; when it begins or ends with a blank, which the text it reads
never does; and when it has the hour of a 12-hour clock (`03`, `3`) without
`PM`, which would read no afternoon, with an error saying to write `15` or to
add `PM`. The error for a layout that lacks a date or cannot read what it
writes MUST end, as the first does, with what a layout is, since a sample
date or the name of another format is refused by these checks. `time_zone`
without `time_format`, a `time_zone` that names no
zone (`Local` included, which differs from host to host), `time_format`
beside `value_map`, and `time_format` on a `python` or a `prometheus` rule
MUST be refused at load, the last two in the words `value_map` is refused
there. A rule without `time_format` MUST read its value exactly as before,
at the cost of one comparison. `time_format` or `time_zone` written as the
empty string MUST be the key left out, as an optional key of free text is
elsewhere in the configuration, to the exporter and to the published schemas
(§ 24.3) alike: `time_zone: ""` MUST be accepted without `time_format` and
be UTC beside one, `time_format: ""` MUST be accepted beside `value_map` and
on a `python` or `prometheus` rule, and `time_format: ""` beside a
`time_zone` that names a zone MUST be refused as `time_zone` without
`time_format`.

A rule MUST NOT take a condition of its own (a `when` key): which values
become series is said in each transform's language — jq and yq `select` and
`empty`, XPath predicates, CSS selectors in `items`, the regex pattern, and a
pre-script for CSV rows — and a label with no value, or one `value_map` maps to
`""`, is left off. CONFIGURATION.md MUST show how for each transform, and say
that a conditional series goes stale when its condition stops holding, so a
series whose absence means something is better exported as `0` and `1`.

`error_mode` MUST be `ignore`, `log` or `fail` and defaults to `log`; the same
vocabulary as `error_handling` (§ 19). Any other value MUST be rejected at
startup and on reload, and the message MUST list the accepted values. It governs what happens when an individual metric cannot be
extracted — its expression or a label expression errors, its value is absent
while the metric is required, a required label is absent (§ 18.1), or its
value is not a number.

Text an expression gives — a regex capture, the text of a CSS element or an
XPath node, a CSV cell, a jq or yq string — MUST be read as a number when it
is written as a decimal number: digits with or without a point, digits on
either side of the point or on one, an exponent after `e` or `E`, and a
leading `+` or `-`; or as `NaN`, or `Inf` or `Infinity` with or without a
sign, in any case; with whitespace around it or without. An integer of more
digits than a float holds exactly MUST be read as the nearest float, and a
decimal number nearer to zero than a float holds (`1e-400`) as 0; one
beyond the largest float (`1e400`) MUST NOT be read as infinity and fails
its rule, as below. Text the exporter itself reads as a value MUST NOT be
read as a number when it has an underscore (`1_000`) or is in hexadecimal
form (`0x1p-2`, `0x1F`), though the language the exporter is written in
reads the first as 1000 and the second as 0.25: it is text that is not a
number, as it is to the Prometheus decoder (§ 14) and in a carbon line
(§ 15a), and so is every other
text — a thousands separator, a decimal comma, a unit, a word. The numbers
of the configuration (`scale`, the values of `value_map`, limits) are YAML's
and are not affected, and a value a Python script gives `metric(...)` is the
number the script made. So is an unquoted scalar of a YAML response that
YAML's syntax makes a number (`1_000`, `0x10`, `017`), which the YAML decoder
reads, as 1000, 16 and 15: it is no text an expression gives, and METRICS.md
MUST say so. Text an XPath function or operator converts (`number(//v)`,
`//v * 1`) is read by the XPath engine, to which `1_000` and `0x1p-2` are no
numbers either.

An error saying a value is not a number MUST name the value as a person reads
it, never in Go's syntax or with Go's parser's wording: text quoted, cut to its
first 64 bytes with its full length when it is longer (`value "n/a" is not a
number; map text to numbers with value_map`), a number too large for a float
as beyond its range, and an object or an array by its kind and size, not its
content (`value is an object with 2 keys, not a number`, `an array of 3
items`, `null`). A boolean MUST be read as `1` or `0`. What it does:

- `ignore` MUST skip that metric without logging and carry on. The probe MUST
  serve every metric that could be extracted; when none could, it MUST succeed
  with an empty body rather than fail.
- `log` MUST record the metric-specific error, naming the collector and the
  rule, and otherwise behave exactly as `ignore`. A rule that fails for several
  series in one scrape — rows of a table, items — MUST be recorded once for that
  scrape, with its first error and the number of series that failed, not once
  per series. Rules MUST be told apart by their metric name, their expression
  and their `items`, and each MUST be recorded by itself: several rules of
  one metric name MUST NOT be recorded as one, with the error of the first;
  rules alike in all three, whose series their labels tell apart (alike in
  those too they are the same rule, refused at load, as below), are one
  rule, which MUST be recorded as `log`
  records it when either of them has `log`, whichever comes first. Two rules
  that differ in any of the three MUST NOT be taken for one whatever their
  expression and `items` hold, a NUL in a comment or a string of a jq or css
  expression included. Every series a rule carries on
  without, under `ignore` or `log`,
  MUST be counted in `http_exporter_rule_failures_total{collector, metric}`, a
  series present from zero for every rule that has a name, which the rules of
  one metric name share and which counts the failures of all of them, and in
  `http_exporter_missing_keys_total` when the value was missing. A
  `prometheus` rule without a name is the exception: it has no
  `http_exporter_rule_failures_total` series, none being exported with an
  empty `metric`, and what it did not find is counted in
  `http_exporter_missing_keys_total` only.
- `fail` MUST record the error as `log` does and MUST then fail the whole scrape
  at that metric. No metric from that scrape MUST be served, including metrics
  that were extracted successfully, so a response is either complete or an
  error and never silently partial.

Under `ignore` and `log`, a metric-level error MUST NOT fail unrelated metrics in
the same collector. Modes apply per rule: a rule with `fail` that succeeds MUST
NOT fail the scrape because another rule, under `ignore` or `log`, did not.

The error of a `css` and of an `xpath` rule MUST name the metric first, as
`metric "<name>"`, and, where the failure belongs to one item of a css
rule's `items` or to one of the nodes an xpath rule selected, MUST name it
by its place among them, counted from 0, as `item 3` and `node 3`: a value
that is missing (`metric "m" value is missing for node 3: XPath "//v"
selected a node without a value`), a value that is not a number or not a
time (`metric "m" node 3: value "n/a" is not a number; map text to numbers
with value_map`) and a required label that is missing (`metric "m" label
"host" is missing for node 3`). An expression or a selector that matched
nothing, one that does not compile when a response arrives, and an XPath
expression that computed NaN or an empty string MUST name the metric and
the expression (`metric "m" XPath "//v" matched no nodes`, `metric "m" CSS
selector "td.v" matched no nodes`). The error MUST read the same under
`fail`, `log` and `ignore`.

A metric that is not required — `required: false`, or a collector with
`allow_missing_keys` — is not failing when its value is absent, and no mode
applies to it; it MUST be omitted without logging, under `fail` as under the
others.

A value MUST be treated as absent in the same way by every transform when
nothing matched, when it is null, and when it is text that is empty or only
whitespace: an empty CSV cell, an empty JSON or YAML string, an XML or HTML
node without text, a regex whose value group (the capture group named
`value`, or else the first) took no part in the match or captured only
whitespace. Nothing matched MUST include a `prometheus` rule
whose pattern, or whose name when it has no pattern, matches no metric of the
response, and a `csv` rule over a response without a row: each MUST be the
missing value of its rule, once for the scrape, failing it under `fail`,
logged and counted under `log`, counted under `ignore`, and omitted without
logging when the rule is not required. Text that is present and is not a
number MUST NOT be treated as absent: it is a failure of the rule, whatever
`required` says.

A context that is done — the probe's budget ran out (§ 3.2a), or the trip was
cancelled — MUST NOT be handled as a rule's failure. Once it is done no rule
MUST carry on under `ignore` or `log`, nothing MUST be logged or counted
against a rule, and the transform MUST fail as a whole with the context's
error, naming the rule it was at: the `transform` stage's failure, under
`fail` too, and never the `metric` stage's, so that the series the other
rules made are neither answered nor cached as if they were the whole
response. Failures of rules that failed before it MUST still be counted. The
transforms that walk a response themselves MUST ask after the context before
each node an XPath selected, each item of a css rule, each CSV row and each
regex match; a jq program stops by itself.

A probe failed by `fail` MUST respond `502 Bad Gateway` with
`Content-Type: application/json` and a body of the form:

```json
{"status":"error","stage":"metric","collector":"<collector>","metric":"<rule>","target":"<target>","error":"<message>"}
```

`status` MUST always be `error`, so a client can test a single field. `target`
MUST have any user information in the URL redacted, since the body can reach
logs and tickets the credential should not. The failure MUST be counted as a
failed probe in the self-metrics — no increment of `http_exporter_scrape_success_total`,
an increment of `http_exporter_transform_errors_total`, and of
`http_exporter_missing_keys_total` when the value was missing — and MUST NOT be
cached. Besides the per-rule line, the exporter MUST log a `probe failed` line
with `stage` `metric`, the collector, the rule and the redacted target.

`fail` MUST take precedence over the collector's `on_transform_error`. That
policy governs failures of the transform as a whole, while `fail` is a
statement about one metric, more specific than the collector-wide setting; a
lenient `on_transform_error` MUST NOT turn it back into a partial success.

A static target (§ 42.14) has no HTTP response to carry the error. Under
`fail` its scrape MUST produce nothing but `http_exporter_target_up` at 0,
exactly as for any other failed static target scrape; under `ignore` and `log`
it MUST produce what could be extracted.

Each label entry MUST have `name` and exactly one of `value` and `expression`;
setting both or neither MUST be rejected at startup. A `value` label is static:
its value MUST be exported as written and never evaluated, a value of nothing
but blanks included, which is a constant of blanks; the one thing filled in
it is a `{{param_<name>}}` placeholder, from the probe (§ 42.10c). An `expression` that is
written and is nothing but blanks — text that `strings.TrimSpace` leaves
nothing of — MUST be rejected at load, under every transform and whether
`value` is set beside it, written `""` or left out, with an error that names
the collector, the metric and the label, quotes the expression, and says to
write the expression that reads the label or, for a constant, to leave
`expression` out and set `value`: blanks are not the key left out, which only
`""` is (§ 24.3), so such a label is not static and its `value` would never
be exported, and they are nothing to read a label with. Every other label
MUST get from the load the verdict and the error it got before this rule. An
`expression` label MUST be interpreted by the same transform as the metric
expression:

| Transform | `expression` | `labels` |
| --- | --- | --- |
| `jq`, `yq` | jq-compatible expression evaluated against decoded data | jq-compatible expressions evaluated against the same data |
| `regex` | RE2 expression with at least one capture group; the capture group named `value`, or else capture group 1, is the numeric value | capture-group number or named capture group |
| `csv` | numeric column name | column names |
| `css` | CSS selector for numeric text; without `items`, matching at most one element | selectors relative to the selected element |
| `xpath` | XPath selecting numeric text | XPath evaluated at each selected node, an absolute path in it from the document, or `@attribute` |
| `prometheus` | regular expression matching source metric names | destination label name to source label name |

A `prometheus` rule's label MUST be read from the series as the target gave
it, whatever the rule's other labels set, so two labels can trade values and
the order of `labels` changes nothing.

A `prometheus` rule's `expression` is a regular expression matched anywhere
in the name the target gives a metric; a rule without one MUST match the
metric its `name` names, and an `expression` written `""` is the key left
out (§ 24.3). An `expression` that is written and is nothing but blanks —
text that `strings.TrimSpace` leaves nothing of — which matches only the
names that hold those blanks, MUST be refused at load, by the exporter and
by the schemas (§ 24.3), as an entry of `transform.include` is (§ 6). The
error MUST name the collector and the metric, quote the expression, and say
what an expression is and what to write: the pattern that was meant,
`'[ ]'` or `'\x20'`, in single quotes, for a pattern that does mean a blank,
or the key left out for the rule to pass on the metric of its name. It MUST
be reported beside the rule's other mistakes, after them, and every rule
without such an expression MUST get from the load what it got before this
rule. Under every other transform that reads an expression, one of nothing
but blanks is no expression, and the rule MUST be refused as one that has
none.

A `prometheus` rule MUST have a `name` or an `expression`, written with
something other than `""`, which is the key left out: they are how it says
which of the target's metrics it passes on. A rule with neither would be
matched by the empty name, which no metric has, so it would make no series
whatever the response held and whatever else it set, and, being required
unless it says otherwise, be reported as missing its value on every scrape,
a mistake of the configuration told as the target's. It MUST be refused at
load, by the exporter and by the schemas (§ 24.3). The rule has no name to
be named by, so the error MUST name the collector and the rule's place
among the collector's `metrics`, counted from 1, as in `collector "node"
metrics rule 2 has neither a name nor an expression`, and MUST say what a
`prometheus` rule needs — an `expression` to match metric names by, or a
`name` to match the metric of that name — and what to write, `expression:
'.*'` for a rule about every metric among it. Every such rule of a collector
MUST be reported, in order, beside what the collector's other rules are
refused for. A rule with neither that the load refuses for something else —
a type or an `error_mode` that is none, `items`, a label it does not take —
MUST be refused for that alone, as it was, and every rule with a
`name` or an `expression`, and every rule of another transform, MUST get
from the load what it got before this rule.

A `prometheus` rule's `name` is one metric's name and no pattern. A name
that is no metric name MUST be refused as one, in the words the rule of any
transform is (§ 24.2), and where it holds a character a regular expression
gives a meaning — `.`, `*`, `+`, `?`, `^`, `$`, `|`, `(`, `)`, `[`, `]`,
`{`, `}` or a backslash — the error of a `prometheus` rule MUST say as well
that a pattern to match the target's metric names by is the rule's
`expression`, not its `name`, and that `name`, beside an expression, is the
one name the series it matches are exported under. A name that is none for
another reason, a name Prometheus reserves, and any name under another
transform, whose rules have no pattern to be mistaken for, MUST NOT be told
that. Which names are metric names is the collector's `name_escaping` to
say (§ 21.1): under `fail` a name with a dot MUST be refused, under
`prometheus` with that advice beside what would export it, and under
`underscores` and `values`, where it is a name like a target's, it MUST be
taken as the metric of that very name, with no advice, a dot being as much
a character of `http.server.duration` as of a pattern.

Two rules of a collector MUST NOT be the same rule: alike in everything
that decides which series a rule makes, so that each makes every series the
other makes, of one name and one set of labels, and every scrape fails on a
duplicate series (§ 21), a mistake of the configuration told for ever as a
scrape's. They MUST be refused at load. Two rules are the same rule when
they are alike in

- `name`, `expression` and `items`, each as written, `""` being the key
  left out;
- their labels: the same label names, each with the same `value` or the
  same `expression`, in whatever order the labels are written (a rule
  names a label once, § 24.2); and in a `prometheus` rule one of whose labels reads a label
  the rule sets under another name, where the order decides the value, all
  the labels are compared in the order they are written;
- `value_map` and `time_format`, which say which texts the rule reads a
  value from: of two rules that differ in one, each MAY read what the other
  cannot — a field that is `up` or a number, a time written one way or
  another — and a scrape then gets one series, so they are two rules.

What else a rule says MUST NOT make it another rule: `scale`, `time_zone`,
`description`, `required` and `error_mode` change the value or the help
text of a series, or what is done when there is none, and a label's
`truncate` and `required` change no label's name, while a label's
`value_map` and a rule's `type` are one for the rules of a name. The error
MUST name the collector, both rules by their places among its `metrics`,
counted from 1, and the metric — of a `prometheus` rule without a name, the
expression — as in `collector "node" metrics rule 1 and rule 3 are the same
rule of metric "up"`, and MUST say to take one of the two out or tell their
series apart by a label. Each rule that repeats an earlier one MUST be
reported once, against the first of its kind, after everything else the
collector's rules are refused for. Only rules the load takes otherwise are
compared: a rule refused for something else MUST be refused for that alone,
and a collector without two such rules MUST get from the load the verdict
and the words it got before this rule. Rules of one name that differ in
expression, `items` or a label MUST load, several rules being the way one
family is read from several places (§ 24.2); among them, rules alike in
name, expression and `items` that their labels tell apart stay one rule to
the rule report and to the log (above, § 25.1). The comparison is of what
is written: two expressions of one meaning are two rules to it and load. A
`python` rule makes no series, so two alike MUST load. No schema can
compare the items of a list so, and the refusal is the exporter's alone
(§ 24.3).

Of two `prometheus` rules of a collector, the `expression` of one MUST NOT
match the `name` the other, having no expression, passes on the metric of,
where the two give that metric's series one name and the same labels: each
then makes every series of the metric that it does not fail on, and a
scrape that has a series twice fails on a duplicate series (§ 21). Where
neither fails on a series, that is every scrape of a target that has the
metric, and of a target that has none the rule of the name makes nothing,
so that rule, which is about the one metric, makes a series of no scrape
that passes. The pair MUST be refused at load. Whether the expression
matches is decided as the transform decides it of a metric of the target:
the expression compiled the same and matched anywhere in the name. The
rules give the series one name when the rule with the expression has no
`name` or has that same `name`; with another it exports the metric under
that, and the two MUST load. Their labels are the same when the rules are
alike in them as two rules that are the same rule are (above); rules that
differ in a label MUST load. What else the rule of the name says MUST NOT
change the verdict — `scale`, `type`, `description`, `required`,
`error_mode`, a label's `truncate` and `required` — since where one of them
keeps that rule from making a series, it makes none. What else the rule with
the expression says MUST NOT change the verdict either. The one exception to
both is a `type` of `histogram` or `summary` in the rule with the expression
(below). A rule that
sets a `type`, a `scale` or a `required` label, and whose `error_mode` is
not `fail`, MAY fail on a series of the metric — a histogram or a summary
keeps its type and takes no scale, a `type` of `histogram` or `summary`
applies to no other metric, and a series may not have the label — and carry
on, the scrape passing with the series the rule of the name made, which
only the target decides: a `type` of `gauge`, `counter` or `untyped` and a
`scale` fail the scrape of a metric that is a gauge, a counter or untyped
and pass that of a histogram or a summary, a `type` of `histogram` or
`summary` fails the scrape of a metric of that type alone, and a `required`
label fails the scrape whose series have it. A pair with such a rule MUST
be refused as every other is, whatever a target would have made of it,
every series the rule does not fail on being made by each rule. One such
pair MUST load instead: that whose rule with the expression has a `type` of
`histogram` or `summary` and an `error_mode` other than `fail`, unless the
rule of the name sets that same `type`. Such a `type` applies to a metric of
that type and to no other, so the rule fails on, and carries on without,
every metric of another type: it is a rule of the histograms, or of the
summaries, alone, and leaves an ordinary metric to the rule of its name, as
`name: up` beside `expression: '.*'` with `type: histogram` and `error_mode:
ignore`, the metric up and every histogram. The `type` alone decides: the
pair MUST load whatever else that rule sets, a `scale` or a `required`
label, which keep it from more series and from no fewer, and whatever other
`type` the rule of the name sets. Where the rule of the name sets that same
`type` it makes the metric only where the other rule makes it too, and under
`error_mode: fail` the rule fails the scrape on a metric of another type:
both MUST be refused, in the words given below for a rule that can fail on a
series and carry on and for one that cannot. A pair that loads so still
makes a series twice where the target's metric of that name is itself of
that type, which only the target decides; the scrape of such a target MUST
fail on the duplicate metric series, as any scrape that has a series twice
does, and the user documentation MUST say so and what to change. Nothing
else is refused: two rules that both have an expression, a rule of a name
beside one that exports another metric under that name, and rules whose
labels differ as written — a `required` label that the rule of the name has
not among them — MUST load, and fail the scrape that has a series twice as
they did. The error MUST name the collector, both rules by their places
among its `metrics`, counted from 1, the metric and the expression, as in
`collector "node" metrics rule 1 and rule 2 both pass on metric "up": rule
1 passes on the metric of that name, the expression "^up$" of rule 2
matches that name`, and MUST say to take one of the two out, write the
expression so that it does not match the name, or tell their series apart
by a label. Of a rule with an expression that makes a series of every
series it matches or fails the scrape — it sets no `type`, no `scale` and
no `required` label, or its `error_mode` is `fail` — it MUST say, as it
did, `and their labels are alike, so each makes every series of the metric,
and a scrape that has a series twice fails, as a duplicate metric series`.
Of a rule that can fail on a series and carry on it MUST NOT say that each
makes every series: it MUST name what that rule sets of the three — the
type, the scale, and each required label by its name, once — and say that
these do not keep the rule from the metric, as in `and their labels are
alike; the type and the scale of rule 2 do not keep it from the metric,
since every series of the metric that rule 2 does not fail on is made by
each rule, and a scrape that has a series twice fails, as a duplicate
metric series`, followed, where one of the two rules sets a `type` the
other does not, by `or, where the two rules give the metric different
types, as a metric of inconsistent types`. Each such pair MUST be reported
once, whichever of its rules is written first, after the rules that are the
same rule as an earlier one; a rule that is such a copy MUST be reported as
that alone, and a rule refused for something else for that alone. A
collector without such a pair — every collector of another transform among
them — MUST get from the load the verdict and the words it got before this
rule. No schema can ask whether one item's expression matches what another
item names, and the refusal is the exporter's alone (§ 24.3).

A `regex` rule's value MUST be the text of the capture group named `value`
(`(?P<value>...)`) when its expression has one, wherever the group stands,
and of the first capture group otherwise; an expression without a group
named `value` MUST give exactly what it gave before the name had a meaning.
Everything said of the value holds for that group: `value_map`, `scale` and
`time_format` apply to its text, and a match in which it took no part or
captured only whitespace is a missing value of that match, whose error names
the group. Labels MUST go on referring to groups by number or by name, a
group's number being its place in the expression whichever group is the
value, so a label can read a group that stands before the value; a label MAY
read the value's group itself, by `value` or by its number, and takes its
text as written. An expression with two or more groups named `value` MUST be
refused at load.

For example, these labels distinguish a response-derived value from a
constant:

```yaml
labels:
  - name: server
    expression: server       # current CSV row's server column
  - name: environment
    value: production
```

A label MAY set `truncate: true`. A value longer than
`limits.max_label_value_length` then MUST be cut to that many bytes, on a
character boundary, ending in `…`, the mark counted within the limit; without
it, such a value MUST fail the scrape as before (§ 21), since a silently
shortened value would surprise. A limit of 1 or 2 bytes has no room for the
mark, and the value MUST be cut without it; a value of which nothing is then
left, its first character being longer than the limit, MUST leave the label
off its series, an expression's and a constant's alike, rather than export it
with an empty value. Truncation MUST apply to the labels of declared
metrics from every transform, a `prometheus` rule without a name included and
the series of a `python` script that a rule names (the rule makes no series;
it declares the script's metric and the label to cut), and
MUST happen before `transform.rename_labels` and before `metrics_prefix`
(§ 5.0a) is added, so a renamed label is still cut, after invalid UTF-8
is repaired, so the repair cannot grow a cut value past the limit, and after
the label's `value_map` has mapped the value, for every kind of rule, a
`prometheus` rule without a name included, so the value exported is the one
cut and a cut value is never looked up in, nor mapped long again by, a map.
`truncate: true` on a label of a rule with a name MUST cut that label of
every series of that name, as a label's `value_map` maps it: those of the
other rules of the name, and those a `prometheus` rule without a name keeps
under it.

A jq or yq rule MAY set `labels_from`, an expression that gives an object.
With `items` it MUST be evaluated once for each item, as a label's is, and
without `items` once, against the whole document, its labels then being
those of every series of the rule and its failure the rule's as a whole,
before any series is made. The series
MUST have a label for each key, named by the key, with the key's value
written as a label expression's value is. A key whose value is `null` or
empty text, and an expression that gives `null` or nothing, MUST leave no
label. Any other value that is no object, a key's value that is an object or
an array, and an expression that fails or gives two values MUST be a failure
of that item, handled by the rule's `error_mode`, naming the item and, of
several keys, the one that sorts first. A label of the rule's `labels` MUST
replace a key of its name. The names MUST be held to `name_escaping` and the
limits as any label name of a series is (§ 21.1). Two rules that differ in
`labels_from` are not the same rule (§ 24.2).

A jq or yq expression label's value MUST be written as text the way JSON
writes it: a number without an exponent when its magnitude is at least 1e-6
and below 1e21, so integers such as IDs keep every digit (JSON integers MUST
reach jq as integers, of any length), and in shortest
exponent form otherwise; `NaN`, `+Inf` and `-Inf` for non-finite numbers;
`true` and `false` for booleans; a string as it is. An object or an array MUST
be a failure of the metric rule, handled by its `error_mode`, with an error
saying to select a field or join the array, rather than a label in any
language's syntax for it. A Python script's label values passed to `metric()`
MUST be written the same way: a number or a boolean as its text, `None` and
the empty string as no label (§ 16.2), and a list, tuple, set or dict
refused with an error naming the label, as MUST be `labels` that is not a
mapping. An XPath label that computes a number, a label that is
one `sum()` included, MUST be written as a jq label's number is, so the same
number is the same label whichever language computed it.

An expression label that gives a series no value — a selector or path matching
nothing, a missing attribute, capture group or source label, an empty CSV
cell, a null — or an empty value MUST be left off that series, in every
transform, so the text exposition and OTLP agree. A series the exporter
makes MUST NOT have a label with an empty value, whatever gave it the label: one
of a target's own exposition is left off by the `prometheus` decoder, so a
`prometheus` rule's label read from it is a missing source label (§ 14.1); a
script's is left off where its answer is read (§ 16.2); a `transform.labels`
value and a static target's label written `""` are the label left out (§ 6,
§ 42.14); a value `truncate: true` cuts to nothing leaves the label off
(above); and a rule's constant written `""` is no `value` at all, refused at
load when the label has no `expression` either (above). The exporter's own
series MUST NOT have one either: a static target that names no target has no
`target` label on its health series (§ 42.14), and an OTLP resource
attribute written `""` is the attribute left out (§ 42.1). A `csv` label naming a
column the response does not have is no such label: it MUST fail its rule
(§ 42.2). An `expression` label MAY set
`required: true`. A series missing a required label MUST then be a missing
value of its metric: handled by the metric's `error_mode`, where `ignore` and
`log` drop that series alone and `fail` fails the scrape with an error naming
the label, counted as a missing key, and regardless of the metric's `required`
and `error_handling.allow_missing_keys`. `required` on a `value` label, or on a
label of the python transform, MUST be rejected at startup.

Python transforms are the exception: their script emits the common metric
objects through `metric(...)`, so a `metrics` array is optional for them. A
rule of a `python` collector makes no series, and its label names a label of
the script's series to cut with `truncate: true` and nothing else. A `value`
on such a label MUST be rejected at load, by the exporter and by the schemas
(§ 24.3), naming the collector, the metric and the label and saying that the
script sets its labels itself, that a rule's label there only names one to
cut with `truncate: true`, and that a constant for every series belongs in
`transform.labels`: it would otherwise load and be given to no series. A
`value` written `""` is the key left out there as everywhere. Every other
rule, of a `python` collector and of any other, MUST get from the load the
verdict and the error it got before this rule.

A rule of a `python` collector names a series the script makes, and MUST say
nothing the script says of its series itself. It MUST have a `name`, the
name the script gives the series: by it a debug probe's report lists the
rule among the rules that gave no series when the script made none, the
rule has its `http_exporter_rule_failures_total` series, which stays 0 since
a rule that makes no series fails none, and its labels find the series they
cut. Each of its labels MUST set `truncate: true`, which is all such a label
does; its `expression`, which every label without a `value` has, is not
read, and neither is the rule's own, which MAY be written. A rule's `type`,
`description`, `required` and `error_mode`, a rule without a `name` and a
label without `truncate: true` MUST be rejected at load, by the exporter and
by the schemas (§ 24.3): each would otherwise load and do nothing — a rule
saying `counter` leaving the series the gauge the script made it, a
`description` being no series' help, `error_mode: fail` failing no scrape
whose script made no such series, a rule without a name cutting no label,
and a label's `expression` reading no label. The error MUST name the
collector, the metric — a rule without a name by its place (§ 24.2) — and,
for a label, the label, and MUST say what to do
instead: that the script gives each series its type and its help text, with
`metric(..., type="counter")` and `metric(..., help="...")`; that a script
which cannot do without something fails the scrape itself, with
`fail("...")`, and that `error_handling.on_transform_error` says what the
collector does then; that a rule names a series of the script, by the name
`metric(...)` gives it; and that a label there only names one to cut, the
script setting its labels itself. A rule that says several of these MUST be
told all of them, in that order — the name, `type`, `description`,
`required`, `error_mode`, then its labels in theirs. A text key written `""`
is the key left out there as everywhere, and `required` is written when it
is there, `false` as `true`. These checks MUST come after every other check
of the rule, so that a rule refused before them is refused in the words it
was — a type or an `error_mode` that is none, `items`, `scale`, a
`value_map`, a `time_format`, a label that is required, has a `value_map` or
a `value` — and every rule they do not concern, of a `python` collector and
of any other, MUST get from the load the verdict, the error and the defaults
it got before them. PYTHON.md MUST say, in one place, what a rule of a
`python` collector is for and what it does not take.

A collector MAY set `derived`, a list of entries each computing a metric
family from the collector's own series, the same way under every transform.
An entry MUST have a `name` and MAY have a `description`, its help text, and
a `type`, `gauge`, `counter` or `untyped`, defaulting to `gauge`, or, of a
histogram's sum with `by`, `histogram`, its default and only type; any other
type MUST be rejected at load. It MUST set exactly one of `sum`,
`difference` and `ratio`, each a list of the names of the families it reads:
`sum` of two families or more MUST add up their series, `difference: [a, b]`
MUST be `a - b` and `ratio: [a, b]` `a / b`, each of the series of the
operands matched one to one as PromQL matches them without `on` or
`ignoring`, by identical label sets, a label of an empty value being no
label; the result MUST have those labels. A series with no partner in every
other operand, and a label set two series of one operand have, MUST make no
derived series. `by` MUST be taken only beside a `sum` of exactly one
family, whose series it MUST add up into one series for each set of values
of the labels it lists, with those labels only, a label of an empty value
being absent; `by: []` MUST give one series without labels. An operand
`x_sum` or `x_count` MUST be read from a histogram or a summary `x`, a
rule's, an earlier entry's or one a scrape shows, as the number it is
written with; one its source did not give MUST be no series. A `sum` with
`by` of a histogram MUST add its series up into one histogram for each set
of values, each bucket, the sum and the count, with no exemplars; a sum or a
count that one of them lacks, and a sum that is not finite, MUST be left
out. Histograms of a set that differ in their bounds MUST make no series of
that set and MUST be a failure of the entry under `error_mode: log`, while
the other sets make theirs. A result that is
NaN or infinite, a ratio over 0 among them, MUST make no series and MUST NOT
be a failure. A derived series MUST have no timestamp and no created
timestamp.

The entries MUST be computed in their order, and an entry MAY read an
earlier one; `hidden: true` MUST compute an entry for the later ones without
exporting it. Derivation MUST read the series as the rules made them —
after the rules' `value_map`, `scale` and `time_format`, the label value
maps and truncation — and MUST come before `transform.labels`,
`remove_labels`, `rename_labels`, `metrics_prefix` and name escaping, which
MUST apply to derived series as to every other: operands and `by` labels are
written as the rules write their names. Each exported derived series MUST
count against `limits.max_metrics`, a scrape past it failing as one whose
rules make too many does; a hidden entry's series MUST NOT be counted. The
derived series of a prometheus pass-through MUST be added without writing
to the decoded series.

At load the exporter MUST reject, naming the collector and the entry (by its
place, counted from 1, when it has no name): an entry without a name; a
name that is no valid metric name under the collector's `name_escaping`,
that is exported longer than `limits.max_metric_name_length`, that is a
rule's name, a `_bucket`, `_sum` or `_count` of a histogram or summary rule,
or another entry's; a `description` longer than `limits.max_help_length`;
no operation or more than one; a `sum` of fewer than two families without
`by`, a `difference` or `ratio` of other than two; `by` beside another
operation or a `sum` of other than one family, and a `by` label that is no
label name or is listed twice; an operand that is empty, the entry itself, a
later entry, a histogram but for a `sum` with `by`, a summary, a
histogram's `_bucket`, or, under every transform but
`python` and `prometheus`, neither a rule's name nor an earlier entry's; and
a hidden entry that no later entry reads. Under `python` and `prometheus`,
whose series are named at run time, an operand no rule names MUST be taken
and read from the series of that name each scrape makes; a family of it a
scrape shows to be a histogram or a summary that the entry cannot read, or
the `_bucket` of a histogram, MUST make no series of the entry and MUST be a failure of the entry under `error_mode: log`, logged and
counted in `http_exporter_rule_failures_total` under the entry's name, a
series every entry MUST have from 0. Under those two, an exported entry
whose name is a family of the series the scrape made MUST make no series,
MUST leave that family as the scrape made it, MUST NOT fail the scrape on
the duplicate series its own would have been, and MUST be a failure of the
entry as a histogram operand is; a later entry that reads it MUST read no
series. An operand the scrape has no series of MUST give the entry no
series and MUST NOT be a failure. A debug probe's report MUST mark each
derived family it lists as derived, with its operation and operands, MUST
NOT mark so a family of an entry that failed for its name, and MUST list
the exported entries that gave no series apart from the rules, each with
the operands that had no series in the scrape, `operand x: no series`,
those of an entry it reads among them.

## 18.2 Metrics per item

For the `jq`, `yq` and `css` transforms a metric MAY set `items`. For `jq` and
`yq` it is a jq expression
selecting the things the metric is about. The value expression and every label
expression MUST then be evaluated once per item, with the item as `.` and the
whole document as `$root`, instead of as parallel streams over the whole
document paired by position. Parallel streams drift: a label expression that
yields nothing for one element shifts every later value onto the wrong series.
Without `items`, a label expression yielding no value MUST leave the label off
every series, one value MUST apply to every series, and one per series MUST
pair by position; any other count MUST fail the metric under its `error_mode`,
naming the label and the counts, rather than export mislabelled series.

Such a metric fails as a whole, and MUST be reported as one failure: no
series of it MUST be exported; under `log` and `ignore` exactly one failure
MUST be counted for it, and logged under `log`, being the failure of the rule
and not of any of its values; and under `fail` the scrape's error MUST be that
failure. What fails a rule without `items` as a whole MUST be, in this order:
its expression failing at any of its values (`metric "m" expression: …`);
then the first of its labels, as the rule lists them, whose expression fails
at any of its values, which gives another count than none, one or one per
series (`label "a" gave 7 values for 4 series, so they cannot be paired; give
one value, or one per series, or set items to evaluate labels per element`),
or which gives a series a value that is an object or a list
(`metric "m" labels: …`). A value that fails by itself — missing, no number,
its series lacking a required label — MUST be counted and reported as that
value's failure only where nothing fails the rule as a whole, whichever is
met first; under `fail` the first such value MUST then be the scrape's error.
The exporter MAY take the values one at a time and stop at the first series
past `limits.max_metrics` (§ 20), which then is the scrape's failure; to tell
whether the rule fails as a whole it MUST NOT keep the values it reads.

```yaml
metrics:
  - name: server_cpu
    items: .servers[]
    expression: .cpu
    labels:
      - name: server
        expression: .name
      - name: site
        expression: $root.site
```

For one item, the value expression and each label expression MUST produce at
most one value; more MUST be an error naming the expression. A missing or null
value MUST be that item's missing metric, handled by `required` and `error_mode`
as for any other metric, and the other items MUST be unaffected under `ignore`
and `log`. A missing or null label MUST leave that label off the series,
unless it is required (§ 18.1). An
`items` expression that selects nothing MUST be a missing metric when the metric
is required and produce nothing otherwise.

A selector with `:nth-child`, `:nth-last-child`, `:nth-of-type` or
`:nth-last-of-type` MUST count the children of an element once in a walk of the
document, not once for each of them, and MUST match what cascadia matches.

For `css`, `items` is a CSS selector choosing the elements the metric is
about, typically table rows, and the value expression and every label
expression MUST be CSS selectors matched within one item at a time. Within an
item each MUST match at most one element, the rest of this section applying as
for jq: a value selector matching nothing is that item's missing metric, and a
label selector matching nothing leaves the label off. Items MAY be nested in
one another — `items: div` over nested divs, `li` over nested lists — and a
selector then matches within an item everything beneath it, the items nested
in it included. Matching a selector within every item MUST cost what the
items' subtrees hold, each node matched once, and not the depth of the
nesting times that. Without `items`, a
css metric is one series, whose value is the text of the element the
expression selects; an expression matching more than one element MUST be a
failure of the rule, handled by its `error_mode`, and the error SHOULD point
to `items`. No series of the rule may be exported when it fails that way. A
label selector could only read text that is part of the number: a css metric
with an `expression` label and no `items` MUST be rejected at startup, and its
static `value` labels are unaffected. `items` on any other transform MUST be rejected
at startup.

Every transform MAY define one `transform.pre_script`. The exporter MUST run
it exactly once per scrape, after decoding and before evaluating the metric
array. The script receives `data`, `response`, `target`, and `collector`; it
MAY mutate `data` or replace it by assigning a new value to `data`. JSON/YAML,
CSV, and text receive decoded values; HTML/XML receive raw document text and
the exporter MUST parse the returned text again before CSS/XPath extraction.
The pre-script uses the same timeout, output limit, and Python restrictions as
Python metric scripts. A pre-script failure is a transform error.

A pre-script MUST produce its result in the variable `data`. The exporter
reads `data` back after the script runs, so a script that computes a value and
leaves it in another name discards its work silently: the transform then runs
against the untouched decoded response and the collector appears to be
mis-extracting rather than misconfigured. Replacing `data`, mutating it by key
or attribute, augmenting it, binding it as a loop or `with` target or with an
assignment expression (`(data := ...)`), deleting from it (`del data["x"]`),
and calling a method that mutates it all satisfy this.

A part of `data` under another name is `data` still, and changing it MUST
satisfy the rule as changing `data` does: a name assigned a part
(`rows = data["rows"]`, `rows = data.get("rows") or []`), the target of a
loop or a comprehension over `data` or a part of it, `enumerate`, `sorted`
and the like between them or not (`for row in data["rows"]: row["cpu"] =
...`), and a name bound to a part of one of those in turn. Handing `data`
or such a part to a function the script defines MUST satisfy it too, since
the function may change what it is handed. A copy does not: `dict(data)`,
`list(data["rows"])` and `data.copy()` under another name are other
objects, binding a part's name anew changes nothing, and a builtin or a
module's function handed `data` reads it.

Reading `data` MUST NOT satisfy it, however thoroughly the script reads. A
method call counts only when the method mutates its receiver: `data.update(...)`
and `data["rates"].append(...)` produce `data`, while `data.items()`,
`data.get(...)` and `data.copy()` are reads. A script that reads `data` at
length and assigns its result to another name is the mistake this rule exists to
catch, and treating any method call on `data` as a mutation would let exactly
that script start.

This MUST be enforced as a configuration error rather than a scrape error. The
exporter MUST refuse to start when a configured pre-script never produces
`data`, MUST reject such a configuration on reload with the last valid
configuration left active, and MUST report the offending collector by name. It
MUST report every faulty script in one message rather than only the first.

The same check MUST reject a Python syntax error in any configured script,
including a `python` transform script, so a script that cannot compile is caught
before the exporter serves traffic. A `python` transform emits through
`metric(...)` rather than `data` and MUST NOT be required to produce it.

Enforcing this requires parsing the script, so a configuration that contains any
Python MUST be checked with the configured interpreter and MUST fail to start
when that interpreter is unusable, with an error naming its path and why it
failed, followed by what it wrote to stderr only when it wrote anything. A configuration containing no Python MUST NOT
invoke an interpreter at all, so a deployment that uses none is unaffected.
One check of a configuration MUST start the interpreter once, whether its
scripts are sound or faulty and however many collector files it reads: the
collector file a faulty script is reported against (§ 5.0) MUST be found by
the name of the script's collector, not by checking each file's scripts
again.

A pre-script that returns a mapping or a sequence produces structured data. When
the collector's transform reads structured data — `jq` or `yq` — the exporter
MUST treat that result as the decoded response
and MUST NOT reject the collector because of the response's original format. The
decoded format becomes JSON for the rest of the scrape, whatever the response
originally was. This lets an unstructured response be reshaped once in Python
and then declared with the ordinary `metrics` array, so a collector that needs
Python only to parse its response keeps the same configuration shape as every
other collector.

The promotion MUST NOT apply when the transform consumes the original response
format. `csv`, `regex`, `css`, `xpath`, `prometheus`, and `python` MUST continue
to receive the decoded format they already require, and a pre-script returning a
scalar MUST leave the decoded format unchanged for every transform. A structured
transform whose pre-script returns a scalar MUST still be rejected with the
existing response-format error.
