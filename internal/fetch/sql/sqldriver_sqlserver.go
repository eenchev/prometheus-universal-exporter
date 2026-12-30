package sql

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The sqlserver driver is microsoft/go-mssqldb.
//
// SQL Server has no read-only transaction (the driver refuses one). So a
// statement runs in a transaction that is always rolled back. This undoes
// what the statement wrote, except what commits by itself, so a statement
// that is not a query is refused when the configuration is loaded
// (sqlServerQueryOnly). Before it runs,
// SET LOCK_TIMEOUT is set to the scrape's time left, so a statement waiting
// on a lock gives up when nobody waits for it any more
// (sqlServerLockTimeout). The account must still be read-only. When the
// scrape's deadline comes, the driver asks the server to stop the statement.
//
// encrypt says how much of the connection TLS covers:
//   - disable: none of it.
//   - false: the login only. Its certificate is verified only as the tls
//     keys say, as SQL Server's own tools do not verify it.
//   - true and strict: all of it. strict uses TDS 8.0, with TLS before
//     anything else.
//
// Unless encrypt is disable, a server that answers that it cannot encrypt
// is refused rather than sent the login in clear. A named instance is
// reached by its port, because finding it would ask the SQL Server Browser
// over UDP, which the exporter's dialer refuses.
func init() {
	registerSQLDriver(&sqlDriver{
		name:      fetch.SQLDriverSQLServer,
		port:      func(map[string]string) string { return "1433" },
		options:   map[string][]string{"encrypt": {"disable", "false", "true", "strict"}},
		tlsOption: "encrypt",
		tlsModes:  map[string]sqlTLSMode{"disable": sqlTLSOff, "false": sqlTLSVerifyByKeys, "true": sqlTLSVerify, "strict": sqlTLSVerify},
		connect:   connectSQLServer,
		run:       sqlTx(sql.TxOptions{}, sqlServerLockTimeout),
		readOnly:  "rollback",
		timedOut:  sqlServerTimedOut,
		value:     sqlServerValue,
		statement: sqlServerQueryOnly,

		serverError: sqlServerServerError,
		errorPlace:  sqlServerErrorPlace,
	})
}

// sqlServerNotInQuery are reserved words of Transact-SQL that no query
// holds outside quotes, and that begin a statement, or a part of one, that
// writes, runs another or ends the transaction. SQL Server needs no ;
// between statements, so SELECT 1 COMMIT DROP TABLE t is three, and only
// these words tell. BULK and USE are not among them, as OPENROWSET and
// OPTION take them, nor is MERGE, a join's hint, whose statement holds
// another of them.
var sqlServerNotInQuery = []string{
	"ALTER", "BACKUP", "BEGIN", "CHECKPOINT", "COMMIT", "CREATE", "DBCC", "DECLARE", "DELETE", "DENY", "DROP", "DUMP",
	"EXEC", "EXECUTE", "GRANT", "INSERT", "INTO", "KILL", "LOAD", "RECONFIGURE", "RESTORE", "REVERT", "REVOKE",
	"ROLLBACK", "SAVE", "SETUSER", "SHUTDOWN", "TRUNCATE", "UPDATE", "UPDATETEXT", "WRITETEXT",
}

// sqlServerQueryOnly refuses a statement that is not one query: one that
// begins with neither SELECT nor WITH, after blanks, comments, a ; and
// opening parentheses, one with more after a ;, one with a word of
// sqlServerNotInQuery, and one with ODBC's {call}, which the server runs as
// EXEC. The transaction that is rolled back does not hold a statement that
// commits it and then writes, nor a stored procedure that does. A query that
// asks another server (OPENQUERY) may still write there, which its text need
// not show: only the account's rights keep it from that.
func sqlServerQueryOnly(statement string) error {
	tokens := sqlTokens(statement, sqlDialect{nested: true, brackets: true})
	for len(tokens) > 0 && tokens[0] == ";" { // ;WITH is a common way to write it
		tokens = tokens[1:]
	}
	const why = ", and SQL Server has no read-only transaction to hold what is not one: "
	if first := sqlFirstWord(tokens); first != "SELECT" && first != "WITH" {
		return errors.New("request.statement is not a query" + why + "write a statement that begins with SELECT or WITH")
	}
	if sqlSeveral(tokens) {
		return errors.New("request.statement holds more than one statement" + why + "write one query, with nothing after its ;, and use request.statements for several")
	}
	for i, token := range tokens {
		if token == "CALL" && tokens[i-1] == "{" {
			return errors.New("request.statement holds {call}, which runs a stored procedure" + why + "write a query alone")
		}
		if word := sqlServerWordNotInQuery(token); word != "" {
			return errors.New("request.statement holds " + word + ", which no query does" + why +
				"write a query alone, and a name that is this word in brackets, [" + strings.ToLower(word) + "]")
		}
	}
	return nil
}

