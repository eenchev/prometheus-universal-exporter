package snmp

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/ber"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// snmpSession is a scrape's requests to its agent: the socket, the
// account, and of v3 the engine and the keys localized to it.
type snmpSession struct {
	conn net.Conn
	// buf is where every datagram is read; one taken is copied out of it.
	buf       []byte
	r         SNMPConfig
	address   snmpAddress
	version   int
	community []byte
	timeout   time.Duration
	retries   int
	requests  int
	// The v3 user, its protocols and passwords, and, once discovered, the
	// engine's ID, boots and time, when that time was read, and the keys
	// localized to it.
	user                 string
	auth                 *snmpAuth
	priv                 *snmpPriv
	authPass, privPass   []byte
	engineID             []byte
	boots, engineTime    uint32
	timeRead             time.Time
	authKey, privKey     []byte
	salt                 uint64
	resynced, discovered bool
}

// newSNMPSession reads the account a scrape reads as: the collector's, or
// a static target's own in its place, and its resend_interval and resends.
func newSNMPSession(c *model.Collector, o fetch.RequestOverrides, address snmpAddress) (*snmpSession, error) {
	r := snmpRequest(c)
	s := &snmpSession{r: r, address: address, version: r.Version, timeout: time.Duration(r.ResendInterval)}
	if r.Resends != nil {
		s.retries = *r.Resends
	}
	if o.ResendInterval != nil && *o.ResendInterval != 0 {
		s.timeout = *o.ResendInterval
	}
	if o.Resends != nil {
		s.retries = *o.Resends
	}
	var err error
	if s.version != 3 {
		s.community, err = snmpReadSecret("community_file", cmp.Or(o.CommunityFile, r.CommunityFile), false)
		return s, err
	}
	s.user = cmp.Or(o.Username, c.Request.Username)
	if r.SecurityLevel != snmpNoAuthNoPriv {
		auth := snmpAuths[r.AuthProtocol]
		s.auth = &auth
		if s.authPass, err = snmpReadSecret("auth_password_file", cmp.Or(o.AuthPasswordFile, r.AuthPasswordFile), true); err != nil {
			return nil, err
		}
	}
	if r.SecurityLevel == snmpAuthPriv {
		priv := snmpPrivs[r.PrivProtocol]
		s.priv = &priv
		if s.privPass, err = snmpReadSecret("priv_password_file", cmp.Or(o.PrivPasswordFile, r.PrivPasswordFile), true); err != nil {
			return nil, err
		}
	}
	var seed [8]byte
	_, _ = rand.Read(seed[:])
	s.salt = binary.BigEndian.Uint64(seed[:])
	return s, nil
}

// snmpPDU is a PDU an agent answered: its kind, request-id, error-status
// and error-index, and its variable bindings.
type snmpPDU struct {
	tag           byte
	requestID     int64
	status, index int64
	varbinds      []snmpVarbind
	// timeReport is a Report that the request was outside the engine's
	// time window, whose time the session now has.
	timeReport bool
}

// snmpVarbind is a variable binding: an object's identifier and its value,
// the tag of its type and its content.
type snmpVarbind struct {
	oid     snmpOID
	tag     byte
	content []byte
}

// errSNMPIgnore is a datagram that is not the answer waited for: another
// request's, sent again before its answer came, or one not of SNMP.
var errSNMPIgnore = errors.New("not the answer to this request")

// snmpRequestID is a request-id or a msgID: random, positive, so that an
// answer to another scrape's request, on a port the system gave this one
// since, is not taken for this one's.
func snmpRequestID() int64 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return int64(binary.BigEndian.Uint32(b[:]) & 0x7fffffff)
}

