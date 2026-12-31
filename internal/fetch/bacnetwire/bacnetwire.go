// Package bacnetwire writes and reads the BACnet/IP messages the bacnet
// request type and the target allocator's bacnet_who_is source exchange
// (ANSI/ASHRAE 135): ReadPropertyMultiple and its answers, and Who-Is and
// I-Am. A message is a BVLC header (Annex J), an NPDU (clause 6), which
// may route it to a device on another network behind a BACnet router, and
// an APDU (clause 20). The package registers nothing, so the allocator and
// the type share it without a build of the one carrying the other.
package bacnetwire

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Port is BACnet/IP's UDP port, 0xBAC0.
const Port = 47808

// Address routes a message to a device behind a BACnet router: its network
// number and its MAC address on that network, such as an MS/TP station's
// one byte. The zero Address is the device the IP address reaches itself.
type Address struct {
	Network uint16
	MAC     []byte
}

// Routed says the address is of a device behind a router.
func (a Address) Routed() bool { return a.Network != 0 }

// String writes a routed address as the target's path does it,
// <network>:<mac in hex>; "" for one that is not.
func (a Address) String() string {
	if !a.Routed() {
		return ""
	}
	return strconv.Itoa(int(a.Network)) + ":" + hex.EncodeToString(a.MAC)
}

// ParseAddress reads <network>:<mac in hex>, the network 1 to 65534 and the
// MAC 1 to 7 bytes.
func ParseAddress(s string) (Address, error) {
	network, mac, ok := strings.Cut(s, ":")
	n, err := strconv.Atoi(network)
	if !ok || err != nil || n < 1 || n > 65534 || strconv.Itoa(n) != network {
		return Address{}, fmt.Errorf("%q is not <network>:<mac>, a network number from 1 to 65534 and the device's MAC address on it in hex, such as 2001:0a", s)
	}
	raw, err := hex.DecodeString(mac)
	if err != nil || len(raw) == 0 || len(raw) > 7 {
		return Address{}, fmt.Errorf("%q has the MAC address %q, which is not 1 to 7 bytes in hex, such as 0a for MS/TP station 10", s, mac)
	}
	return Address{Network: uint16(n), MAC: raw}, nil // #nosec G115 -- 1 to 65534
}

// Object is an object of a device: its type and instance.
type Object struct {
	Type     uint16
	Instance uint32
}

// String writes the object as type:instance, the type by its name when it
// has one.
func (o Object) String() string {
	name, ok := objectNames[o.Type]
	if !ok {
		name = strconv.Itoa(int(o.Type))
	}
	return name + ":" + strconv.FormatUint(uint64(o.Instance), 10)
}

// ParseObject reads type:instance, the type by its name or number, the
// instance 0 to 4194303.
func ParseObject(s string) (Object, error) {
	kind, instance, ok := strings.Cut(s, ":")
	t, known := objectTypes[kind]
	if !known {
		n, err := strconv.Atoi(kind)
		if err != nil || n < 0 || n > 1023 || strconv.Itoa(n) != kind {
			return Object{}, fmt.Errorf("%q is not type:instance with a type such as analog-input or its number, 0 to 1023", s)
		}
		t = uint16(n) // #nosec G115 -- 0 to 1023
	}
	i, err := strconv.ParseUint(instance, 10, 32)
	if !ok || err != nil || i > maxInstance || strconv.FormatUint(i, 10) != instance {
		return Object{}, fmt.Errorf("%q has the instance %q, which is not a number from 0 to %d", s, instance, maxInstance)
	}
	return Object{Type: t, Instance: uint32(i)}, nil
}

// ParseProperty reads a property identifier by its name or number.
func ParseProperty(s string) (uint32, error) {
	if p, ok := propertyIDs[s]; ok {
		return p, nil
	}
	n, err := strconv.ParseUint(s, 10, 22)
	if err != nil || strconv.FormatUint(n, 10) != s {
		return 0, fmt.Errorf("%q is no property: write its name, such as present-value, or its number", s)
	}
	return uint32(n), nil
}

