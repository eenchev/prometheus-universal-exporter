# Prometheus Universal Exporter — Helm Chart Specification

This is the specification for the Helm chart: what it MUST render, expose,
validate and document. The exporter it deploys has its own specification in
[SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md), which is also where
repository-wide requirements live — purpose, implementation order, acceptance
criteria, CI gates and documentation requirements.

Section numbers are the ones this specification has always used, and they did not
change when it was split. This document therefore starts at § 29 and skips every
number belonging to the exporter, so a reference to § 33.13 or § 42.8 still points
at the same requirement it always did. A section that carried requirements for
both is present in both documents under the same number, each holding only its
own half and linking the other.

The specification is in parts, a file each, in the order of its sections:

- § 29–33.9: Prometheus Operator manifests and the Helm chart: this page
- [§ 33.10–33.10c: Helm values, extra volumes, the values schema and the target allocator](SPECIFICATION-CHART-VALUES.md)
- [§ 33.11–34: Validation, examples, documentation, publication and tests](SPECIFICATION-CHART-TESTS.md)
- [§ 42: Self-health endpoint, OTLP and deployment controls](SPECIFICATION-CHART-CONTROLS.md)

---

# 29. Prometheus Operator manifests

Provide complete examples for:

- Service deployment
- Exporter Service
- ServiceMonitor
- PodMonitor

Example ServiceMonitor pattern:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: prometheus-universal-exporter-target
spec:
  selector:
    matchLabels:
      app: target
  endpoints:
    - port: http
      path: /probe
      params:
        collector:
          - legacy_text
      relabelings:
        - sourceLabels: [__address__]
          targetLabel: __param_target
        - sourceLabels: [__param_target]
          targetLabel: instance
        - targetLabel: __address__
          replacement: prometheus-universal-exporter.monitoring.svc:8080
```

The example must be tested against Prometheus Operator semantics.

---

# 33. Helm chart

The repository MUST include a production-ready Helm chart for deploying the exporter to Kubernetes.

The Helm chart MUST be maintained in the same repository as the application source code and MUST be usable without manually creating Kubernetes manifests for the core deployment.

Recommended repository location:

```text
charts/prometheus-universal-exporter/
```

The chart SHOULD follow Helm conventions and include at minimum:

```text
charts/prometheus-universal-exporter/
├── Chart.yaml
├── values.yaml
├── README.md
├── templates/
│   ├── _helpers.tpl
│   ├── deployment.yaml
│   ├── service.yaml
│   ├── configmap.yaml
│   ├── serviceaccount.yaml
│   ├── servicemonitor.yaml
│   ├── podmonitor.yaml
│   └── NOTES.txt
```

Not every listed template must be rendered by default, but the chart structure MUST cleanly support the corresponding features.

### 33.1 Deployment

The chart MUST deploy the exporter as a Kubernetes `Deployment`, with the
target allocator too (§ 33.10c).

The chart MUST expose the exporter's process settings as values rather than
hardcoding them in the Pod template. At minimum `server.listenAddress` MUST set
`--web.listen-address` and `server.pythonPath` MUST set `--python.path`. The
container port MUST be derived from the port in `server.listenAddress`, and a
value without a valid TCP port MUST fail rendering with a clear message; its
examples of a valid value MUST NOT include a loopback address. A loopback host
— `127.x.x.x`, `localhost` or `[::1]` — MUST fail rendering too: the exporter
would start, and neither the kubelet's probes nor the Service would reach it.
The
container port MUST keep the name `http` so Service, Ingress, ServiceMonitor,
and PodMonitor references remain valid when the port changes.
`server.pythonPath` MUST default to the interpreter path in the published
container image. Where the chart README names that image's Python base, it
MUST name the release the Dockerfile pins as `PYTHON_VERSION`, and a test MUST
fail when the two differ, so a Dockerfile update cannot leave the README
describing another interpreter.

Arguments rendered into the Pod template MUST be quoted so the argument value
reaches the process exactly as configured, without literal quote characters.

Configurable values SHOULD include at least:

```yaml
image:
  repository: ...
  tag: ...
  pullPolicy: IfNotPresent

replicaCount: 1

resources:
  requests: {}
  limits: {}

service:
  enabled: true
  type: ClusterIP
  port: 8080

