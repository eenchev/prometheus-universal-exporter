package chrony

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// reply is what the stand-in chronyd answers a command with: a reply of
// replyType carrying data, or of status; drop leaves the command
// unanswered, and before are datagrams sent ahead of the reply, given the
// command as it came.
type reply struct {
	replyType, status uint16
	data              []byte
	drop              bool
	version           byte
	before            func(request []byte) [][]byte
}

// standIn is a stand-in chronyd: it answers each command it is sent as
// answer says, after checking that the command is padded to its reply's
// length, as chronyd does (STT_BADPKTLENGTH otherwise), and counts the
// commands by code.
type standIn struct {
	addr   string
	socket string
	answer func(code uint16, data []byte) reply

	mu       sync.Mutex
	commands map[uint16]int
	attempts []uint16
	// from are the addresses the commands came from.
	from []string
}

// leastLength is how long chronyd requires each command the type sends to
// be: as long as its reply (pktlength.c).
var leastLength = map[uint16]int{14: 32, 15: 76, 33: 104, 34: 84, 54: 196, 65: 284}

// newStandIn starts a stand-in chronyd on a UDP port of 127.0.0.1, or, with
// unix, on a Unix datagram socket of a directory of its own.
func newStandIn(t *testing.T, unix bool, answer func(code uint16, data []byte) reply) *standIn {
	t.Helper()
	s := &standIn{answer: answer, commands: map[uint16]int{}}
	var conn net.PacketConn
	var err error
	if unix {
		s.socket = filepath.Join(shortDir(t), "chronyd.sock")
		conn, err = net.ListenUnixgram("unixgram", &net.UnixAddr{Name: s.socket, Net: "unixgram"})
		s.addr = "localhost"
	} else {
		conn, err = net.ListenPacket("udp", "127.0.0.1:0")
		if err == nil {
			s.addr = conn.LocalAddr().String()
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			request := append([]byte(nil), buf[:n]...)
			code := binary.BigEndian.Uint16(request[4:])
			s.mu.Lock()
			s.commands[code]++
			s.attempts = append(s.attempts, binary.BigEndian.Uint16(request[6:]))
			s.from = append(s.from, from.String())
			s.mu.Unlock()
			r := s.answer(code, request[requestHeader:])
			if len(request) < leastLength[code] {
				r = reply{status: 19}
			}
			if r.before != nil {
				for _, d := range r.before(request) {
					_, _ = conn.WriteTo(d, from)
				}
			}
			if r.drop {
				continue
			}
			_, _ = conn.WriteTo(replyTo(request, r), from)
		}
	}()
	return s
}

// shortDir is a directory of the test's own whose path is short: a Unix
// socket's path holds at most 104 bytes on macOS, which the test's
// temporary directory, named after the test, may pass.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "chr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// count is how many commands of code the stand-in was sent.
func (s *standIn) count(code uint16) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commands[code]
}

// replyTo is the datagram of r answering request.
func replyTo(request []byte, r reply) []byte {
	b := make([]byte, replyHeader+len(r.data))
	b[0], b[1] = protocolVersion, pktReply
	if r.version != 0 {
		b[0] = r.version
	}
	copy(b[4:6], request[4:6])
	binary.BigEndian.PutUint16(b[6:], max(r.replyType, 1))
	binary.BigEndian.PutUint16(b[8:], r.status)
	copy(b[16:20], request[8:12])
	copy(b[replyHeader:], r.data)
	return b
}

// float is x as chrony's 32-bit floating-point number
// (UTI_FloatHostToNetwork), for the values of the tests.
func float(x float64) []byte {
	var word uint32
	if x != 0 {
		neg := x < 0
		x = math.Abs(x)
		exp := int32(math.Floor(math.Log2(x))) + 1
		coef := int32(x*math.Ldexp(1, int(25-exp)) + 0.5)
		for coef > 1<<24-1 {
			coef >>= 1
			exp++
		}
		if neg {
			coef = -coef & (1<<25 - 1)
		}
		word = uint32(exp&0x7f)<<25 | uint32(coef) // #nosec G115 -- a test's
	}
	return binary.BigEndian.AppendUint32(nil, word)
}

