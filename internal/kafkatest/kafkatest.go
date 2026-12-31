// Package kafkatest is a stand-in Kafka cluster for the tests of the kafka
// request type. Each broker is a TCP server, or a TLS one with httptest's
// certificate, which verifies it for 127.0.0.1 and whose file it writes, all answering Kafka's protocol at the versions
// the type sends:
//   - ApiVersions, with the versions a test may narrow to play an old
//     broker;
//   - SaslHandshake and SaslAuthenticate, for PLAIN, SCRAM-SHA-256,
//     SCRAM-SHA-512 and OAUTHBEARER against the users and the token the
//     test gave it, refusing every other request before a login when it
//     has mechanisms;
//   - Metadata, of the brokers, topics and partitions the test gave it;
//   - ListGroups, of the groups each broker coordinates, DescribeGroups
//     and OffsetFetch, of one group or, a flexible version, of many, and
//     ConsumerGroupDescribe, a flexible version, of the
//     groups of Kafka 4's consumer protocol, which DescribeGroups describes
//     as dead, as Kafka 4 does;
//   - ListOffsets, of the partitions each broker leads, NOT_LEADER for the
//     rest;
//   - DescribeLogDirs, of each broker's one log directory and the replicas
//     it holds, and DescribeConfigs, of the topics' settings;
//   - Fetch v4, of the record batches a test gave a partition its broker
//     leads (Batch, CommitBatch).
//
// A test may answer a request itself, with any bytes, to play a broken or
// hostile broker, and stop a broker to play one that is down. It records
// every request each broker was sent. It imports nothing but the standard
// library.
package kafkatest

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"hash"
	"hash/crc32"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The API keys the stand-in answers.
const (
	Fetch            int16 = 1
	ListOffsets      int16 = 2
	Metadata         int16 = 3
	OffsetFetch      int16 = 9
	DescribeGroups   int16 = 15
	ListGroups       int16 = 16
	SaslHandshake    int16 = 17
	APIVersions      int16 = 18
	DescribeConfigs  int16 = 32
	DescribeLogDirs  int16 = 35
	SaslAuthenticate int16 = 36
	// ConsumerGroupDescribe, and OffsetFetch from version 6 on, are the
	// flexible versions the stand-in speaks.
	ConsumerGroupDescribe int16 = 69
)

// Error codes a test may set.
const (
	NotLeader          int16 = 6
	TopicAuthorization int16 = 29
	GroupAuthorization int16 = 30
	StorageError       int16 = 56
	GroupIDNotFound    int16 = 69
)

// Cluster is a stand-in Kafka cluster. Its fields are read under its lock
// by every broker's connections, so a test changes them in Edit once the
// cluster is started.
type Cluster struct {
	mu sync.Mutex
	t  testing.TB
	// ClusterID is the cluster's ID, and Controller the broker that is its
	// controller.
	ClusterID  string
	Controller int32
	Brokers    []*Broker
	Topics     []Topic
	Groups     []Group
	// Mechanisms are the SASL mechanisms the brokers take; with none they
	// take no login. Users are the users and passwords of PLAIN and SCRAM,
	// Token the token of OAUTHBEARER, and Iterations the iterations a SCRAM
	// login is asked to hash the password with, 4096 when 0. BadSignature
	// makes a SCRAM login's last answer a signature of another password.
	Mechanisms []string
	Users      map[string]string
	Token      string
	// CheckToken, when set, judges an OAUTHBEARER token in place of Token,
	// and says why it is refused, "" for one taken.
	CheckToken   func(token string) string
	Iterations   int
	BadSignature bool
	// SessionLifetime is how long a login lasts, as the brokers say it; 0 is
	// for ever.
	SessionLifetime time.Duration
	// Versions narrow the versions ApiVersions says of an API, by its key;
	// {-1, -1} leaves the API out.
	Versions map[int16][2]int16
	// Answer, when it returns bytes, is sent in place of a broker's answer
	// to an API, framed as an answer with the request's correlation ID.
	Answer func(broker int32, api int16) []byte
	// Wait, when set, is called before a broker answers each request,
	// outside the cluster's lock, so that a test can hold an answer back
	// while the cluster answers others.
	Wait func(broker int32, api int16)

	asked  []Asked
	whole  int
	conns  []net.Conn
	closed bool
}

// Broker is a broker of the cluster.
type Broker struct {
	ID int32
	// Host is the host the metadata says the broker is at, 127.0.0.1
	// unless a test sets another name for it, and Addr where it listens,
	// on 127.0.0.1.
	Host string
	Addr string
	Rack *string
	// LogDir is the one log directory DescribeLogDirs lists, /var/lib/kafka
	// when empty, and LogDirError its error. HideLogDirs lists none, as
	// Kafka answers a login without the permission to see them.
	LogDir      string
	LogDirError int16
	HideLogDirs bool
	// CAFile verifies a TLS broker's certificate.
	CAFile   string
	listener net.Listener
}

// Topic is a topic and its partitions, numbered from 0 in their order.
type Topic struct {
	Name       string
	Internal   bool
	Error      int16
	Partitions []Partition
	// Configs are its settings, nil for one shown as null; Sensitive names
	// those DescribeConfigs marks sensitive, and ConfigError fails it for the
	// topic.
	Configs     map[string]*string
	Sensitive   []string
	ConfigError int16
}

