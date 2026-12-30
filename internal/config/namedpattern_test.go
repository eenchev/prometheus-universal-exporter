package config

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// namedPatternTwice is what the load says two prometheus rules do of which
// one passes on the metric of its name and the other's expression matches
// that name, where the rule with the expression makes a series of every
// series it matches or fails the scrape: as it has said it since such a
// pair was first refused, word for word.
const namedPatternTwice = `, so each makes every series of the metric, and a scrape that has a series twice fails, as a duplicate metric series`

// namedPatternSaid is what the load says of two prometheus rules it
// refuses, at earlier and later of the collector's metrics, which the load
// counts from 1, of which the one at named passes on the metric of its
// name, and the other has the expression, which matches that name. The
// rules are as they are written.
//
// Where the rule with the expression can fail on a series and carry on —
// its error_mode is not fail, and it sets a type, a scale or a required
// label — not every series need be made twice, and the load names what the
// rule sets and says that the series it does not fail on are; and that the
// scrape fails on inconsistent types too, where one of the rules sets a
// type the other does not.
func namedPatternSaid(collector string, earlier, later, named int, rules []model.MetricRule) string {
	matching := earlier + later - named
	name, pattern := rules[named].Name, rules[matching]
	twice := namedPatternTwice
	if !strings.EqualFold(strings.TrimSpace(pattern.ErrorMode), "fail") {
		var sets []string
		if pattern.Type != "" {
			sets = append(sets, "the type")
		}
		if pattern.Scale != nil {
			sets = append(sets, "the scale")
		}
		seen := map[string]bool{}
		for _, label := range pattern.Labels {
			if label.Required && !seen[label.Name] {
				seen[label.Name] = true
				sets = append(sets, `the required label "`+label.Name+`"`)
			}
		}
		of := fmt.Sprintf(" of rule %d ", matching+1)
		switch len(sets) {
		case 0:
		case 1:
			twice = "; " + sets[0] + of + "does"
		case 2:
			twice = "; " + sets[0] + " and " + sets[1] + of + "do"
		default:
			twice = "; " + strings.Join(sets[:len(sets)-1], ", ") + " and " + sets[len(sets)-1] + of + "do"
		}
		if len(sets) > 0 {
			twice += fmt.Sprintf(" not keep it from the metric, since every series of the metric that rule %d does not fail on is made by each rule, and a scrape that has a series twice fails, as a duplicate metric series", matching+1)
			if rules[named].Type != pattern.Type {
				twice += " or, where the two rules give the metric different types, as a metric of inconsistent types"
			}
		}
	}
	return fmt.Sprintf("collector %q metrics rule %d and rule %d both pass on metric %q: rule %d passes on the metric of that name, the expression %q of rule %d matches that name, and their labels are alike%s; take one of the two out, write the expression so that it does not match %q, or tell their series apart by a label, as with a static label that has another value in each", collector, earlier+1, later+1, name, named+1, pattern.Expression, matching+1, twice, name)
}

// keptToItsType says, by the book and apart from the check, whether a
// prometheus rule with an expression, as it is written, leaves the metric
// of a rule of a name to that rule by its type, so that the load takes the
// two whatever else they say: its type is histogram or summary, which
// applies to a metric of that type and to no other; its error_mode is not
// fail, so that it carries on without the metrics of other types; and the
// rule of the name does not set that same type.
func keptToItsType(named, pattern model.MetricRule) bool {
	switch pattern.Type {
	case model.HistogramMetricType, model.SummaryMetricType:
		return !strings.EqualFold(strings.TrimSpace(pattern.ErrorMode), "fail") && named.Type != pattern.Type
	}
	return false
}

// eachRuleChecked puts each rule through the load's checks of one rule,
// which fill in its defaults, and the rules through none of the checks of
// two rules together, so that a scrape can be asked what it makes of a pair
// the load refuses.
func eachRuleChecked(x *model.Collector) error {
	var errs []error
	for i := range x.Metrics {
		err := validateMetricRule(x, i)
		if err == nil {
			err = checkPrometheusRuleSelects(x, i)
		}
		errs = append(errs, err)
	}
	errs = append(errs, transform.CheckLabelValueMapsAgree(x))
	return model.JoinProblems(errs...)
}

