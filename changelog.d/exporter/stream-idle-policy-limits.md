### Fixed

- Idle connections can no longer use up the files the exporter may open
  (`ulimit -n`) when several request types keep connections, or `http`
  collectors have different connection settings. Each pool was held to a
  quarter of the limit by itself; now all of them together are, `grpc`'s
  included ([Connections](docs/REQUESTS-CONNECTIONS.md#connections)). With a
  low limit and many targets, fewer connections are reused than before: raise
  the limit to more than four times the number of targets to keep one to each.
- Reloads that change `allowed_targets` or `denied_targets`, and debug runs
  with edited lists, no longer leave the old lists in memory.
- An answer read with `request.stream.messages` whose last message passes
  `max_response_bytes` fails with the error that names the `request.stream`
  keys to change, not with the general one.
