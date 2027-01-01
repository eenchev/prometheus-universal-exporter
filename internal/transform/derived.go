package transform

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A collector's derived list computes series from the series its own rules
// made, so that every transform can export values that only arithmetic
// over its values gives, such as a cache's hit ratio from its hits and misses:
//
//	derived:
//	  - name: memcached_gets_total
//	    hidden: true
//	    sum: [memcached_get_hits_total, memcached_get_misses_total]
//	  - name: memcached_get_hit_ratio
//	    ratio: [memcached_get_hits_total, memcached_gets_total]
//
// Derivation reads the series as the transform made them. That is after
// the rules' value maps and scale, the label value maps and truncation. It
// is before transform.labels, remove_labels, rename_labels, metrics_prefix
// and name escaping, which then apply to derived series like any other
// (Transform). So an operand is written like the rule's name, without the
// prefix, and a label in by is named like the rule's label, before any
// rename. A derived series gets the collector-wide labels without carrying
// them through the arithmetic.
//
// An entry sets one operation:
//
//   - sum of two or more families adds up their series, matched by label
//     sets. With by, and exactly one family, it adds up that family's
//     series into one per set of values of the labels by keeps, or into a
//     single series when by is [].
//   - difference [a, b] is a - b, and ratio [a, b] is a / b, with the
//     series of the two matched by label sets.
//
// An operand is one number a series. Of a histogram or a summary x, x_sum and
// x_count are such numbers, read as the series of those names that x is
// written as, so an average is ratio: [x_sum, x_count]. x itself has no one
// value, with one exception: sum with by adds up the series of a histogram x
// into one histogram per set of values of the labels (derivedhistogram.go).
//
// Matching is PromQL's one-to-one matching without on or ignoring. Series
// of the operands match when their labels are equal, names and values; a
// label with an empty value counts as no label. No derived series is made
// for a series with no partner in every other operand, or for a label set
// that two series of one operand share, since it has no single partner. A
// result that is NaN or infinite, including a ratio over 0, makes no
// series either. No number is better than one no query can use. The
// target answered every value it was asked for, so this is not a failure.
//
// Entries are computed in order, and an entry may read an earlier one,
// hidden or not. A hidden entry is computed for later entries to read and
// is not exported. That is what a hit ratio of hits / (hits + misses)
// needs without exporting the sum.
//
// Exported derived series count against limits.max_metrics like every
// series, and a scrape that makes more fails as when its rules make more.
// A derived series has no timestamp, whatever its operands had, and no
// created timestamp.

// derivedOperation names the operation of an entry, as it is written.
func derivedOperation(d *model.DerivedRule) (op string, operands []string) {
	switch {
	case d.Sum != nil:
		return "sum", d.Sum
	case d.Difference != nil:
		return "difference", d.Difference
	case d.Ratio != nil:
		return "ratio", d.Ratio
	}
	return "", nil
}

// DerivedWhere is how a message names the derived entry at index of a
// collector's derived list: by its name, or by its place, counted from 1,
// when it has none.
func DerivedWhere(x *model.Collector, index int) string {
	if name := x.Derived[index].Name; strings.TrimSpace(name) != "" {
		return fmt.Sprintf("collector %q derived %q", x.Name, name)
	}
	return fmt.Sprintf("collector %q derived entry %d", x.Name, index+1)
}

// DescribeDerived says what a derived entry computes, as a debug probe's
// report shows it: "ratio of a, b", "sum of a by (queue)".
func DescribeDerived(d *model.DerivedRule) string {
	op, operands := derivedOperation(d)
	text := op + " of " + strings.Join(operands, ", ")
	if d.By != nil {
		text += " by (" + strings.Join(*d.By, ", ") + ")"
	}
	return text
}

