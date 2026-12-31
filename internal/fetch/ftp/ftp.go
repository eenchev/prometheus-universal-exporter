package ftp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/filesource"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The ftp request type reads one file from an FTP server, for systems that
// still drop their files there. It is the FTP counterpart of sshfile (over
// SFTP) and localfile (from the exporter's own disk).
//
//	request:
//	  type: ftp
//	  root: /exports                 # the directory the collector may read under
//	  path: "{{param_site}}/meters.csv"
//	  max_age: 15m                   # optional: refuse a file older than this
//	  username: exporter             # optional: anonymous when left out
//	  password_file: /etc/exporter/ftp-pass
//	  tls: {ca_file: /etc/exporter/ftp-ca.pem}
//
// A scrape logs in, asks for binary transfer, the file's size and its
// modification time, opens a passive data connection, retrieves the file
// with RETR and quits. It uses one control connection and one data
// connection, both its own. The file goes to the decoder named by its
// extension, as for a local file.
//
// The type only reads: the code has no command that stores, renames or
// deletes. The data connection is always passive, made by the exporter,
// and always to the server the control connection reached, whatever
// address the server's answer names.
//
// The target is one of:
//   - host, host:port or ftp://host:port (port 21), in plaintext;
//   - ftpes://host:port for explicit TLS, started with AUTH TLS (a target
//     without a scheme also uses this when the collector has a tls block);
//   - ftps://host:port (port 990) for TLS from the first byte.
//
// The type imports nothing outside the standard library.

const (
	// ftpTimeout bounds a scrape with no deadline of its own.
	ftpTimeout = 30 * time.Second
	// ftpReplyLimit is the most one reply may be.
	ftpReplyLimit = 64 << 10
	ftpNoFile     = "no file to read: set request.path, or give the probe a path parameter naming a file under request.root"
)

// ftpPorts are the schemes of an ftp target and their default ports.
var ftpPorts = map[string]int{"": 21, "ftp": 21, "ftpes": 21, "ftps": 990}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:              fetch.RequestTypeFTP,
		Counters:          []fetch.TypeCounter{{Suffix: "files_read_total", Help: "Files this collector downloaded whole."}, {Suffix: "bytes_read_total", Help: "Bytes of the files this collector downloaded."}},
		Fields:            []string{"retry", "root", "path", "max_age", "username", "password_file", "tls", "allowed_targets", "denied_targets"},
		RetriesConnecting: true,
		Overrides:         []string{"path", "timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "path", "timeout", "username", "password_file", "tls"},
		Requester:         ftpRequester{},
		FileExtensions:    true,
		Stage:             "ftp",
		TargetHint: func(*model.Collector) (string, string) {
			return "Server", "host, host:port, ftp://host:21 or ftpes://host:21"
		},
		AnswerHint: "Paste the file's content",
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, fmt.Sprintf("its request.path (%q) or its label values", c.Request.Path))
		},
		SchemaRule:         func() map[string]any { return map[string]any{"required": []any{"root"}} },
		CheckTargetRequest: func(_ *model.Collector, t *model.StaticTarget) error { return fetch.CheckNetTargetAccount(t) },
		CheckPath:          checkFTPPath,
		CheckFiles:         fetch.AccountFileWarnings,
	})
}

// ftpRequester is the ftp request type's Requester.
type ftpRequester struct{}

// Validate checks an ftp collector's request.
func (ftpRequester) Validate(x *model.Collector) error {
	if err := fetch.CheckNetAccount(x); err != nil {
		return err
	}
	if err := fetch.ValidateFileRequest(x, fetch.RequestTypeFTP, false); err != nil {
		return err
	}
	if err := checkFTPPath("request.root", x.Request.Root); err != nil {
		return err
	}
	if err := checkFTPPath("request.path", x.Request.Path); err != nil {
		return err
	}
	if x.Request.PasswordFile != "" && x.Request.Username == "" {
		return errors.New("sets request.password_file without request.username; without an account the scrape logs in as anonymous")
	}
	return nil
}

