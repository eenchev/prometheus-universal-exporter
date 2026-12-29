package ntp

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
)

// The ntp request type asks an NTP server for the time, as an SNTP client
// does (RFC 4330, with the packet of NTPv4, RFC 5905). It hands what the
// server answered to the transforms as a JSON document: the clock's offset
// from the server and the round trip's delay, worked out as RFC 5905 works
// them out, and the server's stratum, leap indicator, precision, poll, root
// delay and dispersion, reference id and reference time.
//
//	request:
//	  type: ntp
//
// The probe's target is host:port, with port 123 when it is left out. A
// scrape sends one request in one UDP datagram and waits for its reply
// until the scrape's deadline. Nothing is sent again, since a server that
// limits its clients' rate answers a client that asks twice with a
// Kiss-o'-Death instead of the time.
//
// The request's transmit timestamp is a random number, not the clock. A
// reply is the reply to this request when its origin timestamp is that
// number, which a third party that does not see the request cannot guess.
// And the client's clock is not told to the server. The offset and delay
// need the time the request left, which the exporter keeps itself: its
// wall clock then, and how long the round trip took by the monotonic
// clock. So a step of the wall clock during the round trip does not make
// up a delay.
//
// A datagram that is not the reply is ignored, and the scrape goes on
// waiting for the reply. Such a datagram is one shorter than an NTP packet,
// one whose origin timestamp is not the request's, one that is not a
// server's (mode 4, or 5 as RFC 5905 lists), one of a version other than 3
// or 4, or one with no receive or transmit timestamp, which only a
// Kiss-o'-Death may lack. It may be forged, and a forged
// one must not end the scrape. When the deadline comes, the failure says
// how many were ignored and why the last one was. The socket is connected,
// so only datagrams from the address the request went to are read at all.
//
// The reply then fails the scrape when the server says it does not keep the
// time:
//   - a Kiss-o'-Death (stratum 0), named by its code;
//   - leap indicator 3, the alarm of a server that is not synchronised, or
//     stratum 16, which says the same; chronyd sends the first with
//     stratum 0 and no code, which is no Kiss-o'-Death;
//   - a stratum past 16, which no server has.
//
// Its offset would be to a clock nobody vouches for, and a rule over it
// would alert on that clock instead of saying why.
//
// This file imports nothing outside the standard library.

// NTPConfig is an ntp collector's own keys: samples, how many requests a
// scrape sends each server, from 1 to ntpMaxSamples, and sample_interval,
// how long apart. The reply of the least delay is the server's answer, as
// NTP's clock filter takes it, and the spread of the offsets is its jitter.
type NTPConfig struct {
	Samples        int            `yaml:"samples,omitempty"`
	SampleInterval model.Duration `yaml:"sample_interval,omitempty"`
}

// ntpRequest is an ntp collector's own keys.
func ntpRequest(c *model.Collector) NTPConfig {
	own, _ := c.Request.Own.(NTPConfig)
	return own
}

// The bounds and defaults of the keys, and of a target's servers.
const (
	ntpMaxSamples            = 8
	ntpDefaultSampleInterval = 2 * time.Second
	// ntpMinSampleInterval is the least time between two requests to a
	// server, as ntpd's and chrony's least poll, 2^0 seconds, would allow
	// a client: one that asks faster is answered with a Kiss-o'-Death RATE.
	ntpMinSampleInterval = time.Second
	// ntpMaxMargin is the most of a scrape's time ntpWait keeps back.
	ntpMaxMargin = time.Second
	// ntpMaxServers is how many servers a target may name.
	ntpMaxServers = 8
)

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:         fetch.RequestTypeNTP,
		Counters:     []fetch.TypeCounter{{Suffix: "samples_total", Help: "Requests this collector sent to its servers, each sample counted."}, {Suffix: "unanswered_total", Help: "Those of them no reply came to within their time."}},
		Fields:       []string{"allowed_targets", "denied_targets"},
		Config:       NTPConfig{},
		KeyRules:     ntpKeyRules,
		Overrides:    []string{"timeout", fetch.PathParamPrefix},
		TargetFields: []string{"timeout"},
		Requester:    ntpRequester{},
		JSONAnswer:   true,
		Article:      "an",
		TargetHint:   func(*model.Collector) (string, string) { return "NTP server", "host or host:" + ntpDefaultPort },
		AnswerHint:   "Paste the reply as the JSON document the exporter makes of it, as the Response of a run shows it",
		UnusedParams: fetch.UnusedParamsInLabels,
		Stage:        "ntp",
	})
}

