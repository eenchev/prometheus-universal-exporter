package fetch

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// RequestOverrides are the probe parameters that change a collector's request
// for one probe. An unset field leaves the collector's setting in force.
type RequestOverrides struct {
	Method             string
	Path               string
	PathSet            bool
	Timeout            time.Duration
	Body               *string
	InsecureSkipVerify *bool
	FollowRedirects    *bool
	EnableHTTP2        *bool
	NewConnection      *bool
	// IPFamily is the ip_family probe parameter, or a static target's
	// request.ip_family, "" when neither sets it.
	IPFamily string
	// Targets, From and Until are a static target's request.targets, from
	// and until, replacing a graphite collector's; no probe parameter sets
	// them. Targets is nil when the target does not set it.
	Targets []string
	From    string
	Until   string
	// Message replaces a grpc collector's request.message. It comes from the
	// message probe parameter or a static target's request.message. Metadata is
	// a static target's request.metadata, sent in addition to the collector's.
	// No probe parameter sets it.
	Message  *string
	Metadata map[string]string
	// Retry is a static target's retry, each key it sets replacing the
	// collector's (RetryOf); no probe parameter sets it.
	Retry *model.TargetRetryConfig
	// AcceptStatus and AcceptCodes are a static target's request.accept_status
	// and accept_codes, replacing the collector's when not nil; no probe
	// parameter sets them.
	AcceptStatus []string
	AcceptCodes  []string
	// Username, BindDN and the credential files are a static target's
	// request.username, bind_dn, private_key_file, passphrase_file and
	// password_file. They replace the account of an sshfile, sql, redis or ldap
	// collector. TLS is its request.tls, and replaces the whole block of a
	// redis, ldap, tcp, sql, grpc, http or graphite collector. No probe parameter
	// sets them, so a probe can choose neither the account a scrape logs in as
	// nor the certificate it presents.
	Username       string
	BindDN         string
	PrivateKeyFile string
	PassphraseFile string
	PasswordFile   string
	TLS            *model.TLSConfig
	// CommunityFile, AuthPasswordFile and PrivPasswordFile are a static target's
	// and replace an snmp collector's community and v3 passwords. RequestTimeout
	// and Retries are its request.request_timeout and retries. No probe parameter
	// sets them.
	CommunityFile    string
	AuthPasswordFile string
	PrivPasswordFile string
	RequestTimeout   *time.Duration
	Retries          *int
	// Connections is a static target's request.connections, whose keys
	// replace the collector's; no probe parameter sets it.
	Connections *model.Connections
	// FormPost sends the query as a form body with POST instead of in the
	// URL, for a graphite request whose expressions are too long for a URL
	// (internal/fetch/graphite). Only the type's own fetch sets it.
	FormPost bool
	// Params are the param_<name> probe parameters, bound into the
	// {{param_<name>}} placeholders of the collector's request.path.
	Params map[string]string
	// targetClock says Params are a static target's, of which a value
	// holds a clock placeholder, filled in at each trip (statictargets.go).
	targetClock bool
	// Login is a static target's request.login, replacing an http or
	// graphite collector's; no probe parameter sets it, so a probe can
	// neither change where a login goes nor what it sends (login.go).
	Login *model.LoginConfig
	// RateLimit is a static target's request.rate_limit, replacing an
	// http or graphite collector's; no probe parameter sets it, so a probe
	// cannot ask a target faster than its configuration allows.
	RateLimit *model.RateLimitConfig
	// pageURL is the URL of a page after the first that request.pagination
	// asks for, sent instead of the one the target and the request make
	// (pagination.go), or of a call of a type whose scrape makes several
	// (AtURL). Only the pagination and AtURL set it.
	pageURL *url.URL
	// Authorization and TypeHeaders are what a type's own fetch sends with
	// each request it makes over HTTP: a token it got itself, in place of
	// the collector's credential, and headers of its own, such as
	// gcpmonitoring's bearer token and X-Goog-User-Project. No probe
	// parameter sets them.
	Authorization string
	TypeHeaders   map[string]string
	// StaticTarget is the name of the static target the request is of, ""
	// for a probe's. No probe parameter sets it.
	StaticTarget string
	// ReadOnly has a type that reads several things in one scrape read this
	// one alone (RequestType.ReadItem), such as one metric type of a
	// gcpmonitoring collector's. Only a debug run sets it.
	ReadOnly string
}

