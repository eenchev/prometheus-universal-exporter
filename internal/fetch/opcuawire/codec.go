// Package opcuawire speaks OPC UA's binary protocol over TCP (OPC 10000-6),
// as much of it as reading values takes: Hello, a secure channel of
// security policy None or Basic256Sha256 (OPC 10000-7), a session with an
// anonymous or a user name login, Read, and the discovery services
// GetEndpoints and FindServers. The opcua request type and the target
// allocator's opcua_find_servers source share it; it registers nothing.
//
// Everything is written with Go's standard library.
package opcuawire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"
)

// encoder writes OPC UA's binary encoding: little-endian numbers, strings
// and byte strings after their Int32 length, -1 for a null one.
type encoder struct{ b []byte }

// bytes is what was written.
func (e *encoder) bytes() []byte { return e.b }

func (e *encoder) u8(v byte) *encoder { e.b = append(e.b, v); return e }

func (e *encoder) boolean(v bool) *encoder {
	if v {
		return e.u8(1)
	}
	return e.u8(0)
}

func (e *encoder) u16(v uint16) *encoder { e.b = binary.LittleEndian.AppendUint16(e.b, v); return e }
func (e *encoder) u32(v uint32) *encoder { e.b = binary.LittleEndian.AppendUint32(e.b, v); return e }
func (e *encoder) i32(v int32) *encoder  { return e.u32(uint32(v)) } // #nosec G115 -- the bits
func (e *encoder) i64(v int64) *encoder {
	e.b = binary.LittleEndian.AppendUint64(e.b, uint64(v)) // #nosec G115 -- the bits
	return e
}
func (e *encoder) f64(v float64) *encoder {
	e.b = binary.LittleEndian.AppendUint64(e.b, math.Float64bits(v))
	return e
}

// str writes s; "" is written as the null string, which a server reads
// as no value.
func (e *encoder) str(s string) *encoder {
	if s == "" {
		return e.i32(-1)
	}
	e.i32(int32(len(s))) // #nosec G115 -- a message's text
	e.b = append(e.b, s...)
	return e
}

// bstr writes b; nil is the null byte string.
func (e *encoder) bstr(b []byte) *encoder {
	if b == nil {
		return e.i32(-1)
	}
	e.i32(int32(len(b))) // #nosec G115 -- a certificate or a nonce
	e.b = append(e.b, b...)
	return e
}

// dateTime writes t as 100 nanosecond intervals since 1601; the zero time
// is 0.
func (e *encoder) dateTime(t time.Time) *encoder {
	if t.IsZero() {
		return e.i64(0)
	}
	return e.i64(t.UnixNano()/100 + epochOffset)
}

// epochOffset is 1601-01-01 to 1970-01-01 in 100 nanosecond intervals.
const epochOffset = 116444736000000000

// raw appends b as it is.
func (e *encoder) raw(b []byte) *encoder { e.b = append(e.b, b...); return e }

// nullExt writes an extension object with no body.
func (e *encoder) nullExt() *encoder { return e.u8(0).u8(0).u8(0) }

// ext writes body as an extension object of the binary
// encoding numbered id.
func (e *encoder) ext(id uint32, body []byte) *encoder {
	e.nodeID(NumericNodeID(0, id))
	e.u8(1)
	return e.bstr(body)
}

// decoder reads OPC UA's binary encoding. The first failure sticks: every
// read after it returns zero values, and Err says what it was.
type decoder struct {
	b   []byte
	err error
}

// newDecoder reads b.
func newDecoder(b []byte) *decoder { return &decoder{b: b} }

// rest is what is left to read.
func (d *decoder) rest() []byte { return d.b }

// errShort is a message that ends before what it says it holds.
var errShort = errors.New("the message ends before what it says it holds")

func (d *decoder) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n < 0 || n > len(d.b) {
		d.err = errShort
		return nil
	}
	out := d.b[:n]
	d.b = d.b[n:]
	return out
}

func (d *decoder) u8() byte {
	if b := d.take(1); b != nil {
		return b[0]
	}
	return 0
}

func (d *decoder) boolean() bool { return d.u8() != 0 }

