package snmp

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/ber"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A value of no byte, which some agents send for a number or an address they
// do not know, is null, and an identifier of no byte 0.0: one such value does
// not fail the scrape.
func TestAnSNMPValueOfNoByteDoesNotFailTheScrape(t *testing.T) {
	agent := testutil.NewSNMPAgent(t, testutil.SNMPAgentConfig{Community: "public", Values: []testutil.SNMPAgentValue{
		testutil.SNMPString("1.3.6.1.2.1.1.5.0", "sw1"),
		{OID: "1.3.6.1.2.1.1.2.0", Tag: snmpTagOID},
		{OID: "1.3.6.1.2.1.2.2.1.10.1", Tag: snmpCounter32},
		testutil.SNMPUnsigned("1.3.6.1.2.1.2.2.1.10.2", snmpCounter32, 7),
		{OID: "1.3.6.1.2.1.4.20.1.1.1", Tag: snmpIPAddress},
		{OID: "1.3.6.1.2.1.4.20.1.2.1", Tag: snmpInteger},
	}})
	c := snmpCollector(t, func(_ *model.Collector, r *SNMPConfig) {
		r.Get = map[string]string{"sysName": "1.3.6.1.2.1.1.5.0", "sysObjectID": "1.3.6.1.2.1.1.2.0"}
		r.Walk = map[string]map[string]string{
			"interfaces": {"ifInOctets": "1.3.6.1.2.1.2.2.1.10"},
			"addresses":  {"address": "1.3.6.1.2.1.4.20.1.1", "ifIndex": "1.3.6.1.2.1.4.20.1.2"},
		}
	})
	doc, err := snmpScrape(t, c, agent.Addr, fetch.RequestOverrides{})
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Get["sysObjectID"]; got.Type != "OID" || got.Value != "0.0" || doc.Get["sysName"].Value != "sw1" {
		t.Errorf("get %+v", doc.Get)
	}
	rows := doc.Walk["interfaces"]
	if len(rows) != 2 || rows[0]["ifInOctets"] != nil || rows[1]["ifInOctets"] != 7.0 {
		t.Errorf("interfaces %+v", rows)
	}
	if rows := doc.Walk["addresses"]; len(rows) != 1 || rows[0]["address"] != nil || rows[0]["ifIndex"] != nil {
		t.Errorf("addresses %+v", rows)
	}
}

// scriptedAgent is a socket whose agent is a function: the datagrams it
// answers to the nth one sent. A read with none left times out.
type scriptedAgent struct {
	net.Conn
	answer func(n int, sent []byte) [][]byte
	sent   int
	queue  [][]byte
}

func (a *scriptedAgent) Write(b []byte) (int, error) {
	a.sent++
	a.queue = append(a.queue, a.answer(a.sent, b)...)
	return len(b), nil
}

func (a *scriptedAgent) Read(b []byte) (int, error) {
	if len(a.queue) == 0 {
		return 0, os.ErrDeadlineExceeded
	}
	n := copy(b, a.queue[0])
	a.queue = a.queue[1:]
	return n, nil
}

func (a *scriptedAgent) SetReadDeadline(time.Time) error { return nil }

// scriptedSession is a session of version with the agent that answer is.
func scriptedSession(version int, answer func(n int, sent []byte) [][]byte) *snmpSession {
	return &snmpSession{version: version, conn: &scriptedAgent{answer: answer}, r: SNMPConfig{WalkLimit: 100, MaxRepetitions: 25}, retries: 1, timeout: time.Second, address: snmpAddress{hostPort: "agent:161"}}
}

// respond is a v1 or v2c answer to the message sent, of the status, index and
// variable bindings given.
func respond(t *testing.T, sent []byte, status, index int64, varbinds ...[]byte) []byte {
	t.Helper()
	start, end, err := snmpExpect(sent, 0, len(sent), snmpSequence, "the message")
	if err != nil {
		t.Fatal(err)
	}
	version, at, _ := snmpIntAt(sent, start, end, "the version")
	_, at, _ = snmpExpect(sent, at, end, snmpOctetString, "the community")
	pdu, err := snmpDecodePDU(sent, at, end)
	if err != nil {
		t.Fatal(err)
	}
	return ber.Element(snmpSequence, ber.Int(snmpInteger, version), ber.Element(snmpOctetString, []byte("public")),
		ber.Element(pduResponse, ber.Int(snmpInteger, pdu.requestID), ber.Int(snmpInteger, status), ber.Int(snmpInteger, index), ber.Element(snmpSequence, varbinds...)))
}

