package chrony

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The chrony request type asks chronyd, chrony's NTP daemon, how it keeps
// the time, as chronyc's monitoring commands do: tracking (the system
// clock's offset, frequency and skew, the reference, stratum and leap
// status), sources and sourcestats (each NTP server, peer and reference
// clock, its state, reachability and last measurement), and serverstats (how
// many NTP and command packets chronyd answered and dropped). It hands what
// chronyd answered to the transforms as one JSON document.
//
//	request:
//	  type: chrony
//	  reports: [tracking, sources]
//
// It speaks chronyd's command protocol, version 6 (candm.h of chrony's
// source), over UDP to chronyd's command port, 323 by default, or over
// chronyd's Unix socket, /var/run/chrony/chronyd.sock, with
// request.unix_socket. chronyd answers the monitoring commands from
// localhost and from the hosts its cmdallow lets in, on the addresses
// bindcmdaddress names, and drops the rest without a reply; serverstats it
// answers over its Unix socket alone.
//
// Each command is one datagram, padded to the length of its reply as
// chronyd requires, so that it never answers more bytes than it was sent.
// Its sequence number is random, and a datagram that is not the reply to
// it, of another command or another sequence number, is ignored: it may be
// forged, and must not end the scrape. A command unanswered within a second
// is sent again, its attempt counted up, as chronyc does, until the scrape's
// deadline.
//
// Over the Unix socket, the exporter binds a socket of its own beside
// chronyd's, in its directory, as chronyc does, so that chronyd has an
// address to answer, lets chronyd write to it, and removes it after the
// scrape. Beside chronyd's, it is where chronyd sees it too when the
// exporter runs in a container with chronyd's directory mounted at its own
// path, where the container's temporary directory is not chronyd's. The
// socket's path is the configuration's alone: no probe parameter, static
// target or defaults block sets it, and the target then names the service
// and is never dialed.
//
// This file imports nothing outside the standard library.

// ChronyConfig is a chrony collector's own keys: reports, what a scrape asks
// chronyd for, of tracking, sources, sourcestats and serverstats, tracking
// alone when left out.
type ChronyConfig struct {
	Reports []string `yaml:"reports"`
}

// chronyRequest is a chrony collector's own keys.
func chronyRequest(c *model.Collector) ChronyConfig {
	own, _ := c.Request.Own.(ChronyConfig)
	return own
}

// What request.reports may list.
const (
	reportTracking    = "tracking"
	reportSources     = "sources"
	reportSourcestats = "sourcestats"
	reportServerstats = "serverstats"
)

// chronyReports are the values of request.reports, in the order a scrape asks
// for them.
var chronyReports = []string{reportTracking, reportSources, reportSourcestats, reportServerstats}

// chronyPorts is the port of a target: chronyd's command port.
var chronyPorts = map[string]int{"": 323, "chrony": 323}

// The bounds of a scrape.
const (
	// chronyTimeout bounds a scrape with no deadline of its own.
	chronyTimeout = 30 * time.Second
	// chronyResend is how long a reply is waited for before the command is
	// sent again, as chronyc's first wait.
	chronyResend = time.Second
	// chronyMaxSources is how many sources a scrape reads, each one or
	// more commands of its own; chronyd's sources past it are left out.
	chronyMaxSources = 256
)

// chronyMethod is the http_method label of a scrape.
const chronyMethod = "QUERY"

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name: fetch.RequestTypeChrony,
		Counters: []fetch.TypeCounter{
			{Suffix: "requests_total", Help: "Commands this collector sent to chronyd, each sent again counted."},
			{Suffix: "resends_total", Help: "Those of them sent again, the one before unanswered within a second."},
		},
		Fields:       []string{"allowed_targets", "denied_targets", "unix_socket"},
		Config:       ChronyConfig{},
		KeyRules:     chronyKeyRules,
		Overrides:    []string{"timeout", fetch.PathParamPrefix},
		TargetFields: []string{"timeout"},
		Requester:    chronyRequester{},
		JSONAnswer:   true,
		Stage:        "chrony",
		TargetHint: func(c *model.Collector) (string, string) {
			if c != nil && c.Request.UnixSocket != "" {
				return "Service", "a name for chronyd, such as localhost; the scrape goes to request.unix_socket"
			}
			return "chronyd", "host, host:323 or chrony://host:323"
		},
		AnswerHint:   "Paste the JSON document the exporter makes of chronyd's replies, as the Response of a run shows it",
		UnusedParams: fetch.UnusedParamsInLabels,
	})
}

// chronyRequester is the chrony request type's Requester.
type chronyRequester struct{}