// PropertyName is a property identifier's name, or its number.
func PropertyName(p uint32) string { return name(propertyNames, p) }

const (
	maxInstance = 1<<22 - 1
	// PresentValue is the property a read reads unless it names another.
	PresentValue = 85
	deviceType   = 8

	bvlcType            = 0x81
	bvlcResult          = 0x00
	bvlcForwarded       = 0x04
	bvlcUnicast         = 0x0a
	bvlcBroadcast       = 0x0b
	npduVersion         = 0x01
	npduNetworkMessage  = 0x80
	npduDestination     = 0x20
	npduSource          = 0x08
	npduExpectingReply  = 0x04
	pduConfirmed        = 0x0
	pduUnconfirmed      = 0x1
	pduComplexAck       = 0x3
	pduError            = 0x5
	pduReject           = 0x6
	pduAbort            = 0x7
	serviceRPM          = 14
	serviceIAm          = 0
	serviceWhoIs        = 8
	maxAPDU1476         = 0x05
	rejectToNetwork     = 0x03
	segmentedMessageBit = 0x08
)

// objectTypes are the object types by their names in the standard, the
// common ones.
var objectTypes = map[string]uint16{
	"analog-input": 0, "analog-output": 1, "analog-value": 2, "binary-input": 3, "binary-output": 4,
	"binary-value": 5, "calendar": 6, "device": 8, "loop": 12, "multi-state-input": 13,
	"multi-state-output": 14, "schedule": 17, "multi-state-value": 19, "trend-log": 20,
	"accumulator": 23, "pulse-converter": 24, "integer-value": 45, "large-analog-value": 46,
	"positive-integer-value": 48,
}

var objectNames = byValue(objectTypes)

// byValue is names, a name by its value.
func byValue[V comparable](names map[string]V) map[V]string {
	out := map[V]string{}
	for name, v := range names {
		out[v] = name
	}
	return out
}

// propertyIDs are the properties by their names in the standard, those a
// monitoring read wants.
var propertyIDs = map[string]uint32{
	"cov-increment": 22, "description": 28, "event-state": 36, "high-limit": 45, "low-limit": 59,
	"model-name": 70, "object-name": 77, "out-of-service": 81, "present-value": 85,
	"priority-array": 87, "reliability": 103, "relinquish-default": 104, "status-flags": 111,
	"system-status": 112, "units": 117, "vendor-name": 121, "firmware-revision": 44,
	"application-software-version": 12, "number-of-states": 74, "state-text": 110,
}

var propertyNames = byValue(propertyIDs)

// PropertyNames are the names ParseProperty reads, for a schema and the docs.
func PropertyNames() []string { return keys(propertyIDs) }

// ObjectTypeNames are the names ParseObject reads.
func ObjectTypeNames() []string { return keys(objectTypes) }

func keys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

// Reference is a property of an object a ReadPropertyMultiple asks for.
type Reference struct {
	Object   Object
	Property uint32
}

// message wraps an APDU in an NPDU to to, and a BVLC header of function.
func message(function byte, to Address, expectingReply bool, apdu []byte) []byte {
	npdu := []byte{npduVersion, 0}
	if expectingReply {
		npdu[1] |= npduExpectingReply
	}
	if to.Routed() || to.Network == 0xffff {
		npdu[1] |= npduDestination
		npdu = binary.BigEndian.AppendUint16(npdu, to.Network)
		npdu = append(npdu, byte(len(to.MAC))) // #nosec G115 -- at most 7
		npdu = append(npdu, to.MAC...)
		npdu = append(npdu, 255) // the hop count
	}
	out := []byte{bvlcType, function, 0, 0}
	out = append(append(out, npdu...), apdu...)
	binary.BigEndian.PutUint16(out[2:], uint16(len(out))) // #nosec G115 -- far under 1500
	return out
}