// sqlServerWordNotInQuery is the word of sqlServerNotInQuery that token is,
// or "". SQL Server reads a word straight after a number as a word of its
// own, 1COMMIT as 1 COMMIT, so a token that begins as no name does is told
// by its end.
func sqlServerWordNotInQuery(token string) string {
	c := token[0]
	name := c >= 'A' && c <= 'Z' || c == '_' || c == '@' || c == '#'
	for _, word := range sqlServerNotInQuery {
		if token == word || !name && strings.HasSuffix(token, word) {
			return word
		}
	}
	return ""
}

// sqlServerValue reads the values the driver gives in forms of their own: a
// UNIQUEIDENTIFIER, given as its 16 bytes as the server stores them, is the
// text the server writes for it, and a REAL, a 32-bit float widened to 64
// bits, is the 32-bit float it is.
func sqlServerValue(v any, dbType string) (any, error) {
	switch x := v.(type) {
	case []byte:
		if dbType == "UNIQUEIDENTIFIER" && len(x) == 16 {
			var id mssql.UniqueIdentifier
			if err := id.Scan(x); err != nil {
				return nil, err
			}
			return id.String(), nil
		}
	case float64:
		if dbType == "REAL" {
			return float32(x), nil
		}
	}
	return v, nil
}

// sqlServerLockTimeout bounds how long the statement waits on a lock to the
// scrape's time left, in milliseconds, a millisecond at least.
func sqlServerLockTimeout(timeout time.Duration) []string {
	if timeout <= 0 {
		return nil
	}
	return []string{"SET LOCK_TIMEOUT " + strconv.FormatInt(max(timeout.Milliseconds(), 1), 10)}
}

// sqlServerTimedOut recognises the server ending a statement at the lock
// timeout sqlServerLockTimeout set: error 1222, Lock request time out
// period exceeded.
func sqlServerTimedOut(err error) bool {
	if code, ok := sqlServerServerError(err); ok {
		return code == "error 1222"
	}
	return false
}

// sqlServerServerError recognises the server's ERROR token, which the
// driver gives as an mssql.Error, by its error number.
func sqlServerServerError(err error) (string, bool) {
	if msErr, ok := errors.AsType[mssql.Error](err); ok {
		return "error " + strconv.Itoa(int(msErr.Number)), true
	}
	return "", false
}

// sqlServerErrorPlace is the line the server says its error is on, unless it
// is one of a procedure or function that the statement calls.
func sqlServerErrorPlace(err error) sqlErrorPlace {
	if msErr, ok := errors.AsType[mssql.Error](err); ok && msErr.ProcName == "" {
		return sqlErrorPlace{line: int(msErr.LineNo)}
	}
	return sqlErrorPlace{}
}

// sqlServerEncrypt is the encrypt setting of a connection: the option, or,
// left out, true for one with TLS settings and false otherwise.
func sqlServerEncrypt(spec *sqlConnectSpec) string {
	if value, ok := spec.options["encrypt"]; ok {
		return value
	}
	if spec.tls != nil {
		return "true"
	}
	return "false"
}

