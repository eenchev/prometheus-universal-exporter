package mongodb

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/md5"  //nolint:gosec // G501: SCRAM-SHA-1 on MongoDB hashes the password with MD5 first, as the server stores it
	"crypto/sha1" //nolint:gosec // G505: SCRAM-SHA-1 is defined over SHA-1 (RFC 5802)
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"syscall"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// MongoDB's wire protocol, OP_MSG (MongoDB 3.6 on): a 16-byte header
// (length, request ID, the ID answered, opcode), flags, and sections, of
// which a command and its answer have one, a BSON document. A command names
// its database in $db; its answer says ok: 1, or ok: 0 with a code and a
// message.

const (
	opMsg        = 2013
	opCompressed = 2012
	// compressorZlib is zlib's id in OP_COMPRESSED.
	compressorZlib = 2
	// mongoMaxMessage is MongoDB's own bound on a message, 48 MB.
	mongoMaxMessage = 48_000_000
	// The flags of an answer: a CRC-32C after its sections, and more
	// answers to come, which a command that is not a cursor's never asks.
	flagChecksum   = 1 << 0
	flagMoreToCome = 1 << 1

	// The codes a scrape tells apart (MongoDB's error_codes.yml).
	codeUnauthorized         = 13
	codeAuthenticationFailed = 18
	codeCommandNotFound      = 59
	codeNoReplicationEnabled = 76
)

// errMongoProtocol is wrapped by an answer that is not MongoDB's protocol.
var errMongoProtocol = errors.New("not MongoDB's wire protocol")

// mongoConn is a scrape's connection to the server.
type mongoConn struct {
	*fetch.NetConn
	ctx       context.Context
	server    string
	user      string // the collector's username, "" without a login
	tls       bool   // the connection speaks TLS
	requestID int32
	limit     int64
	left      int64
	// compress says the server took zlib, which commands but the login's
	// and hello are then sent in, and answered in.
	compress bool
	// asks is the hello the server is greeted with, and hello its answer.
	asks  bsonDoc
	hello map[string]any
}

// uncompressed are the commands MongoDB's compression spec sends as they
// are: hello's, which agrees on a compressor, and the login's. They carry
// no $readPreference either.
var uncompressed = map[string]bool{"hello": true, "isMaster": true, "saslStart": true, "saslContinue": true}

// mongoCommandError is a command the server answered with ok: 0.
type mongoCommandError struct {
	server, command string
	code            int64
	name, message   string
}

func (e *mongoCommandError) Error() string {
	name := ""
	if e.name != "" {
		name = " " + e.name
	}
	if e.code == 0 {
		return fmt.Sprintf("%s refused %s%s: %s", e.server, e.command, name, fetch.BrokerSaid(e.message))
	}
	return fmt.Sprintf("%s answered %s with error %d%s: %s", e.server, e.command, e.code, name, fetch.BrokerSaid(e.message))
}

// refused says whether err is a command the server answered with ok: 0,
// with a code or, as mongos and older servers refuse some, without one.
func refused(err error) bool {
	_, ok := errors.AsType[*mongoCommandError](err)
	return ok
}

// codeOf is err's MongoDB error code, 0 for an error of another kind and
// for one without a code.
func codeOf(err error) int64 {
	if command, ok := errors.AsType[*mongoCommandError](err); ok {
		return command.code
	}
	return 0
}

// command runs cmd on database db and returns its answer, the response
// metadata every answer of a replica set carries ($clusterTime,
// operationTime) and ok taken out.
func (c *mongoConn) command(db string, cmd bsonDoc) (map[string]any, error) {
	fetch.CountType(c.ctx, "commands_total", "", 1)
	answer, err := c.send(db, cmd)
	if err != nil {
		fetch.CountType(c.ctx, "command_errors_total", "", 1)
	}
	return answer, err
}

