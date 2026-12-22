package decode

import (
	"github.com/antchfx/xmlquery"
	"golang.org/x/net/html"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// limits.max_document_nodes bounds the values a decoded document holds: a
// body of empty arrays, objects, elements or fields takes tens of times its
// bytes in memory once decoded, and the rules then walk every value of it.
// A value is one of an object, an array or a scalar; an element, an
// attribute or a text of XML and HTML; a cell of CSV. The json decoder
// counts as it reads, json, ndjson and protobuf alike, and stops at the
// first value past the limit, before it is made. The other decoders' values
// are counted once they are parsed, before any rule reads them. A
// Prometheus exposition and Graphite's series are bounded by
// limits.max_metrics as they are read, and text, binary and rows are not
// counted.

// TooManyNodes is the failure of a document of more values than limit.
func TooManyNodes(limit int) error {
	return model.MarkError(model.Errorf("the document holds more than %d values, its limits.max_document_nodes; raise the limit, or ask the target for less", limit), model.ErrLimitExceeded)
}

// countNodes fails a decoded document of more values than limit, none for
// no bound.
func countNodes(d *Decoded, limit int) error {
	if limit <= 0 || d == nil {
		return nil
	}
	n := 0
	switch data := d.Data.(type) {
	case *xmlquery.Node:
		n = countXML(data, limit)
	case *HTMLDecoded:
		if len(data.Document.Nodes) > 0 {
			n = countHTML(data.Document.Nodes[0], limit)
		}
	case *CSVRows:
		for _, row := range data.rows {
			if n += len(row); n > limit {
				break
			}
		}
	default:
		// The json decoder's documents are counted as read; rows, binary
		// fields, Graphite's series, an exposition and text are none.
		switch d.Kind {
		case "yaml", "sse", "toml", "ini", "logfmt", "influx":
			n = countValues(data, limit)
		}
	}
	if n > limit {
		return TooManyNodes(limit)
	}
	return nil
}

// countValues counts v and the values it holds, stopping past limit.
func countValues(v any, limit int) int {
	n := 0
	stack := []any{v}
	for len(stack) > 0 && n <= limit {
		v, stack = stack[len(stack)-1], stack[:len(stack)-1]
		n++
		switch v := v.(type) {
		case []any:
			stack = append(stack, v...)
		case map[string]any:
			for _, item := range v {
				stack = append(stack, item)
			}
		}
	}
	return n
}

// countXML counts the nodes of root and their attributes, by the tree's
// links, stopping past limit.
func countXML(root *xmlquery.Node, limit int) int {
	n := 0
	for node := root; node != nil && n <= limit; node = nextXML(root, node) {
		n += 1 + len(node.Attr)
	}
	return n
}

func nextXML(root, node *xmlquery.Node) *xmlquery.Node {
	if node.FirstChild != nil {
		return node.FirstChild
	}
	for node != root && node.NextSibling == nil {
		node = node.Parent
	}
	if node == root {
		return nil
	}
	return node.NextSibling
}

// countHTML counts the nodes of root and their attributes, as countXML.
func countHTML(root *html.Node, limit int) int {
	n := 0
	for node := root; node != nil && n <= limit; node = nextHTML(root, node) {
		n += 1 + len(node.Attr)
	}
	return n
}

func nextHTML(root, node *html.Node) *html.Node {
	if node.FirstChild != nil {
		return node.FirstChild
	}
	for node != root && node.NextSibling == nil {
		node = node.Parent
	}
	if node == root {
		return nil
	}
	return node.NextSibling
}
