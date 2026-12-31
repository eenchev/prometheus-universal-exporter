# OPC UA

The `opcua` request type reads the values of nodes of an OPC UA server: a
PLC's, a machine's, a SCADA system's or a historian's. It opens a secure
channel of policy None or Basic256Sha256, logs in anonymously or with a
user name, reads every node's value, with one Read when the server takes as many
nodes, and hands them to the transforms as a JSON document.

It only reads: no service that writes, calls a method or subscribes is in
the code.

The type is opt-in: the default build and the published image leave it out
(see [Building with opcua](#building-with-opcua)).

## Building with opcua

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=opcua              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=opcua -t exporter:opcua .
go build -tags "$(sh tools/request-type-tags.sh '' '' opcua)" .
```

The build tag is `request_type_opcua`. A build without the type refuses a
configuration with an `opcua` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it.
The type uses only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: mill
    request:
      type: opcua
      security_policy: Basic256Sha256
      tls:
        cert_file: /etc/exporter/opcua.crt
        key_file: /etc/exporter/opcua.key
        ca_file: /etc/exporter/mill-server.crt
      username: monitor
      password_file: /etc/exporter/opcua-password
      nodes:
        - name: spindle_rpm
          node_id: ns=2;s=Mill1/Spindle/Speed
        - name: running
          node_id: ns=2;s=Mill1/Running
    transform:
      type: jq
    metrics:
      - name: mill_spindle_rpm
        expression: .spindle_rpm
      - name: mill_running
        expression: .running
```

```text
/probe?collector=mill&target=opc.tcp://mill1.plant:4840
```

```json
{"errors": [], "running": true, "spindle_rpm": 1200.5}
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `opcua`. |
| `nodes` | — | **Required.** Up to 1000 [nodes](#nodes). |
| `security_policy` | `None` | `None` or `Basic256Sha256`; see [Security](#security). |
| `security_mode` | `None`, `SignAndEncrypt` with Basic256Sha256 | `Sign` or `SignAndEncrypt` with Basic256Sha256. |
| `tls` | — | `cert_file` and `key_file`, the exporter's application certificate, with Basic256Sha256; `ca_file`, the server's certificate or its CA; `insecure_skip_verify`, any server's certificate. |
| `username`, `password_file` | — | A user name login; both or neither, which logs in anonymously. |
| `retry` | — | A connection that could not be made is made again. |
| `keep_connection` | `false` | Keep the connection between scrapes: see [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections). |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `connections.max_per_target` | `0` | With `keep_connection`, the most connections open to one target at once; a scrape beyond waits for one within its deadline. `0` is no limit. |
| `connections.max_idle_per_target` | `8` | With `keep_connection`, how many connections to one target stay open between scrapes. `0` keeps none. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |

A probe takes `timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). The decoder is
`json`; use `jq`, `yq` or `python`.

## Nodes

| Key | Default | Notes |
| --- | --- | --- |
| `name` | — | **Required.** Letters, digits and `_`, not `errors`, unique among the collector's nodes. |
| `node_id` | — | **Required.** The node's ID as OPC UA writes it: `[ns=<namespace>;]i=<number>`, `s=<string>`, `g=<guid>` or `b=<base64>`, such as `ns=2;s=Mill1/Spindle/Speed` or `i=2258`, the server's current time. |

Each node's Value is read. A value is a number, `true` or `false`, text (a
date and time in RFC 3339, a byte string in base64, a node ID as above, a
localized text's text), or a list for an array, of every dimension in one
list; a float that is no number is `null`. A namespace's number can change
when a server is reconfigured: a vendor's tool, or a browse with UaExpert,
shows each node's ID.

## Security

With `security_policy: None`, the default, nothing is signed or encrypted.
A user name's password is still sent only encrypted, for the server's
certificate, as the server's user token policy asks; a server that wants
it unencrypted on such a channel is refused (`the server takes the password
unencrypted`).

With `Basic256Sha256`, the channel is signed, and with `SignAndEncrypt`,
the default, encrypted too. The exporter needs an application instance
certificate: an RSA key of 2048 to 4096 bits, and a certificate whose
subject alternative names hold the application URI, such as
`URI:urn:prometheus-universal-exporter`, which it gives the server as its
own. The server must trust it: most servers put a certificate they do not
know among their rejected ones, from where an operator moves it to the
trusted ones.

```sh
openssl req -x509 -newkey rsa:2048 -nodes -days 3650 -keyout opcua.key -out opcua.crt \
  -subj "/CN=prometheus-universal-exporter" \
  -addext "subjectAltName=URI:urn:prometheus-universal-exporter,DNS:exporter" \
  -addext "basicConstraints=critical,CA:FALSE" \
  -addext "keyUsage=digitalSignature,nonRepudiation,keyEncipherment,dataEncipherment,keyCertSign" \
  -addext "extendedKeyUsage=clientAuth"
```

Leave none of these extensions out. Servers check a certificate they were
told to trust all the same: those on the OPC Foundation's .NET stack refuse
one that says it is a CA, which openssl writes on its own without
`basicConstraints`, and those on Eclipse Milo a self-signed one without
`keyCertSign`.

The exporter trusts the server's certificate by `tls.ca_file`: the server's
own certificate, as most are self-signed, or the CA that issued it. Without
it, the system's roots; with `insecure_skip_verify`, any. Its names are not
checked, as an OPC UA server's certificate names its application. Before a
channel of Basic256Sha256, a scrape asks the server's endpoints on a
channel of policy None, as a client must to learn the server's certificate.

## The target

The target is the server's endpoint: `host`, `host:port` or
`opc.tcp://host:port/path`, port 4840. A query, a user and another scheme
are refused with `400` before anything is sent. Logs and labels show the
endpoint URL, `opc.tcp://host:port/path`.

## Static targets

A [static target](STATIC-TARGETS.md) of an `opcua` collector is a server's
endpoint, written as a probe's target is. Its `request` may set `timeout`,
`retry` and `connections`.

## Discovering the servers

An `opcua_find_servers` source asks a discovery server, such as a local
discovery server (LDS), for the servers it knows, with FindServers on a
channel of policy None. Each `opc.tcp` discovery URL of a server is a
target; clients and discovery servers are left out. The source is read by
an exporter on its own, in its static target file's `discovered_targets`
([Discovering targets](STATIC-TARGETS.md#discovering-targets)), as by the
target allocator, and only by a build with the `opcua` type.

```yaml
discovered_targets:
  - name: machines
    collector: mill
    discovery:
      - opcua_find_servers:
          url: opc.tcp://lds.plant:4840
        labels:
          machine: __meta_opcua_application_name
```

| Key | Default | Notes |
| --- | --- | --- |
| `url` | — | **Required.** The discovery server's endpoint, `opc.tcp://host:port`. |
| `refresh_interval` | `5m` | How often the servers are asked. |
| `timeout` | `10s` | How long one ask may take. |

Each target has `__meta_opcua_application_uri`,
`__meta_opcua_application_name` and `__meta_opcua_application_type`,
`server` or `client_and_server`.

## Limits

A scrape ends at its deadline: the probe's `timeout` or the scrape timeout,
or 10 seconds when it has neither. Each scrape makes its own connection and
session, two connections with Basic256Sha256, and closes them, waiting at
most a second for the server to answer the close; a server that takes few
sessions at once takes few scrapes at once. With `keep_connection` the
session is kept for the next scrape, and takes one of those places all the
while ([Kept connections](REQUESTS-CONNECTIONS.md#kept-connections)). One Read asks for
every node. A server that refuses it whole, because it takes fewer nodes a
Read, or cannot write one of the values, as a text longer than its limit, is
asked again for each half, down to the node it refuses; a scrape does so for
64 Reads at most. A message of the server's is at most 16 MiB.

## Errors and self-metrics

A node whose status is bad does not fail the scrape: its value is `null`,
`errors` says why, and the other nodes are kept:

```text
node running (ns=2;s=Mill1/Running): the server answered BadNodeIdUnknown
```

So is a value that is a structure, and one the server cannot write, whose
error is what it refused the Read with, such as `BadEncodingLimitsExceeded`.
A value the server calls uncertain is taken as it is. A metric of a `null` value is left out, as
its rule's [`error_mode`](METRICS.md#when-a-metric-cannot-be-extracted) says,
and the collector's other metrics are exported. Export a boolean as itself,
`.running`, 1 for `true` and 0 for `false`, and not as
`if .running then 1 else 0 end`, which is 0 for one that could not be read
too. A rule such as `.errors | length` tells a partial answer apart.

The scrape fails when no node could be read, and on each step that fails, by
its name:
`CreateSession: BadSecurityChecksFailed: the server does not trust the
exporter's certificate yet; move it to the server's trusted certificates`.
With the `types.opcua` [self-metric group](SELF-METRICS.md#groups), on by
default, `http_exporter_opcua_requests_total` counts the requests sent,
each Hello, channel, session and Read, and
`http_exporter_opcua_bad_values_total` the nodes answered with a bad
status. A debug run's timeline shows each of them as a request, the
connection's phases on the Hello. With `web.self_metrics.groups.per_request`,
a scrape is labelled with its endpoint URL and `READ`.

## Limitations

- Policies None and Basic256Sha256 only, and the binary protocol over TCP;
  not Aes128_Sha256_RsaOaep or Aes256_Sha256_RsaPss channels, nor HTTPS or
  WebSockets. A password is encrypted for any of them.
- No login with a certificate or an issued token.
- The Value attribute alone, read whole: no other attribute, no index
  range, no history, no subscription.
- A structure is not decoded: it is `null`, and among the `errors`.

## Troubleshooting

- **`BadSecurityChecksFailed`, `BadCertificateUntrusted`**: the server has
  not trusted the exporter's certificate; trust it on the server.
- **`is not trusted`**: the server's certificate is not `tls.ca_file`'s;
  name the certificate the server sends, which GetEndpoints shows.
- **`BadCertificateUseNotAllowed`, `BadCertificateInvalid`**, or
  `BadSecurityChecksFailed` though the certificate is trusted: the server
  does not take a certificate of its extensions; make it as
  [Security](#security) shows.
- **`BadCertificateUriInvalid`**: the certificate's URI is not one the
  server takes; make the subject alternative name's URI the exporter's
  application URI.
- **`the server has no endpoint of security ...`**: the server offers other
  policies; the error lists them.
- **`BadIdentityTokenRejected`**: the user or the password is wrong, or the
  user may not log in on this endpoint.

## Specification

This is the `opcua` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `opcua` collector reads the Value of nodes of an OPC UA server (OPC
10000-4, 10000-6, 10000-7) and hands them to the transforms as a JSON
document. It MUST need nothing outside Go's standard library, MUST be
opt-in (`request_type_opcua`), and MUST send no service but those of
discovery, of the secure channel and the session, and Read.

| Key | Default | Rule |
| --- | --- | --- |
| `nodes` | — | **Required.** 1 to 1000 nodes. |
| `nodes[].name` | — | **Required.** Letters, digits and `_`, not starting with a digit, not `errors`, unique. |
| `nodes[].node_id` | — | **Required.** A node ID as OPC 10000-6 5.3.1.10 writes it. |
| `security_policy` | `None` | `None` or `Basic256Sha256`. |
| `security_mode` | `None`; `SignAndEncrypt` with Basic256Sha256 | `None` with policy `None`; `Sign` or `SignAndEncrypt` with `Basic256Sha256`. |
| `keep_connection`, `idle_timeout` | `false`, `5m` | Keep the connection between scrapes (SPECIFICATION-EXPORTER.md § 3.2b); `idle_timeout` MUST be refused without `keep_connection`, and when negative. |
| `connections.max_per_target`, `connections.max_idle_per_target` | `0`, `8` | The bounds of the connections kept (SPECIFICATION-EXPORTER.md § 3.2b); MUST be refused without `keep_connection`, and when negative, as MUST the other keys of `connections`, which are `sql`'s. |

Of the common part it takes `retry`, `tls`, `username`, `password_file`,
`allowed_targets` and `denied_targets`; a static target's request block
takes `timeout` and `retry`. `tls.cert_file` and `key_file` MUST be set with
`Basic256Sha256` and MUST NOT be with `None`; `tls.server_name` MUST NOT be
set; `username` and `password_file` MUST be set together or not at all.
With `Basic256Sha256`, a key other than an RSA key of 2048 to 4096 bits
MUST fail the scrape before anything is sent.

- A target MUST be `host`, `host:port` or `opc.tcp://host:port`, port 4840,
  with an optional path; anything else MUST be refused, a probe's with `400`
  before anything is sent.
- A scrape MUST send a Hello, open a secure channel of the collector's
  policy and mode, create and activate a session, read every node's Value
  in one Read, and close the session and the channel. With
  `keep_connection` it MUST leave them open for the next scrape, which MUST
  only read; the session MUST be kept from timing out between scrapes, and
  a channel MUST NOT be used past three quarters of the lifetime the server
  gave it. With
  `Basic256Sha256`, it MUST first ask the endpoints on a channel of policy
  None on a connection of its own, and use the certificate of the endpoint
  of its policy and mode; it MUST fail when there is none.
- A request longer than the server's buffer MUST be sent in chunks, and one
  longer than the message or the number of chunks the server takes MUST NOT
  be sent, and be read as refused with `BadRequestTooLarge`. A Read refused
  whole with `BadEncodingError`, `BadEncodingLimitsExceeded`,
  `BadTooManyOperations`, `BadTcpMessageTooLarge`, `BadRequestTooLarge` or
  `BadResponseTooLarge` MUST be made again in halves, at most 64 times a
  scrape, and a node refused alone, or in a Read not made again, MUST have
  the refusal as its status. Once both halves of a Read were answered, the
  session's later Reads MUST ask for no more nodes than a half. An Error
  message, and any other refusal, MUST fail the scrape.
- A server's certificate MUST be trusted, as `tls` says, before a channel
  is opened with it and before a password is encrypted for it. On a
  secured channel the server's OpenSecureChannel and its session signature
  MUST verify with that certificate.
- A password MUST be sent encrypted for the server's certificate as the
  user token policy asks, or as it is only on a channel that encrypts.
- A node whose status is bad, or whose value is a structure, MUST be `null`
  and among `errors`, naming the node and the status, and the other nodes
  MUST be kept; when every node is so, the scrape MUST fail, naming the
  first. The answer MUST be a JSON document with each node's value under its
  name, and `errors`, a list of sentences, empty when every node was read; a
  float that is no number
  MUST be `null`. The decoder MUST be `json`.
- The deadline MUST bound the whole scrape, 10 seconds when none is set.
  Once the values are read, the CloseSession response MUST be waited for
  no longer than a second, nor past the deadline, and MUST NOT change the
  scrape's result. The per-request `url` label MUST be the endpoint URL and `http_method`
  `READ`.
- The `opcua_find_servers` source MUST ask its `url` with
  FindServers on a channel of policy None, and take each `opc.tcp`
  discovery URL of a server, or a client and server, once.
