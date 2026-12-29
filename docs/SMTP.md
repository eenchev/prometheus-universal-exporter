# SMTP

The `smtp` request type talks to a mail server as a client about to send a
message does, and stops before the message. It reads the greeting, says
`EHLO`, begins TLS with `STARTTLS`, logs in with `AUTH` when the collector
has an account, and, when the collector names a sender and recipients, asks
the server about them with `MAIL FROM` and `RCPT TO`. No `DATA` follows, so
nothing is ever sent. What the server said at each step is handed to the
transforms as one JSON document. Use it to watch:

- that a mail server greets, offers TLS and takes the account your
  applications send with, before they find out;
- what a server advertises: its size limit, its `AUTH` mechanisms, whether
  `STARTTLS` is on offer;
- whether a server would take mail for an address, by its answer to
  `RCPT TO`;
- the certificate the server presents, with
  [`$tls`](REQUESTS-RETRIES.md#timings-tls-and-the-final-url).

The [`tcp` type](TCP.md) can hold the same conversation as `steps` of text;
this type knows the protocol, so the answers come as numbers and labels,
and it can log in.

The type is opt-in: the default build and the published image leave it out
(see [Building with smtp](#building-with-smtp)).

## Building with smtp

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=smtp              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=smtp -t exporter:smtp .
go build -tags "$(sh tools/request-type-tags.sh '' '' smtp)" .
```

The build tag is `request_type_smtp`. A build without the type refuses a
configuration with an `smtp` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: mail
    request:
      type: smtp
      username: monitor@example.com
      password_file: /etc/exporter/smtp-password
      mail_from: monitor@example.com
      rcpt_to: [postmaster@example.com]
    transform:
      type: jq
    metrics:
      - name: smtp_tls
        description: Whether the session is over TLS
        expression: .tls
      - name: smtp_size_limit_bytes
        description: The largest message the server takes
        expression: .size
      - name: smtp_auth_mechanism_offered
        items: .auth_mechanisms[]
        expression: "1"
        labels:
          - name: mechanism
            expression: .
      - name: smtp_recipient_accepted
        description: Whether the server would take mail for the address
        items: .rcpt_to[]
        expression: .accepted
        labels:
          - name: address
            expression: .address
          - name: code
            expression: .code
```

```text
/probe?collector=mail&target=smtp.example.com:587
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `smtp`. |
| `starttls` | `auto` | `auto` begins TLS with `STARTTLS` where the server offers it; `required` fails the scrape where it does not; `never` leaves the session in plaintext. Not for an `smtps://` target. |
| `hello` | the exporter's address, as `[192.0.2.7]` | The name given in `EHLO`. |
| `username`, `password_file` | — | The account `AUTH` logs in with. The file is read at each scrape. Left out, the session does not log in. |
| `auth` | `plain`, or `login` where the server offers that alone | The mechanism: `plain`, `login`, `cram-md5`, `xoauth2` or `oauthbearer`. |
| `xoauth2` | — | Where the access token of `xoauth2` and `oauthbearer` comes from (see [XOAUTH2](#xoauth2)); it implies `auth: xoauth2`. |
| `mail_from` | — | The sender `MAIL FROM` names, or `<>` for the null sender. May contain `{{param_name}}` placeholders. |
| `rcpt_to` | — | Up to 20 recipients, each asked with a `RCPT TO` of its own, after `mail_from`. May contain placeholders. |
| `tls` | — | How the server's certificate is verified, and a client certificate, as for [any type that speaks TLS](REQUESTS-PAGINATION.md#tls). |
| `limits.max_response_bytes` | `10MiB` | The most the server's replies may be, together. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |
| `retry` | — | A connection that could not be made, or that the server closed before it greeted, is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |

A probe takes `timeout` and `param_<name>` parameters, which fill the
placeholders of `mail_from`, `rcpt_to` and the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). A value written into an address
may hold no blank, angle bracket or control character, so a probe adds no
command.

The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

A password or a token is never sent over a connection that is not TLS: a
server that offers no `STARTTLS` fails the scrape before `AUTH`, unless
`starttls: never` says the server has none.

## The target

The target is `host`, `host:port`, `smtp://host:port` or
`smtps://host:port`. The port is 25, and 465 for `smtps://`, whose session
is TLS from the first byte; write the port for submission,
`smtp.example.com:587`. A path, a user or another scheme is refused with
`400` before anything is sent. Logs and labels show the target as
`smtp://host:port` or `smtps://host:port`.

## The document

```json
{
  "greeting": {"code": 220, "text": "smtp.example.com ESMTP ready"},
  "tls": true,
  "starttls": true,
  "extensions": {"SIZE": "35882577", "8BITMIME": true, "AUTH": "LOGIN PLAIN XOAUTH2", "PIPELINING": true},
  "auth_mechanisms": ["LOGIN", "PLAIN", "XOAUTH2"],
  "size": 35882577,
  "auth": {"mechanism": "PLAIN", "code": 235},
  "mail_from": {"address": "monitor@example.com", "code": 250, "accepted": true, "text": "2.1.0 OK"},
  "rcpt_to": [
    {"address": "postmaster@example.com", "code": 250, "accepted": true, "text": "2.1.5 OK"}
  ]
}
```

`extensions` are those of the `EHLO` within TLS when TLS was begun, each
with its parameters as text, or `true` when it has none. `size` is `SIZE`'s
limit, `null` when the server names none. `auth` and `mail_from` are `null`
when the session did not get that far, and `rcpt_to` is empty. `accepted`
is whether the code is a 2xx.

A recipient the server refuses is an answer: it is in the document with its
code and text, and the scrape succeeds. So is a refused `MAIL FROM`, after
which no `RCPT TO` is sent.

## Gmail

`smtp.gmail.com` takes `PLAIN`, `LOGIN`, `XOAUTH2` and `OAUTHBEARER`, on
port 587 with `STARTTLS` and on 465 with TLS from the first byte.

With an [app password](https://support.google.com/accounts/answer/185833),
which an account with 2-Step Verification can make, `PLAIN` and `LOGIN`
work as with any server:

```yaml
request:
  type: smtp
  username: monitor@example.com
  password_file: /etc/exporter/gmail-app-password   # the 16 letters
  # auth: login                                     # PLAIN is the default
```

```text
/probe?collector=gmail&target=smtp.gmail.com:587
/probe?collector=gmail&target=smtps://smtp.gmail.com
```

Without one, as for a Workspace account whose administrator allows OAuth
alone, use `XOAUTH2`.

Gmail's submission servers answer `RCPT TO` with 250 for any well-formed
address, and report what cannot be delivered later, by mail. A recipient
check says something about a mailbox only when it asks the servers that
take the domain's mail, its MX hosts, on port 25.

### XOAUTH2

`AUTH XOAUTH2` sends the account's name and an OAuth 2.0 access token; the
[`imap`](IMAP.md#gmail) and [`pop3`](POP3.md#gmail-and-microsoft-365)
types log in with the same block.
Gmail's last an hour, so the collector either reads one that something else
keeps current, or gets its own with a refresh token:

```yaml
request:
  type: smtp
  username: monitor@example.com
  xoauth2:
    token_url: https://oauth2.googleapis.com/token
    client_id: 1234567890-abc.apps.googleusercontent.com
    client_secret_file: /etc/exporter/gmail-client-secret
    refresh_token_file: /etc/exporter/gmail-refresh-token
    scopes: [https://mail.google.com/]
```

| Key | Notes |
| --- | --- |
| `token_file` | A file holding an access token, read at each scrape. Not beside the keys below. |
| `grant_type` | `refresh_token`, the default, or `client_credentials` ([An application's own token](#an-applications-own-token)). |
| `token_url` | The token endpoint of the grant, `https://`. |
| `client_id`, `client_id_file` | The OAuth client's id, written or in a file. One of them. |
| `client_secret_file` | The client's secret; left out for a public client, required with `client_credentials`. |
| `refresh_token_file` | The refresh token, read when a token is asked for. Not with `client_credentials`. |
| `keep_file` | Where a refresh token the endpoint answers in place of the file's is kept across restarts, an absolute path that can be written. Not with `client_credentials`. |
| `scopes` | Sent as `scope`. For Gmail, `https://mail.google.com/`. |

The token that the endpoint answers with is kept until a minute before it
expires, so the endpoint is asked about once an hour, and again when the
server refuses the kept token. The request to the endpoint is made with the
system's certificates and the proxy that the environment names;
`request.tls` and the collector's target lists apply to the mail server.

An endpoint may answer with a new refresh token in place of the one sent, as
Microsoft's does. The new one is sent from then on, until the file holds
another. A reload keeps it, and `keep_file` keeps it across restarts, as it
does for an `oauth2` login ([Rotated refresh
tokens](AUTHENTICATION.md#rotated-refresh-tokens)); without it, a restart
sends the file's again. Collectors that send the same refresh token to the same
endpoint, such as an `imap` and an `smtp` one of a mailbox, share the new one
and ask one at a time, so that no refresh token is sent twice. A scrape that
ends before the endpoint answers leaves the answer to the next one. A scrape that
ends before the endpoint answers leaves the answer to the next one.

The refresh token is made once, by a consent for the scope with a client of
your Google Cloud project: `--login.authorize` runs it in a browser and
writes the token to `refresh_token_file` ([Signing in in a
browser](AUTHENTICATION.md#signing-in-in-a-browser)). A client left in
"Testing" has its refresh tokens expire after seven days.

`auth: oauthbearer` sends the same token as `OAUTHBEARER` (RFC 7628), the
standard form of the login, for a server that offers that and no
`XOAUTH2`.

#### An application's own token

A refresh token is one person's consent to one mailbox. A service account
has none: its application asks for a token of its own with the client
credentials grant, and logs in with it to each mailbox it was given:

```yaml
request:
  type: smtp
  username: alerts@example.com
  xoauth2:
    grant_type: client_credentials
    token_url: https://login.microsoftonline.com/<tenant>/oauth2/v2.0/token
    client_id: 00000000-0000-0000-0000-000000000000
    client_secret_file: /etc/exporter/app-secret
    scopes: [https://outlook.office365.com/.default]
```

That is Microsoft 365's form of it, which takes `xoauth2` and not
`oauthbearer`. The application must:

- have the application permission of the protocol (`SMTP.SendAsApp`,
  `IMAP.AccessAsApp` or `POP.AccessAsApp`), with an administrator's consent;
- be registered in Exchange Online as a service principal;
- be given the mailbox, as
  [Microsoft describes](https://learn.microsoft.com/en-us/exchange/client-developer/legacy-protocols/how-to-authenticate-an-imap-pop-smtp-application-by-using-oauth).

The scope is `https://outlook.office365.com/.default` for all three
protocols. Gmail has no such grant: a mailbox there takes a refresh token or
an app password. A [static target](#static-targets) of such a collector
names another mailbox with its `username` alone.

## Static targets

A [static target](STATIC-TARGETS.md) of an `smtp` collector is a mail
server, written as a probe's target is. Its `request` may set `timeout` and `retry`, and
`username`, `password_file` and `tls` for a server with an account or a
certificate authority of its own.

- A target that sets `username` logs in with its own `password_file`.
- A `tls` block replaces the collector's whole block.
- A target of a collector that logs in with a token sets no
  `password_file`. Its `username` alone names the mailbox that the
  collector's token logs in to, which is how one
  [application's token](#an-applications-own-token) watches many mailboxes.

## Limits

A scrape ends at its deadline, the probe's `timeout` or the scrape
timeout, and after 30 seconds when it has neither. One reply may be 64 KiB,
and the replies together `max_response_bytes`; more fails the scrape as a
limit exceeded. One connection is made for each scrape and closed with
`QUIT`; none is kept.

## Errors and self-metrics

The scrape fails, naming the server and its reply, when the greeting is not
a 220, `EHLO` or `STARTTLS` is refused, TLS cannot be begun where it must
be, the certificate does not verify, or `AUTH` is refused:

```text
the server smtp.example.com:587 refused AUTH PLAIN for monitor@example.com with 535 5.7.8 Username and Password not accepted.
```

That is the exporter's log; whoever called `/probe` is answered the code
and `[withheld; in the exporter's log]` for the server's words, as for
[any failed probe](FAILURES.md#what-a-failed-probes-caller-is-told). A password and a token are in no error, log line or debug report: a
[debug probe](DEBUGGING.md#debug-probes) shows each command and its reply, with
`AUTH PLAIN ***` for the ones that carry a credential.

With `web.self_metrics.groups.per_request`, a scrape is labelled with
`smtp://host:port` and, as `http_method`, how far the session goes: `EHLO`,
`AUTH`, `MAIL` or `RCPT`.

## Limitations

- Nothing is sent: there is no `DATA`, and so no check that a message is
  delivered. Watch delivery from the receiving side.
- `AUTH` is `PLAIN`, `LOGIN`, `CRAM-MD5`, `XOAUTH2` or `OAUTHBEARER`.
  `NTLM`, `GSSAPI` and `SCRAM` are not spoken.
- A recipient check is what the server answers at `RCPT TO`, which many
  servers answer with 250 for every address, so as not to tell which
  exist.
- `VRFY` and `EXPN` are not sent.

## Troubleshooting

- **`the account's credential is not sent over a connection that is not
  TLS`**: the server offered no `STARTTLS`. Use port 587, or `smtps://` on
  465; `starttls: never` only for a server that has no TLS at all.
- **`535 5.7.8 Username and Password not accepted` from Gmail**: the
  account's own password is not taken; use an app password or `xoauth2`.
- **`the token endpoint ... answered HTTP status 400, invalid_grant`**: the
  refresh token was revoked or has expired; make a new one.
- **`greeted with 554`**, or a timeout on port 25: the server, or the
  network between, refuses this client; many networks block port 25
  outbound.
- **`x509: certificate signed by unknown authority`**: name the server's
  authority in `tls.ca_file`.

## Specification

This is the `smtp` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `smtp` collector holds an SMTP session (RFC 5321) with the probe's
`target` up to, and never including, `DATA`, and hands what the server said
to the transforms as a JSON document. It MUST need nothing outside Go's
standard library, and MUST be opt-in: in no build that does not ask for it
with `request_type_smtp`.

| Key | Default | Rule |
| --- | --- | --- |
| `starttls` | `auto` | `auto`, `required` or `never`; anything else MUST be refused at load. |
| `hello` | the connection's local address as an address literal | No blank, control character or placeholder. |
| `mail_from` | — | An address, `local@domain`, or `<>`; MAY hold placeholders. |
| `rcpt_to` | — | At most 20 addresses, never `<>`, only beside `mail_from`; each MAY hold placeholders. |

Of the common part it takes `username`, `password_file`, `auth`, `xoauth2`,
`tls`, `retry`, `allowed_targets` and
`denied_targets`, the login's keys as [`imap` does](IMAP.md#specification). `auth` MUST be
`plain`, `login`, `cram-md5`, `xoauth2` or `oauthbearer`, which the schema
MUST hold it to for the type, and left out is `plain` where the server
offers it, else `login`. It MUST need `username`; `plain`, `login` and
`cram-md5` MUST need `password_file`, and `xoauth2` and `oauthbearer` the
`xoauth2` block and no `password_file`. `xoauth2` MUST be `token_file`, or
`token_url` (https, no credentials) with one of `client_id` and
`client_id_file` and, by its `grant_type`: for `refresh_token`, which it is
left out, `refresh_token_file` and optionally `client_secret_file`; for
`client_credentials`, `client_secret_file` and no `refresh_token_file`;
optionally `scopes`, and with `refresh_token` `keep_file`, an absolute path
other than `refresh_token_file`. Both sources together, and another `grant_type`, MUST be
refused. The block implies `auth: xoauth2`. A static target's request
block takes `timeout`, `retry`, `username`, `password_file` and `tls`; under a
collector that logs in with a token its `password_file` MUST be refused at
load, and its `username` alone MUST be the account a scrape of it logs in
to with the collector's token.

- A target MUST be `host`, `host:port`, `smtp://host:port` or
  `smtps://host:port`, port 25, and 465 for `smtps://`; anything else, a
  path and a user MUST be refused, a probe's with `400` before anything is
  sent. `smtps://` MUST be TLS from the first byte, and MUST be refused for
  a collector whose `starttls` is `required` or `never`.
- The session MUST be: the greeting, which MUST be a 220; `EHLO`; where
  the server offers `STARTTLS` and the mode is not `never`, `STARTTLS`, the
  handshake with the `tls` block's settings, and `EHLO` again, whose
  extensions replace the first's; `AUTH` when the collector has a
  `username`; `MAIL FROM` and, when it is accepted, each `RCPT TO`, then
  `RSET`; `QUIT`. The replies to `RSET` and `QUIT` MUST NOT be waited for
  longer than a second each. `DATA` MUST never be sent. `required` MUST fail the
  scrape where `STARTTLS` is not offered.
- Bytes the server sent after its answer to `STARTTLS` and before the
  handshake MUST fail the scrape, and MUST NOT be read as the server's.
- A credential MUST NOT be sent over a connection that is not TLS unless
  the mode is `never`: the scrape MUST fail before `AUTH`.
- `PLAIN` MUST be sent as RFC 4616 has it with an empty authorization
  identity, `LOGIN` as the username and the password each in answer to a
  334, `CRAM-MD5` as the username and the HMAC-MD5, in lower-case
  hexadecimal, of the server's challenge keyed by the password (RFC 2195),
  in answer to it, the challenge taken as the server wrote it, whole, and
  `XOAUTH2` as
  `user=<username>^Aauth=Bearer <token>^A^A`; a 334 in answer to `XOAUTH2`
  MUST be answered with an empty line. `OAUTHBEARER` MUST be
  `n,a=<username>,^Ahost=<host>^Aport=<port>^Aauth=Bearer <token>^A^A`
  (RFC 7628), a `=` and a `,` of the username written `=3D` and `=2C`, and
  a 334 in answer to it MUST be answered with the one byte `^A`. A mechanism
  the server does not offer, and any answer but 235, MUST fail the scrape,
  naming the mechanism, the account and the server's reply.
- An access token of a grant MUST be asked of `token_url` with
  `grant_type=refresh_token` or `grant_type=client_credentials`, the
  latter without a refresh token, the files read then, and MUST be kept
  until a minute before `expires_in` and forgotten when the server refuses
  it; one of `token_file` MUST be read at every scrape. A refresh token the
  endpoint answers in place of the one sent MUST be sent from then on, until
  `refresh_token_file` holds another than it did, by every collector that
  sends the same file's token to the same endpoint, an `oauth2` login's
  among them; those requests MUST be made one at a time, and an answer that
  comes after the scrape that asked has ended MUST be kept. With `keep_file` it
MUST be written there and read again as an `oauth2` login's is. Scrapes that need a
  token at once MUST wait for one request for it. `expires_in` MUST be read
  as a number or the text of one. A reload MUST drop the
  access tokens of a collector it removed or whose `xoauth2` it changed, those a
  scrape is asking for once it is done, and at most 1,000 grants' tokens
  MUST be kept.
- A placeholder's value written into an address MUST hold no blank, angle
  bracket or control character, and the address filled MUST be an address;
  otherwise the scrape MUST fail before anything is sent.
- A refused `MAIL FROM` and a refused `RCPT TO` are answers: they MUST be
  in the document, and MUST NOT fail the scrape.
- The answer MUST be a JSON document of `greeting` (`code`, `text`), `tls`,
  `starttls`, `extensions` (each keyword in upper case with its parameters
  as text, or `true`), `auth_mechanisms` sorted, `size` or `null`, `auth`
  (`mechanism`, `code`) or `null`, `mail_from` (`address`, `code`,
  `accepted`, `text`) or `null`, and `rcpt_to`, a list of the same. The
  decoder MUST be `json`. `$tls` MUST describe the session's certificate.
- One reply MUST be at most 64 KiB, a longer one failing the scrape when
  that much has come, and the replies together the response limit, more
  failing as a limit exceeded. The deadline MUST bound the
  whole scrape, 30 seconds when none is set.
- A failure MUST tell a probe's caller a reply's code and not its text,
  nor the mechanisms the server offers, nor a line that is no reply, which
  are the answer's (§ 19.4).
- A password, a token and the line that carries one MUST be in no error,
  log line, trace or debug report, which MUST show the command masked. The
  per-request `url` label MUST be `smtp://host:port` or `smtps://host:port`,
  and `http_method` `EHLO`, `AUTH`, `MAIL` or `RCPT`, the furthest the
  collector goes.