// A prometheus rule without an expression passes on the metric of its name,
// and a rule with one passes on every metric whose name the expression
// matches, anywhere in it, under the metric's own name or, when the rule
// has a name too, under that. Where one rule passes on the metric of its
// name and another's expression matches that very name, and the two give
// its series one name and the same labels, each makes every series of the
// metric: a scrape of a target that has it failed on a duplicate metric
// series, every time, and the load took the pair. It refuses them now,
// naming both by their places, the metric and the expression.
//
// For each pair here the checks of one rule each (eachRuleChecked) take both
// rules; what a scrape then makes of an exposition is put through the
// validation that fails a scrape; and the load is asked what it says now. A
// pair that is refused
// gave a duplicate series: a name beside the name with its pattern and
// beside the pattern alone, in either order, beside a pattern of every
// metric, one matched inside the name and one in another case, with the
// same labels in another order, with what does not decide the series
// changed in the rule of the name, with a label cut in one and a rule
// between, and of a histogram. With another type in the rule of the name
// the scrape failed on the metric's two types before it came to the
// duplicate. Where the scale of the rule of the name cannot apply to the
// metric, a histogram, that rule failed on the metric instead of making
// it, and of a target that has not the metric it made nothing, missing its
// metric or, where it is not required, saying nothing: either way the rule
// of the name made a series of no scrape that passed. And a rule with an
// expression and error_mode fail fails the scrape where its scale cannot
// apply, and makes the series twice where it can.
//
// A rule with an expression that sets a scale, a type or a required label
// and carries on without the series it fails on, under log or ignore, is
// held against a rule of a name too: the pair is refused whatever the
// scrape made of it. That was a duplicate where the scale and the type
// apply and the label is there, and valid series, the rule of the name's
// alone, where the scale or the type cannot apply to the metric, a
// histogram, or the series have not the label
// (TestOnlyAPatternOfHistogramsOrSummariesIsTakenBesideANameItMatches has
// each by the metric's type). The load says of such a pair what the rule
// sets, and that the series it does not fail on are made twice.
//
// One such rule is taken beside the name: a rule whose type is histogram or
// summary, which applies to a metric of that type and to no other, so that
// under log or ignore the rule is about the histograms, or the summaries,
// and leaves a metric of another type to the rule of its name. `name: up`
// beside a pattern of every metric with `type: histogram` makes up once and
// the target's histogram once, with a scale in the rule of the name and
// with another type there too, and so does a rule that exports the
// summaries it matches under the name. The price is the target whose metric
// of that name is of that type: `name: lat` beside that pattern loads, and
// the scrape of the target, where lat is a histogram, fails on the
// duplicate. With that same type in the rule of the name the pair makes
// the metric twice or not at all, and is refused; and so it is under
// error_mode fail, where the rule fails the scrape on a metric of another
// type.
//
// Any other pair that is taken is one the configuration does not decide.
// Its series are valid when a label tells them apart, a constant with
// another value in each or a label more, when the expression does not match
// the name, when its rule exports what it matches under another name, when
// a rule exports another metric under the name, and when a label reads one
// the rule sets, written in another order. Or the scrape fails, on a
// duplicate:
// with two expressions that both match a metric the target has, a name
// under two rules with one expression, and a constant label the target's
// series has already.
func TestAPatternThatMatchesANamedRulesMetricMakesItsSeriesTwice(t *testing.T) {
	no := false
	two := 2.0
	static := func(name, value string) model.LabelRule { return model.LabelRule{Name: name, Value: value} }
	reads := func(name, expression string) model.LabelRule {
		return model.LabelRule{Name: name, Expression: expression}
	}
	const exposition = "# TYPE up gauge\nup{job=\"api\",b=\"target\"} 1\n# TYPE node_load1 gauge\nnode_load1 0.5\n# TYPE node_cpu counter\nnode_cpu{cpu=\"0\"} 5\n# TYPE lat histogram\nlat_bucket{le=\"1\"} 1\nlat_bucket{le=\"+Inf\"} 2\nlat_sum 3\nlat_count 2\n"
	const duplicateUp = `duplicate metric series "up"`
	type pair struct {
		rules []model.MetricRule
		// refused says the load refuses the rules at earlier and later, of
		// which the one at named is the rule of the name.
		refused               bool
		earlier, later, named int
		// invalid is what validation says of what a scrape makes of the
		// exposition, "" for valid series, and series how many it makes.
		invalid string
		series  int
	}
	for name, tc := range map[string]pair{
		"a name, and the name with its pattern": {[]model.MetricRule{{Name: "up"}, {Name: "up", Expression: "^up$"}}, true, 0, 1, 0, duplicateUp, 2},
		"a name, and its pattern alone":         {[]model.MetricRule{{Name: "up"}, {Expression: "^up$"}}, true, 0, 1, 0, duplicateUp, 2},
		"the pattern first":                     {[]model.MetricRule{{Expression: "^up$"}, {Name: "up"}}, true, 0, 1, 1, duplicateUp, 2},
		"a pattern of every metric":             {[]model.MetricRule{{Name: "up"}, {Expression: ".*"}}, true, 0, 1, 0, duplicateUp, 5},
		"a pattern matched inside the name":     {[]model.MetricRule{{Name: "node_load1"}, {Expression: "load"}}, true, 0, 1, 0, `duplicate metric series "node_load1"`, 2},
		"a pattern in another case":             {[]model.MetricRule{{Name: "up"}, {Expression: "(?i)^UP$"}}, true, 0, 1, 0, duplicateUp, 2},
		"the same labels in another order":      {[]model.MetricRule{{Name: "up", Labels: []model.LabelRule{reads("service", "job"), static("site", "rack1")}}, {Expression: "^up", Labels: []model.LabelRule{static("site", "rack1"), reads("service", "job")}}}, true, 0, 1, 0, duplicateUp, 2},
		"what a rule says besides":              {[]model.MetricRule{{Name: "up", Description: "Whether it is up.", Scale: &two, Required: &no, ErrorMode: "ignore"}, {Expression: "^up$"}}, true, 0, 1, 0, duplicateUp, 2},
		"a label cut in one":                    {[]model.MetricRule{{Name: "up", Labels: []model.LabelRule{reads("service", "job")}}, {Expression: "^up$", Labels: []model.LabelRule{{Name: "service", Expression: "job", Truncate: true}}}}, true, 0, 1, 0, duplicateUp, 2},
		"a label the named rule requires":       {[]model.MetricRule{{Name: "up", Labels: []model.LabelRule{{Name: "zone", Expression: "zone", Required: true}}}, {Expression: "^up$", Labels: []model.LabelRule{reads("zone", "zone")}}}, true, 0, 1, 0, "", 1},
		"a rule between them":                   {[]model.MetricRule{{Name: "up"}, {Name: "node_load1"}, {Expression: "^up$"}}, true, 0, 2, 0, duplicateUp, 3},
		"a histogram":                           {[]model.MetricRule{{Name: "lat"}, {Expression: "^lat"}}, true, 0, 1, 0, `duplicate metric series "lat"`, 2},
		"another type in one":                   {[]model.MetricRule{{Name: "up", Type: model.CounterMetricType}, {Expression: "^up$"}}, true, 0, 1, 0, `metric "up" has inconsistent types`, 2},
		"a scale that cannot apply":             {[]model.MetricRule{{Name: "lat", Scale: &two, ErrorMode: "ignore"}, {Expression: "^lat$"}}, true, 0, 1, 0, "", 1},
		"the pattern's scale, under fail":       {[]model.MetricRule{{Name: "up"}, {Expression: "^up$", Scale: &two, ErrorMode: "fail"}}, true, 0, 1, 0, duplicateUp, 2},
		"the pattern's type, under fail":        {[]model.MetricRule{{Name: "up"}, {Expression: "^up$", Type: model.CounterMetricType, ErrorMode: "fail"}}, true, 0, 1, 0, `metric "up" has inconsistent types`, 2},
		"a name the target has not":             {[]model.MetricRule{{Name: "down"}, {Expression: "^down$"}}, true, 0, 1, 0, "", 0},
		"that name, not required":               {[]model.MetricRule{{Name: "down", Required: &no}, {Expression: ".*"}}, true, 0, 1, 0, "", 4},

		"the pattern's scale cannot apply":         {[]model.MetricRule{{Name: "lat"}, {Expression: ".*", Scale: &two, ErrorMode: "ignore"}}, true, 0, 1, 0, "", 4},
		"the pattern's type cannot apply":          {[]model.MetricRule{{Name: "lat"}, {Expression: "^lat", Type: model.GaugeMetricType}}, true, 0, 1, 0, "", 1},
		"the pattern's rule requires a label":      {[]model.MetricRule{{Name: "up", Labels: []model.LabelRule{reads("zone", "zone")}}, {Expression: "^up$", Labels: []model.LabelRule{{Name: "zone", Expression: "zone", Required: true}}}}, true, 0, 1, 0, "", 1},
		"the pattern's scale applies":              {[]model.MetricRule{{Name: "up"}, {Expression: ".*", Scale: &two, ErrorMode: "ignore"}}, true, 0, 1, 0, duplicateUp, 4},
		"the pattern's type applies":               {[]model.MetricRule{{Name: "up"}, {Expression: "^up$", Type: model.GaugeMetricType}}, true, 0, 1, 0, duplicateUp, 2},
		"the label the pattern's rule requires is": {[]model.MetricRule{{Name: "up", Labels: []model.LabelRule{reads("service", "job")}}, {Expression: "^up$", Labels: []model.LabelRule{{Name: "service", Expression: "job", Required: true}}}}, true, 0, 1, 0, duplicateUp, 2},
		"the pattern's scale, written first":       {[]model.MetricRule{{Expression: ".*", Scale: &two}, {Name: "lat"}}, true, 0, 1, 1, "", 4},
		"the pattern's type of histogram in both":  {[]model.MetricRule{{Name: "lat", Type: model.HistogramMetricType}, {Expression: ".*", Type: model.HistogramMetricType, ErrorMode: "ignore"}}, true, 0, 1, 0, `duplicate metric series "lat"`, 2},
		"the pattern's type of summary in both":    {[]model.MetricRule{{Expression: "^up", Type: model.SummaryMetricType}, {Name: "up", Type: model.SummaryMetricType}}, true, 0, 1, 1, "", 0},
		"a pattern of histograms, under fail":      {[]model.MetricRule{{Name: "lat"}, {Expression: "^lat$", Type: model.HistogramMetricType, ErrorMode: "fail"}}, true, 0, 1, 0, `duplicate metric series "lat"`, 2},

		"a pattern of every histogram":              {[]model.MetricRule{{Name: "up"}, {Expression: ".*", Type: model.HistogramMetricType, ErrorMode: "ignore"}}, false, 0, 0, 0, "", 2},
		"that pattern, written first":               {[]model.MetricRule{{Expression: ".*", Type: model.HistogramMetricType}, {Name: "up", Scale: &two}}, false, 0, 0, 0, "", 2},
		"another type in the rule of the name":      {[]model.MetricRule{{Name: "up", Type: model.CounterMetricType}, {Expression: ".*", Type: model.HistogramMetricType}}, false, 0, 0, 0, "", 2},
		"the other of the two types in it":          {[]model.MetricRule{{Name: "lat", Type: model.SummaryMetricType}, {Expression: ".*", Type: model.HistogramMetricType}}, false, 0, 0, 0, "", 1},
		"the summaries a pattern matches, as up":    {[]model.MetricRule{{Name: "up"}, {Name: "up", Expression: "^u", Type: model.SummaryMetricType}}, false, 0, 0, 0, "", 1},
		"a pattern of histograms with a scale":      {[]model.MetricRule{{Name: "lat"}, {Expression: ".*", Type: model.HistogramMetricType, Scale: &two}}, false, 0, 0, 0, "", 1},
		"a pattern of every histogram, of that one": {[]model.MetricRule{{Name: "lat"}, {Expression: ".*", Type: model.HistogramMetricType, ErrorMode: "ignore"}}, false, 0, 0, 0, `duplicate metric series "lat"`, 2},

		"a label of another value in each":          {[]model.MetricRule{{Name: "up", Labels: []model.LabelRule{static("copy", "1")}}, {Expression: "^up$", Labels: []model.LabelRule{static("copy", "2")}}}, false, 0, 0, 0, "", 2},
		"a label more in one":                       {[]model.MetricRule{{Name: "up"}, {Expression: ".*", Labels: []model.LabelRule{static("site", "rack1")}}}, false, 0, 0, 0, "", 5},
		"a pattern that does not match the name":    {[]model.MetricRule{{Name: "up"}, {Expression: "^node_"}}, false, 0, 0, 0, "", 3},
		"a pattern of a longer name":                {[]model.MetricRule{{Name: "node"}, {Expression: "^node_load1$"}}, false, 0, 0, 0, "", 1},
		"the pattern's series under another name":   {[]model.MetricRule{{Name: "up"}, {Name: "alive", Expression: "^up$"}}, false, 0, 0, 0, "", 2},
		"another metric under the name":             {[]model.MetricRule{{Name: "up"}, {Name: "up", Expression: "^node_load1$"}}, false, 0, 0, 0, "", 2},
		"a label that reads one it sets, otherwise": {[]model.MetricRule{{Name: "up", Labels: []model.LabelRule{reads("a", "b"), static("b", "x")}}, {Expression: "^up$", Labels: []model.LabelRule{static("b", "x"), reads("a", "b")}}}, false, 0, 0, 0, "", 2},
		"two patterns that both match a metric":     {[]model.MetricRule{{Expression: "^node_"}, {Expression: "^node_cpu"}}, false, 0, 0, 0, `duplicate metric series "node_cpu"`, 3},
		"a name under two rules with one pattern":   {[]model.MetricRule{{Name: "up", Expression: "^up$"}, {Expression: "^up$"}}, false, 0, 0, 0, duplicateUp, 2},
		"a constant label the target's series has":  {[]model.MetricRule{{Name: "up"}, {Expression: "^up$", Labels: []model.LabelRule{static("job", "api")}}}, false, 0, 0, 0, duplicateUp, 2},
	} {
		x := &model.Collector{Name: "node", Decoder: model.DecoderConfig{Type: "prometheus"}, Transform: model.TransformConfig{Type: "prometheus"}}
		applyLimitDefaults(&x.Limits)
		before, now := withRules(x, tc.rules), withRules(x, tc.rules)
		if err := eachRuleChecked(before); err != nil {
			t.Errorf("%s: the rules were refused: %v", name, err)
			continue
		}
		series, invalid := seriesOf(t, before, "text/plain", exposition)
		// Its labels follow the metric's name.
		if said, _, _ := strings.Cut(fmt.Sprint(invalid), " with"); len(series) != tc.series || (invalid == nil) != (tc.invalid == "") || invalid != nil && said != tc.invalid {
			t.Errorf("%s: a scrape makes %d series, %+v, of which validation says %v\nwant %d series and %q", name, len(series), series, invalid, tc.series, tc.invalid)
		}
		err := validateMetricRules(now)
		if !tc.refused {
			if err != nil {
				t.Errorf("%s: the load says %v", name, err)
			}
			continue
		}
		if want := namedPatternSaid("node", tc.earlier, tc.later, tc.named, tc.rules); err == nil || err.Error() != want {
			t.Errorf("%s: the load says %v\nwant %s", name, err, want)
		}
	}
}

