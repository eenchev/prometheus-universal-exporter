package sql

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The postgres driver is pgx, through its database/sql adapter. A statement
// is always sent with the extended protocol and bound even when it takes no
// argument, so the server refuses two statements joined with ;. It runs in
// a transaction begun READ ONLY. SET LOCAL statement_timeout sets the
// statement timeout to the scrape's time left, so the server stops a
// statement the scrape no longer waits for. The connection is configured
// from the collector alone. pgx's PG* environment variables and its .pgpass
// file, which it would otherwise read, change nothing. The exception is
// PGSERVICE, which no connection string unsets and which is refused.
func init() {
	registerSQLDriver(&sqlDriver{
		name:        fetch.SQLDriverPostgres,
		port:        func(map[string]string) string { return "5432" },
		options:     map[string][]string{"sslmode": {"disable", "require", "verify-full"}, "application_name": nil},
		tlsOption:   "sslmode",
		tlsModes:    map[string]sqlTLSMode{"disable": sqlTLSOff, "require": sqlTLSInsecure, "verify-full": sqlTLSVerify},
		connect:     connectPostgres,
		run:         sqlReadOnlyTx(postgresStatementTimeout),
		timedOut:    postgresTimedOut,
		serverError: postgresServerError,
		errorPlace:  postgresErrorPlace,
		readOnly:    "transaction",
		value:       postgresValue,

		messageTooLarge: postgresMessageTooLarge,
	})
}

// postgresValue reads a FLOAT4, a 32-bit float that pgx gives widened to 64
// bits, as the 32-bit float it is.
func postgresValue(v any, dbType string) (any, error) {
	if f, ok := v.(float64); ok && dbType == "FLOAT4" {
		return float32(f), nil
	}
	return v, nil
}

// postgresMaxMessage is the most pgx reads of one message by default, the
// server's own bound on the messages it takes (pgproto3 maxMessageBodyLen).
const postgresMaxMessage = 0x3fffffff - 1

// postgresFrontend is pgx's reader of the server's messages, bounded to the
// response limit plus sqlMessageSlack. pgx reads a message whole (a row with
// every value in it) before handing any of it on. Without the bound, a row
// of up to a gigabyte would be read before the limit applied. A message
// over the bound fails the read from its length alone, and the connection
// with it.
func postgresFrontend(limit int64) pgconn.BuildFrontendFunc {
	return func(r io.Reader, w io.Writer) *pgproto3.Frontend {
		frontend := pgproto3.NewFrontend(r, w)
		if limit > 0 {
			frontend.SetMaxBodyLen(int(min(limit, postgresMaxMessage-sqlMessageSlack) + sqlMessageSlack))
		}
		return frontend
	}
}

// postgresMessageTooLarge recognises pgx's refusal of a message over the
// bound postgresFrontend sets.
func postgresMessageTooLarge(err error) bool {
	var tooLarge *pgproto3.ExceededMaxBodyLenErr
	return errors.As(err, &tooLarge)
}

// postgresStatementTimeout bounds the statement at the server to the
// scrape's time left, in milliseconds, a millisecond at least.
func postgresStatementTimeout(timeout time.Duration) []string {
	if timeout <= 0 {
		return nil
	}
	return []string{"SET LOCAL statement_timeout = " + strconv.FormatInt(max(timeout.Milliseconds(), 1), 10)}
}

// postgresTimedOut recognises the server ending a statement at its
// statement_timeout: SQLSTATE 57014, query_canceled, with the message the
// server gives a statement timeout, not the one of a cancel request.
func postgresTimedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "57014" && strings.Contains(pgErr.Message, "statement timeout")
}

// postgresServerError recognises the server's ErrorResponse, which pgx
// gives as a PgError, by its SQLSTATE.
func postgresServerError(err error) (string, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return "", false
	}
	return "SQLSTATE " + pgErr.Code, true
}

// postgresErrorPlace is where the server says its error is, a character of
// the statement counted from 1, and its hint. An error in a function that
// the statement calls has a position in that function instead
// (InternalPosition), which is left out.
func postgresErrorPlace(err error) sqlErrorPlace {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return sqlErrorPlace{}
	}
	return sqlErrorPlace{character: int(pgErr.Position), hint: pgErr.Hint}
}

