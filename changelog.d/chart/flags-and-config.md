### What changed for you

- Values follow the exporter's renamed flags, and the old ones are refused:
  - `server.watchConfig` and `server.watchConfigInterval` are one value,
    `server.configWatchInterval`, such as `60s`. Empty, the default, does not
    watch the configuration.
  - `server.debugDangerous: true` is `server.debug: dangerous`.
