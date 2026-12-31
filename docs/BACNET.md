# BACnet

The `bacnet` request type reads properties of a building's devices over
BACnet/IP: the temperatures and setpoints of a controller, whether a fan
runs, a meter's power. It asks for them with ReadPropertyMultiple, reaches
MS/TP devices behind a BACnet router too, and hands their values to the
transforms as a JSON document.

It only reads: no service that writes or commands is in the code.

The type is opt-in: the default build and the published image leave it out
(see [Building with bacnet](#building-with-bacnet)).

## Building with bacnet

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=bacnet              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=bacnet -t exporter:bacnet .
go build -tags "$(sh tools/request-type-tags.sh '' '' bacnet)" .
```

The build tag is `request_type_bacnet`. A build without the type refuses a
configuration with a `bacnet` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it.
The type uses only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: ahu
    request:
      type: bacnet
      points:
        - name: supply_temp
          object: analog-input:3
        - name: supply_temp_flags
          object: analog-input:3
          property: status-flags
        - name: fan
          object: binary-value:12
    transform:
      type: jq
    metrics:
      - name: ahu_supply_temperature_celsius
        expression: .supply_temp
      - name: ahu_supply_temperature_fault
        expression: .supply_temp_flags[1]
      - name: ahu_fan_running
        expression: .fan
```

```text
/probe?collector=ahu&target=10.20.0.15
```

```json
{"errors": [], "fan": 1, "supply_temp": 18.5, "supply_temp_flags": [false, false, false, false]}
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `bacnet`. |
| `points` | — | **Required.** Up to 1000 [points](#points). |
| `points_per_request` | `20` | How many points one ReadPropertyMultiple asks for, 1 to 100. See [Limits](#limits). |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |

A probe takes `timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). The decoder is
`json`; use `jq`, `yq` or `python`.

## Points

| Key | Default | Notes |
| --- | --- | --- |
| `name` | — | **Required.** Letters, digits and `_`, not `errors`, unique among the collector's points. |
| `object` | — | **Required.** `type:instance`: the type by its name, such as `analog-input`, `analog-value`, `binary-input`, `binary-value`, `multi-state-value` or `device`, or by its number for another, such as `130:1`. |
| `property` | `present-value` | The property, by its name, such as `status-flags`, `out-of-service`, `units`, `object-name` or `reliability`, or by its number. |

A value is a number for a REAL, an unsigned, a signed or an enumerated
value (a binary object's `present-value` is 0 or 1, a multi-state one's
its state's number), `true` or `false` for a boolean, text for a character
string, a date or a time, `type:instance` for an object identifier, a list
of `true` and `false` for a bit string such as `status-flags` (in alarm,
fault, overridden, out of service), `null` for a null value or a date that
names no one day, such as the last of every month, and a list of them for a
property of several values, such as `priority-array`.

## The target

The target is the device's address: `host`, `host:port` or
`bacnet://host:port`, UDP port 47808. A device behind a BACnet router, as
an MS/TP controller behind its IP router, is the router's address with the
device's network number and its MAC address on that network in hex after
it: `bacnet://10.20.0.1/2001:0a` is MS/TP station 10 of network 2001.
Anything else after the port, a user and another scheme are refused with
`400` before anything is sent. Logs and labels show `bacnet://host:port`,
and the routed address after it.

## Static targets

A [static target](STATIC-TARGETS.md) of a `bacnet` collector is a device,
written as a probe's target is. Its `request` may set `timeout`.

## Discovering the devices

A `bacnet_who_is` source broadcasts a Who-Is, and each device whose I-Am
comes back within `wait` is a target: `bacnet://<address>:<port>`, and
`/<network>:<mac>` after it for a device behind a router, which
`global: true` asks too. The source is read by an exporter on its own, in
its static target file's `discovered_targets`
([Discovering targets](STATIC-TARGETS.md#discovering-targets)), as by the
target allocator, and only by a build with the `bacnet` type.

```yaml
discovered_targets:
  - name: ahu
    collector: ahu
    discovery:
      - bacnet_who_is:
          broadcast: 10.20.0.255
          global: true
        labels:
          device: __meta_bacnet_device_instance
```

| Key | Default | Notes |
| --- | --- | --- |
| `broadcast` | — | **Required.** Where the Who-Is is sent: the network's broadcast address, port 47808 when it names none. |
| `listen` | `0.0.0.0:47808` | The address the I-Am come to: many devices answer to BACnet's port whatever the Who-Is came from. |
| `global` | `false` | Ask the devices of every network, through the routers, as well as the local ones. |
| `wait` | `3s` | How long the I-Am are taken, shorter than `timeout`. |
| `refresh_interval` | `10m` | How often the Who-Is is sent. |
| `timeout` | `10s` | How long one ask may take. |

Each target has `__meta_bacnet_device_instance`, `__meta_bacnet_vendor_id`,
`__meta_bacnet_max_apdu`, `__meta_bacnet_network` and `__meta_bacnet_mac`
(empty for a device on IP), and `__meta_bacnet_address`, the address the
I-Am came from, or the device's own when a BBMD forwarded it. A Who-Is is a
broadcast, which no IP router passes on: the process that asks the source,
the allocator or an exporter on its own, must be on the devices' network,
or on one whose BBMD forwards it to theirs, and with the default `listen`
nothing else on its host may hold port 47808.

## Limits

A scrape ends at its deadline: the probe's `timeout` or the scrape timeout,
or 10 seconds when it has neither. A request no answer comes to is sent
again every 3 seconds, the standard's APDU timeout. An answer is never
segmented: a device whose answer to `points_per_request` points would not
fit one message aborts the request, which is then made again in halves, and
the scrape's later requests ask for as few points as were answered. A
`points_per_request` the device answers saves each scrape the refused
requests. A request refused for one of its points is made again in halves
too; a scrape does either 20 times at most.

## Errors and self-metrics

A point the device answers with an error does not fail the scrape: its value
is `null`, `errors` says why, and the other points are kept:

```text
point fan (binary-value:12 present-value): the device answered error class object, code unknown-object
```

A metric of a `null` value is left out, as its rule's
[`error_mode`](METRICS.md#when-a-metric-cannot-be-extracted) says, and the
collector's other metrics are exported. Export a flag as itself,
`.supply_temp_flags[1]`, 1 for `true` and 0 for `false`, and not as
`if .supply_temp_flags[1] then 1 else 0 end`, which is 0 for one that could
not be read too. A rule such as `.errors | length` tells a partial answer
apart. Some devices refuse a whole request, with an error, a reject or an
abort, for one point that is unknown or whose value does not fit a message:
the request is made again in halves, and that point alone is `null`. Past
the 20 times a scrape does so, every point of a refused request is `null`,
under one error naming them by number.

The scrape fails when no point could be read. So does a device that does not
know ReadPropertyMultiple (`unrecognized-service`), a router that has no route to the
network (`a router has no route to network 2001`), and no answer by the
deadline (`no answer to 3 requests sent`). With the `types.bacnet`
[self-metric group](SELF-METRICS.md#groups), on by default,
`http_exporter_bacnet_requests_total`, `http_exporter_bacnet_resends_total`
and `http_exporter_bacnet_point_errors_total` count the requests sent, those
sent again, and the points answered with an error. With
`web.self_metrics.groups.per_request`, a scrape is labelled with
`bacnet://host:port` and `READ`.

## Limitations

- BACnet/IP only; BACnet/Ethernet and a foreign device's registration with
  a BBMD are not spoken. MS/TP devices are reached through their router.
- No segmented answer is taken, and no array index is asked for: a
  property is read whole.
- A property made of tagged parts, such as a date range or a schedule, is
  not read: it is `null`, and among the `errors`. So is a text in a
  character set other than UTF-8, UCS-2 and ISO 8859-1.
- Nothing is written, subscribed to or commanded.

## Troubleshooting

- **`no answer to 3 requests sent`**: the device is not at that address or
  port, a firewall drops UDP 47808, or, for a routed target, the network or
  the MAC is not the device's.
- **`unknown-object`, `unknown-property`**: the object or the property is
  not the device's; a vendor's tool, or the device object's `object-list`,
  lists them.
- **`segmentation not supported`**, an abort, for one point: its value does
  not fit one message, as a long `object-list`; it cannot be read. On a debug
  run's timeline, for a whole request: a lower `points_per_request` spares
  the device the refused requests.
- **Discovery finds nothing**: the Who-Is did not reach the network, or the
  I-Am went to a port another program holds.

## Specification

This is the `bacnet` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `bacnet` collector reads properties of BACnet/IP devices (ANSI/ASHRAE
135, Annex J) with ReadPropertyMultiple and hands their values to the
transforms as a JSON document. It MUST need nothing outside Go's standard
library, MUST be opt-in (`request_type_bacnet`), and MUST send no confirmed
service but ReadPropertyMultiple.

| Key | Default | Rule |
| --- | --- | --- |
| `points` | — | **Required.** 1 to 1000 points. |
| `points[].name` | — | **Required.** Letters, digits and `_`, not starting with a digit, not `errors`, unique. |
| `points[].object` | — | **Required.** `type:instance`, the type a name the type knows or 0 to 1023, the instance 0 to 4194303. |
| `points[].property` | `present-value` | A name the type knows or a number. |
| `points_per_request` | `20` | 1 to 100. |

Of the common part it takes `allowed_targets` and `denied_targets`; a
static target's request block takes `timeout`.

- A target MUST be `host`, `host:port` or `bacnet://host:port`, port 47808,
  and MAY end in `/<network>:<mac>`, the network 1 to 65534 and the MAC 1
  to 7 bytes in hex; anything else MUST be refused, a probe's with `400`
  before anything is sent.
- A scrape MUST send one ReadPropertyMultiple for each `points_per_request`
  points in the collector's order, over UDP from a socket of its own,
  routed to the network and MAC when the target names them, saying that it
  takes no segmented answer of more than 1476 bytes. A request MUST be sent
  again every 3 seconds while no answer comes, until the deadline.
- An answer MUST be taken only when it answers the request's invoke ID and,
  for a routed target, comes from the routed address. Its results MUST be
  the points asked, in their order. A point answered with an error, or whose
  value is made of tagged parts, a text of a character set other than UTF-8,
  UCS-2 and ISO 8859-1, or of a type BACnet does not define, MUST be `null`
  and among `errors`, naming the point; and the other points MUST be kept.
  The scrape MUST fail, naming the first, when every point is so.
- A request answered with an Error, a Reject or an Abort PDU, or with a
  segmented answer, MUST be made again in halves, at most 20 times a scrape,
  and a point refused alone MUST be `null` and among `errors`; so MUST every
  point of a refused request that is not made again, as one error. Once both
  halves of a request whose answer did not fit were answered, the scrape's
  later requests MUST ask for no more points than a half. A Reject of an
  unrecognized service and a router's Reject-Message-To-Network MUST fail the
  scrape, naming what failed.
- The answer MUST be a JSON document with each point's value under its
  name, as [Points](#points) says, and `errors`, a list of sentences, empty
  when every point was read; a REAL or Double that is no number MUST
  be `null`. The decoder MUST be `json`.
- The deadline MUST bound the whole scrape, 10 seconds when none is set.
  The per-request `url` label MUST be `bacnet://host:port`, with the routed
  address after it, and `http_method` `READ`.
- The `bacnet_who_is` source MUST send one Who-Is, global when
  `global`, to `broadcast`, and take the I-Am that reach `listen` within
  `wait`, each device once; a forwarded I-Am's target MUST be the address
  of the device that sent it, not the BBMD's.
