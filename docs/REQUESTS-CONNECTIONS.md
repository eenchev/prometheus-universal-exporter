# Target requests — Redirects, restricted targets and connections

This is a part of [Target requests](REQUESTS.md), whose
[Contents](REQUESTS.md#contents) lists the sections of every part.

---

## Redirects and HTTP/2

Three transport settings are on the collector request, all off by default:

```yaml
request:
  follow_redirects: false
  enable_http2: false
  new_connection: false
```

`follow_redirects` decides whether a redirect status on the target request
is followed. At `false`, the exporter returns the redirect response itself,
so the collector sees the 3xx status and, with the default
`on_fetch_error: fail`, the probe fails. That is deliberate: a target that
has moved should be noticed, not silently scraped somewhere else. Set it to
`true` for endpoints that legitimately redirect, such as an API whose
documented host forwards to another.

Whether a redirect is followed is decided before anything is sent to its
destination, as for the first URL.

- It must satisfy the collector's `allowed_schemes`. A collector that allows
  only `https` refuses a redirect to `http://` (`redirect to http://…
  refused: target scheme "http" is not allowed; request.allowed_schemes
  allows https`) instead of reading the answer in plain text.
- It must satisfy
  [`allowed_targets` and `denied_targets`](#restricting-targets) too.
- A request is stopped at its tenth redirect, which fails the probe.

### What a followed redirect carries

A target that redirects chooses where the next request goes, so what that
request carries depends on its destination. The *origin* of a request is the
scheme, host and port of its first URL (the target with the collector's
`path`). A port that is left out is the scheme's default, 80 or 443. A
redirect is *trusted* when it stays on that origin, or when its host is
listed in `request.redirect_trusted_hosts`:

| The redirect leads to | Headers and credentials | Request body |
| --- | --- | --- |
| the origin the request was made to | everything the first request carried | sent again after a `307` or `308` |
| a host in `redirect_trusted_hosts`, on any port | everything the first request carried | sent again after a `307` or `308` |
| anywhere else: another host, a subdomain, another port, another scheme | only `Accept`, `Accept-Language` and `User-Agent` | never: a redirect that would send it is refused |

The most common redirect, from `http://` to `https://` on one host, leads to
another origin, and gets none of the collector's credentials unless the host
is listed.

**How the host is compared.** The host is compared as the URL writes it,
ignoring letter case, because that is the name by which the request is
routed. Nothing is normalised first.

- `api.example.com.`, with a final dot, is a different host from
  `api.example.com`: a resolver looks up a rooted name separately, bypassing
  the hosts file and the search domains.
- `127.0.0.1` is not `localhost`, and a port written `:080` is not port 80.
- A redirect to a host written with a character outside ASCII,
  `bücher.example` or a look-alike of the origin's own name, is not followed
  at all, as a target written that way is
  [refused](#restricting-targets). An internationalised name is trusted, and
  reached, in its `xn--` form, so list it in that form and have the target
  redirect to it in that form.

**What "everything" is.** It is the collector's `headers`, the headers
[forwarded](AUTHENTICATION.md#reaching-the-target) from the probe, the
`Authorization` that its credentials produce, and a `Cookie`. Any other
destination gets none of them, whatever a header is called (an API key in
its own header is as much a credential as `Authorization`), and no `Host`
that the collector set. The exporter never adds a `Referer`, which would
tell the next host the URL it came from. One set in `request.headers` is a
header of the collector like any other.

`Accept`, `Accept-Language` and `User-Agent` go to every redirect
destination, with the values that the first request had. Never put a token,
or anything else that identifies the collector, in those three: not in
`request.headers`, and not by forwarding a probe's header into them. The
first URL's path and the collector's `query` are not carried to another
host, because a `Location` names the whole URL of the next request. The
first host sees them, however, and the first host chooses the `Location`.

Each redirect of a chain is judged separately against the first URL and the
list. A request that is sent to an untrusted host and then back to its
origin therefore carries everything again once it is back.

**The body.** A `301`, `302` or `303` turns a `POST`, `PUT`, `PATCH` or
`DELETE` into a `GET` without a body, and without the `Content-Type` and the
other headers that describe one. That redirect has nothing to withhold and
is followed. The one exception is the form that a [`graphite`](GRAPHITE.md)
collector posts for long expressions: it only reads, and is posted again
after a `301` or `302` too. A `307` or `308` sends the request again as it was. With a body
(the collector's `body`, a `body` probe parameter, or a `graphite`
collector's form) it is followed only to a trusted destination. Otherwise the probe fails:

```text
redirect to https://other.example/x refused: it would send the request body to other.example, which is not the origin the request was made to and is not listed in request.redirect_trusted_hosts
```

**The client certificate.** The collector's TLS client certificate,
[`tls.cert_file` and `tls.key_file`](REQUESTS-PAGINATION.md#tls), is a credential too, and every
TLS connection that the collector makes presents it. So is a static target's
own certificate, in the `tls` block that replaces the collector's for it:
every TLS connection of that target's requests presents it, and its refusal
says `the static target's TLS client certificate`. A redirect over `https`
to an untrusted destination is therefore refused before a connection is made
there and, like the refusal of a body, is not retried:

```text
redirect to https://other.example/x refused: it would present the collector's TLS client certificate to other.example, which is not the origin the request was made to and is not listed in request.redirect_trusted_hosts
```

A trusted destination is presented the certificate. A redirect over plain
`http`, where there is nothing to present, is followed. The other `tls`
settings are not credentials and apply to every hop of a request:

- `ca_file` and `insecure_skip_verify` decide how each host that a redirect
  leads to is verified.
- A `server_name` written for the target is also the name that every `https`
  host of a redirect is verified against. A redirect to another `https` host
  therefore fails verification unless that host holds a certificate for that
  name.

**The list.** List the hosts that a target is known to redirect to and that
may be given the collector's credentials:

```yaml
request:
  type: http
  follow_redirects: true
  bearer_token_file: /etc/exporter/api-token
  redirect_trusted_hosts:
    - api-eu.example.com   # a host name
    - "*.cdn.example.com"  # a glob: * and ? match any characters, dots too
    - 192.0.2.10           # an address, for a redirect that names the address
```

An entry is a host name, a glob of one or an IP address, written as
[`allowed_targets`](#restricting-targets) writes them and without a scheme,
a port or a path. `"*"` alone trusts every host, wherever the target sends
the request.

- A listed host is trusted on every port and over every scheme that
  `allowed_schemes` allows. A collector whose credentials must not travel in
  plain text therefore allows only `https`.
- Entries are compared with the host that the redirect's URL names, as
  written there and ignoring letter case. Nothing is looked up, so an
  address does not trust a name that resolves to it, and a network cannot be
  listed.
- An entry with a final dot matches the host written with one, and no other.
  An address with a zone, `fe80::1%eth0`, matches only that zone.
- An entry is written in ASCII, as in `allowed_targets`. One with a
  character outside ASCII stops the load, and no entry, including `"*"`,
  matches a host written with one, to which no redirect is followed.

A star matches dots too, so a glob can trust more than it appears to:

- `*example.com` matches `evilexample.com`; write `*.example.com`.
- `api.example.*` matches `api.example.evil.net`, so do not put the star
  last.
- A glob is matched against host names, not addresses. `10.*` would trust
  `10.evil.example`, so a glob made only of digits, dots and wildcards is
  refused, and addresses are listed one by one.
- Wildcards alone are refused too, in any spelling except `"*"`: `**`,
  `*.*`.

An empty entry, a network, a port and a URL are refused when the
configuration loads: `request.redirect_trusted_hosts entry
"api.example.com:8443" has a port; a host is trusted on every port, so give
the host alone: api.example.com`. The list belongs to the collector only: no
probe parameter and no static target sets or extends it. It applies whenever
redirects are followed, including when a probe switched that on with
`follow_redirects=true`.

**Credentials in a URL.** A credential written into the target URL itself,
`https://user:password@host/`, belongs to that URL. It follows a redirect
whose `Location` is a path, which stays on the URL's host, and no redirect
that names a host, trusted or not. A user and password that a `Location`
writes into its own URL come from the target, not from the collector. An
untrusted destination is sent none of it. A trusted one is sent them as
basic auth only when the request has no `Authorization` of its own;
otherwise that `Authorization` is sent. A `Host` in `request.headers` names
a virtual host of the origin: it is kept across a redirect to a path, and
sent to no other host, listed or not.

**Errors.** When a host that was not sent the collector's headers answers
with a status that fails the probe, most often `401` or `403`, the error
says so and names the setting: `received HTTP status 401 from other.example,
where a redirect led: the collector's headers and credentials were not sent
to that host, which is not the origin the request was made to; list it in
request.redirect_trusted_hosts if it is to be sent them`. A credential in
the target URL counts as one that was not sent.

Where the redirect led to the target's own host under another scheme or on
another port, the messages name both origins, because the host alone would
not show the difference: `received HTTP status 401 from
https://api.example.com, where a redirect led: the collector's headers and
credentials were not sent there, since https://api.example.com is not the
origin the request was made to, http://api.example.com; list api.example.com
in request.redirect_trusted_hosts if it is to be sent them`.

A [debug probe](DEBUGGING.md#debug-probes) lists every redirect with the
headers it was sent and, under an untrusted one, the names of the headers
that were not sent, with a credential of the target URL as `Authorization
(the target URL's credentials)`.

`enable_http2` decides whether the target request may negotiate HTTP/2.
HTTP/2 is negotiated through ALPN over TLS, so this affects only HTTPS
targets; cleartext HTTP/2 is never attempted. The default, `false`, is the
protocol that the exporter has always used.

`new_connection` sends every request on its own connection, closed after its
answer, instead of on one kept from an earlier request: see
[Connections](#connections).

All three are overridable per scrape:

```yaml
params:
  follow_redirects: ["true"]
  enable_http2: ["true"]
  new_connection: ["true"]
```

Each accepts exactly `true` or `false`. Anything else returns HTTP 400
before the target is contacted, so a typo cannot silently fall back to a
default. An absent parameter leaves the collector's setting in force. The
parameters are part of the response cache key, so a scrape that asks for
different transport behaviour never reads another scrape's cached result.
Static targets accept all three in their own `request` block.
`redirect_trusted_hosts` cannot be overridden: a probe that names it is
answered as though it had not.

These replace the earlier undocumented `request.redirect_policy`. A
configuration that still sets it now fails to load with an unknown-field
error instead of silently changing behaviour.

## Restricting targets

Whoever can reach `/probe` chooses the `target`, and a target that redirects
chooses where a followed redirect goes. `allowed_targets` and
`denied_targets` bound:

- where a collector's requests may go, for `http`, `graphite`, `grpc`,
  [`sshfile`](SSHFILE.md), [`sql`](SQL.md#the-target),
  [`tlscert`](TLSCERT.md), [`ntp`](NTP.md), [`icmp`](ICMP.md#the-target),
  [`redis`](REDIS.md#the-target), [`tcp`](TCP.md#the-target),
  [`ldap`](LDAP.md#the-target), [`sshexec`](SSHEXEC.md#the-target) and
  [`snmp`](SNMP.md#the-target) collectors;
- which names a [`dns`](DNS.md#target-lists) collector may resolve, matched
  by name only;
- which buckets an [`s3file`](S3FILE.md#which-object-is-read) collector may
  read, by name or glob, because its target is a bucket.

```yaml
request:
  type: http
  allowed_targets:
    - "*.example.com"      # a glob: * and ? match any characters, dots too
    - api.partner.net      # a host name
    - 203.0.113.0/24       # a network: every address the target resolves to must be in one
  denied_targets:
    - 192.0.2.10           # an address
    - 10.0.0.0/8
    - 127.0.0.0/8
    - "::1"
```

Every `http`, `graphite`, `grpc`, `sshfile`, `sql`, `tlscert`, `ntp`, `icmp`, `redis`, `tcp`, `ldap`, `sshexec`, `snmp`, `smtp`, `modbus`, `mqtt`, `websocket`, `ftp`, `imap`, `pop3`, `radius`, `whois`, `sip`, `amqp`, `nats`, `kafka`, `ipmi`, `mongodb`, `jmx`, `modbusrtu` (of a gateway), `bacnet`, `opcua`, `solarmanv5`, `chrony` and `gnmi` collector, and a
`dns` collector [asking for PTR records](DNS.md#target-lists) of an address,
refuses the cloud metadata services even with neither list set:

- `169.254.169.254`, where AWS, GCP, Azure, OpenStack and most others
  answer, and over IPv6 AWS's `fd00:ec2::254`, GCP's `fd20:ce::254`, Oracle
  Cloud's `fd00:c1::a9fe:a9fe`, and `fe80::a9fe:a9fe` of OpenStack and Hetzner;
- `169.254.42.42` and `fd00:42::42`, Scaleway's;
- `169.254.170.2`, where AWS's ECS gives a task its role's credentials;
- `169.254.170.23` and `fd00:ec2::23`, EKS Pod Identity's agent;
- `100.100.100.200`, Alibaba Cloud's.

They hand out the credentials of the machine, the task or the pod that the
exporter runs as to whoever can name them as a probe's target. A collector
that must reach one lists its address, or a network that contains it, in
`allowed_targets`; a name that resolves to it is not enough.

Their names are refused too, whatever they resolve to and whether or not
the exporter looks them up: GCP's `metadata.google.internal`,
`metadata.goog` and `metadata`, and AWS's `instance-data` and
`instance-data.ec2.internal`. A collector that must reach one by name lists
that exact name in `allowed_targets`, besides its address; a glob such as
`*.internal` that matches it does not lift the refusal. A `dns` collector
may still look the names up, and an `s3file` collector read a bucket so
named: neither connects to them.

A collector that asks over UDP, such as `snmp`, `radius`, `ipmi`, `bacnet`
or `chrony`, also refuses a target that is a broadcast address or a
multicast group, whatever the lists say: the limited broadcast
`255.255.255.255`, the broadcast address of a network the exporter is on,
and `224.0.0.0/4` and `ff00::/8`. A scrape asks one host, and its request,
with an SNMP community or a RADIUS request in it, would reach every host of
the network.

**For every collector.** The configuration's own top-level
`denied_targets` is added to the `denied_targets` of every collector whose
target is a host, and of a collector run on the
[Collectors page](DEBUGGING.md#debugging-on-the-collectors-page). A collector cannot drop it, and
its `allowed_targets` cannot lift it, since `denied_targets` wins. It is the
place for what no probe may reach, on an exporter whose `/probe` others can
call:

```yaml
denied_targets:
  - 127.0.0.0/8         # loopback
  - "::1"
  - 10.0.0.0/8          # private networks
  - 172.16.0.0/12
  - 192.168.0.0/16
  - fc00::/7
  - 169.254.0.0/16      # link-local, the metadata services among them
  - fe80::/10
  - 100.64.0.0/10       # carrier-grade NAT
  - 0.0.0.0/8
collectors:
  - ...
```

Its entries are written as a collector's are, and checked when the
configuration loads, naming `denied_targets`. Like a collector's own list,
it holds every request of the collector: its redirects, pages and login
included, so a login to an identity provider on a denied network is
refused too. Leave out of it a network that a collector must reach, and
list that collector's targets in its own `allowed_targets` instead. The
exporter's own connections, its OTLP export and its secret stores, are no
collector's and are not held to it. An
[`s3file`](S3FILE.md#which-object-is-read) collector's lists name buckets,
not hosts, and are left alone. Behind a [proxy](#proxies), a network in it
makes a target that the exporter cannot look up itself refused, as a
collector's own networks do.

A [`kubernetes`](KUBERNETES.md#no-target) collector takes neither list and
no target: it lists what its configuration names, from the API server that
the configuration names.

Each entry is a host name, a glob of one, an IP address or a CIDR network,
without a scheme, port or path.

- A name is letters, digits, dots, hyphens and underscores, so `my_service`
  and `*.svc_local` can be listed.
- An entry is written in ASCII, and an internationalised name in its `xn--`
  form (`xn--bcher-kva.example` for `bücher.example`). An entry with any
  other character stops the load: `request.allowed_targets entry
  "bücher.example" has U+00FC 'ü', a character outside ASCII: write an
  internationalised name in its ASCII form, as xn--bcher-kva.example for
  bücher.example`.
- A target is refused when its host is denied by name, or when any address
  it resolves to is in a denied network. When `allowed_targets` is set, it
  is also refused unless its host is allowed by name, or every address it
  resolves to is in an allowed network. `denied_targets` wins.
- Names are compared ignoring letter case. `*.example.com` matches
  `a.b.example.com`, but not `example.com` itself.
- An IPv6 address with a zone, `fe80::1%eth0`, is checked as the address
  without it, because the zone only names the interface that reaches it.
  `denied_targets: [fe80::/10]` therefore refuses it, and the metadata
  service's `fd00:ec2::254%eth0` is refused like `fd00:ec2::254`.
- An address in `64:ff9b::/96`, which a NAT64 gateway forwards to the IPv4
  address in its last four bytes, is also denied by a rule against that IPv4
  address. `denied_targets: [10.0.0.0/8]` refuses `64:ff9b::a00:1`, and the
  metadata service is refused as `64:ff9b::a9fe:a9fe`. A network with its
  own NAT64 prefix needs that prefix denied by hand.

**When names are checked.** Names are checked before the request and again
for every redirect that is followed. So is a target written as an address,
which needs no lookup, so it is refused before anything is sent.

**In the trace.** A target the lists refuse is a request that was not
sent, failed, with the refusal as its outcome, in a debug run's timeline
and as a span of an [exported trace](OTLP.md#traces-of-slow-requests): the
request it was for, as `GET https://…` of an `http` collector, `QUERY` of a
`dns` lookup or `POST` of a `grpc` call, or else a `CONNECT` of the type's
scheme and the host, such as `CONNECT ftp://192.0.2.10:21`.

A host is checked as it will be dialed. It is an IP address or a name. A
name is letters, digits, `.`, `-` and `_`, and is dialed as written, so it
is checked as written, in lower case and without a final dot; a dot alone
names no host, and is refused, rather than dialed as the local host.
`my_service`,
`db--primary.internal` and `-edge.internal` are not names that a registrar
would sell, but Docker Compose, Kubernetes and a hosts file produce such
names, and they are reached and matched like any other.

The name that the lists judge is therefore the name that the request is made
to. It is what is looked up and dialed, what the `Host` header (the
`:authority` of HTTP/2) and the TLS handshake name, and what a proxy reads
in the request line or the `CONNECT`. Capitals and a final dot do not make a
different name. Only the collector's own settings replace it: a `Host`
header that it sets or forwards, and `tls.server_name`.

**Hosts outside ASCII.** A host with a character outside ASCII is refused
with `403`, before anything is sent or looked up, whatever the lists are and
even with none set: `target bücher.example refused: it has U+00FC 'ü', a
character outside ASCII: write an internationalised name in its ASCII form,
as xn--bcher-kva.example for bücher.example`. Write an internationalised
name in its `xn--` form, in the target and in the lists alike.

The reason is that the HTTP client does not send a host written outside
ASCII under one name. It dials, and names in the TLS handshake, the form
that the name maps to: `ｏrigin.test`, with a full-width `ｏ`, and
`origin。test`, with an ideographic full stop, are both `origin.test`. But
it writes the `Host` header, and the request line that a proxy reads, in the
unmapped form, `xn--rigin-qr33a.test` and `xn--origintest-sh3i`.

- A list that allows `origin.test` would therefore let through a request
  that a proxy fetches from, or a server of many sites answers from, a name
  that nobody allowed.
- A list that denies a name would be bypassed by another spelling of it.
- Over HTTP/2 the client would not send such a request at all, and would
  dial the target again and again instead.

A host written in full-width digits (`１２７.０.０.１`) is refused in the
same way. So is a redirect to any such host, and a `grpc` target that names
one.

**Other invalid characters.** A host with any other character that no name
has is refused in the same way: `target intern%61l.example refused: it has
"%", a character that no host name or address has`. No name is written with
a `%`, a `,` or a `;`, and such a host is not harmless behind a
[proxy](#proxies), which may read it differently from the lists. A URL
carries a `%` in its host as `%25`, so `http://intern%2561l.example/` names
the host `intern%61l.example`. That matches no entry for `internal.example`,
but a proxy that decodes it once more fetches from `internal.example`. The
same spelling of `169.254.169.254` would reach the metadata service. A
redirect to such a host is not followed, and a `grpc` target that names one
is refused in the same way.

**Older IPv4 forms.** An IPv4 address in one of the older forms that
resolvers and proxies still read is checked as the address it is
(`127.0.0.1` in these examples), not as a name, before anything is sent: one
number (`2130706433`), fewer than four parts (`127.1`), or parts in
hexadecimal or octal (`0x7f.0.0.1`, `0177.0.0.1`). A connection to a host
that the request did not check, when no proxy is in between, is refused too,
and so is a request through a proxy to such a host unless the collector
sets [`proxy_resolve: proxy`](#who-looks-the-name-up).

**Addresses.** Addresses are checked against the address that each
connection is actually made to. The name is therefore looked up once, by the
connection, and a name that resolves differently from one lookup to the next
cannot bypass the check.

Behind a [proxy](#proxies) the exporter connects to the proxy, so it looks
up the target's name itself before the request, checks those addresses, and
asks the proxy for a connection to the address it checked rather than to
the name ([Who looks the name up](#who-looks-the-name-up)). What the proxy's
own resolver would make of the name, the metadata service of the proxy's
machine among it, is never reached. A name that the exporter cannot look up
is not sent at all: `the request goes through a proxy, which is asked for
the address of metrics.partner.example that the exporter looked up and
checked (request.proxy_resolve: exporter), and the lookup failed`.

A collector whose proxy must look the names up itself, because the
exporter has no outside DNS of its own or the proxy allows targets by name
alone, sets `request.proxy_resolve: proxy`. The proxy is then asked for the
name, as curl asks it:

- A name that the exporter cannot look up is left to the proxy to resolve.
  The name rules of both lists, and the refusal of the metadata services'
  names, still apply.
- Only a collector whose lists hold an address or a network, its own or the
  configuration's `denied_targets`, fails then, because its rules could not
  be applied to an address that is unknown here: `the request goes through
  a proxy, so metrics.partner.example has to be looked up here to hold it
  to the addresses and networks in request.allowed_targets and
  denied_targets, or the configuration's denied_targets, and the lookup
  failed`. List names instead, or give the exporter a resolver that knows
  the targets.
- The exporter checks the name, the address when the target is written as
  one, and the addresses that its own lookup returns. It does not see the
  address that the proxy resolves the name to, which may differ, and may
  change from one request to the next. So with `proxy_resolve: proxy` the
  proxy and its DNS are trusted: whoever can choose a target, and controls a
  name's DNS, reaches whatever the proxy can reach, its own metadata service
  among it, unless the proxy refuses it. No setting of the exporter can check
  that. Where it matters, restrict the collector by name with
  `allowed_targets`, and deny the metadata addresses and the internal networks
  at the proxy.

Whether a request goes through a proxy is decided in the same way as the
connection pool that sends it decides: from the collector's
[`proxy_url`](#a-collectors-own-proxy), or from the environment as the pool
read it. The proxy's own address comes from the configuration and is not
checked against the lists.

A `grpc` collector does the same. Its connections are checked as they are
made, and a refused one is reported as the refusal and answered `403`, as
for `http`, not as the `UNAVAILABLE` that gRPC would make of it. A refused
request is not retried.

A refused probe is answered `403 Forbidden` (`collector web refused the
target: target 10.1.2.3 refused: its address 10.1.2.3 is in 10.0.0.0/8 in
request.denied_targets`) without the target being contacted, whatever
`error_handling.on_fetch_error` says, and is counted in
`http_exporter_targets_refused_total`. A refused static target fails in the
`target_policy` stage.

## Connections

Connections to targets are kept and reused, so an HTTPS target costs one TLS
handshake instead of one per scrape.

**Pools.** Collectors and scrapes share one connection pool when they have
all of the following in common:

- the TLS settings, that is, the whole `tls` block: `ca_file`, `cert_file`,
  `key_file`, `insecure_skip_verify` and `server_name`;
- `enable_http2`;
- `allowed_targets` and `denied_targets`;
- the [proxy](#a-collectors-own-proxy) and proxy credentials, or the
  [Unix socket](#over-a-unix-socket).

A scrape that overrides `insecure_skip_verify` or `enable_http2` uses the
pool of its own settings. So does a static target with its own `tls` block,
so that no connection made with one client certificate carries a request
that must present another. Collectors with different target lists never
share a connection, because a connection is checked against the lists once,
when it is made.

A certificate or key replaced on disk is picked up by the next request. An
idle connection is closed after 90 seconds. A pool keeps at most 16 idle
connections to one host and port, as many as a
[fan-out](REQUESTS-PAGINATION.md#chained-requests) may have requests at once. A pool that nothing has used for
five minutes, such as one left behind by a reload, is closed with its
connections. OTLP exports keep their connection to the collector in the same
way.

All pools together, those of the types with
[`keep_connection`](#kept-connections) and of `grpc` among
them, keep at most as many idle connections as a quarter of the files the
process may open (`ulimit -n`). Past that, the one idle for the longest is
closed, whichever pool has it, and its target gets a new connection at its
next scrape. A connection that was still being made when its scrape timed out
counts among them. The idle connections of `sql`, `sshfile`, `sshexec` and
`mqtt` have limits of their own. So an exporter with more targets than open files
does not run out of them, which would keep it from answering its own `/health`
as well as from scraping. To keep a connection to each of many targets, raise
the limit to more than four times their number.

**A connection per request.** A kept connection answers with what it was
made with: the address that the name had when it was looked up, and the
certificate that the target presented then. A target that has moved to
another address, or that serves a new certificate, or one that no longer
verifies, is not noticed until the connection closes. A request sent on a
kept connection also has no lookup, connection or handshake to
[time](REQUESTS-RETRIES.md#timings-tls-and-the-final-url).

`new_connection: true` sends every request of the collector, including each
[retry](REQUESTS-RETRIES.md#retries) and each request that a followed
[redirect](#redirects-and-http2) makes, on a connection made for it. No
other request uses that connection, and it is closed when its answer has
been read, as with blackbox_exporter's probes. Each request then looks up
the name, connects, and makes and verifies the TLS handshake again. That is
what an [uptime check](REQUESTS-RETRIES.md#uptime-probes) needs, at the cost of a handshake per
request. A scrape overrides it with the `new_connection` parameter, and a
static target in its own `request` block. A login's request is sent on a
kept connection in either case.

### The most connections at once

The exporter has at most as many connections to targets as half of the files
it may open (`ulimit -n`), of every request type together: those in use, those
being made and the idle ones. The other half is for the connections made to
the exporter itself, for the files it reads and for its Python workers, so a
burst of scrapes does not end in `too many open files`, nor keeps the exporter
from answering its own `/health`. It holds for the exporter as a whole, beside
the limits a collector sets: `connections`, `max_open_connections` and
`max_concurrent_probes` apply within it.

- **What counts is connections, not requests.** Many requests on one HTTP/2
  or gRPC connection count once, and a UDP or ICMP socket counts as a
  connection does. A connection being made to a name counts as two until it
  is made, since the lookup and the connection may each try two addresses at
  once.
- **At the limit** an idle connection is closed to make room, the one idle
  for the longest first, whichever type has it. One in use never is. When none
  is idle, the scrape waits in line within its deadline.
- **A scrape that needs a second connection while it has one**, as `ftp` does
  for a file's data, `kafka` for each further broker and a mail login for its
  OAuth token, goes before those that have none, and waits at most 2 seconds. Scrapes that each hold a
  connection therefore do not wait for one another until all time out.
- **A scrape that gets none in time** fails, saying so: `the exporter has 512
  connections open or being made, the most it makes, and none was free in
  time: context deadline exceeded; raise the files the exporter may open
  (ulimit -n), or scrape fewer targets at once`. That says nothing about the
  target, so it does not count for [`failure_backoff`](FAILURES.md#backing-off-from-failing-targets).

`http_exporter_connections_open`, `http_exporter_connections_max` and
`http_exporter_connection_wait_failures_total` show how near the limit is
([Queues](SELF-METRICS.md#queues)). The limit is for file descriptors, not for
memory, which [has its own](RUNNING.md#memory): bound the scrapes at once with
[`--probe.max-concurrent`](RUNNING.md#limiting-concurrent-probes). A trip and a
connection are not the same number, since a chain that fans out has up to 16
connections in one trip, and a trip answered on a kept connection opens none.

### Kept connections

`amqp`, `gnmi`, `kafka`, `ldap`, `mongodb`, `mqtt`, `nats`, `opcua` and
`redis` collectors make a connection for each scrape, log in, and close it
when the scrape is over. `keep_connection: true` keeps it for the next scrape
instead:

```yaml
request:
  type: redis
  username: exporter
  password_file: /etc/exporter/redis-password
  keep_connection: true
  idle_timeout: 5m
  connections:
    max_per_target: 4
    max_idle_per_target: 2
```

| Key | Default | Meaning |
| --- | --- | --- |
| `keep_connection` | `false` | Keep the connection between scrapes. |
| `idle_timeout` | `5m` | How long a connection no scrape used is kept. `0` keeps it as long as the collector is configured. Longer than the scrape interval, or every scrape makes a new one. |
| `connections.max_per_target` | `0` | The most connections open to one target of the collector at once, in use or idle; `0` is no limit. A scrape that finds them all in use waits for one, and fails if none is free before its deadline. |
| `connections.max_idle_per_target` | `8` | How many connections to a target stay open between scrapes. `0` keeps none. |

The `connections` block is [`sql`'s](SQL.md#connections), of which these
types take these two keys. `mqtt` takes neither, having one connection that
its scrapes share. For `kafka` a target is each broker. A static target may
set them for itself.

It is worth turning on when connecting costs more than asking: a TLS
handshake, a SCRAM login, an OPC UA session, a server far away, or a server
that logs or limits each new login. A server that has few connections to
give is better off without it.

What is kept, and what keeps it alive while no scrape uses it:

| Type | What is kept | Between scrapes |
| --- | --- | --- |
| [`amqp`](AMQP.md) | The connection logged in, its virtual host open. | Sends and takes heartbeats (`heartbeat`, `1m`). |
| [`gnmi`](GNMI.md) | The gRPC connection. The account is sent with each Get, as before. | Answers the device's HTTP/2 pings. |
| [`kafka`](KAFKA.md) | A connection to each broker asked, logged in. | Logs in anew, on a new connection, before the broker ends the session of an expiring token. |
| [`ldap`](LDAP.md) | The connection, its TLS begun, bound. | Nothing. |
| [`mongodb`](MONGODB.md) | The connection logged in. | Nothing. |
| [`mqtt`](MQTT.md#between-scrapes) | The connection and its subscription, whose messages are kept as they come. | Pings the broker (`keep_alive`). |
| [`nats`](NATS.md) | The connection logged in. | Answers the server's pings. |
| [`opcua`](OPCUA.md) | The secure channel and the session. | Reads the server's state before the session would time out. |
| [`redis`](REDIS.md) | The connection logged in, its database selected, and the Sentinel's. | Nothing. |

- **Scrapes at the same time** each have a connection of their own, except
  `mqtt`'s, which read one together. How many may be open to a target, and how
  many stay open, is what `connections` says. For all targets together, the
  idle ones, with those of `http` and the other types, are at most a quarter
  of the files the process may open. The one idle for the longest is closed
  first. It takes leave of its server, unless too many already wait for a
  server that does not answer that.
- **A connection the server closed**, as an idle timeout of its own or of a
  firewall makes it, is closed on the exporter's side at once. If a scrape
  meets one that has just gone, it makes another and asks again within the
  same scrape, so none is lost.
- **A failed scrape** closes its connection, unless the server answered that
  it refuses the request. The next scrape makes another.
- **A changed credential or certificate file**, or a changed `tls`, account
  or target list, is used from the next scrape on, over a new connection. A
  reload closes the connections of collectors that are gone or changed.
- **What a kept connection does not notice**: a name that has moved to
  another address, and a server's certificate that has been replaced or has
  expired, until the connection closes.
- **A connection that vanished without a word** (a cable pulled, a firewall
  that forgot it) is given up once the server's system has acknowledged
  nothing of what was sent for 3 seconds, and the scrape asks again on a new
  one. Where that cannot be told, on another system than Linux or behind a
  proxy that still acknowledges, the scrape fails at its deadline, its
  connection is closed, and the next scrape makes another.
- A connection the server is asked through has no lookup, handshake or login
  to time: the `connection.*` phases are missing from the trace, and a
  `connect_seconds` in the document is how long it took when it was made.

`http_exporter_<type>_connections` is how many a collector keeps open, and
`http_exporter_<type>_connects_total` how many it made to keep (for `kafka`,
`http_exporter_kafka_broker_connects_total`).
`http_exporter_<type>_limit_waits_total` and
`http_exporter_<type>_limit_failures_total` count the scrapes that waited at
`max_per_target` and those that failed there. Each is on the type's
[dashboard](../dashboards/README.md). A rate of new connections near the rate
of scrapes means they do not last: raise `idle_timeout` over the scrape
interval, or see why the server closes them.

`http`, `grpc`, `sql`, `sshfile` and `sshexec` keep their connections
without the key, and make them again just the same. A [debug run](DEBUGGING.md#debugging-on-the-collectors-page)
makes a connection of its own unless it is told to reuse the kept one.

### Address families

A name with both IPv4 and IPv6 addresses is connected to over either. Go
tries the family of the first address that the lookup returned, then the
other a moment later, and uses the first connection made. An `http` or
`graphite` collector chooses the family with `ip_family`:

```yaml
request:
  ip_family: ip6
```

| `ip_family` | Connects over |
| --- | --- |
| left out | either family, as Go connects |
| `ip4`, `ip6` | that family alone. A target with no address of it — a name with none, or an address of the other family written as the target — fails: `www.example.com has no IPv6 address, and request.ip_family is ip6`. |
| `prefer_ip4`, `prefer_ip6` | that family first, and the other when the first has no address, or none of its addresses takes the connection. Under a deadline, the probe's or the collector's `timeout`, the first family is given half of the time left, so an address that never answers leaves the other its half within the same probe. |

An uptime check of a site's IPv6 is therefore `ip_family: ip6`. A site that
is reachable only over IPv4 fails it, where Go would have answered over
IPv4.

- It applies to every request of the collector: each [retry](REQUESTS-RETRIES.md#retries), each
  request that a followed [redirect](#redirects-and-http2) makes, and each
  page. It does not apply to its
  [login](AUTHENTICATION.md#logging-in-to-a-target), which connects over
  either family.
- A scrape overrides it with the `ip_family` parameter,
  `params: {ip_family: [ip4]}`, which takes the four values and no other
  (`400` otherwise). A static target sets it in its own `request` block.
- Each family has its own [connection pool](#connections), so a connection
  made over IPv4 never carries a request that asked for IPv6.

The family is that of the exporter's connection to the target, so the
setting is refused where there is no such connection:

- beside [`unix_socket`](#over-a-unix-socket), whose connection has no
  address family;
- beside a [`proxy_url`](#a-collectors-own-proxy) other than `direct`, and
  for a request that the [environment's proxy](#proxies) would carry, which
  fails before the proxy is asked anything. A proxy looks up the target's
  name and connects to it over the family that the proxy chooses, and the
  exporter's own connection, to the proxy, says nothing about the target's.
  Reach such a target with `proxy_url: direct`, or name it in `NO_PROXY`.

A probe parameter or a static target's `ip_family` for a collector with its
own socket or proxy is refused, as the key is.

### Proxies

Target requests and OTLP exports go through the proxy that the environment
names, as with curl:

- `HTTPS_PROXY` for `https` URLs and `HTTP_PROXY` for `http` URLs;
- `NO_PROXY` for what to reach directly: a comma-separated list of hosts,
  domains (`.internal.example` or `internal.example` covers every host under
  it), IP addresses and CIDR ranges, optionally with a port, or `*` for
  everything.

The lower-case spellings work too. Requests to `localhost` and loopback
addresses always go direct. The proxy is asked to tunnel the connection
(`CONNECT`) to the address that the exporter looked the target's name up at
and checked ([Who looks the name up](#who-looks-the-name-up)), so TLS still
runs end to end with the target, and its
[TLS settings](REQUESTS-PAGINATION.md#tls) apply unchanged. An `https://`
proxy is verified against the system's roots, without the target's client
certificate, CA or `server_name`.

```sh
HTTPS_PROXY=http://proxy.corp.example:3128 \
NO_PROXY=.svc,.cluster.local,10.0.0.0/8 \
  prometheus-universal-exporter --config.file=config.yaml
```

A proxy URL may carry credentials, `http://user:password@proxy:3128`, which
are sent as `Proxy-Authorization`. The environment applies to the whole
exporter and is read once, when the exporter first connects. An `http` or
`graphite` collector may name its own proxy instead
([below](#a-collectors-own-proxy)). In Kubernetes, set the variables through
the chart's `env`, with credentials from a Secret.

Which request types use the proxy:

- `localfile` collectors read files and are not affected.
- `sshfile`, `sshexec`, `sql`, `redis`, `tcp`, `ldap` and `tlscert`
  collectors connect to their hosts directly and are not affected.
- `dns`, `ntp`, `icmp` and `snmp` collectors are not affected: no HTTP proxy
  carries their datagrams.
- `grpc` and `kubernetes` collectors go through the proxy. So do `s3file`
  collectors, through the AWS SDK's own client, which reads the same
  variables.

A proxy that refuses to tunnel to an `https` target fails the request with
`the proxy refused the tunnel to api.example:443: 403 Forbidden`. The caller
of a probe is told this without the proxy's words. The caller is told
nothing about a failed connection to the proxy (its address, its name, its
certificate) beyond `proxyconnect tcp: [withheld; in the exporter's log]`,
and nothing about a SOCKS proxy's failure (its address and what its
handshake said, such as `username/password authentication failed`) beyond
`socks connect tcp: [withheld; in the exporter's log]`. The proxy is part of
where the exporter runs, not what the caller asked for. The log and a debug
report have the whole error.

With `proxy_resolve: proxy`, a plain `http` target's request is sent to the
proxy whole, and an `https` target's tunnel is asked for by name. What the
proxy answers the whole request with, such as its own `407` or `502`, is
therefore the answer, as if it came from the target.

### A collector's own proxy

An `http`, `graphite` or `jmx` collector can name the proxy that its requests go
through, instead of the environment's. For example, a partner API may be
reached through a proxy in its own network while everything else goes direct
or through the usual proxy. A collector can also go direct although the
environment names a proxy:

```yaml
collectors:
  - name: partner_api
    request:
      type: http
      proxy_url: http://egress.partner.example:3128
      proxy_basic_auth:
        username_file: /run/secrets/egress/username
        password_file: /run/secrets/egress/password
  - name: in_cluster
    request:
      type: http
      proxy_url: direct     # no proxy, whatever HTTPS_PROXY says
```

- **`proxy_url`** is `http://host:port`, `https://host:port` or
  `socks5://host:port` (also `socks5h://`), and nothing else: no path, no
  query, no credentials, no placeholder. `direct` reaches the targets
  without a proxy. When it is left out, the environment's proxy applies, as
  above.
- **Everything that the collector sends goes through it**: its requests,
  their retries, pages and followed redirects, and its
  [login](AUTHENTICATION.md#logging-in-to-a-target). A collector has no
  `NO_PROXY`: `localhost` goes through the proxy too.
- **`http://`** is contacted in plain text, and asked for a `CONNECT`
  tunnel to the address the exporter checked, for an `http` target as for
  an `https` one, with TLS end to end with an `https` target and its
  [TLS settings](REQUESTS-PAGINATION.md#tls) unchanged. With
  [`proxy_resolve: proxy`](#who-looks-the-name-up) an `http` target's
  request is sent whole instead, and an `https` target's tunnel asked for
  by name.
- **`https://`** is the same over TLS to the proxy. The proxy is verified
  against the system's roots (on Linux those that `SSL_CERT_FILE` and
  `SSL_CERT_DIR` name, when set), without a client certificate. The
  collector's `tls` block belongs to the target, and its client certificate,
  CA and `server_name` are not used with the proxy.
- **`socks5://`** is asked to connect to the address the exporter checked,
  or with [`proxy_resolve: proxy`](#who-looks-the-name-up) to the name,
  which the proxy resolves.
- **Credentials** come from the files of `proxy_basic_auth`, its
  `username` and `password`. They are read at every request, so a rotated
  Secret is picked up, and sent as `Proxy-Authorization` (`http` and
  `https`) or as the SOCKS username and password. A `proxy_url` with
  credentials in it is refused when the configuration loads, without quoting
  them. So are credentials without a `proxy_url` to send them to. A
  credential file that cannot be read, or is empty, fails the request
  immediately, without its retries, as a
  [`basic_auth.password_file`](AUTHENTICATION.md) does.
- **Target lists** apply to the target, as behind the environment's proxy:
  to its name, and to the addresses that the exporter resolves it to and
  asks the proxy for ([Restricting targets](#restricting-targets)). The proxy's own address
  comes from the configuration and is not held to `allowed_targets` and
  `denied_targets`.
- **Connections.** Collectors with different proxies, or with different
  credentials for one proxy, never share a connection
  ([Connections](#connections)).
- **No [`ip_family`](#address-families)** beside a `proxy_url` other than
  `direct`: the proxy chooses the family over which it connects to the
  target.
- **`--dry-run`** lists, for each `http`, `graphite`, `jmx` and `gcpmonitoring` collector, the proxy
  in force under `request_policies` as `proxy`: its `proxy_url` (its own or
  from its file's `defaults`), `direct`, or `environment` when it names none
  and follows `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`. It shows the files
  of `proxy_basic_auth`, never their content. What the environment
  names is not shown, because a proxy URL there may hold a password.
- **Configuration only.** No probe parameter sets the proxy, and neither
  does a static target: a target behind another proxy needs its own
  collector. A file's
  [`defaults`](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file) may
  give its `http`, `graphite`, `jmx` and `gcpmonitoring` collectors their proxy and the files of its
  credentials.
  - The credentials of a `defaults` block that names the proxy are for that
    proxy only. A collector that writes its own `proxy_url` (another proxy,
    or `direct`) does not take them, and writes its own credentials if its
    proxy requires some, as `partner_api` below does. `--dry-run` does not
    list them among the keys it took.
  - Credentials in `defaults` without a `proxy_url` are for the collectors
    that name their own proxies. Every collector that does takes them; one
    that goes `direct` does not.
  - Credentials that no collector takes are refused, like any key of
    `defaults` that applies to no collector.

  ```yaml
  defaults:
    request:
      proxy_url: http://proxy.corp.example:3128
      proxy_basic_auth:          # for proxy.corp.example alone
        username_file: /run/secrets/corp-proxy/username
        password_file: /run/secrets/corp-proxy/password
  collectors:
    - name: billing                   # through proxy.corp.example, with its credentials
      request: {type: http}
    - name: partner_api               # its own proxy, and its own credentials for it
      request:
        type: http
        proxy_url: http://egress.partner.example:3128
        proxy_basic_auth:
          username_file: /run/secrets/egress/username
          password_file: /run/secrets/egress/password
  ```

### Who looks the name up

Behind a proxy, the environment's or the collector's own, the exporter looks
the target's name up itself, holds every address to the
[target lists](#restricting-targets) and the cloud metadata addresses, and
asks the proxy for a connection to the address it checked, never for the
name. The proxy would otherwise look the name up again, and reach whatever
its own resolver says: the metadata service of the proxy's machine under a
name that leads there, or an address the name changed to since the check.

```yaml
collectors:
  - name: partner_api
    request:
      type: http
      proxy_url: http://egress.corp.example:3128
      proxy_resolve: exporter   # the default; proxy lets the proxy look names up
```

- **`exporter`**, the default. The proxy is asked for a `CONNECT` tunnel to
  the address, for an `http` target as for an `https` one; a `socks5://`
  proxy is asked to connect to the address. The request then goes through
  the tunnel as it would go to the target directly: an `http` request with
  the target's name in its `Host` header, an `https` one's TLS handshake
  naming the target and verifying its certificate against the name, as
  without a proxy. An IPv4 address of the name is asked for before an IPv6
  one. [`$remote_ip`](REQUESTS-RETRIES.md#timings-tls-and-the-final-url) is that address. A name that the
  exporter cannot look up is not sent, and fails the request.
- **`proxy`**. The proxy is asked for the name and looks it up itself, as
  curl asks it: an `http` target's request is sent to it whole, an `https`
  target's tunnel is asked for by name, and a `socks5://` proxy is given the
  name. It is for a proxy that allows targets by name alone, one that
  tunnels to port 443 alone, or a network whose names only the proxy can
  look up. The name is still checked, and the addresses whenever the
  exporter can look them up ([Restricting targets](#restricting-targets)).
  `$remote_ip` is null.

A proxy that refuses the tunnel to an address fails the request with `the
proxy refused the tunnel to 203.0.113.7:443, the address of api.example the
exporter checked (request.proxy_resolve: exporter): 403 Forbidden; a proxy
that allows targets by name alone takes request.proxy_resolve: proxy`.

`proxy_resolve` applies to the `http`, `graphite`, `jmx`, `gcpmonitoring`
and `grpc` collectors, to their logins, redirects and pages, and to nothing
that goes direct: a collector that writes it beside `proxy_url: direct` is
refused when the configuration loads, and one that writes `proxy_url:
direct` does not take it from its file's `defaults`. A `grpc` collector behind the environment's proxy is
connected to each address gRPC looks the name up at, once it is checked. A
file's [`defaults`](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file)
may set it for its collectors. No probe parameter or static target sets it,
and it is refused beside `unix_socket` and `fastcgi`, which use no proxy.

### Over a Unix socket

An `http` collector can send its requests over a Unix domain socket instead
of a TCP connection to the URL's host, as `curl --unix-socket` does.
Examples are Docker's API on `/var/run/docker.sock`, a php-fpm or nginx
status page served on a socket, or the socket of a systemd service:

```yaml
collectors:
  - name: docker
    request:
      type: http
      unix_socket: /var/run/docker.sock
      path: /v1.43/info
```

A probe of `target=http://docker` sends `GET /v1.43/info` with
`Host: docker` to the socket.

- **`unix_socket`** is the absolute path of the socket.
  - These are refused when the configuration loads: a relative path, a path
    of only blanks, and a path with a placeholder or a control character.
    `""` is the same as leaving the key out.
  - A path longer than the system's socket addresses hold (107 bytes on
    Linux, 103 on macOS) is refused too, because it could never be connected
    to. The message gives its length and the limit. The schema leaves the
    length to the exporter, because it differs between systems.
  - Linux's abstract sockets, written with a leading `@`, are not absolute
    paths and are refused.
  - The key belongs to the `http` type and the
    [`tcp`](TCP.md#over-a-unix-socket) type. A collector of another type
    that sets it is refused, like any key of another type.
- **The URL keeps its meaning.** Its host is the `Host` header, and its path
  and query are the request's, joined with `path` and `query` as usual. The
  host is never looked up or dialed, so any name works, such as
  `http://docker` or `http://localhost`.
- **`https://`** URLs are requested with TLS over the socket. The URL's host
  is the server name that the certificate is verified for, with the
  collector's [TLS settings](REQUESTS-PAGINATION.md#tls).
- **Everything that the collector sends goes to the socket**: its requests,
  their retries, pages and followed redirects (whatever host a redirect
  names), and its [login](AUTHENTICATION.md#logging-in-to-a-target).
- **No proxy.** The socket takes the place of a proxy. `proxy_url` and
  `proxy_basic_auth` beside `unix_socket` are refused, the
  environment's proxy does not apply, and the collector takes neither from
  its file's
  [`defaults`](CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file).
  `--dry-run` lists the collector under `request_policies` with its
  `unix_socket` and no `proxy`. [`ip_family`](#address-families) beside
  `unix_socket` is refused too, because the socket's connection has no
  address family.
- **Configuration only.** No probe parameter sets the socket, and neither
  does a static target or `defaults`. Whoever can reach `/probe` names the
  URL, whose host only goes into the request, and never the file that the
  exporter connects to. The socket's path is trusted like the rest of the
  configuration and is not held to `allowed_targets` and `denied_targets`.
- **Target lists** apply to the URL's host as written: a name is matched
  against the names and globs, and an address written as the host against
  the addresses and networks. The name is not looked up, because the
  connection goes to the socket and not to an address. A name that
  `allowed_targets` does not list by name is therefore refused even when the
  list holds networks.
- **Connections.** Collectors with different sockets never share a
  connection, and none shares one with a collector that dials TCP
  ([Connections](#connections)).
- **Errors.** A socket that cannot be reached fails the request with an
  error that names its path, `dial unix /var/run/docker.sock: connect:
  permission denied`, in the exporter's log. The caller of a probe gets the
  error with the path withheld
  ([What a failed probe's caller is told](FAILURES.md#what-a-failed-probes-caller-is-told)).

The exporter needs read and write access to the socket file. In Kubernetes,
mount the socket's directory from the node with the chart's `extraVolumes`
and `extraVolumeMounts`, and give the pod the socket's group in
`podSecurityContext.supplementalGroups` when the exporter's user, 65532,
does not own it:

```yaml
extraVolumes:
  - name: docker
    hostPath: {path: /var/run/docker.sock, type: Socket}
extraVolumeMounts:
  - name: docker
    mountPath: /var/run/docker.sock
podSecurityContext:
  supplementalGroups: [998]   # the group the socket belongs to on the node
```

Access to Docker's socket gives control of the node's containers. Give it
only to an exporter whose `/probe` can be reached only by people you trust,
and prefer a read-only socket proxy in front of it where you have one.

### FastCGI

An `http` collector can use FastCGI instead of HTTP with its target. This is
for an application that answers only on a FastCGI port or socket: PHP-FPM's
status and ping pages, which PHP-FPM serves to its FastCGI clients and to no
browser, or the status script of any FastCGI application.

```yaml
collectors:
  - name: php_fpm
    request:
      type: http
      fastcgi: {}                 # the status page needs no document root
      path: /status
      query: {json: ""}
    decoder:
      type: json
    transform:
      type: jq
    metrics:
      - name: phpfpm_active_processes
        expression: '."active processes"'
      - name: phpfpm_listen_queue
        expression: '."listen queue"'
```

A probe of `target=http://php-fpm:9000` asks PHP-FPM on port 9000 for
`/status?json`, as `cgi-fcgi -bind -connect php-fpm:9000` does with
`SCRIPT_NAME=/status SCRIPT_FILENAME=/status QUERY_STRING=json`. PHP-FPM
answers with its status when `pm.status_path` is `/status`. With
[`unix_socket`](#over-a-unix-socket), such as `/run/php/php-fpm.sock`, the
request goes to the socket and the URL's host only names it.

- **The request is the collector's.**
  - The decoded path of its URL is the script, `SCRIPT_NAME`. With
    `document_root` in front, it is the script's file, `SCRIPT_FILENAME`
    (without `document_root`, the path alone). Dots in the path, as in
    `/../x.php`, do not lead out of `document_root`.
  - Its query is `QUERY_STRING`, and its method is `REQUEST_METHOD`.
  - Each header is an `HTTP_` parameter (`X-Pool` is `HTTP_X_POOL`).
    `Content-Type` and the body's length are `CONTENT_TYPE` and
    `CONTENT_LENGTH`. Its body is the application's stdin.
  - `Proxy` is not sent as a parameter, because `HTTP_PROXY` sets a proxy in
    many applications.
  - `GATEWAY_INTERFACE`, `SERVER_NAME`, `SERVER_PORT`, `REQUEST_URI`,
    `DOCUMENT_URI`, `DOCUMENT_ROOT`, `SERVER_ADDR` and `REMOTE_ADDR` are set
    too.
- **`params`** adds parameters, or replaces those above by name, such as
  `SCRIPT_FILENAME: /usr/share/php/status.php`. A name is letters, digits
  and `_`, and does not start with a digit. A value holds no placeholder and
  no control character.
- **The answer is read as an HTTP answer.** The application's `Status`
  header is the status. Without one it is `302` when there is a `Location`
  header, as CGI has it, and `200` otherwise. `accept_status`, retries,
  redirects, decoders and rules therefore read it as they read an HTTP
  server's answer.
  What the application wrote to its stderr before its headers (for example
  PHP-FPM's `Primary script unknown` for a path that it has no script for)
  is the `X-Fastcgi-Stderr` header, limited to its first 4 KiB. A jq rule
  reads it as `$headers["x-fastcgi-stderr"]`.
- **Plaintext, to the application.** A target is an `http://` URL, or a bare
  `host:port` as Prometheus's discovery produces it, which is read as
  `http://`. The port is the application's FastCGI port, or `80` when the
  target names none.
  - `https` targets, `tls`, `proxy_url`, `proxy_basic_auth` and `login`
    are refused beside `fastcgi`, and the environment's proxy does not
    apply.
  - A redirect to an `https://` URL is not followed. It fails the request
    instead of leaving FastCGI for an HTTPS request to the host that it
    names.
  - `allowed_targets` and `denied_targets` apply to the connection as they
    apply to an HTTP request's.
- **One connection per request.** The application closes the connection once
  it has answered, which is how it answers a FastCGI client that does not
  ask it to keep the connection open.
- **Errors.** A target that answers with no FastCGI record, such as an HTTP
  server, fails the request: `the answer is no FastCGI record, version 72;
  is the target a FastCGI application's port?`. An application that closes
  the connection before it has ended the request fails it too.
