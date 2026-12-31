### What changed for you

- `sql` with `mysql`: a `TIMESTAMP` column on a server whose time zone is not
  UTC was wrong by the zone's offset, and is now the instant it holds. Take
  out what corrects for it in your rules and alerts. A `DATETIME`, and
  `NOW()`, hold no zone and are read as UTC as before:
  [Dates and time zones](docs/SQL.md#dates-and-time-zones) says how to
  convert one.
- `redis` with `sentinel`: a scrape fails while the server that the Sentinel
  names says it is a replica. Its numbers were given as the primary's.
- `sql` with `clickhouse`: a statement past a limit of the account's fails,
  also when the account's profile has `read_overflow_mode`,
  `result_overflow_mode`, `timeout_overflow_mode` or another of them set to
  `break`. The answer was cut there without an error, so a count of a large
  table was that of a part of it.

### Fixed

- `sql` with `mysql`: a server's `sql_select_limit` cut a statement's rows
  without an error. It no longer applies to the exporter's connections, and
  `request.max_rows` fails the scrape as documented.
