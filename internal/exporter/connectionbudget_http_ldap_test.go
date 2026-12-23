//go:build (linux || darwin) && (!select_request_types || (request_type_http && request_type_ldap))

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/ldaptest"
)

func init() {
	budgetKinds = append(budgetKinds, func(t *testing.T) []*budgetKind {
		t.Helper()
		server := ldaptest.New(t)
		server.AddEntry(ldaptest.Entry{DN: "dc=example,dc=org", Attributes: map[string][]string{"objectClass": {"domain"}}})
		return []*budgetKind{{
			name: "ldap", held: newHeldAnswers(), byRelay: true,
			request: "type: ldap\n      keep_connection: true\n      idle_timeout: 100REVs\n      searches: [{name: all, base: 'dc=example,dc=org', count_only: true}]",
			metric:  "expression: .searches.all.count", series: "ldap_value 1", server: server.Addr,
		}}
	})
}
