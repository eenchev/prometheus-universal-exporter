package sshclient

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// This file holds the configuration and target handling shared by the
// sshfile and sshexec request types: the target (host or host:port), the
// account and its credential files (including a static target's), the keys
// of the connection kept to a host (conn.go), and the --dry-run check of
// the files. It builds with either type, so each builds without the other.

// The defaults of the connection settings.
const (
	defaultSSHKeepaliveInterval = 30 * time.Second
	defaultSSHKeepaliveCountMax = 3
	defaultSSHIdleTimeout       = 5 * time.Minute
)

// sshDefaultPort is the port of a target that names none.
const sshDefaultPort = "22"

// sshMinKeepaliveInterval is the shortest keepalive_interval but 0: each
// keepalive is given the interval to be answered in, and one shorter than a
// round trip would close every connection as soon as it is made.
const sshMinKeepaliveInterval = time.Second

// ValidateConnection checks the connection keys of an sshfile or sshexec
// collector: its account, credential files, known_hosts_file, keepalives,
// idle timeout and max_open_connections. account says what the account
// means to the type, such as "the file is read as".
func ValidateConnection(x *model.Collector, account string) error {
	r := &x.Request
	if strings.TrimSpace(r.Username) == "" {
		return fmt.Errorf("collector %q request.username is required for request.type %s: the account %s on the host", x.Name, x.Request.Type, account)
	}
	// The Collectors page's playground makes no request, and may name no file.
	if strings.TrimSpace(r.KnownHostsFile) == "" && !x.RequestNotMade {
		return fmt.Errorf("collector %q request.known_hosts_file is required for request.type %s: the host's key is always verified, against the lines of this file (ssh-keyscan writes them)", x.Name, x.Request.Type)
	}
	if err := checkSSHCredentialKeys(x.Request.Type, r.Username, r.PrivateKeyFile, r.PassphraseFile, r.PasswordFile, r.Order, !x.RequestNotMade); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if err := checkSSHFileKey("request.known_hosts_file", r.KnownHostsFile); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	durations := map[string]*model.Duration{"keepalive_interval": r.KeepaliveInterval, "idle_timeout": r.IdleTimeout}
	for _, key := range model.InFileOrder([]string{"keepalive_interval", "idle_timeout"}, r.Order) {
		if value := durations[key]; value != nil && *value < 0 {
			return fmt.Errorf("collector %q request.%s must not be negative", x.Name, key)
		}
	}
	if r.KeepaliveInterval != nil && *r.KeepaliveInterval > 0 && time.Duration(*r.KeepaliveInterval) < sshMinKeepaliveInterval {
		return fmt.Errorf("collector %q request.keepalive_interval %s is under the least, %s; set 0 to send no keepalives", x.Name, time.Duration(*r.KeepaliveInterval), sshMinKeepaliveInterval)
	}
	if r.KeepaliveCountMax != nil && *r.KeepaliveCountMax < 1 {
		return fmt.Errorf("collector %q request.keepalive_count_max must be at least 1: how many keepalives in a row may go unanswered before the connection is closed", x.Name)
	}
	if r.MaxOpenConnections < 0 {
		return fmt.Errorf("collector %q request.max_open_connections must not be negative; 0, the default, sets no limit", x.Name)
	}
	return nil
}

// checkSSHCredentialKeys checks the account and credential keys against
// these rules:
//   - a private key, a password, or both;
//   - a passphrase only with a private key;
//   - no value of blanks only, which is neither a name nor an omitted key
//     ("" is an omitted key);
//   - no placeholder in any of them, since none is a template.
//
// An empty username is for the collector to require; a static target's
// empty username keeps the collector's. requestType names the type in the
// refusal. order is the request block's keys in file order, and a refusal
// names the first of them. required says a key or a password must be
// named, as every request that is made needs.
func checkSSHCredentialKeys(requestType, username, privateKeyFile, passphraseFile, passwordFile string, order []string, required bool) error {
	if strings.Contains(username, "{{") {
		return fmt.Errorf("request.username %q has a placeholder; the account is named as it is, so it takes none", username)
	}
	if err := checkSSHBlank("request.username", username); err != nil {
		return err
	}
	files := map[string]string{"private_key_file": privateKeyFile, "passphrase_file": passphraseFile, "password_file": passwordFile}
	inOrder := model.InFileOrder([]string{"private_key_file", "passphrase_file", "password_file"}, order)
	for _, key := range inOrder {
		if err := checkSSHBlank("request."+key, files[key]); err != nil {
			return err
		}
	}
	if strings.TrimSpace(passphraseFile) != "" && strings.TrimSpace(privateKeyFile) == "" {
		return errors.New("sets request.passphrase_file without request.private_key_file; the passphrase is the private key's")
	}
	if required && strings.TrimSpace(privateKeyFile) == "" && strings.TrimSpace(passwordFile) == "" {
		return fmt.Errorf("sets neither request.private_key_file nor request.password_file; an %s request authenticates with a private key, a password, or both (the key is tried first)", requestType)
	}
	for _, key := range inOrder {
		if err := checkSSHFileKey("request."+key, files[key]); err != nil {
			return err
		}
	}
	return nil
}

