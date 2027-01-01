package transform

// The metric lint gives advice about the series a collector makes: names
// that break Prometheus's naming conventions (their units in
// lintunits.go), metrics without a help text, labels that Prometheus sets
// itself or whose values look unbounded, times that are not in seconds, and
// one metric name made in two ways by two collectors.
// --dry-run reports what the configuration alone shows (LintConfiguration),
// and the debug report adds what one run's series show (LintRun). Advice
// never fails anything: a dry run's exit status and a probe's answer are
// the same with or without it.
//
// Each rule has an id (model.LintRules), shown with its findings, and a
// collector's lint.ignore silences the rules it lists for that collector.

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// LintFinding is one piece of advice: the collector it is about, the rule that
// gave it, the metric and what is wrong with it and what to do instead.
type LintFinding struct {
	Collector string `json:"collector"`
	Rule      string `json:"rule"`
	Metric    string `json:"metric"`
	Message   string `json:"message"`
}

// String is the finding on one line, as a log or a report shows it.
func (f LintFinding) String() string {
	return fmt.Sprintf("[%s] metric %q: %s", f.Rule, f.Metric, f.Message)
}

// MaxLintLabelValues is how many distinct values one label of one metric may
// have in one run before unbounded-label calls it unbounded. A label with a
// value per host, pod or status code stays well under it; one with a value
// per request, user or session does not.
const MaxLintLabelValues = 100

// LintConfiguration is the advice from the configuration alone, for every
// collector in order: the name rules on the names its rules and derived
// entries make, and names another collector makes differently. The series
// a run makes are unknown here, so unbounded-label gives no advice.
func LintConfiguration(conf *model.Config) []LintFinding {
	families, index := lintIndexOf(conf)
	var out []LintFinding
	for i := range conf.Collectors {
		out = append(out, lintCollector(&conf.Collectors[i], families[i], conf, index)...)
	}
	return out
}

// LintCollector is the configuration's advice about c: the name rules on
// the names its rules and derived entries make, and names that another
// collector of conf, or one named like c, makes differently. c need not be
// in conf: a collector written on the Collectors page is compared with those in
// force.
func LintCollector(c *model.Collector, conf *model.Config) []LintFinding {
	var index map[string][]*lintVariant
	if conf != nil {
		_, index = lintIndexOf(conf)
	}
	return lintCollector(c, lintStaticFamilies(c), conf, index)
}

// lintCollector is LintCollector's advice on c, whose names are mine, with
// the names of conf's collectors indexed in index, nil where conf is.
func lintCollector(c *model.Collector, mine []*lintFamily, conf *model.Config, index map[string][]*lintVariant) []LintFinding {
	var out []LintFinding
	for _, f := range mine {
		out = append(out, lintNameFindings(c, f)...)
		if f.source != lintFromPrometheus && f.help == "" {
			out = append(out, lintMissingHelp(c, f.name))
		}
		out = append(out, lintTargetLabels(c, f.name, f.written)...)
	}
	if conf != nil {
		out = append(out, lintClashes(c, mine, conf, index)...)
	}
	return lintSilenced(c, out)
}

// lintVariant is one way a configuration's collectors make a metric name:
// a type, a help and label names, and the collectors, by their indexes in
// order, that make the name so.
type lintVariant struct {
	family     *lintFamily
	collectors []int
}

// lintIndexOf returns the names each collector of conf makes, by collector
// index, and the ways each name is made, by its first collector. They are
// computed once per configuration. Computing every other collector's names
// for each collector made linting thousands of collectors take minutes, and
// collectors that make a name alike, as copies of one collector do, are
// compared as one.
func lintIndexOf(conf *model.Config) ([][]*lintFamily, map[string][]*lintVariant) {
	families := make([][]*lintFamily, len(conf.Collectors))
	index := map[string][]*lintVariant{}
	variants := map[string]*lintVariant{}
	for i := range conf.Collectors {
		families[i] = lintStaticFamilies(&conf.Collectors[i])
		for _, f := range families[i] {
			key := fmt.Sprintf("%q %q %q %t %q", f.name, f.typ, f.help, f.labels == nil, model.SortedKeys(f.labels))
			v := variants[key]
			if v == nil {
				v = &lintVariant{family: f}
				variants[key] = v
				index[f.name] = append(index[f.name], v)
			}
			v.collectors = append(v.collectors, i)
		}
	}
	return families, index
}

