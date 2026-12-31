### New

- `--log.trace-id`, off by default, writes the trace id of its probe or
  static target scrape on each log line of one, as `trace_id`, so that the
  lines of one probe can be found together, with or without `otlp.traces`.
  *Logged* on the Collectors page and debug reports show it too
  ([Trace ids](docs/LOGGING.md#trace-ids)).

### Fixed

- With `otlp.logs` and `otlp.traces`, a few lines of a probe or a scrape were
  exported without the ids of their exported trace: a target that starts to
  back off, a panic, what a Python script printed, and some debug lines. The
  Collectors page's *OTLP* tab showed its memory lines without them too.