// Partition is a partition: its leader, -1 for none, its replicas, in sync
// and offline, its newest and oldest offsets, the error the metadata gives
// it, and the bytes each replica takes, by broker, which DescribeLogDirs
// lists; Future, by broker, is a copy a broker is moving to another
// directory.
type Partition struct {
	Leader                 int32
	Replicas, ISR, Offline []int32
	Newest, Oldest         int64
	// Purged writes so many messages to it after each answer to ListOffsets,
	// and deletes all it then has.
	Purged        int64
	Error         int16
	Sizes, Future map[int32]int64
	// Batches are its record batches, in order of offset, which Fetch
	// answers from; its offsets from Oldest to Newest are theirs.
	// FetchError fails Fetch of it.
	Batches    []Batch
	FetchError int16
}

// Group is a consumer group, coordinated by Coordinator, which lists it,
// with the offsets it committed by topic and partition. DescribeError fails
// DescribeGroups for it.
type Group struct {
	Name, Protocol, State string
	Members               int
	Coordinator           int32
	Offsets               map[string]map[int32]int64
	DescribeError         int16
	// OffsetsError fails OffsetFetch for it, and -1 leaves it out of the
	// answer about several.
	OffsetsError int16
	// Assigned are what DescribeGroups gives each member of a group of the
	// classic protocol, in order, its partitions by topic, written as the
	// consumer protocol writes them; a member past them is given bytes that
	// are no assignment.
	Assigned []map[string][]int32
	// Consumer makes it a group of Kafka 4's consumer protocol (KIP-848),
	// which ConsumerGroupDescribe describes, failing with ConsumerError.
	Consumer      bool
	ConsumerError int16
}

// Asked is a request a broker was sent.
type Asked struct {
	Broker int32
	API    int16
}

// New starts a cluster of n brokers, numbered from 1, over TLS when
// secure. The test's cleanup stops them. Broker 1 is the controller.
func New(t testing.TB, n int, secure bool) *Cluster {
	t.Helper()
	c := &Cluster{t: t, ClusterID: "stand-in-cluster", Controller: 1}
	var config *tls.Config
	caFile := ""
	if secure {
		// httptest's own certificate, for 127.0.0.1 and example.com.
		issuer := httptest.NewUnstartedServer(nil)
		issuer.StartTLS()
		certificate, ca := issuer.TLS.Certificates[0], issuer.Certificate()
		issuer.Close()
		caFile = filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}), 0o600); err != nil {
			t.Fatal(err)
		}
		config = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	}
	var wg sync.WaitGroup
	for i := range n {
		id := int32(i + 1) //nolint:gosec // a few brokers
		var listen net.ListenConfig
		listener, err := listen.Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		if config != nil {
			listener = tls.NewListener(listener, config)
		}
		c.Brokers = append(c.Brokers, &Broker{ID: id, Host: "127.0.0.1", Addr: listener.Addr().String(), CAFile: caFile, listener: listener})
		wg.Go(func() {
			var conns sync.WaitGroup
			for {
				conn, err := listener.Accept()
				if err != nil {
					conns.Wait()
					return
				}
				// Kept before it is served, so that the cleanup, once it has
				// closed the connections, has none left to wait for.
				if !c.track(conn) {
					_ = conn.Close()
					continue
				}
				conns.Go(func() {
					defer conn.Close()
					c.serve(id, conn)
				})
			}
		})
	}
	t.Cleanup(func() {
		for _, b := range c.Brokers {
			_ = b.listener.Close()
		}
		c.closeAll()
		wg.Wait()
	})
	return c
}

// track keeps conn, to close it when the test ends, and says false once
// the connections have been closed, when conn is to be closed at once.
func (c *Cluster) track(conn net.Conn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	c.conns = append(c.conns, conn)
	return true
}

// CloseAll closes every connection still open, and every one accepted
// after.
func (c *Cluster) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	for _, conn := range c.conns {
		_ = conn.Close()
	}
}

// Disconnect closes every connection open, as brokers that restart do, and
// takes new ones.
func (c *Cluster) Disconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, conn := range c.conns {
		_ = conn.Close()
	}
	c.conns = nil
}

// Edit changes the cluster under its lock.
func (c *Cluster) Edit(edit func(*Cluster)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	edit(c)
}

// Stop stops broker id, which then refuses connections until the test
// ends: its port is held by a socket that never listens (hold), so no
// other test's server, of this run or another beside it, takes the port
// a closed listener would free and answers in the broker's place. Like
// testutil.RefusingAddress, it binds a socket of unix's.
func (c *Cluster) Stop(id int32) {
	c.mu.Lock()
	b := c.broker(id)
	c.mu.Unlock()
	_ = b.listener.Close()
	hold(c.t, b.Addr)
}

// Asked are the requests the brokers were sent, in order.
func (c *Cluster) Asked() []Asked {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.asked)
}

// WholeMetadata is how many requests asked the metadata of every topic.
func (c *Cluster) WholeMetadata() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.whole
}

func (c *Cluster) broker(id int32) *Broker {
	for _, b := range c.Brokers {
		if b.ID == id {
			return b
		}
	}
	return nil
}

