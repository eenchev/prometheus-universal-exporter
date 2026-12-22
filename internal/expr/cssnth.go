package expr

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"
)

// CSSSelector is a compiled CSS selector.
//
// cascadia matches it, except for :nth-child, :nth-last-child,
// :nth-of-type and :nth-last-of-type. For these cascadia counts an element's
// siblings anew for every element it is asked about, and for the last two
// of a formula all of them, so a table of forty thousand rows took longer
// than any probe may. Here a parent's children are counted once in a query.
type CSSSelector struct {
	whole cascadia.Selector
	// group is the selector taken apart at its nth pseudo-classes, and nil
	// for one that has none or that is not taken apart (splitCSS).
	group cssGroup
}

// Query returns what matches the elements of one document, which must not
// change meanwhile. It is for one goroutine and for one walk of the
// document, over which it remembers what it counted.
func (s *CSSSelector) Query() *CSSQuery { return &CSSQuery{selector: s} }

// CSSQuery matches the elements of one document (CSSSelector.Query).
type CSSQuery struct {
	selector *CSSSelector
	// places are the places of elements among their siblings, by which
	// siblings count and from which end: those of all children of a parent,
	// once one of them was found to have many.
	places [4]map[*html.Node]int
}

// Match says whether the selector matches n.
func (q *CSSQuery) Match(n *html.Node) bool {
	if q.selector.group == nil {
		return q.selector.whole(n)
	}
	return q.selector.group.match(q, n)
}

func compileCSS(selector string) (*CSSSelector, error) {
	whole, err := cascadia.Compile(selector)
	if err != nil {
		return nil, err
	}
	compiled := &CSSSelector{whole: whole}
	if group, ok := splitCSS(selector); ok {
		compiled.group = group
	}
	return compiled, nil
}

// cssGroup is a selector taken apart: it matches what one of its
// comma-separated alternatives does.
type cssGroup []cssAlternative

func (g cssGroup) match(q *CSSQuery, n *html.Node) bool {
	for _, alternative := range g {
		if alternative.match(q, n) {
			return true
		}
	}
	return false
}

// cssAlternative is one or more compounds, each with the combinator that
// stands before it: a blank, >, + or ~, and 0 before the first.
type cssAlternative []cssCompound

// cssCompound is what one element has to be: matched by rest, the compound
// without the parts below, by every nth, and by none of not.
type cssCompound struct {
	combinator byte
	rest       cascadia.Selector
	nth        []cssNth
	not        []cssGroup
}

func (a cssAlternative) match(q *CSSQuery, n *html.Node) bool {
	last := len(a) - 1
	if !a[last].match(q, n) {
		return false
	}
	before := a[:last]
	switch a[last].combinator {
	case ' ':
		for p := n.Parent; p != nil; p = p.Parent {
			if before.match(q, p) {
				return true
			}
		}
		return false
	case '>':
		return n.Parent != nil && before.match(q, n.Parent)
	case '+':
		for n = n.PrevSibling; n != nil; n = n.PrevSibling {
			if n.Type != html.TextNode && n.Type != html.CommentNode {
				return before.match(q, n)
			}
		}
		return false
	case '~':
		for n = n.PrevSibling; n != nil; n = n.PrevSibling {
			if before.match(q, n) {
				return true
			}
		}
		return false
	}
	return true
}

func (c *cssCompound) match(q *CSSQuery, n *html.Node) bool {
	if n.Type != html.ElementNode || c.rest != nil && !c.rest(n) {
		return false
	}
	for _, nth := range c.nth {
		if !nth.match(q, n) {
			return false
		}
	}
	for _, not := range c.not {
		if not.match(q, n) {
			return false
		}
	}
	return true
}

// cssNth is an nth pseudo-class: the element's place among its siblings,
// from the last if last is set and among those of its name if ofType is, is
// a*n+b for an n of 0 or more.
type cssNth struct {
	a, b         int
	last, ofType bool
}

func (s cssNth) match(q *CSSQuery, n *html.Node) bool {
	if n.Parent == nil {
		return false
	}
	i := q.place(n, s.last, s.ofType) - s.b
	if s.a == 0 {
		return i == 0
	}
	return i%s.a == 0 && i/s.a >= 0
}

// fewSiblings is how many siblings are counted for one element alone. Most
// elements have fewer, and counting them costs less than remembering them.
const fewSiblings = 32

// place is n's place among its siblings, from 1.
func (q *CSSQuery) place(n *html.Node, last, ofType bool) int {
	next := func(n *html.Node) *html.Node { return n.PrevSibling }
	first, forward := n.Parent.FirstChild, func(n *html.Node) *html.Node { return n.NextSibling }
	kind := 0
	if last {
		next, first, forward = forward, n.Parent.LastChild, next
		kind = 1
	}
	if ofType {
		kind += 2
	}
	if place, known := q.places[kind][n]; known {
		return place
	}
	place, walked := 1, 0
	for c := next(n); c != nil; c = next(c) {
		if walked++; walked > fewSiblings {
			place = 0
			break
		}
		if c.Type == html.ElementNode && (!ofType || c.Data == n.Data) {
			place++
		}
	}
	if place > 0 {
		return place
	}
	if q.places[kind] == nil {
		q.places[kind] = map[*html.Node]int{}
	}
	names := map[string]int{}
	for c := first; c != nil; c = forward(c) {
		if c.Type != html.ElementNode {
			continue
		}
		name := ""
		if ofType {
			name = c.Data
		}
		names[name]++
		q.places[kind][c] = names[name]
	}
	return q.places[kind][n]
}

