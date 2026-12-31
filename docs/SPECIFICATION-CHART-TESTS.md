# Helm Chart Specification — Validation and Tests

This is a part of the [chart specification](SPECIFICATION-CHART.md), which
lists its parts and keeps its section numbers.

---

### 33.11 Helm validation

The repository MUST include automated Helm validation covering at least:

- `helm lint`
- `helm template` with default values
- `helm template` with one enabled `monitors` entry of `type: service`;
- `helm template` with one enabled `monitors` entry of `type: pod`;
- `helm template` with multiple enabled `monitors` entries;
- `helm template` with `monitors: []`.
- `helm package`, followed by rendering the packaged chart and a client-side
  `helm install --dry-run` of it, so a chart that cannot be packaged or
  installed fails before a release attempts it rather than during one.
- `helm template` with a value the schema rejects — a wrong type, a value
  outside an enumeration, and an unknown top-level key — each of which MUST
  fail.
- `helm template` with `extraArgs`, `extraVolumes` and `extraVolumeMounts` set,
  and one rendering each for an `extraArgs` entry naming a chart-managed flag,
  an `extraArgs` entry that is not a flag, and an `extraVolumeMounts` entry at a
  mount path the chart already uses, each of which MUST fail.
- `helm template` with `strategy.type=Recreate`, with a monitor's `port` and
  `namespaceSelector` on a monitor of each type, with a configuration file
  whose first line is indented, and of a parent chart that has the chart as a
  dependency.
- `helm template` with a monitor's enabled `auth` without a `type`, with a
  monitor's `port` given as a number, with a
  scrape timeout longer than its interval, with the Ingress enabled and the
  Service not, and with a `webAuth.mountPath` and an `extraVolumeMounts` entry
  at the configuration directory written with a trailing slash, each of which
  MUST fail.
- `helm template` with `goGC.percent` set, which MUST render `GOGC` with that
  value, and with the default values, which MUST render no `GOGC`; and with
  `goGC.percent` `off` and `goMemLimit` disabled, `0`, and a number beside a
  `GOGC` entry in `env`, each of which MUST fail.
- `helm template` with `replicaCount`, `server.probeMaxConcurrent` and
  `server.pythonMaxWorkers` of two million given with `--set-json`, which
  hands the templates floating-point numbers as a values file does, one
  written out, one with an exponent and one with a decimal point, which MUST
  render each written out and no number with an exponent; and with a
  `replicaCount` of 2147483648, which MUST fail.
- every rendered manifest starting its own YAML document, with monitors enabled
  and the self-metrics monitor rendering alongside them
- every rendered ServiceMonitor and PodMonitor parsed as YAML, with a
  `spec.selector.matchLabels` mapping and no mapping key holding a colon, for
  probe monitors of both types with and without `targetSelector`, the static
  targets monitor and the self-metrics monitor
- ConfigMap generation
- Deployment generation
- Service generation
- Correct `/probe` path and collector parameter configuration

The validation is written twice, as the `helm-test` recipe of the Makefile and
as the chart steps of the CI workflow, and the two MUST make the same checks.
Every check of either MUST fail its run when what it checks does not hold:

- a render that must succeed, and a line that must be in a render, MUST be a
  command whose failure ends its shell: the last command of its recipe line
  or step, or one under `set -e` — which a workflow step's shell has from
  GitHub unless a `shell:` takes it away, and a recipe line has only by saying
  so — and MUST NOT be followed by `||`, `&&` or `&`. It MAY be followed by
  `|| exit N`, or by `|| { ...; exit N; }` on one line or several, with an
  `N` that is not zero: the failure then ends the shell where it happened;
- a render that must be refused, and a text that must be absent from a render,
  MUST be the whole condition of an `if` whose `then` branch ends the shell
  with a status that is not zero;
- helm MUST NOT be piped into a command that passes on a render of nothing,
  nor into a condition, and a render kept in a variable MUST be kept from the
  one helm command, and read as `echo "$name"` or `printf '%s\n' "$name"`
  piped into `grep -q` and a pattern, `python3 -c` or the manifest check;
- a check MUST be made on every run of its block: it MUST stand at the top
  of the block, in the body of a `for name in value ...; do` loop over one or
  more values written out, or be the condition of an `if` that stands there.
  It MUST NOT stand in a branch of an `if`, whatever the condition — there is
  no guard a check MAY stand behind — nor after `&&` or `||`, nor in any
  other loop; and an `exit`, whatever its status, MUST be the one in the
  `then` branch of a check's `if` or after a check's `||`, since any other
  ends the block before the checks after it;
- a block of checks MUST NOT define a function or an alias, read commands
  from a file, set `PATH`, use `hash`, `return`, `exec`, `break` or
  `continue`, turn `-e` off, set a shell option other than `-e`, `-u`, `-x`,
  `-v` and `pipefail`, or set a `trap` other than a clean-up that only
  removes files, `trap 'rm -rf "$dir"' EXIT`; and
- no recipe line of the checks MAY start with make's `-`; the Makefile MUST
  NOT set `.IGNORE`, `.ONESHELL`, `.SHELLFLAGS`, `MAKEFLAGS`, `PATH` or a
  `SHELL` other than sh or bash, nor give the `helm-test` target a second
  rule; no chart step, or its job, MAY have `continue-on-error`; a chart step
  MUST NOT have an `if` other than the one that runs the chart steps when the
  chart changed, which a step with the id `changes` MUST give for `charts/**`
  as its `chart` filter, and the job MUST NOT have an `if`; and a `shell:` of
  a chart step, of its job's defaults or of the workflow's MUST be bash or sh
  started with `-e`.

A test MUST read both lists as the shell runs them and fail, naming the file,
the line and the recipe or step, on a check that breaks one of these rules.
Where a render is looked at in a way the test does not take for a check — a
here-string, `[[ ]]`, a `grep` of a file or with other options than `-q` —
the finding MUST name that way and say what to write instead, and a check
whose failure does end its shell MUST NOT be reported as one that cannot
fail.

If feasible, use a Kubernetes schema/testing tool such as `kubeconform` or an equivalent to validate rendered manifests.

### 33.12 Helm examples

The repository MUST include examples showing:

1. Basic exporter installation.
2. Exporter with a JSON collector.
3. ServiceMonitor targeting a Service and selecting a collector.
4. PodMonitor targeting Pods and selecting a collector.
5. Configuration containing multiple collectors.

Examples MUST not contain real credentials.

### 33.13 Chart documentation

The Helm chart README MUST document:

- Installation
- Upgrade
- Uninstallation
- Configuration values
- How to supply collectors
- ServiceMonitor usage
- PodMonitor usage
- Prometheus Operator prerequisite
- Resource/security configuration
- Configuration reload behavior
- Extra volumes, volume mounts and command-line arguments, and which collisions
  the chart rejects
- Secret stores: that Vault's Kubernetes login needs the pods' token
  mounted, `serviceAccount.automount` or a projected one; the annotations
  AWS and Google take the pods' identity from; and that with the allocator
  the exporter pods read from the stores
- The service account: the one the chart creates, running as an existing one
  named by `serviceAccount.name`, when a token is mounted and which account
  `kubernetesAccess` binds, that annotations apply only to a created account,
  and the allocator's account with `allocator.serviceAccount.name`
- Mounting the TLS files of `tcp`, `redis` and `ldap` collectors from a Secret
  through `extraVolumes` and `extraVolumeMounts`, with an example
- What an `icmp` collector needs of the pod: the sysctl
  `net.ipv4.ping_group_range` taking the exporter's group, set through
  `podSecurityContext.sysctls`, with an example that renders beside the
  chart's own security context
- Installation and upgrade from the published OCI repository, including the
  recommendation to pin a version
- Use as a dependency of another chart, with the `condition` that switches it
  and the values under its name; the version the example pins MUST be the
  chart's
- A reference listing every top-level value, its type and its default
- The features the chart deploys, described only where the exporter
  implements them
