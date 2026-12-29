//go:build !select_request_types || request_type_http

package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// What a reload's static targets are followed with is in place from the
// start: the caches of something for each target have room for them all
// before the first reload.
func TestTheStaticTargetsTheExporterStartsWithHaveTheirRoom(t *testing.T) {
	collectors := `collectors:
  - name: up
    request: {type: http}
    decoder: {type: json}
    transform: {type: jq}
    metrics:
      - name: up_value
        expression: .up
`
	targets := `interval: 1h
targets:
  - {name: a, collector: up, target: "http://a.invalid"}
  - {name: b, collector: up, target: "http://b.invalid"}
  - {name: c, collector: up, target: "http://c.invalid"}
`
	server := staticServerFromFiles(t, t.TempDir(), collectors, targets)
	if n := fetch.StaticTargets(); n != 3 {
		t.Errorf("the request types have room for %d static targets, want 3", n)
	}
	if n := server.backoffs.statics; n != 3 {
		t.Errorf("the backoffs have room for %d static targets, want 3", n)
	}
	if n := server.lastSuccesses.statics; n != 3 {
		t.Errorf("the last successes have room for %d static targets, want 3", n)
	}
}
