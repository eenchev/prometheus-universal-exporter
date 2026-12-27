//go:build request_type_websocket && (!select_request_types || request_type_http)

package exporter

import (
	"bufio"
	"crypto/sha1" //nolint:gosec // RFC 6455's handshake
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A debug run of a websocket collector that sends a message shows three
// requests in its timeline, one after the other: the upgrade GET, with the
// connection's phases, the SEND and the READ of the messages.
func TestADebugRunOfAWebSocketCollectorShowsItsUpgradeSendAndRead(t *testing.T) {
	stub := testutil.NewTCPStub(t, func(conn net.Conn) {
		request, err := http.ReadRequest(bufio.NewReader(conn))
		if err != nil {
			return
		}
		sum := sha1.Sum([]byte(request.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // as above
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
		message := `{"queue":7}`
		_, _ = conn.Write(append([]byte{0x81, byte(len(message))}, message...))
		// Until the client's close frame.
		_, _ = conn.Read(make([]byte, 64))
	})
	url := "ws://" + localhostOf(t, stub.Addr) + "/feed"
	checkDebugTimeline(t, `collectors:
  - name: feed
    request:
      type: websocket
      send: subscribe
    transform:
      type: jq
    metrics:
      - name: feed_queue_length
        expression: .queue
`, "feed", url, "ws://"+unreachableAddr(t)+"/feed", "", []timelineEntry{
		{"GET", url, "101 Switching Protocols"}, {"SEND", url, "9 bytes"}, {"READ", url, "1 messages"},
	})
}