- What the exporter reads, in its opening: every request type in the tree,
  an opt-in one as needing a build that asks for it, and every decoder;
  `Chart.yaml`'s `description`, which Artifact Hub shows on the search card,
  MUST name every request type of the image the chart deploys, a default
  build. A test MUST find each `internal/requesttypes/<name>.go` named
  in both, an opt-in one in the README alone, and each decoder in the
  README's opening, so a new request type or decoder fails it until the
  chart describes it
- The target allocator: what `allocator.enabled` renders, the exporter in
  allocator mode and its `emptyDir` cache, the ScrapeConfigs of the probe
  jobs, and the combinations the chart refuses (§ 33.10c)

---

### 33.14 Publication and discoverability

The chart MUST be published as an OCI artifact to the registry belonging to the
repository that builds it, and MUST be installable without authenticating: a
public chart behind a login is indistinguishable, to the person running
`helm install`, from a chart that does not exist. Making the published package
public is a one-time setting on the registry that no workflow token can change,
so it MUST be documented as a manual step rather than assumed.

A traditional `index.yaml` repository MUST NOT be maintained alongside it. Two
distribution paths for one chart means two things to keep in step and one of
them silently going stale.

The chart MUST carry the metadata a package index displays and searches:

- `home` and `sources` pointing at the project;
- `icon`, the project's logo, `docs/logo.svg`, by its URL on `main`, since
  Helm takes an icon by URL only;
- at least one maintainer, with a name and an email address;
- keywords, each naming a capability the exporter actually implements. A keyword
  for something it does not do is worse than a missing one, because it brings a
  reader who then leaves; and
- the version's changes as Artifact Hub reads them, the
  `artifacthub.io/changes` annotation, written by the chart's release from
  the version's section of `CHANGELOG.md` (`tools/chart-changes.py`) and
  never by hand, which a test MUST check, and the tool on the chart's own
  version; and
- the Artifact Hub annotations that apply, including a category. Annotations
  whose value is itself YAML MUST parse, since nothing in Helm validates them
  and an index is left to fail on them out of sight. A security-update
  annotation MUST NOT be set unless the release actually carries one.

Ownership of the published repository is claimed through an
`.artifacthub-repo.yml` at the repository root, naming the repository ID and the
owners. The repository is registered, so the file MUST carry the repository ID
Artifact Hub generated, a UUID; a placeholder or any other value MUST be
refused, since Artifact Hub would stop verifying ownership and stop indexing
new versions. The release workflow MUST verify that the file parses and names
its owners. How the repository was registered, and what re-registering takes,
MUST be documented, since it is manual work nothing in the repository can do.

The documentation MUST NOT state that the chart is available on a package index
before it has actually been registered and indexed there.

A packaged chart MUST NOT be committed. It is build output, and a committed
`.tgz` is a second, stale definition of a released version sitting beside the
source it was built from.

---

# 34. Testing requirements

The chart's share of the test requirements. The test layers, tooling and CI
gates they run under, and every other subsection of § 34, are in
[SPECIFICATION-EXPORTER.md](SPECIFICATION-EXPORTER.md) § 34.

## 34.28 ServiceMonitor and PodMonitor tests

The repository MUST contain fixture manifests for:

- ServiceMonitor with one collector.
- ServiceMonitor with multiple collector configurations.
- PodMonitor with one collector.
- PodMonitor with multiple collector configurations.

Rendered manifests MUST be tested for:

- Correct scrape path `/probe`.
- Correct `collector` parameter.
- Correct `__param_target` relabeling.
- Correct `instance` label relabeling.
- Correct exporter `__address__` rewrite.
- Correct port/service references.
- Selector behavior.

Where practical, run an integration test against a Kubernetes test cluster and Prometheus Operator CRDs.

## 34.29 Helm tests

The Helm chart MUST be tested using:

```text
helm lint
helm template
```

with at least these values combinations. The Go tests MUST render them with
helm, and check what each renders or the error it fails with, whenever helm is
on the PATH, as CI installs it for any change to the chart; without helm they
are skipped and the text checks of the templates still run:

1. Default configuration.
2. Monitor disabled.
3. Monitor enabled with `type: service`.
4. Monitor enabled with `type: pod`.
5. Custom target and metric relabelings.
6. Custom image/repository/tag.
7. Custom resources.
8. Custom securityContext.
9. Custom exporter arguments/configuration, including a custom
   `server.listenAddress` and `server.pythonPath`, and an invalid
   `server.listenAddress` that MUST fail rendering. The chart MUST require
   `host:port`: a value carrying no port, such as a bare port number or a bare
   host, renders as valid YAML and then makes the container exit immediately
   with "missing port in address", so it MUST be rejected while rendering rather
   than at run time. A port outside 1-65535 MUST be rejected too.
   `server.logLevel`, `server.probeTimeoutOffset` and
   `server.probeDefaultTimeout` set MUST render `--log.level`,
   `--probe.timeout-offset` and `--probe.default-timeout`; an unknown level
   and a negative offset or default timeout MUST fail rendering, and so MUST
   a `server.probeDefaultTimeout` longer than `server.probeMaxTimeout`, or
   than the exporter's 5m when that is left out, naming both; the default
   MUST render `--log.level=info` and neither timeout flag.
   `server.logTraceId=true` MUST render `--log.trace-id`, which the default
   MUST NOT.
9a. Static targets enabled, which MUST add the `--static-targets.file`
   argument and render the target document into its own ConfigMap, mounted
   outside the configuration directory (§ 33.2). An
   empty document MUST fail rendering. Static targets MUST render without OTLP
   export in the configuration; when the chart manages the configuration, a
   target setting `export_via_otlp` without `otlp.enabled: true` MUST fail
   rendering with an explicit message naming the target, rather than
   producing a Deployment that cannot start. `staticTargets.fileName` MUST be
   a ConfigMap key — letters, digits, `-`, `_` and `.`, not `.` or `..` —
   otherwise rendering MUST fail, as the values schema MUST refuse it; it MAY
   be a key of `config.data` too, being in another ConfigMap. With
   `config.enabled: false` the static target ConfigMap MUST still render, so
   `staticTargets.data` MUST be required then too. `staticTargets.path` equal to
   `selfMetrics.path` MUST fail rendering, and so MUST `selfMetrics.path`
   equal to `staticTargets.path` followed by `/status`, where the exporter
   serves the static targets' status page. `staticTargets.expandEnv` MUST add
   `--static-targets.expand-env` with static targets enabled, and nothing
   without; `server.expandEnv` MUST NOT add it.
9b. The static targets monitor: with `staticTargets.enabled` and
   `staticTargets.monitor.enabled`, the default, a ServiceMonitor, or a
   PodMonitor with `staticTargets.monitor.type: pod`, named
   `<fullname>-static-targets`, MUST scrape `staticTargets.path` on the `http`
   port with the monitor's interval and scrape timeout and `honorLabels: true`,
   so the series keep their `static_target`, `target` and target labels, and
   MUST present the exporter's credential when `webAuth` is enabled. With
   either off it MUST NOT render. An empty type, the default, MUST be `pod` when
   the allocator serves the static targets and `service` otherwise; a type
   other than `service`, `pod` or empty MUST fail rendering. `staticTargets.monitor.targets` MUST render as the
   endpoint's `params.targets` list, and nothing when empty; a name that is
   not a target of `staticTargets.data` — a target without a name being
   `<collector>_<index>`, as the exporter names it — MUST fail rendering, since
   the endpoint would answer every scrape `400`.
10. Multiple collectors in ConfigMap content, including collectors supplied as
    collector files in further `config.data` keys: the ConfigMap template MUST
    render every key, the configuration volume MUST mount the whole ConfigMap,
    and the documented example MUST load as the exporter would load it.
11. Existing Secret references for credentials where supported.
13. Packaging: `helm package` MUST succeed, the resulting archive MUST render
   and MUST pass a client-side `helm install --dry-run`, and no packaged chart
   MUST be present in the repository.
14. The values schema: it MUST declare exactly the keys `values.yaml` sets,
   require nothing, and reject an unknown top-level key. A wrong type and a
   value outside an enumeration MUST each fail rendering.
