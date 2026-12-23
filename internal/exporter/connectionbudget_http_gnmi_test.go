//go:build (linux || darwin) && (!select_request_types || request_type_http) && request_type_gnmi

package exporter

import (
	"testing"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		return []*budgetKind{{
			name: "gnmi", held: newHeldAnswers(), byRelay: true,
			request: "type: gnmi\n      keep_connection: true\n      idle_timeout: 100REVs\n      paths: [/interfaces]",
			metric:  "expression: .updates | length", series: "gnmi_value 4", server: gnmiDevice(t),
		}}
	})
}
