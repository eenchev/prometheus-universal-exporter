package fetch

import (
	"crypto/tls"
	"fmt"
	"maps"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// What the amqp, nats and kafka request types share beyond nettypes.go:
// each logs in to a broker with the collector's account, over TLS as its tls
// block says, and shows what the broker said in a failure.

// BrokerTLSConfig is the tls block's configuration.
func BrokerTLSConfig(c *model.Collector) (*tls.Config, error) {
	cfg, err := TLSConfigOf(c.Request.TLS)
	if err != nil {
		return nil, fmt.Errorf("request.tls: %w", err)
	}
	return cfg, nil
}

// BrokerSyntax is how the targets of a type are written whose servers are
// spoken to in plaintext at one scheme, the type's own name, and over TLS at
// another.
type BrokerSyntax struct {
	Type string
	TLS  string
	// Ports gives each of the two its port, and "" the plaintext one's.
	Ports map[string]int
}

// Parse reads a target of c, whose Scheme is then Type or TLS. One written
// without a scheme is TLS when the collector has a tls block, as a block that
// said nothing of the connection would leave a password going in the clear,
// and one written with the plaintext scheme beside a block is refused.
func (s BrokerSyntax) Parse(c *model.Collector, target string) (NetAddress, error) {
	ports, bare := s.Ports, s.Type
	if c.Request.TLS != (model.TLSConfig{}) {
		bare = s.TLS
		ports = maps.Clone(ports)
		ports[""] = ports[bare]
	}
	a, err := ParseNetTarget(s.Type, target, ports, false)
	if err != nil {
		return a, err
	}
	if a.Scheme == "" {
		a.Scheme = bare
	}
	return a, RefusePlaintextBesideTLS(c, a, s.Type, s.TLS+"://")
}

// URL is the address as a request's url label has it: scheme://host:port.
func (a NetAddress) URL() string { return a.Scheme + "://" + a.HostPort }

// BrokerTarget gives a request type whose targets are written as S says its
// CheckTarget, Label and Display, as ParsedTarget does for one whose target
// the collector says nothing of.
type BrokerTarget[S interface{ Syntax() BrokerSyntax }] struct{}

// CheckTarget checks a collector's target.
func (BrokerTarget[S]) CheckTarget(c *model.Collector, target string, _ bool) error {
	var of S
	_, err := of.Syntax().Parse(c, target)
	return err
}

// Label is the url label of a request of target.
func (BrokerTarget[S]) Label(target string, c *model.Collector, _ RequestOverrides) (string, error) {
	var of S
	a, err := of.Syntax().Parse(c, target)
	if err != nil {
		return "", err
	}
	return a.URL(), nil
}

// Display renders a target for logs and labels.
func (BrokerTarget[S]) Display(target string) string {
	var of S
	syntax := of.Syntax()
	return NetDisplay(syntax.Type, target, syntax.Ports, false)
}

// CheckBrokerAccount holds a collector's tls block and account to the rules
// of the types that take them: a client certificate with both its files, a
// server_name that is a host's name, and an account that is whole, with no
// placeholder or control character in it.
func CheckBrokerAccount(x *model.Collector) error {
	r, t := &x.Request, x.Request.TLS
	switch {
	case (t.CertFile == "") != (t.KeyFile == ""):
		return fmt.Errorf("collector %q request.tls sets only one of cert_file and key_file; a client certificate needs both", x.Name)
	case (r.Username == "") != (strings.TrimSpace(r.PasswordFile) == "") && !x.RequestNotMade:
		return fmt.Errorf("collector %q sets only one of request.username and password_file; an account is the two together", x.Name)
	case HasPathParams(r.Username) || HasPathParams(r.PasswordFile):
		return fmt.Errorf("collector %q request.username or password_file has a placeholder; the account is used as it is written", x.Name)
	case strings.ContainsFunc(r.Username, func(c rune) bool { return c < 0x20 || c == 0x7f }):
		return fmt.Errorf("collector %q request.username holds a control character", x.Name)
	}
	if t.ServerName != "" {
		if _, err := CanonicalHost(t.ServerName); err != nil {
			return fmt.Errorf("collector %q request.tls.server_name %q: %w", x.Name, t.ServerName, err)
		}
	}
	return nil
}

// BrokerSaid is text a broker sent, as an error shows it: its control
// characters written as ?, what reads as a credential masked, and no longer
// than a failure's line.
func BrokerSaid(text string) string {
	text = WithoutControls(strings.ToValidUTF8(text, "?"))
	return model.CutTo(RedactText(text), 200, false)
}

// BrokerFileWarnings is the CheckFiles of these types: what --dry-run says of
// the files a collector reads at a scrape, its password and token files and
// those of its tls block. A static target has none of its own.
func BrokerFileWarnings(c *model.Collector, t *model.StaticTarget) []string {
	if t != nil {
		return nil
	}
	const later = "a scrape would fail on it now (the file is read at each scrape, so one put in place later is used then)"
	var warnings []string
	if _, err := NetPassword(c); err != nil {
		warnings = append(warnings, fmt.Sprintf("collector %q: %v; %s", c.Name, err, later))
	}
	if _, err := NetToken(c); err != nil {
		warnings = append(warnings, fmt.Sprintf("collector %q: %v; %s", c.Name, err, later))
	}
	if c.Request.TLS != (model.TLSConfig{}) {
		if _, err := BrokerTLSConfig(c); err != nil {
			warnings = append(warnings, fmt.Sprintf("collector %q: %v; %s", c.Name, err, later))
		}
	}
	return warnings
}
