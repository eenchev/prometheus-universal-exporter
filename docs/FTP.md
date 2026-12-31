# FTP

The `ftp` request type reads one file from an FTP server and hands it to the
decoder that its extension names, as [`sshfile`](SSHFILE.md) reads one over
SFTP and [`localfile`](LOCALFILE.md) one from the exporter's own disk. It is
for the systems that still drop their files on an FTP server: a CSV that a
batch job leaves every night, or a status file that an appliance exports.

It only reads: the commands that store, rename or delete are not in the
code. Plaintext FTP, explicit TLS (`AUTH TLS`) and TLS from the first byte
are spoken.

The type is opt-in: the default build and the published image leave it out
(see [Building with ftp](#building-with-ftp)).

## Building with ftp

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=ftp              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=ftp -t exporter:ftp .
go build -tags "$(sh tools/request-type-tags.sh '' '' ftp)" .
```

The build tag is `request_type_ftp`. A build without the type refuses a
configuration with an `ftp` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: meters
    request:
      type: ftp
      root: /exports
      path: "{{param_site}}/meters.csv"
      max_age: 26h
      username: exporter
      password_file: /etc/exporter/ftp-password
      tls:
        ca_file: /etc/exporter/ftp-ca.pem
    transform:
      type: csv
    metrics:
      - name: meter_energy_joules
        expression: kwh
        scale: 3600000
        labels:
          - name: meter
            expression: meter
```

```text
/probe?collector=meters&param_site=berlin&target=ftpes://files.example.com
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `ftp`. |
| `root` | — | **Required.** The directory the collector may read under, absolute. |
| `path` | — | The file, relative to `root`. May contain `{{param_name}}` placeholders, each value one path element. A probe's `path` parameter replaces it. |
| `max_age` | — | Fail the scrape when the file was last modified longer ago, by the server's `MDTM`. |
| `username`, `password_file` | `anonymous` | The account. The file is read at each scrape. |
| `tls` | — | How the server's certificate is verified, and a client certificate, as for [any type that speaks TLS](REQUESTS-PAGINATION.md#tls). |
| `limits.max_response_bytes` | `10MiB` | The largest file read. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |
| `retry` | — | A connection that could not be made, or that the server closed before it greeted, is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |

The file is named as a [`localfile`](LOCALFILE.md) collector's is: a
placeholder's value may hold no `/`, and neither `path` nor the `path`
parameter may lead outside `root`. The decoder is chosen by the file's
extension, as for a local file — `.json`, `.csv`, `.yaml`, `.xml`, `.prom`
and the others [`decoder.type: auto`](LOCALFILE.md#formats) knows — and by
`decoder.type` when it is set. The transform must read that decoder: `csv`
for a CSV file, as above, `jq` or `yq` for JSON or YAML, `xpath` for XML and
`prometheus` for a `.prom` file
([which transform reads which decoder](DECODERS.md)). A file whose
extension picks a decoder the transform cannot read, `meters.csv` with `jq`,
is refused when the configuration loads, as for
[`localfile`](LOCALFILE.md#formats).

## The target

| Target | Connection |
| --- | --- |
| `host`, `host:port`, `ftp://host:port` | Plaintext, port 21. |
| `ftpes://host:port` | Explicit TLS, port 21: `AUTH TLS` before the account is sent. A target without a scheme is this too when the collector has a `tls` block. |
| `ftps://host:port` | TLS from the first byte, port 990. |

A path, a user or another scheme in the target is refused with `400`
before anything is sent: the file is `request.path`'s, and the account
`request.username`'s. `ftp://` is plaintext, the password with it, and is
refused beside a `tls` block.

## What a scrape does

A scrape uses one control connection: log in, `TYPE I`, `SIZE` and `MDTM`
for the file, a passive data connection, `RETR`, `SIZE` and `MDTM` again,
`QUIT`.

- A file whose size or modification time moved while it was read, as one
  that is still being uploaded, may have been read in part. It is read once
  more, and when it changes again the scrape fails, saying so: upload it
  under another name and rename it into place. A server that answers neither
  `SIZE` nor `MDTM` cannot tell, and is not asked again.

- The data connection is always passive (`EPSV`, or `PASV` for a server
  without it). The exporter makes it to the server that the control
  connection reached, whatever address the server's answer names, which
  also gets through NAT, and it goes through the collector's target lists.
- Under TLS, the data connection is TLS too, and resumes the control
  connection's session, as vsftpd and ProFTPD require.

The answer has `Last-Modified` when the server answered `MDTM`, and the
file's certificate is the control connection's for
[`$tls`](REQUESTS-RETRIES.md#timings-tls-and-the-final-url).

## Static targets

A [static target](STATIC-TARGETS.md) of an `ftp` collector is a server,
written as a probe's target is. Its `request` may set `path`, `timeout` and `retry`,
and `username`, `password_file` and `tls` for a server with an account or
a certificate authority of its own.

## Limits

A scrape ends at its deadline, the probe's `timeout` or the scrape
timeout, and after 30 seconds when it has neither. A file larger than
`max_response_bytes` fails the scrape as a limit exceeded: by its `SIZE`
before anything is transferred, and by what was read from a server without
`SIZE`. Two connections are made for each scrape, a third for a file read again,
and none is kept.

## Errors and self-metrics

A server's refusal fails the scrape with its reply:

```text
the server answered RETR /exports/berlin/meters.csv with 550 Failed to open file.
the server answered PASS *** with 530 Login incorrect.
```

Those are the exporter's log; whoever called `/probe` is answered the
command and the code, and `[withheld; in the exporter's log]` for the
server's words. The password is in no error, log line or debug report. With
`web.self_metrics.groups.per_request`, a scrape is labelled with the file's URL,
`ftp://host:port/exports/{{param_site}}/meters.csv`, and `RETR`.

## Limitations

- One file a scrape. A directory's files are not listed or read together,
  as `localfile` and `sshfile` read them with `files`.
- Passive mode only: the exporter never listens for the server.
- Binary transfer only, with no restart of a transfer cut short.
- `max_age` needs a server that answers `MDTM`; without it the scrape
  fails, saying so.
- SFTP is another protocol: use [`sshfile`](SSHFILE.md).

## Troubleshooting

- **`AUTH TLS` answered with 500 or 502**: the server has no explicit
  TLS. Use `ftp://`, or `ftps://` if it serves TLS on port 990.
- **`522 SSL connection failed; session reuse required`**, or a data
  connection that fails under TLS: something between the exporter and the
  server ends the TLS session, as an FTP-aware firewall does.
- **`the data connection: ... refused` or a timeout after `EPSV`**: the
  server's passive ports are not open to the exporter.
- **`550` for a file that is there**: the account's directory is not
  where `root` says; many servers confine an account to its home, where
  `/` is that home.

## Specification

This is the `ftp` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `ftp` collector reads one file from an FTP server (RFC 959) and hands
it to the decoder its extension names, as `localfile` and `sshfile` hand
theirs. It MUST need nothing outside Go's standard library, MUST be opt-in
(`request_type_ftp`), and MUST send no command but `AUTH`, `USER`, `PASS`,
`PBSZ`, `PROT`, `TYPE`, `SIZE`, `MDTM`, `EPSV`, `PASV`, `RETR` and `QUIT`.

It has no key of its own. Of the common part it takes `root` (required,
absolute, stored cleaned), `path` (relative, under `root`, placeholders
allowed), `max_age`, `username`, `password_file`
(only beside `username`), `tls`, `retry`, `allowed_targets` and
`denied_targets`. A probe takes `path`, `timeout` and `param_<name>`; a
static target's request block takes `path`, `timeout`, `retry`,
`username`, `password_file` and `tls`.

- A target MUST be `host`, `host:port` or `ftp://host:port`, port 21, in
  plaintext; `ftpes://host:port`, explicit TLS, which a target without a
  scheme MUST be too for a collector with a `tls` block; or
  `ftps://host:port`, port 990, TLS from the first byte. A path, a user,
  another scheme and `ftp://` beside a `tls` block MUST be refused, a probe's with `400` before anything
  is sent.
- The file MUST be named as a `localfile` collector's is (§ 5.1): a
  placeholder's value one path element, and neither the path nor the
  `path` parameter leading outside `root`. A path with a line break or a
  NUL MUST be refused before anything is sent.
- A scrape MUST: read the greeting, which MUST be a 220; for explicit TLS
  send `AUTH TLS` and make the handshake before the account is sent; log
  in with `USER` and, when asked, `PASS`, a 230 or a 232 to `USER` being a
  login with none, as `anonymous` when the collector
  has no `username`; under TLS send `PBSZ 0` and `PROT P`; send `TYPE I`;
  ask `SIZE` and `MDTM`, whose refusal is no failure; open a passive data
  connection; send `RETR`; read the file to the data connection's end; read
  the transfer's final reply, which MUST be a 226 or a 250; ask `SIZE` and
  `MDTM` again where the server answered one of them, a file whose size or time
  is another being read once more and refused when it changed again; and send
  `QUIT`, whose reply it MUST NOT wait for longer than a second. A reply of
  several lines MUST end at the line of its code and a blank, or of its
  code alone.
- The data connection MUST be passive, asked with `EPSV` and, where that
  is refused, `PASV`, and MUST be made to the address the control
  connection reached, whatever address the answer names, through the
  collector's target lists. Under TLS it MUST be TLS too, offering the
  control connection's session for resumption.
- A file whose `SIZE` or whose bytes read pass the response limit MUST
  fail the scrape as a limit exceeded, the first before a data connection
  is made. With `max_age`, a file `MDTM` says is older MUST fail the
  scrape, and so MUST a server that does not answer `MDTM`.
- The answer MUST be the file's bytes, with the `Content-Type` its
  extension names (§ 6), `Content-Length`, and `Last-Modified` when the
  server answered `MDTM`. `$tls` MUST describe the control connection's
  certificate.
- A failure MUST tell a probe's caller a reply's code and not its text,
  nor a line that is no reply, which are the answer's (§ 19.4).
- One reply MUST be at most 64 KiB, a longer one failing the scrape when
  that much has come. The deadline MUST bound the whole scrape, 30 seconds
  when none is set. The password MUST be in no error, log line, trace or debug report, which
  MUST show `PASS ***`. The per-request `url` label MUST be the file's URL,
  `ftp://`, `ftpes://` or `ftps://host:port/<root>/<path>`, with the
  path's placeholders as written, and `http_method` `RETR`.
