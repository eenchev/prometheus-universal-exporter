package fetch

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func init() {
	boundUnacked = func(c syscall.RawConn, most time.Duration) {
		_ = c.Control(func(fd uintptr) {
			_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(most.Milliseconds()))
		})
	}
}
