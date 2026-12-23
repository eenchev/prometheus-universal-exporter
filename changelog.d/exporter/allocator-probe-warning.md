### Fixed

- An exporter that waits for the target allocator's first configuration no
  longer warns at startup that `/probe` asks for no credential, which it could
  not know yet. It warns once the configuration has come, if that sets no
  `web.basic_auth`.
