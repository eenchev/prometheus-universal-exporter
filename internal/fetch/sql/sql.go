package sql

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The sql request type runs one statement on a database and hands the rows
// it returns to the transforms. A csv transform gets them by column name,
// one series per row. jq, yq and python get a list of objects,
// [{column: value}, ...].
//
//	request:
//	  type: sql
//	  driver: postgres                       # required
//	  database: app
//	  username: metrics                      # required
//	  password_file: /etc/exporter/db/password
//	  statement: SELECT state, count(*) AS n FROM jobs WHERE queue = $1 GROUP BY state
//	  args: ["{{param_queue:default}}"]
//
// The probe's target is the server, host or host:port, with the driver's
// port when the port is left out. A Snowflake target is the account
// identifier. The target holds no credentials, database or options. They
// are the collector's keys, so a probe cannot reach a database the
// configuration does not name. The statement uses the driver's own
// placeholder style ($1, ?, @p1, :1). args are sent as values, never as
// SQL: bound to the statement, or, by the clickhouse driver, written into
// it quoted as literals. Only args and database may hold {{param_...}}
// placeholders.
//
//   - The statement runs read-only where the database supports it: in a
//     read-only transaction (postgres, mysql, oracle, vertica) or with a
//     read-only setting (clickhouse). SQL Server cannot do this, so it runs
//     the statement in a transaction that is always rolled back. Snowflake
//     runs it as it is. Both need an account that can only read.
//   - It is bounded by the scrape's deadline, at which the drivers cancel
//     it, and by the database's own time limit where the exporter can set
//     one: postgres's statement_timeout, MySQL's max_execution_time,
//     MariaDB's max_statement_time and SQL Server's LOCK_TIMEOUT.
//   - Connections are kept in a pool per collector, target and connection
//     settings. The pool is shared by the collector's scrapes of the target
//     and closed when a reload removes or changes the collector (sqlpool.go).
//
// The drivers live in sqldriver_<name>.go files, each the only file that
// imports its module (sqldriver.go). mysql, postgres and sqlserver are
// built with the type; the others only with their sql_driver_<name> tag.
// Without this type's build constraint none of them is linked.

// SQLConfig is a sql collector's own request keys: the database driver, the
// database, the one statement run and the values bound to its placeholders,
// the driver's allow-listed settings, an Oracle database's service, the
// maximum rows a statement may return (0 for the default), and how the type
// keeps connections to a target. The account and its credential files
// belong to the common part, which other types also use.
type SQLConfig struct {
	Driver    string `yaml:"driver,omitempty"`
	Database  string `yaml:"database,omitempty"`
	Statement string `yaml:"statement,omitempty"`
	// StatementFile is the file the statement is read from, in place of
	// Statement, when the configuration loads (readSQLStatementFile); the
	// text read is statementText, which the statement run is.
	StatementFile string `yaml:"statement_file,omitempty"`
	statementText string
	Args          []string `yaml:"args,omitempty"`
	// ArgTypes are the types args are bound as, one for each, by its
	// place: text, int, float or bool (sqlArgTypes). Left out, every arg
	// is bound as text.
	ArgTypes    []string              `yaml:"arg_types,omitempty"`
	Options     map[string]string     `yaml:"options,omitempty"`
	ServiceName string                `yaml:"service_name,omitempty"`
	MaxRows     int                   `yaml:"max_rows,omitempty"`
	Connections *model.SQLConnections `yaml:"connections,omitempty"`
	// Statements are several statements, each with its own name and args,
	// run in order on one connection. They replace statement,
	// statement_file, args and arg_types. The document holds each
	// statement's rows under its name (docs/SQL.md#several-statements).
	Statements []SQLStatement `yaml:"statements,omitempty"`
}

// MarshalYAML writes the keys as a configuration writes them. For a
// statement read from statement_file, it also writes a digest of the text
// read. A reload compares a collector's YAML to detect a changed collector,
// and a probe's cache key is made from it (model.RequestConfig.MarshalYAML).
// Editing a statement file changes the collector as much as editing its
// statement in place would. Nothing reads the YAML back.
func (s SQLConfig) MarshalYAML() (any, error) {
	type plain SQLConfig
	if s.StatementFile == "" {
		return plain(s), nil
	}
	sum := sha256.Sum256([]byte(s.statementText))
	return struct {
		plain  `yaml:",inline"`
		Digest string `yaml:"statement_file_sha256"`
	}{plain(s), hex.EncodeToString(sum[:])}, nil
}

