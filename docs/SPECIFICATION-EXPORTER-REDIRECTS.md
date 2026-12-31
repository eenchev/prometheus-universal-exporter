# Exporter Specification — Redirects

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 42.15 Redirect following and HTTP/2 negotiation

Collector target requests MUST support two transport settings, besides
`new_connection` (§ 42.15b):

```yaml
request:
  follow_redirects: false
  enable_http2: false
```

`follow_redirects` controls whether the exporter follows HTTP redirect
statuses on the target request. It MUST default to `false`. When it is false the
exporter MUST return the redirect response itself, so the collector observes the
3xx status rather than being sent to another host silently; a collector whose
`error_handling.on_fetch_error` is `fail` therefore fails the probe, which is the
intended signal that the target moved. When it is true the exporter MUST follow
redirects using the HTTP client's normal limit, each redirect's URL held to
`allowed_schemes` (§ 3.3) and to `allowed_targets` and `denied_targets`
(§ 26.1), and each redirected request carrying what § 42.15c gives it.

`enable_http2` controls whether the target request may negotiate HTTP/2. It MUST
default to `false`, which is the protocol behaviour the exporter has always had,
because HTTP/2 is negotiated through ALPN over TLS and is therefore relevant to
HTTPS targets only. Cleartext HTTP/2 MUST NOT be attempted.

Both settings MUST be overridable per scrape through the `/probe` parameters
`follow_redirects` and `enable_http2`. Both MUST accept exactly `true` or
`false`; any other value MUST return HTTP 400 before the target is contacted, so
a typo cannot silently select a default. An absent parameter MUST leave the
collector's own setting in force, and the presence or absence of either
parameter MUST be part of the response cache key, so a scrape that requested
different transport behaviour never reads another scrape's cached result.

Static targets MUST accept both settings in their `request` block with the
same semantics.

The Helm chart MUST expose both, and `new_connection` and `ip_family`, as
list-valued `params` entries on each `monitors` item.

### 42.15b Connection reuse

