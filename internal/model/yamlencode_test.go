package model

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// Text of several lines reads back as it was, whatever it begins and ends
// with, in a mapping, in a list, and in flow style.
func TestEncodeNodeKeepsText(t *testing.T) {
	texts := []string{
		"\n", "\n\n\n", "\nselect\n", "\n\n  a\nb", "\n# a\nb\n", "\n  a\nb\n", "  a\nb\n", "a\n\n", "a\nb\n\n\n", "  \na\n", "a \nb\n",
		"\ta\nb\n", "\n\ta\nb\n", "a\r\nb\r\n", "a\n\n  b\n c\n", "a", "", " ", "\t", "a: b\n", "long " + "word word word word word word word word word word word word word word word word word word\nb\n",
	}
	for _, text := range texts {
		for _, style := range []yaml.Style{0, yaml.LiteralStyle, yaml.FoldedStyle, yaml.SingleQuotedStyle, yaml.DoubleQuotedStyle} {
			for _, flow := range []yaml.Style{0, yaml.FlowStyle} {
				scalar := func() *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: style, Value: text} }
				key := func(name string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name} }
				item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Style: flow, Content: []*yaml.Node{key("k"), scalar(), key("after"), key("x")}}
				list := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{item, scalar()}}
				root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{key("top"), scalar(), key("list"), list}}
				encoded, err := EncodeNode(root)
				if err != nil {
					t.Fatalf("%q in style %d: %v", text, style, err)
				}
				var read struct {
					Top  string
					List []yaml.Node
				}
				if err := yaml.Unmarshal(encoded, &read); err != nil {
					t.Errorf("%q in style %d, flow %d, is written so that it does not read: %v\n%s", text, style, flow, err, encoded)
					continue
				}
				if read.Top != text || len(read.List) != 2 || read.List[0].Content[1].Value != text || read.List[1].Value != text {
					t.Errorf("%q in style %d, flow %d, does not read back:\n%s", text, style, flow, encoded)
				}
				if item.Content[1].Value != text || item.Content[1].Style != style {
					t.Errorf("%q in style %d was changed where it is held", text, style)
				}
			}
		}
	}
}

// An alias is written as one, and what it names once.
func TestEncodeNodeKeepsAliases(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("a: &x |2\n\n  one\n  two\nb: *x\n"), &doc); err != nil {
		t.Fatal(err)
	}
	encoded, err := EncodeNode(&doc)
	if err != nil {
		t.Fatal(err)
	}
	var read map[string]string
	if err := yaml.Unmarshal(encoded, &read); err != nil || read["a"] != "\none\ntwo\n" || read["b"] != read["a"] {
		t.Errorf("read %q, %v from:\n%s", read, err, encoded)
	}
}
