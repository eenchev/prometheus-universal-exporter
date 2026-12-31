package graphite

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The graphite request type asks a Graphite render API (graphite-web,
// carbonapi, or anything that answers /render the same way) for the series
// of one or more Graphite expressions:
//
//	request:
//	  type: graphite
//	  targets:                    # required: each sent as a target parameter
//	    - app.*.requests.count
//	    - "seriesByTag('name=cpu.load', 'env={{param_env:prod}}')"
//	  from: -15min                # optional, the default
//	  until: now                  # optional, the default
//
// The probe's target is the Graphite server, as an http collector's target
// is its host. The request is a GET of target + path (/render by default)
// with target=, from=, until= and format=json. When the expressions are too
// long for a URL that every proxy passes, it is instead a POST of the same
// parameters as a form, which graphite-web and carbonapi both read.
// Everything about the connection (authentication, TLS, retries,
// redirects, the response limit, the proxy from the environment, the
// shared connection pool) comes from http, since it is the same request.
// Only the URL is built differently, because request.query holds one value
// per name and Graphite takes target once per expression.
//
// The answer is decoded by the graphite decoder (decode/graphite.go),
// which decoder.type auto picks for this type, into series that jq, yq or
// a Python script turn into metrics.
//
// Pushing to the exporter is not supported: carbon's line protocol is a
// push protocol, and the exporter only pulls. Instead, the graphite decoder
// reads a file of carbon lines through a localfile collector.

// graphiteOwnParams are the query parameters the type sets itself, so
// request.query cannot set them too.
var graphiteOwnParams = []string{"target", "from", "until", "format"}

// The render window used when request.from and request.until are left out.
// Fifteen minutes holds a few points of a series stored at one-minute or
// five-minute resolution, and the last complete point of a series that a
// statsd flush writes late. decoder.graphite.max_age sets how old the
// newest point may be.
const (
	graphiteDefaultFrom  = "-15min"
	graphiteDefaultUntil = "now"
)

// graphitePostAbove is how many bytes of encoded expressions a request may
// carry in its URL. Above it, the request is sent as a form with POST.
// Proxies and servers often refuse URLs of a few kilobytes, and this leaves
// room for the rest of the URL.
const graphitePostAbove = 2048

// GraphiteConfig is a graphite collector's own request keys: the Graphite
// expressions asked of the render API, each sent as a target parameter,
// and the window they are rendered over.
type GraphiteConfig struct {
	Targets []string `yaml:"targets"`
	From    string   `yaml:"from"`
	Until   string   `yaml:"until"`
}

// graphiteRequest is a graphite collector's own request keys: the zero
// GraphiteConfig of a collector built in code whose request has not been
// validated, which sets them (ValidateRequest).
func graphiteRequest(c *model.Collector) GraphiteConfig {
	own, _ := c.Request.Own.(GraphiteConfig)
	return own
}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:     fetch.RequestTypeGraphite,
		Counters: []fetch.TypeCounter{fetch.ResponsesCounter},
		Fields: []string{
			"path", "query", "headers",
			"basic_auth", "bearer_token", "bearer_token_file",
			"forward_authorization", "forward_headers",
			"tls", "retry",
			"follow_redirects", "redirect_trusted_hosts", "enable_http2", "new_connection", "ip_family", "allowed_schemes",
			"allowed_targets", "denied_targets", "accept_status", "login", "rate_limit",
			"proxy_url", "proxy_basic_auth", "proxy_resolve",
		},
		Config:   GraphiteConfig{},
		KeyRules: graphiteKeyRules,
		Overrides: []string{
			"path", "timeout", "insecure_skip_verify",
			"follow_redirects", "enable_http2", "new_connection", "ip_family",
			"header_", fetch.PathParamPrefix, "from", "until",
		},
		TargetFields: []string{
			"path", "timeout", "insecure_skip_verify",
			"follow_redirects", "enable_http2", "new_connection", "ip_family", "retry", "headers",
			"basic_auth", "bearer_token", "bearer_token_file",
			"targets", "from", "until",
			"accept_status", "login", "rate_limit", "tls",
		},
		Requester:   graphiteRequester{},
		URLPath:     true,
		Revalidates: true,
		Decoder:     "graphite",
		Templates:   graphiteTemplates,
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, fmt.Sprintf("its request.targets, its request.path (%q), its header or query values or its label values", c.Request.Path))
		},
		SchemaRule:         func() map[string]any { return map[string]any{"required": []string{"targets"}} },
		TargetHint:         func(*model.Collector) (string, string) { return "Graphite URL", "https://graphite:8080" },
		AnswerHint:         "Paste what the render API answers: its JSON body, with its Content-Type, status and headers",
		Query:              graphiteQuery,
		ShownQuery:         graphiteShownQuery,
		CheckTargetRequest: checkGraphiteTargetRequest,
		CheckOverride:      fetch.HTTP.CheckIPFamilyOverride,
		// The files of a login and of a target's own tls block; the
		// tokens request.login keeps, and its counts (internal/fetch/login.go).
		CheckFiles:       fetch.HTTP.CheckFiles,
		CodeGrant:        fetch.HTTP.CodeGrant,
		Follow:           fetch.HTTP.FollowLogins,
		CloseConnections: fetch.HTTP.ResetLogins,
		Logins:           fetch.HTTP.Logins,
		LoginRefreshes:   fetch.HTTP.LoginRefreshes,
	})
	fetch.TemplateEscapers["graphite"] = escapeGraphiteValue
	// A probe's targets replace request.targets whole.
	fetch.TemplateReplacers["graphite"] = func(overrides fetch.RequestOverrides) bool { return overrides.Targets != nil }
}

