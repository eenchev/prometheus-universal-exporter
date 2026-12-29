### What changed for you

- The image has no shell, no package manager and no other command. It holds
  Python, the exporter and the few Debian packages they need, so a scan finds
  far less in it, and it is about a third smaller. `kubectl exec` into a shell
  no longer works, nor does an exec probe or `preStop` hook that runs a shell
  command: use `kubectl debug`
  ([What the image contains](docs/DEPENDENCIES.md#what-the-image-contains)).
  Python scripts cannot import `sqlite3`, `readline`, `curses` or `dbm` any
  more. An image built `FROM` this one cannot `RUN` a shell command: build it
  `FROM` a base of your own and copy the exporter into it.

### New

- Every key of the configuration and static target schemas has a description,
  which an editor shows beside it: `limits`, `tls`, `transform`, `retry` and
  others had none.

### Fixed

- The start page says when the last reload of the configuration or of the
  static target file was refused, and that an earlier one is still in force. It
  kept showing the reload before that, or none.
- An `ipmi` scrape reads the other sensors when the BMC refuses to give one
  sensor's record, and names that record among `errors`. It read no sensor.
- A `kafka` collector with `AWS_MSK_IAM` finds the region in the broker names of
  the AWS European Sovereign Cloud, under `amazonaws.eu`.
