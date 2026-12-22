package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/mongotest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// mongoCollector is a mongodb collector edited by edit, validated.
func mongoCollector(t *testing.T, edit func(*model.Collector, *MongoDBConfig)) *model.Collector {
	t.Helper()
	c, own := &model.Collector{Name: "mongo", Request: model.RequestConfig{Type: fetch.RequestTypeMongoDB}}, MongoDBConfig{}
	if edit != nil {
		edit(c, &own)
	}
	c.Request.Own = own
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// withAccount logs in as user with password.
func withAccount(t *testing.T, user, password string) func(*model.Collector, *MongoDBConfig) {
	return func(c *model.Collector, _ *MongoDBConfig) {
		c.Request.Username, c.Request.PasswordFile = user, testutil.WriteFile(t, "password", password+"\n")
	}
}

// mongoDoc scrapes target with c and reads the answer's document, as JSON
// hands it on.
func mongoDoc(t *testing.T, c *model.Collector, target string) (mongoDocument, map[string]any, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{}, nil)
	if err != nil {
		return mongoDocument{}, nil, err
	}
	var doc mongoDocument
	var raw map[string]any
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v in %s", err, resp.Body)
	}
	_ = json.Unmarshal(resp.Body, &raw)
	return doc, raw, nil
}

// replicaServer is a stand-in member of a replica set with a user, two
// databases, one with two collections, an index each and a view, and answers
// that carry a checksum, a cursor's batch one document long.
func replicaServer(t *testing.T) *mongotest.Server {
	t.Helper()
	s := mongotest.Start(t)
	s.Edit(func(s *mongotest.Server) {
		s.Users = map[string]string{"monitor": "s3cret"}
		s.Hello = map[string]any{"isWritablePrimary": true, "setName": "rs0", "hosts": []any{"db1:27017", "db2:27017"}}
		s.ServerStatus["localTime"] = mongotest.Date(1_700_000_000_123)
		s.ServerStatus["electionId"] = mongotest.ObjectID{0x7f, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 0, 0, 3}
		s.ServerStatus["nan"] = math.NaN()
		s.ReplSet = map[string]any{"set": "rs0", "myState": int32(1), "members": []any{
			map[string]any{"name": "db1:27017", "stateStr": "PRIMARY", "optime": map[string]any{"ts": mongotest.Timestamp{T: 1_700_000_000, I: 3}}},
			map[string]any{"name": "db2:27017", "stateStr": "SECONDARY", "optime": map[string]any{"ts": mongotest.Timestamp{T: 1_699_999_990, I: 1}}},
		}}
		s.Databases = []mongotest.Database{
			{Name: "admin", SizeOnDisk: 40960, Stats: map[string]any{"collections": int32(1), "dataSize": 1024.0}},
			{Name: "shop", SizeOnDisk: 1 << 20, Stats: map[string]any{"collections": int32(2), "objects": int64(1500), "storageSize": 819200.0}, Collections: map[string]map[string]any{
				"orders":         {"count": int32(1000), "size": 512000, "storageSize": 409600, "nindexes": int32(1), "totalIndexSize": 36864, "indexSizes": map[string]any{"_id_": 36864}},
				"system.profile": {"count": int32(3), "size": 300},
				"customers":      {"count": int32(500), "size": 128000, "storageSize": 102400, "nindexes": int32(2), "totalIndexSize": 40960, "indexSizes": map[string]any{"_id_": 20480, "email_1": 20480}},
			}, Views: []string{"recent_orders"}},
		}
		s.Batch, s.Checksum = 1, true
	})
	return s
}

