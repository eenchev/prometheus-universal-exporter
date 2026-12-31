package mqtt

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// mqttSent is a message the broker of the tests sends.
type mqttSent struct {
	topic, payload string
	qos            byte
	retained       bool
}

// mqttBroker is an MQTT 3.1.1 broker as the tests need one: it takes a
// CONNECT, answering with refuse when that is set and with a session when
// session is, sends queued to a client whose session it kept, answers a
// SUBSCRIBE and sends retained after it, answers pings, and publishes what
// publish hands it to every client connected. It keeps what it was sent.
type mqttBroker struct {
	*testutil.TCPStub
	mu sync.Mutex
	// What it answers with.
	refuse       byte
	session      bool
	subackRefuse bool
	// subscribing, when set, is told of each SUBSCRIBE, which is then
	// answered once hold is closed.
	subscribing chan struct{}
	hold        chan struct{}
	queued      []mqttSent
	retained    []mqttSent
	// What it was sent.
	clientIDs, usernames, passwords []string
	cleanSessions                   []bool
	keepAlives                      []uint16
	subscribed, unsubscribed        [][]string
	subscribedQoS                   []byte
	acks, pings, disconnects        int
	clients                         map[net.Conn]bool
	// lingers has the broker look, some time after a DISCONNECT, whether the
	// client still reads, into parted: nil when it does.
	lingers bool
	parted  error
}

func newMQTTBroker(t *testing.T, secure bool) *mqttBroker {
	t.Helper()
	b := &mqttBroker{clients: map[net.Conn]bool{}}
	if secure {
		b.TCPStub = testutil.NewTLSTCPStub(t, b.serve)
	} else {
		b.TCPStub = testutil.NewTCPStub(t, b.serve)
	}
	return b
}

func (b *mqttBroker) send(conn net.Conn, id uint16, m mqttSent) {
	first := byte(mqttPublish<<4) | m.qos<<1
	if m.retained {
		first |= 1
	}
	rest := mqttString(nil, m.topic)
	if m.qos > 0 {
		rest = binary.BigEndian.AppendUint16(rest, id)
	}
	_, _ = conn.Write(mqttPacket(first, append(rest, m.payload...)))
}

// publish sends m to every client connected.
func (b *mqttBroker) publish(m mqttSent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for conn := range b.clients {
		b.send(conn, 77, m)
	}
}

func (b *mqttBroker) serve(conn net.Conn) {
	defer func() {
		b.mu.Lock()
		delete(b.clients, conn)
		b.mu.Unlock()
	}()
	link := &mqttLink{conn: &fetch.NetConn{Conn: conn, Reader: bufio.NewReader(conn)}, most: 1 << 20}
	text := func(rest []byte) (string, []byte) {
		n := int(binary.BigEndian.Uint16(rest))
		return string(rest[2 : 2+n]), rest[2+n:]
	}
	for {
		first, rest, err := link.read()
		if err != nil {
			return
		}
		b.mu.Lock()
		switch first >> 4 {
		case mqttConnect:
			_, rest = text(rest)
			flags, alive := rest[1], binary.BigEndian.Uint16(rest[2:])
			id, rest := text(rest[4:])
			user, pass := "", ""
			if flags&0x80 != 0 {
				user, rest = text(rest)
			}
			if flags&0x40 != 0 {
				pass, _ = text(rest)
			}
			b.clientIDs, b.usernames, b.passwords = append(b.clientIDs, id), append(b.usernames, user), append(b.passwords, pass)
			b.cleanSessions, b.keepAlives = append(b.cleanSessions, flags&2 != 0), append(b.keepAlives, alive)
			present := byte(0)
			if b.session && flags&2 == 0 {
				present = 1
			}
			_, _ = conn.Write(mqttPacket(mqttConnack<<4, []byte{present, b.refuse}))
			if b.refuse != 0 {
				b.mu.Unlock()
				return
			}
			if present == 1 {
				for i, m := range b.queued {
					b.send(conn, uint16(i+1), m)
				}
				b.clients[conn] = true
			}
		case mqttSubscribe:
			if b.subscribing != nil {
				b.subscribing <- struct{}{}
				hold := b.hold
				b.mu.Unlock()
				<-hold
				b.mu.Lock()
			}
			var topics []string
			codes := rest[:2:2]
			for rest = rest[2:]; len(rest) > 0; rest = rest[1:] {
				var topic string
				topic, rest = text(rest)
				topics = append(topics, topic)
				b.subscribedQoS = append(b.subscribedQoS, rest[0])
				if b.subackRefuse {
					codes = append(codes, 0x80)
				} else {
					codes = append(codes, rest[0])
				}
			}
			b.subscribed = append(b.subscribed, topics)
			// A retained message may come before the SUBACK does.
			for i, m := range b.retained {
				if i == 0 {
					b.send(conn, 50, m)
				}
			}
			_, _ = conn.Write(mqttPacket(mqttSuback<<4, codes))
			for i, m := range b.retained {
				if i > 0 {
					b.send(conn, uint16(50+i), m)
				}
			}
			b.clients[conn] = true
		case mqttUnsubscribe:
			var topics []string
			for rest = rest[2:]; len(rest) > 0; {
				var topic string
				topic, rest = text(rest)
				topics = append(topics, topic)
			}
			b.unsubscribed = append(b.unsubscribed, topics)
			_, _ = conn.Write(mqttPacket(11<<4, []byte{0, 2}))
		case mqttPuback:
			b.acks++
		case mqttPingreq:
			b.pings++
			_, _ = conn.Write(mqttPacket(mqttPingresp<<4, nil))
		case mqttDisconnect:
			b.disconnects++
			if b.lingers {
				_ = conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
				if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
					b.parted = fmt.Errorf("the client is gone: %w", err)
				}
			}
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
	}
}