// exchange sends a PDU of kind tag and returns the answer to it. Its two
// integers after the request-id are 0 and b: error-status and error-index,
// 0 in a request, or GetBulk's non-repeaters, none, and max-repetitions,
// b. The PDU is sent again after
// resend_interval, resends times. For v3 it is also sent once more after a
// Report that the request was outside the engine's time window, with the
// time the Report brings.
func (s *snmpSession) exchange(ctx context.Context, tag byte, b int, oids []snmpOID) (snmpPDU, error) {
	requestID := snmpRequestID()
	pdu := snmpPDUBytes(tag, requestID, 0, b, oids)
	if s.buf == nil {
		s.buf = make([]byte, snmpMaxMessage)
	}
	// The msgIDs of v3 the request was sent with, each sending its own: an
	// answer to an earlier one that comes late is the answer still.
	var msgIDs []int64
	for attempt := 0; attempt <= s.retries; attempt++ {
		message, msgID, err := s.encode(pdu)
		if err != nil {
			return snmpPDU{}, err
		}
		msgIDs = append(msgIDs, msgID)
		s.requests++
		fetch.CountType(ctx, "requests_total", "", 1)
		if attempt > 0 {
			fetch.CountType(ctx, "resends_total", "", 1)
		}
		if _, err := s.conn.Write(message); err != nil {
			return snmpPDU{}, snmpFailure(ctx, fmt.Errorf("sending a request to %s: %w", s.address.hostPort, err))
		}
		wait := time.Now().Add(s.timeout)
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(wait) {
			wait = deadline
		}
		_ = fetch.ReadDeadline(ctx, s.conn, wait)
		for {
			n, err := s.conn.Read(s.buf)
			if err != nil {
				if ctx.Err() != nil {
					return snmpPDU{}, snmpFailure(ctx, fmt.Errorf("waiting for the answer of %s, %d request%s sent: %w", s.address.hostPort, attempt+1, model.Plural(attempt+1), err))
				}
				if errors.Is(err, os.ErrDeadlineExceeded) {
					// The scrape's deadline, which the socket's can reach
					// before the context's timer says so, ends the
					// requests as the deadline's.
					if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
						return snmpPDU{}, fmt.Errorf("waiting for the answer of %s, %d request%s sent: %w", s.address.hostPort, attempt+1, model.Plural(attempt+1), context.DeadlineExceeded)
					}
					break
				}
				// An ICMP port unreachable, which a connected socket
				// reads as a refusal: nothing listens on the port.
				return snmpPDU{}, fmt.Errorf("reading the answer of %s: %w; no agent listens on the port", s.address.hostPort, err)
			}
			// The values of the answer are parts of its datagram, and a walk
			// keeps them all: a copy of its own size, not of the buffer's.
			got, err := s.decode(slices.Clone(s.buf[:n]), msgIDs, requestID)
			if errors.Is(err, errSNMPIgnore) {
				continue
			}
			if err != nil {
				return snmpPDU{}, err
			}
			if got.timeReport {
				// The engine's time is the Report's now: the request is
				// sent again with it, once, not counted as a retry.
				if s.resynced {
					return snmpPDU{}, fmt.Errorf("the agent at %s said twice that the request was outside its time window (usmStatsNotInTimeWindows)", s.address.hostPort)
				}
				s.resynced = true
				// The sendings before had the time that was wrong too: a
				// Report of another of them says nothing new.
				msgIDs = nil
				attempt--
				break
			}
			fetch.CountType(ctx, "varbinds_total", "", uint64(len(got.varbinds)))
			return got, nil
		}
	}
	tries := s.retries + 1
	return snmpPDU{}, fmt.Errorf("no answer from %s to %d requests, each waited for %s; check the agent is up, request.community_file or the v3 user, and that it answers the exporter's address", s.address.hostPort, tries, s.timeout)
}

// snmpPDUBytes is a request PDU: its request-id, the two integers, and a
// variable binding of each identifier with a NULL value.
func snmpPDUBytes(tag byte, requestID int64, a, b int, oids []snmpOID) []byte {
	varbinds := make([][]byte, len(oids))
	for i, oid := range oids {
		varbinds[i] = ber.Element(snmpSequence, snmpOIDBytes(oid), []byte{snmpNull, 0})
	}
	return ber.Element(tag, ber.Int(snmpInteger, requestID), ber.Int(snmpInteger, int64(a)), ber.Int(snmpInteger, int64(b)), ber.Element(snmpSequence, varbinds...))
}