// LintRun is the advice of a debug run of c: LintCollector's advice, the
// name rules on the metrics the run made (including those of a python
// script or a prometheus transform's pass-through), and what only the
// series show: unbounded-label, timestamp-value, and the labels and help of
// series whose rules do not name them. A finding about a name that both
// give is shown once.
func LintRun(c *model.Collector, conf *model.Config, set *model.MetricSet) []LintFinding {
	out := LintCollector(c, conf)
	if set == nil {
		return out
	}
	seen := map[LintFinding]bool{}
	// What the configuration says of a name, it says knowing its rule, so
	// the same rule says nothing more of the name for the run.
	type named struct{ rule, metric string }
	configured := map[named]bool{}
	for _, f := range out {
		seen[f] = true
		configured[named{f.Rule, f.Metric}] = true
	}
	static := map[string]*lintFamily{}
	for _, f := range lintStaticFamilies(c) {
		static[f.name] = f
	}
	var found []LintFinding
	for _, f := range lintRunFamilies(c, set) {
		if known := static[f.name]; known != nil {
			f.source, f.scaled, f.unixTime = known.source, known.scaled, known.unixTime
		}
		for _, finding := range lintNameFindings(c, f) {
			if !configured[named{finding.Rule, finding.Metric}] {
				found = append(found, finding)
			}
		}
		// The help of a prometheus transform's series is the target's.
		if f.source == lintFromPython && f.help == "" {
			found = append(found, lintMissingHelp(c, f.name))
		}
		found = append(found, lintTargetLabels(c, f.name, f.written)...)
	}
	found = append(found, lintTimestampValues(c, set)...)
	found = append(found, lintUnboundedLabels(c, set)...)
	for _, f := range lintSilenced(c, found) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

func lintSilenced(c *model.Collector, findings []LintFinding) []LintFinding {
	if len(c.Lint.Ignore) == 0 {
		return findings
	}
	return slices.DeleteFunc(findings, func(f LintFinding) bool { return slices.Contains(c.Lint.Ignore, f.Rule) })
}

// lintFamily is a metric name a collector's rules make, as statically
// known:
//   - its type, "" where the series keep their own;
//   - its help, "" where none is written;
//   - its label names, nil where the series keep their own labels that
//     cannot be known (a prometheus transform, a labels_from, a derived
//     entry's element-wise operation);
//   - written, the label names its rules are known to give, also where
//     labels is nil;
//   - source, what makes its value, which says how to convert it;
//   - scaled, whether a rule of it has a scale already;
//   - unixTime, whether its rules read a time (time_format), whose value is
//     then a Unix time in seconds, whatever the name says.
type lintFamily struct {
	name     string
	typ      model.MetricType
	help     string
	labels   map[string]bool
	written  map[string]bool
	source   lintSource
	scaled   bool
	unixTime bool
}

// lintSource is what makes a family's values.
type lintSource int

const (
	lintFromRule       lintSource = iota // a rule that reads the answer
	lintFromPrometheus                   // the target's own series
	lintFromPython                       // the python script
	lintFromDerived                      // a derived sum or difference
	lintFromRatio                        // a derived ratio, from 0 to 1
)

// lintStaticFamilies returns the metric names c's rules make, as exported,
// in the order of their first rule, followed by those of its non-hidden
// derived entries (lintDerivedFamilies). A python transform's rules make no
// series, and a prometheus rule without a name keeps the names of the
// series it passes on. So neither has a name known before a run.
func lintStaticFamilies(c *model.Collector) []*lintFamily {
	if c.Transform.Type == "python" {
		return lintDerivedFamilies(c, nil)
	}
	var out []*lintFamily
	byName := map[string]*lintFamily{}
	prometheus := c.Transform.Type == "prometheus"
	for i := range c.Metrics {
		rule := &c.Metrics[i]
		if rule.Name == "" {
			continue
		}
		name := ExportedMetricName(c, rule.Name)
		f := byName[name]
		if f == nil {
			f = &lintFamily{name: name, written: lintCollectorLabels(c), unixTime: true}
			if prometheus {
				f.source = lintFromPrometheus
			} else {
				f.labels = lintCollectorLabels(c)
			}
			byName[name] = f
			out = append(out, f)
		}
		if f.typ == "" {
			f.typ = rule.Type
		}
		if f.help == "" {
			f.help = rule.Description
		}
		f.scaled = f.scaled || rule.Scale != nil
		f.unixTime = f.unixTime && rule.TimeFormat != "" && rule.Scale == nil
		if rule.LabelsFrom != "" {
			f.labels = nil
		}
		for _, label := range rule.Labels {
			f.written[label.Name] = true
			if f.labels != nil {
				f.labels[label.Name] = true
			}
		}
	}
	for _, f := range out {
		f.written = lintExportedLabels(c, f.written)
		if f.labels != nil {
			f.labels = lintExportedLabels(c, f.labels)
		}
	}
	return lintDerivedFamilies(c, out)
}

// lintDerivedFamilies returns out followed by the names c's derived entries
// make, as exported, in order, each with the type and help it is written
// with. A hidden entry is not exported and adds nothing. A derived name is
// its own family (CheckDerived), so none is in out. Its labels are known
// only for a sum by labels: transform.labels and the labels of by, after
// the renames and removals. The series of an element-wise operation have
// the labels of its operands' series, which a prometheus pass-through or a
// python script names, so its labels are not compared.
func lintDerivedFamilies(c *model.Collector, out []*lintFamily) []*lintFamily {
	for i := range c.Derived {
		d := &c.Derived[i]
		if d.Hidden || d.Name == "" {
			continue
		}
		f := &lintFamily{name: ExportedMetricName(c, d.Name), typ: d.Type, help: d.Description, source: lintFromDerived}
		if len(d.Ratio) > 0 && !lintIsAverage(d.Ratio) {
			f.source = lintFromRatio
		}
		if f.typ == "" && d.By == nil {
			// The type CheckDerived gives an entry without one. It leaves
			// a sum with by without one when only a scrape shows it.
			f.typ = model.GaugeMetricType
		}
		if d.By != nil {
			labels := lintCollectorLabels(c)
			for _, label := range *d.By {
				labels[label] = true
			}
			f.labels = lintExportedLabels(c, labels)
			f.written = f.labels
		}
		out = append(out, f)
	}
	return out
}

// lintIsAverage reports whether a ratio is of a histogram's or summary's sum
// and count, which is an average in the unit of the values, not a share.
func lintIsAverage(ratio []string) bool {
	base, ok := strings.CutSuffix(ratio[0], "_sum")
	return ok && len(ratio) == 2 && ratio[1] == base+"_count"
}

// lintCollectorLabels are the label names transform.labels gives every
// series. One written "" is given to none (applyCollectorLabels).
func lintCollectorLabels(c *model.Collector) map[string]bool {
	out := map[string]bool{}
	for name, value := range c.Transform.Labels {
		if value != "" {
			out[name] = true
		}
	}
	return out
}

// lintExportedLabels are names as transform.remove_labels and
// transform.rename_labels leave them, in the order and all at once as
// applyCollectorLabels applies them: a removed label is not renamed, and
// with a to b and b to c, a series with both has b and c.
func lintExportedLabels(c *model.Collector, names map[string]bool) map[string]bool {
	kept := maps.Clone(names)
	for _, name := range c.Transform.RemoveLabels {
		delete(kept, name)
	}
	out := maps.Clone(kept)
	for from := range c.Transform.RenameLabels {
		delete(out, from)
	}
	for from, to := range c.Transform.RenameLabels {
		if kept[from] {
			out[to] = true
		}
	}
	return out
}

// lintNameFindings are the advice of the rules on the name of f, whose type
// is "" where it is not known.
func lintNameFindings(c *model.Collector, f *lintFamily) []LintFinding {
	var out []LintFinding
	name := f.name
	add := func(rule, format string, args ...any) {
		out = append(out, LintFinding{Collector: c.Name, Rule: rule, Metric: name, Message: fmt.Sprintf(format, args...)})
	}
	unit, better := lintUnitAdvice(f)
	switch {
	case f.typ == model.CounterMetricType && !strings.HasSuffix(name, "_total"):
		if better == "" {
			better = lintCounterName(name)
		}
		add(model.LintCounterTotal, "a counter whose name does not end in _total is written as %s in the Prometheus text format and as %s_total in OpenMetrics, so its name depends on the format a scraper asks for; name it %s", name, name, better)
	case f.typ == model.GaugeMetricType && strings.HasSuffix(name, "_total"):
		add(model.LintCounterTotal, "a gauge whose name ends in _total reads as a counter, and rate() and increase() over it give nonsense where it goes down; drop the suffix, or make it a counter if it only goes up")
	}
	if unit != "" {
		add(model.LintUnitSuffix, "%s", unit)
	}
	if f.typ == model.GaugeMetricType {
		for _, suffix := range reservedSuffixes {
			if stem, ok := strings.CutSuffix(name, suffix); ok && stem != "" {
				add(model.LintReservedSuffix, "the suffix %s is that of a series of a histogram, a summary or a counter, so a gauge named so reads as a part of a metric %s and collides with one of that name; name it without the suffix, such as %s", suffix, stem, stem)
			}
		}
	}
	// The names of a prometheus transform's series are the target's, which
	// chose their style, and a name written U__ is a UTF-8 name escaped.
	if f.source != lintFromPrometheus && !strings.HasPrefix(name, "U__") {
		for _, message := range lintStyleAdvice(name, f.typ) {
			add(model.LintNameStyle, "%s", message)
		}
	}
	return out
}

// reservedSuffixes are what the text formats add to the name of a histogram,
// a summary or a counter for the series it is written as.
var reservedSuffixes = []string{"_bucket", "_count", "_sum", "_created"}

// lintCounterName is name as a counter's: ending in _total, in place of a
// word that says the same, a last count or totals, or a total elsewhere.
func lintCounterName(name string) string {
	words := lintWords(name)
	for i, w := range words {
		last := i == len(words)-1
		if len(words) > 1 && (w.text == "total" || last && (w.text == "count" || w.text == "totals")) {
			name = lintWithoutWord(name, w)
			break
		}
	}
	return name + "_total"
}

// lintStyleAdvice is name-style's advice on name: capital letters, a colon,
// and the metric's type as its last word.
func lintStyleAdvice(name string, typ model.MetricType) []string {
	var out []string
	if strings.ContainsFunc(name, unicode.IsUpper) {
		out = append(out, "the name has capital letters; Prometheus names are written in snake_case, lower-case words between underscores")
	}
	if strings.Contains(name, ":") {
		out = append(out, "the name has a colon, which Prometheus names keep for the series of recording rules; write an underscore")
	}
	if words := lintWords(name); len(words) > 1 && typ != "" && words[len(words)-1].text == string(typ) {
		out = append(out, fmt.Sprintf("the name ends in the metric's type, %s, which its TYPE line says already and which a change of type makes wrong; leave it out", typ))
	}
	return out
}

// lintMissingHelp is missing-help's advice on the metric name of c.
func lintMissingHelp(c *model.Collector, name string) LintFinding {
	how := "set the rule's description"
	switch {
	case slices.ContainsFunc(c.Derived, func(d model.DerivedRule) bool { return ExportedMetricName(c, d.Name) == name }):
		how = "set the derived entry's description"
	case c.Transform.Type == "python":
		how = "give it a help in the script"
	}
	return LintFinding{Collector: c.Name, Rule: model.LintMissingHelp, Metric: name, Message: "the metric has no help text, so whoever finds it in Prometheus or Grafana is not told what it measures; " + how}
}

// targetLabels are the labels Prometheus gives every series it scrapes.
var targetLabels = []string{"instance", "job"}

// lintTargetLabels is target-label's advice on the labels of the metric name.
func lintTargetLabels(c *model.Collector, name string, labels map[string]bool) []LintFinding {
	var out []LintFinding
	for _, label := range targetLabels {
		if labels[label] {
			out = append(out, LintFinding{Collector: c.Name, Rule: model.LintTargetLabel, Metric: name, Message: fmt.Sprintf("Prometheus gives every series it scrapes a label %s of its own, so this one is stored as exported_%s, or replaces it where the scrape sets honor_labels: true; give the label another name, or rename it with transform.rename_labels, unless the scrape is meant to honor it", label, label)})
		}
	}
	return out
}

// millisecondsFrom is the least value timestamp-value takes for a time that
// is not in seconds: as seconds it is the year 5138, and as milliseconds
// March 1973.
const millisecondsFrom = 1e11

// lintTimestampValues is timestamp-value's advice on a run's series: each
// metric named as a Unix time in seconds, the first of its values that is
// too large to be one.
func lintTimestampValues(c *model.Collector, set *model.MetricSet) []LintFinding {
	var out []LintFinding
	seen := map[string]bool{}
	for i := range set.Metrics {
		m := &set.Metrics[i]
		if m.Value < millisecondsFrom || math.IsInf(m.Value, 0) || seen[m.Name] || !strings.HasSuffix(m.Name, "_timestamp_seconds") || (m.Type != model.GaugeMetricType && m.Type != model.UntypedMetricType) {
			continue
		}
		seen[m.Name] = true
		unit, scale := "milliseconds", "0.001"
		switch {
		case m.Value >= 1e17:
			unit, scale = "nanoseconds", "0.000000001"
		case m.Value >= 1e14:
			unit, scale = "microseconds", "0.000001"
		}
		out = append(out, LintFinding{Collector: c.Name, Rule: model.LintTimestampValue, Metric: m.Name, Message: fmt.Sprintf("the name says a Unix time in seconds, but the value %s is one in %s; multiply it by %s", strconv.FormatFloat(m.Value, 'f', -1, 64), unit, scale)})
	}
	return out
}

// The shapes of a label value that make unbounded-label call the label
// unbounded: a value that identifies one thing among ever more, or a time.
var (
	uuidValue    = regexp.MustCompile(`^(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	uuidWithin   = regexp.MustCompile(`(?i)(^|[^0-9a-z])[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}([^0-9a-z]|$)`)
	hexValue     = regexp.MustCompile(`^(?i)(0x|sha1:|sha256:|sha512:)?[0-9a-f]{16,}$`)
	emailValue   = regexp.MustCompile(`^[^\s@/:]+@[^\s@/:]+\.[A-Za-z]{2,}$`)
	httpTime     = regexp.MustCompile(`^(Mon|Tue|Wed|Thu|Fri|Sat|Sun), [0-9]{2} (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) [0-9]{4} [0-9]{2}:[0-9]{2}:[0-9]{2} `)
	numericValue = regexp.MustCompile(`^[0-9]{10,}$`)
	timeValue    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}([T ][0-9]{2}:[0-9]{2}(:[0-9]{2}([.,][0-9]+)?)?(Z|z|[+-][0-9]{2}:?[0-9]{2})?)?$`)
)

// lintValueShape says what a label value looks like when it looks unbounded,
// "" otherwise.
func lintValueShape(value string) string {
	switch {
	case uuidValue.MatchString(value):
		return "a UUID"
	case uuidWithin.MatchString(value):
		return "a text with a UUID in it"
	case numericValue.MatchString(value):
		return "a number of 10 or more digits, an id or a Unix time"
	case hexValue.MatchString(value):
		return "a hexadecimal string of 16 or more digits, an id or a hash"
	case emailValue.MatchString(value):
		return "an e-mail address"
	case lintTimeShaped(value):
		return "a date or a time"
	}
	return ""
}

// lintTimeShaped reports whether value is a date or a time.
func lintTimeShaped(value string) bool {
	return timeValue.MatchString(value) || httpTime.MatchString(value)
}

// lintMaxShownValue bounds the label value a finding quotes.
const lintMaxShownValue = 64

// lintUnboundedLabels is unbounded-label's advice on a run's series. It
// reports each label of a metric that has more than MaxLintLabelValues
// distinct values, or else a value shaped like an id or a time, when the
// metric has more than one series in the run.
//
// A value's shape is not held against a metric with one series. One series
// cannot grow its metric's series within a scrape. Such a metric is most
// often an info metric, like build_info{revision="<git sha>"}, whose single
// value changes only when what it describes changes. Nor is the shape of an
// id that all the metric's series share, such as the serial number of the
// device they are read from. A date or a time they share is, since it is
// most often that of the answer, new on every scrape.
func lintUnboundedLabels(c *model.Collector, set *model.MetricSet) []LintFinding {
	type key struct{ metric, label string }
	values := map[key]map[string]bool{}
	shaped, timed := map[key]string{}, map[key]bool{}
	series := map[string]int{}
	var order []key
	for _, m := range set.Metrics {
		series[m.Name]++
		for _, label := range model.SortedKeys(m.Labels) {
			k := key{m.Name, label}
			if values[k] == nil {
				values[k] = map[string]bool{}
				order = append(order, k)
			}
			value := m.Labels[label]
			values[k][value] = true
			if _, ok := shaped[k]; !ok {
				if shape := lintValueShape(value); shape != "" {
					timed[k] = lintTimeShaped(value)
					shaped[k] = fmt.Sprintf("%q is %s", lintShownValue(value), shape)
				}
			}
		}
	}
	var out []LintFinding
	for _, k := range order {
		var message string
		switch n := len(values[k]); {
		case n > MaxLintLabelValues:
			message = fmt.Sprintf("the label %s has %d distinct values in this run, more than %d", k.label, n, MaxLintLabelValues)
		case shaped[k] != "" && series[k.metric] > 1 && (n > 1 || timed[k]):
			message = fmt.Sprintf("the label %s has a value shaped as an id or a time: %s", k.label, shaped[k])
		default:
			continue
		}
		message += "; each value is a series of its own, which Prometheus keeps for as long as it keeps the metric, so a label whose values keep changing grows its series without bound: drop the label or map its values to a few (value_map)"
		out = append(out, LintFinding{Collector: c.Name, Rule: model.LintUnboundedLabel, Metric: k.metric, Message: message})
	}
	return out
}

func lintShownValue(value string) string {
	if len(value) <= lintMaxShownValue {
		return value
	}
	cut := lintMaxShownValue
	for cut > 0 && !lintUTF8Start(value[cut]) {
		cut--
	}
	return value[:cut] + "..."
}

func lintUTF8Start(b byte) bool { return b&0xC0 != 0x80 }

// lintClashes is name-clash's advice on c: each metric name c's rules make
// that a rule of another collector of conf makes with a different type,
// help text or label names. What one side does not know is not compared:
//   - a type a prometheus rule leaves to the series;
//   - a help a rule does not write;
//   - the labels of a prometheus transform's series, of a rule with
//     labels_from and of a derived entry's element-wise operation;
//   - the names a python script or an unnamed prometheus rule makes.
//
// The other collectors that make the name in one and the same way are one
// finding, which names the first of them (lintMaxShownCollectors).
func lintClashes(c *model.Collector, mine []*lintFamily, conf *model.Config, index map[string][]*lintVariant) []LintFinding {
	type clash struct {
		collector int
		finding   LintFinding
	}
	var clashes []clash
	for _, f := range mine {
		for _, variant := range index[f.name] {
			g := variant.family
			var differences []string
			if f.typ != "" && g.typ != "" && f.typ != g.typ {
				differences = append(differences, fmt.Sprintf("as a %s, where this collector makes a %s", g.typ, f.typ))
			}
			if f.help != "" && g.help != "" && f.help != g.help {
				differences = append(differences, fmt.Sprintf("with the help %q, where this collector's is %q", g.help, f.help))
			}
			if f.labels != nil && g.labels != nil && !maps.Equal(f.labels, g.labels) {
				differences = append(differences, fmt.Sprintf("with the labels [%s], where this collector's are [%s]", strings.Join(model.SortedKeys(g.labels), " "), strings.Join(model.SortedKeys(f.labels), " ")))
			}
			if len(differences) == 0 {
				continue
			}
			first, who := lintOthers(c, conf, variant.collectors)
			if first < 0 {
				continue
			}
			clashes = append(clashes, clash{first, LintFinding{Collector: c.Name, Rule: model.LintNameClash, Metric: f.name, Message: fmt.Sprintf("%s it too, %s; Prometheus keeps one type and one help for a name, and a query over the series of both mixes them, so give them the same type, help and labels, or different names", who, strings.Join(differences, ", "))}})
		}
	}
	// The findings are by the other collector, in conf's order, and then by
	// c's names, in their order.
	slices.SortStableFunc(clashes, func(a, b clash) int { return a.collector - b.collector })
	out := make([]LintFinding, len(clashes))
	for i, k := range clashes {
		out[i] = k.finding
	}
	return out
}

// lintMaxShownCollectors is how many collectors a name-clash finding names.
const lintMaxShownCollectors = 3

// lintOthers is the first of the collectors, by their indexes in conf, that
// is not named as c is, -1 for none, and those collectors as the subject of
// a finding: `collector "b" makes`, or `collectors "b", "d" and 7 more make`.
func lintOthers(c *model.Collector, conf *model.Config, collectors []int) (int, string) {
	first, count := -1, 0
	var names []string
	for _, i := range collectors {
		other := conf.Collectors[i].Name
		if other == c.Name {
			continue
		}
		if first < 0 {
			first = i
		}
		if count++; count <= lintMaxShownCollectors {
			names = append(names, strconv.Quote(other))
		}
	}
	switch {
	case count <= 1:
		return first, "collector " + strings.Join(names, "") + " makes"
	case count <= lintMaxShownCollectors:
		return first, "collectors " + strings.Join(names[:count-1], ", ") + " and " + names[count-1] + " make"
	default:
		return first, fmt.Sprintf("collectors %s and %d more make", strings.Join(names, ", "), count-lintMaxShownCollectors)
	}
}

// lintRunFamilies returns the metric names of set in order of first
// appearance, each with the type and help of its first series, the labels
// any of its series has, and as made by c's transform. They are found in one
// pass over the series. Scanning every series for each name's type made
// linting a run of 50,000 names take seconds.
func lintRunFamilies(c *model.Collector, set *model.MetricSet) []*lintFamily {
	source := lintFromRule
	switch c.Transform.Type {
	case "prometheus":
		source = lintFromPrometheus
	case "python":
		source = lintFromPython
	}
	var out []*lintFamily
	byName := map[string]*lintFamily{}
	for i := range set.Metrics {
		m := &set.Metrics[i]
		f := byName[m.Name]
		if f == nil {
			f = &lintFamily{name: m.Name, typ: m.Type, help: m.Help, written: map[string]bool{}, source: source}
			byName[m.Name] = f
			out = append(out, f)
		}
		for _, label := range targetLabels {
			if _, ok := m.Labels[label]; ok {
				f.written[label] = true
			}
		}
	}
	return out
}

// UnmadeLabelSettings says, each as a sentence about c, which labels
// transform.remove_labels and transform.rename_labels name that no series
// of c can have, so that a misspelt one is not a setting that does nothing.
// It says none where the labels are known only at a scrape: those of a
// python script, a prometheus transform or a labels_from.
func UnmadeLabelSettings(c *model.Collector) []string {
	if c.Transform.Type == "python" || c.Transform.Type == "prometheus" {
		return nil
	}
	made := lintCollectorLabels(c)
	for i := range c.Metrics {
		if c.Metrics[i].LabelsFrom != "" {
			return nil
		}
		for _, label := range c.Metrics[i].Labels {
			made[label.Name] = true
		}
	}
	var out []string
	for _, name := range c.Transform.RemoveLabels {
		if !made[name] {
			out = append(out, fmt.Sprintf("collector %q transform.remove_labels names %q, a label that none of its rules nor transform.labels gives, so it removes nothing; correct the name or leave it out", c.Name, name))
		}
	}
	for _, name := range model.SortedKeys(c.Transform.RenameLabels) {
		switch {
		case !made[name]:
			out = append(out, fmt.Sprintf("collector %q transform.rename_labels names %q, a label that none of its rules nor transform.labels gives, so it renames nothing; correct the name or leave it out", c.Name, name))
		case slices.Contains(c.Transform.RemoveLabels, name):
			out = append(out, fmt.Sprintf("collector %q transform.rename_labels names %q, which transform.remove_labels removes first, so it renames nothing; leave it out of one of the two", c.Name, name))
		}
	}
	return out
}
