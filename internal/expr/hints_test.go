package expr

import (
	"strings"
	"testing"
)

// A mistake whose message says little of it is told with what is behind it.
func TestMistakesInExpressionsAreExplained(t *testing.T) {
	for expression, want := range map[string]string{
		".node.free-space":        `function not defined: space/0; a key with a dash in it is written in quotes, as .["free-space"]`,
		".a | .x-forwarded-for":   `; a key with a dash in it is written in quotes, as .["x-forwarded-for"]`,
		".used - reserved":        "function not defined: reserved/0",
		".a | nosuch":             "function not defined: nosuch/0",
		"$timing":                 "variable not defined: $timing",
		`.["free-space"] - other`: "function not defined: other/0",
	} {
		_, err := CompileJQ(expression)
		_, told := CompileJQTold(expression, func(string, any) {})
		if err == nil || told == nil || err.Error() != told.Error() {
			t.Fatalf("%s: %v, and on the debug page %v", expression, err, told)
		}
		if !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: %v, want %s", expression, err, want)
		}
	}
	for _, expression := range []string{"//a[", "1 +", "//a/@"} {
		if _, err := CompileXPath(expression, nil); err == nil || !strings.HasSuffix(err.Error(), "as when it ends too soon") {
			t.Errorf("%s: %v", expression, err)
		}
	}
}
