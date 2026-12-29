package statusviews

import (
	"fmt"
	"html/template"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
)

// Block is one block of a chain's workflow diagram.
type Block = allocapi.ChainBlock

// The diagram's geometry, in user units.
const (
	diagramWidth = 560
	blockWidth   = 520
	blockLeft    = 20
	lineHeight   = 16
	blockPadding = 10
	arrowHeight  = 26
	stackOffset  = 5
	// LineChars is the most characters of a block's line. A line runs
	// blockWidth less a padding on either side, 500 units, in 12px
	// monospace, whose character is 0.6em, 7.2 units, in Menlo, Consolas
	// and the browsers' own monospace alike: 69 characters fill it, and 66
	// leave a margin for a wider font.
	LineChars = 66
)

// Node is an element of a diagram: its tag, its attributes in
// order, its text and its children. The status pages write it as markup
// (html); the Collectors page's script, which writes no markup, makes the same
// elements from it, each text set as text.
type Node struct {
	Tag      string      `json:"tag"`
	Attrs    [][2]string `json:"attrs,omitempty"`
	Text     string      `json:"text,omitempty"`
	Children []Node      `json:"children,omitempty"`
}

// node is a Node of tag with attributes given as name and value in
// turn.
func node(tag string, attrs ...string) Node {
	n := Node{Tag: tag}
	for i := 0; i+1 < len(attrs); i += 2 {
		n.Attrs = append(n.Attrs, [2]string{attrs[i], attrs[i+1]})
	}
	return n
}

// html writes n as markup, every attribute value and text escaped.
func (n Node) html(b *strings.Builder) {
	fmt.Fprintf(b, "<%s", n.Tag)
	for _, a := range n.Attrs {
		fmt.Fprintf(b, ` %s="%s"`, a[0], template.HTMLEscapeString(a[1]))
	}
	b.WriteString(">")
	b.WriteString(template.HTMLEscapeString(n.Text))
	for _, child := range n.Children {
		child.html(b)
	}
	fmt.Fprintf(b, "</%s>", n.Tag)
}

// Diagram is the diagram of blocks, with its text equivalent, as markup for
// a page's template.
func Diagram(blocks []Block) template.HTML {
	var b strings.Builder
	for _, n := range DiagramNodes(blocks) {
		n.html(&b)
	}
	return template.HTML(b.String()) // #nosec G203 -- each text and attribute value is escaped (Node.html)
}

