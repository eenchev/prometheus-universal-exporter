package gnmi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The interoperability test runs the gnmi request type against gnmi_target,
// the gNMI reference target of google/gnxi: a server written independently
// of this package, with its own protobuf code generated from gNMI's .proto
// files and a device modelled by ygot from OpenConfig's YANG. The stand-in
// devices of gnmi_test.go answer with what this package's own encoder
// writes, so they cannot show that it reads what another implementation
// sends, or that another implementation reads what it asks.
//
// It is opt-in, as the live SQL tests are: PUE_TEST_GNMI_TARGET names the
// gnmi_target binary, which `make test-gnmi-interop` builds at the version
// the Makefile pins (GNXI_VERSION) and runs it with, and without it the test
// is skipped. The target runs on 127.0.0.1: nothing outside the machine is
// asked. CI runs it in the workflow gnmi-interop.yml, on demand and weekly,
// and not on every push (docs/GNMI.md, Interoperability).
//
// gnmi_target serves Get with JSON and JSON_IETF only, refuses a Get of any
// data type but ALL, requires a client certificate signed by its CA, and
// checks the username and password metadata. It matches paths exactly: a
// wildcard key is looked up as a key named "*", which it reports as not
// found, so a wildcard is tested for the failure it gives, not for data.
func TestInteropGNMI(t *testing.T) {
	binary := os.Getenv("PUE_TEST_GNMI_TARGET")
	if binary == "" {
		t.Skip("PUE_TEST_GNMI_TARGET names no gnmi_target binary; run make test-gnmi-interop")
	}
	dir := t.TempDir()
	pki := writeInteropPKI(t, dir)
	config := filepath.Join(dir, "device.json")
	if err := os.WriteFile(config, []byte(interopDevice), 0o600); err != nil {
		t.Fatal(err)
	}
	passwordFile := filepath.Join(dir, "password")
	if err := os.WriteFile(passwordFile, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr := startGNMITarget(t, binary, "-config", config, "-ca", pki.ca, "-cert", pki.serverCert, "-key", pki.serverKey, "-username", "monitor", "-password", "s3cret")

	// The request every case starts from: TLS verified against the custom
	// CA, the client's certificate, and the account.
	secure := func() model.RequestConfig {
		return model.RequestConfig{
			TLS:          model.TLSConfig{CAFile: pki.ca, CertFile: pki.clientCert, KeyFile: pki.clientKey},
			Username:     "monitor",
			PasswordFile: passwordFile,
		}
	}
	leaves := func(t *testing.T, doc map[string]any) map[string]string {
		t.Helper()
		out := map[string]string{}
		updates, _ := doc["updates"].([]any)
		for _, u := range updates {
			u := u.(map[string]any)
			value, _ := json.Marshal(u["value"])
			keys, _ := json.Marshal(u["keys"])
			out[u["path"].(string)] = string(keys) + " = " + string(value)
		}
		return out
	}

	t.Run("json_ietf of a nested path with list keys", func(t *testing.T) {
		c := collectorOf(t, GNMIConfig{Paths: []string{"/system/openflow/controllers/controller[name=main]/connections/connection[aux-id=0]/state"}}, secure())
		doc, _, err := scrape(t, c, "grpcs://"+addr)
		if err != nil {
			t.Fatal(err)
		}
		got := leaves(t, doc)
		for path, want := range map[string]string{
			"/system/openflow/controllers/controller[name=main]/connections/connection[aux-id=0]/state/address":   `{"aux-id":"0","name":"main"} = "192.0.2.10"`,
			"/system/openflow/controllers/controller[name=main]/connections/connection[aux-id=0]/state/port":      `{"aux-id":"0","name":"main"} = 6633`,
			"/system/openflow/controllers/controller[name=main]/connections/connection[aux-id=0]/state/transport": `{"aux-id":"0","name":"main"} = "TLS"`,
		} {
			if got[path] != want {
				t.Errorf("%s is %q, want %q; the leaves are %v", path, got[path], want, got)
			}
		}
	})

	t.Run("json_ietf of a container holding lists", func(t *testing.T) {
		c := collectorOf(t, GNMIConfig{Paths: []string{"/interfaces"}, Encoding: "json_ietf"}, secure())
		doc, _, err := scrape(t, c, addr)
		if err != nil {
			t.Fatal(err)
		}
		got := leaves(t, doc)
		for path, want := range map[string]string{
			"/interfaces/interface[name=eth0]/config/mtu":         `{"name":"eth0"} = 9000`,
			"/interfaces/interface[name=eth0]/config/description": `{"name":"eth0"} = "uplink"`,
			"/interfaces/interface[name=eth1]/config/enabled":     `{"name":"eth1"} = false`,
		} {
			if got[path] != want {
				t.Errorf("%s is %q, want %q; the leaves are %v", path, got[path], want, got)
			}
		}
	})

	t.Run("json with a prefix", func(t *testing.T) {
		c := collectorOf(t, GNMIConfig{Prefix: "/system", Paths: []string{"/config", "/openflow/agent/config"}, Encoding: "json"}, secure())
		doc, _, err := scrape(t, c, addr)
		if err != nil {
			t.Fatal(err)
		}
		got := leaves(t, doc)
		for path, want := range map[string]string{
			"/system/config/hostname":                    `{} = "interop-1"`,
			"/system/openflow/agent/config/datapath-id":  `{} = "00:16:3e:00:00:00:00:00"`,
			"/system/openflow/agent/config/failure-mode": `{} = "SECURE"`,
		} {
			if got[path] != want {
				t.Errorf("%s is %q, want %q; the leaves are %v", path, got[path], want, got)
			}
		}
		if doc["notifications"] != float64(2) {
			t.Errorf("%v notifications, want one for each of the two paths", doc["notifications"])
		}
	})

	t.Run("a leaf as a scalar typed value", func(t *testing.T) {
		c := collectorOf(t, GNMIConfig{Paths: []string{"/interfaces/interface[name=eth0]/config/mtu", "/system/config/hostname"}}, secure())
		doc, _, err := scrape(t, c, addr)
		if err != nil {
			t.Fatal(err)
		}
		got := leaves(t, doc)
		if got["/interfaces/interface[name=eth0]/config/mtu"] != `{"name":"eth0"} = 9000` || got["/system/config/hostname"] != `{} = "interop-1"` {
			t.Errorf("the leaves are %v", got)
		}
	})

	// Each failure says what the device answered, and what to check.
	for _, c := range []struct {
		name   string
		config GNMIConfig
		change func(*model.RequestConfig)
		want   []string
	}{
		{name: "an encoding the device does not serve", config: GNMIConfig{Paths: []string{"/system"}, Encoding: "proto"}, want: []string{"UNIMPLEMENTED", "unsupported encoding: PROTO", "not in the encoding asked"}},
		{name: "a data type the device does not serve", config: GNMIConfig{Paths: []string{"/system"}, DataType: "state"}, want: []string{"UNIMPLEMENTED", "unsupported request type: STATE"}},
		{name: "a path the device does not have", config: GNMIConfig{Paths: []string{"/system/openflow/controllers/controller[name=backup]"}}, want: []string{"NOT_FOUND", "check request.paths and prefix"}},
		{name: "a wildcard key, which the device does not expand", config: GNMIConfig{Paths: []string{"/interfaces/interface[name=*]/config"}}, want: []string{"NOT_FOUND"}},
		{name: "a wrong password", config: GNMIConfig{Paths: []string{"/system"}}, change: func(r *model.RequestConfig) {
			r.PasswordFile = filepath.Join(dir, "wrong")
			if err := os.WriteFile(r.PasswordFile, []byte("nope"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, want: []string{"PERMISSION_DENIED", `not authorized with "monitor`}},
		{name: "no client certificate", config: GNMIConfig{Paths: []string{"/system"}}, change: func(r *model.RequestConfig) {
			r.TLS.CertFile, r.TLS.KeyFile = "", ""
			// Under TLS 1.3 the device refuses the handshake after the
			// client has finished it, so the client may see the refusal or
			// only the connection closed: either is UNAVAILABLE.
		}, want: []string{"UNAVAILABLE"}},
		{name: "a CA that does not vouch for the device", config: GNMIConfig{Paths: []string{"/system"}}, change: func(r *model.RequestConfig) {
			r.TLS.CAFile = writeInteropPKI(t, t.TempDir()).ca
		}, want: []string{"certificate signed by unknown authority"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			request := secure()
			if c.change != nil {
				c.change(&request)
			}
			_, _, err := scrape(t, collectorOf(t, c.config, request), addr)
			if err == nil {
				t.Fatal("the scrape succeeded")
			}
			for _, want := range c.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%v, want it to say %q", err, want)
				}
			}
		})
	}
}

// interopDevice is gnmi_target's startup configuration, in IETF JSON: two
// interfaces, a list keyed by name, and an OpenFlow controller with a
// connection, a list keyed by aux-id inside a list keyed by name.
const interopDevice = `{
  "openconfig-interfaces:interfaces": {
    "interface": [
      {"name": "eth0", "config": {"name": "eth0", "mtu": 9000, "description": "uplink", "enabled": true}},
      {"name": "eth1", "config": {"name": "eth1", "enabled": false}}
    ]
  },
  "openconfig-system:system": {
    "config": {"hostname": "interop-1"},
    "openconfig-openflow:openflow": {
      "agent": {"config": {"datapath-id": "00:16:3e:00:00:00:00:00", "failure-mode": "SECURE"}},
      "controllers": {
        "controller": [
          {
            "name": "main",
            "config": {"name": "main"},
            "connections": {
              "connection": [
                {
                  "aux-id": 0,
                  "config": {"aux-id": 0, "address": "192.0.2.10", "port": 6633, "transport": "TLS"},
                  "state": {"aux-id": 0, "address": "192.0.2.10", "port": 6633, "transport": "TLS"}
                }
              ]
            }
          }
        ]
      }
    }
  }
}`

// interopPKI is the files of a CA, a certificate it signs for the device at
// 127.0.0.1 and one it signs for the client.
type interopPKI struct {
	ca, serverCert, serverKey, clientCert, clientKey string
}

func writeInteropPKI(t *testing.T, dir string) interopPKI {
	t.Helper()
	write := func(name, kind string, der []byte) string {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	now := time.Now()
	caKey := key()
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "interop CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leaf := func(serial int64, name string, usage x509.ExtKeyUsage) (certFile, keyFile string) {
		k := key()
		template := &x509.Certificate{
			SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name},
			NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
		}
		if usage == x509.ExtKeyUsageServerAuth {
			template.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)}
		}
		der, err := x509.CreateCertificate(rand.Reader, template, ca, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return write(name+".crt", "CERTIFICATE", der), write(name+".key", "EC PRIVATE KEY", keyDER)
	}
	p := interopPKI{ca: write("ca.crt", "CERTIFICATE", caDER)}
	p.serverCert, p.serverKey = leaf(2, "device", x509.ExtKeyUsageServerAuth)
	p.clientCert, p.clientKey = leaf(3, "client", x509.ExtKeyUsageClientAuth)
	return p
}

// startGNMITarget runs gnmi_target on a free port of 127.0.0.1 with the
// given flags and returns its address once it accepts connections.
func startGNMITarget(t *testing.T, binary string, flags ...string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	var output strings.Builder
	cmd := exec.Command(binary, slices.Concat([]string{"-bind_address", addr, "-logtostderr"}, flags)...)
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	exited := make(chan struct{})
	go func() { waitErr = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
		if t.Failed() {
			t.Logf("gnmi_target's log:\n%s", output.String())
		}
	})
	deadline := time.Now().Add(30 * time.Second)
	for {
		select {
		case <-exited:
			t.Fatalf("gnmi_target exited: %v\n%s", waitErr, output.String())
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = conn.Close()
			return addr
		}
		if time.Now().After(deadline) {
			t.Fatalf("gnmi_target did not listen on %s: %v\n%s", addr, err, output.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}