// session is a connection's login: whether it is done, and SCRAM's state
// between its two messages.
type session struct {
	authed     bool
	challenged bool
	mechanism  string
	user       string
	firstBare  string
	serverPart string
	salt       []byte
	iterations int
}

// serve answers the requests of a connection to broker id until it ends.
func (c *Cluster) serve(id int32, conn net.Conn) {
	c.mu.Lock()
	s := &session{authed: len(c.Mechanisms) == 0}
	c.mu.Unlock()
	for {
		var size [4]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		frame := make([]byte, binary.BigEndian.Uint32(size[:]))
		if _, err := io.ReadFull(conn, frame); err != nil {
			return
		}
		r := &reader{b: frame}
		api, version, correlation := r.i16(), r.i16(), r.i32()
		r.str() // client_id
		if api == ConsumerGroupDescribe || (api == OffsetFetch && version >= 6) {
			r.tags() // the flexible header's
		}
		c.mu.Lock()
		wait := c.Wait
		c.mu.Unlock()
		if wait != nil {
			wait(id, api)
		}
		c.mu.Lock()
		c.asked = append(c.asked, Asked{Broker: id, API: api})
		var body []byte
		if c.Answer != nil {
			body = c.Answer(id, api)
		}
		if body == nil {
			if !s.authed && api != APIVersions && api != SaslHandshake && api != SaslAuthenticate {
				c.mu.Unlock()
				return // as a broker closes an unauthenticated connection
			}
			body = c.answer(id, api, version, r, s)
		}
		c.mu.Unlock()
		if body == nil {
			return
		}
		out := binary.BigEndian.AppendUint32(nil, uint32(len(body)+4)) //nolint:gosec // a small frame
		out = binary.BigEndian.AppendUint32(out, uint32(correlation))  //nolint:gosec // the field's bits
		if _, err := conn.Write(append(out, body...)); err != nil {
			return
		}
	}
}

// answer is broker id's answer to a request, nil for one it closes the
// connection on.
func (c *Cluster) answer(id int32, api, version int16, r *reader, s *session) []byte {
	w := &writer{}
	switch api {
	case APIVersions:
		c.apiVersions(w)
	case SaslHandshake:
		c.saslHandshake(w, r, s)
	case SaslAuthenticate:
		c.saslAuthenticate(w, version, r, s)
	case Metadata:
		c.metadata(w, r)
	case ListGroups:
		c.listGroups(w, id)
	case DescribeGroups:
		c.describeGroups(w, id, r)
	case OffsetFetch:
		c.offsetFetch(w, version, r)
	case ListOffsets:
		c.listOffsets(w, id, r)
	case Fetch:
		c.fetch(w, id, r)
	case DescribeLogDirs:
		c.describeLogDirs(w, id, r)
	case DescribeConfigs:
		c.describeConfigs(w, r)
	case ConsumerGroupDescribe:
		c.consumerGroupDescribe(w, id, r)
	default:
		return nil
	}
	return w.b
}

