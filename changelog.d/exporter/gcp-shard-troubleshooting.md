### What changed for you

- The exporter's heartbeats to the Target Allocator say how its static
  targets' last scrapes went. Update the allocator and the exporters
  together to see every result
  ([Scrape results](docs/ALLOCATOR-RESULTS.md#scrape-results)).
- The views of a member, an entry and a rule on the allocator's page, and
  their JSON, list the targets that need attention first, then by name.
- A `gcpmonitoring` static target has one series more,
  `http_exporter_target_partial`.
- The GCP Cloud Monitoring section of the exporter's status page, and of its
  JSON, has a fifth table, *Metric types*.

### New

- The Target Allocator's status page shows how the last scrape of every
  static target went, whichever exporter has it: the count of each result,
  and the targets that failed or read only a part first, with the error and
  a link to the exporter's status page. The views of a member, an entry and
  a rule show each target's result, and filter by it
  ([Scrape results](docs/ALLOCATOR-RESULTS.md#scrape-results)).
- *Who reads this metric?* on the Target Allocator's status page: give a
  Google Cloud metric type and it names the shard that reads it, the
  exporter that scrapes the shard and how its last scrape went, without
  asking Google anything
  ([Who reads a metric](docs/ALLOCATOR-RESULTS.md#who-reads-a-metric)).
- `http_exporter_target_partial` is 1 while a static target's last scrape
  succeeded without all it was to read. Such a target counts as up, so alert
  on `http_exporter_target_partial == 1` too. The exporter also logs such a
  scrape as a warning, and once when everything is read again
  ([Errors and self-metrics](docs/GCPMONITORING.md#errors-and-self-metrics)).
- The status page lists each Google Cloud metric type, or PromQL query, of a
  target's last scrape, with its series, its time and its error
  ([The status page](docs/GCPMONITORING.md#the-status-page)).
- A debug run may read one metric type alone, billed for that one instead of
  the whole scope
  ([Debugging one metric type](docs/GCPMONITORING.md#debugging-one-metric-type)).

### Fixed

- A Google Cloud shard that the Target Allocator moved to another exporter
  stayed on the status page of the old one, its errors included, for up to a
  day.
