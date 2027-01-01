# Exporter Specification — Debugging

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 42.17 Debugging collectors

One key, `web.ui.debug`, MUST set how far collectors can be debugged: `off`,
the default; `edit`; `full`; or `dangerous`. Any other value MUST be an error
of the configuration. There MUST be no flag and no other key for any part of
it but `web.ui.enabled` and `web.ui.debug_until` (§ 42.17a). `dangerous` MUST
do everything `full` does, and lifts what the playground is refused (below).

- At `off`, the collectors page MUST only probe, with no debug tool and
  nothing of their script on it; `/debug/run` and every other path under
  `/debug/` MUST answer `404`, and a debug probe and a debug scrape `403`.
- At `edit`, the collectors page, `/collectors`, MUST have the debug tools
  (below) on pasted responses only: no debug run may show what a target
  answers, *Probe* showing what `/probe` answers as at `off`. A debug probe, a
  debug scrape and a page's run that would fetch a target or scrape a static
  target MUST be answered `403` naming `web.ui.debug: full`, without
  contacting the target.
- At `full`, the Collectors page MUST have the debug tools with every source, and
  the exporter MUST serve debug probes and debug scrapes.

Every run — a debug probe, a debug scrape, a run of the page — MUST be made
by one engine, given the collector and what it reads, and reported in one
structure: the requests, the response, the stages, what was logged, what a
probe or the scrape would have answered and the series it would have served.
A debug probe and a debug scrape MUST answer it as the text report below,
and the Collectors page as JSON with the same report beside it.

`/probe` MUST accept `debug`: `true`, `1` or empty turn a probe into a debug
probe, `false` or `0` leave it a probe, and any other value MUST be answered
`400`. A debug probe MUST be answered `403` naming `web.ui.debug: full` unless
the configuration in force has `web.ui.debug: full`, at `edit` too, before anything
else about the probe is checked and without contacting the target. It MUST
be authenticated like a probe (§ 42.5).

A debug probe MUST make one trip exactly as a probe would, through the
target policy (§ 26.1), the trip limits (§ 42.13b) and the probe's deadline,
and MUST answer `200` with a `text/plain` report of it, with
`X-Content-Type-Options: nosniff`, since it holds what the target sent:

- the status and reason a probe would have answered, and where
  `cache.stale_if_error` would have answered with the last good result, that
  it would have, and its age;
- every request sent, with retries and redirects, its method, URL, headers
  and outcome, a redirect with the headers it was sent and the names of the
  ones withheld from it (§ 42.15c); a request of `request.pagination` with
  the number of the page it asked for, `(page 2)` (§ 5.1, `http`); a request
  that waited for its turn under `request.rate_limit`, or under an entry of
  `rate_limits` naming the entry, with how long and why,
  its duration counted from when it was sent (§ 5.1, `http`); a `grpc`
  call with its method, metadata and code; a `localfile` read as its file;
- the response's status, headers and body as the target sent them, before
  the body was converted to UTF-8 (§ 6.1a): the `Content-Type` MUST be the
  target's own. A body MUST be given its size beside the collector's
  response limit (§ 20), after the status: `Size N bytes, P% of the
  response limit, M bytes`, on the page as in the report. The body is shown up to 64 KiB and only when it is text. A
  body that was converted MUST be listed with its size as sent and the
  encoding it was converted from, and shown as the same text in UTF-8, in
  which an XML declaration still names the encoding it was sent in. A
  directory is shown as its files, with their sizes as read. A response of
  `request.pagination` MUST say how many pages it is merged from, or which
  page's status failed the trip, and whether the pages stopped at
  `max_pages` with another to come, and the fetch stage's note MUST give the
  number of pages;
- each stage, its duration and outcome, saying when `error_handling` carried
  on;
- the series by metric name, the rules that gave none, each by the name its
  series are exported under, with the collector's `metrics_prefix` and
  escaped as its `name_escaping` escapes it (§ 21.1), so that a rule whose
  series are in the first list is not in the second, and the rules that
  carried on without some series, each rule by itself with how many and its
  first error, under its metric name and, where several rules of the
  collector export that name, its expression and its `items`; a `prometheus`
  rule without a name MUST be shown as `rule without a name`, not as an
  empty name;
- every line the trip logged, at every level whatever `--log.level` is,
  including rule failures and what a Python script printed;
- a `Lint` section, after the logs, with the metric lint's findings on the
  collector, against the configuration in force, and on the series the run
  made (§ 30.1a), one a line as `[<rule>] metric "<name>": <message>`, or
  `none`, and the rules the collector's `lint.ignore` silences; the same
  for a debug scrape and a run of the page;
- the exposition a probe would have served.

What a report shows is the target's, the scraper's or a script's to make as
long as a response, or longer: the URL a redirect led to, a header's value,
the message of a gRPC status the collector accepts, a metric's name. The
report is read by a person and made in memory whole, so everything in it but
the body, which has its bound, MUST be bounded, and what is cut MUST say so
with its whole length, as an error does (§ 6.1a):

- a line of the report longer than 8,192 bytes MUST be shown by its first
  8,192 bytes, the cut between two characters, followed by `... (N bytes)`
  with the length of the whole line, whichever section the line is of and
  whatever it is made of, a line of the logs and of the exposition
  included. The lines of the body MUST NOT be cut so. The bound is past
  every line whose parts are bounded already, which MUST NOT be cut again:
  a failure at its 2,000 bytes MUST keep its own length in the line that
  quotes it, and the line of what a script printed (§ 16.2) MUST be shown
  whole;
- the URL of a request MUST be listed by its first 512 bytes and its
  length, and a metric's name in the list of series by its first 200 bytes
  and its length, as an error shows them (§ 6.1a), with how the request
  ended and the number of the metric's series after them as before;
- a header's value MUST be shown by its first 1,024 bytes and its length,
  and of the headers of a request or of a response the first 100 MUST be
  listed, in the order of their names, every value of a name counted,
  followed by `... (N headers)` with their number when there are more;
- where a line of the exposition is cut, the section MUST say before the
  exposition that lines longer than the bound are cut, how many, and that
  it is not valid exposition as shown. An exposition without such a line
  MUST be shown as a probe serves it, to the byte.

What the report withholds (below) MUST be withheld before anything is cut:
a cut MUST NOT show what redaction hides, and one that would end inside a
`<redacted>` MUST show it whole instead. A report whose every part is within
these bounds MUST be the report it would be without them, byte for byte, and
the bounds MUST NOT change what a probe answers, what is cached, counted or
exported, or the line that says what a probe would have answered. The number
of the report's lines is bounded by the collector's limits alone: one for
each metric name and for each series, up to `limits.max_metrics`, and one
for each file of a directory read or skipped (LOCALFILE.md § 5.1a).

The report's copy of the response MUST be made before the decode and MUST
share the fetched body rather than copy it; a trip that is not reported MUST
NOT keep the body the target sent beside the converted one.

A debug probe MUST NOT be answered from or fill the response cache, share a trip with a
probe in flight (§ 42.13a), ask or change the state of `failure_backoff`
(§ 42.13c) — it MUST contact the target while the collector is backing off
from it, and its report MUST then say so, with the failures and the time of
the next try — be counted in any self-metric but
`http_exporter_debug_runs_total` (below) and the Python worker series, or be
queued for OTLP. It reads the cache only for the stale result a probe would
have answered with, and for the response a probe would revalidate, which it
MUST revalidate with the same conditional request and MUST NOT refresh in the
cache (§ 42.13.2). Its failures and recoveries MUST NOT reach the exporter's log or the
failure log's state (§ 25): the next probe's failure is logged as the first.
The one `info` line that a debug probe or a debug scrape was served MUST
be written to stderr alone, and MUST NOT be taken by the log export.

