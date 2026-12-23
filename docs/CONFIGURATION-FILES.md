# Configuration — Anchors, collector files, defaults, the environment, sizes, the target allocator and related pages

This is a part of [Configuration](CONFIGURATION.md), whose
[Contents](CONFIGURATION.md#contents) lists the sections of every part.

---

## Reusing settings with YAML anchors

Collectors of one API often share their request, transform and rule
settings. YAML anchors let you write them once: `&name` marks a value,
`*name` repeats it, and `<<: *name` merges a mapping into another. A
top-level key that begins with `x-` belongs to the file: the exporter
ignores it, whatever it holds. That makes it the place for the shared parts:

```yaml
x-weather-request: &weather_request
  type: http
  path: /v1/forecast
  allowed_schemes: [https]
  retry: {attempts: 1, backoff: 2s}

x-location-labels: &location
  - name: latitude
    expression: .latitude | tostring
  - name: longitude
    expression: .longitude | tostring

collectors:
  - name: weather_current
    request:
      <<: *weather_request
      query: {current: temperature_2m, latitude: "{{param_latitude}}", longitude: "{{param_longitude}}"}
    transform: {type: jq}
    metrics:
      - name: weather_temperature_celsius
        expression: .current.temperature_2m
        labels: *location
  - name: weather_daily
    request:
      <<: *weather_request
      query: {daily: temperature_2m_max, latitude: "{{param_latitude}}", longitude: "{{param_longitude}}"}
    transform: {type: jq}
    metrics:
      - name: weather_daily_max_celsius
        expression: .daily.temperature_2m_max[0]
        labels: *location
```

An anchor can also be placed where it is first used, as the Open-Meteo
example's `labels: &location` is on its first metric. An `x-` key is for
content that no collector uses as it is.

- A key written beside `<<:` replaces that key of the merged mapping
  entirely (`query` above, or a `request` set beside a merged collector); it
  is not merged into it. For the limits, retries and target policies that
  most collectors of a file share,
  [defaults](#defaults-for-the-collectors-of-a-file) apply key by key.
- Anchors also work in collector files and the
  [static target file](STATIC-TARGETS.md#the-target-file), each file
  separately: an anchor in one file cannot be used in another.
- Aliases and merge keys work in every mapping of the three files, including
  a collector's `cache` and a static target's `request`. What a merge brings
  in is read as if it were written out: a key the block does not take is
  refused, and a `path` or `body` merged into a target's `request` replaces
  the collector's.
- A key may itself be an alias of an anchored name: with
  `x-names: [&ttl ttl]`, `cache: {*ttl : 1m}` sets `ttl`, as YAML reads it,
  in those blocks as anywhere. An unknown key written this way is refused by
  the name its anchor holds. An alias of `<<` is the text `<<`, not a merge,
  and therefore an unknown key.
- A key is text, a number, a boolean or null. A key written as a list or a
  mapping (`? [a, b]`), or an alias of one, is refused at its line in all
  three files, even in an `x-` block that nothing uses: `line 3: a mapping
  key is a sequence; only scalar keys (text, numbers, booleans, null) can be
  read`.

An `x-` key is ignored only at the top level. Anywhere else it is an unknown
key like any other, and so is a bare `x-`. With
[environment expansion](#environment-variables) on, a `${NAME}` in an `x-`
block that nothing uses is left alone, so its variable does not have to be
set. One in a block that an alias uses is expanded where the block is used.
The published [schemas](CONFIGURATION.md#editor-support) accept top-level `x-` keys too.

## Collector files

A long list of collectors is easier to maintain in several files: one per
team, per application or per ConfigMap key. List them under
`collector_files`:

```yaml
collector_files:
  - shared.yaml             # one file
  - collectors.d/*.yaml     # every file the pattern matches
collectors:                 # optional when collector_files supplies them
  - name: local_status
    ...
```

Each collector file holds a `collectors` list and, optionally,
[`defaults`](#defaults-for-the-collectors-of-a-file) for them, and nothing
else:

```yaml
# collectors.d/payments.yaml
collectors:
  - name: payments_api
    request:
      type: http
      path: /status
    transform:
      type: jq
    metrics:
      - name: payments_queue_depth
        expression: .queue.depth
```

- **Paths.** An entry is a path or a glob pattern (`*`, `?`, `[...]`),
  resolved against the directory of the configuration file, not the working
  directory. An absolute path is used as it is. A path must exist; a pattern
  may match nothing, so an empty directory of collector files is accepted. A
  directory is not a file: write `collectors.d/*.yaml`. A file matched by
  two entries is read once. The configuration file itself is never read as a
  collector file, so `*.yaml` next to it is safe. However, another YAML file
  in the same directory, such as a static target file, would be read and
  refused, so a subdirectory or a naming pattern such as
  `collectors-*.yaml` is better practice. The Helm chart mounts its static
  target file in a separate directory, so in the chart's configuration
  directory `*.yaml` matches only the collector files of `config.data`.
- **Only collectors.** Any key in a collector file other than `collectors`
  and `defaults` (`web`, `otlp`, a misspelt `colectors`, or a nested
  `collector_files`) is an error that names the file, the key and its line.
  The exporter-wide settings belong to the configuration alone, so a file of
  collectors can never change them. A file that is empty or has an empty
  `collectors` list is an error too.
- **Order.** The configuration's own collectors come first, then each entry's
  files in the order listed, with a pattern's matches in file name order.
- **Validated together.** The merged collectors are validated exactly as if
  they had been written in the configuration: defaults, expressions, Python
  scripts, and everything in
  [Checked when the configuration loads](CONFIGURATION.md#checked-when-the-configuration-loads).
  A mistake found in a collector names the collector file that defines it,
  in the error and, when it rejects a reload, as the log line's `file`. The
  same applies to a fault the interpreter finds in the collector's Python,
  as in `collector file /etc/exporter/collectors.d/payments.yaml: collector
  pay pre_script has a Python syntax error on line 3: invalid syntax`. A
  configuration needs at least one collector across all files; with
  `collector_files`, its own `collectors` key may be omitted.
- **Unique names.** A collector name must be unique across the configuration
  and every collector file; see [Collectors](CONFIGURATION.md#collectors).
- **Environment variables.** With `--config.expand-env`, `${NAME}` references
  are expanded in collector files as in the configuration.
- **Reloading.** With `--config.watch`, editing, adding or removing a
  collector file reloads the configuration, even though the configuration
  file itself did not change. The files watched are those the configuration
  file lists, even while it is refused: a configuration that adds a
  collector file with a mistake in it reloads once that file is fixed,
  without another change to the configuration. Starting the watch reloads
  nothing. A reload that would break any rule above is rejected, and the
  last valid configuration stays active.
- **Checking.** `--dry-run` reads the collector files too and lists them under
  `details.collector_files` of its `config` entry.
- **Defaults.** A collector file's `defaults` apply to its own collectors,
  and the configuration's to the configuration's; see
  [Defaults for the collectors of a file](#defaults-for-the-collectors-of-a-file).

`prometheus-universal-exporter --config.collector-file-schema` prints the JSON
Schema of a collector file, published as
[`configs/collector-file.schema.json`](../configs/collector-file.schema.json). Start a collector
file with this line:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/eenchev/prometheus-universal-exporter/main/configs/collector-file.schema.json
```

The editor then checks it the way it checks the configuration, including
that it has no key other than `collectors` and `defaults`.

## Defaults for the collectors of a file

A file of many similar collectors repeats the same limits, retries and
target policies in each. A top-level `defaults` block states them once:
every collector of the same file takes each key of the block that it does
not set itself. The configuration file and each
[collector file](#collector-files) have their own block, which applies to
the collectors of that file only. The configuration's block does not reach
the collectors of a collector file, or the other way round.

```yaml
# collectors.d/payments.yaml
defaults:
  request:
    allowed_targets: ["*.payments.example"]
    retry: {attempts: 2, backoff: 1s}
  limits: {max_metrics: 2000, max_label_value_length: 200}
  error_handling: {on_fetch_error: log}
  failure_backoff: {initial: 1m}
collectors:
  - name: payments_api
    request: {type: http, path: /status}
    transform: {type: jq}
    metrics:
      - name: payments_queue_depth
        expression: .queue.depth
  - name: payments_ledger
    request:
      type: http
      path: /ledger/status
      retry: {attempts: 5}          # backoff 1s still comes from defaults
    limits: {max_metrics: 10000}    # max_label_value_length 200 still applies
    transform: {type: jq}
    metrics:
      - name: payments_ledger_lag_seconds
        expression: .lag
```

- **The keys.** `defaults` sets the keys of `request.tls`, `request.retry`,
  `request.max_response_bytes`, `request.allowed_targets`,
  `request.denied_targets`, `request.proxy_url`,
  `request.proxy_basic_auth_file`, `request.proxy_resolve`, `limits`,
  `error_handling`, `failure_backoff` and `cache`, each written as a
  collector writes it.
  These are settings that are the same for collectors of different request
  types and decoders or, for the proxy, that depend on where the exporter
  runs. Any other key, whether a collector's (`metrics`, `request.path`,
  `request.type`, a key specific to one request type) or unknown, is refused
  when the configuration loads, with an error that names the key and its
  line. So is a value of the wrong kind.
- **Proxy credentials.** The `proxy_basic_auth_file` of a block that also
  sets `proxy_url` is for that proxy only: a collector that writes its own
  `proxy_url`, another proxy or `direct`, does not take it. Without a
  `proxy_url` in the block, the credentials are for the collectors that
  name their own proxies, and a collector that writes `proxy_url: direct`
  does not take them
  ([A collector's own proxy](REQUESTS-CONNECTIONS.md#a-collectors-own-proxy)). A
  collector that sends its requests to a
  [`unix_socket`](REQUESTS-CONNECTIONS.md#over-a-unix-socket) or a
  [FastCGI](REQUESTS-CONNECTIONS.md#fastcgi) application takes none of
  the proxy keys, nor
  [`proxy_resolve`](REQUESTS-CONNECTIONS.md#who-looks-the-name-up), and one
  that writes `proxy_url: direct` does not take `proxy_resolve`.
- **Key by key.** A collector takes every key of the block that it does not
  write itself, at every depth. One that writes `limits.max_metrics` keeps
  the block's other limits, and one that writes `retry.attempts` keeps the
  block's `retry.backoff`.
  - A key the collector writes is its own whatever its value, so
    `cache: {ttl: 0s}` answers every probe of that collector from the
    target. A key written `""` counts as omitted, as everywhere, and is
    taken from the block.
  - A list is one key and is replaced as a whole: a collector's own
    `allowed_targets` is the list it is held to, never combined with the
    block's.
  - A `request.tls` or `failure_backoff` written in `defaults`, even empty,
    turns TLS, or the backoff with its own defaults, on for every collector
    that does not write it. A collector that must never back off writes
    `failure_backoff: {enabled: false}` and takes none of the block's
    `failure_backoff` keys. `enabled: false` in `defaults` itself, which
    would give every collector the same as leaving `failure_backoff` out,
    is refused.
  - A `request.retry` written in `defaults`, even empty, is a retry block
    written for every collector that writes none, which matters to a type
    that retries unless told otherwise, as
    [`gcpmonitoring`](GCPMONITORING.md) does. A collector that writes its
    own block, `retry: {}` included, still takes the block's retry keys it
    does not write: one that must not retry whatever the defaults say writes
    `retry: {attempts: 0}`.
  - A key merged in with `<<:` counts as written where the merge puts it, in
    a collector and in `defaults` alike.
- **Request types.** A key of `request` applies only to the collectors whose
  request type takes it, so collectors of several types can share one file:
  `retry` does not reach a `dns` collector, nor `retry.statuses` a `grpc`
  one. A key that applies to no collector of the file (none of their types
  takes it, or each that does sets it itself or turns the backoff off) would
  be a setting that nothing uses. It is refused, once for a block and its
  keys, as `defaults.request.retry applies to no collector of the file:
  request.retry does not apply to request.type "dns" of its collectors;
  remove it from defaults`. So is a `defaults` block in a
  configuration file that defines no collectors of its own.
- **Checked once, and with each collector.**
  - A value that is wrong whatever collector takes it (a negative limit, an
    unknown error policy, more than 10 retry attempts) is refused once, with
    an error that names the block, as `defaults.limits.max_metrics is -1,
    and a limit must not be negative; leave it out, or 0, for the default`,
    preceded by the collector file when it is in one.
  - A value that is wrong for one collector, such as an allowed target that
    is not a bucket name for an `s3file` collector, or a
    `failure_backoff.max` shorter than the `initial` the block gives, is
    refused with that collector. The error ends by saying where the value is
    written: `(failure_backoff.initial comes from the defaults of the
    file)`. A warning about such a value says the same; it is logged at load
    and listed in the [dry run](DEBUGGING.md#dry-run), like the warning that a `POST`
    collector's `retry.attempts` makes no retries.
  - The problems with the keys of the block itself are reported together, in
    file order. While the block is refused, the collectors of its file are
    not checked, because without the values it was meant to give them they
    would be refused for the wrong reasons.
- **The collectors are what count.** A collector is validated, compared on a
  reload and keyed in the [response cache](RUNNING.md#response-caching) with the
  values it took, as if it had written them. Moving a value from every
  collector into `defaults` changes no collector. Changing a default changes
  each collector that takes it, which is what
  [What a reload changed](RUNNING.md#what-a-reload-changed) lists and what drops their
  cached results.
- **Everything else as before.**
  [Environment variables](#environment-variables) are expanded in `defaults`
  as anywhere in the file. The [target allocator](ALLOCATOR.md) carries the
  files as written, including `defaults`. A
  [static target](STATIC-TARGETS.md) scrapes through the collector with the
  defaults it took. The [Collectors page](DEBUGGING.md#debugging-on-the-collectors-page), which reads one
  collector, accepts no `defaults` key. The [dry run](DEBUGGING.md#dry-run) lists under
  `details.collector_defaults`, for each collector that took any, the keys
  it took. Both [schemas](CONFIGURATION.md#editor-support) accept `defaults` with these keys
  only.

## Environment variables

A configuration file is usually committed to version control, and some of
what belongs in it is not: an internal hostname, a tenant identifier, a
token. With `--config.expand-env`, the exporter substitutes `${NAME}`
references from its own environment before it parses the document:

```yaml
collectors:
  - name: example
    request:
      type: http
      path: ${API_PATH}
      headers:
        Authorization: Bearer ${API_TOKEN}
```

```sh
API_PATH=/v1/status API_TOKEN=... \
  prometheus-universal-exporter --config.file=config.yaml --config.expand-env
```

Expansion is off by default, deliberately. A configuration is full of dollar
signs that are not references (a regex metric rule, a jq expression, a
Python pre-script), and expanding them by default would silently rewrite the
operator's own text. With the flag off, everything in the file means exactly
what it says.

Even with the flag on, only the braced form is a reference. `$VAR` is left
exactly as written, so `expression: '\$([0-9]+)'` and shell-style text in a
pre-script keep working. Write `$$` for a literal dollar: `$${NOT_A_REFERENCE}`
is kept as `${NOT_A_REFERENCE}`.

A reference to a variable that is not set is a startup error, not an empty
string:

```text
config.yaml: environment variable "API_TOKEN" not set; --config.expand-env
requires every ${NAME} it finds to be defined
```

An empty substitution would produce a document that parses and is wrong,
such as a collector with no path or credentials that are silently blank,
and the exporter would serve it. Every missing name is listed at once.

A variable that is set to an empty string is a deliberate choice and is
substituted normally. As the whole of a value, `X-A: ${A}`, it is the value
written `""`, which loads or is refused exactly as `X-A: ""` would be, not a
key with nothing after its colon.

**Where references are expanded.** A reference is expanded where the
document holds it as a value: a value or a key, quoted or not, whole or part
of a longer one. The variable is always exactly that value.

- A token that contains ` #`, or starts with `*`, `&` or `[`, and quotes,
  backslashes and line breaks all arrive as written. The value is written
  back quoted where YAML would otherwise read it differently, and left
  unquoted where it reads the same, so a number stays a number.
- A boolean stays a boolean too. At a key that accepts text only, such as a
  `name`, write the reference in quotes, `name: "${NAME}"`. Otherwise a
  variable set to `true` or `1` is
  [refused](CONFIGURATION.md#checked-when-the-configuration-loads) as the boolean or the
  number it then is.
- A reference in a comment is left alone, whether the variable is set or
  not.
- All of this applies in a flow collection too, where a bare reference is
  not valid YAML until it is expanded:
  - alone, as in `regions: [${PRIMARY}, ${SECONDARY}]` or `{token: ${TOKEN}}`;
  - as part of a longer value, as in `{Authorization: Bearer ${TOKEN}}`;
  - beside quoted values, as in `{X-Name: "x", X-Token: ${TOKEN}}`.

  Reading such a file changes no other value in it. A reference in a block
  value, or after a comma in an unquoted description, expands to the
  variable's value exactly as in a file without a flow collection.
- It also applies after an anchor, as in `&base ${BASE}`, and for values
  that YAML reads specially on their own, such as `-` or an empty string: a
  key is always written quoted, and so are an empty value and `-`.
- A variable supplies a value and never structure: `headers: ${ALL_HEADERS}`
  is one string, not a mapping.
- A block value (`|` or `>`) is expanded in every line, also when its header
  specifies the indentation, as in `|2`.
- Two places cannot take every value. A block value takes only a value
  without line breaks and control characters, and the error names the
  variable that has one. An unquoted value folded over several lines is
  refused. Quote the reference there, as in `"${NAME}"`.
- A literal `$${NAME}` in a flow collection must be quoted, because its
  braces are not valid YAML there.
- Errors name the line numbers of the file as you wrote it.

`--config.watch` expands again on every reload, so a reload cannot silently
replace a working configuration with literal references.

The static target document has its own flag, `--static-targets.expand-env`,
which works the same way. `--config.expand-env` does not apply to it, so
either file can take values from the environment while the other is used as
written. See [Static targets](STATIC-TARGETS.md#environment-variables).

Environment references are fixed when the file is read. For a value that
changes per scrape, such as a tenant in the URL path, use a
[path parameter](REQUESTS-PATH-PARAMETERS.md#path-parameters), `{{param_tenant}}`, which the
probe fills in. The two syntaxes never overlap, and a path parameter's
default can itself be an environment reference.

## Sizes

Every setting that is a number of bytes (`max_response_bytes`,
`limits.max_output_bytes`, `max_total_bytes`) takes either a number of bytes
or a number with a unit:

| Written | Bytes |
| --- | --- |
| `1048576` | 1048576 |
| `1e6`, `1000000.0` | 1000000 |
| `512KiB`, `512 KiB` | 524288 |
| `10MB` | 10000000 |
| `64MiB` | 67108864 |
| `1.5GiB` | 1610612736 |

`kB`, `MB`, `GB` and `TB` are powers of 1000. `KiB`, `MiB`, `GiB` and `TiB`
are powers of 1024. `B` or no unit means bytes. The unit is case
insensitive, and a fraction of a unit is rounded down to whole bytes.
Anything else fails to load, with an error that names the value and its
line:

- text that is not a size, such as `lots`;
- a negative size, such as `-1`;
- a fraction without a unit, such as `1.5`, because there is no half byte;
- space around the size in quotes, such as `" 10MiB"`;
- a size of 2^63 bytes (`8388608TiB`) or more, which is more than a size can
  hold.

The [schema](CONFIGURATION.md#editor-support) flags the same spellings except the last: the
range is checked when the configuration loads.

**Minimum sizes.** The response limits, `request.max_response_bytes` and
`limits.max_response_bytes`, are at least 1 KiB when they are set. A size
without a unit is a number of bytes, so a limit under a kibibyte is one
whose unit was left out: `max_response_bytes: 10`, meant as 10 MiB, would
fail every scrape. A smaller limit fails to load, and the schema flags it,
as for `limits.max_output_bytes` below.

`limits.max_output_bytes` bounds an answer of a
[Python worker](PYTHON.md#how-scripts-run) and is 1 MiB when it is left out
or `0`. When it is set, it is at least 38 bytes, the answer of a script that
emits no metric. A smaller value (`26`, `2.6e1`, `"26"`, `26B`, `0.02KiB`)
fails to load. The schema flags it too:

- written as a number, from 1 to 37, however YAML writes the number;
- written as text, in quotes or with a unit, by the digits of its number.
  `20B`, `"26"` and `0.01KiB` are therefore flagged. `0.5B`, which rounds
  down to no byte, is `0`, the default, for both the exporter and the
  schema.

`limits.max_script_memory` (at least 32 MiB when it is set) and
`otlp.batch_max_bytes` (at least 64 KiB in a block that is switched on) are
held to their minimum in the same way.

**Numbers without quotes.** A number of bytes written without quotes is the
whole number it equals, however YAML writes the number. `1e6`, `1E6`, `+1e6`
and `1000000.0` are a million bytes, and `2.5e8` is 250000000. The same is
true at every other key that takes a whole number, such as
`limits.max_metrics`, and for the schema, which receives the number and not
how it was written.

- The number is read by its digits, not as the nearest floating-point
  number, so `9007199254740993.0` is that many bytes.
- What is not a whole number of bytes is refused, by the schema too: a
  number with a fraction (`1.5`, `1e-1`) and `.inf`.
- A whole number that no size can hold is refused for what it is, however it
  is written: `-1e3` and `-1.0` as negative, like `-1000`, and `1e19` and
  `9223372036854775808.0` as too large, like `9223372036854775808`.
- In quotes a number is text, and text must be a whole number of bytes or a
  number with a unit. `"1e6"` and `"1.0"` are refused, by the schema too.
- The schema cannot check a number's range, or digits beyond the seventeen
  or so that a floating-point number holds. A fraction written that far out
  (`1.00000000000000000001`) reaches the schema as the whole number, and is
  refused when the configuration loads.

**Over the limit.** A response over `max_response_bytes` fails the scrape.
When the target declared its size in `Content-Length`, the response is
refused before the body is read, with `response size 5000 exceeds limit
1024`. When it did not, the scrape fails with `response size exceeds limit
1024` once reading passes the limit. The limit counts the decompressed
answer. A `grpc` collector with `descriptors: reflection` holds the files of
its reflection query to the same limit, or to 10 MiB when the limit is
smaller ([gRPC](GRPC.md#descriptors)).

## Configuration from the target allocator

With `--allocator.url`, the exporter takes its configuration from the
[target allocator](ALLOCATOR.md) (`pue-allocator`) instead of from its own
files. This is allocator mode.

The allocator holds the configuration, its collector files and the static
targets. It splits the static targets among the exporters that heartbeat to
it, and serves each exporter its bundle: the configuration with its
collector files, and its share of the static targets. The exporter writes
the bundle into `--allocator.cache-dir` and loads it there as it loads
mounted files. `--config.expand-env`, `--static-targets.expand-env`,
`--config.watch` and `SIGHUP` therefore work as without the allocator, on
the files in the cache directory.

```sh
prometheus-universal-exporter \
  --allocator.url=http://pue-allocator:9116 \
  --allocator.cache-dir=/var/cache/pue
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--allocator.url` | none | The allocator's `http://` URL. It turns allocator mode on. |
| `--allocator.cache-dir` | none, required | The directory the bundle is written into and loaded from. A restart starts with the bundle the exporter installed there. |
| `--allocator.member` | the host name | This exporter's name among the allocator's members: in Kubernetes the pod's name, which the host name is. |
| `--allocator.advertise` | an address of the host, listen port | `host:port` Prometheus is told to send this exporter's probes to: the `--web.listen-address` host when it is one address and not a loopback one, or else the host's first address that is not, IPv4 first, with the listen port. An IPv6 address may be written without brackets, `fd00::12:8080`, as a pod's `$(POD_IP):8080` is in an IPv6 cluster. |
| `--allocator.token-file` | none | A file holding a bearer token sent with every request to the allocator, read again for each, so a rotated Secret takes effect at once. |
| `--allocator.capacity` | `1` | This exporter's share of the targets' weight against the other members', from 0.1 to 100 with at most three decimals, said in every heartbeat: a member of capacity 2 is given about twice the weight of one of capacity 1. A change takes effect, as a restart does, once the allocator's member list has held for its `--settle` ([Weights and capacity](ALLOCATOR.md#weights-and-capacity)). |

`--config.file` and `--static-targets-file` cannot be given with
`--allocator.url`, and the other `--allocator.` flags cannot be given
without it. The start is refused with exit status `2` and an error that
names both flags. Files that a configuration names, such as CA files,
descriptor sets, `known_hosts` and credential files, are not in the bundle.
They are mounted on the exporter as without the allocator, at the paths that
the configuration names.

**Heartbeats.** The exporter heartbeats to the allocator at the interval
that the allocator gives in its heartbeat answers (its
`--heartbeat.interval`). The interval is 10 seconds until an answer gives
one, and the shortest one when the answering instances differ
([Members and allocation](ALLOCATOR.md#members-and-allocation)). The
exporter has no setting for it.

- It heartbeats to every address that the URL's host name resolves to, so
  two instances of the allocator behind a headless Service both receive it.
  Each address has its own schedule, so an instance that hangs delays only
  the heartbeats to itself.
- Each heartbeat reports which bundle generation the exporter has in force,
  and whether it refused the last one.

**Bundles.** The exporter requests its bundle with a request that the
allocator holds for up to 30 seconds until the bundle changes.

- A new bundle is written beside the one in force, checked as a reload would
  check it, and put in place by replacing one symbolic link. Nothing that
  reads the directory therefore finds part of one bundle and part of
  another. The exporter then reloads it, with `"trigger":"allocator"` in the
  log.
- Each file, the bundle's directories and the cache directory are synced to
  disk before the link is replaced, and the cache directory again
  afterwards. A crash therefore leaves either the previous bundle or the
  whole new one.
- A bundle that does not load, or that names a file also as a directory of
  another (`a` and `a/b`), is refused. The one in force stays, the refusal
  is logged and reported in the next heartbeat, and the bundle is not
  requested again until the allocator has another.
- A bundle whose reload is refused, when the previous files cannot be put
  back, is a failure to write: the exporter puts them back before it tries
  again.

**Failures.** A request or write that fails is tried again after a wait that
doubles from one second to 30, and a heartbeat does not shorten that wait. A
failure repeated at every try is logged once; for heartbeats, once for each
allocator address. An allocator that has just started answers `503` until
its member list has formed. That is not a failure: the exporter keeps what
it has and asks again when the allocator's `Retry-After` says.

**Shutdown.** On `SIGTERM` or `SIGINT` the exporter tells the allocator
immediately that it is shutting down, before
[`--web.shutdown-delay`](RUNNING.md#shutting-down), so that its share of the targets
moves to the others at once. It takes no new bundle from then on, and scrapes
its last share until the delay has passed
([Handover](ALLOCATOR.md#members-and-allocation)). A heartbeat already on its way is waited for first, so
that none saying otherwise reaches the allocator afterwards. Once the probes
have finished, the exporter waits for a bundle that it is writing to be put
in force or refused before it exits.

**Starting.** An exporter whose cache directory holds a bundle that it
installed, and that loads, starts with it immediately and is ready, whether
or not the allocator answers.

- At the start the exporter removes what a write interrupted by a crash or a
  kill left in the cache directory. Without a bundle that it installed, it
  also removes a `config.yaml` or `static-targets.yaml` there, such as one
  put there by hand, and starts without a configuration. The cache directory
  belongs to the exporter and is not a place to put files for it. Other
  files are left alone.
- An exporter without a bundle, or whose bundle does not load, waits for the
  first one. `/health` answers. `/ready` answers `503` (`not ready: no
  configuration yet: waiting for the allocator`). Every other endpoint
  (`/probe`, the self-metrics, the static targets endpoint, the landing and
  Collectors pages and `/-/reload`) answers `503` with `no
  configuration yet: waiting for the allocator at <url>`, whatever the
  method.
- `web.basic_auth` comes with the bundle. Until one is in force the exporter
  cannot tell whom to let in, and it lets in no one instead of everyone. The
  cost is that the self-metrics, which would show the allocator's sync
  errors, are not served while it waits; the log says why each sync failed.
  An exporter that starts with a bundle from its cache directory has its
  credential from the start.
- The first bundle makes the exporter ready. When the allocator sends again
  the bundle that did not load, it is checked and reloaded where it lies,
  not written again, and stays there when it is refused.

The [self-metrics](SELF-METRICS.md#target-allocator) show how the exporter
keeps up with the allocator.

`--dry-run` with `--allocator.url` checks the bundle in the cache directory,
which is the one a restart would start with. It fails when there is none, or
when the `config.yaml` there is not one that the exporter installed. It
changes nothing there.

## Related pages

- [DECODERS.md](DECODERS.md), [METRICS.md](METRICS.md),
  [FAILURES.md](FAILURES.md), [RUNNING.md](RUNNING.md) and
  [DEBUGGING.md](DEBUGGING.md) — the rest of the configuration's reference.
- [PYTHON.md](PYTHON.md) — the Python transform and pre-script API.
- [REQUESTS.md](REQUESTS.md) — the request URL and the `Host` header, redirects, HTTP/2, retries, accepted statuses, pagination, rate limiting, restricting targets, TLS and per-scrape overrides.
- [LOCALFILE.md](LOCALFILE.md) — the `localfile` request type.
- [GRAPHITE.md](GRAPHITE.md) — the `graphite` request type and decoder.
- [GRPC.md](GRPC.md) — the `grpc` request type.
- [SSHFILE.md](SSHFILE.md) — the `sshfile` request type.
- [SQL.md](SQL.md) — the `sql` request type.
- [DNS.md](DNS.md) — the `dns` request type.
- [TLSCERT.md](TLSCERT.md) — the `tlscert` request type.
- [NTP.md](NTP.md) — the `ntp` request type.
- [KUBERNETES.md](KUBERNETES.md) — the `kubernetes` request type.
- [S3FILE.md](S3FILE.md) — the `s3file` request type.
- [REDIS.md](REDIS.md) — the `redis` request type.
- [TCP.md](TCP.md) — the `tcp` request type.
- [LDAP.md](LDAP.md) — the `ldap` request type.
- [SSHEXEC.md](SSHEXEC.md) — the `sshexec` request type.
- [ICMP.md](ICMP.md) — the `icmp` request type.
- [SNMP.md](SNMP.md) — the `snmp` request type.
- [SMTP.md](SMTP.md) — the opt-in `smtp` request type.
- [MODBUS.md](MODBUS.md) — the opt-in `modbus` request type.
- [MQTT.md](MQTT.md) — the opt-in `mqtt` request type.
- [WEBSOCKET.md](WEBSOCKET.md) — the opt-in `websocket` request type.
- [FTP.md](FTP.md) — the opt-in `ftp` request type.
- [IMAP.md](IMAP.md) — the opt-in `imap` request type.
- [POP3.md](POP3.md) — the opt-in `pop3` request type.
- [RADIUS.md](RADIUS.md) — the opt-in `radius` request type.
- [WHOIS.md](WHOIS.md) — the opt-in `whois` request type.
- [SIP.md](SIP.md) — the opt-in `sip` request type.
- [AMQP.md](AMQP.md) — the opt-in `amqp` request type.
- [NATS.md](NATS.md) — the opt-in `nats` request type.
- [KAFKA.md](KAFKA.md) — the opt-in `kafka` request type.
- [IPMI.md](IPMI.md) — the opt-in `ipmi` request type.
- [MONGODB.md](MONGODB.md) — the opt-in `mongodb` request type.
- [JMX.md](JMX.md) — the opt-in `jmx` request type.
- [GCPMONITORING.md](GCPMONITORING.md) — the opt-in `gcpmonitoring` request type.
- [MODBUSRTU.md](MODBUSRTU.md) — the opt-in `modbusrtu` request type.
- [BACNET.md](BACNET.md) — the opt-in `bacnet` request type.
- [OPCUA.md](OPCUA.md) — the opt-in `opcua` request type.
- [SOLARMANV5.md](SOLARMANV5.md) — the opt-in `solarmanv5` request type.
- [CHRONY.md](CHRONY.md) — the opt-in `chrony` request type.
- [GNMI.md](GNMI.md) — the opt-in `gnmi` request type.
- [AUTHENTICATION.md](AUTHENTICATION.md) — credentials for the target, logging in to it, and credentials for the exporter itself.
- [ENDPOINTS.md](ENDPOINTS.md) — what each endpoint takes and answers.
- [FLAGS.md](FLAGS.md) — every command-line flag.
- [SELF-METRICS.md](SELF-METRICS.md) — the exporter's own metrics.
- [STATIC-TARGETS.md](STATIC-TARGETS.md) — targets the exporter scrapes itself and serves on the static targets endpoint.
- [ALLOCATOR.md](ALLOCATOR.md) — the target allocator, `pue-allocator`.
- [OTLP.md](OTLP.md) — OTLP export.
- [LOGGING.md](LOGGING.md) — the log format.
