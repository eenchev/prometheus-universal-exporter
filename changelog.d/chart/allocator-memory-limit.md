### Fixed

- `goMemLimit`, on by default, now holds for the Target Allocator's container
  too, as a share of `allocator.resources.limits.memory`. With tens of
  thousands of targets the allocator could grow past its memory limit and be
  killed: with 25,000 it peaked at 356 MiB when measured, and at 234 MiB with
  the Go memory limit of the default 256Mi.
