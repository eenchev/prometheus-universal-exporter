package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// validateMetricRules checks each metric rule and fills in its defaults. It
// reports the mistakes of every rule. A rule's own settings stop that rule at
// the first mistake, and then all its expressions are checked
// (CheckMetricRuleAt). A python rule that passes both is told about
// everything it sets that such a rule does not take (checkPythonRule). A
// prometheus rule that passes them all must still say which metrics it is
// about (checkPrometheusRuleSelects). The rules that pass all of that are
// then compared with each other. No two may be the same rule, and no
// prometheus rule's expression may match the name of a metric another rule
// passes on with the same labels (checkRulesDiffer,
// checkNoPatternRepeatsAName).
func validateMetricRules(x *model.Collector) error {
	// The maps of the files the rules name are part of the rules from here
	// on (valuemapfiles.go).
	if err := readValueMapFiles(x); err != nil {
		return err
	}
	var errs []error
	sound := make([]bool, len(x.Metrics))
	for i := range x.Metrics {
		err := validateMetricRule(x, i)
		if err == nil {
			err = checkPrometheusRuleSelects(x, i)
		}
		sound[i] = err == nil
		errs = append(errs, err)
	}
	errs = append(errs, transform.CheckLabelValueMapsAgree(x))
	errs = append(errs, checkRulesDiffer(x, sound)...)
	return model.JoinProblems(errs...)
}

// checkRulesDiffer refuses two rules of a collector that are the same rule:
// alike in everything that decides which series a rule makes and from what.
// Each then makes every series the other makes, with one name and one set of
// labels, and every scrape fails on the first of them with `validation
// failed: duplicate metric series "up" without labels`. A configuration mistake, such as a
// rule pasted twice, is then reported as a scrape failure for as long as the
// exporter runs.
//
// Two rules are the same rule when they are alike in:
//
//   - name, expression and items, each as written, "" being the key left
//     out;
//   - their labels: the same names, each with the same value or the same
//     expression (ruleLabels);
//   - value_map and time_format, which say which texts the rule reads a
//     value from.
//
// The last two are compared because rules that differ in them need not make
// the same series. A rule reads no value from a text its value_map does not
// hold or its time_format does not fit. So rules alike except for those can
// each read what the other cannot (a field that is "up" or a number, a time
// written one way or another), and a scrape gets the one series.
//
// Everything else a rule sets changes the value or the help text of its
// series, or what happens when it has none, but never which series it is:
// scale and time_zone, description, required and error_mode, and a label's
// required and truncate. Two rules that differ only in those are the same
// rule, as are two that differ in nothing. A label's value_map is looked up
// by the rule's name, so rules of one name share it
// (CheckLabelValueMapsAgree), and a name has one type (checkMetricFamilies).
// Neither can tell two such rules apart.
//
// A python rule makes no series; the script does. Two alike python rules
// name one of the script's series twice, which changes nothing, so they load.
//
// The comparison is of what is written. Two expressions that mean the same
// but are written differently count as two rules: they load, and fail the
// scrape as before. One pair of rules that select the same thing in other
// words is decided by the configuration alone, and is refused after the
// copies: a prometheus rule without an expression, which matches the metric
// of its name, and one whose expression matches that name
// (checkNoPatternRepeatsAName).
//
// Only rules that passed the per-rule checks (sound) are compared. So a rule
// those checks refuse gets the same message as before, and is told about its
// copy once it gets that far. Each rule that repeats an earlier one is
// reported against the first of its kind. Both are named by their places
// among the collector's rules, counted from 1 as CheckLabelValueMapsAgree
// counts them.
func checkRulesDiffer(x *model.Collector, sound []bool) []error {
	if x.Transform.Type == "python" {
		return nil
	}
	// Rules alike in the four texts are few, and only those have their
	// labels and value_maps compared.
	type texts struct{ name, expression, items, labelsFrom, timeFormat string }
	var errs []error
	alike := map[texts][]int{}
	// The rules that repeat no earlier one, in their order.
	var distinct []int
	for i := range x.Metrics {
		if !sound[i] {
			continue
		}
		r := &x.Metrics[i]
		key := texts{r.Name, r.Expression, r.Items, r.LabelsFrom, r.TimeFormat}
		first := slices.IndexFunc(alike[key], func(earlier int) bool {
			other := &x.Metrics[earlier]
			return maps.Equal(r.ValueMap, other.ValueMap) && alikeInLabels(x, r, other)
		})
		if first < 0 {
			alike[key] = append(alike[key], i)
			distinct = append(distinct, i)
			continue
		}
		of := fmt.Sprintf("of metric %q", r.Name)
		if r.Name == "" {
			of = fmt.Sprintf("of the metrics that match %q", r.Expression)
		}
		errs = append(errs, fmt.Errorf("collector %q metrics rule %d and rule %d are the same rule %s: alike in name, expression, items and labels, each makes every series the other makes, and a scrape that has a series twice fails, as a duplicate metric series; take one of the two out, or tell their series apart by a label, as with a static label that has another value in each", x.Name, alike[key][first]+1, i+1, of))
	}
	return append(errs, checkNoPatternRepeatsAName(x, distinct)...)
}

