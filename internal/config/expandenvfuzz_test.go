package config

import (
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// fuzzScalars are the kinds and values of a document's nodes in order, its
// scalars' values as expand makes them.
func fuzzScalars(n *yaml.Node, expand func(string) string, out *[]string) {
	value := ""
	if n.Kind == yaml.ScalarNode {
		value = expand(n.Value)
	}
	*out = append(*out, string(rune('0'+n.Kind))+value)
	if n.Kind != yaml.AliasNode {
		for _, child := range n.Content {
			fuzzScalars(child, expand, out)
		}
	}
}

// FuzzExpandEnvironmentWritesWhatTheValuesHold holds expandEnvironment to
// any document and any value of the variable it names: it expands the
// document or refuses it, never panicking, and a document it expands reads
// as the document did, each reference in a value replaced by the
// variable's value and each $$ by $
// (go test -run=^$ -fuzz=FuzzExpandEnvironmentWritesWhatTheValuesHold ./internal/config).
func FuzzExpandEnvironmentWritesWhatTheValuesHold(f *testing.F) {
	for _, seed := range []string{
		"a: ${FUZZ_V}\n", "a: 'x ${FUZZ_V} $$'\n", "a: [${FUZZ_V}, b]\n", "k: {h: Bearer ${FUZZ_V}}\n", "${FUZZ_V}: 1\n",
		"a: |\n  line ${FUZZ_V}\n  two\n", "a: &x ${FUZZ_V}\nb: *x\n", "a: \"q\\\"${FUZZ_V}\"\n", "- ${FUZZ_V}\n- >-\n  ${FUZZ_V}\n",
	} {
		f.Add(seed, "v")
		f.Add(seed, "a: #b\n'\"")
		f.Add(seed, "\f")
	}
	f.Add(">\n ${FUZZ_V}", "\f")
	f.Fuzz(func(t *testing.T, document, value string) {
		// A variable's value is text, which a YAML document holds.
		if strings.ContainsRune(value, 0) || !utf8.ValidString(value) || strings.Contains(document, "x-") || strings.Contains(document, "---") {
			return
		}
		t.Setenv("FUZZ_V", value)
		out, err := expandEnvironment("fuzz.yml", []byte(document), "--config.expand-env")
		if err != nil {
			return
		}
		var before, after yaml.Node
		if yaml.Unmarshal([]byte(document), &before) != nil {
			return
		}
		if err := yaml.Unmarshal(out, &after); err != nil {
			t.Fatalf("%q with %q expands to %q, which is no YAML: %v", document, value, out, err)
		}
		expand := func(text string) string {
			return envReference.ReplaceAllStringFunc(text, func(match string) string {
				if match == "$$" {
					return "$"
				}
				return value
			})
		}
		var want, got []string
		fuzzScalars(&before, expand, &want)
		fuzzScalars(&after, func(text string) string { return text }, &got)
		if strings.Join(want, "\x00") != strings.Join(got, "\x00") {
			t.Fatalf("%q with %q expands to %q, which reads %q, want %q", document, value, out, got, want)
		}
	})
}
