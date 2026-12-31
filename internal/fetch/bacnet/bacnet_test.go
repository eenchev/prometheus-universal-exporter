package bacnet

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/bacnettest"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/bacnetwire"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

func bacnetCollector(t *testing.T, own BACnetConfig) *model.Collector {
	t.Helper()
	c := &model.Collector{Name: "ahu", Request: model.RequestConfig{Type: fetch.RequestTypeBACnet, Own: own}}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func scrape(t *testing.T, c *model.Collector, target string, timeout time.Duration) (map[string]any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(fetch.WithTypeCounts(context.Background(), &fetch.TypeCounts{}), timeout)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{}, nil)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc, nil
}

// thermostat is a device with a temperature, its status flags, its name
// and a fan's state.
func thermostat(d *bacnettest.StandIn) {
	d.Properties["analog-input:3 present-value"] = bacnettest.Real(21.5)
	d.Properties["analog-input:3 status-flags"] = bacnettest.StatusFlags(false, true, false, false)
	d.Properties["device:1001 object-name"] = bacnettest.Text("AHU-1")
	d.Properties["binary-value:12 present-value"] = bacnettest.Enumerated(1)
}

// A scrape reads every point in requests of points_per_request, each
// point's value under its name: a number, a list of bits, text.
func TestABACnetScrapeReadsItsPoints(t *testing.T) {
	d := bacnettest.NewStandIn(t, func(d *bacnettest.StandIn) { thermostat(d) })
	c := bacnetCollector(t, BACnetConfig{PointsPerRequest: 2, Points: []BACnetPoint{
		{Name: "temp", Object: "analog-input:3"},
		{Name: "temp_flags", Object: "analog-input:3", Property: "status-flags"},
		{Name: "name", Object: "device:1001", Property: "object-name"},
		{Name: "fan", Object: "binary-value:12"},
	}})
	doc, err := scrape(t, c, d.Addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(doc)
	if string(got) != `{"errors":[],"fan":1,"name":"AHU-1","temp":21.5,"temp_flags":[false,true,false,false]}` {
		t.Errorf("document %s", got)
	}
	if d.Requests() != 2 {
		t.Errorf("%d requests, want 2 of 2 points", d.Requests())
	}
}

// A request no answer comes to is sent again, and a scrape whose every point
// the device answers with an error fails, naming the first.
func TestABACnetScrapeSendsAgainAndFailsOnAPointsError(t *testing.T) {
	d := bacnettest.NewStandIn(t, func(d *bacnettest.StandIn) {
		thermostat(d)
		d.Ignore = 1
	})
	c := bacnetCollector(t, BACnetConfig{Points: []BACnetPoint{{Name: "temp", Object: "analog-input:3"}}})
	if doc, err := scrape(t, c, d.Addr, 10*time.Second); err != nil || doc["temp"] != 21.5 {
		t.Fatalf("%v %v", doc, err)
	}
	missing := bacnetCollector(t, BACnetConfig{Points: []BACnetPoint{{Name: "x", Object: "analog-value:99"}}})
	_, err := scrape(t, missing, "bacnet://"+d.Addr, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "point x (analog-value:99 present-value): the device answered error class property, code unknown-property") {
		t.Errorf("an unknown point: %v", err)
	}
}

// A point the device answers with an error, and one whose value is a
// structure, are null and named among the errors, and the other points'
// values are kept.
func TestABACnetScrapeKeepsTheGoodValues(t *testing.T) {
	s := bacnettest.NewStandIn(t, func(d *bacnettest.StandIn) {
		thermostat(d)
		d.Properties["analog-value:7 present-value"] = []byte{0x0e, 0x09, 0x01, 0x0f}
	})
	structured := bacnetCollector(t, BACnetConfig{Points: []BACnetPoint{{Name: "temp", Object: "analog-input:3"}, {Name: "plan", Object: "analog-value:7"}, {Name: "x", Object: "analog-value:99"}}})
	doc, err := scrape(t, structured, s.Addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	failures, _ := doc["errors"].([]any)
	plan, listed := doc["plan"]
	if doc["temp"] != 21.5 || plan != nil || !listed || len(failures) != 2 ||
		!strings.Contains(failures[0].(string), "point plan (analog-value:7 present-value): the value is a structure") ||
		!strings.Contains(failures[1].(string), "point x (analog-value:99 present-value): the device answered error") {
		t.Errorf("document %v", doc)
	}
}

// A text in a character set the exporter does not read, as Shift JIS, is
// null and named among the errors, and the other points are read, whether
// they come before it or after it.
func TestABACnetTextOfAnotherCharacterSetLosesItsPointAlone(t *testing.T) {
	s := bacnettest.NewStandIn(t, func(d *bacnettest.StandIn) {
		thermostat(d)
		d.Properties["analog-value:7 present-value"] = []byte{0x73, 0x02, 0x83, 0x65}
		d.Properties["analog-value:8 present-value"] = bacnettest.Real(2.5)
	})
	c := bacnetCollector(t, BACnetConfig{Points: []BACnetPoint{
		{Name: "temp", Object: "analog-input:3"}, {Name: "text", Object: "analog-value:7"}, {Name: "after", Object: "analog-value:8"},
	}})
	doc, err := scrape(t, c, s.Addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	failures, _ := doc["errors"].([]any)
	if text, listed := doc["text"]; text != nil || !listed || doc["temp"] != 21.5 || doc["after"] != 2.5 || len(failures) != 1 ||
		!strings.Contains(failures[0].(string), "point text (analog-value:7 present-value): the value is a text of character set 2") {
		t.Errorf("document %v", doc)
	}
}

// A target with /<network>:<mac> reaches the device behind a router: the
// request is routed there, and only its answer is taken.
func TestABACnetScrapeThroughARouter(t *testing.T) {
	routed := bacnettest.Address{Network: 2001, MAC: []byte{0x0a}}
	d := bacnettest.NewStandIn(t, func(d *bacnettest.StandIn) {
		thermostat(d)
		d.Routed = routed
	})
	c := bacnetCollector(t, BACnetConfig{Points: []BACnetPoint{{Name: "temp", Object: "analog-input:3"}}})
	if doc, err := scrape(t, c, "bacnet://"+d.Addr+"/2001:0a", 5*time.Second); err != nil || doc["temp"] != 21.5 {
		t.Errorf("routed: %v %v", doc, err)
	}
	if _, err := scrape(t, c, d.Addr, time.Second); err == nil {
		t.Error("the router answered for itself")
	}
	if label, _ := (bacnetRequester{}).Label(d.Addr+"/2001:0a", c, fetch.RequestOverrides{}); label != "bacnet://"+d.Addr+"/2001:0a" {
		t.Errorf("label %q", label)
	}
}

// What a collector and a target may be.
func TestBACnetConfigurationRules(t *testing.T) {
	for name, own := range map[string]BACnetConfig{
		"no point":        {},
		"a bad name":      {Points: []BACnetPoint{{Name: "1a", Object: "analog-input:1"}}},
		"a name twice":    {Points: []BACnetPoint{{Name: "a", Object: "analog-input:1"}, {Name: "a", Object: "analog-input:2"}}},
		"named errors":    {Points: []BACnetPoint{{Name: "errors", Object: "analog-input:1"}}},
		"no object":       {Points: []BACnetPoint{{Name: "a"}}},
		"an unknown type": {Points: []BACnetPoint{{Name: "a", Object: "thermostat:1"}}},
		"a big instance":  {Points: []BACnetPoint{{Name: "a", Object: "analog-input:4194304"}}},
		"a bad property":  {Points: []BACnetPoint{{Name: "a", Object: "analog-input:1", Property: "temperature"}}},
		"a big batch":     {PointsPerRequest: 101, Points: []BACnetPoint{{Name: "a", Object: "analog-input:1"}}},
	} {
		c := &model.Collector{Name: "b", Request: model.RequestConfig{Type: fetch.RequestTypeBACnet, Own: own}}
		if err := fetch.ValidateRequest(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c := bacnetCollector(t, BACnetConfig{Points: []BACnetPoint{{Name: "a", Object: "130:1", Property: "85"}}})
	for target, refused := range map[string]bool{
		"10.0.0.5": false, "10.0.0.5:47809": false, "bacnet://10.0.0.5/2001:0a": false,
		"bacnet://10.0.0.5/2001": true, "bacnet://10.0.0.5/0:0a": true, "http://10.0.0.5": true,
		"bacnet://10.0.0.5/2001:zz": true,
	} {
		if err := fetch.CheckTarget(c, target, false); (err != nil) != refused {
			t.Errorf("target %q: %v", target, err)
		}
	}
}

// A device that answers a whole request with one error, as some do for one
// unknown object, loses the points of that request alone.
func TestABACnetErrorOfAWholeRequestKeepsTheOthers(t *testing.T) {
	var lc net.ListenConfig
	device, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = device.Close() })
	go func() {
		buf := make([]byte, 1500)
		for asked := 0; ; asked++ {
			n, from, err := device.ReadFrom(buf)
			if err != nil || n < 9 {
				return
			}
			// error class object, code unknown-object
			apdu := []byte{0x50, buf[8], 14, 0x91, 1, 0x91, 31}
			if asked == 1 {
				// analog-input:3 present-value 21.5
				apdu = []byte{0x30, buf[8], 14, 0x0c, 0x00, 0x00, 0x00, 0x03, 0x1e, 0x29, 85, 0x4e, 0x44, 0x41, 0xac, 0x00, 0x00, 0x4f, 0x1f}
			}
			reply := append([]byte{0x81, 0x0a, 0, byte(6 + len(apdu)), 0x01, 0x00}, apdu...)
			_, _ = device.WriteTo(reply, from)
		}
	}()
	points := []BACnetPoint{{Name: "a", Object: "analog-value:1"}, {Name: "temp", Object: "analog-input:3"}}
	doc, err := scrape(t, bacnetCollector(t, BACnetConfig{PointsPerRequest: 1, Points: points}), device.LocalAddr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	failures, _ := doc["errors"].([]any)
	if a, listed := doc["a"]; a != nil || !listed || doc["temp"] != 21.5 || len(failures) != 1 || failures[0] != "point a (analog-value:1 present-value): the device answered error class object, code unknown-object" {
		t.Errorf("document %v", doc)
	}
}

// A device's unconfirmed message, as an I-Am, which carries no invoke ID,
// is no answer to a request, even to one whose invoke ID is 0, as one is
// after the byte wraps: the answer that follows it is read.
func TestAnUnconfirmedMessageIsNoAnswer(t *testing.T) {
	var lc net.ListenConfig
	device, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = device.Close() })
	iAm := []byte{0x81, 0x0a, 0, 19, 0x01, 0x00, 0x10, 0x00, 0xc4, 0x02, 0x00, 0x03, 0xe9, 0x22, 0x05, 0xc4, 0x91, 0x03, 0x21, 0x0f}
	iAm[3] = byte(len(iAm))
	go func() {
		buf := make([]byte, 1500)
		n, from, err := device.ReadFrom(buf)
		if err != nil || n < 9 {
			return
		}
		invoke := buf[8]
		// analog-input:3 present-value 21.5
		ack := []byte{0x30, invoke, 14, 0x0c, 0x00, 0x00, 0x00, 0x03, 0x1e, 0x29, 85, 0x4e, 0x44, 0x41, 0xac, 0x00, 0x00, 0x4f, 0x1f}
		reply := append([]byte{0x81, 0x0a, 0, 0, 0x01, 0x00}, ack...)
		reply[3] = byte(len(reply))
		_, _ = device.WriteTo(iAm, from)
		_, _ = device.WriteTo(reply, from)
	}()
	conn, err := net.Dial("udp", device.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	refs := []bacnetwire.Reference{{Object: bacnetwire.Object{Type: 0, Instance: 3}, Property: bacnetwire.PresentValue}}
	results, _, err := readBatch(ctx, conn, bacnetwire.Address{}, 0, refs)
	if err != nil || len(results) != 1 || results[0].Values[0] != 21.5 {
		t.Fatalf("%+v, %v", results, err)
	}
}

// A property of no value is null, and one of several values a list.
func TestABACnetPointOfNoneOrSeveralValues(t *testing.T) {
	d := bacnettest.NewStandIn(t, func(d *bacnettest.StandIn) {
		d.Properties["analog-value:1 present-value"] = nil
		d.Properties["analog-value:2 present-value"] = append(bacnettest.Real(1.5), bacnettest.Real(2.5)...)
	})
	c := bacnetCollector(t, BACnetConfig{Points: []BACnetPoint{{Name: "none", Object: "analog-value:1"}, {Name: "two", Object: "analog-value:2"}}})
	doc, err := scrape(t, c, d.Addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := json.Marshal(doc); string(got) != `{"errors":[],"none":null,"two":[1.5,2.5]}` {
		t.Errorf("document %s", got)
	}
}

// An answer of other results than the points asked, fewer or of another
// property, fails the scrape rather than putting a value under the wrong
// name.
func TestABACnetAnswerOfOtherResultsFails(t *testing.T) {
	points := []BACnetPoint{{Name: "temp", Object: "analog-input:3", Property: "present-value"}}
	object, _ := bacnetwire.ParseObject("analog-input:3")
	property, _ := bacnetwire.ParseProperty("present-value")
	refs := []bacnetwire.Reference{{Object: object, Property: property}}
	if err := bacnetValues(context.Background(), &fetch.ValueDocument{}, points, refs, nil); err == nil || !strings.Contains(err.Error(), "the device answered 0 results to 1 points asked") {
		t.Errorf("no results: %v", err)
	}
	other := []bacnetwire.Result{{Reference: bacnetwire.Reference{Object: object, Property: property + 1}, Values: []any{1.0}}}
	if err := bacnetValues(context.Background(), &fetch.ValueDocument{}, points, refs, other); err == nil || !strings.Contains(err.Error(), "result 0 is of analog-input:3") {
		t.Errorf("another property's result: %v", err)
	}
}

// strict is a device, on conn, that refuses a whole request with refusal,
// its APDU without the invoke ID, when it asks for more than most points or
// for analog-value:666, and answers any other with 1.0 for each point. It
// returns how many requests it was sent.
func strict(t *testing.T, most int, refusal func(invoke byte) []byte) (string, *atomic.Int64) {
	t.Helper()
	var lc net.ListenConfig
	device, err := lc.ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = device.Close() })
	var asked atomic.Int64
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := device.ReadFrom(buf)
			if err != nil {
				return
			}
			asked.Add(1)
			invoke, points, bad := buf[8], 0, false
			ack := []byte{0x30, invoke, 14}
			// Each point is an object of its own: context 0 and its four
			// bytes, opening 1, the property's two bytes, closing 1.
			for b := buf[10:n]; len(b) >= 9; b = b[9:] {
				points++
				bad = bad || binary.BigEndian.Uint32(b[1:]) == 2<<22|666
				ack = append(append(ack, b[:6]...), 0x29, b[7], 0x4e, 0x44, 0x3f, 0x80, 0, 0, 0x4f, 0x1f)
			}
			if bad || points > most {
				ack = refusal(invoke)
			}
			reply := append([]byte{0x81, 0x0a, 0, 0, 0x01, 0x00}, ack...)
			binary.BigEndian.PutUint16(reply[2:], uint16(len(reply))) //nolint:gosec // G115: a test's datagram
			_, _ = device.WriteTo(reply, from)
		}
	}()
	return device.LocalAddr().String(), &asked
}

