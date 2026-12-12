//go:build request_type_bacnet

package exporter

import "testing"

// A bacnet playground reads a pasted document of points and sends no
// device a datagram.
func TestABACnetPlaygroundMakesNoRequest(t *testing.T) {
	requirePlaygroundMakesNoRequest(t, playgroundCase{
		collector: func(name, _ string, _ bool) string {
			return "name: " + name + "\nrequest: {type: bacnet, points: [{name: temp, object: \"analog-input:3\"}]}\ntransform: {type: jq}\nmetrics: [{name: ahu_temp, expression: .temp}]\n"
		},
		target: func(addr string) string { return addr },
		body:   `{"temp": 21.5}`, series: "ahu_temp 21.5\n",
	})
	requirePlaygroundRefusesFiles(t, "bacnet")
}
