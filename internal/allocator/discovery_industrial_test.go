package allocator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/bacnettest"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A bacnet_who_is source sends a Who-Is where broadcast says and takes
// each I-Am that comes back as a target for a bacnet collector, with the
// device's instance, vendor and routed address in its labels; a device
// behind a router is reached by its network and MAC.
func TestABACnetWhoIsSourceFindsTheDevices(t *testing.T) {
	plain := bacnettest.NewStandIn(t, nil)
	routed := bacnettest.NewStandIn(t, func(d *bacnettest.StandIn) {
		d.Instance, d.Routed = 2002, bacnettest.Address{Network: 2001, MAC: []byte{0x0a}}
	})
	for _, c := range []struct {
		device *bacnettest.StandIn
		global bool
		target string
		labels map[string]string
	}{
		{plain, false, "bacnet://" + plain.Addr, map[string]string{"__meta_bacnet_device_instance": "1001", "__meta_bacnet_vendor_id": "15", "__meta_bacnet_max_apdu": "1476", "__meta_bacnet_network": "", "__meta_bacnet_address": plain.Addr}},
		{routed, true, "bacnet://" + routed.Addr + "/2001:0a", map[string]string{"__meta_bacnet_device_instance": "2002", "__meta_bacnet_network": "2001", "__meta_bacnet_mac": "0a"}},
	} {
		list := []DiscoveryConfig{{BACnetWhoIs: &BACnetWhoIsConfig{Broadcast: c.device.Addr, Listen: "127.0.0.1:0", Global: c.global, Wait: model.Duration(500 * time.Millisecond)}}}
		if err := checkDiscovery(list, "/", 0); err != nil {
			t.Fatal(err)
		}
		d := &list[0]
		if d.Name != "bacnet_who_is_0" || d.refresh() != DefaultBACnetWhoIsRefresh {
			t.Errorf("name %q, refresh %s", d.Name, d.refresh())
		}
		found, err := refreshBACnet(context.Background(), d.BACnetWhoIs, nil, 10, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != 1 || found[0].Address != c.target {
			t.Fatalf("found %+v, want %s", found, c.target)
		}
		for name, want := range c.labels {
			if got := found[0].Labels[name]; got != want {
				t.Errorf("%s: %s is %q, want %q", c.target, name, got, want)
			}
		}
	}
}

// An opcua_find_servers source asks a discovery server for its servers,
// each server's opc.tcp discovery URL a target, and leaves out the clients
// and the discovery servers it knows.
func TestAnOPCUAFindServersSourceFindsTheServers(t *testing.T) {
	lds := opcuawire.NewStandIn(t, func(s *opcuawire.StandIn) {
		s.Servers = []opcuawire.Server{
			{ApplicationURI: "urn:plc1", ApplicationName: "PLC 1", DiscoveryURLs: []string{"opc.tcp://plc1:4840", "https://plc1:443"}},
			{ApplicationURI: "urn:hmi", ApplicationName: "HMI", ApplicationType: 1, DiscoveryURLs: []string{"opc.tcp://hmi:4840"}},
			{ApplicationURI: "urn:lds", ApplicationName: "LDS", ApplicationType: 3, DiscoveryURLs: []string{"opc.tcp://lds:4840"}},
		}
	})
	list := []DiscoveryConfig{{OPCUAFindServers: &OPCUAFindServersConfig{URL: lds.URL}, Labels: map[string]string{"machine": "__meta_opcua_application_name"}}}
	if err := checkDiscovery(list, "/", 0); err != nil {
		t.Fatal(err)
	}
	found, err := refreshOPCUA(context.Background(), list[0].OPCUAFindServers, list[0].Labels, 10, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Address != "opc.tcp://plc1:4840" || found[0].Labels["machine"] != "PLC 1" || found[0].Labels["__meta_opcua_application_type"] != "server" {
		t.Errorf("found %+v", found)
	}
}

// What the sources may be: a Who-Is somewhere, taken within its timeout,
// and a discovery server's opc.tcp URL; neither is an observer's.
func TestTheIndustrialSourcesConfigurationRules(t *testing.T) {
	for name, c := range map[string]DiscoveryConfig{
		"no broadcast":         {BACnetWhoIs: &BACnetWhoIsConfig{}},
		"a wait past timeout":  {BACnetWhoIs: &BACnetWhoIsConfig{Broadcast: "10.0.0.255", Wait: model.Duration(10 * time.Second), Timeout: model.Duration(10 * time.Second)}},
		"an http url":          {OPCUAFindServers: &OPCUAFindServersConfig{URL: "http://lds:4840"}},
		"a url with a user":    {OPCUAFindServers: &OPCUAFindServersConfig{URL: "opc.tcp://u:p@lds:4840"}},
		"a bad listen address": {BACnetWhoIs: &BACnetWhoIsConfig{Broadcast: "10.0.0.255", Listen: "::1:x"}},
	} {
		if err := checkDiscovery([]DiscoveryConfig{c}, "/", 0); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	observer := DiscoveryConfig{BACnetWhoIs: &BACnetWhoIsConfig{Broadcast: "10.0.0.255"}, observer: true}
	if err := checkDiscovery([]DiscoveryConfig{observer}, "/", 0); err == nil || !strings.Contains(err.Error(), "no observer's source") {
		t.Errorf("an observer: %v", err)
	}
}