Requests to targets and OTLP exports MUST reuse their connections. The
exporter MUST keep one connection pool per distinct set of TLS settings — the
CA, client certificate and key files, `insecure_skip_verify` and
`server_name`, a static target's own `tls` block being its set — HTTP/2
choice, `ip_family` (below), proxy (`request.proxy_url` and its credentials' files, below) and
Unix socket (`request.unix_socket`, below), shared by every collector and scrape that uses the same set, rather
than a pool per request, which would reuse no connection, pay a TLS handshake
on every HTTPS scrape, and leave each idle connection open until the other end
closed it. A scrape overriding `insecure_skip_verify` or `enable_http2` MUST
use the pool of its own settings. An `http`, `graphite` or `jmx` collector with
`request.new_connection: true` MUST instead send every request — each
attempt, each request a followed redirect makes, each page — on a
connection made for it, which no other request uses and which is closed once
its answer has been read, so that every probe looks the target's name up,
connects, and makes and verifies the TLS handshake again, and `$timings` and
`$tls` (§ 17) are of that connection; a connection kept from an earlier
request would answer with the address and the certificate it was made with.
It MUST default to `false`, MUST be overridable by the `new_connection` probe
parameter, accepting exactly `true` or `false` as `follow_redirects` is
(§ 42.15) and part of the cache key, and MUST be settable by a static target
of either type in its `request` block. A login's request MAY use a kept
connection.

`request.ip_family` of an `http`, `graphite` or `jmx` collector MUST choose the
address family every request of the collector's trip — each attempt, each
redirect followed, each page — connects to the target over: `ip4` and `ip6`
MUST dial that family alone (Go's `tcp4` and `tcp6`), and a target with no
address of it, a name whose lookup for the family finds none or an address of
the other family written as the target, MUST fail with an error saying the
target has no address of that family and naming `request.ip_family`;
`prefer_ip4` and `prefer_ip6` MUST dial that family first and the other when
the first has no address or none of its addresses takes the connection,
giving the first family at most half of the time left under the request's
deadline, the probe's or its own timeout, so that a family whose address
never answers leaves the other its half within the same probe, though the
HTTP client dials with a context detached from the request's; left
out, the exporter MUST dial as Go does, both families. Any other value MUST be
refused at load, naming the collector, and the schemas MUST refuse it. It
MUST be overridable by the `ip_family` probe parameter, whose value MUST be
one of the four, any other, an empty one included, answered `400` before the
target is contacted, and part of the cache key, and MUST be settable by a
static target of either type in its `request` block, checked at load. The
family MUST be part of the pool's settings, so a connection made over one
family never carries a request that asked for the other. The exporter MUST
NOT apply it to a connection it does not make to the target: it MUST be
refused at load beside `request.unix_socket` and beside a `request.proxy_url`
other than `direct`, as a probe parameter or a static target's key of such a
collector, and a request with it that the environment's proxy would carry
MUST fail, saying so, before the proxy is asked anything; a proxy looks the
target's name up and chooses the family itself. A login's request MAY be made
over either family. A TLS file rotated on disk MUST be picked up
by the next request, with the previous pool's idle connections closed. Idle
connections MUST time out (90 seconds), a pool MUST keep at most 16 to one
host and port, and a pool unused for five minutes —
such as one a reload made obsolete — MUST be closed and dropped. Where the
system tells how many files the process may open, all pools together, the
connections `request.keep_connection` keeps and those of `grpc` among them,
MUST keep at most a quarter of that many idle connections and close the one
idle for the longest past it, whichever pool has it, so that idle connections
never keep the exporter from accepting a request to its own endpoints. A
connection whose request was given up while it was made MUST count as idle. A
connection a request uses MUST NOT be closed for it. A request that gets a
connection as it is closed for it MUST be sent on another.

The connections to targets of every request type together, in use, being made
and idle, MUST be at most half as many as the files the process may open,
where the system tells that, so that scrapes alone never fail the exporter
with `EMFILE`. What MUST be counted is sockets, not requests: one for an
HTTP/2 connection whatever its streams, one for a UDP or a raw socket, and two
for a connection being made to a name, for its lookup and the addresses tried
beside one another. A connection that finds no room MUST close idle ones, the
one idle for the longest first, MUST NOT close one in use, and else MUST wait
in line within the scrape's deadline and then fail, saying the limit. A
connection a scrape makes beside one it holds (`ftp`'s data connection,
`kafka`'s further brokers) MUST go before those of scrapes that hold none, and
MUST give up after 2 seconds, so that scrapes holding connections cannot wait
for one another indefinitely. A scrape that failed for this limit MUST NOT
count as a failure of its target (`failure_backoff`). The limits of a request
type and of a collector MUST hold within this one, and `--probe.max-concurrent`
(§ 42.13b) beside it: neither replaces the other.

A TLS
handshake with a target MUST be given up after 10 seconds, whatever is left
of the probe's deadline; a pool MAY be built with another limit, which the
tests do (§ 34) and the exporter MUST NOT. A response
body MUST be read to its end before it is closed where the exporter can, so
the connection returns to the pool. A `101 Switching Protocols` answer MUST
NOT have its body read: what follows it on the connection is the protocol
switched to, such as a WebSocket's frames, which may never end. Its body
MUST be empty, and its connection MUST be closed at once, kept for no
other request, so a probe of a WebSocket endpoint's handshake ends when the
handshake is answered. The `Connection` and `Upgrade` headers of a
collector's `request.headers` MUST be sent as written, so an `http`
collector can ask for the upgrade.

Every transport MUST send its requests through the proxy the environment names:
`HTTPS_PROXY` for `https` URLs, `HTTP_PROXY` for `http` ones, `NO_PROXY` for
the hosts, domains, addresses and CIDR ranges reached directly, and the
lower-case spellings, as Go's `golang.org/x/net/http/httpproxy` interprets
them; requests to localhost and loopback addresses MUST go direct. This MUST
apply to target requests and OTLP exports alike. The environment MUST be read
when a transport is built rather than once per process, so a test can set it.
An `http`, `graphite` or `jmx` collector MAY name its own proxy, `request.proxy_url`,
which MUST then carry every request of the collector — its retries, pages,
followed redirects and login included, `localhost` too — in place of the
environment's; `direct` MUST send them to their targets without a proxy,
whatever the environment names, and leaving the key out MUST leave the
environment's in force. `proxy_url` MUST be `http://`, `https://`,
`socks5://` or `socks5h://` with a host and an optional port from 1 to 65535,
and nothing else; a path, a query, a fragment, a placeholder, an unknown
scheme and userinfo MUST be refused when the configuration loads, the
refusal naming the URL by its scheme and host alone, never the credentials
or path written in it. Credentials for the proxy MUST come from
`request.proxy_basic_auth`, `username_file` and `password_file`, both
required, read at every request and sent as `Proxy-Authorization` or as the
SOCKS5 username and password; the files without a `proxy_url` to send them
to MUST be refused. A credential file that cannot be read, or is empty,
MUST fail the request at once, without its retries, as an unreadable
`basic_auth.password_file` does. The scheme MUST be taken in any case
(`HTTP://proxy:3128`), by the exporter and the schemas' pattern alike. The TLS connection to an `https://` proxy MUST be
verified against the system's roots, with the proxy's host as the server
name and no client certificate: the collector's `tls` block MUST apply to
the target alone, through the tunnel. So MUST an `https://` proxy the
environment names. What the proxy is asked to connect to, the address the
exporter checked or the name, is `request.proxy_resolve` (§ 26.1). The proxy and its credentials' files
MUST be part of the pool's settings, so collectors with different proxies or
credentials never share a connection. The proxy is configuration: no probe
parameter and no static target MAY set it. A `CONNECT` the proxy answers
other than `200` MUST fail as the proxy's refusal, naming the target and the
proxy's status (`the proxy refused the tunnel to api.example:443: 403
Forbidden`), the environment's proxy and a collector's alike.

An `http` collector MAY name a Unix domain socket, `request.unix_socket`,
over which every request of the collector — its retries, pages, followed
redirects and login included, whatever host each names — MUST then be sent in
place of a TCP connection to the URL's host, as `curl --unix-socket` sends
it. The URL's host MUST still be the `Host` header and, for an `https` URL,
the TLS server name, the handshake being made over the socket with the
collector's `tls` block; its path and query MUST be the request's as without
the socket. The host MUST NOT be looked up or dialed. No proxy, the
environment's included, MUST apply to such a collector. The socket MUST be
an absolute path; one of nothing but blanks, a relative one, one with a
placeholder or a control character, and one beside `proxy_url` or
`proxy_basic_auth` MUST be refused when the configuration loads, and
`""` MUST be the key left out, by the exporter and the schema alike. A path
longer than the `sun_path` of the system the exporter runs on holds, less
its closing NUL — 107 bytes on Linux, 103 on macOS and the BSDs — MUST be
refused when the configuration loads, by the exporter alone, with a message
giving the path's length and the limit; the schema MUST NOT bound the
length, which no one value would state for every system. The
socket MUST be part of the pool's settings, so collectors with different
sockets never share a connection, and none shares one with a collector
that dials TCP. The socket is configuration: no probe parameter, no static
target and no `defaults` block MAY set it, and its path MUST NOT be held to
`allowed_targets` and `denied_targets` (§ 26.1). A failure to reach it MUST
name its path in the exporter's log, and the path MUST be withheld from a
probe's caller (§ 25).

An `http` collector MAY speak FastCGI to its target, `request.fastcgi`, a
block of `document_root` and `params`, `{}` written with neither. Its every
request, its retries, pages and followed redirects, MUST then be sent as a
FastCGI responder's request (FastCGI 1.0, `FCGI_KEEP_CONN` unset) on a
connection of its own to the URL's host and port, 80 without one, or to
`unix_socket`, through the pool's dialer and so the target policy: the
parameters MUST be `GATEWAY_INTERFACE` `CGI/1.1`, `REQUEST_METHOD`,
`REQUEST_URI`, as the request writes it, `SCRIPT_NAME` and `DOCUMENT_URI` the URL's path decoded,
`SCRIPT_FILENAME` the path joined to `document_root`, its `..` resolved
first so that it MUST NOT leave it, the path alone without one, `DOCUMENT_ROOT`, `QUERY_STRING`, `SERVER_NAME`, `SERVER_PORT`,
`SERVER_ADDR`, `REMOTE_ADDR`, `CONTENT_LENGTH` with a body, `CONTENT_TYPE`
from its header, each header but `Content-Type`, `Content-Length` and
`Proxy` as `HTTP_` and its name in upper case with `_` for `-`, and each of
`params` in place of one of the same name, a length of 128 or more written
in four bytes; the body MUST be the request's stdin. The application's
stdout MUST be read as a CGI response: its `Status` header the status, 200
without one, a `Status` that is no HTTP status failing the request, its
other headers and body the answer's; the first 4 KiB of what it wrote to
stderr before its headers MUST be the answer's `X-Fastcgi-Stderr` header,
control characters as blanks. An answer that is no FastCGI record MUST fail
the request, saying so; an end of the connection before `FCGI_END_REQUEST`
and an end with a status other than complete MUST fail it. No proxy, the
environment's included, MUST apply; `request.fastcgi` beside `proxy_url`,
`proxy_basic_auth`, `login` or `tls`, a `document_root` that is not
absolute or holds a placeholder, and a parameter whose name is no CGI
variable's (letters, digits and `_`, not starting with a digit) or whose
value holds a placeholder or a control character MUST be refused when the
configuration loads, and a target that is not an `http://` URL, a bare
`host:port` being one, when it is checked; a redirect to an `https://` URL
MUST fail the request, never be followed over HTTPS. `request.fastcgi` MUST be part of the pool's settings, so a pool of
HTTP connections never carries a FastCGI request.

These settings replace the earlier `request.redirect_policy` string, which MUST
NOT be accepted any more. Because the configuration decoder rejects unknown
fields, a configuration still carrying it fails to load rather than silently
changing how a collector follows redirects.

### 42.15c What a followed redirect carries

A target that redirects chooses where the next request goes, so the exporter,
not the HTTP client's defaults, MUST decide what that request carries. The
rules apply to every followed redirect of an `http`, `graphite` or `jmx` collector's
request, whether `follow_redirects` is the collector's or was switched on by a
probe or a static target.

1. The *origin* of a URL is its scheme, its host and its port, a port left out
   being the scheme's own (80 for `http`, 443 for `https`). Hosts MUST be
   compared as the URLs write them, without case, and not in a canonical
   form: the verdict MUST be about the name the request is routed by. A host
   with a final dot and the same host without one MUST be two hosts, as a
   resolver takes them for; so MUST two spellings of one address, two zones
   of one IPv6 address, and a port written otherwise than the other URL
   writes it, the scheme's own port left out aside. A host the target policy
   refuses (§ 26.1) is no origin, and a redirect to one MUST NOT be followed:
   that is every host written with a character outside ASCII, whatever it
   converts to, so an internationalised name is trusted, and redirected to,
   in its `xn--` form alone. A redirect MUST be *trusted* when the URL it leads to
   has the origin of the request's first URL — the target with the
   collector's path and query applied — or when that URL's host matches an
   entry of the collector's `request.redirect_trusted_hosts`, and MUST NOT be
   trusted otherwise: a subdomain of the first host, the same host on another
   port and the same host over another scheme, the upgrade from `http` to
   `https` included, are other origins. Each
   redirect of a chain MUST be judged on its own, against the first URL and
   the list, whatever the redirects before it were: a chain that leaves the
   origin for a host that is not trusted and returns MUST carry everything
   again once it is back.
2. A trusted redirect MUST carry every header the first request carried: the
   collector's `request.headers`, the headers forwarded from the probe or set
   by a static target, and the credentials — `Authorization`, however it was
   made (`bearer_token`, `basic_auth`, their file forms, a forwarded or a
   static target's own), and `Cookie` — also where the HTTP client alone
   would have dropped them for another host. A credential in the userinfo of
   the target URL belongs to that URL: it MUST NOT be carried to a URL a
   redirect names with a host of its own, trusted or not, and is kept only
   across a redirect whose `Location` is a path. A user and password in the
   `Location` of a trusted redirect are left to the HTTP client, which sends
   them as basic auth only when the request carries no `Authorization`: the
   first request's own `Authorization` MUST be the one sent. A `Host` the first request
   set names a virtual host of the origin: it MUST NOT be sent with a
   redirect that leaves the origin, trusted or not, and on the origin is
   kept as the HTTP client keeps it, across a redirect whose `Location` has
   no scheme. The headers describing a body MUST be left out of a redirect
   that is sent without the body (rule 5).
3. A redirect that is not trusted MUST carry, of what the first request
   carried, only `Accept`, `Accept-Language` and `User-Agent`, with the
   values the first request had. Every other header MUST be withheld,
   whatever its name, and so MUST `Authorization`, `Cookie` and a `Host` the
   first request set. A user and password in the redirect's own `Location`
   MUST NOT be sent either, as an `Authorization` or otherwise, and MUST NOT
   remain in the URL a debug report shows. `Accept-Encoding` stays the
   transport's own (§ 20). The three headers go to every destination, so
   the documentation MUST say that no token belongs in them. The first URL's
   path and query are not carried to another host, a `Location` naming the
   whole URL, and need no rule here.
4. The exporter MUST NOT add a `Referer` to any redirected request, trusted
   or not. A `Referer` set in `request.headers` is a header of the
   collector's: sent on the first request and on trusted redirects, as
   written, and withheld from the others.
5. After a `301`, `302` or `303` a request whose method is not `GET` or
   `HEAD` MUST be sent on as a `GET` without its body, and such a redirect
   MUST be followed, trusted or not; except that after a `301` or `302` the
   form a `graphite` request posts for long expressions, which is a query that
   only reads, MUST be sent again as after a `307`, since the server would
   otherwise be asked for nothing. After a `307` or `308` the request is
   sent again with its method and its body: to a trusted destination the
   body MUST be sent again; a redirect that would send the body to a
   destination that is not trusted MUST be refused before anything is sent
   there, failing the request with an error that names the redirect's URL,
   its credentials withheld as a debug report withholds a URL's (§ 42.17),
   the host, and `request.redirect_trusted_hosts`, and MUST NOT be retried.
   This MUST hold however the body arose: `request.body`, a `body` probe
   parameter or a static target's, and the form a `graphite` request posts
   for long expressions. A redirect without a body MUST be followed, with
   rule 3's headers when it is not trusted, unless rule 5a refuses it.

   5a. The collector's TLS client certificate (`request.tls.cert_file` and
   `key_file`), or a static target's own, in the `tls` block that replaces
   the collector's for it (§ 42.14), is a credential that every TLS
   connection of the request presents. When the request has one, a redirect over `https` to a
   destination that is not trusted MUST be refused before any connection is
   made there, with an error that names the redirect's URL, redacted as in
   rule 5, the destination, the certificate and
   `request.redirect_trusted_hosts`, and MUST NOT be retried; rule 5's
   refusal, where both apply, is the one reported. A trusted redirect
   presents the certificate, and a redirect over `http` that is not trusted
   presents nothing and MUST be followed. `tls.ca_file`,
   `tls.insecure_skip_verify` and `tls.server_name` are no credentials and
   apply to every hop: with `server_name` set, every `https` host a redirect
   leads to is verified against that name.
6. `request.redirect_trusted_hosts` is a list of host names, globs of host
   names (`*.example.com`; `*` matches any run of characters, dots
   included, and `?` any one) and IP addresses, written as `allowed_targets` writes them (§ 26.1);
   `"*"` alone trusts every host. An entry MUST be matched against the host
   of the redirect's URL as it is written there (rule 1), without case, on
   any port and over any scheme `allowed_schemes` allows: a name or glob
   with a final dot MUST match only a host written with one, and one without
   only a host written without; an address entry MUST match a host
   written as that address, in any of its textual forms and with the same
   IPv6 zone or none, and nothing else; no entry, `"*"` included, MUST match
   a host written with a character outside ASCII.
   No name MUST be resolved to decide trust. At load the exporter MUST
   refuse an empty entry, a CIDR network, a host with a port, an entry with
   a character outside ASCII, as `allowed_targets` refuses it (§ 26.1), and
   anything else that is not a host name, a glob or an address, such as a URL or an
   IPv6 address with a final dot (`1.2.3.4.` is a name, matched as written), each
   with a message that says what to write instead and, for a network, does
   not propose a glob. It MUST also refuse a glob that holds no letter,
   hyphen or underscore: one of digits, dots and wildcards, such as `10.*`
   or `192.168.*.*`, which is matched against names and would trust
   `10.evil.example`, with a message that says so and that addresses are
   listed one by one; and wildcards alone in any spelling but `"*"` — `**`,
   `*.`, `[*]`, `*.*`, `?`. The JSON Schema MUST
   refuse the same, but for an address-like entry that is no address. The
   documentation MUST say that `*` matches dots, with `*example.com` and
   `api.example.*` as what not to write. The
   key MUST be accepted for `http`, `graphite` and `jmx` collectors, with or
   without `follow_redirects`, and refused for the other request types as
   any key of another type is. It MUST be the collector's alone: no `/probe`
   parameter MUST set or extend it — a probe naming `redirect_trusted_hosts`
   is handled as one naming a parameter the exporter does not know — and a
   static target's `request` block MUST refuse it. A changed list MUST be a
   changed collector for the response cache and for static targets
   (§ 42.13).
7. Whether a redirect is followed at all MUST remain decided by
   `allowed_schemes`, `allowed_targets`, `denied_targets` and the client's
   limit of ten redirects, before anything is sent to where it leads and
   before rule 5's refusal is considered.
8. A debug probe (§ 42.17) MUST list each redirected request with the
   headers it was sent, and under a redirect that is not trusted the names,
   never the values, of the headers withheld from it and the reason. When
   the answer whose status fails a probe, in the `http_status` stage, came
   from a host a redirect
   led to and from which headers were withheld, the error MUST say that the
   collector's headers and credentials were not sent to that host and name
   `request.redirect_trusted_hosts`; an answer from the target itself, from
   a trusted redirect, or from a host nothing was withheld from MUST be
   reported as before. A credential in the userinfo of the target URL, when
   the HTTP client made the first request's `Authorization` of it, MUST
   count as withheld from a redirect that is not trusted, and be named so in
   the debug report. Where such a redirect leads to the first URL's own host
   under another scheme or on another port, this error, the debug report's
   reason and the refusals of rules 5 and 5a MUST name both origins, each
   with its scheme and the port it writes, and not the host alone. A request that follows no redirect MUST NOT be made
   to do any of this work.
9. These rules MUST NOT change what a request that follows no redirect, or
   only redirects on its own origin, sends, but for the `Referer` of rule 4.
   The OTLP exporter's own requests (§ 42.1) MUST NOT follow redirects at
   all: Go would send `otlp.headers`, which carry the endpoint's API keys
   and tenant, and the body to wherever a redirect points, another host and
   plain `http://` included. A 3xx answer to an export MUST be handled as
   § 42.1 says. A retry MUST start again at the first
   URL with everything the first request carried.
