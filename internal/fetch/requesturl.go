package fetch

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// ResolveRequestURL builds the URL a scrape actually requests. Both fetch and
// the per-request self-metric label go through it, so a label can never describe a
// different URL than the one that was fetched.
func ResolveRequestURL(target string, c *model.Collector, overrides RequestOverrides) (*url.URL, error) {
	return buildRequestURL(target, c, overrides, true)
}

// requestURL is the URL a request is sent to: the page request.pagination
// asks for, when it is one after the first, and ResolveRequestURL's
// otherwise.
func requestURL(target string, c *model.Collector, overrides RequestOverrides) (*url.URL, error) {
	if overrides.pageURL != nil {
		u := *overrides.pageURL
		return &u, nil
	}
	return ResolveRequestURL(target, c, overrides)
}

// buildRequestURL is ResolveRequestURL with the choice of whether to bind path
// parameters. The self-metric label is built with bind false, so it shows the
// placeholder rather than the value; everything else is identical, which keeps
// the label describing the URL that was fetched.
func buildRequestURL(target string, c *model.Collector, overrides RequestOverrides, bind bool) (*url.URL, error) {
	u, err := url.Parse(normalizeTarget(target))
	if err != nil {
		return nil, fmt.Errorf("invalid target: %w", err)
	}
	if err := checkScheme(c, u.Scheme); err != nil {
		return nil, err
	}
	if u.Host == "" {
		return nil, errors.New("target has no host")
	}
	requestPath := c.Request.Path
	if overrides.PathSet {
		requestPath = overrides.Path
	}
	// Path parameters are bound only in the collector's own request.path. A
	// path probe parameter replaces it wholesale and is already the scrape's
	// own choice, so it is used exactly as given.
	var bound []string
	if bind && !overrides.PathSet && HasPathParams(requestPath) {
		requestPath, bound, err = bindPathParams(requestPath, overrides.Params)
		if err != nil {
			return nil, err
		}
	}
	if requestPath != "" {
		// The path is joined in its escaped form: the target's as written, and the
		// request path with the escapes it was written with (escapedRequestPath).
		// So an escape such as %2F inside a segment is sent as written. It is not
		// decoded into a new segment, nor escaped a second time into %252F.
		raw := path.Join("/", strings.TrimSuffix(u.EscapedPath(), "/"), escapedRequestPath(strings.TrimPrefix(requestPath, "/"), len(bound) > 0))
		// A trailing slash is kept, once: request.path / on a target
		// without a path of its own is /, not //.
		if strings.HasSuffix(requestPath, "/") && !strings.HasSuffix(raw, "/") {
			raw += "/"
		}
		setEscapedPath(u, applyPathParams(raw, bound))
	}
	query := c.Request.Query
	if bind {
		// Placeholders in query values are filled in (requesttemplate.go);
		// the label, built with bind false, drops the query anyway.
		query, err = RenderedValues(query, "query", "request.query.", overrides.Params)
		if err != nil {
			return nil, err
		}
	}
	// The target's own query is sent byte for byte as written. If it were
	// parsed and encoded again, a bare key would gain a =, a pair containing a ;
	// would be dropped, and the pairs would be sorted and escaped anew. Only
	// what could not be sent at all is escaped (sendableQuery). request.query is
	// added after it, encoded.
	added := make(url.Values, len(query))
	for k, v := range query {
		added.Set(k, v)
	}
	rawQuery := joinQuery(sendableQuery(u.RawQuery), added.Encode())
	// What the type builds itself goes last, and alone: the label drops the
	// query, so it is built only for the request.
	if rt := RequestTypeOf(c); bind && rt != nil && rt.Query != nil {
		own, err := rt.Query(c, overrides)
		if err != nil {
			return nil, err
		}
		rawQuery = joinQuery(withoutQueryKeys(rawQuery, own), own.Encode())
	}
	u.RawQuery = rawQuery
	return u, nil
}

// escapedRequestPath returns a request path in the form it is sent in. A %
// followed by two hexadecimal digits is an escape the author wrote, and is
// kept as written: /projects/group%2Fproject asks for exactly that. Escaping
// the % again would ask for group%252Fproject, a path nobody wrote. Everything
// else is escaped as a path is, including a % that begins no escape, as %25.
// With tokens, the NUL bytes that mark where bound values go (pathToken) are
// left as they are for applyPathParams to find. An escape cannot be mistaken
// for one, since a written %00 stays the text %00.
func escapedRequestPath(p string, tokens bool) string {
	var b strings.Builder
	literal := 0
	flush := func(end int) {
		if end > literal {
			b.WriteString((&url.URL{Path: p[literal:end]}).EscapedPath())
		}
	}
	for i := 0; i < len(p); i++ {
		switch {
		case p[i] == '%' && i+2 < len(p) && isHex(p[i+1]) && isHex(p[i+2]):
			flush(i)
			b.WriteString(p[i : i+3])
			i += 2
			literal = i + 1
		case tokens && p[i] == 0:
			flush(i)
			b.WriteByte(0)
			literal = i + 1
		}
	}
	flush(len(p))
	return b.String()
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// setEscapedPath gives u the path whose escaped form is raw. The URL keeps
// both forms, so Go sends the escaped one unchanged. A raw form that the
// default escaping produces anyway is not kept. raw is built from a parsed
// URL's escaped path and escapedRequestPath's output, so it always decodes.
func setEscapedPath(u *url.URL, raw string) {
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		decoded, raw = raw, ""
	}
	u.Path, u.RawPath = decoded, raw
	if raw == (&url.URL{Path: decoded}).EscapedPath() {
		u.RawPath = ""
	}
}