// A scrape logs in with SCRAM-SHA-256 and reads the server's hello, its
// version, its serverStatus and its replica set's status, each database's
// size and dbStats, and, with collection_stats, each collection's stats
// but views', its cursors followed past their first batch. The BSON reads
// into JSON as the type says: a date in Unix seconds, an ObjectId in hex, a
// timestamp's seconds, NaN null; and the metadata every answer of a replica
// set carries is taken out.
func TestAMongoDBScrapeReadsTheServer(t *testing.T) {
	s := replicaServer(t)
	c := mongoCollector(t, func(c *model.Collector, own *MongoDBConfig) {
		withAccount(t, "monitor", "s3cret")(c, own)
		own.CollectionStats = true
	})
	doc, raw, err := mongoDoc(t, c, s.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Version != "7.0.14" || doc.Hello["setName"] != "rs0" || doc.Hello["isWritablePrimary"] != true || len(doc.Errors) != 0 || doc.TLS {
		t.Errorf("version %q, hello %v, errors %q", doc.Version, doc.Hello, doc.Errors)
	}
	status := raw["server_status"].(map[string]any)
	connections, _ := status["connections"].(map[string]any)
	if status["localTime"] != 1700000000.123 || status["electionId"] != "7fffffff0000000000000003" || status["nan"] != nil || connections["current"] != 5.0 || status["$clusterTime"] != nil || status["ok"] != nil {
		t.Errorf("server_status %v", status)
	}
	members, _ := doc.ReplSetStatus["members"].([]any)
	if len(members) != 2 || members[1].(map[string]any)["optime"].(map[string]any)["ts"] != 1699999990.0 {
		t.Errorf("repl_set_status %v", doc.ReplSetStatus)
	}
	got := []string{}
	for _, d := range doc.Databases {
		got = append(got, d.Name+" "+formatJSON(d.SizeOnDisk)+" "+formatJSON(d.Stats["collections"]))
	}
	if want := []string{"admin 40960 1", "shop 1048576 2"}; !slices.Equal(got, want) {
		t.Errorf("databases %v, want %v", got, want)
	}
	got = []string{}
	for _, c := range doc.Collections {
		got = append(got, c.Database+"."+c.Name+" "+formatJSON(c)+"")
	}
	want := []string{
		`shop.customers {"database":"shop","name":"customers","count":500,"size":128000,"storage_size":102400,"indexes":2,"total_index_size":40960,"index_sizes":{"_id_":20480,"email_1":20480}}`,
		`shop.orders {"database":"shop","name":"orders","count":1000,"size":512000,"storage_size":409600,"indexes":1,"total_index_size":36864,"index_sizes":{"_id_":36864}}`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("collections\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if asked := s.Asked(); !slices.Equal(asked[:4], []string{"hello", "saslStart", "saslContinue", "buildInfo"}) || !slices.Contains(asked, "getMore") {
		t.Errorf("asked %v", asked)
	}
}

func formatJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A login with SCRAM-SHA-1 hashes the password as MongoDB stores it, and
// one a server before 4.4 ends with an empty saslContinue is ended so. A
// password that is not the user's fails the scrape, as does a mechanism the
// user has no credentials of. A command the user lacks the role for says
// where the roles are; a scrape without a login of a server that needs one
// reads hello alone, and says to log in.
func TestAMongoDBLogin(t *testing.T) {
	s := replicaServer(t)
	s.Edit(func(s *mongotest.Server) { s.EmptyExchange = true })
	sha1Login := mongoCollector(t, func(c *model.Collector, own *MongoDBConfig) {
		withAccount(t, "monitor", "s3cret")(c, own)
		own.AuthMechanism = mechanismSHA1
	})
	if doc, _, err := mongoDoc(t, sha1Login, s.Addr); err != nil || doc.ServerStatus == nil {
		t.Errorf("SCRAM-SHA-1 with an empty exchange: %v", err)
	}
	s.Edit(func(s *mongotest.Server) { s.Refuse["replSetGetStatus"] = true })
	if doc, _, err := mongoDoc(t, sha1Login, s.Addr); err != nil || len(doc.Errors) != 1 || !strings.HasSuffix(doc.Errors[0], "answered replSetGetStatus with error 13 Unauthorized: not authorized on admin to execute command { replSetGetStatus: 1 }; the user lacks a role the command needs, which docs/MONGODB.md#the-user lists") {
		t.Errorf("a command the user lacks the role for: %v, %+v", err, doc)
	}
	s.Edit(func(s *mongotest.Server) { delete(s.Refuse, "replSetGetStatus") })
	if _, _, err := mongoDoc(t, mongoCollector(t, withAccount(t, "monitor", "wrong")), s.Addr); err == nil || !strings.Contains(err.Error(), `refused the SCRAM-SHA-256 login of "monitor" on admin: the user is not of that database, or the password is not the user's`) {
		t.Errorf("a wrong password: %v", err)
	}
	s.Edit(func(s *mongotest.Server) { s.Mechanisms = []string{"SCRAM-SHA-1"} })
	if _, _, err := mongoDoc(t, mongoCollector(t, withAccount(t, "monitor", "s3cret")), s.Addr); err == nil || !strings.Contains(err.Error(), "refused the SCRAM-SHA-256 login") {
		t.Errorf("a mechanism the user has none of: %v", err)
	}
	doc, _, err := mongoDoc(t, mongoCollector(t, nil), s.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Hello == nil || doc.ServerStatus != nil || doc.Databases != nil || len(doc.Errors) != 3 || !strings.HasSuffix(doc.Errors[0], "answered serverStatus with error 13 Unauthorized: command serverStatus requires authentication; the server asks for a login, which request.username and password_file make") {
		t.Errorf("without a login: hello %v, errors %q", doc.Hello, doc.Errors)
	}
}

// A server before 4.4.2 is asked isMaster where hello is not known; one
// outside a replica set has no replica set status, which is no error; a
// command the user lacks the role for is an error of the document, its part
// null, and the rest read; request.databases chooses the databases read.
func TestTheCommandsOfAMongoDBScrape(t *testing.T) {
	s := replicaServer(t)
	s.Edit(func(s *mongotest.Server) {
		s.Users, s.NoHello, s.ReplSet, s.Checksum = nil, true, nil, false
		s.Refuse["dbStats"] = true
	})
	doc, _, err := mongoDoc(t, mongoCollector(t, func(_ *model.Collector, own *MongoDBConfig) { own.Databases = []string{"sho.*"} }), s.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Hello["setName"] != "rs0" || doc.ReplSetStatus != nil || len(doc.Databases) != 1 || doc.Databases[0].Name != "shop" || doc.Databases[0].Stats != nil || doc.Collections != nil {
		t.Errorf("hello %v, repl %v, databases %+v", doc.Hello, doc.ReplSetStatus, doc.Databases)
	}
	if want := []string{s.Addr + " answered dbStats with error 13 Unauthorized: not authorized on shop to execute command { dbStats: 1 }; the server asks for a login, which request.username and password_file make"}; !slices.Equal(doc.Errors, want) {
		t.Errorf("errors %q", doc.Errors)
	}
	if asked := s.Asked(); asked[0] != "hello" || asked[1] != "isMaster" {
		t.Errorf("asked %v", asked)
	}
}

// Answers past the response limit fail the scrape as the limit's failure;
// what answers in another protocol, or closes the connection unanswered,
// as a TLS listener does a plaintext one, fails it saying so.
func TestAMongoDBScrapeFailsAsItShould(t *testing.T) {
	s := replicaServer(t)
	s.Edit(func(s *mongotest.Server) { s.Users = nil })
	small := mongoCollector(t, func(c *model.Collector, _ *MongoDBConfig) { c.Request.MaxResponseBytes = 400 })
	if _, _, err := mongoDoc(t, small, s.Addr); !errors.Is(err, model.ErrLimitExceeded) {
		t.Errorf("past the limit: %v", err)
	}
	// A server of another protocol answers its own way, or closes the
	// connection.
	answering := func(answer string) string {
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				if answer == "" {
					_ = conn.Close()
					continue
				}
				_, _ = conn.Write([]byte(answer))
			}
		}()
		return ln.Addr().String()
	}
	if _, _, err := mongoDoc(t, mongoCollector(t, nil), answering("HTTP/1.1 400 Bad Request\r\n\r\n")); err == nil || !strings.Contains(err.Error(), "which is not MongoDB's wire protocol") {
		t.Errorf("an HTTP server: %v", err)
	}
	// 21 bytes that answer request 1 with OP_MSG, saying a checksum follows
	// and too short for one.
	short := "\x15\x00\x00\x00\x00\x00\x00\x00\x01\x00\x00\x00\xdd\x07\x00\x00\x01\x00\x00\x00\x00"
	if _, _, err := mongoDoc(t, mongoCollector(t, nil), answering(short)); err == nil || !strings.Contains(err.Error(), "too short for the checksum it says it has, which is not MongoDB's wire protocol") {
		t.Errorf("a checksum that does not fit: %v", err)
	}
	if _, _, err := mongoDoc(t, mongoCollector(t, nil), answering("")); err == nil || !strings.Contains(err.Error(), "a target of one is written tls://host:port") {
		t.Errorf("a closed connection: %v", err)
	}
	// Over TLS, the server already has what it asks, and the error says
	// nothing of it.
	if err := (&mongoConn{server: "db1:27017", tls: true}).fail("hello", "reading the answer to", io.EOF); err.Error() != "db1:27017 closed the connection while reading the answer to hello" {
		t.Errorf("over TLS: %v", err)
	}
}

// A mongodb collector's own keys are refused when they are not one of
// their values, and auth_source and auth_mechanism without a login; a
// target is host, host:port or tls://host:port, port 27017.
func TestAMongoDBCollectorIsValidated(t *testing.T) {
	for _, c := range []struct {
		edit func(*model.Collector, *MongoDBConfig)
		want string
	}{
		{func(_ *model.Collector, own *MongoDBConfig) { own.AuthSource = "admin" }, "without request.username"},
		{func(c *model.Collector, own *MongoDBConfig) {
			c.Request.Username, c.Request.PasswordFile, own.AuthSource = "u", "/p", "my.db"
		}, `request.auth_source "my.db" is no database's name`},
		{func(c *model.Collector, own *MongoDBConfig) {
			c.Request.Username, c.Request.PasswordFile, own.AuthMechanism = "u", "/p", "PLAIN"
		}, `request.auth_mechanism is "PLAIN"`},
		{func(c *model.Collector, _ *MongoDBConfig) { c.Request.Username = "u" }, "sets only one of request.username and password_file"},
		{func(_ *model.Collector, own *MongoDBConfig) { own.Databases = []string{"("} }, `request.databases[0] "(" is no regular expression`},
		{func(_ *model.Collector, own *MongoDBConfig) { own.Compression = "snappy" }, `request.compression is "snappy"; want zlib or none`},
	} {
		col, own := &model.Collector{Name: "mongo", Request: model.RequestConfig{Type: fetch.RequestTypeMongoDB}}, MongoDBConfig{}
		c.edit(col, &own)
		col.Request.Own = own
		if err := fetch.ValidateRequest(col); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v, want %q", err, c.want)
		}
	}
	c := mongoCollector(t, withAccount(t, "u", "p"))
	if own := mongoRequest(c); own.AuthSource != "admin" || own.AuthMechanism != mechanismSHA256 {
		t.Errorf("defaults %+v", own)
	}
	for target, want := range map[string]string{
		"db1":                 "mongodb://db1:27017",
		"db1:27018":           "mongodb://db1:27018",
		"tls://db1":           "tls://db1:27017",
		"mongodb://db1":       "mongodb://db1:27017",
		"mongodb://u:p@db1":   "user",
		"mongodb+srv://db1":   "scheme",
		"db1:27017/?ssl=true": "path",
		"db1,db2:27017":       "a character that no host name or address has",
	} {
		label, err := mongoRequester{}.Label(target, c, fetch.RequestOverrides{})
		got := label
		if err != nil {
			got = err.Error()
		}
		if !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", target, got, want)
		}
	}
}