// ipv4 is an IPAddr of an IPv4 address. refclock is the IPAddr chronyd
// writes of a reference clock in SOURCE_DATA, its reference id as an IPv4
// address (RCL_ReportSource), and unresolved the one of an NTP source whose
// name is not resolved yet, of the id family.
func ipv4(a, b, c, d byte) []byte {
	out := make([]byte, 20)
	copy(out, []byte{a, b, c, d})
	binary.BigEndian.PutUint16(out[16:], ipFamilyInet4)
	return out
}

func refclock(id string) []byte {
	out := make([]byte, 20)
	copy(out, id)
	binary.BigEndian.PutUint16(out[16:], ipFamilyInet4)
	return out
}

func unresolved(id uint32) []byte {
	out := make([]byte, 20)
	binary.BigEndian.PutUint32(out, id)
	binary.BigEndian.PutUint16(out[16:], ipFamilyID)
	return out
}

// concat is the bytes of parts in order.
func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func u16(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }
func u32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

// trackingReply is a stratum 3 chronyd synchronised to 192.0.2.7, its
// clock 2^-12 seconds slow, at 1700000000.5. Its numbers are of a few
// binary digits, which chrony's floating-point numbers hold exactly.
func trackingReply() reply {
	return reply{replyType: 5, data: concat(
		u32(0xC0000207), ipv4(192, 0, 2, 7), u16(3), u16(0),
		u32(0), u32(1700000000), u32(500000000),
		float(0.000244140625), float(-0.0001220703125), float(0.00048828125), float(-12.5), float(0.001953125), float(0.25),
		float(0.0078125), float(0.00390625), float(64),
	)}
}

// chronyd is the answer of a chronyd of two sources: 192.0.2.7, selected,
// named ntp.example.com, and a GPS reference clock; and of its server
// statistics in the reply of chrony 4.4.
func chronyd(code uint16, data []byte) reply {
	switch code {
	case 33:
		return trackingReply()
	case 14:
		return reply{replyType: 2, data: u32(2)}
	case 15:
		if binary.BigEndian.Uint32(data) == 0 {
			return reply{replyType: 3, data: concat(ipv4(192, 0, 2, 7), u16(6), u16(2), u16(0), u16(0), u16(0), u16(0o377), u32(17), float(0.00048828125), float(0.000244140625), float(0.015625))}
		}
		return reply{replyType: 3, data: concat(refclock("GPS"), u16(4), u16(0), u16(4), u16(2), u16(0), u16(0o17), u32(math.MaxUint32), float(0), float(0), float(0))}
	case 34:
		if binary.BigEndian.Uint32(data) == 0 {
			return reply{replyType: 6, data: concat(u32(0xC0000207), ipv4(192, 0, 2, 7), u32(12), u32(5), u32(640), float(0.0001220703125), float(-0.5), float(1.5), float(0.000244140625), float(0.0009765625))}
		}
		return reply{replyType: 6, data: concat(u32(0x47505300), make([]byte, 20), u32(0), u32(0), u32(0), float(4), float(0), float(2000), float(0), float(0))}
	case 65:
		return reply{replyType: 19, data: append([]byte("ntp.example.com"), make([]byte, 256-15)...)}
	case 54:
		var counters []byte
		for i := range 21 {
			counters = binary.BigEndian.AppendUint64(counters, uint64(i+1)*1000)
		}
		return reply{replyType: 25, data: counters}
	}
	return reply{status: 3}
}

// collector is a chrony collector of reads, over socket when it is set,
// validated.
func collector(t *testing.T, socket string, reads ...string) *model.Collector {
	t.Helper()
	c := &model.Collector{Name: "chrony", Request: model.RequestConfig{Type: fetch.RequestTypeChrony, UnixSocket: socket, Own: ChronyConfig{Reports: reads}}}
	if len(reads) == 0 {
		c.Request.Own = ChronyConfig{}
	}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// scrape scrapes target with c within timeout and decodes its document.
func scrape(t *testing.T, c *model.Collector, target string, timeout time.Duration) (map[string]any, error) {
	t.Helper()
	resp, err := fetch.FetchCollector(context.Background(), target, c, fetch.RequestOverrides{Timeout: timeout}, nil)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatal(err)
	}
	return doc, nil
}

// requireFields fails unless each field of want is the document's, as JSON
// has it.
func requireFields(t *testing.T, what string, got any, want map[string]any) {
	t.Helper()
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("%s is %v, not an object", what, got)
	}
	for key, value := range want {
		if m[key] != value {
			t.Errorf("%s.%s is %#v, want %#v", what, key, m[key], value)
		}
	}
}

