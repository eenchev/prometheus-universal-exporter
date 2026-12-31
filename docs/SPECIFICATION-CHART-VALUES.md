# Helm Chart Specification — Values

This is a part of the [chart specification](SPECIFICATION-CHART.md), which
lists its parts and keeps its section numbers.

---

### 33.10 Helm values

`values.yaml` MUST document all user-configurable settings. At minimum:

```yaml
image: {}
replicaCount: 1
nameOverride: ""
fullnameOverride: ""
resources: {}
server: {}
service: {}
config: {}
staticTargets: {}
serviceAccount: {}
securityContext: {}
podSecurityContext: {}
podLabels: {}
podAnnotations: {}
priorityClassName: ""
nodeSelector: {}
tolerations: []
affinity: {}
topologySpreadConstraints: []
monitors: []
networkPolicy: {}
```

The chart MUST provide sane production defaults and avoid hardcoding environment-specific values.

Helm reads a value that is null as its key removed, with the defaults under
it, and an empty block of a values file, its keys commented out, is a null.
A block of values written so MUST NOT fail rendering with an error of the
templates that names no key, as `nil pointer evaluating interface
{}.enabled` is: a feature's own block — `allocator`, `webAuth`,
`targetAuth`, `sshAuth`, `sqlAuth`, `kubernetesAccess`, `healthProbes`,
`goGC` — MUST render as the feature off or at its default, and any other
block whose keys a template reads MUST fail rendering naming the block, as
`ingress is null, which removes every default the chart has under it`, with
what to do: delete the key, or write the keys meant under it. Every template
MUST make that check before it reads a value, so that the message does not
depend on which template Helm renders first.

Every flag a serving exporter takes MUST be rendered from a named value rather
than left to `extraArgs`, so it is documented, validated and covered by the
values schema:

| Value | Flag |
| --- | --- |
| `server.listenAddress` | `--web.listen-address` |
| `selfMetrics.path` | `--web.self-metrics-path`, a path of plain segments no other endpoint uses; the values schema refuses one the exporter would |
| `server.pythonPath` | `--python.path` |
| `server.logLevel` | `--log.level`, one of `debug`, `info`, `warn`, `error`; default `info` |
| `server.logTraceId` | `--log.trace-id`, rendered only when `true`; default `false` |
| `server.probeTimeoutOffset` | `--probe.timeout-offset`, a Go duration of zero or more, `0` also as a number |
| `server.probeDefaultTimeout` | `--probe.default-timeout`, a Go duration of zero or more, `0` also as a number |
| `server.probeMaxTimeout` | `--probe.max-timeout`, a positive Go duration |
| `server.probeMaxConcurrent` | `--probe.max-concurrent`, a whole number from 0 to 2147483647, as a number or as a string of digits with no zero before another digit; 64 by default; empty renders no flag |
| `server.pythonMaxWorkers` | `--python.max-workers`, a whole number from 0 to 2147483647, as a number or as a string of digits with no zero before another digit; 24 by default; empty renders no flag |
| `server.pythonMaxIdleWorkers` | `--python.max-idle-workers`, a whole number from 0 to 2147483647, as a number or as a string of digits with no zero before another digit, `0` rendered and keeping no worker idle; empty renders no flag, and anything else MUST fail rendering, its message saying that 0 keeps no worker idle |
| `server.pythonIdleTimeout` | `--python.idle-timeout`, whole hours, minutes and seconds of at least `1s`, the exporter's least; empty renders no flag, and `0s` or anything else MUST fail rendering, in the template whether or not the schema is checked |
| `server.shutdownTimeout` | `--web.shutdown-timeout`, whole hours, minutes and seconds such as `30s` or `1m30s`, positive |
| `server.shutdownDelay` | `--web.shutdown-delay`, whole hours, minutes and seconds such as `5s`, `0s` allowed; empty, the default, renders `5s`, or with the allocator the longest of `5s`, `allocator.scrapeConfig.refreshInterval` plus 10 seconds while a probe job's ScrapeConfig is rendered, and `staticTargets.monitor.interval` plus 15 seconds while the static targets monitor of the allocator's static targets is a PodMonitor, at most `60s`; either interval empty counts as `1m`, and a part of a second as one |
| `server.enableLifecycle` | `--web.enable-lifecycle`, rendered only when `true`; default `false` |
| `server.debug` | `--web.debug=<level>`, rendered only for `edit`, `full` or `dangerous`; empty, the default, `off` and `false`, which an unquoted `off` is to YAML, render no flag, and any other value MUST fail rendering, by the schema's enum and in the template. At `dangerous` the install notes MUST warn that the playground runs Python, reads the pod's files and makes its own requests, and that it is never for a shared deployment |
| `server.gzipLevel` | `--web.gzip-level=<level>`, a whole number from 0 to 9, as a number or as a string; empty, the default, renders no flag, `0` MUST render, and any other value MUST fail rendering, by the schema and in the template |
| `server.allocatorCapacity` | `--allocator.capacity=<capacity>`, rendered only with `allocator.enabled`: a number from `0.1` to `100` with at most three decimals, as a number or as a string; empty, the default, renders no flag, set without `allocator.enabled` MUST fail rendering naming both, and any other value MUST fail rendering, in the template whether or not the schema is checked |
| `server.statusRefresh` | `--web.status-refresh=<interval>`, `off` or whole hours, minutes and seconds from `30s` to `24h`, `false`, which an unquoted `off` is to YAML, being `off`; empty, the default, renders no flag, and any other value MUST fail rendering, in the template whether or not the schema is checked |
| `server.allowedHosts` | `--web.allowed-hosts=<names>`, the list's entries and, with `ingress.enabled`, each `ingress.hosts` entry's `host`, each once, comma-separated; with neither, no flag MUST be rendered, and an entry that is no host name or `*.` glob of one MUST fail the schema |
| `server.configWatchInterval` | `--config.watch-interval=<interval>`: a Go duration from `0` to `24h`, `0` also as a number; empty, the default, renders no flag, and any other value MUST fail rendering, in the template whether or not the schema is checked |
| `server.expandEnv` | `--config.expand-env` |
| `staticTargets.expandEnv` | `--static-targets.expand-env`, rendered only when `true` and `staticTargets.enabled` |
| `staticTargets.enabled`, `staticTargets.fileName` | `--static-targets.file=/etc/prometheus-universal-exporter-static-targets/<fileName>`, rendered only when enabled (§ 33.2) |
| `staticTargets.path` | `--web.static-targets-path`, always rendered; a path of plain segments that is neither `selfMetrics.path` nor another endpoint's; default `/static-targets` |
| `goMemLimit.enabled`, `goMemLimit.ratio` | `--runtime.memory-limit-ratio` of the exporter and the target allocator, rendered only when enabled (§ 33.1) |
| `config` | `--config.file`, the chart's mount path of `config.yaml` (§ 33.2), rendered unless `allocator.enabled` |
| `allocator.enabled` | `--allocator.url`, `--allocator.cache-dir`, `--allocator.member`, `--allocator.advertise`, rendered only when enabled (§ 33.10c) |
| `allocator.tokenSecret.name`, `allocator.tokenSecret.key` | `--allocator.token-file`, rendered whenever `allocator.enabled`, naming the generated Secret's token when the name is empty (§ 33.10c) |
| `allocator.staticTargets.expandEnv` | `--static-targets.expand-env`, rendered only when `true` and `allocator.enabled` (§ 33.10c) |

