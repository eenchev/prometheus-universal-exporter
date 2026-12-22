package expr

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The XPath engine's sum() adds up the nodes whose text it reads as a number,
// and silently leaves out the others: `1,234`, `n/a`, and a number with
// blanks around it, as in pretty-printed markup and the cells of an HTML
// table. The sum of a column was then a wrong number, often 0, with no
// error, where XPath says it is NaN. The engine cannot be configured
// otherwise, so the exporter reads the nodes of a sum() itself
// (transform/xpathsum.go), and for that the calls are found here, once per
// expression, when it is compiled.
//
// Only calls evaluated in the expression's own context are found: those
// outside every predicate. The argument of such a call selects the same
// nodes when compiled on its own and evaluated where the expression is.
// Inside a predicate, the context is each node that the predicate is
// evaluated for, which only the engine walks, so a sum() there is left to
// the engine.

// XPathSum is one call of sum() in an expression's own context: its argument
// as written, and compiled as an expression of its own.
type XPathSum struct {
	Argument string
	// Count says the call is count() instead, which is the number of the
	// nodes and not the total of their text.
	Count   bool
	Program *XPathProgram
}

// XPathSums are the calls of sum() in an expression's own context. Whole is
// the call that is the whole expression, `sum(//size)`, nil when the
// expression is more than one call; Parts are the others, each a part of a
// larger expression, as in `sum(//size) div count(//size)`. An expression
// that is one call of count(), whose argument may select a node more than
// once (XPathMayRepeat), is a Whole too, for the engine counts such a node
// each time: `count(//div//td)`.
type XPathSums struct {
	Whole *XPathSum
	Parts []XPathSum
}

// Sums are the calls of sum() in the expression's own context, nil when it
// has none, as nearly every expression has.
func (p *XPathProgram) Sums() *XPathSums { return p.sums }

// findXPathSums finds the calls of sum() in the own context of an expression
// that compiled, and compiles the argument of each. A call whose argument
// does not compile on its own is left out, and so left to the engine: the
// scan below reads an expression as the engine does only where the engine
// takes it for what XPath says it is.
func findXPathSums(expression string, namespaces map[string]string) *XPathSums {
	if count := findXPathCount(expression, namespaces); count != nil {
		return &XPathSums{Whole: count}
	}
	if !strings.Contains(expression, "sum") {
		return nil
	}
	calls := scanXPathCalls(expression, "sum")
	if len(calls) == 0 {
		return nil
	}
	sums := &XPathSums{}
	for i, call := range calls {
		argument := strings.TrimSpace(expression[call.argument:call.argumentEnd])
		program, err := newXPathProgram(argument, namespaces)
		if err != nil {
			continue
		}
		// The first call starts first, so only it can be the whole
		// expression, blanks around it aside, and a prefix before its name,
		// which the engine passes over: fn:sum(//size) is sum(//size) to it.
		if i == 0 && expression[call.start:call.end] == xpathUnprefixed(strings.TrimSpace(expression)) {
			sums.Whole = &XPathSum{Argument: argument, Program: program}
			continue
		}
		sums.Parts = append(sums.Parts, XPathSum{Argument: argument, Program: program})
	}
	if sums.Whole == nil && len(sums.Parts) == 0 {
		return nil
	}
	return sums
}

// findXPathCount is the call of count() that is the whole expression, nil
// for any other expression and for one whose argument selects no node twice
// or holds a sum(), which is then found as one.
func findXPathCount(expression string, namespaces map[string]string) *XPathSum {
	whole := xpathUnprefixed(strings.TrimSpace(expression))
	if !strings.HasPrefix(whole, "count") || len(scanXPathCalls(whole, "sum")) > 0 {
		return nil
	}
	calls := scanXPathCalls(whole, "count")
	if len(calls) == 0 || calls[0].start != 0 || calls[0].end != len(whole) {
		return nil
	}
	argument := strings.TrimSpace(whole[calls[0].argument:calls[0].argumentEnd])
	if !XPathMayRepeat(argument) {
		return nil
	}
	program, err := newXPathProgram(argument, namespaces)
	if err != nil {
		return nil
	}
	return &XPathSum{Argument: argument, Count: true, Program: program}
}

// XPathMayRepeat reports whether the engine may select a node more than once
// for an expression. It gives a node once for each way there is to it: for
// `//div//td`, once for each div around the td. That takes a step that can
// come to one node from two: a second `//`, a `..` after another step, or an
// axis. An expression without one, as nearly every one is, selects each node
// once, and needs no looking after. What stands in a predicate or a literal
// counts too, which only costs the looking.
func XPathMayRepeat(expression string) bool {
	path := strings.TrimSpace(expression)
	for strings.HasPrefix(path, "../") && !strings.HasPrefix(path, "..//") {
		path = path[len("../"):]
	}
	path = strings.TrimPrefix(path, "..")
	return strings.Count(path, "//") > 1 || strings.Contains(path, "..") || strings.Contains(path, "::")
}