// CheckDerived refuses a derived list that could not be computed, or whose
// series every scrape would refuse. It gives an entry without a type the
// type gauge. It runs after the rules are checked and their types filled
// in.
//
// An operand is the name of a rule or of an earlier entry. The series of a
// python script and of a prometheus pass-through are named by the target
// and the script at run time. So for such a collector, an operand no rule
// names is accepted and read from the series of that name each scrape
// makes. An operand a rule names is checked like any other. A histogram or
// a summary is an operand only by its _sum or its _count, and a histogram
// also where by adds it up. Such a family that only a scrape reveals, and
// the entry cannot read, makes no series, and is reported as a failure of
// the entry, under error_mode log (deriveSeries).
//
// A sum with by has the type of what it adds up: histogram of a histogram.
// Where only a scrape shows that, an entry without a type keeps none, and
// deriveEntry settles it.
func CheckDerived(x *model.Collector) error {
	if len(x.Derived) == 0 {
		return nil
	}
	ruleTypes := map[string]model.MetricType{}
	for i := range x.Metrics {
		r := &x.Metrics[i]
		if r.Name == "" {
			continue
		}
		t := r.Type
		if r.Histogram != nil {
			t = model.HistogramMetricType
		}
		if _, seen := ruleTypes[r.Name]; !seen || t == model.HistogramMetricType || t == model.SummaryMetricType {
			ruleTypes[r.Name] = t
		}
	}
	runTimeNames := x.Transform.Type == "python" || x.Transform.Type == "prometheus"
	earlier := map[string]int{}
	read := map[string]bool{}
	var errs []error
	for i := range x.Derived {
		d := &x.Derived[i]
		_, operands := derivedOperation(d)
		if d.Type == "" {
			d.Type = model.GaugeMetricType
			if d.By != nil && len(d.Sum) == 1 {
				switch kind := derivedOperandType(x, d.Sum[0], ruleTypes, earlier); {
				case kind == model.HistogramMetricType:
					d.Type = kind
				case kind == "" && runTimeNames:
					d.Type = ""
				}
			}
		}
		err := checkDerivedEntry(x, i, ruleTypes, earlier, runTimeNames)
		errs = append(errs, err)
		for _, name := range operands {
			read[name] = true
			if of, ok := derivedHistogramOf(x.Derived[:i], name); ok {
				read[x.Derived[of].Name] = true
			}
		}
		if _, twice := earlier[d.Name]; !twice && d.Name != "" {
			earlier[d.Name] = i
		}
	}
	for i := range x.Derived {
		if d := &x.Derived[i]; d.Hidden && d.Name != "" && !read[d.Name] {
			errs = append(errs, fmt.Errorf("%s is hidden, and no later entry reads it, so it is computed for nothing; read it in a later entry, or take hidden out to export it", DerivedWhere(x, i)))
		}
	}
	return model.JoinProblems(errs...)
}

