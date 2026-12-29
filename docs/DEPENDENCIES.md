# Dependency updates

Updates are proposed, never applied: each one arrives as a pull request.

The repository keeps no `vendor/` directory: builds fetch the modules that
`go.sum` pins from the module proxy. A vendor directory made locally with
`go mod vendor`, to build without network access, is ignored by git
(`.gitignore`) and left out of the image's build context (`.dockerignore`),
where `go build` would otherwise use it instead of the pinned modules.

Dependabot handles the Go modules and the GitHub Actions, configured in
`.github/dependabot.yml`:

- **Go modules.** Minor and patch updates are grouped into one pull request.
  Major bumps are excluded, because a Go major version lives at a different
  import path and needs real work.
- **GitHub Actions.** Minor and patch updates are grouped into one pull
  request too. Major bumps are proposed in a separate group, so each major
  bump is a pull request reviewed on its own. The workflows pin every action
  to a full commit SHA with its release as a comment
  (`actions/checkout@<sha> # v7.0.1`), and Dependabot updates the SHA and the
  comment together. A new major runs only once its pull request is merged.
- **Python modules used only by the tests**, pinned in
  `test/python/requirements.txt`: ungrouped and, as for the Go modules, with
  major bumps excluded. This is `prometheus-client`, whose strict OpenMetrics
  parser the suite runs the exporter's answers through; a new major of it
  can read the formats differently. CI runs the suite, with the module
  required, on a change to that file (see
  [Repeatable tests](DEVELOPMENT-TESTS.md#repeatable-tests)).

The Dockerfile is updated by `.github/workflows/update-docker-deps.yml`
instead. Dependabot cannot read it: `GO_VERSION`, `PYTHON_VERSION` and the
pip pins are build arguments interpolated into the `FROM` lines and the
`pip install`, which the Docker ecosystem updater does not resolve.

The resolver lives in `tools/depupdate`, so its rules are covered by
`go test ./...` like everything else. It:

- never crosses a major version;
- keeps each pin's granularity: `1.27` stays two-component, because a
  two-component image tag already picks up patch rebuilds, and pinning it to
  `1.27.4` would freeze it;
- skips pre-releases and yanked PyPI files;
- draws image candidates from the exact tag that the build pulls, so a
  proposed version is known to exist as `golang:<version>-alpine` and not
  merely to have been released.

A test keeps the resolver's pin table and the Dockerfile in agreement, so a
renamed build argument cannot leave a dependency unwatched.

Go and the three Python libraries move by minor and patch versions. Python
itself does not move to another feature release (the `3.12` of
`PYTHON_VERSION`): your collector scripts run on that interpreter, a feature
release removes standard-library modules and changes behaviour, and the
suite cannot test scripts that it does not have. `PYTHON_VERSION` therefore
stays as it is. A two-component `3.12` already picks up patch rebuilds, and a
three-component `3.12.4` moves only to the newest `3.12.x`. When a newer
feature release is published as `python:<version>-slim`, the pull request
that the updater opens for other pins says so:

```text
Python 3.14 is available; PYTHON_VERSION stays at 3.12 until it is bumped by hand, because collector scripts run on it.
```

A newer Python alone opens no pull request; the line is in the workflow
run's log in either case. To move, change `ARG PYTHON_VERSION` in the
Dockerfile yourself. CI reads the version from there and runs the Python
tests on it, and a test fails until the pages that write out the base image,
such as the chart README's `python:3.12-slim`, say the same.

When anything moves, the workflow:

1. installs the pinned golangci-lint and gopls
   (`make lint-install gopls-install`) and the Python and libraries that the
   updated Dockerfile pins;
2. runs the whole suite (`make ci`) and builds the image against the new
   versions;
3. opens the pull request only if that passes.

A test fails if the workflow stops installing any of them. Run it by hand
with the workflow dispatch button, or locally:

```sh
go run ./tools/depupdate --dry-run
```

### The pull request

The workflow opens the pull request with the repository's `GITHUB_TOKEN`,
which has two consequences.

The repository has to allow it: **Settings → Actions → General → Workflow
permissions → "Allow GitHub Actions to create and approve pull requests"**.
Without that setting the run fails at its last step with `GitHub Actions is
not permitted to create or approve pull requests`, after it has already
pushed the `deps/dockerfile` branch. Turn the setting on and run the
workflow again, or open the pull request from that branch by hand.

A pull request opened with that token also does not start `ci.yml`: GitHub
does not run workflows for events that its own token causes. The update
workflow has already run `make ci` and the image build on the new versions
before it opened the pull request, so the proposal is tested even though it
shows no checks. To run CI on the pull request itself, close it and reopen
it.

Both schedules run mid-morning on a Tuesday in Sofia. Dependabot uses an
explicit `Europe/Sofia` timezone. The workflow's cron is UTC, which has no
daylight saving, so `0 8 * * 2` is 10:00 in winter and 11:00 in summer.

The default test suite is intentionally local-only and needs no third-party
endpoint. The opt-in external checks in [DEVELOPMENT.md](DEVELOPMENT.md) are
the exception, and they run only when you ask for them. The exporter exposes
`/health`, `/ready`, `/self-metrics`, and `/probe`.

## Dockerfile build arguments

The Dockerfile exposes `GO_VERSION`, `PYTHON_VERSION`, `LXML_VERSION`,
`PYYAML_VERSION`, and `PYTHON_DATEUTIL_VERSION` build arguments, all with pinned
defaults. Override them with `docker build --build-arg NAME=value`.

`REQUEST_TYPES` is a build argument too, but not a pinned version. It is
empty by default, which builds every request type, or a comma-separated list
such as `http` to build only those. See
[Choosing request types at build time](CONFIGURATION.md#choosing-request-types-at-build-time).
`OPT_IN_REQUEST_TYPES` adds opt-in types, which the published image leaves
out: `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `radius`, `whois`, `sip`, `amqp`, `nats`, `kafka`, `ipmi`, `mongodb`, `jmx`, `gcpmonitoring`, `modbusrtu`, `bacnet`, `opcua`, `solarmanv5`, `chrony` and `gnmi`, none of which adds a module to the build's: `gnmi` uses the `grpc` type's, and `modbusrtu` `golang.org/x/sys`, already in every build. `kafka`'s `AWS_MSK_IAM` login signs with the AWS SDK that `s3file` links, in the builds that have both.
`SQL_DRIVERS` adds the `sql` type's opt-in drivers.

## What the image contains

The runtime image holds Python and its libraries from
`python:<PYTHON_VERSION>-slim`, the Debian packages these and the exporter
need (the C library, OpenSSL, the CA certificates, the time zones and a few
compression libraries), the exporter binary, the binary of the [target allocator](ALLOCATOR.md),
`/bin/pue-allocator`, and three Python libraries: lxml, PyYAML and
python-dateutil. BeautifulSoup is not bundled; `lxml.html` parses HTML (see
[PYTHON.md](PYTHON.md)).

It has no shell, no package manager and no other command. To look around in a
pod, attach a container that has them:

```sh
kubectl debug -it <pod> --image=busybox --target=<container>
```

Python lacks the modules `sqlite3`, `readline`, `curses`, `dbm` and `tkinter`,
whose libraries are left out. An image that needs more is built `FROM` one of
its own, with `/bin/prometheus-universal-exporter` copied into it.

The build limits the image's known vulnerabilities to the ones that nobody
has fixed yet:

- `apt-get upgrade` applies every Debian security update published by build
  time, so a rebuild picks up a fix without waiting for a new `python`
  image.
- Only the Debian packages in use are copied into the image, with their
  entries of dpkg's database, so that scanners still see them.
- pip is uninstalled after the libraries are installed, together with the
  wheels that `ensurepip` keeps. The exporter never installs a package at
  runtime, so pip is only attack surface, and its advisories would otherwise
  be reported against the image.
- `LXML_VERSION` stays at 6.1.0 or later, the first release that fixes
  CVE-2026-41066. The scheduled updater never crosses a major version, so a
  security fix in a new major, like this one, is a manual bump.

A test (`TestDockerfileImageContents`) keeps all three in place.

The image runs as user and group 65532, named by number
(`USER 65532:65532`) and not by name: Kubernetes can check `runAsNonRoot`
only against a numeric user, and refuses to start a pod whose image names
one. The chart's `podSecurityContext` sets the same user, group and
`fsGroup`, so mounted Secrets and ConfigMaps are readable.
`TestTheImageUserIsNumeric` keeps the two in step.

Scanners also report Debian packages in the base image (util-linux, glibc,
systemd, ncurses and others) for which Debian has not published a fix. The
image cannot fix those. They go away when the image is rebuilt after Debian
ships the fix, which `apt-get upgrade` then applies.

## Go modules

The exporter's direct dependencies are:

- **`gojq`** (jq and yq expressions), built from the copy in
  `third_party/gojq` that `go.mod` replaces the module with. It is the
  upstream release with three changes: a value past
  [`limits.max_expression_memory`](RUNNING.md#memory) stops its
  program when it is made, a comparison of two long lists stops when the
  probe's time is spent, and a `reduce` that builds an object or a list adds
  to it in place.
  - `third_party/gojq/PATCH.md` describes the changes and how to move to a
    newer release, which Dependabot does not propose and
    `tools/gojq-copy.sh` performs.
  - A test holds the copy to the release's checksums with the patch taken
    out, and a weekly workflow opens an issue when gojq has a newer release.
  - `govulncheck` and an image scanner match a module by its version, which
    a copy in the repository does not have, so watch for gojq advisories
    when a release of it comes out.
- **`antchfx/xmlquery`, `antchfx/htmlquery` and `antchfx/xpath`** (XPath).
- **`goquery`** (CSS selectors) and **`andybalholm/cascadia`**, the selector
  compiler that goquery uses underneath. The exporter calls cascadia itself
  to compile each CSS selector once and keep it
  (`internal/expr/exprcache.go`), and counts the siblings for `:nth-child`
  and its kin itself, once per parent (`internal/expr/cssnth.go`).
- **`gopkg.in/yaml.v3`**.
- **`github.com/BurntSushi/toml`**, which the `toml` decoder reads a document
  with (`internal/decode/toml.go`, see
  [NDJSON, logfmt, TOML and INI](DECODERS.md#ndjson-logfmt-toml-and-ini)),
  and which `go.mod` already required as another module's dependency.
- **`golang.org/x/text`** for its character encodings
  (`encoding/htmlindex`, `encoding/unicode`), which convert a response in an
  encoding other than UTF-8 to UTF-8 (`internal/decode/textencoding.go`, see
  [Character encodings](DECODERS.md#character-encodings)), and, for the
  opt-in `mongodb` type, its `unicode/norm` and `unicode/bidi`, which
  SASLprep prepares a SCRAM-SHA-256 password with
  (`internal/fetch/mongodb/saslprep.go`).
- **`golang.org/x/net`** for its `http/httpproxy` package, which reads the
  proxy environment variables per transport instead of once per process.
  `golang.org/x/net` was already in the build for goquery's HTML parser.
- **`golang.org/x/sys`** for its `unix` package, which sets up a serial
  port's line for the opt-in `modbusrtu` type (termios, and Linux's RS-485
  mode; `internal/fetch/modbusrtu/serial_*.go`). `golang.org/x/sys` was
  already linked into every build, as another module's dependency.

The Prometheus text format is parsed by the exporter itself
(`internal/decode/promparse.go`), not by `prometheus/common`: that module
brought `prometheus/client_model`, the protobuf runtime and `goautoneg` with
it for one function. A test fails if `go.mod` requires `prometheus/common`,
`client_model` or `goautoneg` again. The `ndjson`, `sse`, `logfmt`, `ini` and
`influx` decoders need no module. NDJSON is read by the exporter's own JSON
decoder, line by line, and logfmt, INI and InfluxDB line protocol by small
parsers of its own (`internal/decode/logfmt.go`, `ini.go`, `influx.go`);
the dialects of INI agree on too little for a module to settle.

The [`grpc`](GRPC.md) request type has three direct dependencies of its own:

- `google.golang.org/grpc`, which also carries the reflection client and the
  health service's types;
- `google.golang.org/protobuf`, for building messages from descriptors
  (`dynamicpb`, `protodesc`) and the JSON mapping (`protojson`);
- `github.com/bufbuild/protocompile`, the pure-Go `.proto` compiler behind
  `descriptors: proto`.

Only the type's package (`internal/fetch/grpc`) imports them, and only a
build with the type links it, so a build without the type does not link
them. The opt-in [`gnmi`](GNMI.md) type uses the first two as well, to call
gNMI's Get, and encodes and decodes gNMI's messages itself, with no
`.proto` file, so a build of `gnmi` without `grpc` links grpc-go and
protobuf but not protocompile. A test
(`TestOnlyTheTypesThatNeedThemLinkTheirModules`) keeps it so. Measured with
`-trimpath -ldflags="-s -w"` as the image builds, they add about 6 MB:
23.7 MB for `REQUEST_TYPES=http,localfile,graphite,grpc,sshfile,dns,tlscert,ntp,kubernetes`
against 17.9 MB for `REQUEST_TYPES=http,localfile,graphite,sshfile`.
Dependabot's Go group and `govulncheck` cover them with no change.

**Types without a module of their own.** For each of these, the same test
finds none of the other types' modules in a build of it:

- [`dns`](DNS.md) asks its questions with its own DNS client over `net`.
- [`tlscert`](TLSCERT.md) makes its handshake with `crypto/tls` and
  verifies with `crypto/x509`.
- [`kubernetes`](KUBERNETES.md) lists objects over the API server's REST API
  with `net/http` and `encoding/json`, through `internal/kubeapi`, which the
  target allocator's Kubernetes discovery shares. It uses no Kubernetes
  client library (`k8s.io/client-go`), whose dependencies would add some
  tens of megabytes to the binary for what a few `GET`s with a continue
  token do.
- [`redis`](REDIS.md) speaks RESP2, the protocol of Redis and Valkey, over
  `net` and `crypto/tls` with its own client of some two hundred lines
  (`internal/fetch/redis/redisresp.go`). It uses no Redis client library
  (`github.com/redis/go-redis`, `github.com/gomodule/redigo`): a scrape of a
  few read-only commands has no use for their pools, cluster routing and
  pub/sub, and their readers allocate whatever a reply's length declares.
  The stand-in server of its tests (`internal/redistest`) also uses only the
  standard library.
- [`tcp`](TCP.md) writes a line and reads the answer with `net` and
  `crypto/tls`. The protocol is whatever the service's text is, which the
  decoders and transforms read as they read a body. A test finds that a
  build of it alone links no package, other than the standard library's,
  that a build of no request type does not link. The stand-in server of its
  tests (the `TCPStub` of `internal/testutil`) also uses only the standard
  library.
- [`ldap`](LDAP.md) speaks LDAPv3 over `net` and `crypto/tls` with its own
  client: the BER of the few operations that a scrape sends and reads
  (`internal/fetch/ldap/ldapber.go`, on the encoding it shares with `snmp` in
  `internal/fetch/ber`) and a parser of RFC 4515 filters
  (`internal/fetch/ldap/ldapfilter.go`). It uses no LDAP client library
  (`github.com/go-ldap/ldap`), which would bring `go-asn1-ber` and an NTLM
  and GSSAPI stack that a simple bind has no use for, and whose BER reader
  allocates whatever a message's length declares. The stand-in server of its
  tests (`internal/ldaptest`) also uses only the standard library.

**Login.** The [login](AUTHENTICATION.md#logging-in-to-a-target) of the
`http` and `graphite` types has one dependency: `golang.org/x/oauth2`, whose
`clientcredentials` package requests a token from a token endpoint with the
OAuth 2.0 client credentials grant and, with its `grant_type` set to
`refresh_token`, with the refresh token grant (`internal/fetch/login.go`).
`go.mod` already required it as a dependency of the `snowflake` driver. Only
the login's file imports it, built with either type, so a build of neither,
such as `REQUEST_TYPES=grpc`, does not link it. A `json` login needs no
module: it is a request that the exporter makes itself, read with `gojq`.

**OCSP.** The [`tlscert`](TLSCERT.md) request type reads an OCSP response
that a server staples with `golang.org/x/crypto/ocsp`, which parses the
response and checks its signature against the certificate's issuer. It is a
package of a module that the default build already links, for SSH and the
`sqlserver` driver, so it adds no module.

**SSH.** The [`sshfile`](SSHFILE.md) request type has two direct
dependencies of its own: `golang.org/x/crypto`, for its SSH client (`ssh`)
and the check of a host's key against a known_hosts file (`ssh/knownhosts`),
and `github.com/pkg/sftp`, the SFTP client that it reads files with.

- As for `grpc`, only the type's packages import them: `ssh` in
  `internal/fetch/sshclient`, which only `sshfile` and `sshexec` import, and
  `sftp` in `internal/fetch/sshfile`, besides the in-process SSH server of
  their tests (`internal/sshtest`), which only tests import. A build without
  the types therefore links neither the SSH packages nor the SFTP client, and a test (`TestOnlyTheTypesThatNeedThemLinkTheirModules`) keeps
  it so.
- The rest of `golang.org/x/crypto` is not used by `sshfile` alone: the
  `sql` type's `sqlserver` driver links its MD4, for NTLM.
- They add about 1 MB to the binary.

**SQL drivers.** The [`sql`](SQL.md) request type has a direct dependency
for each of its database drivers, each imported by one file
(`internal/fetch/sql/sqldriver_<name>.go`) and by nothing else:

- built in with the type: `github.com/go-sql-driver/mysql`, for MySQL and
  MariaDB; `github.com/jackc/pgx/v5`, for PostgreSQL, through its
  `database/sql` adapter (`stdlib`); and `github.com/microsoft/go-mssqldb`,
  for SQL Server;
- built in only with their `sql_driver_<name>` tag (`SQL_DRIVERS`):
  `github.com/sijms/go-ora/v2`, for Oracle, pure Go;
  `github.com/ClickHouse/clickhouse-go/v2`, for ClickHouse, which brings
  `ch-go`, compression libraries and OpenTelemetry's trace API;
  `github.com/snowflakedb/gosnowflake`, for Snowflake, which brings the AWS
  and Azure storage SDKs and Apache Arrow, by far the largest; and
  `github.com/vertica/vertica-sql-go`, for Vertica.

A build without the type links no driver. The default build links the three
built-in drivers and none of the four others. A build with an opt-in driver
links its modules and no other's. A test
(`TestOnlyTheBuildsWithASQLDriverLinkIt`) keeps it so.

Measured as the image builds, the three built-in drivers add about 6 MB:
29.8 MB for a build of `http`, `localfile`, `graphite`, `grpc`, `sshfile`,
`sql`, `dns`, `tlscert`, `ntp` and `kubernetes`, against 23.7 MB for the
same without `sql`. The four opt-in drivers add about 46 MB more: that build
with all seven drivers is 76.0 MB, most of it Snowflake's. CI vets, builds
and tests a build with all four opt-in drivers, which no other build
compiles (see [Development](DEVELOPMENT-TESTS.md#the-sql-request-type)). The
stand-in database of the tests (`internal/sqltest`) uses only
`database/sql/driver`.

**AWS.** The [`s3file`](S3FILE.md) request type has four direct
dependencies of its own, all from the AWS SDK for Go v2:

- `github.com/aws/aws-sdk-go-v2`, the SDK's core, for its configuration and
  credential types (`aws`);
- `github.com/aws/aws-sdk-go-v2/config`, which finds the region and the
  credentials by the SDK's default chain (the environment, a web identity
  token, the shared files, the container's or the instance's role), and
  brings the credential providers and the STS, SSO and instance metadata
  clients that they use;
- `github.com/aws/aws-sdk-go-v2/service/s3`, the S3 client that signs and
  sends the HeadObject, GetObject, HeadBucket and ListObjectsV2 requests;
- `github.com/aws/smithy-go`, the SDK's runtime, whose `APIError` identifies
  a missing bucket by its error code.

They were already in `go.mod`, at the same versions, as indirect
dependencies of the `snowflake` driver.

- Only the type's two files, built under its tag alone
  (`internal/fetch/s3file/s3file.go` and `s3source.go`), import them.
  The default build and the published image therefore link none of the AWS
  SDK. A test (`TestOnlyTheTypesThatNeedThemLinkTheirModules`) keeps it so,
  finding the S3 client in a build with the type and no AWS module in one
  without it.
- The `snowflake` driver links the AWS SDK too, including its S3 client,
  which is that driver's build to carry
  (`TestOnlyTheBuildsWithASQLDriverLinkIt`).
- Measured as the image builds, they add about 6.7 MB: 37.0 MB for a build
  of those ten types and `s3file`, against 30.3 MB without it.
- CI vets, builds, lints and tests the default build, which includes
  `s3file`, and each build of one type, `s3file` among them.
- The stand-in store of the tests is an `httptest` server, in the tests
  themselves, that answers the calls a read makes, with no SDK code.
