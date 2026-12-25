### What changed for you

- A `gcpmonitoring` scrape cut short by a `429` or its deadline no longer
  loses what it had read. It succeeds with those series, and says among the
  document's `errors` and on the status page how many reads were not made.
  Prometheus text has no `errors`: watch
  `http_exporter_gcpmonitoring_failed_reads_total`
  ([Errors and self-metrics](docs/GCPMONITORING.md#errors-and-self-metrics)).

### New

- The status page shows a scrape or a probe that succeeded without all it was
  to read as `partial`, with what was not read, and the Collectors page's runs
  and the debug reports say so. Such a `gcpmonitoring` scrape had looked like a
  full success ([Status page](docs/STATIC-TARGETS.md#status-page)).
- A Google Cloud scoping project of hundreds of projects can be read by many
  exporters together. A `gcpmonitoring` target such as
  `projects/eu-monitoring/shards/3of16` reads one part of it, and the new
  `gcp_shards` discovery source writes the parts out for the Target Allocator
  to spread. `shard_by: project` splits the types with the most series by
  monitored project ([Shards](docs/GCPMONITORING.md#shards)).
- `http_exporter_gcpmonitoring_failed_reads_total` counts the listings, reads
  and queries of a `gcpmonitoring` collector that failed or were not made, and
  the type's dashboard shows it ([Self-metrics](docs/SELF-METRICS.md)).
- `gcpmonitoring` scrapes read less: answers come without indentation, only
  the newest point of a series is decoded, and prefixes are listed at once
  rather than one after another
  ([What a scrape reads](docs/GCPMONITORING.md#what-a-scrape-reads)).

### Fixed

- A `gcpmonitoring` `type` that the scoping project's listing lacks, as a
  custom type defined in a monitored project may be, is read. It was only
  reported as missing
  ([What a scrape reads](docs/GCPMONITORING.md#what-a-scrape-reads)).
- A `gcpmonitoring` read whose page is larger than the response limit is asked
  for in smaller pages. It failed at every scrape
  ([The keys](docs/GCPMONITORING.md#a-collector)).
- A `gcpmonitoring` prefix of very many metric types no longer fails to list
  because the page is larger than the response limit
  ([Limits](docs/GCPMONITORING.md#limits)).
