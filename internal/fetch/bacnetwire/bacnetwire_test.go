package bacnetwire

import (
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// The primitive values a property holds are read as JSON writes them.
func TestApplicationValues(t *testing.T) {
	for raw, want := range map[string]any{
		"00":                   nil,
		"21ff":                 uint64(255),
		"32ff38":               int64(-200),
		"4442c80000":           float64(100),
		"447fc00000":           nil, // NaN
		"55083ff8000000000000": float64(1.5),
		"6401020a0b":           "01020a0b",
		"7506004148552d31":     "AHU-1",
		"750504004100e9":       "Aé",
		"75030541e9":           "Aé",
		"820440":               []bool{false, true, false, false},
		"917a":                 uint64(122),
		"a47c0c1503":           "2024-12-21",
		"a47c0d0fff":           nil, // the 15th of the odd months
		"a47c0c20ff":           nil, // the last day of December
		"b40c1e2d00":           "12:30:45",
		"b40c1effff":           "12:30:00",
		"c400000003":           "analog-input:3",
	} {
		b, _ := hex.DecodeString(raw)
		values, _, err := readValues(append(b, 0x4f))
		if err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		if len(values) != 1 || !reflect.DeepEqual(values[0], want) {
			t.Errorf("%s: %#v, want %#v", raw, values, want)
		}
	}
	// A value of context-tagged parts is not read.
	if _, _, err := readValues([]byte{0x0e, 0x09, 0x01, 0x0f, 0x4f}); !errors.Is(err, ErrConstructed) {
		t.Errorf("a structure: %v", err)
	}
}

// A Who-Is is broadcast, to every network when global, and an I-Am is read
// with the routed address it came from.
func TestWhoIsAndIAm(t *testing.T) {
	if got := hex.EncodeToString(WhoIs(0, 0, false)); got != "810b000801001008" {
		t.Errorf("Who-Is %s", got)
	}
	if got := hex.EncodeToString(WhoIs(10, 20, true)); got != "810b00100120ffff00ff1008090a1914" {
		t.Errorf("a global Who-Is of a range %s", got)
	}
	iAm, _ := hex.DecodeString("810a001801080bb8010a1000c4020003e92205c491032104")
	got, ok := ParseIAm(iAm)
	if !ok || got.Instance != 1001 || got.MaxAPDU != 1476 || got.VendorID != 4 || got.From.String() != "3000:0a" {
		t.Errorf("I-Am %+v %v", got, ok)
	}
	// A BBMD's Forwarded-NPDU carries the address of the node that sent it.
	forwarded, _ := hex.DecodeString("8104001ec0a80a05bac0" + hex.EncodeToString(iAm[4:]))
	if got, ok := ParseIAm(forwarded); !ok || got.Origin.String() != "192.168.10.5:47808" || got.Instance != 1001 {
		t.Errorf("a forwarded I-Am %+v %v", got, ok)
	}
	if got, _ := ParseIAm(iAm); got.Origin.IsValid() {
		t.Errorf("an I-Am sent itself has the origin %s", got.Origin)
	}
	if _, ok := ParseIAm([]byte("hello")); ok {
		t.Error("a datagram that is no I-Am")
	}
}

// An I-Am whose value is a boolean, whose length is its value and takes no
// byte, is no I-Am. Before, a boolean of length 4 at the end of the
// datagram was read as four bytes it does not have, and the read panicked.
func TestAnIAmWithABooleanIsNone(t *testing.T) {
	iAm, _ := hex.DecodeString("810a001701080bb8010a1000c4020003e92205c4910314")
	if got, ok := ParseIAm(iAm); ok {
		t.Errorf("I-Am %+v", got)
	}
}

// A router's Reject-Message-To-Network fails the request, naming the
// network; an abort for segmentation says why.
func TestFailuresOfARequest(t *testing.T) {
	reject, _ := hex.DecodeString("810a000a0180030107d1")
	if _, err := Parse(reject); err == nil || !strings.Contains(err.Error(), "no route to network 2001") {
		t.Errorf("reject: %v", err)
	}
	abort, _ := hex.DecodeString("810a0009010070070" + "4")
	a, err := Parse(abort)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Results(7); err == nil || !strings.Contains(err.Error(), "its answer would not fit one message") {
		t.Errorf("abort: %v", err)
	}
}

// An address and an object are written as targets and points write them.
func TestAddressesAndObjects(t *testing.T) {
	a, err := ParseAddress("2001:0a")
	if err != nil || a.Network != 2001 || a.String() != "2001:0a" {
		t.Errorf("%v %v", a, err)
	}
	for _, bad := range []string{"0:0a", "65535:0a", "2001:", "2001:0a0b0c0d0e0f1011", "x:0a"} {
		if _, err := ParseAddress(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	o, err := ParseObject("analog-input:3")
	if err != nil || o.String() != "analog-input:3" {
		t.Errorf("%v %v", o, err)
	}
	if o, err := ParseObject("130:7"); err != nil || o.String() != "130:7" {
		t.Errorf("%v %v", o, err)
	}
}

// An answer other than the ACK of the request fails it saying what the
// device answered: its error, its rejection with what the reason means,
// an abort, an answer in segments, to another service or another request;
// a BACnet/IP node's refusal of the message too.
func TestTheAnswersThatFailARequest(t *testing.T) {
	answer := func(apdu string) Answer {
		t.Helper()
		b, _ := hex.DecodeString("810a0000" + "0100" + apdu)
		b[3] = byte(len(b))
		a, err := Parse(b)
		if err != nil {
			t.Fatalf("%s: %v", apdu, err)
		}
		return a
	}
	for apdu, want := range map[string]string{
		"50070e91029120": "error class property, code unknown-property",
		"50070e91079163": "error class communication, code 99",
		"600704":         "invalid tag: a point names an object type or a property the device does not have",
		"600709":         "unrecognized service: the device does not do ReadPropertyMultiple",
		"600702":         "the device rejected the request: reason 2",
		"700703":         "the device aborted the request, reason 3",
		"380701000e":     "the device answered in segments",
		"30070c":         "the answer is to another service",
		"30080e":         "the answer is to request 8, not 7",
	} {
		if _, err := answer(apdu).Results(7); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", apdu, err, want)
		}
	}
	result, _ := hex.DecodeString("810000060030")
	if _, err := Parse(result); err == nil || !strings.Contains(err.Error(), "refused the message, result 0x0030") {
		t.Errorf("a BVLC-Result: %v", err)
	}
	for _, raw := range []string{"810a0005", "810a00060100", "8100000600"} {
		b, _ := hex.DecodeString(raw)
		if _, err := Parse(b); !errors.Is(err, ErrNotBACnet) {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

// A value whose length is not its type's, or whose tag runs past the
// message, is no BACnet; a long string's length comes in the bytes after
// its tag.
func TestValuesOfAWrongLength(t *testing.T) {
	for _, raw := range []string{"4300", "5400000000", "a3010203", "b3010203", "c3010203", "2900000000000000000000", "8108", "7500", "7541"} {
		b, _ := hex.DecodeString(raw)
		if _, _, err := readValues(append(b, 0x4f)); err == nil {
			t.Errorf("%s was read", raw)
		}
	}
	long := append([]byte{0x75, 254, 0x01, 0x01, 0x00}, []byte(strings.Repeat("a", 256))...)
	values, _, err := readValues(append(long, 0x4f))
	if err != nil || len(values) != 1 || values[0] != strings.Repeat("a", 256) {
		t.Errorf("a string of 256 bytes: %v %v", values, err)
	}
	if _, _, err := readValues([]byte{0x75, 0xff, 0x4f}); err == nil || !strings.Contains(err.Error(), "more than 65535 bytes") {
		t.Errorf("a length of four bytes: %v", err)
	}
}
