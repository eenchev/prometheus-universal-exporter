### Fixed

- A FastCGI application's answer with a `Location` header and no `Status` is a
  redirect, `302`, as CGI has it. It was read as an empty `200`.
- The debug report, the debug page and the chain diagram show how long a fast
  request took in microseconds, no longer as `0s`.
- The chain diagram keeps the blanks of an answer it shows.
- The tables of the status, GCP Cloud Monitoring and Target Allocator pages
  need no sideways scrolling in a window 1,440 pixels wide, and a metric type
  breaks at its slashes.
- Messages no longer say `1 rows`, `1 datagrams` or `connecting: connecting to`.
- A Modbus `count` or `address` near the largest whole number is refused
  instead of overflowing.
