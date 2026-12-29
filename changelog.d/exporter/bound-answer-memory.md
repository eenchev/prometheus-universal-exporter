### New

- The self-metrics `http_exporter_response_memory_bytes`,
  `http_exporter_response_memory_max_bytes`,
  `http_exporter_response_memory_waiting` and
  `http_exporter_response_memory_wait_failures_total`, in the `capacity` group,
  show how much memory the answers of the scrapes in progress take
  ([Queues](docs/SELF-METRICS.md#queues)).

### Fixed

- Many scrapes with large answers at once, or a few that read many pages or fan
  out, no longer take more memory than the exporter has and have it killed.
  What the answers of all scrapes in progress take is held to half of the
  memory limit, and a scrape, or a request of a fan-out, that needs more waits
  for room within its deadline ([Memory](docs/RUNNING.md#memory)).