The Python worker series (§ 22.1a), per collector and of the pool, are the
exception, for a debug probe and a debug scrape alike: they count what the
pool's workers did, and MUST count the scripts a debug probe runs as they
count a probe's, the workers it starts and stops and how its runs end. A
debug probe's scripts run in the collector's own workers, and the worker one
starts is the collector's idle worker afterwards: its start counted nowhere
would leave the collector's series showing a worker the collector never
started. They MUST be counted for the collector the debug probe or scrape
read while a reload has not removed it since, wherever a reload that kept it
came, and under no collector once one has (§ 24.1a).
The exporter MUST log one `info` line per debug probe served, naming the
collector and the target.
A debug probe or debug scrape MUST give back its trip slot however its trip
ends; a panic in it MUST be recovered, logged at `error` with its stack, and
reported as the `500` with the fixed text a probe that panicked is answered
(a debug scrape: `target up 0` with that text), and the report's log MUST
show the panic's text with what reads as a credential, a URL's userinfo
among it, withheld (`redact.Text`), redacted before it is cut.

The report MUST NOT show query values, a URL's userinfo, request bodies, or
the values of request or response headers whose names read as a credential's
by the rule below: in any case, `auth`, `cookie`,
`token`, `secret`, `password`, `passwd`, `passphrase`, `passcode`, `key`,
`session`, `signature`, `credential` or `jwt` is in them once their ordinary
words (`author`, `authority`, `monkey`, `keyboard`, …) are taken out, or
they have `sig`, `pwd`, `pw`, `pass`, `sid`, `hmac` or `otp` as a whole
word, and a query parameter's name also `code` or `ticket`. One exception: a request line MUST show the value
of a query pair that the configuration of the collector that made the
request sets as its file writes it — a `request.query` value without a
placeholder, a `graphite` collector's expressions without placeholders, its
`from` and `until` (their defaults when it writes none) and `format=json`, a
`kubernetes` listing's `limit` and the selectors it writes — when the
pair's name does not read as a credential's and no `;` is between the `&`
before it and the one after it, its name and value compared with their
escapes decoded. A value a probe parameter or a placeholder gave, one a
`${NAME}` reference expanded to, the target's own query, a static target's
own request keys and the API server's `continue` token MUST stay masked,
and so MUST every query value of an error, which a probe's caller is told
as well.
A response or request header that carries a URL — `Location` and
`Content-Location`, a URL whole, the URL of `Refresh` after its delay, and
each `<…>` of `Link` — MUST have that URL shown as a request line shows one
whose configuration set no pair: every query value and the value of a path
parameter whose name reads as a credential's masked, its userinfo withheld
and its fragment left out, the path's escapes and the rest of the header's
value kept; a URL that does not parse MUST be shown as `<redacted>`. A
redirect's `Location` is where the next request goes, and carries what it
does.

With `web.ui.debug: full`, `/static-targets?debug=<name>` MUST scrape the static
target of that name once, as its schedule would — with its own request
settings, headers and credentials, its interval as the budget, and waiting for
a slot of the collector's `max_concurrent_probes` — and answer the same
report, saying what the scrape would have published: `http_exporter_target_up`
`1` or `0`, why, whether a stale result would stand in, and the series with the
target's labels and `static_target`. It MUST NOT publish anything on the
endpoint, count in a self-metric but `http_exporter_debug_runs_total` and the
Python worker series (above) or be exported over OTLP, and MUST skip the
response cache. Below `full` it MUST be answered `403`; a name no target
in force has `404`; more than one `debug` value, an empty one, or `debug`
together with `targets`, `400`.

Every place a URL, a header or text from a target is shown — a displayed
target, a metric label, a debug report, a logged body excerpt — MUST withhold
credentials by the same rules, kept in one place: userinfo is never shown; a
metric label drops the query, a debug report masks its values (but those
of the collector's configuration, above), and a
displayed target — in a log line, the static targets endpoint's `target`
label and the OTLP `target` attribute — masks the values of the parameters
whose names read as credentials, and keeps the rest, in order, so targets
that differ in anything else stay apart; a header value is withheld when its
name reads as a credential's. A query MUST be shown as it was sent (§ 4),
masked where it stands, not parsed and written again: every pair MUST keep
its place and its spelling, a bare key MUST stay one, and a pair with a
malformed escape MUST be shown, its value masked or not by the rule for its
name. Pairs MUST be told apart at `&` and at `;` alike, so the token of
`a=1;token=SECRET` is masked; the text from an `&`, or from the start, to
the first `=` after it MUST be taken for a name too, its `;` included, as a
server that splits at `&` alone reads it, and the value after that `=`
masked when either name reads as a credential's (`token;id=SECRET` is shown
as `token;id=<redacted>`, `key;=SECRET` as `key;=<redacted>`); and after a
masked value, up to the next `&`,
the value of every later pair MUST be masked and a piece without `=` masked
whole, since that is the rest of the value to a server that splits at `&`
alone (`token=SE;CRET` is shown as `token=<redacted>;<redacted>`). A pair's
name MUST be compared with its escapes decoded, a malformed one left as it
is (`%74oken` is `token`), and, where that differs from it, as it was
written too; it MUST be shown as written. One rule MUST say whether a name — a header's,
a query parameter's, a field's or an XML element's in logged or shown text —
reads as a credential's. The name MUST be read as words, split at
punctuation and at a change to upper case. It reads as a credential's when,
in any case, `auth`, `cookie`, `token`, `secret`, `password`, `passwd`,
`passphrase`, `passcode`, `key`, `session`, `signature`, `credential` or
`jwt` is in it, within a word or across a change to upper case but not
across punctuation, once each word that is an ordinary word only holding
one of them (`author`, `authors`, `authority`, `monkey`, `keyboard`,
`keyword`, `tokenizer` and the like, whole) is taken out — so `apikey`,
`accesstoken`, `authToken`, `author_token` and `Authorization` read as a
credential's and `author`, `cert-authority`, `keyboard-interactive` and
`tokenizer` MUST NOT; or when `sig`, `pwd`, `pw`, `pass`, `sid`, `hmac` or
`otp` is a whole word of it (`sig`, `db_pwd`, `userPass`, `X-Hmac`, but not
`design`, `signal`, `bypass` or `side`). A query parameter's name MUST also
read as a credential's when `code` (OAuth's authorization code) or `ticket`
(a CAS service ticket) is a whole word of it (`code`, `auth_code`,
`country_code`, but not `barcode` or `codec`); a header's, a field's or an
element's name with them MUST NOT, so an error body's `<code>401</code>` is
shown, but in text (`redact.Text`) a name right after a `?`, a `&` or a
`;` and right before a `=`, a parameter of a URL's query or path, MUST be
read as a query parameter's, so a URL in a logged body has its `code` and
`ticket` masked as it would anywhere else. In text, the value after a
credential's name MUST be masked whole: a quoted one to its closing quote,
the quote being a plain one, one escaped in a JSON string or an HTML entity;
a list to its bracket; an `Authorization` header's scheme with its credential
and parameters; every pair of a `Cookie` header; and the `value` of an HTML
input that is a password's or has such a name or id. Wherever a URL is shown — a log line, a label, `$url`, a debug
report, an error — the value of each path parameter, what follows a `;`,
written as it is or escaped as `%3B` in either case, in a segment of its
path up to the next such `;` or `/`, whose name reads as a
query parameter's would MUST be masked as `<redacted>` where it stands
(`/app;jsessionid=<redacted>`), the path's escapes kept; other path
parameters and the segments themselves MUST be shown as they are. A URL's fragment MUST NOT
be shown in any of these forms. An error that quotes a URL, as Go's HTTP client
quotes the one a failed request was sending or `url.Parse` the text it could
not parse, MUST quote it with its userinfo withheld and every query value
masked, wherever the error is shown: a log line, a probe's answer or a debug
report. The error MUST still unwrap to what it was.

