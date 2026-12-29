//go:build !select_request_types || request_type_http || request_type_graphite || request_type_jmx || request_type_gcpmonitoring

package fetch

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// This file holds the rules for requests made over HTTP, shared by the
// types that make them: http, and graphite, which queries a Graphite
// render API. They live outside either type's file so a build with only
// one type still has them, and behind both types' tags so a build with
// neither leaves them out.

// checkHTTPTarget checks a static target's address, which must be an
// absolute URL. A probe's target may be a bare host:port, as Prometheus
// service discovery hands it over, and is checked when it is fetched.
func checkHTTPTarget(c *model.Collector, target string, static bool) error {
	// A control character within a target, which no URL holds, is refused
	// before anything is sent, as any other wrong parameter is, rather than
	// failing the fetch as the target's failure: logged, counted and backed
	// off from. Blanks around the target are trimmed (normalizeTarget).
	if strings.ContainsFunc(strings.TrimSpace(target), func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return errors.New("has a control character in its target, which no URL holds")
	}
	if !static {
		return nil
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return errors.New("must have an absolute target URL")
	}
	// A probe's target is checked for its scheme when it is fetched; a
	// static target's is known now, and one that is not allowed would fail
	// every scrape.
	if err := checkScheme(c, u.Scheme); err != nil {
		return err
	}
	// url.Parse takes a port of digits however many, which no connection
	// can use: 0, or one past 65535, would fail every scrape. The URL is not
	// shown, as it may carry credentials.
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("has the port %q in its target URL; want a number from 1 to 65535", port)
		}
	}
	return nil
}

// checkHTTPTargetTLS checks a static target's own tls block the same way
// the collector's is checked (CheckTargetTLS). The block replaces the
// collector's entirely for every request of the target's trips
// (withTargetTLS). The target's insecure_skip_verify, which overrides the
// block's, cannot be set beside it, since that would give two answers to
// one question; the block's own key says it. A block on an http:// target
// is accepted, as the collector's is. It is used by the trip's https
// requests, such as a redirect's or a login's.
func checkHTTPTargetTLS(t *model.StaticTarget) error {
	if err := CheckTargetTLS(t); err != nil {
		return err
	}
	if t.Request.TLS != nil && t.Request.InsecureSkipVerify != nil {
		return errors.New("sets request.insecure_skip_verify beside a request.tls block of its own; write insecure_skip_verify in the tls block")
	}
	return nil
}

// checkHTTPFiles reads, for --dry-run, the files the first request would
// read: the login's files, from the collector or a static target
// (checkLoginFiles), with those of the login's own tls block, and those of
// the collector's tls block or of a static target's own.
func checkHTTPFiles(c *model.Collector, t *model.StaticTarget) []string {
	warnings := checkLoginFiles(c, t)
	who, login, settings := fmt.Sprintf("collector %q", c.Name), c.Request.Login, &c.Request.TLS
	if t != nil {
		who, login, settings = fmt.Sprintf("target %q", t.Name), t.Request.Login, t.Request.TLS
	}
	if login != nil && login.TLS != nil {
		if _, err := TLSConfigOf(*login.TLS); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: request.login.tls: %v; a login would fail on it now (the files are read at the first login, and again when they change, so one put in place later is used then)", who, err))
		}
	}
	if settings != nil && *settings != (model.TLSConfig{}) {
		if _, err := TLSConfigOf(*settings); err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: request.tls: %v; a scrape would fail on it now (the files are read at the first request and again when they change, so one put in place later is used then)", who, err))
		}
	}
	return warnings
}

// validateHTTPRequest holds the http type's rules. Nothing but type is
// required: path may be empty, since the target URL can carry the whole path,
// and method defaults to GET.
func validateHTTPRequest(x *model.Collector) error {
	if err := ValidateCredentials(x); err != nil {
		return err
	}
	if err := CheckTLSSettings(x.Request.TLS); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if err := validateCollectorLogin(x); err != nil {
		return err
	}
	if err := CheckForwardHeaders(x.Request.ForwardHeaders); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if err := checkQueryNames(x.Request.Query); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	if err := checkAllowedSchemes(x.Request.AllowedSchemes); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	for _, entry := range x.Request.RedirectTrustedHosts {
		if _, _, err := parseTrustedHost(entry); err != nil {
			return fmt.Errorf("collector %q %w", x.Name, err)
		}
	}
	if err := validateProxy(x); err != nil {
		return err
	}
	if err := CheckIPFamily(x.Request.IPFamily); err != nil {
		return fmt.Errorf("collector %q request.%w", x.Name, err)
	}
	if x.Request.IPFamily != "" {
		if err := ipFamilyRoute(x); err != nil {
			return fmt.Errorf("collector %q request.%w", x.Name, err)
		}
	}
	// A default no probe could be sent with (bindPathParams) is refused now,
	// rather than by every probe that leaves the parameter out.
	if err := checkPathParams(x, checkPathParamValue); err != nil {
		return err
	}
	if err := checkURLPath(x.Request.Path); err != nil {
		return fmt.Errorf("collector %q request.path %w", x.Name, err)
	}
	if err := CheckHeaderNames(x.Request.Headers); err != nil {
		return fmt.Errorf("collector %q request.headers %w", x.Name, err)
	}
	for _, name := range model.SortedKeys(x.Request.Headers) {
		if value := x.Request.Headers[name]; !HasPathParams(value) {
			if err := CheckHeaderValue(value); err != nil {
				return fmt.Errorf("collector %q request.headers %s %w", x.Name, name, err)
			}
		}
	}
	return validateRequestTemplates(x)
}

