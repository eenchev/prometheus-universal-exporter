//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
)

// The http request type: a GET, or another method, against the target URL.
// It is included in every default build; with -tags select_request_types it
// is included only when request_type_http is among the tags.

// HTTPConfig is an http collector's own request keys:
//   - the method, GET when left out;
//   - the body sent;
//   - the pagination, nil when the answer is one page. It fetches the
//     further pages of a paginated answer and merges them into one JSON
//     document: the first page, with its items array holding every page's
//     items (pagination.go).
//
// request.unix_socket, which tcp also takes, belongs to the common part
// (model.RequestConfig).
type HTTPConfig struct {
	Method     string                  `yaml:"method"`
	Body       string                  `yaml:"body"`
	Pagination *model.PaginationConfig `yaml:"pagination,omitempty"`
	// FastCGI is request.fastcgi, nil for none: the requests are sent to a
	// FastCGI application in place of an HTTP server (fastcgi.go).
	FastCGI *FastCGIConfig `yaml:"fastcgi,omitempty"`
	// Signature is request.signature, nil for none: each request is signed
	// with an HMAC of a secret (httpsign.go). AWSSigV4 is
	// request.aws_sigv4: each request is signed with AWS Signature
	// Version 4 (httpsigv4_keys.go).
	Signature *SignatureConfig `yaml:"signature,omitempty"`
	AWSSigV4  *SigV4Config     `yaml:"aws_sigv4,omitempty"`
	// Stream is request.stream, nil for none: the body is read as a stream
	// that may never end (httpstream.go).
	Stream *StreamConfig `yaml:"stream,omitempty"`
	// Extract and Then are request.extract and request.then, nil for none:
	// the values read from this request's answer, and the requests made
	// after it, to the same target (chain.go).
	Extract map[string]model.ChainExtract `yaml:"extract,omitempty"`
	Then    []model.ChainStep             `yaml:"then,omitempty"`
}

// httpRequest is an http collector's own request keys: the zero HTTPConfig
// of a collector built in code whose request has not been validated, which
// sets them (ValidateRequest).
func httpRequest(c *model.Collector) HTTPConfig {
	own, _ := c.Request.Own.(HTTPConfig)
	return own
}

func init() {
	RegisterRequestType(&RequestType{
		Name:     RequestTypeHTTP,
		Counters: []TypeCounter{ResponsesCounter, {Suffix: "redirects_followed_total", Help: "Redirects this collector's requests followed, each hop counted."}},
		Fields: []string{
			"path", "query", "headers",
			"basic_auth", "bearer_token", "bearer_token_file",
			"forward_authorization", "forward_headers",
			"tls", "retry",
			"follow_redirects", "redirect_trusted_hosts", "enable_http2", "new_connection", "ip_family", "allowed_schemes",
			"allowed_targets", "denied_targets", "accept_status", "login", "rate_limit",
			"proxy_url", "proxy_basic_auth", "proxy_resolve", "unix_socket",
		},
		Config:   HTTPConfig{},
		KeyRules: httpKeyRules,
		MethodBody: func(c *model.Collector) (method, body string) {
			own := httpRequest(c)
			return own.Method, own.Body
		},
		Policy: func(c *model.Collector) RequestPolicy {
			own := httpRequest(c)
			return RequestPolicy{Pagination: own.Pagination, UnixSocket: c.Request.UnixSocket, Chain: own.Then, ChainReads: model.SortedKeys(own.Extract)}
		},
		// The steps of a chain hold placeholders as the request does.
		Templates: chainTemplates,
		Overrides: []string{
			"method", "path", "timeout", "body", "insecure_skip_verify",
			"follow_redirects", "enable_http2", "new_connection", "ip_family",
			"header_", PathParamPrefix,
		},
		TargetFields: []string{
			"method", "path", "body", "timeout", "insecure_skip_verify",
			"follow_redirects", "enable_http2", "new_connection", "ip_family", "retry", "headers",
			"basic_auth", "bearer_token", "bearer_token_file",
			"accept_status", "login", "rate_limit", "tls",
		},
		Requester:   httpRequester{},
		URLPath:     true,
		Revalidates: true,
		// A probe's or a static target's ip_family, where the requests do
		// not connect to the target's address (ipfamily.go).
		CheckOverride: checkIPFamilyOverride,
		CheckTargetRequest: func(c *model.Collector, t *model.StaticTarget) error {
			if err := checkTargetLogin(c, t); err != nil {
				return err
			}
			if strings.EqualFold(t.Request.Method, http.MethodHead) {
				if decoder := headUndecodable(c); decoder != "" {
					return fmt.Errorf("request.method is HEAD, but collector %q decodes with %s, which fails on an empty body, and the answer to a HEAD request has none, so every scrape would fail to decode it; leave request.method out, or give the collector decoder.type none", c.Name, decoder)
				}
			}
			return checkHTTPTargetTLS(t)
		},
		TargetHint: func(*model.Collector) (string, string) { return "URL", "https://host:port" },
		AnswerHint: "Paste what the target answers: the body, with its Content-Type, status and headers",
		// The files of a login and of a target's own tls block; the
		// tokens request.login keeps, and its counts (login.go).
		CheckFiles:       checkHTTPFiles,
		CodeGrant:        loginCodeGrant,
		Follow:           logins.follow,
		CloseConnections: logins.reset,
		Logins:           logins.counts,
		LoginRefreshes:   logins.refreshes,
	})
}

