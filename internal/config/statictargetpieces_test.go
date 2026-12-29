package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// manyTargets is a static target file of enough targets to be read in
// pieces, each with what each makes of its number.
func manyTargets(head string, each func(i int) string) string {
	var b strings.Builder
	b.WriteString(head)
	b.WriteString("targets:\n")
	for i := 0; b.Len() < 3*targetsPiece; i++ {
		fmt.Fprintf(&b, "  - name: t%d\n    collector: c\n    target: http://t%d.example:9100/metrics\n    request: {timeout: 5s}\n    labels:\n      rack: r%d\n%s", i, i, i%7, each(i))
	}
	return b.String()
}

// A large file read in pieces is what it is read whole, and one that the
// pieces cannot tell is left to be read whole, whatever is wrong with it.
func TestALargeFileOfTargetsIsReadInPieces(t *testing.T) {
	nothing := func(int) string { return "" }
	last := func(text string) func(i int) string {
		return func(i int) string {
			if i == 5000 {
				return text
			}
			return ""
		}
	}
	for name, tc := range map[string]struct {
		file     string
		inPieces bool
		wrong    string
	}{
		"as the allocator writes it": {manyTargets("interval: 1m\nconcurrency: 9\n", nothing), true, ""},
		"targets alone first":        {manyTargets("", func(int) string { return "    interval: 30s\n\n    # a note\n" }), true, ""},
		"texts of several lines": {manyTargets("interval: 1m\n", func(i int) string {
			return "    params:\n      q: |\n        a\n          - b\n      p: 'one\n        two'\n"
		}), true, ""},
		"a list within a text": {manyTargets("interval: 1m\n", func(int) string { return "      long: \"a\n\n  - name: x\n\n  b\"\n" }), false, ""},
		"an anchor far away": {manyTargets("interval: 1m\n", func(i int) string {
			return map[bool]string{true: "    params: &p {a: b}\n", false: "    params: *p\n"}[i == 0]
		}), false, ""},
		"an anchor set again": {manyTargets("interval: 1m\nx-p: &p {a: b}\n", func(i int) string {
			return map[bool]string{true: "    params: &p {a: c}\n", false: "    params: *p\n"}[i == 0]
		}), false, ""},
		"an anchor of the head":   {manyTargets("interval: 1m\nx-p: &p {a: b}\n", func(int) string { return "    params: *p\n" }), true, ""},
		"a key after":             {manyTargets("concurrency: 9\n", nothing) + "interval: 1m\n", false, ""},
		"an unknown key":          {manyTargets("interval: 1m\n", last("    nope: 1\n")), false, "nope"},
		"a second document":       {manyTargets("interval: 1m\n", nothing) + "---\ninterval: 1m\n", false, "document"},
		"the allocator's own key": {manyTargets("interval: 1m\n", last("    weight: 3\n")), false, "weight"},
	} {
		t.Run(name, func(t *testing.T) {
			pieces := parseTargetsInPieces("t.yaml", []byte(tc.file))
			if (pieces != nil) != tc.inPieces {
				t.Fatalf("read in pieces is %v, want %v", pieces != nil, tc.inPieces)
			}
			whole, wrong := parseStaticTargets("t.yaml", []byte(tc.file))
			got, err := ParseStaticTargets("t.yaml", []byte(tc.file))
			if fmt.Sprint(err) != fmt.Sprint(wrong) || tc.wrong == "" && err != nil || err != nil && !strings.Contains(err.Error(), tc.wrong) {
				t.Fatalf("error %v, read whole %v, want one of %q", err, wrong, tc.wrong)
			}
			if !reflect.DeepEqual(got, whole) {
				t.Fatal("the file read in pieces is not the file read whole")
			}
		})
	}
}
