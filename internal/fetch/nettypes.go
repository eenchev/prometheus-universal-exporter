package fetch

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Shared code of the request types that reach a server at host:port on a
// connection of the scrape's own, through the collector's target policy,
// within the scrape's deadline: over TCP, or over TLS on it, the smtp,
// modbus, modbusrtu, mqtt, websocket, ftp, imap, pop3, sip, amqp, nats,
// kafka, mongodb, opcua, solarmanv5 and gnmi types (NetDial); kafka
// reaches each broker of a cluster so, the target first. Over UDP, the
// bacnet, chrony, ipmi, ntp, radius, sip and snmp types (DialUDP).

// NetAddress is a target of one of these types: its scheme, in lower case
// and "" when the target has none, the host as the target policy judges it,
// host:port, and what follows the port, a path and a query, as written.
type NetAddress struct {
	Scheme   string
	Host     string
	HostPort string
	Rest     string
}

// ParseNetTarget reads a target written as host, host:port, [v6]:port or
// scheme://host:port, with a path after it when withRest says the type has
// a use for one. ports gives each scheme the type takes its default port;
// "" is the port of a target without a scheme. what names the type in the
// refusals.
func ParseNetTarget(what, raw string, ports map[string]int, withRest bool) (NetAddress, error) {
	var a NetAddress
	target := strings.TrimSpace(raw)
	// The forms a refusal names, the same in every refusal.
	written := []string{"host", "host:port"}
	for _, scheme := range model.SortedKeys(ports) {
		if scheme != "" {
			written = append(written, scheme+"://host:port")
		}
	}
	article := "a"
	if strings.ContainsRune("afimos", rune(what[0])) && what != "sip" && what != "solarmanv5" {
		// amqp, ftp, imap, mqtt, opcua and smtp are said by their letters; sip
		// and solarmanv5 are words.
		article = "an"
	}
	forms := article + " " + what + " target is " + model.Choices(written)
	if target == "" {
		return a, fmt.Errorf("the target is empty; %s", forms)
	}
	if scheme, rest, found := strings.Cut(target, "://"); found {
		a.Scheme = strings.ToLower(scheme)
		if _, known := ports[a.Scheme]; !known || a.Scheme == "" {
			return a, fmt.Errorf("target %q has the scheme %s://; %s", raw, scheme, forms)
		}
		target = rest
	}
	if i := strings.IndexAny(target, "/?#"); i >= 0 {
		target, a.Rest = target[:i], target[i:]
	}
	if strings.Contains(a.Rest, "#") {
		return a, fmt.Errorf("target %q has a fragment; %s", raw, forms)
	}
	if a.Rest != "" && a.Rest != "/" && !withRest {
		return a, fmt.Errorf("target %q has a path or a query; %s, and nothing after it", raw, forms)
	}
	if strings.Contains(target, "@") {
		return a, fmt.Errorf("target %q has a user in it; the account is request.username, and its password request.password_file", raw)
	}
	defaultPort := strconv.Itoa(ports[a.Scheme])
	at, err := ParseHostPort(raw, target, defaultPort, defaultPort, forms)
	if err != nil {
		return a, err
	}
	a.Host, a.HostPort = at.Host, at.String()
	return a, nil
}

// NetBudget is ctx held to the probe's timeout, or to fallback when neither
// the probe nor its caller set a deadline.
func NetBudget(ctx context.Context, overrides RequestOverrides, fallback time.Duration) (context.Context, context.CancelFunc) {
	cancels := []context.CancelFunc{}
	if overrides.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overrides.Timeout)
		cancels = append(cancels, cancel)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, fallback)
		cancels = append(cancels, cancel)
	}
	return ctx, func() {
		for _, cancel := range cancels {
			cancel()
		}
	}
}

// NetGuard holds a scrape of c to the collector's target lists: HostPort's
// name now, and the address each connection is made to when it is made
// (NetDial), as an http request's connections are checked. A name the lists
// refuse is a request not sent, a CONNECT of scheme://hostPort, so a debug
// run's timeline and an exported trace show the refusal.
func NetGuard(ctx context.Context, c *model.Collector, scheme, hostPort string) (context.Context, error) {
	policy := PolicyOf(c)
	if policy == nil {
		return ctx, nil
	}
	guard := NewPolicyGuard(policy)
	target := &url.URL{Scheme: scheme, Host: hostPort}
	if err := guard.Check(ctx, target); err != nil {
		TraceRefused(ctx, target.String(), err)
		return ctx, err
	}
	return context.WithValue(ctx, PolicyGuardKey{}, guard), nil
}

