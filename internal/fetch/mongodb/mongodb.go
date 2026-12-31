package mongodb

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
)

// The mongodb request type asks a MongoDB server (3.6 on), over its own
// wire protocol, for what mongodb_exporter reads: its role in a replica set
// or a sharded cluster, its serverStatus, the replica set's status as the
// server sees it, each database's size, and, when asked, each collection's.
// Its target is one server, host or host:port (port 27017), or
// tls://host:port, which host:port is too when the collector has a tls
// block; a scrape speaks to that server alone, as a direct
// connection does, so each member of a replica set is a target of its own.
// A scrape:
//   - asks hello (isMaster on a server before 4.4.2), and buildInfo;
//   - with request.username, logs in with SCRAM-SHA-256 or SCRAM-SHA-1 on
//     request.auth_source, admin by default;
//   - asks serverStatus and replSetGetStatus, which a server outside a
//     replica set answers that it is not in one, leaving it null;
//   - asks listDatabases and dbStats of each database request.databases
//     chooses;
//   - with request.collection_stats or index_stats, lists each chosen
//     database's collections and asks $collStats or $indexStats of each;
//   - with request.top, asks top.
//
//	request:
//	  type: mongodb
//	  username: monitor
//	  password_file: /etc/exporter/mongo-password
//
// The answer is one JSON document of the answers, their BSON read into JSON
// (bson.go). A command the server refuses, such as one the user lacks the
// role for, is among errors and leaves its part null; a server that cannot
// be reached, a login that fails, and an answer that is not MongoDB's fail
// the scrape.
//
// It needs nothing outside the standard library but golang.org/x/text, for
// SASLprep: no MongoDB driver, which would bring its compression and DNS
// libraries; request.compression speaks zlib, which the standard library
// has.

// MongoDBConfig is a mongodb collector's own request keys.
type MongoDBConfig struct {
	// AuthSource is the database the user is of, admin when left out, and
	// AuthMechanism the SCRAM the login speaks.
	AuthSource    string `yaml:"auth_source"`
	AuthMechanism string `yaml:"auth_mechanism"`
	// Databases are patterns a database's whole name matches to be read,
	// every database when left out.
	Databases []string `yaml:"databases"`
	// CollectionStats asks each chosen database's collections' stats,
	// IndexStats their indexes' use ($indexStats), and Top the time the
	// server spent on each collection (top).
	CollectionStats bool `yaml:"collection_stats"`
	IndexStats      bool `yaml:"index_stats"`
	Top             bool `yaml:"top"`
	// Compression is the compressor the answers are asked in: zlib, or
	// none when left out.
	Compression string `yaml:"compression"`
}

// mongoRequest is a mongodb collector's own keys.
func mongoRequest(c *model.Collector) MongoDBConfig {
	own, _ := c.Request.Own.(MongoDBConfig)
	return own
}

const (
	mongoMethod        = "SERVERSTATUS"
	mongoTimeout       = 30 * time.Second
	mechanismSHA256    = "SCRAM-SHA-256"
	mechanismSHA1      = "SCRAM-SHA-1"
	mongoDefaultSource = "admin"
	// mongoMaxPatterns bounds request.databases, mongoMaxDatabases the
	// databases a scrape reads and mongoMaxCollections the collections it
	// reads the stats of, past which it says to narrow the patterns.
	mongoMaxPatterns    = 100
	mongoMaxDatabases   = 1000
	mongoMaxCollections = 1000
)

// mongoPorts gives each scheme of a target its port.
var mongoPorts = map[string]int{"": 27017, "mongodb": 27017, "tls": 27017}

// mongoMechanisms are the values of request.auth_mechanism, and
// mongoCompressors those of request.compression.
var (
	mongoMechanisms  = []string{mechanismSHA256, mechanismSHA1}
	mongoCompressors = []string{"zlib", "none"}
)

// mongoDatabaseName is a database's name as MongoDB takes one: no blank, no
// /\."$ and at most 63 bytes; the schema takes "" too, auth_source left out.
const mongoDatabaseName = `[^/\\. "$\x00]{1,63}`

var mongoDatabaseNameRE = regexp.MustCompile("^" + mongoDatabaseName + "$")

