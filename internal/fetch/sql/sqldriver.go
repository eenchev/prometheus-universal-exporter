package sql

import (
	"context"
	"crypto/rsa"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The database drivers of the sql request type. Three are built in with the
// type: mysql, postgres and sqlserver. The other four bring large
// dependencies of their own (the Snowflake driver alone brings the AWS and
// Azure SDKs and Apache Arrow), so each is built in only when asked for, by
// its build tag, sql_driver_<name> (make build SQL_DRIVERS=<name>,...).
// Each lives in its own sqldriver_<name>.go, the one file that imports its
// module, and registers itself in sqlDriverTable from there.

// knownSQLDrivers is every driver in the source tree, built in or not, so
// that a collector naming one the build left out is told how to build it
// in, rather than that it does not exist. A test keeps it in step with the
// sqldriver_<name>.go files.
var knownSQLDrivers = []string{fetch.SQLDriverClickHouse, fetch.SQLDriverMySQL, fetch.SQLDriverOracle, fetch.SQLDriverPostgres, fetch.SQLDriverSnowflake, fetch.SQLDriverSQLServer, fetch.SQLDriverVertica}

// sqlDefaultDrivers are the drivers every build with the sql type carries.
var sqlDefaultDrivers = []string{fetch.SQLDriverMySQL, fetch.SQLDriverPostgres, fetch.SQLDriverSQLServer}

// sqlTLSMode is what a driver's TLS option asks for: no TLS, TLS with the
// server's certificate verified, TLS without the verification, or TLS with
// the certificate verified as the tls keys say and not verified when the
// collector sets none (SQL Server's encryption of the login alone, which
// SQL Server's own tools do not verify either).
type sqlTLSMode int

const (
	sqlTLSOff sqlTLSMode = iota
	sqlTLSVerify
	sqlTLSInsecure
	sqlTLSVerifyByKeys
)

// sqlDriver is one database driver as the sql request type uses it.
type sqlDriver struct {
	name string
	// port is the port of a target that names none, by the options.
	port func(options map[string]string) string
	// options are the request.options the driver takes, each with the
	// values it takes, or nil for any text.
	options map[string][]string
	// tlsOption is the option that says whether and how TLS is used, and
	// tlsModes says what each of its values asks for. A collector that leaves
	// it out has TLS, verified, when it sets a tls key, and none otherwise.
	// When it is empty, the driver always uses TLS, verified (Snowflake's
	// HTTPS).
	tlsOption string
	tlsModes  map[string]sqlTLSMode
	// refusedTLS are the tls keys the driver cannot honour.
	refusedTLS []string
	// serviceName says the driver names its database by request.service_name,
	// which it requires, and takes no request.database (Oracle).
	serviceName bool
	// keyPair says the driver may authenticate with request.private_key_file
	// instead of a password (Snowflake's key-pair authentication).
	keyPair bool
	// account says a target is an account identifier, not host:port, and
	// host makes the host its connections reach of it (Snowflake).
	account bool
	host    func(account string) string
	// ownDial says the driver dials by itself, not through the exporter's
	// dialer. Its connections' addresses are checked against the policy
	// before the connection, not on it, and TCP keepalives are the
	// operating system's (Vertica).
	ownDial bool
	// connect makes one connection with spec.
	connect func(ctx context.Context, spec *sqlConnectSpec) (driver.Conn, error)
	// run runs a statement on conn as the driver can make it read-only and
	// bounded in time (sqlReadOnlyTx and the others); done ends it.
	run func(ctx context.Context, conn *sql.Conn, statement string, args []any, timeout time.Duration) (rows *sql.Rows, done func(), err error)
	// messageTooLarge, when set, recognises the driver's refusal of a
	// message from the server larger than the connection allows, which
	// connect sets from the response limit (sqlConnectSpec.limit).
	messageTooLarge func(err error) bool
	// timedOut, when set, recognises the server's own report that it ended
	// the statement at the time limit the driver gave it (postgres's
	// statement_timeout, set to the scrape's time left), which may come a
	// moment before the scrape's context ends.
	timedOut func(err error) bool
	// serverError recognises the server's own report of an error in err's
	// chain, and gives its code as the database's documentation names it
	// (SQLSTATE 28P01, error 1045, ORA-01017). The server's message is the
	// operator's. It may quote a value of a row, the statement, the account
	// and the address it connected from, or a schema's names. So a probe's
	// caller is told the code alone (sqlServerAnswer).
	serverError func(err error) (code string, ok bool)
	// errorPlace, when set, gives where in the statement the server's error
	// is, for a database that reports it beside the message and not in it.
	errorPlace func(err error) sqlErrorPlace
	// readOnly says how run makes a statement read-only, for the docs and
	// the tests. It is "transaction", "setting", "rollback" for a
	// transaction that is rolled back, undoing what the statement wrote but
	// not what commits by itself (sqlserver), or "" for not at all.
	readOnly string
	// value, when set, turns a value the driver read from a column of type
	// dbType into the one sqlValue reads, where the driver gives it in a form
	// of its own: a 32-bit float widened to 64 bits, or a UUID or a bit field
	// as bytes. A nil value is a NULL.
	value func(v any, dbType string) (any, error)
	// settle, when set, corrects the rows read, on the connection they were
	// read on, where a value cannot be read without asking the server
	// (mysql's TIMESTAMP in a time zone that is not UTC). It says whether it
	// changed any.
	settle func(ctx context.Context, conn *sql.Conn, result *sqlResult) (changed bool, err error)
	// statement, when set, refuses a statement the driver would not run as
	// the one statement it makes read-only, when the configuration is
	// loaded.
	statement func(statement string) error
}

// sqlDriverTable is the drivers built in, by name.
var sqlDriverTable = map[string]*sqlDriver{}

// registerSQLDriver adds a driver, from the init of its file.
func registerSQLDriver(d *sqlDriver) {
	if _, exists := sqlDriverTable[d.name]; exists {
		panic(fmt.Sprintf("sql driver %q registered twice", d.name))
	}
	sqlDriverTable[d.name] = d
	fetch.SQLDriverNames = append(fetch.SQLDriverNames, d.name)
}

// sqlConnectSpec is what one connection is made with: the target, the
// account with the credentials read from their files for this connection,
// the database, the options, the TLS configuration (nil for none) and the
// dialer that holds every connection to the collector's policy and keeps
// it alive.
type sqlConnectSpec struct {
	host, port string
	// HostPort is host:port, what is dialed.
	hostPort string
	// account is a Snowflake target's account identifier.
	account     string
	username    string
	password    string
	privateKey  *rsa.PrivateKey
	database    string
	serviceName string
	options     map[string]string
	tls         *tls.Config
	// tlsDigest is a digest of the TLS settings and the files read for
	// them, which tells one configuration from another.
	tlsDigest string
	dial      func(ctx context.Context, network, address string) (net.Conn, error)
	// appName is the name the connection gives itself where the driver
	// sends one (sqlAppName).
	appName string
	// limit is the collector's response limit, 0 for none. A driver that can
	// be told the most it reads of the server at once is told the limit plus
	// sqlMessageSlack. So a row larger than the limit is refused before it is
	// read whole, not after.
	limit int64
}

// sqlMessageSlack is how much a driver bounded by the response limit may
// read of one message beyond the limit. It covers what the protocol adds to
// a row's values, which the limit does not count (a length for each, NULLs
// among them), and a description of a wide result or a long error message.
// A row within the limit plus this much is read, and then refused by the
// limit on its values.
const sqlMessageSlack = 1 << 20

// sqlAppName is the name the exporter's connections give themselves where a
// driver sends one, so that a database administrator can tell them apart.
const sqlAppName = "prometheus-universal-exporter"

// sqlDial is the dialer of a pool's connections. It connects to address,
// retrying a connection that could not be made under the trip's retry
// (fetch.RetriedDial), checks the address it connected to against the
// collector's policy, as an http request's connections are
// (CheckConnection), and sets TCP keepalives at interval, none at 0. It
// dials TCP alone. A driver asking for anything else would reach an address
// checkConnAddr does not see as TCP, so it is refused (go-mssqldb asks the SQL Server Browser over UDP for an instance
// a routing answer names without a port, tds.go getInstances).
func sqlDial(policy *fetch.TargetPolicy, host string, interval time.Duration) func(ctx context.Context, network, address string) (net.Conn, error) {
	keepalive := interval
	if keepalive <= 0 {
		keepalive = -1
	}
	dial := fetch.RetriedDial((&net.Dialer{KeepAlive: keepalive}).DialContext)
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		switch network {
		case "tcp", "tcp4", "tcp6":
		default:
			return nil, fmt.Errorf("the driver asked for a %s connection to %s, and the exporter makes TCP connections alone, each held to the target lists; "+
				"make the server reachable over TCP at the target's host and port", network, address)
		}
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		fetch.BoundUnacked(conn)
		if policy == nil {
			return conn, nil
		}
		dialed, _, splitErr := net.SplitHostPort(address)
		if splitErr != nil {
			dialed = address
		}
		// A driver that speaks HTTP dials the host it was given, and a
		// driver dials no host but the target's: anything else is refused,
		// as an http request's connection to a host it did not check is.
		if canonical, err := fetch.CanonicalHost(dialed); err != nil || !sameHost(canonical, host) {
			_ = conn.Close()
			return nil, &fetch.TargetRefusedError{Host: dialed, Reason: "the connection is to a host the request did not check"}
		}
		if err := checkConnAddr(policy, host, conn); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	}
}

