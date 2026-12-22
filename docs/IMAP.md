# IMAP

The `imap` request type logs in to a mail server as a mail client does, and
asks how much mail each mailbox holds: the greeting, `CAPABILITY`,
`STARTTLS`, a login, then `STATUS` for each mailbox that the collector
names. No message is read, marked or moved, and no mailbox is opened unless
the collector [counts messages by a search](#counting-messages-by-a-search),
which opens one read-only. What the server said is handed to the transforms
as one JSON document. Use it to watch:

- how many messages a mailbox holds and how many are unread, such as a
  support inbox nobody is answering or a queue a job should be emptying;
- how many messages match a search: unanswered for more than a day,
  flagged, from one sender;
- that a mail server greets, offers TLS and takes the account, before the
  people who use it find out;
- the folders of an account, each with its counts, and the account's quota;
- the certificate the server presents, with
  [`$tls`](REQUESTS-RETRIES.md#timings-tls-and-the-final-url).

It needs the account's name and password, or an OAuth token where the
server takes nothing else ([Gmail](#gmail)). The
[`smtp` type](SMTP.md) watches the sending side of the same server.

The type is opt-in: the default build and the published image leave it out
(see [Building with imap](#building-with-imap)).

## Building with imap

`OPT_IN_REQUEST_TYPES` lists, comma-separated, the opt-in types that a
build adds:

```sh
make build OPT_IN_REQUEST_TYPES=imap              # bin/prometheus-universal-exporter
docker build --build-arg OPT_IN_REQUEST_TYPES=imap -t exporter:imap .
go build -tags "$(sh tools/request-type-tags.sh '' '' imap)" .
```

The build tag is `request_type_imap`. A build without the type refuses a
configuration with an `imap` collector at startup, on a reload and with
`--dry-run`, and the error says how to build one that has it. The type uses
only the standard library and adds no dependency.

## A collector

```yaml
collectors:
  - name: mailbox
    request:
      type: imap
      username: support@example.com
      password_file: /etc/exporter/imap-password
      mailboxes: [INBOX, "Archive/*"]
      quota: true
    transform:
      type: jq
    metrics:
      - name: imap_mailbox_messages
        description: Messages in the mailbox
        items: .mailboxes[] | select(.ok)
        expression: .messages
        labels:
          - name: mailbox
            expression: .name
      - name: imap_mailbox_unseen
        description: Messages in the mailbox that are not read
        items: .mailboxes[] | select(.ok)
        expression: .unseen
        labels:
          - name: mailbox
            expression: .name
      - name: imap_quota_usage_bytes
        items: .quota[] | select(.resource == "STORAGE")
        expression: .usage_bytes
```

```text
/probe?collector=mailbox&target=imaps://mail.example.com
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `imap`. |
| `username`, `password_file` | — | The account the session logs in to. The file is read at each scrape. Left out, the session does not log in, and the document holds the greeting and the capabilities alone. |
| `auth` | `plain`, or `login` where the server offers no `AUTH=PLAIN` | The mechanism: `plain`, `login`, `cram-md5`, `xoauth2` or `oauthbearer`. |
| `xoauth2` | — | Where the access token of `xoauth2` and `oauthbearer` comes from, the block the [`smtp` type takes](SMTP.md#xoauth2); it implies `auth: xoauth2`, and takes the place of `password_file`. |
| `mailboxes` | `[INBOX]` | Up to 50 mailboxes, each by its name, such as `Archive/2026`, or by a pattern: `*` is any text and `%` any text within one level, so `*` is every mailbox of the account. A pattern is listed with `LIST`, and each mailbox of the list is asked about. May contain `{{param_name}}` placeholders. |
| `quota` | `false` | Also ask for the quota of the first mailbox, with `GETQUOTAROOT`, where the server has `QUOTA`. |
| `counts` | — | Up to 20 [counts of the messages that match a search](#counting-messages-by-a-search). |
| `allow_plaintext` | `false` | Log in over a connection that is not TLS, to a server that has none. The password is then sent as it is. |
| `tls` | — | How the server's certificate is verified, and a client certificate, as for [any type that speaks TLS](REQUESTS-PAGINATION.md#tls). |
| `max_response_bytes` | the collector's limit | The most the server's responses may be, together. |
| `allowed_targets`, `denied_targets` | — | The hosts the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets). |
| `retry` | — | A connection that could not be made, or that the server closed before it greeted, is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |

A probe takes `timeout` and `param_<name>` parameters, which fill the
placeholders of `mailboxes`, `counts` and the collector's
[label values](REQUESTS-PATH-PARAMETERS.md#in-label-values). A value written into a
mailbox's name may hold no control character, so a probe adds no command.
The decoder is `json`, whether `decoder.type` is left out or set to it. Any
other decoder, and a transform that does not read JSON (`regex`, `csv`,
`css`, `prometheus`), is refused when the configuration loads; use `jq`,
`yq` or `python`.

Without `auth`, the login is `AUTHENTICATE PLAIN` where the server offers it,
and `LOGIN` otherwise. A password or a token is never sent over a connection
that is not TLS: a server that offers no `STARTTLS` fails the scrape before
the login, unless `allow_plaintext` says that the server has none.

## The target

The target is `host`, `host:port`, `imap://host:port` or
`imaps://host:port`. The port is 143, and 993 for `imaps://`, whose session
is TLS from the first byte; on `imap://` TLS is begun with `STARTTLS` where
the server offers it. A path, a user or another scheme is refused with
`400` before anything is sent. Logs and labels show the target as
`imap://host:port` or `imaps://host:port`.

## The document

```json
{
  "greeting": "Gimap ready for requests",
  "tls": true,
  "starttls": false,
  "capabilities": ["IDLE", "IMAP4REV1", "QUOTA", "STATUS=SIZE"],
  "authenticated": true,
  "mailboxes": [
    {"name": "INBOX", "ok": true, "text": "Success", "messages": 12, "unseen": 3, "recent": 0,
     "uidnext": 44, "uidvalidity": 7, "size": 123456, "flags": []},
    {"name": "Archive/2026", "ok": true, "text": "Success", "messages": 840, "unseen": 0, "recent": 0,
     "uidnext": 841, "uidvalidity": 9, "size": null, "flags": ["\\HasNoChildren"]}
  ],
  "quota": [
    {"root": "", "resource": "STORAGE", "usage": 1024, "limit": 15728640,
     "usage_bytes": 1048576, "limit_bytes": 16106127360}
  ],
  "counts": [
    {"name": "waiting_a_day", "mailbox": "INBOX", "ok": true, "text": "SEARCH completed (Success)", "count": 3,
     "oldest_timestamp": null}
  ]
}
```

`capabilities` are those the server names after the login, in upper case.
A mailbox's counts are what `STATUS` answered; `size`, its bytes, is `null`
unless the server counts it (`STATUS=SIZE`). `flags` are those `LIST` gave
a mailbox found by a pattern. `uidnext` grows by one for each message that
arrives, so its increase is the mail received, whatever was deleted since.
A `STORAGE` quota is counted in units of 1024 bytes, which `usage_bytes`
and `limit_bytes` give in bytes.

A mailbox the server refuses `STATUS` for is an answer: it is in the
document with `ok` false, what the server said in `text` and its counts
`null`, and the scrape succeeds. A mailbox that cannot be selected, such as
Gmail's `[Gmail]`, is left out of a pattern's list. A name in another
alphabet is read and written as it is, `Entwürfe`, whatever the server's
encoding of it.

## Counting messages by a search

`counts` asks the server how many messages of a mailbox match a search,
which is what "is this inbox being answered" needs:

```yaml
request:
  type: imap
  username: support@example.com
  password_file: /etc/exporter/imap-password
  counts:
    - name: waiting_a_day
      search: UNANSWERED BEFORE {{date_imap:-1d}}
    - name: unanswered
      search: UNANSWERED
      oldest: true
    - name: flagged
      search: FLAGGED
    - name: from_billing
      mailbox: Archive/2026
      search: FROM "billing@example.com" SINCE {{date_imap:-7d}}
metrics:
  - name: imap_messages_matching
    items: .counts[] | select(.ok)
    expression: .count
    labels:
      - name: search
        expression: .name
  - name: imap_oldest_matching_age_seconds
    items: .counts[] | select(.oldest_timestamp != null)
    expression: $scrape_time - .oldest_timestamp
    labels:
      - name: search
        expression: .name
```

| Key | Default | Notes |
| --- | --- | --- |
| `name` | — | **Required.** What a rule reads the count by: letters, digits and underscores, each name once. |
| `mailbox` | `INBOX` | The mailbox searched, by its name; no pattern. May contain `{{param_name}}` placeholders. |
| `search` | — | **Required.** The criteria of an IMAP `SEARCH`, in printable ASCII; several must all match. |
| `oldest` | `false` | Also ask when the first of the matching messages arrived: `oldest_timestamp` in the document. |

Criteria most servers take: `ALL`, `UNSEEN`, `SEEN`, `UNANSWERED`,
`FLAGGED`, `DELETED`, `FROM "text"`, `TO "text"`, `SUBJECT "text"`,
`BEFORE date`, `SINCE date`, `LARGER bytes`, `SMALLER bytes`,
`KEYWORD flag`, and `NOT x` and `OR x y` of those. A date is written as
`9-Nov-2026`, which the [clock placeholder](REQUESTS-PATH-PARAMETERS.md#dates-and-times)
`{{date_imap}}` writes: `{{date_imap:-1d}}` is yesterday. `BEFORE` and
`SINCE` compare the day a message arrived, not its hour. Gmail also takes
`X-GM-RAW "older_than:2d is:unread"`, its own search box.

The mailbox is opened with `EXAMINE`, which is read-only: the server marks
nothing read and changes no flag, and the exporter fetches no message. A
`{{param_name}}` placeholder in a search must stand within double quotes, as
in `FROM "{{param_sender}}"`, and its value may hold no double quote or
backslash. A probe therefore changes the text searched for, never the
criteria.

With `oldest`, the count also says how long its oldest message has waited,
which is what an alert on an unanswered inbox needs. The first matching
message in the mailbox's own order (the order in which messages arrived in
it) is asked for its arrival date, `INTERNALDATE`, and nothing else.
`oldest_timestamp` is that date in seconds since the epoch, or `null` when
nothing matches. A message moved into the mailbox later than others arrived
keeps its place after them.

A mailbox that the server does not open, and a search that it refuses (as
it refuses criteria that it cannot read), are answers: the count is in the
document with `ok` false, what the server said in `text`, and `count`
`null`, and the scrape succeeds. A server without `ESEARCH` lists every
match for the exporter to count, which for a search matching very many
messages can reach `max_response_bytes`; narrow the search or raise the
limit.

## Gmail

`imap.gmail.com` takes an
[app password](https://support.google.com/accounts/answer/185833), which an
account with 2-Step Verification can make, on port 993:

```yaml
request:
  type: imap
  username: monitor@example.com
  password_file: /etc/exporter/gmail-app-password   # the 16 letters
  mailboxes: [INBOX, "[Gmail]/Spam"]
```

```text
/probe?collector=gmail&target=imaps://imap.gmail.com
```

Gmail's labels are its mailboxes, so `mailboxes: ["*"]` counts every label.

A Workspace account whose administrator allows OAuth alone has no app
password. It logs in with `XOAUTH2`, an access token the collector gets
with a refresh token:

```yaml
request:
  type: imap
  username: monitor@example.com
  xoauth2:
    token_url: https://oauth2.googleapis.com/token
    client_id: 1234567890-abc.apps.googleusercontent.com
    client_secret_file: /etc/exporter/gmail-client-secret
    refresh_token_file: /etc/exporter/gmail-refresh-token
    scopes: [https://mail.google.com/]
```

The block's keys, how long a token is kept and how the refresh token is
made are those of the [`smtp` type's `xoauth2`](SMTP.md#xoauth2); one
refresh token with the scope `https://mail.google.com/` serves both.

## Static targets

A [static target](STATIC-TARGETS.md) of an `imap` collector is a mail
server, written as a probe's target is. Its `request` may set `timeout` and `retry`, and
`username`, `password_file` and `tls` for a server with an account or a
certificate authority of its own.

- A target that sets `username` logs in with its own `password_file`.
- A `tls` block replaces the collector's whole block.
- A target of a collector that logs in with a token sets no
  `password_file`. Its `username` alone names the mailbox that the
  collector's token logs in to, which is how one
  [application's token](SMTP.md#an-applications-own-token) watches many
  mailboxes.

## Limits

A scrape ends at its deadline, the probe's `timeout` or the scrape
timeout, and after 30 seconds when it has neither. One line of a response
may be 64 KiB, and the responses together `max_response_bytes`; more fails
the scrape as a limit exceeded. A scrape asks about at most 500 mailboxes
and 20 counts, each a command of its own. One connection is made for each scrape; none is
kept.

## Errors and self-metrics

The scrape fails, naming the server and its answer, when the greeting is not
`* OK`, `CAPABILITY`, `STARTTLS` or `LIST` is refused, TLS cannot be begun,
the certificate does not verify, or the login is refused:

```text
the server imap.example.com:993 refused AUTHENTICATE PLAIN for support@example.com with NO [AUTHENTICATIONFAILED] Invalid credentials (Failure)
```

That is the exporter's log. Whoever called `/probe` is answered `NO` and
`[withheld; in the exporter's log]` for the server's words, as for
[any failed probe](FAILURES.md#what-a-failed-probes-caller-is-told). A
password is in no error, log line or debug report. A
[debug probe](DEBUGGING.md#debug-probes) shows each command and its
answer, with `AUTHENTICATE PLAIN ***` and `LOGIN "name" ***` for the ones
that carry it, and a token is shown the same way.

With `web.self_metrics.groups.per_request`, a scrape is labelled with
`imap://host:port` and, as `http_method`, how far the session goes:
`CAPABILITY`, or `STATUS` with an account.

## Limitations

- No message is read: there is no metric of a message's subject or
  sender, only how many match a search and when the oldest of them
  arrived.
- A search is sent without a charset, so its text is ASCII.
- The login is `PLAIN`, `LOGIN`, `CRAM-MD5`, `XOAUTH2` or `OAUTHBEARER`.
  `NTLM`, `GSSAPI` and `SCRAM` are not spoken.
- `unseen` is what the server counts as not `\Seen`, for the whole mailbox;
  Gmail counts by message, not by conversation as its web page does.
- The quota is that of the first mailbox's root. Many servers have no
  `QUOTA`, and the list is then empty.

## Troubleshooting

- **`the account's password is not sent over a connection that is not
  TLS`**: the server offered no `STARTTLS`. Use `imaps://` on 993;
  `allow_plaintext` only for a server that has no TLS at all.
- **`NO [AUTHENTICATIONFAILED]` from Gmail**: the account's own password is
  not taken; use an app password, and check that IMAP is on for the account.
- **`takes no LOGIN (LOGINDISABLED) and offers no AUTH=PLAIN`**: the server
  wants another mechanism, often OAuth: set `xoauth2`.
- **A count with `ok` false and `Could not parse command`**: the server
  does not read the criteria. Dates are `9-Nov-2026`, text with a space is
  in double quotes, and `OR` takes exactly two criteria.
- **A mailbox with `ok` false and `[NONEXISTENT]`**: the name is not the
  server's. List them with `mailboxes: ["*"]` in a
  [debug run](DEBUGGING.md#debug-probes), and mind the hierarchy
  separator, `/` or `.`.
- **`x509: certificate signed by unknown authority`**: name the server's
  authority in `tls.ca_file`.

## Specification

This is the `imap` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `imap` collector holds an IMAP session (RFC 3501, RFC 9051) with the
probe's `target`, in which it opens a mailbox only to search it for
`counts`, read-only, and hands what the server said to the transforms as a JSON document. It MUST need nothing outside
Go's standard library, and MUST be opt-in: in no build that does not ask
for it with `request_type_imap`.

| Key | Default | Rule |
| --- | --- | --- |
| `mailboxes` | `[INBOX]`, with an account | At most 50, none empty or with a control character; each MAY hold placeholders. One with `*` or `%` is a pattern. It MUST need `username`. |
| `quota` | `false` | It MUST need `username`. |
| `counts` | — | At most 20, each a `name` of letters, digits and underscores that no other has, a `mailbox`, `INBOX` when left out, that is no pattern, and a `search` of printable ASCII, not empty and not ending in a literal's `{n}`; `mailbox` and `search` MAY hold placeholders; optionally `oldest`. It MUST need `username`. |

Of the common part it takes `username`, `password_file`, `auth`, `xoauth2`,
`allow_plaintext`, `tls`, `retry`, `max_response_bytes`, `allowed_targets` and `denied_targets`; `auth`
and `xoauth2` MUST be held to the rules of the
[`smtp` type's](SMTP.md#specification), and a token got and kept as there;
`username` MUST hold no placeholder. A static
target's request block takes `timeout`, `retry`, `username`,
`password_file` and `tls`.

- A target MUST be `host`, `host:port`, `imap://host:port` or
  `imaps://host:port`, port 143, and 993 for `imaps://`; anything else, a
  path and a user MUST be refused, a probe's with `400` before anything is
  sent. `imaps://` MUST be TLS from the first byte.
- The session MUST be: the greeting, which MUST be `* OK`; `CAPABILITY`;
  on `imap://`, where the server names `STARTTLS`, `STARTTLS`, the
  handshake with the `tls` block's settings, and `CAPABILITY` again; with a
  `username`, the login, `CAPABILITY` again, a `STATUS` for each mailbox,
  with `quota` where the server names `QUOTA`, `GETQUOTAROOT` of the
  first mailbox, and for `counts` `EXAMINE`, `SEARCH` and, for a count
  with `oldest`, `FETCH` of a message's `INTERNALDATE`; `LOGOUT`, whose
  answer MUST NOT be waited for longer than a second. `SELECT`
  and every command that fetches anything else of a message, or changes
  one, MUST never be sent.
- Bytes the server sent after its answer to `STARTTLS` and before the
  handshake MUST fail the scrape, and MUST NOT be read as the server's.
- A password and a token MUST NOT be sent over a connection that is not TLS unless
  `allow_plaintext` is set: the scrape MUST fail before the login.
- Without `auth`, the login MUST be `AUTHENTICATE PLAIN` where the server names
  `AUTH=PLAIN`, as RFC 4616 has it with an empty authorization identity, in
  the command where the server names `SASL-IR` and in answer to its
  continuation request otherwise; else `LOGIN` with the name and the
  password as quoted strings, which MUST be refused, before anything of
  them is sent, where the server names `LOGINDISABLED` or either holds a
  character outside printable ASCII. Any answer but `OK` MUST fail the
  scrape, naming the command, the account and the server's answer.
- A mechanism `auth` names MUST be the one used, and MUST fail the scrape
  where the server does not name it, `LOGIN` excepted. `xoauth2` MUST be
  `AUTHENTICATE XOAUTH2` with `user=<username>^Aauth=Bearer <token>^A^A`,
  sent as `PLAIN`'s credential is; a continuation request in answer to it
  MUST be answered with an empty line, and the refusal that follows MUST
  fail the scrape. `oauthbearer` MUST be `AUTHENTICATE OAUTHBEARER` with
  the message of RFC 7628, as `smtp` writes it, a continuation request in
  answer to it answered with the one byte `^A`; and `cram-md5`
  `AUTHENTICATE CRAM-MD5` with nothing in the command, the server's
  challenge answered as `smtp` answers it. `auth` MUST be one of these
  five, which the schema MUST hold it to for the type.
- Each of `counts` MUST be answered in its order: its mailbox opened with
  `EXAMINE`, unless the count before it asked for the same, then `SEARCH
  RETURN (COUNT)` with its criteria where the server names `ESEARCH` or
  `IMAP4rev2`, whose `COUNT` is the count, and `SEARCH` otherwise, whose
  listed messages MUST be counted, a line of that answer bounded by the
  response limit alone. An `EXAMINE` or a `SEARCH` answered `NO` or `BAD`
  MUST be a count of the document with `ok` false, the answer's text and a
  null `count`, and MUST NOT fail the scrape; one answered with a
  continuation request MUST fail it, nothing more sent.
- A count with `oldest` MUST also be given `oldest_timestamp`: the lowest
  of the messages the search matched, by `MIN` of `SEARCH RETURN (COUNT
  MIN)` where the server counts and the least of the listed numbers
  otherwise, asked `FETCH <n> (INTERNALDATE)`, and that date in seconds
  since the epoch. It MUST be null, and nothing fetched, where nothing
  matched; null where the `FETCH` is refused or gives no date that is
  one, which MUST NOT fail the scrape. No other item of a message MUST
  ever be fetched.
- A placeholder of a `search` that is not a clock's MUST stand within
  double quotes, refused at load otherwise, and its value MUST hold no
  double quote, backslash or character outside printable ASCII, one that
  does failing the scrape before anything is sent.
- A mailbox named without `*` and `%` MUST be asked about by its name. One
  named by a pattern MUST be listed with `LIST "" <pattern>`, and each
  mailbox of the list without `\Noselect` and `\NonExistent` asked about,
  with the flags the list gave it. A mailbox MUST be asked about once. A
  scrape that would ask about more than 500 MUST fail.
- `STATUS` MUST ask for `MESSAGES`, `UNSEEN`, `UIDNEXT` and `UIDVALIDITY`,
  for `RECENT` where the server names `IMAP4rev1`, and for `SIZE` where it
  names `STATUS=SIZE` or `IMAP4rev2`. A `STATUS` answered `NO` or `BAD` MUST
  be a mailbox of the document with `ok` false, the answer's text and null
  counts, and MUST NOT fail the scrape; `CAPABILITY`, `STARTTLS` and `LIST`
  answered so MUST fail it.
- A mailbox's name MUST be written in a command in modified UTF-7
  (RFC 3501 § 5.1.3), as a quoted string with `\` and `"` escaped, and MUST
  be read from a response as an atom, a quoted string or a literal, decoded
  from modified UTF-7 where it is that and kept as it came where it is not.
  A placeholder's value written into a name MUST hold no control character,
  and one that does MUST be refused before anything is sent.
- The document MUST hold `greeting`, the greeting's text; `tls` and
  `starttls`; `capabilities`, those of the last `CAPABILITY`, in upper
  case, sorted, each once and as the server wrote it, at most 200 of at
  most 100 bytes each; `authenticated`; `mailboxes`, each with `name`,
  `ok`, `text`, `messages`, `unseen`, `recent`, `uidnext`, `uidvalidity`
  and `size`, null where the server gave none, and `flags`; and `quota`,
  each resource of each root with `root`, `resource`, `usage` and `limit`,
  and for `STORAGE` `usage_bytes` and `limit_bytes`, 1024 times those; and
  `counts`, each with `name`, `mailbox`, `ok`, `text`, `count` and
  `oldest_timestamp`.
- One line of a response, its literals counted, MUST be at most 64 KiB, and
  the responses together the response limit (§ 20); more MUST fail the
  scrape, the latter as a limit exceeded. A response that is no IMAP MUST
  fail the scrape saying so.
- A scrape MUST end at its deadline, and after 30 seconds without one. One
  connection MUST be made for a scrape, through the target policy
  (§ 42.14), and none kept.
- What the server said MUST NOT reach a failed probe's caller (§ 19.4), and
  a password and a token MUST be in no error, log line or debug report: a traced
  command that carries one MUST show `***` in its place.
- The per-request self-metrics MUST label a scrape `imap://host:port` or
  `imaps://host:port`, and its `http_method` `STATUS` with an account and
  `CAPABILITY` without.
