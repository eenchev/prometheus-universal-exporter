### Fixed

- *Paste a response* on the Collectors page works for a `sql` collector with
  several `statements`: it reads the object of each statement's rows that a
  run's *Response* shows. It took only a list of rows before, which such a
  collector's rules cannot read
  ([Several statements](docs/SQL.md#several-statements)).
