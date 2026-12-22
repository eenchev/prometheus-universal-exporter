# LDAP directories

The `ldap` request type searches an LDAP directory (OpenLDAP, Active
Directory, 389 Directory Server or any other LDAPv3 server). It hands what
its searches find to `jq`, `yq` or `python` as one JSON document: the
entries of each search, with the attributes asked for, or only how many
there are. Use it where a directory's own numbers, or the size of what it
holds, are what you want as metrics, and a dedicated exporter would be one
more thing to run:

- an OpenLDAP server's connections, operations and bytes sent, from the
  counters of its `cn=Monitor` backend;
- the accounts of Active Directory that are disabled, locked or about to
  expire, counted with a filter;
- the members of a group, such as the administrators, so that one more is
  seen.

It needs nothing outside Go's standard library.

## A collector

An OpenLDAP server's [`cn=Monitor`](https://www.openldap.org/doc/admin26/monitoringslapd.html)
backend, its counters and its operations, read by an account the backend's
access rules let read it:

```yaml
collectors:
  - name: openldap
    request:
      type: ldap
      bind_dn: cn=monitor,dc=example,dc=org
      password_file: /var/run/secrets/ldap/password
      searches:
        - name: counters
          base: cn=Monitor
          filter: (objectClass=monitorCounterObject)
          attributes: [monitorCounter]
        - name: operations
          base: cn=Operations,cn=Monitor
          scope: one
          filter: (objectClass=monitorOperation)
          attributes: [monitorOpInitiated, monitorOpCompleted]
    transform:
      type: jq
    metrics:
      - name: openldap_connections_current
        description: Connections open now
        expression: '.searches.counters.entries[] | select(.dn == "cn=Current,cn=Connections,cn=Monitor") | .attributes.monitorCounter[0] | tonumber'
      - name: openldap_connections_total
        type: counter
        description: Connections accepted since the server started
        expression: '.searches.counters.entries[] | select(.dn == "cn=Total,cn=Connections,cn=Monitor") | .attributes.monitorCounter[0] | tonumber'
      - name: openldap_statistics_total
        type: counter
        description: Bytes, PDUs, referrals and entries sent since the server started
        items: '.searches.counters.entries[] | select(.dn | endswith(",cn=Statistics,cn=Monitor"))'
        expression: '.attributes.monitorCounter[0] | tonumber'
        labels:
          - name: statistic
            expression: '.dn | capture("^cn=(?<name>[^,]+)").name | ascii_downcase'
      - name: openldap_operations_completed_total
        type: counter
        description: Operations completed since the server started, by kind
        items: .searches.operations.entries[]
        expression: '.attributes.monitorOpCompleted[0] | tonumber'
        labels:
          - name: operation
            expression: '.dn | capture("^cn=(?<name>[^,]+)").name | ascii_downcase'
```

```text
/probe?collector=openldap&target=ldap.example.org
```

