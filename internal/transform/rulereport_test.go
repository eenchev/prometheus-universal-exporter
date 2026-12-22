package transform

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// reported is a rule's failure as a test compares it: the error by its text.
type reported struct {
	metric, expression, items string
	failures, missing         uint64
	first                     string
	logged                    bool
}

// reportedOf is what failures hold, each as reported.
func reportedOf(failures []RuleFailure) []reported {
	out := make([]reported, 0, len(failures))
	for _, f := range failures {
		out = append(out, reported{f.Metric, f.Expression, f.Items, f.Failures, f.Missing, f.First.Error(), f.Logged})
	}
	return out
}

// Two rules of one metric name are two rules to the report: each has an
// entry of its own, with its expression and its items, its own count of the
// series it carried on without and of the values that were missing, its own
// first error, and whether it is logged, in the order the rules first failed.
// Before, the two were one entry under the name, with the first rule's first
// error, so whatever the second failed with was told to nobody. Rules alike
// in name, expression and items are one rule, as they are to the transform.
func TestRulesOfOneMetricNameAreReportedEachByItself(t *testing.T) {
	static := func(name, value string) model.LabelRule { return model.LabelRule{Name: name, Value: value} }
	for name, tc := range map[string]struct {
		c           model.Collector
		contentType string
		body        string
		want        []reported
	}{
		"two XPaths": {
			c: model.Collector{Name: "disks", Decoder: model.DecoderConfig{Type: "xml"}, Transform: model.TransformConfig{Type: "xpath"}, Metrics: []model.MetricRule{
				{Name: "disk_bytes", Type: model.GaugeMetricType, Expression: "//disk/used", ErrorMode: model.ErrorModeLog, Labels: []model.LabelRule{static("state", "used"), {Name: "disk", Expression: "../@name"}}},
				{Name: "disk_bytes", Type: model.GaugeMetricType, Expression: "//disk/free", ErrorMode: model.ErrorModeIgnore, Labels: []model.LabelRule{static("state", "free"), {Name: "disk", Expression: "../@name"}}},
				{Name: "disks", Type: model.GaugeMetricType, Expression: "count(//disk)", ErrorMode: model.ErrorModeLog},
			}},
			contentType: "application/xml",
			body:        `<disks><disk name="a"><used>1</used><free>n/a</free></disk><disk name="b"><used></used><free>n/a</free></disk><disk name="c"><used></used><free>7</free></disk></disks>`,
			want: []reported{
				{"disk_bytes", "//disk/used", "", 2, 2, `metric "disk_bytes" value is missing for node 1: XPath "//disk/used" selected a node without a value`, true},
				{"disk_bytes", "//disk/free", "", 2, 0, `metric "disk_bytes" node 0: value "n/a" is not a number; map text to numbers with value_map`, false},
			},
		},
		"one expression over two items": {
			c: model.Collector{Name: "queues", Decoder: model.DecoderConfig{Type: "json"}, Transform: model.TransformConfig{Type: "jq"}, Metrics: []model.MetricRule{
				{Name: "queue_jobs", Type: model.GaugeMetricType, Items: ".fast[]", Expression: ".jobs", ErrorMode: model.ErrorModeLog, Labels: []model.LabelRule{{Name: "queue", Expression: ".name"}}},
				{Name: "queue_jobs", Type: model.GaugeMetricType, Items: ".slow[]", Expression: ".jobs", ErrorMode: model.ErrorModeLog, Labels: []model.LabelRule{{Name: "queue", Expression: ".name"}}},
			}},
			contentType: "application/json",
			body:        `{"fast":[{"name":"a","jobs":null},{"name":"b","jobs":2}],"slow":[{"name":"c","jobs":"many"},{"name":"d","jobs":null}]}`,
			want: []reported{
				{"queue_jobs", ".jobs", ".fast[]", 1, 1, `metric "queue_jobs" value is missing for item 0`, true},
				{"queue_jobs", ".jobs", ".slow[]", 2, 1, `metric "queue_jobs" item 0: value "many" is not a number; map text to numbers with value_map`, true},
			},
		},
		"rules alike in name, expression and items": {
			c: model.Collector{Name: "twins", Decoder: model.DecoderConfig{Type: "csv"}, Transform: model.TransformConfig{Type: "csv"}, Metrics: []model.MetricRule{
				{Name: "used", Type: model.GaugeMetricType, Expression: "used", ErrorMode: model.ErrorModeLog, Labels: []model.LabelRule{static("copy", "1"), {Name: "host", Expression: "host"}}},
				{Name: "used", Type: model.GaugeMetricType, Expression: "used", ErrorMode: model.ErrorModeLog, Labels: []model.LabelRule{static("copy", "2"), {Name: "host", Expression: "host"}}},
			}},
			contentType: "text/csv",
			body:        "host,used\nh1,10\nh2,\n",
			want: []reported{
				{"used", "used", "", 2, 2, `CSV column "used" is empty in row 2`, true},
			},
		},
		"an XPath engine failure in the second rule": {
			c: model.Collector{Name: "cells", Decoder: model.DecoderConfig{Type: "xml"}, Transform: model.TransformConfig{Type: "xpath"}, Metrics: []model.MetricRule{
				{Name: "cells", Type: model.GaugeMetricType, Expression: "//a/v", ErrorMode: model.ErrorModeLog, Labels: []model.LabelRule{static("kind", "value")}},
				{Name: "cells", Type: model.GaugeMetricType, Expression: "count(//a[matches(@x, @x)])", ErrorMode: model.ErrorModeLog, Labels: []model.LabelRule{static("kind", "marked")}},
			}},
			contentType: "application/xml",
			body:        `<r><a x="5"><v></v></a></r>`,
			want: []reported{
				{"cells", "//a/v", "", 1, 1, `metric "cells" value is missing for node 0: XPath "//a/v" selected a node without a value`, true},
				{"cells", "count(//a[matches(@x, @x)])", "", 1, 0, `metric "cells" XPath "count(//a[matches(@x, @x)])" cannot be evaluated: the XPath engine failed on it: matches() function second argument type must be string`, true},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := LeaveRuleLoggingToCaller(context.Background())
			_, failures, err := transformWith(ctx, t, tc.c, tc.contentType, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if got := reportedOf(failures); fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("the report is\n%+v\nwant\n%+v", got, tc.want)
			}

			// Two Transforms that report to one context add up rule by
			// rule, too.
			d, r := decodedBody(t, tc.c, tc.contentType, tc.body)
			ctx, report := WithRuleReport(ctx)
			for range 2 {
				if _, err := Transform(ctx, d, r, &tc.c, "python3"); err != nil {
					t.Fatal(err)
				}
			}
			twice := append([]reported(nil), tc.want...)
			for i := range twice {
				twice[i].failures, twice[i].missing = 2*twice[i].failures, 2*twice[i].missing
			}
			if got := reportedOf(report.Failures()); fmt.Sprint(got) != fmt.Sprint(twice) {
				t.Errorf("two transforms report\n%+v\nwant\n%+v", got, twice)
			}
		})
	}
}