// A target without a scheme of a collector with a tls block is TLS, so its
// login never goes in the clear; mongodb://, which asks for plaintext, is refused.
func TestAMongoDBTargetIsTLSWithATLSBlock(t *testing.T) {
	c := mongoCollector(t, func(c *model.Collector, _ *MongoDBConfig) { c.Request.TLS.Set = true })
	for target, want := range map[string]string{"db1": "tls://db1:27017", "tls://db1": "tls://db1:27017"} {
		if label, err := fetch.RequestLabelFor(target, c, fetch.RequestOverrides{}); err != nil || label != want {
			t.Errorf("%s: label %q, %v, want %q", target, label, err, want)
		}
	}
	if label, err := fetch.RequestLabelFor("mongodb://db1", c, fetch.RequestOverrides{}); err == nil || !strings.Contains(err.Error(), "target asks for plaintext with mongodb://, but request.tls is set") {
		t.Errorf("mongodb:// beside a tls block: label %q, %v", label, err)
	}
	var first [1]byte
	stub := testutil.NewTCPStub(t, func(conn net.Conn) { _, _ = io.ReadFull(conn, first[:]) })
	if _, _, err := mongoDoc(t, c, stub.Addr); err == nil || !strings.Contains(err.Error(), "TLS handshake with "+stub.Addr) {
		t.Errorf("a server in plaintext: %v", err)
	}
}

