### Fixed

- `examples/kafka`: while a partition's leader was down,
  `kafka_consumergroup_lag_sum` was `0`, as if the group had caught up, and
  the partition's `kafka_consumergroup_lag` was `-1`, as if nothing were
  committed. Both series are now missing until the lag is known again.
