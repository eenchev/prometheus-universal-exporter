package ipmi

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // G505: cipher suite 3 is defined over HMAC-SHA1 (IPMI 2.0 § 13.28)
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"net"
	"os"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// An RMCP+ session (IPMI 2.0 § 13): every datagram is an RMCP header and
// an IPMI 2.0 session header, then a payload. A session is opened with an
// Open Session request and the four RAKP messages, which prove that both
// ends know the user's password without sending it and derive the
// session's keys; each message after them is signed with K1 and its payload
// encrypted with K2.

const (
	// The RMCP header (DMTF ASF): version 1.0, no sequence number, class
	// IPMI.
	rmcpVersion = 0x06
	rmcpNoACK   = 0xff
	rmcpIPMI    = 0x07
	// The IPMI 2.0 session header's format, RMCP+.
	rmcpPlus = 0x06

	// The payload types (IPMI 2.0 § 13.27.3), and the bits that say a
	// payload is encrypted and its datagram signed.
	payloadIPMI             = 0x00
	payloadOpenSessionReq   = 0x10
	payloadOpenSessionResp  = 0x11
	payloadRAKP1            = 0x12
	payloadRAKP2            = 0x13
	payloadRAKP3            = 0x14
	payloadRAKP4            = 0x15
	payloadEncrypted        = 0x80
	payloadAuthenticated    = 0x40
	payloadTypeMask         = 0x3f
	sessionHeaderLength     = 12 // format, payload type, session ID, sequence, length
	rmcpHeaderLength        = 4
	ipmiNextHeader          = 0x07
	ipmiMaxDatagram         = 2048
	ipmiBMCAddress          = 0x20
	ipmiConsoleSoftwareID   = 0x81
	ipmiNameOnlyLookup      = 0x10
	ipmiMaxUsername         = 16
	ipmiMaxPassword         = 20
	ipmiConfidentialityNone = 0x00
	ipmiAESCBC128           = 0x01
	ipmiKeyConstant         = 20
)

// ipmiSuite is a cipher suite (IPMI 2.0 § 22.15.2): the RAKP
// authentication, the integrity and the confidentiality algorithms, and the
// hash they are made of.
type ipmiSuite struct {
	id            int
	auth          byte // RAKP-HMAC-SHA1 1, RAKP-HMAC-SHA256 3
	integrity     byte // HMAC-SHA1-96 1, HMAC-SHA256-128 4
	hash          func() hash.Hash
	rakp4Length   int // the RAKP 4 integrity check value, truncated
	authCodeBytes int // the integrity code of each signed datagram
}

// ipmiSuites are the suites the type speaks: 3, RAKP-HMAC-SHA1 with
// HMAC-SHA1-96 and AES-CBC-128, which every IPMI 2.0 BMC has, and 17, the
// same over SHA-256, which the newer ones have.
var ipmiSuites = map[int]ipmiSuite{
	3:  {id: 3, auth: 0x01, integrity: 0x01, hash: sha1.New, rakp4Length: 12, authCodeBytes: 12},
	17: {id: 17, auth: 0x03, integrity: 0x04, hash: sha256.New, rakp4Length: 16, authCodeBytes: 16},
}

// ipmiRAKPStatus names the status codes of the session's set-up messages
// (IPMI 2.0 § 13.24).
var ipmiRAKPStatus = map[byte]string{
	0x01: "insufficient resources to create a session",
	0x02: "invalid session ID",
	0x03: "invalid payload type",
	0x04: "invalid authentication algorithm",
	0x05: "invalid integrity algorithm",
	0x06: "no matching authentication payload",
	0x07: "no matching integrity payload",
	0x08: "inactive session ID",
	0x09: "invalid role",
	0x0a: "unauthorized role or privilege level requested",
	0x0b: "insufficient resources to create a session at the requested role",
	0x0c: "invalid name length",
	0x0d: "unauthorized name",
	0x0e: "unauthorized GUID",
	0x0f: "invalid integrity check value",
	0x10: "invalid confidentiality algorithm",
	0x11: "no cipher suite match with the proposed security algorithms",
	0x12: "illegal or unrecognized parameter",
}