// checkNoPatternRepeatsAName refuses a pair of rules of a prometheus
// collector where one rule has no expression and passes on the metric of its
// name, the other has an expression that matches that same name, and both
// give the metric's series one name and the same labels:
//
//	metrics:
//	  - name: up
//	  - expression: '^up'
//
// Each of them then makes every series of the metric. A scrape that has a
// series twice fails with `validation failed: duplicate metric series "up" without labels`,
// on every scrape of a target that has the metric. For a target without it,
// the rule of the name makes nothing and, unless it is not required, reports
// the metric missing. So the rule of the name, which is only about that
// metric, makes a series in no scrape that passes. The configuration alone
// shows this: the name is written, and whether a regular expression matches
// a known text is decided here as the transform decides it for each series,
// with the expression compiled the same way and matched anywhere in the name
// (transform.applyPrometheusTransform).
//
// The rules give the series one name when the rule with the expression has
// no name, and so keeps the metric's own, or has that same name, under which
// it exports what it matches. With another name it exports the metric under
// that name, a different family, and the two rules are not compared. Their
// labels are the same when the rules are alike in them the way two identical
// rules are (alikeInLabels). No prometheus rule has a value_map or a
// time_format, which would tell such rules apart (transform.CheckMetricRuleAt).
//
// Nothing else the rule of the name sets changes this. With a type the other
// rule lacks, the scrape fails on a metric of inconsistent types before it
// reaches the duplicate. Where its scale or type cannot apply to the metric
// (a histogram or a summary), or a label it requires is missing, the rule
// fails on the series instead of making it, and still makes none.
//
// Other settings of the rule with the expression can change what a scrape
// does, but with one exception they do not change the verdict. That rule can
// also fail on a series of the metric (canFailOnASeries): its type or scale
// cannot apply to a histogram or a summary, which keeps its own type and
// takes no scale; a type of histogram or summary applies to nothing else;
// and a series may lack a label the rule requires. Under error_mode log or
// ignore it then carries on without that series, and the scrape passes with
// the series the rule of the name made. So the result of such a pair depends
// on the target: `{name: lat}` beside `{expression: '.*',
// scale: 0.001}` passes where lat is a histogram and fails on a duplicate
// where it is a gauge, and `{name: up}` beside `{expression: '^up$', type:
// gauge}` fails every scrape of a target whose up is a gauge, a counter or
// untyped. Such pairs are refused with the others: a setting that fails on
// some series cannot keep a rule away from a metric, since every series it
// does not fail on is made twice. The error says that, instead of saying that
// every series is made twice, and names what the rule sets.
//
// The exception is a rule with an expression that is only about histograms,
// or only about summaries (keepsToItsType): `{name: up}` beside
// `{expression: '.*', type: histogram, error_mode: ignore}` means the metric
// up and every histogram, and loads. That type applies to no metric of
// another type. So the rule fails on every gauge, counter and untyped metric
// and every metric of the other of the two types, and under error_mode log
// or ignore it carries on without them. That leaves an ordinary metric to the
// rule of its name. The pair makes a series twice only where the target's
// metric of that name is itself of that type, and such a target's scrape
// fails on the duplicate, as it does for two rules whose expressions both
// match a metric. Anything else the rule sets, a scale or a required label,
// comes after its type and keeps it from more series, not fewer. The pair is
// still refused where the rule of the name sets that same type, since it
// then makes the metric only where the other rule makes it too. It is also
// refused where the error_mode is fail, since the rule then fails the scrape
// on the first metric of another type.
//
// Nothing else is refused. Two rules that both have an expression, such as
// '^node_' and '^node_cpu', make a series twice only where the target has a
// metric both match, which no configuration says. The same holds for a rule
// of a name and one that exports another metric under that name, and for
// rules whose labels differ as written but come out the same on a target.
// Those load, and fail the scrape that has such a series, as before.
//
// The rules compared are those that repeat no earlier rule (distinct), in
// their order. A copy is reported as the same rule as the first of its kind
// (checkRulesDiffer) and for nothing else. So no pair is reported twice, and
// removing the copy leaves what is reported for the first. Each pair is
// reported once, at the later of its two rules. Both are named by their
// places among the collector's rules, counted from 1.
func checkNoPatternRepeatsAName(x *model.Collector, distinct []int) []error {
	if x.Transform.Type != "prometheus" {
		return nil
	}
	var errs []error
	for at, later := range distinct {
		for _, earlier := range distinct[:at] {
			named, matching := earlier, later
			if x.Metrics[named].Expression != "" {
				named, matching = later, earlier
			}
			n, m := &x.Metrics[named], &x.Metrics[matching]
			if n.Name == "" || n.Expression != "" || m.Expression == "" || m.Name != "" && m.Name != n.Name || keepsToItsType(n, m) {
				continue
			}
			if pattern, err := expr.CompileRegex(m.Expression); err != nil || !pattern.MatchString(n.Name) || !alikeInLabels(x, n, m) {
				continue
			}
			twice := ", so each makes every series of the metric, and a scrape that has a series twice fails, as a duplicate metric series"
			if settings := canFailOnASeries(m); len(settings) > 0 && m.ErrorMode != model.ErrorModeFail {
				// The rule carries on without a series it fails on, so not
				// every series need be made twice; and the two make one of
				// two types where one sets a type the other has not.
				does, list := "does", settings[0]
				if last := len(settings) - 1; last > 0 {
					does, list = "do", strings.Join(settings[:last], ", ")+" and "+settings[last]
				}
				types := ""
				if n.Type != m.Type {
					types = " or, where the two rules give the metric different types, as a metric of inconsistent types"
				}
				twice = fmt.Sprintf("; %s of rule %d %s not keep it from the metric, since every series of the metric that rule %d does not fail on is made by each rule, and a scrape that has a series twice fails, as a duplicate metric series%s", list, matching+1, does, matching+1, types)
			}
			errs = append(errs, fmt.Errorf("collector %q metrics rule %d and rule %d both pass on metric %q: rule %d passes on the metric of that name, the expression %q of rule %d matches that name, and their labels are alike%s; take one of the two out, write the expression so that it does not match %q, or tell their series apart by a label, as with a static label that has another value in each", x.Name, earlier+1, later+1, n.Name, named+1, m.Expression, matching+1, twice, n.Name))
		}
	}
	return errs
}