// sqlServerConfig is the configuration of a connection made with spec.
func sqlServerConfig(spec *sqlConnectSpec) (msdsn.Config, error) {
	encrypt := sqlServerEncrypt(spec)
	query := url.Values{"encrypt": {encrypt}, "app name": {spec.appName}}
	if encrypt == "false" && spec.tls == nil {
		// The login alone is encrypted, and with no tls keys its
		// certificate, which SQL Server makes itself unless given one, is
		// not verified, as SQL Server's own tools do not verify it.
		query.Set("TrustServerCertificate", "true")
	}
	if spec.database != "" {
		query.Set("database", spec.database)
	}
	dsn := url.URL{Scheme: "sqlserver", User: url.UserPassword(spec.username, spec.password), Host: spec.hostPort, RawQuery: query.Encode()}
	config, err := msdsn.Parse(dsn.String())
	if err != nil {
		return config, err
	}
	if spec.tls != nil && config.Encryption != msdsn.EncryptionDisabled {
		config.TLSConfig = spec.tls
	}
	return config, nil
}

func connectSQLServer(ctx context.Context, spec *sqlConnectSpec) (driver.Conn, error) {
	connector, err := sqlServerConnector(spec)
	if err != nil {
		return nil, err
	}
	return connector.Connect(ctx)
}

// sqlServerConnector is the driver's connector of a connection made with
// spec.
func sqlServerConnector(spec *sqlConnectSpec) (*mssql.Connector, error) {
	config, err := sqlServerConfig(spec)
	if err != nil {
		return nil, err
	}
	connector := mssql.NewConnectorConfig(config)
	connector.SessionInitSQL = sqlServerTextSize(spec.limit)
	// The prelogin answer is read in clear unless the connection is TLS
	// from its first byte (strict). So the guard reads it for every other
	// setting. It refuses a server that cannot encrypt only for encrypt
	// false.
	connector.Dialer = sqlServerDialer{
		host: spec.host, dial: spec.dial,
		guard:            config.Encryption != msdsn.EncryptionStrict,
		allowUnencrypted: config.Encryption != msdsn.EncryptionOff,
	}
	return connector, nil
}

// sqlServerTextSize is the statement each connection runs when it is made
// and before each use (mssql.Connector.SessionInitSQL). It sets TEXTSIZE so
// that the server sends at most twice the response limit plus two bytes of
// a varchar(max), nvarchar(max), varbinary(max), text, ntext or image
// value. go-mssqldb reads such a value whole, however long, before the
// limit applies. The server cuts a longer value at that size, and a cut
// value is always over the limit as the exporter reads it. nvarchar text is
// two bytes per character as sent and at least one as read. So a cut value
// is refused by the limit on the rows' values and is never read cut. Other
// values are at most 8000 bytes, except xml and CLR types, which TEXTSIZE
// does not cover. With no limit the result is empty, and the driver's own
// unlimited TEXTSIZE stays.
func sqlServerTextSize(limit int64) string {
	if limit <= 0 {
		return ""
	}
	return "SET TEXTSIZE " + strconv.FormatInt(min(limit, (math.MaxInt32-2)/2)*2+2, 10)
}

// sqlServerDialer hands the driver's connections to the exporter's dialer.
// It passes the host's name rather than an address the driver looked up
// (mssql.HostDialer), so the dialer resolves it and holds it to the policy.
// guard says the server's prelogin answer is read in clear and checked
// before the driver reads it (sqlServerPreloginGuard). allowUnencrypted says
// that an answer saying the server cannot encrypt is for the driver to
// accept (encrypt disable) or refuse (true), not for the guard.
type sqlServerDialer struct {
	host             string
	dial             func(ctx context.Context, network, address string) (net.Conn, error)
	guard            bool
	allowUnencrypted bool
}

func (d sqlServerDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.dial(ctx, network, address)
	if err != nil || !d.guard {
		return conn, err
	}
	return &sqlServerPreloginGuard{Conn: conn, allowUnencrypted: d.allowUnencrypted}, nil
}

func (d sqlServerDialer) HostName() string { return d.host }

// errSQLServerNoEncryption is the error of a connection to a server that
// answers it cannot encrypt, which would be sent the login in clear.
var errSQLServerNoEncryption = errors.New("the server answered that it does not support encryption, so the login would be sent unencrypted; " +
	"enable encryption on the server, or set request.options.encrypt to disable to send the login unencrypted")

// errSQLServerEmptyEncryption is the error of a connection to a server
// whose prelogin answer has an ENCRYPTION option with no byte, which the
// driver reads without checking and panics on.
var errSQLServerEmptyEncryption = errors.New("the server's answer to the prelogin has an empty ENCRYPTION option, which no SQL Server sends; " +
	"check that the target is a SQL Server and that nothing between it and the exporter changes what it sends")

