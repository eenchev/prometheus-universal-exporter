package opcuawire

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rsa"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// Security is how a channel is secured: its policy and mode, this side's
// certificate and key, and the other side's certificate, each DER. A
// channel of policy None needs none of them.
type Security struct {
	Policy      string
	Mode        Mode
	Certificate []byte
	Key         *rsa.PrivateKey
	Peer        []byte
}

// secured says the channel signs, and its OpenSecureChannel encrypts.
func (s Security) secured() bool { return s.Policy != "" && s.Policy != PolicyNone }

const (
	// bufferSize is the chunk this side takes and sends, and maxMessage
	// the longest message it assembles of chunks.
	bufferSize = 65536
	maxMessage = 16 << 20
	headerSize = 12
	// The binary encodings of the services and structures read and
	// written (OPC 10000-6, the NodeIds CSV).
	idServiceFault        = 397
	idFindServersReq      = 422
	idFindServersResp     = 425
	idGetEndpointsReq     = 428
	idGetEndpointsResp    = 431
	idOpenChannelReq      = 446
	idOpenChannelResp     = 449
	idCloseChannelReq     = 452
	idCreateSessionReq    = 461
	idCreateSessionResp   = 464
	idActivateSessionReq  = 467
	idActivateSessionResp = 470
	idCloseSessionReq     = 473
	idCloseSessionResp    = 476
	idReadReq             = 631
	idReadResp            = 634
	idServerState         = 2259 // the node Server_ServerStatus_State
	idAnonymousToken      = 321
	idUserNameToken       = 324
)

// channel is a secure channel on a connection: the messages it writes and
// reads, as the client or as a server (a test's stand-in) writes them.
type channel struct {
	conn          net.Conn
	r             *bufio.Reader
	sec           Security
	peer          *rsa.PublicKey
	channelID     uint32
	tokenID       uint32
	seq           uint32
	requestID     uint32
	local, remote keys
	// lifetime is how long the server takes requests under tokenID.
	lifetime time.Duration
	// sendLimit is the most the other side takes in one chunk, messageLimit
	// in the body of a message and chunkLimit in chunks; 0 is no limit.
	sendLimit, messageLimit, chunkLimit int
	// server is set on the test stand-in's channel, which learns the
	// client's certificate and the channel from the OpenSecureChannel.
	server bool
}

// StatusError is a failure a server answered with: its status code. Closes
// says it was an Error message, after which the server closes the connection.
type StatusError struct {
	Code   uint32
	Reason string
	Closes bool
}

func (e *StatusError) Error() string {
	text := StatusName(e.Code)
	if e.Reason != "" {
		text += ": " + e.Reason
	}
	return text
}

// hello writes a Hello for endpointURL and reads the server's Acknowledge.
func (c *channel) hello(endpointURL string) error {
	var e encoder
	e.u32(0).u32(bufferSize).u32(bufferSize).u32(maxMessage).u32(0).str(endpointURL)
	if err := c.writeRaw("HEL", e.bytes()); err != nil {
		return err
	}
	kind, _, msg, err := c.readRaw()
	if err != nil {
		return err
	}
	if kind != "ACK" {
		return fmt.Errorf("the server answered the Hello with %q, not an Acknowledge; is the target an OPC UA server's port?", kind)
	}
	d := newDecoder(msg[8:])
	d.u32()
	received := d.u32()
	d.u32()
	longest, chunks := d.u32(), d.u32()
	if d.err != nil {
		return d.err
	}
	c.sendLimit = int(min(received, bufferSize))
	c.messageLimit, c.chunkLimit = int(longest), int(chunks)
	return nil
}

// writeRaw writes a message without a channel: a Hello, an Acknowledge or
// an Error.
func (c *channel) writeRaw(kind string, body []byte) error {
	msg := make([]byte, 8, 8+len(body))
	copy(msg, kind)
	msg[3] = 'F'
	binary.LittleEndian.PutUint32(msg[4:], uint32(8+len(body))) // #nosec G115 -- a chunk
	_, err := c.conn.Write(append(msg, body...))
	return err
}