// encode makes the message of a PDU: v1's and v2c's of the community, or
// v3's, signed and encrypted as the user's level asks; and its msgID, 0
// but of v3.
func (s *snmpSession) encode(pdu []byte) ([]byte, int64, error) {
	if s.version != 3 {
		return ber.Element(snmpSequence, ber.Int(snmpInteger, int64(s.version-1)), ber.Element(snmpOctetString, s.community), pdu), 0, nil
	}
	msgID := snmpRequestID()
	var flags byte = 0x04 // reportable
	if s.auth != nil {
		flags |= 0x01
	}
	if s.priv != nil {
		flags |= 0x02
	}
	// Discovery names no engine, no time and no user; after it, the time
	// is the engine's as discovery read it, and the seconds since.
	var engineTime uint32
	user := ""
	if s.discovered {
		engineTime = s.engineTime + uint32(min(time.Since(s.timeRead)/time.Second, math.MaxUint32/2)) //nolint:gosec // G115: bounded
		user = s.user
	}
	scoped := ber.Element(snmpSequence, ber.Element(snmpOctetString, s.engineID), ber.Element(snmpOctetString, []byte(s.r.ContextName)), pdu)
	data := scoped
	var privParams []byte
	if s.priv != nil {
		s.salt++
		privParams = make([]byte, 8)
		if s.priv.des {
			binary.BigEndian.PutUint32(privParams, s.boots)
			binary.BigEndian.PutUint32(privParams[4:], uint32(s.salt)) //nolint:gosec // G115: a counter, wrapping
		} else {
			binary.BigEndian.PutUint64(privParams, s.salt)
		}
		sealed, err := snmpEncrypt(*s.priv, s.privKey, s.boots, engineTime, privParams, scoped)
		if err != nil {
			return nil, 0, err
		}
		data = ber.Element(snmpOctetString, sealed)
	}
	var authParams []byte
	if s.auth != nil {
		authParams = make([]byte, s.auth.trunc)
	}
	message, at := snmpV3Message(msgID, flags, s.engineID, s.boots, engineTime, user, authParams, privParams, data)
	if s.auth != nil {
		copy(message[at:], snmpSign(*s.auth, s.authKey, message))
	}
	return message, msgID, nil
}

// snmpV3Message is a v3 message, and where in it its authentication
// parameters' content is, which the signature is written over.
func snmpV3Message(msgID int64, flags byte, engineID []byte, boots, engineTime uint32, user string, authParams, privParams, data []byte) ([]byte, int) {
	global := ber.Element(snmpSequence, ber.Int(snmpInteger, msgID), ber.Int(snmpInteger, snmpMaxMessage), ber.Element(snmpOctetString, []byte{flags}), ber.Int(snmpInteger, 3))
	head := slices.Concat(ber.Element(snmpOctetString, engineID), ber.Int(snmpInteger, int64(boots)), ber.Int(snmpInteger, int64(engineTime)), ber.Element(snmpOctetString, []byte(user)))
	authTLV := ber.Element(snmpOctetString, authParams)
	usm := ber.Element(snmpSequence, head, authTLV, ber.Element(snmpOctetString, privParams))
	security := ber.Element(snmpOctetString, usm)
	body := slices.Concat(ber.Int(snmpInteger, 3), global, security, data)
	message := ber.Element(snmpSequence, body)
	// The authentication parameters' content is after the message's
	// header, the version, the global data, the security parameters'
	// header, the USM sequence's header, what comes before it in the
	// sequence, and its own header.
	at := (len(message) - len(body)) + len(ber.Int(snmpInteger, 3)) + len(global) + (len(security) - len(usm)) + (len(usm) - (len(head) + len(authTLV) + len(ber.Element(snmpOctetString, privParams)))) + len(head) + (len(authTLV) - len(authParams))
	return message, at
}

// discover asks the engine its ID, boots and time (RFC 3414 § 4): an
// unauthenticated request of no engine, which the agent answers with a
// Report bringing them; then localizes the user's keys to it.
func (s *snmpSession) discover(ctx context.Context) error {
	auth, priv := s.auth, s.priv
	s.auth, s.priv = nil, nil
	_, err := s.exchange(ctx, pduGetRequest, 0, nil)
	s.auth, s.priv = auth, priv
	if err != nil {
		return err
	}
	if len(s.engineID) == 0 {
		return fmt.Errorf("the agent at %s answered discovery with no engine ID", s.address.hostPort)
	}
	s.discovered = true
	if s.auth != nil {
		s.authKey = snmpLocalKey(*s.auth, s.authPass, s.engineID)
	}
	if s.priv != nil {
		s.privKey = snmpPrivKey(*s.auth, *s.priv, s.privPass, s.engineID)
	}
	return nil
}

