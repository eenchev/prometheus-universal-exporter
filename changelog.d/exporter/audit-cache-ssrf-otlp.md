### What changed for you

- `~last_success`, `$last_success` and a Python script's
  [`state`](docs/PYTHON.md#state-between-runs) are kept for each forwarded
  `Authorization` and other forwarded header apart. A probe whose forwarded
  token is changed starts from the fallback and an empty state; a static
  target keeps both.
- The cloud metadata services' other addresses are refused too, unless
  `allowed_targets` lists them
  ([Restricting targets](docs/REQUESTS-CONNECTIONS.md#restricting-targets)):
  `fd20:ce::254` (GCP), `fd00:c1::a9fe:a9fe` (Oracle Cloud),
  `fe80::a9fe:a9fe` (OpenStack, Hetzner), `169.254.42.42` and `fd00:42::42`
  (Scaleway).

### Fixed

- Tenants that probe one collector and target with credentials or tenant
  headers of their own no longer share a script's `state`, nor the start of a
  `~last_success` window, which made one tenant's scrape skip what another's
  had just asked for.
- An OTLP endpoint that answers `Retry-After` with a date centuries ahead no
  longer stops the export, and the exporter's exit, for good; seconds past what
  can be counted are no longer read as none.
- An OTLP export that took its whole time to build has a limit on its request
  again; an endpoint that never answered could hold it, and the exit, forever.
- An older data point exported after a newer one, such as a cached answer's, is
  no longer taken for a counter's reset, nor sent with a start after its own
  time; and a summary without a `_count` starts again when its `_sum` falls.
