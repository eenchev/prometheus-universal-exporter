### What changed for you

- A debug run of an `mqtt` collector with `persistent_session` has a session
  of its own. It used to take the messages the broker had queued for the next
  scrape, and to cut off a scrape in progress.

### Fixed

- **Security:** with `request.fastcgi` and a `document_root`, dots in a
  probe's target (`/../../x.php`) no longer name a script outside of the root.
- A Cloud Monitoring answer with a negative or a vast number of histogram
  buckets no longer ends the exporter: the series is left out.
- A panic while a discovery source is asked, or in an item of a chain's
  fan-out, is a failure of that source or scrape, and no longer ends the
  exporter or the Target Allocator.
- Target Allocator instances found at two addresses each, as with a `--peers`
  name that has IPv4 and IPv6 addresses, elect a leader: each is counted,
  shown and asked for its vote once.
- An `amqp` collector with `keep_connection` that asks about a queue that is
  not there no longer uses up the connection's channels, which made it connect
  again.
- A label that `solarman_scan` or `opcua_find_servers` read from a device in no
  UTF-8 no longer spoils the metrics it is on.