// ReadPropertyMultiple writes the request for refs to to, with invokeID.
// It says the answer may not be segmented, and may be up to 1476 bytes.
func ReadPropertyMultiple(to Address, invokeID byte, refs []Reference) []byte {
	apdu := []byte{pduConfirmed << 4, maxAPDU1476, invokeID, serviceRPM}
	for i := 0; i < len(refs); {
		object := refs[i].Object
		// An object identifier is always four bytes.
		apdu = binary.BigEndian.AppendUint32(append(apdu, 0x0c), uint32(object.Type)<<22|object.Instance)
		apdu = append(apdu, 0x1e) // opening tag 1
		for ; i < len(refs) && refs[i].Object == object; i++ {
			apdu = appendContextUnsigned(apdu, 0, refs[i].Property)
		}
		apdu = append(apdu, 0x1f) // closing tag 1
	}
	return message(bvlcUnicast, to, true, apdu)
}

// WhoIs writes a Who-Is, of every device or of those whose instance is in
// [low, high] when high is not 0, as a broadcast on the local network, or
// on every network when global.
func WhoIs(low, high uint32, global bool) []byte {
	apdu := []byte{pduUnconfirmed << 4, serviceWhoIs}
	if high != 0 {
		apdu = appendContextUnsigned(apdu, 0, low)
		apdu = appendContextUnsigned(apdu, 1, high)
	}
	to := Address{}
	if global {
		to = Address{Network: 0xffff}
	}
	return message(bvlcBroadcast, to, false, apdu)
}

// appendContextUnsigned appends value as context tag tag, in as few bytes
// as hold it.
func appendContextUnsigned(b []byte, tag byte, value uint32) []byte {
	n := 1
	for value>>(8*n) != 0 && n < 4 {
		n++
	}
	b = append(b, tag<<4|0x08|byte(n)) // #nosec G115 -- 1 to 4
	for i := n - 1; i >= 0; i-- {
		b = append(b, byte(value>>(8*i))) // #nosec G115 -- a byte of it
	}
	return b
}

// Answer is what a datagram held: the APDU, its type and, of an answer to
// a confirmed request (Reply), its invoke ID, the routed address it came
// from, when it came through a router, and Origin, the BACnet/IP address
// of the node that sent it, when a BBMD forwarded it (Forwarded-NPDU).
type Answer struct {
	PDU      byte
	InvokeID byte
	Reply    bool
	From     Address
	Origin   netip.AddrPort
	apdu     []byte
}

// ErrNotBACnet is a datagram that is no BACnet/IP message.
var ErrNotBACnet = errors.New("it is no BACnet/IP message")

// Parse reads a datagram: its BVLC header, its NPDU and its APDU's type.
// A network layer message, as a router's Reject-Message-To-Network, is
// returned as its failure.
func Parse(b []byte) (Answer, error) {
	if len(b) < 4 || b[0] != bvlcType || int(binary.BigEndian.Uint16(b[2:])) != len(b) {
		return Answer{}, ErrNotBACnet
	}
	var origin netip.AddrPort
	switch b[1] {
	case bvlcUnicast, bvlcBroadcast:
		b = b[4:]
	case bvlcForwarded:
		if len(b) < 10 {
			return Answer{}, ErrNotBACnet
		}
		ip, _ := netip.AddrFromSlice(b[4:8])
		origin, b = netip.AddrPortFrom(ip, binary.BigEndian.Uint16(b[8:])), b[10:]
	case bvlcResult:
		if len(b) == 6 && binary.BigEndian.Uint16(b[4:]) != 0 {
			return Answer{}, fmt.Errorf("the BACnet/IP node refused the message, result 0x%04x", binary.BigEndian.Uint16(b[4:]))
		}
		return Answer{}, ErrNotBACnet
	default:
		return Answer{}, ErrNotBACnet
	}
	if len(b) < 2 || b[0] != npduVersion {
		return Answer{}, ErrNotBACnet
	}
	control, b := b[1], b[2:]
	a := Answer{Origin: origin}
	if control&npduDestination != 0 {
		if len(b) < 3 || len(b) < 3+int(b[2]) {
			return Answer{}, ErrNotBACnet
		}
		b = b[3+int(b[2]):]
	}
	if control&npduSource != 0 {
		if len(b) < 3 || len(b) < 3+int(b[2]) || b[2] == 0 {
			return Answer{}, ErrNotBACnet
		}
		a.From = Address{Network: binary.BigEndian.Uint16(b), MAC: append([]byte(nil), b[3:3+int(b[2])]...)}
		b = b[3+int(b[2]):]
	}
	if control&npduDestination != 0 {
		if len(b) < 1 {
			return Answer{}, ErrNotBACnet
		}
		b = b[1:] // the hop count
	}
	if control&npduNetworkMessage != 0 {
		if len(b) >= 4 && b[0] == rejectToNetwork {
			return Answer{}, fmt.Errorf("a router has no route to network %d: Reject-Message-To-Network, reason %d", binary.BigEndian.Uint16(b[2:]), b[1])
		}
		return Answer{}, ErrNotBACnet
	}
	if len(b) < 2 {
		return Answer{}, ErrNotBACnet
	}
	a.PDU, a.apdu = b[0]>>4, b
	switch a.PDU {
	case pduComplexAck, pduError, pduReject, pduAbort:
		a.InvokeID, a.Reply = b[1], true
	}
	return a, nil
}

