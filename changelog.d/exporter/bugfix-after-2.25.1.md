### Fixed

- `opcua`: a date before 1678 or after 2262 was read as another date. Servers
  write 9999-12-31 for a time that never comes, which came out as a day in
  1816.
- OTLP export: an exemplar whose time is far off, as a target that writes it
  in milliseconds instead of seconds gives, could be sent with a negative
  time, for which a receiver refuses the whole request. It is now sent with
  its point's time.
- `http` with `request.fastcgi`: an application that stopped in the middle of
  its answer until the timeout failed with "use of closed network
  connection". The error now says that the time ran out.
- `bacnet`: a date that stands for several days, such as the last day of a
  month, was read as a date that does not exist, such as `2024-12-32`. It is
  now `null`.