An invalid value MUST fail rendering and be refused by the values schema.

A whole number of the values MUST be rendered as the whole number it is,
written out in digits, however it was written and however Helm hands it to
the templates. Helm reads a number of a values file, and of `--set-json`, as
floating point, and a template prints a floating-point number of a million or
more with an exponent, so `2000000`, `2e6` and `2000000.0` MUST all render
`2000000`, and never `2e+06`, wherever the chart renders the value: in a
flag, a count, a number of seconds and a port alike. The templates MUST
decide what a whole number is by its value, not by how a template prints it.

The whole numbers the templates print themselves each have a range:
`replicaCount`, `terminationGracePeriodSeconds`,
`allocator.terminationGracePeriodSeconds`, a preStop hook's `sleep.seconds`,
`server.probeMaxConcurrent`,
`server.pythonMaxWorkers`, `server.pythonMaxIdleWorkers`, and a `podDisruptionBudget.minAvailable` or
`maxUnavailable` given as a number, from 0 to 2147483647;
`autoscaling.minReplicas`, `maxReplicas`,
`targetCPUUtilizationPercentage` and `targetMemoryUtilizationPercentage`
from 1 to 2147483647; and `service.port` from 1 to 65535. 2147483647 is what
a Kubernetes count holds, and the most the exporter's count flags take on
every platform; the exporter takes a larger count on a 64-bit platform
(SPECIFICATION-EXPORTER.md § 30), and Kubernetes a longer grace period, and
the chart MUST NOT. A fraction, and a
number outside its range — one too large for a template to hold as a whole
number among them, which MUST NOT be rendered as another number — MUST be
refused by the values schema, which MUST carry each maximum, and, with the
schema skipped, MUST fail rendering with a message that names the value,
gives the range and writes the number out, in digits when it is below
10^21 and as Helm's `toJson` prints it from there. A count flag given as a
string MUST be a string of digits within the same range with no zero before
another digit, since the exporter's flag reads `010` as eight and refuses
`08`, and MUST be rendered as it is written; the schema's pattern for it
MUST be the templates'. A `podDisruptionBudget.minAvailable` or
`maxUnavailable` given as a string is rendered bare, so a string of digits
becomes the number, and MUST be a whole number in the same range with no
zero before another digit, since YAML reads `010` as the octal number eight,
or a percentage from `0%` to `100%` written the same way, since Kubernetes
refuses a budget's percentage past 100%; anything else MUST be refused by
the values schema, whose pattern MUST be the templates', and, with the
schema skipped, MUST fail rendering with a message naming the value and
saying what it may be. A value left out or null MUST render nothing for the
number, which is then Kubernetes' to default.

