package modbusrtu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/modbusregs"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The modbusrtu request type reads registers and bits from devices that
// speak Modbus RTU: meters, drives and controllers on an RS-485 line. It
// reaches them in one of two ways.
//
//   - Through a serial port of the exporter's own machine, request.serial:
//     the target is then the unit, 1 to 247, or empty for request.unit. The
//     port is the collector's, never the probe's, so a probe cannot open a
//     file of the exporter's machine.
//   - Through a gateway that passes RTU frames between TCP and its serial
//     line unchanged (RTU over TCP, a "transparent" or "raw" mode): the
//     target is the gateway's host:port, optionally /<unit>.
//
//	request:
//	  type: modbusrtu
//	  unit: 17
//	  serial:
//	    device: /dev/ttyUSB0
//	    baud: 9600
//	    parity: none
//	  read:
//	    - name: voltage
//	      table: input
//	      address: 0
//	      type: f32
//
// The reads are modbus's (modbusregs): each is one request, sent one after
// another, and the answer handed to the transforms is one JSON document of
// each read's value under its name. A frame is the unit, the request's
// protocol data unit and a CRC-16; an answer whose CRC is wrong, or of
// another unit or function, fails the scrape.
//
// A line carries one request at a time, so the scrapes of one serial port
// take turns, whichever collector they are of, with the silence of 3.5
// characters the protocol asks for between frames. A gateway queues the
// requests of its TCP connections itself.
//
// The type needs nothing outside the standard library and golang.org/x/sys,
// which sets up the serial port; a serial port is Linux's and macOS's.

// ModbusRTUConfig is a modbusrtu collector's own request keys: the serial
// port. unit and read, which modbus takes too, are of the common part
// (model.RequestConfig).
type ModbusRTUConfig struct {
	Serial *SerialConfig `yaml:"serial,omitempty"`
}

// SerialConfig is the serial port a collector reads its devices through,
// and how the line is set: 8 data bits, the parity and the stop bits.
type SerialConfig struct {
	Device   string `yaml:"device"`
	Baud     int    `yaml:"baud,omitempty"`
	Parity   string `yaml:"parity,omitempty"`
	StopBits int    `yaml:"stop_bits,omitempty"`
	// RS485 switches Linux's RS-485 mode of the port on, in which the
	// kernel drives the transmitter with RTS, as a UART wired to an RS-485
	// transceiver needs; a USB adapter switches by itself.
	RS485 bool `yaml:"rs485,omitempty"`
}

func rtuRequest(c *model.Collector) ModbusRTUConfig {
	own, _ := c.Request.Own.(ModbusRTUConfig)
	return own
}

const (
	// rtuTimeout bounds a scrape with no deadline of its own.
	rtuTimeout = 10 * time.Second
	// The units a request may be sent to: 0 is the broadcast, which no
	// device answers, and 248 to 255 are reserved (Modbus over Serial Line
	// 1.02, 2.2).
	rtuLowestUnit  = 1
	rtuHighestUnit = 247
	rtuDefaultUnit = 1
	// The line's defaults, the protocol's: 19200 baud, even parity, one
	// stop bit, and two without parity (Modbus over Serial Line 1.02, 2.5).
	rtuDefaultBaud   = 19200
	rtuDefaultParity = "even"
)

// rtuBauds are the baud rates a serial port is set to.
var rtuBauds = []int{1200, 2400, 4800, 9600, 19200, 38400, 57600, 115200, 230400}

// rtuParities are the values of serial.parity.
var rtuParities = []string{"none", "even", "odd"}

// rtuPorts are the schemes of a gateway target; its port is always written.
var rtuPorts = map[string]int{"": 502, "modbusrtu": 502}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name: fetch.RequestTypeModbusRTU,
		Counters: []fetch.TypeCounter{
			{Suffix: "reads_total", Help: "Reads this collector sent to its devices."},
			{Suffix: "exceptions_total", Help: "Those of them a device answered with an exception."},
			{Suffix: "crc_errors_total", Help: "Answers whose CRC did not match, a sign of noise or a wrong line setting."},
		},
		Fields:            []string{"unit", "read", "retry", "allowed_targets", "denied_targets"},
		Config:            ModbusRTUConfig{},
		KeyRules:          rtuKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout"},
		Requester:         rtuRequester{},
		JSONAnswer:        true,
		Stage:             "modbusrtu",
		OptionalTarget:    true,
		TargetHint: func(c *model.Collector) (string, string) {
			if c != nil && rtuRequest(c).Serial != nil {
				return "Unit", "1 to 247, or empty for request.unit"
			}
			return "Gateway", "host:port or modbusrtu://host:port/<unit>"
		},
		AnswerHint: "Paste the JSON document the exporter makes of the values read, as the Response of a run shows it",
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, "its label values")
		},
		SchemaRule: func() map[string]any {
			return map[string]any{"required": []any{"read"}}
		},
	})
}