func (d *decoder) u16() uint16 {
	if b := d.take(2); b != nil {
		return binary.LittleEndian.Uint16(b)
	}
	return 0
}

func (d *decoder) u32() uint32 {
	if b := d.take(4); b != nil {
		return binary.LittleEndian.Uint32(b)
	}
	return 0
}

func (d *decoder) i32() int32 { return int32(d.u32()) } // #nosec G115 -- the bits

func (d *decoder) u64() uint64 {
	if b := d.take(8); b != nil {
		return binary.LittleEndian.Uint64(b)
	}
	return 0
}

func (d *decoder) i64() int64 { return int64(d.u64()) } // #nosec G115 -- the bits

func (d *decoder) f32() float32 { return math.Float32frombits(d.u32()) }

func (d *decoder) f64() float64 { return math.Float64frombits(d.u64()) }

// length reads an array's or a string's length, -1 for null, refusing one
// longer than what is left, so a forged length cannot make a big
// allocation.
func (d *decoder) length(each int) int {
	n := int(d.i32())
	if d.err == nil && (n < -1 || n*max(each, 1) > len(d.b)) {
		d.err = errShort
		return -1
	}
	return n
}

// bstr reads a byte string, nil for the null one.
func (d *decoder) bstr() []byte {
	n := d.length(1)
	if n < 0 {
		return nil
	}
	return append([]byte{}, d.take(n)...)
}

func (d *decoder) str() string { return string(d.bstr()) }

// strs reads an array of strings.
func (d *decoder) strs() []string {
	n := d.length(4)
	var out []string
	for range max(n, 0) {
		out = append(out, d.str())
	}
	return out
}

// lastDateTime is the last DateTime there is, 9999-12-31T23:59:59Z, which
// a server also writes as the largest number, for a time that never comes.
const lastDateTime = 2650467743990000000

// dateTime reads a DateTime; one of 1601 or before is the zero time (OPC
// 10000-6 5.2.2.5). Its seconds are told apart from the rest: nanoseconds
// since 1970 hold no time past 2262.
func (d *decoder) dateTime() time.Time {
	v := d.i64()
	if v <= 0 {
		return time.Time{}
	}
	const second = 10_000_000
	v = min(v, lastDateTime) - epochOffset
	return time.Unix(v/second, v%second*100).UTC()
}

// localizedText reads a localized text's text, without its locale.
func (d *decoder) localizedText() string {
	mask := d.u8()
	if mask&0x01 != 0 {
		d.str()
	}
	if mask&0x02 != 0 {
		return d.str()
	}
	return ""
}

// qualifiedName reads a qualified name, as ns:name.
func (d *decoder) qualifiedName() string {
	ns := d.u16()
	name := d.str()
	if ns == 0 {
		return name
	}
	return fmt.Sprintf("%d:%s", ns, name)
}

// diagnosticInfo reads past a diagnostic info, which the exporter does not
// ask for.
func (d *decoder) diagnosticInfo() {
	for depth := 0; d.err == nil; depth++ {
		if depth > 16 {
			d.err = errors.New("diagnostic infos nested too deep")
			return
		}
		mask := d.u8()
		for _, bit := range []byte{0x01, 0x02, 0x04, 0x08} {
			if mask&bit != 0 {
				d.i32()
			}
		}
		if mask&0x10 != 0 {
			d.str()
		}
		if mask&0x20 != 0 {
			d.u32()
		}
		if mask&0x40 == 0 {
			return
		}
	}
}

// diagnosticInfos reads past an array of them.
func (d *decoder) diagnosticInfos() {
	for range max(d.length(1), 0) {
		d.diagnosticInfo()
	}
}

// ext reads an extension object: the numeric id of its
// encoding, and its binary body, nil for one without.
func (d *decoder) ext() (uint32, []byte) {
	id := d.nodeID()
	switch d.u8() {
	case 0:
		return id.Numeric, nil
	case 1, 2:
		return id.Numeric, d.bstr()
	}
	if d.err == nil {
		d.err = errors.New("an extension object of an encoding that is none")
	}
	return 0, nil
}

// guid reads a GUID as its text form.
func (d *decoder) guid() string {
	b := d.take(16)
	if b == nil {
		return ""
	}
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:]), b[8:10], b[10:16])
}