func init() {
	fetch.RegisterRequestType(mongoConns.Register(&fetch.RequestType{
		Name:              fetch.RequestTypeMongoDB,
		Counters:          []fetch.TypeCounter{{Suffix: "commands_total", Help: "Commands this collector sent, its login's included."}, {Suffix: "command_errors_total", Help: "Those of them answered with an error, or that got no answer."}},
		Fields:            []string{"retry", "username", "password_file", "tls", "allowed_targets", "denied_targets", "keep_connection", "idle_timeout", "connections"},
		Config:            MongoDBConfig{},
		KeyRules:          mongoKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "connections"},
		Requester:         mongoRequester{},
		JSONAnswer:        true,
		TargetHint:        func(*model.Collector) (string, string) { return "MongoDB server", "host, host:27017 or tls://host" },
		AnswerHint:        "Paste the JSON document the exporter makes of the server's answers, as the Response of a run shows it",
		UnusedParams:      fetch.UnusedParamsInLabels,
		Stage:             "mongodb",
		CheckFiles:        fetch.BrokerFileWarnings,
	}))
}

// mongoRequester is the mongodb request type's Requester.
type mongoRequester struct {
	fetch.BrokerTarget[mongoTarget]
}

// mongoTarget is how the targets of the type are written.
type mongoTarget struct{}

// Syntax is the two schemes of a target and their ports.
func (mongoTarget) Syntax() fetch.BrokerSyntax {
	return fetch.BrokerSyntax{Type: "mongodb", TLS: "tls", Ports: mongoPorts}
}

// Method is the http_method label of a mongodb request: what a scrape asks
// for above all.
func (mongoRequester) Method(*model.Collector, fetch.RequestOverrides) string { return mongoMethod }

// Validate checks a mongodb collector's request and fills in its defaults.
func (mongoRequester) Validate(c *model.Collector) error {
	r := mongoRequest(c)
	login := c.Request.Username != ""
	switch {
	case (r.AuthSource != "" || r.AuthMechanism != "") && !login:
		return errors.New("sets request.auth_source or auth_mechanism without request.username; they are of a login, so name its account")
	case r.AuthSource != "" && !mongoDatabaseNameRE.MatchString(r.AuthSource):
		return fmt.Errorf("request.auth_source %q is no database's name; one is 1 to 63 bytes with no blank and none of /\\.\"$", r.AuthSource)
	case r.AuthMechanism != "" && !slices.Contains(mongoMechanisms, r.AuthMechanism):
		return fmt.Errorf("request.auth_mechanism is %q; want SCRAM-SHA-256 or SCRAM-SHA-1", r.AuthMechanism)
	case r.Compression != "" && !slices.Contains(mongoCompressors, r.Compression):
		return fmt.Errorf("request.compression is %q; want zlib or none", r.Compression)
	case len(r.Databases) > mongoMaxPatterns:
		return fmt.Errorf("request.databases has %d patterns, more than %d", len(r.Databases), mongoMaxPatterns)
	}
	for i, pattern := range r.Databases {
		if _, err := regexp.Compile("^(?:" + pattern + ")$"); err != nil || pattern == "" || len(pattern) > 1000 {
			return fmt.Errorf("request.databases[%d] %q is no regular expression of 1 to 1000 bytes (RE2)", i, pattern)
		}
	}
	if login {
		if r.AuthSource == "" {
			r.AuthSource = mongoDefaultSource
		}
		if r.AuthMechanism == "" {
			r.AuthMechanism = mechanismSHA256
		}
	}
	c.Request.Own = r
	if err := fetch.CheckKeepConnection(c); err != nil {
		return err
	}
	return fetch.CheckBrokerAccount(c)
}

