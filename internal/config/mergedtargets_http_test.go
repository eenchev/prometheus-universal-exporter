//go:build !select_request_types || request_type_http

package config

import (
	"strings"
	"testing"
)

// What every discovered target is read with are the file's other keys, and
// not the targets, when one merge key brings in all of them.
func TestDiscoveredTargetsMayBeMergedIn(t *testing.T) {
	f, err := ParseStaticTargets("static.yaml", []byte(`x-all: &all
  interval: 30s
  targets:
    - {collector: demo, target: http://a}
  discovered_targets:
    - name: found
      collector: demo
      target_template: "http://{{address}}"
      discovery: [{file_sd: {files: [found.json]}}]
<<: *all
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Discovered) != 1 || strings.TrimSpace(f.Discovered[0].Head) != "interval: 30s" {
		t.Errorf("the entries are %+v", f.Discovered)
	}
}