A message that names a number of the values — a grace period too short for
the shutdown, a monitor's `port` given as its number, a `goGC.percent` out of
range — MUST write it out too, and the notes MUST compare a budget's
`minAvailable` with the replica count as the numbers they are. The whole
numbers inside the Kubernetes shapes the chart passes through (§ 33.10b) — a
security context's `runAsUser`, `runAsGroup` and `fsGroup`, the probes'
timings, `resources`, `strategy.rollingUpdate`, tolerations, relabelings —
MUST stay written out in digits, as `toYaml` writes every whole number of
up to eighteen digits, a user ID such as `1000680000` included, and the
chart MUST hand each such shape to `toYaml` rather than print a number of
it itself. The templates do not bound them. The values schema MUST bound
the probes' timings and the rolling update's counts as Kubernetes does, so
a value Kubernetes would refuse when the Deployment is applied fails at
rendering instead: each timing a whole number up to 2147483647, from 0 for
`initialDelaySeconds` and from 1 for the others, `successThreshold` 1 on
the liveness probe, the one value Kubernetes takes there; `maxSurge` and
`maxUnavailable` a whole number from 0 to 2147483647, or a percentage with
no zero before another digit, of at most 2147483647 for `maxSurge` and at
most `100%` for `maxUnavailable`, as Kubernetes bounds it; and neither a
string of digits alone, which `toYaml` renders as a string and Kubernetes
refuses. Both rendered as 0, as `0` or `0%` in either, MUST fail rendering,
refused by the schema and, with it skipped, by the templates with a message
naming both keys, since Kubernetes refuses a rolling update that could
neither add a pod nor take one away; a count left out is not rendered and
is Kubernetes' default, 25%, and with `Recreate` neither is rendered. The
other shapes are Kubernetes' to bound.

`server.probeTimeoutOffset`, `server.probeDefaultTimeout`, `server.probeMaxTimeout`, `server.pythonMaxIdleWorkers`, `server.pythonIdleTimeout` and `server.shutdownTimeout` MUST default to empty
and, while empty, MUST NOT render their flags at all, so the exporter's own default applies and an image
older than the flag still starts. A test MUST fail when the exporter has a flag
the chart neither renders nor refuses as one-shot (§ 33.10a). The chart
README's flag table MUST list every flag the chart renders, and its
description of the one-shot flags every flag the chart refuses as one; a test
MUST compare that table, that description and the table above with the flags
the exporter defines and the chart renders, and fail when any is incomplete.

`server.probeMaxConcurrent` and `server.pythonMaxWorkers` MUST default to
limits that keep the pod within the default `resources.limits.memory`, since
the chart, unlike the exporter, knows what memory the pod has: 64, one trip
for each 8 MiB of 512 MiB, and 24 workers, of which each takes 11 MB or more.
Neither stands in for the other: a trip of a Python collector holds a worker
besides its answer, and an idle worker holds no trip. Empty MUST render no
flag, as for the values above. A change to the default memory limit changes
both.

### 33.10a Extra volumes and command-line arguments

The chart mounts the ConfigMap it renders and passes the flags it derives from
its own values. Everything beyond that MUST be reachable without forking the
chart, through three values taking the ordinary Kubernetes and command-line
shapes:

- `extraVolumes` and `extraVolumeMounts`, passed through unchanged and appended
  after the volumes and mounts the chart creates. This is what mounts a
  ConfigMap or Secret the chart does not manage — an additional collector
  document, a CA bundle, a credential file — and, being the raw shapes, it
  covers projected volumes and emptyDirs as well without a value per kind.
- `extraArgs`, appended after the flags the chart renders, each entry a whole
  argument.

All three MUST default to empty, so a chart that is not asked for them renders
exactly as before.

Two collisions MUST fail rendering with a message naming the value to use
instead, because both otherwise fail at run time in a way that points somewhere
other than the values file:

- An `extraArgs` entry setting a flag the chart already renders. Go's flag
  package keeps the last occurrence, so the entry would win silently; for
  `--web.listen-address` the container port and the probes would still follow
  `server.listenAddress`, producing a pod that listens on one port while
  Kubernetes checks another. The rejected set MUST cover every flag the chart
  renders, and the message MUST name the value that controls it.
