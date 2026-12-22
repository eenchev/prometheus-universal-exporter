package discovery

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/bacnetwire"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A bacnet_who_is source finds the BACnet devices of a network: it
// broadcasts a Who-Is, and each I-Am that comes back within its wait is a
// target for a bacnet collector, bacnet://<address>:<port>, and
// /<network>:<mac> after it for a device behind a BACnet router, which
// global: true reaches. Its labels are __meta_bacnet_device_instance,
// __meta_bacnet_vendor_id, __meta_bacnet_max_apdu, __meta_bacnet_network and
// __meta_bacnet_mac (both empty for a device on IP), and
// __meta_bacnet_address, the address the I-Am came from.
//
// An opcua_find_servers source asks an OPC UA discovery server, such as a
// local discovery server, for the servers it knows, with FindServers on a
// channel of policy None: each discovery URL of opc.tcp of a server is a
// target for an opcua collector. Its labels are
// __meta_opcua_application_uri, __meta_opcua_application_name and
// __meta_opcua_application_type (server, or client_and_server).
//
// A solarman_scan source finds the Solarman data loggers of inverters: it
// broadcasts WIFIKIT-214028-READ to UDP port 48899, which the loggers'
// Wi-Fi modules answer with ip,mac,serial; each logger is a target for a
// solarmanv5 collector, solarmanv5://<address>:8899/<serial>. Its labels
// are __meta_solarman_serial, __meta_solarman_mac and
// __meta_solarman_address.
//
// The process that asks them, an exporter or the target allocator, needs the
// network of the devices: a broadcast stays on its network, which no
// router passes on.

// How often the sources ask again: devices are added seldom, and a
// broadcast reaches every device of the network.
const (
	DefaultBACnetWhoIsRefresh      = 10 * time.Minute
	DefaultOPCUAFindServersRefresh = 5 * time.Minute
	DefaultSolarmanScanRefresh     = 10 * time.Minute
)

const (
	// defaultBroadcastWait is how long the answers to a broadcast are
	// taken.
	defaultBroadcastWait = 3 * time.Second
	defaultBACnetListen  = "0.0.0.0:47808"
)

// CheckBACnetWhoIs checks a bacnet_who_is source, filling in its defaults.
func CheckBACnetWhoIs(b *model.BACnetWhoIsConfig, refresh time.Duration, refreshText string) error {
	if b.Broadcast == "" {
		return errors.New("bacnet_who_is.broadcast is required: the network's broadcast address, such as 192.168.10.255")
	}
	if _, err := hostPort(b.Broadcast, bacnetwire.Port, false); err != nil {
		return fmt.Errorf("bacnet_who_is.broadcast: %w", err)
	}
	if b.Listen == "" {
		b.Listen = defaultBACnetListen
	}
	if _, err := hostPort(b.Listen, bacnetwire.Port, true); err != nil {
		return fmt.Errorf("bacnet_who_is.listen: %w", err)
	}
	if err := checkWait("bacnet_who_is", &b.Wait, b.Timeout, refresh); err != nil {
		return err
	}
	return CheckTimeout("bacnet_who_is", b.Timeout, refresh, refreshText)
}

// CheckOPCUAFindServers checks an opcua_find_servers source.
func CheckOPCUAFindServers(o *model.OPCUAFindServersConfig, refresh time.Duration, refreshText string) error {
	u, err := url.Parse(o.URL)
	if err != nil || u.Scheme != "opc.tcp" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("opcua_find_servers.url %q must be opc.tcp://host:port of a discovery server, without credentials, query or fragment", o.URL)
	}
	if _, err := hostPort(u.Host, 4840, false); err != nil {
		return fmt.Errorf("opcua_find_servers.url: %w", err)
	}
	return CheckTimeout("opcua_find_servers", o.Timeout, refresh, refreshText)
}

// hostPort is address as host:port, port when it names none. A port it
// names is a number, 0 to 65535, which the ask could use: 0, any port, only
// where listen says the address is listened on, since nothing is sent to
// port 0.
func hostPort(address string, port int, listen bool) (string, error) {
	if _, p, err := net.SplitHostPort(address); err == nil {
		n, err := strconv.ParseUint(p, 10, 16)
		switch {
		case err != nil:
			return "", fmt.Errorf("%q has the port %q, which is no number from 0 to 65535", address, p)
		case n == 0 && !listen:
			return "", fmt.Errorf("%q has the port 0, which nothing is sent to; name the port, or leave it out for %d", address, port)
		}
		return address, nil
	}
	if net.ParseIP(strings.Trim(address, "[]")) == nil && strings.Contains(address, ":") {
		return "", fmt.Errorf("%q is not host or host:port", address)
	}
	return net.JoinHostPort(strings.Trim(address, "[]"), strconv.Itoa(port)), nil
}

