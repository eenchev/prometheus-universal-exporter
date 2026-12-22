package transform

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/antchfx/htmlquery"
	"github.com/antchfx/xmlquery"
	"github.com/antchfx/xpath"
	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The xpath transform, over XML and HTML: the navigators of each kind of
// document, the text of an element, and the rules evaluated per metric or
// per node.

// xpathNodes is what the XPath transform needs of a parsed document, so one
// implementation serves XML, through xmlquery, and HTML, through htmlquery.
type xpathNodes[N comparable] struct {
	// kind names the language in errors: "XPath" or "HTML XPath".
	kind string
	// html says the document is HTML, which has no namespaces: a label
	// that is an attribute is read by its whole name as written, a colon
	// included (ownAttributeLabel).
	html bool
	all  func(root N, e *xpath.Expr) []N
	one  func(node N, e *xpath.Expr) (N, bool)
	attr func(node N, name string) string
	text func(node N) string
	// navigate starts an evaluation at node, for an expression whose result
	// is a number, a string or a boolean rather than nodes.
	navigate func(node N) xpath.NodeNavigator
	// rooted is the same with the document for the root of every evaluation
	// (rootedXPathNodes). withXPathStop sets it, so that a label reaching the
	// root does not make it anew at each node.
	rooted *xpathNodes[N]
	// parent, first and next are the tree's links. leaf is the text of a node
	// that has its own text rather than its children's: a text node's text,
	// and a comment's, which is none, since a comment is no part of the text
	// around it. text reads them, so that selectedTexts reads the text of
	// nested nodes once. Of a comment that is itself selected, text gives
	// what it says, as XPath's string() does.
	parent, first, next func(node N) (N, bool)
	leaf                func(node N) (string, bool)
	// apart reports whether node's text is no part of the text of a node
	// around it, as that of a script and a style element of HTML is not
	// (htmlText); nil where every node's is, which is XML.
	apart func(node N) bool
	// What a label read by walking the tree needs (fastXPathLabel), each as
	// the engine's navigator of the document sees it: whether node is an
	// element (the only kind of node a walk starts from); the value of node's
	// first attribute with a given unprefixed name; its first child element
	// with such a name; and its first child that text() selects.
	element   func(node N) bool
	attribute func(node N, name string) (string, bool)
	child     func(node N, name string) (N, bool)
	firstText func(node N) (N, bool)
	// selectedAttribute is the value of node when node is an attribute a
	// rule selected, as `//@id` selects them: the label text() is that
	// value (xpathLabels).
	selectedAttribute func(node N) (string, bool)
}

// linked is a link of a tree as xpathNodes gives one: no node is none.
func linked[N comparable](node N) (N, bool) {
	var none N
	return node, node != none
}

// xmlNavigator is where the XPath engine starts from for node. For an
// attribute a rule selected, as `//@id` does, it starts at the attribute on
// its element. xmlquery hands over a selected attribute as a separate node,
// and its navigator cannot start from that node: it panics, saying it does
// not know the node's type. So the navigator starts on the element and moves
// to the attribute with that name, prefix, namespace and value (xmlSelected):
// a:id="1" and b:id="1" are two attributes. From there `.` is the
// attribute's value, `name()` its name and `..` its element, as in XPath, and
// `text()` selects nothing. The label text() is given the value without the
// engine (xpathLabels).
func xmlNavigator(node *xmlquery.Node) xmlquery.NodeNavigator {
	if node.Type != xmlquery.AttributeNode || node.Parent == nil {
		return *xmlquery.CreateXPathNavigator(node)
	}
	value := ""
	if node.FirstChild != nil {
		value = node.FirstChild.Data
	}
	at := xmlquery.CreateXPathNavigator(node.Parent)
	for at.MoveToNextAttribute() {
		if at.LocalName() == node.Data && at.Prefix() == node.Prefix && at.NamespaceURL() == node.NamespaceURI && at.Value() == value {
			return *at
		}
	}
	// The element no longer has the attribute, which nothing here brings
	// about: its element stands in for it.
	return *xmlquery.CreateXPathNavigator(node.Parent)
}

