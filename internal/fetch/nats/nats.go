package nats

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The nats request type uses the client protocol to ask a NATS server
// whether it answers, how fast, and, with JetStream, the state of its
// streams and consumers. So a server whose monitoring port is closed can
// still be watched by a client allowed to connect. Its target is the
// server: host or host:port (port 4222), or tls://host for a connection
// that must use TLS, as host alone is when the collector has a tls block.
//
//	request:
//	  type: nats
//	  jetstream: true
//	  streams: [ORDERS]
//	  consumers: [ORDERS/billing]
//
// A scrape connects, or with keep_connection uses the connection of an
// earlier one (fetch/keptconns.go), and reads the server's INFO. It switches the
// connection to TLS when the server requires it or the target
// asks for it, logs in with CONNECT, and times a PING until its PONG. With
// jetstream it asks for the account's JetStream state and for each named
// stream and consumer, using JetStream API requests that read and change
// nothing. The answer is one JSON document: the server's INFO, the round
// trip, and the JetStream answers. A stream or consumer the server does not
// have is not a failure. Its entry says found: false, and a rule decides.
//
// The account logs in with a user and a password or with a token. NKeys,
// credentials files and account JWTs are not supported.

// NATSConfig is a nats collector's own request keys.
type NATSConfig struct {
	// JetStream asks the account's JetStream state.
	JetStream bool `yaml:"jetstream"`
	// Streams are the streams asked about, by name, and Consumers the
	// consumers, each as stream/consumer.
	Streams   []string `yaml:"streams"`
	Consumers []string `yaml:"consumers"`
}

// natsRequest is a nats collector's own keys.
func natsRequest(c *model.Collector) NATSConfig {
	own, _ := c.Request.Own.(NATSConfig)
	return own
}

const (
	natsMethod  = "PING"
	natsTimeout = 30 * time.Second
	// natsMaxNames bounds request.streams and request.consumers, and
	// natsMaxLine the bytes of a line of the protocol, an INFO among them.
	natsMaxNames = 100
	natsMaxLine  = 1 << 20
)

// natsPorts gives each scheme of a target its port.
var natsPorts = map[string]int{"": 4222, "nats": 4222, "tls": 4222}

// natsName is the name of a stream or of a consumer, which a subject of
// the JetStream API holds as one token.
var natsName = regexp.MustCompile(`^[^\s.*>/\\\x00-\x1f\x7f]{1,255}$`)

func init() {
	fetch.RegisterRequestType(natsConns.Register(&fetch.RequestType{
		Name:              fetch.RequestTypeNATS,
		Counters:          []fetch.TypeCounter{{Suffix: "jetstream_requests_total", Help: "Requests this collector sent to the JetStream API, of the account, its streams and its consumers."}},
		Fields:            []string{"retry", "username", "password_file", "bearer_token_file", "tls", "max_response_bytes", "allowed_targets", "denied_targets", "keep_connection", "idle_timeout", "connections"},
		Config:            NATSConfig{},
		KeyRules:          natsKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "connections"},
		Requester:         natsRequester{},
		JSONAnswer:        true,
		TargetHint:        func(*model.Collector) (string, string) { return "NATS server", "host, host:4222 or tls://host" },
		AnswerHint:        "Paste the answer as the JSON document the exporter makes of it, as the Response of a run shows it",
		UnusedParams:      fetch.UnusedParamsInLabels,
		Stage:             "nats",
		CheckFiles: func(c *model.Collector, t *model.StaticTarget) []string {
			if t != nil {
				return nil
			}
			return fetch.BrokerFileWarnings(c, c.Request.TLS != (model.TLSConfig{}))
		},
		Families: []string{"http_exporter_nats_connections", "http_exporter_nats_connects_total", "http_exporter_nats_limit_waits_total", "http_exporter_nats_limit_failures_total"},
	}))
}

// natsRequester is the nats request type's Requester.
type natsRequester struct{ fetch.BrokerTarget[natsTarget] }

