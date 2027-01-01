<h1 align="center">Prometheus Universal Exporter <img src="docs/logo.svg" alt="" width="44" align="top"></h1>

<p align="center">
  <a href="https://github.com/eenchev/prometheus-universal-exporter/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/eenchev/prometheus-universal-exporter/ci.yml?branch=main&label=CI&logo=github"></a>
  <a href="https://github.com/eenchev/prometheus-universal-exporter/releases"><img alt="Exporter release" src="https://img.shields.io/github/v/release/eenchev/prometheus-universal-exporter?filter=exporter%2F*&label=exporter&color=fe7d37"></a>
  <a href="https://github.com/eenchev/prometheus-universal-exporter/releases"><img alt="Chart release" src="https://img.shields.io/github/v/release/eenchev/prometheus-universal-exporter?filter=chart%2F*&label=chart&color=fe7d37&logo=helm&logoColor=white"></a>
  <a href="go.mod"><img alt="Go" src="https://img.shields.io/github/go-mod/go-version/eenchev/prometheus-universal-exporter?logo=go&logoColor=white"></a>
  <a href="https://artifacthub.io/packages/search?repo=prometheus-universal-exporter"><img alt="Artifact Hub" src="https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/prometheus-universal-exporter"></a>
  <a href="https://pue.interesting.services"><img alt="Demo" src="https://img.shields.io/badge/demo-live-f5b83d"></a>
  <a href="LICENSE"><img alt="License" src="https://img.shields.io/badge/license-Apache--2.0-blue"></a>
</p>

<h3 align="center">Turn almost any source into a Prometheus target, without writing an exporter for it.</h3>

![Prometheus Universal Exporter showcase: an API that answers JSON, the collector that reads it, a debug run with its series, timeline and chained requests, values picked from an answer, the list of collectors, and the Target Allocator](docs/showcase.gif)

<p align="center"><b>Preview the optional UI in the <a href="https://pue.interesting.services">live demo</a>.</b></p>

A **collector** describes how to query a source, parse the answer and turn it into metrics. It's all configuration: a new metric needs no code, no rebuild and no redeploy.

List **static targets** in the configuration, with optional OTLP export, or let Prometheus scrape targets on demand through HTTP probes.

For many targets, run several **exporters** with the **Target Allocator**. It spreads the targets across them and reassigns them when an exporter goes down. It can run as several replicas too, so there is no single point of failure.

