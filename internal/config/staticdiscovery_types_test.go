//go:build request_type_sip && request_type_radius && request_type_websocket && request_type_kafka && request_type_mqtt && request_type_whois && request_type_ipmi && request_type_smtp && request_type_imap && request_type_pop3 && request_type_ftp && request_type_amqp && request_type_nats && (!select_request_types || (request_type_http && request_type_ldap && request_type_snmp))

package config

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// discoveredTypes are, for each type of a host and port, a collector of it,
// the target_template its entry needs, the address a source finds, and the
// target the entry makes of it.
var discoveredTypes = []struct {
	kind, request, template, address, target string
}{
	{kind: "sip", request: "{}"},
	{kind: "radius", request: "{secret_file: SECRET, username: monitor, password_file: SECRET}"},
	{kind: "ldap", request: "{bind_dn: cn=exporter, password_file: SECRET, searches: [{name: people, base: dc=example, filter: (objectClass=person), count_only: true}]}"},
	{kind: "websocket", request: "{}", template: "ws://{{address}}/feed", target: "ws://10.0.0.7:5000/feed"},
	{kind: "kafka", request: "{}"},
	{kind: "mqtt", request: "{topics: [a/#], max_messages: 1, window: 20s}"},
	{kind: "ipmi", request: "{username: monitor, password_file: SECRET, reports: [sensors]}"},
	{kind: "snmp", request: "{community_file: SECRET, get: {up: 1.3.6.1.2.1.1.3.0}}"},
	{kind: "smtp", request: "{}"},
	{kind: "imap", request: "{username: monitor, password_file: SECRET}"},
	{kind: "pop3", request: "{username: monitor, password_file: SECRET}"},
	{kind: "ftp", request: "{root: /exports, path: q.json}"},
	{kind: "amqp", request: "{queues: [orders]}"},
	{kind: "nats", request: "{}"},
	{kind: "whois", request: "{}", address: "example.com", target: "example.com"},
}

// An entry of discovered_targets of each type of a host and port loads in
// the exporter, checked against its collector at the sample address, and
// the targets it makes of what a file_sd source found are scraped: a
// websocket entry's with the target_template that makes a ws:// URL of the
// address, a whois entry's of the domains a source lists.
func TestAnEntryOfEachTypeLoadsAndMakesTargets(t *testing.T) {
	secret := testutil.WriteFile(t, "secret", "s3cret\n")
	for _, c := range discoveredTypes {
		t.Run(c.kind, func(t *testing.T) {
			cfg := loadText(t, strings.ReplaceAll(`collectors:
  - name: c
    request: `+strings.Replace(c.request, "{", "{type: "+c.kind+", ", 1)+`
    transform: {type: jq}
    metrics: [{name: up, expression: "1"}]
`, "SECRET", secret))
			template := ""
			if c.template != "" {
				template = "\n    target_template: " + c.template
			}
			f, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", `interval: 1m
discovered_targets:
  - name: found
    collector: c`+template+`
    discovery:
      - file_sd: {files: [sd.json]}
`))
			if err == nil {
				err = ValidateStaticTargetsAgainst(f, cfg)
			}
			if err != nil {
				t.Fatal(err)
			}
			address, target := c.address, c.target
			if address == "" {
				address = "10.0.0.7:5000"
			}
			if target == "" {
				target = address
			}
			e := &f.Discovered[0]
			found := map[string][]discovery.Target{discoverySourceKey(e, &e.Sources[0]): {{Address: address}}}
			out, skipped, _ := expandDiscovered(f, found, cfg, discoveryChecks{})
			if len(skipped) != 0 || len(out.Targets) != 1 || out.Targets[0].Target != target {
				t.Errorf("targets %v, left out %v", targetNames(out), skipped)
			}
		})
	}
}
