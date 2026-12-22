package fetch

import (
	"net"
	"syscall"
	"time"
)

// keptUnackedMost is how long what is sent on a connection kept may go
// unacknowledged before the connection is given up. A host that lost power,
// or a firewall that forgot the connection, answers nothing at all, which a
// server that is only slow does at once. So the scrape learns that it is
// gone while there is time to ask again on a new one.
const keptUnackedMost = 3 * time.Second

// boundUnacked, where the system has it (unacked_linux.go), sets how long a
// socket's sent bytes, or its keepalive probes, may go unacknowledged.
var boundUnacked func(c syscall.RawConn, most time.Duration)

// BoundUnacked has the system close conn once what was sent on it went
// unacknowledged for keptUnackedMost.
func BoundUnacked(conn net.Conn) {
	if boundUnacked == nil {
		return
	}
	for {
		// A TLS connection's own.
		within, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			break
		}
		conn = within.NetConn()
	}
	if socket, ok := conn.(syscall.Conn); ok {
		if raw, err := socket.SyscallConn(); err == nil {
			boundUnacked(raw, keptUnackedMost)
		}
	}
}