// xmlSelected is the node an expression selected, where the engine stands at
// it. An attribute becomes the node xmlquery makes of one, with the
// attribute's prefix and namespace besides, which xmlNavigator finds it by.
func xmlSelected(at *xmlquery.NodeNavigator) *xmlquery.Node {
	if at.NodeType() != xpath.AttributeNode {
		return at.Current()
	}
	value := &xmlquery.Node{Type: xmlquery.TextNode, Data: at.Value()}
	return &xmlquery.Node{Parent: at.Current(), Type: xmlquery.AttributeNode, Data: at.LocalName(), Prefix: at.Prefix(), NamespaceURI: at.NamespaceURL(), FirstChild: value, LastChild: value}
}

var xmlNodes = xpathNodes[*xmlquery.Node]{
	kind: "XPath",
	all: func(root *xmlquery.Node, e *xpath.Expr) []*xmlquery.Node {
		return xmlStart{}.all(root, e)
	},
	one: func(node *xmlquery.Node, e *xpath.Expr) (*xmlquery.Node, bool) {
		return xmlStart{}.one(node, e)
	},
	attr: func(node *xmlquery.Node, name string) string { return node.SelectAttr(name) },
	text: func(node *xmlquery.Node) string {
		if node.Type == xmlquery.CommentNode {
			return node.Data
		}
		return node.InnerText()
	},
	navigate: func(node *xmlquery.Node) xpath.NodeNavigator { return xmlStart{}.navigate(node) },
	parent:   func(node *xmlquery.Node) (*xmlquery.Node, bool) { return linked(node.Parent) },
	first:    func(node *xmlquery.Node) (*xmlquery.Node, bool) { return linked(node.FirstChild) },
	next:     func(node *xmlquery.Node) (*xmlquery.Node, bool) { return linked(node.NextSibling) },
	leaf: func(node *xmlquery.Node) (string, bool) {
		switch node.Type {
		case xmlquery.TextNode, xmlquery.CharDataNode:
			return node.Data, true
		case xmlquery.CommentNode:
			return "", true
		}
		return "", false
	},
	element: func(node *xmlquery.Node) bool { return node.Type == xmlquery.ElementNode },
	// xmlquery's navigator finds attributes on an element alone, and tells
	// one with a prefix by the Space of its name.
	attribute: func(node *xmlquery.Node, name string) (string, bool) {
		if node.Type != xmlquery.ElementNode {
			return "", false
		}
		// A default namespace's declaration is no attribute to XPath.
		if name == "xmlns" {
			return "", false
		}
		for i := range node.Attr {
			if attr := &node.Attr[i]; attr.Name.Local == name && attr.Name.Space == "" {
				return attr.Value, true
			}
		}
		return "", false
	},
	// It reads a processing instruction as an element named by its target.
	child: func(node *xmlquery.Node, name string) (*xmlquery.Node, bool) {
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if (child.Type == xmlquery.ElementNode || child.Type == xmlquery.ProcessingInstruction) && child.Data == name && child.Prefix == "" {
				return child, true
			}
		}
		return nil, false
	},
	// It reads text, CDATA and a directive as text, and when it moves from
	// one child to the next it passes over text that is all blanks, which
	// it does not when it moves to the first child.
	firstText: func(node *xmlquery.Node) (*xmlquery.Node, bool) {
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if child != node.FirstChild && child.Type == xmlquery.TextNode && strings.TrimSpace(child.Data) == "" {
				continue
			}
			switch child.Type {
			case xmlquery.TextNode, xmlquery.CharDataNode, xmlquery.NotationNode:
				return child, true
			}
		}
		return nil, false
	},
	selectedAttribute: func(node *xmlquery.Node) (string, bool) {
		if node.Type != xmlquery.AttributeNode {
			return "", false
		}
		return node.InnerText(), true
	},
}

