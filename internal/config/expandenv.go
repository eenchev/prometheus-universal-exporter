package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// Environment expansion is opt-in, through --config.expand-env for the
// configuration and its collector files and --static-targets.expand-env for
// the static target file. A configuration file is full of characters that
// look like references and are not: a regex metric rule, a jq expression and
// a Python pre-script can all contain a dollar sign, and expanding by default
// would rewrite them behind the operator's back. With expansion off, the
// default, nothing in a configuration file means anything but itself.
//
// Only the braced form is a reference. `$VAR` is left exactly as written, which
// is what keeps `expression: '\$([0-9]+)'` and shell-style text in a pre-script
// working with expansion switched on. `$$` escapes a literal dollar, so
// `$${NOT_A_REFERENCE}` survives as `${NOT_A_REFERENCE}`.
var envReference = regexp.MustCompile(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandEnvironment substitutes ${NAME} references in the values of a
// configuration document.
//
// A reference is expanded where the document holds it as a value, and the
// value is written back so that YAML reads exactly it. The document is
// parsed first. Each scalar (a value or a key) that holds a reference is
// expanded, and its text in the document is replaced by the expansion. The
// expansion is written plain when YAML reads it back unchanged, and as a
// double-quoted string otherwise. This code once substituted the file's text
// as it stood, which let a value change the document around it: a token
// holding " #" lost the rest to a comment, one starting with "*" or "&"
// became an alias or an anchor, and a reference in a comment had to be set.
// Now a value is only ever a value, even one with a line break, and a
// reference in a comment is left alone. The rewritten scalar keeps its
// lines, so the document's line numbers, which its errors name, are those of
// the file.
//
// A reference to a variable that is not set is an error rather than an empty
// string. An empty substitution produces a document that parses and is wrong —
// a collector with no target, or credentials that silently become blank — and
// the exporter would serve it. Every missing name is reported at once, because
// finding them one restart at a time is miserable.
//
// flag is the flag that asked for expansion, which the error names.
func expandEnvironment(path string, raw []byte, flag string) ([]byte, error) {
	text := string(raw)
	doc, ok := parseDocument(text)
	// A bare reference in a flow collection, as in [${A}, b] or
	// {k: Bearer ${A}}, is not valid YAML until it is expanded: { and } end
	// an unquoted value there. So the document is read with the braces of
	// every reference masked (maskReferences). This changes neither what a
	// value is nor where it stands, so each value is found, and written
	// back, exactly as in a document that needed no help.
	if !ok && envReference.MatchString(text) {
		if masked, unmask, masks := maskReferences(text); masks {
			if doc, ok = parseDocument(masked); ok {
				unmaskScalars(doc, unmask)
			}
		}
	}
	if !ok {
		// Not YAML at all: the decoder that reads the file says so, in the
		// file's own terms, so the file is handed to it as it is.
		return raw, nil
	}
	scalars := documentReferences(doc)
	if len(scalars) == 0 {
		return raw, nil
	}

	var missing []string
	seen := map[string]bool{}
	expand := func(text string) string {
		return envReference.ReplaceAllStringFunc(text, func(match string) string {
			if match == "$$" {
				return "$"
			}
			name := match[2 : len(match)-1]
			value, ok := os.LookupEnv(name)
			if !ok {
				if !seen[name] {
					seen[name] = true
					missing = append(missing, name)
				}
				return match
			}
			return value
		})
	}
	values := make([]string, len(scalars))
	for i, ref := range scalars {
		values[i] = expand(ref.node.Value)
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("%s: %s", path, missingMessage(missing, flag))
	}

	lineStarts := []int{0}
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	var edits []textEdit
	for i, ref := range scalars {
		edit, err := scalarEdit(text, lineStarts, ref, values[i], expand)
		if err != nil {
			return nil, fmt.Errorf("%s: line %d: %w", path, ref.node.Line, err)
		}
		edits = append(edits, edit)
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	for _, edit := range edits {
		text = text[:edit.start] + edit.text + text[edit.end:]
	}
	// A value written into the lines of a block value (| or >) can still
	// change what the block holds: one that starts with a blank moves the
	// indentation of its line, and an empty one may leave a last line
	// blank, which the block drops. So the document is read back, and a
	// value it does not hold where the reference stood is refused.
	names := map[*yaml.Node][]string{}
	for i, ref := range scalars {
		names[ref.node] = referenceNames(ref.node.Value)
		ref.node.Value = values[i]
	}
	expanded, ok := parseDocument(text)
	if !ok {
		// No value is known to do this: those that a block value cannot
		// take are refused before (blockEdit).
		var all []string
		for _, ref := range scalars {
			all = append(all, names[ref.node]...)
		}
		return nil, fmt.Errorf("%s: the file is no YAML with the value of %s in it; quote each reference, as in \"${NAME}\"", path, variables(all))
	}
	if n := firstDifference(doc, expanded); n != nil {
		who := "an environment variable's value"
		if names[n] != nil {
			who = "the value of " + variables(names[n])
		}
		return nil, fmt.Errorf("%s: line %d: %s does not read back as itself where its reference stands, as one that starts with a blank or is empty in a block value (| or >) does not; quote the reference instead, as in \"${NAME}\"", path, n.Line, who)
	}
	return []byte(text), nil
}

// referenceNames are the names of the variables text refers to.
func referenceNames(text string) []string {
	var names []string
	for _, match := range envReference.FindAllStringSubmatch(text, -1) {
		if match[1] != "" {
			names = append(names, match[1])
		}
	}
	return names
}

// variables names environment variables for an error, each once and in
// order. An error never holds their values, which may be secret.
func variables(names []string) string {
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	return "environment variable" + model.Plural(len(names)) + " " + quoteAll(names)
}

// unprintable reports whether r is a character that no YAML document may
// hold as it is: a control character other than a tab or a line's end, and
// a few others. In double quotes it is written as an escape (encodeScalar).
func unprintable(r rune) bool {
	return r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r >= 0x7f && r <= 0x9f && r != 0x85 || r == 0xfeff || r == 0xfffe || r == 0xffff
}

// firstDifference is the first node of want that got does not hold the same
// way: of another kind, another scalar value or another number of nodes in
// it; nil when got reads as want does. An alias is compared where its anchor
// is.
func firstDifference(want, got *yaml.Node) *yaml.Node {
	if want.Kind != got.Kind || want.Kind == yaml.ScalarNode && want.Value != got.Value || len(want.Content) != len(got.Content) {
		return want
	}
	if want.Kind == yaml.AliasNode {
		return nil
	}
	for i, child := range want.Content {
		if n := firstDifference(child, got.Content[i]); n != nil {
			return n
		}
	}
	return nil
}

// parseDocument parses text, reporting whether it is YAML.
func parseDocument(text string) (*yaml.Node, bool) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		return nil, false
	}
	return &doc, true
}