// mongoKeyRules is what the configuration schema says of a mongodb
// collector's own keys.
func mongoKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"auth_source":      {"pattern": "^(?:" + mongoDatabaseName + ")?$", "description": "mongodb, with username: the database the user is of, which the login is made on; admin when left out."},
		"auth_mechanism":   {"enum": schemarule.OptionalEnum(mongoMechanisms), "description": "mongodb, with username: SCRAM-SHA-256, the default, or SCRAM-SHA-1, for a user made without SHA-256 credentials or a server before 4.0."},
		"databases":        {"maxItems": mongoMaxPatterns, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 1000}, "description": "mongodb: regular expressions (RE2) a database's whole name matches to be read, dbStats and, with collection_stats, its collections; every database when left out."},
		"collection_stats": {"description": "mongodb: also list each chosen database's collections and read their stats ($collStats): count, size, storage and indexes. false when left out. See docs/MONGODB.md#collections."},
		"index_stats":      {"description": "mongodb: also list each chosen database's collections and read how often each of their indexes was used since the server started ($indexStats). false when left out. See docs/MONGODB.md#index-use."},
		"top":              {"description": "mongodb: also read the time the server spent, and the operations it ran, on each collection of the chosen databases since it started (top), which mongos does not answer. false when left out. See docs/MONGODB.md#time-by-collection."},
		"compression":      {"enum": schemarule.OptionalEnum(mongoCompressors), "description": "mongodb: zlib asks the server to send its answers compressed with zlib (OP_COMPRESSED), fewer bytes for more work of both sides; none, the default, uncompressed."},
	}
}

// Fetch performs one request of a mongodb collector.
func (mongoRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, err := mongoTarget{}.Syntax().Parse(c, target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, mongoTimeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "mongodb", address.HostPort); err != nil {
		return nil, err
	}
	password, err := fetch.NetPassword(c)
	if err != nil {
		return nil, err
	}
	var doc *mongoDocument
	err = mongoConns.UseTraced(ctx, mongoConns.Key(c, address), fetch.KeptLogin(c, password), func() fetch.TracedAt {
		return fetch.TraceRequestAt(ctx, mongoMethod, address.URL(), nil, "", false)
	}, func(ctx context.Context) (*mongoConn, *fetch.Kept, error) {
		conn, err := mongoConnect(ctx, c, address, password)
		if err != nil {
			return nil, nil, err
		}
		return conn, &fetch.Kept{Net: conn.NetConn}, nil
	}, func(conn *mongoConn, reused bool) (string, error) {
		if reused {
			conn.ctx, conn.limit, conn.left = ctx, fetch.ResponseLimit(c), fetch.ResponseLimit(c)
			// The server's role is what it is now.
			if err := conn.greet(); err != nil {
				return "", err
			}
		}
		if doc, err = mongoScrape(conn, mongoRequest(c)); err != nil {
			return "", err
		}
		return fmt.Sprintf("%d databases, %d errors", len(doc.Databases), len(doc.Errors)), nil
	})
	if err != nil {
		return nil, err
	}
	_, port, _ := net.SplitHostPort(address.HostPort)
	doc.Host = address.Host
	doc.Port, _ = strconv.Atoi(port)
	doc.DurationSeconds = time.Since(start).Seconds()
	return fetch.AnswerJSON(doc, target, c, start)
}

// tooLarge is the failure of answers past the response limit.
func tooLarge(limit int64) error {
	return model.MarkError(model.Errorf("the server's answers come to more than the response limit of %d bytes; raise limits.max_response_bytes, or narrow request.databases", model.Size(limit)), model.ErrLimitExceeded)
}

// unauthorized is a command error as the document's errors hold it, with
// what to do of a command refused for want of a login or a role: user is
// the collector's username, "" without a login.
func unauthorized(err error, user string) string {
	switch {
	case codeOf(err) != codeUnauthorized:
		return err.Error()
	case user == "":
		return err.Error() + "; the server asks for a login, which request.username and password_file make"
	}
	return err.Error() + "; the user lacks a role the command needs, which docs/MONGODB.md#the-user lists"
}

