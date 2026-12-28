### What changed for you

- The Target Allocator places targets by another hash, so the upgrade moves
  static targets and probes between exporters once. During a rollout with
  several allocator instances, those of the old and the new version place
  targets differently until the last one is replaced
  ([Members and allocation](docs/ALLOCATOR.md#members-and-allocation)).

### New

- The Target Allocator keeps up with many more exporters. With 1,000 exporters,
  1,000 collectors and 100,000 static targets, a heartbeat takes 0.2 ms instead
  of 16 ms, and placing every target for the first time 0.65 s instead of 14 s.
- A configuration of thousands of collectors loads in a third less time.
- Probes no longer wait while an OTLP export puts the waiting points in order,
  which they noticed with very many of them.

### Fixed

- A client that read the Target Allocator's `/metrics` slowly held up every
  heartbeat meanwhile.
- An exporter that refused a configuration with thousands of mistakes sent the
  allocator a heartbeat too large to be read, and dropped out of its members.
  The heartbeat now carries the first 4 KiB of what is wrong, and the exporter's
  log all of it.
- With more than 1,000 static targets that log in (`request.login`), the
  exporter dropped the tokens of some for others', and logged in at every
  scrape. Every static target now keeps its token, and what its `steps` login
  keeps.
- With more than 10,000 static targets down, their failures filled the log at
  every scrape, those of one collector did not back off (`failure_backoff`), and
  `~last_success` placeholders could start from their fallback again. The
  exporter now remembers these for every static target.