`monitorCounter`, `monitorOpInitiated` and `monitorOpCompleted` are
operational attributes, which a server sends only when they are asked for
by name, or with `+`.

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `ldap`. |
| `bind_dn` | none: an anonymous bind | The DN of the account the scrape binds as with a simple bind, such as `cn=exporter,ou=services,dc=example,dc=org`. Only with `password_file`. See [Binding](#binding). |
| `password_file` | none | The file of the account's password, read at every scrape, its surrounding whitespace taken off. Only with `bind_dn`. |
| `start_tls` | `false` | Begin TLS with the StartTLS operation on a plaintext connection: see [TLS](#tls). |
| `sasl_external` | `false` | Bind as the TLS client certificate, with SASL `EXTERNAL`, in place of a simple bind: see [A client certificate](#a-client-certificate). |
| `searches` | — | **Required.** The searches whose results the document holds: see [Searches](#searches). |
| `tls` | none | Verify the server, and present a client certificate: see [TLS](#tls). |
| `max_response_bytes` | `10MiB` | The most bytes of the server's messages to one scrape, every page of every search together: see [Limits](#limits). |
| `keep_connection` | `false` | Keep the connection between scrapes: see [Kept connections](REQUESTS-CONNECTIONS.md#kept-connections). |
| `idle_timeout` | `5m` | With `keep_connection`, how long a connection no scrape used is kept; `0` keeps it as long as the collector is configured. |
| `connections.max_per_target` | `0` | With `keep_connection`, the most connections open to one target at once; a scrape beyond waits for one within its deadline. `0` is no limit. |
| `connections.max_idle_per_target` | `8` | With `keep_connection`, how many connections to one target stay open between scrapes. `0` keeps none. |
| `allowed_targets`, `denied_targets` | none | The servers the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on the connection. |

No other request key applies, and setting one is a startup error. No
password is written in the configuration: there is no `password` key. The
decoder is `json`, whether `decoder.type` is left out or set to it; any other
decoder, and a transform that does not read JSON, is refused when the
configuration loads. Use `jq`, `yq` or `python`.

## Binding

Each scrape binds before its searches, with a simple bind: as `bind_dn`
with the password of `password_file`, or anonymously without them, with an
empty DN and an empty password, which also tells a server that the client
speaks LDAPv3.

- `bind_dn` and `password_file` go together; each is refused without the
  other.
- A password file that is empty, or holds only blanks, fails the scrape
  before anything is sent. A simple bind with a DN and an empty password is
  an *unauthenticated* bind (RFC 4513 § 5.1.2), which many servers accept
  without checking anything and answer `success`. The searches after it
  would then run as nobody and find less than they should, with nothing to
  say why.
- A password that the server refuses fails the scrape with
  `invalidCredentials` and the server's words, never the password.

A client certificate in `tls` is presented in the TLS handshake, which a
server may require, but the bind is still the simple one unless
`sasl_external` asks for a bind with the certificate. Send a simple bind
over TLS ([TLS](#tls)), because otherwise its password is sent as it is.

### A client certificate

With `sasl_external: true`, the scrape binds with SASL `EXTERNAL` (RFC 4513
§ 5.2.3). The identity is the one that TLS established, from the client
certificate that `tls.cert_file` and `tls.key_file` present, so there is no
password file to keep, rotate or leak. The account is whatever the server
maps the certificate's subject to: OpenLDAP's `authz-regexp`, or the
certificate mapping of 389 Directory Server or Active Directory. Only the
mechanism's name is sent: no DN, no password, no authorization identity.

```yaml
request:
  type: ldap
  start_tls: true                 # or an ldaps:// target
  sasl_external: true
  tls:
    ca_file: /etc/exporter/ldap-ca.pem
    cert_file: /etc/exporter/ldap-client.pem
    key_file: /etc/exporter/ldap-client-key.pem
  searches:
    - name: people
      base: ou=people,dc=example,dc=org
```

`sasl_external` needs the client certificate.

- It is refused beside `bind_dn` or `password_file`, and so is a static
  target's own `bind_dn` or `password_file`. A static target's own `tls`
  block replaces the collector's whole block and names its own certificate.
- The certificate makes the connection TLS: an `ldaps://` target or
  `start_tls`, as for any `tls` block.
- A server that saw no certificate, or maps it to no account, answers the
  bind `inappropriateAuthentication` or `invalidCredentials`, which fails
  the scrape as `BIND SASL EXTERNAL: …`.

## The target

The probe's `target` is the server: `host`, `host:port`, `[v6]:port`, or an
`ldap://` or `ldaps://` URL of one, port 389, or 636 for TLS from the start,
when it names none. It is required. A user, a password, a DN or a query in
the target is refused with `400` — the base is each search's, the account
`bind_dn` — and so is any other scheme. `allowed_targets` and
`denied_targets` are matched against the host before the connection is
made and against the address it is made to, and the cloud metadata service
is refused without them, as for `http`.

## TLS

A scrape speaks TLS:

- from the start, with an `ldaps://` target, or with a bare `host:port` when
  the collector has a `tls` block;
- or by beginning TLS on a plaintext connection (port 389) with the
  StartTLS operation, when the collector sets `start_tls`. This happens
  before the bind, with or without `tls`.

Either way, the server's certificate is verified against the system's roots
and `tls.ca_file`, for the name `tls.server_name` or else the target's host.
The block is [the one that `http` takes](REQUESTS-PAGINATION.md#tls): `cert_file` and
`key_file` present a client certificate, and `insecure_skip_verify` skips
the verification.

A `tls` block counts even when empty. `tls: {}` on a bare `host:port` speaks
TLS from the start, on port 636 when the target names none, verified against
the system's roots, and the label is `ldaps://`. The bind's password
therefore never goes out in plaintext on 389 just because the block holds
no keys.

```yaml
request:
  type: ldap
  start_tls: true
  tls:
    ca_file: /etc/exporter/ldap-ca.pem
  bind_dn: cn=exporter,ou=services,dc=example,dc=org
  password_file: /var/run/secrets/ldap/password
  searches:
    - name: people
      base: ou=people,dc=example,dc=org
      count_only: true
```

`ldap://` with a `tls` block, empty or not, and no `start_tls` is refused, the two saying
opposite things, and so is `ldaps://` with `start_tls`, TLS being begun
twice. A server that refuses StartTLS fails the scrape, with the server's
words, before the password is sent.

`starttls`, the key in which [`tcp`](TCP.md#starttls) and
[`tlscert`](TLSCERT.md) name a protocol's STARTTLS, is not an `ldap` key.
Written in an `ldap` collector, as `starttls: true` or as `starttls: smtp`,
it is refused, and the error names the key to write instead: `sets
request.starttls, which does not apply to request.type "ldap"; an ldap
collector asks for StartTLS on its plaintext connection with its own key,
start_tls: true, the handshake taking the tls block's settings`.

## Searches

`searches` lists the searches a scrape makes, in order, each answered
before the next is sent:

| Key | Default | Notes |
| --- | --- | --- |
| `name` | — | **Required.** The name the result is put under in the document, letters, digits and `_`, not starting with a digit, unique among the collector's searches. |
| `base` | `""`, the root DSE | The DN the search starts at, such as `ou=people,dc=example,dc=org`; `""` with `scope: base` reads the root DSE, the server's `namingContexts` and `supportedControl` among its attributes. |
| `scope` | `sub` | `base`, the base entry alone; `one`, the entries right under it; `sub`, the base and everything under it. |
| `filter` | `(objectClass=*)` | The filter the entries are matched with, as [RFC 4515](https://www.rfc-editor.org/rfc/rfc4515) writes one, in parentheses: `&`, `\|`, `!`, `=`, `=*`, substrings with `*`, `>=`, `<=`, `~=` and extensible match, such as `(userAccountControl:1.2.840.113556.1.4.803:=2)`; a `(`, `)`, `*` or `\` in a value is written `\28`, `\29`, `\2a` or `\5c`. A substring match with nothing between its wildcards, `(cn=**)`, is refused when the configuration loads: RFC 4511 does not allow one, and every scrape would fail on it; `(cn=*)` is the presence filter. |
| `attributes` | none: the DNs alone | The attributes each entry is read with, such as `[cn, mail]`, by name or OID, `*` for every user attribute and `+` for every operational one. Left out, the search asks for `1.1`, no attribute at all. |
| `count_only` | `false` | Count the entries, holding none of them: the result has no `entries`. Not with `attributes` or `max_entries`. |
| `max_entries` | `1000` | The most entries a search that is not `count_only` may match; one more fails the scrape, asking for a narrower filter or `count_only`. |

A search is read 500 entries at a time with the Simple Paged Results control
([RFC 2696](https://www.rfc-editor.org/rfc/rfc2696)), sent as not critical.
A server that has the control, as OpenLDAP, Active Directory and 389
Directory Server do, answers page after page, so a search finds more than
the server's size limit for one answer (Active Directory's 1000, for
example). A server without it answers every entry at once. Continuation
references that a search answers are counted, never followed.

The answer is a JSON document:

```json
{
  "searches": {
    "admins": {
      "count": 1,
      "references": 0,
      "entries": [
        {"dn": "cn=admins,ou=groups,dc=example,dc=org", "attributes": {"member": ["uid=ada,ou=people,dc=example,dc=org", "uid=alan,ou=people,dc=example,dc=org"]}}
      ]
    },
    "disabled": {"count": 12, "references": 0}
  }
}
```

- `count` is the number of entries the search matched, across every page.
- `references` is the number of continuation references it answered.
- `entries`, unless the search is `count_only`, holds each entry in the
  order that the server sent them: its `dn`, and its `attributes`, each a
  list of its values as text (an attribute with one value is a list of one).
  - Attributes are named as the server writes them, which need not be how
    `attributes` asks for them: most servers write the schema's name, such
    as `objectClass` for `objectclass`. A `jq` path is case-sensitive, so
    read the name that a [debug probe](DEBUGGING.md#debug-probes) shows
    in the document.
  - An attribute that an entry does not have is not in its `attributes`.
    `{}` is an entry with none of the attributes asked for, or a search that
    asks for none.

A value that is not UTF-8 text fails the scrape, naming the attribute and
the entry. The document is JSON, whose strings are text, and a value put in
it would have each such byte replaced with U+FFFD. Leave binary attributes,
such as Active Directory's `objectGUID` and `objectSid` or a person's
`jpegPhoto`, out of `attributes`, and out of what `*` asks for, by naming
the attributes instead.

### Placeholders

A search's `base` and `filter` may hold `{{param_name}}` placeholders,
filled from the probe's `param_<name>` parameters, as a path's are
([Path parameters](REQUESTS-PATH-PARAMETERS.md#path-parameters)). A placeholder may stand
only for a value:

- In the filter, it stands for an assertion's value and is escaped as RFC
  4515 escapes one. A probe's `*)(uid=*` is therefore matched as those eight
  characters, `\2a\29\28uid=\2a`, and widens nothing.
- In the base, it stands for an attribute's value and is escaped as RFC 4514
  escapes one. A probe's `people,dc=other` stays one RDN's value,
  `people\,dc\=other`.

A placeholder in an attribute's name, in the filter's structure, as a whole
DN, or in any other key (`name`, `scope`, `attributes`, `bind_dn`) is
refused when the configuration loads.

A probe's empty value counts as no value, and the placeholder's default
stands in for it. Only an empty default, `{{param_x:}}`, fills a placeholder
with nothing. A substring match left with no substring by that, such as
`(cn=*{{param_x:}}*)` filled as `(cn=**)`, asks for a value holding the
empty string, which every value does. It is therefore sent as the presence
filter `(cn=*)`, the same filter that `(cn={{param_x:}}*)` fills in to. A
substring match of no substring is never sent as one: RFC 4511 does not
allow it, and a server refuses it.

```yaml
searches:
  - name: user
    base: ou={{param_unit:people}},dc=example,dc=org
    filter: (&(objectClass=person)(uid={{param_user}}))
    count_only: true
```

## Examples

Counting Active Directory's disabled accounts (those whose
`userAccountControl` has the `ACCOUNTDISABLE` bit, 2) and locked-out
accounts, with Active Directory's bitwise AND matching rule, by an account
that may read the users:

```yaml
  - name: ad_accounts
    request:
      type: ldap
      bind_dn: CN=prometheus,OU=Service Accounts,DC=corp,DC=example,DC=com
      password_file: /var/run/secrets/ldap/password
      searches:
        - name: disabled
          base: DC=corp,DC=example,DC=com
          filter: (&(objectCategory=person)(objectClass=user)(userAccountControl:1.2.840.113556.1.4.803:=2))
          count_only: true
        - name: locked
          base: DC=corp,DC=example,DC=com
          filter: (&(objectCategory=person)(objectClass=user)(lockoutTime>=1))
          count_only: true
    transform:
      type: jq
    metrics:
      - name: ad_accounts_disabled
        description: User accounts that are disabled
        expression: .searches.disabled.count
      - name: ad_accounts_locked
        description: User accounts locked out by failed logins
        expression: .searches.locked.count
```

```text
/probe?collector=ad_accounts&target=ldaps://dc1.corp.example.com
```

The members of a group, read from its `member` attribute, the group named by
the probe:

```yaml
  - name: group_members
    request:
      type: ldap
      bind_dn: cn=exporter,ou=services,dc=example,dc=org
      password_file: /var/run/secrets/ldap/password
      searches:
        - name: group
          base: cn={{param_group}},ou=groups,dc=example,dc=org
          scope: base
          attributes: [member]
    transform:
      type: jq
    metrics:
      - name: ldap_group_members
        description: Members of the group
        expression: '[.searches.group.entries[].attributes.member // [] | length] | add // 0'
        labels:
          - name: group
            value: "{{param_group}}"
```

```text
/probe?collector=group_members&target=ldap.example.org&param_group=admins
```

Active Directory answers a `member` of more than 1500 values in ranges, such
as `member;range=0-1499`. The exporter asks for the rest, a range at a time,
with a search of the group alone for `member;range=1500-*` and so on until
the last, and the document holds every value under `member`, in order. Each
search of a range is a request in a debug probe's report.

A group's members can also be counted with a `count_only` search of the
users whose `memberOf` is the group,
`(memberOf=CN=Admins,OU=Groups,DC=corp,DC=example,DC=com)`, which asks for
no value at all.

## Static targets

A [static target](STATIC-TARGETS.md) of an `ldap` collector names the server
as its `target`, which it requires, and may set under its `request`
`timeout`, `retry`, `connections` and its own account and TLS settings: `bind_dn` and
`password_file`, and `tls`. `start_tls` and the searches are the
collector's, and `params` fills its placeholders:

```yaml
interval: 60s
targets:
  - name: openldap_primary
    collector: openldap
    target: ldap.example.org
  - name: admins
    collector: group_members
    target: ldaps://ldap.example.org
    params:
      param_group: admins
  - name: partner_directory
    collector: openldap
    target: ldaps://ldap.partner.example
    request:
      bind_dn: cn=monitoring,ou=services,dc=partner,dc=example
      password_file: /etc/exporter/ldap/partner-password
      tls:
        ca_file: /etc/exporter/ldap/partner-ca.pem
```

One collector therefore serves directories that each take an account of
their own.

- **Account.** A target's `password_file` replaces the collector's. It is
  the password of the collector's `bind_dn`, or of the target's own
  `bind_dn`, which replaces the collector's and needs the target's own
  `password_file`. A `bind_dn` without it, a `bind_dn` that is not a DN, and
  a `password_file` alone for a collector that binds anonymously are refused
  when the file loads. A target that names neither binds with the
  collector's account.
- **TLS.** A target's `tls` replaces the collector's whole block: a key that
  it leaves out is not taken from the collector's. Written, even as
  `tls: {}`, it asks for TLS, from the start or by StartTLS when the
  collector sets `start_tls`. An `ldap://` target with it and no
  `start_tls` is refused when the file loads. A target cannot turn off the
  TLS that its collector asks for.
- **Files.** Its password and TLS files are read at each scrape, as the
  collector's are, and by [`--dry-run`](DEBUGGING.md#dry-run), which
  warns about them under the target's name. The debug report shows its
  `BIND dn ***`.
- None of these keys holds a placeholder, and no probe parameter sets them:
  a probe always binds as the collector does.
- A target's account and block are part of its
  [cache key](RUNNING.md#response-caching), so targets that bind
  differently never share an answer or a trip to the server.

## Limits

Everything that the server answers a scrape is read against
`max_response_bytes`, or `limits.max_response_bytes`, 10 MiB when neither is
set. It is counted in the bytes of the messages as they come off the
connection: the answers to the bind and StartTLS, and every page of every
search, including a `count_only` search's.

- A message whose declared length is past what is left fails the scrape
  before a byte of it is read. No more is held for a message than the server
  has sent of it, so a broken or hostile server that declares a length of a
  gigabyte costs the bytes that came, never a gigabyte.
- Either case counts in `http_exporter_series_limit_exceeded_total` as an
  exceeded limit.
- A `count_only` search asks for no attribute, so each of its entries costs
  its DN's length and some 15 bytes more. Counting a million entries with
  50-byte DNs therefore reads some 65 MiB: raise `max_response_bytes` for
  such a count, or count fewer, in a narrower base.

A `count_only` search holds no entry, so `max_entries` does not apply to it.
A search that holds its entries may match at most `max_entries` of them,
1000 by default. It fails the scrape at the next one, before the rest are
read, asking for a narrower base or filter, a larger `max_entries`, or
`count_only`.

A message is decoded no deeper than the protocol's own structures go, each
element's length is checked against what encloses it, and LDAP's encoding
is enforced. A length of more than four bytes, an indefinite length, a tag
of more than one byte, and a value that is not a primitive string are
refused, and so is a message that is not the answer that the scrape is
waiting for. Any of them fails the scrape, saying that it is not an LDAP
message. A filter nests `&`, `|` and `!` at most 32 deep.

The document that the entries make is held to the same limit. JSON writes a
control character as six bytes (`\u0001`) and a quote or a backslash as
two, so messages within the limit can make a document past it. That also
fails the scrape as an exceeded limit, saying how large the document was.

The connection, the TLS handshake and every operation end at the probe's
deadline: its `timeout`, or the scrape's, 30 seconds without one. Each
search tells the server the seconds left, as its time limit. A server that
stops answering fails the scrape at the deadline, with the deadline's error
and the operation that the scrape was waiting on.

## Errors and self-metrics

A failed scrape is reported in the `ldap` stage and follows
`error_handling.on_fetch_error`, naming the operation and what went wrong.
An operation the server answers with a result other than `success` fails the
scrape with the result's name and number and the server's diagnostic
message:

```text
BIND cn=exporter,dc=example,dc=org ***: the server answered invalidCredentials (49): 80090308: LdapErr: DSID-0C09044E, comment: AcceptSecurityContext error, data 52e, v4563
SEARCH people base="ou=people,dc=example,dc=org" scope=sub filter=(objectClass=person) attributes=1.1: the server answered noSuchObject (32)
```

The bind's DN is the operator's account: a probe's caller is answered the
failed bind as `BIND [withheld; in the exporter's log] ***: the server
answered invalidCredentials (49): ...`, and the log and a debug probe's
report name it. See
[What a failed probe's caller is told](FAILURES.md#what-a-failed-probes-caller-is-told).

A server the target lists refuse counts in
`http_exporter_targets_refused_total`, answered `403`. Transforms see no
status (`$status` is `null`, Python's `response.status_code` `None`) and the
header `Content-Type: application/json`.

A [debug probe](DEBUGGING.md#debug-probes) shows each operation in its
request section (`STARTTLS`; `BIND` with its DN and its password as `***`,
or `BIND anonymous`; and each page of each `SEARCH` with its base, scope,
filter and attributes, with a placeholder's value escaped in it) and how
each ended:

```text
Requests
  1. STARTTLS ldap://ldap.example.org:389 -> success, TLS 1.3 in 4ms
     Ldap-Operation: STARTTLS
  2. BIND ldap://ldap.example.org:389 -> success in 1ms
     Ldap-Operation: BIND cn=exporter,ou=services,dc=example,dc=org ***
  3. SEARCH ldap://ldap.example.org:389 (page 1) -> success, 500 entries, more to come in 12ms
     Ldap-Operation: SEARCH people base="ou=people,dc=example,dc=org" scope=sub filter=(objectClass=person) attributes=1.1
  4. SEARCH ldap://ldap.example.org:389 (page 2) -> success, 212 entries in 6ms
     Ldap-Operation: SEARCH people base="ou=people,dc=example,dc=org" scope=sub filter=(objectClass=person) attributes=1.1
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a scrape is labelled `url="ldap://host:port"`, `ldaps://` for TLS from the
start, and `http_method="SEARCH"`.

## Limitations

- **Simple bind, or SASL EXTERNAL alone.** No other SASL mechanism: no
  Kerberos (GSSAPI), no NTLM, no DIGEST-MD5.
- **No referrals followed.** A search whose base another server holds, which
  the server answers with `referral`, fails the scrape; continuation
  references are counted, not followed. Make the target the server that
  holds the base, or for Active Directory a global catalog, port 3268.
- **Text values only.** A value that is not UTF-8 fails the scrape: leave
  binary attributes out of `attributes`.

## Troubleshooting

| The scrape says | Do |
| --- | --- |
| `BIND ... ***: the server answered invalidCredentials (49): ...` | The password, or the DN: Active Directory's `data 52e` says the password is wrong, `data 533` that the account is disabled. |
| `SEARCH ...: the server answered insufficientAccessRights (50): ...` | The account may not search there: Active Directory refuses an anonymous search; set `bind_dn`. |
| `SEARCH ...: the server answered noSuchObject (32)` | The base is not an entry of the server's: check it, and that the server holds it. |
| `... referral (10); the exporter follows no referral` | Make the target the server that holds the base. |
| `... sizeLimitExceeded (4); the server's own size limit ...` | The server limits what the account may read even page by page, as OpenLDAP's `sizelimit size.pr` does: narrow the filter, or raise the limit. |
| `... matches more than its max_entries, 1000; ...` | Narrow the base or filter, raise `max_entries`, or set `count_only`. |
| `... the attribute objectGUID of ... holds bytes that are not UTF-8 text ...` | Leave the binary attribute out of `attributes`. |
| `... the server's messages are larger than the response limit ...` | Raise `max_response_bytes`, ask for fewer attributes, or narrow the searches. |
| `STARTTLS: the server answered protocolError (2): ...` | The server has no TLS on that port: use `ldaps://`, or configure TLS on the server. |
| `TLS handshake with ...: ... certificate signed by unknown authority` | Name the server's CA in `tls.ca_file`. |
| `... a message begins with 0x48, which no LDAP message does; is the target an LDAP server?` | The target is not an LDAP server: the port, or `ldaps://` for a server that speaks TLS from the start. |

## Specification

This is the `ldap` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

An `ldap` collector searches an LDAP directory, any server of LDAPv3, and
hands the transforms what its searches find as one JSON document. Its keys:

| Key | Default | Rule |
| --- | --- | --- |
| `bind_dn` | none | The DN of a simple bind. A DN as RFC 4514 writes one, not blanks alone, no placeholder; only with `password_file`. Without it the bind is anonymous. |
| `password_file` | none | The file of the bind's password. Not blanks alone; only with `bind_dn`. |
| `sasl_external` | `false` | A SASL `EXTERNAL` bind in place of the simple one: only with `tls.cert_file` and `key_file`, and MUST be refused beside `bind_dn` or `password_file`; a static target of such a collector MUST be refused its own `bind_dn` or `password_file`, and a `tls` block of its own without `cert_file`. |
| `start_tls` | `false` | Begin TLS with the StartTLS extended operation on a plaintext connection. |
| `searches` | — | Required, one or more: entries of `name`, `base`, `scope`, `filter`, `attributes`, `count_only` and `max_entries`. |
| `tls` | none | As `http`'s. |
| `max_response_bytes`, `allowed_targets`, `denied_targets` | as `http` | |
| `keep_connection`, `idle_timeout` | `false`, `5m` | Keep the connection between scrapes (SPECIFICATION-EXPORTER.md § 3.2b); `idle_timeout` MUST be refused without `keep_connection`, and when negative. |
| `connections.max_per_target`, `connections.max_idle_per_target` | `0`, `8` | The bounds of the connections kept (SPECIFICATION-EXPORTER.md § 3.2b); MUST be refused without `keep_connection`, and when negative, as MUST the other keys of `connections`, which are `sql`'s. |

- The client MUST speak LDAPv3 in BER as RFC 4511 restricts it and MUST
  link no LDAP client library.
- `password_file` MUST be read at every scrape, not at load, its
  surrounding whitespace taken off; a file that is missing, unreadable or
  empty MUST fail the scrape naming the key and the file, never its
  content, before anything is sent, since a simple bind with a DN and an
  empty password is an unauthenticated bind. `--dry-run` MUST read it, and
  the `tls` block's files when the block is set, and list what a scrape
  would fail on as warnings of the `config` check.
- A search's `name` MUST be letters, digits and `_`, not starting with a
  digit, and unique among the collector's searches; its `base` a DN, `""`
  the root DSE; its `scope` `base`, `one` or `sub`, `sub` when left out; its
  `filter` an RFC 4515 filter in parentheses — and, or, not, equality,
  substrings, `>=`, `<=`, presence, approximate and extensible match —
  `(objectClass=*)` when left out, nesting `&`, `|` and `!` at most 32
  deep, and a substring match with no substring between its wildcards,
  `(cn=**)`, which RFC 4511 does not allow, MUST be refused, saying to
  write `(cn=*)` for presence; each of its `attributes` an attribute's name
  or OID with options, `*` or `+`, each named once in any case. `count_only` MUST NOT go with
  `attributes` or `max_entries`, and `max_entries` MUST NOT be negative,
  `0` being the default of 1000. Each MUST be refused at load otherwise.
- A placeholder MAY stand in a search's `base` and `filter` alone, and
  there only in a value: an attribute's value of the base, filled escaped
  as RFC 4514 escapes one, and an assertion's value of the filter, filled
  escaped as RFC 4515 escapes one, so no probe's value can change the
  base's RDNs or the filter's structure; a placeholder in a DN's attribute
  type, a filter's attribute or structure, or any other key MUST be refused
  at load. A substring match that placeholders filled with empty values
  leave with no substring, `(cn=*{{param_x:}}*)`, MUST be sent as the
  presence filter `(cn=*)`, as `(cn={{param_x:}}*)` fills in to, and never
  as a SubstringFilter of no substring.
- A scrape MUST make one connection, begin TLS on it when `start_tls` is
  set, send a simple bind, as `bind_dn` or anonymous, or with
  `sasl_external` a bind of SASL credentials of the mechanism `EXTERNAL`
  alone, no DN, password or authorization identity, shown as `BIND SASL
  EXTERNAL`, and then each search
  in order, each answered before the next is sent, and end with an unbind,
  or with `keep_connection` leave the connection bound for the next scrape,
  which MUST only search on it, and unbind when it is closed.
  A search MUST ask for its `attributes`, or for `1.1` when it has none, and
  MUST carry the Simple Paged Results control (RFC 2696), not critical,
  asking for pages of 500 entries and sending each page after the first
  the cookie the last one ended with, until a page ends with none or with
  no such control; it MUST send no size limit and, as its time limit, the
  seconds left until the scrape's deadline. A continuation reference MUST
  be counted and MUST NOT be followed. An operation answered with a result
  other than `success` MUST fail the scrape with the operation, the
  result's name and number and the server's diagnostic message, the bind's
  password written `***`; a probe's caller MUST be answered a failed bind
  with its DN withheld (`BIND [withheld; in the exporter's log] ***`), the
  DN being the operator's account, and an anonymous bind as `BIND
  anonymous`; a notice of disconnection MUST fail it with the server's
  reason.
- The answer MUST be a JSON document of `searches`, an object of each
  search's result under its name: `count`, the entries it matched across
  every page, `references`, the continuation references it answered, and,
  unless it is `count_only`, `entries`, a list of each entry's `dn` and
  `attributes`, an object of each attribute as the server named it, each a
  list of its values as text. A `count_only` search MUST hold none of its
  entries. A search that is not `count_only` matching more entries than its
  `max_entries` MUST fail the scrape at the next one. A DN, an attribute's
  name or a value that is not UTF-8 MUST fail the scrape naming the
  attribute and the entry, and MUST NOT be put in the document with U+FFFD
  in place of its bytes.
- An attribute an entry holds with a range option, `member;range=0-1499`
  as Active Directory answers one of more values than it sends at once,
  the option among the name's in any case, MUST be followed, after the
  search's pages, with a search of the entry alone, scope base, filter
  `(objectClass=*)`, of the next range, `member;range=1500-*`, until a
  range whose end is `*` or an answer with none, at most 1000 searches of
  an attribute; a range whose start is not the one asked for MUST fail the
  scrape. Every value MUST be under the attribute's name without the range
  option, `member`, in the order answered. Each such search MUST be a
  request of a debug report and an exported trace, `SEARCH` with its base
  and the range asked for, its outcome the values it answered.
- The messages of a scrape MUST be read against the response limit
  together, counted in their bytes as they come off the connection, a
  `count_only` search's among them. A message's declared length past what
  the limit has left MUST fail the scrape before a byte of its content is
  read, and no more MUST be held for one than the server has sent of it;
  each failure past the limit MUST be a limit exceeded. A length of more
  than four bytes, an indefinite length, an element longer than what
  encloses it, a tag of more than one byte, a constructed string, and a
  message of an ID the scrape is not waiting for MUST fail the scrape
  saying it is no LDAP message. The document MUST be held to the response
  limit as the messages are, one whose JSON is larger failing the scrape as
  a limit exceeded, saying the document's size.
- The target MUST be `host`, `host:port`, `[v6]:port`, or an `ldap://` or
  `ldaps://` URL of one, port 389, or 636 for TLS from the start, when it
  names none, with no user, path, query or other scheme, which MUST be
  answered `400` before anything is sent, as a static target's is refused
  at load. It is required. `ldaps://`, or a written `tls` block without
  `start_tls`, an empty one (`tls: {}`) as much as one with keys, MUST
  make the scrape speak TLS from the start, port 636 for a bare host, so
  that the bind's password never goes out in plaintext, and
  `start_tls` MUST make it send StartTLS before the bind, either verifying
  the certificate against `tls.server_name` or the target's host; a
  refused StartTLS MUST fail the scrape. `ldap://` with a written `tls`
  block and no `start_tls`, and `ldaps://` with `start_tls`, MUST be refused.
  `starttls`, the protocol `tcp` and `tlscert` begin TLS in, MUST be refused
  in an `ldap` collector, however it is written, as a key the type does not
  take with the type's own key named after it: `an ldap collector asks for
  StartTLS on its plaintext connection with its own key, start_tls: true`;
  and `start_tls` in a `tcp` or a `tlscert` collector MUST be refused naming
  `starttls` and its four protocols. The
  target lists MUST be applied to the host before the connection and to the
  address connected to, as `http`'s are, a refused one answered `403`,
  counted in `http_exporter_targets_refused_total`, and never connected to.
- The connection, the TLS handshake and every read and write MUST end at
  the scrape's deadline, 30 seconds without one, or when it is cancelled,
  and a scrape ended so MUST fail with the deadline's error.
- A failed scrape MUST be reported in the `ldap` stage. The decoder MUST
  be `json`, as for `grpc`; another decoder, and a transform other than
  `jq`, `yq` and `python`, MUST be refused at load.
- A debug probe's request section MUST show each operation, `STARTTLS`,
  `BIND` and each page of each `SEARCH`, by its name and `ldap://host:port`
  (`ldaps://` for TLS from the start), with an `Ldap-Operation` header of
  the bind's DN and its password as `***`, or `BIND anonymous`, and of the
  search's name, base, scope, filter and attributes, and how each ended as
  its outcome. The per-request `url` label MUST be `ldap://host:port` or
  `ldaps://host:port`, and `http_method` MUST be `SEARCH`.
- A static target MAY set `timeout`, `retry`, `connections`, its own account, `bind_dn` and
  `password_file`, and its own `tls` block (§ 42.14); a probe MAY set
  `timeout` and `param_<name>`. A target's `password_file` MUST replace the
  collector's, as the password of the collector's `bind_dn`, or of the
  target's own, which MUST replace the collector's; a target's `bind_dn`
  without its own `password_file`, a `password_file` alone of a target
  whose collector binds anonymously, and an `ldap://` target with its own
  `tls` block and no `start_tls` on its collector MUST be refused at load.

A collector MAY set `cache`, a mapping of `ttl`, the time to live of a cached
collector result, and `stale_if_error`, how much longer a result stands in for
a trip that fails. Omitting `cache`, or setting both to `0s`, MUST disable
caching for that collector. Section 42.13 defines the caching contract.

Every collector uses the same `transform` and `metrics` structure. The decoder
only selects how the response is parsed; it does not contain executable
collector logic. Python is a transform (`transform.type: python`) and its
script and optional library declarations live under `transform`, just like
`pre_script`. A Python transform emits its metric definitions dynamically
through `metric(...)`, so it MAY omit the `metrics` array entirely; an empty
`metrics: []` MUST NOT be required. A collector that needs Python only to parse
its response SHOULD instead reshape the response in `transform.pre_script` and
declare its metrics in the ordinary `metrics` array, as section 18 defines.

Collector names SHOULD use Prometheus-label-safe/simple names such as:

```text
elasticsearch_cluster
legacy_application
vendor_status
```
