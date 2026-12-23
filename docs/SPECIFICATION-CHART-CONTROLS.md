# Helm Chart Specification — Deployment Controls

This is a part of the [chart specification](SPECIFICATION-CHART.md), which
lists its parts and keeps its section numbers.

---

# 42. Dedicated self-health endpoint, OTLP, and deployment controls

The dedicated self-health endpoint these values expose is specified in
[SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.

The Helm chart MUST expose values for the self-health path and MUST provide an
optional ServiceMonitor and PodMonitor that select the exporter Service/Pods
and scrape the dedicated endpoint. The self-health monitor MUST be separate
from the target-probing monitor: a monitor that selects discovered target Pods
MUST NOT accidentally scrape the exporter health endpoint on those target
Pods.

The Helm chart MUST support:

- `namespaceOverride` for namespaced resources;
- configurable Deployment strategy, including RollingUpdate settings;
- CPU and memory requests and limits through `resources.requests` and
  `resources.limits`;
- `tolerations`, `affinity`, `nodeSelector`, `topologySpreadConstraints`
  (one without a `labelSelector` selecting the release's pods) and
  `priorityClassName`;
- `podLabels` and `podAnnotations` for the pods only, applied after
  `defaultLabels` and `defaultAnnotations`; the chart's identity labels and
  `checksum/config` MUST stay the chart's, a `podLabels` key among them
  failing rendering;
- an optional Ingress resource with class, host, path, TLS, and annotations;
  it routes to the exporter's Service, so `ingress.enabled` with
  `service.enabled: false` MUST fail rendering, and it exposes the exporter,
  so it MUST fail rendering without `webAuth.enabled` or
  `exposure.allowWithoutWebAuth`, and with `webAuth.enabled` beside a
  chart-rendered configuration whose `web.basic_auth` does not read its files
  (§ 33.4);
- optional NEG integration, implemented by a configurable Service annotation
  such as the GKE `cloud.google.com/neg` annotation.

## 42.3 Additional tests and documentation

These are the chart's share of the tests; the exporter's share is in
[SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.3.

Tests MUST cover the configurable self-health path, separate Operator monitor
resources, namespace override, Deployment strategy, resources, scheduling
constraints, and Ingress/NEG rendering.

## 42.4 PodMonitor/ServiceMonitor header and authentication propagation

The chart MUST expose a monitor `headers` map for non-secret target headers.
Each entry MUST be encoded as a `header_<Header-Name>` endpoint parameter, which
the exporter forwards only when the selected collector lists the header in
`request.forward_headers` — see
[SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.4 for the exporter
side and for the header names that MUST never be forwarded.

The PodMonitor API provides no arbitrary header map equivalent to Prometheus
`http_config.http_headers`, so the `header_<Header-Name>` parameter convention is
the chart-compatible bridge. Monitor header parameters MUST be documented as
non-secret: basic and bearer credentials MUST be supplied through Kubernetes
Secret references, not URL parameters.

The test suite MUST verify bearer and basic monitor rendering.

## 42.6 Independent exporter authentication and target credentials

The credential files this Secret volume produces are read by the exporter as
specified in [SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.6.

The chart MUST default `targetAuth.enabled` to false and mount no target
credential Secret by default. It SHOULD provide an optional Secret volume
controlled by `targetAuth.enabled`, `targetAuth.type`, `targetAuth.secretName`,
and the corresponding bearer or basic-auth key/file settings, so the file path
can be declared in exporter configuration without placing credentials in a
ConfigMap.

The chart MUST also offer `webAuth` (`enabled`, false by default,
`secretName`, `usernameKey` and `passwordKey`, `username` and `password` by
default, and `mountPath`, `/var/run/prometheus-universal-exporter/web-auth`
by default) to mount a Secret's two keys as files named `username` and
`password`, for the exporter's `web.basic_auth.username_file` and
`password_file` (SPECIFICATION-EXPORTER.md § 42.5), so the exporter's own
password need not be in the ConfigMap. `secretName` MUST be required when it
is enabled, and its `mountPath` MUST be a path of its own: an
`extraVolumeMounts` entry at it or below it, or it being the configuration
directory or `targetAuth.mountPath`, or inside or above either, MUST fail
rendering (§ 33.10a). While it is enabled, every monitor the chart renders MUST send its
credential as `basicAuth`, since `web.basic_auth` protects `/probe`, the
self-metrics and the static targets endpoints alike: the self-health and
static targets monitors, and each probe monitor without `auth.enabled` of its
own. Without it, a probe monitor gets a `401` on every scrape.

The chart MUST also offer `sshAuth`, for the files an `sshfile` collector
reads (SPECIFICATION-EXPORTER.md): `enabled`, false by default, `secretName`,
`privateKeyKey`, `passphraseKey`, `passwordKey`, `knownHosts`,
`knownHostsSecretKey`, each empty by default, and `mountPath`,
`/var/run/prometheus-universal-exporter/ssh` by default. Disabled, it MUST
render nothing, and the chart MUST render exactly what it renders without
the block. Enabled, it MUST render one projected volume, mounted read-only at
`mountPath`, with `defaultMode` 0400, holding `private_key` from the Secret's
`privateKeyKey`, `passphrase` from `passphraseKey` and `password` from
`passwordKey`, each only when its key is set, and `known_hosts` from the
Secret's `knownHostsSecretKey` or from `knownHosts`, which the chart MUST
render as the key `known_hosts` of a ConfigMap of its own,
`<fullname>-ssh-known-hosts`, written as the configuration's files are
(§ 33.2). The files are readable by the exporter through the pod's `fsGroup`,
which the default `podSecurityContext` sets to the exporter's group; the
chart README MUST say so. The inline lines MUST be part of the pod
template's `checksum/config`, so changing them rolls the pods (§ 33.3), and
without them that checksum MUST be the configuration's alone. While it is
enabled, rendering MUST fail, by the values schema and by the templates with
the schema skipped, with a message saying what to set, when `secretName` is
empty; when neither `privateKeyKey` nor `passwordKey` is set; when
`passphraseKey` is set without `privateKeyKey`; when neither `knownHosts`
nor `knownHostsSecretKey` is set, or both are, since the one `known_hosts`
file comes from one source; and when `knownHosts` holds no known_hosts
entry, a line that, after blanks, does not begin with `#` and has at least
three blank-separated fields. The schema's pattern for an entry and the
templates' MUST be one. Its `mountPath` MUST be a path of its own, as
`webAuth`'s is (§ 33.10a).

The chart MUST also offer `sqlAuth`, for the files an `sql` collector reads
(SPECIFICATION-EXPORTER.md): `enabled`, false by default, `secretName`,
`passwordKey`, `privateKeyKey`, `caKey`, `certKey`, `keyKey`, each empty
by default, and `mountPath`,
`/var/run/prometheus-universal-exporter/sql` by default. Disabled, it MUST
render nothing, and the chart MUST render exactly what it renders without
the block. Enabled, it MUST render one Secret volume, mounted read-only at
`mountPath`, with `defaultMode` 0400, holding `password` from the Secret's
`passwordKey`, `private_key` from `privateKeyKey`, `ca.crt` from `caKey`,
`client.crt` from `certKey` and `client.key` from `keyKey`, each only when
its key is set; the files are readable by the exporter through the pod's
`fsGroup`, as `sshAuth`'s are. It MUST NOT offer a passphrase: the exporter
reads only an unencrypted Snowflake key and refuses `passphrase_file` on an
`sql` request, and the chart README MUST point to the conversion
docs/SQL.md gives. A `sqlAuth.passphraseKey` MUST be refused, enabled or not,
by the values schema and by the templates with the schema skipped.
While it is enabled, rendering MUST fail, by the values schema and by the
templates with the schema skipped, with a message saying what to set, when
`secretName` is empty; when none of `passwordKey`, `privateKeyKey`,
`caKey`, `certKey` and `keyKey` is set; and when `certKey` is set without `keyKey` or `keyKey`
without `certKey`. Its `mountPath` MUST be a path of its own, as `webAuth`'s
is (§ 33.10a). The block mounts one Secret, not a list of them; the chart
README MUST show how a further database's Secret is mounted through
`extraVolumes` and `extraVolumeMounts`, and an egress rule for the
databases' ports for use with `networkPolicy.egress`.

### 42.6e Shutdown and the grace period

A stopping pod needs `server.shutdownDelay` (what the chart renders when empty), during which it
answers probes while `/ready` answers `503` so Kubernetes removes it from its
Service before it stops listening, then `server.shutdownTimeout` (the
exporter's 15 seconds when empty), and 10 seconds more for the last OTLP export,
the last export of the exporter's own log within the same `otlp.timeout`,
and exiting: 30 seconds with the defaults. The chart MUST
offer `terminationGracePeriodSeconds`, empty by default. Empty, it MUST render
none while that need is 30 seconds or less, Kubernetes' default, and the need
itself when it is more. Set, it MUST be rendered, and rendering MUST fail when
it is less than the need, naming both.

The chart MUST offer `preStop` and `allocator.preStop`, null by default, each
rendered as its container's `lifecycle.preStop` as written: a mapping of
exactly one of `exec`, with a `command` of one item or more, `httpGet`, with
its `port`, and `sleep`, with its `seconds`, a whole number from 0 to
2147483647. Any other handler, `tcpSocket` among them, which Kubernetes does
not run as a hook, no handler and two handlers MUST fail rendering, by the
values schema and, with it skipped, by the templates, naming the key.
Kubernetes runs the hook within the grace period before the container is
told to stop, so a `sleep`'s seconds MUST be added to the need above, and to
the allocator's below; an `exec` or `httpGet` hook's time MUST NOT be
guessed.

The chart MUST offer `allocator.terminationGracePeriodSeconds`, null by
default. An allocator instance needs its preStop's sleep, its shutdown
delay, with a discovery source a check interval and two check timeouts rounded
up to whole seconds (SPECIFICATION-EXPORTER.md § 42.14d, the allocator's peers), and 15 seconds, the 10
it takes to stop its server and 5 for its exit. Null, it MUST render, with a
discovery source, the larger of 30 and that need, and without one the need
only when it is more than 30. Set, it MUST be rendered, a whole number from
0 to 2147483647, and rendering MUST fail when it is less than the need,
naming both.

## 42.7 Helm monitor arrays and opt-in monitor authentication

The Helm chart MUST expose a `monitors` array. Each entry MUST contain a
unique resource name, which is required (§ 33.5), an `enabled` flag, and a
`type` of `pod` or `service`:

```yaml
monitors:
  - name: application-services
    enabled: true
    type: service # service or pod
```

Each enabled entry MUST render exactly one corresponding PodMonitor or
ServiceMonitor, named `<fullname>-<name>` and nothing else: the values schema
requires the name, so the templates MUST NOT carry a fallback name, such as
one made of the entry's index. The chart MUST support multiple enabled entries
and produce unique resource names. Every enabled entry MUST name a `collector`, and, with
`config.enabled`, one `config.data` defines in `config.yaml` or a collector
file among its keys, unless `config.yaml` lists collector files by absolute
path; otherwise rendering MUST fail. A probe monitor MUST send Prometheus to
the Service's full name, `<fullname>.<namespace>.svc:<port>`, so a Prometheus
in another namespace reaches it, and MUST fail rendering with
`service.enabled: false`.

With `selfMetrics.enabled`, exactly one self-health monitor MUST be rendered,
a ServiceMonitor or, with `selfMetrics.type: pod`, a PodMonitor, when the
chart renders any other monitor (a probe monitor, a `Probe` (§ 33.6a), the static targets
monitor, a probe job's ScrapeConfig or the allocator's ServiceMonitor) or the
cluster serves that kind; a ServiceMonitor with
`service.enabled: false` MUST fail rendering, and so MUST a static targets
monitor of type `service`.

Monitor authentication MUST be explicitly opt-in and disabled by default for
each array entry:

```yaml
auth:
  enabled: false
  type: bearer # bearer or basic
```

When `auth.enabled` is false, the chart MUST NOT render `authorization`, nor
`basicAuth` other than the `webAuth` credential while `webAuth.enabled`
(§ 42.6), regardless of the configured `auth.type`. When enabled, `auth` MUST
say its `type`, `bearer` or `basic`, and its `secretName`, not empty, and the
chart MUST render the corresponding SecretKeySelectors. An enabled `auth`
without a `type`, or without a `secretName`, MUST fail rendering, in the
values schema and again in the ServiceMonitor and PodMonitor templates with a
message naming the monitor and the value to set: such an entry would
otherwise render no credential at all, or the `webAuth` credential in place
of the entry's own, or a selector naming no Secret, and Prometheus would
scrape with the wrong credential or none. The selectors' keys MUST default to
`token`, `username` and `password`, and `optional` to false, so an entry
naming only its `type` and `secretName` renders complete selectors. An
entry's own enabled `auth` MUST win over the `webAuth` credential. Tests MUST
cover the disabled default, both monitor selector types, enabled bearer/basic
authentication rendering, an enabled `auth` missing its `type` or its
`secretName` on monitors of both types, and the `webAuth` credential on probe
monitors of both types without `auth`.

## 42.8 Monitor relabeling and Deployment rollout behavior

Each Helm `monitors` entry MUST expose native Prometheus Operator
`relabelings` and `metricRelabelings` lists. The chart MUST preserve its
mandatory target-routing relabelings and append user-provided entry
`relabelings` after them. Entry `metricRelabelings` MUST be rendered on the
selected ServiceMonitor endpoint or PodMonitor pod metrics endpoint.
These lists MUST support the standard fields, including `sourceLabels`,
`targetLabel`, `regex`, `replacement`, `action`, and `modulus`, as applicable.

The self-health monitor MUST independently support
`selfMetrics.relabelings` and `selfMetrics.metricRelabelings`.

The default Deployment strategy MUST work with `replicaCount: 1`. The default
`RollingUpdate` settings MUST use explicit `maxUnavailable: 0` and
`maxSurge: 1`, keeping the old ready Pod until the replacement is ready and
temporarily allowing two Pods. The chart MAY accept percentage values as
supported by Kubernetes, but MUST document their rounding behavior. Users that
require no overlap MAY choose `strategy.type: Recreate`. `rollingUpdate` MUST
be rendered only with `strategy.type: RollingUpdate`, or with no type, which
MUST render `RollingUpdate`: with `Recreate` it MUST be left out, the default
values' `rollingUpdate` included, since Kubernetes refuses a Deployment that
carries it beside `Recreate`, and `strategy.type: Recreate` alone MUST
therefore render a Deployment Kubernetes accepts.

## 42.10 Per-scrape request overrides

The parameters themselves, and what the exporter does with each, are specified in
[SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.10.

The chart MUST expose these parameters as list-valued `params` entries on
each `monitors` item, and MUST expose `interval` and `scrapeTimeout` on each
item as the Prometheus Operator scrape settings; one an item leaves out MUST
be left out of the endpoint, not rendered as null, so the Operator's default
applies. The monitor scrape timeout
and the exporter target-request timeout override are distinct: the former is
set on the generated ServiceMonitor or PodMonitor, while the latter is passed
to `/probe` as `params.timeout`. Prometheus refuses a scrape timeout longer
than the scrape interval, so a monitor whose `scrapeTimeout` is longer than
its `interval` MUST fail rendering, naming the monitor and both values: an
enabled `monitors` entry, `selfMetrics` while enabled, and
`staticTargets.monitor` while it is rendered. The two MUST be compared as
Prometheus durations in every unit one may hold — `y` of 365 days, `w`, `d`,
`h`, `m`, `s` and `ms` — so `61s` is longer than `1m`; equal values MUST
render; and a monitor that sets only one of the two, or `0`, MUST render,
since Prometheus's own default stands for the other. The TLS override is passed as
`params.insecure_skip_verify`; when absent, the collector's TLS setting MUST be
preserved. No parameter sets the collector's retry: a monitor's scrapes retry
as the collector says.

A monitor's `params` MUST also pass `param_<name>` entries through unchanged,
since they fill the `{{param_<name>}}` placeholders of the collector's
`request.path` (SPECIFICATION-EXPORTER.md § 42.10a). The values schema MUST NOT
restrict `params` to a fixed set of keys for the same reason; only `collector`
and `target`, which the chart renders itself, MUST fail rendering (§ 33.5).

## 42.11 Helm-wide default metadata

The Helm chart MUST expose `defaultLabels` and `defaultAnnotations` maps. The
chart MUST apply them to the metadata of every Kubernetes object it creates,
including the Deployment Pod template and conditionally rendered ConfigMap,
ServiceAccount, Service, Ingress, NetworkPolicy, ServiceMonitor, and
PodMonitor resources. Resource-specific metadata maps MUST be applied after
the defaults and therefore MUST override a same-named default. The chart's
generated identity labels and required operational annotations MUST remain
valid and authoritative where they conflict with user defaults.

## 42.12 CI, container, and chart releases

The release tag contract both workflows share, and the exporter's own release
workflow, are specified in
[SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.12.

The chart release workflow MUST be triggered by tags under `chart` and MUST:

- publish nothing before CI has passed on the commit the tag names
  ([SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.12);
- verify that the version implied by the tag matches the `version` field in
  `Chart.yaml`, failing the release when they disagree;
- re-run the chart lint and template scenarios;
- package the chart without overriding `version` or `appVersion`, so the
  published artifact carries exactly what the committed `Chart.yaml` declares;
- before publishing, check that the image the chart deploys by default,
  `ghcr.io/<owner>/prometheus-universal-exporter:<appVersion>`, exists in the
  registry (`docker buildx imagetools inspect`), and fail, saying to release
  the exporter first, when it does not: a chart published ahead of its image
  leaves every default install in `ImagePullBackOff`;
- publish the chart as an OCI artifact, and sign and verify it with cosign by
  the digest `helm push` reports, never by its tag, which could be moved to
  other content between the push and the signature; and
- create a GitHub Release containing the chart archive, described by the
  version's section of `CHANGELOG.md`, which it reads with
  `tools/release-notes.sh chart <version>` once the version is checked against
  `Chart.yaml` and before the lint
  ([SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.12).

The CI workflow MUST run the Go suite for changes to anything the repository
tests read — Go sources, workflows, the chart, `configs`, `examples`,
`testdata`, the docs and READMEs, the Dockerfile, `.dockerignore`, the
Makefile, `tools` and the lint configuration — and the chart steps for
changes to the chart, the files they render with and `ci.yml` itself, which
defines them: every changed-path filter a step of `ci.yml` runs under MUST
match `ci.yml`, so a change to those steps alone runs them. The image MUST report
the commit it was built from: the release workflow passes it as the
`REVISION` build argument, and `.dockerignore` keeps `.git` out of the build
context.

`Chart.yaml` MUST be the source of truth for the chart version. `appVersion`
is the exporter release a chart version was validated against and MUST be
maintained by hand rather than derived from a release tag. `image.tag` MUST
default to empty, which MUST render `appVersion`, so a chart version deploys
the exporter release it was validated against and never a moving tag such as
`latest`; a non-empty `image.tag` MUST be rendered as given. The
`artifacthub.io/images` annotation MUST name the image at `appVersion`.

## 42.15a Environment variable expansion in configuration

The expansion itself is specified in
[SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 42.15a.

The chart MUST expose the flag, and MUST provide `env` and `envFrom` in the
ordinary Kubernetes shapes, because the flag is inert without a way to set
variables in the container: the material an operator wants to keep out of a
committed file generally lives in a Secret.
The same `env` is how a proxy is set: the exporter takes `HTTPS_PROXY`,
`HTTP_PROXY` and `NO_PROXY` from its environment (SPECIFICATION-EXPORTER.md
§ 42.15b), and the chart MUST NOT add a proxy value of its own. The chart
README MUST show setting them.

OTLP export, of metrics and of the exporter's own log (`otlp.logs`,
SPECIFICATION-EXPORTER.md § 42.1b), is configured in the configuration the
chart renders, and the chart MUST NOT add values of its own for it. The chart
README MUST show an `otlp` block with `logs` switched on whose collector
token comes from a Secret through `env` and `server.expandEnv`, and a test
MUST render that example and load the configuration it renders, with the
token in the environment, as the exporter does.
The chart README MUST also show `otlp.exporter_instance` switched on with the
allocator (SPECIFICATION-EXPORTER.md § 42.1), saying that its value defaults
to the pod's name, and a test MUST render that example and check that the
replicas are given `--allocator.member=$(POD_NAME)` with `POD_NAME` from
`metadata.name`, that the allocator loads the configuration rendered with the
value left as written, and that a replica, given the pod's name as that flag
says, loads it with the pod's name as the value.
