package mongodb

import (
	"os"
	"slices"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/mongotest"
)

// With keep_connection scrapes share a connection that logged in once, and
// say hello on it, so that the document has the server's role of now. A
// changed password logs in again.
func TestAKeptMongoDBConnection(t *testing.T) {
	for name, compression := range map[string]string{"uncompressed": "", "zlib": "zlib"} {
		t.Run(name, func(t *testing.T) {
			s := replicaServer(t)
			s.Edit(func(s *mongotest.Server) { s.Compressors = []string{"zlib"} })
			c := mongoCollector(t, func(c *model.Collector, own *MongoDBConfig) {
				withAccount(t, "monitor", "s3cret")(c, own)
				c.Request.KeepConnection, own.Compression, own.CollectionStats = true, compression, true
			})
			kept := fetchtest.Kept{Collector: c, Server: s.Addr, Target: func(addr string) string { return addr }, Passing: []string{"duration_seconds"}}
			fetchtest.CheckKept(t, kept)
			logins := func() (n int) {
				for _, command := range s.Asked() {
					if command == "saslStart" {
						n++
					}
				}
				return n
			}
			before := logins()
			fetchtest.CheckKeptLogin(t, kept, func() {
				if err := os.WriteFile(c.Request.PasswordFile, []byte("another"), 0o600); err != nil {
					t.Fatal(err)
				}
				s.Edit(func(s *mongotest.Server) { s.Users = map[string]string{"monitor": "another"} })
			})
			if n := logins() - before; n != 2 {
				t.Errorf("four scrapes with two passwords logged in %d times, want 2", n)
			}
			s.Edit(func(s *mongotest.Server) {
				s.Hello = map[string]any{"isWritablePrimary": false, "secondary": true, "setName": "rs0"}
			})
			if _, _, err := mongoDoc(t, c, s.Addr); err != nil {
				t.Fatal(err)
			}
			if doc, _, err := mongoDoc(t, c, s.Addr); err != nil || doc.Hello["secondary"] != true || doc.Compression != compression {
				t.Errorf("after a failover hello is %v, compression %q, %v", doc.Hello, doc.Compression, err)
			}
			fetchtest.CheckKeptFields(t, *c)
		})
	}
}

// A server that has no hello is greeted with isMaster on a kept connection
// too, and a refused command is the document's error on each scrape, not a
// reason to connect again.
func TestAKeptMongoDBConnectionToAnOldServer(t *testing.T) {
	t.Cleanup(fetch.CloseConnections)
	s := replicaServer(t)
	s.Edit(func(s *mongotest.Server) { s.NoHello, s.Refuse["serverStatus"] = true, true })
	c := mongoCollector(t, func(c *model.Collector, own *MongoDBConfig) {
		withAccount(t, "monitor", "s3cret")(c, own)
		c.Request.KeepConnection = true
	})
	for range 3 {
		if doc, _, err := mongoDoc(t, c, s.Addr); err != nil || len(doc.Errors) != 1 {
			t.Fatalf("errors %q, %v", doc.Errors, err)
		}
	}
	asked := s.Asked()
	hello := func(command string) bool { return command == "hello" }
	if first := slices.IndexFunc(asked, hello); first < 0 || slices.ContainsFunc(asked[first+1:], hello) {
		t.Errorf("the server was asked %q, want hello once", asked)
	}
	if open, made := fetch.CollectorConnections(fetch.RequestTypeMongoDB, "mongo"); open != 1 || made != 1 {
		t.Errorf("%d connections open and %d made, want 1 and 1", open, made)
	}
}
