# Development — Schemas, speed, the internet and the toolchain

This is a part of [Development](DEVELOPMENT.md), whose
[Contents](DEVELOPMENT.md#contents) lists the sections of every part.

---

## The configuration schema

These schemas are generated:

- `configs/config.schema.json`, `configs/collector-file.schema.json` for
  [collector files](CONFIGURATION-FILES.md#collector-files) and
  `configs/static-targets.schema.json` for the
  [static target file](STATIC-TARGETS.md), from the configuration structs;
- the target allocator's `configs/allocator-static-targets.schema.json` and
  `configs/probe-targets.schema.json`, from the structs that it decodes,
  with their rules in `internal/allocator/schema.go`.

After adding or changing a key, regenerate them all, or the test suite
fails:

```sh
make schemas
```

The committed files are the schemas of a build with every request type
except the opt-in ones, and with only the sql type's default drivers, which
is what `make schemas` runs. The tests that compare them with what the code
generates run only in that build.

- The schema that a single-type binary prints lists the types that it
  includes, and one built with an opt-in type or with `SQL_DRIVERS` lists the
  opt-in types and drivers that it includes, as its loader accepts them. A
  test in every build checks this.
- The file of those comparisons, `test/repository/schema_fullbuild_test.go`,
  is therefore built without `select_request_types` and without any
  `request_type_<name>` tag of an opt-in type or `sql_driver_<name>` tag. A
  test keeps its constraint naming every opt-in type and driver in the tree.
- The rest of `test/repository` also passes in the build with every opt-in
  driver, and in the one with every opt-in type.

Allowed values, patterns and descriptions that a struct cannot express are
added by path: in `configSchemaRules` for the configuration and collector
files and in `staticTargetsSchemaRules` for the target file, both in
`internal/config/configschemarules.go`, and, for a key that only one
request type takes, in that type's `KeyRules`, by the key's path under the
request block.

A key's allowed values are a list written once, which both the schema's
`enum` and the loader's check read: the lists of `internal/model/values.go`
(such as `model.OTLPMetricNamings`, with `model.Choices` writing a list as
an error names it, "prometheus or otel"), and the ones beside the code of a
key that belongs to one package, as `transform.NameEscapings` and
`model.LintRules`. A new allowed value goes in its list, and nowhere else.

When the exporter starts refusing a value, give the schema the rule too,
where a schema can express it, and add the value to
`test/repository/schemaloader_test.go`. That test passes each document of
its tables through both the committed schema and `config.Load`, and fails
when they disagree. What a schema cannot express goes in the key's
description and in that file's table of what only the exporter refuses: a
minimum duration, the range of a size, or how many bytes a size written with
a unit comes to (which is why a `limits.max_output_bytes` of `20B` is left to
the exporter, while one of `20` is refused by both).

A key that the schema holds to allowed values, a pattern or a length also
gets a row in the table of its request type,
`test/repository/schemakeys_http_test.go` and its neighbours for `grpc`, `graphite`, `localfile`, `sshfile`, `sql`, `dns`, `tlscert`, `ntp`, `kubernetes`, `s3file`, `redis`, `tcp`, `ldap`, `sshexec`, `icmp` and `snmp`.
A row has the document, the place of the key, a value that both accept and
one that both refuse, and whether both accept the file without the key and
with the key written `""`.

- An optional key treats `""` as the key left out; `optionalEnum` and
  `optionalPattern` say so in the schema.
- A rule about a key is built from `writtenKey`, which depends on the key
  being written, not on its being present.
- A test of the build with every request type fails until a constrained key
  has its row.

A key that takes a size (`model.ByteSize`) says `size: true` in its row,
which runs it through the ways that a number of bytes is written
(`sizeForms`). A number that YAML reads as a number is the whole number it
equals, to the exporter as to a schema, which receives the number and not
its spelling: `1e3` and `1.0` are sizes, and a fraction, a negative number
and the same spellings in quotes are refused by both.

- A test finds the size keys of the schemas by their pattern and fails until
  a new one has its row marked this way.
- The validator that those tests use accepts as an integer what a JSON
  Schema validator does, a number without a fraction however large: the
  range of a size is for the exporter to refuse, and the tables say so.

No key accepts a value that YAML reads as none (nothing after its colon,
`null`, `~`), and no list accepts such an entry. To a schema, null is none of
a key's types, and the exporter refuses it in the one walk of a document
beside the types that the schemas are generated from (`checkValues`,
`internal/config/yamlvalues.go`), so a new key needs nothing for it.

- `test/repository/schemanovalue_test.go` reads every key, list and mapping
  of names to values out of the committed schemas and passes a document with
  nothing at that one place through both. The tables above also pass each of
  their keys through both, written as `null` and as `~`.
- The validator that those tests use (`validateAgainstSchema`) reads null as
  a JSON Schema validator does. Do not let it accept null as any type again:
  that is how the schemas and the exporter came to differ on it unnoticed.

A key accepts the kinds of value that its schema allows, and the exporter
reads which kinds from the schema. The same walk refuses a scalar that YAML
reads as a boolean or a number at a key whose schema type is only `string`
(`schemaKinds`), and a YAML 1.1 boolean word, such as `yes` or `off`, at a
key that takes a boolean; the decoder accepts both.

- `schemaFor` gives a text key the types `string`, `number` and `boolean`,
  because free text written `1` or `true` is the text it spells, and makes a
  key with allowed values or a pattern `string` only.
- Giving a key an `enum` or a `pattern` therefore makes the exporter refuse
  `key: 1` there, with nothing more to do: the error says to quote the text
  or, for a key with an `enum`, which values it accepts.
  `TestTheKeysHeldToTextAloneAreTheSchemas` (`internal/config`), which names
  those keys, fails until the key is added to it.
- A key that is a name or a word without a pattern says `"type": "string"`
  in its rule, as a rule's `name` does.
- `test/repository/schemakinds_test.go` reads every place of the committed
  schemas where a single value is written and passes a boolean, a number,
  such a word and a quoted number there through both. The tables above pass
  each of their keys through both, written as `true` and as `1`. A row whose
  key takes more than text, and whose text the exporter refuses for reasons
  that a schema cannot express, says which (`booleanAlone`, `numberAlone`).
- The validator receives a document as an editor would pass it
  (`documentValue`): a mapping key by its text, and a date written without
  quotes as the text that it is in YAML 1.2.

A name that a collector writes (a rule's or a label's) is a classic name, or
any name, depending on the collector's `name_escaping`, which a key's own
pattern cannot read. The patterns are in `collectorSchemaRule`, under a
condition on the collector, and the loader's side is
`transform.TakesLabelName` and `checkMetricName`.
`test/repository/schemaloader_names_test.go` checks that the two agree under
each value of the key and each kind of transform.

A block that `enabled` switches on is left unchecked while it is off, by the
schemas as by the exporter. A rule about the value of one of its keys
therefore goes in the block's `then`, which applies with `enabled: true`
(`otlpSchemaRule`), not on the key. A keyword that the key's type gives it,
such as a whole number's `minimum`, is removed from the key by `nil` in its
rule. `test/repository/schemaloader_otlpoff_test.go` passes every key of the
`otlp` block through both, switched off and on, and fails for a key that its
table lacks.

A key written as only blanks is not the key written `""`: it is text, which
the key accepts or refuses. The table of
`test/repository/schemablanks_http_test.go` records what the schema and the
exporter say about both forms, for the keys of a rule, of its labels and of
a collector that say what is read. A new key of that kind gets a row there.
Where blanks can only be a mistake that the exporter would go on to read
something with, as a label's `expression` of blanks was, both refuse them.

## Dashboards

The Grafana dashboards of `dashboards/` ([README](../dashboards/README.md))
are generated too. Their rows and panels are described in
`internal/exporter/dashboardspec_test.go`, and the JSON is written by
`internal/exporter/dashboardrender_test.go`:

```sh
make dashboards
```

It runs `TestTheDashboardsAreCurrent` with `-update-dashboards` in a build
with every request type, the opt-in ones included, so each type with
families of its own gets `dashboards/types/<type>.json`. Without the flag
the test fails when a file differs from what the generator writes; a build
checks the files of the types it has. Other tests read the files as Grafana
imports them:

- `TestEachDashboardRowHoldsItsGroupsFamilies` (`internal/exporter`) holds
  each row to the families of the group its title names, and the exporter's
  dashboard to a row of every group but `types`, collapsed when the group is
  off by default or is an integration.
- `TestTheDashboardsAreGrafanasModel` (`test/repository`) checks the model:
  the uids, the schema version, the variables, the grid, a query and the
  data source variable in each panel, and each query's brackets, functions,
  ranges and variables, with every metric held to `job` and `instance` and a
  collector's series to one side of `http_method`. It also checks what All
  stands for, each panel's description, a stat's one colour, a table's merged
  queries and that no panel counts the seconds since a time of `0`.
- `TestTheAllocatorsDashboardListsTheFollowers` (`test/repository`) keeps the
  allocator's variables to a family its followers publish.
- `TestTheDashboardsShowEveryDocumentedFamily` (`test/repository`) finds a
  panel for every family that `docs/SELF-METRICS.md` and the allocator's
  docs list, and none for a family they do not.

A new self-metric family, request type or allocator metric therefore fails
the tests until its docs list it and a panel shows it: add the panel to the
row of its group in `dashboardspec_test.go`, or, for a request type's own
family, nothing, since the type's dashboard is made from its registration,
and run `make dashboards`.

## Measuring speed

Measure a change with the benchmarks below before and after, on a machine
doing nothing else, three runs each, old and new in turn. `ns/op` varies with
whatever else runs, while `B/op` and `allocs/op` do not, and they say the
most about a change that saves allocation. A profile shows where the time
goes:

```sh
go test -run '^$' -bench 'Probe/prom/n=5000$' -benchtime 2s -cpuprofile cpu.out ./internal/exporter/
go tool pprof -top cpu.out
```

The results of past changes are in their commits and pull requests, not
here, as they hold only for the code they measured.

| Benchmark | Where | What it measures |
| --- | --- | --- |
| `Probe` | `internal/exporter/probe_bench_test.go` | A whole probe, for each transform, over 100 and 5,000 items: the request to a target on the same machine, the decode, the transform, validation and the answer. `jq_cached` is answered from the cache, and `/gzip` compressed; `jq_detected` and `jq_sniffed` leave `decoder.type` to the response; `python` and `prescript` hand the items to a Python worker. |
| `ProbeTraced`, `ProbeFilebeatExample`, `ProbeGRPC` | `internal/exporter/probe_bench*_test.go` | A probe with its trace recorded, the Filebeat example's probe, and a `grpc` probe. |
| `AnHTTPProbe` | `internal/fetch/tripcost_http_test.go` | What one `http` request costs the fetch. |
| `CSVDecode`, `CSVPaddedBody` | `internal/decode/csvrows_bench_test.go`, `csvquotesallocs_test.go` | The csv decoder over wide headers, short rows and long bodies, with what the decoded rows hold. |
| `YAMLDecode`, `YAMLMerge` | `internal/decode/yamlkeys_test.go`, `yamlkeysmerge_test.go` | A YAML body, and one with a merge (`<<: *base`) of a large mapping. |
| `DocumentCharset` | `internal/decode/documentcharset_bench_test.go` | Finding and converting a body's character encoding. |
| `JQCompiledOnce`, `JQPerItemField`, `JQItems`, `JQCompiledPerEvaluation` | `internal/transform/exprcache_test.go`, `internal/expr/exprcache_test.go` | jq programs compiled once and run per item. |
| `MetricSetValidate` | `internal/model/validate_test.go` | Checking a probe's series. |
| `Exposition` | `internal/exporter/exposition_test.go` | Writing an answer in the text format and in OpenMetrics. |
| `CachePut`, `ProbeCacheKey` | `internal/exporter/cache_test.go`, `fingerprint_test.go` | Storing a response in the cache and computing its key. |
| `FollowReload`, `FollowReloadProbeWait`, `FollowReloadSchedule` | `internal/exporter/reloadfollow_bench_test.go` | Following a reload of 50, 500 and 2,000 collectors, unchanged, changed or added; how long a probe that arrives meanwhile waits; and the static target schedule. Each reports `locked-ns/op`, the time under the lock. |
| `PlanOfManyTargets` | `internal/exporter/statictargetlooks_test.go` | One look of the static target schedule at 20,000 targets, which it makes each time one comes due. |
| `StaticTargetLookup`, `SelfMetricsSeedStatic`, `VerboseSelfMetricsRead` | `internal/exporter/staticlookups_bench_test.go` | The lookups by name of a static target's scrape and of the debug scrape, seeding the self-metrics, and a read of the per-request self-metrics, for 100 to 10,000 static targets. |
| `CollectorStats` | `internal/exporter/collectorstats_bench_test.go` | The read of every collector's statistics that each scrape of the self-metrics makes, steady and after a reload. |
| `NoteProbe`, `LogRuleFailures` | `internal/exporter/recentprobes_http_test.go`, `ruleperrule_http_test.go` | Recording a probe for the status page, and logging failing rules (`/full_log` while the log is full). |
| `OTLPPoints` | `internal/exporter/otlpkeys_bench_test.go` | The key built for every point of an OTLP export, as the queue and the start times use it. |
| `ValidateStaticTargetsAgainst`, `TargetsChecked` | `internal/config/targetcheck_bench_http_test.go` | Checking a static target file against a configuration. |
| `RefusedPairReload` | `internal/config/refusedpair_http_test.go` | A reload at 10,000 static targets whose files agree, or do not. |
| `DescriptorFilesCheck` | `internal/fetch/grpc/grpcdescriptors_bench_test.go` | Checking a `grpc` collector's descriptor files, as the configuration's watch does. |

Run one with `-run '^$'`, which runs no test, and its name:

```sh
go test -run '^$' -bench 'FollowReload' -benchtime 20x ./internal/exporter/
```

**Keeping it fast.** What was made fast stays fast through tests, not
benchmarks:

- The decoders, the transforms, the duplicate check and the body read each
  have a test that bounds their allocations per series or per body.
- The JSON decoder is compared with `encoding/json`, over a table and
  generated bodies (`internal/decode/jsondiff_test.go`).
- A rewrite made for speed may keep the code it replaced next to its tests
  while it is reviewed, to compare the two; once it is merged, that copy is
  deleted, and the tests of what the code does stay.
- What the failure log costs a scrape whose rules fail has its own
  benchmark, `LogRuleFailures` (nothing failing; one rule and thirty failing
  and remembered; and, as `/full_log`, one and thirty failing while the log
  is full and remembers neither), and a bound that does not depend on the
  length of the rules' expressions, for the remembered failures and for the
  full log alike (see the failure log, above).
- The allocation bounds are skipped under `-race`, which changes what is
  allocated; `make ci` also runs the tests without it.

## Tests that reach the internet

`make ci` never uses the network. The demo configurations under `examples/`
describe real services, though, and a stub replaying a captured response
cannot tell you when one of those services renames a field or a column: the
local tests keep passing while the shipped configuration silently stops
working.

`internal/exporter/external_e2e_test.go` closes that gap by probing the real
endpoints. It is off unless requested:

```sh
EXTERNAL_E2E=1 go test -run TestExternal -v ./...
# or
make test-external
```

Without `EXTERNAL_E2E` the tests are skipped with a message saying how to run
them, so `go test ./...` stays offline and deterministic. They are
deliberately not in CI: a red build caused by someone else's outage teaches
everyone to ignore red builds. Run them when changing a demo configuration,
and occasionally to catch a source that has changed.

A failure here usually means that the service changed or is unreachable, not
that this code broke, and the assertions say so. They check that the probe
returned 200, that each metric the configuration declares is present, and
that the per-row or per-entry labels survived.

The suite also holds the detailed tests of the status page demo,
`internal/exporter/grafanastatus_external_e2e_test.go`, which run its
configuration against a captured copy of status.grafana.com's summary. They
need no network but are opt-in like the rest.

A test file joins the suite by being listed in
`test/repository/externalgate_test.go`. Every test in it must be named
`TestExternal*`, so that `make test-external` picks it up, and must start
with `requireExternalE2E(t)`. `TestExternalSuiteTestsAreOptIn`, which does
run by default, fails when either is missing.

The default suite also covers every example, without the network.

- The tests in `test/repository` that check the examples (against the
  schemas, that each loads, that its scripts satisfy the contract, and that
  a static target file is valid with the configuration in its directory)
  walk `examples/` at any depth. A new example, a file or a directory like
  `examples/open-meteo/`, is therefore covered without a test naming it.
- A directory's collector files are read with its `config.yaml`, not as
  examples of their own, and a collector file that its `collector_files`
  does not name fails the tests.
- Nine examples run against a local stand-in that answers in the documented
  shape of their service, with every series asserted: Filebeat's
  (`internal/exporter/filebeat_example_test.go`), Open-Meteo's
  (`internal/exporter/openmeteo_example_test.go`, which also checks the query
  that the collector sent and scrapes the example's static targets), and the
  ECB's, the METAR one with its static targets, mempool.space's, the
  Prometheus demo server's, Frankfurter's with its pre-script, the USGS
  earthquake feed's with the warning that its incomplete row is logged with,
  and scrapethissite.com's countries page (`ecb_example_test.go`,
  `metar_example_test.go`, `mempool_example_test.go`,
  `promdemo_example_test.go`, `frankfurter_example_test.go`,
  `usgs_example_test.go` and `scrapethissite_example_test.go` next to them,
  on the stand-in of `example_standin_test.go` or, for the last, the plain
  site of `htmlfixtures_test.go`).
- Their fixtures under `testdata/` are written in the shape that each
  service documents, not captured from it, so it is the external suite that
  tells whether a service still answers that way.

The pages under `testdata/html` are written in the same way, each in the
shape of a page that collectors are pointed at: a load balancer's statistics
report, an appliance's layout tables around its data tables, lists and
dashboard cards, markup that no validator would accept, entities and
typographic numbers, what is in a page but is not its content, attribute
names of JavaScript frameworks, the forms that a value takes, and a hosted
status page.

- `internal/exporter/htmlfixtures_test.go` lists every file with what it
  stands for, and a test fails on a file that the list does not have and on
  one that no test reads.
- The `htmlfixtures_*_test.go` files next to it read each page with `css`
  and with `xpath` collectors written as a configuration file holds them:
  through the decoder and the transform directly, through `/probe` from a
  local server sending the `Content-Type` that a real one would, and from
  disk with the `localfile` request type, naming every series and every log
  line.
- The files under `testdata/html/charset` are one page in the encodings that
  a target may answer in (windows-1251, Shift_JIS, UTF-16 and the rest), and
  are deliberately not UTF-8: an editor that saves them as UTF-8 breaks the
  tests that read them. Some of them contain what only looks like a
  declaration of the encoding before their own (a `<meta>` in a comment, a
  description that mentions a charset), and the `.xhtml` ones start with an
  XML declaration, which is their only real declaration and names a
  different encoding from the other `<meta>`.

**golangci-lint.** Static analysis is configured in `.golangci.yml`, so a
local `make lint` and the CI run check exactly the same rules. Install the
pinned version with `make lint-install`; the Makefile and the CI workflow pin
the same version, and a test keeps them in step.

- `make lint` refuses to run with any other installed release: a different
  release enables different checks, so an older one passes locally what CI
  then fails (gosec's G705 taint check, for example, is newer than v2.5).
- `make lint-install` builds the linter with `go install`, which needs a Go
  at least as new as the one that release requires. Homebrew's
  `golangci-lint` or the release binary from GitHub work as well, as long as
  the version matches.

**gopls.** What VS Code and other editors underline comes from gopls, the Go
language server, not from golangci-lint, and some of its analyzers exist
only in gopls (`writestring`, which flags `b.WriteString(a + b)`, for
example). `make gopls-check` runs `gopls check` over every Go file of the
exporter's own (which excludes the copy of gojq in `third_party`) and fails
on any finding, and CI runs it too.

- Like the linter, it is pinned (`GOPLS_VERSION`) and refuses any other
  installed version.
- `make gopls-install` installs it into the same `GOPATH/bin` that the VS
  Code Go extension uses, so the editor then shows exactly what CI checks.
- If you let the extension auto-update gopls, the editor may show findings of
  a newer release before CI has them; bump the pin to follow.

**helm.** helm is pinned the same way: `HELM_VERSION` in the Makefile, which
every workflow that installs helm also installs, and a test keeps them equal.

- `make helm-test` refuses any other installed release, because helm
  releases word the schema's errors and render details differently: a chart
  test that passes with one can fail with another.
- `make helm-install` installs it with `go install`, setting the version at
  link time as helm's release build does. Built from source without that,
  helm reports only its release line, `v4.3`.
- `make helm-test` reads a release line alone as its `.0` release, so a helm
  built from source passes a `v4.3.0` pin and is refused against a `v4.3.1`
  pin. A version with a patch is compared in full, `v4.3.1` against `v4.3.0`
  too. (Homebrew's `helm` works too when its version matches.)
- To move to a newer helm, change `HELM_VERSION` and the workflows'
  `version:` together.

`make helm-test` makes every chart check that `ci.yml` makes: the same
renders, the same values that have to be rejected, and the same lines looked
for in what is rendered. A test
(`TestMakeHelmTestChecksWhatTheCIWorkflowChecks`) reads both and fails when
one has a case that the other lacks, so add a chart case to both.

Both go beyond the plain renders. They check:

- the Recreate strategy without a `rollingUpdate`;
- a monitor's `port` and `namespaceSelector` on both monitor types;
- the garbage collector's target (`goGC.percent` rendered as `GOGC`, and no
  `GOGC` by default);
- whole numbers given as `--set-json` gives them, as floating point, and
  rendered written out with no exponent (a count above 2147483647 is
  refused);
- a configuration file whose first line is indented;
- the chart as a dependency of a parent chart;
- the values that must be refused, among them: a monitor's `auth` without a
  `type`, a monitor's `port` given as a number, a `scrapeTimeout` longer than
  its `interval`, an Ingress without the Service, a mount at the
  configuration directory written with a trailing slash, a `goGC.percent`
  that is `off` with no Go memory limit, `0`, or set beside a `GOGC` entry
  in `env`, a `selfMetrics.path` at the static targets' status page, and an
  Ingress or a `LoadBalancer` or `NodePort` Service without `webAuth`, or
  with `webAuth` beside a configuration whose `web.basic_auth` does not read
  its files (with the renders with `exposure.allowWithoutWebAuth`, and with
  `testdata/chart/web-auth.yaml`, which does read them, next to them).

The Go tests in `test/repository` check the same behaviour in more detail,
but are skipped without helm, so a case worth keeping also goes into these
two lists.

Write a case that inspects what is rendered so that it keeps the render
first (`out="$(helm template ...)"`) and then reads `"$out"`. Neither `make`
nor the workflow's shell fails a pipeline whose first command failed, so a
check that some text is absent would pass on a render that failed. Every
such check in the two lists is written that way, and
`tools/check-manifests.py`, which the render is piped into, refuses a render
with no manifests for the same reason.

A check must also be able to fail, and the same reader reports whether each
one can (`TestEveryHelmCheckOfMakeAndCIFailsWhenItShould`), naming the file,
the line, and the recipe or step of a check that cannot. What it requires of
a check follows from how the two files run their shell:

- **How the shells run.** make runs each recipe line, with the lines
  continued onto it, in its own shell started without `-e`, and the line's
  result is that of its last command. A line of more than one command
  therefore starts with `set -eu`, and no line starts with make's `-`, which
  ignores a failure.
  - The Makefile leaves make's way of running a recipe alone: `.IGNORE`,
    `.ONESHELL`, `.SHELLFLAGS`, `MAKEFLAGS`, a `PATH`, a `SHELL` other than
    sh or bash, and a second rule for `helm-test` are reported.
  - GitHub starts a step's shell as `bash -e`, so a step needs no `set -e`.
    These are reported: a `shell:` (the step's, the job's default or the
    workflow's) that is not bash or sh started with `-e`;
    `continue-on-error` on a step or on the job; a step's `if` other than the
    chart steps'; any `if` on the job; and a `changes` step whose `chart`
    filter no longer includes `charts/**`.
- **A render that must succeed, or a line that must be found**, is a command
  on its own: nothing follows it with `||`, `&&` or `&`, each of which
  discards its failure, under `set -e` too. The one exception hands the
  failure to an `exit`, which ends the shell there: `check || exit 1`, or
  `check || { echo "..." >&2; exit 1; }`, on one line or on several.
- **A render that must be refused, or a text that must be absent**, is the
  only condition of an `if` whose `then` branch runs `exit 1`:
  `if helm template ... >/dev/null 2>&1; then echo "..." >&2; exit 1; fi`.
  Without the `exit 1`, the check prints its message and passes.
- **A check runs on every run of its block.** It stands at the top of the
  block, in the body of a `for name in value ...; do` loop whose values are
  written out, or is the condition of an `if` that stands there, and nowhere
  else: there is no guard that a check may stand behind. A check in a branch
  of an `if` (`if false`, `if [ -n "$SKIP" ]`, the `then` of a refusal),
  after `&&` or `||`, or in a loop over a variable, a command or nothing is
  reported. So is an `exit`, of any status, that does not belong to a check:
  an early `exit 0` ends the block before its checks.
- **Nothing in a block changes what its commands are or how it ends.** These
  are reported: a function or an `alias` (either can stand in for `helm`,
  `grep`, `python3` or `exit`), `.` or `source`, a `PATH`, `hash`, `return`,
  `exec`, `break`, `continue`, `set +e`, a `set` option other than `-e`,
  `-u`, `-x`, `-v` and `pipefail`, and a `trap`. The only trap allowed is the
  clean-up that both lists have, `trap 'rm -rf "$tree"' EXIT`: an `rm` alone,
  on `EXIT`.
- **How a render is read.** helm is piped only into `grep -q` as a command on
  its own, or into `tools/check-manifests.py`, both of which fail on an empty
  render. A kept render holds the one helm command, and is read as
  `echo "$out" |` or `printf '%s\n' "$out" |` into `grep -q` and a pattern,
  `python3 -c` or `tools/check-manifests.py`. Any other way of inspecting a
  render (a here-string, `[[ "$out" == *X* ]]`, a `grep` of a file,
  `grep -c`, `-F` or `-e`) does not count as a check, and is reported by name
  with the line to write instead: `echo "$out" | grep -q -- 'X'`.

The reader reports what it does not understand (`!`, `elif`, `while`,
`case`, a subshell, `{` anywhere except after a check's `||`) instead of
passing it.

- `TestAHelmCheckMadeToothlessIsNoticed` makes each such change (a
  `|| true`, a dropped `exit 1` or `set -eu`, a leading `-`,
  `continue-on-error`, an early `exit 0`, an `if false` around the checks, a
  `trap 'exit 0' EXIT`, a `helm` function, an `if` on the job and the like)
  to an in-memory copy of the Makefile's or the workflow's text, and fails if
  the reader does not report it.
- `TestAHarmlessEditOfAHelmCheckIsTakenOrToldHowToBeWritten` does the same
  with edits that weaken no check, and fails if one is refused without a
  finding that names it and says what to write, or is called a check that can
  never fail.
- A finding that a list "does not make this check of the chart" concerns one
  of the cases that the Go tests make too (`chartCasesMissing` in
  `test/repository/helmtest_test.go` lists them, each with its command line).
  Both lists make it with exactly that command line, so a case changed on
  purpose is changed there and in both lists.

The files that those cases render are in `testdata/chart`: a static target
document, `indented-first-line.yaml`, and `parent`, a chart whose one
dependency is the exporter's chart by a `file://` path.
`helm dependency build` writes a `charts` directory and a `Chart.lock` into
the parent, so `make helm-test` and CI build it in a temporary copy of the
two charts and the working tree stays unchanged; it needs no network. The
parent pins the chart's version, as a real parent does, and a test fails
when a chart version bump leaves it behind.

**The pre-commit hook.** Run `make hooks` once in a clone. It points git at
`.githooks`, whose `pre-commit` hook runs `make precommit` (`gofmt`,
`golangci-lint` and `gopls check` at the pinned versions, and `go vet`) and
refuses the commit when any of them fails, so a commit that CI would fail on
those checks is never made. `git commit --no-verify` skips it once. The tests
are left to `make test` and CI, because the race run takes minutes.

**The linter and the Go toolchain.** The linter pin is coupled to the Go
toolchain. golangci-lint type-checks with the `golang.org/x/tools` that it
was released with, which knows only the Go releases and export data formats
that existed then. Run an older release against a newer toolchain and it
does not report a lint failure; it fails on the standard library:
`file requires newer Go version` for a new minor, or, as v2.13.2 does against
Go 1.27.2, `export data version 5 is greater than maximum supported version
4`. Building it from source with the new Go does not help, because the
format reader comes from its pinned `x/tools`. The build uses the Go the
Dockerfile pins, so the pinned linter must be a release that supports that Go
(v2.14.0 for Go 1.27.2), and needs a bump when a Go release (usually a new
minor, here a patch) outruns it.

In addition to the standard linters, it enables `bodyclose`, `dupl`,
`errorlint`, `funlen`, `gocognit`, `gocritic`, `gocyclo`, `gosec`,
`misspell`, `nestif`, `nilerr`, `noctx`, `perfsprint`, `revive`, `unconvert`
and `usestdlibvars`. The repository is gofmt-clean, and CI fails on
unformatted sources instead of rewriting them.

The complexity linters hold every function outside the tests to a cyclomatic
complexity of at most 40 (`gocyclo`), a cognitive complexity of at most 80
(`gocognit`), nested `if` blocks of a complexity under 12 (`nestif`) and 120
lines of code, comments not counted (`funlen`). A function that goes past
one is split, each part a function with a name and comment of its own,
rather than the limit raised. Code outside the tests that is written out
twice, a run of 100 tokens alike (`dupl`), is written once and called from
both places. Likewise no Go file of the code, tests, `testdata` and
`third_party` aside, is over 2,000 lines (`TestNoGoFileOfTheCodeIsTooLong`):
one that grows past it is split into files by concern within its package. No
function of the code is called by tests alone
(`TestNoFunctionOfTheCodeIsCalledByTestsAlone`): one that only its package's
own tests call is in one of its `_test.go` files, and the few that the tests
of other packages set or read through are listed, each with why
(`testSeams`).

Of gocritic's checks that are off by default, one is on: `rangeValCopy`, from
1,024 bytes. A collector's definition (`model.Collector`) is 1,224 bytes, and
the largest other element that a loop takes by value is 656, in a test, so
what it reports is a loop over collectors by value, which copies every
collector to inspect it. Write `for i := range cfg.Collectors` and take
`c := &cfg.Collectors[i]`, or read `cfg.Collectors[i].Name`. A loop that
needs the copy, to change it and leave the configuration alone, keeps it and
says so beside a `//nolint:gocritic`, as the other exceptions in the code
do. A test in `test/repository` fails when the threshold is raised beyond a
collector's size or the check is dropped.

**govulncheck.** Known vulnerabilities are reported by
`.github/workflows/govulncheck.yml`, on a push to `main`, on every pull request and
weekly on Mondays, because an advisory can be published against code that
has not changed.

- It is for information only: the job never fails, so a new advisory cannot
  block a merge. Findings are written to the run's summary page and raise a
  warning on the run. A govulncheck that could not complete (for example,
  with the vulnerability database unreachable) warns too. Keep it out of the
  branch protection's required checks.
- `make vulncheck` runs the same pinned version locally, and a test keeps
  the Makefile and the workflow in step and checks that the step cannot fail
  the job.
- It covers the Go code alone. The image, its Debian and Python packages
  too, is scanned with Grype by `ci.yml`, `release.yml` and
  `image-scan.yml` ([Vulnerability scanning of the image](RELEASING.md#vulnerability-scanning-of-the-image)).

What is scanned is what ships and what the workflows run: the exporter, the
package at the root, and the repository's tools (`. ./tools/...`), each with
everything it imports.

- The packages that only tests use are left out: `internal/grpctest`, the
  stand-in gRPC server of the grpc tests; `internal/sshtest`, the stand-in
  SSH and SFTP server of the sshfile and sshexec tests; `internal/testutil`
  with its `alloctest`; and `test/repository`. An advisory for code that only
  a test reaches, such as the gRPC server (which the exporter never is),
  therefore raises no warning; the cost is that such an advisory is not
  reported at all.
- A test (`TestTheVulnerabilityCheckScansWhatShips`) keeps the Makefile's
  and the workflow's packages equal, fails for a command of the module that
  they do not cover, and holds the list of what is left out: a new package
  is either imported by something scanned or added to that list with its
  reason.

**Workflow files.** `make test` also validates the GitHub Actions workflows:
`test/repository/workflows_test.go` decodes every file under
`.github/workflows` with a parser that rejects duplicate mapping keys, and
checks that each step sets exactly one of `run` or `uses` and uses no unknown
keys. GitHub refuses to create a run for a workflow that it cannot parse,
which produces no jobs at all, so a CI step cannot catch that mistake in the
commit that introduces it: the checker would be in the file that GitHub
refuses to read. Running the tests before pushing is what protects you.

Every `uses:` in a workflow names its action by a full commit SHA, with the
release as a comment: `uses: actions/checkout@<sha> # v7.0.1`. Whoever
controls the action's repository can move a tag to other code, but not a
SHA. Write a new step in that form, looking up the SHA from the release's
tag, and leave the updates to Dependabot, which moves the SHA and the comment
together.
`test/repository/workflowpins_test.go` fails for any other form, a
commented-out `uses:` included, and for a `.github/dependabot.yml` without its
`github-actions` update.

**Chart templates.** `test/repository/charts_test.go` checks that every
manifest a template renders begins its own YAML document. A template that
renders more than one manifest (several declared, or one wrapped in a range)
needs a `---` before each, and neither `helm lint` nor `helm template`
notices a missing one: helm prints whatever the template produced, so two
manifests merge into a single document, and the chart fails only when
someone applies it. `helm-test` and CI render the chart with monitors
enabled, and also fail when the number of manifests exceeds the number of
documents that the output parses into.

A template never prints a number from the values directly. Helm reads the
numbers of a values file, and of `--set-json`, as floating point, and
`{{ .Values.replicaCount }}`, `toString` and `printf "%v"` print one of a
million or more with an exponent, `2e+06`. `--set` passes an integer, so a
test that sets the value with `--set` does not reveal this.

- A whole number goes through the `wholeNumber` helper of `_helpers.tpl`,
  with its name and its range. The helper writes it out and fails rendering
  for a fraction or a number outside the range, and the values schema has
  the same maximum.
- A value that may also be text goes through the `text` helper before it is
  inspected.
- A sub-tree passed to `toYaml` needs neither: `toYaml` writes out a whole
  number of up to eighteen digits, because it goes through JSON, which does
  (`runAsUser: 1000680000`, and `2e9` as `2000000000`). Only a fraction of a
  million or more, and a number beyond what 64 bits hold, come out with an
  exponent.
- `test/repository/chartwholenumbers_test.go` renders each such value from a
  values file, and a test there fails for an integer of the values schema
  that has no maximum and is not listed as one that a sub-tree passes to
  `toYaml`.

**gosec suppressions.** A few `gosec` findings are deliberate and are
suppressed narrowly, with the reason stated at the suppression:
`request.tls.insecure_skip_verify` is a documented opt-in, and the exporter
necessarily reads the configuration, target document and credential files
whose paths the operator supplies (G304).

Two more are limited to the one file each applies to instead of being
excluded globally:

- G704 reports the outbound request as server-side request forgery, which
  accurately describes what this program is: an exporter whose job is to
  fetch a URL that an operator supplied. It is excluded on
  `internal/fetch/fetcher.go` only. The exposure is bounded by the scheme
  allowlist, the response size limit and each collector's
  `request.allowed_targets` and `request.denied_targets`, which the operator
  sets to say which hosts, addresses and networks its requests may reach,
  checked again on every redirect and connection
  (`internal/fetch/targetpolicy.go`).
- G703 reports the Dockerfile path that `tools/depupdate` takes on the
  command line as attacker-controlled. That is a developer tool with no
  untrusted caller, so it is excluded under `tools/`.

## The Go toolchain

Every job builds, tests, lints and checks for vulnerabilities with the Go
the image is built with: `.github/actions/image-go` reads `GO_VERSION` from
the Dockerfile and has setup-go resolve that minor to its newest patch
release. So CI tests the Go that ships, the archives and the image of a
release use the same Go, and govulncheck checks that Go's standard library.

- A new Go arrives by the Dockerfile update (`update-docker-deps.yml`), which
  runs the suite with it before it proposes it, and not by a floating
  `stable`, under which Go 1.27 broke main between two commits that changed
  nothing (it reordered TLS 1.2's curves). The update itself resolves the
  newest versions with `stable`, the one setup-go outside `image-go`; a test
  fails for any other.
- No workflow installs Go with `go-version-file`, which would pin the exact
  version of the `go` directive, an old patch release without its security
  fixes; a test fails if one does.
- The `go` directive in `go.mod` is something different: it is the *minimum*
  that the module requires, raised by dependency updates and not by
  whichever toolchain builds it, so it stays where the dependencies put it.
- The Dockerfile pins `GO_VERSION` to a released minor, which
  `tools/depupdate` keeps moving within the major.

The two can drift apart in a confusing way: a dependency bump raises the go
directive in a pull request that touches no workflow, and from then on every
build fails with `go.mod requires go >= X`, with nothing nearby to explain
it. `test/repository/goversion_test.go` ties them together: it checks that
every Go version that the workflows request, and the one that the Dockerfile
pins, satisfies the go directive, so `go test ./...` catches the mismatch
instead of the next red build.

**Changed paths.** GitHub Actions uses changed-path detection. Every job of
`.github/workflows/ci.yml` runs `dorny/paths-filter` with the one filter in
`.github/ci-filters.yml`, which the repository tests read too. Each job that
runs Go then calls `.github/actions/go-job`, under the filter's `go` output:
it sets up Go, the Python the image ships with its libraries, the Python
modules only the tests use, and downloads the Go modules. The repository
tests read its steps as each job's own.

- The checks of the whole repository (formatting, lint, gopls, vet and build,
  also with each request type on its own, and the repository's own tests,
  `test/repository`) run for changes to anything that the repository tests
  read: Go sources, `go.mod` and `go.sum`, the workflows and
  `.github/actions/`, `charts/`, `configs/`, `dashboards/`, `examples/`, `testdata/`,
  `docs/` and every top-level `*.md`, the `Dockerfile`, `.dockerignore`,
  the `Makefile`, `tools/`, `.golangci.yml`, `test/python/`,
  `.github/dependabot.yml`, `.gitignore`, `.githooks/`, `LICENSE` and
  `.artifacthub-repo.yml` (the filter's `go` output). A documentation-only change therefore runs the repository tests
  too, which check the docs.
- `TestTheGoFilterMatchesEveryFileTheRepositoryTestsRead` takes every string
  literal of `test/repository`'s Go files that names an existing path of the
  repository, from its root, and fails for a file that no pattern of the
  `go` output matches: a file that those tests read, whose change alone
  skipped them, would be merged unchecked. When it fails, add the file to the
  `go` output of `.github/ci-filters.yml`.
- Under the same output, `build` builds the code for `darwin` on `amd64` and
  `arm64`, linking both commands, because the release builds archives for
  macOS from it. `image` builds the image from the `Dockerfile` with
  `docker/build-push-action`, pushing nothing, loads it, and runs its
  `--version` to check the revision that it was given. A change that breaks
  either fails on its pull request instead of at release time.
- The Helm lint and template checks run for changes under `charts/`,
  `configs/` and `testdata/chart/`, the files that the chart steps render. A
  change under `charts/` runs the Go checks because the template guard above
  lives there, and is least useful on exactly the changes that would break
  it.
- A tag push runs nothing. A release tag names a commit on `main`, and the
  release workflows wait for the run its push to `main` started
  ([Releases](RELEASING.md#ci-has-to-pass-first)).
- A pull request's runs start once GitHub has made its test merge commit,
  which can take a minute or more after the pull request is opened. A pull
  request merged before then has no run of its own; the run of its merge's
  push to `main` still tests the commit, and is the one a release waits for.
  A pull request that shows no checks after a few minutes gets them with an
  empty commit pushed to its branch (`git commit --allow-empty`), or by
  being closed and opened again. A branch protection rule on `main` that
  requires the `ci` checks keeps a pull request from being merged without
  them.

**Sides.** The tests of the packages themselves are split into two sides,
each run only when something that it depends on changed.

- `tools/ci-packages.sh allocator` lists the target allocator's packages,
  `cmd/pue-allocator` and `internal/allocator`.
  `tools/ci-packages.sh exporter` lists every other package except
  `test/repository`, so a new package lands on the exporter's side by
  default.
- The filter's `allocator` and `exporter` outputs list, for each side: the
  directories of the module's packages that its packages and their tests are
  built from (`go list -deps -test`); the files outside those that its tests
  open (the exporter's tests read `examples/`, `configs/`, `testdata/`,
  `charts/`, `docs/`, the README and the `Dockerfile`); and what CI runs them
  with (`go.mod`, `go.sum`, `ci.yml`, its filter, the scripts, and for the exporter
  `test/python/`).
- A change to only `internal/allocator` runs the allocator's tests and the
  repository checks, not the exporter's. A change to only
  `internal/exporter` runs both sides, because the allocator's end-to-end
  test runs the exporter.
- `test/repository/cisides_test.go` recomputes the lists (every Go file,
  embedded file and `testdata/` file of those packages, and every existing
  path outside its own directory that a string literal of a side's package
  names). It fails for a file that a side needs and its list leaves out, for
  an entry that matches none of them, for a file that a side's list matches
  and the `go` output does not (the setup steps run under `go`), and for a
  package tested by no side or by both. When it fails for a new package or a
  new file that a test reads, add its directory or the file to the side's
  list in `.github/ci-filters.yml`.

**Jobs.** CI runs its jobs side by side, so it takes about as long as its
longest job:

- `lint` runs gofmt, golangci-lint (the default build, the opt-in sql
  drivers' and the opt-in request types') and gopls.
- `build` runs `go vet`, the default build, darwin's, and the builds with
  the opt-in sql drivers and request types with their tests.
- `discovery-rules` vets and builds every package with the discovery rules,
  and tests those whose tests link them, with the repository's checks of
  the rules ([The discovery rules](DEVELOPMENT-TESTS.md#the-discovery-rules)).
- `image` builds the image, with its layers read from and written to the
  GitHub Actions cache (`type=gha`, `mode=max`) through buildx, so a change
  to the sources alone downloads no module and installs nothing in the
  runtime stage again. The build context is the files the binaries are
  built from and nothing more (`.dockerignore` leaves everything out and
  lets those back in): a change to the tests, the docs, the chart or the
  workflows leaves every layer cached.
  `TestTheImagesBuildContextIsTheSourcesItBuilds` holds the list to the
  files `go list` says the two binaries are built from, with every request
  type and sql driver; a new top-level directory of packages is let in
  there.
- `race` runs the race suite of `internal/exporter`, which has by far the
  most tests, and `race-rest` that of every other package of the exporter's
  side (`tools/ci-packages.sh exporter-core` and `exporter-rest`, which
  together list each package of the side once, as a test checks).
- `request-types`, a matrix over the request types (its checks are named
  `test (<type>)`), vets, builds and lints each type on its own under the
  `go` output, and runs the exporter's tests with it under `exporter`. Of
  the type packages, `internal/fetch/<name>`, which build with any tags, it
  tests the type's own alone (`tools/ci-packages.sh`); `test` tests them all
  in the default build.
- `scaffold` runs `TestANewRequestTypeIsWiredByTheScaffold` alone under
  `go`: the minutes that it takes to build a copy of the tree with two new
  request types. The step of `test` that runs the repository tests skips it
  with `-skip`.
- `allocator` runs the allocator's tests, once and then under the race
  detector, when the `allocator` output reports a change. The allocator's
  tests are not run with each type on its own: those that need a type are
  built with it, so such a build runs only part of them, and each type's job
  already vets and builds the allocator with it.
- `test` keeps the repository tests, the exporter's tests (under `exporter`)
  and the chart steps; a test fails when it runs a linter or a build again.

Each of the other jobs starts with `test`'s setup steps except helm's,
written out again, and `TestTheGoJobsOfCIStartWithTheSetupOfTest` fails when
a copy differs from `test`'s, so change them in every job at once. `image`
runs no Go and no Python, which the `Dockerfile` brings itself, so it starts
with only the first three of them (checkout, the filter and the step
`changes`), and the test requires the whole setup of a job as soon as it
sets up or runs Go or Python.

The jobs gate their steps on the changed-path filter's outputs instead of
using a job-level `if`: a job whose steps are skipped still passes under its
own name, while a matrix job skipped as a whole is reported under a name that
no check expects.

`make ci` runs the same commands one after another, each over every package
(`./...`) where CI names a side's packages, so it runs everything whatever
changed. `make test` skips the scaffold test as `test` does, and
`make test-scaffold` runs it as `scaffold` does.
`TestTheScaffoldTestRunsInAJobOfItsOwn` fails for a test that a go command of
CI or of `make ci` skips and that no other command there runs with `-run`,
so a test moved out of a suite into its own job still runs.

**Permissions.** Every workflow sets `permissions` at its top, read-only, so
no job runs with the repository's default token, which may write to
everything. A job that has to write grants itself the scopes it needs, and
`test/repository/workflowpermissions_test.go` lists each job's write grants
and fails for any other, so a new grant is a deliberate change to that list.
The release workflows publish only once CI has passed on the tagged commit:
their `preflight` job runs `tools/ci-passed.py`, which `cipassed_test.go`
runs against a stand-in of the GitHub API (`docs/RELEASING.md` says what
counts as passed and how to release once it has).
