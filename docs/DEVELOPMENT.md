# Development

```sh
make fmt        # rewrite the whole tree with gofmt, tools/ included
make fmt-check  # fail if any source needs gofmt
make lint       # golangci-lint, same configuration and version as CI
make gopls-check  # gopls check, what VS Code shows, at CI's version
make hooks      # once per clone: a pre-commit hook runs make precommit
make precommit  # fmt-check, lint, gopls-check and vet: what the hook runs
make test-quick # while writing a change: go test -short ./..., once, no race detector, the slow tests left out; a few minutes
make test       # go test ./..., then with -race, twice, in a random order; the scaffold test is left to test-scaffold
make test-scaffold  # TestANewRequestTypeIsWiredByTheScaffold alone: make new-request-type on a copy of the tree
make vet
make build      # bin/prometheus-universal-exporter and bin/pue-allocator, every request type; REQUEST_TYPES=http builds only those listed, OPT_IN_REQUEST_TYPES=mqtt adds opt-in types
make run EXAMPLE=open-meteo  # make build, then bin/prometheus-universal-exporter with the example's
                #   configuration and static targets on 127.0.0.1:8080; PORT=, HOST= and ARGS= change
                #   that, any opt-in types the example needs are added, and EXAMPLE= alone lists the examples
make build-request-types  # go build ./..., then go vet and go build for each request type on its own
make test-request-types  # go test once for each request type built on its own
make lint-request-types  # golangci-lint's unused check for each request type built on its own
make build-opt-in-types test-opt-in-types lint-opt-in-types  # vet, build, test and lint the build with every opt-in request type
make helm-test  # helm lint and the template scenarios CI renders, with the pinned helm
make vulncheck  # govulncheck, for reference; not part of make ci
make new-request-type NAME=<name> [OPT_IN=1] [GO_NAME=<GoName>]  # a new request type's files and wiring; not part of make ci
make ci         # what CI runs, one after another: fmt-check, lint, lint-request-types,
                #   gopls-check, test, test-scaffold, vet, build-request-types, test-request-types,
                #   the sql drivers' and the opt-in request types' builds, and helm-test

make test-external  # opt-in; probes real third-party endpoints
make test-gnmi-interop  # opt-in; the gnmi type against Google's gnxi reference target, run locally
```

**Binaries.** `make build` puts the binaries in `bin/`, and `make run`
always builds before it runs, so the binary that runs is never one built
before a pull. A plain `go build .` leaves `./prometheus-universal-exporter`
in the repository root instead, ignored by git and soon older than the one
in `bin/`; `make build` warns while it is there.

**Examples.** An example is either a directory under `examples/`, named by
the directory, such as `open-meteo`, or a file
`examples/config.<name>.<format>-test.yaml`, named by `<name>`, such as
`ecb`. A directory's configuration is its `config.yaml`, next to an
optional static target file and any collector files that its
`collector_files` names. `tools/run-example.sh` reads the names, the files
and the opt-in request types that an example needs (a `type: <name>` line
of an opt-in type) from the tree.

Before it runs the binary, it prints:

- the landing page's URL;
- the status page's URL, which every example has (its recent probes fill as
  soon as anything probes);
- the first probe URL that the comment opening the configuration gives as
  `curl '…/probe?…'`, when the collector it names belongs to the example
  and its target is one that a local run can reach: `localhost`,
  `127.0.0.1`, `[::1]`, or a DNS name with a dot that is not a placeholder.
  A first label ending in `-host`, an address of one network, or a name
  under `example.com` or a top-level domain such as `example`, `local`,
  `internal` or `svc` is a placeholder. For a placeholder, such as
  filebeat's `filebeat-host`, it prints the probe with `<your target>` in
  its place.

`HOST` is `127.0.0.1`, so that an example is reachable from this machine
only. `HOST=0.0.0.0` or `HOST=::` serves it to the network, and the URLs
printed are then on `localhost` or `[::1]`, which a browser on this machine
can open. An IPv6 `HOST` may be given bare or in brackets (`HOST=::1`). An
empty `HOST=` fails before anything is built.

## Contents

This page is in parts, a file each; the list below holds the sections of all
of them, in order.

