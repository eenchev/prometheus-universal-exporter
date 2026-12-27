//go:build request_type_sip && request_type_radius && request_type_websocket && request_type_kafka && request_type_mqtt && request_type_whois && request_type_ipmi && request_type_smtp && request_type_imap && request_type_pop3 && request_type_ftp && request_type_amqp && request_type_nats && (!select_request_types || (request_type_ldap && request_type_snmp))

package allocator

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The allocator, built with the types of a host and port as the exporters
// it serves are, takes a discovered_targets entry, shard_key: address
// among them, and a probe job of each, both of file_sd sources, and makes
// targets of the addresses found: a websocket one's with the
// target_template that makes a ws:// URL, a whois one's of the domains a
// source lists.
func TestTheAllocatorDiscoversTargetsOfEachType(t *testing.T) {
	for _, c := range []struct {
		kind, request, template, address, target string
	}{
		{kind: "sip", request: "{}"},
		{kind: "radius", request: "{secret_file: MISSING/secret, username: monitor, password_file: MISSING/password}"},
		{kind: "ldap", request: "{bind_dn: cn=exporter, password_file: MISSING/password, searches: [{name: people, base: dc=example, filter: (objectClass=person), count_only: true}]}"},
		{kind: "websocket", request: "{}", template: "ws://{{address}}/feed", target: "ws://10.0.0.7:5000/feed"},
		{kind: "kafka", request: "{}"},
		{kind: "mqtt", request: "{topics: [a/#], max_messages: 1, window: 20s}"},
		{kind: "ipmi", request: "{username: monitor, password_file: MISSING/password, reports: [sensors]}"},
		{kind: "snmp", request: "{community_file: MISSING/community, get: {up: 1.3.6.1.2.1.1.3.0}}"},
		{kind: "smtp", request: "{}"},
		{kind: "imap", request: "{username: monitor, password_file: MISSING/password}"},
		{kind: "pop3", request: "{username: monitor, password_file: MISSING/password}"},
		{kind: "ftp", request: "{root: /exports, path: q.json}"},
		{kind: "amqp", request: "{queues: [orders]}"},
		{kind: "nats", request: "{}"},
		{kind: "whois", request: "{}", address: "example.com", target: "example.com"},
	} {
		t.Run(c.kind, func(t *testing.T) {
			dir := t.TempDir()
			template := ""
			if c.template != "" {
				template = "\n    target_template: " + c.template
			}
			p := Paths{
				Config: testutil.WriteIn(t, dir, "main.yaml", strings.ReplaceAll(`collectors:
  - name: c
    request: `+strings.Replace(c.request, "{", "{type: "+c.kind+", ", 1)+`
    transform: {type: jq}
    metrics: [{name: up, expression: "1"}]
`, "MISSING", dir+"/mounted-on-the-replicas")),
				StaticTargets: testutil.WriteIn(t, dir, "targets.yaml", `interval: 1m
discovered_targets:
  - name: found
    collector: c
    shard_key: address`+template+`
    discovery:
      - file_sd: {files: [sd.json]}
`),
				ProbeTargets: testutil.WriteIn(t, dir, "probes.yaml", `probe_jobs:
  - name: probed
    collector: c`+template+`
    discovery:
      - file_sd: {files: [sd.json]}
`),
			}
			in, err := LoadInputs(p)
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
			found := sourcesFound{targets: map[string][]discovered{}}
			for _, s := range in.discoverySources() {
				found.targets[s.key] = []discovered{{Address: address}}
			}
			out, skipped, _ := in.expand(found, nil)
			if len(skipped) != 0 || len(out.Targets.Targets) != 1 || out.Targets.Targets[0].Target != target {
				t.Errorf("static targets %+v, left out %v", out.Targets.Targets, skipped)
			}
			if jobs := out.Probes.Jobs; len(jobs) != 1 || strings.Join(jobs[0].Targets, " ") != target {
				t.Errorf("probe jobs %+v", jobs)
			}
		})
	}
}