// Result is a ReadPropertyMultiple's answer: each property's values, or
// its failure, in the order asked.
type Result struct {
	Reference Reference
	Values    []any
	Err       error
}

// Results reads the answer to a ReadPropertyMultiple of invokeID: its
// results, or the device's error, rejection or abort.
func (a Answer) Results(invokeID byte) ([]Result, error) {
	b := a.apdu
	switch {
	case a.InvokeID != invokeID:
		return nil, fmt.Errorf("the answer is to request %d, not %d", a.InvokeID, invokeID)
	case a.PDU == pduComplexAck && b[0]&segmentedMessageBit != 0:
		return nil, &RequestError{TooLong: true, text: "the device answered in segments, which the exporter does not read"}
	case a.PDU == pduComplexAck:
		if len(b) < 3 || b[2] != serviceRPM {
			return nil, errors.New("the answer is to another service")
		}
		return readResults(b[3:])
	case a.PDU == pduError:
		if len(b) < 3 {
			return nil, ErrNotBACnet
		}
		class, code, _, err := errorClassCode(b[3:])
		if err != nil {
			return nil, err
		}
		return nil, &Error{Class: class, Code: code}
	case a.PDU == pduReject:
		if len(b) < 3 {
			return nil, ErrNotBACnet
		}
		text := "the device rejected the request: " + rejectReasons(b[2])
		if b[2] == rejectUnrecognizedService {
			return nil, errors.New(text)
		}
		return nil, &RequestError{text: text}
	case a.PDU == pduAbort:
		if len(b) < 3 {
			return nil, ErrNotBACnet
		}
		if why, ok := abortsTooLong[b[2]]; ok {
			return nil, &RequestError{TooLong: true, text: "the device aborted the request: its answer would not fit one message (" + why + ")"}
		}
		return nil, fmt.Errorf("the device aborted the request, reason %d", b[2])
	}
	return nil, fmt.Errorf("the answer is a PDU of type %d, not one to a confirmed request", a.PDU)
}

// RequestError is a device's refusal of a whole request for something in
// it, which a request of fewer points may not meet. TooLong says it is the
// answer, which would not fit one message.
type RequestError struct {
	TooLong bool
	text    string
}

func (e *RequestError) Error() string { return e.text }

// abortsTooLong are the reasons of an Abort-PDU that say an answer is
// longer than one message, by their names (clause 20.1.9).
var abortsTooLong = map[byte]string{1: "buffer overflow", 4: "segmentation not supported", 11: "APDU too long"}

// rejectUnrecognizedService is the reason of a Reject-PDU of a device
// without ReadPropertyMultiple, which refuses any request of it.
const rejectUnrecognizedService = 9

func rejectReasons(reason byte) string {
	switch reason {
	case 4:
		return "invalid tag: a point names an object type or a property the device does not have"
	case rejectUnrecognizedService:
		return "unrecognized service: the device does not do ReadPropertyMultiple"
	}
	return "reason " + strconv.Itoa(int(reason))
}

