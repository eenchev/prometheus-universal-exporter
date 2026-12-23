package tcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// greeter is a server that speaks first, as SMTP, FTP, POP3, IMAP and SSH
// do: it waits for wait, notes whether the client wrote anything before it
// greeted, writes greeting, and then answers the line it reads with answer,
// closing the connection, or, with answer empty, keeps it open until the
// client closes it. What it saw is sent on seen: "early " and what came
// before the greeting, or what came after it.
func greeter(wait time.Duration, greeting, answer string, seen chan<- string) func(net.Conn) {
	return func(conn net.Conn) {
		time.Sleep(wait)
		_ = conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		early := make([]byte, 64)
		if n, _ := conn.Read(early); n > 0 {
			if seen != nil {
				seen <- "early " + string(early[:n])
			}
			return
		}
		_ = conn.SetReadDeadline(time.Time{})
		_, _ = io.WriteString(conn, greeting)
		if answer == "" {
			_, _ = io.Copy(io.Discard, conn)
			return
		}
		line, _ := testutil.ReadUntil(conn, "\n")
		if seen != nil {
			seen <- line
		}
		_, _ = io.WriteString(conn, answer)
	}
}

// greetingScrape is a scrape of target through a collector expecting
// greeting and sending send.
func greetingScrape(t *testing.T, target, greeting, send string, edit ...func(*model.Collector)) (*fetch.HTTPResponse, error) {
	t.Helper()
	c := tcpCollector(t, append([]func(*model.Collector){func(c *model.Collector) { c.Request.Own = TCPConfig{Greeting: greeting, Send: send} }}, edit...)...)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{}, nil)
}

// seconds is a header's number of seconds, failing the test when it is
// none.
func seconds(t *testing.T, resp *fetch.HTTPResponse, header string) float64 {
	t.Helper()
	text := resp.Headers.Get(header)
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || value < 0 {
		t.Fatalf("%s %q: %v", header, text, err)
	}
	return value
}

// With request.greeting the server's greeting is read, and matched, before
// send is written: an SMTP server greeting on one line, one greeting over
// several "220-" lines as SMTP and FTP may, ending with "220 " or "220"
// alone, each sees QUIT only after it has greeted, and the answer to QUIT
// is the body; the greeting's lines are X-Tcp-Greeting.
func TestATCPGreetingIsReadBeforeSendIsWritten(t *testing.T) {
	for name, tc := range map[string]struct {
		greeting string
		lines    []string
	}{
		"one line":           {"220 mx.example ESMTP Postfix\r\n", []string{"220 mx.example ESMTP Postfix"}},
		"continued":          {"220-mx.example ESMTP\r\n220-no UCE\r\n220 ready\r\n", []string{"220-mx.example ESMTP", "220-no UCE", "220 ready"}},
		"FTP's free lines":   {"220-Welcome\r\n  to the archive\r\n230 not the end\r\n220 Ready\r\n", []string{"220-Welcome", "  to the archive", "230 not the end", "220 Ready"}},
		"the code alone":     {"220-first\r\n220\r\n", []string{"220-first", "220"}},
		"a line feed alone":  {"220-first\n220 ready\n", []string{"220-first", "220 ready"}},
		"no code, one line":  {"* OK [CAPABILITY IMAP4rev1] ready\r\n", []string{"* OK [CAPABILITY IMAP4rev1] ready"}},
		"four digits, a '-'": {"2200-x\r\n", []string{"2200-x"}},
	} {
		seen := make(chan string, 1)
		server := testutil.NewTCPStub(t, greeter(0, tc.greeting, "221 Bye\r\n", seen))
		resp, err := greetingScrape(t, server.Addr, `^(220|\* OK)`, "QUIT\r\n")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got := <-seen; got != "QUIT\r\n" {
			t.Errorf("%s: the server saw %q", name, got)
		}
		if string(resp.Body) != "221 Bye\r\n" || strings.Join(resp.Headers.Values("X-Tcp-Greeting"), "|") != strings.Join(tc.lines, "|") {
			t.Errorf("%s: body %q, greeting %q", name, resp.Body, resp.Headers.Values("X-Tcp-Greeting"))
		}
	}
}

