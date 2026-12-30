package model

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The line a mistake is on is named, wherever the library puts it.
func TestYAMLSyntaxErrorNamesTheLine(t *testing.T) {
	long := "x:\n" + strings.Repeat("  # a comment\n\n  - name: a\n    text: |\n      b: c: d\n    list: [1,\n      2]\n    quoted: \"e\n      f\"\n", 50)
	for _, test := range []struct {
		name, text, want string
	}{
		{"a key indented less than its block", "a:\n  b: 1\n  c: 2\n  d: 3\n e: 2\nf: 1\n", "line 5: did not find expected key; this line or one above it"},
		{"a key of a list's block", "# c\n\nx:\n  - name: a\n    r: 1\n   s: 3\n", "line 6: did not find expected '-' indicator; this line or one above it"},
		{"far down", long + "  c: 1\n\n# more\n" + strings.Repeat("  - name: z\n", 40), "line 452: did not find expected '-' indicator"},
		{"on the last line", long + "  c: 1", "line 452: did not find expected '-' indicator"},
		{"text after a quote", "x:\n  r: 1\n  q: \"a\" b\n  z: 1\n", "line 3: did not find expected key; "},
		{"a placeholder unquoted", "x:\n  r: 1\n  q: {{param_x}}/foo\n  z: 1\n", "line 3: did not find expected key; "},
		{"a brace not closed", "x:\n  r: 1\n  q: {a: 1\n  z: 1\n  y: 2\n", "line 3: did not find expected ',' or '}'; the { that opens here"},
		{"a bracket not closed", "x:\n  q: [a, b\n  z: 1\n", "line 2: did not find expected ',' or ']'; the [ that opens here"},
		{"a bracket not closed on the first line", "q: [a, b\n", "line 1: did not find expected ',' or ']'"},
		{"a quote not closed", "x:\n  q: \"abc\n  z: 1\n  y: 2\n", "line 2: found unexpected end of stream; the quote"},
		{"a tab", "x:\n  r: 1\n\tq: b\n", "line 3: found a tab character that violates indentation; lines are indented with spaces"},
		{"a tab first", "x:\n\tq: b\n", "line 2: found character that cannot start any token; lines are indented with spaces"},
		{"an at sign", "q: @b\n", "line 1: found character that cannot start any token; "},
		{"a colon in a value", "x: 1\nq: a: b\n", "line 2: mapping values are not allowed in this context; a value with a colon"},
		{"an escape", "x: 1\nq: \"\\d+\"\n", "line 2: found unknown escape character; a backslash"},
		{"an escape on a quote's second line", "q: \"a\n  \\d+\"\n", "line 2: found unknown escape character; a backslash"},
		{"an alias of nothing", "x: 1\n\nq: *foo\nz: 1\n", "line 3: unknown anchor 'foo' referenced"},
		{"a key without a colon", "x: 1\nq b\nz: 1\n", "line 2: could not find expected ':'"},
		{"a control character", "x: 1\nq: a\x01b\nz: 1\n", "line 2: control characters are not allowed"},
		{"Latin-1", "x: 1\ny: 1\n# caf\xe9 au lait\nz: 1\n", "line 3: "},
		{"in a second document", "x: 1\n---\ny:\n  a: 1\n b: 2\n", "line 5: did not find expected key"},
		{"with line ends of Windows", "a:\r\n  b: 1\r\n  c: 2\r\n e: 2\r\n", "line 4: did not find expected key"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dec := yaml.NewDecoder(strings.NewReader(test.text))
			var err error
			for err == nil {
				var v any
				err = dec.Decode(&v)
			}
			if got := YAMLSyntaxError([]byte(test.text), err).Error(); !strings.HasPrefix(got, "yaml: "+test.want) {
				t.Errorf("the library's %q became %q; want yaml: %s...", err, got, test.want)
			}
		})
	}
}

// What is wrong with a document that is YAML is told as it was.
func TestYAMLSyntaxErrorLeavesOtherErrors(t *testing.T) {
	for _, text := range []string{"a: 1\na: 2\n", "x: 1\n<<: 5\n", "? [a]\n: 1\n", "a: !!int b\n"} {
		var v any
		err := yaml.Unmarshal([]byte(text), &v)
		if err == nil {
			t.Fatalf("%q was read", text)
		}
		if got := YAMLSyntaxError([]byte(text), err); got != err { //nolint:errorlint // the same error
			t.Errorf("%q: %v became %v", text, err, got)
		}
	}
	other := errors.New("yaml: line 3: did not find expected key")
	if got := YAMLSyntaxError([]byte("a: 1\n"), other); got != other { //nolint:errorlint // the same error
		t.Errorf("an error of another text became %v", got)
	}
	if got := YAMLSyntaxError([]byte("a: 1\n"), nil); got != nil {
		t.Errorf("no error became %v", got)
	}
}

// A mistake in a file of many targets is found by reading the file a few
// times, not once for each line.
func BenchmarkYAMLSyntaxError(b *testing.B) {
	var text strings.Builder
	text.WriteString("targets:\n")
	for i := range 20000 {
		fmt.Fprintf(&text, "  - name: t%d\n    collector: c\n    target: http://t%d\n", i, i)
	}
	text.WriteString("   - name: x\n")
	raw := []byte(text.String())
	var v yaml.Node
	err := yaml.Unmarshal(raw, &v)
	for b.Loop() {
		if YAMLSyntaxError(raw, err) == err { //nolint:errorlint // the same error
			b.Fatal("the line was not found")
		}
	}
}