// Validate checks a chrony collector's request and fills in its defaults.
func (chronyRequester) Validate(c *model.Collector) error {
	r := chronyRequest(c)
	if r.Reports == nil {
		r.Reports = []string{reportTracking}
	}
	if len(r.Reports) == 0 {
		return fmt.Errorf("collector %q request.reports is empty; list what a scrape asks chronyd for of tracking, sources, sourcestats and serverstats, or leave it out for tracking alone", c.Name)
	}
	for i, report := range r.Reports {
		if !slices.Contains(chronyReports, report) {
			return fmt.Errorf("collector %q request.reports has %q; want tracking, sources, sourcestats or serverstats, in lower case", c.Name, report)
		}
		if slices.Contains(r.Reports[:i], report) {
			return fmt.Errorf("collector %q request.reports lists %s twice", c.Name, report)
		}
	}
	if err := fetch.ValidateUnixSocket(c, c.Request.UnixSocket); err != nil {
		return err
	}
	if slices.Contains(r.Reports, reportServerstats) && c.Request.UnixSocket == "" {
		return fmt.Errorf("collector %q request.reports has serverstats, which chronyd answers over its Unix socket alone; set request.unix_socket, such as /var/run/chrony/chronyd.sock", c.Name)
	}
	c.Request.Own = r
	return nil
}

// chronyKeyRules is what the configuration schema says of a chrony
// collector's own keys.
func chronyKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"reports": {"items": map[string]any{"enum": chronyReports}, "minItems": 1, "uniqueItems": true, "description": "chrony: what a scrape asks chronyd for: tracking, the system clock's offset, frequency and reference; sources, each source's state and last measurement; sourcestats, each source's statistics; serverstats, the packets chronyd served, which it answers over request.unix_socket alone. tracking when left out. See docs/CHRONY.md."},
	}
}

// parseTarget reads a target: host, host:port or chrony://host:port, port
// 323 when it names none.
func parseTarget(raw string) (fetch.NetAddress, error) {
	return fetch.ParseNetTarget("chrony", raw, chronyPorts, false)
}

// CheckTarget checks a chrony collector's target.
func (chronyRequester) CheckTarget(_ *model.Collector, target string, _ bool) error {
	_, err := parseTarget(target)
	return err
}

// Label is the url label of a chrony request: chrony://host:port, or
// unix:// and the socket's path over request.unix_socket.
func (chronyRequester) Label(target string, c *model.Collector, _ fetch.RequestOverrides) (string, error) {
	a, err := parseTarget(target)
	if err != nil {
		return "", err
	}
	return chronyURL(a, c), nil
}

// chronyURL is the url label and the trace's URL of a scrape of a.
func chronyURL(a fetch.NetAddress, c *model.Collector) string {
	if c.Request.UnixSocket != "" {
		return "unix://" + c.Request.UnixSocket
	}
	return "chrony://" + a.HostPort
}

// Method is the http_method label of a chrony request.
func (chronyRequester) Method(*model.Collector, fetch.RequestOverrides) string { return chronyMethod }

// Display renders a chrony target for logs and labels.
func (chronyRequester) Display(target string) string {
	return fetch.NetDisplay("chrony", target, chronyPorts, false)
}

// Fetch asks chronyd for what the collector reads and answers it as one
// JSON document.
func (chronyRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	a, err := parseTarget(target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, chronyTimeout)
	defer cancel()
	client := &chronyClient{label: chronyURL(a, c), where: a.HostPort}
	if socket := c.Request.UnixSocket; socket != "" {
		// The target names the service; the lists apply to its name as
		// written, which is never looked up.
		if policy := fetch.PolicyOf(c); policy != nil {
			guard := &fetch.PolicyGuard{Policy: policy, Hosts: map[string]bool{}, Socket: true}
			target := &url.URL{Scheme: "chrony", Host: a.HostPort}
			if err := guard.Check(ctx, target); err != nil {
				fetch.TraceRefused(ctx, target.String(), err)
				return nil, err
			}
		}
		client.where = socket
		if client.conn, err = fetch.SocketDial(func(context.Context, string, string) (net.Conn, error) {
			conn, local, err := dialUnix(socket)
			client.local = local
			return conn, err
		})(ctx, "unixgram", socket); err != nil {
			return nil, err
		}
		client.socket = true
	} else {
		if ctx, err = fetch.NetGuard(ctx, c, "chrony", a.HostPort); err != nil {
			return nil, err
		}
		var lookup []fetch.TracedPhase
		if client.conn, lookup, err = fetch.DialUDP(ctx, a.HostPort); err != nil {
			return nil, err
		}
		// The name's lookup is the first command's.
		fetch.TraceNextPhases(ctx, lookup)
	}
	defer client.close()
	defer fetch.EndOnDone(ctx, client.conn.SetDeadline)()

	doc := map[string]any{}
	reports := chronyRequest(c).Reports
	withSources, withStats := slices.Contains(reports, reportSources), slices.Contains(reports, reportSourcestats)
	if slices.Contains(reports, reportTracking) {
		tracking, err := client.tracking(ctx)
		if err != nil {
			return nil, err
		}
		doc[reportTracking] = tracking
	}
	if withSources || withStats {
		sources, stats, err := client.sources(ctx, withSources, withStats)
		if err != nil {
			return nil, err
		}
		if withSources {
			doc[reportSources] = sources
		}
		if withStats {
			doc[reportSourcestats] = stats
		}
	}
	if slices.Contains(reports, reportServerstats) {
		stats, err := client.serverStats(ctx)
		if err != nil {
			return nil, err
		}
		doc[reportServerstats] = stats
	}
	doc["duration_seconds"] = time.Since(start).Seconds()
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return fetch.JSONBody(body, target, c, start), nil
}

