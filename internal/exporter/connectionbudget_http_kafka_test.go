//go:build (linux || darwin) && (!select_request_types || request_type_http) && request_type_kafka

package exporter

import (
	"testing"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		return []*budgetKind{{
			name: "kafka", held: newHeldAnswers(), byRelay: true,
			request: "type: kafka\n      keep_connection: true\n      idle_timeout: 100REVs",
			metric:  "expression: .topics[0].partition_count", series: "kafka_value 2", server: kafkaTestCluster(t),
		}}
	})
}