// AtURL is overrides with the request sent to u instead of the URL the
// target and the request make, for a type whose one scrape makes several
// requests of its own (gcpmonitoring).
func (o RequestOverrides) AtURL(u *url.URL) RequestOverrides {
	o.pageURL = u
	return o
}

// parseBoolOverride reads an optional boolean probe parameter. An absent
// parameter leaves the collector setting in force; a present one must be
// exactly true or false so a typo cannot quietly select a default.
func parseBoolOverride(values url.Values, name string) (*bool, error) {
	value, ok := values[name]
	if !ok {
		return nil, nil
	}
	raw := ""
	if len(value) > 0 {
		raw = strings.TrimSpace(value[0])
	}
	var parsed bool
	switch strings.ToLower(raw) {
	case "true":
		parsed = true
	case "false":
		parsed = false
	default:
		return nil, fmt.Errorf("invalid %s override %q; want true or false", name, raw)
	}
	return &parsed, nil
}

// ParseRequestOverrides reads the overrides from a probe's query parameters,
// refusing a malformed one.
func ParseRequestOverrides(values url.Values) (RequestOverrides, error) {
	overrides := RequestOverrides{}
	if method := strings.TrimSpace(values.Get("method")); method != "" {
		overrides.Method = strings.ToUpper(method)
		switch overrides.Method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead:
		default:
			return overrides, fmt.Errorf("unsupported request method override %q", method)
		}
	}
	if path, ok := values["path"]; ok {
		overrides.PathSet = true
		if len(path) > 0 {
			overrides.Path = path[0]
		}
	}
	if timeout := strings.TrimSpace(values.Get("timeout")); timeout != "" {
		parsed, err := time.ParseDuration(timeout)
		if err != nil || parsed <= 0 {
			return overrides, fmt.Errorf("invalid request timeout override %q", timeout)
		}
		overrides.Timeout = parsed
	}
	if body, ok := values["body"]; ok {
		value := ""
		if len(body) > 0 {
			value = body[0]
		}
		overrides.Body = &value
	}
	if message, ok := values["message"]; ok {
		value := ""
		if len(message) > 0 {
			value = message[0]
		}
		overrides.Message = &value
	}
	insecure, err := parseBoolOverride(values, "insecure_skip_verify")
	if err != nil {
		return overrides, err
	}
	overrides.InsecureSkipVerify = insecure
	followRedirects, err := parseBoolOverride(values, "follow_redirects")
	if err != nil {
		return overrides, err
	}
	overrides.FollowRedirects = followRedirects
	enableHTTP2, err := parseBoolOverride(values, "enable_http2")
	if err != nil {
		return overrides, err
	}
	overrides.EnableHTTP2 = enableHTTP2
	newConnection, err := parseBoolOverride(values, "new_connection")
	if err != nil {
		return overrides, err
	}
	overrides.NewConnection = newConnection
	if value, ok := values["ip_family"]; ok {
		raw := ""
		if len(value) > 0 {
			raw = strings.TrimSpace(value[0])
		}
		if raw == "" || CheckIPFamily(raw) != nil {
			return overrides, fmt.Errorf("invalid ip_family override %q; want ip4, ip6, prefer_ip4 or prefer_ip6", raw)
		}
		overrides.IPFamily = raw
	}
	for _, window := range []struct {
		name  string
		value *string
	}{{"from", &overrides.From}, {"until", &overrides.Until}} {
		value, ok := values[window.name]
		if !ok {
			continue
		}
		raw := ""
		if len(value) > 0 {
			raw = strings.TrimSpace(value[0])
		}
		if raw == "" || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
			return overrides, fmt.Errorf("invalid %s override %q; want a Graphite time such as -1h, now or 1727000000", window.name, raw)
		}
		*window.value = raw
	}
	params, err := pathParamValues(values)
	if err != nil {
		return overrides, err
	}
	overrides.Params = params
	return overrides, nil
}

// requestMethod reports the method a scrape will use.
func requestMethod(c *model.Collector, overrides RequestOverrides) string {
	if overrides.Method != "" {
		return overrides.Method
	}
	method, _ := methodBody(c)
	return method
}

// withTargetTLS returns c with a static target's own tls block in place of
// the collector's whole block, as used for a request of an http or graphite
// collector to that target. It returns c itself when the target names none.
// c is never written, since it belongs to the configuration.
func withTargetTLS(c *model.Collector, o RequestOverrides) *model.Collector {
	if o.TLS == nil {
		return c
	}
	x := *c
	x.Request.TLS = *o.TLS
	return &x
}
