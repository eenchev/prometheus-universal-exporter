# Exporter Specification — Authentication

This is a part of the [exporter specification](SPECIFICATION-EXPORTER.md),
which lists its parts and keeps its section numbers.

---

## 42.4 PodMonitor/ServiceMonitor header and authentication propagation

The exporter MUST support a monitor-to-target propagation model for cases
where Prometheus authenticates the scrape of the exporter but the discovered
HTTP target requires the same credential. The model MUST be explicit and
collector-scoped:

1. A `ServiceMonitor` or `PodMonitor` MAY configure Secret-backed bearer or
   basic authentication for the scrape of the exporter using the Prometheus
   Operator `authorization` or `basicAuth` fields.
2. The exporter MUST NOT forward the incoming `Authorization` header unless
   the selected collector sets `request.forward_authorization: true`.
3. The exporter MUST forward a `header_<Header-Name>` endpoint parameter to the
   target only when the selected collector lists that header in
   `request.forward_headers`. An empty value MUST NOT be forwarded, as an
   empty `param_<name>` counts as not given. The chart value that produces
   those parameters is specified in
   [SPECIFICATION-CHART.md](SPECIFICATION-CHART.md) § 42.4.
4. The exporter MUST reject or ignore forwarding of transport and hop-by-hop
   headers, including `Host`, `Connection`, `Content-Length`, `Proxy-*`,
   `Transfer-Encoding`, `Trailer`, `Upgrade`, and `TE`, and MUST NOT forward
   `Accept-Encoding` (§ 20). `Authorization` MUST be controlled only by
   `request.forward_authorization`, not by the generic header allowlist. A
   `request.forward_headers` entry that names one of these headers, in any
   case and with blanks around it or not, or that is not a header name, MUST
   be refused at load, saying why it would never be forwarded, of an `http`,
   `graphite` and `grpc` collector alike; the forwarding and the check MUST
   go by one list of these headers.
5. Monitor header parameters MUST be documented as non-secret. Basic and
   bearer credentials MUST be supplied through Kubernetes Secret references,
   not URL parameters.

This follows the blackbox-exporter separation between monitor discovery
parameters and exporter-side request behavior: the monitor supplies the target
and module-like selection, while the collector configuration owns the target
HTTP request policy. The PodMonitor API does not provide an arbitrary header
map equivalent to Prometheus `http_config.http_headers`, so the
`header_<Header-Name>` parameter convention is the chart-compatible bridge.

The test suite MUST verify forwarding of an explicitly enabled Authorization
header, forwarding of allowlisted `header_*` values, and non-forwarding of
unallowlisted or transport headers.

## 42.5 Exporter endpoint Basic Authentication

The exporter MAY protect its own HTTP endpoints with opt-in Basic
Authentication configured independently of target collectors:

```yaml
web:
  basic_auth:
    enabled: true
    username: exporter
    password: change-me
```

`enabled` is the block's switch, and a `web.basic_auth` block that sets a
credential MUST say it, `true` or `false`: one that sets any other key
without `enabled` MUST be refused when the configuration loads, as § 42.1
says for `otlp`, since the credentials would protect nothing.

The username MAY instead be read from `username_file` and the password from
`password_file`, for a credential mounted from a Secret rather than written in
the configuration; exactly one of `username` and `username_file`, and one of
`password` and `password_file`, MUST be set. A file's content MUST be trimmed
of surrounding whitespace. A file that is missing, unreadable or empty when
the configuration loads MUST reject it. A username, written or read from
`username_file`, that holds a colon MUST reject the configuration when it
loads, naming the key, and MUST make every protected request fail with
`500`, logged, when a rotated file comes to hold one: a client's Basic
credential ends the username at the first colon (RFC 7617), so no client
could present it. A password MAY hold one. A file MUST be read again when its
size or modification time changes, so a rotated Secret takes effect without a
restart or reload; one that can no longer be read MUST make every protected
request fail with `500` rather than admit it, and MUST be logged as a
repeated failure is (§ 25.1): one error, the requests that fail after it at
debug level and at error level once per repeat interval, and the first
request that reads the file again logged as the recovery. It MUST NOT log a
line at error level for each request. The username and
password MUST both be compared in constant time whatever the first
comparison found, and the time taken MUST NOT depend on the length of either
the presented or the configured value: each MUST be compared as a digest of
fixed length, such as its SHA-256, with the digest of the configured value,
which MUST be made when the configuration loads or a credential file is read
again rather than for every request. Any other credential the exporter
checks on its own endpoints MUST be compared the same way.

