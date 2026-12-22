package sql

import (
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/sqltest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// panickingConnector is a pool's connector whose driver makes one good
// connection and panics on every one after it, as a driver does on an
// answer it reads without checking.
func panickingConnector(t *testing.T) *sql.DB {
	t.Helper()
	stand := &sqltest.DB{Results: map[string]sqltest.Result{}}
	var calls atomic.Int32
	hook := func(ctx context.Context, _ string, _ *sqlConnectSpec) (driver.Conn, error) {
		if calls.Add(1) == 1 {
			return stand.Connect(ctx)
		}
		panic("index out of range [0] with length 0")
	}
	sqlConnectHook.Store(&hook)
	t.Cleanup(func() { sqlConnectHook.Store(nil) })
	pool := &sqlPool{driver: sqlDriverTable[fetch.SQLDriverSQLServer], key: sqlPoolKey{collector: "db", address: sqlAddress{host: "127.0.0.1", port: "1433", hostPort: "127.0.0.1:1433"}}}
	db := sql.OpenDB(&sqlConnector{cache: newSQLPoolCache(), pool: pool})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// A driver that panics while connecting fails the connection with a
// sentence naming the driver, rather than the process: in the scrape's
// goroutine, where the connection database/sql counted as open is counted
// closed again, so no place at max_per_target is lost; and in database/sql's
// own goroutine that opens connections for the scrapes waiting for one,
// where a panic would have ended the test binary, the waiting scrape is
// given the error.
func TestADriverThatPanicsWhileConnectingFailsTheConnectionNotTheProcess(t *testing.T) {
	db := panickingConnector(t)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	first, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() {
		conn, err := db.Conn(ctx)
		if err == nil {
			_ = conn.Close()
		}
		waited <- err
	}()
	for db.Stats().WaitCount == 0 {
		select {
		case err := <-waited:
			t.Fatalf("the second scrape did not wait: %v", err)
		default:
			runtime.Gosched()
		}
	}
	// database/sql discards a connection the function given Raw fails with
	// driver.ErrBadConn, and opens one for the waiting scrape in its own
	// goroutine.
	_ = first.Raw(func(any) error { return driver.ErrBadConn })
	_ = first.Close()
	err = <-waited
	if err == nil || !strings.Contains(err.Error(), "the sqlserver driver failed on what the server sent (it panicked: index out of range") {
		t.Errorf("the waiting scrape got %v", err)
	}
	if _, err := db.Conn(ctx); err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Errorf("a connection in the scrape's goroutine gave %v", err)
	}
	if open := db.Stats().OpenConnections; open != 0 {
		t.Errorf("%d connections counted open after every connection failed", open)
	}
}

// pingConnOf pings an idle connection of the pool as the keepalive does.
func pingConnOf(t *testing.T, pool *sqlPool) (bool, error) {
	t.Helper()
	conn, err := pool.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	return pingConn(context.Background(), pool, conn)
}

// pingPanickingConn is a driver's connection whose ping panics.
type pingPanickingConn struct{}

func (pingPanickingConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (pingPanickingConn) Close() error                        { return nil }
func (pingPanickingConn) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }
func (pingPanickingConn) Ping(context.Context) error          { panic("index out of range [1] with length 1") }

// A keepalive ping whose driver panics is a failed ping, not the end of the
// process: the ping runs in the keepalive's own goroutine.
func TestAKeepalivePingWhoseDriverPanicsFails(t *testing.T) {
	hook := func(context.Context, string, *sqlConnectSpec) (driver.Conn, error) { return pingPanickingConn{}, nil }
	sqlConnectHook.Store(&hook)
	t.Cleanup(func() { sqlConnectHook.Store(nil) })
	pool := &sqlPool{driver: sqlDriverTable[fetch.SQLDriverMySQL], target: &sqlTarget{sem: make(chan struct{}, 1)},
		key: sqlPoolKey{collector: "db", address: sqlAddress{host: "127.0.0.1", port: "3306", hostPort: "127.0.0.1:3306"}}}
	cache := newSQLPoolCache()
	pool.db = sql.OpenDB(&sqlConnector{cache: cache, pool: pool})
	t.Cleanup(func() { _ = pool.db.Close() })
	conn, err := pool.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	round := keepaliveOnce(cache, pool, time.Minute)
	if round != (sqlKeepaliveRound{failed: 1}) {
		t.Errorf("round %+v, want one failed ping", round)
	}
	_, err = pingConnOf(t, pool)
	if err == nil || !strings.Contains(err.Error(), "the mysql driver failed on what the server sent (it panicked: index out of range [1]") {
		t.Errorf("ping: %v", err)
	}
	if len(pool.target.sem) != 0 {
		t.Error("the ping's place at max_per_target was kept")
	}
}

// A sqlserver server whose prelogin answer has an ENCRYPTION option with no
// byte, which go-mssqldb reads without checking and panics on, fails the
// connection with a sentence saying what is wrong, whatever encrypt says
// but strict, whose answer comes inside TLS and is left to the recovery of
// a panic.
func TestASQLServerAnswerWithAnEmptyEncryptionOptionIsRefused(t *testing.T) {
	for _, options := range []map[string]string{nil, {"encrypt": "false"}, {"encrypt": "true"}, {"encrypt": "disable"}} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			if _, err := tdsReadPacket(conn); err == nil {
				// VERSION, then ENCRYPTION at offset 17 with length 0.
				_, _ = conn.Write(tdsPacket(4, 1, []byte{0x00, 0, 11, 0, 6, 0x01, 0, 17, 0, 0, 0xff, 16, 0, 0x07, 0xd0, 0, 0, 0}))
			}
			_, _ = tdsReadPacket(conn)
		}()
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		config, _, err := sqlTLSConfig(sqlDriverTable[fetch.SQLDriverSQLServer], &sqlBase{}, options, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		spec := sqlSpec(t, port, config, options)
		spec.dial = sqlDial(nil, "127.0.0.1", 0)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err = sqlConnectRecovering(ctx, fetch.SQLDriverSQLServer, connectSQLServer, spec)
		cancel()
		if !errors.Is(err, errSQLServerEmptyEncryption) {
			t.Errorf("%v: %v, want the empty option refused", options, err)
		}
		_ = listener.Close()
	}
}