// seen reads what the broker was sent, and changes what it answers with,
// under its lock.
func (b *mqttBroker) seen(read func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	read()
}

func mqttCollector(t *testing.T, own MQTTConfig, change ...func(*model.RequestConfig)) *model.Collector {
	t.Helper()
	if own.Window == 0 {
		own.Window = model.Duration(150 * time.Millisecond)
	}
	c := &model.Collector{Name: "broker", Request: model.RequestConfig{Type: fetch.RequestTypeMQTT, Own: own}}
	for _, fn := range change {
		fn(&c.Request)
	}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mqttConns.closeAll)
	return c
}

func mqttDoc(t *testing.T, c *model.Collector, target string, params map[string]string) mqttDocument {
	t.Helper()
	resp, err := fetch.FetchCollector(context.Background(), target, c, fetch.RequestOverrides{Params: params}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc mqttDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v: %s", err, resp.Body)
	}
	return doc
}

// A scrape connects with a client identifier of its own and a clean
// session, logs in, subscribes to the collector's topics, a placeholder
// filled from the probe, reads the retained messages, the one that came
// before the SUBACK included, and disconnects: the document has each
// message's topic, its payload as text, as JSON when it is, and in base64
// when it is no text.
func TestAnMQTTScrapeReadsTheRetainedMessages(t *testing.T) {
	b := newMQTTBroker(t, false)
	b.seen(func() {
		b.retained = []mqttSent{
			{topic: "sites/berlin/status", payload: `{"up":true,"load":0.5}`, retained: true},
			{topic: "sites/berlin/temperature", payload: "21.5", retained: true},
			{topic: "sites/berlin/blob", payload: "\xff\x00", retained: true},
		}
	})
	password := testutil.WriteFile(t, "password", "s3cret\n")
	c := mqttCollector(t, MQTTConfig{Topics: []string{"sites/{{param_site}}/#", "plant/status"}}, testutil.WithAccount("exporter", password))
	doc := mqttDoc(t, c, b.Addr, map[string]string{"param_site": "berlin"})
	if len(doc.Messages) != 3 || doc.Connection.Kept || !doc.Connection.New || doc.Connection.Received != 3 {
		t.Fatalf("the document is %+v", doc)
	}
	status, temperature, blob := doc.Messages[0], doc.Messages[1], doc.Messages[2]
	if status.Topic != "sites/berlin/status" || *status.Payload != `{"up":true,"load":0.5}` || string(status.JSON) != `{"up":true,"load":0.5}` || !status.Retained || status.QoS != 0 {
		t.Errorf("the first message is %+v", status)
	}
	if string(temperature.JSON) != "21.5" || blob.Payload != nil || blob.PayloadBase64 != "/wA=" || blob.JSON != nil {
		t.Errorf("the messages are %+v and %+v", temperature, blob)
	}
	b.seen(func() {
		if len(b.clientIDs) != 1 || !strings.HasPrefix(b.clientIDs[0], "pue-") || len(b.clientIDs[0]) != 20 || !b.cleanSessions[0] || b.usernames[0] != "exporter" || b.passwords[0] != "s3cret" || b.keepAlives[0] != 30 {
			t.Errorf("the CONNECT was of %q, clean %v, %q %q, keep alive %v", b.clientIDs, b.cleanSessions, b.usernames, b.passwords, b.keepAlives)
		}
		if fmt.Sprint(b.subscribed) != "[[sites/berlin/# plant/status]]" {
			t.Errorf("subscribed to %v", b.subscribed)
		}
	})
	testutil.WaitFor(t, "the scrape's DISCONNECT", func() bool {
		done := false
		b.seen(func() { done = b.disconnects == 1 })
		return done
	})
	// A value that would widen the subscription is refused before the
	// broker is connected to.
	_, err := fetch.FetchCollector(context.Background(), b.Addr, c, fetch.RequestOverrides{Params: map[string]string{"param_site": "+"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "request.topics[0]: the value of param_site is empty or holds a /, a wildcard or a control character") || b.Accepted() != 1 {
		t.Errorf("err=%v, %d connections", err, b.Accepted())
	}
}

// Reading ends once max_messages have come, long before the window has
// passed; and messages past the response limit fail the scrape as a limit
// exceeded.
func TestAnMQTTScrapeEndsAtMaxMessagesAndHoldsTheResponseLimit(t *testing.T) {
	b := newMQTTBroker(t, false)
	b.seen(func() {
		b.retained = []mqttSent{{topic: "a", payload: "1"}, {topic: "b", payload: "2"}, {topic: "c", payload: strings.Repeat("x", 4096)}}
	})
	// The keep alive is told in whole seconds, a part of one a whole one.
	// A scrape that read for its whole window would end at its deadline, and
	// be an answer cut short.
	var cut atomic.Bool
	resp, err := fetch.FetchCollector(fetch.WithCutShort(context.Background(), &cut), b.Addr, mqttCollector(t, MQTTConfig{Topics: []string{"#"}, MaxMessages: 2, Window: model.Duration(5 * time.Minute), KeepAlive: model.Duration(1500 * time.Millisecond)}), fetch.RequestOverrides{Timeout: 30 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc mqttDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatal(err)
	}
	b.seen(func() {
		if b.keepAlives[0] != 2 {
			t.Errorf("the keep alive told is %d seconds, want 2 for 1.5s", b.keepAlives[0])
		}
	})
	if len(doc.Messages) != 2 || cut.Load() {
		t.Errorf("%d messages, cut short by the deadline %t; want 2 at once", len(doc.Messages), cut.Load())
	}
	small := mqttCollector(t, MQTTConfig{Topics: []string{"#"}})
	small.Limits.MaxResponseBytes = 1024
	_, err = fetch.FetchCollector(context.Background(), b.Addr, small, fetch.RequestOverrides{}, nil)
	if !errors.Is(err, model.ErrLimitExceeded) {
		t.Errorf("err=%v, want the response limit", err)
	}
}

// persistent_session connects with the collector's client identifier and
// no clean session; a broker that kept the session sends what it queued at
// once, which is acknowledged, and is not subscribed to again, so that it
// does not send every retained message again.
func TestAnMQTTPersistentSessionReadsWhatTheBrokerQueued(t *testing.T) {
	b := newMQTTBroker(t, false)
	b.seen(func() { b.retained = []mqttSent{{topic: "jobs/done", payload: "old", retained: true}} })
	c := mqttCollector(t, MQTTConfig{Topics: []string{"jobs/done"}, QoS: 1, ClientID: "exporter-1", PersistentSession: true})
	first := mqttDoc(t, c, b.Addr, nil)
	if first.Connection.SessionPresent || len(first.Messages) != 1 {
		t.Fatalf("the first scrape, with no session kept: %+v", first)
	}
	b.seen(func() {
		b.session, b.queued = true, []mqttSent{{topic: "jobs/done", payload: "a", qos: 1}, {topic: "jobs/done", payload: "b", qos: 1}}
	})
	second := mqttDoc(t, c, b.Addr, nil)
	if !second.Connection.SessionPresent || len(second.Messages) != 2 || *second.Messages[1].Payload != "b" || second.Messages[0].QoS != 1 {
		t.Errorf("the second scrape: %+v", second)
	}
	b.seen(func() {
		if fmt.Sprint(b.clientIDs) != "[exporter-1 exporter-1]" || b.cleanSessions[0] || len(b.subscribed) != 1 || b.subscribedQoS[0] != 1 || b.acks != 2 {
			t.Errorf("client ids %v, clean %v, %d subscriptions at QoS %v, %d acknowledgements", b.clientIDs, b.cleanSessions, len(b.subscribed), b.subscribedQoS, b.acks)
		}
	})
}

// A persistent session's scrape that ends at max_messages leaves the rest to
// the next, and closes only once the broker has: closed with messages unread,
// the connection would be reset, and its last acknowledgements lost.
func TestAnMQTTPersistentSessionPartsWithoutAReset(t *testing.T) {
	b := newMQTTBroker(t, false)
	b.seen(func() {
		b.session, b.lingers = true, true
		for range 50 {
			b.queued = append(b.queued, mqttSent{topic: "jobs/done", payload: strings.Repeat("x", 10000), qos: 1})
		}
	})
	c := mqttCollector(t, MQTTConfig{Topics: []string{"jobs/done"}, QoS: 1, ClientID: "exporter-1", PersistentSession: true, MaxMessages: 2})
	if doc := mqttDoc(t, c, b.Addr, nil); len(doc.Messages) != 2 {
		t.Fatalf("%d messages", len(doc.Messages))
	}
	b.seen(func() {
		if b.disconnects != 1 || b.acks != 2 || b.parted != nil {
			t.Errorf("%d DISCONNECTs, %d acknowledgements, %v", b.disconnects, b.acks, b.parted)
		}
	})
}

// A debug run of a persistent_session collector takes a session of its own,
// which the broker does not keep: the collector's, with what is queued in it
// for the next scrape, is left alone.
func TestAnMQTTRunOfItsOwnLeavesThePersistentSessionAlone(t *testing.T) {
	b := newMQTTBroker(t, false)
	c := mqttCollector(t, MQTTConfig{Topics: []string{"jobs/done"}, QoS: 1, ClientID: "exporter-1", PersistentSession: true, Window: model.Duration(10 * time.Millisecond)})
	if says := fetch.OwnSession(c); !strings.Contains(says, "a session of its own") {
		t.Errorf("a run's report says %q", says)
	}
	ctx, cancel := context.WithTimeout(fetch.WithOwnConnection(t.Context()), 10*time.Second)
	defer cancel()
	if _, err := fetch.FetchCollector(ctx, b.Addr, c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	b.seen(func() {
		if len(b.clientIDs) != 1 || !strings.HasPrefix(b.clientIDs[0], "pue-") || !b.cleanSessions[0] {
			t.Errorf("the run connected as %q, clean session %v", b.clientIDs, b.cleanSessions)
		}
	})
}

// A session the broker kept is brought to the collector's topics: one added
// is subscribed to, one removed unsubscribed from, and those it has left
// alone. A process that has not seen the session subscribes to them all.
func TestAnMQTTPersistentSessionFollowsTheTopics(t *testing.T) {
	b := newMQTTBroker(t, false)
	own := MQTTConfig{Topics: []string{"a", "b"}, QoS: 1, ClientID: "exporter-2", PersistentSession: true}
	seen := func(what, subscribed, unsubscribed string) {
		t.Helper()
		b.seen(func() {
			if fmt.Sprint(b.subscribed) != subscribed || fmt.Sprint(b.unsubscribed) != unsubscribed {
				t.Errorf("%s: subscribed to %v and unsubscribed from %v, want %s and %s", what, b.subscribed, b.unsubscribed, subscribed, unsubscribed)
			}
		})
	}
	mqttDoc(t, mqttCollector(t, own), b.Addr, nil)
	b.seen(func() {
		b.session = true
		b.queued = []mqttSent{{topic: "a", payload: "1", qos: 1}, {topic: "a", payload: "2", qos: 1}}
	})
	own.Topics = []string{"b", "c"}
	c := mqttCollector(t, own)
	for range 2 {
		if doc := mqttDoc(t, c, b.Addr, nil); len(doc.Messages) != 2 {
			t.Errorf("the messages are %+v", doc.Messages)
		}
		seen("topics changed", "[[a b] [c]]", "[[a]]")
	}

	// Another process, whose first scrape has room for one message: the
	// second is left with the broker, not acknowledged. The next scrape
	// asks again, as no SUBACK was read, and is refused.
	mqttSessions.mu.Lock()
	mqttSessions.topics = nil
	mqttSessions.mu.Unlock()
	b.seen(func() { b.acks = 0 })
	own.MaxMessages = 1
	if doc := mqttDoc(t, mqttCollector(t, own), b.Addr, nil); len(doc.Messages) != 1 {
		t.Errorf("the messages are %+v", doc.Messages)
	}
	testutil.WaitFor(t, "the scrape's DISCONNECT", func() bool {
		done := false
		b.seen(func() { done = b.disconnects == 4 })
		return done
	})
	seen("another process", "[[a b] [c] [b c]]", "[[a]]")
	b.seen(func() {
		if b.acks != 1 {
			t.Errorf("%d messages acknowledged, want the one read", b.acks)
		}
		b.queued, b.subackRefuse = nil, true
	})
	if _, err := fetch.FetchCollector(context.Background(), b.Addr, c, fetch.RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), `the broker refused the subscription to "b"`) {
		t.Errorf("a refused subscription: %v", err)
	}
}

// keep_connection makes one connection and keeps it: the next scrape
// answers at once from what came on it, the last message of each topic and
// how many came; the connection is pinged, counted for the collector's
// self-metrics, closed with a DISCONNECT when no scrape used it for
// idle_timeout, and made again by the scrape after.
func TestAnMQTTKeptConnectionAnswersFromWhatCame(t *testing.T) {
	b := newMQTTBroker(t, false)
	b.seen(func() { b.retained = []mqttSent{{topic: "line/speed", payload: "10", retained: true}} })
	idle := model.Duration(1200 * time.Millisecond)
	const window = 800 * time.Millisecond
	c := mqttCollector(t, MQTTConfig{Topics: []string{"line/#"}, KeepAlive: model.Duration(time.Second), Window: model.Duration(window)}, func(r *model.RequestConfig) { r.KeepConnection = true; r.IdleTimeout = &idle })
	first := mqttDoc(t, c, b.Addr, nil)
	if !first.Connection.Kept || !first.Connection.New || len(first.Messages) != 1 || !first.Messages[0].Retained {
		t.Fatalf("the first scrape: %+v", first)
	}
	b.publish(mqttSent{topic: "line/speed", payload: "11"})
	b.publish(mqttSent{topic: "line/speed", payload: "12"})
	b.publish(mqttSent{topic: "line/state", payload: `"run"`})
	// A scrape that waited for the window would take as long every time;
	// one that does not may, on a busy machine, take it now and then.
	var second mqttDocument
	fastest := time.Hour
	testutil.WaitFor(t, "a scrape of the kept connection that does not wait, with every message", func() bool {
		start := time.Now()
		second = mqttDoc(t, c, b.Addr, nil)
		fastest = min(fastest, time.Since(start))
		return second.Connection.Received == 4 && fastest < window
	})
	if second.Connection.New || len(second.Messages) != 2 || *second.Messages[0].Payload != "12" || second.Messages[0].Count != 3 || second.Messages[0].Retained || second.Messages[1].Topic != "line/state" {
		t.Fatalf("the second scrape: %+v", second)
	}
	if open, made := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name); open != 1 || made != 1 || b.Accepted() != 1 {
		t.Errorf("%d open, %d made, %d accepted; want one connection for every scrape", open, made, b.Accepted())
	}
	// Left alone past idle_timeout, the connection is pinged, then closed.
	testutil.WaitFor(t, "the idle connection to close with a DISCONNECT", func() bool {
		open, _ := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name)
		closed := false
		b.seen(func() { closed = b.disconnects == 1 && b.pings > 0 })
		return open == 0 && closed
	})
	if third := mqttDoc(t, c, b.Addr, nil); !third.Connection.New || b.Accepted() != 2 {
		t.Errorf("the scrape after the connection closed: %+v on %d connections", third.Connection, b.Accepted())
	}
	// A configuration without the collector closes its connection.
	fetch.FollowConfiguration(nil, nil)
	if open, made := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name); open != 0 || made != 0 {
		t.Errorf("%d open and %d made after the collector went", open, made)
	}
}