// ntpRequester is the ntp request type's Requester.
type ntpRequester struct{ fetch.ParsedTarget[ntpTarget] }

// ntpTarget reads an ntp target: label returns the url label of a
// request of it.
type ntpTarget struct{}

func (ntpTarget) Label(target string) (string, error) {
	addresses, err := parseNTPTargets(target)
	if err != nil {
		return "", err
	}
	hosts := make([]string, len(addresses))
	for i, a := range addresses {
		hosts[i] = a.hostPort
	}
	return "ntp://" + strings.Join(hosts, ","), nil
}

// Validate checks an ntp collector's request and fills in its defaults;
// those of the common part it does not take are refused before it is asked.
func (ntpRequester) Validate(c *model.Collector) error {
	r := ntpRequest(c)
	switch {
	case r.Samples == 0:
		r.Samples = 1
	case r.Samples < 0 || r.Samples > ntpMaxSamples:
		return fmt.Errorf("request.samples is %d; it is how many requests a scrape sends each server, from 1 to %d", r.Samples, ntpMaxSamples)
	}
	switch {
	case r.SampleInterval == 0:
		r.SampleInterval = model.Duration(ntpDefaultSampleInterval)
	case time.Duration(r.SampleInterval) < ntpMinSampleInterval:
		return fmt.Errorf("request.sample_interval is %s; it is how long apart the requests to a server are sent, at least %s, as a server that limits its clients' rate takes them", time.Duration(r.SampleInterval), ntpMinSampleInterval)
	}
	c.Request.Own = r
	return nil
}

// ntpKeyRules is what the configuration schema says of an ntp collector's
// own keys.
func ntpKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"samples":         {"minimum": 0, "maximum": ntpMaxSamples, "description": "ntp: how many requests a scrape sends each server, sample_interval apart, from 1 to 8; 1 when left out. The reply of the least delay is the server's answer, and the spread of the offsets its jitter. See docs/NTP.md#several-samples."},
		"sample_interval": {"not": schemarule.LeastDuration(ntpMinSampleInterval, true), "description": "ntp: how long apart the requests to a server are sent, at least 1s; 2s when left out. A scrape of samples takes about (samples - 1) × sample_interval, within its deadline."},
	}
}

// Fetch performs one request of an ntp collector.
func (ntpRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	return fetchNTP(ctx, target, c, overrides, forwarded)
}

// Method is the http_method label of an ntp request.
func (ntpRequester) Method(*model.Collector, fetch.RequestOverrides) string { return ntpMethod }

// ntpMethod is the http_method label of a request for the time.
const ntpMethod = "QUERY"

// ntpDefaultPort is the port of a target that names none.
const ntpDefaultPort = "123"

// ntpTimeout bounds a request with no deadline of its own.
const ntpTimeout = 30 * time.Second

// ntpPacketSize is the size of an NTP packet without extension fields or a
// MAC: the request sent, and the least a reply holds.
const ntpPacketSize = 48

// ntpVersion is the version the request is sent as.
const ntpVersion = 4

// The modes of an NTP packet: what a client sends, and what a server and a
// broadcast server answer with.
const (
	ntpModeClient    = 3
	ntpModeServer    = 4
	ntpModeBroadcast = 5
)

// ntpUnsynchronised is the leap indicator of a server whose clock is not
// synchronised (the alarm condition), and ntpStratumUnsynchronised the
// stratum that says the same.
const (
	ntpUnsynchronised        = 3
	ntpStratumUnsynchronised = 16
)

// ntpEraOffset is the seconds from the NTP epoch, 1900-01-01, to the Unix
// epoch.
const ntpEraOffset = 2208988800

// ntpAddress is a target as a request reaches it: host as the policy matches
// it, port, and HostPort what is dialed.
type ntpAddress struct {
	host, hostPort string
	port           int
}

// ntpURL is the url label of a request to address.
func ntpURL(address ntpAddress) string { return "ntp://" + address.hostPort }

