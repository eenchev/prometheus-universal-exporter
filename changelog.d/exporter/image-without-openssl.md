### What changed for you

- The image no longer holds OpenSSL. A Python script there has no
  `hashlib.pbkdf2_hmac`, `hashlib.scrypt` or hashes that only OpenSSL brings,
  such as RIPEMD-160. MD5, SHA-1, SHA-2, SHA-3, BLAKE2 and `hmac` work as
  before.

### Fixed

- OpenSSL's vulnerabilities no longer affect the image. Only Python's modules
  used it, and the sandbox keeps scripts from TLS; the exporter's own TLS is
  Go's.