15. The index metadata: `Chart.yaml` MUST carry a SemVer `version` and
   `appVersion`, a description, `home`, `sources`, the logo as `icon`, a maintainer with a name and
   an email address, and every advertised keyword; annotations carrying YAML
   MUST parse. `.artifacthub-repo.yml` MUST parse, name owners with a name and
   an email address, and carry a UUID repository ID.
16. The documented install: a version pinned in a documented `helm install`
   command MUST equal the version `Chart.yaml` declares, so a chart bump cannot
   leave a reader with a command that installs something else.
17. Resources and availability: the default MUST render
   `--runtime.memory-limit-ratio=0.8`, on the allocator's container too, none with `goMemLimit.enabled: false`,
   and a ratio of 0 or above 1 MUST fail rendering; the default MUST render
   `--probe.max-concurrent=64` and `--python.max-workers=24`, `server.probeMaxConcurrent` and `server.pythonMaxWorkers` set MUST
   render their flags with what they set and none when empty, and a negative or fractional one MUST fail rendering;
   the probes' timings MUST follow their values, and a probe value setting
   `httpGet` MUST fail rendering; `podDisruptionBudget.enabled` MUST render a
   `policy/v1` PodDisruptionBudget selecting the pods, `maxUnavailable: 1`
   with neither of `minAvailable` and `maxUnavailable`, and both MUST fail
   rendering; `autoscaling.enabled` with `allocator.enabled` MUST render a HorizontalPodAutoscaler for
   the Deployment and leave `replicas` out of it, and `maxReplicas` below
   `minReplicas` MUST fail rendering, as MUST `autoscaling.enabled` without
   the allocator with either type; `autoscaling.targetBusy` of `0.5` and
   `"1500m"` MUST render a `Pods` metric of `http_exporter_busy`, or of the
   `busyMetric` set, with `averageValue` `"0.5"` and `"1500m"`;
   `autoscaling.targetStaticTargetsPerPod: 40` MUST
   render one of `http_exporter_static_targets` with `averageValue: "40"`; a
   `targetBusy` of `0m` or `lots` and an empty `busyMetric` MUST fail
   rendering; `autoscaling.type: keda` MUST render a ScaledObject with the bounds, triggers and
   queries of SPECIFICATION-CHART.md § 33.1, no HorizontalPodAutoscaler and
   no `replicas`, with a long Deployment name's pods matched too, and what
   that section says fails rendering MUST; `minReplicas: null` MUST render a
   `minReplicaCount` of 1, and `replicaCount` or `maxReplicas` above
   `allocator.maxMembers` MUST fail rendering. A monitor's `params` MUST keep
   the names `010`, `no`, `null` and `1e3`.
18. Pod scheduling and metadata: `priorityClassName` MUST render on the pod;
   a `topologySpreadConstraints` entry without a `labelSelector` MUST render
   with one matching the Deployment's selector, and one with its own MUST
   keep it; `podLabels` and `podAnnotations` MUST render on the pod only, over
   `defaultLabels` and `defaultAnnotations`; a `podLabels` key the chart sets
   itself MUST fail rendering, and a `podAnnotations` `checksum/config` MUST
   be replaced by the chart's.
19. Debugging collectors: `server.debug` of `edit`, `full` and `dangerous`
   MUST render `--web.debug` with that level; the default and
   `off` MUST render no `--web.debug`; any other value MUST fail rendering,
   naming `server.debug`; and the flag in `extraArgs` MUST fail rendering,
   naming `server.debug`. The notes MUST warn of `dangerous`, and at `full`
   and by default not.
   Likewise `server.gzipLevel` of `0`, `9` and `"6"`
   MUST render `--web.gzip-level` with that level, the default MUST render
   none, `10`, `-1`, `1.5` and `"fast"` MUST fail rendering naming
   `server.gzipLevel`, and `--web.gzip-level` in `extraArgs` MUST fail
   rendering naming `server.gzipLevel`. Likewise `server.statusRefresh` of
   `off`, `5s`, `30s`, `1m30s`, `1h` and `24h` MUST render
   `--web.status-refresh` with that value, the default MUST render none,
   `4s`, `0s`, `0m0s`, `24h1s`, `25h`, `1.5s`, `500ms`, `30`, `never` and
   `OFF` MUST fail rendering naming `server.statusRefresh`, with the schema
   checked and with it skipped, and `--web.status-refresh` in `extraArgs`
   MUST fail rendering naming `server.statusRefresh`. In a values file, an
   unquoted `off`, which is `false` to YAML, MUST be `off` for
   `server.debug` and `server.statusRefresh`, and an unquoted `0` MUST be
   `0` for `server.configWatchInterval`, `server.probeTimeoutOffset`,
   `server.probeDefaultTimeout`, `allocator.settle`,
   `allocator.configWatchInterval` and `allocator.showGone`, while `true` and
   any other number MUST fail rendering naming the value.
20. Names, network policy, monitors and scheduling: releases `blue` and
   `green` MUST get objects of their own names, a release named after the
   chart the chart's name, and `fullnameOverride` its own; releases `123` and
   `1e3` MUST get names that begin with `pue-`, and a `fullnameOverride` of
   `123` MUST fail rendering with the Service or the allocator; the network policy
   alone MUST allow the `http` port in and leave egress open, and with egress
   rules add DNS unless `allowDNS` is false; a probe monitor MUST point at the
   Service's full name in the release's namespace or `namespaceOverride`, and
   MUST fail rendering without the Service, without a collector, or with a
   collector `config.data` does not define; the self monitor MUST render once,
   of `selfMetrics.type`, with another monitor or with the cluster serving the
   kind, and for a static-targets-only release; `server.configWatchInterval`
   of `1m30s` MUST render; `maxUnavailable: 0` MUST render as
   `0` with a warning in the notes; the pod MUST not mount a token on the
   default account.
21. Monitor structure: the rendered ServiceMonitors and PodMonitors MUST be
   parsed as YAML, not searched as text, and each MUST have a
   `spec.selector.matchLabels` mapping, with no mapping key anywhere holding a
   colon, for probe monitors of `type: service` and `type: pod` with and
   without `targetSelector` (the latter selecting
   `app.kubernetes.io/name: target`, the former its own labels), the static
   targets monitor of both types, and the self-metrics monitor of both types.
22. Monitor values: a monitor name that is not a DNS-1123 label (upper case,
   an underscore), two entries of one name, and an entry named `self` or
   `static-targets` MUST fail rendering; so MUST a monitor's `params.collector`,
   with a message pointing to the entry's `collector`, and its `params.target`;
   and a fractional or `us`/`ns` `interval` or `scrapeTimeout` on a probe
   monitor, `selfMetrics` or `staticTargets.monitor`, while `1m30s`, `1500ms`
   and `1d` MUST render.
23. The exporter credential on probe monitors: with `webAuth.enabled`, a probe
   monitor of either type without `auth` MUST render `basicAuth` naming the
   `webAuth` Secret and its `usernameKey` and `passwordKey`; one with its own
   bearer `auth` MUST keep that and render no `basicAuth`; without
   `webAuth` a probe monitor without `auth` MUST render none. CI MUST check
   the probe monitor itself, not any monitor, for the credential.
24. Unreachable pods: a `server.listenAddress` of `127.0.0.1:8080`,
   `localhost:8080` or `[::1]:8080` MUST fail rendering, and `[::]:9115`
   render; no chart message or document MUST offer a loopback address as an
   example; `service.type: ExternalName` and a `readinessProbe`
   `terminationGracePeriodSeconds` MUST fail rendering, while a
   `livenessProbe` one MUST render.
25. The README's Exporter authentication examples: each values block of the
   section MUST render as written, and the `config.yaml` it renders MUST load
   as the exporter loads it, the `webAuth` files standing in a directory of
   the test's own; an example that replaces `config.yaml` MUST therefore keep
   collectors in it, and one whose monitors name a collector MUST define it.
26. A dependency of another chart: a parent chart built in a directory of the
   test's own, naming the chart by its `file://` path with a `condition` of
   `prometheus-universal-exporter.enabled`, MUST render the chart's
   Deployment and ConfigMap with no values, with `global` values and with
   `enabled: true` and a value of the chart's under its name; the condition
   set false MUST render nothing of the chart; a misspelled value under the
   chart's name and an `enabled` that is not a boolean MUST still fail
   rendering. Without helm, the schema MUST still be checked to declare
   `global` as an object and `enabled` as a boolean, and `values.yaml` to set
   neither.