// mongoDocument is what a scrape found, as the transforms read it.
type mongoDocument struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// Address is the address the connection was made to, and TLS whether
	// it speaks TLS.
	Address string `json:"address"`
	TLS     bool   `json:"tls"`
	// Hello is hello's answer: the server's role, its replica set and its
	// hosts. Version is buildInfo's version.
	Hello   map[string]any `json:"hello"`
	Version string         `json:"version"`
	// Compression is the compressor the answers came in, "" for none.
	Compression string `json:"compression"`
	// ServerStatus and ReplSetStatus are the commands' answers, as the
	// server gave them; ReplSetStatus is null outside a replica set.
	ServerStatus  map[string]any       `json:"server_status"`
	ReplSetStatus map[string]any       `json:"repl_set_status"`
	Databases     []mongoDatabaseDoc   `json:"databases"`
	Collections   []mongoCollectionDoc `json:"collections"`
	// Indexes are each index's use with index_stats, and Top each
	// collection's time with top; null without them.
	Indexes         []mongoIndexDoc `json:"indexes"`
	Top             []mongoTopDoc   `json:"top"`
	Errors          []string        `json:"errors"`
	DurationSeconds float64         `json:"duration_seconds"`
}

// mongoIndexDoc is an index's use since the server started, or since the
// index was made ($indexStats), summed over the shards that hold it: the
// operations that used it, and since when, in Unix seconds, the earliest
// of the shards'.
type mongoIndexDoc struct {
	Database   string   `json:"database"`
	Collection string   `json:"collection"`
	Name       string   `json:"name"`
	Accesses   float64  `json:"accesses"`
	Since      *float64 `json:"since"`
}

// mongoTopDoc is the time the server spent on a collection since it
// started, and the operations it ran, by kind (top).
type mongoTopDoc struct {
	Database   string                  `json:"database"`
	Collection string                  `json:"collection"`
	Operations map[string]mongoTopUsed `json:"operations"`
}

// mongoTopUsed is top's time and count of a kind of operation.
type mongoTopUsed struct {
	Seconds float64 `json:"seconds"`
	Count   float64 `json:"count"`
}

// mongoTopKinds are top's kinds of operation, by the name the document
// gives each.
var mongoTopKinds = map[string]string{
	"total": "total", "readLock": "read_lock", "writeLock": "write_lock", "queries": "queries",
	"getmore": "getmore", "insert": "insert", "update": "update", "remove": "remove", "commands": "commands",
}

// mongoDatabaseDoc is a database: listDatabases's line of it and its
// dbStats.
type mongoDatabaseDoc struct {
	Name       string         `json:"name"`
	SizeOnDisk float64        `json:"size_on_disk"`
	Empty      bool           `json:"empty"`
	Stats      map[string]any `json:"stats"`
}

// mongoCollectionDoc is a collection's storage stats, summed over the
// shards that hold it, but Indexes, which is how many it has. Count is null for a time series collection, of
// which the server says no count.
type mongoCollectionDoc struct {
	Database       string             `json:"database"`
	Name           string             `json:"name"`
	Count          *float64           `json:"count"`
	Size           float64            `json:"size"`
	StorageSize    float64            `json:"storage_size"`
	Indexes        float64            `json:"indexes"`
	TotalIndexSize float64            `json:"total_index_size"`
	IndexSizes     map[string]float64 `json:"index_sizes"`
}

// mongoOwn is what of a collector's own keys its connection is made with.
type mongoOwn struct{ source, mechanism, compression string }

// mongoConns are the connections kept between scrapes.
var mongoConns = fetch.NewKeptConns[*mongoConn](fetch.RequestTypeMongoDB, func(c *model.Collector) any {
	r := mongoRequest(c)
	return mongoOwn{r.AuthSource, r.AuthMechanism, r.Compression}
})

// mongoConnect connects and logs in.
func mongoConnect(ctx context.Context, c *model.Collector, address fetch.NetAddress, password string) (*mongoConn, error) {
	var cfg *tls.Config
	if address.Scheme == "tls" {
		var err error
		if cfg, err = fetch.BrokerTLSConfig(c); err != nil {
			return nil, err
		}
	}
	plain, err := fetch.NetDial(ctx, address, cfg)
	if err != nil {
		return nil, err
	}
	limit, r := fetch.ResponseLimit(c), mongoRequest(c)
	conn := &mongoConn{NetConn: plain, ctx: ctx, server: address.HostPort, user: c.Request.Username, tls: cfg != nil, limit: limit, left: limit}
	// hello needs no login, says whether the server is one, and agrees on a
	// compressor: the server names the one it takes of those offered.
	conn.asks = bsonDoc{{"hello", 1}}
	if r.Compression == "zlib" {
		conn.asks = append(conn.asks, bsonElem{"compression", []string{"zlib"}})
	}
	if err = conn.greet(); codeOf(err) == codeCommandNotFound {
		conn.asks[0].key = "isMaster"
		err = conn.greet()
	}
	if err == nil && conn.user != "" {
		err = conn.login(r.AuthSource, r.AuthMechanism, conn.user, password)
	}
	if err != nil {
		conn.End()
		return nil, err
	}
	return conn, nil
}

