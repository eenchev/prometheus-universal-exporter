### What changed for you

- `gcpmonitoring` collectors list their metric types every 5 minutes instead
  of every hour, so a new Google Cloud metric is read within 5 minutes. Set
  `request.descriptor_ttl: 1h` to list as rarely as before
  ([New metric types](docs/GCPMONITORING.md#new-metric-types)).

### Fixed

- `gcpmonitoring` collectors that share a listing of metric types but set
  different `descriptor_ttl`s keep it for the shortest of them. The one that
  listed first decided for all.