// TraceRefused records a connection to label, a host the collector's target
// lists refused, as a request not sent, a CONNECT, so a debug run's
// timeline and an exported trace show the refusal.
func TraceRefused(ctx context.Context, label string, err error) {
	TraceUnsent(ctx, http.MethodConnect, label, nil, time.Now(), "error: "+err.Error(), nil, 0)
}

// NetConn is a connection of a scrape: every read and write on it ends at
// the scrape's deadline, or as soon as the scrape is cancelled.
type NetConn struct {
	net.Conn
	Reader *bufio.Reader
	Stop   func() bool
	// Phases are the phases of making the connection, timed when the trip
	// records its requests (WithConnTiming): its name's lookup, the
	// connection and the TLS handshake made at once. NetDialGreeted gives
	// them to the last request recorded; a type that records the first
	// request sent on the connection after it gives them to that one
	// (TraceNextPhases).
	Phases []TracedPhase
}

// End ends the connection.
func (c *NetConn) End() {
	c.Stop()
	_ = c.Conn.Close() //nolint:staticcheck // the connection's own Close, by name beside close
}

// netPartingWait is how long a server is given to answer a command that ends
// its session, once the scrape has read all it asks for.
const netPartingWait = time.Second

// Parting holds the connection to netPartingWait from now, or to ctx's
// deadline when that is sooner. It is called before a command that ends the
// session, such as QUIT, whose answer says nothing the scrape needs: a server
// that never sends one would otherwise hold the finished scrape to its
// deadline, by which time Prometheus has given it up.
func (c *NetConn) Parting(ctx context.Context) {
	at := time.Now().Add(netPartingWait)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(at) {
		at = deadline
	}
	_ = Deadline(ctx, c, at)
}

// Arrives waits until at, or ctx's deadline when that is sooner, for the
// server to send something, and reports whether it did. It reads nothing, and
// the reads after it end at ctx's deadline again.
func (c *NetConn) Arrives(ctx context.Context, at time.Time) (bool, error) {
	deadline, _ := ctx.Deadline()
	if deadline.IsZero() || at.Before(deadline) {
		if err := ReadDeadline(ctx, c, at); err != nil {
			return false, err
		}
	}
	_, err := c.Reader.Peek(1)
	if setErr := ReadDeadline(ctx, c, deadline); err == nil {
		err = setErr
	}
	if errors.Is(err, os.ErrDeadlineExceeded) && ctx.Err() == nil && !time.Now().Before(at) {
		return false, nil
	}
	return err == nil, err
}

// AnswerBy is when a scrape that asks for several things gives up on those
// not answered yet: a tenth of its time left before its deadline, at most a
// second, so that its document of the others is answered in time.
func AnswerBy(ctx context.Context) time.Time {
	deadline, ok := ctx.Deadline()
	if !ok {
		return time.Now().Add(DefaultAnswerWait)
	}
	return deadline.Add(-min(time.Until(deadline)/10, time.Second))
}

// DefaultAnswerWait is how long AnswerBy has a scrape without a deadline wait.
const DefaultAnswerWait = 30 * time.Second

// Secure starts TLS on the connection. cfg's server name is host unless the
// tls block names one. Nothing may be buffered: bytes that came before the
// handshake came in plaintext, where anyone on the way could have written
// them, and would be read as the server's (CVE-2011-0411 is the server's
// side of the same).
//
// The handshake is a phase of the last request recorded, connection.tls:
// the one that asked for it, as STARTTLS (TraceAddPhases).
func (c *NetConn) Secure(ctx context.Context, cfg *tls.Config, host, hostPort string) error {
	start := time.Now()
	if err := c.secure(ctx, cfg, host, hostPort); err != nil {
		return err
	}
	TraceAddPhases(ctx, []TracedPhase{{Name: "connection.tls", Start: start, End: time.Now()}})
	return nil
}

// secure starts TLS on the connection, as Secure does, recording nothing.
func (c *NetConn) secure(ctx context.Context, cfg *tls.Config, host, hostPort string) error {
	if n := c.Reader.Buffered(); n > 0 {
		return fmt.Errorf("the server %s wrote %d bytes after it said to begin TLS and before the handshake; they came in plaintext, where anyone on the way could have written them, so the scrape does not read them as the server's", hostPort, n)
	}
	own := cfg.Clone()
	if own.ServerName == "" {
		own.ServerName = host
	}
	secured := tls.Client(c.Conn, own)
	if err := secured.HandshakeContext(ctx); err != nil {
		return NetFailure(ctx, fmt.Errorf("TLS handshake with %s: %w", hostPort, err))
	}
	c.Conn, c.Reader = secured, bufio.NewReader(secured)
	return nil
}

