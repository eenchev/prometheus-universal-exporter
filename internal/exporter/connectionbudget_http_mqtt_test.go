//go:build (linux || darwin) && (!select_request_types || request_type_http) && request_type_mqtt

package exporter

import (
	"io"
	"net"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		// A broker that takes any login and publishes 21 on topic t once it
		// is subscribed to.
		broker := testutil.NewTCPStub(t, func(conn net.Conn) {
			for {
				head := make([]byte, 2)
				if _, err := io.ReadFull(conn, head); err != nil {
					return
				}
				rest := make([]byte, head[1])
				if _, err := io.ReadFull(conn, rest); err != nil {
					return
				}
				switch head[0] >> 4 {
				case 1:
					_, _ = conn.Write([]byte{0x20, 2, 0, 0})
				case 8:
					_, _ = conn.Write([]byte{0x90, 3, rest[0], rest[1], 0, 0x31, 5, 0, 1, 't', '2', '1'})
				case 12:
					_, _ = conn.Write([]byte{0xD0, 0})
				case 14:
					return
				}
			}
		})
		return []*budgetKind{{
			name: "mqtt", few: 2,
			request: "type: mqtt\n      topics: [t]\n      window: 200ms\n      keep_connection: true\n      idle_timeout: 100REVs",
			metric:  "expression: .messages[0].json", series: "mqtt_value 21", server: broker.Addr,
		}}
	})
}