// Error is a device's BACnet error: its class and code.
type Error struct{ Class, Code uint32 }

func (e *Error) Error() string {
	return fmt.Sprintf("error class %s, code %s", name(errorClasses, e.Class), name(errorCodes, e.Code))
}

func name(names map[uint32]string, v uint32) string {
	if n, ok := names[v]; ok {
		return n
	}
	return strconv.FormatUint(uint64(v), 10)
}

var errorClasses = map[uint32]string{0: "device", 1: "object", 2: "property", 3: "resources", 4: "security", 5: "services", 7: "communication"}

var errorCodes = map[uint32]string{
	0: "other", 2: "configuration-in-progress", 9: "invalid-data-type", 25: "operational-problem",
	27: "read-access-denied", 31: "unknown-object", 32: "unknown-property", 42: "invalid-array-index",
	50: "property-is-not-an-array", 123: "not-configured",
}

// tag is a tag's header: its number, whether it is a context tag, and its
// length, or an opening or a closing tag.
type tag struct {
	number           uint32
	context          bool
	length           int
	opening, closing bool
	header           int
}

func readTag(b []byte) (tag, error) {
	if len(b) == 0 {
		return tag{}, ErrNotBACnet
	}
	t := tag{number: uint32(b[0] >> 4), context: b[0]&0x08 != 0, header: 1}
	if t.number == 15 {
		if len(b) < 2 {
			return tag{}, ErrNotBACnet
		}
		t.number, t.header = uint32(b[1]), 2
	}
	lvt := int(b[0] & 0x07)
	switch {
	case t.context && lvt == 6:
		t.opening = true
	case t.context && lvt == 7:
		t.closing = true
	case lvt == 5:
		if len(b) < t.header+1 {
			return tag{}, ErrNotBACnet
		}
		t.length, t.header = int(b[t.header]), t.header+1
		switch t.length {
		case 254:
			if len(b) < t.header+2 {
				return tag{}, ErrNotBACnet
			}
			t.length, t.header = int(binary.BigEndian.Uint16(b[t.header:])), t.header+2
		case 255:
			return tag{}, errors.New("a value of more than 65535 bytes")
		}
	default:
		t.length = lvt
	}
	boolean := t.number == 1 && !t.context // whose value is its length
	if !t.opening && !t.closing && !boolean && len(b) < t.header+t.length {
		return tag{}, ErrNotBACnet
	}
	return t, nil
}

// unsigned reads a big-endian unsigned number of n bytes.
func unsigned(b []byte) uint32 {
	var v uint32
	for _, c := range b {
		v = v<<8 | uint32(c)
	}
	return v
}

// contextUnsigned reads context tag number's unsigned value at the start
// of b, and returns what follows it.
func contextUnsigned(b []byte, number uint32) (uint32, []byte, error) {
	t, err := readTag(b)
	if err != nil || !t.context || t.number != number || t.opening || t.closing || t.length == 0 || t.length > 4 {
		return 0, nil, ErrNotBACnet
	}
	return unsigned(b[t.header : t.header+t.length]), b[t.header+t.length:], nil
}

// expect reads an opening or closing tag of number at the start of b.
func expect(b []byte, number uint32, opening bool) ([]byte, error) {
	t, err := readTag(b)
	if err != nil || !t.context || t.number != number || t.opening != opening || t.closing == opening {
		return nil, ErrNotBACnet
	}
	return b[t.header:], nil
}

// errorClassCode reads an error's class and code, two enumerated values.
func errorClassCode(b []byte) (class, code uint32, rest []byte, err error) {
	var values [2]uint32
	for i := range values {
		t, err := readTag(b)
		if err != nil || t.context || t.number != 9 || t.length == 0 || t.length > 4 {
			return 0, 0, nil, ErrNotBACnet
		}
		values[i], b = unsigned(b[t.header:t.header+t.length]), b[t.header+t.length:]
	}
	return values[0], values[1], b, nil
}

