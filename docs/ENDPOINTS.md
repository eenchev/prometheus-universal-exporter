# Endpoints

The exporter serves its endpoints over plain HTTP on `--web.listen-address`
(`:8080` by default). Which of them are served, and at which path, is set by
the [command-line flags](FLAGS.md).

| Path | Purpose |
| --- | --- |
| `/` | A landing page: the build, tiles of the collectors, the static targets with how many of them failed their last scrape, the OTLP export while it is on and whether it is failing, and the configuration, each linking where it leads, when the last reload put something in force and [what it changed](RUNNING.md#what-a-reload-changed), as a table, or that the last reload was refused, when, and of which file, while what was in force before it still is, and, when the static target file discovers targets, a tile of the targets they make with how many sources and rules there are and whether any were left out, and a banner naming the failing sources, and, read-only, which [groups of the self-metrics](SELF-METRICS.md#groups) are published, each on or off as `web.self_metrics.groups` sets it or by its default (in allocator mode without the `discovery` integration, which it then does not publish, since the Target Allocator asks the discovery sources; on its own without the `allocator` integration), and whether the OTLP export sends them too. |
| `/endpoints` | What each endpoint does, linked from the side menu under *Help*. |
| `/collectors` | The list of the collectors and, for the one chosen (`?collector=<name>`), a form that probes a target through it, taking its request parameters, forwarded headers and, when it forwards `Authorization`, a target credential. See [Probing from the browser](AUTHENTICATION.md#probing-from-the-browser). With `web.ui.debug` it also runs a collector, configured or written there in the playground (`?playground=1`), and shows each stage of its trip and the series it gives, on a pasted response or, at `full`, a fetched target. See [Debugging on the Collectors page](DEBUGGING.md#debugging-on-the-collectors-page). |
| `/debug/run` | With `web.ui.debug`: where the Collectors page posts each run, `POST` with a JSON body and `X-Debug-Run`, answered with the run's stages, series and report as JSON; any other method is answered `405`. See [Debugging collectors](DEBUGGING.md#debugging-collectors). |
| `/debug/decode` | With `web.ui.debug`: where the Collectors page posts a pasted body to pick values from, `POST` with a JSON body and `X-Debug-Run`, answered with what the collector's decoder reads in it as JSON; any other method is answered `405`. It makes no request to a target. See [Debugging on the Collectors page](DEBUGGING.md#debugging-on-the-collectors-page). |
| `/debug/series` | With `web.ui.debug`: the further series of a Collectors page's run whose series are more than its answer carries, `GET` with `?id=<id>&from=<byte>` and `X-Debug-Run`, a page at a time as JSON, for 10 minutes after the run. See [Debugging on the Collectors page](DEBUGGING.md#debugging-on-the-collectors-page). |
| `/debug/otlp` | With `web.ui.debug`: the OTLP endpoint test's page, linked from the sidebar under *OTLP* while `otlp.enabled` has an endpoint, with a button for each signal `otlp` exports; the test itself needs `web.ui.debug: full`. See [Debugging on the Collectors page](DEBUGGING.md#debugging-on-the-collectors-page). |
| `/debug/otlp-test` | With `web.ui.debug: full` and `otlp.enabled`: the endpoint test of `/debug/otlp`, `POST` with a JSON body and `X-Debug-Run`: one empty export sent to the configured OTLP endpoint, answered with what it answered as JSON. See [Debugging on the Collectors page](DEBUGGING.md#debugging-on-the-collectors-page). |
| `/debug/collector` | With `web.ui.debug`: a configured collector as the Collectors page shows it, `?name=<name>`, with `GET`: its YAML as its file writes it, credentials and file paths withheld, and at `full` the static targets scraped through it, as JSON. See [Debugging on the Collectors page](DEBUGGING.md#debugging-on-the-collectors-page). |
| `/probe` | Scrape a target through a collector. Takes `target` and `collector`, with `GET` or `HEAD`; any other method is answered `405`. With `web.ui.debug: full`, `&debug=true` answers with a report of the trip instead; see [Debug probes](DEBUGGING.md#debug-probes). A failed probe is answered its stage and its error without what the target answered; see [What a failed probe's caller is told](FAILURES.md#what-a-failed-probes-caller-is-told). A collector with `report_failures` answers it `200` with `http_exporter_probe_success 0` and the stage instead; see [Reporting failed probes as metrics](FAILURES.md#reporting-failed-probes-as-metrics). |
| `/self-metrics` | The exporter's own metrics, at `--web.self-metrics-path`, with `GET` or `HEAD`; any other method is answered `405`. See [Self-metrics](SELF-METRICS.md). |
| `/static-targets` | The latest results of the [static targets](STATIC-TARGETS.md), at `--web.static-targets-path`. `?targets=a,b` serves only the targets named; with `web.ui.debug: full`, `?debug=<name>` [reports one scrape](STATIC-TARGETS.md#debugging-a-static-target). |
| `/static-targets/status` | The status page: each static target's last scrape — when, how long, its result (success, partial, failed, stale result served, skipped by backoff, not yet scraped), the last error and whether it is backing off — the recent probes of each collector and target, the discovery sources and rules, and how the OTLP export is going, as an HTML page that refreshes itself every `?refresh=` interval or `web.ui.status_refresh`, or as JSON with `?format=json`, with `GET` or `HEAD`; `?format=fragment` is the page's content section alone. Always the static targets path followed by `/status`; served with or without static targets. See [Status page](#status-page). |
| `/-/reload` | `POST` or `PUT` reloads the configuration, with `--web.enable-lifecycle`, as either does Prometheus's own; any other method is answered `405`. See [Reloading on demand](RUNNING.md#reloading-on-demand). |
| `/health`, `/ready` | Kubernetes probes, and the exporter's own [`--healthcheck`](RUNNING.md#health-checks) for a container health check. `/ready` is `503` while OTLP exports keep failing (when `otlp.unready_after_failures` asks for it), the exporter is shutting down, or in allocator mode before the first bundle, not after a rejected reload; see [Readiness](RUNNING.md#readiness). Never authenticated. |

`/probe`, the self-metrics path and the static targets path answer
gzip-compressed when the client accepts it, as Prometheus does on every
scrape. So do the pages and the Collectors page's debug runs (`/debug/run`,
`/debug/decode` and `/debug/series`), for the browser, which accepts it too.

- They are compressed at `--web.gzip-level`, by default `1`, the fastest. An
  answer is compressed on every scrape and read once, and level `1`
  compresses in a fifth or less of the time that level `6` takes, for an
  answer at most about a tenth larger.
- `9` makes the smallest answers, for a scrape over a slow link.
- `0` answers uncompressed, whatever the client accepts (Prometheus accepts
  that as well), for when the network is cheaper than the exporter's CPU.

The self-metrics count the bytes of these answers before and after
compression, by endpoint ([Answer sizes](SELF-METRICS.md#answer-sizes)), the
pages' apart: they are no scrape's.

The HTML pages (`/`, `/collectors`, `/debug/otlp` and the status page) share one layout. A top bar over the whole width has the logo and name, which lead back to
the landing page, a chip for each page, *Overview*, *Status* and
*Collectors*, with the current one marked, and the theme button. A side menu, below the bar,
has the endpoints (the static targets, the status as JSON, the self-metrics,
`/health` and `/ready`), with `web.ui.debug` and OTLP export enabled an *OTLP*
group with the endpoint test's page, *Insights* with the
[pages of chained collectors and Google Cloud](#status-page) while the
configuration has such collectors, and *Help*: the documentation and the
endpoints page (`/endpoints`). A dropdown of more than 8 options, such as
the Collectors page's *Static target*, opens with a filter box: typing keeps
the options whose name holds the text. A table of more than 15 rows shows
the first 15 with a button under it that shows 15 more at each press; without
JavaScript it shows them all. The ☰ button folds the side menu
away on a wide screen, which the browser keeps for later visits; below
900 px wide the side menu is a drawer that the ☰ button opens below the bar,
and the button again or a tap or click outside it closes. ⌘K on a Mac, Ctrl+K elsewhere, opens a command
palette of the same links. A card's long explanation sits behind an ⓘ
button beside its title, which opens it in a popover; without JavaScript it
is a paragraph of the card. A hint of a keyboard or mouse shortcut names ⌘
on a Mac and Ctrl elsewhere, and is not shown on a touch screen. Its links,
like every link of the pages, are relative to the page, so they work behind
a reverse proxy that serves the exporter under a path of its own. Each
page's browser-tab icon is the project's logo, [`docs/logo.svg`](logo.svg),
carried in the page itself as a `data:` URL, so it costs no request of its
own.

The bar's theme button chooses the pages' colours, going from *Auto*, the
default, to *Light*, to *Dark* and back: *Auto*
follows the browser's light or dark preference, and *Light* or *Dark* holds
whatever it prefers. The choice is kept in the browser's local storage and
holds on every page and on later visits; where the browser keeps nothing,
as some private windows do, it holds until the page is left. Each page sets
it before it is first drawn, so it never shows in the other theme first,
and the status page's refresh keeps it. Without JavaScript the button is
hidden and the pages follow the browser.

On a member of a [Target Allocator](ALLOCATOR.md), the configuration comes
from the allocator, not from a file of the exporter, and the pages say so.
The Overview's *Configuration* tile reads *From the allocator*, with the
bundle in force and the member's name, after a dot that is green while the
allocator's latest bundle is in force and red when it was refused, could not
be written or its reload was rejected (the dot's tooltip says which), and
links the member's view on the allocator; its configuration card names the
allocator's address and links the member's view there. `/collectors` opens
with a banner that says the same, and says *from the allocator* once under
its list.

The status page, like the allocator's pages, writes each moment the same
way: in the browser's own time, with the time of day alone when it is today
and with the date otherwise. Its tooltip gives the moment in UTC and how long
ago it was, or how long until it, as for a backoff's end. A strip mark's
tooltip begins with its moment in the browser's time, followed by UTC.
Without JavaScript, the page shows each moment in UTC, as RFC 3339, as
`?format=json` does.

The pages, on the exporter and the allocator alike, are made to be used from
the keyboard and with a screen reader.

- The keyboard reaches every link, field and sortable heading in reading
  order, and whatever it focuses has the accent's outline.
- Text, muted text, links and the status colors have a contrast of 4.5:1 or
  more against every surface in both themes, and the accent and a field's
  border (a search box's or a select's) have 3:1 or more.
- A skip link leads to the page's content, and the side menu marks the
  section in view. See [Accessibility and keyboard](ACCESSIBILITY.md).
- A strip of ✓ and ✗ marks is read to a screen reader as its counts and its
  latest result, such as *last 4 scrapes, oldest first: 2 failed, 1
  success, 1 skipped by backoff; the latest skipped by backoff*, instead of
  as the symbols.
- The allocator's bars are images named by what they show.
- A filter's count of the rows that it keeps is announced as it changes.

Every endpoint except `/health` and `/ready` answers `403` to a request that
the browser marks as made by another site's page (`Sec-Fetch-Site:
cross-site` or `same-site`), with Basic Auth on or off, because a browser
sends the exporter's credential with such requests too. The exporter's own
pages, an address typed in, and clients that are not browsers, Prometheus
among them, pass, and so does a click on a link to a page that only shows:
the landing page, `/collectors`, the self-metrics, the static targets
without `?debug=`, and the status page. Over plain HTTP, where a browser
sends no `Sec-Fetch-Site` except to `localhost`, an `Origin` that is not the
exporter's is refused the same way. See
[Requests from other sites](AUTHENTICATION.md#requests-from-other-sites).

Without Basic Auth, the same endpoints also answer `403` to a request whose
`Host` is a name that [DNS rebinding](AUTHENTICATION.md#dns-rebinding) could
point at the exporter, unless `--web.allowed-hosts` lists it; an IP address,
`localhost`, a name of one label and names under `svc`, `local`, `internal`
and the other private suffixes pass.

## Switching the pages on and off

Everything about the web pages is set by `web.ui` in the configuration, not
by flags, so that a [reload](RUNNING.md#watching-the-configuration) switches
them in a running exporter:

```yaml
web:
  ui:
    enabled: true                       # false: no pages and no debugging
    debug: off                          # off, edit, full or dangerous
    debug_until: 2027-01-02T18:00:00Z   # a time to come: debugging ends then by itself
    status_refresh: off                 # off, or 30s to 24h
    show_gone: 1h                       # the allocator's diagram, 0 to 24h
```

| Key | Default | Meaning |
| --- | --- | --- |
| `enabled` | `true` | Whether the pages are served. With `false` each page, and everything under `/debug/`, answers `404`, and debugging is off whatever `debug` says. |
| `debug` | `off` | How far collectors can be debugged: `off`, `edit`, `full` or `dangerous` ([Debugging collectors](DEBUGGING.md#debugging-collectors)). |
| `debug_until` | none | A time, as `2027-01-02T18:00:00Z`, at which debugging goes off without a reload. The pages stay. A time that has passed is no error. |
| `status_refresh` | `off` | How often the status page, and the allocator's pages, [refresh themselves](#refreshing) when their URL does not say: `off`, or a duration in whole seconds from `30s` to `24h`. |
| `show_gone` | `1h` | How long the diagram of the [allocator's status page](ALLOCATOR.md#status-page) goes on drawing an exporter or an allocator instance that has gone, at most `24h`; `0` drops it at once. |

`/probe`, the self-metrics, the static targets, `/health`, `/ready` and
`/-/reload` are no pages and are served throughout.

**A change of `web.ui` alone touches nothing else.** The pages read their
settings from the configuration in force at every request, and what the
reload leaves as it was goes on: scrapes and probes in flight, the static
targets' schedule and last results, cached answers, kept connections, tokens
of logins, the self-metrics' counts and the OTLP export. The pages collect
nothing while they are off that they would not have when they are on: switched
on, they show the recent probes from before. The reload is logged with
`"changes":"settings changed: web.ui"`, and a line `web pages and debugging`
says what is in force since.

**`dangerous` is the exception.** It lets whoever opens the page run code on
the server, so it takes effect only in an exporter that starts with it. Set
by a reload it gives `full`, with a warning in the log
([Dangerous debug mode](DEBUGGING.md#dangerous-debug-mode)).

To have the pages in production only while you need them, run with
`enabled: false` and change the file when you do:

- **On a host**, edit the file and send `SIGHUP`, or run with
  `--config.watch-interval`.
- **With the Helm chart**, set `server.configWatchInterval`, such as `60s`,
  once; that first change rolls the pods. From then on a change of `web.ui`
  alone in `config.data` rolls none of them: they reload it within the
  interval and the minute or so that the kubelet takes to update the file.
  Without the watch a change rolls the pods, as any other does.
- **With the [target allocator](ALLOCATOR.md)**, change the configuration that
  the allocator serves. It switches its own pages at its next read of the
  files (`--config.watch-interval`, `1m`) and the exporters get the change
  with their bundle. No target moves.

`--web.allowed-hosts` stays a flag. It is a guard of every endpoint against
[DNS rebinding](AUTHENTICATION.md#dns-rebinding), `/probe` included, and not a
setting of the pages.

## Status page

For people who have no Prometheus to ask, the exporter serves a status page
at the static targets path followed by `/status`, `/static-targets/status` by
default, with or without static targets; the landing page links it. It moves
with `--web.static-targets-path`, so a `--web.self-metrics-path` on it is
refused. Its sections are:

- the targets, in two tabs:
  - the static targets, a row per target with how its last scrape went (see
    [Status page](STATIC-TARGETS.md#status-page) in Static targets), or a line
    saying none are configured;
  - the recent probes: the `/probe` requests the exporter answered, which is
    how Prometheus scrapes most setups;
- with `discovered_targets` entries or observers, the discovery sources,
  what discovery left out, and the
  [discovery rules](DISCOVERY-RULES.md#status-and-explanations) with a form
  that explains a rule's match (see
  [Status page](STATIC-TARGETS.md#status-page) in Static targets);
- the [OTLP export](#otlp-export): whether exports get through, or a line
  saying OTLP export is off.

Two kinds of collector have a page of their own, which the sidebar of every
page links under *Insights* while the configuration in force has such collectors.
In allocator mode the pages are the Target Allocator's instead, which shows
those of every exporter
([Chained collectors and Google Cloud](ALLOCATOR-RESULTS.md#chained-collectors-and-google-cloud)):
no link leads to the exporter's own, which only links the allocator's.

- *Chained collectors*, `?view=chains` of the status page: the last trip of
  each collector with `request.then`, step by step, a dropdown choosing the
  collector when there are several
  ([Chained requests](REQUESTS-PAGINATION.md#chained-requests));
- *GCP Cloud Monitoring*, `?view=gcpmonitoring`: each target's last scrape,
  each metric type's, the listings of prefixes kept, and each project
  billed's calls and series over the last minute and hour, with the series
  billed in a month at that rate and the `rate_limits` entries the calls are
  held to with this instance's share
  ([The page of its own](GCPMONITORING.md#the-page-of-its-own)).

While the last OTLP export failed, a line at the top of the page says so,
with the failed exports in a row and whether they made the exporter unready;
while a discovery source fails, a line there names it; and in allocator mode,
while the allocator keeps the exporter out of its members for request types
its build lacks, a line there names them
([Members and allocation](ALLOCATOR.md#members-and-allocation)).

The page writes a duration (an interval, the trace threshold, an age, how
long a scrape took) as Go does, with every unit that is zero left out: `1m`,
`1m30s`, `2h` and `1h30s` instead of `1m0s`, `1m30s`, `2h0m0s` and
`1h0m30s`. A duration under a second is written as `500ms`, and none as
`0s`. The JSON keeps Go's form, `"interval": "1m0s"`, and its ages and
durations in seconds.

An error, a target, a static target's labels or a probe's parameters longer
than 160 characters or three lines are shown by their start, ending in `…`,
with *Show all* under it, so one long error does not make its table as tall
as the text.

- *Show all* opens the whole text in a box over the page, with the time that
  it is from, *Copy* where the browser allows it, and *Close*. Esc or a
  click beside the box closes it too.
- The page is not refreshed while the box is open, so the text does not
  change under you: a refresh already on its way when the box opened is
  shown only when the box closes. The page refreshes when the box closes,
  at once if a refresh fell due meanwhile.
- Without JavaScript, *Show all* opens the whole text in place.
- The JSON has every value whole.

A last error stays shown after what failed succeeds again, so a failure in
the night can be read in the morning. So that it does not contradict the
result beside it, an error that a later success put behind is shown muted,
under the label *Earlier failure, recovered since*, with when it was and how
long ago, as `at 2026-11-02T07:58:39Z (35m ago)`. That applies to a static
target whose last scrape succeeded, a collector and target whose latest
probe succeeded, and the OTLP, log or trace export whose last export got
through. Its *Show all* works as any other. An error of something that is
still failing is shown as before.

In the JSON, `last_error_recovered` beside `last_error` says which: `true`
for an error that a later success put behind, and `false` for one of
something that is still failing. It is left out together with `last_error`.

### Refreshing

The page refreshes as a Grafana dashboard does.

- Its Refresh button fetches the page's content again and puts it in place,
  without reloading the page.
- Its auto-refresh selector does so every `30s`, `1m`, `5m`, `15m`, `30m`
  or `1h`, or not at all, `Off`. Nothing shorter than `30s` is offered: a
  Target Allocator's pages and an exporter's under it cannot be rebuilt
  faster with any use.
- Beside them, the page says once what time the data shown is from, in the
  browser's time, with the UTC time as its tooltip. The content's own "As
  of" line, in UTC, is for a page without JavaScript, and the script hides
  it.
- When a refresh fails (the exporter is restarting, or answers an error),
  the page says that it failed, why, and what time the data still shown is
  from. The next refresh tries again.

The interval chosen is kept in the page's URL, `?refresh=30s`, so a bookmark
or a shared link opens the page with it. A URL without one takes
`web.ui.status_refresh`, which is off by default. `?refresh=` takes `off` or a
duration in whole seconds from `30s` to `24h`, such as `90s`, which the
selector then lists in its place among the others. A shorter one, such as
an old link's `?refresh=5s`, refreshes every `30s`. Any other value is
ignored and the configured interval applies, so a mistyped link still shows the
page.

The page is not refreshed while its tab is hidden; back in view, it is
refreshed at once if a refresh fell due meanwhile. A refresh still waiting
for its answer is never overlapped: the tick that finds one is skipped.

A refresh fetches the page's own URL with `?format=fragment`: the content
section alone, without the bar at the top, rendered by the page's template
as HTML. It has the page's headers: `Cache-Control: no-store`, so nothing in
between keeps a copy, and the pages' Content-Security-Policy. The fetch goes
to the same origin, so the browser sends it with the Basic Auth credential
that the page was opened with and marks it `Sec-Fetch-Site: same-origin`,
which the
[refusal of requests from other sites](AUTHENTICATION.md#requests-from-other-sites)
lets through.

Without JavaScript the page still works: the Refresh button reloads it, and
the selector, with an Apply button, puts the interval in the URL, from which
the page reloads itself.

### Recent probes

Every probe that the exporter answers is recorded under its collector, its
target as the log shows it (with a credential in its URL withheld), and its
probe parameters: `param_<name>`, `path`, `method`, `body`, `message`,
`timeout` and the others that change the request, since each makes a
request of its own, a tenant or a path.

- A parameter's value is shown with anything that reads as a credential
  masked, including a URL's `user:password@`. The whole value is withheld
  when the parameter's name reads as a credential's (`param_token`), and the
  value is cut to 64 bytes.
- Forwarded headers (`header_<name>`) are not shown.
- A probe answered from the response cache, or by a trip that another
  identical probe started at the same moment, is recorded too, marked
  `cached` or shared: it is what Prometheus was given.
- A debug probe (`&debug=true`), or a run on the Collectors page, is not
  recorded, which the section says, nor is a probe refused for
  its parameters (`400`), nor one whose caller went away before it was
  answered.

Each collector and target has a row, the failing ones first, then in order of
collector, target and parameters:

- the collector, target and parameters. With `web.ui.debug: full`, a *debug*
  link beside the collector sends the probe again with `&debug=true` and
  shows its [debug report](DEBUGGING.md#debug-probes), when the row
  shows the probe as it was sent. A row whose target had a credential
  withheld, or a parameter withheld, masked or cut, has no link, because
  the page has nothing to send but what it shows;
- when its latest probe began, how long ago that was and how long it took;
- its result: `success`, `cached` (answered from the response cache),
  `partial` (answered, from the cache too, without all it was to read, with
  what was not read under *Last error*),
  `failed`, `refused by policy` (`allowed_targets` or `denied_targets`
  refused the target, `403`), `rejected by limit` (`max_concurrent_probes`
  or `--probe.max-concurrent` turned it away, `503`), `stale result served`
  (failed, and the last good result was served under
  `cache.stale_if_error`), or `backing off` (`failure_backoff` kept it from
  the target). Also whether it was shared, and the HTTP status that the
  exporter answered and the series that it gave: for a failed probe of a
  collector that sets `report_failures`, `200` and the series of
  `report_failures`;
- the results of its last 10 probes as a strip, oldest first: `✓` for
  success or cached, `!` for partial, `✗` for failed, refused or rejected, `~` for a stale
  result served, and `…` for backing off. Each mark's title has the probe's
  time, result and status;
- the error of the latest failed probe of the ten, and when that probe
  began. It is [shown as recovered](#status-page) when the latest probe
  succeeded, and otherwise as the static targets' errors are: the log's
  text, with every URL's credentials withheld (its userinfo too where the
  text only quotes the URL), anything else that reads as a credential
  masked, and cut to 2000 bytes. A failure is shown as the probe's caller
  was told it, without the values of the target's answer that it quotes or
  what is for the operator alone, such as what an [`sshexec`](SSHEXEC.md)
  command wrote to stderr
  ([What a failed probe's caller is told](FAILURES.md#what-a-failed-probes-caller-is-told)),
  unless `web.ui.debug` is `full`: the page is read by whoever may call
  `/probe`. A probe that panicked shows `the scrape panicked; the exporter's
  log has the panic`, the text that it was answered with; the panic's own
  text is only in the log.

A row is failing when its latest probe did not succeed: `success` and
`cached` are the successes. A summary line says how many collectors and
targets were probed and how many are failing.

The targets come from whoever may call `/probe`, so what is kept is bounded.

- The last 10 probes of each collector and target are kept, and no more than
  500 collectors and targets: the one probed least recently is forgotten
  when a new one comes.
- A target is cut to 512 bytes and the parameters to 512 bytes in all, so
  two probes that differ only past the cut, or in what is withheld, share a
  row.
- The errors kept take at most 500 × 10 × 2000 bytes, 10 MB, and far less in
  practice: a probe failing in the same way as the one before keeps a single
  text.
- The bounds are fixed; there is no flag for them.

Every probe answered is recorded, a cache hit as much as any, so recording
one is kept cheap. The row of a probe is remembered by the probe's cache
key, and a probe like one before it, as nearly every probe is, finds its row
by that key without its parameters being sorted and redacted again. Up to
1,024 such keys are remembered, each with its row's collector, target and
parameters bounded as above, under 1.1 MB in all. When that is full, they
are all forgotten together and remembered again as probes come.

A reload forgets the recent probes of every collector that it removes or
changes, as it does the rest of what is kept per collector. A probe of the
old definition that ends after the reload records nothing. A collector that
a reload leaves as it was keeps its rows.

`?format=json` serves the same as JSON: `probe_keys` and
`failing_probe_keys` beside the static targets' summary, and `probes`, an
array with an object per row and, in it, the row's probes, oldest first:

```json
{"generated_at": "2026-10-24T09:00:00Z", "allocator_mode": false, "targets": 0, "failing": 0, "not_yet_scraped": 0,
 "static_targets": [], "probe_keys": 2, "failing_probe_keys": 1,
 "probes": [
  {"collector": "billing", "target": "https://billing-eu.example", "params": "param_tenant=acme",
   "result": "failed", "failing": true, "shared": false,
   "last_probe": "2026-10-24T08:59:45Z", "last_probe_age_seconds": 15.1, "duration_seconds": 0.212,
   "status": 502, "series": 0,
   "last_error": "fetch https://billing-eu.example/v1/usage/acme: received HTTP status 503",
   "last_error_at": "2026-10-24T08:59:45Z", "last_error_recovered": false,
   "probes": [
    {"at": "2026-10-24T08:59:15Z", "duration_seconds": 0.198, "result": "success", "shared": false, "status": 200, "series": 41},
    {"at": "2026-10-24T08:59:45Z", "duration_seconds": 0.212, "result": "failed", "shared": false, "status": 502, "series": 0,
     "error": "fetch https://billing-eu.example/v1/usage/acme: received HTTP status 503"}
   ]},
  {"collector": "weather", "...": "..."}
 ]}
```

`params`, `last_error` with `last_error_recovered`, and a probe's `error` are
left out when empty.

The page shows nothing that the self-metrics, the series and the log do not.
It is protected by `web.basic_auth` like every endpoint, answers only `GET`
and `HEAD`, and every value on it is escaped. It shows the moment that it was
served, and refreshes as [Refreshing](#refreshing) describes.

In allocator mode, it says that it shows the static targets that the
allocator gave this replica, the probes that this replica answered and this
replica's OTLP exports. Each replica has a page of its own, and Prometheus
spreads its probes over them.

### OTLP export

With [OTLP export](OTLP.md) on, the section has a row for each signal:
metrics, logs and traces. On a narrow screen each row is a short block
instead, and the page moves between the two as the window is resized. The
address that the signals share is written once above the rows, each row
giving its path under it; signals with addresses of their own are each
written whole. What the exports carry is behind the heading's ⓘ, and the
retries and the reasons for drops show once there are any. The section
shows:

- the endpoint as `otlp.endpoint` has it, with its credentials withheld as a
  target's are: the URL's user and password are `redacted:redacted`, and the
  values of query parameters named like credentials (`token`, `api_key`, …)
  `<redacted>`; `otlp.headers` are never shown. Then the protocol, always
  `http/json` (OTLP/HTTP with a JSON body, the only one the exporter
  speaks), and `otlp.interval`;
- what the exports carry: the probes' results, the static targets with
  `export_via_otlp` (how many), and the exporter's own metrics, which go
  with every export;
- with [`otlp.exporter_instance`](OTLP.md#the-exporter-instance) on, the
  attribute every resource the replica sends carries and its value in force,
  the host name or the `--allocator.member` name when the configuration
  writes none;
- the last export: when it began, how long ago, how long it took with its
  retries, and its result: `success`, `failed`, or `partial success` when
  the endpoint took it but rejected some of its data points in its
  `partialSuccess`, with how many. Also the requests of it that were sent
  (`otlp.batch_max_size` and `otlp.batch_max_bytes` split an export), the
  data points that they carried, and the retries that it made;
- while the last export failed, when the last one that got through ended, or
  `never`;
- the failed exports in a row and, with `otlp.unready_after_failures` set,
  the readiness as `/ready` answers it, from the same reasons: `ready`, or
  `unready` with the reasons that `/ready` gives (the failed exports, the
  exporter shutting down, or, in allocator mode, no configuration yet). When
  the failed exports caused it, the page also gives since when: the end of
  the failed export that did (see [Readiness](RUNNING.md#readiness));
- the error of the last failed export and when that export began, in the column **Last error**. It is kept
  after exports get through again, and then
  [shown as recovered](#status-page), as a static target's is: the log's
  text, with every URL's credentials withheld, anything else that reads as
  a credential masked (a URL that an error quotes has every query value
  masked, as in the log), and cut to 2000 bytes. An export for which the
  endpoint refused a request is a failed export, and its error is the
  refusal's, such as `the OTLP endpoint answered 400`;
- the data points pending — waiting for the next export, not those of an
  export in progress — and `otlp.max_pending_points`;
- since the start: the data points sent; those dropped, by reason (refused by the
  endpoint, rejected in a `partialSuccess`, the oldest over
  `otlp.max_pending_points`, and those of the last export at shutdown when
  it failed); the retries; and the exports that succeeded and failed.

The numbers since the start are the
[self-metrics'](SELF-METRICS.md#otlp-export-status)
`http_exporter_otlp_points_sent_total`,
`http_exporter_otlp_points_dropped_total`,
`http_exporter_otlp_export_retries_total` and
`http_exporter_otlp_exports_total`, read where they are kept. The page
itself keeps only the last export's details and the last failure's error,
one record whatever the number of exports.

With [`otlp.logs`](OTLP.md#the-exporters-own-log) on, the row
**Logs** shows the export of the exporter's own log:

- its endpoint, with its credentials withheld as `otlp.endpoint`'s are, its
  level and its interval;
- when the last log export began, its result and the records that it
  carried, and, while it failed, the last export that got through;
- the failed log exports in a row, and the last failure's error and when
  that export began, shown as recovered once a log export got through after
  it;
- the records waiting and `otlp.logs.max_pending_records`;
- since the start: the records dropped, by reason (over the bound, refused
  or rejected by the endpoint, and of the last export at shutdown), the
  records sent, and the exports that succeeded and failed.

It says nothing about readiness, which the log export does not affect. A
reload that changes `otlp.logs.endpoint` starts its record again, as for
`otlp.endpoint`. With `otlp.logs` off, the row says `off`.

With [`otlp.traces`](OTLP.md#traces-of-slow-requests) on, the row
**Traces** shows the export of the traces of slow and failed probes
and scrapes, as **Logs** shows the log's. While no trace met the sampling
rules it says so in place of a last export. The rules and the traces kept and
dropped are folded under **Trace sampling**:

- its endpoint, with its credentials withheld, and its threshold;
- whether `errors` exports failed ones too, and whether `parent_based`
  exports those that the caller sampled;
- its `sample_ratio` as a percentage and its `max_per_second` (`no cap` where
  it is `0`), both behind the ⓘ and as **Sampling rules**, and its
  interval;
- since the start, the whole traces kept, by the rule that kept them (slow,
  failed, sampled by the caller, sampled by the ratio), and dropped, by
  reason (not sampled, over the rate cap, no room in the queue), as
  `http_exporter_otlp_traces_kept_total` and
  `http_exporter_otlp_traces_dropped_total` count them
  ([Which traces are exported](OTLP.md#which-traces-are-exported));
- when the last trace export began, its result and the spans that it
  carried, and, while it failed, the last export that got through;
- the failed trace exports in a row, and the last failure's error and when
  that export began, shown as recovered once a trace export got through
  after it;
- the spans waiting and `otlp.traces.max_pending_spans`;
- since the start: the spans dropped, by reason, the spans sent, and the
  exports that succeeded and failed.

It says nothing about readiness, which the trace export does not affect. A
reload that changes `otlp.traces.endpoint` starts its record again. With
`otlp.traces` off, the row says `off`.

The settings that the export is made with are folded under **Settings**, read
only: the timeout, the batch bounds, the compression, the retry jitter, the
service name, the scope and how metrics are named, and, for the signals that
are on, the log level and the trace propagation. The signals share the rest.
Each is the value in force, marked `(default)` when it is the default, and
its tooltip is its key in the configuration. No credential is shown: of
`otlp.headers` only how many there are, of `otlp.resource_attributes` only
the names, and of `otlp.tls`, for an `https` endpoint, only whether the
certificate is verified and whether a client certificate is presented. The
JSON has the same under `otlp.settings`.

A reload that changes `otlp.endpoint` shows the new endpoint at once, and
starts that record again: there is no last export, last success, failures
or error until the new endpoint's first export, just as the failures that
make the exporter unready start again. The numbers since the start go on, as
the self-metrics do. A reload that changes the other settings shows them at
once and keeps the record.

In the JSON the section is `otlp`, `{"enabled": false}` alone while OTLP
export is off, and otherwise:

```json
"otlp": {"enabled": true,
 "endpoint": "https://redacted:redacted@otel.example/v1/metrics?token=<redacted>&tenant=acme",
 "protocol": "http/json", "interval": "30s",
 "exported": {"probes": true, "static_targets": 2, "self_metrics": true},
 "allocator_mode": false,
 "exporter_instance": {"attribute": "pue.exporter.instance", "value": "exporter-7d9c5b6f4-x2kqp"},
 "failing": true,
 "last_export": {"started": "2026-10-24T08:59:30Z", "age_seconds": 30.2, "duration_seconds": 29.6,
  "result": "failed", "requests": 1, "data_points": 812, "rejected_points": 0, "retries": 4},
 "last_success": "2026-10-24T08:58:31Z",
 "consecutive_failures": 2,
 "unready_after_failures": 3, "readiness": "ready",
 "last_error": "Post \"https://redacted:redacted@otel.example/v1/metrics?token=<redacted>&tenant=<redacted>\": dial tcp 10.0.0.7:443: connect: connection refused",
 "last_error_at": "2026-10-24T08:59:30Z", "last_error_recovered": false,
 "pending_points": 812, "max_pending_points": 100000,
 "points_dropped": 0,
 "points_dropped_by_reason": {"refused": 0, "rejected": 0, "over_max_pending_points": 0, "last_export_at_shutdown": 0},
 "retries": 9, "exports_succeeded": 41, "exports_failed": 2,
 "logs": {"enabled": true,
  "endpoint": "https://redacted:redacted@otel.example/v1/logs?token=<redacted>&tenant=acme",
  "level": "info", "interval": "5s",
  "last_export": "2026-10-24T08:59:55Z", "last_result": "success", "last_records": 3,
  "last_success": "2026-10-24T08:59:55Z",
  "failing": false, "consecutive_failures": 0,
  "pending_records": 0, "max_pending_records": 10000, "records_sent": 4210,
  "records_dropped": 0,
  "records_dropped_by_reason": {"over_max_pending_records": 0, "refused": 0, "last_export_at_shutdown": 0},
  "exports_succeeded": 512, "exports_failed": 0},
 "traces": {"enabled": true,
  "endpoint": "https://redacted:redacted@otel.example/v1/traces?token=<redacted>&tenant=acme",
  "threshold": "1s", "errors": false,
  "parent_based": true, "sample_ratio": 0.01, "max_per_second": 20, "interval": "5s",
  "traces_kept_by_reason": {"slow": 52, "error": 0, "parent": 3, "ratio": 12},
  "traces_dropped_by_reason": {"not_sampled": 11870, "rate": 0, "queue": 0},
  "last_export": "2026-10-24T08:59:55Z", "last_result": "success", "last_spans": 14,
  "last_success": "2026-10-24T08:59:55Z",
  "failing": false, "consecutive_failures": 0,
  "pending_spans": 0, "max_pending_spans": 10000, "spans_sent": 931,
  "spans_dropped": 0,
  "spans_dropped_by_reason": {"over_max_pending_spans": 0, "refused": 0, "last_export_at_shutdown": 0},
  "exports_succeeded": 67, "exports_failed": 0}}
```

`exporter_instance` is left out while `otlp.exporter_instance` is off.
`shared_identity`, `{"others": 4, "names": ["exporter-1", …]}`, is there
while the allocator hears other exporters that push under the same identity:
how many, and the first three by name. The page then names them in a warning
at its top ([The exporter instance](OTLP.md#the-exporter-instance)).
`logs` is `{"enabled": false}` alone while `otlp.logs` is off. Its
`last_export`, `last_result`, `last_records`, `last_success`, `last_error` and
`last_error_at` are left out when there is nothing to say. So is `traces` while
`otlp.traces` is off, and its `last_export`, `last_result`, `last_spans`,
`last_success`, `last_error` and `last_error_at` are left out alike.

`failing` says that the last export failed.

- `last_export`, `last_success`, `last_error`, `last_error_at`,
  `unready_after_failures`, `readiness`, `unready_reasons` and
  `unready_since` are left out when there is nothing to say: `readiness`
  without `otlp.unready_after_failures`, `unready_reasons` while ready, and
  `unready_since` unless the failed exports are among the reasons (never
  while shutting down, which is then the only reason).
- `unready_reasons` are the lines of `/ready`'s body, such as
  `["the exporter is shutting down"]` or `["the last 3 OTLP exports failed"]`.
- `unready_since` is when the failed export that made the exporter unready
  ended: the Nth of the current run of failures under
  `otlp.unready_after_failures` N, whenever N was set. A reload that lowers
  N to the run's length or below shows the end of the new Nth failure at
  once, and one that raises it above the run's length shows `ready`.