// decode reads an answer to the request of msgID and requestID. It returns
// the PDU, for v3 with its signature checked and its scoped PDU decrypted.
// It takes the engine's ID, boots and time from discovery's Report and from
// a Report of the time window.
func (s *snmpSession) decode(msg []byte, msgIDs []int64, requestID int64) (snmpPDU, error) {
	start, end, err := snmpExpect(msg, 0, len(msg), snmpSequence, "the message")
	if err != nil {
		return snmpPDU{}, errSNMPIgnore
	}
	version, pos, err := snmpIntAt(msg, start, end, "the version")
	if err != nil {
		return snmpPDU{}, errSNMPIgnore
	}
	if s.version != 3 {
		if version != int64(s.version-1) {
			return snmpPDU{}, errSNMPIgnore
		}
		_, pos, err = snmpExpect(msg, pos, end, snmpOctetString, "the community")
		if err != nil {
			return snmpPDU{}, s.malformed(err)
		}
		pdu, err := snmpDecodePDU(msg, pos, end)
		if err != nil {
			return snmpPDU{}, s.malformed(err)
		}
		if pdu.requestID != requestID {
			return snmpPDU{}, errSNMPIgnore
		}
		if pdu.tag != pduResponse {
			return snmpPDU{}, fmt.Errorf("the agent at %s answered with a PDU of the tag 0x%02x, not a Response", s.address.hostPort, pdu.tag)
		}
		return pdu, nil
	}
	if version != 3 {
		return snmpPDU{}, errSNMPIgnore
	}
	return s.decodeV3(msg, pos, end, msgIDs, requestID)
}

// report reads a Report PDU of a v3 answer: the engine's ID and counters
// discovery asked for, the counters an answer out of the time window gives,
// or the agent's refusal.
func (s *snmpSession) report(pdu snmpPDU, engineID []byte, boots, engineTime int64) (snmpPDU, error) {
	var oid string
	if len(pdu.varbinds) > 0 {
		oid = pdu.varbinds[0].oid.String()
	}
	switch {
	case !s.discovered && oid == snmpUnknownEngineID:
		s.engineID, s.boots, s.engineTime, s.timeRead = append([]byte{}, engineID...), uint32(boots), uint32(engineTime), time.Now() //nolint:gosec // G115: the engine's counters, 31 bits
		return pdu, nil
	case s.discovered && oid == snmpNotInTimeWindow:
		s.boots, s.engineTime, s.timeRead = uint32(boots), uint32(engineTime), time.Now() //nolint:gosec // G115: the engine's counters, 31 bits
		pdu.timeReport = true
		return pdu, nil
	}
	if why, ok := snmpReports[oid]; ok {
		return snmpPDU{}, fmt.Errorf("the agent at %s refused the request: %s", s.address.hostPort, why)
	}
	return snmpPDU{}, fmt.Errorf("the agent at %s refused the request with a Report of %s", s.address.hostPort, oid)
}

// malformed is the failure of an answer that is not SNMP as it should be.
func (s *snmpSession) malformed(err error) error {
	return fmt.Errorf("the agent at %s answered a message that is not well formed: %w", s.address.hostPort, err)
}

