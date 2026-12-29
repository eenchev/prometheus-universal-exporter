### New

- A value of `extract` read with `json` may be `true` or `false`, which a step's
  `when` takes as it is and a placeholder sends as text
  ([Chained requests](docs/REQUESTS-PAGINATION.md#chained-requests)).

### Fixed

- A mail collector's scrape that ended before the token endpoint answered lost
  the answer, and with it the refresh token that had replaced the one sent. The
  endpoint is now asked apart from the scrape, as an `oauth2` login's is, and the
  next scrape has the token.
- A `keep_file` that was there and could not be read was replaced, and the
  tokens of its other logins were lost. It is left as it is, with the warning of
  a file that cannot be written. The file is also on the disk before it replaces
  the old one, so a power cut leaves no empty file.
- An answer of a login that began with a byte order mark was refused as no JSON.
- A step of `request.then` that set `Cookie` beside a login with `token_cookie`
  loaded, and its cookie was never sent. It is refused when the configuration
  loads, as every header that carries the login's token is.
- The answer to a probe left out the whole reason when a chain's error held a
  `secret` value and a part for the operator alone. It now gives the caller's
  part, with the secret masked.
- A debug run of a mail collector that asked for a token could wait on
  `--limits.max-active-connections` for the connection it held itself.
- A refresh token that the endpoint takes no more (`invalid_grant`) is reported
  with what to do about it.
- A trip that fans out over many items reads each answer as JSON once, however
  many values are read from it, and builds the document of `answer: all` in one
  pass: 200 items of 4 KiB take about half the time and memory.