- An `extraVolumeMounts` entry whose `mountPath` is one the chart already
  mounts. A mount over the configuration directory replaces it, so the exporter
  starts with no `config.yaml` and crash-loops with an error about the missing
  file rather than about the mount that hid it. The reserved set MUST follow the
  values, so a path is reserved only while the chart actually mounts it: the
  configuration directory always, the static target directory while
  `staticTargets.enabled` is on, the allocator cache directory while
  `allocator.enabled` is on and the allocator token directory while a token
  is set (§ 33.10c), and `targetAuth.mountPath`,
  `webAuth.mountPath`, `sshAuth.mountPath` and `sqlAuth.mountPath` while
  each is enabled.

The chart's own mounts MUST NOT collide either, since a pod cannot mount two
volumes at one path: an enabled `targetAuth.mountPath`, `webAuth.mountPath`,
`sshAuth.mountPath` or `sqlAuth.mountPath` that is the configuration
directory, or two of them
being one path, MUST fail
rendering, naming the value and what it collides with, and so MUST two
`extraVolumeMounts` entries of one `mountPath`. Every one of these
comparisons MUST ignore a trailing slash, so `/etc/prometheus-universal-exporter/`
collides with `/etc/prometheus-universal-exporter`.

The configuration directory, the static target directory while
`staticTargets.enabled` is on, and `targetAuth.mountPath`,
`webAuth.mountPath`, `sshAuth.mountPath` and `sqlAuth.mountPath` while each
is enabled, are
ConfigMap, Secret and projected volumes, which Kubernetes mounts read-only, so no mount point can be created in them
and a mount below one leaves the container unstarted (CreateContainerError).
An `extraVolumeMounts` entry, a `subPath` file among them, or an enabled
credential's `mountPath` below one of them, and an enabled credential's
`mountPath` above the configuration or static target directory, MUST fail
rendering, naming the
value and the directory to mount outside of; the paths MUST be compared
cleaned, so doubled and dotted segments hide nothing. The values schema MUST
refuse such a path below the configuration directory where its pattern can
tell, and only where the templates refuse it too: an `extraVolumeMounts`
entry always, a credential's while it is enabled.

An `extraArgs` entry that does not begin with `--` MUST be rejected as well: a
bare word is read as a positional argument and ignored, so it would fail by
doing nothing. So MUST every one-shot flag, which prints something and exits so
that a pod started with it would restart for ever instead of serving:
`--dry-run` (SPECIFICATION-EXPORTER.md § 30), `--print-schema`,
`--version`, `--login.authorize` and the flags that go with it,
`--healthcheck` and `--help`.

### 33.10b Values schema

The chart MUST ship a `values.schema.json` describing every value in
`values.yaml`. Helm validates values against it on `template`, `install` and
`upgrade`, which is what turns a misspelled value into a failed render instead of
a Deployment that starts and quietly ignores what the operator asked for.

The schema MUST:

- declare a property for every key `values.yaml` sets, and set none the chart
  does not read, so the schema and the defaults describe the same chart. Two
  properties are the exception, since Helm passes them to a chart used as a
  dependency of another and a root schema that refuses unknown keys would
  otherwise refuse every parent chart: `global`, any object, which holds the
  parent's global values and is an empty map when it has none, and `enabled`,
  a boolean, the key a dependency's `condition` conventionally reads. The
  schema MUST allow both, `values.yaml` MUST set neither, and the templates
  MUST NOT read either;
- require nothing at the top level. Every value has a default, so an install
  passing no values MUST succeed;
- set `additionalProperties: false` on the top level and on the objects the
  chart defines itself, since an unknown key is a typo and rejecting it is the
  point of having a schema at all;
- constrain the values whose wrong value fails late rather than loudly: the
  enumerations the templates compare against (`image.pullPolicy`,
  `service.type`, `ingress` path types, `strategy.type`, a monitor's `type` and
  `auth.type`, `targetAuth.type`), a monitor's `auth` that is enabled without
  a `type` or a non-empty `secretName` (§ 42.7), a monitor's `port` and
  `namespaceSelector` (§ 33.5), Go durations, the Prometheus durations of
  the monitors' `interval` and `scrapeTimeout` — a monitor's, and
  `selfMetrics`' and `staticTargets.monitor`'s, which the Prometheus Operator
  takes as whole numbers of `y`, `w`, `d`, `h`, `m`, `s` and `ms`, with no
  fraction, `us` or `ns` — monitor names as DNS-1123 labels, the probes'
  timings (`terminationGracePeriodSeconds` on `livenessProbe` only, since
  Kubernetes refuses it on a readiness probe) and the rolling update's
  counts within what Kubernetes takes (§ 33.10), TCP port ranges, the
  maximum of every whole number the templates print themselves and the
  count flags' and the disruption budget's strings within it (§ 33.10),
  `server.listenAddress` in the same `host:port` shape the render-time check
  enforces, `goGC.percent` as the whole number from 1 to 10000 or the `off`
  the render-time check accepts (§ 33.1), the keys of `config.data` and
  `staticTargets.fileName` as ConfigMap keys (§ 33.2), a mount path inside the
  configuration directory (§ 33.10a), the rules of an enabled `sshAuth`
  and of an enabled `sqlAuth` (§ 42.6), the target allocator's refused
  combinations, probe job names and `settle` (§ 33.10c), and the `--` prefix
  on an `extraArgs` entry; and