// decodeV3 reads the rest of a v3 message, from pos.
func (s *snmpSession) decodeV3(msg []byte, pos, end int, msgIDs []int64, requestID int64) (snmpPDU, error) {
	gStart, gEnd, err := snmpExpect(msg, pos, end, snmpSequence, "the global data")
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	gotID, at, err := snmpIntAt(msg, gStart, gEnd, "the msgID")
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	if !slices.Contains(msgIDs, gotID) {
		return snmpPDU{}, errSNMPIgnore
	}
	_, at, err = snmpIntAt(msg, at, gEnd, "the msgMaxSize")
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	fStart, fEnd, err := snmpExpect(msg, at, gEnd, snmpOctetString, "the msgFlags")
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	if fEnd-fStart != 1 {
		return snmpPDU{}, s.malformed(fmt.Errorf("the msgFlags are %d bytes, not one", fEnd-fStart))
	}
	flags := msg[fStart]
	secStart, secEnd, err := snmpExpect(msg, gEnd, end, snmpOctetString, "the security parameters")
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	usmStart, usmEnd, err := snmpExpect(msg, secStart, secEnd, snmpSequence, "the USM parameters")
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	var fields [6][2]int
	at = usmStart
	for i, tag := range []byte{snmpOctetString, snmpInteger, snmpInteger, snmpOctetString, snmpOctetString, snmpOctetString} {
		fs, fe, err := snmpExpect(msg, at, usmEnd, tag, "a USM parameter")
		if err != nil {
			return snmpPDU{}, s.malformed(err)
		}
		fields[i], at = [2]int{fs, fe}, fe
	}
	engineID := msg[fields[0][0]:fields[0][1]]
	boots, err := ber.IntValue(msg[fields[1][0]:fields[1][1]])
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	engineTime, err := ber.IntValue(msg[fields[2][0]:fields[2][1]])
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	if s.discovered && string(engineID) != string(s.engineID) {
		return snmpPDU{}, fmt.Errorf("the agent at %s answered for the engine %x, not %x, which discovery found", s.address.hostPort, engineID, s.engineID)
	}
	if flags&0x01 != 0 {
		if s.auth == nil || s.authKey == nil {
			return snmpPDU{}, errSNMPIgnore
		}
		zeroed := append([]byte{}, msg...)
		clear(zeroed[fields[4][0]:fields[4][1]])
		if want := snmpSign(*s.auth, s.authKey, zeroed); !hmac.Equal(msg[fields[4][0]:fields[4][1]], want) {
			return snmpPDU{}, fmt.Errorf("the answer of %s is signed wrong; the agent's key for the user is not the one request.auth_password_file makes, or the answer was changed on the way", s.address.hostPort)
		}
	}
	var scoped []byte
	switch {
	case flags&0x02 != 0:
		if s.priv == nil || s.privKey == nil || flags&0x01 == 0 {
			return snmpPDU{}, s.malformed(errors.New("the answer is encrypted, and the request was not"))
		}
		sStart, sEnd, err := snmpExpect(msg, secEnd, end, snmpOctetString, "the encrypted PDU")
		if err != nil {
			return snmpPDU{}, s.malformed(err)
		}
		scoped, err = snmpDecrypt(*s.priv, s.privKey, uint32(boots), uint32(engineTime), msg[fields[5][0]:fields[5][1]], msg[sStart:sEnd]) //nolint:gosec // G115: the engine's counters, 31 bits
		if err != nil {
			return snmpPDU{}, fmt.Errorf("decrypting the answer of %s: %w", s.address.hostPort, err)
		}
	default:
		scoped = msg[secEnd:end]
	}
	sStart, sEnd, err := snmpExpect(scoped, 0, len(scoped), snmpSequence, "the scoped PDU")
	if err != nil {
		if flags&0x02 != 0 {
			return snmpPDU{}, fmt.Errorf("decrypting the answer of %s gave no scoped PDU; check request.priv_protocol and the password of request.priv_password_file", s.address.hostPort)
		}
		return snmpPDU{}, s.malformed(err)
	}
	_, at, err = snmpExpect(scoped, sStart, sEnd, snmpOctetString, "the context engine ID")
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	_, at, err = snmpExpect(scoped, at, sEnd, snmpOctetString, "the context name")
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	pdu, err := snmpDecodePDU(scoped, at, sEnd)
	if err != nil {
		return snmpPDU{}, s.malformed(err)
	}
	if pdu.tag == pduReport {
		return s.report(pdu, engineID, boots, engineTime)
	}
	if pdu.requestID != requestID {
		return snmpPDU{}, errSNMPIgnore
	}
	if pdu.tag != pduResponse {
		return snmpPDU{}, fmt.Errorf("the agent at %s answered with a PDU of the tag 0x%02x, not a Response", s.address.hostPort, pdu.tag)
	}
	if s.auth != nil && flags&0x01 == 0 {
		return snmpPDU{}, fmt.Errorf("the agent at %s answered without signing its answer, which security_level %s asks of it", s.address.hostPort, s.r.SecurityLevel)
	}
	if s.priv != nil && flags&0x02 == 0 {
		return snmpPDU{}, fmt.Errorf("the agent at %s answered without encrypting its answer, which security_level %s asks of it", s.address.hostPort, s.r.SecurityLevel)
	}
	return pdu, nil
}