// keepsToItsType reports whether a prometheus rule with an expression, with
// its defaults filled in, leaves to a rule of a name the metric that rule
// passes on, by its type. That holds when the type is histogram or summary,
// which applies to a metric of that type and no other
// (transform.applyPrometheusTransform), and the rule carries on without the
// series it fails on, because its error_mode is not fail. The rule of the
// name must also not set that type itself: it would then make the metric
// only where it is of that type, as the other rule does.
func keepsToItsType(named, matching *model.MetricRule) bool {
	ofOneShape := matching.Type == model.HistogramMetricType || matching.Type == model.SummaryMetricType
	return ofOneShape && matching.ErrorMode != model.ErrorModeFail && named.Type != matching.Type
}

// canFailOnASeries names what a prometheus rule sets that can fail on a
// series the rule matches (transform.applyPrometheusTransform), in the words
// an error uses. These are the type and the scale, which cannot apply to
// every metric (a histogram or a summary keeps its own type and takes no
// scale, and nothing else becomes one), and each label the rule requires,
// which is read from the series and may be missing from it. Under error_mode
// log or ignore the rule carries on without such a series.
func canFailOnASeries(r *model.MetricRule) []string {
	var settings []string
	if r.Type != "" {
		settings = append(settings, "the type")
	}
	if r.Scale != nil {
		settings = append(settings, "the scale")
	}
	for _, label := range r.Labels {
		if !label.Required {
			continue
		}
		// A label written twice is named once.
		if setting := fmt.Sprintf("the required label %q", label.Name); !slices.Contains(settings, setting) {
			settings = append(settings, setting)
		}
	}
	return settings
}