// A walk keeps of each answer its own bytes, not a buffer of the largest
// datagram: 10000 values walked by GetNext would hold 650 MB.
func TestAnSNMPWalkKeepsNoMoreThanItsAnswers(t *testing.T) {
	root, _ := parseSNMPOID("1.3.6.1.2.1.2.2.1.2")
	s := scriptedSession(1, func(n int, sent []byte) [][]byte {
		if n > 3 {
			return [][]byte{respond(t, sent, 2, 1)}
		}
		oid := append(root[:len(root):len(root)], uint32(n)) //nolint:gosec // G115: a test's count
		return [][]byte{respond(t, sent, 0, 0, ber.Element(snmpSequence, snmpOIDBytes(oid), ber.Element(snmpOctetString, []byte{'a' + byte(n)})))}
	})
	values, err := s.walk(context.Background(), root, "t.c")
	if err != nil || len(values) != 3 {
		t.Fatalf("%d values, %v", len(values), err)
	}
	for i, vb := range values {
		if string(vb.content) != string(rune('b'+i)) || cap(vb.content) > 1500 {
			t.Errorf("value %d is %q, and holds %d bytes", i, vb.content, cap(vb.content))
		}
	}
}

// A noSuchName takes the object it names out of a Get, of v2c as of v1, and
// one that names none the object asked for, when that is the only one.
func TestAnSNMPNoSuchNameTakesItsObjectOut(t *testing.T) {
	for _, version := range []int{1, 2} {
		s := scriptedSession(version, func(n int, sent []byte) [][]byte {
			if n == 1 {
				return [][]byte{respond(t, sent, 2, 1)}
			}
			return [][]byte{respond(t, sent, 2, 0)}
		})
		s.r.Get = map[string]string{"a": "1.3.6.1.2.1.1.9.0", "b": "1.3.6.1.2.1.1.10.0"}
		if got, err := s.get(context.Background(), []string{"a", "b"}, nil); err != nil || len(got) != 0 {
			t.Errorf("version %d: %+v, %v", version, got, err)
		}
	}
}

// A request sent twice, both with the time discovery read, may be answered
// with two Reports of the time window: the second, of a sending before the
// time was taken from the first, is no refusal of the request sent since.
func TestASecondSNMPTimeReportOfAnEarlierSendingIsIgnored(t *testing.T) {
	engine := []byte{0x80, 0, 0x1f, 0x88, 4, 'r'}
	answer := func(sent []byte, tag byte, oid string, content []byte) []byte {
		start, end, _ := snmpExpect(sent, 0, len(sent), snmpSequence, "the message")
		_, at, _ := snmpIntAt(sent, start, end, "the version")
		gStart, gEnd, _ := snmpExpect(sent, at, end, snmpSequence, "the global data")
		msgID, _, _ := snmpIntAt(sent, gStart, gEnd, "the msgID")
		_, secEnd, _ := snmpExpect(sent, gEnd, end, snmpOctetString, "the security parameters")
		sStart, sEnd, _ := snmpExpect(sent, secEnd, end, snmpSequence, "the scoped PDU")
		_, at, _ = snmpExpect(sent, sStart, sEnd, snmpOctetString, "the context engine ID")
		_, at, _ = snmpExpect(sent, at, sEnd, snmpOctetString, "the context name")
		pdu, err := snmpDecodePDU(sent, at, sEnd)
		if err != nil {
			t.Fatal(err)
		}
		name, _ := parseSNMPOID(oid)
		scoped := ber.Element(snmpSequence, ber.Element(snmpOctetString, engine), ber.Element(snmpOctetString), ber.Element(tag, ber.Int(snmpInteger, pdu.requestID),
			ber.Int(snmpInteger, 0), ber.Int(snmpInteger, 0), ber.Element(snmpSequence, ber.Element(snmpSequence, snmpOIDBytes(name), content))))
		message, _ := snmpV3Message(msgID, 0, engine, 5, 100, "exporter", nil, nil, scoped)
		return message
	}
	var first []byte
	s := scriptedSession(3, func(n int, sent []byte) [][]byte {
		switch n {
		case 1: // answered late, after the request is sent again
			first = sent
			return nil
		case 2:
			report := ber.Element(snmpCounter32, []byte{1})
			return [][]byte{answer(first, pduReport, snmpNotInTimeWindow, report), answer(sent, pduReport, snmpNotInTimeWindow, report)}
		}
		return [][]byte{answer(sent, pduResponse, "1.3.6.1.2.1.1.5.0", ber.Element(snmpOctetString, []byte("sw1")))}
	})
	s.engineID, s.discovered, s.user, s.timeRead = engine, true, "exporter", time.Now()
	s.r.Get = map[string]string{"sysName": "1.3.6.1.2.1.1.5.0"}
	got, err := s.get(context.Background(), []string{"sysName"}, nil)
	if err != nil || got["sysName"].Value != "sw1" || s.boots != 5 {
		t.Errorf("%+v, boots %d, %v", got, s.boots, err)
	}
}

// An answer whose msgFlags are not one byte says so.
func TestSNMPFlagsOfAnotherLengthAreNamed(t *testing.T) {
	s := scriptedSession(3, nil)
	global := ber.Element(snmpSequence, ber.Int(snmpInteger, 1), ber.Int(snmpInteger, 1500), ber.Element(snmpOctetString, []byte{4, 4}), ber.Int(snmpInteger, 3))
	_, err := s.decode(ber.Element(snmpSequence, ber.Int(snmpInteger, 3), global), []int64{1}, 1)
	if err == nil || !strings.HasSuffix(err.Error(), "the msgFlags are 2 bytes, not one") {
		t.Error(err)
	}
}
