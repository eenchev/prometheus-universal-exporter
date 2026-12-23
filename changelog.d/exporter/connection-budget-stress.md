### Fixed

- Two kinds of connection were left out of the bound on idle connections
  ([Connections](docs/REQUESTS-CONNECTIONS.md#connections)), and could use up
  the files the exporter may open (`ulimit -n`) while targets were slow: those
  of `http` scrapes that timed out while the connection was being made, and
  those closed for others whose servers do not answer the goodbye (`amqp` and
  `opcua` with `keep_connection`).
- A reload that changes an `mqtt` collector with `keep_connection` no longer
  fails a scrape of it that is waiting for its first messages.