// The prelogin guard refuses an empty ENCRYPTION option whether or not it
// lets an answer that the server cannot encrypt through, and only when it
// is the option the driver keeps, the last one given.
func TestThePreloginGuardRefusesAnEmptyEncryptionOption(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  []byte
		refused bool
	}{
		{"empty", tdsPacket(4, 1, []byte{0x01, 0, 6, 0, 0, 0xff, 0}), true},
		{"empty after one on", tdsPacket(4, 1, []byte{0x01, 0, 11, 0, 1, 0x01, 0, 12, 0, 0, 0xff, 1, 0}), true},
		{"empty, its offset past the end", tdsPacket(4, 1, []byte{0x01, 0, 6, 0, 0, 0xff}), false},
		{"on after an empty one", tdsPacket(4, 1, []byte{0x01, 0, 11, 0, 0, 0x01, 0, 11, 0, 1, 0xff, 1}), false},
		{"none at all", tdsPacket(4, 1, []byte{0x00, 0, 6, 0, 1, 0xff, 9}), false},
	} {
		for _, allow := range []bool{false, true} {
			client, server := net.Pipe()
			go func() {
				_, _ = server.Write(tc.answer)
				_ = server.Close()
			}()
			buf := make([]byte, 64)
			_, err := (&sqlServerPreloginGuard{Conn: client, allowUnencrypted: allow}).Read(buf)
			_ = client.Close()
			if errors.Is(err, errSQLServerEmptyEncryption) != tc.refused {
				t.Errorf("%s, unencrypted allowed %t: %v", tc.name, allow, err)
			}
		}
	}
	notSup := tdsPreloginAnswer(sqlServerEncryptNotSupported)
	client, server := net.Pipe()
	go func() {
		_, _ = server.Write(notSup)
		_ = server.Close()
	}()
	if _, err := (&sqlServerPreloginGuard{Conn: client, allowUnencrypted: true}).Read(make([]byte, 64)); err != nil {
		t.Errorf("an answer that the server cannot encrypt, let through, failed: %v", err)
	}
	_ = client.Close()
}