// What a server writes after its greeting, in the same write, is the start
// of the answer, not lost with the greeting's read.
func TestWhatFollowsATCPGreetingIsTheAnswers(t *testing.T) {
	server := testutil.NewTCPStub(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "220 mx.example ESMTP\r\n250 early\r\n")
		if line, err := testutil.ReadUntil(conn, "\n"); err == nil && line == "QUIT\r\n" {
			_, _ = io.WriteString(conn, "221 Bye\r\n")
		}
	})
	resp, err := greetingScrape(t, server.Addr, "^220 ", "QUIT\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != "250 early\r\n221 Bye\r\n" || resp.Headers.Get("X-Tcp-Greeting") != "220 mx.example ESMTP" {
		t.Errorf("body %q, headers %v", resp.Body, resp.Headers)
	}
}

// Without send the greeting is the answer, and nothing more is read, though
// the server, as an SSH server does after its banner, keeps the connection
// open waiting for the client.
func TestATCPGreetingWithoutSendIsTheAnswer(t *testing.T) {
	server := testutil.NewTCPStub(t, greeter(0, "SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13\r\n", "", nil))
	resp, err := greetingScrape(t, server.Addr, `^SSH-2\.0-OpenSSH_(9|[1-9][0-9])\.`, "")
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != "SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13\r\n" || resp.Headers.Get("X-Tcp-Answer-Seconds") != "" {
		t.Errorf("body %q, headers %v", resp.Body, resp.Headers)
	}
	if method := fetch.RequestMethodFor(tcpCollector(t, func(c *model.Collector) { c.Request.Own = TCPConfig{Greeting: "^SSH-"} }), fetch.RequestOverrides{}); method != "READ" {
		t.Errorf("method %q", method)
	}
}

