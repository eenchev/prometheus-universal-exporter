package opcuawire

import (
	"context"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func standIn(t *testing.T, configure func(*StandIn)) *StandIn {
	return NewStandIn(t, func(s *StandIn) {
		s.Values = map[string]any{"ns=2;s=Temperature": 21.5, "ns=2;s=Running": true, "i=2261": "stand-in", "ns=2;i=7": int32(-3), "ns=2;s=Phases": []float64{230, 231}}
		if configure != nil {
			configure(s)
		}
	})
}

// readAll connects as cfg says and reads the stand-in's nodes.
func readAll(t *testing.T, s *StandIn, cfg Config) ([]DataValue, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg.EndpointURL = s.URL
	if cfg.CheckCertificate == nil {
		cfg.CheckCertificate = func([]byte) error { return nil }
	}
	session, err := Connect(ctx, dial(t, s.Addr), cfg)
	if err != nil {
		return nil, err
	}
	defer session.Close(ctx)
	var nodes []NodeID
	for _, n := range []string{"ns=2;s=Temperature", "ns=2;s=Running", "i=2261", "ns=2;i=7", "ns=2;s=Phases", "ns=2;s=Missing"} {
		id, err := ParseNodeID(n)
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, id)
	}
	return session.Read(ctx, nodes)
}

func checkValues(t *testing.T, values []DataValue) {
	t.Helper()
	want := []any{21.5, true, "stand-in", int32(-3), []any{float64(230), float64(231)}, nil}
	for i, v := range values {
		if !reflect.DeepEqual(v.Value, want[i]) || Bad(v.Status) != (i == 5) {
			t.Errorf("value %d: %#v %s, want %#v", i, v.Value, StatusName(v.Status), want[i])
		}
	}
	if values[5].Status != 0x80340000 {
		t.Errorf("a node it has not: %s", StatusName(values[5].Status))
	}
}

// Over a channel of policy None, an anonymous session reads each node's
// value, and a node the server has not is BadNodeIdUnknown.
func TestASessionOfPolicyNoneReads(t *testing.T) {
	s := standIn(t, nil)
	values, err := readAll(t, s, Config{Security: Security{Policy: PolicyNone, Mode: ModeNone}})
	if err != nil {
		t.Fatal(err)
	}
	checkValues(t, values)
}

// Over Basic256Sha256, signed and signed and encrypted, a session logs in
// with a user name, its password encrypted for the server's certificate;
// the server's certificate goes to CheckCertificate, and a wrong password
// is refused.
func TestASessionOfBasic256Sha256Reads(t *testing.T) {
	s := standIn(t, func(s *StandIn) {
		s.Secure, s.NoAnonymous, s.User, s.Password = true, true, "monitor", "s3cret"
	})
	endpoints, err := GetEndpoints(context.Background(), dial(t, s.Addr), s.URL, nil)
	if err != nil || len(endpoints) != 3 {
		t.Fatalf("%d endpoints, %v", len(endpoints), err)
	}
	key, certificate, err := SelfSigned("urn:exporter:test")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []Mode{ModeSign, ModeSignAndEncrypt} {
		checked := 0
		cfg := Config{
			Security:       Security{Policy: PolicyBasic256Sha256, Mode: mode, Certificate: certificate, Key: key, Peer: endpoints[1].Certificate},
			ApplicationURI: "urn:exporter:test", User: "monitor", Password: "s3cret",
			CheckCertificate: func([]byte) error { checked++; return nil },
		}
		values, err := readAll(t, s, cfg)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		checkValues(t, values)
		if checked == 0 {
			t.Errorf("%s: the server's certificate was not checked", mode)
		}
		cfg.Password = "wrong"
		var status *StatusError
		if _, err := readAll(t, s, cfg); !errors.As(err, &status) || status.Code != 0x80210000 {
			t.Errorf("%s, a wrong password: %v", mode, err)
		}
	}
	untrusted := Config{
		Security:         Security{Policy: PolicyBasic256Sha256, Mode: ModeSign, Certificate: certificate, Key: key, Peer: endpoints[1].Certificate},
		CheckCertificate: func([]byte) error { return errors.New("untrusted") },
	}
	if _, err := readAll(t, s, untrusted); err == nil || !strings.Contains(err.Error(), "untrusted") {
		t.Errorf("an untrusted server: %v", err)
	}
	if _, err := readAll(t, s, Config{}); err == nil || !strings.Contains(err.Error(), "takes no an anonymous login") && !strings.Contains(err.Error(), "anonymous") {
		t.Errorf("an anonymous login to a server that takes none: %v", err)
	}
}