27. The Deployment strategy: the default MUST render `RollingUpdate` with
   `maxSurge: 1` and `maxUnavailable: 0`; `strategy.type: Recreate` alone MUST
   render `type: Recreate` and no `rollingUpdate`; a `rollingUpdate` set with
   `RollingUpdate` MUST be rendered as set.
28. Monitor credentials: an enabled `auth` of `type: bearer` and of
   `type: basic` MUST render complete selectors on monitors of both types,
   with the default keys, a key and `optional` of its own, the endpoint's
   relabelings still in place, and no `webAuth` credential beside it; an
   `auth` that is not enabled MUST render none and need neither `type` nor
   `secretName`; an enabled `auth` without a `type`, without a `secretName`
   or with an empty one MUST fail rendering on monitors of both types, by the
   values schema, and, with the schema skipped and `webAuth` enabled, by the
   templates, with a message naming the monitor and `auth.type` or
   `auth.secretName`. A monitor without a `name` MUST fail rendering, and
   neither monitor template MUST hold a fallback name.
29. Monitor ports and namespaces: a monitor without `port` MUST render the
   port `http` and no `namespaceSelector`, for both types; a `port` MUST be
   rendered as a string on the endpoint, one YAML would read as a boolean
   included; `namespaceSelector.matchNames` and `namespaceSelector.any` MUST
   be rendered under the monitor's `spec`, beside its `selector`; an empty
   `port`, a `port` that is a number, a `namespaceSelector` with another key
   and a `matchNames` entry that is empty MUST fail rendering. For both
   types the ports `http`, `grpc`, `metrics-2`, `a`, `9-a` and one of 15
   characters MUST render as given, as strings, and `9115` as a number and
   as a string, `Http`, `-http`, `http-`, `1-2`, `my_port`, a boolean, an
   empty one and one of 64 characters MUST be refused by the values schema,
   naming `monitors.0.port`; `a--b` and a name of 16 characters MUST be
   refused for `type: pod` and rendered for `type: service`, as one of 63
   MUST be. With the schema skipped the templates MUST refuse the same
   values, naming the monitor: a number, as a number or as a string, with a
   message saying that the port is a number and to name the port in the
   Services' `spec.ports` or the pods' `spec.containers[].ports`, anything
   else with the grammar of the type's port names; `grpc`, `metrics-2` and
   `a` MUST still render, a null `port` MUST render `http`, and the `port`
   of an entry that is not enabled MUST NOT fail rendering. A test MUST
   check that the chart README, the description of `port` in the values
   schema and this specification each say that the letter is the chart's
   own rule for a Service port, that Kubernetes allows such a port a name
   of digits alone and that a Service with one cannot be monitored through
   `port` until the port has a name with a letter; that none presents the
   letter as how a Service port is named; and that the schema's pattern
   still refuses `8080`, `9115` and `80-80` and takes `http`, `8080-tcp`
   and `9-a`.
30. Configuration files as given: files whose first line is indented, blank
   or starts with a tab, without a final line break, holding document
   markers, blank and whitespace-only lines and trailing spaces inside, or
   characters outside ASCII, and files named `123` and `true`, MUST be
   rendered under `data` with string keys and read back as the bytes given;
   files ending in two line breaks, a trailing space, a no-break space or a
   whitespace-only line, holding carriage returns, a control character, a delete character,
   a byte order mark, a next-line, line-separator or paragraph-separator
   character or bytes that are not UTF-8, an empty file and a file of one
   line break MUST be rendered under `binaryData` and decode to the bytes
   given. Each text file MUST also round-trip as the last file of the
   ConfigMap and as the first lines of the static target document. The
   `checksum/config` annotation MUST be the same for the same values and
   differ after a change to `config.yaml`, to a collector file, to its first
   line's indentation or its final line break, to a file under `binaryData`,
   after a file is added, and after the static target document is added or
   changed.
31. Scrape timings, the Ingress and mount paths: a `scrapeTimeout` longer
   than its `interval` MUST fail rendering, naming the monitor and both
   values, on a probe monitor of either type, in seconds against minutes,
   milliseconds, hours, days, weeks and years, on `selfMetrics` and on the
   static targets monitor; one equal to its interval in other units, one
   without an interval, and the timings of a disabled entry, of
   `selfMetrics` when disabled and of a static targets monitor that is not
   rendered MUST render. `ingress.enabled` MUST render an Ingress to the
   Service and, with `service.enabled: false`, fail rendering. `ingress.enabled`,
   and `service.type` `NodePort` and `LoadBalancer`, MUST fail rendering
   without `webAuth.enabled` and `exposure.allowWithoutWebAuth`, the message
   naming the setting, the open proxy, `webAuth` and the opt-out, and MUST
   render with either; a `ClusterIP` Service MUST render with neither. With
   `webAuth.enabled` each MUST fail rendering, naming the setting and
   `<webAuth.mountPath>/password`, when the chart's `config.yaml` has no
   `web`, a `web` that is not a mapping, `web.basic_auth` disabled, a
   password written in place, or a `password_file` elsewhere or at another
   `webAuth.mountPath`'s files; it MUST render when `password_file` is the
   mounted file, at the default or another mount path written with a trailing
   or doubled slash, with the opt-out, with `config.enabled: false`, with a
   `config.yaml` that is not YAML, and with nothing exposed.
   `webAuth.mountPath` or `targetAuth.mountPath` at the configuration
   directory, with or without a trailing slash, the two at one path, an
   `extraVolumeMounts` entry at either or at the configuration directory
   with a trailing slash on either side, and two entries at one path MUST
   fail rendering, naming what collides; the three at paths of their own,
   one nested in another, MUST render.
32. A budget of every replica: the notes MUST warn when `minAvailable` is 1
   with one replica, 2 or 3 with two, `50%` with one, `67%` with three and
   `100%` with three or with autoscaling, 3 with `autoscaling.maxReplicas` 3, and MUST NOT warn for 1 with two
   replicas, 0, `50%` with two, `66%` with three, 1 with autoscaling, 1 with
   no replicas, the default budget, `maxUnavailable: 1` or a budget that is
   not enabled.
33. Documentation in step with the code: the chart README's flag table and
   § 33.10's MUST name every flag the chart's Deployment renders and no
   other, and the README's one-shot sentence every exporter flag the chart
   does not render; the Python base image the chart README names MUST be
   the Dockerfile's `PYTHON_VERSION`; the version the README's dependency
   example pins MUST be the chart's; and the static target example in
   `values.yaml`'s comments MUST load and validate as the exporter loads a
   static target document, its one target holding its `request`, `labels`,
   `export_via_otlp` and `otlp`, with no commented line left after the
   `monitor` values.
