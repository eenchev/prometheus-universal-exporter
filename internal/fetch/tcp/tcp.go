package tcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The tcp request type reads a service that answers a line of text over a
// TCP connection with its statistics as text: memcached's stats, a
// ZooKeeper four-letter word, HAProxy's runtime API, NUT's upsd,
// Beanstalkd's stats. The answer goes to the decoder and the transforms
// like an http answer's body, so text, regex, csv, prometheus, json or yaml
// read it as they would read a body.
//
//	request:
//	  type: tcp
//	  greeting: "^220[ -]"  # optional: what the server says first must match it
//	  send: "stats\r\n"     # optional: written once the connection is made
//	  terminator: "END\r\n" # optional: the answer ends with it; else at the close
//
// A server that starts in plaintext and switches to TLS on request (SMTP on
// 587, IMAP on 143, POP3 on 110, FTP on 21) is read with starttls. The
// greeting is read, the protocol's request for TLS is sent (StartTLS), and
// the handshake is made with the tls block's settings, or the defaults
// without one. Then send is written over TLS.
//
// A service that speaks first (SMTP, FTP, POP3, IMAP, SSH) is checked with
// greeting. The greeting is read and must match the pattern before send is
// written, so the server never sees a command before it has greeted, as
// these protocols require. Without send, the greeting is the answer. The
// greeting is the first line. If that line begins with a three-digit code
// and a '-' (SMTP's and FTP's continuation), it is every line up to the one
// that begins with the code and no '-' (tcpReadGreeting).
//
// The duration of each step, and the greeting, are given to the transforms
// as the answer's headers (tcpHeaders). jq and yq read them as $headers and
// Python as response.headers. The body stays the answer the server wrote,
// so a collector that reads only the body sees what it saw before.
//
// The probe's target is host:port or [v6]:port. The port is required, since
// none of these services has a port of its own. A tls block makes the
// scrape speak TLS. The exporter dials the target through the target
// policy, as every type that reaches a server does. It makes one connection
// per scrape and closes it when the scrape is over. These services answer
// one command per connection, several close it after the answer, and a
// connection kept between scrapes would need its own keepalive, idle
// timeout and limit.
//
// send may hold {{param_name}} placeholders, filled from the probe. A value
// may hold only letters, digits and . _ - : / @ + = , % (lineValue). Any
// other value is refused before the connection is made. A line break would
// end the line the configuration wrote, but less can do the same, since
// these servers split a line on more than its end. HAProxy's runtime API
// runs each ';'-separated command of a line, and memcached, ZooKeeper and
// NUT split arguments on blanks. So a value with a ';' or a blank could add
// a command or an argument of the probe's.
//
// Reading stops once the answer ends with terminator, which stays in the
// body, or, without one, when the server closes the connection. Either way
// the answer is held to the response limit as it arrives. The scrape's
// deadline bounds the connection, the handshake, the write and the read. A
// server that keeps the connection open without sending the terminator
// fails the scrape when the deadline comes.
//
// The type imports nothing outside the standard library.

// TCPConfig is a tcp collector's own request keys. They are the pattern the
// server's greeting must match (no greeting is read when empty), the text
// written once the connection is made or the greeting has come (nothing
// when empty), what the answer ends with (when empty, the answer ends when
// the server closes the connection), and whether the answer is a JSON
// document of the exchange. request.starttls, which tlscert also takes,
// belongs to the common part (model.RequestConfig.StartTLS).
//
// UDP sends send, or send_hex, as one datagram and takes the first datagram
// that comes back as the answer. SendHex is send as hexadecimal bytes, for
// a protocol whose requests are binary. AnswerBytes is a length the answer
// ends at, for a protocol whose answers end neither with a terminator nor
// with the connection: Modbus TCP, whose server keeps the connection open
// and whose answer to a read is as long as the read asks.
type TCPConfig struct {
	Greeting    string `yaml:"greeting,omitempty"`
	Send        string `yaml:"send,omitempty"`
	SendHex     string `yaml:"send_hex,omitempty"`
	Terminator  string `yaml:"terminator,omitempty"`
	AnswerBytes int    `yaml:"answer_bytes,omitempty"`
	UDP         bool   `yaml:"udp,omitempty"`
	Document    bool   `yaml:"document,omitempty"`
	// Steps are a conversation, in place of send and of where its answer
	// ends: each step's text written and its answer read until it matches
	// the step's until (tcpsteps.go).
	Steps []TCPStep `yaml:"steps,omitempty"`
	// ConnectOnly makes the scrape a check that the port accepts a
	// connection. It dials, makes the TLS handshake with a tls block, and
	// closes, writing and reading nothing. Its answer is a JSON document of
	// whether it connected (tcpconnect.go). ConnectTimeout bounds the
	// connection and the handshake. Ports are the ports of the target's host
	// to dial at once, in place of the target's port.
	ConnectOnly    bool           `yaml:"connect_only,omitempty"`
	ConnectTimeout model.Duration `yaml:"connect_timeout,omitempty"`
	Ports          []int          `yaml:"ports,omitempty"`
}

// tcpRequest is a tcp collector's own request keys: the zero TCPConfig of
// a collector built in code whose request has not been validated, which
// sets them (ValidateRequest).
func tcpRequest(c *model.Collector) TCPConfig {
	own, _ := c.Request.Own.(TCPConfig)
	return own
}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:              fetch.RequestTypeTCP,
		Counters:          []fetch.TypeCounter{{Suffix: "greeting_mismatches_total", Help: "Greetings that did not match this collector's request.greeting, which failed their scrape."}, {Suffix: "closed_before_answer_total", Help: "Connections the server closed before this collector's whole answer came: before request.terminator or request.answer_bytes."}},
		Fields:            []string{"retry", "tls", "starttls", "max_response_bytes", "allowed_targets", "denied_targets", "unix_socket"},
		Config:            TCPConfig{},
		KeyRules:          tcpKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "tls"},
		Requester:         tcpRequester{},
		TargetHint:        func(*model.Collector) (string, string) { return "Server", "host:port" },
		AnswerHint:        "Paste what the service answers, or the JSON document the exporter makes of it with request.document, as the Response of a run shows it",
		Templates:         tcpTemplates,
		// start_tls is ldap's StartTLS, a boolean: this type's names the
		// protocol that asks for TLS.
		KeyAdvice: map[string]string{"start_tls": "a tcp collector begins TLS on its plaintext connection with starttls, which names the protocol that asks for it: smtp, imap, pop3 or ftp"},

		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			if len(tcpRequest(c).Steps) > 0 {
				return fetch.UnusedParamsIn(c, unused, "its steps' send or its label values")
			}
			return fetch.UnusedParamsIn(c, unused, "its request.send or its label values")
		},
		// A target's own tls block, which replaces the collector's whole
		// (WithTargetAccount), is checked as the collector's is.
		CheckTargetRequest: func(_ *model.Collector, t *model.StaticTarget) error { return fetch.CheckTargetTLS(t) },
		Stage:              "tcp",
		CheckFiles:         checkTCPFiles,
		JSONDocument: func(c *model.Collector) string {
			if tcpRequest(c).ConnectOnly {
				return "the JSON document request.connect_only makes of whether a port took a connection"
			}
			if tcpRequest(c).Document {
				return "the JSON document request.document makes of what a tcp server says"
			}
			return ""
		},
	})
	fetch.TemplateEscapers["line"] = escapeLineValue
	fetch.TemplateRenderedRules["line"] = refuseEmptySend
}