// dialUnix connects a datagram socket to chronyd's socket, bound to a path
// of its own beside it, which chronyd answers to and may write to. local is
// that path, removed when the scrape ends.
func dialUnix(socket string) (*net.UnixConn, string, error) {
	var name [8]byte
	_, _ = rand.Read(name[:])
	local := filepath.Join(filepath.Dir(socket), "pue-chrony-"+hex.EncodeToString(name[:])+".sock")
	conn, err := net.DialUnix("unixgram", &net.UnixAddr{Name: local, Net: "unixgram"}, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		_ = os.Remove(local)
		if errors.Is(err, os.ErrPermission) {
			return nil, "", fmt.Errorf("connecting to request.unix_socket %s: %w; the exporter binds a socket of its own beside chronyd's, as chronyc does, in a directory that is chronyd's user's and its socket the root's and chronyd's group's, so run the exporter as root or as chronyd's user", socket, err)
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", fmt.Errorf("connecting to request.unix_socket %s: %w; chronyd is not running, makes its socket elsewhere (bindcmdaddress), or its directory is not mounted where the exporter runs", socket, err)
		}
		return nil, "", fmt.Errorf("connecting to request.unix_socket %s: %w", socket, err)
	}
	// chronyd, which runs as a user of its own, writes its replies to it.
	if err := os.Chmod(local, 0o666); err != nil { // #nosec G302 -- a socket chronyd must write its replies to, as chronyc's
		_ = conn.Close()
		_ = os.Remove(local)
		return nil, "", fmt.Errorf("letting chronyd answer to %s: %w", local, err)
	}
	return conn, local, nil
}

// The protocol's numbers (candm.h).
const (
	protocolVersion = 6
	pktRequest      = 1
	pktReply        = 2
	// requestHeader and replyHeader are the lengths of a command's header and
	// of a reply's, before their data.
	requestHeader = 20
	replyHeader   = 28
)

// command is a command the type sends: its code and name, the length of
// its data, and the replies it is answered with, each with the least
// length of its data. ofSource says it asks of one source, which may be
// gone (errNoSuchSource).
type command struct {
	code     uint16
	name     string
	data     int
	replies  map[uint16]int
	ofSource bool
}

// The commands, each reply's data as long as its struct in candm.h, without
// its EOR. A server statistics reply of chrony before 4.4 is shorter, of
// fewer 32-bit counters.
var (
	cmdNSources      = command{code: 14, name: "N_SOURCES", replies: map[uint16]int{2: 4}}
	cmdSourceData    = command{code: 15, name: "SOURCE_DATA", data: 4, replies: map[uint16]int{3: 48}, ofSource: true}
	cmdTracking      = command{code: 33, name: "TRACKING", replies: map[uint16]int{5: 76}}
	cmdSourcestats   = command{code: 34, name: "SOURCESTATS", data: 4, replies: map[uint16]int{6: 56}, ofSource: true}
	cmdServerStats   = command{code: 54, name: "SERVER_STATS", replies: map[uint16]int{14: 5 * 4, 22: 8 * 4, 24: 11 * 4, 25: 21 * 8}}
	cmdNTPSourceName = command{code: 65, name: "NTP_SOURCE_NAME", data: 20, replies: map[uint16]int{19: 256}, ofSource: true}
)

