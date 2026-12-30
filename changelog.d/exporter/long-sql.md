### New

- The log and the debug report name the line of the SQL statement that a
  database refused, and its hint: `at line 47, column 16 of the statement;
  hint: Perhaps you meant to reference the column "o.total"`. For PostgreSQL,
  SQL Server, Oracle and Vertica; the others name a line in their own message
  where they have one. The Collectors page marks the line in its editor
  ([Errors](docs/SQL.md#errors-and-self-metrics)).
- Each entry of a `sql` collector's `statements` may name a `statement_file`
  in place of its `statement`
  ([Several statements](docs/SQL.md#several-statements)).
- The Collectors page colours a `sql` collector's statement as SQL.
