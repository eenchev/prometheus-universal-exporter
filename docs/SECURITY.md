# Security

This page tells how the exporter and the target allocator protect their
endpoints, the targets' credentials and the machine they run on. Each part
links the page that has the details.

Whoever can reach `/probe` chooses a target, and the exporter sends a request
there with the collector's credentials and answers with what it read. Protect
the exporter as you protect the networks and the credentials that its
collectors can reach.

## Default: no sign-in, all interfaces

By default the exporter listens on `:8080` (`--web.listen-address`), on all
interfaces, without a credential. That is right for a pod that only
Prometheus can reach. Anywhere else:

- Turn on the exporter's own Basic Auth, `web.basic_auth`, with the password
  in a file (`password_file`). See [Authentication](AUTHENTICATION.md) and
  the chart's [Exporter authentication](../charts/prometheus-universal-exporter/README.md#exporter-authentication).
- Restrict where each collector may go, with `allowed_targets` and
  `denied_targets` (below).

The exporter serves plain HTTP only. For TLS, put an ingress or a reverse
proxy in front of it.

The Helm chart does not render an Ingress or a `NodePort` or `LoadBalancer`
Service while the exporter has no Basic Auth, unless
`exposure.allowWithoutWebAuth` says that callers are authenticated another
way. See [Exposing the exporter](../charts/prometheus-universal-exporter/README.md#exposing-the-exporter).

## The exporter's Basic Auth

- The exporter compares SHA-256 digests of the username and the password in
  constant time. The time of a comparison thus does not tell the length of
  the configured password.
- The username and the password can be read from files. A changed file, such
  as a rotated Kubernetes Secret, takes effect without a restart. A file that
  can no longer be read fails the request with `500`; the old credential is
  not used.
- `/health` and `/ready` need no credential, for Kubernetes probes.

The [target allocator](ALLOCATOR.md) takes a bearer token instead
(`--web.token-file`), also read again when it changes. Its status page takes
the same token as the password of Basic auth, for a browser.

## Restricting targets

`allowed_targets` and `denied_targets` bound where a collector's requests may
go: host names, globs, addresses and networks. Every address that a target
resolves to must be allowed. A redirect is checked as the target is.

Even with neither list set, the network collectors refuse the cloud metadata
services, such as `169.254.169.254` and `metadata.google.internal`. These
hand out the credentials of the machine, the task or the pod to whoever can
name them as a target. A collector that must reach one lists its address in
`allowed_targets`. UDP collectors also refuse broadcast and multicast
addresses.

See [Restricting targets](REQUESTS-CONNECTIONS.md#restricting-targets).

## Requests from other sites

A browser sends the exporter's Basic Auth credential with every request to
the exporter, also when a page of another site makes the request. Every
endpoint except `/health` and `/ready` therefore refuses, with `403`, a
request that the browser marks as cross-site or same-site
(`Sec-Fetch-Site`). A click on a link from another page can only open the
pages that show, such as the landing page and the status page. It cannot
start a probe, a debug run or a reload.

Prometheus, curl and other clients that are not browsers send no
`Sec-Fetch-Site`, so scrapes are not affected. See
[Requests from other sites](AUTHENTICATION.md#requests-from-other-sites).

Over plain HTTP, to an address that is not `localhost`, a browser sends no
`Sec-Fetch-Site`. There a request whose `Origin` is not the exporter's own,
such as a form posted from another site, is refused instead. A `GET` that
another page makes without a script, such as an image, carries neither
header and is answered: the page reads nothing back, but the probe it names
is made. Serve the exporter to browsers over `https`, and give collectors
that hold credentials `allowed_targets`. See
[Over plain HTTP](AUTHENTICATION.md#over-plain-http).

Without Basic Auth, a page of another site can also reach the exporter by
DNS rebinding, pointing its own name at the exporter's address. So every
endpoint except `/health` and `/ready` then refuses a request whose `Host`
is a name that an attacker could answer for. IP addresses, `localhost`, names
of one label and names under `svc`, `local`, `internal` and the other
private suffixes are always answered; list any other name with
`--web.allowed-hosts`. The Target Allocator does the same without a token.
See [DNS rebinding](AUTHENTICATION.md#dns-rebinding).

The pages send `Content-Security-Policy` (only their own inline script and
style, images only as `data:` URLs carried in the page, which the logo and
the dropdowns' arrow are, requests only to the exporter, forms sent only to
the exporter),
`X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`,
`Referrer-Policy: no-referrer` and `Cache-Control: no-store`. Another site
cannot frame them, and a link to the documentation does not tell it the
exporter's address.

## Debugging

`web.ui.debug` is off by default.

- **`edit`** runs a collector on a response that the visitor pastes. Nothing
  is fetched, no target is contacted, no file is read and no Python runs.
- **`full`** also fetches a target through a configured collector, with its
  target policy and its credentials, and shows what the target answered.
  Turn it on while you fix a collector, not permanently.
- **`web.ui.debug: dangerous`** lets the page run Python, read the server's
  files and make its own requests. Whoever can open the page can then run
  code on the server. Use it only on your own machine. The exporter warns at
  startup and every page says that the mode is on. A reload never turns it
  on: only an exporter that starts with it has it.

`web.ui.enabled: false` takes the web pages away altogether, and debugging
with them, and `web.ui.debug_until` ends debugging at a time. Both apply on a
[reload](ENDPOINTS.md#switching-the-pages-on-and-off), so an exporter in
production can run without pages and have them for as long as someone needs
them. Whoever can change the configuration can switch them on.

`${NAME}` references in a collector written on the page are never expanded,
at any level. See [Debugging collectors](AUTHENTICATION.md#debugging-collectors)
and [Dangerous debug mode](DEBUGGING.md#dangerous-debug-mode).

## Secrets

- Credentials can come from files, which are read at each request, from a
  Kubernetes Secret through the chart, or from a secret store (HashiCorp
  Vault, Google Cloud Secret Manager, AWS Secrets Manager). See
  [Authentication](AUTHENTICATION.md#secret-stores).
- The logs, the status page, errors and the Collectors page show a credential in
  a URL, a query parameter or a header as `<redacted>`, and a URL's user and
  password as `redacted:redacted`. See [Logging](LOGGING.md) and
  [Endpoints](ENDPOINTS.md).
- The Collectors page shows a collector's YAML with every credential, every path
  of a `*_file` key and a URL's userinfo withheld.
- A credential with a control character, such as the line break at the end
  of an environment variable, is refused at startup. The error names the key,
  never the value.

## Transforms and Python

- The `jq` transform cannot read the environment, a file, a module or an
  extra input: `$ENV` and `env` are empty.
- Python scripts run in long-lived workers, one collector for each worker.
  The workers start with only `PATH`, `LD_LIBRARY_PATH`, `TZ`, `LANG`,
  `LANGUAGE`, `LC_*`, `MALLOC_ARENA_MAX` and, on Windows, `SYSTEMROOT`, so a
  script cannot read the secrets in the exporter's environment.
- A sandbox in the interpreter refuses files (except time zone data),
  sockets and threads. It stops a script that does this by mistake. It does
  not stop a script written to escape: treat collector configuration as you
  treat the exporter's code, and rely on the container for isolation.
- `limits.script_timeout` and `limits.max_script_memory` bound each script.
  The image has no pip, and no library is installed during a scrape.

See [Python](PYTHON.md).

## Request types that reach further

- `sshfile` and `sshexec` always verify the host's key against
  `known_hosts_file`. There is no way to skip the check. `sshexec` runs one
  fixed command from the configuration. See [Files over SSH](SSHFILE.md#host-keys)
  and [Commands over SSH](SSHEXEC.md).
- `sql` runs each statement read-only where the database can do that. See
  [Databases over SQL](SQL.md). The `vertica` driver answers the server's
  file-transfer requests; see its [limitations](SQL.md#limitations).

## Input limits

- A target's answer is at most `max_response_bytes` (default 10 MiB), after
  decompression. An answer whose `Content-Length` is over the limit is
  refused before it is read. The headers are at most 1 MiB. See
  [Compression and the response size](REQUESTS.md#compression-and-the-response-size).
- `limits.max_output_bytes`, the metric limits and the probe's deadline
  bound what a collector makes of an answer. See [Running the exporter](RUNNING.md).
- The cached results of all collectors together take at most a quarter of the
  memory limit, however many targets are probed and however long `cache.ttl`
  is. See [The cache's memory](RUNNING.md#the-caches-memory).

## The container and the chart

- The image runs as user and group 65532, not root.
- The chart sets a read-only root file system, drops all Linux capabilities
  and disables privilege escalation.
- The pod has no Kubernetes API permissions and no service account token,
  except what `kubernetesAccess` grants to `kubernetes` collectors. It never
  grants access to Secrets.

See the chart's [Security](../charts/prometheus-universal-exporter/README.md#security).

## Checks in CI

- The `govulncheck` workflow checks the exporter, its tools and their
  dependencies for known vulnerabilities on each push and pull request, and
  every Monday.
- Grype scans the whole image, its Debian and Python packages too, in CI, in
  the release and every Monday. A critical vulnerability with a fix
  available fails the release and the weekly scan; high ones and unfixed
  critical ones are reported for review
  ([Vulnerability scanning of the image](RELEASING.md#vulnerability-scanning-of-the-image)).
- The parsers of the configuration, the decoders and many wire protocols
  (DNS, Redis, IPMI, SIP, BSON, Kafka records, OPC UA, BACnet and others)
  have fuzz tests.
- Tests cover the Basic Auth, the cross-site checks, the target policy, the
  redaction, the debug levels and the Python workers' environment.