// Two rules alike in name, expression and items are one rule to the report,
// and it is logged when either has error_mode log, whichever comes first.
// With the rule under ignore first, the twin under log was not logged at
// all: the mode of the first to fail decided for both, though the report
// itself, adding two transforms up, has always taken log from either. This
// is older than the rules' being reported each by itself. Either way round
// the entry counts the failures of both, the transform's own line — written
// when the caller does not log the rules itself — is one, with error_mode
// log and both rules' failures, and twins both under ignore are counted and
// not logged.
func TestTwinRulesAreLoggedWhenEitherHasLog(t *testing.T) {
	// twins are two copies of r, each with a static label of its own and
	// label.
	twins := func(r model.MetricRule, label model.LabelRule) []model.MetricRule {
		a, b := r, r
		a.Labels = []model.LabelRule{{Name: "copy", Value: "1"}, label}
		b.Labels = []model.LabelRule{{Name: "copy", Value: "2"}, label}
		return []model.MetricRule{a, b}
	}
	for name, tc := range map[string]struct {
		c           model.Collector
		contentType string
		body        string
		want        reported
	}{
		"csv": {
			c: model.Collector{Name: "twins", Decoder: model.DecoderConfig{Type: "csv"}, Transform: model.TransformConfig{Type: "csv"},
				Metrics: twins(model.MetricRule{Name: "used", Type: model.GaugeMetricType, Expression: "used"}, model.LabelRule{Name: "host", Expression: "host"})},
			contentType: "text/csv",
			body:        "host,used\nh1,10\nh2,\n",
			want:        reported{"used", "used", "", 2, 2, `CSV column "used" is empty in row 2`, true},
		},
		"jq": {
			c: model.Collector{Name: "twins", Decoder: model.DecoderConfig{Type: "json"}, Transform: model.TransformConfig{Type: "jq"},
				Metrics: twins(model.MetricRule{Name: "jobs", Type: model.GaugeMetricType, Items: ".queues[]", Expression: ".jobs"}, model.LabelRule{Name: "queue", Expression: ".name"})},
			contentType: "application/json",
			body:        `{"queues":[{"name":"a","jobs":null},{"name":"b","jobs":2},{"name":"c","jobs":null}]}`,
			want:        reported{"jobs", ".jobs", ".queues[]", 4, 4, `metric "jobs" value is missing for item 0`, true},
		},
		"xpath": {
			c: model.Collector{Name: "twins", Decoder: model.DecoderConfig{Type: "xml"}, Transform: model.TransformConfig{Type: "xpath"},
				Metrics: twins(model.MetricRule{Name: "used", Type: model.GaugeMetricType, Expression: "//disk/used"}, model.LabelRule{Name: "disk", Expression: "../@name"})},
			contentType: "application/xml",
			body:        `<disks><disk name="a"><used>1</used></disk><disk name="b"><used></used></disk></disks>`,
			want:        reported{"used", "//disk/used", "", 2, 2, `metric "used" value is missing for node 1: XPath "//disk/used" selected a node without a value`, true},
		},
	} {
		for _, modes := range [][2]string{
			{model.ErrorModeIgnore, model.ErrorModeLog},
			{model.ErrorModeLog, model.ErrorModeIgnore},
			{model.ErrorModeLog, model.ErrorModeLog},
			{model.ErrorModeIgnore, model.ErrorModeIgnore},
		} {
			t.Run(name+" under "+modes[0]+" then "+modes[1], func(t *testing.T) {
				c := tc.c
				c.Metrics = slices.Clone(tc.c.Metrics)
				c.Metrics[0].ErrorMode, c.Metrics[1].ErrorMode = modes[0], modes[1]
				want := tc.want
				want.logged = modes[0] == model.ErrorModeLog || modes[1] == model.ErrorModeLog
				var logs bytes.Buffer
				logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
				set, failures, err := transformWith(WithRuleLogger(context.Background(), logger), t, c, tc.contentType, tc.body)
				if err != nil {
					t.Fatal(err)
				}
				if got := reportedOf(failures); len(got) != 1 || got[0] != want {
					t.Errorf("the report is\n%+v\nwant the one entry\n%+v", got, want)
				}
				lines := strings.Count(logs.String(), `"msg":"metric extraction failed"`)
				if !want.logged && lines != 0 {
					t.Errorf("twins under ignore are logged:\n%s", &logs)
				}
				if line := fmt.Sprintf(`"metric":%q,"error_mode":"log","error":%q,"failures":%d`, want.metric, want.first, want.failures); want.logged && (lines != 1 || !strings.Contains(logs.String(), line)) {
					t.Errorf("the transform logged\n%swant one line with %s", &logs, line)
				}
				// The series are those of both rules, as they were.
				copies := map[string]int{}
				for _, m := range set.Metrics {
					copies[m.Labels["copy"]]++
				}
				if copies["1"] == 0 || copies["1"] != copies["2"] {
					t.Errorf("the twins made %v series", copies)
				}
			})
		}
	}
}