// parseNTPTargets reads a target of one server, or of several, at most
// ntpMaxServers, by commas, each as parseNTPTarget reads it and none twice.
func parseNTPTargets(raw string) ([]ntpAddress, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fetch.ErrMissingTarget
	}
	parts := strings.Split(raw, ",")
	if len(parts) > ntpMaxServers {
		return nil, fmt.Errorf("target %q names %d servers; a scrape asks at most %d", raw, len(parts), ntpMaxServers)
	}
	out := make([]ntpAddress, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			return nil, fmt.Errorf("target %q has an empty server between its commas; an ntp target is host or host:port, or several of them by commas", raw)
		}
		address, err := parseNTPTarget(part)
		if err != nil {
			return nil, err
		}
		for _, seen := range out {
			if seen.hostPort == address.hostPort {
				return nil, fmt.Errorf("target %q names %s twice", raw, address.hostPort)
			}
		}
		out = append(out, address)
	}
	return out, nil
}

// parseNTPTarget reads a target: host, host:port or [v6]:port, port 123
// when it names none. Nothing else may come with it.
func parseNTPTarget(raw string) (ntpAddress, error) {
	target := strings.TrimSpace(raw)
	if target == "" {
		return ntpAddress{}, fetch.ErrMissingTarget
	}
	if strings.Contains(target, "://") {
		return ntpAddress{}, fmt.Errorf("target %q has a scheme; an ntp target is host or host:port, such as time.example.com:123", raw)
	}
	if strings.ContainsAny(target, "/?#@") {
		return ntpAddress{}, fmt.Errorf("target %q has a path, query or user in it; an ntp target is only the host and its port", raw)
	}
	at, err := fetch.ParseHostPort(raw, target, ntpDefaultPort, ntpDefaultPort, "an ntp target is host or host:port")
	if err != nil {
		return ntpAddress{}, err
	}
	return ntpAddress{host: at.Host, port: at.Number(), hostPort: at.String()}, nil
}

// ntpDocument is a server's reply as the transforms read it.
type ntpDocument struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// Address is the address the request was sent to, host:port.
	Address string `json:"address"`
	// OffsetSeconds is how far the server's clock is ahead of the
	// exporter's, negative when it is behind; DelaySeconds the round trip
	// without the time the server held the request.
	OffsetSeconds float64 `json:"offset_seconds"`
	DelaySeconds  float64 `json:"delay_seconds"`
	Version       int     `json:"version"`
	LeapIndicator int     `json:"leap_indicator"`
	Stratum       int     `json:"stratum"`
	// Precision and Poll are the exponents the server sent, log2 seconds;
	// PrecisionSeconds and PollSeconds the seconds they stand for.
	Precision             int     `json:"precision"`
	PrecisionSeconds      float64 `json:"precision_seconds"`
	Poll                  int     `json:"poll"`
	PollSeconds           float64 `json:"poll_seconds"`
	RootDelaySeconds      float64 `json:"root_delay_seconds"`
	RootDispersionSeconds float64 `json:"root_dispersion_seconds"`
	ReferenceID           string  `json:"reference_id"`
	ReferenceTime         float64 `json:"reference_time"`
	ReferenceTimeRFC3339  string  `json:"reference_time_rfc3339"`
	TransmitTime          float64 `json:"transmit_time"`
	TransmitTimeRFC3339   string  `json:"transmit_time_rfc3339"`
	// Samples is how many requests were sent, SamplesAnswered how many
	// were answered, and JitterSeconds the population standard deviation of
	// their offsets, 0 of one: the rest of the document is of the reply of
	// the least delay.
	Samples         int     `json:"samples"`
	SamplesAnswered int     `json:"samples_answered"`
	JitterSeconds   float64 `json:"jitter_seconds"`
	DurationSeconds float64 `json:"duration_seconds"`
}

// ntpServersDocument is the document of a target of several servers. It
// holds each server's document, in the target's order (a server that did
// not answer the time has its error alone), how many answered, and the
// median and the spread (the greatest less the least) of their offsets,
// left out when none answered.
type ntpServersDocument struct {
	Servers             []ntpServerResult `json:"servers"`
	ServersAnswered     int               `json:"servers_answered"`
	OffsetMedianSeconds *float64          `json:"offset_median_seconds,omitempty"`
	OffsetSpreadSeconds *float64          `json:"offset_spread_seconds,omitempty"`
	DurationSeconds     float64           `json:"duration_seconds"`
}

