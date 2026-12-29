// Package modbusregs is what the modbus, modbusrtu and solarmanv5 request
// types share: the reads a collector writes, how a read is checked, the
// request data unit that asks for it, how its answer is checked, how its
// values are read, and the loop of a scrape's reads (ReadAll). Modbus TCP
// and Modbus RTU carry the same protocol data units, the one in an MBAP
// header, the other between a unit address and a CRC, an RTU frame, which
// solarmanv5 wraps in a frame of its own.
// The package registers nothing, so a build with one of the types carries
// the others' code no more than it does.
package modbusregs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Read is one read of a collector, request.read's.
type Read = model.ModbusRead

const (
	// The most one request may ask for (Modbus Application Protocol 1.1b3,
	// 6.1 to 6.4).
	maxRegisters = 125
	maxBits      = 2000

	// The exceptions of a gateway that does not reach the unit asked.
	gatewayNoPath   = 10
	gatewayNoAnswer = 11
)

// tables are the tables and the function that reads each, and whether the
// table is of bits.
var tables = map[string]struct {
	function byte
	bits     bool
}{
	"coil":     {1, true},
	"discrete": {2, true},
	"holding":  {3, false},
	"input":    {4, false},
}

// widths are the types of a register read and how many registers a value
// of each takes; a string's count is its registers.
var widths = map[string]int{"u16": 1, "i16": 1, "u32": 2, "i32": 2, "f32": 2, "u64": 4, "i64": 4, "f64": 4, "string": 1}

// exceptions are the exception codes a device answers with.
var exceptions = map[byte]string{
	1:               "illegal function: the device does not have this table, or does not let it be read",
	2:               "illegal data address: the device has no such address, or the read runs past its last one",
	3:               "illegal data value: the device does not take a read of this many",
	4:               "server device failure",
	5:               "acknowledge: the device is still working on the request",
	6:               "server device busy",
	8:               "memory parity error",
	gatewayNoPath:   "gateway path unavailable: the gateway has no path to this unit",
	gatewayNoAnswer: "gateway target device failed to respond: no device answers as this unit",
}

// Check checks the reads of collector, of request.type typeName, and fills
// in their defaults. required says a collector must have at least one.
func Check(collector, typeName string, reads []Read, required bool) ([]Read, error) {
	if len(reads) == 0 && required {
		return nil, fmt.Errorf("collector %q request.read is required for request.type %s: the registers or bits the scrape reads", collector, typeName)
	}
	if len(reads) > model.ModbusMaxReads {
		return nil, fmt.Errorf("collector %q request.read has %d reads, more than %d", collector, len(reads), model.ModbusMaxReads)
	}
	names := map[string]bool{}
	out := make([]Read, len(reads))
	for i, r := range reads {
		where := fmt.Sprintf("collector %q request.read[%d]", collector, i)
		if err := model.CheckDocumentName(where, r.Name, "read", names); err != nil {
			return nil, err
		}
		if r.Table == "" {
			r.Table = "holding"
		}
		table, ok := tables[r.Table]
		if !ok {
			return nil, fmt.Errorf("%s.table %q is not holding, input, coil or discrete", where, r.Table)
		}
		if r.Count == 0 {
			r.Count = 1
		}
		if r.Count < 0 {
			return nil, fmt.Errorf("%s.count %d is negative", where, r.Count)
		}
		// Held before it is multiplied or added to below, which a number near
		// the largest there is would overflow.
		if r.Count > 65536 {
			return nil, fmt.Errorf("%s.count %d is more than a table has addresses, 65536", where, r.Count)
		}
		quantity, most, unit := r.Count, maxBits, "bits"
		if table.bits {
			if r.Type != "" && r.Type != "bool" {
				return nil, fmt.Errorf("%s.type %q is not for the %s table, whose values are bits; leave type out", where, r.Type, r.Table)
			}
			if r.Order != "" {
				return nil, fmt.Errorf("%s.order is not for the %s table, whose values are bits", where, r.Table)
			}
			r.Type = "bool"
		} else {
			if r.Type == "" {
				r.Type = "u16"
			}
			width, ok := widths[r.Type]
			if !ok {
				return nil, fmt.Errorf("%s.type %q is not u16, i16, u32, i32, u64, i64, f32, f64 or string", where, r.Type)
			}
			switch r.Order {
			case "":
				r.Order = "abcd"
			case "abcd", "badc", "cdab", "dcba":
			default:
				return nil, fmt.Errorf("%s.order %q is not abcd, badc, cdab or dcba", where, r.Order)
			}
			quantity, most, unit = r.Count*width, maxRegisters, "registers"
		}
		if quantity > most {
			return nil, fmt.Errorf("%s reads %d %s, more than the %d one Modbus request may ask for; split it into several reads", where, quantity, unit, most)
		}
		if r.Address < 0 || r.Address > 65536-quantity {
			return nil, fmt.Errorf("%s.address %d, with %d %s read from it, is outside 0 to 65535; an address is as the protocol numbers it, from 0, so a register a manual calls 40001 is address 0 of the holding table", where, r.Address, quantity, unit)
		}
		out[i] = r
	}
	return out, nil
}

