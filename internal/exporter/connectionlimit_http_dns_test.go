//go:build (linux || darwin) && (!select_request_types || (request_type_http && request_type_dns))

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

func init() {
	limitKinds = append(limitKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		server := testutil.NewDNSStub(t, testutil.DNSA("target.example", "192.0.2.7"))
		return []*budgetKind{{
			name: "dns", request: "type: dns\n      record_type: A\n      server: " + server.Addr,
			metric: "expression: .count", series: "dns_value 1", server: server.Addr,
			target: func(string) string { return "target.example" },
		}}
	})
}
