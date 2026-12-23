//go:build (linux || darwin) && (!select_request_types || request_type_http) && request_type_opcua

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		// A server that never answers the close of a session: connections
		// that take leave of it are open for as long as that is waited for.
		server := opcuawire.NewStandIn(t, func(s *opcuawire.StandIn) {
			s.SilentClose, s.Values = true, map[string]any{"ns=2;s=Speed": 1200.5}
		})
		return []*budgetKind{{
			name: "opcua", held: newHeldAnswers(), byRelay: true,
			request: "type: opcua\n      keep_connection: true\n      idle_timeout: 100REVs\n      nodes: [{name: speed, node_id: 'ns=2;s=Speed'}]",
			metric:  "expression: .speed", series: "opcua_value 1200.5", server: server.Addr,
		}}
	})
}
