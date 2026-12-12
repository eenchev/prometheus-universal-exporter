package bacnet

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/bacnettest"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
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
	if string(got) != `{"fan":1,"name":"AHU-1","temp":21.5,"temp_flags":[false,true,false,false]}` {
		t.Errorf("document %s", got)
	}
	if d.Requests() != 2 {
		t.Errorf("%d requests, want 2 of 2 points", d.Requests())
	}
}

// A request no answer comes to is sent again, and a point the device
// answers with an error fails the scrape, naming it.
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