There MUST be one page of the collectors, `/collectors` (§ 23), at every
level, and none at `/debug`, which MUST answer `404` and stay a path no
other endpoint may be set to. At `edit` and `full` the page MUST have the
tools for running a collector, and the exporter MUST take its runs at
`POST /debug/run`. Both MUST be authenticated like a probe (§ 42.5). The
page MUST be one document whose
style and script are inline, loading nothing from anywhere, with the
headers, escaping and layout of the other pages (§ 23), and MUST post its
runs relative to itself, so it works under a proxy's path prefix. It MUST
run a collector when the visitor presses *Probe*, *Debug* or *Run*, and at no other time — not
after an edit, and with no setting that would run one as the visitor types
— a run cancelling the one before it, and MUST start from what its URL
names: `collector`, `target`, `playground=1` for the playground, and at
`full` `static_target`; with none of them it MUST show the list of the
collectors (§ 23). It MUST NOT run
anything when it opens, whatever its URL names: a link on any page can set
the URL. It MUST offer the configured collectors at every level, beside the
playground, the collector written on the page, which the page MUST call
*Playground* and list first, and the debug run of a fetched target and the
static target's scrape at `full` only. For a target through a configured
collector *Probe* MUST ask `/probe`, at every level, and at `full` *Debug*
beside it MUST make the debug run of the same form, and stand
alone for the playground; for a pasted response and a static target's scrape
there MUST be the one button, *Run*.

For a collector whose scrape reads several items, the page MUST, at `full`,
let the debug run of a fetched target and of a static target's scrape name one,
sent as `only`, and the run MUST then read that item alone. `only` MUST be
refused for any other collector and for a pasted response.

A run MUST be a JSON object of the collector — `collector`, the YAML of one
collector as it is written under `collectors:`, or `configured`, the name of
one of the configuration in force, not both — and one source: a pasted
response — `body`, with `content_type`, `status` (200 when left out, else
100 to 599) and `headers` — or `target`, with `request_from`, a collector of
the configuration in force, and `params`, probe parameters, as `/probe` takes
them, without `target`, `collector` or `debug`; or `static_target`, the name
of a static target, without `params`, and with `reuse_connection`, `false`
when left out, to use the connection its collector keeps, or make one to
keep (§ 3.2b); it MUST be refused with another source, and of a collector
without `keep_connection`. The answer's `connection`, and the text report,
MUST say whether a kept connection was reused, was made, or was left alone,
and that a run of a collector with `persistent_session` had a session of its own.
`headers` and `params` MUST be objects
of names, each with a string or a list of strings, a name given more than
once: a pasted response MUST have a header once for each of its values, in
their order, at most 100 values in all, a `header_<name>` parameter MUST
forward each, and any other parameter given more than once MUST be refused
as `/probe` refuses it; a value of another kind MUST be answered `400`. A run that is not that object, names
two collectors or none, or sends two sources or none, MUST be answered
`400`, and so MUST a configured collector or a `request_from` the
configuration does not have; a request over 2 MiB, a collector over 256 KiB
or a body over 1 MiB, `413`; a method other than `POST`, `405`; a static
target no target in force has, `404`. Every refusal MUST be a JSON object
with `error`.

A run MUST carry the `X-Debug-Run` header and `Content-Type:
application/json`, which a page of another site cannot send without a CORS
preflight the exporter never allows: without the header, or with a
`Sec-Fetch-Site` other than `same-origin` or `none`, or without one an
`Origin` that is not the exporter's (§ 42.5), it MUST be answered
`403`, and with another content type `415`, before the collector is read.

