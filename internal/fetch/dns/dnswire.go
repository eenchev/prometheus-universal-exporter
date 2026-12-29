package dns

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// The exporter sends every question of a dns collector itself, with the
// client below. Each message holds one question, of class IN, with
// recursion desired, the AD bit set (RFC 6840 § 5.7), and an EDNS(0) OPT
// record offering 1232 bytes over UDP. It goes over UDP, falling back to
// TCP for an answer marked truncated, or over TCP alone with transport
// tcp. A server that answers FORMERR to the OPT record is asked again
// without it, as resolvers do. The whole answer is read: its header,
// response code and flags, its question (which must be the one asked), and
// its answer section's records, each with its TTL. The type imports only
// the standard library, so golang.org/x/net/dns/dnsmessage, which could
// also read it, is not used.
//
// The question goes to request.server. Without one, it goes to the
// nameservers of /etc/resolv.conf in their order. The next one is asked
// when one fails or answers SERVFAIL, REFUSED, NOTIMP or FORMERR. The
// file's options (timeout, attempts, rotate, ndots), its search domains and
// /etc/hosts are not read.

// dnsResolvConf is the file the system's nameservers are read from.
const dnsResolvConf = "/etc/resolv.conf"

// dnsServerTimeout is how long a nameserver of the system's is waited for
// when another follows it, resolv.conf's default timeout: one that never
// answers leaves the next the rest of the deadline.
const dnsServerTimeout = 5 * time.Second

// dnsUDPResend is how long an answer over UDP is waited for before the
// question is sent again, a datagram being lost without a word.
const dnsUDPResend = 2 * time.Second

// dnsSystemServers reads the nameserver lines of a resolv.conf, each as
// host:port on port 53; with none, the local server, as Go's resolver
// assumes.
func dnsSystemServers(conf string) []string {
	var servers []string
	for line := range strings.SplitSeq(conf, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == "nameserver" {
			servers = append(servers, net.JoinHostPort(fields[1], fetch.DNSDefaultPort))
		}
	}
	if len(servers) == 0 {
		servers = []string{"127.0.0.1:53", "[::1]:53"}
	}
	return servers
}

// dnsReply is a server's answer to a question, as the document holds it:
// its response code by name, its flags, and the records of the type asked
// for, of the name or the names its CNAME records lead to.
type dnsReply struct {
	rcode                                        string
	authoritative, recursionAvailable, authentic bool
	answers                                      []dnsAnswer
}

// dnsRetried are the response codes after which the next of the system's
// nameservers is asked, as Go's resolver and the C library's ask it.
var dnsRetried = []string{"SERVFAIL", "REFUSED", "NOTIMP", "FORMERR"}

// lookupDNS asks for the records of recordType for name, absolute and in
// lower case, or for PTR of the reverse name when name is an address. It
// returns the reply of the first server that gives one: one whose code is
// not in dnsRetried. Otherwise it returns the last reply whose code is in
// dnsRetried (the next server is asked after each). If no server answered
// at all, it returns the last failure.
func lookupDNS(ctx context.Context, c *model.Collector, recordType, name string) (dnsReply, string, error) {
	r := dnsRequest(c)
	servers := []string{}
	if r.Server != "" {
		servers = append(servers, dnsServerOf(r))
	} else {
		conf, err := os.ReadFile(dnsResolvConf)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return dnsReply{}, "", fmt.Errorf("reading %s: %w", dnsResolvConf, err)
		}
		servers = dnsSystemServers(string(conf))
	}
	asked := name
	if recordType == "PTR" {
		asked = dnsReverseName(netip.MustParseAddr(name))
	}
	via, err := dnsViaOf(c)
	if err != nil {
		return dnsReply{}, "", err
	}
	// Under request.retry a question no server answered, or one answered
	// SERVFAIL, is asked of the servers again, each server within
	// retry.attempt_timeout: a round within it would leave the servers after
	// a silent one unasked.
	retry := fetch.TripRetry(ctx)
	fetch.CountRequest(ctx)
	for n := 0; ; n++ {
		began := time.Now()
		reply, server, err := askDNSServers(ctx, servers, via, asked, dnsTypeNumbers[recordType], time.Duration(retry.AttemptTimeout))
		reason, again := fetch.RetryStatus, err == nil && reply.rcode == "SERVFAIL"
		if err != nil {
			reason, again = dnsRetry(err)
		}
		if !again || n >= retry.Attempts || ctx.Err() != nil {
			return reply, server, err
		}
		if waitErr := fetch.RetryingWait(ctx, fetch.RetryWait(retry, n), "retry.backoff", time.Since(began), reason); waitErr != nil {
			if err != nil {
				err = fmt.Errorf("%w (%w)", err, waitErr)
			}
			return reply, server, err
		}
	}
}

