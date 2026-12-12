package modbusrtu

import (
	"os"
	"strconv"
	"sync"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/modbusregs"
	"golang.org/x/sys/unix"
)

// pseudoTerminal opens a pseudo-terminal: its master, which plays the line
// of devices, and the path of its slave, a serial port as the exporter
// opens one.
func pseudoTerminal(t *testing.T) (*os.File, string) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	fd := int(master.Fd()) // #nosec G115 -- a descriptor
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	device := "/dev/pts/" + strconv.Itoa(n)
	// The slave held open, so the master is not ended each time a scrape
	// closes the port.
	held, err := os.OpenFile(device, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	return master, device
}

// On a serial port, a target is a unit of the line, or none for
// request.unit, and the scrapes of one port take turns: each one's frames
// and answers are whole, never mixed with another's.
func TestAModbusRTUScrapeOnASerialPort(t *testing.T) {
	master, device := pseudoTerminal(t)
	d := rtuDevice{units: map[byte]bool{1: true, 2: true}, holding: map[uint16]uint16{0: 230, 1: 231}}
	go d.serve(master, master)
	c := rtuCollector(t, rtuConfig{Read: []modbusregs.Read{{Name: "volts", Count: 2}}, Serial: &SerialConfig{Device: device, Baud: 115200, Parity: "none"}})
	var wg sync.WaitGroup
	for _, target := range []string{"", "2", "", "2"} {
		wg.Go(func() {
			doc, err := scrape(t, c, target)
			if err != nil {
				t.Errorf("target %q: %v", target, err)
				return
			}
			if volts, _ := doc["volts"].([]any); len(volts) != 2 || volts[0] != float64(230) || volts[1] != float64(231) {
				t.Errorf("target %q: %v", target, doc)
			}
		})
	}
	wg.Wait()
	if label, _ := (rtuRequester{}).Label("2", c, fetch.RequestOverrides{}); label != "modbusrtu:"+device+"/2" {
		t.Errorf("label %q", label)
	}
	notAPort := rtuCollector(t, rtuConfig{Read: []modbusregs.Read{{Name: "v"}}, Serial: &SerialConfig{Device: "/dev/null"}})
	if _, err := scrape(t, notAPort, ""); err == nil || err.Error() != "opening the serial port /dev/null: it is not a serial port" {
		t.Errorf("/dev/null: %v", err)
	}
}
