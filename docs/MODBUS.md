# Modbus

The `modbus` request type reads holding and input registers, coils and
discrete inputs from a device that speaks Modbus TCP (a PLC, an inverter, an
energy meter, or a gateway with serial devices behind it). It hands their
values to the transforms as a JSON document. The collector says where each
value is and what it is, such as a 32-bit float in two registers or a bit,
and the type reads it as a number, so a metric rule is one `jq` expression
away.

It only reads: the functions that write a register or a coil are not in
the code.

The type is opt-in: the default build and the published image leave it out
(see [Building with modbus](#building-with-modbus)).

## Building with modbus

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=modbus              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=modbus -t exporter:modbus .
go build -tags "$(sh tools/request-type-tags.sh '' '' modbus)" .
```

The build tag is `request_type_modbus`. A build without the type refuses a
configuration with a `modbus` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: inverter
    request:
      type: modbus
      unit: 1
      read:
        - name: ac_power_watts
          table: input
          address: 30
          type: f32
        - name: phase_volts
          table: input
          address: 0
          type: f32
          count: 3
        - name: energy_total
          address: 72            # the holding table
          type: u32
          order: cdab
        - name: grid_connected
          table: discrete
          address: 4
    transform:
      type: jq
    metrics:
      - name: inverter_ac_power_watts
        expression: .ac_power_watts
      - name: inverter_phase_volts
        items: .phase_volts | to_entries[]
        expression: .value
        labels:
          - name: phase
            expression: .key + 1
      - name: inverter_energy_joules_total
        type: counter
        expression: .energy_total   # watt-hours
        scale: 3600
      - name: inverter_grid_connected
        expression: .grid_connected
```

```text
/probe?collector=inverter&target=10.0.4.20
```

```json
{"ac_power_watts": 4211.5, "phase_volts": [230.1, 229.8, 231.0], "energy_total": 18230411, "grid_connected": true, "errors": []}
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `modbus`. |
| `unit` | `1` | The unit id, 0 to 255, which tells the devices behind a gateway apart. A target may name its own. |
| `read` | — | **Required.** Up to 64 [reads](#reads). |
| `retry` | — | A connection that could not be made is made again ([Retrying connections](REQUESTS-RETRIES.md#retrying-connections)). |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |

A probe takes `timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values).

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`. A scale, such as a register in tenths of a volt, is
arithmetic in the expression: `.volts_raw / 10`.

## Reads

Each read is one request, sent one after another on the scrape's
connection, and its value is in the document under its `name`.

| Key | Default | Notes |
| --- | --- | --- |
| `name` | — | **Required.** Letters, digits and `_`, not `errors`, unique among the collector's reads. |
| `table` | `holding` | `holding` (function 3), `input` (4), `coil` (1) or `discrete` (2). |
| `address` | `0` | The first address, as the protocol numbers it, from 0. |
| `type` | `u16` | Of a register table: `u16`, `i16`, `u32`, `i32`, `u64`, `i64`, `f32`, `f64` or `string`. Left out for `coil` and `discrete`, whose values are `true` and `false`. |
| `count` | `1` | How many values; more than 1 makes the value a list. Of a `string`, how many registers it takes, two characters each. |
| `order` | `abcd` | Where a value's bytes are in its registers: `abcd` big-endian, `cdab` the registers swapped, `badc` the bytes of each register swapped, `dcba` both. |

A read asks for at most 125 registers or 2000 bits, the protocol's limit
for one request; split a longer run into several reads.

**Addresses.** Manuals often number registers from 1 with the table's digit
in front: 40001 is the first holding register, 30001 the first input
register. The protocol's address is that number without the digit, less
one: 40001 is `table: holding`, `address: 0`, and 30073 is `table: input`,
`address: 72`. A manual that says "address 72 (0x48)" usually means the
protocol's address already.

**Byte order.** The protocol sends each register's high byte first and says
nothing of values wider than a register. Most devices send the high
register first (`abcd`); many meters and inverters send the low register
first (`cdab`). A value that reads as an absurdly large or tiny number is
usually the other order.

A `u64` or `i64` past 2^53 is written exactly in the document, and read by
`jq` as the nearest floating-point number, as every sample is.

## The target

The target is `host`, `host:port` or `modbus://host:port`, port 502. A
target written `modbus://host:port/<unit>` asks that unit in place of the
collector's, so one collector reads every device behind a gateway:
`modbus://gateway.plant:502/17`. Anything else after the port, a user and
another scheme are refused with `400` before anything is sent. Logs and
labels show `modbus://host:port/<unit>`.

## Static targets

A [static target](STATIC-TARGETS.md) of a `modbus` collector is a device,
written as a probe's target is, its unit in the target when it is not the
collector's. Its `request` may set `timeout` and `retry`.

## Limits

A scrape ends at its deadline: the probe's `timeout` or the scrape timeout,
or 10 seconds when it has neither. One connection is made for each scrape
and closed after its last read. Many devices take only a few connections at
once, so scrape a device from one exporter, and no more often than it
answers.

## Errors and self-metrics

A read the device answers with an exception does not fail the scrape: its
value is `null`, `errors` says why, and the other reads are kept:

```text
request.read[2] (energy_total) of modbus://10.0.4.20:502/1: the device answered with exception 2, illegal data address: the device has no such address, or the read runs past its last one
```

A metric of a `null` value is left out, as its rule's
[`error_mode`](METRICS.md#when-a-metric-cannot-be-extracted) says, and the
collector's other metrics are exported. Export a bit as itself,
`.grid_connected`, 1 for `true` and 0 for `false`, and not as
`if .grid_connected then 1 else 0 end`, which is 0 for one that could not be
read too. A rule such as `.errors | length` tells a partial answer apart.

The scrape fails, with the first exception, when every read is answered with
one, and at once on exception 10 or 11, a gateway that does not reach the
unit. So does an answer that is not the request's: another transaction, unit
or function, or fewer bytes than the registers asked for take. With the
`types.modbus` [self-metric group](SELF-METRICS.md#groups), on by default,
`http_exporter_modbus_reads_total` and
`http_exporter_modbus_exceptions_total` count the reads and the exceptions
the devices answered with. With `web.self_metrics.groups.per_request`, a
scrape is labelled with `modbus://host:port/<unit>` and `READ`.

## Limitations

- Modbus TCP only. Modbus RTU, on a serial line or framed over TCP without
  the MBAP header, is the [`modbusrtu`](MODBUSRTU.md) type's; Modbus ASCII
  is not spoken.
- No TLS (Modbus/TCP Security, port 802).
- Nothing is written, and no diagnostic or device identification function
  is sent.
- A float that is not a number is `null` in the document.

## Troubleshooting

- **Exception 2, illegal data address**: the address is off by one, or
  written with the table's digit in front; see [Addresses](#reads).
- **Exception 11, gateway target device failed to respond**: no device
  answers as this unit. Check `unit`, or the target's `/<unit>`.
- **Values that make no sense**: try `order: cdab`, then the signed type,
  then the other table: some devices keep the same value in both.
- **`the device closed the connection before it answered`**: the device
  is at its limit of connections, or takes requests of unit 0 or 255
  alone.

## Specification

This is the `modbus` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `modbus` collector reads registers and bits from a Modbus TCP device
(Modbus Application Protocol 1.1b3, Messaging on TCP/IP 1.0b) and hands
their values to the transforms as a JSON document. It MUST need nothing
outside Go's standard library, MUST be opt-in (`request_type_modbus`), and
MUST send no function but 1, 2, 3 and 4.

| Key | Default | Rule |
| --- | --- | --- |
| `unit` | `1` | 0 to 255. |
| `read` | — | **Required.** 1 to 64 reads. |
| `read[].name` | — | **Required.** Letters, digits and `_`, not starting with a digit, not `errors`, unique. |
| `read[].table` | `holding` | `holding` (function 3), `input` (4), `coil` (1) or `discrete` (2). |
| `read[].address` | `0` | The protocol's address, from 0; the read MUST end within 65535. |
| `read[].type` | `u16` | `u16`, `i16`, `u32`, `i32`, `u64`, `i64`, `f32`, `f64` or `string`; MUST be left out, or `bool`, for a table of bits. |
| `read[].count` | `1` | How many values; of a `string`, its registers. A read MUST ask for at most 125 registers or 2000 bits. |
| `read[].order` | `abcd` | `abcd`, `badc`, `cdab` or `dcba`; not for a table of bits. |

Of the common part it takes `retry`, `allowed_targets` and
`denied_targets`; a static target's request block takes `timeout` and
`retry`.

- A target MUST be `host`, `host:port` or `modbus://host:port`, port 502,
  and MAY end in `/<unit>`, 0 to 255, which replaces the collector's
  `unit`; anything else MUST be refused, a probe's with `400` before
  anything is sent.
- A scrape MUST make one connection, send each read as one request in the
  collector's order, each with a transaction identifier of its own, and
  close it.
- An answer MUST be taken only when its protocol identifier is 0 and its
  transaction identifier, unit and function are the request's, and it
  holds as many bytes as the registers or bits asked take. A read answered
  with an exception MUST be `null` and among `errors`, which MUST name the
  read, the exception's code and its meaning, and the other reads MUST be
  kept. The scrape MUST fail, naming the first, when every read is answered
  with one, and at once for exception 10 or 11, a unit the gateway does not
  reach; any other answer MUST fail it naming what differs. What such
  an answer held, and an exception code the protocol does not define, MUST
  NOT be told to a probe's caller (§ 19.4).
- A register's bytes MUST be read by `order`: `badc` and `dcba` swap the
  two bytes of each register, `cdab` and `dcba` reverse the registers of a
  value. A `string` MUST be two characters a register, its registers never
  reversed, ended at its first NUL, with blanks at its end removed. The first bit asked
  MUST be the lowest bit of the first byte.
- The answer MUST be a JSON document with each read's value under its
  name: a number, `true` or `false`, or text, and a list of them when
  `count` is more than 1; and `errors`, a list of sentences, empty when
  every read was answered. A float that is no number MUST be `null`. The
  decoder MUST be `json`.
- The deadline MUST bound the whole scrape, 10 seconds when none is set.
  The per-request `url` label MUST be `modbus://host:port/<unit>` and
  `http_method` `READ`.
