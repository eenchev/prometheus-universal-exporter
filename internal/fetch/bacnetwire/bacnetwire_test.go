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
		"b40c1e2d00":           "12:30:45",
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
	if _, ok := ParseIAm([]byte("hello")); ok {
		t.Error("a datagram that is no I-Am")
	}
}

// A router's Reject-Message-To-Network fails the request, naming the
// network; an abort for segmentation says what to change.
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
	if _, err := a.Results(7); err == nil || !strings.Contains(err.Error(), "points_per_request") {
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