// natsTarget is how the targets of the type are written.
type natsTarget struct{}

// Syntax is the two schemes of a target and their ports.
func (natsTarget) Syntax() fetch.BrokerSyntax {
	return fetch.BrokerSyntax{Type: "nats", TLS: "tls", Ports: natsPorts}
}

// Validate checks a nats collector's request: streams and consumers that
// are names, which need jetstream, and one way of logging in.
func (natsRequester) Validate(c *model.Collector) error {
	r := natsRequest(c)
	switch {
	case len(r.Streams) > natsMaxNames || len(r.Consumers) > natsMaxNames:
		return fmt.Errorf("collector %q request.streams or request.consumers names more than %d; a scrape asks about at most that many of each", c.Name, natsMaxNames)
	case (len(r.Streams) > 0 || len(r.Consumers) > 0) && !r.JetStream:
		return fmt.Errorf("collector %q sets request.streams or request.consumers without request.jetstream; streams and consumers are JetStream's, so set jetstream: true", c.Name)
	case c.Request.BearerTokenFile != "" && (c.Request.Username != "" || c.Request.PasswordFile != ""):
		return fmt.Errorf("collector %q sets request.bearer_token_file beside request.username or password_file; a NATS client logs in with a token or with a user and a password", c.Name)
	case fetch.HasPathParams(c.Request.BearerTokenFile):
		return fmt.Errorf("collector %q request.bearer_token_file has a placeholder; the token is the configuration's", c.Name)
	}
	seen := map[string]bool{}
	for i, stream := range r.Streams {
		switch {
		case !natsName.MatchString(stream):
			return fmt.Errorf("collector %q request.streams[%d] %q is no name of a stream; one has no blank, dot, *, > or slash", c.Name, i, stream)
		case seen[stream]:
			return fmt.Errorf("collector %q request.streams names %q twice", c.Name, stream)
		}
		seen[stream] = true
	}
	seen = map[string]bool{}
	for i, consumer := range r.Consumers {
		stream, name, found := strings.Cut(consumer, "/")
		switch {
		case !found || !natsName.MatchString(stream) || !natsName.MatchString(name):
			return fmt.Errorf("collector %q request.consumers[%d] %q is not written stream/consumer, each a name without a blank, dot, *, > or slash", c.Name, i, consumer)
		case seen[consumer]:
			return fmt.Errorf("collector %q request.consumers names %q twice", c.Name, consumer)
		}
		seen[consumer] = true
	}
	if err := fetch.CheckKeepConnection(c); err != nil {
		return err
	}
	return fetch.CheckBrokerAccount(c)
}

// natsKeyRules is what the configuration schema says of a nats collector's
// own keys.
func natsKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"jetstream":   {"description": "nats: ask the account's JetStream state, its streams, consumers and storage, with the JetStream API; false when left out. Required for streams and consumers."},
		"streams":     {"maxItems": natsMaxNames, "description": "nats: the streams asked about, by name, at most 100: each one's messages, bytes, sequences and consumers."},
		"streams[]":   {"pattern": `^[^\s.*>/\\\x00-\x1f\x7f]{1,255}$`},
		"consumers":   {"maxItems": natsMaxNames, "description": "nats: the consumers asked about, each written stream/consumer, at most 100: each one's pending, unacknowledged and redelivered messages."},
		"consumers[]": {"pattern": `^[^\s.*>/\\\x00-\x1f\x7f]{1,255}/[^\s.*>/\\\x00-\x1f\x7f]{1,255}$`},
	}
}

// Fetch performs one request of a nats collector.
func (natsRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	return fetchNATS(ctx, target, c, overrides)
}

// Method is the http_method label of a nats request: what a scrape times.
func (natsRequester) Method(*model.Collector, fetch.RequestOverrides) string { return natsMethod }

