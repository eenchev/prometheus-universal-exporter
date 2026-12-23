### What changed for you

- A `sql` collector on SQL Server or Snowflake takes queries only, as one on
  Oracle does. Neither database has a read-only transaction, so a statement
  that committed could write. On SQL Server a statement must be one query that
  begins with `SELECT` or `WITH`: `EXEC` of a stored procedure, `DECLARE` and a
  second statement are now refused when the configuration loads. On Snowflake
  it must begin with `SELECT`, `WITH`, `SHOW` or `DESCRIBE`
  ([The statement](docs/SQL.md#the-statement)).

### New

- The Target Allocator takes `--runtime.memory-limit-ratio`, as the exporter
  does, so Go collects garbage harder as the heap nears the container's memory
  limit instead of growing past it
  ([Running it](docs/ALLOCATOR.md#running-it)).

### Fixed

- The exporter sets its Go memory limit before it reads its configuration and
  static targets, no longer after, so reading large files keeps to it too.
