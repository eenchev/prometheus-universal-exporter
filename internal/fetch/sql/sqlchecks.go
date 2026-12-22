package sql

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

func validateSQLRequest(x *model.Collector) error {
	r := &x.Request
	own := sqlRequest(x)
	own.Driver = strings.ToLower(strings.TrimSpace(own.Driver))
	x.Request.Own = own
	d, err := checkSQLDriver(x.Name, own.Driver)
	if err != nil {
		return err
	}
	if len(own.Statements) > 0 {
		if err := checkSQLStatements(own, d); err != nil {
			return fmt.Errorf("collector %q %w", x.Name, err)
		}
	} else if err := loadSQLStatement(x, d); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if strings.TrimSpace(r.Username) == "" {
		return fmt.Errorf("collector %q request.username is required for request.type sql: the account the statement runs as", x.Name)
	}
	if err := checkSQLAccountKeys(d, r.Username, r.PasswordFile, r.PrivateKeyFile, true); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	switch {
	case d.serviceName && strings.TrimSpace(own.ServiceName) == "":
		return fmt.Errorf("collector %q request.service_name is required for the %s driver: the service of the database the statement runs on", x.Name, d.name)
	case d.serviceName && own.Database != "":
		return fmt.Errorf("collector %q sets request.database, which the %s driver does not take; the database is named by request.service_name", x.Name, d.name)
	case !d.serviceName && own.ServiceName != "":
		return fmt.Errorf("collector %q sets request.service_name, which only the oracle driver takes; name the database with request.database", x.Name)
	}
	if err := checkSQLNameKey("request.service_name", own.ServiceName); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if own.Database != "" && strings.TrimSpace(own.Database) == "" {
		return fmt.Errorf("collector %q request.database is written with blanks alone; name the database, or leave the key out for the account's default", x.Name)
	}
	// A default, or a clock placeholder's format, that is no database
	// name is refused now: every probe that left the parameter out would
	// be answered 400, for the configuration's mistake.
	if err := (fetch.TemplateField{Where: "request.database", Text: own.Database, Kind: "database"}).Check(); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if err := checkSQLArgs("request.", own.Args, own.ArgTypes); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if err := checkSQLOptions(d, own.Options, r.TLS); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if own.MaxRows < 0 {
		return fmt.Errorf("collector %q request.max_rows must not be negative; 0, or leaving it out, is %d", x.Name, defaultSQLMaxRows)
	}
	if err := checkSQLConnections(r.Connections, false); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	return nil
}

// checkSQLDriver refuses a driver that is not given, that does not exist,
// or that this build does not include, saying how to build one that does.
func checkSQLDriver(collector, name string) (*sqlDriver, error) {
	if d := sqlDriverTable[name]; d != nil {
		return d, nil
	}
	built := strings.Join(fetch.BuiltSQLDrivers(), ", ")
	switch {
	case name == "":
		return nil, fmt.Errorf("collector %q has no request.driver; a sql collector names its database's driver, one of: %s", collector, built)
	case slices.Contains(knownSQLDrivers, name):
		return nil, fmt.Errorf("collector %q uses sql driver %q, which this build does not include; it was built with: %s. Build with SQL_DRIVERS=%s (make build SQL_DRIVERS=%s, or the image's SQL_DRIVERS build argument)", collector, name, built, name, name)
	}
	return nil, fmt.Errorf("collector %q has unknown request.driver %q; the sql drivers are %s, and this build has: %s", collector, name, strings.Join(knownSQLDrivers, ", "), built)
}

// checkSQLAccountKeys checks the account and credential keys of a collector
// or a static target. No key may be only blanks, which is neither a name nor
// a left-out key (that is ""). The account's name has no line break. A
// private key is allowed only for a driver with key-pair authentication,
// and not beside a password. A collector of such a driver needs one of the
// two. The keys take no placeholder, which the configuration refuses where
// it is not filled.
func checkSQLAccountKeys(d *sqlDriver, username, passwordFile, privateKeyFile string, collector bool) error {
	if username != "" && strings.TrimSpace(username) == "" {
		return errors.New("request.username is written with blanks alone; name the account, or leave the key out")
	}
	if strings.ContainsFunc(username, unicode.IsControl) {
		return fmt.Errorf("request.username %q has a control character, which no account's name has", username)
	}
	for _, key := range []struct{ name, value string }{{"request.password_file", passwordFile}, {"request.private_key_file", privateKeyFile}} {
		if key.value != "" && strings.TrimSpace(key.value) == "" {
			return fmt.Errorf("%s is written with blanks alone; name the file, or leave the key out", key.name)
		}
	}
	switch {
	case privateKeyFile != "" && !d.keyPair:
		return fmt.Errorf("sets request.private_key_file, which only the snowflake driver takes, for key-pair authentication; the %s driver authenticates with request.password_file", d.name)
	case privateKeyFile != "" && passwordFile != "":
		return errors.New("sets both request.password_file and request.private_key_file; a snowflake account authenticates with one of them")
	case collector && d.keyPair && privateKeyFile == "" && passwordFile == "":
		return errors.New("sets neither request.password_file nor request.private_key_file; a snowflake account authenticates with a password or, by key-pair authentication, a private key")
	}
	return nil
}

