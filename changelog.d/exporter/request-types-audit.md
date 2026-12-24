### Fixed

- A long `snmp` walk no longer takes memory far beyond its answer. Every value
  read with SNMPv1 kept 64 KiB in memory until the scrape ended: an exporter
  that walked 6,000 values took 460 MB, and takes 54 MB now
  ([SNMP](docs/SNMP.md)).
- An `snmp` agent that answers an object with an empty value no longer fails the
  whole scrape: an empty number or address is `null`, and an empty identifier
  `0.0`. Nor does an SNMPv2c agent that answers `noSuchName`, or an agent that
  answers it without saying for which object when only one was asked
  ([SNMP](docs/SNMP.md)).
- An `snmp` scrape with SNMPv3 no longer fails when the agent's answer about its
  clock arrives twice ([SNMPv3](docs/SNMP.md#snmpv3)).
- A `gcpmonitoring` collector can group by, and take as `metadata_labels`, user
  labels whose name holds `-`, `.` or `/`, such as `app.kubernetes.io/name`
  ([Google Cloud Monitoring](docs/GCPMONITORING.md)).
- A `gcpmonitoring` scrape that waits for another scrape's listing or access
  token now stops at its own deadline. The wait for a token is also bounded for
  the `gcp` secret store and Google Cloud project discovery
  ([Limits](docs/GCPMONITORING.md#limits)).
- Listings of Google Cloud metric types that no collector reads any more are
  dropped a day after they expire, and never more than 10,000 are kept
  ([Limits](docs/GCPMONITORING.md#limits)).
- A `bacnet` point whose text is in a character set the exporter does not read
  is now `null` and named in `errors`. It failed the whole scrape
  ([Limitations](docs/BACNET.md#limitations)).
- A `websocket` scrape whose server closes without sending a message now shows
  the status and reason the server gave. It said that no message came within
  `read_window` ([Troubleshooting](docs/WEBSOCKET.md#troubleshooting)).