// natsAnswer is what the JetStream API answered about one thing: Found is
// false of one the server does not have, Error says what else it refused
// with, and Info is its answer otherwise, as the API writes it.
type natsAnswer struct {
	Stream string          `json:"stream,omitempty"`
	Name   string          `json:"name"`
	Found  bool            `json:"found"`
	Error  string          `json:"error"`
	Info   json.RawMessage `json:"info"`
}

// natsDocument is a server's answer as the transforms read it.
type natsDocument struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// Address is the address the connection was made to, host:port.
	Address string `json:"address"`
	TLS     bool   `json:"tls"`
	// Info is the server's INFO, as it sent it, without its nonce.
	Info map[string]any `json:"info"`
	// ConnectSeconds is how long it took to connect and log in, and
	// RTTSeconds a PING's round trip after it.
	ConnectSeconds float64 `json:"connect_seconds"`
	RTTSeconds     float64 `json:"rtt_seconds"`
	// JetStream is the account's JetStream state as the API answers it,
	// null when it was not asked for or the account has none, which
	// JetStreamError then says.
	JetStream       json.RawMessage `json:"jetstream"`
	JetStreamError  string          `json:"jetstream_error"`
	Streams         []natsAnswer    `json:"streams"`
	Consumers       []natsAnswer    `json:"consumers"`
	DurationSeconds float64         `json:"duration_seconds"`
}

// fetchNATS asks a server what a scrape asks and answers as JSON.
func fetchNATS(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, err := natsTarget{}.Syntax().Parse(c, target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, natsTimeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "nats", address.HostPort); err != nil {
		return nil, err
	}
	password, err := fetch.NetPassword(c)
	if err != nil {
		return nil, err
	}
	token, err := fetch.NetToken(c)
	if err != nil {
		return nil, err
	}
	var doc natsDocument
	err = natsConns.UseTraced(ctx, natsConns.Key(c, address), fetch.KeptLogin(c, password, token), func() fetch.TracedAt {
		return fetch.TraceRequestAt(ctx, natsMethod, address.URL(), nil, "", false)
	}, func(ctx context.Context) (*natsConn, *fetch.Kept, error) {
		conn, err := natsConnect(ctx, c, address, password, token)
		if err != nil {
			return nil, nil, err
		}
		return conn, &fetch.Kept{Net: conn.NetConn, Unasked: conn.unasked}, nil
	}, func(conn *natsConn, _ bool) (string, error) {
		conn.ctx, conn.limit = ctx, fetch.ResponseLimit(c)
		doc = natsDocument{}
		if err := natsAsk(conn, natsRequest(c), &doc); err != nil {
			return "", err
		}
		return fmt.Sprintf("PONG after %s", time.Duration(doc.RTTSeconds*float64(time.Second)).Round(time.Microsecond)), nil
	})
	if err != nil {
		return nil, err
	}
	_, port, _ := net.SplitHostPort(address.HostPort)
	doc.Host = address.Host
	doc.Port, _ = strconv.Atoi(port)
	doc.DurationSeconds = time.Since(start).Seconds()
	return fetch.AnswerJSON(doc, target, c, start)
}

// natsConn is a connection of a scrape, read line by line.
type natsConn struct {
	*fetch.NetConn
	ctx     context.Context
	address fetch.NetAddress
	limit   int64
	// tls says the connection is TLS, and connected how long it took to
	// connect and log in.
	tls       bool
	connected time.Duration
	// info is the server's INFO, without its nonce. The server sends another
	// when what it says of itself changes, as when it is about to stop; info
	// is then another map, never the same one changed, since a document may
	// hold the one before.
	info map[string]any
	// keep says later scrapes use the connection, and so a later INFO.
	keep bool
	// inbox is the subject the JetStream answers come to, "" before they are
	// subscribed to, and asked how many requests were sent.
	inbox string
	asked int
}

// natsConns are the connections kept between scrapes.
var natsConns = fetch.NewKeptConns[*natsConn](fetch.RequestTypeNATS, nil)

// errNATSProtocol marks an answer that is not the NATS client protocol.
var errNATSProtocol = errors.New("not the NATS protocol")

