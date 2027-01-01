# Databases over SQL

The `sql` request type runs a statement on a database, or several in order
([Several statements](#several-statements)), and turns the rows they return
into metrics. Use it for what a database knows that no dedicated exporter
shows:

- the jobs of a queue table by state, the age of the oldest unprocessed row;
- the time of the last successful import, written by the importer itself;
- the counts that a business dashboard shows, from the application's own
  tables.

Three drivers are built in with the type: `mysql` (MySQL and MariaDB),
`postgres` (PostgreSQL and the databases that speak its protocol) and
`sqlserver` (Microsoft SQL Server and Azure SQL). Four more, `oracle`,
`clickhouse`, `snowflake` and `vertica`, are only in a build that asks for
them, because they bring large dependencies (see
[Building with more drivers](#building-with-more-drivers)).

## A collector

```yaml
collectors:
  - name: jobs
    request:
      type: sql
      driver: postgres
      database: app
      username: metrics
      password_file: /etc/exporter/db/password
      statement: SELECT state, count(*) AS jobs FROM jobs WHERE queue = $1 GROUP BY state
      args: ["{{param_queue:default}}"]
    transform:
      type: csv
    metrics:
      - name: app_jobs
        type: gauge
        expression: jobs
        labels:
          - name: state
            expression: state
```

```text
/probe?collector=jobs&target=db1.example.com&param_queue=mail
```

| Key | Default | Notes |
| --- | --- | --- |
| `type` | — | **Required.** `sql`. |
| `driver` | — | **Required.** `mysql`, `postgres` or `sqlserver`; `oracle`, `clickhouse`, `snowflake` or `vertica` in a build that has them. In any case, blanks around it aside. |
| `statement` | — | **Required**, unless `statement_file` names the file of it or `statements` lists several. The one statement run, with the driver's own placeholders for `args` (see [The statement](#the-statement)). Not blanks alone. |
| `statements` | — | Several statements, each with its `name`, `statement` or `statement_file`, `args` and `arg_types`, in place of `statement`, `statement_file`, `args` and `arg_types`, run in order on one connection (see [Several statements](#several-statements)). At most 16. |
| `statement_file` | — | The absolute path of a file holding the statement, in place of `statement` (see [A statement in a file](#a-statement-in-a-file)). |
| `args` | — | The values bound to the statement's placeholders, in order, as text unless `arg_types` says otherwise. May use [placeholders](REQUESTS-PATH-PARAMETERS.md#path-parameters), `{{param_name}}` and `{{param_name:default}}`. |
| `arg_types` | all `text` | The type each of `args` is bound as, one for each, in their order: `text`, `int`, `float` or `bool` (see [Typed args](#typed-args)). |
| `database` | the account's | The database the statement runs on. May use placeholders, filled with letters, digits and `_ - . $` only. Not for `oracle`. Not blanks alone. |
| `service_name` | — | **Required for `oracle`**, and for no other driver: the service of the database. |
| `username` | — | **Required.** The account the statement runs as. Not blanks alone. |
| `password_file` | — | The file of the account's password. Left out, no password is sent. |
| `private_key_file` | — | `snowflake` only: the RSA key of key-pair authentication, instead of `password_file` (see [Authentication](#authentication)). |
| `tls` | — | `ca_file`, `cert_file` and `key_file`, `server_name`, `insecure_skip_verify`, as for [any request](REQUESTS-PAGINATION.md#tls): the block written, even empty, switches TLS on, verified, unless the driver's TLS option says otherwise (see [Drivers](#drivers)). |
| `options` | — | The driver's own settings, from a short list for each (see [Drivers](#drivers)); any other is a startup error. |
| `max_rows` | `10000` | The most rows the statement may return; one more fails the scrape, and the statement is ended there, the rest of its rows not read (the driver may close its connection to do so). |
| `limits.max_response_bytes` | `10MiB` | The most bytes the rows may hold: each value, text and binary data by its length and every other value as 8, with its column's name's length, which the rows the transforms read have in each row the column has a value in; a `NULL`, left out of its row, counts nothing. A driver reads a row before the limit sees it: how much a row larger than the limit costs is under [Limitations](#limitations). |
| `connections` | — | How connections to a target are kept (see [Connections](#connections)). |
| `allowed_targets`, `denied_targets` | — | The servers the collector may and may not reach, as for [any type that reaches a host](REQUESTS-CONNECTIONS.md#restricting-targets), checked on every connection. |
| `retry` | — | A connection that could not be made is made again: see [Retrying connections](REQUESTS-RETRIES.md#retrying-connections). |

No other request key applies, and setting one (`method`, `headers`,
`passphrase_file`) is a startup error. The file keys name files on
the exporter's own filesystem, such as a mounted Secret, and take no
placeholders. They are read each time a connection is made, not when the
configuration loads: the next connection sends a password replaced on disk,
and a file that is missing or empty fails the scrape with an error that
names it. [`--dry-run`](DEBUGGING.md#dry-run) reads them as a connection
would, and warns about each one that a scrape would fail on now.

## The target

A probe's target, and a static target's, is the database server: `host` or
`host:port`, or an IPv6 address in brackets (`[2001:db8::1]:5432`). Without
a port, the driver's default port is used. A target that ends in a colon
with no port after it, `db1.example.com:` or `[::1]:`, is refused (a static
target's when the file loads, a probe's on the scrape): `target
"db1.example.com:" ends in a colon with no port after it; write the port
after the colon, or leave the colon out for the driver's port`.

| Driver | Port |
| --- | --- |
| `postgres` | 5432 |
| `mysql` | 3306 |
| `sqlserver` | 1433 |
| `oracle` | 1521 |
| `clickhouse` | 9000 native, 9440 native with TLS, 8123 http, 8443 http with TLS |
| `vertica` | 5433 |
| `snowflake` | — the target is the account identifier |

A `snowflake` target is the account identifier, `myorg-myaccount` or a
locator such as `xy12345.eu-west-1`, reached at
`<account>.snowflakecomputing.com` over HTTPS. A connection to it that the
target lists refuse fails the scrape immediately with their refusal, as with
every driver, where the driver itself would retry it until the scrape's
deadline.

Nothing else may come with a target: no scheme, no user, no database, no
options. `postgres://u:p@db/app?sslmode=disable` is answered `400`. These
are the collector's keys, so a probe can reach only the databases and
accounts that the configuration names. A collector's `allowed_targets` and
`denied_targets` apply to the server's name and to every address that a
connection reaches, which the exporter's own dialer checks for every driver
except `vertica` (see [Limitations](#limitations)).

## The statement

`statement` is one statement, written in the database's own SQL, with the
driver's own placeholders for the values in `args`:

| Driver | Placeholders |
| --- | --- |
| `postgres` | `$1`, `$2`, … |
| `mysql`, `clickhouse`, `snowflake`, `vertica` | `?` |
| `sqlserver` | `@p1`, `@p2`, … |
| `oracle` | `:1`, `:2`, … |

`args` are sent to the database as values, never as SQL. `postgres`,
`mysql`, `sqlserver`, `oracle`, `snowflake` and `vertica` bind them to the
placeholders at the server, while the `clickhouse` driver writes each into
the statement before sending it, quoted as a literal of its type. Either
way, a probe parameter in one cannot change the statement, whatever it
holds. A placeholder in `statement` itself is a startup error: a value from
the probe goes in `args`.

`vertica`'s driver also writes the values into the text of a statement that
it does not prepare, doubling a `'` but leaving a `\` as it is. In an
`E'...'`, or with `standard_conforming_strings` off, that `\` escapes the
closing quote, so a value ending in `\` would end the string at the next
quote and the rest would be SQL. A `vertica` statement that the driver
would not prepare is therefore a startup error:

- any `COPY`. A `COPY ... FROM LOCAL` is the one that the driver sends
  unprepared, and it would read a file of the exporter's host into the
  database at every scrape. Every `COPY` loads rows into a table, which no
  metrics query does and the read-only transaction is there to refuse. The
  exporter finds the `COPY` both as the driver does and as the server does,
  in any letter case. The driver takes the first word outside quotes,
  comments and dollar quotes, with block comments not nested: to it,
  `/* /* */ COPY t FROM LOCAL 'f' */ SELECT ?` is a `COPY ... FROM LOCAL`,
  although it is a `SELECT` to the server;
- a function's DDL or an `EXECUTE` grant on one (`CREATE`, `ALTER` or
  `DROP FUNCTION`, `GRANT` or `REVOKE EXECUTE ON FUNCTION`), which the
  driver sends unprepared, with no value bound.

Every other statement is prepared at the server, with the exporter setting
the driver's `use_prepared_statements=1`, and its values are bound to it.

**Read-only.** The statement runs read-only where the database can make it
so:

- `postgres`, `mysql` and `vertica`: in a transaction begun `READ ONLY`,
  rolled back afterwards. On `mysql`, a statement such as `DROP TABLE`, or a
  `COMMIT` in a stored procedure, may end that transaction, so each
  connection first runs `SET SESSION TRANSACTION READ ONLY`, and the server
  refuses what they would write too;
- `oracle`: after `SET TRANSACTION READ ONLY`, in a transaction rolled back
  afterwards. That transaction refuses an `INSERT`, but not DDL, which
  commits it first, nor PL/SQL, which can commit and then write. So a
  statement that is not a query, one that begins with neither `SELECT` nor
  `WITH`, is a startup error, and so is a `WITH` that declares a PL/SQL
  `FUNCTION` or `PROCEDURE`. A stored function that a query calls can still
  write in a transaction of its own, and only the account's rights stop it;
- `clickhouse`: with the setting `readonly=1`;
- `sqlserver`, which has no read-only transaction (its driver refuses one):
  in a transaction that is always rolled back. That undoes what the
  statement wrote (rows, and the DDL that SQL Server keeps in a transaction),
  but not what commits by itself. So a statement that is not one query is a
  startup error: one that begins with neither `SELECT` nor `WITH`, one with
  anything after its `;`, and one that holds a word no query does, such as
  `COMMIT`, `EXEC`, `INSERT` or `INTO`, because SQL Server needs no `;`
  between statements (`SELECT 1 COMMIT DROP TABLE t` is three). A stored
  procedure therefore cannot be called, nor a variable declared: bind values
  with `args`. A column or table named with such a word goes in brackets,
  `[into]`. A query sent to another server with `OPENQUERY` may still write
  there;
- `snowflake`, which has no read-only transaction either: as it is. A
  statement that begins with none of `SELECT`, `WITH`, `SHOW` and `DESCRIBE`
  is a startup error, as is one with a part that does not in a chain
  (`SHOW WAREHOUSES ->> SELECT ...`), one with anything after its `;`, and a
  `WITH` that declares a procedure. A function that a query calls may still
  act on the account, as some `SYSTEM$` ones do.

Give every collector an account that can read what its statements read and
nothing more, whatever the database, and above all for SQL Server, Oracle
and Snowflake: read-only is a second line of defence, not the first.

**One statement.** `postgres` sends every statement with the extended
protocol, bound even without `args`, so the server refuses two statements
joined with `;`. `mysql` never allows several statements in one.

`vertica`'s driver would split a statement at each `;` and run the parts one
after another, and a `COMMIT` among them would end the read-only
transaction. A `vertica` statement of several parts (a `;` followed by
anything other than blanks and comments, outside quotes, quoted identifiers,
comments and dollar quotes) is therefore a startup error.

- The exporter decides this itself, as well as by the driver's own
  splitting. Since vertica-sql-go 1.3.9, the driver does not split at a `;`
  that it considers to be inside a `BEGIN ... END`, `CASE`, `IF`, `LOOP` or
  `WHILE` block. It sends such text to the server whole, and the server runs
  every statement in it, even `SELECT 1 AS begin; COMMIT`.
- A `//` is not a comment to either, so a `;` followed by `// ...` is
  refused too.
- The exporter reads the text in every way that the server may, which is not
  always the driver's way, and refuses it if any reading finds several
  statements:
  - a `$` inside a word is part of the word, not a dollar quote
    (`SELECT a$b$; COMMIT; SELECT $b$x$b$` is three statements);
  - a `\` escapes the next character in an `E'...'`, and in every `'...'`
    where `standard_conforming_strings` is off
    (`SELECT E'\''; COMMIT; --'` is two);
  - block comments may nest;
  - only ASCII white space counts as blank.
- A statement that the driver's lexer fails on is a startup error too,
  because the driver would fail on it at every scrape. An example is a `?`
  right after a quote at the start of the text, or at the start of a line
  after a `--` comment, as in `'?'`.

The other drivers send what is written, and a statement of several parts is
for the database to run or refuse: another reason for an account that can
only read.

**Deadlines.** The statement runs within the probe's deadline, its `timeout`
parameter or Prometheus's scrape timeout (see
[Probe deadlines](RUNNING.md#probe-deadlines)), including the
connection. When the deadline comes, the scrape fails with `running the
statement: the scrape's deadline came first`, and the driver stops the
statement:

- `postgres` and `sqlserver` ask the server to cancel it;
- `clickhouse` and `snowflake` abort it, and `oracle` breaks it off;
- `mysql` closes the connection, and the server ends its statement when it
  notices;
- `clickhouse` on `http` aborts it by ending its request, and sends every
  request with the setting `cancel_http_readonly_queries_on_client_close=1`,
  which makes the server stop the statement then;
- `vertica`'s connection is given up at the deadline, and the server is not
  asked to stop the statement (see [Limitations](#limitations)).

A driver may still wait for the server after the deadline, as `oracle`'s
waits for the answer to its break. When the server does not answer within a
tenth of a second, the exporter closes the connection's network connection,
which ends the wait: a server that hangs, or a network that drops packets,
does not hold the scrape. A `keepalive.check: ping` is ended in the same way.

The server is also told how much time the scrape has left, in the
transaction before the statement, so that it ends a statement that nobody is
waiting for even if the cancel is lost, or, with `mysql`, never sent:

- `postgres`: `SET LOCAL statement_timeout`, in milliseconds.
- `mysql`: `SET SESSION max_execution_time`, in milliseconds, on MySQL 5.7.8
  and later, where it bounds a `SELECT`, and
  `SET SESSION max_statement_time`, in seconds, on MariaDB 10.1.1 and later.
  The server's kind and version are queried once per connection, with its
  time zone and `sql_select_limit`, when its first statement runs. A server
  that refuses those, as a proxy may, is asked `SELECT VERSION()` alone.
  - A server older than its variable, or whose version reads as neither
    MySQL's nor MariaDB's, is set nothing, instead of having every scrape
    refused over a variable it does not know.
  - A server can report a version that has the variable and then refuse it
    as unknown (error 1193), as a proxy speaking for another server may. The
    statement is then run without it, and the variable is not set again on
    that connection.
- `sqlserver`: `SET LOCK_TIMEOUT`, in milliseconds, which bounds how long the
  statement waits for a lock that another session holds, where most of a
  metrics query's waiting happens; the cancel at the deadline bounds the
  rest.

A statement that the server ends at that limit fails like one that the
deadline ended, `running the statement: the scrape's deadline came first`,
although the server's clock may end it a moment before the scrape's context
ends. For the other drivers, an account with its own limit
(`STATEMENT_TIMEOUT_IN_SECONDS` in Snowflake, a resource pool's `RUNTIMECAP`
in Vertica, `max_execution_time` in ClickHouse's profile) is the server's
side of the same bound.

A driver that fails on what a server sends (a panic, on an answer it reads
without checking) fails the connection, the statement or the keepalive ping
that it was on, never the exporter, and the connection is closed. That also
holds outside any scrape: for a driver that fails in this way while closing
a connection past its `max_lifetime` or `idle_timeout`, or while rolling back
the transaction of a scrape whose deadline came. One that fails in this way
while connecting holds no place at `max_per_target` afterwards.

### A statement in a file

A long statement reads, and is reviewed, better in its own file.
`statement_file` names the file, instead of `statement`:

```yaml
    request:
      type: sql
      driver: postgres
      username: metrics
      password_file: /etc/exporter/db/password
      statement_file: /etc/exporter/sql/jobs.sql
      args: ["{{param_queue:default}}"]
```

The file is read when the configuration loads, and again at each reload.
With [`--config.watch-interval`](RUNNING.md#watching-the-configuration), an edit
of it reloads at the next tick, as an edit of the configuration does, so the
statement in force is always the one on disk that the configuration was
checked with. A collector whose statement file changed counts as changed in
the reload's log line, and its
[cached results](RUNNING.md#response-caching) are not reused. The file
is checked as the configuration loads, and a file that does not meet these
rules fails the load or the reload, with the reason:

- `statement_file` is an absolute path, written as it is: no blanks around
  it, and no placeholder, which nothing fills in a path read at load time. A
  relative path would be read from whatever directory the exporter started
  in.
- The file exists, is readable by the exporter, and is a regular file. A
  directory, a named pipe (which would hold the load until something wrote
  to it, so it is refused without being opened), a device or a socket is
  refused. A symbolic link to a file is followed, which is how a mounted
  ConfigMap's files are reached.
- It is at most 1 MiB, and UTF-8 text with no NUL byte.
- It holds a statement. A UTF-8 byte order mark at its start and the blanks
  around the statement are removed, and a file of only blanks is refused.
- The statement has no `{{param_...}}` placeholder, as a statement written
  in place may not: a probe's values go in `args`.
- It is held to the same rules as a statement written in place: one
  statement, and for `vertica` one that its driver prepares.

Each entry of [`statements`](#several-statements) may name a
`statement_file` too, by the same rules, in place of its `statement`.

`statement` and `statement_file` are not written together; a `statement`
written `""` is the same as leaving the key out, as for every key.

- A static target uses its collector's statement and sets no file of its
  own.
- The [target allocator](ALLOCATOR.md) checks the key but does not open the
  file, which travels as a path. Mount it on every replica at the same path,
  where each reads and checks it when it loads the bundle.
- The [Collectors page's playground](DEBUGGING.md#debugging-collectors) reads
  no file of the server's, and a copy of a collector with a statement file
  leaves the key out.

### Typed args

An arg is bound as text, which most databases convert where the statement
needs a number; PostgreSQL converts it by the type that the placeholder
takes. Where a database does not (MySQL's `LIMIT ?`, for which MySQL
versions before 8.0.22 refuse text, or a comparison of a number with text
that compares them as text), `arg_types` binds the arg as its type:

```yaml
      statement: SELECT id, state FROM jobs WHERE priority >= ? AND paused = ? ORDER BY id LIMIT ?
      args: ["{{param_priority:0.5}}", "false", "{{param_limit:100}}"]
      arg_types: [float, bool, int]
```

| Type | The arg holds | Bound as |
| --- | --- | --- |
| `text` | anything | the text, as written |
| `int` | a whole number in decimal digits, a sign allowed: `-12`, `+7` | a 64-bit integer |
| `float` | a finite decimal number: `0.25`, `1e-3`, `.5` — no `Inf`, `NaN`, hexadecimal float (`0x1p-2`) or `_` | a 64-bit floating-point number |
| `bool` | `true` or `false`, in any case | a boolean |

`arg_types` gives a type for every arg, by position, with `text` for one
bound as text. Another count, or a type other than these four in lower
case, is a startup error. An arg that does not match its type fails as early
as possible:

- one with no placeholder, or whose placeholders all have defaults, when the
  configuration loads, filled with the defaults;
- one that a probe fills, before the server is asked, answered `400`:
  `request.args[2] is "ten", which is no whole number …`;
- one that a static target's `params` fill, when the target file loads.

A parameter left empty counts as not given, so the default fills it. A
database without a boolean type, such as Oracle before 23ai, may refuse a
`bool`: bind `1` or `0` as an `int` there.

### Several statements

A collector runs one statement, so five related metrics of a database need
five collectors, five logins and five round trips per scrape. `statements`
runs several, each with a name, in order, on one connection, and the
document holds each one's rows under its name:

```yaml
    request:
      type: sql
      driver: postgres
      username: metrics
      statements:
        - name: jobs
          statement: SELECT state, count(*) AS n FROM jobs WHERE queue = $1 GROUP BY state
          args: ["{{param_queue:mail}}"]
        - name: oldest
          statement: SELECT extract(epoch FROM now() - min(created)) AS age FROM jobs
        - name: workers
          statement: SELECT host, busy FROM workers LIMIT $1
          args: ["50"]
          arg_types: [int]
    transform:
      type: jq
    metrics:
      - name: jobs
        items: .jobs[]
        expression: .n
        labels:
          - name: state
            expression: .state
      - name: oldest_job_age_seconds
        expression: .oldest[0].age
      - name: workers_busy
        expression: '[.workers[] | select(.busy == 1)] | length'
```

```json
{"jobs": [{"state": "queued", "n": 12}], "oldest": [{"age": 341.5}], "workers": [{"host": "w1", "busy": 1}]}
```

`busy` is a boolean column, which the rows hold as `1` or `0`
([The rows](#the-rows)). Compare it explicitly: jq treats `0` as true, so
`select(.busy)` would keep every row.

- Each entry has a `name` (letters, digits and `_`, not beginning with a
  digit, and unique in the collector), by which a rule reads its rows,
  `.jobs`. It also has its `statement`, written like `statement`, with the
  driver's placeholders for its own `args`, and its `args` and `arg_types`,
  as in [Typed args](#typed-args), each with its own placeholders. There are
  at most 16 entries, and `statement`, `statement_file`, `args` and
  `arg_types` are refused beside them.
- An entry's `statement_file` names a [file](#a-statement-in-a-file) in place
  of its `statement`, so long ones can each have their own:

  ```yaml
      statements:
        - name: jobs
          statement_file: /etc/exporter/sql/jobs.sql
          args: ["{{param_queue:mail}}"]
        - name: oldest
          statement_file: /etc/exporter/sql/oldest.sql
  ```
- They run in the order written, on one connection of the pool, each in its
  own transaction, rolled back, with its own time limits, like a single
  statement ([The statement](#the-statement)). Each sees the database as it
  is when it begins.
- `max_rows` applies to each statement; the response limit applies to their
  rows together. The first statement that fails fails the scrape, with an
  error that names it, `request.statements[1], oldest: …`, and the
  statements after it do not run.
- The document is an object, which `jq`, `yq` and `python` (`data["jobs"]`)
  read. A `csv` transform, which reads one statement's rows by column, is
  refused at load. `http_exporter_sql_rows` counts the rows of all of them.
- The [Collectors page](DEBUGGING.md) runs the collector on a pasted
  response too: this object, with a list for every statement, `[]` for one
  that returned no rows.
- A debug probe shows each statement as its own request, with its name in
  `Sql-Statement`: the first on the connection as it was obtained, and the
  rest on it as `reused`.

## The rows

The rows reach the transforms as a list of objects, one per row, with its
columns by name:

```json
[{"state": "open", "jobs": 3}, {"state": "done", "jobs": 40}]
```

- A `csv` transform reads a column by its name, one series per row, as it
  reads the columns of a CSV file with a header: `expression: jobs` above.
- `jq` and `yq` read the list: `items: .[]` and `expression: .jobs`.
- `python` receives the list as `data`.

No other transform reads rows, and the `decoder` block does
not apply: the driver reads the values, and there is no body to decode.

| The column holds | The transforms see |
| --- | --- |
| an integer or a floating-point number | the number; a 32-bit float (`real`, MySQL's `FLOAT`, `Float32`) is the shortest decimal that is that float, as the database writes it: `0.1`, not `0.10000000149011612` |
| a MySQL `BIT` | the whole number its bits are |
| a decimal (`NUMERIC`, `DECIMAL`, `NUMBER`, `MONEY`; Snowflake's `NUMBER`, which its driver names `FIXED`, and `DECFLOAT`), which drivers give as text | the number it writes, or its text when it writes none: PostgreSQL writes `money` with its currency, `$12.34`, so cast it there, `amount::numeric` |
| a boolean | `1` or `0` |
| a date or a timestamp (`DATE`, `DATETIME`, `TIMESTAMP`) | its Unix time in seconds, with the fraction; PostgreSQL's `infinity` and `-infinity`, which are no time, the text; a MySQL zero date, `0000-00-00`, which is no date, nothing, as for `NULL`. One that holds no time zone is read as UTC: see [Dates and time zones](#dates-and-time-zones) |
| a time of day (`TIME`, `TIMETZ`, ClickHouse's `Time` and `Time64`) | the seconds since midnight, with the fraction, as its clock reads where it was written: `13:45:30.5` is `49530.5`; a MySQL `TIME`, a duration, may be negative or past 24 hours, `-01:00:00` is `-3600` |
| text, or a UUID (SQL Server's `UNIQUEIDENTIFIER` too) | the text |
| binary data | its text when it is UTF-8; otherwise the scrape fails, naming the column |
| an array, map or tuple | the text PostgreSQL writes for it, `{1,2}`; ClickHouse's fail the scrape, naming the column, so convert them in the statement, `toString(tags)` |
| `NULL` | nothing: the column is left out of its row |

A `NULL` is a value that the row does not have. A `jq` rule finds no key, and
a `csv` rule reading the column has no value in that row (a label read from
it is left off that row's series), which its `error_mode` decides for a
value.

- A column that is `NULL` in every row is still a column that the statement
  returned. A `csv` rule reads it as it reads one `NULL` in some rows, not as
  a column that the response lacks (see
  [When a metric cannot be extracted](METRICS.md#when-a-metric-cannot-be-extracted)).
- A server that is set to cut an answer short does not get to do so
  unnoticed, as the rows, a count or a sum would be too small with nothing to
  say it:
  - `mysql`: a server's `sql_select_limit` is taken off the exporter's
    connections, so that `max_rows`, which fails the scrape, is the bound.
  - `clickhouse`: an account's limits (`max_rows_to_read`, `max_result_rows`,
    `max_execution_time`) fail the statement, whatever the
    `..._overflow_mode` settings of its profile say. An account whose profile
    is `readonly=1` may change no setting, so with one of those modes set to
    `break` it is refused (`Cannot modify 'read_overflow_mode' setting in
    readonly mode`): take the mode out of its profile.
  - `skip_unavailable_shards` of a ClickHouse profile is left as it is. With
    it, a query of a `Distributed` table answers without the shards that are
    down, so select `uniqExact(hostName())` beside a count to tell.
- A column without a name (`SELECT count(*) FROM jobs` in SQL Server) and two
  columns with one name fail the scrape: name each with `AS`.
- A statement that returns no row leaves every rule without a value, like a
  response with no item.

### Dates and time zones

A metric of a time is Unix time, so a rule such as `time() - backup_finished`
needs the instant and not what a clock on the wall read. A column whose type
says which instant it is gives it whatever zone the server is in:
PostgreSQL's `timestamptz`, SQL Server's `datetimeoffset`, a `TIMESTAMP WITH
TIME ZONE`, ClickHouse's `DateTime`, and MySQL's `TIMESTAMP`.

A type without a zone (`timestamp` in PostgreSQL, `DATETIME` in MySQL,
`datetime` and `datetime2` in SQL Server, `DATE` everywhere) says only what a
clock read, and is read as UTC. That is right for an application that writes
UTC. On a server in another zone, a local time, which is also what `NOW()`
in MySQL, `localtimestamp` in PostgreSQL and `GETDATE()` in SQL Server give,
comes out hours wrong. Convert it in the statement, which knows the zone:

| Database | A local time as Unix time |
| --- | --- |
| MySQL, MariaDB | `UNIX_TIMESTAMP(finished)` |
| PostgreSQL | `finished AT TIME ZONE 'Europe/Sofia'` |
| SQL Server | `finished AT TIME ZONE 'FLE Standard Time'` |

MySQL writes a `TIMESTAMP` by the clock of the session's zone and does not
say which that is. When that zone is not UTC, the exporter asks the server on
the same connection, after the statement, which instants the hours of the
rows' `TIMESTAMP` columns are, with `UNIX_TIMESTAMP`. It does not put the
session in UTC, which would change what `NOW()` and `CURDATE()` mean in your
statement. In the hour that repeats when the clocks go back, the server
cannot tell the first from the second either; `UNIX_TIMESTAMP(finished)` of
the column itself can.

## Authentication

The account is `username`, and its password is the content of
`password_file`, with surrounding blanks removed, as for every credential
file. A password file that is empty, or that holds a line break inside the
password, fails the scrape. The account and the password reach the driver
as written, whatever they hold: `:`, `@`, `/`, `%` and blanks are part of
them, not separators.

`snowflake` also supports key-pair authentication: `private_key_file` names
an unencrypted RSA private key in PKCS#8 (`-----BEGIN PRIVATE KEY-----`) or
PKCS#1, whose public key is set on the Snowflake user. The exporter cannot
read an encrypted key, so write it unencrypted
(`openssl pkcs8 -topk8 -nocrypt -in rsa_key.p8 -out rsa_key_plain.p8`) and
keep the file readable only by the exporter. A `snowflake` collector needs
`password_file` or `private_key_file`, and not both.

No other authentication is offered: a password is never written in the
configuration itself, and Kerberos, IAM and Azure AD tokens are not used.

## Drivers

Each driver takes a short list of `options`, including the option that
switches its TLS. With that option left out, a collector that writes a `tls`
block uses TLS, with the server's certificate verified against
`tls.server_name` or the target's host, and one that writes none uses no
TLS. A `tls` block counts even when empty: `tls: {}` requests TLS verified
against the system's roots, and beside an option that switches TLS off it is
refused like any other.

| Driver | Options | TLS |
| --- | --- | --- |
| `postgres` | `sslmode`: `disable`, `require` (TLS, the certificate not verified) or `verify-full`; `application_name`, `prometheus-universal-exporter` by default | `sslmode` |
| `mysql` | `tls`: `false`, `true` or `skip-verify` (TLS, the certificate not verified) | `tls` |
| `sqlserver` | `encrypt`: `disable` (no TLS at all), `false` (the login alone, its certificate not verified), `true` or `strict` (TDS 8.0, TLS first) | `encrypt`; `true` with a `tls` block, `false` without |
| `oracle` | `ssl`: `false` or `true` | `ssl`; `tls.server_name` is refused, since the driver checks the certificate against the target's host itself |
| `clickhouse` | `protocol`: `native` or `http`; `compress`: `none`, `lz4` or `zstd`; `secure`: `false` or `true` | `secure` |
| `snowflake` | `warehouse`, `role`, `schema` | always TLS, verified |
| `vertica` | `tlsmode`: `none`, `server` (TLS, the certificate not verified) or `server-strict` | `tlsmode` |

**TLS options and blocks.** A `tls` key beside a TLS option that switches
TLS off is a startup error, because it would be ignored. So are
`tls.ca_file` and `tls.server_name`, which say how the server's certificate
is verified, beside a value that does not verify it (`sslmode: require`,
`tls: skip-verify`, `tlsmode: server`): use the verifying value
(`verify-full`, `true`, `server-strict`), or leave them out. A client
certificate, `cert_file` and `key_file`, is presented either way.

- The TLS files are read each time a connection is made, and that connection
  uses what was read for it, so a replaced file is used from the next
  connection on. `vertica`'s driver takes its TLS settings by a name
  registered with it, and keeps every name forever. It is therefore given
  one name for each connection being made at the same time, reused by later
  ones, so it keeps no more names than that, however often the files change.
- SQL Server encrypts only the login, with a certificate that it creates
  itself unless given one, and its own tools do not verify that certificate.
  Neither does the exporter, with `encrypt: false` or left out, unless a
  `tls` block says how (`ca_file`, `server_name`, or neither for the system's
  roots).
- Unless `encrypt` is `disable`, the login is never sent unencrypted. A
  server that answers that it does not support encryption fails the scrape,
  `the server answered that it does not support encryption, so the login
  would be sent unencrypted`; enable encryption on the server, or write
  `encrypt: disable`. A prelogin answer with an empty `ENCRYPTION` option,
  which no SQL Server sends, fails the connection whatever `encrypt` is.
- `oracle` with `ssl: true` makes every connection TLS. A listener that
  redirects the connection to an address with `PROTOCOL=TCP` makes it fail,
  `the oracle driver began a connection without TLS`, before anything is sent
  on it; have the listener redirect to a `TCPS` address.
- `clickhouse` with `secure: true` makes the TLS handshake before anything
  else, on the native protocol as on `http`.

**No environment.** Each connection is configured from the collector alone.
The `PG*` environment variables and the `.pgpass` file that `postgres` would
read change nothing, except `PGSERVICE`, which the driver reads regardless
and which fails every `postgres` connection until it is unset. Neither do
`HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`: every driver, including
`clickhouse` on `http` and `snowflake`, connects to the server directly,
never through a [proxy](REQUESTS-CONNECTIONS.md#proxies).

SQL Server's named instances are reached by their port, not by name: finding
one by name would query the SQL Server Browser over UDP, and the exporter's
dialer makes only TCP connections, refusing the driver's `udp` connection
with `the driver asked for a udp connection`.

## Connections

A collector keeps its connections to a target in a pool. There is one pool
for each target and each set of connection settings (account, credential
files, database, options, TLS settings, `connections`, target lists). It is
shared by the collector's scrapes of the target, and with no other
collector. A connection is made at the first scrape that needs one, and kept
for the next.

The limits apply to targets, not pools. A target is the server, `host:port`,
or the Snowflake account, together with the collector's connection
settings. The pools of the databases and accounts that a collector reaches
on one server belong to one target: they are counted once in `max_targets`
and together in `max_per_target`. A [static target](#static-targets) whose
`connections` give it other settings is a target of its own, with its own
limits, even though it names a server that the probes reach.

```yaml
    request:
      connections:
        max_per_target: 2
        max_idle_per_target: 1
        max_targets: 50
        idle_timeout: 5m
        max_lifetime: 1h
        keepalive:
          interval: 30s
          check: tcp
```

| Key | Default | Notes |
| --- | --- | --- |
| `max_per_target` | `2` | The most connections open to one target at once, in use or idle, across its databases and accounts, a `keepalive.check: ping` holding one while it pings. A scrape that would make one more first closes an idle connection of another of the target's pools. A scrape that finds all of them in use waits for one within its deadline, and fails at it: `collector "jobs" has request.connections.max_per_target, 2, connections to db1.example.com:5432, and none was free before the scrape's deadline`. It bounds the target's pools too, one for each database and account its scrapes reach, a pool being of no use without a connection: a scrape that needs another closes the target's pool used longest ago that no scrape is using, and fails, counted as a limit failure, when every one is in use. `0` sets no limit to the connections, and keeps at most 64 pools for a target. |
| `max_idle_per_target` | `1` | How many connections to a target are kept idle between scrapes, across its databases and accounts: a connection given back while the target's pools keep that many idle is closed. `0` keeps none: each scrape connects anew. |
| `max_targets` | `50` | The most targets the collector keeps connections to. A scrape of another target at the limit closes the pools of the target used longest ago that no scrape is using, and fails when every target is in use: `collector "jobs" has request.connections.max_targets, 50, targets with connections open, each in use by a scrape`. `0` sets no limit. |
| `idle_timeout` | `5m` | How long an idle connection is kept; `0` keeps it as long as the collector is configured. A `keepalive.check: ping` is no use: a connection no scrape has had for `idle_timeout` is closed by the keepalive, at its next interval, instead of pinged. |
| `max_lifetime` | `1h` | How long a connection is used before it is closed and made again; `0` uses it as long as it works. |
| `keepalive.interval` | `30s` | How often a kept connection is checked; at least `1s`, `0` checks none. |
| `keepalive.check` | `tcp` | `tcp`: TCP keepalives on every connection at the interval, so one a firewall or a dead host dropped is found broken. `ping`: every interval, each idle connection of the pool is pinged, and a connection the driver then reports broken is closed. Each ping takes one of the target's places at `max_per_target`, without waiting, so that no more connections are pinged than there are places free: when the scrapes hold every place, or the exporter is too busy to take an idle connection before the interval is over, the pings are skipped for that interval, and nothing is counted. They never make a connection, and are given the interval to answer in: one that does not answer by then fails, counted, and frees its place; the connections have no TCP keepalives, as with an interval of `0`, even with a driver that would switch them on (`mysql`). |

**Broken connections.** A connection that broke is detected by the scrape
that takes it, or by a keepalive, and made again. The same goes for one that
the server ended while it was idle, through PostgreSQL's
`idle_session_timeout`, an administrator's `pg_terminate_backend`, or
MySQL's `wait_timeout`. The scrape that finds it closes it and connects
again, because nothing of its statement was sent, and fails only if the new
connection does. A server that ends idle sessions sooner than the scrape
interval costs a connection every scrape; give the account a longer
timeout, or set `max_idle_per_target: 0`.

**Reloads.** A reload that removes a collector, or changes any of its
connection settings, closes its pools. The next scrape makes a pool with
the new settings. The scrapes that are using an old pool at that moment (a
statement still running, a scrape waiting at `max_per_target`) finish on
it, and it is closed when the last one is done. Their connections count as
the collector's while it is configured, and no longer once a reload removes
it. The exporter's shutdown closes every pool in the same way.

**The end of a statement.** Closing a statement's rows and rolling back its
transaction is bounded by the scrape's deadline, or by a tenth of a second
when the deadline has already passed. A driver may wait on it without a
deadline of its own, as `mysql`'s rollback waits for the server's answer.

- When the deadline comes first, the scrape answers with the rows that it
  has read. The connection's network connection is closed and the
  connection is discarded, never kept; it holds its place at
  `max_per_target` until it is closed.
- A `vertica` connection, which the driver dials itself, cannot be closed
  under the driver: it holds its place until the driver's end returns.

A transaction is rolled back by the scrape, at the statement's end, even
when the deadline comes while it is open. It is never rolled back by Go's
`database/sql` on its own the moment the deadline comes, which would close
the connection while the scrape still has it. A connection whose
transaction was still open when the deadline came, or whose statement was
ended before all its rows were read, is then closed instead of kept. The
exception is a driver that resets the connection's session and reports
whether it is still usable, as `postgres` and `mysql` do.

## Static targets

A [static target](STATIC-TARGETS.md) of a `sql` collector names the server
as its `target`, and may set under its `request`:

- its `timeout`;
- its own account and credential file: `username`, and `password_file` or,
  for `snowflake`, `private_key_file`, either one replacing the collector's
  credential file. None of them may hold a placeholder, which is refused
  when the file loads because no probe fills it;
- its own `tls` block;
- `connections`, whose keys each replace the collector's, except
  `max_targets`, which applies to the collector across its targets. A target
  whose `connections` change a setting is a separate target for the limits,
  counted once more in `max_targets`.

`params` fills the collector's placeholders, in `args` and `database`:

```yaml
interval: 1m
targets:
  - name: billing_jobs
    collector: jobs
    target: billing-db.example.com
    params:
      param_queue: invoices
  - name: legacy_jobs
    collector: jobs
    target: legacy-db.example.com:5433
    request:
      username: legacy_metrics
      password_file: /etc/exporter/db/legacy-password
      tls:
        ca_file: /etc/exporter/db/legacy-ca.pem
      connections:
        max_per_target: 1
```

A target's `tls` replaces the collector's whole block for that target; a
key that it leaves out is not taken from the collector's.

- When the file loads, the block is checked against what the driver can
  honour with the collector's `options`, as the collector's block is. A
  block beside an option that switches TLS off, or a `ca_file` or
  `server_name` beside one that verifies nothing, is refused.
- A written block, even `tls: {}`, requests TLS as the collector's would. A
  target cannot turn off the TLS that its collector requests.
- Its files are read when a connection is made, and by
  [`--dry-run`](DEBUGGING.md#dry-run), under the target's name.
- A target's account, credential files and block are part of the key of its
  [pool](#connections) and of its
  [cache key](RUNNING.md#response-caching), so targets that connect
  differently share no connection and no answer.

## Errors and self-metrics

A failed statement is reported in the `sql` stage, follows
`error_handling.on_fetch_error`, and names the server unless its error
already does: `running the statement: ERROR: relation "jobs" does not exist
(SQLSTATE 42P01) (on db1.example.com:5432)`. A statement over `max_rows`, or
rows over the response limit, count in
`http_exporter_series_limit_exceeded_total`. A server that the target lists
refuse counts in `http_exporter_targets_refused_total`, and is answered
`403`.

An error that the database itself returned (a refused login, a transaction
it would not begin, a failed statement, an error in the middle of the rows)
is for the operator only. Its message may quote a value of a row, the
statement, the account and the address that the exporter connected from, or
the names of a schema. The exporter's log shows the whole message, and so,
with `web.ui.debug: full`, do a debug probe's report and the
[status page](ENDPOINTS.md#status-page).

The caller of `/probe` gets what the exporter was doing, and the server's
error code as the database documents it:

- `SQLSTATE` for `postgres` and `vertica`;
- the error number for `mysql` (with its `SQLSTATE`), `sqlserver`, and
  `snowflake` (with its `SQLSTATE`);
- the code for `clickhouse`;
- the `ORA-` number for `oracle`.

For example:

```text
collector jobs sql failed: running the statement: the database answered SQLSTATE 42P01; its message is in the exporter's log (on db1.example.com:5432)
collector jobs sql failed: connecting to mysql at db1.example.com:3306: the database answered error 1045 (SQLSTATE 28000); its message is in the exporter's log
```

**The line of the statement.** The log and the debug report also say where in
the statement the error is, when the database says so, and its hint:

```text
running the statement: ERROR: column o.totl does not exist (SQLSTATE 42703), at line 47, column 16 of the statement; hint: Perhaps you meant to reference the column "o.total". (on db1.example.com:5432)
```

- `postgres`, `vertica` and `oracle` give the line and the column, and
  `postgres` and `vertica` the hint. `sqlserver` gives the line, which for an
  error while the statement runs is the one it begins on.
- `mysql`, `clickhouse` and `snowflake` name a line in the message itself, for
  the errors they have one for, such as MySQL's syntax errors.
- Lines are counted from the statement's first. For a statement in a file they
  are the file's, and the error says `of the statement file`.
- A statement written as a folded block (`>`) is one line to the database, so
  write a long one as a literal block (`|`), which keeps its lines, and its
  `--` comments from taking in the rest of it.
- The [Collectors page](DEBUGGING.md#debugging-collectors) marks the line in
  its editor.

A failure that is not the database's answer, such as a refused connection,
a failed TLS handshake or the scrape's deadline, is reported as it is. So is
a failure of `snowflake`'s driver itself, whose errors are numbered from
260000.

Each `sql` collector has these self-metrics, and no per-request series (see
[Self-metrics](SELF-METRICS.md)):

| Family | Type | What |
| --- | --- | --- |
| `http_exporter_sql_connections` | gauge | Connections its pools have open, in use or idle, to every target, those of pools a reload closed while scrapes were using them among them. |
| `http_exporter_sql_idle_connections` | gauge | Connections its pools keep idle. |
| `http_exporter_sql_targets` | gauge | Targets it has pools open for, each server or account once whatever databases and accounts it reached there, and a static target with settings of its own once more. |
| `http_exporter_sql_connects_total` | counter | Connections it made; one that keeps rising is connections made again and again. |
| `http_exporter_sql_keepalive_failures_total` | counter | Failed pings, with `keepalive.check: ping`, an idle connection found broken as it was taken to be pinged counted as one. |
| `http_exporter_sql_limit_waits_total` | counter | Scrapes that waited at `max_per_target`. |
| `http_exporter_sql_limit_failures_total` | counter | Scrapes that failed at `max_per_target` or `max_targets`. |
| `http_exporter_sql_rows` | gauge | Rows its last successful statement returned; with the [`details` group](SELF-METRICS.md#groups) alone, off by default. |

A [debug probe](DEBUGGING.md#debug-probes) shows the statement in its
request section: the driver, the server and the database, the account,
whether the connection was made for the probe or kept, and how many values
were bound. It never shows the password, the values or the statement's
text. Its response section shows the rows as the JSON above:

```text
Requests
  1. QUERY postgres://db1.example.com:5432/app -> returned 2 rows of the columns state, jobs
     Sql-Args: 1
     Sql-Connection: reused
     Sql-Database: app
     Sql-Driver: postgres
     Sql-User: metrics
```

With [per-request self-metrics](SELF-METRICS.md#per-request-self-metrics)
a statement is labelled with that `driver://host:port/database` URL, with
the database's placeholders kept as they are, and `http_method="QUERY"`.

## Building with more drivers

The default build and the image include `mysql`, `postgres` and
`sqlserver`. `oracle`, `clickhouse`, `snowflake` and `vertica` are built in
when requested with `SQL_DRIVERS`, a comma-separated list:

```sh
make build SQL_DRIVERS=oracle,snowflake            # bin/prometheus-universal-exporter
docker build --build-arg SQL_DRIVERS=clickhouse .
```

`SQL_DRIVERS` goes with `REQUEST_TYPES` (see
[Choosing request types at build time](CONFIGURATION.md#choosing-request-types-at-build-time))
when that names `sql`, and is refused with a `REQUEST_TYPES` that leaves out
`sql`. A build without the `sql` type links no driver at all. The drivers
are most of the type's size. Built with `-trimpath -ldflags="-s -w"`, as the
image is, the exporter is 23.7 MB without `sql`, 29.8 MB with its three
default drivers, and 76.0 MB with all seven, Snowflake's driver being by far
the largest. A collector that names a driver that the build does not have is
refused when the configuration loads:

```text
collector "warehouse" uses sql driver "snowflake", which this build does not include; it was built with: mysql, postgres, sqlserver. Build with SQL_DRIVERS=snowflake (make build SQL_DRIVERS=snowflake, or the image's SQL_DRIVERS build argument)
```

`--version`, the startup log and the `sql_drivers` label of
`http_exporter_build_info` name the drivers that a build has. For a build
without the `sql` type, `--version` and the label say nothing about drivers.

## Limitations

- **SQL Server and Snowflake have no read-only transaction.** The exporter
  refuses a statement that is not a query by its text instead (see
  [The statement](#the-statement)), and rolls SQL Server's back. What a query
  calls is not in its text, so their accounts must be able only to read. No
  stored procedure can be called.
- **A Snowflake result must come in one chunk.** Snowflake sends the first
  part of a result with the answer, and leaves the other chunks of a larger
  result at presigned cloud storage URLs. The exporter does not connect to
  those: they are not the account's host, and the target lists cannot allow
  them.
  - Such a statement fails immediately, instead of at the scrape's deadline:
    `running the statement: the statement's result came from Snowflake in
    more than one chunk, ...; return fewer rows or columns, with WHERE, GROUP
    BY or LIMIT, so that the whole result comes in one chunk`. Aggregate in
    the statement, so that it returns the few rows that a metric needs.
  - The exporter fails it when the answer naming the chunks arrives, before
    gosnowflake sees it, so that the driver never starts fetching them.
    gosnowflake (v1.19.1) can miss the signal of a failed chunk download. It
    would then wait for the chunk forever, past the scrape's deadline,
    holding the statement's connection and its place at `max_per_target`.
  - To detect this, the exporter reads each answer to a statement whole,
    including the result's first chunk, before the driver does, so it is
    briefly held twice: the exporter's copy and the driver's. That read is
    held to the response limit (below).
- **gosnowflake's own behaviour.** Its platform detection, which would ask
  the cloud metadata services and AWS STS which platform it runs on, is
  turned off (`SNOWFLAKE_DISABLE_PLATFORM_DETECTION=true`, set by the
  exporter). The build leaves out its native "minicore" library
  (`minicore_disabled`, which `SQL_DRIVERS=snowflake` adds), so it writes no
  library to a temporary directory or to `~/.cache/snowflake/minicore` at
  start. What remains is the driver's own behaviour: at start it creates an
  empty `~/.cache/snowflake` (or `$XDG_CACHE_DIR/snowflake`, or
  `$SF_TEMPORARY_CREDENTIAL_CACHE_DIR`) where it can, and stores nothing in
  it, because the exporter keeps no credential there. At the first
  connection it looks for an `sf_client_config.json` next to the executable
  and in the home directory, or at `$SF_CLIENT_CONFIG_FILE`, and logs as
  that file says.
- **Vertica's driver dials by itself**, taking neither a dialer nor a
  context.
  - The target's name and every address it resolves to are checked against
    the target lists before the connection, not the connection's address
    after it. A name that the exporter cannot look up fails the scrape then,
    `has to be looked up here to hold its addresses to the target lists
    before the driver, which dials by itself, connects`, because the driver
    would look it up itself.
  - Its TCP keepalives are the driver's own, and a connection that is not
    made by the scrape's deadline is left to finish and then closed.
  - The driver reads with no deadline. It would stop a statement only by a
    cancel request sent over a connection that it dials itself, after its
    own lookup, with no timeout, bypassing the target lists, and
    unencrypted whatever `tlsmode` says. The exporter therefore never lets
    it send one. At the scrape's deadline the scrape fails, `the vertica
    server had not answered when the scrape's deadline came`, and the
    connection is given up and closed when the driver's call returns, while
    the server runs the statement to its end. Bound it at the server, with
    the resource pool's `RUNTIMECAP`.
- **Vertica's driver does what the server asks of the exporter's files.**
  vertica-sql-go answers the server's file-transfer requests on any
  statement, prepared or not. The exporter cannot stop it, because the
  driver dials by itself and takes no connection that the exporter could
  watch.
  - A request to load a file makes it open whatever path the server names
    and send its contents.
  - A request to check files makes it report which paths exist and how large
    they are.
  - A request to load from standard input makes it read the exporter's.

  As a result, a server that answers at a `vertica` target can read any file
  the exporter's process can read: its credential files, a Kubernetes service
  account token, its configuration. Point `vertica` collectors only at
  servers you trust, in `allowed_targets` (see
  [Restricting targets](REQUESTS-CONNECTIONS.md#restricting-targets)), never at targets
  that a probe's caller may choose freely, and run the exporter with no more
  files readable than it needs. The driver is opt-in (`SQL_DRIVERS=vertica`),
  so a build without it has no such driver.
- **SQL Server routing is refused.** A server can answer the login by
  redirecting the connection to another server (Azure SQL's `Redirect`
  connection policy, or read-only routing in an availability group). That
  names a host that the target is not, and the exporter's dialer refuses the
  connection to it: the scrape fails with `the connection is to a host the
  request did not check`. Use Azure SQL's `Proxy` connection policy, or make
  the server that the connection is routed to the target.
- **Vertica's driver logs by itself.** Its warnings and errors go into the
  exporter's log, as lines with `sql_driver` `vertica`, at their own level,
  not to stdout or to the file that `VERTICA_SQL_GO_LOG_FILE` names.
  `VERTICA_SQL_GO_LOG_LEVEL` still sets how much it logs.
- **Snowflake's driver logs by itself** too. Its errors go into the
  exporter's log, not to stderr, as lines with `sql_driver` `snowflake`, at
  their own level, and with the passwords and tokens that it masks masked.
  An `sf_client_config.json` that it finds (above) redirects them as it
  says. Two of its errors are logged at debug level, because the scrape's own
  failure explains what happened:
  - for a statement whose result came in more than one chunk, which the
    exporter fails (above): `error: 262000 (08006): the statement's result
    came from Snowflake in more than one chunk, ...`;
  - for an answer larger than the response limit (below): `error: 262000
    (08006): the statement's result came from Snowflake larger than the
    exporter's response limit`.
- **A row is read before `max_response_bytes` sees it.** The limit counts
  the values as a driver hands them on, and a driver reads a row, at least,
  whole before it hands any of it on. Where a driver can be told, the
  exporter bounds what it reads by the limit:
  - `postgres` refuses a message from the server that is larger than the
    limit plus 1 MiB (the extra is for a row's lengths and `NULL`s, a wide
    result's description, and a long error message). That includes a row
    with all its values. It refuses it by its length alone, before reading
    it, and closes the connection: `the server sent a message larger than
    the response limit of 1048576 bytes and the 1048576 bytes the protocol
    is allowed beside it, as a row too large for the limit is; return
    smaller values, or raise
    limits.max_response_bytes`. Unbounded, pgx would read a message of up to
    1 GiB.
  - `sqlserver` sets `TEXTSIZE` to twice the limit plus two bytes on each
    connection, when it is made and before each use, which costs a round
    trip. The server cuts a longer `varchar(max)`, `nvarchar(max)`,
    `varbinary(max)`, `text`, `ntext` or `image` value there. A cut value is
    still over the limit as the exporter reads it (`nvarchar` text is two
    bytes per character as sent), so the scrape fails by the limit and never
    hands on a cut value. Other values are at most 8000 bytes, except `xml`
    and CLR types such as `geography`, which `TEXTSIZE` does not cover and
    which the driver reads whole.
  - `mysql` reads a row whole, as long as the server sends it, which the
    server's `max_allowed_packet` bounds (64 MiB by default, 1 GiB at most).
    The driver cannot be told less: its own `maxAllowedPacket` bounds only
    what it sends. Nor can the exporter read the packets' lengths on the
    connection that it gives the driver, as it does for `postgres`'s
    messages. With `tls`, the driver starts TLS itself on that connection,
    and the packets are inside it, where only the driver sees them. A bound
    that held without TLS but not with it is not offered.
  - `snowflake`'s answer to a statement holds the result's first chunk (the
    only one that the exporter takes, above). The exporter reads it before
    the driver sees it, and that read is held to the limit:
    - an answer whose `Content-Length` exceeds the limit is refused unread;
    - one without a `Content-Length` is refused once a byte beyond the limit
      has been read;
    - a gzipped one, however small, is refused once a byte beyond the limit
      has been decompressed, without decompressing further, so that a gzip
      bomb costs no more than the limit.

    The scrape fails immediately, as a limit, not with the driver's error,
    and the driver does not retry it: `running the statement: the
    statement's answer from Snowflake was larger than the response limit of
    1048576 bytes (decompressed, when it came gzipped), and was refused;
    return fewer rows or columns, with WHERE, GROUP BY or LIMIT, or raise
    limits.max_response_bytes`. A gzipped
    answer within the limit is passed to the driver decompressed. The
    exporter therefore holds one copy of an answer of at most the limit, and
    the driver another while it decodes it. What the driver builds from that
    copy as it decodes it (its rows, a string for each value) is the
    driver's, and the limit on the rows' values then applies as for every
    driver. The login and the driver's other requests, whose answers are not
    results, are not bounded.
  - `clickhouse` and `vertica` read a row, or a block of rows as their
    protocol sends it (`clickhouse`'s blocks), whole, with no bound set by
    the exporter.
- **No connection string.** A setting a driver has that no key or option
  above names cannot be set.

## Troubleshooting

| The scrape says | Do |
| --- | --- |
| `... uses sql driver "...", which this build does not include` | Build with `SQL_DRIVERS` naming it (see [Building with more drivers](#building-with-more-drivers)). |
| `connecting to postgres at ...: ... password authentication failed` | The account or its password; check `password_file`. |
| `... the database answered SQLSTATE 28P01; its message is in the exporter's log`, `... error 1045 ...`, `... error 18456 ...`, `... ORA-01017 ...` | The database refused the login: the account or its password; check `password_file`. Any other code: the message is in the exporter's log. |
| `request.password_file ... is empty` | The file is there and empty: the Secret's key, or its mount. |
| `running the statement: the statement's result came from Snowflake in more than one chunk, ...` | Return fewer rows or columns (see [Limitations](#limitations)). |
| `running the statement: the statement's answer from Snowflake was larger than the response limit ...` | Return fewer rows or columns, or raise `max_response_bytes` (see [Limitations](#limitations)). |
| `running the statement: ... read-only transaction`, `... READ ONLY transaction` | The statement writes; it ran read-only, as it always does where the database can. |
| `beginning the read-only transaction: ... function READ ONLY has only noop implementation in tidb ...` | The server is TiDB, which speaks MySQL's protocol but cannot make a transaction read-only, so the `mysql` driver refuses to run on it as it is. With `tidb_enable_noop_functions` on, as the message suggests, it accepts `READ ONLY` and ignores it: then the account's rights alone keep the statement from writing. |
| `request.statement is not a query, ...`, `request.statement declares a PL/SQL function in its WITH, ...` | An `oracle` statement must begin with `SELECT`, or `WITH` with no PL/SQL in it; a `sqlserver` one with `SELECT` or `WITH`, and a `snowflake` one with `SELECT`, `WITH`, `SHOW` or `DESCRIBE` (see [The statement](#the-statement)). |
| `request.statement holds COMMIT, which no query does, ...`, `request.statement holds {call}, ...` | A `sqlserver` statement is one query: remove the other statement, or write a name that is this word in brackets, `[commit]`. |
| `running the statement: the scrape's deadline came first` | The statement takes longer than the probe may; make it cheaper, or raise the probe's `timeout`. |
| `column 1 of the statement's result has no name` | Name the column with `AS`. |
| `the statement's result names column "..." twice` | Give one of them another name with `AS`. |
| `... holds binary data that is no UTF-8 text` | Return the column as text in the statement, its hexadecimal digits say. |
| `the statement returned more than request.max_rows` | Return fewer rows, with `WHERE`, `GROUP BY` or `LIMIT`, or raise `max_rows`. |
| `... has request.connections.max_per_target, ..., and none was free` | The collector's scrapes of the target hold every connection it may open; raise the limit, or the scrape's timeout. |
| `... pools open to ..., one for each database and account scraped there, each in use by a scrape` | Probes reach more of the target's databases or accounts at once than it keeps pools for, `max_per_target` or 64 without one; raise `max_per_target`, or probe fewer at once. |
| `request.private_key_file ... is encrypted` | Write the key unencrypted (see [Authentication](#authentication)). |

## Specification

This is the `sql` request type's section of § 5.1 of the [exporter
specification](SPECIFICATION-EXPORTER.md), on the type's own page, so that a
change to the type is a change to this page. Everything the request types
share — the registry and the rules every type is held to (§ 5.1), building
without a type, decoding, transforms, error policies, limits, caching,
static targets and exposition — is in the exporter specification, and a
section number here, such as § 42.14, is one of its sections. The sections
above are what a user reads of the type; this one holds what an
implementation MUST do.

A `sql` collector runs one statement on a database, the probe's `target`,
and MUST hand the rows it returns to the transforms as the values of a list
of objects, one a row, of its columns by name. Its keys:

| Key | Default | Rule |
| --- | --- | --- |
| `driver` | none | **Required**: `mysql`, `postgres`, `sqlserver`, `oracle`, `clickhouse`, `snowflake` or `vertica`, matched without regard to case or surrounding whitespace, by the loader and the schema alike. |
| `statement` | none | **Required**, not blanks alone. |
| `args` | none | Text, each MAY hold `{{param_...}}` placeholders. |
| `database` | none | Not blanks alone; MAY hold placeholders; not with `oracle`. |
| `service_name` | none | **Required** with `oracle`, refused with any other driver. |
| `username` | none | **Required**, not blanks alone, no control character. |
| `password_file` | none | A file read when a connection is made. |
| `private_key_file` | none | `snowflake` only, not beside `password_file`; one of the two MUST be set for `snowflake`. |
| `tls` | none | The `tls` block of § 4. |
| `options` | none | The driver's allow-listed options and values (below). |
| `max_rows` | `10000` | Not negative. |
| `limits.max_response_bytes` | `10MiB` | § 20. |
| `connections` | defaults | Below. |
| `allowed_targets`, `denied_targets` | none | § 26.1. |
| `retry` | — | `attempts`, `backoff`, `max_backoff`, `attempt_timeout` and `budget` (SPECIFICATION-EXPORTER.md § 3.2a): connecting alone MUST be retried, as [Retrying connections](REQUESTS-RETRIES.md#retrying-connections) says; its other keys MUST be refused. |

- **Drivers.** `mysql` (go-sql-driver/mysql), `postgres` (pgx, through its
  `database/sql` adapter) and `sqlserver` (go-mssqldb) MUST be built in with
  the type. `oracle` (go-ora), `clickhouse` (clickhouse-go), `snowflake`
  (gosnowflake) and `vertica` (vertica-sql-go) MUST be built in only with
  their `sql_driver_<name>` tag as well as the type's. Each driver MUST live
  in `internal/fetch/sql/sqldriver_<name>.go`, the one file that imports its
  module, in the type's package and, for an opt-in driver, under its tag. A
  collector naming a driver the build left out MUST be refused at load:
  `collector "x" uses sql driver "oracle", which this build does not include;
  it was built with: mysql, postgres, sqlserver. Build with SQL_DRIVERS=oracle
  (make build SQL_DRIVERS=oracle, or the image's SQL_DRIVERS build
  argument)`. `--version`, the startup log line and
  `http_exporter_build_info` (§ 22.0d) MUST name the built drivers; of a
  build without the type, `--version` MUST say nothing of drivers.
- **Target.** The target MUST be the server alone: `host` or `host:port`, an
  IPv6 address in brackets, the driver's port when it names none (5432
  postgres, 3306 mysql, 1433 sqlserver, 1521 oracle, 5433 vertica, 9000
  clickhouse native, 9440 with `secure`, 8123 http, 8443 with `secure`); a
  `snowflake` target MUST be an account identifier, reached at
  `<account>.snowflakecomputing.com:443`. A target holding a scheme, a user,
  a path or a query MUST be refused, `400` for a probe, so that no probe
  names a database, an account or an option the configuration does not. A
  target ending in a colon with no port after it MUST be refused, a static
  target's at load and a probe's on the scrape, before any connection. An
  IPv6 address MUST keep its brackets wherever the target is written again,
  with a port or without. The target is required. The policy (§ 26.1) MUST hold the host's name before a
  connection and, through the exporter's dialer, every address a connection
  reaches, for every driver whose driver takes a dialer; for `vertica`,
  which takes none, the name and every address it resolves to MUST be held
  before the connection, a name whose addresses cannot be looked up MUST
  fail the scrape before it, as the driver would look it up itself, and the
  documentation MUST say so. The `vertica` driver answers a server's
  file-transfer requests (load a file, check files, load from standard
  input) on any statement, which the exporter, not holding the connection,
  cannot refuse: the documentation MUST say that a server at a `vertica`
  target can read any file the exporter's process can, and that such
  collectors are to be held by `allowed_targets` to servers the operator
  trusts. The exporter's dialer MUST make TCP
  connections alone, refusing any other network a driver asks for (UDP to
  the SQL Server Browser) with a sentence saying so. `snowflake`
  MUST make no request to a host other than the account's: its platform
  detection (cloud metadata services, AWS STS) MUST be off, and a result's
  chunks after the first, at cloud storage URLs, MUST NOT be fetched; such a
  result MUST fail the scrape at once, not at the deadline, saying it came in
  more than one chunk and to return fewer rows or columns. The exporter MUST
  fail it from the account's answer naming the chunks, before gosnowflake
  sees the answer, so that the driver's chunk downloader never starts: it
  can miss the signal of a failed download and wait forever, past the
  scrape's deadline, keeping the connection and its place at
  `max_per_target`. A connection to
  the account that the policy refuses MUST fail the connection, or the
  statement it was made for, at once with the policy's refusal, though the
  driver would retry it until the deadline. A build with
  `snowflake` MUST carry gosnowflake's `minicore_disabled` tag, which
  `tools/request-type-tags.sh` MUST give with `sql_driver_snowflake`.
- **Credentials.** `password_file` and `private_key_file` MUST be read each
  time a connection is made, never at load; a file missing, unreadable or
  empty, a password holding a control character, and a key that is no RSA
  key in PKCS#8 or PKCS#1, or is encrypted, MUST fail the scrape naming the
  key and the file and never showing its content. The account and the
  password MUST reach the driver as written, whatever they hold (`:`, `@`,
  `/`, `%`, blanks); for `oracle`, whose go-ora would end the account at a
  `:` its own URL builder leaves unescaped, the exporter MUST build the URL
  itself. The TLS files MUST be read each time a connection is made, and
  that connection MUST use what was read for it; for `vertica`, whose
  driver takes its TLS settings by a registered name and keeps every name
  for good, a name MUST be held by one connection while it is made and
  then used again, so that the driver keeps no more names than connections
  were made at once. No inline password MUST be offered, and `passphrase_file` MUST be refused as a key of another
  type. `--dry-run` MUST read those files, and the TLS files, of every `sql`
  collector, and a static target's own credential file and TLS files, and
  warn of what a scrape would fail on, as for `sshfile`.
- **Options and TLS.** Each driver MUST take only its own options, refusing
  any other naming the ones it takes, and only the listed values of an
  option that has them: `postgres` `sslmode` (`disable`, `require`,
  `verify-full`) and `application_name`; `mysql` `tls` (`false`, `true`,
  `skip-verify`); `sqlserver` `encrypt` (`disable`, `false`, `true`,
  `strict`); `oracle` `ssl` (`false`, `true`); `clickhouse` `protocol`
  (`native`, `http`), `compress` (`none`, `lz4`, `zstd`) and `secure`
  (`false`, `true`); `snowflake` `warehouse`, `role` and `schema`; `vertica`
  `tlsmode` (`none`, `server`, `server-strict`). `sslmode`, `tls`, `encrypt`,
  `ssl`, `secure` and `tlsmode` say whether TLS is used; left out, a
  collector with a written `tls` block, an empty one (`tls: {}`) as much as
  one with keys, MUST use TLS, verified against `tls.server_name` or the
  target's host, and one without none
  (`snowflake` always uses TLS). A value of the option that does not verify
  the certificate MUST skip the verification; a written `tls` block, even an
  empty one, beside a value that uses no TLS, `tls.ca_file` or `tls.server_name` beside a value that does
  not verify the certificate (`postgres` `require`, `mysql` `skip-verify`,
  `vertica` `server`), saying to use the verifying value or leave them out,
  and `tls.server_name` for `oracle`, which sets the name itself, MUST be
  refused at load; `cert_file` and `key_file` MAY be set beside a value that
  does not verify. `sqlserver` with `encrypt` `false` or left
  out and no `tls` block MUST NOT verify the certificate of the login's TLS,
  and with a written `tls` block MUST verify it as the keys say, with the
  system roots for an empty one; unless `encrypt` is
  `disable`, a server answering that it does not support encryption MUST
  fail the scrape, saying to enable encryption on the server or write
  `encrypt: disable`, before the login is sent; and, unless `encrypt` is
  `strict`, whose answer comes inside TLS, a prelogin answer with an empty
  `ENCRYPTION` option, which the driver reads without checking, MUST fail
  the connection with a sentence saying so. `oracle` with `ssl` `true` MUST
  begin every connection with a TLS handshake: one go-ora would begin
  without TLS, as after a listener's redirect to an address with
  `PROTOCOL=TCP`, MUST be closed before anything is written on it, failing
  the connection with a sentence saying so. `clickhouse` with `secure`
  `true` MUST make the TLS handshake, with the collector's TLS settings, on
  the connection the exporter dials before the driver writes to it, on the
  native protocol as on `http`. A connection MUST be configured from the
  collector alone: environment variables and files a driver would read
  (every `PG*` variable pgx reads, and `.pgpass`) MUST change nothing,
  `PGSERVICE` aside, which pgx reads whatever it is told and which MUST
  fail the connection saying to unset it, and a driver MUST
  NOT connect through a proxy: `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`
  MUST change nothing for `clickhouse` on `http` or for `snowflake`.
- **Read-only and one statement.** The statement MUST run in a read-only
  transaction where the driver offers one — `postgres`, `mysql` and `vertica`
  through `database/sql`'s read-only transaction, `mysql` on a connection
  whose every transaction is made read-only first (`SET SESSION TRANSACTION
  READ ONLY`, once, a server's refusal of it ignored), so that a statement
  that ends the transaction writes nothing either, `oracle` after `SET
  TRANSACTION READ ONLY` — rolled back afterwards, and for `clickhouse` with
  the setting `readonly=1`. `sqlserver`, whose driver refuses a read-only
  transaction, MUST run it in a transaction always rolled back afterwards,
  and `snowflake` MUST run it as it is, each refusing at load a statement that
  is not a query, below; the documentation MUST require an account that can
  only read of both. `args` MUST be
  sent as values, never as SQL: bound to the statement's native placeholders
  at the server by every driver but `clickhouse`, whose driver writes each
  into the statement quoted as a literal of its type, and the documentation
  MUST say which. `statement_file` MUST name, in place of `statement`, the
  file the statement is read from when the configuration loads and at each
  reload; both written with something other than `""` MUST be refused,
  `""` being the key left out, and neither but on the Collectors page's
  playground, which makes no request. It MUST be refused at load: with
  blanks alone or around it, with a placeholder, with a NUL, or relative;
  a file missing, unreadable or no regular file — a named pipe MUST be
  refused without being opened —, over 1 MiB, not UTF-8 or holding a NUL
  byte, of blanks alone once a UTF-8 byte order mark and the blanks around
  it are taken off, or holding a `{{param_...}}` placeholder; and a
  statement the driver's own check refuses (`oracle`, `sqlserver`, `snowflake`, `vertica`) MUST be refused
  naming the file. A symbolic link MUST be followed. The text read MUST be
  part of the collector's definition, so that a reload names the collector
  changed and its cached results are not reused; a load that opens no file
  (the target allocator's) MUST check the key without reading the file.
  `arg_types` MUST give each arg, by its place, the type it
  is bound as — `text`, the default, as written; `int`, Go's `int64` of a
  decimal whole number, a sign allowed; `float`, a finite `float64` of a
  decimal number, no hexadecimal float, underscore, `Inf`, `NaN` or number
  past the range; `bool`, `true` or `false` in any case — handed to the
  driver as that Go value. It MUST be refused at load without `args`, with
  another count of types than of args, or with a type other than those four
  as written; an arg of a type but `text` with no placeholder, or whose
  placeholders all have defaults, MUST be refused at load when it, filled
  with the defaults, is not of its type; and one a probe's parameters fill
  MUST be checked when they are, a value not of its type answered `400`
  before the server is asked and refused in a static target's `params` when
  its file loads. `statements` MUST run, in place of `statement`,
  `statement_file`, `args` and `arg_types`, which beside it MUST be refused
  at load, up to 16 entries of a `name` — letters, digits and `_`, not
  beginning with a digit, unique among the collector's —, a `statement`
  or, in its place, a `statement_file` held to the rules of the one above,
  and its own `args` and `arg_types`, held to the rules of the one
  statement's, each placeholder of a `statement` refused naming its entry:
  in order, on one connection of the pool, each in a transaction of its
  own ended before the next begins, as the one statement's; `max_rows` MUST
  hold each, and the response limit their rows together. The first that
  fails MUST fail the scrape, `request.statements[<i>], <name>:` before its
  error, the rest not run. The document MUST be an object of each one's rows
  by its name, a `csv` transform MUST be refused at load beside it, and
  `http_exporter_sql_rows` MUST count all of their rows; a debug report MUST
  show each as a request, `Sql-Statement` its name, the connection of each
  after the first `reused`. An `oracle` statement that is not a query MUST be
  refused at load, since DDL and PL/SQL commit the read-only transaction and
  write: one whose first word, after blanks, comments and opening
  parentheses, is neither `SELECT` nor `WITH`, in any letter case, and one
  whose `WITH` declares a PL/SQL `FUNCTION` or `PROCEDURE`; the
  documentation MUST say that a stored function a query calls can still
  write. A `sqlserver` statement MUST be refused at load when, outside
  strings, quoted identifiers and comments, its first word after blanks and
  `;` and opening parentheses is neither `SELECT` nor `WITH`, a `;` is
  followed by anything but blanks, comments and `;`, or it holds a reserved
  word that begins a statement that writes, runs another or ends the
  transaction, also straight after a number (`1COMMIT`), or a `{call`. A
  `snowflake` one MUST be when its first word, or that of a part of a `->>`
  chain, is none of `SELECT`, `WITH`, `SHOW`, `DESC` and `DESCRIBE`, a `;`
  is so followed, or a `WITH` declares a procedure. A `vertica` statement its driver would not prepare, and
  so would write the values into, doubling a `'` and leaving a `\` as it
  is, MUST be refused at load: any `COPY`, its first word as the driver
  reads the text (outside quotes, quoted identifiers, `--` and unnested
  `/* */` comments and dollar quotes, as written and as its lexer rewrites
  it) or as the server does (after blanks and comments, nesting or not),
  the message of a `COPY ... FROM LOCAL` saying that it reads a file of the
  exporter's host at every scrape and is sent with its values written into
  it; and a statement the driver takes for a function's DDL or an `EXECUTE`
  grant on one (`CREATE`, `ALTER` or `DROP FUNCTION`, `GRANT` or `REVOKE
  EXECUTE ON FUNCTION`, by its own `UDSFAnalyzer`). The driver's URL MUST
  set `use_prepared_statements=1`, which no option overrides;
  `postgres` MUST send every statement with the extended protocol, `mysql`
  MUST NOT allow several statements in one, and a `vertica` statement holding
  a `;` followed by anything but blanks and comments, outside quotes, quoted
  identifiers, comments and dollar quotes, which its driver would run as
  several, MUST be refused at load — decided by the exporter's own reading,
  which knows no blocks, as well as by the driver's splitting, since the
  driver sends a statement whose `;` it takes to stand in a `BEGIN ... END`
  or similar block to the server whole, and the server runs every part. The
  exporter's reading MUST count the most statements of any way the server
  may read the text as well as the driver's: a `$` inside a word as part of
  it, not the start of a dollar quote; a `\` in an `E'...'`, and in every
  `'...'` with `standard_conforming_strings` off, escaping the next
  character; block comments nesting or not; and only ASCII white space as
  blank. A `vertica` statement the driver's lexer fails on (a `?` right
  after a quote it begins a string at, which panics it) MUST be refused at
  load, never panic the load. A `{{param_...}}` placeholder in
  `statement` MUST be refused at load; one in `database` MUST be filled only
  with letters, digits and `_ - . $`, refused otherwise before anything is
  sent, and a default of one, or a clock placeholder's format, that is no
  such name MUST be refused at load, as a default its place cannot write
  is everywhere (§ 42.10b).
- **Deadline.** The connection and the statement MUST run within the probe's
  deadline, which the driver cancels the statement at; a statement still
  running then MUST fail the scrape saying the deadline came first.
  `clickhouse` on `http` MUST send the setting
  `cancel_http_readonly_queries_on_client_close=1` with every request, so
  that the server stops a statement whose request the driver ended.
  `vertica`'s every call on a connection MUST return by its context's end,
  the connection then given up and closed once the driver's call returns,
  and the driver MUST NOT be given a context that ends, so that it sends no
  cancel request of its own (over a connection it dials itself, past the
  target lists and unencrypted); the documentation MUST say that the server
  then runs the statement to its end. A driver that panics MUST fail the
  connection, the statement or the keepalive ping it panicked in, never the
  process, in `database/sql`'s goroutine that opens connections too, and a
  panic while connecting MUST leave no place at `max_per_target` taken.
  Every call `database/sql` makes on a connection, its transactions and
  statements — in its goroutines that close a connection past its lifetime
  or idle time and roll back a transaction whose context ended, too — MUST
  turn a panic into an error joined with `driver.ErrBadConn`, so that the
  connection is closed; the connection that does so MUST be what the
  driver's is to `database/sql`, running statements, resetting its session
  and saying whether it is valid exactly when the driver's does, and doing
  as `database/sql` would without the rest, and the exporter's own use of
  the driver's connection (`Conn.Raw`) MUST reach the driver's.
  `postgres` MUST also set `statement_timeout` to the time left, in the
  transaction; `mysql` MUST set `max_execution_time` to it on MySQL 5.7.8
  and later and `max_statement_time` on MariaDB 10.1.1 and later, by the
  version the server gives when asked once on each connection, with the
  session's time zone and `sql_select_limit`, or, of a server that refuses
  those, alone (`SELECT VERSION()`, MariaDB's `5.5.5-` prefix skipped), and nothing on an older
  server or one whose version reads as neither, so that no scrape is
  refused over a variable the server does not know; a server that refuses
  the variable as unknown (MySQL's error 1193) MUST have the statement run
  without it, in a new read-only transaction, and MUST NOT be set it again
  on that connection, any other refusal failing the scrape; and `sqlserver` MUST
  set `LOCK_TIMEOUT` to it, in the transaction: each in milliseconds, a
  millisecond at least, MariaDB's in seconds to the millisecond. The server
  ending the statement at its limit (postgres's SQLSTATE 57014 statement
  timeout, MySQL's error 3024, MariaDB's 1969, SQL Server's 1222) MUST be
  reported as the deadline coming first though the scrape's own deadline is a moment away. `postgres`'s cancel request MUST go through the exporter's dialer,
  under the policy, to the address the statement's connection reached, and
  to no other.
- **Whole answers.** `mysql` MUST take a server's `sql_select_limit` off each
  connection, a refusal of it ignored, and `clickhouse` MUST send `throw` as
  every `..._overflow_mode` that has a statement past a limit answered in
  part, so that an answer cut short by the server fails the scrape.
- **Rows.** Integers and floating-point numbers MUST be numbers, a 32-bit
  float the shortest decimal that is that float, whether the driver widens it
  to 64 bits or not, and a MySQL `BIT` its whole number; the text of
  a column of a numeric type, a decimal (Snowflake's `FIXED` and `DECFLOAT`
  included), the number it writes, or its text
  when it writes none; a boolean 1 or 0; a date or a timestamp its Unix time
  in seconds with the fraction, one that holds no time zone read as UTC, and
  a MySQL zero date as a `NULL`; a MySQL `TIMESTAMP` of a session whose time
  zone is not UTC the instant it is, which the server MUST be asked on the
  same connection, the session's zone left as it is; a time of
  day (`TIME`, `TIMETZ`, ClickHouse's `Time` and `Time64`), whether the
  driver gives it as a time, as text or as a duration, the seconds since midnight with the fraction, as
  its clock reads where it was written (a MySQL `TIME`, a duration, MAY be
  negative or past 24 hours), a type the driver names by a number being
  read by its name (pgx names PostgreSQL's `timetz` `1266` and `money`
  `790`); a UUID its text, SQL Server's `UNIQUEIDENTIFIER` as the server
  writes it; ClickHouse's integers of any width, `LowCardinality(Nullable)`
  and `Dynamic` values as any other of their value, and an array of its
  refused naming the column; text and UTF-8 binary data text; binary data
  that is no UTF-8 MUST fail the scrape naming the column; and `NULL` MUST
  leave the column out of its row; a column `NULL` in every row MUST still
  be one the response has, a `csv` rule reading it as a column `NULL` in
  some rows. A column without a name and a name given to two columns MUST
  fail the scrape. More than `max_rows` rows, and rows whose values hold more
  than the response limit — text and binary values by their length, every
  other value as 8 bytes, each with its column's name's length, a `NULL`
  nothing — MUST fail the scrape as a limit, the statement
  ended before its rows are closed so that the driver reads none of the
  rest. A driver reads a row whole before the limit sees any of it, so the
  limit MUST bound what a driver reads of the server at once where the
  driver can be told: `postgres` MUST refuse a message from the server
  larger than the limit and 1 MiB beside it from its length, before reading
  it, failing the scrape as a limit in the limit's words (`the server sent a
  message larger than the response limit of N bytes ...`), where pgx would
  read one of up to 1 GiB; `sqlserver` MUST set `TEXTSIZE` on each
  connection, when it is made and before each use, to twice the limit and two
  bytes, so that the server cuts a longer `varchar(max)`, `nvarchar(max)`,
  `varbinary(max)`, `text`, `ntext` or `image` value, a cut value being over
  the limit as read and so never handed on; `snowflake`'s answer to a
  statement, or to the driver's ask for a statement's result, which the
  exporter reads before the driver (below), MUST be read to the limit and no
  further: one whose `Content-Length` passes the limit refused unread, one
  without once a byte past the limit is read, and a gzipped one once a byte
  past the limit is decompressed, without decompressing further. Such an
  answer MUST fail the statement at once as a limit, in the limit's words
  (`the statement's answer from Snowflake was larger than the response
  limit of N bytes ...`), the driver given an answer it neither retries nor
  reads a result from, and the exporter MUST keep no more than one copy of
  at most the limit of an answer it has read, a gzipped one within the limit
  handed to the driver decompressed and its gzipped copy let go of. What no driver can be told — a `mysql` row, up to
  the server's `max_allowed_packet`; a SQL Server `xml` or CLR-type value;
  `clickhouse`'s and `vertica`'s rows and blocks of rows; what gosnowflake
  builds as it decodes the bounded answer — is read before the limit
  applies, and SQL.md MUST say so. The rows MUST be read by a `csv` transform by column name, one row
  at a time as a CSV file's with a header, and by `jq`, `yq` and `python` as
  the list; `decoder.type` other than its default, any other transform and
  any other `decoder` setting MUST be refused at load, with no warning that the
  decoder is left to each response. The answer has no status.
- **Connections.** A collector MUST keep its connections to a target in a
  pool of its own, one for each target and connection settings — account,
  credential files, database, options, TLS settings, `connections`, target
  lists — shared with no other collector. `connections` holds
  `max_per_target` (`2`, `0` for no limit), `max_idle_per_target` (`1`, `0`
  for none), `max_targets` (`50`, `0` for no limit), `idle_timeout` (`5m`,
  `0` keeps), `max_lifetime` (`1h`, `0` for ever) and `keepalive`, its
  `interval` (`30s`, `0` or at least `1s`) and `check` (`tcp` or `ping`); no
  count or duration MAY be negative. The limits MUST be of targets, not
  pools: a target is the server, `host:port`, or the Snowflake account, with
  the connection settings, so that the pools of the databases and accounts a
  collector reaches on one server are one target's, and a static target
  whose `connections` change a setting is a target of its own. The
  connections open to a target, in use or idle, across its pools, MUST NOT
  be more than `max_per_target`: a scrape that would make one more MUST
  first close an idle connection of another of the target's pools, and a
  scrape that finds `max_per_target` connections in use MUST wait within its
  deadline, counted as a limit wait, and fail naming the limit when the
  deadline comes first, counted as a limit failure. A target MUST keep no
  more pools than `max_per_target`, and no more than 64 without one: a
  scrape that needs another pool at the limit MUST close the target's pool
  used longest ago that no scrape uses, and fail, counted as a limit
  failure, when every one is in use. The connections kept idle MUST be held
  to `max_idle_per_target` across the target's pools: a connection given
  back while they keep that many MUST be closed. A scrape of another
  target at `max_targets` MUST close the pools of the target used longest
  ago that no scrape uses, and fail, counted as a limit failure, when every
  target is in use. `check: tcp` MUST set TCP keepalives at the
  interval on the connections the exporter dials, and any other check or an
  interval of `0` none, though the driver would switch them on (`mysql`);
  `check: ping` MUST ping
  every idle connection of each pool every interval, a failed ping counted,
  and a ping MUST NOT count as a use to `idle_timeout`: a connection no
  scrape has had for `idle_timeout` MUST be closed, not pinged. Each ping
  MUST hold one of the target's places at `max_per_target` while it pings,
  taken without waiting, the connections pinged no more than the places
  free, and the pings MUST be skipped for the interval, nothing counted,
  when the scrapes hold every place or the interval is over before an idle
  connection is taken; they MUST NOT make a connection, and MUST be given the
  interval to answer in, one that does not answer by then counted as a
  failed ping. A connection taken from a pool's idle ones whose
  transaction fails to begin was ended while it was kept, as by
  PostgreSQL's `idle_session_timeout` or an administrator, whose message
  the driver reads as the answer to `BEGIN`: nothing of the statement was
  sent, so the scrape MUST close it and take another, at most twice, and
  MUST fail only with what a connection made for it says; a statement that
  fails once its transaction began MUST NOT be run again. A static target MAY set each key but `max_targets`, which
  MUST be refused there, by the loader and the schema, replacing the
  collector's key by key. A reload MUST close the pools of a collector it
  removes or whose connection settings it changes, and the shutdown every
  pool: a closed pool MUST no longer be used by a new scrape, while the
  scrapes using it, running a statement or waiting at `max_per_target`, MUST
  finish on it, the pool closed when the last is done; their connections
  MUST be counted as the collector's while it is configured, and not after a
  later reload removes it. A driver's closing of a connection MUST NOT be
  waited for under a lock other scrapes or the self-metrics take, nor by a
  scrape past its deadline. The end of a statement (closing its rows,
  rolling back its transaction) MUST be bounded by the scrape's deadline,
  or a grace of 100 ms when the deadline has passed when it begins: when
  the bound comes first, the scrape MUST answer the rows it read, the
  connection MUST be closed and never given back to its pool, its network
  connections closed where the exporter dialed them, and it MUST hold its
  place at `max_per_target` until it is closed. A connection the exporter
  dialed whose driver has not returned 100 ms after the scrape's deadline,
  while it connects, begins, runs the statement or reads its rows, or after
  the end of a keepalive's ping, MUST have its network connections closed
  under the driver, and MUST be closed, not given back; a driver's closing of
  a connection that waits on the server MUST be ended in the same way after
  1 s. A statement's transaction
  MUST be rolled back by the scrape at the statement's end, and MUST NOT be
  rolled back, nor its connection closed, by database/sql on its own when
  the scrape's context ends, while the scrape still holds the connection;
  the transaction's BEGIN MUST still be bounded by the scrape's deadline. A
  connection whose transaction was open when the scrape's context ended (its
  deadline, or the statement ended before its rows were all read) MUST then
  be closed, not given back, unless its driver's connection both resets its
  session and says whether it is valid.
- **Static targets** MAY set `timeout`, `retry`, `username`, `password_file`,
  `private_key_file` (either credential file replacing the collector's),
  `tls` and `connections`; `params` fills the placeholders of `args` and
  `database`. A
  `{{` in a static target's `username`, `password_file` or
  `private_key_file` MUST be refused at load, by the loader and the schema,
  as `sshfile`'s are. A target's `tls` (§ 42.14) MUST be held at load to
  what the driver honours with the collector's `options`, as the
  collector's is, and MUST be part of the key of the target's pool.
- A driver's own log (`vertica`'s and `snowflake`'s) MUST go into the
  exporter's log at its level, with `sql_driver` naming the driver, never to
  stdout, stderr or a file of the driver's own unless gosnowflake's client
  configuration file (`sf_client_config.json`) names one. gosnowflake's
  error for a statement the exporter fails for a result in more than one
  chunk MUST be logged at debug, the scrape's failure saying what happened;
  its other errors MUST stay errors. A server's answer
  routing a `sqlserver` connection to another host MUST be refused by the
  exporter's dialer, and the documentation MUST say so.
- An error the database answered — the server's own error, wherever the
  exporter met it: connecting and authenticating, beginning the read-only
  transaction and its setup statements, the statement, and reading the rows
  — MUST be the operator's alone: the log, and with `web.ui.debug: full` a
  debug probe's report and the status page, MUST show its whole text, and a
  probe's caller MUST be answered, in its place, `the database answered
  <code>; its message is in the exporter's log`, the rest of the failure's
  text (the step, the server) as it is. After an error of the statement, that
  whole text MUST say the line of the statement it is on, `, at line <n>,
  column <n> of the statement`, or `of the statement file` with the file's
  line, where `postgres`, `vertica`, `oracle` or `sqlserver` (the line alone,
  and not for one in a procedure) reports the place beside its message, and
  then the server's hint, `; hint: <hint>`. The code MUST be the one the
  database documents: `SQLSTATE <state>` for `postgres` (pgconn's
  `PgError`) and `vertica` (`VError`), `error <number>` for `mysql`
  (`MySQLError`, followed by ` (SQLSTATE <state>)` when the server sent
  one) and `sqlserver` (`mssql.Error`), `code <number>` for `clickhouse`
  (`proto.Exception`), `ORA-<5 digits>` for `oracle` (go-ora's
  `network.OracleError`), and `error <6 digits>` followed by ` (SQLSTATE
  <state>)` when there is one for `snowflake` (`SnowflakeError`, but for
  the driver's own, numbered from 260000 to 279999). A failure that is not
  the server's answer — a dial, TLS, policy or protocol failure, the
  scrape's deadline, the response limit — MUST be answered as before. The
  marked error MUST still be what it was to `errors.Is` and `errors.As`, so
  that the server's statement timeout is still the scrape's deadline and a
  message over the limit still the limit's failure, and the server MUST be
  named after the failure unless the caller's text names it.
- A failed statement MUST be reported in the `sql` stage, naming the server.
  A debug probe's request section MUST show `QUERY`,
  `driver://host:port/database` (the service for `oracle`), the database
  escaped as a URL's path is, as `localfile`'s file is, the account,
  whether the connection was new or kept, and the number of bound values,
  and never a credential, a bound value or the statement's text; the
  outcome MUST name the rows and the columns. The per-request `url` label MUST
  be that URL, with the database's placeholders as written, and
  `http_method` MUST be `QUERY`.
