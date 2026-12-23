### What changed for you

- An exporter in allocator mode that is stopped and is back under the same
  name within `--settle` no longer keeps its static targets: the other
  replicas scrape them meanwhile, and it gets a share again `--settle` later.
  One that is killed, or cannot be reached for a while, keeps them as before.

### Fixed

- With the target allocator, replacing an exporter left its static targets
  unscraped for up to about 30 seconds, since they moved only `--settle` after
  it had said it was stopping, and it dropped them itself at once. They now
  move the moment it says so, and it scrapes and serves its last share until
  `--web.shutdown-delay` has passed
  ([Handover](docs/ALLOCATOR.md#members-and-allocation)).
