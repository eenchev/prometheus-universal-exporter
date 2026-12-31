//go:build !select_request_types || (request_type_http && request_type_tcp) || request_type_bacnet || request_type_opcua || request_type_solarmanv5 || request_type_gcpmonitoring || request_type_kafka

package repository

// sourceEntry is a static target file of one discovered_targets entry of the
// collector demo, whose targets template makes of each address, with one
// source of kind, first its first key as written, and a comment where a row
// writes another key of the kind.
func sourceEntry(kind, first, template string) string {
	return "interval: 1m\ndiscovered_targets:\n  - collector: demo\n    name: found\n    target_template: '" + template + "'\n    discovery:\n      - " + kind + ":\n          " + first + "\n          # kind\n"
}

// sourceRows are the rows of the keys of a source of kind, in document of
// configuration: its refresh_interval and timeout (file_sd has no timeout,
// and gcp_shards and kafka_shards neither), durations, and the rows
// given, which name their keys without the path of the source.
func sourceRows(kind, document, configuration string, rows ...schemaKey) []schemaKey {
	at := "          # kind\n"
	asks := kind != "gcp_shards" && kind != "kafka_shards"
	if asks {
		rows = append(rows, schemaKey{key: "refresh_interval", at: at, setting: "          refresh_interval: %s\n", valid: "30s", invalid: "soon", absent: true, duration: true})
	}
	if kind != "file_sd" && asks {
		rows = append(rows, schemaKey{key: "timeout", at: at, setting: "          timeout: %s\n", valid: "5s", invalid: "soon", absent: true, duration: true})
	}
	for i := range rows {
		rows[i].key = "discovered_targets[].discovery[]." + kind + "." + rows[i].key
		rows[i].file, rows[i].document, rows[i].configuration = inTargetFile, document, configuration
	}
	return rows
}
