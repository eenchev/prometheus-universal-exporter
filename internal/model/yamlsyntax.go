package model

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// The YAML library names the wrong line for much of what is not YAML. For a
// line indented unlike the lines around it, it names the block the line is
// in, one line too early: "line 1: did not find expected key" for a mistake
// in the last of a hundred collectors. It names no line at all for an alias
// of an anchor that is not there, for a character it cannot read, and for
// anything on the first line.

var yamlSyntaxProblem = regexp.MustCompile(`^yaml: (?:line (\d+): )?(.+)$`)

// yamlOpened are the problems of text that was opened and is not closed, or
// of a key without its colon. The line that helps is that of the opening
// character, or of the key, which is the one the library means.
var yamlOpened = map[string]bool{
	"found unexpected end of stream":      true,
	"found unexpected document indicator": true,
	"could not find expected ':'":         true,
	"did not find expected ',' or ']'":    true,
	"did not find expected ',' or '}'":    true,
}

// yamlHints say what is mostly behind a problem that the library words by
// its grammar.
var yamlHints = map[string]string{
	"did not find expected key":                       "this line or one above it is not indented as its block is, or text follows a closing quote or bracket",
	"did not find expected '-' indicator":             "this line or one above it is not indented as the entries of its list are",
	"found character that cannot start any token":     "lines are indented with spaces, not tabs, and a value that starts with @, ` or % is written in quotes",
	"found a tab character that violates indentation": "lines are indented with spaces, not tabs",
	"mapping values are not allowed in this context":  "a value with a colon and a space in it is written in quotes; otherwise this line is indented too far, or the one above it lacks its colon",
	"found unknown escape character":                  `a backslash is written \\ in double quotes, and as it is in single quotes`,
	"found unexpected end of stream":                  "the quote that opens here is not closed",
	"did not find expected ',' or ']'":                "the [ that opens here is not closed, or a comma is missing in it",
	"did not find expected ',' or '}'":                "the { that opens here is not closed, or a comma is missing in it",
}

// YAMLSyntaxError is err, which the YAML library gave of text, with the line
// the mistake is on in place of the library's, and what is mostly behind
// such a mistake. An error that is not one of the text's syntax is returned
// as it is.
func YAMLSyntaxError(text []byte, err error) error {
	if err == nil || len(text) == 0 || errors.Is(err, io.EOF) {
		return err
	}
	m := yamlSyntaxProblem.FindStringSubmatch(err.Error())
	if m == nil {
		return err
	}
	problem := m[2]
	stated, _ := strconv.Atoi(m[1])
	read := &lineReader{rest: text}
	if yamlProblem(read) != problem {
		return err
	}
	var line int
	switch {
	case !yamlOpened[problem]:
		line = yamlProblemLine(text, problem, read.lines)
	case strings.HasPrefix(problem, "did not find expected ','"):
		line = yamlFlowLine(text, stated)
	default:
		line = max(stated, 1)
	}
	if line == 0 {
		return err
	}
	if hint := yamlHints[problem]; hint != "" {
		problem += "; " + hint
	}
	return fmt.Errorf("yaml: line %d: %s", line, problem)
}

// yamlProblemLine is the line of text that makes the library say problem: the
// first with which the text up to it is refused so, 0 for none. The library
// said it having read the first last lines, and it reads little ahead, so the
// line is looked for backwards from there, in steps that double.
func yamlProblemLine(text []byte, problem string, last int) int {
	ends := make([]int, 0, last+1)
	ends = append(ends, 0)
	for at := 0; len(ends) <= last; {
		next := bytes.IndexByte(text[at:], '\n')
		if next < 0 {
			at = len(text)
		} else {
			at += next + 1
		}
		ends = append(ends, at)
	}
	refused := func(line int) bool { return yamlProblem(bytes.NewReader(text[:ends[line]])) == problem }
	if !refused(last) {
		return 0
	}
	// refused(high) holds, and refused(low) does not.
	low, high := 0, last
	for step := 1; high-step > 0; step *= 2 {
		if !refused(high - step) {
			low = high - step
			break
		}
		high -= step
	}
	for high-low > 1 {
		if middle := (low + high) / 2; refused(middle) {
			high = middle
		} else {
			low = middle
		}
	}
	return high
}

// yamlFlowLine is the line of the [ or { that is not closed, for which the
// library names the line stated. It counts such lines from 0, and where that
// makes the bracket's line 0 it names the line after which it gave up.
func yamlFlowLine(text []byte, stated int) int {
	open := func(lines int) bool {
		end := 0
		for range lines {
			next := bytes.IndexByte(text[end:], '\n') + 1
			if next == 0 {
				end = len(text)
				break
			}
			end += next
		}
		problem := yamlProblem(bytes.NewReader(text[:end]))
		return strings.HasPrefix(problem, "did not find expected ','") || problem == "did not find expected node content"
	}
	if stated == 0 || open(1) && open(stated) {
		return 1
	}
	return stated + 1
}

// yamlProblem is what the library says is wrong with the syntax of the YAML
// documents of r, without its line, and "" for nothing.
func yamlProblem(r io.Reader) string {
	dec := yaml.NewDecoder(r)
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return ""
		}
		if err != nil {
			if m := yamlSyntaxProblem.FindStringSubmatch(err.Error()); m != nil {
				return m[2]
			}
			return err.Error()
		}
	}
}

// lineReader reads a text a line at a time, and counts the lines read.
type lineReader struct {
	rest  []byte
	lines int
	// within says that the last read ended before the end of its line.
	within bool
}

func (r *lineReader) Read(p []byte) (int, error) {
	if len(r.rest) == 0 {
		return 0, io.EOF
	}
	end := bytes.IndexByte(r.rest, '\n') + 1
	if end == 0 {
		end = len(r.rest)
	}
	n := copy(p, r.rest[:end])
	if !r.within {
		r.lines++
	}
	r.within = n < end
	r.rest = r.rest[n:]
	return n, nil
}
