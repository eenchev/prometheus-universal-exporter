//go:build request_type_bacnet

package repository

import "testing"

// The keys of a bacnet collector get one verdict from the schema and the
// exporter, left out, written "", written well and written badly.
func TestSchemaAndExporterAgreeOnBACnetKeysWrittenEmpty(t *testing.T) {
	checkSchemaKeys(t, bacnetSchemaKeys())
}