// sqlRequest is a sql collector's own request keys: the zero SQLConfig of a
// collector built in code whose request has not been validated, which sets
// them (ValidateRequest).
func sqlRequest(c *model.Collector) SQLConfig {
	own, _ := c.Request.Own.(SQLConfig)
	return own
}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name: fetch.RequestTypeSQL,
		Fields: []string{
			"retry", "username", "password_file", "private_key_file", "tls", "max_response_bytes",
			"allowed_targets", "denied_targets",
		},
		Config:            SQLConfig{},
		KeyRules:          sqlKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "username", "password_file", "private_key_file", "connections", "tls"},
		Requester:         sqlRequester{},
		Rows:              true,
		TargetHint:        sqlTargetHint,
		AnswerHint:        "Paste the rows as JSON, a list of objects of each row's columns by name, as the Response of a run shows them",
		Templates:         sqlTemplates,
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			if len(sqlRequest(c).Statements) > 0 {
				return fetch.UnusedParamsIn(c, unused, "its request.database, its statements' args or its label values")
			}
			return fetch.UnusedParamsIn(c, unused, "its request.database, its args or its label values")
		},
		SchemaRule:         sqlSchemaRule,
		CheckTargetRequest: checkSQLTargetRequest,
		Stage:              "sql",
		CheckFiles:         checkSQLFiles,
		// The statement file, which the configuration is checked against
		// and which a reload reads again, is watched with the files the
		// configuration names (config.namedFiles).
		NamedFiles: func(c *model.Collector) []string {
			if file := sqlRequest(c).StatementFile; file != "" {
				return []string{file}
			}
			return nil
		},
		Follow:           sqlPools.follow,
		CloseConnections: sqlPools.closeAll,
		Connections:      sqlPools.collectorConnections,
		ConnectionLimit:  sqlPools.limitCounts,
		ConnectionPools:  sqlPools.collectorPools,
		Families: []string{
			"http_exporter_sql_connections", "http_exporter_sql_idle_connections", "http_exporter_sql_targets",
			"http_exporter_sql_connects_total", "http_exporter_sql_keepalive_failures_total",
			"http_exporter_sql_limit_waits_total", "http_exporter_sql_limit_failures_total", "http_exporter_sql_rows",
		},
	})
	fetch.SQLNamedResultsFunc = func(c *model.Collector) bool { return len(sqlRequest(c).Statements) > 0 }
	fetch.TemplateEscapers["database"] = escapeSQLDatabase
	// An arg of a type but text is sent as a value, as one of text is, and
	// checked against its type once filled.
	for _, kind := range sqlArgKinds {
		fetch.TemplateEscapers[kind] = func(_, _, value string) (string, error) { return value, nil }
		fetch.TemplateRenderedRules[kind] = sqlArgRule(kind)
	}
}

// sqlRequester is the sql request type's Requester.
type sqlRequester struct{}

// Validate checks a sql collector's request and fills in its defaults.
func (sqlRequester) Validate(c *model.Collector) error {
	return validateSQLRequest(c)
}