// ntpServerResult is one server of a target of several: its document, or
// its host, port and why it answered no time.
type ntpServerResult struct {
	ntpDocument
	Error string `json:"error,omitempty"`
}

// ntpNow is the wall clock the request's time is read from; a test sets it.
// The round trip is timed by the monotonic clock whatever it is.
var ntpNow = hook.New(time.Now)

// fetchNTP asks a scrape's server for the time and answers its reply as
// JSON.
func fetchNTP(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	addresses, err := parseNTPTargets(target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, ntpTimeout)
	defer cancel()
	// The host's name now; the address the datagrams go to when the socket
	// is connected, as an http request's connections are checked.
	if policy := fetch.PolicyOf(c); policy != nil {
		guard := fetch.NewPolicyGuard(policy)
		for _, address := range addresses {
			target := &url.URL{Scheme: "ntp", Host: address.hostPort}
			if err := guard.Check(ctx, target); err != nil {
				fetch.TraceRefused(ctx, target.String(), err)
				return nil, err
			}
		}
		ctx = context.WithValue(ctx, fetch.PolicyGuardKey{}, guard)
	}
	r := ntpRequest(c)
	if len(addresses) > 1 || r.Samples > 1 {
		var cancel context.CancelFunc
		ctx, cancel = ntpWait(ctx)
		defer cancel()
	}
	var body []byte
	if len(addresses) == 1 {
		doc, err := ntpServer(ctx, addresses[0], r)
		if err != nil {
			return nil, err
		}
		doc.DurationSeconds = time.Since(start).Seconds()
		if body, err = json.Marshal(doc); err != nil {
			return nil, err
		}
	} else {
		doc, err := ntpServers(ctx, addresses, r)
		if err != nil {
			return nil, err
		}
		doc.DurationSeconds = time.Since(start).Seconds()
		if body, err = json.Marshal(doc); err != nil {
			return nil, err
		}
	}
	return fetch.JSONBody(body, target, c, start), nil
}

// ntpWait is ctx ended a little before its deadline, a tenth of the time
// left and at most ntpMaxMargin, for a scrape that has an answer without
// every reply: of the other servers, or of the other samples. A reply
// waited for until the deadline itself would leave the transforms no time,
// and one server that is down would fail the scrape of them all.
func ntpWait(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline.Add(-min(time.Until(deadline)/10, ntpMaxMargin)))
}

// ntpServer asks address for the time, samples times, each request a
// request of the trace. The reply of the least delay is its document, with
// how many were sent and answered and the jitter of their offsets. A
// request that a later one follows waits for its reply until that one is
// due, and is unanswered without one. A server that answers it does not
// keep the time, or a failure of the socket, ends the server's samples with
// its error, whatever it answered before. So does a server whose every
// request is unanswered. Every request goes to the one address the name was
// resolved to first: a pool's name answers another server at each lookup,
// and the spread of several servers' offsets is no server's jitter.
func ntpServer(ctx context.Context, address ntpAddress, r NTPConfig) (ntpDocument, error) {
	var answered []ntpDocument
	var last error
	interval := time.Duration(r.SampleInterval)
	client := &ntpClient{address: address}
	defer client.close()
	sent := 0
	for i := range r.Samples {
		begun := time.Now()
		at := fetch.TraceRequestAt(ctx, ntpMethod, ntpURL(address), http.Header{"Ntp-Version": {strconv.Itoa(ntpVersion)}}, "", false)
		until, _ := ctx.Deadline()
		if next := begun.Add(interval); i < r.Samples-1 && next.Before(until) {
			until = next
		}
		doc, err := client.exchange(ctx, until, at)
		sent++
		fetch.CountType(ctx, "samples_total", "", 1)
		if err != nil {
			at.Outcome("error: "+err.Error(), true)
			if !errors.Is(err, context.DeadlineExceeded) {
				return ntpDocument{}, err
			}
			fetch.CountType(ctx, "unanswered_total", "", 1)
			if deadline, ok := ctx.Deadline(); ok && !until.Before(deadline) {
				fetch.CutShort(ctx)
			}
			last = err
		} else {
			at.Outcome(fmt.Sprintf("stratum %d, offset %gs, delay %gs", doc.Stratum, doc.OffsetSeconds, doc.DelaySeconds), false)
			at.Facts(fetch.IntFact("ntp.stratum", doc.Stratum), fetch.DoubleFact("ntp.offset_seconds", doc.OffsetSeconds), fetch.DoubleFact("ntp.delay_seconds", doc.DelaySeconds))
			answered = append(answered, doc)
		}
		if i == r.Samples-1 {
			break
		}
		// The next request is sent sample_interval after this one.
		timer := time.NewTimer(time.Until(begun.Add(interval)))
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		if ctx.Err() != nil {
			fetch.CutShort(ctx)
			break
		}
	}
	if len(answered) == 0 {
		return ntpDocument{}, last
	}
	best := answered[0]
	var sum float64
	for _, d := range answered {
		if d.DelaySeconds < best.DelaySeconds {
			best = d
		}
		sum += d.OffsetSeconds
	}
	mean := sum / float64(len(answered))
	var squares float64
	for _, d := range answered {
		squares += (d.OffsetSeconds - mean) * (d.OffsetSeconds - mean)
	}
	best.Samples, best.SamplesAnswered, best.JitterSeconds = sent, len(answered), math.Sqrt(squares/float64(len(answered)))
	return best, nil
}