// readRaw reads a chunk: its message type, its chunk type and the chunk
// whole, its header included. An Error message is returned as its failure.
func (c *channel) readRaw() (string, byte, []byte, error) {
	head := make([]byte, 8)
	if _, err := io.ReadFull(c.r, head); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			err = errors.New("the server closed the connection")
		}
		return "", 0, nil, err
	}
	kind, size := string(head[:3]), int(binary.LittleEndian.Uint32(head[4:]))
	if size < 8 || size > bufferSize+headerSize {
		return "", 0, nil, fmt.Errorf("a message of %d bytes, which is not one of OPC UA's binary protocol; is the target an OPC UA server's port?", size)
	}
	msg := make([]byte, size)
	copy(msg, head)
	if _, err := io.ReadFull(c.r, msg[8:]); err != nil {
		return "", 0, nil, err
	}
	if kind == "ERR" {
		d := newDecoder(msg[8:])
		code := d.u32()
		return "", 0, nil, &StatusError{Code: code, Reason: d.str(), Closes: true}
	}
	return kind, head[3], msg, nil
}

// chunkOverhead is the most of a MSG chunk that is not its part of the
// body: the header, the token, the sequence header, and the padding and the
// signature of a channel that encrypts.
const chunkOverhead = headerSize + 4 + 8 + 16 + 32

// writeMessage writes body, a service's request or response, as a message
// of kind (OPN, MSG or CLO), for requestID: in one chunk, or a MSG in as many
// as the other side's buffer takes. A request over what the server said it
// takes is not sent, and fails as the server would have it fail.
func (c *channel) writeMessage(kind string, requestID uint32, body []byte) error {
	if kind == "MSG" && c.sendLimit > chunkOverhead {
		room := c.sendLimit - chunkOverhead
		chunks := (len(body) + room - 1) / room
		if c.messageLimit > 0 && len(body) > c.messageLimit || c.chunkLimit > 0 && chunks > c.chunkLimit {
			return &StatusError{Code: badRequestTooLarge}
		}
		for len(body) > room {
			if err := c.writeChunk(kind, 'C', requestID, body[:room]); err != nil {
				return err
			}
			body = body[room:]
		}
	}
	return c.writeChunk(kind, 'F', requestID, body)
}

// writeChunk writes one chunk of a message, final (F) or not (C).
func (c *channel) writeChunk(kind string, final byte, requestID uint32, body []byte) error {
	c.seq++
	var plain encoder
	plain.u32(c.seq).u32(requestID).raw(body)
	var msg []byte
	var err error
	if kind == "OPN" {
		msg, err = c.sealAsymmetric(plain.bytes())
	} else {
		msg, err = c.sealSymmetric(kind, final, plain.bytes())
	}
	if err != nil {
		return err
	}
	if c.sendLimit > 0 && len(msg) > c.sendLimit {
		return fmt.Errorf("a %s of %d bytes, more than the %d the server takes in one chunk", kind, len(msg), c.sendLimit)
	}
	_, err = c.conn.Write(msg)
	return err
}

func (c *channel) header(kind string, final byte, size int) []byte {
	var e encoder
	e.raw([]byte(kind)).u8(final).u32(uint32(size)).u32(c.channelID) // #nosec G115 -- a chunk
	return e.bytes()
}

// asymmetricHeader is the security header of an OpenSecureChannel.
func (c *channel) asymmetricHeader() []byte {
	var e encoder
	if !c.sec.secured() {
		e.str(PolicyNone).bstr(nil).bstr(nil)
		return e.bytes()
	}
	e.str(c.sec.Policy).bstr(c.sec.Certificate).bstr(thumbprint(c.sec.Peer))
	return e.bytes()
}