// ipmiSession is an open RMCP+ session with a BMC, or one being opened.
type ipmiSession struct {
	conn     net.Conn
	address  string
	suite    ipmiSuite
	console  uint32 // the remote console session ID, which the BMC answers to
	managed  uint32 // the managed system session ID, which requests name
	sequence uint32 // the last session sequence number sent
	rqSeq    byte   // the last IPMI request sequence number, 6 bits
	k1, k2   []byte
	active   bool
	// sensorNames are the names of the BMC's sensors, by number and LUN,
	// once the sensors were read, which name the event log's.
	sensorNames map[[2]byte]string
	// resend is how long an answer is waited for before the request is
	// sent again, and sends how many times a request is sent at most.
	resend time.Duration
	sends  int
	// ignored counts the datagrams that were no answer to what was asked,
	// and why the last one was not.
	ignored     int
	lastIgnored string
}

// ipmiLogin is what a session is opened with.
type ipmiLogin struct {
	username  string
	password  []byte
	kg        []byte // the BMC key; the password's key when empty
	privilege byte
	suite     ipmiSuite
}

// errIPMINoAnswer is wrapped by the failure of a request no answer came to.
var errIPMINoAnswer = errors.New("no answer")

// ipmiSocketError is a failure of the socket itself, as when the host
// answers that nothing listens on the port.
type ipmiSocketError struct{ error }

func (e ipmiSocketError) Unwrap() error { return e.error }

// openIPMISession opens a session on conn: the Open Session request, then
// RAKP 1 to 4, each checked as IPMI 2.0 § 13.31 asks.
func openIPMISession(ctx context.Context, conn net.Conn, address string, login ipmiLogin) (*ipmiSession, error) {
	s := &ipmiSession{conn: conn, address: address, suite: login.suite, resend: ipmiResendInterval, sends: ipmiSends}
	var random [4]byte
	_, _ = rand.Read(random[:])
	s.console = binary.LittleEndian.Uint32(random[:]) | 1 // never 0, which names no session

	// Open Session: the console's session ID and the suite's algorithms.
	open := make([]byte, 32)
	open[0] = 1 // message tag
	open[1] = login.privilege
	binary.LittleEndian.PutUint32(open[4:], s.console)
	copy(open[8:], []byte{0x00, 0, 0, 0x08, login.suite.auth, 0, 0, 0})
	copy(open[16:], []byte{0x01, 0, 0, 0x08, login.suite.integrity, 0, 0, 0})
	copy(open[24:], []byte{0x02, 0, 0, 0x08, ipmiAESCBC128, 0, 0, 0})
	answer, err := s.exchangeSetup(ctx, payloadOpenSessionReq, payloadOpenSessionResp, open, "Open Session")
	if err != nil {
		return nil, err
	}
	if err := s.checkSetup("Open Session", answer); err != nil {
		return nil, err
	}
	if len(answer) < 36 {
		return nil, fmt.Errorf("%s answered Open Session with %d bytes, fewer than the 36 of an answer that opens one", address, len(answer))
	}
	s.managed = binary.LittleEndian.Uint32(answer[8:])
	if answer[16] != login.suite.auth || answer[24] != login.suite.integrity || answer[32] != ipmiAESCBC128 {
		return nil, fmt.Errorf("%s opened the session with other algorithms than cipher suite %d's (authentication %d, integrity %d, confidentiality %d)", address, login.suite.id, answer[16], answer[24], answer[32])
	}

	// RAKP 1: the console's random number, the role and the user.
	var rm [16]byte
	_, _ = rand.Read(rm[:])
	role := login.privilege | ipmiNameOnlyLookup
	rakp1 := make([]byte, 28, 28+len(login.username))
	rakp1[0] = 2
	binary.LittleEndian.PutUint32(rakp1[4:], s.managed)
	copy(rakp1[8:], rm[:])
	rakp1[24] = role
	rakp1[27] = byte(len(login.username)) //nolint:gosec // G115: at most 16 bytes, as Validate holds a username
	rakp1 = append(rakp1, login.username...)
	answer, err = s.exchangeSetup(ctx, payloadRAKP1, payloadRAKP2, rakp1, "RAKP 1")
	if err != nil {
		return nil, err
	}
	if err := s.checkSetup("RAKP 1", answer); err != nil {
		return nil, err
	}
	size := login.suite.hash().Size()
	if len(answer) != 40+size {
		return nil, fmt.Errorf("%s answered RAKP 1 with %d bytes, not the %d of cipher suite %d", address, len(answer), 40+size, login.suite.id)
	}
	rc, guid, code := answer[8:24], answer[24:40], answer[40:]
	user := append([]byte{role, rakp1[27]}, login.username...)
	ids := binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, s.console), s.managed)
	// RAKP 2's code proves the BMC has the password (§ 13.31).
	if !hmac.Equal(code, s.mac(login.password, ids, rm[:], rc, guid, user)) {
		return nil, fmt.Errorf("%s answered RAKP 1 with a code the password of request.password_file does not make: the password is not this user's on the BMC", address)
	}

	// RAKP 3 proves the console has it, and the session's keys are made.
	rakp3 := make([]byte, 8, 8+size)
	rakp3[0] = 3
	binary.LittleEndian.PutUint32(rakp3[4:], s.managed)
	rakp3 = append(rakp3, s.mac(login.password, rc, binary.LittleEndian.AppendUint32(nil, s.console), user)...)
	kg := login.kg
	if len(kg) == 0 {
		kg = login.password
	}
	sik := s.mac(kg, rm[:], rc, user)
	answer, err = s.exchangeSetup(ctx, payloadRAKP3, payloadRAKP4, rakp3, "RAKP 3")
	if err != nil {
		return nil, err
	}
	if err := s.checkSetup("RAKP 3", answer); err != nil {
		return nil, err
	}
	check := s.mac(sik, rm[:], binary.LittleEndian.AppendUint32(nil, s.managed), guid)[:login.suite.rakp4Length]
	if len(answer) != 8+login.suite.rakp4Length || !hmac.Equal(answer[8:], check) {
		return nil, fmt.Errorf("%s answered RAKP 3 with an integrity check value the session's key does not make: the BMC key of request.kg_file is not the BMC's", address)
	}
	// K1 and K2 are the HMAC of 20 bytes of 1 and of 2 (§ 13.32), 20 under
	// SHA-256 too, as the constants are written.
	s.k1 = s.mac(sik, bytes.Repeat([]byte{1}, ipmiKeyConstant))
	s.k2 = s.mac(sik, bytes.Repeat([]byte{2}, ipmiKeyConstant))
	s.active = true
	return s, nil
}

