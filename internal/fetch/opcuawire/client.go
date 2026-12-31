package opcuawire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"time"
)

// StatusName names a status code, those a monitoring read meets by name.
func StatusName(code uint32) string {
	if name, ok := statusNames[code]; ok {
		return name
	}
	return fmt.Sprintf("status 0x%08X", code)
}

var statusNames = map[uint32]string{
	0x00000000: "Good", 0x80010000: "BadUnexpectedError", 0x80020000: "BadInternalError",
	0x80050000: "BadCommunicationError", 0x80070000: "BadDecodingError", 0x800A0000: "BadTimeout",
	0x800B0000: "BadServiceUnsupported", 0x800E0000: "BadServerHalted", 0x80120000: "BadCertificateInvalid",
	0x80130000: "BadSecurityChecksFailed", 0x801A0000: "BadCertificateUntrusted", 0x801F0000: "BadUserAccessDenied",
	0x80200000: "BadIdentityTokenInvalid", 0x80210000: "BadIdentityTokenRejected", 0x80220000: "BadSecureChannelIdInvalid",
	0x80250000: "BadSessionIdInvalid", 0x80310000: "BadNoCommunication", 0x80320000: "BadWaitingForInitialData",
	0x80330000: "BadNodeIdInvalid", 0x80340000: "BadNodeIdUnknown", 0x80350000: "BadAttributeIdInvalid",
	0x803A0000: "BadNotReadable", 0x80550000: "BadSecurityPolicyRejected", 0x80560000: "BadTooManySessions",
	0x80830000: "BadTcpEndpointUrlInvalid", 0x808D0000: "BadOutOfService", 0x80100000: "BadTooManyOperations",
	0x80170000: "BadCertificateUriInvalid", 0x80060000: "BadEncodingError", 0x80080000: "BadEncodingLimitsExceeded",
	0x80140000: "BadCertificateTimeInvalid", 0x80180000: "BadCertificateUseNotAllowed", 0x80240000: "BadNonceInvalid",
	0x80260000: "BadSessionClosed", 0x80270000: "BadSessionNotActivated", 0x80380000: "BadDataEncodingInvalid",
	0x803D0000: "BadNotSupported", 0x803E0000: "BadNotFound", 0x80400000: "BadNotImplemented",
	0x80540000: "BadSecurityModeRejected", 0x80800000: "BadTcpMessageTooLarge", 0x80890000: "BadConfigurationError",
	0x808A0000: "BadNotConnected", 0x808B0000: "BadDeviceFailure", 0x808C0000: "BadSensorFailure",
	0x809B0000: "BadNoData", 0x809D0000: "BadDataLost", 0x809E0000: "BadDataUnavailable",
	0x80AF0000: "BadInvalidState", 0x80B80000: "BadRequestTooLarge", 0x80B90000: "BadResponseTooLarge",
	0x80E60000: "BadSecurityModeInsufficient",
}

// Bad says a status code is bad, its value no value.
func Bad(code uint32) bool { return code&0x80000000 != 0 }

// UserToken is a way an endpoint takes a login: its policy's ID, its type
// (0 anonymous, 1 user name, 2 certificate, 3 issued token) and the
// security policy a user name's password is encrypted by, "" for the
// endpoint's own.
type UserToken struct {
	PolicyID string
	Type     uint32
	Policy   string
}

// Endpoint is a server's endpoint: its URL, certificate, security and the
// logins it takes.
type Endpoint struct {
	URL         string
	Certificate []byte
	Mode        Mode
	Policy      string
	Tokens      []UserToken
}

// Server is a server a discovery server knows: its application URI, name
// and type, and its discovery URLs.
type Server struct {
	ApplicationURI  string
	ApplicationName string
	ApplicationType uint32
	DiscoveryURLs   []string
}

// readApplication reads an ApplicationDescription.
func readApplication(d *decoder) Server {
	var s Server
	s.ApplicationURI = d.str()
	d.str() // the product URI
	s.ApplicationName = d.localizedText()
	s.ApplicationType = d.u32()
	d.str() // the gateway server URI
	d.str() // the discovery profile URI
	s.DiscoveryURLs = d.strs()
	return s
}