When enabled, the exporter MUST require valid Basic Authentication for
`/probe`, the configured self-health metrics endpoint, the static targets
endpoint, the landing page at `/`, the collectors page at `/collectors` and,
when enabled, `/debug/run`, `/debug/decode`, `/debug/series`, `/debug/collector`,
`/debug/otlp` and `/debug/otlp-test`. The
`/health` and `/ready` endpoints SHOULD remain unauthenticated so Kubernetes
liveness and readiness probes can operate without credentials.

A browser sends the exporter's credential, once typed in, with every request
to the exporter, those a page of another site makes included, and a page of
another site can reach an exporter on the visitor's own network without
any. Every endpoint but `/health` and `/ready` MUST therefore answer `403`,
with a body saying why, to a request whose `Sec-Fetch-Site` is `cross-site`
or `same-site` (in any case), with Basic Authentication on or off, before
the credential is checked, a target contacted or a reload made. A request
whose `Sec-Fetch-Site` is `same-origin` or `none`, or that has none, as
Prometheus's scrapes and other clients that are not browsers do, MUST NOT
be refused for it. Nor MUST a top-level navigation, a `GET` whose
`Sec-Fetch-Mode` is `navigate` and whose `Sec-Fetch-Dest` is `document`, to
a page that only shows what the exporter has: the landing page,
`/collectors` without `target`, the self-metrics, the static targets without `debug`, and
their status page, so that a link on another page, as the Target
Allocator's to its replicas, opens them. Such a navigation to `/probe`,
`/collectors` with `target`, the paths under `/debug/`, a static target's debug scrape or `/-/reload`, and any other
request to those pages, MUST still be refused. `/-/reload` MUST keep taking
`POST` and `PUT` (§ 24.1a).
A browser sends `Sec-Fetch-Site` only to potentially trustworthy URLs
(`https`, `localhost`), so a request without one MUST be refused in the same
way when it carries an `Origin` that is neither the request's `Host` nor a
host its `X-Forwarded-Host` names, the names compared without letter case and
the ports always, a side without a port taken as having the `Origin`
scheme's default (80 for `http`, 443 for `https`), `null` included; a request with neither header
MUST NOT be refused for it. While Basic Authentication is off, every endpoint
but `/health` and `/ready` MUST also answer `403`, with a body saying why and
before a target is contacted or a reload made, to a request whose `Host` is
a DNS name (DNS rebinding) other than `localhost` or a name under it, a name
of one label, or a name under `svc`, `local`, `internal`, `lan`, `home`,
`home.arpa`, `intranet`, `corp` or `private`, unless `--web.allowed-hosts`
lists it, by name or by a `*.` glob; an IP address MUST always pass. With
Basic Authentication on, the `Host` MUST NOT be refused for it. In allocator mode, until the first bundle,
which carries `web.basic_auth`, is in force, every one of them MUST answer
`503` instead (§ 42.14e): what the credential protects MUST NOT
be served before the exporter knows whether one is required.

Exporter-side Basic Authentication MUST be mutually exclusive with the
Authorization bridge. Configuration validation MUST reject an enabled
`web.basic_auth` when any collector sets
`request.forward_authorization: true`. This prevents the same incoming
`Authorization` header from being interpreted both as credentials for the
exporter and as credentials to forward to a discovered target.

At process startup, this validation failure MUST be logged as an error and the
process MUST exit with a non-zero status before serving HTTP requests. During
configuration reload, an invalid conflicting configuration MUST be logged and
rejected while the last valid configuration remains active.

The test suite MUST verify unauthorized and authorized access to protected
endpoints, the `WWW-Authenticate` challenge, unauthenticated health/readiness
access, and rejection of the Basic Authentication/Authorization-bridge
combination.

## 42.6 Independent exporter authentication and target credentials

The chart's Secret volume of target credentials is in
[SPECIFICATION-CHART.md](SPECIFICATION-CHART.md) § 42.6.

The exporter MUST support a configuration-only non-bridge mode in which:

1. exporter-side Basic Authentication protects incoming `/probe`, metrics, and
   self-health scrapes;
2. `request.forward_authorization` is disabled; and
3. the exporter supplies the target's bearer token from
   `request.bearer_token_file` or basic credentials from
   the `username_file` and `password_file` of `request.basic_auth`.

The bearer token file MAY be populated by a projected or mounted Kubernetes
Secret. The exporter MUST trim surrounding whitespace, reject an unreadable
or empty token file, and send the resulting value only as:

```http
Authorization: Bearer <token>
```

For basic authentication, the exporter MUST support:

```yaml
request:
  basic_auth:
    username_file: /var/run/prometheus-universal-exporter/target-auth/username
    password_file: /var/run/prometheus-universal-exporter/target-auth/password
```

The exporter MUST trim the mounted username and password files and reject
missing or empty credentials. A username, of a collector's or a static
target's `basic_auth.username` or read from its `username_file`, MUST NOT hold a
colon, which ends the username in the Basic credential (RFC 7617), so that
the target would read a shorter username and a password starting with the
rest: one written in the configuration or the target file MUST be refused
at load, naming the key and not the value, and one read from a file MUST
fail the request before anything is sent, naming the file and not what it
holds. A password MAY hold one. The schemas MUST refuse a written one too.

Exporter credentials and target credentials MUST remain independent. The
incoming monitor's Basic Auth may authenticate the exporter, while the
exporter's configured bearer or basic credentials authenticate the underlying target. The
Authorization bridge MUST remain disabled in this mode, and configuration
validation MUST reject a collector that enables it alongside exporter Basic
Authentication.

Tests MUST cover bearer-token-file loading, basic-auth-file loading, whitespace
trimming, missing and empty files, independent exporter Basic Auth, and the
fact that the exporter Basic Auth credential is not forwarded to the target.

## 42.6a Logging in to a target

An `http` or `graphite` collector, and a static target of one, MAY set
`request.login`: a login made before the request, whose token MUST be sent
on it. A `grpc` collector MUST refuse it as a key of another type. Three
kinds MUST be supported, `steps` as § 42.6b says:

- `type: json` MUST post, with `Content-Type: application/json`, a JSON
  object of the members of `fields`, as written, and of `field_files`, each
  read from its file at every login and trimmed as a credential file is
  (§ 42.6), to `url`. `field_files` MUST hold one field at least, and a field
  MUST NOT be in both. The token MUST be read from exactly one of: `token`, a
  jq expression on the answer's JSON body with `$status` and `$headers` as in
  a rule, which MUST give text that is not empty; `token_header`, a header of
  the answer; `token_cookie`, a cookie the answer sets, the last of that name, which
  MUST be no token when it is empty or expired, and which MUST be sent
  back as that cookie in the `Cookie` header. `expires_in`, a jq expression,
  MAY give the token's lifetime in seconds, a number above 0 or text of one,
  or `null` when the answer does not say.
- `type: oauth2` MUST ask the token endpoint `url` for a token with the
  client credentials grant (RFC 6749 § 4.4): `client_secret_file` is
  required, and exactly one of `client_id` and `client_id_file`; the id and
  secret MUST be sent as a Basic credential, or as form parameters with
  `auth_style: params`; `scopes` as the `scope` parameter, and
  `endpoint_params` as further parameters, which MUST NOT name `grant_type`,
  `scope`, `client_id`, `client_secret` or `refresh_token`. The answer's
  `expires_in` is the token's lifetime.
- With `grant_type: refresh_token`, `type: oauth2` MUST ask for a token with
  the refresh token grant (RFC 6749 § 6) instead, sending the content of
  `refresh_token_file` as `refresh_token`; `refresh_token_file` is required,
  `client_secret_file` MAY be left out, for a public client, whose id MUST
  then be sent as a form parameter, and `auth_style: header` MUST be refused
  without it. A refresh token the answer gives MUST be sent at the next login
  to the same endpoint, at the same virtual host, in place of the file's
  while the file's content is unchanged, by every login that sends the same
  content there, whatever its collector and its other keys, and across a
  reload, and never written to `refresh_token_file`. With `keep_file`, an
  absolute path other than `refresh_token_file` that MUST be refused with the
  client credentials grant, it MUST be written there at once, as a `steps`
  login's keep file is written (below), under a digest of the endpoint, the
  virtual host and the file's token, and read before each login: a token
  there that this exporter neither read nor wrote last MUST be sent, and one
  that could not be written MUST be written at the next login. Of
  the tokens of several keep files, and of one kept in memory, the one
  answered last MUST be sent. A
  keep file that is there and cannot be read MUST NOT be replaced, and MUST
  NOT bring an earlier token back once it can be. Without
  `keep_file` it MUST be kept in memory only. Such
  logins MUST be made one at a time, so that no refresh token is sent twice; the login of a relative `url` at another target MUST
  send the file's until its own endpoint answers one. `refresh_token_file` MUST be
  refused without `grant_type: refresh_token`, and a `grant_type` other than
  `client_credentials`, the default, and `refresh_token` MUST be refused.
