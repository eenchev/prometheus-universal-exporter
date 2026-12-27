# Discovery rules

Discovery rules make targets of what observers find. An **observer** lists
endpoints: the pods, ports, Services or nodes of a cluster, the records of a
DNS name, or the targets of a `file_sd` or `http_sd` answer. A **rule** reads
the endpoints of the observers it names, matches some of them, and makes a
target of each one it matches, with its fields filled into the target, the
labels and the parameters. It is the model of the OpenTelemetry Collector's
`receiver_creator` and its observers, for static targets and probe jobs.

The [target allocator](ALLOCATOR.md) reads observers of every kind and rules
in the static target file and the probe targets file. The exporter alone
reads `dns_sd` observers and the rules of its
[static target file](STATIC-TARGETS.md). A `discovered_targets` entry with
`discovery` keeps working beside the rules
([Discovering targets](ALLOCATOR.md#discovering-targets)).

## Contents

- [Building them in](#building-them-in)
- [Observers](#observers)
- [Endpoints](#endpoints)
- [Rules](#rules)
- [Annotations](#annotations)
- [Targets](#targets)
- [With the allocator](#with-the-allocator)
- [In the exporter alone](#in-the-exporter-alone)
- [Status and explanations](#status-and-explanations)
- [Metrics](#metrics)

## Building them in

The rules are opt-in, as the opt-in request types are. A build has them only
when it is made with the `discovery_rules` build tag:

```sh
make build DISCOVERY_RULES=1
docker build --build-arg DISCOVERY_RULES=1 .
go build -tags "$(sh tools/request-type-tags.sh '' '' '' discovery_rules)" ./cmd/pue-allocator
```

The published image and a build without the tag refuse `observers` and a
rule, an entry or probe job with any of `observers`, `match`, `when` and
`from_annotations`, and say which tag builds them in. The schemas in `configs/` are the
default build's; a binary built with the tag prints schemas with the rules'
keys (`--print-schema=static-targets`, `--print-schema=probe-targets`).

## Observers

`observers` is a top-level list of the static target file and of the probe
targets file. Each observer has a `name`, which the rules name it by, and
exactly one of `kubernetes`, `dns_sd`, `file_sd` and `http_sd`, with the keys
of a [discovery source](ALLOCATOR.md#sources) of that kind. `max_endpoints`
bounds an answer, as `max_targets` bounds a source's; the allocator's
`--discovery.max-targets` is its default, and 10000 the exporter's. An
observer that sets no `refresh_interval` is asked every 10 seconds, unless
the allocator's `--discovery.refresh-interval` sets the default of every
source, so a new endpoint makes its target within 10 seconds; its `timeout`
is then 10 seconds at most. An observer's
name is unique across both files, and an observer that no rule names is
refused.

A `kubernetes` observer takes `role`:

| Role | Lists | Endpoints |
| --- | --- | --- |
| `endpointslice` (the default) | EndpointSlices (`discovery.k8s.io`) | A `port` endpoint for each address at each port of each slice. |
| `pod` | Pods | A `pod` endpoint for each pod with an IP, and a `port` endpoint for each port its containers and its sidecars (init containers with `restartPolicy: Always`) declare. |
| `service` | Services | A `service` endpoint for each port of each Service, at `<name>.<namespace>.svc`. |
| `node` | Nodes | A `node` endpoint for each node, at its InternalIP and its kubelet's port. |

An observer lists and never watches, every `refresh_interval`. It takes
`namespaces`, `all_namespaces`, `label_selector`, `include_not_ready`,
`refresh_interval` and `timeout` as a source does, and no `port`: its
endpoints carry every port, and a rule matches the one it wants.
`address_type` is the `endpointslice` role's alone. A pod, an endpoint or a
node that is not ready is left out unless `include_not_ready` is true.

Each role needs `list` on its objects: pods, EndpointSlices or Services in
the namespaces it lists, and nodes, which are of no namespace, through a
ClusterRole. The chart grants each role its observers use, and no other:
the observers of `allocator.staticTargets.data`, and `allocator.observers`,
rendered in the probe targets file beside the probe jobs, whose rules
`allocator.probeJobs` may hold
([chart README](../charts/prometheus-universal-exporter/README.md#target-allocator)).

## Endpoints

An endpoint has a `type`, a `key` and the `observer` that found it, and
fields by path. A field the endpoint has no value for is absent, never
empty. An IPv6 host is in brackets in `address`.

| Type | Key | Fields |
| --- | --- | --- |
| `port` of the `pod` role | `<namespace>/<pod>/<uid>:<port>` | `address`, `host`, `port`, `port_name`, `protocol`, `namespace`, `pod.name`, `pod.uid`, `pod.phase`, `pod.ready`, `pod.labels`, `pod.annotations`, `container`, `node` |
| `pod` | `<namespace>/<pod>/<uid>` | `address` (the pod's IP), `host`, `namespace`, `pod.name`, `pod.uid`, `pod.phase`, `pod.ready`, `pod.labels`, `pod.annotations`, `pod.ports` (each declared port by name and by number), `node` |
| `port` of the `endpointslice` role | `<namespace>/<service>/<address>` | `address`, `host`, `port`, `port_name`, `protocol`, `namespace`, `service.name`, `pod.name`, `node`, `ready`, `slice.labels` |
| `service` | `<namespace>/<name>:<port>` | `address` (`<name>.<namespace>.svc:<port>`), `host`, `port`, `port_name`, `protocol`, `namespace`, `service.name`, `service.type`, `service.labels`, `service.annotations` |
| `node` | `<name>:<port>` | `address` (InternalIP and kubelet port), `host`, `port`, `node.name`, `node.labels`, `node.annotations` |
| `dns` | its address | `address`, `host`, `port`, `dns.name`, `dns.srv_target`, `dns.srv_port` |
| `group` (`file_sd`, `http_sd`) | its address | `address`, `host`, `port`, `labels` (the group's labels, `__meta_` ones too) |

`pod.labels`, `pod.annotations`, `pod.ports`, `slice.labels`,
`service.labels`, `service.annotations`, `node.labels`, `node.annotations`
and `labels` are maps: `pod.labels.app` is the pod's label `app`, and
`pod.labels.app.kubernetes.io/name` its label `app.kubernetes.io/name`.
`port` and `dns.srv_port` are numbers, and `ready` and `pod.ready` booleans,
to a `when` program; everything else is text.

A port served over TCP and UDP under one number, as DNS's 53 is, is two
endpoints, the UDP one's key ending in `/udp`, so a rule can match either by
its `port_name` or its `protocol`. A rule that matches both, and makes the
same target of them, makes one.

A pod made again under its name, as a StatefulSet's pod is, has a new UID,
so its endpoints and the targets made of them are new.

## Rules

A rule is a `discovered_targets` entry, or a probe job, with any of
`observers`, `match`, `when` and `from_annotations`. It has `observers`: the
observers whose endpoints it reads, in the order it reads them; and exactly
one of `match`, `when` and `from_annotations`. A rule is known by its name,
in its metrics and its explanation, so a probe job rule may not be named as
a rule of the static target file.

`match` maps field paths to what each must be: a value; `~` and an RE2
expression the whole value must match; or a list of these, any of which will
do. A mapping in place of a value matches keys below the path, so
`pod.labels: {app: web}` is `pod.labels.app: web`. `type`, `key` and
`observer` are the endpoint's own. An endpoint without a field never matches
it, whatever the value. A path no endpoint of the rule's observers has is
refused at load, and so is a regular expression that does not compile.

```yaml
match:
  type: port
  port_name: [metrics, http-metrics]
  namespace: "~prod-.*"
  pod.labels: {app.kubernetes.io/part-of: shop}
```

`when` is a [jq](METRICS.md) program run on the endpoint's document,
`{"type", "key", "observer"}` and the fields at their paths; the endpoint
matches when its first value is `true`. It is compiled at load. It may not
use `now`, `env`, `$ENV`, `input`, `inputs`, `$__loc__`, `debug`, `stderr`,
`input_filename`, `input_line_number`, a function of the clock or a date,
nor import a module, so that every allocator instance makes the same targets
of the same endpoints. A run is bounded to 100 ms and to values of 1 MiB; a
program that fails, or whose first value is neither a boolean nor null,
counts as the rule's error on that endpoint alone.

```yaml
when: '.pod.labels.tier == "db" and .port >= 9100 and .port < 9200'
```

`target_template` is the target, `{{endpoint.address}}` when left out.
`{{endpoint.<path>}}` stands for a field and `{{endpoint.<path>:-<default>}}`
for a field or a default. The values of `labels` and `params`, and the
strings of a static target's `request`, take the same placeholders; no other
key does, and a placeholder takes no filter. A placeholder without a default
whose field the endpoint lacks makes no target (`unfilled`). A template is
filled once: a field's value that holds `{{` is kept as it is, never read for
placeholders again.

`labels_from_endpoint: true` adds the labels `namespace`, `pod`, `container`,
`node` and `service` of the fields the endpoint has; the rule's own `labels`
win. `exclusive: true` takes the endpoints the rule matches from every rule
after it: the static target file's rules in file order, then the probe
targets file's. A later rule counts such an endpoint among its skips
(`exclusive`), and it is not listed as left out or warned of, since the
file asks for it. `max_targets` bounds the targets a rule makes,
`--discovery.max-targets` by default; the rest are skipped (`over_bound`).

The other keys are the static target's, or the probe job's, as written:
`collector`, `interval`, `params`, `labels`, `request` and the rest, and the
job's `params`, `labels`, `weight` and `shard_key`. `collector` names a
collector of the configuration, unless `from_annotations` names it.

Each rule is checked at load with a sample endpoint of each type its
observers find: `192.0.2.1:9100` for a port, a pod, a DNS record or a group,
and `svc.ns.svc:9100` for a service, with `sample` for every other field. The
target it makes must pass the checks of a written target, and the
`allowed_targets` and `denied_targets` of the configuration still apply to
each target made.

## Annotations

`from_annotations: {prefix, collectors}` makes a target of each pod or
Service whose annotations under `prefix` ask for one, as Prometheus's
`prometheus.io/scrape` convention has it:

| Annotation | Meaning |
| --- | --- |
| `<prefix>scrape: "true"` | Required: without it there is no target. |
| `<prefix>collector` | Required: one of the rule's `collectors`. |
| `<prefix>port` | A port of the endpoint, by name or number: required for a pod, one of the ports it declares; for a Service, the port to take, every port when left out. |
| `<prefix>interval` | The target's interval. |
| `<prefix>param.<name>` | The collector's parameter `<name>`. |
| `<prefix>path` | The path, of a collector of the `http` request type. |

The target is the endpoint's own host and port, `http://<host>:<port>` for an
`http` collector. Annotations never set a URL, a host, credentials or labels.
An annotation under the prefix of any other name, a collector not in the
list, a port the pod does not declare, or a path of another request type
makes no target, and is the rule's error on that endpoint. The allocator and
the exporter both take `from_annotations`.

```yaml
probe_jobs:
  - name: annotated
    observers: [pods]
    from_annotations:
      prefix: prometheus.io/
      collectors: [node_metrics, kubelet]
```

## Targets

A target is named `<rule>_` and its endpoint's key escaped: a letter or digit
as itself, `.` as `_`, and `:`, `-`, `[`, `]` and `/` as `_` and their byte
in hex, so `default/web-0/<uid>:9100` reads back. A key with other
characters, or a long one, is cut and followed by `_X` and 16 hex digits of
its SHA-256. A name a target of the file has, or another endpoint of the rule
took first, makes no target (`name_clash`). A changed field keeps the name; a
pod with a new UID is a new target.

A rule's targets change as its observers' answers do: a new endpoint makes a
target from the answer that has it, and an endpoint no longer found, or no
longer matched, takes its target away at once. Each target a rule makes or
no longer makes is logged; it is no reload. An observer that fails keeps its
last good answer. A reload that changes only the rules evaluates them again
with what the observers last found, without asking an observer.

## With the allocator

Only the leader asks the observers ([Instances with discovery](ALLOCATOR.md#instances-with-discovery)).
Its snapshot carries each observer's endpoints, each a document in key order
whose format has a version; an instance that takes a snapshot of another
version's format keeps what it holds, logs it once, and shows
`other_version` in its status. Every instance evaluates the rules itself, so
the same snapshot and files give byte-equal bundles, generations and
`/v1/sd` answers on every instance.

Allocation is as for any static target or probe: by name, with `shard_key`
and weights. `shard_key: endpoint` allocates by the endpoint's key without
its port, so every port of a pod goes to one replica; `shard_key: address`
by the endpoint's address. `weight_template` is filled as `target_template`
is; a value that is no number above 0 leaves the rule's `weight`, or the
file's `default_weight`.

The replicas' shares hold plain static targets: no observer, no rule key and
no placeholder, so an exporter of any version takes them. A probe job rule's
targets are served at `/v1/sd/<job>`, each with its own `__param_collector`
and `__param_<name>` of its annotations; credentials stay with the replicas.

```yaml
# allocator static target file
interval: 1m
observers:
  - name: pods
    kubernetes:
      role: pod
      namespaces: [shop]
discovered_targets:
  - name: shop
    observers: [pods]
    match:
      type: port
      port_name: metrics
      pod.labels: {app.kubernetes.io/part-of: shop}
    collector: node_metrics
    target_template: "http://{{endpoint.address}}"
    labels:
      team: "{{endpoint.pod.labels.team:-unowned}}"
    labels_from_endpoint: true
    shard_key: endpoint
    weight_template: "{{endpoint.pod.annotations.example.com/weight:-}}"
```

```yaml
# probe targets file
observers:
  - name: nodes
    kubernetes:
      role: node
probe_jobs:
  - name: kubelets
    observers: [nodes]
    match:
      node.labels: {node-role.kubernetes.io/worker: ""}
    collector: kubelet
    target_template: "https://{{endpoint.address}}/metrics"
    labels:
      zone: "{{endpoint.node.labels.topology.kubernetes.io/zone:-none}}"
```

## In the exporter alone

The exporter reads every kind of observer, the files relative to the static
target file, and rules of `match`, `when` or `from_annotations`, with
templates, `labels_from_endpoint`, `exclusive` and `max_targets`, and leaves
`shard_key` and `weight_template` out of the targets it makes. A
`kubernetes` observer lists the cluster the exporter runs in, with its pod's
service account, which needs `list` on its role's objects; the Helm chart
grants it from `staticTargets.data` (`staticTargets.rbac.create`).

```yaml
# exporter static target file
interval: 1m
observers:
  - name: nodes
    dns_sd:
      names: [_metrics._tcp.nodes.example.com]
  - name: pods
    kubernetes: {role: pod}
discovered_targets:
  - name: node
    observers: [nodes]
    match: {dns.srv_port: "9100"}
    collector: node_metrics
    target_template: "http://{{endpoint.address}}"
    labels:
      service: "{{endpoint.dns.name}}"
  - name: annotated
    observers: [pods]
    from_annotations: {prefix: prometheus.io/, collectors: [node_metrics]}
```

The exporter's [static target status page](ENDPOINTS.md#status-page) lists
its observers among its discovery sources, with what each lists, and its
rules, as the allocator's page does.

## Status and explanations

The allocator's status page and `/v1/status` list the rules under `rules`,
each with its file, its observers, the endpoints it matched, the targets it
made, those it skipped by reason, and its errors; its observers are among the
discovery sources, of kind `observer`, each naming and linking the rules
that read it (`read_by`, each rule with its `file`), and one whose endpoints
a follower kept over a snapshot of another format says so. Each rule links
its observers among the sources. A rule of the static target
file links its view, `/?rule=<name>` (`/v1/status?rule=<name>` as JSON): its
targets, the member that owns each, how they spread, and its observers, as an
entry's view shows an entry's ([A discovered_targets entry's targets](ALLOCATOR.md#a-discovered_targets-entrys-targets)),
and what it matched, skipped and failed on (`rule_status`); a probe job
rule links its job's view, which shows the same of it. What the rules and
the sources left out is listed under the discovery sources (`left_out`).
A form on a rule's view says, line by line, whether the rule matches an
endpoint and what it makes of it, or why not, in place
(`/?rule=<name>&endpoint=<key>`, or `/?job=<name>&endpoint=<key>`);
`GET /v1/status?rule=<name>&endpoint=<key>` answers the same as JSON:
`rule`, `endpoint` and `lines`. A rule the input files do not have is
answered `404`, and an empty `endpoint` `400`; the exporter's
`&format=json` answers the same way.

The exporter's landing page counts its rules among the discovered targets
and names a failing observer. Its [status page](STATIC-TARGETS.md#status-page) marks each
target a rule made with the rule, lists its observers among its discovery
sources, each with the rules that read it (`discovery_sources`, of `kind`
`observer`, with `read_by`), lists what the rules left
out, and lists its rules with the allocator's fields, each linking its
observers. A form under the rules explains a match in place
(`?rule=<name>&endpoint=<key>`), and with `&format=json` as JSON, as the
allocator's does.

What an explanation or a rule's error shows of an endpoint withholds the
value of a map key whose name reads as a credential, such as
`pod.annotations.example.com/db-password`, and masks what reads as a
credential in any other value, as the exporter masks them elsewhere.

## Metrics

| Allocator | Exporter | Type | Meaning |
| --- | --- | --- | --- |
| `pue_allocator_observer_endpoints{observer,type}` | `http_exporter_observer_endpoints{observer,type}` | gauge | Endpoints of each observer's last answer, by type. |
| `pue_allocator_observer_refreshes_total{observer,result}` | `http_exporter_observer_refreshes_total{observer,result}` | counter | Answers of each observer (`success`) and its failures (`failure`). |
| `pue_allocator_observer_last_success_timestamp_seconds{observer}` | `http_exporter_observer_last_success_timestamp_seconds{observer}` | gauge | When each observer last answered, in Unix seconds; `0` before it does. |
| `pue_allocator_rule_endpoints_matched{rule}` | `http_exporter_rule_endpoints_matched{rule}` | gauge | Endpoints each rule matched at its last evaluation. |
| `pue_allocator_rule_targets{rule}` | `http_exporter_rule_targets{rule}` | gauge | Targets each rule made. |
| `pue_allocator_rule_endpoints_skipped{rule,reason}` | `http_exporter_rule_endpoints_skipped{rule,reason}` | gauge | Endpoints each rule matched and made no target of, by `reason`: `unfilled`, `refused`, `over_bound`, `name_clash` or `exclusive`. |
| `pue_allocator_rule_errors_total{rule}` | `http_exporter_rule_errors_total{rule}` | counter | Endpoints each rule's `when` or `from_annotations` failed on, over every evaluation. |
