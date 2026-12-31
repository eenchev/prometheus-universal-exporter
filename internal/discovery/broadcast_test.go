package discovery

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// answering listens on loopback and answers each datagram it gets with
// answers, in order; it is where a broadcast is sent.
func answering(t *testing.T, answers ...[]byte) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			_, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			for _, a := range answers {
				_, _ = conn.WriteTo(a, from)
			}
		}
	}()
	return conn.LocalAddr().String()
}

// iAm is a device's I-Am, from origin when a BBMD forwarded it.
func iAm(instance uint32, origin string) []byte {
	apdu := binary.BigEndian.AppendUint32([]byte{0x10, 0, 0xc4}, 8<<22|instance)
	apdu = append(apdu, 0x22, 0x05, 0xc4, 0x91, 0x03, 0x21, 0x0f)
	out := []byte{0x81, 0x0a, 0, 0}
	if origin != "" {
		at := net.UDPAddrFromAddrPort(netip.MustParseAddrPort(origin))
		out = append([]byte{0x81, 0x04, 0, 0}, at.IP.To4()...)
		out = binary.BigEndian.AppendUint16(out, uint16(at.Port)) //nolint:gosec // G115: a test's port
	}
	out = append(append(out, 0x01, 0x00), apdu...)
	binary.BigEndian.PutUint16(out[2:], uint16(len(out))) //nolint:gosec // G115: a test's datagram
	return out
}

