### What changed for you

- The [metric lint](docs/DEBUGGING.md#metric-lint) of `--dry-run` and the
  Collectors page has five more rules, and a more careful `unit-suffix`. It
  is still only advice: nothing fails because of it. Silence a rule for a
  collector with `lint.ignore`.
- A label that `transform.remove_labels` or `transform.rename_labels` names,
  and that the collector does not produce, is logged as a configuration
  warning.

### New

- Lint rules `missing-help` (no `description`), `target-label` (a label `job`
  or `instance`, which Prometheus sets itself), `reserved-suffix` (a gauge
  named `_count`, `_sum`, `_bucket` or `_created`), `name-style` (capital
  letters, a colon, the type in the name) and `timestamp-value` (a
  `_timestamp_seconds` value in milliseconds).
- `unit-suffix` knows more units (terabytes, network speeds, power, energy,
  Fahrenheit, frequency, length, mass and others), units before a name's last
  word (`latency_ms_p99`), and rules with a `time_format`.
- `unbounded-label` recognises e-mail addresses, texts with a UUID in them,
  image digests and HTTP dates.

### Fixed

- `unit-suffix` gave wrong advice: `scale: 1000` for kilobytes that are 1024
  bytes, as `df -k` prints; seconds for `kilowatt_hours`, for a window such as
  `errors_last_24_hours` and for `memory_mb_used`, which became
  `memory_mb_used_bytes`; a `scale` for a Python script and for a rule that
  has one; and a duration or a size for `time_zone_offset` and
  `memory_errors_total`.
- `counter-total` suggested `requests_count_total`; it is now `requests_total`.
- `unbounded-label` no longer reports an id that all of a metric's series
  share, such as a device's serial number.
- `name-clash` read chained `rename_labels`, removed labels, an empty
  `transform.labels` value and `labels_from` wrongly, and gave one finding for
  each other collector even where they all produce the name alike.
- The `sshexec`, USGS and Open-Meteo examples export base units, as the lint
  asks.