// fail is the failure of a read or a write.
func (c *natsConn) fail(doing string, err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%s closed the connection while %s", c.address.HostPort, doing)
	}
	return fetch.NetFailure(c.ctx, fmt.Errorf("%s %s: %w", doing, c.address.HostPort, err))
}

// write sends text.
func (c *natsConn) write(text string) error {
	if _, err := io.WriteString(c.Conn, text); err != nil {
		return c.fail("writing to", err)
	}
	return nil
}

// line reads one line of the protocol, without its end.
func (c *natsConn) line() (string, error) {
	var line []byte
	for {
		part, err := c.Reader.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > natsMaxLine {
			return "", fmt.Errorf("%s sent a line longer than %d bytes, which is %w", c.address.HostPort, natsMaxLine, errNATSProtocol)
		}
		if err == nil {
			return strings.TrimRight(string(line), "\r\n"), nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return "", c.fail("reading from", err)
		}
	}
}

// message is a message the server delivered: its payload, and the status
// its headers begin with, 0 when it has none.
type natsMessage struct {
	status  int
	payload []byte
}

// next reads what the server sends until one of want, verbs in upper case,
// arrives. It answers the server's PINGs and skips its +OK and INFO. An -ERR
// fails the scrape with its text. It returns the line that arrived and, for
// a message, the message.
func (c *natsConn) next(want ...string) (string, *natsMessage, error) {
	for {
		line, err := c.line()
		if err != nil {
			return "", nil, err
		}
		verb, rest, _ := strings.Cut(line, " ")
		verb = strings.ToUpper(verb)
		switch verb {
		case "PING":
			if err := c.write("PONG\r\n"); err != nil {
				return "", nil, err
			}
			continue
		case "+OK", "INFO":
			if !slices.Contains(want, verb) {
				if verb == "INFO" && c.keep {
					c.said(rest)
				}
				continue
			}
		case "-ERR":
			return "", nil, fmt.Errorf("%s refused: %s", c.address.HostPort, fetch.BrokerSaid(strings.Trim(rest, "' ")))
		}
		if !slices.Contains(want, verb) {
			return "", nil, fmt.Errorf("%s sent %s where %s was expected, which is %w", c.address.HostPort, strconv.Quote(model.CutTo(line, 80, false)), strings.Join(want, " or "), errNATSProtocol)
		}
		if verb != "MSG" && verb != "HMSG" {
			return line, nil, nil
		}
		// MSG subject sid [reply] bytes; HMSG subject sid [reply] header
		// bytes, total bytes.
		fields := strings.Fields(rest)
		sizes := 1
		if verb == "HMSG" {
			sizes = 2
		}
		if len(fields) < 2+sizes {
			return "", nil, fmt.Errorf("%s sent a %s that does not parse, which is %w", c.address.HostPort, verb, errNATSProtocol)
		}
		total, err := strconv.Atoi(fields[len(fields)-1])
		header := 0
		if err == nil && verb == "HMSG" {
			header, err = strconv.Atoi(fields[len(fields)-2])
		}
		if err != nil || total < 0 || header < 0 || header > total {
			return "", nil, fmt.Errorf("%s sent a %s that does not parse, which is %w", c.address.HostPort, verb, errNATSProtocol)
		}
		if int64(total) > c.limit {
			return "", nil, model.MarkError(model.Errorf("an answer of %s is %d bytes, larger than the response limit of %d bytes; raise request.max_response_bytes or limits.max_response_bytes", c.address.HostPort, model.Size(int64(total)), model.Size(c.limit)), model.ErrLimitExceeded)
		}
		data := make([]byte, total+2)
		if _, err := io.ReadFull(c.Reader, data); err != nil {
			return "", nil, c.fail("reading from", err)
		}
		message := &natsMessage{payload: data[header:total]}
		if header > 0 {
			// NATS/1.0 503 is no responders: nothing answers the subject.
			first, _, _ := strings.Cut(string(data[:header]), "\r\n")
			if parts := strings.Fields(first); len(parts) > 1 {
				message.status, _ = strconv.Atoi(parts[1])
			}
		}
		return line, message, nil
	}
}

