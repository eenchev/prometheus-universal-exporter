package fetch

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"golang.org/x/net/http/httpguts"
)

// Rules for the credential, header forwarding and TLS keys, for the types
// that reach a server: http and graphite, which send credentials as an
// Authorization header, and grpc, which sends them as the authorization
// metadata. localfile reaches no server, so a build with only it leaves them
// out.

// ValidateCredentials refuses credential keys that contradict each other.
func ValidateCredentials(x *model.Collector) error {
	if x.Request.BearerToken != "" && x.Request.BearerTokenFile != "" {
		return errors.New("cannot set both request.bearer_token and request.bearer_token_file")
	}
	if err := CheckBasicAuth(x.Request.BasicAuth); err != nil {
		return err
	}
	if x.Request.BasicAuth != nil && (x.Request.BearerToken != "" || x.Request.BearerTokenFile != "") {
		return errors.New("cannot configure basic and bearer authentication together")
	}
	if err := checkInlineCredentials(x.Request.BearerToken, x.Request.BasicAuth); err != nil {
		return err
	}
	return nil
}

// CheckTLSSettings refuses, when the configuration loads, a tls block that
// could never make a connection: a client certificate without its key, or a
// key without its certificate. The files themselves are read at the first
// request, since a mounted Secret may be replaced after the exporter starts.
func CheckTLSSettings(t model.TLSConfig) error {
	if err := CheckClientTLSKeys(t); err != nil {
		return fmt.Errorf("request.tls %w", err)
	}
	return nil
}

// CheckTLSBlock is CheckTLSSettings for the types that verify the server's
// certificate against tls.server_name themselves: the name is a host's.
func CheckTLSBlock(t model.TLSConfig) error {
	if err := CheckTLSSettings(t); err != nil {
		return err
	}
	if t.ServerName != "" {
		if _, err := CanonicalHost(t.ServerName); err != nil {
			return fmt.Errorf("request.tls.server_name %q: %w", t.ServerName, err)
		}
	}
	return nil
}

// CheckForwardHeaders refuses an entry of request.forward_headers that would
// never be forwarded. That is an entry that is not a header name, with or
// without blanks around it (a probe's forwarding trims them), or one of the
// headers a probe never forwards (UnforwardableReason). Either was accepted
// before, and the listed header silently never reached the target.
func CheckForwardHeaders(names []string) error {
	for _, written := range names {
		name := strings.TrimSpace(written)
		if !httpguts.ValidHeaderFieldName(name) {
			return fmt.Errorf("request.forward_headers has %q, which is not a header name; a name is letters, digits and !#$%%&'*+-.^_`|~, without spaces", written)
		}
		if reason := UnforwardableReason(http.CanonicalHeaderKey(name)); reason != "" {
			return fmt.Errorf("request.forward_headers has %q, which is never forwarded: %s", written, reason)
		}
	}
	return nil
}
