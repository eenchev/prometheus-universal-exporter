### What changed for you

- A static target file that sets no `concurrency` now has as many targets
  scraped at once as they need, twice the scrapes due in a second and at
  least 8, instead of 8 always. A collector that sets no
  `max_concurrent_probes` no longer holds its static targets to 32 at once.
  With thousands of targets, scrapes were skipped for want of a slot. Set
  `concurrency` to keep to a fixed number
  ([Scraping](docs/STATIC-TARGETS.md#scraping)).
- The static targets' status page lists up to 1,000 targets, the failing ones
  first. Search all, or `?filter=`, looks through every target, and
  `?format=json` has them all ([Status page](docs/STATIC-TARGETS.md#status-page)).

### New

- What 100,000 targets on a few exporters take, and what to set for them
  ([Many targets](docs/STATIC-TARGETS.md#many-targets)).

### Fixed

- An exporter with tens of thousands of static targets takes about a quarter
  of the memory: with 33,000 targets of 33 series, about 0.8 GB at its
  highest instead of 3.3 GB. `/static-targets` is answered in 1 second
  instead of 5, and is no longer put together in memory first.
- An exporter reads a large share of targets with a third of the memory and
  in less than half the time. Under a memory limit, the 50,000 targets left
  after an exporter shut down were taken over in 4 seconds instead of 15.