- stay open where the chart passes a raw Kubernetes shape straight through —
  `resources`, `affinity`, the security contexts, `tolerations`, `env`,
  `envFrom`, `extraVolumes`, relabelings, network policy rules — beyond the
  fields Kubernetes itself requires. Constraining those would make the chart
  reject a field Kubernetes gained, for no benefit the API server does not
  already provide.

A value the schema rejects MUST fail rendering with the schema's own message.
The schema MUST NOT be used as a reason to change the values API: a value that
is optional today stays optional.

### 33.10c Target allocator

`allocator.enabled`, off by default, MUST deploy the target allocator beside
the exporter and switch the exporter pods to allocator mode. The allocator
MUST run as a `Deployment` of `allocator.replicas` pods, a whole number from 1
to 2147483647, 2 when it is empty, the default, from the exporter's image
unless `allocator.image` names another, running `/bin/pue-allocator`, the
binary beside the exporter's in the image. While a probe job or a `discovered_targets` entry of
`allocator.staticTargets.data` has a discovery source, the allocator MUST
also be run with `--peers=<fullname>-allocator.<namespace>.svc:9116`, the
headless Service below, `--peers.count` with the number of replicas, and
`--peers.self=$(POD_IP)`, with the environment
variable `POD_IP` set from the pod's `status.podIP` by the downward API, so
its pods are peers of which only the leader asks the sources; the
Deployment MUST then keep `allocator.replicas`, 2 when it is empty, and
be rolled out so that two majorities never run beside each other: with an
odd number of replicas from 3, `maxSurge: 0` and `maxUnavailable: 1`, and
else `maxSurge: 1` and `maxUnavailable: 0`; and the values schema and the templates MUST NOT refuse
`allocator.replicas` above 1 for it. Without a discovery source the
strategy, the three flags and the variable MUST NOT be rendered. The chart has no leader-only
value: a follower serves its own metrics alone in any case, so the
allocator's ServiceMonitor, which scrapes every pod, has the leader's series
of the allocation only.
`allocator.peerCheckInterval`, `allocator.peerCheckTimeout`,
`allocator.peerSnapshotTimeout` and `allocator.peerFailureThreshold`, empty
or `null` by default, MUST render `--peers.check-interval`,
`--peers.check-timeout`, `--peers.snapshot-timeout` and
`--peers.failure-threshold` after `--peers.self` when set, each taken as
written as the other duration values are, and nothing when empty; held to
the allocator's bounds, an empty one counting as the allocator's default
against the others (a check interval from `500ms` to `1m`, a check timeout
from `100ms` to less than the check interval, a snapshot timeout from the
check timeout to `5m`, a failure threshold a whole number from 1 to 20), or
rendering MUST fail, by the values schema where it can and by the template
also with the schema skipped; and any of them set without a discovery
source MUST fail rendering. With a discovery
source the allocator's pods MUST have `terminationGracePeriodSeconds` the
larger of 30 and the shutdown delay, the check interval and the check
timeout rounded up to whole seconds, plus 15, the 10 seconds the allocator
takes to stop its server and 5 for its exit, so Kubernetes does not kill a
peer still telling its peers it stops; without one it MUST NOT be rendered
while that need, of no check, is 30 seconds or less. A preStop sleep and
`allocator.terminationGracePeriodSeconds` change it as § 42.6e says.
With a discovery source `minReadySeconds` MUST also cover the time for which a
new instance does not vote, the failure threshold times the check interval and
the check timeout, plus a check timeout, and a tenth more. The chart
README MUST say how to reach an allocator pod's status page with `kubectl
port-forward`, give the token as a browser asks for it, and find the leader's
pod by the address every pod's page and `pue_allocator_leader{peer}` name.
The allocator MUST be run with `--web.listen-address=:9116`, `--config.file` naming the
configuration's `config.yaml`, `--static-targets.file` while
`allocator.staticTargets.data` is not empty, `--probe-targets.file` while
`allocator.probeJobs` is not empty, `--web.token-file` naming the token's
mounted file, `--log.level`
from `allocator.logLevel`, `--runtime.memory-limit-ratio` from `goMemLimit`
as the exporter's (§ 33.1), `--members.settle` from `allocator.settle` unless it is
empty (a Go duration from zero to `1h`, the allocator's bound, or rendering
MUST fail), `--members.heartbeat-interval` from `allocator.heartbeatInterval` unless it
is empty, `--config.watch-interval` from `allocator.configWatchInterval`
unless it is empty (a Go duration from zero to `24h`, the allocator's bound,
`0s` reading the input files once, or rendering MUST fail),
`--discovery.refresh-interval` from `allocator.discoveryRefreshInterval`
unless it is empty (a Go duration from `1s` to `24h`, the allocator's
bounds, or rendering MUST fail), each taken as written when it is not
`null`, so that a `0` written as a number, the one number a duration
takes, is the text `0` and not taken for empty, and a duration longer than
any Go duration holds fails rendering rather than the allocator's start,
`--web.show-gone` from `allocator.showGone` unless it is empty (a Go duration
from zero to `24h`, the allocator's bound, or rendering MUST fail), and
`--members.max` from `allocator.maxMembers`, 1000 by default, a
whole number from 1 to 2147483647, and `--allocation.balance-factor` from
`allocator.balanceFactor` unless it is empty or `null`, the default, which
render no flag: a number from 1 to 10 with at most three decimals, as a
number or as a string, the allocator's bounds, or rendering MUST fail, in
the template whether or not the values schema is checked, whose bounds
MUST be the same, and after it `--members.same-version` when
`allocator.sameVersion` is true, no flag when it is false, the default. `allocator.heartbeatInterval` MUST be a
Go duration from 1s to 2m, the allocator's bounds, or rendering MUST fail;
the exporter pods MUST NOT be given a heartbeat setting of their own, since
they take the allocator's from its heartbeat answers. Its `minReadySeconds` MUST be
`max(allocator.settle, 2m)` plus `allocator.heartbeatInterval`, each rounded
up to whole seconds, an empty settle counting as the allocator's 15s and an
empty interval as its 10s, whatever `allocator.replicas` is: `/ready`
answers once the allocator has read its inputs, but its first member list
takes effect no sooner than `max(settle, interval)` after it starts nor than
the interval the exporter pods say after the first heartbeat, which during a
rollout that shortens the interval is the old pods' one, up to 2m, which the
chart cannot know, and the exporter pods hear of it at their next heartbeat,
a heartbeat interval on, so a rollout counting a new pod available sooner
could replace every old allocator before a new one hands out a target. Its
pods MUST be scheduled by `allocator.nodeSelector`, `allocator.tolerations`,
`allocator.affinity`, `allocator.priorityClassName` and
`allocator.topologySpreadConstraints`, never the exporter's values of those
names, and carry `allocator.podLabels` and `allocator.podAnnotations` over
`defaultLabels` and `defaultAnnotations`; a pod label the chart sets MUST
fail rendering and `checksum/config` MUST stay the chart's. A topology spread
constraint without a `labelSelector` MUST be given the allocator's selector
labels; the default MUST be one constraint of `maxSkew: 1` over
`kubernetes.io/hostname` with `whenUnsatisfiable: ScheduleAnyway`, and `[]`
MUST render none. Its pods and objects MUST carry
`app.kubernetes.io/name: <name>-allocator`, so no selector of the exporter's —
its Service, its monitors, its disruption budget and NetworkPolicy — selects
them. The chart MUST render a headless Service `<fullname>-allocator` with
the port `http`, 9116, over the allocator's pods, so the exporter pods reach
every allocator at its name; a `PodDisruptionBudget` of `maxUnavailable: 1`
while `allocator.pdb.enabled`, the default, which lets a node drain evict an
allocator, one at a time; and a NetworkPolicy while
`allocator.networkPolicy.enabled`, the default, admitting ingress to the
allocator's `http` port only from the release's exporter pods, from the
allocator's own pods, by their selector labels, while it has a discovery
source, since they check each other and fetch the leader's discovered
targets, and from the peers of `allocator.networkPolicy.prometheus`, which
defaults to pods labelled
`app.kubernetes.io/name: prometheus` in any namespace, as the Prometheus
Operator labels Prometheus.

The allocator MUST always require a bearer token, since the NetworkPolicy's
default peer admits any Prometheus-labelled pod of the cluster, which without
one could heartbeat as a member, be handed targets and be probed with the
exporter's credential. The token MUST come from the Secret
`allocator.tokenSecret.name` names, under `allocator.tokenSecret.key`
(`token` by default), and when the name is empty, the default, from a Secret
`<fullname>-allocator-token` the chart renders with a random token under that
key, which MUST be read back from the release's existing Secret of that name
with `lookup`, so an upgrade keeps it; where `lookup` reads nothing, as with
`helm template`, a new one MUST be generated. With a name the chart MUST
render no Secret. The token's Secret MUST be mounted into the allocator's
and the exporter pods, the allocator run with `--web.token-file`, the exporter
pods with `--allocator.token-file`, and every ScrapeConfig and the
allocator's ServiceMonitor MUST present it as `Bearer` credentials. The
allocator MUST NOT be required to compare a member's advertised address with
the source of its heartbeat: a sidecar or proxy between them would make them
differ for every pod.

The configuration the allocator serves MUST be `config.data`, or the
ConfigMap supplied with `config.enabled: false`, mounted into the allocator at
the configuration directory; `allocator.staticTargets.data` and
`allocator.probeJobs`, the latter rendered under `probe_jobs` as given, MUST be
ConfigMaps of their own, mounted into the allocator only, outside the
configuration directory. The allocator's pods MUST roll when any of the three
changes. A probe job MUST hold only the keys the allocator's probe targets
file takes, `name`, `collector`, `targets`, `params`, `labels`,
`shard_key`, `discovery` and `target_template`, since the allocator decodes
it strictly, and MUST list at least one target or one discovery source; the
values schema MUST declare exactly those keys, and of each discovery source
exactly the allocator's (`name`, `labels`, `max_targets` and one of
`file_sd`, `http_sd`, `kubernetes` and `dns_sd`, each with its own keys). A
probe job with any of `observers`, `match`, `when` and `from_annotations` is
a discovery rule (SPECIFICATION-EXPORTER.md § 42.14f), which MUST have
`observers`: it MUST take the rule's keys too (`observers`, `match`, `when`,
`from_annotations`, `labels_from_endpoint`, `exclusive`, `max_targets` and
`weight_template`), MUST have a `collector` unless it has
`from_annotations`, and MUST NOT have `targets`, `discovery` or
`weight_label`. `allocator.observers`, empty by default, MUST be rendered
under `observers` in the probe targets file, before `probe_jobs`, and
refused while `allocator.probeJobs` is empty.

`allocator.extraVolumes` and `allocator.extraVolumeMounts`, empty by default,
MUST be passed through unchanged into the allocator's pods, appended after the
volumes and mounts the chart gives them, and never into the exporter's; the
exporter's `extraVolumes` and `extraVolumeMounts` MUST NOT reach the
allocator's pods. They are what mounts a `file_sd` source's files, and an
`http_sd` source's token and TLS files, into the allocator. The values schema
MUST take them in the shapes of `extraVolumes` and `extraVolumeMounts`, with
the same pattern refusing a mount path inside the configuration directory. An
`allocator.extraVolumeMounts` entry MUST fail rendering, naming the value and
the directory, at or inside a directory the allocator's pod mounts, every one
a read-only volume: the configuration directory always, the static target
directory while `allocator.staticTargets.data` is not empty, the probe
targets directory while `allocator.probeJobs` is not empty, the token's
directory, and
`/var/run/secrets/kubernetes.io/serviceaccount` while the service account
token is mounted, with a `kubernetes` source or `serviceAccount.automount`;
and so MUST two entries of one `mountPath`. The paths MUST be compared
cleaned, as for the exporter's (§ 33.10a).

While a probe job or a `discovered_targets` entry of
`allocator.staticTargets.data` has a `kubernetes` discovery source, the chart
MUST render a ServiceAccount `<fullname>-allocator` with
`automountServiceAccountToken: true`, and the allocator's pods MUST run as it
with `automountServiceAccountToken: true`; with `allocator.rbac.create`, true
by default, it MUST render, allowing only `list` on
`endpointslices` of the API group `discovery.k8s.io` to that ServiceAccount,
a Role and a RoleBinding `<fullname>-allocator` in each namespace a source
lists, in the release's namespace for a source that lists none, and a
ClusterRole and a ClusterRoleBinding `<namespace>-<fullname>-allocator` for a
source with `all_namespaces`. A `kubernetes` observer of
`allocator.staticTargets.data`'s `observers` (SPECIFICATION-EXPORTER.md § 42.14f) MUST count as such a
source, and the Role or ClusterRole MUST allow `list` on the resources of
its role alone: `pods` or `services` of the core API group, as a Role in the
namespaces it lists, `endpointslices` as a source, and `nodes` in a
ClusterRole, whatever namespaces it lists. Each Role and ClusterRole MUST
list only the resources its observers and sources use. Without such a source
none of them MUST be rendered, and the allocator's pods MUST run as the
exporter's ServiceAccount with `serviceAccount.automount`.

Outside allocator mode, while `staticTargets.data` has a `kubernetes`
discovery source or observer, which the exporter asks itself, the
exporter's pods MUST set `automountServiceAccountToken: true`, as MUST the
ServiceAccount the chart creates; with `staticTargets.rbac.create`, true by
default, the chart MUST render, for the exporter's ServiceAccount, the Roles,
RoleBindings, ClusterRole and ClusterRoleBinding the allocator's sources
take above, named `<fullname>-discovery` and
`<namespace>-<fullname>-discovery`, beside those of `kubernetesAccess`; with
it false none of them MUST be rendered.

`allocator.serviceAccount.name`, empty by default, when set MUST run the
allocator's pods as the existing account it names, with or without a
`kubernetes` source, and the chart MUST NOT render `<fullname>-allocator`.
With a `kubernetes` source the pods MUST set
`automountServiceAccountToken: true`, and with `allocator.rbac.create` the
Roles and ClusterRole above MUST be bound to the named account; with
`allocator.rbac.create` false none of them MUST be rendered. Without a
`kubernetes` source the pods MUST set `automountServiceAccountToken` from
`serviceAccount.automount`.

`allocator.staticTargets.expandEnv`, off by default, MUST render
`--static-targets.expand-env` on the exporter pods in allocator mode, which
read the static target file of the allocator's bundle as their own, and
never on the allocator, which serves the document as written.
`staticTargets.expandEnv` beside `allocator.enabled` MUST fail rendering,
naming `allocator.staticTargets.expandEnv`.

`allocator.serviceMonitor.enabled`, off by default, MUST render a
`ServiceMonitor` `<fullname>-allocator` of the allocator's `/metrics` on its
`http` port, selecting the allocator's Service by its selector labels and so
no Service of the exporter's, with `interval`, `scrapeTimeout` and `labels`
from `allocator.serviceMonitor` when set, a timeout longer than the interval
failing rendering, and presenting the allocator's token as `Bearer`
credentials. Being asked for, it MUST NOT wait on the
CRD's presence, and counts as another monitor for the self monitor (§ 33.5).

In allocator mode the exporter pods MUST NOT be given `--config.file`,
`--static-targets.file` or `--config.watch-interval`, and MUST NOT mount the
configuration or a static target ConfigMap; they MUST be given
`--allocator.url` naming the allocator's Service in the release's namespace on
port 9116, `--allocator.cache-dir=/var/cache/prometheus-universal-exporter`,
`--allocator.member` set to the pod's name and `--allocator.advertise` to the
pod's IP and the container port, both from the downward API through the
environment variables `POD_NAME` and `POD_IP`, and `--allocator.token-file`
naming the key of the token's Secret, `allocator.tokenSecret.name`'s or the
generated one, mounted read-only with mode 0400. An `env` entry of either name MUST fail
rendering. The credential Secrets (`targetAuth`, `webAuth`, `sshAuth`,
`sqlAuth`) and `extraVolumes` MUST stay mounted as without the allocator. The
cache directory MUST be an `emptyDir`: it survives a container restart but not
the pod's replacement, and a new pod waits for the allocator. The exporter
MUST stay a `Deployment` behind its Service, scaled by the
HorizontalPodAutoscaler or ScaledObject of `autoscaling`, and the chart MUST NOT
render a second Service over its pods. The exporter pods' checksum annotation
MUST leave the configuration out in allocator mode, since a change reaches
them from the allocator without a restart. With `networkPolicy.egress` rules,
the exporter's NetworkPolicy MUST also admit egress to the allocator's pods on
port 9116.

A `replicaCount`, or with autoscaling `autoscaling.maxReplicas`, above
`allocator.maxMembers` MUST fail rendering, since the allocator refuses the
pods beyond it.

Each `allocator.probeJobs` entry, while `allocator.scrapeConfig.enabled`, the
default, MUST render a Prometheus Operator `ScrapeConfig`
(`monitoring.coreos.com/v1alpha1`) named `<fullname>-<name>` whose one
`httpSDConfigs` entry reads `http://<fullname>-allocator.<namespace>.svc:9116/v1/sd/<name>`
every `allocator.scrapeConfig.refreshInterval`, 30s by default, presenting the
token as `Bearer` credentials when one is set, with `scrapeInterval` and
`scrapeTimeout` from `allocator.scrapeConfig` when set and its `labels`, and
the `webAuth` Secret's Basic Auth while `webAuth.enabled`. It MUST NOT set
relabelings, a metrics path or parameters: the allocator's answer sets
`__address__`, `__metrics_path__`, the `__param_` labels and `instance`. A
probe job's `name` MUST be a DNS-1123 label, unique among the entries, and
its `collector` MUST be given and, when the chart holds the configuration,
one it defines, as a monitor's must (§ 33.5).

With static targets at the allocator, the static targets monitor
(`staticTargets.monitor`) MUST be rendered without `staticTargets.enabled` and
read every exporter pod's share; `staticTargets.monitor.targets` MUST then fail
rendering, since a pod holds only its share.

These MUST fail rendering with a sentence saying what to change, and be
refused by the values schema where it can express them:
`allocator.enabled` beside `staticTargets.enabled`, since the allocator owns
the static targets; `allocator.enabled` beside an enabled `monitors` entry,
since probe targets then come from `allocator.probeJobs` through the
ScrapeConfigs; a probe job without a target or with a key the allocator does
not take; `staticTargets.expandEnv` beside `allocator.enabled`; and an
`extraArgs` entry naming an `--allocator.*` flag the chart renders.