34. The cases of `make helm-test` and CI: the Go tests above are skipped
   without helm, which neither `make helm-test` nor the chart steps of the CI
   workflow are, so each of the two MUST also render
   `strategy.type=Recreate` and find `type: Recreate` and no `rollingUpdate`;
   render a monitor of `type: service` and one of `type: pod` with
   `port: grpc` and `namespaceSelector.matchNames`, and find the port, the
   selector and the namespace; render `goGC.percent=400` and find
   `name: GOGC` and `value: "400"`, and render the default values and find
   no `GOGC`; render `replicaCount`, `server.probeMaxConcurrent` and
   `server.pythonMaxWorkers` of two million given with `--set-json` as
   `2000000`, `2e6` and `2000000.0`, and find `replicas: 2000000`, both
   flags written out and no `e+0`; render a further `config.data` file whose
   first line is indented, `testdata/chart/indented-first-line.yaml`, find
   that line indented in the ConfigMap and pass the render to the manifest
   check; and build the parent chart `testdata/chart/parent` with
   `helm dependency build`, render it with
   `prometheus-universal-exporter.enabled=true`, and find the dependency's
   Deployment and the replica count the parent's values give it; render a
   `probes` entry of static targets with `targetLabels` and find the `Probe`,
   its name, its prober's address and `/probe`, the `collector` parameter,
   the target and the label, and no `module`, and pass the render to the
   manifest check, and one of an `ingress` selector and find `ingress:`,
   the selector and no `staticConfig`. The parent
   MUST be built in a temporary copy of the two charts, so that neither the
   `charts` directory nor the `Chart.lock` helm writes reaches the working
   tree, and the build MUST need no network. Each of the two MUST fail when
   helm accepts a monitor's enabled `auth` without a `type`, a monitor's
   `port` of `"9115"`, a
   `selfMetrics.scrapeTimeout` longer than `selfMetrics.interval`,
   `ingress.enabled` with `service.enabled=false`, a `webAuth.mountPath` at
   the configuration directory written with a trailing slash, an
   `extraVolumeMounts` entry there written with one, `goGC.percent` `off` as
   a string with `goMemLimit.enabled=false`, `goGC.percent=0`,
   `goGC.percent=200` beside a `GOGC` entry in `env`, a `replicaCount` of
   2147483648, or a `probes` entry's `targetLabels` beside its `ingress`. A check of what a render
   holds MUST keep the render before reading it, so that helm failing fails
   the check rather than handing the reader nothing. A test MUST fail when
   either list lacks one of these checks. A test MUST also find no check in
   either list whose failure would fail nothing (§ 33.11), reading at least
   as many checks from each list as it has had, and with it a recipe line as
   a shell started without `-e` at the line it is written on, make's `@`,
   `+` and `-` off it, and a step as a shell started with `-e` unless its
   `shell:`, its job's or the workflow's default is a command without the
   flag, without the script (`{0}`) last, or with a word that GitHub's own
   command for bash and sh does not have, `-n` or `-c` among them. Each of
   these changes, made to a copy of the Makefile's or the
   workflow's text and never to the files, MUST be reported with the file
   and what is wrong: a `then` branch that lost its `exit 1`, that exits
   with 0, with 256, which a shell takes for 0, or that exits only when its
   message fails; a check followed by `|| exit 256` or by
   `|| { ...; exit 256; }`; a check followed by
   `|| true` or `|| :`; a recipe line that lost its `set -eu`, that turns it
   off again with `set +e`, that goes on after a check without it, or that
   starts with `-` or `@-`; `.IGNORE` in the Makefile; `continue-on-error`
   on a chart step or on its job; a chart step with `if: false` or with a
   `shell:` without `-e`; a condition joined to `&& false` or followed by
   another command; a render piped into a condition, piped into `cat`, or
   kept from `helm ... || true`; a render read with `grep -qv` or with an
   empty pattern; an `if` piped into another command; a refusal written
   behind `!`; a rejection replaced by `if false`, a case rendering another
   value and a pattern weakened in one list only; an `exit 0`, a `return` or
   an `exec` before the checks of a block, and a `continue` or a `break`
   before the check of a loop; the checks of a block wrapped in `if false`, in
   an `if` on a variable, in the `else` of `if true`, in a `while`, or in a
   loop over nothing or over a variable; a check moved into the `then` branch
   of a refusal or behind `true ||`; a refusal behind `false &&`, or whose
   `exit 1` is inside an `if false`; a `trap` that exits with 0 on `EXIT` or
   on `ERR`, and the clean-up trap with an `exit 0` added; `helm` or `python3`
   made a function and `grep` an alias; a `PATH` set in a block or in the
   Makefile; `hash -p` naming another program as `helm`; a file of commands
   read in; the checks of a block made the lines of a here-document, which
   the shell runs none of; `set +e` before a step's last check, and `set -n`; a check
   followed by `|| exit 0`, by `|| { ...; }` with no exit or with `exit 0`, or
   by `|| { ...; exit 1; } | cat`; an `if` on the job; a `chart` filter that
   no longer names `charts/**`; a `shell:` without `-e` as the workflow's or
   the job's default, and `bash -n -e {0}` on a step; and in the Makefile a
   `SHELL` that is not a shell, `MAKEFLAGS`, and a second rule, or a variable
   of its own, for `helm-test`. Edits that take nothing from a check MUST be
   made the same way, and each MUST either leave the test with no finding — a
   comment or a line of progress, two refusals in the other order, a refusal
   in a loop over values, a helm command continued onto another line,
   `set -euo pipefail`, `printf '%s\n' "$out"` for `echo "$out"` in one list
   or in both, `"${out}"`, `exit 2`, a check followed by `|| exit 1` or by
   `|| { echo "..." >&2; exit 1; }` on one line or on several, a blank line,
   another message, a render kept without quotes or in a variable of another
   name, the chart's path in a variable, `test -n "$out"`, `&>/dev/null`, and
   an `if` with no check and no `exit` in it — or be refused by a finding that
   names the way it is written and what to write instead: `grep -c`,
   `grep -qF` and `grep -q -e`, `[[ "$out" == *X* ]]`, a here-string, a render
   written to a file and the file read, a kept render printed as `printf`'s
   format, a refusal behind `!`, a variable renamed where the render is kept
   and not where it is read, and `--debug` on a refusal the Go tests make too,
   whose finding MUST show the check that is wanted beside the one that is
   made. No such edit MAY be called a check that can never fail. Both readers
   of the lists MUST take the same ways of writing a check: each of the
   accepted ones MUST be read as the same list of checks as the plain
   script's, with as many checks weighed. The parent chart MUST hold a
   `Chart.yaml` and a `values.yaml` and nothing else, name the chart as its
   one dependency by a relative `file://` path that reaches it, at the
   chart's version and with the condition
   `prometheus-universal-exporter.enabled`, and set `global` values and the
   chart's `replicaCount` but not the condition; the indented file MUST keep
   an indented first line and a later line that is not indented, and MUST be
   rendered and read back as given; tests MUST check both, the renders
   whenever helm is on the PATH.
35. The garbage collector's target: the default, an empty and a null
   `goGC.percent` MUST render no `GOGC` and no `env`, the same text as a
   render without the value, and `goGC.percent=400` MUST differ from it by
   the exporter container's `env` alone. `400`, as a number, from a values
   file and as a string, `1` and `10000` MUST render `GOGC` once in the
   whole render, on the exporter container, as a quoted string; with `env`
   and `envFrom` set it MUST come first in `env`, the entries of `env` after
   it in their order and `envFrom` after `env`. `off` MUST render with the
   default values, quoted in a values file, with another ratio and memory
   limit, and with `goMemLimit` off or no memory limit beside a
   `GOMEMLIMIT` entry in `env` holding a value or a `valueFrom`; a number
   MUST render without a memory limit
   and with `goMemLimit` off; a `GOGC` entry in `env` with no `goGC.percent`
   MUST render as given. `0`, `-1`, `10001`, `1.5` as a string and as a
   number, `fast`, the strings `0`, `10001` and `0400`, `400%`, `true`, an
   unquoted `off` in a values file and another key under `goGC` MUST be
   refused by the values schema, naming `goGC.percent` or the key. A number
   or `off` beside a `GOGC` entry in `env`, with a value or a `valueFrom`,
   MUST fail rendering naming both; `off` with `goMemLimit.enabled: false`,
   without `resources.limits.memory`, `resources.limits` or `resources`,
   with neither, with `GOMEMLIMIT=off` in `env`, and with `goMemLimit` off
   beside an empty `GOMEMLIMIT` entry MUST fail rendering naming
   `goGC.percent` and what leaves the limit out, and with
   `goMemLimit.ratio=0` by the ratio's own rule. With the schema skipped,
   `0`, `-1`, `10001`, `1.5`, `fast`, `0400`, `false` and `true` MUST fail
   rendering with the templates' own message, and `400`, `"400"`, `"off"`,
   an empty string and null MUST render. Without helm, `values.yaml` MUST
   still be checked to default `goGC.percent` to empty, the Deployment to
   take `GOGC` from the helper that checks it, and the schema to take an
   integer from 1 to 10000, a string or null, refuse another key, and hold
   the pattern the helper checks with an alternative for the empty string.
