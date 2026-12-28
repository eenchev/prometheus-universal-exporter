### Fixed

- `starttls: true` on an `ldap`, `smtp`, `tcp` or `tlscert` collector is told
  the values that request type takes, not those of every type. The same goes
  for other keys whose values differ between request types.
- An unknown key or a wrong kind of value inside a block such as `login`,
  `xoauth2`, `rate_limit`, `decoder.binary` or an entry of `steps` is
  reported by the block's name in the file. The message named an internal
  type before, and for `discovered_targets` printed a whole one.