// htmlAttribute is the value of node's attribute with the given name, as
// the document writes it. The parser keeps an attribute's whole name, colon
// included, as its key. The exception is attributes that HTML itself gives
// a namespace inside svg and math (xlink:href, xml:lang, xmlns:xlink), which
// it splits in two. Those are still found by the name as written. An
// attribute found by its key comes first, as it always did.
func htmlAttribute(node *html.Node, name string) (string, bool) {
	if node.Type != html.ElementNode {
		return "", false
	}
	for i := range node.Attr {
		if node.Attr[i].Key == name {
			return node.Attr[i].Val, true
		}
	}
	if prefix, local, prefixed := strings.Cut(name, ":"); prefixed && prefix != "" {
		for i := range node.Attr {
			if node.Attr[i].Namespace == prefix && node.Attr[i].Key == local {
				return node.Attr[i].Val, true
			}
		}
	}
	return "", false
}

// htmlSelected is the node an expression selected, where the engine stands
// at it. An attribute (as `//td/@data-value` selects) becomes a node made
// the way htmlquery makes one: an element by type, named after the
// attribute, holding the value as its text. Unlike htmlquery's node, it has
// the attribute's element as its parent. Without the parent, nothing but its
// own value and name could be read from a selected attribute. A label
// `../@data-server`, `../../@id` or `name(..)` was then left off every
// series of the rule, which became duplicates of one, while the same rule
// over XML told them apart.
func htmlSelected(at *htmlquery.NodeNavigator) *html.Node {
	if at.NodeType() != xpath.AttributeNode {
		return at.Current()
	}
	value := &html.Node{Type: html.TextNode, Data: at.Value()}
	return &html.Node{Parent: at.Current(), Type: html.ElementNode, Data: at.LocalName(), FirstChild: value, LastChild: value}
}

// selectedHTMLAttribute reports whether node is one that htmlSelected made of
// an attribute, and not an element of the document. Such a node has its
// element as parent but is not a child of it, which no node of a parsed
// document is.
func selectedHTMLAttribute(node *html.Node) bool {
	return node.Type == html.ElementNode && node.Parent != nil && node.PrevSibling == nil && node.Parent.FirstChild != node
}

// htmlNavigator is where the XPath engine starts from for node, as
// xmlNavigator is for XML. For an attribute a rule selected, it starts at
// the attribute on its element, found by name and value. From there `.` is
// the attribute's value, `name()` its name and `..` its element, as in
// XPath. Any other node is started from as htmlquery starts.
func htmlNavigator(node *html.Node) htmlquery.NodeNavigator {
	if !selectedHTMLAttribute(node) {
		return *htmlquery.CreateXPathNavigator(node)
	}
	value := ""
	if node.FirstChild != nil {
		value = node.FirstChild.Data
	}
	at := htmlquery.CreateXPathNavigator(node.Parent)
	for at.MoveToNextAttribute() {
		if at.LocalName() == node.Data && at.Value() == value {
			return *at
		}
	}
	// The element no longer has the attribute, which nothing here brings
	// about: its element stands in for it.
	return *htmlquery.CreateXPathNavigator(node.Parent)
}

// htmlTextApart reports whether node is a script or a style element, whose
// text is no part of the text of an element around it (htmlText).
func htmlTextApart(node *html.Node) bool {
	return node.Type == html.ElementNode && (node.DataAtom == atom.Script || node.DataAtom == atom.Style)
}