// httpRequester is the http request type's Requester. Its target is a URL
// (URLTarget).
type httpRequester struct{ URLTarget }

// Validate checks an http collector's request and fills in its defaults:
// the rules of a request made over HTTP, then its method, GET when left
// out and in upper case, and its pagination.
func (httpRequester) Validate(c *model.Collector) error {
	// Before the keys it refuses beside it are checked on their own.
	if err := validateFastCGI(c, httpRequest(c).FastCGI); err != nil {
		return err
	}
	if err := validateHTTPRequest(c); err != nil {
		return err
	}
	own := httpRequest(c)
	if own.Signature != nil && own.AWSSigV4 != nil {
		return errBothSignatures
	}
	if err := validateSignature(c, own.Signature); err != nil {
		return err
	}
	if err := validateSigV4(c, own.AWSSigV4); err != nil {
		return err
	}
	if own.Method == "" {
		own.Method = http.MethodGet
	}
	method, err := CheckHTTPMethod(own.Method)
	if err != nil {
		return fmt.Errorf("has unsupported method %q; %w", own.Method, err)
	}
	own.Method = method
	c.Request.Own = own
	if decoder := headUndecodable(c); decoder != "" && method == http.MethodHead {
		return fmt.Errorf("decodes with %s, which fails on an empty body, but sends method HEAD, whose answer has none, so every scrape would fail to decode it; set decoder.type to none to read only the status and the headers, or use GET", decoder)
	}
	if err := ValidateUnixSocket(c, c.Request.UnixSocket); err != nil {
		return err
	}
	if err := validatePagination(c); err != nil {
		return err
	}
	if err := validateChain(c); err != nil {
		return err
	}
	return validateStream(c)
}

// headUndecodable is the collector's decoder.type when it is one that fails
// on the empty body of a HEAD answer, json or xml, and its answer is that
// body: not a chain's, nor a FastCGI application's, which may send one. A
// paginated collector's HEAD is refused for its pagination
// (validatePagination).
func headUndecodable(c *model.Collector) string {
	own := httpRequest(c)
	if len(own.Then) > 0 || own.FastCGI != nil || own.Pagination != nil || c.Decoder.Type != "json" && c.Decoder.Type != "xml" {
		return ""
	}
	return c.Decoder.Type
}

// Fetch performs one request of an http collector.
func (httpRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides RequestOverrides, forwarded http.Header) (*HTTPResponse, error) {
	return fetchHTTP(ctx, target, c, overrides, forwarded)
}

// CheckTarget checks an http collector's target.
func (httpRequester) CheckTarget(c *model.Collector, target string, static bool) error {
	if err := checkHTTPTarget(c, target, static); err != nil {
		return err
	}
	// FastCGI carries no TLS: an https target would be sent in plaintext. A
	// bare host:port, as Prometheus's discovery hands a target over, is
	// http:// as for any http collector (normalizeTarget).
	if httpRequest(c).FastCGI != nil && !strings.HasPrefix(strings.ToLower(normalizeTarget(target)), "http://") {
		return fmt.Errorf("target %q is not an http:// URL; request.fastcgi speaks FastCGI in plaintext to the URL's host and port, so write http://host:port", target)
	}
	return nil
}

// httpKeyRules is what the configuration schema says of a http
// collector's own keys.
func httpKeyRules() map[string]map[string]any {
	rules := httpOwnKeyRules()
	maps.Copy(rules, signatureKeyRules())
	maps.Copy(rules, sigV4KeyRules())
	maps.Copy(rules, chainKeyRules())
	return rules
}