// rtuRequester is the modbusrtu request type's Requester.
type rtuRequester struct{}

// Validate checks a modbusrtu collector's request and fills in its
// defaults.
func (rtuRequester) Validate(x *model.Collector) error {
	own := rtuRequest(x)
	if unit := x.Request.Unit; unit != nil && (*unit < rtuLowestUnit || *unit > rtuHighestUnit) {
		return fmt.Errorf("collector %q request.unit %d is not a unit address a device answers at, 1 to 247", x.Name, *unit)
	}
	reads, err := modbusregs.Check(x.Name, fetch.RequestTypeModbusRTU, x.Request.Read, !x.RequestNotMade)
	if err != nil {
		return err
	}
	x.Request.Read = reads
	if s := own.Serial; s != nil {
		serial := *s
		where := fmt.Sprintf("collector %q request.serial", x.Name)
		switch {
		case !filepath.IsAbs(serial.Device) || filepath.Clean(serial.Device) != serial.Device:
			return fmt.Errorf("%s.device %q is not the absolute path of a serial port, such as /dev/ttyUSB0", where, serial.Device)
		case fetch.HasPathParams(serial.Device):
			return fmt.Errorf("%s.device has a placeholder; the port is the collector's, used as it is written", where)
		case len(x.Request.AllowedTargets) > 0 || len(x.Request.DeniedTargets) > 0:
			return fmt.Errorf("collector %q sets allowed_targets or denied_targets with request.serial, which reaches no host; its targets are units", x.Name)
		}
		if serial.Baud == 0 {
			serial.Baud = rtuDefaultBaud
		}
		if !slices.Contains(rtuBauds, serial.Baud) {
			return fmt.Errorf("%s.baud %d is not one of %v", where, serial.Baud, rtuBauds)
		}
		if serial.Parity == "" {
			serial.Parity = rtuDefaultParity
		}
		if !slices.Contains(rtuParities, serial.Parity) {
			return fmt.Errorf("%s.parity %q is not none, even or odd", where, serial.Parity)
		}
		if serial.StopBits == 0 {
			serial.StopBits = 1
			if serial.Parity == "none" {
				serial.StopBits = 2
			}
		}
		if serial.StopBits != 1 && serial.StopBits != 2 {
			return fmt.Errorf("%s.stop_bits %d is not 1 or 2", where, serial.StopBits)
		}
		own.Serial = &serial
	}
	x.Request.Own = own
	return nil
}

// rtuTarget is where a scrape sends its frames: a gateway's address, or
// the collector's serial port (device), and the unit asked.
type rtuTarget struct {
	gateway fetch.NetAddress
	device  string
	unit    byte
}

// label is the url label of a request: modbusrtu://host:port/<unit> through
// a gateway, modbusrtu:<device>/<unit> on a serial port.
func (t rtuTarget) label() string {
	if t.device != "" {
		return "modbusrtu:" + t.device + "/" + strconv.Itoa(int(t.unit))
	}
	return "modbusrtu://" + t.gateway.HostPort + "/" + strconv.Itoa(int(t.unit))
}

// parseTarget reads a target of c: a unit, or nothing, for a collector of
// a serial port; host:port or modbusrtu://host:port, and /<unit> after it,
// for a gateway.
func parseTarget(c *model.Collector, raw string) (rtuTarget, error) {
	own := rtuRequest(c)
	unit := rtuDefaultUnit
	if c.Request.Unit != nil {
		unit = *c.Request.Unit
	}
	target := strings.TrimSpace(raw)
	if own.Serial != nil {
		if target != "" {
			n, err := strconv.Atoi(target)
			if err != nil || n < rtuLowestUnit || n > rtuHighestUnit || strconv.Itoa(n) != target {
				return rtuTarget{}, fmt.Errorf("target %q is not a unit, 1 to 247: collector %q reads the devices on its serial port %s, so a target names one of them, or none for request.unit", raw, c.Name, own.Serial.Device)
			}
			unit = n
		}
		return rtuTarget{device: own.Serial.Device, unit: byte(unit)}, nil // #nosec G115 -- 1 to 247
	}
	if target == "" {
		return rtuTarget{}, fetch.ErrMissingTarget
	}
	// A gateway has no port of the protocol's own, so its target names one.
	hostPort := strings.TrimPrefix(target, "modbusrtu://")
	if i := strings.IndexAny(hostPort, "/?#"); i >= 0 {
		hostPort = hostPort[:i]
	}
	if _, _, err := net.SplitHostPort(hostPort); err != nil {
		return rtuTarget{}, fmt.Errorf("target %q names no port; a modbusrtu target is the gateway's host:port, the port its RTU-over-TCP server listens on, or modbusrtu://host:port/<unit>", raw)
	}
	a, err := fetch.ParseNetTarget("modbusrtu", target, rtuPorts, true)
	if err != nil {
		return rtuTarget{}, err
	}
	if unit, err = modbusregs.UnitAfter(target, a.Rest, unit, rtuLowestUnit, rtuHighestUnit, "modbusrtu://host:4001/17"); err != nil {
		return rtuTarget{}, err
	}
	return rtuTarget{gateway: a, unit: byte(unit)}, nil // #nosec G115 -- 1 to 247
}