// htmlText is the text of an HTML node as the css and xpath transforms read
// it: the text of every text node beneath it, without comments, and without
// anything inside a script or style element beneath it, which is code and
// not content. goquery's Text and htmlquery's InnerText, used before,
// included those: a cell holding a number and an inline script read as
// "6var n = 6;", which is not a number. The node itself may be a script or
// a style, or a text node inside one. A rule that selects one reads its
// text, such as the JSON a page was rendered from or a figure in an inline
// script. A page without a script or style in the read part costs no more
// than before: one walk of what is beneath the node. For an element that
// holds one text node and nothing else, as a value or label cell nearly
// always does, that text is used as is, without building the string anew.
// The text of a comment that is itself the node is what the comment says.
func htmlText(node *html.Node) string {
	if node.Type == html.CommentNode {
		return node.Data
	}
	if only := node.FirstChild; only != nil && only.NextSibling == nil && only.Type == html.TextNode {
		return only.Data
	}
	var text strings.Builder
	writeHTMLText(&text, node)
	return text.String()
}

func writeHTMLText(text *strings.Builder, node *html.Node) {
	switch node.Type {
	case html.TextNode:
		text.WriteString(node.Data)
		return
	case html.CommentNode:
		return
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		if !htmlTextApart(child) {
			writeHTMLText(text, child)
		}
	}
}

var htmlNodes = xpathNodes[*html.Node]{
	kind: "HTML XPath",
	html: true,
	all: func(root *html.Node, e *xpath.Expr) []*html.Node {
		return htmlStart{}.all(root, e)
	},
	one: func(node *html.Node, e *xpath.Expr) (*html.Node, bool) {
		return htmlStart{}.one(node, e)
	},
	attr: func(node *html.Node, name string) string {
		if selectedHTMLAttribute(node) {
			// A selected attribute has none of its own: asked for by its
			// own name it gives its value, as xmlquery's does and as
			// htmlquery's did while it had no parent.
			if name == node.Data {
				return htmlText(node)
			}
			return ""
		}
		if value := htmlquery.SelectAttr(node, name); value != "" {
			return value
		}
		value, _ := htmlAttribute(node, name)
		return value
	},
	text:     htmlText,
	navigate: func(node *html.Node) xpath.NodeNavigator { return htmlStart{}.navigate(node) },
	parent:   func(node *html.Node) (*html.Node, bool) { return linked(node.Parent) },
	first:    func(node *html.Node) (*html.Node, bool) { return linked(node.FirstChild) },
	next:     func(node *html.Node) (*html.Node, bool) { return linked(node.NextSibling) },
	leaf: func(node *html.Node) (string, bool) {
		switch node.Type {
		case html.TextNode:
			return node.Data, true
		case html.CommentNode:
			return "", true
		}
		return "", false
	},
	apart: htmlTextApart,
	// A selected attribute counts as an element to the walks of
	// fastXPathLabel, as it did when it had no parent. Its text is its value,
	// it has nothing beneath it but that, and its parent is its element. So
	// each walk reads from it what the engine reads from the attribute,
	// without the engine (TestXPathLabelFastPathsAgreeWithTheEngine).
	element: func(node *html.Node) bool { return node.Type == html.ElementNode },
	// htmlquery's navigator finds attributes on an element alone, by key,
	// and knows no prefix or namespace of an attribute or an element.
	attribute: htmlAttribute,
	child: func(node *html.Node, name string) (*html.Node, bool) {
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.ElementNode && child.Data == name {
				return child, true
			}
		}
		return nil, false
	},
	firstText: func(node *html.Node) (*html.Node, bool) {
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == html.TextNode {
				return child, true
			}
		}
		return nil, false
	},
	selectedAttribute: func(node *html.Node) (string, bool) {
		if !selectedHTMLAttribute(node) {
			return "", false
		}
		return htmlText(node), true
	},
}

