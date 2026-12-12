//go:build request_type_modbusrtu

package exporter

import "testing"

// A modbusrtu playground reads a pasted document of values and asks no
// gateway, and opens no serial port.
func TestAModbusRTUPlaygroundMakesNoRequest(t *testing.T) {
	requirePlaygroundMakesNoRequest(t, playgroundCase{
		collector: func(name, _ string, _ bool) string {
			return "name: " + name + "\nrequest: {type: modbusrtu, read: [{name: volts, address: 0}]}\ntransform: {type: jq}\nmetrics: [{name: rtu_volts, expression: .volts}]\n"
		},
		target: func(addr string) string { return addr },
		body:   `{"volts": 230}`, series: "rtu_volts 230\n",
	})
	requirePlaygroundRefusesFiles(t, "modbusrtu")
}