// greet asks the server what it is, and agrees on the compressor.
func (c *mongoConn) greet() (err error) {
	if c.hello, err = c.command("admin", c.asks); err != nil {
		return err
	}
	agreed, _ := c.hello["compression"].([]any)
	c.compress = slices.Contains(agreed, any("zlib"))
	return nil
}

// mongoScrape asks the server what the collector reads.
func mongoScrape(conn *mongoConn, r MongoDBConfig) (*mongoDocument, error) {
	doc := &mongoDocument{Address: conn.RemoteAddr().String(), TLS: conn.tls, Hello: conn.hello, Errors: []string{}}
	if conn.compress {
		doc.Compression = "zlib"
	}
	var err error
	// A command the server refuses is the document's error; one that does
	// not come back fails the scrape.
	note := func(err error) error {
		if !refused(err) {
			return err
		}
		doc.Errors = append(doc.Errors, unauthorized(err, conn.user))
		return nil
	}
	if info, err := conn.command("admin", bsonDoc{{"buildInfo", 1}}); err != nil {
		if err := note(err); err != nil {
			return nil, err
		}
	} else {
		doc.Version, _ = info["version"].(string)
	}
	if doc.ServerStatus, err = conn.command("admin", bsonDoc{{"serverStatus", 1}}); err != nil {
		if err := note(err); err != nil {
			return nil, err
		}
	}
	// mongos, which hello's msg tells, has no status and is not asked, and a
	// server outside a replica set says that it has none.
	if conn.hello["msg"] != "isdbgrid" {
		if doc.ReplSetStatus, err = conn.command("admin", bsonDoc{{"replSetGetStatus", 1}}); err != nil {
			if code := codeOf(err); code != codeNoReplicationEnabled && code != codeCommandNotFound {
				if err := note(err); err != nil {
					return nil, err
				}
			}
		}
	}
	chosen := mongoChosen(r)
	if err := conn.databases(doc, r, chosen); err != nil {
		if err := note(err); err != nil {
			return nil, err
		}
	}
	if r.Top {
		if err := conn.top(doc, chosen); err != nil {
			if err := note(err); err != nil {
				return nil, err
			}
		}
	}
	return doc, nil
}

// mongoChosen is the databases request.databases chooses, nil for every
// one.
func mongoChosen(r MongoDBConfig) *regexp.Regexp {
	if len(r.Databases) == 0 {
		return nil
	}
	// Each in a group of its own, so that a flag one sets, as (?i), is its
	// own alone.
	return regexp.MustCompile("^(?:(?:" + strings.Join(r.Databases, ")|(?:") + "))$")
}

// top asks top for the time the server spent on each collection of the
// chosen databases. A namespace is the database's name, a dot and the
// collection's.
func (c *mongoConn) top(doc *mongoDocument, chosen *regexp.Regexp) error {
	answer, err := c.command("admin", bsonDoc{{"top", 1}})
	if err != nil {
		return err
	}
	totals, _ := answer["totals"].(map[string]any)
	doc.Top = []mongoTopDoc{}
	for _, ns := range slices.Sorted(maps.Keys(totals)) {
		database, collection, ok := strings.Cut(ns, ".")
		used, isDoc := totals[ns].(map[string]any)
		if !ok || !isDoc || chosen != nil && !chosen.MatchString(database) {
			continue // a note, or a database not chosen
		}
		if len(doc.Top) == mongoMaxCollections {
			return fmt.Errorf("%s answers top of more than %d collections in the chosen databases; narrow request.databases", c.server, mongoMaxCollections)
		}
		entry := mongoTopDoc{Database: database, Collection: collection, Operations: map[string]mongoTopUsed{}}
		for kind, name := range mongoTopKinds {
			counts, _ := used[kind].(map[string]any)
			micros, hasTime := number(counts["time"])
			count, hasCount := number(counts["count"])
			if hasTime || hasCount {
				entry.Operations[name] = mongoTopUsed{Seconds: micros / 1e6, Count: count}
			}
		}
		doc.Top = append(doc.Top, entry)
	}
	return nil
}