A collector written on the page MUST be read as the loader reads an entry of
the collectors list — the same decoding, the same checks of each value's
kind against the schema, the same validation — and one the loader would
refuse MUST be answered `422` with the loader's message, its line numbers
counted from the collector's first line. `${NAME}` references MUST NOT be
expanded, whatever `--config.expand-env` says, and reading it MUST NOT size
the expression caches, which are the configuration in force's. Before it is
checked, at `full` as at `edit`, but not at `dangerous`, the
page MUST refuse with `422`, saying why: a collector that runs Python (`transform.type: python` or
`transform.pre_script`), which MUST NOT be run; and one whose request block
sets a key ending in `_file` or `_files` (but `max_files`, a count), at its
top or in a mapping it holds, of any request type — `request.bearer_token_file`,
a `request.tls` file, `request.known_hosts_file` — or `request.login`
(§ 42.6a), naming every such key in the order the collector has them.
Nothing a file holds
MUST reach the answer. Without `web.ui.debug: dangerous`, its own request
block MUST NOT make a request on any path of a run — a pasted response, a target fetched through `request_from`
or a static target's scrape — whatever its type: it MUST be accepted of
every request type the build has, its type saying only how its answer is
read (its default decoder, a `sql` collector's rows, the JSON document of
the types that make one), and the keys naming files that a request of its
type needs (an `sshfile` or `sshexec` collector's `known_hosts_file` and key
or password, a `kubernetes` collector's credential beside `api_server`, the
password files of an `ldap` `bind_dn` and a `redis` `username`, a `grpc`
collector's `protoset_file` or `proto_files`) MUST NOT be required of it.

With `web.ui.debug: dangerous` the exporter MUST log a line at `warn` when it
starts, saying that the playground runs Python and reads the
server's files with the exporter's permissions. With it, a collector
written on the page MUST NOT be refused for Python, for a key naming a file
or for `request.login`. Its Python MUST run as a configured collector's
runs, in the same worker pool and held to the same limits, and MUST count
in the pool's worker series alone, under no collector's name, a configured
collector of the same name included, leaving no worker of it idle. A run
of it on a target without `request_from` MUST make its own request block's
request, as a probe of a configured collector makes one, through the
target policy and with the credentials it writes, and it MUST then be
checked as a load checks a request, the files a request needs required;
with `request_from`, the target MUST still be fetched through that
collector, and a pasted response MUST still make no request. `${NAME}`
references MUST still NOT be expanded. The Collectors page MUST then say, in a
warning set apart from its notes, that the playground runs Python and reads
the server's files with the exporter's permissions and makes its own
request, in place of the note that it runs no Python, whichever collector
is open and on the list too; every page's bar
MUST carry a *Dangerous debug mode* badge, and every answer of a run of
`/debug/run` MUST carry `dangerous: true`. At any other level
none of these MUST show.

A configured collector MUST be run as it is configured, its Python
included, at `edit` as at `full`: its scripts are the operator's, and read
what a target sends on every probe, as they read a pasted body here. Its
scripts MUST run in its own workers and count in its Python worker series,
as a debug probe's do.

The page's editor MUST show the collector that runs: the playground while no
configured collector is chosen, starting from the example,
and the configured one chosen, from the list or from the `collector` its URL
names, in its place, read-only, with the label saying which runs. A
configured collector MUST be shown as YAML that its file writes: the
collector's mapping as written, its keys in the file's order, its `${NAME}`
references unexpanded whatever `--config.expand-env` says, the keys aliases
and merge keys give it written out as the decoder reads them, without the
file's comments, a folded block scalar (`>`, `>-`, `>+`) with its header
and over the lines the file writes it on, which MUST read as the value
shown — one that would not, or whose header gives an indentation, MAY be
written on one line — and with each key it takes from its file's `defaults`
added where it would write it, marked `# from the file's defaults`. A
collector the exporter holds without a file MUST be shown as it holds it,
its empty keys left out. At `edit` as at `full` the YAML MUST NOT show a
credential: a scalar value whose key reads as a credential's, by the rule above —
but where a login's answer holds its token and how it authenticates, and a
redis key — MUST be shown as `<redacted>`, and so MUST every value of a key
ending in `_file` or `_files`; a URL's userinfo and the values of its query
parameters whose names read as credentials MUST be withheld; every other
string of the request block — a header's or a query parameter's value, an
`http` body, a `grpc` message, a `tcp` send, a `redis` command's argument,
a `sql` statement or argument — in which text reads as a credential, by the
rule that masks text the exporter did not write, or that writes a text
protocol's login command, in any case (`AUTH`, `PASS` or `APOP` at the
start of a line or after a `;`, IMAP's tagged `LOGIN` with a user and a
password, Redis's `HELLO` with `AUTH`, and `AUTH` framed as a RESP bulk
string followed by another), MUST be shown as `<redacted>` whole, in the copy too, a folded
block scalar among them then on one line; a Python script MUST be shown
with what reads as a credential in it masked, as text the exporter did not
write is. The page MUST offer *Edit a copy*, which makes the playground a
copy of the YAML shown, which then runs, and MUST remember, through edits
while it is open, the configured collector the playground was copied from.
The copy MUST leave out what the playground refuses of its request — every
key ending in `_file` or `_files` but `max_files`, at any depth of the
request's mappings, and `login` — each replaced by a YAML comment, where its
line was, that names it and says why it was dropped, and a mapping left
with nothing MUST be left out with it, its comment naming each of its keys,
so that a copy of a collector without Python loads as a playground; a
mapping written in flow style (`tls: {ca_file: …, server_name: …}`) that
loses a key, and each mapping that holds it, MUST be written in block
style, so that every comment has a line of its own. The `value_map_file` of
a metric rule and of its labels MUST be left out in the same way, and the
page MUST say that a copy with `decoder.protobuf`'s files is refused. The
page MUST say above the editor which keys the copy left out, and, for a
collector that runs Python, that a run of the copy is refused until the
script is taken out. With `web.ui.debug: dangerous` the copy MUST keep a
`login`, and MUST still leave out the keys ending in `_file` or `_files`,
whose paths the page withholds, each comment saying to write the path in its
place. `/debug/collector` MUST answer the copy as `copy` and the note as
`copy_note`, and the page opened on a configured collector MUST hold them
for *Edit a copy*. *Edit a copy* MUST be disabled while the collector's YAML
is being read and after a read of it failed, when the editor holds what the
page says of it, and MUST copy nothing but the copy `/debug/collector`
answered. A configured collector opened again, or run, MUST be read again,
and shown anew when a reload has changed it.

The editor MUST number its lines in a gutter beside it, for a configured
collector's YAML and for the playground alike, each number level with its
line however the editor is scrolled; the editor MUST wrap a line longer than
it is wide, at any width of the page, and its number, its fold button and
its mark MUST stay level with the line's rows. When a run of the playground the editor still holds is refused
with an error that names lines (`line <n>:`, counted from the collector's
first line), the page MUST mark each of those lines in the gutter and with
a band behind it, MUST make each `line <n>` of the error a control that
selects that line in the editor, and MUST clear the marks at the next edit,
at a run that is not refused and at a change of collector. When a database
refuses a `sql` collector's statement on a line it names, and the editor
holds the collector whose request ran, the page MUST mark that line in the
same way, scroll the editor to it and link the failed stage to it, for a
statement the YAML writes as a block or on one line. In the
playground Tab MUST put in two spaces, or indent the lines selected by two,
and Shift+Tab MUST take up to two spaces from the start of each line the
selection is on; Esc, then Tab, MUST leave the editor, and a read-only
editor MUST take Tab as any field does. The editor MUST colour the YAML, as
it is typed, by a reading of its lines that never fails whatever they hold:
keys, strings, numbers, booleans and null, comments, a list's dashes,
punctuation, a block scalar's indicator and its lines (those indented past
its key, or its dash), anchors and aliases, tags, `{{param_<name>}}`
placeholders and `${NAME}` references each distinctly, a `statement`'s SQL
by its keywords, strings, numbers, comments and args' placeholders, and a withheld value
(`<redacted>`) muted; each colour MUST read at 4.5:1 or more on the
editor's backgrounds in either theme. The playground MUST stay a textarea,
its text transparent over the coloured layer, with its caret and selection
drawn, the layer laid out and scrolled as the textarea's text is, down and
sideways, to the device pixel, so that undo, Tab, input methods and paste
are the browser's own; the layer MUST follow an edit before the next frame
is drawn and MUST be made with text alone, never HTML. A line that opens a
block — a key with more indented lines after it, a list item with more of
it below, a block scalar — MUST have a fold button in the gutter, which
says whether it is expanded (`aria-expanded`) and which lines it folds, a
single one of them reached by Tab and the arrow keys, Home and End going to
the others; a folded block's first line MUST end in how many lines it
hides, said outside its text and unfolding the block when clicked, and the
gutter MUST number every line shown with its own number, a line an error
names that is folded away marked on the line of its fold. *Expand all* and *Collapse all* MUST unfold every block or fold them
all. While a block of the playground is folded the playground MUST be shown
read-only and MUST say so, and a click on its text, Enter or *Expand all*
MUST unfold it, the caret where it was clicked; *Run*, *Copy as*, *Edit a
copy*, the request type the page follows and the lines an error names MUST
take the whole text, whatever is folded. Ctrl+Enter and Cmd+Enter MUST run
from anywhere on the page, the editors and fields included, as *Run* does,
which MUST say so in its title, its `aria-keyshortcuts` and a hint beside
it, centred level with *Run* and the timeout's box; Enter with either in a parameter's value MUST NOT add a row.
The page MUST open with the example playground, an `http` collector,
whatever was written or copied on it before: it MUST NOT keep the
playground, the body or the collector copied from in the browser. While
the playground is a copy, the page MUST offer *Back to the example*, which
puts the example back.