// A rule with an expression that sets a type, a scale or a required label
// can fail on a series it matches, and under error_mode log or ignore
// carries on without it. Beside a rule of a name its expression matches,
// with the same labels, what a scrape makes is the target's to say. The
// load refuses such a pair whatever the target has, but for one: a rule
// whose type is histogram or summary is about the metrics of that type
// alone, and is taken beside the name.
//
// What a scrape makes of each such pair is asked here of a target whose
// metric is a gauge, a counter, untyped, a histogram and a summary, the
// rules being as the checks of one rule each take them (eachRuleChecked). A
// type of gauge, counter or untyped applies to the first three: each rule
// makes the series, and the scrape fails, on a duplicate where the type is the
// metric's own and on inconsistent types where it is not; a histogram and a
// summary keep their type, the rule fails on them, and the scrape passes
// with the series the rule of the name made. A scale fails the scrape of
// the first three and passes on the other two. A required label fails every
// scrape whose series have it, and none whose series have not. Where the
// rule of the name cannot make the series either, by a type of its own or a
// label it requires, the scrape passes with no series of the metric. So the
// pairs that fail every scrape of an ordinary target and the pairs that
// pass some are refused alike.
//
// A type of histogram or summary applies to a metric of that type alone:
// the rule fails on every other, and the scrape passes with the series the
// rule of the name made, of four of the five. That pair is taken, and
// fails the scrape of the one target whose metric is of that type, on the
// duplicate. It is taken with a scale or a required label besides, which
// keep the rule from more series and from no fewer: with a scale it fails
// on the histogram too, and makes no series of any of the five. And it is
// taken with another type in the rule of the name, a gauge or the other of
// the two, where no scrape has a series twice: of a metric of the
// pattern's type the rule of the name fails and the rule with the
// expression makes the one series, as a scrape under error_mode fail,
// which that rule does not fail, shows. With the same type in both rules
// the rule of the name makes the metric only where the other makes it too,
// a duplicate of a metric of that type and no series of any other, and the
// pair is refused — with a scale in the rule with the expression as well,
// though that rule then makes no series and no scrape has one twice, the
// type alone deciding.
//
// The load, where it refuses one of these pairs, names what the rule with
// the expression sets — the type, the scale, each required label once —
// says that the series the rule does not fail on are made by each rule, and
// that the scrape then fails on a duplicate, or on inconsistent types where
// one rule sets a type the other does not, and says nothing of the pairs it
// takes, which are those the book names (keptToItsType). Under error_mode
// fail the rule fails the scrape where it fails on a series, so no scrape
// of such a pair passes but one the rule of the name fails on: every pair
// is refused then, in those words.
func TestOnlyAPatternOfHistogramsOrSummariesIsTakenBesideANameItMatches(t *testing.T) {
	two := 2.0
	reads := func(name string, required bool) model.LabelRule {
		return model.LabelRule{Name: name, Expression: name, Required: required}
	}
	targets := [5]struct{ metric, exposition string }{
		{"a gauge", "# TYPE m gauge\nm{job=\"api\"} 1\n"},
		{"a counter", "# TYPE m counter\nm{job=\"api\"} 1\n"},
		{"untyped", "m{job=\"api\"} 1\n"},
		{"a histogram", "# TYPE m histogram\nm_bucket{job=\"api\",le=\"1\"} 1\nm_bucket{job=\"api\",le=\"+Inf\"} 2\nm_sum{job=\"api\"} 3\nm_count{job=\"api\"} 2\n"},
		{"a summary", "# TYPE m summary\nm{job=\"api\",quantile=\"0.5\"} 1\nm_sum{job=\"api\"} 3\nm_count{job=\"api\"} 2\n"},
	}
	// What a scrape makes of the metric: each rule's series, which fails it
	// as a duplicate or as two types, the series of the rule of the name
	// alone, that of the rule with the expression alone, the rule of the
	// name failing on the metric, or none.
	const (
		twice = `duplicate metric series "m"`
		types = `metric "m" has inconsistent types`
		once  = "one series"
		other = "one series, the pattern's rule's"
		none  = "no series"
	)
	m := model.MetricRule{Name: "m"}
	typed := func(metricType model.MetricType) model.MetricRule {
		return model.MetricRule{Name: "m", Type: metricType}
	}
	pattern := func(rule model.MetricRule) model.MetricRule {
		rule.Expression = "^m$"
		return rule
	}
	histogram, summary := model.HistogramMetricType, model.SummaryMetricType
	shapes, takenShapes := 0, 0
	for name, tc := range map[string]struct {
		named, pattern model.MetricRule
		// taken says the load takes the pair under log and ignore.
		taken bool
		// sets is what the load names of the rule with the
		// expression, and the load names where it refuses the pair, and
		// twoTypes whether it says the rules may give the metric two types.
		sets     string
		twoTypes bool
		made     [5]string
	}{
		"type: gauge":   {m, pattern(model.MetricRule{Type: model.GaugeMetricType}), false, "the type of rule 2 does", true, [5]string{twice, types, types, once, once}},
		"type: counter": {m, pattern(model.MetricRule{Type: model.CounterMetricType}), false, "the type of rule 2 does", true, [5]string{types, twice, types, once, once}},
		"type: untyped": {m, pattern(model.MetricRule{Type: model.UntypedMetricType}), false, "the type of rule 2 does", true, [5]string{types, types, twice, once, once}},
		"a scale":       {m, pattern(model.MetricRule{Scale: &two}), false, "the scale of rule 2 does", false, [5]string{twice, twice, twice, once, once}},
		"a required label the series have": {
			model.MetricRule{Name: "m", Labels: []model.LabelRule{reads("job", false)}}, pattern(model.MetricRule{Labels: []model.LabelRule{reads("job", true)}}),
			false, `the required label "job" of rule 2 does`, false, [5]string{twice, twice, twice, twice, twice},
		},
		"a required label the series have not": {
			model.MetricRule{Name: "m", Labels: []model.LabelRule{reads("zone", false)}}, pattern(model.MetricRule{Labels: []model.LabelRule{reads("zone", true)}}),
			false, `the required label "zone" of rule 2 does`, false, [5]string{once, once, once, once, once},
		},
		"a label both rules require": {
			model.MetricRule{Name: "m", Labels: []model.LabelRule{reads("zone", true)}}, pattern(model.MetricRule{Labels: []model.LabelRule{reads("zone", true)}}),
			false, `the required label "zone" of rule 2 does`, false, [5]string{none, none, none, none, none},
		},
		"a type and a scale": {m, pattern(model.MetricRule{Type: model.GaugeMetricType, Scale: &two}), false, "the type and the scale of rule 2 do", true, [5]string{twice, types, types, once, once}},
		"a type, a scale and two required labels": {
			model.MetricRule{Name: "m", Labels: []model.LabelRule{reads("job", false), reads("zone", false)}},
			pattern(model.MetricRule{Type: model.CounterMetricType, Scale: &two, Labels: []model.LabelRule{reads("job", true), reads("zone", true)}}),
			false, `the type, the scale, the required label "job" and the required label "zone" of rule 2 do`, true, [5]string{once, once, once, once, once},
		},
		"a type in the rule of the name alone": {typed(model.CounterMetricType), pattern(model.MetricRule{Scale: &two}), false, "the scale of rule 2 does", true, [5]string{types, twice, types, none, none}},
		"one type in both rules":               {typed(model.CounterMetricType), pattern(model.MetricRule{Type: model.CounterMetricType}), false, "the type of rule 2 does", false, [5]string{twice, twice, twice, none, none}},

		// A rule about the histograms alone, or the summaries.
		"type: histogram":             {m, pattern(model.MetricRule{Type: histogram}), true, "the type of rule 2 does", true, [5]string{once, once, once, twice, once}},
		"type: summary":               {m, pattern(model.MetricRule{Type: summary}), true, "the type of rule 2 does", true, [5]string{once, once, once, once, twice}},
		"type: histogram and a scale": {m, pattern(model.MetricRule{Type: histogram, Scale: &two}), true, "the type and the scale of rule 2 do", true, [5]string{once, once, once, once, once}},
		"type: summary and a scale":   {m, pattern(model.MetricRule{Type: summary, Scale: &two}), true, "the type and the scale of rule 2 do", true, [5]string{once, once, once, once, once}},
		"type: histogram and a required label the series have": {
			model.MetricRule{Name: "m", Labels: []model.LabelRule{reads("job", false)}}, pattern(model.MetricRule{Type: histogram, Labels: []model.LabelRule{reads("job", true)}}),
			true, `the type and the required label "job" of rule 2 do`, true, [5]string{once, once, once, twice, once},
		},
		"type: histogram and a required label the series have not": {
			model.MetricRule{Name: "m", Labels: []model.LabelRule{reads("zone", false)}}, pattern(model.MetricRule{Type: histogram, Labels: []model.LabelRule{reads("zone", true)}}),
			true, `the type and the required label "zone" of rule 2 do`, true, [5]string{once, once, once, once, once},
		},
		"type: histogram beside type: gauge":   {typed(model.GaugeMetricType), pattern(model.MetricRule{Type: histogram}), true, "the type of rule 2 does", true, [5]string{once, once, once, other, none}},
		"type: summary beside type: counter":   {typed(model.CounterMetricType), pattern(model.MetricRule{Type: summary}), true, "the type of rule 2 does", true, [5]string{once, once, once, none, other}},
		"type: histogram beside type: summary": {typed(summary), pattern(model.MetricRule{Type: histogram}), true, "the type of rule 2 does", true, [5]string{none, none, none, other, once}},
		"type: summary beside type: histogram": {typed(histogram), pattern(model.MetricRule{Type: summary}), true, "the type of rule 2 does", true, [5]string{none, none, none, once, other}},
		"type: histogram beside a scale":       {model.MetricRule{Name: "m", Scale: &two}, pattern(model.MetricRule{Type: histogram}), true, "the type of rule 2 does", true, [5]string{once, once, once, other, none}},
		"type: histogram in both rules":        {typed(histogram), pattern(model.MetricRule{Type: histogram}), false, "the type of rule 2 does", false, [5]string{none, none, none, twice, none}},
		"type: summary in both rules":          {typed(summary), pattern(model.MetricRule{Type: summary}), false, "the type of rule 2 does", false, [5]string{none, none, none, none, twice}},
		"type: histogram in both, and a scale": {typed(histogram), pattern(model.MetricRule{Type: histogram, Scale: &two}), false, "the type and the scale of rule 2 do", false, [5]string{none, none, none, once, none}},
		"type: histogram in both, and its label": {
			model.MetricRule{Name: "m", Type: histogram, Labels: []model.LabelRule{reads("job", false)}}, pattern(model.MetricRule{Type: histogram, Labels: []model.LabelRule{reads("job", true)}}),
			false, `the type and the required label "job" of rule 2 do`, false, [5]string{none, none, none, twice, none},
		},
	} {
		shapes++
		if tc.taken {
			takenShapes++
		}
		for _, mode := range []string{"log", "ignore", "fail"} {
			x := &model.Collector{Name: "node", Decoder: model.DecoderConfig{Type: "prometheus"}, Transform: model.TransformConfig{Type: "prometheus"}}
			applyLimitDefaults(&x.Limits)
			tc.pattern.ErrorMode = mode
			rules := []model.MetricRule{tc.named, tc.pattern}
			before, now := withRules(x, rules), withRules(x, rules)
			if err := eachRuleChecked(before); err != nil {
				t.Errorf("%s, %s: the rules were refused: %v", name, mode, err)
				continue
			}
			for at, target := range targets {
				series, invalid, failed := scrapeOf(t, before, target.exposition)
				made := map[bool]string{true: none, false: once}[len(series) == 0]
				if invalid != nil {
					made, _, _ = strings.Cut(invalid.Error(), " with") // its labels follow
				}
				// Which rule made a series that is there once is told by
				// error_mode fail alone: that of the rule with the expression
				// is there then, and the scrape passes.
				want := tc.made[at]
				if want == other {
					want = once
				}
				switch {
				case mode != "fail" || tc.made[at] == other:
					if failed != nil || made != want || made == once && len(series) != 1 {
						t.Errorf("%s, %s, of %s: a scrape makes %d series, %q, and fails with %v\nwant %q", name, mode, target.metric, len(series), made, failed, tc.made[at])
					}
				case tc.made[at] == once || tc.made[at] == none:
					// What the rule carried on without fails the scrape.
					if failed == nil {
						t.Errorf("%s, %s, of %s: a scrape makes %d series, %q, and the rule fails it nowhere", name, mode, target.metric, len(series), made)
					}
				case failed != nil || made != tc.made[at]:
					t.Errorf("%s, %s, of %s: a scrape makes %d series, %q, and fails with %v\nwant %q", name, mode, target.metric, len(series), made, failed, tc.made[at])
				}
			}
			// The words of a pair the load refuses.
			err := validateMetricRules(now)
			want := namedPatternSaid("node", 0, 1, 0, rules)
			taken := tc.taken && mode != "fail"
			if book := keptToItsType(rules[0], rules[1]); book != taken {
				t.Errorf("%s, %s: by the book the rule with the expression keeps to its type: %v, want %v", name, mode, book, taken)
			}
			switch {
			case taken && err != nil:
				t.Errorf("%s, %s: the load says %v", name, mode, err)
			case !taken && (err == nil || err.Error() != want):
				t.Errorf("%s, %s: the load says %v\nwant %s", name, mode, err, want)
			}
			if mode == "fail" {
				// In the words of a rule that makes every series or fails
				// the scrape.
				if !strings.Contains(want, namedPatternTwice) || strings.Contains(want, "inconsistent types") {
					t.Errorf("%s, %s: the load says %v", name, mode, want)
				}
				continue
			}
			if sets := "their labels are alike; " + tc.sets + " not keep it from the metric, since every series of the metric that rule 2 does not fail on is made by each rule, and a scrape that has a series twice fails, as a duplicate metric series"; !strings.Contains(want, sets) || strings.Contains(want, "where the two rules give the metric different types, as a metric of inconsistent types") != tc.twoTypes {
				t.Errorf("%s, %s: the load said %s\nwant it to say %q, and of two types: %v", name, mode, want, sets, tc.twoTypes)
			}
		}
	}
	if shapes != 26 || takenShapes != 11 {
		t.Errorf("%d pairs were tried, of which the load takes %d under log and ignore", shapes, takenShapes)
	}
}