// graphiteRequester is the graphite request type's Requester. Its target is a URL
// (URLTarget).
type graphiteRequester struct{ fetch.URLTarget }

// Validate checks a graphite collector's request and fills in its defaults.
func (graphiteRequester) Validate(c *model.Collector) error {
	return validateGraphiteRequest(c)
}

// Fetch performs one request of a graphite collector.
func (graphiteRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	overrides.FormPost = graphiteMethod(c, overrides) == http.MethodPost
	return fetch.FetchOverHTTP(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks a graphite collector's target.
func (graphiteRequester) CheckTarget(c *model.Collector, target string, static bool) error {
	return fetch.HTTP.CheckTarget(c, target, static)
}

// Method is the http_method label of a graphite request.
func (graphiteRequester) Method(c *model.Collector, overrides fetch.RequestOverrides) string {
	return graphiteMethod(c, overrides)
}

// validateGraphiteRequest checks the graphite type's rules: at least one
// expression, each well formed; a render window without spaces; no query
// parameter the type sets itself; and http's rules for the connection. It
// fills in the defaults: path /render, from -15min, until now. The method
// is always GET and is left unset, since graphite does not let
// request.method be set. A configuration validated again must not look
// like one that sets it.
func validateGraphiteRequest(x *model.Collector) error {
	own := graphiteRequest(x)
	if len(own.Targets) == 0 {
		return errors.New("has no request.targets; a graphite collector asks the render API for the series of at least one Graphite expression, such as app.*.requests.count")
	}
	for _, name := range model.SortedKeys(x.Request.Query) {
		for _, own := range graphiteOwnParams {
			if strings.EqualFold(name, own) {
				return fmt.Errorf("sets request.query %s, which a graphite collector sets itself: target from request.targets, from and until from request.from and request.until, and format always json", name)
			}
		}
	}
	for _, window := range []struct {
		key   string
		value *string
	}{{"from", &own.From}, {"until", &own.Until}} {
		*window.value = strings.TrimSpace(*window.value)
		if err := checkGraphiteWindow(*window.value); err != nil {
			return fmt.Errorf("request.%s: %w", window.key, err)
		}
	}
	if x.Request.Path == "" {
		x.Request.Path = "/render"
	}
	if own.From == "" {
		own.From = graphiteDefaultFrom
	}
	if own.Until == "" {
		own.Until = graphiteDefaultUntil
	}
	x.Request.Own = own
	// The connection's rules, and the placeholders of the path, the headers,
	// the query and the targets, are http's.
	if err := fetch.HTTP.ValidateRequest(x); err != nil {
		return err
	}
	for i, expression := range own.Targets {
		if err := checkGraphiteExpression(withoutPlaceholders(expression)); err != nil {
			return fmt.Errorf("request.targets[%d] %q: %w", i, expression, err)
		}
	}
	if err := refuseRepeatedExpressions(own.Targets); err != nil {
		return err
	}
	return nil
}

// refuseRepeatedExpressions refuses an expression listed twice, which asks
// Graphite for every one of its series twice.
func refuseRepeatedExpressions(targets []string) error {
	first := map[string]int{}
	for i, expression := range targets {
		expression = strings.TrimSpace(expression)
		if j, seen := first[expression]; seen {
			return fmt.Errorf("request.targets[%d] repeats request.targets[%d], %q; list each expression once", i, j, expression)
		}
		first[expression] = i
	}
	return nil
}

// checkGraphiteTargetRequest checks what a static target's request sets for
// a graphite collector: its own expressions, window, login and tls block,
// which replace the collector's.
func checkGraphiteTargetRequest(c *model.Collector, t *model.StaticTarget) error {
	if err := fetch.HTTP.CheckTargetLogin(c, t); err != nil {
		return err
	}
	if err := fetch.HTTP.CheckTargetTLS(t); err != nil {
		return err
	}
	for i, expression := range t.Request.Targets {
		if err := checkGraphiteExpression(expression); err != nil {
			return fmt.Errorf("request.targets[%d] %q: %w", i, expression, err)
		}
	}
	if err := refuseRepeatedExpressions(t.Request.Targets); err != nil {
		return err
	}
	for _, window := range [][2]string{{"from", t.Request.From}, {"until", t.Request.Until}} {
		if err := checkGraphiteWindow(strings.TrimSpace(window[1])); err != nil {
			return fmt.Errorf("request.%s: %w", window[0], err)
		}
	}
	return nil
}

// graphiteMethod returns GET, or POST when the request's encoded
// expressions are longer than graphitePostAbove. It is decided from the
// expressions as configured, with placeholders unfilled, so one collector
// or target always uses one method, which the http_method label shows.
func graphiteMethod(c *model.Collector, overrides fetch.RequestOverrides) string {
	targets := overrides.Targets
	if targets == nil {
		targets = graphiteRequest(c).Targets
	}
	size := 0
	for _, expression := range targets {
		size += len("&target=") + len(url.QueryEscape(expression))
	}
	if size > graphitePostAbove {
		return http.MethodPost
	}
	return http.MethodGet
}

// graphiteQuery returns the query a graphite request adds: every
// expression as a target, the window, and format=json. A static target's
// targets, from and until replace the collector's. The collector's targets
// have their placeholders filled in.
func graphiteQuery(c *model.Collector, overrides fetch.RequestOverrides) (url.Values, error) {
	own := graphiteRequest(c)
	targets := overrides.Targets
	if targets == nil {
		targets = make([]string, 0, len(own.Targets))
		for i, expression := range own.Targets {
			if fetch.HasPathParams(expression) {
				rendered, err := fetch.TemplateField{Where: fmt.Sprintf("request.targets[%d]", i), Text: expression, Kind: "graphite"}.Render(overrides.Params)
				if err != nil {
					return nil, err
				}
				expression = rendered
			}
			targets = append(targets, expression)
		}
	}
	from, until := own.From, own.Until
	// A static target's may be blank, which is none of its own.
	if own := strings.TrimSpace(overrides.From); own != "" {
		from = own
	}
	if own := strings.TrimSpace(overrides.Until); own != "" {
		until = own
	}
	return url.Values{"target": targets, "from": {from}, "until": {until}, "format": {"json"}}, nil
}

// graphiteShownQuery says which pairs of graphiteQuery have their values
// shown in a debug report (ConfiguredQuery):
//   - format=json, the exporter's own;
//   - the collector's expressions without placeholders;
//   - its window as its file writes it, or the from and until defaults
//     when it writes none.
//
// A window from a probe parameter or a static target, and an expression
// with a placeholder filled in, are not the collector's and stay masked.
func graphiteShownQuery(c *model.Collector, name, value string) bool {
	own := graphiteRequest(c)
	switch name {
	case "format":
		return value == "json"
	case "from":
		return value == own.From && fetch.WrittenAsSent(c, value, "from")
	case "until":
		return value == own.Until && fetch.WrittenAsSent(c, value, "until")
	case "target":
		for i, expression := range own.Targets {
			if expression == value && !fetch.HasPathParams(expression) && fetch.WrittenAsSent(c, value, "targets", strconv.Itoa(i)) {
				return true
			}
		}
	}
	return false
}

// withoutPlaceholders stands a plain value in for each {{param_...}}
// placeholder, so an expression is checked as it will be sent: a value may
// hold nothing that changes the expression's structure.
func withoutPlaceholders(expression string) string {
	placeholders, err := fetch.ParsePlaceholders("", expression, false, false)
	if err != nil || len(placeholders) == 0 {
		return expression
	}
	var b strings.Builder
	previous := 0
	for _, p := range placeholders {
		b.WriteString(expression[previous:p.Start])
		b.WriteString("x")
		previous = p.End
	}
	b.WriteString(expression[previous:])
	return b.String()
}

// checkGraphiteWindow refuses a from or until Graphite could not read as one
// value: it takes forms such as -5min, now, 1727000000 or 18:00_20260924,
// none of which has a space in it.
func checkGraphiteWindow(window string) error {
	if strings.IndexFunc(window, unicode.IsSpace) >= 0 {
		return fmt.Errorf("%q has a space in it; write a Graphite time such as -5min, now or 1727000000", window)
	}
	return nil
}

// checkGraphiteExpression checks that an expression is one Graphite could
// parse as a whole: not empty, with closed quotes and balanced brackets.
// A backslash escapes the next character, as in Graphite's grammar, inside
// quotes, where 'it\'s' is one string, and in a path, where disk.o\'neil is
// how the series disk.o'neil is asked for.
// It does not know Graphite's functions, which differ between graphite-web
// and carbonapi. The render API refuses an unknown function.
func checkGraphiteExpression(expression string) error {
	if strings.TrimSpace(expression) == "" {
		return errors.New("is empty; write a Graphite expression, such as app.*.requests.count")
	}
	closers := map[rune]rune{'(': ')', '[': ']', '{': '}'}
	var open []rune
	var quote rune
	escaped := false
	for _, r := range expression {
		switch {
		case model.IsControl(r):
			return errors.New("has a control character in it")
		case escaped:
			escaped = false
		case r == '\\':
			escaped = true
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"':
			quote = r
		case closers[r] != 0:
			open = append(open, r)
		case r == ')' || r == ']' || r == '}':
			if len(open) == 0 || closers[open[len(open)-1]] != r {
				return fmt.Errorf("has a %c that closes nothing; check the brackets", r)
			}
			open = open[:len(open)-1]
		}
	}
	if quote != 0 {
		return fmt.Errorf("has a %c that is never closed", quote)
	}
	if len(open) > 0 {
		return fmt.Errorf("has a %c that is never closed", open[len(open)-1])
	}
	return nil
}

// graphiteValue is what a placeholder may be filled with in a Graphite
// expression: the characters of a path node or a tag value, and none that
// Graphite's grammar gives a meaning.
var graphiteValue = regexp.MustCompile(`^[A-Za-z0-9_.:@%+~-]*$`)

// graphiteTemplates are a graphite collector's targets, whose placeholders'
// values land inside Graphite expressions (graphiteValue). A static target's
// own targets replace the collector's, placeholders and all.
func graphiteTemplates(c *model.Collector, overrides fetch.RequestOverrides) []fetch.TemplateField {
	var out []fetch.TemplateField
	if overrides.Targets == nil {
		for i, target := range graphiteRequest(c).Targets {
			if fetch.HasPathParams(target) {
				out = append(out, fetch.TemplateField{Where: fmt.Sprintf("request.targets[%d]", i), Text: target, Kind: "graphite"})
			}
		}
	}
	return out
}

// escapeGraphiteValue refuses a value that could change the Graphite
// expression it lands in (graphiteValue).
func escapeGraphiteValue(where, name, value string) (string, error) {
	if !graphiteValue.MatchString(value) {
		return "", fmt.Errorf("%s: the value of %s, %q, may hold only letters, digits and _ - . : @ %% + ~, since it lands inside a Graphite expression, where anything else could change the expression", where, name, value)
	}
	return value, nil
}

// graphiteKeyRules is what the configuration schema says of a graphite
// collector's own keys.
func graphiteKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"targets": {"minItems": 1, "description": "graphite, required: the Graphite expressions asked of the render API, each sent as a target parameter, such as app.*.requests.count. May contain {{param_name}} placeholders, filled with letters, digits and _ - . : @ % + ~ only. See docs/GRAPHITE.md."},
		"from":    {"description": "graphite: the start of the render window, as Graphite writes a time: -15min, the default, -1h, or Unix seconds. The from probe parameter overrides it."},
		"until":   {"description": "graphite: the end of the render window. Defaults to now. The until probe parameter overrides it."},
	}
}
