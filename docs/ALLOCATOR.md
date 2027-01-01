# Target allocator

`pue-allocator` is a small server that runs beside several exporter replicas
and decides which replica does what.

- It serves every replica started in allocator mode (`--allocator.url`) the
  same configuration and the replica's own share of the static targets, as
  one versioned bundle.
- It serves Prometheus the probe targets through HTTP service discovery, each
  already pointed at a replica.

Every replica holds the whole configuration, so any replica can answer any
probe: routing a probe to "its" replica only saves connection pools and
cache.

The allocator only decides. Every scrape and every probe still goes straight
between Prometheus, the replicas and the targets, and when the allocator is
down the replicas keep their last bundle and Prometheus its last service
discovery answer.

It keeps nothing on disk. The same input files and the same heartbeats give
the same bundles and the same answers, so a restarted allocator, or a second
instance beside the first, answers as the first did. What a
[discovery source](#discovering-targets) finds is input too, and two
instances asking it each on its own timer could find different targets.
Instances with a discovery source therefore run as peers: one leads and asks
the sources, and the others take what it found
([Instances with discovery](#instances-with-discovery)).

## Running it

The allocator is built beside the exporter: `make build` leaves it in
`bin/pue-allocator`, the release archives carry it, and the container image
has it at `/bin/pue-allocator`, beside the exporter. Run the image with
`--entrypoint /bin/pue-allocator`, or the pod with
`command: ["/bin/pue-allocator"]`. When running it that way under Docker,
also give it `--no-healthcheck`: the image's `HEALTHCHECK` asks the
exporter's `/ready` on port 8080
([Health checks](RUNNING.md#health-checks)), which the allocator does
not serve.

It is built with the same request types as the exporter, because it checks
the configuration that it serves with the exporter's loader. An allocator
built with only some request types refuses a configuration that uses
another, as such an exporter does.

```sh
pue-allocator \
  --config.file=/etc/pue/config.yaml \
  --static-targets.file=/etc/pue/static-targets.yaml \
  --probe-targets.file=/etc/pue/probe-targets.yaml
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--web.listen-address` | `:9116` | Where the API, the [status page](#status-page), `/metrics`, `/health` and `/ready` are served, over plain HTTP. |
| `--config.file` | `/etc/prometheus-universal-exporter/config.yaml` | The configuration the replicas are served, with the collector files it lists. |
| `--static-targets.file` | none | The static target file, split among the replicas. |
| `--probe-targets.file` | none | The probe targets file, served to Prometheus at `/v1/sd/<job>`. |
| `--web.token-file` | none | A file holding a bearer token every request but `/health` and `/ready` must carry, read again when it changes, so a rotated Secret takes effect without a restart. The status page, `/v1/status` and `/metrics` also take it as the password of Basic auth, for a browser ([Status page](#status-page)). |
| `--web.allowed-hosts` | none | Without `--web.token-file`, host names, comma-separated, or globs such as `*.example.com`, by which the allocator may be reached besides IP addresses, `localhost`, names of one label and names under `svc`, `local`, `internal`, `lan`, `home`, `home.arpa`, `intranet`, `corp` and `private`. Any other name is refused with `403` without a token, since a page of another site could point it at the allocator ([DNS rebinding](AUTHENTICATION.md#dns-rebinding)). An entry that is no name stops the allocator with exit status `2`. |
| `--config.watch-interval` | `1m` | How often the input files are read again for changes, at most `24h`; `0` reads them once. |
| `--members.settle` | `15s` | How long a changed member list must hold before targets move, at most `1h`. |
| `--members.heartbeat-interval` | `10s` | How often the replicas heartbeat, from `1s` to `2m`, which the allocator tells them in every heartbeat answer; a replica not heard from for three intervals, the member TTL, stops being a member ([Members and allocation](#members-and-allocation)). |
| `--allocation.balance-factor` | `1.25` | How far above its fair share of the targets' weight, the total times its part of the members' capacity, a member's load may go before a target that hashes to it goes to the next member, from 1 to 10 with at most three decimals ([Weights and capacity](#weights-and-capacity)); the chart's `allocator.balanceFactor`. |
| `--members.max` | `1000` | How many live members the allocator takes; a heartbeat of a new member beyond them is answered `429`. |
| `--members.same-version` | off | Keep out of the member list every exporter whose version, as its heartbeats say it, is not the allocator's, or that says none ([Exporters of another version](#exporters-of-another-version)). |
| `--discovery.refresh-interval` | each kind's own | How often a [discovery source](#discovering-targets) that sets no `refresh_interval` is asked, from `1s` to `24h`, whatever its kind. Left out, or `0`, each kind keeps its own default: `1m` for `file_sd` and `http_sd`, `30s` for `kubernetes` and `dns_sd`, `5m` for `gcp_projects` and `opcua_find_servers`, `10m` for `bacnet_who_is` and `solarman_scan`, and `10s` for an [observer](DISCOVERY-RULES.md#observers). A source's `timeout` is held to it as to a `refresh_interval` written ([How fast changes reach the exporters](#how-fast-changes-reach-the-exporters)). |
| `--discovery.max-targets` | `10000` | How many targets one answer of a [discovery source](#discovering-targets) may hold, for a source that sets no `max_targets`; an answer with more is refused. |
| `--runtime.memory-limit-ratio` | `0` | Set the Go memory limit to this share of the container's memory limit, from 0.1 to 1, as the [exporter's flag](RUNNING.md#memory) does; `0` leaves it off. The chart sets `goMemLimit.ratio`, `0.8`. |
| `--peers` | none | The allocator instances to run beside, as `host:port` entries, comma-separated: a name, resolved to every address it has every `--peers.check-interval`, or an IP address. List every instance, this one included, so each finds its own address among them. The instances are then peers, of which only the leader asks the discovery sources ([Instances with discovery](#instances-with-discovery)). |
| `--peers.count` | the entries of `--peers` | How many instances there are to be, this one included, of which a leader needs a majority ([Electing the leader](#electing-the-leader)). It may be left out only when every entry of `--peers` is an IP address. Only with `--peers`. |
| `--peers.self` | none | This instance's address as its peers reach it: an IP address, taking the port of `--web.listen-address`, or `ip:port`. Left out, the instance finds itself among its peers' addresses by asking them. Only with `--peers`. |
| `--peers.check-interval` | `2s` | How often each instance resolves `--peers`, checks every other instance and, as a follower, starts a fetch of the leader's snapshot when none is under way, from `500ms` to `1m` ([Instances with discovery](#instances-with-discovery)). Only with `--peers`. |
| `--peers.check-timeout` | `1s` | How long a check of another instance, and a lookup of a `--peers` name, may take, from `100ms` to less than `--peers.check-interval`. Only with `--peers`. |
| `--peers.failure-threshold` | `3` | How many checks in a row an instance must fail before it stops being live, and how many rounds a leader that cannot renew its votes leads on, from 1 to 20; a follower whose snapshot fetches fail, or leave it holding other targets than the leader, as many times in a row logs so once. Only with `--peers`. |
| `--peers.snapshot-timeout` | `30s` | How long a follower's fetch of the leader's snapshot may take, besides the 10s for which the leader may hold it until the snapshot changes, from `--peers.check-timeout` to `5m`. Only with `--peers`. |
| `--self-metrics.file` | none | A YAML file of the allocator's own metrics, read at the start: `groups` switches each group of `/metrics` on or off, and `otlp`, the exporter's `otlp` block for metrics alone, sends them over OTLP ([Metrics](#metrics)). A file that does not check stops the allocator with exit status `1`. |
| `--log.level` | `info` | `debug`, `info`, `warn` or `error`. Every line is JSON, as the exporter's. |
| `--healthcheck` | off | Ask the allocator at `--web.listen-address` whether it is ready (`GET /ready`), or with `--healthcheck=health` whether it is alive (`GET /health`), and exit `0` on `200` or `1` otherwise, within 5 seconds, without starting it or reading its files; for a container health check, as the exporter's [`--healthcheck`](RUNNING.md#health-checks). The chart's `healthProbes.mode: exec` runs it. |
| `--version` | | Print the version and the request types of the build, and exit. |
| `--print-schema` | | Print the JSON Schema of a file, for editors, and exit: `static-targets`, the static target file, with `discovered_targets`; `probe-targets`, the probe targets file; or `self-metrics`, the file of `--self-metrics.file`, `configs/allocator-self-metrics.schema.json`. |

Input files that are refused at the start stop the allocator with exit
status 1, and a malformed command line with 2. Files that change while the
start reads them, as a ConfigMap being swapped does, are read again a second
later, up to five times in all, before the start gives up with exit
status 1.

`SIGTERM` or `SIGINT` shuts it down: `/ready` answers `503`, every long poll
is answered at once, and the server stops within ten seconds. An instance
among peers first keeps serving for a check interval plus two check
timeouts, 4s by default ([Instances with discovery](#instances-with-discovery)).

## Inputs

The allocator reads three files and checks them as the exporter checks its
own, with the exporter's loader, before it serves anything made from them.

- They are read again every `--config.watch-interval`. A change is put in
  force only when all three are accepted together.
- Files that are refused leave the last good ones in force, and are logged
  and counted once for as long as the refusal stays the same
  (`pue_allocator_reloads_total{result="failure"}`).
- The files are read before and after they are checked, and a change caught
  in between is read again at the next check, so what the replicas are
  served is exactly what was checked.

### The configuration

`--config.file` is a configuration in the exporter's own format
([Configuration](CONFIGURATION.md)), with its collectors, collector files,
limits, OTLP and every other setting a configuration holds. The replicas
are served it, and its collector files, as written. Beyond the exporter's
own checks:

- Each `collector_files` entry must be a relative path, or pattern, inside the
  configuration's directory: the bundle carries a collector file at its path
  relative to that directory, and the replica writes the bundle into a
  directory of its own. An absolute entry, or one that leaves the directory,
  is refused.
- No collector file may land on the bundle's own files, `config.yaml` and
  `static-targets.yaml`, and no pattern may match `static-targets.yaml`
  (`*.yaml` beside the configuration would): on the replica the share of the
  static targets lies beside the configuration. Keep collector files in a
  directory of their own, such as `collectors/*.yaml`.
- Names beginning with `..` belong to the replica's cache directory
  (`..data`, `..gen-<generation>`), and a collector file whose path begins
  with one is refused. The same goes for an entry of a directory and more
  whose directory could match such a name: one that begins with `..`, with a
  pattern character, or with a dot and a pattern character, as `*/x.yaml`
  does. On the replica it would match `..data/config.yaml` too. Begin such an
  entry with a directory's name.
- Files that the configuration names by path travel as paths, never as
  content. These are a grpc collector's descriptor files, a `protobuf`
  decoder's, a sql collector's `statement_file`, a rule's `value_map_file`,
  `otlp.tls` files, `web.basic_auth` files, credential files, and the files
  that a secret store logs in with and its `tls` files.
  - They must be mounted on every replica at the same path, as without the
    allocator, and need not be mounted on the allocator: it checks the
    configuration without opening them.
  - The checks that read them are made by the replicas when they load the
    bundle: a missing or unreadable file, a descriptor set without the
    collector's method, or a message that does not fit it. A replica that
    refuses a bundle for one of these keeps its last good bundle and
    reports the refusal in its heartbeats, which the allocator logs.
  - A grpc collector with `descriptors: protoset` or `proto` is therefore
    checked by the allocator for everything but its method and messages, and
    so is a static target's `message` for it. The built-in health service is
    checked in full.
- The allocator expands no `${NAME}` reference: it checks the files as
  written and serves them that way. A replica started with
  `--config.expand-env` expands the configuration and its collector files
  from its own environment, and one started with
  `--static-targets.expand-env` its share of the static targets. A
  reference in a value that the loader checks (a number, say, or a static
  target's scheme or host) is therefore refused by the allocator; write such
  values out.
- Python scripts are not run by the allocator; each replica checks its
  collectors' scripts when it loads the bundle, and reports a bundle it
  refuses in its heartbeats, which the allocator logs once.
- [`otlp.exporter_instance`](OTLP.md#the-exporter-instance), which names the
  replica on every OTLP resource it sends, takes its value, when the
  configuration writes none, on each replica: its `--allocator.member` name,
  the id it heartbeats with. The allocator leaves it as written.

### Static targets

`--static-targets.file` is a [static target file](STATIC-TARGETS.md) as the
exporter reads it, checked against the configuration. A target may set
`shard_key`: the allocator then allocates it by that key in place of its
name, so every target of one key lands on one replica and shares its pools.

```yaml
interval: 1m
targets:
  - name: db1_queries
    collector: pg_queries
    target: db1.internal:5432
    shard_key: db1
  - name: db1_locks
    collector: pg_locks
    target: db1.internal:5432
    shard_key: db1
```

A target may set `weight`, what it takes of a replica against the other
targets, and the file `default_weight`, the weight of a target that sets
none; both are 1 when left out ([Weights and capacity](#weights-and-capacity)).
Only the allocator reads them: it takes them out of the file before the
exporter's loader checks it, and a share carries none.

A replica's share is a static target file of its own. It has the file's
top-level keys (`interval`, `concurrency`) as written, and the targets of the
share in the file's order. Each target has its name written out, so a target
left to its default name, `<collector>_<index>`, keeps the name that the whole
file gives it. Aliases and merge keys are written out as what they stand for,
and the file's `x-` keys are left behind.

Beside `targets`, the allocator's static target file may have
`discovered_targets`, entries written once for every target a discovery
source finds ([Discovering targets](#discovering-targets)); `targets` may
then be left out.

The exporter's schema of the file, `configs/static-targets.schema.json`,
refuses `discovered_targets`, as the exporter does. The allocator's file has
a schema of its own, [`configs/allocator-static-targets.schema.json`](../configs/allocator-static-targets.schema.json),
printed by `pue-allocator --print-schema=static-targets`: the exporter's,
with `discovered_targets`. Start the file with

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/eenchev/prometheus-universal-exporter/main/configs/allocator-static-targets.schema.json
```

and an editor with the YAML language server completes and checks it as it
does the exporter's files ([Editor support](CONFIGURATION.md#editor-support)).

A credential read from a [secret store](AUTHENTICATION.md#secret-stores)
is read by the exporter a target is given to, each exporter keeping what it
read for `cache_ttl`: the allocator reaches no store, and needs neither a
store's login nor its CA file. Each exporter logs in to the store for
itself, so every replica needs what the store's login needs: the service
account, the role, the token.

What a Python script keeps in
[`state`](PYTHON.md#state-between-runs) is the exporter's that ran it, in
its memory: a target that moves to another exporter starts there from an
empty state, as after a restart.

A target that logs in ([`request.login`](AUTHENTICATION.md#logging-in-to-a-target))
is logged in to by the exporter it is given to, at its first scrape there;
an exporter given none of a collector's targets makes no login for it. A
`steps` login's `keep_file` on a volume the exporters share hands its token
and the values kept to the exporter a target moves to, and an `oauth2`
login's the refresh token that replaced its file's (see
[Logins and the target allocator](AUTHENTICATION.md#logins-and-the-target-allocator)).

### Probe targets

`--probe-targets.file` lists probe jobs: targets probed with one collector,
with the parameters and labels Prometheus should send and attach.

```yaml
probe_jobs:
  - name: websites
    collector: html_status
    params:              # sent as query parameters on every probe
      timeout: 10s
    labels:
      team: web
    targets:
      - https://shop.example
      - https://docs.example
  - name: databases
    collector: pg_health
    shard_key: address   # keep every probe of one server on one replica
    targets:
      - db1.example:5432
      - db2.example:5432
```

- `name` is required and unique, letters, digits, `_`, `.` and `-`: it is the
  job's path, `/v1/sd/<name>`.
- `collector` must be a collector of the configuration.
- `targets` must not be empty, unless the job has `discovery`. Each target
  is listed once, and each is checked as a static target's `target` is for
  the collector's request type: an `http` target is an absolute URL with a
  usable port.
- `discovery` lists sources whose targets are probed besides `targets`, and
  `target_template` makes a target of each address they find
  ([Discovering targets](#discovering-targets)).
- `params` are probe parameters (`timeout`, `path`, `param_<name>` and the
  others that the collector's request type takes), checked as a probe checks
  them. A parameter of another request type, a malformed one, `target`,
  `collector` and `debug` are refused, and a name must be a valid label
  name.
- `labels` go on every target of the job; one written `""` is left out.
  `instance`, which the allocator sets, and names starting with `__` are
  refused.
- `shard_key` is `target` or `address`.
  - `target`, the default, allocates each probe by its target as written.
  - `address` allocates it by the host and port that it reaches. For an
    `http` or `https` URL, that is its host and port, with `:80` or `:443`
    filled in when it names none, compared without case. For anything else,
    it is the target as written.
- `weight` is the weight of each of the job's targets, the file's top-level
  `default_weight` when left out, and 1 without either; `weight_label`, with
  `discovery`, names a label of the sources whose value is a discovered
  target's own weight ([Weights and capacity](#weights-and-capacity)).

The file may keep YAML anchors under top-level `x-` keys, as the exporter's
files may. Its schema, [`configs/probe-targets.schema.json`](../configs/probe-targets.schema.json),
printed by `pue-allocator --print-schema=probe-targets`, is for editors:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/eenchev/prometheus-universal-exporter/main/configs/probe-targets.schema.json
```

Both of the allocator's schemas are generated from the structs that it
decodes, as the exporter's are, and regenerated with `make schemas`. The
allocator's checks at load remain the last word, and also check what no
schema can, such as that a collector is one of the configuration's.

## Discovering targets

A large fleet need not be listed by hand. A probe job, or an entry of the
static target file's `discovered_targets`, may name discovery sources, and
the targets they find are allocated as written ones are: by the same
rendezvous hashing, into the same bundles and service discovery answers.

```yaml
probe_jobs:
  - name: websites
    collector: html_status
    labels:
      team: web
    targets:
      - https://shop.example         # written targets stay
    target_template: https://{{address}}/health
    discovery:
      - name: cmdb
        http_sd:
          url: https://cmdb.internal/prometheus/websites
          bearer_token_file: /etc/pue/cmdb-token
      - file_sd:
          files: [sd/websites-*.json]
```

```yaml
interval: 1m
targets:
  - name: legacy
    collector: node
    target: http://legacy.internal:9100/metrics
discovered_targets:
  - name: node                       # targets are named node_<address>
    collector: node
    target_template: http://{{address}}/metrics
    interval: 30s
    shard_key: address               # optional: allocate by the address
    labels:
      team: infra
    discovery:
      - kubernetes:
          namespaces: [monitoring]
          label_selector: app.kubernetes.io/name=node-exporter
          port: metrics
        labels:
          node: __meta_kubernetes_node_name
```

A `discovered_targets` entry is a static target without `target`, and with
`name`, `discovery`, and optionally `target_template` and `shard_key`. Every
other key (`collector`, `interval`, `request`, `labels`, `params`,
`export_via_otlp`, `otlp`) is the static target's own, written into every
target that the entry makes. It is checked at load as such a target, with
the address `192.0.2.1:9100` in place of a discovered one, or
`projects/sample-project` when its sources are all `gcp_projects`, or the
first shard when the first is a `gcp_shards` or a `kafka_shards`, so an
`http` or `websocket` collector without a `target_template` that makes a
URL is refused then. A `whois` collector's entry without a
`target_template` is checked with `example.com` instead, its targets being
the domains a `file_sd` or `http_sd` source lists.

**Names.** Each target that it makes is named `<name>_<address>`, with the
address escaped so that no two addresses share a name:

- a letter or digit stays, `.` is written `_`, and `:`, `-`, `[` and `]` are
  written `_3A`, `_2D`, `_5B` and `_5D`: `_` and their byte in upper-case
  hex. So `10.0.0.5:9100` makes `node_10_0_0_5_3A9100`,
  `node-1.example.com:9100` makes `node_node_2D1_example_com_3A9100`, and
  `[fd00::1]:9100` makes `node__5Bfd00_3A_3A1_5D_3A9100`;
- a shard of a [`gcp_shards`](#sources) source is named by its project's ID,
  with `_` for `-`, and its number, with as many digits as the count, so the
  names sort as the shards do: `projects/eu-monitoring/shards/3of16` makes
  `gcp_eu_monitoring_S03of16`. A folder's, an organization's or a
  domain-scoped project's keeps the escaped form before `_S`, as the broker
  of a [`kafka_shards`](#sources) source's does:
  `kafka1:9092/shards/3of16` makes `kafka_kafka1_3A9092_S03of16`;
- an address with any other character (an upper-case letter or `_`, say), or
  one whose escaped form would be longer than 128 characters, is written
  another way. It becomes its first 48 characters, lower-cased, with every
  character but a letter or digit written `_`, then `_X` and the first 16
  hex digits of its SHA-256. `Web_1.example:80` makes
  `node_web_1_example_80_X` and 16 hex digits;
- a target whose name the file already gives to a written target takes that
  second form too.

A name depends on the entry, the address and the file alone, never on what
else discovery finds, so a target keeps its name, and its `static_target`
label and its series, from one discovery to the next. For the same reason,
no entry's `name` may be another entry's followed by `_` (`node` and
`node_eu`, say), which is refused at load.

`shard_key` may only be `address`, which allocates each target by its
address, so the targets of several entries at one address share a replica;
left out, a target is allocated by its name. An exporter on its own reads
every kind of source and asks them itself
([Discovering targets](STATIC-TARGETS.md#discovering-targets)), so a file
of entries works with the allocator or without it.

`target_template` makes the target from the address a source found,
`{{address}}` standing for it; without one the address is the target. A
discovered target is checked as a written one is; one that is refused, or
that is listed already, is left out, and what is left out is logged once
while it stays the same.

### Observers and rules

In a build with the discovery rules, both files may also have `observers`,
named discovery sources of every kind, and a `kubernetes` one of a `role`:
pods, EndpointSlices, Services or nodes. A `discovered_targets` entry or a
probe job that names observers in place of `discovery` is a rule: it
matches the endpoints its observers find, by their fields (`match`), a jq
program (`when`) or the pods' and Services' annotations
(`from_annotations`), and makes a target of each, its fields filled into
the target, the labels and the parameters. Only the leader asks the
observers; every instance evaluates the rules itself, so the same snapshot
and files make the same bundles and service discovery answers on each.
`shard_key: endpoint` allocates every port of a pod to one replica, and
`weight_template` reads a target's weight from the endpoint. The shares
hold plain static targets. The status page lists the rules, and a rule of
the static target file has a view, `/?rule=<name>`, as an entry has. See
[Discovery rules](DISCOVERY-RULES.md).

### Sources

Each source sets exactly one of `file_sd`, `http_sd`, `kubernetes`,
`dns_sd`, `gcp_projects`, `gcp_shards`, `kafka_shards`, `bacnet_who_is`,
`opcua_find_servers` and `solarman_scan`, and may set the keys below. An exporter on its own reads
the same sources in its static target file
([Discovering targets](STATIC-TARGETS.md#discovering-targets)). A source of
`gcp_projects`, `gcp_shards`, `kafka_shards`, `bacnet_who_is`, `opcua_find_servers` or
`solarman_scan` finds the targets of one request type, and a build without that type, the
allocator's or an exporter's, refuses it, saying how to build with it.

- `name`, letters, digits, `_`, `.` and `-`, unique in its list; by default
  its kind and its place, such as `file_sd_1`. It names the source in the
  metrics and the logs.
- `labels`, labels set from the source's own: `zone: __meta_zone` gives each
  target the label `zone` with the value of its `__meta_zone`. A name
  starting with `__`, `job`, `instance` and `static_target` are refused.
- `max_targets`, how many targets one answer may hold, `--discovery.max-targets`
  by default; it bounds the leader's snapshot of the source on a follower
  too ([Instances with discovery](#instances-with-discovery)).

Each kind sets `refresh_interval`, how often the source is asked, at least
`1s`. Left out it is `--discovery.refresh-interval` when that is given, and
else the kind's own default below.

**`file_sd`** reads Prometheus file_sd files, JSON (`.json`) or YAML (`.yml`,
`.yaml`) lists of `{targets: [...], labels: {...}}`, from `files`, paths or
patterns relative to the directory of the file that names them. They are
read again every `refresh_interval`, `1m` by default, and a file is parsed
again only when its content changed.

**`http_sd`** asks `url`, an `http` or `https` URL without credentials, every
`refresh_interval` (`1m` by default) for the same JSON list as Prometheus's
HTTP service discovery does, sending `X-Prometheus-Refresh-Interval-Seconds`.

- `timeout`, no longer than the refresh interval, bounds the request. Left
  out, it is `10s`, or the refresh interval when that is shorter.
- `bearer_token_file` holds a token sent as `Authorization: Bearer`, read
  again at every refresh.
- `tls` is the exporter's `tls` block (`ca_file`, `cert_file`, `key_file`,
  `server_name`, `insecure_skip_verify`), for an `https` URL only. A `tls`
  block, even an empty one, beside an `http` URL is refused at load, because
  the request would never use it.
- Redirects are not followed, and an answer that is not `200` fails.
- A failure's text, as the log, the status page and `/v1/status` show it,
  gives the URL with the values of query parameters whose names read as
  credentials' masked, `?access_token=<redacted>`, as the exporter's logs
  show a target ([Logging](LOGGING.md#repeated-failures)). A `url` refused at
  load is shown the same way, and one that is not a URL at all is not shown.

**`kubernetes`** lists the `discovery.k8s.io/v1` EndpointSlices of the
cluster that the allocator runs in, every `refresh_interval` (`30s` by
default), with plain HTTPS requests to the API server.

- It connects at `KUBERNETES_SERVICE_HOST` and `KUBERNETES_SERVICE_PORT`, and
  verifies the server with the service account's `ca.crt`.
- It sends the account's token, read again at every listing so that a
  rotated token is used.
- Its `User-Agent` is `pue-allocator/<version>`, so the API server's audit
  log tells the allocator apart.
- It polls instead of watching. That keeps it small, and is enough for
  targets that move at the pace of a rollout.

- `namespaces` lists the namespaces to list, by default the allocator's own;
  `all_namespaces: true` lists them all, which needs a ClusterRole.
- `label_selector` is a Kubernetes label selector, checked at load.
- `port` is the endpoint port that the targets are at, by name, as the
  Service names it, or by number. Each ready endpoint's address at that port
  is a target, and with `include_not_ready: true` every endpoint's is. A
  slice without the port has none.
- `address_type` is the `addressType` of the slices taken: `IPv4`, the
  default, `IPv6`, or `any`, which takes every slice, `FQDN` ones included.
  A dual-stack Service has a slice of each family holding the same pods, so
  taking both would probe each pod twice.
- `timeout` is as `http_sd`'s, and bounds the whole listing (every page of
  every namespace and every page asked for again), not each request alone.

**Pages.** The slices are asked for 100 at a time, following the API
server's `continue` token. This keeps a page of large slices within the
16 MiB that an answer may hold: 100 slices of the EndpointSlice controller's
100 endpoints are about 10 MiB.

- A page larger than 16 MiB, as in a cluster that raises
  `--max-endpoints-per-slice`, is asked for again with the same `continue`
  token and half as many slices, down to one. The rest of the listing keeps
  the smaller size, and this is logged once at debug level with the size
  that the listing fell to.
- Each listing starts at 100 again, so nothing outlives it. The cost is the
  refused requests: at most seven, each read no further than 16 MiB.
- Only a single slice larger than 16 MiB cannot be listed, and it fails the
  source.

**Labels and permissions.** Each target has these meta labels, when they
have a value: `__meta_kubernetes_namespace`,
`__meta_kubernetes_endpointslice_name`,
`__meta_kubernetes_endpointslice_address_type`,
`__meta_kubernetes_service_name` (from the slice's
`kubernetes.io/service-name` label), `__meta_kubernetes_pod_name`,
`__meta_kubernetes_node_name`, `__meta_kubernetes_endpoint_hostname`,
`__meta_kubernetes_endpoint_port_name`, `__meta_kubernetes_endpoint_ready`,
and `__meta_kubernetes_endpointslice_label_<name>` for each label of the
slice, every character a label name cannot hold written `_`; of two labels
that one name stands for, the later in the names' order is taken. The allocator needs only `list` on `endpointslices` in the API group
`discovery.k8s.io`, because it neither gets one slice nor watches; the chart
grants only that ([On Kubernetes](#on-kubernetes)).

**`dns_sd`** looks `names` up in the DNS every `refresh_interval` (`30s` by
default), as Prometheus's `dns_sd_configs` does.

- `type` is the record type asked for: `SRV`, the default, `A` or `AAAA`.
- Each SRV record is a target at its target host, in lower case and without
  its trailing dot, and its port. A record whose target is `.`, which says
  that the service is not offered there, is no target.
- Each A or AAAA record is a target at its address and `port`, which `A` and
  `AAAA` require and `SRV` refuses, with an IPv6 address written in
  brackets (`[2001:db8::1]:9100`).
- A name is written once in the list, as a DNS name without a port or a
  scheme, and is asked as an absolute name, so the system's search domains
  are never appended to it.
- The names go to the system's nameservers or, when it is set, to `server`,
  `host` or `host:port` (port `53` by default).
- `timeout`, as `http_sd`'s, bounds the lookups of all the names together.
- A name that does not exist, or has no records of the type, gives no
  targets and is not a failure, so one service gone leaves the others. Any
  other failure of any name (a server failure, a refusal, or no answer in
  time) fails the whole answer, which keeps the targets of the last good
  one ([Failures and changes](#failures-and-changes)).
- A target that several names give, or that one name gives twice, is taken
  once, with the labels of the first name in `names` that gives it. The
  targets are sorted by address, so the same records give the same targets
  whatever order the server sends them in.
- Each target has the meta label `__meta_dns_name`, the name asked. An SRV
  target also has `__meta_dns_srv_record_target` and
  `__meta_dns_srv_record_port`: its record's target, as written in the
  address, and port.

```yaml
probe_jobs:
  - name: nodes
    collector: node_health
    target_template: http://{{address}}/health
    discovery:
      - dns_sd:
          names: [_metrics._tcp.eu.example.com, _metrics._tcp.us.example.com]
          server: 10.0.0.53:53         # optional: the system's resolver otherwise
        labels:
          service: __meta_dns_name
      - name: legacy
        dns_sd:
          names: [legacy.example.com]
          type: A
          port: 9100
          refresh_interval: 1m
```

**`gcp_projects`** lists Google Cloud projects with Resource Manager's
`projects.search` every `refresh_interval` (`5m` by default), for the
[`gcpmonitoring`](GCPMONITORING.md#discovering-the-projects) request type:

- each active project whose parent is one of `parents`, `folders/<number>`
  or `organizations/<number>`, or every active project the account may see
  without any, narrowed by `query`, more of `projects.search`'s query, such
  as `labels.env:prod`; a parent's direct children only, so a project in a
  folder under it is listed when that folder is a parent too;
- each is a target `projects/<project ID>`, with `__meta_gcp_project_id`,
  `__meta_gcp_project_number`, `__meta_gcp_project_parent`,
  `__meta_gcp_project_display_name` and `__meta_gcp_project_label_<name>`
  for each of the project's labels, named as a `kubernetes` source's are;
- the token comes from `credentials_file`, `GOOGLE_APPLICATION_CREDENTIALS`
  or the metadata server, and the account needs
  `resourcemanager.projects.get` on the projects, as the Browser role
  grants; `timeout`, as `http_sd`'s, bounds the listing, every page of it;
  `api_url` is the API's URL, `https://cloudresourcemanager.googleapis.com`
  unless set.

It is no observer's source.

There is no `relabel_configs`: the `labels` mapping takes the place of the
relabeling that would copy a meta label to a target label, and a probe
job's service discovery answer carries the `__meta_` labels for
Prometheus's own relabeling.

**`gcp_shards`** splits what a
[`gcpmonitoring`](GCPMONITORING.md#shards) collector reads through a scoping
project, so that every exporter reads a part of it. It asks nothing, and so
needs no credentials and has neither `refresh_interval` nor `timeout`:

- `targets`, up to 100 of `projects/<id>`, `folders/<number>` and
  `organizations/<number>`, are each split into `shards`, 1 to 1,000;
- each shard is a target such as `projects/eu-monitoring/shards/3of16`, with
  `__meta_gcp_shard_target`, `__meta_gcp_shard_target_id`,
  `__meta_gcp_shard` and `__meta_gcp_shards`: `projects/eu-monitoring`,
  `eu-monitoring`, `3` and `16`.

It is no observer's source either.

**`kafka_shards`** splits a large Kafka cluster in the same way, for a
[`kafka`](KAFKA.md#shards) collector, which has its keys and meta labels.

**`bacnet_who_is`** broadcasts a BACnet Who-Is every `refresh_interval`
(`10m` by default) to `broadcast`, the network's broadcast address, and each
device whose I-Am comes back to `listen` (`0.0.0.0:47808`) within `wait`
(`3s`) is a target for the [`bacnet`](BACNET.md#discovering-the-devices)
request type: `bacnet://<address>:<port>`, and `/<network>:<mac>` for a
device behind a BACnet router, which `global: true` asks too. Its labels are
`__meta_bacnet_device_instance`, `__meta_bacnet_vendor_id`,
`__meta_bacnet_max_apdu`, `__meta_bacnet_network`, `__meta_bacnet_mac` and
`__meta_bacnet_address`. A broadcast stays on its network, so the allocator
must be on the devices'. One port takes one listener: two `bacnet_who_is`
sources of one allocator need different `listen` ports, and no other BACnet
software of the host may hold `47808`.

**`opcua_find_servers`** asks the OPC UA discovery server at `url`,
`opc.tcp://host:port`, for the servers it knows with FindServers, every
`refresh_interval` (`5m` by default): each `opc.tcp` discovery URL of a
server is a target for the [`opcua`](OPCUA.md#discovering-the-servers)
request type, with `__meta_opcua_application_uri`,
`__meta_opcua_application_name` and `__meta_opcua_application_type`. A
server often gives its discovery URL as `localhost` or a host name of its
own, which the target then is as it is: set the server's discovery URL to an
address the exporters reach, or make it a static target.

**`solarman_scan`** broadcasts the scan of inverters' Solarman data loggers,
`WIFIKIT-214028-READ` to UDP port 48899, every `refresh_interval` (`10m` by
default) to `broadcast`, the network's broadcast address, and each logger
that answers within `wait` (`3s`) with its address, MAC address and serial
number is a target for the [`solarmanv5`](SOLARMANV5.md#discovering-the-loggers)
request type: `solarmanv5://<address>:8899/<serial>`. Its labels are
`__meta_solarman_serial`, `__meta_solarman_mac` and
`__meta_solarman_address`. As with `bacnet_who_is`, the allocator must be on
the loggers' network.

### Labels

A probe target's group in the [service discovery answer](#service-discovery)
has the labels that the allocator sets. It also has those that its source
gave it: the `__meta_` labels, which Prometheus drops after relabeling, and
those with a valid label name other than `job` and `instance`. It never has
another label starting with `__`, which would steer the probe itself. The
job's `labels` win over them, and a label that the job writes `""` takes a
discovered label away.

A static target an entry makes has the labels its source gave it but every
one starting with `__`, and `job`, `instance` and `static_target`; the
entry's `labels` win over them.
An entry's `otlp.labels_as_resource` is checked at load, with the entry's
own `labels`, before discovery has found anything: it names labels the entry
writes, not labels a source gives.

### Failures and changes

Each source answers on its own. A source that fails keeps the targets of
its last good answer; one that has never answered adds none. Before its
first member list, the allocator waits for every source's first answer
([Members and allocation](#members-and-allocation)); after it, a source
added by a reload that has not answered yet adds none while the rest are
served. An answer
with more targets than the bound, larger than 16 MiB, or that is not a list
of target groups is a failure. A failure is counted in
`pue_allocator_discovery_refreshes_total{result="failure"}` each time, and
logged once while it stays the same.

What a source finds is put in force as a reload is: a bundle changes only
when its share does, a static target no longer found leaves every share at
once, and one whose owner changes is handed over.

- A reload of the input files keeps running every source whose owner and
  settings it leaves alone, with what it found. A changed `shard_key`
  therefore moves discovered targets with
  [handover](#members-and-allocation) instead of dropping them.
- A source whose settings change (its `refresh_interval` or its
  `label_selector`, say) is replaced by one with the new settings. If the
  new source is of the same kind, has the same owner and keeps its name, it
  starts with what the old one found. The old targets then stay in force
  until the new source first answers. A failure before then keeps them, as
  any failure does, and is counted.
- A source renamed, or of another kind, starts with no targets.

### Instances with discovery

Without peers, each allocator instance would ask its sources on its own
timer. The instances could then hold different targets, and so different
bundles and service discovery answers. That would last for up to a refresh
interval, and for as long as one of them cannot reach a source. An exporter
replica heartbeats every instance and fetches its bundle from whichever
answers, and Prometheus asks whichever instance its request reaches. A
replica's bundle and a job's targets would therefore flip between them.

Instances with a discovery source therefore run as peers, each given
`--peers`: the name that every instance's address resolves to (such as the
chart's headless Service), or a list of their addresses. Without `--peers`,
an instance asks its sources itself, which is right for one instance alone;
instances with input files alone need no peers.

Every check interval, `--peers.check-interval` (2s), each instance resolves
`--peers` to its addresses and asks each other instance at `GET /v1/peer`,
with the API's token, within the check timeout, `--peers.check-timeout`
(1s). It looks every name of `--peers` up at once, all within one check
timeout, so a round takes at most two check timeouts, its lookups and its
checks, and a third for the votes of one that leads or stands to, however
many names are slow to answer or fail; a name whose lookup fails or runs out
of time keeps the addresses it resolved to last.

- An instance that answered is live until the failure threshold,
  `--peers.failure-threshold` (3), of checks in a row have failed, so one
  slow answer does not make it one that is gone. One that answers `503`, as an
  instance shutting down does, stops being live at once.
- An instance knows its own address from `--peers.self`, or else by asking:
  the address that answers with its own instance ID is itself.

An instance whose own address is not known, because `--peers` leaves it out
and no `--peers.self` gives it, or because the instance cannot reach itself,
logs an error once after the failure threshold's rounds: list every instance
in `--peers`, this one included, or give `--peers.self`.

#### Electing the leader

There are never two leaders, whatever a network split cuts off from what: an
instance leads only while it holds the votes of a majority of the instances,
its own included.

| Instances | A leader needs | Of which may be missing |
|---|---|---|
| 1 | 1 | 0 |
| 2 | 2 | 0 |
| 3 | 2 | 1 |
| 4 | 3 | 1 |
| 5 | 3 | 2 |

The number of instances is `--peers.count`, how many there are to be, and not
how many are found: a missing instance may be missing from DNS too. When more
are found, as while a rolling update runs a new instance beside the old ones,
the majority is of those. An instance found at two addresses, as with a name
that has an IPv4 and an IPv6 address for each, is one instance: it is counted,
shown and asked for its vote once. An address that never answered counts as an
instance.

With too few live, no instance leads. None asks the discovery sources, and
each goes on serving the targets discovered last, its input files, and
heartbeats. So with two instances, one going away stops the discovery of new
targets until it is back, and nothing else. **Run three instances for
discovery to go on while one is missing.** A fourth adds nothing to that.

- The leader asks every live instance for its vote at every round, at `POST
  /v1/peer/vote`. An instance votes for one instance at a time, and holds
  its vote for that one for a tenth longer than the leader counts it.
- The leader counts a vote for the failure threshold times a check interval
  and a check timeout, plus a check timeout: 10s with the defaults, from
  before it asked. When it can no longer renew a majority it stops leading by
  its own clock, before any of its voters may vote for another instance.
- While none leads, the live instance with the lowest address stands: IPv4
  addresses before IPv6, each ordered by its bytes, so `10.0.0.9` comes
  before `10.0.0.10`, then by port. One that sees no majority live is passed
  over. Instances that do not know their own address stand only when none
  that does can, the one of the lowest ID first.
- A leader stays: an instance with a lower address that comes later follows
  it.
- Votes are kept in memory. An instance that has just started may have voted
  before, so it votes only once such a vote has run out, 11s with the
  defaults. Only a leader that already holds its address's vote gets it at
  once, so an instance that restarts does not end the leading. Instances that
  all start together therefore elect their first leader after those 11s.
- An instance that starts while none leads forms no member list
  ([Members and allocation](#members-and-allocation)): it knows nothing of the discovered
  targets, and the replicas keep their last bundle rather than losing them.

What the majority cannot cover is a number of instances that is not the real
one. Give every instance the same `--peers.count`, and change it by restarting
them one at a time. On Kubernetes, when most of the pods are on nodes that the
control plane cannot reach, it starts others in their place while the old ones
may still run, cut off with each other. Those two groups can each be a
majority, until the nodes are back. Spread the pods over nodes and zones
(`allocator.topologySpreadConstraints`) so that no one failure cuts off most
of them.

#### Following the leader

Only the leader asks the discovery sources. Every other instance, a follower,
fetches the leader's snapshot at `GET /v1/peer/snapshot?wait=10s`, what each
of its sources last found, and puts it in force as a source's answer would
be, in place of asking the sources itself. The instances so expand the same
input files with the same discovered targets, and serve the same bundles, of
the same generations, and the same service discovery answers. A follower
keeps what it holds of a source that has not answered on the leader.

The snapshot also lists the static targets that the leader drains because a
change of the discovered targets moved them, each with its member and how
much longer it drains there. A follower drains those, for what is left of
them, instead of working out its own.

- The leader puts its sources' answers in force one at a time, as they come,
  and each may move static targets, which then drain
  ([Weights and capacity](#weights-and-capacity)). A follower that takes
  several answers at once from one snapshot sees only where the targets
  were and where they are, and would drain other targets, or none, so the
  bundles of the members that had them would differ.
- A target that the follower drains for a reason of its own (a member list
  or input files that changed) keeps draining, for the longer of the two.
  It is listed in the follower's own snapshot as the leader's drain while
  the leader's lasts, so the two snapshots agree; the follower's own drain
  goes on after that.
- The drains are part of the snapshot's digest, so instances that found the
  same targets but drain other ones, as one that led before may,
  are told apart, and the follower takes the leader's.
- Each drain carries an incarnation, which the leader changes each time it
  makes the drain, makes it again or puts it off, and which stays the same
  while the drain counts down. The follower takes it with the drain, and it
  is part of the digest while the seconds left are not. A target that
  returns to the member draining it, which ends the drain, and moves away
  again before the follower's next fetch, drains anew there for a whole
  interval: the follower is sent the snapshot, not a `304`, and drains it
  as long, so its old owner does not stop scraping it sooner on the
  follower than on the leader. While a new owner has not yet reported the
  target, the leader puts its drain off every heartbeat interval, and the
  follower fetches the whole snapshot each time.

A snapshot writes each source's targets as the target groups that it
answered, with a group's labels once instead of once for each of its
targets, so it is about the size of the sources' answers. It may be up to
16 MiB for each of the follower's sources, the bound of one answer, and a
fetch may take the snapshot timeout, `--peers.snapshot-timeout` (30s), where
a check takes the check timeout.

- The fetch is a long poll: the leader holds it for up to 10s while the
  follower holds what the leader does, and answers it as soon as that
  changes. A change therefore reaches a follower at once. After a snapshot,
  the next fetch starts at the follower's next check, so changes that follow
  one another closely send it at most one snapshot every check interval. The
  snapshot timeout runs on top of the wait, and again from the moment that
  the answer begins.
- A follower that comes to hold something else while its fetch is held, as
  after a reload of its input files, gives the fetch up within a check
  interval and asks again.
- The snapshot is sent gzipped, as Go's client asks, which shrinks it to
  a fifth or less; the size bound is of the unpacked snapshot. A fetch
  whose `If-None-Match` names what the follower already holds is answered
  `304`, without the snapshot.
- The fetch runs beside the checks, one at a time, so a leader that hangs
  while it writes its snapshot delays none of them. The follower goes on
  checking every check interval, and when the leader stops being live, it
  cancels the fetch.
- A fetch that fails puts the next fetch from that leader off: a check
  interval after the first failure in a row, twice as long after each next
  one, up to 30s (or the check interval, when that is longer). A snapshot
  that cannot be had, larger than the follower takes or cut short by the
  snapshot timeout, is so not asked for, and sent again, every check
  interval. The checks go on meanwhile, a fetch that works again ends the
  wait, and a new leader's snapshot is fetched at once.
- A source's targets in the snapshot are checked as its own answer is, and
  held to the follower's `max_targets` for the source, or
  `--discovery.max-targets`. More targets than that, an empty target, or a
  label with an invalid label name refuses them, as the source's failure,
  logged and counted in
  `pue_allocator_discovery_refreshes_total{result="failure"}`, and the
  source keeps what the follower holds of it.

A snapshot names each source by its owner (the probe job or the
`discovered_targets` entry), its kind and its name, not by its settings.
During a rolling update that changes a source's settings, the new instances
therefore still take the old leader's targets for it.

- Sometimes a source is in the follower's input files but not in the
  leader's, as a new one is while a changed ConfigMap has reached the
  follower's pod but not yet the leader's. The follower then asks that source
  itself, as a leader would, until the leader's snapshot has it. Its targets
  are therefore not missing from the follower's bundles meanwhile.
- A fetch names, in `If-None-Match`, the digest of what the follower holds,
  not of the snapshot that it took last, and the leader answers `304` only
  when the two are the same. Whatever made them differ since (a changed
  ConfigMap that reached the leader's pod first, or the follower's own
  sources answering while it led for a moment), the next fetch brings the
  snapshot and puts it right.
- A follower whose input files differ from the leader's in their discovery
  sources holds other targets after taking the snapshot.
  `pue_allocator_snapshot_age_seconds` then grows, and after the failure
  threshold's fetches in a row, the follower logs so once, until the two
  agree again.

When the leader goes away, the others elect the next one, as long as they are
a majority. A leader that shuts down gives its votes back, so that is at the
next check. One that stops answering is replaced once its votes have run out
and the failure threshold's checks of it have failed: within about 15s with
the defaults, 11s for the votes, a check interval and a round of checks. A
leader that is cut off from the majority stops leading within 10s.

- The new leader starts asking the sources, and serves the targets of the
  snapshot that it took last until each source first answers, as for a
  source whose settings a reload changed, so the targets never leave the
  bundles.
- An instance that comes to lead without the targets of every source, as one
  that starts just when the leader goes may, first takes the snapshots of the
  other instances that answer, one after another, the lowest first, until it
  holds every source's targets.
- A follower that cannot fetch the leader's snapshot keeps serving the one
  that it took last, never nothing. After the failure threshold's failures
  in a row it logs so once, and `pue_allocator_snapshot_age_seconds` tells
  how old its snapshot is ([Metrics](#metrics)).

An instance shutting down answers `/v1/peer` with `503` from the first
signal, and keeps serving for a check interval plus two check timeouts, 4s
by default, which is one round of every peer's lookups and checks after a
check that was under way, before its server
stops. Meanwhile `/ready` answers `503`, a bundle long poll is answered at
once, and heartbeats, bundles, service discovery answers and its snapshot
are served as before. Every peer therefore sees it shutting down at its next
check, and the next instance can be elected at once instead of after the
failure threshold's refused connections. Instances being replaced one at a time, as
in a rolling update, therefore keep the targets.

`pue_allocator_peers` below `pue_allocator_peers_needed` says that too few
instances are live for a leader, and a maximum of `pue_allocator_is_leader` of 0
that there is none, which an alert can watch:

```promql
max(pue_allocator_is_leader) == 0
```

#### Leader-only metrics

Every instance holds the same allocation. Only the leader serves it in
`/metrics`, so a Prometheus scraping every instance, as the chart's
ServiceMonitor does, has one series of `pue_allocator_assigned`, and a `sum`
over the instances counts each target once. There is no flag for it: a
follower always serves what is its own alone, whatever
`--self-metrics.file` switches on.

- A follower answers `200` with the reloads of its own input files,
  `pue_allocator_reloads_total`, and the peers' families:
  `pue_allocator_is_leader` (`0`), `pue_allocator_leader{peer}`,
  `pue_allocator_peers`, `pue_allocator_peers_needed`,
  `pue_allocator_peer_up{peer}`,
  `pue_allocator_leader_changes_total`, `pue_allocator_snapshot_age_seconds`
  and `pue_allocator_peer_failures_total`, then its `runtime` and `otlp`
  groups, which are its own process's. It serves none of the members, the
  allocation or the discovery sources: the `allocation` and `discovery`
  groups are the leader's alone. Each follower therefore stays observable,
  and a cluster whose instances all answer `pue_allocator_is_leader 0`,
  whose sum is then 0, has no leader.
- The allocation's series are the leader's alone, one of each. When another
  instance comes to lead, they come from it from its next scrape on, with
  its `instance` and `pod`. A query that leaves those labels out, or takes
  the `max` without them (as the examples do), reads on across the change.
  The change shows as a gap of a scrape or two, and a counter starting again
  from the new leader's count. The OTLP export of the allocator's metrics
  sends what `/metrics` serves, so it follows the role in the same way.
- While no instance leads, and before its first check, an instance counts as a
  follower.

A follower's [status page](#status-page) is likewise short: it names the
leader by its address, shows what it holds of the leader (*From the
leader*: the snapshot, its fetches, the targets it holds of the discovery
sources, or found itself while it led, and the exporters it hears) and the instance itself and its peers,
with the peers' series, and leaves the members, the spread and the
discovery sources to the leader's page. Only its diagram is whole: it draws
the exporters too, by the heartbeats the follower receives itself.
`/v1/status` gives
`"partial": true` with `members`, `spread` and `sources` `null`, and
`follower` with what the card shows, but for the targets found while it led. The page asks for the instance's role,
`/?format=role`, every round of the peers' checks, but no more often than
every 5s and no less often than every 15s, whether it refreshes itself or
not, and loads itself again as soon as the role changes: a
follower that comes to lead shows the whole page at once, and a leader that
comes to follow the short one. An instance alone, without `--peers`, is
its own leader and serves everything.

## Members and allocation

A replica in allocator mode heartbeats to the allocator every heartbeat
interval with its id, the address that Prometheus should send its probes to,
and the generation of the bundle that it has in force.

**The interval.** The interval is the allocator's `--members.heartbeat-interval`,
10s by default, and only the allocator's. Every heartbeat answer says it,
and the replica heartbeats at it from the next heartbeat on, so the two
sides cannot disagree, and the exporter has no setting for it.

- Until an answer says one, as before the first answer, the replica
  heartbeats every 10s.
- It keeps an interval outside `1s` to `2m` within those bounds, so a bogus
  answer can neither make it heartbeat without pause nor fall silent.
- When the instances say different intervals, as during a rollout that
  changes it, it takes the shortest, so each instance hears it within its
  own interval. An instance that does not answer, or says none, changes
  nothing.
- A new interval takes effect at once, for the heartbeats and the lookup
  alike: the next follows it after the last, or at once when that is past.
  A replica told a shorter interval therefore also finds an instance that
  has just started within it.

**Several instances.** A replica heartbeats every instance of the allocator
([On Kubernetes](#on-kubernetes)), each on a schedule of its own. An
instance that is slow to answer, or hangs, delays only the heartbeats to
itself, and the others hear the replica every interval. A heartbeat to an
instance, and the lookup of the instances' addresses, made every interval,
are given up on after 5s, or the interval when that is shorter. A lookup
that fails keeps the addresses that it resolved to last.

**Late heartbeats.** A heartbeat that the replica gave up waiting for can
still reach the allocator after a later one. Each heartbeat therefore
carries the name of the replica's process, random and made at its start,
and a sequence number counting that process's heartbeats from 1.

- The allocator applies a heartbeat only when its sequence is greater than
  that of the last one that it applied from the same process.
- A late heartbeat therefore neither undoes a later one nor puts a replica
  that said it is shutting down back among the live members.
- A restarted replica, a new process with the same id, is taken at its first
  heartbeat, and a late heartbeat of the process that it replaced is not.

**Live members.** The replicas heard from within the member TTL, three
heartbeat intervals (30s by default), and not shutting down, are the live
members, so a replica outlives two heartbeats lost in a row. A replica that
says it is shutting down stops being live at once, so no probe is routed to
it any more. It leaves the member list at once too, and its static targets
go to the others while it still scrapes them ([Handover](#members-and-allocation)
below).

Any other change to the live members takes effect once it has held for
`--members.settle`: a replica that is killed, or cannot be reached for a while, and is
back within it keeps its share, and nothing moves.

**The first member list** forms once the live members have not changed for
`--members.settle`, with each replica heard from for the first time starting the
wait again. It forms no sooner than `--members.settle` or the allocator's own
heartbeat interval, whichever is longer, after the allocator started, so a
restarted allocator has heard from every replica before it hands out
shares. Nor does it form sooner than the longest interval that the replicas
say in their heartbeats, counted from the first heartbeat.

With [discovery sources](#discovering-targets), the first member list also
waits for each source's first answer, or first failure: asked by this
instance, or taken from the leader's snapshot by a follower. The allocator
keeps nothing on disk, so a restarted one knows nothing of what its sources
found, and a list formed before they answered would take their targets out
of every bundle and service discovery answer until they did. It waits no
longer than the longest `timeout` of the sources after the start, with
`--peers` the longest `timeout` and the snapshot timeout after there is first
a leader (40s in all with the defaults), and it does not form before there is
one ([Electing the leader](#electing-the-leader)). Past that it forms all the
same, logging `member list formed before every discovery source answered`,
and a source's targets are added once it answers. Meanwhile the replicas
keep their bundles and Prometheus its last answers, as while the allocator
is down.

**Rollouts that shorten the interval.** Say a new instance starts with a
shorter `--members.heartbeat-interval` than the instances before it said.

- A replica first hears of it at the replica's next lookup of the instances'
  addresses on the old interval, once the instance can be found. That is
  later than its start: a headless Service lists it once it is ready, and
  the lookups see it some time after that.
- The first heartbeat comes once a replica has found it. Within the old
  interval after the first heartbeat, every replica on the old interval has
  found it and heartbeated it at once, and the first member list waits that
  long.

- A replica heartbeats every instance at the shortest interval that they
  say, so each hears it often enough, and says in its heartbeats the
  longest: the last interval that each instance it heard from said. An
  instance's interval is kept while its heartbeats fail, and dropped once
  its address is gone or once it has not answered for the member TTL of the
  longest interval said.
- A replica tells the instances apart by the name that each answer carries
  ([API](#api)), not by the address that it reached them at. Instances that
  answer one address in turn, as behind a Service's ClusterIP or a load
  balancer, therefore each keep their say, instead of the address's value
  changing at every answer.
- While an instance from before the rollout is still found, every replica
  says the old interval. That includes a replica that started after the new
  instance was among them. The first list waits for the replicas still on
  the old interval, whichever replica it hears first.
- A replica that has not been told an interval yet, as one that has just
  started, says none, because the 10s that it heartbeats at until then is no
  instance's. Its heartbeat does not change the interval waited for, though,
  like any heartbeat, it starts the wait's count from the first heartbeat.
  When the instances' first answers tell it one, it heartbeats every
  instance again at once, saying the longest, instead of at its next turn.
  It does so whenever the longest grows past any that it said before. When
  it comes back to one that it said before (as when an instance that was not
  heard for a while answers again), it does so at most once an interval, and
  when it shrinks, at the next turn.
- What is left: a replica started once no instance from before is found any
  more has no one to learn the old interval from, and says the new one. If
  the new instance hears only such replicas before its own interval and
  `--members.settle` have passed, they form the first list by themselves, and it
  changes as the replicas still on the old interval arrive. A rollout that
  keeps an old instance until a new one is ready, as the chart's does, finds
  an old instance throughout.

`--members.heartbeat-interval` and `--members.settle` are independent, and no value of one
is refused for the other. A shorter interval finds a replica that has
stopped sooner, at the cost of more heartbeats: a replica whose heartbeats
stop leaves the live members after the member TTL, and its static targets
move `--members.settle` after that. A replica that restarts under the same id
within the member TTL is never missed, whatever `--members.settle` is; `--members.settle`
is what keeps a replica that is gone for longer without a word, but back
within it, from moving its share. An interval longer than `--members.settle` makes the first member
list wait the interval rather than `--members.settle`. The instances of the allocator
check each other every `--peers.check-interval` whatever the interval
([Instances with discovery](#instances-with-discovery)): it is the replicas'
timing alone. Until then the bundle and service
discovery endpoints answer `503`, and replicas and Prometheus keep what they
have.

**One name, one exporter.** A member is its name, `--allocator.member`, or
the host name when that is left out. Two exporters given one name (two hosts
with one host name, or a unit file copied with its `--allocator.member`) are
one member to the allocator. Both are served the member's bundle, and both
scrape its share of the static targets, so every target in it is scraped
twice, while probes go to the one that started last.

The allocator tells them apart by their processes. When the one that a
restart would have replaced keeps heartbeating past the member TTL, the
allocator logs `two exporters heartbeat under one member name`, once while
it lasts, with the member and both addresses. It also marks the member
`same_name` in the [status](#status-page), counts it in
`pue_allocator_members_same_name`, and says so in its answers to both, each
of which logs it too. Give each exporter a name of its own.

Each heartbeat says the request types the exporter's build includes. An
exporter built without a type of the configuration's collectors, such as an
image without the opt-in `solarmanv5`, would refuse every bundle, since a
build refuses a collector of a type it lacks. The allocator keeps it out of
the member list, so its share of the static targets goes to the others and
no probe is routed to it. It logs `a replica is kept out of the member
list`, once while the missing types stay the same, with the member and the
types, marks the member `missing_request_types` in the
[status](#status-page), and on the page names it at the top, with the types,
and shows it `kept out` among the members. It counts it in
`pue_allocator_members_missing_request_types`, and says the types in its
answers, which the exporter logs once as an error (those of every
instance's last answer together, so instances that disagree during a rollout
do not repeat it), saying to build it with
them (`OPT_IN_REQUEST_TYPES` for an opt-in type), says on its own static
target status page, and exposes as
`http_exporter_allocator_missing_request_type{request_type}`. Once the exporter's build
has them, or the configuration no longer has collectors of them, it is a
member again after the settle time.

The allocator takes `--members.max` live members, 1000 by default. A
heartbeat can name any member, so without a bound every new name would add
one. Beyond the bound, the heartbeat of a member that the allocator does not
know is answered `429`, with `Retry-After` set to the member TTL in whole
seconds (30 by default). That is logged once while the allocator stays full,
and counted in `pue_allocator_members_refused_total`. The members that it
has keep heartbeating, and a replica whose heartbeats stop frees its place
when its member TTL runs out, though it stays in the member list until
`--members.settle` after that.

Every target, static or probe, is placed on a member by its shard key, with
rendezvous hashing: the first 8 bytes of the SHA-256 of the member's id and
those of the shard key's, exclusive or, mixed by the finalizer of SplitMix64.
Each name is hashed once, however many pairs of them there are, so a thousand
members take a hundred thousand targets in under a second. The hashing is
weighted by the members' capacities, and bounded so that no member takes much
more than its share of the targets' weight
([Weights and capacity](#weights-and-capacity)). Adding a replica moves about
the targets that it takes, one in N+1 of the weight; removing one moves
about its own.

**Handover.** A static target can move from a replica that is still in the
member list. It then stays in that replica's share for one of the target's
intervals (its own or the file's), while its new owner already scrapes it,
so its series has no gap; then the old owner gives it up.

The old owner gives it up only once the new owner has it: the new owner's
heartbeats say a bundle in force whose share holds the target. A new owner
that is slow to fetch its bundle (over a bad connection, or waiting out a
backoff after failed requests) or that refuses it would otherwise leave the
target scraped by no one. Until it has the target, the old owner keeps it,
checked again every heartbeat interval; once it has, the old owner keeps it
one more of the target's intervals, by when the new owner has scraped it.
A new owner that still does not have it 5 minutes after the interval ends
(`MaxHandoverWait`) is waited for no longer: the old owner gives the target
up, and the allocator logs `static targets that moved were given up by their
old owners though their new owners never reported having them`, with how
many. That holds whether
the member list changed or a reload of the input files moved the target (by
a changed `shard_key`, say). A target that the reload removed is in no share
at once.

**A replica that stops** (on `SIGTERM` or `SIGINT`) hands its share over
before it is gone. Its shutdown heartbeat puts the member list without it in
force at once, without waiting for `--members.settle`, and the others get its static
targets in their bundles. The replica takes no new bundle from then on: it
scrapes and serves its last share until its
[`--web.shutdown-delay`](RUNNING.md#shutting-down) has passed, by when the new
owners scrape the targets too.

- Replicas that joined within the settle time come into the list with the
  same change. In a rollout, the new replicas thus take over from the old
  ones, rather than the old ones that are left, which stop next.
- When no other replica is live there is nobody to hand the share to. The
  list stays until another replica has held for `--members.settle`, so when all
  replicas restart at once, the first one back does not take every target.
- A replica that restarts, under the same name too, joins again as a new one
  does: it gets a share after `--members.settle`, and the replicas that had it
  meanwhile drain it.
- While both scrape a target, its series are served twice, and a rate limit
  with `share: cluster` can be exceeded by the stopping replica's part.

To keep a target's series without a gap, Prometheus must also find the new
owner's results before it stops reading the old owner's. Prometheus drops a
stopping pod that it finds through a Service's endpoints as soon as Kubernetes
does, so a target can be missing for up to about one scrape of the static
targets endpoint. It reads a pod that it finds as a pod (`role: pod`, a
`PodMonitor`) until the pod is gone; with a shutdown delay longer than the
first scrape on the new owner (up to 10 seconds) and Prometheus's scrape
interval together, no target is missing. The
[Helm chart](#on-kubernetes) sets both up by default.

A replica that is killed, or whose host fails, hands nothing over: its targets
are scraped by nobody until the member TTL and `--members.settle` have passed.

Exported over OTLP with
[`otlp.exporter_instance`](OTLP.md#the-exporter-instance), a static target's
data goes on, after a move, under the new owner's name: a new resource to a
backend that keys series on resource attributes.

A probe target moves when Prometheus next refreshes the job, and keeps its
series, because its `instance` is its target.

- A probe is routed among the members of the member list that are live (all
  live members if none is).
- Among those, it goes only to the members whose heartbeat reports a bundle
  whose configuration has the job's collector, when any does: a collector
  just added draws no `unknown collector` answers while the new bundle
  spreads.
- A probe goes to the member that the placement gives its shard key when
  that member is among them. The other probes, while their member is not
  live or has no bundle with the collector yet, are placed among the
  eligible members as the placement places, over the loads that it gave.

### Exporters of another version

Each heartbeat also says the exporter's version, exactly as its `--version`
prints it, and the status page shows each member's. By default any version
is a member. With `--members.same-version`, off by default, an exporter
whose version is not the allocator's, string for string, or whose
heartbeats say none, is kept out of the member list, as one whose build
lacks a type is:

- It stays listed among the members, its version in red and its state
  `kept out: other version` (`, leaving` while it is still in the list), and
  its line in the diagram is dashed red, `other version`. The top of the
  page names it, its version and the allocator's.
- Once the member list without it has held for the settle time, it owns no
  static targets and no probe is routed to it; its share goes to the
  others. While no member of the list is live, probes are routed to the
  live members that are not kept out, and to none when every one is.
- The allocator logs `a replica is kept out of the member list: its version
  is not the allocator's`, with the member, its version and the
  allocator's, once for each version it runs, and counts it in
  `pue_allocator_members_other_version`. The [status](#status-page) marks the
  member `other_version` and says the version required as
  `members.required_version`.
- Its heartbeats are answered with the allocator's version
  (`required_version`). The exporter logs `the target allocator keeps this
  exporter out of its members`, once, as an error with both versions, says so
  at the top of its static target status page, and exposes
  `http_exporter_allocator_required_version{version}`. An exporter that says
  no version is kept out too.

A member that comes back under the same name at the allocator's version,
as a StatefulSet's pod does, is logged as a member again, and the exporter
logs it is taken again when the allocator stops requiring another version.

The allocator and the exporters run the same image, so the versions differ
only during a rollout of a new one, or while their image tags differ. The
setting does not ease a rollout; it keeps any version mix from scraping:

- Exporters upgraded before the allocator drop out one by one, the old ones
  taking their share; once none runs the allocator's version, the member
  list is empty, no exporter has static targets and service discovery
  routes no probe.
- An allocator upgraded first forms no member list until an exporter runs
  its version, and that exporter then takes every target.
- Allocator instances of different versions keep different member lists,
  and a replica that asks whichever answers gets the bundle of each in turn.
  Give every instance the same version and the same setting.

Upgrade the allocator and the exporters together, or leave the setting off
during the rollout.

## Weights and capacity

Targets differ in what they cost a replica, a page of a thousand series
against a health check, and replicas in what they can take. A target's
**weight** says what it takes against the other targets, and a replica's
**capacity** what it takes against the other replicas: both are relative,
and both are 1 unless set. The allocator places the targets so each
member's weight follows its share of the capacity: a member of capacity 2
is given about twice the weight of a member of capacity 1.

- A static target's `weight`, or the static target file's top-level
  `default_weight`, or 1. A `discovered_targets` entry's `weight` is the
  weight of each target it makes, its file's `default_weight` when left out.
- A probe job's `weight` is the weight of each of its targets, the probe
  targets file's top-level `default_weight` when left out.
- A `discovered_targets` entry or a probe job with `discovery` may set
  `weight_label`, the name of a label of its sources, such as
  `__meta_pue_weight` or a label its source's `labels` sets, whose value is
  a discovered target's own weight.
- A replica's capacity is the exporter's `--allocator.capacity`, from 0.1
  to 100, 1 by default, which every heartbeat says. The allocator takes a
  heartbeat's capacity below 0.1 as 0.1 and above 100 as 100, so no replica
  can claim nearly every target, and one that says none as 1.

The allocator weighs a target by its weight alone: how often it is
scraped is not counted, neither a static target's `interval` nor the
scrape interval of a probe job in Prometheus. Give a target scraped more
often than the others a weight in proportion, twice the weight for half
the interval, when the replicas should carry equal work rather than
equal numbers.

A weight is a number above 0 and at most 1000, with at most three decimals,
such as `2` or `0.5`. Any other value in a file is refused at load, naming
the file and the target, entry or job.

- A discovered weight label whose value is missing, not a number, out of
  that range, or with more than three decimals leaves the target its
  entry's or job's weight. The target is kept, and the fallback is logged
  once for each source and reason while it lasts, and counted, as a target
  begins to fall back, in
  `pue_allocator_weight_label_fallbacks_total{kind,owner,reason}`.
- A discovered weight that differs by less than 20% from the weight in force
  for the target is ignored, so a label that wavers moves no target and
  changes no bundle. One that differs by 20% or more is taken, and is the
  weight in force from then on.
- The weight in force is held in what each source keeps, which followers
  take from the leader's snapshot, so every instance places by the same
  weights.
- `max_targets` and `--discovery.max-targets` bound the targets before any
  is weighed.

**Placement.** The targets that share a shard key, static or probe, of any
job, are one unit: they go to one member together, and weigh there what
they weigh together.

- Static and probe targets are placed in one pass over the members of the
  member list, so a member's load is its static weight plus its probe
  weight.
- The units are taken in the order of a hash of their keys, not heaviest
  first, so a unit's place depends little on the units that come and go
  around it.
- Each unit goes to the member with the highest weighted rendezvous score
  for its key whose load with the unit stays within its bound. The score is
  the member's capacity over `-ln h`, with `h` the member's rendezvous hash
  as a fraction. The bound is `--allocation.balance-factor`, 1.25 by
  default, times the member's fair share: the total weight times its
  capacity over the members' total capacity. Among members of one capacity,
  the higher hash has the higher score, so with every capacity alike the
  order is plain rendezvous hashing's.
- When no member has room, the unit goes to the member least loaded for its
  capacity, the one with the higher score among those alike: no unit is
  ever left out.
- Weights, capacities and the factor are held in thousandths, and every sum
  and comparison, the logarithm too, is in integers. Every tie is broken by
  the hash and then the member's name, so every instance of the allocator
  places the same inputs and the same members the same way.

A capacity is part of the member list: a replica that restarts with another
capacity changes the placement as a member's coming or going does, once the
list has held for `--members.settle`. A static target that moves weighs on its new
owner from the moment it moves; the member that keeps it draining for one of
its intervals ([Handover](#members-and-allocation)) holds its weight
separately, as draining.

The balance factor is in the bundles. An instance with a factor other than
1.25 adds `allocation.yaml`, which states it, to every bundle (the exporter
does not read it). Two instances that place by different factors therefore
serve bundles of different generations, instead of shares that differ while
their generations agree. A `collector_files` entry that would match
`allocation.yaml` is refused, as one matching `static-targets.yaml` is.

**Shared rate limits.** With a
[`rate_limits`](REQUESTS-PAGINATION.md#rate-limits-per-host) entry of
`share: cluster`, each member's bundle carries `rate-share.yaml`, the
weight placed on it, static and probe, over the weight placed on all the
members, and the member takes that part of the entry's rate and burst. So
a member's part follows the targets it scrapes, not its capacity, which
the placement may not follow: a heavy target fills the member it goes to.
A member counts for a weight of at least 1, so one that holds none has a
small part, not the whole rate. A probe target counts for the member the placement
gives it, which service discovery routes it to while that member is live
and may take the job. One routed to another member meanwhile, as when its
member stopped beating but is still in the member list, is not counted
for the member that takes it: the parts follow the placement until the
member list changes, and that member asks at its own part, so the
cluster's rate is not exceeded. Before any target is placed, the parts
follow the capacities. A placement that changes, as when a member joins or
leaves, gives every member a new bundle with its new part. A
joining member's bundle has none, and takes the whole rate until it has
one. The status page has a table for each such entry: its whole rate and
each member's part. A `collector_files` entry that would match
`rate-share.yaml` is refused.

**Corner cases.** With no member, nothing is placed, and with one member, it
holds everything. With two, each may take at most 1.25 times half the
weight, so the bounds leave little room, and a unit that does not fit the
member that its hash prefers goes to the other.

A unit can be heavier than the fair share of the member with the largest
capacity (the total over the members, when the capacities are alike). It
then fills the member that it goes to, whatever the others hold.

- It is logged once while it stays so, and listed in the status's `heavy`.
- Its member is counted in `pue_allocator_overloaded_members` when it goes
  past its bound.
- A member past its bound by less than its lightest unit is not counted. The
  bounds are rounded down and the units are whole, so at a balance factor
  near 1, some member is usually a unit over its own bound. That is the
  placement working, not a unit that is too heavy.

Split such a unit, with a `shard_key` of its own for each target, or give it
a weight nearer the others'.

**Stability.** The bound is what keeps the load even, and it costs a little
stability. A member that joins takes the units that its hash gives it. The
units that it takes leave room on the others, and units further on in the
pass may move into that room.

- With many targets per member, the bound is far above what hashing puts on
  a member by chance, and seldom applies. A thousand targets of weight 1 over
  five members are placed exactly as rendezvous hashing places them, and a
  sixth member moves 17% of a thousand weighted targets, about the 1 in 6
  that it must.
- With few targets per member, the bound applies often: it evens out what
  hashing would leave uneven, and moves more units at a change, with 10
  targets over 10 members being held to one each.
- Because static and probe targets share the members' loads, a change of
  the probe targets can move a static target too, which is handed over as
  any move is.
- Where a target drains therefore depends on the order in which the changes
  came, not only on the targets before and after them. The leader's sources
  answer one at a time, so the leader may move a static target when the
  first answer comes, and again, or back, when the second does. A follower
  that takes both answers from one snapshot sees a single change, or none.
  A follower therefore takes the leader's drains of the discovered targets
  with its snapshot ([Instances with discovery](#instances-with-discovery))
  instead of working them out. The instances then serve the same bundles.
- Another design would place the static targets first, by their own weight,
  and the probes after them. That would keep probe changes from moving static
  targets, but not two answers of static sources from doing the same, and it
  would balance the members' loads less well. Taking the drains from the
  leader covers both.

The bound applies with or without weights and capacities, one rule for all.
`--allocation.balance-factor` 10 lets hashing place everything for up to 10
members, and 1 holds every member to its fair share, as nearly as whole
units allow, moving the most at a change.

## API

Plain HTTP with JSON. With `--web.token-file`, every endpoint except
`/health` and `/ready` answers `401` to a request without
`Authorization: Bearer <token>`.

- The file is read again when its modification time or size changes, so a
  rotated token is the one required from the next request.
- A file that is empty or missing at the start stops the allocator; one that
  becomes empty or unreadable later refuses every request with `401` until
  it holds a token again, logged once.
- A browser cannot send a bearer token. `GET` and `HEAD` of the status page,
  `/v1/status` and `/metrics`, which a person reads, therefore also take the
  token as the password of HTTP Basic auth, with any user name. Their `401`
  asks for it, so the browser prompts. No other endpoint takes Basic auth: a
  browser sends the credentials that it was given with any request to the
  allocator, including those from another site's page, and a heartbeat must
  not be one of them.
- The token is never taken from the URL.

With a token or without, a heartbeat that a browser marks as made by another
site's page (`Sec-Fetch-Site: cross-site` or `same-site`, or over plain HTTP,
where a browser sends no `Sec-Fetch-Site`, an `Origin` that is not the
allocator's) is answered `403`
([Requests from other sites](AUTHENTICATION.md#requests-from-other-sites)).
Without a token, a form posted from a page open on the allocator's network
would be a heartbeat, and would name where Prometheus sends a member's
probes. The exporters send no such header. A `GET` marked so is answered as
any other, because no `GET` changes anything, and the exporter's status page
links to the allocator's view of its member.

Without a token, the allocator also refuses with `403`, on every endpoint
except `/health` and `/ready`, a request whose `Host` is a name
that [DNS rebinding](AUTHENTICATION.md#dns-rebinding) could point at it from
a page of another site, unless `--web.allowed-hosts` lists it. An IP
address, `localhost`, a name of one label and names under `svc`, `local`,
`internal` and the other private suffixes are always answered, so the
exporters, Prometheus and the peers, which reach it by its Service's name or
an address, are not affected.

| Endpoint | Caller | Answer |
| --- | --- | --- |
| `POST /v1/heartbeat` | replica | The generation of the bundle the replica is to have, and the heartbeat interval. |
| `POST /v1/views` | replica | `204`: takes what the leader's [chained collectors' and Google Cloud's pages](ALLOCATOR-RESULTS.md#chained-collectors-and-google-cloud) show of the replica. |
| `GET /v1/bundle?member=<id>` | replica | The replica's bundle, with long polling. |
| `GET /v1/sd/<job>` | Prometheus | The job's probe targets in the HTTP service discovery format. |
| `GET /v1/owners?collector=<name>` | replica | `{"collector": "…", "targets": [{"name": "…", "member": "…", "address": "…"}]}`: each static target of the collector, by name, with the member that owns it and the address it advertises; no target's address or settings. A replica's [Collectors page](DEBUGGING.md#debugging-on-the-collectors-page) asks it to link the exporter that scrapes each static target its own share leaves out. `400` without `collector`, `503` until the member list has formed. |
| `GET /v1/peer` | another instance | `{"id": "…", "discovering": true, "leading": true, "address_known": true, "electable": true, "waiting": false, "otlp_identity": "…"}`: the instance's process id, whether it asks its discovery sources, whether it leads, whether it knows its own address (each true without `--peers`), whether it saw a majority live at its last round, whether it has only just started and does not vote yet, and what its own metrics are sent as over OTLP, left out while they are not; `503` while it shuts down. |
| `POST /v1/peer/vote` | another instance | `{"granted": true}`, or `false`: the instance's vote for the one of the body's `id`, `{"id": "…", "sequence": 7, "hold_seconds": 11, "held": true}`, held that long, or given back with `hold_seconds` 0 ([Electing the leader](#electing-the-leader)); `503` while it shuts down. |
| `GET /v1/peer/snapshot` | another instance | Every discovery source of the instance's input files, whether it has answered, the target groups it last found and how often it is asked, and the static targets a change of them moved that drain, with the digest of it as its `ETag`. An `If-None-Match` naming it is answered `304`: at once, or with `?wait=<duration>`, 60s at most, once the wait is over without a change. |
| `GET /` | a person | The [status page](#status-page). |
| `GET /v1/status` | a person, a script | What the status page shows, as JSON. |
| `GET /endpoints` | a person | What each endpoint does, linked under *Help* in the side menu. |
| `GET /metrics` | Prometheus | The allocator's own metrics. |
| `GET /health` | kubelet | `200` while the process serves. |
| `GET /ready` | kubelet | `200` once the input files are loaded, which they are from the start; `503` while shutting down. |

### Heartbeats

```json
{"member": "exporter-0", "advertise": "10.0.3.7:9115",
 "instance": "J7KTZ3TQWK76RFHIUQJRRUD646", "sequence": 42, "generation": "8117cfab…",
 "shutting_down": false, "refused": {"generation": "…", "error": "…"}, "interval_seconds": 10,
 "static_targets_path": "/static-targets",
 "otlp_identity": "3f0c9a…",
 "results": {"counts": {"partial": 1, "success": 3},
  "targets": [{"name": "eu_S09of16", "result": "partial", "error": "…", "at": "2026-12-26T09:00:00Z"}]}}
```

`member`, `advertise` (a `host:port`: a host name of letters, digits, dots,
hyphens and underscores, or an IP address, an IPv6 one in brackets, without
a scheme, and a decimal port from 1 to 65535, what Prometheus is sent as a
probe's `__address__`), `instance` (the replica process's name, of 1 to 64 bytes) and
`sequence` (from 1) are required; anything else is answered `400`.

- `static_targets_path` is the replica's `--web.static-targets-path`, which
  the member's view links ([A member's targets](#a-members-targets)).
  - It must be a clean absolute path of at most 256 bytes, other than `/`,
    without `?`, `#`, `%`, `\`, spaces or control characters. Otherwise it is
    dropped and the heartbeat is taken all the same; the member's view then
    links none of its pages.
  - The links are also left out when the advertised address would not be
    the link's host alone, as one with a `/` or an `@` in it.
- `otlp_identity` says what the replica's OTLP export is sent as: a digest,
  of 32 hexadecimal digits, of the endpoint without its credentials and
  query, the service name and the resource attributes. It is left out while
  the replica exports nothing. Live members of one identity look like one
  writer to the backend.
- `results` says how the last scrapes of the replica's static targets went:
  the count of each result, and the targets whose last scrape was not a
  whole success, with why, the failed ones first. The list is cut at 32 KiB,
  and `unlisted` counts the rest. It is left out before the first bundle
  ([Scrape results](ALLOCATOR-RESULTS.md#scrape-results)).
- A heartbeat whose sequence is not greater than the last one applied for
  its member and instance, or whose instance is the one that its member's
  current instance replaced, is answered as any other but changes nothing.
  A member that said it is shutting down is remembered for the member TTL
  after its last heartbeat, though not live, so a late heartbeat of it is
  still recognised.
- A replica reports a refused bundle until it puts a later one in force. It
  also stops when the allocator serves again the bundle that it has in
  force, as it does when the input files are put back as they were. The
  allocator logs a refusal once, and again when the replica refuses a bundle
  after having reported none.
- `interval_seconds` is the longest heartbeat interval that the allocator
  instances the replica found last said to it, which may be longer than the
  one it heartbeats at, the shortest. It is left out until an instance has
  said one, and the first member list waits for it
  ([Members and allocation](#members-and-allocation)).
- A body over 64 KiB is answered `413`, and the heartbeat of a new member
  beyond `--members.max` `429`.

The answer is `{"generation": "…", "heartbeat_interval_seconds": 10,
"instance": "…"}`: the generation of the member's bundle (or `""` while the
member list has not formed), `--members.heartbeat-interval` in seconds, and the name
of the instance that answered, random and made at its start. It also has
`"same_name": true` while another process heartbeats under the member's
name ([Members and allocation](#members-and-allocation)), and
`"otlp_shared": {"others": 4, "names": […]}` while other live members have
its `otlp_identity`, with the first three by name. A replica whose
bundle differs fetches it, and heartbeats at the interval from its next
heartbeat on ([Members and allocation](#members-and-allocation)).

### Bundles

A bundle is a tree of files, keyed by path:

```json
{"generation": "8117cfab0434defd499420fa39cba0e2",
 "files": {"config.yaml": "…", "collectors/team-a.yaml": "…", "static-targets.yaml": "…"}}
```

- `config.yaml` is the configuration, and each collector file is at its path
  relative to the configuration's directory, both as written.
- `static-targets.yaml` is the member's share, draining targets included.
  It is left out when the share is empty, because a static target file must
  hold a target. A replica that is not yet in the member list therefore gets
  the configuration alone, and can answer probes while it waits.
- `generation` is the digest of the files: the same files give the same
  generation, on every allocator. Discovered targets are part of the files,
  so allocators that discover agree on them by taking the leader's
  ([Instances with discovery](#instances-with-discovery)).

The answer carries the generation as its `ETag`, quoted. It is gzipped for a
client that accepts gzip, as the exporter's does, once it is over 1 KiB; the
service discovery answers, the peers' snapshot and the pages are too.

- A request whose `If-None-Match` names the generation that the replica has
  is answered `304` when the bundle is still that one. Its `If-None-Match` is
  the generation, quoted, as the `ETag` is; a bare one is taken too.
- With `wait=<duration>`, such a request waits until the bundle changes, for
  at most `60s` however long it asks. It is then answered at once with the
  new bundle, or with `304` when the wait runs out or the allocator shuts
  down.
- Until the member list has formed, a bundle request is answered `503`, with
  `Retry-After`. Without a wait that happens at once; with a wait, when the
  wait runs out, unless the list forms first and the bundle is the answer.
  A replica does not take the `503` as a failure: it keeps its bundle and
  asks again after `Retry-After`.
- A request that fails (the allocator cannot be reached, answers another
  error, or the bundle cannot be written) is tried again after a backoff of
  1s, doubled after each failure in a row up to 30s, each wait a random time
  from half to all of it. Replicas that lost the allocator together, as when
  it restarts, so do not all ask again at the same moment. The replica keeps
  the bundle in force meanwhile, and a heartbeat reply naming a new bundle
  does not cut a backoff short.

### Service discovery

`GET /v1/sd/websites` for the job above:

```json
[
  {"targets": ["10.0.3.7:9115"],
   "labels": {"__metrics_path__": "/probe",
              "__param_collector": "html_status",
              "__param_target": "https://shop.example",
              "__param_timeout": "10s",
              "__meta_pue_allocator_member": "exporter-0",
              "instance": "https://shop.example",
              "team": "web"}}
]
```

One group per target, at the address its replica advertises. An unknown job
is answered `404`; `503` while the member list has not formed or no replica
is live, so Prometheus keeps its last good targets rather than dropping
them. The answer sets no `job` label: as with any service discovery, the job
is the scrape configuration's `job_name`, so name it after the probe job.
`__meta_pue_allocator_member` names the replica, for relabeling; Prometheus
drops it after relabeling, so a probe that moves keeps its series.

```yaml
scrape_configs:
  - job_name: websites
    http_sd_configs:
      - url: http://pue-allocator.internal:9116/v1/sd/websites
        refresh_interval: 30s
        authorization:
          credentials_file: /etc/prometheus/pue-allocator-token
```

### How fast changes reach the exporters

An exporter replica is handed a changed bundle at once: its long poll of
`/v1/bundle` is answered the moment the bundle changes, and Prometheus is
answered the new probe targets at its next ask of `/v1/sd/<job>`. What a
change waits for is the allocator noticing it, and for a probe target
Prometheus asking again. Each wait has its own setting:

| A change of | Waits for | Set by |
| --- | --- | --- |
| The input files: the configuration, its collector files, the static and probe target files | the next read of them, every `1m` | `--config.watch-interval`; the chart's `allocator.configWatchInterval`. On Kubernetes the kubelet also takes up to about a minute to update a mounted ConfigMap. |
| A discovery source's targets | the next ask of the source, every `1m` for `file_sd` and `http_sd`, `30s` for `kubernetes` and `dns_sd`, `5m` for `gcp_projects` and `opcua_find_servers`, `10m` for `bacnet_who_is` and `solarman_scan`, and `10s` for an observer | the source's `refresh_interval`, or `--discovery.refresh-interval` for every source that sets none; the chart's `allocator.discoveryRefreshInterval` |
| A Google Cloud metric type that is new under a `prefix` | the next listing of the types by the exporters, every `5m`; no bundle changes | the collector's [`descriptor_ttl`](GCPMONITORING.md#new-metric-types) |
| A follower's targets, among peers | at once, by the fetch of the leader's snapshot that it keeps open; within `2s` right after another change | `--peers.check-interval`; the chart's `allocator.peerCheckInterval` ([Instances with discovery](#instances-with-discovery)) |
| The leader, among peers, when it stops answering | once its votes have run out, within about `15s`; never while fewer than a majority are live | `--peers.failure-threshold`, `--peers.check-interval` and `--peers.check-timeout`; the chart's `allocator.peerFailureThreshold`, `allocator.peerCheckInterval` and `allocator.peerCheckTimeout`. A leader shutting down cleanly is replaced at the next check. |
| The members: a replica joining, shutting down or gone | the settle time for a replica joining; nothing for one shutting down cleanly, whose heartbeat says so (on `SIGTERM`), while another is live; for a replica gone without a word, its member TTL, three heartbeat intervals, then the settle time | `--members.heartbeat-interval` (`10s`) and `--members.settle` (`15s`); the chart's `allocator.heartbeatInterval` and `allocator.settle` |
| A bundle, to a replica | nothing: the long poll answers at once | |
| A probe target, to Prometheus | Prometheus's next ask of `/v1/sd/<job>`, every `1m` by its default | the scrape configuration's `http_sd_configs` `refresh_interval`; the chart's `allocator.scrapeConfig.refreshInterval` (`30s`) |

The status page shows the allocator's own: the input files' interval under
*This instance* in the *Allocator instances* card, the settle time behind
the ⓘ of Members and each source's interval in the *Discovery sources* tab. A shorter interval notices a change sooner,
for more reads of the files, and more asks of a source's API.

What tens of thousands of static targets take is under
[Many targets](STATIC-TARGETS.md#many-targets).

## Status page

`GET /` is a page for a person: what this instance holds, without a
Prometheus to ask. Its moments read as on the exporter's status page
([Endpoints](ENDPOINTS.md)): the instance's start in the browser's time,
with UTC and how long ago in its tooltip. Where a time is given as how long
ago (a heartbeat's, a peer's check's or a source's refresh's), its tooltip
gives the moment in the browser's time and in UTC. The page calls each
allocator process an instance, and the random id that its process takes at
its start (the `id` of `instance` in `/v1/status`) its instance ID. `web.ui` of the
configuration it serves [switches its pages](ENDPOINTS.md#switching-the-pages-on-and-off) as the exporters', but not its API and `/metrics`. It shows

- summary tiles: the members, static targets, probe targets, discovery
  sources and this instance, whose tile says, beside *Ready*, whether it is
  the *Leader* or a *Follower* (*Choosing* while the instances elect one,
  and *No leader* while fewer are live than a leader needs;
  without `--peers` it leads), and how many instances are live;
- a warning above the tiles, while two or more exporters push over OTLP
  under one identity, or two or more allocator instances do, which happens
  when the self-metrics file sets one `service.instance.id` for all
  ([The exporter instance](OTLP.md#the-exporter-instance)). It is shown here
  and on the exporters' status pages, and is not logged;
- right under the summary tiles, a diagram of this instance, its peers and
  its members:
  - this instance is in the middle, its peers on the left and the members
    on the right, each joined to it by a line;
  - the diagram is drawn in a window at most 480 pixels high, which
    scrolls both ways. With JavaScript, the window opens with the leader's
    box in its middle, as far as it scrolls; the − and + buttons just below
    it, and the mouse wheel or a trackpad's pinch over it, zoom it from 50%
    to 200%, the percentage shown following; and Fit zooms it to fit the
    window, at most to 100%, on the leader, with the boxes back in place.
    The zoom hint beside the buttons is not shown on a phone. A refresh keeps the zoom and where the window is
    scrolled to. Shift with the wheel scrolls it sideways;
  - the diagram is drawn as OTEL SwissKnife's pipeline map: columns
    named *Peers*, *This instance* and *Members* at the top, boxes with
    their lines left-aligned, and curved lines from this instance;
  - the leader, the instance that asks the discovery sources, is the box
    raised and outlined in the accent colour. Without `--peers` this
    instance is the leader. While no instance leads,
    no box is marked. The allocator instances that do not lead, this one
    included when it follows, are purple boxes, and the members plain ones;
  - a line that is well, a heartbeat or a check that came in time, has dots
    moving along it from this instance (still where the system asks for
    reduced motion), and a member's line is wider for a larger share of the
    weight;
  - a box can be dragged to another place, as in SwissKnife's data flow,
    and its lines and their texts follow it; on a touch screen, hold the box
    a moment first. The places hold over a refresh, until the page is left
    or Fit;
  - a member's line says how long ago its last heartbeat to this instance
    came, and a peer's how long ago this instance last checked it. A member
    heartbeats every instance
    ([Members and allocation](#members-and-allocation)), so a follower's
    page draws the members joined to the follower, with the heartbeats that
    it receives, as the leader's does to the leader. It therefore draws them
    while the leader does not answer, too;
  - a line is dashed and red, and its text says why, for an overdue
    heartbeat, a member that is silent or gone, kept out for
    the request types its build lacks or for running another version
    (`other version`), refusing its bundle, or whose name
    two exporters heartbeat under, and a peer whose last check failed, that
    is down or that is not yet checked. The box of a member or a peer that is
    not live has a dashed red outline;
  - what stopped on purpose is grey, faded and dashed, and nothing else is: an
    exporter or an allocator instance that said that it was shutting down, as
    each does on `SIGTERM`, and an allocator instance that left the addresses
    of `--peers` while it still answered;
  - an exporter or an allocator instance that has gone stays drawn below the
    live ones, with how long ago it was last heard from, for
    `web.ui.show_gone`, `1h` by default: grey and `stopped` when it stopped on
    purpose, red and `gone` when it stopped answering, as after a crash. One
    that comes back, under its name or at its address, takes its old box's
    place. A rollout leaves many behind, so a column draws at most 5, those
    lost first and then the last to go, and says how many more there are.
    They are in the diagram alone: they are no members and no peers, and
    count in no table, share, choice of a leader or metric, nor are they in
    `/v1/status`. Each instance draws what it saw go itself, and nothing from
    before its own start;
  - when the page shows how the targets are spread, a member's box has two
    more lines: the static targets it owns and the probe targets service
    discovery routes to it, told apart, such as `9 static · 3 probe`, and
    what share of the weight of all static and probe targets they carry,
    such as `34% of the weight`. The box and the share line of an
    overloaded member, as the members table below marks it, are red, and
    the share line ends in `over`. The box's tooltip adds the member's fair share and the
    targets it keeps draining. The members table gives the same in
    full;
  - a member's box opens its view ([A member's targets](#a-members-targets)).
    Of more than 50 members, the diagram draws 50, those whose line is
    dashed first, and says how many more there are and how many of them are
    not well; the members table lists all;
  - a follower draws the same diagram, with the targets and shares of the
    members as it holds them, the discovered targets being the leader's.
    Its members' boxes open no view, and members beyond the 50 are in the
    table on the leader's page;
  - on a phone, a screen up to 640px wide, the diagram is first drawn
    fitted, whole in its window, below 50% if it must be; zoom in from
    there. The window keeps the height it was first drawn at, so a zoom
    changes the drawing, never the window;
- *Allocator instances*, one card; without `--peers` it is called *This
  instance* and has the last two of its parts, the facts not folded:
  - whether it leads or follows, and which instance leads, how many are live
    and how many a leader needs;
  - the peers' timings: how often the instances check each other and within
    what timeout, after how many failed checks in a row an instance stops
    being live, and within what timeout a follower fetches the leader's
    snapshot;
  - every instance that its peers' addresses give, itself included, with its
    ID, whether it is live, discovers and knows its own address, when it was
    last checked, and the checks that it failed in a row;
  - each instance that failed a check since this one started: how many it
    failed, when and why the last did, and whether it answers again. The
    count is red only while an instance fails. One failed check at the start
    is usual: an instance checks its peers before they all listen;
  - on a follower, how old its snapshot is, whether it holds the leader's
    discovered targets, and its failed fetches;
  - folded away, the series of the peers' metrics as `/metrics` has them
    ([Metrics](#metrics));
  - folded away, *This instance*: its version and revision (which only
    this page's facts give, not its header), its address (among its peers, or
    `--web.listen-address`), its instance ID, when it started, and how often
    it reads the input files again (`--config.watch-interval`) or that it
    read them once. On a wide screen the facts stand two to a line;
  - folded away, *Self-metrics*: which [groups of `/metrics`](#metrics)
    are published, each on or off and whether `--self-metrics.file`
    sets it, read only, and, with an OTLP export, how often it sends them, as
    which service, and how its exports went. A failing export is marked while
    it is folded too;
- the members, in one table with what each carries. A line above it says how
  many there are, how much of its fair share the most loaded one holds, and
  the version all of them run; the heartbeat interval, the member TTL and
  `--members.settle` are behind the heading's ⓘ. A row has:
  - its address, and how long ago its last heartbeat came, marked when a
    heartbeat is overdue (more than one and a half intervals after the last);
  - its version, only while the members run different ones;
  - the bundle that it has in force beside the one that it is to have, and a
    refusal that it reports;
  - whether it is in the member list, joining, silent or shutting down;
  - under *Static*, the static targets that it owns and, while there are
    any, those that it keeps draining; under *Probe*, the probe targets that
    service discovery routes to it;
  - its weight: what the static targets that it owns and the probes routed
    to it weigh, which is the weight that it is placed by. What it keeps
    draining weighs on the new owners;
  - its fair share: the weight times its capacity over the capacity of all
    ([Weights and capacity](#weights-and-capacity)). A capacity other than 1
    is said under it; one that its heartbeats changed is shown as the one
    that the member list places it by, an arrow and the new one, until it has
    held for `--members.settle`;
  - a bar of its weight, with a segment each for the static, the draining
    and the probe weight, and its fair share marked on it. The legend above
    the table names them *static targets, owned*, *static targets, draining*,
    *probe targets, routed* and *the member's fair share*.

  The last row has the totals.

  The weight of an overloaded member is marked, its cell tinted red. A member is overloaded when
  it is above the balance factor times its fair share by more than whole
  units explain, still above it without its lightest unit, or filled alone by
  a unit above it. A sentence above the table says how many are overloaded
  and why. A unit heavier than the fair share of the member with the largest
  capacity (a target, or the targets of one shard key) is named in a warning
  above the table, with its weight and its member. The columns stay the same
  whatever the number of probe jobs;
- *Targets and discovery*, one card. Two sentences open it: what the two
  kinds of target are, each with its colour in the bars (a *static target* is
  scraped by the member that owns it and served on that member's
  `/static-targets`; a *probe target* is what Prometheus asks the allocator
  for at `/v1/sd/<job>`, pointed at a member, and probes through it), and how
  many of each there are, by where they come from. With JavaScript, its parts
  are tabs (the arrow keys move between them, a link to `#static-targets`,
  `#probe-jobs-section`, `#sources` or `#rules` opens its tab, and a refresh
  keeps the tab chosen), and the *Discovery sources* tab has a red dot while a
  source fails; without it, they are shown one under the other. The next
  four points are its parts:
- the static targets by where they come from, under the heading *Static
  targets*. There is a row for those that the static target file writes, and
  one for each `discovered_targets` entry, in file order, the entry linking
  to its view
  ([A discovered_targets entry's targets](#a-discovered_targets-entrys-targets)).
  Each row has its targets and what they weigh together; the members of the
  member list; the fewest, the average and the most of the row's targets
  that a member owns; the imbalance, marked as a probe job's is below; how
  many of its targets need attention, as their members told; and
  its discovery sources with their result;
- the probe jobs, under the heading *Probe jobs*, a row each. A row has the
  job, which links to its view ([A probe job's targets](#a-probe-jobs-targets)),
  its collector, its targets and what they weigh together. It also has the
  members that the job is routed among, and the fewest, the average and the
  most targets of the job that one of them has; the imbalance (the most
  divided by the average); and its discovery sources with their result, or
  `listed` for a job whose file lists every target.
  - The members that a job is routed among are those that service discovery
    may route its targets to ([Service discovery](#service-discovery)), so a
    member given none of its targets counts, with 0, and Min shows it.
  - The imbalance is marked, its cell tinted red, where the most is further above the average
    than hashing puts a member's targets by chance: by 3 targets or more,
    and by 3 or more standard deviations of a member's count,
    √(targets × (1 − 1/members) ÷ members).

    Hashing spreads a few targets unevenly as often as not (3 targets over 3
    members land all on one in one placement of nine), so the imbalance alone
    says little about a small job. Of random placements, the mark falls on:
    none of 2 targets over 2 members or 3 over 3; 1.6% of 4 over 4; 1.7% of 8
    over 4; 0.4% of 6 over 3; 1.6% of 20 over 4; 1.1% of 100 over 4; and 1.8%
    of 1000 over 10. It never falls on a member only one or two over the
    most even split (the targets divided by the members and rounded up). It
    always falls on a job of 4 targets or more over 4 members that has all of
    them on one.
  - A click on a column's heading sorts the table by it, and a second click
    sorts it the other way. Numbers sort by their value; text sorts in any
    case, with the numbers in it by their value, so `job2` comes before
    `job10`. A filter box above the table hides, as it is typed, the jobs
    whose name, collector and sources' names do not contain its text, in any
    case. A refresh keeps the order, the filter and the caret. Without
    JavaScript, the headings are plain, since nothing sorts the table then;
- the discovery sources, each with:
  - its kind;
  - what it feeds, in its kind's colour: *probe targets of the job* and the
    job, or *static targets of the entry* and the `discovered_targets`
    entry, each linked to its view; or, of an observer in a build with
    [discovery rules](DISCOVERY-RULES.md), its endpoints and the rules that
    read them, each linked to its view;
  - its result, with the error while it fails, and how many of its targets'
    weights fell back on their owner's because their `weight_label` gave
    none;
  - its targets, how often it is asked (its `refresh_interval`, or the
    default that it takes), and when it was last refreshed;
  - whether what it holds is this instance's own discovery or the leader's
    snapshot.

  A long name of a source or of its owner wraps instead of pushing the table
  past the page's edge;
- the discovery rules, in a build with [them](DISCOVERY-RULES.md);
- the results of the static targets' last scrapes
  ([Scrape results](ALLOCATOR-RESULTS.md#scrape-results)). The *Failing
  static targets* tile at the top counts those that failed and links here.

*Identify metric source*, under *Insights* in the sidebar of the leader, finds the
target and the exporter a metric comes from
([Who reads a metric](ALLOCATOR-RESULTS.md#who-reads-a-metric)). *Chained
collectors* and *GCP Cloud Monitoring* are linked there too,
while the configuration has such collectors
([Chained collectors and Google Cloud](ALLOCATOR-RESULTS.md#chained-collectors-and-google-cloud)).

The page writes a duration, an interval or an age, as the exporter's pages
do: Go's form with every unit that is zero left out, `1m`, `1m30s`, `2h`
and `1h30s` rather than `1m0s`, `1m30s`, `2h0m0s` and `1h0m30s`. An
interval configured keeps its fraction, a `--config.watch-interval` of
`500ms` as `500ms` and a `--members.settle` of `1500ms` as `1.5s`; an age, how long
ago something was, is in whole seconds. The JSON keeps its values: seconds
as numbers, and a static target's `interval` as Go writes it, `1m0s`.

The page refreshes itself as the exporter's status page does. It has Refresh
and an auto-refresh of Off, 30s, 1m, 5m and so on (nothing shorter: a
shorter `?refresh=` refreshes every 30s), kept in the URL as
`?refresh=30s`. A refresh fetches the page's content again
(`?format=fragment`), and skips its turn while the tab is hidden. A refresh
asked for while one waits for the same URL is left to that one. One asked
for after the URL changed aborts the one waiting and asks again, so the
latest wins. The page has the exporter's pages' top bar, with their theme
button, and their side menu, with the endpoints and, under *Help*, the
documentation and the endpoints page (`/endpoints`). It needs nothing from outside the allocator.

`GET /v1/status` answers the same as JSON. Times are RFC 3339 in UTC, each
with its age in seconds beside it. The fields are:

- `generated_at`;
- `instance`: `address`, `id`, `version`, `revision`, `started_at`,
  `uptime_seconds`, `ready`, and `watch_interval_seconds` (`0` for files
  read once);
- `peers`, `null` without `--peers`: `role` (`leader` or `follower`, or
  `deciding` while none leads); `leader`, the leader's address, empty while
  none leads; `expected_instances`, `--peers.count`; `quorum`, how many a
  leader needs live, and `has_quorum`, whether as many are;
  the peers' timings `check_interval_seconds`,
  `check_timeout_seconds`, `failure_threshold` and
  `snapshot_timeout_seconds`; `live_instances`, `leader_changes`,
  `snapshot_age_seconds`, `snapshot_taken`, `holds_leader_state` and the
  failures; `instances`, each with its `address`, `self`, `leader`, `live`,
  `id`, `discovering`, `address_known`, `last_check` and `failures`, and of
  the checks it failed `check_failures`, `last_failure`,
  `last_failure_error` and `last_failure_before_first_answer`;
  `otlp_shared`, the live instances that push over OTLP under one identity,
  a list of addresses for each such identity, left out with none; and
  `metrics`, each a `series` and its `value`;
- `partial`: true on a follower, whose `members`, `spread` and `sources`
  are `null`;
- `follower`, on a follower alone: `sources`, the discovery sources of its
  input files, `sources_held`, those whose targets it holds from the
  leader's snapshot, `targets`, how many those hold, and `members`, `live`
  and `formed` of its own member list, the exporters it hears;
- `members`: `formed`, `in_list`, `live`, `heartbeat_interval_seconds`,
  `member_ttl_seconds`, `settle_seconds`, `required_version` (the
  allocator's version, there with `--members.same-version`), `otlp_shared`
  (the live members that push over OTLP under one identity, a list of ids
  for each such identity, left out with none), and `list`, each member with `id`,
  `address`, `static_targets_path` (the one its last heartbeat said, left
  out when it said none that the page can link), `last_heartbeat` and how
  long ago it was, `last_heartbeat_age_seconds`, `late`,
  `live`, `in_list`, `shutting_down`, `same_name` (there and `true` while
  two exporters heartbeat under the member's name), `generation`,
  `current`, `up_to_date`, `refused`, `missing_request_types` (there while
  its build lacks request types of the configuration's collectors),
  `version` (the one its heartbeats say), `other_version` (there and `true`
  while `--members.same-version` keeps it out for its version),
  `draining`, `capacity` (the one its
  last heartbeat said, as the allocator takes it), and `capacity_in_list`
  (the one the member list places by, left out for a member not in it);
- `spread`:
  - `members`, each with its `member`, `static`, `draining`, `probe` and
    `total`, its `capacity`, its `weight` (with `static`, `draining`,
    `probe` and `total`), its `fair_share` of the static and probe weight,
    its `load_ratio` (that weight over the fair share), and `overloaded`
    (above `balance_factor` times it by more than its lightest unit, or by a
    unit alone; `pue_allocator_overloaded_members`);
  - `total`, `average` and `imbalance`, each with `static`, `draining`,
    `probe` and `total`; `total_weight` likewise; `capacity`, the members'
    together; `balance_factor`; `max_load_ratio`; `overloaded`, the members
    that are; and `heavy`, the units heavier than a fair share, each with its
    `shard_key`, `weight` and `member`
    ([Weights and capacity](#weights-and-capacity));
  - `jobs`, in file order, each with `job`, `collector`, `targets`,
    `weight`, `members` (the members that it is routed among, by id, each
    with its `member`, `targets` and `weight`), `min`, `average`, `max`,
    `imbalance`, `uneven` (the mark above), and `sources`, each with its
    `name`, `type` and `result`;
  - `static`, the static targets by origin, each with `entry` (`""` for
    those that the file writes), `rule` (`true` for a discovery rule's),
    `targets`, `weight`, `members`, `min`,
    `average`, `max`, `imbalance`, `uneven` and `sources`, as a job's;
  - `static_written`, `static_discovered` and `static_sources`,
    `probe_listed`, `probe_discovered` and `probe_sources`: the counts and
    the names of the sources of the summary above the table;
- `sources`: `name`, `kind`, `owner`, `type`, `what` (what it asks for, in
  a few words, such as `kubernetes pods of shop`, as the page shows it under
  its kind), `result` (`ok`, `failing` or
  `pending`), `error` (with what reads as a credential masked), `found`
  (the targets, or an observer's endpoints, of its last good answer),
  `refresh_interval_seconds`,
  `last_refresh` and how long ago it was, `last_refresh_age_seconds`,
  `last_success`, `from` (`own` or `snapshot`), `other_version` (an
  observer whose endpoints the leader's snapshot held in another version's
  format, which this instance did not take), and
  `weight_fallbacks` (its targets whose owner's `weight_label` gave no
  weight), and, of an observer, `read_by`: the rules that read it, each
  with its `name` and `file` (`static` or `probe`). A follower's
  `refresh_interval_seconds` for a source that it takes from the leader's
  snapshot is the leader's, since the leader asks the source, not its own
  setting, as during a rolling update that changes it;
- `left_out`: what the targets in force left out of what the sources
  found, a sentence each, as the log says it once, with what reads as a
  credential masked. The page lists the first 20 under the discovery
  sources, and names a failing source in a notice at its top;
- `self_metrics`: `groups` (all but `discovery` on an instance that does
  not lead), each with its `name`, `on`, `how` (`always`,
  `set` or `default`) and `in_use`, `groups_on`, `file` (the file of
  `--self-metrics.file`) and, while the metrics are sent over OTLP,
  `otlp`: `interval_seconds`, `service_name`, `successes`, `failures`,
  `points`, `last_success`, `last_attempt`, each with how long ago it was,
  and `last_error` ([Metrics](#metrics)). A follower's `last_refresh` and
  `last_success` of a source it takes from the leader's snapshot are its
  last fetch of the snapshot, also one answered `304`.

With `--web.token-file` a browser asks for a user name and a password on
the first visit: give any user name, and the token as the password
([API](#api)). On Kubernetes, reach the page through `kubectl port-forward`
([On Kubernetes](#on-kubernetes)).

### A member's targets

The member's own pages say where its configuration came from: the Overview's
*Configuration* tile reads *From the allocator*, with the bundle in force and
the member's name and a dot, green while the latest bundle is in force and
red while it is refused or not written, and links the member's view; its
configuration card and `/collectors` name the allocator's address and link
back to the member's view
([Pages](ENDPOINTS.md)).


A member's id in the members and in the spread links to its view,
`GET /?member=<id>`: what that one exporter replica has, to answer "which
targets does this pod scrape?" without reading its bundle. It shows the
member as the members do, its capacity among them, and beside its address
a link to its own [status page](STATIC-TARGETS.md#status-page),
`http://<address><static targets path>/status`, then

- the static targets it owns, those whose last scrape needs attention first
  and then by name, with the [result](ALLOCATOR-RESULTS.md#scrape-results) of each and the count
  of each result; each name linking the series the
  member serves of it, `http://<address><static targets path>?targets=<name>`,
  each with its target, collector, labels, interval and weight;
- the static targets that it keeps draining, while there are any. Each name
  links to its series on the member, as an owned target's does, and each has the member that it
  moved to (linking to that member's view), how much longer it drains, and
  its weight;
- the probe targets service discovery routes to it, each with its job,
  collector and weight; under them, folded, the count and the weight of each
  probe job when they are of more than one.

The links to the member's own pages are to the address its heartbeats
advertise, a pod IP on Kubernetes: they open where the browser reaches that
address, inside the cluster or over a VPN to it. From a `kubectl
port-forward` of the allocator they do not; forward the member's pod, and
open the same path on the forwarded port.

The counts are the spread's for the member.

- A target is shown as the exporter's pages show it, with its credentials
  withheld. A URL's user and password are shown as `redacted`. The values of
  query and path parameters whose names read as credentials', such as
  `token` or `access_token`, are shown as `<redacted>`. A static target's
  `params` and `request` block are not shown at all.
- A filter box above the lists hides, as it is typed, the rows that do not
  contain its text, in any case. It matches the row's name, target,
  collector, a label as `name=value`, job, or the member that it moved to,
  each on its own. Text running across two of them, or in another column
  such as an interval, matches nothing. This needs no page load. Search all,
  or Enter, asks the allocator with `?filter=<text>`, which applies the same
  match to every target of the member before the bound below. A filter of
  spaces alone is no filter.
- On a phone, each row's cells stack, each beside its name, which stays on
  the first line of the value, even for a label that wraps.
- Each list holds at most 1000 targets, so a member with a share of tens of
  thousands stays a page that a browser draws at once. A list cut short
  says how many are left out, and the filter finds them.
- The view refreshes itself as the page does, with the filter kept.

Its bar's JSON link is `GET /v1/status?member=<id>`, the same as JSON:
`generated_at`, `member`, `filter`, `limit` (1000), `partial`, `leader`,
`status` (the member as `members.list` has it), `static` and `draining`
(`total`, `matching` and `list`, each with `name`, `collector`, `target`,
`labels`, `interval`, `weight`, and while draining `moved_to` and
`drains_for_seconds`), and `probes` (`jobs`, each with `job`, `collector`,
`targets` and `weight`; `total`, `matching` and `list`, each with `job`,
`collector`, `target` and `weight`).

A member that the allocator does not know is answered `404` as JSON, while
the page and its fragment say so with `200`. A view left open and refreshing
itself, of a member that has gone, therefore shows that it has, with its
filter box hidden. `?member=` without an id is answered `400`. A
follower serves no member's view, as it serves no
members. The page names the leader, whose page has it, and the JSON is
`partial`, with the leader's address. A probe job's name in the member's
view links to the job's view.

### A probe job's targets

A probe job's name in the probe jobs table links to its view,
`GET /?job=<name>`: where that job's targets go, to answer "which pod probes
this site?" without asking service discovery. It shows

- the job: its collector, its targets (listed and discovered), and their
  weight together with the job's weight, or its `weight_label` and the
  weight that a target falls back on. Also its shard key, its labels (a
  label written `""` left out), its params, and its discovery sources. Each
  source has its kind, its result and how often it is asked, and, while it
  fails, its error on a line of its own;
- the members that it is routed among, each linking to its view. Each has the
  targets of the job that it has, their weight, and a bar of them, the most
  first, with the fewest, the most and the average above them. The imbalance
  is marked as in the probe jobs table;
- its targets, by target, each with the member service discovery routes
  it to, which links to that member's view, the labels its discovery
  source gave it, but those the job's own labels set or take away, and its
  weight.

A discovered target's source labels, those whose names start with `__`,
such as `__meta_kubernetes_namespace`, which the job's relabeling reads, are
often a dozen per target, and the page leaves them out. *Show source
labels*, under the filter of a job with discovery sources, shows them: it
puts `?meta=1` in the URL, or takes it out, and refreshes the content, so the
auto-refresh and a bookmark keep the choice. A refresh still waiting for the
previous URL is abandoned for one of the current URL, so a click is never
lost to a refresh in flight, and the answer shown is always for the latest
choice. A target keeps its line where it fits, with the labels wrapping
first. The filter, as it is typed and with Search all, matches only the
labels shown: while the source labels are left out, `__meta_zone=ams`
matches nothing.

The counts are the spread's for the job. A target is shown with its
credentials withheld, as on a member's view. A param whose name reads as a
credential's, such as `api_key` or `token`, is shown as `<redacted>`. Any
other param is shown as written, with anything in its value that reads as a
credential masked. The filter box, Search all (`?filter=<text>`), the bound
of 1000 targets and the refresh work as on a member's view. The filter
matches a target, its member, and its labels shown as `name=value`.

Its bar's JSON link is `GET /v1/status?job=<name>`, the same as JSON, with
every label of a target, its source labels included, which its `?filter=`
matches: `generated_at`, `job`, `filter`, `limit` (1000), `partial`,
`leader`, `spread` (the job as `spread.jobs` has it, its `members` the most
first), `shard_key`, `job_weight` and `weight_label`, `labels`, `params`,
`sources` (as the status's `sources` have them) and `targets` (`total`,
`matching` and `list`, each with `target`, `member`, `labels` and
`weight`), and, of a job that is a [discovery rule](DISCOVERY-RULES.md),
`rule_status`, the rule as the status's `rules` have it, which the page
shows with a form that explains what the rule makes of an endpoint.

A job that the probe targets file does not have is answered `404` as JSON,
while the page and its fragment say so with `200`, with the filter box
hidden. A view left open over a reload that renamed the job therefore shows
it. `?job=` without a name is answered `400`. A follower serves no job's
view: the page names the leader, and the JSON is
`partial`, with the leader's address.

### A discovered_targets entry's targets

A `discovered_targets` entry's name in the static targets table, and in the
discovery sources table's Feeds column, links to its view,
`GET /?entry=<name>`. The view shows where the static targets that the entry
makes from its sources' findings go, to answer "which pod scrapes this
node?". It shows

- the entry: its targets and their weight, its shard key, its labels, a
  label written `""` left out, and its discovery sources, each with its
  kind, result and how often it is asked, and its error while it fails;
- the members of the member list, each linking to its view. Each has the
  entry's targets that it owns, their weight, and a bar of them, the most
  first, with the fewest, the most and the average above them. The imbalance
  is marked as in the static targets table;
- its static targets, those whose last scrape needs attention first and then
  by name, each with the [result](ALLOCATOR-RESULTS.md#scrape-results) of that scrape, its target, its credentials
  withheld as on a member's view, its collector, the member that owns it,
  linked to its view, its labels and its weight.

The counts are the spread's for the entry. The filter box, Search all
(`?filter=<text>`), the bound of 1000 targets and the refresh work as on a
member's view; the filter matches a target's name, target, collector,
labels as `name=value`, last result and error, and the member that owns it.

Its bar's JSON link is `GET /v1/status?entry=<name>`, the same as JSON:
`generated_at`, `entry`, `filter`, `limit`, `partial`, `leader`, `spread`
(the entry as `spread.static` has it, its `members` the most first),
`shard_key`, `labels`, `sources` and `targets` (`total`, `results`, `matching` and
`list`, each with `name`, `collector`, `target`, `labels`, `interval`,
`weight`, `scrape` and `member`). A discovery rule's view, `/?rule=<name>`, is the
same, with `rule` and `rule_status`, the rule as the status's `rules` have
it, which the page shows with a form that explains what the rule makes of
an endpoint.

An entry that the static target file does not have is answered `404` as
JSON, while the page and its fragment say so with `200`, with the filter box
hidden. `?entry=` without a name is answered `400`. A follower serves no
entry's view: the page names the
leader, and the JSON is `partial`.

A [discovery rule](DISCOVERY-RULES.md) of the static target file has the same
view, `GET /?rule=<name>` and `GET /v1/status?rule=<name>`, linked from the
discovery rules table: its targets, its weight and its observers in place of
the entry's sources, with `"rule": true` in the JSON and no shard key or
labels, since each target has its own. A probe job rule links its job's
view, whose sources are its observers and whose collector, of a rule of
`from_annotations`, is the collectors its annotations may name.
A rule's view explains a match in place, `/?rule=<name>&endpoint=<key>`
or `/?job=<name>&endpoint=<key>`, its form keeping the view's filter, source
labels and auto-refresh, and
`GET /v1/status?rule=<name>&endpoint=<key>` as JSON
([Status and explanations](DISCOVERY-RULES.md#status-and-explanations)).

## Metrics

`/metrics` publishes the allocator's own metrics in groups, as the
exporter's [self-metrics](SELF-METRICS.md#groups) are:

| Group | Families |
| --- | --- |
| `core` | Whether the allocator works: `pue_allocator_members`, `pue_allocator_generation_info`, the reloads, the member changes and the members refused or kept out. Always on, with no switch. |
| `allocation` | What each member is given: `pue_allocator_targets`, `pue_allocator_assigned`, `pue_allocator_assigned_weight`, `pue_allocator_member_capacity`, `pue_allocator_member_load_ratio`, `pue_allocator_overloaded_members`, `pue_allocator_targets_per_member` and `pue_allocator_weight_label_fallbacks_total`; and how its scrapes went: `pue_allocator_static_target_results`. |
| `discovery` | The discovery sources' and, with the [discovery rules](DISCOVERY-RULES.md#metrics), the observers' and rules' families. |
| `peers` | The families of `--peers`; published only with it. |
| `runtime` | The `go_` and `process_` series every Go program publishes, named and meaning as `prometheus/client_golang` has them, as the exporter's runtime group does ([Self-metrics](SELF-METRICS.md)). |
| `otlp` | `pue_allocator_otlp_exports_total{result}`, `pue_allocator_otlp_points_sent_total` and `pue_allocator_otlp_last_export_success_timestamp_seconds`; published only while the metrics are sent over OTLP. |

Every group is on unless the file of `--self-metrics.file` switches
it off. On a follower `allocation` and `discovery`, and the members and
generations of `core`, are off whatever the file says: they are the
leader's ([Leader-only metrics](#leader-only-metrics)), and they come back
from the scrape after it comes to lead. The same file may send every series of `/metrics` over OTLP, with
the exporter's `otlp` block ([OTLP](OTLP.md)) for the metrics alone:
`logs`, `traces` and `probe_attributes` are refused. The instance sends
them each `interval` (`30s`), as the resource `service.name`
`pue-allocator` unless `service_name` names another, with
`service.instance.id` the instance ID unless `resource_attributes` sets it,
so the instances of a cluster, which read one file, send their series
apart. An export that fails is not retried: the next sends every series
again. It is logged once, until one succeeds again. The file is read at
the start; a change takes a restart.

```yaml
# pue-allocator --self-metrics.file=self-metrics.yaml
groups:
  discovery: false   # every other group stays on
otlp:
  enabled: true
  endpoint: http://otel-collector:4318/v1/metrics
  interval: 30s
```

*Self-metrics* on the status page shows the groups, read only: each on
or off, *set* where the file sets it, *always* for `core` and *not in use*
for `peers` without `--peers` and `otlp` while nothing is sent over OTLP,
and how the OTLP export goes. An instance that does not lead leaves the
`allocation` and `discovery` groups out, which it does not publish, and
says that they are the leader's. `/v1/status` gives the same as
`self_metrics`. `pue-allocator --print-schema=self-metrics` prints the
file's JSON Schema, `configs/allocator-self-metrics.schema.json`.

| Metric | Type | Meaning |
| --- | --- | --- |
| `pue_allocator_members` | gauge | Members of the member list allocation uses. |
| `pue_allocator_targets{kind}` | gauge | Targets of the input files in force, `static` or `probe`. |
| `pue_allocator_assigned{member,kind}` | gauge | Static targets each member owns, without those it drains, and probe targets routed to it. |
| `pue_allocator_assigned_weight{member,kind}` | gauge | The weight of what `pue_allocator_assigned` counts: a static target that moved weighs on its new owner, not on the member that keeps it draining ([Weights and capacity](#weights-and-capacity)). |
| `pue_allocator_member_capacity{member}` | gauge | The capacity each member is placed by: its capacity in the member list, or, for a live member outside it that a probe is routed to, its last heartbeat's. |
| `pue_allocator_member_load_ratio{member}` | gauge | Each member's static and probe weight over its fair share, the members' weight times its capacity over theirs: `1` for weight in proportion to capacity. |
| `pue_allocator_overloaded_members` | gauge | Members whose weight is above `--allocation.balance-factor` times their fair share because a unit is too heavy for any member's room: still above it without their lightest unit, or filled by a unit above it alone. A member above it by less than a unit, as whole units leave some at a balance factor near 1, is not counted. |
| `pue_allocator_weight_label_fallbacks_total{kind,owner,reason}` | counter | Discovered targets whose owner's `weight_label` gave no weight, which took the owner's weight instead, counted as each begins to fall back, by `reason`: `missing`, `not_a_number`, `out_of_range` or `too_many_decimals`. |
| `pue_allocator_static_target_results{result}` | gauge | Static targets by the result of their last scrape, as the last heartbeats told: `success`, `partial`, `failed`, `stale`, `backoff` or `not_scraped` ([Scrape results](ALLOCATOR-RESULTS.md#scrape-results)). |
| `pue_allocator_targets_per_member{kind}` | gauge | Those allocated to the members, by `kind`, divided by the number of members: what each replica has on average; `0` with no member. |
| `pue_allocator_generation_info{member,generation}` | gauge | `1`, with the generation of each member's bundle. |
| `pue_allocator_reloads_total{result}` | counter | Changed input files put in force (`success`) or refused (`failure`). |
| `pue_allocator_member_changes_total` | counter | Changes of the member list after the first. |
| `pue_allocator_members_refused_total` | counter | Heartbeats of new members refused because `--members.max` members were live. |
| `pue_allocator_members_missing_request_types` | gauge | Live exporters kept out of the member list because their build lacks request types of the configuration's collectors ([Members and allocation](#members-and-allocation)). |
| `pue_allocator_members_other_version` | gauge | Live exporters kept out of the member list because they run another version than the allocator's, with `--members.same-version`; `0` without it ([Exporters of another version](#exporters-of-another-version)). |
| `pue_allocator_members_same_name` | gauge | Members under whose name two exporters heartbeat, each scraping the member's share; `0` unless two exporters were given one `--allocator.member` ([Members and allocation](#members-and-allocation)). |
| `pue_allocator_discovered_targets{kind,owner,source}` | gauge | Targets of each discovery source's last good answer, by `kind` (`probe` or `static`), `owner` (the probe job or the `discovered_targets` entry) and `source` (its name); `0` before it answers. |
| `pue_allocator_discovery_refreshes_total{kind,owner,source,result}` | counter | Answers of each discovery source taken (`success`), and its failures (`failure`), each counted. |
| `pue_allocator_discovery_last_success_timestamp_seconds{kind,owner,source}` | gauge | When each discovery source last answered, in Unix seconds; `0` before it does. |
| `pue_allocator_peers` | gauge | With `--peers`: the live instances, this one included. |
| `pue_allocator_peers_needed` | gauge | With `--peers`: how many instances must be live, this one included, for one to lead: a majority of `--peers.count`, or of the instances found when those are more. `0` before the first check. |
| `pue_allocator_peer_up{peer}` | gauge | With `--peers`: `1` for each other instance that is live, by its address, `0` for one that has stopped answering, until its name no longer resolves to it. |
| `pue_allocator_is_leader` | gauge | With `--peers`: `1` while this instance leads and asks the discovery sources, `0` while it follows or none leads. |
| `pue_allocator_leader{peer}` | gauge | With `--peers`: `1`, with the address of the instance this one takes for the leader, `self` while it leads without knowing its own address. No series while none leads. |
| `pue_allocator_leader_changes_total` | counter | With `--peers`: changes of the leader after the first; losing it and finding the next is one. |
| `pue_allocator_snapshot_age_seconds` | gauge | With `--peers`: seconds since this instance last held what the leader's snapshot holds, having fetched it, or since its start before the first time; `0` while it leads. Up to about 10 seconds plus `--peers.check-interval` while the follower is up to date, since the leader holds a fetch that brings nothing new. It grows beyond that while the snapshot cannot be fetched, and while the instances' input files differ in their discovery sources. |
| `pue_allocator_peer_failures_total{request}` | counter | With `--peers`: requests to the other instances that failed, `check` or `snapshot`. |
| `pue_allocator_otlp_exports_total{result}` | counter | With an OTLP export: exports of the allocator's own metrics, by `result`, `success` or `failure`. |
| `pue_allocator_otlp_points_sent_total` | counter | With an OTLP export: data points the exports delivered. |
| `pue_allocator_otlp_last_export_success_timestamp_seconds` | gauge | With an OTLP export: when an export last succeeded, in Unix seconds; `0` before the first. |

A follower serves `pue_allocator_reloads_total` and the families of
`--peers` alone, and those of `runtime` and `otlp`, which are its own
process's ([Leader-only metrics](#leader-only-metrics)).

With the [discovery rules](DISCOVERY-RULES.md#metrics), the observers are
counted by `pue_allocator_observer_endpoints`,
`pue_allocator_observer_refreshes_total` and
`pue_allocator_observer_last_success_timestamp_seconds`, by `observer`, in
place of the discovery sources' families, and each rule by
`pue_allocator_rule_endpoints_matched`, `pue_allocator_rule_targets`,
`pue_allocator_rule_endpoints_skipped` and `pue_allocator_rule_errors_total`,
by `rule`.

With `--peers`, only the leader asks the discovery sources, so only its
`pue_allocator_discovery_refreshes_total` and
`pue_allocator_discovery_last_success_timestamp_seconds` move, and only it
logs a source's failures, except for the leader's snapshot of a source that
a follower refuses. A follower's `pue_allocator_discovered_targets` counts
the targets of the snapshot that it took.

## On Kubernetes

The Helm chart deploys the allocator with `allocator.enabled`, beside the
exporter, and switches the replicas to allocator mode; see
[Target allocator](../charts/prometheus-universal-exporter/README.md#target-allocator)
in the chart README.

- **Allocator pods.** It runs `allocator.replicas` allocators, two by
  default, from the exporter's image, behind a headless Service on port
  9116. Each hears every heartbeat, because a replica heartbeats to every
  address that the Service's name resolves to, so for the members and the
  allocation they need no leader.
- **Peers.** With a discovery source, in a probe job or in the static
  targets, each allocator is run with `--peers` naming that Service, and with
  `--peers.self` set to its pod's IP. The pods are then peers, and only the
  leader asks the sources
  ([Instances with discovery](#instances-with-discovery)). The allocator's
  NetworkPolicy admits the allocator's own pods.
- **Rollouts.** They are rolled out as any Deployment is, one at a time,
  under a disruption budget of `maxUnavailable: 1`. A new pod counts as
  available `max(allocator.settle, 2m)` plus `allocator.heartbeatInterval`
  after it is ready. By then it has formed its first member list and the
  replicas have heard of it, whatever interval the old pods said, up to the
  2m that bounds it ([Members and allocation](#members-and-allocation)). A
  rollout therefore does not replace the last old pod before a new one
  hands out targets, even with one pod.
- **Inputs.** The configuration (`config.data`), and
  `allocator.staticTargets.data` and `allocator.probeJobs` (the static
  targets and the probe jobs), are mounted into the allocator only. A change
  to them rolls the allocator, and reaches the replicas as a new bundle
  without a restart. A change of [`web.ui`](#status-page) alone rolls no
  pod, unless `allocator.configWatchInterval` is `0`.
- **Stopping replicas.** A pod that stops keeps serving for
  `server.shutdownDelay`, 45 seconds with the chart's defaults, and a
  `PodMonitor` reads the static targets, so that a rollout leaves no gap in a
  target ([Handover](#members-and-allocation);
  [Shutting down](../charts/prometheus-universal-exporter/README.md#shutting-down)
  in the chart README).
- **Replicas.** The replicas get `--allocator.url`, their pod's name as the
  member and their pod's IP as the address to advertise. They keep their
  bundle in an `emptyDir`, and keep the credential Secrets mounted, which
  the allocator does not need.
- **Token.** The allocator always runs with `--web.token-file`, and the
  replicas and Prometheus send its token: from the Secret that
  `allocator.tokenSecret.name` names or, by default, from one that the chart
  generates and keeps across upgrades (see
  [The allocator's token](../charts/prometheus-universal-exporter/README.md#the-allocators-token)).
  The default NetworkPolicy admits any Prometheus-labelled pod of the
  cluster, which without the token could heartbeat as a replica and be
  handed targets.
- **The bundle directory.** The `emptyDir` survives a container restart but
  not the pod's replacement. A new pod starts with no bundle, not ready, and
  waits for the allocator, answering every endpoint except `/health` and
  `/ready` with `503` until the first bundle brings its `web.basic_auth`,
  the self-metrics included (see
  [Configuration from the target allocator](CONFIGURATION-FILES.md#configuration-from-the-target-allocator)).
  A restarted container starts with the bundle that its exporter installed
  there, and with nothing else: a `config.yaml` put into the directory by
  other means is removed.
- **Prometheus.** Each probe job becomes a Prometheus Operator
  `ScrapeConfig` reading `/v1/sd/<job>`.
- **Kubernetes discovery.** A `kubernetes` discovery source, in a probe job
  or in the static targets, gives the allocator a ServiceAccount of its own,
  with its token mounted. It also gets a Role in each namespace that it
  lists, or a ClusterRole for `all_namespaces`, allowing `list` on
  EndpointSlices. `allocator.serviceAccount.name` runs the allocator as an
  existing account instead, to which those Roles are bound.

The files a `file_sd` source reads, and an `http_sd` source's
`bearer_token_file` and `tls` files, must be in the allocator's pod:
`allocator.extraVolumes` and `allocator.extraVolumeMounts` mount them there,
as `extraVolumes` and `extraVolumeMounts` mount files into the exporter's.
With the file_sd files in a ConfigMap `websites-sd`:

```yaml
allocator:
  enabled: true
  extraVolumes:
    - name: file-sd
      configMap:
        name: websites-sd
  extraVolumeMounts:
    - name: file-sd
      mountPath: /etc/pue-sd
      readOnly: true
  probeJobs:
    - name: websites
      collector: html_status
      target_template: https://{{address}}/health
      discovery:
        - file_sd:
            files: [/etc/pue-sd/*.json]
```

The paths are absolute: a relative one is taken against the directory of the
file that names it, which in the chart is a ConfigMap of the chart's own. The
kubelet updates a ConfigMap volume in place, not one mounted with `subPath`,
and the source reads the files again every `refresh_interval`, so a change to
the ConfigMap reaches the allocator without a rollout.

The allocator's ServiceMonitor scrapes every pod, and has one pod's series
of the allocation, the leader's ([Leader-only metrics](#leader-only-metrics)).
`allocator.peerCheckInterval`, `allocator.peerCheckTimeout`,
`allocator.peerSnapshotTimeout` and `allocator.peerFailureThreshold` give
the peers' timings, `--peers.check-interval`, `--peers.check-timeout`,
`--peers.snapshot-timeout` and `--peers.failure-threshold`, and the
allocator pods' grace period covers the longer wait at their stop that a
longer interval or timeout makes. Each fails rendering without a discovery
source. Each allocator
pod's [status page](#status-page) is reached with `kubectl port-forward`, the
leader's by the pod IP every pod's page names; see
[The allocator's status page](../charts/prometheus-universal-exporter/README.md#the-allocators-status-page).

Since each replica scrapes only its share of the static targets, adding
replicas spreads them thinner, and the chart's `autoscaling` can scale the
replicas on the static targets per pod, `autoscaling.targetStaticTargetsPerPod`,
or on how busy they are, `autoscaling.targetBusy`, with a
HorizontalPodAutoscaler or with KEDA
([Autoscaling](SELF-METRICS.md#autoscaling)).

## Without Kubernetes

Run `pue-allocator` on one host, or on several, each given `--peers` with
every host's IP address when there is a discovery source, or a name resolving
to all of them and `--peers.count`
([Instances with discovery](#instances-with-discovery)). With two, both must
be up for new targets to be discovered; with three, two. Start each
exporter with `--allocator.url=http://allocator.internal:9116`, and point
Prometheus's `http_sd_configs` at the same address, with one scrape
configuration per probe job. systemd units, Compose and plain VMs need
nothing else.