// sqlDriverPanic is the error of a driver that panicked, with the value
// recover gave. A driver's fault, which an answer the driver did not expect
// can set off, fails the one connection or statement, never the process.
// The connection it was on is given up.
func sqlDriverPanic(driverName string, recovered any) error {
	return fmt.Errorf("the %s driver failed on what the server sent (it panicked: %v); the connection is given up, "+
		"and if this repeats the server or something between it and the exporter is answering in a way the driver cannot read", driverName, recovered)
}

// sqlConnectRecovering runs connect and turns a panic of the driver into
// sqlDriverPanic. database/sql calls a connector in two places:
//   - in the goroutine of the scrape that asks for a connection, where a
//     panic would leave the connection counted as open, holding a place at
//     max_per_target for good;
//   - in its own goroutine that opens connections for scrapes waiting for
//     one, where a panic would end the process.
func sqlConnectRecovering(ctx context.Context, driverName string, connect func(ctx context.Context, spec *sqlConnectSpec) (driver.Conn, error), spec *sqlConnectSpec) (conn driver.Conn, err error) {
	defer func() {
		if r := recover(); r != nil {
			conn, err = nil, sqlDriverPanic(driverName, r)
		}
	}()
	return connect(ctx, spec)
}

// checkOwnDial applies the policy to host for a driver that dials by itself
// (sqlDriver.ownDial). It checks the name, then every address it resolves
// to, before the driver connects, since nothing checks the connection. A
// host whose addresses could not be looked up fails, unlike one behind a
// proxy (unresolved). The driver looks the name up itself and connects to
// whatever that gives, which nothing here has held to the policy.
func checkOwnDial(ctx context.Context, p *fetch.TargetPolicy, host string) error {
	_, err := p.CheckHost(ctx, host, true, true)
	return err
}

