package modbusrtu

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/unix"
)

// linuxBauds are the termios speeds of the baud rates.
var linuxBauds = map[int]uint32{
	1200: unix.B1200, 2400: unix.B2400, 4800: unix.B4800, 9600: unix.B9600, 19200: unix.B19200,
	38400: unix.B38400, 57600: unix.B57600, 115200: unix.B115200, 230400: unix.B230400,
}

// setLine sets the line of the port fd as s says.
func setLine(fd int, s *SerialConfig) error {
	speed := linuxBauds[s.Baud]
	t := &unix.Termios{Cflag: unix.CREAD | unix.CLOCAL | unix.CS8 | speed, Ispeed: speed, Ospeed: speed}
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
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, t); err != nil {
		return fmt.Errorf("setting the line: %w", err)
	}
	if s.RS485 {
		// struct serial_rs485: the flags, the delays of RTS before and
		// after sending, and padding. RTS is high while sending.
		rs485 := struct {
			flags, before, after uint32
			padding              [5]uint32
		}{flags: 1 | 2} // SER_RS485_ENABLED | SER_RS485_RTS_ON_SEND
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCSRS485, uintptr(unsafe.Pointer(&rs485))); errno != 0 { //nolint:gosec // G103: the ioctl takes the struct's address
			return fmt.Errorf("switching RS-485 mode on (serial.rs485): %w", errno)
		}
	}
	return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH)
}
