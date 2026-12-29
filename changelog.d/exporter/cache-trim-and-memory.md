### New

- `http_exporter_secret_store_bytes`, about how many bytes of memory the
  secrets of each secret store take ([Self-metrics](docs/SELF-METRICS.md)),
  with a panel on the exporter's dashboard. A store now also looks for secrets
  it no longer needs once they take 16 MiB, not only once there are 1,024.

### Fixed

- After more than 1,000 logins at once, the tokens, refresh tokens and
  `xoauth2` tokens kept stayed as many as that burst had made. They are back
  within their bound as soon as the logins end, and after a reload that
  removes many static targets.
- Publishing a static target's result makes fewer copies of its series: for a
  target of 1,000 series with few different label sets, about a third less CPU
  time and memory allocated down by almost two thirds. A small result of a
  large response is no longer copied a second time for the cache.
