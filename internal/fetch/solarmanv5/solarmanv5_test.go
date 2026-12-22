package solarmanv5

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/modbusregs"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

const testSerial = 2712345678

// logger is a stand-in Solarman logger with an inverter on its RS-485 port:
// the unit the inverter answers as and its holding registers, read with
// function 3, and exception 2 for an address it has not. heartbeat sends a
// frame of the logger's own before each answer, twiceCRC appends the RTU
// frame's CRC twice, as some loggers do, and noInverter answers without the
// inverter's answer. A frame of another serial number closes the
// connection.
type logger struct {
	unit       byte
	holding    map[uint16]uint16
	heartbeat  bool
	twiceCRC   bool
	noInverter bool
}

// frame is a V5 frame of the logger's, with control and payload.
func frame(control uint16, sequence byte, payload []byte) []byte {
	f := []byte{v5Start}
	f = binary.LittleEndian.AppendUint16(f, uint16(len(payload))) // #nosec G115 -- a test's
	f = binary.LittleEndian.AppendUint16(f, control)
	f = append(f, sequence, 0x42)
	f = binary.LittleEndian.AppendUint32(f, testSerial)
	f = append(f, payload...)
	return append(f, checksum(f), v5End)
}

func (l logger) serve(conn net.Conn) {
	for {
		header := make([]byte, v5Header)
		if _, err := io.ReadFull(conn, header); err != nil {
			return
		}
		rest := make([]byte, int(binary.LittleEndian.Uint16(header[1:]))+v5Trailer)
		if _, err := io.ReadFull(conn, rest); err != nil {
			return
		}
		whole := append(header, rest...)
		if checksum(whole[:len(whole)-2]) != whole[len(whole)-2] || binary.LittleEndian.Uint32(header[7:]) != testSerial {
			return
		}
		rtu := rest[requestPayload : len(rest)-v5Trailer]
		if l.heartbeat {
			_, _ = conn.Write(frame(0x4710, 0, []byte{0x00}))
		}
		answer := []byte{}
		if !l.noInverter && rtu[0] == l.unit {
			address, quantity := binary.BigEndian.Uint16(rtu[2:]), int(binary.BigEndian.Uint16(rtu[4:]))
			pdu := []byte{rtu[1], byte(quantity * 2)}
			for i := range quantity {
				value, ok := l.holding[address+uint16(i)] // #nosec G115 -- a test's
				if rtu[1] != 3 || !ok {
					pdu = []byte{rtu[1] | 0x80, 2}
					break
				}
				pdu = binary.BigEndian.AppendUint16(pdu, value)
			}
			answer = modbusregs.AppendCRC(append([]byte{rtu[0]}, pdu...))
			if l.twiceCRC {
				answer = append(answer, answer[len(answer)-2:]...)
			}
		}
		payload := append([]byte{frameTypeInverter, 0x01}, make([]byte, answerPayload-2)...)
		if _, err := conn.Write(frame(controlResponse, header[5], append(payload, answer...))); err != nil {
			return
		}
	}
}

func (l logger) start(t *testing.T) string {
	t.Helper()
	return testutil.NewTCPStub(t, l.serve).Addr
}

