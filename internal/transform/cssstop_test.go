package transform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

func cssCollector(rule model.MetricRule) model.Collector {
	return model.Collector{Name: "c", Decoder: model.DecoderConfig{Type: "html"}, Transform: model.TransformConfig{Type: "css"}, Metrics: []model.MetricRule{rule}}
}

// The matching of a selector ends soon after the deadline, whichever
// selector of a rule it is: over this table each of these took tens of
// seconds. It is the transform's failure whatever the rule's error_mode.
func TestASlowCSSSelectorStopsAtTheDeadline(t *testing.T) {
	page := "<table>" + strings.Repeat("<tr><td>1</td></tr>", 40000) + "</table>"
	const slow = "tr:nth-last-child(2n+1)"
	for name, rule := range map[string]model.MetricRule{
		"the expression": {Expression: slow + ":contains('zz')"},
		"items":          {Items: slow, Expression: "td"},
		"within items":   {Items: "table", Expression: slow + " td"},
		"a label":        {Items: "tr", Expression: "td", Labels: []model.LabelRule{{Name: "l", Expression: slow + " td"}}},
	} {
		t.Run(name, func(t *testing.T) {
			rule.Name, rule.ErrorMode = "slow", model.ErrorModeIgnore
			c := cssCollector(rule)
			d, response := decodedBody(t, c, "text/html", page)
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			started := time.Now()
			set, err := Transform(ctx, d, response, &c, "python3")
			if took := time.Since(started); took > 5*time.Second {
				t.Errorf("stopped after %v", took)
			}
			if set != nil || !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), `the transform was stopped at metric "slow"`) {
				t.Errorf("series %v, error %v", set, err)
			}
		})
	}
}

// A selector matches elements and not the text in them: the library matches
// the text too for :contains, and one element was then two matches.
func TestACSSSelectorMatchesElementsAlone(t *testing.T) {
	const page = "<ul><li><b>5</b> <i>GB</i></li><li><b>6</b> <i>MB</i></li></ul>"
	for name, rule := range map[string]model.MetricRule{
		"with items":    {Items: "li", Expression: "b", Labels: []model.LabelRule{{Name: "unit", Expression: ":contains('B')"}}},
		"without items": {Expression: "li :contains('5')"},
		"items":         {Items: "ul :contains('GB'):has(b)", Expression: ":contains('5')"},
	} {
		rule.Name, rule.ErrorMode = "m", model.ErrorModeFail
		set, _, err := transformWith(context.Background(), t, cssCollector(rule), "text/html", page)
		if err != nil || set.Metrics[0].Value != 5 {
			t.Errorf("%s: series %+v, error %v", name, set, err)
			continue
		}
		if name == "with items" && (len(set.Metrics) != 2 || set.Metrics[0].Labels["unit"] != "GB" || set.Metrics[1].Labels["unit"] != "MB") {
			t.Errorf("%s: series %+v", name, set.Metrics)
		}
	}
}