With the playground, the page MUST offer a pasted body as text or as *Pick
values*, where its values can be pressed, by keyboard too: JSON and what
decodes to the same kinds of value as a tree, CSV and a query's rows as a
table, XML and HTML as their elements, and other text as its lines. The rule
MUST be written for the collector's transform: a jq path, a column, an XPath
expression, a CSS selector or a regular expression. While the collector has
no rules, the page MUST guess the format of the body, write the decoder and
the transform that read it, and let another format be chosen; it MUST NOT
change either once there are rules. A value pressed MUST show the metric that reads it before anything is
written: its name, type, description, for each list around it whether every
item or the one pressed is read, its labels, and the series the body gives with their `# HELP` and `# TYPE`
lines, a series without labels written with `{}`.
The labels chosen first MUST tell the items apart where a field does, and
the page MUST NOT add a rule whose series the body shows to share their
labels, nor one that the collector has already. The values that the
collector's rules read by a path MUST be marked. For an object whose keys are
codes or ids, a series for every key, with the key as a label, MUST be
offered first; for one whose keys are dates or times it MUST NOT be. Several
values MUST be addable at once, each with a name of its own, as one change.
The page MUST offer to write the collector's name and an `http` collector's
`request.path` into the YAML, and to copy it as a collector file, without a
run. An answer pasted as the whole body MUST open as *Pick values* where its
values can be picked. In one column the playground MUST have the response
before the YAML. *Add metric* MUST write the rule after the collector's others, leave
the rest of the YAML as it is, and be undone by *Undo* until the YAML is
edited. The rule MUST give, when run on the body, the series shown. A run's
answer MUST be offered to pick from when it is text shown whole and no
chain's; a configured collector's makes the playground a copy of it, as
*Edit a copy* does. Where values cannot be picked, for the transform, the
decoder, a chain or a body the decoder does not read, the page MUST say why.
Picking MUST make no request to a target. A body the page does not read
itself it MUST post to `/debug/decode` with the collector's YAML and the
body's content type. That endpoint, served, authenticated and refused to
other sites as `/debug/run` is, MUST read of the collector only its `decoder`
block and the type and namespaces of its transform, MUST open nothing the
collector names, and MUST answer what the decoder reads, or `422` with the
decoder's `error`.

The YAML
shown, with the lines that hold what was withheld left out and written on
the page, MUST be read as a collector and give the series the configured
collector gives. `GET /debug/collector?name=<name>`, served and
authenticated as `/debug/run` is, MUST answer the YAML as JSON with `name`,
`yaml` and `from_defaults`, the keys taken from defaults, and, at `full`
only, `static_targets`, the static targets in force scraped through that
collector, each with its `name` and its `target` shown as the status page
shows it (§ 42.14a), with any credential in it withheld, an empty list when
there is none; and `form`, what the page asks a run of the collector for
(below); a name the configuration in force does not have `404` with
`error`.

What the page asks for MUST follow the request type of the collector it is
for, as the type says it in its own registration, so a type a build leaves
out takes its words with it and every type MUST say them (a type that does
not MUST fail to build): the collector run reads what is pasted, and a
target is probed through the collector a target would be fetched through.
The page MUST hold the form of the playground, of a playground of each
request type the build has and of each configured collector, and MUST take
the one `/debug/collector` answers with a collector when it reads it again.
The playground's MUST follow the `request.type` its editor holds, read as
it is typed from the top mapping's `request`, in block or flow style,
quoted or not, comments left out; with none, or a type the page holds no
form of, the page MUST ask as for `http`. A field the type hides MUST keep
what was typed in it, and MUST NOT be sent:

- the target MUST be asked for by its type's name for it and an example of
  its forms — `URL` and `https://host:port` for `http`, `Name to resolve` and
  `example.com` for `dns`, `Database server` and `host or host:<the
  driver's port>` for `sql`, `SSH host` and `host or host:22` for `sshfile`
  and `sshexec`, `host or host:123` for `ntp`, `host or host:443` (or the
  `starttls` protocol's port) for `tlscert` — said to be optional where the
  type may leave it out (`localfile`). A collector of a type that takes no
  target (`kubernetes`) MUST be offered no target field, the page saying
  `This collector names its own target.`, and its run MUST send an empty
  target, which is not refused for want of one;
- the probe parameters MUST be asked for as rows of a name and a value (below):
  a row for each of the collector's own `{{param_<name>}}` placeholders, its
  name filled in, its value empty with its default, if it has one, as the
  value's placeholder, and the other parameters its type takes from a probe,
  `header_<name>` for each header it forwards, `timeout` left out, offered as
  names to choose; `/debug/collector`'s `form` MUST give them as `params`,
  each a `name` and its `default`, and `other_params`. A collector that takes
  none MUST be offered no rows, the page saying `This collector takes no
  probe parameters.`;
- a pasted response's body MUST be asked for as what an answer of the type
  is — what the target answers for `http`, the rows as JSON for `sql`, the
  JSON document the exporter makes for the types that make one, the file's
  content for the types that read files — with a status and headers only
  for a type whose answers are HTTP responses (`http`, `graphite`), and a
  `Content-Type` only where it can choose the decoder: not for a type that
  makes its answer, reads rows or has a decoder of its own. The page MUST
  send no status, headers or `Content-Type` it does not ask for;
- the page MUST NOT say that a target of another type than `http` is
  fetched: it is probed as `/probe?debug=true` would probe it, through the
  collector chosen or, in a playground, the one it was copied from, which the
  page MUST name (`Probed through <name>, …`).

A pasted response's other headers and the probe parameters MUST be asked for
as rows, each a name and a value input with a button removing the row, and a
button adding a row (*+ Add header*, *+ Add parameter*), every input and
button labelled for assistive technology with its row's number (`Header name
1`, `Remove parameter 2`). The headers MUST start with one empty row. A row
whose name and value are both blank MUST NOT be sent, nor a probe parameter
whose value is empty, by *Probe*, a run or *Copy as*; one with a value and no
name, a header name that is not an HTTP token, worded as the server words
it, and a probe parameter `/probe` would refuse — `target`, `collector` or
`debug`, or a name given again but a `header_<name>` — MUST be marked on its
row with why and focused, and the run MUST NOT be sent; the server MUST
still check all it is sent. A header name given again, in any case, MUST be
sent as one name with each value in the order of the rows. Adding a row
MUST focus its name, and removing one the row that takes its place, the one
before, or the adding button. A change of collector MUST keep the header
rows, and make the parameter rows again for the collector a target is
probed through, keeping the values typed for names it takes too. The rows
MUST be made with `value` and `textContent` alone, never as HTML, and MUST
keep a row's inputs and its button one height, on one line while the name
and value fit side by side, and the page without sideways scrolling at a
phone's width.

A pasted response MUST NOT make any request, so a parameter that only its
collector's request takes MUST NOT be required, but for a chain's, whose
URLs the report shows; one a label value needs MUST be, and one nothing of
the collector names MUST be refused. The page MUST offer the parameter rows
for a pasted response when the collector's placeholders or expressions read
any. A `steps` entry that names no step of the collector's chain MUST be
refused with `400`. A collector run on what another fetched MUST be given
its own labels' and expressions' parameters beside those of the request
made, and MUST NOT need those of its own request, which is not made. It MUST go through the trip a
probe makes: the collector's `accept_status`, its response limit, which a
body over fails as a fetched one does, the decode, the transform and the
validation under the collector's limits. A response pasted for a `sql`
collector MUST be read as its rows, as its driver's are handed on (§ 5.1,
`sql`): a JSON list of objects, each a row's columns by name, a whole
number an integer, `true` and `false` 1 and 0, and `null` leaving the
column out of its row; of a collector with `statements`, a JSON object of
each statement's such list by its name, in which a name that is no
statement's, and a statement left out, MUST be refused. Anything else, and
a value that is a list or an object, MUST be refused with `400` saying what
to paste. A fetch, at `full` only, MUST be
made exactly as a debug probe of the collector that fetches would make it:
the configured collector run, or the one `request_from` names, which a
written collector MUST name (`400` otherwise) — through its request block,
target policy (§ 26.1), credentials, `accept_status`, forwarded
`header_<name>` parameters and trip limits (§ 42.13b), and with nothing of
the browser's request — its `Authorization`, cookies or other headers —
forwarded. The credential typed on the page for a collector with
`forward_authorization` MUST be sent as `authorization` in the run, taken
with a `target` fetched through such a collector alone (`400` otherwise),
forwarded as `/probe` forwards the header, and shown as `<redacted>` in the
report; a target missing or a parameter wrong MUST be answered as
`/probe` answers them. The page MUST fetch through the configured
collector chosen, or, with the playground, through the configured collector
it was copied from, sent as `request_from`, saying which, and MUST NOT offer
another collector to fetch through; while the playground was copied from
none, the page MUST offer *Probe a target* disabled, saying to choose a
configured collector or *Edit a copy* of one. The pasted body MUST start as
the example's answer with the example playground and empty with a
configured collector or a copy of one, and a change of collector MUST NOT
replace a body the visitor wrote. A static target's scrape, at `full` only, MUST be
made as `/static-targets?debug=<name>` makes it, through the target's own
collector. The page MUST offer it as a list of the static targets in force
scraped through the collector a target would be fetched through — the
configured collector chosen, or the one the playground was copied from —
each by its name and its target as `/debug/collector` shows it, never as a
name to type; it MUST open with those of the collector its address chooses
and read them from `/debug/collector` again whenever that collector
changes, so that they follow a reload. With none, the page MUST offer
*Scrape a static target* disabled, saying that no static target uses the
collector, that none is configured, or, for a playground copied from none,
to choose a configured collector or *Edit a copy* of one. In allocator mode
the page MUST have a table of the collector's static targets that other
members own, shown only while there are any, as `GET /v1/owners?collector=<name>` of the Target Allocator gives them,
each with its member linked to `http://<address>/collectors?static_target=<name>`
(the member's name alone when its address is not known), at most 20 of them
and the rest counted; it MUST say that no static target of the collector is
in the exporter's share when it holds none of them. Neither the page nor
`/debug/collector` MUST wait for the allocator: the page MUST ask for the
table by itself, with `GET /debug/collector?name=<name>&elsewhere=1`, which
answers `name` with `elsewhere` (`targets`, each a `name`, `member` and `href`,
and `more`, the number left out), left out when there are none, or
`elsewhere_unknown` when the allocator does not answer within 2 seconds. When
the answer takes longer than 300 ms the page MUST show that it is waiting in
the table's place, and when the allocator does not answer MUST say so there
with a button that asks again. A probe, a run, an endpoint test and a
collector's YAML MUST be shown as awaited in the same way, only once they take
longer than 300 ms; a result shown before MUST stay until a run answers. While
the page is in view it MUST read both lists again every 30 seconds, and MUST
change in place only the rows that differ; when the allocator does not
answer, the table MUST stay as it is. `?static_target=<name>`
MUST open the page with that target chosen and the collector it is scraped
through chosen, whatever collector the address names besides; a
name no static target in force has MUST be ignored. A scrape MUST be
answered as what the
scrape would have published, its series with the target's labels and
`static_target`; nothing MUST be published. A collector run on what
another collector fetched — a written one, or one other than the static
target's — MUST be given what a collector of its own request type fetched
only (`400` otherwise, before anything is fetched), and decodes, transforms
and validates it as its type reads an answer. A playground MUST say whose
static targets it lists: `Static targets of <name>, the collector this
playground was copied from.` For a collector with `keep_connection` the page
MUST offer a switch, *(Re)use a persistent connection*, off when the page
opens, is reloaded or is gone back to, and when another collector or static
target is chosen, and MUST offer it of no other.

*Probe a target* MUST offer *Copy as*, made from the form as it stands and
made again as the target and the parameter rows change: the `/probe` URL,
a `curl` command for it, a Prometheus `scrape_config` and the debug probe's
URL. The URL MUST be absolute, resolved against the page's own address as
the page's requests are, so that a path prefix in front of the exporter is
kept, and MUST carry `collector`, the collector a target is probed through
— the configured one chosen, or the one the playground was copied from, the
page then saying that `/probe` runs the configured collectors only and so
the playground's edits are not in it — `target`, left out for a collector
that names its own, and each filled parameter row, a repeated
`header_<name>` once for each row, URL-encoded; only the debug probe's URL
MUST carry `debug=true`. The command MUST be `curl -s` and the URL in single
quotes, a single quote in it written `'\''`. The `scrape_config` MUST be the
multi-target job of `docs/LOCALFILE.md`: `job_name` the collector's name,
`metrics_path` the URL's path as it reads, its percent-escapes decoded,
since Prometheus escapes the path itself (a prefix `/my%20pfx` MUST be
written `/my pfx`; a path whose escapes decode to no text MUST be written as
it stands), `scheme: https` when the page is served over
HTTPS, `params` of `collector` and each parameter with its values in the
order of the rows, and, for a collector that takes a target, the target in
`static_configs`, moved by `relabel_configs` into `__param_target` and
`instance`, `__address__` set to the host and port the page was reached at;
for one that names its own, that host and port as the target. Every value
MUST be a single-quoted YAML scalar, a single quote in it written `''`, and
a key that YAML would read as other than its text quoted as well. With
`web.basic_auth` on, the command MUST add `-u USER`, the job MUST carry a
commented `basic_auth` to fill in, and the page MUST say so; the page MUST
NOT be given or copy the credential. The buttons MUST be disabled, saying
why, while the target is empty for a collector that needs one or a
parameter row is wrong; an optional target left empty MUST be left out. *Scrape a static target* MUST offer *Copy as* the
`/static-targets?targets=<name>` URL of the target chosen and its `curl`
command. A button MUST show what it copies in a box that can be selected,
copy it with the browser's clipboard where the browser allows it, and say
whether it did; clicked again while its text is shown, it MUST hide the box
and what was said, and copy nothing. The text MUST be put in with
`textContent` alone.

A run MUST be bounded by the probe's deadline (§ 3.2a), and by
`--probe.default-timeout`'s default when that is `0`, or a static target's
by its interval; at most 4 runs of the page MUST be in progress at once, a
run past them answered `503`. A run MUST be answered `200` with a JSON
object of `ok`, true when every stage succeeded and none carried on;
`verdict`, what a probe or the scrape would have answered, as the text
report says it; `series`, the exposition a probe would have served, to the
byte, sent once: no other part of the answer MAY repeat it. Series of more
than 1 MiB of text MUST be answered a page at a time: `series` the first
page, whole lines up to 1 MiB or one longer line alone, and `series_more`
with `bytes`, their length, `next`, where the next page begins, and `id`,
an unguessable id they are held under for 10 minutes, the most recent
64 MiB of them, the oldest let go first, `id` left out for series larger
than that; `GET /debug/series?id=<id>&from=<next>`, held to the run's own
checks (`X-Debug-Run`, same origin), MUST answer the next page as `series`
and `next`, left out after the last, `410` for series no longer held and
`400` for a `from` where no page begins. The page MUST show the pages it
has, say how much it has of how much, offer the next page and the rest,
and load the rest before exporting CSV or copying the report; `requests` and
`response`, what was sent and read, redacted and bounded as the text report
redacts and bounds them, each request sent with `start_ms` and
`duration_ms` from the run's start, the `phases` it timed (`name`,
`start_ms`, `end_ms`), and none it did not time, `failed` for one that got
no answer, a status of 400 or more or a reply that refused it (an smtp or ftp
reply of 400 or more, an imap `NO` or `BAD`, a pop3 `-ERR`), and its `attempt`; `stages` and `notes`,
the stages, each with `start_ms` and `duration_ms` as a request has them and
`fetch` on the one that made the requests, and the warnings the load would
give with every line the run logged; `lint`, the findings of the metric lint (§ 30.1a), each an object of
`collector`, `rule`, `metric` and `message`, which the page MUST show; and
`report`, the text report of a debug probe, whose first line names it a
debug run, the collector, whether it was written on the page, and what it
read. `report` MUST leave out the series of its last section and
`report_series` MUST be true when there are any, the whole report being
`report` and `series` one after the other, no line of `series` cut. The page and the
answer MUST be gzipped for a client that accepts it, at `--web.gzip-level`,
and counted in no answer metric.

The page MUST show a run's series both as a table, by default, and as
`series` unchanged, switched between by *Table* and *Text*, MAY keep the
choice in the browser, and MUST show a refused run's error as text. The
table MUST have a row for each sample of `series`, read from its text, each
with the sample's name with a histogram's or a summary's suffix, the metric
its `# TYPE` line names, that line's type, its labels, a bucket's `le` and
a quantile's `quantile` among them, and its value as the text writes it
(`NaN`, `+Inf`, a count as a whole number), a name that is not classic read
in its quoted form; and the columns `name`, one for
each label name any sample has, in alphabetical order, `value` and `type`,
and MUST put every text a run answers in it as text, never as HTML.
Clicking a column's header MUST sort the rows by it, ascending and then
descending; `value`, `le` and `quantile` MUST sort as numbers, `+Inf` and
`-Inf` included, and a sample without the label MUST sort last either way.
A filter MUST keep the rows whose name, a `label=value` or value holds its
text, case-insensitively, and a list of the metrics MUST keep one metric's;
the page MUST say how many rows are left of how many, `<n> of <m> series`.
It MUST draw at most 2000 rows, saying when there are more that it shows
the first 2000 and that a filter narrows them, and the text MUST stay whole.
A lint finding MUST be shown on the rows of the metric it names, by
`metric`, a series recording no rule, as its rule opening to its advice by
click or keyboard, not by hover alone; one about a metric no row is of MUST
be listed above the table. On a narrow screen the table MUST scroll in its
own box and the page not, at 320 pixels wide as on a desktop; the page's
panels MUST shrink to its width.

*Cancel* MUST abort the run in progress and be disabled while none is; a
new run MUST abort the one before it, which then MUST say nothing; a
cancelled run MUST be said to be cancelled, not to have failed. The page
MUST say what the result shown was made of — the collector, what it ran
on, the names of its probe parameters and when it ran — and MUST mark it
stale, keeping it in sight, while the collector, the response, the target
or a parameter differ from those; only a run that is answered MUST replace
the result and its mark, a failed, timed-out or cancelled run leaving both
as they were. The page MUST offer to copy the result's report, its
response body when that is text and the collector's YAML the run sent, and
to export the table's rows, as filtered and sorted, every one of them, as
CSV (RFC 4180, UTF-8 with a byte order mark, CRLF): a header of `name`,
each label name, `value` and `type`, a cell quoted where it holds a comma,
a quote, a line break or blanks at its ends, and a name, label or type that
begins with `=`, `+`, `-`, `@`, a tab or a carriage return written after a
single quote. Each MUST act on the result shown, not on the page as it
stands. A *Timeline* MUST lay out a run's requests from the run's start,
each a bar of its time with the phases it timed and its first byte, the
time between two requests a row of its own with what the trip waited for
when `wait` says, and MUST say why an HTTP request has no time for its
lookup, connection or TLS handshake (it reused an open connection, its
target is an address, or it ended first), never drawing it as 0. After the
requests it MUST have a row for each stage of the run, with its outcome, its
time and its note, a failed one marked as such with why it failed; the stage
that made the requests MUST be said on the row of a single request, and have
a row of its own above several. The page MUST NOT list the stages a second
time, and MUST leave the *Timeline* out while the *OTLP* tab shows the run's
spans. Below it, the answered request's
`$timings`, `$http_version`, `$remote_ip`, `$tls`, `$redirects` and
`$url`. An answer of the page's requests to the exporter that is not the
JSON asked for, or JSON with a failure's status and no `error`, MUST be
reported with its status, its type and at most 240 characters of its text,
an HTML page's without its markup, never as a JSON parser's error.

With `otlp.enabled` and an endpoint, and only then, every answer of a run
that ran MUST carry `otlp`, what the next OTLP export would send of the
run's series, and the page MUST offer an *OTLP* tab beside *Table* and
*Text*, at `edit` as at `full`, for every kind of run — a pasted response,
a target fetched, a static target's scrape, of a configured collector or
of the playground. It MUST be made by the export's own code, not by a copy
of it: the series a probe would answer, with `otlp.probe_attributes`'
attributes, under the exporter-wide resource, the playground's as a probe
of it would be; a static target's scrape's under the target's resource,
its `otlp.labels_as_resource` moved to it and `otlp.instance_id` set,
whether or not it sets `export_via_otlp`, which the tab MUST then say;
either resource with `otlp.exporter_instance`'s attribute and value, with
a note saying what the attribute is;
each series once and in the order a drained queue has them, the later of
two alike kept; named under `otlp.metric_names`; and checked against one
another as an export checks a resource's points, and against no other
point: not the other probes' or static targets', and not the exporter's
own series. A cumulative point's start time (a counter's sum's, a
histogram's, a summary's) MUST be its own time, as at a series' first
export, which the tab MUST say. Making it MUST NOT queue
anything, ask for or remember a series' start time, count in the
export's self-metrics or status, or send anything. It MUST be bounded: of
many points, `points` and `body` MUST have the first alone, the same ones,
at most 2000 and a request of at most 1 MiB of JSON (or one larger point),
and `left_out` at most 2000, a note saying how many there are.
`otlp` MUST be an object
of `metric_names`; `resource`, the resource's attributes, each a `key` and
a `value`, `service.name` first, `resource_help`, where they come from,
and `resource_notes`, that a static target's scrapes are not exported;
`scope`, its `name` and `version`; `points`, each with `prometheus`,
the name the exposition writes it under, `name`, `kind` (`gauge`, `sum
(cumulative, monotonic)`, `sum (cumulative, non-monotonic)`, `histogram
(cumulative)` or `summary`), `unit`,
`attributes`, `value` (a histogram's or a summary's count and sum),
`distribution`, a histogram's or a summary's alone, its `count`, its `sum`
unless it has none, a histogram's `buckets`, each with its own `count` and
the bounds `over` (excluded, absent of the first) and `up_to` (included,
absent of the last), and a summary's `quantiles`, each a `quantile` and a
`value`, all as text; and `notes`, one for each
change the export made of its series — a family exported as gauges and
why, `_total` taken off, a unit from a suffix, an attribute added by
`otlp.probe_attributes`, a label moved to the resource, a series' own
timestamp, a sum or count OTLP cannot leave out; `left_out`, each point
the export would leave out, with its `reason` in the words the export
logs it; `clashes`, the lines the export would log of them; `notes`,
what is particular to this run's export (no series, or more points than one request holds), and
`help`, what holds for every run's; and
`body`, the `ExportMetricsServiceRequest` the export would send of them,
its points at the run's time in whole milliseconds as the export's queue
keeps a point's,
indented, `{"resourceMetrics": []}` for none. The tab MUST show the
resource, the scope, the points as a table that sorts by a column's
header and keeps the rows that hold a filter's text, a histogram's
buckets as bars with each one's range, count and share, `notes` and
`resource_notes` in sight, `help` and `resource_help`, and those of the
log records and the spans, behind an ⓘ button beside the heading of their
part, a badge on a row with
notes that opens to them by click or keyboard, the points left out, and
the body folded away under the heading *Request body*, the part it is in
saying whose it is, with a *Copy* button, every text put in as text,
never as HTML. The page MUST show a body, the metrics' and the logs', as a
tree when it is JSON — a tree for each of several requests, one blank line
between them — and as text, saying it is not JSON, when it is not: each
object and array a node that folds behind a button reached by click or
keyboard that says whether it is open (`aria-expanded`), showing when
folded how many keys or items it has and its `name` or `key` where it has
one of them as a string; keys, strings, numbers, booleans, `null` and
punctuation each in a colour of the theme, readable in light and in dark;
a number as the body writes it; nodes open down to four levels below the
top and folded below; a folded node's comma, where another follows it,
after what it says of the node; a folded object of a `key` string and a
`value` object of one `*Value` field, as OTLP writes an attribute, saying
`<key> = <value>`; *Expand all* and *Collapse all* beside *Copy*, the
latter folding every node but the top. A node's children MUST be made
when it is first opened, and *Expand all* MUST make them in slices that
leave the page responsive. A node of any number of children MUST open
with all of them: they MUST be made in chunks, a chunk a frame, and MUST
NOT be passed as the arguments of one call, which a browser limits to
some 100000; a node MUST count as made only once its last child is. A
node whose children cannot be made MUST say so in their place, and a body
that cannot be shown MUST say so in place of the tree, never leaving the
last body's tree shown. *Copy* MUST copy the body's indented text, as
the answer has it. A long string MUST wrap within the panel, which keeps
its height and scrolls. With `otlp.logs` on too, `otlp.logs` MUST be the run's own
log lines as the records the log export makes of them, by the log
export's own conversion — `time`, `severity_number`, `severity_text`,
`body`, `attributes`, flattened and each key once, and `exported`, false
with a `note` for a line below `otlp.logs.level` — with its `level`,
`notes`, `help` and `body`, the `ExportLogsServiceRequest` of those exported, and
the tab MUST show them as *Log records*. None of them MUST be queued for
the log export. Without OTLP, a run MUST NOT carry `otlp` and the page
MUST NOT offer the tab.