// FindServers answers the servers a discovery server knows.
func TestFindServers(t *testing.T) {
	s := standIn(t, func(s *StandIn) {
		s.Servers = []Server{{ApplicationURI: "urn:plc1", ApplicationName: "PLC 1", DiscoveryURLs: []string{"opc.tcp://plc1:4840"}}}
	})
	servers, err := FindServers(context.Background(), dial(t, s.Addr), s.URL, nil)
	if err != nil || len(servers) != 1 || servers[0].ApplicationName != "PLC 1" || servers[0].DiscoveryURLs[0] != "opc.tcp://plc1:4840" {
		t.Errorf("%+v %v", servers, err)
	}
}

// A node ID is read and written as OPC UA writes it.
func TestNodeIDs(t *testing.T) {
	for _, s := range []string{"i=2258", "ns=2;s=Line 1/Temp", "ns=3;g=72962b91-fa75-4ae6-8d28-b404dc7daf63", "ns=1;b=dG9rZW4=", "ns=7;i=70000"} {
		n, err := ParseNodeID(s)
		if err != nil || n.String() != s {
			t.Errorf("%q: %q %v", s, n.String(), err)
		}
		var e encoder
		e.nodeID(n)
		if back := newDecoder(e.bytes()).nodeID(); back.String() != s {
			t.Errorf("%q encoded and read back: %q", s, back.String())
		}
	}
	for _, bad := range []string{"", "x=1", "ns=70000;i=1", "i=-1", "s=", "g=1234", "Temperature"} {
		if _, err := ParseNodeID(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// recorded is a connection that keeps what it reads and writes.
type recorded struct {
	net.Conn
	seen []byte
}

func (r *recorded) Read(b []byte) (int, error) {
	n, err := r.Conn.Read(b)
	r.seen = append(r.seen, b[:n]...)
	return n, err
}

func (r *recorded) Write(b []byte) (int, error) {
	r.seen = append(r.seen, b...)
	return r.Conn.Write(b)
}

// Signed and encrypted, nothing of the session is on the wire as it is:
// not the user, not a node, not a value.
func TestSignAndEncryptHidesTheSession(t *testing.T) {
	s := standIn(t, func(s *StandIn) { s.Secure, s.User, s.Password = true, "monitor", "s3cret" })
	endpoints, err := GetEndpoints(context.Background(), dial(t, s.Addr), s.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	key, certificate, _ := SelfSigned("urn:exporter:test")
	conn := &recorded{Conn: dial(t, s.Addr)}
	ctx := context.Background()
	session, err := Connect(ctx, conn, Config{
		EndpointURL: s.URL,
		Security:    Security{Policy: PolicyBasic256Sha256, Mode: ModeSignAndEncrypt, Certificate: certificate, Key: key, Peer: endpoints[2].Certificate},
		User:        "monitor", Password: "s3cret",
		CheckCertificate: func([]byte) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	node, _ := ParseNodeID("ns=2;s=Temperature")
	values, err := session.Read(ctx, []NodeID{node})
	if err != nil || values[0].Value != 21.5 {
		t.Fatalf("%v %v", values, err)
	}
	for _, secret := range []string{"monitor", "s3cret", "Temperature", "prometheus-universal-exporter"} {
		if strings.Contains(string(conn.seen), secret) {
			t.Errorf("%q is on the wire", secret)
		}
	}
}