// NetDial connects to address through the target policy, and over TLS at
// once when cfg is given; NetDialGreeted says more.
func NetDial(ctx context.Context, address NetAddress, cfg *tls.Config) (*NetConn, error) {
	return NetDialGreeted(ctx, address, cfg, nil)
}

// DialUDP connects a datagram socket to hostPort through the target policy.
// lookup is its name's lookup, timed when the trip records its requests: the
// phase of the request sent on it, since connecting one sends nothing
// (ConnTiming.LookupPhases).
func DialUDP(ctx context.Context, hostPort string) (conn net.Conn, lookup []TracedPhase, err error) {
	timed, timing := WithConnTiming(ctx)
	conn, err = PolicyDialer(SocketDial(UDPDialer().DialContext))(timed, "udp", hostPort)
	if err != nil && !errors.Is(err, ErrTargetRefused) {
		err = NetFailure(ctx, fmt.Errorf("connecting to %s: %w", hostPort, err))
	}
	return conn, timing.LookupPhases(), err
}

// noBroadcast, where the system has one (udpbroadcast_unix.go), clears a
// datagram socket's SO_BROADCAST before it is connected.
var noBroadcast func(network, address string, c syscall.RawConn) error

// UDPDialer is the dialer of a scrape's UDP socket, which may not be
// connected to a broadcast address: Go lets every datagram socket send to
// one, and a scrape asks one host, so a target that is a network's
// broadcast address would send the request, and the community or secret in
// it, to every host of that network instead. PolicyDialer refuses the
// connection then, and to a multicast address.
func UDPDialer() *net.Dialer { return &net.Dialer{Control: noBroadcast} }

// NetDialFor is NetDial for a type that records the first request sent on
// the connection after making it: that request begins with the
// connection's phases (TraceNextPhases), not the last one recorded.
func NetDialFor(ctx context.Context, address NetAddress, cfg *tls.Config) (*NetConn, error) {
	return netDial(ctx, address, cfg, nil, TraceNextPhases)
}

// NetDialGreeted connects to address through the target policy, makes the
// TLS handshake at once when cfg is given, and reads the server's greeting
// with greet, when given, before the client sends anything. Under the
// trip's retry, a connection that could not be made, or that the server
// closed or reset before it greeted, is made again (ConnectRetried), each
// attempt, its greeting included, within retry.attempt_timeout. The
// connection's reads and writes end at ctx's deadline.
//
// The connection's phases (NetConn.Phases), timed when the trip records
// its requests, are given to the last request recorded, the one it was
// made for, as a CONNECT, unless it has phases already.
func NetDialGreeted(ctx context.Context, address NetAddress, cfg *tls.Config, greet func(*NetConn) error) (*NetConn, error) {
	return netDial(ctx, address, cfg, greet, TracePhases)
}

// netDial is NetDialGreeted, giving the connection's phases with record.
func netDial(ctx context.Context, address NetAddress, cfg *tls.Config, greet func(*NetConn) error, record func(context.Context, []TracedPhase)) (*NetConn, error) {
	conn, err := ConnectRetried(ctx, func(attempt context.Context) (*NetConn, error) {
		timed, timing := WithConnTiming(attempt)
		dialer := &net.Dialer{}
		conn, err := PolicyDialer(SocketDial(dialer.DialContext))(timed, "tcp", address.HostPort)
		if err != nil {
			if !errors.Is(err, ErrTargetRefused) {
				err = NetFailure(attempt, fmt.Errorf("connecting to %s: %w", address.HostPort, err))
			}
			return nil, err
		}
		c := &NetConn{Conn: conn, Reader: bufio.NewReader(conn), Stop: BindDeadline(ctx, conn)}
		if cfg != nil {
			if err := timing.Handshake("tls", func() error { return c.secure(attempt, cfg, address.Host, address.HostPort) }); err != nil {
				c.End()
				return nil, err
			}
		}
		c.Phases = timing.Phases()
		if greet != nil {
			if err := greetWithin(ctx, attempt, c, greet); err != nil {
				c.End()
				return nil, err
			}
		}
		return c, nil
	})
	if err == nil {
		record(ctx, conn.Phases)
	}
	return conn, err
}

