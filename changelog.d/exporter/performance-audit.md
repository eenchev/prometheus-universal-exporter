### Fixed

- An exporter with more targets than files it may open (`ulimit -n`) no longer
  runs out of them. Each target's idle connection held one for 90 seconds, so
  scrapes failed with `too many open files`, and `/health` and the pages could
  stop answering for a minute. The idle connections of collectors with
  the same connection settings now take at most a quarter of the limit.
- The static targets path writes only the format it is asked for. It wrote the
  text format and OpenMetrics both, after every scrape. With 20,000 targets of
  40 series, an answer after new results takes about 1.5 to 2 seconds instead
  of 2.7 to 4.4, and the exporter's peak memory is 1.9 GB instead of 3.2 GB,
  with the fix above.
- The exporter's and the Target Allocator's pages are gzipped for a browser.
  The status page of 20,000 static targets is 1.2 MB on the wire instead of
  22 MB, at every refresh. `--web.gzip-level=0` sends the exporter's as they
  are.
