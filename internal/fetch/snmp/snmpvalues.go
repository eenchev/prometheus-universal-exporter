package snmp

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/ber"
)

// snmpSizedTypes are the types whose value has a byte at least, by their
// names in the document.
var snmpSizedTypes = map[byte]string{
	snmpInteger: "Integer", snmpCounter32: "Counter32", snmpGauge32: "Gauge32", snmpTimeTicks: "TimeTicks",
	snmpUinteger32: "Uinteger32", snmpCounter64: "Counter64", snmpIPAddress: "IpAddress",
}

// snmpValue is a value as the document writes it, with the name of its type
// and whether there is one. An integer of any type is a number. A string is
// text when it is printable UTF-8, and hexadecimal bytes when it is not or
// when hex. An identifier and an address are in dotted form. An Opaque of a
// float is the number. An exception, an object the agent does not have, is
// nothing. A number or an address of no byte, which some agents send for one
// they do not know, is null, and an identifier of none 0.0, so that one such
// value does not fail a scrape.
func snmpValue(vb snmpVarbind, asHex bool) (string, any, bool, error) {
	c := vb.content
	if name, ok := snmpSizedTypes[vb.tag]; ok && len(c) == 0 {
		return name, nil, true, nil
	}
	switch vb.tag {
	case snmpInteger:
		v, err := ber.IntValue(c)
		return snmpSizedTypes[vb.tag], json.Number(strconv.FormatInt(v, 10)), true, err
	case snmpCounter32, snmpGauge32, snmpTimeTicks, snmpUinteger32, snmpCounter64:
		v, err := snmpUintValue(c)
		return snmpSizedTypes[vb.tag], json.Number(strconv.FormatUint(v, 10)), true, err
	case snmpOctetString:
		if !asHex && snmpPrintable(c) {
			return "OctetString", string(c), true, nil
		}
		return "OctetString", snmpHex(c), true, nil
	case snmpTagOID:
		if len(c) == 0 {
			return "OID", "0.0", true, nil
		}
		oid, err := snmpOIDValue(c)
		if err != nil {
			return "", nil, false, err
		}
		return "OID", oid.String(), true, nil
	case snmpIPAddress:
		if len(c) != 4 {
			return "", nil, false, fmt.Errorf("an IpAddress of %d bytes", len(c))
		}
		return "IpAddress", net.IP(c).String(), true, nil
	case snmpOpaque:
		if f, ok := snmpOpaqueFloat(c); ok {
			return "Opaque", f, true, nil
		}
		return "Opaque", snmpHex(c), true, nil
	case snmpNsapAddr:
		return "NsapAddress", snmpHex(c), true, nil
	case snmpNull:
		return "Null", nil, true, nil
	case snmpNoSuchObject, snmpNoSuchInstance, snmpEndOfMibView:
		return "", nil, false, nil
	}
	return "", nil, false, fmt.Errorf("a value of the tag 0x%02x, which is no SNMP type", vb.tag)
}

// snmpPrintable says whether bytes are text: UTF-8 of no control
// character but a tab and line ends.
func snmpPrintable(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
			return false
		}
	}
	return true
}

// snmpHex is bytes in hexadecimal, two digits each, by colons, as a MAC
// address is written: 00:1a:2b:3c:4d:5e.
func snmpHex(b []byte) string {
	parts := make([]string, len(b))
	for i, x := range b {
		parts[i] = hex.EncodeToString([]byte{x})
	}
	return strings.Join(parts, ":")
}

// snmpOpaqueFloat reads an Opaque that holds a float or a double, as
// net-snmp's agents write them (tag 0x9f78 and 0x9f79, of
// draft-perkins-opaque-01): a finite number, which JSON can write.
func snmpOpaqueFloat(c []byte) (float64, bool) {
	if len(c) < 3 || c[0] != 0x9f {
		return 0, false
	}
	var f float64
	switch {
	case c[1] == 0x78 && c[2] == 4 && len(c) == 7:
		f = float64(math.Float32frombits(binary.BigEndian.Uint32(c[3:])))
	case c[1] == 0x79 && c[2] == 8 && len(c) == 11:
		f = math.Float64frombits(binary.BigEndian.Uint64(c[3:]))
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