// BSON that does not read is refused saying why: a length that does not
// fit, an element of no type, a string without its NUL, documents nested
// past the limit.
func TestBSONThatDoesNotRead(t *testing.T) {
	nested := bsonDoc{{"a", 1}}
	for range bsonMaxDepth + 1 {
		nested = bsonDoc{{"a", nested}}
	}
	for _, c := range []struct {
		b    []byte
		want string
	}{
		{[]byte{5, 0, 0, 0}, "a document's length does not fit it"},
		{[]byte{8, 0, 0, 0, 0x20, 'a', 0, 0}, "an element is of type 0x20"},
		{[]byte{14, 0, 0, 0, 0x02, 'a', 0, 2, 0, 0, 0, 'x', 'y', 0}, "a string is not ended by NUL"},
		{nested.encode(), "documents nest more than"},
		{append(bsonDoc{{"a", 1}}.encode(), 0), "1 bytes follow the document"},
	} {
		if _, err := decodeBSON(c.b); err == nil || !strings.Contains(err.Error(), c.want) || !errors.Is(err, errBSON) {
			t.Errorf("%v: %v, want %q", c.b, err, c.want)
		}
	}
	doc, err := decodeBSON(bsonDoc{{"s", "x"}, {"n", 5}, {"l", int64(-2)}, {"b", true}, {"bin", bsonBinary("hi")}, {"list", []bsonDoc{{{"k", 1}}}}}.encode())
	if err != nil || formatJSON(doc) != `{"b":true,"bin":"aGk=","l":-2,"list":[{"k":1}],"n":5,"s":"x"}` {
		t.Errorf("%s %v", formatJSON(doc), err)
	}
}

