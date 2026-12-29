// Package ipmitest is a stand-in BMC for the ipmi request type's tests: it
// answers IPMI 2.0 over the LAN (RMCP+) on a UDP port of 127.0.0.1, opens
// sessions with the RAKP login under cipher suites 3 and 17, and answers
// the commands the type asks from what a test sets: the device, the
// chassis, the Sensor Data Records and their readings, the SEL and DCMI's
// power reading.
package ipmitest

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // G505: cipher suite 3 is HMAC-SHA1
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"net"
	"sync"
	"testing"
)

// The network functions and commands the stand-in answers.
const (
	NetFnChassis = 0x00
	NetFnSensor  = 0x04
	NetFnApp     = 0x06
	NetFnStorage = 0x0a
	NetFnGroup   = 0x2c

	CmdGetDeviceID          = 0x01
	CmdGetChassisStatus     = 0x01
	CmdSetSessionPrivilege  = 0x3b
	CmdCloseSession         = 0x3c
	CmdGetSensorReading     = 0x2d
	CmdGetSDRRepositoryInfo = 0x20
	CmdReserveSDRRepository = 0x22
	CmdGetSDR               = 0x23
	CmdGetSELInfo           = 0x40
	CmdGetSELEntry          = 0x43
	CmdDCMIGetPowerReading  = 0x02
)

// Asked is a command the BMC was asked in a session.
type Asked struct {
	NetFn, Cmd byte
	LUN        byte
}

// BMC is a stand-in BMC. A test sets its fields before it is asked, or
// within Edit.
type BMC struct {
	mu sync.Mutex
	// Addr is the address it listens on, 127.0.0.1:port.
	Addr string
	// Users are the users and their passwords; Kg the BMC key, the
	// password standing for it when empty. MaxPrivilege is the highest
	// privilege a user may have, administrator (4) when 0.
	Users        map[string]string
	Kg           []byte
	MaxPrivilege byte
	// Suites are the cipher suites it offers, 3 and 17 when empty.
	Suites []int
	// ShortRefusals ends a refusal of the session's set-up after its
	// status, leaving out the console's session ID, as ipmi_sim does.
	// RefuseRAKP3 is the status RAKP 3 is refused with, none when 0.
	ShortRefusals bool
	RefuseRAKP3   byte
	// Device is Get Device ID's answer, Chassis Get Chassis Status's, SEL
	// Get SEL Info's and Power DCMI Get Power Reading's, each after its
	// completion code; a nil Power answers invalid command.
	Device, Chassis, SEL, Power []byte
	// records are the SDR repository's records, each whole with its
	// header (AddRecords); SDRAdded and SDRErased the timestamps Get SDR
	// Repository Info gives.
	records             [][]byte
	SDRAdded, SDRErased uint32
	// SELEntries are the event log's entries, 16 bytes each, their record
	// IDs their first two, which Get SEL Entry answers in order; SEL is
	// not changed with them.
	SELEntries [][]byte
	// Readings are each sensor's Get Sensor Reading answer, by its number;
	// a sensor without one answers 0xcb, not present.
	Readings map[byte][]byte
	// PartialSDR answers 0xca to a Get SDR that asks for more than 16
	// bytes, as a BMC that cannot answer a record at once does, and
	// CancelReservation cancels the reservation after that many Get SDR
	// answers, once.
	PartialSDR bool
	// RefuseSDR is the completion code Get SDR answers for a record, by its
	// ID, when more than its header is asked for.
	RefuseSDR         map[uint16]byte
	CancelReservation int
	// Codes answer a command with a completion code, by netFn and cmd, and
	// Ignore leaves it unanswered, as a BMC that hangs on it does.
	Codes  map[[2]byte]byte
	Ignore map[[2]byte]bool
	// Drop drops that many datagrams first, as a lossy network does, and
	// LoseAnswers that many answers to the session's requests, which the
	// BMC has then seen: as a BMC does, it drops a request whose session
	// sequence number it has seen.
	Drop, LoseAnswers int
	// CloseAfter closes the BMC's socket once it has answered that command,
	// by netFn and cmd, so that what is sent after it is refused.
	CloseAfter *[2]byte

	conn        net.PacketConn
	asked       []Asked
	sessions    map[uint32]*session
	reservation uint16
	sdrAnswers  int
	closing     bool
}