// Every scrape's answer carries how long its steps took, in seconds:
// X-Tcp-Connect-Seconds and X-Tcp-Answer-Seconds always, X-Tcp-Tls-Seconds
// with TLS and X-Tcp-Greeting-Seconds with a greeting; a greeting that
// comes 300ms late takes as long, and the body is the answer alone, as a
// collector without a greeting had it.
func TestATCPScrapeReportsItsTimings(t *testing.T) {
	slow := testutil.NewTCPStub(t, greeter(300*time.Millisecond, "+OK POP3 ready\r\n", "+OK bye\r\n", nil))
	resp, err := greetingScrape(t, slow.Addr, `^\+OK`, "QUIT\r\n")
	if err != nil {
		t.Fatal(err)
	}
	connect, greet, answer := seconds(t, resp, "X-Tcp-Connect-Seconds"), seconds(t, resp, "X-Tcp-Greeting-Seconds"), seconds(t, resp, "X-Tcp-Answer-Seconds")
	if connect > 2 || greet < 0.29 || greet > 4 || answer > 2 || resp.Headers.Get("X-Tcp-Tls-Seconds") != "" || string(resp.Body) != "+OK bye\r\n" {
		t.Errorf("connect %g, greeting %g, answer %g, headers %v, body %q", connect, greet, answer, resp.Headers, resp.Body)
	}
	// A collector without a greeting: the answer as before, its timings
	// beside it.
	server := testutil.NewTCPStub(t, memcached(nil))
	plain := tcpCollector(t, func(c *model.Collector) { c.Request.Own = TCPConfig{Send: "stats\r\n", Terminator: "END\r\n"} })
	resp, err = fetch.FetchCollector(context.Background(), server.Addr, plain, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	seconds(t, resp, "X-Tcp-Connect-Seconds")
	seconds(t, resp, "X-Tcp-Answer-Seconds")
	if len(resp.Headers) != 2 || string(resp.Body) != memcachedStats {
		t.Errorf("headers %v, body %q", resp.Headers, resp.Body)
	}
}

// A server that speaks TLS from the start, as SMTPS on port 465 does,
// greets after the handshake: the greeting is read over TLS, and the
// handshake's time is X-Tcp-Tls-Seconds.
func TestATCPGreetingComesAfterTheTLSHandshake(t *testing.T) {
	seen := make(chan string, 1)
	server := testutil.NewTLSTCPStub(t, greeter(0, "220 smtps.example ESMTP\r\n", "221 Bye\r\n", seen))
	resp, err := greetingScrape(t, server.Addr, `^220 `, "QUIT\r\n", func(c *model.Collector) { c.Request.TLS.CAFile = server.CAFile })
	if err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != "QUIT\r\n" || string(resp.Body) != "221 Bye\r\n" || resp.Headers.Get("X-Tcp-Greeting") != "220 smtps.example ESMTP" {
		t.Errorf("seen %q, body %q, headers %v", got, resp.Body, resp.Headers)
	}
	seconds(t, resp, "X-Tcp-Tls-Seconds")
	seconds(t, resp, "X-Tcp-Greeting-Seconds")
}

// A greeting that does not match fails the scrape, quoting the greeting and
// the pattern, the greeting withheld from a probe's caller; send is never
// written. A server that closes without a greeting, one that closes in the
// middle of it, one that never greets and one whose greeting outgrows the
// response limit fail it too.
func TestATCPGreetingThatIsNotThereFailsTheScrape(t *testing.T) {
	seen := make(chan string, 1)
	refusing := testutil.NewTCPStub(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "554 mx.example no service for 192.0.2.7\r\n")
		after, _ := io.ReadAll(conn)
		seen <- string(after)
	})
	_, err := greetingScrape(t, refusing.Addr, `^220[ -]`, "QUIT\r\n")
	want := `the greeting of ` + refusing.Addr + `, "554 mx.example no service for 192.0.2.7\r\n", does not match request.greeting "^220[ -]"`
	if err == nil || err.Error() != want {
		t.Fatalf("got %v\nwant %s", err, want)
	}
	if caller := model.CallerText(err); caller != `the greeting of `+refusing.Addr+`, [withheld; in the exporter's log], does not match request.greeting "^220[ -]"` {
		t.Errorf("the caller is told %q", caller)
	}
	if got := <-seen; got != "" {
		t.Errorf("send was written after a greeting that did not match: %q", got)
	}

	closing := testutil.NewTCPStub(t, func(net.Conn) {})
	if _, err := greetingScrape(t, closing.Addr, `^220 `, "QUIT\r\n"); err == nil || err.Error() != "the server "+closing.Addr+" closed the connection without a greeting; request.greeting expects one" {
		t.Errorf("no greeting: %v", err)
	}
	cut := testutil.NewTCPStub(t, func(conn net.Conn) { _, _ = io.WriteString(conn, "220-mx.example\r\n220 rea") })
	_, err = greetingScrape(t, cut.Addr, `^220`, "QUIT\r\n")
	if err == nil || err.Error() != `the server `+cut.Addr+` closed the connection before its greeting ended, after 23 bytes: "220-mx.example\r\n220 rea"` || strings.Contains(model.CallerText(err), "mx.example") {
		t.Errorf("a greeting cut short: %v, the caller told %q", err, model.CallerText(err))
	}

	silent := testutil.NewTCPStub(t, func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) })
	c := tcpCollector(t, func(c *model.Collector) { c.Request.Own = TCPConfig{Greeting: "^220", Send: "QUIT\r\n"} })
	testutil.GrowDeadline(t, 300*time.Millisecond, func(timeout time.Duration) error {
		_, err := fetch.FetchCollector(context.Background(), silent.Addr, c, fetch.RequestOverrides{Timeout: timeout}, nil)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "waiting for the greeting of "+silent.Addr+", as request.greeting expects, 0 bytes read") {
			return fmt.Errorf("a server that never greets: %w", err)
		}
		return nil
	})

	release := make(chan struct{})
	defer close(release)
	big := testutil.NewTCPStub(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, strings.Repeat("x", 2048))
		<-release
	})
	_, err = greetingScrape(t, big.Addr, "^x", "", func(c *model.Collector) { c.Request.MaxResponseBytes = 1024 })
	if !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "the greeting of "+big.Addr+" is larger than the response limit of 1024 bytes") {
		t.Errorf("a greeting past the limit: %v", err)
	}
	exact := testutil.NewTCPStub(t, greeter(0, strings.Repeat("x", 1023)+"\n", "", nil))
	if resp, err := greetingScrape(t, exact.Addr, "^x", "", func(c *model.Collector) { c.Request.MaxResponseBytes = 1024 }); err != nil || len(resp.Body) != 1024 {
		t.Errorf("a greeting of the limit: %v", err)
	}
}

