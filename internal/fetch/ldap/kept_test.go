package ldap

import (
	"os"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/fetchtest"
	"github.com/eenchev/prometheus-universal-exporter/internal/ldaptest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

const keptDN = "cn=exporter,dc=example,dc=org"

// With keep_connection scrapes share a connection bound once, over StartTLS
// and ldaps:// too, with paged searches, and a changed password binds again.
func TestAKeptLDAPConnection(t *testing.T) {
	plain, secured := ldaptest.New(t), ldaptest.NewTLS(t)
	for name, tc := range map[string]struct {
		server *ldaptest.Server
		scheme string
		edit   func(*model.Collector)
	}{
		"ldap": {plain, "ldap://", func(*model.Collector) {}},
		"start_tls": {plain, "ldap://", func(c *model.Collector) {
			c.Request.TLS.CAFile = plain.CAFile
			testutil.EditCollectorOwn(c, func(r *LDAPConfig) { r.StartTLS = true })
		}},
		"ldaps": {secured, "ldaps://", func(c *model.Collector) { c.Request.TLS.CAFile = secured.CAFile }},
	} {
		t.Run(name, func(t *testing.T) {
			ldapPeople(tc.server)
			tc.server.AddAccount(keptDN, "s3cret")
			c := ldapCollector(t, tc.edit, func(c *model.Collector) {
				c.Request.KeepConnection, c.Request.PasswordFile = true, testutil.WriteFile(t, "password", "s3cret")
				testutil.EditCollectorOwn(c, func(r *LDAPConfig) { r.BindDN = keptDN })
			})
			kept := fetchtest.Kept{Collector: c, Server: tc.server.Addr, Target: func(addr string) string { return tc.scheme + addr }}
			fetchtest.CheckKept(t, kept)
			// The connections of the scrapes so far were taken leave of, which
			// the server may only be about to read.
			testutil.WaitFor(t, "the connections so far to end", func() bool { return tc.server.Open() == 0 })
			before := len(tc.server.Requests())
			fetchtest.CheckKeptLogin(t, kept, func() {
				if err := os.WriteFile(c.Request.PasswordFile, []byte("another"), 0o600); err != nil {
					t.Fatal(err)
				}
				tc.server.AddAccount(keptDN, "another")
			})
			fetch.CloseConnections()
			asked := func(op string) (n int) {
				for _, r := range tc.server.Requests()[before:] {
					if r.Op == op {
						n++
					}
				}
				return n
			}
			testutil.WaitFor(t, "two unbinds", func() bool { return asked("UNBIND") == 2 })
			if n := asked("BIND"); n != 2 {
				t.Errorf("four scrapes with two passwords bound %d times, want 2", n)
			}
			fetchtest.CheckKeptFields(t, *c)
		})
	}
}

// A reload keeps the connection of a static target's own account, which
// its bind_dn is part of.
func TestAKeptLDAPConnectionOfAStaticTargetsAccount(t *testing.T) {
	t.Cleanup(fetch.CloseConnections)
	server := ldaptest.New(t)
	ldapPeople(server)
	server.AddAccount(keptDN, "s3cret")
	c := ldapCollector(t, func(c *model.Collector) { c.Request.KeepConnection = true })
	target := model.StaticTarget{Collector: c.Name, Target: server.Addr}
	target.Request.BindDN, target.Request.PasswordFile = keptDN, testutil.WriteFile(t, "password", "s3cret")
	for range 2 {
		fetch.FollowConfiguration([]model.Collector{*c}, []model.StaticTarget{target})
		if _, err := fetch.FetchCollector(t.Context(), server.Addr, c, fetch.TargetOverrides(&target), nil); err != nil {
			t.Fatal(err)
		}
	}
	if open, made := fetch.CollectorConnections(fetch.RequestTypeLDAP, c.Name); open != 1 || made != 1 {
		t.Errorf("%d connections open and %d made over a reload, want 1 and 1", open, made)
	}
	fetch.FollowConfiguration([]model.Collector{*c}, nil)
	testutil.WaitFor(t, "the connection of a target that is gone to close", func() bool {
		open, _ := fetch.CollectorConnections(fetch.RequestTypeLDAP, c.Name)
		return open == 0
	})
}