// length is how long the command's datagram is: as long as the longest
// reply it may be answered with, as chronyd requires of a command so that
// it never answers more than it was sent, and no shorter than its data.
func (c command) length() int {
	n := requestHeader + c.data
	for _, data := range c.replies {
		n = max(n, replyHeader+data)
	}
	return n
}

// The status codes of a reply (STT_*), and what each says.
var statuses = map[uint16]string{
	1:  "the command failed",
	2:  "it is not authorised: chronyd answers it over its Unix socket alone",
	4:  "there is no such source",
	6:  "it is not enabled",
	15: "it is inactive",
	18: "the protocol version is not chronyd's",
	19: "the command is too short",
}

// errNoSuchSource is a reply of STT_NOSUCHSOURCE: the source of the index or
// address asked is gone, as when sources change during a scrape. errInvalid
// is one of STT_INVALID, which a chronyd before 4.0 answers NTP_SOURCE_NAME
// with, a command it does not know.
// errUnresolved is a source of an IPAddr of the id family, an NTP source
// whose name chronyd has not resolved to an address yet.
var (
	errNoSuchSource = errors.New("no such source")
	errInvalid      = errors.New("the command is invalid")
	errUnresolved   = errors.New("the source's name is not resolved yet")
)

// chronyClient is the socket of a scrape, with the url its commands are
// traced with and where they go, for the failures.
type chronyClient struct {
	conn   net.Conn
	socket bool
	local  string
	label  string
	where  string
	// noNames says chronyd does not know NTP_SOURCE_NAME, which is then
	// not asked again.
	noNames bool
}

func (c *chronyClient) close() {
	_ = c.conn.Close()
	if c.local != "" {
		_ = os.Remove(c.local)
	}
}

// exchange sends cmd with data, again every chronyResend while no reply
// comes, and reads datagrams until its reply comes or ctx ends. It returns
// the reply's type and its data, checked to hold the reply's struct. Each
// command is a request of the trace, at, which a failure is the outcome of;
// the caller tells what a reply said on it.
func (c *chronyClient) exchange(ctx context.Context, cmd command, data []byte) (tracedCommand, uint16, []byte, error) {
	at := tracedCommand{TracedAt: fetch.TraceRequestAt(ctx, cmd.name, c.label, nil, "", false)}
	replyType, reply, sent, err := c.send(ctx, cmd, data)
	// The command took until its reply came; what the caller asks after
	// it to tell its outcome, a source's name, is a request of its own.
	at.Answered()
	at.sent = sent
	if sent > 1 {
		at.Facts(fetch.IntFact("chrony.request.resend_count", sent-1))
	}
	fetch.CountType(ctx, "requests_total", "", uint64(sent))          // #nosec G115 -- a few
	fetch.CountType(ctx, "resends_total", "", uint64(max(sent-1, 0))) // #nosec G115 -- a few
	switch {
	case errors.Is(err, errNoSuchSource):
		at.Outcome("no such source", false)
	case cmd.code == cmdNTPSourceName.code && errors.Is(err, errInvalid):
		at.Outcome("chronyd keeps no names of its sources, as before chrony 4.0", false)
	case err != nil:
		at.Outcome("error: "+err.Error(), true)
	}
	return at, replyType, reply, err
}

// tracedCommand is a command recorded in the trace, and how many times it
// was sent: its outcome says so of one sent again before its reply came,
// every chronyResend, which the timeline shows as one request.
type tracedCommand struct {
	fetch.TracedAt
	sent int
}

// Outcome is TracedAt's, saying how many times the command was sent where
// it was more than once.
func (t tracedCommand) Outcome(outcome string, failed bool) {
	if t.sent > 1 {
		outcome = fmt.Sprintf("%s (sent %d time%s)", outcome, t.sent, model.Plural(t.sent))
	}
	t.TracedAt.Outcome(outcome, failed)
}

// send is exchange without the trace: it returns how many times the
// command was sent too.
func (c *chronyClient) send(ctx context.Context, cmd command, data []byte) (uint16, []byte, int, error) {
	request := make([]byte, cmd.length())
	request[0], request[1] = protocolVersion, pktRequest
	binary.BigEndian.PutUint16(request[4:], cmd.code)
	var seq [4]byte
	_, _ = rand.Read(seq[:])
	copy(request[8:12], seq[:])
	copy(request[requestHeader:], data)
	buf := make([]byte, 2048)
	ignored, lastIgnored := 0, ""
	for sent := 1; ; sent++ {
		binary.BigEndian.PutUint16(request[6:], uint16(sent-1)) // #nosec G115 -- attempts within a scrape's deadline
		if _, err := c.conn.Write(request); err != nil {
			return 0, nil, sent, fetch.NetFailure(ctx, fmt.Errorf("sending %s to %s: %w", cmd.name, c.where, err))
		}
		if err := fetch.ReadDeadline(ctx, c.conn, time.Now().Add(chronyResend)); err != nil {
			return 0, nil, sent, err
		}
		for {
			n, err := c.conn.Read(buf)
			if errors.Is(err, os.ErrDeadlineExceeded) && ctx.Err() == nil {
				break // sent again
			}
			if err != nil {
				return 0, nil, sent, c.readFailure(ctx, cmd, err, sent, ignored, lastIgnored)
			}
			replyType, reply, why, err := c.check(cmd, seq, buf[:n])
			if why != "" {
				ignored, lastIgnored = ignored+1, why
				continue
			}
			return replyType, reply, sent, err
		}
	}
}

