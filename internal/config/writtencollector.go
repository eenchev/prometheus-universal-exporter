package config

import (
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// Each collector loaded from a file keeps the mapping its file writes it as
// (model.Collector.Written). The Collectors page shows it, so the operator sees
// their own text rather than the collector as loading normalised it. It is
// taken from the file as written:
//   - ${NAME} references stay as references, whatever expansion put in
//     their place, so the page does not show the environment.
//   - Anchors, aliases and merge keys are resolved as the decoder resolves
//     them, so the mapping stands on its own.
//   - Comments are left out, since they are not configuration.
//
// Keys the collector takes from its file's defaults block are added where
// the collector would write them, from the block as written, each with a
// comment that says so. A folded block scalar (>, >-), such as a long
// statement, keeps the lines the file writes it over
// (model.Collector.WrittenBlocks). Its value is one line, and the page
// would show it as one.

// fromDefaultsComment marks a key the collector took from its file's
// defaults block.
const fromDefaultsComment = "# from the file's defaults"

// recordWritten gives the collectors decoded from a file the mappings the
// file writes them as. raw is the file as written. If the file's text does
// not give a mapping for each collector, they are left without one. A file
// that decoded always does give one.
func recordWritten(raw []byte, collectors []model.Collector) {
	root, ok := sourceRoot(string(raw))
	if !ok {
		return
	}
	nodes := collectorNodes(root)
	if len(nodes) != len(collectors) {
		return
	}
	lines := strings.Split(string(raw), "\n")
	var defaults *yaml.Node
	for _, entry := range model.DecodedEntries(root) {
		if model.KeyName(entry.Key) == defaultsKey {
			defaults = entry.Value
		}
	}
	for i := range collectors {
		w := writtenCopy{lines: lines}
		written := w.standalone(nodes[i], map[*yaml.Node]bool{})
		if written == nil || written.Kind != yaml.MappingNode {
			continue
		}
		if defaults != nil {
			for _, key := range collectors[i].FromDefaults {
				w.addFromDefaults(written, defaults, strings.Split(key, "."))
			}
		}
		collectors[i].Written, collectors[i].WrittenBlocks = written, w.inOrder(written, nil)
	}
}

// writtenCopy copies a collector's nodes out of its file (standalone), and
// keeps the folded block scalars among them as the file's lines write them.
type writtenCopy struct {
	lines  []string
	blocks map[*yaml.Node]model.WrittenBlock
}

// inOrder appends to out the folded block scalars of n, depth first, as the
// file writes them, an empty one for each whose lines blockOf could not
// tell: what model.Collector.WrittenBlocks holds, nil when n has none.
func (w *writtenCopy) inOrder(n *yaml.Node, out []model.WrittenBlock) []model.WrittenBlock {
	if n.Kind == yaml.ScalarNode && n.Style&yaml.FoldedStyle != 0 {
		return append(out, w.blocks[n])
	}
	for _, child := range n.Content {
		out = w.inOrder(child, out)
	}
	return out
}

// blockOf returns the folded block scalar n as the file writes it. That is
// its header, from where the node starts, and the following lines indented
// further than the line it starts on, without the indentation of the first
// of them. It returns false for a header with an indentation indicator,
// whose lines cannot be re-indented, or for a node the file's lines do not
// hold.
func (w *writtenCopy) blockOf(n *yaml.Node) (model.WrittenBlock, bool) {
	if n.Line < 1 || n.Line > len(w.lines) || n.Column < 1 || n.Column > len(w.lines[n.Line-1]) {
		return model.WrittenBlock{}, false
	}
	start := w.lines[n.Line-1]
	header := strings.Fields(start[n.Column-1:])
	if len(header) == 0 || !strings.HasPrefix(header[0], ">") || strings.ContainsAny(header[0], "123456789") {
		return model.WrittenBlock{}, false
	}
	indentOf := func(line string) int { return len(line) - len(strings.TrimLeft(line, " ")) }
	parent, indent := indentOf(start), -1
	block := model.WrittenBlock{Header: header[0]}
	for _, line := range w.lines[n.Line:] {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			block.Lines = append(block.Lines, "")
			continue
		}
		if indentOf(line) <= parent || indent >= 0 && indentOf(line) < indent {
			break
		}
		if indent < 0 {
			indent = indentOf(line)
		}
		block.Lines = append(block.Lines, line[indent:])
	}
	for len(block.Lines) > 0 && block.Lines[len(block.Lines)-1] == "" {
		block.Lines = block.Lines[:len(block.Lines)-1]
	}
	return block, len(block.Lines) > 0
}

