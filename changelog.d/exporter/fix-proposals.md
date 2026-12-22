### What changed for you

- A `kafka`, `nats`, `amqp` or `mongodb` collector with a `tls` block now
  speaks TLS to a target written without a scheme, `amqp` on port 5671. Write
  `kafka://`, `nats://`, `amqp://` or `mongodb://` for plaintext.
- The first scrape of an `mqtt` collector with `persistent_session` after the
  exporter starts subscribes to its topics again, and the broker sends their
  retained messages once more.

### Fixed

- `kafka`, `nats`, `amqp` and `mongodb` ignored the `tls` block for a target
  without a scheme and said nothing of it. A password or a token could go to
  the server in the clear.
- `whois` read no expiry date from the registries of `.edu`, `.hk`, `.il`,
  `.ir`, `.mo`, `.pt`, `.th`, `.tk`, `.tr` and `.tw`, nor a `.fi` date with a
  one-digit day or month.
- `whois` reported unregistered domains as registered for registries that say
  so in other words, those of `.hk`, `.int`, `.it`, `.nz`, `.top` and `.tw`
  among them.
- `kubernetes` with `kubelet`: four nodes that did not answer kept every other
  node from being asked, and the scrape failed. Slow nodes no longer count
  among the four asked at a time.
- `mqtt` with `persistent_session`: a topic added to the collector was not
  subscribed to while the broker kept the session. A topic removed is now
  unsubscribed from.
- A `file_sd` file that did not change was parsed again at every refresh.
