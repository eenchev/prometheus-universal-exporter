### Fixed

- An `ipmi` scrape that a BMC refuses with an answer of only a status now says
  why, such as that the BMC does not offer the `cipher_suite`. It said that the
  answer did `not name this console's session`
  ([Errors and self-metrics](docs/IPMI.md#errors-and-self-metrics)).