// tcpRequester is the tcp request type's Requester.
type tcpRequester struct{}

// Validate checks a tcp collector's request and fills in its defaults.
func (tcpRequester) Validate(c *model.Collector) error {
	return validateTCPRequest(c)
}

// Fetch performs one request of a tcp collector.
func (tcpRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	return fetchTCP(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks a tcp collector's target.
func (tcpRequester) CheckTarget(c *model.Collector, target string, _ bool) error {
	_, err := parseTCPTargetOf(c, target)
	return err
}

// Label is the url label of a tcp request.
func (tcpRequester) Label(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	return tcpLabel(target, c, overrides)
}

// Method is the http_method label of a tcp request.
func (tcpRequester) Method(c *model.Collector, overrides fetch.RequestOverrides) string {
	return tcpMethod(c, overrides)
}

// Display renders a tcp target for logs and labels.
func (tcpRequester) Display(target string) string {
	return tcpDisplay(target)
}

// tcpTimeout bounds a scrape with no deadline of its own.
const tcpTimeout = 30 * time.Second

// tcpMaxText is the most bytes of send and of terminator: a command line
// of these protocols is a few words, and the terminator a line.
const tcpMaxText = 64 << 10

// The http_method labels of a scrape: SEND when it writes send, READ when it
// only reads what the server says first.
const (
	tcpMethodSend = "SEND"
	tcpMethodRead = "READ"
)

func validateTCPRequest(x *model.Collector) error {
	t := x.Request.TLS
	r := tcpRequest(x)
	if (t.CertFile == "") != (t.KeyFile == "") {
		return fmt.Errorf("collector %q request.tls sets only one of cert_file and key_file; a client certificate needs both", x.Name)
	}
	if t.ServerName != "" {
		if _, err := fetch.CanonicalHost(t.ServerName); err != nil {
			return fmt.Errorf("collector %q request.tls.server_name %q: %w", x.Name, t.ServerName, err)
		}
	}
	if len(r.Send) > tcpMaxText {
		return fmt.Errorf("collector %q request.send is %d bytes, more than the %d a tcp collector may send; it is a command, such as \"stats\\r\\n\"", x.Name, len(r.Send), tcpMaxText)
	}
	if len(r.Terminator) > tcpMaxText {
		return fmt.Errorf("collector %q request.terminator is %d bytes, more than the %d it may be; it is what the answer ends with, such as \"END\\r\\n\"", x.Name, len(r.Terminator), tcpMaxText)
	}
	if fetch.HasPathParams(r.Terminator) {
		return fmt.Errorf("collector %q request.terminator %q has a placeholder; the end of the answer is matched as it is written", x.Name, r.Terminator)
	}
	if err := validateTCPConnect(x, r); err != nil {
		return err
	}
	if err := validateTCPBinary(x.Name, r); err != nil {
		return err
	}
	if err := validateTCPTransport(x, r); err != nil {
		return err
	}
	if err := validateTCPGreeting(x.Name, r); err != nil {
		return err
	}
	if err := validateTCPStartTLS(x.Name, x.Request.StartTLS, r); err != nil {
		return err
	}
	if err := validateTCPSteps(x.Name, r); err != nil {
		return err
	}
	placeholders, err := (fetch.TemplateField{Where: "request.send", Text: r.Send, Kind: "line"}).Parse()
	if err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	// A default is held to what a probe's value is, here rather than at
	// every scrape that leaves the parameter out.
	for _, p := range placeholders {
		if character, refused := fetch.LineValueRefused(p.Default); p.HasDefault && refused {
			return fmt.Errorf("collector %q request.send: the default of %s holds %s; %s", x.Name, p.Name, character, lineValueRule)
		}
	}
	return nil
}

// validateTCPBinary checks send_hex and answer_bytes. send_hex must be pairs
// of hexadecimal digits, with or without blanks between them, of at most
// tcpMaxText bytes. It must hold no placeholder, since a probe's value would
// be text in a binary request, and must not be beside send. answer_bytes
// must be above 0 and not beside terminator, since each marks where the
// answer ends. A length past the response limit fails the scrape before
// anything is read (tcpReadBytes).
func validateTCPBinary(name string, r TCPConfig) error {
	if r.SendHex != "" {
		if r.Send != "" {
			return fmt.Errorf("collector %q sets request.send and request.send_hex; send_hex is send written as hexadecimal bytes, so write one of them", name)
		}
		if strings.Contains(r.SendHex, "{{") {
			return fmt.Errorf("collector %q request.send_hex has a placeholder; the bytes are sent as written, and no probe parameter fills them", name)
		}
		b, err := tcpHexBytes(r.SendHex)
		if err != nil {
			return fmt.Errorf("collector %q request.send_hex: %w", name, err)
		}
		if len(b) > tcpMaxText {
			return fmt.Errorf("collector %q request.send_hex is %d bytes, more than the %d a tcp collector may send", name, len(b), tcpMaxText)
		}
	}
	switch {
	case r.AnswerBytes < 0:
		return fmt.Errorf("collector %q request.answer_bytes is %d; it is how many bytes the answer is, above 0, or left out", name, r.AnswerBytes)
	case r.AnswerBytes > 0 && r.Terminator != "":
		return fmt.Errorf("collector %q sets request.answer_bytes and request.terminator; each says where the answer ends, so write one of them", name)
	}
	return nil
}

// tcpHexBytes reads send_hex: pairs of hexadecimal digits, in either case,
// with blanks, tabs and line breaks between them or none.
func tcpHexBytes(text string) ([]byte, error) {
	digits := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, text)
	if digits == "" {
		return nil, errors.New("it holds no byte; write the bytes sent as pairs of hexadecimal digits, such as \"00 01 00 00 00 06 01 03 00 00 00 02\"")
	}
	b, err := hex.DecodeString(digits)
	if err != nil {
		if invalid, ok := errors.AsType[hex.InvalidByteError](err); ok {
			return nil, fmt.Errorf("%q is not a hexadecimal digit; write the bytes sent as pairs of hexadecimal digits, such as \"00 01 00 00 00 06 01 03 00 00 00 02\"", string(rune(invalid)))
		}
		return nil, fmt.Errorf("it has %d hexadecimal digits, an odd number; each byte is two digits", len(digits))
	}
	return b, nil
}

// validateTCPTransport checks udp and unix_socket. A UDP exchange is one
// datagram each way. It has no greeting, no TLS, and no terminator or length
// to read up to, and it must send something, since a UDP server speaks only
// when spoken to. A Unix socket is a stream connection to a path on the
// exporter's side (ValidateUnixSocket); a datagram socket is not reached.
func validateTCPTransport(x *model.Collector, r TCPConfig) error {
	if err := fetch.ValidateUnixSocket(x, x.Request.UnixSocket); err != nil {
		return err
	}
	if !r.UDP {
		return nil
	}
	switch {
	case x.Request.UnixSocket != "":
		return fmt.Errorf("collector %q sets request.udp and request.unix_socket; a Unix socket is reached as a stream, so leave udp out with unix_socket", x.Name)
	case x.Request.TLS != model.TLSConfig{} || x.Request.StartTLS != "":
		return fmt.Errorf("collector %q sets request.udp and request.tls or request.starttls; the exporter speaks no TLS over UDP, so leave them out", x.Name)
	case r.Greeting != "":
		return fmt.Errorf("collector %q sets request.udp and request.greeting; a UDP server says nothing before it is sent a datagram, so leave greeting out", x.Name)
	case r.Terminator != "" || r.AnswerBytes > 0:
		return fmt.Errorf("collector %q sets request.udp and request.terminator or request.answer_bytes; over UDP the answer is the first datagram that comes back, so leave them out", x.Name)
	case r.Send == "" && r.SendHex == "":
		return fmt.Errorf("collector %q sets request.udp without request.send or request.send_hex; a UDP server answers a datagram it is sent, so write what is sent", x.Name)
	}
	return nil
}

// validateTCPGreeting checks request.greeting. It must be a pattern Go's
// regexp compiles, bounded as send is, with no placeholder, since it is the
// configuration's check of the server and not a probe's. Without send,
// there must be no terminator, since nothing is read after the greeting.
func validateTCPGreeting(name string, r TCPConfig) error {
	if r.Greeting == "" {
		return nil
	}
	if len(r.Greeting) > tcpMaxText {
		return fmt.Errorf("collector %q request.greeting is %d bytes, more than the %d it may be; it is a pattern of the server's first line, such as \"^220[ -]\"", name, len(r.Greeting), tcpMaxText)
	}
	if fetch.HasPathParams(r.Greeting) {
		return fmt.Errorf("collector %q request.greeting %q has a placeholder; the greeting is matched against the pattern as it is written", name, r.Greeting)
	}
	// Compiled through expr's cache, as a regex rule's pattern is, so that a
	// scrape finds it compiled rather than compiling up to 64 KiB of
	// pattern each time (tcpGreetingPattern).
	if _, err := tcpGreetingPattern(r.Greeting); err != nil {
		return fmt.Errorf("collector %q request.greeting %q is not a regular expression Go reads: %w", name, r.Greeting, err)
	}
	if r.Send == "" && r.SendHex == "" && (r.Terminator != "" || r.AnswerBytes > 0) {
		return fmt.Errorf("collector %q sets request.greeting and request.%s without request.send or send_hex; with nothing sent the greeting is the answer, and nothing is read after it for it to end", name, tcpEndKey(r))
	}
	return nil
}

// validateTCPStartTLS checks request.starttls. It must be a protocol
// StartTLS speaks, and without send there must be no terminator, since
// nothing is read after the handshake. A tls block gives the handshake's
// settings, so any tls block may go with it. With no tls block the defaults
// apply, never plaintext.
func validateTCPStartTLS(name, protocol string, r TCPConfig) error {
	if protocol == "" {
		return nil
	}
	if err := fetch.ValidateStartTLS(name, fetch.RequestTypeTCP, protocol); err != nil {
		return err
	}
	if r.Send == "" && r.SendHex == "" && (r.Terminator != "" || r.AnswerBytes > 0) {
		return fmt.Errorf("collector %q sets request.starttls and request.%s without request.send or send_hex; with nothing sent the scrape ends with the TLS handshake, and nothing is read after it for it to end", name, tcpEndKey(r))
	}
	return nil
}

// tcpGreetingPattern is request.greeting compiled, once per distinct
// pattern while it is in use (expr.CompileRegex).
var tcpGreetingPattern = expr.CompileRegex

// tcpAddress is a target as a scrape reaches it: host as the policy
// matches it and TLS verifies it, HostPort what is dialed.
type tcpAddress struct {
	host, hostPort string
}

// parseTCPTarget reads a target: host:port or [v6]:port. The port is
// required unless portRequired is false, as for a request.unix_socket
// collector, whose target names the service and is never dialed. Nothing
// else may come with it.
func parseTCPTarget(raw string, portRequired bool) (tcpAddress, error) {
	target := strings.TrimSpace(raw)
	if strings.Contains(target, "://") {
		scheme, _, _ := strings.Cut(target, "://")
		return tcpAddress{}, fmt.Errorf("target %q has the scheme %s://; a tcp target is host:port, and request.tls makes the scrape speak TLS", raw, scheme)
	}
	if strings.ContainsAny(target, "/?#@") {
		return tcpAddress{}, fmt.Errorf("target %q has a path, query or user in it; a tcp target is only the host and its port", raw)
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil && !portRequired && target != "" && !strings.Contains(strings.Trim(target, "[]"), ":") {
		canonical, err := fetch.CanonicalHost(strings.Trim(target, "[]"))
		if err != nil {
			return tcpAddress{}, err
		}
		return tcpAddress{host: canonical, hostPort: canonical}, nil
	}
	if err != nil {
		return tcpAddress{}, fmt.Errorf("target %q is not host:port; a tcp target names its port, which no default stands in for, and an IPv6 address in brackets, as [2001:db8::1]:11211", raw)
	}
	if host == "" {
		return tcpAddress{}, fmt.Errorf("target %q names no host; a tcp target is host:port", raw)
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return tcpAddress{}, fmt.Errorf("target %q has the port %q; want a number from 1 to 65535", raw, port)
	}
	canonical, err := fetch.CanonicalHost(host)
	if err != nil {
		return tcpAddress{}, err
	}
	return tcpAddress{host: canonical, hostPort: net.JoinHostPort(canonical, port)}, nil
}

// tcpSecure reports whether a scrape of c speaks TLS. It does when c has a
// tls block, even an empty one (model.TLSConfig.Set), which asks for TLS
// verified with the system roots rather than plaintext. It also does with
// starttls, which begins TLS with the tls block's settings, or with the
// system roots without one.
func tcpSecure(c *model.Collector) bool {
	return c.Request.TLS != model.TLSConfig{} || c.Request.StartTLS != ""
}

// tcpURL returns the url label and the trace's URL of a scrape:
// tcp://host:port, tls:// over TLS (from the start or after STARTTLS), or
// udp:// over UDP. Over a Unix socket it is unix:// and the socket's path;
// the target is then the service's name in the labels and is never dialed.
func tcpURL(a tcpAddress, c *model.Collector) string {
	switch {
	case c.Request.UnixSocket != "" && tcpSecure(c):
		return "tls+unix://" + c.Request.UnixSocket
	case c.Request.UnixSocket != "":
		return "unix://" + c.Request.UnixSocket
	case tcpRequest(c).UDP:
		return "udp://" + a.hostPort
	case tcpSecure(c):
		return "tls://" + a.dialed()
	}
	return "tcp://" + a.dialed()
}

// dialed is the address as a url label shows it: host:port, or, for the
// host alone of a collector of request.ports, the host, an IPv6 address in
// brackets.
func (a tcpAddress) dialed() string {
	if a.hostPort == a.host && strings.Contains(a.host, ":") {
		return "[" + a.host + "]"
	}
	return a.hostPort
}

func tcpLabel(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	a, err := parseTCPTargetOf(c, target)
	if err != nil {
		return "", err
	}
	return tcpURL(a, fetch.WithTargetAccount(c, overrides)), nil
}

func tcpMethod(c *model.Collector, _ fetch.RequestOverrides) string {
	if tcpRequest(c).ConnectOnly {
		return tcpMethodConnect
	}
	if r := tcpRequest(c); r.Send == "" && r.SendHex == "" && len(r.Steps) == 0 {
		return tcpMethodRead
	}
	return tcpMethodSend
}

// tcpDisplay renders a target for logs and labels. A valid target is shown
// as written, since it holds no credentials. A target without a port belongs
// to a request.unix_socket or request.ports collector, which the display
// does not know about, or is a bare IPv6 address.
func tcpDisplay(target string) string {
	if _, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(target), "[]")); err == nil {
		return strings.TrimSpace(target)
	}
	if _, err := parseTCPTarget(target, false); err != nil {
		return "<invalid target>"
	}
	return strings.TrimSpace(target)
}