// padding is the padding of a message of n bytes before its signature for
// blocks of block bytes: the padding size byte, the padding, and, for a
// key over 2048 bits, the extra padding size byte (OPC 10000-6 6.7.2.5).
func padding(n, block int, extra bool) []byte {
	fixed := 1
	if extra {
		fixed = 2
	}
	pad := (block - (n+fixed)%block) % block
	out := bytes.Repeat([]byte{byte(pad)}, pad+1) // #nosec G115 -- its low byte, as the protocol writes it
	if extra {
		out = append(out, byte(pad>>8)) // #nosec G115 -- its high byte
	}
	return out
}

// sealAsymmetric writes an OpenSecureChannel chunk of plain, the sequence
// header and the body: signed with this side's key and encrypted for the
// other side's when the policy is not None.
func (c *channel) sealAsymmetric(plain []byte) ([]byte, error) {
	security := c.asymmetricHeader()
	if !c.sec.secured() {
		size := headerSize + len(security) + len(plain)
		return append(append(c.header("OPN", 'F', size), security...), plain...), nil
	}
	peerSize, signSize := c.peer.Size(), c.sec.Key.Size()
	block := peerSize - 42 // RSA-OAEP over SHA-1
	plain = append(plain, padding(len(plain)+signSize, block, peerSize > 256)...)
	encrypted := (len(plain) + signSize) / block * peerSize
	head := append(c.header("OPN", 'F', headerSize+len(security)+encrypted), security...)
	signature, err := rsaSign(c.sec.Key, head, plain)
	if err != nil {
		return nil, err
	}
	h, _ := oaepHash(c.sec.Policy)
	sealed, err := rsaEncrypt(c.peer, h, append(plain, signature...))
	if err != nil {
		return nil, err
	}
	return append(head, sealed...), nil
}

// sealSymmetric writes a MSG or CLO chunk of plain: signed, and encrypted,
// with this side's keys as the mode says.
func (c *channel) sealSymmetric(kind string, final byte, plain []byte) ([]byte, error) {
	var token encoder
	token.u32(c.tokenID)
	if !c.sec.secured() || c.sec.Mode == ModeNone {
		size := headerSize + 4 + len(plain)
		return append(append(c.header(kind, final, size), token.bytes()...), plain...), nil
	}
	if c.sec.Mode == ModeSignAndEncrypt {
		plain = append(plain, padding(len(plain)+32, 16, false)...)
	}
	head := append(c.header(kind, final, headerSize+4+len(plain)+32), token.bytes()...)
	signed := append(plain, hmacSHA256(c.local.sign, head, plain)...)
	if c.sec.Mode == ModeSign {
		return append(head, signed...), nil
	}
	sealed, err := aesCBC(c.local.encrypt, c.local.iv, signed, true)
	if err != nil {
		return nil, err
	}
	return append(head, sealed...), nil
}

// readMessage reads the chunks of a message up to its final one, opens
// each and returns its kind, its request ID and its body, the chunks'
// bodies together.
func (c *channel) readMessage() (string, uint32, []byte, error) {
	var body []byte
	for {
		kind, chunk, msg, err := c.readRaw()
		if err != nil {
			return "", 0, nil, err
		}
		if kind != "OPN" && kind != "MSG" && kind != "CLO" {
			return "", 0, nil, fmt.Errorf("a message of type %q in the secure channel", kind)
		}
		var plain []byte
		if kind == "OPN" {
			plain, err = c.openAsymmetric(msg)
		} else {
			plain, err = c.openSymmetric(msg)
		}
		if err != nil {
			return "", 0, nil, err
		}
		d := newDecoder(plain)
		d.u32() // the sequence number
		requestID := d.u32()
		if d.err != nil {
			return "", 0, nil, d.err
		}
		if chunk == 'A' {
			d := newDecoder(d.rest())
			code := d.u32()
			return "", 0, nil, &StatusError{Code: code, Reason: d.str()}
		}
		body = append(body, d.rest()...)
		if len(body) > maxMessage {
			return "", 0, nil, fmt.Errorf("a message of more than %d bytes", maxMessage)
		}
		if chunk == 'F' {
			return kind, requestID, body, nil
		}
	}
}