With `web.ui.debug` on, the exporter MUST serve the OTLP endpoint test's own
page at `/debug/otlp`, which the Collectors page MUST NOT hold. While
`otlp.enabled` has an endpoint every page's sidebar MUST link it under
*OTLP*; without OTLP export the sidebar MUST NOT have the *OTLP* group. With `otlp.enabled` it MUST offer *Test the metrics endpoint*, with
`otlp.logs` on *Test the logs endpoint*, and with `otlp.traces` on *Test
the traces endpoint*, which `POST` to
`/debug/otlp-test` a JSON object with `signal`, `metrics` (also when left
out), `logs` or `traces`, with the `X-Debug-Run` header, refused as a run is
without it, from another site, with another content type or method, and
behind Basic Auth. Below `full` the buttons MUST be disabled with a note,
and the test MUST be answered `403`; with the export off, `logs` with
the log export off, or `traces` with the trace export off, `409`; another `signal` `400`; and while a test is in
progress, the server's whole, `429`, sending nothing. A test MUST send
one request, an empty `{"resourceMetrics":[]}`, `{"resourceLogs":[]}` or
`{"resourceSpans":[]}`,
to the endpoint the configuration in force names and no other, with the
export's headers, TLS, compression and timeout, and MUST NOT retry it,
whatever it answers. It MUST answer `200` with `ok`, `signal`,
`endpoint`, its credentials withheld, `sent`, the headers sent, every
`otlp.headers` value `<redacted>` whatever its name and the `Content-Type`
and `Content-Encoding` the export sets as sent, `body`, `status`, `took`, `failure`, the
connection's, TLS's or the timeout's error or the refusal in full,
`outcome`, what an export would make of the answer, `partial_success`,
`headers` and `response`, the start of the answer's body, and `notes`. It
MUST NOT count in the export's self-metrics, change what the status page
shows of the exports or readiness, or be taken by the log export.