// apiVersions writes the answer to APIVersions: the APIs and versions the
// cluster speaks, with Versions over the defaults.
func (c *Cluster) apiVersions(w *writer) {
	spoken := map[int16][2]int16{Fetch: {4, 12}, Metadata: {0, 12}, ListOffsets: {1, 8}, OffsetFetch: {1, 9}, DescribeGroups: {0, 5}, ListGroups: {0, 5}, SaslHandshake: {0, 1}, APIVersions: {0, 3}, DescribeConfigs: {1, 4}, DescribeLogDirs: {1, 4}, SaslAuthenticate: {0, 2}, ConsumerGroupDescribe: {0, 1}}
	for key, versions := range c.Versions {
		spoken[key] = versions
		if versions == [2]int16{-1, -1} {
			delete(spoken, key)
		}
	}
	w.i16(0)
	keys := make([]int16, 0, len(spoken))
	for key := range spoken {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	w.count(len(keys))
	for _, key := range keys {
		w.i16(key)
		w.i16(spoken[key][0])
		w.i16(spoken[key][1])
	}
	w.i32(0)
}

// saslHandshake writes the answer to SaslHandshake: whether the mechanism
// asked for is among Mechanisms.
func (c *Cluster) saslHandshake(w *writer, r *reader, s *session) {
	s.mechanism = r.str()
	switch {
	case len(c.Mechanisms) == 0:
		w.i16(34) // ILLEGAL_SASL_STATE, as a listener without SASL answers
	case slices.Contains(c.Mechanisms, s.mechanism):
		w.i16(0)
	default:
		w.i16(33)
	}
	w.count(len(c.Mechanisms))
	for _, m := range c.Mechanisms {
		w.str(m)
	}
}

// saslAuthenticate writes the answer to SaslAuthenticate: the next step of
// the session's SASL exchange.
func (c *Cluster) saslAuthenticate(w *writer, version int16, r *reader, s *session) {
	answer, failure := c.authenticate(s, r.bytes())
	if failure != "" {
		w.i16(58)
		w.str(failure)
	} else {
		w.i16(0)
		w.i16(-1)
	}
	w.bytes(answer)
	if version >= 1 {
		w.i64(c.SessionLifetime.Milliseconds())
	}
}

// metadata writes the answer to Metadata: the brokers, and every topic or
// those asked for by name.
func (c *Cluster) metadata(w *writer, r *reader) {
	topics := c.Topics
	n := r.i32()
	if n < 0 {
		c.whole++
	} else {
		topics = make([]Topic, n)
		for i := range topics {
			name := r.str()
			topics[i] = Topic{Name: name, Error: 3} // UNKNOWN_TOPIC_OR_PARTITION
			if at := slices.IndexFunc(c.Topics, func(t Topic) bool { return t.Name == name }); at >= 0 {
				topics[i] = c.Topics[at]
			}
		}
	}
	c.namedMetadata(w, topics)
}

func (c *Cluster) namedMetadata(w *writer, topics []Topic) {
	w.i32(0)
	w.count(len(c.Brokers))
	for _, b := range c.Brokers {
		_, port, _ := net.SplitHostPort(b.Addr)
		w.i32(b.ID)
		w.str(b.Host)
		w.i32(atoi(port))
		w.nstr(b.Rack)
	}
	w.str(c.ClusterID)
	w.i32(c.Controller)
	w.count(len(topics))
	for _, t := range topics {
		w.i16(t.Error)
		w.str(t.Name)
		w.bool(t.Internal)
		w.count(len(t.Partitions))
		for i, p := range t.Partitions {
			w.i16(p.Error)
			w.count(i)
			w.i32(p.Leader)
			w.i32(0)
			w.i32s(p.Replicas)
			w.i32s(p.ISR)
			w.i32s(p.Offline)
		}
	}
}

// listGroups writes the answer to ListGroups: the groups broker id coordinates.
func (c *Cluster) listGroups(w *writer, id int32) {
	w.i32(0)
	w.i16(0)
	var mine []Group
	for _, g := range c.Groups {
		if g.Coordinator == id {
			mine = append(mine, g)
		}
	}
	w.count(len(mine))
	for _, g := range mine {
		w.str(g.Name)
		w.str(g.Protocol)
	}
}

// describeGroups writes the answer to DescribeGroups: the groups asked for,
// as their coordinator, id, sees them.
func (c *Cluster) describeGroups(w *writer, id int32, r *reader) {
	n := r.i32()
	w.i32(0)
	w.i32(n)
	for range n {
		name := r.str()
		g := c.group(name)
		code := int16(0)
		switch {
		case g == nil:
			code = GroupIDNotFound
		case g.Coordinator != id:
			code = 16 // NOT_COORDINATOR
		case g.DescribeError != 0:
			code = g.DescribeError
		}
		w.i16(code)
		w.str(name)
		if code == 0 && (g.Consumer || g.Protocol == "share" || g.Protocol == "streams") {
			// As Kafka 4 answers DescribeGroups below v6 of a group of
			// another protocol than the classic one.
			w.str("Dead")
			w.str("")
			w.str("")
			w.i32(0)
			continue
		}
		if code != 0 {
			w.str("")
			w.str("")
			w.str("")
			w.i32(0)
			continue
		}
		w.str(g.State)
		w.str(g.Protocol)
		w.str("range")
		w.count(g.Members)
		for m := range g.Members {
			w.str("member-" + string(rune('a'+m)))
			w.str("client")
			w.str("/10.0.0.1")
			w.bytes([]byte{0, 1})
			if m < len(g.Assigned) {
				w.bytes(consumerAssignment(g.Assigned[m]))
			} else {
				w.bytes([]byte{0, 1})
			}
		}
	}
}

// offsetFetch writes the answer to OffsetFetch: the committed offsets of the
// group asked for, or, at version 8, of each of the groups.
func (c *Cluster) offsetFetch(w *writer, version int16, r *reader) {
	if version >= 8 {
		c.offsetFetchGroups(w, r)
		return
	}
	name := r.str()
	w.i32(0)
	g := c.group(name)
	var topics []string
	if g != nil {
		for topic := range g.Offsets {
			topics = append(topics, topic)
		}
	}
	slices.Sort(topics)
	w.count(len(topics))
	for _, topic := range topics {
		w.str(topic)
		partitions := g.Offsets[topic]
		keys := make([]int32, 0, len(partitions))
		for p := range partitions {
			keys = append(keys, p)
		}
		slices.Sort(keys)
		w.count(len(keys))
		for _, p := range keys {
			w.i32(p)
			w.i64(partitions[p])
			w.i32(-1)
			w.str("")
			w.i16(0)
		}
	}
	if g != nil {
		w.i16(g.OffsetsError)
	} else {
		w.i16(0)
	}
}

// offsetFetchGroups writes the answer to OffsetFetch 8, a flexible version.
// It leaves out a group whose OffsetsError is -1.
func (c *Cluster) offsetFetchGroups(w *writer, r *reader) {
	var groups []*Group
	for n := r.uvarint(); n > 1; n-- {
		name := r.cstr()
		r.uvarint() // topics: null, every one
		r.tags()
		g := c.group(name)
		if g == nil {
			g = &Group{Name: name}
		}
		if g.OffsetsError != -1 {
			groups = append(groups, g)
		}
	}
	w.uvarint(0) // the header's tagged fields
	w.i32(0)     // throttle_time_ms
	w.uvarint(uint64(len(groups)) + 1)
	for _, g := range groups {
		w.cstr(g.Name)
		w.uvarint(uint64(len(g.Offsets)) + 1)
		for topic, partitions := range g.Offsets {
			w.cstr(topic)
			w.uvarint(uint64(len(partitions)) + 1)
			for p, offset := range partitions {
				w.i32(p)
				w.i64(offset)
				w.i32(-1)
				w.uvarint(0) // metadata: null
				w.i16(0)
				w.uvarint(0)
			}
			w.uvarint(0)
		}
		w.i16(g.OffsetsError)
		w.uvarint(0)
	}
	w.uvarint(0)
}

// listOffsets writes the answer to ListOffsets: the oldest or newest offset
// of each partition asked for that broker id leads.
func (c *Cluster) listOffsets(w *writer, id int32, r *reader) {
	r.i32()   // replica_id
	r.take(1) // isolation_level
	w.i32(0)
	n := r.i32()
	w.i32(n)
	for range n {
		name := r.str()
		w.str(name)
		m := r.i32()
		w.i32(m)
		for range m {
			index := r.i32()
			r.i32() // current_leader_epoch
			timestamp := r.i64()
			w.i32(index)
			p := c.partition(name, index)
			if p == nil || p.Leader != id {
				w.i16(NotLeader)
				w.i64(-1)
				w.i64(-1)
				w.i32(-1)
				continue
			}
			offset := p.Newest
			if timestamp == -2 {
				offset = p.Oldest
			}
			w.i16(0)
			w.i64(-1)
			w.i64(offset)
			w.i32(0)
			if p.Purged > 0 {
				p.Newest += p.Purged
				p.Oldest = p.Newest
			}
		}
	}
}

// describeLogDirs writes the answer to DescribeLogDirs: the sizes of the
// partitions broker id holds, in one log directory, all of them or those
// asked for.
func (c *Cluster) describeLogDirs(w *writer, id int32, r *reader) {
	n := r.i32()
	every, asked := n < 0, map[string][]int32{}
	for ; n > 0; n-- {
		topic := r.str()
		for m := r.i32(); m > 0; m-- {
			asked[topic] = append(asked[topic], r.i32())
		}
	}
	w.i32(0)
	b := c.broker(id)
	if b.HideLogDirs {
		w.count(0)
		return
	}
	w.count(1)
	w.i16(b.LogDirError)
	w.str(cmp.Or(b.LogDir, "/var/lib/kafka"))
	type held struct {
		index  int
		size   int64
		future bool
	}
	var topics []string
	mine := map[string][]held{}
	for _, t := range c.Topics {
		for i, p := range t.Partitions {
			if !every && !slices.Contains(asked[t.Name], int32(i)) { //nolint:gosec // a stand-in's few partitions
				continue
			}
			if size, ok := p.Sizes[id]; ok {
				mine[t.Name] = append(mine[t.Name], held{i, size, false})
			}
			if size, ok := p.Future[id]; ok {
				mine[t.Name] = append(mine[t.Name], held{i, size, true})
			}
		}
		if len(mine[t.Name]) > 0 {
			topics = append(topics, t.Name)
		}
	}
	w.count(len(topics))
	for _, topic := range topics {
		w.str(topic)
		w.count(len(mine[topic]))
		for _, h := range mine[topic] {
			w.count(h.index)
			w.i64(h.size)
			w.i64(0)
			w.bool(h.future)
		}
	}
}

// describeConfigs writes the answer to DescribeConfigs: the configs asked for of each topic.
func (c *Cluster) describeConfigs(w *writer, r *reader) {
	n := r.i32()
	w.i32(0)
	w.i32(n)
	for range n {
		r.take(1) // resource_type
		name := r.str()
		var keys []string
		for m := r.i32(); m > 0; m-- {
			keys = append(keys, r.str())
		}
		var t *Topic
		for i := range c.Topics {
			if c.Topics[i].Name == name {
				t = &c.Topics[i]
			}
		}
		code := int16(3) // UNKNOWN_TOPIC_OR_PARTITION
		if t != nil {
			code = t.ConfigError
		}
		w.i16(code)
		if code != 0 {
			w.str("refused by the stand-in")
		} else {
			w.i16(-1)
		}
		w.i8(2)
		w.str(name)
		if code != 0 {
			w.count(0)
			continue
		}
		var shown []string
		for _, key := range keys {
			if _, ok := t.Configs[key]; ok {
				shown = append(shown, key)
			}
		}
		w.count(len(shown))
		for _, key := range shown {
			w.str(key)
			w.nstr(t.Configs[key])
			w.bool(false)
			w.i8(1) // DYNAMIC_TOPIC_CONFIG
			w.bool(slices.Contains(t.Sensitive, key))
			w.count(0)
		}
	}
}

// consumerGroupDescribe writes the answer to ConsumerGroupDescribe: the
// consumer-protocol groups asked for, as their coordinator, id, sees them.
func (c *Cluster) consumerGroupDescribe(w *writer, id int32, r *reader) {
	w.uvarint(0) // the flexible header's tagged fields
	w.i32(0)
	n := r.uvarint()
	w.uvarint(n)
	for n--; n > 0; n-- {
		name := r.cstr()
		g := c.group(name)
		code, said := int16(0), ""
		switch {
		case g == nil || !g.Consumer:
			code, said = GroupIDNotFound, "Group "+name+" is not a consumer group."
		case g.Coordinator != id:
			code = 16
		case g.ConsumerError != 0:
			code = g.ConsumerError
		}
		w.i16(code)
		if said == "" {
			w.uvarint(0)
		} else {
			w.cstr(said)
		}
		w.cstr(name)
		if code != 0 {
			w.cstr("Dead")
			w.i32(0)
			w.i32(0)
			w.cstr("")
			w.uvarint(1)
			w.i32(0)
			w.uvarint(0)
			continue
		}
		w.cstr(g.State)
		w.i32(5)
		w.i32(5)
		w.cstr("uniform")
		w.uvarint(uint64(g.Members) + 1) //nolint:gosec // a few members
		for m := range g.Members {
			w.cstr("member-" + string(rune('a'+m)))
			w.uvarint(0) // instance_id
			w.cstr("eu-1a")
			w.i32(5)
			w.cstr("client")
			w.cstr("/10.0.0.1")
			w.uvarint(2)
			w.cstr("orders")
			w.uvarint(0) // subscribed_topic_regex
			for range 2 {
				w.uvarint(2)
				w.b = append(w.b, make([]byte, 16)...)
				w.cstr("orders")
				w.uvarint(2)
				w.i32(int32(m)) //nolint:gosec // a few members
				w.uvarint(0)
				w.uvarint(0)
			}
			w.uvarint(0)
		}
		w.i32(0)
		w.uvarint(0)
	}
	r.take(1) // include_authorized_operations
	w.uvarint(0)
}

// consumerAssignment is an assignment as the consumer protocol writes it:
// version 3, each topic and its partitions, in order of the topic's name,
// and no user data.
func consumerAssignment(topics map[string][]int32) []byte {
	a := &writer{}
	a.i16(3)
	names := make([]string, 0, len(topics))
	for topic := range topics {
		names = append(names, topic)
	}
	slices.Sort(names)
	a.count(len(names))
	for _, topic := range names {
		a.str(topic)
		a.count(len(topics[topic]))
		for _, p := range topics[topic] {
			a.i32(p)
		}
	}
	a.i32(-1) // user_data, null
	return a.b
}

func (c *Cluster) group(name string) *Group {
	for i := range c.Groups {
		if c.Groups[i].Name == name {
			return &c.Groups[i]
		}
	}
	return nil
}

// fetch writes the answer to Fetch v4: the record batches of each partition
// asked for, from the one that holds the offset asked on, up to the bytes
// asked for of the partition and of the request, the first batch of the
// first partition with one whole whatever its size, and nothing of another
// whose first batch does not fit in those bytes, as Kafka answers from v3 on;
// NOT_LEADER for a partition broker id does not lead and
// OFFSET_OUT_OF_RANGE for an offset before Oldest or past Newest.
func (c *Cluster) fetch(w *writer, id int32, r *reader) {
	r.i32()              // replica_id
	r.i32()              // max_wait_ms
	r.i32()              // min_bytes
	left := int(r.i32()) // max_bytes
	r.take(1)
	w.i32(0)
	sent := false
	n := r.i32()
	w.i32(n)
	for range n {
		name := r.str()
		w.str(name)
		m := r.i32()
		w.i32(m)
		for range m {
			index := r.i32()
			from := r.i64()
			most := int(r.i32())
			w.i32(index)
			p := c.partition(name, index)
			code := int16(0)
			switch {
			case p == nil || p.Leader != id:
				code = NotLeader
			case p.FetchError != 0:
				code = p.FetchError
			case from < p.Oldest || from > p.Newest:
				code = 1 // OFFSET_OUT_OF_RANGE
			}
			w.i16(code)
			if p == nil {
				w.i64(-1)
				w.i64(-1)
			} else {
				w.i64(p.Newest)
				w.i64(p.Newest)
			}
			w.i32(-1) // aborted_transactions: null
			// As a broker reads its log: the batches from the one holding
			// from on, cut where the partition's bound or what is left of
			// the request's ends. The first batch of the first partition that
			// has one is answered whole, and another partition whose first
			// batch would be cut is answered nothing.
			var records []byte
			if code == 0 {
				first := 0
				for _, b := range p.Batches {
					if b.Last < from {
						continue
					}
					if first == 0 {
						first = len(b.Raw)
					}
					records = append(records, b.Raw...)
				}
				bound := max(min(most, left), 0)
				switch {
				case !sent:
					bound = max(bound, first)
				case bound < first:
					bound = 0
				}
				records = records[:min(bound, len(records))]
				sent = sent || len(records) > 0
				left -= len(records)
			}
			w.bytes(records)
		}
	}
}

// Batch is a record batch as Kafka writes it, message format v2, and the
// offset of its last record.
type Batch struct {
	Raw  []byte
	Last int64
}

// Commit is a record of __consumer_offsets: a group's commit of an offset
// of a topic's partition, or with Tombstone its deletion, or with Metadata
// the group's metadata, whose key is of version 2.
type Commit struct {
	Group, Topic        string
	Partition           int32
	Tombstone, Metadata bool
}

// CommitBatch is a record batch of base offset base holding commits, one
// record each, compressed by codec: 0 for none, 1 for gzip; any other is
// written as its attribute over records left as they are. Control makes it
// a control batch, a transaction's marker.
func CommitBatch(base int64, codec int16, control bool, commits ...Commit) Batch {
	records := &writer{}
	for i, c := range commits {
		key := &writer{}
		if c.Metadata {
			key.i16(2)
			key.str(c.Group)
		} else {
			key.i16(1)
			key.str(c.Group)
			key.str(c.Topic)
			key.i32(c.Partition)
		}
		record := &writer{}
		record.i8(0)                     // attributes
		record.varint(0)                 // timestamp_delta
		record.varint(int64(i))          // offset_delta
		record.varint(int64(len(key.b))) //nolint:gosec // short
		record.b = append(record.b, key.b...)
		if c.Tombstone {
			record.varint(-1)
		} else {
			record.varint(8)
			record.i64(100) // the offset committed, as a v1 value begins
		}
		record.varint(0) // headers
		records.varint(int64(len(record.b)))
		records.b = append(records.b, record.b...)
	}
	body := records.b
	if codec == 1 {
		var z bytes.Buffer
		g := gzip.NewWriter(&z)
		_, _ = g.Write(body)
		_ = g.Close()
		body = z.Bytes()
	}
	attributes := codec
	if control {
		attributes |= 0x20
	}
	return batchOf(base, attributes, len(commits), 0, 0, body)
}

// MessageBatch is a record batch of base offset base holding count
// messages, the first written at first and the last at last, in Unix
// milliseconds; logAppend makes its times the broker's (LogAppendTime),
// which writes its append time as the max timestamp. Its records are
// filler: what reads a batch's header reads no record.
func MessageBatch(base int64, count int, first, last int64, logAppend bool) Batch {
	attributes := int16(0)
	if logAppend {
		attributes |= 0x08
	}
	return batchOf(base, attributes, count, first, last, make([]byte, 8*count))
}

// batchOf is a record batch of base offset base, its attributes, the
// count of its records, its base and max timestamps and its records.
func batchOf(base int64, attributes int16, count int, first, latest int64, body []byte) Batch {
	last := int64(max(count-1, 0))
	tail := &writer{}
	tail.i16(attributes)
	tail.i32(int32(last)) //nolint:gosec // short
	tail.i64(first)       // base_timestamp
	tail.i64(latest)      // max_timestamp
	tail.i64(-1)          // producer_id
	tail.i16(-1)          // producer_epoch
	tail.i32(-1)          // base_sequence
	tail.count(count)
	tail.b = append(tail.b, body...)
	crc := crc32.Checksum(tail.b, crc32.MakeTable(crc32.Castagnoli))
	batch := &writer{}
	batch.i64(base)
	batch.count(4 + 1 + 4 + len(tail.b)) // the batch after its length
	batch.i32(0)                         // partition_leader_epoch
	batch.i8(2)                          // magic
	batch.i32(int32(crc))                //nolint:gosec // the checksum's bits
	batch.b = append(batch.b, tail.b...)
	return Batch{Raw: batch.b, Last: base + last}
}

func (c *Cluster) partition(topic string, index int32) *Partition {
	for _, t := range c.Topics {
		if t.Name == topic && index >= 0 && int(index) < len(t.Partitions) {
			return &t.Partitions[index]
		}
	}
	return nil
}

// authenticate takes one SASL message of s's mechanism and answers it, or
// says why it fails.
func (c *Cluster) authenticate(s *session, message []byte) ([]byte, string) {
	refused := "Authentication failed: Invalid username or password"
	switch s.mechanism {
	case "PLAIN":
		parts := strings.Split(string(message), "\x00")
		if len(parts) != 3 || c.Users[parts[1]] == "" || c.Users[parts[1]] != parts[2] {
			return nil, refused
		}
		s.authed = true
		return nil, ""
	case "OAUTHBEARER":
		// A token not taken is answered as Kafka answers it: an error
		// challenge, as JSON, with no error code, and the login failed at
		// the client's %x01 after it.
		token, framed := strings.CutPrefix(string(message), "n,,\x01auth=Bearer ")
		token, ends := strings.CutSuffix(token, "\x01\x01")
		taken := framed && ends && token == c.Token
		if c.CheckToken != nil {
			taken = framed && ends && c.CheckToken(token) == ""
		}
		switch {
		case string(message) == "\x01" && s.challenged:
			return nil, "Authentication failed: invalid token"
		case !taken:
			s.challenged = true
			return []byte(`{"status":"invalid_token"}`), ""
		}
		s.authed = true
		return nil, ""
	}
	newHash := sha256.New
	if s.mechanism == "SCRAM-SHA-512" {
		newHash = sha512.New
	}
	text := string(message)
	if s.firstBare == "" {
		bare, ok := strings.CutPrefix(text, "n,,")
		fields := scramFields(bare)
		if !ok || fields["n"] == "" || fields["r"] == "" {
			return nil, "Authentication failed: invalid SCRAM client-first message"
		}
		s.user, s.firstBare = strings.NewReplacer("=2C", ",", "=3D", "=").Replace(fields["n"]), bare
		s.salt, s.iterations = []byte("stand-in salt"), c.Iterations
		if s.iterations == 0 {
			s.iterations = 4096
		}
		s.serverPart = "r=" + fields["r"] + "server-nonce,s=" + base64.StdEncoding.EncodeToString(s.salt) + ",i=" + strconv.Itoa(s.iterations)
		return []byte(s.serverPart), ""
	}
	fields := scramFields(text)
	password, known := c.Users[s.user]
	withoutProof, _, _ := strings.Cut(text, ",p=")
	salted, _ := pbkdf2.Key(newHash, password, s.salt, s.iterations, newHash().Size())
	clientKey := mac(newHash, salted, "Client Key")
	stored := newHash()
	stored.Write(clientKey)
	authMessage := s.firstBare + "," + s.serverPart + "," + withoutProof
	signature := mac(newHash, stored.Sum(nil), authMessage)
	proof, _ := base64.StdEncoding.DecodeString(fields["p"])
	if !known || len(proof) != len(signature) {
		return nil, refused
	}
	for i := range proof {
		proof[i] ^= signature[i]
	}
	check := newHash()
	check.Write(proof)
	if !bytes.Equal(check.Sum(nil), stored.Sum(nil)) {
		return nil, refused
	}
	serverKey := mac(newHash, salted, "Server Key")
	if c.BadSignature {
		serverKey = mac(newHash, []byte("another password"), "Server Key")
	}
	s.authed = true
	return []byte("v=" + base64.StdEncoding.EncodeToString(mac(newHash, serverKey, authMessage))), ""
}

func mac(newHash func() hash.Hash, key []byte, text string) []byte {
	h := hmac.New(newHash, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}

func scramFields(message string) map[string]string {
	fields := map[string]string{}
	for part := range strings.SplitSeq(message, ",") {
		if key, value, ok := strings.Cut(part, "="); ok && len(key) == 1 {
			fields[key] = value
		}
	}
	return fields
}

// writer builds an answer.
type writer struct{ b []byte }

func (w *writer) i8(v int8)      { w.b = append(w.b, byte(v)) }                          //nolint:gosec // the bits
func (w *writer) i16(v int16)    { w.b = binary.BigEndian.AppendUint16(w.b, uint16(v)) } //nolint:gosec // the bits
func (w *writer) i32(v int32)    { w.b = binary.BigEndian.AppendUint32(w.b, uint32(v)) } //nolint:gosec // the bits
func (w *writer) i64(v int64)    { w.b = binary.BigEndian.AppendUint64(w.b, uint64(v)) } //nolint:gosec // the bits
func (w *writer) str(s string)   { w.i16(int16(len(s))); w.b = append(w.b, s...) }       //nolint:gosec // short
func (w *writer) bytes(b []byte) { w.count(len(b)); w.b = append(w.b, b...) }            //nolint:gosec // short
func (w *writer) bool(v bool) {
	if v {
		w.i8(1)
	} else {
		w.i8(0)
	}
}

// varint writes a record's signed varint, zig-zag encoded.
func (w *writer) varint(v int64) { w.b = binary.AppendVarint(w.b, v) }

// uvarint and cstr write a flexible version's varint and string.
func (w *writer) uvarint(v uint64) { w.b = binary.AppendUvarint(w.b, v) }

func (w *writer) cstr(s string) { w.uvarint(uint64(len(s)) + 1); w.b = append(w.b, s...) }

// count writes the count of an array, or an index, as an int32.
func (w *writer) count(n int) { w.i32(int32(n)) } //nolint:gosec // a stand-in's few items

func (w *writer) nstr(s *string) {
	if s == nil {
		w.i16(-1)
		return
	}
	w.str(*s)
}

func (w *writer) i32s(list []int32) {
	w.count(len(list)) //nolint:gosec // short
	for _, v := range list {
		w.i32(v)
	}
}

// reader reads a request; a short one reads as zeroes.
type reader struct{ b []byte }

func (r *reader) take(n int) []byte {
	if n < 0 || n > len(r.b) {
		r.b = nil
		return make([]byte, max(n, 0))
	}
	out := r.b[:n]
	r.b = r.b[n:]
	return out
}

func (r *reader) i16() int16 { return int16(binary.BigEndian.Uint16(r.take(2))) } //nolint:gosec // the bits
func (r *reader) i32() int32 { return int32(binary.BigEndian.Uint32(r.take(4))) } //nolint:gosec // the bits
func (r *reader) i64() int64 { return int64(binary.BigEndian.Uint64(r.take(8))) } //nolint:gosec // the bits

func (r *reader) str() string {
	n := r.i16()
	if n < 0 {
		return ""
	}
	return string(r.take(int(n)))
}

func (r *reader) bytes() []byte { return r.take(int(r.i32())) }

// uvarint, cstr and tags read a flexible version's varint, string and
// tagged fields.
func (r *reader) uvarint() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.b = nil
		return 0
	}
	r.b = r.b[n:]
	return v
}

func (r *reader) cstr() string {
	n := r.uvarint()
	if n == 0 {
		return ""
	}
	return string(r.take(int(n - 1))) //nolint:gosec // short
}

func (r *reader) tags() {
	for n := r.uvarint(); n > 0; n-- {
		r.uvarint()
		r.take(int(r.uvarint())) //nolint:gosec // short
	}
}

func atoi(s string) int32 {
	n, _ := strconv.Atoi(s)
	return int32(n) //nolint:gosec // a port
}
