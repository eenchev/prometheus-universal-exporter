### Fixed

- A `tcp` collector without `terminator` whose connection was reset said
  that the server kept the connection open and asked for a `terminator`. It
  now says that the connection broke and that the answer may be cut short. The last of `steps` without `until` does the same.
- An `imap` scrape that the server ends with `BYE`, as when it shuts down or
  an account has too many connections, now tells the reason the server gave
  instead of only that the connection was closed.
