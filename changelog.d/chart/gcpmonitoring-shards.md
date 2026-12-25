### New

- `allocator.staticTargets`, `allocator.probeTargets` and
  `staticTargets.config` take the `gcp_shards` discovery source, which splits
  a Google Cloud scoping project over the exporters
  ([Shards](docs/GCPMONITORING.md#shards)).