// A debug run on a connection of its own takes another client identifier
// than the collector's, with which the broker would end the kept one.
func TestAnMQTTConnectionOfARunsOwnLeavesTheKeptOneAlone(t *testing.T) {
	b := newMQTTBroker(t, false)
	c := mqttCollector(t, MQTTConfig{Topics: []string{"line/#"}, ClientID: "exporter-9", Window: model.Duration(10 * time.Millisecond)}, func(r *model.RequestConfig) { r.KeepConnection = true })
	t.Cleanup(fetch.CloseConnections)
	mqttDoc(t, c, b.Addr, nil)
	ctx, cancel := context.WithTimeout(fetch.WithOwnConnection(t.Context()), 10*time.Second)
	defer cancel()
	if _, err := fetch.FetchCollector(ctx, b.Addr, c, fetch.RequestOverrides{}, nil); err != nil {
		t.Fatal(err)
	}
	b.seen(func() {
		if len(b.clientIDs) != 2 || b.clientIDs[0] != "exporter-9" || !strings.HasPrefix(b.clientIDs[1], "pue-") {
			t.Errorf("the client identifiers are %q", b.clientIDs)
		}
	})
	if third := mqttDoc(t, c, b.Addr, nil); third.Connection.New {
		t.Error("the kept connection was made again")
	}
}

