package transform

import (
	"github.com/antchfx/xpath"
	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
)

// The XPath engine gives a node once for each way there is to it: for
// `//div//td`, once for each div around the td, where XPath selects a set
// that has each node once. Over nested markup a rule then made the same
// series twice, which failed the scrape, and count() and sum() came out too
// high. So the exporter takes each node once: the nodes a rule selects, and
// those of an expression that is one count() or one sum(). In a larger
// expression, and in a predicate, the engine counts them itself, and as it
// did.

// xpathAttribute is what an attribute is known by: its element, and its name
// and value, since the engine has no node for it.
type xpathAttribute[N comparable] struct {
	element                           N
	prefix, name, namespaceURI, value string
}

// onceNodes are the nodes an evaluation has given so far.
type onceNodes[N comparable] struct {
	nodes      map[N]struct{}
	attributes map[xpathAttribute[N]]struct{}
}

// onlyOnce is what tells the repeated nodes of an expression, nil for one
// that has none, which seen then costs nothing.
func onlyOnce[N comparable](expression string) *onceNodes[N] {
	if !expr.XPathMayRepeat(expression) {
		return nil
	}
	return &onceNodes[N]{nodes: map[N]struct{}{}}
}

// seen reports whether the node the engine is at was given before, and notes
// it.
func (o *onceNodes[N]) seen(at xpath.NodeNavigator) bool {
	if o == nil {
		return false
	}
	node := at.(interface{ Current() N }).Current()
	if at.NodeType() != xpath.AttributeNode {
		_, seen := o.nodes[node]
		o.nodes[node] = struct{}{}
		return seen
	}
	if o.attributes == nil {
		o.attributes = map[xpathAttribute[N]]struct{}{}
	}
	namespaceURI := ""
	if named, ok := at.(interface{ NamespaceURL() string }); ok {
		namespaceURI = named.NamespaceURL()
	}
	attribute := xpathAttribute[N]{node, at.Prefix(), at.LocalName(), namespaceURI, at.Value()}
	_, seen := o.attributes[attribute]
	o.attributes[attribute] = struct{}{}
	return seen
}

// selectedOnce are the nodes e selects from a navigator, each once and in
// the engine's order, as node makes one of where the engine is.
func selectedOnce[N comparable](e *xpath.Expr, from xpath.NodeNavigator, stop *xpathStop, node func(xpath.NodeNavigator) N) []N {
	var selected []N
	once := onlyOnce[N](e.String())
	for it := e.Select(from); it.MoveNext(); {
		stop.check()
		if once.seen(it.Current()) {
			continue
		}
		selected = append(selected, node(it.Current()))
	}
	return selected
}