podSecurityContext: {}
securityContext: {}
podLabels: {}
podAnnotations: {}
priorityClassName: ""
nodeSelector: {}
tolerations: []
affinity: {}
topologySpreadConstraints: []
```

The deployment MUST run as a non-root user: `podSecurityContext` MUST set
`runAsNonRoot`, and `runAsUser`, `runAsGroup` and `fsGroup` to the image's
numeric user, 65532, since Kubernetes can verify `runAsNonRoot` only for a
numeric user.

The chart MUST configure liveness/readiness probes using the exporter health endpoints: liveness on `/health` and readiness on `/ready`, which reports a shutdown and, when `otlp.unready_after_failures` asks for it, failing OTLP exports, but not a rejected reload (SPECIFICATION-EXPORTER.md § 23).
`healthProbes.mode` MUST say how: `http`, the default, MUST render `httpGet`
probes on the `http` port; `exec` MUST render `exec` probes running
`/bin/prometheus-universal-exporter` with `--healthcheck=health` for
liveness and `--healthcheck=ready` for readiness (SPECIFICATION-EXPORTER.md
§ 30) and the same `--web.listen-address` as the container's arguments, and
no `httpGet`. The allocator's container MUST follow the same mode: `httpGet`
on `/health` and `/ready` of its `http` port, or `exec` probes running
`/bin/pue-allocator` with the same `--healthcheck` values and its own
`--web.listen-address`. Any other mode MUST fail rendering, refused by the values
schema and, with it skipped, by the templates.
Their timings MUST come from the `livenessProbe` and `readinessProbe` values,
defaulting to `periodSeconds: 10`, `timeoutSeconds: 3` and a `failureThreshold`
of 5 for liveness and 3 for readiness, so a pod busy with a burst of probes is
not restarted as dead. The allocator's probes' timings MUST come from
`allocator.livenessProbe` and `allocator.readinessProbe`, with the same
defaults. The check itself is the chart's: a value of any of the four setting
`httpGet`, `exec`, `tcpSocket` or `grpc` MUST fail rendering.

With `goMemLimit.enabled`, the default, the chart MUST render, for the
exporter and the target allocator alike, `--runtime.memory-limit-ratio` with
`goMemLimit.ratio`, `0.8` by default,
from 0.1 to 1, or fail rendering, refused by the values schema and, with it
skipped, by the templates. A ratio above 0 and below 0.1 MUST fail with a
message saying the floor and why: the Go memory limit would leave the heap
almost nothing and the Go runtime would spend its time collecting garbage,
and the exporter refuses such a flag (SPECIFICATION-EXPORTER.md § 30). A
number MUST be written out, without an exponent, however small, so the
templates' message refusing `1e-5`, which is seen with the values schema
skipped, says `0.00001`, never `1e-05`. Its digits MUST be
those Helm's `toJson` gives it, so every number a template printed without
an exponent before renders as it did. A string MUST be checked as written,
and the values schema's pattern for it takes no exponent.

`goGC.percent` is the Go garbage collector's target. Empty, the default, or
null, the chart MUST render nothing for it, so Go's default, 100, stays, and
a release that does not set it MUST render as it did without the value. Set,
it MUST be rendered as the `GOGC` environment variable of the exporter
container, its value a string, before the entries of `env` and with
`envFrom` unchanged; the exporter takes no flag for it, since the Go runtime
reads the variable itself. It MUST be a whole number from 1 to 10000, given
as a number or as a string, or the string `off`; anything else MUST be
refused by the values schema and, with the schema skipped, MUST fail
rendering with a message saying what it may be. A boolean is among what is
refused: YAML reads an unquoted `off` as `false`, which could as well mean
"leave it alone", so `off` MUST be written in quotes in a values file, and
`values.yaml` and the chart README MUST say so.

The variable MUST have one source: a `GOGC` entry in `env` beside a
`goGC.percent` MUST fail rendering with a message naming both, since
Kubernetes accepts a name twice and keeps the last. A `GOGC` entry in `env`
with no `goGC.percent` MUST be rendered as given.

`goGC.percent: off` collects nothing until the Go memory limit is near, so
it MUST fail rendering, with a message naming `goGC.percent` and the value
that leaves the limit out, unless a Go memory limit is in force. One is in
force when `goMemLimit.enabled` renders the ratio and
`resources.limits.memory` is set, which is the limit the exporter takes its
share of; and, since `GOMEMLIMIT` in the environment wins over the ratio in
the exporter (SPECIFICATION-EXPORTER.md § 30), when `env` holds a
`GOMEMLIMIT` entry, the operator's own limit, unless its value is `off`,
which sets no limit and wins over the ratio all the same; an entry with an
empty value is no entry to the exporter, and none here. A number MUST
render with or without a memory limit. Changing `goGC.percent` changes the
pod template and so rolls the pods (§ 33.3); it MUST NOT need an annotation
of its own.

The chart MUST offer an optional PodDisruptionBudget, `podDisruptionBudget`,
disabled by default, selecting the Deployment's pods with `minAvailable` or
`maxUnavailable`, `maxUnavailable: 1` when neither is set; setting both MUST
fail rendering. A value MUST be rendered as set, `maxUnavailable: 0`
included, which Kubernetes accepts though it allows no voluntary eviction;
the notes MUST warn about `0` and `0%`. They MUST warn as well about a
`minAvailable` that leaves no pod to evict: a count of `replicaCount` or more,
or a percentage that, rounded up as Kubernetes rounds it, is `replicaCount` or
more, while `replicaCount` is above zero; and `100%` or more whatever the
replicas. With autoscaling `autoscaling.maxReplicas` takes the place of
`replicaCount`: what blocks at the most replicas blocks at every count, and
the count of the moment is not the chart's to know.

`service.sessionAffinity`, empty by default, MUST be rendered on the Service
when set, `None` or `ClientIP`, and the chart MUST document that each replica
keeps its own response cache, so a probe's cache hits fall as replicas are
added unless one Prometheus's probes reach one pod.

The chart MUST offer an optional `autoscaling/v2` HorizontalPodAutoscaler,
`autoscaling`, disabled by default, scaling the Deployment on CPU utilization
(80% by default), memory utilization, the exporter's own load, its static
targets per pod, further metrics or none of these but not all absent, with
`behavior` passed through; with it the Deployment MUST NOT render `replicas`.
`autoscaling.enabled` without `allocator.enabled` MUST fail rendering with
either `autoscaling.type`, naming both values: only the allocator splits the
targets over the pods, and without it each added pod scrapes every static
target again. `maxReplicas` below `minReplicas` or null, or nothing to scale on, MUST fail
rendering; `minReplicas` null is 1. `autoscaling.targetBusy`, null by default, MUST render a `Pods`
metric named `autoscaling.busyMetric` (`http_exporter_busy` by default) with
an `AverageValue` target of it, quoted: a number above 0, rendered as JSON
writes it, or a decimal quantity with an optional `m`; zero, a negative
number or any other text MUST fail rendering. `autoscaling.targetStaticTargetsPerPod`,
null by default, a whole number from 1 to 2147483647, MUST render a `Pods`
metric named `autoscaling.staticTargetsMetric` (`http_exporter_static_targets`
by default) the same way. Either target with its metric
name empty MUST fail rendering with `autoscaling.type: hpa`.

`autoscaling.type` MUST be `hpa`, the default, which renders that
HorizontalPodAutoscaler, or `keda`, which MUST render a KEDA
`keda.sh/v1alpha1` ScaledObject for the Deployment and no
HorizontalPodAutoscaler; any other value MUST fail rendering. The ScaledObject
MUST take the same replica bounds, utilization targets (as `cpu` and `memory`
triggers), `targetBusy` and `targetStaticTargetsPerPod`, with `behavior` in
its `advanced.horizontalPodAutoscalerConfig`. The last two MUST be
`prometheus` triggers querying `autoscaling.keda.prometheusAddress`, required
with either: the first the summed rate of the two load counters over
`autoscaling.keda.rateWindow` (`2m` by default) of the Deployment's own pods
alone, not those of a release whose name goes on after its own, the second the
`max` of the allocator's `pue_allocator_targets{kind="static"}`. Both MUST
render `ignoreNullValues: "false"` unless `autoscaling.keda.prometheusMetadata`
sets it, so that a Prometheus with no answer does not scale the exporter down.
`prometheusMetadata` MUST be added to both, and MUST fail rendering when it
sets `serverAddress`, `query` or `threshold`; `prometheusAuthenticationRef`
MUST be rendered on both. `autoscaling.keda.fallback` and `triggers`
MUST be passed through. `autoscaling.metrics` with `keda`, and
`autoscaling.keda.triggers` with `hpa`, MUST fail rendering. The notes MUST
warn when `targetBusy` or `targetStaticTargetsPerPod` is set and the chart
renders no monitor for the metrics it is read from.

The chart README MUST say that a metrics
adapter serves the two metrics, and link the self-metrics documentation's
prometheus-adapter rules. Every example query of an
allocator metric there, and every prometheus-adapter rule over one, MUST take
the `max` of the series, which only the allocator's leader reports, so a
change of leader, which moves them to another pod, still gives KEDA one
series.

Without the allocator every replica scrapes every static target, so the chart MUST document running
static targets with one replica: each added replica
contacts every target again, and exports every target with `export_via_otlp`
again, as duplicate series. Its notes MUST warn when `staticTargets.enabled`
is rendered with `replicaCount` above 1, naming the targets exported over
OTLP.

### 33.2 Exporter configuration

Collector configuration MUST be supplied through a Helm-managed ConfigMap by default.

Example:

```yaml
config:
  enabled: true
  data:
    config.yaml: |
      collectors:
        - name: example
          request:
            type: http
          ...