// checkDerivedEntry is CheckDerived of the entry at index, given the types
// of the rules' names and the entries before it.
func checkDerivedEntry(x *model.Collector, index int, ruleTypes map[string]model.MetricType, earlier map[string]int, runTimeNames bool) error {
	d, where := &x.Derived[index], DerivedWhere(x, index)
	if strings.TrimSpace(d.Name) == "" {
		return fmt.Errorf("%s has no name", where)
	}
	if err := checkMetricName(x, d.Name); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	if limit := x.Limits.MaxMetricNameLength; limit > 0 {
		if exported := ExportedMetricName(x, d.Name); len(exported) > limit {
			return fmt.Errorf("%s is exported as %q, %d bytes, longer than limits.max_metric_name_length %d, so every series of it would fail validation; shorten the name or raise the limit", where, exported, len(exported), limit)
		}
	}
	if _, clash := ruleTypes[d.Name]; clash {
		return fmt.Errorf("%s has the name of a rule of the collector; a derived family is a family of its own, so give it a name no rule has", where)
	}
	for name, t := range ruleTypes {
		for _, suffix := range model.SeriesSuffixes(t) {
			if d.Name == name+suffix {
				return fmt.Errorf("%s clashes with the %s %q, which is written as series of that name; give it another name", where, t, name)
			}
		}
	}
	if first, twice := earlier[d.Name]; twice {
		return fmt.Errorf("%s is the name of derived entry %d too; give each entry a name of its own", where, first+1)
	}
	if d.Type != "" && !slices.Contains(model.DerivedMetricTypes, string(d.Type)) {
		return fmt.Errorf("%s has type %q; use %s", where, d.Type, model.Choices(model.DerivedMetricTypes))
	}
	if d.Type == model.HistogramMetricType && d.By == nil {
		return fmt.Errorf("%s has type %q, which only a sum with by of one histogram has; any other derived series is one number, so use gauge, counter or untyped", where, d.Type)
	}
	if err := checkDerivedHistogramNames(x, index, ruleTypes); err != nil {
		return err
	}
	if limit := x.Limits.MaxHelpLength; limit > 0 && len(d.Description) > limit {
		return fmt.Errorf("%s description is %d bytes, longer than limits.max_help_length %d, so every series would fail validation; shorten it or raise the limit", where, len(d.Description), limit)
	}
	var written []string
	for _, op := range []struct {
		key string
		set bool
	}{{"sum", d.Sum != nil}, {"difference", d.Difference != nil}, {"ratio", d.Ratio != nil}} {
		if op.set {
			written = append(written, op.key)
		}
	}
	switch len(written) {
	case 0:
		return fmt.Errorf("%s has no operation; set one of sum, difference and ratio to the names of the families it reads", where)
	case 1:
	default:
		return fmt.Errorf("%s sets %s; an entry computes one of them, so make one entry for each", where, strings.Join(written, " and "))
	}
	op, operands := derivedOperation(d)
	switch {
	case d.By != nil && op != "sum":
		return fmt.Errorf("%s sets by, which only sum takes, to add up the series of one family; take by out", where)
	case d.By != nil && len(operands) != 1:
		return fmt.Errorf("%s sets by, so its sum adds up the series of one family, and it reads %d; list one family under sum, or take by out to add up the series of several, matched by their labels", where, len(operands))
	case d.By == nil && op == "sum" && len(operands) < 2:
		return fmt.Errorf("%s sum reads %d families; list two or more to add up their series, matched by their labels, or set by to add up the series of one, as in by: [queue], or by: [] for one series of them all", where, len(operands))
	case op != "sum" && len(operands) != 2:
		return fmt.Errorf("%s %s reads %d families, and takes two, [a, b]: %s", where, op, len(operands), map[string]string{"difference": "a - b", "ratio": "a / b"}[op])
	}
	if d.By != nil {
		if err := checkDerivedBy(x, where, *d.By); err != nil {
			return err
		}
	}
	for _, operand := range operands {
		if strings.TrimSpace(operand) == "" {
			return fmt.Errorf("%s %s has an empty operand; write the name of a rule of the collector, or of an earlier derived entry", where, op)
		}
		if operand == d.Name {
			return fmt.Errorf("%s %s reads itself; an entry reads the collector's rules and the derived entries before it", where, op)
		}
		if err := checkDerivedOperand(x, index, op, operand, ruleTypes, earlier, runTimeNames); err != nil {
			return err
		}
	}
	return nil
}

// checkDerivedHistogramNames refuses the entry at index where it is a
// histogram written as series of a name a rule or an earlier entry has, or
// has the name of such a series of an earlier one.
func checkDerivedHistogramNames(x *model.Collector, index int, ruleTypes map[string]model.MetricType) error {
	d, where := &x.Derived[index], DerivedWhere(x, index)
	for _, e := range x.Derived[:index] {
		for _, pair := range [][2]*model.DerivedRule{{&e, d}, {d, &e}} {
			histogram, other := pair[0], pair[1]
			for _, suffix := range model.SeriesSuffixes(histogram.Type) {
				if histogram.Name != "" && other.Name == histogram.Name+suffix {
					return fmt.Errorf("%s clashes with derived %q: the histogram %q is written as series named %q; give one of them another name", where, e.Name, histogram.Name, other.Name)
				}
			}
		}
	}
	for _, suffix := range model.SeriesSuffixes(d.Type) {
		if _, clash := ruleTypes[d.Name+suffix]; clash {
			return fmt.Errorf("%s is a histogram, which is written as series named %q too, the name of a rule of the collector; give it another name", where, d.Name+suffix)
		}
	}
	return nil
}

