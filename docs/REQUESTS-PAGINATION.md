# Target requests — Pagination, chained requests, rate limiting and TLS

This is a part of [Target requests](REQUESTS.md), whose
[Contents](REQUESTS.md#contents) lists the sections of every part.

---

## Pagination

An API that pages its answer gives one request only the first page. With
`request.pagination` an `http` collector also fetches the following pages
and merges them into one JSON document: the first page, in which the array
that holds its items, `items`, holds the items of every page in order. The
decoder, the rules and the limits then read that document as the answer, so
a collector written for one page reads every page unchanged.

```yaml
request:
  type: http
  path: /orgs/acme/repos
  query:
    per_page: "100"
  bearer_token_file: /etc/secrets/github-token
  pagination:
    type: link    # follow the Link header's rel="next"
    items: .      # each page is an array of repositories
    max_pages: 20
transform:
  type: jq
metrics:
  - name: github_repos
    expression: length
  - name: github_repo_stars
    items: .[]
    expression: .stargazers_count
    labels:
      - name: repo
        expression: .name
```

GitHub answers the first page of `/orgs/acme/repos` with

```text
Link: <https://api.github.com/organizations/1/repos?per_page=100&page=2>; rel="next",
      <https://api.github.com/organizations/1/repos?per_page=100&page=7>; rel="last"
```

and the collector requests page 2, then each page that its `Link` names,
until a page names none. `github_repos` is the number of repositories on all
pages, not only on the first.

`type` sets how the next page is found:

| `type` | The next page | Needs |
| --- | --- | --- |
| `link` | The URL of the `Link` header's `rel="next"` (RFC 8288), absolute or relative to the URL the page was read from, after its redirects. | — |
| `next_url` | The URL the jq expression `next` reads from the page, absolute or relative to the same URL. | `next` |
| `cursor` | The first page's URL with the value `next` reads from the page in the query parameter `param`. | `next`, `param` |
| `page` | A page number in `param`: `start`, 1 by default, on the first page, one more on each. An API that numbers its pages from 0 is paged with `start: 0`. | `param` |
| `offset` | An offset in `param`: `start`, 0 by default, on the first page, moved on by the number of items each page held, or by `size`. `size: 0` is `size` left out. | `param` |

```yaml
pagination:              # {"data":{"hosts":[...]},"links":{"next":"/api/hosts?page=2"}}
  type: next_url
  next: .links.next
  items: .data.hosts
```

```yaml
pagination:              # {"items":[...],"meta":{"next_cursor":"dXNlcjo0Mg=="}}
  type: cursor
  next: .meta.next_cursor
  param: cursor          # ...&cursor=dXNlcjo0Mg==
  items: .items
```

```yaml
pagination:              # /tickets?page=1, ?page=2, ... until a page has no tickets
  type: page
  param: page
  items: .tickets
```

```yaml
pagination:              # /events?offset=0, ?offset=50, ... with limit: "50" in request.query
  type: offset
  param: offset
  items: .events
```

- `items` is a jq path, such as `.items`, `.data.results` or
  `.data[0].rows`, or `.` for a page that is an array. An expression that
  names no place, such as `.items | length`, is refused when the
  configuration loads. A page whose items array is missing or `null` has no
  items.
- `next` is any jq expression over the page, with `$headers` and `$status`
  as in a [rule](REQUESTS-RETRIES.md#accepting-other-statuses), so a cursor sent in a header is
  `$headers["x-next-cursor"]`. It gives the next URL or cursor as text (a
  cursor may also be a number), and `null`, `false` or `""` when there is no
  next page.
- `param` replaces a parameter of that name in the target's own query.
  `request.query` may not set it, because the pagination sets it on every
  page.

- Leave `size` out unless the API leaves entries out of a page after it has
  counted them, as one does that hides what the account may not see. An API
  that answers fewer items than it is asked for, 100 for a `limit` of 500,
  would have the items between skipped with `size: 500`, without an error.

**Where the pages end.** The pages end at the first page that names no next
one: no `rel="next"`, a `next` that gives `null`, `false` or `""`, or, for
`page` and `offset`, a page whose items array is empty or missing. They also
end at `max_pages`, which is 10 by default and at most 1000, including the
first page.

A trip that stops at `max_pages` while the last page named another one, or
for `page` and `offset` held items, is not a failure. It is answered with
the pages it fetched, counted in
`http_exporter_pagination_max_pages_reached_total`, and logged at warn
level, once and then sparingly while it repeats, until a trip fetches every
page again. Every page fetched is counted in
`http_exporter_pages_fetched_total` (see
[self-metrics](SELF-METRICS.md)).

**Each page is the collector's request.** It has the same method, body,
headers, credentials, TLS settings, retries and redirect rules, and the same
[`allowed_targets` and `denied_targets`](REQUESTS-CONNECTIONS.md#restricting-targets), checked on
each page's connections. The target names the next page, and that page is
sent the collector's credentials. A next page that leaves the target's
origin (its scheme, host or port) therefore fails the trip before it is
requested. So does one that names a page already fetched, which would loop.

**A page given twice.** For `page` and `offset`, a page that holds the same
items as the one before it fails the trip: the target does not know `param`
and answers its first page every time, or answers its last page again to a
request past the end, and the items would be counted more than once. For an
API of the second kind that says on a page how many there are, use `cursor`:

```yaml
pagination:              # {"tickets":[...],"page":2,"pages":7}
  type: cursor
  param: page
  next: if .page < .pages then .page + 1 else null end
  items: .tickets
```

**Behind a `Host` header.** A target reached by its address with a
[`Host` header](REQUESTS.md#the-host-header), the collector's or a static target's,
writes its links with that `Host`: `https://10.0.0.5/items` with
`Host: api.example` is answered with
`Link: <https://api.example/items?page=2>; rel="next"`.

- A next page on the virtual host of the `Host` (the target's scheme, and
  the port of the `Host`, or the scheme's default when it names none) is
  also on the target's origin. It is fetched as the first page was: from
  `https://10.0.0.5/items?page=2`, with `Host: api.example`.
- `api.example` is never looked up. What it resolves to may be another
  server, which the target's `allowed_targets` and `denied_targets` were not
  checked against, and it would be sent the collector's credentials. At the
  target's address the page stays on the host that the policy allowed, at
  the virtual host that the configuration chose.
- A next page on another port or scheme of the virtual host, or on any other
  host, still fails the trip.

**Limits.** The probe's `timeout`, and the scrape's deadline, cover all
pages together. The response limit (`max_response_bytes`) applies to each
page, to the pages together, and to the merged document.

**JSON only.** The pages are read as JSON. A collector with
`request.pagination` decodes with `json`, which is what an omitted
`decoder.type` becomes; any other decoder is refused when the configuration
loads.

- A first page that is not JSON, or that is answered with a status that the
  collector does not [accept](REQUESTS-RETRIES.md#accepting-other-statuses), is the answer as
  it would be without pagination, and fails in the `decode` or the
  `http_status` stage.
- A later page with such a status fails the trip in the `http_status` stage
  with that page's status and body, and the error names the page: `received
  HTTP status 503 on page 3 of request.pagination,
  https://api.example.com/tickets?page=3`.
- A later page that is not JSON, items that are not an array, and a `next`
  that gives something other than text or a number fail the trip in the
  fetch stage, with an error that names the page.
- An answer of one page is the page as it came, byte for byte. An answer of
  several pages is the merged document written again as JSON, with the other
  keys, the status and the headers of the first page.

A [debug probe](DEBUGGING.md#debug-probes) lists every page's request
with its number, `(page 2)`, and says how many pages the response is merged
from and whether the pages stopped at `max_pages`. A static target of the
collector pages through its own target and path in the same way.
`request.pagination` belongs to the collector: a static target cannot set
it, and a probe parameter cannot change it.

## Chained requests

Some APIs need more than one request for one answer: a request reads an
ID, and a second request sends it; or a list request reads names, and one
more request is made for each name. With `request.then`, an `http`
collector makes up to 13 requests per trip, all to its one target: its own
request, which is the chain's first and is named `first`, then up to 12
steps in order. A request can send values read from the answers before
it.

```yaml
collectors:
  - name: gitlab_pipeline
    request:
      type: http
      path: /api/v4/projects/{{param_project}}
      extract:
        id: {json: .id}
      then:
        - name: pipelines
          path: /api/v4/projects/{{chain.id}}/pipelines
          query:
            ref: main
            per_page: "1"
    transform:
      type: jq
    metrics:
      - name: gitlab_last_pipeline_success
        description: 1 when the last pipeline of main succeeded.
        expression: 'if .[0].status == "success" then 1 else 0 end'
```

Probed with `param_project=group%2Fapp`, the collector asks
`/api/v4/projects/group%2Fapp`, reads the project's numeric `id` from the
answer, then asks `/api/v4/projects/42/pipelines?per_page=1&ref=main`. The
last step's answer is the response, which the decoder and the rules read
as any `http` answer.

A step with `for_each` is a fan-out: it makes one request per entry of a
list read earlier. This collector reads every Jenkins job, then each job's
last build:

```yaml
collectors:
  - name: jenkins_jobs
    request:
      type: http
      path: /api/json
      query: {tree: "jobs[name]"}
      extract:
        jobs: {json: '[.jobs[].name]'}
      then:
        - name: last_build
          for_each: jobs
          path: /job/{{each}}/lastBuild/api/json
          concurrency: 4
          max_items: 200
          on_item_error: skip
    answer: all
    transform:
      type: jq
    metrics:
      - name: jenkins_last_build_seconds
        description: Duration of each job's last build.
        items: .last_build[] | select(.body)
        expression: .body.duration / 1000
        labels:
          - name: job
            expression: .each
```

With `answer: all`, the response is one JSON document of every answer,
keyed by step name:

```json
{"first": {"status": 200, "body": {"jobs": [{"name": "api"}, {"name": "web"}]}},
 "last_build": [{"each": "api", "status": 200, "body": {"duration": 81000}},
                {"each": "web", "error": "received HTTP status 404"}]}
```

### The keys of a step

| Key | Default | What it does |
| --- | --- | --- |
| `name` | required | Unique in the collector: lower-case letters, digits and `_`, not `first`. It names the step in errors, self-metrics and the document. |
| `when` | none | A jq expression over the values read so far: the step is made when it gives `true` and skipped when it gives `false` ([A step made on a condition](#a-step-made-on-a-condition)). |
| `method` | `GET`, or `POST` with a body | `GET`, `HEAD`, `POST`, `PUT` or `PATCH`. |
| `path` | the first request's path | A path on the target, joined to it as `request.path` is. It names no scheme and no host. |
| `url` | none | One placeholder of a link a step read, alone, such as `"{{chain.next}}"`, in place of `path`. |
| `query` | none | The step's query parameters, after the query the target's URL has, which every step with a `path` sends. The collector's `request.query` is the first request's alone. With `url`, they are added to the link's query, which is otherwise sent as it is written, each in place of one of the same name. |
| `headers` | the collector's | Added to the collector's headers, each replacing one of the same name. Not `Authorization`, nor the header a login sends its token in. |
| `body`, `form`, `json` | none | At most one: a body written as `request.body` is, a form, or a JSON object of text values. |
| `accept_status` | the collector's | The statuses that count as an answer for this step. |
| `forwarded_headers` | `true` | `false` sends the step none of the forwarded headers — the `header_<name>` probe parameters and those `request.forward_headers` lets through — but a forwarded `Authorization`, the collector's credential, and a forwarded `Host`, which keeps the step on the first request's virtual host. |
| `extract` | none | The values read from this step's answer. |
| `for_each` | none | The name of a list value read earlier: one request per entry. |
| `concurrency` | `4` | With `for_each`: how many of its requests run at once, 1 to 16. |
| `max_items` | `100` | With `for_each`: how many entries are asked for, 1 to 1000. The rest are left out, counted and logged; the trip still succeeds. |
| `on_item_error` | `fail` | With `for_each`: `fail` ends the trip at an item that fails; `skip` keeps the item in the document as an error and goes on. |

Every step uses the collector's TLS settings, proxy, `ip_family`,
`new_connection`, retries, rate limit and credentials. A step sets none of
them itself.

### Values and placeholders

`request.extract`, and a step's `extract`, read named values from an
answer, at most 16 per step. A value is read as a [steps
login](AUTHENTICATION.md) reads one, from exactly one place:

| Key | The value is |
| --- | --- |
| `regex` | the first group of the first match on the body, or the whole match without a group |
| `json` | what a jq expression gives of the body read as JSON: text, a number, true or false, or a list, which `for_each` goes over |
| `form` | a field of the body read as a form |
| `header` | a header of the answer |
| `cookie` | the value of a cookie the answer sets |

A value that is not found, or is empty, fails the step that reads it:
`step "first": value "id" was not found in the answer`. With `optional:
true` it is the empty text instead. With `secret: true` it is shown as
`***` wherever the exporter shows it: in the debug report and the
workflow diagram, in a step's URL and headers, in an error, and in a
request's span. No value is ever written to the log, secret or not, but
for the URL of a request at debug level, in which only a secret one is
masked.

A later step sends a value as `{{chain.<name>}}`, in its `path`, `query`,
`headers`, `body`, `form` and `json` values, and its `url`. A value is
escaped as its place needs: as one path segment in `path`, as a query value
in `query`, as written in a header, and in `body` as its filter says, such
as `{{chain.id|json}}`. A list value is written as its JSON text. In a
fan-out step, `{{each}}` is the entry, `{{each.<field>}}` a field of an
entry that is an object, and `{{each_index}}` its place, from 0. An entry
that has no value for one the step sends, because the field is missing or
null, or is empty in the `path`, fails its item, and no request is made for
it: `/jobs/{{each.id}}` without the `id` would ask for the list instead. A
step whose `path` sends an `optional` value that was not found fails the same
way, before any request. For
a field that may be missing, give the list a default, such as
`{json: '[.jobs[] | .branch //= "main"]'}`. The values
a fan-out step reads are lists, one entry per item, and empty when it had
no entry. `{{param_<name>}}` and
the [clock placeholders](REQUESTS-PATH-PARAMETERS.md#dates-and-times) work in every step.

A fan-out over an empty list makes no request, and is a step that went
through. A `for_each` value that is not a list fails the step.

The load refuses a value that a step sends before a step reads it, a value
that no step sends, fans out over or reads in its `when`, and `{{each}}`
outside a fan-out step. A value lives for one trip.

### A step made on a condition

A step with `when` is made only when its condition holds. This collector
wakes a device that sleeps, then reads it either way:

```yaml
collectors:
  - name: device
    request:
      type: http
      path: /api/devices/{{param_id}}
      extract:
        state: {json: .state}
      then:
        - name: wake
          when: $chain.state == "asleep"
          method: POST
          path: /api/devices/{{param_id}}/wake
        - name: data
          path: /api/devices/{{param_id}}/data
    transform:
      type: jq
    metrics:
      - name: device_battery_ratio
        expression: .battery / 100
```

- `when` is a jq expression. It reads a value of the steps before it as
  `$chain.<name>`, text, a number, true or false, or a list, as `extract` read it, and a
  probe's parameter as `$params.<name>`; no other variable of a rule. It must
  give `true` or `false`: anything else, such as the text of a value, fails
  the step before any request.
- A step that is skipped makes no request, fails nothing and is counted in no
  self-metric. The debug report and the workflow diagram show it as
  `skipped`, with its condition, and `$steps` leaves it out.
- With `answer: all`, a skipped step is `null` in the document, and a skipped
  fan-out `[]`. With `answer: last`, the last step cannot have a `when`: its
  answer is the response.
- On a fan-out, `when` is asked once, for the whole step. To leave entries
  out, leave them out of the list: `{json: '[.jobs[] | select(.enabled)]'}`.
- The values a skipped step would have read are not found: `null` in a later
  `when`, no entries for a later `for_each`, and the empty text where they are
  `optional`. A later step that sends any other fails, `step "detail": path
  sends {{chain.job}}, which step "wake" reads and was skipped`; give it a
  `when` of its own, such as `$chain.job != null`.

### One target only

Every request of a chain goes to the target's origin: the scheme, host and
port of the first request's URL.

- A step's `path` names no scheme and no host; `//x.com/a` is refused when
  the configuration loads.
- A step's `url` is a link read from an answer, resolved against the URL of
  that answer. A link to another origin fails the step in the
  `target_policy` stage: `step "detail": the link "https://x.com/a" leads
  to another origin than the target's, https://api.example; a chain asks
  one target only`. The one exception is a link that names the virtual
  host the request's `Host` header asks for, which is asked of the
  target's address with that `Host`, as a [next page](#pagination) is.
- In a collector with `request.then`, every request, the first included,
  follows a [redirect](REQUESTS-CONNECTIONS.md#redirects-and-http2) only to the target's origin,
  and `request.redirect_trusted_hosts` is refused.
- A target given by its address with a `Host` header keeps that `Host` on
  every step.
- `allowed_targets` and `denied_targets` are checked for the target and
  apply to every step.
- A `request.login` still goes to its own `url`, such as a sign-on host. It
  is authentication, not a step of the chain.

### The answer

`answer: last`, the default, makes the last step's answer the response:
its status, headers and body, read by any decoder. The earlier steps only
give values. A fan-out step, or one with a `when`, cannot be the last step
under `answer: last`.

`answer: all` makes one JSON document of every answer. The decoder is
`json`; another is refused. Each answer must be JSON, or the step fails. A
step is `{"status": …, "body": …}`, a `HEAD` step's body is `null`, and a
fan-out step is a list in item order of `{"each": …, "status": …, "body":
…}` or `{"each": …, "error": "…"}`. A step its `when` skipped is `null`,
a skipped fan-out `[]`. `$status` and `$headers` are the first
request's.

### Time, retries and the response limit

The whole chain shares one budget: the probe's deadline, or a static
target's interval. A probe's `timeout` bounds the chain, not each request.
A fan-out that the deadline cuts short fails saying how far it got: `step
"last_build": the trip's deadline came after 12 of 40 items`. For a fan-out
of more than a few dozen items, scrape a [static
target](STATIC-TARGETS.md) with `cache.ttl` rather than a probe, which
Prometheus's scrape timeout bounds.

Retries are per request. A `POST`, `PUT` or `PATCH` step is retried only
with `retry.non_idempotent`. The collector's rate limits count every
request. `max_response_bytes` bounds each answer, and the document of
`answer: all` as it is built: a fan-out whose answers pass it together fails
the trip, whatever `on_item_error` says, without asking for the rest. The
values a trip reads are held to `max_response_bytes` together too, counted as
the text a placeholder writes, under `answer: last` as well. The headers and
URLs a fan-out holds of its items, for `$steps`, are held to 16 MiB together.

### Credentials, logins and cookies

Every step sends the collector's credentials, signed with
`request.signature` or `request.aws_sigv4` when the collector signs. A
`request.login` sends every step the token it keeps, as it does for one
request, and logs in only when that token has expired. A `401`, or a
status in `login.relogin_on`, at any step logs in again and sends that
request once more, at most once per trip. Fan-out items that were sent at
once with the refused token share that one login, and each is sent again. When
that login fails, the trip makes no other: the items left fail with its error,
so a wrong password is not sent once for each of them. The steps of a trip
share a cookie jar: a cookie that one answer sets is sent with the later
steps. The jar starts empty at each trip.

### What a chain does not take

`request.then` is refused beside `request.pagination`,
`request.redirect_trusted_hosts` and `cache.revalidate: true`, and in any
request type but `http`. A chained collector's cached result is never
revalidated: one answer's validators cannot speak for the others. A static
target cannot set `then`, `extract` or `answer`.

A probe's parameters that change the request, such as `path`, `method` and
`body`, change the first request alone, and `path` also the steps that
leave `path` and `url` out, which ask the first request's path.
`param_<name>` values fill every step. Forwarded headers, `header_<name>`
among them, go with every step but one that sets `forwarded_headers:
false`, such as a step of an API that refuses a header the first request
needs. The cache, shared trips and `failure_backoff` work on the whole
chain, which is one trip.

### Errors, self-metrics and the debug report

A failed step fails the trip in the stage a request's failure has, and the
error starts with the step, and for a fan-out item with its place: `step
"last_build" item 3 of 40 ("web"): received HTTP status 404`. The log line
adds `step`, `item` and `items`. Under `on_item_error: skip`, the items
that failed are summed in one warning, `step "last_build": 3 of 40 items
failed and were skipped`, logged once and then sparingly while it repeats. With `report_failures`,
`http_exporter_probe_failed_stage` has a `step` label.

The [self-metrics](SELF-METRICS.md#chained-requests) count each step by
name. jq and yq read each request as `$steps`, and a Python script as
`steps` (see [CONFIGURATION](METRICS.md#steps-of-a-chain)).

A [debug probe](DEBUGGING.md#debug-probes) lists the chain, one line
per step, with the values each read; a value marked `secret` shows as
`***`. Each of its requests names its step, and a fan-out item its place:
`GET https://ci.example/job/web/lastBuild/api/json (step last_build, item
2) -> 404 Not Found`. An item in flight when another item failed the step
under `on_item_error: fail` is cancelled, and its request says so,
`-> cancelled: another item failed first`: the Collectors page's timeline draws
it grey, not as a failure, and the request the trip failed on red, whatever
its answer. An [exported trace](OTLP.md#traces-of-slow-requests) has a
`chain.step` span for each step, holding its requests' spans; the step and
the request the trip failed on carry its failure, and a cancelled item's
request has no error, only the note. The Collectors page and the *Chained collectors* page draw it as a workflow: a block
per step, with arrows between them. A step that went through is green; one
that failed or timed out is red, with its error inside; a fan-out is a
stacked block, amber when its failed items were skipped, that counts the
items of its list (those `max_items` kept), how many went through and
failed, how many in flight were cancelled when another failed, and, when an
item failing under `on_item_error: fail` stopped those
not begun, how many were not asked; a step its `when` skipped is grey, with the
condition; a step not reached is grey and dashed.
Each block also says its state in words. On a phone the steps are cards, one
below the other, with text of full size. *Chained collectors*, under *Insights* in the sidebar, draws each chained collector's last trip, and says what made it: a
scrape of a static target, which it names, or a probe, with the target. With
several chained collectors a dropdown chooses the one drawn, at first one
whose last trip failed, if any. In allocator mode the page is the Target
Allocator's, with each collector's last trip on every exporter
([Chained collectors and Google Cloud](ALLOCATOR-RESULTS.md#chained-collectors-and-google-cloud)). A
debug run's trip is in its own report alone. On the Collectors
page, each block links to its step's details: its `when`, its request, status and
time, the values it read, then its answer as the *Response* panel shows
one, its headers, a blank line and the start of its body; a fan-out lists
its items instead. A pasted response takes one text area per step for the
answers of the steps; `--dry-run` lists each
step with the values it reads and sends.

## Rate limiting

A target that misbehaves when it is asked too often, such as an old
appliance or a legacy application server, can be limited to a set rate,
however many probes, static targets, retries and pages ask it at once:

```yaml
request:
  rate_limit:
    requests_per_second: 2   # on average; 0.5 is one request every 2 seconds
    burst: 1                 # requests sent at once after a pause; 1 when left out
```

`request.rate_limit` belongs to `http`, `graphite`, `jmx` and `gcpmonitoring` collectors. A
collector of any other type that sets it is refused when the configuration
loads, like any key that its type does not take. `requests_per_second` is
required and is a number greater than 0. `burst`, when set, is at least 1.

**Scope.** The limit is kept for each origin (scheme, host and port) that
the collector's requests go to. A port that is left out is the scheme's
default, so `http://legacy.example` and `http://legacy.example:80` share the
limit.

- Each collector has its own limit. Two collectors that ask the same host
  are limited separately, and one collector's requests never wait for
  another's. For a limit that they share, see
  [Rate limits per host](#rate-limits-per-host).
- Every request sent counts, against the origin it is sent to: each attempt
  of a [retry](REQUESTS-RETRIES.md#retries), each [page](#pagination), each hop of a
  [followed redirect](REQUESTS-CONNECTIONS.md#redirects-and-http2), and each request of a
  [login](AUTHENTICATION.md#logging-in-to-a-target). For the last two, the
  origin is the target's own when they stay on it.

**Waiting.** A request takes its turn from a bucket that holds `burst` turns
and refills at `requests_per_second`. With a turn available it is sent
immediately; otherwise it waits for the next turn. A request whose turn
would come at or after its deadline (the probe's or the scrape's time, or a
login's own) is not made to wait. It fails immediately, because the wait
could only end in the same failure later, and it is not retried, because a
retry would meet the same limit closer to the deadline:

```
rate limit of 2 requests per second for http://legacy.example:80 would delay the request past its deadline: it would wait 1.5s for its turn, and 800ms is left; ask the target less often, raise request.rate_limit, or the timeout
```

A wait that is cut short (the probe's client has gone, or the exporter is
shutting down) returns its turn. The requests that waited are counted in
`http_exporter_rate_limit_waits_total`, and those refused in
`http_exporter_rate_limit_refused_total`, by collector only
([Self-metrics](SELF-METRICS.md)). A
[debug probe](DEBUGGING.md#debug-probes) shows, under each request that
waited, how long and why: `sent after waiting 500ms for its turn under the
rate limit of 2 requests per second for http://legacy.example:80`. Its own
requests take their turns like any others and are not counted.

A [static target](STATIC-TARGETS.md) of the collector may set its own
`rate_limit`, which replaces the collector's for its requests: both keys
together, with `burst` 1 when it is left out. Its requests then have their
own limit for each origin, separate from the one that the collector's other
targets share there, so a target with a lower rate is not slowed further by
them. No probe parameter sets or changes the limit.

The buckets of origins that have not been used for a while are forgotten
once they have refilled, when they hold nothing that a new bucket would not.
At most 10,000 are kept, and one more for each static target, and beyond that the least recently used is
forgotten first. A change of the limit starts it from a full bucket.

### Rate limits per host

`request.rate_limit` belongs to one collector. Several collectors that call
one API therefore share nothing, and together they may ask it faster than
its quota allows. The top-level `rate_limits` list sets limits that the
requests of every collector to a host share:

```yaml
rate_limits:
  - name: billing_api                 # required; the rule label of the self-metrics
    hosts:
      - api.billing.example           # exact, in any case
      - "*.billing.example"           # its subdomains, not billing.example itself
      - 10.20.0.15                    # an IP address
    rate_limit:
      requests_per_second: 5          # as request.rate_limit writes it
      burst: 10
    share: instance                   # the default; cluster splits the rate between instances (Replicas below)
```

Every `http`, `graphite`, `jmx` and `gcpmonitoring` request to one of an entry's hosts takes a turn
from the entry's bucket, whichever collector, probe or static target sends
it. There is one bucket for the entry, whichever of its hosts a request goes
to. Requests are counted as for `request.rate_limit`: each attempt of a
retry, each page, each hop of a followed redirect that goes to the host, and
each request of a login.

The request takes this turn in addition to the one under its collector's own
`rate_limit`, or its static target's: first that one, then the entry's. A
request refused by one returns the turn that it took under the other,
because it is not sent. Waiting works as for `request.rate_limit`: a request
waits for its turn unless the turn would come at or after its deadline, and
then fails immediately, without a retry, with an error that names the entry:

```
rate limit of 5 requests per second of rate_limits entry "billing_api" for api.billing.example would delay the request past its deadline: it would wait 1.2s for its turn, and 800ms is left; ask the entry's hosts less often, raise the entry's rate_limit, or the timeout
```

**Hosts.** An entry's hosts are:

- host names, matched in any letter case and with or without a final dot;
- IP addresses, matched however they are written, an IPv6 address with or
  without brackets;
- wildcards `*.example.com`, which match every subdomain of `example.com` at
  any depth (`api.example.com` and `a.b.example.com`) but not `example.com`
  itself. List both to cover both.

The following rules apply:

- An IPv4 address and the same address mapped into IPv6 are one host, and Go
  dials them identically: `10.0.0.1` matches `http://[::ffff:10.0.0.1]/`,
  and `::ffff:10.0.0.1` matches `http://10.0.0.1/`.
- An entry's IPv6 address has no zone, and is refused at load with one
  (`fe80::1%eth0`), because a zone names an interface of the exporter's
  machine and not the host. A request's zone is ignored, so `fe80::1`
  matches `http://[fe80::1%25eth0]/` through every interface.
- An internationalised name is written in its `xn--` form,
  `xn--bcher-kva.example` for `bücher.example`, and matches that form in any
  letter case and with or without a final dot. A host with a character
  outside ASCII is refused at load, as in `allowed_targets`, and is not
  converted. A request whose host has one is
  [refused](REQUESTS-CONNECTIONS.md#restricting-targets) before it is sent and takes no turn, so
  the `xn--` form is the only form in which a limited request names such a
  host.
- A host is written alone, without a scheme, port or path. An entry applies
  to every port and scheme of its hosts, because a quota is kept for a host
  and not for one of its ports.
- A request matches by the host of its URL, not by the address that it
  resolves to, so a host reached by two names needs both listed.
- The first entry whose hosts match a request applies, in the order of the
  list. An exact name listed before a wildcard that covers it therefore
  takes its requests out of the wildcard's entry.
- A host may be listed once, in one entry. The same host twice is refused
  when the configuration loads. So is a host that a wildcard of an earlier
  entry covers (`api.example.com` or `*.api.example.com` after an entry with
  `*.example.com`), because the earlier entry would always match it first
  and the later one would never apply. The error names both entries; list
  the narrower entry first:

```
rate_limits entry "exact" lists "api.example.com", which rate_limits entry "wild"'s "*.example.com" covers already; the first entry that matches applies, so rate_limits entry "exact" would never apply to it: list the narrower entry before the broader one
```

Within one entry, a host that the entry's own wildcard covers is accepted,
because the entry applies to it in either case. Also refused are an entry
without a `name`, two entries with one name, an entry without hosts, and a
`rate_limit` that `request.rate_limit` would refuse. `burst` is 1 when left
out.

**Replicas.** An entry's bucket is kept by each exporter process and is not
shared between processes. Several replicas, behind the
[target allocator](ALLOCATOR.md) or otherwise, each have their own bucket
for an entry. N replicas together may therefore ask its hosts up to N ×
`requests_per_second`, with N × `burst` at once. With `share: cluster`, the
rate is the whole cluster's instead: the Target Allocator hands each
replica its part of it in its bundle, the weight of the targets placed on
the replica over that of all of them, and a new part when the placement
changes; the replica's bucket has that part of the rate and of the
burst, never a burst under 1. Outside allocator mode, and until a replica's
first bundle, the rate is the whole rate. `share: instance`, the default,
is each replica's own rate. Without `share: cluster`, either give each
replica the host's rate divided by the number of replicas, or have the
allocator keep the targets that ask the host on one replica:
[static targets](ALLOCATOR.md#static-targets) of one `shard_key` are placed
on one replica, and a [probe job](ALLOCATOR.md#probe-targets) with
`shard_key: address` keeps every probe of one host and port on one replica.
A probe that Prometheus sends to another replica, which any replica answers,
takes its turn there.

Only `http`, `graphite`, `jmx` and `gcpmonitoring` requests are limited, as with
`request.rate_limit`. The requests of a `grpc`, `sql`, `redis` or other
collector take no turn, whatever host they go to. No probe parameter sets or
changes an entry.

The requests of a [debug probe](DEBUGGING.md#debug-probes) take their
turns like any others and are not counted. Its report shows, under a request
that waited, the entry that it waited for. The requests that an entry made
wait are counted in
`http_exporter_host_rate_limit_waits_total{rule="billing_api"}`, and those
that it refused in `http_exporter_host_rate_limit_refused_total`, by entry,
with no collector label
([Self-metrics](SELF-METRICS.md#rate-limits-per-host)).

A reload that leaves an entry unchanged keeps its buckets, with the turns
that they have promised to waiting requests. A reload that changes it (its
hosts or its `rate_limit`) starts it from full buckets, as a changed
`request.rate_limit` does. An entry's counts are kept while an entry of its
name is in force, and forgotten when a reload removes it.

## TLS

The collector can configure TLS verification and trust material for the
target:

```yaml
request:
  tls:
    ca_file: /etc/prometheus/tls/ca.crt
    cert_file: /etc/prometheus/tls/client.crt
    key_file: /etc/prometheus/tls/client.key
    insecure_skip_verify: false
    server_name: status.internal.example
```

`server_name` is the name that the target's certificate is checked against,
and that is sent as SNI. Use it when the target is addressed by something
that the certificate does not name, such as an IP address or a Service's
cluster name, as with a [`Host` header](REQUESTS.md#the-host-header). When it is unset,
it is the target's host. It also applies to every host that a
[followed redirect](REQUESTS-CONNECTIONS.md#what-a-followed-redirect-carries) leads to, as
`ca_file` and `insecure_skip_verify` do. The client certificate is presented
to the target's origin and to the hosts in `redirect_trusted_hosts`, and a
redirect over `https` to any other host is refused.

A client certificate needs both `cert_file` and `key_file`; one without the
other stops the exporter at startup. The files themselves are read at the
first request, and again when they change, so a Secret mounted later is
picked up. [`--dry-run`](DEBUGGING.md#dry-run) reads them and warns
about one that a request would fail on, as it does for the files of a
`login`'s own `tls` block.

Other request types take the same block:

- A [`tlscert`](TLSCERT.md) collector takes it, read by the same code,
  except for `insecure_skip_verify`: it reports a chain that does not verify
  instead of refusing it.
- A [`kubernetes`](KUBERNETES.md#outside-the-cluster) collector takes it
  only beside `api_server`, also without `insecure_skip_verify`, because it
  sends the API server a token.
- A [`redis`](REDIS.md#tls) collector takes the whole block, and uses TLS
  when it is set or the target is a `rediss://` URL.
- A [`tcp`](TCP.md#tls) collector takes the whole block too, and uses TLS
  when it is set.
- An [`ldap`](LDAP.md#tls) collector does the same, with `ldaps://`, or
  after StartTLS with `starttls`.

A [static target](STATIC-TARGETS.md#credentials-and-tls-of-a-target) of an
`http`, `graphite` or `jmx` collector may name its own `tls` block, which replaces
the collector's block as a whole for every request of that target: its
pages, its redirects and its login. `tls: {}` there verifies with the system
roots only. The URL's scheme, not the block, decides whether TLS is used. No
probe parameter sets it.

For a one-off scrape, the `insecure_skip_verify` probe parameter overrides
the collector setting. Set it to `true` only for endpoints where certificate
verification is intentionally unavailable. It disables verification of the
server certificate and should not be used as a general workaround.

```yaml
params:
  insecure_skip_verify: ["true"]
```