type session struct {
	console, managed uint32
	suite            int
	rm, rc, guid     []byte
	user             []byte // role, length, name
	password         []byte
	privilege        byte
	sik, k1, k2      []byte
	active           bool
	sequence         uint32
	seen             map[uint32]bool // the session sequence numbers received
}

// Start starts a BMC with one user, monitor, of password secret, closed
// when the test ends.
func Start(t *testing.T) *BMC {
	t.Helper()
	conn, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &BMC{
		Addr: conn.LocalAddr().String(), conn: conn, Users: map[string]string{"monitor": "secret"},
		Device:   []byte{0x20, 0x81, 0x03, 0x45, 0x02, 0xbf, 0xa2, 0x02, 0x00, 0x00, 0x01},
		Chassis:  []byte{0x21, 0x00, 0x00},
		SEL:      []byte{0x51, 0x0c, 0x00, 0x00, 0x10, 0x00, 0x10, 0x10, 0x60, 0xff, 0xff, 0xff, 0xff, 0x02},
		Readings: map[byte][]byte{}, sessions: map[uint32]*session{},
	}
	t.Cleanup(func() { _ = conn.Close() })
	go b.serve()
	return b
}

// Edit changes the BMC under its lock.
func (b *BMC) Edit(edit func(*BMC)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	edit(b)
}

// AddRecords appends records to the SDR repository.
func (b *BMC) AddRecords(records ...[]byte) {
	b.Edit(func(b *BMC) { b.records = append(b.records, records...) })
}

// Asked is the commands asked so far, in order.
func (b *BMC) Asked() []Asked {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]Asked{}, b.asked...)
}

// Sessions is the sessions open: opened and not closed.
func (b *BMC) Sessions() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, s := range b.sessions {
		if s.active {
			n++
		}
	}
	return n
}

func (b *BMC) serve() {
	buffer := make([]byte, 2048)
	for {
		n, from, err := b.conn.ReadFrom(buffer)
		if err != nil {
			return
		}
		b.mu.Lock()
		var answer []byte
		if b.Drop > 0 {
			b.Drop--
		} else {
			answer = b.answer(append([]byte{}, buffer[:n]...))
		}
		closing := b.closing
		b.mu.Unlock()
		if answer != nil {
			_, _ = b.conn.WriteTo(answer, from)
		}
		if closing {
			_ = b.conn.Close()
			return
		}
	}
}

func hashOf(suite int) func() hash.Hash {
	if suite == 17 {
		return sha256.New
	}
	return sha1.New
}