// snmpDecodePDU reads the PDU at pos.
func snmpDecodePDU(buf []byte, pos, end int) (snmpPDU, error) {
	tag, start, stop, err := snmpNext(buf, pos, end)
	if err != nil {
		return snmpPDU{}, fmt.Errorf("reading the PDU: %w", err)
	}
	pdu := snmpPDU{tag: tag}
	var at int
	if pdu.requestID, at, err = snmpIntAt(buf, start, stop, "the request-id"); err != nil {
		return snmpPDU{}, err
	}
	if pdu.status, at, err = snmpIntAt(buf, at, stop, "the error-status"); err != nil {
		return snmpPDU{}, err
	}
	if pdu.index, at, err = snmpIntAt(buf, at, stop, "the error-index"); err != nil {
		return snmpPDU{}, err
	}
	vStart, vEnd, err := snmpExpect(buf, at, stop, snmpSequence, "the variable bindings")
	if err != nil {
		return snmpPDU{}, err
	}
	for at = vStart; at < vEnd; {
		bStart, bEnd, err := snmpExpect(buf, at, vEnd, snmpSequence, "a variable binding")
		if err != nil {
			return snmpPDU{}, err
		}
		oStart, oEnd, err := snmpExpect(buf, bStart, bEnd, snmpTagOID, "a variable binding's name")
		if err != nil {
			return snmpPDU{}, err
		}
		oid, err := snmpOIDValue(buf[oStart:oEnd])
		if err != nil {
			return snmpPDU{}, err
		}
		valueTag, cStart, cEnd, err := snmpNext(buf, oEnd, bEnd)
		if err != nil {
			return snmpPDU{}, fmt.Errorf("reading the value of %s: %w", oid, err)
		}
		pdu.varbinds = append(pdu.varbinds, snmpVarbind{oid: oid, tag: valueTag, content: buf[cStart:cEnd]})
		at = bEnd
	}
	return pdu, nil
}

// snmpErrorStatuses are the names of a PDU's error-status (RFC 3416 § 3).
var snmpErrorStatuses = []string{"noError", "tooBig", "noSuchName", "badValue", "readOnly", "genErr", "noAccess", "wrongType", "wrongLength", "wrongEncoding", "wrongValue", "noCreation", "inconsistentValue", "resourceUnavailable", "commitFailed", "undoFailed", "authorizationError", "notWritable", "inconsistentName"}

// snmpStatusName is an error-status by its name.
func snmpStatusName(status int64) string {
	if status >= 0 && status < int64(len(snmpErrorStatuses)) {
		return snmpErrorStatuses[status]
	}
	return "error-status " + strconv.FormatInt(status, 10)
}

// get reads the objects of request.get named names, snmpGetChunk to a
// request. It returns those the agent has, each written as snmpValue writes
// it. A noSuchName, v1's answer, which some agents give v2c too, takes the
// object it names out of the request, and the rest are asked again; of one
// object it needs to name none. A tooBig halves the request.
func (s *snmpSession) get(ctx context.Context, names []string, hexNames map[string]bool) (map[string]snmpGot, error) {
	out := map[string]snmpGot{}
	for len(names) > 0 {
		chunk := names[:min(snmpGetChunk, len(names))]
		names = names[len(chunk):]
		for len(chunk) > 0 {
			oids := make([]snmpOID, len(chunk))
			for i, name := range chunk {
				oids[i], _ = parseSNMPOID(s.r.Get[name])
			}
			pdu, err := s.exchange(ctx, pduGetRequest, 0, oids)
			if err != nil {
				return nil, err
			}
			if pdu.status == 2 && len(chunk) == 1 {
				break // the one object asked for is the one missing
			}
			switch {
			case pdu.status == 2 && pdu.index >= 1 && pdu.index <= int64(len(chunk)):
				chunk = slices.Delete(slices.Clone(chunk), int(pdu.index-1), int(pdu.index))
				continue
			case pdu.status == 1 && len(chunk) > 1:
				half := len(chunk) / 2
				names = append(slices.Clone(chunk[half:]), names...)
				chunk = chunk[:half]
				continue
			case pdu.status != 0:
				return nil, fmt.Errorf("the agent at %s answered the Get of %s with %s", s.address.hostPort, snmpNamed(chunk, oids, pdu.index), snmpStatusName(pdu.status))
			case len(pdu.varbinds) != len(oids):
				return nil, fmt.Errorf("the agent at %s answered a Get of %d objects with %d values", s.address.hostPort, len(oids), len(pdu.varbinds))
			}
			for i, vb := range pdu.varbinds {
				if vb.oid.compare(oids[i]) != 0 {
					return nil, fmt.Errorf("the agent at %s answered the Get of %s with %s in its place", s.address.hostPort, oids[i], vb.oid)
				}
				typeName, value, ok, err := snmpValue(vb, hexNames[chunk[i]])
				if err != nil {
					return nil, fmt.Errorf("the value of %s (%s) from %s: %w", chunk[i], oids[i], s.address.hostPort, err)
				}
				if ok {
					out[chunk[i]] = snmpGot{Type: typeName, Value: value}
				}
			}
			chunk = nil
		}
	}
	return out, nil
}

