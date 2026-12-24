### Fixed

- An `ipmi` collector with `sel_entries` no longer loses the event log for good
  once the BMC no longer has the last entry the exporter read, deleted or
  overwritten by newer ones. Every scrape after that said `requested sensor,
  data or record not present`; the log is now read again whole
  ([The event log](docs/IPMI.md#the-event-log)).
- An `ipmi` event log never added to or never erased, whose BMC answers the
  time 0, now has `null` as `last_add_timestamp` or `last_erase_timestamp`,
  not 1970 ([The document](docs/IPMI.md#the-document)).
- An `ntp` scrape of a chronyd that is not synchronised yet now says so. It
  said that the server answered a Kiss-o'-Death of an unknown code
  ([The request and its reply](docs/NTP.md#the-request-and-its-reply)).
- An `ntp` reply without a receive timestamp is ignored rather than read as an
  offset of years, and a Kiss-o'-Death without timestamps is reported by its
  code rather than waited past
  ([The request and its reply](docs/NTP.md#the-request-and-its-reply)).
- `sshfile` and `sshexec` take a host whose `known_hosts_file` line writes its
  name with upper-case letters, as OpenSSH does. They said that the host was
  not in the file ([Host keys](docs/SSHFILE.md#host-keys)).
- An `s3file` object stored with `Content-Encoding: gzip` is now decompressed.
  It failed to decode
  ([What a read asks of the store](docs/S3FILE.md#what-a-read-asks-of-the-store)).
- An `s3file` read of an archived object, such as one in GLACIER, now says that
  it is archived, rather than that the credentials lack a permission, and a
  read of a bucket in another region names the region to set
  ([Troubleshooting](docs/S3FILE.md#troubleshooting)).