// readResults reads the list of read access results of a
// ReadPropertyMultiple-ACK (clause 15.7.1.1).
func readResults(b []byte) ([]Result, error) {
	var out []Result
	for len(b) > 0 {
		id, rest, err := contextUnsigned(b, 0)
		if err != nil {
			return nil, err
		}
		object := Object{Type: uint16(id >> 22), Instance: id & maxInstance} // #nosec G115 -- 10 bits
		if b, err = expect(rest, 1, true); err != nil {
			return nil, err
		}
		for {
			if t, err := readTag(b); err == nil && t.closing && t.number == 1 {
				b = b[t.header:]
				break
			}
			var property uint32
			if property, b, err = contextUnsigned(b, 2); err != nil {
				return nil, err
			}
			if _, after, err := contextUnsigned(b, 3); err == nil {
				b = after // an array index, which no read asks for
			}
			result := Result{Reference: Reference{Object: object, Property: property}}
			t, err := readTag(b)
			switch {
			case err != nil || !t.opening:
				return nil, ErrNotBACnet
			case t.number == 4:
				result.Values, b, err = readValues(b[t.header:])
				if errors.As(err, new(*ValueError)) {
					result.Values, result.Err, err = nil, err, nil
				}
			case t.number == 5:
				var class, code uint32
				class, code, b, err = errorClassCode(b[t.header:])
				if err == nil {
					result.Err = &Error{Class: class, Code: code}
					b, err = expect(b, 5, false)
				}
			default:
				err = ErrNotBACnet
			}
			if err != nil {
				return nil, err
			}
			out = append(out, result)
		}
	}
	return out, nil
}

// ErrConstructed is a value made of context-tagged parts, a structure the
// exporter does not read.
var ErrConstructed error = &ValueError{"the value is a structure of tagged parts, which the exporter does not read"}

// ValueError is why the exporter does not read a value of an answer that is
// otherwise whole. It is of that value alone: the others are read.
type ValueError struct{ text string }

func (e *ValueError) Error() string { return e.text }