// send sends cmd and reads its answer, as command does, counting nothing.
// To a member of a replica set, a command but hello's and the login's says
// that a secondary may answer it, as drivers say on a direct connection:
// without that, a secondary refuses listDatabases, dbStats, listCollections
// and aggregate (NotPrimaryNoSecondaryOk). mongos, which would choose the
// members it asks by it, names no set in its hello and is not told.
func (c *mongoConn) send(db string, cmd bsonDoc) (map[string]any, error) {
	name := cmd[0].key
	doc := append(append(bsonDoc{}, cmd...), bsonElem{"$db", db})
	if c.hello["setName"] != nil && !uncompressed[name] {
		doc = append(doc, bsonElem{"$readPreference", bsonDoc{{"mode", "primaryPreferred"}}})
	}
	body := doc.encode()
	c.requestID++
	message := make([]byte, 16, 16+5+len(body))
	binary.LittleEndian.PutUint32(message[4:], uint32(c.requestID)) //nolint:gosec // G115: the bits of the ID
	binary.LittleEndian.PutUint32(message[12:], opMsg)
	message = append(binary.LittleEndian.AppendUint32(message, 0), 0) // flags, a body section
	message = append(message, body...)
	binary.LittleEndian.PutUint32(message, uint32(len(message))) //nolint:gosec // G115: a command is far under 4 GiB
	if c.compress && !uncompressed[name] {
		message = compressed(message)
	}
	if _, err := c.Write(message); err != nil {
		return nil, c.fail(name, "sending", err)
	}
	var head [16]byte
	if _, err := io.ReadFull(c.Reader, head[:]); err != nil {
		return nil, c.fail(name, "reading the answer to", err)
	}
	size := int64(binary.LittleEndian.Uint32(head[:]))
	switch {
	case size < 21 || size > mongoMaxMessage:
		return nil, fmt.Errorf("%s answered %s with a message of %d bytes, which is %w", c.server, name, size, errMongoProtocol)
	case int32(binary.LittleEndian.Uint32(head[8:])) != c.requestID: //nolint:gosec // G115: the bits of the ID
		return nil, fmt.Errorf("%s answered another request than %s, which is %w", c.server, name, errMongoProtocol)
	case binary.LittleEndian.Uint32(head[12:]) != opMsg && (!c.compress || binary.LittleEndian.Uint32(head[12:]) != opCompressed):
		return nil, fmt.Errorf("%s answered %s with opcode %d, not OP_MSG's, which is %w", c.server, name, binary.LittleEndian.Uint32(head[12:]), errMongoProtocol)
	}
	if c.left -= size; c.left < 0 {
		return nil, tooLarge(c.limit)
	}
	rest := make([]byte, size-16)
	if _, err := io.ReadFull(c.Reader, rest); err != nil {
		return nil, c.fail(name, "reading the answer to", err)
	}
	if binary.LittleEndian.Uint32(head[12:]) == opCompressed {
		var err error
		if rest, err = c.decompress(name, size, rest); err != nil {
			return nil, err
		}
	}
	flags := binary.LittleEndian.Uint32(rest)
	rest = rest[4:]
	if flags&flagChecksum != 0 {
		if len(rest) < 4 {
			return nil, fmt.Errorf("%s answered %s with a message too short for the checksum it says it has, which is %w", c.server, name, errMongoProtocol)
		}
		rest = rest[:len(rest)-4] // a CRC-32C, which TCP's own checks make moot
	}
	if flags&flagMoreToCome != 0 {
		return nil, fmt.Errorf("%s answered %s saying more answers are to come, which no command a scrape sends asks, which is %w", c.server, name, errMongoProtocol)
	}
	var answer map[string]any
	for len(rest) > 0 {
		kind := rest[0]
		if len(rest) < 5 {
			return nil, fmt.Errorf("%s answered %s with a section cut short, which is %w", c.server, name, errMongoProtocol)
		}
		length := int(binary.LittleEndian.Uint32(rest[1:]))
		if length < 4 || 1+length > len(rest) {
			return nil, fmt.Errorf("%s answered %s with a section that does not fit the message, which is %w", c.server, name, errMongoProtocol)
		}
		if kind == 0 {
			doc, err := decodeBSON(rest[1 : 1+length])
			if err != nil {
				return nil, fmt.Errorf("%s answered %s with a document that does not read: %w", c.server, name, err)
			}
			answer = doc
		}
		rest = rest[1+length:]
	}
	if answer == nil {
		return nil, fmt.Errorf("%s answered %s without a document, which is %w", c.server, name, errMongoProtocol)
	}
	ok, _ := number(answer["ok"])
	if ok != 1 {
		code, _ := number(answer["code"])
		codeName, _ := answer["codeName"].(string)
		message, _ := answer["errmsg"].(string)
		return nil, &mongoCommandError{server: c.server, command: name, code: int64(code), name: codeName, message: message}
	}
	for _, key := range []string{"ok", "$clusterTime", "operationTime", "$gleStats", "lastCommittedOpTime", "$configServerState", "$topologyTime"} {
		delete(answer, key)
	}
	return answer, nil
}

// compressed is message, an OP_MSG, as OP_COMPRESSED sends it with zlib:
// its header, the opcode it wraps, the size of the rest, the compressor's
// id and the rest compressed.
func compressed(message []byte) []byte {
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	_, _ = w.Write(message[16:]) // into memory
	_ = w.Close()
	out := make([]byte, 16, 16+9+z.Len())
	copy(out[4:], message[4:12]) // the request ID and the ID answered
	binary.LittleEndian.PutUint32(out[12:], opCompressed)
	out = binary.LittleEndian.AppendUint32(out, opMsg)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(message)-16)) //nolint:gosec // G115: a command is far under 4 GiB
	out = append(out, compressorZlib)
	out = append(out, z.Bytes()...)
	binary.LittleEndian.PutUint32(out, uint32(len(out))) //nolint:gosec // G115: as above
	return out
}