// readEndpoint reads an EndpointDescription.
func readEndpoint(d *decoder) Endpoint {
	var e Endpoint
	e.URL = d.str()
	readApplication(d)
	e.Certificate = d.bstr()
	e.Mode = Mode(d.u32())
	e.Policy = d.str()
	for range max(d.length(4), 0) {
		var t UserToken
		t.PolicyID = d.str()
		t.Type = d.u32()
		d.str() // the issued token type
		d.str() // the issuer's endpoint URL
		t.Policy = d.str()
		e.Tokens = append(e.Tokens, t)
	}
	d.str() // the transport profile
	d.u8()  // the security level
	return e
}

// Tracer is told of each request a connection sends, and of its outcome:
// the bacnet and opcua types' debug timelines and traces.
type Tracer interface {
	Request(service string)
	Outcome(err error)
}

type noTracer struct{}

func (noTracer) Request(string) {}
func (noTracer) Outcome(error)  {}

// discover sends a Hello and opens a channel of policy None on conn, calls
// one discovery service, and closes the channel.
func discover(ctx context.Context, conn net.Conn, endpointURL string, tracer Tracer, service string, call func(c *channel) error) error {
	if tracer == nil {
		tracer = noTracer{}
	}
	c := &channel{conn: conn, r: bufio.NewReader(conn), sec: Security{Policy: PolicyNone, Mode: ModeNone}}
	for _, step := range []struct {
		name string
		do   func() error
	}{
		{"Hello", func() error { return c.hello(endpointURL) }},
		{"OpenSecureChannel", func() error { return c.open(ctx) }},
		{service, func() error { return call(c) }},
	} {
		tracer.Request(step.name)
		err := step.do()
		tracer.Outcome(err)
		if err != nil {
			return err
		}
	}
	c.close(ctx)
	return nil
}

// GetEndpoints asks the server at endpointURL, on conn, for its endpoints.
func GetEndpoints(ctx context.Context, conn net.Conn, endpointURL string, tracer Tracer) ([]Endpoint, error) {
	return discoverList(ctx, conn, endpointURL, tracer, "GetEndpoints", idGetEndpointsReq, idGetEndpointsResp, readEndpoint)
}

// FindServers asks the discovery server at endpointURL, on conn, for the
// servers it knows.
func FindServers(ctx context.Context, conn net.Conn, endpointURL string, tracer Tracer) ([]Server, error) {
	return discoverList(ctx, conn, endpointURL, tracer, "FindServers", idFindServersReq, idFindServersResp, readApplication)
}

// discoverList calls a discovery service whose request is the endpoint URL
// and no locale or URI, and reads the list it answers with read.
func discoverList[T any](ctx context.Context, conn net.Conn, endpointURL string, tracer Tracer, service string, request, response uint32, read func(*decoder) T) ([]T, error) {
	var out []T
	err := discover(ctx, conn, endpointURL, tracer, service, func(c *channel) error {
		d, err := c.call(ctx, "MSG", NodeID{}, request, response, func(e *encoder) {
			e.str(endpointURL).i32(0).i32(0)
		})
		if err != nil {
			return err
		}
		for range max(d.length(1), 0) {
			out = append(out, read(d))
		}
		return d.err
	})
	return out, err
}

// Config is how a session is made: the endpoint's URL and security, the
// application URI the client's certificate names, the login (an empty user
// is anonymous), and CheckCertificate, which is given each certificate of
// the server the session trusts and refuses an untrusted one.
type Config struct {
	EndpointURL      string
	Security         Security
	ApplicationURI   string
	User, Password   string
	CheckCertificate func(der []byte) error
	Tracer           Tracer
	// Reader reads the connection for a caller that also reads it itself,
	// between two uses of the session; nil for one of the session's own.
	Reader *bufio.Reader
}

// Session is a session on a secure channel.
type Session struct {
	c      *channel
	token  NodeID
	tracer Tracer
	// timeout is how long the server keeps the session without a request.
	timeout time.Duration
	// most is how many nodes a Read asks for once the server showed that it
	// takes no more; 0 is as many as there are.
	most int
}

// Timeout is how long the server keeps the session without a request, as it
// said when the session was made.
func (s *Session) Timeout() time.Duration { return s.timeout }

// Lifetime is how long the server takes requests on the session's channel,
// as it said when the channel was opened.
func (s *Session) Lifetime() time.Duration { return s.c.lifetime }

// Trace has tracer told of the requests from now on.
func (s *Session) Trace(tracer Tracer) { s.tracer = tracer }

