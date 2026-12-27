package ldap

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/ber"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The ldap request type searches an LDAP directory and hands the transforms
// what its searches found as one JSON document. Any LDAPv3 server works:
// OpenLDAP, Active Directory, 389 Directory Server and others.
//
//	request:
//	  type: ldap
//	  bind_dn: cn=exporter,ou=services,dc=example,dc=org  # optional: anonymous without it
//	  password_file: /etc/exporter/ldap-pass               # with bind_dn
//	  starttls: required                                      # optional
//	  searches:
//	    - name: people
//	      base: ou=people,dc=example,dc=org
//	      filter: (objectClass=person)
//	      count_only: true
//
// The document is {"searches": {name: {"count": N, "references": R,
// "entries": [{"dn": ..., "attributes": {name: [value, ...]}}]}}}. A
// count_only search holds no entries, so its entries are left out.
//
// The probe's target is host, host:port, [v6]:port, or an ldap:// or
// ldaps:// URL of one. The port defaults to 389, or 636 for ldaps://.
//
//   - ldaps://, or a tls block on a target that does not use starttls, asks
//     for TLS from the start.
//   - starttls asks for StartTLS on a plaintext connection.
//   - ldap:// with a tls block but no starttls is refused, as redis:// with
//     one is.
//
// The exporter dials the target through the target policy, as every type
// that reaches a server does. It makes one connection for each scrape and
// closes it when the scrape is over, or, with request.keep_connection, keeps
// it, bound, for the scrapes after (fetch/keptconns.go).
//
// The password is read from password_file at every scrape, as every
// credential file is, and never shown: a debug report shows BIND dn ***.
//
// The type imports nothing outside the standard library. The client is the
// BER of ldapber.go, and the filters are parsed by ldapfilter.go.

// LDAPConfig is an ldap collector's own request keys. They give the DN a
// simple bind is made as (none for an anonymous bind) and the searches whose
// results the document holds. Whether TLS is begun with the StartTLS
// operation on a plaintext connection is request.starttls, of the common part
// (ldapStartsTLS).
type LDAPConfig struct {
	BindDN   string       `yaml:"bind_dn,omitempty"`
	Searches []LDAPSearch `yaml:"searches,omitempty"`
	// SASLExternal binds with SASL EXTERNAL: as the identity of the TLS
	// client certificate, with no DN or password sent.
	SASLExternal bool `yaml:"sasl_external,omitempty"`
}

// LDAPSearch is one entry of an ldap collector's request.searches. It gives
// the name its result is put under in the document, where it searches,
// which entries it matches and what it reads of them. Scope "" is sub and
// Filter "" is (objectClass=*). No Attributes asks for the entries' DNs
// alone. MaxEntries 0 is the default bound.
type LDAPSearch struct {
	Name       string   `yaml:"name"`
	Base       string   `yaml:"base,omitempty"`
	Scope      string   `yaml:"scope,omitempty"`
	Filter     string   `yaml:"filter,omitempty"`
	Attributes []string `yaml:"attributes,omitempty"`
	CountOnly  bool     `yaml:"count_only,omitempty"`
	MaxEntries int      `yaml:"max_entries,omitempty"`
}

// ldapSearchNamePattern is what request.searches[].name is written with: a
// name a jq path reaches as .searches.<name>.
const ldapSearchNamePattern = `^[A-Za-z_][A-Za-z0-9_]*$`

// ldapScopeNames are the values of request.searches[].scope.
var ldapScopeNames = []string{"base", "one", "sub"}

// ldapAttributePattern is the form of an entry of
// request.searches[].attributes: an attribute's name or OID, with options
// after ; as in cn;lang-de. It may also be * for every user attribute, or +
// for every operational one. The exporter and the schema both hold entries
// to it.
const ldapAttributePattern = `^(\*|\+|[A-Za-z][A-Za-z0-9-]*(;[A-Za-z0-9-]+)*|[0-9]+(\.[0-9]+)+(;[A-Za-z0-9-]+)*)$`

// ldapRequest is an ldap collector's own request keys: the zero LDAPConfig
// of a collector built in code whose request has not been validated, which
// sets them (ValidateRequest).
func ldapRequest(c *model.Collector) LDAPConfig {
	own, _ := c.Request.Own.(LDAPConfig)
	return own
}

// withLDAPTargetAccount is WithTargetAccount with a static target's own
// bind_dn, which comes only with its own password_file, in place of the
// collector's.
func withLDAPTargetAccount(c *model.Collector, o fetch.RequestOverrides) *model.Collector {
	x := fetch.WithTargetAccount(c, o)
	if o.BindDN == "" {
		return x
	}
	if x == c {
		copied := *c
		x = &copied
	}
	own := ldapRequest(x)
	own.BindDN = o.BindDN
	x.Request.Own = own
	return x
}

// The values of an ldap collector's request.starttls. Left out, it is never:
// whether a connection is encrypted is not left to what the server offers.
const (
	ldapStartTLSRequired = "required"
	ldapStartTLSNever    = "never"
)

// ldapStartsTLS says whether the collector begins TLS with the StartTLS
// operation on a plaintext connection.
func ldapStartsTLS(c *model.Collector) bool { return c.Request.StartTLS == ldapStartTLSRequired }

func init() {
	fetch.RegisterRequestType(ldapConns.Register(&fetch.RequestType{
		Name:              fetch.RequestTypeLDAP,
		Counters:          []fetch.TypeCounter{{Suffix: "searches_total", Help: "Searches this collector sent, each page of a paged search counted."}, {Suffix: "entries_total", Help: "Entries those searches returned."}, {Suffix: "result_errors_total", Help: "Operations of this collector, binds, StartTLS and searches, that the server answered with a result code other than success."}},
		Fields:            []string{"retry", "password_file", "tls", "starttls", "allowed_targets", "denied_targets", "keep_connection", "idle_timeout", "connections"},
		Config:            LDAPConfig{},
		KeyRules:          ldapKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "bind_dn", "password_file", "tls", "connections"},
		Requester:         ldapRequester{},
		JSONAnswer:        true,
		// ldap is said letter by letter.
		Article:    "an",
		TargetHint: func(*model.Collector) (string, string) { return "LDAP server", "host, host:port or ldaps://host:port" },
		AnswerHint: "Paste the entries found as the JSON document the exporter makes of them, as the Response of a run shows it",
		Templates:  ldapTemplates,
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, "the base or filter of its request.searches or its label values")
		},
		SchemaRule:         ldapSchemaRule,
		CheckTargetRequest: checkLDAPTargetRequest,
		Stage:              "ldap",
		CheckFiles:         checkLDAPFiles,
		Families:           []string{"http_exporter_ldap_connections", "http_exporter_ldap_connects_total", "http_exporter_ldap_limit_waits_total", "http_exporter_ldap_limit_failures_total"},
	}))
	fetch.TemplateEscapers["ldap_dn"] = func(where, name, value string) (string, error) {
		written, err := ldapEscapeDNValue(value)
		if err != nil {
			return "", fmt.Errorf("%s: the value of %s: %w", where, name, err)
		}
		return written, nil
	}
	fetch.TemplateEscapers["ldap_filter"] = func(_, _, value string) (string, error) { return ldapEscapeFilterValue(value), nil }
}