// dnsExpired says ctx has ended, or its deadline has passed, which a read
// held to it can find before ctx's timer has fired.
func dnsExpired(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ctx.Err() != nil || ok && !time.Now().Before(deadline)
}

// dnsRetry says whether a question that failed with err is asked again,
// and why: one no server answered in time, or one that could not reach the
// server or broke off, but not one whose answer does not parse, which would
// be the same again.
func dnsRetry(err error) (fetch.RetryReason, bool) {
	var dnsErr *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &dnsErr) && dnsErr.IsTimeout:
		return fetch.RetryTimeout, true
	case errors.As(err, &dnsErr) && dnsErr.IsTemporary:
		return fetch.RetryConnection, true
	}
	return fetch.RetryStatus, false
}

// askDNSServers asks servers in order, each but the last for at most
// dnsServerTimeout, as lookupDNS says, or each for at most each when it is
// set, retry.attempt_timeout.
func askDNSServers(ctx context.Context, servers []string, via dnsVia, asked string, qtype uint16, each time.Duration) (dnsReply, string, error) {
	var last dnsReply
	var lastServer, failedServer string
	var answered bool
	var lastErr error
	for i, server := range servers {
		askCtx := ctx
		cancel := context.CancelFunc(func() {})
		switch {
		case each > 0:
			askCtx, cancel = context.WithTimeout(ctx, each)
		case i < len(servers)-1:
			askCtx, cancel = context.WithTimeout(ctx, dnsServerTimeout)
		}
		reply, err := askDNS(askCtx, server, via, asked, qtype)
		noSocket := errors.Is(err, fetch.ErrSocketLimit)
		if err != nil && !noSocket && each > 0 && dnsExpired(askCtx) && !dnsExpired(ctx) {
			err = &net.DNSError{Err: fmt.Sprintf("the attempt ran out of its retry.attempt_timeout of %s", each), Name: asked, Server: server, IsTimeout: true}
		}
		cancel()
		if ctx.Err() != nil {
			if noSocket {
				return dnsReply{}, server, err
			}
			return dnsReply{}, server, ctx.Err()
		}
		switch {
		case err == nil && !slices.Contains(dnsRetried, reply.rcode):
			return reply, server, nil
		case err == nil:
			// An answer, if not a good one, is kept over a later
			// server's failure.
			last, lastServer, answered = reply, server, true
		default:
			failedServer, lastErr = server, err
		}
	}
	if answered {
		return last, lastServer, nil
	}
	return dnsReply{}, failedServer, lastErr
}

// dnsReverseName is the name PTR records of addr are asked for under:
// its octets in reverse under in-addr.arpa, or its nibbles under ip6.arpa.
func dnsReverseName(addr netip.Addr) string {
	var b strings.Builder
	raw := addr.Unmap().AsSlice()
	if len(raw) == 4 {
		for i := 3; i >= 0; i-- {
			fmt.Fprintf(&b, "%d.", raw[i])
		}
		return b.String() + "in-addr.arpa"
	}
	const hex = "0123456789abcdef"
	for _, r := range slices.Backward(raw) {
		b.WriteByte(hex[r&0x0f])
		b.WriteByte('.')
		b.WriteByte(hex[r>>4])
		b.WriteByte('.')
	}
	return b.String() + "ip6.arpa"
}