// fetchTCP makes a scrape's connection, writes send and answers what the
// server wrote back.
func fetchTCP(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	// A static target's own tls block, in place of the collector's.
	c = fetch.WithTargetAccount(c, overrides)
	address, err := parseTCPTargetOf(c, target)
	if err != nil {
		return nil, err
	}
	send, err := fetch.TemplateField{Where: "request.send", Text: tcpRequest(c).Send, Kind: "line"}.Render(overrides.Params)
	if err != nil {
		return nil, err
	}
	if hexText := tcpRequest(c).SendHex; hexText != "" {
		b, err := tcpHexBytes(hexText)
		if err != nil {
			return nil, fmt.Errorf("request.send_hex: %w", err)
		}
		send = string(b)
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, tcpTimeout)
	defer cancel()
	secure := tcpSecure(c)
	var cfg *tls.Config
	if secure {
		if cfg, err = fetch.TLSConfigOf(c.Request.TLS); err != nil {
			return nil, fmt.Errorf("request.tls: %w", err)
		}
		if cfg.ServerName == "" {
			cfg.ServerName = address.host
		}
	}
	// Check the host's name now, and the address when the connection is
	// made, as an http request's connections are checked. Over a Unix
	// socket, check the target's name as written, which is never looked up
	// (overSocket).
	if policy := fetch.PolicyOf(c); policy != nil {
		guard := &fetch.PolicyGuard{Policy: policy, Hosts: map[string]bool{}, Socket: c.Request.UnixSocket != ""}
		target := &url.URL{Scheme: "tcp", Host: address.hostPort}
		if err := guard.Check(ctx, target); err != nil {
			fetch.TraceRefused(ctx, target.String(), err)
			return nil, err
		}
		ctx = context.WithValue(ctx, fetch.PolicyGuardKey{}, guard)
	}
	if tcpRequest(c).ConnectOnly {
		return fetchTCPConnect(ctx, start, target, address, cfg, c)
	}
	label := tcpURL(address, c)
	traced := http.Header{"Tcp-Send": {fetch.TCPShown(send)}}
	steps, err := tcpRenderSteps(c, overrides)
	if err != nil {
		return nil, err
	}
	if len(steps) > 0 {
		traced = http.Header{"Tcp-Steps": {tcpShownSteps(steps)}}
	}
	if pattern := tcpRequest(c).Greeting; pattern != "" {
		// Before Tcp-Send in a report, which lists headers by name, as the
		// greeting comes before the write.
		traced.Set("Tcp-Greeting", fetch.TCPShown(pattern))
	}
	if protocol := c.Request.StartTLS; protocol != "" {
		traced.Set("Tcp-Starttls", protocol)
	}
	fetch.TraceRequest(ctx, tcpMethod(c, overrides), label, traced, "", false)
	// The connection's lookup, connection and TLS handshake are the
	// request's phases, whether it went on to an answer or not.
	timedCtx, timing := fetch.WithConnTiming(ctx)
	x, err := tcpExchange(timedCtx, address, cfg, send, steps, c)
	fetch.TracePhases(ctx, timing.Phases())
	if err != nil {
		fetch.TraceFailedOutcome(ctx, x.begun()+"error: "+err.Error())
		return nil, err
	}
	fetch.TraceOutcome(ctx, x.outcome())
	fetch.TraceFacts(ctx, x.facts()...)
	headers, body := x.headers(), x.body
	if tcpRequest(c).Document {
		if body, err = x.document(address, fetch.ResponseLimit(c)); err != nil {
			return nil, err
		}
		headers.Set("Content-Type", "application/json")
	}
	return &fetch.HTTPResponse{
		StatusCode: http.StatusOK,
		NoStatus:   true,
		// No Content-Type without request.document: the decoder is
		// decoder.type, or what the body reads as, as for a file whose
		// extension says nothing.
		Headers:   headers,
		Body:      body,
		Target:    target,
		Collector: c.Name,
		Duration:  time.Since(start),
	}, nil
}