// ldapRequester is the ldap request type's Requester.
type ldapRequester struct{}

// Validate checks an ldap collector's request and fills in its defaults.
func (ldapRequester) Validate(c *model.Collector) error {
	return validateLDAPRequest(c)
}

// Fetch performs one request of an ldap collector.
func (ldapRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	return fetchLDAP(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks an ldap collector's target.
func (ldapRequester) CheckTarget(c *model.Collector, target string, static bool) error {
	return checkLDAPTarget(c, target, static)
}

// Label is the url label of an ldap request.
func (ldapRequester) Label(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	return ldapLabel(target, c, overrides)
}

// Method is the http_method label of an ldap request.
func (ldapRequester) Method(*model.Collector, fetch.RequestOverrides) string { return ldapMethod }

// Display renders an ldap target for logs and labels.
func (ldapRequester) Display(target string) string {
	return ldapDisplay(target)
}

// The ports of a target that names none.
const (
	ldapDefaultPort  = "389"
	ldapsDefaultPort = "636"
)

// ldapTimeout bounds a scrape with no deadline of its own.
const ldapTimeout = 30 * time.Second

// ldapMethod is the http_method label of a scrape.
const ldapMethod = "SEARCH"

// DefaultLDAPMaxEntries is how many entries a search that is not count_only
// may match when its max_entries is left out; one more fails the scrape.
const DefaultLDAPMaxEntries = 1000

// ldapPageSize is how many entries a page of a search asks for. Active
// Directory answers at most 1000 a page whatever is asked; 500 keeps each
// message of a page small besides.
const ldapPageSize = 500

// ldapDefaultFilter is the filter of a search that sets none: every entry.
const ldapDefaultFilter = "(objectClass=*)"

// ldapStartTLSOID is the StartTLS extended operation's (RFC 4511 § 4.14).
const ldapStartTLSOID = "1.3.6.1.4.1.1466.20037"

var ldapSearchName = regexp.MustCompile(ldapSearchNamePattern)

// ldapScopes are the scopes' values in a SearchRequest, by name.
var ldapScopes = map[string]int64{"base": 0, "one": 1, "sub": 2}

func validateLDAPRequest(x *model.Collector) error {
	r := &x.Request
	own := ldapRequest(x)
	if s := r.StartTLS; s != "" && s != ldapStartTLSRequired && s != ldapStartTLSNever {
		return fmt.Errorf("collector %q request.starttls %q is not required or never", x.Name, s)
	}
	t := r.TLS
	if (t.CertFile == "") != (t.KeyFile == "") {
		return fmt.Errorf("collector %q request.tls sets only one of cert_file and key_file; a client certificate needs both", x.Name)
	}
	if t.ServerName != "" {
		if _, err := fetch.CanonicalHost(t.ServerName); err != nil {
			return fmt.Errorf("collector %q request.tls.server_name %q: %w", x.Name, t.ServerName, err)
		}
	}
	if own.BindDN != "" {
		if fetch.HasPathParams(own.BindDN) {
			return fmt.Errorf("collector %q request.bind_dn %q has a placeholder; the account is used as it is written", x.Name, own.BindDN)
		}
		if strings.TrimSpace(own.BindDN) == "" {
			return fmt.Errorf("collector %q request.bind_dn is blanks alone; name the account's DN, or take the key out for an anonymous bind", x.Name)
		}
		if err := checkLDAPDN(own.BindDN); err != nil {
			return fmt.Errorf("collector %q request.bind_dn %q is not a DN: %w", x.Name, own.BindDN, err)
		}
		// The Collectors page's playground makes no request, and may name no
		// file.
		if r.PasswordFile == "" && !x.RequestNotMade {
			return fmt.Errorf("collector %q sets request.bind_dn without request.password_file; a simple bind with a DN and no password is an unauthenticated bind, which a server takes without checking anything, so name the file of the account's password", x.Name)
		}
	}
	if r.PasswordFile != "" {
		if strings.TrimSpace(r.PasswordFile) == "" {
			return fmt.Errorf("collector %q request.password_file is blanks alone; name the file of the password, or take the key out", x.Name)
		}
		if own.BindDN == "" {
			return fmt.Errorf("collector %q sets request.password_file without request.bind_dn; a password is sent with the DN of its account, so name it in bind_dn", x.Name)
		}
	}
	if own.SASLExternal {
		switch {
		case own.BindDN != "" || r.PasswordFile != "":
			return fmt.Errorf("collector %q sets request.sasl_external beside request.bind_dn or request.password_file; a SASL EXTERNAL bind is as the TLS client certificate's identity, and sends neither", x.Name)
		case t.CertFile == "" && !x.RequestNotMade:
			return fmt.Errorf("collector %q sets request.sasl_external without request.tls.cert_file and key_file; a SASL EXTERNAL bind is as the client certificate presented over TLS, so name it", x.Name)
		}
	}
	if err := fetch.CheckKeepConnection(x); err != nil {
		return err
	}
	if len(own.Searches) == 0 {
		return fmt.Errorf("collector %q has no request.searches; name at least one search, such as {name: people, base: \"ou=people,dc=example,dc=org\", filter: \"(objectClass=person)\"}", x.Name)
	}
	// The entries are written in place, in the list Own holds.
	names := map[string]bool{}
	for i := range own.Searches {
		if err := checkLDAPSearch(&own.Searches[i], i, names); err != nil {
			return fmt.Errorf("collector %q %w", x.Name, err)
		}
	}
	return nil
}

// checkLDAPSearch checks an entry of request.searches.
func checkLDAPSearch(s *LDAPSearch, i int, names map[string]bool) error {
	where := fmt.Sprintf("request.searches[%d]", i)
	if !ldapSearchName.MatchString(s.Name) {
		return fmt.Errorf("%s.name %q is not a name the document can hold the result under; write letters, digits and _, starting with a letter or _, as .searches.%s reaches it", where, s.Name, "people")
	}
	if names[s.Name] {
		return fmt.Errorf("request.searches names %s twice; each search's result is put under its own name", s.Name)
	}
	names[s.Name] = true
	marked, err := ldapMarked(fetch.TemplateField{Where: where + ".base", Text: s.Base, Kind: "ldap_dn"})
	if err != nil {
		return err
	}
	if err := checkLDAPDN(marked); err != nil {
		return fmt.Errorf("%s.base %q is not a DN: %w", where, s.Base, err)
	}
	if fetch.HasPathParams(s.Scope) {
		return fmt.Errorf("%s.scope %q has a placeholder; a placeholder may stand in base and filter alone", where, s.Scope)
	}
	if _, ok := ldapScopes[s.Scope]; !ok && s.Scope != "" {
		return fmt.Errorf("%s.scope %q is not base, one or sub", where, s.Scope)
	}
	filter := s.Filter
	if filter != "" {
		if filter, err = ldapMarked(fetch.TemplateField{Where: where + ".filter", Text: s.Filter, Kind: "ldap_filter"}); err != nil {
			return err
		}
		if _, err := parseLDAPFilter(filter); err != nil {
			return fmt.Errorf("%s.filter: %w", where, err)
		}
	}
	seen := map[string]bool{}
	for j, attribute := range s.Attributes {
		switch {
		case fetch.HasPathParams(attribute):
			return fmt.Errorf("%s.attributes[%d] %q has a placeholder; a placeholder may stand in base and filter alone", where, j, attribute)
		case !ldapAttributeName.MatchString(attribute):
			return fmt.Errorf("%s.attributes[%d] %q is not an attribute's name or OID, * or +", where, j, attribute)
		case seen[strings.ToLower(attribute)]:
			return fmt.Errorf("%s.attributes names %s twice", where, attribute)
		}
		seen[strings.ToLower(attribute)] = true
	}
	switch {
	case s.CountOnly && len(s.Attributes) > 0:
		return fmt.Errorf("%s (%s) sets count_only and attributes; a search that only counts its entries reads none of their attributes, so take attributes out", where, s.Name)
	case s.CountOnly && s.MaxEntries != 0:
		return fmt.Errorf("%s (%s) sets count_only and max_entries; a search that only counts holds no entry, and max_entries bounds the entries held, so take max_entries out", where, s.Name)
	case s.MaxEntries < 0:
		return fmt.Errorf("%s.max_entries must not be negative; leave it out for %d", where, DefaultLDAPMaxEntries)
	}
	return nil
}

// ldapSecurity is how a scrape's connection is secured.
type ldapSecurity int

const (
	ldapPlain ldapSecurity = iota
	ldapImplicitTLS
	ldapStartTLS
)

// ldapAddress is a target as a scrape reaches it: host as the policy
// matches it and TLS verifies it, the port, and the scheme it was written
// with, "" for none.
type ldapAddress struct {
	host, port, scheme string
}

// parseLDAPTarget reads a target: host, host:port, [v6]:port, or an ldap://
// or ldaps:// URL of one. Nothing else may come with it: the base is each
// search's, the account the collector's.
func parseLDAPTarget(raw string) (ldapAddress, error) {
	var a ldapAddress
	target := strings.TrimSpace(raw)
	if scheme, rest, found := strings.Cut(target, "://"); found {
		a.scheme, target = strings.ToLower(scheme), rest
		if a.scheme != "ldap" && a.scheme != "ldaps" {
			return a, fmt.Errorf("target %q has the scheme %s://; an ldap target is host, host:port, ldap://host:port or ldaps://host:port", raw, scheme)
		}
	}
	target = strings.TrimSuffix(target, "/")
	if strings.ContainsAny(target, "/?#@") {
		return a, fmt.Errorf("target %q has a path, query or user in it; an ldap target is only the host and its port, the base is each search's and the account request.bind_dn", raw)
	}
	at, err := fetch.ParseHostPort(raw, target, "", ldapDefaultPort, "an ldap target is host or host:port")
	if err != nil {
		return a, err
	}
	a.host, a.port = at.Host, at.Port
	return a, nil
}

// security says how a scrape of a is secured. ldaps://, or a tls block on a
// target that does not use starttls, is TLS from the start. An empty block
// counts as much as one with keys (model.TLSConfig.Set), so tls: {} never
// sends the bind's password in plaintext. starttls is StartTLS on ldap://
// or a bare host. ldap:// with a tls block and no starttls contradict each
// other, and so do ldaps:// and starttls.
func (a ldapAddress) security(c *model.Collector) (ldapSecurity, error) {
	configured := c.Request.TLS != model.TLSConfig{}
	switch {
	case a.scheme == "ldaps" && ldapStartsTLS(c):
		return 0, errors.New("target asks for TLS from the start with ldaps://, but the collector sets request.starttls, which begins TLS on a plaintext connection; use ldap:// or a bare host:port with starttls")
	case a.scheme == "ldaps":
		return ldapImplicitTLS, nil
	case ldapStartsTLS(c):
		return ldapStartTLS, nil
	case a.scheme == "ldap" && configured:
		return 0, errors.New("target asks for plaintext with ldap://, but the collector sets request.tls; use ldaps://, a bare host:port, or set request.starttls for StartTLS")
	case configured:
		return ldapImplicitTLS, nil
	}
	return ldapPlain, nil
}

// hostPort is what a scrape of a dials, port 636 for TLS from the start
// and 389 otherwise when the target names none.
func (a ldapAddress) hostPort(security ldapSecurity) string {
	port := a.port
	if port == "" {
		port = ldapDefaultPort
		if security == ldapImplicitTLS {
			port = ldapsDefaultPort
		}
	}
	return net.JoinHostPort(a.host, port)
}

// url is the url label of a scrape: ldap://host:port, or ldaps:// for TLS
// from the start. StartTLS keeps ldap://, the port being LDAP's own.
func (a ldapAddress) url(security ldapSecurity) string {
	scheme := "ldap"
	if security == ldapImplicitTLS {
		scheme = "ldaps"
	}
	return scheme + "://" + a.hostPort(security)
}

// checkLDAPTargetRequest checks a static target's own account and tls
// block, which replace its collector's for that target (WithTargetAccount).
// They are checked as the collector's are. A bind_dn needs the target's own
// password_file: a DN without a password is an unauthenticated bind, and
// the collector's password is not another account's. A password_file alone
// is allowed only for a collector with a bind_dn, since the password is sent
// with the DN of its account. No value of them takes a placeholder: a
// target's own values are used as written. An ldap:// target, which asks for
// plaintext, with a tls block of its own and no starttls contradicts
// itself, as with the collector's.
func checkLDAPTargetRequest(c *model.Collector, t *model.StaticTarget) error {
	r := &t.Request
	for _, key := range []struct{ name, value string }{{"request.bind_dn", r.BindDN}, {"request.password_file", r.PasswordFile}} {
		if strings.Contains(key.value, "{{") {
			return fmt.Errorf("%s %q has a placeholder; a static target's account and credential files are used as they are written, with no probe to fill one, so write the value out", key.name, key.value)
		}
	}
	if r.BindDN != "" {
		if strings.TrimSpace(r.BindDN) == "" {
			return errors.New("request.bind_dn is blanks alone; name the account's DN, or take the key out")
		}
		if err := checkLDAPDN(r.BindDN); err != nil {
			return fmt.Errorf("request.bind_dn %q is not a DN: %w", r.BindDN, err)
		}
		if r.PasswordFile == "" {
			return errors.New("sets request.bind_dn without request.password_file; a simple bind with a DN and no password is an unauthenticated bind, which a server takes without checking anything, so name the file of the account's password beside it")
		}
	}
	if r.PasswordFile != "" {
		if strings.TrimSpace(r.PasswordFile) == "" {
			return errors.New("request.password_file is blanks alone; name the file of the password, or take the key out")
		}
		if r.BindDN == "" && ldapRequest(c).BindDN == "" {
			return fmt.Errorf("sets request.password_file without request.bind_dn, and collector %q binds anonymously; a password is sent with the DN of its account, so name it in bind_dn beside it", c.Name)
		}
	}
	if ldapRequest(c).SASLExternal {
		// The collector binds as its client certificate: a target's own
		// account would not be used, and a tls block of its own, which
		// replaces the collector's whole, must present a certificate.
		switch {
		case r.BindDN != "" || r.PasswordFile != "":
			return fmt.Errorf("sets request.bind_dn or request.password_file of its own, but collector %q binds with request.sasl_external, as its client certificate; give the target a tls block with its own cert_file and key_file instead", c.Name)
		case r.TLS != nil && r.TLS.CertFile == "":
			return fmt.Errorf("sets request.tls of its own without cert_file and key_file, which replaces collector %q's, whose request.sasl_external binds as the client certificate; name the target's certificate in it", c.Name)
		}
	}
	if err := fetch.CheckTargetTLS(t); err != nil {
		return err
	}
	if a, err := parseLDAPTarget(t.Target); err == nil && a.scheme == "ldap" && r.TLS != nil && !ldapStartsTLS(c) {
		return errors.New("target asks for plaintext with ldap://, but sets request.tls of its own; use ldaps://, a bare host:port, or set the collector's request.starttls for StartTLS")
	}
	return nil
}

func checkLDAPTarget(c *model.Collector, target string, _ bool) error {
	a, err := parseLDAPTarget(target)
	if err != nil {
		return err
	}
	_, err = a.security(c)
	return err
}

func ldapLabel(target string, c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	c = withLDAPTargetAccount(c, overrides)
	a, err := parseLDAPTarget(target)
	if err != nil {
		return "", err
	}
	security, err := a.security(c)
	if err != nil {
		return "", err
	}
	return a.url(security), nil
}

// ldapDisplay renders a target for logs and labels: as written, since it
// holds no credentials, when it is one at all.
func ldapDisplay(target string) string {
	if _, err := parseLDAPTarget(target); err != nil {
		return "<invalid target>"
	}
	return strings.TrimSpace(target)
}

// ldapSearchResult is a search's result as the document holds it. Entries
// is nil for a count_only search, which leaves it out.
type ldapSearchResult struct {
	Count      int          `json:"count"`
	References int          `json:"references"`
	Entries    *[]ldapEntry `json:"entries,omitempty"`
}

// ldapDocument is a scrape as the transforms read it.
type ldapDocument struct {
	Searches map[string]*ldapSearchResult `json:"searches"`
}

// ldapCall is a search of a scrape, its placeholders filled and its filter
// encoded.
type ldapCall struct {
	search *LDAPSearch
	base   string
	filter string
	ber    []byte
}

// ldapCalls is what a scrape of c searches. Each base and filter is filled
// from the probe's parameters, and the filter is parsed again. A value
// escaped as it is (ldapEscapeFilterValue) cannot change the filter's
// structure, which the load checked. The parse is what encodes it.
func ldapCalls(c *model.Collector, params map[string]string) ([]ldapCall, error) {
	searches := ldapRequest(c).Searches
	calls := make([]ldapCall, 0, len(searches))
	for i := range searches {
		s := &searches[i]
		where := fmt.Sprintf("request.searches[%d]", i)
		base, err := fetch.TemplateField{Where: where + ".base", Text: s.Base, Kind: "ldap_dn"}.Render(params)
		if err != nil {
			return nil, err
		}
		filter := ldapDefaultFilter
		if s.Filter != "" {
			if filter, err = (fetch.TemplateField{Where: where + ".filter", Text: s.Filter, Kind: "ldap_filter"}).Render(params); err != nil {
				return nil, err
			}
		}
		encoded, err := parseFilledLDAPFilter(filter)
		if err != nil {
			return nil, fmt.Errorf("%s.filter: %w", where, err)
		}
		calls = append(calls, ldapCall{search: s, base: base, filter: filter, ber: encoded})
	}
	return calls, nil
}

// fetchLDAP makes a scrape's connection, secures it, binds, and answers the
// document of the searches.
func fetchLDAP(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	// A static target's own account and tls block, in place of the
	// collector's.
	c = withLDAPTargetAccount(c, overrides)
	address, err := parseLDAPTarget(target)
	if err != nil {
		return nil, err
	}
	security, err := address.security(c)
	if err != nil {
		return nil, err
	}
	calls, err := ldapCalls(c, overrides.Params)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, ldapTimeout)
	defer cancel()
	var password string
	if c.Request.PasswordFile != "" {
		if password, err = fetch.ReadCredentialFile(c.Request.PasswordFile); err != nil {
			return nil, fmt.Errorf("reading request.password_file: %w", err)
		}
		if password == "" {
			return nil, fmt.Errorf("request.password_file %s is empty; a simple bind with a DN and an empty password is an unauthenticated bind, which a server takes without checking anything, so it is never sent", c.Request.PasswordFile)
		}
	}
	hostPort := address.hostPort(security)
	// The host's name now; the address the connection is made to when it
	// is made, as an http request's connections are checked.
	if ctx, err = fetch.NetGuard(ctx, c, "ldap", hostPort); err != nil {
		return nil, err
	}
	label := address.url(security)
	deadline, _ := ctx.Deadline()
	var doc ldapDocument
	key := ldapConns.Key(c, fetch.NetAddress{Scheme: label, Host: address.host, HostPort: hostPort})
	err = ldapConns.Use(ctx, key, fetch.KeptLogin(c, password), func(ctx context.Context) (*ldapConn, *fetch.Kept, error) {
		session, err := ldapConnect(ctx, c, address, security, password)
		if err != nil {
			return nil, nil, err
		}
		return session, &fetch.Kept{Net: session.net, Goodbye: func(context.Context) { session.unbind() }}, nil
	}, func(session *ldapConn, reused bool) error {
		if reused {
			session.limit, session.read = fetch.ResponseLimit(c), 0
		}
		doc = ldapDocument{Searches: map[string]*ldapSearchResult{}}
		for _, call := range calls {
			result, err := ldapSearch(ctx, session, label, call, deadline)
			if err != nil {
				return err
			}
			doc.Searches[call.search.Name] = result
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	// The document is held to the limit the messages were: JSON writes a
	// control character as six bytes, \u0001, and a quote or backslash as
	// two, so messages within the limit can make a document past it.
	if limit := fetch.ResponseLimit(c); int64(len(body)) > limit {
		return nil, model.MarkError(model.Errorf("the document of the searches is %d bytes as JSON, larger than the response limit of %d bytes, the values' control characters, quotes and backslashes taking more as JSON escapes them; raise limits.max_response_bytes, or narrow the searches", len(body), model.Size(limit)), model.ErrLimitExceeded)
	}
	return fetch.JSONBody(body, target, c, start), nil
}

// ldapOwn is what of a collector's own keys its connection is made with.
type ldapOwn struct {
	bindDN             string
	startTLS, external bool
}

// ldapConns are the connections kept between scrapes.
var ldapConns = fetch.NewKeptConns[*ldapConn](fetch.RequestTypeLDAP, func(c *model.Collector) any {
	own := ldapRequest(c)
	return ldapOwn{own.BindDN, ldapStartsTLS(c), own.SASLExternal}
}).WithAccount(withLDAPTargetAccount)

// ldapConnect makes a connection, secures it and binds.
func ldapConnect(ctx context.Context, c *model.Collector, address ldapAddress, security ldapSecurity, password string) (*ldapConn, error) {
	var cfg *tls.Config
	if security != ldapPlain {
		var err error
		if cfg, err = fetch.TLSConfigOf(c.Request.TLS); err != nil {
			return nil, fmt.Errorf("request.tls: %w", err)
		}
		if cfg.ServerName == "" {
			cfg.ServerName = address.host
		}
	}
	hostPort := address.hostPort(security)
	label := address.url(security)
	connecting := time.Now()
	timedCtx, timing := fetch.WithConnTiming(ctx)
	dialer := &net.Dialer{}
	// Connecting, and the TLS handshake made at once, are retried under
	// request.retry (fetch.ConnectRetried).
	conn, err := fetch.ConnectRetried(timedCtx, func(attempt context.Context) (net.Conn, error) {
		dialed, err := fetch.PolicyDialer(fetch.SocketDial(dialer.DialContext))(attempt, "tcp", hostPort)
		if err != nil {
			if !errors.Is(err, fetch.ErrTargetRefused) {
				err = fetch.NetFailure(attempt, fmt.Errorf("connecting to %s: %w", hostPort, err))
			}
			return nil, err
		}
		if security != ldapImplicitTLS {
			return dialed, nil
		}
		tlsConn := tls.Client(dialed, cfg)
		if err := timing.Handshake("tls", func() error { return tlsConn.HandshakeContext(attempt) }); err != nil {
			_ = dialed.Close()
			return nil, fetch.NetFailure(attempt, fmt.Errorf("TLS handshake with %s: %w", hostPort, err))
		}
		return tlsConn, nil
	})
	if err != nil {
		// The operation the connection was for, STARTTLS or BIND, failed:
		// the report shows it, and the time spent connecting.
		method, header := ldapFirstOperation(c, security)
		fetch.TraceUnsent(ctx, method, label, header, connecting, "error: "+err.Error(), nil, 0)
		return nil, err
	}
	// Every read and write ends at the scrape's deadline, or as soon as it
	// is cancelled.
	stop := fetch.BindDeadline(ctx, conn)
	// The connection's phases are the first operation's, sent on it next:
	// STARTTLS, whose handshake is added to them, or BIND.
	fetch.TraceNextPhases(ctx, timing.Phases())
	session := newLDAPConn(conn, fetch.ResponseLimit(c))
	session.net.Stop = stop
	if err := ldapBegin(ctx, session, c, label, hostPort, security, cfg, password); err != nil {
		session.net.End()
		return nil, err
	}
	return session, nil
}

// ldapBegin asks for StartTLS where the collector does, and binds.
func ldapBegin(ctx context.Context, session *ldapConn, c *model.Collector, label, hostPort string, security ldapSecurity, cfg *tls.Config, password string) error {
	if security == ldapStartTLS {
		if err := ldapStartTLSOn(ctx, session, label, cfg, hostPort); err != nil {
			return err
		}
	}
	if ldapRequest(c).SASLExternal {
		return ldapExternalBind(ctx, session, label)
	}
	return ldapBind(ctx, session, label, ldapRequest(c).BindDN, password)
}

// ldapSucceeded asks for the operation op, whose answer is a response, and
// fails unless its result is success. It tells the result code to the trace.
func ldapSucceeded(ctx context.Context, session *ldapConn, op []byte, response byte) error {
	result, err := ldapOperation(session, op, response)
	if err != nil {
		return err
	}
	fetch.TraceFacts(ctx, fetch.IntFact("ldap.result_code", int(result.code)))
	if result.code != 0 {
		fetch.CountType(ctx, "result_errors_total", "", 1)
		return result.err()
	}
	return nil
}

// ldapStartTLSOn sends StartTLS and, once the server agrees, makes the TLS
// handshake on the connection.
func ldapStartTLSOn(ctx context.Context, session *ldapConn, label string, cfg *tls.Config, hostPort string) error {
	fetch.TraceRequest(ctx, "STARTTLS", label, http.Header{"Ldap-Operation": {"STARTTLS"}}, "", false)
	if err := ldapSucceeded(ctx, session, ber.Element(ldapExtendedRequest, berString(ldapExtendedName, ldapStartTLSOID)), ldapExtendedResponse); err != nil {
		err = fetch.NetFailure(ctx, fmt.Errorf("STARTTLS: %w", err))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return err
	}
	tlsConn := tls.Client(session.net.Conn, cfg)
	began := time.Now()
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		err = fetch.NetFailure(ctx, fmt.Errorf("STARTTLS: TLS handshake with %s: %w", hostPort, err))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return err
	}
	if fetch.Tracing(ctx) {
		fetch.TraceAddPhases(ctx, []fetch.TracedPhase{{Name: "connection.tls", Start: began, End: time.Now()}})
	}
	if err := session.startTLS(tlsConn); err != nil {
		err = fmt.Errorf("STARTTLS: %w", err)
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return err
	}
	fetch.TraceOutcome(ctx, "success, "+tls.VersionName(tlsConn.ConnectionState().Version))
	return nil
}

// ldapShownExternal is a SASL EXTERNAL bind as a debug report shows it.
const ldapShownExternal = "BIND SASL EXTERNAL"

// ldapFirstOperation is the operation sent first on a connection, and its
// Ldap-Operation header as a debug report shows it: STARTTLS, or the bind.
func ldapFirstOperation(c *model.Collector, security ldapSecurity) (string, http.Header) {
	shown := ldapShownBind(ldapRequest(c).BindDN)
	switch {
	case security == ldapStartTLS:
		return "STARTTLS", http.Header{"Ldap-Operation": {"STARTTLS"}}
	case ldapRequest(c).SASLExternal:
		shown = ldapShownExternal
	}
	return "BIND", http.Header{"Ldap-Operation": {shown}}
}

// ldapShownBind is a bind as a debug report and a failure show it: its DN,
// or anonymous, and its password as ***.
func ldapShownBind(dn string) string {
	if dn == "" {
		return "BIND anonymous"
	}
	return "BIND " + ldapShown(dn) + " ***"
}

// ldapBind makes a simple bind, as dn with password, or anonymous with
// neither, which also says the client speaks LDAPv3.
func ldapBind(ctx context.Context, session *ldapConn, label, dn, password string) error {
	shown := ldapShownBind(dn)
	fetch.TraceRequest(ctx, "BIND", label, http.Header{"Ldap-Operation": {shown}}, "", false)
	op := ber.Element(ldapBindRequest, ber.Int(berInteger, 3), berString(berOctetString, dn), berString(ldapSimpleAuth, password))
	if err := ldapSucceeded(ctx, session, op, ldapBindResponse); err != nil {
		// The bind's DN is the operator's account, which a probe's caller is
		// not told: the bind is shown to it as a value withheld.
		bind := model.ShownAs(shown, shown)
		if dn != "" {
			bind = bind.ForCaller("BIND " + model.WithheldMark + " ***")
		} else {
			bind = bind.ForCaller(shown)
		}
		err = fetch.NetFailure(ctx, model.Errorf("%s: %w", bind, err))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return err
	}
	fetch.TraceOutcome(ctx, "success")
	return nil
}

// ldapExternalBind binds with SASL EXTERNAL (RFC 4422 appendix A): the
// identity is the one TLS established, the client certificate's, and no
// authorization identity is asked for.
func ldapExternalBind(ctx context.Context, session *ldapConn, label string) error {
	const shown = ldapShownExternal
	fetch.TraceRequest(ctx, "BIND", label, http.Header{"Ldap-Operation": {shown}}, "", false)
	op := ber.Element(ldapBindRequest, ber.Int(berInteger, 3), berString(berOctetString, ""), ber.Element(ldapSASLAuth, berString(berOctetString, "EXTERNAL")))
	if err := ldapSucceeded(ctx, session, op, ldapBindResponse); err != nil {
		err = fetch.NetFailure(ctx, fmt.Errorf("%s: %w", shown, err))
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return err
	}
	fetch.TraceOutcome(ctx, "success")
	return nil
}

// ldapOperation sends an operation and reads the one response it has, of
// the tag given.
func ldapOperation(session *ldapConn, op []byte, response byte) (*ldapResult, error) {
	id, err := session.send(op)
	if err != nil {
		return nil, err
	}
	m, err := session.await(id)
	if err != nil {
		return nil, err
	}
	if m.op != response {
		return nil, fmt.Errorf("%w: the response's operation has the tag 0x%02x, not 0x%02x", errLDAPProtocol, m.op, response)
	}
	return decodeLDAPResult(m.content)
}

// ldapShownSearch is a search as a debug report and a failure show it.
func ldapShownSearch(call ldapCall) string {
	attributes := "1.1"
	if len(call.search.Attributes) > 0 {
		attributes = strings.Join(call.search.Attributes, ",")
	}
	return fmt.Sprintf("SEARCH %s base=%q scope=%s filter=%s attributes=%s", call.search.Name, ldapShown(call.base), ldapScopeOf(call.search), ldapShown(call.filter), attributes)
}

func ldapScopeOf(s *LDAPSearch) string {
	if s.Scope == "" {
		return "sub"
	}
	return s.Scope
}

// ldapSearch runs a search, a page at a time, and answers its result.
func ldapSearch(ctx context.Context, session *ldapConn, label string, call ldapCall, deadline time.Time) (*ldapSearchResult, error) {
	s := call.search
	shown := ldapShownSearch(call)
	attributes := s.Attributes
	if len(attributes) == 0 {
		// No attribute: the entries' DNs alone (RFC 4511 § 4.5.1.8).
		attributes = []string{"1.1"}
	}
	encoded := make([][]byte, len(attributes))
	for i, a := range attributes {
		encoded[i] = berString(berOctetString, a)
	}
	maxEntries := s.MaxEntries
	if maxEntries == 0 {
		maxEntries = DefaultLDAPMaxEntries
	}
	result := &ldapSearchResult{}
	var entries []ldapEntry
	cookie := ""
	for page := 1; ; page++ {
		pageCtx := context.WithValue(ctx, fetch.PageKey{}, page)
		fetch.TraceRequest(pageCtx, "SEARCH", label, http.Header{"Ldap-Operation": {shown}}, "", false)
		// The server is told how long is left, so it gives up when the
		// scrape does.
		timeLimit := int64(math.Ceil(time.Until(deadline).Seconds()))
		op := ber.Element(ldapSearchRequest,
			berString(berOctetString, call.base),
			ber.Int(berEnumerated, ldapScopes[ldapScopeOf(s)]),
			ber.Int(berEnumerated, 0), // neverDerefAliases
			ber.Int(berInteger, 0),    // no size limit: max_entries is the exporter's to keep
			ber.Int(berInteger, max(timeLimit, 1)),
			berBool(false),
			call.ber,
			ber.Element(berSequence, encoded...),
		)
		before := result.Count
		var err error
		fetch.CountType(ctx, "searches_total", "", 1)
		cookie, err = ldapSearchPage(session, op, cookie, s, result, &entries, maxEntries)
		if err != nil {
			// A page the server answered with a result code tells it; one
			// that got no answer has none.
			if failed := (*ldapResultError)(nil); errors.As(err, &failed) {
				fetch.TraceFacts(pageCtx, fetch.IntFact("ldap.result_code", int(failed.code)))
				fetch.CountType(ctx, "result_errors_total", "", 1)
			}
			err = fetch.NetFailure(ctx, fmt.Errorf("%s: %w", shown, err))
			fetch.TraceFailedOutcome(pageCtx, "error: "+err.Error())
			return nil, err
		}
		fetch.TraceFacts(pageCtx, fetch.IntFact("ldap.result_code", 0), fetch.IntFact("ldap.search.entries", result.Count-before))
		fetch.CountType(ctx, "entries_total", "", uint64(max(result.Count-before, 0)))
		outcome := fmt.Sprintf("success, %d entries", result.Count-before)
		if cookie != "" {
			outcome += ", more to come"
		}
		fetch.TraceOutcome(pageCtx, outcome)
		if cookie == "" {
			break
		}
	}
	if !s.CountOnly {
		if entries == nil {
			entries = []ldapEntry{}
		}
		for i := range entries {
			if err := ldapFollowRanges(ctx, session, label, call, &entries[i], deadline); err != nil {
				return nil, err
			}
		}
		result.Entries = &entries
	}
	return result, nil
}

// ldapMaxRangeRounds bounds the searches a ranged attribute of an entry is
// followed with: at Active Directory's 1500 values a range, a million and
// a half values, which the response limit stops long before.
const ldapMaxRangeRounds = 1000

// ldapRange reads an attribute name with a range option, such as
// member;range=0-1499. Active Directory answers this way for an attribute
// with more values than it sends at once. It returns the name without the
// option, the first and last value the range holds, and whether it holds
// the last of them (member;range=3000-*). ok is false for a name without
// the option.
func ldapRange(name string) (attribute string, low, high int, last, ok bool) {
	parts := strings.Split(name, ";")
	kept := parts[:1]
	for _, option := range parts[1:] {
		if len(option) < 6 || !strings.EqualFold(option[:6], "range=") {
			kept = append(kept, option)
			continue
		}
		from, to, found := strings.Cut(option[6:], "-")
		var err error
		if low, err = strconv.Atoi(from); !found || err != nil || low < 0 {
			return name, 0, 0, false, false
		}
		if to == "*" {
			last = true
		} else if high, err = strconv.Atoi(to); err != nil || high < low {
			return name, 0, 0, false, false
		}
		ok = true
	}
	return strings.Join(kept, ";"), low, high, last, ok
}

// ldapFollowRanges fetches the rest of each attribute of entry that a
// server answered in a range, such as member;range=0-1499. It searches the
// entry alone for each next range, such as member;range=1500-*, until the
// range of the last value. It puts every value under the attribute's name
// without the option (member). Each search is a request of the trace.
func ldapFollowRanges(ctx context.Context, session *ldapConn, label string, call ldapCall, entry *ldapEntry, deadline time.Time) error {
	for _, name := range slices.Sorted(maps.Keys(entry.Attributes)) {
		attribute, _, high, last, ok := ldapRange(name)
		if !ok {
			continue
		}
		values := entry.Attributes[name]
		delete(entry.Attributes, name)
		for round := 0; !last; round++ {
			if round == ldapMaxRangeRounds {
				return fmt.Errorf("%s: the values of %s of %s come in more than %d ranges", ldapShownSearch(call), attribute, ldapShown(entry.DN), ldapMaxRangeRounds)
			}
			asked := fmt.Sprintf("%s;range=%d-*", attribute, high+1)
			more, err := ldapRangeSearch(ctx, session, label, entry.DN, asked, deadline)
			if err != nil {
				return fetch.NetFailure(ctx, fmt.Errorf("%s: the range %s of %s: %w", ldapShownSearch(call), asked, ldapShown(entry.DN), err))
			}
			found := false
			for got, gotValues := range more {
				gotAttribute, low, gotHigh, gotLast, ok := ldapRange(got)
				if !ok || !strings.EqualFold(gotAttribute, attribute) {
					continue
				}
				if low != high+1 {
					return fmt.Errorf("%s: the server answered %s of %s for the range %s", ldapShownSearch(call), got, ldapShown(entry.DN), asked)
				}
				values, high, last, found = append(values, gotValues...), gotHigh, gotLast, true
			}
			// A server that answers no further range has no more values.
			if !found {
				break
			}
		}
		entry.Attributes[attribute] = append(entry.Attributes[attribute], values...)
	}
	return nil
}

// ldapRangeSearch searches the entry dn alone for the attribute asked, a
// range of an attribute, and answers the entry's attributes; none of an
// entry the server answered without.
func ldapRangeSearch(ctx context.Context, session *ldapConn, label, dn, asked string, deadline time.Time) (map[string][]string, error) {
	shown := fmt.Sprintf("SEARCH base=%q scope=base attributes=%s", ldapShown(dn), asked)
	fetch.TraceRequest(ctx, "SEARCH", label, http.Header{"Ldap-Operation": {shown}}, "", false)
	present, err := parseLDAPFilter(ldapDefaultFilter)
	if err != nil {
		return nil, err
	}
	timeLimit := int64(math.Ceil(time.Until(deadline).Seconds()))
	op := ber.Element(ldapSearchRequest,
		berString(berOctetString, dn),
		ber.Int(berEnumerated, ldapScopes["base"]),
		ber.Int(berEnumerated, 0),
		ber.Int(berInteger, 0),
		ber.Int(berInteger, max(timeLimit, 1)),
		berBool(false),
		present,
		ber.Element(berSequence, berString(berOctetString, asked)),
	)
	id, err := session.send(op)
	if err != nil {
		fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
		return nil, err
	}
	attributes := map[string][]string{}
	for {
		m, err := session.await(id)
		if err != nil {
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
		switch m.op {
		case ldapSearchEntry:
			entry, err := decodeLDAPEntry(m.content, true)
			if err != nil {
				fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
				return nil, err
			}
			maps.Copy(attributes, entry.Attributes)
		case ldapSearchReference:
		case ldapSearchDone:
			done, err := decodeLDAPResult(m.content)
			if err == nil && done.code != 0 {
				err = done.err()
			}
			if err != nil {
				fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
				return nil, err
			}
			values := 0
			for _, v := range attributes {
				values += len(v)
			}
			fetch.TraceOutcome(ctx, fmt.Sprintf("success, %d values", values))
			return attributes, nil
		default:
			err := fmt.Errorf("%w: a response of the tag 0x%02x to a search", errLDAPProtocol, m.op)
			fetch.TraceFailedOutcome(ctx, "error: "+err.Error())
			return nil, err
		}
	}
}

// ldapSearchPage sends a page of a search and reads its entries,
// references and end, adding them to result; it returns the cookie of the
// next page, "" when there is none.
func ldapSearchPage(session *ldapConn, op []byte, cookie string, s *LDAPSearch, result *ldapSearchResult, entries *[]ldapEntry, maxEntries int) (string, error) {
	id, err := session.send(op, ldapPagedControl(ldapPageSize, cookie))
	if err != nil {
		return "", err
	}
	for {
		m, err := session.await(id)
		if err != nil {
			return "", err
		}
		switch m.op {
		case ldapSearchEntry:
			entry, err := decodeLDAPEntry(m.content, !s.CountOnly)
			if err != nil {
				return "", err
			}
			result.Count++
			if !s.CountOnly {
				if result.Count > maxEntries {
					return "", fmt.Errorf("the search matches more than its max_entries, %d; narrow its base or filter, raise max_entries, or set count_only if the number is all the metrics need", maxEntries)
				}
				*entries = append(*entries, *entry)
			}
		case ldapSearchReference:
			result.References++
		case ldapSearchDone:
			done, err := decodeLDAPResult(m.content)
			if err != nil {
				return "", err
			}
			if done.code != 0 {
				return "", done.err()
			}
			return ldapPagedCookie(m.controls)
		default:
			return "", fmt.Errorf("%w: a response of the tag 0x%02x to a search", errLDAPProtocol, m.op)
		}
	}
}

// checkLDAPFiles reads the files a scrape reads, for --dry-run: the
// password file, and the tls block's when the collector sets one, or those
// a static target names of its own.
func checkLDAPFiles(c *model.Collector, t *model.StaticTarget) []string {
	return fetch.AccountFileWarnings(c, t)
}

// ldapSchemaRule is what an ldap collector's request is held to beyond its
// keys, as the exporter holds it (validateLDAPRequest). It covers searches,
// and allows bind_dn and password_file each only beside the other. A simple
// bind with a DN and no password is an unauthenticated one, and a password
// is sent with its account's DN.
func ldapSchemaRule() map[string]any {
	return map[string]any{
		"required": []string{"searches"},
		"allOf": []any{
			map[string]any{"if": fetch.SchemaWrittenKey("bind_dn"), "then": fetch.SchemaWrittenKey("password_file")},
			map[string]any{"if": fetch.SchemaWrittenKey("password_file"), "then": fetch.SchemaWrittenKey("bind_dn")},
		},
	}
}

// ldapTemplates are the base and the filter of an ldap collector's
// searches, each value escaped as its place escapes one (ldapfilter.go).
func ldapTemplates(c *model.Collector, _ fetch.RequestOverrides) []fetch.TemplateField {
	var out []fetch.TemplateField
	for i, search := range ldapRequest(c).Searches {
		if fetch.HasPathParams(search.Base) {
			out = append(out, fetch.TemplateField{Where: fmt.Sprintf("request.searches[%d].base", i), Text: search.Base, Kind: "ldap_dn"})
		}
		if fetch.HasPathParams(search.Filter) {
			out = append(out, fetch.TemplateField{Where: fmt.Sprintf("request.searches[%d].filter", i), Text: search.Filter, Kind: "ldap_filter"})
		}
	}
	return out
}

// ldapKeyRules is what the configuration schema says of a ldap
// collector's own keys.
func ldapKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"bind_dn":                 {"not": fetch.SchemaOnlyBlanks(), "description": "ldap: the DN a simple bind is made as, such as cn=exporter,ou=services,dc=example,dc=org, with password_file, which it requires; left out, the bind is anonymous. See docs/LDAP.md#binding."},
		"sasl_external":           {"description": "ldap: bind with SASL EXTERNAL, as the identity of the TLS client certificate request.tls.cert_file and key_file present, in place of a simple bind; not with bind_dn or password_file. A client certificate makes the connection TLS. See docs/LDAP.md#a-client-certificate."},
		"starttls":                {"enum": fetch.SchemaOptionalEnum([]string{ldapStartTLSRequired, ldapStartTLSNever}), "description": "ldap: required begins TLS with the StartTLS operation on a plaintext connection, port 389 when the target names none, verifying the server as request.tls says. Not with an ldaps:// target. See docs/LDAP.md#tls."},
		"searches":                {"minItems": 1, "description": "ldap, required: the searches whose results the document holds under .searches.<name>, each {name, base, scope, filter, attributes, count_only, max_entries}. See docs/LDAP.md#searches."},
		"searches[]":              {"required": []string{"name"}},
		"searches[].name":         {"pattern": ldapSearchNamePattern, "description": "The name the result is put under in the document's searches: letters, digits and _, not starting with a digit, unique among the collector's searches."},
		"searches[].base":         {"description": "The DN the search starts at, such as ou=people,dc=example,dc=org; left out or \"\", the root DSE. May contain {{param_name}} placeholders in its attribute values, filled escaped as RFC 4514 escapes a value."},
		"searches[].scope":        {"enum": fetch.SchemaOptionalEnum(ldapScopeNames), "description": "base, the base entry alone; one, the entries right under it; sub, the base and everything under it. Defaults to sub."},
		"searches[].filter":       {"description": "An RFC 4515 filter in parentheses, such as (&(objectClass=user)(cn=a*)); defaults to (objectClass=*). May contain {{param_name}} placeholders in its values, filled escaped as RFC 4515 escapes a value, so a probe cannot change the filter's structure."},
		"searches[].attributes":   {"description": "The attributes each entry is read with, such as [cn, mail], * for every user attribute or + for every operational one; left out, the entries' DNs alone. Leave binary attributes, such as objectGUID or jpegPhoto, out: a value that is not UTF-8 fails the scrape."},
		"searches[].attributes[]": {"pattern": ldapAttributePattern, "description": "An attribute's name or OID, with options after ;, or * or +."},
		"searches[].count_only":   {"description": "Count the entries the search matches, holding none of them: the result has count and references and no entries. Not with attributes or max_entries."},
		"searches[].max_entries":  {"minimum": 0, "description": "The most entries a search that is not count_only may match; one more fails the scrape. Defaults to 1000."},
	}
}