// selectedTexts gives the text of each node a rule selected. A node's text is
// that of everything beneath it. Where the selected nodes nest, as with
// //section over sections within sections, reading each node on its own
// reads the innermost once for every node around it: the square of the
// depth, for nodes nested one in the next. So once a node is found inside the
// node selected before it (in document order, the first nested node is), the
// outer node's text is read in a single walk. That walk notes where each
// selected node beneath it starts and ends, and their texts are parts of it.
// Nodes that do not nest are read as before, each on its own.
type selectedTexts[N comparable] struct {
	nodes    xpathNodes[N]
	selected []N
	// last is the node selected before the one asked for, while no nesting
	// has been found. lastHolds reports that last has a node beneath it that
	// could hold another. Without one (an element holding a value has none),
	// the next node is not checked for where it lies.
	last      N
	hasLast   bool
	lastHolds bool
	// index is where each selected node is in selected, and texts the text
	// of those a walk has read, which have marks: all set once nesting is
	// found.
	index map[N]int
	texts []string
	have  []bool
}

// text is the text of selected[i], as nodes.text gives it.
func (s *selectedTexts[N]) text(i int) string {
	node := s.selected[i]
	if s.index == nil {
		if !s.hasLast || !s.lastHolds || !s.within(node, s.last) {
			s.last, s.hasLast, s.lastHolds = node, true, s.holds(node)
			return nodeText(s.nodes, node)
		}
		s.index = make(map[N]int, len(s.selected))
		for at, selected := range s.selected {
			s.index[selected] = at
		}
		s.texts, s.have = make([]string, len(s.selected)), make([]bool, len(s.selected))
		s.walk(s.last)
	}
	// A node selected twice is read as its last place in selected.
	at := s.index[node]
	if !s.have[at] {
		s.walk(node)
	}
	return s.texts[at]
}

// holds reports whether node has a child that is not a leaf, beneath which
// a selected node could nest.
func (s *selectedTexts[N]) holds(node N) bool {
	for child, ok := s.nodes.first(node); ok; child, ok = s.nodes.next(child) {
		if _, leaf := s.nodes.leaf(child); !leaf {
			return true
		}
	}
	return false
}

// within reports whether node lies beneath ancestor.
func (s *selectedTexts[N]) within(node, ancestor N) bool {
	for parent, ok := s.nodes.parent(node); ok; parent, ok = s.nodes.parent(parent) {
		if parent == ancestor {
			return true
		}
	}
	return false
}

// walk reads the text of top, which is itself selected, and of every
// selected node beneath it, in one pass. A node whose text is not part of
// the text around it (xpathNodes.apart) is skipped with everything selected
// within it, and text then reads each of those on its own.
func (s *selectedTexts[N]) walk(top N) {
	type span struct{ at, start, end int }
	var text strings.Builder
	var spans []span
	var read func(node N)
	read = func(node N) {
		at, selected := s.index[node]
		start := text.Len()
		if own, leaf := s.nodes.leaf(node); leaf {
			if own == "" && selected {
				// A comment that is itself selected: what it says is no
				// part of the text around it.
				s.texts[at], s.have[at] = s.nodes.text(node), true
				return
			}
			text.WriteString(own)
		} else {
			for child, ok := s.nodes.first(node); ok; child, ok = s.nodes.next(child) {
				if s.nodes.apart == nil || !s.nodes.apart(child) {
					read(child)
				}
			}
		}
		if selected {
			spans = append(spans, span{at, start, text.Len()})
		}
	}
	read(top)
	whole := text.String()
	for _, span := range spans {
		s.texts[span.at], s.have[span.at] = whole[span.start:span.end], true
	}
}

func transformXPath(ctx context.Context, root *xmlquery.Node, rules []model.MetricRule, c *model.Collector, namespaces map[string]string) (*model.MetricSet, error) {
	return transformXPathNodes(ctx, root, xmlNodes, rules, c, boundNamespaces(namespaces))
}

// transformHTMLXPath runs XPath over the document the html decoder already
// parsed. goquery and htmlquery both build it with html.Parse, so the
// document's root node is what htmlquery would have parsed from the body,
// except for the content of its templates (decode.ParseHTML).
func transformHTMLXPath(ctx context.Context, doc *goquery.Document, rules []model.MetricRule, c *model.Collector) (*model.MetricSet, error) {
	return transformXPathNodes(ctx, doc.Nodes[0], htmlNodes, rules, c, nil)
}