// snmpNamed names the object an error-index points at, or every object of
// a request when it points at none.
func snmpNamed(names []string, oids []snmpOID, index int64) string {
	if index >= 1 && index <= int64(len(names)) {
		return fmt.Sprintf("%s (%s)", names[index-1], oids[index-1])
	}
	return strings.Join(names, ", ")
}

// walkTable walks each column of a table and merges the columns into rows
// by their index, in the order of the index.
func (s *snmpSession) walkTable(ctx context.Context, table string, hexNames map[string]bool) ([]map[string]any, error) {
	rows := map[string]map[string]any{}
	indexes := map[string]snmpOID{}
	columns := s.r.Walk[table]
	for _, column := range model.SortedKeys(columns) {
		root, _ := parseSNMPOID(columns[column])
		values, err := s.walk(ctx, root, table+"."+column)
		if err != nil {
			return nil, err
		}
		for _, vb := range values {
			index := vb.oid[len(root):]
			key := index.String()
			_, value, ok, err := snmpValue(vb, hexNames[table+"."+column])
			if err != nil {
				return nil, fmt.Errorf("the value of %s.%s at %s from %s: %w", table, column, vb.oid, s.address.hostPort, err)
			}
			if !ok {
				continue
			}
			row, found := rows[key]
			if !found {
				row = map[string]any{"index": key}
				rows[key], indexes[key] = row, index
			}
			row[column] = value
		}
	}
	keys := model.SortedKeys(rows)
	slices.SortFunc(keys, func(a, b string) int { return indexes[a].compare(indexes[b]) })
	out := make([]map[string]any, len(keys))
	for i, key := range keys {
		out[i] = rows[key]
	}
	return out, nil
}

// walk reads the values under root. v1 uses GetNext, one value a request,
// until noSuchName. v2c and v3 use GetBulk of max_repetitions, halved on a
// tooBig, until a value is past root or endOfMibView, or what an agent
// answers in its place: noSuchName, noSuchObject or noSuchInstance. Each value must be
// past the one before it, which a walk of an agent that loops is not. There
// are at most walk_limit of them.
func (s *snmpSession) walk(ctx context.Context, root snmpOID, name string) ([]snmpVarbind, error) {
	var out []snmpVarbind
	last := root
	repetitions := s.r.MaxRepetitions
	for {
		var pdu snmpPDU
		var err error
		if s.version == 1 {
			pdu, err = s.exchange(ctx, pduGetNextRequest, 0, []snmpOID{last})
		} else {
			pdu, err = s.exchange(ctx, pduGetBulkRequest, repetitions, []snmpOID{last})
		}
		if err != nil {
			return nil, err
		}
		switch {
		case pdu.status == 2:
			// v1's end of the walk, which some agents answer v2c with too.
			return out, nil
		case pdu.status == 1 && repetitions > 1:
			repetitions /= 2
			continue
		case pdu.status != 0:
			return nil, fmt.Errorf("the agent at %s answered the walk of %s (%s) with %s", s.address.hostPort, name, root, snmpStatusName(pdu.status))
		case len(pdu.varbinds) == 0:
			return nil, fmt.Errorf("the agent at %s answered the walk of %s (%s) with no value", s.address.hostPort, name, root)
		}
		for _, vb := range pdu.varbinds {
			switch vb.tag {
			case snmpEndOfMibView, snmpNoSuchObject, snmpNoSuchInstance:
				// The last two are a Get's to answer, but some agents end a
				// walk with them, at the identifier asked for.
				return out, nil
			}
			if !vb.oid.under(root) {
				return out, nil
			}
			if vb.oid.compare(last) <= 0 {
				return nil, fmt.Errorf("the agent at %s answered the walk of %s with %s after %s, which is not past it; the agent's walk would go round", s.address.hostPort, name, vb.oid, last)
			}
			out = append(out, vb)
			if len(out) > s.r.WalkLimit {
				return nil, model.MarkError(model.Errorf("the walk of %s (%s) at %s has more than request.walk_limit's %d values; raise it, or walk a narrower column", name, root, s.address.hostPort, model.Size(s.r.WalkLimit)), model.ErrLimitExceeded)
			}
			last = vb.oid
		}
	}
}