// checkDerivedOperand checks that the entry at index can read operand.
func checkDerivedOperand(x *model.Collector, index int, op, operand string, ruleTypes map[string]model.MetricType, earlier map[string]int, runTimeNames bool) error {
	d, where := &x.Derived[index], DerivedWhere(x, index)
	_, isRule := ruleTypes[operand]
	if _, isEntry := earlier[operand]; !isRule && !isEntry {
		if base, suffix, ok := derivedSuffixed(x, operand, ruleTypes, earlier); ok {
			if suffix == "_bucket" {
				return fmt.Errorf("%s %s reads %q, %s", where, op, operand, derivedBucketAdvice(base))
			}
		} else {
			if later := slices.IndexFunc(x.Derived[index+1:], func(e model.DerivedRule) bool {
				if e.Name == operand {
					return true
				}
				histogram := e.Type == model.HistogramMetricType || e.By != nil && len(e.Sum) == 1 && ruleTypes[e.Sum[0]] == model.HistogramMetricType
				return histogram && e.Name != "" && slices.ContainsFunc(model.SeriesSuffixes(model.HistogramMetricType), func(suffix string) bool { return operand == e.Name+suffix })
			}); later >= 0 {
				at := index + later + 1
				if name := x.Derived[at].Name; name != operand {
					return fmt.Errorf("%s %s reads %q, a series of the histogram %q, the derived entry %d, which comes after it; the entries are computed in order, so move %q above it", where, op, operand, name, at+1, name)
				}
				return fmt.Errorf("%s %s reads %q, the derived entry %d, which comes after it; the entries are computed in order, so move %q above it", where, op, operand, at+1, operand)
			}
			if !runTimeNames {
				return fmt.Errorf("%s %s reads %q, which is neither a rule of the collector nor an earlier derived entry; write the name of one, as it is written, without metrics_prefix", where, op, operand)
			}
		}
	}
	kind := derivedOperandType(x, operand, ruleTypes, earlier)
	if problem := derivedTypeProblem(d, operand, kind); problem != "" {
		return fmt.Errorf("%s %s reads %s", where, op, problem)
	}
	if kind == model.HistogramMetricType && slices.Contains(*d.By, "le") {
		return fmt.Errorf("%s by lists le, the label of the buckets of the histogram %q, which are kept as they are; take le out", where, operand)
	}
	return nil
}

// checkDerivedBy checks the labels a derived entry's by lists.
func checkDerivedBy(x *model.Collector, where string, by []string) error {
	for i, label := range by {
		if !TakesLabelNameBeforeRenames(x, label) {
			return fmt.Errorf("%s by has invalid label name %q%s", where, label, EscapingAdvice(label))
		}
		if slices.Contains(by[:i], label) {
			return fmt.Errorf("%s by lists the label %q twice; list each once", where, label)
		}
	}
	return nil
}

// derivedRule is the rule a derived entry's failure is reported under, as
// a rule's is: by the entry's name, under error_mode log.
func derivedRule(d *model.DerivedRule) model.MetricRule {
	return model.MetricRule{Name: d.Name, ErrorMode: model.ErrorModeLog}
}

// ReportedRules are the rules of c whose failures a scrape may report: its
// metric rules, and a rule for each derived entry (derivedRule), so that an
// entry that failed is counted, logged and seen to recover as a rule is.
func ReportedRules(c *model.Collector) []model.MetricRule {
	if len(c.Derived) == 0 {
		return c.Metrics
	}
	rules := slices.Clip(c.Metrics)
	for i := range c.Derived {
		rules = append(rules, derivedRule(&c.Derived[i]))
	}
	return rules
}

