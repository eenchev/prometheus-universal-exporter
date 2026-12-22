package decode

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// yamlTooDeep is the error for a document nested deeper than a response may
// be, with or without aliases.
func yamlTooDeep() error {
	return yamlTooDeepAt("")
}

// yamlTooDeepAt is yamlTooDeep for a document the library's parser refused
// for its depth (yamlParserDepth). It is prefixed with the line the parser
// names, written as the library writes a line, when it names one: where the
// level too many opens. Like every error of the library, the failure is
// recognised by its words without the line (yamlFailure). So the log shows
// one failure whichever of the two refused the document, and wherever in it.
func yamlTooDeepAt(line string) error {
	const library = "yaml: "
	problem := fmt.Sprintf("the document is nested more than %[1]d deep, counting what its aliases stand for; a response may nest %[1]d deep at most", MaxDepth)
	if line == "" {
		return errors.New(library + problem)
	}
	return model.SameFailureAs(errors.New(library+"line "+line+": "+problem), library+problem)
}

// yamlNotScalarKey is the error for a document that the library refused for
// a mapping key that is a sequence, a mapping, or an alias of one. key is
// the first such key in document order.
//
// A decoded document is read as JSON, whose object keys are text, and a
// sequence or a mapping has no text to be one. The library refuses such a
// key in terms of its own types, `invalid map key: []interface {}{"a"}`,
// with no line. It refuses two of them in one mapping as a key written
// twice, `mapping key "" already defined`, since it tells keys apart by
// their text and these have none. In a mapping merged into another it
// panics (decode.go, mapping). None of these says what is wrong, so the
// document is refused in words that do (ofNotScalarKey). Like every error
// of the library, the failure is recognised without the line (yamlFailure).
func yamlNotScalarKey(key *yaml.Node) error {
	const library = "yaml: "
	kind := key
	if key.Kind == yaml.AliasNode {
		kind = key.Alias
	}
	what := "a sequence"
	if kind.Kind == yaml.MappingNode {
		what = "a mapping"
	}
	if kind != key {
		what = "an alias of " + what
	}
	problem := func(line string) string {
		return fmt.Sprintf("the mapping key at line %s is %s; only scalar keys (text, numbers, booleans) can be read", line, what)
	}
	return model.SameFailureAs(errors.New(library+problem(strconv.Itoa(key.Line))), library+problem(model.MovingMark))
}

// failure is the error for a document the library, or the walk in its
// words, refused with err: yamlFailure's, but for one that is what a key
// that is no scalar makes of a document that has one (ofNotScalarKey).
func (l *yamlLearnt) failure(err error) error {
	if l.ofNotScalarKey(err) {
		return yamlNotScalarKey(l.notScalar)
	}
	return yamlFailure(err)
}

// ofNotScalarKey reports whether the document has a key that is no scalar
// and err is what the library makes of such a key. The library reads it
// where it decodes the mapping (decode.go, mapping and merge). A key decoded
// into an interface gives `invalid map key: ` and the value, with no line.
// Two in a mapping give `line N: mapping key "" already defined at line M`,
// with the lines of the two. One decoded into text, as a key tagged !!str is
// and a key of a mapping merged into one of text keys, gives `line N: cannot
// unmarshal !!seq into string`, or !!map, or the node's tag followed by its
// empty text in back quotes; for an alias, N is the line of what it stands
// for. A problem counts as one of such a key only where its lines are those
// of such keys, so two text keys "" do not. An alias of such a key, which
// the library tells apart by its anchor's name, is never a duplicate.
//
// A document with such a key that is refused for anything else, or that
// decodes, is refused or decoded as before. One decodes when its key is in
// a value a merge leaves out, which the library never reads.
func (l *yamlLearnt) ofNotScalarKey(err error) bool {
	if l.notScalar == nil {
		return false
	}
	// line is the line a problem's text starts with, after starts, and the
	// rest of the text.
	line := func(text, starts string) (int, string, bool) {
		rest, ok := strings.CutPrefix(text, starts)
		digits := 0
		for ok && digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			digits++
		}
		n, failed := strconv.Atoi(rest[:digits])
		return n, rest[digits:], ok && digits > 0 && failed == nil
	}
	of := func(problem string) bool {
		n, rest, ok := line(problem, "line ")
		if _, keyed := l.notScalarLines[n]; !ok || !keyed {
			return false
		}
		if earlier, end, twice := line(rest, `: mapping key "" already defined at line `); twice {
			return end == "" && l.notScalarLines[n] && l.notScalarLines[earlier]
		}
		into, ok := strings.CutSuffix(rest, " into string")
		return ok && (into == ": cannot unmarshal !!seq" || into == ": cannot unmarshal !!map" || strings.HasPrefix(into, ": cannot unmarshal !!") && strings.HasSuffix(into, " ``"))
	}
	if problems, ok := errors.AsType[*yaml.TypeError](err); ok {
		return slices.ContainsFunc(problems.Errors, of)
	}
	text := err.Error()
	if strings.HasPrefix(text, "yaml: invalid map key: ") {
		return true
	}
	listed, ok := strings.CutPrefix(text, "yaml: unmarshal errors:\n  ")
	return ok && slices.ContainsFunc(strings.Split(listed, "\n  "), of)
}

// refusal is the error for the document under root, which has keys written
// twice and is not given to the library.
func (l *yamlLearnt) refusal(root *yaml.Node) error {
	var refusal yamlRefusal
	refusal.read(l, root)
	return refusal.failure(l.problems)
}

