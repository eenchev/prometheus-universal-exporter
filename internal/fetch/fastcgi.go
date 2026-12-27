//go:build !select_request_types || request_type_http

package fetch

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fastcgi"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// An http collector may speak FastCGI to its target instead of HTTP, with
// request.fastcgi. This covers PHP-FPM's status and ping pages, which
// PHP-FPM serves only on its FastCGI port or socket, and any other FastCGI
// application.
//
// The request is still written like an http collector's (URL, method,
// headers and body) and is sent as a FastCGI responder's request
// (internal/fetch/fastcgi):
//   - the URL's host and port, or request.unix_socket, is where it is sent;
//   - its path is the script's name, SCRIPT_NAME, and with document_root
//     before it, the script's file, SCRIPT_FILENAME;
//   - its query is QUERY_STRING, its headers are HTTP_ parameters, and its
//     body is FCGI_STDIN.
//
// The application's answer is a CGI response, read like an HTTP answer. Its
// Status header is the status (200 without one), and its other headers and
// body are the answer's. So every decoder, rule, retry and redirect reads
// it as an HTTP answer.
//
// The client is the http.Transport's own for the http scheme, registered on
// the transports of FastCGI collectors (fastcgi.Transport). So a request
// goes through the transport's dialer, including the target policy's, and
// every part of the http type above it is unchanged. Each request has its
// own connection, which the application closes once it has answered, as an
// unset FCGI_KEEP_CONN asks. A kept connection would need its own pool, and
// a status page is asked for once per scrape. The first 4 KiB of a
// request's stderr (such as what PHP-FPM says of a script it could not
// find) is handed to the rules as the answer's X-Fastcgi-Stderr header.

// FastCGIConfig is request.fastcgi. It holds the directory the script's
// file is named in (SCRIPT_FILENAME is it plus the URL's path), and
// parameters sent beside those made from the request. Each replaces one of
// theirs with the same name.
type FastCGIConfig struct {
	DocumentRoot string            `yaml:"document_root,omitempty"`
	Params       map[string]string `yaml:"params,omitempty"`
}

// fastcgiParamName is what a parameter of request.fastcgi.params is
// named: a CGI meta-variable's name, as RFC 3875 writes them.
var fastcgiParamName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// FastCGIParamPattern is fastcgiParamName, for the schema.
const FastCGIParamPattern = `^[A-Za-z_][A-Za-z0-9_]*$`

// validateFastCGI checks request.fastcgi when the configuration loads:
//   - The request goes to a FastCGI application, so a proxy (which speaks
//     HTTP), a login (which is HTTP's) and TLS (which FastCGI is not carried
//     in) are refused with it.
//   - document_root is an absolute path, or left out.
//   - A parameter has a CGI meta-variable's name and no control character
//     in its value. Such a character would not end the record the parameter
//     is read from any sooner, but would say what the configuration did not.
//
// No key of it holds a placeholder: the script is the configuration's,
// never a probe's.
func validateFastCGI(c *model.Collector, f *FastCGIConfig) error {
	if f == nil {
		return nil
	}
	switch {
	case c.Request.ProxyURL != "" || c.Request.ProxyBasicAuth != nil || c.Request.ProxyResolve != "":
		return fmt.Errorf("collector %q sets request.fastcgi and request.proxy_url, proxy_basic_auth or proxy_resolve; a FastCGI request goes to the application, never through an HTTP proxy, so leave the proxy keys out", c.Name)
	case c.Request.Login != nil:
		return fmt.Errorf("collector %q sets request.fastcgi and request.login; a login is an HTTP request of its own, which a FastCGI application does not answer, so leave login out", c.Name)
	case c.Request.TLS != model.TLSConfig{}:
		return fmt.Errorf("collector %q sets request.fastcgi and request.tls; FastCGI is spoken in plaintext, on a port or a Unix socket of the application's, so leave tls out", c.Name)
	case strings.Contains(f.DocumentRoot, "{{"):
		return fmt.Errorf("collector %q request.fastcgi.document_root has a placeholder; the script is the configuration's alone", c.Name)
	case f.DocumentRoot != "" && !strings.HasPrefix(f.DocumentRoot, "/"):
		return fmt.Errorf("collector %q request.fastcgi.document_root %q is not an absolute path; write the directory the application's scripts are in, such as /var/www/html, or leave it out", c.Name, f.DocumentRoot)
	}
	for name, value := range f.Params {
		switch {
		case !fastcgiParamName.MatchString(name):
			return fmt.Errorf("collector %q request.fastcgi.params %q is not a CGI variable's name; write letters, digits and _, not starting with a digit, such as SERVER_NAME", c.Name, name)
		case strings.Contains(value, "{{"):
			return fmt.Errorf("collector %q request.fastcgi.params.%s has a placeholder; the parameters are the configuration's alone", c.Name, name)
		case strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0:
			return fmt.Errorf("collector %q request.fastcgi.params.%s has a control character in it, almost always the line break an environment variable ended with", c.Name, name)
		}
	}
	return nil
}

// fastcgiKey writes request.fastcgi as one comparable value, its part of
// the transport's settings (TransportSettings.fastcgi). It is "" for none.
// Otherwise it is the document root and the parameters in the order of
// their names, each after a NUL, which neither may hold.
func fastcgiKey(f *FastCGIConfig) string {
	if f == nil {
		return ""
	}
	var key strings.Builder
	key.WriteString("fcgi\x00")
	key.WriteString(f.DocumentRoot)
	names := make([]string, 0, len(f.Params))
	for name := range f.Params {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		key.WriteString("\x00")
		key.WriteString(name)
		key.WriteString("=")
		key.WriteString(f.Params[name])
	}
	return key.String()
}

// parseFastCGIKey is fastcgiKey read back.
func parseFastCGIKey(key string) *FastCGIConfig {
	parts := strings.Split(key, "\x00")
	f := &FastCGIConfig{DocumentRoot: parts[1], Params: map[string]string{}}
	for _, part := range parts[2:] {
		name, value, _ := strings.Cut(part, "=")
		f.Params[name] = value
	}
	return f
}

func init() {
	collectorFastCGI = func(c *model.Collector) string { return fastcgiKey(httpRequest(c).FastCGI) }
	registerFastCGI = func(t *http.Transport, key string, dial func(ctx context.Context, network, address string) (net.Conn, error)) {
		f := parseFastCGIKey(key)
		t.RegisterProtocol("http", &fastcgi.Transport{DocumentRoot: f.DocumentRoot, Params: f.Params, Dial: dial})
		// A redirect to https would leave FastCGI for an HTTPS request to
		// whatever host it names, which the collector never asked to
		// speak HTTP to: it fails instead.
		t.RegisterProtocol("https", fastcgi.NoHTTPS{})
	}
}