// deriveSeries computes the collector's derived entries from the series of
// set, and adds those of the entries not hidden to it.
func deriveSeries(ctx context.Context, set *model.MetricSet, c *model.Collector) error {
	if len(c.Derived) == 0 {
		return nil
	}
	// Only the families the entries read are gathered, each in the order
	// its series came. The same pass looks for the exported entries' names
	// among the series, since a pass-through's target or a python script
	// may make a family with one of them (derivedTaken).
	families := map[string][]model.Metric{}
	taken := map[string]bool{}
	for i := range c.Derived {
		d := &c.Derived[i]
		_, operands := derivedOperation(d)
		for _, name := range operands {
			families[name] = nil
		}
		if !d.Hidden {
			taken[d.Name] = false
			if derivedMayBeHistogram(d) {
				for _, suffix := range model.SeriesSuffixes(model.HistogramMetricType) {
					taken[d.Name+suffix] = false
				}
			}
		}
	}
	for i := range set.Metrics {
		m := &set.Metrics[i]
		if family, wanted := families[m.Name]; wanted {
			families[m.Name] = append(family, *m)
		}
		if seen, exported := taken[m.Name]; exported && !seen {
			taken[m.Name] = true
		}
		// A histogram or summary is written as series named after it, which
		// an operand or an entry's name may be too.
		for _, suffix := range model.SeriesSuffixes(m.Type) {
			if seen, exported := taken[m.Name+suffix]; exported && !seen {
				taken[m.Name+suffix] = true
			}
			if family, wanted := families[m.Name+suffix]; wanted {
				families[m.Name+suffix] = appendSuffixed(family, m, suffix)
			}
		}
	}
	report, _ := ctx.Value(ruleReportKey{}).(*RuleReport)
	// absent are the operands of each entry computed so far that are
	// families of the scrape with no series in it, an entry read counting
	// those of its own.
	absent := map[string][]string{}
	var out []model.Metric
	for i := range c.Derived {
		d := &c.Derived[i]
		absent[d.Name] = derivedAbsent(c, i, families, absent)
		if report != nil && len(absent[d.Name]) > 0 {
			report.addDerivedAbsent(d.Name, absent[d.Name])
		}
		var series []model.Metric
		var err error
		if !d.Hidden && taken[d.Name] {
			err = derivedTaken(d)
		} else {
			series, err = deriveEntry(d, families)
			if !d.Hidden && len(series) > 0 {
				for _, suffix := range model.SeriesSuffixes(series[0].Type) {
					if taken[d.Name+suffix] {
						series, err = nil, derivedSuffixTaken(d, suffix)
						break
					}
				}
			}
		}
		if err != nil {
			// A histogram or summary that only a scrape reveals
			// (CheckDerived), or a name the scrape's series already use
			// (derivedTaken), or histograms of different buckets
			// (addHistogramsUp). The entry continues with the series it
			// could make, as a rule under log does, and is reported. Only a done context
			// stops it, as it stops every rule (handleMetricError).
			rule := derivedRule(d)
			if !handleMetricError(ctx, c, rule, err) {
				return interruptedAt(ctx, d.Name)
			}
		}
		if _, read := families[d.Name]; read {
			families[d.Name] = series
		}
		if len(series) > 0 {
			for _, suffix := range model.SeriesSuffixes(series[0].Type) {
				if _, read := families[d.Name+suffix]; read {
					var family []model.Metric
					for j := range series {
						family = appendSuffixed(family, &series[j], suffix)
					}
					families[d.Name+suffix] = family
				}
				// A later entry of this name would be one of its series.
				if _, exported := taken[d.Name+suffix]; exported && !d.Hidden {
					taken[d.Name+suffix] = true
				}
			}
		}
		if d.Hidden || len(series) == 0 {
			continue
		}
		if err := takeSeriesOf(ctx, series, 0); err != nil {
			return err
		}
		out = append(out, series...)
		taken[d.Name] = true
	}
	if len(out) > 0 {
		// Clipped, so that a prometheus pass-through's series, the decoded
		// ones themselves (passesThrough), are not written past their end.
		set.Metrics = append(slices.Clip(set.Metrics), out...)
	}
	return nil
}

// derivedTaken is the failure of an entry exported under a name the
// scrape's series already have, or that a histogram or summary of the scrape
// is written under, as foo_count. Only a prometheus pass-through's target or
// a python script can produce that, since CheckDerived refuses a rule's
// name. Its series would join a family the target made, with another type
// and help, and those with the same labels would be duplicates, which fail
// the whole scrape. So the entry makes no series, and the target's family
// is answered as it came.
func derivedTaken(d *model.DerivedRule) error {
	return fmt.Errorf("derived %q is the name of a family the scrape's series have already, so its series would be duplicates of them; give the entry a name the target does not export", d.Name)
}

