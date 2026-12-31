### What changed for you

- `websocket`: with `read_messages` over 1, a server that closes for an error
  before any message, as one that refuses the token does with status 1008,
  fails the scrape. The answer was an empty list, as from a server with
  nothing to say.
- `bacnet`: a request the device refuses is made again in halves, down to the
  point it refuses, so a point that is unknown or too long no longer takes
  others with it, and `points_per_request` need not be found by trial. A
  rejected or aborted request failed the whole scrape before.

### Fixed

- `opcua`: a server that refuses a whole Read, because it takes fewer nodes at
  once or cannot write one node's value, failed the scrape. The Read is made
  again in halves, and only the node it was refused for is `null`.
- `opcua`: nodes whose IDs came to more than 64 KiB together failed every
  scrape. The request is sent in several chunks, up to the size the server
  takes.
- `opcua`: many of the server's statuses, such as `BadCertificateUseNotAllowed`,
  were told by their number, and are by their name.
- `opcua`: the `openssl` command of the [documentation](docs/OPCUA.md#security)
  made a certificate that servers on the .NET stack and Eclipse Milo refuse
  though it is trusted. Make it again with the new command if yours does.
- `grpc`, `gnmi`: every call failed on a server that compresses its answers
  with gzip.
- `grpc` and the `protobuf` decoder: one `Timestamp` or `Duration` out of
  JSON's range, unset `google.protobuf.Value` or `Value` that is not a finite
  number failed the whole answer. It is `null`, or the text `"NaN"`,
  `"Infinity"` or `"-Infinity"` ([The answer](docs/GRPC.md#the-answer)).
- `gnmi`: the error of a device that refuses `encoding` or `data_type` with
  `INVALID_ARGUMENT` names them, and not the paths alone.