// dnsQuery is the question of name of type qtype with id: recursion
// desired, AD set, and an OPT record when edns, with the DO bit when
// dnssec, which asks for the records' signatures (RFC 3225).
func dnsQuery(id uint16, name string, qtype uint16, edns, dnssec bool) []byte {
	query := binary.BigEndian.AppendUint16(make([]byte, 0, 512), id)
	additional := byte(0)
	if edns {
		additional = 1
	}
	query = append(query, 0x01, 0x20, 0, 1, 0, 0, 0, 0, 0, additional) // RD, AD; one question
	query = append(query, wireDNSName(name)...)
	query = binary.BigEndian.AppendUint16(query, qtype)
	query = append(query, 0, 1) // IN
	if edns {
		// The root name, OPT, 1232 bytes over UDP, no extended code,
		// version 0, DO or no flag, no options.
		do := byte(0)
		if dnssec {
			do = 0x80
		}
		query = append(query, 0, 0, 41, 0x04, 0xd0, 0, 0, do, 0, 0, 0)
	}
	return query
}

// askDNS sends the question of name of type qtype to server and reads the
// answer.
func askDNS(ctx context.Context, server string, via dnsVia, name string, qtype uint16) (dnsReply, error) {
	reply, err := exchangeDNS(ctx, server, via, name, qtype, true)
	if err == nil && reply.rcode == "FORMERR" && qtype != dnsTypeNumbers["RRSIG"] {
		// A server that knows no EDNS(0) refuses the OPT record. An RRSIG
		// question needs it, for its DO bit: without it a server answers
		// no signature.
		return exchangeDNS(ctx, server, via, name, qtype, false)
	}
	return reply, err
}

// dnsVia is how questions go: over UDP, with TCP for a truncated answer;
// over TCP alone; or over TLS, with tls's configuration (RFC 7858).
type dnsVia struct {
	tcp bool
	tls *tls.Config
}

// dnsViaOf is how c's questions go, with the TLS configuration of its tls
// block for transport tls.
func dnsViaOf(c *model.Collector) (dnsVia, error) {
	switch dnsRequest(c).Transport {
	case dnsTCP:
		return dnsVia{tcp: true}, nil
	case dnsTLS:
		cfg, err := fetch.TLSConfigOf(c.Request.TLS)
		if err != nil {
			return dnsVia{}, fmt.Errorf("request.tls: %w", err)
		}
		return dnsVia{tls: cfg}, nil
	}
	return dnsVia{}, nil
}

// exchangeDNS sends one question and reads its answer, over UDP and then
// TCP for a truncated one, or over TCP alone.
func exchangeDNS(ctx context.Context, server string, via dnsVia, name string, qtype uint16, edns bool) (dnsReply, error) {
	// The id is random, as a resolver's is, so that an answer forged
	// without seeing the question is unlikely to match it.
	var random [2]byte
	_, _ = rand.Read(random[:])
	id := binary.BigEndian.Uint16(random[:])
	query := dnsQuery(id, name, qtype, edns, qtype == dnsTypeNumbers["RRSIG"])
	var answer []byte
	var err error
	tcp := via.tcp
	switch {
	case via.tls != nil:
		answer, err = exchangeDNSTLS(ctx, server, query, via.tls)
	case !tcp:
		answer, err = exchangeDNSUDP(ctx, server, query)
		// An answer too long for UDP comes truncated (TC), and is asked
		// again over TCP, as every resolver does.
		if err == nil && len(answer) > 2 && answer[2]&0x02 != 0 {
			tcp = true
			fetch.CountType(ctx, "tcp_fallbacks_total", "", 1)
		}
	}
	if tcp && via.tls == nil {
		answer, err = exchangeDNSTCP(ctx, server, query)
	}
	if errors.Is(err, fetch.ErrSocketLimit) {
		return dnsReply{}, err
	}
	if err != nil {
		if dnsExpired(ctx) {
			return dnsReply{}, cmp.Or(ctx.Err(), context.DeadlineExceeded)
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return dnsReply{}, &net.DNSError{Err: "i/o timeout", Name: name, Server: server, IsTimeout: true}
		}
		// The server could not be reached, or broke off: temporary, and
		// asked again under request.retry, unlike an answer that does not
		// parse (dnsRetry).
		return dnsReply{}, &net.DNSError{Err: redact.URLErrors(err).Error(), Name: name, Server: server, IsTemporary: true}
	}
	return readDNSAnswer(answer, id, name, qtype, server)
}

