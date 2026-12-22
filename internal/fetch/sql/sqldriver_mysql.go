package sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The mysql driver is go-sql-driver/mysql, for MySQL and MariaDB. A
// statement runs in a transaction started READ ONLY. multiStatements stays
// off, so the server refuses two statements joined with ;, and the
// arguments are sent bound, never written into the statement. The driver
// closes the connection when the scrape's deadline comes, but the server
// ends the statement only when it notices. So the server is also told to end
// it at the scrape's time left, in the transaction before it, as with
// postgres's statement_timeout. MySQL uses max_execution_time, MariaDB uses
// max_statement_time, and a server of neither kind, or one older than the
// variable, uses nothing (mysqlStatementTimeout). Which kind the server is
// comes from asking it once on the connection (mysqlRun).
//
// A read-only transaction alone does not hold the statement to reading.
// MariaDB ends it before a DDL statement (CREATE, DROP, TRUNCATE), as MySQL
// and MariaDB do at a COMMIT in a stored procedure, and what follows runs
// outside it. So every transaction of the connection is read-only too
// (mysqlSessionReadOnly), and the server refuses those as well.
func init() {
	registerSQLDriver(&sqlDriver{
		name:      fetch.SQLDriverMySQL,
		port:      func(map[string]string) string { return "3306" },
		options:   map[string][]string{"tls": {"false", "true", "skip-verify"}},
		tlsOption: "tls",
		tlsModes:  map[string]sqlTLSMode{"false": sqlTLSOff, "true": sqlTLSVerify, "skip-verify": sqlTLSInsecure},
		connect:   connectMySQL,
		run:       mysqlRun,
		readOnly:  "transaction",
		timedOut:  mysqlTimedOut,
		value:     mysqlValue,

		serverError: mysqlServerError,
	})
}

// mysqlServerError recognises the server's ERR packet, which the driver
// gives as a MySQLError, by its error number and, when the server sent
// one, its SQLSTATE.
func mysqlServerError(err error) (string, bool) {
	var myErr *mysql.MySQLError
	if !errors.As(err, &myErr) {
		return "", false
	}
	code := "error " + strconv.Itoa(int(myErr.Number))
	if myErr.SQLState != [5]byte{} {
		code += " (SQLSTATE " + string(myErr.SQLState[:]) + ")"
	}
	return code, true
}

// mysqlRun runs a statement in a read-only transaction, after setting the
// server's own time limit (mysqlStatementTimeout). The server's version is
// asked once on a connection, the first time a statement runs on it, and
// kept with it. The query is SELECT VERSION(), outside the transaction,
// within the scrape's deadline. The connection's transactions are made
// read-only then too.
func mysqlRun(ctx context.Context, conn *sql.Conn, statement string, args []any, timeout time.Duration) (*sql.Rows, func(), error) {
	var guarded *sqlGuardedConn
	_ = conn.Raw(func(dc any) error {
		guarded = sqlGuardedOf(dc)
		return nil
	})
	version := ""
	if guarded != nil {
		version = guarded.serverVersion
	}
	if version == "" {
		if err := conn.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
			return nil, nil, &sqlStepError{step: "asking the server's version", err: err}
		}
		// A server that refuses it, such as a proxy that does not know it, is
		// still sent each statement in a read-only transaction.
		var refused *mysql.MySQLError
		if _, err := conn.ExecContext(ctx, mysqlSessionReadOnly); err != nil && !errors.As(err, &refused) {
			return nil, nil, &sqlStepError{step: "running " + mysqlSessionReadOnly, err: err}
		}
		if guarded != nil {
			guarded.serverVersion = version
		}
	}
	limited := guarded == nil || !guarded.noStatementLimit
	setup := func(left time.Duration) []string {
		if !limited {
			return nil
		}
		return mysqlStatementTimeout(version, left)
	}
	rows, done, err := sqlReadOnlyTx(setup)(ctx, conn, statement, args, timeout)
	// A server may say it is a version that has the variable and yet not know
	// it, such as a proxy speaking for another server, as ProxySQL or Vitess
	// may. The variable is then no longer set on the connection, and the
	// statement runs without it, rather than every scrape of it failing.
	var step *sqlStepError
	if limited && err != nil && errors.As(err, &step) && strings.HasPrefix(step.step, "running SET SESSION ") && mysqlUnknownVariable(err) && ctx.Err() == nil {
		if guarded != nil {
			guarded.noStatementLimit = true
		}
		limited = false
		return sqlReadOnlyTx(setup)(ctx, conn, statement, args, timeout)
	}
	return rows, done, err
}

// mysqlSessionReadOnly makes every transaction of a connection read-only,
// the ones a statement begins by ending the exporter's among them.
const mysqlSessionReadOnly = "SET SESSION TRANSACTION READ ONLY"

// mysqlValue reads the values the driver gives in forms of their own: a BIT,
// given as its bytes, the highest first, is the whole number they are, and a
// zero date (0000-00-00), given as the zero time, is no date, as a NULL is.
// MySQL has no date in the year 1.
func mysqlValue(v any, dbType string) (any, error) {
	switch x := v.(type) {
	case []byte:
		if dbType == "BIT" && len(x) <= 8 {
			var bits uint64
			for _, b := range x {
				bits = bits<<8 | uint64(b)
			}
			return bits, nil
		}
	case time.Time:
		if x.IsZero() {
			return nil, nil
		}
	}
	return v, nil
}