// xpathUnprefixed is an expression without the prefix it starts with, a
// name and a colon before another name, as fn:sum(//size) has one.
func xpathUnprefixed(expression string) string {
	colon := strings.IndexByte(expression, ':')
	if colon <= 0 || strings.HasPrefix(expression[colon+1:], ":") {
		return expression
	}
	for at, r := range expression[:colon] {
		if !xpathNameStart(r) && (at == 0 || !strings.ContainsRune("0123456789-.", r)) {
			return expression
		}
	}
	return expression[colon+1:]
}

// xpathCall is where a call of sum() or count() stands in an expression: the call
// from its name to its closing parenthesis, and its argument.
type xpathCall struct {
	start, end            int
	argument, argumentEnd int
}

// scanXPathCalls finds the calls of function outside every predicate of an
// expression, in the order they start, with nested calls after the one
// around them. It reads the expression as the engine's scanner does:
//   - a string literal is skipped;
//   - a name is taken whole, so checksum( and my-sum( are other names;
//   - a prefix before the name is ignored, as the engine ignores it (fn:sum);
//   - blanks may stand between the name and its parenthesis;
//   - a name after a slash, an axis, an @ or a $ is a step, an attribute or
//     a variable, not a function.
//
// The argument is what stands before the first comma of the call, since the
// engine adds up its first argument and skips the rest. An expression whose
// parentheses or brackets do not pair has no calls.
func scanXPathCalls(expression, function string) []xpathCall {
	// open holds, for each parenthesis that is open, the index in calls of
	// the call it opened, -1 for any other; brackets counts the predicates
	// that are open; and before is the token before the one read, which
	// says whether a name can be a function: an axis is noted as axis.
	var (
		calls    []xpathCall
		open     []int
		brackets int
		before   rune
	)
	const axis = -1
	for i := 0; i < len(expression); {
		r, size := utf8.DecodeRuneInString(expression[i:])
		switch {
		case unicode.IsSpace(r):
			i += size
			continue
		case r == '\'' || r == '"':
			closing := strings.IndexByte(expression[i+1:], byte(r))
			if closing < 0 {
				return nil
			}
			i += closing + 2
			before = r
			continue
		case r == '[':
			brackets++
		case r == ']':
			brackets--
		case r == '(':
			open = append(open, -1)
		case r == ')':
			if len(open) == 0 {
				return nil
			}
			if call := open[len(open)-1]; call >= 0 {
				if calls[call].argumentEnd < 0 {
					calls[call].argumentEnd = i
				}
				calls[call].end = i + 1
			}
			open = open[:len(open)-1]
		case r == ',':
			if len(open) > 0 && brackets == 0 {
				if call := open[len(open)-1]; call >= 0 && calls[call].argumentEnd < 0 {
					calls[call].argumentEnd = i
				}
			}
		case r == ':' && strings.HasPrefix(expression[i+1:], ":"):
			i += 2
			before = axis
			continue
		case xpathNameStart(r):
			end := i + size
			for end < len(expression) {
				next, nextSize := utf8.DecodeRuneInString(expression[end:])
				if !xpathNameStart(next) && !strings.ContainsRune("0123456789-.", next) {
					break
				}
				end += nextSize
			}
			parenthesis := end
			for parenthesis < len(expression) {
				next, nextSize := utf8.DecodeRuneInString(expression[parenthesis:])
				if !unicode.IsSpace(next) {
					break
				}
				parenthesis += nextSize
			}
			called := before != '/' && before != '@' && before != '$' && before != axis
			if expression[i:end] == function && called && brackets == 0 && strings.HasPrefix(expression[parenthesis:], "(") {
				open = append(open, len(calls))
				calls = append(calls, xpathCall{start: i, argument: parenthesis + 1, argumentEnd: -1})
				i = parenthesis + 1
				before = '('
				continue
			}
			i = end
			before = 'n'
			continue
		}
		before = r
		i += size
	}
	if len(open) > 0 || brackets != 0 {
		return nil
	}
	return calls
}

// xpathNameStart reports whether r starts a name to the engine's scanner: a
// letter, an underscore, and every character beyond ASCII that is no blank,
// which is more than the engine takes for a name, and so never cuts a name
// short of where the engine ends it. A digit, a hyphen and a dot go on a
// name and do not start one.
func xpathNameStart(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_' || r >= utf8.RuneSelf && !unicode.IsSpace(r)
}
