package solarmanv5

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/modbusregs"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The solarmanv5 request type reads the registers of an inverter through
// its Solarman data logger, the Wi-Fi or LAN stick that Deye, Sunsynk,
// Sofar and many other inverters and batteries ship with. The logger
// passes Modbus RTU frames to the inverter on its RS-485 port, each wrapped
// in a frame of Solarman's protocol V5, over TCP, port 8899. A frame names
// the logger by its serial number, which the logger answers only to, so a
// target is the logger's address and its serial number, the one on its
// label: host[:8899]/<serial>, and /<unit> after it for another unit than
// request.unit, 1 when left out.
//
//	request:
//	  type: solarmanv5
//	  read:
//	    - name: battery_soc
//	      address: 588
//
// The reads are modbus's (modbusregs): each is one V5 request, sent one
// after another, and the answer handed to the transforms is one JSON
// document of each read's value under its name. A V5 frame is checked for
// its start, length, checksum, end and sequence number; a frame the logger
// sends of its own, such as a heartbeat, is passed over. The RTU frame in
// it is checked as modbusrtu checks one: its CRC, unit and function.
//
// The type needs nothing outside the standard library.

const (
	// v5Timeout bounds a scrape with no deadline of its own.
	v5Timeout = 10 * time.Second
	// The units a request may be sent to, as on any RTU line.
	lowestUnit  = 1
	highestUnit = 247
	defaultUnit = 1

	// A V5 frame: the start, the length of the payload, the control code,
	// the sequence number and the logger's serial number, all little
	// endian; the payload; a checksum and the end.
	v5Start         = 0xa5
	v5End           = 0x15
	v5Header        = 11
	v5Trailer       = 2
	controlRequest  = 0x4510
	controlResponse = 0x1510
	// The payload of a request: the frame type, 2 for an inverter, the
	// sensor type and three times, all 0; then the RTU frame. An answer's
	// has the frame type, a status and the three times before it.
	frameTypeInverter = 0x02
	requestPayload    = 15
	answerPayload     = 14
	// maxPayload is far over what an answer of 125 registers takes.
	maxPayload = 1024
)

// v5Ports are the schemes of a target and the port each defaults to.
var v5Ports = map[string]int{"": 8899, "solarmanv5": 8899}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name: fetch.RequestTypeSolarmanV5,
		Counters: []fetch.TypeCounter{
			{Suffix: "reads_total", Help: "Reads this collector sent through its loggers."},
			{Suffix: "exceptions_total", Help: "Those of them a device answered with an exception."},
			{Suffix: "no_answers_total", Help: "Those of them a logger answered without the device's answer, as when nothing answers as the unit on its RS-485 port."},
		},
		Fields:            []string{"unit", "read", "retry", "allowed_targets", "denied_targets"},
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout"},
		Requester:         v5Requester{},
		JSONAnswer:        true,
		Stage:             "solarmanv5",
		TargetHint: func(*model.Collector) (string, string) {
			return "Logger", "host/<serial>, host:8899/<serial> or solarmanv5://host:8899/<serial>/<unit>"
		},
		AnswerHint:   "Paste the JSON document the exporter makes of the values read, as the Response of a run shows it",
		UnusedParams: fetch.UnusedParamsInLabels,
		SchemaRule: func() map[string]any {
			return map[string]any{"required": []any{"read"}}
		},
	})
}

// v5Requester is the solarmanv5 request type's Requester.
type v5Requester struct{}

// Validate checks a solarmanv5 collector's request and fills in its
// defaults.
func (v5Requester) Validate(x *model.Collector) error {
	if unit := x.Request.Unit; unit != nil && (*unit < lowestUnit || *unit > highestUnit) {
		return fmt.Errorf("collector %q request.unit %d is not a unit address a device answers at, 1 to 247", x.Name, *unit)
	}
	reads, err := modbusregs.Check(x.Name, fetch.RequestTypeSolarmanV5, x.Request.Read, !x.RequestNotMade)
	if err != nil {
		return err
	}
	x.Request.Read = reads
	return nil
}