// transformXPathNodes evaluates each rule's expression against the document
// and makes a series of every node it selects. An expression that computes a
// value instead of selecting nodes (count(//job), sum(//size),
// string(/status/@load), a comparison) makes one series of that value, with
// a boolean as 1 or 0. A label is a constant, an attribute of the node
// (@name), the text of the first node a relative expression selects, or the
// value a relative expression computes, as normalize-space(@name).
// xpathValue evaluates e at node when e computes a value (a number, a string
// or a boolean) instead of selecting nodes; computed reports which.
func xpathValue[N comparable](nodes xpathNodes[N], node N, e *xpath.Expr) (value any, computed bool) {
	switch result := e.Evaluate(nodes.navigate(node)).(type) {
	case float64, string, bool:
		return result, true
	}
	return nil, false
}

// xpathText is a computed value as label text. A number is written as a jq
// or yq label writes it (labelNumber): count(//item) * 2000000 is 4000000,
// not Go's shortest 4e+06, so the same number reads the same whichever
// language computed it. A boolean is true or false.
func xpathText(value any) string {
	switch v := value.(type) {
	case float64:
		return labelNumber(v)
	case bool:
		return strconv.FormatBool(v)
	case string:
		return v
	}
	return ""
}

// addComputedXPathSeries makes the one series of a rule whose expression
// computes a value. A number that is not one (number() of text, NaN) and an
// empty or non-numeric string are the rule's missing value. So is a sum()
// over text that is not a number, which never comes here (xpathSumRule).
func addComputedXPathSeries[N comparable](ctx context.Context, out *model.MetricSet, nodes xpathNodes[N], root N, rule model.MetricRule, c *model.Collector, plan []xpathLabel, value any) error {
	var number float64
	var problem error
	switch v := value.(type) {
	case float64:
		if math.IsNaN(v) {
			problem = model.MarkError(fmt.Errorf("metric %q %s %q computed NaN, not a number", rule.Name, nodes.kind, rule.Expression), model.ErrMissingValue)
		}
	case string:
		if isBlank(v) {
			problem = model.MarkError(fmt.Errorf("metric %q %s %q computed an empty string", rule.Name, nodes.kind, rule.Expression), model.ErrMissingValue)
		}
	}
	if problem == nil {
		n, err := ruleValue(rule, value)
		if err != nil {
			problem = fmt.Errorf("metric %q: %w", rule.Name, err)
		}
		number = n
	}
	if problem != nil {
		if errors.Is(problem, model.ErrMissingValue) && !requiredRule(rule, c) {
			return nil
		}
		return ruleError(ctx, c, rule, problem)
	}
	if unreadable := unreadableXPathLabel(nodes, rule, plan); unreadable != nil {
		return ruleError(ctx, c, rule, unreadable)
	}
	labels := xpathLabels(nodes, root, plan)
	if summed := summedXPathLabels(plan); summed != nil {
		if unreadable := readSummedXPathLabels(nodes, root, rule, plan, summed, -1, labels); unreadable != nil {
			return ruleError(ctx, c, rule, unreadable)
		}
	}
	if missing := missingRequiredLabel(rule, labels); missing != nil {
		return ruleError(ctx, c, rule, missing)
	}
	return addSeries(ctx, out, &rule, number, labels)
}

func transformXPathNodes[N comparable](ctx context.Context, root N, nodes xpathNodes[N], rules []model.MetricRule, c *model.Collector, namespaces map[string]string) (*model.MetricSet, error) {
	out := &model.MetricSet{}
	// The engine stops once the context is done (xpathstop.go).
	nodes = withXPathStop(ctx, nodes)
	err := forEachRule(ctx, c, rules, func(rule model.MetricRule) error {
		program, err := expr.CompileXPath(rule.Expression, namespaces)
		if err != nil {
			return problem(fmt.Errorf("metric %q %s %q: %w", rule.Name, nodes.kind, rule.Expression, err))
		}
		// A panic of the engine while the rule is evaluated is the rule's
		// failure (xpathfailure.go).
		return evaluateXPathRule(ctx, out, root, nodes, rule, c, namespaces, program)
	})
	if err != nil {
		return nil, err
	}
	return noSeriesIsNil(out), nil
}