// greetWithin reads c's greeting with greet within attempt, the attempt's
// context, and then holds c to ctx's deadline again.
func greetWithin(ctx, attempt context.Context, c *NetConn, greet func(*NetConn) error) error {
	if attempt == ctx {
		return greet(c)
	}
	if deadline, ok := attempt.Deadline(); ok {
		if err := Deadline(attempt, c, deadline); err != nil {
			return err
		}
	}
	stop := EndOnDone(attempt, c.SetDeadline)
	err := greet(c)
	if !stop() && err == nil {
		// The attempt ended as the greeting was read, and its deadline may
		// be set on the connection after the one put back below.
		err = NetFailure(attempt, attempt.Err())
	}
	deadline, _ := ctx.Deadline()
	if setErr := Deadline(ctx, c, deadline); err == nil {
		err = setErr
	}
	return err
}

// BindDeadline ends conn's reads and writes at ctx's deadline, or as soon as
// ctx is cancelled (EndOnDone). stop stops the latter, as context.AfterFunc's
// does.
func BindDeadline(ctx context.Context, conn net.Conn) (stop func() bool) {
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	return EndOnDone(ctx, conn.SetDeadline)
}

// EndOnDone sets a deadline long past with set, a connection's SetDeadline
// or SetReadDeadline, once ctx ends, so a read or write waiting ends with it:
// a scrape cancelled before its deadline, as when every probe waiting for it
// went away, ends it too. stop stops that, as context.AfterFunc's does.
func EndOnDone(ctx context.Context, set func(time.Time) error) (stop func() bool) {
	return context.AfterFunc(ctx, func() { _ = set(time.Unix(1, 0)) })
}

// ReadDeadline sets conn's read deadline to t, as a resend's wait, and keeps
// it past once ctx has ended (keptEnded).
func ReadDeadline(ctx context.Context, conn interface{ SetReadDeadline(time.Time) error }, t time.Time) error {
	return keptEnded(ctx, conn.SetReadDeadline, t)
}

// Deadline is ReadDeadline for the whole deadline, reads and writes.
func Deadline(ctx context.Context, conn interface{ SetDeadline(time.Time) error }, t time.Time) error {
	return keptEnded(ctx, conn.SetDeadline, t)
}

// keptEnded sets a deadline with set, a connection's SetDeadline or
// SetReadDeadline, to t, and to a time long past once ctx has ended. The
// past deadline that ended ctx set (EndOnDone, BindDeadline) would otherwise
// be replaced by t, and a scrape whose probe went away would wait out the
// resend or the read window. Set after t, the check of ctx sees that it
// ended before, or the func ctx's end runs comes after and sets the past
// deadline.
func keptEnded(ctx context.Context, set func(time.Time) error, t time.Time) error {
	if err := set(t); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return set(time.Unix(1, 0))
	}
	return nil
}

// PeerClosed says whether a read or a write failed because the other end closed
// the connection, before an answer or in the middle of one.
func PeerClosed(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// ConnFailure returns the failure of a read or a write of the connection to
// address, made while doing, such as reading an answer.
func ConnFailure(ctx context.Context, address NetAddress, doing string, err error) error {
	if PeerClosed(err) {
		return fmt.Errorf("%s closed the connection while %s", address.HostPort, doing)
	}
	return NetFailure(ctx, fmt.Errorf("%s %s: %w", doing, address.HostPort, err))
}

// NetFailure returns the failure of a connection, a handshake, a read or a
// write. When the scrape's deadline or cancellation ended it, that is the
// failure: the connection's deadline is set to make it end, and its timer
// can fire before the context's own. So a connection that timed out is the
// deadline's failure, whether or not the context says so yet.
func NetFailure(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(err, ctxErr) {
		return fmt.Errorf("%w (%w)", ctxErr, err)
	}
	if errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%w (%w)", context.DeadlineExceeded, err)
	}
	return err
}

// RanOut reports whether err is the trip's deadline running out: ctx says
// so, or err is a deadline's and ctx's has passed, as when a socket's
// deadline came before the context's timer fired. A deadline of the
// request's own, such as its timeout parameter or its
// retry.attempt_timeout, is not the trip's.
func RanOut(ctx context.Context, err error) bool {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	deadline, ok := ctx.Deadline()
	return ok && errors.Is(err, context.DeadlineExceeded) && !time.Now().Before(deadline)
}