// v5Target is where a scrape sends its frames: the logger's address and
// serial number, and the unit asked.
type v5Target struct {
	address fetch.NetAddress
	serial  uint32
	unit    byte
}

// label is the url label of a request: solarmanv5://host:port/serial/unit.
func (t v5Target) label() string {
	return "solarmanv5://" + t.address.HostPort + "/" + strconv.FormatUint(uint64(t.serial), 10) + "/" + strconv.Itoa(int(t.unit))
}

// parseTarget reads a target of c: host, host:port or
// solarmanv5://host:port, then /<serial> and an optional /<unit>.
func parseTarget(c *model.Collector, raw string) (v5Target, error) {
	a, err := fetch.ParseNetTarget("solarmanv5", raw, v5Ports, true)
	if err != nil {
		return v5Target{}, err
	}
	if strings.Contains(a.Rest, "?") {
		return v5Target{}, fmt.Errorf("target %q has a query; a solarmanv5 target is host:port/<serial>, and /<unit> after it", raw)
	}
	serialText, unitText, _ := strings.Cut(strings.TrimPrefix(a.Rest, "/"), "/")
	serial, err := strconv.ParseUint(serialText, 10, 32)
	if err != nil || serial == 0 || strconv.FormatUint(serial, 10) != serialText {
		return v5Target{}, fmt.Errorf("target %q names no logger serial number after its address; a solarmanv5 target is host:port/<serial>, the serial number on the logger's label, such as 192.168.1.50/2712345678, and /<unit> after it", raw)
	}
	unit := defaultUnit
	if c.Request.Unit != nil {
		unit = *c.Request.Unit
	}
	if unit, err = modbusregs.UnitAfter(raw, unitText, unit, lowestUnit, highestUnit, "solarmanv5://host:8899/2712345678/1"); err != nil {
		return v5Target{}, err
	}
	return v5Target{address: a, serial: uint32(serial), unit: byte(unit)}, nil // #nosec G115 -- 1 to 247
}

// CheckTarget checks a solarmanv5 collector's target.
func (v5Requester) CheckTarget(c *model.Collector, target string, _ bool) error {
	_, err := parseTarget(c, target)
	return err
}

// Label is the url label of a solarmanv5 request.
func (v5Requester) Label(target string, c *model.Collector, _ fetch.RequestOverrides) (string, error) {
	t, err := parseTarget(c, target)
	if err != nil {
		return "", err
	}
	return t.label(), nil
}

// Method is the http_method label of a solarmanv5 request.
func (v5Requester) Method(*model.Collector, fetch.RequestOverrides) string { return "READ" }

// Display renders a solarmanv5 target for logs and labels; it holds no
// credential.
func (v5Requester) Display(target string) string {
	return fetch.NetDisplay("solarmanv5", target, v5Ports, true)
}

// Fetch performs the reads of a solarmanv5 collector.
func (v5Requester) Fetch(ctx context.Context, raw string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	target, err := parseTarget(c, raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, v5Timeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "solarmanv5", target.address.HostPort); err != nil {
		return nil, err
	}
	label := target.label()
	fetch.TraceRequest(ctx, "CONNECT", label, nil, "", false)
	conn, err := fetch.NetDial(ctx, target.address, nil)
	if err != nil {
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, err
	}
	defer conn.End()
	fetch.TraceOutcome(ctx, "connected")
	sequence := rand.N(byte(255)) // #nosec G404 -- tells the answers apart, no secret
	values, err := modbusregs.ReadAll(ctx, label, c.Request.Read, func(read modbusregs.Read) ([]byte, error) {
		sequence++
		return exchange(ctx, conn, target, sequence, read)
	})
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	fetch.TraceFacts(ctx, fetch.IntFact("solarmanv5.reads", len(values)), fetch.IntFact("solarmanv5.unit", int(target.unit)))
	return fetch.JSONBody(body, raw, c, start), nil
}