// wireDNSName is an absolute name as the wire writes it, in labels; the
// name has been held to the DNS's lengths (parseDNSTarget).
func wireDNSName(name string) []byte {
	var b []byte
	for label := range strings.SplitSeq(strings.TrimSuffix(name, "."), ".") {
		b = append(b, byte(len(label))) //nolint:gosec // G115: a label has at most 63 characters (parseDNSTarget)
		b = append(b, label...)
	}
	return append(b, 0)
}

// exchangeDNSUDP sends query over UDP and waits for its answer, sending it
// again every dnsUDPResend; a datagram that is not the answer — another
// id, or not an answer — is skipped.
func exchangeDNSUDP(ctx context.Context, server string, query []byte) ([]byte, error) {
	var dialer net.Dialer
	conn, err := fetch.SocketDial(dialer.DialContext)(ctx, "udp", server)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	defer fetch.EndOnDone(ctx, conn.SetDeadline)()
	buf := make([]byte, 65535)
	for {
		if _, err := conn.Write(query); err != nil {
			return nil, err
		}
		resend := time.Now().Add(dnsUDPResend)
		last := false
		if deadline, ok := ctx.Deadline(); ok && !deadline.After(resend) {
			// The read ends at the deadline itself: a read that times out
			// then is the deadline's, whether or not ctx's timer has fired
			// yet, and is not sent again, which would only repeat it at
			// once until the timer fired.
			resend, last = deadline, true
		}
		if err := fetch.ReadDeadline(ctx, conn, resend); err != nil {
			return nil, err
		}
		for {
			n, err := conn.Read(buf)
			if err != nil {
				var netErr net.Error
				if errors.As(err, &netErr) && netErr.Timeout() && ctx.Err() == nil && !last {
					break
				}
				return nil, fetch.NetFailure(ctx, err)
			}
			if n >= 12 && buf[0] == query[0] && buf[1] == query[1] && buf[2]&0x80 != 0 {
				return append([]byte(nil), buf[:n]...), nil
			}
		}
	}
}

// exchangeDNSTCP sends query over TCP, after its length, and reads the
// answer the same way.
func exchangeDNSTCP(ctx context.Context, server string, query []byte) ([]byte, error) {
	return exchangeDNSStream(ctx, server, query, nil)
}

// exchangeDNSTLS sends query over TLS, as over TCP once the handshake is
// made (RFC 7858), verifying the server's certificate for cfg's server
// name, or else the server's host.
func exchangeDNSTLS(ctx context.Context, server string, query []byte, cfg *tls.Config) ([]byte, error) {
	return exchangeDNSStream(ctx, server, query, cfg)
}

