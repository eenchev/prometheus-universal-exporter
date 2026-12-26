# Results over many exporters

The [Target Allocator](ALLOCATOR.md) spreads the static targets over the
exporters, so what went wrong with a target is on the page of whichever
exporter has it now. The allocator's own [status
page](ALLOCATOR.md#status-page) brings that together: how every target's last
scrape went, and which exporter reads a given metric.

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
old as the last heartbeat (`--heartbeat.interval`), and a target that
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

A [`gcpmonitoring`](GCPMONITORING.md) collector's shards split the metric
types of a scoping project, so when a series is missing, the first question
is which shard reads it, and on which exporter. *Who reads this metric?* on
the status page takes a metric type, as Cloud Monitoring writes it
(`compute.googleapis.com/instance/cpu/utilization`), or a PromQL query's name
or place (`promql[0]`), and names

- each static or probe target that reads it, with its entry or its job;
- the exporter that has the target, with links to its targets and to its own
  status page;
- the entry of the collector's `request` that reads it, and what the
  configuration alone does not settle: an entry by `prefix` reads the type
  only while Google lists it;
- the result of the target's last scrape.

With `shard_by: project` every shard reads a part of the type. The monitored
project's *number* then finds the one that reads that project; its ID does
not, since only Google can turn one into the other. The allocator answers
from the configuration in force and asks Google nothing, so it needs no
credentials and the lookup costs nothing. A probe target is taken with the
`params` its job sets, not with those a scrape configuration adds.

The page is `GET /?reads=<type>`, with `&part=<project number>`, and
`GET /v1/status?reads=<type>` is the same as JSON: `reads`, `part`, `asked`
(the collectors asked), `total`, `limit`, `targets` (each with `kind`,
`name`, `entry`, `rule`, `job`, `target`, `collector`, `member`,
`status_page`, `by`, `note` and `scrape`) and `failures`, why a collector
could not answer. An empty `reads` is answered `400`; a follower names the
leader, and its JSON is `partial`. Without such a collector the form is not
shown.