**What it can read** (opt-in types are added [at build time](docs/CONFIGURATION.md#choosing-request-types-at-build-time)):

| | Default build | Opt-in build |
| --- | --- | --- |
| **Web and APIs** | HTTP APIs answering JSON, NDJSON, server-sent events, YAML, TOML, INI, XML, CSV, HTML, logfmt, plain text, InfluxDB line protocol, protobuf or Prometheus exposition; gRPC services; Graphite servers; Kubernetes objects of any kind | WebSocket endpoints; JVM MBeans (JMX, through Jolokia); Google Cloud Monitoring metrics |
| **Files** | Local files, such as the `.prom` files of batch jobs; files on another host over SSH; objects in Amazon S3 or an S3-compatible store | Files on an FTP server |
| **Data stores** | SQL databases such as MySQL, PostgreSQL and SQL Server; Redis and Valkey; LDAP directories such as OpenLDAP and Active Directory | MongoDB |
| **Network checks** | Services that answer a line over TCP or UDP, such as memcached, ZooKeeper and HAProxy; open ports; ping (ICMP); DNS records; TLS certificates and their expiry; NTP clocks; SNMP agents (v1, v2c, v3) | Mail servers (SMTP), mailboxes (IMAP, POP3), RADIUS logins, domain registrations (WHOIS), SIP servers, chronyd's clock tracking |
| **Hosts** | Commands run on another host over SSH | Server hardware sensors (IPMI) |
| **Messaging and devices** | | MQTT topics, AMQP queues, NATS with JetStream, Kafka consumer lag, Modbus TCP devices, Modbus RTU devices on RS-485, BACnet building controllers, OPC UA servers, inverters through their Solarman loggers, network devices over gNMI |

## Try it

From a checkout, with Go installed, run one of the examples in [`examples/`](examples/):

```sh
make run EXAMPLE=open-meteo PORT=9115
```

It builds `bin/prometheus-universal-exporter` and runs it on 127.0.0.1:9115.
Open <http://127.0.0.1:9115/> for the landing page, and
<http://127.0.0.1:9115/static-targets/status> for the latest scrapes and
probes. `make run` alone lists the examples; `make build` builds into `bin/`.

## How it works

Targets are not written into the configuration. Prometheus discovers the
real service and passes it to the exporter as `target`. The `collector`
parameter selects the server-side configuration that reads it:

```text
/probe?target=http%3A%2F%2Flegacy.example%3A8080&collector=legacy_text
```

One exporter therefore serves many services and many response formats, and
one collector works for every target that answers the same way.

For a fixed list of targets, use [static targets](docs/STATIC-TARGETS.md) instead. The exporter scrapes them on their own intervals and serves all results on one endpoint, `/static-targets`, which Prometheus scrapes like any other exporter. The results can also be exported over OTLP.

## Quick start

Describe a collector:

```yaml
collectors:
  - name: app_json
    metrics_prefix: myapp   # optional; exports myapp_application_requests_total
    request:
      type: http
      path: /status
    transform:
      type: jq
    metrics:
      - name: application_requests_total
        description: Total application requests
        type: counter
        expression: .requests
```

- [`metrics_prefix`](docs/METRICS.md#prefixing-a-collectors-metrics)
  is optional and is put, with `_`, in front of every metric's name.
- For a list of servers, rows or components, give a metric `items`
  ([Metrics per item](docs/METRICS.md#metrics-per-item)); a paged API
  is read into one answer ([Pagination](docs/REQUESTS-PAGINATION.md#pagination)).
- Collectors can live in separate files, such as one per team
  ([Collector files](docs/CONFIGURATION-FILES.md#collector-files)); their names
  must be unique across all files.

To have your editor check the file as you type, start it with this line:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/eenchev/prometheus-universal-exporter/main/configs/config.schema.json
```

The YAML language server then completes keys and flags mistakes against
[`configs/config.schema.json`](configs/config.schema.json). A typo in an
expression stops the exporter at startup, naming the collector and metric.

Run the exporter and probe a target through it:

```sh
go run . --config.file=configs/config.example.yaml
curl 'http://localhost:8080/probe?target=http://127.0.0.1:9000&collector=app_json'
```

The answer is ordinary Prometheus exposition. `configs/config.example.yaml`
is a complete working configuration; more examples are under `examples/` and
in [Configuration](docs/CONFIGURATION.md).

Or run the published image:

```sh
docker run -p 8080:8080 \
  -v "$PWD/config.yaml:/etc/prometheus-universal-exporter/config.yaml:ro" \
  ghcr.io/eenchev/prometheus-universal-exporter:latest
```

## Install with Helm

The chart is published to GitHub Container Registry as a public OCI artifact, so no registry login is needed. The chart does not install the Prometheus Operator CRDs.

```sh
helm install exporter \
  oci://ghcr.io/eenchev/charts/prometheus-universal-exporter \
  --version 2.28.0 \
  --set-file 'config.data.config\.yaml=configs/config.example.yaml'
```

Without `--version`, Helm installs the newest published chart. Pin the version for anything you deploy more than once. To install from a checkout instead:

```sh
helm install exporter charts/prometheus-universal-exporter \
  --set-file 'config.data.config\.yaml=configs/config.example.yaml'
```

The chart creates the Deployment, the Service, the ConfigMap and, on request, `ServiceMonitor` or `PodMonitor` resources with the relabeling the probe pattern needs. With `allocator.enabled` it also runs the [target allocator](docs/ALLOCATOR.md), which distributes the targets across exporter replicas so collection scales horizontally. See the [chart README](charts/prometheus-universal-exporter/README.md) for its values.

## Endpoints and flags

- `/probe` scrapes a target through a collector; `/static-targets` serves the latest results of the static targets, and `/self-metrics` the exporter's own metrics.
- `/` is a landing page, `/collectors` probes a target from the browser, and `/health` and `/ready` are for Kubernetes. `/-/reload` is served only with `--web.enable-lifecycle`, and the debug tools of `/collectors` only with `web.ui.debug`. [`web.ui`](docs/ENDPOINTS.md#switching-the-pages-on-and-off) in the configuration switches the pages and the debug tools, also in a running exporter.

See [Endpoints](docs/ENDPOINTS.md) for each endpoint's parameters and
answers, and [Command-line flags](docs/FLAGS.md) for every flag.

## Documentation

New here? [Getting started](docs/GETTING-STARTED.md) takes you from nothing to Prometheus scraping your first metric in about 15 minutes. [How do I…](docs/HOW-DO-I.md) finds the page for a task, and [Which request type?](docs/CONFIGURATION.md#which-request-type) has a table of what each request type is for.

- [Configuration](docs/CONFIGURATION.md) — collectors, request types, collector files and environment variables (its part: [anchors, collector files, defaults, the environment, sizes, the target allocator and related pages](docs/CONFIGURATION-FILES.md)), with [decoding responses](docs/DECODERS.md), [writing metrics](docs/METRICS.md), [failed probes](docs/FAILURES.md), [running the exporter](docs/RUNNING.md) (caching, reloads, readiness) and [debugging collectors](docs/DEBUGGING.md).
- [Endpoints](docs/ENDPOINTS.md) and [command-line flags](docs/FLAGS.md) — every endpoint's parameters and responses, and every flag.
- [Target requests](docs/REQUESTS.md) — the request URL and `Host` header, redirects, HTTP/2, retries, accepted statuses, timings, pagination, restricting targets, TLS, proxies, per-scrape overrides, and [dates and times](docs/REQUESTS-PATH-PARAMETERS.md#dates-and-times) in a request. Its parts: [path parameters](docs/REQUESTS-PATH-PARAMETERS.md), [redirects and connections](docs/REQUESTS-CONNECTIONS.md), [retries and uptime probes](docs/REQUESTS-RETRIES.md), [pagination, chains, rate limits and TLS](docs/REQUESTS-PAGINATION.md).
- [Uptime probes](docs/REQUESTS-RETRIES.md#uptime-probes) — availability, status, request phases, redirects and certificate expiry of HTTP and HTTPS sites from one collector, as blackbox_exporter's `http` prober reports them. See [`configs/config.uptime.example.yaml`](configs/config.uptime.example.yaml).
- [Local files](docs/LOCALFILE.md) — the `localfile` request type: metrics and status files on disk, one file or a whole directory.
- [Graphite](docs/GRAPHITE.md) and [Google Cloud Monitoring](docs/GCPMONITORING.md) — the `graphite` request type: series from a Graphite render API, or carbon lines from a file; and the `gcpmonitoring` one, in a build that asks for it: Cloud Monitoring's metrics by prefix, of a project or of every project a scoping project monitors, with server-side aggregation, in stackdriver_exporter's names if asked.
- [gRPC](docs/GRPC.md) — the `grpc` request type: a unary or server-streaming method called with a JSON message, with message types from server reflection, a descriptor set or `.proto` files.
- [Files](docs/SSHFILE.md) and [commands](docs/SSHEXEC.md) over SSH — the `sshfile` request type: files on another host read over SFTP, one file or a whole directory, with the host key always verified; and the `sshexec` one: one fixed command, such as `df`, run on another host, with its output passed to any transform.
- [Objects in S3](docs/S3FILE.md) — the `s3file` request type: objects in Amazon S3, MinIO, Ceph, R2 or GCS read as files, one object or every match under a prefix.
- [Databases over SQL](docs/SQL.md) — the `sql` request type: read-only statements on PostgreSQL, MySQL, SQL Server and, in builds that ask for them, Oracle, ClickHouse, Snowflake or Vertica.
- [Redis and Valkey](docs/REDIS.md) and [MongoDB](docs/MONGODB.md) — the `redis` request type: a server's INFO and the replies of read-only commands, over plaintext or TLS, directly or through Sentinel; and the `mongodb` one, in a build that asks for it: a server's serverStatus, its replica set's status, each database's dbStats and each collection's storage stats, as mongodb_exporter reports them.
- [Text protocols over TCP](docs/TCP.md) — the `tcp` request type: a line, a conversation or binary bytes sent over TCP, TLS, a Unix socket or UDP, with the answer passed to any transform; or a check of whether ports accept a connection.
- [LDAP directories](docs/LDAP.md) — the `ldap` request type: searches of a directory such as OpenLDAP or Active Directory, returning entries or their count, over plaintext, StartTLS or LDAPS.
- [DNS](docs/DNS.md) — the `dns` request type: the records of a name with their TTLs and the response code, from the system's resolvers or a named server, over UDP, TCP or TLS.
- [TLS certificates](docs/TLSCERT.md) — the `tlscert` request type: the certificates a server presents, directly or after STARTTLS, with their names, issuers and expiry, and whether the chain verifies.
- [NTP](docs/NTP.md) and [chrony](docs/CHRONY.md) — the `ntp` request type: the clock offset, delay, jitter and stratum of one NTP server, or several compared; and the `chrony` one, in a build that asks for it: chronyd's tracking, sources, source statistics and server statistics, as chronyc and chrony_exporter report them, over its command port or Unix socket.
- [Ping over ICMP](docs/ICMP.md) — the `icmp` request type: echo requests on an unprivileged socket, with the number of replies and their round-trip times.
- [SNMP agents](docs/SNMP.md) and [gNMI](docs/GNMI.md) — the `snmp` request type: objects and tables read from an agent by numeric OID, over v1, v2c or v3 with authentication and encryption; and the `gnmi` one, in a build that asks for it: the state of a router or switch read with gNMI's Get, such as its interfaces' counters, flattened into leaves with their paths and keys, in JSON_IETF, JSON, PROTO or ASCII.
- [Kubernetes objects](docs/KUBERNETES.md) — the `kubernetes` request type: the objects of any resource, built in or custom, listed from the API server for kube-state-metrics-style metrics, and the kubelets' pod statistics.
- [SMTP](docs/SMTP.md) — the `smtp` request type, in a build that asks for it: a mail server's greeting, extensions, STARTTLS, login and answers to MAIL FROM and RCPT TO, with nothing sent.
- [IMAP](docs/IMAP.md) and [POP3](docs/POP3.md) — the `imap` and `pop3` request types, in a build that asks for them, with no message fetched: message counts, unread counts, sizes and quota of a mail account's mailboxes, and search matches; and the number and size of the messages in a mailbox.
- [Modbus](docs/MODBUS.md), [Modbus RTU](docs/MODBUSRTU.md), [Solarman V5](docs/SOLARMANV5.md), [BACnet](docs/BACNET.md) and [OPC UA](docs/OPCUA.md) — the `modbus`, `modbusrtu`, `solarmanv5`, `bacnet` and `opcua` request types, in a build that asks for them: registers, coils and discrete inputs of a PLC, an inverter or a meter over Modbus TCP, or on an RS-485 line through a serial port, an RTU-over-TCP gateway or an inverter's Solarman Wi-Fi logger; properties of a building's controllers over BACnet/IP, MS/TP devices behind a router too; and the values of an OPC UA server's nodes, over a channel of policy None or Basic256Sha256.
- [IPMI](docs/IPMI.md) and [JMX](docs/JMX.md) — the `ipmi` and `jmx` request types, in a build that asks for them: a server's BMC over IPMI 2.0 on the LAN, its sensors with their values and states, chassis power and faults, event log fill and DCMI power draw, as ipmi_exporter reports them; and a JVM's MBeans through its Jolokia agent, as a document of their attributes or in jmx_exporter's names.
- [MQTT](docs/MQTT.md) — the `mqtt` request type, in a build that asks for it: the retained messages of subscribed topics, and messages published within a window.
- [WebSocket](docs/WEBSOCKET.md) — the `websocket` request type, in a build that asks for it: an optional message sent to an endpoint, with the answer passed to any transform.
- [Files over FTP](docs/FTP.md) — the `ftp` request type, in a build that asks for it: one file from an FTP server, over plaintext, explicit TLS or FTPS.
- [RADIUS](docs/RADIUS.md) — the `radius` request type, in a build that asks for it: a login with PAP or CHAP against a RADIUS server, or a status check, with the reply and its timing.
- [WHOIS](docs/WHOIS.md) — the `whois` request type, in a build that asks for it: a domain's expiry date, registrar, status and name servers from its registry.
- [SIP](docs/SIP.md) — the `sip` request type, in a build that asks for it: an OPTIONS request over UDP, TCP or TLS, with the response status and timing, and optional Digest authentication.
- [AMQP](docs/AMQP.md), [NATS](docs/NATS.md) and [Kafka](docs/KAFKA.md) — the `amqp`, `nats` and `kafka` request types, in a build that asks for them: the ready messages and consumers of each queue of an AMQP 0-9-1 broker such as RabbitMQ; a NATS server's INFO, PING round trip and JetStream streams and consumers; and a Kafka cluster's brokers, topics, partitions and offsets, and its consumer groups' members and lag, as kafka_exporter reports them, with lag in seconds, disk use and topics' settings, and Amazon MSK's IAM login.
- [Authentication](docs/AUTHENTICATION.md) — credentials for the target, logins, signed requests, credentials read from a secret store (HashiCorp Vault, Google Cloud Secret Manager, AWS Secrets Manager), and credentials for the exporter itself.
- [Prometheus Operator](docs/PROMETHEUS-OPERATOR.md) — ServiceMonitor and PodMonitor.
- [Helm chart](charts/prometheus-universal-exporter/README.md) — every chart value.
- [Python](docs/PYTHON.md) — the transform and pre-script API.
- [Self-metrics](docs/SELF-METRICS.md) — what the exporter and the Target Allocator report about themselves, and the [Grafana dashboards](dashboards/README.md) that show it.
- [Static targets](docs/STATIC-TARGETS.md) — targets the exporter scrapes on their own intervals and serves on one endpoint, written out or found by DNS, or made by [discovery rules](docs/DISCOVERY-RULES.md) of what observers find, in a build that asks for them.
- [Target allocator](docs/ALLOCATOR.md) — `pue-allocator`, which serves exporter replicas their configuration and their share of the static targets, and serves Prometheus the probe targets already assigned to a replica; its page has the [results over many exporters](docs/ALLOCATOR-RESULTS.md) and which one reads a metric.
- [OTLP](docs/OTLP.md) and [logging](docs/LOGGING.md) — OTLP export, its retries and compression, and the log format.
- [Security](docs/SECURITY.md) and [accessibility](docs/ACCESSIBILITY.md) — what protects the endpoints, the credentials and the machine; and how the pages work with the keyboard, screen readers and both themes.
- [Exporter specification](docs/SPECIFICATION-EXPORTER.md) — the implementation specification for the exporter; each request type's is the *Specification* section of its page. Its parts: [decoders](docs/SPECIFICATION-EXPORTER-DECODERS.md), [transforms](docs/SPECIFICATION-EXPORTER-TRANSFORMS.md), [errors, limits and self-metrics](docs/SPECIFICATION-EXPORTER-METRICS.md), [operations](docs/SPECIFICATION-EXPORTER-OPERATIONS.md), [the project](docs/SPECIFICATION-EXPORTER-PROJECT.md), [OTLP](docs/SPECIFICATION-EXPORTER-OTLP.md), [authentication](docs/SPECIFICATION-EXPORTER-AUTHENTICATION.md), [request overrides](docs/SPECIFICATION-EXPORTER-REQUEST-OVERRIDES.md), [releases](docs/SPECIFICATION-EXPORTER-RELEASES.md), [caching](docs/SPECIFICATION-EXPORTER-CACHING.md), [static targets](docs/SPECIFICATION-EXPORTER-STATIC-TARGETS.md), [redirects](docs/SPECIFICATION-EXPORTER-REDIRECTS.md), [environment variables](docs/SPECIFICATION-EXPORTER-ENVIRONMENT.md), [dependency updates](docs/SPECIFICATION-EXPORTER-DEPENDENCY-UPDATES.md), [debugging](docs/SPECIFICATION-EXPORTER-DEBUGGING.md).
- [Chart specification](docs/SPECIFICATION-CHART.md) — the implementation specification for the Helm chart. Its parts: [values](docs/SPECIFICATION-CHART-VALUES.md), [validation and tests](docs/SPECIFICATION-CHART-TESTS.md), [deployment controls](docs/SPECIFICATION-CHART-CONTROLS.md).

For contributors: [development](docs/DEVELOPMENT.md) (its parts: [the tests](docs/DEVELOPMENT-TESTS.md), [schemas, speed and the toolchain](docs/DEVELOPMENT-TOOLS.md)), [dependencies](docs/DEPENDENCIES.md), [releasing](docs/RELEASING.md) and [the demo](docs/DEMO.md).

## License

See [LICENSE](LICENSE).