// validateProxy checks request.proxy_url, request.proxy_basic_auth
// and request.proxy_resolve (proxy.go) when the configuration loads. Which
// collectors take the credentials and proxy_resolve from their file's
// defaults, and which leave them out, is decided when the defaults are
// applied (config/defaults.go).
func validateProxy(x *model.Collector) error {
	if x.Request.ProxyBasicAuth != nil && (x.Request.ProxyURL == "" || x.Request.ProxyURL == model.ProxyDirect) {
		return fmt.Errorf("collector %q request.proxy_basic_auth is set without a request.proxy_url to send the credentials to", x.Name)
	}
	if x.Request.ProxyResolve != "" && x.Request.ProxyURL == model.ProxyDirect {
		return fmt.Errorf("collector %q sets request.proxy_resolve with request.proxy_url: %s; a request that goes direct has no proxy to look the name up, so leave proxy_resolve out", x.Name, model.ProxyDirect)
	}
	if err := CheckProxy(x.Request.ProxyURL, x.Request.ProxyBasicAuth); err != nil {
		return fmt.Errorf("collector %q %w", x.Name, err)
	}
	return nil
}

// validateRequestTemplates checks the templated fields of an http collector
// when the configuration loads: placeholders well formed, filters known, and
// no placeholder in a header or query name.
func validateRequestTemplates(c *model.Collector) error {
	for name := range c.Request.Headers {
		if strings.Contains(name, "{{") {
			return fmt.Errorf("collector %q request.headers name %q has a placeholder; placeholders stand only in header values", c.Name, name)
		}
	}
	for name := range c.Request.Query {
		if strings.Contains(name, "{{") {
			return fmt.Errorf("collector %q request.query name %q has a placeholder; placeholders stand only in query values", c.Name, name)
		}
	}
	for _, f := range RequestTemplates(c, RequestOverrides{}) {
		if err := f.Check(); err != nil {
			return fmt.Errorf("collector %q: %w", c.Name, err)
		}
	}
	return nil
}

// checkQueryNames refuses two kinds of request.query name. An empty name
// would be sent as a pair with no name, =value. A name holding a control
// character almost always has the line break an environment variable ended
// with. Any other character in a name is sent escaped (url.Values.Encode).
func checkQueryNames(query map[string]string) error {
	for _, name := range model.SortedKeys(query) {
		if name == "" {
			return errors.New("request.query has a parameter without a name; write its name, or leave the parameter out")
		}
		for _, r := range name {
			if r < 0x20 || r == 0x7f {
				return fmt.Errorf("request.query name %q has the control character %q in it; a parameter's name is sent as written, escaped", name, r)
			}
		}
	}
	return nil
}

// checkAllowedSchemes checks request.allowed_schemes at load. A request is
// made over http or https only, so any other entry is a typing mistake,
// such as htps, that would refuse every target the collector is given. The
// same goes for an entry with a space around it, or with the :// of a URL,
// since neither matches any scheme.
func checkAllowedSchemes(schemes []string) error {
	for i, scheme := range schemes {
		if !strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https") {
			return fmt.Errorf("request.allowed_schemes[%d] is %q; an entry is http or https, written without spaces or ://", i, scheme)
		}
	}
	return nil
}

// The parts graphite builds on are this build's (HTTPParts).
func init() {
	HTTP = HTTPParts{
		ValidateRequest:       validateHTTPRequest,
		CheckTarget:           checkHTTPTarget,
		CheckTargetTLS:        checkHTTPTargetTLS,
		CheckTargetLogin:      checkTargetLogin,
		CheckFiles:            checkHTTPFiles,
		CodeGrant:             loginCodeGrant,
		CheckIPFamilyOverride: checkIPFamilyOverride,
		FollowLogins:          logins.follow,
		ResetLogins:           logins.reset,
		Logins:                logins.counts,
		LoginRefreshes:        logins.refreshes,
	}
}