// check reads a datagram as the reply to cmd of the sequence number seq, or
// says why it is not that reply. A reply that is chronyd's, of a status
// other than success or of a type the command is not answered with, fails.
func (c *chronyClient) check(cmd command, seq [4]byte, b []byte) (uint16, []byte, string, error) {
	switch {
	case len(b) < replyHeader:
		return 0, nil, "it is shorter than a reply's header", nil
	case b[1] != pktReply:
		return 0, nil, "it is not a reply", nil
	case binary.BigEndian.Uint16(b[4:]) != cmd.code:
		return 0, nil, "it is the reply to another command", nil
	case string(b[16:20]) != string(seq[:]):
		return 0, nil, "its sequence number is not the command's", nil
	}
	if b[0] != protocolVersion {
		return 0, nil, "", fmt.Errorf("%s answered %s in protocol version %d; the exporter speaks version %d, chrony 1.29.1's and later", c.where, cmd.name, b[0], protocolVersion)
	}
	if status := binary.BigEndian.Uint16(b[8:]); status != 0 {
		switch status {
		case 3:
			return 0, nil, "", fmt.Errorf("%s refused %s with status 3: %w", c.where, cmd.name, errInvalid)
		case 4:
			if cmd.ofSource {
				return 0, nil, "", errNoSuchSource
			}
		}
		meaning, known := statuses[status]
		if !known {
			meaning = "a status the exporter does not know"
		}
		return 0, nil, "", fmt.Errorf("%s refused %s with status %d: %s", c.where, cmd.name, status, meaning)
	}
	replyType := binary.BigEndian.Uint16(b[6:])
	least, known := cmd.replies[replyType]
	if !known {
		return 0, nil, "", fmt.Errorf("%s answered %s with a reply of type %d, which the exporter does not read", c.where, cmd.name, replyType)
	}
	if len(b)-replyHeader < least {
		return 0, nil, "", fmt.Errorf("%s answered %s with %d bytes of data, fewer than its reply of type %d holds, %d", c.where, cmd.name, len(b)-replyHeader, replyType, least)
	}
	return replyType, b[replyHeader:], "", nil
}

// readFailure words a read that ended without the reply: the deadline, the
// scrape's cancellation or an error of the socket, such as the refusal an
// ICMP port unreachable brings.
func (c *chronyClient) readFailure(ctx context.Context, cmd command, err error, sent, ignored int, lastIgnored string) error {
	if ctx.Err() == nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		if !c.socket && errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("reading the reply to %s from %s: %w; chronyd listens on its command port, 323 unless its cmdport says otherwise, and on localhost alone unless bindcmdaddress says otherwise", cmd.name, c.where, err)
		}
		return fetch.NetFailure(ctx, fmt.Errorf("reading the reply to %s from %s: %w", cmd.name, c.where, err))
	}
	cause, until := ctx.Err(), "the deadline"
	if errors.Is(cause, context.Canceled) {
		until = "the scrape was cancelled"
	} else {
		cause = context.DeadlineExceeded
	}
	why := fmt.Sprintf("no reply to %s from %s, sent %d time%s, before %s", cmd.name, c.where, sent, model.Plural(sent), until)
	switch ignored {
	case 0:
	case 1:
		why += "; 1 datagram was ignored, as " + lastIgnored
	default:
		why += fmt.Sprintf("; %d datagrams were ignored, the last as %s", ignored, lastIgnored)
	}
	switch {
	case ignored > 0 || !errors.Is(cause, context.DeadlineExceeded):
	case c.socket:
		why += "; chronyd answers to the exporter's socket beside its own, so in a container mount chronyd's directory at the same path, writable"
	default:
		why += "; chronyd drops the commands of a host its cmdallow does not let in, every host but localhost unless it says otherwise"
	}
	return fmt.Errorf("%s: %w", why, cause)
}

