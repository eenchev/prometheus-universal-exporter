package mongodb

import (
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/mongotest"
)

// A secondary, which answers a listing or a read only to who says that a
// secondary may, is read as a primary is.
func TestAMongoDBSecondaryIsRead(t *testing.T) {
	s := replicaServer(t)
	s.Edit(func(s *mongotest.Server) {
		s.Hello = map[string]any{"isWritablePrimary": false, "secondary": true, "setName": "rs0"}
	})
	doc, _, err := mongoDoc(t, mongoCollector(t, func(c *model.Collector, own *MongoDBConfig) {
		withAccount(t, "monitor", "s3cret")(c, own)
		own.CollectionStats = true
	}), s.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Errors) != 0 || len(doc.Databases) != 2 || doc.Databases[1].Stats == nil || len(doc.Collections) != 2 {
		t.Errorf("errors %q, databases %+v, collections %+v", doc.Errors, doc.Databases, doc.Collections)
	}
}

// An arbiter, which holds no data, lists no databases, and no error.
func TestAMongoDBArbiterIsRead(t *testing.T) {
	s := replicaServer(t)
	s.Edit(func(s *mongotest.Server) {
		s.Users, s.Hello = nil, map[string]any{"isWritablePrimary": false, "arbiterOnly": true, "setName": "rs0"}
	})
	doc, _, err := mongoDoc(t, mongoCollector(t, nil), s.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Errors) != 0 || doc.Databases == nil || len(doc.Databases) != 0 || doc.ReplSetStatus == nil || doc.ServerStatus == nil {
		t.Errorf("errors %q, databases %v, repl_set_status %v", doc.Errors, doc.Databases, doc.ReplSetStatus)
	}
}

// mongos, which has no replica set status, is read without one. A command
// a server refuses without a code, as mongos refuses replSetGetStatus, is
// an error of the document, not the end of the scrape.
func TestAMongosIsRead(t *testing.T) {
	s := replicaServer(t)
	s.Edit(func(s *mongotest.Server) {
		s.Users, s.Hello = nil, map[string]any{"isWritablePrimary": true, "msg": "isdbgrid"}
	})
	c := mongoCollector(t, nil)
	doc, _, err := mongoDoc(t, c, s.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Errors) != 0 || doc.ReplSetStatus != nil || len(doc.Databases) != 2 || slices.Contains(s.Asked(), "replSetGetStatus") {
		t.Errorf("errors %q, repl_set_status %v, databases %v, asked %q", doc.Errors, doc.ReplSetStatus, doc.Databases, s.Asked())
	}

	uncoded := &mongoCommandError{server: "db1", command: "top", message: "not here"}
	if !refused(uncoded) || uncoded.Error() != "db1 refused top: not here" {
		t.Errorf("without a code: %t, %q", refused(uncoded), uncoded)
	}
}

// A time series collection is among a database's, its count null as the
// server says none; a view is not. How many indexes a sharded collection
// has is not added up over its shards, as its documents are.
func TestMongoDBTimeSeriesAndShardedCollections(t *testing.T) {
	s := replicaServer(t)
	s.Edit(func(s *mongotest.Server) {
		s.Users = nil
		d := &s.Databases[1]
		d.Collections["temps"], d.TimeSeries = map[string]any{"size": int32(363), "nindexes": int32(1)}, []string{"temps"}
	})
	doc, _, err := mongoDoc(t, mongoCollector(t, func(_ *model.Collector, own *MongoDBConfig) {
		own.CollectionStats, own.Databases = true, []string{"shop"}
	}), s.Addr)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, c := range doc.Collections {
		names = append(names, c.Name)
	}
	if want := []string{"customers", "orders", "temps"}; !slices.Equal(names, want) || len(doc.Errors) != 0 {
		t.Fatalf("collections %q, want %q, errors %q", names, want, doc.Errors)
	}
	if c := doc.Collections[2]; c.Count != nil || c.Size != 363 {
		t.Errorf("a time series collection: %s", formatJSON(c))
	}

	s.Edit(func(s *mongotest.Server) { s.Shards = 2 })
	doc, _, err = mongoDoc(t, mongoCollector(t, func(_ *model.Collector, own *MongoDBConfig) {
		own.CollectionStats, own.Databases = true, []string{"shop"}
	}), s.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if c := doc.Collections[0]; c.Count == nil || *c.Count != 1000 || c.Indexes != 2 || c.IndexSizes["_id_"] != 40960 {
		t.Errorf("over two shards: %s", formatJSON(c))
	}
}

// A flag in one pattern of request.databases, as (?i), is its own alone.
func TestMongoDBDatabasePatternsAreApart(t *testing.T) {
	chosen := mongoChosen(MongoDBConfig{Databases: []string{"(?i)shop", "admin|local"}})
	got := []string{}
	for _, name := range []string{"SHOP", "admin", "ADMIN", "local", "Local", "shopping", "adminx"} {
		if chosen.MatchString(name) {
			got = append(got, name)
		}
	}
	if strings.Join(got, " ") != "SHOP admin local" {
		t.Errorf("chosen %q", got)
	}
}
