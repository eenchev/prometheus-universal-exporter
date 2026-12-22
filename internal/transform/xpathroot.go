package transform

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/antchfx/htmlquery"
	"github.com/antchfx/xmlquery"
	"github.com/antchfx/xpath"
	"golang.org/x/net/html"
)

// A label's expression is evaluated at the node its rule selected. An
// absolute path in it (/status/@site, //status, a predicate that compares
// with //y/@id) starts at the document, as XPath defines. The engine's
// navigators (antchfx/xmlquery and htmlquery, as pinned in go.mod) do not
// do this. A navigator takes the node it was made at as its root. So from a
// selected node, `/` and `//` meant that node and found nothing beneath it,
// and the label was silently left off every series, while ../@site and
// ancestor::status/@site worked.
//
// So a label that may reach the root is evaluated from a navigator whose
// root is the document's root (xpathStart). It is the library's
// navigator with three moves replaced. MoveToRoot goes to the top of the
// tree the node is in. Copy gives another navigator of the same kind. MoveTo
// takes the other navigator's place whole; the library's version refuses
// this for a navigator with another root. Nothing else in the engine
// (antchfx/xpath v1.4.1) asks a navigator for its root. An absolute path is
// the only caller of MoveToRoot, and node order is found by walking to the
// top through MoveToParent.
//
// Whether a label may reach the root is decided once per rule, from its
// expression (xpathReachesRoot), and kept in its plan. Every other label is
// evaluated as before, with the node for its root.
//
// Every evaluation goes through a navigator made here (xmlCursor,
// htmlCursor), which is also where the engine is stopped when the probe's
// time is up (xpathstop.go).

// xpathStart is how the engine is started: document says the root of the
// evaluation is the document and not the node it starts at, and stop ends
// it when the transform's context is done, nil for one that nothing ends.
type xpathStart struct {
	document bool
	stop     *xpathStop
}

// xmlStart and htmlStart are xpathStart for each kind of document.
type (
	xmlStart  xpathStart
	htmlStart xpathStart
)

// xmlCursor is xmlquery's navigator, started as start says.
type xmlCursor struct {
	xmlquery.NodeNavigator
	start xmlStart
}

// MoveToRoot moves to the node the evaluation started at or, with the
// document for the root, to the top of the tree the node is in.
func (x *xmlCursor) MoveToRoot() {
	if !x.start.document {
		x.NodeNavigator.MoveToRoot()
		return
	}
	top := x.Current()
	for top.Parent != nil {
		top = top.Parent
	}
	x.NodeNavigator = *xmlquery.CreateXPathNavigator(top)
}

// Copy is another navigator at the same place. The engine copies one at
// every step it takes, so this is where it is stopped.
func (x *xmlCursor) Copy() xpath.NodeNavigator {
	x.start.stop.check()
	other := *x
	return &other
}

// MoveTo moves to where other is, in the same document.
func (x *xmlCursor) MoveTo(other xpath.NodeNavigator) bool {
	to, ok := other.(*xmlCursor)
	if ok {
		x.NodeNavigator = to.NodeNavigator
	}
	return ok
}

// navigate starts an evaluation at node, an attribute a rule selected too
// (xmlNavigator).
func (s xmlStart) navigate(node *xmlquery.Node) xpath.NodeNavigator {
	return &xmlCursor{xmlNavigator(node), s}
}

// one is the first node e selects from node.
func (s xmlStart) one(node *xmlquery.Node, e *xpath.Expr) (*xmlquery.Node, bool) {
	it := e.Select(s.navigate(node))
	if !it.MoveNext() {
		return nil, false
	}
	return xmlSelected(&it.Current().(*xmlCursor).NodeNavigator), true
}

// all are the nodes e selects from root, each once, in the engine's order.
func (s xmlStart) all(root *xmlquery.Node, e *xpath.Expr) []*xmlquery.Node {
	return selectedNodes(e, s.navigate(root), s.stop, func(at xpath.NodeNavigator) *xmlquery.Node {
		return xmlSelected(&at.(*xmlCursor).NodeNavigator)
	})
}