// mac is the suite's HMAC with key over parts.
func (s *ipmiSession) mac(key []byte, parts ...[]byte) []byte {
	m := hmac.New(s.suite.hash, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

// checkSetup returns an error unless answer, a set-up answer to what, is a
// success that names this console's session. A refusal may end after its
// status, before the session ID, as OpenIPMI's ipmi_sim ends it; one long
// enough to name a session has to name this one.
func (s *ipmiSession) checkSetup(what string, answer []byte) error {
	if len(answer) >= 2 && len(answer) < 8 && answer[1] != 0 {
		return s.refused(what, answer[1])
	}
	if len(answer) < 8 || binary.LittleEndian.Uint32(answer[4:]) != s.console {
		return fmt.Errorf("%s answered %s with %d bytes that do not name this console's session", s.address, what, len(answer))
	}
	if answer[1] != 0 {
		return s.refused(what, answer[1])
	}
	return nil
}

// refused is the failure of a set-up message the BMC answered with status.
func (s *ipmiSession) refused(what string, status byte) error {
	said, ok := ipmiRAKPStatus[status]
	if !ok {
		said = fmt.Sprintf("status %#02x", status)
	}
	hint := ""
	switch status {
	case 0x0d:
		hint = ": the BMC has no user of request.username"
	case 0x04, 0x05, 0x06, 0x07, 0x10, 0x11:
		hint = fmt.Sprintf(": the BMC does not offer cipher suite %d; set request.cipher_suite to the other of 3 and 17", s.suite.id)
	case 0x09, 0x0a, 0x0b:
		hint = ": the user may not have request.privilege; ask for a lower one"
	}
	return fmt.Errorf("%s refused %s: %s%s", s.address, what, said, hint)
}

// exchangeSetup sends a set-up message of kind and returns the payload of
// the first answer of answerKind whose message tag is the request's.
func (s *ipmiSession) exchangeSetup(ctx context.Context, kind, answerKind byte, payload []byte, what string) ([]byte, error) {
	datagram := s.datagram(kind, 0, 0, payload)
	tag := payload[0]
	return s.exchange(ctx, func() []byte { return datagram }, what, func(b []byte) ([]byte, string) {
		got, sessionID, body, why := parseIPMIDatagram(b)
		switch {
		case why != "":
			return nil, why
		case got&payloadTypeMask != answerKind:
			return nil, fmt.Sprintf("it is payload type %#02x, not the answer to %s", got&payloadTypeMask, what)
		case sessionID != 0:
			return nil, "it names a session where the answers of the set-up name none"
		case len(body) < 2 || body[0] != tag:
			return nil, "its message tag is another request's"
		}
		return body, ""
	})
}

// exchange sends the datagram send makes until an answer that accept takes
// comes, at most s.sends times, s.resend apart, within ctx's deadline.
func (s *ipmiSession) exchange(ctx context.Context, send func() []byte, what string, accept func([]byte) ([]byte, string)) ([]byte, error) {
	deadline, _ := ctx.Deadline()
	buffer := make([]byte, ipmiMaxDatagram)
	for attempt := 1; ; attempt++ {
		until := deadline
		if next := time.Now().Add(s.resend); attempt < s.sends && next.Before(deadline) {
			until = next
		}
		// The deadline is the socket's whole, so that a write after a
		// cancelled scrape's, as Close Session's, is not refused; a scrape
		// cancelled meanwhile keeps its past deadline (fetch.Deadline).
		if err := fetch.Deadline(ctx, s.conn, until); err != nil {
			return nil, err
		}
		if _, err := s.conn.Write(send()); err != nil {
			if ctx.Err() != nil {
				return nil, s.readFailure(ctx, what, err, attempt-1)
			}
			return nil, ipmiSocketError{fmt.Errorf("sending %s to %s: %w", what, s.address, err)}
		}
		for {
			n, err := s.conn.Read(buffer)
			if err != nil {
				if errors.Is(err, os.ErrDeadlineExceeded) && ctx.Err() == nil && until != deadline {
					break
				}
				return nil, s.readFailure(ctx, what, err, attempt)
			}
			answer, why := accept(buffer[:n])
			if why != "" {
				s.ignored, s.lastIgnored = s.ignored+1, why
				continue
			}
			return answer, nil
		}
	}
}

// readFailure is the failure of a read that ended without the answer.
func (s *ipmiSession) readFailure(ctx context.Context, what string, err error, sent int) error {
	if ctx.Err() == nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return ipmiSocketError{fmt.Errorf("reading the answer to %s from %s: %w", what, s.address, err)}
	}
	cause, until := ctx.Err(), "the deadline"
	if errors.Is(cause, context.Canceled) {
		until = "the scrape was cancelled"
	} else {
		cause = context.DeadlineExceeded
	}
	ignored := ""
	switch s.ignored {
	case 0:
	case 1:
		ignored = "; 1 datagram was ignored, as " + s.lastIgnored
	default:
		ignored = fmt.Sprintf("; %d datagrams were ignored, the last as %s", s.ignored, s.lastIgnored)
	}
	return fmt.Errorf("%w to %s from %s before %s, sent %d time%s%s: %w", errIPMINoAnswer, what, s.address, until, sent, model.Plural(sent), ignored, cause)
}

// datagram writes a datagram of payload kind in session sessionID at
// sequence: the RMCP header, the session header and the payload, which, in
// an active session, is encrypted and the datagram signed.
func (s *ipmiSession) datagram(kind byte, sessionID, sequence uint32, payload []byte) []byte {
	if s.active {
		kind |= payloadEncrypted | payloadAuthenticated
		payload = s.encrypt(payload)
	}
	b := []byte{rmcpVersion, 0, rmcpNoACK, rmcpIPMI, rmcpPlus, kind}
	b = binary.LittleEndian.AppendUint32(b, sessionID)
	b = binary.LittleEndian.AppendUint32(b, sequence)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(payload))) //nolint:gosec // G115: a payload is far under 64 KiB
	b = append(b, payload...)
	if s.active {
		// The integrity pad makes the format byte through the next header
		// a multiple of 4 bytes long; the code signs the same.
		pad := (4 - (len(b)-rmcpHeaderLength+2)%4) % 4
		b = append(b, bytes.Repeat([]byte{0xff}, pad)...)
		b = append(b, byte(pad), ipmiNextHeader)
		b = append(b, s.mac(s.k1, b[rmcpHeaderLength:])[:s.suite.authCodeBytes]...)
	}
	return b
}

