# TLS certificates

The `tlscert` request type makes a TLS handshake with a server and hands the
certificates that it presents to the transforms as a JSON document: for each
certificate, its subject, names, issuer, serial and validity, and for the
chain, whether it verifies. Use it to know before a certificate expires:

- the certificate of a web server, an API or an ingress, however it was
  issued and wherever it is installed;
- the certificate of a TLS service that speaks no HTTP — an LDAPS or SMTPS
  server, a database or a message broker on its TLS port;
- the certificate of a mail or FTP server that begins TLS when asked, with
  [STARTTLS](#starttls), on SMTP's 25 or 587, IMAP's 143, POP3's 110 or
  FTP's 21;
- a certificate nobody trusts, such as an internal one, whose expiry matters
  as much;
- whether the OCSP response the server staples says the certificate is
  good, and when it was last updated ([The document](#the-document)).

Nothing is sent over TLS: the handshake is the scrape, and the connection
is closed when it is over.

An `http` collector that already asks a web server something has the
server's own certificate without a `tlscert` collector beside it: its rules
read it as [`$tls`](REQUESTS-RETRIES.md#timings-tls-and-the-final-url), with
`not_after`, `subject_cn` and `issuer_cn` named as here. What only this type
reads is the rest of the chain, the verification's reason, and a server
that speaks no HTTP.

## A collector

```yaml
collectors:
  - name: certificates
    request:
      type: tlscert
      tls:
        ca_file: /etc/exporter/tls/internal-ca.pem
    transform:
      type: jq
    metrics:
      - name: tls_certificate_expiry_seconds
        description: Seconds until the server's certificate expires
        expression: .seconds_until_expiry
      - name: tls_certificate_expires_within_14_days
        description: Whether the server's certificate expires within 14 days
        expression: if .seconds_until_expiry < 14 * 86400 then 1 else 0 end
      - name: tls_certificate_verified
        description: Whether the chain verifies against the trusted roots
        expression: if .verified then 1 else 0 end
      - name: tls_chain_earliest_expiry_timestamp_seconds
        description: When the chain stops verifying, or its first certificate expires
        expression: .chain.earliest_not_after
      - name: tls_certificate_info
        description: The server's certificate, by its subject and issuer
        expression: "1"
        labels:
          - name: subject
            expression: .certificates[0].subject_cn
            truncate: true
          - name: issuer
            expression: .certificates[0].issuer_cn
            truncate: true
```

```text
/probe?collector=certificates&target=www.example.com:443
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `tlscert`. |
| `tls.ca_file` | — | Further roots the chain is verified against, besides the system's. |
| `tls.server_name` | the target's host | The name sent as SNI and the certificate is verified against, when the target is addressed by something else, such as an IP address. |
| `tls.cert_file`, `tls.key_file` | — | A client certificate, presented to a server that asks for one; both or neither. |
| `starttls` | — | `smtp`, `imap`, `pop3` or `ftp`: begin TLS on a plaintext connection as that protocol asks for it ([STARTTLS](#starttls)). |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on the connection. |

The `tls` block is the one `http`, `graphite`, `grpc`, `sql`, `redis`, `tcp`, `ldap`, the opt-in `smtp`, `mqtt`, `websocket`, `ftp`, `imap` and `pop3`, `sip`, with `sip_transport: tls`, `amqp`, `nats`, `kafka`, `mongodb`, `jmx`, `gcpmonitoring` and `opcua`, whose certificate is the exporter's application certificate, `dns`, with `transport: tls`, and,
with `api_server`, `kubernetes` take ([TLS](REQUESTS-PAGINATION.md#tls)), read by the
same code. The exception is `insecure_skip_verify`, which both the exporter
and the configuration's schema refuse, because no certificate is refused
anyway.

- Its files are read at every handshake, so a Secret mounted after the
  exporter starts is used.
- [`--dry-run`](DEBUGGING.md#dry-run) reads them as a handshake would,
  and warns about a CA file that is missing or holds no certificate, and
  about a client certificate that does not load.
- No other request key applies, and setting one is a startup error.
- A probe takes `timeout` and `param_<name>` parameters for the collector's
  [label values](REQUESTS-PATH-PARAMETERS.md#in-label-values); a static target's request
  block takes `timeout`.

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

## The target

The target is `host:port`, `host` alone for port 443, or for the protocol's
own port with [`starttls`](#starttls), an IPv6 address in brackets:
`www.example.com`, `ldap.example.com:636`, `[2001:db8::1]:8443`.
A scheme, a path or a user is refused with `400` before anything is dialed,
a static target's when it loads.

Without `starttls` the handshake is TLS from its first byte; with it, it
follows the protocol's request for TLS ([STARTTLS](#starttls)). A server
that turns to TLS in a way of its own, as PostgreSQL does, is not read:
scrape the port where it speaks TLS at once, where it has one. The exporter
offers TLS 1.2 and 1.3, as it does to every target; a server that speaks
only an older version fails the handshake.

## STARTTLS

SMTP, IMAP, POP3 and FTP servers start in plaintext and begin TLS when the
client asks. `starttls` names the protocol: the scrape reads the greeting,
asks for TLS in the protocol's words, makes the handshake once the server
has said yes, and reads the certificates as on a TLS port. It is the
dialogue the [`tcp` type's `starttls`](TCP.md#starttls) speaks, with the
same key and values:

| `starttls` | Port of a target without one | The greeting must begin | Sent before TLS | The server's yes |
| --- | --- | --- | --- | --- |
| `smtp` | 25 | `220` | `EHLO [address]`, then `STARTTLS` once the answer, `250`, lists it | `220` |
| `imap` | 143 | `* OK` | `a1 STARTTLS` | `a1 OK`, the tag in any case, after any untagged lines |
| `pop3` | 110 | `+OK` | `STLS` | `+OK` |
| `ftp` | 21 | `220` | `AUTH TLS` | `234` |

- A target without a port is at the port registered for the protocol, the
  table's. SMTP's is 25, where other servers deliver a domain's mail to its
  MX; write `:587` for submission, where users' clients send theirs, which
  is often another certificate.
- The greeting is read over several lines for SMTP and FTP, and must begin
  as the table says. Anything else, such as an SMTP server's `554` or an
  IMAP server's `* PREAUTH` (which has no `STARTTLS` to offer), fails the
  scrape before anything is sent.
- An FTP server may first say when it will be ready, with `120`, in one
  reply or several, as RFC 959 allows. Those replies are read past, held to
  the limit and the deadline with the greeting, and the greeting is the
  `220` after them. A debug probe's report shows them.
- An SMTP client names itself in `EHLO`; the exporter gives its own address
  on the connection, `[10.1.2.3]` or `[IPv6:2001:db8::7]`, as RFC 5321 has
  a client without a name the server can look up do. The answer must be
  `250` and list `STARTTLS` on one of the lines after the first, which
  names the server, in any case.
- IMAP tags are case-sensitive, but a server that answers `A1 OK` for `a1`
  has answered the command, so the tag is matched in any case. Otherwise the
  answer would be taken for an untagged line, and the scrape would wait for
  another until its deadline.
- Nothing but the commands of the table is written, and nothing at all over
  TLS: once the handshake is over the connection is closed, without `QUIT`.
- A server that does not list `STARTTLS`, refuses it (SMTP's `454`, IMAP's
  `NO`, POP3's `-ERR`, FTP's `534`) or answers anything else fails the
  scrape in the `tls` stage. The error names the step and quotes the
  server's answer, which a probe's caller is told
  [withheld](FAILURES.md#what-a-failed-probes-caller-is-told) and the
  log and a debug probe's report show.
- The scrape never goes on in plaintext. A server that writes more after its
  yes, before the handshake, fails it, because those bytes came in
  plaintext, where anything on the way could have written them.
- The greeting and each answer are held to `limits.max_response_bytes` and
  the scrape's deadline, which bounds the handshake too.
- The handshake is the one without `starttls`: the `tls` block's settings,
  `server_name` or the target's host, and a chain that does not verify
  reported, not refused. The label is `tls://host:port`, and the
  document's `starttls` names the protocol.
- `starttls` is the collector's alone: no static target or probe sets it.

The certificates of a mail server, through one collector: its MX on 25, its
submission port 587, IMAP on 143 and POP3 on 110. Each has the days left and
an alert-ready flag for a certificate that expires within 14 days:

```yaml
  - name: smtp_certificate
    request:
      type: tlscert
      starttls: smtp
    transform:
      type: jq
    metrics:
      - name: smtp_certificate_days_left
        expression: .seconds_until_expiry / 86400 | floor
      - name: smtp_certificate_expiring
        expression: if .seconds_until_expiry < 14 * 86400 then 1 else 0 end
      - name: smtp_certificate_verified
        expression: if .verified then 1 else 0 end
  - name: imap_certificate
    request:
      type: tlscert
      starttls: imap
    transform:
      type: jq
    metrics:
      - name: imap_certificate_days_left
        expression: .seconds_until_expiry / 86400 | floor
      - name: imap_certificate_expiring
        expression: if .seconds_until_expiry < 14 * 86400 then 1 else 0 end
  - name: pop3_certificate
    request:
      type: tlscert
      starttls: pop3
    transform:
      type: jq
    metrics:
      - name: pop3_certificate_days_left
        expression: .seconds_until_expiry / 86400 | floor
      - name: pop3_certificate_expiring
        expression: if .seconds_until_expiry < 14 * 86400 then 1 else 0 end
```

```text
/probe?collector=smtp_certificate&target=mx.example.com
/probe?collector=smtp_certificate&target=mail.example.com:587
/probe?collector=imap_certificate&target=mail.example.com
/probe?collector=pop3_certificate&target=mail.example.com
```

## The document

```json
{
  "host": "www.example.com",
  "port": 443,
  "server_name": "www.example.com",
  "starttls": "",
  "tls_version": "TLS 1.3",
  "cipher_suite": "TLS_AES_128_GCM_SHA256",
  "key_exchange": "X25519MLKEM768",
  "key_exchange_post_quantum": true,
  "verified": true,
  "verify_error": "",
  "duration_seconds": 0.031,
  "not_after": 1767225599,
  "seconds_until_expiry": 6220800,
  "chain": {"length": 2, "earliest_not_after": 1767225599, "seconds_until_earliest_expiry": 6220800, "earliest_from": "verified"},
  "ocsp": {"stapled": true, "status": "good", "verified": true, "error": "", "produced_at": 1760983200, "this_update": 1760983200, "next_update": 1761588000, "seconds_until_next_update": 518400, "revoked_at": 0, "revocation_reason": ""},
  "certificates": [
    {
      "subject_cn": "www.example.com",
      "subject": "CN=www.example.com,O=Example",
      "issuer_cn": "Example Issuing CA",
      "issuer": "CN=Example Issuing CA,O=Example",
      "serial": "3f2a9c",
      "dns_names": ["www.example.com", "example.com"],
      "ip_addresses": [],
      "email_addresses": [],
      "uris": [],
      "not_before": 1759276800,
      "not_before_rfc3339": "2025-10-01T00:00:00Z",
      "not_after": 1767225599,
      "not_after_rfc3339": "2025-12-31T23:59:59Z",
      "seconds_until_expiry": 6220800,
      "is_ca": false,
      "signature_algorithm": "SHA256-RSA",
      "sha256_fingerprint": "9f86d0..."
    }
  ]
}
```

- `certificates` is the chain as the server presented it, its own
  certificate first. Each certificate's subject alternative names are
  `dns_names`, `ip_addresses`, `email_addresses` and `uris`; `serial` is
  hexadecimal, in lower case; times are Unix seconds, and RFC 3339 in UTC
  beside them; `seconds_until_expiry` is `not_after` less the time of the
  scrape, negative once the certificate has expired.
- `not_after` and `seconds_until_expiry` at the top are the first
  certificate's, the server's own, for the rule that wants nothing else.
- `chain.length` is how many certificates were presented.
- `chain.earliest_not_after` and `seconds_until_earliest_expiry` are when
  the chain stops verifying.
  - For a chain that verifies, they come from the chains that it verifies
    by. Each runs from the server's certificate to a trusted root and ends
    when the first of its certificates expires, the root included. A client
    trusts the server while any one of those chains holds, so the value is
    the latest of those ends. A certificate that the server sends but no
    client needs is left out, such as an expired cross-signed root (Let's
    Encrypt's servers sent DST Root CA X3 long after it expired). Otherwise
    it would keep the expiry in the past, and an alert on it would fire for
    good.
  - For a chain that does not verify, they come from the first of the
    presented certificates to expire.

  `chain.earliest_from` says which: `verified` or `presented`.
  `certificates` is the presented chain either way.
- `verified` says whether the chain verifies as a TLS client would verify
  it: the server's certificate for `server_name` or the target's host, with
  the others as intermediates, up to the system's roots and those of
  `tls.ca_file`, at the time of the scrape. `verify_error` says why not:
  `x509: certificate signed by unknown authority`, `x509: certificate has
  expired or is not yet valid: ...`, `x509: certificate is valid for
  a.example.com, not b.example.com`.
- `ocsp` is the OCSP response the server stapled to the handshake, which
  the exporter asks for, as every Go client does. A certificate can be in
  date and revoked, and a server whose staple has gone stale makes clients
  that require one, `Must-Staple`, refuse it:
  - `stapled`: whether the server sent one. Without one the rest is empty.
  - `status`: `good`, `revoked` or `unknown`, the status the response gives
    the server's certificate; `""` for one that cannot be read.
  - `verified`: whether its signature is the issuer's, or a responder's
    the issuer delegated to, and it is of the server's certificate. The
    issuer is the certificate after the server's in the chain it verified
    by, or as presented when it verified by none. `error` says why not, or
    why it could not be read; a response whose signature does not check is
    read for its status and times all the same.
  - `produced_at`, `this_update` and `next_update`, Unix seconds, and
    `seconds_until_next_update`, negative once the staple is past its next
    update: a server that kept serving an old one. `next_update` is `0`
    when the responder names none.
  - `revoked_at` and `revocation_reason` of a revoked certificate, the
    reason as RFC 5280 names it: `keyCompromise`, `superseded`.

  The responder is never asked: the exporter reads what the server sent,
  and asks no third party about the target. A staple, whatever it says,
  does not fail the scrape.
- `tls_version` and `cipher_suite` are what the handshake settled on.
- `key_exchange` is the group the key exchange used, by its IANA name:
  `X25519MLKEM768`, `X25519`, `CurveP256` and so on, and `""` for a TLS 1.2
  handshake without an elliptic curve. `key_exchange_post_quantum` is true
  for a post-quantum hybrid of ML-KEM: `X25519MLKEM768`,
  `SecP256r1MLKEM768` or `SecP384r1MLKEM1024`. The collector offers the
  groups Go offers, these hybrids first, so a server that takes one of them
  negotiates it, as a browser would.
- `starttls` is the protocol whose request began TLS, `smtp`, `imap`,
  `pop3` or `ftp`, and `""` without [`starttls`](#starttls). Nothing the
  server said before TLS is in the document.
- `duration_seconds` is how long the connection and the handshake took,
  and with `starttls` the greeting and the request for TLS before it.

**A chain that does not verify does not fail the scrape.** The expiry of a
certificate that nobody trusts is still worth knowing, so the document is
answered with `verified` false and the reason. What fails the scrape, in the
`tls` stage, is a handshake that does not happen:

- nothing listening;
- a server that does not answer within the deadline;
- a server that speaks no TLS;
- a server that refuses the handshake, as one that requires a client
  certificate that the collector does not have may;
- with `starttls`, a server that does not begin TLS ([STARTTLS](#starttls)).

## Examples

Days left on the certificate, labelled with its subject, and an alert-ready
flag for one that expires within 14 days:

```yaml
  - name: certificate_days
    request:
      type: tlscert
    transform:
      type: jq
    metrics:
      - name: tls_certificate_days_left
        expression: .seconds_until_expiry / 86400 | floor
        labels:
          - name: subject
            expression: .certificates[0].subject_cn
      - name: tls_certificate_expiring
        expression: if .seconds_until_expiry < 14 * 86400 then 1 else 0 end
```

The stapled OCSP response: whether the certificate is revoked, and whether
the staple is stale or missing, for a server that should staple one:

```yaml
      - name: tls_ocsp_stapled
        expression: if .ocsp.stapled then 1 else 0 end
      - name: tls_ocsp_revoked
        expression: if .ocsp.status == "revoked" then 1 else 0 end
      - name: tls_ocsp_seconds_until_next_update
        expression: .ocsp | select(.next_update > 0) | .seconds_until_next_update
```

Whether the server negotiates a post-quantum key exchange, with the group
it chose, a series a target:

```yaml
      - name: tls_post_quantum_key_exchange
        expression: if .key_exchange_post_quantum then 1 else 0 end
        labels:
          - name: key_exchange
            expression: .key_exchange
```

## Static targets

A static target names `host:port`, and may set `timeout`; `starttls` is
the collector's:

```yaml
interval: 1h
targets:
  - name: www
    collector: certificates
    target: www.example.com:443
```

## Errors and self-metrics

A failed handshake is reported in the `tls` stage and follows
`error_handling.on_fetch_error`, naming the server:
`TLS handshake with www.example.com:443: ...`, or, with `starttls`, the
step that failed, such as `the server mx.example.com:25 did not begin TLS:
it answered STARTTLS with "454 4.7.0 TLS not available\r\n", not 220`. A host the target lists
refuse counts in `http_exporter_targets_refused_total`, answered `403`.
Transforms see no status (`$status` is `null`, Python's
`response.status_code` `None`) and the header
`Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows the handshake in
its request section — the server, the name sent as SNI, whether a client
certificate was presented, and how it ended:

```text
Requests
  1. HANDSHAKE tls://www.example.com:443 -> TLS 1.3, 2 certificates, verified in 31ms
     Tls-Client-Certificate: no
     Tls-Server-Name: www.example.com
```

With `starttls` the section names the protocol in `Tls-Starttls`, and its
outcome shows the greeting and each command and answer, quoted, before the
handshake's, or before its error when the handshake after them fails:

```text
Requests
  1. HANDSHAKE tls://mail.example.com:110 -> greeted with "+OK Dovecot ready.\r\n"; sent "STLS\r\n", answered "+OK Begin TLS negotiation now.\r\n"; TLS 1.3, 2 certificates, verified in 45ms
     Tls-Client-Certificate: no
     Tls-Server-Name: mail.example.com
     Tls-Starttls: pop3
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a handshake is labelled `url="tls://www.example.com:443"` and
`http_method="HANDSHAKE"`.

## Specification

This is the `tlscert` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `tlscert` collector makes a TLS handshake with the probe's `target` and
hands the certificates the server presented to the transforms as a JSON
document. Nothing MUST be sent over TLS, and nothing in plaintext but the
request for TLS of `starttls`; the connection MUST be closed after the
handshake. Its keys are `tls`, `starttls` and `allowed_targets` /
`denied_targets`:

| Key | Default | Rule |
| --- | --- | --- |
| `tls` | none | `http`'s block, read by the same code: `ca_file` adds roots to the system's, `cert_file` and `key_file` (both or neither, refused at load otherwise) a client certificate, `server_name` the name sent as SNI and verified, the target's host when unset. `insecure_skip_verify` true MUST be refused at load, and by the schema (§ 24.3). The files MUST be read at every handshake, and by `--dry-run`, which MUST warn of one a handshake would fail on. |
| `starttls` | none | `tcp`'s key, one key of the common part with one meaning: `smtp`, `imap`, `pop3` or `ftp`, exactly, anything else refused at load naming the four; the configuration's alone, which no static target or probe MAY set. |
| `allowed_targets`, `denied_targets` | none | As for `http`: the host's name before the connection, and the address the connection is made to. |

- A target MUST be `host`, `host:port` or `[v6]:port`, port 443 when left
  out, or with `starttls` the port registered for the protocol: 25 for
  `smtp`, 143 for `imap`, 110 for `pop3`, 21 for `ftp`; a scheme, path, query or user and a port outside 1–65535 MUST be
  refused, a probe's with `400` before anything is dialed and a static
  target's at load. A probe MUST take `timeout` and `param_<name>`
  parameters, and a static target's request block `timeout`.
- The handshake MUST take whatever chain the server presents, and the
  chain MUST then be verified as a TLS client would: the first certificate
  for `server_name`, the others as intermediates, up to the system's roots
  and `ca_file`'s, at the time of the scrape. A chain that does not verify
  MUST NOT fail the scrape: the document MUST say `verified` false with the
  error's text as `verify_error`. A connection that fails, a handshake that
  fails and a deadline that comes first MUST fail the scrape in the `tls`
  stage, naming `host:port`.
- The answer MUST be a JSON document of `host`, `port`, `server_name`,
  `starttls` (the protocol, `""` without it), `tls_version` and `cipher_suite` as the handshake settled them,
  `key_exchange`, the group of the key exchange by its IANA name (`""`
  for none), and `key_exchange_post_quantum`, true for an ML-KEM hybrid,
  `verified`, `verify_error`, `duration_seconds`, the first certificate's
  `not_after` and `seconds_until_expiry`, `chain` (`length`,
  `earliest_not_after`, `seconds_until_earliest_expiry`, `earliest_from`)
  and `certificates`, the chain as presented, each with `subject_cn`,
  `subject`, `issuer_cn`, `issuer`, `serial` (lower-case hexadecimal),
  `dns_names`, `ip_addresses`, `email_addresses`, `uris`, `not_before` and
  `not_after` in Unix seconds and as RFC 3339 in UTC (`_rfc3339`),
  `seconds_until_expiry` (negative once expired), `is_ca`,
  `signature_algorithm` and `sha256_fingerprint`; and `ocsp`, of the OCSP
  response the server stapled, which the handshake MUST ask for.
- `ocsp` MUST hold `stapled`, whether one was; `status`, `good`, `revoked`
  or `unknown`, `""` without one or of one that cannot be read; `verified`,
  whether `golang.org/x/crypto/ocsp` checked its signature against the
  server certificate's issuer — the certificate after it in the first
  chain it verified by, or as presented when it verified by none — or a
  responder that issuer delegated to, and that it is of the server's
  certificate; `error`, why not, or why it could not be read, a response
  whose signature does not check read for its status and times all the
  same; `produced_at`, `this_update` and `next_update` in Unix seconds,
  `next_update` 0 when the responder names none, and
  `seconds_until_next_update`, `next_update` less the time of the scrape;
  and of a revoked certificate `revoked_at` and `revocation_reason`, RFC
  5280's name of the reason (`keyCompromise`). A staple MUST NOT fail the
  scrape, whatever it is.
- `chain.length` MUST be the number of certificates presented. When the
  chain verifies, `chain.earliest_not_after` MUST be, over the chains the
  verification built from the server's certificate to a trusted root, the
  latest of each chain's earliest `not_after`, its root included, and
  `earliest_from` MUST be `verified`; a presented certificate on none of
  those chains, such as an expired cross-signed root, MUST NOT count. When
  it does not verify, `earliest_not_after` MUST be the earliest `not_after`
  of the presented certificates and `earliest_from` MUST be `presented`.
  `seconds_until_earliest_expiry` MUST be `earliest_not_after` less the
  time of the scrape. `verified`, `verify_error` and `certificates` MUST be
  of the presented chain either way.
- Without `starttls` the handshake MUST start at the connection's first
  byte. With it the scrape MUST speak the request for TLS `tcp`'s
  `starttls` speaks ([`tcp`](TCP.md#specification)), by the same code: read the greeting, which
  MUST begin `220` (`smtp`, `ftp`), `* OK` in any case (`imap`) or `+OK`
  (`pop3`), then write only the protocol's request for TLS, `EHLO` naming
  the client by the connection's local address as an address literal and,
  when its `250` answer lists `STARTTLS`, `STARTTLS`, answered `220`;
  `a1 STARTTLS`, answered `a1 OK`, the tag in any case; `STLS`, answered
  `+OK`; `AUTH TLS`, answered `234`, after the `120` replies an FTP server
  may greet with before its `220` ([`tcp`](TCP.md#specification)). The greeting and each
  answer MUST be held to
  `limits.max_response_bytes`, a reply past it failing as a limit exceeded
  that names that key, and with the dialogue's reads and writes to the
  scrape's deadline and cancellation. A greeting that does not begin so, a
  server that does not list `STARTTLS`, answers otherwise, closes the
  connection or writes any byte after its yes before the handshake MUST
  fail the scrape in the `tls` stage, naming the step and, where the
  server answered, quoting it with `model.Quoted`, so a probe's caller is
  told it withheld (§ 19.4); the scrape MUST NOT go on without TLS. The
  handshake and the document MUST then be those without `starttls`, the
  document's `starttls` naming the protocol; nothing the server said
  before TLS MAY be in the document.
- The decoder MUST be `json`, as for `grpc`; another decoder, and a
  transform other than `jq`, `yq` and `python`, MUST be refused at load.
- A debug probe's request section MUST show `HANDSHAKE`, `tls://host:port`,
  the name sent as SNI, whether a client certificate is presented and, with
  `starttls`, the protocol as `Tls-Starttls`, with the version, the number
  of certificates and whether the chain verified, or the error, as its
  outcome, which with `starttls` MUST begin with the greeting and each
  command sent and the server's answer, quoted, before the handshake's
  outcome or its error. The per-request `url` label MUST be
  `tls://host:port` and `http_method` MUST be `HANDSHAKE`.