// htmlCursor is htmlquery's navigator, as xmlCursor is xmlquery's.
type htmlCursor struct {
	htmlquery.NodeNavigator
	start htmlStart
}

// MoveToRoot moves to the root, as xmlCursor's does.
func (h *htmlCursor) MoveToRoot() {
	if !h.start.document {
		h.NodeNavigator.MoveToRoot()
		return
	}
	top := h.Current()
	for top.Parent != nil {
		top = top.Parent
	}
	h.NodeNavigator = *htmlquery.CreateXPathNavigator(top)
}

// Copy is another navigator at the same place, and where the engine is
// stopped.
func (h *htmlCursor) Copy() xpath.NodeNavigator {
	h.start.stop.check()
	other := *h
	return &other
}

// MoveTo moves to where other is, in the same document.
func (h *htmlCursor) MoveTo(other xpath.NodeNavigator) bool {
	to, ok := other.(*htmlCursor)
	if ok {
		h.NodeNavigator = to.NodeNavigator
	}
	return ok
}

// navigate starts an evaluation at node, an attribute a rule selected too
// (htmlNavigator).
func (s htmlStart) navigate(node *html.Node) xpath.NodeNavigator {
	return &htmlCursor{htmlNavigator(node), s}
}

// one is the first node e selects from node, an attribute as htmlSelected
// makes one.
func (s htmlStart) one(node *html.Node, e *xpath.Expr) (*html.Node, bool) {
	it := e.Select(s.navigate(node))
	if !it.MoveNext() {
		return nil, false
	}
	return htmlSelected(&it.Current().(*htmlCursor).NodeNavigator), true
}

// all are the nodes e selects from root, each once, in the engine's order.
func (s htmlStart) all(root *html.Node, e *xpath.Expr) []*html.Node {
	return selectedNodes(e, s.navigate(root), s.stop, func(at xpath.NodeNavigator) *html.Node {
		return htmlSelected(&at.(*htmlCursor).NodeNavigator)
	})
}

// selectedNodes are the nodes e selects from a navigator, in the engine's
// order, as node makes one of where the engine is.
func selectedNodes[N comparable](e *xpath.Expr, from xpath.NodeNavigator, stop *xpathStop, node func(xpath.NodeNavigator) N) []N {
	var selected []N
	for it := e.Select(from); it.MoveNext(); {
		stop.check()
		selected = append(selected, node(it.Current()))
	}
	return selected
}

// startedXPathNodes is nodes with the engine started as start says.
// Everything else of nodes is as it was.
func startedXPathNodes[N comparable](nodes xpathNodes[N], start xpathStart) xpathNodes[N] {
	switch started := any(&nodes).(type) {
	case *xpathNodes[*xmlquery.Node]:
		s := xmlStart(start)
		started.navigate, started.one, started.all = s.navigate, s.one, s.all
	case *xpathNodes[*html.Node]:
		s := htmlStart(start)
		started.navigate, started.one, started.all = s.navigate, s.one, s.all
	}
	return nodes
}

// rootedXPathNodes is nodes with the document for the root of every
// evaluation: what a label that may reach the root is evaluated with
// (engineXPathLabel).
func rootedXPathNodes[N comparable](nodes xpathNodes[N]) xpathNodes[N] {
	if nodes.rooted != nil {
		return *nodes.rooted
	}
	return startedXPathNodes(nodes, xpathStart{document: true})
}