// tracking asks for the system clock's tracking.
func (c *chronyClient) tracking(ctx context.Context) (map[string]any, error) {
	at, _, b, err := c.exchange(ctx, cmdTracking, nil)
	if err != nil {
		return nil, err
	}
	refID := binary.BigEndian.Uint32(b[0:])
	address := ipAddress(b[4:24])
	leap := int(binary.BigEndian.Uint16(b[26:]))
	doc := map[string]any{
		"reference_id":            fmt.Sprintf("%08X", refID),
		"reference_name":          referenceName(refID, address),
		"address":                 address,
		"stratum":                 int(binary.BigEndian.Uint16(b[24:])),
		"leap_status":             leap,
		"leap_status_name":        leapStatusNames[min(leap, len(leapStatusNames)-1)],
		"synchronised":            leap != 3,
		"system_time_seconds":     chronyFloat(b[40:]),
		"last_offset_seconds":     chronyFloat(b[44:]),
		"rms_offset_seconds":      chronyFloat(b[48:]),
		"frequency_ppm":           chronyFloat(b[52:]),
		"residual_frequency_ppm":  chronyFloat(b[56:]),
		"skew_ppm":                chronyFloat(b[60:]),
		"root_delay_seconds":      chronyFloat(b[64:]),
		"root_dispersion_seconds": chronyFloat(b[68:]),
		"update_interval_seconds": chronyFloat(b[72:]),
	}
	if t := timespec(b[28:40]); !t.IsZero() {
		doc["reference_time"] = float64(t.UnixNano()) / 1e9
		doc["reference_time_rfc3339"] = t.UTC().Format(time.RFC3339Nano)
	}
	at.Outcome(fmt.Sprintf("stratum %d, system time %gs, %s", doc["stratum"], doc["system_time_seconds"], doc["leap_status_name"]), false)
	at.Facts(fetch.IntFact("chrony.stratum", doc["stratum"].(int)), fetch.DoubleFact("chrony.system_time_seconds", doc["system_time_seconds"].(float64)))
	return doc, nil
}

// leapStatusNames are the leap statuses of tracking, as chronyc names them.
var leapStatusNames = []string{"normal", "insert second", "delete second", "not synchronised", "unknown"}