// The prelogin guard reads the ENCRYPTION option (token 1) of an answer's
// option table as the driver does: its first byte, the last option's when
// it is given twice, past the TRACEID option (5) wherever that points, and
// -1 for a table the driver could not read or without the option. An
// option without a byte is told apart (sqlServerEncryptEmpty).
func TestThePreloginEncryptionIsReadAsTheDriverReadsIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload []byte
		want    int
	}{
		{"nothing", nil, -1},
		{"a terminator alone", []byte{0xff}, -1},
		{"the option", []byte{1, 0, 6, 0, 1, 0xff, 2}, 2},
		{"after another option", []byte{0, 0, 11, 0, 1, 1, 0, 12, 0, 1, 0xff, 9, 1}, 1},
		{"given twice", []byte{1, 0, 11, 0, 1, 1, 0, 12, 0, 1, 0xff, 0, 3}, 3},
		{"after a trace id pointing past the end", []byte{5, 0, 0xff, 0, 16, 1, 0, 11, 0, 1, 0xff, 2}, 2},
		{"without a byte", []byte{1, 0, 6, 0, 0, 0xff, 0}, sqlServerEncryptEmpty},
		{"pointing past the end", []byte{1, 0, 32, 0, 1, 0xff, 0}, -1},
		{"running past the end", []byte{1, 0, 6, 0, 2, 0xff, 2}, -1},
		{"an option cut short", []byte{1, 0, 6}, -1},
		{"no terminator", []byte{1, 0, 5, 0, 1, 7}, -1},
	} {
		if got := sqlServerPreloginEncryption(tc.payload); got != tc.want {
			t.Errorf("%s: %x reads as %d, want %d", tc.name, tc.payload, got, tc.want)
		}
	}
}