// xpathRule adds to out the series of one rule, given its compiled
// expression and its labels' plan. An error is the scrape's failure. A
// series that the rule's error mode carries on without is left out. A
// failure names the metric first, then the node by its position among the
// nodes the rule selected, from 0, as a css rule names its item. sums are
// the sum() calls whose nodes the exporter reads (xpathsum.go), nil for an
// expression without one.
func xpathRule[N comparable](ctx context.Context, out *model.MetricSet, root N, nodes xpathNodes[N], rule model.MetricRule, c *model.Collector, plan []xpathLabel, expression *xpath.Expr, sums *expr.XPathSums) error {
	if sums != nil {
		if done, err := xpathSumRule(ctx, out, nodes, root, rule, c, plan, sums); done {
			return err
		}
	}
	if value, computed := xpathValue(nodes, root, expression); computed {
		return addComputedXPathSeries(ctx, out, nodes, root, rule, c, plan, value)
	}
	selected := nodes.all(root, expression)
	if len(selected) == 0 && rule.Histogram != nil {
		return emptyHistogram(ctx, out, &rule)
	}
	if len(selected) == 0 {
		if requiredRule(rule, c) {
			missing := model.MarkError(fmt.Errorf("metric %q %s %q matched no nodes", rule.Name, nodes.kind, rule.Expression), model.ErrMissingValue)
			return ruleError(ctx, c, rule, missing)
		}
		return nil
	}
	// A label that cannot be read in this kind of document is the rule's
	// failure, once, rather than a label left off each of its series.
	if unreadable := unreadableXPathLabel(nodes, rule, plan); unreadable != nil {
		return ruleError(ctx, c, rule, unreadable)
	}
	out.Metrics = growRuleSeries(ctx, out.Metrics, &rule, len(selected))
	texts := selectedTexts[N]{nodes: nodes, selected: selected}
	summed := summedXPathLabels(plan)
	for i, node := range selected {
		// A node costs what is beneath it to read, and a label what its
		// expression walks, so the deadline is asked after before each.
		if err := interrupted(ctx, rule); err != nil {
			return err
		}
		labels := xpathLabels(nodes, node, plan)
		text := texts.text(i)
		if isBlank(text) {
			if requiredRule(rule, c) {
				missing := model.MarkError(model.Errorf("metric %q value is missing for node %d: %s %q selected a node without a value", rule.Name, model.Position(i), nodes.kind, rule.Expression), model.ErrMissingValue)
				if handleMetricError(ctx, c, rule, missing) {
					continue
				}
				return ruleFailure(c, rule, missing)
			}
			continue
		}
		value, err := ruleTextValue(rule, text)
		if err != nil {
			err = model.Errorf("metric %q node %d: %w", rule.Name, model.Position(i), err)
			if handleMetricError(ctx, c, rule, err) {
				continue
			}
			return ruleFailure(c, rule, err)
		}
		if summed != nil {
			if unreadable := readSummedXPathLabels(nodes, node, rule, plan, summed, i, labels); unreadable != nil {
				if handleMetricError(ctx, c, rule, unreadable) {
					continue
				}
				return ruleFailure(c, rule, unreadable)
			}
		}
		if missing := missingRequiredLabel(rule, labels); missing != nil {
			missing = model.Errorf("%w for node %d", missing, model.Position(i))
			if handleMetricError(ctx, c, rule, missing) {
				continue
			}
			return ruleFailure(c, rule, missing)
		}
		if err := addSeries(ctx, out, &rule, value, labels); err != nil {
			return err
		}
	}
	return nil
}
