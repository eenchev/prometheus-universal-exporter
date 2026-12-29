package fetch

import (
	"fmt"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// CheckTargetTLS checks a static target's own tls block as the collector's
// is checked. For a redis, ldap, tcp, sql, grpc, http or graphite collector
// it replaces the collector's whole block. A client certificate needs both
// its files, and server_name is a host's name. Its values take no
// placeholder, as no value of a target's own does: there is no probe to fill one.
func CheckTargetTLS(t *model.StaticTarget) error {
	s := t.Request.TLS
	if s == nil {
		return nil
	}
	for _, key := range []struct{ name, value string }{{"ca_file", s.CAFile}, {"cert_file", s.CertFile}, {"key_file", s.KeyFile}, {"server_name", s.ServerName}} {
		if strings.Contains(key.value, "{{") {
			return fmt.Errorf("request.tls.%s %q has a placeholder; a static target's tls block is used as it is written, with no probe to fill one, so write the value out", key.name, key.value)
		}
	}
	return CheckTLSBlock(*s)
}
