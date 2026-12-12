//go:build !select_request_types || request_type_opcua

package repository

// opcuaCollector is a configuration of one opcua collector of one node, its
// keys on lines of their own and a comment where a row writes another key
// of the request.
const opcuaCollector = `collectors:
  - name: demo
    request:
      type: opcua
      # request
      nodes:
        - name: speed
          node_id: ns=2;s=Speed
    transform:
      type: jq
    metrics:
      - name: s
        expression: .speed
`

// opcuaSchemaKeys are the keys of an opcua collector that a schema holds to
// a rule: a node's name and its ID, and the security policy and mode, each
// one of a few, "" the key left out.
func opcuaSchemaKeys() []schemaKey {
	request := "      # request\n"
	return []schemaKey{
		{key: "collectors[].request.nodes[].name", document: opcuaCollector, at: "        - name: speed\n", setting: "        - name: %s\n", valid: "spindle", invalid: "1a", built: true},
		{key: "collectors[].request.nodes[].node_id", document: opcuaCollector, at: "          node_id: ns=2;s=Speed\n", setting: "          node_id: %s\n", valid: "i=2258", invalid: "Speed", built: true},
		{key: "collectors[].request.security_policy", document: opcuaCollector, at: request, setting: "      security_policy: %s\n", valid: "None", invalid: "Basic128Rsa15", absent: true, empty: true, built: true},
		{key: "collectors[].request.security_mode", document: opcuaCollector, at: request, setting: "      security_mode: %s\n", valid: "None", invalid: "Encrypt", absent: true, empty: true, built: true},
	}
}