// said takes the server's INFO, and reports whether it is one.
func (c *natsConn) said(written string) bool {
	var info map[string]any
	if err := json.Unmarshal([]byte(written), &info); err != nil || info == nil {
		return false
	}
	delete(info, "nonce")
	// What a later INFO leaves out has not changed.
	if c.info != nil {
		merged := maps.Clone(c.info)
		maps.Copy(merged, info)
		info = merged
	}
	c.info = info
	return true
}

// unasked reads a line the server sent while no scrape used the connection:
// its PING, which is answered, or its INFO. Any other, as the -ERR before it
// closes the connection, ends it.
func (c *natsConn) unasked() error {
	line, err := c.line()
	if err != nil {
		return err
	}
	verb, rest, _ := strings.Cut(line, " ")
	switch strings.ToUpper(verb) {
	case "PING":
		return c.write("PONG\r\n")
	case "INFO":
		if c.said(rest) {
			return nil
		}
	case "+OK":
		return nil
	}
	return fmt.Errorf("%s said %s", c.address.HostPort, fetch.BrokerSaid(line))
}

// natsConnect connects and logs in.
func natsConnect(ctx context.Context, c *model.Collector, address fetch.NetAddress, password, token string) (*natsConn, error) {
	start := time.Now()
	plain, err := fetch.NetDial(ctx, address, nil)
	if err != nil {
		return nil, err
	}
	conn := &natsConn{NetConn: plain, ctx: ctx, address: address, limit: fetch.ResponseLimit(c), keep: c.Request.KeepConnection}
	if err := conn.login(c, password, token); err != nil {
		conn.End()
		return nil, err
	}
	conn.connected = time.Since(start)
	return conn, nil
}

// login reads the server's INFO, begins TLS and logs in.
func (conn *natsConn) login(c *model.Collector, password, token string) error {
	ctx, address := conn.ctx, conn.address
	line, _, err := conn.next("INFO")
	if err != nil {
		if errors.Is(err, errNATSProtocol) {
			err = fmt.Errorf("%s does not speak the NATS protocol: it did not begin with INFO", address.HostPort)
		}
		return err
	}
	_, written, _ := strings.Cut(line, " ")
	if !conn.said(written) {
		return fmt.Errorf("%s sent an INFO that is not JSON, which is %w", address.HostPort, errNATSProtocol)
	}
	required, _ := conn.info["tls_required"].(bool)
	available, _ := conn.info["tls_available"].(bool)
	secure := address.Scheme == "tls" || required
	switch {
	case address.Scheme == "tls" && !required && !available:
		return fmt.Errorf("%s offers no TLS, which the target, with tls://, or request.tls asks for", address.HostPort)
	case secure:
		tlsSettings, err := fetch.BrokerTLSConfig(c)
		if err != nil {
			return err
		}
		if err := conn.Secure(ctx, tlsSettings, address.Host, address.HostPort); err != nil {
			return err
		}
		conn.tls = true
	}
	// A credential goes over TLS, or to a server the operator chose to
	// reach in plaintext by naming no TLS: the protocol sends it as text.
	connect := map[string]any{"verbose": false, "pedantic": false, "tls_required": secure, "name": "prometheus-universal-exporter", "lang": "go", "version": "1", "protocol": 1, "headers": true, "no_responders": true}
	switch {
	case token != "":
		connect["auth_token"] = token
	case c.Request.Username != "":
		connect["user"], connect["pass"] = c.Request.Username, password
	}
	options, err := json.Marshal(connect)
	if err != nil {
		return err
	}
	if err := conn.write("CONNECT " + string(options) + "\r\nPING\r\n"); err != nil {
		return err
	}
	if _, _, err := conn.next("PONG"); err != nil {
		return natsLoginFailure(address, err)
	}
	return nil
}

