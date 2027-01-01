### Fixed

- A `prometheus` rule's label is always read from the series as the target
  gave it. A label that another label of the same rule had already set was
  read with the new value, so trading two labels (`src: dst` and `dst: src`)
  lost one of them.
- The metric lint's `missing-help` says to set the `derived` entry's
  description when that is where the metric comes from.
- The Collectors page counts a run's table in rows, `3 of 12 rows`. It said
  series, which did not match the run's own count when a histogram or a
  summary was among them.
