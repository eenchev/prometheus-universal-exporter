### What changed for you

- `http`: with `pagination` of `type: page` or `offset`, a page that holds the
  same items as the one before it fails the scrape. A target that does not
  know `param`, or that answers its last page again past the end, had its
  items counted up to `max_pages` times. For the second kind, use
  `type: cursor` ([Pagination](docs/REQUESTS-PAGINATION.md#pagination)).
- `ftp`: a file is asked for its size and time again once it is read. One that
  changed meanwhile is read once more, and fails the scrape when it changes
  again; it was answered in part before.

### Fixed

- `http`: a relative link to the next page is resolved against the URL a
  redirect led to, not the one asked for.
- `http`: pages whose items had no place on the first page, such as
  `.data[0].rows` where `data` was empty there, lost the items of every page
  without an error. The scrape fails and says so.
- `s3file`: a store that lists a prefix in part without saying how to ask for
  the rest, as one without ListObjectsV2 does, fails the scrape. The other
  objects were missing without an error.
- `gcpmonitoring`: series left out of `format: stackdriver_exporter`, since
  they become another series under its names, are counted in
  `http_exporter_gcpmonitoring_dropped_series_total` and named on the *GCP
  Cloud Monitoring* page.
- `gcpmonitoring`: a distribution with a count and no bucket counts has its
  `+Inf` bucket alone, not buckets of 0 that put every value past the last
  bound.
- Docs: the `offset` example of pagination had `size`, which skips items when
  an API answers fewer than it is asked for.
