### What changed for you

- The Collectors page no longer says *Static targets of …, the collector
  chosen.*
- A debug run of an `mqtt` collector with `keep_connection` makes a connection
  of its own instead of using the kept one.

### New

- **Persistent connections.** `amqp`, `gnmi`, `kafka`, `ldap`, `mongodb`,
  `nats`, `opcua` and `redis` collectors can keep their connection, logged in,
  between scrapes: `keep_connection: true`, off by default, with
  `idle_timeout`, as `mqtt` has. One the server closed is replaced within the
  same scrape ([Kept connections](docs/REQUESTS-CONNECTIONS.md#kept-connections)).
  `connections.max_per_target` and `connections.max_idle_per_target`, `sql`'s
  keys, bound how many are open to a target and how many stay open.
- `http_exporter_<type>_connections` and `http_exporter_<type>_connects_total`
  count them for each type (`kafka` has the first), and
  `http_exporter_<type>_limit_waits_total` and
  `http_exporter_<type>_limit_failures_total` the scrapes that waited or
  failed at `max_per_target`, on the types' dashboards.
- On the Collectors page, a static target's debug run has a switch to use or
  reuse a persistent connection, off by default. The result says whether the run
  reused it, made it, or left it alone.

### Fixed

- With `enable_http2`, scrapes no longer keep failing on a connection the
  target dropped without a word: it is pinged, and replaced.
- An `sshfile` or `sshexec` scrape that met a connection the host had reset
  connects again, and one that follows a host gone silent no longer waits on
  the dead connection.
- On Linux, `http`, `grpc`, `sql`, `sshfile`, `sshexec` and `mqtt` give
  up a connection that vanished after 3 seconds instead of at the scrape's
  deadline.
