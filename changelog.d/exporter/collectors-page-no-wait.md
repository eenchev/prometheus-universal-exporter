### Fixed

- In allocator mode with `--web.debug=full`, opening a collector on the
  Collectors page no longer waits up to 2 seconds for a Target Allocator that is
  slow or away. The page and the collector's YAML come at once, and the static
  targets on other exporters follow when the allocator answers, with *Try again*
  when it does not
  ([Debugging on the Collectors page](docs/DEBUGGING.md#debugging-on-the-collectors-page)).
