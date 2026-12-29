### What changed for you

- A few configuration errors read a little differently: one about a `grpc`
  method starts with `request.method:`, and one about a username of `nats` or
  `sip` with `request.username`, as those of the other types do.

### Fixed

- A request that waits for another's login to a `vault` secret store gives up
  at its own deadline, instead of when that login ends.
