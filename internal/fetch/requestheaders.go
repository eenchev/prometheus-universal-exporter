package fetch

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"golang.org/x/net/http/httpguts"
)

// CheckHeaderNames refuses a header name Go would refuse to send, failing
// every scrape, and two names that are one header once canonicalised, such
// as X-Tenant and x-tenant, of which a scrape would send either, by chance.
func CheckHeaderNames(headers map[string]string) error {
	seen := map[string]string{}
	for _, name := range model.SortedKeys(headers) {
		if strings.Contains(name, "{{") {
			// A placeholder in a name is refused with its own message
			// (validateRequestTemplates).
			continue
		}
		if !httpguts.ValidHeaderFieldName(name) {
			return fmt.Errorf("%q is not a header name; a name is letters, digits and !#$%%&'*+-.^_`|~, without spaces", name)
		}
		canonical := http.CanonicalHeaderKey(name)
		if canonical == "Accept-Encoding" {
			// Go decompresses an answer only when it asked for the compression
			// itself. With this header set, it would hand the decoder the compressed
			// bytes, and the response limit would count those rather than the
			// decoded bytes. Go already asks for gzip.
			return fmt.Errorf("%q may not be set: the exporter asks for gzip itself and decompresses the answer, which it would not do with the header set", name)
		}
		if other, ok := seen[canonical]; ok {
			return fmt.Errorf("%q and %q are the same header, whose names are not case-sensitive; set it once", other, name)
		}
		seen[canonical] = name
	}
	return nil
}

// CheckHeaderValue refuses a header value with a control character other
// than tab, which Go refuses to send, failing every scrape.
func CheckHeaderValue(value string) error {
	for _, r := range value {
		if r < 0x20 && r != '\t' || r == 0x7f {
			return fmt.Errorf("has the control character %q in its value, which a header may not hold", r)
		}
	}
	return nil
}

// The reasons a header is never forwarded from a probe (UnforwardableReason).
const (
	connectionHeader = "it describes the connection to the exporter, not the request to the target"
	encodingHeader   = "the exporter asks the target for gzip itself and decompresses the answer, which it would not do with the header set; Prometheus sends Accept-Encoding: gzip on every scrape"
)

// unforwardableHeaders maps the headers a probe never forwards, whatever
// request.forward_headers lists, by canonical name, to the reason.
// Authorization has its own request.forward_authorization, Accept-Encoding is
// the exporter's to set, and the rest describe the connection to the
// exporter, not the request to the target. No Proxy- header is forwarded
// either, whatever follows the dash (UnforwardableReason).
var unforwardableHeaders = map[string]string{
	"Accept-Encoding":     encodingHeader,
	"Authorization":       "the probe's Authorization is forwarded by request.forward_authorization: true alone",
	"Connection":          connectionHeader,
	"Content-Length":      connectionHeader,
	"Host":                connectionHeader,
	"Proxy-Authenticate":  connectionHeader,
	"Proxy-Authorization": connectionHeader,
	"Te":                  connectionHeader,
	"Trailer":             connectionHeader,
	"Transfer-Encoding":   connectionHeader,
	"Upgrade":             connectionHeader,
}

// UnforwardablePrefix starts the name of every header that is never
// forwarded besides the ones listed (UnforwardableHeaderNames).
const UnforwardablePrefix = "Proxy-"

// UnforwardableReason says why the canonical header name is never forwarded
// from a probe, or returns "" when it may be. Both the probe's forwarding
// (the exporter's forwardableHeaders) and the load-time check of
// request.forward_headers (CheckForwardHeaders) use it.
func UnforwardableReason(name string) string {
	if reason, ok := unforwardableHeaders[name]; ok {
		return reason
	}
	if strings.HasPrefix(name, UnforwardablePrefix) {
		return connectionHeader
	}
	return ""
}