```

The chart MUST mount the configuration into the exporter container using a stable path such as:

```text
/etc/prometheus-universal-exporter/config.yaml
```

The container arguments MUST reference that path.

Every key of `config.data` MUST be rendered into the ConfigMap and the whole
ConfigMap mounted as that directory, so collector files (§ 5.0 of the exporter
specification) can be supplied as further keys and listed under
`collector_files` relative to `config.yaml`. A key of `config.data` that
Kubernetes refuses as a ConfigMap key — anything but letters, digits, `-`,
`_` and `.`, longer than 253 characters, or `.` or `..` — MUST fail
rendering, whether or not `config.enabled` is on, naming the key and what a
key may hold and saying that the directory is flat, so a file goes in under a
name without `/` or in a directory mounted through `extraVolumes`; the
values schema MUST refuse the same keys. A change to any key MUST roll or
reload the exporter as a change to `config.yaml` does (§ 33.3). Every file
the chart renders into a ConfigMap — each key of `config.data` and the
static target document — MUST reach the pod byte for byte as it was given,
under a key rendered as a string: the key MUST be quoted, so a name YAML
reads as a number or a boolean stays a key, and the content MUST NOT depend
on the indentation of its first line, so a file starting with an indented
line, which a block scalar without an indentation indicator ends at the
first line indented less, MUST render. A file SHOULD stay readable text in
the rendered ConfigMap; one that YAML text cannot hold unchanged — with
control characters, carriage returns or other line breaks YAML rewrites, a
byte order mark, bytes that are not UTF-8, or anything but one line break or
none after its last visible character — MUST be rendered under `binaryData`
instead, which the pod mounts as the same file. The checksum annotation
(§ 33.3) MUST change with any such file, however it is rendered. The chart
documentation MUST show collector files supplied this way, and a test MUST
load that example as the exporter would.

The static target document (`staticTargets`) MUST NOT be a file of the
configuration directory, where a `collector_files` pattern such as `*.yaml`
would match it and the exporter would refuse to start reading it as a
collector file. The chart MUST render it into a ConfigMap of its own,
`<fullname>-static-targets`, whether or not `config.enabled` is on, mount
that read-only at `/etc/prometheus-universal-exporter-static-targets` and
pass `--static-targets.file` with the file there. No other file the chart
mounts is in the configuration directory either: the credentials and
`known_hosts` are in their own `mountPath`s, which may not be inside it
(§ 33.10a).

The chart MUST NOT depend on the collectors' request types: an `http`,
`localfile`, `graphite` or `grpc` collector is configured in `config.data`
alone, and a monitor's `params` reach any of them as `/probe` parameters. The
chart documentation MUST say how a `graphite` collector is monitored: a
monitor selecting the Graphite Service, whose address becomes the target; and
how a `grpc` collector is: a monitor selecting the gRPC server's Service,
whose `host:port` address becomes the target, with descriptor files, when the
collector reads any, mounted through `extraVolumes` and `extraVolumeMounts`.

### 33.3 Configuration reload / rollout

The chart MUST ensure that changes to the ConfigMap eventually cause the exporter to use the new configuration.

Preferred behavior:

- If the exporter supports live configuration reload, mount the ConfigMap and configure the exporter to reload it.
- Otherwise, use a checksum annotation on the Deployment pod template so a ConfigMap change triggers a rollout.

The checksum MUST leave `web.ui` of `config.yaml` out for pods that watch the
file (`server.configWatchInterval`, or the allocator's own watch), so that
switching the web pages restarts no pod. Any other change, and any
change at all for pods that do not watch it, MUST change the checksum, except
one of a comment or of the layout of `config.yaml` alone for pods that watch
it.

The chart MUST have no value for a setting of `web.ui`, and the install notes
MUST warn while `web.ui.debug` of `config.yaml` is `dangerous` that the
playground runs Python, reads the pod's files and makes its own requests, and
that it is never for a shared deployment.

The implementation MUST document which behavior is used.

### 33.4 Service

The chart MUST expose a `service.enabled` value that defaults to `true`. When
enabled, the chart MUST create a Kubernetes `Service` exposing the exporter
HTTP port. When disabled, the Service resource MUST NOT be rendered.
`service.type` MUST be `ClusterIP`, `NodePort` or `LoadBalancer`, and the values
schema MUST refuse `ExternalName`, a DNS alias with no endpoints through which
nothing would reach the exporter.

`/probe` sends requests on its caller's behalf to any target `allowed_targets`
and `denied_targets` let through, so an exporter reachable from outside the
cluster without authentication is an open proxy to its targets. Rendering
MUST fail when `ingress.enabled` is true, or the Service is enabled with
`service.type` `NodePort` or `LoadBalancer`, while `webAuth.enabled` is false
and `exposure.allowWithoutWebAuth`, false by default, is false. The message
MUST name the setting that exposes the exporter (`ingress.enabled`, or
`service.type=NodePort` or `service.type=LoadBalancer`), say that it would be
an open proxy to its targets, and name both ways out: enabling `webAuth`, and
setting `exposure.allowWithoutWebAuth` when callers are authenticated
elsewhere. `webAuth` is the only authentication the chart MUST treat as seen:
a `web.basic_auth` in `config.data` or in an external ConfigMap, and
authentication at an ingress controller, need the opt-out, and the chart
documentation MUST say so. A `ClusterIP` Service MUST render without either.

`webAuth` only mounts the Secret; the exporter authenticates with it only
when the configuration's `web.basic_auth` reads its files. So with
`webAuth.enabled`, the exporter exposed as above and
`exposure.allowWithoutWebAuth` false, when the chart renders the
configuration (`config.enabled`), rendering MUST fail unless
`config.data."config.yaml"` holds `web.basic_auth` with `enabled: true` and a
`password_file` that is `<webAuth.mountPath>/password`, both paths compared
once cleaned (a trailing or doubled slash names the same file). The message
MUST name the setting that exposes the exporter and that expected path, and
the opt-out. The configuration MUST be read as YAML (`fromYaml`), not matched
as text; a `config.yaml` that is not YAML MUST be left to the exporter, which
refuses it. Only `config.yaml` MUST be looked at, since `web` is read from the
main file alone and not from collector files among `config.data`'s other
keys. With `config.enabled` false the chart cannot see the configuration and
MUST NOT check it; the chart documentation MUST say that the operator then
answers for `web.basic_auth` reading the files.

The Service MUST be usable as the target of Prometheus Operator
`ServiceMonitor` resources. The documentation MUST warn that the chart's
generated ServiceMonitor and PodMonitor routing requires this Service.

### 33.5 ServiceMonitor support

The chart MUST provide optional `ServiceMonitor` resources, selected through
entries in the shared `monitors` values array.

Example values:

```yaml
monitors:
  - name: application-services
    enabled: true
    type: service
    interval: 30s
    scrapeTimeout: 10s
    labels: {}
    annotations: {}
    targetSelector: {}
    namespaceSelector: {}
    port: http
    collector: example
    params: {}
    relabelings: []
    metricRelabelings: []