// openAsymmetric reads an OpenSecureChannel chunk, msg whole: the
// sequence header and the body, decrypted and checked when its policy is
// not None. A server learns the client's certificate from it.
func (c *channel) openAsymmetric(msg []byte) ([]byte, error) {
	d := newDecoder(msg[8:])
	channelID := d.u32()
	policy := d.str()
	sender := d.bstr()
	d.bstr() // the receiver's thumbprint
	if d.err != nil {
		return nil, d.err
	}
	if c.server {
		c.channelID = channelID
		c.sec.Policy = policy
	}
	if policy != c.sec.Policy && (policy != PolicyNone || c.sec.secured()) {
		return nil, fmt.Errorf("the channel was opened with the security policy %s, not %s", PolicyName(policy), PolicyName(c.sec.Policy))
	}
	rest := d.rest()
	if !c.sec.secured() {
		return rest, nil
	}
	if c.server {
		c.sec.Peer = sender
		key, err := publicKey(sender)
		if err != nil {
			return nil, err
		}
		c.peer = key
	} else if !bytes.Equal(Leaf(sender), Leaf(c.sec.Peer)) {
		return nil, errors.New("the server's channel came with another certificate than its endpoint's")
	}
	head := msg[:len(msg)-len(rest)]
	plain, err := rsaDecrypt(c.sec.Key, rest)
	if err != nil {
		return nil, err
	}
	signSize := c.peer.Size()
	if len(plain) < signSize+1 {
		return nil, errShort
	}
	signature := plain[len(plain)-signSize:]
	plain = plain[:len(plain)-signSize]
	if err := rsaVerify(c.peer, signature, head, plain); err != nil {
		return nil, errors.New("the server's OpenSecureChannel does not verify with its certificate")
	}
	return unpad(plain, c.sec.Key.Size() > 256)
}

// unpad removes the padding padding wrote.
func unpad(plain []byte, extra bool) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errShort
	}
	n := int(plain[len(plain)-1]) + 1
	if extra {
		if len(plain) < 2 {
			return nil, errShort
		}
		n = int(plain[len(plain)-2]) + int(plain[len(plain)-1])<<8 + 2
	}
	if n > len(plain) {
		return nil, errShort
	}
	return plain[:len(plain)-n], nil
}

// openSymmetric reads a MSG or CLO chunk, msg whole: its sequence header
// and body, decrypted and checked as the mode says.
func (c *channel) openSymmetric(msg []byte) ([]byte, error) {
	if len(msg) < headerSize+4 {
		return nil, errShort
	}
	if token := binary.LittleEndian.Uint32(msg[headerSize:]); token != c.tokenID {
		return nil, fmt.Errorf("a message of security token %d, not %d, the channel's", token, c.tokenID)
	}
	head, rest := msg[:headerSize+4], msg[headerSize+4:]
	if !c.sec.secured() || c.sec.Mode == ModeNone {
		return rest, nil
	}
	if c.sec.Mode == ModeSignAndEncrypt {
		var err error
		if rest, err = aesCBC(c.remote.encrypt, c.remote.iv, rest, false); err != nil {
			return nil, err
		}
	}
	if len(rest) < 32 {
		return nil, errShort
	}
	plain, signature := rest[:len(rest)-32], rest[len(rest)-32:]
	if !hmac.Equal(signature, hmacSHA256(c.remote.sign, head, plain)) {
		return nil, errors.New("a message whose signature does not verify")
	}
	if c.sec.Mode == ModeSignAndEncrypt {
		return unpad(plain, false)
	}
	return plain, nil
}

