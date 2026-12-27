//go:build request_type_whois

package exporter

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A whois collector's probe gives the series its jq rules read from the
// document of the registration, the expiry as a timestamp with the registrar
// as a label and a label value filled from the probe; the verbose
// self-metrics label the scrape with whois:// and the domain; and a python
// transform reads the document as data.
func TestAWhoisCollectorProbe(t *testing.T) {
	stub := testutil.NewTCPStub(t, func(conn net.Conn) {
		question, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil || strings.TrimSpace(question) != "example.test" {
			_, _ = fmt.Fprint(conn, "No match for domain.\r\n")
			return
		}
		_, _ = fmt.Fprint(conn, "Domain Name: EXAMPLE.TEST\r\nRegistrar: Example Registrar\r\nRegistry Expiry Date: 2027-08-13T04:00:00Z\r\nName Server: NS1.EXAMPLE.TEST\r\nName Server: NS2.EXAMPLE.TEST\r\n")
	})
	server := labelServer(t, `web:
  self_metrics:
    groups: {details: true, python: true, histograms: true, answers: true, per_request: true}
collectors:
  - name: domain
    request:
      type: whois
      server: `+stub.Addr+`
    transform:
      type: jq
    metrics:
      - name: domain_expiry_timestamp_seconds
        expression: .expires_timestamp_seconds
        labels:
          - name: registrar
            expression: .registrar
          - name: owner
            value: "{{param_owner}}"
      - name: domain_registered
        expression: .registered
      - name: domain_name_servers
        expression: .name_servers | length
  - name: domainpy
    request:
      type: whois
      server: `+stub.Addr+`
    transform:
      type: python
      script: |
        metric(name="domain_registered", type="gauge", value=1 if data["registered"] else 0, labels={"domain": data["domain"]})
    metrics: []
`)
	checkTypeProbe(t, server, typeProbe{
		query:     "/probe?collector=domain&param_owner=web&target=example.test",
		series:    `domain_expiry_timestamp_seconds{owner="web",registrar="Example Registrar"} 1.8181296e+09` + "\n" + `domain_name_servers 2` + "\n" + `domain_registered 1`,
		refused:   "/probe?collector=domain&param_owner=web&target=https://example.test",
		refusedAs: "a target that is no domain",
		scrape:    `http_exporter_scrapes_total{collector="domain",http_method="QUERY",url="whois://example.test"} 1`,
		present:   []string{`http_exporter_whois_referrals_followed_total{collector="domain"}`},
	})
	checkPythonProbe(t, server, "/probe?collector=domainpy&target=other.test", `domain_registered{domain="other.test"} 0`)
}
