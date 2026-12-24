# SNMP agents

The `snmp` request type reads an SNMP agent, as snmp_exporter does: a
switch, a router, a firewall, a UPS, a printer, or a server's `snmpd`. A
collector names the objects that it reads one by one, such as
`sysUpTime.0`, and the tables that it walks whole, such as the interface
table, each by a name of its own and its numeric identifier. The exporter
asks the agent over UDP, with SNMP v1, v2c or v3, and hands the transforms a
JSON document of what it answered, which `jq`, `yq` or `python` turn into
series.

MIBs are not read. The names in the document are the collector's and the
numbers are the agent's, so the type needs neither net-snmp nor a MIB
directory. A MIB, or `snmptranslate -On`, gives the number for a name once,
when the collector is written
([Finding an object's number](#finding-an-objects-number)).

It needs nothing outside Go's standard library.

## A collector

A switch's uptime and name, and each interface's state, speed and traffic,
over SNMP v2c:

```yaml
collectors:
  - name: switch
    request:
      type: snmp
      community_file: /etc/exporter/snmp-community
      get:
        sysUpTime: 1.3.6.1.2.1.1.3.0
        sysName: 1.3.6.1.2.1.1.5.0
      walk:
        interfaces:
          ifDescr: 1.3.6.1.2.1.2.2.1.2
          ifOperStatus: 1.3.6.1.2.1.2.2.1.8
          ifHighSpeed: 1.3.6.1.2.1.31.1.1.1.15
          ifHCInOctets: 1.3.6.1.2.1.31.1.1.1.6
          ifHCOutOctets: 1.3.6.1.2.1.31.1.1.1.10
    transform:
      type: jq
    metrics:
      - name: snmp_uptime_seconds
        description: How long the agent has been up
        expression: .get.sysUpTime.value / 100
        labels:
          - name: sys_name
            expression: .get.sysName.value
      - name: if_up
        description: 1 when the interface is up
        items: .walk.interfaces[]
        expression: 'if .ifOperStatus == 1 then 1 else 0 end'
        labels:
          - name: interface
            expression: .ifDescr
      - name: if_speed_bits_per_second
        items: .walk.interfaces[]
        expression: .ifHighSpeed * 1000000
        labels:
          - name: interface
            expression: .ifDescr
      - name: if_in_octets_total
        type: counter
        items: .walk.interfaces[]
        expression: .ifHCInOctets
        labels:
          - name: interface
            expression: .ifDescr
      - name: if_out_octets_total
        type: counter
        items: .walk.interfaces[]
        expression: .ifHCOutOctets
        labels:
          - name: interface
            expression: .ifDescr
```

```text
/probe?collector=switch&target=switch-1.example.com
```

The scrape reads the objects of `get` with a Get, walks each column of
`walk` with GetBulk, and answers:

```json
{
  "get": {
    "sysName": {"type": "OctetString", "value": "switch-1"},
    "sysUpTime": {"type": "TimeTicks", "value": 12345600}
  },
  "walk": {
    "interfaces": [
      {"index": "1", "ifDescr": "Gi0/1", "ifOperStatus": 1, "ifHighSpeed": 1000, "ifHCInOctets": 9123456789, "ifHCOutOctets": 811223344},
      {"index": "2", "ifDescr": "Gi0/2", "ifOperStatus": 2, "ifHighSpeed": 1000, "ifHCInOctets": 0, "ifHCOutOctets": 0}
    ]
  },
  "version": "2c",
  "address": "192.0.2.10:161",
  "requests": 6,
  "duration_seconds": 0.042
}
```

- `get` has each object the agent has, by its name: its `type` and its
  `value`. An object the agent does not have (`noSuchObject`,
  `noSuchInstance`, or v1's `noSuchName`) is left out, so a rule of it is a
  [missing value](METRICS.md#when-a-metric-cannot-be-extracted)
  rather than a failed scrape.
- `walk` has each table, by its name: its rows, in the order of their
  index, each the `index` and the value of each column the agent has of
  that row. The columns are merged by the index, the numbers after the
  column's identifier, so `ifDescr` comes beside `ifHCInOctets` in one row,
  as snmp_exporter's `lookups` would join them. A row a column lacks has no
  key of that column.
- `version` is `1`, `2c` or `3`; `address` the agent's address the
  requests went to; `engine_id`, of v3, the agent's engine in hexadecimal;
  `requests` how many requests the scrape sent, each sent again counted
  again; `duration_seconds` the whole scrape.

How a value is written:

| SNMP type | In the document |
| --- | --- |
| INTEGER, Counter32, Gauge32, Unsigned32, Counter64 | a number, every digit of it, a Counter64 near 2^64 included |
| TimeTicks | a number of hundredths of a second, as the agent counts them: `/ 100` makes seconds |
| OCTET STRING | text, when it is UTF-8 with no control character but a tab and line ends; otherwise its bytes in hexadecimal by colons, `00:1a:2b:3c:4d:5e`, as a MAC address is written |
| OBJECT IDENTIFIER | dotted: `1.3.6.1.4.1.9.1.1208` |
| IpAddress | dotted: `192.0.2.1` |
| Opaque | the number of a float or a double, as net-snmp writes them; anything else in hexadecimal |
| NULL | `null` |

Some agents answer a number or an address with no byte in it: it is `null`
too, and an identifier of none is `0.0`.

`hex` names the objects of `get`, and the `table.column`s of `walk`, whose
bytes are written in hexadecimal even when they read as text. Otherwise, a
MAC address whose bytes happen to be printable is written as the letters
that they spell.

```yaml
      hex: [interfaces.ifPhysAddress]
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `snmp`. |
| `snmp_version` | `2` | `1`, `2` for v2c, or `3`. See [Versions and accounts](#versions-and-accounts). |
| `community_file` | none | With `1` and `2`, **required**: the file of the community the agent answers to. |
| `username`, `security_level`, `auth_protocol`, `auth_password_file`, `priv_protocol`, `priv_password_file`, `context_name` | none | With `3`: the user and its security. See [SNMPv3](#snmpv3). |
| `get` | none | The objects read one by one: a name of yours, letters, digits and `_`, and the object's numeric identifier, a leading dot or not; one of two arcs, which YAML reads as a number, is quoted, `"1.3"`. At most 256. |
| `walk` | none | The tables read whole: a name of yours, and its columns, each a name and the column's identifier. At most 32 tables, of 64 columns each; a column may not be named `index`. One of `get` and `walk` is required. |
| `hex` | none | Names of `get` and `table.column` of `walk` written in hexadecimal whatever they hold. |
| `max_repetitions` | `25` | With `2` and `3`, how many values a GetBulk of a walk asks for, 1 to 255. Not with `1`, which has no GetBulk. |
| `request_timeout` | `1s` | How long each request waits for its answer before it is sent again, at least `10ms`. |
| `retries` | `1` | How many times a request unanswered is sent again, 0 to 5. |
| `walk_limit` | `10000` | The most values a column of a walk may have, 1 to 1000000. |
| `max_response_bytes` | `10MiB` | The most bytes of the document: see [Limits](#limits). |
| `allowed_targets`, `denied_targets` | none | The agents the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on the socket. |

No other request key applies, and setting one is a startup error. The
decoder is `json`, left out or written, and the transform `jq`, `yq` or
`python`.

## Walking tables

Each column of `walk` is walked from its identifier to the end of the
column: with v2c and v3 by GetBulk, `max_repetitions` values per request,
and with v1 by GetNext, one value per request, because v1 has no GetBulk. A
column of 48 interfaces takes two GetBulk requests of 25; five such columns
take ten. An agent that answers a GetBulk with `tooBig`, because its answer
is too large for a datagram, is asked for half as many values, down to one.

The index is what comes after the column's identifier, dotted: `1` for the
first interface of `ifTable`, `192.0.2.1` for a row of `ipAddrTable`, whose
index is the address, and `4.192.0.2.1` for a table indexed by a type and an
address. A rule reads it as text, and splits it when it holds several
numbers:

```yaml
      - name: ip_address_info
        items: .walk.addresses[]
        expression: "1"
        labels:
          - name: address
            expression: .index
```

A column that never ends, as an agent whose walk goes round would answer,
is held to `walk_limit`: past it the scrape fails as a limit exceeded. An
answer whose identifier is not past the one before it fails the scrape at
once, naming both.

## The target

The probe's `target` is the agent: `host`, `host:port` or `[v6]:port`, port
161 when it names none, and a bare IPv6 address too. A scheme, a path, a
query or a user is refused with `400`, before anything is sent.
`allowed_targets` and `denied_targets` are matched against the host before
the socket is opened and against the address it is connected to, and the
cloud metadata service is refused without them, as for `http`.

The requests go over UDP, one socket for the scrape. A request unanswered
within `request_timeout` is sent again, `retries` times; a scrape whose
request is never answered fails, saying how many were sent and how long each
waited. An agent of another community, or a v1 or v2c agent asked as a v3
one, is silent rather than refusing, so that failure is often a wrong
community.

## Versions and accounts

`snmp_version` is `1`, `2` for v2c, or `3`, `2` when left out. v1 and v2c
send a community with each request, which the agent answers to;
`community_file` is the file that holds it, read at each scrape, blanks
around it taken off:

```text
$ cat /etc/exporter/snmp-community
s3cr3t-ro
```

The community travels in the clear, so it is a weak password: keep it
read-only on the agent, and let the agent answer the exporter's address
alone. A community in the configuration itself is not taken: the file keeps
it out of the configuration, the debug report and `--dry-run`, and can be
mounted from a Kubernetes Secret.

v1 is for agents that speak nothing else, such as older printers, UPSes and
PDUs. It has no GetBulk, so a walk is a GetNext for each value, and no
Counter64, so traffic counters are 32 bits wide and wrap quickly on fast
links. Most agents are read with v2c.

## SNMPv3

v3 replaces the community with a user of the agent and the User-based
Security Model (RFC 3414): the requests are signed, and encrypted, with keys
made from the user's passwords for that agent alone.

```yaml
collectors:
  - name: router
    request:
      type: snmp
      snmp_version: 3
      username: exporter
      security_level: authPriv
      auth_protocol: SHA256
      auth_password_file: /etc/exporter/snmp-auth
      priv_protocol: AES
      priv_password_file: /etc/exporter/snmp-priv
      get:
        sysUpTime: 1.3.6.1.2.1.1.3.0
    transform:
      type: jq
    metrics:
      - name: snmp_uptime_seconds
        expression: .get.sysUpTime.value / 100
```

| Key | Notes |
| --- | --- |
| `username` | **Required.** The user, as the agent has it configured. |
| `security_level` | **Required.** `noAuthNoPriv`, a user alone; `authNoPriv`, each request signed; `authPriv`, signed and encrypted. |
| `auth_protocol` | With `authNoPriv` and `authPriv`, **required**: `MD5`, `SHA` (SHA-1), `SHA224`, `SHA256`, `SHA384` or `SHA512` (RFC 7860). |
| `auth_password_file` | With `authNoPriv` and `authPriv`, **required**: the file of the authentication password, at least 8 characters. |
| `priv_protocol` | With `authPriv`, **required**: `DES`, `AES` (AES-128, RFC 3826), `AES192`, `AES256`, `AES192C` or `AES256C`. |
| `priv_password_file` | With `authPriv`, **required**: the file of the privacy password, at least 8 characters. |
| `context_name` | The context the objects are read in; the default context when left out. |

The names are snmp_exporter's: net-snmp's `snmpget -a` writes the SHA-2
ones with a dash, `SHA-256`, and `-x` the AES ones `AES-192` and `AES-256`.
A key the level does not use is refused at load, as is a v3
key with v1 or v2c and `community_file` with v3.

Each scrape first asks the agent for its engine ID, boots and time, which an
unauthenticated Report answers (RFC 3414 § 4). The passwords are then turned
into keys for that engine, and every request names the engine, its boots
and its time. When a Report says that a request was outside the engine's
time window, as one from an agent that has rebooted since does, the request
is sent again, once, with the time that the Report brings. The document's
`engine_id` is the engine that discovery found.

**AES-192 and AES-256 come two ways.** RFC 3826 standardises AES-128 alone,
and agents extend the key of the longer ones in one of two incompatible
ways. `AES192` and `AES256` extend it as `draft-blumenthal-aes-usm-04` does;
`AES192C` and `AES256C` as
`draft-reeder-snmpv3-usm-3desede` does, as Cisco's agents and many others
do. snmp_exporter names them alike. With an authentication
protocol whose hash is long enough, `SHA256` and above for `AES256`, no
extension is needed and the two are one. A wrong choice reads as a
decryption error of the agent's (`usmStatsDecryptionErrors`).

## Static targets

A [static target](STATIC-TARGETS.md) of an `snmp` collector names the agent
as its `target`, which is required. Under its `request` it may set:

- `timeout`, the whole scrape's budget;
- `request_timeout` and `retries`: how long each request waits and how many
  times it is sent again (a `request_timeout` of 0 keeps the collector's);
- its own account: `community_file` for a v1 or v2c collector, and
  `username`, `auth_password_file` and `priv_password_file` for a v3 one,
  each as its collector's security level uses it.

What is read belongs to the collector. One collector therefore serves agents
that each have their own community or user, and an agent at the far end of
a slow link can wait longer than the rest:

```yaml
interval: 1m
targets:
  - name: switch_1
    collector: switch
    target: switch-1.example.com
  - name: branch_switch
    collector: switch
    target: 198.51.100.7
    request:
      community_file: /etc/exporter/branch-community
      request_timeout: 3s
      retries: 2
```

The files hold no placeholder, and no probe parameter sets them, so a probe
can name neither the community nor the user a scrape reads as. A target's
own account and waits are part of its [cache
key](RUNNING.md#response-caching), so targets that differ in them
never share an answer.

## Finding an object's number

A collector names objects by number, which the MIB that defines them gives:

```sh
snmptranslate -On IF-MIB::ifHCInOctets      # .1.3.6.1.2.1.31.1.1.1.6
snmpwalk -v2c -c public -On switch-1 IF-MIB::ifTable
```

The numbers of the objects most collectors read:

| Object | Identifier | What it is |
| --- | --- | --- |
| `sysDescr.0` | `1.3.6.1.2.1.1.1.0` | The agent's description |
| `sysUpTime.0` | `1.3.6.1.2.1.1.3.0` | Hundredths of a second since the agent started |
| `sysName.0` | `1.3.6.1.2.1.1.5.0` | The device's name |
| `ifDescr` | `1.3.6.1.2.1.2.2.1.2` | An interface's description |
| `ifOperStatus` | `1.3.6.1.2.1.2.2.1.8` | 1 up, 2 down, 3 testing, 5 dormant, 7 lower layer down |
| `ifPhysAddress` | `1.3.6.1.2.1.2.2.1.6` | An interface's MAC address |
| `ifName` | `1.3.6.1.2.1.31.1.1.1.1` | An interface's short name |
| `ifHCInOctets`, `ifHCOutOctets` | `1.3.6.1.2.1.31.1.1.1.6`, `.10` | Octets in and out, 64 bits |
| `ifHighSpeed` | `1.3.6.1.2.1.31.1.1.1.15` | Speed in Mbit/s |
| `hrProcessorLoad` | `1.3.6.1.2.1.25.3.3.1.2` | Each processor's load, percent |
| `upsEstimatedMinutesRemaining` | `1.3.6.1.2.1.33.1.2.3.0` | Of a UPS (UPS-MIB) |

## Limits

Every request of the scrape ends at the probe's deadline (its `timeout`, or
the scrape's, 30 seconds without one) as well as at `request_timeout`: a
scrape of a large table over a slow link needs a deadline for all its
requests.

The document is held to `max_response_bytes`, or
`limits.max_response_bytes`, 10 MiB when neither is set. A document past it
fails the scrape as an exceeded limit, which counts in
`http_exporter_series_limit_exceeded_total`, and so does a column past
`walk_limit`. A Get asks for at most 32 objects, and one that the agent
answers with `tooBig` is split in half.

## Errors and self-metrics

A failed scrape is reported in the `snmp` stage and follows
`error_handling.on_fetch_error`, saying what went wrong: `no answer from
192.0.2.10:161 to 2 requests, each waited for 1s; check the agent is up,
request.community_file or the v3 user, and that it answers the exporter's
address`; `reading the answer of 192.0.2.10:161: ... connection refused; no
agent listens on the port`; `the agent at 192.0.2.10:161 answered the Get of
sysName (1.3.6.1.2.1.1.5.0) with genErr`; and, of v3, the Report the agent
answered with: `the agent knows no such user (usmStatsUnknownUserNames)`,
`the agent found the request's signature wrong (usmStatsWrongDigests);
check request.auth_protocol and the password of request.auth_password_file`,
`the agent could not decrypt the request (usmStatsDecryptionErrors)`, and
`the agent does not take this security level
(usmStatsUnsupportedSecLevels)`. An answer signed wrong fails the scrape
too. An agent the target lists refuse counts in
`http_exporter_targets_refused_total`, answered `403`.

A [debug probe](DEBUGGING.md#debug-probes) shows each step: of v3 the
discovery and the engine it found, the Get with each object's name and
number, and each table's walk, with what came of each:

```text
Requests
  1. DISCOVER snmp://192.0.2.10:161 -> engine 80001f8804707565, boots 3, time 81234 in 2ms
     Snmp-User: exporter
  2. GET snmp://192.0.2.10:161 -> 2 of 2 objects, in 1 requests in 3ms
     Snmp-Objects: sysName=1.3.6.1.2.1.1.5.0, sysUpTime=1.3.6.1.2.1.1.3.0
  3. WALK snmp://192.0.2.10:161 -> 48 rows of 5 columns, in 10 requests in 31ms
     Snmp-Columns: ifDescr=1.3.6.1.2.1.2.2.1.2, ...
     Snmp-Table: interfaces
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a scrape is labelled `url="snmp://host:port"` and `http_method="WALK"` when
the collector walks a table, `http_method="GET"` when it only reads objects.

## Limitations

- **No MIBs.** Objects are named by number; the textual conventions a MIB
  gives, such as an enumeration's names or a `DisplayString`'s hint, are
  the rules' to apply, as `value_map` does.
- **Reads alone.** A collector sends Get, GetNext and GetBulk; it sets
  nothing, and receives no trap.
- **One engine discovery a scrape.** A v3 scrape costs a request more than
  a v2c one, as the engine and its time are asked each time rather than
  kept between scrapes.
- **Columns walked one after another.** Each column is its own walk, so a
  table of many columns takes as many walks, each of one GetBulk or more.
  The requests of a scrape are sent one at a time, which is how an agent's
  CPU, often a switch's management processor, handles them best.
- **No SNMP over TLS or DTLS** (RFC 6353), which few agents speak.

## Troubleshooting

- **`no answer from ... to 2 requests`.** The agent is down, does not let
  the exporter's address ask, or does not know the community: an agent
  drops a request of another community without a word. `snmpget -v2c -c
  <community> <agent> 1.3.6.1.2.1.1.3.0` from the exporter's host tells
  which. A v3 user asked as v2c, and the reverse, is silent too.
- **Some objects missing from `get`.** The agent does not have them: a
  `.0` left off a scalar's identifier (`sysUpTime.0` is
  `1.3.6.1.2.1.1.3.0`, not `1.3.6.1.2.1.1.3`) is the common cause.
- **An empty table.** The identifier is of the table or the entry rather
  than of a column: walk `1.3.6.1.2.1.2.2.1.2`, `ifDescr`, not
  `1.3.6.1.2.1.2.2`, `ifTable`.
- **`usmStatsDecryptionErrors`.** The privacy password or protocol differs
  from the agent's, or the agent extends an AES-192 or AES-256 key the
  other way: try `AES256C` for `AES256`, and the reverse.
- **Traffic counters that drop.** v1's, and `ifInOctets`'s, are 32 bits
  wide and wrap within minutes on a fast link: read `ifHCInOctets` over
  v2c or v3.

## Specification

This is the `snmp` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `snmp` collector reads an SNMP agent's objects one by one and walks its
tables, and hands the transforms a JSON document of what it answered. It
MUST import nothing outside the standard library, MIBs included: its objects are
named by the collector and numbered by their identifiers. Its keys:

| Key | Default | Rule |
| --- | --- | --- |
| `snmp_version` | `2` | 1, 2 for v2c, or 3. |
| `community_file` | none | With 1 and 2, required: the file of the community. |
| `username` | none | With 3, required: the user, of the common part. |
| `security_level` | none | With 3, required: `noAuthNoPriv`, `authNoPriv` or `authPriv`. |
| `auth_protocol`, `auth_password_file` | none | With `authNoPriv` and `authPriv`, required: `MD5`, `SHA`, `SHA224`, `SHA256`, `SHA384` or `SHA512`, and the file of the password. |
| `priv_protocol`, `priv_password_file` | none | With `authPriv`, required: `DES`, `AES`, `AES192`, `AES256`, `AES192C` or `AES256C`, and the file of the password. |
| `context_name` | `""` | With 3, the context. |
| `get` | none | Objects by name and identifier, at most 256. |
| `walk` | none | Tables by name, each columns by name and identifier, at most 32 tables of 64 columns. |
| `hex` | none | Names of `get` and `table.column` of `walk` written as hexadecimal. |
| `max_repetitions` | `25` | With 2 and 3, the values a GetBulk asks for, 1 to 255. |
| `request_timeout` | `1s` | How long a request waits for its answer, at least `10ms`. |
| `retries` | `1` | How many times one unanswered is sent again, 0 to 5. |
| `walk_limit` | `10000` | The most values of a column, 1 to 1000000. |
| `max_response_bytes`, `allowed_targets`, `denied_targets` | as `http` | |

- `get` or `walk` MUST name at least one object. A name of `get`, of a
  table and of a column MUST be letters, digits and `_`, not beginning with
  a digit; a column MUST NOT be named `index`; an identifier MUST be
  numbers by dots, a leading dot taken, of 2 to 128 arcs, the first 0, 1 or
  2, the second below 40 under 0 and 1, each at most 4294967295, and an
  identifier an agent sends whose arcs, the first two together among them,
  are past it MUST fail the scrape; an object
  of `get` named twice and a name of `hex` of no object MUST be refused at
  load.
- A key of one version's account MUST be refused with another's: v3's keys
  with 1 and 2, `community_file` with 3, a protocol or password file a
  security level does not use, and `max_repetitions` with 1. A password MUST
  be at least 8 characters and a community not empty, read from its file at
  each scrape, blanks around it taken off; one that is not MUST fail the
  scrape naming the key, and `--dry-run` MUST warn of it.
- The target MUST be `host`, `host:port` or `[v6]:port`, port 161 when it
  names none, a bare IPv6 address too; a scheme, a path, a query or a user
  MUST be refused before anything is sent. Its `url` label MUST be
  `snmp://host:port`, its `http_method` `WALK` with `walk` and `GET`
  without. The target lists MUST hold the name before the socket is opened
  and the address when it is connected, as an `ntp` request's.
- The requests MUST go over one UDP socket of the scrape. A request
  unanswered within `request_timeout`, or the scrape's deadline when sooner,
  MUST be sent again, `retries` times, and a scrape with none answered MUST
  fail saying how many were sent and how long each waited, or, when the
  scrape's deadline came, with the deadline's error, sending nothing more; a
  datagram that is not the answer, by its request-id, of v3 its msgID, MUST
  be ignored, and an answer to any sending of the request, an earlier one's
  coming late included, MUST be taken. A
  read the system refuses, as an ICMP port unreachable makes it, MUST fail
  the scrape saying no agent listens.
- `get` MUST be asked with GetRequest, at most 32 objects a request in the
  order of their names; an object the agent answers `noSuchObject` or
  `noSuchInstance` MUST be left out of the document; `noSuchName`, which
  some v2c agents answer as v1's do, MUST take the object its error-index
  names out of the request and ask the rest again, and needs no index when
  one object was asked; `tooBig` MUST halve the request; any other error-status MUST fail
  the scrape naming the object and the status, and an answer of another
  number of values, or another identifier in an object's place, MUST fail
  it.
- Each column of `walk` MUST be walked from its identifier: with v1 by
  GetNext, one value a request, until `noSuchName`; with 2 and 3 by GetBulk
  of `max_repetitions`, halved on `tooBig` down to 1, until `endOfMibView`
  or a value outside the column; a `noSuchName`, `noSuchObject` or
  `noSuchInstance`, with which some agents answer it, MUST end it too. A value not past the one before it MUST
  fail the scrape, and a column past `walk_limit` values MUST fail it as a
  limit exceeded. The columns of a table MUST be merged into rows by the
  index, the identifier after the column's, each row having `index`, the
  index dotted, and the values of the columns the agent has of it, the rows
  in the order of their index as identifiers.
- A value MUST be written: an INTEGER, Counter32, Gauge32, TimeTicks
  (hundredths), Unsigned32 and Counter64 as a number of every digit; an
  OCTET STRING as text when it is UTF-8 of no control character but a tab
  and line ends and not named in `hex`, and otherwise as its bytes in two
  hexadecimal digits each by colons; an OBJECT IDENTIFIER and an IpAddress
  dotted; an Opaque of a finite float or double (`0x9f78`, `0x9f79`) as the
  number and any other as hexadecimal; a NULL as null; a number or an
  IpAddress of no byte as null, and an OBJECT IDENTIFIER of none as `0.0`.
  A value of another tag MUST fail the scrape.
- The body MUST be a JSON object with `get`, each object's `type` and
  `value`, `walk`, each table's rows, `version` (`1`, `2c` or `3`),
  `address`, the address the requests went to, of v3 `engine_id` in
  hexadecimal, `requests`, the requests sent, again ones counted, and
  `duration_seconds`, with the `Content-Type` `application/json` and no
  status, held to the response limit as a limit exceeded.
- With 3, a scrape MUST first discover the engine (RFC 3414 § 4): an
  unauthenticated, reportable request naming no engine, no time and no
  user, whose Report brings the engine's ID, boots and time; an answer with
  no engine ID MUST fail the scrape. The passwords MUST be made keys and
  localized to the engine as RFC 3414 § A.2 does, with the authentication
  protocol's hash; each request MUST then name the engine, its boots and
  its time as discovery read it plus the seconds since, and the context.
- With `authNoPriv` and `authPriv` each request MUST be signed with HMAC of
  the protocol over the message, its authentication parameters zeros,
  truncated to 12 bytes for MD5 and SHA, 16, 24, 32 and 48 for SHA224 to
  SHA512 (RFC 7860), and an answer MUST be signed alike and be checked,
  one signed wrong failing the scrape and one unsigned failing it too, as
  one in the clear to a request of `authPriv` MUST. With
  `authPriv` the scoped PDU MUST be encrypted: DES-CBC under the first 8
  bytes of the privacy key, its IV the next 8 XOR a salt of the boots and a
  counter, padded to whole blocks (RFC 3414 § 8); AES-CFB-128 under its
  first 16, 24 or 32, its IV the boots, the time and a salt of 8 bytes
  (RFC 3826); a key too short for AES192 and AES256 extended by the hash of
  itself, `draft-blumenthal-aes-usm-04`, and for AES192C and AES256C by the
  key localized from it, `draft-reeder-snmpv3-usm-3desede`. An answer MUST
  be decrypted with its own boots, time and salt.
- A Report MUST fail the scrape naming its counter — an unsupported
  security level, an unknown user, a wrong digest, a decryption error, an
  unknown engine or context — but one of `usmStatsNotInTimeWindows` after
  discovery, which MUST take the engine's boots and time from the Report
  and send the request again, once, not counted as a retry; another such
  Report of the sending before, coming late, MUST be ignored.
- A debug report MUST show, of v3, `DISCOVER` with `Snmp-User` and as its
  outcome the engine in hexadecimal, its boots and time; the `get` as one
  `GET` with `Snmp-Objects`, each name and identifier, and as its outcome
  how many objects the agent had of how many, in how many requests; and
  each table as a `WALK` with `Snmp-Table` and `Snmp-Columns`, its outcome
  the rows and columns and the requests.
- A static target MAY set `timeout`, `request_timeout` and `retries`, held
  as the collector's are, and its own account as its collector's version
  and level use it: `community_file` of 1 and 2, `username`,
  `auth_password_file` and `priv_password_file` of 3, none holding a
  placeholder; each MUST be part of the target's cache key. A probe MAY set
  `timeout` and `param_<name>`, which the label values take.