// referenceMasks are the pairs of characters that can stand in for the braces
// of a reference while the document is parsed: none of them means anything to
// YAML inside a value, plain or quoted, in a flow collection or out of one.
var referenceMasks = []string{"<>", "()", "~~", "^^", "++", "=="}

// maskReferences rewrites every reference of text, replacing its braces with
// the first pair of referenceMasks that no text of the document already
// looks like a masked reference with. So ${NAME} becomes, say, $<NAME>. Every
// character of the masked text stays in place, and unmask turns a value read
// from it back into the value the document holds. It reports false when
// every pair is taken, which no configuration written by hand comes near.
func maskReferences(text string) (masked string, unmask func(string) string, ok bool) {
	for _, pair := range referenceMasks {
		open, closing := pair[:1], pair[1:]
		maskedReference := regexp.MustCompile(`\$` + regexp.QuoteMeta(open) + `([A-Za-z_][A-Za-z0-9_]*)` + regexp.QuoteMeta(closing))
		if maskedReference.MatchString(text) {
			continue
		}
		masked = envReference.ReplaceAllStringFunc(text, func(match string) string {
			if match == "$$" {
				return match
			}
			return "$" + open + match[2:len(match)-1] + closing
		})
		return masked, func(value string) string { return maskedReference.ReplaceAllString(value, "$${$1}") }, true
	}
	return "", nil, false
}