36. Whole numbers (§ 33.10): written `2000000`, `2e6` and `2000000.0` in a
   values file, and as `1000000`, `1000680000` and `2147483647`, a number
   MUST render written out in `replicas`, both count flags,
   `terminationGracePeriodSeconds` and the budget's `minAvailable`, and in
   the HorizontalPodAutoscaler's `minReplicas`, `maxReplicas` and both
   `averageUtilization` targets and the budget's `maxUnavailable`; the same
   renders MUST hold a pod and a container `runAsUser`, an `fsGroup`, a
   probe's `periodSeconds`, a CPU limit and a relabeling's `modulus` of that
   number written out, and no number with an exponent. `service.port`
   written `9.115e3` MUST render `9115` in the Service, the Ingress and the
   monitors' address. The values schema MUST refuse, for its maximum and
   naming the value, a `replicaCount` and a grace period of 2147483648, an
   `autoscaling.maxReplicas` of `3e9` and a count flag of `1e30`, and MUST
   refuse a `replicaCount` of `2000000.5` and a count flag given as the
   strings `"2147483648"`, `"99999999999999999999"` and `"010"`; count flags
   of `"2147483647"` and `"0"` MUST render as written. With the schema
   skipped the templates MUST refuse, naming the value, the number and the
   range: a `replicaCount` of `1.5`, `2000000.5`, `2147483648`, `3e9`,
   `1e30`, `100000000000000000000`, `-1` and a word; a grace period of
   `2000000.5` and `1e30`; a `service.port` of `2000000` and `65536`;
   `autoscaling.minReplicas: 0` and a utilization target of `3000000000`; a
   budget's `minAvailable: 1.5`; and count flags of `3000000000`, `1e30`,
   `1.5`, `"2147483648"` and `"010"`; a monitor's `port` of `2000000` and a
   `goGC.percent` of `2000000` MUST be named written out; and every number
   at 2147483647 MUST render as with the schema. A grace period of 1000000
   seconds too short for the shutdown MUST be refused naming it written out,
   and the notes MUST warn for a `minAvailable` of `2000000` and of `2e6`
   that is every replica. A chart of the helpers alone MUST print every
   whole number of a table below a million — each within a thousand of
   zero, the powers of ten and their neighbours, and generated ones, as a
   values file and as `--set` give them — as a template prints it by itself,
   so that no render of such a number changed. Without helm, each whole
   number's template MUST still be checked to render it through the helper
   with the range the schema holds, the schema's pattern for the count flags
   to be the templates' with an alternative for the empty string and to take
   exactly the strings of digits of 2147483647 or less with no zero before
   another digit, and no integer of the schema to be without a maximum.
37. Bounds of what Kubernetes takes (§ 33.1, § 33.10): the values schema
   MUST refuse, naming the value, each probe timing of `1e30` and of
   2147483648, a liveness `successThreshold` of 2, a fraction, and a rolling
   update's `maxSurge` and `maxUnavailable` of 2147483648, `-1`, `2.5`, the
   strings `"3"` and `"010%"`, and a `maxUnavailable` of `"101%"`; it MUST
   take each timing at 2147483647, a readiness `successThreshold` of 3, a
   `maxSurge` of `"200%"` and a `maxUnavailable` of `"100%"`, rendered as
   written. A budget's `minAvailable` or `maxUnavailable` given as the
   string `"3000000000"`, `"2147483648"`, `"010"`, `"00"`, `"200%"`,
   `"101%"`, `"050%"`, `"-1"`, `"1.5"`, `"1e3"`, `"1 "` or `""` MUST be
   refused by the schema naming the value and, with it skipped, by the
   templates' message naming the key; `"2147483647"`, `"0"`, `"0%"` and
   `"100%"` MUST render bare. The schema's pattern for the budget's strings
   MUST be the templates', and MUST take exactly the strings of digits of
   2147483647 or less with no zero before another digit and the percentages
   from `0%` to `100%` written the same way. `goMemLimit.ratio` written
   `1`, `1.0` and `0.9999999` MUST render as written, and `0`, `1.5` and the
   string `"1e-5"` MUST be refused by the schema and, with it skipped, by
   the templates; a chart of the helpers alone MUST render every ratio from
   0.1 to 1 of a table that a template printed without an exponent as it
   printed it.
38. Floors of what makes sense (§ 33.1, § 33.10): `goMemLimit.ratio` written
   `0.1`, `0.10000001`, the string `".1"` and `1` MUST render as written, and
   `0.1000` as `0.1`; `0.0999999`, `0.0001`, `1e-5`, `0.00001`, `1e-9`,
   `1.5e-7`, `1e-300` and the string `"0.05"` MUST be refused by the schema
   naming `goMemLimit.ratio` and, with it skipped, by the templates' message
   saying the floor, the value written out with no exponent. A rolling update
   whose rendered `maxSurge` and `maxUnavailable` are both 0, as `0` or `0%`
   in either, MUST be refused by the schema at `strategy` and, with it
   skipped, by the templates' message naming both keys; one of them left out,
   which Kubernetes defaults to 25%, one of them 1 or `1%`, and both 0 with
   `strategy.type: Recreate`, which renders no `rollingUpdate`, MUST render.
   The repository's own schema validator MUST give helm's verdict on each.
39. Mounts below a read-only volume (§ 33.10a): an `extraVolumeMounts`
   directory and a `subPath` file inside the configuration directory,
   `webAuth.mountPath` and `targetAuth.mountPath` inside it, each credential's
   inside the other's, `webAuth.mountPath` of `/etc`, above the
   configuration directory, and an `extraVolumeMounts` entry inside either
   credential's directory MUST fail rendering, by the values schema naming
   the value where it is refused there, and with the schema skipped by the
   templates' message naming the value, the directory and where to mount
   instead; a path written with doubled and dotted segments, and one whose
   `..` stays inside, MUST be refused as its cleaned path is. A path beside
   the configuration directory, one that climbs out of it again, the
   credentials beside each other below an `emptyDir` of the values' own, and
   credentials that are not enabled at paths inside the configuration
   directory or with a mount inside theirs MUST render, with the schema and
   without. A chart of the helpers alone MUST run the check as it was and as
   it is over a generated table of thousands of credential and extra mount
   paths — at, inside, above and beside the configuration directory and the
   credentials, with trailing slashes, doubled and dotted segments — and the
   new check MUST refuse with the old one's message where the old one
   refused, refuse exactly the cases Go's `path.Clean` finds below a
   read-only volume where it rendered, and render every other. Over
   generated paths, every path the schema's pattern refuses MUST be, cleaned,
   inside the configuration directory, every plain path inside it MUST be
   refused, the directory itself, with trailing slashes, MUST NOT be, the
   pattern MUST be the same for the five values, and the repository's own
   validator MUST refuse a credential's path inside it only while enabled.
40. Probe monitor timings: a monitor of either type without `interval` and
   `scrapeTimeout` MUST render neither, no `null` anywhere, its `params`
   right after its `path`; one with only `interval` or only `scrapeTimeout`
   MUST render that one alone, a `scrapeTimeout` of `5m` without an interval
   still rendering; and one with both MUST render both as written.
41. SSH credentials (§ 42.6): the default values, and `sshAuth` disabled with
   its keys filled in, MUST render byte for byte what the chart renders
   without the block, with no `ssh-auth` volume and no known hosts
   ConfigMap. Enabled, a private key with its passphrase and inline lines, a
   password with known hosts from the Secret at a `mountPath` with a
   trailing slash, and a key and a password with inline lines lacking a
   final newline MUST each render the `ssh-auth` mount read-only at
   `mountPath` and one projected volume of `defaultMode` 0400 whose Secret
   source names exactly the keys set under their file names, a ConfigMap
   source and the `-ssh-known-hosts` ConfigMap holding the lines as given
   only with inline lines, and the pod's `fsGroup` 65532. No `secretName`,
   no credential, a passphrase without a key, no known hosts, known hosts
   from both, and inline lines of comments, short lines or blanks alone
   MUST each be refused by the values schema at the value it names and,
   with the schema skipped, by the templates' message. A chart of the
   `validateSSHAuth` helper alone MUST run it over every combination of the
   block's keys — empty, set and blanks, inline lines with an entry, of
   comments, short lines, blanks, tabs and carriage returns — reaching all
   six refusals and none, and the repository's schema validator MUST take
   exactly the blocks the helper takes, helm's own validator agreeing on
   one block of each outcome; the schema's entry pattern MUST be the
   helper's. `checksum/config` MUST be the same for the same lines, differ
   for another key, an added line, a removed final newline and a carriage
   return, and with known hosts from the Secret equal the default values'.
   `sshAuth.mountPath` at the configuration directory, at `webAuth.mountPath`
   or at an `extraVolumeMounts` entry's MUST fail rendering naming both; and
   inside the configuration directory, inside `webAuth.mountPath`,
   `targetAuth.mountPath` inside it, `/etc` above the configuration
   directory and an `extraVolumeMounts` `subPath` file inside it MUST fail
   as item 39 says, naming a read-only projected volume, while `sshAuth`
   beside the other credentials, and not enabled inside the configuration
   directory or with a mount inside its path, MUST render. The chart
   README's SSH file collectors section MUST show two `sshAuth` examples,
   each rendering, with its collector configuration, a volume holding
   `private_key` and `known_hosts`, and a collector naming both files.