// httpOwnKeyRules are the rules of the keys but those that sign a request.
func httpOwnKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"method":                {"enum": schemarule.OptionalEnum(HTTPMethodSpellings()), "description": "HTTP method: GET, POST, PUT, PATCH, DELETE or HEAD, in upper case or lower case, and sent in upper case. Defaults to GET."},
		"body":                  {"description": "http: the request body. May contain {{param_name}} placeholders, written as |json, |number, |form, |xml or |raw: {{param_service|json}}. See docs/REQUESTS-PATH-PARAMETERS.md#in-the-body-headers-and-query."},
		"pagination":            httpPaginationRule(),
		"fastcgi":               {"description": "http: send the requests to a FastCGI application, such as PHP-FPM, in place of an HTTP server: the URL's host and port, 80 by default, or unix_socket, are where; its path is the script, SCRIPT_NAME; its query, headers and body are QUERY_STRING, HTTP_ parameters and the request's stdin. The CGI answer is read as an HTTP answer, its Status header the status. http:// targets alone; not with proxy_url, login or tls. {} sends the request as it is. See docs/REQUESTS-CONNECTIONS.md#fastcgi."},
		"fastcgi.document_root": {"description": "The absolute path of the directory the application's scripts are in, SCRIPT_FILENAME being it and the URL's path; left out, SCRIPT_FILENAME is the path, as PHP-FPM's status page asks."},
		"fastcgi.params":        {"propertyNames": map[string]any{"pattern": FastCGIParamPattern}, "description": "CGI parameters sent beside those made of the request, each in place of one of the same name, such as SCRIPT_FILENAME: /usr/share/php/status.php. No placeholder."},
		"stream":                {"description": "http: read an answer that may never end, such as server-sent events or a watch API: until messages have come, window has passed or the server ends it, and the whole messages that came are the answer. A message is an event in a text/event-stream answer, and otherwise a line. {} reads for 5s."},
		"stream.messages":       {"minimum": 0, "maximum": streamMaxMessages, "description": "Reading ends once this many messages have come, before the window has passed. No bound when left out."},
		"stream.window":         {"description": "How long the body is read, at most nine tenths of the time the scrape has left. Defaults to 5s."},
		"pagination.type":       {"enum": model.PaginationTypes, "description": "Required. How the next page is found. link: the URL of the Link header's rel=\"next\" (RFC 8288). next_url: the URL next reads from the page. cursor: the value next reads from the page, sent as the query parameter param. page: a page number in param, from start, one more each page. offset: an offset in param, from start, moved on by the items each page holds, or by size."},
		"pagination.items":      {"not": schemarule.OnlyBlanks(), "description": "Required. The jq path of the array each page holds its items in, such as .items, .data.results, or . for a page that is an array. The merged answer is the first page with this array holding the items of every page, in order."},
		"pagination.next":       {"description": "Required with type next_url and cursor, and for no other: the jq expression of the next page's URL, absolute or relative to the page's, or of its cursor, read from the page, with $headers and $status as in a rule. null, false or \"\" ends the pages."},
		"pagination.param":      {"description": "Required with type cursor, page and offset, and for no other: the query parameter the cursor, the page number or the offset is sent in. It replaces a parameter of that name in the target's query; request.query may not set it."},
		"pagination.start":      {"description": "page and offset: the first page's number, 1 when left out, or offset, 0 when left out. The first page is asked for with it; 0 numbers the pages from 0."},
		"pagination.size":       {"minimum": 0, "description": "offset: how far the offset moves from one page to the next. 0, as when left out, moves it by the number of items the page held. 0 is taken beside any type."},
		"pagination.max_pages":  {"minimum": 0, "maximum": model.MaxMaxPages, "description": "The most pages one trip fetches, the first included: from 1 to 1000, 10 when left out or 0. A trip that stops here with another page to come is answered with the pages it fetched, counted in http_exporter_pagination_max_pages_reached_total and logged."},
	}
}

// httpPaginationRule is the rule of request.pagination, matching the
// exporter (fetch.validatePagination):
//   - type and items are required, each written with something other
//     than "";
//   - next only with type next_url or cursor;
//   - param only with cursor, page or offset;
//   - start only with page or offset, and size only with offset.
//
// The schema took next, param, start and size beside any type, which the
// exporter refuses as keys of another way of paging. The exporter reads
// size into a whole number, so a size of 0 counts as left out, and is
// accepted beside any type.
func httpPaginationRule() map[string]any {
	when := func(types ...string) map[string]any {
		return map[string]any{"properties": map[string]any{"type": map[string]any{"enum": types}}, "required": []string{"type"}}
	}
	return map[string]any{
		"description": "http: fetch the further pages of a paginated answer and merge them into one JSON document, the first page with its items array holding every page's items, which the decoder and the rules read as the answer. Every page is sent the request's headers, credentials and body, and must stay on the target's scheme, host and port. The decoder is json. See docs/REQUESTS-PAGINATION.md#pagination.",
		"allOf": []any{
			schemarule.WrittenKey("type"),
			schemarule.WrittenKey("items"),
			map[string]any{"if": when(model.PaginationNextURL, model.PaginationCursor), "then": schemarule.WrittenKey("next"), "else": map[string]any{"not": schemarule.WrittenKey("next")}},
			map[string]any{"if": when(model.PaginationCursor, model.PaginationPage, model.PaginationOffset), "then": schemarule.WrittenKey("param"), "else": map[string]any{"not": schemarule.WrittenKey("param")}},
			map[string]any{"if": when(model.PaginationPage, model.PaginationOffset), "else": map[string]any{"not": map[string]any{"required": []string{"start"}}}},
			map[string]any{"if": when(model.PaginationOffset), "else": map[string]any{"properties": map[string]any{"size": map[string]any{"const": 0}}}},
		},
	}
}