// unmaskScalars gives every scalar of a document parsed from masked text the
// value the document holds.
func unmaskScalars(n *yaml.Node, unmask func(string) string) {
	if n.Kind == yaml.ScalarNode {
		n.Value = unmask(n.Value)
	}
	for _, child := range n.Content {
		unmaskScalars(child, unmask)
	}
}

// scalarRef is a scalar that holds a reference, and where it stands.
type scalarRef struct {
	node *yaml.Node
	scalarContext
}

// scalarContext is where a scalar stands: as a mapping key, and within a flow
// collection, [...] or {...}. Both limit how a value may be written back.
// indent is the column, from 0, of the keys of the block mapping or the
// dashes of the block sequence that the scalar is an entry of, and -1 for the
// document's own value. A block scalar's indentation indicator counts from it.
type scalarContext struct {
	key, flow bool
	indent    int
}

// collectReferences gathers the scalars of n, keys included, that hold a
// reference or a $$. An alias is the node it names, gathered where that is.
func collectReferences(n *yaml.Node, where scalarContext, out *[]scalarRef) {
	switch n.Kind {
	case yaml.ScalarNode:
		if envReference.MatchString(n.Value) {
			*out = append(*out, scalarRef{n, where})
		}
	case yaml.DocumentNode, yaml.SequenceNode, yaml.MappingNode:
		flow := where.flow || n.Style&yaml.FlowStyle != 0
		for i, child := range n.Content {
			context := scalarContext{key: n.Kind == yaml.MappingNode && i%2 == 0, flow: flow, indent: n.Column - 1}
			switch {
			case n.Kind == yaml.DocumentNode:
				context.indent = -1
			case n.Kind == yaml.MappingNode && i%2 == 1:
				context.indent = n.Content[i-1].Column - 1
			}
			collectReferences(child, context, out)
		}
	}
}

// documentReferences gathers the references the document uses: those of
// every scalar, keys included, except within a top-level x- entry, which the
// exporter ignores (yamlerrors.go), unless an alias elsewhere uses what an
// anchor there defines. A top-level key that is an alias of x-something is
// such an entry too, as the decoder reads it (model.KeyName). A reference in
// an x- block that nothing uses is left as it is, so a variable named only
// by such a block need not be set.
func documentReferences(doc *yaml.Node) []scalarRef {
	var all []scalarRef
	collectReferences(doc, scalarContext{indent: -1}, &all)
	where := make(map[*yaml.Node]scalarContext, len(all))
	for _, ref := range all {
		where[ref.node] = ref.scalarContext
	}
	var root *yaml.Node
	if doc.Kind == yaml.DocumentNode && len(doc.Content) == 1 && doc.Content[0].Kind == yaml.MappingNode {
		root = doc.Content[0]
	}
	var out []scalarRef
	seen := map[*yaml.Node]bool{}
	var visit func(n *yaml.Node)
	visit = func(n *yaml.Node) {
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		switch n.Kind {
		case yaml.ScalarNode:
			if ctx, ok := where[n]; ok {
				out = append(out, scalarRef{n, ctx})
			}
		case yaml.AliasNode:
			visit(n.Alias)
		default:
			for i := 0; i < len(n.Content); i++ {
				if n == root && i%2 == 0 && isExtensionKey(model.KeyName(n.Content[i])) {
					i++
					continue
				}
				visit(n.Content[i])
			}
		}
	}
	visit(doc)
	return out
}

// textEdit replaces text[start:end].
type textEdit struct {
	start, end int
	text       string
}