// The scrape that makes a kept connection reads it for its window, which is
// no idle time: an idle_timeout shorter than the window does not close the
// connection under it, and the connection is kept for the next scrape.
func TestAnMQTTKeptConnectionIsNotIdleWhileItsFirstScrapeReadsIt(t *testing.T) {
	b := newMQTTBroker(t, false)
	b.seen(func() { b.retained = []mqttSent{{topic: "line/speed", payload: "10", retained: true}} })
	// An idle_timeout half the window, and long enough that the second
	// scrape, at once, comes within it on a loaded machine.
	idle := model.Duration(time.Second)
	c := mqttCollector(t, MQTTConfig{Topics: []string{"line/#"}, KeepAlive: model.Duration(time.Second), Window: model.Duration(2 * time.Second)}, func(r *model.RequestConfig) { r.KeepConnection = true; r.IdleTimeout = &idle })
	first := mqttDoc(t, c, b.Addr, nil)
	if !first.Connection.Kept || !first.Connection.New || len(first.Messages) != 1 {
		t.Fatalf("the first scrape: %+v", first)
	}
	if second := mqttDoc(t, c, b.Addr, nil); second.Connection.New || b.Accepted() != 1 {
		t.Errorf("the second scrape, at once: %+v, %d connections", second, b.Accepted())
	}
}

