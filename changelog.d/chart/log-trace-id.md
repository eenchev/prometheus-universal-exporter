### New

- `server.logTraceId` renders the exporter's `--log.trace-id`, which writes
  the trace id on each log line of a probe or a static target scrape. Off by
  default; it needs an exporter image that has the flag.
