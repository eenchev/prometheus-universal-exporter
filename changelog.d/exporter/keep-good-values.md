### What changed for you

- An `opcua` node, a `bacnet` point or a `modbus`, `modbusrtu` or
  `solarmanv5` read that the device answers with an error no longer fails the
  scrape. Its value is `null`, the document's new `errors` list says why, and
  the other values are kept. The scrape still fails when none could be read,
  or the device does not answer. To alert on one bad sensor, export
  `.errors | length`. Write a flag as `.running`, not
  `if .running then 1 else 0 end`, which turns an unread one into 0. No node,
  point or read may be named `errors`.