// exchangeDNSStream sends query over a stream connection, TCP or, with
// cfg, TLS, after its length, and reads the answer the same way.
func exchangeDNSStream(ctx context.Context, server string, query []byte, cfg *tls.Config) ([]byte, error) {
	var dialer net.Dialer
	timed, timing := fetch.WithConnTiming(ctx)
	// The connection and its handshake are phases of the question's
	// request; a UDP question to the server's address has none.
	defer func() { fetch.TracePhases(ctx, timing.Phases()) }()
	raw, err := fetch.SocketDial(dialer.DialContext)(timed, "tcp", server)
	if err != nil {
		return nil, err
	}
	conn := raw
	defer func() { _ = conn.Close() }()
	if cfg != nil {
		own := cfg.Clone()
		if own.ServerName == "" {
			own.ServerName, _, _ = net.SplitHostPort(server)
		}
		tlsConn := tls.Client(raw, own)
		if err := timing.Handshake("tls", func() error { return tlsConn.HandshakeContext(ctx) }); err != nil {
			return nil, fmt.Errorf("TLS handshake: %w", err)
		}
		conn = tlsConn
	}
	defer fetch.BindDeadline(ctx, conn)()
	if _, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(query))), query...)); err != nil { //nolint:gosec // G115: one question of a name of at most 253 characters
		return nil, err
	}
	var size [2]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return nil, err
	}
	answer := make([]byte, binary.BigEndian.Uint16(size[:]))
	if _, err := io.ReadFull(conn, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

// dnsRCodes names the response codes of RFC 1035 and RFC 2136; another is
// named by its number.
var dnsRCodes = map[byte]string{0: "NOERROR", 1: "FORMERR", 2: "SERVFAIL", 3: "NXDOMAIN", 4: "NOTIMP", 5: "REFUSED", 6: "YXDOMAIN", 7: "YXRRSET", 8: "NXRRSET", 9: "NOTAUTH", 10: "NOTZONE"}

// dnsTypeNumbers are the record types' numbers on the wire.
var dnsTypeNumbers = map[string]uint16{"A": 1, "NS": 2, "CNAME": 5, "SOA": 6, "PTR": 12, "MX": 15, "TXT": 16, "AAAA": 28, "SRV": 33, "DS": 43, "RRSIG": 46, "NSEC": 47, "DNSKEY": 48, "NSEC3": 50, "CAA": 257}

// dnsTypeName is the name of a record type an RRSIG covers: one of
// dnsTypeNumbers, or TYPE<n> as RFC 3597 writes an unknown one.
func dnsTypeName(t uint16) string {
	for name, n := range dnsTypeNumbers {
		if n == t {
			return name
		}
	}
	return fmt.Sprintf("TYPE%d", t)
}

// dnsCNAMEChain is the most CNAME records followed from the name asked.
const dnsCNAMEChain = 16

// dnsRecord is a record of an answer section: its owner, type, TTL and
// where its data is in the message.
type dnsRecord struct {
	owner      string
	rtype      uint16
	ttl        uint32
	start, end int
}

// readDNSAnswer reads the answer with id to the question for name of type
// qtype. It reads the response code and flags, whatever the code, and the
// records of qtype whose owner is the name or, except for a CNAME question,
// a name its CNAME records lead to. An answer that is not to the question,
// or whose records do not parse, fails.
func readDNSAnswer(msg []byte, id uint16, name string, qtype uint16, server string) (dnsReply, error) {
	malformed := &net.DNSError{Err: "cannot unmarshal DNS message", Name: name, Server: server}
	if len(msg) < 12 || binary.BigEndian.Uint16(msg) != id || msg[2]&0x80 == 0 {
		return dnsReply{}, malformed
	}
	rcode := msg[3] & 0x0f
	reply := dnsReply{
		rcode:              cmp.Or(dnsRCodes[rcode], fmt.Sprintf("RCODE%d", rcode)),
		authoritative:      msg[2]&0x04 != 0,
		recursionAvailable: msg[3]&0x80 != 0,
		authentic:          msg[3]&0x20 != 0,
		answers:            []dnsAnswer{},
	}
	questions, count := binary.BigEndian.Uint16(msg[4:]), int(binary.BigEndian.Uint16(msg[6:]))
	if questions != 1 {
		// A FORMERR may come without the question.
		if questions == 0 && rcode != 0 {
			return reply, nil
		}
		return dnsReply{}, malformed
	}
	asked, off, err := readDNSName(msg, 12)
	if err != nil || off+4 > len(msg) || asked != name+"." || binary.BigEndian.Uint16(msg[off:]) != qtype {
		return dnsReply{}, malformed
	}
	off += 4
	var records []dnsRecord
	for range count {
		owner, next, err := readDNSName(msg, off)
		if err != nil || next+10 > len(msg) {
			return dnsReply{}, malformed
		}
		length := int(binary.BigEndian.Uint16(msg[next+8:]))
		data := next + 10
		if data+length > len(msg) {
			return dnsReply{}, malformed
		}
		records = append(records, dnsRecord{owner: owner, rtype: binary.BigEndian.Uint16(msg[next:]), ttl: binary.BigEndian.Uint32(msg[next+4:]), start: data, end: data + length})
		off = data + length
	}
	// The names the answer is of: the name, and those its CNAME records
	// lead to, in whatever order the server wrote them.
	owners := map[string]bool{name + ".": true}
	if qtype != dnsTypeNumbers["CNAME"] {
		for range dnsCNAMEChain {
			grew := false
			for _, r := range records {
				if r.rtype == dnsTypeNumbers["CNAME"] && owners[r.owner] {
					target, end, err := readDNSName(msg, r.start)
					if err != nil || end != r.end {
						return dnsReply{}, malformed
					}
					if !owners[target] {
						owners[target], grew = true, true
					}
				}
			}
			if !grew {
				break
			}
		}
	}
	for _, r := range records {
		if r.rtype != qtype || !owners[r.owner] || qtype == dnsTypeNumbers["CNAME"] && r.owner != name+"." {
			continue
		}
		answer, err := readDNSRecord(msg, r)
		if err != nil {
			return dnsReply{}, &net.DNSError{Err: "cannot unmarshal DNS message: " + err.Error(), Name: name, Server: server}
		}
		reply.answers = append(reply.answers, answer)
	}
	return reply, nil
}

// readDNSRecord reads the data of r, of a type the collector may ask for.
func readDNSRecord(msg []byte, r dnsRecord) (dnsAnswer, error) {
	data := msg[r.start:r.end]
	answer := dnsAnswer{TTL: r.ttl}
	name := func(at int) (string, int, error) {
		n, end, err := readDNSName(msg, r.start+at)
		if err != nil || end > r.end {
			return "", 0, cmp.Or(err, errors.New("a name past its record"))
		}
		return dnsName(n), end - r.start, nil
	}
	whole := func(end int, err error) error {
		if err == nil && end != len(data) {
			return errors.New("a record longer than its data")
		}
		return err
	}
	u16 := func(at int) *uint16 { v := binary.BigEndian.Uint16(data[at:]); return &v }
	u32 := func(at int) *uint32 { v := binary.BigEndian.Uint32(data[at:]); return &v }
	short := errors.New("a record shorter than its type's data")
	var err error
	var end int
	switch r.rtype {
	case 1, 28:
		addr, ok := netip.AddrFromSlice(data)
		if !ok || len(data) != map[uint16]int{1: 4, 28: 16}[r.rtype] {
			return answer, short
		}
		answer.Address = addr.Unmap().String()
	case 2:
		answer.Host, end, err = name(0)
		err = whole(end, err)
	case 5:
		answer.Target, end, err = name(0)
		err = whole(end, err)
	case 12:
		answer.Name, end, err = name(0)
		err = whole(end, err)
	case 15:
		if len(data) < 3 {
			return answer, short
		}
		answer.Preference = u16(0)
		answer.Host, end, err = name(2)
		err = whole(end, err)
	case 16:
		var text strings.Builder
		for i := 0; i < len(data); {
			n := int(data[i])
			if i+1+n > len(data) {
				return answer, short
			}
			text.Write(data[i+1 : i+1+n])
			i += 1 + n
		}
		joined := text.String()
		answer.Text = &joined
	case 33:
		if len(data) < 7 {
			return answer, short
		}
		answer.Priority, answer.Weight, answer.Port = u16(0), u16(2), u16(4)
		answer.Target, end, err = name(6)
		err = whole(end, err)
	case 6:
		var at int
		if answer.Host, at, err = name(0); err != nil {
			return answer, err
		}
		if answer.Mailbox, at, err = name(at); err != nil {
			return answer, err
		}
		if at+20 != len(data) {
			return answer, short
		}
		answer.Serial, answer.Refresh, answer.Retry, answer.Expire, answer.Minimum = u32(at), u32(at+4), u32(at+8), u32(at+12), u32(at+16)
	case 257:
		if len(data) < 2 || 2+int(data[1]) > len(data) {
			return answer, short
		}
		flags := uint16(data[0])
		tag, value := string(data[2:2+int(data[1])]), string(data[2+int(data[1]):])
		answer.Flags, answer.Tag, answer.Value = &flags, tag, &value
	case 46:
		// RFC 4034 § 3.1: the type covered, algorithm, labels, original
		// TTL, expiration, inception, key tag, then the signer's name,
		// uncompressed, and the signature, which is not read.
		if len(data) < 19 {
			return answer, short
		}
		algorithm, labels := data[2], data[3]
		covered := dnsTypeName(binary.BigEndian.Uint16(data))
		answer.TypeCovered, answer.Algorithm, answer.Labels = covered, &algorithm, &labels
		answer.OriginalTTL, answer.KeyTag = u32(4), u16(16)
		expiration, inception := binary.BigEndian.Uint32(data[8:]), binary.BigEndian.Uint32(data[12:])
		answer.expiration, answer.inception = expiration, inception
		if answer.Signer, _, err = name(18); err != nil {
			return answer, err
		}
	case 48:
		if len(data) < 4 {
			return answer, short
		}
		protocol, algorithm := data[2], data[3]
		tag := dnsKeyTag(data)
		answer.Flags, answer.Protocol, answer.Algorithm, answer.KeyTag = u16(0), &protocol, &algorithm, &tag
	}
	return answer, err
}

// dnsKeyTag is the key tag of a DNSKEY record's data, as RFC 4034
// appendix B computes it, which DS records and RRSIGs name the key by.
func dnsKeyTag(data []byte) uint16 {
	var sum uint32
	for i, b := range data {
		if i&1 == 0 {
			sum += uint32(b) << 8
		} else {
			sum += uint32(b)
		}
	}
	sum += sum >> 16 & 0xffff
	return uint16(sum & 0xffff) //nolint:gosec // G115: masked to 16 bits
}

// asciiLower is name with its ASCII letters in lower case and every other
// byte as it is, as DNS compares names (RFC 4343): strings.ToLower would
// fold the Kelvin sign into a k, and write a byte that is no UTF-8 as three.
func asciiLower(name string) string {
	b := []byte(name)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// readDNSName reads the name at off of msg, following compression pointers
// (RFC 1035 § 4.1.4), in lower case and absolute, and where what follows it
// begins.
func readDNSName(msg []byte, off int) (string, int, error) {
	var name strings.Builder
	next := -1
	for jumps := 0; ; {
		if off >= len(msg) {
			return "", 0, errors.New("name out of the message")
		}
		n := int(msg[off])
		switch {
		case n == 0:
			if next < 0 {
				next = off + 1
			}
			if name.Len() == 0 {
				return ".", next, nil
			}
			return asciiLower(name.String()), next, nil
		case n&0xc0 == 0xc0:
			if off+1 >= len(msg) || jumps > 64 {
				return "", 0, errors.New("bad compression pointer")
			}
			if next < 0 {
				next = off + 2
			}
			off = int(binary.BigEndian.Uint16(msg[off:]) & 0x3fff)
			jumps++
		case n&0xc0 != 0:
			return "", 0, errors.New("unknown label type")
		default:
			if off+1+n > len(msg) || name.Len()+n+1 > 255 {
				return "", 0, errors.New("label out of the message")
			}
			name.Write(msg[off+1 : off+1+n])
			name.WriteByte('.')
			off += 1 + n
		}
	}
}

// dnsRcodeLabels are the values of http_exporter_dns_responses_total's rcode:
// the codes of dnsRCodes, by their number, other for one it does not name,
// and none for a question that got no answer.
var dnsRcodeLabels = func() []string {
	labels := make([]string, 0, len(dnsRCodes)+2)
	for code := range byte(len(dnsRCodes)) {
		labels = append(labels, dnsRCodes[code])
	}
	return append(labels, "other", "none")
}()

// dnsRcodeLabel is rcode as a value of dnsRcodeLabels.
func dnsRcodeLabel(rcode string) string {
	for _, named := range dnsRCodes {
		if named == rcode {
			return rcode
		}
	}
	return "other"
}