// encrypt is AES-CBC-128 of payload with K2 (IPMI 2.0 § 13.29): a random
// IV, then the payload padded with 1, 2, … and the pad's length to a
// multiple of 16 bytes, encrypted.
func (s *ipmiSession) encrypt(payload []byte) []byte {
	pad := (aes.BlockSize - (len(payload)+1)%aes.BlockSize) % aes.BlockSize
	plain := append([]byte{}, payload...)
	for i := 1; i <= pad; i++ {
		plain = append(plain, byte(i))
	}
	plain = append(plain, byte(pad))
	block, _ := aes.NewCipher(s.k2[:16])
	out := make([]byte, aes.BlockSize+len(plain))
	_, _ = rand.Read(out[:aes.BlockSize])
	cipher.NewCBCEncrypter(block, out[:aes.BlockSize]).CryptBlocks(out[aes.BlockSize:], plain) //nolint:gosec // G407: the IV is the random bytes read into it above
	return out
}

// decrypt reverses encrypt, and says why when the payload does not decrypt.
func (s *ipmiSession) decrypt(payload []byte) ([]byte, string) {
	if len(payload) < 2*aes.BlockSize || len(payload)%aes.BlockSize != 0 {
		return nil, "its encrypted payload is not whole AES blocks"
	}
	block, _ := aes.NewCipher(s.k2[:16])
	plain := make([]byte, len(payload)-aes.BlockSize)
	cipher.NewCBCDecrypter(block, payload[:aes.BlockSize]).CryptBlocks(plain, payload[aes.BlockSize:])
	pad := int(plain[len(plain)-1])
	if pad >= aes.BlockSize || pad+1 > len(plain) {
		return nil, "its payload's confidentiality pad does not fit it"
	}
	for i := range pad {
		if plain[len(plain)-1-pad+i] != byte(i+1) {
			return nil, "its payload's confidentiality pad is not 1, 2, …"
		}
	}
	return plain[:len(plain)-1-pad], ""
}

