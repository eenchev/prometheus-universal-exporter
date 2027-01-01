# Failed probes

What happens when a probe fails: which stage failed, what its caller is
told, how a failed probe can be reported as series instead of an error,
and how the exporter backs off from a target that keeps failing.

## Contents

- [When a stage of the probe fails](#when-a-stage-of-the-probe-fails)
- [What a failed probe's caller is told](#what-a-failed-probes-caller-is-told)
- [Reporting failed probes as metrics](#reporting-failed-probes-as-metrics)
- [Backing off from failing targets](#backing-off-from-failing-targets)

## When a stage of the probe fails

`error_handling` covers the stages before any metric: fetching (reaching an
`http` target and its HTTP status, or reading a `localfile` file), decoding
the response, and the transform as a whole. It uses the same words as
`error_mode`:

```yaml
error_handling:
  on_fetch_error: fail        # the default for all three
  on_decode_error: fail
  on_transform_error: log
```

| Policy | The probe | Logged |
| --- | --- | --- |
| `fail` (default) | fails with `502 Bad Gateway` | yes, at error level |
| `log` | carries on without that stage's output, and counts as a success without [`report_failures`](#reporting-failed-probes-as-metrics) | yes, at warning level |
| `ignore` | carries on without that stage's output, and counts as a success without `report_failures` | only at debug level |

A probe that carries on is answered `200` with an empty exposition in the
format that the scrape asked for, exactly like a probe whose rules produced
no series: the text format's `Content-Type`, or OpenMetrics' own with its
closing `# EOF`, compressed when the scrape accepts gzip. An exposition is
identified by its `Content-Type`, so the answer is a valid exposition
although it holds nothing of the collector's. The scrape then succeeds,
which is the purpose of carrying on.

- The failure is still counted in the collector's
  [self-metrics](SELF-METRICS.md).
- The probe counts as a success, unless the collector sets
  [`report_failures`](#reporting-failed-probes-as-metrics), which makes it a
  failed probe that is answered `http_exporter_probe_success 0`.
- Nothing is kept in the [response cache](RUNNING.md#response-caching) or exported
  over OTLP.
- Carrying on is not a failure, so with
  [`cache.stale_if_error`](RUNNING.md#serving-the-last-good-result-when-the-target-fails)
  the last good result does not stand in for it, again unless the collector
  sets `report_failures`. The answer then holds the two freshness series
  that every answer of such a collector has, with
  `http_exporter_result_stale 0`, and nothing else.

A [static target](STATIC-TARGETS.md) follows the same policies.

- Under `fail`, its scrape fails: `http_exporter_target_up` is `0` and, with
  [`cache.stale_if_error`](RUNNING.md#serving-the-last-good-result-when-the-target-fails),
  the last good result is exported in its place.
- Under `log` and `ignore`, the scrape carries on as a probe does: the
  target is up, with nothing of the collector's to export, only its health
  series, and the scrape counts as a success.
- A metric rule with `error_mode: fail` fails the scrape whatever
  `on_transform_error` says, for a probe and a static target alike.

## What a failed probe's caller is told

A failed probe is answered with its stage and its error. That is all
Prometheus needs to mark the scrape as down, and it is what someone running
the probe by hand reads first. However, anyone who may call `/probe` may
name the target and the collector's request parameters, so what the target
answered is not theirs to read. The answer tells them what failed, and the
exporter's log has the full error. The following is withheld from the
answer:

- **Every value of the target's answer that an error quotes.** That includes
  the token that a decoder could not read (`expected float as value, got
  "..."`), a label value or a name from the document, a CSV header, a
  charset that the answer names, the start of a Graphite server's answer
  that is not render JSON, and a `tcp` server's
  [greeting](TCP.md#services-that-speak-first) that did not match. Each is
  replaced by `[withheld; in the exporter's log]`, and the rest of the error
  reads as it does in the log. The names of valid series are not withheld,
  because a successful probe answers them anyway.
- **What a library quotes of the answer**: an XML syntax error's names and
  entities, a TOML token, and a jq program's error on the answer (`cannot
  iterate over: string ("...")`, or a rule's own `error(...)`), which is
  answered as `the jq program failed on the answer: [withheld; in the
  exporter's log]`. Go's HTTP client quotes the first line of an answer that
  is not HTTP, such as an SSH or SMTP banner. That is withheld after
  `malformed HTTP response`, for a target and for a
  [login](AUTHENTICATION.md#when-a-login-fails) alike.
- **A script's traceback**: a [Python](PYTHON.md) transform that raised is
  answered with the exception's type and the line of the script it came
  from: `python transform failed: KeyError at line 3 of the script; the rest
  is in the exporter's log`. Its message and the source lines are derived
  from the data. What the interpreter wrote to stderr is reported as being
  in the log.
- **What a server said about a refusal**:
  - a login provider's answer
    ([When a login fails](AUTHENTICATION.md#when-a-login-fails));
  - a database's message, which is answered by its code
    ([SQL](SQL.md#errors-and-self-metrics));
  - a Kubernetes API server's message and its URL
    ([Permissions](KUBERNETES.md#permissions));
  - an S3 store's message, which names the principal and the account, and
    the message of the AWS SDK's credential chain
    ([S3](S3FILE.md#errors-and-self-metrics));
  - an [`sshexec`](SSHEXEC.md) command's stderr.
- **The operator's own accounts and addresses**: an LDAP bind's DN
  ([LDAP](LDAP.md)), and the addresses on the exporter's side of the
  network. Those are:
  - the address and port that a connection was made from
    (`read tcp [withheld; in the exporter's log]->10.1.2.3:443`);
  - the proxy that a request went through, with everything that a
    connection to it, or a SOCKS proxy's handshake, failed with;
  - the name server that a lookup asked;
  - the path of the [Unix socket](REQUESTS-CONNECTIONS.md#over-a-unix-socket) that a
    request went to.

  The address that the connection went to stays, because the caller named
  it.

An error over the 2,000 bytes to which every failure is cut is cut after the
withheld parts have been removed, so nothing withheld reaches the answer
through the cut. A rule under `error_mode: fail` is answered with its JSON
object, with the same text in `error`. The log, a
[debug probe](DEBUGGING.md#debug-probes)'s report and, with `web.ui.debug: full`, the
[status page](ENDPOINTS.md#status-page) show each error in full. The
self-metrics count failures by stage.

## Reporting failed probes as metrics

A failed probe is answered `502`, so Prometheus marks the scrape as down and
keeps no sample of it: an uptime check then has only `up` to alert on. With
`report_failures: true` on the collector, a probe is always answered `200`
with an exposition, as
[blackbox_exporter](https://github.com/prometheus/blackbox_exporter)
answers, and a failure is a value:

```yaml
collectors:
  - name: uptime
    report_failures: true
    request:
      type: http
      method: HEAD
      accept_status: [any]   # every status is the answer
    decoder:
      type: none             # no body is read
    transform:
      type: jq
    metrics:
      - name: site_status_code
        expression: $status
```

A probe that succeeds is answered with the collector's series, followed by:

```text
site_status_code 200
http_exporter_probe_success 1
http_exporter_probe_elapsed_seconds 0.012
```

A target that is down, refuses the connection, cannot be resolved, answers a
status the collector does not accept, or fails a stage in any other way is
answered:

```text
http_exporter_probe_success 0
http_exporter_probe_elapsed_seconds 0.003
http_exporter_probe_failed_stage{stage="http"} 1
```

- `http_exporter_probe_success` is `1` or `0`.
- `http_exporter_probe_elapsed_seconds` is how long this probe took, from
  its request to its answer. It is the duration that its
  [`http_exporter_probe_duration_seconds`](SELF-METRICS.md) histogram on
  `/metrics` observes, which is a separate series.
- `http_exporter_probe_failed_stage` names the stage that failed, the same
  one the log and the self-metrics name:
  - `http` for anything that failed in reaching an `http` target: its name,
    its connection or its TLS handshake;
  - `http_status`, `decode`, `transform` and `validation`;
  - `metric` for a rule with `error_mode: fail`;
  - another request type's own fetch stage: `dns`, `tls`, `file`, `grpc` and
    the others ([Request types](CONFIGURATION.md#request-types));
  - `panic` for a probe that panicked, in whatever stage. The log has it as
    `probe panicked` with its stack, and the status page and the
    self-metrics count it as failed.

Nothing of the error is in the answer, as nothing of the target's answer is
([What a failed probe's caller is told](#what-a-failed-probes-caller-is-told)).
The log has the error, as always, and so do a
[debug probe](DEBUGGING.md#debug-probes)'s report and the
[status page](ENDPOINTS.md#status-page). The key works the same for every
request type. The three series carry none of the collector's labels
(`transform.labels` and `metrics_prefix` apply to the collector's own
series); Prometheus adds the target's.
[Uptime probes](REQUESTS-RETRIES.md#uptime-probes) combines the key with the rest
of an uptime check of HTTP sites.

How `report_failures` interacts with other settings:

- **`error_handling` `log` or `ignore`** carries on past a failed stage as
  before ([When a stage of the probe fails](#when-a-stage-of-the-probe-fails)),
  but the probe is a failure. The answer says that the stage failed
  (`http_exporter_probe_success 0` with the stage), and so does everything
  else that counts probes, so that nothing disagrees with the answer:
  - the self-metrics count no success for it;
  - the status page shows it as failed, with its error;
  - the last good result stands in for it under `cache.stale_if_error`;
  - its trace is a failed one.

  It is logged as its policy says, at warning level under `log` and at debug
  level under `ignore`, and it is not cached. Without
  `report_failures`, such a probe is a success.
- **A rule with `error_mode: fail`** fails the probe in the `metric` stage.
  A rule under `log` or `ignore` that drops its series fails no stage, and
  the probe is a success.
- **[`cache.stale_if_error`](RUNNING.md#serving-the-last-good-result-when-the-target-fails)**
  answers the last good result in place of a failed trip, including a trip
  that carried on past a failed stage, with `http_exporter_result_stale 1`,
  plus `http_exporter_probe_success 0` and the stage. The series stand in
  while the target is failing.
- **[Response caching](RUNNING.md#response-caching)**: a cached answer is a success.
  The cache keeps only the collector's series; each answer has its own
  elapsed time.
- **[Shared probes](RUNNING.md#identical-probes-share-one-request)**: probes that share
  a trip each answer their own elapsed time.
- **[`failure_backoff`](#backing-off-from-failing-targets)**: a probe kept
  from the target fails in its fetch stage.
- **A probe refused by the target policy** (`403`), **one turned away by
  `max_concurrent_probes`** (`503`), one whose caller went away, and a
  caller's mistake (`400`) are answered as without the key. The target was
  not contacted, and they say nothing about it.
- **The self-metrics** count a failure as a failure, in
  `http_exporter_scrapes_total` against `http_exporter_scrape_success_total`
  and the other counters, and in the probe duration histogram. It is
  [logged](LOGGING.md) as any failure.
- **The [OTLP export](OTLP.md)** exports the collector's series.
  It exports nothing of a failed probe, including one that carried on past a
  failed stage, and never the three series. A stale result that stands in is
  exported as it is without the key. The trace of a failed probe is a failed
  one, which the `errors` sampling keeps, although the probe is answered
  `200`. Its `error.type` is the stage that failed, including `panic`,
  instead of the `502` or `500` it would have been answered with without the
  key. A stale result that stands in keeps `stale`, and a probe that
  `failure_backoff` kept from the target keeps `backoff`.
- **The [status page](ENDPOINTS.md#status-page)** shows that the probe
  failed, with its error, answered `200` with its series.
- **A [debug probe](DEBUGGING.md#debug-probes)** says that a probe would have answered
  `200` with `http_exporter_probe_success 0` in place of the failure or,
  where a stale result stands in, `200 with the last good result, 5s old,
  marked stale (cache.stale_if_error), with http_exporter_probe_success 0
  and the decode stage failed (report_failures)`. It shows the series.
- **[Static targets](STATIC-TARGETS.md)** are not changed by the key. A
  static target's scrape has `http_exporter_target_up` and its own
  self-metrics, and a collector that is both probed and named by static
  targets serves each in its own way.

While `report_failures` is set, the collector's rules must not produce a
series with one of the three names. A rule or a derived family exported
under one, after `metrics_prefix`, is refused when the configuration loads:

```text
collector "uptime" metric "http_exporter_probe_success" is exported as http_exporter_probe_success, which is reserved for the series report_failures adds to every probe's answer; rename the metric, or leave report_failures out
```

A series that a [Python](PYTHON.md) script or a `prometheus` transform
produces under one of the names fails the probe in the `validation` stage.

## Backing off from failing targets

A target that is down fails every scrape, and every scrape still goes to it.
A target that does not answer at all holds a trip slot (of
`max_concurrent_probes` and of `--probe.max-concurrent`) until its timeout,
on every scrape. A few dead endpoints can therefore keep the slots full and
turn away the probes of targets that do answer. `failure_backoff` stops
contacting a target that keeps failing, for a while:

```yaml
collectors:
  - name: inventory_api
    failure_backoff:
      after: 3      # consecutive failed scrapes before backing off; at least 1, 3 when omitted
      initial: 30s  # the first wait; 30s when omitted
      max: 10m      # the longest wait; 10m, or initial when that is longer, when omitted
      min_budget: 1s # the least budget a timed-out scrape must have had to count; 1s when omitted
```

After `after` consecutive failed scrapes of a target, its probes and
[static target](STATIC-TARGETS.md) scrapes fail immediately, without
contacting it, for `initial`. When the wait has passed, the next scrape goes
to the target. If it fails, the next wait is twice the last, up to `max`. If
it succeeds, the target is forgotten and every scrape goes to it again.

Only that one scrape goes to the target. While it is in progress, a probe
identical to it [shares it](RUNNING.md#identical-probes-share-one-request), and any
other scrape of the target, such as a probe of a collector with
`coalesce: false`, fails immediately, as during the wait. Without
`failure_backoff`, every scrape contacts the target. These are refused at
load: `after` below 1, an `initial` or `min_budget` that is not a positive
duration, and a `max` shorter than `initial`.

`failure_backoff: {enabled: false}` turns the backoff off: every scrape
contacts the target, as without the block. This is how a collector turns off
the backoff that its file's
[defaults](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file) give it. In a collector
without defaults it is equivalent to omitting the block, and a reload and
the response cache treat it as such. Keys written beside it are still
checked. `enabled` defaults to true.

**What counts as a failed scrape.** A failed scrape is one whose fetch
failed: the connection was refused or reset, it timed out, TLS failed, the
target answered a status the collector does not
[accept](REQUESTS-RETRIES.md#accepting-other-statuses), or the request type's own
fetch failed, such as a file that is not there or a query a database
refused. A target that answered something the decoder or the transform could
not read is up, and counts as a success.

These scrapes count as neither, because they say nothing about the target:
one that [`allowed_targets` or `denied_targets`](REQUESTS-CONNECTIONS.md#restricting-targets)
refused, one that `max_concurrent_probes` or `--probe.max-concurrent` turned
away before it started, one that found none of the exporter's own
[connections](REQUESTS-CONNECTIONS.md#the-most-connections-at-once) free in
time, and one cancelled because every probe waiting for it
went away.

**The budget floor.** A scrape that timed out (ran out of its budget) does
not count either when that budget was below `min_budget`. Such a scrape
neither counts as a failure nor resets the failures before it.

- A probe's budget comes from its caller: Prometheus's scrape timeout, less
  `--probe.timeout-offset` ([Probe deadlines](RUNNING.md#probe-deadlines)). The budget
  is not part of what identifies a target. Without the floor, anyone who can
  reach `/probe` could send a few probes that ask for less time than the
  target needs to answer, and make it back off for every probe and static
  target scrape that shares its state.
- The budgets Prometheus gives are above the floor, so a target that does
  not answer at all still backs off. Raise `min_budget` towards the scrape
  timeout to be stricter about what counts.
- A static target's scrape has its interval as its budget, and the floor
  applies to it in the same way.
- A failure that is not caused by the deadline (a refused connection, TLS, a
  status the collector does not accept, the target's own error) counts
  whatever the budget. So does a timeout of the probe's `timeout` parameter,
  which is part of the key.

A scrape kept from the target fails as its fetch would have, in the fetch
stage, with:

```text
http://10.0.0.7:8080/stats is backing off after 3 consecutive failed scrapes; next try after 2026-10-23T09:14:05Z
```

Everything that applies to a failed fetch therefore applies to it:

- A probe is answered `502` under `error_handling.on_fetch_error: fail`, or
  carries on under `log` and `ignore`
  ([When a stage of the probe fails](#when-a-stage-of-the-probe-fails)), and
  [`cache.stale_if_error`](RUNNING.md#serving-the-last-good-result-when-the-target-fails)
  answers it with the last good result.
- A static target's scrape is `up` 0, or serves its last good result marked
  stale.
- Such a scrape takes no trip slot, sends nothing, and leaves
  `http_exporter_scrape_http_status_code` and
  `http_exporter_scrape_response_bytes`, of the [`details` group](SELF-METRICS.md#groups), describing
  the last real request.
- Its failure is logged like any failure, and its repeats are one failure
  to the [log](LOGGING.md#repeated-failures), however its count and time
  change. A target that starts to back off is logged once at warning level,
  with its failures and the time of its next try.

**How a target is identified.** A target is identified in the same way that
the [response cache](RUNNING.md#response-caching) identifies probes: by the
collector's definition, the target, the probe parameters and the forwarded
headers. Probes with different `param_<name>` values back off separately,
and a static target and the identical probe share one state.

A collector remembers at most 10,000 targets that have failed, and as many
more as there are static targets, and forgets
the one that failed longest ago first, because probe targets come from the
query string. A target is forgotten as soon as a scrape of it succeeds, and
a reload that removes or changes the collector forgets all of them. The
state is in memory, per exporter process.

A [debug probe](DEBUGGING.md#debug-probes) or run always contacts the target and does
not change the backoff. Its report says when the target is backing off, and
until when.

`http_exporter_backoff_skipped_total` counts the scrapes answered without
contacting their target, and `http_exporter_targets_backing_off` counts the
targets from which the collector is currently withholding scrapes
([self-metrics](SELF-METRICS.md#collector-metrics)). Both are `0` without
`failure_backoff`.