// KeepAlive asks the server's state, for the session not to time out. The
// tracer is not told.
func (s *Session) KeepAlive(ctx context.Context) error {
	_, err := s.read(ctx, []NodeID{NumericNodeID(0, idServerState)})
	return err
}

// Connect sends a Hello on conn, opens a secure channel as cfg says, and
// creates and activates a session on it.
func Connect(ctx context.Context, conn net.Conn, cfg Config) (*Session, error) {
	tracer := cfg.Tracer
	if tracer == nil {
		tracer = noTracer{}
	}
	reader := cfg.Reader
	if reader == nil {
		reader = bufio.NewReader(conn)
	}
	s := &Session{c: &channel{conn: conn, r: reader, sec: cfg.Security}, tracer: tracer}
	if cfg.Security.secured() {
		if err := cfg.CheckCertificate(cfg.Security.Peer); err != nil {
			return nil, err
		}
	}
	var serverNonce, serverCertificate []byte
	var endpoints []Endpoint
	type step struct {
		name string
		do   func() error
	}
	steps := []step{
		{"Hello", func() error { return s.c.hello(cfg.EndpointURL) }},
		{"OpenSecureChannel", func() error { return s.c.open(ctx) }},
		{"CreateSession", func() (err error) {
			serverNonce, serverCertificate, endpoints, err = s.create(ctx, cfg, nonce())
			return err
		}},
		{"ActivateSession", func() error { return s.activate(ctx, cfg, serverNonce, serverCertificate, endpoints) }},
	}
	for _, step := range steps {
		tracer.Request(step.name)
		err := step.do()
		tracer.Outcome(err)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return s, nil
}

// sessionTimeout is how long a session without a request is asked to last,
// and channelLifetime how long a channel is.
const (
	sessionTimeout  = time.Minute
	channelLifetime = time.Hour
)

// revised is the time a server made of the one asked for, in milliseconds;
// one it does not say, or that cannot be, is the one asked for.
func revised(milliseconds float64, asked time.Duration) time.Duration {
	if !(milliseconds > 0 && milliseconds < 1e12) {
		return asked
	}
	return time.Duration(milliseconds * float64(time.Millisecond))
}

// create sends a CreateSession, and returns the server's nonce,
// certificate and endpoints. On a secured channel it checks the server's
// signature of the client's certificate and nonce.
func (s *Session) create(ctx context.Context, cfg Config, clientNonce []byte) ([]byte, []byte, []Endpoint, error) {
	sec := cfg.Security
	d, err := s.c.call(ctx, "MSG", NodeID{}, idCreateSessionReq, idCreateSessionResp, func(e *encoder) {
		// The client's ApplicationDescription.
		e.str(cfg.ApplicationURI).str("urn:prometheus-universal-exporter").u8(0x02).str("prometheus-universal-exporter").u32(1).str("").str("").i32(0)
		e.str("").str(cfg.EndpointURL).str("prometheus-universal-exporter").bstr(clientNonce)
		if sec.secured() {
			e.bstr(sec.Certificate)
		} else {
			e.bstr(nil)
		}
		e.f64(float64(sessionTimeout.Milliseconds())).u32(maxMessage)
	})
	if err != nil {
		return nil, nil, nil, err
	}
	d.nodeID() // the session ID
	s.token = d.nodeID()
	s.timeout = revised(d.f64(), sessionTimeout)
	serverNonce := d.bstr()
	serverCertificate := d.bstr()
	var endpoints []Endpoint
	for range max(d.length(1), 0) {
		endpoints = append(endpoints, readEndpoint(d))
	}
	for range max(d.length(1), 0) {
		d.bstr()
		d.bstr()
	}
	d.str() // the signature's algorithm
	signature := d.bstr()
	if d.err != nil {
		return nil, nil, nil, d.err
	}
	if sec.secured() {
		if !bytes.Equal(Leaf(serverCertificate), Leaf(sec.Peer)) {
			return nil, nil, nil, errors.New("the session came with another certificate than the server's endpoint")
		}
		if err := rsaVerify(s.c.peer, signature, sec.Certificate, clientNonce); err != nil {
			return nil, nil, nil, errors.New("the server's signature of the session does not verify with its certificate")
		}
	}
	return serverNonce, serverCertificate, endpoints, nil
}

// activate sends an ActivateSession with the login cfg says, as a token
// policy of the endpoint the channel is of takes it.
func (s *Session) activate(ctx context.Context, cfg Config, serverNonce, serverCertificate []byte, endpoints []Endpoint) error {
	sec := cfg.Security
	policy := sec.Policy
	if policy == "" {
		policy = PolicyNone
	}
	want := uint32(0)
	if cfg.User != "" {
		want = 1
	}
	var token *UserToken
	var endpointPolicy string
	for _, e := range endpoints {
		if e.Policy != policy || e.Mode != max(sec.Mode, ModeNone) {
			continue
		}
		for i := range e.Tokens {
			if e.Tokens[i].Type == want {
				token, endpointPolicy = &e.Tokens[i], e.Policy
				break
			}
		}
		if token != nil {
			break
		}
	}
	if token == nil {
		kind := "an anonymous login"
		if want == 1 {
			kind = "a user name login"
		}
		return fmt.Errorf("the server's endpoint of security %s %s does not take %s", PolicyName(policy), max(sec.Mode, ModeNone), kind)
	}
	var identity []byte
	var e encoder
	if want == 0 {
		e.str(token.PolicyID)
		identity = e.bytes()
	} else {
		password, algorithm, err := s.password(cfg, token, endpointPolicy, serverNonce, serverCertificate)
		if err != nil {
			return err
		}
		e.str(token.PolicyID).str(cfg.User).bstr(password).str(algorithm)
		identity = e.bytes()
	}
	var clientSignature []byte
	if sec.secured() {
		var err error
		if clientSignature, err = rsaSign(sec.Key, serverCertificate, serverNonce); err != nil {
			return err
		}
	}
	tokenID := uint32(idAnonymousToken)
	if want == 1 {
		tokenID = idUserNameToken
	}
	d, err := s.c.call(ctx, "MSG", s.token, idActivateSessionReq, idActivateSessionResp, func(e *encoder) {
		if clientSignature != nil {
			e.str("http://www.w3.org/2001/04/xmldsig-more#rsa-sha256").bstr(clientSignature)
		} else {
			e.str("").bstr(nil)
		}
		e.i32(0).i32(0)
		e.ext(tokenID, identity)
		e.str("").bstr(nil)
	})
	if err != nil {
		return err
	}
	d.bstr()
	return d.err
}

// password is the user's password as the token policy takes it: encrypted
// for the server's certificate with the server's nonce, or, as the policy
// None of a channel that encrypts takes it, as it is. A password is never
// sent where anyone on the way could read it.
func (s *Session) password(cfg Config, token *UserToken, endpointPolicy string, serverNonce, serverCertificate []byte) ([]byte, string, error) {
	policy := token.Policy
	if policy == "" {
		policy = endpointPolicy
	}
	if policy == PolicyNone {
		if cfg.Security.Mode != ModeSignAndEncrypt || !cfg.Security.secured() {
			return nil, "", errors.New("the server takes the password unencrypted, on a channel that does not encrypt; the exporter does not send it so: set request.security_policy to Basic256Sha256 and request.security_mode to SignAndEncrypt")
		}
		return []byte(cfg.Password), "", nil
	}
	if err := cfg.CheckCertificate(serverCertificate); err != nil {
		return nil, "", err
	}
	key, err := publicKey(serverCertificate)
	if err != nil {
		return nil, "", err
	}
	plain := binary.LittleEndian.AppendUint32(nil, uint32(len(cfg.Password)+len(serverNonce))) // #nosec G115 -- a password
	plain = append(append(plain, cfg.Password...), serverNonce...)
	h, algorithm := oaepHash(policy)
	sealed, err := rsaEncrypt(key, h, plain)
	return sealed, algorithm, err
}

// maxReadSplits bounds the Reads of one scrape that are made again in
// halves, for a server that refuses them whatever they ask.
const maxReadSplits = 64

// Read reads the Value attribute of each of nodes, in one Read, or in as
// many as the server needs. A server may refuse a whole Read for the number
// of its nodes, or for one value it cannot write, as one longer than it lets
// a text be. The Read is then made again in halves, down to the node it was
// refused for, whose status is the refusal's.
func (s *Session) Read(ctx context.Context, nodes []NodeID) ([]DataValue, error) {
	r := &splitRead{s: s, splits: maxReadSplits}
	if err := r.read(ctx, nodes); err != nil {
		return nil, err
	}
	return r.values, nil
}

// splitRead is a Read made again in halves where the server refuses it.
type splitRead struct {
	s                *Session
	values           []DataValue
	splits, refusals int
}

func (r *splitRead) read(ctx context.Context, nodes []NodeID) error {
	for len(nodes) > 0 {
		n := len(nodes)
		if r.s.most > 0 {
			n = min(n, r.s.most)
		}
		if err := r.once(ctx, nodes[:n]); err != nil {
			return err
		}
		nodes = nodes[n:]
	}
	return nil
}

func (r *splitRead) once(ctx context.Context, nodes []NodeID) error {
	r.s.tracer.Request("Read")
	values, err := r.s.read(ctx, nodes)
	r.s.tracer.Outcome(err)
	if err == nil {
		r.values = append(r.values, values...)
		return nil
	}
	refused, ok := errors.AsType[*StatusError](err)
	if !ok || refused.Closes || !readRefusals[refused.Code] {
		return err
	}
	r.refusals++
	if len(nodes) == 1 || r.splits == 0 {
		for range nodes {
			r.values = append(r.values, DataValue{Status: refused.Code})
		}
		return nil
	}
	r.splits--
	before, half := r.refusals, (len(nodes)+1)/2
	if err := r.read(ctx, nodes[:half]); err != nil {
		return err
	}
	if err := r.read(ctx, nodes[half:]); err != nil {
		return err
	}
	if r.refusals == before && (r.s.most == 0 || half < r.s.most) {
		// Both halves were answered: it was their number.
		r.s.most = half
	}
	return nil
}

// badRequestTooLarge is the status of a request longer than a server takes.
const badRequestTooLarge = 0x80B80000

// readRefusals are the statuses a server refuses a whole Read with for its
// size, the answer's, or one value it cannot write.
var readRefusals = map[uint32]bool{
	0x80060000:         true, // BadEncodingError
	0x80080000:         true, // BadEncodingLimitsExceeded
	0x80100000:         true, // BadTooManyOperations
	0x80800000:         true, // BadTcpMessageTooLarge
	badRequestTooLarge: true,
	0x80B90000:         true, // BadResponseTooLarge
}

func (s *Session) read(ctx context.Context, nodes []NodeID) ([]DataValue, error) {
	d, err := s.c.call(ctx, "MSG", s.token, idReadReq, idReadResp, func(e *encoder) {
		// MaxAge 0, TimestampsToReturn Neither.
		e.f64(0).u32(3).i32(int32(len(nodes))) // #nosec G115 -- at most a few thousand
		for _, n := range nodes {
			e.nodeID(n).u32(13).str("").u16(0).str("")
		}
	})
	if err != nil {
		return nil, err
	}
	return d.dataValues(len(nodes))
}

// dataValues reads the results of a Read of want nodes, and past its
// diagnostic infos. A count of results other than want fails before any is
// read, so a forged count cannot make a big allocation.
func (d *decoder) dataValues(want int) ([]DataValue, error) {
	n := max(d.length(1), 0)
	if d.err == nil && n != want {
		return nil, fmt.Errorf("the server answered %d values to %d nodes asked", n, want)
	}
	values := make([]DataValue, 0, n)
	for range n {
		values = append(values, d.dataValue(0))
	}
	d.diagnosticInfos()
	if d.err != nil {
		return nil, d.err
	}
	return values, nil
}

// closeWait is the longest Close waits for the CloseSession response: the
// scrape's values are read by then, and a server that never answers would
// otherwise hold the finished scrape until its deadline.
const closeWait = time.Second

// Close closes the session and the channel, waiting for the server's
// answer no longer than closeWait or ctx's deadline, whichever is sooner.
func (s *Session) Close(ctx context.Context) {
	wait := time.Now().Add(closeWait)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(wait) {
		wait = deadline
	}
	_ = s.c.conn.SetReadDeadline(wait)
	// A scrape cancelled meanwhile set a deadline long past, which the
	// line above may have moved forward.
	if ctx.Err() != nil {
		_ = s.c.conn.SetReadDeadline(time.Unix(1, 0))
	}
	_, _ = s.c.call(ctx, "MSG", s.token, idCloseSessionReq, idCloseSessionResp, func(e *encoder) { e.boolean(true) })
	s.c.close(ctx)
}

// DataValue is a node's value and its status.
type DataValue struct {
	Value  any
	Status uint32
	// Err says the value is of a kind the exporter does not read, as a
	// structure.
	Err error
}

// ErrStructure is a value that is a structure, an extension object.
var ErrStructure = errors.New("the value is a structure, which the exporter does not read")

// dataValue reads a DataValue.
func (d *decoder) dataValue(depth int) DataValue {
	var v DataValue
	mask := d.u8()
	if mask&0x01 != 0 {
		v.Value, v.Err = d.variant(depth)
	}
	if mask&0x02 != 0 {
		v.Status = d.u32()
	}
	if mask&0x04 != 0 {
		d.dateTime()
	}
	if mask&0x10 != 0 {
		d.u16()
	}
	if mask&0x08 != 0 {
		d.dateTime()
	}
	if mask&0x20 != 0 {
		d.u16()
	}
	return v
}

// variant reads a Variant as JSON writes it: a number, true or false,
// text, a list for an array, of every dimension in one list.
func (d *decoder) variant(depth int) (any, error) {
	if depth > 8 {
		d.err = errors.New("variants nested too deep")
		return nil, d.err
	}
	mask := d.u8()
	kind := mask & 0x3f
	var failure error
	read := func() any {
		v, err := d.scalar(kind, depth)
		if err != nil {
			failure = err
		}
		return v
	}
	if mask&0x80 == 0 {
		v := read()
		return v, failure
	}
	n := d.length(1)
	if kind == 0 && n > 0 && d.err == nil {
		// A Null takes no bytes, so each value of a Read could be an
		// array as long as the rest of the message, allocated again and
		// again from a few bytes each.
		d.err = errors.New("an array of Null values")
		return nil, d.err
	}
	list := make([]any, 0, max(n, 0))
	for range max(n, 0) {
		list = append(list, read())
	}
	if mask&0x40 != 0 {
		for range max(d.length(4), 0) {
			d.i32()
		}
	}
	if n < 0 {
		return nil, failure
	}
	return list, failure
}

// scalar reads one value of the built-in type kind.
func (d *decoder) scalar(kind byte, depth int) (any, error) {
	switch kind {
	case 0:
		return nil, nil
	case 1:
		return d.boolean(), nil
	case 2:
		return int8(d.u8()), nil // #nosec G115 -- the bits
	case 3:
		return d.u8(), nil
	case 4:
		return int16(d.u16()), nil // #nosec G115 -- the bits
	case 5:
		return d.u16(), nil
	case 6:
		return d.i32(), nil
	case 7:
		return d.u32(), nil
	case 8:
		return d.i64(), nil
	case 9:
		return d.u64(), nil
	case 10:
		return finite(float64(d.f32())), nil
	case 11:
		return finite(d.f64()), nil
	case 12, 16:
		return d.str(), nil
	case 13:
		t := d.dateTime()
		if t.IsZero() {
			return nil, nil
		}
		return t.Format(time.RFC3339Nano), nil
	case 14:
		return d.guid(), nil
	case 15:
		b := d.bstr()
		if b == nil {
			return nil, nil
		}
		return base64.StdEncoding.EncodeToString(b), nil
	case 17, 18:
		return d.nodeID().String(), nil
	case 19:
		return d.u32(), nil
	case 20:
		return d.qualifiedName(), nil
	case 21:
		return d.localizedText(), nil
	case 22:
		d.ext()
		return nil, ErrStructure
	case 23:
		v := d.dataValue(depth + 1)
		return v.Value, v.Err
	case 24:
		return d.variant(depth + 1)
	case 25:
		d.diagnosticInfo()
		return nil, nil
	}
	if d.err == nil {
		d.err = errors.New("a variant of a type that is none: " + strconv.Itoa(int(kind)))
	}
	return nil, d.err
}

// finite is v, or nil for a value that is no number, which JSON cannot
// write.
func finite(v float64) any {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return v
}

// ApplicationURI is the application URI a client certificate names, its
// first URI subject alternative name, or fallback.
func ApplicationURI(der []byte, fallback string) string {
	cert, err := x509.ParseCertificate(der)
	if err != nil || len(cert.URIs) == 0 {
		return fallback
	}
	return cert.URIs[0].String()
}
