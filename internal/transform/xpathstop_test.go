package transform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// slowMarkup is a document over which the expressions below, whose cost
// grows with its square or worse, take far longer than the test allows.
func slowMarkup() string {
	return "<html><body>" + strings.Repeat("<p><i>1</i></p>", 30000) + "</body></html>"
}

// An evaluation ends soon after the deadline, wherever the engine is: in a
// rule that computes, in one that is still gathering its nodes, in a sum, and
// in a label, one that reaches the root among them. It is the transform's
// failure whatever the rule's error_mode.
func TestASlowXPathExpressionStopsAtTheDeadline(t *testing.T) {
	document := slowMarkup()
	for _, decoder := range []string{"xml", "html"} {
		for name, rule := range map[string]model.MetricRule{
			"a computed value": {Expression: "count(//i[count(../preceding-sibling::p) > 5])"},
			"selected nodes":   {Expression: "//i[count(../preceding-sibling::p) > 5]"},
			"a sum":            {Expression: "sum(//i[count(../preceding-sibling::p) > 5])"},
			"a label":          {Expression: "//i", Labels: []model.LabelRule{{Name: "l", Expression: "count(preceding::i)"}}},
			"a rooted label":   {Expression: "//i", Labels: []model.LabelRule{{Name: "l", Expression: "count(preceding::i[//i]) + count(//i)"}}},
		} {
			t.Run(decoder+" "+name, func(t *testing.T) {
				rule.Name, rule.ErrorMode = "slow", model.ErrorModeIgnore
				c := model.Collector{Name: "c", Decoder: model.DecoderConfig{Type: decoder}, Transform: model.TransformConfig{Type: "xpath"}, Metrics: []model.MetricRule{rule}}
				d, response := decodedBody(t, c, "text/"+decoder, document)
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				defer cancel()
				started := time.Now()
				set, err := Transform(ctx, d, response, &c, "python3")
				if took := time.Since(started); took > 20*time.Second {
					t.Errorf("stopped after %v", took)
				}
				if set != nil || !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), `the transform was stopped at metric "slow"`) {
					t.Errorf("series %v, error %v", set, err)
				}
			})
		}
	}
}

// A comment is a value where it is itself selected, by a rule or by a label,
// and no part of the text of an element around it, selected beside it or not.
func TestASelectedCommentReadsWhatItSays(t *testing.T) {
	const document = "<html><body><p><!-- 41 -->7</p></body></html>"
	for _, decoder := range []string{"xml", "html"} {
		for expression, want := range map[string][]float64{"//comment()": {41}, "//p": {7}, "//p | //p/comment()": {7, 41}} {
			c := model.Collector{Name: "c", Decoder: model.DecoderConfig{Type: decoder}, Transform: model.TransformConfig{Type: "xpath"},
				Metrics: []model.MetricRule{{Name: "m", Expression: expression, ErrorMode: model.ErrorModeFail, Labels: []model.LabelRule{{Name: "said", Expression: "//p/comment()"}, {Name: "node", Expression: "."}}}}}
			set, _, err := transformWith(context.Background(), t, c, "text/"+decoder, document)
			if err != nil {
				t.Fatalf("%s %s: %v", decoder, expression, err)
			}
			got := map[float64]string{}
			for _, m := range set.Metrics {
				got[m.Value] = m.Labels["said"] + "," + m.Labels["node"]
			}
			if len(got) != len(want) {
				t.Errorf("%s %s: series %v, want %v", decoder, expression, got, want)
			}
			for _, value := range want {
				if node := map[float64]string{41: "41,41", 7: "41,7"}[value]; got[value] != node {
					t.Errorf("%s %s: value %v has the labels %q, want %q", decoder, expression, value, got[value], node)
				}
			}
		}
	}
}

// Two attributes of an element with one local name and one value are two
// nodes, each with its own name and namespace.
func TestAttributesThatDifferByPrefixAreToldApart(t *testing.T) {
	c := model.Collector{Name: "c", Decoder: model.DecoderConfig{Type: "xml"}, Transform: model.TransformConfig{Type: "xpath"},
		Metrics: []model.MetricRule{{Name: "m", Expression: "//v/@*[local-name()='id']", ErrorMode: model.ErrorModeFail, Labels: []model.LabelRule{{Name: "name", Expression: "name()"}, {Name: "uri", Expression: "namespace-uri()"}, {Name: "rooted", Expression: "concat(/r/@n, name())"}}}}}
	set, _, err := transformWith(context.Background(), t, c, "text/xml", `<r n="x" xmlns:a="urn:a" xmlns:b="urn:b"><v id="1" a:id="1" b:id="1"/></r>`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range set.Metrics {
		got = append(got, m.Labels["name"]+" "+m.Labels["uri"]+" "+m.Labels["rooted"])
	}
	if want := "id  xid, a:id urn:a xa:id, b:id urn:b xb:id"; strings.Join(got, ", ") != want {
		t.Errorf("attributes %q, want %q", strings.Join(got, ", "), want)
	}
}
