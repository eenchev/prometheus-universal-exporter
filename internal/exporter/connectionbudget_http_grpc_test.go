//go:build (linux || darwin) && (!select_request_types || (request_type_http && request_type_grpc))

package exporter

import (
	"context"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/grpctest"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		held := newHeldAnswers()
		server := grpctest.Start(t, grpctest.Options{Reflection: "v1", Answer: func(ctx context.Context, _, request string) (string, error) {
			if strings.Contains(request, `"hold"`) {
				held.wait(ctx.Done())
			}
			return `{"total": "42"}`, nil
		}})
		return []*budgetKind{{
			name: "grpc", held: held,
			request: "type: grpc\n      rpc: acme.queue.v1.QueueService/GetStats\n      message: '{\"queue\": \"{{param_hold:value}}\"}'\n      descriptors: reflection\n      denied_targets: [192.0.2.REV]",
			metric:  "expression: .total | tonumber", series: "grpc_value 42", server: server.Addr,
		}}
	})
}