// request.greeting is checked when the collector loads: a pattern Go reads,
// no placeholder, at most 64 KiB, and no terminator without send, since
// nothing is read after the greeting then.
func TestATCPGreetingIsCheckedAtLoad(t *testing.T) {
	for name, tc := range map[string]struct {
		own  TCPConfig
		want string
	}{
		"not a pattern":         {TCPConfig{Greeting: "^220 (", Send: "QUIT\r\n"}, `collector "stats" request.greeting "^220 (" is not a regular expression Go reads: error parsing regexp: missing closing )`},
		"a backreference":       {TCPConfig{Greeting: `^(\d+) \1`}, "is not a regular expression Go reads"},
		"a placeholder":         {TCPConfig{Greeting: "^{{param_code}} "}, `request.greeting "^{{param_code}} " has a placeholder`},
		"too long":              {TCPConfig{Greeting: strings.Repeat("x", 64<<10+1)}, "request.greeting is 65537 bytes, more than the 65536"},
		"a terminator, no send": {TCPConfig{Greeting: "^220 ", Terminator: "\r\n"}, `collector "stats" sets request.greeting and request.terminator without request.send`},
	} {
		c := &model.Collector{Name: "stats", Request: model.RequestConfig{Type: fetch.RequestTypeTCP, Own: tc.own}}
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	tcpCollector(t, func(c *model.Collector) {
		c.Request.Own = TCPConfig{Greeting: "^220 ", Send: "QUIT\r\n", Terminator: "\r\n"}
	})
}

// A debug probe's request section shows the greeting step: the pattern in
// Tcp-Greeting, listed before Tcp-Send, and the greeting read, quoted,
// before how reading the answer stopped; a greeting that did not match is
// shown whole in the error.
func TestATCPGreetingIsTraced(t *testing.T) {
	server := testutil.NewTCPStub(t, greeter(0, "220 mx.example ESMTP\r\n", "221 Bye\r\n", nil))
	ctx, trace := fetch.WithRequestTrace(context.Background())
	if _, err := fetch.FetchCollector(ctx, server.Addr, tcpCollector(t, func(c *model.Collector) { c.Request.Own = TCPConfig{Greeting: "^220 ", Send: "QUIT\r\n"} }), fetch.RequestOverrides{Timeout: 5 * time.Second}, nil); err != nil {
		t.Fatal(err)
	}
	r := trace.Requests()
	if len(r) != 1 || r[0].Header.Get("Tcp-Greeting") != `"^220 "` || r[0].Header.Get("Tcp-Send") != `"QUIT\r\n"` ||
		r[0].Outcome != `greeted with "220 mx.example ESMTP\r\n", which matched request.greeting; read 9 bytes, the server closed the connection` {
		t.Errorf("traced %+v", r)
	}
	banner := testutil.NewTCPStub(t, greeter(0, "SSH-2.0-OpenSSH_9.6\r\n", "", nil))
	ctx, trace = fetch.WithRequestTrace(context.Background())
	if _, err := fetch.FetchCollector(ctx, banner.Addr, tcpCollector(t, func(c *model.Collector) { c.Request.Own = TCPConfig{Greeting: "^SSH-2"} }), fetch.RequestOverrides{Timeout: 5 * time.Second}, nil); err != nil {
		t.Fatal(err)
	}
	if r := trace.Requests(); len(r) != 1 || r[0].Method != "READ" || r[0].Outcome != `greeted with "SSH-2.0-OpenSSH_9.6\r\n", which matched request.greeting; nothing sent, the greeting is the answer` {
		t.Errorf("traced %+v", r)
	}
	ctx, trace = fetch.WithRequestTrace(context.Background())
	if _, err := fetch.FetchCollector(ctx, banner.Addr, tcpCollector(t, func(c *model.Collector) { c.Request.Own = TCPConfig{Greeting: "^220 "} }), fetch.RequestOverrides{Timeout: 5 * time.Second}, nil); err == nil {
		t.Fatal("a greeting that does not match was taken")
	}
	if r := trace.Requests(); len(r) != 1 || r[0].Outcome != `error: the greeting of `+banner.Addr+`, "SSH-2.0-OpenSSH_9.6\r\n", does not match request.greeting "^220 "` {
		t.Errorf("traced %+v", r)
	}
}

// tcpDocumentOf is the JSON document of a scrape of target through a
// collector with request.document and own's other keys, decoded.
func tcpDocumentOf(t *testing.T, target string, own TCPConfig, edit ...func(*model.Collector)) map[string]any {
	t.Helper()
	own.Document = true
	c := tcpCollector(t, append([]func(*model.Collector){func(c *model.Collector) { c.Request.Own = own }}, edit...)...)
	resp, err := fetch.FetchCollector(context.Background(), target, c, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Headers.Get("Content-Type") != "application/json" || resp.Headers.Get("X-Tcp-Connect-Seconds") == "" {
		t.Errorf("headers %v", resp.Headers)
	}
	var doc map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v: %s", err, resp.Body)
	}
	return doc
}

// documentKeys are a document's keys, in order, and its text values checked
// against want; the seconds are numbers from 0 to 5, the whole at least
// each step.
func documentKeys(t *testing.T, name string, doc map[string]any, text map[string]string) string {
	t.Helper()
	var keys []string
	for key, value := range doc {
		keys = append(keys, key)
		if strings.HasSuffix(key, "_seconds") {
			if n, ok := value.(float64); !ok || n < 0 || n > 5 || n > doc["duration_seconds"].(float64) {
				t.Errorf("%s: %s is %v", name, key, value)
			}
		} else if value != text[key] {
			t.Errorf("%s: %s is %q, want %q", name, key, value, text[key])
		}
	}
	slices.Sort(keys)
	return strings.Join(keys, " ")
}

// request.document answers a JSON document of the exchange: the greeting
// and the answer as text, the seconds of each step taken, and the whole,
// the steps not taken left out: greeting alone, greeting and send, send
// alone, and over TLS.
func TestATCPDocumentHoldsTheExchange(t *testing.T) {
	banner := testutil.NewTCPStub(t, greeter(0, "SSH-2.0-OpenSSH_9.6\r\n", "", nil))
	doc := tcpDocumentOf(t, banner.Addr, TCPConfig{Greeting: "^SSH-2"})
	if keys := documentKeys(t, "greeting alone", doc, map[string]string{"greeting": "SSH-2.0-OpenSSH_9.6\r\n"}); keys != "connect_seconds duration_seconds greeting greeting_seconds" {
		t.Errorf("greeting alone: %s", keys)
	}
	smtp := testutil.NewTCPStub(t, greeter(0, "220-mx.example ESMTP\r\n220 ready\r\n", "221 Bye\r\n", nil))
	doc = tcpDocumentOf(t, smtp.Addr, TCPConfig{Greeting: "^220[ -]", Send: "QUIT\r\n"})
	if keys := documentKeys(t, "greeting and send", doc, map[string]string{"greeting": "220-mx.example ESMTP\r\n220 ready\r\n", "answer": "221 Bye\r\n"}); keys != "answer answer_seconds connect_seconds duration_seconds greeting greeting_seconds" {
		t.Errorf("greeting and send: %s", keys)
	}
	server := testutil.NewTCPStub(t, memcached(nil))
	doc = tcpDocumentOf(t, server.Addr, TCPConfig{Send: "stats\r\n", Terminator: "END\r\n"})
	if keys := documentKeys(t, "send alone", doc, map[string]string{"answer": memcachedStats}); keys != "answer answer_seconds connect_seconds duration_seconds" {
		t.Errorf("send alone: %s", keys)
	}
	secure := testutil.NewTLSTCPStub(t, greeter(0, "220 smtps.example ESMTP\r\n", "221 Bye\r\n", nil))
	doc = tcpDocumentOf(t, secure.Addr, TCPConfig{Greeting: "^220 ", Send: "QUIT\r\n"}, func(c *model.Collector) { c.Request.TLS.CAFile = secure.CAFile })
	if keys := documentKeys(t, "TLS", doc, map[string]string{"greeting": "220 smtps.example ESMTP\r\n", "answer": "221 Bye\r\n"}); keys != "answer answer_seconds connect_seconds duration_seconds greeting greeting_seconds tls_seconds" {
		t.Errorf("TLS: %s", keys)
	}
	// An answer that is empty is there, empty.
	empty := testutil.NewTCPStub(t, func(net.Conn) {})
	if doc := tcpDocumentOf(t, empty.Addr, TCPConfig{}); doc["answer"] != "" {
		t.Errorf("an empty answer: %v", doc)
	}
}

// JSON text is UTF-8: a greeting or an answer holding other bytes fails a
// scrape with request.document, which says how to read them as they came.
func TestATCPDocumentRefusesBytesThatAreNotText(t *testing.T) {
	for name, tc := range map[string]struct {
		server func(net.Conn)
		own    TCPConfig
		want   string
	}{
		"a greeting": {greeter(0, "220 caf\xe9\r\n", "", nil), TCPConfig{Greeting: "^220", Document: true}, "the greeting of "},
		"an answer":  {func(conn net.Conn) { _, _ = io.WriteString(conn, "\x00\xff\xfe") }, TCPConfig{Document: true}, "the answer of "},
	} {
		server := testutil.NewTCPStub(t, tc.server)
		c := tcpCollector(t, func(c *model.Collector) { c.Request.Own = tc.own })
		_, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil)
		if err == nil || err.Error() != tc.want+server.Addr+" holds bytes that are not UTF-8 text, which the JSON document of request.document cannot hold as they are; leave request.document out to read them as they came" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A scrape cancelled while it waits for the greeting of a TLS server that
// has completed the handshake and says nothing ends with the cancellation;
// under -race the func the cancellation runs, which ends the connection's
// reads, sets the deadline of the connection dialed, not of the variable
// that became the TLS connection, and races with nothing.
func TestATCPScrapeCancelledAfterTheTLSHandshakeDoesNotRace(t *testing.T) {
	shaken := make(chan struct{}, 1)
	server := testutil.NewTLSTCPStub(t, func(conn net.Conn) {
		shaken <- struct{}{}
		_, _ = io.Copy(io.Discard, conn)
	})
	c := tcpCollector(t, func(c *model.Collector) {
		c.Request.Own, c.Request.TLS.CAFile = TCPConfig{Greeting: "^220 ", Send: "QUIT\r\n"}, server.CAFile
	})
	for range 3 {
		// The server is done with the handshake a moment before the scrape
		// is, and the scrape is given wait to be.
		testutil.GrowDeadline(t, 50*time.Millisecond, func(wait time.Duration) error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				_, err := fetch.FetchCollector(ctx, server.Addr, c, fetch.RequestOverrides{Timeout: 5 * time.Minute}, nil)
				ended <- err
			}()
			select {
			case <-shaken:
			case err := <-ended:
				t.Fatalf("ended before the handshake: %v", err)
			}
			time.Sleep(wait)
			cancel()
			if err := <-ended; !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "waiting for the greeting of "+server.Addr) {
				return fmt.Errorf("cancelled: %w", err)
			}
			return nil
		})
	}
}

