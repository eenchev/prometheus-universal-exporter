### What changed for you

- With a discovery source, the allocator's leader needs a majority of
  `allocator.replicas`. With the default of 2, no new targets are discovered
  while either pod is missing, and the ones known are served on. Set 3 for
  discovery to go on with one missing. Change the number in the values, not
  with `kubectl scale`.
- With an odd `allocator.replicas` from 3 and a discovery source, a rollout
  now stops an old allocator pod before it starts the new one.