// checkFTPPath refuses a path a command cannot carry: a line break would
// end the command and begin another.
func checkFTPPath(what, name string) error {
	if strings.ContainsAny(name, "\r\n\x00") {
		return fmt.Errorf("%s holds a line break or a NUL, which a path sent to an FTP server may not", what)
	}
	return nil
}

// ftpTarget reads a target and how its connections are secured: "" in
// plaintext, "explicit" with AUTH TLS, "implicit" from the first byte.
func ftpTarget(c *model.Collector, target string) (fetch.NetAddress, string, error) {
	a, err := fetch.ParseNetTarget("ftp", target, ftpPorts, false)
	if err != nil {
		return a, "", err
	}
	switch {
	case a.Scheme == "ftps":
		return a, "implicit", nil
	case a.Scheme == "ftpes" || a.Scheme == "" && c.Request.TLS != model.TLSConfig{}:
		return a, "explicit", nil
	}
	return a, "", fetch.RefusePlaintextBesideTLS(c, a, "ftp", "ftpes://, ftps://")
}

// CheckTarget checks an ftp collector's target.
func (ftpRequester) CheckTarget(c *model.Collector, target string, _ bool) error {
	_, _, err := ftpTarget(c, target)
	return err
}

// Label is the url label of an ftp request: the file's URL.
func (ftpRequester) Label(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	a, secured, err := ftpTarget(fetch.WithTargetAccount(c, overrides), target)
	if err != nil {
		return "", err
	}
	file, err := fetch.FileUnderRoot("", c, overrides, false, ftpNoFile)
	if err != nil {
		return "", err
	}
	return fetch.PathURL(ftpScheme(secured), a.HostPort, path.Join(c.Request.Root, file)), nil
}

func ftpScheme(secured string) string {
	return map[string]string{"": "ftp", "explicit": "ftpes", "implicit": "ftps"}[secured]
}

// Method is the http_method label of an ftp request.
func (ftpRequester) Method(*model.Collector, fetch.RequestOverrides) string { return "RETR" }

// Display renders an ftp target for logs and labels.
func (ftpRequester) Display(target string) string {
	return fetch.NetDisplay("ftp", target, ftpPorts, false)
}

// ftpReply is a server's answer to one command.
type ftpReply struct {
	code int
	// text is the reply's lines, without the code of the first and the
	// last, joined.
	text string
}

// ftpSession is one control connection.
type ftpSession struct {
	ctx   context.Context
	conn  *fetch.NetConn
	label string
}

// read reads one reply: a line begun by three digits and a blank, or the
// lines from one begun by three digits and a - to one begun by the same
// digits and a blank (RFC 959, 4.2).
func (s *ftpSession) read() (ftpReply, error) {
	var reply ftpReply
	var lines []string
	size := 0
	for {
		line, err := fetch.NetLine(s.conn.Reader, ftpReplyLimit-size)
		size += len(line)
		if errors.Is(err, fetch.ErrNetLineTooLong) {
			return reply, fmt.Errorf("a reply is longer than %d bytes, which no FTP reply is", ftpReplyLimit)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = fetch.ErrServerClosed
			}
			return reply, fetch.NetFailure(s.ctx, err)
		}
		line = strings.TrimRight(line, "\r\n")
		if reply.code == 0 {
			code, err := strconv.Atoi(line[:min(3, len(line))])
			if err != nil || code < 100 || code > 599 || len(line) > 3 && line[3] != ' ' && line[3] != '-' {
				return reply, model.Errorf("the server answered %s, which is no FTP reply; is the target an FTP server?", model.Quoted(fetch.NetShown(line)))
			}
			reply.code = code
			lines = append(lines, strings.TrimSpace(line[min(4, len(line)):]))
			if len(line) < 4 || line[3] == ' ' {
				break
			}
			continue
		}
		// Its last line is the code and a blank, or, as some servers end
		// one, the code alone.
		if code := strconv.Itoa(reply.code); line == code || strings.HasPrefix(line, code+" ") {
			lines = append(lines, strings.TrimSpace(line[len(code):]))
			break
		}
		lines = append(lines, strings.TrimSpace(line))
	}
	reply.text = fetch.NetShown(strings.Join(lines, " "))
	return reply, nil
}

