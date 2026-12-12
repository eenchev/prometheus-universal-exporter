//go:build !select_request_types || request_type_modbusrtu

package repository

// modbusrtuCollector is a configuration of one modbusrtu collector of a
// serial port, a comment where a row writes another key of the port.
const modbusrtuCollector = `collectors:
  - name: demo
    request:
      type: modbusrtu
      serial:
        device: /dev/ttyUSB0
        # serial
      read:
        - name: volts
    transform:
      type: jq
    metrics:
      - name: v
        expression: .volts
`

// modbusrtuSchemaKeys are the keys of a modbusrtu collector that a schema
// holds to a rule: the serial port's path, an absolute one, and its parity,
// one of three, "" the key left out.
func modbusrtuSchemaKeys() []schemaKey {
	return []schemaKey{
		{key: "collectors[].request.serial.device", document: modbusrtuCollector, at: "        device: /dev/ttyUSB0\n", setting: "        device: %s\n", valid: "/dev/ttyS0", invalid: "ttyS0", built: true},
		{key: "collectors[].request.serial.parity", document: modbusrtuCollector, at: "        # serial\n", setting: "        parity: %s\n", valid: "odd", invalid: "mark", absent: true, empty: true, built: true},
	}
}