// The connections kept are at most mqttMaxKept: a scrape that would make
// one more fails, saying so, until one of them has ended, whose place the
// next is given; and a connection that could not be made takes no place.
func TestTheMQTTConnectionsKeptAreBounded(t *testing.T) {
	saved := mqttMaxKept.Get()
	mqttMaxKept.Set(1)
	t.Cleanup(func() { mqttMaxKept.Set(saved) })
	b := newMQTTBroker(t, false)
	refusing := newMQTTBroker(t, false)
	refusing.seen(func() { refusing.refuse = 3 })
	c := mqttCollector(t, MQTTConfig{Topics: []string{"line/{{param_line}}"}, Window: model.Duration(10 * time.Millisecond)}, func(r *model.RequestConfig) { r.KeepConnection = true })
	line := func(name string) fetch.RequestOverrides {
		return fetch.RequestOverrides{Params: map[string]string{"param_line": name}}
	}
	if _, err := fetch.FetchCollector(context.Background(), refusing.Addr, c, line("a"), nil); err == nil || !strings.Contains(err.Error(), "server unavailable") {
		t.Fatalf("err=%v, want the broker's refusal", err)
	}
	if _, err := fetch.FetchCollector(context.Background(), b.Addr, c, line("a"), nil); err != nil {
		t.Fatalf("after a connection that was not made: %v", err)
	}
	if _, err := fetch.FetchCollector(context.Background(), b.Addr, c, line("b"), nil); err == nil || !strings.Contains(err.Error(), "the exporter keeps 1 MQTT connections already") {
		t.Errorf("err=%v, want the bound named", err)
	}
	// The broker ends the first connection, and its place is free.
	b.Close()
	other := newMQTTBroker(t, false)
	testutil.WaitFor(t, "the kept connection to end", func() bool {
		open, _ := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name)
		return open == 0
	})
	if _, err := fetch.FetchCollector(context.Background(), other.Addr, c, line("b"), nil); err != nil {
		t.Errorf("after the first connection ended: %v", err)
	}
}

// The kept connections' messages are bounded all together: past the bound a
// message is dropped and counted, and a connection that ends makes room.
func TestTheMQTTMessagesKeptAreBoundedTogether(t *testing.T) {
	saved := mqttMaxKeptBytes.Get()
	mqttMaxKeptBytes.Set(mqttKeptBytes.Load() + 3000)
	t.Cleanup(func() { mqttMaxKeptBytes.Set(saved) })
	broker := func() *mqttBroker {
		b := newMQTTBroker(t, false)
		b.seen(func() { b.retained = []mqttSent{{topic: "a", payload: strings.Repeat("x", 2000)}} })
		return b
	}
	first, second, third := broker(), broker(), broker()
	c := mqttCollector(t, MQTTConfig{Topics: []string{"#"}, Window: model.Duration(50 * time.Millisecond)}, func(r *model.RequestConfig) { r.KeepConnection = true })
	if doc := mqttDoc(t, c, first.Addr, nil); len(doc.Messages) != 1 {
		t.Fatalf("the first broker's document %+v", doc)
	}
	if doc := mqttDoc(t, c, second.Addr, nil); len(doc.Messages) != 0 || doc.Connection.Dropped != 1 {
		t.Errorf("past the bound: %d messages, %d dropped, want the one dropped", len(doc.Messages), doc.Connection.Dropped)
	}
	first.Close()
	testutil.WaitFor(t, "the first connection to end", func() bool {
		open, _ := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name)
		return open == 1
	})
	if doc := mqttDoc(t, c, third.Addr, nil); len(doc.Messages) != 1 {
		t.Errorf("after the first connection ended: %+v, want its room taken", doc)
	}
}

// A scrape that waits for a kept connection another scrape is making
// gives up at its own deadline, and not at the other's.
func TestAnMQTTScrapeWaitingForAKeptConnectionHoldsItsDeadline(t *testing.T) {
	silent := testutil.NewTCPStub(t, func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) })
	c := mqttCollector(t, MQTTConfig{Topics: []string{"a"}}, func(r *model.RequestConfig) { r.KeepConnection = true })
	making := make(chan struct{})
	ctx, end := context.WithCancel(context.Background())
	defer end()
	go func() {
		defer close(making)
		_, _ = fetch.FetchCollector(ctx, silent.Addr, c, fetch.RequestOverrides{Timeout: 30 * time.Second}, nil)
	}()
	testutil.WaitFor(t, "the first scrape to connect", func() bool { return silent.Accepted() == 1 })
	_, err := fetch.FetchCollector(context.Background(), silent.Addr, c, fetch.RequestOverrides{Timeout: 100 * time.Millisecond}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err=%v, want the scrape's own deadline", err)
	}
	select {
	case <-making:
		t.Error("the scrape waited until the other one gave up")
	default:
	}
	end()
	<-making
}

