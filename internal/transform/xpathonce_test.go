package transform

import (
	"context"
	"testing"

	"github.com/antchfx/xmlquery"
	"github.com/antchfx/xpath"
	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

const nestedMarkup = `<html><body><div id="a"><div id="b"><p id="1">1</p><p id="2">2</p></div><p id="3">4</p></div></body></html>`

// A node with several ways to it is one node: one series of a rule, and
// counted and added up once, in a rule and in a label.
func TestANodeWithSeveralWaysToItIsSelectedOnce(t *testing.T) {
	for _, decoder := range []string{"xml", "html"} {
		for expression, want := range map[string][]float64{
			"//div//p":                      {1, 2, 4},
			"//div//p/@id":                  {1, 2, 3},
			"//div//p/text()":               {1, 2, 4},
			"//div/descendant::p":           {1, 2, 4},
			"//p/../p[1]":                   {1, 4},
			"count(//div//p)":               {3},
			" count( //div//p ) ":           {3},
			"fn:count(//div//p/@id)":        {3},
			"count(//p/..)":                 {2},
			"count(//div//p[count(.) = 1])": {3},
			"sum(//div//p)":                 {7},
			"sum(//div//p/@id)":             {6},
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

// The expressions taken to give each node once do, at every node of a
// document whose elements nest in their own kind: a repeat among them would
// be let through.
func TestAnExpressionTakenToRepeatNoNodeRepeatsNone(t *testing.T) {
	root := decodedXML(t, `<a i="1"><a i="2"><b i="3"><a>x</a><b>y</b></b><a>z</a></a><b><a i="4"/><b><a/></b></b></a>`)
	steps := []string{"a", "b", "*", "@i", "@*", "text()", "node()", ".", "a[b]", "b[1]", "*[a]", "a[last()]"}
	starts := []string{"", "/", "//", ".//", "../", "../../", "..//", "(", "//a/", "/a/"}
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
	checked, repeats := 0, 0
	for _, expression := range expressions {
		e, err := xpath.Compile(expression)
		if err != nil {
			continue
		}
		mayRepeat := expr.XPathMayRepeat(expression)
		for _, node := range treeNodes(t, xmlNodes, root) {
			once := onlyOnce[*xmlquery.Node]("a//b//c")
			for it := e.Select(xmlNodes.navigate(node)); it.MoveNext(); {
				if !once.seen(it.Current()) {
					continue
				}
				if !mayRepeat {
					t.Errorf("%s gives a node twice and is taken not to", expression)
					break
				}
				repeats++
			}
		}
		if !mayRepeat {
			checked++
		}
	}
	if checked < 200 || repeats == 0 {
		t.Errorf("%d expressions checked, and %d repeats among the others", checked, repeats)
	}
}
