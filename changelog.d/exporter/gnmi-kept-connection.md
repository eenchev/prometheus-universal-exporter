### Fixed

- `gnmi` with `request.keep_connection` now and then ended a connection it had
  just made as if the device had closed it, and made another for the next
  scrape.