// mysqlUnknownVariable recognises the server's refusal of a variable it
// does not know: error 1193, ER_UNKNOWN_SYSTEM_VARIABLE.
func mysqlUnknownVariable(err error) bool {
	var myErr *mysql.MySQLError
	return errors.As(err, &myErr) && myErr.Number == 1193
}

// mysqlStatementTimeout returns what sets the server's own time limit on the
// session's statements to the scrape's time left, at least a millisecond. It
// depends on the version the server gave. MariaDB from 10.1.1 uses
// max_statement_time, in seconds. MySQL from 5.7.8 uses max_execution_time,
// in milliseconds, which bounds a SELECT. A server older than its variable,
// or whose version reads as neither's, is set nothing, rather than refuse
// every scrape over a variable it does not know.
func mysqlStatementTimeout(version string, timeout time.Duration) []string {
	if timeout <= 0 {
		return nil
	}
	ms := max(timeout.Milliseconds(), 1)
	major, minor, patch, ok := mysqlVersionNumbers(version)
	switch {
	case !ok:
		return nil
	case strings.Contains(version, "MariaDB"):
		if mysqlAtLeast(major, minor, patch, 10, 1, 1) {
			return []string{fmt.Sprintf("SET SESSION max_statement_time = %d.%03d", ms/1000, ms%1000)}
		}
	case mysqlAtLeast(major, minor, patch, 5, 7, 8):
		return []string{"SET SESSION max_execution_time = " + strconv.FormatInt(ms, 10)}
	}
	return nil
}

// mysqlVersionNumbers reads the major, minor and patch numbers of a
// server's version: 8.0.36, 8.4.0-log, 10.11.6-MariaDB-1:10.11.6+maria~ubu2204.
// MariaDB's replication prefix, 5.5.5-, which a MariaDB server puts before
// its own version, is skipped.
func mysqlVersionNumbers(version string) (major, minor, patch int, ok bool) {
	version = strings.TrimPrefix(version, "5.5.5-")
	numbers := mysqlVersion.FindStringSubmatch(version)
	if numbers == nil {
		return 0, 0, 0, false
	}
	major, _ = strconv.Atoi(numbers[1])
	minor, _ = strconv.Atoi(numbers[2])
	patch, _ = strconv.Atoi(numbers[3])
	return major, minor, patch, true
}

// mysqlVersion is a version's major, minor and patch numbers at its start.
var mysqlVersion = regexp.MustCompile(`^(\d{1,4})\.(\d{1,4})\.(\d{1,4})`)

// mysqlAtLeast says major.minor.patch is the version a.b.c or a later one.
func mysqlAtLeast(major, minor, patch, a, b, c int) bool {
	if major != a {
		return major > a
	}
	if minor != b {
		return minor > b
	}
	return patch >= c
}

// mysqlTimedOut recognises the server ending a statement at the time limit
// mysqlStatementTimeout set: MySQL's error 3024 (ER_QUERY_TIMEOUT) and
// MariaDB's 1969 (ER_STATEMENT_TIMEOUT).
func mysqlTimedOut(err error) bool {
	var myErr *mysql.MySQLError
	return errors.As(err, &myErr) && (myErr.Number == 3024 || myErr.Number == 1969)
}

// mysqlConfig is the configuration of a connection made with spec.
func mysqlConfig(spec *sqlConnectSpec) *mysql.Config {
	config := mysql.NewConfig()
	config.Net, config.Addr = "tcp", spec.hostPort
	config.User, config.Passwd, config.DBName = spec.username, spec.password, spec.database
	config.TLS = spec.tls
	config.DialFunc = mysqlDial(spec.dial)
	// DATETIME and TIMESTAMP are read as times, in UTC, as the other
	// drivers read them, rather than as text.
	config.ParseTime = true
	config.MultiStatements = false
	config.InterpolateParams = false
	config.AllowAllFiles = false
	config.AllowCleartextPasswords = false
	config.ConnectionAttributes = "program_name:" + spec.appName
	// The driver's own log of a broken connection would reach stderr
	// unformatted; the scrape's error says what failed.
	config.Logger = &mysql.NopLogger{}
	return config
}

// mysqlDial is the exporter's dialer, with its TCP connections handed to the
// driver as another type. The driver switches TCP keepalives on, at the
// operating system's period, on a connection that is a *net.TCPConn
// (go-sql-driver/mysql connector.go, Connect). That would undo the
// keepalives the dialer set, or switched off. The connection still offers
// its file descriptor (syscall.Conn), which the driver's check of an idle
// connection reads.
func mysqlDial(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if tcp, ok := conn.(*net.TCPConn); ok {
			return mysqlTCPConn{tcp}, err
		}
		return conn, err
	}
}

// mysqlTCPConn is a TCP connection that is not a *net.TCPConn to the
// driver, so that it leaves its keepalives as they are.
type mysqlTCPConn struct{ *net.TCPConn }

func connectMySQL(ctx context.Context, spec *sqlConnectSpec) (driver.Conn, error) {
	connector, err := mysql.NewConnector(mysqlConfig(spec))
	if err != nil {
		return nil, err
	}
	return connector.Connect(ctx)
}
