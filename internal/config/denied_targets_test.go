//go:build !select_request_types

package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The configuration's denied_targets are added to the denied_targets of
// every collector whose target is a host, after its own, and of one written
// on the Collectors page; an s3file collector's lists name buckets and are left
// alone. An entry that is none a list takes stops the load, naming the key.
// The types are the default build's.
func TestTheConfigurationsDeniedTargetsHoldEveryCollector(t *testing.T) {
	rule := "    transform: {type: jq}\n    metrics: [{name: v, expression: .v}]\n"
	cfg := loadText(t, "denied_targets: [10.0.0.0/8, \"*.internal\"]\ncollectors:\n"+
		"  - name: api\n    request: {type: http, denied_targets: [192.0.2.1, 10.0.0.0/8]}\n"+rule+
		"  - name: certs\n    request: {type: tlscert}\n"+rule+
		"  - name: bucket\n    request: {type: s3file, root: /exports, path: status.json}\n    decoder: {type: json}\n"+rule)
	for name, want := range map[string][]string{
		"api":    {"192.0.2.1", "10.0.0.0/8", "*.internal"},
		"certs":  {"10.0.0.0/8", "*.internal"},
		"bucket": nil,
	} {
		for _, c := range cfg.Collectors {
			if c.Name == name && !slices.Equal(c.Request.DeniedTargets, want) {
				t.Errorf("%s: denied_targets %q, want %q", name, c.Request.DeniedTargets, want)
			}
		}
	}
	parsed, err := ParseCollector([]byte("name: pasted\nrequest: {type: http}\ntransform: {type: jq}\nmetrics: [{name: v, expression: .v}]\n"), nil, WithDeniedTargets(cfg.DeniedTargets))
	if err != nil || !slices.Equal(parsed.Collectors[0].Request.DeniedTargets, cfg.DeniedTargets) {
		t.Errorf("a collector of the Collectors page: %v, %q", err, parsed.Collectors[0].Request.DeniedTargets)
	}
	_, err = Load(testutil.WriteFile(t, "config.yaml", "denied_targets: [\"http://10.0.0.1/\"]\ncollectors:\n  - name: api\n    request: {type: http}\n"+rule))
	if err == nil || !strings.Contains(err.Error(), `denied_targets entry "http://10.0.0.1/" is not a CIDR network`) || strings.Contains(err.Error(), "request.denied_targets") {
		t.Errorf("a bad entry: %v", err)
	}
}