// UnforwardableHeaderNames returns the canonical, sorted names of the headers
// a probe never forwards, except those starting with UnforwardablePrefix.
// The schemas use it to refuse them in request.forward_headers, as the
// configuration does.
func UnforwardableHeaderNames() []string {
	return model.SortedKeys(unforwardableHeaders)
}

// lineBreakAdvice ends the message for a credential refused because of a
// control character. That character is usually the line break at the end of
// the Secret or the environment variable it came from. --config.expand-env
// keeps that line break, and the key's file form trims it.
const lineBreakAdvice = "; a line break at its end is usually one the Secret or the environment variable it came from ends with: remove it, or read the credential from a file with the key's _file form, which trims it"

// checkInlineCredentials refuses a credential, written in the configuration
// or a static target, that holds a control character other than tab. A
// bearer_token is sent as it is, in the Authorization header or the
// authorization metadata. Go refuses to send it with such a character, so
// every scrape would fail. A basic_auth username or password is sent encoded,
// but may not hold a control character either (RFC 7617); one there would
// make every scrape fail at the target instead. A username may not hold a
// colon either (CheckBasicUsername). The value itself is never shown.
func checkInlineCredentials(bearerToken string, basic *model.BasicAuth) error {
	if err := CheckHeaderValue(bearerToken); err != nil {
		return fmt.Errorf("request.bearer_token %w%s", err, lineBreakAdvice)
	}
	if basic == nil {
		return nil
	}
	for _, field := range []struct{ key, value string }{{"username", basic.Username}, {"password", basic.Password}} {
		if err := CheckHeaderValue(field.value); err != nil {
			return fmt.Errorf("request.basic_auth.%s %s, which a Basic credential may not hold%s", field.key, strings.TrimSuffix(err.Error(), ", which a header may not hold"), lineBreakAdvice)
		}
	}
	if err := CheckBasicUsername(basic.Username); err != nil {
		return fmt.Errorf("request.basic_auth.username %w", err)
	}
	return nil
}

// setRequestHeader sets a header of a request, Host included: Go sends the
// request's Host field and ignores a Host header, so a Host a collector or a
// static target sets — to reach a virtual host by an IP address, or through
// an ingress — goes there.
func setRequestHeader(req *http.Request, name, value string) {
	if strings.EqualFold(name, "Host") {
		req.Host = value
		return
	}
	req.Header.Set(name, value)
}

// hostOverride returns the Host a request is sent with instead of its URL's
// host, as fetch sets it. A static target's Host comes with the forwarded
// headers and is applied last. Otherwise it is a Host among the collector's
// rendered request.headers. It is "" when neither sets one. A probe never
// forwards Host (UnforwardableReason). A relative login.url (loginURL) and a
// next page on that virtual host (pagination.go) are sent with it too.
func hostOverride(headers map[string]string, forwarded ...http.Header) string {
	host := ""
	for name, value := range headers {
		if strings.EqualFold(name, "Host") {
			host = value
		}
	}
	if len(forwarded) > 0 {
		for name, values := range forwarded[0] {
			if strings.EqualFold(name, "Host") && len(values) > 0 {
				host = values[len(values)-1]
			}
		}
	}
	return host
}

// ReadCredentialFile reads a credential from the file at path, without the
// surrounding whitespace an editor or a Secret mount may leave. A path
// that is a reference to a secret store, secret://store/path#field, is
// read from the store instead, or from what the store answered a while ago
// (secretstore.go).
func ReadCredentialFile(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path is empty")
	}
	if IsSecretReference(path) {
		return readSecret(path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// RequiredCredential reads the credential file that key, such as
// request.password_file, names. An empty file is a failure: a collector that
// names one never means a login without what it holds.
func RequiredCredential(key, path string) (string, error) {
	value, err := ReadCredentialFile(path)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", key, err)
	}
	if value == "" {
		return "", fmt.Errorf("%s %s is empty", key, path)
	}
	return value, nil
}