// natsAsk times a PING and asks JetStream what the collector asks of it,
// into doc.
func natsAsk(conn *natsConn, r NATSConfig, doc *natsDocument) error {
	doc.Address, doc.TLS, doc.ConnectSeconds = conn.RemoteAddr().String(), conn.tls, conn.connected.Seconds()
	doc.Info = conn.info
	pinged := time.Now()
	if err := conn.write("PING\r\n"); err != nil {
		return err
	}
	if _, _, err := conn.next("PONG"); err != nil {
		return err
	}
	doc.RTTSeconds = time.Since(pinged).Seconds()
	doc.Streams, doc.Consumers = []natsAnswer{}, []natsAnswer{}
	if !r.JetStream {
		return nil
	}
	return natsJetStream(conn, r, doc)
}

// natsJetStream asks the JetStream API, through conn, about the account,
// and then about each stream and consumer of r, into doc. A request JetStream
// refuses is in doc; only a failure of the connection is returned.
func natsJetStream(conn *natsConn, r NATSConfig, doc *natsDocument) error {
	if conn.inbox == "" {
		inbox := make([]byte, 12)
		_, _ = rand.Read(inbox)
		conn.inbox = "_INBOX." + hex.EncodeToString(inbox)
		if err := conn.write("SUB " + conn.inbox + ".* 1\r\n"); err != nil {
			return err
		}
	}
	ask := func(subject string) (json.RawMessage, string, bool, error) {
		conn.asked++
		fetch.CountType(conn.ctx, "jetstream_requests_total", "", 1)
		if err := conn.write(fmt.Sprintf("PUB %s %s.%d 0\r\n\r\n", subject, conn.inbox, conn.asked)); err != nil {
			return nil, "", false, err
		}
		_, message, err := conn.next("MSG", "HMSG")
		if err != nil {
			return nil, "", false, err
		}
		if message.status == http.StatusServiceUnavailable {
			return nil, "nothing answers the JetStream API: JetStream is not enabled on this server, or not for this account", false, nil
		}
		var answer struct {
			Error *struct {
				Code        int    `json:"code"`
				Description string `json:"description"`
			} `json:"error"`
		}
		if err := json.Unmarshal(message.payload, &answer); err != nil {
			return nil, "", false, fmt.Errorf("%s answered %s with what is not JSON, which is %w", conn.address.HostPort, subject, errNATSProtocol)
		}
		if answer.Error != nil {
			return nil, fmt.Sprintf("%d %s", answer.Error.Code, fetch.BrokerSaid(answer.Error.Description)), answer.Error.Code == http.StatusNotFound, nil
		}
		return json.RawMessage(message.payload), "", false, nil
	}
	account, refused, _, err := ask("$JS.API.INFO")
	if err != nil {
		return err
	}
	doc.JetStream, doc.JetStreamError = account, refused
	if account == nil {
		return nil
	}
	for _, stream := range r.Streams {
		info, refused, missing, err := ask("$JS.API.STREAM.INFO." + stream)
		if err != nil {
			return err
		}
		answer := natsAnswer{Name: stream, Found: info != nil, Info: info}
		if !missing {
			answer.Error = refused
		}
		doc.Streams = append(doc.Streams, answer)
	}
	for _, consumer := range r.Consumers {
		stream, name, _ := strings.Cut(consumer, "/")
		info, refused, missing, err := ask("$JS.API.CONSUMER.INFO." + stream + "." + name)
		if err != nil {
			return err
		}
		answer := natsAnswer{Stream: stream, Name: name, Found: info != nil, Info: info}
		if !missing {
			answer.Error = refused
		}
		doc.Consumers = append(doc.Consumers, answer)
	}
	return nil
}

// natsLoginFailure words a login the server did not take.
func natsLoginFailure(address fetch.NetAddress, err error) error {
	if strings.Contains(err.Error(), "closed the connection") {
		return fmt.Errorf("%s closed the connection at the login, as a server does to an account it does not take", address.HostPort)
	}
	return err
}