// alikeInLabels says whether two rules of a collector give a series the
// same labels as far as the rules say: the same names, each with the same
// value or the same expression (ruleLabels).
func alikeInLabels(x *model.Collector, a, b *model.MetricRule) bool {
	return slices.EqualFunc(ruleLabels(x, a), ruleLabels(x, b), func(a, b model.LabelRule) bool {
		return a.Name == b.Name && a.Value == b.Value && a.Expression == b.Expression
	})
}

// ruleLabels returns a rule's labels as alikeInLabels compares them: in the
// order of their names, since a series gets a label by its name wherever the
// rule writes it. So two rules whose labels are written in another order are
// the same rule. Labels of one name keep their written order, and the last
// of them is the one a series gets.
//
// A prometheus rule's label reads a label of the series the rule passes on,
// and a label written before it may have set that. With labels a, read from
// b, and b, a constant, a is the target's b when a is written first, and the
// constant when b is. Where a label of such a rule reads one the rule sets
// under another name, the order decides the series, and the labels are
// compared in their written order.
func ruleLabels(x *model.Collector, r *model.MetricRule) []model.LabelRule {
	if x.Transform.Type == "prometheus" {
		for _, label := range r.Labels {
			if !label.Static() && label.Expression != label.Name && slices.ContainsFunc(r.Labels, func(other model.LabelRule) bool { return other.Name == label.Expression }) {
				return r.Labels
			}
		}
	}
	labels := slices.Clone(r.Labels)
	slices.SortStableFunc(labels, func(a, b model.LabelRule) int { return strings.Compare(a.Name, b.Name) })
	return labels
}

// checkPrometheusRuleSelects refuses the rule at index of a prometheus
// collector's metrics when it has neither a name nor an expression. Such a
// rule passes on the metrics whose names its expression matches, or, without
// an expression, the metric its name names. With neither, the pattern it was
// matched by came to ^$ (transform.applyPrometheusTransform,
// decode.prometheusKeeps), which is no metric's name. So the rule loaded and
// selected nothing by construction. Being required unless it says otherwise,
// it was reported as missing on every scrape, `metric "" is not in the
// response`: a configuration mistake reported as the target's. With
// required: false nothing was ever said. Whatever else it set (a type, a
// description, labels) applied to no series.
//
// A key written "" is the key left out, so name: "" and expression: "" count
// as neither. A name or an expression of only blanks is refused before this,
// as no metric name and as no pattern (transform.CheckMetricRuleAt).
//
// The rule has no name, so the error says which rule of the collector it is,
// counted from 1 as CheckLabelValueMapsAgree counts them. It runs after every
// check that existed before it, so a rule those checks refuse keeps the
// message it had.
func checkPrometheusRuleSelects(x *model.Collector, index int) error {
	if r := x.Metrics[index]; x.Transform.Type != "prometheus" || r.Name != "" || r.Expression != "" {
		return nil
	}
	return fmt.Errorf("collector %q metrics rule %d has neither a name nor an expression, and a prometheus rule needs one of them to say which of the target's metrics it passes on: an expression, a regular expression matched against a metric's name as the target gives it, anywhere in it, to match metrics by, or a name, to match the metric of that name; with neither it matches no metric, so write one, as in expression: '^node_' or name: up, or expression: '.*' for a rule about every metric, or take the rule out", x.Name, index+1)
}

