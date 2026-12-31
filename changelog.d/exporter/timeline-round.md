### Fixed

- A `sql` collector's statement that never ran, as its database could not be
  connected to, is shown with the time spent on trying. A database that never
  answered was a request of 0 ms in a run's timeline, in the debug report and
  in an exported trace's span.
- With `otlp.logs` and `otlp.traces`, what a run of the Collectors page logged
  to the exporter's own log, such as a login that could not be refreshed, was
  linked to the run's trace, which is never exported.
