### What changed for you

- The settings of the web pages moved from flags into the configuration,
  under `web.ui`. `--web.debug=full` is now `web: {ui: {debug: full}}`,
  `--web.status-refresh` is `web.ui.status_refresh`, and the allocator's
  `--web.show-gone` is `web.ui.show_gone` of the configuration it serves. The
  three flags are gone, and an exporter or an allocator started with one
  stops.
- `web.ui.debug: dangerous` takes effect only in an exporter that starts with
  it. A reload that sets it gives `full`.
- A reload names `web.basic_auth`, `web.self_metrics` and `web.ui` among the
  settings it changed, instead of `web`.

### New

- The web pages and the debug tools can be switched on and off in a running
  exporter and allocator, by a reload of the configuration that touches
  nothing else. `web.ui.enabled: false` serves no pages, and
  `web.ui.debug_until` ends debugging at a time by itself
  ([Switching the pages on and off](docs/ENDPOINTS.md#switching-the-pages-on-and-off)).