// command sends one line and reads its reply. shown is the line as a debug
// report shows it, the line itself unless it holds the password.
func (s *ftpSession) command(line, shown string) (ftpReply, error) {
	reply, err := s.commandOpen(line, shown)
	if err == nil {
		fetch.TraceAnswer(s.ctx, strconv.Itoa(reply.code)+" "+reply.text, reply.code >= 400)
	}
	return reply, err
}

// commandOpen is command, which leaves the request it records open when
// the reply comes: RETR's, which ends with the transfer.
func (s *ftpSession) commandOpen(line, shown string) (ftpReply, error) {
	if shown == "" {
		shown = line
	}
	verb, _, _ := strings.Cut(shown, " ")
	fetch.TraceRequest(s.ctx, verb, s.label, http.Header{"Ftp-Command": {shown}}, "", false)
	if _, err := io.WriteString(s.conn, line+"\r\n"); err != nil {
		err = fetch.NetFailure(s.ctx, fmt.Errorf("%s: %w", shown, err))
		fetch.TraceFailedOutcome(s.ctx, "error: "+err.Error())
		return ftpReply{}, err
	}
	reply, err := s.read()
	if err != nil {
		err = fmt.Errorf("%s: %w", shown, err)
		fetch.TraceFailedOutcome(s.ctx, "error: "+err.Error())
		return reply, err
	}
	return reply, nil
}

// must is command for a step the scrape cannot go on without: a reply
// whose code is not one of want fails it.
func (s *ftpSession) must(line, shown string, want ...int) (ftpReply, error) {
	reply, err := s.command(line, shown)
	if err != nil {
		return reply, err
	}
	return reply, unwanted(reply, line, shown, want)
}

// unwanted is the failure of a reply to line whose code is not one of want,
// nil for one that is.
func unwanted(reply ftpReply, line, shown string, want []int) error {
	if slices.Contains(want, reply.code) {
		return nil
	}
	if shown == "" {
		shown = line
	}
	return model.Errorf("the server answered %s with %d %s", shown, reply.code, model.Bare(reply.text))
}

// Fetch reads a scrape's file from the server.
func (ftpRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	c = fetch.WithTargetAccount(c, overrides)
	address, secured, err := ftpTarget(c, target)
	if err != nil {
		return nil, err
	}
	file, err := fetch.FileUnderRoot("", c, overrides, true, ftpNoFile)
	if err != nil {
		return nil, err
	}
	full := path.Join(c.Request.Root, file)
	if err := checkFTPPath("the file's path", full); err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, ftpTimeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "ftp", address.HostPort); err != nil {
		return nil, err
	}
	password, err := fetch.NetPassword(c)
	if err != nil {
		return nil, err
	}
	cfg, err := ftpTLSConfig(c, secured, address)
	if err != nil {
		return nil, err
	}
	label := fetch.PathURL(ftpScheme(secured), address.HostPort, full)
	fetch.TraceRequest(ctx, "CONNECT", label, nil, "", false)
	fail := func(err error) (*fetch.HTTPResponse, error) {
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, err
	}
	var first *tls.Config
	if secured == "implicit" {
		first = cfg
	}
	// A server that closes the connection before it greets is connected to
	// again, under request.retry (fetch.NetDialGreeted).
	s := &ftpSession{ctx: ctx, label: label}
	var greeting ftpReply
	conn, err := fetch.NetDialGreeted(ctx, address, first, func(conn *fetch.NetConn) (err error) {
		s.conn = conn
		if greeting, err = s.read(); err != nil {
			return fmt.Errorf("reading the greeting of %s: %w", address.HostPort, err)
		}
		return nil
	})
	if err != nil {
		return fail(err)
	}
	defer conn.End()
	if greeting.code != 220 {
		return fail(model.Errorf("the server %s greeted with %d %s, not 220: it does not serve this client", address.HostPort, greeting.code, model.Bare(greeting.text)))
	}
	fetch.TraceOutcome(ctx, "220 "+greeting.text)
	if secured == "explicit" {
		if _, err := s.must("AUTH TLS", "", 234); err != nil {
			return nil, fmt.Errorf("%w; the server has no explicit TLS, which the target, or the collector's tls block, asks for", err)
		}
		if err := conn.Secure(ctx, cfg, address.Host, address.HostPort); err != nil {
			return nil, err
		}
	}
	if err := s.login(c, password, secured != ""); err != nil {
		return nil, err
	}
	body, modified, err := s.unchanged(c, full, address, cfg)
	if err != nil {
		return nil, err
	}
	conn.Parting(ctx)
	_, _ = s.command("QUIT", "")
	filesource.CountRead(ctx, "files_read_total", 1, len(body))
	resp := ftpResponse(target, c, file, body, modified, time.Since(start))
	if state := conn.TLSState(); state != nil {
		resp.Trip = &fetch.HTTPTrip{Total: resp.Duration, TLSConnection: fetch.TLSConnectionOf(state)}
	}
	return resp, nil
}