// validateMetricRule checks the metric rule at index of the collector's
// metrics and fills in its defaults. Its messages name the rule as
// transform.RuleWhere does: by its metric name or, when it has no name, by
// its place among the collector's rules.
func validateMetricRule(x *model.Collector, index int) error {
	r, where := &x.Metrics[index], transform.RuleWhere(x, index)
	// Whether the rule wrote a type and an error_mode is asked before their
	// defaults are filled in, after which a key left out reads as one that
	// was written (checkPythonRule).
	wroteType, wroteErrorMode := r.Type != "", r.ErrorMode != ""
	if r.ErrorMode == "" {
		r.ErrorMode = model.ErrorModeLog
	}
	if err := checkErrorPolicy(x.Name, transform.RuleName(r, index)+" error_mode", r.ErrorMode); err != nil {
		return err
	}
	// A prometheus transform's rule without a type keeps the type of
	// the series it passes through: a counter stays a counter, a
	// histogram a histogram. Every other rule makes its own samples,
	// gauges unless it says otherwise.
	if r.Type == "" && x.Transform.Type != "prometheus" {
		r.Type = model.GaugeMetricType
	}
	// A histogram block asks for a histogram of the values the rule reads,
	// and is checked before the type, which it is what allows.
	if err := checkHistogramRule(x, r, where); err != nil {
		return err
	}
	switch r.Type {
	case model.GaugeMetricType, model.CounterMetricType, model.UntypedMetricType:
	case "":
	case model.HistogramMetricType, model.SummaryMetricType:
		// Only a series that already is a histogram or a summary has buckets
		// or quantiles to expose. A rule reading one number would expose a
		// histogram with a single plain sample, which no parser accepts. A rule
		// with a histogram block counts its values in buckets of its own.
		if r.Histogram != nil {
			break
		}
		if x.Transform.Type != "prometheus" {
			return fmt.Errorf("%s has type %s, which only a prometheus transform can give, passing through a %s that has its buckets or quantiles; a %s rule reads one value, so use gauge, counter or untyped%s", where, r.Type, r.Type, x.Transform.Type, histogramBlockAdvice(r.Type, x.Transform.Type))
		}
	default:
		return fmt.Errorf("%s has invalid type %q; it is %s", where, r.Type, model.Choices(model.MetricTypes))
	}
	// The rule has no name to be named by, so where says which rule of the
	// collector it is.
	if strings.TrimSpace(r.Name) == "" && x.Transform.Type != "prometheus" && x.Transform.Type != "python" {
		return fmt.Errorf("%s has no name", where)
	}
	if strings.TrimSpace(r.Expression) == "" && x.Transform.Type != "python" && x.Transform.Type != "prometheus" {
		return fmt.Errorf("%s has no expression", where)
	}
	names := make(map[string]bool, len(r.Labels))
	for j, label := range r.Labels {
		if strings.TrimSpace(label.Name) == "" {
			return fmt.Errorf("%s has a label without a name", where)
		}
		// Two labels of one name would be one label on the series, whose
		// value the later of them had and the earlier lost unsaid.
		if names[label.Name] {
			return fmt.Errorf("%s has two labels named %q; a series has one label of a name, so remove one of them or give it another name", where, label.Name)
		}
		names[label.Name] = true
		// A label name must be valid for a scrape under the collector's
		// name_escaping, unless transform.remove_labels or rename_labels
		// takes it off before the scrape checks it
		// (transform.TakesLabelNameBeforeRenames).
		if !transform.TakesLabelNameBeforeRenames(x, label.Name) {
			return fmt.Errorf("%s has invalid label name %q%s", where, label.Name, transform.EscapingAdvice(label.Name))
		}
		if err := transform.CheckLabelNameBeforeRenames(x, label.Name); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		// An expression of only blanks is not the key left out (only "" is),
		// and it cannot read a label either. The label is then not static
		// (model.LabelRule.Static), so a value beside it was never exported,
		// while a csv rule read the column of that name and a prometheus rule
		// the source label of that name.
		if label.Expression != "" && strings.TrimSpace(label.Expression) == "" {
			return fmt.Errorf("%s label %q expression %q is nothing but blanks; write the expression that reads the label from the response, or leave expression out and set value for a constant", where, label.Name, label.Expression)
		}
		hasValue, hasExpression := label.Value != "", strings.TrimSpace(label.Expression) != ""
		// A value that holds a placeholder (fetch.ParseLabelParams) is not
		// always present like a constant: it is what the probe gives. So it
		// cannot be required either, and the error says why. A python rule's
		// label takes no value at all, placeholder or not, and is left to the
		// cases that say so.
		templated := hasValue && fetch.TemplatedRuleLabel(x, index, j)
		switch {
		case hasValue && hasExpression:
			return fmt.Errorf("%s label %q sets both value and expression; set value for a static label, or expression to read it from the response", where, label.Name)
		case !hasValue && !hasExpression:
			return fmt.Errorf("%s label %q needs a value, for a static label, or an expression, to read it from the response", where, label.Name)
		case templated && label.Required && x.Transform.Type != "python":
			return fmt.Errorf("%s label %q cannot be required: its value has a {{param_...}} placeholder, so it comes from the probe, and required is for a label an expression reads from the response. A probe that leaves out a parameter whose placeholder has no default is answered 400, and a placeholder with an empty default, {{param_<name>:}}, leaves the label off because the configuration says so; remove required", where, label.Name)
		case hasValue && label.Required && !templated:
			return fmt.Errorf("%s label %q has a static value, so it cannot be required; its value is always there", where, label.Name)
		case label.Required && x.Transform.Type == "python":
			return fmt.Errorf("%s label %q cannot be required: a python transform's labels come from its script, not from label expressions", where, label.Name)
		}
	}
	if err := checkPythonRuleLabels(x, r, where); err != nil {
		return err
	}
	if err := transform.CheckMetricRuleAt(x, index); err != nil {
		return err
	}
	return checkPythonRule(x, r, where, wroteType, wroteErrorMode)
}