// checkSSHBlank refuses a key written with blanks alone: "" is the key left
// out, and blanks are no name of an account or a file.
func checkSSHBlank(key, value string) error {
	if value == "" || strings.TrimSpace(value) != "" {
		return nil
	}
	if key == "request.username" {
		return fmt.Errorf("%s is written with blanks alone; name the account, or leave the key out", key)
	}
	return fmt.Errorf("%s is written with blanks alone; name the file, or leave the key out", key)
}

// checkSSHFileKey refuses a placeholder in a key that names a file: like
// every credential file's, the path is read as it is written.
func checkSSHFileKey(key, value string) error {
	if strings.Contains(value, "{{") {
		return fmt.Errorf("%s %q has a placeholder; a credential file is named as it is, so it takes none", key, value)
	}
	return nil
}

// CheckTargetAccount checks the account and credential keys that a
// static target's request block sets for an sshfile or sshexec collector,
// c. The credential files go together: a target that sets any of
// private_key_file, passphrase_file and password_file replaces all three of
// the collector's, so it must name its own key or password.
func CheckTargetAccount(c *model.Collector, t *model.StaticTarget) error {
	r := &t.Request
	if r.PrivateKeyFile == "" && r.PassphraseFile == "" && r.PasswordFile == "" {
		if strings.Contains(r.Username, "{{") {
			return fmt.Errorf("request.username %q has a placeholder; the account is named as it is, so it takes none", r.Username)
		}
		return checkSSHBlank("request.username", r.Username)
	}
	if err := checkSSHCredentialKeys(c.Request.Type, r.Username, r.PrivateKeyFile, r.PassphraseFile, r.PasswordFile, r.Order, true); err != nil {
		return fmt.Errorf("%w; a target that sets a credential file replaces the collector's credential files with its own", err)
	}
	return nil
}

// Address is a target as an sshfile request reaches it: host is the
// name or address as the policy and known_hosts_file match it, and
// HostPort what is dialed.
type Address struct {
	Host     string
	HostPort string
}

// ParseTarget reads a target: host, host:port, [v6]:port, or any of these
// after ssh://. Nothing else may be included. The account comes from
// request.username, the file from request.root and request.path, and the
// command from request.command. requestType names the type in the refusal.
func ParseTarget(requestType, raw string) (Address, error) {
	raw = strings.TrimSpace(raw)
	rest := raw
	if scheme, after, found := strings.Cut(rest, "://"); found {
		if !strings.EqualFold(scheme, "ssh") {
			return Address{}, fmt.Errorf("target %q has the scheme %s://; an %s target is host, host:port or ssh://host:port", raw, scheme, requestType)
		}
		rest = after
	}
	rest = strings.TrimSuffix(rest, "/")
	if strings.ContainsAny(rest, "/?#@") {
		return Address{}, fmt.Errorf("target %q has a path, query or user in it; an %s target is only the host and its port: the account is request.username, and %s", raw, requestType, sshTargetElsewhere(requestType))
	}
	at, err := fetch.ParseHostPort(raw, rest, sshDefaultPort, sshDefaultPort, fmt.Sprintf("an %s target is host, host:port or ssh://host:port", requestType))
	if err != nil {
		return Address{}, err
	}
	return Address{Host: at.Host, HostPort: at.String()}, nil
}

// sshTargetElsewhere says where what a target of the type does not hold
// is written instead.
func sshTargetElsewhere(requestType string) string {
	if requestType == fetch.RequestTypeSSHExec {
		return "the command request.command"
	}
	return "the file request.root and request.path"
}

// TargetHint is what the Collectors page says of a target: the account is request.username, never part of it.
func TargetHint(*model.Collector) (string, string) {
	return "SSH host", "host or host:" + sshDefaultPort
}

// Display renders a target for logs and labels: as written, since an
// SSH target holds no credentials, when it is one at all.
func Display(requestType, target string) string {
	if _, err := ParseTarget(requestType, target); err != nil {
		return "<invalid target>"
	}
	return strings.TrimSpace(target)
}

