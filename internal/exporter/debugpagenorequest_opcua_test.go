//go:build request_type_opcua

package exporter

import "testing"

// An opcua playground reads a pasted document of values and connects to no
// server; it needs no password, whose file it may not name.
func TestAnOPCUAPlaygroundMakesNoRequest(t *testing.T) {
	requirePlaygroundMakesNoRequest(t, playgroundCase{
		collector: func(name, _ string, source bool) string {
			login := ""
			if source {
				login = ", username: monitor, password_file: /nonexistent/password"
			}
			return "name: " + name + "\nrequest: {type: opcua, nodes: [{name: speed, node_id: \"ns=2;s=Speed\"}]" + login + "}\ntransform: {type: jq}\nmetrics: [{name: mill_speed, expression: .speed}]\n"
		},
		target: func(addr string) string { return addr },
		body:   `{"speed": 1200}`, series: "mill_speed 1200\n",
	})
	requirePlaygroundRefusesFiles(t, "opcua")
}