// Fetch performs one request of a sql collector.
func (sqlRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	return fetchSQL(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks a sql collector's target.
func (sqlRequester) CheckTarget(c *model.Collector, target string, static bool) error {
	return checkSQLTarget(c, target, static)
}

// Label is the url label of a sql request.
func (sqlRequester) Label(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	return sqlLabel(target, c, overrides)
}

// Method is the http_method label of a sql request.
func (sqlRequester) Method(*model.Collector, fetch.RequestOverrides) string { return sqlMethod }

// Display renders a sql target for logs and labels.
func (sqlRequester) Display(target string) string {
	return sqlDisplay(target)
}

// sqlMethod is the http_method label of a statement.
const sqlMethod = "QUERY"

// The defaults of request.max_rows and of the connection settings.
const (
	defaultSQLMaxRows          = 10000
	defaultSQLMaxPerTarget     = 2
	defaultSQLMaxIdlePerTarget = 1
	defaultSQLMaxTargets       = 50
	defaultSQLIdleTimeout      = 5 * time.Minute
	defaultSQLMaxLifetime      = time.Hour
	defaultSQLKeepalive        = 30 * time.Second
)

// The ways a kept connection is checked (request.connections.keepalive.check).
const (
	sqlCheckTCP  = model.SQLKeepaliveCheckTCP
	sqlCheckPing = model.SQLKeepaliveCheckPing
)

// sqlMinKeepalive is the shortest keepalive interval but 0, as sshfile's.
const sqlMinKeepalive = time.Second

// sqlAccount is what a Snowflake account identifier may be made of: an
// organisation and account name, myorg-myaccount, or a locator with its
// region, xy12345.eu-west-1.
var sqlAccount = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)

// sqlDriverOf is the driver of a validated collector.
func sqlDriverOf(c *model.Collector) *sqlDriver {
	return sqlDriverTable[sqlRequest(c).Driver]
}

// sqlAddress is a target as a sql request reaches it: host is the name or
// address the policy matches, HostPort what is dialed, and account a
// Snowflake target's account identifier.
type sqlAddress struct {
	host, port, hostPort, account string
}

// parseSQLTarget reads a target of c: host, host:port or [v6]:port, with the
// driver's port when it names none. For a driver whose targets are
// accounts, it is an account identifier. Nothing else may come with it: the
// account is request.username and the database is request.database.
func parseSQLTarget(c *model.Collector, raw string) (sqlAddress, error) {
	raw = strings.TrimSpace(raw)
	// A collector that was never validated may name no driver this build
	// has; its target is then read as a host and a port, the port left
	// out where it names none.
	d := sqlDriverOf(c)
	if d == nil {
		d = &sqlDriver{port: func(map[string]string) string { return "" }}
	}
	if strings.ContainsAny(raw, "/?#@") {
		return sqlAddress{}, fmt.Errorf("target %q has a scheme, path, query or user in it; a sql target is only the server, host or host:port: the account is request.username and the database request.database", raw)
	}
	if d.account {
		account := strings.ToLower(raw)
		if !sqlAccount.MatchString(account) {
			return sqlAddress{}, fmt.Errorf("target %q is not a Snowflake account identifier; write the account as myorg-myaccount, or its locator as xy12345.eu-west-1", raw)
		}
		host := d.host(account)
		port := d.port(sqlRequest(c).Options)
		return sqlAddress{host: host, port: port, hostPort: net.JoinHostPort(host, port), account: account}, nil
	}
	if _, port, err := net.SplitHostPort(raw); err == nil && port == "" {
		return sqlAddress{}, fmt.Errorf("target %q ends in a colon with no port after it; write the port after the colon, or leave the colon out for the driver's port", raw)
	}
	at, err := fetch.ParseHostPort(raw, raw, d.port(sqlRequest(c).Options), "5432", "a sql target is host or host:port")
	if err != nil {
		return sqlAddress{}, err
	}
	// An IPv6 address keeps its brackets without a port too, so that what
	// is shown and dialed is not read as an address and a port.
	hostPort := at.Host
	if at.Port != "" {
		hostPort = at.String()
	} else if strings.Contains(at.Host, ":") {
		hostPort = "[" + at.Host + "]"
	}
	return sqlAddress{host: at.Host, port: at.Port, hostPort: hostPort}, nil
}

// sqlTargetHint is what the collectors page and the debug page say of a
// target: the server, host or host:port, the port the driver's when it
// names none, or for a driver whose targets are accounts, the account.
func sqlTargetHint(c *model.Collector) (string, string) {
	d := sqlDriverOf(c)
	switch {
	case d == nil:
		return "Database server", "host or host:port"
	case d.account:
		return "Account", "the account identifier, such as myorg-myaccount"
	}
	if port := d.port(sqlRequest(c).Options); port != "" {
		return "Database server", "host or host:" + port
	}
	return "Database server", "host or host:port"
}

// sqlDisplay renders a target for logs and labels: as written, since a sql
// target holds no credentials, when it holds nothing but a host, a port or
// an account.
func sqlDisplay(target string) string {
	target = strings.TrimSpace(target)
	if target == "" || strings.ContainsAny(target, "/?#@ \t") || strings.ContainsFunc(target, unicode.IsControl) {
		return "<invalid target>"
	}
	return target
}

// sqlLabel returns the url label of a statement: driver://host:port/ and the
// database, or an Oracle service, as written, escaped like a URL's path
// (PathURL), with its placeholders unchanged.
// It holds neither the statement nor a credential.
func sqlLabel(target string, c *model.Collector, _ fetch.RequestOverrides) (string, error) {
	address, err := parseSQLTarget(c, target)
	if err != nil {
		return "", err
	}
	database := sqlRequest(c).Database
	if d := sqlDriverOf(c); d != nil && d.serviceName {
		database = sqlRequest(c).ServiceName
	}
	return fetch.PathURL(sqlRequest(c).Driver, address.hostPort, "/"+database), nil
}

// sqlBase is what a pool depends on, besides the target, from a collector's
// configuration and a static target's request: the account and credential
// files, the database as written, the options, the TLS settings, the
// connection settings, the policy and the response limit. The limit bounds
// how much a driver reads from the server at once, where the driver can be
// told (sqlConnectSpec.limit). A collector's pools whose base the current
// configuration no longer gives are closed (sqlPoolCache.follow).
type sqlBase struct {
	driver                                 string
	username, passwordFile, privateKeyFile string
	database, serviceName                  string
	// options is the options as one text, name=value pairs in name order.
	options string
	tls     model.TLSConfig
	conns   sqlConnSettings
	policy  *fetch.TargetPolicy
	limit   int64
}

// sqlConnSettings are the connection settings, with their defaults.
type sqlConnSettings struct {
	maxPerTarget, maxIdle, maxTargets   int
	idleTimeout, maxLifetime, keepalive time.Duration
	check                               string
}

// sqlBaseOf is the base of a scrape of c with overrides: the collector's
// settings, with a static target's account, credential files, tls block and
// connection settings over them.
func sqlBaseOf(c *model.Collector, overrides fetch.RequestOverrides) sqlBase {
	r := &c.Request
	own := sqlRequest(c)
	b := sqlBase{
		driver:         own.Driver,
		username:       strings.TrimSpace(r.Username),
		passwordFile:   r.PasswordFile,
		privateKeyFile: r.PrivateKeyFile,
		database:       own.Database,
		serviceName:    own.ServiceName,
		tls:            r.TLS,
		conns:          sqlConnSettingsOf(own.Connections, overrides.SQLConnections),
		policy:         fetch.PolicyOf(c),
		limit:          fetch.ResponseLimit(c),
	}
	var options strings.Builder
	for _, name := range model.SortedKeys(own.Options) {
		options.WriteString(name)
		options.WriteByte('=')
		options.WriteString(own.Options[name])
		options.WriteByte(0)
	}
	b.options = options.String()
	if name := strings.TrimSpace(overrides.Username); name != "" {
		b.username = name
	}
	if overrides.PasswordFile != "" || overrides.PrivateKeyFile != "" {
		b.passwordFile, b.privateKeyFile = overrides.PasswordFile, overrides.PrivateKeyFile
	}
	// A target's own tls block replaces the collector's whole; being part
	// of the base, it is part of the pool's key (sqlPoolKey), so targets
	// with blocks of their own share no connection.
	if overrides.TLS != nil {
		b.tls = *overrides.TLS
	}
	return b
}

// sqlConnSettingsOf is the connection settings of a collector's block with
// a static target's over it, key by key, and the defaults under both.
func sqlConnSettingsOf(collector, target *model.SQLConnections) sqlConnSettings {
	s := sqlConnSettings{
		maxPerTarget: defaultSQLMaxPerTarget, maxIdle: defaultSQLMaxIdlePerTarget, maxTargets: defaultSQLMaxTargets,
		idleTimeout: defaultSQLIdleTimeout, maxLifetime: defaultSQLMaxLifetime, keepalive: defaultSQLKeepalive, check: sqlCheckTCP,
	}
	for _, conns := range []*model.SQLConnections{collector, target} {
		if conns == nil {
			continue
		}
		if conns.MaxPerTarget != nil {
			s.maxPerTarget = *conns.MaxPerTarget
		}
		if conns.MaxIdlePerTarget != nil {
			s.maxIdle = *conns.MaxIdlePerTarget
		}
		if conns.MaxTargets != nil {
			s.maxTargets = *conns.MaxTargets
		}
		if conns.IdleTimeout != nil {
			s.idleTimeout = time.Duration(*conns.IdleTimeout)
		}
		if conns.MaxLifetime != nil {
			s.maxLifetime = time.Duration(*conns.MaxLifetime)
		}
		if k := conns.Keepalive; k != nil {
			if k.Interval != nil {
				s.keepalive = time.Duration(*k.Interval)
			}
			if k.Check != "" {
				s.check = k.Check
			}
		}
	}
	return s
}

// sqlDatabase is the database of a scrape, its placeholders filled.
func sqlDatabase(c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	if !fetch.HasPathParams(sqlRequest(c).Database) {
		return sqlRequest(c).Database, nil
	}
	return fetch.TemplateField{Where: "request.database", Text: sqlRequest(c).Database, Kind: "database"}.Render(overrides.Params)
}

// sqlMaxRows is the most rows a statement of c may return.
func sqlMaxRows(c *model.Collector) int {
	if sqlRequest(c).MaxRows > 0 {
		return sqlRequest(c).MaxRows
	}
	return defaultSQLMaxRows
}

// fetchSQL runs a scrape's statement on the target and answers its rows.
func fetchSQL(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, err := parseSQLTarget(c, target)
	if err != nil {
		return nil, err
	}
	database, err := sqlDatabase(c, overrides)
	if err != nil {
		return nil, err
	}
	runs, err := sqlRuns(c, overrides)
	if err != nil {
		return nil, err
	}
	if overrides.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overrides.Timeout)
		defer cancel()
	}
	base := sqlBaseOf(c, overrides)
	d := sqlDriverOf(c)
	// The host's name now; each address a connection is made to when it
	// is made, as an http request's connections are checked. A driver that
	// dials by itself has its host's addresses checked now instead.
	if base.policy != nil {
		var err error
		if d.ownDial {
			err = checkOwnDial(ctx, base.policy, address.host)
		} else {
			_, err = base.policy.Check(ctx, address.host, false)
		}
		if err != nil {
			fetch.TraceRefused(ctx, fetch.PathURL(sqlRequest(c).Driver, address.hostPort, "/"+database), err)
			return nil, err
		}
	}
	key := sqlPoolKey{collector: c.Name, address: address, database: database, base: base}
	result, err := sqlPools.query(ctx, key, c, runs)
	if err != nil {
		return nil, onSQLHost(err, address.hostPort)
	}
	return &fetch.HTTPResponse{
		StatusCode: http.StatusOK,
		NoStatus:   true,
		Headers:    http.Header{"Content-Type": {"application/json"}},
		Body:       result.shown,
		Rows:       result.rows,
		NamedRows:  result.named,
		Columns:    result.columns,
		Target:     target,
		Collector:  c.Name,
		Duration:   time.Since(start),
	}, nil
}