// ntpServers asks each of addresses for the time at once, as ntpServer
// does. The document has each server's document (with its error for a
// server that answered none), and the median and spread of the offsets of
// those that answered. When none answered, the scrape fails with the
// first's error.
func ntpServers(ctx context.Context, addresses []ntpAddress, r NTPConfig) (ntpServersDocument, error) {
	results := make([]ntpServerResult, len(addresses))
	errs := make([]error, len(addresses))
	var wg sync.WaitGroup
	var panicked fetch.GoroutinePanics
	for i, address := range addresses {
		wg.Go(func() {
			defer panicked.Keep()
			doc, err := ntpServer(ctx, address, r)
			if err != nil {
				doc = ntpDocument{Host: address.host, Port: address.port}
				results[i].Error = err.Error()
			}
			results[i].ntpDocument, errs[i] = doc, err
		})
	}
	wg.Wait()
	panicked.Raise()
	doc := ntpServersDocument{Servers: results}
	var offsets []float64
	for i, result := range results {
		if errs[i] == nil {
			offsets = append(offsets, result.OffsetSeconds)
		}
	}
	doc.ServersAnswered = len(offsets)
	if len(offsets) == 0 {
		return doc, errs[0]
	}
	slices.Sort(offsets)
	median := offsets[len(offsets)/2]
	if len(offsets)%2 == 0 {
		median = (offsets[len(offsets)/2-1] + offsets[len(offsets)/2]) / 2
	}
	spread := offsets[len(offsets)-1] - offsets[0]
	doc.OffsetMedianSeconds, doc.OffsetSpreadSeconds = &median, &spread
	return doc, nil
}

// ntpClient is the socket the requests to one server are sent on.
type ntpClient struct {
	address ntpAddress
	conn    net.Conn
	stop    func() bool
}

func (c *ntpClient) close() {
	if c.conn != nil {
		c.stop()
		_ = c.conn.Close()
	}
}

// connect connects the socket, unless an earlier request did. The name's
// lookup, which ends at until, is a phase of at, the request it is for.
func (c *ntpClient) connect(ctx context.Context, until time.Time, at fetch.TracedAt) error {
	if c.conn != nil {
		return nil
	}
	dialCtx, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	conn, lookup, err := fetch.DialUDP(dialCtx, c.address.hostPort)
	at.Phases(lookup)
	if err != nil {
		return err
	}
	c.conn, c.stop = conn, fetch.EndOnDone(ctx, conn.SetDeadline)
	return nil
}

