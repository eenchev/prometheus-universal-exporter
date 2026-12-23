//go:build (linux || darwin) && (!select_request_types || request_type_http) && request_type_nats

package exporter

import (
	"testing"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		return []*budgetKind{{
			name: "nats", held: newHeldAnswers(), byRelay: true,
			request: "type: nats\n      keep_connection: true\n      idle_timeout: 100REVs\n      jetstream: true\n      streams: [ORDERS]",
			metric:  "expression: .streams[0].info.state.messages", series: "nats_value 120", server: natsTestServer(t),
		}}
	})
}