// sqlServerPreloginGuard is a connection that reads the server's answer to
// the driver's prelogin, its first message, before the driver does. It
// fails the read when that answer says the server does not support
// encryption (unless allowUnencrypted), or when its ENCRYPTION option is
// empty. The reasons:
//   - With encrypt false the driver sends the login unencrypted to such a
//     server and offers no hook to refuse it (go-mssqldb tds.go,
//     interpretPreloginResponse refuses that answer only for encrypt true).
//   - The driver reads the option's first byte without checking that it
//     exists (interpretPreloginResponse, encryptBytes[0]), whatever encrypt
//     is.
//
// The answer is read the way the driver reads it (readPrelogin): packets up
// to the first with a status, then the option table. An answer the driver
// could not read either is handed to it unchanged, for it to refuse.
type sqlServerPreloginGuard struct {
	net.Conn
	allowUnencrypted bool
	checked          bool
	// pending is what was read of the answer and not yet handed on.
	pending []byte
	err     error
}

// sqlServerPreloginLimit bounds the answer read: a prelogin answer is a few
// dozen bytes.
const sqlServerPreloginLimit = 1 << 16

func (c *sqlServerPreloginGuard) Read(b []byte) (int, error) {
	if !c.checked {
		c.checked = true
		c.pending, c.err = c.readAnswer()
	}
	if len(c.pending) > 0 {
		n := copy(b, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	if c.err != nil {
		return 0, c.err
	}
	return c.Conn.Read(b)
}

// readAnswer reads the server's first message and gives what it read, with
// errSQLServerNoEncryption, and nothing to hand on, when the message says
// the server does not support encryption.
func (c *sqlServerPreloginGuard) readAnswer() ([]byte, error) {
	var read, payload []byte
	for {
		header := make([]byte, 8)
		n, err := io.ReadFull(c.Conn, header)
		read = append(read, header[:n]...)
		if err != nil {
			return read, err
		}
		size := int(binary.BigEndian.Uint16(header[2:4]))
		if size < len(header) || len(read)+size > sqlServerPreloginLimit {
			return read, nil
		}
		body := make([]byte, size-len(header))
		n, err = io.ReadFull(c.Conn, body)
		read = append(read, body[:n]...)
		if err != nil {
			return read, err
		}
		payload = append(payload, body...)
		if header[1] != 0 {
			break
		}
	}
	switch sqlServerPreloginEncryption(payload) {
	case sqlServerEncryptEmpty:
		return nil, errSQLServerEmptyEncryption
	case sqlServerEncryptNotSupported:
		if !c.allowUnencrypted {
			return nil, errSQLServerNoEncryption
		}
	}
	return read, nil
}

// sqlServerEncryptNotSupported is the prelogin ENCRYPTION value of a server
// that does not support encryption (ENCRYPT_NOT_SUP).
const sqlServerEncryptNotSupported = 2

// sqlServerEncryptEmpty is what sqlServerPreloginEncryption gives for an
// ENCRYPTION option with no byte.
const sqlServerEncryptEmpty = -2

// sqlServerPreloginEncryption returns the first byte of the ENCRYPTION
// option (token 1) of a prelogin answer. When the option is given twice it
// uses the last one, as the driver does. It returns sqlServerEncryptEmpty
// when the option has no byte, and -1 when the driver could not read the
// option table or the table has no such option.
func sqlServerPreloginEncryption(payload []byte) int {
	const terminator, traceID, encryption, optionSize = 0xff, 0x05, 0x01, 5
	value := -1
	for offset := 0; ; offset += optionSize {
		if offset >= len(payload) {
			return -1
		}
		token := payload[offset]
		if token == terminator {
			return value
		}
		if offset+optionSize >= len(payload) {
			return -1
		}
		start := int(binary.BigEndian.Uint16(payload[offset+1:]))
		length := int(binary.BigEndian.Uint16(payload[offset+3:]))
		if token == traceID {
			continue
		}
		if start+length > len(payload) || start >= len(payload) {
			return -1
		}
		if token == encryption {
			value = sqlServerEncryptEmpty
			if length > 0 {
				value = int(payload[start])
			}
		}
	}
}