// ftpAttempts is how often a file that keeps changing under the read is
// tried before the scrape gives up on it, as the other file types do.
const ftpAttempts = 2

// unchanged reads the file full, and again when its size or modification
// time moved while it was read: a file its writer rewrites or appends to
// would otherwise be answered in part, or as a mix of two versions. A server
// that tells neither is taken at its word that the transfer was complete.
func (s *ftpSession) unchanged(c *model.Collector, full string, address fetch.NetAddress, cfg *tls.Config) ([]byte, time.Time, error) {
	limit := fetch.ResponseLimit(c)
	before, err := s.fileFacts(c, full, limit)
	if err != nil {
		return nil, time.Time{}, err
	}
	for attempt := 1; ; attempt++ {
		body, err := s.retrieve(full, address, cfg, limit)
		if err != nil {
			return nil, time.Time{}, err
		}
		if !before.known() {
			return body, before.modified, nil
		}
		after, err := s.fileFacts(c, full, limit)
		if err != nil {
			return nil, time.Time{}, err
		}
		if after.same(before) {
			return body, before.modified, nil
		}
		if attempt == ftpAttempts {
			return nil, time.Time{}, fmt.Errorf("%s changed while it was read, %d times; write it to a temporary file in the same directory and rename it into place", full, ftpAttempts)
		}
		before = after
	}
}

// retrieve downloads the file full over a data connection of its own.
func (s *ftpSession) retrieve(full string, address fetch.NetAddress, cfg *tls.Config, limit int64) ([]byte, error) {
	ctx, label := s.ctx, s.label
	fail := func(err error) ([]byte, error) {
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, err
	}
	data, err := s.passive(address)
	if err != nil {
		return nil, err
	}
	defer data.End()
	// RETR's request lasts until the transfer's end: its 150, the data
	// connection's handshake, the download and the 226 are one request.
	started, err := s.commandOpen("RETR "+full, "")
	if err != nil {
		return nil, err
	}
	if err := unwanted(started, "RETR "+full, "", []int{125, 150}); err != nil {
		return fail(err)
	}
	if cfg != nil {
		if err := data.Secure(ctx, cfg, address.Host, data.RemoteAddr().String()); err != nil {
			return fail(fmt.Errorf("the data connection: %w", err))
		}
	}
	body, err := io.ReadAll(io.LimitReader(data.Reader, limit+1))
	if err != nil {
		return fail(fetch.NetFailure(ctx, fmt.Errorf("reading %s: %w", label, err)))
	}
	if int64(len(body)) > limit {
		return fail(ftpTooLarge(full, int64(len(body))))
	}
	data.End()
	// The transfer's end: 226, or a failure the data connection's end did
	// not show, as a transfer cut short has.
	done, err := s.read()
	if err != nil {
		return fail(fmt.Errorf("the end of the transfer of %s: %w", label, err))
	}
	if done.code != 226 && done.code != 250 {
		return fail(model.Errorf("the server ended the transfer of %s with %d %s", full, done.code, model.Bare(done.text)))
	}
	fetch.TraceFacts(ctx, fetch.IntFact("ftp.bytes", len(body)))
	fetch.TraceOutcome(ctx, fmt.Sprintf("%d %s, then %d bytes and %d %s", started.code, started.text, len(body), done.code, done.text))
	return body, nil
}