// SchemaRule is what a collector's request requires, as the exporter does,
// of a type that connects over SSH: key, the type's own, username and
// known_hosts_file, the two written with something other than ""; a private
// key or a password, or both; and a passphrase only beside a private key.
func SchemaRule(key string) map[string]any {
	properties := map[string]any{}
	for _, written := range []string{"username", "known_hosts_file"} {
		properties[written] = fetch.SchemaWrittenKey(written)["properties"].(map[string]any)[written]
	}
	return map[string]any{
		"required":   []string{key, "username", "known_hosts_file"},
		"properties": properties,
		"anyOf":      []any{fetch.SchemaWrittenKey("private_key_file"), fetch.SchemaWrittenKey("password_file")},
		"if":         fetch.SchemaWrittenKey("passphrase_file"),
		"then":       fetch.SchemaWrittenKey("private_key_file"),
	}
}

// SettingsOf is how a scrape of c with overrides connects: the
// collector's account, credentials and connection settings, with a static
// target's account and credential files over them, and its policy.
func SettingsOf(c *model.Collector, overrides fetch.RequestOverrides) Settings {
	r := &c.Request
	s := Settings{
		Username:          strings.TrimSpace(r.Username),
		PrivateKeyFile:    r.PrivateKeyFile,
		passphraseFile:    r.PassphraseFile,
		PasswordFile:      r.PasswordFile,
		KnownHostsFile:    r.KnownHostsFile,
		KeepaliveInterval: defaultSSHKeepaliveInterval,
		KeepaliveCountMax: defaultSSHKeepaliveCountMax,
		IdleTimeout:       defaultSSHIdleTimeout,
		Policy:            fetch.PolicyOf(c),
	}
	if r.MaxOpenConnections > 0 {
		s.owner = c.Name
	}
	if r.KeepaliveInterval != nil {
		s.KeepaliveInterval = time.Duration(*r.KeepaliveInterval)
	}
	if r.KeepaliveCountMax != nil {
		s.KeepaliveCountMax = *r.KeepaliveCountMax
	}
	if r.IdleTimeout != nil {
		s.IdleTimeout = time.Duration(*r.IdleTimeout)
	}
	if name := strings.TrimSpace(overrides.Username); name != "" {
		s.Username = name
	}
	if overrides.PrivateKeyFile != "" || overrides.PassphraseFile != "" || overrides.PasswordFile != "" {
		s.PrivateKeyFile, s.passphraseFile, s.PasswordFile = overrides.PrivateKeyFile, overrides.PassphraseFile, overrides.PasswordFile
	}
	return s
}

// OnHost names the host in a failed read's error, unless the error
// names it already, as every error of making the connection does.
func OnHost(err error, hostPort string) error {
	if strings.Contains(err.Error(), hostPort) {
		return err
	}
	return fmt.Errorf("%w (on %s)", err, hostPort)
}

// CheckFiles reads, for --dry-run, the credential files and
// known_hosts_file of a collector, or the credential files of a static
// target that sets its own, the same way making a connection reads them.
// It reports: a missing or unreadable file, a key that is not a key or is
// encrypted without its passphrase, a passphrase that does not decrypt it,
// an empty password, and a known_hosts file with no lines or an invalid
// line. Loading the configuration reads none of them, since a file may be
// mounted after the exporter starts.
func CheckFiles(c *model.Collector, t *model.StaticTarget) []string {
	who := fmt.Sprintf("collector %q", c.Name)
	overrides := fetch.RequestOverrides{}
	if t != nil {
		r := &t.Request
		if r.PrivateKeyFile == "" && r.PassphraseFile == "" && r.PasswordFile == "" {
			return nil
		}
		who, overrides = fmt.Sprintf("target %q", t.Name), fetch.TargetOverrides(t)
	}
	s := SettingsOf(c, overrides)
	var problems []error
	if s.PrivateKeyFile != "" {
		if _, err := sshSigner(s.PrivateKeyFile, s.passphraseFile); err != nil {
			problems = append(problems, err)
		} else if s.passphraseFile != "" {
			if _, err := fetch.ReadCredentialFile(s.passphraseFile); err != nil {
				problems = append(problems, fmt.Errorf("reading request.passphrase_file: %w", err))
			}
		}
	}
	if s.PasswordFile != "" {
		if _, err := readSSHPassword(s.PasswordFile); err != nil {
			problems = append(problems, err)
		}
	}
	if t == nil {
		if _, err := ReadKnownHosts(s.KnownHostsFile); err != nil {
			problems = append(problems, err)
		}
	}
	warnings := make([]string, 0, len(problems))
	for _, err := range problems {
		warnings = append(warnings, fmt.Sprintf("%s: %v; a scrape would fail on it now (the file is read when a connection is made, so one put in place later is used then)", who, err))
	}
	return warnings
}
