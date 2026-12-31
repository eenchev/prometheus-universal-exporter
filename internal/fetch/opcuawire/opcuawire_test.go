package opcuawire

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"reflect"
	"slices"
	"strconv"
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

// A server that never answers the CloseSession holds Close no longer than
// a second, though the scrape's deadline is far off: the values are read
// by then.
func TestCloseWaitsBrieflyForAServerThatNeverAnswers(t *testing.T) {
	s := standIn(t, func(s *StandIn) { s.SilentClose = true })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	session, err := Connect(ctx, dial(t, s.Addr), Config{EndpointURL: s.URL, Security: Security{Policy: PolicyNone, Mode: ModeNone}})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := ParseNodeID("ns=2;s=Temperature")
	if values, err := session.Read(ctx, []NodeID{id}); err != nil || values[0].Value != 21.5 {
		t.Fatalf("values %v, err %v", values, err)
	}
	start := time.Now()
	closed := make(chan struct{})
	go func() {
		session.Close(ctx)
		close(closed)
	}()
	select {
	case <-closed:
		if took := time.Since(start); took < closeWait/2 {
			t.Errorf("Close took %s; the stand-in should have been waited for", took)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close still waits for the CloseSession response after 10s")
	}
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
	if _, err := readAll(t, s, Config{}); err == nil || !strings.Contains(err.Error(), "does not take an anonymous login") {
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

// A forged reply cannot make the client allocate past what it holds: an
// array of Null values, which take no bytes, is refused, and so is a count
// of results other than the nodes asked, before any is read.
func TestForgedLengthsAreRefusedBeforeTheyAreAllocated(t *testing.T) {
	var e encoder
	e.u8(0x80).i32(1 << 20).raw(make([]byte, 1<<20))
	d := newDecoder(e.bytes())
	if v, err := d.variant(0); err == nil || v != nil {
		t.Errorf("an array of 1M Nulls: %T, %v", v, err)
	}
	for _, empty := range []int32{0, -1} {
		var e encoder
		e.u8(0x80).i32(empty)
		if v, err := newDecoder(e.bytes()).variant(0); err != nil || (empty == 0) != (v != nil) {
			t.Errorf("an array of %d Nulls: %#v, %v", empty, v, err)
		}
	}

	e = encoder{}
	e.i32(1 << 20).raw(make([]byte, 1<<20)).i32(0)
	values, err := newDecoder(e.bytes()).dataValues(2)
	if err == nil || err.Error() != "the server answered 1048576 values to 2 nodes asked" || values != nil {
		t.Errorf("%d values, %v", len(values), err)
	}
}

// tampered is a connection whose first chunk of kind from the server has
// the last byte of its signature changed on the way.
type tampered struct {
	net.Conn
	kind    string
	pending []byte
	done    bool
}

func (c *tampered) Read(b []byte) (int, error) {
	if len(c.pending) == 0 {
		head := make([]byte, 8)
		if _, err := io.ReadFull(c.Conn, head); err != nil {
			return 0, err
		}
		chunk := make([]byte, binary.LittleEndian.Uint32(head[4:]))
		copy(chunk, head)
		if _, err := io.ReadFull(c.Conn, chunk[8:]); err != nil {
			return 0, err
		}
		if !c.done && string(head[:3]) == c.kind {
			chunk[len(chunk)-1] ^= 0x01
			c.done = true
		}
		c.pending = chunk
	}
	n := copy(b, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

// A secured channel refuses a chunk changed on the way: the server's
// OpenSecureChannel, encrypted to the exporter's key, and a message, signed
// with the channel's, in either mode.
func TestASecuredChannelRefusesAChunkChangedOnTheWay(t *testing.T) {
	s := standIn(t, func(s *StandIn) { s.Secure = true })
	endpoints, err := GetEndpoints(context.Background(), dial(t, s.Addr), s.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	key, certificate, _ := SelfSigned("urn:exporter:test")
	for _, c := range []struct {
		kind string
		mode Mode
		want string
	}{
		{"OPN", ModeSign, "the message does not decrypt with the exporter's key"},
		{"MSG", ModeSign, "a message whose signature does not verify"},
		{"MSG", ModeSignAndEncrypt, "CreateSession: a message whose signature does not verify"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		peer := endpoints[1].Certificate
		if c.mode == ModeSignAndEncrypt {
			peer = endpoints[2].Certificate
		}
		_, err := Connect(ctx, &tampered{Conn: dial(t, s.Addr), kind: c.kind}, Config{
			EndpointURL:      s.URL,
			Security:         Security{Policy: PolicyBasic256Sha256, Mode: c.mode, Certificate: certificate, Key: key, Peer: peer},
			CheckCertificate: func([]byte) error { return nil },
		})
		cancel()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s changed, mode %s: %v, want %q", c.kind, c.mode, err, c.want)
		}
	}
}

// nodeIDs parses nodes.
func nodeIDs(t *testing.T, nodes ...string) []NodeID {
	t.Helper()
	var out []NodeID
	for _, n := range nodes {
		id, err := ParseNodeID(n)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// connect opens a session of policy None with s, which the test closes.
func connect(t *testing.T, s *StandIn) *Session {
	t.Helper()
	session, err := Connect(context.Background(), dial(t, s.Addr), Config{EndpointURL: s.URL, Security: Security{Policy: PolicyNone, Mode: ModeNone}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(context.Background()) })
	return session
}

// A Read longer than one chunk is sent in several, plain, signed and
// encrypted, and one longer than the server says it takes is not sent
// whole.
func TestALongReadIsSentInChunks(t *testing.T) {
	long := func(i int) string { return "ns=2;s=" + strings.Repeat("Line/", 100) + strconv.Itoa(i) }
	var nodes []string
	for i := range 400 {
		nodes = append(nodes, long(i))
	}
	most := 0
	configure := func(s *StandIn) {
		s.Secure = true
		s.Value = func(node string) (any, bool) {
			i, err := strconv.Atoi(node[strings.LastIndexByte(node, '/')+1:])
			return float64(i), err == nil && node == long(i)
		}
		s.Refuse = func(nodes []string) uint32 {
			most = max(most, len(nodes))
			return 0
		}
	}
	s := standIn(t, configure)
	key, certificate, err := SelfSigned("urn:exporter:test")
	if err != nil {
		t.Fatal(err)
	}
	check := func(s *StandIn, security Security, want int) {
		t.Helper()
		most = 0
		ctx := context.Background()
		session, err := Connect(ctx, dial(t, s.Addr), Config{EndpointURL: s.URL, Security: security, ApplicationURI: "urn:exporter:test", CheckCertificate: func([]byte) error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		values, err := session.Read(ctx, nodeIDs(t, nodes...))
		session.Close(ctx)
		if err != nil || len(values) != len(nodes) {
			t.Fatalf("%s: %d values, %v", security.Mode, len(values), err)
		}
		for i, v := range values {
			if v.Value != float64(i) {
				t.Fatalf("%s: value %d is %v (%s)", security.Mode, i, v.Value, StatusName(v.Status))
			}
		}
		if most != want {
			t.Errorf("%s: the longest Read asked for %d nodes, want %d", security.Mode, most, want)
		}
	}
	check(s, Security{Policy: PolicyNone, Mode: ModeNone}, 400)
	for _, mode := range []Mode{ModeSign, ModeSignAndEncrypt} {
		check(s, Security{Policy: PolicyBasic256Sha256, Mode: mode, Certificate: certificate, Key: key, Peer: s.Certificate}, 400)
	}
	small := standIn(t, func(s *StandIn) { configure(s); s.MaxMessage = 120_000 })
	check(small, Security{Policy: PolicyNone, Mode: ModeNone}, 200)
}

// A server that refuses a Read for the number of its nodes is asked for
// fewer, at once by the session's next Read; one that refuses it for a value
// it cannot write is asked again without it, down to that node alone, whose
// status is the refusal's.
func TestARefusedReadIsMadeAgainInHalves(t *testing.T) {
	reads := 0
	s := standIn(t, func(s *StandIn) {
		s.Refuse = func(nodes []string) uint32 {
			reads++
			if len(nodes) > 2 {
				return 0x80100000 // BadTooManyOperations
			}
			return 0
		}
	})
	session := connect(t, s)
	nodes := nodeIDs(t, "ns=2;s=Temperature", "ns=2;s=Running", "i=2261", "ns=2;i=7", "ns=2;s=Phases", "ns=2;s=Missing")
	for i, want := range []int{6, 3} {
		reads = 0
		values, err := session.Read(context.Background(), nodes)
		if err != nil || len(values) != len(nodes) {
			t.Fatalf("%d values, %v", len(values), err)
		}
		checkValues(t, values)
		if reads != want {
			t.Errorf("read %d asked %d times, want %d", i, reads, want)
		}
	}

	unwritable := standIn(t, func(s *StandIn) {
		s.Refuse = func(nodes []string) uint32 {
			reads++
			if slices.Contains(nodes, "ns=2;s=Running") {
				return 0x80080000 // BadEncodingLimitsExceeded
			}
			return 0
		}
	})
	values, err := connect(t, unwritable).Read(context.Background(), nodes)
	if err != nil || len(values) != len(nodes) {
		t.Fatalf("%d values, %v", len(values), err)
	}
	if values[1].Status != 0x80080000 || values[1].Value != nil {
		t.Errorf("the refused node: %v %s", values[1].Value, StatusName(values[1].Status))
	}
	values[1] = DataValue{Value: true}
	checkValues(t, values)
}

// A server that refuses every Read is not asked for each node, and a
// refusal that is not about what was asked for fails the Read at once.
func TestAReadRefusedWhateverItAsksEnds(t *testing.T) {
	reads, status := 0, uint32(0x80060000) // BadEncodingError
	s := standIn(t, func(s *StandIn) {
		s.Refuse = func([]string) uint32 {
			reads++
			return status
		}
	})
	session := connect(t, s)
	var nodes []string
	for i := range 1000 {
		nodes = append(nodes, "ns=2;i="+strconv.Itoa(i))
	}
	values, err := session.Read(context.Background(), nodeIDs(t, nodes...))
	if err != nil || len(values) != 1000 || !Bad(values[0].Status) || !Bad(values[999].Status) {
		t.Fatalf("%d values, %v", len(values), err)
	}
	if want := 2*maxReadSplits + 1; reads != want {
		t.Errorf("%d Reads, want %d", reads, want)
	}
	reads, status = 0, 0x800B0000 // BadServiceUnsupported
	if _, err := session.Read(context.Background(), nodeIDs(t, nodes...)); err == nil || reads != 1 {
		t.Errorf("%d Reads, %v", reads, err)
	}
}
