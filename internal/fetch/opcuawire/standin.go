package opcuawire

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// TB is what a stand-in needs of a test: testing.TB's part.
type TB interface {
	Helper()
	Fatal(args ...any)
	Cleanup(func())
}

// StandIn is a stand-in OPC UA server for the tests of the opcua type and
// of the allocator's opcua_find_servers source, and for the demo's fake
// packing lines (demo/feed), on a TCP port of 127.0.0.1: Addr when it is
// set, a free one otherwise. It offers an endpoint of policy None and, with Secure, the
// two of Basic256Sha256, with its own certificate (Certificate, DER). It
// takes an anonymous login unless NoAnonymous, and User with Password,
// encrypted by Basic256Sha256. Its address space is Values, by node ID as
// NodeID.String writes it: a float64, a bool, a string, an int32 or a list
// of float64; another node is BadNodeIdUnknown. With Value, a node is read
// from it at each Read, so its value can change; Values is then unused.
// FindServers answers
// Servers. Sessions counts the sessions activated. With SilentClose it
// never answers a CloseSession. Refuse is asked at each Read, with its
// nodes, for the status the whole Read is refused with, 0 to answer it.
// MaxMessage is the longest request it says it takes.
type StandIn struct {
	Addr        string
	URL         string
	Certificate []byte
	Secure      bool
	NoAnonymous bool
	SilentClose bool
	// SessionTimeout and ChannelLifetime are what the server revises a
	// session's timeout and a channel's lifetime to, the longest it takes
	// when left out. A session ends that long after its last request.
	SessionTimeout  time.Duration
	ChannelLifetime time.Duration
	User            string
	Password        string
	Values          map[string]any
	Value           func(node string) (any, bool)
	Servers         []Server
	Refuse          func(nodes []string) uint32
	MaxMessage      uint32

	key      *rsa.PrivateKey
	mu       sync.Mutex
	sessions int
	closed   int
}

// NewStandIn starts a stand-in, as configure set it, which the test's
// cleanup stops.
func NewStandIn(t TB, configure func(*StandIn)) *StandIn {
	t.Helper()
	s := &StandIn{Values: map[string]any{}}
	if configure != nil {
		configure(s)
	}
	key, der, err := SelfSigned("urn:stand-in:server")
	if err != nil {
		t.Fatal(err)
	}
	s.key, s.Certificate = key, der
	var lc net.ListenConfig
	addr := "127.0.0.1:0"
	if s.Addr != "" {
		addr = s.Addr
	}
	listener, err := lc.Listen(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	s.Addr = listener.Addr().String()
	s.URL = "opc.tcp://" + s.Addr
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				s.serve(conn)
			}()
		}
	}()
	return s
}

// Sessions is how many sessions were activated.
func (s *StandIn) Sessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions
}

// Closed is how many sessions were closed.
func (s *StandIn) Closed() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// SelfSigned makes an RSA key of 2048 bits and a certificate of it naming
// uri, as an OPC UA application's is, for a test.
func SelfSigned(uri string) (*rsa.PrivateKey, []byte, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, err
	}
	u, err := url.Parse(uri)
	if err != nil {
		return nil, nil, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "stand-in"}, URIs: []*url.URL{u},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"localhost"},
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageDataEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	return key, der, err
}

// endpoints are the stand-in's endpoints.
func (s *StandIn) endpoints() []Endpoint {
	var tokens []UserToken
	if !s.NoAnonymous {
		tokens = append(tokens, UserToken{PolicyID: "anonymous", Type: 0})
	}
	if s.User != "" {
		tokens = append(tokens, UserToken{PolicyID: "username", Type: 1, Policy: PolicyBasic256Sha256})
	}
	out := []Endpoint{{URL: s.URL, Certificate: s.Certificate, Mode: ModeNone, Policy: PolicyNone, Tokens: tokens}}
	if s.Secure {
		for _, mode := range []Mode{ModeSign, ModeSignAndEncrypt} {
			out = append(out, Endpoint{URL: s.URL, Certificate: s.Certificate, Mode: mode, Policy: PolicyBasic256Sha256, Tokens: tokens})
		}
	}
	return out
}

// writeEndpoint writes an EndpointDescription.
func writeEndpoint(e *encoder, ep Endpoint) {
	e.str(ep.URL)
	writeApplication(e, Server{ApplicationURI: "urn:stand-in:server", ApplicationName: "stand-in", DiscoveryURLs: []string{ep.URL}})
	e.bstr(ep.Certificate).u32(uint32(ep.Mode)).str(ep.Policy)
	e.i32(int32(len(ep.Tokens))) // #nosec G115 -- a few
	for _, t := range ep.Tokens {
		e.str(t.PolicyID).u32(t.Type).str("").str("").str(t.Policy)
	}
	e.str("http://opcfoundation.org/UA-Profile/Transport/uatcp-uasc-uabinary").u8(byte(ep.Mode)) // #nosec G115 -- 1 to 3, its security level
}

