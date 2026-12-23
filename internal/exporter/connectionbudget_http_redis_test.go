//go:build (linux || darwin) && (!select_request_types || (request_type_http && request_type_redis))

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/redistest"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		server := redistest.New(t)
		server.SetInfo(redistest.Section{Name: "Memory", Lines: []string{"used_memory:1048576"}})
		return []*budgetKind{{
			name: "redis", held: newHeldAnswers(), byRelay: true,
			request: "type: redis\n      keep_connection: true\n      idle_timeout: 100REVs",
			metric:  "expression: .info.memory.used_memory", series: "redis_value 1.048576e+06", server: server.Addr,
		}}
	})
}