// checkSQLNameKey refuses a name written with blanks alone or holding a
// control character.
func checkSQLNameKey(key, value string) error {
	if value != "" && strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s is written with blanks alone; name it, or leave the key out", key)
	}
	if strings.ContainsFunc(value, unicode.IsControl) {
		return fmt.Errorf("%s %q has a control character", key, value)
	}
	return nil
}

// checkSQLOptions checks request.options against the driver's allow-list,
// each value against those its option accepts, and request.tls against what
// the driver can honour. A tls key beside an option that turns TLS off, or
// one the driver cannot apply, would otherwise be silently ignored.
func checkSQLOptions(d *sqlDriver, options map[string]string, t model.TLSConfig) error {
	for _, name := range model.SortedKeys(options) {
		allowed, known := d.options[name]
		if !known {
			return fmt.Errorf("request.options sets %q, which the %s driver does not take; it takes: %s", name, d.name, sqlOptionNames(d))
		}
		value := options[name]
		if allowed != nil && !slices.Contains(allowed, value) {
			return fmt.Errorf("request.options.%s is %q; the %s driver takes one of %s", name, value, d.name, strings.Join(allowed, ", "))
		}
		if strings.TrimSpace(value) == "" || strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("request.options.%s is %q; write a value without control characters, or leave the option out", name, value)
		}
	}
	return checkSQLTLS(d, options, t)
}

// checkSQLTLS holds a tls block, a collector's or a static target's own, to
// what the driver can honour with the collector's options.
func checkSQLTLS(d *sqlDriver, options map[string]string, t model.TLSConfig) error {
	tlsSet := t != model.TLSConfig{}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return errors.New("request.tls sets only one of cert_file and key_file; a client certificate needs both")
	}
	for _, key := range d.refusedTLS {
		if key == "server_name" && t.ServerName != "" {
			return fmt.Errorf("sets request.tls.server_name, which the %s driver cannot honour: it checks the certificate against the target's host", d.name)
		}
	}
	mode := sqlTLSModeOf(d, options, tlsSet)
	if tlsSet && mode == sqlTLSOff {
		return fmt.Errorf("sets request.tls, but request.options.%s is %q, which uses no TLS; leave tls out, or set %s to a value that uses TLS", d.tlsOption, options[d.tlsOption], d.tlsOption)
	}
	// The keys that say how the certificate is verified are ignored by a
	// mode that verifies none: the CA named would never be used. A client
	// certificate is presented all the same.
	if mode == sqlTLSInsecure && (t.CAFile != "" || t.ServerName != "") {
		return fmt.Errorf("sets request.tls.ca_file or server_name, which say how the server's certificate is verified, but request.options.%s is %q, which does not verify it; "+
			"set %s to %s to verify it with them, or leave them out", d.tlsOption, options[d.tlsOption], d.tlsOption, sqlVerifyingValue(d))
	}
	return nil
}

// sqlVerifyingValue is the value of d's TLS option that verifies the
// server's certificate, for messages.
func sqlVerifyingValue(d *sqlDriver) string {
	values := make([]string, 0, 1)
	for value, mode := range d.tlsModes {
		if mode == sqlTLSVerify {
			values = append(values, value)
		}
	}
	slices.Sort(values)
	return strings.Join(values, " or ")
}

