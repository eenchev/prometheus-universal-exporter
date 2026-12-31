### What changed for you

- `server.debug`, `server.statusRefresh` and `allocator.showGone` are gone.
  Set `web.ui.debug`, `web.ui.status_refresh` and `web.ui.show_gone` in
  `config.yaml` instead. A release that still sets one fails to render.

### New

- With `server.configWatchInterval`, or with the target allocator, a change of
  `web.ui` alone rolls no pod: the pods switch their web pages and debug tools
  in place
  ([Switching the web pages](charts/prometheus-universal-exporter/README.md#switching-the-web-pages)).