// exchange sends a request to the server and reads datagrams until the
// reply to it comes, until passes or ctx ends. A late reply to an earlier
// request is ignored, as its origin timestamp is not this one's.
func (c *ntpClient) exchange(ctx context.Context, until time.Time, at fetch.TracedAt) (ntpDocument, error) {
	address := c.address
	if err := c.connect(ctx, until, at); err != nil {
		return ntpDocument{}, err
	}
	conn := c.conn
	if err := fetch.ReadDeadline(ctx, conn, until); err != nil {
		return ntpDocument{}, err
	}

	request := make([]byte, ntpPacketSize)
	request[0] = ntpVersion<<3 | ntpModeClient
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	copy(request[40:], nonce[:])
	origin := binary.BigEndian.Uint64(nonce[:])

	wall, sent := ntpNow.Get()(), time.Now()
	if _, err := conn.Write(request); err != nil {
		return ntpDocument{}, fmt.Errorf("sending the request to %s: %w", address.hostPort, err)
	}
	reply := make([]byte, 1024)
	ignored, lastIgnored := 0, ""
	for {
		n, err := conn.Read(reply)
		elapsed := time.Since(sent)
		if err != nil {
			return ntpDocument{}, ntpReadFailure(ctx, address, err, ignored, lastIgnored)
		}
		packet, why := ntpCheckReply(reply[:n], origin)
		if why != "" {
			ignored, lastIgnored = ignored+1, why
			continue
		}
		if err := ntpServerFailure(address, packet); err != nil {
			return ntpDocument{}, err
		}
		doc := ntpDescribe(packet, wall, elapsed)
		doc.Host, doc.Port, doc.Address = address.host, address.port, conn.RemoteAddr().String()
		return doc, nil
	}
}

// ntpReadFailure words a read that ended without the reply. It is the
// deadline, which wraps context.DeadlineExceeded as a lookup's does, or the
// scrape's cancellation, which wraps context.Canceled, each saying how many
// datagrams were ignored and why the last was. Or it is an error of the
// socket, such as the refusal an ICMP port unreachable brings.
func ntpReadFailure(ctx context.Context, address ntpAddress, err error, ignored int, lastIgnored string) error {
	if ctx.Err() == nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return fmt.Errorf("reading the reply from %s: %w", address.hostPort, err)
	}
	// A scrape cancelled before its deadline, as when every probe waiting
	// for it went away, did not wait out the deadline; saying it did would
	// send whoever reads the log after a slow server.
	cause, until := ctx.Err(), "the deadline"
	if errors.Is(cause, context.Canceled) {
		until = "the scrape was cancelled"
	} else {
		cause = context.DeadlineExceeded
	}
	switch ignored {
	case 0:
		return fmt.Errorf("no reply from %s before %s: %w", address.hostPort, until, cause)
	case 1:
		return model.Errorf("no reply from %s before %s; %d datagram was ignored, as %s: %w", address.hostPort, until, model.Size(ignored), lastIgnored, cause)
	}
	return model.Errorf("no reply from %s before %s; %d datagrams were ignored, the last as %s: %w", address.hostPort, until, model.Size(ignored), lastIgnored, cause)
}

// ntpPacket is the fields of a reply the document and the checks read.
type ntpPacket struct {
	leap, version, mode, stratum int
	poll, precision              int8
	rootDelay, rootDispersion    uint32
	referenceID                  [4]byte
	reference, receive, transmit uint64
}

// ntpCheckReply reads a datagram as the reply to the request whose
// transmit timestamp was origin, or says why it is not that reply.
func ntpCheckReply(b []byte, origin uint64) (ntpPacket, string) {
	if len(b) < ntpPacketSize {
		return ntpPacket{}, "it is shorter than an NTP packet"
	}
	p := ntpPacket{
		leap: int(b[0] >> 6), version: int(b[0]>>3) & 7, mode: int(b[0]) & 7,
		stratum: int(b[1]), poll: int8(b[2]), precision: int8(b[3]), //nolint:gosec // G115: signed bytes, as the packet writes them
		rootDelay:      binary.BigEndian.Uint32(b[4:8]),
		rootDispersion: binary.BigEndian.Uint32(b[8:12]),
		reference:      binary.BigEndian.Uint64(b[16:24]),
		receive:        binary.BigEndian.Uint64(b[32:40]),
		transmit:       binary.BigEndian.Uint64(b[40:48]),
	}
	copy(p.referenceID[:], b[12:16])
	switch {
	case binary.BigEndian.Uint64(b[24:32]) != origin:
		return p, "its origin timestamp is not the request's"
	case p.mode != ntpModeServer && p.mode != ntpModeBroadcast:
		return p, "it is not a server's reply (mode 4 or 5)"
	case p.version != 3 && p.version != 4:
		return p, "it is of an NTP version other than 3 or 4"
	case p.stratum == 0:
		// A Kiss-o'-Death's timestamps mean nothing (RFC 4330 § 8), and
		// some servers leave them 0.
	case p.transmit == 0:
		return p, "it has no transmit timestamp"
	case p.receive == 0:
		return p, "it has no receive timestamp"
	}
	return p, ""
}