// decompress reads the rest of an OP_COMPRESSED answer to command, size
// bytes on the wire: the OP_MSG after its header that it wraps. What it
// holds counts against the response limit in place of what it took.
func (c *mongoConn) decompress(command string, size int64, rest []byte) ([]byte, error) {
	if len(rest) < 9 {
		return nil, fmt.Errorf("%s answered %s with a compressed message cut short, which is %w", c.server, command, errMongoProtocol)
	}
	opcode, original, compressor := binary.LittleEndian.Uint32(rest), int64(binary.LittleEndian.Uint32(rest[4:])), rest[8]
	switch {
	case opcode != opMsg:
		return nil, fmt.Errorf("%s answered %s with a compressed opcode %d, not OP_MSG's, which is %w", c.server, command, opcode, errMongoProtocol)
	case original < 5 || original > mongoMaxMessage-16:
		return nil, fmt.Errorf("%s answered %s with a compressed message of %d bytes, which is %w", c.server, command, original, errMongoProtocol)
	case compressor != compressorZlib:
		return nil, fmt.Errorf("%s answered %s compressed with compressor %d, not zlib's, which the scrape asked for, which is %w", c.server, command, compressor, errMongoProtocol)
	}
	if c.left -= 16 + original - size; c.left < 0 {
		return nil, tooLarge(c.limit)
	}
	z, err := zlib.NewReader(bytes.NewReader(rest[9:]))
	if err != nil {
		return nil, fmt.Errorf("%s answered %s with a compressed message that does not read: %w", c.server, command, err)
	}
	out := make([]byte, original)
	if _, err := io.ReadFull(z, out); err != nil {
		return nil, fmt.Errorf("%s answered %s with a compressed message that does not read as the %d bytes it says: %w", c.server, command, original, err)
	}
	return out, nil
}

// fail is the failure of a read or a write of a command. A connection the
// server closes is, without TLS, most often one to a server that takes TLS
// alone, which the error says.
func (c *mongoConn) fail(command, doing string, err error) error {
	if fetch.PeerClosed(err) || errors.Is(err, syscall.ECONNRESET) {
		hint := ""
		if !c.tls {
			hint = "; a server that takes TLS alone closes a plaintext connection so, and a target of one is written tls://host:port"
		}
		return fmt.Errorf("%s closed the connection while %s %s%s", c.server, doing, command, hint)
	}
	return fetch.NetFailure(c.ctx, fmt.Errorf("%s %s to %s: %w", doing, command, c.server, err))
}

// number reads a BSON number as JSON holds it.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// login logs in to database source as user with a SCRAM mechanism
// (saslStart and saslContinue). SCRAM-SHA-256's password is prepared with
// SASLprep (saslprep.go); SCRAM-SHA-1's is the hex of MD5 over the user,
// ":mongo:" and the password, as MongoDB stores it. With
// skipEmptyExchange the server ends the conversation with its signature.
func (c *mongoConn) login(source, mechanism, user, password string) error {
	login := fetch.SCRAMLogin{Peer: c.server, Mechanism: mechanism, Username: user, Password: password, Hash: sha256.New, Protocol: errMongoProtocol}
	if mechanism == mechanismSHA256 {
		prepared, err := saslPrep(password)
		if err != nil {
			return fmt.Errorf("the %s login of %q: %w; it is read from request.password_file", mechanism, user, err)
		}
		login.Password = prepared
	}
	if mechanism == mechanismSHA1 {
		digest := md5.Sum([]byte(user + ":mongo:" + password)) //nolint:gosec // G401: SCRAM-SHA-1's password is this digest on MongoDB
		login.Password, login.Hash = hex.EncodeToString(digest[:]), sha1.New
	}
	var conversation int64
	done, sent := false, 0
	explained := func(err error) error {
		if codeOf(err) == codeAuthenticationFailed {
			return fmt.Errorf("%s refused the %s login of %q on %s: the user is not of that database, or the password is not the user's", c.server, mechanism, user, source)
		}
		return err
	}
	err := login.Run(func(payload []byte) ([]byte, error) {
		cmd := bsonDoc{{"saslContinue", 1}, {"conversationId", int(conversation)}, {"payload", bsonBinary(payload)}}
		if sent == 0 {
			cmd = bsonDoc{{"saslStart", 1}, {"mechanism", mechanism}, {"payload", bsonBinary(payload)}, {"autoAuthorize", 1}, {"options", bsonDoc{{"skipEmptyExchange", true}}}}
		}
		sent++
		answer, err := c.command(source, cmd)
		if err != nil {
			return nil, explained(err)
		}
		conversation, _ = answer["conversationId"].(int64)
		done, _ = answer["done"].(bool)
		text, _ := answer["payload"].(string)
		return base64.StdEncoding.DecodeString(text)
	})
	if err != nil {
		return err
	}
	if !done {
		answer, err := c.command(source, bsonDoc{{"saslContinue", 1}, {"conversationId", int(conversation)}, {"payload", bsonBinary{}}})
		if err != nil {
			return explained(err)
		}
		if done, _ = answer["done"].(bool); !done {
			return fmt.Errorf("%s did not end the %s login after its signature, which is %w", c.server, mechanism, errMongoProtocol)
		}
	}
	return nil
}