// A greeting that reaches the response limit without a line end fails the
// scrape at once as a limit exceeded, though the server sends nothing more
// and keeps the connection open, rather than at the deadline.
func TestATCPGreetingOfTheLimitWithoutALineEndFailsAtOnce(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	server := testutil.NewTCPStub(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, strings.Repeat("x", 1024))
		<-release
	})
	_, err := greetingScrape(t, server.Addr, "^x", "", func(c *model.Collector) { c.Request.MaxResponseBytes = 1024 })
	if !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "the greeting of "+server.Addr+" is larger than the response limit of 1024 bytes") {
		t.Errorf("a greeting of the limit with no line end: %v", err)
	}
}

// With request.document the greeting and the answer share the response
// limit, the answer getting what the greeting left, and the document they
// make is held to it too, a control byte taking six bytes of JSON: a
// greeting and an answer of 600 bytes each, under a limit of 1024, and an
// answer of 400 control bytes, which JSON writes in 2400, fail the scrape
// as a limit exceeded; the same exchanges without document are taken.
func TestATCPDocumentIsHeldToTheResponseLimit(t *testing.T) {
	greeting, answer := "220 "+strings.Repeat("g", 594)+"\r\n", strings.Repeat("a", 598)+"\r\n"
	both := testutil.NewTCPStub(t, greeter(0, greeting, answer, nil))
	controls := testutil.NewTCPStub(t, func(conn net.Conn) { _, _ = io.WriteString(conn, strings.Repeat("\x01", 400)) })
	for name, tc := range map[string]struct {
		target string
		own    TCPConfig
		want   string
	}{
		"a greeting and an answer": {both.Addr, TCPConfig{Greeting: "^220 ", Send: "QUIT\r\n"}, "the greeting and the answer of " + both.Addr + " are larger together than the response limit of 1024 bytes"},
		"control bytes":            {controls.Addr, TCPConfig{}, "the JSON document request.document makes of what " + controls.Addr + " said is 2"},
	} {
		for _, document := range []bool{false, true} {
			own := tc.own
			own.Document = document
			c := tcpCollector(t, func(c *model.Collector) { c.Request.Own, c.Request.MaxResponseBytes = own, 1024 })
			resp, err := fetch.FetchCollector(context.Background(), tc.target, c, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil)
			switch {
			case !document && err != nil:
				t.Errorf("%s, without document: %v", name, err)
			case document && (!errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "than the response limit of 1024 bytes")):
				t.Errorf("%s, with document: %v, want %q", name, err, tc.want)
			case document && resp != nil:
				t.Errorf("%s: a document of %d bytes was taken", name, len(resp.Body))
			}
		}
	}
}

// request.greeting is compiled when the collector loads, not at each
// scrape: a scrape against a pattern of 55 KB allocates about what one
// against a pattern of a few bytes does, where compiling the long one
// takes tens of thousands of allocations.
func TestATCPGreetingIsCompiledOnce(t *testing.T) {
	tier.Slow(t)
	server := testutil.NewTCPStub(t, greeter(0, "220 ready\r\n", "", nil))
	long := "^(?:220 ready|" + strings.Repeat("abcdefghij|", 5000) + "zz)"
	allocations := func(pattern string) float64 {
		c := tcpCollector(t, func(c *model.Collector) { c.Request.Own = TCPConfig{Greeting: pattern} })
		allocations, _ := alloctest.Allocations(5, func() {
			if _, err := fetch.FetchCollector(context.Background(), server.Addr, c, fetch.RequestOverrides{Timeout: 5 * time.Second}, nil); err != nil {
				t.Fatal(err)
			}
		})
		return allocations
	}
	short, longer := allocations("^220 "), allocations(long)
	if longer > short+1000 {
		t.Errorf("a scrape against the long pattern made %.0f allocations, against the short %.0f: the pattern is compiled at each scrape", longer, short)
	}
}