func mac(h func() hash.Hash, key []byte, parts ...[]byte) []byte {
	m := hmac.New(h, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }

// datagram writes a datagram of payload kind; an active session's is
// encrypted and signed.
func datagram(s *session, kind byte, sessionID uint32, payload []byte) []byte {
	if s != nil && s.active {
		kind |= 0xc0
		pad := (16 - (len(payload)+1)%16) % 16
		plain := append([]byte{}, payload...)
		for i := 1; i <= pad; i++ {
			plain = append(plain, byte(i))
		}
		plain = append(plain, byte(pad))
		block, _ := aes.NewCipher(s.k2[:16])
		out := make([]byte, 16+len(plain))
		_, _ = rand.Read(out[:16])
		cipher.NewCBCEncrypter(block, out[:16]).CryptBlocks(out[16:], plain) //nolint:gosec // G407: the IV is the random bytes read into it above
		payload = out
		s.sequence++
	}
	b := []byte{0x06, 0, 0xff, 0x07, 0x06, kind}
	b = append(b, le32(sessionID)...)
	var sequence uint32
	if s != nil && s.active {
		sequence = s.sequence
	}
	b = append(b, le32(sequence)...)
	b = binary.LittleEndian.AppendUint16(b, uint16(len(payload))) //nolint:gosec // a small payload
	b = append(b, payload...)
	if s != nil && s.active {
		pad := (4 - (len(b)-4+2)%4) % 4
		b = append(b, bytes.Repeat([]byte{0xff}, pad)...)
		b = append(b, byte(pad), 0x07)
		n := 12
		if s.suite == 17 {
			n = 16
		}
		b = append(b, mac(hashOf(s.suite), s.k1, b[4:])[:n]...)
	}
	return b
}

// answer is the BMC's answer to a datagram, nil for none.
func (b *BMC) answer(d []byte) []byte {
	if len(d) < 16 || d[0] != 0x06 || d[3] != 0x07 || d[4] != 0x06 {
		return nil
	}
	kind, sessionID := d[5], binary.LittleEndian.Uint32(d[6:])
	length := int(binary.LittleEndian.Uint16(d[14:]))
	if 16+length > len(d) {
		return nil
	}
	payload := d[16 : 16+length]
	switch kind & 0x3f {
	case 0x10:
		return b.openSession(payload)
	case 0x12:
		return b.rakp1(payload)
	case 0x14:
		return b.rakp3(payload)
	case 0x00:
		s := b.sessions[sessionID]
		if s == nil || !s.active || kind&0xc0 != 0xc0 {
			return nil
		}
		n := 12
		if s.suite == 17 {
			n = 16
		}
		if len(d) < 16+length+2+n || !hmac.Equal(d[len(d)-n:], mac(hashOf(s.suite), s.k1, d[4:len(d)-n])[:n]) {
			return nil
		}
		block, _ := aes.NewCipher(s.k2[:16])
		if len(payload) < 32 || len(payload)%16 != 0 {
			return nil
		}
		plain := make([]byte, len(payload)-16)
		cipher.NewCBCDecrypter(block, payload[:16]).CryptBlocks(plain, payload[16:])
		pad := int(plain[len(plain)-1])
		if pad+1 > len(plain) {
			return nil
		}
		message := plain[:len(plain)-1-pad]
		sequence := binary.LittleEndian.Uint32(d[10:])
		if len(message) < 7 || s.seen[sequence] {
			return nil
		}
		if s.seen == nil {
			s.seen = map[uint32]bool{}
		}
		s.seen[sequence] = true
		if b.Ignore[[2]byte{message[1] >> 2, message[5]}] {
			b.asked = append(b.asked, Asked{NetFn: message[1] >> 2, Cmd: message[5], LUN: message[1] & 3})
			return nil
		}
		answer := datagram(s, 0x00, s.console, b.command(s, message))
		if b.LoseAnswers > 0 {
			b.LoseAnswers--
			return nil
		}
		return answer
	}
	return nil
}

func (b *BMC) suites() []int {
	if len(b.Suites) == 0 {
		return []int{3, 17}
	}
	return b.Suites
}

// refusal is the set-up answer of kind that refuses with status: answer, the
// tag to the console's session ID, or its first two bytes with ShortRefusals.
func (b *BMC) refusal(kind byte, answer []byte, status byte) []byte {
	answer[1] = status
	if b.ShortRefusals {
		answer = answer[:2]
	}
	return datagram(nil, kind, 0, answer)
}

func (b *BMC) openSession(p []byte) []byte {
	if len(p) < 32 {
		return nil
	}
	console := binary.LittleEndian.Uint32(p[4:])
	suite := 0
	for _, offered := range b.suites() {
		auth, integrity := byte(1), byte(1)
		if offered == 17 {
			auth, integrity = 3, 4
		}
		if p[12] == auth && p[20] == integrity && p[28] == 1 {
			suite = offered
		}
	}
	answer := []byte{p[0], 0, p[1], 0}
	answer = append(answer, le32(console)...)
	if suite == 0 {
		return b.refusal(0x11, answer, 0x11)
	}
	var id [4]byte
	_, _ = rand.Read(id[:])
	managed := binary.LittleEndian.Uint32(id[:]) | 1
	b.sessions[managed] = &session{console: console, managed: managed, suite: suite}
	answer = append(answer, le32(managed)...)
	answer = append(answer, p[8:32]...)
	return datagram(nil, 0x11, 0, answer)
}

func (b *BMC) rakp1(p []byte) []byte {
	if len(p) < 28 {
		return nil
	}
	s := b.sessions[binary.LittleEndian.Uint32(p[4:])]
	if s == nil {
		return nil
	}
	name := p[28 : 28+int(p[27])]
	answer := []byte{p[0], 0, 0, 0}
	answer = append(answer, le32(s.console)...)
	password, known := b.Users[string(name)]
	most := b.MaxPrivilege
	if most == 0 {
		most = 4
	}
	switch {
	case !known:
		return b.refusal(0x13, answer, 0x0d)
	case p[24]&0x0f > most:
		return b.refusal(0x13, answer, 0x09)
	}
	s.rm = append([]byte{}, p[8:24]...)
	s.rc, s.guid = make([]byte, 16), make([]byte, 16)
	_, _ = rand.Read(s.rc)
	_, _ = rand.Read(s.guid)
	s.user = append([]byte{p[24], p[27]}, name...)
	s.password = []byte(password)
	s.privilege = p[24] & 0x0f
	answer = append(answer, s.rc...)
	answer = append(answer, s.guid...)
	answer = append(answer, mac(hashOf(s.suite), s.password, le32(s.console), le32(s.managed), s.rm, s.rc, s.guid, s.user)...)
	return datagram(nil, 0x13, 0, answer)
}

func (b *BMC) rakp3(p []byte) []byte {
	if len(p) < 8 {
		return nil
	}
	s := b.sessions[binary.LittleEndian.Uint32(p[4:])]
	if s == nil || s.rm == nil {
		return nil
	}
	h := hashOf(s.suite)
	answer := []byte{p[0], 0, 0, 0}
	answer = append(answer, le32(s.console)...)
	if b.RefuseRAKP3 != 0 {
		return b.refusal(0x15, answer, b.RefuseRAKP3)
	}
	if !hmac.Equal(p[8:], mac(h, s.password, s.rc, le32(s.console), s.user)) {
		return b.refusal(0x15, answer, 0x0f)
	}
	kg := b.Kg
	if len(kg) == 0 {
		kg = s.password
	}
	s.sik = mac(h, kg, s.rm, s.rc, s.user)
	s.k1 = mac(h, s.sik, bytes.Repeat([]byte{1}, 20))
	s.k2 = mac(h, s.sik, bytes.Repeat([]byte{2}, 20))
	n := 12
	if s.suite == 17 {
		n = 16
	}
	answer = append(answer, mac(h, s.sik, s.rm, le32(s.managed), s.guid)[:n]...)
	reply := datagram(nil, 0x15, 0, answer)
	s.active = true
	// The session's privilege starts at user.
	s.privilege = min(s.privilege, 2)
	return reply
}

// command answers an IPMI request message of the session.
func (b *BMC) command(s *session, m []byte) []byte {
	netFn, lun, rqSeq, cmd, data := m[1]>>2, m[1]&3, m[4]>>2, m[5], m[6:len(m)-1]
	b.asked = append(b.asked, Asked{NetFn: netFn, Cmd: cmd, LUN: lun})
	b.closing = b.CloseAfter != nil && *b.CloseAfter == [2]byte{netFn, cmd}
	code, out := b.respond(s, netFn, cmd, data)
	if forced, ok := b.Codes[[2]byte{netFn, cmd}]; ok {
		code, out = forced, nil
	}
	head := []byte{0x81, (netFn|1)<<2 | lun}
	head = append(head, checksum(head))
	body := append([]byte{0x20, rqSeq << 2, cmd, code}, out...)
	return append(append(head, body...), checksum(body))
}

func checksum(b []byte) byte {
	var sum byte
	for _, c := range b {
		sum += c
	}
	return -sum
}

func (b *BMC) respond(s *session, netFn, cmd byte, data []byte) (byte, []byte) {
	switch [2]byte{netFn, cmd} {
	case [2]byte{NetFnApp, CmdGetDeviceID}:
		return 0, b.Device
	case [2]byte{NetFnApp, CmdSetSessionPrivilege}:
		most := b.MaxPrivilege
		if most == 0 {
			most = 4
		}
		if len(data) < 1 || data[0] > most {
			return 0x81, nil
		}
		s.privilege = data[0]
		return 0, []byte{data[0]}
	case [2]byte{NetFnApp, CmdCloseSession}:
		delete(b.sessions, s.managed)
		return 0, nil
	case [2]byte{NetFnChassis, CmdGetChassisStatus}:
		return 0, b.Chassis
	case [2]byte{NetFnStorage, CmdGetSDRRepositoryInfo}:
		info := []byte{0x51}
		info = binary.LittleEndian.AppendUint16(info, uint16(len(b.records))) //nolint:gosec // a few records
		info = append(info, 0xff, 0xff)
		info = append(append(info, le32(b.SDRAdded)...), le32(b.SDRErased)...)
		return 0, append(info, 0x02)
	case [2]byte{NetFnStorage, CmdReserveSDRRepository}:
		b.reservation++
		return 0, binary.LittleEndian.AppendUint16(nil, b.reservation)
	case [2]byte{NetFnStorage, CmdGetSDR}:
		return b.getSDR(data)
	case [2]byte{NetFnSensor, CmdGetSensorReading}:
		if len(data) < 1 || b.Readings[data[0]] == nil {
			return 0xcb, nil
		}
		return 0, b.Readings[data[0]]
	case [2]byte{NetFnStorage, CmdGetSELInfo}:
		return 0, b.SEL
	case [2]byte{NetFnStorage, CmdGetSELEntry}:
		if len(data) < 6 || data[4] != 0 || data[5] != 0xff {
			return 0xc7, nil
		}
		id := binary.LittleEndian.Uint16(data[2:])
		for i, e := range b.SELEntries {
			last := i == len(b.SELEntries)-1
			// 0 is the first entry, 0xffff the last.
			if wanted := id == 0 || id == 0xffff && last || binary.LittleEndian.Uint16(e) == id; !wanted {
				continue
			}
			next := uint16(0xffff)
			if !last {
				next = binary.LittleEndian.Uint16(b.SELEntries[i+1])
			}
			return 0, append(binary.LittleEndian.AppendUint16(nil, next), e...)
		}
		return 0xcb, nil
	case [2]byte{NetFnGroup, CmdDCMIGetPowerReading}:
		if b.Power == nil {
			return 0xc1, nil
		}
		return 0, b.Power
	}
	return 0xc1, nil
}

func (b *BMC) getSDR(data []byte) (byte, []byte) {
	if len(data) < 6 {
		return 0xc7, nil
	}
	if binary.LittleEndian.Uint16(data) != b.reservation {
		return 0xc5, nil
	}
	b.sdrAnswers++
	if b.CancelReservation > 0 && b.sdrAnswers == b.CancelReservation {
		b.reservation++
		return 0xc5, nil
	}
	id, offset, count := binary.LittleEndian.Uint16(data[2:]), int(data[4]), int(data[5])
	for i, r := range b.records {
		if id != 0 && binary.LittleEndian.Uint16(r) != id {
			continue
		}
		next := uint16(0xffff)
		if i+1 < len(b.records) {
			next = binary.LittleEndian.Uint16(b.records[i+1])
		}
		if count == 0xff {
			count = len(r) - offset
		}
		if b.PartialSDR && count > 16 {
			return 0xca, nil
		}
		if code := b.RefuseSDR[binary.LittleEndian.Uint16(r)]; code != 0 && offset > 0 {
			return code, nil
		}
		if offset+count > len(r) {
			return 0xc9, nil
		}
		return 0, append(binary.LittleEndian.AppendUint16(nil, next), r[offset:offset+count]...)
	}
	return 0xcb, nil
}

// Sensor is what a full sensor record says of a sensor.
type Sensor struct {
	ID, Owner     uint16
	Number, LUN   byte
	EntityID      byte
	Instance      byte
	Type, Reading byte // sensor type and event/reading type
	Units1, Unit  byte // the analog format and rate bits, and the base unit
	Modifier      byte
	Linearization byte
	M, B          int // 10 bits each, two's complement
	K1, K2        int // 4 bits each
	Name          string
}

// SELInfo is Get SEL Info's answer of a log of entries, added to and
// erased last at those Unix seconds.
func SELInfo(entries int, added, erased uint32) []byte {
	info := binary.LittleEndian.AppendUint16([]byte{0x51}, uint16(entries)) //nolint:gosec // a test's few entries
	info = append(info, 0x00, 0x10)
	info = append(append(info, le32(added)...), le32(erased)...)
	return append(info, 0x02)
}

// SystemEvent is an entry of the event log of record ID id, a system
// event at the Unix seconds at, of the BMC's sensor number of type
// sensorType, its event direction and type and its event data's first
// byte.
func SystemEvent(id uint16, at uint32, sensorType, number, dirType, data1 byte) []byte {
	e := binary.LittleEndian.AppendUint16(nil, id)
	e = append(append(e, 0x02), le32(at)...)
	return append(e, 0x20, 0x00, 0x04, sensorType, number, dirType, data1, 0xff, 0xff)
}

// FullRecord is the full sensor record (type 0x01) of s.
func FullRecord(s Sensor) []byte {
	r := make([]byte, 48)
	binary.LittleEndian.PutUint16(r, s.ID)
	r[2], r[3] = 0x51, 0x01
	owner := byte(0x20)
	if s.Owner != 0 {
		owner = byte(s.Owner) //nolint:gosec // an owner is a byte
	}
	r[5], r[6], r[7], r[8], r[9] = owner, s.LUN, s.Number, s.EntityID, s.Instance
	r[12], r[13] = s.Type, s.Reading
	r[20], r[21], r[22], r[23] = s.Units1, s.Unit, s.Modifier, s.Linearization
	m, bb := s.M&0x3ff, s.B&0x3ff
	r[24], r[25] = byte(m), byte(m>>8)<<6   //nolint:gosec // the bits of a 10-bit field
	r[26], r[27] = byte(bb), byte(bb>>8)<<6 //nolint:gosec // as above
	r[29] = byte(s.K2&0x0f)<<4 | byte(s.K1&0x0f)
	r[47] = 0xc0 | byte(len(s.Name)) //nolint:gosec // a short name
	r = append(r, s.Name...)
	r[4] = byte(len(r) - 5) //nolint:gosec // a record is under 256 bytes
	return r
}

// CompactRecord is the compact sensor record (type 0x02) of s, shared by
// share sensors whose names take a numeric suffix from offset.
func CompactRecord(s Sensor, share, offset int) []byte {
	r := make([]byte, 32)
	binary.LittleEndian.PutUint16(r, s.ID)
	r[2], r[3] = 0x51, 0x02
	r[5], r[6], r[7], r[8], r[9] = 0x20, s.LUN, s.Number, s.EntityID, s.Instance
	r[12], r[13] = s.Type, s.Reading
	r[20], r[21], r[22] = s.Units1, s.Unit, s.Modifier
	r[23], r[24] = byte(share&0x0f), byte(offset&0x7f)|0x80 //nolint:gosec // the bits of the fields
	r[31] = 0xc0 | byte(len(s.Name))                        //nolint:gosec // a short name
	r = append(r, s.Name...)
	r[4] = byte(len(r) - 5) //nolint:gosec // a record is under 256 bytes
	return r
}