// A database of more collections than a scrape reads fails it, saying to
// narrow the databases, and the cursor of its listing, left with more, is
// killed rather than left open on the server.
func TestACursorLeftWithMoreIsKilled(t *testing.T) {
	s := mongotest.Start(t)
	collections := map[string]map[string]any{}
	for i := range mongoMaxCollections + 200 {
		collections[fmt.Sprintf("c%04d", i)] = map[string]any{"count": int32(1)}
	}
	s.Edit(func(s *mongotest.Server) {
		s.Databases = []mongotest.Database{{Name: "big", Stats: map[string]any{}, Collections: collections}}
		s.Batch = 100
	})
	c := mongoCollector(t, func(_ *model.Collector, own *MongoDBConfig) { own.CollectionStats = true })
	if _, _, err := mongoDoc(t, c, s.Addr); err == nil || !strings.Contains(err.Error(), "narrow request.databases") {
		t.Fatalf("err=%v, want the bound", err)
	}
	if !slices.Contains(s.Asked(), "killCursors") {
		t.Error("the listing's cursor was not killed")
	}
}

// A compressed answer is read as the OP_MSG it wraps, its size held to the
// response limit in place of what it took on the wire; one that is cut
// short, wraps another opcode, says a size no message has, uses another
// compressor or does not inflate to its size is no answer.
func TestACompressedAnswerIsCheckedAsItIsRead(t *testing.T) {
	message := append(make([]byte, 16), []byte("0123456789abcdef")...)
	wrapped := compressed(message)[16:]
	conn := &mongoConn{server: "db:27017", limit: 1 << 20, left: 1 << 20}
	out, err := conn.decompress("hello", int64(16+len(wrapped)), wrapped)
	if err != nil || string(out) != "0123456789abcdef" {
		t.Fatalf("%q %v", out, err)
	}
	edit := func(at int, b byte) []byte {
		w := slices.Clone(wrapped)
		w[at] = b
		return w
	}
	for name, c := range map[string]struct {
		rest []byte
		want string
	}{
		"cut short":      {wrapped[:8], "a compressed message cut short"},
		"another opcode": {edit(0, 0xd4), "a compressed opcode 2004, not OP_MSG's"},
		"a size of none": {edit(4, 2), "a compressed message of 2 bytes"},
		"snappy":         {edit(8, 1), "compressed with compressor 1, not zlib's"},
		"no zlib":        {edit(9, 0), "a compressed message that does not read"},
		"shorter":        {edit(4, 40), "does not read as the 40 bytes it says"},
	} {
		conn := &mongoConn{server: "db:27017", limit: 1 << 20, left: 1 << 20}
		if _, err := conn.decompress("hello", int64(16+len(c.rest)), c.rest); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	small := &mongoConn{server: "db:27017", limit: 20, left: 20 - int64(16+len(wrapped))}
	if _, err := small.decompress("hello", int64(16+len(wrapped)), wrapped); !errors.Is(err, model.ErrLimitExceeded) {
		t.Errorf("an answer inflating past the limit: %v", err)
	}
}
