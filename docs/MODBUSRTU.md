# Modbus RTU

The `modbusrtu` request type reads holding and input registers, coils and
discrete inputs from devices that speak Modbus RTU on an RS-485 line:
energy meters, drives, heat pumps, controllers. It reaches them through a
serial port of the exporter's own machine, such as a USB RS-485 adapter, or
through a gateway that passes RTU frames over TCP unchanged. Its reads are
[`modbus`](MODBUS.md#reads)'s, and so is the JSON document it hands the
transforms.

It only reads: the functions that write a register or a coil are not in
the code.

The type is opt-in: the default build and the published image leave it out
(see [Building with modbusrtu](#building-with-modbusrtu)).

## Building with modbusrtu

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=modbusrtu              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=modbusrtu -t exporter:modbusrtu .
go build -tags "$(sh tools/request-type-tags.sh '' '' modbusrtu)" .
```

The build tag is `request_type_modbusrtu`. A build without the type refuses a
configuration with a `modbusrtu` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it.
It adds no module: it sets up the serial port with `golang.org/x/sys`,
which every build links already.

## A collector

```yaml
collectors:
  - name: meters
    request:
      type: modbusrtu
      unit: 1
      serial:
        device: /dev/serial/by-id/usb-FTDI_USB-RS485-if00-port0
        baud: 9600
        parity: none
      read:
        - name: volts
          table: input
          address: 0
          type: f32
        - name: energy_kwh
          table: input
          address: 342
          type: f32
    transform:
      type: jq
    metrics:
      - name: meter_volts
        expression: .volts
      - name: meter_energy_joules_total
        type: counter
        expression: .energy_kwh
        scale: 3600000
```

```text
/probe?collector=meters&target=17
```

reads unit 17 of the line; a probe without a `target` reads `unit`.

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `modbusrtu`. |
| `unit` | `1` | The unit address, 1 to 247. A target may name its own. |
| `read` | — | **Required.** Up to 64 [reads](MODBUS.md#reads), as `modbus` writes them. |
| `serial` | — | The [serial port](#a-serial-port) the devices are on. Left out, the target is a [gateway](#through-a-gateway). |
| `retry` | — | Through a gateway: a connection that could not be made is made again, as `modbus`'s is. |
| `allowed_targets`, `denied_targets` | — | Through a gateway: the hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). Not with `serial`. |

A probe takes `timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). The decoder is
`json`; use `jq`, `yq` or `python`.

## A serial port

| Key | Default | Notes |
| --- | --- | --- |
| `serial.device` | — | **Required.** The port's absolute path. A `/dev/serial/by-id/...` path stays the same when adapters are plugged in another order. |
| `serial.baud` | `19200` | 1200, 2400, 4800, 9600, 19200, 38400, 57600, 115200 or 230400. |
| `serial.parity` | `even` | `none`, `even` or `odd`. |
| `serial.stop_bits` | `1`, or `2` with parity `none` | `1` or `2`. |
| `serial.rs485` | `false` | Linux: switch the port's RS-485 mode on, in which the kernel drives the transceiver with RTS. A UART wired to an RS-485 transceiver, as on a single-board computer's hat, needs it; a USB adapter switches by itself. |

The defaults are the protocol's: 19200 baud, even parity, one stop bit, and
two stop bits without parity. Data bits are always 8, as RTU has them.

The port is the collector's, never the probe's: a probe names a unit, and
cannot have the exporter open another file of its machine. A line carries
one request at a time, so every scrape of a port, whichever collector it is
of, waits its turn within its deadline; the waiting shows as `waiting for
the serial port ..., which another scrape is reading` when the deadline
runs out first. Each frame is sent after the silence of 3.5 characters the
protocol asks for. The port is opened for each scrape and closed after it,
what it received before being dropped.

The exporter needs to read and write the port: on Linux, run it in the
`dialout` group, or, in a container, pass the device and that group
(`docker run --device /dev/ttyUSB0 --group-add dialout`). A serial port is
read on Linux and macOS; elsewhere use a gateway.

## Through a gateway

Without `serial`, the target is a gateway that passes the frames between
TCP and its serial line unchanged, a mode gateways call RTU over TCP,
transparent or raw. Its port is always written, as the protocol has none:
`host:port` or `modbusrtu://host:port/<unit>`, such as
`modbusrtu://gw.plant:4001/17`. A gateway that speaks Modbus TCP on its
network side, and RTU on its line, is a [`modbus`](MODBUS.md) target
instead.

## The target

Through a gateway, the target is `host:port` or `modbusrtu://host:port`,
with `/<unit>` after it for a unit other than the collector's; a target
without its port, with a user or another scheme, or with a unit outside 1 to
247, is refused with `400` before anything is sent. For a collector of a
serial port, the target is the unit, or nothing for `unit`. Logs and labels
show `modbusrtu://host:port/<unit>`, or `modbusrtu:<device>/<unit>`.

## Static targets

A [static target](STATIC-TARGETS.md) of a `modbusrtu` collector is a
gateway, written as a probe's target is, or, for a collector of a serial
port, a unit. Its `request` may set `timeout` and `retry`.

## Limits

A scrape ends at its deadline: the probe's `timeout` or the scrape timeout,
or 10 seconds when it has neither. Each read is one request, sent after the
one before was answered; a slow line answers few reads a second, so keep the
reads of one device in few, wide reads, up to 125 registers each. A unit
that does not answer holds its serial port until the deadline, and the
scrapes of the other units on it wait; give the targets of a shared line a
`timeout` of a second or two.

## Errors and self-metrics

A read the device answers with an exception does not fail the scrape: its
value is `null`, the document's `errors` say why, and the other reads are
kept, as [`modbus`'s](MODBUS.md#errors-and-self-metrics) are:

```text
request.read[1] (energy_kwh) of modbusrtu:/dev/ttyUSB0/17: the device answered with exception 2, illegal data address: the device has no such address, or the read runs past its last one
```

The scrape fails when every read is answered so, on exception 10 or 11 of a
gateway that does not reach the unit, on a unit that does not answer
(`unit 17 did not answer`), an answer
whose CRC does not match, and an answer of another unit or function. An
answer whose count of data bytes is not what the read asks for fails as
soon as its first three bytes arrive, without waiting for the bytes it
says (`the answer says it holds 200 bytes of data, where 1 registers take
2`). With
the `types.modbusrtu` [self-metric group](SELF-METRICS.md#groups), on by
default, `http_exporter_modbusrtu_reads_total`,
`http_exporter_modbusrtu_exceptions_total` and
`http_exporter_modbusrtu_crc_errors_total` count the reads, the exceptions
and the answers whose CRC was wrong, a sign of noise or a wrong line
setting. With `web.self_metrics.groups.per_request`, a scrape is labelled
with its target's URL and `READ`.

## Limitations

- Modbus RTU only; Modbus ASCII is not spoken.
- One line is one serial port of one exporter: two exporters, or another
  master, on the same line would speak over each other.
- Nothing is written, and no diagnostic or device identification function
  is sent.

## Troubleshooting

- **`unit 17 did not answer`**: the unit address, the baud, the parity or
  the stop bits are not the device's, or the line's A and B are swapped.
  Check the line's termination at both ends of a long line.
- **`the answer's CRC does not match`**, **`the answer says it holds ...
  bytes of data`**: noise, a missing termination, or a second master on
  the line.
- **`opening the serial port ...: permission denied`**: the exporter is not
  in the port's group, such as `dialout`.
- **`it is not a serial port`**: `serial.device` names a file that is no
  terminal, such as a gateway's address written as a path.
- **Values that make no sense**: see `modbus`'s
  [troubleshooting](MODBUS.md#troubleshooting): the order and the
  addresses are the same.

## Specification

This is the `modbusrtu` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `modbusrtu` collector reads registers and bits from Modbus RTU devices
(Modbus over Serial Line 1.02) on a serial port or through an RTU-over-TCP
gateway, and hands their values to the transforms as a JSON document. It
MUST need no module beyond the standard library and `golang.org/x/sys`,
MUST be opt-in (`request_type_modbusrtu`), and MUST send no function but 1,
2, 3 and 4.

| Key | Default | Rule |
| --- | --- | --- |
| `unit` | `1` | 1 to 247. |
| `read` | — | **Required.** `modbus`'s rules. |
| `serial.device` | — | **Required** with `serial`: an absolute, clean path, without a placeholder. |
| `serial.baud` | `19200` | One of 1200 to 230400 as listed. |
| `serial.parity` | `even` | `none`, `even` or `odd`. |
| `serial.stop_bits` | `1`, `2` with parity `none` | `1` or `2`. |
| `serial.rs485` | `false` | Linux alone. |

Of the common part it takes `unit`, `read`, `retry`, `allowed_targets` and
`denied_targets`, the last three not with `serial`; a static target's request
block takes `timeout` and `retry`.

- With `serial`, a target MUST be a unit, 1 to 247, or empty for `unit`;
  without it, `host:port` or `modbusrtu://host:port`, its port written, and
  MAY end in `/<unit>`. Anything else MUST be refused, a probe's with `400`
  before anything is sent.
- A serial port MUST be set to 8 data bits and the collector's speed,
  parity and stop bits, raw, and what it received before MUST be dropped.
  The scrapes of one port MUST take turns, one at a time, within their
  deadlines, and a frame MUST follow 3.5 characters of silence, 1.75ms
  above 19200 baud.
- A frame MUST be the unit, the function, the address, the quantity and the
  CRC-16 (0xA001, from 0xFFFF), low byte first. An answer MUST be taken only
  when its CRC matches and its unit and function are the request's, and it
  holds as many bytes as the registers or bits asked take; otherwise the
  scrape MUST fail, and an exception MUST be taken, as `modbus`'s are. An
  answer of
  the request's function whose byte count is not that MUST fail once its
  first three bytes are read, without waiting for the bytes the count
  says.
- The values and the document MUST be `modbus`'s. The deadline MUST bound
  the whole scrape, 10 seconds when none is set. The per-request `url` label
  MUST be `modbusrtu://host:port/<unit>` or `modbusrtu:<device>/<unit>`, and
  `http_method` `READ`.