- [Changelog](#changelog)
- [The specifications](#the-specifications)
- [Goroutines of a fetch](#goroutines-of-a-fetch)
- [Code layout](#code-layout)
  - [How a request type is registered](#how-a-request-type-is-registered)
  - [Adding a request type](#adding-a-request-type)
  - [Adding a secret store](#adding-a-secret-store)
- [Running the tests](DEVELOPMENT-TESTS.md#running-the-tests)
- [Repeatable tests](DEVELOPMENT-TESTS.md#repeatable-tests)
- [Tests of a build with only some request types](DEVELOPMENT-TESTS.md#tests-of-a-build-with-only-some-request-types)
  - [Opt-in request types](DEVELOPMENT-TESTS.md#opt-in-request-types)
  - [The discovery rules](DEVELOPMENT-TESTS.md#the-discovery-rules)
  - [The sql request type](DEVELOPMENT-TESTS.md#the-sql-request-type)
- [Test data](DEVELOPMENT-TESTS.md#test-data)
- [The configuration schema](DEVELOPMENT-TOOLS.md#the-configuration-schema)
- [Dashboards](DEVELOPMENT-TOOLS.md#dashboards)
- [Measuring speed](DEVELOPMENT-TOOLS.md#measuring-speed)
- [Tests that reach the internet](DEVELOPMENT-TOOLS.md#tests-that-reach-the-internet)
- [The Go toolchain](DEVELOPMENT-TOOLS.md#the-go-toolchain)

## Changelog

A pull request that changes what someone running the exporter or installing
the chart sees adds a file of its own, `changelog.d/exporter/<name>.md` or
`changelog.d/chart/<name>.md`, and does not edit `CHANGELOG.md`, so that pull
requests do not conflict. The file holds, each only when it has lines:

- under `### What changed for you`, what an upgrade makes them do or notice
  (a key or value renamed or removed, a default changed, a metric renamed);
- under `### New` and `### Fixed`, the rest.

The lines become part of a GitHub Release's description, so they are
written for users. A refactor, a test or a CI change adds none.
[`changelog.d/README.md`](../changelog.d/README.md) shows a file, and
[Releases](RELEASING.md#release-notes) describes how a release combines the
files into its section of [`CHANGELOG.md`](../CHANGELOG.md).

## The specifications

A change writes its rules once, as MUST rules, in the section of the feature
that it changes:

- [`SPECIFICATION-EXPORTER.md`](SPECIFICATION-EXPORTER.md) for the exporter;
- [`SPECIFICATION-CHART.md`](SPECIFICATION-CHART.md) for the chart;
- the *Specification* section of a request type's page, `<TYPE>.md`, for
  what belongs to that type alone, its section of § 5.1 (every type except
  `http` has one, listed under
  [The other request types](SPECIFICATION-EXPORTER.md#the-other-request-types)).
  The sections above it are what a user reads of the type, and it holds the
  rules, so that a change to a type is a change to one page.

The two specifications, [`REQUESTS.md`](REQUESTS.md),
[`CONFIGURATION.md`](CONFIGURATION.md) and this page are kept in parts, a
file each for a range of their sections, `<PAGE>-<PART>.md`, which the
first file lists in order; the section numbers stay as they were. A part
opens with its title and a line that links the first file, before a rule.
`TestAPageInPartsListsThemAll` fails on a part the first file does not list,
on one that does not link it, and on one longer than 2,500 lines, which is
split again; `TestNoPageIsLongerThanAPart` fails on any other page of
`docs/` longer than that, which is split into parts then. The tests read such a page whole, its parts put back together
in order.

§ 34 holds only the rules that the test suite is held to. A change adds no
list of its tests or of the cases they cover, because each test says what it
checks in its name and its comment. `TestTheSpecificationsListNoTests` fails
on a test named in a specification or on a § 34 section that lists an
area's cases.

## Goroutines of a fetch

A panic of a scrape is recovered where its goroutine starts, and fails only
that scrape. A goroutine that a fetch starts itself is outside that
recovery, and its panic would end the exporter. Each such goroutine that
runs the type's code (asks a server, reads or parses an answer) therefore
hands its panic back to the scrape (`internal/fetch/goroutinepanic.go`):

- `defer panicked.keep()` in each of several goroutines that the fetch waits
  for, with `panicked.raise()` after the wait;
- or `panicToError` around the work of a goroutine whose error is what it
  hands over, which `FetchCollector` raises.

A goroutine that only closes a connection or copies bytes needs neither.

## Code layout

The `main` package at the root holds only the command line (`main.go`), its
allocator mode (`allocator.go`), the `--dry-run` report (`check.go`) and
the sign-in of `--login.authorize` (`signin.go`), with the tests of the command line
itself (`cli_test.go`, `shutdown_test.go`).

- The target allocator's command line is `cmd/pue-allocator`, with its own
  tests.
- `tools/depupdate` is the command that proposes updates for the versions
  that the Dockerfile pins ([Dependency updates](DEPENDENCIES.md)).
- `demo/feed` is the command that plays the fake backends of the live
  demo (a shop, an inventory file, node metrics, an OTLP receiver and a
  Kubernetes API), which CI records the demo's pages against
  ([Live demo](DEMO.md)); nothing of the exporter imports it.
- The tests that check the repository as a whole (the documentation, the
  chart, the workflows, the Dockerfile, the shipped examples and schemas,
  and the layering below) are in `test/repository`, a package of tests only,
  which runs from the repository root.
- A directory whose name begins with `zz_`, such as a demo kept in a
  checkout, is a throwaway folder: git ignores it, and the repository's
  tests, the sides of CI (`tools/ci-packages.sh`) and the lint pass over it.

Everything else is under `internal/`, in packages that each import only the
ones above them in this list:

| Package | What it holds |
| --- | --- |
| `internal/hook` | `hook.Var`, a package variable that tests set in place of a clock, a file system call or a time to wait, read and set atomically, since work that outlives a test may read one while another test sets it ([Repeatable tests](DEVELOPMENT-TESTS.md#repeatable-tests)). It imports nothing of the exporter. |
| `internal/oneshot` | What the exporter's and the allocator's command lines share for the flags that do one thing and exit: `--print-schema` and its choices, and the refusal of two such flags together. |
| `internal/model` | The shared data types: the configuration as written, the static target file, and `MetricSet`, what a probe produces. |
| `internal/allocapi` | What the target allocator and an exporter in allocator mode say to each other: the heartbeat, the bundle, the API's paths and timings, the rendezvous hash (`Score`) the allocator's weighted placement ranks the members by, and the bounds of a replica's capacity. |
| `internal/redact` | What withholds credentials wherever the exporter or the target allocator shows a URL, a header's value, an error or a text it did not write: the names that read as a credential's (`CredentialName`), how a URL's query is shown (`Query`) and the walk of an error's chain (`WalkErrors`). It imports no other package of the exporter. |
| `internal/schemarule` | The building blocks of the configuration schema's rules, shared by the request types' `SchemaRule` and `KeyRules` and the rest of the schema: a key that is written, a name in any case, a duration or a size of at least so much. It imports no other package of the exporter. |
| `internal/pagekit` | What the HTML pages of the exporter and of the target allocator share, so they look and behave alike: the design tokens (`LightColours`, `DarkColours`, `Scale`: the colours, the 4/8 spacing, the radius, the type sizes) and the stylesheet built on them, the app shell's style and script (`chrome.css`, `shell.js`: the top bar, the side menu and its drawer, the skip link and the ⌘K palette), the theme button and the head script that applies the theme kept, the logo in the bar (`LogoImage`), the logo as the browser-tab icon (`logo.svg`, a copy of `docs/logo.svg`), the pages' Content-Security-Policy, the refresh controls of a page that refreshes itself, the parameters a page's form sends again to keep its other settings (`OtherParams`), and how a page writes a duration (`1m`, not `1m0s`), a rate (`1500`, not `1.5e+03`), a share (`12.5%`) and an age (`Age`). It imports no other package of the exporter, so a request type's status section uses it too. The stylesheets, scripts and theme button are files of their own under `pages/`, which the package embeds, as the exporter's and the allocator's pages are. |
| `internal/statusviews` | What the pages of the chained collectors and of the request types share, on the exporter and on the target allocator's leader, which shows every exporter's: the chain's diagram, the template, style and script of the tables, and the folding of long texts. |
| `internal/webguard` | The checks of where a browser's request comes from that the exporter and the target allocator share: `CrossSite`, a request that a page of another site made, by its `Sec-Fetch-Site` or, over plain HTTP where the browser sends none, its `Origin`; and `Hosts`, `--web.allowed-hosts`, the `Host` names a server without a credential answers by, refusing a public name that DNS rebinding could have pointed at it. It imports no other package of the exporter. |
| `internal/kubeapi` | Listing objects from a Kubernetes API server over its REST API, with the standard library alone: the in-cluster address, token, CA and namespace of a pod's service account, and a listing of a path page by page with continue tokens, a bound on each page and the API server's refusals as errors; the `kubernetes` request type and the target allocator's Kubernetes discovery list with it. |
| `internal/expr` | jq, regex, CSS and XPath compilation, with bounded caches. |
| `internal/fetch` | The `http` request type, in its build-tagged `requesttype_http.go`, with what `graphite`, `jmx` and `gcpmonitoring` build on of it (`HTTPParts`, set in a build with any of them), Google's access tokens in `gcptoken.go`, which the `gcp` secret store and `gcpmonitoring` share, the token the exporter's own logins keep, those and Vault's, in `heldtoken.go`, the signing of a JWT in `jwtsign.go`, what the network types share in `nettypes.go`, `nettls.go`, `netbroker.go` and `netpassword.go`, the shards a target of `gcpmonitoring` and `kafka` may name in `shards.go`, `kafka`'s AWS_MSK_IAM token in `kafkaawsiam.go`, behind `s3file`'s tag, `http`'s `request.fastcgi` checks in `fastcgi.go`, `request.unix_socket`'s checks, of `http` and `tcp`, in `unixsocketpath.go`, the value rule of `tcp`'s and `sshexec`'s placeholders in `linevalue.go` — probe parameters, path parameters, request templates and the HTTP transports. |
| `internal/fetch/dns`, `internal/fetch/tlscert`, `internal/fetch/ntp`, `internal/fetch/icmp`, `internal/fetch/modbus`, `internal/fetch/mqtt`, `internal/fetch/websocket`, `internal/fetch/radius`, `internal/fetch/whois`, `internal/fetch/sip`, `internal/fetch/amqp`, `internal/fetch/nats`, `internal/fetch/smtp`, `internal/fetch/imap`, `internal/fetch/pop3`, `internal/fetch/ftp`, `internal/fetch/snmp`, `internal/fetch/redis`, `internal/fetch/tcp`, `internal/fetch/ldap`, `internal/fetch/localfile`, `internal/fetch/s3file`, `internal/fetch/sshfile`, `internal/fetch/sshexec`, `internal/fetch/kubernetes`, `internal/fetch/sql`, `internal/fetch/kafka`, `internal/fetch/ipmi`, `internal/fetch/mongodb`, `internal/fetch/jmx`, `internal/fetch/gcpmonitoring`, `internal/fetch/modbusrtu`, `internal/fetch/bacnet`, `internal/fetch/opcua`, `internal/fetch/solarmanv5`, `internal/fetch/chrony`, `internal/fetch/gnmi`, `internal/fetch/grpc`, `internal/fetch/graphite` | The request types that are packages of their own, each registering its type with `fetch.RegisterRequestType` when it is imported; `icmp`'s unprivileged ICMP socket is in `icmp/icmpsocket.go` and `icmp/icmpsocket_unix.go`, `dns`'s wire format in `dns/dnswire.go`, `modbusrtu`'s serial port in `modbusrtu/serial*.go`, `gnmi`'s messages in `gnmi/wire.go`. |
| `internal/fetch/sshclient` | The SSH connections, keys, known hosts and targets that `sshfile` and `sshexec` share, with the connections each keeps to a host. |
| `internal/fetch/filesource` | The file reading that `localfile`, `sshfile` and `s3file` share: a file or a directory under `request.root`, from an `os.Root`, an SFTP session or a bucket. |
| `internal/fetch/ber` | The Basic Encoding Rules of ASN.1 that `ldap` and `snmp` share: lengths, elements and integers, written and read. |
| `internal/fetch/modbusregs` | What `modbus`, `modbusrtu` and `solarmanv5` share: the reads of `request.read`, their protocol data units, the RTU frame of a read and the checks of its answer, its CRC included, the values read from it, and the loop of a scrape's reads, traced and counted. It registers nothing. |
| `internal/fetch/bacnetwire`, `internal/fetch/opcuawire` | The wire formats of `bacnet` and `opcua`, which the allocator's `bacnet_who_is` and `opcua_find_servers` sources speak too: BACnet/IP's BVLC, NPDU and APDU, ReadPropertyMultiple, Who-Is and I-Am; OPC UA's binary encoding, secure channel of policy None and Basic256Sha256, session, Read, GetEndpoints and FindServers, and its stand-in server (`opcuawire.NewStandIn`) for the tests of other packages. They register nothing, so the allocator links neither type. |
| `internal/fetch/mailauth` | How `smtp`, `imap` and `pop3` log in: the SASL mechanisms, `request.auth`'s schema rule, and the OAuth 2.0 tokens of `request.xoauth2`, kept between scrapes. |
| `internal/fetch/fastcgi` | The FastCGI client of `http`'s `request.fastcgi`: a RoundTripper that sends an HTTP request as a FastCGI responder's and reads the CGI answer as an HTTP one. It needs nothing of `internal/fetch`, whose `fastcgi.go` registers it, behind `http`'s tag. |
| `internal/fetch/fetchtest` | What the tests of those packages share. Only tests import it. |
| `internal/requesttypes` | The imports of the request types that are packages of their own, one file a type under the build constraint that decides whether a build has it; `internal/config` imports it, so every program and test that reads a configuration knows its build's types. |
| `internal/discovery` | What the target allocator and the exporter's static target file share of discovering targets: every kind of source, which both check and run (`sources.go`, the kinds' keys being `internal/model`'s `DiscoverySource`), and the names, targets and labels a `discovered_targets` entry makes of what a source found, the check of entries' and rules' names, the in-cluster Kubernetes listing (`kubernetes.go`), and the discovery rules' status and metric families (`rulestatus.go`). The exporter's reading and running of an entry is in `internal/config` (`staticdiscovery.go`, `staticdiscoveryrun.go`). |
| `internal/discovery/rules` | The opt-in discovery rules ([Discovery rules](DISCOVERY-RULES.md)): the endpoints each kind of observer gives, the Kubernetes roles' listings, and the rules (`match`, `when`, `from_annotations`, templates) and their evaluation. It is built in under the `discovery_rules` tag alone: `internal/config/discoveryrules.go` registers it as `discovery.Rules`, and `internal/discovery/rulesapi.go` holds what the exporter (`internal/config/staticrules.go`) and the allocator (`internal/allocator/observers.go`) call it by. |
| `internal/decode` | Decoders for every response format, the Prometheus text parser, and charset conversion. The `protobuf` decoder's descriptors are read in `internal/fetch/grpc` (`protobufdecoder.go`), with the `grpc` type's, which registers the decoder with `internal/fetch`. |
| `internal/transform` | The transforms and metric rules, each transform in a file of its own (`jq.go`, `regex.go`, `xpath.go`, `css.go`, `csv.go`, `prometheus.go`) beside what they share (`transform.go`), the Python worker pool and the worker itself, a Python program (`pythonworker.py`) the binary embeds and runs with `python3 -c`, the states scripts keep between runs (`pythonstate.go`), the checks run on rules and scripts at load, and the metric lint (`lint.go`), the advice on the series a collector makes that `--dry-run` and the debug report give. |
| `internal/config` | Loading, validating and reloading the configuration, collector and target files, and their JSON Schemas. A file for each concern: reading and loading a document (`load.go`); checking a collector (`config.go`), its metric rules (`rulechecks.go`) and the `otlp` section (`otlpchecks.go`); the `Manager` that holds what is in force and watches the files (`manager.go`), and its reloads (`reload.go`). |
| `internal/allocclient` | The exporter's side of the target allocator in allocator mode (`--allocator.url`): the heartbeats to every instance of the allocator, the long poll for its bundle, and the cache directory a bundle is written into, checked in and put in force by swapping one symbolic link, for the configuration manager to reload ([Target allocator](ALLOCATOR.md)). |
| `internal/exporter` | The HTTP server and the one pipeline probes and static targets share (`pipeline.go`): cache, shared probes, limits, self-metrics, readiness, static targets and OTLP export. The OTLP metrics export is in files by concern: the OTLP/JSON model and the resource (`otlp.go`), the conversion of a series' points (`otlpconvert.go`) and of names that clash (`otlpclashes.go`), the queue of points waiting (`otlpqueue.go`), the export loop (`otlpexport.go`), its delivery in requests (`otlpdeliver.go`) and its status (`otlpstatus.go`). Its pages' HTML is in `pages/`, embedded (`pages.go`), each placing what the pages share, written once in Go, by its name, `@@name@@` (`pagekit.Fill`). |
| `internal/allocator` | The target allocator, whose command line is `cmd/pue-allocator`: its input files and the probe targets file, the member list from heartbeats, allocation and handover, bundles, service discovery and its HTTP API, its status page's HTML and stylesheet in `pages/`, embedded as the exporter's are. Its time goes through a `Clock`, so its tests move a clock of their own by hand ([Target allocator](ALLOCATOR.md)). |
| `internal/healthcheck` | `--healthcheck` of the exporter and of the target allocator: the URL of `/ready` or `/health` at the `--web.listen-address` given, the one request, and the exit status with a JSON line saying why it failed. It imports `hook` alone. |
| `internal/testutil` | Helpers shared by the tests of several packages; imported only by tests. Among them the HTTP targets, each closed when the test ends: those that answer every request alike (`Serving`, `Target`, `Failing`, `HeaderTarget`, `TLSServing`, `SlowTarget`), one whose answer the test changes (`SwitchTarget`), one that holds requests until the test releases them (`HeldTarget`), and `OwnServer`, a server of the test's own handler whose URL has a path of its own, so that a client an earlier test left running, reaching a port given out again, is answered 404 and is neither counted nor given the first answer; `CountedTarget` and the tests' other counting targets are OwnServers, but for those that answer with absolute paths or build their own URLs from the host; `FreeTCPAddress` and `ClosedUDPPort`, an address of 127.0.0.1 with nothing on it, for a process to listen on or for a connection or a datagram to be refused at, whose port is below the range the system gives a socket bound to port 0, so that no other test's socket takes it meanwhile and a datagram socket is never given the very port it sends to; and `TCPStub`, the stand-in server of the `tcp` type's tests in `internal/fetch` and `internal/exporter`: a TCP or TLS server, its certificate written to a file, handing each connection to the test, which plays memcached, ZooKeeper or a server that never ends its answer; `DNSStub`, the stand-in DNS server of the `dns` type's tests and the allocator's `dns_sd` tests, over UDP, TCP and TLS; and `SNMPAgent`, the stand-in agent of the `snmp` type's, answering v1, v2c and v3 at every security level. Also certificates made for a test (`SelfSigned`, `ExpiredCertificate`), and `EditOwn` and `EditCollectorOwn`, which edit the keys a request type keeps of its own, of any type. The package within it, `internal/testutil/alloctest`, is how a test measures what a function allocates and how it takes a smaller input under the race detector ("Repeatable tests" below), and imports nothing of the module so that the tests of `internal/model` can use it too. `internal/testutil/tier`, which imports nothing of the module either, holds `tier.Slow`, the first line of a slow test, which `make test-quick` leaves out ("Running the tests" below). |
| `internal/grpctest` | An in-process gRPC server for the `grpc` type's tests, with a queue service compiled from `.proto` sources at run time, reflection and TLS; imported only by tests, so no build links it. |
| `internal/sqltest` | A stand-in database for the `sql` type's tests: a `database/sql/driver` that answers each statement with the rows the test gave it, holds a query until its context ends, fails pings or connections, and records the transactions begun and how, the statements run before the query, the values bound and the connections opened and closed. It imports `database/sql/driver` alone, and the exporter reaches it through the type's own pools (`fetch.UseSQLTestDriver`). |
| `internal/kubetest` | A stand-in Kubernetes API server for the tests of `internal/kubeapi` and of the `kubernetes` type: an HTTPS server answering a listing of the objects a test gave it a page at a time, as the limit asks, with continue tokens, refusing a request without the token of its service account directory with `401`, answering `403` and `404` as the API server does, slow to answer when told to, and recording the requests; it writes the service account directory and sets the environment of a pod. It imports nothing but the standard library. |
| `internal/redistest` | A stand-in Redis server for the `redis` type's tests: a TCP or TLS server, its self-signed certificate written to a file, answering RESP2 commands as Redis and Valkey do — AUTH with or without a username against the password it was given, NOAUTH before it, SELECT of the databases 0 to 15, INFO of the sections a test gave it, all or one by name, and any other command with the raw reply the test set — with a hook that answers a command with any bytes, to play a broken, hostile or silent server, and the commands it was sent recorded. It imports the standard library alone; imported only by tests. |
| `internal/ldaptest` | A stand-in LDAP server for the `ldap` type's tests: a TCP server, or a TLS one for `ldaps://`, its self-signed certificate written to a file, answering LDAPv3 messages in BER as a directory server does — a simple bind, anonymous or as an account it was given, `invalidCredentials` to a wrong password, StartTLS unless told to refuse it, and a search of the entries a test gave it by base, scope and filter, with the attributes asked for, a page at a time with the Simple Paged Results control unless told to ignore it, and continuation references — with a hook that answers a request with any bytes, to play a broken, hostile or silent server, and the requests it was sent recorded, each filter written back as RFC 4515 text. It imports the standard library alone; imported only by tests. |
| `internal/kafkatest` | A stand-in Kafka cluster for the `kafka` type's tests: brokers over TCP, or TLS with httptest's certificate, whose file it writes, answering Kafka's protocol at the versions the type sends — ApiVersions, with versions a test may narrow to play an old broker, SaslHandshake and SaslAuthenticate for PLAIN, SCRAM and OAUTHBEARER against the users and token it was given, every other request refused before a login, Metadata of the brokers, topics and partitions a test gave it, ListGroups, DescribeGroups and OffsetFetch of its groups, and ListOffsets of the partitions each broker leads — with a hook that answers a request with any bytes, brokers a test may stop, and the requests each broker was sent recorded. It imports the standard library alone; imported only by tests. |
| `internal/ipmitest` | A stand-in BMC for the `ipmi` type's tests: a UDP server answering IPMI 2.0 over the LAN — the RMCP+ Open Session request and RAKP 1 to 4 under cipher suites 3 and 17, then each command signed and encrypted — with Get Device ID, Get Chassis Status, the SDR repository's records, which `FullRecord` and `CompactRecord` write, each sensor's reading, Get SEL Info and DCMI's power reading as the test sets them, and a completion code, a lost datagram, a cancelled reservation or a BMC that answers records only in parts when the test asks for one; imported only by tests. |
| `internal/mongotest` | A stand-in MongoDB server for the `mongodb` type's tests: a TCP server answering OP_MSG commands — hello, or isMaster of a server before 4.4.2, buildInfo, the SCRAM-SHA-1 and SCRAM-SHA-256 logins of `saslStart` and `saslContinue`, serverStatus, replSetGetStatus, listDatabases, dbStats, listCollections and `$collStats` with their cursors and getMore — from what the test sets, with users, refused commands, checksummed answers, batches a document long and a login ended by an empty exchange when the test asks for them; imported only by tests. |
| `internal/bacnettest` | A stand-in BACnet/IP device for the `bacnet` type's and the allocator's tests: a UDP server answering ReadPropertyMultiple with the properties a test gave it, and an error for another, and Who-Is with an I-Am; as a router, it answers for the device behind it at a network and MAC alone. |
| `internal/gcpmonitoringtest` | A stand-in Cloud Monitoring API for the `gcpmonitoring` type's tests: an HTTP server answering `metricDescriptors.list` (by prefix, with `activeOnly` and pages) and `timeSeries.list` (by type and project, within the window asked, with pages, and of a folder's projects), and `metricsScopes.get`, from what a test sets, the metadata server's token endpoint, and refusals when a test asks for them. |
| `internal/jolokiatest` | A stand-in Jolokia agent for the `jmx` type's tests: an HTTP server answering a bulk POST of `version` and `read` requests on `/jolokia/`, a read of an ObjectName or of a pattern of them, from the MBeans a test sets, with basic authentication and refused reads when a test asks for them. |
| `internal/sshtest` | An in-process SSH server with an SFTP subsystem for the `sshfile` type's tests, and commands for the `sshexec` type's, run by the test's own function or by `/bin/sh`, with their exit statuses, signals and stderr, serving the test's own temporary directories, with host keys, key and password authentication, encrypted client keys, a switch that makes it stop answering, a limit on the sessions of a connection, counts of the sessions open and of the directory entries listed, and a hook that serves SFTP sessions in the test's place; imported only by tests, so no build links it. |

A package's tests live next to it, unless they need more than it can import.
A test that validates a whole configuration lives in `internal/config`, and
one that probes through a running `Server` lives in `internal/exporter`,
even when what it checks is a transform or a request type.

### How a request type is registered

A request type registers a `fetch.RequestType` from the `init` function of
its package, `internal/fetch/<name>`, whose files carry no build tag;
`internal/requesttypes/<name>.go` imports the package under the build
constraint that decides whether a build includes it. `http`, the type
`internal/fetch`'s pipeline is built around, registers from
`internal/fetch/requesttype_http.go`, under the constraint of its
`internal/requesttypes/http.go`, which names it with the other types for
the build tools and the tests. The registration holds everything that
the exporter knows about the type. The rest of the exporter reads it from
the registry, `fetch.RequestTypes`, instead of naming the type: nothing in
package `main`, `internal/config`, `internal/decode`, `internal/exporter` or
`internal/transform` names a request type. `TestCorePackagesNameNoRequestType`
keeps it so, with an allowlist of the same words used with another meaning,
such as the graphite decoder or `tcp` as a network.

- `Name`, `Fields`, `Config`, `Overrides` and `TargetFields`: the type's
  name, the keys of the request block's common part that it accepts, the
  struct of the keys that only it accepts (below), the probe parameters that
  may change them, and the keys that a static target may set.
- `Requester`: what every type does. It is an interface, and each
  registration gives a small value of it (`httpRequester{}`,
  `tcpRequester{}`).
  - `Validate` checks a collector's request and fills in its defaults.
    Its errors name the key and not the collector, `request.unit 300 is
    not a unit identifier`: `fetch.ValidateRequest` puts the collector's
    name before each, once. Checks that several types make are shared:
    `fetch.CheckTLSBlock` for the certificate files and the server name of
    `request.tls`, `fetch.CheckNetAccount` for `request.username` and
    `request.password_file`, `model.HasControl` for control characters.
  - `Fetch` performs one request.
  - `CheckTarget` checks a target.
  - `Label` and `Method` give the `url` and `http_method` labels of the
    per-request self-metrics.
  - `Display` renders a target for logs.
  - A type whose target is a URL embeds `fetch.URLTarget` (http's label,
    method and display) and overrides what differs, as graphite does with
    `Method`.
- The optional hooks, function fields that a type without the capability
  leaves nil:
  - a target that a probe may leave out (`OptionalTarget`);
  - the checks of a static target's request (`CheckOverride`,
    `CheckTargetRequest`);
  - the files read at a request or at load (`CheckFiles`, `ReadFiles`,
    `NamedFiles`);
  - what `--dry-run` shows of its request's policy (`Policy`);
  - the method and body of a request made over HTTP (`MethodBody`);
  - connections kept across scrapes (`Follow`, `CloseConnections`,
    `Connections`, `ConnectionLimit`, `ConnectionPools`);
  - logins (`Logins`).

  They stay fields instead of methods of `Requester`, so that a type without
  the capability says nothing, instead of implementing a method to say that
  it has none.
- What the rest of the exporter knows about the type:
  - its own self-metric families (`Families`); the shared ones follow from
    its keys and hooks, `Connections` and `ConnectionLimit` giving those of
    kept connections and the target lists giving
    `http_exporter_targets_refused_total`;
  - its own counters (`Counters`), `http_exporter_<type>_<suffix>`, which
    its requests count in with `fetch.CountType` and the table of
    [SELF-METRICS.md](SELF-METRICS.md#request-types-own-counters) lists, a
    test holding the two to each other; a count in a series the type does
    not declare, which could not be published, fails the tests of
    `internal/exporter`;
  - whether its cached responses are revalidated (`Revalidates`);
  - what the Collectors page asks for as its target
    (`TargetHint`, a label and an example of its forms, or `NoTarget`), and
    what a response of it pasted there is (`AnswerHint`). Both
    are required: a type registered without them fails at its start, and
    `TestTheCollectorsPageAsksForTheTargetOfEveryType` renders every type's;
  - whether the Collectors page's playground may be of it (`DebugPage`);
  - its decoder (`JSONAnswer`, `Decoder`, `Rows`, `FileExtensions`); a type
    with `JSONAnswer` is listed in `jsonAnswerTypes`
    (`internal/config/jsonanswer_test.go`), whose test checks every such
    type's decoder and transform;
  - the article that its name is read with (`Article`);
  - its rule in the configuration schema (`SchemaRule`) and what the schema
    says about its own keys (`KeyRules`);
  - the templated parts of its request and the encoding of their values
    (`Templates`, `TemplateEscapers`), the filters that a field of its own
    kind takes (`TemplateFilterRules`, as grpc's message takes only those
    that write JSON), and whether a probe's overrides replace it
    (`templateReplacers`);
  - the places that a refusal of unused probe parameters names
    (`UnusedParams`).

  The shared template code, `requesttemplate.go`, keys no rule by a field's
  place: `TestTheSharedTemplateCodeKnowsNoFieldOfOneType` fails for a file
  of `internal/fetch` that every build compiles and that compares a
  templated field's `where` with a literal.

**A type's own keys.** A collector's `request` block is written flat, with
its type's keys beside `type`, but only the keys that several types take are
fields of `model.RequestConfig`, its common part.
`TestTheCommonPartHoldsNoKeyOfOneType` fails for a field there that only one
type takes. The keys that only one type takes are fields of the type's own
struct, declared in its file next to the registration and given as its
`Config`, such as `fetch.TCPConfig{}` with `send` and `terminator`.

Give a key the name another type has for the same thing, without a prefix of
the type's: `transport` belongs to both `dns` and `sip`, and `region` to both
`s3file` and `kafka`. Two types may each have an own key of one
name as long as its field has the same Go type in both; the schema then holds
what either allows and both descriptions.

- The loader reads `request.type` and puts the keys that belong to that type
  into a value of its struct, which the collector holds in `Request.Own`.
  It is written back flat when the collector is written as YAML (its cache
  key, a reload's comparison).
- A key that belongs to another type goes into `Request.Foreign`, which the
  validation refuses, as it refuses a key of the common part that the type
  does not take.
- The block keeps the order of its keys in the file, `Request.Order`
  (`internal/model/keyorder.go`). Of several refused keys, the error
  therefore names the first in the file, whatever refuses each, and a check
  of several similar keys ranges over them in that order
  (`model.InFileOrder`), never over a map.
- The decoder asks the registry which keys a type refuses
  (`model.RequestKeys.Refuses`), so that an unknown key after one of them is
  refused only once that key is gone.
- The type reads its keys with a typed accessor (`tcpRequest(c).Send`) and
  writes a changed value back into `Own`. `Own` is a value, so a copy of a
  collector is a copy of its keys.
- A key's schema is made from its field's Go type, like every other key's,
  with what the type's `KeyRules` say about it by its path under the request
  block: its description, and any pattern or bound.

**Builds without the type.** A build without the type contains neither the
struct nor the rules. It still knows the keys, from
`internal/fetch/requestkeys_catalogue.go`, a catalogue of the own keys of
every type in the tree, with the Go types of their fields and their
schemas.

- A type of `internal/model` is recorded by its name. A type that belongs to
  the request type, such as redis's `RedisCommand`, is recorded by its
  structure, which a build without the request type rebuilds to read the key
  into. Such a build therefore refuses what a build with the type refuses of
  the value.
- A build that left out `tcp` refuses `send` under another type as a key of
  another type, in the same words as a build with every type, and its schema
  describes `send` in the same way.
- `make schemas` writes the catalogue from a build with every type, by
  running `TestTheRequestKeyCatalogueIsCurrent` (`internal/config`) with
  `-update-request-keys`. Otherwise that test holds the catalogue to the
  structs.
- What a rule derives from the build, such as the drivers that
  `request.driver` names, comes from the generating build, which has the
  default drivers: a build without `sql` describes `driver` with them.

A new type is therefore its own files and the build wiring (the guard file,
the tag script, the Makefile's and CI's loops and the documentation's marked
lists, each checked by a test), the catalogue that `make schemas` writes, and
nothing in the core. `make new-request-type` writes the files and the wiring
([Adding a request type](#adding-a-request-type)). Only `requesttype.go` in
`internal/fetch` names every type in the tree, built or not, in
`KnownRequestTypes` and `optInRequestTypes`, so that a configuration that
names a type the build left out is told so.

**Errors that name a position.** An error whose text names where in the
response it happened (a row, a node, an item, a line), or a size or a
duration that it measured, is made with `model.Errorf`, with the number
given as a `model.Position`, a `model.Size` or a `model.Elapsed`:
`model.Errorf("CSV column %q is empty in row %d", column, model.Position(row))`.

- The text reads as `fmt.Errorf`'s would. The type marks which part of it
  changes from scrape to scrape, so that the
  [failure log](LOGGING.md#repeated-failures) treats the failure as the same
  wherever it happens (`model.SameFailureText`,
  `internal/model/samefailure.go`). Made with `fmt.Errorf`, such an error is
  a new failure for the log on every scrape where it moves.
- A number that the configuration gave, and a value read from the response,
  are written as they are.
- `model.Errorf` builds its text when the text is requested, not when the
  error is made, so a rule that fails on every row costs no text for the rows
  that are only counted. Give it values that do not change (strings,
  numbers, errors), never a byte slice, a builder or a buffer that is written
  to again: build the string first.
- It wraps what `fmt.Errorf` would: the errors that its format names with
  `%w`.
- Where a failure names one of several things kept in a map, such as the
  labels of a series, name the first by name, so that the text is the same
  on every scrape.

**Errors from libraries.** An error whose text a library built cannot carry
this information, so it is given the text that identifies it where it
enters the exporter, with `model.SameFailureAs`. This happens for a CSV, an
XML and a YAML syntax error in `internal/decode`, and for whatever a failed
fetch has of the one connection or attempt in
`internal/fetch/samefailure.go`, the one place where every request type's
error leaves the package.

- The value is taken from the error's type where the type has it
  (`(*net.OpError).Source`, a stream's number).
- Where a library keeps the value only in its text (a YAML line, a gRPC
  status message), that text is parsed for the one form that the library
  writes, in that place only, and a text of another form is left whole. Add
  a form there with a test that provokes the real failure, never a search
  for numbers.
- A gRPC status message comes from the target as often as from the client,
  and a value that the target sent must distinguish failures. A form there
  is therefore the library's words in full up to the value (`read tcp `,
  `grpc: received message larger than max (`), never only the value's shape.
- Reading an error must never be what fails a probe: `sameFetchFailure`
  passes the error on unchanged if anything in it panics.

**Bounding error text.** A decode error is bounded at the one place where
every decoder's error leaves (`boundedFailure` in
`internal/decode/failurebound.go`, called by `decode.Decode`). Beyond 2,000
bytes, the text and its identifying text are cut and end with the length,
with the mark in the identifying text. That is the last resort, which loses
what the error says after the long part: no error of a decoder's own may
reach it because of one long value.

- The bound itself is `model.BoundedFailure`
  (`internal/model/failurebound.go`). Every other stage's error passes it
  once, where the trip reports the error (`boundedTripFailure` in
  `internal/exporter/pipeline.go`: the stages of `collect`, a file of a
  directory in `collectDirectory`, a static target's stages before its trip
  in `logCollectFailure`), and a rule's first failure passes it where the
  transform hands it to the report (`ruleFailures.finish`).
- An error is examined (`errors.Is`, `errors.As`) before it is bounded: a cut
  error is a new error.
- A new place that answers, logs or remembers an error's text takes the
  error from one of those places, or bounds it itself. The failure log cuts
  what it remembers in any case.
- Outside the decoders, a site whose error explains the cause after a part
  that the target, the scraper or a script can make long shows that part by
  its start, as the decoders do. Use `model.Shown(text, limit)` for free
  text, or one of the existing helpers (`shortURLErrors` for a URL in a
  fetch's error, `shownScriptError` and `shownStderr` for what a script and
  its interpreter said, `shownName` in `MetricSet.Validate`). It is
  identified with the mark in place of the length.
  `TestTheLargestFailureOfEveryStageIsAnsweredLoggedAndRememberedWithinTheBound`
  has a case for each stage, and a new stage gets one.
- A log line that names, in an attribute, a metric whose name the target or
  a script chose gives it as `model.ShownName(name)`, the rule of
  `shownName` without the error's quotes. It leaves the key that its failure
  is remembered under as it is, with the whole name where the name is part
  of it.
- An error that names a value of the body is made with `model.Errorf` and
  gives the value as `model.Quoted(value)`, or as `model.Bare(name)` where
  the message writes a name without quotes, never with `%q`, `%s` or `%v`.
  The argument formats as `model.QuoteValue` cuts a value, to 64 bytes and
  its length, and copies no more than those bytes, so the error holds
  nothing of the body. It is identified with the mark in place of the
  length.
- A text of several such values, such as a series named by its labels, is
  joined from each value's `String()` and `Same()` and given as
  `model.ShownAs(text, same)`.
- Where a library built the text, the part is cut where the error enters,
  in the library's one form, as `yamlPartCut` and `yamlKeyCut` do
  (`internal/decode/yamlcut.go`) and `xmlNamesCut` does for the names that
  an XML error holds (`internal/decode/xmlcut.go`). A text of no known form
  is left whole, for the bound.
- A cut text is built anew (`head + mark`), never as a slice of the long one,
  and the new error does not wrap the long one: either would keep the whole
  text alive for as long as the failure log remembers the failure.

**Counting rule failures.** The failure log counts, for each trip, the
failures of rules that it remembers (`ruleFailures` in
`internal/exporter/failurelog.go`). A scrape with none remembered therefore
asks once and builds no rule key, whose size is that of the rule's
expression.

- A count at zero beside a remembered failure would leave a recovery
  unlogged. An entry is therefore made in `putLocked` and dropped in
  `dropLocked` and nowhere else, which
  `TestTheRuleFailuresCountedAreTheEntriesThereAre` checks for every
  operation.
- The trip that a failure is counted for is the key that its scrape
  reported it with (`ruleFailedFor`), which the entry keeps, and that is the
  key the scrape asks with. It is not parsed back out of the rule's key.

**Nothing is parsed out of a key.** A key's parts come from the operator and
the scraper: a probe's target is any bytes its caller sends, and a directory
and its files can have any names. When a key was those parts joined by NUL,
one subject's key could equal, or be read as, another's:

- the key of a directory's file named `rule` ended as the marker of a rule's
  key begins, and read at its first marker, a rule of that file was counted
  for a key that no scrape asks with, so its recovery was never logged;
- what was remembered of a probe of the target `static target one` was
  forgotten with the static target `one`;
- a file named `schedule` in a directory of that name had the key of that
  target's skipped turns;
- a target with NULs in it could be crafted to have the key of a rule of
  another target's probe.

A key is therefore built by one of a few constructors, in one form
(`subjectKey` in `failurelog.go`):

1. the kind of its subject, a letter: a probe (`probeFailureKey`), a static
   target's own failure (`staticTargetKey`), what a trip found at the
   address it went to (`failureKey`, `aspectKey`), or a metric that the
   static targets endpoint left out (`staticClashKey`);
2. each part of the subject, after its length and a NUL, so that a part ends
   where its length says, whatever it holds;
3. what of the subject failed, when that is not the subject itself: one of a
   fixed few aspects (`failureAspect`), or the marker of a rule's key with
   the rule's name and expression, each after its length, and its `items`
   (`appendRuleFailureKey`).

No two subjects have one key, whatever their parts hold:
`TestNoTwoSubjectsHaveOneKey` reads every generated key back as the subject
it was built from, which only a test does.

- What the log needs to know about a key is passed beside it and kept with
  the entry (`failureState`): the trip of a rule's failure, and whose
  failure it is (its collector, and the static target when the failure is a
  static target's own). A reload goes by that when it forgets
  (`forgetCollectorsLocked`, `forgetStaticTargetsLocked`), and a trip is
  held to it (`logStands`), so the two drop exactly what belongs to the
  collector and the static target.
- A new thing to remember gets its own constructor or aspect, with a line in
  the table of `TestNoTwoSubjectsHaveOneKey`, never a string appended to a
  key where the failure is reported.
- A trip's key is built once, in one allocation, and the key of an aspect
  with its aspect (`aspectKey`).

**No key per scrape.** A scrape with a rule's failure remembered builds no
key either, and no scrape builds one at all: the log does, when it first
remembers a failure.

- A scrape reports a rule's failure by what distinguishes the rule: its
  name, its expression and its `items` (`ruleFailedFor`). The log writes the
  bytes of the rule's key over the previous one's (`ruleLocked`), under its
  lock, finds the failure by them, and builds a string of them only to
  remember a failure it did not know (`failedOf`). That happens once for a
  rule that fails on every scrape, and never for a failure that the full
  log does not remember; such a failure is logged in full on every scrape
  for as long as the log stays full, and would otherwise have had its key
  built on every scrape.
- The log returns the key that the failure is remembered under, or none,
  which is what the scrape keeps of the rules that failed on it. A rule
  whose failure was not remembered is identified by the rule's parts
  (`failedAmong`), in case another scrape of the trip had the failure
  remembered meanwhile
  (`TestARuleRememberedByAnotherScrapeMeanwhileIsNotLoggedAsRecovered`).
- A debug probe, which the log is told nothing about, asks for the key that
  an earlier scrape's failure is remembered under (`rememberedRule`), and
  builds none.
- A scrape asks about each of its rules only when a failure is remembered of
  a rule other than those that failed on it (`remembersRules`). A scrape of
  a target that lacks a value, on which the same rule fails every time,
  never does.
- The bytes of a key are built in one place (`appendRuleFailureKey`), so a
  failure is looked up by what it is remembered under.

**Measuring it.** What the log costs a scrape is measured with
`go test -run '^$' -bench 'LogRuleFailures' ./internal/exporter/`, where
`/full_log` is the scrape whose rules fail while the log is full of other
targets' failures.
`TestAScrapeWithARuleRememberedAllocatesNothingOfItsExpressionsSize` holds a
scrape with a failure remembered, and
`TestAScrapeWhoseRulesAFullLogDoesNotRememberAllocatesNothingOfItsExpressionsSize`
one whose failures the full log does not remember, and a debug probe's, to
allocating the same for expressions of 200 bytes and of 20 KB.

### Adding a request type

```sh
make new-request-type NAME=memcache                          # a type of every build
make new-request-type NAME=memcache OPT_IN=1                 # an opt-in type
make new-request-type NAME=mqtt OPT_IN=1 GO_NAME=MQTT        # its Go name given
make new-request-type NAME=uuid GO_NAME=UUID ARTICLE=a        # its article given
```

runs `tools/new-request-type.sh`, written in POSIX `sh`, `sed` and `awk` as
macOS has them. Before it writes anything, it refuses a name that is not
lowercase letters and digits starting with a letter, that is already a
type in the tree, that is a Go keyword, or that is the name of a package
within `internal/fetch` already, as `fastcgi` is: the type's package takes
the name.

- **`GO_NAME`** is how the type's Go identifiers spell the name:
  `RequestType<GoName>`, `<GoName>Config` and its tests' names. It is the
  name with the letters of an initialism in capitals, as Go writes them,
  such as `SSHExec` for `sshexec`. When left out, it is the name with its
  first letter in capitals, `Memcache`. A Go name that is not the name's
  letters, in their order, or that does not start with a capital, is
  refused.
- **The article.** The generated comments, docs and test names use the
  article that the name is read with ("an `ntp` collector",
  `TestAnNTPCollector…`, "a `dns` collector"). The script works it out from
  the name and its Go name. An initialism, a Go name with two or more
  capitals at its start (`NTP`, `S3File`), or a name without a vowel
  (`smtp`) is read letter by letter, so "an" goes before a letter whose name
  starts with a vowel sound: a, e, f, h, i, l, m, n, o, r, s and x. A word
  (`imap`, `redis`) is read as one word, so "an" goes before a, e, i, o and
  u. `ARTICLE=a` or `ARTICLE=an` sets it where that reading is wrong, as for
  `uuid` written without its Go name.
  `sh tools/new-request-type.sh --article <name> [<GoName>]` prints the
  choice without writing anything.

For a new name it writes:

- the type's package, `internal/fetch/<name>/<name>.go`, with no build tag,
  and `internal/requesttypes/<name>.go`, which imports it under the type's
  build constraint (only the tag of an opt-in type). The package holds the
  registration: a
  `<name>Requester` whose `Validate` and `CheckTarget` accept anything and
  whose `Fetch` answers `the <name> request type is not implemented yet`; an
  empty `<Name>Config` given as `Config`, with its `KeyRules`; empty
  `Fields`; the `timeout` and `param_<name>` that every type takes as
  `Overrides`, and `timeout` as `TargetFields`; an `UnusedParams` that names
  only the label values; and every other hook and setting at its zero value,
  each with a comment saying what it is.
- The tests:
  - `internal/fetch/<name>/<name>_test.go`, whose test checks that a
    collector of the type validates and that its scrape fails as not
    implemented (an opt-in type's `optInRequestKeys` are checked by
    `TestTheOptInTypesKeysAreListed`, of every opt-in type of a build);
  - `internal/fetch/<name>/main_test.go`, which runs the package's tests with
    `internal/fetch`'s bounds on a TLS handshake and a grpc connection
    (`fetchtest.Main`), as every type package's are;
  - under the type's constraint, `internal/exporter/requesttype_<name>_test.go`,
    a probe of a collector with a python transform that fails in the same way;
  - the type's table of schema rows, empty, with its check
    (`test/repository/schemakeys_<name>_test.go`, and for an opt-in type its
    rows in `schemakeys_<name>rows_test.go`, which the default build
    compiles), added to the tables that
    `TestEveryConstrainedKeyOfTheSchemasIsInATable` reads.

  They use the helpers that every type's tests share, which a lint of the
  type built alone would otherwise report as unused.
- `docs/<NAME>.md`, with the sections of the other types' pages: Building
  with `<name>` for an opt-in type, A collector with its keys' table, The
  target, Static targets, Limits, Errors and self-metrics, Limitations and
  Troubleshooting, and last its Specification, the type's section of spec
  § 5.1, opened like the other types', with a `TODO(<name>)` for its rules.
  `TestEveryRequestTypePagesExamplesLoad` loads the collectors and static
  targets the page shows, in every build that has the type.

It also adds the type to every list that names each type:

- its `RequestType<Name>` constant, `KnownRequestTypes` and, for an opt-in
  type, `optInRequestTypes` in `internal/fetch/requesttype.go`;
- the guard of `requesttype_none.go`;
- ci.yml's `request-types` matrix;
- for an opt-in type, the constraints that name every opt-in type
  (`optinkeys_test.go`, `optinkeys_check_test.go`,
  `schema_fullbuild_test.go`);
- the lists that the documentation marks `<!-- request-types -->` (a row in
  a table of the types, and a sentence in the others), and the build
  information's list of a default build;
- the README's index, the related pages of `docs/CONFIGURATION.md`, spec
  § 35's list of pages and § 5.1's list of the types' specifications;
- for a type of the default build, every copy in the documentation of the
  sorted list of a default build's types that the exporter writes in its
  messages (`it was built with: dns, graphite, …` in the opt-in types'
  pages, `write one of dns, graphite, …`);
- the tables of the repository and fetch tests that hold a value for each
  type: the words that the READMEs name it with (`readmeSourceNames`,
  `chartSourceNames`), its refusal of an unused probe parameter
  (`unusedRefusals`), and the pages whose Static targets section a test holds
  to the keys that a target may set, including its own page, whose section
  names `timeout`.

**Order.** Where it adds the type follows how each list is ordered.

- A list that the exporter or a script writes is sorted, and so are
  ci.yml's matrix and the lists of the types'
  specifications.
- The documentation's lists of the types name those of the default build
  first and the opt-in ones after them, each group in the order the types
  were added. A table of the types (`docs/STATIC-TARGETS.md`), the related
  pages of `docs/CONFIGURATION.md` and spec § 35's list get a type of the
  default build after the last of that group, before the opt-in ones, and an
  opt-in type last.
- The README's index groups the pages by what they read, so the type's line
  goes after the last type's, its title and words a `TODO(<name>)` that says
  to move it beside the types it is like.
- The sentences in a marked list get the type last, with a `TODO(<name>)` to
  write it in its place.
- `KnownRequestTypes` is in the order the types were added, with the new one
  last.

Then it runs `make schemas`, because the committed schemas list the types of
a default build. The lists that the tests read from the tree, the types of
`internal/requesttypes/*.go`, need no edit: `tools/request-type-tags.sh`
finds a type by its file and its constraint, for the Makefile's loops over
the types (`--list`) and the Makefile's and ci.yml's builds of every opt-in
type (`all`), and so do the tests of the opt-in builds and of the modules
that each type links.

**Checks.** The tree then builds, vets, lints and passes its tests, in the
default build, with every opt-in type and with the new type alone, except
the tests of the README's and the chart's words for the type, which fail
until those are written (step 4 below).

- `TestANewRequestTypeIsWiredByTheScaffold` (`test/repository`) runs the
  script on a copy of the tree, for an opt-in type and a type of every
  build. It checks that the copy builds and vets in those builds, the
  generated tests, and the tests that compare the lists of the types. It
  also checks the article and the type's places in the lists, scaffolding a
  type of the default build read with "an" and an opt-in one read with "a".
- It needs a few minutes with a cold build cache, so it runs only in the
  default build, and not under `-short` or the race detector. CI runs it in
  its own job, `scaffold`, only when a file the scaffold reads or writes,
  or its code is built against, changed (the `scaffold` filter of
  `.github/ci-filters.yml`), and `make test-scaffold` runs it alone.
- Every place left to a person says `TODO(<name>)`, and the type's file
  fails its scrapes with `the <name> request type is not implemented yet`.
  `TestNoScaffoldPlaceholderIsLeftInTheTree` (`test/repository`) fails while
  either is left for a type of the tree, so a half-written type cannot be
  committed.

The script ends by printing what is left to do:

1. the logic, in the type's file: its keys and their `KeyRules`, `Fields`,
   `Overrides`, `TargetFields`, the `Requester`'s methods and the hooks the
   type has, then `make schemas` again, and `make dashboards` once it
   counts in families of its own, which then have a dashboard
   ([Dashboards](DEVELOPMENT-TOOLS.md#dashboards)). What the caches and
   the kept connections need of a type's `Fetch`:
   - a read that ends early for the scrape's deadline, and still answers
     with what came, calls `fetch.CutShort`, so that the answer is not cached
     for a probe with more time;
   - a refused login is an error marked `fetch.ErrCredentialRefused`, or
     through `fetch.CredentialStatus` for an HTTP status, so that
     `cache.stale_if_error` does not hide it;
   - a type whose connections are worth keeping takes `keep_connection`,
     `idle_timeout` and `connections` through `internal/fetch/keptconns.go`,
     and its tests call `fetchtest.CheckKept`, `CheckKeptLogin` and
     `CheckKeptFields`, or `CheckReopens` for one that keeps them its own way;
   - a type whose target keeps something for the collector's scrapes, such as
     a session, gives a debug run (`fetch.OwnConnection`) one of its own and
     says so with the `OwnSession` hook;
2. its tests, in place of the not-implemented ones, and a schema row of
   each key the schema holds to allowed values, a pattern or a length;
3. its page and the TODOs of the marked lists, the indexes and spec § 35;
4. the README's table of sources (in its build's column) and the chart
   README's opening, in the words it gave `readmeSourceNames` and
   `chartSourceNames`;
5. the prose that lists every type, below, which the script cannot write,
   since each sentence says what the types it names have in common;
6. its specification, the Specification section of `docs/<NAME>.md`: the
   type's rules, as MUST rules, as the other types' specifications hold
   theirs;
7. examples, and a section of the chart README if the type is deployed
   with anything of its own.

`make ci` does not run `make new-request-type`, which changes the tree.

#### Prose that names the types

These sentences and comments name the request types in prose, each saying
what the types it lists have in common, so a new type is added by hand to
those that are true of it. Most have no test that fails when the type is
left out (the README's and the chart's words do: `readmeSourceNames`,
`chartSourceNames`).

- `README.md`: the table of sources under "What it can read", in its
  build's column and the row of what it reads, in the words of
  `readmeSourceNames`.
- `charts/prometheus-universal-exporter/README.md`: the opening paragraph,
  in the words of `chartSourceNames`, and the features list's line of the
  collectors other than `http`'s (a type of the default build before "and",
  an opt-in one after it). `Chart.yaml`'s `description` names the kinds of
  source, the groups of the README's table, and not each type, so a new type
  leaves it as it is.
- `docs/CONFIGURATION.md`: the list after the `request.type` table of what
  each type does ("`dns` resolves a name; see [DNS](DNS.md).", …); under
  Choosing request types at build time, the libraries that each type links,
  or that it needs nothing outside the standard library.
- `docs/REQUESTS-CONNECTIONS.md`: the types that `allowed_targets` and
  `denied_targets` bound, and those that refuse the cloud metadata service.
- `docs/SELF-METRICS.md`: the types that
  `http_exporter_targets_refused_total` counts, when the type takes the
  target lists.
- `docs/STATIC-TARGETS.md`: the types whose target's port is checked at load
  ("this applies to a `grpc`, `sshfile`, … target too"), and the row of the
  credentials table that the type belongs in.
- `docs/DEVELOPMENT.md`: the code layout's row for `internal/fetch`, and the
  types with a table of schema rows under the schema tests.
- `internal/fetch/requesttype.go`: the comment on the request types, about
  what each does.
- `docs/SPECIFICATION-EXPORTER.md`: § 1's bullet "Reach its sources itself",
  § 5.1's sentence of the types that are implemented and its rule of the
  types that import nothing outside the standard library, and § 26.1's
  opening, in `docs/SPECIFICATION-EXPORTER-OPERATIONS.md`, of the types
  that take the target lists.
- `test/repository/requesttypedeps_test.go` and `sqldriverdeps_test.go`: the
  builds whose linked modules are checked, for a type that needs nothing
  outside the standard library.
- For an opt-in type: the Makefile's comment on `OPT_IN_REQUEST_TYPES`,
  which names the opt-in types and their pages; the paragraph of
  `docs/CONFIGURATION.md` on the opt-in types under Choosing request types
  at build time, with how many there are and what they add to a binary
  together; and § 5.1's sentence of the opt-in types in
  `docs/SPECIFICATION-EXPORTER.md`.
- For a type that reaches a server on a connection of its own, over TCP or
  UDP, the comment opening `internal/fetch/nettypes.go`, and over TLS
  `nettls.go`'s.

### Adding a secret store

A [secret store](AUTHENTICATION.md#secret-stores) has a type, a value of
`secret_stores[].type`. Each type is one file,
`internal/fetch/secretstore_<name>.go`, that registers a
`fetch.SecretStoreType` from its `init`. Everything else is the same for
every type and lives in `secretstore.go`: the references, the cache, the use
of a secret past `cache_ttl`, the counts and self-metrics, the checks of a
configuration, and the schema. To add a type:

1. **The store.** Write a `SecretBackend`. `Read(ctx, ref)` asks the store
   for the secret at `ref.Path`, at `ref.Version` when it is set, within
   `ctx`, and returns a `SecretDocument`: `Text` for a secret that is one
   value, `Fields` for one that has several. It returns the whole secret,
   whatever field the reference names, and is called by several scrapes at
   once. `secretClient` builds its HTTP client, `secretHTTP` a request held
   to the answer's bound, and `secretStoreSaid` the masked text of a
   refusal.
2. **The registration.** `Name`; `Keys`, the keys of an entry that the type
   takes in addition to the five that every type takes; `Check`, its rules
   at load; `New`, its constructor; `FieldRequired` when its secrets always
   have fields; and `KeyRules`, each key's description for the schema,
   starting with the type's name.
3. **The keys.** A key that no type takes yet is a new field of
   `model.SecretStore`. A key that another type has is shared, and each type
   describes it.
4. **A type that some builds lack** registers in every build, as `aws` does,
   with a `Check` that says how to build with it, so that its name and keys
   are in every build's schema.
5. **Tests** against a stand-in of the store, as `secretstore_test.go` has
   for the others; `make schemas`; and a row in
   `test/repository/schemakeys_http_test.go` for a key that the schema holds
   to values or a pattern.
6. **Documentation.** Its section of
   [AUTHENTICATION.md](AUTHENTICATION.md#secret-stores), with an example
   that loads, its rule in § 42.6c of the specification, and a
   [changelog file](#changelog).

A test fails for a type without a constructor, with a key that
`model.SecretStore` has no field for, or with a key that it does not
describe, and for a page that leaves out a type.
