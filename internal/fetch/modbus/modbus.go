package modbus

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/modbusregs"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The modbus request type reads registers and bits from a device that
// speaks Modbus TCP: a PLC, an inverter, a meter, or a gateway with serial
// devices behind it.
//
//	request:
//	  type: modbus
//	  unit: 1                      # the unit id; 1 when left out
//	  read:
//	    - name: voltage
//	      table: input             # holding (default), input, coil or discrete
//	      address: 0               # as the protocol numbers it, from 0
//	      type: f32                # u16 (default), i16, u32, i32, u64, i64, f32, f64, string
//	      count: 3                 # how many values; 1 when left out
//	      order: cdab              # abcd (default), badc, cdab or dcba
//
// Each read is one request with the function of its table (1 coils, 2
// discrete inputs, 3 holding registers, 4 input registers). The requests
// are sent one after another on one connection that the scrape opens and
// closes. The answer handed to the transforms is one JSON document with
// each read's value under its name: a number, true or false for a bit, text
// for a string, or a list of them when count is more than 1.
//
// The type only reads: the code has no function that writes. A device's
// exception fails the scrape, naming the read and the exception.
//
// The target is host, host:port or modbus://host:port, with port 502. Use
// modbus://host:port/<unit> for a unit other than the collector's, which is
// how the devices behind one gateway are told apart.
//
// The type imports nothing outside the standard library.

// The type has no keys of its own: unit and read, which modbusrtu takes too,
// are of the common part (model.RequestConfig).

const (
	// modbusTimeout bounds a scrape with no deadline of its own.
	modbusTimeout     = 10 * time.Second
	modbusDefaultUnit = 1
)

