### What changed for you

- `pue-allocator` with `--peers`: a leader now needs a majority of the
  instances, 2 of 2, 2 of 3 or 3 of 4. With two instances, no new targets are
  discovered while either is missing, and the ones known are served on. Run
  three for discovery to go on with one missing.
- `--peers.count`, how many instances there are to be, is required when an
  entry of `--peers` is a name.
- A leader stays when an instance of a lower address comes.

### New

- `pue_allocator_peers_needed`, how many instances a leader needs. The
  allocator's pages and `/v1/status` say when no instance leads and why.

### Fixed

- A network split between Target Allocator instances could give each side a
  leader, and the discovered targets then flipped between the two
  ([Electing the leader](docs/ALLOCATOR.md#electing-the-leader)).