// A bacnet_who_is source takes a device a BBMD forwarded at the address
// the Forwarded-NPDU names, not the BBMD's; it takes a
// device that answers twice once, passes over a datagram that is no I-Am,
// and refuses more devices than its limit, but not a device counted twice.
func TestABACnetWhoIsTakesEachDeviceOnceWhereItIs(t *testing.T) {
	broadcast := answering(t, []byte("no BACnet"), iAm(7, "10.1.2.3:47808"), iAm(7, "10.1.2.3:47808"), iAm(8, ""), iAm(8, ""))
	b := &model.BACnetWhoIsConfig{Broadcast: broadcast, Listen: "127.0.0.1:0", Wait: model.Duration(time.Second)}
	found, err := RefreshBACnet(context.Background(), b, nil, 2, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 || found[0].Address != "bacnet://10.1.2.3:47808" || !strings.HasPrefix(found[1].Address, "bacnet://127.0.0.1:") {
		t.Fatalf("found %+v", found)
	}
	if got := found[0].Labels["__meta_bacnet_address"]; got != "10.1.2.3:47808" {
		t.Errorf("the forwarded device's address label is %q", got)
	}
	if got := found[1].Labels["__meta_bacnet_device_instance"]; got != "8" {
		t.Errorf("the second device's instance label is %q", got)
	}
	if _, err := RefreshBACnet(context.Background(), b, nil, 1, 10*time.Second); err == nil || err.Error() != "more than the 1 devices max_targets allows answered" {
		t.Errorf("with a limit of 1: %v", err)
	}
}

// A solarman_scan source takes each logger that answers ip,mac,serial as
// solarmanv5://<where it answered from>:8899/<serial>, the serial without
// leading zeros and the MAC address in lower case, and passes over an
// answer of another form or of serial 0.
func TestASolarmanScanTakesTheLoggersThatAnswer(t *testing.T) {
	broadcast := answering(t, []byte("10.0.0.5,AA:BB:CC:00:11:22,0001234\r\n"), []byte("10.0.0.6,aa"), []byte("10.0.0.7,aa,0"), []byte("10.0.0.8,aa,x"))
	s := &model.SolarmanScanConfig{Broadcast: broadcast, Wait: model.Duration(time.Second)}
	found, err := RefreshSolarman(context.Background(), s, map[string]string{"serial": "__meta_solarman_serial"}, 10, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].Address != "solarmanv5://127.0.0.1:8899/1234" {
		t.Fatalf("found %+v", found)
	}
	// What is no UTF-8, which no exposition can hold, is replaced.
	odd := &model.SolarmanScanConfig{Broadcast: answering(t, []byte("10.0.0.5,AA\xff,7")), Wait: model.Duration(time.Second)}
	if found, err := RefreshSolarman(context.Background(), odd, map[string]string{"mac": "__meta_solarman_mac"}, 10, 10*time.Second); err != nil || len(found) != 1 || found[0].Labels["mac"] != "aa\uFFFD" || found[0].Labels["__meta_solarman_mac"] != "aa\uFFFD" {
		t.Errorf("a MAC address that is no UTF-8: %+v, %v", found, err)
	}
	if l := found[0].Labels; l["__meta_solarman_mac"] != "aa:bb:cc:00:11:22" || l["serial"] != "1234" || l["__meta_solarman_address"] != "127.0.0.1" {
		t.Errorf("labels %v", l)
	}
}

// An opcua_find_servers source takes a discovery URL two servers list
// once, a server that is also a client as a server, and refuses an answer
// of more servers than its limit.
func TestAnOPCUAFindServersSourceTakesEachURLOnce(t *testing.T) {
	lds := opcuawire.NewStandIn(t, func(s *opcuawire.StandIn) {
		s.Servers = []opcuawire.Server{
			{ApplicationURI: "urn:a", ApplicationName: "A", DiscoveryURLs: []string{"opc.tcp://a:4840", "opc.tcp://shared:4840"}},
			{ApplicationURI: "urn:b", ApplicationName: "B", ApplicationType: 2, DiscoveryURLs: []string{"opc.tcp://shared:4840", "opc.tcp://b:4840"}},
		}
	})
	o := &model.OPCUAFindServersConfig{URL: lds.URL}
	found, err := RefreshOPCUA(context.Background(), o, nil, 3, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range found {
		got = append(got, f.Address+" "+f.Labels["__meta_opcua_application_type"])
	}
	if want := "opc.tcp://a:4840 server,opc.tcp://b:4840 client_and_server,opc.tcp://shared:4840 server"; strings.Join(got, ",") != want {
		t.Errorf("found %q, want %q", got, want)
	}
	if _, err := RefreshOPCUA(context.Background(), o, nil, 2, 10*time.Second); err == nil || !strings.Contains(err.Error(), "more than the 2 servers") {
		t.Errorf("with a limit of 2: %v", err)
	}
}

// What a status page says a source asks: its kind and what it names, a
// kubernetes one's namespaces and role, and an http_sd URL's token masked.
func TestEachKindOfSourceIsDescribed(t *testing.T) {
	for want, d := range map[string]model.DiscoverySource{
		"file_sd /a.json, /b.yml":                                 {FileSD: &model.FileSDConfig{Files: []string{"/a.json", "/b.yml"}}},
		"dns_sd SRV _x._tcp.example":                              {DNSSD: &model.DNSSDConfig{Names: []string{"_x._tcp.example"}}},
		"kubernetes EndpointSlices of its own namespace, port 80": {Kubernetes: &model.KubernetesConfig{Port: "80"}},
		"kubernetes EndpointSlices of every namespace":            {Kubernetes: &model.KubernetesConfig{AllNamespaces: true}, Role: "endpointslice"},
		"kubernetes pods of a, b":                                 {Kubernetes: &model.KubernetesConfig{Namespaces: []string{"a", "b"}}, Role: "pod"},
		"kubernetes nodes":                                        {Kubernetes: &model.KubernetesConfig{}, Role: "node"},
		"gcp_projects the account may see":                        {GCPProjects: &model.GCPProjectsConfig{}},
		"gcp_projects of folders/1":                               {GCPProjects: &model.GCPProjectsConfig{Parents: []string{"folders/1"}}},
		"kafka_shards, 2 of each of kafka1:9092":                  {KafkaShards: &model.KafkaShardsConfig{Targets: []string{"kafka1:9092"}, Shards: 2}},
		"gcp_shards, 4 of each of projects/eu, projects/us":       {GCPShards: &model.GCPShardsConfig{Targets: []string{"projects/eu", "projects/us"}, Shards: 4}},
		"bacnet_who_is to 10.0.0.255":                             {BACnetWhoIs: &model.BACnetWhoIsConfig{Broadcast: "10.0.0.255"}},
		"opcua_find_servers of opc.tcp://lds:4840":                {OPCUAFindServers: &model.OPCUAFindServersConfig{URL: "opc.tcp://lds:4840"}},
		"solarman_scan to 10.0.0.255":                             {SolarmanScan: &model.SolarmanScanConfig{Broadcast: "10.0.0.255"}},
		"":                                                        {},
	} {
		if got := Describe(&d); got != want {
			t.Errorf("Describe is %q, want %q", got, want)
		}
	}
	if got := Describe(&model.DiscoverySource{HTTPSD: &model.HTTPSDConfig{URL: "https://sd.example/t?token=secret"}}); strings.Contains(got, "secret") || !strings.HasPrefix(got, "http_sd https://sd.example/t?token=") {
		t.Errorf("an http_sd source is described as %q", got)
	}
}

// A broadcasting source's address is a host, or a host and a port number:
// a port that is no number, or past 65535, is refused when the source is
// checked, rather than failing every ask.
func TestABroadcastAddressHasAPortNumber(t *testing.T) {
	for address, ok := range map[string]bool{
		"10.0.0.255": true, "10.0.0.255:47808": true, "fe80::1": true, "[fe80::1]:47808": true, "bacnet.example:47808": true,
		"10.0.0.255:abc": false, "10.0.0.255:65536": false, "10.0.0.255:": false, "[fe80::1]:x": false, "a:b:c:d": false,
	} {
		b := &model.BACnetWhoIsConfig{Broadcast: address}
		if err := CheckBACnetWhoIs(b, time.Minute, "1m"); (err == nil) != ok {
			t.Errorf("bacnet_who_is.broadcast %q: %v", address, err)
		}
		b = &model.BACnetWhoIsConfig{Broadcast: "10.0.0.255", Listen: address}
		if err := CheckBACnetWhoIs(b, time.Minute, "1m"); (err == nil) != ok {
			t.Errorf("bacnet_who_is.listen %q: %v", address, err)
		}
		s := &model.SolarmanScanConfig{Broadcast: address}
		if err := CheckSolarmanScan(s, time.Minute, "1m"); (err == nil) != ok {
			t.Errorf("solarman_scan.broadcast %q: %v", address, err)
		}
	}
	// Port 0 is any port to listen on, and none to send to.
	if err := CheckBACnetWhoIs(&model.BACnetWhoIsConfig{Broadcast: "10.0.0.255", Listen: "0.0.0.0:0"}, time.Minute, "1m"); err != nil {
		t.Errorf("bacnet_who_is.listen on port 0: %v", err)
	}
	if err := CheckBACnetWhoIs(&model.BACnetWhoIsConfig{Broadcast: "10.0.0.255:0"}, time.Minute, "1m"); err == nil || !strings.Contains(err.Error(), "port 0, which nothing is sent to") {
		t.Errorf("bacnet_who_is.broadcast to port 0: %v", err)
	}
	if err := CheckSolarmanScan(&model.SolarmanScanConfig{Broadcast: "10.0.0.255:0"}, time.Minute, "1m"); err == nil {
		t.Error("solarman_scan.broadcast to port 0 was taken")
	}
}

// An opcua_find_servers source's URL names a port number, if any, that a
// connection could use.
func TestAnOPCUADiscoveryURLHasAPortNumber(t *testing.T) {
	for url, ok := range map[string]bool{"opc.tcp://lds": true, "opc.tcp://lds:4840": true, "opc.tcp://[fe80::1]:4840": true, "opc.tcp://lds:65536": false, "opc.tcp://lds:0": false} {
		if err := CheckOPCUAFindServers(&model.OPCUAFindServersConfig{URL: url}, time.Minute, "1m"); (err == nil) != ok {
			t.Errorf("%s: %v", url, err)
		}
	}
}
