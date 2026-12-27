package ldap

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// An ldap static target's own account and tls block are checked as the
// collector's are: a bind_dn comes with the target's password_file, a
// password_file alone is the collector's bind_dn's, refused for a
// collector that binds anonymously, a bind_dn is a DN, a password_file is
// not blanks alone, a client certificate needs both files, and an ldap://
// target asks for plaintext, which its own tls block contradicts unless
// the collector begins TLS with starttls. None of them takes a
// placeholder, and username is another type's. The label of a target with
// its own block is ldaps://.
func TestAnLDAPStaticTargetsAccountAndTLSAreChecked(t *testing.T) {
	c := ldapCollector(t, func(c *model.Collector) {
		c.Request.PasswordFile = "/secrets/exporter"
		testutil.EditCollectorOwn(c, func(r *LDAPConfig) { r.BindDN = "cn=exporter,dc=example,dc=org" })
	})
	ca := &model.TLSConfig{CAFile: "/ca.pem", Set: true}
	testutil.CheckTargetRequests(t, c.Name, func(s *model.StaticTarget) error { return fetch.CheckTargetRequest(s, c) }, map[string]testutil.TargetCase{
		"an account and a tls block": {Target: "ldaps://dir.internal", Request: model.TargetRequestConfig{BindDN: "cn=tenant,dc=example,dc=org", PasswordFile: "/secrets/tenant", TLS: ca}, Want: ""},
		"a tls block alone":          {Target: "dir.internal", Request: model.TargetRequestConfig{TLS: ca}, Want: ""},
		"a bind_dn alone":            {Target: "dir.internal", Request: model.TargetRequestConfig{BindDN: "cn=tenant,dc=example,dc=org"}, Want: "sets request.bind_dn without request.password_file"},
		"a password file alone":      {Target: "dir.internal", Request: model.TargetRequestConfig{PasswordFile: "/secrets/tenant"}, Want: ""},
		"a bind_dn that is no DN":    {Target: "dir.internal", Request: model.TargetRequestConfig{BindDN: "tenant", PasswordFile: "/p"}, Want: `request.bind_dn "tenant" is not a DN`},
		"a bind_dn of blanks":        {Target: "dir.internal", Request: model.TargetRequestConfig{BindDN: "  ", PasswordFile: "/p"}, Want: "request.bind_dn is blanks alone"},
		"a password file of blanks":  {Target: "dir.internal", Request: model.TargetRequestConfig{BindDN: "cn=a", PasswordFile: " "}, Want: "request.password_file is blanks alone"},
		"a placeholder in the DN":    {Target: "dir.internal", Request: model.TargetRequestConfig{BindDN: "cn={{param_user}}", PasswordFile: "/p"}, Want: "has a placeholder"},
		"half a client certificate":  {Target: "dir.internal", Request: model.TargetRequestConfig{TLS: &model.TLSConfig{KeyFile: "/k.pem", Set: true}}, Want: "only one of cert_file and key_file"},
		"ldap:// with its own tls":   {Target: "ldap://dir.internal", Request: model.TargetRequestConfig{TLS: ca}, Want: "asks for plaintext with ldap://, but sets request.tls of its own"},
		"a redis account":            {Target: "dir.internal", Request: model.TargetRequestConfig{Username: "tenant", PasswordFile: "/p"}, Want: "sets request.username, which does not apply"},
	})
	startTLS := ldapCollector(t, func(c *model.Collector) { c.Request.StartTLS = "required" })
	testutil.CheckTargetRequests(t, startTLS.Name, func(s *model.StaticTarget) error { return fetch.CheckTargetRequest(s, startTLS) }, map[string]testutil.TargetCase{
		"ldap:// with its own tls and starttls":      {Target: "ldap://dir.internal", Request: model.TargetRequestConfig{TLS: ca}, Want: ""},
		"a password file alone, binding anonymously": {Target: "dir.internal", Request: model.TargetRequestConfig{PasswordFile: "/secrets/tenant"}, Want: `sets request.password_file without request.bind_dn, and collector "directory" binds anonymously`},
	})
	target := &model.StaticTarget{Name: "x", Collector: c.Name, Target: "dir.internal", Request: model.TargetRequestConfig{TLS: ca}}
	if label, err := fetch.RequestLabelFor(target.Target, c, fetch.TargetOverrides(target)); err != nil || label != "ldaps://dir.internal:636" {
		t.Errorf("the label of a target with its own tls block: %q, %v", label, err)
	}
}

// --dry-run reads an ldap static target's own password and tls files, as
// a scrape of it would, under the target's name.
func TestAnLDAPStaticTargetsFilesAreReadByTheDryRun(t *testing.T) {
	c := ldapCollector(t, func(c *model.Collector) {
		c.Request.PasswordFile = "/missing/collector"
		testutil.EditCollectorOwn(c, func(r *LDAPConfig) { r.BindDN = "cn=exporter,dc=example,dc=org" })
	})
	testutil.CheckTargetFilesAreRead(t, c.Name, true, func(file string) model.TargetRequestConfig {
		return model.TargetRequestConfig{BindDN: "cn=x", PasswordFile: file}
	}, func(s *model.StaticTarget) []string { return fetch.FileWarnings(c, s) })
}