The collector MUST NOT be put in force. A run MUST NOT be answered from or
fill the response cache, reading it only as a debug probe does, share a trip, reach the failure log or the exporter's log
but for one `info` line per run, which the log export MUST NOT take, be queued for OTLP, or be counted in any
collector's self-metrics, but a configured collector's Python worker series,
or in `http_exporter_probes_seconds_total`. A run that panics MUST be
reported as a debug probe that panics is, and logged with its stack, and a fetch MUST give back its trip slot however it ends.

Every run MUST be counted in
`http_exporter_debug_runs_total{kind, result}`, from 0: `kind` is `probe`,
`static` or `page`; `result` is `success` when the trip went through whole,
`failure` when it ran, or was taken and could not run for a trip slot or
the page's bound, and did not, and `invalid` when it was refused before it
ran for what it asked: a parameter, a collector, a static target's name, a
run's form or headers, or a source the level does not allow. A debug probe
or scrape the level does not serve, or whose `debug` value is not a
boolean, is no run, and MUST NOT be counted. The family MUST be absent at
`off`, and present with the kinds the level serves: `page` alone at `edit`,
every kind at `full`.

## 42.17a Switching the web pages by reload

Every setting of the web pages MUST be a key of `web.ui` in the
configuration, and none a flag: `enabled`, a boolean, true by default;
`debug` (§ 42.17); `debug_until`, an RFC 3339 time from which `debug` MUST be
`off`, without a reload, one that has passed being no error;
`status_refresh` (§ 42.14a); and `show_gone`, a duration from 0 to `24h`, `1h`
by default, of the allocator's diagram. `--web.allowed-hosts`, a guard of
every endpoint (§ 42.5), MUST stay a flag.

- With `enabled: false` every HTML page and every path under `/debug/` MUST
  answer `404`, and debugging MUST be off whatever `debug` says. `/probe`, the
  self-metrics, the static targets endpoint, `/health`, `/ready` and
  `/-/reload` MUST be served as before.
- An accepted reload, whatever its trigger, MUST apply `web.ui` to the next
  request, and a pages' request in progress MAY end as it began. What the
  pages show MUST be recorded with them off as with them on.
- A reload that changes `web.ui` alone MUST NOT affect anything else: probes
  and scrapes in flight, the static targets' schedule, results and backoff,
  cached results, kept connections, login tokens, the self-metrics' counts, the
  OTLP export and, in allocator mode, the members, the targets' owners and
  the generation of the static targets.
- `debug: dangerous` MUST take effect only when the first configuration in
  force since the start has it, in allocator mode without a cached bundle the
  first bundle. Set by a reload it MUST give `full` and be logged at `warn`.
  A reload that takes it out, or `debug_until`, MUST end it until the next
  start.
- A change of whether the pages are served or of the level in force made by
  a reload MUST be logged at `info`.
- The allocator MUST apply `enabled`, `status_refresh` and `show_gone` of the
  configuration that it serves to its own pages when it puts a changed file
  in force, and with `enabled: false` MUST go on serving its API, `/v1/status`
  and `/metrics`.
