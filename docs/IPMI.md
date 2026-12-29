# IPMI

The `ipmi` request type asks a server's BMC (its baseboard management
controller, such as an iDRAC, an iLO, an XClarity or a Supermicro BMC)
over IPMI 2.0 on the LAN for what it watches of the hardware. It hands the
answers to the transforms as one JSON document:

- every sensor the BMC describes, with its value in its unit and its
  state: temperatures, fans, voltages, currents, power supplies, memory;
- the chassis: whether it is powered on, power and cooling faults, drive
  faults and intrusion;
- the BMC itself: its firmware and IPMI version and who made it;
- the event log (SEL): how many entries it holds and how much room is
  left, and, with `sel_entries`, its entries;
- with DCMI, the watts the server draws.

That is what [ipmi_exporter](https://github.com/prometheus-community/ipmi_exporter)
reads with FreeIPMI, here with nothing to install and no command run:
[examples/ipmi](../examples/ipmi/config.yaml) writes its series under its
names. A newer BMC that also serves Redfish, IPMI's HTTP successor, can be
read with an `http` collector instead.

The type is opt-in: the default build and the published image leave it out
(see [Building with ipmi](#building-with-ipmi)).

## Building with ipmi

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=ipmi              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=ipmi -t exporter:ipmi .
go build -tags "$(sh tools/request-type-tags.sh '' '' ipmi)" .
```

The build tag is `request_type_ipmi`. A build without the type refuses a
configuration with an `ipmi` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: bmc
    request:
      type: ipmi
      username: monitor
      password_file: /etc/exporter/ipmi-password
    transform:
      type: jq
    metrics:
      - name: ipmi_sensor_value
        items: '.sensors[] | select(.value != null)'
        expression: .value
        labels:
          - name: name
            expression: .name
          - name: type
            expression: .type
      - name: ipmi_chassis_power_on
        expression: .chassis.power_on
      - name: ipmi_dcmi_power_consumption_watts
        expression: .power.current_watts
```

```sh
curl 'http://localhost:8080/probe?collector=bmc&target=bmc1.example.com'
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `ipmi`. |
| `username` | — | **Required.** The BMC's user the session is opened as, at most 16 bytes. |
| `password_file` | — | **Required.** The file of the user's password, read at each scrape, at most 20 bytes. It is never sent: the login proves it ([The session](#the-session)). |
| `cipher_suite` | `17` | `17`, RAKP-HMAC-SHA256 with HMAC-SHA256-128 and AES-CBC-128, or `3`, the same over SHA-1, for a BMC without 17. |
| `privilege` | `user` | The session's privilege level: `user`, `operator` or `administrator`. Every read needs `user` at most. |
| `kg_file` | — | The file of the BMC key of a BMC set up with one (two-key login), at most 20 bytes, written as they are or as `0x` and hexadecimal digits. |
| `reports` | all but `sel_entries` | What a scrape asks for: `sensors`, `chassis`, `sel`, `power` and `sel_entries`, the event log's entries ([The event log](#the-event-log)). Get Device ID is always asked. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on the address the datagrams are sent to. |

The decoder is `json`, and the transform `jq`, `yq` or `python`.

Give the exporter a user of its own on the BMC, at the `User` privilege
level: it reads and changes nothing.

## The session

A scrape opens an RMCP+ session, IPMI 2.0's, with the BMC on UDP port 623.
The Open Session request names the cipher suite; the four RAKP messages
then prove that each side knows the user's password without sending it, and
make the session's keys, from the password or, with `kg_file`, from the BMC
key. Every message after them is signed and encrypted with those keys.
The session opens at the `user` level, and a `privilege` above it is asked
for with Set Session Privilege Level. The session is closed when the scrape
ends, even one that ended at its deadline or was cancelled: a BMC keeps a
session that is not closed until it times out, and many keep few.

A request that gets no answer within a second is sent again, three sends
in all at most, within the scrape's deadline. Each send takes the next session
sequence number: a BMC drops a number it has seen, as it would a request
whose answer alone was lost.

## The sensors

The BMC's Sensor Data Record (SDR) repository describes each sensor: its
number, its name, its type, and how its raw reading converts to a value in
its unit. A scrape reads the repository, then asks each sensor for its
reading with Get Sensor Reading.

The repository takes several requests a record to read and rarely changes,
so the records read are kept, by collector and BMC, and a scrape asks for
the readings alone while the repository's record count and the times of
its last addition and erase stay the same. `sdr_from_cache` says which a
scrape did. A BMC that does not date its repository's changes has it read
at every scrape. A record the BMC lists and then refuses to give is one of
`errors`, and the other records' sensors are read. What is kept of a BMC not scraped for an hour is dropped,
as is the least recently scraped past 1,000 of them, and one
more for each static target, or past 400,000 records
of all of them.

A **threshold** sensor (`reading_type` `threshold`) has a `value` in its
`unit` and a `state`: `nominal`; `warning` past a non-critical threshold;
`critical` past a critical or a non-recoverable one. Its value is `null`
when its record gives no conversion (a non-linear sensor). A **discrete**
sensor, whose `reading_type` is `discrete`, `sensor_specific` or `oem`, has
`states` instead, the states it asserts, a bit each, as § 42 of the IPMI
specification numbers them for its `type`: a power supply's bit 0 is
presence, bit 1 a failure.

A sensor that the BMC does not scan now, or whose reading it marks
unavailable, as an empty slot's, is listed with `available` false and no
value. A sensor of another controller than the BMC is listed with an
`error` saying so: reading it takes bridging, which the type does not do.

## The event log

With `sel_entries` in `reports`, a scrape reads the event log's entries
(Get SEL Entry), and `sel` lists the newest 100 of them, the newest first,
in `events`, and counts every entry by sensor type in
`events_by_sensor_type`. An event the BMC logs, such as a memory error, a
fan below its critical threshold or a power supply's failure, shows there
until the log is cleared, whenever it happened between two scrapes:

```json
"sel": {"entries": 3, "free_bytes": 4096, "overflow": false, "last_add_timestamp": 1700000050, "last_erase_timestamp": 1699000000,
  "events": [
    {"record_id": 2, "timestamp": 1700000050, "type": "system", "sensor_type": "temperature", "sensor_type_code": 1, "sensor_number": 1,
     "sensor": "CPU Temp", "event_type": "threshold", "event_type_code": 1, "assertion": true, "offset": 9, "severity": "critical"},
    {"record_id": 1, "timestamp": 1700000000, "type": "system", "sensor_type": "memory", "sensor_type_code": 12, "sensor_number": 16,
     "sensor": "DIMM1", "event_type": "sensor_specific", "event_type_code": 111, "assertion": true, "offset": 3, "severity": ""}
  ],
  "events_by_sensor_type": [
    {"sensor_type": "memory", "events": 1, "assertions": 1, "critical": 0, "newest_timestamp": 1700000000},
    {"sensor_type": "temperature", "events": 1, "assertions": 1, "critical": 1, "newest_timestamp": 1700000050}
  ]}
```

- `type` is `system` for a system event, `oem_timestamped` or `oem` for a
  vendor's record, of which nothing more is read.
- `sensor` is the name of the BMC's sensor of `sensor_number`, when
  `sensors` was read too; else `""`.
- `event_type` is `threshold`, `discrete`, `sensor_specific` or `oem`, and
  `offset` the state of that type the event is of, as § 42 of the IPMI
  specification numbers them for the sensor type: a memory sensor's
  offset 0 is a correctable ECC error, 1 an uncorrectable one.
  `assertion` is false for the end of a state.
- `severity` is a threshold event's: `warning` past a non-critical
  threshold, `critical` past a critical or non-recoverable one. Other
  events say no severity, and it is `""`.
- `timestamp` is `null` for an OEM record without one and for an event
  logged before the BMC's clock was set.

A rule alerts on new entries, such as on
`events_by_sensor_type[] | select(.sensor_type == "memory") | .events`
going up.

Get SEL Entry reads one entry a request, so the entries read are kept, by
collector and BMC, as the sensors' records are: a scrape reads none while
the log's entry count and the times of its last addition and erase stay
the same, and only those added since, from the last one kept on, while its
last erase stays the same. A log that the BMC overwrote, dropping its
oldest entries for new ones once full, that holds fewer entries than are
kept, or that no longer holds the last one kept, is read again whole. A BMC that does not date its log's changes
has it read whole at every scrape. A log is read for at most 4,096
entries.

## The document

```json
{
  "host": "bmc1.example.com",
  "port": 623,
  "address": "192.0.2.10:623",
  "cipher_suite": 17,
  "privilege": "user",
  "device": {"device_id": 32, "device_revision": 1, "firmware_revision": "3.45", "ipmi_version": "2.0", "manufacturer_id": 674, "product_id": 256},
  "chassis": {"power_on": true, "power_overload": false, "power_interlock": false, "power_fault": false, "power_control_fault": false,
              "power_restore_policy": "previous", "intrusion": false, "front_panel_lockout": false, "drive_fault": false, "cooling_fault": false},
  "sensors": [
    {"name": "CPU Temp", "number": 1, "type": "temperature", "type_code": 1, "entity": "3.1", "reading_type": "threshold",
     "available": true, "value": 45, "unit": "degrees C", "state": "nominal", "states": null, "error": ""},
    {"name": "PSU Status", "number": 4, "type": "power_supply", "type_code": 8, "entity": "10.1", "reading_type": "sensor_specific",
     "available": true, "value": null, "unit": "unspecified", "state": null, "states": 1, "error": ""}
  ],
  "sdr_from_cache": true,
  "sel": {"entries": 12, "free_bytes": 4096, "overflow": false, "last_add_timestamp": 1611665408, "last_erase_timestamp": null},
  "power": {"current_watts": 230, "minimum_watts": 100, "maximum_watts": 300, "average_watts": 180, "period_seconds": 1, "active": true},
  "errors": [],
  "duration_seconds": 0.12
}
```

- `device` is Get Device ID's answer. `manufacturer_id` is the IANA
  enterprise number of the maker: 674 Dell, 11 HPE, 10876 Supermicro,
  2 IBM and 19046 Lenovo.
- `chassis` is Get Chassis Status's. `power_restore_policy` is
  `always_off`, `previous`, `always_on` or `unknown`.
- Each sensor's `type` names its sensor type (`temperature`, `voltage`,
  `current`, `fan`, `power_supply`, `power_unit`, `memory`, `drive_slot`,
  …), and `type_code` is its number. `entity` is the entity ID and its
  instance, such as `3.1`, the first processor. `unit` is ipmitool's name
  of it: `degrees C`, `Volts`, `Amps`, `Watts`, `RPM`, `percent`, ….
- `sel` is Get SEL Info's: the timestamps are the BMC clock's Unix seconds,
  `null` when it does not know them (0 or 0xffffffff). Its `events` and
  `events_by_sensor_type` are `null` without `sel_entries`.
- `power` is DCMI's Get Power Reading's, `null` on a BMC without DCMI or
  with its power management off. `period_seconds` is the window the
  minimum, maximum and average are of.
- Each of `device`, `chassis`, `sensors`, `sel` and `power` is `null` when
  `reports` leaves it out, or when the BMC refused its read, which `errors`
  then says.

## The target

A probe's target is the BMC: `host`, `host:port` or `[v6]:port`, port 623
when left out. A scheme, a path or a user is refused with `400` before
anything is sent, and a static target's when it loads: the user is
`username`. Logs and the per-request self-metrics
show it as `ipmi://host:port`.

## Static targets

A [static target](STATIC-TARGETS.md) of an `ipmi` collector names the BMC,
`host` or `host:port`, and may set `timeout` under its `request`:

```yaml
interval: 1m
targets:
  - name: rack1_server3
    collector: bmc
    target: bmc-r1-s3.example.com
```

## Limits

A scrape is bounded by its deadline: the probe's `timeout`, the scrape's
own, 30 seconds when neither is set. A BMC answers each request with a
datagram, a repository is read for at most 4,096 records, an event log
for at most 4,096 entries, and no response limit applies.

Many BMCs keep only a few sessions open at once. A scrape closes its own,
but scraping one BMC from several exporters, or very often, can take them
all from the BMC's own users.

## Errors and self-metrics

A session that does not open, a request the BMC stops answering, and a
socket that fails each fail the scrape in the `ipmi` stage, which follows
`error_handling.on_fetch_error`, naming the BMC:

- `no answer to Open Session from 192.0.2.10:623 before the deadline, sent
  3 times`: the BMC is unreachable, UDP 623 is filtered, or IPMI over LAN is
  off;
- `reading the answer to Open Session from 192.0.2.10:623: read udp …:
  connection refused`: the host answers that nothing listens on UDP 623,
  as when IPMI over LAN is off or the target is the server, not its BMC;
- `answered RAKP 1 with a code the password of request.password_file does
  not make`: the password is not the user's;
- `refused RAKP 1: unauthorized name`: the BMC has no such user;
- `refused Open Session: no cipher suite match with the proposed security
  algorithms`: set `cipher_suite` to the other one;
- `refused RAKP 1: invalid role`: the user may not have `privilege`;
- `answered RAKP 3 with an integrity check value the session's key does not
  make`: `kg_file` is not the BMC's key.

A read the BMC refuses with a completion code is one of the document's
`errors`, such as `answered Get Chassis Status with completion code 0xd4,
insufficient privilege level`, and leaves its part `null`; the other reads
are made. A host that the target lists refuse counts in
`http_exporter_targets_refused_total` and is answered `403`. Transforms see
no status (`$status` is `null`, and Python's `response.status_code` is
`None`) and the header `Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows the session with how it
ended:

```text
Requests
  1. RMCP+ ipmi://bmc1.example.com:623 -> 42 sensors, 0 errors in 120ms
     Ipmi-Reads: sensors,chassis,sel,power
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a scrape is labelled `url="ipmi://bmc1.example.com:623"` and
`http_method="RMCP+"`.

## Limitations

- **IPMI 2.0 only.** IPMI 1.5 sessions, whose logins send the password in
  the clear or as its MD5, are not spoken; every BMC of the last fifteen
  years speaks 2.0.
- **Cipher suites 3 and 17.** Suites without encryption or integrity are
  not offered.
- **No bridging.** A sensor of a satellite controller, which the BMC reads
  for a console only by bridging, is listed without a reading.
- **System events and OEM records alone.** An OEM record is listed by its
  type, and its vendor's data is not read.
- **No OEM commands.** Vendors' own readings, such as some power meters,
  are read only as far as the standard sensors carry them.
- **Read-only.** No command that changes the server, its power or the
  BMC is sent.

## Troubleshooting

- **No answer to Open Session.** Check that IPMI over LAN is enabled on the
  BMC (often off by default), that UDP 623 reaches it, and that the target
  is the BMC's address, not the server's.
- **A password the BMC does not take.** IPMI 2.0 passwords are at most 20
  bytes; some BMCs keep a 16-byte limit for IPMI even where the web
  interface takes longer ones. Set a shorter password for the user.
- **`insufficient privilege level` among `errors`, or each sensor's
  `error`.** The user's privilege on the LAN channel is below what the
  read needs; give the user `user` or higher there, or set `privilege` to
  the level the user has.
- **Too many sessions.** A BMC that refuses Open Session with `insufficient
  resources to create a session` has all its sessions taken, by other
  consoles or by scrapes that ended without closing theirs; they free
  themselves after the BMC's session timeout.

## Specification

This is the `ipmi` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `ipmi` collector opens an IPMI 2.0 session (RMCP+) with the probe's
`target`, a BMC, over UDP, asks it what the collector reads, and hands the
answers to the transforms as a JSON document. It MUST need nothing outside
Go's standard library, MUST be opt-in, built only under the tag
`request_type_ipmi`, and MUST send no command that changes the server or
the BMC.

| Key | Default | Rule |
| --- | --- | --- |
| `username` | — | Required; at most 16 bytes, no control character. |
| `password_file` | — | Required of a request that is made. Read at each scrape; an unreadable or empty file, or a password past 20 bytes, MUST fail the scrape. |
| `cipher_suite` | `17` | `17` or `3`; anything else refused at load. |
| `privilege` | `user` | `user`, `operator` or `administrator`; anything else refused at load. |
| `kg_file` | — | Read at each scrape: `0x` and hexadecimal digits are the bytes they spell, else the file's text; an unreadable or empty file, digits that are not hexadecimal, or a key past 20 bytes MUST fail the scrape. |
| `reports` | all but `sel_entries` | One or more of `sensors`, `chassis`, `sel`, `power` and `sel_entries`, each once. |
| `allowed_targets`, `denied_targets` | — | As for `http`, the host's name before the session and the address the UDP socket is connected to before anything is sent (§ 26.1). |

- Any other request key, and a placeholder in `username`, `password_file`
  or `kg_file`, MUST be refused at load. A probe MUST take `timeout` and
  `param_<name>` parameters, and a static target's request block `timeout`.
- A target MUST be `host`, `host:port` or `[v6]:port`, port 623 when left
  out. A scheme, a path, a query, a user and a port outside 1–65535 MUST be
  refused, a probe's with `400` before
  anything is sent and a static target's at load.
- The session MUST be opened as IPMI 2.0 § 13 has it: an Open Session
  request naming a random remote console session ID and the cipher suite's
  algorithms (17: RAKP-HMAC-SHA256, HMAC-SHA256-128, AES-CBC-128; 3:
  RAKP-HMAC-SHA1, HMAC-SHA1-96, AES-CBC-128) and the privilege, then RAKP 1
  with a random 16-byte number, the privilege with name-only lookup, and
  the user. The answer to Open Session MUST name the same algorithms. RAKP
  2's key exchange authentication code MUST be verified with the password
  before RAKP 3 is sent, and RAKP 4's integrity check value with the
  session integrity key, made with the BMC key, or the password without
  one. K1 and K2 MUST be the HMAC of the session integrity key over 20
  bytes of 1 and of 2. A status other than success MUST fail the scrape,
  naming it and, for an unknown user, a suite not offered or a refused
  privilege, the key to change. A refusal that ends before the console's
  session ID MUST be read as one that has it.
- Every request after RAKP 4 MUST be an IPMI message to the BMC (address
  0x20) from software ID 0x81, with its session sequence number counted on
  from 1, its payload encrypted with AES-CBC-128 under K2's first 16 bytes
  and a random IV, and the datagram signed with K1, truncated to 12 bytes
  (suite 3) or 16 (suite 17). An answer MUST be taken only when it names the
  remote console session ID, is signed and encrypted, its code verifies,
  its payload decrypts with a well-formed pad, its checksums add up, and its
  network function, command and request sequence number are the request's;
  any other datagram MUST be ignored.
- A privilege above `user` MUST be asked for with Set Session Privilege
  Level after RAKP 4; its refusal MUST fail the scrape. The session MUST be
  closed with Close Session at the end of the scrape, even after its
  deadline or its cancellation, waiting for the answer a second at most.
- A request not answered within a second MUST be sent again, three times
  in all at most, each send under the next session sequence number and the
  same request sequence number, an answer to any of them taken; the last
  MUST wait until the
  scrape's deadline — the probe's `timeout`, the scrape's own, 30 seconds
  when neither is set. When the deadline comes first, the scrape MUST fail
  wrapping `context.DeadlineExceeded`, saying what was not answered, how
  many times it was sent, and how many datagrams were ignored and why the
  last one was. A scrape cancelled before its deadline MUST fail wrapping
  `context.Canceled`. An error of the socket, as when the host answers that
  nothing listens on the port, MUST fail it at once, whatever read it
  came in.
- A scrape MUST ask Get Device ID, then, as `reports` lists them, Get Chassis
  Status; the SDR repository and Get Sensor Reading of each sensor; Get SEL
  Info; with `sel_entries`, Get SEL Info, unless `sel` asked it, and the
  log's entries, none when Get SEL Info was refused; and DCMI Get Power Reading of the system's power
  statistics. A
  completion code other than success MUST NOT fail the scrape: it MUST be
  among `errors`, naming the command and the code, and leave its part
  `null`. DCMI Get Power Reading answered invalid command, invalid data
  field, not supported in the present state or sub-function disabled MUST
  leave `power` `null` and be no error.
- A repository whose record count is 0 MUST give no sensor, unread. Any
  other MUST be read under a reservation, from record 0 until
  a next record ID of 0xffff, each record's 5-byte header first and its body
  then at once, or in parts of 16 bytes once the BMC answered that it cannot
  return as many. A cancelled reservation MUST be taken again and the record
  read anew, five reservations at most; a record ID met twice, or more than
  4,096 records, MUST fail the read. A record whose header was read and
  whose body the BMC refuses with a completion code MUST be passed over and
  be among `errors`, at the scrapes that use the records kept too; a refused
  header MUST fail the read. What was read MUST NOT be kept when the code of a
  refusal is of a passing state: 0xc0, 0xc3, 0xce, 0xd0, 0xd1 or 0xd2. At most
  10 refusals MUST be named, and the rest counted. Full and compact sensor records MUST
  give their sensors, a compact record shared by several each of them,
  numbered on and named with the record's numeric or alphabetic suffix;
  other records MUST be passed over.
- The records read MUST be kept by collector and target with the
  repository's record count and the timestamps of its last addition and
  erase, and a scrape MUST NOT read them again while those three are the
  same; a repository whose timestamps are both 0 or 0xffffffff MUST be read
  at every scrape. What is kept of a target not read for an hour MUST be
  dropped, and past 1,000 targets, and one more for each static target,
  or 400,000 records of all of them, the
  least recently read.
- The log's entries MUST be read with Get SEL Entry, reservation 0, offset
  0 and 0xff bytes, from record 0 until a next record ID of 0xffff; a
  record ID met twice, or more than 4,096 entries, MUST fail the read.
  The entries read MUST be kept by collector and target with the log's
  entry count and the timestamps of its last addition and erase, and
  dropped as the repository's records are. A scrape MUST read no entry
  while those three are the same; while the erase is the same and no more
  entries are kept than the log holds, it MUST read the last entry kept
  for its next record ID and the entries from there on, and read the log
  whole again when it then holds another count than Get SEL Info said, or
  when the BMC refuses the last entry kept. A
  log whose timestamps are both 0 or 0xffffffff MUST be read whole at
  every scrape.
- An entry of record type 0x02 MUST be a `system` event: its timestamp,
  the generator's address and LUN, the sensor type and number, the event
  direction, the event type and the event data's first byte's low four
  bits, its offset. Types 0xc0 to 0xdf MUST be `oem_timestamped`, with
  their timestamp, and 0xe0 to 0xff `oem`, without. A timestamp of
  0xffffffff, or below 0x20000000, MUST be `null`. A threshold event's
  severity MUST be `warning` for offsets 0, 1, 6 and 7 and `critical` for
  the others; `sensor` MUST be the name of the sensor of the event's
  number and LUN when the generator is the BMC (0x20) and the sensors were
  read in the scrape.
- A threshold sensor's value MUST be the record's L[(M·x + B·10^K1)·10^K2],
  x read as unsigned, one's or two's complement as the record says, and
  `null` for a non-linear sensor or a record without an analog reading; its
  state MUST be `critical` at or past a critical or non-recoverable
  threshold, `warning` at or past a non-critical one, else `nominal`. A
  discrete sensor's `states` MUST be the 15 state bits of the answer. A
  sensor the BMC does not scan, whose reading is unavailable, or that the
  BMC answers not present, illegal for the sensor or not supported in the
  present state, MUST be `available` false without a value; one of an owner
  other than the BMC MUST NOT be asked and MUST carry an `error`.
- The answer MUST be a JSON document of `host`, `port`, `address`,
  `cipher_suite`, `privilege`, `device` (`device_id`, `device_revision`,
  `firmware_revision`, `ipmi_version`, `manufacturer_id`, `product_id`),
  `chassis` (`power_on`, `power_overload`, `power_interlock`,
  `power_fault`, `power_control_fault`, `power_restore_policy`,
  `intrusion`, `front_panel_lockout`, `drive_fault`, `cooling_fault`),
  `sensors` (each `name`, `number`, `type`, `type_code`, `entity`,
  `reading_type`, `available`, `value`, `unit`, `state`, `states` and
  `error`, in the repository's order), `sdr_from_cache`, `sel` (`entries`,
  `free_bytes`, `overflow`, `last_add_timestamp`, `last_erase_timestamp`,
  and, `null` without `sel_entries`, `events`, the newest 100 entries,
  the newest first, each `record_id`, `timestamp`, `type`, `sensor_type`,
  `sensor_type_code`, `sensor_number`, `sensor`, `event_type`,
  `event_type_code`, `assertion`, `offset` and `severity`, and
  `events_by_sensor_type`, the system events of every entry by sensor
  type, each `sensor_type`, `events`, `assertions`, `critical` and
  `newest_timestamp`, sorted by sensor type),
  `power` (`current_watts`, `minimum_watts`, `maximum_watts`,
  `average_watts`, `period_seconds`, `active`), `errors` and
  `duration_seconds`. Nothing of the password or the keys MUST be in it, in
  a failure or in a debug report.
- The decoder MUST be `json`, as for `grpc`; another decoder, and a
  transform other than `jq`, `yq` and `python`, MUST be refused at load.
- A failure MUST be reported in the `ipmi` stage. A debug probe's request
  section MUST show `RMCP+`, `ipmi://host:port` and the reads, with the
  number of sensors and errors, or the error, as its outcome. The per-request
  `url` label MUST be `ipmi://host:port`, and `http_method` MUST be
  `RMCP+`.
- `--dry-run` MUST warn of a password or key file a scrape would fail on.
