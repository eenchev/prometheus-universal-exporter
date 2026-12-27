//go:build !select_request_types || request_type_tlscert

package config

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// The decoder's word on the value of a key the type does not take is not
// said before the key is refused, but a word on another key on the same
// line is: one line of a flow mapping holds both.
func TestAKeyOfAnotherTypeHidesNoOtherKeysMistakeOnItsLine(t *testing.T) {
	_, err := Load(testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: certs\n    request: {type: tlscert, accept_status: true, allowed_targets: {a: b}}\n    transform:\n      type: jq\n    metrics:\n      - name: days\n        expression: .certificates[0].not_after\n"))
	if err == nil || !strings.Contains(err.Error(), "line 3: expected a list") {
		t.Errorf("the timeout's mistake is not said: %v", err)
	}
}