42. ConfigMap keys of `config.data` (§ 33.2): keys with a `/`, a space, a
   colon, a letter outside ASCII, `.`, `..` and 254 characters MUST each be
   refused by the values schema, naming the key, and, with the schema
   skipped, by the templates' message naming the key, what a key may hold
   and that the configuration directory is flat; one with a `/` MUST be
   refused so with `config.enabled: false` too. Keys of digits only,
   starting with `-` or `_`, of three dots and of 253 characters MUST
   render, with the schema and without.
43. The static target directory (§ 33.2): with `collector_files: ["*.yaml"]`
   in `config.yaml`, a further collector file and static targets enabled,
   the rendered ConfigMaps laid out at the Deployment's mount paths MUST
   hold `--static-targets.file` outside the directory of `--config.file`,
   and MUST load as the exporter loads them at startup: the configuration
   with its own collector and the collector file's, and the static target
   document, checked against it. An `extraVolumeMounts` entry at
   `/etc/prometheus-universal-exporter-static-targets` written with a
   trailing slash, `webAuth.mountPath` at it, an `extraVolumeMounts` `subPath` file inside
   it and `targetAuth.mountPath` inside it MUST fail rendering naming the
   static target directory while static targets are enabled, and render
   while they are not. With `config.enabled: false` the static target
   document MUST be the one file of the ConfigMaps rendered, and static
   targets without `staticTargets.data` MUST fail rendering.
44. SQL credentials (§ 42.6): the default values, and `sqlAuth` disabled with
   its keys filled in, MUST render byte for byte what the chart renders
   without the block, with no `sql-auth` volume. Enabled, a password, a
   private key, a CA bundle at a `mountPath` with a trailing slash, a
   client certificate and key, and
   every key at once MUST each render the `sql-auth` mount read-only at
   `mountPath` and one Secret volume of `defaultMode` 0400 naming exactly
   the keys set under their file names, and the pod's `fsGroup` 65532. No
   `secretName`, no key, a client certificate without its key and a key
   without its certificate MUST each be refused by the values schema at the
   value it names and, with the schema skipped, by the templates' message;
   a `passphraseKey` MUST be refused by the values schema as a key the block
   does not have and, with the schema skipped, by the templates, whether the
   block is enabled or not. A chart of
   the `validateSQLAuth` helper alone MUST run it over every combination of
   the block's keys — empty, set and blanks — reaching all four refusals
   and none, and the repository's schema validator MUST take exactly the
   blocks the helper takes, helm's own validator agreeing on one block of
   each outcome. `sqlAuth.mountPath` at the configuration directory, at the
   static target directory, at `targetAuth.mountPath`, `webAuth.mountPath`
   or `sshAuth.mountPath`, or at an `extraVolumeMounts` entry's MUST fail
   rendering naming both; inside the configuration directory, inside
   `sshAuth.mountPath`, `webAuth.mountPath` inside it, `/etc` above the
   configuration directory and an `extraVolumeMounts` `subPath` file inside
   it MUST fail as item 39 says, naming a read-only Secret volume; and
   `sqlAuth` beside every other mount, and not enabled inside the
   configuration directory or with a mount inside its path, MUST render,
   with the schema and without. The schema's pattern for a `mountPath`
   inside the configuration directory MUST be the other credentials', and
   refuse it only while enabled. The chart README's SQL collectors section
   MUST show two `sqlAuth` examples, a collector whose `sql` request names
   the mounted `password_file` and `tls.ca_file` and which the exporter's
   `config.Load` loads as written, a further database's
   Secret through `extraVolumes` and an egress rule; the password example
   with its collector MUST render a volume holding `password` and `ca.crt`,
   the Snowflake example one holding `private_key` alone, and all
   of them together the further Secret's volume of mode 0400 beside it and
   a NetworkPolicy allowing egress to port 5432.