// writeApplication writes an ApplicationDescription of a server.
func writeApplication(e *encoder, s Server) {
	e.str(s.ApplicationURI).str("").u8(0x02).str(s.ApplicationName).u32(s.ApplicationType).str("").str("")
	e.i32(int32(len(s.DiscoveryURLs))) // #nosec G115 -- a few
	for _, u := range s.DiscoveryURLs {
		e.str(u)
	}
}

func writeResponseHeader(e *encoder, id uint32, handle uint32, status uint32) {
	e.nodeID(NumericNodeID(0, id)).dateTime(time.Now()).u32(handle).u32(status).u8(0).i32(0).nullExt()
}

// readRequestHeader reads past a request's header, and returns its handle.
func readRequestHeader(d *decoder) uint32 {
	d.nodeID()
	d.dateTime()
	handle := d.u32()
	d.u32()
	d.str()
	d.u32()
	d.ext()
	return handle
}

// serve speaks to one client until it closes the channel.
func (s *StandIn) serve(conn net.Conn) {
	c := &channel{conn: conn, r: bufio.NewReader(conn), server: true, sec: Security{Policy: PolicyNone, Mode: ModeNone, Certificate: s.Certificate, Key: s.key}}
	kind, _, _, err := c.readRaw()
	if err != nil || kind != "HEL" {
		return
	}
	var ack encoder
	ack.u32(0).u32(bufferSize).u32(bufferSize).u32(cmp.Or(s.MaxMessage, maxMessage)).u32(0)
	if c.writeRaw("ACK", ack.bytes()) != nil {
		return
	}
	var clientNonce, serverNonce, clientCertificate []byte
	activated, last := false, time.Time{}
	for {
		kind, requestID, body, err := c.readMessage()
		if err != nil || kind == "CLO" {
			return
		}
		d := newDecoder(body)
		id := d.nodeID().Numeric
		handle := readRequestHeader(d)
		var e encoder
		switch id {
		case idOpenChannelReq:
			d.u32()
			d.u32()
			mode := Mode(d.u32())
			clientNonce = d.bstr()
			c.channelID, c.tokenID, c.sec.Mode = 7, 1, mode
			if c.sec.secured() {
				serverNonce = nonce()
				c.local, c.remote = deriveKeys(clientNonce, serverNonce), deriveKeys(serverNonce, clientNonce)
			}
			writeResponseHeader(&e, idOpenChannelResp, handle, 0)
			e.u32(0).u32(c.channelID).u32(c.tokenID).dateTime(time.Now()).u32(uint32(cmp.Or(s.ChannelLifetime, channelLifetime).Milliseconds())).bstr(serverNonce) // #nosec G115 -- a test's
			if c.writeMessage("OPN", requestID, e.bytes()) != nil {
				return
			}
			continue
		case idGetEndpointsReq:
			writeResponseHeader(&e, idGetEndpointsResp, handle, 0)
			endpoints := s.endpoints()
			e.i32(int32(len(endpoints))) // #nosec G115 -- a few
			for _, ep := range endpoints {
				writeEndpoint(&e, ep)
			}
		case idFindServersReq:
			writeResponseHeader(&e, idFindServersResp, handle, 0)
			e.i32(int32(len(s.Servers))) // #nosec G115 -- a few
			for _, server := range s.Servers {
				writeApplication(&e, server)
			}
		case idCreateSessionReq:
			readApplication(d)
			d.str()
			d.str()
			d.str()
			sessionNonce := d.bstr()
			clientCertificate = d.bstr()
			serverNonce = nonce()
			writeResponseHeader(&e, idCreateSessionResp, handle, 0)
			e.nodeID(NumericNodeID(1, 1)).nodeID(NodeID{Namespace: 1, Kind: 'b', Bytes: []byte("token")}).f64(float64(cmp.Or(s.SessionTimeout, sessionTimeout).Milliseconds())).bstr(serverNonce).bstr(s.Certificate)
			endpoints := s.endpoints()
			e.i32(int32(len(endpoints))) // #nosec G115 -- a few
			for _, ep := range endpoints {
				writeEndpoint(&e, ep)
			}
			e.i32(0)
			if c.sec.secured() {
				signature, _ := rsaSign(s.key, clientCertificate, sessionNonce)
				e.str("http://www.w3.org/2001/04/xmldsig-more#rsa-sha256").bstr(signature)
			} else {
				e.str("").bstr(nil)
			}
			e.u32(0)
		case idActivateSessionReq:
			d.str()
			signature := d.bstr()
			d.i32()
			d.i32()
			tokenID, token := d.ext()
			status := s.login(c, tokenID, token, serverNonce, clientCertificate, signature)
			if status == 0 {
				activated, last = true, time.Now()
				s.mu.Lock()
				s.sessions++
				s.mu.Unlock()
			}
			writeResponseHeader(&e, idActivateSessionResp, handle, status)
			e.bstr(nonce()).i32(0).i32(0)
		case idReadReq:
			if !activated || s.SessionTimeout > 0 && time.Since(last) > s.SessionTimeout {
				writeResponseHeader(&e, idServiceFault, handle, 0x80250000)
				break
			}
			last = time.Now()
			s.answerRead(&e, d, handle)
		case idCloseSessionReq:
			s.mu.Lock()
			s.closed++
			s.mu.Unlock()
			if s.SilentClose {
				continue
			}
			writeResponseHeader(&e, idCloseSessionResp, handle, 0)
		default:
			writeResponseHeader(&e, idServiceFault, handle, 0x800B0000)
		}
		if c.writeMessage("MSG", requestID, e.bytes()) != nil {
			return
		}
	}
}

