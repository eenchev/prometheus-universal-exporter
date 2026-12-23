//go:build (linux || darwin) && (!select_request_types || request_type_http) && request_type_mongodb

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/mongotest"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		return []*budgetKind{{
			name: "mongodb", held: newHeldAnswers(), byRelay: true,
			request: "type: mongodb\n      keep_connection: true\n      idle_timeout: 100REVs",
			metric:  "expression: .server_status.connections.current", series: "mongodb_value 5", server: mongotest.Start(t).Addr,
		}}
	})
}
