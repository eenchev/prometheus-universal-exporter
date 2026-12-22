package transform

import (
	"context"
	"testing"

	"github.com/antchfx/xmlquery"
	"github.com/antchfx/xpath"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

const nestedMarkup = `<html><body><div id="a"><div id="b"><p id="1">1</p><p id="2">2</p></div><p id="3">4</p></div></body></html>`

// A node with several ways to it is one node: one series of a rule, and
// counted and added up once, in a rule and in a label.
func TestANodeWithSeveralWaysToItIsSelectedOnce(t *testing.T) {
	for _, decoder := range []string{"xml", "html"} {
		for expression, want := range map[string][]float64{
			"//div//p":                            {1, 2, 4},
			"//div//p/@id":                        {1, 2, 3},
			"//div//p/text()":                     {1, 2, 4},
			"//div/descendant::p":                 {1, 2, 4},
			"//p/../p[1]":                         {1, 4},
			"count(//div//p)":                     {3},
			" count( //div//p ) ":                 {3},
			"fn:count(//div//p/@id)":              {3},
			"count(//p/..)":                       {2},
			"count(//div//p[count(.) = 1])":       {3},
			"count(//div//p) * 2":                 {6},
			"count(//body[count(.//div//p) = 3])": {1},
			"sum(//div//p) div 2":                 {3.5},
			"sum(//div//p)":                       {7},
			"sum(//div//p/@id)":                   {6},
		} {
			c := model.Collector{Name: "c", Decoder: model.DecoderConfig{Type: decoder}, Transform: model.TransformConfig{Type: "xpath"},
				Metrics: []model.MetricRule{{Name: "m", Expression: expression, ErrorMode: model.ErrorModeFail, Labels: []model.LabelRule{{Name: "node", Expression: "concat(@id, .)"}, {Name: "all", Expression: "count(//div//p)"}, {Name: "sum", Expression: "sum(//div//p)"}}}}}
			set, _, err := transformWith(context.Background(), t, c, "text/"+decoder, nestedMarkup)
			if err != nil {
				t.Errorf("%s %s: %v", decoder, expression, err)
				continue
			}
			got := map[float64]int{}
			for _, m := range set.Metrics {
				got[m.Value]++
				if m.Labels["all"] != "3" || m.Labels["sum"] != "7" {
					t.Errorf("%s %s: labels %v", decoder, expression, m.Labels)
				}
			}
			for _, value := range want {
				if got[value] != 1 {
					t.Errorf("%s %s: series %v, want one of each of %v", decoder, expression, got, want)
				}
			}
			if len(set.Metrics) != len(want) {
				t.Errorf("%s %s: %d series, want %d", decoder, expression, len(set.Metrics), len(want))
			}
		}
	}
}

// The engine gives each node once, at every node of a document whose
// elements nest in their own kind and however an expression comes to a node:
// a repeat would be a series made twice.
func TestTheEngineRepeatsNoNode(t *testing.T) {
	root := decodedXML(t, `<a i="1"><a i="2"><b i="3"><a>x</a><b>y</b></b><a>z</a></a><b><a i="4"/><b><a/></b></b></a>`)
	steps := []string{"a", "b", "*", "@i", "@*", "text()", "node()", ".", "..", "a[b]", "b[1]", "a[last()]",
		"ancestor::*", "ancestor-or-self::a", "descendant::b", "descendant-or-self::*", "following::a", "following-sibling::*", "preceding::*", "preceding-sibling::b"}
	starts := []string{"", "/", "//", ".//", "../", "..//", "(", "//a/", "//a//"}
	joins := []string{"/", "//", " | ", " | //"}
	var expressions []string
	for _, start := range starts {
		for _, first := range steps {
			one := start + first
			if start == "(" {
				one = "(//" + first + ")"
			}
			expressions = append(expressions, one)
			for _, join := range joins {
				for _, second := range steps {
					expressions = append(expressions, one+join+second)
				}
			}
		}
	}
	type place struct {
		node            *xmlquery.Node
		attribute, name string
	}
	checked := 0
	for _, expression := range expressions {
		e, err := xpath.Compile(expression)
		if err != nil {
			continue
		}
		checked++
		for _, node := range treeNodes(t, xmlNodes, root) {
			given := map[place]bool{}
			for it := e.Select(xmlNodes.navigate(node)); it.MoveNext(); {
				at := it.Current().(*xmlCursor)
				here := place{node: at.Current()}
				if at.NodeType() == xpath.AttributeNode {
					here.attribute, here.name = "@", at.LocalName()
				}
				if given[here] {
					t.Errorf("%s gives a node twice", expression)
					break
				}
				given[here] = true
			}
		}
	}
	if checked < 5000 {
		t.Errorf("only %d expressions checked", checked)
	}
}