// A scrape over UDP asks chronyd for its tracking, its sources with the
// names of the NTP ones and their statistics, and answers them as one
// document in seconds, named as chronyc names them; a reference clock is
// named by its reference id, and a source never sampled has no
// since_sample_seconds.
func TestAChronyScrapeReadsTrackingSourcesAndStatistics(t *testing.T) {
	s := newStandIn(t, false, chronyd)
	doc, err := scrape(t, collector(t, "", "tracking", "sources", "sourcestats"), s.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	requireFields(t, "tracking", doc["tracking"], map[string]any{
		"reference_id": "C0000207", "reference_name": "192.0.2.7", "address": "192.0.2.7", "stratum": 3.0,
		"leap_status": 0.0, "leap_status_name": "normal", "synchronised": true,
		"reference_time": 1700000000.5, "reference_time_rfc3339": "2023-11-14T22:13:20.5Z",
		"system_time_seconds": 0.000244140625, "last_offset_seconds": -0.0001220703125, "rms_offset_seconds": 0.00048828125,
		"frequency_ppm": -12.5, "residual_frequency_ppm": 0.001953125, "skew_ppm": 0.25,
		"root_delay_seconds": 0.0078125, "root_dispersion_seconds": 0.00390625, "update_interval_seconds": 64.0,
	})
	sources, _ := doc["sources"].([]any)
	if len(sources) != 2 {
		t.Fatalf("sources %v", doc["sources"])
	}
	requireFields(t, "sources[0]", sources[0], map[string]any{
		"address": "192.0.2.7", "name": "ntp.example.com", "mode": "server", "mode_symbol": "^", "state": "selected",
		"state_symbol": "*", "selected": true, "stratum": 2.0, "poll": 6.0, "poll_seconds": 64.0, "reachability": 255.0,
		"reachability_octal": "377", "since_sample_seconds": 17.0, "original_offset_seconds": 0.00048828125,
		"offset_seconds": 0.000244140625, "error_seconds": 0.015625,
	})
	requireFields(t, "sources[1]", sources[1], map[string]any{"address": "", "name": "GPS", "mode": "refclock", "mode_symbol": "#", "state": "unselected", "state_symbol": "+", "since_sample_seconds": nil, "reachability_octal": "17"})
	stats, _ := doc["sourcestats"].([]any)
	if len(stats) != 2 {
		t.Fatalf("sourcestats %v", doc["sourcestats"])
	}
	requireFields(t, "sourcestats[0]", stats[0], map[string]any{
		"reference_id": "C0000207", "address": "192.0.2.7", "name": "ntp.example.com", "samples": 12.0, "runs": 5.0,
		"span_seconds": 640.0, "std_dev_seconds": 0.0001220703125, "residual_frequency_ppm": -0.5, "skew_ppm": 1.5,
		"offset_seconds": 0.000244140625, "offset_error_seconds": 0.0009765625,
	})
	requireFields(t, "sourcestats[1]", stats[1], map[string]any{"address": "", "name": "GPS", "skew_ppm": 2000.0})
	if _, has := doc["serverstats"]; has {
		t.Error("the document has serverstats, which were not read")
	}
	// The name of a source is asked once a scrape.
	if n := s.count(65); n != 1 {
		t.Errorf("NTP_SOURCE_NAME was asked %d times", n)
	}
}

// Over request.unix_socket the scrape goes to chronyd's socket, the target
// naming the service; serverstats, which chronyd answers there alone, are
// read, of chrony 4.4's 64-bit counters or an older chronyd's 32-bit ones;
// and the socket the exporter bound to be answered, beside chronyd's, where
// a chronyd outside the exporter's container sees it too, is removed.
func TestAChronyScrapeOverTheUnixSocketReadsServerStatistics(t *testing.T) {
	s := newStandIn(t, true, chronyd)
	tmp := filepath.Dir(s.socket)
	doc, err := scrape(t, collector(t, s.socket, "serverstats"), "localhost", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	requireFields(t, "serverstats", doc["serverstats"], map[string]any{"ntp_hits": 1000.0, "nke_hits": 2000.0, "cmd_hits": 3000.0, "log_drops": 7000.0, "ntp_hw_tx_timestamps": 17000.0})
	s.mu.Lock()
	from := slices.Clone(s.from)
	s.mu.Unlock()
	if len(from) != 1 || filepath.Dir(from[0]) != tmp || !strings.HasPrefix(filepath.Base(from[0]), "pue-chrony-") {
		t.Errorf("the commands came from %v, want a socket beside chronyd's in %s", from, tmp)
	}
	if len(doc) != 2 {
		t.Errorf("the document has more than serverstats: %v", doc)
	}
	old := newStandIn(t, true, func(code uint16, data []byte) reply {
		return reply{replyType: 24, data: concat(u32(1), u32(2), u32(3), u32(4), u32(5), u32(6), u32(7), u32(8), u32(9), u32(10), u32(11))}
	})
	doc, err = scrape(t, collector(t, old.socket, "serverstats"), "localhost", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	requireFields(t, "serverstats", doc["serverstats"], map[string]any{"ntp_hits": 1.0, "ntp_drops": 4.0, "ntp_span_seconds": 11.0})
	if _, has := doc["serverstats"].(map[string]any)["ntp_hw_rx_timestamps"]; has {
		t.Error("an older chronyd's statistics have a counter it does not keep")
	}
	left, _ := filepath.Glob(filepath.Join(tmp, "pue-chrony-*.sock"))
	left2, _ := filepath.Glob(filepath.Join(filepath.Dir(old.socket), "pue-chrony-*.sock"))
	left = append(left, left2...)
	if len(left) > 0 {
		t.Errorf("the exporter's sockets are left: %v", left)
	}
}

// A datagram that is not the reply to the command, of another sequence
// number or command, shorter than a reply, or no reply, is ignored, and the
// scrape takes the reply that comes after it. A command unanswered within a
// second is sent again, its attempt counted up, and counted.
func TestAChronyScrapeIgnoresWhatIsNotItsReplyAndSendsAgain(t *testing.T) {
	var once sync.Once
	s := newStandIn(t, false, func(code uint16, data []byte) reply {
		r := chronyd(code, data)
		dropped := false
		once.Do(func() { dropped = true })
		r.drop = dropped
		r.before = func(request []byte) [][]byte {
			other := append([]byte(nil), request...)
			other[8] ^= 0xff
			command := append([]byte(nil), request...)
			binary.BigEndian.PutUint16(command[4:], 14)
			notReply := replyTo(request, trackingReply())
			notReply[1] = pktRequest
			return [][]byte{replyTo(other, trackingReply()), replyTo(command, trackingReply()), {6, 2, 0}, notReply}
		}
		return r
	})
	counts := &fetch.TypeCounts{}
	ctx, trace := fetch.WithRequestTrace(fetch.WithTypeCounts(context.Background(), counts))
	resp, err := fetch.FetchCollector(ctx, s.addr, collector(t, ""), fetch.RequestOverrides{Timeout: 10 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resp.Body), `"stratum":3`) {
		t.Errorf("the document %s", resp.Body)
	}
	if got := counts.Counted(); got[fetch.TypeCount{Suffix: "requests_total"}] != 2 || got[fetch.TypeCount{Suffix: "resends_total"}] != 1 {
		t.Errorf("counted %v", got)
	}
	// The command is one request of the trace, which says it was sent
	// twice, in its outcome and as a fact.
	if requests := trace.Requests(); len(requests) != 1 || !strings.HasSuffix(requests[0].Outcome, "(sent 2 times)") {
		t.Errorf("traced %+v", requests)
	} else {
		fetchtest.RequireFacts(t, "TRACKING", fetchtest.FactsOf(t, requests[0]), map[string]string{"chrony.request.resend_count": "1", "chrony.stratum": "3", "chrony.system_time_seconds": "0.000244140625"})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.attempts) != 2 || s.attempts[0] != 0 || s.attempts[1] != 1 {
		t.Errorf("attempts %v, want 0 then 1", s.attempts)
	}
}

// A scrape fails saying why: chronyd's refusal with its status, a reply in
// another protocol version, a reply too short for its type, and no reply
// before the deadline, which says how many datagrams were ignored and that
// chronyd drops the commands of hosts its cmdallow does not let in.
func TestAChronyScrapeFailsSayingWhy(t *testing.T) {
	for want, answer := range map[string]func(uint16, []byte) reply{
		"refused TRACKING with status 2: it is not authorised": func(uint16, []byte) reply { return reply{status: 2} },
		"in protocol version 5":                                func(uint16, []byte) reply { r := trackingReply(); r.version = 5; return r },
		"with 8 bytes of data, fewer than its reply of type 5 holds, 76": func(uint16, []byte) reply {
			return reply{replyType: 5, data: make([]byte, 8)}
		},
		"with a reply of type 9, which the exporter does not read": func(uint16, []byte) reply { return reply{replyType: 9, data: make([]byte, 80)} },
		"sent 1 time, before the deadline; 1 datagram was ignored, as its sequence number is not the command's: context deadline exceeded": func(uint16, []byte) reply {
			return reply{drop: true, before: func(request []byte) [][]byte {
				other := append([]byte(nil), request...)
				other[11]++
				return [][]byte{replyTo(other, trackingReply())}
			}}
		},
	} {
		// Under a second, so a command unanswered is not sent again.
		s := newStandIn(t, false, answer)
		_, err := scrape(t, collector(t, ""), s.addr, 900*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err %v, want %q", err, want)
		}
	}
	s := newStandIn(t, false, func(uint16, []byte) reply { return reply{drop: true} })
	_, err := scrape(t, collector(t, ""), s.addr, 300*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "cmdallow") || strings.Contains(err.Error(), "ignored") {
		t.Errorf("err %v", err)
	}
}

// A source chronyd no longer has when it is asked, as when its sources
// change during the scrape, is left out.
func TestAChronySourceGoneDuringTheScrapeIsLeftOut(t *testing.T) {
	s := newStandIn(t, false, func(code uint16, data []byte) reply {
		if code == 15 && binary.BigEndian.Uint32(data) == 1 {
			return reply{status: 4}
		}
		return chronyd(code, data)
	})
	doc, err := scrape(t, collector(t, "", "sources"), s.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if sources, _ := doc["sources"].([]any); len(sources) != 1 {
		t.Errorf("sources %v", doc["sources"])
	}
}

// A collector's keys are checked: reads of tracking, sources, sourcestats
// and serverstats, tracking when left out, each once, and serverstats with
// request.unix_socket alone, which is an absolute path.
func TestChronyConfigurationRules(t *testing.T) {
	c := collector(t, "")
	if got := chronyRequest(c).Reports; len(got) != 1 || got[0] != "tracking" {
		t.Errorf("reads %v, want tracking", got)
	}
	for want, c := range map[string]*model.Collector{
		"request.reports is empty":                                     {Request: model.RequestConfig{Own: ChronyConfig{Reports: []string{}}}},
		`request.reports has "clients"`:                                {Request: model.RequestConfig{Own: ChronyConfig{Reports: []string{"clients"}}}},
		"request.reports lists sources twice":                          {Request: model.RequestConfig{Own: ChronyConfig{Reports: []string{"sources", "sources"}}}},
		"serverstats, which chronyd answers over its":                  {Request: model.RequestConfig{Own: ChronyConfig{Reports: []string{"serverstats"}}}},
		"request.unix_socket \"chronyd.sock\" is not an absolute path": {Request: model.RequestConfig{UnixSocket: "chronyd.sock"}},
	} {
		c.Name = "chrony"
		c.Request.Type = fetch.RequestTypeChrony
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err %v, want %q", err, want)
		}
	}
}

// A target is host, host:port or chrony://host:port, port 323 when it names
// none; the url label is chrony://host:port, or unix:// and the socket's
// path over request.unix_socket, whose target names the service. The
// address that stands for a discovered one when a discovered_targets entry
// is checked at load is a target.
func TestChronyTargets(t *testing.T) {
	c := collector(t, "")
	for target, refused := range map[string]bool{
		"localhost": false, "127.0.0.1:323": false, "chrony://[::1]:3323": false, "192.0.2.1:9100": false,
		"": true, "http://localhost": true, "localhost:0": true, "host:port": true,
	} {
		if err := fetch.CheckTarget(c, target, false); (err != nil) != refused {
			t.Errorf("target %q: %v", target, err)
		}
	}
	if label, _ := (chronyRequester{}).Label("localhost", c, fetch.RequestOverrides{}); label != "chrony://localhost:323" {
		t.Errorf("label %q", label)
	}
	if label, _ := (chronyRequester{}).Label("localhost", collector(t, "/run/chrony/chronyd.sock"), fetch.RequestOverrides{}); label != "unix:///run/chrony/chronyd.sock" {
		t.Errorf("label %q", label)
	}
}

// The target lists are kept before anything is sent: to the name and
// address of a target over UDP, and to the name of the service over the
// Unix socket, which is never looked up.
func TestAChronyCollectorKeepsToItsTargetLists(t *testing.T) {
	s := newStandIn(t, false, chronyd)
	c := collector(t, "")
	c.Request.DeniedTargets = []string{"127.0.0.0/8"}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	if _, err := scrape(t, c, s.addr, 5*time.Second); !errors.Is(err, fetch.ErrTargetRefused) {
		t.Errorf("err %v, want a refusal", err)
	}
	unix := newStandIn(t, true, chronyd)
	c = collector(t, unix.socket)
	c.Request.AllowedTargets = []string{"chronyd"}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	if _, err := scrape(t, c, "localhost", 5*time.Second); !errors.Is(err, fetch.ErrTargetRefused) {
		t.Errorf("err %v, want a refusal", err)
	}
	fetchtest.RequireRefusalTraced(t, c, "localhost", http.MethodConnect, "chrony://localhost:323")
	if _, err := scrape(t, c, "chronyd", 5*time.Second); err != nil {
		t.Errorf("err %v", err)
	}
	if n := s.count(33) + unix.count(33); n != 1 {
		t.Errorf("chronyd was sent %d commands, want the allowed scrape's alone", n)
	}
}

// A scrape's trace, a debug run's timeline and an exported trip's spans,
// shows each command as a request of its own, with what chronyd answered;
// tracking tells the stratum and the system time's offset, and
// N_SOURCES how many sources chronyd has.
func TestAChronyScrapesTraceShowsEachCommand(t *testing.T) {
	s := newStandIn(t, false, chronyd)
	requests := fetchtest.SpanTracedRequests(t, collector(t, "", "tracking", "sources"), s.addr)
	url := "chrony://" + s.addr
	var shown []string
	for _, r := range requests {
		shown = append(shown, r.Method+" "+r.URL+" "+r.Outcome)
	}
	want := []string{
		"TRACKING " + url + " stratum 3, system time 0.000244140625s, normal",
		"N_SOURCES " + url + " 2 sources",
		"SOURCE_DATA " + url + " server ntp.example.com, selected",
		"NTP_SOURCE_NAME " + url + " ntp.example.com",
		"SOURCE_DATA " + url + " refclock GPS, unselected",
	}
	if strings.Join(shown, "\n") != strings.Join(want, "\n") {
		t.Errorf("traced\n%s\nwant\n%s", strings.Join(shown, "\n"), strings.Join(want, "\n"))
	}
	fetchtest.RequireFacts(t, "TRACKING", fetchtest.FactsOf(t, requests[0]), map[string]string{"chrony.stratum": "3", "chrony.system_time_seconds": "0.000244140625"})
	fetchtest.RequireFacts(t, "N_SOURCES", fetchtest.FactsOf(t, requests[1]), map[string]string{"chrony.sources": "2"})
	// A SOURCE_DATA ends at its reply, before the NTP_SOURCE_NAME asked
	// for its outcome begins.
	if data, name := requests[2], requests[3]; data.Start().Add(data.Duration).After(name.Start()) {
		t.Errorf("SOURCE_DATA ends at %s, after NTP_SOURCE_NAME begins at %s", data.Start().Add(data.Duration), name.Start())
	}
}

// chrony's floating-point numbers read as chronyd writes them.
func TestChronyFloatsRead(t *testing.T) {
	for _, x := range []float64{0, 1, -1, 0.5, 64, -12.5, 0.00025, 1e-9, -3.0517578125e-05, 2000} {
		got := chronyFloat(float(x))
		if math.Abs(got-x) > math.Abs(x)*1e-7 {
			t.Errorf("%g read as %g", x, got)
		}
	}
}

// A chronyd before 4.0, which does not know NTP_SOURCE_NAME and answers it
// as an invalid command, has its sources named by their addresses, and is
// asked for a name once a scrape.
func TestAChronydWithoutSourceNamesNamesItsSourcesByAddress(t *testing.T) {
	s := newStandIn(t, false, func(code uint16, data []byte) reply {
		switch code {
		case 65:
			return reply{status: 3}
		case 15:
			return reply{replyType: 3, data: concat(ipv4(192, 0, 2, byte(7+binary.BigEndian.Uint32(data))), u16(6), u16(2), u16(0), u16(0), u16(0), u16(1), u32(1), float(0), float(0), float(0))}
		}
		return chronyd(code, data)
	})
	doc, err := scrape(t, collector(t, "", "sources"), s.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	sources, _ := doc["sources"].([]any)
	if len(sources) != 2 {
		t.Fatalf("sources %v", doc["sources"])
	}
	requireFields(t, "sources[0]", sources[0], map[string]any{"name": "192.0.2.7"})
	requireFields(t, "sources[1]", sources[1], map[string]any{"name": "192.0.2.8"})
	if n := s.count(65); n != 1 {
		t.Errorf("NTP_SOURCE_NAME was asked %d times", n)
	}
}

// An NTP source whose name chronyd has not resolved to an address yet, of
// an IPAddr of the id family, is left out of sources and sourcestats, as
// chronyc leaves it out; a reference clock, whose address in SOURCE_DATA is
// its reference id, is named by the id and has no name asked.
func TestAChronySourceNotResolvedYetIsLeftOut(t *testing.T) {
	s := newStandIn(t, false, func(code uint16, data []byte) reply {
		index := uint32(0)
		if len(data) >= 4 {
			index = binary.BigEndian.Uint32(data)
		}
		switch {
		case code == 14:
			return reply{replyType: 2, data: u32(3)}
		case code == 15 && index == 2:
			return reply{replyType: 3, data: concat(unresolved(1), u16(6), u16(0), u16(1), u16(0), u16(0), u16(0), u32(math.MaxUint32), float(0), float(0), float(0))}
		case code == 34 && index == 2:
			return reply{replyType: 6, data: concat(u32(0), unresolved(1), u32(0), u32(0), u32(0), float(0), float(0), float(0), float(0), float(0))}
		}
		return chronyd(code, data)
	})
	doc, err := scrape(t, collector(t, "", "sources", "sourcestats"), s.addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	sources, _ := doc["sources"].([]any)
	stats, _ := doc["sourcestats"].([]any)
	if len(sources) != 2 || len(stats) != 2 {
		t.Fatalf("sources %v, sourcestats %v", sources, stats)
	}
	requireFields(t, "sources[1]", sources[1], map[string]any{"address": "", "name": "GPS", "mode": "refclock"})
	if n := s.count(65); n != 1 {
		t.Errorf("NTP_SOURCE_NAME was asked %d times, want for the NTP source alone", n)
	}
}

// Over the Unix socket, a chronyd that never answers is one that cannot
// reach the exporter's socket, as when its directory is not mounted at the
// same path in the exporter's container, which the failure says.
func TestAnUnansweredChronySocketSaysWhereChronydAnswers(t *testing.T) {
	s := newStandIn(t, true, func(uint16, []byte) reply { return reply{drop: true} })
	_, err := scrape(t, collector(t, s.socket, "tracking"), "localhost", 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "mount chronyd's directory at the same path") || strings.Contains(err.Error(), "cmdallow") {
		t.Errorf("%v", err)
	}
}

// A port nothing listens on refuses the command, which the failure words as
// where chronyd listens; a socket that is not there says chronyd is not
// running, and leaves no socket of the exporter's behind; a scrape
// cancelled says so.
func TestAChronyScrapeThatReachesNoChronydSaysWhy(t *testing.T) {
	closed, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := closed.LocalAddr().String()
	_ = closed.Close()
	_, err = scrape(t, collector(t, ""), addr, 5*time.Second)
	if !errors.Is(err, syscall.ECONNREFUSED) || !strings.Contains(err.Error(), "chronyd listens on its command port") {
		t.Errorf("a port nothing listens on: %v", err)
	}

	dir := shortDir(t)
	_, err = scrape(t, collector(t, filepath.Join(dir, "chronyd.sock"), "tracking"), "localhost", 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "chronyd is not running") {
		t.Errorf("a socket that is not there: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("left %v behind", left)
	}

	s := newStandIn(t, false, func(uint16, []byte) reply { return reply{drop: true} })
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err = fetch.FetchCollector(ctx, s.addr, collector(t, ""), fetch.RequestOverrides{Timeout: 10 * time.Second}, nil)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "before the scrape was cancelled") {
		t.Errorf("a scrape cancelled: %v", err)
	}
}
