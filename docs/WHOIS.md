# WHOIS

The `whois` request type reads a domain's registration from its registry's
WHOIS server (RFC 3912) and hands it to the transforms as a JSON document:
when the registration expires, its registrar, its status and its name
servers. Use it to alert before a domain expires, and to see when a
registrar or a name server changes.

The type is opt-in: the default build and the published image leave it out
(see [Building with whois](#building-with-whois)).

## Building with whois

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=whois              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=whois -t exporter:whois .
go build -tags "$(sh tools/request-type-tags.sh '' '' whois)" .
```

The build tag is `request_type_whois`. A build without the type refuses a
configuration with a `whois` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: domain
    cache:
      ttl: 12h
    request:
      type: whois
    transform:
      type: jq
    metrics:
      - name: domain_expiry_timestamp_seconds
        description: When the domain's registration expires
        expression: .expires_timestamp_seconds
        labels:
          - name: registrar
            expression: .registrar
      - name: domain_registered
        description: Whether the registry knows the domain
        expression: .registered
```

```text
/probe?collector=domain&target=example.com
```

**Cache the collector for hours.** Registries limit how often one address
may ask, some to a few questions a day, and answer an address that asks
more with an error, an empty answer or nothing. A registration rarely
changes. `cache.ttl` keeps one answer for every scrape within it
([Response caching](RUNNING.md#response-caching)).

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `whois`. |
| `whois_server` | — | The WHOIS server asked, `host` or `host:port`, port 43 when it names none (see [The server asked](#the-server-asked)). |
| `query_prefix` | — | Text written before the domain in the question, at most 64 characters, for a server that wants more than the name: `"-T dn,ace "` for DENIC (`.de`). |
| `max_response_bytes` | `10MiB` | The most bytes of one answer. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on each WHOIS server a question goes to, not on the domain. |

No other request key applies, and setting one is a startup error. A probe
takes `timeout` and `param_<name>` parameters for the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values).

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

## The target

The target is the domain, `example.com`, as it is registered: the name
under its top-level domain, not a host under it such as `www.example.com`,
which a registry does not know. An internationalised name is written in
its ASCII form, `xn--bcher-kva.example` for `bücher.example`. A scheme, a port, a path, a user or an IP address is
refused with `400` before anything is sent, a static target's when it
loads.

## The server asked

Left to itself, a scrape asks IANA's server, `whois.iana.org`, which
server answers for the domain's top-level domain, and asks that one for the
domain. What IANA said of a top-level domain is kept for a day, so a scrape
after the first asks the registry alone.

`whois_server` names the server and skips IANA: for a registry IANA lists
no server for, a registrar's server with more detail, or a mirror of your
own. A collector with it serves the domains of that server alone.

Each question is one TCP connection: the domain and a line end are sent,
and the answer is read until the server closes.

## The document

```json
{
  "domain": "example.com",
  "server": "whois.verisign-grs.com:43",
  "referred_by": "whois.iana.org:43",
  "registered": true,
  "registrar": "Example Registrar, Inc.",
  "registrar_iana_id": "376",
  "created": "1995-08-14T04:00:00Z",
  "created_timestamp_seconds": 808372800,
  "updated": "2026-08-14T07:01:34Z",
  "updated_timestamp_seconds": 1786690894,
  "expires": "2027-08-13T04:00:00Z",
  "expires_timestamp_seconds": 1818129600,
  "status": ["clientTransferProhibited"],
  "name_servers": ["a.iana-servers.net", "b.iana-servers.net"],
  "dnssec": "signedDelegation",
  "fields": {"domain name": ["EXAMPLE.COM"], "registry expiry date": ["2027-08-13T04:00:00Z"]},
  "text": "   Domain Name: EXAMPLE.COM\r\n...",
  "duration_seconds": 0.31
}
```

WHOIS has no format: each registry writes its own keys and its own dates.
The document is what could be read of the answer.

- `expires`, `created` and `updated` are the dates, in RFC 3339 in UTC, each
  with Unix seconds beside it. They are read from the keys that registries
  write them under (`Registry Expiry Date`, `Expiry date`, `paid-till`,
  `expires`, `[Expires on]`, …) and in the forms that they write them in. A
  date that names no zone is taken as UTC.
- **A date that could not be read is `null`**, and a rule that reads it
  fails as any rule over a missing value does, instead of the domain looking
  as if it never expires. Some registries publish no expiry date at all
  (`.de`, `.eu` and `.nl` among them). Whether `03/04/2027` begins with the
  day or the month is not guessed at: such a date is read only for the
  top-level domains whose registry is known to write one, `.hk`, `.il`,
  `.pt` and `.tk`.
- `registered` is false when the answer holds no date, registrar or name
  server and says the registry knows no such domain (`No match`,
  `NOT FOUND`, `has not been registered`, …). Such an answer is not a failure.
- `status` is the status values, each without the URL that may follow it,
  and `name_servers` the name servers, in lower case.
- `fields` holds every `key: value` line of the answer, by its key in lower
  case, with a key written several times holding each of its values, up to
  the line that says when the database was last updated. Lines written
  further in under a heading are the heading's values, and a field under a
  heading is found both under its own key and under the two together: the
  `Organization` under a `Registrar` heading is `organization` and
  `registrar organization`. A rule reads from it what the document has no
  field for: `.fields["registrant country"][0]`.
- `text` is the answer as it came, for a `python` transform or a `jq`
  `capture` to read what no line holds as a key and a value.
- `server` is the server that answered, and `referred_by` the server that
  named it, empty with `whois_server`.

## Static targets

A [static target](STATIC-TARGETS.md) of a `whois` collector names the
domain, and may set `timeout` and `retry` under its `request`. Give the scrapes an
interval of hours, as the collector's cache has:

```yaml
interval: 12h
targets:
  - name: example_com
    collector: domain
    target: example.com
```

The domains may come from a `discovered_targets` entry instead, whose
`file_sd` or `http_sd` source lists them as its targets: the entry is
checked at load with `example.com` in place of a discovered one.

```yaml
interval: 12h
discovered_targets:
  - name: domain
    collector: domain
    discovery:
      - file_sd:
          files: [domains.json]   # [{"targets": ["example.com", "example.org"]}]
```

## Limits

A scrape is bounded by its deadline, the probe's `timeout` or the scrape's
own, 30 seconds when neither is set, which covers both questions. An answer
larger than the response limit, `request.max_response_bytes` or
`limits.max_response_bytes`, fails the scrape. The document holds at most
256 keys in `fields`, and 32 values of one key.

## Errors and self-metrics

A failed request is reported in the `whois` stage and follows
`error_handling.on_fetch_error`, naming the server. Causes include a server
that cannot be reached, one that closed the connection without an answer,
an answer past the response limit, and a top-level domain that IANA names
no server for (`whois.iana.org:43 names no WHOIS server for .example; set
request.whois_server to the registry's, if it has one`). A host that the
target lists refuse counts in `http_exporter_targets_refused_total` and is
answered `403`. Transforms see no status (`$status` is `null`, and Python's
`response.status_code` is `None`) and the header
`Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows each question with how
it ended:

```text
Requests
  1. QUERY whois://whois.iana.org:43/com -> 2381 bytes in 95ms
  2. QUERY whois://whois.verisign-grs.com:43/example.com -> 3254 bytes in 210ms
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a request is labelled `url="whois://example.com"` and `http_method="QUERY"`.

## Limitations

- **WHOIS, not RDAP.** The structured successor of WHOIS is JSON over
  HTTPS, which an `http` collector reads as it is:
  `https://rdap.org/domain/example.com`. Prefer it for the registries that
  have it; `whois` is for those that do not, and for one way of asking
  them all.
- **The registry is asked, not the registrar.** A registry that refers to
  its registrar's server for the details is not followed there; name that
  server with `whois_server` to ask it.
- **Rate limits are the registry's.** An answer that says the limit was
  exceeded reads as a registration with no dates: the rule over the date
  fails, and `text` says why.
- **Domains only.** Addresses, networks and AS numbers are not asked for.

## Troubleshooting

- **`expires_timestamp_seconds` is `null`.** Run a
  [debug probe](DEBUGGING.md#debug-probes) and read `text`. The registry
  publishes no expiry date, limits the exporter's rate, or writes the date
  under a key or in a form that the type does not read; `fields` or `text`
  and a rule of your own can read it then.
- **`registered` is false for a domain that exists.** The target is a host
  under the domain, or the server asked is not the registry's.
- **The registry closes the connection without an answer.** It limits the
  exporter's address; raise `cache.ttl` and the interval.

## Specification

This is the `whois` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `whois` collector asks a WHOIS server (RFC 3912) for the registration of
the domain that is the probe's `target` and hands it to the transforms as a
JSON document. It MUST need nothing outside Go's standard library, and
MUST be opt-in, built only under the tag `request_type_whois`.

| Key | Default | Rule |
| --- | --- | --- |
| `whois_server` | — | `host`, `host:port` or `[v6]:port`, port 43 when left out; anything else refused at load. |
| `query_prefix` | — | At most 64 characters, no control character. |
| `max_response_bytes` | § 20 | The most bytes of one answer. |
| `allowed_targets`, `denied_targets` | — | As for `http`, on each server a question goes to: its name before the question and the address its connection is made to (§ 26.1). They are not asked of the domain. |

- Any other request key MUST be refused at load. A probe MUST take
  `timeout` and `param_<name>` parameters, and a static target's request
  block `timeout`.
- A target MUST be a domain name of two labels or more, whose case and
  trailing dot MUST NOT matter. A scheme, port, path, query, user, blank,
  IP address or character outside ASCII MUST be refused, a probe's with `400` before anything is sent
  and a static target's at load.
- A question MUST be one TCP connection: `query_prefix`, the domain and
  CRLF are sent, and the answer is read until the server closes. An answer
  past the response limit MUST fail the scrape wrapping the limit's error
  (§ 20), and a connection closed with no answer MUST fail it. The scrape's
  deadline — the probe's `timeout`, the scrape's own, 30 seconds when
  neither is set — MUST bound all its questions.
- With `whois_server` that server MUST be asked, and no other. Without it,
  `whois.iana.org:43` MUST be asked for the domain's top-level domain, and
  the server its answer names, by `refer` or else `whois`, asked for the
  domain; an answer that names none MUST fail the scrape, naming
  `request.whois_server`. What it named MUST be kept, per top-level domain,
  for at most a day and for at most 512 of them, and the server it named
  MUST be held to the target lists each time it is used.
- The answer's lines MUST be read as fields: `key: value`, the key before
  the first colon that ends one, at most 64 bytes and starting with a
  letter; `[key] value`; `Record expires on`, `Record created on` and
  `Record last updated on` before a date with no colon between them; and, under a key with no value, the lines further
  in that are no field themselves as that key's values. A line of at most
  three words and 40 bytes that is no field, starts with a letter and has
  no punctuation MUST be read as such a key, written without its colon. A
  field further in under either MUST be kept under its own key and under
  the two together, the heading's and its own by a space. Keys MUST be
  lower-cased, their blanks single and trailing dots dropped. Lines that
  start with `%`, `#` or `;` MUST be passed over, and nothing MUST be read
  from a line that starts with `>>>` on. At most 256 keys and 32 values of
  a key MUST be kept.
- The answer MUST be a JSON document of `domain`; `server`, the server that
  answered, as `host:port`; `referred_by`, the server that named it, `""`
  with `whois_server`; `registered`; `registrar`; `registrar_iana_id`;
  `created`, `updated` and `expires`, as RFC 3339 in UTC, each with its
  `_timestamp_seconds`; `status`, each value without a URL after it;
  `name_servers`, in lower case, without addresses; `dnssec`; `fields`;
  `text`, the answer as it came; and `duration_seconds`.
- A date MUST be read from the first of the keys known for it that holds
  one that can be read, a registry's own before a registrar's, in UTC when
  it names no zone. One that cannot be read, and one no key holds, MUST be
  `null`, the date and its seconds both. A date of numbers whose year
  comes last, and that is not dotted, MUST NOT be read but for the domains
  of a registry known to write one, in the order of day and month it writes.
- `registered` MUST be false only when the answer holds no date read, no
  registrar and no name server, and says the registry has no such domain,
  its blanks read as one;
  such an answer MUST NOT fail the scrape.
- The decoder MUST be `json`, as for `grpc`; another decoder, and a
  transform other than `jq`, `yq` and `python`, MUST be refused at load.
- A failure MUST be reported in the `whois` stage. Each question MUST be a
  request of a debug report and of an exported trace, shown as `QUERY` and
  `whois://server/question` with the bytes answered, or the error, as its
  outcome. The per-request `url` label MUST be `whois://` and the domain, and
  `http_method` MUST be `QUERY`.