// tcpExchanged holds what a scrape's exchange read and how long each step
// took. A step it did not take is 0. greeting is nil without
// request.greeting or request.starttls, and starttls, the protocol, is
// empty without request.starttls.
type tcpExchanged struct {
	body     []byte
	how      string
	greeting []byte
	// before are the 120 replies an FTP server said before its greeting,
	// for the debug report alone (ReadStartTLSGreeting).
	before []byte
	// matched is whether request.greeting checked the greeting.
	matched bool
	// answered is false when nothing was read after the greeting, which is
	// then the answer.
	answered                                   bool
	connect, handshake, greet, upgrade, answer time.Duration
	// total is the whole exchange, from the dial to the end of the read.
	total  time.Duration
	secure bool
	// starttls is the protocol whose request began TLS, steps its commands
	// and the server's answers, and version the TLS version the handshake
	// settled on, for the debug report.
	starttls string
	steps    []fetch.StartTLSStep
	version  uint16
	// conversation is what request.steps wrote and read, each step's text,
	// answer and time; body is then their answers one after another.
	conversation []tcpStepRead
}

// tcpDocument is a scrape's answer as request.document hands it to the
// transforms. Steps the scrape did not take, and what it did not read, are
// left out rather than written as null or 0, unlike a dns record's fields
// of another type.
type tcpDocument struct {
	Greeting        *string  `json:"greeting,omitempty"`
	Answer          *string  `json:"answer,omitempty"`
	StartTLS        string   `json:"starttls,omitempty"`
	ConnectSeconds  float64  `json:"connect_seconds"`
	TLSSeconds      *float64 `json:"tls_seconds,omitempty"`
	GreetingSeconds *float64 `json:"greeting_seconds,omitempty"`
	StartTLSSeconds *float64 `json:"starttls_seconds,omitempty"`
	AnswerSeconds   *float64 `json:"answer_seconds,omitempty"`
	// Steps are, of request.steps, each step's text, answer and seconds.
	Steps           []tcpStepDocument `json:"steps,omitempty"`
	DurationSeconds float64           `json:"duration_seconds"`
}