// sameHost says two canonical hosts are the same: the same name, or the
// same address however each is written.
func sameHost(a, b string) bool {
	if a == b {
		return true
	}
	x, errA := netip.ParseAddr(a)
	y, errB := netip.ParseAddr(b)
	return errA == nil && errB == nil && x.Unmap() == y.Unmap()
}

// checkConnAddr holds the address conn is connected to to policy, for host.
func checkConnAddr(policy *fetch.TargetPolicy, host string, conn net.Conn) error {
	remote, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return nil
	}
	addr, ok := netip.AddrFromSlice(remote.IP)
	if !ok {
		return nil
	}
	nameAllowed, err := policy.CheckName(host)
	if err != nil {
		return err
	}
	return policy.CheckAddr(host, addr.Unmap(), nameAllowed)
}

// sqlReadOnlyTx runs a statement in a transaction begun read-only through
// database/sql, which the driver turns into its own words (BEGIN READ ONLY,
// START TRANSACTION READ ONLY). The statements setup gives for the timeout
// run in it first. The transaction is rolled back at the end, since it has
// done nothing to keep.
func sqlReadOnlyTx(setup func(timeout time.Duration) []string) func(ctx context.Context, conn *sql.Conn, statement string, args []any, timeout time.Duration) (*sql.Rows, func(), error) {
	return sqlTx(sql.TxOptions{ReadOnly: true}, setup)
}