// histogramBlockAdvice ends the refusal of a rule's type histogram, which
// its transform cannot give, by pointing to the histogram block, which makes
// a histogram of the values the rule reads. It does so where the transform
// takes the block: every transform but python, whose script makes its
// series itself.
func histogramBlockAdvice(t model.MetricType, transform string) string {
	if t != model.HistogramMetricType || transform == "python" {
		return ""
	}
	return ", or add a histogram block with the upper bounds of its buckets, as in histogram: {buckets: [0.1, 0.5, 1]}, to count the values the rule reads in a histogram"
}

// checkPythonRuleLabels refuses a constant on a label of a python rule. The
// script makes the series and sets their labels itself. A rule makes no
// series, and the only thing its label does is name a label of the script's
// series to cut with truncate: true (transform.truncateLabels). A value there
// used to be accepted and did nothing: the series did not get the constant,
// and nothing was said. A constant for every series belongs in
// transform.labels. where names the rule.
func checkPythonRuleLabels(x *model.Collector, r *model.MetricRule, where string) error {
	if x.Transform.Type != "python" {
		return nil
	}
	for _, label := range r.Labels {
		if label.Value != "" {
			return fmt.Errorf("%s label %q sets value, which a python rule's label does not take: the script sets the labels of its series itself, with metric(..., labels={...}), and a rule's label only names one of them to cut with truncate: true; for a constant on every series of the collector, set transform.labels", where, label.Name)
		}
	}
	return nil
}