// parseIPMIDatagram reads a datagram's RMCP and session headers: its
// payload type, session ID and payload, and why it is not an RMCP+
// datagram when it is not one. The integrity trailer is left for the
// session to check.
func parseIPMIDatagram(b []byte) (kind byte, sessionID uint32, payload []byte, why string) {
	switch {
	case len(b) < rmcpHeaderLength+sessionHeaderLength:
		return 0, 0, nil, fmt.Sprintf("it is %d bytes, shorter than an RMCP+ datagram", len(b))
	case b[0] != rmcpVersion || b[3] != rmcpIPMI:
		return 0, 0, nil, "it is no RMCP datagram of class IPMI"
	case b[4] != rmcpPlus:
		return 0, 0, nil, fmt.Sprintf("its session header is format %#02x, not RMCP+'s", b[4])
	}
	kind = b[5]
	sessionID = binary.LittleEndian.Uint32(b[6:])
	length := int(binary.LittleEndian.Uint16(b[14:]))
	if 16+length > len(b) {
		return 0, 0, nil, fmt.Sprintf("its payload length says %d bytes and %d follow", length, len(b)-16)
	}
	return kind, sessionID, b[16 : 16+length], ""
}

// ipmiAnswer is a command's answer: its completion code and its data.
type ipmiAnswer struct {
	code byte
	data []byte
}