// scalarEdit is the edit that writes value in place of scalar n's text, on as
// many lines as it took. expand expands the text of a block scalar's lines.
func scalarEdit(text string, lineStarts []int, ref scalarRef, value string, expand func(string) string) (textEdit, error) {
	n := ref.node
	if n.Line < 1 || n.Line > len(lineStarts) {
		return textEdit{}, errors.New("an environment reference could not be placed")
	}
	lineStart := lineStarts[n.Line-1]
	lineEnd := len(text)
	if n.Line < len(lineStarts) {
		lineEnd = lineStarts[n.Line] - 1
	}
	line := text[lineStart:lineEnd]
	start := lineStart + byteOffset(line, n.Column-1)
	// An anchored value is placed at its anchor: the value follows it.
	if n.Anchor != "" && start < len(text) && text[start] == '&' {
		start += 1 + len(n.Anchor)
		for start < len(text) && (text[start] == ' ' || text[start] == '\t') {
			start++
		}
	}
	if n.Style&yaml.TaggedStyle != 0 {
		return textEdit{}, errors.New("an environment reference cannot be in a value with an explicit tag; remove the tag")
	}
	switch {
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		return blockEdit(text, lineStarts, n, text[min(start, lineEnd):lineEnd], ref.indent, expand)
	case n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0:
		end, ok := quotedEnd(text, start)
		if !ok {
			return textEdit{}, errors.New("an environment reference is in a quoted value whose end could not be found")
		}
		return textEdit{start, end, encodeScalar(value, false, ref.scalarContext) + strings.Repeat("\n", strings.Count(text[start:end], "\n"))}, nil
	default:
		// A plain scalar on one line is its own text; one folded over
		// several lines is not, and cannot be rewritten in place.
		if !strings.HasPrefix(text[start:], n.Value) || strings.Contains(text[start:start+len(n.Value)], "\n") {
			return textEdit{}, errors.New("an environment reference is in an unquoted value that spans lines; write it on one line or quote it")
		}
		return textEdit{start, start + len(n.Value), encodeScalar(value, true, ref.scalarContext)}, nil
	}
}

// blockIndentation is the indentation indicator of a block scalar's header,
// such as the 2 of |2 or >-2, and 0 when it has none.
func blockIndentation(header string) int {
	for i := 1; i < len(header) && i <= 2; i++ {
		switch c := header[i]; {
		case c >= '1' && c <= '9':
			return int(c - '0')
		case c != '+' && c != '-':
			return 0
		}
	}
	return 0
}