// onSQLHost names the server in a failed statement's error, unless the
// error names it already where a probe's caller reads it too: a server's
// message that names it is withheld from the caller (sqlServerAnswer).
func onSQLHost(err error, hostPort string) error {
	if strings.Contains(model.CallerText(err), hostPort) {
		return err
	}
	return fmt.Errorf("%w (on %s)", err, hostPort)
}

// sqlCredentials reads the credential files of base, as a connection is
// made: the password, empty when there is no password_file, and the
// private key of key-pair authentication.
func sqlCredentials(base *sqlBase) (password string, key *rsa.PrivateKey, err error) {
	if base.passwordFile != "" {
		password, err = fetch.RequiredCredential("request.password_file", base.passwordFile)
		if err != nil {
			return "", nil, err
		}
		if strings.ContainsFunc(password, unicode.IsControl) {
			return "", nil, fmt.Errorf("request.password_file %s holds a control character, a line break inside the password perhaps; write the password alone on one line", base.passwordFile)
		}
	}
	if base.privateKeyFile != "" {
		key, err = sqlPrivateKey(base.privateKeyFile)
		if err != nil {
			return "", nil, err
		}
	}
	return password, key, nil
}

// sqlPrivateKey reads the RSA private key of Snowflake's key-pair
// authentication: unencrypted PKCS#8, as openssl pkcs8 -topk8 -nocrypt
// writes it, or PKCS#1.
func sqlPrivateKey(file string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("reading request.private_key_file: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("request.private_key_file %s holds no PEM private key", file)
	}
	switch block.Type {
	case "ENCRYPTED PRIVATE KEY":
		return nil, fmt.Errorf("request.private_key_file %s is encrypted, which the exporter cannot read; write it unencrypted with openssl pkcs8 -topk8 -nocrypt, and keep the file readable by the exporter alone", file)
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("request.private_key_file %s: %w", file, err)
		}
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("request.private_key_file %s: %w", file, err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("request.private_key_file %s holds a %T key; Snowflake's key-pair authentication takes an RSA key", file, parsed)
	}
	return key, nil
}

