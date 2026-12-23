package modbusrtu

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/modbusregs"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// rtuDevice is a line of Modbus RTU devices as the tests need one: the
// units it answers as, their holding registers by address, read with
// function 3, and exception 2 for an address none has. mangle changes an
// answer's frame before it is sent.
type rtuDevice struct {
	units   map[byte]bool
	holding map[uint16]uint16
	mangle  func([]byte) []byte
}

// serve answers the frames read from r on w until r ends. A frame of
// another unit is not answered, as a device on a line answers its own
// alone.
func (d rtuDevice) serve(r io.Reader, w io.Writer) {
	for {
		frame := make([]byte, 8)
		if _, err := io.ReadFull(r, frame); err != nil {
			return
		}
		if !bytes.Equal(modbusregs.AppendCRC(slices.Clone(frame[:6])), frame[:8]) || !d.units[frame[0]] {
			continue
		}
		function, address, quantity := frame[1], binary.BigEndian.Uint16(frame[2:]), int(binary.BigEndian.Uint16(frame[4:]))
		pdu := []byte{function, byte(quantity * 2)}
		for i := range quantity {
			value, ok := d.holding[address+uint16(i)]
			if function != 3 || !ok {
				pdu = []byte{function | 0x80, 2}
				break
			}
			pdu = binary.BigEndian.AppendUint16(pdu, value)
		}
		answer := modbusregs.AppendCRC(append([]byte{frame[0]}, pdu...))
		if d.mangle != nil {
			answer = d.mangle(answer)
		}
		if _, err := w.Write(answer); err != nil {
			return
		}
	}
}

// gateway is a stand-in RTU-over-TCP gateway with d on its line.
func gateway(t *testing.T, d rtuDevice) *testutil.TCPStub {
	t.Helper()
	return testutil.NewTCPStub(t, func(conn net.Conn) { d.serve(conn, conn) })
}

// rtuConfig is a collector's keys, its unit and reads of the common part.
type rtuConfig struct {
	Unit   *int
	Read   []modbusregs.Read
	Serial *SerialConfig
}

func (own rtuConfig) request() model.RequestConfig {
	r := model.RequestConfig{Type: fetch.RequestTypeModbusRTU, Unit: own.Unit, Read: own.Read}
	if own.Serial != nil {
		r.Own = ModbusRTUConfig{Serial: own.Serial}
	}
	return r
}

func rtuCollector(t *testing.T, own rtuConfig) *model.Collector {
	t.Helper()
	c := &model.Collector{Name: "meter", Request: own.request()}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func scrape(t *testing.T, c *model.Collector, target string) (map[string]any, error) {
	t.Helper()
	return scrapeWithin(t, c, target, 30*time.Second)
}

func scrapeWithin(t *testing.T, c *model.Collector, target string, timeout time.Duration) (map[string]any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(fetch.WithTypeCounts(context.Background(), &fetch.TypeCounts{}), timeout)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{}, nil)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc, nil
}

// A scrape that ends does not wait out the silence before a frame, and
// sends nothing.
func TestAnEndedScrapeDoesNotWaitOutTheSilence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var sent strings.Builder
	_, err := exchange(ctx, rtuLine{Writer: &sent, silence: time.Hour}, 1, modbusregs.Read{Name: "v", Table: "holding", Type: "uint16", Count: 1})
	if !errors.Is(err, context.Canceled) || sent.Len() != 0 {
		t.Errorf("err=%v, %d bytes sent; want it cancelled at once, nothing sent", err, sent.Len())
	}
}

// Through a gateway, a scrape reads each read of the unit the target
// names, or of request.unit, as modbus decodes its registers.
func TestAModbusRTUScrapeThroughAGateway(t *testing.T) {
	d := rtuDevice{units: map[byte]bool{17: true}, holding: map[uint16]uint16{10: 0x0001, 11: 0x86a0, 20: 2301}}
	stub := gateway(t, d)
	unit := 17
	c := rtuCollector(t, rtuConfig{Unit: &unit, Read: []modbusregs.Read{{Name: "energy", Address: 10, Type: "u32"}, {Name: "volts", Address: 20}}})
	doc, err := scrape(t, c, stub.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if doc["energy"] != float64(100000) || doc["volts"] != float64(2301) {
		t.Errorf("document %v", doc)
	}
	testutil.GrowDeadline(t, 500*time.Millisecond, func(timeout time.Duration) error {
		if _, err := scrapeWithin(t, c, "modbusrtu://"+stub.Addr+"/18", timeout); err == nil || !strings.Contains(err.Error(), "unit 18 did not answer") {
			return fmt.Errorf("a unit nobody is: %w", err)
		}
		return nil
	})
	if label, _ := (rtuRequester{}).Label(stub.Addr+"/17", c, fetch.RequestOverrides{}); label != "modbusrtu://"+stub.Addr+"/17" {
		t.Errorf("label %q", label)
	}
}

// An exception fails the scrape naming the read, and an answer whose CRC
// does not match fails it saying what to check.
func TestAModbusRTUScrapeFailsOnAnExceptionOrABadCRC(t *testing.T) {
	c := rtuCollector(t, rtuConfig{Read: []modbusregs.Read{{Name: "volts", Address: 99}}})
	stub := gateway(t, rtuDevice{units: map[byte]bool{1: true}, holding: map[uint16]uint16{}})
	_, err := scrape(t, c, stub.Addr)
	if err == nil || !strings.Contains(err.Error(), "request.read[0] (volts) of modbusrtu://"+stub.Addr+"/1: the device answered with exception 2") {
		t.Errorf("exception: %v", err)
	}
	noisy := gateway(t, rtuDevice{units: map[byte]bool{1: true}, holding: map[uint16]uint16{99: 1}, mangle: func(b []byte) []byte {
		b[len(b)-1] ^= 0xff
		return b
	}})
	if _, err := scrape(t, c, noisy.Addr); err == nil || !strings.Contains(err.Error(), "the answer's CRC does not match") {
		t.Errorf("bad CRC: %v", err)
	}
}

// An answer whose byte count a garbled line changed fails the scrape at
// once, saying so and what to check, rather than waiting for the bytes it
// says until the deadline.
func TestAModbusRTUScrapeFailsAtOnceOnAGarbledByteCount(t *testing.T) {
	c := rtuCollector(t, rtuConfig{Read: []modbusregs.Read{{Name: "volts", Address: 99}}})
	stub := gateway(t, rtuDevice{units: map[byte]bool{1: true}, holding: map[uint16]uint16{99: 1}, mangle: func(b []byte) []byte {
		b[2] = 200
		return b
	}})
	_, err := scrape(t, c, stub.Addr)
	if want := "the answer says it holds 200 bytes of data, where 1 registers take 2; check the line's baud"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("err=%v, want %q", err, want)
	}
}

