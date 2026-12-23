### Fixed

- The chart installs whatever the release is called. A release named with
  digits or a word YAML reads as something else, such as `123`, `1e3` or
  `true`, failed to install, and so did `fullnameOverride`, `nameOverride`
  and `namespaceOverride` with such a value: the names, namespaces and labels
  were not written as strings.