// The dialer of the sql request type makes TCP connections alone: a driver
// asking for UDP, as go-mssqldb does of the SQL Server Browser, or for any
// other network, is refused with a sentence saying so, under a policy or
// without one, before anything is sent; TCP of either family still
// connects.
func TestTheSQLDialerMakesTCPConnectionsAlone(t *testing.T) {
	allow, err := fetch.CompileTargetPolicy(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range []*fetch.TargetPolicy{nil, allow} {
		for _, network := range []string{"udp", "udp4", "unix", "ip4:1"} {
			conn, err := sqlDial(policy, "127.0.0.1", 0)(context.Background(), network, "127.0.0.1:1434")
			if err == nil {
				_ = conn.Close()
			}
			if err == nil || !strings.Contains(err.Error(), "the driver asked for a "+network+" connection to 127.0.0.1:1434, and the exporter makes TCP connections alone") {
				t.Errorf("%s: %v", network, err)
			}
		}
		for _, network := range []string{"tcp", "tcp4"} {
			conn, err := sqlDial(policy, "127.0.0.1", 0)(context.Background(), network, net.JoinHostPort("127.0.0.1", listen(t)))
			if err != nil {
				t.Errorf("%s: %v", network, err)
				continue
			}
			_ = conn.Close()
		}
	}
}

// postgresEnvironment is every variable pgx reads (pgconn
// parseEnvSettings), PGSERVICE aside, each set to a value unlike what the
// collector says, some that pgx would refuse, and a password file that
// holds a password for the target.
func postgresEnvironment(t *testing.T) map[string]string {
	t.Helper()
	passfile := filepath.Join(t.TempDir(), "pgpass")
	if err := os.WriteFile(passfile, []byte("*:*:*:*:frompassfile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"PGHOST": "elsewhere,another", "PGPORT": "notaport", "PGDATABASE": "envdb", "PGUSER": "envuser", "PGPASSWORD": "env",
		"PGPASSFILE": passfile, "PGAPPNAME": "env", "PGCONNECT_TIMEOUT": "soon", "PGSSLMODE": "verify-full",
		"PGSSLKEY": "/nonexistent/key", "PGSSLCERT": "/nonexistent/cert", "PGSSLCERTMODE": "require", "PGSSLSNI": "0", "PGSSLROOTCERT": "/nonexistent/root",
		"PGSSLPASSWORD": "x", "PGSSLNEGOTIATION": "direct", "PGTARGETSESSIONATTRS": "read-write", "PGSERVICEFILE": "/nonexistent/services",
		"PGTZ": "Mars/Olympus", "PGOPTIONS": "-c search_path=evil", "PGMINPROTOCOLVERSION": "3.2", "PGMAXPROTOCOLVERSION": "latest",
		"PGCHANNELBINDING": "require", "PGREQUIREAUTH": "md5",
	}
}

// postgresFields is a pgx configuration's fields as the tests compare
// them: a function by whether it is set, everything else as it is.
func postgresFields(config *pgx.ConnConfig) map[string]any {
	fields := map[string]any{}
	v := reflect.ValueOf(config.Config)
	for i := range v.NumField() {
		field := v.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		if field.Type.Kind() == reflect.Func {
			fields[field.Name] = !v.Field(i).IsNil()
			continue
		}
		fields[field.Name] = v.Field(i).Interface()
	}
	fields["StatementCacheCapacity"] = config.StatementCacheCapacity
	fields["DescriptionCacheCapacity"] = config.DescriptionCacheCapacity
	fields["DefaultQueryExecMode"] = config.DefaultQueryExecMode
	return fields
}

// Every PG* variable pgx reads changes nothing of a postgres connection's
// configuration, those pgx would refuse included: the configuration is the
// one made with none set. PGSERVICE, which pgx would read service settings
// for whatever the connection string says, is refused with a sentence
// saying to unset it.
func TestNoPGVariableChangesThePostgresConfiguration(t *testing.T) {
	environment := postgresEnvironment(t)
	for name := range environment {
		t.Setenv(name, "")
	}
	t.Setenv("PGSERVICE", "")
	specs := []*sqlConnectSpec{sqlSpec(t, "5432", nil, nil), sqlSpec(t, "6543", nil, map[string]string{"application_name": "billing"})}
	var want []map[string]any
	for _, spec := range specs {
		config, err := postgresConfig(spec)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, postgresFields(config))
	}
	for name, value := range environment {
		t.Setenv(name, value)
	}
	for i, spec := range specs {
		config, err := postgresConfig(spec)
		if err != nil {
			t.Fatalf("with the variables set: %v", err)
		}
		got := postgresFields(config)
		for name, value := range want[i] {
			if !reflect.DeepEqual(got[name], value) {
				t.Errorf("%s is %v with the variables set, %v without", name, got[name], value)
			}
		}
	}
	t.Setenv("PGSERVICE", "billing")
	if _, err := postgresConfig(specs[0]); err == nil || !strings.Contains(err.Error(), "the exporter's environment sets PGSERVICE") {
		t.Errorf("with PGSERVICE set: %v", err)
	}
}

// The postgres configuration, with no PG* variable set, is the collector's
// address, account, database and TLS, without fallbacks, a timeout, Kerberos
// or hooks of pgx's, dialled and looked up as the request type does, under
// the application name the collector's options give, sqlAppName otherwise.
// A port that is no 16-bit number fails.
func TestThePostgresConfigurationIsTheCollectorsWithoutTheVariables(t *testing.T) {
	// Unset rather than empty: pgx refuses an empty PGSSLCERTMODE, as
	// libpq does.
	for name := range postgresEnvironment(t) {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PGSERVICE", "")
	for _, port := range []string{"70000", "x"} {
		if _, err := postgresConfig(sqlSpec(t, port, nil, nil)); err == nil {
			t.Errorf("port %s: no error", port)
		}
	}
	tlsConfig := &tls.Config{ServerName: "db", MinVersion: tls.VersionTLS12}
	for _, tc := range []struct {
		port    string
		tls     *tls.Config
		options map[string]string
		app     string
	}{
		{"5432", nil, nil, sqlAppName},
		{"1", tlsConfig, map[string]string{"application_name": "billing", "sslmode": "require"}, "billing"},
		{"65535", nil, map[string]string{"application_name": ""}, ""},
	} {
		spec := sqlSpec(t, tc.port, tc.tls, tc.options)
		config, err := postgresConfig(spec)
		if err != nil {
			t.Errorf("port %s: %v", tc.port, err)
			continue
		}
		c := config.Config
		if c.Host != spec.host || strconv.Itoa(int(c.Port)) != tc.port || c.User != spec.username || c.Password != spec.password || c.Database != spec.database || c.TLSConfig != tc.tls {
			t.Errorf("port %s: connects to %s:%d as %s/%s to %s with TLS %v", tc.port, c.Host, c.Port, c.User, c.Password, c.Database, c.TLSConfig)
		}
		if c.Fallbacks != nil || c.ConnectTimeout != 0 || c.KerberosSrvName != "" || c.KerberosSpn != "" || c.SSLNegotiation != "" || c.ValidateConnect != nil || c.AfterConnect != nil {
			t.Errorf("port %s: keeps pgx's fallbacks %v, timeout %s, Kerberos %q %q, negotiation %q or hooks", tc.port, c.Fallbacks, c.ConnectTimeout, c.KerberosSrvName, c.KerberosSpn, c.SSLNegotiation)
		}
		if c.DialFunc == nil || c.LookupFunc == nil {
			t.Errorf("port %s: dials or looks up as pgx does", tc.port)
		} else if hosts, err := c.LookupFunc(context.Background(), "db.example"); err != nil || !slices.Equal(hosts, []string{"db.example"}) {
			t.Errorf("port %s: a host is looked up as %v, %v; want it handed on as it is, for the dial to look up", tc.port, hosts, err)
		}
		if !maps.Equal(c.RuntimeParams, map[string]string{"application_name": tc.app}) {
			t.Errorf("port %s: runtime parameters %v, want the application name %q alone", tc.port, c.RuntimeParams, tc.app)
		}
	}
}

// Every field of pgx's configuration is one this test has looked at: set by
// postgresConfig, pinned by postgresPinned against the PG* variable that
// sets it, or one no variable sets. A field a later pgx adds fails it, to
// be looked at: a variable may set it.
func TestEveryFieldOfThePgxConfigurationIsLookedAt(t *testing.T) {
	known := []string{
		// Set by postgresConfig.
		"Host", "Port", "Database", "User", "Password", "TLSConfig", "ConnectTimeout", "DialFunc", "LookupFunc", "RuntimeParams",
		"KerberosSrvName", "KerberosSpn", "Fallbacks", "SSLNegotiation", "ValidateConnect", "AfterConnect",
		// Pinned by postgresPinned.
		"MinProtocolVersion", "MaxProtocolVersion", "ChannelBinding", "RequireAuth", "SSLCertMode",
		// Set by no variable: pgx's own defaults.
		"BuildFrontend", "MaxProtocolMessageBodyLen", "BuildContextWatcherHandler", "AfterNetConnect", "OnNotice", "OnNotification",
		"OnPgError", "OAuthTokenProvider",
	}
	typ := reflect.TypeFor[pgconn.Config]()
	for field := range typ.Fields() {
		if field.IsExported() && !slices.Contains(known, field.Name) {
			t.Errorf("pgx's configuration has a field this test has not looked at, %s: check whether a PG* variable sets it, and pin it in postgresPinned or set it in postgresConfig", field.Name)
		}
	}
}

// A driver that dials by itself has its host's addresses held to the
// policy before it connects, and a host whose addresses could not be
// looked up fails, saying why, since the driver would look the name up
// itself and connect to what that gives; a host behind a proxy keeps the
// proxy's rule, passing on its name when the collector names no address.
func TestAnOwnDialDriversHostThatCouldNotBeLookedUpFails(t *testing.T) {
	t.Cleanup(fetch.HostLookup.Set(fetch.SystemResolveHost))
	fetch.HostLookup.Set(func(context.Context, string) ([]netip.Addr, error) {
		return nil, errors.New("lookup timed out")
	})
	policy, err := fetch.CompileTargetPolicy(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkOwnDial(context.Background(), policy, "db.example.com"); err == nil ||
		err.Error() != "db.example.com has to be looked up here to hold its addresses to the target lists before the driver, which dials by itself, connects, and the lookup failed: lookup timed out" {
		t.Errorf("%v", err)
	}
	if _, err := policy.Check(context.Background(), "db.example.com", true); err != nil {
		t.Errorf("behind a proxy: %v", err)
	}
	if err := checkOwnDial(context.Background(), policy, "127.0.0.1"); err != nil {
		t.Errorf("an address needs no lookup: %v", err)
	}
	fetch.HostLookup.Set(func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	})
	if err := checkOwnDial(context.Background(), policy, "db.example.com"); !errors.Is(err, fetch.ErrTargetRefused) {
		t.Errorf("a name resolving to a cloud metadata address: %v", err)
	}
}

// A failed lookup fails the check of a driver that dials by itself
// whatever the policy, and nothing else of the check differs from the one
// before a request: that leaves a failed lookup to the proxy where the
// policy names no address (Unresolved), and decides the rest alike.
func TestTheOwnDialCheckDiffersFromTheRequestsOnlyOnAFailedLookup(t *testing.T) {
	t.Cleanup(fetch.HostLookup.Set(fetch.SystemResolveHost))
	lookups := map[string]func(context.Context, string) ([]netip.Addr, error){
		"fails": func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no such host") },
		"public": func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("192.0.2.7")}, nil
		},
		"loopback": func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		},
	}
	for _, list := range [][2][]string{{nil, nil}, {{"db.example.com"}, nil}, {nil, {"127.0.0.0/8"}}} {
		policy, err := fetch.CompileTargetPolicy(list[0], list[1])
		if err != nil {
			t.Fatal(err)
		}
		for name, lookup := range lookups {
			fetch.HostLookup.Set(lookup)
			for _, host := range []string{"db.example.com", "other.test", "127.0.0.1"} {
				allowed, requestErr := policy.CheckHost(context.Background(), host, true, false)
				ownAllowed, ownErr := policy.CheckHost(context.Background(), host, true, true)
				_, literal := fetch.LiteralAddr(host)
				switch {
				case allowed != ownAllowed:
					t.Errorf("%v %s %s: the name allows it %t, and for a driver that dials by itself %t", list, name, host, allowed, ownAllowed)
				case name == "fails" && !literal && policy.NeedsAddrs(allowed):
					if ownErr == nil || !strings.Contains(ownErr.Error(), "the lookup failed: no such host") {
						t.Errorf("%v %s: a driver that dials by itself is let through a failed lookup: %v", list, host, ownErr)
					}
				case fmt.Sprint(requestErr) != fmt.Sprint(ownErr):
					t.Errorf("%v %s %s: %v for a request, %v for a driver that dials by itself", list, name, host, requestErr, ownErr)
				}
			}
		}
	}
}

