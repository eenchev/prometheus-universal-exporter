package fetch

import (
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A kept connection is given up once what is sent on it goes unacknowledged,
// which a scrape's own is not.
func TestAKeptConnectionIsGivenUpUnacknowledged(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	timeout := func() (most time.Duration) {
		t.Helper()
		k.want(t, "1")
		k.mu.Lock()
		defer k.mu.Unlock()
		raw, err := k.oldest.Front().Value.(*Held[*keptLine]).kept.Net.Conn.(syscall.Conn).SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		if err := raw.Control(func(fd uintptr) {
			n, err := unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT)
			if err != nil {
				t.Error(err)
			}
			most = time.Duration(n) * time.Millisecond
		}); err != nil {
			t.Fatal(err)
		}
		return most
	}
	if got := timeout(); got != keptUnackedMost {
		t.Errorf("TCP_USER_TIMEOUT is %s, want %s", got, keptUnackedMost)
	}
}
