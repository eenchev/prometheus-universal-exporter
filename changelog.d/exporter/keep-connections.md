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
- `http_exporter_<type>_connections` and `http_exporter_<type>_connects_total`
  count them for each type (`kafka` has the first), on the types' dashboards.
- On the Collectors page, a static target's debug run has a switch to reuse
  the persistent connection, off by default. The result says whether the run
  reused it, made it, or left it alone.