// sourceRoot is the root of a document as it is written, which may hold
// references that make it YAML only once they are expanded, as
// expandEnvironment reads it.
func sourceRoot(text string) (*yaml.Node, bool) {
	doc, ok := parseDocument(text)
	if !ok && envReference.MatchString(text) {
		if masked, unmask, masks := maskReferences(text); masks {
			if doc, ok = parseDocument(masked); ok {
				unmaskScalars(doc, unmask)
			}
		}
	}
	if !ok || doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return nil, false
	}
	return doc.Content[0], true
}

// standalone returns a copy of n with its aliases replaced by what they name
// and its merge keys replaced by the entries the decoder takes from them
// (model.DecodedEntries), without anchors or comments. visiting guards
// against an alias of a node that holds it, which the decoder refuses.
func (w *writtenCopy) standalone(n *yaml.Node, visiting map[*yaml.Node]bool) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n == nil || visiting[n] {
		return nil
	}
	visiting[n] = true
	defer delete(visiting, n)
	out := &yaml.Node{Kind: n.Kind, Style: n.Style, Tag: n.Tag, Value: n.Value}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Style&yaml.FoldedStyle != 0 {
			if block, ok := w.blockOf(n); ok {
				if w.blocks == nil {
					w.blocks = map[*yaml.Node]model.WrittenBlock{}
				}
				w.blocks[out] = block
			}
		}
	case yaml.MappingNode:
		for _, entry := range model.DecodedEntries(n) {
			key, value := w.standalone(entry.Key, visiting), w.standalone(entry.Value, visiting)
			if key == nil || value == nil {
				continue
			}
			out.Content = append(out.Content, key, value)
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if copied := w.standalone(item, visiting); copied != nil {
				out.Content = append(out.Content, copied)
			}
		}
	}
	return out
}

// addFromDefaults adds the defaults block's value at path to the collector's
// mapping, where the collector does not write it, and marks it as taken
// from the block. If the collector writes a block, it takes the keys of the
// defaults' block that it does not write, each added on its own path.
func (w *writtenCopy) addFromDefaults(collector, defaults *yaml.Node, path []string) {
	value := lookUp(defaults, path)
	if value == nil {
		return
	}
	at, above := collector, []*yaml.Node{collector}
	for i, key := range path {
		next := lookUp(at, []string{key})
		if i == len(path)-1 {
			if next == nil {
				// A comment ends its line, which no key of a mapping
				// written as {...} may do: the mapping, and those it is
				// in, are written as blocks.
				for _, n := range above {
					n.Style &^= yaml.FlowStyle
				}
				keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key, LineComment: fromDefaultsComment}
				copied := w.standalone(value, map[*yaml.Node]bool{})
				if copied.Style&yaml.FlowStyle != 0 {
					// The encoder leaves out a key's comment before a value
					// written as [...] or {...}, and writes the value's own.
					keyNode.LineComment, copied.LineComment = "", fromDefaultsComment
				}
				at.Content = append(at.Content, keyNode, copied)
			}
			return
		}
		if next == nil {
			next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			at.Content = append(at.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, next)
		}
		if next.Kind != yaml.MappingNode {
			return
		}
		at, above = next, append(above, next)
	}
}

// lookUp is the value at path in a mapping copied by standalone, or in the
// defaults block as it is written, nil when there is none.
func lookUp(n *yaml.Node, path []string) *yaml.Node {
	for _, key := range path {
		for n != nil && n.Kind == yaml.AliasNode {
			n = n.Alias
		}
		if n == nil || n.Kind != yaml.MappingNode {
			return nil
		}
		entries := model.DecodedEntries(n)
		i := slices.IndexFunc(entries, func(e model.MappingEntry) bool { return model.KeyName(e.Key) == key })
		if i < 0 {
			return nil
		}
		n = entries[i].Value
	}
	return n
}