func analogValues(instances ...int) []BACnetPoint {
	var points []BACnetPoint
	for _, i := range instances {
		points = append(points, BACnetPoint{Name: fmt.Sprintf("p%d", i), Object: fmt.Sprintf("analog-value:%d", i)})
	}
	return points
}

// A request the device refuses whole for one of its points, with an error, a
// reject or an abort, is made again in halves: the point alone is null.
func TestABACnetRequestRefusedForOnePointLosesThatPointAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		refusal func(byte) []byte
		says    string
	}{
		"error":  {func(id byte) []byte { return []byte{0x50, id, 14, 0x91, 1, 0x91, 31} }, "the device answered error class object, code unknown-object"},
		"reject": {func(id byte) []byte { return []byte{0x60, id, 4} }, "the device rejected the request: invalid tag"},
		"abort":  {func(id byte) []byte { return []byte{0x71, id, 4} }, "the device aborted the request: its answer would not fit one message (segmentation not supported)"},
		"segmented": {func(id byte) []byte {
			return []byte{0x3c, id, 0, 4, 14, 0}
		}, "the device answered in segments"},
	} {
		t.Run(name, func(t *testing.T) {
			addr, asked := strict(t, 100, tc.refusal)
			doc, err := scrape(t, bacnetCollector(t, BACnetConfig{PointsPerRequest: 8, Points: analogValues(1, 2, 3, 666, 5, 6, 7, 8, 9)}), addr, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			failures, _ := doc["errors"].([]any)
			if len(failures) != 1 || !strings.HasPrefix(failures[0].(string), "point p666 (analog-value:666 present-value): "+tc.says) || doc["p666"] != nil {
				t.Errorf("errors %v", failures)
			}
			for _, p := range analogValues(1, 2, 3, 5, 6, 7, 8, 9) {
				if doc[p.Name] != 1.0 {
					t.Errorf("%s is %v", p.Name, doc[p.Name])
				}
			}
			// 8, then 4, 2, 1 and 1, 2 and 4 of the halves, and the ninth.
			if asked.Load() != 8 {
				t.Errorf("%d requests", asked.Load())
			}
		})
	}
}

