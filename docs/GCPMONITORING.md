# Google Cloud Monitoring

The `gcpmonitoring` request type reads Google Cloud Monitoring's metrics
(formerly Stackdriver) over its v3 REST API, as
[stackdriver_exporter](https://github.com/prometheus-community/stackdriver_exporter)
does, with a difference that matters at scale: what it reads is a probe's
target, a project, a folder or an organization. So the
[Target Allocator](ALLOCATOR.md) spreads the projects over the exporter's
instances, each [static target](STATIC-TARGETS.md) is read at its own point
within its interval instead of all at once, and a scoping project is read
with one call per metric type for every project its metrics scope
monitors. A scoping project too large for one exporter is split into
[shards](#shards), which the exporters read together.

A collector names what to read: every metric type under a prefix, or one
type, each with a filter and a server-side aggregation. Its answer is a
JSON document of the series, or Prometheus text in stackdriver_exporter's
names, so its dashboards keep working. Or it asks
[PromQL queries](#promql-queries) of a project, which read every project its
metrics scope monitors and say themselves what they read and how its series
are combined.

The type is opt-in: the default build and the published image leave it out
(see [Building with gcpmonitoring](#building-with-gcpmonitoring)).

## Contents

- [Building with gcpmonitoring](#building-with-gcpmonitoring)
- [Credentials](#credentials)
- [A collector](#a-collector)
- [What a scrape reads](#what-a-scrape-reads)
- [The document](#the-document)
- [stackdriver_exporter's names](#stackdriver_exporters-names)
- [Regional scoping projects](#regional-scoping-projects)
- [Shards](#shards)
- [PromQL queries](#promql-queries)
- [The target](#the-target)
- [Static targets](#static-targets)
- [Spreading the load](#spreading-the-load)
- [Discovering the projects](#discovering-the-projects)
- [New metric types](#new-metric-types)
- [What it costs](#what-it-costs)
- [The page of its own](#the-page-of-its-own)
- [Limits](#limits)
- [Errors and self-metrics](#errors-and-self-metrics)
- [Limitations](#limitations)
- [Troubleshooting](#troubleshooting)
- [Specification](#specification)

## Building with gcpmonitoring

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=gcpmonitoring              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=gcpmonitoring -t exporter:gcpmonitoring .
go build -tags "$(sh tools/request-type-tags.sh '' '' gcpmonitoring)" .
```

The build tag is `request_type_gcpmonitoring`. A build without the type refuses a
configuration with a `gcpmonitoring` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it.
The type uses only Go's standard library and adds no dependency: no Google
library is linked. Its calls are made as an [`http`](REQUESTS.md) request
is made, and its tokens come from the code the `gcp`
[secret store](AUTHENTICATION.md) uses.

## Credentials

Every call carries an access token for the scope
`https://www.googleapis.com/auth/monitoring.read`. The account needs the
role `roles/monitoring.viewer` on the projects a collector names: the
target, or the scoping project it is read through.

- **On Google Cloud,** with Workload Identity on GKE or a service account
  attached to the machine, the metadata server gives the token, and
  nothing is configured.
- **Elsewhere,** `credentials_file` names a service account's JSON key, or
  the `GOOGLE_APPLICATION_CREDENTIALS` environment variable does. A JWT
  signed with the key is exchanged for a token.

A token is kept until a minute before it expires, and shared by every
collector with the same `credentials_file`. A token Google refuses with
`401` is dropped, and another asked for once.

## A collector

```yaml
collectors:
  - name: gcp_compute
    request:
      type: gcpmonitoring
      metrics:
        - prefix: compute.googleapis.com/instance/cpu/
        - prefix: compute.googleapis.com/instance/network/
        - type: loadbalancing.googleapis.com/https/request_count
          filter: resource.labels.forwarding_rule_name = starts_with("prod-")
          aggregation:
            alignment_period: 60s
            aligner: ALIGN_DELTA
            reducer: REDUCE_SUM
            group_by: [resource.labels.project_id, resource.labels.forwarding_rule_name]
      format: stackdriver_exporter
      retry: {attempts: 2, backoff: 2s, retry_after: true}
    transform:
      type: prometheus
```

```text
/probe?collector=gcp_compute&target=projects/prod-payments
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `gcpmonitoring`. |
| `metrics` | — | **Required,** unless [`promql`](#promql-queries) is written in its place. 1 to 100 entries. Each has `prefix`, every type under it, or `type`, one type; an optional `filter`, ANDed with the type; and an optional `aggregation`. A type is read once, by the first entry that names it, so an entry whose types one before it reads already is refused: write the narrower entry first. `prefix`, `type` and `filter` may hold `{{param_<name>}}` placeholders. |
| `metrics[].shard_by` | `type` | What splits the entry's reads over the [shards](#shards) of a target: `type`, each metric type in one shard, or `project`, with `scope: scope`, each type in every shard, of a part of the monitored projects. |
| `metrics[].aggregation` | raw points | `aligner` (`ALIGN_...`), required, `alignment_period`, 60s unless set, which is also the least the API takes, `reducer` (`REDUCE_...`) and `group_by`, as the API names them. A reducer needs an aligner other than `ALIGN_NONE`, and `group_by` a reducer. A reducer returns one series per group, not one per resource: the lever on what a read costs. |
| `scope` | `own` | `own` reads the target project's series alone. `scope` reads every project the target's metrics scope monitors, one call per type; each series keeps its own `project_id`. |
| `user_project` | the project a call names | The project a call is billed to, sent as `X-Goog-User-Project`, such as a central monitoring project. Required for a folder or an organization target, whose metric types are listed in it. May hold placeholders. |
| `active_only` | `true` | Lists only the types with data in about the last 25 hours, so a prefix's unused types cost no call. |
| `lookback` | `5m` | How far back a read looks. The newest point of each series in it is kept. May be a placeholder, such as `{{param_lookback:5m}}`, so a static target sets its own with `params`. |
| `ingest_delay` | `auto` | `auto` ends each type's window its descriptor's ingest delay ago, so a slow type's last points are not missed; a duration ends every type's that long ago. |
| `descriptor_ttl` | `5m` | How long a listing of a prefix's types is kept, and so the longest a [new metric type](#new-metric-types) waits to be read. Collectors that share a listing keep it for the shortest they set. |
| `metadata_labels` | — | Labels from each series' metadata, `system.<name>` or `user.<name>`, such as `system.machine_type`; written `metadata_system_<name>` and `metadata_user_<name>`. The API returns only those a reducer groups by, so each must be in the `group_by` of an entry, as `metadata.system_labels.machine_type`. A user label's name may hold `-`, `.` and `/`, as `user.app.kubernetes.io/name`; write it without quotes in both. |
| `format` | `document` | `document`, a JSON document of the series, or `stackdriver_exporter`, Prometheus text in [stackdriver_exporter's names](#stackdriver_exporters-names) for the `prometheus` decoder and transform. With `promql`, `document` or `prometheus`. A transform that cannot read Prometheus text, such as `jq` without a `pre_script`, is refused beside either text format when the configuration loads. |
| `timestamps` | `false` | With `stackdriver_exporter`, each sample carries its point's end time, so Prometheus stores when Google measured it. |
| `concurrency` | `4` | How many types a scrape reads at once, 1 to 32. |
| `page_size` | `10000` | How many points a page of a read holds at most, 1 to 100,000. A page over the response limit is asked for again half as long, and that type's pages stay so. |
| `credentials_file` | — | A service account's key file; see [Credentials](#credentials). |
| `api_url` | `https://monitoring.googleapis.com` | The API's URL, such as a private endpoint. |

The connection's keys are `http`'s: `tls`, `retry`, `enable_http2`, `new_connection`, `ip_family`, `rate_limit`, `proxy_url`,
`proxy_basic_auth` and `proxy_resolve`. They apply to every call, and `limits.max_response_bytes`
to each page. Unlike `http`'s, `retry` is on when the collector writes
none: `{attempts: 2, backoff: 2s, retry_after: true}`, so a call answered
`429` or `503` is sent again, after what Google's `Retry-After` asks, within
the scrape's deadline; a `429` left after the retries stops the reads still
to come ([Errors and self-metrics](#errors-and-self-metrics)). A collector that writes a `retry` block has its own;
`retry: {}` sends no call again, unless the file's
[`defaults`](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file)
set retry keys, which it takes as any collector does; `retry: {attempts: 0}`
sends none whatever they set.

## What a scrape reads

1. **Types.** Each `prefix` is listed with `metricDescriptors.list`, with
   `metric.type = starts_with("<prefix>")` and, with `active_only`,
   `activeOnly=true`, every page of it, `concurrency` entries at once. A
   `type` is listed as a prefix of its own name, without `activeOnly`, and
   taken alone from the listing. One the listing lacks, as a custom type that
   only a monitored project defines may be, is read all the same, and is one
   of the scrape's `errors` when the read returns nothing. A listing is kept
   for `descriptor_ttl` by the
   project listed, the prefix, `active_only` and `credentials_file`, and
   every collector and target with the same four shares it: the targets of
   a prefix wait for one listing rather than each make one, each until its own
   deadline. A listing that
   fails on any page is dropped whole; the one before stays in force, and
   the scrape says so among its `errors`. It is listed again a minute later
   (or after `descriptor_ttl`, if shorter), not by every target at once.
2. **Window.** Each type's read ends its ingest delay before now and starts
   `lookback` before that, or the type's sample period before it when that
   is longer, so a type sampled every 5 minutes is read over 5 minutes
   with a `lookback` of 1. With an aggregation, both ends are rounded down
   to the alignment period, so two instances, or two scrapes, ask the same
   window.
3. **Read.** `timeSeries.list` for each type, with `view=FULL` and
   `pageSize`, following `nextPageToken`. A scrape reads `concurrency`
   types at once. Each page is folded into the answer as it comes, and of each
   series only the newest point is read. A `429`, or the time for reading
   ending, a tenth of the scrape's time before its deadline and two seconds
   at most, stops the reads still to come: what was read is answered, and the
   rest is among the scrape's `errors`. When
   Cloud Monitoring says that a read is incomplete, as when a region does not
   answer, the series that came are kept, and what is missing is among the
   scrape's `errors`.
4. **Points.** A series is its type and every label: its metric's, its
   resource's and the metadata labels asked for. A series the API returns
   twice keeps its newest point and is counted; two series that differ in
   any label stay apart, whatever their values hold. Every kind keeps its
   newest point: a DELTA's is the change over that point's interval, which
   an aggregation with `aligner: ALIGN_RATE` makes a rate a second.
   A DISTRIBUTION is a histogram. BOOL is 1
   or 0; INT64 and DOUBLE are numbers; STRING and MONEY are left out and
   counted.

With `scope: own`, every read's filter has `project = "<project>"`: a
scoping project's read would otherwise go beyond it.

## The document

```json
{
  "target": "projects/prod-a",
  "series": [
    {
      "type": "compute.googleapis.com/instance/cpu/utilization",
      "kind": "GAUGE",
      "value_type": "DOUBLE",
      "unit": "10^2.%",
      "resource_type": "gce_instance",
      "project_id": "prod-a",
      "metric_labels": {"instance_name": "web-1"},
      "resource_labels": {"instance_id": "123", "project_id": "prod-a", "zone": "europe-west1-b"},
      "metadata_labels": {},
      "value": 0.25,
      "end_time": "2026-12-07T11:55:00Z"
    }
  ],
  "types": [
    {
      "type": "compute.googleapis.com/instance/cpu/utilization",
      "kind": "GAUGE",
      "value_type": "DOUBLE",
      "unit": "10^2.%",
      "sample_period": "60s",
      "ingest_delay": "240s",
      "start": "2026-12-07T11:51:00Z",
      "end": "2026-12-07T11:56:00Z",
      "series": 1,
      "seconds": 0.12
    }
  ],
  "errors": [],
  "calls": 2,
  "series_returned": 1,
  "duplicates": 0,
  "dropped": 0,
  "duration_seconds": 0.31
}
```

Each of `types` is a type read: what its descriptor says of it (`kind`,
`value_type`, `unit`, `sample_period` and `ingest_delay`, the last two as
Google writes a duration), the window read, `start` to `end`, the series
the read returned, how long it took, and its `error` when it failed or is
incomplete. A
[debug run](DEBUGGING.md#debugging-on-the-collectors-page) shows them in its Response, so a
type that returns nothing can be told from one whose point falls outside
its window.

A `value` or a distribution's `sum` that is NaN or an infinity, which
Cloud Monitoring writes `"NaN"` and `"Infinity"`, is written as Prometheus
writes it, `"NaN"`, `"+Inf"` or `"-Inf"`, a string, as JSON has no number
for it; Prometheus text writes it bare.

A series' `metadata_labels` are those `metadata_labels` asks for that it
has, keyed `system_<name>` and `user_<name>`, such as
`{"system_machine_type": "e2-standard-4"}`; Prometheus text writes them
`metadata_system_<name>` and `metadata_user_<name>`.

A DISTRIBUTION's series has `distribution`: its `count`, its `sum` (the
mean times the count) and its `buckets`, each an upper bound `le`, written
as Prometheus writes it (`"10"`, `"+Inf"`), and the count at or below it.
Its `value` is its count.

jq rules read it as any document:

```yaml
    transform:
      type: jq
    metrics:
      - name: gcp_instance_cpu_utilization
        type: gauge
        items: .series[] | select(.type == "compute.googleapis.com/instance/cpu/utilization")
        expression: .value
        labels:
          - name: project
            expression: .project_id
          - name: instance
            expression: .metric_labels.instance_name
```

## stackdriver_exporter's names

With `format: stackdriver_exporter`, the answer is Prometheus text in the
names stackdriver_exporter gives, for the `prometheus` decoder and
transform:

```text
# Cloud Monitoring's compute.googleapis.com/instance/cpu/utilization of gce_instance
# HELP stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization CPU utilization.
# TYPE stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization gauge
stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization{instance_name="web-1",instance_id="123",project_id="prod-a",zone="europe-west1-b",unit="10^2.%"} 0.25
```

- **The name** is `stackdriver_<resource type>_<metric type>`, each part
  normalized as stackdriver_exporter does: its words in lower case, joined
  by underscores. A word also ends where letters turn to digits, digits to
  letters, or lower case to upper: GKE's `k8s_container` is
  `k_8_s_container`, and `myApp` is `my_app`.
- **The labels** are the metric's, then the resource's, each under the name
  Google gives it, such as `instance_id`; a resource label of a name a metric
  label has already is left out. Then `unit`, the metric's unit, and the
  metadata labels asked for. A character a label's name cannot hold is
  written `_`. A label named `le` or `unit`, or one whose name starts with a
  digit or with `__`, is written with `label_` before it.
- **The type:** GAUGE and DELTA are gauges, CUMULATIVE a counter,
  DISTRIBUTION a histogram with `_bucket`, `_sum` and `_count`.
  stackdriver_exporter's `aggregate-deltas`, a DELTA summed into a counter
  in memory, is not done: read a DELTA type with `aligner: ALIGN_RATE`
  for a rate a second, which holds no state between scrapes.
- **The help** is the type's description, one for each name.
- **One series once.** A series whose labels, normalized, are those of a
  series written before, as a resource label left out for a metric label's
  name can make them, is left out and counted: Prometheus would take the two
  for one, and the scrape's check would refuse the whole answer.

With `timestamps: true`, each sample carries its point's end time in
milliseconds.

## Regional scoping projects

For many prefixes in many projects behind scoping projects, one for each
region, each target is one scoping project and one prefix, read with
`scope: scope`. One call per type then covers every project of the
region, so calls follow the types read, not the projects: 3 regions and
400 types with data are 1,200 calls per interval, whether the regions hold
30 projects or 300. The bill is the same either way; see
[What it costs](#what-it-costs).

```yaml
collectors:
  - name: gcp_regional
    request:
      type: gcpmonitoring
      metrics:
        - prefix: "{{param_prefix}}"
      scope: scope
      lookback: "{{param_lookback:5m}}"
      format: stackdriver_exporter
    transform:
      type: prometheus
```

```yaml
# Static targets: one for each region and prefix.
interval: 5m
targets:
  - name: apac_compute
    collector: gcp_regional
    target: projects/apac-monitoring
    params: {param_prefix: compute.googleapis.com/}
    labels: {region: apac}
  - name: eu_compute
    collector: gcp_regional
    target: projects/eu-monitoring
    params: {param_prefix: compute.googleapis.com/}
    labels: {region: eu}
  - name: us_compute
    collector: gcp_regional
    target: projects/us-monitoring
    params: {param_prefix: compute.googleapis.com/}
    labels: {region: us}
  - name: eu_storage
    collector: gcp_regional
    target: projects/eu-monitoring
    interval: 1h
    params: {param_prefix: storage.googleapis.com/, param_lookback: 1h}
    labels: {region: eu}
```

- **Permissions.** `roles/monitoring.viewer` on the scoping projects is
  enough: the monitored projects are read through their scopes.
- **Billing.** Each call is billed to the scoping project it names, unless
  `user_project` names another.
- **Labels.** Each series keeps the `project_id` of its own resource. The
  target's `region` label tells the regions apart.
- **Listings.** A prefix is listed once for each scoping project every
  `descriptor_ttl`, and every target naming it shares the listing.
- **A heavy prefix, or a region of hundreds of projects.** Split the
  scoping project into [shards](#shards), or aggregate it by
  `resource.labels.project_id`.
- **The metric limit.** `limits.max_metrics`, 10,000 a scrape unless set, is
  soon passed by a scoping project's series, and a scrape over it fails with
  its reads made: raise it to what a target returns, which the
  [*GCP Cloud Monitoring* page](#the-page-of-its-own) shows, or split the target further.
- **A longer window.** A target that is read seldom sets its own
  `lookback` with `param_lookback`, as `eu_storage` does.
- **A project apart.** A project that needs its own interval or weight is
  a target of its region's scoping project with a collector of its own,
  `scope: scope` and `filter: project = "{{param_project}}"`, so it is
  read through the scope with the viewer role on the scoping project
  alone; the regional entries leave it out with
  `filter: project != "{{param_apart:none}}"`.

## Shards

One scoping project may stand for hundreds of projects: too many series for
one exporter to read within an interval, or to hold. A target may
therefore name a part of what it would read:

```text
projects/eu-monitoring/shards/3of8
```

The eight shards together read what `projects/eu-monitoring` does, each
series in one of them, through the scoping project and with its
credentials alone. Each shard is a target as any other, so the
[Target Allocator](ALLOCATOR.md) gives each to an exporter, moves the
shards of one that goes away, and spreads them again when one is added. A
`gcp_shards` discovery source writes them out, in the allocator's static
target file or an exporter's own, or for a probe job:

```yaml
interval: 5m
discovered_targets:
  - name: gcp
    collector: gcp_scope
    discovery:
      - gcp_shards:
          targets: [projects/eu-monitoring, projects/us-monitoring]
          shards: 16
        labels:
          scope: __meta_gcp_shard_target_id
```

```yaml
collectors:
  - name: gcp_scope
    request:
      type: gcpmonitoring
      scope: scope
      metrics:
        # Types of very many series: every shard reads them, each of its
        # part of the projects.
        - type: compute.googleapis.com/instance/disk/read_ops_count
          shard_by: project
        # The rest: each type is read whole, by one shard.
        - prefix: compute.googleapis.com/
        - prefix: cloudsql.googleapis.com/
        - prefix: storage.googleapis.com/
      format: stackdriver_exporter
    limits:
      max_metrics: 50000
    transform:
      type: prometheus
```

- **By type,** the default: a metric type is read by one shard, chosen by the
  hash of its name. The calls of a scrape are split over the shards, not
  multiplied by them, and a new type is read as soon as its shard lists it.
- **By project,** `shard_by: project`: every shard reads the entry's types,
  each of the monitored projects that hash to it, named in the read's filter,
  100 a call at most. That costs a call a type for each shard and each 100
  projects, and returns the same series, so keep it for the types with more
  series than one shard should read. Write such an entry before a prefix that
  holds its types. The projects are those the scoping project's metrics scope
  holds (`metricsScopes.get`), kept for `descriptor_ttl` as a listing is, so a
  project added to the scope is read within it. A target that is no shard
  reads such an entry in groups of 100 projects too, `concurrency` at once,
  where the pages of one read would come one after another.
- **A type that nothing has** is among the `errors` of the shard that reads
  it, which succeeds all the same. With `shard_by: project` no shard says so,
  since another shard's projects may have it: look for `0` series in every
  shard on the *GCP Cloud Monitoring* page when a new entry seems to read nothing.
- **A reducer** in an entry with `shard_by: project` needs
  `resource.labels.project_id` in its `group_by`: a sum over every project
  would otherwise be a part of it in each shard.
- **[PromQL queries](#promql-queries)** are split by their place: a query is
  one shard's, so there may be no more shards than queries. A query of
  many series is split by its own selectors.
- **How many.** A few for each exporter, such as 16 for 4 exporters, so that
  they spread evenly and an exporter more takes some over; at most 1,000. The
  Targets table of the *GCP Cloud Monitoring* page shows what each shard returns. Another number
  of shards is other targets, whose series have another `static_target`
  label.
- **A folder or an organization** is split by type alone, as it has no
  metrics scope to list.
- **Finding a shard.** The Target Allocator's status page has the last
  [result of every shard](ALLOCATOR-RESULTS.md#scrape-results), those that need
  attention first. *Identify metric source*, under *Insights* in its sidebar, names
  the shard that reads a metric type and the exporter that scrapes it
  ([Who reads a metric](ALLOCATOR-RESULTS.md#who-reads-a-metric)).

| `gcp_shards` key | Notes |
| --- | --- |
| `targets` | **Required.** What is split: 1 to 100 of `projects/<id>`, `folders/<number>` and `organizations/<number>`. |
| `shards` | **Required.** How many shards each is split into, 1 to 1,000. |

The source asks nothing, so the allocator needs no Google credentials for
it. Each target has the labels `__meta_gcp_shard_target`
(`projects/eu-monitoring`), `__meta_gcp_shard_target_id` (`eu-monitoring`),
`__meta_gcp_shard` (`3`) and `__meta_gcp_shards` (`16`).

## PromQL queries

`promql` in place of `metrics` asks PromQL instant queries of the target
project through Cloud Monitoring's
[Prometheus API](https://cloud.google.com/monitoring/api/ref_v3/rest/v1/projects.location.prometheus.api.v1/query),
which reads every project the target's metrics scope monitors. A query
names Cloud Monitoring's metrics as PromQL does, the type's domain with `_`
for `.`, a `:`, and its path with `_` for `/` and `.`, such as
`compute_googleapis_com:instance_cpu_utilization`, and each series has the
resource's labels, `project_id` among them, and `monitored_resource`. What
it reads, and how it combines the series, is the query's: one call a query,
whatever types and projects are behind it.

```yaml
collectors:
  - name: gcp_promql
    request:
      type: gcpmonitoring
      format: prometheus
      promql:
        - query: sum by (project_id, zone) (compute_googleapis_com:instance_cpu_utilization)
          name: gcp_instance_cpu_utilization
        - query: sum by (project_id) (rate(loadbalancing_googleapis_com:https_request_count{monitored_resource="https_lb_rule"}[{{param_window:5m}}]))
          name: gcp_lb_requests_per_second
    transform:
      type: prometheus
```

```text
/probe?collector=gcp_promql&target=projects/eu-monitoring
```

| Key | Default | Notes |
| --- | --- | --- |
| `promql` | — | 1 to 100 entries, in place of `metrics`. |
| `promql[].query` | — | **Required.** A PromQL query that answers an instant vector or a scalar. May hold `{{param_<name>}}` placeholders, whose values may hold only letters, digits and `_ - . / : @ % + ~`, so a parameter cannot change the query. |
| `promql[].name` | each series' own | The name of the query's series. A series keeps its own name, `__name__`, when it is left out; a query whose series have none, as an aggregation's or a function's, or that answers a scalar, needs it. |
| `format` | `document` | `document`, the [document](#the-promql-document) of the series, or `prometheus`, the series as Prometheus text under their names, untyped, for the `prometheus` decoder and transform. |

`user_project`, `concurrency` (queries asked at once), `credentials_file`,
`api_url` and the connection's keys are as above. The keys of a read of
metric types, `scope`, `active_only`, `metadata_labels`, `lookback`,
`ingest_delay`, `descriptor_ttl`, `page_size` and `timestamps`, are refused
beside `promql`: a query says itself what it reads, over what window and
from which projects.

- **The target** is a project, the one the queries run on: a scoping
  project, to read the projects it monitors. A folder or an organization is
  refused.
- **A query's time** is when Cloud Monitoring answers it, and its timeout
  what is left of the scrape's, sent as the API's `timeout`.
- **One project.** A query reads the whole metrics scope; write
  `project_id="{{param_project}}"` into its selectors to read one project of
  it.
- **Several queries** are asked `concurrency` at once. A query that fails
  is among the document's `errors`, and the others' series are answered; a
  `429` or the deadline stops the queries still to come, and a `401` after
  the retry fails the scrape, as does every query failing.
- **Series twice.** A series that two queries answer, its name and labels
  the same, is kept once, from the first, and counted as a duplicate. A
  series whose name or label name Prometheus text cannot carry, or whose
  value cannot be read, is left out and counted.

### The PromQL document

```json
{
  "target": "projects/eu-monitoring",
  "series": [
    {"name": "gcp_instance_cpu_utilization", "labels": {"project_id": "shop-prod", "zone": "europe-west1-b"},
     "value": 0.25, "time": "2026-12-07T11:55:00Z", "query": 0}
  ],
  "queries": [
    {"query": "sum by (project_id, zone) (compute_googleapis_com:instance_cpu_utilization)",
     "name": "gcp_instance_cpu_utilization", "result_type": "vector", "series": 1, "seconds": 0.21}
  ],
  "errors": [],
  "calls": 1, "series_returned": 1, "duplicates": 0, "dropped": 0, "duration_seconds": 0.21
}
```

A series' `value` is a number, or `"NaN"`, `"+Inf"` or `"-Inf"`, which JSON
has no number for; its `query` is the place in `promql` of the query that
answered it. A query's `warnings` are Cloud Monitoring's, and are among
`errors` too.

## The target

A target is `projects/<id>` (or the project's ID alone, read as
`projects/<id>`), `folders/<number>` or `organizations/<number>`. A
project's ID is 6 to 30 lowercase letters, digits and hyphens, starting
with a letter, with the domain some older ones have before it
(`example.com:my-project`), or the project's number. With `scope: own`, a
folder or an organization is refused: it is read with `scope: scope`, one
call per type for every project under it, and needs `user_project`, the
project its metric types are listed in, since Cloud Monitoring lists and
describes a project's types alone. A custom type that only a project under
the folder defines is then not listed under its prefix: name it with
`type`, or read that project as a target of its own. Any of them may be
followed by `/shards/<number>of<shards>`, a [shard](#shards) of it. A
target that is none of these is refused, a probe's with `400` and a static
target's when it loads. Logs and the per-request self-metrics show the
target's name and `http_method="READ"`.

## Static targets

A [static target](STATIC-TARGETS.md) of a `gcpmonitoring` collector names a
project, a folder or an organization. It may set `timeout`,
`insecure_skip_verify`, `retry`, `rate_limit`, `tls` and `ip_family` under
its `request`, and its `params` fill the collector's placeholders: what it
reads (`prefix`, `type`, `filter`), `user_project` and `lookback`.

## Spreading the load

The load of many targets is spread three ways, none of them the type's
own:

- **Over instances.** Each target, a [shard](#shards), a region and a prefix
  or a project, is placed on an instance by the
  [Target Allocator](ALLOCATOR.md), by its weight: set a target's `weight`, in the allocator's static target file,
  to the weight the Targets table of the [*GCP Cloud Monitoring* page](#the-page-of-its-own)
  suggests for it, one for each 100 series a scrape returns, so heavy
  prefixes spread.
- **Over time.** Each [static target](STATIC-TARGETS.md) keeps its own point
  within its interval, so 60 targets at `5m` are read about every 5
  seconds, not at once. Slow prefixes take a long `interval`.
- **By rate.** A [`rate_limits`](REQUESTS-PAGINATION.md#rate-limits-per-host)
  entry for `monitoring.googleapis.com` bounds the calls of every
  collector together; with `share: cluster` its rate is the whole
  cluster's, and each instance takes its part of it.

```yaml
rate_limits:
  - name: cloud_monitoring
    hosts: [monitoring.googleapis.com]
    share: cluster
    rate_limit:
      requests_per_second: 50
      burst: 20
```

## Discovering the projects

A [`gcp_projects`](ALLOCATOR.md#sources) source, of an exporter's static
target file ([Discovering targets](STATIC-TARGETS.md#discovering-targets))
or the Target Allocator's, read only by a build with the `gcpmonitoring`
type, lists the projects under
folders or organizations, so a new project is read within the source's
refresh, as a new pod is:

```yaml
# The allocator's static target file (--static-targets.file of pue-allocator).
interval: 5m
discovered_targets:
  - name: eu_projects
    collector: gcp_compute
    discovery:
      - gcp_projects:
          parents: [folders/123456789012]
          query: labels.monitored:true
        labels:
          team: __meta_gcp_project_label_team
```

Each project is a target `projects/<project ID>`, read with `scope: own`.
Reading the regional scoping projects instead needs no listing of projects:
their scopes already hold them, and a [`gcp_shards`](#shards) source splits
them over the exporters.

## New metric types

A metric type that starts to have data is read without a restart or a change
of the configuration, by the one [shard](#shards) its name hashes to where
the target is split, within `descriptor_ttl`, 5 minutes unless the collector
sets it:

```yaml
request:
  type: gcpmonitoring
  descriptor_ttl: 1m
  metrics:
    - prefix: compute.googleapis.com/
```

- Only a `prefix` finds new types: a `type` entry reads the one it names.
- A listing is not billed, but is a call for each exporter, project and
  prefix, and each 1,000 types, every `descriptor_ttl`. Set it longer where
  those calls meet a quota.
- A type the listed project lacks is not found: a folder's or an
  organization's types are listed in `user_project` alone. Name a custom type
  that only another project defines with `type`.

## What it costs

Since October 2, 2025, Cloud Monitoring bills a read by the time series it
returns: $0.50 for a million at the list price, a call that returns fewer
than one counting as one, and the first million of a billing account free
([pricing](https://cloud.google.com/products/observability/pricing)).
10,000 series read every minute are about 432 million a month, about $216.

- Calls barely change the bill; series do. A read that returns no series
  is billed as one, and listing a prefix's types is not billed. Reading a
  region in one call per type or one call per project and type returns the
  same series.
- An aggregation with a reducer returns one series per group.
- `active_only` reads no type without data.
- A longer interval reads less often: a target's `interval`, or a probe
  job's `scrape_interval`.
- A PromQL query is a read too, billed by the series it answers: an
  aggregation in the query is the lever, as a reducer is.

`http_exporter_gcpmonitoring_series_returned_total` counts the series a
collector's reads returned, so the bill can be watched where it is made, and
the [*GCP Cloud Monitoring* page](#the-page-of-its-own) gives the series billed in a month at
the last hour's rate. Neither names a price: multiply by what the billing
account pays for a million, which may be a negotiated price or another
currency, and is Google's to change.

## The page of its own

With a `gcpmonitoring` collector, the sidebar of every page links *GCP Cloud
Monitoring* under *Insights*: `?view=gcpmonitoring` of the
[status page](ENDPOINTS.md#status-page), whose JSON has the same as
`type_sections`. Its tables are in tabs, Billing and Rate limits together under
*Calls and limits*. It shows what this instance's reads are billed by, which the
self-metrics alone make hard to read. With the Target Allocator the page is
the allocator's, with the rows of every exporter and what is billed added up
([Chained collectors and Google Cloud](ALLOCATOR-RESULTS.md#chained-collectors-and-google-cloud)). The ⓘ beside each title explains it:

| Table | A row for each | Columns |
| --- | --- | --- |
| Billing | Project billed: `user_project`, or the project a call names | Calls in the last minute and the last hour; calls answered `429` in the last hour; series returned in the last hour; the series billed in a month at that rate, a read that returns none billed as one, the billing account's free first million not taken off |
| Rate limits | `rate_limits` entry the calls to the API's host are held to | Its whole rate; this instance's share of it, with `share: cluster`, and the rate and burst that gives; the calls it lets through at once now; the calls that waited for their turn, and those refused |
| Targets | Target scraped, by collector and the prefixes and types it reads, or its PromQL queries, by name or place, so the regional targets of one scoping project are rows of their own; at most 10,000, those scraped longest ago going first | When it was last scraped; the types read of those listed, or the queries answered of those asked; what it could not read; its calls, and the project billed where it is not the target; the series returned, and the `weight` they suggest for the target in the Target Allocator's static target file, one for each 100 series, from 1 to 1000, none for a scrape that read nothing; duplicates and series left out; its slowest type or query |
| Listings | Listing kept: a project and a prefix, a type listed alone, or a scoping project's monitored projects | Its types, or its projects; when it was listed and when it expires; the last refresh that failed, while the listing before stays in force |
| Metric types | Metric type, or PromQL query, of each target's last scrape: those that failed first, then those that returned nothing, then those of the most series. At most 1,000 are shown, with how many are left out, and 20,000 kept | The series it returned, how long its reads took, when it was read, and its error. The table filters by text and sorts by a column |

A static target's rows go as soon as the exporter no longer has the target,
as when the Target Allocator moves a shard to another exporter; a probe's
target keeps its rows for a day after its last scrape.

The series billed are an estimate of this instance's reads, not a bill:
multiplied by the price a million the billing account pays, they are what
the reads cost a month. A [debug run](DEBUGGING.md#debugging-on-the-collectors-page) of a
collector shows each call it made, its listings' and its reads', and with
`format: stackdriver_exporter` its Response names the Cloud Monitoring type
of each family in a comment line before it, with a histogram's sample
names:

```text
# Cloud Monitoring's compute.googleapis.com/instance/cpu/utilization of gce_instance
# HELP stackdriver_gce_instance_compute_googleapis_com_instance_cpu_utilization CPU utilization.
# Cloud Monitoring's loadbalancing.googleapis.com/https/total_latencies of https_lb_rule, written stackdriver_https_lb_rule_loadbalancing_googleapis_com_https_total_latencies_bucket, stackdriver_https_lb_rule_loadbalancing_googleapis_com_https_total_latencies_sum and stackdriver_https_lb_rule_loadbalancing_googleapis_com_https_total_latencies_count
```

### Debugging one metric type

A debug run of a scoping project reads, and is billed for, every type of its
scope. On the [Collectors page](DEBUGGING.md#debugging-on-the-collectors-page),
at `web.ui.debug: full`, *Metric type to debug alone* reads one: write
the type, such as `compute.googleapis.com/instance/cpu/utilization`, or with
`promql` a query's name or place (`promql[0]`). Nothing else is read, and a
prefix's listing only when none is kept. A type no entry reads, one that is
another shard's, which the error names, and one its prefix's listing lacks
are refused, each saying so.

## Limits

A scrape is bounded by these:

- **Its deadline:** the probe's `timeout`, or the scrape's own. Every call
  of the scrape, its listings and reads, is within it.
- **The response limit,** `limits.max_response_bytes`, on each page. `page_size` bounds a page's
  points.
- **Calls at once:** `concurrency` types for a scrape. Across scrapes, the
  static targets' `concurrency` and the collectors' `max_concurrent_probes`
  bound them.
- **The metrics of a scrape:** `limits.max_metrics`, 10,000 unless set.
- **Kept listings,** of types and of monitored projects: at most 10,000;
  past it, those that expire first go. One that no scrape has asked for
  since a day after it expired goes too.
- **Kept state of a target:** its rows of the *GCP Cloud Monitoring* page, for a day after
  its last scrape. Nothing else is kept between scrapes but the listings.

## Errors and self-metrics

These fail the scrape in the `http` stage, which follows
`error_handling.on_fetch_error`:

- a token that cannot be had: `asking the metadata server for an access
  token: ...; outside Google Cloud, name a service account's key with
  credentials_file`;
- a token Google refuses, after one more was asked for: `Cloud Monitoring
  answered 401: UNAUTHENTICATED ...`;
- a `429` or the deadline before any read came back: `Cloud Monitoring
  answered 429: RESOURCE_EXHAUSTED ...`;
- every read refused, or nothing to read because every listing failed;
  with `promql`, every query failing;
- a placeholder that fills `prefix`, `type`, `user_project` or `lookback` with
  what a written value could not be, or leaves an entry empty;
- a folder or an organization whose `user_project` a placeholder left
  empty.

A `429` or the deadline that comes after some types were read does not fail
the scrape: what was read is answered, and one of
the document's `errors` says how many reads were not made. Prometheus text
has no place for `errors`, so watch
`http_exporter_gcpmonitoring_failed_reads_total`, whose rate above 0 says
that series are missing. For a static target, a shard's among them,
`http_exporter_target_partial` is 1 while its last scrape read only a part,
beside `http_exporter_target_up` 1:

```promql
http_exporter_target_partial == 1
```

The exporter also logs `only a part was read; the series are of what was
read` as a warning, with what was missing (`partial`), once and then every
five minutes while it goes on, and `everything is read again` when it ends
([Repeated failures](LOGGING.md#repeated-failures)).

The [status page](ENDPOINTS.md#status-page) shows such a scrape as `partial`,
not `success`, with how many reads came back and the first error, as a debug
run does.

A type the API refuses does not fail the scrape: it is one of the
document's `errors`, and the other types are kept. So is a read that is
incomplete, whose series are kept, unless it returned none:

```text
reading compute.googleapis.com/instance/disk/read_ops_count: Cloud Monitoring answered 403: PERMISSION_DENIED Permission monitoring.timeSeries.list denied
reading compute.googleapis.com/instance/uptime: the read is incomplete, as Cloud Monitoring says: unreachable: us-east1
312 of 400 not read, as the scrape was cut short: Cloud Monitoring answered 429: RESOURCE_EXHAUSTED ...
listing compute.googleapis.com/ failed, and the listing of 2026-12-07T10:00:00Z is used: Cloud Monitoring answered 503: UNAVAILABLE ...
```

The answer is made of many calls, so it has no status of its own:
transforms see none (`$status` is `null`, and Python's
`response.status_code` is `None`), and the header `Content-Type:
application/json`, or `text/plain` for Prometheus text.

The type's self-metrics, by collector:

| Family | What it counts |
| --- | --- |
| `http_exporter_gcpmonitoring_calls_total` | Calls to the API, each page of a listing or a read counted. |
| `http_exporter_gcpmonitoring_refused_calls_total` | Calls the API answered with another status than `200`, such as `403` or `429`. |
| `http_exporter_gcpmonitoring_series_returned_total` | Series the reads and queries returned, the unit a read is billed by. |
| `http_exporter_gcpmonitoring_failed_reads_total` | Listings, reads and queries that failed, came back incomplete, or were not made since a `429` or the deadline cut the scrape short. |
| `http_exporter_gcpmonitoring_duplicate_series_total` | Series returned twice in one read, of which the newest point was kept, or by two queries, of which the first was. |
| `http_exporter_gcpmonitoring_dropped_series_total` | Series left out: of a STRING or MONEY value, or with no point; of `stackdriver_exporter`'s names, one that is another series there; of a query, one whose name, labels or value the answer cannot carry. |
| `http_exporter_gcpmonitoring_responses_total` | Answers to the collector's requests to the API, each attempt counted, by the class of their status, `2xx` to `5xx`, or `none` for a request that got no answer. |

## Limitations

- **Reads only,** of time series and their descriptors, and PromQL instant
  queries. No range query is made: a query answers one value a series.
- **One point per series.** The newest point in the window is kept. A
  point that comes later than the window misses it: raise `ingest_delay`
  for such a type.
- **No DELTA counters.** A DELTA type's point is its change over its own
  interval, a gauge; with `aligner: ALIGN_RATE` it is a rate a second.
- **No MONEY or STRING values,** which are no samples.

## Troubleshooting

- **A series is missing, over many exporters.** Give its metric type to *Identify
  metric source*, in the sidebar of the leading Target Allocator: it names the
  shard, the exporter and the result of the shard's last scrape. The type's
  row in *Metric types*, on that allocator's *GCP Cloud Monitoring* page, has
  its series and its error, and the exporter's Collectors page
  [debugs that type alone](#debugging-one-metric-type).
- **`403` among `errors`.** The account lacks `roles/monitoring.viewer` on
  the project the call names: the target.
- **No series, no error.** `active_only` lists only types with data in about
  the last 25 hours, and `lookback` may end before a slow type's last point:
  check the descriptor's ingest delay, or set `ingest_delay`.
- **`metric count ... exceeds limit`.** The target returns more series than
  `limits.max_metrics`: raise it, or split the target into more
  [shards](#shards).
- **Series missing from some scrapes.** Look at the Targets table of the
  [*GCP Cloud Monitoring* page](#the-page-of-its-own), whose Errors column says what a scrape did not read. `not
  read, as the scrape was cut short` after a deadline asks for a longer
  `timeout`, a higher `concurrency` or more [shards](#shards).
- **`429`.** Google refuses calls for now: spread the targets over a longer
  interval, aggregate, or read fewer types with `active_only` and narrower
  prefixes.
- **The bill.** Watch `http_exporter_gcpmonitoring_series_returned_total`,
  and aggregate the types with the most series.

## Specification

This is the `gcpmonitoring` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `gcpmonitoring` collector reads Cloud Monitoring's v3 REST API for the
probe's target and hands the transforms a JSON document of the series it
read, or those series as Prometheus text in stackdriver_exporter's names.
It MUST need nothing outside Go's standard library and the module's own
packages, MUST be opt-in, built only under the tag
`request_type_gcpmonitoring`, and MUST call nothing but
`metricDescriptors.list`, `timeSeries.list` and, for `shard_by: project`,
`metricsScopes.get`, and, with `promql`, the
Prometheus API's instant query, `v1/projects/<id>/location/global/prometheus/api/v1/query`.

| Key | Default | Rule |
| --- | --- | --- |
| `metrics` | — | Required unless `promql` is written, and refused beside it; 1 to 100 entries, each with exactly one of `prefix` and `type`. A `type` MUST be a metric type with a `/`, not ending in one; a `prefix` the start of one; neither MAY have a part `.` or `..`. An entry whose types an entry before it reads, both written without placeholders, MUST be refused. Either MAY hold placeholders, which MUST be filled before a call. |
| `metrics[].shard_by` | `type` | `type` or `project`. `project` MUST be refused with `scope: own`, for a folder or an organization, and beside a reducer whose `group_by` has neither `resource.labels.project_id` nor `project`. |
| `metrics[].aggregation` | — | `aligner` MUST be set, and it and `reducer` MUST be the API's. A reducer other than `REDUCE_NONE` MUST need an aligner other than `ALIGN_NONE`; `group_by` MUST need such a reducer. `alignment_period` MUST be whole seconds, 60s or more, and no longer than `lookback`; left out with an aligner other than `ALIGN_NONE`, it MUST be 60s. |
| `scope` | `own` | `own` or `scope`. |
| `user_project` | — | A project's ID or `projects/<id>`, or a placeholder. |
| `active_only` | `true` | |
| `lookback` | `5m` | A duration above zero, or text with a placeholder, which MUST fill it with one before any call. |
| `ingest_delay` | `auto` | `auto` or a duration of 0 or more. |
| `descriptor_ttl` | `5m` | Not negative; 0 is the default. |
| `metadata_labels` | — | At most 20, each `system.<name>` or `user.<name>`, none twice, and each in the `group_by` of an entry, as `metadata.system_labels.<name>` or `metadata.user_labels.<name>`. A user label's name MAY hold `/`, and one of any character but a letter, a digit and `_` MUST be sent in quotes. |
| `format` | `document` | `document` or `stackdriver_exporter`; with `promql`, `document` or `prometheus`. With `stackdriver_exporter` or `prometheus`, a `decoder.type` other than `auto` or `prometheus` MUST be refused at load, and so MUST, with `auto`, a transform that does not read `prometheus` (SPECIFICATION-EXPORTER-DECODERS.md's table, a `jq` or `yq` transform with a `pre_script` exempt). |
| `promql` | — | 1 to 100 entries, each a `query` that is not blank and holds no control character but a tab or a newline, and MAY hold placeholders, and an optional `name`, a metric name. Beside it `scope`, `active_only`, `metadata_labels`, `lookback`, `ingest_delay`, `descriptor_ttl`, `page_size` and `timestamps` MUST be refused at load. |
| `timestamps` | `false` | Only with `stackdriver_exporter`. |
| `concurrency` | `4` | 1 to 32. |
| `page_size` | `10000` | 1 to 100,000. |
| `credentials_file` | — | No secret reference. |
| `api_url` | `https://monitoring.googleapis.com` | An http or https URL without credentials, query or fragment. |

- The connection's keys MUST be `http`'s, checked as `http` checks them:
  `format`, `tls`, `retry`, `enable_http2`,
  `new_connection`, `ip_family`, `rate_limit`, `proxy_url`,
  `proxy_basic_auth` and `proxy_resolve`. Any other request key MUST be refused at load. A
  collector that writes no `retry` block MUST retry as `{attempts: 2, backoff:
  2s, retry_after: true}`, and one that writes `retry: {}` MUST retry as the
  file's defaults' retry keys say, none without them. A
  probe MUST take `timeout`, `insecure_skip_verify`, `ip_family` and
  `param_<name>`.
- A placeholder's value MUST hold only letters, digits and `_ - . / : @ % +
  ~`, and MUST be refused otherwise, before any call. A filled `prefix`,
  `type`, `user_project` and `lookback` MUST be held to what a written one
  is, and refused otherwise, before any call.
- A target MUST be `projects/<id>`, a project's ID alone, read as
  `projects/<id>`, `folders/<number>` or `organizations/<number>`, or one of
  them followed by `/shards/<i>of<n>`, 1 ≤ i ≤ n ≤ 1000. With
  `scope: own`, a folder or an organization MUST be refused, and without
  `user_project` too. A refused target MUST be refused before any call. A
  folder's or an organization's types MUST be listed in `user_project`.
- Every call MUST be an HTTP GET made as an `http` request is made, with
  `Authorization: Bearer <token>`, and with `X-Goog-User-Project` when
  `user_project` is set. A token MUST come from `credentials_file`,
  `GOOGLE_APPLICATION_CREDENTIALS` or the metadata server, for the scope
  `monitoring.read`, MUST be kept until a minute before it expires, and MUST
  be shared by the collectors with the same `credentials_file`. A call
  answered `401` with a kept token MUST drop it and be made once more with a
  new one. A call that waits for the token another asks for MUST wait no
  longer than its own deadline.
- A call MUST name the target, without its shard. With `scope: own`, a
  read's filter MUST hold `project = "<project>"`.
- The shards of a target MUST together read what the target does, each
  series in one shard: a type of an entry with `shard_by: type` in the shard
  its name's hash gives, whatever the other shards list; a type of one with
  `shard_by: project` in every shard, of the monitored projects whose
  numbers' hash gives the shard; a query of `promql` in the shard its place
  gives, more shards than queries being refused. A type an entry names MUST
  be taken from the entries after it in every shard. The monitored projects
  MUST come from `metricsScopes.get`, the scoping project among them and a
  tombstoned one left out, and MUST be kept as a listing is. A read MUST name
  at most 100 projects, joined by `OR`, and more MUST be further reads.
- A `prefix` MUST be listed with `metric.type = starts_with("<prefix>")`,
  and `activeOnly=true` with `active_only`, every page followed. A listing
  MUST be kept for `descriptor_ttl` by the project listed, the prefix,
  `active_only`, `credentials_file` and `api_url`, and MUST be shared by
  every collector and target with the same; one listing MUST be made at a
  time for each, a scrape waiting for it no longer than its own deadline. At
  most 10,000 MUST be kept, for the shortest `descriptor_ttl` of those that
  share it, and none longer than a day after it expired.
  A `type` MUST be listed as a prefix of its own name,
  without `activeOnly`, and taken alone; one the listing lacks MUST be read
  without a descriptor, and be among `errors` when the read returns nothing,
  which MUST NOT fail a shard, and which one split by project MUST NOT
  report.
  A listing that fails on any page MUST NOT be kept; the one
  before MUST stay in force, for a minute or `descriptor_ttl` if shorter
  before it is listed again, and the scrape MUST say among its `errors` that
  it was used and why. A type read by an entry MUST NOT be read again by a
  later one.
- A type's read MUST end its ingest delay before now, the descriptor's with
  `auto`, and start `lookback` before that, or the descriptor's sample
  period before it when that is longer; with an alignment period, both MUST
  be rounded down to it. It MUST ask `view=FULL` and `page_size`, and follow
  every `nextPageToken`. A scrape MUST read at most `concurrency` types at
  once. A page over the response limit MUST be asked for again with half the
  `pageSize`, down to 1, which MUST stay the type's for the collector. A
  `429`, or the time for reading ending, a tenth of what is left of the
  scrape's time before its deadline and at most 2s, MUST stop the reads not
  yet started.
- A series MUST be keyed by its type, resource type and every metric,
  resource and metadata label, each name and value apart, so that no label
  value can make two series one. A series returned twice MUST keep its
  newest point and be counted. A series with no point, or of a STRING or
  MONEY value, MUST be left out and counted.
- A double written `"NaN"`, `"Infinity"` or `"-Infinity"`, as proto3's
  JSON writes one, MUST be read as that value, and the document MUST write
  it `"NaN"`, `"+Inf"` or `"-Inf"`.
- Every series MUST keep its newest point, a DELTA's as a gauge; nothing of
  a series MUST be kept between scrapes. A DISTRIBUTION MUST be a histogram
  of cumulative buckets, `+Inf` its count, its sum the mean times the count,
  and `+Inf` its only bucket when it comes with a count and no bucket counts.
- With `stackdriver_exporter`, names, labels, types and help MUST be as
  [stackdriver_exporter's names](#stackdriver_exporters-names) says; one
  name MUST have one type and one help, a series of another type for it
  being left out, and a series whose non-empty labels, normalized, are those
  of one written before MUST be left out, each counted among the series left
  out.
- No token, a `401` after the retry, the scrape's own deadline, every read
  failing or not made, or nothing to read because every listing failed MUST
  fail the scrape. A read whose answer has `executionErrors` or `unreachable` MUST
  keep its series, follow its pages, and be among `errors`; one that
  returned no series MUST count as failed. Any other failure of a listing or a read MUST be among `errors`, naming the
  type or prefix, the status and what Google said, and the other reads MUST
  be kept.
- The answer MUST have no status of its own, as an answer made of many
  calls', with `Content-Type: application/json` for the document and
  `text/plain` for Prometheus text.
- The six `http_exporter_gcpmonitoring_*` families MUST count calls, calls
  answered other than `200`, series returned, listings, reads and queries
  that failed, were incomplete or were not made, duplicates and series left
  out, by collector. The status page's counts MUST be the same counts, kept
  once, so the two agree.
- With a `gcpmonitoring` collector in force, there MUST be a GCP Cloud
  Monitoring page, linked under *Insights*, and its section in the status page's
  JSON, and with none there MUST NOT. Its projects table MUST count each project billed's
  calls, calls answered `429` and series returned, over the last minute and
  hour, from the calls themselves, and MUST give the series billed in a
  month at the last hour's rate, a read that returns none counted as one,
  and MUST NOT name a price or a cost, which the price the billing account
  pays decides.
  Its rate limits table MUST show each `rate_limits` entry the calls to an
  `api_url` in force match, with its whole rate, this instance's share and
  the rate it gives, and the turns its bucket holds now. Its targets table
  MUST show each target's last scrape, a row for each collector, target and
  the prefixes and types it reads, for a day after it, with a scrape that
  failed as a whole and its error, and the weight its series suggest, one
  for each 100, from 1 to 1000; and its listings table each listing kept,
  with the last refresh that failed. Its metric types table MUST show each
  type or query of those scrapes with its series, its time and its error,
  failures first, bounded, saying how many it leaves out. The rows of a
  static target MUST go once it is no longer in force with that collector
  and target.
- A debug run MAY name one metric type, or one query. It MUST then read that
  one alone, and MUST be refused, saying why, for a type no entry reads, one
  of another shard, naming the shard, and one the listings lack.
- Whether a target reads a metric type MUST be answered from the
  configuration alone, with no call, for the Target Allocator's lookup.
- The document's `types` MUST give each type read its descriptor's kind,
  value type, unit, sample period and ingest delay, and the window read.
- With `stackdriver_exporter`, each family MUST follow a comment line naming
  the Cloud Monitoring types and resource types it is of, and for a
  histogram its `_bucket`, `_sum` and `_count` names.
- With `promql`, a target MUST be a project, a folder or an organization
  refused before any call. Each query MUST be one call, a GET of the
  instant query with `query`, its placeholders filled, and `timeout`, what
  is left of the scrape's deadline in seconds, at most `concurrency` at
  once, and its series MUST be counted as series returned. An answer that
  is no instant vector or scalar MUST fail the query, and so MUST a series
  with no name of an entry without `name`, or a scalar of one. A series
  MUST be named by the entry's `name`, or else its own; its labels MUST be
  its own but `__name__` and those starting `__`; a series whose name or
  label name is no Prometheus name, or whose value or time cannot be read,
  MUST be left out and counted. A series two queries answer, its name and
  labels the same, MUST be kept once, from the earlier query, and counted
  as a duplicate. A query that fails, and each warning of an answer, MUST
  be among `errors`, naming the query by its `name` or its place in
  `promql`; a `429` or the time for reading ending MUST stop the queries not
  yet asked, as it does reads, and a `401` after the retry or every query
  failing MUST fail the scrape. With `prometheus` the series MUST be
  Prometheus text without types, each name's series together, in the order
  the names first come. The status page MUST show each query as a type
  read.
- The `gcp_shards` source MUST make a target `<target>/shards/<i>of<n>` of
  each shard of each of its `targets`, MUST ask nothing, and MUST be checked
  at load with its first shard.
- The `gcp_projects` source MUST list with `projects.search`,
  its query the parents ORed, `state:ACTIVE` and its `query`, every page
  followed, and MUST make each active project a target `projects/<project
  ID>` with the meta labels [Discovering the
  projects](#discovering-the-projects) and [Sources](ALLOCATOR.md#sources)
  name. An answer of more projects than `max_targets` MUST fail. A
  `discovered_targets` entry whose sources are all `gcp_projects` MUST be
  checked with `projects/sample-project` in place of a discovered address.
