# Grafana dashboards

Grafana dashboards of the exporter's [self-metrics](../docs/SELF-METRICS.md),
of the [target allocator](../docs/ALLOCATOR.md)'s metrics and of the Kafka
clusters that the Kafka example reads. Each works
for one instance or many.

| File | What it shows |
| --- | --- |
| `exporter.json` | Every self-metric group of `web.self_metrics.groups` but the request types' own, a row a group. |
| `types/<type>.json` | One request type: the probes of its collectors and the type's own families, `groups.types.<type>`. |
| `examples/kafka.json` | Kafka clusters as [`examples/kafka`](../examples/kafka/config.yaml) reads them, whole or in [shards](../docs/KAFKA.md#shards): brokers, topics, consumer groups and their lag. |
| `allocator.json` | The target allocator: the member list, the allocation, the input files, the peers, the discovery sources, its resources (`go_` and `process_`) and its OTLP export, each a row of its groups ([Metrics](../docs/ALLOCATOR.md#metrics)). |

## Importing

Each file imports as it is. In Grafana, go to *Dashboards*, *New*,
*Import*, upload the file and pick a Prometheus data source. With
provisioning or the Grafana chart's dashboard sidecar, put the files in its
dashboards folder or in a ConfigMap with the sidecar's label. They work in
Grafana 11.0 and newer. Every
dashboard takes its data source from the variable `datasource`, so nothing
in a file names a data source of yours.

The exporter's dashboards and the request types' link to one another under
*Universal exporter* at the top, which takes the variables and the time range
along: after picking a collector, pick All on another type's dashboard, whose
collectors are others. *Target allocator* leads to the allocator's
dashboard, and *Universal exporter* on that one back, with the data source
and the time range alone, since their jobs and instances differ.

## Variables

- `job` and `instance` pick the exporters, or the allocator instances, that
  the panels show: one, several or All. Prometheus gives these labels when
  it scrapes the self-metrics path or the allocator's `/metrics`.
- `collector` picks the collectors. On a request type's dashboard it lists
  only the collectors of that type, and All is those listed.

All of `job` and `instance` is the exporters, or the allocator instances,
listed, so the `go_` and `process_` series of other programs in the same
Prometheus stay out.

A panel of a collector sums its series over the instances picked. A panel of
something each instance has alone, such as its reloads, its trips in flight
or its OTLP export, shows a series per instance. Of the allocator's
instances only the leader publishes the members, the allocation and the
discovery
([Leader-only metrics](../docs/ALLOCATOR.md#leader-only-metrics)), so those
panels take the max of the instances, which reads on when another comes to
lead; with a follower alone picked they have none. What each instance does
alone, its reloads, its peers and whether it leads, is shown by instance.

## Kafka clusters

`examples/kafka.json` shows what the exporter reads of Kafka, not the exporter
itself, so its variables are the clusters, topics and consumer groups, not the
exporters. It needs a `cluster` label on each target, as
[the example's targets](../examples/kafka/static-targets.yaml) have, to tell
clusters apart: without it, two clusters' topics of one name read as one.

Every query takes the max of a series over the exporters that serve it, then
sums, such as

```promql
sum by (cluster, consumergroup) (max by (cluster, consumergroup, topic) (kafka_consumergroup_lag_sum))
```

so a [shard](../docs/KAFKA.md#shards) that moves from one exporter to another,
and is served by both for a scrape or two, is not counted twice, nor is a
cluster that two exporters read. A counter's or an offset's rate is taken
first and the max of the rates then. Write alerts the same way.

## Empty panels

A panel without data says why in place of Grafana's *No data*: which feature
no collector picked uses, which group is off and what turns it on, or that
there is nothing to show, as it should be. A panel whose lines stay at 0 has
data: what it counts has not happened.

## Rows and self-metric groups

Each row of `exporter.json` shows the families of one self-metric group,
whose name ends the row's title, such as `· groups.details`
([Groups](../docs/SELF-METRICS.md#groups)). A group that is off publishes
nothing, so its row is empty: collapse it with a click on its title,
or remove it from the dashboard. The rows of the groups that are off by
default (`details`, `python`, `histograms`, `answers`, `per_request`) and of
the integrations, which have series only while they are in use (OTLP, the
target allocator, discovery, secret stores and debug runs), start
collapsed, and a collapsed row runs no queries. A request type whose group
is off, `types: {sql: false}`, leaves its own dashboard without data: its
collectors are listed by the type's families. The rows of `allocator.json`
are the allocator's groups, such as `· allocator groups.peers`.

With the `per_request` group on, every per-collector family is published a
second time per request, with an `http_method` label. Every panel of a
collector therefore reads the series without it, `http_method=""`, and the
per-request row reads those with it, `http_method!=""`, so that no probe is
counted twice.

## Keeping them up to date

The files are generated: their rows and panels are described in
`internal/exporter/dashboardspec_test.go`, those of the Kafka clusters in
`dashboardkafka_test.go` beside it, and `make dashboards` writes them
from it. Do not edit a file by hand; a test fails when one differs from what
the generator writes. A new self-metric family, a new request type with
families of its own, or a new allocator metric needs a panel in the same
change as its docs: the tests find a panel for every family that
`docs/SELF-METRICS.md` and the allocator's docs list, and hold each row to
its group's families ([Development](../docs/DEVELOPMENT-TOOLS.md#dashboards)).
