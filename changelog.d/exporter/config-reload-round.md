### Fixed

- A reload that changes only settings, such as `otlp` or `web`, no longer says
  `no changes` in the log and on the start page: both name the settings that
  changed ([What a reload changed](docs/RUNNING.md#what-a-reload-changed)).
- A reload that adds, removes or renames an entry of `secret_stores` no longer
  fails the scrapes that read a secret at that moment.
- A reload that changes or removes an entry of `secret_stores` closes its
  connections to the store. Each such reload left some open for a minute and a
  half.
- An exporter started with more static targets than one of its caches holds
  otherwise keeps room for all of them from its start. It did so only after the
  first reload, and until then could log in, connect or read a schema again at
  each scrape.
