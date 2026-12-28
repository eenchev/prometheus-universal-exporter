# Results over many exporters

The [Target Allocator](ALLOCATOR.md) spreads the static targets over the
exporters, so what went wrong with a target is on the page of whichever
exporter has it now. The allocator's own [status
page](ALLOCATOR.md#status-page) brings that together: how every target's last
scrape went, and which target and exporter a metric comes from.

## Contents

- [Scrape results](#scrape-results)
- [Who reads a metric](#who-reads-a-metric)

## Scrape results

Each exporter's own [status page](STATIC-TARGETS.md#status-page) has the
results of the static targets it scrapes. The exporters' heartbeats tell the
allocator of them, so its page shows every target's in one place, whichever
exporter has it: a shard of a [Google Cloud scoping
project](GCPMONITORING.md#shards), a node, a database.

*Static target results* on the status page has

- how many targets have each result: `failed`, `stale result served`,
  `skipped by backoff`, `partial` (the scrape succeeded without all it was to
  read), `not yet scraped` and `success`;
- the first 50 targets that need attention, the failed ones first, each with
  its error, when it was scraped, how many times in a row it failed, the
  entry or rule it comes from, and its exporter, with a link to that
  exporter's status page, which has the details;
- the members that tell no results, having no bundle yet or being of a
  version that does not tell them.

A member's, an entry's and a rule's view show the result of each of their
targets, those that need attention first, and their filter finds a result or
an error's words: `partial`, `403`. A target is `not reported` until its
member has the bundle with it in force, and where the member had more
problems than a heartbeat holds; the counts hold those too. The results are as
old as the last heartbeat (`--members.heartbeat-interval`), and a target that
[drains](ALLOCATOR.md#members-and-allocation) is counted by both of its members.

`GET /v1/status` has them as `scrapes`: `results` (each a `result` and a
`count`), `problems` (each with `name`, `entry`, `rule`, `member`, `result`,
`error`, `at`, `failures` and `status_page`), `problems_total` and
`unreported`; and `problems` in each row of `spread.static`. In a view, each
static target has its result as `scrape`, and each list its `results`.

`/metrics` has the counts as `pue_allocator_static_target_results{result}`,
the leader's alone, so that one series says how many targets fail wherever
they are. Its `result` is `failed`, `stale`, `backoff`, `partial`,
`not_scraped` or `success`, in the order of the list above, and the
*Static target results* panel of the [allocator's dashboard](../dashboards/README.md)
draws it. A member that tells no results is in none of the counts. To alert on
one target by name, use the exporters' own series, `http_exporter_target_up`
and `http_exporter_target_partial`
([The health of a target](STATIC-TARGETS.md#the-static-targets-endpoint)):

```yaml
- alert: StaticTargetsFailing
  expr: max(pue_allocator_static_target_results{result="failed"}) > 0
  for: 10m
```

## Who reads a metric

When a series is missing, the first question is which target it comes from,
and on which exporter. *Identify metric source*, under Help in the sidebar of
every page of the allocator (of several instances, the leader), takes a metric's name as Prometheus has it, such as
`app_orders_total`, and names

- each static or probe target that gives it, with its entry or its job;
- the exporter that has the target, with links to its targets and to its own
  status page;
- the collector, and the key of its configuration that gives the metric:
  `metrics[2]`, `derived[0]`, `transform.script`;
- the result of the target's last scrape.

It works for the collectors of every [request type](CONFIGURATION.md#request-types). The
name is the exported one: with the collector's `metrics_prefix`, as
`name_escaping` writes it, and without labels. A histogram's `_bucket`, `_sum`
and `_count` are found too. The allocator answers from the configuration in
force and asks the targets nothing, so it needs no credentials and the lookup
costs nothing. A probe target is taken with the `params` its job sets, not
with those a scrape configuration adds.

### Names the configuration does not hold

Some collectors export names that only a scrape brings: a `prometheus`
transform that passes the target's own metrics on, or a `python` script that
builds its names. Their targets are listed apart, under *Targets that may read
it*, or, when another target surely reads the metric, counted by collector
below the answer. What the configuration rules out is left out: a name without
the collector's `metrics_prefix`, one that `include`, `exclude` or no rule's
`expression` lets through, and any other name of a script that writes each
name as a plain string in its `metric(...)` calls. Whether such a target had
the metric in its last scrape is on its exporter: a target's name on the
exporter's [status page](STATIC-TARGETS.md#status-page) links to its series.

### Metric types of Google Cloud

A [`gcpmonitoring`](GCPMONITORING.md) collector's shards split the metric
types of a scoping project, so there the question is which shard reads one.
The same form also takes a metric type, as Cloud Monitoring writes it
(`compute.googleapis.com/instance/cpu/utilization`), or a PromQL query's name
or place (`promql[0]`), and names the shard with the entry of the collector's
`request` that reads it. An entry by `prefix` reads the type only while Google
lists it, which the answer says.

With `request.format: stackdriver_exporter`, the name of a series finds its
shard as well, where an entry names its metric type. Under a `prefix` the
name does not tell which type it is, so every shard may read it, and the
metric type finds the one.

With `shard_by: project` every shard reads a part of the type. The monitored
project's *number* then finds the one that reads that project; its ID does
not, since only Google can turn one into the other.

### The page and its JSON

The page is `GET /?reads=<metric>`, with `&part=<project number>`, and
`GET /v1/status?reads=<metric>` is the same as JSON:

| Key | What it is |
|---|---|
| `reads`, `part` | What was asked. |
| `asked` | How many collectors the configuration has. |
| `total`, `limit`, `targets` | The targets that read it, how many, and how many are listed at most. Each has `kind`, `name`, `entry`, `rule`, `job`, `target`, `collector`, `member`, `status_page`, `by`, `note` and `scrape`. |
| `may_total`, `may` | The same of the targets that may read it. |
| `may_of`, `may_of_more` | Those targets counted by `collector`, and how many collectors more there are. |
| `unused` | The collectors that export it and that no target of the allocator uses. |
| `failures` | Why a collector's targets could not be told, such as a target that is none. |

`GET /?reads=` is the form alone, and the JSON of an empty `reads` is answered
`400`; a follower names the leader, and its JSON
is `partial`.
