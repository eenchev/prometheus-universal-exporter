package transform

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// missing-help names the place the help is set in: the rule, the script or
// the derived entry that makes the metric.
func TestMissingHelpSaysWhereToSetIt(t *testing.T) {
	for _, tc := range []struct{ transform, metric, want string }{
		{"jq", "made", "set the rule's description"},
		{"python", "made", "give it a help in the script"},
		{"jq", "average", "set the derived entry's description"},
		{"python", "average", "set the derived entry's description"},
	} {
		c := model.Collector{Name: "app", Transform: model.TransformConfig{Type: tc.transform}, Derived: []model.DerivedRule{{Name: "average"}}}
		if got := lintMissingHelp(&c, tc.metric).Message; !strings.HasSuffix(got, tc.want) {
			t.Errorf("%s, %s: %q does not end in %q", tc.transform, tc.metric, got, tc.want)
		}
	}
}
