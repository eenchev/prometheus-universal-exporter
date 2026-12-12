package allocator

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

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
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
// Both are the allocator's own sources, and need the network of the
// devices: a Who-Is is a broadcast, which no router passes on.

// BACnetWhoIsConfig is a bacnet_who_is source.
type BACnetWhoIsConfig struct {
	// Broadcast is where the Who-Is is sent: the network's broadcast
	// address, such as 192.168.10.255, port 47808 when it names none.
	Broadcast string `yaml:"broadcast"`
	// Listen is the address the I-Am come to: 0.0.0.0:47808 unless set,
	// as many devices answer to BACnet's port whatever the Who-Is came
	// from.
	Listen string `yaml:"listen"`
	// Global asks the devices of every network, through the routers, as
	// well as the local ones.
	Global bool `yaml:"global"`
	// Wait is how long the I-Am are taken, 3s unless set.
	Wait            model.Duration `yaml:"wait"`
	RefreshInterval model.Duration `yaml:"refresh_interval"`
	Timeout         model.Duration `yaml:"timeout"`
}

// OPCUAFindServersConfig is an opcua_find_servers source.
type OPCUAFindServersConfig struct {
	// URL is the discovery server's endpoint, opc.tcp://host:port.
	URL             string         `yaml:"url"`
	RefreshInterval model.Duration `yaml:"refresh_interval"`
	Timeout         model.Duration `yaml:"timeout"`
}

// How often the sources ask again: devices are added seldom, and a Who-Is
// reaches every device of the network.
const (
	DefaultBACnetWhoIsRefresh      = 10 * time.Minute
	DefaultOPCUAFindServersRefresh = 5 * time.Minute
)

const (
	defaultBACnetWait   = 3 * time.Second
	defaultBACnetListen = "0.0.0.0:47808"
)

func (b *BACnetWhoIsConfig) check(refresh time.Duration, refreshText string) error {
	if b.Broadcast == "" {
		return errors.New("bacnet_who_is.broadcast is required: the network's broadcast address, such as 192.168.10.255")
	}
	if _, err := hostPort(b.Broadcast, bacnetwire.Port); err != nil {
		return fmt.Errorf("bacnet_who_is.broadcast: %w", err)
	}
	if b.Listen == "" {
		b.Listen = defaultBACnetListen
	}
	if _, err := hostPort(b.Listen, bacnetwire.Port); err != nil {
		return fmt.Errorf("bacnet_who_is.listen: %w", err)
	}
	if b.Wait == 0 {
		b.Wait = model.Duration(defaultBACnetWait)
	}
	timeout := time.Duration(b.Timeout)
	if timeout == 0 {
		timeout = min(DefaultDiscoveryTimeout, refresh)
	}
	if b.Wait < 0 || time.Duration(b.Wait) >= timeout {
		return fmt.Errorf("bacnet_who_is.wait %s must be positive and shorter than its timeout, %s", time.Duration(b.Wait), timeout)
	}
	return discovery.CheckTimeout("bacnet_who_is", b.Timeout, refresh, refreshText)
}

func (o *OPCUAFindServersConfig) check(refresh time.Duration, refreshText string) error {
	u, err := url.Parse(o.URL)
	if err != nil || u.Scheme != "opc.tcp" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("opcua_find_servers.url %q must be opc.tcp://host:port of a discovery server, without credentials, query or fragment", o.URL)
	}
	return discovery.CheckTimeout("opcua_find_servers", o.Timeout, refresh, refreshText)
}

// hostPort is address as host:port, port when it names none.
func hostPort(address string, port int) (string, error) {
	if _, _, err := net.SplitHostPort(address); err == nil {
		return address, nil
	}
	if net.ParseIP(strings.Trim(address, "[]")) == nil && strings.Contains(address, ":") {
		return "", fmt.Errorf("%q is not host or host:port", address)
	}
	return net.JoinHostPort(strings.Trim(address, "[]"), strconv.Itoa(port)), nil
}

// refreshBACnet broadcasts a Who-Is and takes the I-Am that come within
// b's wait, as targets with their labels, the labels mapping applied.
// More than limit is refused.
func refreshBACnet(ctx context.Context, b *BACnetWhoIsConfig, mapping map[string]string, limit int, timeout time.Duration) ([]discovered, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	broadcast, _ := hostPort(b.Broadcast, bacnetwire.Port)
	to, err := net.ResolveUDPAddr("udp", broadcast)
	if err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	conn, err := lc.ListenPacket(ctx, "udp", b.Listen)
	if err != nil {
		return nil, fmt.Errorf("listening for I-Am at %s: %w", b.Listen, err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.WriteTo(bacnetwire.WhoIs(0, 0, b.Global), to); err != nil {
		return nil, fmt.Errorf("sending the Who-Is to %s: %w", broadcast, err)
	}
	until := time.Now().Add(time.Duration(b.Wait))
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(until) {
		until = deadline
	}
	_ = conn.SetReadDeadline(until)
	found := map[string]discovered{}
	buf := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFrom(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			return nil, err
		}
		iAm, ok := bacnetwire.ParseIAm(buf[:n])
		if !ok {
			continue
		}
		address := from.String()
		target := "bacnet://" + address
		if iAm.From.Routed() {
			target += "/" + iAm.From.String()
		}
		if _, seen := found[target]; seen {
			continue
		}
		if len(found) == limit {
			return nil, fmt.Errorf("more than the %d devices max_targets allows answered", limit)
		}
		network, mac := "", ""
		if iAm.From.Routed() {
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
		found[target] = discovered{Address: target, Labels: discovery.MapLabels(labels, mapping)}
	}
	return sortedFound(found), nil
}

// refreshOPCUA asks o's discovery server for its servers: each opc.tcp
// discovery URL of a server a target, with its labels, the labels mapping
// applied. More than limit is refused.
func refreshOPCUA(ctx context.Context, o *OPCUAFindServersConfig, mapping map[string]string, limit int, timeout time.Duration) ([]discovered, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	u, _ := url.Parse(o.URL)
	address, _ := hostPort(u.Host, 4840)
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
	found := map[string]discovered{}
	for _, s := range servers {
		kind, ok := types[s.ApplicationType]
		if !ok {
			continue // a client or a discovery server
		}
		for _, discoveryURL := range s.DiscoveryURLs {
			if !strings.HasPrefix(discoveryURL, "opc.tcp://") {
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
			found[discoveryURL] = discovered{Address: discoveryURL, Labels: discovery.MapLabels(labels, mapping)}
		}
	}
	return sortedFound(found), nil
}

func sortedFound(found map[string]discovered) []discovered {
	out := make([]discovered, 0, len(found))
	for _, k := range slices.Sorted(maps.Keys(found)) {
		out = append(out, found[k])
	}
	return out
}