func collector(t *testing.T, unit *int, reads ...modbusregs.Read) *model.Collector {
	t.Helper()
	c := &model.Collector{Name: "inverter", Request: model.RequestConfig{Type: fetch.RequestTypeSolarmanV5, Unit: unit, Read: reads}}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func scrape(t *testing.T, c *model.Collector, target string) (map[string]any, *fetch.TypeCounts, error) {
	t.Helper()
	counts := &fetch.TypeCounts{}
	ctx, cancel := context.WithTimeout(fetch.WithTypeCounts(context.Background(), counts), 2*time.Second)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{}, nil)
	if err != nil {
		return nil, counts, err
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc, counts, nil
}

// A request is a V5 frame: the start, the payload's length, the request's
// control code, the sequence number, the serial number, the inverter's
// frame type and zeros, the RTU frame, the checksum and the end.
func TestTheV5FrameOfARead(t *testing.T) {
	rtu := modbusregs.RTURequest(1, modbusregs.Read{Name: "v", Table: "holding", Type: "u16", Count: 10})
	got := request(testSerial, 7, rtu)
	want := []byte{0xa5, 23, 0, 0x10, 0x45, 7, 0, 0x4e, 0x1c, 0xab, 0xa1, 0x02}
	want = append(append(want, make([]byte, 14)...), rtu...)
	want = append(want, checksum(want), 0x15)
	if !bytes.Equal(got, want) {
		t.Errorf("frame\n% x, want\n% x", got, want)
	}
}

// A scrape reads each read of the unit the target names, or of
// request.unit, passing over the logger's own frames, and cutting an RTU
// frame whose CRC comes twice.
func TestASolarmanV5ScrapeReadsTheInvertersRegisters(t *testing.T) {
	l := logger{unit: 1, holding: map[uint16]uint16{588: 87, 600: 0x0001, 601: 0x86a0}, heartbeat: true, twiceCRC: true}
	addr := l.start(t)
	c := collector(t, nil, modbusregs.Read{Name: "soc", Address: 588}, modbusregs.Read{Name: "energy", Address: 600, Type: "u32"})
	doc, _, err := scrape(t, c, addr+"/2712345678")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(doc); string(got) != `{"energy":100000,"errors":[],"soc":87}` {
		t.Errorf("document %s", got)
	}
	l = logger{unit: 3, holding: map[uint16]uint16{588: 55}}
	addr = l.start(t)
	unit := 3
	if doc, _, err := scrape(t, collector(t, &unit, modbusregs.Read{Name: "soc", Address: 588}), "solarmanv5://"+addr+"/2712345678"); err != nil || doc["soc"] != float64(55) {
		t.Errorf("request.unit 3: %v %v", doc, err)
	}
	one := 1
	if doc, _, err := scrape(t, collector(t, &one, modbusregs.Read{Name: "soc", Address: 588}), addr+"/2712345678/3"); err != nil || doc["soc"] != float64(55) {
		t.Errorf("the target's unit 3: %v %v", doc, err)
	}
}

// A scrape fails on an exception, an answer without the inverter's, and a
// serial number the logger does not answer to, each counted or explained.
func TestASolarmanV5ScrapeFailsSayingWhy(t *testing.T) {
	c := collector(t, nil, modbusregs.Read{Name: "soc", Address: 588})
	addr := logger{unit: 1}.start(t)
	_, counts, err := scrape(t, c, addr+"/2712345678")
	if err == nil || !strings.Contains(err.Error(), "exception 2, illegal data address") || counts.Counted()[fetch.TypeCount{Suffix: "exceptions_total"}] != 1 {
		t.Errorf("an exception: %v", err)
	}
	addr = logger{unit: 1, noInverter: true}.start(t)
	_, counts, err = scrape(t, c, addr+"/2712345678")
	if err == nil || !strings.Contains(err.Error(), "nothing answered as unit 1 on its RS-485 port") || counts.Counted()[fetch.TypeCount{Suffix: "no_answers_total"}] != 1 {
		t.Errorf("no inverter: %v", err)
	}
	addr = logger{unit: 1}.start(t)
	_, _, err = scrape(t, c, addr+"/1234")
	if err == nil || !strings.Contains(err.Error(), "check the serial number in the target") {
		t.Errorf("another serial number: %v", err)
	}
}

// What a collector and a target may be.
func TestSolarmanV5ConfigurationRules(t *testing.T) {
	reads := []modbusregs.Read{{Name: "v"}}
	for name, r := range map[string]model.RequestConfig{
		"the broadcast unit": {Unit: new(0), Read: reads},
		"unit 248":           {Unit: new(248), Read: reads},
		"no read":            {},
	} {
		r.Type = fetch.RequestTypeSolarmanV5
		if err := fetch.ValidateRequest(&model.Collector{Name: "inverter", Request: r}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c := collector(t, nil, reads...)
	for target, refused := range map[string]bool{
		"10.0.0.5/2712345678": false, "10.0.0.5:8899/2712345678/2": false, "solarmanv5://logger.home/2712345678": false,
		"10.0.0.5": true, "10.0.0.5/0": true, "10.0.0.5/4294967296": true, "10.0.0.5/2712345678/248": true,
		"10.0.0.5/2712345678?x=1": true, "modbus://10.0.0.5/2712345678": true,
	} {
		if err := fetch.CheckTarget(c, target, false); (err != nil) != refused {
			t.Errorf("target %q: %v", target, err)
		}
	}
	if label, _ := (v5Requester{}).Label("10.0.0.5/2712345678", c, fetch.RequestOverrides{}); label != "solarmanv5://10.0.0.5:8899/2712345678/1" {
		t.Errorf("label %q", label)
	}
}

// A scrape's trace, a debug run's timeline and an exported trip's spans,
// shows the connection, its phases on it, and each read as a request; the
// last tells how many reads the document holds and the unit.
func TestASolarmanV5ScrapesTraceShowsEachRead(t *testing.T) {
	addr := logger{unit: 1, holding: map[uint16]uint16{588: 87, 600: 1}}.start(t)
	c := collector(t, nil, modbusregs.Read{Name: "soc", Address: 588}, modbusregs.Read{Name: "load", Address: 600})
	requests := fetchtest.SpanTracedRequests(t, c, addr+"/2712345678")
	url := "solarmanv5://" + addr + "/2712345678/1"
	var shown []string
	for _, r := range requests {
		shown = append(shown, r.Method+" "+r.URL+" ["+fetchtest.PhaseNames(t, r)+"]")
	}
	want := []string{"CONNECT " + url + " [connection.connect]", "READ " + url + " []", "READ " + url + " []"}
	if strings.Join(shown, "\n") != strings.Join(want, "\n") {
		t.Errorf("traced\n%s\nwant\n%s", strings.Join(shown, "\n"), strings.Join(want, "\n"))
	}
	fetchtest.RequireFacts(t, "the last read", fetchtest.FactsOf(t, requests[len(requests)-1]), map[string]string{"solarmanv5.reads": "2", "solarmanv5.unit": "1"})
}

// An answer is read past the logger's own frames and the answer to an
// earlier request; what is no V5 frame, a frame with a wrong checksum, a
// frame cut short and one of another serial number each fail saying so.
func TestASolarmanV5AnswerIsReadPastOthersAndCheckedFrameByFrame(t *testing.T) {
	ctx := context.Background()
	answered := frame(controlResponse, 7, []byte{frameTypeInverter, 0x01})
	stale := frame(controlResponse, 6, []byte{frameTypeInverter, 0x09})
	heartbeat := frame(0x4710, 7, []byte{0x00})
	payload, err := answer(ctx, bytes.NewReader(slices.Concat(heartbeat, stale, answered)), testSerial, 7)
	if err != nil || !bytes.Equal(payload, []byte{frameTypeInverter, 0x01}) {
		t.Fatalf("past a heartbeat and a stale answer: % x, %v", payload, err)
	}
	broken := slices.Clone(answered)
	broken[len(broken)-2]++
	other := slices.Clone(answered)
	binary.LittleEndian.PutUint32(other[7:], 1234)
	other[len(other)-2] = checksum(other[:len(other)-2])
	for name, c := range map[string]struct {
		stream []byte
		want   string
	}{
		"no V5 frame":        {[]byte("HTTP/1.1 400 Bad\r\n"), "which is no Solarman V5 frame"},
		"a wrong checksum":   {broken, "has a wrong checksum or end"},
		"cut short":          {answered[:len(answered)-1], "the logger closed the connection before it answered"},
		"another serial":     {other, "the logger answered as serial number 1234, not 2712345678"},
		"a header cut short": {answered[:5], "the logger closed the connection before it answered"},
	} {
		if _, err := answer(ctx, bytes.NewReader(c.stream), testSerial, 7); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// A logger that never answers fails the scrape when its time runs out,
// saying what most often causes it.
func TestASilentSolarmanLoggerFailsWhenTheTimeRunsOut(t *testing.T) {
	addr := testutil.NewTCPStub(t, func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) }).Addr
	c := collector(t, nil, modbusregs.Read{Name: "soc", Address: 588})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := fetch.FetchCollector(ctx, addr+"/2712345678", c, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "the logger did not answer; check the serial number in the target") {
		t.Fatalf("a silent logger: %v", err)
	}
}