// blockEdit expands the references in the lines of a literal or folded block
// scalar, whose text is its value line by line. A value with a line break
// would need the block's indentation on each new line, and more lines, and
// one with a control character an escape, which a block has not; both are
// refused there, naming the variable, and a quoted value can take them.
//
// The block's lines are those indented at least as far as its content. That
// is as far as its first non-blank line or, when the header says how far (as
// in |2), that many columns past the mapping or sequence it is an entry of
// (parentIndent). The first line may then be indented further than the
// rest, which is what the indicator is for.
func blockEdit(text string, lineStarts []int, n *yaml.Node, header string, parentIndent int, expand func(string) string) (textEdit, error) {
	first := n.Line // the block's first content line, 0-based
	if first >= len(lineStarts) {
		return textEdit{}, errors.New("an environment reference could not be placed")
	}
	lineAt := func(i int) string {
		end := len(text)
		if i+1 < len(lineStarts) {
			end = lineStarts[i+1] - 1
		}
		return text[lineStarts[i]:end]
	}
	indent := -1
	if indicator := blockIndentation(header); indicator > 0 {
		indent = max(parentIndent, 0) + indicator
	}
	last := first - 1
	for i := first; i < len(lineStarts); i++ {
		line := strings.TrimRight(lineAt(i), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		width := len(line) - len(strings.TrimLeft(line, " "))
		if indent < 0 {
			indent = width
		}
		if width < indent || indent == 0 {
			break
		}
		last = i
	}
	if last < first {
		return textEdit{}, errors.New("an environment reference could not be placed")
	}
	start := lineStarts[first]
	end := len(text)
	if last+1 < len(lineStarts) {
		end = lineStarts[last+1] - 1
	}
	var refused error
	expanded := envReference.ReplaceAllStringFunc(text[start:end], func(match string) string {
		value := expand(match)
		if match == "$$" || refused != nil {
			return value
		}
		holds := ""
		switch {
		case strings.ContainsAny(value, "\n\r"):
			holds = "a line break"
		case !utf8.ValidString(value):
			holds = "bytes that are not UTF-8"
		case strings.ContainsFunc(value, unprintable):
			holds = "a control character"
		}
		if holds != "" {
			refused = fmt.Errorf("%s holds %s, which cannot go into a block value (| or >); quote the reference instead, as in \"${NAME}\"", variables(referenceNames(match)), holds)
		}
		return value
	})
	if refused != nil {
		return textEdit{}, refused
	}
	return textEdit{start, end, expanded}, nil
}

// quotedEnd is the offset just past the closing quote of the quoted scalar
// starting at start.
func quotedEnd(text string, start int) (int, bool) {
	if start >= len(text) {
		return 0, false
	}
	quote := text[start]
	for i := start + 1; i < len(text); i++ {
		switch {
		case quote == '"' && text[i] == '\\':
			i++
		case text[i] == quote && quote == '\'' && i+1 < len(text) && text[i+1] == '\'':
			i++
		case text[i] == quote:
			return i + 1, true
		}
	}
	return 0, false
}

// plainSafe is a value YAML reads back as itself when written unquoted: no
// space, no character that starts or ends anything, not empty. What it reads
// as — a number, a boolean, a string — is what the value would have been
// written there by hand, as the reference was.
var plainSafe = regexp.MustCompile(`^[A-Za-z0-9_./+-][A-Za-z0-9_./+=:@?&%~-]*$`)

// encodeScalar writes value so that YAML reads it back. A value replacing an
// unquoted one is written unquoted when that is safe, so a number or a
// boolean stays one. Everything else is a double-quoted string, since JSON's
// escapes are YAML's. An empty value is always "": written as nothing it
// would be YAML's null, which no key takes. So a header or any other value
// given an empty variable was refused as a key with nothing after its colon,
// while the same value written "" loads. A key is always quoted: a key is a
// name, and a plain one at the start of a line may be taken for something
// else, as --- is.
func encodeScalar(value string, plain bool, where scalarContext) string {
	if plain && !where.key {
		switch {
		case value == "-":
			// A lone dash starts a sequence entry.
		case plainSafe.MatchString(value) && !strings.HasSuffix(value, ":"):
			return value
		}
	}
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
	// JSON writes DEL, the C1 controls and a few other characters as they
	// are, which YAML refuses unless they are escaped, or reads NEL as a
	// line break.
	var quoted strings.Builder
	for _, r := range strings.TrimSuffix(b.String(), "\n") {
		if r == 0x7f || r >= 0x80 && r <= 0x9f || r == 0xfeff || r == 0xfffe || r == 0xffff {
			fmt.Fprintf(&quoted, `\u%04x`, r)
		} else {
			quoted.WriteRune(r)
		}
	}
	return quoted.String()
}

// byteOffset is the byte offset of the column'th character of line.
func byteOffset(line string, column int) int {
	for i := range line {
		if column == 0 {
			return i
		}
		column--
	}
	return len(line)
}

func missingMessage(names []string, flag string) string {
	return fmt.Sprintf("%s %s not set; %s requires every ${NAME} it finds to be defined",
		"environment variable"+model.Plural(len(names)), quoteAll(names), flag)
}

func quoteAll(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, fmt.Sprintf("%q", name))
	}
	return strings.Join(quoted, ", ")
}