// command sends an IPMI request of netFn and cmd to the BMC's LUN lun in
// the session and returns its answer. Each send of it takes the next session
// sequence number, since a BMC drops a number it has seen, as when only its
// answer was lost; the request's own sequence number stays, so an answer to
// any send of it is taken.
func (s *ipmiSession) command(ctx context.Context, netFn, cmd, lun byte, data []byte, what string) (ipmiAnswer, error) {
	s.rqSeq = (s.rqSeq + 1) & 0x3f
	message := []byte{ipmiBMCAddress, netFn<<2 | lun&3}
	message = append(message, ipmiChecksum(message))
	body := append([]byte{ipmiConsoleSoftwareID, s.rqSeq << 2, cmd}, data...)
	message = append(message, body...)
	message = append(message, ipmiChecksum(body))
	send := func() []byte {
		s.sequence++
		return s.datagram(payloadIPMI, s.managed, s.sequence, message)
	}
	rqSeq := s.rqSeq
	answer, err := s.exchange(ctx, send, what, func(b []byte) ([]byte, string) {
		payload, why := s.open(b)
		if why != "" {
			return nil, why
		}
		// rqAddr, netFn/LUN, checksum, rsAddr, rqSeq/LUN, cmd, completion
		// code, data, checksum.
		switch {
		case len(payload) < 8:
			return nil, fmt.Sprintf("its IPMI message is %d bytes, shorter than an answer", len(payload))
		case ipmiChecksum(payload[:2]) != payload[2] || ipmiChecksum(payload[3:len(payload)-1]) != payload[len(payload)-1]:
			return nil, "its IPMI message's checksums do not add up"
		case payload[1]>>2 != netFn|1 || payload[5] != cmd || payload[4]>>2 != rqSeq:
			return nil, "it answers another request"
		}
		return payload[6 : len(payload)-1], ""
	})
	if err != nil {
		return ipmiAnswer{}, err
	}
	return ipmiAnswer{code: answer[0], data: answer[1:]}, nil
}

// open checks an answer of the active session: an IPMI payload of this
// session, signed with K1 and encrypted with K2, and returns the payload.
func (s *ipmiSession) open(b []byte) ([]byte, string) {
	kind, sessionID, payload, why := parseIPMIDatagram(b)
	switch {
	case why != "":
		return nil, why
	case sessionID != s.console:
		return nil, "it names another session"
	case kind&payloadTypeMask != payloadIPMI:
		return nil, fmt.Sprintf("it is payload type %#02x, not an IPMI message", kind&payloadTypeMask)
	case kind&(payloadEncrypted|payloadAuthenticated) != payloadEncrypted|payloadAuthenticated:
		return nil, "it is not signed and encrypted, as the session's messages are"
	}
	// The trailer: the pad, its length, the next header and the code.
	end := 16 + len(payload)
	trailer := b[end:]
	if len(trailer) < 2+s.suite.authCodeBytes {
		return nil, "its integrity trailer is cut short"
	}
	signed := b[rmcpHeaderLength : len(b)-s.suite.authCodeBytes]
	if !hmac.Equal(b[len(b)-s.suite.authCodeBytes:], s.mac(s.k1, signed)[:s.suite.authCodeBytes]) {
		return nil, "its integrity code is not what the session's key makes"
	}
	return s.decrypt(payload)
}

// ipmiChecksum is the two's complement checksum of b, which makes b and it
// add up to 0.
func ipmiChecksum(b []byte) byte {
	var sum byte
	for _, c := range b {
		sum += c
	}
	return -sum
}

// close ends the session (Close Session, App 0x3c), not waiting long for
// its answer, and even after the scrape's deadline: a BMC frees a session
// that is not closed only when it times out, and some keep few.
func (s *ipmiSession) close(ctx context.Context) {
	if !s.active {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ipmiCloseTimeout)
	defer cancel()
	s.sends = 1
	_, _ = s.command(ctx, netFnApp, cmdCloseSession, 0, binary.LittleEndian.AppendUint32(nil, s.managed), "Close Session")
}