// ntpKissCodes are the Kiss-o'-Death codes of RFC 5905 (7.4), with what
// each says. A code among them is shown to a probe's caller; any other is a
// value of the answer, and withheld.
var ntpKissCodes = map[string]string{
	"ACST": "the association belongs to an anycast server",
	"AUTH": "server authentication failed",
	"AUTO": "autokey sequence failed",
	"BCST": "the association belongs to a broadcast server",
	"CRYP": "cryptographic authentication or identification failed",
	"DENY": "access denied by remote server",
	"DROP": "lost peer in symmetric mode",
	"RSTR": "access denied due to local policy",
	"INIT": "the association has not yet synchronized for the first time",
	"MCST": "the association belongs to a dynamically discovered server",
	"NKEY": "no key found",
	"RATE": "rate exceeded: the server asks to be asked less often",
	"RMOT": "alteration of association from a remote host running ntpdc",
	"STEP": "a step change in system time has occurred, but the association has not yet resynchronized",
}

// ntpServerFailure is the failure of a reply whose server does not keep the
// time: a Kiss-o'-Death, an unsynchronised server, a stratum no server has.
func ntpServerFailure(address ntpAddress, p ntpPacket) error {
	switch {
	case p.stratum == 0:
		code := strings.TrimRight(string(p.referenceID[:]), "\x00")
		if meaning, known := ntpKissCodes[code]; known {
			return model.Errorf("%s answered a Kiss-o'-Death, %s: %s", address.hostPort, model.Bare(code).ForCaller(code), meaning)
		}
		if p.leap == ntpUnsynchronised && code == "" {
			return ntpAlarm(address)
		}
		return model.Errorf("%s answered a Kiss-o'-Death, %s, a code RFC 5905 does not list", address.hostPort, model.Quoted(code))
	case p.leap == ntpUnsynchronised:
		return ntpAlarm(address)
	case p.stratum == ntpStratumUnsynchronised:
		return fmt.Errorf("%s is not synchronised: its stratum is 16", address.hostPort)
	case p.stratum > ntpStratumUnsynchronised:
		return model.Errorf("%s answered stratum %s, which no server has; a stratum is from 1 to 16", address.hostPort, model.Bare(strconv.Itoa(p.stratum)))
	}
	return nil
}

// ntpAlarm is the failure of a server whose leap indicator is 3.
func ntpAlarm(address ntpAddress) error {
	return fmt.Errorf("%s is not synchronised: its leap indicator is 3, the alarm condition", address.hostPort)
}