// What a collector and a target may be: a unit a device answers at, a
// serial port by its absolute path and a line setting there is, and a
// gateway's port always written.
func TestModbusRTUConfigurationRules(t *testing.T) {
	reads := []modbusregs.Read{{Name: "v"}}
	for name, own := range map[string]rtuConfig{
		"a unit that is the broadcast": {Unit: new(0), Read: reads},
		"a relative device":            {Read: reads, Serial: &SerialConfig{Device: "ttyUSB0"}},
		"a baud there is not":          {Read: reads, Serial: &SerialConfig{Device: "/dev/ttyUSB0", Baud: 9601}},
		"a parity there is not":        {Read: reads, Serial: &SerialConfig{Device: "/dev/ttyUSB0", Parity: "mark"}},
		"three stop bits":              {Read: reads, Serial: &SerialConfig{Device: "/dev/ttyUSB0", StopBits: 3}},
		"no read":                      {},
	} {
		c := &model.Collector{Name: "m", Request: own.request()}
		if err := fetch.ValidateRequest(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	retried := &model.Collector{Name: "m", Request: rtuConfig{Read: reads, Serial: &SerialConfig{Device: "/dev/ttyUSB0"}}.request()}
	retried.Request.Retry.Attempts = 2
	if err := fetch.ValidateRequest(retried); err == nil || !strings.Contains(err.Error(), "retry") {
		t.Errorf("retry with a serial port: %v", err)
	}
	serial := rtuCollector(t, rtuConfig{Read: reads, Serial: &SerialConfig{Device: "/dev/ttyUSB0", Parity: "none"}})
	if s := rtuRequest(serial).Serial; s.Baud != 19200 || s.StopBits != 2 {
		t.Errorf("defaults %+v, want 19200 baud and two stop bits without parity", s)
	}
	gatewayed := rtuCollector(t, rtuConfig{Read: reads})
	for _, check := range []struct {
		c       *model.Collector
		target  string
		refused bool
	}{
		{serial, "", false}, {serial, "17", false}, {serial, "248", true}, {serial, "/dev/ttyS0", true},
		{gatewayed, "", true}, {gatewayed, "gw.plant", true}, {gatewayed, "gw.plant:4001", false},
		{gatewayed, "modbusrtu://gw.plant:4001/17", false}, {gatewayed, "modbusrtu://gw.plant/17", true},
		{gatewayed, "gw.plant:4001/0", true},
	} {
		if err := fetch.CheckTarget(check.c, check.target, false); (err != nil) != check.refused {
			t.Errorf("target %q of %v: %v", check.target, rtuRequest(check.c).Serial != nil, err)
		}
	}
	if err := fetch.CheckTarget(gatewayed, "", false); !errors.Is(err, fetch.ErrMissingTarget) {
		t.Errorf("a gateway's empty target: %v", err)
	}
}

// A line that closes before the answer or in its middle, and a unit that
// never answers, fail the scrape saying which.
func TestAModbusRTUScrapeOfALineThatEndsSaysWhen(t *testing.T) {
	c := rtuCollector(t, rtuConfig{Read: []modbusregs.Read{{Name: "volts", Address: 99}}})
	for want, cut := range map[string]int{"the line closed before it answered": 2, "the line closed in the middle of its answer": 4} {
		stub := testutil.NewTCPStub(t, func(conn net.Conn) {
			var buf bytes.Buffer
			rtuDevice{units: map[byte]bool{1: true}, holding: map[uint16]uint16{99: 1}}.serve(io.LimitReader(conn, 8), &buf)
			_, _ = conn.Write(buf.Bytes()[:cut])
		})
		if _, err := scrape(t, c, stub.Addr); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	silent := gateway(t, rtuDevice{units: map[byte]bool{2: true}})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := fetch.FetchCollector(ctx, silent.Addr, c, fetch.RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), "unit 1 did not answer") {
		t.Errorf("a unit that never answers: %v", err)
	}
}

// The quiet before a frame is 3.5 characters of 11 bits, and 1.75ms above
// 19200 baud.
func TestTheSilenceBeforeAFrame(t *testing.T) {
	if got := silence(9600); got < 4*time.Millisecond || got > 4100*time.Microsecond {
		t.Errorf("at 9600 baud %s", got)
	}
	if got := silence(115200); got != 1750*time.Microsecond {
		t.Errorf("at 115200 baud %s", got)
	}
}
