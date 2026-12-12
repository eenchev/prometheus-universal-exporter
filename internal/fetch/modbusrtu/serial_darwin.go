package modbusrtu

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

// setLine sets the line of the port fd as s says.
func setLine(fd int, s *SerialConfig) error {
	if s.RS485 {
		return errors.New("serial.rs485 is Linux's; on macOS use an adapter that switches the line by itself")
	}
	speed := uint64(s.Baud) // #nosec G115 -- one of rtuBauds
	t := &unix.Termios{Cflag: unix.CREAD | unix.CLOCAL | unix.CS8, Ispeed: speed, Ospeed: speed}
	if s.Parity != "none" {
		t.Cflag |= unix.PARENB
		t.Iflag |= unix.INPCK
		if s.Parity == "odd" {
			t.Cflag |= unix.PARODD
		}
	}
	if s.StopBits == 2 {
		t.Cflag |= unix.CSTOPB
	}
	t.Cc[unix.VMIN], t.Cc[unix.VTIME] = 1, 0
	if err := unix.IoctlSetTermios(fd, unix.TIOCSETA, t); err != nil {
		return fmt.Errorf("setting the line: %w", err)
	}
	// FREAD: drop what was received.
	return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, 1)
}