// The tls keys that say how the server's certificate is verified, ca_file
// and server_name, beside a TLS option that does not verify it are refused
// at load with a sentence naming the option that does; a client
// certificate beside it, and either key beside the verifying value or no
// option, is accepted.
func TestVerificationKeysBesideAnOptionThatDoesNotVerifyAreRefused(t *testing.T) {
	for _, tc := range []struct {
		driver, option, insecure, verifying string
	}{
		{fetch.SQLDriverPostgres, "sslmode", "require", "verify-full"},
		{fetch.SQLDriverMySQL, "tls", "skip-verify", "true"},
	} {
		d := sqlDriverTable[tc.driver]
		for _, keys := range []model.TLSConfig{{CAFile: "/etc/ssl/db-ca.pem"}, {ServerName: "db.internal"}} {
			err := checkSQLOptions(d, map[string]string{tc.option: tc.insecure}, keys)
			want := fmt.Sprintf("sets request.tls.ca_file or server_name, which say how the server's certificate is verified, but request.options.%s is %q, which does not verify it; set %s to %s to verify it with them, or leave them out",
				tc.option, tc.insecure, tc.option, tc.verifying)
			if err == nil || err.Error() != want {
				t.Errorf("%s %+v: %v", tc.driver, keys, err)
			}
			if err := checkSQLOptions(d, map[string]string{tc.option: tc.verifying}, keys); err != nil {
				t.Errorf("%s %+v beside %s: %v", tc.driver, keys, tc.verifying, err)
			}
			if err := checkSQLOptions(d, nil, keys); err != nil {
				t.Errorf("%s %+v with no option: %v", tc.driver, keys, err)
			}
		}
		if err := checkSQLOptions(d, map[string]string{tc.option: tc.insecure}, model.TLSConfig{CertFile: "c.pem", KeyFile: "k.pem"}); err != nil {
			t.Errorf("%s: a client certificate beside %s: %v", tc.driver, tc.insecure, err)
		}
		c := &model.Collector{Name: "db", Request: model.RequestConfig{Type: fetch.RequestTypeSQL, Username: "u", TLS: model.TLSConfig{CAFile: "/etc/ssl/db-ca.pem"}, Own: SQLConfig{Driver: tc.driver, Statement: "SELECT 1", Options: map[string]string{tc.option: tc.insecure}}}}
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), "which does not verify it") {
			t.Errorf("%s: loading gives %v", tc.driver, err)
		}
	}
}

