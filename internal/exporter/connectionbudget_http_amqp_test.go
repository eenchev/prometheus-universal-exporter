//go:build (linux || darwin) && (!select_request_types || request_type_http) && request_type_amqp

package exporter

import (
	"testing"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		return []*budgetKind{{
			name: "amqp", held: newHeldAnswers(), byRelay: true,
			request: "type: amqp\n      keep_connection: true\n      idle_timeout: 100REVs\n      queues: [orders]",
			metric:  "expression: .queues[0].messages", series: "amqp_value 42", server: amqpTestBroker(t),
		}}
	})
}
