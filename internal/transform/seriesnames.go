package transform

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// NameSource is what of a collector's configuration exports a metric name
// (MetricSource).
type NameSource struct {
	// By is the key that names it, such as metrics[2] or derived[0].
	By string
	// Sure says the configuration itself holds the name. Otherwise only a
	// scrape settles whether the collector exports it, and Note says why.
	Sure bool
	Note string
	// Read is, of a prometheus transform that keeps the names it reads, the
	// name the answer would have for it.
	Read string
}

// MetricSource finds what of c exports series named name, a metric's name as
// Prometheus has it: after metrics_prefix and name_escaping, or a
// histogram's or a summary's series, such as name_bucket. ok is false when
// the configuration rules the name out. Nothing is scraped, so for the names
// that a target or a script chooses it says so instead (NameSource.Sure).
func MetricSource(c *model.Collector, name string) (source NameSource, ok bool) {
	if name == "" {
		return NameSource{}, false
	}
	for i := range c.Derived {
		if d := &c.Derived[i]; !d.Hidden && exportedAs(c, d.Name, d.Type, name) {
			return NameSource{By: fmt.Sprintf("derived[%d]", i), Sure: true}, true
		}
	}
	for i := range c.Metrics {
		if rule := &c.Metrics[i]; rule.Name != "" && exportedAs(c, rule.Name, rule.Type, name) {
			return NameSource{By: fmt.Sprintf("metrics[%d]", i), Sure: true}, true
		}
	}
	// What is left is a name the configuration does not hold: one that a
	// target or a script chooses, with the collector's prefix before it.
	read, ok := unprefixed(c, name)
	if !ok {
		return NameSource{}, false
	}
	switch c.Transform.Type {
	case "python":
		return scriptSource(c, read)
	case "prometheus":
		return passedSource(c, read)
	}
	return NameSource{}, false
}

// exportedAs reports whether a rule or an entry named declared, of type typ,
// exports series named name. A prometheus rule may leave its type to the
// target, so its series may be a histogram's.
func exportedAs(c *model.Collector, declared string, typ model.MetricType, name string) bool {
	suffixes := []string{""}
	switch {
	case typ == model.HistogramMetricType, typ == "" && c.Transform.Type == "prometheus":
		suffixes = append(suffixes, "_bucket", "_sum", "_count")
	case typ == model.SummaryMetricType:
		suffixes = append(suffixes, "_sum", "_count")
	}
	for _, suffix := range suffixes {
		exported := ExportedMetricName(c, declared+suffix)
		if exported == name {
			return true
		}
		// A scraper that does not take UTF-8 names is answered with the
		// name escaped as it asks.
		if UTF8Names(c) && slices.ContainsFunc([]string{NameEscapingUnderscores, NameEscapingValues, NameEscapingDots}, func(scheme string) bool {
			return EscapeName(exported, scheme, true) == name
		}) {
			return true
		}
	}
	return false
}

// unprefixed is name without the collector's metrics_prefix; ok is false for
// a name the collector's series cannot have.
func unprefixed(c *model.Collector, name string) (read string, ok bool) {
	if !classicName(name, true) && !UTF8Names(c) {
		return "", false
	}
	if c.MetricsPrefix == "" {
		return name, true
	}
	if read, ok = strings.CutPrefix(name, c.MetricsPrefix+"_"); ok && read != "" {
		return read, true
	}
	// Escaped by value, the prefix is within the escaped name.
	return name, strings.HasPrefix(name, "U__") && namesEscaped(c)
}

// namesEscaped reports whether a name may be exported otherwise than it was
// read, so that what a pattern says of it is not known from the exported one.
func namesEscaped(c *model.Collector) bool {
	return UTF8Names(c) || c.NameEscaping == NameEscapingUnderscores || c.NameEscaping == NameEscapingValues
}

// passedSource is what of a prometheus transform keeps a series that the
// target names read.
func passedSource(c *model.Collector, read string) (NameSource, bool) {
	// A pattern sees a histogram's name without the suffix of its series.
	reads := []string{read}
	for _, suffix := range []string{"_bucket", "_sum", "_count"} {
		if base, cut := strings.CutSuffix(read, suffix); cut && base != "" {
			reads = append(reads, base)
		}
	}
	const theirs = "the target chooses its metrics' names"
	if len(c.Metrics) > 0 {
		for i := range c.Metrics {
			rule := &c.Metrics[i]
			if rule.Name != "" || rule.Expression == "" {
				continue
			}
			if re, err := expr.CompileRegex(rule.Expression); err == nil && (namesEscaped(c) || slices.ContainsFunc(reads, re.MatchString)) {
				return NameSource{By: fmt.Sprintf("metrics[%d]", i), Note: theirs + ", and this rule keeps those its expression matches", Read: read}, true
			}
		}
		return NameSource{}, false
	}
	t := &c.Transform
	includes, err := expr.CompileRegexes(t.Include)
	if err != nil {
		return NameSource{}, false
	}
	excludes, err := expr.CompileRegexes(t.Exclude)
	if err != nil {
		return NameSource{}, false
	}
	passes := func(name string) bool {
		return namesEscaped(c) || (len(includes) == 0 || expr.MatchesAny(includes, name)) && !expr.MatchesAny(excludes, name)
	}
	for _, name := range reads {
		for _, from := range model.SortedKeys(t.Rename) {
			if t.Rename[from] == name && passes(from) {
				return NameSource{By: "transform.rename", Note: "the target's " + from + ", if it has it", Read: from + strings.TrimPrefix(read, name)}, true
			}
		}
	}
	for _, name := range reads {
		if _, renamed := t.Rename[name]; !renamed && passes(name) {
			return NameSource{By: "transform", Note: theirs, Read: read}, true
		}
	}
	return NameSource{}, false
}

// The names of a Python script's series are the first argument of its calls
// of metric(...). When every use of metric is a call that writes the name as
// a plain string, and the script does not touch the list the calls fill, the
// names in it are all it can export.
var (
	scriptComment    = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	scriptMetric     = regexp.MustCompile(`\bmetrics?\b`)
	scriptMetricCall = regexp.MustCompile(`\bmetric\s*\(\s*(?:name\s*=\s*)?(?:"([^"\\\n]*)"|'([^'\\\n]*)')\s*[,)]`)
)

// scriptSource is what of a python transform's script exports read.
func scriptSource(c *model.Collector, read string) (NameSource, bool) {
	script := scriptComment.ReplaceAllString(c.Transform.Script, "")
	calls := scriptMetricCall.FindAllStringSubmatch(script, -1)
	for _, call := range calls {
		if name := call[1] + call[2]; ExportedMetricName(&model.Collector{NameEscaping: c.NameEscaping}, name) == read {
			return NameSource{By: "transform.script", Sure: true}, true
		}
	}
	if len(calls) > 0 && len(calls) == len(scriptMetric.FindAllString(script, -1)) && !namesEscaped(c) {
		return NameSource{}, false
	}
	return NameSource{By: "transform.script", Note: "the script chooses its metrics' names as it runs"}, true
}