// sendableQuery returns a query as written, with only the few characters
// escaped that a URL cannot hold as they are. These are a space, a double
// quote, angle brackets and every byte outside ASCII. A target from a probe
// parameter may well hold a space, which would end the URL in the request
// line and be answered 400 Bad Request. They are escaped in place, the space
// as %20. Everything else stays as written, including a % that begins no
// escape.
func sendableQuery(raw string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c <= ' ' || c == '"' || c == '<' || c == '>' || c >= 0x7f:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&0xf])
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// joinQuery puts two encoded queries together, either of which may be empty.
func joinQuery(first, second string) string {
	if first == "" || second == "" {
		return first + second
	}
	return first + "&" + second
}

// withoutQueryKeys returns the encoded query raw without the pairs whose name,
// in any case, is one of own: the parameters a request type sets itself.
// Every other pair stays as written. The type's own values are then what a
// server reads, whichever of two values it would take. Otherwise a graphite
// target that named target=, as a probe's may, would add an expression to the
// collector's. A pair is also dropped when a ; in it sets one of them, since
// servers that still split on ; would read it that way.
func withoutQueryKeys(raw string, own url.Values) string {
	if raw == "" || len(own) == 0 {
		return raw
	}
	pairs := strings.Split(raw, "&")
	kept := pairs[:0]
	for _, pair := range pairs {
		drop := false
		for part := range strings.SplitSeq(pair, ";") {
			name, _, _ := strings.Cut(part, "=")
			if decoded, err := url.QueryUnescape(name); err == nil {
				name = decoded
			}
			for key := range own {
				drop = drop || strings.EqualFold(name, key)
			}
		}
		if !drop {
			kept = append(kept, pair)
		}
	}
	return strings.Join(kept, "&")
}

// checkScheme refuses a target scheme request.allowed_schemes does not
// allow, http and https when it is unset.
func checkScheme(c *model.Collector, scheme string) error {
	return checkSchemeAllowed(c.Request.AllowedSchemes, scheme)
}

// checkSchemeAllowed is checkScheme with the collector's list, allowed, as
// it is: a redirect's scheme is checked against it too (checkRedirect).
func checkSchemeAllowed(allowed []string, scheme string) error {
	if len(allowed) == 0 {
		allowed = []string{"http", "https"}
	}
	for _, s := range allowed {
		if strings.EqualFold(s, scheme) {
			return nil
		}
	}
	return fmt.Errorf("target scheme %q is not allowed; request.allowed_schemes allows %s", scheme, strings.Join(allowed, ", "))
}

// checkURLPath refuses a URL path that holds a query or a fragment: path.Join
// would escape the ? and the #, and the target would be asked for a path
// with %3F in it. Query parameters belong in request.query.
func checkURLPath(p string) error {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		return fmt.Errorf("%q has a %c in it; a path is joined onto the target as a path, so it would be sent escaped as %s — put query parameters under request.query", p, p[i], url.PathEscape(string(p[i])))
	}
	return nil
}

// requestLabelURL renders a resolved URL for a metric label. Credentials in the
// userinfo and the whole query string are dropped: a collector's request.query
// or a probe parameter can carry a token or a tenant identifier, and a metric
// label is persisted by Prometheus and passed on to anything federating from it.
func requestLabelURL(u *url.URL) string {
	return redact.URL(u, redact.DropQuery)
}

// safeTarget renders a target for logs, labels and error bodies with its
// credentials withheld: its userinfo, and the values of query parameters
// whose names read as credentials (redact.MaskCredentialQueryValues). It must never
// fail, since it runs on the error paths, even for a target that is not a
// URL at all.
func safeTarget(raw string) string {
	u, err := url.Parse(normalizeTarget(raw))
	if err != nil {
		// Unparseable, so the credentials cannot be located to redact them;
		// the raw text is withheld rather than risk echoing a password.
		return "<invalid target>"
	}
	return redact.URL(u, redact.MaskCredentialQueryValues)
}

// normalizeTarget gives a target without a scheme the default http:// one.
//
// Prometheus service discovery hands over __address__, which is host:port with
// no scheme, and the chart's monitors pass it straight through as target. It
// cannot simply be parsed and then checked for an empty scheme: url.Parse
// rejects 10.0.0.5:8080 outright ("first path segment cannot contain colon")
// and reads legacy.example:8080 as the scheme "legacy.example". So the
// decision is made on the text, before parsing: no "://" means no scheme.
// A scheme ends before the path, the query and the fragment begin, so a
// "://" after the first /, ? or # is part of those — the URL in
// host:8080/login?next=http://other/ — and names no scheme.
// A target that wants https says so explicitly.
func normalizeTarget(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw
	}
	if scheme, _, found := strings.Cut(raw, "://"); found && !strings.ContainsAny(scheme, "/?#") {
		return raw
	}
	return "http://" + raw
}