// ftpTLSConfig is the TLS of a target secured implicitly or explicitly, nil
// for one that is not.
func ftpTLSConfig(c *model.Collector, secured string, address fetch.NetAddress) (*tls.Config, error) {
	cfg, err := fetch.NetTLSConfig(c, secured != "")
	if err != nil {
		return nil, err
	}
	if cfg != nil {
		// The data connection resumes the control connection's session,
		// which servers ask for so that no one else can take the transfer
		// (vsftpd's require_ssl_reuse, ProFTPD's default).
		cfg = cfg.Clone()
		cfg.ClientSessionCache = tls.NewLRUClientSessionCache(1)
		if cfg.ServerName == "" {
			cfg.ServerName = address.Host
		}
	}
	return cfg, nil
}

// login logs in as the collector's account, or anonymously without one,
// protects the data connection of a secured target, and asks for binary
// transfers.
func (s *ftpSession) login(c *model.Collector, password string, secured bool) error {
	user := c.Request.Username
	if user == "" {
		user, password = "anonymous", "exporter@"
	}
	if strings.ContainsAny(user+password, "\r\n") {
		return errors.New("the account's name or password holds a line break, which a command cannot carry")
	}
	// 232 is a login that the client's certificate made, with no password to
	// send (RFC 4217 § 4).
	reply, err := s.must("USER "+user, "", 230, 232, 331)
	if err != nil {
		return err
	}
	if reply.code == 331 {
		if password == "" {
			return fmt.Errorf("the server asks for the password of %s, and the collector has no request.password_file", user)
		}
		if _, err := s.must("PASS "+password, "PASS ***", 230, 202); err != nil {
			return err
		}
	}
	if secured {
		// The data connection is protected as the control connection is.
		if _, err := s.must("PBSZ 0", "", 200); err != nil {
			return err
		}
		if _, err := s.must("PROT P", "", 200); err != nil {
			return err
		}
	}
	if _, err := s.must("TYPE I", "", 200); err != nil {
		return err
	}
	return nil
}

// ftpTooLarge is the failure of a file of size bytes, past the response
// limit.
func ftpTooLarge(full string, size int64) error {
	return model.MarkError(model.Errorf("file %s is %d bytes, larger than the response limit; raise limits.max_response_bytes", full, model.Size(size)), model.ErrLimitExceeded)
}

// ftpFacts are what a server says of a file: its size, -1 when it does not
// say, and when it was last modified, as its MDTM answer writes it and read,
// "" and zero when it does not say.
type ftpFacts struct {
	size     int64
	stamp    string
	modified time.Time
}

// known says the server said something of the file.
func (f ftpFacts) known() bool { return f.size >= 0 || f.stamp != "" }

// same says nothing the server said both times differs.
func (f ftpFacts) same(before ftpFacts) bool {
	return (f.size == before.size || f.size < 0 || before.size < 0) && (f.stamp == before.stamp || f.stamp == "" || before.stamp == "")
}

