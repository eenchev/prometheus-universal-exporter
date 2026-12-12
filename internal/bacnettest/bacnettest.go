// Package bacnettest is a stand-in BACnet/IP device for the tests of the
// bacnet request type, of the exporter and of the allocator.
package bacnettest

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// StandIn is a stand-in BACnet/IP device for the bacnet type's and the
// allocator's tests, on a UDP port of 127.0.0.1. It answers
// ReadPropertyMultiple with the values of Properties, keyed by
// "type:instance property", as analog-input:3 present-value, and an error
// of class property, code unknown-property, for one it has not; and Who-Is
// with an I-Am of its instance. Routed makes it a router with the device
// behind it at that address: it answers only requests routed there, and
// marks its answers as from there. Ignore drops the first requests, as a
// lost datagram, and Requests counts those it was sent.
type StandIn struct {
	Addr       string
	Instance   uint32
	Properties map[string][]byte
	Routed     Address
	Ignore     int

	mu       sync.Mutex
	requests int
	conn     net.PacketConn
}

// NewStandIn starts d, as configure filled it, which the test's
// cleanup stops.
func NewStandIn(t testing.TB, configure func(*StandIn)) *StandIn {
	t.Helper()
	d := &StandIn{Instance: 1001, Properties: map[string][]byte{}}
	if configure != nil {
		configure(d)
	}
	var lc net.ListenConfig
	conn, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d.conn, d.Addr = conn, conn.LocalAddr().String()
	t.Cleanup(func() { _ = conn.Close() })
	go d.serve()
	return d
}

// Requests is how many ReadPropertyMultiple requests d was sent.
func (d *StandIn) Requests() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.requests
}

func (d *StandIn) serve() {
	buf := make([]byte, 1500)
	for {
		n, from, err := d.conn.ReadFrom(buf)
		if err != nil {
			return
		}
		if answer := d.answer(buf[:n]); answer != nil {
			_, _ = d.conn.WriteTo(answer, from)
		}
	}
}

// answer is d's answer to a datagram, nil for none.
func (d *StandIn) answer(b []byte) []byte {
	if len(b) < 6 || b[0] != 0x81 {
		return nil
	}
	b = b[4:]
	control := b[1]
	b = b[2:]
	var to Address
	if control&0x20 != 0 {
		to = Address{Network: binary.BigEndian.Uint16(b), MAC: append([]byte(nil), b[3:3+int(b[2])]...)}
		b = b[3+int(b[2])+1:]
	}
	if to.Network != 0xffff && to.String() != d.Routed.String() {
		return nil
	}
	switch {
	case len(b) >= 2 && b[0] == 0x10 && b[1] == 8: // Who-Is
		apdu := []byte{0x10, 0, 0xc4}
		apdu = binary.BigEndian.AppendUint32(apdu, 8<<22|d.Instance)
		apdu = append(apdu, 0x22, 0x05, 0xc4, 0x91, 0x03, 0x21, 0x0f)
		return d.message(apdu)
	case len(b) >= 4 && b[0] == 0x00 && b[3] == 14: // ReadPropertyMultiple
		d.mu.Lock()
		d.requests++
		drop := d.requests <= d.Ignore
		d.mu.Unlock()
		if drop {
			return nil
		}
		return d.message(d.readPropertyMultiple(b[2], b[4:]))
	}
	return nil
}

// message wraps apdu as d sends it: from the routed address, when d is a
// router.
func (d *StandIn) message(apdu []byte) []byte {
	npdu := []byte{0x01, 0x00}
	if d.Routed.Routed() {
		npdu[1] = 0x08
		npdu = binary.BigEndian.AppendUint16(npdu, d.Routed.Network)
		npdu = append(append(npdu, byte(len(d.Routed.MAC))), d.Routed.MAC...) //nolint:gosec // G115: a test's MAC of a few bytes
	}
	out := append([]byte{0x81, 0x0a, 0, 0}, npdu...)
	out = append(out, apdu...)
	binary.BigEndian.PutUint16(out[2:], uint16(len(out))) //nolint:gosec // G115: a test's datagram
	return out
}

// readPropertyMultiple answers the specifications of b.
func (d *StandIn) readPropertyMultiple(invoke byte, b []byte) []byte {
	ack := []byte{0x30, invoke, 14}
	for len(b) > 0 {
		// context 0, the object identifier, 4 bytes; opening 1.
		id := binary.BigEndian.Uint32(b[1:5])
		ack = append(ack, b[:5]...)
		ack = append(ack, 0x1e)
		b = b[6:]
		object := objectName(id)
		for b[0] != 0x1f {
			n := int(b[0] & 0x07)
			property := uint32(0)
			for _, c := range b[1 : 1+n] {
				property = property<<8 | uint32(c)
			}
			ack = append(ack, append([]byte{0x28 | byte(n)}, b[1:1+n]...)...) //nolint:gosec // G115: 1 to 4
			b = b[1+n:]
			value, ok := d.Properties[object+" "+propertyName(property)]
			if ok {
				ack = append(append(append(ack, 0x4e), value...), 0x4f)
			} else {
				ack = append(ack, 0x5e, 0x91, 0x02, 0x91, 0x20, 0x5f)
			}
		}
		ack = append(ack, 0x1f)
		b = b[1:]
	}
	return ack
}

// Address is a device's routed address behind a router: its network and
// its MAC address there.
type Address struct {
	Network uint16
	MAC     []byte
}

// Routed says the address is of a device behind a router.
func (a Address) Routed() bool { return a.Network != 0 }

// String is the address as a target writes it, <network>:<mac in hex>.
func (a Address) String() string {
	if !a.Routed() {
		return ""
	}
	return strconv.Itoa(int(a.Network)) + ":" + hex.EncodeToString(a.MAC)
}

// objectName is an object identifier as a key of Properties writes it:
// type:instance, the type by its name for those the tests read.
func objectName(id uint32) string {
	names := map[uint32]string{0: "analog-input", 2: "analog-value", 5: "binary-value", 8: "device"}
	kind, ok := names[id>>22]
	if !ok {
		kind = strconv.FormatUint(uint64(id>>22), 10)
	}
	return kind + ":" + strconv.FormatUint(uint64(id&(1<<22-1)), 10)
}

// propertyName is a property as a key of Properties writes it, by its name
// for those the tests read.
func propertyName(p uint32) string {
	names := map[uint32]string{77: "object-name", 85: "present-value", 111: "status-flags"}
	if name, ok := names[p]; ok {
		return name
	}
	return strconv.FormatUint(uint64(p), 10)
}

// Real is a REAL value as a property holds it.
func Real(v float32) []byte {
	return binary.BigEndian.AppendUint32([]byte{0x44}, math.Float32bits(v))
}

// Enumerated is an ENUMERATED value of one byte.
func Enumerated(v byte) []byte { return []byte{0x91, v} }

// Text is a CharacterString in UTF-8.
func Text(s string) []byte {
	return append([]byte{0x75, byte(len(s) + 1), 0}, strings.Clone(s)...) //nolint:gosec // G115: a test's short text
}

// StatusFlags is a status-flags BIT STRING of four bits.
func StatusFlags(inAlarm, fault, overridden, outOfService bool) []byte {
	var bits byte
	for i, set := range []bool{inAlarm, fault, overridden, outOfService} {
		if set {
			bits |= 0x80 >> i
		}
	}
	return []byte{0x82, 0x04, bits}
}