// UnitAfter reads the unit a target names after its port, rest, "" or "/"
// for none, which leaves unit as it is. A unit is from lowest to highest.
func UnitAfter(target, rest string, unit, lowest, highest int, example string) (int, error) {
	rest = strings.TrimPrefix(rest, "/")
	if rest == "" {
		return unit, nil
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < lowest || n > highest || strconv.Itoa(n) != rest {
		return 0, fmt.Errorf("target %q has %q after its port, which is not a unit id, %d to %d, as %s has one", target, rest, lowest, highest, example)
	}
	return n, nil
}

// ReadAll performs reads one after another, each a request of the trace
// to label, exchange sending it and returning the data bytes of its
// answer, and returns the JSON document of each read's values under its
// name. It counts each read (reads_total) and each exception
// (exceptions_total). An exception leaves its read null and is one of the
// document's errors, unless every read is answered so; any other failure
// ends it, naming the read, and so does an exception of a gateway that
// does not reach the unit, which the other reads would wait for in turn.
func ReadAll(ctx context.Context, label string, reads []Read, exchange func(Read) ([]byte, error)) ([]byte, error) {
	var doc fetch.ValueDocument
	for i, read := range reads {
		shown := fmt.Sprintf("%s %s %d", read.Name, read.Table, read.Address)
		fetch.TraceRequest(ctx, "READ", label, http.Header{"Modbus-Read": {shown}}, "", false)
		fetch.CountType(ctx, "reads_total", "", 1)
		data, err := exchange(read)
		if err != nil {
			var refused Exception
			isException := errors.As(err, &refused)
			if isException {
				fetch.CountType(ctx, "exceptions_total", "", 1)
			}
			err = fmt.Errorf("request.read[%d] (%s) of %s: %w", i, read.Name, label, err)
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			if !isException || refused.Code == gatewayNoPath || refused.Code == gatewayNoAnswer {
				return nil, err
			}
			doc.Fail(read.Name, err)
			continue
		}
		fetch.TraceOutcome(ctx, strconv.Itoa(len(data))+" bytes")
		doc.Set(read.Name, Values(read, data))
	}
	return doc.JSON()
}

// quantity is how many registers or bits a read asks for.
func quantity(read Read) int {
	if tables[read.Table].bits {
		return read.Count
	}
	return read.Count * widths[read.Type]
}

// dataLength is how many bytes of data the answer to read holds: two a
// register, eight bits a byte.
func dataLength(read Read) int {
	if tables[read.Table].bits {
		return (quantity(read) + 7) / 8
	}
	return quantity(read) * 2
}

// unitsOf is what read counts: bits or registers.
func unitsOf(read Read) string {
	if tables[read.Table].bits {
		return "bits"
	}
	return "registers"
}

// PDU is the protocol data unit of a read: the function of its table, the
// address and the quantity.
func PDU(read Read) []byte {
	pdu := make([]byte, 5)
	pdu[0] = tables[read.Table].function
	binary.BigEndian.PutUint16(pdu[1:], uint16(read.Address))   // #nosec G115 -- Check holds it to 0..65535
	binary.BigEndian.PutUint16(pdu[3:], uint16(quantity(read))) // #nosec G115 -- at most 2000
	return pdu
}

// Exception is an answer that is an exception: its code, and the failure
// it is.
type Exception struct {
	Code byte
	err  error
}

func (e Exception) Error() string { return e.err.Error() }
func (e Exception) Unwrap() error { return e.err }

// exception is the failure of an answer with code.
func exception(code byte) Exception {
	// A code the protocol defines is told to whoever asked; another is a
	// value of the answer.
	if meaning, known := exceptions[code]; known {
		return Exception{Code: code, err: fmt.Errorf("the device answered with exception %d, %s", code, meaning)}
	}
	return Exception{Code: code, err: model.Errorf("the device answered with exception %s, a code the protocol does not define", model.Bare(strconv.Itoa(int(code))))}
}

// Data checks the answer pdu, the function and what follows it, to read,
// and returns the data bytes it holds. An exception is an Exception.
func Data(read Read, pdu []byte) ([]byte, error) {
	table := tables[read.Table]
	want := dataLength(read)
	if len(pdu) < 2 {
		return nil, model.Errorf("the answer of %s bytes is too short to be one", model.Bare(strconv.Itoa(len(pdu))))
	}
	if pdu[0] == table.function|0x80 {
		return nil, exception(pdu[1])
	}
	if pdu[0] != table.function {
		return nil, model.Errorf("the answer is of function %s, not %d, the one asked", model.Bare(strconv.Itoa(int(pdu[0]))), table.function)
	}
	if int(pdu[1]) != want || len(pdu)-2 != want {
		return nil, model.Errorf("the answer holds %s bytes of data and says %s, where %d %s take %d", model.Bare(strconv.Itoa(len(pdu)-2)), model.Bare(strconv.Itoa(int(pdu[1]))), quantity(read), unitsOf(read), want)
	}
	return pdu[2:], nil
}

// Values reads a read's values from the data of its answer: one, or a list
// when the read counts more.
func Values(read Read, data []byte) any {
	var values []any
	switch read.Type {
	case "bool":
		// The first bit asked is the lowest of the first byte.
		for i := range read.Count {
			values = append(values, data[i/8]>>(i%8)&1 == 1)
		}
	case "string":
		// Two characters a register, the high byte first unless the order
		// swaps them. A NUL ends the text, what follows it being whatever
		// the registers held before, and blanks at the end are padding.
		text, _, _ := strings.Cut(string(ordered(data, read.Order, 0)), "\x00")
		return strings.ToValidUTF8(strings.TrimRight(text, " "), "�")
	default:
		width := widths[read.Type]
		for i := range read.Count {
			values = append(values, number(read.Type, ordered(data[i*width*2:(i+1)*width*2], read.Order, width)))
		}
	}
	if read.Count == 1 {
		return values[0]
	}
	return values
}

// ordered returns the bytes of a value of words registers in big-endian
// order. order names where the bytes of a 32-bit value ABCD are on the
// wire. Wider and narrower values follow the same two swaps: of the bytes
// in each register (badc, dcba) and of the registers (cdab, dcba). A
// string's registers are never reversed, only their bytes swapped: words is
// 0 for one.
func ordered(data []byte, order string, words int) []byte {
	out := make([]byte, len(data))
	swapBytes := order == "badc" || order == "dcba"
	swapWords := (order == "cdab" || order == "dcba") && words > 0
	for w := range len(data) / 2 {
		from := w
		if swapWords {
			from = len(data)/2 - 1 - w
		}
		hi, lo := data[from*2], data[from*2+1]
		if swapBytes {
			hi, lo = lo, hi
		}
		out[w*2], out[w*2+1] = hi, lo
	}
	return out
}

// number is a value of kind read from its big-endian bytes; a float that is
// no number, which JSON cannot write, is null.
func number(kind string, b []byte) any {
	switch kind {
	case "u16":
		return binary.BigEndian.Uint16(b)
	case "i16":
		return int16(binary.BigEndian.Uint16(b)) // #nosec G115 -- the register's bits as a signed number
	case "u32":
		return binary.BigEndian.Uint32(b)
	case "i32":
		return int32(binary.BigEndian.Uint32(b)) // #nosec G115 -- the registers' bits as a signed number
	case "u64":
		return binary.BigEndian.Uint64(b)
	case "i64":
		return int64(binary.BigEndian.Uint64(b)) // #nosec G115 -- the registers' bits as a signed number
	}
	value := float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
	if kind == "f64" {
		value = math.Float64frombits(binary.BigEndian.Uint64(b))
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return value
}

// RTURequest is the RTU frame of read to unit: the unit, the read's protocol
// data unit and its CRC.
func RTURequest(unit byte, read Read) []byte {
	return AppendCRC(append([]byte{unit}, PDU(read)...))
}

// RTULength is how long an RTU answer is whose first three bytes are head:
// the unit and the function, then an exception's code, or the count of the
// data's bytes and the data; and the CRC.
func RTULength(head []byte) int {
	if head[1]&0x80 != 0 {
		return 5
	}
	return 5 + int(head[2])
}

// RTUHead checks head, the first three bytes of an RTU answer to read,
// before the rest is waited for: an answer of read's function whose count
// of data bytes is not what read asks for fails at once, where waiting for
// the bytes it says would hold the scrape until its deadline when the count
// was garbled on the line. Another answer passes, to be read whole and
// checked by RTUAnswer.
func RTUHead(read Read, head []byte) error {
	if head[1] == tables[read.Table].function {
		if want := dataLength(read); int(head[2]) != want {
			return model.Errorf("the answer says it holds %s bytes of data, where %d %s take %d", model.Bare(strconv.Itoa(int(head[2]))), quantity(read), unitsOf(read), want)
		}
	}
	return nil
}

// ErrCRC is an RTU answer whose CRC does not match.
var ErrCRC = errors.New("the answer's CRC does not match")

// RTUAnswer checks frame, an RTU answer of RTULength, to read sent to unit,
// and returns the data bytes it holds. A CRC that does not match is ErrCRC,
// an exception an Exception.
func RTUAnswer(read Read, unit byte, frame []byte) ([]byte, error) {
	if len(frame) < 5 {
		return nil, model.Errorf("the answer of %s bytes is too short to be one", model.Bare(strconv.Itoa(len(frame))))
	}
	body := frame[:len(frame)-2]
	if crc(body) != binary.LittleEndian.Uint16(frame[len(body):]) {
		return nil, model.Errorf("%w: %s", ErrCRC, model.Bare(fmt.Sprintf("% x", frame)))
	}
	if frame[0] != unit {
		return nil, model.Errorf("the answer is of unit %s, not %d, the one asked", model.Bare(strconv.Itoa(int(frame[0]))), unit)
	}
	return Data(read, body[1:])
}

// AppendCRC appends frame's CRC, low byte first.
func AppendCRC(frame []byte) []byte {
	return binary.LittleEndian.AppendUint16(frame, crc(frame))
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