// sqlTx runs a statement in a transaction begun with opts, after the
// statements setup gives.
//
// database/sql rolls back a transaction whose context ends from a goroutine
// of its own (Tx.awaitDone). It then closes the *sql.Conn the transaction
// was begun on, at whatever moment that goroutine runs, unless the driver's
// connection both resets its session and says whether it is valid
// (beginDC's keepConnOnRollback). The scrape still holds the Conn then and
// calls Conn.Raw on it, to give it back or close it. Raw is not safe
// against that close: one that completes between Raw's check that the Conn
// is open and its lock hands Raw a nil connection (sql.go grabConn), a
// panic. So the transaction is begun with a context of its own, which ends
// only once done or a failure has rolled it back, and nothing closes the
// Conn behind the scrape. BEGIN is still bounded by ctx, which the guarded
// connection gives the driver in its place (sqlBeginContext). done then
// does what database/sql would have done: when ctx ended while the
// transaction was open (at the scrape's deadline, or when the statement was
// ended before its rows were all read), the connection is closed instead of
// given back, unless it resets its session and says whether it is valid.
func sqlTx(opts sql.TxOptions, setup func(timeout time.Duration) []string) func(ctx context.Context, conn *sql.Conn, statement string, args []any, timeout time.Duration) (*sql.Rows, func(), error) {
	return func(ctx context.Context, conn *sql.Conn, statement string, args []any, timeout time.Duration) (*sql.Rows, func(), error) {
		keep := false
		_ = conn.Raw(func(dc any) error {
			_, resets := dc.(driver.SessionResetter)
			_, validates := dc.(driver.Validator)
			keep = resets && validates
			return nil
		})
		txCtx, cancel := context.WithCancel(context.WithValue(context.WithoutCancel(ctx), sqlBeginContext{}, ctx))
		tx, err := conn.BeginTx(txCtx, &opts)
		if err != nil {
			cancel()
			step := "beginning the transaction"
			if opts.ReadOnly {
				step = "beginning the read-only transaction"
			}
			return nil, nil, &sqlStepError{step: step, err: err}
		}
		rollback := func() {
			ended := ctx.Err() != nil
			_ = tx.Rollback()
			cancel()
			if ended && !keep {
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
		}
		if setup != nil {
			for _, s := range setup(timeout) {
				if _, err := tx.ExecContext(ctx, s); err != nil {
					rollback()
					return nil, nil, &sqlStepError{step: "running " + s, err: err}
				}
			}
		}
		rows, err := tx.QueryContext(ctx, statement, args...)
		if err != nil {
			rollback()
			return nil, nil, err
		}
		return rows, func() { _ = rows.Close(); rollback() }, nil
	}
}

// sqlStepError is the failure of a step of sqlTx before the statement. It
// holds the step, which the exporter wrote, and the driver's error, which
// the pool marks as the server's answer inside it (sqlServerAnswer). So what
// a probe's caller is told still names the step.
type sqlStepError struct {
	step string
	err  error
}

func (e *sqlStepError) Error() string { return e.step + ": " + e.err.Error() }

func (e *sqlStepError) Unwrap() error { return e.err }

// sqlServerAnswer is err, an error the driver gave, marked as holding the
// operator's detail when it is the server's own report of an error
// (sqlDriver.serverError). The log and the debug report show the server's
// message, and a probe's caller is told the code alone. An error that is
// not the server's, such as a connection refused or a TLS handshake that
// failed, is the exporter's side of the story and is returned as it is.
func (d *sqlDriver) sqlServerAnswer(err error) error {
	if err == nil || d.serverError == nil {
		return err
	}
	if step, ok := err.(*sqlStepError); ok { //nolint:errorlint // only the step sqlTx returned, around the driver's error
		return &sqlStepError{step: step.step, err: d.sqlServerAnswer(step.err)}
	}
	code, ok := d.serverError(err)
	if !ok {
		return err
	}
	return model.WithOperatorDetail(err, "the database answered "+code+"; its message is in the exporter's log")
}

// sqlBeginContext is the context key of the context a transaction's BEGIN
// is bounded by, which the guarded connection gives the driver in place of
// the transaction's own (sqlTx).
type sqlBeginContext struct{}

// sqlTLSModeOf is the TLS a collector's request asks of d: by its TLS
// option, or, left out, verified TLS when a tls key is set and none
// otherwise.
func sqlTLSModeOf(d *sqlDriver, options map[string]string, tlsSet bool) sqlTLSMode {
	if d.tlsOption == "" {
		return sqlTLSVerify
	}
	if value, ok := options[d.tlsOption]; ok {
		return d.tlsModes[value]
	}
	if tlsSet {
		return sqlTLSVerify
	}
	return sqlTLSOff
}

// sqlOptionNames lists the options of d, sorted, for messages.
func sqlOptionNames(d *sqlDriver) string {
	names := model.SortedKeys(d.options)
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// errSQLNoDriver is the error of a driver's Open, which the exporter never
// calls: every connection is made through a connector (sqlConnector).
var errSQLNoDriver = errors.New("connections of the sql request type are made through its connector")

// sqlDriverStub is the driver.Driver a connector names, as database/sql
// asks of one.
type sqlDriverStub struct{}

func (sqlDriverStub) Open(string) (driver.Conn, error) { return nil, errSQLNoDriver }