// The check of a driver's options and tls keys refuses an option the driver
// does not take, a value outside an option's list, a blank value or one
// with a control character, half a client certificate, a server_name the
// driver cannot honour, and tls keys beside an option that uses no TLS,
// each with a sentence saying so; and takes the rest.
func TestTheSQLOptionsCheckRefusesWhatTheDriverCannotTake(t *testing.T) {
	postgres := sqlDriverTable[fetch.SQLDriverPostgres]
	hostChecking := &sqlDriver{name: "hostchecking", options: map[string][]string{}, refusedTLS: []string{"server_name"}}
	for _, tc := range []struct {
		name    string
		driver  *sqlDriver
		options map[string]string
		tls     model.TLSConfig
		refused string
	}{
		{"an unknown option", postgres, map[string]string{"sslrootcert": "/ca"}, model.TLSConfig{}, `request.options sets "sslrootcert", which the postgres driver does not take; it takes: `},
		{"a value off the list", postgres, map[string]string{"sslmode": "prefer"}, model.TLSConfig{}, `request.options.sslmode is "prefer"; the postgres driver takes one of disable, require, verify-full`},
		{"a blank value", postgres, map[string]string{"application_name": " "}, model.TLSConfig{}, `request.options.application_name is " "; write a value without control characters, or leave the option out`},
		{"a control character", postgres, map[string]string{"application_name": "a\nb"}, model.TLSConfig{}, "write a value without control characters"},
		{"half a client certificate", postgres, nil, model.TLSConfig{CertFile: "c"}, "request.tls sets only one of cert_file and key_file; a client certificate needs both"},
		{"a server name the driver checks itself", hostChecking, nil, model.TLSConfig{ServerName: "db"}, "sets request.tls.server_name, which the hostchecking driver cannot honour"},
		{"tls keys without TLS", postgres, map[string]string{"sslmode": "disable"}, model.TLSConfig{CertFile: "c", KeyFile: "k"}, `sets request.tls, but request.options.sslmode is "disable", which uses no TLS`},
		{"nothing", postgres, nil, model.TLSConfig{}, ""},
		{"a name and verification", postgres, map[string]string{"application_name": "billing", "sslmode": "verify-full"}, model.TLSConfig{CAFile: "ca", ServerName: "db"}, ""},
		{"a client certificate without verification", postgres, map[string]string{"sslmode": "require"}, model.TLSConfig{CertFile: "c", KeyFile: "k"}, ""},
	} {
		err := checkSQLOptions(tc.driver, tc.options, tc.tls)
		if tc.refused == "" && err != nil || tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.refused)
		}
	}
}