// document returns the exchange as a JSON document (tcpDocument). JSON text
// is UTF-8, so a greeting or answer holding other bytes fails the scrape, as
// a redis reply or an LDAP value does, rather than reaching the rules with
// its bytes replaced. The document is the body the rules read, so it is held
// to the response limit like a body. The greeting and the answer share the
// limit as they are read (tcpExchange). But JSON writes a control byte as
// six bytes ("\u0001") and adds its keys and timings, so a document of a
// greeting and an answer within the limit can still exceed it.
func (x *tcpExchanged) document(address tcpAddress, limit int64) ([]byte, error) {
	seconds := func(d time.Duration) *float64 { s := d.Seconds(); return &s }
	doc := tcpDocument{ConnectSeconds: x.connect.Seconds(), DurationSeconds: x.total.Seconds()}
	if x.secure {
		doc.TLSSeconds = seconds(x.handshake)
	}
	if x.starttls != "" {
		doc.StartTLS, doc.StartTLSSeconds = x.starttls, seconds(x.upgrade)
	}
	if x.greeting != nil {
		if !utf8.Valid(x.greeting) {
			return nil, fmt.Errorf("the greeting of %s holds bytes that are not UTF-8 text, which the JSON document of request.document cannot hold as they are; leave request.document out to read them as they came", address.hostPort)
		}
		greeting := string(x.greeting)
		doc.Greeting, doc.GreetingSeconds = &greeting, seconds(x.greet)
	}
	if x.answered {
		if !utf8.Valid(x.body) {
			return nil, fmt.Errorf("the answer of %s holds bytes that are not UTF-8 text, which the JSON document of request.document cannot hold as they are; leave request.document out to read them as they came", address.hostPort)
		}
		answer := string(x.body)
		doc.Answer, doc.AnswerSeconds = &answer, seconds(x.answer)
	}
	for _, step := range x.conversation {
		doc.Steps = append(doc.Steps, tcpStepDocument{Send: step.send, Answer: string(step.answer), Seconds: step.took.Seconds()})
	}
	document, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	if int64(len(document)) > limit {
		return nil, model.MarkError(model.Errorf("the JSON document request.document makes of what %s said is %d bytes, larger than the response limit of %d bytes; raise request.max_response_bytes or limits.max_response_bytes", address.hostPort, len(document), model.Size(limit)), model.ErrLimitExceeded)
	}
	return document, nil
}

// The headers a tcp answer carries, for the transforms (tcpHeaders).
const (
	tcpHeaderConnect  = "X-Tcp-Connect-Seconds"
	tcpHeaderTLS      = "X-Tcp-Tls-Seconds"
	tcpHeaderGreeting = "X-Tcp-Greeting"
	tcpHeaderGreet    = "X-Tcp-Greeting-Seconds"
	tcpHeaderStartTLS = "X-Tcp-Starttls-Seconds"
	tcpHeaderAnswer   = "X-Tcp-Answer-Seconds"
)

// headers returns the answer's headers: how long the connection, the TLS
// handshake, the greeting, the request for TLS and the answer took, in
// seconds, each when the scrape took that step; and the greeting, one value
// per line without its line end, like a header sent once per line. A tcp
// answer has no headers of its own, so these name no header a server sent.
// They let a jq rule ($headers) and a Python script (response.headers) read
// what is not the body, without changing the body.
func (x *tcpExchanged) headers() http.Header {
	h := http.Header{tcpHeaderConnect: {tcpSeconds(x.connect)}}
	if x.secure {
		h.Set(tcpHeaderTLS, tcpSeconds(x.handshake))
	}
	if x.greeting != nil {
		h.Set(tcpHeaderGreet, tcpSeconds(x.greet))
		h[tcpHeaderGreeting] = tcpGreetingLines(x.greeting)
	}
	if x.starttls != "" {
		h.Set(tcpHeaderStartTLS, tcpSeconds(x.upgrade))
	}
	if x.answered {
		h.Set(tcpHeaderAnswer, tcpSeconds(x.answer))
	}
	return h
}

// outcome is how a debug report tells the exchange's end: the greeting, when
// one was read, the request for TLS and the TLS version begun with it, then
// how reading the answer stopped.
func (x *tcpExchanged) outcome() string {
	if x.greeting == nil && len(x.conversation) > 0 {
		return x.how
	}
	if x.greeting == nil {
		return fmt.Sprintf("read %d bytes, %s", len(x.body), x.how)
	}
	greeted := x.greeted()
	if x.starttls != "" {
		greeted += "; began " + tls.VersionName(x.version)
	}
	if x.answered && len(x.conversation) > 0 {
		return fmt.Sprintf("%s; %s", greeted, x.how)
	}
	if x.answered {
		return fmt.Sprintf("%s; read %d bytes, %s", greeted, len(x.body), x.how)
	}
	return greeted + "; nothing sent, the greeting is the answer"
}

// facts are what a span tells of the exchange (TracedRequest.Facts): the
// sizes of the greeting and of the answer, and that request.greeting
// matched, never what the server sent, which the outcome quotes.
func (x *tcpExchanged) facts() []fetch.TraceFact {
	var facts []fetch.TraceFact
	if x.greeting != nil {
		facts = append(facts, fetch.IntFact("tcp.greeting.bytes", len(x.before)+len(x.greeting)))
		if x.matched {
			facts = append(facts, fetch.BoolFact("tcp.greeting.matched", true))
		}
	}
	if x.greeting == nil || x.answered {
		facts = append(facts, fetch.IntFact("tcp.answer.bytes", len(x.body)))
	}
	return facts
}

// greeted is how a debug report tells the greeting, and the request for TLS
// that followed it.
func (x *tcpExchanged) greeted() string {
	greeted := "greeted with " + fetch.TCPShown(string(x.before)+string(x.greeting))
	if x.matched {
		greeted += ", which matched request.greeting"
	}
	if x.starttls != "" {
		greeted += "; " + fetch.StartTLSShown(x.steps)
	}
	return greeted
}

// begun is what a debug report tells before the error of an exchange that
// failed: the greeting and the request for TLS, when the handshake after
// STARTTLS failed, as tlscert's report does; "" otherwise, x being nil.
func (x *tcpExchanged) begun() string {
	if x == nil || x.greeting == nil {
		return ""
	}
	return x.greeted() + "; "
}

// tcpSeconds writes a duration as a number of seconds, as Prometheus's
// series of durations are.
func tcpSeconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64)
}

// tcpGreetingLines are a greeting's lines without their line ends.
func tcpGreetingLines(greeting []byte) []string {
	text := strings.TrimSuffix(strings.TrimSuffix(string(greeting), "\n"), "\r")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimSuffix(line, "\r")
	}
	return lines
}