// sources asks for the sources, each as SOURCE_DATA answers it when withData,
// and each one's statistics as SOURCESTATS answers them when withStats. A
// source of an index chronyd no longer has, as when its sources changed
// during the scrape, is left out, and so is an NTP source whose name is not
// resolved to an address yet, as chronyc's sources and sourcestats leave it
// out (errUnresolved).
func (c *chronyClient) sources(ctx context.Context, withData, withStats bool) ([]map[string]any, []map[string]any, error) {
	at, _, b, err := c.exchange(ctx, cmdNSources, nil)
	if err != nil {
		return nil, nil, err
	}
	n := binary.BigEndian.Uint32(b)
	at.Outcome(fmt.Sprintf("%d source%s", n, model.Plural(int(n))), false)
	at.Facts(fetch.IntFact("chrony.sources", int(min(n, 1<<20)))) // #nosec G115 -- bounded
	data, stats := []map[string]any{}, []map[string]any{}
	names := map[string]string{}
	for i := range min(n, chronyMaxSources) {
		index := binary.BigEndian.AppendUint32(nil, i)
		if withData {
			source, err := c.sourceData(ctx, index, names)
			if errors.Is(err, errNoSuchSource) || errors.Is(err, errUnresolved) {
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			data = append(data, source)
		}
		if withStats {
			stat, err := c.sourcestats(ctx, index, names)
			if errors.Is(err, errNoSuchSource) || errors.Is(err, errUnresolved) {
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			stats = append(stats, stat)
		}
	}
	return data, stats, nil
}

// sourceModes and sourceStates are how chronyc names a source's mode and
// state, with the symbol its sources command shows each with.
var (
	sourceModes  = []string{"server", "peer", "refclock"}
	modeSymbols  = []string{"^", "=", "#"}
	sourceStates = []string{"selected", "nonselectable", "falseticker", "jittery", "unselected", "selectable"}
	stateSymbols = []string{"*", "?", "x", "~", "+", "-"}
)

// modeRefclock is a reference clock's mode (RPY_SD_MD_REF).
const modeRefclock = 2

// sourceData asks for the source of index.
func (c *chronyClient) sourceData(ctx context.Context, index []byte, names map[string]string) (map[string]any, error) {
	at, _, b, err := c.exchange(ctx, cmdSourceData, index)
	if err != nil {
		return nil, err
	}
	family := binary.BigEndian.Uint16(b[16:])
	address := ipAddress(b[0:20])
	mode := int(binary.BigEndian.Uint16(b[26:]))
	state := int(binary.BigEndian.Uint16(b[24:]))
	poll := int(int16(binary.BigEndian.Uint16(b[20:]))) // #nosec G115 -- a signed field, as the reply writes it
	reach := binary.BigEndian.Uint16(b[30:])
	doc := map[string]any{
		"address":                 address,
		"mode":                    named(sourceModes, mode),
		"mode_symbol":             named(modeSymbols, mode),
		"state":                   named(sourceStates, state),
		"state_symbol":            named(stateSymbols, state),
		"selected":                state == 0,
		"stratum":                 int(binary.BigEndian.Uint16(b[22:])),
		"poll":                    poll,
		"poll_seconds":            math.Ldexp(1, poll),
		"reachability":            int(reach),
		"reachability_octal":      strconv.FormatUint(uint64(reach), 8),
		"original_offset_seconds": chronyFloat(b[36:]),
		"offset_seconds":          chronyFloat(b[40:]),
		"error_seconds":           chronyFloat(b[44:]),
	}
	if since := binary.BigEndian.Uint32(b[32:]); since != math.MaxUint32 {
		doc["since_sample_seconds"] = int64(since)
	} else {
		doc["since_sample_seconds"] = nil
	}
	switch {
	case mode == modeRefclock:
		// A reference clock's address is its reference id, as an IPv4
		// address, and it is named by the id, as chronyc names it.
		doc["address"] = ""
		doc["name"] = refIDText(binary.BigEndian.Uint32(b[0:]))
	case family == ipFamilyID:
		at.Outcome("an NTP source whose name is not resolved yet, left out", false)
		return nil, errUnresolved
	default:
		doc["name"] = c.sourceName(ctx, b[0:20], address, names)
	}
	at.Outcome(fmt.Sprintf("%s %s, %s", doc["mode"], doc["name"], doc["state"]), false)
	return doc, nil
}

// sourcestats asks for the statistics of the source of index.
func (c *chronyClient) sourcestats(ctx context.Context, index []byte, names map[string]string) (map[string]any, error) {
	at, _, b, err := c.exchange(ctx, cmdSourcestats, index)
	if err != nil {
		return nil, err
	}
	refID := binary.BigEndian.Uint32(b[0:])
	family := binary.BigEndian.Uint16(b[20:])
	address := ipAddress(b[4:24])
	doc := map[string]any{
		"reference_id":           fmt.Sprintf("%08X", refID),
		"address":                address,
		"samples":                int64(binary.BigEndian.Uint32(b[24:])),
		"runs":                   int64(binary.BigEndian.Uint32(b[28:])),
		"span_seconds":           int64(binary.BigEndian.Uint32(b[32:])),
		"std_dev_seconds":        chronyFloat(b[36:]),
		"residual_frequency_ppm": chronyFloat(b[40:]),
		"skew_ppm":               chronyFloat(b[44:]),
		"offset_seconds":         chronyFloat(b[48:]),
		"offset_error_seconds":   chronyFloat(b[52:]),
	}
	switch family {
	case ipFamilyUnspec:
		// A reference clock's statistics are of no address, and named by
		// its reference id.
		doc["address"] = ""
		doc["name"] = refIDText(refID)
	case ipFamilyID:
		at.Outcome("an NTP source whose name is not resolved yet, left out", false)
		return nil, errUnresolved
	default:
		doc["name"] = c.sourceName(ctx, b[4:24], address, names)
	}
	at.Outcome(fmt.Sprintf("%s, %d samples", doc["name"], doc["samples"]), false)
	return doc, nil
}

// sourceName asks for the name an NTP source was configured with, such as
// the pool's name, the address when chronyd has none for it. names holds
// those asked already in the scrape, by address.
func (c *chronyClient) sourceName(ctx context.Context, ip []byte, address string, names map[string]string) string {
	if address == "" {
		return ""
	}
	if name, asked := names[address]; asked || c.noNames {
		return cmp.Or(name, address)
	}
	name := address
	at, _, b, err := c.exchange(ctx, cmdNTPSourceName, ip)
	c.noNames = errors.Is(err, errInvalid)
	if err == nil {
		b = b[:256]
		if end := slices.Index(b, 0); end >= 0 {
			b = b[:end]
		}
		name = string(b)
		at.Outcome(name, false)
	}
	names[address] = name
	return cmp.Or(name, address)
}

// serverStats asks for the packets chronyd served. Each counter is named as
// candm.h names it; a chronyd older than 4.4 answers fewer of them.
func (c *chronyClient) serverStats(ctx context.Context) (map[string]uint64, error) {
	at, replyType, b, err := c.exchange(ctx, cmdServerStats, nil)
	if err != nil {
		return nil, err
	}
	names := serverStatsNames[replyType]
	doc := make(map[string]uint64, len(names))
	for i, name := range names {
		if replyType == 25 {
			doc[name] = binary.BigEndian.Uint64(b[i*8:])
		} else {
			doc[name] = uint64(binary.BigEndian.Uint32(b[i*4:]))
		}
	}
	at.Outcome(fmt.Sprintf("%d NTP packets received", doc["ntp_hits"]), false)
	return doc, nil
}

// serverStatsNames are the counters of each server statistics reply, in
// order: RPY_SERVER_STATS of chrony 2.3, 2 of chrony 4.0 (NTS), 3 of 4.2
// (interleaved mode) and 4, of 64-bit counters and the timestamps' sources,
// of chrony 4.4 and later.
var serverStatsNames = func() map[uint16][]string {
	v2 := []string{"ntp_hits", "nke_hits", "cmd_hits", "ntp_drops", "nke_drops", "cmd_drops", "log_drops", "ntp_auth_hits"}
	v3 := append(slices.Clone(v2), "ntp_interleaved_hits", "ntp_timestamps", "ntp_span_seconds")
	v4 := append(slices.Clone(v3), "ntp_daemon_rx_timestamps", "ntp_daemon_tx_timestamps", "ntp_kernel_rx_timestamps", "ntp_kernel_tx_timestamps", "ntp_hw_rx_timestamps", "ntp_hw_tx_timestamps")
	return map[uint16][]string{
		14: {"ntp_hits", "cmd_hits", "ntp_drops", "cmd_drops", "log_drops"},
		22: v2,
		24: v3,
		25: v4,
	}
}()

// The address families of an IPAddr (addressing.h).
const (
	ipFamilyUnspec = 0
	ipFamilyInet4  = 1
	ipFamilyInet6  = 2
	ipFamilyID     = 3
)

// ipAddress is the address of an IPAddr, 20 bytes: "" for one of no address
// or of a reference id.
func ipAddress(b []byte) string {
	switch binary.BigEndian.Uint16(b[16:]) {
	case ipFamilyInet4:
		return net.IP(b[0:4]).String()
	case ipFamilyInet6:
		return net.IP(b[0:16]).String()
	}
	return ""
}

// referenceName is how chronyc names a tracking's reference: its address,
// or, for a reference clock, the printable letters of its reference id.
func referenceName(refID uint32, address string) string {
	if address != "" {
		return address
	}
	return refIDText(refID)
}

// refIDText is the printable letters of a reference id, as UTI_RefidToString
// writes them.
func refIDText(refID uint32) string {
	var out []byte
	for _, c := range binary.BigEndian.AppendUint32(nil, refID) {
		if c >= 0x20 && c < 0x7f {
			out = append(out, c)
		}
	}
	return string(out)
}

// chronyFloat reads chrony's 32-bit floating-point number: a signed exponent
// of 7 bits over a signed coefficient of 25 (UTI_FloatNetworkToHost).
func chronyFloat(b []byte) float64 {
	x := binary.BigEndian.Uint32(b)
	exp := int32(x >> 25) // #nosec G115 -- 7 bits
	if exp >= 1<<6 {
		exp -= 1 << 7
	}
	exp -= 25
	coef := int32(x % (1 << 25)) // #nosec G115 -- 25 bits
	if coef >= 1<<24 {
		coef -= 1 << 25
	}
	return math.Ldexp(float64(coef), int(exp))
}

// timespec reads a Timespec: the seconds' high and low 32 bits, the high
// ones 0x7fffffff when chronyd has none, and the nanoseconds.
func timespec(b []byte) time.Time {
	high, low, nsec := binary.BigEndian.Uint32(b[0:]), binary.BigEndian.Uint32(b[4:]), binary.BigEndian.Uint32(b[8:])
	if high == 0x7fffffff {
		high = 0
	}
	seconds := int64(uint64(high)<<32 | uint64(low)) // #nosec G115 -- a time chronyd writes
	if seconds == 0 && nsec == 0 {
		return time.Time{}
	}
	return time.Unix(seconds, int64(min(nsec, 999999999)))
}

// named is names[i], "unknown" past them.
func named(names []string, i int) string {
	if i < 0 || i >= len(names) {
		return "unknown"
	}
	return names[i]
}