// fileFacts asks a server that has them for the file's size, refused past
// limit, and when it was last modified, held to request.max_age.
func (s *ftpSession) fileFacts(c *model.Collector, full string, limit int64) (ftpFacts, error) {
	facts := ftpFacts{size: -1}
	// SIZE and MDTM (RFC 3659) are asked of a server that has them; one
	// that has not answers 500 or 502, and the file is read all the same.
	reply, err := s.command("SIZE "+full, "")
	if err != nil {
		return facts, err
	}
	if size, err := strconv.ParseInt(reply.text, 10, 64); reply.code == 213 && err == nil && size >= 0 {
		if size > limit {
			return facts, ftpTooLarge(full, size)
		}
		facts.size = size
	}
	if reply, err = s.command("MDTM "+full, ""); err != nil {
		return facts, err
	}
	if reply.code == 213 {
		facts.stamp = reply.text
		stamp, _, _ := strings.Cut(reply.text, ".")
		facts.modified, _ = time.Parse("20060102150405", stamp)
	}
	if c.Request.MaxAge > 0 {
		if facts.modified.IsZero() {
			return facts, model.Errorf("the server did not say when %s was last modified (MDTM answered %d %s), so request.max_age cannot be held; leave max_age out for this server", full, reply.code, model.Bare(reply.text))
		}
		if err := fetch.CheckMaxAge(c, full, facts.modified); err != nil {
			return facts, err
		}
	}
	return facts, nil
}

// ftpResponse is the answer of a file read: its body, its type by its
// name, and when it was last modified.
func ftpResponse(target string, c *model.Collector, file string, body []byte, modified time.Time, took time.Duration) *fetch.HTTPResponse {
	headers := http.Header{}
	if contentType := fetch.LocalFileContentType(file); contentType != "" {
		headers.Set("Content-Type", contentType)
	}
	headers.Set("Content-Length", strconv.Itoa(len(body)))
	if !modified.IsZero() {
		headers.Set("Last-Modified", modified.UTC().Format(http.TimeFormat))
	}
	return &fetch.HTTPResponse{StatusCode: http.StatusOK, NoStatus: true, Headers: headers, Body: body, Target: target, Collector: c.Name, Duration: took}
}

// passive asks the server for a data connection and opens it. It uses EPSV,
// which names only a port, or PASV for a server without EPSV, ignoring the
// address in PASV's answer. Either way the connection goes to the address
// the control connection reached, so a server cannot point the exporter at
// another host.
func (s *ftpSession) passive(control fetch.NetAddress) (*fetch.NetConn, error) {
	host, _, err := net.SplitHostPort(s.conn.RemoteAddr().String())
	if err != nil {
		return nil, err
	}
	port := 0
	reply, err := s.command("EPSV", "")
	if err != nil {
		return nil, err
	}
	if reply.code == 229 {
		// "Entering Extended Passive Mode (|||6446|)"
		if open := strings.LastIndex(reply.text, "(|||"); open >= 0 {
			digits, _, _ := strings.Cut(reply.text[open+4:], "|")
			port, _ = strconv.Atoi(digits)
		}
	} else {
		if reply, err = s.must("PASV", "", 227); err != nil {
			return nil, fmt.Errorf("%w; the server gives no passive data connection, the only kind the exporter makes", err)
		}
		// "Entering Passive Mode (h1,h2,h3,h4,p1,p2)"
		numbers := strings.FieldsFunc(reply.text, func(r rune) bool { return r < '0' || r > '9' })
		if n := len(numbers); n >= 6 {
			high, _ := strconv.Atoi(numbers[n-2])
			low, _ := strconv.Atoi(numbers[n-1])
			if high < 256 && low < 256 {
				port = high<<8 | low
			}
		}
	}
	if port < 1 || port > 65535 {
		return nil, model.Errorf("the server's answer to a passive data connection names no port: %d %s", reply.code, model.Bare(reply.text))
	}
	address := fetch.NetAddress{Host: control.Host, HostPort: net.JoinHostPort(host, strconv.Itoa(port))}
	fetch.TraceRequest(s.ctx, "CONNECT", "ftp-data://"+address.HostPort, nil, "", false)
	data, err := fetch.NetDial(fetch.HoldingSocket(s.ctx), address, nil)
	if err != nil {
		err = fmt.Errorf("the data connection: %w", err)
		fetch.TraceFailedOutcome(s.ctx, "error: "+err.Error())
		return nil, err
	}
	fetch.TraceOutcome(s.ctx, "connected")
	return data, nil
}
