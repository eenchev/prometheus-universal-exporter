package websocket

import (
	"bufio"
	"context"
	"crypto/sha1" //nolint:gosec // RFC 6455's handshake
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// wsFrame is a frame the server of the tests sends.
type wsFrame struct {
	first   byte // FIN and the opcode
	payload string
}

// wsServer is a WebSocket server as the tests need one: it answers the
// handshake, with status, accept and protocol when they are set in place
// of its own, sends frames, echoes each text message it is sent when echo
// is set, and keeps the handshake's request and the frames it was sent.
type wsServer struct {
	*testutil.TCPStub
	mu       sync.Mutex
	status   int
	accept   string
	protocol string
	frames   []wsFrame
	banner   string
	echo     bool
	// closeAfter closes the connection once the frames are sent.
	closeAfter bool
	request    *http.Request
	// got is the opcode and the payload of each frame it was sent, and
	// whether every one was masked.
	got    []wsFrame
	masked bool
}

func newWSServer(t *testing.T, secure bool) *wsServer {
	t.Helper()
	s := &wsServer{masked: true}
	if secure {
		s.TCPStub = testutil.NewTLSTCPStub(t, s.serve)
	} else {
		s.TCPStub = testutil.NewTCPStub(t, s.serve)
	}
	return s
}

func wsWrite(conn net.Conn, f wsFrame) {
	out := []byte{f.first}
	switch n := len(f.payload); {
	case n < 126:
		out = append(out, byte(n))
	case n < 1<<16:
		out = binary.BigEndian.AppendUint16(append(out, 126), uint16(n))
	default:
		out = binary.BigEndian.AppendUint64(append(out, 127), uint64(n))
	}
	_, _ = conn.Write(append(out, f.payload...))
}

func (s *wsServer) serve(conn net.Conn) {
	reader := bufio.NewReader(conn)
	request, err := http.ReadRequest(reader)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.request = request
	status, accept, protocol, closeAfter, banner := s.status, s.accept, s.protocol, s.closeAfter, s.banner
	frames := append([]wsFrame(nil), s.frames...)
	s.mu.Unlock()
	if banner != "" {
		// What is no HTTP server says its own first line and waits.
		_, _ = io.WriteString(conn, banner)
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	if status != 0 {
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d Nope\r\nContent-Length: 0\r\n\r\n", status)
		return
	}
	if accept == "" {
		sum := sha1.Sum([]byte(request.Header.Get("Sec-WebSocket-Key") + webSocketGUID)) //nolint:gosec // as above
		accept = base64.StdEncoding.EncodeToString(sum[:])
	}
	answer := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: WebSocket\r\nConnection: keep-alive, Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n"
	if protocol != "" {
		answer += "Sec-WebSocket-Protocol: " + protocol + "\r\n"
	}
	_, _ = io.WriteString(conn, answer+"\r\n")
	for _, f := range frames {
		wsWrite(conn, f)
	}
	if closeAfter {
		return
	}
	for {
		head := make([]byte, 2)
		if _, err := io.ReadFull(reader, head); err != nil {
			return
		}
		length := int(head[1] & 0x7f)
		if length == 126 {
			wide := make([]byte, 2)
			_, _ = io.ReadFull(reader, wide)
			length = int(binary.BigEndian.Uint16(wide))
		}
		mask := make([]byte, 4)
		if head[1]&0x80 != 0 {
			_, _ = io.ReadFull(reader, mask)
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return
		}
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
		s.mu.Lock()
		s.got = append(s.got, wsFrame{head[0], string(payload)})
		s.masked = s.masked && head[1]&0x80 != 0
		echo := s.echo
		s.mu.Unlock()
		switch head[0] & 0x0f {
		case wsText:
			if echo {
				wsWrite(conn, wsFrame{0x80 | wsText, "echo:" + string(payload)})
			}
		case wsClose:
			return
		}
	}
}

// set changes what the server answers with, and reads what it was sent,
// under its lock.
func (s *wsServer) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// sent is the frames the server was sent, once the client's close frame
// is among them.
func (s *wsServer) sent(t *testing.T) []wsFrame {
	t.Helper()
	var got []wsFrame
	testutil.WaitFor(t, "the client's close frame", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		got = append([]wsFrame(nil), s.got...)
		return len(got) > 0 && got[len(got)-1].first == 0x80|wsClose
	})
	return got
}

func wsCollector(t *testing.T, own WebSocketConfig, change ...func(*model.RequestConfig)) *model.Collector {
	t.Helper()
	if own.ReadWindow == 0 {
		own.ReadWindow = model.Duration(10 * time.Second)
	}
	c := &model.Collector{Name: "feed", Request: model.RequestConfig{Type: fetch.RequestTypeWebSocket, Own: own}}
	for _, fn := range change {
		fn(&c.Request)
	}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// A scrape makes the opening handshake at the target's path and query,
// with the collector's headers, its bearer token and its subprotocols,
// sends its text message, a placeholder filled from the probe as an http
// body's is, in a masked frame, and answers with the first message that
// comes, as the server sent it; then it sends a close frame.
func TestAWebSocketScrapeSendsAndReadsOneMessage(t *testing.T) {
	s := newWSServer(t, false)
	s.set(func() { s.echo, s.protocol = true, "v2.feed" })
	token := testutil.WriteFile(t, "token", "tok-123\n")
	c := wsCollector(t, WebSocketConfig{SendText: `{"subscribe":{{param_channel|json}}}`, Subprotocols: []string{"v1.feed", "v2.feed"}}, func(r *model.RequestConfig) {
		r.Headers, r.BearerTokenFile = map[string]string{"X-Tenant": "{{param_tenant}}"}, token
	})
	resp, err := fetch.FetchCollector(context.Background(), "ws://"+s.Addr+"/feed/v1?depth=5", c, fetch.RequestOverrides{Params: map[string]string{"param_channel": `a"b`, "param_tenant": "acme"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != `echo:{"subscribe":"a\"b"}` || resp.Headers.Get("Sec-WebSocket-Protocol") != "v2.feed" {
		t.Errorf("the answer is %q, %v", resp.Body, resp.Headers)
	}
	var r *http.Request
	masked := false
	s.set(func() { r, masked = s.request, s.masked })
	if r.Method != http.MethodGet || r.RequestURI != "/feed/v1?depth=5" || r.Host != s.Addr || r.Header.Get("Upgrade") != "websocket" || r.Header.Get("Connection") != "Upgrade" || r.Header.Get("Sec-WebSocket-Version") != "13" {
		t.Errorf("the handshake was %s %s of %s, %v", r.Method, r.RequestURI, r.Host, r.Header)
	}
	if key, err := base64.StdEncoding.DecodeString(r.Header.Get("Sec-WebSocket-Key")); err != nil || len(key) != 16 {
		t.Errorf("the key is %q", r.Header.Get("Sec-WebSocket-Key"))
	}
	if r.Header.Get("X-Tenant") != "acme" || r.Header.Get("Authorization") != "Bearer tok-123" || r.Header.Get("Sec-WebSocket-Protocol") != "v1.feed, v2.feed" {
		t.Errorf("the handshake's headers are %v", r.Header)
	}
	got := s.sent(t)
	s.set(func() { masked = s.masked })
	if len(got) != 2 || got[0] != (wsFrame{0x80 | wsText, `{"subscribe":"a\"b"}`}) || !masked {
		t.Errorf("the server was sent %q, masked %v", got, masked)
	}
	// The label and what a log shows of the target leave the query out.
	if label, err := fetch.RequestLabelFor("ws://"+s.Addr+"/feed/v1?token=x", c, fetch.RequestOverrides{}); err != nil || label != "ws://"+s.Addr+"/feed/v1" {
		t.Errorf("the label is %q, %v", label, err)
	}
	if shown := (webSocketRequester{}).Display("ws://host.example/feed?token=x"); shown != "ws://host.example/feed?***" {
		t.Errorf("the target is shown as %q", shown)
	}
}

// With read_messages more than 1 the answer is a JSON list of the
// messages: one that came in several frames put together, a ping between
// them answered with its pong, a binary one in base64, and JSON beside the
// text that is JSON; a server that closes first is answered with what
// came.
func TestAWebSocketScrapeReadsSeveralMessages(t *testing.T) {
	s := newWSServer(t, false)
	s.set(func() {
		s.frames = []wsFrame{
			{wsText, `{"price":`},                // not final
			{0x80 | wsPing, "are you there"},     // between the frames of a message
			{0x80 | wsContinuation, `101.5}`},    // ends it
			{0x80 | wsBinary, "\x00\x01"},        // binary
			{0x80 | wsText, "plain text"},        // text that is no JSON
			{0x80 | wsText, "never read: three"}, // past read_messages
		}
	})
	c := wsCollector(t, WebSocketConfig{ReadMessages: 3})
	resp, err := fetch.FetchCollector(context.Background(), s.Addr, c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"payload":"{\"price\":101.5}","json":{"price":101.5},"binary":false},{"payload_base64":"AAE=","binary":true},{"payload":"plain text","binary":false}]`
	if string(resp.Body) != want || resp.Headers.Get("Content-Type") != "application/json" {
		t.Errorf("the answer is %s\nwant %s", resp.Body, want)
	}
	if got := s.sent(t); got[0] != (wsFrame{0x80 | wsPong, "are you there"}) {
		t.Errorf("the server was sent %q, want the ping's pong first", got)
	}
	closing := newWSServer(t, false)
	closing.set(func() { closing.frames, closing.closeAfter = []wsFrame{{0x80 | wsText, "1"}}, true })
	resp, err = fetch.FetchCollector(context.Background(), closing.Addr, wsCollector(t, WebSocketConfig{ReadMessages: 5}), fetch.RequestOverrides{}, nil)
	if err != nil || string(resp.Body) != `[{"payload":"1","json":1,"binary":false}]` {
		t.Errorf("a server that closed after one message: %s, %v", resp.Body, err)
	}
}

// No message within read_window fails a scrape that reads one, and
// answers an empty list for one that reads several; a message past the
// response limit fails the scrape as a limit exceeded.
func TestAWebSocketScrapeHoldsItsWindowAndTheResponseLimit(t *testing.T) {
	s := newWSServer(t, false)
	window := model.Duration(60 * time.Millisecond)
	_, err := fetch.FetchCollector(context.Background(), s.Addr, wsCollector(t, WebSocketConfig{ReadWindow: window}), fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "no message came from ws://"+s.Addr+"/ within request.read_window 60ms") {
		t.Errorf("err=%v, want the window named", err)
	}
	resp, err := fetch.FetchCollector(context.Background(), s.Addr, wsCollector(t, WebSocketConfig{ReadWindow: window, ReadMessages: 2}), fetch.RequestOverrides{}, nil)
	if err != nil || string(resp.Body) != "[]" {
		t.Errorf("several messages, none came: %s, %v", resp.Body, err)
	}
	// A window that ran its length is a whole answer; one that ended early
	// for the scrape's deadline is one cut short.
	for _, tc := range []struct {
		window time.Duration
		cut    bool
	}{{60 * time.Millisecond, false}, {time.Minute, true}} {
		// The handshake has to be made within the deadline.
		testutil.GrowDeadline(t, 500*time.Millisecond, func(timeout time.Duration) error {
			var cut atomic.Bool
			_, err := fetch.FetchCollector(fetch.WithCutShort(context.Background(), &cut), s.Addr, wsCollector(t, WebSocketConfig{ReadWindow: model.Duration(tc.window), ReadMessages: 2}), fetch.RequestOverrides{Timeout: timeout}, nil)
			if err != nil || cut.Load() != tc.cut {
				return fmt.Errorf("a window of %s: %w, cut short %t, want %t", tc.window, err, cut.Load(), tc.cut)
			}
			return nil
		})
	}
	s.set(func() { s.frames = []wsFrame{{0x80 | wsText, strings.Repeat("x", 70000)}} })
	limited := wsCollector(t, WebSocketConfig{})
	limited.Limits.MaxResponseBytes = 65536
	_, err = fetch.FetchCollector(context.Background(), s.Addr, limited, fetch.RequestOverrides{}, nil)
	if !errors.Is(err, model.ErrLimitExceeded) {
		t.Errorf("err=%v, want the response limit", err)
	}
}

// A handshake that is not answered as RFC 6455 has it fails the scrape:
// another status, an accept that this handshake's key does not make, a
// subprotocol that was not offered; and so does a frame a server may not
// send.
func TestAWebSocketScrapeFailsOnWhatIsNoWebSocket(t *testing.T) {
	c := wsCollector(t, WebSocketConfig{Subprotocols: []string{"v1"}})
	for name, tc := range map[string]struct {
		change func(*wsServer)
		want   string
	}{
		"status":      {func(s *wsServer) { s.status = 404 }, "the server answered HTTP status 404, not 101"},
		"login":       {func(s *wsServer) { s.status = 401 }, "the server answered HTTP status 401, not 101"},
		"no http":     {func(s *wsServer) { s.banner = "220 mail.test ESMTP\r\n" }, `the answer begins "220 mail.test ESMTP", which is no HTTP response`},
		"accept":      {func(s *wsServer) { s.accept = "bm90IGl0" }, "Sec-WebSocket-Accept is not the one this handshake's key makes"},
		"subprotocol": {func(s *wsServer) { s.protocol = "v9" }, `the server chose the subprotocol "v9"`},
		"extension":   {func(s *wsServer) { s.frames = []wsFrame{{0xC0 | wsText, "x"}} }, "a frame of an extension"},
		"orphan":      {func(s *wsServer) { s.frames = []wsFrame{{0x80 | wsContinuation, "x"}} }, "continued a message it had not begun"},
		"not utf-8":   {func(s *wsServer) { s.frames = []wsFrame{{0x80 | wsText, "\xff"}} }, "a text message that is not UTF-8"},
	} {
		s := newWSServer(t, false)
		s.set(func() { tc.change(s) })
		_, err := fetch.FetchCollector(context.Background(), s.Addr, c, fetch.RequestOverrides{}, nil)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want %q", name, err, tc.want)
		}
		if refused := errors.Is(err, fetch.ErrCredentialRefused); refused != (name == "login") {
			t.Errorf("%s: a refused credential %t: %v", name, refused, err)
		}
		// What the server said is not told to whoever called the probe.
		if told := model.CallerText(err); strings.Contains(told, "v9") || strings.Contains(told, "mail.test") {
			t.Errorf("%s: a probe's caller is told %q", name, told)
		}
	}
}

// A server that closes before any message fails a scrape of one message
// with the status and the reason of its close frame, which the probe's
// caller is not told, and at once rather than after the window.
func TestAWebSocketScrapeSaysWhyTheServerClosed(t *testing.T) {
	for payload, want := range map[string]string{
		"\x11\x31Unauthorized": `: the server closed the WebSocket with status 4401, "Unauthorized"`,
		"\x03\xf3":             ": the server closed the WebSocket with status 1011",
		"":                     ": the server closed the WebSocket",
	} {
		s := newWSServer(t, false)
		s.set(func() { s.frames = []wsFrame{{0x80 | wsClose, payload}} })
		_, err := fetch.FetchCollector(context.Background(), s.Addr, wsCollector(t, WebSocketConfig{}), fetch.RequestOverrides{}, nil)
		if err == nil || !strings.HasSuffix(err.Error(), "no message came from ws://"+s.Addr+"/"+want) {
			t.Errorf("a close of %q: %v, want %q", payload, err, want)
		}
		if told := model.CallerText(err); strings.Contains(told, "Unauthorized") {
			t.Errorf("a probe's caller is told %q", told)
		}
	}
}

// A scrape of several messages that got none answers an empty list when the
// server closed in order, and fails, saying why, when it closed for an error
// or without a close frame.
func TestAWebSocketListIsNotEmptyForAnErrorsClose(t *testing.T) {
	for name, tc := range map[string]struct {
		frames []wsFrame
		want   string
	}{
		"in order":           {frames: []wsFrame{{0x80 | wsClose, "\x03\xe8"}}},
		"going away":         {frames: []wsFrame{{0x80 | wsClose, "\x03\xe9bye"}}},
		"no status":          {frames: []wsFrame{{0x80 | wsClose, ""}}},
		"an error":           {frames: []wsFrame{{0x80 | wsClose, "\x03\xf0no token"}}, want: `: the server closed the WebSocket with status 1008, "no token"`},
		"without a close":    {want: ": the server closed the WebSocket"},
		"after a message":    {frames: []wsFrame{{0x80 | wsText, "1"}, {0x80 | wsClose, "\x03\xf3"}}},
		"a message, no more": {frames: []wsFrame{{0x80 | wsText, "1"}}},
	} {
		s := newWSServer(t, false)
		s.set(func() { s.frames, s.closeAfter = tc.frames, true })
		resp, err := fetch.FetchCollector(context.Background(), s.Addr, wsCollector(t, WebSocketConfig{ReadMessages: 3}), fetch.RequestOverrides{}, nil)
		if tc.want != "" {
			if err == nil || !strings.HasSuffix(err.Error(), "no message came from ws://"+s.Addr+"/"+tc.want) {
				t.Errorf("%s: %v, want %q", name, err, tc.want)
			}
			continue
		}
		want := "[]"
		if tc.frames[0].payload == "1" {
			want = `[{"payload":"1","json":1,"binary":false}]`
		}
		if err != nil || string(resp.Body) != want {
			t.Errorf("%s: %v, want %s", name, err, want)
		}
	}
}

// A server whose answer to the handshake never ends its headers is given
// up on at 64 KiB of them, long before the scrape's deadline.
func TestAWebSocketScrapeGivesUpOnHeadersWithoutEnd(t *testing.T) {
	stub := testutil.NewTCPStub(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\n")
		line := []byte("X-Padding: " + strings.Repeat("x", 1000) + "\r\n")
		for {
			if _, err := conn.Write(line); err != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	start := time.Now()
	_, err := fetch.FetchCollector(ctx, stub.Addr, wsCollector(t, WebSocketConfig{}), fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "the answer's headers are longer than 65536 bytes") || time.Since(start) > 30*time.Second {
		t.Errorf("err=%v after %s, want the headers refused at once", err, time.Since(start))
	}
}

// A wss:// target is TLS, verified with the collector's tls block, its
// certificate what $tls describes, and its Host without the port only
// when that is the scheme's own.
func TestAWSSTargetIsTLS(t *testing.T) {
	s := newWSServer(t, true)
	s.set(func() { s.frames = []wsFrame{{0x80 | wsText, "ok"}} })
	c := wsCollector(t, WebSocketConfig{}, func(r *model.RequestConfig) { r.TLS = model.TLSConfig{CAFile: s.CAFile} })
	resp, err := fetch.FetchCollector(context.Background(), "wss://"+s.Addr+"/", c, fetch.RequestOverrides{}, nil)
	if err != nil || string(resp.Body) != "ok" || resp.Trip == nil || resp.Trip.TLSConnection == nil {
		t.Fatalf("%v, %+v", err, resp)
	}
	host := ""
	s.set(func() { host = s.request.Host })
	if host != s.Addr {
		t.Errorf("the Host is %q", host)
	}
	if _, err := fetch.FetchCollector(context.Background(), "ws://"+s.Addr, c, fetch.RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), "target asks for plaintext with ws://, but request.tls is set") {
		t.Errorf("ws:// beside a tls block: %v", err)
	}
}

// A collector is refused at load for a header the handshake writes itself,
// a subprotocol that is no token and a count that is none.
func TestWebSocketConfigurationRules(t *testing.T) {
	for name, tc := range map[string]struct {
		own    WebSocketConfig
		change func(*model.RequestConfig)
		want   string
	}{
		"upgrade": {WebSocketConfig{}, func(r *model.RequestConfig) { r.Headers = map[string]string{"upgrade": "h2c"} }, "request.headers sets upgrade, which the handshake writes itself"},
		"key":     {WebSocketConfig{}, func(r *model.RequestConfig) { r.Headers = map[string]string{"Sec-WebSocket-Key": "x"} }, "which the handshake writes itself"},
		"authorization": {WebSocketConfig{}, func(r *model.RequestConfig) {
			r.Headers, r.BearerTokenFile = map[string]string{"Authorization": "x"}, "/t"
		}, "both request.bearer_token_file and the Authorization header"},
		"header name": {WebSocketConfig{}, func(r *model.RequestConfig) { r.Headers = map[string]string{"X-{{param_a}}": "x"} }, "placeholder"},
		"subprotocol": {WebSocketConfig{Subprotocols: []string{"a b"}}, nil, `request.subprotocols[0] "a b" is not a subprotocol's name`},
		"messages":    {WebSocketConfig{ReadMessages: -1}, nil, "request.read_messages -1 is not 1 to 10000"},
		"filter":      {WebSocketConfig{SendText: "{{param_a|shell}}"}, nil, `the unknown filter "shell"`},
	} {
		c := &model.Collector{Name: "feed", Request: model.RequestConfig{Type: fetch.RequestTypeWebSocket, Own: tc.own}}
		if tc.change != nil {
			tc.change(&c.Request)
		}
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want %q", name, err, tc.want)
		}
	}
	c := wsCollector(t, WebSocketConfig{})
	for _, target := range []string{"http://host.example/feed", "ws://host.example/a b", "ws://user@host.example/", "ws://host.example/#frag"} {
		if _, err := fetch.FetchCollector(context.Background(), target, c, fetch.RequestOverrides{}, nil); err == nil {
			t.Errorf("the target %q is taken", target)
		}
	}
}

// A dry run reads the files a scrape would: it warns of a bearer token
// file and of a certificate authority's that are not there, and of nothing
// when they are.
func TestAWebSocketCollectorsFilesAreCheckedForADryRun(t *testing.T) {
	check := fetch.RequestTypes[fetch.RequestTypeWebSocket].CheckFiles
	missing := wsCollector(t, WebSocketConfig{}, func(r *model.RequestConfig) {
		r.BearerTokenFile, r.TLS = "/nonexistent/token", model.TLSConfig{CAFile: "/nonexistent/ca.pem"}
	})
	warnings := strings.Join(check(missing, nil), "\n")
	if !strings.Contains(warnings, `collector "feed": request.bearer_token_file:`) || !strings.Contains(warnings, `collector "feed": request.tls:`) {
		t.Errorf("the warnings are %q", warnings)
	}
	there := wsCollector(t, WebSocketConfig{}, func(r *model.RequestConfig) { r.BearerTokenFile = testutil.WriteFile(t, "token", "tok\n") })
	if warnings := check(there, nil); len(warnings) != 0 {
		t.Errorf("files that are there are warned of: %q", warnings)
	}
}

// A server among the collector's denied targets is refused before it is
// connected to, and before its account's files are read:
// a missing one does not hide the refusal.
func TestAWebSocketCollectorHoldsTheTargetPolicy(t *testing.T) {
	s := newWSServer(t, false)
	c := wsCollector(t, WebSocketConfig{}, func(r *model.RequestConfig) {
		r.BearerTokenFile = filepath.Join(t.TempDir(), "none")
		r.DeniedTargets = []string{"127.0.0.0/8"}
	})
	if _, err := fetch.FetchCollector(context.Background(), s.Addr, c, fetch.RequestOverrides{}, nil); !errors.Is(err, fetch.ErrTargetRefused) || s.Accepted() != 0 {
		t.Errorf("err=%v, %d connections; want the target refused", err, s.Accepted())
	}
}