- `--login.authorize=<collector>` MUST get the refresh token of the
  collector's `oauth2` login of that grant, or of its `request.xoauth2`, with
  the authorization code grant (RFC 6749 § 4.1), and exit 0 once it is
  written to `refresh_token_file`, or `--login.token-file`, readable by its
  user alone, and 1 when it is not. It MUST print the URL of
  `--login.authorize-url`, its own query kept, with a random `state` and an
  `S256` PKCE challenge (RFC 7636), and take the answer at
  `--login.redirect-url`: over HTTP when that is a `http://` URL of a loopback
  address, port 0 being a free one, and in any case as the URL pasted into
  its standard input. An answer with another `state` MUST be passed over. The
  code MUST be exchanged at the login's `url` with the login's client,
  `auth_style`, `endpoint_params`, TLS settings, proxy and target policy. A
  file that cannot be written, a login without that grant and a relative
  `url` MUST be refused before the URL is printed, and no token, code or
  secret MUST be printed.
- `type: jwt` MUST sign a JSON Web Token with the private key of
  `signing_key_file`, which is required and read at every login as a
  credential file is: PEM, an RSA key signing RS256, an elliptic curve key
  of P-256 or P-384 signing ES256 or ES384, or an Ed25519 key signing
  EdDSA; or a Google service account's JSON key file, whose `private_key`
  signs and whose `client_email` and `private_key_id` are the issuer and
  the key's id unless `issuer` and `key_id` say their own. Its claims MUST
  be `iss`, the issuer, without which the login MUST fail; `aud`,
  `audience` or else the login's URL; `sub`, when `subject` is set;
  `scope`, the `scopes` joined by blanks, when there are any; `iat`, 30
  seconds before the login, and `exp`, `lifetime` after it, 5m unless set
  and at most 1h, and never more than an hour after `iat`; and each of `claims`, which MUST NOT name one of those.
  With `exchange: form`, the default, it MUST be posted to `url` as the
  `assertion` of a form with `grant_type`
  `urn:ietf:params:oauth:grant-type:jwt-bearer` (RFC 7523), and with
  `exchange: bearer` posted with no body and the JWT in `Authorization:
  Bearer`. The token MUST be read from the answer's JSON body by `token`,
  `.access_token` of a form exchange and `.token` of a bearer one unless
  set, and its lifetime by `expires_in`, `.expires_in` of a form exchange
  unless set. A failure MUST NOT hold the key or the JWT, a server's
  answer that says the JWT back included.

A key of another kind MUST be refused, and so MUST a login without `type`,
or, but for `steps`, without `url`, at load, naming the collector or the target and the key. A secret
MUST NOT be read from the configuration: it MUST be read from its file at
each login, so a rotated file is used by the next one. `--dry-run` MUST read
the login's secret files and the files of its own `tls` block, and those of
the collector's `tls` block or a static target's own, warning of one a
login or a request would fail on.

The token MUST be sent in `header`, `Authorization` when left out, after
`prefix`, `"Bearer "` in `Authorization` and nothing in another header when
left out; a token that begins with `Bearer `, in any case, MUST NOT be given
the prefix left out again. `header`'s name MUST read as a credential's, as the redaction of
§ 42.17 reads names, or be refused at load, so that whatever shows a
request's headers withholds the token. `token_cookie` MUST NOT be set with
`header` or `prefix`. A login sent in `Authorization` MUST be refused beside
the basic or bearer credential keys of the same collector or static target,
and a `request.headers` entry of the login's header MUST be refused. A
static target's `login` MUST replace the collector's, and the collector's
credential sent in the same header; a header the request carries in the
login's header — a static target's own credential or header, a probe's
forwarded `Authorization` or header — MUST be sent instead of the token, and
no login made for that request.

Where a login goes MUST be the configuration's alone. `url` MUST be an
absolute `http` or `https` URL of a scheme `allowed_schemes` allows, or a
path from the root (starting with `/`), with a query if need be, resolved
against the target's scheme, host and port alone: the target's path, query,
credentials and fragment MUST NOT play a part in where the login goes or in
which token is kept. A login whose `url` is a path MUST be sent with the
request's `Host` override, a collector's `request.headers` `Host` or a
static target's, the latter replacing the former, and one whose `url` is
absolute MUST NOT. A relative reference that does not start with `/`
(`login`, `../login`, `?x`) MUST be refused at load, and in the schema. It
MUST hold no credentials, fragment or placeholder, and a reference naming a
host without a scheme (`//host/...`) MUST be refused. The login request MUST be held to the
collector's `allowed_targets` and `denied_targets` (§ 26.1), and a login URL
they refuse MUST fail the trip as a failed login, not as a refused target. A
login MUST NOT follow a redirect. It MUST be made with `login.tls` when set,
and otherwise with the collector's `request.tls`, never with an
`insecure_skip_verify` a probe parameter or a static target sets for the
target.