// DiagramNodes are the diagram of blocks, an svg element, and its text
// equivalent, an ordered list.
func DiagramNodes(blocks []Block) []Node {
	height := 0
	for i, block := range blocks {
		height += blockHeight(block)
		if block.Stacked {
			height += 2 * stackOffset
		}
		if block.Note != "" {
			height += lineHeight + 4
		}
		if i < len(blocks)-1 {
			height += arrowHeight
		}
	}
	height += 2 * blockPadding
	itoa := strconv.Itoa
	svg := node("svg", "class", "chain-diagram", "xmlns", "http://www.w3.org/2000/svg", "viewBox", fmt.Sprintf("0 0 %d %d", diagramWidth, height), "width", itoa(diagramWidth), "height", itoa(height),
		"role", "img", "aria-label", "The steps of the chain, in order; the list after the diagram says the same in words")
	style := node("style")
	style.Text = DiagramStyle
	svg.Children = append(svg.Children, style)
	y := blockPadding
	for i, block := range blocks {
		h := blockHeight(block)
		var shapes []Node
		if block.Stacked {
			// The cards behind it, below and to its right.
			for offset := 2 * stackOffset; offset > 0; offset -= stackOffset {
				shapes = append(shapes, node("rect", "class", "chain-block chain-"+block.Class+" chain-stack", "x", itoa(blockLeft+offset), "y", itoa(y+offset), "width", itoa(blockWidth-2*stackOffset), "height", itoa(h), "rx", "6"))
			}
		}
		if block.Stacked {
			// The cards behind do not show through a tinted block.
			shapes = append(shapes, node("rect", "class", "chain-base", "x", itoa(blockLeft), "y", itoa(y), "width", itoa(blockWidth), "height", itoa(h), "rx", "6"))
		}
		shapes = append(shapes, node("rect", "class", "chain-block chain-"+block.Class, "x", itoa(blockLeft), "y", itoa(y), "width", itoa(blockWidth), "height", itoa(h), "rx", "6"))
		for j, line := range block.Lines {
			class := "chain-text"
			if j == 0 {
				class += " chain-title"
			}
			text := node("text", "class", class, "x", itoa(blockLeft+blockPadding), "y", itoa(y+blockPadding+(j+1)*lineHeight-4))
			text.Text = line
			shapes = append(shapes, text)
		}
		if block.Link != "" {
			link := node("a", "href", "#"+block.Link)
			link.Children = shapes
			shapes = []Node{link}
		}
		svg.Children = append(svg.Children, shapes...)
		y += h
		if block.Stacked {
			y += 2 * stackOffset
		}
		if block.Note != "" {
			note := node("text", "class", "chain-text chain-note", "x", itoa(blockLeft+blockPadding), "y", itoa(y+lineHeight))
			note.Text = block.Note
			svg.Children = append(svg.Children, note)
			y += lineHeight + 4
		}
		if i < len(blocks)-1 {
			// The arrowhead is drawn with its arrow, not as a marker: a
			// marker is found by its id, which every diagram of a page would
			// share, and one in a closed <details> draws no arrowhead for
			// the diagrams after it.
			x, tip := blockLeft+blockWidth/2, y+arrowHeight-1
			svg.Children = append(svg.Children,
				node("line", "class", "chain-arrow", "x1", itoa(x), "y1", itoa(y+2), "x2", itoa(x), "y2", itoa(tip-8)),
				node("path", "class", "chain-arrowhead", "d", fmt.Sprintf("M%d,%d L%d,%d L%d,%d z", x-5, tip-10, x, tip, x+5, tip-10)))
			y += arrowHeight
		}
	}
	return []Node{svg, blockList(blocks)}
}

// blockList is the diagram's text equivalent, an ordered list of the blocks:
// for a screen reader alone beside the diagram, and on a narrow page, where
// the diagram's text would be too small to read, the blocks as cards in place
// of it (chain-diagram.css). Its blocks link nowhere: beside the diagram each
// link would be a second one, out of sight.
func blockList(blocks []Block) Node {
	list := node("ol", "class", "chain-steps")
	for _, block := range blocks {
		class := "chain-card chain-card-" + block.Class
		if block.Stacked {
			class += " chain-card-stacked"
		}
		item := node("li", "class", class)
		lines := block.Lines
		if block.Note != "" {
			lines = append(lines[:len(lines):len(lines)], block.Note)
		}
		for i, line := range lines {
			if i > 0 {
				separator := node("span", "class", "chain-separator")
				separator.Text = "; "
				item.Children = append(item.Children, separator)
			}
			text := node("span", "class", "chain-line")
			text.Text = line
			item.Children = append(item.Children, text)
		}
		list.Children = append(list.Children, item)
	}
	return list
}

// blockHeight is the height of a block.
func blockHeight(block Block) int {
	return len(block.Lines)*lineHeight + 2*blockPadding
}

// DiagramStyle draws the states in the colours of the page's theme:
// --good, --bad and --warn and their tinted backgrounds, --text-muted for a
// step skipped or not reached, or a cached answer, and the text colour. Where a page sets
// no theme, the text and the block a stack's cards hide behind are the
// browser's own text and background, Canvas and CanvasText, which always
// read against each other, and the states fall back to the light theme's
// colours. The diagram is at most as wide as its box, its height and text
// scaled with it; a phone's narrow page shows the list's cards instead,
// whose text keeps its size and wraps.
var DiagramStyle = file("chain-diagram.css")
