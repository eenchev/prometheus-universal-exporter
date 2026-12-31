# gNMI

The `gnmi` request type reads the state of a router, a switch or a
firewall with the Get RPC of gNMI, the gRPC Network Management Interface
of OpenConfig, as Arista EOS, Cisco IOS XR and NX-OS, Juniper Junos, Nokia
SR Linux and SR OS, and SONiC serve it. A scrape asks for the paths a
collector names, such as an interface's counters, and hands what the
device answers to the transforms as a JSON document of leaves, one for
each value, with its path and the keys of its list entries, whatever
encoding the device answered in.

It only reads: Get is the one RPC it calls. Streaming telemetry,
Subscribe, is for a collector that keeps a stream open, which a scrape
does not.

The type is opt-in: the default build and the published image leave it out
(see [Building with gnmi](#building-with-gnmi)).

## Building with gnmi

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=gnmi              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=gnmi -t exporter:gnmi .
go build -tags "$(sh tools/request-type-tags.sh '' '' gnmi)" .
```

The build tag is `request_type_gnmi`. A build without the type refuses a
configuration with a `gnmi` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it.
It adds no dependency: it uses grpc-go and the protobuf runtime, which the
[`grpc`](GRPC.md) type uses too, and encodes gNMI's messages itself, with
no generated code.

## A collector

```yaml
collectors:
  - name: router
    request:
      type: gnmi
      paths: [/interfaces/interface/state/counters]
      data_type: state
      username: monitor
      password_file: /etc/exporter/gnmi-password
      tls:
        ca_file: /etc/exporter/router-ca.pem
    transform:
      type: jq
    metrics:
      - name: interface_in_octets_total
        type: counter
        items: '.updates[] | select(.name == "in-octets")'
        expression: .value
        labels:
          - name: interface
            expression: .keys.name
      - name: interface_out_octets_total
        type: counter
        items: '.updates[] | select(.name == "out-octets")'
        expression: .value
        labels:
          - name: interface
            expression: .keys.name
```

```text
/probe?collector=router&target=router1.example.net:6030
```

asks `router1` for every interface's counters, as JSON_IETF, over TLS, as
the account `monitor`, and makes a series of each interface's octets in and
out, labelled with the interface's name.

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `gnmi`. |
| `paths` | — | **Required.** Up to 100 [paths](#paths) asked for in one Get. |
| `prefix` | — | A path every path of `paths` is under, sent as the Get's prefix. |
| `gnmi_target` | — | The prefix's `target`: the name of a device behind the one asked, as a gNMI gateway reads it. |
| `encoding` | `json_ietf` | What the values are asked in: `json_ietf`, `json`, `proto`, `ascii` or `bytes`, in lower case (see [Encodings](#encodings)). |
| `data_type` | `all` | The data asked for: `all`, `config`, `state` or `operational`. |
| `username`, `password_file` | — | The account, both or neither, sent as the gRPC metadata `username` and `password`, as gNMI servers read them. The file is read at each scrape. The password goes as it is, so it is sent only over TLS unless `allow_plaintext` is set. |
| `allow_plaintext` | `false` | Send the account over a plaintext (`grpc://`) Get, to a device that has no TLS. Without it such a scrape fails before anything is sent. |
| `tls` | — | `ca_file`, `cert_file`, `key_file`, `insecure_skip_verify`, `server_name`, as for `http`. The block written, even empty, makes the Get use TLS, as a [`grpc`](GRPC.md) call's does. |
| `retry` | — | A connection that could not be made is made again, as `modbus`'s is. |
| `keep_connection` | `false` | Keep the connection between scrapes: see [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections). |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `connections.max_per_target` | `0` | With `keep_connection`, the most connections open to one target at once; a scrape beyond waits for one within its deadline. `0` is no limit. |
| `connections.max_idle_per_target` | `8` | With `keep_connection`, how many connections to one target stay open between scrapes. `0` keeps none. |
| `limits.max_response_bytes` | `10MiB` | Bounds the answer, as the message arrives and as the document made of it. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |

A probe takes `timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). The decoder is
`json`; use `jq`, `yq` or `python`.

### Paths

A path is written as the gNMI path conventions write one: elements
separated by `/`, each a name and its keys in brackets, such as
`/interfaces/interface[name=Ethernet1/1]/state/counters`, and `/` alone for
everything. An origin goes before the first `/`, as
`openconfig:/interfaces`. Inside a key's value a `]` or a `\` is escaped
with `\` and a `/` needs no escape; in a name a `/`, a `[` or a `\` is
escaped with `\`. `*` and `...` are sent as written, the wildcards a
device takes, as `/interfaces/interface[name=*]/state/oper-status`. A
path that does not begin with `/` or an origin, an element without a name,
a key without `=` or `]`, or the same key twice in an element, is refused
when the configuration loads.

### Encodings

The values come back in the encoding asked, and every one is read:

| Value | In the document |
| --- | --- |
| A typed value: `string_val`, `int_val`, `uint_val`, `bool_val`, `double_val`, `float_val` | A string, a number or a boolean. NaN and the infinities, which JSON has no number for, are the strings `NaN`, `+Inf` and `-Inf`. |
| `decimal_val` | A number: its digits over 10 to its precision. |
| `leaflist_val` | An array of its elements. |
| `json_val`, `json_ietf_val` | Flattened into a leaf for each value under it (below). |
| `ascii_val` | A string, as the device wrote it. |
| `bytes_val`, `proto_bytes` | The bytes in base64; a rule or a `python` transform decodes them. |
| `any_val` | `{"type_url": ..., "value": ...}`, the value in base64. |

An answer of the deprecated `value` field is read by its encoding: JSON and
JSON_IETF flattened, ASCII a string, BYTES and PROTO in base64.

A JSON or JSON_IETF value is flattened into leaves, each with its own path:

- A member's name drops its module, as `openconfig-interfaces:interfaces`
  becomes `interfaces`, since a path writes names without it.
- An array of objects is a list: each entry is an element whose keys are
  the entry's members that are neither objects nor arrays, such as an
  interface's `name`, as OpenConfig writes a list entry's keys beside its
  `config` and `state` containers. Its other members are flattened under
  it.
- An entry with no object or array member, as the IETF models write one,
  has no container to tell its keys from its leaves by: it is one leaf, at
  the list's element, whose value is the entry, an object, such as
  `{"name": "eth0", "mtu": 1500}`. A rule reads its members, `.value.mtu`,
  and labels them, `.value.name`.
- A value nested more than 256 elements deep fails the scrape.
- An array of anything else is a leaf-list: one leaf whose value is the
  array.
- A number keeps every digit it was written with. JSON_IETF writes 64-bit
  integers as strings, such as `"18446744073709551615"`; a metric value
  reads them as numbers.

Under the IETF models a list entry that also holds a container has its
leaves beside its keys, and they become keys too: ask for the paths under
the entries, or for paths whose lists keep their leaves in containers, as
OpenConfig's do.

## The document

```json
{
  "updates": [
    {
      "path": "/interfaces/interface[name=eth0]/state/counters/in-octets",
      "name": "in-octets",
      "keys": {"name": "eth0"},
      "value": "1000",
      "origin": "openconfig",
      "timestamp": 1700000000000000000
    }
  ],
  "deletes": [],
  "notifications": 1,
  "timestamp": 1700000000000000000
}
```

`updates` holds a leaf for each value, in the order of the device's
notifications. Its `path` is the notification's prefix and the update's
path, written as a collector writes one, with the keys of an element in the
order of their names. `name` is its last element's name, and `keys` the keys
of its elements, by name. A key name that two elements have, such as the
`name` of an interface and of a component, is the first element's, and
the later one's is `<element>_<name>`. `origin` and `target` are there when
the answer gives them. `timestamp` is the notification's, in nanoseconds
since the epoch. `deletes` holds the paths the device said were deleted,
without values. `notifications` counts the device's notifications, and the
document's `timestamp` is the latest of theirs.

## The target

The target is the device: `host`, `host:port`, `grpc://host:port` or
`grpcs://host:port`, port 9339, gNMI's, when it names none. Many devices
serve gNMI on another port, such as 6030 (Arista), 57400 (Nokia) or 32767
(Juniper), which the target then names. It is plaintext unless `grpcs://`
or a `tls` block asks for TLS; `grpc://` with a `tls` block is refused. A
target with a path, a user, a query or another scheme is refused with `400`
before anything is sent. Logs and labels show
`grpc://host:port/gnmi.gNMI/Get`, or `grpcs://` over TLS.

## Static targets

A [static target](STATIC-TARGETS.md) of a `gnmi` collector is a device,
written as a probe's target is. Its `request` may set `timeout`, `retry` and `connections`.
A [`discovered_targets`](STATIC-TARGETS.md#discovering-targets) entry of a
`gnmi` collector makes a target of each address its sources find, such as
the devices a `file_sd` or `http_sd` source lists, with the port in a
`target_template`, as `{{address}}`, or `grpcs://{{address}}`.

## Limits

A scrape ends at its deadline: the probe's `timeout` or the scrape timeout,
or 10 seconds when it has neither. It makes one Get, on a connection of its
own, or with `keep_connection` on one [kept](REQUESTS-CONNECTIONS.md#kept-connections) for it. The
answer is held to the response limit, `limits.max_response_bytes`,
both as the message arrives and as the JSON document made
of it, and to a million leaves. Ask for narrower paths when a device's
answer is over either.

## Errors and self-metrics

A Get that ends with a gRPC status other than OK fails the scrape, saying
the status, the device's message and what to do:

```text
the device answered UNIMPLEMENTED: unsupported encoding JSON; it serves no gNMI Get, or not in the encoding asked: request.encoding names another, json_ietf, json, proto, ascii or bytes
```

`UNAUTHENTICATED` and `PERMISSION_DENIED` say to check `username`,
`password_file` and the account's rights; `NOT_FOUND` and
`INVALID_ARGUMENT` say to check `paths` and `prefix`, and that the device
serves the `encoding` and the `data_type`, which some refuse with one of
them. An answer that is no
GetResponse, or that carries the deprecated `error`, fails it too, and so
does a device that cannot be reached, or a TLS handshake that fails. With
the `types.gnmi` [self-metric group](SELF-METRICS.md#groups), on by
default, `http_exporter_gnmi_gets_total{code}` counts the Gets by the code
they ended with, and `http_exporter_gnmi_updates_total` the leaves their
answers held; `web.self_metrics.groups.types: {gnmi: false}` switches them
off. With `web.self_metrics.groups.per_request`, a scrape is labelled with
its target's URL and `GET`.

A debug run's timeline, and a trace exported over [OTLP](OTLP.md), show
the Get as a request, `GET grpc://host:port/gnmi.gNMI/Get`, with the
connection's phases at its start, the paths asked and the encoding as its
headers, and the account's name, never its password. Its span is named
`gnmi.gNMI/Get` and tells `rpc.system`, `rpc.service`, `rpc.method`,
`rpc.grpc.status_code`, `gnmi.notifications` and `gnmi.updates`. Under
`otlp.traces.propagate` the Get carries the trace as the metadata
`traceparent` and `tracestate`, as a `grpc` call does.

## Limitations

- Get only. Subscribe, Set and Capabilities are not called.
- A list entry's keys are told by the shape of a JSON value, not by the
  device's models, which the exporter does not read (see
  [Encodings](#encodings)).
- Nothing is written to the device.

## Interoperability

The unit tests run the type against a stand-in device, which answers with
what this package's own encoder writes. An opt-in test,
`TestInteropGNMI` in `internal/fetch/gnmi`, runs it against `gnmi_target`,
the gNMI reference target of [google/gnxi](https://github.com/google/gnxi),
which has its own protobuf code and models its device with ygot from
OpenConfig's YANG:

```sh
make test-gnmi-interop
```

The target is built from source at the version the Makefile pins
(`GNXI_VERSION`) and runs on 127.0.0.1 with a CA, certificates and an
account the test makes; nothing outside the machine is asked. It covers:

- `json_ietf` and `json`, a nested path with the keys of two lists, a
  container holding lists, a prefix, and a leaf answered as a scalar;
- TLS verified against a custom CA, with a client certificate, which the
  target requires, and the username and password metadata;
- the failures: an encoding the target does not serve (`proto`), a data
  type other than `all`, a path it does not have, a wrong password, no
  client certificate and a CA that does not vouch for it.

`gnmi_target` matches paths exactly, so a wildcard key such as
`[name=*]` is checked for the `NOT_FOUND` it answers, not for data; a
device such as SR Linux or cEOS expands it. CI runs the test in the
workflow `gnmi-interop.yml`, on demand and every Monday, and not on every
push.

## Troubleshooting

- **`UNIMPLEMENTED`**: the device serves no gNMI on that port, or not the
  encoding asked, for which others answer `INVALID_ARGUMENT`. Many devices take `json_ietf` alone, some `json` alone,
  and some only `proto`; set `encoding`.
- **`UNAUTHENTICATED`**: the account is wrong, or the device wants TLS
  before it takes an account; add a `tls` block.
- **`it may want TLS`** (`error reading server preface: EOF`): the device
  speaks TLS and the target asked for plaintext; use `grpcs://` or a `tls`
  block.
- **`first record does not look like a TLS handshake`**: the other way
  around, a Get over TLS of a device that serves plaintext; use `grpc://`.
- **`certificate signed by unknown authority`**: the device's certificate
  is no CA's of the system; name its CA in `tls.ca_file`.
- **No series**: run the collector on the [Collectors page](DEBUGGING.md) and
  look at the document's `updates`: a rule's `select(.name == ...)` must
  name a leaf the device sent, and `.keys` the keys its paths have.

## Specification

This is the `gnmi` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `gnmi` collector calls the gNMI Get RPC, `/gnmi.gNMI/Get`, on a device
and hands the leaves of its answer to the transforms as a JSON document. It
MUST be opt-in (`request_type_gnmi`), MUST need no module beyond grpc-go
and the protobuf runtime, and MUST call no other RPC.

| Key | Default | Rule |
| --- | --- | --- |
| `paths` | — | **Required.** 1 to 100 paths, each as [Paths](#paths) writes one. |
| `prefix` | — | A path. |
| `gnmi_target` | — | No placeholder and no control character. |
| `encoding` | `json_ietf` | `json_ietf`, `json`, `proto`, `ascii` or `bytes`, as written. |
| `data_type` | `all` | `all`, `config`, `state` or `operational`, as written. |
| `keep_connection`, `idle_timeout` | `false`, `5m` | Keep the connection between scrapes (SPECIFICATION-EXPORTER.md § 3.2b); `idle_timeout` MUST be refused without `keep_connection`, and when negative. |
| `connections.max_per_target`, `connections.max_idle_per_target` | `0`, `8` | The bounds of the connections kept (SPECIFICATION-EXPORTER.md § 3.2b); MUST be refused without `keep_connection`, and when negative, as MUST the other keys of `connections`, which are `sql`'s. |

Of the common part it takes `username`, `password_file`,
`allow_plaintext`, `tls`, `retry`, `allowed_targets`
and `denied_targets`; a static
target's request block takes `timeout` and `retry`. `username` and
`password_file` MUST be set together, and a Get with them over a
connection that is not TLS MUST fail before anything is sent unless
`allow_plaintext` is set.

- A target MUST be `host`, `host:port`, `grpc://host:port` or
  `grpcs://host:port`, port 9339. Anything else MUST be refused, a probe's
  with `400` before anything is sent. A call MUST go over TLS with
  `grpcs://` or a `tls` block, whose ALPN MUST offer `h2` and whose
  requests MUST say the scheme `https`, and `grpc://` with a `tls` block
  MUST be refused.
- A scrape MUST make one connection, or with `keep_connection` use the one
  kept, through the target policy, within its
  deadline, 10 seconds when none is set, and send one GetRequest of the
  paths, the prefix with `gnmi_target` as its target, the data type and the
  encoding, as gnmi.proto encodes them; with an account, the metadata
  `username` and `password`. It MUST read an answer compressed with gzip.
- A status other than OK MUST fail the scrape, naming the code and the
  device's message. An answer that is no GetResponse, or that has the
  deprecated `error`, MUST fail it.
- The document MUST be the answer's leaves as [The document](#the-document)
  says, each value read as [Encodings](#encodings) says. The answer MUST be
  held to the response limit as the message arrives and as the document,
  to 1,000,000 leaves, and to json values nested 256 elements deep. A list
  entry with no object or array member MUST be one leaf whose value is the
  entry.
- The per-request `url` label MUST be `grpc://host:port/gnmi.gNMI/Get`, or
  `grpcs://` over TLS, and `http_method` `GET`. A trace MUST show the Get as
  one request, with the connection's phases, telling
  `rpc.grpc.status_code`, `gnmi.notifications` and `gnmi.updates`.
  `http_exporter_gnmi_gets_total{code}` MUST count each Get by its status
  code, and `http_exporter_gnmi_updates_total` the leaves.
