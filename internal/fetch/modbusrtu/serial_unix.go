//go:build linux || darwin

package modbusrtu

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func init() { openSerial = openTerminal }

// openTerminal opens s's port, without making it the exporter's controlling
// terminal and without blocking, so its reads end at a deadline, and sets
// the line: raw, 8 data bits, s's speed, parity and stop bits, and, on
// Linux, RS-485 mode. What the port received before is dropped.
func openTerminal(s *SerialConfig) (*os.File, error) {
	port, err := os.OpenFile(s.Device, os.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	raw, err := port.SyscallConn()
	if err != nil {
		_ = port.Close()
		return nil, err
	}
	var setErr error
	if err := raw.Control(func(fd uintptr) { setErr = setLine(int(fd), s) }); err != nil { // #nosec G115 -- a descriptor
		setErr = err
	}
	if setErr != nil {
		_ = port.Close()
		if errors.Is(setErr, unix.ENOTTY) {
			setErr = errors.New("it is not a serial port")
		}
		return nil, setErr
	}
	return port, nil
}
