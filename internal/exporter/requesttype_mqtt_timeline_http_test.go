//go:build request_type_mqtt && (!select_request_types || request_type_http)

package exporter

import (
	"io"
	"net"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A debug run of an mqtt collector shows three requests in its timeline,
// one after the other: the CONNECT, with the connection's phases, the
// SUBSCRIBE and the READ of the window; the account's password, sent in the
// CONNECT, is in no part of the run's answer.
func TestADebugRunOfAnMQTTCollectorShowsItsConnectSubscribeAndRead(t *testing.T) {
	stub := testutil.NewTCPStub(t, func(conn net.Conn) {
		packet := func() (byte, []byte) {
			head := make([]byte, 2)
			if _, err := io.ReadFull(conn, head); err != nil {
				return 0, nil
			}
			rest := make([]byte, head[1])
			_, _ = io.ReadFull(conn, rest)
			return head[0] >> 4, rest
		}
		for {
			switch kind, rest := packet(); kind {
			case 1:
				_, _ = conn.Write([]byte{0x20, 2, 0, 0})
			case 8:
				_, _ = conn.Write([]byte{0x90, 3, rest[0], rest[1], 0})
				publish := append([]byte{0, 9}, "sites/a/t"...)
				publish = append(publish, `{"celsius":21.5}`...)
				_, _ = conn.Write(append([]byte{0x31, byte(len(publish))}, publish...))
			default:
				return
			}
		}
	})
	password := testutil.WriteIn(t, t.TempDir(), "password", "hunter2")
	addr := localhostOf(t, stub.Addr)
	url := "mqtt://" + addr
	checkDebugTimeline(t, strings.ReplaceAll(`collectors:
  - name: sensors
    request:
      type: mqtt
      topics: [sites/#]
      max_messages: 1
      window: 20s
      username: exporter
      password_file: PASSWORD
    transform:
      type: jq
    metrics:
      - name: sensor_messages
        expression: .messages | length
`, "PASSWORD", password), "sensors", addr, unreachableAddr(t), "hunter2", []timelineEntry{
		{"CONNECT", url, "connected"}, {"SUBSCRIBE", url, "subscribed"}, {"READ", url, "1 message"},
	})
}
