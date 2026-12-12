//go:build request_type_opcua

package repository

import "testing"

// The keys of an opcua collector get one verdict from the schema and the
// exporter, left out, written "", written well and written badly.
func TestSchemaAndExporterAgreeOnOPCUAKeysWrittenEmpty(t *testing.T) {
	checkSchemaKeys(t, opcuaSchemaKeys())
}
