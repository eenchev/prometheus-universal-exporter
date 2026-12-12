//go:build request_type_modbusrtu

package repository

import "testing"

// The keys of a modbusrtu collector get one verdict from the schema and the
// exporter, left out, written "", written well and written badly.
func TestSchemaAndExporterAgreeOnModbusRTUKeysWrittenEmpty(t *testing.T) {
	checkSchemaKeys(t, modbusrtuSchemaKeys())
}