// sqlTLSConfig returns the TLS configuration of a connection with base to
// host. It is none when the driver's TLS option, or the absence of tls keys,
// says so. Otherwise it is the tls block's, with its files read now. The
// certificate is checked against tls.server_name or the host. It is not
// checked at all when the option asks for TLS without verification, or for
// TLS verified only as tls keys say and none is set. digest tells one
// configuration from another.
func sqlTLSConfig(d *sqlDriver, base *sqlBase, options map[string]string, host string) (config *tls.Config, digest string, err error) {
	tlsSet := base.tls != model.TLSConfig{}
	mode := sqlTLSModeOf(d, options, tlsSet)
	if mode == sqlTLSOff {
		return nil, "", nil
	}
	cfg, err := fetch.TLSConfigOf(base.tls)
	if err != nil {
		return nil, "", fmt.Errorf("request.tls: %w", err)
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	if mode == sqlTLSInsecure || mode == sqlTLSVerifyByKeys && !tlsSet {
		cfg.InsecureSkipVerify = true //nolint:gosec // G402: the TLS option the operator wrote asks for an unverified connection, as require or skip-verify do
	}
	sum := sha256.New()
	fmt.Fprintf(sum, "%s\x00%t\x00", cfg.ServerName, cfg.InsecureSkipVerify)
	for _, file := range []string{base.tls.CAFile, base.tls.CertFile, base.tls.KeyFile} {
		if file != "" {
			b, _ := os.ReadFile(file)
			sum.Write(b)
		}
		sum.Write([]byte{0})
	}
	return cfg, hex.EncodeToString(sum.Sum(nil))[:32], nil
}

// sqlSchemaRule is what a sql collector's request requires, as the exporter
// does (validateSQLRequest): driver and username; one of statement,
// statement_file and statements, each written with something other than ""
// or an empty list, and with statements no args or arg_types; for the
// oracle driver, when it is built, service_name; and for the snowflake
// driver, when it is built, password_file or private_key_file. Each driver
// is named as the exporter matches it (SchemaCaselessOneOf).
func sqlSchemaRule() map[string]any {
	keys := []string{"driver", "username"}
	properties := map[string]any{}
	for _, key := range keys {
		properties[key] = fetch.SchemaWrittenKey(key)["properties"].(map[string]any)[key]
	}
	rule := map[string]any{"required": keys, "properties": properties,
		// One of the two, written with something other than "", which is
		// the key left out, as the exporter reads it: statement written ""
		// beside statement_file is statement_file alone.
		"oneOf": []any{fetch.SchemaWrittenKey("statement"), fetch.SchemaWrittenKey("statement_file"),
			map[string]any{"required": []string{"statements"}, "properties": map[string]any{"statements": map[string]any{"minItems": 1}}}}}
	// statements is a collector's statements, beside which those of its
	// one statement, args and arg_types, are refused, as the exporter
	// refuses them.
	rule["allOf"] = []any{map[string]any{
		"if":   map[string]any{"required": []string{"statements"}, "properties": map[string]any{"statements": map[string]any{"minItems": 1}}},
		"then": map[string]any{"not": map[string]any{"anyOf": []any{map[string]any{"required": []string{"args"}, "properties": map[string]any{"args": map[string]any{"minItems": 1}}}, map[string]any{"required": []string{"arg_types"}, "properties": map[string]any{"arg_types": map[string]any{"minItems": 1}}}}}},
	}}
	driverIs := func(name string) map[string]any {
		return map[string]any{"properties": map[string]any{"driver": map[string]any{"type": "string", "pattern": fetch.SchemaCaselessOneOf(name)}}, "required": []string{"driver"}}
	}
	var conditions []any
	for _, name := range fetch.BuiltSQLDrivers() {
		switch name {
		case fetch.SQLDriverOracle:
			conditions = append(conditions, map[string]any{"if": driverIs(name), "then": fetch.SchemaWrittenKey("service_name")})
		case fetch.SQLDriverSnowflake:
			conditions = append(conditions, map[string]any{"if": driverIs(name), "then": map[string]any{"anyOf": []any{fetch.SchemaWrittenKey("password_file"), fetch.SchemaWrittenKey("private_key_file")}}})
		}
	}
	rule["allOf"] = append(rule["allOf"].([]any), conditions...)
	return rule
}

// sqlDatabaseName is what a placeholder may be filled with in a sql
// collector's request.database: the characters of a database name that
// need no quoting in any of the databases.
var sqlDatabaseName = regexp.MustCompile(`^[A-Za-z0-9_.$-]+$`)

// sqlTemplates are a sql collector's database, which names the database
// the statement runs on (sqlDatabaseName), and the values bound to its
// statement, sent as values.
func sqlTemplates(c *model.Collector, _ fetch.RequestOverrides) []fetch.TemplateField {
	var out []fetch.TemplateField
	if fetch.HasPathParams(sqlRequest(c).Database) {
		out = append(out, fetch.TemplateField{Where: "request.database", Text: sqlRequest(c).Database, Kind: "database"})
	}
	own := sqlRequest(c)
	for i, arg := range own.Args {
		if fetch.HasPathParams(arg) {
			out = append(out, sqlArgFieldOf("request.", own.Args, own.ArgTypes, i))
		}
	}
	for j, s := range own.Statements {
		for i, arg := range s.Args {
			if fetch.HasPathParams(arg) {
				out = append(out, sqlArgFieldOf(fmt.Sprintf("request.statements[%d].", j), s.Args, s.ArgTypes, i))
			}
		}
	}
	return out
}

// escapeSQLDatabase refuses a value that is no database name
// (sqlDatabaseName).
func escapeSQLDatabase(where, name, value string) (string, error) {
	if !sqlDatabaseName.MatchString(value) {
		return "", fmt.Errorf("%s: the value of %s, %q, may hold only letters, digits and _ - . $, since it names the database the statement runs on", where, name, value)
	}
	return value, nil
}

// sqlKeyRules is what the configuration schema says of a sql
// collector's own keys.
func sqlKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"driver":                          {"type": "string", "pattern": fetch.SchemaCaselessOneOf(fetch.BuiltSQLDrivers()...), "description": "sql, required: the database's driver, in any case and with blanks around it or not, as the exporter matches it. mysql, postgres and sqlserver are built in; oracle, clickhouse, snowflake and vertica only in a build with SQL_DRIVERS naming them. See docs/SQL.md."},
		"database":                        {"not": fetch.SchemaOnlyBlanks(), "description": "sql: the database the statement runs on; the account's default when left out. Not for oracle, which names it by service_name. May contain {{param_name}} placeholders, filled with letters, digits and _ - . $ only."},
		"statement_file":                  {"not": fetch.SchemaOnlyBlanks(), "pattern": "^/", "description": "sql: the absolute path of a file holding the one statement run, in place of statement, which it may not be written beside: read when the configuration loads, and again at each reload, which an edit of it triggers with --config.watch. A regular UTF-8 file of at most 1MiB, the statement with no {{param_...}} placeholder; a byte order mark and the blanks around the statement are taken off. Not read by the target allocator: mount it on every replica at the same path. See docs/SQL.md#the-statement."},
		"statement":                       {"not": fetch.SchemaOnlyBlanks(), "description": "sql, required unless statement_file names the file of it: the one statement run, written with the driver's own placeholders for args ($1 for postgres, ? for mysql, clickhouse, snowflake and vertica, @p1 for sqlserver, :1 for oracle). Its rows are read by a csv transform by column name, and by jq, yq and python as a list of objects. See docs/SQL.md#the-statement."},
		"args":                            {"description": "sql: the values of the statement's placeholders, in order, as text; sent as values, never as SQL (bound, or written in quoted as literals by the clickhouse driver). May contain {{param_name}} placeholders. Bound as text unless arg_types says otherwise."},
		"arg_types":                       {"items": map[string]any{"enum": sqlArgTypes}, "description": "sql: the type each of args is bound as, one for each, in their order: text (as written), int (a whole number of 64 bits), float (a finite number) or bool (true or false, in any case). Left out, every arg is text. A value that is not of its type fails: when the configuration loads for an arg with no placeholder, or whose placeholders all have defaults; and a probe's parameter answered 400, a static target's params refused when its file loads. See docs/SQL.md#typed-args."},
		"options":                         {"description": "sql: the driver's settings, from a short list for each: postgres sslmode and application_name; mysql tls; sqlserver encrypt; oracle ssl; clickhouse protocol, compress and secure; snowflake warehouse, role and schema; vertica tlsmode. See docs/SQL.md#drivers."},
		"service_name":                    {"not": fetch.SchemaOnlyBlanks(), "description": "sql, required for the oracle driver and for no other: the service of the database."},
		"max_rows":                        {"minimum": 0, "description": "sql: the most rows the statement may return; one more fails the scrape. Defaults to 10000."},
		"statements":                      {"maxItems": maxSQLStatements, "description": "sql: several statements, in place of statement, statement_file, args and arg_types, run in order on one connection, each in a transaction of its own as the one statement is: the document is an object of each one's rows, a list of objects, under its name, which jq, yq and python read, and not a csv transform. At most 16. See docs/SQL.md#several-statements."},
		"statements[]":                    {"required": []string{"name", "statement"}},
		"statements[].name":               {"pattern": sqlStatementName.String(), "description": "The name the statement's rows are under in the document: letters, digits and _, not starting with a digit, unique among the collector's statements."},
		"statements[].statement":          {"minLength": 1, "not": fetch.SchemaOnlyBlanks(), "description": "The statement, with the driver's own placeholders for its args, as request.statement is written."},
		"statements[].args":               {"description": "The values of the statement's placeholders, in order, as request.args are of the one statement. May contain {{param_name}} placeholders."},
		"statements[].arg_types":          {"items": map[string]any{"enum": sqlArgTypes}, "description": "The type each of the statement's args is bound as, as request.arg_types."},
		"connections":                     {"description": "sql: how the collector keeps connections to a target, a server or Snowflake account, in a pool for each of its databases and accounts, the limits counting across them. A static target may set each key but max_targets for itself. See docs/SQL.md#connections."},
		"connections.max_per_target":      {"minimum": 0, "description": "The most connections open to one target at once, across its databases and accounts, keepalive pings counted; a scrape beyond waits within its deadline for one. It bounds the target's pools, one for each database and account, too. Defaults to 2; 0 sets no limit to the connections and keeps at most 64 pools."},
		"connections.max_idle_per_target": {"minimum": 0, "description": "How many connections to a target are kept idle between scrapes, across its databases and accounts. Defaults to 1; 0 keeps none."},
		"connections.max_targets":         {"minimum": 0, "description": "The most targets, servers or Snowflake accounts, the collector keeps connections to, whatever databases and accounts it reaches there; at the limit the pools of the target used longest ago are closed. Defaults to 50; 0 sets no limit."},
		"connections.idle_timeout":        {"description": "How long an idle connection is kept. Defaults to 5m; 0 keeps it as long as the collector is configured."},
		"connections.max_lifetime":        {"description": "How long a connection is used before it is closed and made again. Defaults to 1h; 0 uses it as long as it works."},
		"connections.keepalive":           {"description": "How a kept connection is found broken."},
		"connections.keepalive.interval":  {"not": fetch.SchemaLeastDuration(sqlMinKeepalive, true), "description": "How often: the TCP keepalive interval, or how often the idle connections are pinged. At least 1s; defaults to 30s; 0 checks none."},
		"connections.keepalive.check":     {"enum": fetch.SchemaOptionalEnum(model.SQLKeepaliveChecks), "description": "tcp, the default: TCP keepalives on every connection. ping: every idle connection is pinged every interval."},
	}
}