// yamlWrittenTwice is the library's problem with a key written twice
// (decode.go, mapping): the later key's line, its text, the earlier key's
// line. The text is the key as yamlKeyText quotes it. That matches the
// library (%#v) except for a cut key: the problem of a long key is made
// short without quoting the whole key first.
const yamlWrittenTwice = "line %d: mapping key %s already defined at line %d"

// yamlRefusal makes the error for a document with duplicate keys that is
// not given to the library: what yamlProblems makes of the library's list,
// without the list. The library lists the problems of a mapping by the
// earlier key and then by the later, and the mappings in the order it reads
// them. The first yamlProblemsShown are worded and the rest are counted,
// which is arithmetic. The failure is recognised by one problem for each
// different key, since only the key tells two such problems apart once
// their lines are left out.
//
// The document is read in written order, as the library reads one whose
// only fault is duplicate keys. Where the library leaves that order, the
// error can differ from the library's. This is accepted, since in all but
// the last case below the document is refused either way:
//
//   - Where the library met an error that ends the decoding, anywhere in the
//     document (a value that does not fit its tag, a key that is a sequence,
//     an anchor that holds itself, a merge of something that is no mapping),
//     it reported that error and no duplicate key. A problem of another
//     kind, which only a sequence or a mapping merged as a key into a
//     mapping of text keys is, was listed among them.
//   - It lists the problems of a mapping again at each alias of it, and
//     those of a merged mapping after those of the other keys.
//   - It does not read a value a merge leaves out (that of a key the merging
//     mapping has itself). So it lists no duplicate key there, and decodes a
//     document that has them nowhere else. Such a document is refused here
//     when it has a large mapping.
type yamlRefusal struct {
	// first is the first yamlProblemsShown problems, as the library words
	// them.
	first []string
	// kinds is the keys written twice, in the order of their first problem,
	// to one past yamlProblemsShown, and same what each is recognised by.
	kinds []yamlKind
	same  []string
}

// yamlKind is what a duplicate key is recognised by: its text, or the start
// of it that its problem shows, and whether it was cut. Two cut keys with
// the same start are one kind, as their problems read the same without
// their lines and lengths.
type yamlKind struct {
	head string
	cut  bool
}

// done reports whether nothing more of the document is needed.
func (r *yamlRefusal) done() bool {
	return len(r.first) == yamlProblemsShown && len(r.kinds) > yamlProblemsShown
}

// read goes through what the library reads of n, as learnt counted it.
func (r *yamlRefusal) read(learnt *yamlLearnt, n *yaml.Node) {
	if r.done() {
		return
	}
	if learnt.isWrittenTwice(n) {
		r.list(n, learnt.keys(len(n.Content)/2))
		return
	}
	for i, child := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 1 && learnt.isWrittenTwice(n.Content[i-1]) {
			continue
		}
		r.read(learnt, child)
	}
}

// list takes the problems of mapping n in the library's order: for each
// key, those with every later key that is the same. left is an empty table
// of keys, for how many times a key is written from here on.
func (r *yamlRefusal) list(n *yaml.Node, left map[yamlKey]uint32) {
	keys := n.Content
	for i := 0; i < len(keys); i += 2 {
		left[yamlKey{keys[i].Kind, keys[i].Value}]++
	}
	for i := 0; i < len(keys) && !r.done(); i += 2 {
		key := yamlKey{keys[i].Kind, keys[i].Value}
		later := left[key] - 1
		left[key] = later
		if later == 0 {
			continue
		}
		r.kind(keys[i])
		// Each key looked for from here is found, so the first problems cost
		// no more than as many passes over the mapping.
		for j := i + 2; j < len(keys) && later > 0 && len(r.first) < yamlProblemsShown; j += 2 {
			if keys[j].Kind == key.kind && keys[j].Value == key.value {
				r.first = append(r.first, fmt.Sprintf(yamlWrittenTwice, keys[j].Line, yamlKeyText(keys[j].Value, false), keys[i].Line))
				later--
			}
		}
	}
}

// kind takes a key written twice as one more problem to recognise the
// failure by, unless one of the same text was taken.
func (r *yamlRefusal) kind(key *yaml.Node) {
	if len(r.kinds) > yamlProblemsShown {
		return
	}
	head := headOf(key.Value, yamlKeyBytes)
	kind := yamlKind{head: key.Value[:head], cut: head < len(key.Value)}
	if slices.Contains(r.kinds, kind) {
		return
	}
	r.kinds = append(r.kinds, kind)
	if len(r.kinds) > yamlProblemsShown {
		r.same = append(r.same, "... and "+model.MovingMark+" more problems")
		return
	}
	// The problem as the library words it, read for its lines as any other.
	r.same = append(r.same, withoutYAMLLines(fmt.Sprintf(yamlWrittenTwice, key.Line, yamlKeyText(key.Value, true), key.Line)))
}

// failure is the error of the problems read, of which there are so many.
func (r *yamlRefusal) failure(problems uint64) error {
	shown := r.first
	if problems > yamlProblemsShown {
		more := "problems"
		if problems == yamlProblemsShown+1 {
			more = "problem"
		}
		shown = append(shown, fmt.Sprintf("... and %d more %s", problems-yamlProblemsShown, more))
	}
	return model.SameFailureAs(&yaml.TypeError{Errors: shown}, (&yaml.TypeError{Errors: r.same}).Error())
}
