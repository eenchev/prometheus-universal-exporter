### What changed for you

- In allocator mode the exporter no longer has the *Chained collectors* and
  *GCP Cloud Monitoring* pages: they are on the leading Target Allocator
  instance, for every exporter at once. An exporter that reads its own files
  keeps them.

### New

- The Target Allocator's leader shows *Chained collectors* and *GCP Cloud
  Monitoring* under Help while the configuration has such collectors: each
  chain's last trip on each exporter, the Google Cloud tables with the
  exporter of each row, and what is billed added up over the exporters.
  Exporters send only what changed, compressed
  ([Chained collectors and Google Cloud](docs/ALLOCATOR-RESULTS.md#chained-collectors-and-google-cloud)).