// splitCSS takes a selector that cascadia compiled apart at its nth
// pseudo-classes. It reports false for one without any, and for one written
// with what it does not read, which cascadia matches as a whole: an escape,
// a comment or a regular expression, or an nth pseudo-class within another
// than :not().
func splitCSS(selector string) (cssGroup, bool) {
	lower := strings.ToLower(selector)
	if !strings.Contains(lower, ":nth-") || strings.ContainsAny(selector, `\`) || strings.Contains(selector, "/*") ||
		strings.Contains(selector, "#=") || strings.Contains(lower, ":matches") {
		return nil, false
	}
	s := &cssSplitter{text: selector}
	group, ok := s.group()
	return group, ok && s.at == len(selector) && s.found
}

type cssSplitter struct {
	text  string
	at    int
	found bool
}

const cssBlanks = " \t\r\n\f"

func (s *cssSplitter) blanks() bool {
	from := s.at
	for s.at < len(s.text) && strings.IndexByte(cssBlanks, s.text[s.at]) >= 0 {
		s.at++
	}
	return s.at > from
}

// group reads alternatives up to the end or a closing parenthesis.
func (s *cssSplitter) group() (cssGroup, bool) {
	var group cssGroup
	for {
		s.blanks()
		var alternative cssAlternative
		combinator := byte(0)
		for {
			compound, ok := s.compound()
			if !ok {
				return nil, false
			}
			compound.combinator = combinator
			alternative = append(alternative, compound)
			combinator = 0
			if s.blanks() {
				combinator = ' '
			}
			if s.at == len(s.text) || s.text[s.at] == ',' || s.text[s.at] == ')' {
				break
			}
			if c := s.text[s.at]; c == '>' || c == '+' || c == '~' {
				combinator = c
				s.at++
				s.blanks()
			}
			if combinator == 0 {
				return nil, false
			}
		}
		group = append(group, alternative)
		if s.at == len(s.text) || s.text[s.at] == ')' {
			return group, true
		}
		s.at++
	}
}

// compound reads what one element has to be.
func (s *cssSplitter) compound() (cssCompound, bool) {
	var c cssCompound
	var rest strings.Builder
	from := s.at
	for s.at < len(s.text) && strings.IndexByte(cssBlanks+",)>+~", s.text[s.at]) < 0 {
		start := s.at
		switch s.text[s.at] {
		case '[':
			if !s.skip('[', ']') {
				return c, false
			}
		case ':':
			s.at++
			for s.at < len(s.text) && (s.text[s.at] == '-' || s.text[s.at]|0x20 >= 'a' && s.text[s.at]|0x20 <= 'z') {
				s.at++
			}
			name := strings.ToLower(s.text[start+1 : s.at])
			if s.at == len(s.text) || s.text[s.at] != '(' {
				break
			}
			open := s.at
			if !s.skip('(', ')') {
				return c, false
			}
			argument := s.text[open+1 : s.at-1]
			switch {
			case strings.HasPrefix(name, "nth-"):
				nth, ok := parseCSSNth(name, argument)
				if !ok {
					return c, false
				}
				c.nth = append(c.nth, nth)
				s.found = true
				continue
			case name == "not" && strings.Contains(strings.ToLower(argument), ":nth-"):
				within := &cssSplitter{text: argument}
				not, ok := within.group()
				if !ok || within.at != len(argument) {
					return c, false
				}
				c.not = append(c.not, not)
				s.found = s.found || within.found
				continue
			}
		default:
			s.at++
		}
		rest.WriteString(s.text[start:s.at])
	}
	if s.at == from {
		return c, false
	}
	if rest.Len() > 0 {
		compiled, err := cascadia.Compile(rest.String())
		if err != nil {
			return c, false
		}
		c.rest = compiled
	}
	return c, true
}

// skip passes what is between open, where it stands, and the closing that
// belongs to it. Neither counts in quotes.
func (s *cssSplitter) skip(open, closing byte) bool {
	depth, quote := 0, byte(0)
	for ; s.at < len(s.text); s.at++ {
		switch c := s.text[s.at]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == open:
			depth++
		case c == closing:
			if depth--; depth == 0 {
				s.at++
				return true
			}
		}
	}
	return false
}

var cssNthFormula = regexp.MustCompile(`^(?:([+-]?\d*)n(?:[ \t\r\n\f]*([+-])[ \t\r\n\f]*(\d+))?|([+-]?\d+))$`)

func parseCSSNth(name, formula string) (cssNth, bool) {
	var nth cssNth
	switch name {
	case "nth-child":
	case "nth-last-child":
		nth.last = true
	case "nth-of-type":
		nth.ofType = true
	case "nth-last-of-type":
		nth.last, nth.ofType = true, true
	default:
		return nth, false
	}
	formula = strings.ToLower(strings.Trim(formula, cssBlanks))
	switch formula {
	case "odd":
		nth.a, nth.b = 2, 1
		return nth, true
	case "even":
		nth.a = 2
		return nth, true
	}
	m := cssNthFormula.FindStringSubmatch(formula)
	if m == nil {
		return nth, false
	}
	a, b := m[1], m[2]+m[3]
	switch {
	case m[4] != "":
		a, b = "0", m[4]
	case a == "" || a == "+" || a == "-":
		a += "1"
	}
	if b == "" {
		b = "0"
	}
	var errA, errB error
	nth.a, errA = strconv.Atoi(a)
	nth.b, errB = strconv.Atoi(b)
	return nth, errA == nil && errB == nil
}