// checkPythonRule refuses settings on a python collector's rule that such a
// rule does not take. The script makes the series, gives each its type and
// help text, and fails the scrape itself; a rule makes no series. A rule
// names one of the script's series. Its name is that series' name: a debug
// probe's report lists the rule by it when the script made no such series
// (writeTransform in the exporter), and its labels are found by it. Each of
// its labels names a label of that series to cut with truncate: true
// (transform.truncateLabels). Everything else a rule can set was accepted
// there and did nothing, with nothing said:
//
//   - type and description, which the script gives: a rule saying counter
//     left the series the gauge the script made;
//   - required and error_mode, which are about a value the rule fails to
//     read: {name: up, error_mode: fail} did not fail a scrape whose script
//     made no up;
//   - a rule without a name, which names no series, so its labels cut
//     nothing whatever truncate said;
//   - a label without truncate: true, which cuts nothing: its expression,
//     which the label check requires, is not read, so an author who wrote one
//     for a label of the series got no such label.
//
// Each is refused with a note on where the script sets it instead. All of a
// rule's problems are reported together, the rule named by where (by its
// place among the collector's rules when the name is what it lacks).
// wroteType and wroteErrorMode say the rule wrote those keys, which their
// defaults have since filled in. A text key written "" is the key left out,
// here as everywhere. required counts as written when it is present, true or
// false, since the rule tells it apart from the key left out.
//
// It runs last, after every earlier check, so a rule those checks refuse
// keeps the message it had. The one thing left that a python rule may set
// and nothing reads is its expression, as the documentation says.
func checkPythonRule(x *model.Collector, r *model.MetricRule, where string, wroteType, wroteErrorMode bool) error {
	if x.Transform.Type != "python" {
		return nil
	}
	var errs []error
	if r.Name == "" {
		errs = append(errs, fmt.Errorf("%s has no name, which a python rule needs: the rule makes no series and only names one of the script's, whose labels it cuts with truncate: true and which a debug probe's report lists when the script made none; write the name the script gives the series, as in metric(\"up\", ...), or take the rule out", where))
	}
	if wroteType {
		errs = append(errs, fmt.Errorf("%s sets type, which a python rule does not take: the script gives each of its series its type, with metric(..., type=\"counter\"), and a series is a gauge when it gives none; say the type in the script and leave type out of the rule", where))
	}
	if r.Description != "" {
		errs = append(errs, fmt.Errorf("%s sets description, which a python rule does not take: the script gives each of its series its help text, with metric(..., help=\"...\"), and a series has none when it gives none; say the help in the script and leave description out of the rule", where))
	}
	if r.Required != nil {
		errs = append(errs, fmt.Errorf("%s sets required, which a python rule does not take: the rule makes no series, so it has no value to miss; a script that cannot do without something fails the scrape itself, with fail(\"...\"), so say it in the script and leave required out of the rule", where))
	}
	if wroteErrorMode {
		errs = append(errs, fmt.Errorf("%s sets error_mode, which a python rule does not take: the rule makes no series, so it has no failure to handle; a script fails the scrape itself, with fail(\"...\"), and error_handling.on_transform_error says what the collector does then, so leave error_mode out of the rule", where))
	}
	for _, label := range r.Labels {
		if !label.Truncate {
			errs = append(errs, fmt.Errorf("%s label %q does not set truncate: true, which is all a python rule's label does: it names a label of the script's series to cut to limits.max_label_value_length, and its expression is not read; the script sets the labels of its series itself, with metric(..., labels={...}), so set truncate: true on the label or take it out", where, label.Name))
		}
	}
	return model.JoinProblems(errs...)
}
