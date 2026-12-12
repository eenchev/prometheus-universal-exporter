package modbusrtu

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// openSerial opens a serial port and sets its line: on Linux and macOS
// openTerminal (serial_unix.go), and elsewhere a refusal.
var openSerial = func(*SerialConfig) (*os.File, error) {
	return nil, errors.New("a serial port is read on Linux and macOS, and the exporter runs on " + runtime.GOOS + "; reach the devices through a gateway instead")
}

// ports holds a token for each serial port a scrape has used, by its path:
// a scrape takes it for as long as it uses the port, so the scrapes of a
// line take turns, as the line carries one request at a time.
var ports sync.Map

// openPort waits for s's port, within ctx, opens it and sets the line.
// Its reads and writes end at ctx's deadline. release closes it and lets
// the next scrape have it.
func openPort(ctx context.Context, s *SerialConfig) (port *os.File, release func(), err error) {
	token, _ := ports.LoadOrStore(s.Device, make(chan struct{}, 1))
	turn := token.(chan struct{})
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, fetch.NetFailure(ctx, fmt.Errorf("waiting for the serial port %s, which another scrape is reading: %w", s.Device, ctx.Err()))
	}
	port, err = openSerial(s)
	if err != nil {
		<-turn
		return nil, nil, fmt.Errorf("opening the serial port %s: %w", s.Device, err)
	}
	deadline, _ := ctx.Deadline()
	_ = port.SetDeadline(deadline)
	stop := fetch.EndOnDone(ctx, port.SetDeadline)
	return port, func() {
		stop()
		_ = port.Close()
		<-turn
	}, nil
}