// ntpDescribe is the document of a reply to a request sent at wall by the
// exporter's clock, which came elapsed later by the monotonic clock.
//
// The four timestamps of RFC 5905 are t1, the request sent, and t4, the
// reply received, of the exporter's clock, and t2, the request received,
// and t3, the reply sent, of the server's. The offset is ((t2-t1)+(t3-t4))/2
// and the delay (t4-t1)-(t3-t2), each difference worked out in the 64-bit
// timestamps as a signed number (ntpDifference), so that one across the
// end of an NTP era, as in 2036, is the small number it is.
func ntpDescribe(p ntpPacket, wall time.Time, elapsed time.Duration) ntpDocument {
	t1 := ntpTimestamp(wall)
	t4 := t1 + ntpDuration(elapsed)
	doc := ntpDocument{
		OffsetSeconds: (ntpDifference(p.receive, t1) + ntpDifference(p.transmit, t4)) / 2,
		DelaySeconds:  ntpDelay(ntpDifference(t4, t1) - ntpDifference(p.transmit, p.receive)),
		Version:       p.version, LeapIndicator: p.leap, Stratum: p.stratum,
		Precision: int(p.precision), PrecisionSeconds: math.Ldexp(1, int(p.precision)),
		Poll: int(p.poll), PollSeconds: math.Ldexp(1, int(p.poll)),
		RootDelaySeconds:      float64(p.rootDelay) / (1 << 16),
		RootDispersionSeconds: float64(p.rootDispersion) / (1 << 16),
		ReferenceID:           ntpReferenceID(p.stratum, p.referenceID),
	}
	transmit := ntpTime(p.transmit, wall)
	doc.TransmitTime, doc.TransmitTimeRFC3339 = ntpUnixSeconds(transmit), transmit.UTC().Format(time.RFC3339Nano)
	// A reference timestamp of 0 is one the server has not set.
	if p.reference != 0 {
		reference := ntpTime(p.reference, wall)
		doc.ReferenceTime, doc.ReferenceTimeRFC3339 = ntpUnixSeconds(reference), reference.UTC().Format(time.RFC3339Nano)
	}
	return doc
}

// ntpDelay is the round trip without the time the server held the
// request, never below 0. A server whose clock reads coarser than the
// round trip, such as one of precision -6 (15.6ms) on a LAN, can say it
// held the request longer than the round trip took, and the difference is
// then below 0, which no delay is. RFC 5905 (A.5.1.1) floors it at the
// precision of the local clock; the exporter's reads to the nanosecond, so
// the floor is 0.
func ntpDelay(delay float64) float64 { return math.Max(delay, 0) }

// ntpReferenceID is the reference id as text. For stratum 1 it is the code
// of the server's reference clock, such as GPS, when it is printable ASCII,
// and its bytes in hexadecimal otherwise. For a higher stratum it is the
// IPv4 address of the server's own server, or, for one over IPv6, the first
// four bytes of a hash of its address, which reads the same way.
func ntpReferenceID(stratum int, id [4]byte) string {
	if stratum != 1 {
		return net.IPv4(id[0], id[1], id[2], id[3]).String()
	}
	code := strings.TrimRight(string(id[:]), "\x00")
	for i := 0; i < len(code); i++ {
		if code[i] < 0x20 || code[i] > 0x7e {
			return fmt.Sprintf("0x%x", id[:])
		}
	}
	return code
}

// ntpTimestamp is t as a 64-bit NTP timestamp: seconds since 1900 in its
// era, which is all the timestamp holds, and the fraction of a second.
func ntpTimestamp(t time.Time) uint64 {
	seconds := uint64(t.Unix() + ntpEraOffset)                       //nolint:gosec // G115: wraps to the era, as the timestamp does
	fraction := (uint64(t.Nanosecond()) << 32) / uint64(time.Second) //nolint:gosec // G115: 0 to 999999999
	return seconds<<32 | fraction
}

// ntpDuration is d as an NTP timestamp counts it.
func ntpDuration(d time.Duration) uint64 {
	return uint64((d.Nanoseconds() / int64(time.Second) << 32) + ((d.Nanoseconds() % int64(time.Second)) << 32 / int64(time.Second))) //nolint:gosec // G115: a round trip, never negative
}

// ntpDifference is a-b in seconds, the timestamps' difference read as a
// signed number: right across the end of an era whenever the two are
// within 68 years of each other.
func ntpDifference(a, b uint64) float64 {
	return float64(int64(a-b)) / (1 << 32) //nolint:gosec // G115: read as signed on purpose (RFC 5905)
}

// ntpTime is the time of an NTP timestamp, of whichever era puts it within
// 68 years of pivot.
func ntpTime(ts uint64, pivot time.Time) time.Time {
	d := int64(ts - ntpTimestamp(pivot)) //nolint:gosec // G115: read as signed on purpose (RFC 5905)
	seconds, fraction := d>>32, d&(1<<32-1)
	return pivot.Add(time.Duration(seconds)*time.Second + time.Duration((fraction*int64(time.Second))>>32))
}

// ntpUnixSeconds is t as Unix seconds with their fraction.
func ntpUnixSeconds(t time.Time) float64 {
	return float64(t.Unix()) + float64(t.Nanosecond())/float64(time.Second)
}