// modbusPorts are the schemes of a modbus target and their default ports.
var modbusPorts = map[string]int{"": 502, "modbus": 502}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:              fetch.RequestTypeModbus,
		Counters:          []fetch.TypeCounter{{Suffix: "reads_total", Help: "Reads this collector sent to its devices."}, {Suffix: "exceptions_total", Help: "Those of them a device answered with an exception."}},
		Fields:            []string{"unit", "read", "retry", "allowed_targets", "denied_targets"},
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout"},
		Requester:         modbusRequester{},
		JSONAnswer:        true,
		Stage:             "modbus",
		TargetHint: func(*model.Collector) (string, string) {
			return "Device", "host, host:port or modbus://host:502/<unit>"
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

// modbusRequester is the modbus request type's Requester.
type modbusRequester struct{}

// Validate checks a modbus collector's request and fills in its defaults.
func (modbusRequester) Validate(x *model.Collector) error {
	if unit := x.Request.Unit; unit != nil && (*unit < 0 || *unit > 255) {
		return fmt.Errorf("collector %q request.unit %d is not a unit id, 0 to 255", x.Name, *unit)
	}
	reads, err := modbusregs.Check(x.Name, fetch.RequestTypeModbus, x.Request.Read, !x.RequestNotMade)
	if err != nil {
		return err
	}
	x.Request.Read = reads
	return nil
}

// modbusTarget reads a target and the unit it names, the collector's
// when it names none.
func modbusTarget(c *model.Collector, target string) (fetch.NetAddress, byte, error) {
	a, err := fetch.ParseNetTarget("modbus", target, modbusPorts, true)
	if err != nil {
		return a, 0, err
	}
	unit := modbusDefaultUnit
	if c.Request.Unit != nil {
		unit = *c.Request.Unit
	}
	if unit, err = modbusregs.UnitAfter(target, a.Rest, unit, 0, 255, "modbus://host:502/17"); err != nil {
		return a, 0, err
	}
	return a, byte(unit), nil // #nosec G115 -- 0 to 255
}

// CheckTarget checks a modbus collector's target.
func (modbusRequester) CheckTarget(c *model.Collector, target string, _ bool) error {
	_, _, err := modbusTarget(c, target)
	return err
}

// Label is the url label of a modbus request: modbus://host:port/unit.
func (modbusRequester) Label(target string, c *model.Collector, _ fetch.RequestOverrides) (string, error) {
	a, unit, err := modbusTarget(c, target)
	if err != nil {
		return "", err
	}
	return modbusURL(a, unit), nil
}

func modbusURL(a fetch.NetAddress, unit byte) string {
	return "modbus://" + a.HostPort + "/" + strconv.Itoa(int(unit))
}

// Method is the http_method label of a modbus request.
func (modbusRequester) Method(*model.Collector, fetch.RequestOverrides) string { return "READ" }

// Display renders a modbus target for logs and labels.
func (modbusRequester) Display(target string) string {
	return fetch.NetDisplay("modbus", target, modbusPorts, true)
}

// Fetch performs the reads of a modbus collector on one connection.
func (modbusRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, unit, err := modbusTarget(c, target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, modbusTimeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "modbus", address.HostPort); err != nil {
		return nil, err
	}
	label := modbusURL(address, unit)
	fetch.TraceRequest(ctx, "CONNECT", label, nil, "", false)
	conn, err := fetch.NetDial(ctx, address, nil)
	if err != nil {
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, err
	}
	defer conn.End()
	fetch.TraceOutcome(ctx, "connected")
	values := map[string]any{}
	for i, read := range c.Request.Read {
		shown := fmt.Sprintf("%s %s %d", read.Name, read.Table, read.Address)
		fetch.TraceRequest(ctx, "READ", label, http.Header{"Modbus-Read": {shown}}, "", false)
		fetch.CountType(ctx, "reads_total", "", 1)
		data, err := modbusExchange(ctx, conn, uint16(i+1), unit, read)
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
	fetch.TraceFacts(ctx, fetch.IntFact("modbus.reads", len(values)), fetch.IntFact("modbus.unit", int(unit)))
	return fetch.JSONBody(body, target, c, start), nil
}

// modbusExchange sends one read and returns the data bytes of its answer.
// The read is the MBAP header (transaction, protocol 0, length, unit), then
// its protocol data unit. The answer has the same header, then the function,
// a count of bytes and the bytes.
func modbusExchange(ctx context.Context, conn *fetch.NetConn, transaction uint16, unit byte, read modbusregs.Read) ([]byte, error) {
	pdu := modbusregs.PDU(read)
	request := make([]byte, 7, 7+len(pdu))
	binary.BigEndian.PutUint16(request[0:], transaction)
	binary.BigEndian.PutUint16(request[4:], uint16(len(pdu)+1)) // #nosec G115 -- 6
	request[6] = unit
	if _, err := conn.Write(append(request, pdu...)); err != nil {
		return nil, fetch.NetFailure(ctx, err)
	}
	header := make([]byte, 7)
	if _, err := io.ReadFull(conn.Reader, header); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = errors.New("the device closed the connection before it answered")
		}
		return nil, fetch.NetFailure(ctx, err)
	}
	length := int(binary.BigEndian.Uint16(header[4:]))
	switch {
	case binary.BigEndian.Uint16(header[2:]) != 0 || length < 3 || length > 254:
		return nil, model.Errorf("the answer begins %s, which is no Modbus TCP header; is the target a Modbus TCP device?", model.Bare(fmt.Sprintf("% x", header)))
	case binary.BigEndian.Uint16(header[0:]) != transaction:
		return nil, model.Errorf("the answer is of transaction %s, not %d, the one asked", model.Bare(strconv.Itoa(int(binary.BigEndian.Uint16(header[0:])))), transaction)
	case header[6] != unit:
		return nil, model.Errorf("the answer is of unit %s, not %d, the one asked", model.Bare(strconv.Itoa(int(header[6]))), unit)
	}
	answer := make([]byte, length-1)
	if _, err := io.ReadFull(conn.Reader, answer); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = errors.New("the device closed the connection in the middle of its answer")
		}
		return nil, fetch.NetFailure(ctx, err)
	}
	data, err := modbusregs.Data(read, answer)
	if errors.As(err, new(modbusregs.Exception)) {
		fetch.CountType(ctx, "exceptions_total", "", 1)
	}
	return data, err
}