// requestHeader writes a request's header: the session's authentication
// token, the time, the request's handle and how long it may take.
func requestHeader(e *encoder, token NodeID, handle uint32, ctx context.Context) {
	hint := uint32(0)
	if deadline, ok := ctx.Deadline(); ok {
		hint = uint32(max(time.Until(deadline).Milliseconds(), 0)) // #nosec G115 -- a probe's time
	}
	e.nodeID(token).dateTime(time.Now()).u32(handle).u32(0).str("").u32(hint).nullExt()
}

// responseHeader reads a response's header: a status that is bad is its
// failure.
func responseHeader(d *decoder) error {
	d.dateTime()
	d.u32()
	status := d.u32()
	d.diagnosticInfo()
	d.strs()
	d.ext()
	if d.err != nil {
		return d.err
	}
	if status&0x80000000 != 0 {
		return &StatusError{Code: status}
	}
	return nil
}

// call sends a request of the service whose encoding is id, with its
// fields after the header written by fields, and reads the response,
// whose encoding must be want; it returns the decoder at the fields after
// the response's header.
func (c *channel) call(ctx context.Context, kind string, token NodeID, id, want uint32, fields func(*encoder)) (*decoder, error) {
	c.requestID++
	var e encoder
	e.nodeID(NumericNodeID(0, id))
	requestHeader(&e, token, c.requestID, ctx)
	if fields != nil {
		fields(&e)
	}
	if err := c.writeMessage(kind, c.requestID, e.bytes()); err != nil {
		return nil, err
	}
	for {
		_, requestID, body, err := c.readMessage()
		if err != nil {
			return nil, err
		}
		if requestID != c.requestID {
			continue // an answer to a request given up on
		}
		d := newDecoder(body)
		got := d.nodeID()
		if err := responseHeader(d); err != nil {
			return nil, err
		}
		if got.Numeric == idServiceFault {
			return nil, errors.New("the server answered with a ServiceFault")
		}
		if got.Numeric != want {
			return nil, fmt.Errorf("the server answered with the encoding %d, not %d, the response asked for", got.Numeric, want)
		}
		return d, nil
	}
}

// open opens the channel: an OpenSecureChannel of its policy and mode,
// whose nonces make its keys.
func (c *channel) open(ctx context.Context) error {
	var clientNonce []byte
	if c.sec.secured() {
		clientNonce = nonce()
		key, err := publicKey(c.sec.Peer)
		if err != nil {
			return err
		}
		c.peer = key
	}
	mode := c.sec.Mode
	if !c.sec.secured() {
		mode = ModeNone
	}
	d, err := c.call(ctx, "OPN", NodeID{}, idOpenChannelReq, idOpenChannelResp, func(e *encoder) {
		e.u32(0).u32(0).u32(uint32(mode)).bstr(clientNonce).u32(uint32(channelLifetime / time.Millisecond))
	})
	if err != nil {
		return err
	}
	d.u32() // the server's protocol version
	c.channelID, c.tokenID = d.u32(), d.u32()
	d.dateTime()
	c.lifetime = revised(float64(d.u32()), channelLifetime)
	serverNonce := d.bstr()
	if d.err != nil {
		return d.err
	}
	if c.sec.secured() {
		if len(serverNonce) != 32 {
			return fmt.Errorf("the server's nonce is %d bytes, not 32", len(serverNonce))
		}
		c.local, c.remote = deriveKeys(serverNonce, clientNonce), deriveKeys(clientNonce, serverNonce)
	}
	return nil
}

// close closes the channel with a CloseSecureChannel, which has no
// response.
func (c *channel) close(ctx context.Context) {
	c.requestID++
	var e encoder
	e.nodeID(NumericNodeID(0, idCloseChannelReq))
	requestHeader(&e, NodeID{}, c.requestID, ctx)
	_ = c.writeMessage("CLO", c.requestID, e.bytes())
}