```

The chart MUST render the endpoint's `params.collector` from the entry's
`collector`, and allow user-provided `relabelings` and `metricRelabelings`, to
route discovered targets through `/probe` and filter or rewrite scraped
samples. An entry's `params` MUST NOT set `collector` or `target`, which the
chart renders itself — the collector from `collector`, checked against
`config.data` (§ 42.7), and the target from each discovered target's address
through the relabeling below: either would render a second key of that name
and bypass the collector check, so rendering MUST fail with a message pointing
to the entry's `collector` (and `targetSelector` for `target`).

Because collector selection is target-specific, the chart MUST support a documented configuration pattern where a ServiceMonitor endpoint passes:

```yaml
params:
  collector:
    - example
```

and rewrites the target using:

```yaml
relabelings:
  - sourceLabels: [__address__]
    targetLabel: __param_target
  - sourceLabels: [__param_target]
    targetLabel: instance
  - targetLabel: __address__
    replacement: <fullname>.<namespace>.svc:<service.port>
```

Each monitor entry MUST have a unique name and select one collector. Multiple
entries MUST be supported for different target selectors, collectors, or
scrape settings. An entry renders a monitor named `<fullname>-<name>`, so the
name MUST be a DNS-1123 label — lower-case letters, digits and `-`, starting
and ending with a letter or digit, at most 63 characters — which the values
schema MUST enforce; two entries of one name, or an entry
named `self` or `static-targets`, the suffixes of the chart's own monitors,
MUST fail rendering, since the second object would replace the first.

An entry's `port` MUST be rendered as its endpoint's `port`, quoted, and
`http` when the entry has none: the name of the port whose address becomes
the probe's target, a port of the selected Services for `type: service` and a
container port of the selected pods for `type: pod`, so targets that name
their port otherwise, a gRPC server's `grpc` port among them, can be probed.
A `port` is a port's name and never its number, as the Prometheus Operator's
`port` field is, which looks the value up among the ports' names: a number
rendered as a name matches no port and leaves the monitor without targets.
So a `port` MUST be lower-case letters, digits and `-` with at least one
letter and no `-` first or last, of at most 63 characters for `type: service`
and of at most 15 with no `--` for `type: pod`. The lengths and the
characters are Kubernetes' rules for the name of a Service port and of a
container port, and the letter is its rule for a container port only: for
`type: service` the letter is the chart's own rule, made so that a number
written as a name (`"9115"`) is not rendered as a port name that matches
nothing. Kubernetes itself allows a Service port to be named in digits alone
(`name: "8080"`); the chart does not take such a name, since it cannot be told
from a number given by mistake, so a Service whose port is named in digits
alone cannot be monitored through this value until its port has a name with a
letter. The chart documentation and the description of `port` in the values
schema MUST say that the letter is the chart's rule for a Service port and
not Kubernetes', and what follows for such a Service. The values schema MUST
enforce the grammar, and the templates MUST enforce it themselves when the
schema is skipped, failing with a message that names the monitor and, for a
number — written as one or as a string of digits — says to name the port on
the Services or the pods and give that name. The chart MUST NOT render a port
number: a PodMonitor's
`portNumber` is unknown to the CRDs of Prometheus Operator releases before
0.79, and `targetPort` is deprecated on a PodMonitor and on a ServiceMonitor
is a container port of the pods behind the Service, not the Service's own.
The chart documentation MUST say where a port is given its name, on a Service
and on a pod.

An entry's `namespaceSelector` MUST be rendered as the monitor's
`spec.namespaceSelector`, as the Prometheus Operator defines it — `any`, a
boolean, or `matchNames`, a list of namespace names — so targets outside the
monitor's own namespace can be found; without one, none MUST be rendered. The
values schema MUST refuse a `namespaceSelector` with any other key. The
chart documentation MUST name the port in its description of monitoring a
`grpc` collector.

Without `targetSelector` the monitor MUST select targets labelled
`app.kubernetes.io/name: target`; with it, the selector as given. Either way
the rendered monitor MUST parse with `spec.selector` a mapping holding its
keys: a template that trims the newline after `selector:` renders
`selector:matchLabels:`, one key of that name, which `helm template` and
`helm lint` accept and the Prometheus Operator reads as a monitor selecting
everything.

### 33.6 PodMonitor support

When a `monitors` entry has `type: pod`, the chart MUST provide the equivalent
optional `PodMonitor` resource using that entry's settings.

It MUST implement the equivalent target relabeling and collector parameter behavior described for `ServiceMonitor`.

### 33.6a Probe support

The chart MUST provide optional Prometheus Operator `Probe` resources
(`monitoring.coreos.com/v1`), one for each entry of the `probes` values array,
so that uptime checks of the "Uptime probes" collector
([REQUESTS.md](REQUESTS-RETRIES.md#uptime-probes)) are declared as blackbox_exporter's
are. `probes` MUST default to an empty list, which renders no `Probe`, so a
cluster without the Probe CRD MUST NOT need it unless an entry is given; the
chart MUST NOT guard the `Probe` with a check of the cluster's API versions,
as it does not guard the probe monitors.

An entry renders a `Probe` named `<fullname>-<name>`, in the namespace of the
chart's other objects, with the chart's metadata labels and annotations and
the entry's `labels` and `annotations` over them. Its `spec.prober` MUST be
the exporter's Service, `url` `<fullname>.<namespace>.svc:<service.port>`,
`scheme` `http` and `path` `/probe`; its `spec.params` MUST hold `collector`
with the entry's `collector` as its one value, then each of the entry's
`params`, a list of strings, by name. The chart MUST NOT render `spec.module`,
which the Prometheus Operator sends as a `module` parameter. The entry's
`targets`, a list of URLs, MUST render as `spec.targets.staticConfig.static`
with its `targetLabels` as the static config's `labels`; its `ingress` as
`spec.targets.ingress`, its `selector` and `namespaceSelector` as given. The
entry's `relabelings` MUST render as the `relabelingConfigs` of whichever of
the two it has, its `metricRelabelings` as `spec.metricRelabelings`, and its
`interval`, `scrapeTimeout` and `jobName` as the `Probe`'s; each MUST be left
out when unset.

An entry MUST have one of `targets` and `ingress`, not both: the Prometheus
Operator takes the static targets over the Ingresses, so the second would be
ignored without a word, and with neither the `Probe` probes nothing. An
`ingress` MUST give a `selector`, `{}` to select every Ingress. An entry
MUST NOT give `targetLabels` without `targets`: the `Probe`'s
`targets.ingress` has no labels, so the Prometheus Operator would drop them
without a word, and the message MUST point to `relabelings`. The name MUST
be a DNS-1123 label unique among the entries; `collector` MUST be given and,
when the chart holds the configuration, be a collector `config.data` defines,
as a monitor's (§ 42.7); `params` MUST NOT set `collector` or `target`; a
`scrapeTimeout` MUST NOT be longer than the `interval`; an enabled `auth`
MUST have a `type` and a `secretName`; the `Probe` needs the Service, so an
entry with `service.enabled: false` MUST fail rendering; and an entry beside
`allocator.enabled` MUST fail rendering, since the allocator's probe targets
are its `probeJobs` (§ 33.10c). The values schema MUST refuse each of these it
can express, and the templates MUST refuse each with a message naming the
entry when the schema is skipped.

The credential a `Probe` presents MUST be the one a probe monitor presents
(§ 42.7): the entry's own `auth`, as `authorization` or `basicAuth`, or else,
with `webAuth.enabled`, the `webAuth` Secret's as `basicAuth`, since the
exporter's Basic Auth protects `/probe`; neither, nothing. A rendered `Probe`
counts as another monitor for the self-metrics monitor (§ 42.7).

### 33.7 CRD availability

The exporter Helm chart MUST NOT install Prometheus Operator CRDs itself.

If `ServiceMonitor`, `PodMonitor` or `Probe` is enabled and the required CRDs are absent, the chart SHOULD fail clearly or document the dependency on Prometheus Operator.

### 33.8 RBAC

The exporter does not inherently need Kubernetes API access for target discovery because target discovery is performed by Prometheus Operator.

Therefore the chart SHOULD default to no additional Kubernetes API permissions.

A dedicated ServiceAccount MAY be created for standard Kubernetes deployment conventions, but no broad `ClusterRole`/`ClusterRoleBinding` should be installed unless a future feature explicitly requires it.

`kubernetes` collectors list objects with the exporter's own ServiceAccount, which `kubernetesAccess` grants, off by default. With `kubernetesAccess.enabled`, the exporter's pods and its ServiceAccount MUST set `automountServiceAccountToken: true`, whatever `serviceAccount.automount` says, and the chart MUST render, allowing the verb `list` alone on the `apiGroups` and `resources` of each entry of `kubernetesAccess.rules`, in that order, to the ServiceAccount the pods run as, in the release's namespace: a Role and a RoleBinding `<fullname>` in each namespace of `kubernetesAccess.namespaces`, in the release's namespace when it lists none; or, with `kubernetesAccess.clusterWide`, a ClusterRole and a ClusterRoleBinding `<namespace>-<fullname>` in their place. Rendering MUST fail, by the values schema and, with the schema skipped, by the templates, naming `kubernetesAccess`, when it is enabled with no rules and no `extraRules`; when a rule's `apiGroups` or `resources` is empty or holds `*`; when a rule whose `apiGroups` holds `""` names `secrets`, whose `list` would let the account read their values; when `clusterWide` is set beside `namespaces`; when `kubernetesAccess.kubelet` is other than `""`, `stats` or `proxy`; and when it is set without `clusterWide`. With `kubernetesAccess.kubelet` set, the ClusterRole MUST allow, after the rules, the verb `get` alone on `nodes/stats` for `stats` or `nodes/proxy` for `proxy`, of the core group, for a collector with `request.kubelet`. Each entry of `kubernetesAccess.extraRules` MUST be added after those, as written, its `apiGroups`, `resources`, `verbs` and `resourceNames` when set, to the same Role or ClusterRole, and `extraRules` alone MUST be enough to render them; rendering MUST fail, as for the rules, when an entry lacks `apiGroups`, `resources` or `verbs`, and, unless `kubernetesAccess.allowBroadExtraRules` is true, when one holds `*` in any of the three or grants `secrets` of the core group. While it is enabled, the service account token directory, `/var/run/secrets/kubernetes.io/serviceaccount`, MUST be among the paths no `extraVolumeMounts` entry may be at or below. Without it nothing of it MUST be rendered.

With `serviceAccount.create`, true by default, the chart MUST render a ServiceAccount named `serviceAccount.name`, `<fullname>` when it is empty, carrying `serviceAccount.annotations`, and the exporter's pods MUST run as it. With `serviceAccount.create: false` the chart MUST NOT render a ServiceAccount, and the pods, and the `kubernetesAccess` bindings, MUST name the existing account `serviceAccount.name` names, `default` included when it is written out. Rendering MUST fail, by the values schema and, with the schema skipped, by the templates, when `serviceAccount.create` is false and `serviceAccount.name` is empty, the template's message naming `serviceAccount.name`, rather than falling back on the namespace's `default` account, which other workloads share and `kubernetesAccess` would grant to; and when `serviceAccount.create` is false and `serviceAccount.annotations` is not empty, the template's message saying that annotations apply only to an account the chart creates and belong on the existing account, since the chart never changes an account it did not create.

### 33.9 Network and security settings

The chart SHOULD support:

- Pod security context
- Container security context
- Read-only root filesystem where practical
- Dropping Linux capabilities
- `allowPrivilegeEscalation: false`
- NetworkPolicy as an optional feature

If a NetworkPolicy is provided, it MUST account for the exporter needing to reach configured target endpoints. `networkPolicy.enabled` alone MUST limit ingress to the `http` port, from anywhere, and MUST NOT limit egress, since the targets probes name are not known to the chart; `ingress` rules MUST replace that ingress default; `egress` rules MUST limit egress to them, and add DNS, port 53 over UDP and TCP, unless `networkPolicy.allowDNS` is false.

Objects MUST be named `<release>-<chart>`, or after the release alone when its name contains the chart's, so two releases in one namespace do not collide; `fullnameOverride` MUST name them outright. Kubernetes refuses a Service whose name begins with a digit, so a release name that begins with one MUST get `pue-` in front of the objects' name, and a `fullnameOverride` that begins with one MUST fail rendering, naming it, while the Service or the allocator is enabled. The pod MUST set `automountServiceAccountToken` from `serviceAccount.automount`, off by default, whichever account it runs as, but for `kubernetesAccess` (§ 33.8).