// CheckTarget checks a modbusrtu collector's target.
func (rtuRequester) CheckTarget(c *model.Collector, target string, _ bool) error {
	_, err := parseTarget(c, target)
	return err
}

// Label is the url label of a modbusrtu request.
func (rtuRequester) Label(target string, c *model.Collector, _ fetch.RequestOverrides) (string, error) {
	t, err := parseTarget(c, target)
	if err != nil {
		return "", err
	}
	return t.label(), nil
}

// Method is the http_method label of a modbusrtu request.
func (rtuRequester) Method(*model.Collector, fetch.RequestOverrides) string { return "READ" }

// Display renders a modbusrtu target for logs and labels: a unit, or a
// gateway's address, neither of which carries a credential.
func (rtuRequester) Display(target string) string { return strings.TrimSpace(target) }

// rtuLine is what a scrape sends its frames on and reads the answers from.
type rtuLine struct {
	io.Writer
	r *bufio.Reader
	// silence is how long the line stays quiet before a frame, 3.5
	// characters on a serial port, none through a gateway.
	silence time.Duration
}

// Fetch performs the reads of a modbusrtu collector.
func (rtuRequester) Fetch(ctx context.Context, raw string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	target, err := parseTarget(c, raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, rtuTimeout)
	defer cancel()
	label := target.label()
	var line rtuLine
	if serial := rtuRequest(c).Serial; serial != nil {
		fetch.TraceRequest(ctx, "OPEN", label, http.Header{"Modbus-Serial": {serialShown(serial)}}, "", false)
		port, release, err := openPort(ctx, serial)
		if err != nil {
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
		defer release()
		fetch.TraceOutcome(ctx, "opened")
		line = rtuLine{Writer: port, r: bufio.NewReader(port), silence: silence(serial.Baud)}
	} else {
		if ctx, err = fetch.NetGuard(ctx, c, "modbusrtu", target.gateway.HostPort); err != nil {
			return nil, err
		}
		fetch.TraceRequest(ctx, "CONNECT", label, nil, "", false)
		conn, err := fetch.NetDial(ctx, target.gateway, nil)
		if err != nil {
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
		defer conn.End()
		fetch.TraceOutcome(ctx, "connected")
		line = rtuLine{Writer: conn, r: conn.Reader}
	}
	values := map[string]any{}
	for i, read := range c.Request.Read {
		shown := fmt.Sprintf("%s %s %d", read.Name, read.Table, read.Address)
		fetch.TraceRequest(ctx, "READ", label, http.Header{"Modbus-Read": {shown}}, "", false)
		fetch.CountType(ctx, "reads_total", "", 1)
		data, err := exchange(ctx, line, target.unit, read)
		if err != nil {
			err = fmt.Errorf("request.read[%d] (%s) of %s: %w", i, read.Name, label, err)
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
		fetch.TraceOutcome(ctx, strconv.Itoa(len(data))+" bytes")
		values[read.Name] = modbusregs.Values(read, data)
	}
	body, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	fetch.TraceFacts(ctx, fetch.IntFact("modbusrtu.reads", len(values)), fetch.IntFact("modbusrtu.unit", int(target.unit)))
	return fetch.JSONBody(body, raw, c, start), nil
}

// serialShown is how a port is set, as a trace shows it: 9600 8N1.
func serialShown(s *SerialConfig) string {
	return fmt.Sprintf("%s %d 8%s%d", s.Device, s.Baud, strings.ToUpper(s.Parity[:1]), s.StopBits)
}

// silence is the 3.5 characters of quiet that end a frame at baud, a
// character being 11 bits, and 1.75ms above 19200 baud (Modbus over Serial
// Line 1.02, 2.5.1.1).
func silence(baud int) time.Duration {
	if baud > 19200 {
		return 1750 * time.Microsecond
	}
	return time.Duration(float64(time.Second) * 3.5 * 11 / float64(baud))
}

// exchange sends one read to unit and returns the data bytes of its answer.
// The frame is the unit, the read's protocol data unit and its CRC, low
// byte first; so is the answer's.
func exchange(ctx context.Context, line rtuLine, unit byte, read modbusregs.Read) ([]byte, error) {
	frame := append([]byte{unit}, modbusregs.PDU(read)...)
	frame = appendCRC(frame)
	if line.silence > 0 {
		time.Sleep(line.silence)
	}
	if _, err := line.Write(frame); err != nil {
		return nil, fetch.NetFailure(ctx, err)
	}
	// The unit and the function, then what the function says follows: an
	// exception's code, or the count of the data's bytes and the data, and
	// the CRC.
	answer := make([]byte, 3, 260)
	if _, err := io.ReadFull(line.r, answer); err != nil {
		return nil, readFailure(ctx, unit, err, "before it answered")
	}
	rest := 2
	if answer[1]&0x80 == 0 {
		rest += int(answer[2])
	}
	answer = answer[:3+rest]
	if _, err := io.ReadFull(line.r, answer[3:]); err != nil {
		return nil, readFailure(ctx, unit, err, "in the middle of its answer")
	}
	if crc(answer[:len(answer)-2]) != uint16(answer[len(answer)-2])|uint16(answer[len(answer)-1])<<8 {
		fetch.CountType(ctx, "crc_errors_total", "", 1)
		return nil, model.Errorf("the answer's CRC does not match: %s; check the line's baud, parity and stop bits, its termination, and that no other master speaks on it", model.Bare(fmt.Sprintf("% x", answer)))
	}
	if answer[0] != unit {
		return nil, model.Errorf("the answer is of unit %s, not %d, the one asked", model.Bare(strconv.Itoa(int(answer[0]))), unit)
	}
	data, err := modbusregs.Data(read, answer[1:len(answer)-2])
	if errors.As(err, new(modbusregs.Exception)) {
		fetch.CountType(ctx, "exceptions_total", "", 1)
	}
	return data, err
}

// readFailure is the failure of reading an answer of unit, when.
func readFailure(ctx context.Context, unit byte, err error, when string) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		err = fmt.Errorf("the line closed %s", when)
	}
	if ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded) {
		return fetch.NetFailure(ctx, fmt.Errorf("unit %d did not answer: %w", unit, err))
	}
	return fetch.NetFailure(ctx, err)
}