// derivedAbsent returns the operands of the entry at index that have no
// series in the scrape, given the gathered families. These are each operand
// that is a family of the scrape with no series, plus, from absent, those
// of an earlier entry it reads. An absent operand is not a failure, just as
// a family a target omits while it has nothing to count is not. It is only
// shown in a debug probe's report.
func derivedAbsent(c *model.Collector, index int, families map[string][]model.Metric, absent map[string][]string) []string {
	_, operands := derivedOperation(&c.Derived[index])
	var out []string
	add := func(name string) {
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for _, name := range operands {
		switch {
		case slices.ContainsFunc(c.Derived[:index], func(e model.DerivedRule) bool { return e.Name == name }):
			for _, of := range absent[name] {
				add(of)
			}
		case len(families[name]) == 0:
			if of, ok := derivedHistogramOf(c.Derived[:index], name); ok && len(absent[c.Derived[of].Name]) > 0 {
				for _, of := range absent[c.Derived[of].Name] {
					add(of)
				}
				continue
			}
			add(name)
		}
	}
	return out
}

// deriveEntry computes one entry's series from the families gathered. With
// an error it may still return series: those of a histogram's sum by labels
// that could be made.
func deriveEntry(d *model.DerivedRule, families map[string][]model.Metric) ([]model.Metric, error) {
	op, operands := derivedOperation(d)
	for _, name := range operands {
		for i := range families[name] {
			m := &families[name][i]
			if m.Name != name && m.Type == model.HistogramMetricType {
				return nil, fmt.Errorf("derived %s reads %q, %s", op, name, derivedBucketAdvice(m.Name))
			}
			if problem := derivedTypeProblem(d, name, m.Type); problem != "" {
				return nil, fmt.Errorf("derived %s reads %s", op, problem)
			}
		}
	}
	if d.By != nil {
		if family := families[operands[0]]; len(family) > 0 && family[0].Type == model.HistogramMetricType {
			return addHistogramsUp(d, family)
		}
	}
	typ := d.Type
	if typ == "" {
		typ = model.GaugeMetricType
	}
	derived := func(labels map[string]string, value float64) (model.Metric, bool) {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return model.Metric{}, false
		}
		return model.Metric{Name: d.Name, Help: d.Description, Type: typ, Value: value, Labels: labels}, true
	}
	var out []model.Metric
	if d.By != nil {
		groups := groupsBy{by: *d.By, index: map[string]int{}}
		var sums []float64
		for _, m := range families[operands[0]] {
			at := groups.of(&m)
			if at == len(sums) {
				sums = append(sums, 0)
			}
			sums[at] += m.Value
		}
		for i, sum := range sums {
			if m, ok := derived(groups.labels[i], sum); ok {
				out = append(out, m)
			}
		}
		return out, nil
	}
	// Every operand but the first is looked up by label set; a set two of
	// its series have has no one partner.
	others := make([]map[string]int, len(operands)-1)
	for i, name := range operands[1:] {
		others[i] = map[string]int{}
		for j, m := range families[name] {
			key := labelSetKey(m.Labels)
			if _, twice := others[i][key]; twice {
				others[i][key] = -1
				continue
			}
			others[i][key] = j
		}
	}
	firsts := map[string]int{}
	for _, m := range families[operands[0]] {
		firsts[labelSetKey(m.Labels)]++
	}
	for _, m := range families[operands[0]] {
		key := labelSetKey(m.Labels)
		if firsts[key] > 1 {
			continue
		}
		value, matched := m.Value, true
		for i, name := range operands[1:] {
			j, ok := others[i][key]
			if !ok || j < 0 {
				matched = false
				break
			}
			partner := families[name][j].Value
			switch op {
			case "sum":
				value += partner
			case "difference":
				value -= partner
			case "ratio":
				value /= partner
			}
		}
		if !matched {
			continue
		}
		if s, ok := derived(nonEmptyLabels(m.Labels), value); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// groupsBy are the sets of values of the labels by keeps, each with a place
// in the order of its first series.
type groupsBy struct {
	by     []string
	index  map[string]int
	labels []map[string]string
}

// of is the place of the group of m.
func (g *groupsBy) of(m *model.Metric) int {
	kept := map[string]string{}
	for _, name := range g.by {
		if value := m.Labels[name]; value != "" {
			kept[name] = value
		}
	}
	key := labelSetKey(kept)
	at, seen := g.index[key]
	if !seen {
		at = len(g.labels)
		g.index[key] = at
		g.labels = append(g.labels, kept)
	}
	return at
}

// labelSetKey is a key of a label set that two sets share when they have
// the same labels of values that are not empty, which is when they are one
// series to Prometheus.
func labelSetKey(labels map[string]string) string {
	names := make([]string, 0, len(labels))
	for name, value := range labels {
		if value != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var b strings.Builder
	for _, name := range names {
		// Each part after its length, so that no name or value can end
		// where another part would begin.
		fmt.Fprintf(&b, "%d:%s%d:%s", len(name), name, len(labels[name]), labels[name])
	}
	return b.String()
}

// nonEmptyLabels is a copy of labels without those of empty values, so a
// derived series never shares a label map with the series it was made of.
func nonEmptyLabels(labels map[string]string) map[string]string {
	out := make(map[string]string, len(labels))
	for name, value := range labels {
		if value != "" {
			out[name] = value
		}
	}
	return out
}