// What a kept connection remembers is counted as the document counts it,
// a JSON payload twice: messages that would not fit the response limit
// together are dropped and counted, and the scrape is answered.
func TestAnMQTTKeptConnectionKeepsWhatFitsTheDocument(t *testing.T) {
	b := newMQTTBroker(t, false)
	payload := `{"text":"` + strings.Repeat("x", 380) + `"}`
	b.seen(func() {
		b.retained = []mqttSent{{topic: "a", payload: payload}, {topic: "b", payload: payload}, {topic: "c", payload: payload}}
	})
	c := mqttCollector(t, MQTTConfig{Topics: []string{"#"}}, func(r *model.RequestConfig) { r.KeepConnection = true })
	c.Limits.MaxResponseBytes = 1024
	doc := mqttDoc(t, c, b.Addr, nil)
	if len(doc.Messages) != 1 || doc.Connection.Dropped != 2 || doc.Connection.Received != 3 {
		t.Errorf("%d messages kept, %d dropped of %d; want one that fits and two dropped", len(doc.Messages), doc.Connection.Dropped, doc.Connection.Received)
	}
}

// A window that ends early for the scrape's deadline is an answer cut short,
// and one that ran its length is not.
func TestAnMQTTWindowTheDeadlineEndedIsCutShort(t *testing.T) {
	b := newMQTTBroker(t, false)
	for _, tc := range []struct {
		window time.Duration
		kept   bool
		cut    bool
	}{{50 * time.Millisecond, false, false}, {time.Minute, false, true}, {time.Minute, true, true}} {
		c := mqttCollector(t, MQTTConfig{Topics: []string{"a"}, Window: model.Duration(tc.window)}, func(r *model.RequestConfig) { r.KeepConnection = tc.kept })
		// The broker has to be connected to within the deadline.
		testutil.GrowDeadline(t, 500*time.Millisecond, func(timeout time.Duration) error {
			var cut atomic.Bool
			_, err := fetch.FetchCollector(fetch.WithCutShort(context.Background(), &cut), b.Addr, c, fetch.RequestOverrides{Timeout: timeout}, nil)
			if err != nil || cut.Load() != tc.cut {
				return fmt.Errorf("a window of %s, kept %t: %w, cut short %t, want %t", tc.window, tc.kept, err, cut.Load(), tc.cut)
			}
			return nil
		})
	}
}

// A window longer than the keep alive is pinged through, so that the
// broker does not give the connection up in the middle of it.
func TestAnMQTTScrapePingsThroughALongWindow(t *testing.T) {
	b := newMQTTBroker(t, false)
	c := mqttCollector(t, MQTTConfig{Topics: []string{"a"}, KeepAlive: model.Duration(time.Second), Window: model.Duration(1300 * time.Millisecond)})
	mqttDoc(t, c, b.Addr, nil)
	pings := 0
	b.seen(func() { pings = b.pings })
	if pings == 0 {
		t.Error("no PINGREQ was sent in a window longer than the keep alive")
	}
}

// A broker that refuses the connection, or a subscription, fails the
// scrape, saying which and why, and never with the password.
func TestAnMQTTScrapeFailsOnARefusal(t *testing.T) {
	password := testutil.WriteFile(t, "password", "hunter2\n")
	c := mqttCollector(t, MQTTConfig{Topics: []string{"secret/#"}}, testutil.WithAccount("exporter", password))
	b := newMQTTBroker(t, false)
	b.seen(func() { b.refuse = 5 })
	ctx, trace := fetch.WithRequestTrace(context.Background())
	_, err := fetch.FetchCollector(ctx, b.Addr, c, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "CONNECT of mqtt://"+b.Addr+": the broker refused the connection: not authorized") {
		t.Errorf("err=%v, want the refusal", err)
	}
	if shown := fmt.Sprint(err, trace.Requests()); strings.Contains(shown, "hunter2") {
		t.Errorf("the error or the trace holds the password: %s", shown)
	}
	// A return code MQTT does not define is a value of the answer, not
	// told to whoever called the probe.
	b = newMQTTBroker(t, false)
	b.seen(func() { b.refuse = 77 })
	_, err = fetch.FetchCollector(context.Background(), b.Addr, c, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "return code 77, which MQTT 3.1.1 does not define") || strings.Contains(model.CallerText(err), "return code 77") {
		t.Errorf("err=%v, told %q", err, model.CallerText(err))
	}
	b = newMQTTBroker(t, false)
	b.seen(func() { b.subackRefuse = true })
	_, err = fetch.FetchCollector(context.Background(), b.Addr, c, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), `the broker refused the subscription to "secret/#"`) {
		t.Errorf("err=%v, want the subscription's refusal", err)
	}
	// A text MQTT cannot say the length of is not sent cut short.
	long := mqttCollector(t, MQTTConfig{Topics: []string{"a"}}, testutil.WithAccount(strings.Repeat("u", 70000), password))
	b = newMQTTBroker(t, false)
	_, err = fetch.FetchCollector(context.Background(), b.Addr, long, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "longer than 65535 bytes") {
		t.Errorf("err=%v; want the length refused", err)
	}
	stub := testutil.NewTCPStub(t, func(conn net.Conn) {
		_, _ = io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\n\r\n")
	})
	_, err = fetch.FetchCollector(context.Background(), stub.Addr, c, fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "is the target an MQTT broker?") {
		t.Errorf("err=%v, want what is no broker named", err)
	}
}

