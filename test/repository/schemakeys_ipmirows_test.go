//go:build !select_request_types || request_type_ipmi

package repository

// ipmiCollector is a configuration of one ipmi collector with its account,
// with a comment where a row writes a key of its request.
const ipmiCollector = `collectors:
  - name: demo
    request:
      type: ipmi
      username: monitor
      password_file: /etc/exporter/ipmi-password
      # request
    transform:
      type: jq
    metrics:
      - name: v
        expression: .chassis.power_on
`

// ipmiSchemaKeys are the keys of an ipmi collector that a schema holds to
// a rule: privilege, of three values; cipher_suite, 3 or 17, a number from
// 3 to 17 to the schema; and reads, a list of four values.
func ipmiSchemaKeys() []schemaKey {
	request := "      # request\n"
	return []schemaKey{
		{key: "collectors[].request.privilege", of: "ipmi", document: ipmiCollector, at: request, setting: "      privilege: %s\n", valid: "operator", invalid: "root", absent: true, empty: true, built: true},
		{key: "collectors[].request.cipher_suite", of: "ipmi", document: ipmiCollector, at: request, setting: "      cipher_suite: %s\n", valid: "3", invalid: "18", absent: true, built: true},
		{key: "collectors[].request.reports[]", of: "ipmi", document: ipmiCollector, at: request, setting: "      reports: [%s]\n", valid: "sel", invalid: "fans", absent: true, built: true},
	}
}