// xpathReachesRoot reports whether an XPath expression contains an absolute
// path (one that starts with / or //) anywhere: at its start, in a
// predicate, an argument or an operand. It decides from the expression as
// written, using the tokens the engine's parser reads (antchfx/xpath's
// scanner). A slash starts an absolute path where an operand is expected:
// at the start, or after an operator, an opening bracket or a comma. After
// anything that ends an operand (a name, a closing bracket, a dot, a number
// or a string) it is a step of the preceding path. A `*` and the names and,
// or, div and mod are operators after an operand and names where an operand
// is expected. So `../div/span` and `*/name` have no absolute path, and
// `a div /b` and `2*/b` have one. A slash inside a string is not a path.
//
// When in doubt the answer is yes. An expression wrongly said to reach the
// root is evaluated a little slower and gives the same result. One wrongly
// said not to would lose its label.
func xpathReachesRoot(expression string) bool {
	// operand says the token before ended an operand, so a slash after it
	// goes on with its path and a `*` or an operator's name is an operator.
	operand := false
	for i := 0; i < len(expression); {
		c, size := rune(expression[i]), 1
		if c >= utf8.RuneSelf {
			c, size = utf8.DecodeRuneInString(expression[i:])
		}
		switch {
		case unicode.IsSpace(c):
			i += size
		case c == '/':
			if !operand {
				return true
			}
			i++
			if i < len(expression) && expression[i] == '/' {
				i++
			}
			operand = false
		case c == '\'' || c == '"':
			end := strings.IndexByte(expression[i+1:], expression[i])
			if end < 0 {
				// An unclosed string, which does not compile.
				return true
			}
			i += end + 2
			operand = true
		case c == ')' || c == ']':
			i++
			operand = true
		case c == '*':
			// A multiplication after an operand, and any name otherwise.
			i++
			operand = !operand
		case c == '.':
			// The node itself, its parent, or a number as .5 is.
			i++
			if i < len(expression) && expression[i] == '.' {
				i++
			} else {
				i = xpathDigitsEnd(expression, i)
			}
			operand = true
		case c >= '0' && c <= '9':
			i = xpathDigitsEnd(expression, i)
			if i < len(expression) && expression[i] == '.' {
				i = xpathDigitsEnd(expression, i+1)
			}
			operand = true
		case xpathNameStart(c):
			start := i
			i = xpathNameEnd(expression, i)
			name, axis := expression[start:i], false
			switch {
			case strings.HasPrefix(expression[i:], "::"):
				axis, i = true, i+2
			case strings.HasPrefix(expression[i:], ":"):
				// prefix:name and prefix:* are one name, and no operator.
				name, i = "", i+1
				if i < len(expression) && expression[i] == '*' {
					i++
				} else {
					i = xpathNameEnd(expression, i)
				}
			default:
				// The colons of an axis may stand apart from its name.
				if after := xpathBlanksEnd(expression, i); strings.HasPrefix(expression[after:], "::") {
					axis, i = true, after+2
				}
			}
			// An axis is followed by the name it reads, and an operator by
			// its operand; any other name ends one.
			operand = !axis && (!operand || name != "and" && name != "or" && name != "div" && name != "mod")
		default:
			// An operator, an opening bracket, a comma, the @ of an
			// attribute or the $ of a variable: an operand follows. So it
			// does, to be on the safe side, after anything not known here.
			i += size
			operand = false
		}
	}
	return false
}

// xpathNameStart reports whether c can start a name, as the engine's
// scanner decides: a letter or an underscore. Every non-ASCII character
// counts as one, except a blank, which the caller checks first. An
// expression with a non-ASCII character that is not a name start does not
// compile.
func xpathNameStart(c rune) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_' || c >= utf8.RuneSelf
}

// xpathNameEnd is where the name at expression[i:] ends: at the first
// character that is no part of a name, which a digit, a hyphen and a dot
// after its start are, and a colon, a slash and a blank are not.
func xpathNameEnd(expression string, i int) int {
	for i < len(expression) {
		c, size := rune(expression[i]), 1
		if c >= utf8.RuneSelf {
			c, size = utf8.DecodeRuneInString(expression[i:])
		}
		if unicode.IsSpace(c) || !xpathNameStart(c) && (c < '0' || c > '9') && c != '-' && c != '.' {
			break
		}
		i += size
	}
	return i
}

// xpathDigitsEnd is where the digits at expression[i:] end.
func xpathDigitsEnd(expression string, i int) int {
	for i < len(expression) && expression[i] >= '0' && expression[i] <= '9' {
		i++
	}
	return i
}

// xpathBlanksEnd is where the blanks at expression[i:] end.
func xpathBlanksEnd(expression string, i int) int {
	for i < len(expression) {
		c, size := rune(expression[i]), 1
		if c >= utf8.RuneSelf {
			c, size = utf8.DecodeRuneInString(expression[i:])
		}
		if !unicode.IsSpace(c) {
			break
		}
		i += size
	}
	return i
}
