package ldap

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/ldaptest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// An ldap connection's phases are its first operation's: with StartTLS,
// STARTTLS's, the connection and then the handshake STARTTLS began; the
// BIND and the SEARCH after it have none.
func TestAnLDAPConnectionsPhasesAreItsFirstOperations(t *testing.T) {
	server := ldaptest.New(t)
	ldapPeople(server)
	startTLS := ldapCollector(t, func(c *model.Collector) {
		c.Request.TLS.CAFile = server.CAFile
		c.Request.StartTLS = "required"
	})
	requests := fetchtest.SpanTracedRequests(t, startTLS, server.Addr)
	var got []string
	for _, r := range requests {
		got = append(got, r.Method+":"+fetchtest.PhaseNames(t, r))
	}
	if len(got) != 3 || got[0] != "STARTTLS:connection.connect,connection.tls" || got[1] != "BIND:" || got[2] != "SEARCH:" {
		t.Errorf("phases %q", got)
	}
}

// An ldap connection that cannot be made is traced as its first operation,
// failed: with StartTLS, STARTTLS; else the bind.
func TestAnLDAPConnectionThatCannotBeMadeIsItsFirstOperationFailed(t *testing.T) {
	for want, edit := range map[string]func(*model.Collector){
		"STARTTLS": func(c *model.Collector) {
			c.Request.StartTLS = "required"
		},
		"BIND": func(*model.Collector) {},
	} {
		ctx, trace := fetch.WithRequestTrace(t.Context())
		if _, err := fetch.FetchCollector(ctx, "127.0.0.1:1", ldapCollector(t, edit), fetch.RequestOverrides{}, nil); err == nil {
			t.Fatal("a scrape of a port nothing listens on succeeded")
		}
		r := trace.Requests()
		if len(r) != 1 || r[0].Method != want || r[0].URL != "ldap://127.0.0.1:1" || !r[0].Failed || !strings.Contains(r[0].Outcome, "connecting to 127.0.0.1:1") || r[0].Duration <= 0 {
			t.Errorf("%s: traced %+v", want, r)
		}
	}
}