// postgresPinned is the connection string postgresConfig parses. It names
// every key of pgconn's parseEnvSettings, except PGSERVICE's service, which
// a connection string cannot unset and postgresConfig refuses. Each key has
// the value pgx gives it when neither the connection string nor the
// environment does, except:
//   - sslmode, which is disable;
//   - user, which is a placeholder replaced as host, port and password are,
//     so that pgx does not look up the system's account for it.
//
// A variable that pgx comes to read later is caught by the test of the
// configuration's fields.
const postgresPinned = "host=localhost port=5432 dbname='' user=exporter password='' passfile='' application_name='' connect_timeout=0 " +
	"sslmode=disable sslkey='' sslcert='' sslcertmode=allow sslsni=1 sslrootcert='' sslpassword='' sslnegotiation='' target_session_attrs=any " +
	"servicefile='' timezone='' options='' min_protocol_version=3.0 max_protocol_version=3.0 channel_binding=prefer require_auth=''"

// postgresConfig is the pgx configuration of a connection made with spec.
func postgresConfig(spec *sqlConnectSpec) (*pgx.ConnConfig, error) {
	if os.Getenv("PGSERVICE") != "" {
		return nil, errors.New("the exporter's environment sets PGSERVICE, which the postgres driver reads whatever the collector says, and would take settings from; unset it")
	}
	// Parsed from a connection string that names every setting pgx would
	// otherwise take from a PG* variable (pgconn parseEnvSettings). Each
	// has the value pgx takes when nothing names it, except for plaintext.
	// So no fallback to another host or to TLS is made, and no variable
	// changes the configuration or fails the parse. Everything else is set
	// here.
	config, err := pgx.ParseConfig(postgresPinned)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(spec.port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("port %q: %w", spec.port, err)
	}
	config.Host, config.Port = spec.host, uint16(port)
	config.User, config.Password, config.Database = spec.username, spec.password, spec.database
	config.TLSConfig = spec.tls
	config.Fallbacks = nil
	config.ConnectTimeout = 0
	config.KerberosSrvName, config.KerberosSpn = "", ""
	config.SSLNegotiation = ""
	config.ValidateConnect, config.AfterConnect = nil, nil
	config.DialFunc = postgresDial(spec)
	config.BuildFrontend = postgresFrontend(spec.limit)
	// The dialer is given the host, which it resolves and holds to the
	// policy itself, rather than each address pgx would look up.
	config.LookupFunc = func(_ context.Context, host string) ([]string, error) { return []string{host}, nil }
	name := spec.appName
	if value, ok := spec.options["application_name"]; ok {
		name = value
	}
	config.RuntimeParams = map[string]string{"application_name": name}
	return config, nil
}

// postgresDial is the exporter's dialer as pgx is given it. pgx dials:
//   - the target's host, for a connection;
//   - the address its connection reached (PgConn.CancelRequest), for the
//     cancel request it sends when a statement's context ends (pgconn
//     asyncClose, after the read that the context's deadline broke off).
//
// Under a policy, the dialer would refuse that address as a host the
// request did not check. So for the cancel request the target's host is
// dialed again, held to the policy like every connection. The connection is
// kept only when it reached that very address, so the cancel request goes
// to the server running the statement or to none.
func postgresDial(spec *sqlConnectSpec) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil || host == spec.host {
			return spec.dial(ctx, network, address)
		}
		conn, err := spec.dial(ctx, network, net.JoinHostPort(spec.host, port))
		if err != nil {
			return nil, err
		}
		if conn.RemoteAddr().String() != address {
			_ = conn.Close()
			return nil, fmt.Errorf("the cancel request's connection reached %s, not the statement's server %s", conn.RemoteAddr(), address)
		}
		return conn, nil
	}
}

func connectPostgres(ctx context.Context, spec *sqlConnectSpec) (driver.Conn, error) {
	config, err := postgresConfig(spec)
	if err != nil {
		return nil, err
	}
	return stdlib.GetConnector(*config).Connect(ctx)
}
