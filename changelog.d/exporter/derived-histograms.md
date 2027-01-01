### New

- `derived` reads the sum and the count of a histogram or a summary `x` as
  `x_sum` and `x_count`, so an average is `ratio: [x_sum, x_count]`. `sum`
  with `by` adds up whole histograms, such as those of many pods into one for
  each region
  ([Histograms and summaries in derived series](docs/METRICS.md#histograms-and-summaries-in-derived-series)).
- A `derived` entry that reads a histogram or a summary in a way that cannot
  work says what to write instead. Under `prometheus` and `python`, reading a
  histogram's `_bucket` is now reported instead of making no series in
  silence.
