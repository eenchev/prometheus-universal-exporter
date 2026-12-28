### Fixed

- `off` without quotes in a values file works for `server.debug` and
  `server.statusRefresh`. YAML reads it as `false`, which the chart refused.
- `0` without quotes in a values file works for `server.configWatchInterval`,
  `server.probeTimeoutOffset`, `server.probeDefaultTimeout`,
  `allocator.settle`, `allocator.configWatchInterval` and
  `allocator.showGone`, as documented. The chart refused it.
- An invalid `server.configWatchInterval` fails rendering with the allocator
  too, where it was ignored.