// databases lists the databases, keeps those request.databases chooses, and
// asks dbStats of each and, with collection_stats or index_stats, of their
// collections. A database whose dbStats is refused is listed without stats.
func (c *mongoConn) databases(doc *mongoDocument, r MongoDBConfig, chosen *regexp.Regexp) error {
	var list []any
	// An arbiter holds no data and refuses to list any, which is no error.
	if c.hello["arbiterOnly"] != true {
		answer, err := c.command("admin", bsonDoc{{"listDatabases", 1}, {"nameOnly", false}})
		if err != nil {
			return err
		}
		list, _ = answer["databases"].([]any)
	}
	doc.Databases = []mongoDatabaseDoc{}
	for _, item := range list {
		entry, _ := item.(map[string]any)
		name, _ := entry["name"].(string)
		if name == "" || chosen != nil && !chosen.MatchString(name) {
			continue
		}
		if len(doc.Databases) == mongoMaxDatabases {
			return fmt.Errorf("%s lists more than %d databases; narrow request.databases", c.server, mongoMaxDatabases)
		}
		database := mongoDatabaseDoc{Name: name}
		database.SizeOnDisk, _ = number(entry["sizeOnDisk"])
		database.Empty, _ = entry["empty"].(bool)
		var err error
		if database.Stats, err = c.command(name, bsonDoc{{"dbStats", 1}, {"scale", 1}}); err != nil {
			if !refused(err) {
				return err
			}
			doc.Errors = append(doc.Errors, unauthorized(err, c.user))
		}
		delete(database.Stats, "db")
		doc.Databases = append(doc.Databases, database)
	}
	if r.CollectionStats {
		doc.Collections = []mongoCollectionDoc{}
	}
	if r.IndexStats {
		doc.Indexes = []mongoIndexDoc{}
	}
	if !r.CollectionStats && !r.IndexStats {
		return nil
	}
	read := 0
	for _, database := range doc.Databases {
		if err := c.collections(doc, database.Name, r, &read); err != nil {
			if !refused(err) {
				return err
			}
			doc.Errors = append(doc.Errors, unauthorized(err, c.user))
		}
	}
	return nil
}

// collections lists database's collections, views left out, and asks
// $collStats of each with collection_stats and $indexStats with
// index_stats; read counts the collections read of every database.
func (c *mongoConn) collections(doc *mongoDocument, database string, r MongoDBConfig, read *int) error {
	names, err := c.cursor(database, bsonDoc{{"listCollections", 1}, {"nameOnly", true}, {"filter", bsonDoc{{"type", bsonDoc{{"$in", []string{"collection", "timeseries"}}}}}}}, "$cmd.listCollections")
	if err != nil {
		return err
	}
	for _, item := range names {
		// A system collection, such as admin's system.users or a
		// database's system.profile, is the server's own: clusterMonitor
		// may not read its stats, and mongodb_exporter reads none.
		name, _ := item["name"].(string)
		if name == "" || strings.HasPrefix(name, "system.") {
			continue
		}
		if *read == mongoMaxCollections {
			return fmt.Errorf("%s has more than %d collections in the chosen databases; narrow request.databases", c.server, mongoMaxCollections)
		}
		*read++
		// A refused command is the document's error, and the other read.
		for _, ask := range []struct {
			on   bool
			read func(string, string) error
		}{{r.CollectionStats, c.collectionStats(doc)}, {r.IndexStats, c.indexStats(doc)}} {
			if !ask.on {
				continue
			}
			if err := ask.read(database, name); err != nil {
				if !refused(err) {
					return err
				}
				doc.Errors = append(doc.Errors, unauthorized(err, c.user))
			}
		}
	}
	return nil
}

