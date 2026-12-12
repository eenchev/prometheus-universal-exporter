package opcuawire

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// NodeID is a node of a server's address space: its namespace and its
// identifier, a number, a string, a GUID or opaque bytes.
type NodeID struct {
	Namespace uint16
	Numeric   uint32
	// Text is a string identifier; Bytes a GUID's 16 bytes, as encoded, or
	// an opaque identifier. Kind says which it is: 'i', 's', 'g' or 'b'.
	Text  string
	Bytes []byte
	Kind  byte
}

// NumericNodeID is the node numbered id in namespace ns.
func NumericNodeID(ns uint16, id uint32) NodeID { return NodeID{Namespace: ns, Numeric: id, Kind: 'i'} }

// ParseNodeID reads a node ID as OPC 10000-6 5.3.1.10 writes it:
// [ns=<namespace>;]i=<number>, s=<string>, g=<guid> or b=<base64>.
func ParseNodeID(s string) (NodeID, error) {
	var n NodeID
	rest := s
	if ns, after, ok := strings.Cut(s, ";"); ok && strings.HasPrefix(ns, "ns=") {
		v, err := strconv.ParseUint(strings.TrimPrefix(ns, "ns="), 10, 16)
		if err != nil {
			return n, fmt.Errorf("node ID %q has a namespace that is not a number from 0 to 65535", s)
		}
		n.Namespace, rest = uint16(v), after
	}
	kind, id, ok := strings.Cut(rest, "=")
	if !ok || len(kind) != 1 {
		return n, fmt.Errorf("node ID %q is not [ns=<namespace>;]i=<number>, s=<string>, g=<guid> or b=<base64>", s)
	}
	n.Kind = kind[0]
	switch n.Kind {
	case 'i':
		v, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return n, fmt.Errorf("node ID %q has i= that is not a number from 0 to 4294967295", s)
		}
		n.Numeric = uint32(v)
	case 's':
		if id == "" || len(id) > 4096 {
			return n, fmt.Errorf("node ID %q has an empty or overlong s=", s)
		}
		n.Text = id
	case 'g':
		raw, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
		if err != nil || len(raw) != 16 || strings.Count(id, "-") != 4 {
			return n, fmt.Errorf("node ID %q has g= that is not a GUID, such as 72962b91-fa75-4ae6-8d28-b404dc7daf63", s)
		}
		// Data1, Data2 and Data3 are little-endian on the wire.
		b := make([]byte, 16)
		binary.LittleEndian.PutUint32(b, binary.BigEndian.Uint32(raw))
		binary.LittleEndian.PutUint16(b[4:], binary.BigEndian.Uint16(raw[4:]))
		binary.LittleEndian.PutUint16(b[6:], binary.BigEndian.Uint16(raw[6:]))
		copy(b[8:], raw[8:])
		n.Bytes = b
	case 'b':
		raw, err := base64.StdEncoding.DecodeString(id)
		if err != nil || len(raw) == 0 {
			return n, fmt.Errorf("node ID %q has b= that is not base64", s)
		}
		n.Bytes = raw
	default:
		return n, fmt.Errorf("node ID %q is not [ns=<namespace>;]i=<number>, s=<string>, g=<guid> or b=<base64>", s)
	}
	return n, nil
}

// String writes the node ID as ParseNodeID reads it.
func (n NodeID) String() string {
	prefix := ""
	if n.Namespace != 0 {
		prefix = "ns=" + strconv.Itoa(int(n.Namespace)) + ";"
	}
	switch n.Kind {
	case 's':
		return prefix + "s=" + n.Text
	case 'g':
		d := newDecoder(n.Bytes)
		return prefix + "g=" + d.guid()
	case 'b':
		return prefix + "b=" + base64.StdEncoding.EncodeToString(n.Bytes)
	}
	return prefix + "i=" + strconv.FormatUint(uint64(n.Numeric), 10)
}

// nodeID writes n in its most compact encoding.
func (e *encoder) nodeID(n NodeID) *encoder {
	switch n.Kind {
	case 's':
		return e.u8(0x03).u16(n.Namespace).str(n.Text)
	case 'g':
		return e.u8(0x04).u16(n.Namespace).raw(n.Bytes)
	case 'b':
		return e.u8(0x05).u16(n.Namespace).bstr(n.Bytes)
	}
	switch {
	case n.Namespace == 0 && n.Numeric < 256:
		return e.u8(0x00).u8(byte(n.Numeric))
	case n.Namespace < 256 && n.Numeric < 65536:
		return e.u8(0x01).u8(byte(n.Namespace)).u16(uint16(n.Numeric)) // #nosec G115 -- checked
	}
	return e.u8(0x02).u16(n.Namespace).u32(n.Numeric)
}

// nodeID reads a node ID, or an expanded one, whose namespace URI and
// server index it reads past.
func (d *decoder) nodeID() NodeID {
	mask := d.u8()
	var n NodeID
	switch mask & 0x0f {
	case 0x00:
		n = NumericNodeID(0, uint32(d.u8()))
	case 0x01:
		ns := d.u8()
		n = NumericNodeID(uint16(ns), uint32(d.u16()))
	case 0x02:
		ns := d.u16()
		n = NumericNodeID(ns, d.u32())
	case 0x03:
		n = NodeID{Namespace: d.u16(), Kind: 's'}
		n.Text = d.str()
	case 0x04:
		n = NodeID{Namespace: d.u16(), Kind: 'g'}
		n.Bytes = append([]byte{}, d.take(16)...)
	case 0x05:
		n = NodeID{Namespace: d.u16(), Kind: 'b'}
		n.Bytes = d.bstr()
	default:
		if d.err == nil {
			d.err = errors.New("a node ID of an encoding that is none")
		}
	}
	if mask&0x80 != 0 {
		d.str()
	}
	if mask&0x40 != 0 {
		d.u32()
	}
	return n
}