// exchange sends one read in a V5 frame and returns the data bytes of the
// device's answer.
func exchange(ctx context.Context, conn *fetch.NetConn, t v5Target, sequence byte, read modbusregs.Read) ([]byte, error) {
	if _, err := conn.Write(request(t.serial, sequence, modbusregs.RTURequest(t.unit, read))); err != nil {
		return nil, fetch.NetFailure(ctx, err)
	}
	payload, err := answer(ctx, conn.Reader, t.serial, sequence)
	if err != nil {
		return nil, err
	}
	if len(payload) < answerPayload || payload[0] != frameTypeInverter {
		return nil, model.Errorf("the logger's answer holds %s, which is no inverter's answer", model.Bare(fmt.Sprintf("% x", payload)))
	}
	// Some loggers send the CRC twice, so the RTU frame is cut to the
	// length its own bytes give.
	frame := payload[answerPayload:]
	if len(frame) < 5 || modbusregs.RTULength(frame) > len(frame) {
		fetch.CountType(ctx, "no_answers_total", "", 1)
		return nil, fmt.Errorf("the logger answered without the device's answer: nothing answered as unit %d on its RS-485 port; check the unit and the line between the logger and the device", t.unit)
	}
	return modbusregs.RTUAnswer(read, t.unit, frame[:modbusregs.RTULength(frame)])
}

// request is the V5 frame of rtu to the logger of serial.
func request(serial uint32, sequence byte, rtu []byte) []byte {
	frame := []byte{v5Start}
	frame = binary.LittleEndian.AppendUint16(frame, uint16(requestPayload+len(rtu))) // #nosec G115 -- at most 23
	frame = binary.LittleEndian.AppendUint16(frame, controlRequest)
	frame = append(frame, sequence, 0)
	frame = binary.LittleEndian.AppendUint32(frame, serial)
	frame = append(frame, frameTypeInverter)
	frame = append(frame, make([]byte, requestPayload-1)...)
	frame = append(frame, rtu...)
	return append(frame, checksum(frame), v5End)
}

// checksum is a V5 frame's: the sum of its bytes after the start.
func checksum(frame []byte) byte {
	var sum byte
	for _, b := range frame[1:] {
		sum += b
	}
	return sum
}

// answer reads frames until the answer to the request of sequence comes,
// and returns its payload. A frame of another control code, which the
// logger sends of its own, is passed over.
func answer(ctx context.Context, r io.Reader, serial uint32, sequence byte) ([]byte, error) {
	for {
		header := make([]byte, v5Header)
		if _, err := io.ReadFull(r, header); err != nil {
			return nil, readFailure(ctx, err)
		}
		length := int(binary.LittleEndian.Uint16(header[1:]))
		if header[0] != v5Start || length > maxPayload {
			return nil, model.Errorf("the answer begins %s, which is no Solarman V5 frame; is the target a Solarman logger, port 8899?", model.Bare(fmt.Sprintf("% x", header)))
		}
		rest := make([]byte, length+v5Trailer)
		if _, err := io.ReadFull(r, rest); err != nil {
			return nil, readFailure(ctx, err)
		}
		frame := slices.Concat(header, rest)
		switch {
		case frame[len(frame)-1] != v5End || checksum(frame[:len(frame)-2]) != frame[len(frame)-2]:
			return nil, model.Errorf("the logger's frame %s has a wrong checksum or end", model.Bare(fmt.Sprintf("% x", frame)))
		case binary.LittleEndian.Uint16(header[3:]) != controlResponse:
			continue // a heartbeat or data the logger sends of its own
		case binary.LittleEndian.Uint32(header[7:]) != serial:
			return nil, model.Errorf("the logger answered as serial number %s, not %d: write the serial number on its label in the target", model.Bare(strconv.FormatUint(uint64(binary.LittleEndian.Uint32(header[7:])), 10)), serial)
		case header[5] != sequence:
			continue // the answer to an earlier request
		}
		return rest[:length], nil
	}
}

// readFailure is the failure of reading the logger's answer. A logger
// answers no frame of another serial number than its own, so that is what
// a missing answer most often means.
func readFailure(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		err = errors.New("the logger closed the connection before it answered; check the serial number in the target, the one on the logger's label")
	case ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded):
		err = fmt.Errorf("the logger did not answer; check the serial number in the target, the one on the logger's label: %w", err)
	}
	return fetch.NetFailure(ctx, err)
}
