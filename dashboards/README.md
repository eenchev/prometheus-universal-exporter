# Grafana dashboards

Grafana dashboards of the exporter's [self-metrics](../docs/SELF-METRICS.md)
and of the [target allocator](../docs/ALLOCATOR.md)'s metrics. Each works
for one instance or many.

| File | What it shows |
| --- | --- |
| `exporter.json` | Every self-metric group of `web.self_metrics.groups` but the request types' own, a row a group. |
| `types/<type>.json` | One request type: the probes of its collectors and the type's own families, `groups.types.<type>`. |
| `allocator.json` | The target allocator: the member list, the allocation, the input files, the peers, the discovery sources, its resources (`go_` and `process_`) and its OTLP export, each a row of its groups ([Metrics](../docs/ALLOCATOR.md#metrics)). |

## Importing

Each file imports as it is. In Grafana, go to *Dashboards*, *New*,
*Import*, upload the file and pick a Prometheus data source. With
provisioning or the Grafana chart's dashboard sidecar, put the files in its
dashboards folder or in a ConfigMap with the sidecar's label. Every
dashboard takes its data source from the variable `datasource`, so nothing
in a file names a data source of yours.

The dashboards link to one another through the tag
`prometheus-universal-exporter`, under *Universal exporter* at the top.

## Variables

- `job` and `instance` pick the exporters, or the allocator instances, that
  the panels show: one, several or All. Prometheus gives these labels when
  it scrapes the self-metrics path or the allocator's `/metrics`.
- `collector` picks the collectors. On a request type's dashboard it lists
  only the collectors of that type.

A panel of a collector sums its series over the instances picked. A panel of
something each instance has alone, such as its reloads, its trips in flight
or its OTLP export, shows a series per instance. The allocator's instances
all report the same member list and allocation, so those panels take the
max of the instances rather than their sum; what each instance does alone,
its reloads, its peers and whether it leads, is shown by instance.

## Rows and self-metric groups

Each row of `exporter.json` shows the families of one self-metric group,
whose name ends the row's title, such as `· groups.details`
([Groups](../docs/SELF-METRICS.md#groups)). A group that is off publishes
nothing, so its row shows no data: collapse it with a click on its title,
or remove it from the dashboard. The rows of the groups that are off by
default (`details`, `python`, `histograms`, `answers`, `per_request`) and of
the integrations, which have series only while they are in use (OTLP, the
target allocator, discovery, secret stores and debug runs), start
collapsed, and a collapsed row runs no queries. A request type whose group
is off, `types: {sql: false}`, leaves its own dashboard without data in its
row of families.

With the `per_request` group on, every per-collector family is published a
second time per request, with an `http_method` label. Every panel of a
collector therefore reads the series without it, `http_method=""`, and the
per-request row reads those with it, `http_method!=""`, so that no probe is
counted twice.

## Keeping them up to date

The files are generated: their rows and panels are described in
`internal/exporter/dashboardspec_test.go`, and `make dashboards` writes them
from it. Do not edit a file by hand; a test fails when one differs from what
the generator writes. A new self-metric family, a new request type with
families of its own, or a new allocator metric needs a panel in the same
change as its docs: the tests find a panel for every family that
`docs/SELF-METRICS.md` and the allocator's docs list, and hold each row to
its group's families ([Development](../docs/DEVELOPMENT-TOOLS.md#dashboards)).
