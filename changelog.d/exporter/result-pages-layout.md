### Fixed

- The Target Allocator's result tables and *Who reads this metric?*, and the
  GCP Cloud Monitoring section of the exporter's status page, keep long
  metric types and shard names whole or break them at a slash or an
  underscore, give errors more room, and are easier to read on a phone. The
  status page's Targets table shows the first two entries of a long list, and
  the rest on a click.