45. The target allocator (§ 33.10c):

   - The chart with `allocator.enabled` renders the allocator's Deployment of
     `allocator.replicas` pods running `/bin/pue-allocator` from the exporter's
     image with `--web.listen-address=:9116`, `--config.file`,
     `--static-targets.file`, `--probe-targets.file`, `--log.level`,
     `--members.settle` and `--members.max`, mounting the configuration ConfigMap and its own static target
     and probe target ConfigMaps (the probe jobs under `probe_jobs` as given); a
     headless Service on port `http`, 9116; a PodDisruptionBudget of
     `maxUnavailable: 1`; and a NetworkPolicy admitting the exporter's pods and,
     by default, the Prometheus Operator's Prometheus pods.
   - The exporter pods in allocator mode get `--allocator.url` naming the
     allocator's Service, `--allocator.cache-dir`, `--allocator.member=$(POD_NAME)`
     and `--allocator.advertise=$(POD_IP):<port>` from the downward API, a cache
     `emptyDir`, and neither `--config.file`, `--static-targets.file` nor the
     configuration ConfigMap; the credential Secrets stay mounted.
   - No selector of the exporter's (its Service, the self-metrics and static
     targets monitors) selects the allocator's pods, and the allocator's Service
     is not selected by the self-metrics monitor.
   - Each probe job renders a ScrapeConfig whose `httpSDConfigs` URL is the
     job's `/v1/sd/<job>` on the allocator's Service, refreshed every 30s, with
     the interval, timeout and labels given and no relabelings, metrics path or
     parameters; it presents the token as Bearer credentials, the exporter
     gets `--allocator.token-file` and the allocator `--web.token-file`, from
     the Secret `allocator.tokenSecret` names or, without a name, the
     `<fullname>-allocator-token` the chart generates with a random token,
     a new one at each `helm template`, and none with a name; with `webAuth.enabled` it presents the exporter's Basic
     Auth. No probe job, or `scrapeConfig.enabled: false`, renders none.
   - In allocator mode the exporter is a Deployment, which the
     HorizontalPodAutoscaler scales, with no StatefulSet and no Service beside
     the exporter's and the allocator's; the values schema refuses an
     `allocator.cache` key.
   - In allocator mode a configuration change rolls the allocator's pods and not
     the exporter's; a static target change rolls the allocator's; without the
     allocator a configuration change still rolls the exporter's pods.
   - With static targets at the allocator the static targets monitor is
     rendered, and with `networkPolicy.egress` rules the exporter's NetworkPolicy
     admits egress to the allocator's pods on port 9116.
   - The chart refuses, with the values schema and with the schema skipped, the
     allocator beside `staticTargets.enabled` or an enabled `monitors` entry,
     a probe job of an unknown or no collector, a probe job name that is no
     DNS-1123 label or is used twice, `allocator.replicas` 0,
     `allocator.maxMembers` 0, an `allocator.balanceFactor` below 1, above
     10, of four decimals or a word, a `settle` that is no duration or, with the
     template, over `1h`, `2h` and `99999999h` included, an unknown log
     level, an `env` entry `POD_IP`, an `--allocator.*` flag in `extraArgs`,
     `staticTargets.monitor.targets` beside the allocator, a mount over the
     cache or token directory, and a ScrapeConfig timeout longer than its
     interval.
   - With a discovery source, of a probe job or of a `discovered_targets`
     entry, the allocator's Deployment has 2 replicas, or `allocator.replicas`,
     3 and 1 included, `maxSurge` 1 and `maxUnavailable` 0, or 0 and 1 with 3
     replicas; its arguments end with
     `--peers=<fullname>-allocator.monitoring.svc:9116`, `--peers.count` with
     the replicas and `--peers.self=$(POD_IP)`, its first environment variable is `POD_IP` from
     `status.podIP`, its NetworkPolicy admits the allocator's own pods and its
     disruption budget stays `maxUnavailable: 1`; without discovery the
     allocator has 2 replicas and no `--peers`, no `env` and no rule for its
     own pods.
   - With a discovery source the allocator's arguments end with
     `--peers=<fullname>-allocator.<namespace>.svc:<port>`,
     `--peers.count=2` and `--peers.self=$(POD_IP)`.
   - With a discovery source the peers' timings render their flags after
     `--peers.self` when set and nothing when empty or null, and the allocator
     pods' `terminationGracePeriodSeconds` is 30 by default, 36 for a `20s`
     interval and a `500ms` timeout and 135 for `1m` and `59.5s`, and is not
     rendered without a discovery source; a preStop sleep is rendered as the
     exporter's and the allocator's `lifecycle.preStop` and raises the grace
     period, the exporter's to 40 for 10 seconds and the allocator's to 35 for
     20 without discovery and 38 with it, 30 for 5 with it, an `exec` or
     `httpGet` hook raising neither, and
     `allocator.terminationGracePeriodSeconds` renders 60 without discovery and
     120 with it; a grace period below its need, the sleep counted, fails
     naming both, and a `tcpSocket`, two handlers, none, an empty command, an
     `httpGet` of no port, and a sleep that is negative, fractional or of no
     seconds fail at either key, by the schema and with it skipped; each set
     without a discovery source, or outside the allocator's bounds, fails
     rendering, with the values schema and with it skipped.
   - `allocator.heartbeatInterval` renders `--members.heartbeat-interval` with its
     value and nothing when empty; the Deployment's `minReadySeconds` is
     `max(settle, 2m)` plus `heartbeatInterval`, each rounded up, 130 with both
     empty, 150 with `30s`, 122 with `settle: 0s` and `1.5s`, 310 with `settle:
     5m`, 3610 with `settle: 1h`, the bound, and 130 with an integer `0` of
     `settle` and the values schema skipped, which renders `--members.settle=0`; a
     `heartbeatInterval` that is no duration fails with the values schema and
     with it skipped, and one under `1s` or over `2m` with the template; `make
     helm-test` renders `30s`, with `minReadySeconds: 150`, and refuses `3m`.
   - `allocator.configWatchInterval` renders `--config.watch-interval` and
     `allocator.discoveryRefreshInterval` `--discovery.refresh-interval` with
     their values, `0s` included for the first, `24h` and `1440m` included, an
     integer `0` of the first with the values schema skipped as
     `--config.watch-interval=0`, and nothing when empty; a value of either
     that is no duration, the integer `30` included, fails with the values
     schema and with it skipped, a `discoveryRefreshInterval` under `1s`, `0s`
     and the integer `0` included, and either over `24h`, `24h0m1s`, `1441m`
     and `99999999h`, which no Go duration holds, with the template.
   - The allocator's Role allows only `list` on EndpointSlices.
   - Every example query of an allocator metric in `docs/*.md` and the chart
     README, and every prometheus-adapter rule over one, takes the `max` of the
     allocator instances' series.
   - The chart's renders without the allocator are unchanged: `make helm-test`
     and the CI chart steps also render allocator mode and reject the allocator
     beside static targets and a probe monitor beside the allocator.
46. Python idle workers (§ 33.1): the default renders neither
    `--python.max-idle-workers` nor `--python.idle-timeout`;
    `server.pythonMaxIdleWorkers: 0` renders `"--python.max-idle-workers=0"`
    and `3` renders `=3`, `server.pythonIdleTimeout: 5m` renders
    `"--python.idle-timeout=5m"` and `1s` renders `=1s`.
    `server.pythonIdleTimeout` of `0s`, `500ms` and `ten` fail rendering, `0s`
    with the schema skipped too, naming the value;
    `server.pythonMaxIdleWorkers` of `-1`, `1.5` and `"010"` fail, the last
    with the schema skipped saying that 0 keeps no worker idle; and `extraArgs`
    entries of either flag fail naming the value to set instead. The
    whole-number tests hold `server.pythonMaxIdleWorkers` to the count range
    and pattern, and render it written as `2e6`, as the other count flags.
47. Probes (§ 33.6a):
   - The default values and `probes: []` render no `Probe`, and `values.yaml`
     defaults `probes` to `[]`.
   - An entry with static targets renders a `Probe` named `<fullname>-<name>`
     in `namespaceOverride`, with the default and the entry's labels and the
     entry's annotations, its prober the Service's address, `http` and
     `/probe`, `spec.params` holding `collector` and the entry's `params` (a
     value `true` rendered as a string), the targets as `staticConfig.static`
     with `targetLabels` and `relabelingConfigs`, its `interval`,
     `scrapeTimeout`, `jobName` and `metricRelabelings`, no `spec.module`, no
     credential without `webAuth` and no `ingress`, beside the self-metrics
     monitor; an entry without the optional values renders none of them.
   - An entry with `ingress` renders its selector, `namespaceSelector` and
     `relabelingConfigs` under `spec.targets.ingress` and no static config, and
     `selector: {}` as the empty mapping.
   - With `webAuth.enabled` a `Probe` without `auth` presents the `webAuth`
     Secret and its keys as `basicAuth`, and one with its own bearer or basic
     `auth` that alone; without `webAuth`, none.
   - Rendering fails for an entry with neither `targets` nor `ingress`, an
     empty `ingress`, both, an `ingress` without `selector`, `targetLabels`
     beside `ingress` (the message pointing to `relabelings`), no collector, a
     collector `config.data` does not define, no name, a name in upper case or
     with `_`, two entries of one name, `params.collector`, `params.target`, a
     `scrapeTimeout` over the `interval`, an `auth` without a Secret or a type,
     `service.enabled: false`, and `allocator.enabled`, each with a message
     naming the entry, also with the schema skipped; the schema refuses an
     unknown key such as `module`, an empty target, an empty `params` list, a
     fractional `interval` and an unknown `namespaceSelector` key; and a valid
     entry renders.
   - The chart README's Uptime probes values render the `Probe` the section
     shows, and their configuration loads.

12. `extraArgs`, `extraVolumes` and `extraVolumeMounts` set together, which MUST
   append the argument, the volume and the mount to the ones the chart renders
   and leave those unchanged. Further renderings MUST fail: an `extraArgs`
   entry naming a flag the chart manages, an `extraArgs` entry of `--dry-run`
   or of another one-shot flag such as `--print-schema`, an
   `extraArgs` entry that does not begin with `--`, and an `extraVolumeMounts`
   entry whose `mountPath` is one the chart already mounts. A rendering that succeeds for any of these is a
   test failure, since each produces a pod that starts and then behaves as
   though the values file said something it did not.

Every manifest a template renders MUST begin its own YAML document. A template
that renders more than one manifest, whether because it declares several or
because it wraps one in a range, MUST emit a `---` before each. `helm template`
and `helm lint` do not detect a missing separator — helm prints whatever the
template produced — so two manifests silently merge into a single document and
the chart only fails when it is applied.

Two checks MUST cover this, because neither alone is enough. A test in the Go
suite MUST verify statically that every manifest a template renders is preceded
by a separator, and the CI path filters MUST run that suite for changes under
`charts/`, since a chart-only change is exactly the change that would break it.
A CI step MUST additionally render the chart with monitors enabled and fail when
the number of manifests rendered exceeds the number of YAML documents the output
parses into.

Rendered manifests SHOULD be validated with `kubeconform`, `kubeval`, or equivalent.

Helm tests MUST verify that invalid combinations either fail rendering clearly or are rejected by chart validation.
