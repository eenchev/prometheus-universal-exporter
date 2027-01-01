### What changed for you

- The order of a `prometheus` rule's `labels` no longer matters. Each label
  is read from the series as the target gave it; before, it could read a
  label that one written above it in the same rule had just set. Trading two
  labels (`src: dst` and `dst: src`) now works instead of losing one, and a
  rule that relied on reading a label it had set itself must name the
  target's label. Two rules that differ only in the order of such labels are
  now refused at startup, as they make the same series.

### Fixed

- The metric lint's `missing-help` says to set the `derived` entry's
  description when that is where the metric comes from.
- The Collectors page counts a run's table in rows, `3 of 12 rows`. It said
  series, which did not match the run's own count when a histogram or a
  summary was among them.