// RefreshBACnet broadcasts a Who-Is and takes the I-Am that come within
// b's wait, as targets with their labels, the labels mapping applied.
// More than limit is refused.
func RefreshBACnet(ctx context.Context, b *model.BACnetWhoIsConfig, mapping map[string]string, limit int, timeout time.Duration) ([]Target, error) {
	broadcast, _ := hostPort(b.Broadcast, bacnetwire.Port, false)
	return broadcastAsk(ctx, timeout, b.Listen, broadcast, bacnetwire.WhoIs(0, 0, b.Global), time.Duration(b.Wait), limit, func(answer []byte, from net.Addr) (Target, bool) {
		iAm, ok := bacnetwire.ParseIAm(answer)
		if !ok {
			return Target{}, false
		}
		address := from.String()
		if iAm.Origin.IsValid() {
			address = iAm.Origin.String() // a BBMD forwarded it
		}
		target := "bacnet://" + address
		network, mac := "", ""
		if iAm.From.Routed() {
			target += "/" + iAm.From.String()
			network, mac = strconv.Itoa(int(iAm.From.Network)), hex.EncodeToString(iAm.From.MAC)
		}
		labels := map[string]string{
			"__meta_bacnet_device_instance": strconv.FormatUint(uint64(iAm.Instance), 10),
			"__meta_bacnet_vendor_id":       strconv.FormatUint(uint64(iAm.VendorID), 10),
			"__meta_bacnet_max_apdu":        strconv.FormatUint(uint64(iAm.MaxAPDU), 10),
			"__meta_bacnet_network":         network,
			"__meta_bacnet_mac":             mac,
			"__meta_bacnet_address":         address,
		}
		return Target{Address: target, Labels: MapLabels(labels, mapping)}, true
	})
}

// broadcastAsk sends ask to broadcast from listen and takes the answers
// that come within wait, each made a target by found, which is false for
// a datagram that is no answer; a target found twice is taken once, and
// more than limit is refused.
func broadcastAsk(ctx context.Context, timeout time.Duration, listen, broadcast string, ask []byte, wait time.Duration, limit int, found func([]byte, net.Addr) (Target, bool)) ([]Target, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	to, err := net.ResolveUDPAddr("udp", broadcast)
	if err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	conn, err := lc.ListenPacket(ctx, "udp", listen)
	if err != nil {
		return nil, fmt.Errorf("listening for the answers at %s: %w", listen, err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.WriteTo(ask, to); err != nil {
		return nil, fmt.Errorf("sending the broadcast to %s: %w", broadcast, err)
	}
	until := time.Now().Add(wait)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(until) {
		until = deadline
	}
	_ = conn.SetReadDeadline(until)
	// Canceled, as at shutdown, it stops waiting at once.
	defer context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })()
	targets := map[string]Target{}
	buf := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFrom(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, ctx.Err()
			}
			return sortedFound(targets), nil
		}
		if err != nil {
			return nil, err
		}
		d, ok := found(buf[:n], from)
		if _, seen := targets[d.Address]; !ok || seen {
			continue
		}
		if len(targets) == limit {
			return nil, fmt.Errorf("more than the %d devices max_targets allows answered", limit)
		}
		targets[d.Address] = d
	}
}

// checkWait checks a broadcasting source's wait, kind's, filling in its
// default: shorter than the source's timeout.
func checkWait(kind string, wait *model.Duration, timeoutSet model.Duration, refresh time.Duration) error {
	if *wait == 0 {
		*wait = model.Duration(defaultBroadcastWait)
	}
	timeout := time.Duration(timeoutSet)
	if timeout == 0 {
		timeout = min(DefaultTimeout, refresh)
	}
	if *wait < 0 || time.Duration(*wait) >= timeout {
		return fmt.Errorf("%s.wait %s must be positive and shorter than its timeout, %s", kind, time.Duration(*wait), timeout)
	}
	return nil
}