// checkSQLConnections checks request.connections: no count or duration
// below 0, a keepalive interval of 0 or at least a second, and a check of
// tcp or ping. A static target's block (target set) may not set
// max_targets, which is the collector's limit across its targets.
func checkSQLConnections(conns *model.Connections, target bool) error {
	if conns == nil {
		return nil
	}
	if target && conns.MaxTargets != nil {
		return errors.New("request.connections.max_targets is the most targets a collector keeps connections to, so a static target cannot set it; set it in the collector's request.connections")
	}
	for _, count := range []struct {
		key   string
		value *int
	}{{"max_per_target", conns.MaxPerTarget}, {"max_idle_per_target", conns.MaxIdlePerTarget}, {"max_targets", conns.MaxTargets}} {
		if count.value != nil && *count.value < 0 {
			return fmt.Errorf("request.connections.%s must not be negative; 0 sets no limit", count.key)
		}
	}
	for _, duration := range []struct {
		key   string
		value *model.Duration
	}{{"idle_timeout", conns.IdleTimeout}, {"max_lifetime", conns.MaxLifetime}} {
		if duration.value != nil && *duration.value < 0 {
			return fmt.Errorf("request.connections.%s must not be negative; 0 keeps a connection as long as the collector is configured", duration.key)
		}
	}
	if k := conns.Keepalive; k != nil {
		if k.Interval != nil && *k.Interval < 0 {
			return errors.New("request.connections.keepalive.interval must not be negative; 0 checks no connection")
		}
		if k.Interval != nil && *k.Interval > 0 && time.Duration(*k.Interval) < sqlMinKeepalive {
			return fmt.Errorf("request.connections.keepalive.interval %s is under the least, %s; set 0 to check no connection", time.Duration(*k.Interval), sqlMinKeepalive)
		}
		if k.Check != "" && !slices.Contains(model.SQLKeepaliveChecks, k.Check) {
			return fmt.Errorf("request.connections.keepalive.check is %q; want tcp, TCP keepalives on the connection, or ping, a query of the database", k.Check)
		}
	}
	return nil
}

// checkSQLTargetRequest checks what a static target's request block sets
// for a sql collector. Its account and credential file replace the
// collector's together: a target that sets either replaces both of the
// collector's credential files with its own. They take no placeholder,
// like sshfile's, since a static target's own values are used as written.
// Its own tls block replaces the collector's entirely and is held to what
// the driver can honour with the collector's options. Its connection
// settings are checked too.
func checkSQLTargetRequest(c *model.Collector, t *model.StaticTarget) error {
	r := &t.Request
	for _, key := range []struct{ name, value string }{{"request.username", r.Username}, {"request.password_file", r.PasswordFile}, {"request.private_key_file", r.PrivateKeyFile}} {
		if strings.Contains(key.value, "{{") {
			return fmt.Errorf("%s %q has a placeholder; a static target's account and credential files are used as they are written, with no probe to fill one, so write the value out", key.name, key.value)
		}
	}
	d := sqlDriverOf(c)
	if d == nil {
		// A collector that was never validated: its target's keys are held
		// to the rules every driver's are.
		d = &sqlDriver{name: sqlRequest(c).Driver}
	}
	if err := checkSQLAccountKeys(d, r.Username, r.PasswordFile, r.PrivateKeyFile, false); err != nil {
		return err
	}
	if r.TLS != nil {
		if err := fetch.CheckTargetTLS(t); err != nil {
			return err
		}
		if err := checkSQLTLS(d, sqlRequest(c).Options, *r.TLS); err != nil {
			return err
		}
	}
	return checkSQLConnections(r.Connections, true)
}

// checkSQLTarget is a probe's and a static target's check of the target.
func checkSQLTarget(c *model.Collector, target string, _ bool) error {
	_, err := parseSQLTarget(c, target)
	return err
}

// checkSQLFiles reads, for --dry-run, the credential files of a collector,
// or of a static target that sets its own, and the TLS files of the
// collector's or a static target's own block, as making a connection reads
// them. It reports a file missing or unreadable, an empty password, a key
// that is not a key or is encrypted, and a certificate that does not load.
// Loading the configuration reads none of them, since a file may be mounted
// after the exporter starts.
func checkSQLFiles(c *model.Collector, t *model.StaticTarget) []string {
	who := fmt.Sprintf("collector %q", c.Name)
	overrides := fetch.RequestOverrides{}
	// A target's files are read when it names its own, the collector's
	// being read as the collector's.
	credentials, ownTLS := true, true
	if t != nil {
		credentials, ownTLS = t.Request.PasswordFile != "" || t.Request.PrivateKeyFile != "", t.Request.TLS != nil
		if !credentials && !ownTLS {
			return nil
		}
		who, overrides = fmt.Sprintf("target %q", t.Name), fetch.TargetOverrides(t)
	}
	base := sqlBaseOf(c, overrides)
	var problems []error
	if credentials {
		if _, _, err := sqlCredentials(&base); err != nil {
			problems = append(problems, err)
		}
	}
	if d := sqlDriverOf(c); ownTLS && d != nil {
		if _, _, err := sqlTLSConfig(d, &base, sqlRequest(c).Options, "localhost"); err != nil {
			problems = append(problems, err)
		}
	}
	warnings := make([]string, 0, len(problems))
	for _, err := range problems {
		warnings = append(warnings, fmt.Sprintf("%s: %v; a scrape would fail on it now (the file is read when a connection is made, so one put in place later is used then)", who, err))
	}
	return warnings
}