// appendCRC appends the frame's CRC, low byte first.
func appendCRC(frame []byte) []byte {
	sum := crc(frame)
	return append(frame, byte(sum), byte(sum>>8)) // #nosec G115 -- its two bytes
}

// crc is Modbus's CRC-16: polynomial 0xA001, reflected, from 0xFFFF.
func crc(b []byte) uint16 {
	sum := uint16(0xFFFF)
	for _, c := range b {
		sum ^= uint16(c)
		for range 8 {
			if sum&1 != 0 {
				sum = sum>>1 ^ 0xA001
			} else {
				sum >>= 1
			}
		}
	}
	return sum
}

// rtuKeyRules is what the configuration schema says of a modbusrtu
// collector's own keys.
func rtuKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"serial":           {"required": []string{"device"}, "description": "modbusrtu: the serial port the devices are on, whose targets are their units; left out, the target is a gateway that passes RTU frames over TCP. See docs/MODBUSRTU.md#a-serial-port."},
		"serial.device":    {"pattern": `^/`, "description": "The serial port's absolute path, such as /dev/ttyUSB0 or /dev/serial/by-id/..."},
		"serial.baud":      {"minimum": 0, "maximum": 230400, "description": "The line's speed: 1200, 2400, 4800, 9600, 19200, 38400, 57600, 115200 or 230400; 19200, the protocol's default, when left out."},
		"serial.parity":    {"enum": fetch.SchemaOptionalEnum(rtuParities), "description": "none, even, the protocol's default, or odd."},
		"serial.stop_bits": {"minimum": 0, "maximum": 2, "description": "1 or 2; 1 when left out, or 2 with parity none, as the protocol asks."},
		"serial.rs485":     {"description": "Linux: switch the port's RS-485 mode on, in which the kernel drives the transceiver with RTS, for a UART wired to one; a USB adapter needs it not."},
	}
}
