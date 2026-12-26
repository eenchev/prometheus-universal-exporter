### What changed for you

- The exporter now has at most as many connections to targets open at once as
  half of the files it may open (`ulimit -n`), of every request type together.
  At the limit it closes idle connections, then has a scrape wait within its
  deadline, and a scrape that gets none fails, saying so. An exporter that
  needs more connections at once than that needs a higher `ulimit -n`
  ([The most connections at once](docs/REQUESTS-CONNECTIONS.md#the-most-connections-at-once)).

### New

- Self-metrics and two dashboard panels for the connections to targets:
  `http_exporter_connections_open`, `http_exporter_connections_max`,
  `http_exporter_connections_waiting` and
  `http_exporter_connection_wait_failures_total`
  ([Queues](docs/SELF-METRICS.md#queues)).
- Measured advice for `--probe.max-concurrent` and `--python.max-workers`: what
  answers of each size take, and how to choose both for a memory limit
  ([Limiting concurrent probes](docs/RUNNING.md#limiting-concurrent-probes)).

### Fixed

- A burst of scrapes that needed more connections than the process may open
  files no longer fails with `too many open files`, nor keeps the exporter
  from answering `/health`.