// indexStats is the read of a collection's indexes' use ($indexStats),
// each index's summed over the shards that answer it.
func (c *mongoConn) indexStats(doc *mongoDocument) func(database, name string) error {
	return func(database, name string) error {
		stats, err := c.cursor(database, bsonDoc{{"aggregate", name}, {"pipeline", []bsonDoc{{{"$indexStats", bsonDoc{}}}}}, {"cursor", bsonDoc{}}}, name)
		if err != nil {
			return err
		}
		at := map[string]int{}
		for _, index := range stats {
			indexName, _ := index["name"].(string)
			accesses, _ := index["accesses"].(map[string]any)
			ops, _ := number(accesses["ops"])
			since, dated := accesses["since"].(float64)
			i, known := at[indexName]
			if !known {
				i, at[indexName] = len(doc.Indexes), len(doc.Indexes)
				doc.Indexes = append(doc.Indexes, mongoIndexDoc{Database: database, Collection: name, Name: indexName})
			}
			entry := &doc.Indexes[i]
			entry.Accesses += ops
			if dated && (entry.Since == nil || since < *entry.Since) {
				entry.Since = &since
			}
		}
		return nil
	}
}

// collectionStats is the read of a collection's storage stats ($collStats).
func (c *mongoConn) collectionStats(doc *mongoDocument) func(database, name string) error {
	return func(database, name string) error {
		stats, err := c.cursor(database, bsonDoc{{"aggregate", name}, {"pipeline", []bsonDoc{{{"$collStats", bsonDoc{{"storageStats", bsonDoc{}}}}}}}, {"cursor", bsonDoc{}}}, name)
		if err != nil {
			return err
		}
		collection := mongoCollectionDoc{Database: database, Name: name, IndexSizes: map[string]float64{}}
		for _, shard := range stats {
			storage, _ := shard["storageStats"].(map[string]any)
			add := func(to *float64, key string) {
				if v, ok := number(storage[key]); ok {
					*to += v
				}
			}
			if v, ok := number(storage["count"]); ok {
				if collection.Count == nil {
					collection.Count = new(float64)
				}
				*collection.Count += v
			}
			add(&collection.Size, "size")
			add(&collection.StorageSize, "storageSize")
			// Every shard has the collection's indexes, so they are not added up.
			if v, ok := number(storage["nindexes"]); ok {
				collection.Indexes = max(collection.Indexes, v)
			}
			add(&collection.TotalIndexSize, "totalIndexSize")
			sizes, _ := storage["indexSizes"].(map[string]any)
			for index, size := range sizes {
				if v, ok := number(size); ok {
					collection.IndexSizes[index] += v
				}
			}
		}
		doc.Collections = append(doc.Collections, collection)
		return nil
	}
}

// cursor runs a command that answers with a cursor and returns every
// document of it, asking getMore of collection, on database, while the
// cursor has more, up to mongoMaxCollections documents. A cursor left with
// more is killed, which the server would otherwise keep open until its
// cursor timeout, ten minutes, at every scrape.
func (c *mongoConn) cursor(database string, cmd bsonDoc, collection string) ([]map[string]any, error) {
	answer, err := c.command(database, cmd)
	var docs []map[string]any
	for err == nil {
		cursor, _ := answer["cursor"].(map[string]any)
		batch, _ := cursor["firstBatch"].([]any)
		if next, ok := cursor["nextBatch"].([]any); ok {
			batch = next
		}
		for _, item := range batch {
			if d, ok := item.(map[string]any); ok {
				docs = append(docs, d)
			}
		}
		id, _ := cursor["id"].(int64)
		switch {
		case id == 0:
			return docs, nil
		case len(docs) > mongoMaxCollections:
			// What the server answers changes nothing: a connection that
			// failed fails the next command.
			_, _ = c.command(database, bsonDoc{{"killCursors", collection}, {"cursors", []int64{id}}})
			return docs, nil
		}
		answer, err = c.command(database, bsonDoc{{"getMore", id}, {"collection", collection}})
	}
	return nil, err
}
