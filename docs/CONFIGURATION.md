# Configuration

The exporter reads one YAML document, named by `--config.file`, and any
[collector files](CONFIGURATION-FILES.md#collector-files) it lists. The document declares the
collectors: how to call a target, how to read the answer, and which metrics to
publish. Target URLs are deliberately not part of it; Prometheus supplies one
per scrape.

The top-level keys are:

- `collectors` and `collector_files`: the collectors.
- [`defaults`](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file): keys the collectors
  of the file take when they do not set them.
- [`rate_limits`](REQUESTS-PAGINATION.md#rate-limits-per-host): rate limits per host,
  shared by the requests of every collector. It is a top-level key, not part
  of a collector's `limits` (which bound one collector's scrape), because its
  entries belong to no collector and bound the requests of all of them
  together.
- [`secret_stores`](AUTHENTICATION.md#secret-stores): the stores a credential
  can be read from in place of a file.
- [`denied_targets`](REQUESTS-CONNECTIONS.md#restricting-targets): hosts,
  addresses and networks that no collector may reach, added to every
  collector's own `denied_targets`.
- `web`: the exporter's own settings.
- `otlp`: export over [OTLP](OTLP.md) of probe results, the exporter's own
  metrics and, with `otlp.logs`, its own log.

Two blocks under `otlp` add to the export:

- [`otlp.traces`](OTLP.md#traces-of-slow-requests) exports a trace of each
  slow probe and static target scrape. It can also export each failed one
  (`errors`), each one whose caller is sampled (`parent_based`), and a
  `sample_ratio` share of the rest, at most `max_per_second` per second
  ([Which traces are exported](OTLP.md#which-traces-are-exported)). Traces are
  linked to the log records and the self-metrics' exemplars of the same
  probe and, with `propagate`, sent to the targets as their `traceparent`
  ([Linking metrics, logs and traces](OTLP.md#linking-metrics-logs-and-traces)).
- [`otlp.exporter_instance`](OTLP.md#the-exporter-instance) names the replica
  that sends the data on every resource.

`configs/config.example.yaml` is a complete working document to start from.
This page and the ones it lists under [Contents](#contents) are the
reference for what the document may contain.

## Contents

The configuration is described over several pages. This one has the
document, the collectors' keys, the request types, what is checked when the
configuration loads, and the files and variables it is made of; the others
are:

- [Decoding responses](DECODERS.md): the decoders beyond JSON, YAML, XML,
  CSV and HTML, character encodings, and what to expect of CSV and XML.
- [Writing metrics](METRICS.md): labels, names, metrics per item, values
  mapped, scaled or read as dates, histograms, derived series and
  conditional rules.
- [Failed probes](FAILURES.md): what a failed probe's caller is told, failed
  probes reported as series, and backing off from failing targets.
- [Running the exporter](RUNNING.md): the OpenMetrics answer, caching,
  concurrency, memory, deadlines, reloads, readiness and shutting down.
- [Debugging collectors](DEBUGGING.md): the metric lint, the Collectors page and
  `--dry-run`.

This page is in parts, a file each; the list below holds the sections of all
of them, in order.

- [Collectors](#collectors)
  - [Request types](#request-types)
  - [Checked when the configuration loads](#checked-when-the-configuration-loads)
  - [Two rules that are the same rule](#two-rules-that-are-the-same-rule)
  - [A name and a pattern that matches it](#a-name-and-a-pattern-that-matches-it)
  - [Editor support](#editor-support)
- [Reusing settings with YAML anchors](CONFIGURATION-FILES.md#reusing-settings-with-yaml-anchors)
- [Collector files](CONFIGURATION-FILES.md#collector-files)
- [Defaults for the collectors of a file](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file)
- [Environment variables](CONFIGURATION-FILES.md#environment-variables)
- [Sizes](CONFIGURATION-FILES.md#sizes)
- [Configuration from the target allocator](CONFIGURATION-FILES.md#configuration-from-the-target-allocator)
- [Related pages](CONFIGURATION-FILES.md#related-pages)

## Collectors

A collector holds request, response, decoder, transform, error-policy and limit settings. Target URLs are deliberately not stored in the configuration.

A collector's `name` is what a probe asks for, so it must be unique across the
configuration's `collectors` and every [collector file](CONFIGURATION-FILES.md#collector-files). A
duplicate name stops the exporter at startup, fails `--dry-run` and rejects a
reload, with an error that names both places where it was defined:

```text
duplicate collector "app_json": defined in /etc/exporter/config.yaml and in /etc/exporter/collectors.d/payments.yaml
```

`decoder.type` selects how the response is decoded. It is optional and
defaults to `auto`. With `auto`, the decoder follows from the transform when
the transform implies one:

- `regex` reads text, `csv` reads CSV, `css` reads HTML, and `prometheus`
  reads Prometheus exposition.
- A `graphite` collector uses the `graphite` decoder whatever its transform,
  and a `grpc` collector uses `json`, because a call is answered as JSON.

The other transforms (jq, yq, XPath, Python) decode each response by what it
declares itself to be: an `http` response by its `Content-Type` header, and a
`localfile` file by its extension. When neither says, the content decides:

- an HTML page by its doctype or `<html>` element, in any letter case, within
  the first KiB and after any whitespace, comments and XML declaration;
- other markup as XML;
- JSON by its opening bracket;
- Prometheus text by its `# TYPE` or `# HELP` lines;
- carbon lines (`<path> <value> <timestamp>`, with a dot in some path) as
  Graphite series;
- anything else as text.

If the selected transform cannot use the decoded response, the probe fails
with a clear mapping error.

With the decoder left to the response, these types and extensions select it:

| `Content-Type` | Extension of a `localfile` file | Decoder |
| --- | --- | --- |
| `application/json`, any type ending in `+json` | `.json` | `json` |
| `application/yaml`, `application/x-yaml`, `text/yaml`, `text/x-yaml`, any type ending in `+yaml` | `.yaml`, `.yml` | `yaml` |
| `application/xml`, `text/xml` | `.xml` | `xml` |
| `text/csv` | `.csv` | `csv` |
| `text/html` | `.html`, `.htm` | `html` |
| `application/openmetrics-text`, `text/plain; version=0.0.4` | `.prom` | `prometheus` |
| `text/x-graphite` | `.graphite`, `.carbon` | `graphite` |
| `application/x-ndjson`, `application/jsonl` | `.ndjson`, `.jsonl` | `ndjson` |
| `text/event-stream` | | `sse` |
| `application/toml` | `.toml` | `toml` |
| any other, and none | any other, and none | by the content |

The type is read without its parameters and without regard to letter case, as
is the extension.

Some formats are never detected:

- **NDJSON, logfmt, TOML, INI and InfluxDB line protocol are not recognised by
  content.** An NDJSON body sent without its type is one JSON value followed
  by more, which is not JSON, so it is read as text. logfmt, INI and InfluxDB
  line protocol have no media type, and `.ini` selects no decoder. Those
  three are therefore read only with `decoder.type: logfmt`, `ini` or
  `influx`.
- **Only `text/csv` and `.csv` select CSV, and no content does.** A body sent
  as `application/csv` or `text/tab-separated-values`, and a file named `.tsv`
  or `.txt`, is text. A `python` script, or a pre-script of a `jq` collector,
  then receives one string where it expected rows. Set `decoder.type: csv`
  for those. A `csv` transform reads CSV whatever the response says.

Each transform reads what certain decoders produce:

| Transform | Decoders it reads |
| --- | --- |
| `jq`, `yq` | `json`, `yaml`, `graphite`, `ndjson`, `sse`, `logfmt`, `toml`, `ini`, `influx`, `binary`, `protobuf`, `none` |
| `regex` | `text` |
| `csv` | `csv` |
| `css` | `html` |
| `xpath` | `xml`, `html` |
| `prometheus` | `prometheus` |
| `python` | every decoder, `none` among them |

A `decoder.type` that names a decoder the collector's transform does not read
could never work. It is refused when the configuration loads, with a message
that names both and says what would work:

```text
collector "app" decodes with json, which its regex transform cannot read: it reads text; set decoder.type to text, or use a transform that reads json: jq, yq or python
```

A `jq` or `yq` transform with a `pre_script` is the exception. Its rules read
the mapping or list the script leaves in `data`, whatever was decoded, so it
may name any decoder. The same table applies at scrape time, when the decoder
was left to each response.

A `localfile`, `sshfile`, `s3file` or `ftp` collector that leaves the decoder
to each file is held to the table when the configuration loads too, when the
file it names ends in an extension that picks a decoder
([Formats](LOCALFILE.md#formats)): its `request.path`, a static target's
`request.path`, or a `request.files` pattern such as `*.csv`. The message
says the extension chose the decoder:

```text
collector "meters" decodes with csv, chosen by the extension of its request.path "meters.csv" as decoder.type is auto, which its jq transform cannot read: it reads json, yaml, graphite, ndjson, sse, logfmt, toml, ini, influx, binary, protobuf or none; set decoder.type to one of them, give the transform a pre_script that leaves its rules a mapping or a list, or use a transform that reads csv: csv or python
```

A file whose extension a placeholder or a glob character can change, such as
`a.{{param_ext}}` or `*.[cj]s*`, one with an extension that picks no
decoder, and a file a probe's `path` parameter names are checked when they
are read.

Because of that fallback, a target that changes its `Content-Type`, or a file
renamed to another extension, is silently read another way. A collector that
leaves `decoder.type` unset where the transform implies none is therefore
logged at startup and on every reload, and listed in the [dry run](DEBUGGING.md#dry-run)
report:

```text
{"level":"WARN","msg":"configuration warning","file":"config.yaml","warning":"collector \"app_json\" sets no decoder.type, so it decodes by the Content-Type header of each response, and by the content when that does not say; set decoder.type to fix the decoder"}
```

Setting `decoder.type` silences the warning. That includes setting it to
`auto`, when choosing per response is what you want. An explicit decoder is
also how to read an ambiguous or mislabeled endpoint:

```yaml
decoder:
  type: json   # the endpoint says text/plain, but sends JSON
```

Supported decoders are `json`, `yaml`, `xml`, `csv`, `html`,
`prometheus`, `text`, `graphite`, `ndjson`, `sse`, `logfmt`, `toml`, `ini`, `influx`,
`binary`, `protobuf`, `none` and `auto`:

- `none` reads no body (see [No decoder](DECODERS.md#no-decoder)).
- `binary` reads the answer of a binary protocol by the layout in
  `response.binary` (see [Binary answers](DECODERS.md#binary-answers)), and `protobuf`
  reads a protobuf message by `response.protobuf` (see [Protobuf
  responses](DECODERS.md#protobuf-responses)). `auto` never selects either of the two.
- `graphite` reads Graphite series, from a render API answer or carbon lines,
  for jq, yq and Python; see [Graphite](GRAPHITE.md).
- `ndjson`, `logfmt`, `toml` and `ini` read JSON Lines, key=value log lines,
  TOML and INI files into a document that jq, yq and Python read like JSON;
  see [NDJSON, logfmt, TOML and INI](DECODERS.md#ndjson-logfmt-toml-and-ini).
- `sse` reads server-sent events into a list; see [Server-sent
  events](DECODERS.md#server-sent-events).
- `influx` reads InfluxDB line protocol into a list of its points; see
  [InfluxDB line protocol](DECODERS.md#influxdb-line-protocol).

Every collector sets `transform.type` to one of `jq`, `yq`, `xpath`, `css`,
`csv`, `regex`, `prometheus` and `python`. There is no default, and a
collector without one is refused at startup. JSON and YAML expressions use the
embedded jq-compatible engine, which also serves yq-compatible transforms. XML
supports XPath, HTML supports CSS selectors and XPath (including bare element
selectors such as `h1`), text supports regular expressions, and Prometheus
input is parsed before filtering and renaming.

**One value, one document.** A JSON body is one value and a YAML body is one
document. NDJSON, or anything other than whitespace after the JSON value,
fails the scrape with a message that says so (`decoder.type: ndjson` reads
NDJSON). So does a second YAML document after `---`; a leading `---`, and a
trailing one with nothing after it, are accepted. Nothing after the first
value is silently dropped. With `response.yaml.documents: list` the body is
instead the list of its documents, in order, whether it holds several, one or
none, which is how a stream of Kubernetes manifests is read. An empty
document is not counted. Rules then read `.[]`, or `items: .[]`.

**YAML mapping keys.** The keys of the decoded body are the keys of JSON
objects, which must be scalars, and the exporter refuses anything that would
lose a key silently:

- A key written twice in one mapping fails the scrape (`line 3: mapping key
  "a" already defined at line 1`), instead of the later value replacing the
  earlier one. The error names the first ten such problems and counts the
  rest.
- A key that is a sequence or a mapping (`? [a, b]`, `{x: 1}: 2`), or an
  alias of one, fails the scrape: `yaml: the mapping key at line 3 is a
  sequence; only scalar keys (text, numbers, booleans) can be read`.
- Keys are text; a number or a boolean key is its text. Two keys that are
  written differently but have the same text are therefore a duplicate, and
  fail the scrape the same way, naming that text: `line 2: mapping key "1"
  already defined at line 1`. Examples are `1` and `1.0`, `16` and `0x10`,
  `true` and `True`, `'1'` and `1`, and a key and an alias of it. Otherwise
  one of the two would be kept arbitrarily: for `16` and `0x10` the YAML
  library chose silently, and for the others the iteration order of a Go map
  decided. A key merged in with `<<` that has the text of one of the
  mapping's own keys fails too.
- A null key (`~`, `null` or no key at all) has no text and fails the scrape
  at its line: `line 2: mapping key "~" is null, which is no text; quote it
  to read it as text`.

**Numbers.** A whole number of any length keeps every digit, in YAML as in
JSON, so a thirty-digit identifier gives the same label from either. A number
written with a fraction or an exponent is a float. YAML reads more values as
numbers than JSON does, which shows in a label made from one: an unquoted
`017` is octal 15, `0x1F` is 31, `1.10` is 1.1 and `1e3` is 1000. A version or
a zero-padded identifier keeps its characters only when the target quotes it
(`"017"`). Where the target does not, read the body with `decoder.type: text`
and a `regex` transform.

**Cost and depth.** A YAML body costs time and memory in proportion to its
size, whatever it holds. A mapping of 200,000 keys decodes in about the time
that it takes to parse, and a key written 100,000 times is refused as
quickly. `max_response_bytes` therefore bounds what a target's answer can
cost.

A response of any format decodes into a value whose lists and mappings nest
at most 10,000 deep. A document nested deeper fails the scrape in the
`decode` stage:

- A JSON document fails with `arrays and objects nested more than 10000 deep,
  at line 1, column 10001`.
- A YAML document, with or without aliases and however it is written, fails
  with `yaml: the document is nested more than 10000 deep, counting what its
  aliases stand for; a response may nest 10000 deep at most`. The message
  follows `line N:` when it is the YAML library's parser that stops at the
  excess level and names a line (`yaml: line 3: the document is nested more
  than 10000 deep, ...`). That line is where the excess level opens, or the
  line of the last key or value before it. With or without a line, the
  failure is one failure to the
  [log of repeated failures](LOGGING.md#repeated-failures).

A YAML document's depth is counted like a JSON document's: by the sequences
and mappings written one inside another. An alias counts as what it points
at, so anchors that each hold an alias of the previous one are as deep as the
chain is long. A mapping merged with `<<` counts as it is written, one level
inside the mapping it is merged into.

The exporter enforces this bound itself, before the document is decoded,
because the YAML library has no bound on the whole document. The library's
parser bounds indentation and brackets separately, at 10,000 levels each, so
brackets inside indentation parse 20,000 deep and more. A document past
either bound is refused by the library with `exceeded max depth of 10000`;
the exporter replaces that with the message above, so the same mistake reads
the same whichever check finds it. The library also decodes a chain of
aliases on a stack as deep as the chain is long, which could exhaust the
process. A [Python script](PYTHON.md#what-data-is) receives a value as deep
as it decodes.

An XML document may nest its elements 512 deep, as may an HTML document. A
deeper one fails the scrape in the `decode` stage with a message that says so,
whatever its size.

**Failures inside the YAML library or the exporter.** A document the YAML
library itself fails on fails the scrape in the `decode` stage like any other
document that cannot be decoded (`the YAML library failed on the document:
...`). If the exporter's own code fails while decoding one, the error says so
and where: `the exporter failed on the YAML document (yamlwalk.go:<line>
decode.(*yamlMap).set): ...; this is a defect of the exporter and not of the
document, please report it`. That message is what to report.

**Error length.** An error quotes only the start of a part of the document,
followed by the length of the whole part, so it stays short whatever the
document holds:

- The YAML decoder quotes the first 64 bytes of a duplicate key (`mapping key
  "aaaa..."... (100000 bytes) already defined at line 1`), and the first 256
  bytes of a value that does not fit its tag and of an anchor's name.
- The other decoders quote the first 64 bytes of a value they cannot read,
  followed by the value's length, and then say what is wrong: `text format
  parsing error in line 7: label value "aaaa..."... (1000000 bytes) contains
  unescaped new-line`, `carbon line 3: "app.web01.requests 42 1727000000 x
  aaaa..."... (1000040 bytes) has 5 fields; want <path> <value> <timestamp>`,
  `CSV header names column "aaaa..."... (70000 bytes) twice, as columns 2 and
  3; rename one, ...`, `XML syntax error on line 2: element <aaaaaaaa... (90000
  bytes)> closed by </b>`.

An error is therefore a line of a few hundred bytes that ends with what is
wrong and what to change. The same holds for the warning about the first line
a decoder leaves out, such as a skipped carbon line or a sample line.

As a last resort, the whole error is limited to 2,000 bytes. A longer one,
such as a histogram series named by a hundred labels, each shown, is cut
there and ends with the length it had: `... (6400 bytes)`. The limit applies
to the error of every stage at which a probe or a static target's scrape can
fail, in the answer, in the log and in a debug report alike
([Logging](LOGGING.md#repeated-failures)). A jq rule that raises
`error(.message)`, a script that raises an exception with its data, a
redirect to a URL of a megabyte and a gRPC status message of ten megabytes
all fail in at most 2,000 bytes.

### Request types

Every collector's `request` block starts with `type`, which is required and
determines how the collector reaches its data:

```yaml
request:
  type: http
  path: /api/status
```

There are seventeen types in the default build and the published image:

- `http` requests a URL.
- `localfile` reads a file from the exporter's own filesystem; see
  [Local files](LOCALFILE.md).
- `graphite` asks a Graphite render API for series; see
  [Graphite](GRAPHITE.md).
- `grpc` calls a unary or server streaming gRPC method; see
  [gRPC](GRPC.md).
- `sshfile` reads a file from another host over SFTP; see
  [Files over SSH](SSHFILE.md).
- `sshexec` runs a command on another host; see
  [Commands over SSH](SSHEXEC.md).
- `s3file` reads objects of S3; see [Objects in S3](S3FILE.md).
- `sql` runs statements on a database; see [Databases over SQL](SQL.md).
- `redis` reads a Redis or Valkey server; see
  [Redis and Valkey](REDIS.md).
- `tcp` speaks a protocol over TCP or UDP, or checks that a port accepts a
  connection; see [Text protocols over TCP](TCP.md).
- `ldap` searches an LDAP directory; see [LDAP directories](LDAP.md).
- `dns` resolves a name; see [DNS](DNS.md).
- `tlscert` reads the certificates of a TLS handshake; see
  [TLS certificates](TLSCERT.md).
- `ntp` asks an NTP server for the time; see [NTP](NTP.md).
- `icmp` pings a host; see [Ping over ICMP](ICMP.md).
- `snmp` reads an SNMP agent's objects and tables; see
  [SNMP agents](SNMP.md).
- `kubernetes` lists Kubernetes objects; see
  [Kubernetes objects](KUBERNETES.md).

A build that [asks for them](#choosing-request-types-at-build-time) has
twelve more:

- `smtp` holds a mail server's session without sending; see
  [SMTP](SMTP.md).
- `imap` counts the mail of an account's mailboxes; see [IMAP](IMAP.md).
- `pop3` counts the mail of a mailbox over POP3; see [POP3](POP3.md).
- `modbus` reads a device's registers; see [Modbus](MODBUS.md).
- `mqtt` subscribes to a broker's topics; see [MQTT](MQTT.md).
- `websocket` reads the messages of an endpoint; see
  [WebSocket](WEBSOCKET.md).
- `ftp` reads a file from an FTP server; see [Files over FTP](FTP.md).
- `radius` authenticates an account against a RADIUS server; see
  [RADIUS](RADIUS.md).
- `whois` reads a domain's registration; see [WHOIS](WHOIS.md).
- `sip` asks a SIP server whether it answers; see [SIP](SIP.md).
- `amqp` asks an AMQP broker how deep its queues are; see [AMQP](AMQP.md).
- `nats` times a NATS server and reads its JetStream; see [NATS](NATS.md).
- `kafka` reads a Kafka cluster's brokers, partitions and consumer groups' lag; see [Kafka](KAFKA.md).
- `ipmi` reads a server's sensors, chassis, event log and power draw from its BMC over IPMI 2.0; see [IPMI](IPMI.md).
- `mongodb` reads a MongoDB server's status, its replica set's status, and its databases' and collections' sizes; see [MongoDB](MONGODB.md).
- `jmx` reads a JVM's MBeans through its Jolokia agent, as a document or in jmx_exporter's names; see [JMX](JMX.md).

An uptime check of HTTP and HTTPS sites, like the one blackbox_exporter's
`http` prober performs, is an `http` collector; see
[Uptime probes](REQUESTS-RETRIES.md#uptime-probes).

A collector without `type`, or with an unknown type, stops the exporter at
startup with a message that says what to add.

#### Which request type?

| You want | Type | Where it is |
| --- | --- | --- |
| A value from a JSON, XML, CSV, YAML or HTML API or page | `http` | [Target requests](REQUESTS.md) |
| Whether a site is up, its status, timings and certificate | `http` | [Uptime probes](REQUESTS-RETRIES.md#uptime-probes) |
| A metrics or status file on the exporter's own disk | `localfile` | [Local files](LOCALFILE.md) |
| A file on another host | `sshfile` | [Files over SSH](SSHFILE.md) |
| The output of a command on another host, such as `df` | `sshexec` | [Commands over SSH](SSHEXEC.md) |
| An object in S3, MinIO, Ceph, R2 or GCS | `s3file` | [Objects in S3](S3FILE.md) |
| A value in a database, such as a queue's backlog | `sql` | [Databases over SQL](SQL.md) |
| A Redis or Valkey server's INFO, or a queue's length | `redis` | [Redis and Valkey](REDIS.md) |
| A gRPC service's answer, or its health | `grpc` | [gRPC](GRPC.md) |
| Series from Graphite | `graphite` | [Graphite](GRAPHITE.md) |
| A line protocol such as memcached's `stats`, or an SMTP dialogue | `tcp` | [Text protocols over TCP](TCP.md) |
| Whether a port, or each of a host's ports, takes a connection | `tcp` | [Checking that a port is open](TCP.md#checking-that-a-port-is-open) |
| Entries of an LDAP directory, or its monitor counters | `ldap` | [LDAP directories](LDAP.md) |
| A name's records, their TTLs, a zone's serial or its signatures' expiry | `dns` | [DNS](DNS.md) |
| A TLS certificate's expiry and chain, of any TLS or STARTTLS server | `tlscert` | [TLS certificates](TLSCERT.md) |
| A clock's offset from an NTP server | `ntp` | [NTP](NTP.md) |
| Whether a host answers ping, and its round trip | `icmp` | [Ping over ICMP](ICMP.md) |
| A switch's, router's or UPS's counters over SNMP, as snmp_exporter reads them | `snmp` | [SNMP agents](SNMP.md) |
| Kubernetes objects, or each pod's ephemeral storage | `kubernetes` | [Kubernetes objects](KUBERNETES.md) |

<!-- request-types: all "For `%s`" -->
Each type accepts its own keys. For `http`, `type` is the only required key.
`path` can be omitted when the target URL already contains the whole path,
and `method` defaults to `GET`:

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `http`. |
| `method` | `GET` | GET, POST, PUT, PATCH, DELETE or HEAD. |
| `path` | — | Joined onto the target; may use [path parameters](REQUESTS-PATH-PARAMETERS.md#path-parameters) and [clock placeholders](REQUESTS-PATH-PARAMETERS.md#dates-and-times). A `%XX` escape in it is sent as written ([Target requests](REQUESTS.md#the-request-url)). |
| `query` | — | Query parameters added to the request, after the target's own query, which is sent as written; values may use [placeholders](REQUESTS-PATH-PARAMETERS.md#in-the-body-headers-and-query). A name is sent escaped, and may not be empty or hold a control character. |
| `headers` | — | Sent to the target; values may use [placeholders](REQUESTS-PATH-PARAMETERS.md#in-the-body-headers-and-query). Not `Accept-Encoding`, which is the exporter's own ([Target requests](REQUESTS.md#compression-and-the-response-size)). |
| `body` | — | Request body; may use [placeholders](REQUESTS-PATH-PARAMETERS.md#in-the-body-headers-and-query), encoded with `\|json`, `\|number`, `\|form` or `\|xml`. |
| `basic_auth`, `basic_auth_file` | — | Use one; see [Authentication](AUTHENTICATION.md). |
| `bearer_token`, `bearer_token_file` | — | Use one; not together with basic auth. |
| `login` | — | Log in before the request and send the token the login gives: `type: json` posts a JSON object to `url` and reads the token from the answer's body, a header or a cookie; `type: oauth2` asks a token endpoint with the client credentials grant, or, with `grant_type: refresh_token`, the refresh token of `refresh_token_file`, for an API on a user's account such as Gmail's; `type: jwt` signs a JWT with a service account's key and exchanges it for a token, for Google's APIs and GitHub Apps; `type: steps` makes a list of requests, each reading values from its answer for the steps after it, one of them the token, with `refresh_steps` and `keep_file` for a sign-in made seldom. Secrets are read from files at each login; the token is kept until shortly before it expires, and a `401`, or a status of `relogin_on`, makes one new login. See [Logging in to a target](AUTHENTICATION.md#logging-in-to-a-target). |
| `signature` | — | `http` alone: sign each request with an HMAC of a shared secret, sent in a header or a query parameter; see [Signing requests](AUTHENTICATION.md#signing-requests). |
| `aws_sigv4` | — | `http` alone: sign each request with AWS Signature Version 4, to read an AWS API; see [Signing requests for AWS](AUTHENTICATION.md#signing-requests-for-aws). |
| `forward_authorization`, `forward_headers` | off | See [Authentication](AUTHENTICATION.md). |
| `tls` | verify | See [Target requests](REQUESTS-PAGINATION.md#tls). |
| `retry` | none | `attempts`, at most 10; `backoff`, the most the first wait may be, each wait a random time from half to all of it, doubled at each retry; `max_backoff`, a bound on every wait; `attempt_timeout`, the most time one attempt may take; `budget`, the collector's retries over 10 seconds at most `ratio` (0.2) of its requests plus `min_per_second` (1) a second; `non_idempotent`, `statuses`, the statuses retried: `[408, 425, 429, "5xx"]` when left out, and a list replaces that set, and `retry_after`, off by default: a retried answer's `Retry-After` is waited in place of `backoff`. See [Target requests](REQUESTS-RETRIES.md#retries) and [Waiting as Retry-After asks](REQUESTS-RETRIES.md#waiting-as-retry-after-asks). |
| `max_response_bytes` | 10 MiB | Response size cap, on the decompressed answer; one whose `Content-Length` is over it is refused before it is read ([Target requests](REQUESTS.md#compression-and-the-response-size)). With `limits.max_response_bytes` set too, the smaller wins; either alone may be above 10 MiB. It bounds the body; the response's headers are bounded apart, at 1 MiB, and a `grpc` answer's headers, and its trailers, each at the same ([gRPC](GRPC.md#errors-and-retries)). At least 1 KiB when set ([Target requests](REQUESTS.md#compression-and-the-response-size)). |
| `follow_redirects`, `enable_http2` | off | See [Target requests](REQUESTS-CONNECTIONS.md#redirects-and-http2). |
| `new_connection` | off | Send every request, each retry and redirect too, on a new connection closed after its answer, rather than on one kept from an earlier request, so every probe looks the name up, connects and verifies the certificate the target serves now; for uptime checks. See [Connections](REQUESTS-CONNECTIONS.md#connections). |
| `ip_family` | both | The address family its requests connect over: `ip4` or `ip6` alone, failing when the target has no address of it, or `prefer_ip4` or `prefer_ip6` first and the other after; left out, both, as Go connects. Not with `unix_socket` or a `proxy_url` other than `direct`. See [Address families](REQUESTS-CONNECTIONS.md#address-families). |
| `redirect_trusted_hosts` | none | Hosts, globs and addresses, besides the request's own origin, that a followed redirect may carry the collector's headers, credentials and body to, and present its TLS client certificate to; see [What a followed redirect carries](REQUESTS-CONNECTIONS.md#what-a-followed-redirect-carries). |
| `allowed_schemes` | `http`, `https` | Schemes a target may use: `http`, `https` or both. Any other entry stops the exporter at startup. |
| `accept_status` | every 2xx | Statuses whose answers are decoded, such as `["2xx", 503]`, or `[any]` alone for every status from 100 to 599; a status written as a number is the one YAML reads, so `503.0` and `0x1F7` are 503. See [Accepting other statuses](REQUESTS-RETRIES.md#accepting-other-statuses). |
| `allowed_targets`, `denied_targets` | none | Hosts, globs, addresses and networks its requests may and may not reach; see [Restricting targets](REQUESTS-CONNECTIONS.md#restricting-targets). |
| `pagination` | none | Fetch the further pages of a paginated answer — by the `Link` header, a next URL or cursor read from the page, or a page number or offset — and merge their items into one JSON document; at most `max_pages`, 10 by default. The decoder is `json`. See [Pagination](REQUESTS-PAGINATION.md#pagination). |
| `stream` | none | Read an answer that may never end, such as server-sent events or a watch API, for `window`, 5s by default, or until `messages` have come. See [Answers that never end](REQUESTS.md#answers-that-never-end). |
| `rate_limit` | none | The most requests a second sent to one origin of its targets, `requests_per_second`, greater than 0, and how many at once after a pause, `burst`, 1 by default; every attempt, page, redirect and login request counts, and a request whose turn would come past its deadline fails at once. Each collector has its own limit for an origin; the top-level [`rate_limits`](REQUESTS-PAGINATION.md#rate-limits-per-host) limit a host for every collector together, in addition. See [Rate limiting](REQUESTS-PAGINATION.md#rate-limiting). |
| `proxy_url` | the environment's | The proxy every request of the collector, its login's included, goes through instead of the one `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` name: `http://host:port`, `https://host:port` or `socks5://host:port`, without credentials; `direct` for none. See [A collector's own proxy](REQUESTS-CONNECTIONS.md#a-collectors-own-proxy). |
| `proxy_basic_auth_file` | none | With `proxy_url`: the files the `username` and the `password` sent to the proxy are read from, at every request. |
| `proxy_resolve` | `exporter` | Behind a proxy, the collector's or the environment's: `exporter` looks the target's name up, checks the addresses and asks the proxy for the address; `proxy` asks the proxy for the name. See [Who looks the name up](REQUESTS-CONNECTIONS.md#who-looks-the-name-up). |
| `fastcgi` | none | Send the requests to a FastCGI application, such as PHP-FPM's status page, in place of an HTTP server, `{}` or with `document_root` and `params`. Not with `proxy_url`, `login` or `tls`. See [FastCGI](REQUESTS-CONNECTIONS.md#fastcgi). |
| `unix_socket` | none | The absolute path of a Unix domain socket every request of the collector, its login's included, is sent over in place of a TCP connection to the URL's host, as `curl --unix-socket` does, such as `/var/run/docker.sock`; the URL's host is still the `Host` header and its path and query the request's. Not with `proxy_url`; no probe parameter, static target or `defaults` sets it. See [Over a Unix socket](REQUESTS-CONNECTIONS.md#over-a-unix-socket). |

For `localfile`, `root` is required. `path`, `max_age` and
`max_response_bytes` are optional, as are `files`, `max_files` and
`max_total_bytes` to
[read a whole directory](LOCALFILE.md#reading-a-directory). Its table is in
[Local files](LOCALFILE.md#a-collector).

For `graphite`, `targets` is required: the Graphite expressions to render.
`from` and `until` set the window, `-15min` to `now` by default, and `path`
defaults to `/render`. Every `http` key about the connection applies:
`query`, `headers`, credentials, `tls`, `retry`, `max_response_bytes`,
`follow_redirects`, `redirect_trusted_hosts`, `enable_http2`,
`new_connection`, `ip_family`, `allowed_schemes`, `accept_status`,
`allowed_targets`, `denied_targets`, `rate_limit`, `proxy_url`,
`proxy_basic_auth_file` and `proxy_resolve`. `method` and `body` do not apply. Its table is in
[Graphite](GRAPHITE.md#a-collector).

For `grpc`, `rpc` is required: the method as `package.Service/Method`.
`descriptors`, the source of its message types (`reflection`, `protoset` or
`proto`), is also required, except for the built-in health service.
`message` is the request as JSON, `{}` by default, and `metadata` is its
metadata. The credential keys, `tls`, `retry` with its `codes`,
`max_response_bytes`, the forwarding keys, `allowed_targets` and
`denied_targets` apply as for `http`; the other `http` keys do not. Its
table is in [gRPC](GRPC.md#a-collector).

For `sshfile`, `root`, `username` and `known_hosts_file` are required,
together with `private_key_file` or `password_file`, or both. `path` (or
`files`, `max_files` and `max_total_bytes`), `max_age` and
`max_response_bytes` work as for `localfile`. `passphrase_file`,
`keepalive_interval`, `keepalive_count_max`, `idle_timeout`,
`max_open_connections`, `allowed_targets` and `denied_targets` apply too.
Its table is in [Files over SSH](SSHFILE.md#a-collector).

For `sql`, `driver`, `statement` and `username` are required, and
`service_name` for the `oracle` driver. `args`, `database`, `password_file`,
`private_key_file` (`snowflake` only), `tls`, `options`, `max_rows`,
`max_response_bytes`, `connections`, `allowed_targets` and `denied_targets`
apply too. No `decoder` or `response` setting applies: its rows are read by
a `csv`, `jq`, `yq` or `python` transform. Its table is in
[Databases over SQL](SQL.md#a-collector).

For `dns`, no key is required. `record_type` is `A` by default, or `AAAA`,
`CNAME`, `MX`, `NS`, `TXT`, `SRV` or `PTR`. `server` is the resolver to ask,
the system's by default, and `transport` is `udp` or `tcp`.
`allowed_targets` and `denied_targets` apply too, matched against the name.
The decoder is `json`. Its table is in [DNS](DNS.md#a-collector).

For `tlscert`, no key is required. `tls` sets the roots, a client
certificate and the name to verify. `starttls` (`smtp`, `imap`, `pop3` or
`ftp`) begins TLS after the greeting as that protocol requires, as for
`tcp`. `allowed_targets` and `denied_targets` apply as for `http`. The
decoder is `json`. Its table is in
[TLS certificates](TLSCERT.md#a-collector).

For `ntp`, no key is required, and the type has no keys of its own.
`allowed_targets` and `denied_targets` apply as for `http`, checked on the
address the request is sent to. The decoder is `json`. Its table is in
[NTP](NTP.md#a-collector).

For `kubernetes`, `resource` is required. These keys apply too: `group` and
`version`; `namespaces` or `all_namespaces`; `label_selector` and
`field_selector`; `max_objects`, `max_response_bytes` and `metadata_only`;
`kubelet`, with `kubelet_via_api_server` or `kubelet_ca_file`, for the
statistics of the nodes' kubelets; and `api_server`, with `tls` and
`bearer_token_file`, for a cluster other than the exporter's own.
`allowed_targets` and `denied_targets` do not apply, because there is no
target. The decoder is `json`. Its table is in
[Kubernetes objects](KUBERNETES.md#a-collector).

For `s3file`, `root` is required. `path` (or `files`, `max_files` and
`max_total_bytes`), `max_age` and `max_response_bytes` work as for
`localfile`. `region`, `endpoint`, `path_style`, `access_key_id_file`,
`secret_access_key_file`, `session_token_file`, `allowed_targets` and
`denied_targets` apply too. Its table is in
[Objects in S3](S3FILE.md#a-collector).

For `redis`, no key is required. `info_sections` names the sections of INFO
to read (the default ones when omitted), and `commands` names the read-only
commands whose replies are read in addition. `username` and `password_file`,
`db`, `tls`, `max_response_bytes`, `allowed_targets` and `denied_targets`
apply too. The decoder is `json`. Its table is in
[Redis and Valkey](REDIS.md#a-collector).

For `tcp`, no key is required.

- `send` is the text written once the connection is made, and `terminator`
  is what the answer ends with. Without a terminator, the answer ends when
  the server closes the connection.
- `greeting` is the pattern that a server which speaks first must greet
  with. `starttls` (`smtp`, `imap`, `pop3` or `ftp`) begins TLS after the
  greeting as that protocol requires. `document` returns a JSON document of
  the exchange.
- `send_hex` writes binary bytes in place of `send`, `answer_bytes` ends an
  answer of a known length, `udp` sends one datagram and reads one back, and
  `unix_socket` makes the exchange over a Unix socket.
- `tls`, `max_response_bytes`, `allowed_targets` and `denied_targets` apply
  too.

The answer is a body, read by any decoder, including `binary`. Its table is
in [Text protocols over TCP](TCP.md#a-collector).

For `ldap`, `searches` is required. Each search has its `name`, `base`,
`scope`, `filter`, `attributes`, `count_only` and `max_entries`. `bind_dn`
and `password_file`, `start_tls`, `tls`, `max_response_bytes`,
`allowed_targets` and `denied_targets` apply too. The decoder is `json`. Its
table is in [LDAP directories](LDAP.md#a-collector).

For `sshexec`, `command` is required: the program and its arguments as a
list. `username`, `known_hosts_file` and a private key or a password are
required as for `sshfile`. `success_exit_codes` names the exit statuses that
count as success, `[0]` when omitted. `passphrase_file`, the connection's
keepalive, idle and limit keys, `max_response_bytes`, `allowed_targets` and
`denied_targets` apply too. The command's output is a body, read by any
decoder. Its table is in [Commands over SSH](SSHEXEC.md#a-collector).

For `icmp`, no key is required. `count` is how many echoes a scrape sends,
`interval` the time between them, `reply_timeout` how long to wait for the
last reply, and `payload_bytes` the data each echo carries. `ip_family`,
`allowed_targets` and `denied_targets` apply too. The decoder is `json`. Its
table is in [Ping over ICMP](ICMP.md#a-collector).

For `snmp`, at least one of `get` (the objects read one by one) and `walk`
(the tables read whole) is required. Each object is given by a name of the
collector's choosing and its numeric identifier. `snmp_version` is 1, 2 (for
v2c, the default) or 3. v1 and v2c require `community_file`. v3 requires
`username` and `security_level`, with `auth_protocol`, `auth_password_file`,
`priv_protocol` and `priv_password_file` as its level demands.
`request_timeout`, `retries`, `max_repetitions`, `walk_limit`, `hex`,
`context_name`, `max_response_bytes`, `allowed_targets` and `denied_targets`
apply too. The decoder is `json`. Its table is in
[SNMP agents](SNMP.md#a-collector).

For `smtp`, an opt-in type, no key is required. `starttls_mode` controls
whether TLS is started. `username` with `password_file` or `xoauth2` logs
in, using the mechanism that `auth` names. `mail_from` and `rcpt_to` ask the
server about a sender and recipients, with nothing sent. `hello`, `tls`,
`max_response_bytes`, `allowed_targets` and `denied_targets` apply too. The
decoder is `json`. Its table is in [SMTP](SMTP.md#a-collector).

For `modbus`, an opt-in type, `read` is required: the registers and bits to
read, each with a `name`, its `table`, `address`, `type`, `count` and
`order`. `unit` is the unit id to ask, and `allowed_targets` and
`denied_targets` apply too. The decoder is `json`. Its table is in
[Modbus](MODBUS.md#a-collector).

For `modbusrtu`, an opt-in type, `read` and `unit` are `modbus`'s. `serial`
names the serial port the devices are on, its `device`, `baud`, `parity`,
`stop_bits` and `rs485`; without it the target is a gateway that passes RTU
frames over TCP. The decoder is `json`. Its table is in
[Modbus RTU](MODBUSRTU.md#a-collector).

For `solarmanv5`, an opt-in type, `read` and `unit` are `modbus`'s, read
from an inverter through its Solarman data logger, and `retry`,
`allowed_targets` and `denied_targets` apply too. The decoder is `json`.
Its table is in [Solarman V5](SOLARMANV5.md#a-collector).

For `mqtt`, an opt-in type, `topics` is required: the topic filters to
subscribe to, at `qos`. `window` and `max_messages` bound what a scrape
reads. `persistent_session` with `client_id` makes the broker keep the
session between scrapes, and `keep_connection` makes the exporter keep the
connection, for `idle_timeout`. `keep_alive`, `username`, `password_file`,
`tls`, `max_response_bytes`, `allowed_targets` and `denied_targets` apply
too. The decoder is `json`. Its table is in [MQTT](MQTT.md#a-collector).

For `websocket`, an opt-in type, no key is required. `send_text` is a
message sent after the handshake, `read_messages` is how many messages are
read, and `read_window` is how long to wait for them. `subprotocols`,
`headers`, `bearer_token_file`, `tls`, `max_response_bytes`,
`allowed_targets` and `denied_targets` apply too. One message is a body,
read by any decoder, and several messages are a JSON list. Its table is in
[WebSocket](WEBSOCKET.md#a-collector).

For `ftp`, an opt-in type, `root` is required: the directory the collector
may read under. `path` names the file under it. `max_age`, `username`,
`password_file`, `tls`, `max_response_bytes`, `allowed_targets` and
`denied_targets` apply too. The file is read by the decoder that its
extension selects. Its table is in [Files over FTP](FTP.md#a-collector).

For `imap`, an opt-in type, no key is required. `username` with
`password_file` or `xoauth2` logs in, using the mechanism that `auth` names.
`mailboxes` names the mailboxes that `STATUS` asks about, by name or by
pattern, `INBOX` when omitted. `quota` asks for the account's quota, and
`counts` counts the messages of a mailbox that match a search, with the
mailbox opened read-only. `allow_plaintext`, `tls`, `max_response_bytes`,
`allowed_targets` and `denied_targets` apply too. The decoder is `json`. Its
table is in [IMAP](IMAP.md#a-collector).

For `pop3`, an opt-in type, no key is required. `username` with
`password_file` or `xoauth2` logs in, using the mechanism that `auth` names:
`user`, `apop`, `plain`, `login`, `cram-md5`, `xoauth2` or `oauthbearer`.
The number of messages in the mailbox and their size are requested with
`STAT`, with nothing fetched, and `list` asks for the size of the largest
message. `allow_plaintext`, `tls`, `max_response_bytes`, `allowed_targets`
and `denied_targets` apply too. The decoder is `json`. Its table is in
[POP3](POP3.md#a-collector).

For `radius`, an opt-in type, `secret_file` is required: the secret the
server shares with the exporter. `username` with `password_file` is the
account the server is asked to authenticate, using `mode` `pap` or `chap`.
`mode: status-server` asks whether the server is alive and takes no account.
`nas_identifier` names the sender, `resends` and `resend_interval` send the
request again while no reply arrives, and `require_message_authenticator`
fails a reply without one. `allowed_targets` and `denied_targets` apply too.
The decoder is `json`. Its table is in [RADIUS](RADIUS.md#a-collector).

For `whois`, an opt-in type, no key is required. The registry's WHOIS server
is asked about the domain that is the target. The server is the one IANA
names for the top-level domain, or the one `whois_server` names, and
`query_prefix` is sent before the domain. `max_response_bytes`,
`allowed_targets` and `denied_targets` apply too. The decoder is `json`. Its
table is in [WHOIS](WHOIS.md#a-collector).

For `sip`, an opt-in type, no key is required. The SIP server that is the
target is sent an OPTIONS request to see whether it answers, over
`sip_transport` (`udp`, `tcp` or `tls`, the last verified as `tls` says).
`request_uri` is the URI asked, `from_uri` identifies the sender, and
`user_agent` is the request's User-Agent. `username` and `password_file`
are the account used to answer a Digest challenge. `max_response_bytes`,
`allowed_targets` and `denied_targets` apply too. The decoder is `json`. Its
table is in [SIP](SIP.md#a-collector).

For `amqp`, an opt-in type, no key is required. The exporter logs in to the
AMQP 0-9-1 broker that is the target with `username` and `password_file`
(`guest` when omitted), opens its `vhost` (`/` when omitted), and asks each
queue in `queues` for its ready messages and its consumers. `tls` is for a
target written `amqps://`, and `allowed_targets` and `denied_targets` apply
too. The decoder is `json`. Its table is in [AMQP](AMQP.md#a-collector).

For `nats`, an opt-in type, no key is required. The exporter logs in to the
NATS server that is the target with `username` and `password_file`, or with
the token in `bearer_token_file`, and times a PING to it. `jetstream: true`
asks for the account's JetStream state, and `streams` and `consumers` for
each one named. `tls`, `max_response_bytes`, `allowed_targets` and
`denied_targets` apply too. The decoder is `json`. Its table is in
[NATS](NATS.md#a-collector).

For `kafka`, an opt-in type, no key is required. The exporter reads the
Kafka cluster that the target, a broker, is one of: its metadata, the newest
and oldest offsets of the partitions of the chosen topics, and each chosen
consumer group's state, members and committed offsets, on a connection to
each broker it needs. It logs in with `username` and `password_file`, or the
token in `bearer_token_file`, by `sasl_mechanism`, or to Amazon MSK with
IAM by `sasl_mechanism: AWS_MSK_IAM`, for `aws_region`. `include_topics`,
`exclude_topics`, `internal_topics`, `include_groups` and `exclude_groups`
choose what it reports. `log_dirs` adds the disk the brokers, the topics and
the partitions take, and `topic_configs` the topics' settings it names.
`offset_commits` counts the groups' offset commits, and `lag_timestamps`
reads the lag in seconds from the messages' timestamps. `tls` is for a target written `tls://`, and
`max_response_bytes`, `allowed_targets` and `denied_targets` apply too. The
decoder is `json`. Its table is in [Kafka](KAFKA.md#a-collector).

For `ipmi`, an opt-in type, `username` and `password_file` are required:
the BMC's user the session is opened as, over IPMI 2.0 on the LAN. The
exporter reads the server's sensors, its chassis status, its event log's
fill and DCMI's power reading; `reads` narrows that list, or adds
`sel_entries`, the event log's entries. `cipher_suite`
chooses 17, the default, or 3, `privilege` the session's level, `user` by
default, and `kg_file` the BMC key of a BMC that has one. `allowed_targets`
and `denied_targets` apply too. The decoder is `json`. Its table is in
[IPMI](IPMI.md#a-collector).

For `mongodb`, an opt-in type, the probe's target is one MongoDB server.
With `username` and `password_file` the exporter logs in with
`auth_mechanism`, SCRAM-SHA-256 by default, on `auth_source`, `admin` by
default. It reads the server's hello, serverStatus and replica set status
and each database's dbStats; `databases` narrows the databases,
`collection_stats` adds each collection's storage stats, `index_stats` its
indexes' use and `top` the time spent on it, and `compression: zlib` asks
for the answers compressed. `tls` is for a
target written `tls://`, and `max_response_bytes`, `allowed_targets` and
`denied_targets` apply too. The decoder is `json`. Its table is in
[MongoDB](MONGODB.md#a-collector).

For `jmx`, an opt-in type, the probe's target is the base URL of a JVM's
Jolokia agent, and `path`, `/jolokia/` by default, is added to it. The
exporter POSTs one bulk request: the agent's version, and a read of each
entry of `mbeans`, an ObjectName or a pattern, with the `attributes` it
lists, every MBean when `mbeans` is left out. `format` is `document`, a
JSON document of the MBeans and a sample of each number among their
attributes, or `jmx_exporter`, those samples as Prometheus text in
jmx_exporter's names, for the `prometheus` decoder and transform. The
connection's keys are `http`'s: `headers`, the account keys, `tls`, `retry`,
`max_response_bytes`, the proxy keys, `rate_limit`, `allowed_targets` and
`denied_targets`. Its table is in [JMX](JMX.md#a-collector).

For `gcpmonitoring`, an opt-in type, `metrics` is required: each entry
every metric type under a `prefix`, or one `type`, with a `filter` and an
`aggregation`. `scope` and `user_project` say whose series are read and
which project is billed, `active_only`, `lookback`, `ingest_delay`,
`descriptor_ttl`, `metadata_labels`, `concurrency` and `page_size` how,
`credentials_file` and `api_url` how the API is reached, and `format` is
`document` or `stackdriver_exporter`, with `timestamps` for the second.
`promql` in its place asks PromQL queries of a project, each a `query` and
a `name`, answered as `document` or `prometheus`
([PromQL queries](GCPMONITORING.md#promql-queries)). The
connection's keys are `http`'s: `tls`, `retry`, on unless written,
`max_response_bytes`, `enable_http2`, `new_connection`, `ip_family`,
`rate_limit` and the proxy keys. Its table is in
[Google Cloud Monitoring](GCPMONITORING.md#a-collector).

For `bacnet`, an opt-in type, `points` is required: the properties to
read, each with a `name`, its `object`, `type:instance`, and its
`property`, `present-value` unless written. `points_per_request` is how
many one request asks for, and `allowed_targets` and `denied_targets` apply
too. The decoder is `json`. Its table is in [BACnet](BACNET.md#a-collector).

For `opcua`, an opt-in type, `nodes` is required: the nodes whose value is
read, each with a `name` and its `node_id`. `security_policy` and
`security_mode` say how the channel is secured, `tls` holds the exporter's
application certificate and the server's it trusts, `username` and
`password_file` log in, and `retry`, `allowed_targets` and `denied_targets`
apply too. The decoder is `json`. Its table is in
[OPC UA](OPCUA.md#a-collector).

For `chrony`, an opt-in type, `reports` says what a scrape asks chronyd
for, of `tracking`, the default, `sources`, `sourcestats` and
`serverstats`; `unix_socket` makes it ask chronyd's Unix socket, which
`serverstats` needs, and `allowed_targets` and `denied_targets` apply too.
The decoder is `json`. Its table is in [chrony](CHRONY.md#a-collector).

For `gnmi`, an opt-in type, `paths` is required: the gNMI paths asked for
in one Get. `prefix` and `gnmi_target` name the Get's prefix, `encoding`
(`json_ietf` unless written) and `data_type` (`all`) what is asked,
`username` and `password_file` the account sent as metadata, over TLS
unless `allow_plaintext` is set, `tls` asks for TLS, and `retry`,
`max_response_bytes`, `allowed_targets` and `denied_targets` apply too.
The decoder is `json`. Its table is in [gNMI](GNMI.md#a-collector).
<!-- /request-types -->

[`keep_connection` and `idle_timeout`](REQUESTS-CONNECTIONS.md#kept-connections)
apply to `amqp`, with its `heartbeat`, `gnmi`, `kafka`, `ldap`, `mongodb`,
`mqtt`, `nats`, `opcua` and `redis`, and `connections.max_per_target` and
`connections.max_idle_per_target` to each of them but `mqtt`.

When a request block sets several keys that it may not set (a key of
another type, a key that its type does not take, a key of `retry` for other
types, an unknown key), the error names the first one in the file: the one
on the earlier line, or further left on the same line. Once that is fixed,
it names the next. The same order applies, on every load, to a check that
refuses two keys for the same reason, for example:

- an ssh collector's negative `keepalive_interval` and `idle_timeout`, or
  its credential files written blank or with a placeholder;
- a kubernetes collector's blank selectors;
- a json login's blank `token` and `expires_in`;
- a login's keys of another kind.

A key the type does not take is refused for that reason, whatever its value.
`starttls: true` in an `ldap` collector is not told that `true` is not one
of `tcp`'s protocols; it is told that the key does not apply, and the error
names `ldap`'s own `start_tls: true`. `start_tls` in a `tcp` or a `tlscert`
collector names `starttls` and its protocols.

<!-- request-types: all -->
A key that belongs to a different type is an error instead of being ignored.
The same applies to `/probe` parameters: a parameter that only another type
accepts gets a `400`. The types other than `http` accept the following.

`localfile` accepts only `path`, `timeout` and `param_<name>`, and its
`target` is optional. When it reads a directory, it accepts `timeout` and
only the `param_<name>` that its
[label values' placeholders](REQUESTS-PATH-PARAMETERS.md#in-label-values) name, never `path`
([Reading a directory](LOCALFILE.md#reading-a-directory)).

`graphite` accepts what `http` accepts except `method` and `body`, and also
`from` and `until`, which no other type accepts.

`grpc` accepts `timeout`, `insecure_skip_verify`, `header_<name>`,
`param_<name>` and `message`, which no other type accepts.

`sshfile` accepts `path`, `timeout` and `param_<name>`, as `localfile` does,
and requires a `target`, the host.

`s3file` accepts `path`, `timeout` and `param_<name>` too, and requires a
`target`, the bucket.

`sql` accepts `timeout` and `param_<name>`, and requires a `target`, the
database server.

`dns` and `tlscert` accept `timeout` and `param_<name>`, and require a
`target`: the name to resolve, and the server as `host:port`.

`ntp` accepts `timeout` and `param_<name>`, and requires a `target`, the
server as `host:port`, port 123 when omitted.

`kubernetes` accepts `timeout` and `param_<name>`, and takes no `target`. A
probe with one gets a `400`, because the collector lists what its
configuration names.

`redis` accepts `timeout` and `param_<name>`, and requires a `target`, the
server, as `host:port` or a `redis://` or `rediss://` URL.

`ldap` accepts `timeout` and `param_<name>`, and requires a `target`, the
server, as `host:port` or an `ldap://` or `ldaps://` URL.

`tcp` accepts `timeout` and `param_<name>`, and requires a `target`, the
service, as `host:port` with its port, or the host alone for a collector of
[`ports`](TCP.md#several-ports-of-a-host).

`sshexec` accepts `timeout` and `param_<name>`, and requires a `target`, the
host, as `sshfile` does.

`icmp` accepts `timeout` and `param_<name>`, and requires a `target`, the
host to ping, with no port.

`snmp` accepts `timeout` and `param_<name>`, and requires a `target`, the
agent, as `host` or `host:port`, port 161 when omitted.

`smtp`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the mail server, `host`, `host:port`, `smtp://` or
`smtps://`.

`modbus`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the device, `host`, `host:port` or
`modbus://host:port/<unit>`.

`modbusrtu`, an opt-in type, accepts `timeout` and `param_<name>`. Its
`target` is the gateway, `host:port` or `modbusrtu://host:port/<unit>`, or,
for a collector of a serial port, the unit, which may be left out.

`solarmanv5`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the logger and its serial number, `host/<serial>`,
`host:port/<serial>` or `solarmanv5://host:port/<serial>/<unit>`.

`mqtt`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the broker, `host`, `host:port`, `mqtt://` or
`mqtts://`.

`websocket`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the endpoint's `ws://` or `wss://` URL.

`ftp`, an opt-in type, accepts `path`, `timeout` and `param_<name>`, and
requires a `target`, the server, `host`, `host:port`, `ftp://`, `ftpes://`
or `ftps://`.

`imap`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the mail server, `host`, `host:port`, `imap://` or
`imaps://`.

`pop3`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the mail server, `host`, `host:port`, `pop3://` or
`pop3s://`.

`radius`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the RADIUS server, `host` or `host:port`.

`whois`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the domain.

`sip`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the SIP server, `host` or `host:port`.

`amqp`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the AMQP broker, `host`, `host:port` or `amqps://host`.

`nats`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the NATS server, `host`, `host:port` or `tls://host`.

`kafka`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, a broker of the cluster, `host`, `host:port` or
`tls://host:port`.

`ipmi`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the BMC, `host` or `host:port`.

`mongodb`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the MongoDB server, `host`, `host:port` or
`tls://host:port`.

`jmx`, an opt-in type, accepts `path`, `timeout`, `insecure_skip_verify`,
`follow_redirects`, `enable_http2`, `new_connection`, `ip_family`,
`header_<name>` and `param_<name>`, and requires a `target`, the agent's base
URL, such as `http://host:8778`.

`gcpmonitoring`, an opt-in type, accepts `timeout`, `insecure_skip_verify`,
`ip_family` and `param_<name>`, and
requires a `target`, a project, a folder or an organization, such as
`projects/my-project`.

`bacnet`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the device, `host`, `host:port` or
`bacnet://router:port/<network>:<mac>`.

`opcua`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, the server's endpoint, `host`, `host:port` or
`opc.tcp://host:port/path`.

`chrony`, an opt-in type, accepts `timeout` and `param_<name>`, and
requires a `target`, chronyd's host, `host`, `host:port` or
`chrony://host:port`, or with `unix_socket` a name for the service.

`gnmi`, an opt-in type, accepts `timeout`, `retry` and `param_<name>`,
and requires a `target`, the device, `host`, `host:port`,
`grpc://host:port` or `grpcs://host:port`.
<!-- /request-types -->

`target`, `collector` and each of these parameters may be given once.

- A second value gets a `400` that names the parameter, instead of one of
  the two being used: `timeout=5s&timeout=1h` does not say which was meant.
  `header_<name>` is the exception, because every value of it is forwarded.
- A value may be at most 8 KiB (8192 bytes). A longer one gets a `400` that
  names the parameter and the limit. What a probe names is kept after the
  probe is answered, in the
  [log of repeated failures](LOGGING.md#repeated-failures) and the
  [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics),
  and this limit is what bounds it there.
- A `header_<name>` value for a header the collector forwards must not
  contain a control character other than tab (including CR and LF), which Go
  refuses to send. It gets a `400` that names the parameter before the
  target is contacted, instead of a `502` that is retried and logged as the
  target's failure.
- So does an `http`, `graphite` or `jmx` target that holds a control character,
  which no URL holds. Blanks around a target are trimmed, so a line feed at
  its end is not one.
- A parameter that no request type knows is not read at all, whatever its
  values.
- A whole request, with its request line and headers, may be 64 KiB. The
  exporter answers a longer one with `431`.

#### Choosing request types at build time

By default, a build of the exporter carries every request type, and so does
the published image. A build can instead carry only the types it needs,
which keeps the code of the other types, and the libraries only they use,
out of the binary:

```sh
make build REQUEST_TYPES=http
docker build --build-arg REQUEST_TYPES=http -t exporter:http .
go build -tags "$(sh tools/request-type-tags.sh http)" .
```

`make build` writes the binary to `bin/prometheus-universal-exporter`. Plain
`go build .` writes it to the current directory. `docker build` needs
BuildKit, its builder since Docker 23, which keeps Go's build cache between
builds: building a second set of types recompiles only what differs.

Three features that are not request types come with one, because they share
its libraries:

- the [`protobuf` decoder](DECODERS.md#protobuf-responses) is in the builds that have
  `grpc`;
- the `aws` [secret store](AUTHENTICATION.md#secret-stores) and an `http`
  collector's [`aws_sigv4`](AUTHENTICATION.md#signing-requests-for-aws) are
  in those that have `s3file`.

A build without the type refuses a configuration that uses them, with a
message that says which type to build with.

`REQUEST_TYPES` is a comma-separated list of type names. Empty, the default,
means every type. A name that is not a request type fails the build, and so
does a selection that names none. The script turns the list into Go build
tags, `select_request_types` plus `request_type_<name>` per type, so by hand
the equivalent is `go build -tags select_request_types,request_type_http`.

A collector whose type the build left out stops the exporter at startup,
with a message that says the type exists but this build does not include
it, and which types it does include. The startup log line and the
[dry run](DEBUGGING.md#dry-run) report list the types the binary carries, so a
configuration can be checked against the build that will run it. Beyond that
message, the omitted types do not exist for such a build:

- the message for a collector without `type` suggests a type the build has;
- the schema that `--config.schema` prints lists only its types;
- a `/probe` parameter that only an omitted type accepts is one that no
  request type knows, so it is ignored instead of answered with `400`.

Each type built on its own is a build that the test suite runs against, in
CI and with `make test-request-types`
([Development](DEVELOPMENT-TESTS.md#tests-of-a-build-with-only-some-request-types)).
An http-only build omits every other type, and a build with
`REQUEST_TYPES=localfile` reads files and makes no HTTP requests to targets
at all.

What each type links:

- `grpc`, `sshfile` and `sql` have libraries of their own, which a build
  without them does not link: gRPC and protobuf (about 6 MB of a stripped
  binary), the SSH and SFTP clients (about 1 MB), and the database drivers
  (about 6 MB for the three that are built in by default).
- `dns`, `ntp` and `kubernetes` need nothing outside the standard library,
  and `tlscert` only `golang.org/x/crypto/ocsp`, from a module the default
  build already links.
- `s3file` links the AWS SDK (about 6.7 MB). `sshexec` links the SSH client,
  without the SFTP client that `sshfile` links.
- `redis`, `tcp`, `ldap`, `icmp` and `snmp` need nothing outside the
  standard library either.
- The `sql` type's `oracle`, `clickhouse`, `snowflake` and `vertica` drivers
  are built in only when `SQL_DRIVERS` names them, in addition to
  `REQUEST_TYPES`: `make build SQL_DRIVERS=oracle`, or the image's
  `SQL_DRIVERS` build argument
  ([Building with more drivers](SQL.md#building-with-more-drivers)).

A type can also be opt-in: no build carries it unless asked, including the
default build and the published image. A type is made opt-in with `make
new-request-type OPT_IN=1` ([Adding a request type](DEVELOPMENT.md#adding-a-request-type)),
for a type that few deployments want in the binary. The opt-in types are
[`smtp`](SMTP.md), [`modbus`](MODBUS.md), [`mqtt`](MQTT.md),
[`websocket`](WEBSOCKET.md), [`ftp`](FTP.md), [`imap`](IMAP.md),
[`pop3`](POP3.md), [`radius`](RADIUS.md), [`whois`](WHOIS.md), [`sip`](SIP.md), [`amqp`](AMQP.md), [`nats`](NATS.md), [`kafka`](KAFKA.md), [`ipmi`](IPMI.md), [`mongodb`](MONGODB.md), [`jmx`](JMX.md),
[`gcpmonitoring`](GCPMONITORING.md), [`modbusrtu`](MODBUSRTU.md),
[`bacnet`](BACNET.md), [`opcua`](OPCUA.md), [`solarmanv5`](SOLARMANV5.md),
[`chrony`](CHRONY.md) and [`gnmi`](GNMI.md), each written with the
standard library alone, but for `mongodb`'s SASLprep, which uses
`golang.org/x/text`, `modbusrtu`'s serial port, which uses
`golang.org/x/sys`, and `gnmi`, which calls gNMI with grpc-go and
`google.golang.org/protobuf`, the `grpc` type's modules, all already in a
default build: about 0.1 MB of a stripped binary each, `gcpmonitoring`
about 0.3 MB and `kafka` about 0.5 MB, and about 2.3 MB for the
twenty-three. `OPT_IN_REQUEST_TYPES`, the Makefile's variable and the
Dockerfile's build argument, adds such types, comma-separated, to the types
a build carries, whatever `REQUEST_TYPES` says. The tag alone,
`request_type_<name>`, adds one to a default build. A build without an
opt-in type refuses a collector of that type, with a message that says the
type is opt-in and how to build with it.

```sh
make build OPT_IN_REQUEST_TYPES=mqtt,modbus
docker build --build-arg OPT_IN_REQUEST_TYPES=mqtt,modbus -t exporter:plant .
```

### Checked when the configuration loads

Everything about a metric that can be known before a scrape is checked at
startup, on reload and by `--dry-run`. An error names the collector, the
metric and the label. A rule without a usable name (`name` omitted, written
`""` or only blanks) is identified by its position among the collector's
rules, counted from 1: `collector "node" metrics rule 2 has no name`. For a
`prometheus` rule, which needs no name, the same form is used: `collector
"node" metrics rule 2 has invalid type "timer"`, where a rule with a name
reads `collector "node" metric "up" has invalid type "timer"`.

The checks are:

**Names**

- A metric name must be a valid Prometheus metric name and must not start
  with `__`. A rule of any transform except `prometheus` must have one.
  Under `prometheus`, a name that looks like a pattern gets the message that
  [a pattern belongs in `expression`](#collectors). Under
  [`name_escaping`](METRICS.md#utf-8-names) `underscores` or `values`, a rule's name,
  and every other name the collector writes, may be any name that is not
  only blanks, and is exported escaped.
- A rule's name must not be longer than `limits.max_metric_name_length` as
  it is exported (after `metrics_prefix`, escaped by `name_escaping`),
  because every series of it would fail the scrape: `collector "c" metric
  "M" is 201 bytes, longer than limits.max_metric_name_length 200, so every
  series of that name would fail validation; shorten the name or raise
  limits.max_metric_name_length`, or, with a prefix, `collector "c" metric
  "M" is exported as "p_M", which is longer than
  limits.max_metric_name_length 200`. This applies to the name of a
  `prometheus` rule and a `python` rule too. Both the scrape and the load
  measure the family name of a histogram or a summary, not its `_bucket`,
  `_sum` or `_count`. A `prometheus` rule without a `name` has nothing to
  measure.
- A rule of a collector with
  [`report_failures`](FAILURES.md#reporting-failed-probes-as-metrics) must not be
  exported as `http_exporter_probe_success`,
  `http_exporter_probe_elapsed_seconds` or
  `http_exporter_probe_failed_stage`, and neither may a derived family that
  is not hidden.
- No rule may be named like a series of another rule's histogram or summary:
  `foo_bucket`, `foo_sum` or `foo_count` beside a histogram `foo`, or
  `foo_sum` or `foo_count` beside a summary `foo`.
- Rules with the same metric name must give it the same type. Several rules
  may feed one family, as `jobs{queue="a"}` and `jobs{queue="b"}` read from
  two places, but a family has one type. A `prometheus` rule without a
  `type` keeps the series' own type and is not compared.
- No two rules of a collector may be
  [the same rule](#two-rules-that-are-the-same-rule). Each would produce
  every series the other produces, and every scrape would fail on a
  duplicate series.
- Under `prometheus`, no rule's `expression` may match the `name` of a
  metric that another rule passes on, where the two give its series
  [one name and the same labels](#a-name-and-a-pattern-that-matches-it),
  because each would produce every series of that metric. A rule that is
  only for histograms or only for summaries, by its `type`, is allowed.

**Expressions and rule settings**

- Every expression must compile in its transform's language: jq and yq
  (including `items`, and undefined functions and variables), regular
  expressions, CSS selectors, XPath with the collector's namespaces, and the
  patterns of a `prometheus` transform, `include` and `exclude`.
- A `regex` rule must have a capture group, which is its value, and at most
  one group named `value`. A `regex` label must name a capture group that
  the regex has.
- A rule's [`time_format`](METRICS.md#reading-a-date-or-a-time-as-the-value) must be
  `rfc3339`, `rfc1123` or a layout with a year, a month and a day, without
  surrounding blanks and with `PM` beside the hour of a 12-hour clock. Its
  `time_zone` must be a zone the exporter knows. `time_zone` without
  `time_format`, `time_format` together with `value_map`, and `time_format`
  on a `python` or `prometheus` rule are refused.
- A `prometheus` transform's `rename` targets must be metric names.
  `include`, `exclude` and `rename` apply only to a `prometheus` transform
  without `metrics` rules, and an entry of `include` or `exclude` must not
  be the empty string or [only blanks](METRICS.md#collector-wide-labels).
- A `prometheus` rule's `expression` must not be only blanks, and the rule
  must have a `name` or an `expression`, which is how it says which metrics
  it passes on.
- A label of a `python` rule must not set `value`. The script sets its
  labels itself, and a constant for every series belongs in
  [`transform.labels`](METRICS.md#collector-wide-labels).
- A `python` rule must have a `name`, the script's series it refers to, and
  no `type`, `description`, `required` or `error_mode`, which the script
  determines for its series itself. Each of its labels must set
  `truncate: true`
  ([What a rule of a `python` collector is for](PYTHON.md#what-a-rule-of-a-python-collector-is-for)).
- A rule's [`histogram` block](METRICS.md#histograms-from-a-list-of-values) must be on
  a rule of `type: histogram` of a transform other than `prometheus` and
  `python`. Its `buckets` must be 1 to 100 finite numbers in increasing
  order, each once, without `+Inf`, and such a rule must have no label named
  `le`. `type: histogram` without the block is refused for every transform
  except `prometheus`, with an error that says the block is how to count
  values into a histogram.
- A [`derived`](METRICS.md#derived-series) entry must have a name that no rule of the
  collector and no other entry has, the type `gauge`, `counter` or
  `untyped`, and exactly one of `sum`, `difference` and `ratio`. Each
  operation reads counters, gauges or untyped families that are rules of the
  collector or earlier entries. `by` is allowed only with a `sum` of one
  family, and a `hidden` entry must be read by a later one.
- `labels_from` is a key of a `jq` or `yq` rule, and its expression must
  compile.

**Labels**

- `transform.labels` and `rename_labels` must give label names: classic
  ones, unless `name_escaping` escapes the others. Two renames must not
  target the same label. A key of `transform.labels` or a rule's label that
  `rename_labels` renames or `remove_labels` removes may be any name that is
  not only blanks, because it is never exported.
- No label name, of a rule, `transform.labels`, `rename_labels` or a static
  target, may start with `__`, unless `rename_labels` renames it or
  `remove_labels` removes it. Prometheus reserves such names for its own
  labels: it refuses `__name__` in what it scrapes and drops the others. A
  series whose labels still get such a name, from a Python script or a
  passthrough, fails validation.
- A histogram must not be given a label `le` of its own, nor a summary a
  label `quantile`, by a rule's label, `transform.labels` or a pre-script,
  because its buckets or quantiles carry that label. The scrape fails and
  names the series, as in `metric "h" is a histogram and has a label le of
  its own, which its buckets carry; name the label something else`. On any
  other series, `le` and `quantile` are ordinary labels.
- A rule must name each of its labels once. A second label with the same
  name is refused, as `collector "c" metric "m" has two labels named "env";
  a series has one label of a name, so remove one of them or give it another
  name`, because a series would get the later of the two and the earlier
  would be lost.
- A label name of a rule, of `transform.labels`, or one that
  `transform.rename_labels` renames to must not be longer than
  `limits.max_label_name_length` as `name_escaping` exports it, unless
  `transform.rename_labels` renames it or `transform.remove_labels` removes
  it.
- A `description` must not be longer than `limits.max_help_length`.
- A static label value, of a rule or of `transform.labels`, must not be
  longer than `limits.max_label_value_length`, unless the label is cut at
  the scrape. It is cut where it has `truncate: true`, where any rule of the
  same metric name sets `truncate: true` on a label of that name, where a
  `value_map` maps it to something shorter, or where `remove_labels` drops
  it.
  - A value that contains `{{param_...}}` placeholders is measured with each
    one replaced by its default, or by nothing where it has none.
  - Where a `value_map` of the rule's name maps such a value of a rule's
    label, the value is measured as mapped. A `"*"` entry longer than the
    limit is refused whatever the defaults, because every value the probe
    gives that the map does not list becomes it. A longer entry that the map
    lists is refused only where the defaults give its key. Otherwise it
    loads, and fails the scrape of a probe that gives that key.
  - A `prometheus` rule without a `name` keeps each series' own name, and a
    `value_map` or `truncate: true` of a rule named like one of those series
    applies to it. Its static label is measured as it is, for the names no
    rule has, and also as mapped and cut by each other rule whose name its
    `expression` matches. The match is made as at the scrape: unanchored
    unless the pattern says otherwise, against the name the target wrote,
    before `metrics_prefix` and `name_escaping`.
- The labels that every series of a collector gets (those of
  `transform.labels`, and a rule's static labels) must not number more than
  `limits.max_labels_per_metric`. Each name is counted once, as
  `remove_labels` and `rename_labels` leave them: `collector "c" metric "m"
  gives each of its series 21 labels, its static labels and
  transform.labels, more than limits.max_labels_per_metric 20`.
  - A label that a series might not have is not counted: a value with a
    `{{param_...}}` placeholder, which a probe may fill with nothing; a
    static label with a name that some `value_map` may map to `""`; and a
    label that an `expression` gives.
  - The labels that the exporter adds afterwards, such as a static target's,
    are not counted either.

**Decoders, settings and placeholders**

- An explicit `decoder.type` must be one the transform
  [reads](#collectors).
- A setting must belong to the decoder or transform the collector has:
  `transform.script` to a `python` transform; `transform.libraries` and
  `required_libs` to a collector with a `python` transform or a
  `pre_script`; `response.csv` to the `csv` decoder; `response.graphite` to
  the `graphite` decoder; `response.yaml` to the `yaml` decoder (each of
  these three is also accepted when the decoder is left to each response
  with `auto`); and `response.namespaces` to an `xpath` transform. Anywhere
  else the setting would be ignored, so it is refused, with an error that
  names it and the decoder or transform the collector has instead.
- `response.csv.delimiter` must be one character, and not a double quote or
  a line break. For tab-separated values write `delimiter: "\t"` in double
  quotes, where YAML reads `\t` as the tab character. In single quotes, or
  unquoted, `\t` is a backslash and a `t`, and is refused.
- A `{{param_...}}` placeholder is allowed only where a probe's parameters
  are filled in: in the
  [request](REQUESTS-PATH-PARAMETERS.md#in-the-body-headers-and-query) and in a
  [fixed label value](REQUESTS-PATH-PARAMETERS.md#in-label-values), of `transform.labels` or
  of a rule's static label. In any other setting of a collector
  (`request.bearer_token`, `basic_auth`, `tls.server_name`, a `value_map`, a
  label's name) it would be sent or exported as written, so it is refused,
  with an error that names the field. A Python script, an expression and a
  description are not searched, because the text there belongs to the
  script, the expression or the description.
- A placeholder in a label value must be well formed: `{{param_<name>}}` or
  `{{param_<name>:<default>}}`, without a space after the braces and without
  a filter, which a label value does not take.

**Limits**

- A limit must be a whole number from 0.
  - A negative one, as in `limits.max_metrics: -1`, and one with a fraction,
    as in `max_concurrent_probes: 1.9`, are refused with an error that names
    the key and the value, instead of silently becoming the default or
    losing the fraction.
  - 0, like an omitted limit, means the default.
  - A limit written with a point or an exponent, such as `1e3` or `4.0`, is
    the whole number that it equals, read by its digits.
  - One too large for an int64, such as `1e19`, or even for a floating-point
    number, such as `1e400`, is refused with an error that names the key, the
    number and the range.

  [Sizes](CONFIGURATION-FILES.md#sizes) follow the same rules.
- `limits.max_output_bytes`, when set, must be at least 38 bytes, which is
  what a [Python script](PYTHON.md#how-scripts-run) that emits no metric
  answers in. A smaller value is refused, in a collector with a script and
  in one without, as `collector "c" limits.max_output_bytes is 26, and a
  Python script that emits no metric answers in 38 bytes, so no transform's
  script could answer within it; set at least 38, or leave it out, or 0, for
  the default, 1MiB`.

**YAML values**

- A mapping key that YAML reads as no key at all (`null`, `~`, or nothing
  before the colon, as in `value_map: {null: 0}`) is refused, because the
  entry would be dropped. Quote it, `"null"`, when that text is the key.
- A value that YAML reads as none (nothing after the colon or the dash,
  `null` or `~`) is refused wherever the file takes a value: for a key, an
  entry of a list, or a value of a mapping.
  - YAML gives the exporter nothing for it. A key written `ttl:` used to
    count as omitted, a bare `-` among the `metrics` was no rule at all, with
    nothing to report the missing rule, and `value_map: {up: }` mapped `up`
    to 0.
  - The error names the line and the place, and says what to do: `line 12:
    metrics entry 1 is a dash with nothing after it, which YAML reads as no
    value at all, so the entry would be left out without a word; write a
    metric rule there, or take the entry out`, or `line 7: ttl has nothing
    after its colon, which YAML reads as no value at all; write its value, or
    take the key out`.
  - To leave a key at its default, omit it. A key of text may also be written
    `""`, which counts as omitted ([Editor support](#editor-support)), and a
    block that sets nothing as `{}`.
  - A file's own top-level `x-` keys may hold anything.
- A value must be written as the kind its key takes. YAML reads an unquoted
  `true` or `False` as a boolean and `1`, `1.5e3` or `0x1F` as a number, and
  gives a key of text the text of whatever is written.
  - Where the text is free (a `description`, an `expression`, a label's
    `value`, a header, a query parameter, a body, a path, a `value_map`'s
    keys and a label's `value_map` texts), that is what was meant, so
    `value: 1`, `description: 404` and `value_map: {1: running}` need no
    quotes.
  - A key that takes a name, one of a few words, a host or a single
    character accepts text only. Such keys are a collector's, a rule's and a
    label's `name`, `metrics_prefix`, `name_escaping`, `request.type`,
    `method`, `rpc` and `descriptors`, `decoder.type`, `transform.type`, the
    error policies, a rule's `type`, `error_mode` and `time_zone`,
    `response.csv.delimiter`, `response.graphite.value` and `invalid_lines`,
    an entry of `collector_files`, `redirect_trusted_hosts`, `accept_codes`,
    `retry.codes`, the Python libraries, and a static target's `name` and
    `request.method`. A number or a boolean there is refused:
    `line 9: name is written true, which YAML reads as a boolean, not as
    text; to use that text there, quote it: "true"`.
  - A key that takes one of a few words is told the words, because quoting a
    number would not make it one of them: `line 5: type is written 1, which YAML reads as a number, not as text; write one
  of dns, graphite, grpc, http, icmp, kubernetes, ldap, localfile, ntp, redis, s3file, snmp, sql, sshexec, sshfile, tcp, tlscert`.
  - A boolean is `true` or `false`. `yes`, `no`, `on`, `off`, `y` and `n`
    were booleans in YAML 1.1 and are text now, to an editor and wherever
    the exporter takes text: a label value of `NO`, for Norway, is `NO` and
    not `false`. A key that takes a boolean therefore refuses them, quoted
    or not, where it used to read them as booleans: `line 3: enabled is
    written yes, which YAML reads as text, not as a boolean; write true`.
  - A date written without quotes, `2026-10-06`, is also text wherever text
    is taken. A number or a boolean in quotes is text, which no key of
    numbers or booleans accepts.

The last four checks look at the values YAML gives the exporter.

- With a [merge key](CONFIGURATION-FILES.md#reusing-settings-with-yaml-anchors), a key the mapping
  sets itself replaces the merged one, and in a list of merges
  (`<<: [*a, *b]`) the first that sets a key is the one read. So
  `limits: {<<: *defaults, max_metrics: 500}` loads even if the anchor's own
  `max_metrics` is `0.5`, because that value is never read there. A value
  that is read is refused, at the line where it is written.
- A key written as an alias, `*k : 7.0` with `&k max_metrics` elsewhere, is
  the key its anchor holds, as YAML reads it. Its value is read and refused
  as that key's value, and named accordingly.

Each of these would otherwise load and then fail every scrape's validation,
or be ignored, whatever the target answered.

### Two rules that are the same rule

Several rules may export one metric name, each reading its series from a
different place or giving them a different label. Two rules that are alike
in everything that determines which series a rule makes are a different
case: they are the same rule, written twice. Each produces every series the
other produces, with one name and one set of labels, and a scrape that has a
series twice fails (`validation failed: duplicate metric series "up" without labels`) on
every scrape, for as long as the configuration runs. The pair is therefore
refused when the configuration loads. The error names both rules by their
positions among the collector's rules, counted from 1, and the metric:

```text
collector "node" metrics rule 1 and rule 3 are the same rule of metric "up": alike in name, expression, items and labels, each makes every series the other makes, and a scrape that has a series twice fails, as a duplicate metric series; take one of the two out, or tell their series apart by a label, as with a static label that has another value in each
```

A `prometheus` rule without a name is identified by its pattern: `… are the
same rule of the metrics that match "^node_": …`. Each copy of a rule is
reported once, against the first.

| Of two rules | Compared | Why |
| --- | --- | --- |
| `name`, `expression`, `items` | yes, as written; `""` is the key left out | they say which series the rule makes and from what |
| `labels` | yes: the same label names, each with the same `value` or the same `expression`, in any order; a `value` as written, [placeholders](REQUESTS-PATH-PARAMETERS.md#in-label-values) and all | a series is its name and its labels |
| `value_map`, `time_format` | yes | they say which texts the rule reads a value from: of two rules that differ in one, each may read what the other cannot — a field that is `up` or a number, a time written one way or another — and a scrape gets one series |
| `scale`, `time_zone`, `description`, `required`, `error_mode` | no | they change the value or the help text of a series, or what happens when there is none, never which series it is |
| a label's `truncate`, `required` and `value_map` | no | the first two change no label's name, and a label's `value_map` is one for [all the rules of a name](METRICS.md#mapping-text-to-values-and-scaling-them) |
| `type` | no | rules of one name have [one type](#checked-when-the-configuration-loads) |

Two rules that differ only in a `scale`, a `description`, `required` or
`error_mode` are therefore the same rule, and are refused: whatever value
each gives, it is a second value for one series. To export one name from two
rules, distinguish their series by a label (a static label with a different
value in each is enough), or by reading a different `expression` or
different `items`.

Under `prometheus`, where a label reads a label of the series the rule
passes on, the order of a rule's labels is compared too when one of them
reads a label that the rule itself sets under another name, because the
order then determines the value.

The comparison is of what the rules write, not of what they mean. Two
expressions that select the same thing in different words, such as `.v` and
`(.v)`, or the `prometheus` expressions `'^up$'` and `'^(up)$'`, are two
rules to it. They load, and the scrape fails on the duplicate series as
before. A `python` collector's rules produce no series (the script does), so
two identical ones change nothing and are not refused. A JSON schema cannot
compare the items of a list in this way, so this is one of the checks that
only the exporter makes ([Editor support](#editor-support)).

### A name and a pattern that matches it

One pair of `prometheus` rules that select the same thing in different words
can be detected from the configuration alone, and is refused when it loads.
A rule without an `expression` passes on the metric that its `name` names. A
rule with an `expression` passes on every metric the expression matches.
Where the expression matches that same name, both pass the metric on:

```yaml
metrics:
  - name: up
    description: Whether the target is up.
  - expression: '.*'
```

Each rule produces every series of `up`, and a scrape that has a series
twice fails (`validation failed: duplicate metric series "up" without labels`) on every
scrape of a target that has the metric. On a target that does not have it,
the first rule produces nothing and reports the metric as missing, unless it
has `required: false`. The first rule, which is about that one metric, thus
contributes a series to no scrape that passes, so the load reports:

```text
collector "node" metrics rule 1 and rule 2 both pass on metric "up": rule 1 passes on the metric of that name, the expression ".*" of rule 2 matches that name, and their labels are alike, so each makes every series of the metric, and a scrape that has a series twice fails, as a duplicate metric series; take one of the two out, write the expression so that it does not match "up", or tell their series apart by a label, as with a static label that has another value in each
```

The expression is matched against the name as it is against a metric of the
target: compiled the same way and matched anywhere in the name, so `up`,
`'^u'`, `'(?i)^UP$'` and `'.*'` all match `up`. The pair is refused
whichever of the two rules is written first, when both of these hold:

- The rule with the expression has no `name`, and so keeps the metric's own
  name, or has that same `name`. With another name, as in
  `{name: alive, expression: '^up$'}`, it exports the metric under that
  name, and the two rules load.
- The two are alike in `labels`, in the sense of
  [two rules that are the same rule](#two-rules-that-are-the-same-rule). A
  label in one that the other does not have, or has with a different `value`
  or `expression`, distinguishes their series as far as the configuration
  can tell, and the rules load.

Nothing else that the rule with the name sets changes this, as in that
section: a `description`, a `scale`, a `type`, `required`, `error_mode` and
a label's `truncate` and `required` do not determine which series a rule
makes. With a `type` other than the metric's own, the scrape fails on a
metric of two types before it reaches the duplicate. Where its `scale` or
`type` cannot apply to the metric, or a label it requires is missing, the
rule fails on the series instead of producing it, so it produces no series
of the metric there either.

Nothing else that the rule with the expression sets keeps the pair from
being refused either, with one exception: a `type` of `histogram` or
`summary` (see below). Such settings can change what a scrape makes of the
pair, though. A rule that sets a `type`, a `scale` or a `required` label can
fail on a series instead of producing it:

- a histogram or a summary keeps its own type and takes no scale;
- a `type` of `histogram` or `summary` applies to no other metric;
- a series might not have the label.

Under `error_mode: log` or `ignore`, the rule then carries on without that
series, and the scrape passes with the one that the rule with the name
produced. What such a pair does therefore depends on the target:

| The rule with the expression sets | Each rule makes the series, and the scrape fails | That rule fails on the series, and the scrape passes | The load |
|---|---|---|---|
| `type: gauge`, `counter` or `untyped` | of a gauge, a counter or an untyped metric: on a duplicate where the type is the metric's own, on `inconsistent types` where it is not | of a histogram or a summary | refuses the pair |
| `type: histogram` or `summary` | of a metric of that type | of any other metric | takes the pair, unless the rule of the name sets that `type` too |
| `scale` | of a gauge, a counter or an untyped metric | of a histogram or a summary | refuses the pair |
| a `required` label | where the series has the label | where it has not | refuses the pair |

`{name: request_duration_seconds}` beside `{expression: '.*', scale: 0.001}`
would pass on a histogram of that name once, and fail the scrape of a target
where it is a gauge. `{name: up}` beside `{expression: '^up$', type: gauge}`
would fail every scrape of an ordinary target. Both are refused, whatever the
target has. A setting that fails on some series is not a way to keep a rule
away from a metric, because every series it does not fail on is produced
twice. The load names what the rule sets (its type, its scale, each label it
requires) instead of saying that every series is produced twice:

```text
collector "node" metrics rule 1 and rule 2 both pass on metric "request_duration_seconds": rule 1 passes on the metric of that name, the expression ".*" of rule 2 matches that name, and their labels are alike; the scale of rule 2 does not keep it from the metric, since every series of the metric that rule 2 does not fail on is made by each rule, and a scrape that has a series twice fails, as a duplicate metric series; take one of the two out, write the expression so that it does not match "request_duration_seconds", or tell their series apart by a label, as with a static label that has another value in each
```

Where one of the two rules sets a `type` that the other does not, the
message also says that the scrape fails `or, where the two rules give the
metric different types, as a metric of inconsistent types`. With
`error_mode: fail`, the rule fails the scrape wherever it fails on a series,
so no scrape of the pair passes, and the load reports it like the two rules
above. A `required` label that the rule with the name does not have is a
label that distinguishes their series, and those rules load.

**The exception** is a rule for the histograms alone, or for the summaries
alone: a rule with an expression whose `type` is `histogram` or `summary`,
under `error_mode: log` or `ignore`, is accepted beside a name it matches.
In this example that is the metric `up`, and every histogram:

```yaml
metrics:
  - name: up
  - expression: '.*'
    type: histogram
    error_mode: ignore
```

A `type` of `histogram` or `summary` applies to a metric of that type and to
no other. This rule therefore fails on, and carries on without, every gauge,
counter, untyped metric and summary. It is a rule for the histograms alone
and leaves an ordinary metric to the rule with its name. For a target with a
gauge `up`, a counter and two histograms, the scrape has `up` once and each
histogram once. With `error_mode: ignore` nothing is logged. With `log`, the
default, the scrape is the same, and the rule's failures on the metrics that
are not histograms are logged as a warning.

The pair still produces a series twice where the target's metric of that
name is itself a histogram (or a summary, under `type: summary`). Each rule
then produces it, and the scrape of that target fails with
`validation failed: duplicate metric series "up" without labels`. The type of a metric is
decided by the target, and the load cannot know it. For a name whose metric
is a histogram, write the expression so that it does not match the name, or
remove the rule with the name, because the other rule already produces that
histogram.

Only the `type` decides, whatever else that rule sets. With a `scale` or a
`required` label in addition, the pair still loads: those keep the rule from
more series, not from fewer, and a rule with `type: histogram` and a `scale`
produces no series at all, because a histogram takes no scale. The pair is
refused like the others in two cases:

- The rule with the name sets that same `type`, as in
  `{name: latency, type: histogram}` beside
  `{expression: '.*', type: histogram}`. That rule then produces the metric
  only where the other produces it too: a histogram twice, and anything else
  not at all. With a different `type` in the rule with the name (`gauge`, or
  `summary` beside `histogram`), the rules load, and no scrape has a series
  twice. For a metric of the pattern's type, the rule with the name fails,
  and the other rule produces the one series.
- The rule is under `error_mode: fail`, where it fails the scrape on the
  first metric of another type.

Nothing else is refused. Rules for which the configuration does not show
that they pass on one metric, under one name and with the same labels, load
as before, and fail the scrape that has a series twice with
`duplicate metric series`:

- two rules that both have an expression, such as `'^node_'` and
  `'^node_cpu'`, which both pass on a metric only if the target has one
  that both match;
- a rule with a name beside a rule that exports another metric under that
  name, `{name: up}` and `{name: up, expression: '^node_up$'}`, whose
  series are the same only if the two metrics have the same labels;
- rules whose labels differ as written but end up the same on a target,
  such as a static `job: api` in one rule where the target's series already
  has that label.

Each pair is reported once, with both rules named by their positions among
the collector's rules, counted from 1. Copies of a rule are reported first,
as [the same rule](#two-rules-that-are-the-same-rule), and not again here. A
schema cannot check whether one item's expression matches what another item
names, so this too is a check that only the exporter makes
([Editor support](#editor-support)).

**How mistakes are reported.** Every mistake is reported at once, not one per
run: the mistakes of every collector and every rule, and of every
[collector file](CONFIGURATION-FILES.md#collector-files), in order, one per line, each quoting the
expression it concerns:

```text
collector "a" metric "x" expression ".foo[": unexpected EOF
collector "a" metric "bad-name": "bad-name" is not a valid Prometheus metric name; use letters, digits, underscores and colons, not starting with a digit, or set the collector's name_escaping to underscores or values to export it escaped
collector "b" metric "z" regex "value=\\d+" has no capture group; the value is the capture group named value, as in '(?P<value>\d+)', or else the first, so wrap the number in one, such as 'requests=(\d+)'
```

A mistake in a collector that a [collector file](CONFIGURATION-FILES.md#collector-files) defines
names that file, as in `collector file /etc/exporter/collectors.d/payments.yaml:
collector "pay" metric "depth" expression ".queue.depth[": unexpected EOF`.
A rejected reload whose mistakes are all in one collector file is logged
with that file as its `file`. With mistakes in several files, `file` is the
configuration, and the text names each file.

After 20 mistakes, the rest are counted (`and 5 more problems`). `--dry-run`
lists every one as a separate error. A collector whose request, limits or
formats are wrong stops at its first such mistake, because the rest of its
checks depend on them.

A CSS selector that does not compile is refused when the configuration loads. The
expressions are compiled once at that point, and every scrape reuses them.

A file that cannot be read as a configuration is refused with errors
specific to the file. Each error names the line and what was expected there:

```text
line 3: unknown key "requst" in a collector; line 7: "fast" is not a duration; write one such as 500ms, 30s or 1m30s
```

The errors come in file order. On one line, as in a block written `{...}`,
they come in the order of the keys they concern: `defaults:
{bogus: 1, limits: {max_metrics: x}}` reports the unknown key first and then
the value that is not a whole number, every time the file is loaded. A block
is read to its end: `cache: {bogus: 1, ttl: fast, revalidate: maybe}` reports
all three of its problems, followed by the problems in the rest of the file.

Every unknown key is refused, including in a static target's `request`
block, because a misspelt key would otherwise be silently ignored. For the
same reason a file holds exactly one YAML document: the configuration, a
collector file and the static targets file are each refused when a second
document follows a `---`, with an error that names the line it starts on. A
leading `---`, and a final `---` or `...` followed only by comments, are
accepted.

### Editor support

[`configs/config.schema.json`](../configs/config.schema.json) is a JSON Schema of this file.
With the YAML extension for VS Code, or any editor that uses the YAML language
server, start a configuration with this line:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/eenchev/prometheus-universal-exporter/main/configs/config.schema.json
```

The editor then completes keys, shows what each one does, and flags unknown
keys and disallowed values as you type. The example configurations in
`configs/` (`config.example.yaml`, `config.otlp.example.yaml` and
`config.uptime.example.yaml`) start with that line; the ones under
`examples/` do not.

The other files have their own schemas, all in `configs/` beside the
examples and all regenerated with `make schemas` (see
[Development](DEVELOPMENT-TOOLS.md#the-configuration-schema)):

- the [static target file](STATIC-TARGETS.md), whose `discovered_targets`
  may have every kind of source:
  [`configs/static-targets.schema.json`](../configs/static-targets.schema.json), which
  `configs/static-targets.example.yaml` points editors at in the same way;
- the [target allocator](ALLOCATOR.md)'s static target file, whose
  `discovered_targets` may have every kind of source:
  [`configs/allocator-static-targets.schema.json`](../configs/allocator-static-targets.schema.json);
- the allocator's probe targets file:
  [`configs/probe-targets.schema.json`](../configs/probe-targets.schema.json);
- the [collector file](CONFIGURATION-FILES.md#collector-files).

`prometheus-universal-exporter --config.schema` prints the schema of the
binary you are running. Its `request.type` values are the request types that
binary was built with.

**Letter case.** A key that takes one of a few words takes them as the schema
writes them, and the exporter refuses any other spelling, as the schema
does:

- `request.type: http`, `transform.type: jq`, `decoder.type`, the
  `error_handling` policies and a rule's `error_mode` (`log`, not `LOG`),
  `request.pagination.type`, `request.descriptors`, and
  `response.graphite`'s `value` and `invalid_lines` are in lower case and
  without surrounding blanks.
- `request.method` is in upper case or lower case, `GET` or `get`.
- The keys whose values are matched in any case where they are used
  (`request.driver`, `request.record_type`, header names, `allowed_schemes`
  and gRPC status codes) take any case in the schema too.

**What only the exporter checks.** The schema is not the final check. Startup
validation also checks what a schema cannot:

- that an expression compiles;
- that a duration of several parts, such as `script_timeout: 400us400us`, is
  not under its key's minimum (a schema reads the digits of a one-part
  duration but cannot add up parts);
- that `failure_backoff.max` is not shorter than `initial`;
- that a duration is not too long to be represented;
- that a [size](CONFIGURATION-FILES.md#sizes) is under 2^63 bytes;
- that any other whole number, such as `limits.max_metrics`, fits an int64,
  from -2^63 to 2^63 - 1;
- that a collector given one of `tls.cert_file` and `tls.key_file` by its
  file's [defaults](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file) is given the
  other too;
- that two `request.headers` names are not the same header in different
  case;
- that no two rules of a collector are
  [the same rule](#two-rules-that-are-the-same-rule), or a `prometheus`
  [name and a pattern that matches it](#a-name-and-a-pattern-that-matches-it),
  because a schema cannot compare the items of a list by some of their keys.

**What the schema refuses too.** Where a schema can tell, it refuses what the
exporter refuses:

- a `response.csv.delimiter` of more than one character;
- a size with a fraction and no unit;
- a block that sets keys beside a missing `enabled`;
- a `value_map` key that is empty or has surrounding blanks;
- a label's `expression` of only blanks; an entry of `transform.include` or
  `transform.exclude` that is empty or only blanks; a `prometheus` rule's
  `expression` of only blanks;
- a `value` on a label of a `python` rule, and such a label without
  `truncate: true`; a `python` rule's `type`, `description`, `required` and
  `error_mode`;
- a `required` label whose `value_map` maps a value to `""`;
- a rule without a `name` under any transform except `prometheus`;
- a rule's or a label's `name` that is not a classic name, in a collector
  whose `name_escaping` is not `underscores` or `values`;
- a `grpc` collector that calls a service other than
  `grpc.health.v1.Health` without `descriptors`;
- a `request.headers` name (a collector's or a static target's), or an
  `otlp.headers` name in a block that is switched on, that is not a header
  name or is `Accept-Encoding`;
- a `request.query` name that is empty or contains a control character;
- a `forward_headers` entry that is not a header name or is one that is
  [never forwarded](AUTHENTICATION.md);
- a duration or a size under its key's minimum, written as a number or as
  text of one number and a unit, such as `limits.script_timeout: 500us`,
  `limits.max_script_memory: 16MiB`, `max_response_bytes: 1kB`,
  `otlp.interval: 500ms` in a block that is switched on, a static target
  file's `interval: 0.5s` and `failure_backoff.initial: 0s`;
- a `tls` block with a client certificate and no key, or a key and no
  certificate, except for the file a collector takes from its file's
  `defaults`;
- a request with two credentials, such as `bearer_token` beside
  `bearer_token_file`, or `basic_auth` beside a bearer token; a
  `basic_auth_file` without both its files;
- a `pagination` key that belongs to another way of paging, such as `next`
  beside `type: page`;
- a `grpc` collector's `protoset_file`, `proto_files` or
  `proto_import_paths` beside another source of `descriptors`, or that
  source without its files;
- a `python` transform without a `script`;
- a negative duration, such as `timeout: -5s`, which no key accepts.

**Durations.** A duration is written as Go writes one (`500ms`, `1h30m`,
`1.5s`), for the schemas as for the exporter.

- A `+` may lead it, and a `-` only a zero (`-0s`). Anything written
  negative is negative however small: `-0.4ns`, which rounds to zero, is
  refused by both, as `-1ns` is.
- Only an `otlp` block with `enabled: false`, which is left unchecked,
  accepts a negative duration, for both. "Unchecked" applies to the whole
  block. Switched off, it may hold an endpoint that is not a URL, and also:
  - a `compression` other than `gzip` or `none`, a `metric_names` other than
    `prometheus` or `otel`, and a `scope` without a name;
  - a negative `max_pending_points`, `unready_after_failures` or
    `batch_max_size`, and an `unready_after_failures` over 1000;
  - a `retry_jitter` outside 0 to 1;
  - a `batch_max_bytes` under its minimum.

  Only a value that is not of its key's type at all (text for a number, a
  list for text) is refused there.
- The longest duration is 2^63 - 1 nanoseconds, about 292 years
  (`2562047h47m16.854775807s`). A longer one, such as `2562048h`, is well
  formed, so the schemas accept it, and the exporter refuses it as not a
  duration.
- A duration of zero is written `0s` or `0`. An unquoted `0` is a number to
  YAML, which the exporter reads as the duration it spells, also with a sign
  (`+0`, `-0`), and the schemas accept the number 0 beside the text. No
  other number is a duration, for either: `timeout: 30` lacks its unit and
  is refused, not read as 30 of some unit.
- A schema receives the number, not how it was written. A zero written
  another way (`0.0`, `00`, `0x0`) therefore passes the schemas as the 0 it
  is, while the exporter, which reads what is written, refuses it as not a
  duration.

These two cases, a duration too long to be represented and a zero that is a
number but is not written `0`, are the only differences between the schemas
and the exporter in how a duration is written.

**Whole numbers.** A whole number, such as `limits.max_metrics: 1e3` or
`retry.attempts: 2.0`, may be written with a point or an exponent. A schema
receives the number, and the exporter reads it by its digits, so
`9007199254740993.0` is that number and not the one a floating-point number
rounds it to.

- The exporter refuses a number beyond what an int64 holds, such as `1e19`,
  which a schema accepts. The error names the key, the number and the range.
- It also refuses one beyond what a floating-point number holds, such as
  `1e400`. The YAML reader the exporter uses takes that for text, while an
  editor, reading YAML 1.2, takes it for a number.
- The exporter refuses a fraction however small, although a schema, which
  receives the floating-point number, takes `1.00000000000000000001` for 1.

**Statuses.** An entry of `request.accept_status`, and one of
`request.retry.statuses`, is a status written as a number or as text.

- A number is the status it equals however it is written (`503.0`, `5.03e2`,
  `0x1F7`, `0o767`, `+503` and `0503` are all 503), for both.
- Text is text: a status's three digits, or a class such as `2xx` or `5XX`,
  as the schemas' pattern has it. `"503.0"`, `"0503"`, `"+503"` and
  `" 503 "` are refused by both, and the exporter's error names the form an
  entry takes.
- The few additional spellings the exporter's reader takes for a number,
  including `5_03` and `0b111110111`, are 503 to the exporter, and text that
  is not a status to an editor, which reads YAML 1.2.

**Empty strings.** An optional key written as the empty string counts as
omitted, for the exporter and the schemas alike.

- Where the key takes one of a set of values or text of a pattern, `""`
  gives its default:
  - `decoder.type: ""` is `auto`, `name_escaping: ""` is `fail`, and
    `request.method: ""` is `GET`;
  - an error policy or a rule's `error_mode` written `""` is its default;
  - a rule's `type: ""` is `gauge` or, under a `prometheus` transform, the
    type of the series that it passes through;
  - `otlp.compression: ""` is `gzip`, and `otlp.metric_names: ""` is
    `prometheus`;
  - `metrics_prefix: ""`, `response.graphite.value: ""`,
    `response.graphite.invalid_lines: ""`, and a static target's `name: ""`
    and `request.method: ""` count as those keys omitted.
- A key that belongs to another request type, such as `rpc`, `descriptors`
  or `method`, is omitted when it is written `""`, and so is not counted in
  what that type refuses.
- A rule about a key depends on whether the key is written. A label has a
  `value` or an `expression`, and the one written `""` is the one it does
  not have. A `prometheus` rule has a `name` or an `expression`, and one
  written `""` is one it does not have.
- Blanks are not the empty string. A key written as only blanks, such as
  `" "`, is text like any other, which the key accepts or refuses as it does
  its other values. A label's `value` of blanks is a constant of blanks. Its
  `expression` of blanks is refused, as are an entry of blanks in
  `transform.include` or `transform.exclude` and a `prometheus` rule's
  `expression` of blanks.
- A required key written `""` is as missing as one left out, and is refused
  by both: `transform.type`, `request.type`, a collector's `name`, a label's
  `name`, a rule's `name` under the transforms that need one, a `grpc`
  collector's `rpc`, a `localfile` collector's `root` and a static target's
  `collector`.
- A value that is not text has no empty form. `""` is not a duration and not
  a size, and both refuse it. Both also refuse an empty entry of
  `collector_files`, `request.accept_status`, `request.retry.statuses`,
  `request.allowed_targets`, `request.denied_targets`,
  `request.redirect_trusted_hosts`, `transform.include`,
  `transform.exclude` and the Python libraries, and an empty key of a
  `value_map`, of `request.metadata` and of a static target's `params` and
  `labels`.

**Values without a value, and kinds of value.**

- A key written with no value at all (nothing after its colon, `null` or
  `~`) is a different case, and no key accepts it. To a schema it is none of
  the types the key takes. The exporter refuses it at every key, every entry
  of a list and every value of a mapping, with an error that names the line,
  so that an editor and the exporter flag the same key.
- A key takes the kinds of value that its schema says, for the exporter too.
  - Free text accepts a number and a boolean as the text that they spell
    (`value: 1`, `description: 404`).
  - A key that the schemas restrict to allowed values or a pattern (a name,
    one of a few words, a host) accepts text only. The exporter refuses a
    number or a boolean there and says to quote it.
  - A boolean is `true` or `false`. The exporter refuses `yes` and `on`.
- A rule's and a label's `name` are text under every `name_escaping`. A name
  that is a number, which `underscores` and `values` allow, is written in
  quotes: `name: "404"`.
- An editor reads the file as YAML 1.2, and the exporter's reader takes a
  few more spellings for a number, including `1_000` and `0b101`. At a key
  that accepts text only, the exporter refuses those as numbers too. That is
  the only difference between the two there.

A static target has no HTTP response to carry an error. For a static target,
`fail` means the scrape serves nothing except `http_exporter_target_up` at
0, and `log` and `ignore` serve what could be extracted.

Every transform may define `transform.pre_script`. It runs once per scrape,
after decoding and before metric extraction. The script receives the decoded
value as `data` and may mutate it, or replace it by assigning to `data`.

- HTML and XML pre-scripts receive the raw document text, which is parsed
  again after the script, so they must leave a string. A dict or a list
  fails the scrape, with an error that names what the script left.
- A `prometheus` transform's pre-script receives the series as
  `{"metrics": [...]}` and must leave them in that form, which is read back
  into series for the rules; see
  [Python](PYTHON.md#reshaping-a-response-instead-of-writing-a-python-transform).
- Python transforms emit metrics with the `metric(...)` API.

A pre-script **must** leave its result in `data`, because that is the
variable the exporter reads back. A script that computes a value under
another name discards it: the transform then runs against the untouched
response, and the collector appears to extract badly instead of being
misconfigured. The exporter therefore refuses to start when a pre-script
never produces `data`, with an error that names the collector, and rejects
such a configuration on reload, leaving the previous one active.

All of these count as producing `data`: replacing it, mutating it by key or
attribute, augmenting it, binding it as a loop or `with` target or with `:=`
(`(data := ...)`), deleting from it (`del data["noise"]`), and calling a
method that mutates it. So does changing a part of `data` under another
name, as the usual clean-up of rows does, and passing `data` to a function
defined in the script:

```python
for row in data["rows"]:
    row["cpu"] = float(row["cpu"].rstrip("%"))    # row is a part of data

def clean(rows):
    rows.sort(key=lambda row: row["name"])
clean(data["rows"])
```

A copy under another name is not `data`: `rows = list(data["rows"])` and
`other = dict(data)` are new objects, and a script that changes only those
is refused.

Reading `data` does not count, however much of it the script reads. A method
call counts only when the method mutates: `data.update(...)` and
`data["rates"].append(...)` produce `data`, while `data.items()`,
`data.get(...)` and `data.copy()` are reads. This matters because the
mistake usually looks like real work: a script that walks `data` thoroughly
and assigns the result to a different name:

```yaml
transform:
  pre_script: |
    import json
    data = json.loads(response.text)["payload"]   # produces data

    # result = json.loads(...)  would be rejected at startup: nothing reaches
    # the transform, because the exporter only reads back `data`.

    # So would this, despite reading data three times — it never produces it:
    #   reshaped = {
    #       "base": data["base"],
    #       "rates": [r for r in sorted(data["rates"].items())],
    #   }
```

The same startup check compiles every configured script, so a Python syntax
error in a pre-script or a `python` transform script is reported before the
exporter serves traffic, not at the first scrape. All faults are listed in
one message. A `python` transform emits through `metric(...)` and is not
required to produce `data`.

The check needs the interpreter from `--python.path`, so a configuration
that contains any Python fails to start if that interpreter is unusable. A
configuration with no Python scripts never invokes one. The interpreter is
started once per check (at startup, for `--dry-run` and at each reload),
whatever it finds and however many [collector files](CONFIGURATION-FILES.md#collector-files) the
configuration reads.