// An mqtts:// target is TLS, verified with the collector's tls block, and
// its certificate is what $tls describes; a target without a scheme is TLS
// too when the collector has a tls block.
func TestAnMQTTSTargetIsTLS(t *testing.T) {
	b := newMQTTBroker(t, true)
	b.seen(func() { b.retained = []mqttSent{{topic: "a", payload: "1"}} })
	c := mqttCollector(t, MQTTConfig{Topics: []string{"a"}, MaxMessages: 1}, func(r *model.RequestConfig) { r.TLS = model.TLSConfig{CAFile: b.CAFile} })
	for _, target := range []string{"mqtts://" + b.Addr, b.Addr} {
		resp, err := fetch.FetchCollector(context.Background(), target, c, fetch.RequestOverrides{}, nil)
		if err != nil || resp.Trip == nil || resp.Trip.TLSConnection == nil {
			t.Errorf("%s: %v, %+v", target, err, resp)
		}
	}
	if label, err := fetch.RequestLabelFor(b.Addr, c, fetch.RequestOverrides{}); err != nil || label != "mqtts://"+b.Addr {
		t.Errorf("the label is %q, %v", label, err)
	}
	if _, err := fetch.FetchCollector(context.Background(), "mqtt://"+b.Addr, c, fetch.RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), "target asks for plaintext with mqtt://, but request.tls is set") {
		t.Errorf("mqtt:// beside a tls block: %v", err)
	}
}

// A collector is refused at load for what no subscription can be made of.
func TestMQTTConfigurationRules(t *testing.T) {
	second := model.Duration(time.Second)
	negative := model.Duration(-time.Second)
	// 0 keeps a connection as long as its collector is configured.
	never := model.Duration(0)
	mqttCollector(t, MQTTConfig{Topics: []string{"a"}}, func(r *model.RequestConfig) { r.KeepConnection = true; r.IdleTimeout = &never })
	for name, tc := range map[string]struct {
		own    MQTTConfig
		change func(*model.RequestConfig)
		want   string
	}{
		"no topics":      {MQTTConfig{}, nil, "request.topics is required"},
		"hash":           {MQTTConfig{Topics: []string{"a/#/b"}}, nil, "has a # that is not the whole last level"},
		"plus":           {MQTTConfig{Topics: []string{"a/b+"}}, nil, "has a + that is not a whole level"},
		"twice":          {MQTTConfig{Topics: []string{"a", "a"}}, nil, `request.topics[1] "a" is written twice`},
		"qos":            {MQTTConfig{Topics: []string{"a"}, QoS: 2}, nil, "request.qos 2 is not 0 or 1"},
		"keep alive":     {MQTTConfig{Topics: []string{"a"}, KeepAlive: model.Duration(-time.Second)}, nil, "request.keep_alive is negative"},
		"session no id":  {MQTTConfig{Topics: []string{"a"}, PersistentSession: true}, nil, "request.persistent_session without request.client_id"},
		"both":           {MQTTConfig{Topics: []string{"a"}, PersistentSession: true, ClientID: "x"}, func(r *model.RequestConfig) { r.KeepConnection = true }, "both request.persistent_session and request.keep_connection"},
		"idle alone":     {MQTTConfig{Topics: []string{"a"}}, func(r *model.RequestConfig) { r.IdleTimeout = &second }, "request.idle_timeout without request.keep_connection"},
		"idle negative":  {MQTTConfig{Topics: []string{"a"}}, func(r *model.RequestConfig) { r.KeepConnection = true; r.IdleTimeout = &negative }, "request.idle_timeout is negative"},
		"password alone": {MQTTConfig{Topics: []string{"a"}}, func(r *model.RequestConfig) { r.PasswordFile = "/p" }, "request.password_file without request.username"},
	} {
		c := &model.Collector{Name: "broker", Request: model.RequestConfig{Type: fetch.RequestTypeMQTT, Own: tc.own}}
		if tc.change != nil {
			tc.change(&c.Request)
		}
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want %q", name, err, tc.want)
		}
	}
}

// A broker among the collector's denied targets is refused before it is
// connected to, and before its account's files are read:
// a missing one does not hide the refusal.
func TestAnMQTTCollectorHoldsTheTargetPolicy(t *testing.T) {
	b := newMQTTBroker(t, false)
	c := mqttCollector(t, MQTTConfig{Topics: []string{"a"}}, func(r *model.RequestConfig) {
		r.Username, r.PasswordFile = "exporter", filepath.Join(t.TempDir(), "none")
		r.DeniedTargets = []string{"127.0.0.0/8"}
	})
	if _, err := fetch.FetchCollector(context.Background(), b.Addr, c, fetch.RequestOverrides{}, nil); !errors.Is(err, fetch.ErrTargetRefused) || b.Accepted() != 0 {
		t.Errorf("err=%v, %d connections; want the target refused", err, b.Accepted())
	}
}

// A reload that keeps a collector but changes how its kept connection is
// made or read (its topics, max_messages, idle_timeout, target policy and
// the like) closes the connection made under the old definition, which no
// scrape asks for any more: with idle_timeout 0 it would otherwise stay
// open, subscribed and pinged, until the collector is removed. One that a
// static target's account still uses is kept.
func TestAReloadClosesTheMQTTConnectionOfAChangedCollector(t *testing.T) {
	b := newMQTTBroker(t, false)
	idle := model.Duration(0)
	c := mqttCollector(t, MQTTConfig{Topics: []string{"line/#"}, Window: model.Duration(10 * time.Millisecond)}, func(r *model.RequestConfig) { r.KeepConnection = true; r.IdleTimeout = &idle })
	mqttDoc(t, c, b.Addr, nil)
	target := model.StaticTarget{Name: "t", Collector: c.Name, Target: b.Addr}
	target.Request.Username, target.Request.PasswordFile = "meter", writeMQTTPassword(t)
	if _, err := fetch.FetchCollector(context.Background(), b.Addr, c, fetch.TargetOverrides(&target), nil); err != nil {
		t.Fatal(err)
	}
	if open, _ := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name); open != 2 {
		t.Fatalf("%d connections open, want the collector's and the target's", open)
	}
	// The same configuration followed again closes nothing.
	fetch.FollowConfiguration([]model.Collector{*c}, []model.StaticTarget{target})
	if open, _ := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name); open != 2 {
		t.Fatalf("%d connections open after the same configuration, want both kept", open)
	}
	changed := mqttCollector(t, MQTTConfig{Topics: []string{"other/#"}, Window: model.Duration(10 * time.Millisecond)}, func(r *model.RequestConfig) { r.KeepConnection = true; r.IdleTimeout = &idle })
	fetch.FollowConfiguration([]model.Collector{*changed}, nil)
	testutil.WaitFor(t, "the connections of the old definition to close with a DISCONNECT", func() bool {
		open, _ := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name)
		closed := false
		b.seen(func() { closed = b.disconnects == 2 })
		return open == 0 && closed
	})
	if doc := mqttDoc(t, changed, b.Addr, nil); !doc.Connection.New {
		t.Errorf("the changed collector's scrape: %+v, want a new connection", doc.Connection)
	}
}