// readValues reads application-tagged values up to the closing tag 4.
func readValues(b []byte) ([]any, []byte, error) {
	var values []any
	var failure error
	for depth := 0; ; {
		t, err := readTag(b)
		if err != nil {
			return nil, nil, err
		}
		switch {
		case t.closing && depth == 0:
			if t.number != 4 {
				return nil, nil, ErrNotBACnet
			}
			return values, b[t.header:], failure
		case t.opening:
			depth++
			failure = ErrConstructed
			b = b[t.header:]
			continue
		case t.closing:
			depth--
			b = b[t.header:]
			continue
		case t.context:
			failure = ErrConstructed
			b = b[t.header+t.length:]
			continue
		}
		if t.number == 1 { // a boolean's value is its length
			values = append(values, t.length == 1)
			b = b[t.header:]
			continue
		}
		data := b[t.header : t.header+t.length]
		b = b[t.header+t.length:]
		v, err := application(t.number, data)
		if errors.As(err, new(*ValueError)) {
			failure = err
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		values = append(values, v)
	}
}

// application reads a primitive value of application tag number.
func application(number uint32, data []byte) (any, error) {
	switch number {
	case 0:
		return nil, nil
	case 2, 9:
		if len(data) == 0 || len(data) > 8 {
			return nil, ErrNotBACnet
		}
		var v uint64
		for _, c := range data {
			v = v<<8 | uint64(c)
		}
		return v, nil
	case 3:
		if len(data) == 0 || len(data) > 8 {
			return nil, ErrNotBACnet
		}
		v := int64(int8(data[0])) // #nosec G115 -- the sign
		for _, c := range data[1:] {
			v = v<<8 | int64(c)
		}
		return v, nil
	case 4:
		if len(data) != 4 {
			return nil, ErrNotBACnet
		}
		return finite(float64(math.Float32frombits(binary.BigEndian.Uint32(data)))), nil
	case 5:
		if len(data) != 8 {
			return nil, ErrNotBACnet
		}
		return finite(math.Float64frombits(binary.BigEndian.Uint64(data))), nil
	case 6:
		return hex.EncodeToString(data), nil
	case 7:
		return characterString(data)
	case 8:
		if len(data) == 0 || data[0] > 7 {
			return nil, ErrNotBACnet
		}
		bits := []bool{}
		for i := range (len(data)-1)*8 - int(data[0]) {
			bits = append(bits, data[1+i/8]&(0x80>>(i%8)) != 0)
		}
		return bits, nil
	case 10:
		if len(data) != 4 {
			return nil, ErrNotBACnet
		}
		// An unspecified part is 255. The months 13 and 14 are the odd and
		// the even ones, and the days 32 to 34 a month's last, its odd and
		// its even ones: patterns of dates, and no date.
		if data[0] == 255 || data[1] > 12 || data[2] > 31 {
			return nil, nil
		}
		return fmt.Sprintf("%04d-%02d-%02d", 1900+int(data[0]), data[1], data[2]), nil
	case 11:
		if len(data) != 4 {
			return nil, ErrNotBACnet
		}
		if data[0] == 255 || data[1] == 255 {
			return nil, nil
		}
		seconds := data[2]
		if seconds == 255 { // unspecified
			seconds = 0
		}
		return fmt.Sprintf("%02d:%02d:%02d", data[0], data[1], seconds), nil
	case 12:
		if len(data) != 4 {
			return nil, ErrNotBACnet
		}
		id := binary.BigEndian.Uint32(data)
		return Object{Type: uint16(id >> 22), Instance: id & maxInstance}.String(), nil // #nosec G115 -- 10 bits
	}
	return nil, &ValueError{fmt.Sprintf("the value has the application tag %d, which BACnet does not define", number)}
}

// finite is v, or nil for a value that is no number, which JSON cannot
// write.
func finite(v float64) any {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return v
}

// characterString reads a CharacterString: UTF-8, UCS-2 or ISO 8859-1, by
// its first byte.
func characterString(data []byte) (any, error) {
	if len(data) == 0 {
		return nil, ErrNotBACnet
	}
	text := data[1:]
	switch data[0] {
	case 0:
		return strings.ToValidUTF8(string(text), "�"), nil
	case 4:
		units := make([]uint16, len(text)/2)
		for i := range units {
			units[i] = binary.BigEndian.Uint16(text[2*i:])
		}
		return string(utf16.Decode(units)), nil
	case 5:
		out := make([]byte, 0, len(text))
		for _, c := range text {
			out = utf8.AppendRune(out, rune(c))
		}
		return string(out), nil
	}
	return nil, &ValueError{fmt.Sprintf("the value is a text of character set %d, which the exporter does not read", data[0])}
}

// IAm is a device's I-Am: its instance, the most an APDU of it may hold,
// its vendor, the routed address it came from, and Origin, the BACnet/IP
// address of the node that sent it when a BBMD forwarded it.
type IAm struct {
	Instance uint32
	MaxAPDU  uint32
	VendorID uint32
	From     Address
	Origin   netip.AddrPort
}

// ParseIAm reads a datagram as an I-Am; false for any other.
func ParseIAm(b []byte) (IAm, bool) {
	a, err := Parse(b)
	if err != nil || a.PDU != pduUnconfirmed || len(a.apdu) < 2 || a.apdu[1] != serviceIAm {
		return IAm{}, false
	}
	b = a.apdu[2:]
	var values [4]uint32
	for i := range values {
		// A boolean's length is its value, and no bytes follow its tag.
		t, err := readTag(b)
		if err != nil || t.context || t.number == 1 || t.length == 0 || t.length > 4 {
			return IAm{}, false
		}
		data := b[t.header : t.header+t.length]
		b = b[t.header+t.length:]
		if i == 0 {
			if t.number != 12 || t.length != 4 || unsigned(data)>>22 != deviceType {
				return IAm{}, false
			}
			values[0] = unsigned(data) & maxInstance
			continue
		}
		values[i] = unsigned(data)
	}
	// values[2] is the segmentation it supports, which no read uses.
	return IAm{Instance: values[0], MaxAPDU: values[1], VendorID: values[3], From: a.From, Origin: a.Origin}, true
}
