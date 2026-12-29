### What changed for you

- A login with [`keep_file`](docs/AUTHENTICATION.md#keeping-the-token-across-restarts)
  holds a lock on a hidden file beside it while it runs, and a shutdown waits
  for it within `--web.shutdown-timeout`.

### Fixed

- Exporters that share a login's `keep_file` on one volume no longer send the
  same refresh token twice, nor drop each other's logins from the file.
  Before, an identity provider that takes each refresh token once locked them
  out.
- Of two `keep_file`s that hold a refresh token of the same login, the newer
  token is sent after a restart; before, the older one could be, and replaced
  the newer.
- A `keep_file` that could not be read for a while no longer brings a used
  refresh token back.
- A value that `refresh_steps` replaced is kept when a later one of the steps
  fails, and when the write of `keep_file` failed.
- A refresh token answered while the exporter shuts down is written before it
  exits.
- What reads as a credential is now masked whole in response excerpts in the
  log, the probe's answer, the pages and the traces: a quoted value with
  blanks or punctuation in it, a list, an `Authorization` header of any
  scheme, every pair of a `Cookie` header, an HTML form's inputs, and JSON
  escaped in an HTML page.
- An exporter in [allocator mode](docs/ALLOCATOR.md) that starts from its
  cached configuration no longer scrapes static targets before it knows it is
  in that mode.