// tcpDial connects to the collector's unix socket where it names one, and
// otherwise to address over UDP or TCP, held to the target policy.
func tcpDial(ctx context.Context, address tcpAddress, unixSocket string, udp bool) (net.Conn, error) {
	dialer := &net.Dialer{}
	if unixSocket != "" {
		// The operator's socket, which no target policy holds to an
		// address: the target's name was checked as written. A socket no
		// server listens on yet is retried as a TCP connection is.
		conn, err := fetch.RetriedDial(fetch.SocketDial(dialer.DialContext))(ctx, "unix", unixSocket)
		if err != nil {
			return nil, fetch.NetFailure(ctx, fmt.Errorf("connecting to request.unix_socket: %w", err))
		}
		return conn, nil
	}
	network := "tcp"
	if udp {
		network, dialer = "udp", fetch.UDPDialer()
	}
	conn, err := fetch.PolicyDialer(fetch.SocketDial(dialer.DialContext))(ctx, network, address.hostPort)
	if err != nil && !errors.Is(err, fetch.ErrTargetRefused) {
		return nil, fetch.NetFailure(ctx, fmt.Errorf("connecting to %s: %w", address.hostPort, err))
	}
	return conn, err
}

// tcpExchange connects, speaks TLS when cfg is set (from the start, or after
// the greeting with request.starttls), reads the greeting when the
// collector expects one, writes send and reads the answer. It reports how
// reading stopped and how long each step took.
func tcpExchange(ctx context.Context, address tcpAddress, cfg *tls.Config, send string, steps []tcpStepRendered, c *model.Collector) (*tcpExchanged, error) {
	r := tcpRequest(c)
	x := &tcpExchanged{secure: cfg != nil, starttls: c.Request.StartTLS}
	began := time.Now()
	dialed := began
	handshake := func(ctx context.Context, raw net.Conn) (net.Conn, error) {
		began := time.Now()
		tlsConn := tls.Client(raw, cfg)
		if err := fetch.ConnTimingOf(ctx).Handshake("tls", func() error { return tlsConn.HandshakeContext(ctx) }); err != nil {
			return nil, fetch.NetFailure(ctx, fmt.Errorf("TLS handshake with %s: %w", address.hostPort, err))
		}
		x.handshake, x.version = time.Since(began), tlsConn.ConnectionState().Version
		return tlsConn, nil
	}
	// Connecting, and the TLS handshake made at once, are retried under
	// request.retry (fetch.ConnectRetried).
	var raw net.Conn
	conn, err := fetch.ConnectRetried(ctx, func(attempt context.Context) (net.Conn, error) {
		// The connect time is the connection's that was made, not the
		// attempts' and waits' before it.
		attemptBegan := time.Now()
		dialedConn, err := tcpDial(attempt, address, c.Request.UnixSocket, r.UDP)
		if err != nil {
			return nil, err
		}
		x.connect = time.Since(attemptBegan)
		if cfg == nil || c.Request.StartTLS != "" {
			raw = dialedConn
			return dialedConn, nil
		}
		secured, err := handshake(attempt, dialedConn)
		if err != nil {
			_ = dialedConn.Close()
			return nil, err
		}
		raw = dialedConn
		return secured, nil
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	// The write and every read end at the scrape's deadline, or as soon as
	// it is cancelled. The connection dialed, not conn, which may become the
	// TLS connection below while the deadline's func may be running: setting
	// the dialed connection's deadline ends the TLS connection's reads and
	// writes too.
	defer fetch.BindDeadline(ctx, raw)()
	// Reads go through one buffer, so what a server wrote after its
	// greeting in the same packet is the start of the answer.
	reader := bufio.NewReader(conn)
	limit := fetch.ResponseLimit(c)
	// A document holds the greeting and the answer both, so with
	// request.document the answer gets what the greeting left of the limit.
	var shared int64
	// upgrade asks the server for TLS after its greeting, as starttls
	// says, and makes the handshake. Nothing but the protocol's request
	// for TLS is written before the handshake: send, which a probe's
	// values fill, goes over TLS alone. A failed handshake returns what
	// was said before it, for the debug report.
	upgrade := func(greeting []byte) (*tcpExchanged, error) {
		if err := fetch.StartTLSGreeted(c.Request.StartTLS, address.hostPort, greeting); err != nil {
			return nil, err
		}
		began := time.Now()
		var err error
		if x.steps, err = fetch.StartTLS(ctx, conn, reader, c.Request.StartTLS, address.hostPort, raw.LocalAddr(), limit, tcpLimitKeys); err != nil {
			return nil, err
		}
		x.upgrade = time.Since(began)
		secured, err := handshake(ctx, raw)
		if err != nil {
			return x, err
		}
		conn = secured
		reader = bufio.NewReader(conn)
		return nil, nil
	}
	if r.Greeting != "" || c.Request.StartTLS != "" {
		began = time.Now()
		before, greeting, err := tcpReadGreeting(ctx, reader, address, limit, c)
		if err != nil {
			return nil, err
		}
		x.greet, x.before, x.greeting = time.Since(began), before, greeting
		if r.Greeting != "" {
			if err := matchTCPGreeting(r.Greeting, address, greeting); err != nil {
				fetch.CountType(ctx, "greeting_mismatches_total", "", 1)
				return nil, err
			}
			x.matched = true
		}
		if c.Request.StartTLS != "" {
			if said, err := upgrade(greeting); err != nil {
				return said, err
			}
		}
		if send == "" && len(steps) == 0 {
			x.body, x.total = greeting, time.Since(dialed)
			return x, nil
		}
		if r.Document {
			shared = int64(len(greeting))
		}
	}
	if len(steps) > 0 {
		began = time.Now()
		if err := tcpConverse(ctx, conn, reader, address, steps, limit, shared, x); err != nil {
			return nil, err
		}
		x.answer, x.answered, x.total = time.Since(began), true, time.Since(dialed)
		return x, nil
	}
	began = time.Now()
	if send != "" {
		if _, err := io.WriteString(conn, send); err != nil {
			return nil, fetch.NetFailure(ctx, fmt.Errorf("sending %s to %s: %w", tcpSendKey(r), address.hostPort, err))
		}
	}
	switch {
	case r.UDP:
		x.body, x.how, err = udpRead(ctx, conn, address, limit)
	case r.AnswerBytes > 0:
		x.body, x.how, err = tcpReadBytes(ctx, reader, address, r.AnswerBytes, limit, shared)
	default:
		x.body, x.how, err = tcpRead(ctx, reader, address, []byte(r.Terminator), limit, shared)
	}
	if err != nil {
		return nil, err
	}
	x.answer, x.answered, x.total = time.Since(began), true, time.Since(dialed)
	return x, nil
}

// matchTCPGreeting holds a greeting to request.greeting, a pattern.
func matchTCPGreeting(want string, address tcpAddress, greeting []byte) error {
	pattern, err := tcpGreetingPattern(want)
	if err != nil {
		return fmt.Errorf("request.greeting %q: %w", want, err)
	}
	if !pattern.Match(greeting) {
		return model.Errorf("the greeting of %s, %s, does not match request.greeting %q", address.hostPort, model.Quoted(greeting), want)
	}
	return nil
}

// tcpReadGreeting reads the greeting (ReadStartTLSGreeting). Its failures
// name the key that expects it: request.greeting, or else request.starttls.
// With starttls: ftp, the 120 replies an FTP server may send before its 220
// are returned in before. The greeting is the 220: request.greeting is
// matched against it, and the answer and the document hold it.
func tcpReadGreeting(ctx context.Context, reader *bufio.Reader, address tcpAddress, limit int64, c *model.Collector) (before, greeting []byte, err error) {
	key := "request.greeting"
	if tcpRequest(c).Greeting == "" {
		key = "request.starttls"
	}
	return fetch.ReadStartTLSGreeting(ctx, reader, c.Request.StartTLS, address.hostPort, limit, tcpLimitKeys, key)
}

// tcpLimitKeys are the keys that set a tcp collector's response limit.
const tcpLimitKeys = "request.max_response_bytes or limits.max_response_bytes"

// tcpRead reads the answer from conn until it ends with terminator, or,
// without one, until the server closes the connection. It holds the answer
// to limit as it arrives, counting against limit also the shared bytes of
// the greeting that a document holds beside it.
func tcpRead(ctx context.Context, conn io.Reader, address tcpAddress, terminator []byte, limit, shared int64) ([]byte, string, error) {
	var body []byte
	chunk := make([]byte, 32<<10)
	for {
		n, err := conn.Read(chunk)
		if n > 0 {
			if shared+int64(len(body))+int64(n) > limit {
				if shared > 0 {
					return nil, "", model.MarkError(model.Errorf("the greeting and the answer of %s are larger together than the response limit of %d bytes, which the JSON document of request.document is held to; raise request.max_response_bytes or limits.max_response_bytes", address.hostPort, model.Size(limit)), model.ErrLimitExceeded)
				}
				return nil, "", model.MarkError(model.Errorf("the answer of %s is larger than the response limit of %d bytes; raise request.max_response_bytes or limits.max_response_bytes", address.hostPort, model.Size(limit)), model.ErrLimitExceeded)
			}
			body = append(body, chunk[:n]...)
			if len(terminator) > 0 && bytes.HasSuffix(body, terminator) {
				return body, "the answer ended with the terminator " + strconv.Quote(string(terminator)), nil
			}
		}
		switch {
		case err == nil:
			continue
		case errors.Is(err, io.EOF) && len(terminator) == 0:
			return body, "the server closed the connection", nil
		case errors.Is(err, io.EOF):
			fetch.CountType(ctx, "closed_before_answer_total", "", 1)
			return nil, "", fmt.Errorf("the server closed the connection after %d bytes, and the answer does not end with request.terminator %q", len(body), terminator)
		case len(terminator) > 0:
			return nil, "", fetch.NetFailure(ctx, fmt.Errorf("reading from %s: no answer ending with request.terminator %q came, %d bytes read: %w", address.hostPort, terminator, len(body), err))
		}
		return nil, "", fetch.NetFailure(ctx, fmt.Errorf("reading from %s: the server kept the connection open, %d bytes read; without request.terminator the answer ends when the server closes it: %w", address.hostPort, len(body), err))
	}
}

// tcpEndKey is the key that says where the answer ends, for a refusal.
func tcpEndKey(r TCPConfig) string {
	if r.AnswerBytes > 0 {
		return "answer_bytes"
	}
	return "terminator"
}

// tcpSendKey is the key of what a scrape sends, for its errors.
func tcpSendKey(r TCPConfig) string {
	if r.SendHex != "" {
		return "request.send_hex"
	}
	return "request.send"
}

// udpRead reads the answer to a datagram: the first datagram that comes
// back, held to limit. It reads one byte more than limit to tell a datagram
// past the limit from one that fills it, since bytes beyond what the read
// holds are dropped. A port with no listening server answers with ICMP port
// unreachable, which the connected socket's read reports as connection
// refused. That fails the scrape at once rather than at the deadline.
func udpRead(ctx context.Context, conn net.Conn, address tcpAddress, limit int64) ([]byte, string, error) {
	buf := make([]byte, min(limit, 64<<10)+1)
	n, err := conn.Read(buf)
	if err != nil {
		return nil, "", fetch.NetFailure(ctx, fmt.Errorf("reading from %s: no datagram came back: %w", address.hostPort, err))
	}
	if int64(n) > limit {
		return nil, "", model.MarkError(model.Errorf("the answer of %s is larger than the response limit of %d bytes; raise request.max_response_bytes or limits.max_response_bytes", address.hostPort, model.Size(limit)), model.ErrLimitExceeded)
	}
	return buf[:n], "the answer is the first datagram that came back", nil
}

// tcpReadBytes reads the answer up to request.answer_bytes, the length of a
// binary protocol's answer, and no further. A server that keeps the
// connection open has said everything once that many bytes have come. A
// server that closes the connection sooner fails the scrape, because the
// answer is short.
func tcpReadBytes(ctx context.Context, reader io.Reader, address tcpAddress, want int, limit, shared int64) ([]byte, string, error) {
	if shared+int64(want) > limit {
		return nil, "", model.MarkError(model.Errorf("request.answer_bytes is %d, and the answer of %s would be larger than the response limit of %d bytes; raise request.max_response_bytes or limits.max_response_bytes", want, address.hostPort, model.Size(limit)), model.ErrLimitExceeded)
	}
	body := make([]byte, want)
	n, err := io.ReadFull(reader, body)
	switch {
	case err == nil:
		return body, fmt.Sprintf("the answer was the %d bytes of request.answer_bytes", want), nil
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		fetch.CountType(ctx, "closed_before_answer_total", "", 1)
		return nil, "", fmt.Errorf("the server closed the connection after %d bytes, and request.answer_bytes is %d", n, want)
	}
	return nil, "", fetch.NetFailure(ctx, fmt.Errorf("reading from %s: %d of the %d bytes of request.answer_bytes came: %w", address.hostPort, n, want, err))
}

// checkTCPFiles reads the tls block's files as a scrape reads them, the
// collector's or those of a static target's own block, for --dry-run.
// Loading the configuration reads none of them, since a file may be mounted
// after the exporter starts.
func checkTCPFiles(c *model.Collector, t *model.StaticTarget) []string {
	return fetch.AccountFileWarnings(c, t)
}

// lineValueRule is why a placeholder's value in a tcp collector's send is
// held to lineValue (LineValueRefused).
const lineValueRule = "a value written into request.send may hold only letters, digits and . _ - : / @ + = , %, since the server reads send as commands, and a blank, a ';', a quote or a line break could make the value an argument or a command of its own"

// tcpTemplates is a tcp collector's send, the line written to its server.
func tcpTemplates(c *model.Collector, _ fetch.RequestOverrides) []fetch.TemplateField {
	var out []fetch.TemplateField
	if send := tcpRequest(c).Send; fetch.HasPathParams(send) {
		out = append(out, fetch.TemplateField{Where: "request.send", Text: send, Kind: "line"})
	}
	for i, step := range tcpRequest(c).Steps {
		if fetch.HasPathParams(step.Send) {
			out = append(out, fetch.TemplateField{Where: fmt.Sprintf("request.steps[%d].send", i), Text: step.Send, Kind: "line"})
		}
	}
	return out
}

// escapeLineValue refuses a value lineValue does not take.
func escapeLineValue(where, name, value string) (string, error) {
	if character, refused := fetch.LineValueRefused(value); refused {
		return "", fmt.Errorf("%s: the value of %s holds %s; %s", where, name, character, lineValueRule)
	}
	return value, nil
}

// refuseEmptySend refuses a send that its placeholders' values leave empty,
// as {{param_cmd:}} does when the probe gives no param_cmd. Writing nothing
// would turn the scrape into a read of what the server says first. A server
// that waits for a command would end that read only at the deadline, while
// the collector's method, its terminator and its debug report say it sends.
// The probe is refused, naming the parameters, like one missing a value.
func refuseEmptySend(where string, placeholders []fetch.PathPlaceholder, rendered string) error {
	if rendered != "" {
		return nil
	}
	names := make([]string, 0, len(placeholders))
	for _, p := range placeholders {
		if !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
		}
	}
	return fmt.Errorf("%s is empty once %s is filled in, with no value from the probe and an empty default; a tcp collector with send writes it, so give %s a value, or its placeholder a default that is not empty", where, strings.Join(names, ", "), names[0])
}

// tcpKeyRules is what the configuration schema says of a tcp collector's
// own keys.
func tcpKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"connect_only":    {"description": "tcp: true makes the scrape a check that the port takes a connection: it dials the target, makes the TLS handshake when a tls block is set, and closes, writing and reading nothing. The answer is a JSON document: open, true or false, and when false the reason (refused, timeout, unreachable, reset, tls or error) and error; when the connection was made, address, the address reached, connect_seconds, and with tls tls_seconds and tls_version; and duration_seconds. A port that is not open is an answer, not a failed scrape. Not with send, send_hex, steps, greeting, terminator, answer_bytes, starttls, udp or unix_socket. See docs/TCP.md#checking-that-a-port-is-open."},
		"connect_timeout": {"not": fetch.SchemaLeastDuration(tcpMinConnectTimeout, true), "description": "tcp: with connect_only, how long the connection and its TLS handshake may take before the port counts as not open, reason timeout: at least 10ms, 5s when left out, and at most nine tenths of the time the scrape has left. Only with connect_only."},
		"ports":           {"minItems": 1, "maxItems": tcpMaxPorts, "uniqueItems": true, "items": map[string]any{"type": "integer", "minimum": 1, "maximum": 65535}, "description": "tcp: with connect_only, the ports of the target's host dialed at once, such as [22, 443, 5432], the target then being the host alone. The document has each port in ports, keyed by its number, as the document of one port is, open, whether every port was, and open_ports, how many were. At most 64, each once. See docs/TCP.md#several-ports-of-a-host."},
		"document":        {"description": "tcp: true hands the transforms a JSON document of the exchange in place of the raw answer: greeting and answer as text, starttls, the protocol, with starttls, connect_seconds, tls_seconds, greeting_seconds, starttls_seconds and answer_seconds for the steps taken, and duration_seconds, a step not taken left out. The decoder is then json, and the transform jq, yq or python. A greeting or an answer that is not UTF-8 fails the scrape, and a document past max_response_bytes fails it as a limit exceeded. See docs/TCP.md#the-exchange-as-a-document."},
		"greeting":        {"description": "tcp: a regular expression (Go's, RE2) the server's greeting must match, such as \"^220[ -]\" for SMTP or '^SSH-2\\.0-' for SSH: the greeting, its first line, or, after a line beginning with three digits and a '-', every line up to the one beginning with those digits and no '-', is read before send is written, and a greeting that does not match fails the scrape. Without send or send_hex the greeting is the answer, and neither terminator nor answer_bytes may be set. No placeholder; at most 64 KiB. See docs/TCP.md#services-that-speak-first."},
		"send":            {"description": "tcp: the text written once the connection is made, such as \"stats\\r\\n\" for memcached, written in double quotes so that \\r\\n is a carriage return and a line feed; nothing when left out, the answer then being what the server says first. May contain {{param_name}} placeholders, whose values, and defaults, may hold only letters, digits and . _ - : / @ + = , %, so a probe adds no command or argument; a send they leave empty is refused. At most 64 KiB. See docs/TCP.md."},
		"send_hex":        {"description": "tcp: the bytes written, as pairs of hexadecimal digits with blanks between them or none, such as \"00 01 00 00 00 06 01 03 00 00 00 02\", for a protocol whose requests are binary, as Modbus TCP's are; in place of send, and with no placeholder. At most 64 KiB. Read a binary answer with decoder.type binary. See docs/TCP.md#binary-protocols."},
		"answer_bytes":    {"minimum": 0, "description": "tcp: how many bytes the answer is: reading stops once that many have come, for a server that keeps the connection open after an answer of a known length, such as Modbus TCP's to a read, 9 bytes and two for each register read. Not with terminator, nor with udp. A connection closed sooner fails the scrape. See docs/TCP.md#binary-protocols."},
		"udp":             {"description": "tcp: true sends send, or send_hex, as one UDP datagram to host:port and takes the first datagram that comes back as the answer, for a service that answers over UDP, such as a game server's query or memcached's UDP port. Not with tls, starttls, greeting, terminator, answer_bytes or unix_socket. A port no server listens on fails the scrape at once. See docs/TCP.md#over-udp."},
		"steps":           {"maxItems": tcpMaxSteps, "description": "tcp: a conversation, in place of send, send_hex, terminator and answer_bytes: each step's send written, after the greeting and starttls when set, and its answer read until it matches the step's until, a regular expression, the last step's read until the server closes the connection when it has none. The answer is the steps' answers one after another; with document, steps holds each one's send, answer and seconds. At most 16 steps; not with udp. See docs/TCP.md#a-conversation."},
		"steps[]":         {"required": []string{"send"}},
		"steps[].send":    {"minLength": 1, "description": "The text written, as send is, such as \"EHLO exporter.example\\r\\n\": not empty, at most 64 KiB, with {{param_name}} placeholders as send takes them."},
		"steps[].until":   {"description": "A regular expression (Go's, RE2) the step's answer, as read so far, matches when it has all come, such as '(?m)^250 ' for an SMTP reply's last line: reading stops then. Required of every step but the last, whose answer, without it, ends when the server closes the connection. No placeholder; at most 64 KiB."},
		"terminator":      {"description": "tcp: what the answer ends with, such as \"END\\r\\n\": reading stops once it has come, and it stays in the body. Left out, reading stops when the server closes the connection. At most 64 KiB, and no placeholder. See docs/TCP.md#reading-the-answer."},
	}
}
