package model

import (
	"bytes"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// EncodeNode is the YAML text of n, indented by two spaces, which reads back
// as n's values. Every node that is written to be read again, or shown, is
// encoded by it. yaml.v3's encoder alone changes text of several lines, as
// writableNode says.
func EncodeNode(n *yaml.Node) ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(writableNode(n, nil)); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// writableNode is n, or a copy of it where it holds text that yaml.v3 does
// not write back as it is. In a block scalar, which it also makes of plain
// text with a line break, it leaves out the first of the line breaks the
// text begins with, so one more is written; it writes text that begins with
// a tab so that it is refused when read; and it adds line breaks to a folded
// one that ends with several or has an indented line. In {...} and [...] it writes all text in
// quotes, as it is. holders are the nodes n is in: an alias of one of them is
// left alone.
func writableNode(n *yaml.Node, holders []*yaml.Node) *yaml.Node {
	if n == nil || n.Style&yaml.FlowStyle != 0 || slices.Contains(holders, n) {
		return n
	}
	if n.Kind == yaml.ScalarNode {
		if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 {
			return n
		}
		out := *n
		switch {
		case strings.HasPrefix(n.Value, "\t"):
			out.Style = out.Style&^(yaml.LiteralStyle|yaml.FoldedStyle) | yaml.DoubleQuotedStyle
		case strings.HasPrefix(n.Value, "\n"):
			out.Style = out.Style&^yaml.FoldedStyle | yaml.LiteralStyle
			out.Value = "\n" + n.Value
		case n.Style&yaml.FoldedStyle != 0 && (strings.HasSuffix(n.Value, "\n\n") || strings.Contains(n.Value, "\n ") || strings.Contains(n.Value, "\n\t")):
			out.Style = out.Style&^yaml.FoldedStyle | yaml.LiteralStyle
		default:
			return n
		}
		return &out
	}
	// An alias is written by its anchor's name, so what it names is not
	// looked into: Content is empty.
	holders = append(holders, n)
	out := n
	for i, child := range n.Content {
		written := writableNode(child, holders)
		if written == child {
			continue
		}
		if out == n {
			copied := *n
			copied.Content = slices.Clone(n.Content)
			out = &copied
		}
		out.Content[i] = written
	}
	return out
}