// scrapeOf is what a scrape makes of an exposition with the collector's
// rules, as they are once the load filled in their defaults: the series and
// what validating them says, which is what fails a scrape, or the failure
// of a rule that fails it.
func scrapeOf(t *testing.T, x *model.Collector, exposition string) (series []model.Metric, invalid, failed error) {
	t.Helper()
	response := &fetch.HTTPResponse{StatusCode: 200, Body: []byte(exposition), Headers: http.Header{"Content-Type": {"text/plain"}}}
	decoded, err := decode.Decode(response, x)
	if err != nil {
		t.Fatalf("%s: %v", exposition, err)
	}
	set, err := transform.Transform(transform.LeaveRuleLoggingToCaller(context.Background()), decoded, response, x, "python3")
	if err != nil || set == nil {
		return nil, nil, err
	}
	return set.Metrics, set.Validate(x.Limits), nil
}

// A pair is told of once, at the later of its two rules, after the rules
// that are the same rule as an earlier one, which are told of as that and
// of nothing else. Of up, a pattern of every metric, up again, down, the
// pattern again and load under a pattern of its own, the load reports the
// copies, rules 1 and 3 and rules 2 and 5, and then rules 1 and 2 and rules
// 2 and 4, each for the metric its rule names: not rule 3 beside rule 2,
// nor rule 5 beside rule 1 or rule 4, which taking the copies out leaves
// nothing of. A rule the load refuses for something else is held against no
// other.
func TestEachNamedMetricAPatternMatchesIsToldOfOnce(t *testing.T) {
	x := &model.Collector{Name: "node", Transform: model.TransformConfig{Type: "prometheus"}}
	up, down, every, load := model.MetricRule{Name: "up"}, model.MetricRule{Name: "down"}, model.MetricRule{Expression: ".*"}, model.MetricRule{Name: "load", Expression: "^node_load1$"}
	rules := []model.MetricRule{up, every, up, down, every, load}
	want := []string{sameRuleSaid("node", 0, 2, up), sameRuleSaid("node", 1, 4, every), namedPatternSaid("node", 0, 1, 0, rules), namedPatternSaid("node", 1, 3, 3, rules)}
	if got := problemTexts(validateMetricRules(withRules(x, rules))); !slices.Equal(got, want) {
		t.Errorf("the load says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A name two patterns match is told of beside each, and a pattern that
	// matches two names beside each of them.
	rules = []model.MetricRule{{Expression: "^up"}, up, {Expression: "up$"}, {Name: "startup"}}
	want = []string{namedPatternSaid("node", 0, 1, 1, rules), namedPatternSaid("node", 1, 2, 1, rules), namedPatternSaid("node", 2, 3, 3, rules)}
	if got := problemTexts(validateMetricRules(withRules(x, rules))); !slices.Equal(got, want) {
		t.Errorf("the load says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A rule refused for something else is refused for that alone.
	rules = []model.MetricRule{{Name: "up", Type: "meter"}, {Expression: "^up$"}, {Name: "up", Expression: "("}}
	got := problemTexts(validateMetricRules(withRules(x, rules)))
	if len(got) != 2 || got[0] != `collector "node" metric "up" has invalid type "meter"; it is gauge, counter, histogram, summary or untyped` || !strings.HasPrefix(got[1], `collector "node" metric "up" expression "(": `) {
		t.Errorf("the load says\n%s", strings.Join(got, "\n"))
	}
}

// problemTexts is what a check says, problem by problem.
func problemTexts(err error) []string {
	if err == nil {
		return nil
	}
	problems := model.Problems{err}
	if several, ok := errors.AsType[model.Problems](err); ok {
		problems = several
	}
	texts := make([]string, len(problems))
	for i, problem := range problems {
		texts[i] = problem.Error()
	}
	return texts
}
