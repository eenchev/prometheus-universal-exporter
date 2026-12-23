### What changed for you

- An `sql` collector with the `oracle` driver takes queries only: a statement
  that does not begin with `SELECT` or `WITH`, or whose `WITH` declares a
  PL/SQL function or procedure, is now a startup error. Oracle's read-only
  transaction did not stop these: `DROP`, `TRUNCATE`, `CREATE` and a PL/SQL
  block with a `COMMIT` took effect at every scrape
  ([The statement](docs/SQL.md#the-statement)).

### Fixed

- A scrape with the `oracle` driver ends at its deadline when the server
  accepts what it is sent and does not answer. It waited until the server
  answered or the connection broke, long after Prometheus had given up. The
  same bound now holds for every `sql` driver but `vertica`, which had its
  own, and for keepalive pings.