// writeMQTTPassword writes a password file for a test.
func writeMQTTPassword(t *testing.T) string {
	t.Helper()
	path := t.TempDir() + "/password"
	if err := os.WriteFile(path, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A reload that lets go of a kept connection while a scrape is making it
// closes it once that scrape has read it, rather than the scrape keeping
// it: with idle_timeout 0 it would stay open for good, of a collector no
// longer configured.
func TestAReloadWhileAnMQTTConnectionIsMadeClosesIt(t *testing.T) {
	b := newMQTTBroker(t, false)
	b.seen(func() { b.subscribing, b.hold = make(chan struct{}, 1), make(chan struct{}) })
	idle := model.Duration(0)
	c := mqttCollector(t, MQTTConfig{Topics: []string{"line/#"}, Window: model.Duration(10 * time.Millisecond)}, func(r *model.RequestConfig) { r.KeepConnection = true; r.IdleTimeout = &idle })
	scraped := make(chan error, 1)
	go func() {
		_, err := fetch.FetchCollector(context.Background(), b.Addr, c, fetch.RequestOverrides{}, nil)
		scraped <- err
	}()
	<-b.subscribing
	fetch.FollowConfiguration(nil, nil)
	close(b.hold)
	if err := <-scraped; err != nil {
		t.Fatalf("the scrape that made the connection: %v", err)
	}
	testutil.WaitFor(t, "the connection to close with a DISCONNECT", func() bool {
		open, _ := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name)
		closed := false
		b.seen(func() { closed = b.disconnects == 1 })
		return open == 0 && closed
	})
}

// A reload that lets go of a kept connection while the scrape that made it
// reads it for its window leaves it to that scrape, which has its answer and
// closes the connection then. At shutdown it is closed at once.
func TestAReloadInTheWindowOfAnMQTTScrapeLeavesItsConnection(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		b := newMQTTBroker(t, false)
		b.seen(func() { b.retained = []mqttSent{{topic: "line/speed", payload: "10", retained: true}} })
		c := mqttCollector(t, MQTTConfig{Topics: []string{"line/#"}, Window: model.Duration(700 * time.Millisecond)}, func(r *model.RequestConfig) { r.KeepConnection = true })
		scraped := make(chan error, 1)
		go func() {
			_, err := fetch.FetchCollector(context.Background(), b.Addr, c, fetch.RequestOverrides{}, nil)
			scraped <- err
		}()
		testutil.WaitFor(t, "the connection to be made", func() bool {
			open, _ := fetch.CollectorConnections(fetch.RequestTypeMQTT, c.Name)
			return open == 1
		})
		if shutdown {
			fetch.CloseConnections()
		} else {
			fetch.FollowConfiguration(nil, nil)
		}
		if err := <-scraped; !shutdown && err != nil {
			t.Errorf("the scrape a reload came in the middle of: %v", err)
		}
		testutil.WaitFor(t, "the connection to close with a DISCONNECT", func() bool {
			closed := false
			b.seen(func() { closed = b.disconnects == 1 })
			return closed
		})
	}
}

// However the broker ends a kept connection, a scrape makes another. One
// that went silent is found by its unanswered pings, half as long again
// after the broker's last word as keep_alive.
func TestAnMQTTConnectionTheBrokerEndedIsMadeAgain(t *testing.T) {
	b := newMQTTBroker(t, false)
	b.seen(func() { b.retained = []mqttSent{{topic: "line/speed", payload: "10", retained: true}} })
	c := mqttCollector(t, MQTTConfig{Topics: []string{"line/#"}, KeepAlive: model.Duration(time.Second), Window: model.Duration(50 * time.Millisecond)}, func(r *model.RequestConfig) { r.KeepConnection = true })
	fetchtest.CheckReopens(t, fetchtest.NewRelay(t, b.Addr), fetchtest.Kept{
		Collector: c, Settles: 3 * time.Second, Target: func(addr string) string { return addr },
	})
}

// As many sessions as are remembered are all remembered: one of them read
// again does not have the others forgotten.
func TestTheSessionsRememberedAreKept(t *testing.T) {
	var sessions mqttSessionTopics
	settings := func(i int) mqttSettings {
		return mqttSettings{collector: &model.Collector{}, label: fmt.Sprint("broker ", i), topics: []string{"a"}}
	}
	for i := range mqttSessionsMost {
		sessions.has(settings(i))
	}
	sessions.has(settings(0))
	if n := len(sessions.topics); n != mqttSessionsMost {
		t.Errorf("%d sessions are remembered, want %d", n, mqttSessionsMost)
	}
	sessions.has(settings(mqttSessionsMost))
	if n := len(sessions.topics); n != 1 {
		t.Errorf("%d sessions are remembered past the bound, want the new one", n)
	}
}