// RefreshOPCUA asks o's discovery server for its servers: each opc.tcp
// discovery URL of a server a target, with its labels, the labels mapping
// applied. More than limit is refused.
func RefreshOPCUA(ctx context.Context, o *model.OPCUAFindServersConfig, mapping map[string]string, limit int, timeout time.Duration) ([]Target, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	u, _ := url.Parse(o.URL)
	address, _ := hostPort(u.Host, 4840, false)
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	servers, err := opcuawire.FindServers(ctx, conn, o.URL, nil)
	if err != nil {
		return nil, fmt.Errorf("FindServers: %w", err)
	}
	types := map[uint32]string{0: "server", 2: "client_and_server"}
	found := map[string]Target{}
	for _, s := range servers {
		kind, ok := types[s.ApplicationType]
		if !ok {
			continue // a client or a discovery server
		}
		for _, discoveryURL := range s.DiscoveryURLs {
			if !strings.HasPrefix(discoveryURL, "opc.tcp://") || !utf8.ValidString(discoveryURL) {
				continue
			}
			if _, seen := found[discoveryURL]; seen {
				continue
			}
			if len(found) == limit {
				return nil, fmt.Errorf("the answer holds more than the %d servers max_targets allows", limit)
			}
			labels := map[string]string{
				"__meta_opcua_application_uri":  s.ApplicationURI,
				"__meta_opcua_application_name": s.ApplicationName,
				"__meta_opcua_application_type": kind,
			}
			found[discoveryURL] = Target{Address: discoveryURL, Labels: MapLabels(labels, mapping)}
		}
	}
	return sortedFound(found), nil
}

func sortedFound(found map[string]Target) []Target {
	out := make([]Target, 0, len(found))
	for _, k := range slices.Sorted(maps.Keys(found)) {
		out = append(out, found[k])
	}
	return out
}

const (
	// solarmanScanPort and solarmanScan are where and what a logger's
	// Wi-Fi module answers with its address, MAC address and serial
	// number.
	solarmanScanPort = 48899
	solarmanScan     = "WIFIKIT-214028-READ"
	// solarmanV5Port is where a logger serves protocol V5.
	solarmanV5Port = "8899"
)

// CheckSolarmanScan checks a solarman_scan source, filling in its defaults.
func CheckSolarmanScan(s *model.SolarmanScanConfig, refresh time.Duration, refreshText string) error {
	if s.Broadcast == "" {
		return errors.New("solarman_scan.broadcast is required: the network's broadcast address, such as 192.168.1.255")
	}
	if _, err := hostPort(s.Broadcast, solarmanScanPort, false); err != nil {
		return fmt.Errorf("solarman_scan.broadcast: %w", err)
	}
	if err := checkWait("solarman_scan", &s.Wait, s.Timeout, refresh); err != nil {
		return err
	}
	return CheckTimeout("solarman_scan", s.Timeout, refresh, refreshText)
}

// RefreshSolarman broadcasts the scan and takes the loggers that answer
// within s's wait, as targets with their labels, the labels mapping
// applied. More than limit is refused.
func RefreshSolarman(ctx context.Context, s *model.SolarmanScanConfig, mapping map[string]string, limit int, timeout time.Duration) ([]Target, error) {
	broadcast, _ := hostPort(s.Broadcast, solarmanScanPort, false)
	return broadcastAsk(ctx, timeout, ":0", broadcast, []byte(solarmanScan), time.Duration(s.Wait), limit, func(answer []byte, from net.Addr) (Target, bool) {
		// ip,mac,serial; the logger is where the answer came from.
		fields := strings.Split(strings.TrimSpace(string(answer)), ",")
		if len(fields) != 3 {
			return Target{}, false
		}
		serial, err := strconv.ParseUint(fields[2], 10, 32)
		udp, ok := from.(*net.UDPAddr)
		if err != nil || serial == 0 || !ok {
			return Target{}, false
		}
		// Written as a target writes it, without leading zeros.
		serialText := strconv.FormatUint(serial, 10)
		address := net.JoinHostPort(udp.IP.String(), solarmanV5Port)
		labels := map[string]string{
			"__meta_solarman_serial":  serialText,
			"__meta_solarman_mac":     strings.ToLower(fields[1]),
			"__meta_solarman_address": udp.IP.String(),
		}
		return Target{Address: "solarmanv5://" + address + "/" + serialText, Labels: MapLabels(labels, mapping)}, true
	})
}
