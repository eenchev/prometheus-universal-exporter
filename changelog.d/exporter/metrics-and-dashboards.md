### What changed for you

- `http_exporter_scrapes_total` counts a probe or a static target scrape when
  it ends, no longer when it starts, and leaves out a static target scrape that
  the shutdown cuts short.

### Fixed

- Slow probes that succeed no longer show as failures while they are in
  progress in the dashboards' "Failed probes" panels and in the failure rate
  of the [self-metrics docs](docs/SELF-METRICS.md#collector-metrics): scrapes
  and successes are now counted together.
- The documented alert on Python workers that are not reused can fire: its two
  sides had different labels and never matched
  ([Python workers](docs/SELF-METRICS.md#python-workers)).
- The dashboards' duration panels no longer list collectors without probes in
  their legends, and panels whose series are all zero no longer have an axis
  that ends at 100.
