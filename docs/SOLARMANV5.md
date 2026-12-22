# Solarman V5

The `solarmanv5` request type reads the registers of an inverter, a battery
or a meter through its Solarman data logger: the Wi-Fi or LAN stick that
Deye, Sunsynk, Sofar and many other brands ship. The logger
passes Modbus RTU frames to the device on its RS-485 port, each wrapped in
a frame of Solarman's protocol V5, on TCP port 8899 of the home network, so
the exporter reads the device without the vendor's cloud and without
wiring. Its reads are [`modbus`](MODBUS.md#reads)'s, and so is the JSON
document it hands the transforms.

It only reads: the functions that write a register or a coil are not in
the code.

The type is opt-in: the default build and the published image leave it out
(see [Building with solarmanv5](#building-with-solarmanv5)).

## Building with solarmanv5

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=solarmanv5              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=solarmanv5 -t exporter:solarmanv5 .
go build -tags "$(sh tools/request-type-tags.sh '' '' solarmanv5)" .
```

The build tag is `request_type_solarmanv5`. A build without the type refuses a
configuration with a `solarmanv5` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it.
It uses only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: inverter
    request:
      type: solarmanv5
      read:
        - name: battery_soc
          address: 588
        - name: load_watts
          address: 653
          type: i16
    transform:
      type: jq
    metrics:
      - name: inverter_battery_charge_ratio
        expression: .battery_soc   # percent
        scale: 0.01
      - name: inverter_load_watts
        expression: .load_watts
```

```text
/probe?collector=inverter&target=192.168.1.50/2712345678
```

reads unit 1 of the inverter behind the logger at 192.168.1.50 whose
serial number is 2712345678. The addresses above are an example: each
model has its own register map, which its maker or its community
publishes.

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `solarmanv5`. |
| `unit` | `1` | The device's unit address on the logger's RS-485 port, 1 to 247. A target may name its own. |
| `read` | — | **Required.** Up to 64 [reads](MODBUS.md#reads), as `modbus` writes them. |
| `retry` | — | A connection that could not be made is made again, as `modbus`'s is. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |

A probe takes `timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). The decoder is
`json`; use `jq`, `yq` or `python`.

## The target

A logger answers only frames that carry its serial number, the one on its
label (or in the Solarman app's device list), so the target names it after
the logger's address: `host/<serial>`, `host:port/<serial>` or
`solarmanv5://host:port/<serial>`, port 8899 when it names none, with
`/<unit>` after it for another unit than the collector's, such as
`solarmanv5://192.168.1.50:8899/2712345678/2`. A target without a serial
number, with a user, a query or another scheme, or with a unit outside 1 to
247, is refused with `400` before anything is sent. Logs and labels show
`solarmanv5://host:port/<serial>/<unit>`.

## Static targets

A [static target](STATIC-TARGETS.md) of a `solarmanv5` collector is a
logger and its serial number, written as a probe's target is. Its `request`
may set `timeout` and `retry`.

## Discovering the loggers

A `solarman_scan` source broadcasts the scan that the loggers' Wi-Fi
modules answer, `WIFIKIT-214028-READ` to UDP port 48899, and each logger
that answers within `wait` with its address, MAC address and serial number
is a target, `solarmanv5://<address>:8899/<serial>`: the serial number need
not be typed, and is written without the leading zeros some modules send.
The source is read by an exporter on its own, in its static target file's
`discovered_targets`
([Discovering targets](STATIC-TARGETS.md#discovering-targets)), as by the
target allocator, and only by a build with the `solarmanv5` type.

```yaml
discovered_targets:
  - name: inverters
    collector: inverter
    discovery:
      - solarman_scan:
          broadcast: 192.168.1.255
        labels:
          serial: __meta_solarman_serial
```

| Key | Default | Notes |
| --- | --- | --- |
| `broadcast` | — | **Required.** Where the scan is sent: the network's broadcast address, port 48899 when it names none. |
| `wait` | `3s` | How long the answers are taken, shorter than `timeout`. |
| `refresh_interval` | `10m` | How often the scan is sent. |
| `timeout` | `10s` | How long one ask may take. |

Each target has `__meta_solarman_serial`, `__meta_solarman_mac`, in lower
case, and `__meta_solarman_address`, the address the answer came from. A
broadcast stays on its network: the process that asks the source, the
allocator or an exporter on its own, must be on the loggers'. A
logger whose module answers no scan is listed as a static target instead.

## Limits

A scrape ends at its deadline: the probe's `timeout` or the scrape timeout,
or 10 seconds when it has neither. Each read is one request, sent after the
one before was answered, and a logger answers few a second, so keep the
reads in few, wide reads, up to 125 registers each.

## Errors and self-metrics

A read the device answers with an exception does not fail the scrape: its
value is `null`, the document's `errors` say why, and the other reads are
kept, as [`modbus`'s](MODBUS.md#errors-and-self-metrics) are:

```text
request.read[1] (load_watts) of solarmanv5://192.168.1.50:8899/2712345678/1: the device answered with exception 2, illegal data address: the device has no such address, or the read runs past its last one
```

The scrape fails when every read is answered so, on exception 10 or 11, and
on a logger that answers without the device's answer (`nothing
answered as unit 1 on its RS-485 port`), one that does not answer at all,
which is most often a wrong serial number, a frame whose checksum is wrong,
and an RTU answer whose CRC does not match or that is of another unit or
function. With the `types.solarmanv5` [self-metric
group](SELF-METRICS.md#groups), on by default,
`http_exporter_solarmanv5_reads_total`,
`http_exporter_solarmanv5_exceptions_total` and
`http_exporter_solarmanv5_no_answers_total` count the reads, the
exceptions and the answers that came without the device's;
`web.self_metrics.groups.types: {solarmanv5: false}` switches them off. With
`web.self_metrics.groups.per_request`, a scrape is labelled with its
target's URL and `READ`.

A debug run's timeline, and a trace exported over [OTLP](OTLP.md), show
the connection to the logger, with its phases, and each read as a request
of its own, `READ` with the read's name, table and address; the last read's
span tells `solarmanv5.reads`, how many the document holds, and
`solarmanv5.unit`.

## Limitations

- Solarman's protocol V5 only. A logger or inverter that speaks plain
  Modbus TCP is a [`modbus`](MODBUS.md) target.
- A logger serves few connections at a time, and some only one: a vendor
  app or another reader of the same logger may make scrapes fail.
- Nothing is written.

## Troubleshooting

- **`the logger did not answer; check the serial number`** or **`the logger
  closed the connection before it answered`**: the serial number is not the
  logger's, or another client holds the logger's connection.
- **`nothing answered as unit 1 on its RS-485 port`**: the logger reached
  no device at that unit; check `unit`, and that the inverter is on.
- **`connection refused`** on port 8899: the logger's local server is off
  on some firmware; it is on in most.
- **Values that make no sense**: see `modbus`'s
  [troubleshooting](MODBUS.md#troubleshooting): the order and the
  addresses are the same.

## Specification

This is the `solarmanv5` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `solarmanv5` collector reads registers and bits from a device behind a
Solarman data logger, Modbus RTU frames in frames of Solarman's protocol
V5 over TCP, and hands their values to the transforms as a JSON document.
It MUST need no module beyond the standard library, MUST be opt-in
(`request_type_solarmanv5`), and MUST send no function but 1, 2, 3 and 4.

| Key | Default | Rule |
| --- | --- | --- |
| `unit` | `1` | 1 to 247. |
| `read` | — | **Required.** `modbus`'s rules. |

Of the common part it takes `unit`, `read`, `retry`, `allowed_targets` and
`denied_targets`; a static target's request block takes `timeout` and
`retry`.

- A target MUST be `host`, `host:port` or `solarmanv5://host:port`, port
  8899, then `/<serial>`, the logger's serial number, 1 to 4294967295, and
  MAY end in `/<unit>`. Anything else MUST be refused, a probe's with `400`
  before anything is sent.
- A request MUST be the start 0xA5, the payload's length, the control code
  0x4510, a sequence number and 0, and the serial number, little endian;
  a payload of the frame type 2, fourteen zeros and the RTU frame, as
  `modbusrtu` sends it; the sum of the bytes after the start, and the end
  0x15. Each read of a scrape MUST have its own sequence number.
- A frame of another control code than 0x1510, or the answer to another
  sequence number, MUST be passed over. An answer MUST be refused when its
  start, length, checksum or end is wrong, or its serial number is not the
  target's. Its RTU frame, after the payload's first 14 bytes, MUST be cut
  to the length its bytes give, and checked as `modbusrtu` checks one; an
  answer without one MUST fail the scrape, saying no device answered as
  the unit.
- The values and the document MUST be `modbus`'s. The deadline MUST bound
  the whole scrape, 10 seconds when none is set. The per-request `url` label
  MUST be `solarmanv5://host:port/<serial>/<unit>`, and `http_method`
  `READ`. A trace MUST show the connection and each read as a request, the
  last telling `solarmanv5.reads` and `solarmanv5.unit`.
- The `solarman_scan` source MUST send one
  `WIFIKIT-214028-READ` to `broadcast`, port 48899 by default, and take
  each answer of three comma-separated fields, the third a serial number
  from 1 to 4294967295, that reaches it within `wait`, each logger once, as
  `solarmanv5://<the answer's source address>:8899/<serial>`.
