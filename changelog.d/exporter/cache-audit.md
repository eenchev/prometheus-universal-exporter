### What changed for you

- A failed login no longer brings out the last good result of
  `cache.stale_if_error`. That goes for a `401` or `403` to `request.login`'s
  own request, to a `websocket` handshake, and to a `gnmi`, `kubernetes`,
  `gcpmonitoring` or `s3file` request. Such probes fail, as those of `http`
  collectors did.
- A response kept to be revalidated is dropped an hour after its result
  expired, and all of them together take at most 256 MiB. They were kept until
  `limits.max_cache_entries` was reached, each as large as the collector's
  response limit.

### Fixed

- The response cache and the requests that identical probes share:
  - A probe with a short scrape timeout failed the probes that shared its
    request, however much time they had. They now ask the target again.
  - A result that the scrape's deadline cut short, such as an MQTT read
    window or an HTTP stream that ended early, was cached for every probe. A
    caller with a tiny scrape timeout could leave the others with an empty
    result for the whole `ttl`. It now answers only probes with no more time.
  - A probe sending the text `{{date}}` as a parameter could store its answer
    as that of a static target whose own parameter is that placeholder.
  - After a redirect, the `ETag` of the last page was sent to every URL on
    the way, and a `304` from another page brought the old page back.
  - An error page that `accept_status` accepts was revalidated. A target that
    had recovered could go on looking down for as long as it answered `304`.