// A device whose answers hold fewer points than points_per_request is asked
// for as many as fit from then on.
func TestABACnetRequestTooLongIsMadeAgainInHalves(t *testing.T) {
	var instances []int
	for i := range 60 {
		instances = append(instances, i)
	}
	addr, asked := strict(t, 5, func(id byte) []byte { return []byte{0x71, id, 11} })
	doc, err := scrape(t, bacnetCollector(t, BACnetConfig{PointsPerRequest: 20, Points: analogValues(instances...)}), addr, 5*time.Second)
	if err != nil || len(doc["errors"].([]any)) != 0 || len(doc) != 61 {
		t.Fatalf("%v %v", doc, err)
	}
	// 20 in 10, 10, and 5 four times, and 5 at a time after them.
	if asked.Load() != 3+4+8 {
		t.Errorf("%d requests", asked.Load())
	}
}

// A device that refuses every point is asked for no more than a bounded
// number of halves, and one without ReadPropertyMultiple once.
func TestABACnetDeviceThatRefusesAllIsAskedABoundedNumberOfTimes(t *testing.T) {
	var instances []int
	for i := range 200 {
		instances = append(instances, i)
	}
	for reason, most := range map[byte]int64{4: 10 + 2*bacnetMaxSplits, 9: 1} {
		addr, asked := strict(t, 0, func(id byte) []byte { return []byte{0x60, id, reason} })
		if _, err := scrape(t, bacnetCollector(t, BACnetConfig{Points: analogValues(instances...)}), addr, 5*time.Second); err == nil || !strings.Contains(err.Error(), "the device rejected the request") {
			t.Errorf("reason %d: %v", reason, err)
		}
		if asked.Load() > most {
			t.Errorf("reason %d: %d requests, more than %d", reason, asked.Load(), most)
		}
	}
}
