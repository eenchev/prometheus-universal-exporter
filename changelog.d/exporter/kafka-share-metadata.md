### New

- `kafka`: `request.metadata_ttl` lets the [shards](docs/KAFKA.md#shards) of a
  cluster that one exporter reads
  [share the cluster's metadata](docs/KAFKA.md#sharing-the-metadata), which
  each otherwise asks a broker for at every scrape. Off unless you set it. A
  new topic then shows up to that much later; leaders, replicas, offsets and
  lag are as new as without it.