A token MUST be kept, by the collector, the login block, the `tls` block the
login was made with (the login's own, a static target's or the
collector's), the URL the login was sent to and the `Host` it was sent with
(for a `steps` login, its first step's, and, when that is absolute and
another step's `url` a path, the target's scheme, host and port as well),
and sent on every request
until it is due to be fetched again: when a tenth of its life is left or 30 seconds, whichever is more,
but not before half of it has passed. Its lifetime is what the answer says,
else, for a token that is a JSON Web Token, its `exp` claim, read without
checking the signature, when it is after the login's start, else `ttl`, else until the target refuses it. Requests that need a token
while its login is made MUST wait for that one login, each within its own
deadline, and the login MUST NOT be cut short by the request that began it
going away or reaching its deadline: it MUST run within a bound of its own,
30 seconds, and a request that stops waiting MUST NOT fail it. A login that fails while the token kept has not expired MUST
leave that token in use, counted as a failure. While the token kept has not
expired, a request MUST wait for the login for 2 seconds at most, or half the
time it has left when that is less, and MUST then be sent with that token, the
login going on. A target that answers `401`,
or, with `relogin_on`, one of the statuses it lists in its place, each
`4xx` and anything else refused at load, to a request that carried the token — the last request of a followed
redirect, which MUST NOT be taken for a refusal of the token when a hop to
another origin left it behind — MUST have the token it was sent dropped, unless a newer one replaced it
meanwhile, and the request MUST be sent once more with the token of a new
login, whatever its method; that request MUST NOT be one of
`retry.attempts`, and MUST be made within the trip's deadline. A token over 64 KiB, and kept values over 64 KiB
together, MUST fail the login. At most 1000
tokens MUST be kept, and one more for each static target, the one used longest ago dropped first, and a reload
MUST drop the tokens of a login it changes or removes, or whose `tls` block
it changes.

A login that fails MUST fail the trip in the `login` stage, saying where it
went, with its query's values masked, and why: for an answer that is not
`2xx`, its status and the start of its body, at most 256 bytes, with what
reads as a credential masked (§ 42.17) and, for a `json` or a `steps` login,
with every secret the login read from a file, and every value a step read
or the login kept, of four bytes or more, masked wherever the body holds
it, as it is, or as a form, a URL, JSON or HTML writes it, whatever name the body
gives it, a secret that holds another masked whole; a value `fields` or `values` writes MUST stay. For `oauth2` it
MUST say the error code and
description RFC 6749 has the server send. The start of the body, the error
code and the description MUST be in the log, and with `web.ui.debug: full` in
a debug probe's report and on the status page, alone: the `502` a probe is
answered MUST say the status, for `oauth2` the error code only when it is
one RFC 6749 § 5.2 registers (`invalid_request`, `invalid_client`,
`invalid_grant`, `unauthorized_client`, `unsupported_grant_type`,
`invalid_scope`) and otherwise that the code is not one it registers, and
that what the server said is in the exporter's log, and MUST NOT hold any of
the body or the description. What the OAuth library says of an answer it
could not read as a token MUST be answered as that it could not be, the
library's words in the log alone; a connection that failed and an answer
without `access_token` MUST be answered as logged. A failure the login
cache hands to every request waiting for one login, or that the
collector's target policy refused, MUST be answered to each request's
caller as it would be alone. What the login sent MUST NOT be
shown anywhere: not its body, a file's content or the token. An error of a
`token` or `expires_in` expression MUST say the kind of value it gave and
never the value. A debug report MUST list a login request, marked as one,
with its headers redacted as every request's are and without its body. A
debug run (§ 42.17) MUST use the token kept and keep the one its login
gives, the collector's, but its logins MUST NOT be counted in
`http_exporter_logins_total` or `http_exporter_login_failures_total`, unless
a request that is no debug run's waited for the same login. A
static target's `login` MUST be part of its cache key, and the Collectors page
MUST refuse a collector written on it that sets `login`.

## 42.6b A login of several steps

`type: steps` MUST make the requests of `steps`, at least one and at most
16, in order, sharing one cookie jar of the login's own, each reading
values from its answer, and send the value `token` names as the token.

- **A step.** `url` MUST be held as a login's `url` is (§ 42.6a), the
  `Host` override sent with a step whose `url` is a path; it MUST hold no
  placeholder. `method` MUST be `GET`, `POST`, `PUT` or `PATCH`, `GET` when
  left out and `POST` with a body; a body with `GET` MUST be refused.
  `query` MUST be added to the URL's query, a parameter of it replacing
  one of the same name; `headers` sent, but `Host`,
  `Content-Type`, `Content-Length`, `Transfer-Encoding`, `Connection`,
  `Cookie`, `Accept-Encoding`, and `Authorization` beside
  `oauth1`, refused; `form` sent as `application/x-www-form-urlencoded` and
  `json` as a JSON object of text, not both. A step MUST succeed on a `2xx`
  answer, or, with `status`, on one it lists; it MUST NOT follow a
  redirect, and one not listed, whether `status` is set or not, MUST fail
  the login saying to list it. Each run of `steps` or `refresh_steps` MUST
  start with an empty cookie jar.
- **Values.** What a step sends MAY hold `{{login.<name>}}`: a value of
  `values`, as written, of `secret_files`, read from its file at each
  login, or read by a step before it; any other MUST be refused at load,
  naming the step and the key. A name MUST be letters, digits and `_`, not
  first a digit, given once. `extract` MUST read each value from exactly
  one of: `regex`, its first group or its whole match, on the body; `json`,
  a jq expression on the body, giving text or a number; `form`, a field of
  the body read as a form; `header`; `cookie`, whose `Max-Age` or `Expires`
  is the value's expiry, one the answer deletes, with `Max-Age` below 0 or
  an `Expires` past, not read. A value not found or empty MUST fail the login,
  naming the step and the value and never what the answer holds. The last
  step MUST read something, and `token` MUST name a value a step reads.
- **OAuth 1.0a.** `oauth1` MUST sign the step with HMAC-SHA1 as RFC 5849
  § 3.4 says, over the method, the URL, the query and a `form` body, with a
  fresh nonce and the time, in `Authorization`; `consumer_key` and
  `consumer_secret` are required, and `token` and `token_secret` go
  together.
- **Lifetime.** The token's lifetime MUST be, of the first that says one,
  the value `expires_in` names, in seconds, or `expires_at`, a time in
  seconds or milliseconds since 1970, RFC 3339 or an HTTP date, not both,
  an `expires_at` not after the login's start failing the login;
  the token's cookie's expiry; its JWT `exp`; `ttl`. A `form` value MUST be
  read among the pairs of the body Go reads, a pair it refuses, with a
  semicolon, not failing the step.
- **Refresh.** `keep` MUST name values of `steps`, each with a duration, 0
  for none, and MUST go with `refresh_steps`, which MAY send them and the
  given values, and MUST read `token`, and `expires_in` or `expires_at`
  when set; they MAY read a value kept anew, which no other given value
  may be. When a token is due, `refresh_steps` MUST be made while
  every value kept lasts — its `keep` duration from the login that read it,
  shortened by its cookie's or JWT's expiry — and the whole `steps` when one
  has expired or the refresh fails, which MUST be logged as a warning. A
  value `refresh_steps` read anew MUST replace the one kept; one they sent
  and did not read MUST keep its expiry. `keep` naming the token MUST be
  refused.
- **The keep file.** `keep_file`, an absolute path, MUST be written after
  each login with the token, its expiry and the values kept, under a
  digest of the login's key, whole, beside itself and renamed over,
  readable by the exporter's user alone, keeping the other logins it holds
  but those of which nothing would be used, their token and every value
  kept expired.
  A login MUST read it first, each time, and send a token it holds that is
  not the last one this exporter's logins gave while it lasts past its
  refresh margin, counted as no login; the values kept it holds MUST be
  used for `refresh_steps` when another exporter wrote them, the token not
  this one's last, or when this one keeps none, and this one's kept
  otherwise, so that a write that failed leaves no older values used. A file that cannot be written
  MUST leave the login made, logged as a warning, and `--dry-run` MUST warn
  of a directory that is not there. A value `refresh_steps` read anew MUST be
  kept and written even when a later one of them fails. Where the file system
  has locks, exporters that share the file MUST make a login of one digest,
  and write the file, one at a time, by a lock beside it that is gone once
  released and that a killed exporter leaves free; without locks they MUST
  log in as though alone. A write that waits more than 5 seconds for that lock
  MUST leave the file as it is, as one that cannot be written. A shutdown MUST wait for the logins that write a
  keep file within `--web.shutdown-timeout`, MUST start none after them, and
  MUST log a warning when some are left. All of it holds for an `oauth2`
  login's and `request.xoauth2`'s keep file too.
- **Counted, traced and shown.** A login of `refresh_steps` MUST be
  counted in `http_exporter_login_refreshes_total` besides
  `http_exporter_logins_total`, but for a debug run's. Each step MUST be
  a login request in a debug report and a span of the trip's trace.
  `--dry-run` MUST show the steps with what they send masked as a json
  login's `fields` are, and an OAuth 1.0a secret written in them withheld.
  The states of a login MUST be dropped as its tokens are (§ 42.6a), and at
  most 1000 kept.

## 42.6d Signed requests

An `http` collector MAY sign its requests, with `request.signature` or with
`request.aws_sigv4`, and not with both. Every request of a trip MUST be
signed, a retry and each page of a paginated answer its own, last, over the
request as it is sent; a request that cannot be signed MUST NOT be sent,
and its failure MUST NOT hold the secret.

- `request.signature` MUST sign with an HMAC, `algorithm` `hmac-sha256`
  unless set to `hmac-sha1`, `hmac-sha384` or `hmac-sha512`, of the secret
  of `secret_file`, read at each request as a credential file is and
  written as `secret_encoding` says, `text` unless `base64` or `hex`, over
  `payload`: its text with `{{method}}`, `{{path}}`, the path as the URL
  writes it, `{{query}}`, the query as the URL writes it, `{{body}}`,
  `{{host}}`, `{{url}}` and `{{header:Name}}`, the request's header of that
  name or nothing, each as it is sent. The signature, written as `encoding`
  says, `hex` unless `base64` or `base64url`, MUST be set in `header` after
  `prefix`, or added to the query as `query_param` after every other
  parameter, so that `{{query}}` is the query without it. A signature in the
  query MUST be escaped as a parameter's value is. `secret_file` and
  `payload` are required, and exactly one of `header` and `query_param`; a
  payload with another `{{`, a `prefix` beside `query_param`, and a
  signature sent in `Authorization` beside a credential or a login sent
  there MUST be refused at load.
- `request.aws_sigv4` MUST sign with AWS Signature Version 4 for `service`,
  which is required, and `region`, the AWS SDK's own configuration's when
  left out, over the request's method, path, query, headers and body, with
  the static access key of `access_key_id_file` and
  `secret_access_key_file`, and the session token of `session_token_file`,
  when they are set, both or neither, and otherwise the credentials the AWS
  SDK's default chain finds. It MUST be refused at load beside
  `basic_auth`, `bearer_token`, `forward_authorization`, a login sent in
  `Authorization`, and `Authorization`, `X-Amz-Date` or
  `X-Amz-Security-Token` among `request.headers`. It MUST be in the builds
  that have the `s3file` request type and no other, linking no module that
  type does not, and a build without it MUST refuse the key at load, saying
  which type brings it.

## 42.6c Secret stores

`secret_stores` lists stores a credential MAY be read from in place of a
file. An entry MUST have a `name`, unique, of letters, digits, hyphens and
underscores, and a `type`: `vault`, `gcp` or `aws`.

Each type MUST be one registration in the source: its name, the keys of an
entry it takes, its rules, its constructor and the schema's description of
its keys. The references, the cache, the use of a secret past its time, the
counts and the checks of a configuration MUST be the same for every type,
and a further type MUST need none of them changed. An entry that sets a key
its type does not take MUST be refused at load, naming the key and the
type, and the values of `type` in the schema and in a refusal MUST be the
types registered.

- A key that names a credential file, of a collector and of a static
  target, MUST take a reference, `secret://<store>/<path>[?version=<v>][#<field>]`,
  or `?stage=<label>` in place of `?version=` for an `aws` store,
  wherever the file is read as a credential at a scrape, and the credential
  MUST then be read from the store, trimmed as a file's content is. At
  load MUST be refused, naming the key: a reference in a key whose file is
  opened as a file (`ca_file`, `cert_file`, `key_file`, `kubelet_ca_file`,
  `private_key_file`, `known_hosts_file`, `protoset_file`, `proto_files`,
  `statement_file`, `keep_file`) or in a key that names no file; one not
  written as a reference is; one that names no store of the configuration;
  one to a `vault` store without a field; one with a `?stage=` to a store
  of a type other than `aws`; one to an `aws` store with a `?version=` of
  fewer than 32 or more than 64 characters, which is no version id; and one in `web.basic_auth` or in
  a key a store itself is reached with. A static target file MUST be held
  to the stores of the configuration it is checked against.
- A secret read MUST be kept in memory, by store, path and version or stage, and
  MUST NOT be written to disk. A read within `cache_ttl` of it, 5m unless
  set, MUST NOT ask the store, whatever field it reads. Past it the store
  MUST be asked; when that fails, the secret kept MUST be used until it is
  `max_stale`, 1h unless set, past its `cache_ttl`, the first such failure
  logged at warn and each such read counted, and otherwise the read MUST
  fail, naming the reference and what the store said, never a secret. A
  read that has a kept secret it may still use MUST NOT wait longer than 1
  second for the store, nor at all once the store has been that slow and
  until it answers or fails sooner; it MUST then use the secret kept,
  counted as such a read, while the request goes on. Reads of a secret at
  the same time MUST share one request. A
  store that failed for a secret MUST NOT be asked for it again within 5
  seconds. A request to a store MUST be bounded by `timeout`, 5s unless
  set and at most 1m. Every secret the
  configuration in force reads MUST be kept; past 1,024 of a store,
  or 16 MiB of them, those past `max_stale` that nothing reads any more MUST
  be dropped.
- A reload MUST keep a store whose entry it left as it was, with what it
  has read, and start one it changed anew.
- `vault` MUST read `GET <address>/v1/<path>`, with `?version=` when the
  reference has one, sending the token and `namespace` when set, and take
  the fields under `data.data` when `data.metadata` is beside them (KV
  version 2) and under `data` otherwise. A version whose metadata Vault
  answers without data, with `404` too, MUST fail the read as deleted, or
  destroyed. `auth.method` MUST be `token`, the
  token of `auth.token_file` read at each request or of `VAULT_TOKEN`;
  `kubernetes`, a login at `auth/<mount>/login` with `auth.role` and the
  token of `auth.jwt_file`, the pod's service account token unless set; or
  `approle`, with `auth.role_id` and the secret id of
  `auth.secret_id_file` or of `VAULT_SECRET_ID`. A token a login gave MUST
  be kept until nine tenths of its lease have passed, and a `403` to it
  MUST be answered by logging in again, once. The files of `tls` MUST NOT
  be opened when the configuration loads, which a target allocator does
  without them, but when the store is first asked. A key of another method, and
  of another type, MUST be refused at load.
- `gcp` MUST read the version `latest`, or the reference's, of the secret
  in `project` over Secret Manager's REST API, and take its payload as the
  secret's text. The access token MUST be the metadata server's, or, with
  `credentials_file` or `GOOGLE_APPLICATION_CREDENTIALS`, the one a JWT
  signed with the service account's key is exchanged for, kept until a
  minute before it expires.
- `aws` MUST call Secrets Manager's `GetSecretValue` for the secret the
  reference names, its `?stage=` sent as `VersionStage` and its
  `?version=` as `VersionId`, whatever either looks like, signed with the credentials the AWS SDK's default
  chain finds, and take its `SecretString`, or the bytes of its
  `SecretBinary`, as the secret's text. Without an `endpoint` it MUST ask
  under the domain of the region's AWS partition, such as `amazonaws.eu`
  for `eusc-de-east-1`. It MUST add no module to the
  binary, MUST be in the builds that have the `s3file` request type, and
  MUST be refused at load by any other.
- A field of a secret of text MUST be a member of the JSON object the text
  is; text, a number and a boolean MUST be read as their text, and a field
  the secret has not, or that is none of those, MUST fail the read.
- `--dry-run` MUST read the references as it reads credential files.

## 42.9 OTLP TLS configuration

The OTLP configuration MUST support HTTPS endpoints with optional custom
trust and client credentials:

```yaml
otlp:
  enabled: true
  endpoint: https://otel-collector.example/v1/metrics
  tls:
    ca_file: /etc/prometheus/tls/ca.crt
    cert_file: /etc/prometheus/tls/client.crt
    key_file: /etc/prometheus/tls/client.key
    insecure_skip_verify: false
```

`ca_file` MUST extend the system trust roots, while `cert_file` and `key_file`
MUST configure an optional client certificate for mutual TLS. Setting
`insecure_skip_verify: true` MUST disable server certificate verification only
when explicitly requested, and it MUST be the only key that does: the `otlp`
block MUST NOT have an `insecure_skip_verify` of its own beside `tls`. The exporter MUST retain TLS 1.2 or newer and MUST
not log certificate contents or credentials. The OTLP HTTP client MUST use the
same configured timeout and best-effort failure behavior as other OTLP exports.
`tls.server_name`, here and on a collector's request, MUST set the name the
server's certificate is checked against and sent as SNI.