// login checks an ActivateSession's identity: 0, or the status it fails
// with.
func (s *StandIn) login(c *channel, tokenID uint32, token []byte, serverNonce, clientCertificate, signature []byte) uint32 {
	if c.sec.secured() {
		if key, err := publicKey(clientCertificate); err != nil || rsaVerify(key, signature, s.Certificate, serverNonce) != nil {
			return 0x80130000 // BadSecurityChecksFailed
		}
	}
	d := newDecoder(token)
	policyID := d.str()
	switch {
	case tokenID == idAnonymousToken && policyID == "anonymous" && !s.NoAnonymous:
		return 0
	case tokenID == idUserNameToken && policyID == "username":
		user, sealed, algorithm := d.str(), d.bstr(), d.str()
		if algorithm == "" {
			if c.sec.Mode == ModeSignAndEncrypt && user == s.User && string(sealed) == s.Password {
				return 0
			}
			return 0x80210000
		}
		plain, err := rsaDecrypt(s.key, sealed)
		if err != nil || len(plain) < 4 {
			return 0x80200000
		}
		p := newDecoder(plain)
		n := int(p.u32())
		password, ok := strings.CutSuffix(string(p.rest()), string(serverNonce))
		if !ok || len(password)+len(serverNonce) != n || user != s.User || password != s.Password {
			return 0x80210000 // BadIdentityTokenRejected
		}
		return 0
	}
	return 0x80200000 // BadIdentityTokenInvalid
}

// answerRead answers the Read d holds: each node's value, or the status
// Refuse refuses the whole Read with.
func (s *StandIn) answerRead(e *encoder, d *decoder, handle uint32) {
	d.f64()
	d.u32()
	n := d.length(1)
	var nodes []string
	for range max(n, 0) {
		nodes = append(nodes, d.nodeID().String())
		d.u32()
		d.str()
		d.u16()
		d.str()
	}
	if s.Refuse != nil {
		if status := s.Refuse(nodes); status != 0 {
			writeResponseHeader(e, idServiceFault, handle, status)
			return
		}
	}
	writeResponseHeader(e, idReadResp, handle, 0)
	e.i32(int32(len(nodes))) // #nosec G115 -- a test's
	for _, node := range nodes {
		s.writeValue(e, node)
	}
	e.i32(0)
}

// writeValue writes the DataValue of node.
func (s *StandIn) writeValue(e *encoder, node string) {
	v, ok := s.Values[node]
	if s.Value != nil {
		v, ok = s.Value(node)
	}
	if !ok {
		e.u8(0x02).u32(0x80340000)
		return
	}
	e.u8(0x01)
	switch v := v.(type) {
	case float64:
		e.u8(11).f64(v)
	case bool:
		e.u8(1).boolean(v)
	case string:
		e.u8(12).str(v)
	case int32:
		e.u8(6).i32(v)
	case []float64:
		e.u8(11 | 0x80).i32(int32(len(v))) // #nosec G115 -- a test's
		for _, f := range v {
			e.f64(f)
		}
	default:
		panic(errors.New("a stand-in value of a type it does not write"))
	}
}
