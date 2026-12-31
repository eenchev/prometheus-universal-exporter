package transform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/antchfx/xmlquery"
	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Transform turns a decoded response into the collector's metrics, with the
// names they are exported under. Every transform's output passes through
// here, so the collector's metrics_prefix is applied in exactly one place:
// before the limits are checked, the set is cached, or it is written to
// /probe or OTLP.
//
// If the collector's label values hold {{param_...}} placeholders, they are
// filled in from the probe's parameters (labelparams.go).
func Transform(ctx context.Context, d *decode.Decoded, r *fetch.HTTPResponse, c *model.Collector, pythonPath string) (*model.MetricSet, error) {
	c, err := withFilledLabels(ctx, c)
	if err != nil {
		return nil, err
	}
	report, _ := ctx.Value(ruleReportKey{}).(*RuleReport)
	ctx = withResponseVariables(ctx, r)
	ctx = withSeriesBudget(ctx, c.Limits.MaxMetrics, c.Limits.MaxSeriesPerMetric)
	ctx = withHistogramFolds(ctx, c)
	ctx, failures := withRuleFailures(ctx)
	defer failures.finish(c, report)
	ctx, cuts := withLabelCuts(ctx, c)
	set, borrowed, err := transformMetrics(ctx, d, r, c, pythonPath)
	// A rule that failed after the context was done did not fail because of
	// the response. handleMetricError lets no rule carry on in that case, so
	// the failure belongs to the transform, with the context's error. The
	// caller answers as it does for a trip that ran out of time, and keeps
	// none of its output.
	var failure *MetricFailure
	if errors.As(err, &failure) && ctx.Err() != nil {
		return nil, interruptedAt(ctx, failure.Metric)
	}
	if err != nil || set == nil {
		return set, err
	}
	// Invalid UTF-8 is repaired before anything measures or maps the text.
	// A truncated label repaired afterwards would grow past the limit it was
	// cut to, because each invalid byte becomes a three-byte U+FFFD.
	//
	// A pass-through's series are the decoded ones themselves
	// (passesThrough), and this transform must not write to them. They are
	// only read to check whether any needs the repair, and copied first if
	// one does. That is rare, so a scrape that needs no repair pays for one
	// pass over them and no copy.
	if borrowed && needsUTF8Repair(set) {
		set.Metrics, borrowed = slices.Clone(set.Metrics), false
	}
	if !borrowed {
		changed, first := model.SanitizeUTF8(set)
		if report != nil {
			report.addUTF8(changed, first)
		}
	}
	// Label value maps and truncation run first, while the labels still have
	// the names the rules gave them. Otherwise rename_labels could move a
	// label away from its value_map or truncate: true. Truncation runs after
	// the maps, for every kind of rule, so a cut value is not mapped back to
	// a long one (labelCuts).
	mapLabelValues(set, c)
	truncateLabels(set, c)
	cuts.apply(set, c.Limits.MaxLabelValueLength)
	// Derived series are computed from the series after the rules made and
	// mapped them, so their operands and by labels use the names the rules
	// write. Like every series, they get the collector-wide labels, the
	// prefix and the escaping below (derived.go).
	if err := deriveSeries(ctx, set, c); err != nil {
		return nil, err
	}
	applyCollectorLabels(set, c.Transform)
	applyMetricsPrefix(set, c.MetricsPrefix)
	// After the prefix, so a values-escaped name still starts with U__
	// (nameescaping.go).
	if err := escapeNames(set, c.NameEscaping); err != nil {
		return nil, err
	}
	return set, nil
}

// transformMetrics makes the collector's series from the decoded response.
// borrowed reports that the set's series are the decoded ones themselves,
// in the decoder's own slice, as a prometheus pass-through hands them on
// (applyPrometheusTransform). The caller may read them but must not write
// to them.
func transformMetrics(ctx context.Context, d *decode.Decoded, r *fetch.HTTPResponse, c *model.Collector, pythonPath string) (set *model.MetricSet, borrowed bool, err error) {
	if strings.TrimSpace(c.Transform.PreScript) != "" {
		processed, err := applyPreScript(ctx, d, r, c, pythonPath)
		if err != nil {
			return nil, false, err
		}
		d = processed
	}
	if c.Transform.Type == "python" {
		if c.Transform.Script == "" {
			return nil, false, errors.New("python transform requires a script")
		}
		set, err = executePython(ctx, pythonPath, c.Transform.Script, d, r, c)
		return set, false, err
	}
	if err := validateTransformInput(d, c.Transform.Type); err != nil {
		return nil, false, err
	}
	if ms, ok := d.Data.(model.MetricSet); ok {
		if c.Transform.Type == "prometheus" {
			return applyPrometheusTransform(ctx, ms, c, c.Transform, c.Metrics)
		}
		return nil, false, fmt.Errorf("unsupported transformation %q for Prometheus", c.Transform.Type)
	}
	switch c.Transform.Type {
	case "jq", "yq":
		set, err = transformJQWithinMemory(ctx, d.Data, c.Metrics, c)
	case "regex":
		text, ok := d.Data.(string)
		if !ok {
			return nil, false, errors.New("regex transformation requires text data")
		}
		set, err = transformRegex(ctx, text, c.Metrics, c)
	case "css":
		h, ok := d.Data.(*decode.HTMLDecoded)
		if !ok {
			return nil, false, errors.New("CSS transformation requires HTML data")
		}
		set, err = transformCSS(ctx, h.Document, c.Metrics, c)
	case "csv":
		set, err = transformCSVColumns(ctx, d.Data, d.Columns, c.Metrics, c)
	case "xpath":
		if h, ok := d.Data.(*decode.HTMLDecoded); ok {
			set, err = transformHTMLXPath(ctx, h.Document, c.Metrics, c)
			break
		}
		n, ok := d.Data.(*xmlquery.Node)
		if !ok {
			return nil, false, errors.New("XPath transformation requires XML or HTML data")
		}
		set, err = transformXPath(ctx, n, c.Metrics, c, c.Transform.Namespaces)
	default:
		return nil, false, fmt.Errorf("unsupported transformation %q", c.Transform.Type)
	}
	return set, false, err
}

// needsUTF8Repair reports whether model.SanitizeUTF8 would change anything
// in set: a help text or a label value that is not valid UTF-8.
func needsUTF8Repair(set *model.MetricSet) bool {
	for i := range set.Metrics {
		m := &set.Metrics[i]
		if !utf8.ValidString(m.Help) {
			return true
		}
		for _, value := range m.Labels {
			if !utf8.ValidString(value) {
				return true
			}
		}
	}
	return false
}

// applyCollectorLabels applies the collector-wide label settings to every
// metric, whatever the transform. In order: transform.labels adds static
// labels, remove_labels drops labels, and rename_labels renames them.
// A transform.labels value of "" leaves the label out, just as a key written
// "" does. It sets nothing, so a label of that name from a rule stays as it
// is. A non-empty value replaces it.
//
// All renames are made at once, from the labels as they were before any
// rename, so they never chain: with a to b and b to c, b gets a's value and
// c gets b's, whatever order the map is walked in. Two renames to one label
// are refused at load (CheckTransformSettings). Each metric gets its own
// label map, so a transform's output never shares one with its input.
func applyCollectorLabels(set *model.MetricSet, t model.TransformConfig) {
	if len(t.Labels) == 0 && len(t.RemoveLabels) == 0 && len(t.RenameLabels) == 0 {
		return
	}
	for i := range set.Metrics {
		labels := model.CloneLabels(set.Metrics[i].Labels)
		for name, value := range t.Labels {
			if value != "" {
				labels[name] = value
			}
		}
		for _, name := range t.RemoveLabels {
			delete(labels, name)
		}
		renamed := map[string]string{}
		for from, to := range t.RenameLabels {
			if value, ok := labels[from]; ok {
				renamed[to] = value
			}
		}
		for from := range t.RenameLabels {
			delete(labels, from)
		}
		maps.Copy(labels, renamed)
		set.Metrics[i].Labels = labels
	}
}

// handleMetricError applies a rule's error mode and reports whether the scrape
// should carry on without the metric. ignore carries on silently. log carries
// on and says why. fail says why and stops: the caller then returns the
// failure wrapped by ruleFailure, and the whole scrape fails instead of
// serving the metrics that did work.
//
// The log line names the collector as well as the rule, because a metric
// name is not unique across collectors. Without it, a logged failure does not
// say which collector to look at. The line is the same for log and fail, and
// for a failure on a probe or on a static target.
//
// Under log, a rule can fail once per series (every row of a table, every
// item). So within a Transform its failures are gathered (withRuleFailures),
// and the rule is logged once when the scrape's transform ends, with the
// first error and the number of failed series. Without that gathering, as
// when called directly, the line is written at once. Failures under ignore
// are gathered too, without logging, so the caller's RuleReport counts every
// series a rule could not produce.
//
// This logs through slog's default logger rather than a passed-in one,
// because it is called from inside the transforms, several frames below
// anything that holds a logger. The exporter installs its JSON logger as the
// process default at startup, so these lines match every other line it
// writes. A debug probe's context carries its report's logger instead
// (WithRuleLogger). When the caller logs the failures itself
// (LeaveRuleLoggingToCaller), as the exporter does, nothing is logged here.
//
// Once the context is done (the probe's deadline passed, or its caller went
// away), no rule carries on, whatever its mode, and nothing is logged or
// counted against it. The deadline is not the rule's failure. A scrape that
// went on would answer with whatever its rules made so far, as if that were
// all the target had. The Transform then fails as a whole with the
// context's error (interruptedAt).
func handleMetricError(ctx context.Context, c *model.Collector, rule model.MetricRule, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	failures, gathering := ctx.Value(ruleFailuresKey{}).(*ruleFailures)
	switch rule.ErrorMode {
	case model.ErrorModeIgnore:
		if gathering {
			failures.add(rule, err, false)
		}
		return true
	case model.ErrorModeLog:
		if gathering {
			failures.add(rule, err, true)
		} else {
			logRuleFailure(ctx, c, rule, err, 1)
		}
		return true
	case model.ErrorModeFail:
		logRuleFailure(ctx, c, rule, err, 1)
	}
	return false
}

// interruptedAt is the failure of a transform whose context is done. It
// names the rule the transform was at, if the rule has a name, so a rule too
// slow for the probe's budget can be found. It is the transform's failure,
// not the rule's (MetricFailure), so no error_mode applies to it.
func interruptedAt(ctx context.Context, metric string) error {
	if metric == "" {
		return fmt.Errorf("the transform was stopped before it finished: %w", ctx.Err())
	}
	return fmt.Errorf("the transform was stopped at metric %q: %w", metric, ctx.Err())
}

// interrupted is interruptedAt for the loops over a response's nodes, rows
// and matches, which ask it before each: nil while the context is live. The
// jq transforms need not ask, since a jq program stops by itself.
func interrupted(ctx context.Context, rule model.MetricRule) error {
	if ctx.Err() == nil {
		return nil
	}
	return interruptedAt(ctx, rule.Name)
}

func logRuleFailure(ctx context.Context, c *model.Collector, rule model.MetricRule, err error, failures uint64) {
	if ctx.Value(callerLogsRulesKey{}) != nil {
		return
	}
	// The line is no longer than a failure's text may be, whatever the
	// rule's error quotes of the response (model.BoundedFailure).
	ruleLogger(ctx).ErrorContext(ctx, "metric extraction failed", "collector", collectorName(c), "metric", rule.Name, "error_mode", rule.ErrorMode, "error", model.BoundedFailure(err), "failures", failures)
}

// ruleFailures gathers the failures of rules that carried on, under log or
// ignore, during one Transform, so each log rule is logged once per scrape
// however many of its series failed, and the caller can count them all.
type ruleFailures struct {
	rules []*failedRule
	// ctx is the Transform's, for its logger.
	ctx context.Context
}

// failedRule is one rule's failures in a scrape: the first, which the log
// line shows, how many there were, how many of them were missing values, and
// whether the rule logs them.
type failedRule struct {
	rule    model.MetricRule
	first   error
	count   uint64
	missing uint64
	logged  bool
}

type ruleFailuresKey struct{}

// withRuleFailures returns a context gathering log-mode rule failures, and
// what gathers them.
func withRuleFailures(ctx context.Context) (context.Context, *ruleFailures) {
	failures := &ruleFailures{ctx: ctx}
	return context.WithValue(ctx, ruleFailuresKey{}, failures), failures
}

// add counts a failure of rule. Rules are told apart by name and expression,
// since two rules may export the same metric name.
func (f *ruleFailures) add(rule model.MetricRule, err error, logged bool) {
	var missing uint64
	if errors.Is(err, model.ErrMissingValue) {
		missing = 1
	}
	f.addCounted(rule, err, 1, missing, logged)
}

// addCounted records count failures of rule at once: missing of them are
// missing values, and first is the first failure, as a rule that held them
// back reports them (heldFailures).
//
// Two rules with the same name, expression and items are one rule here,
// whatever their error modes. It is logged when either has log, as in the
// report (RuleReport.add). So when a rule under log joins failures that a
// twin under ignore gathered, the entry becomes that of the rule under log,
// with this failure shown as the first. The mode of whichever twin failed
// first does not decide for both.
func (f *ruleFailures) addCounted(rule model.MetricRule, first error, count, missing uint64, logged bool) {
	for _, known := range f.rules {
		if known.rule.Name == rule.Name && known.rule.Expression == rule.Expression && known.rule.Items == rule.Items {
			known.count += count
			known.missing += missing
			if logged && !known.logged {
				known.rule, known.first, known.logged = rule, first, true
			}
			return
		}
	}
	f.rules = append(f.rules, &failedRule{rule: rule, first: first, count: count, missing: missing, logged: logged})
}

// finish writes one line per log rule that failed, in the order they first
// failed, and adds every failure to report when the caller asked for one,
// each under the rule it is of.
func (f *ruleFailures) finish(c *model.Collector, report *RuleReport) {
	for _, failed := range f.rules {
		if failed.logged {
			logRuleFailure(f.ctx, c, failed.rule, failed.first, failed.count)
		}
		if report != nil {
			// The first failure is kept, logged and remembered by whoever reads
			// the report. It is no longer than a failure's text may be
			// (model.BoundedFailure), and appears once for the rule, however
			// many of its series failed.
			report.add(failed.rule.Name, failed.rule.Expression, failed.rule.Items, failed.count, failed.missing, model.BoundedFailure(failed.first), failed.logged)
		}
	}
}

type callerLogsRulesKey struct{}

// LeaveRuleLoggingToCaller returns a context whose Transforms log none of
// their rules' failures. The caller logs the ones that carried on, from its
// RuleReport, where it knows the target and can tell a repeat from a new
// failure. A rule under fail fails the Transform with an error that names
// it, and the caller logs that as the scrape's failure.
func LeaveRuleLoggingToCaller(ctx context.Context) context.Context {
	return context.WithValue(ctx, callerLogsRulesKey{}, true)
}

type ruleLoggerKey struct{}

// WithRuleLogger returns a context whose Transforms log their rules'
// failures to logger rather than slog's default logger, as a debug probe's
// report takes them.
func WithRuleLogger(ctx context.Context, logger *slog.Logger) context.Context {
	return context.WithValue(ctx, ruleLoggerKey{}, logger)
}

// ruleLogger is the logger rule failures go to.
func ruleLogger(ctx context.Context) *slog.Logger {
	if logger, ok := ctx.Value(ruleLoggerKey{}).(*slog.Logger); ok {
		return logger
	}
	return slog.Default()
}

// RuleReport counts, for its caller, the series that metric rules could not
// produce and carried on without, under error_mode log or ignore. It covers
// the Transforms made with its context (WithRuleReport). A rule that fails
// the scrape is not in it: that failure is the Transform's error.
type RuleReport struct {
	mu       sync.Mutex
	failures []RuleFailure
	// utf8Repaired counts the label values and help texts repaired for
	// invalid UTF-8, and utf8First names the first metric repaired.
	utf8Repaired uint64
	utf8First    string
	// derivedAbsent are the operands of each derived entry, by its name,
	// that had no series in the scrape (derivedAbsent).
	derivedAbsent map[string][]string
}

func (r *RuleReport) addDerivedAbsent(entry string, operands []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.derivedAbsent == nil {
		r.derivedAbsent = map[string][]string{}
	}
	for _, operand := range operands {
		if !slices.Contains(r.derivedAbsent[entry], operand) {
			r.derivedAbsent[entry] = append(r.derivedAbsent[entry], operand)
		}
	}
}

// DerivedAbsent returns the operands of each derived entry, by the entry's
// name as it is written, that had no series in the scrapes the Transforms
// made, in the order the entry reads them, an entry read counting those of
// its own. Such an entry gives no series, and does not fail for it.
func (r *RuleReport) DerivedAbsent() map[string][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string][]string, len(r.derivedAbsent))
	for entry, operands := range r.derivedAbsent {
		out[entry] = slices.Clone(operands)
	}
	return out
}

func (r *RuleReport) addUTF8(changed uint64, first string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.utf8Repaired += changed
	if r.utf8First == "" {
		r.utf8First = first
	}
}

// UTF8Repairs returns how many label values and help texts the Transforms
// repaired for invalid UTF-8, and the first metric repaired.
func (r *RuleReport) UTF8Repairs() (uint64, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.utf8Repaired, r.utf8First
}

// RuleFailure is how many series of one rule failed, and how many of those
// failed because the response did not contain the value.
//
// A collector may have several rules with one metric name, one for each
// column or path its series come from, and each fails for its own reasons.
// So rules are told apart the same way the transform tells them apart while
// it gathers the failures (ruleFailures): by name, expression and items.
// Each has its own entry. Two rules alike in all three are one rule.
type RuleFailure struct {
	// Metric is the rule's name, empty for a prometheus rule without one.
	Metric string
	// Expression and Items are the rule's, which with Metric tell it from
	// the collector's other rules.
	Expression, Items string
	Failures, Missing uint64
	// First is the first of the failures, as a debug probe shows it.
	First error
	// Logged says the rule has error_mode log, or a rule alike in all three
	// has, so its failures are to be logged, First being the first of them.
	Logged bool
}

type ruleReportKey struct{}

// WithRuleReport returns a context whose Transforms report their rules'
// failures in the returned RuleReport.
func WithRuleReport(ctx context.Context) (context.Context, *RuleReport) {
	report := &RuleReport{}
	return context.WithValue(ctx, ruleReportKey{}, report), report
}

func (r *RuleReport) add(metric, expression, items string, failures, missing uint64, first error, logged bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.failures {
		if r.failures[i].Metric == metric && r.failures[i].Expression == expression && r.failures[i].Items == items {
			r.failures[i].Failures += failures
			r.failures[i].Missing += missing
			if logged && !r.failures[i].Logged {
				r.failures[i].Logged, r.failures[i].First = true, first
			}
			return
		}
	}
	r.failures = append(r.failures, RuleFailure{Metric: metric, Expression: expression, Items: items, Failures: failures, Missing: missing, First: first, Logged: logged})
}

// Failures returns the failures reported, one entry per rule, in the order
// the rules first failed.
func (r *RuleReport) Failures() []RuleFailure {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]RuleFailure(nil), r.failures...)
}

// MetricFailure is a metric rule that could not produce its value and whose
// error mode does not allow the scrape to carry on without it. It is a
// separate type so the probe handler can tell it apart from a failure of the
// transform as a whole. The rule asked for the scrape to fail, and a
// collector-wide on_transform_error policy may not overrule that request.
type MetricFailure struct {
	Collector string
	Metric    string
	Err       error
}

func (f *MetricFailure) Error() string { return f.Err.Error() }

func (f *MetricFailure) Unwrap() error { return f.Err }

// ruleFailure wraps the error a transform returns when handleMetricError says
// the scrape cannot carry on. The message is unchanged, so an error reads the
// same as it always did; only its type says which rule it came from.
func ruleFailure(c *model.Collector, rule model.MetricRule, err error) error {
	return &MetricFailure{Collector: collectorName(c), Metric: rule.Name, Err: err}
}

// ruleError is what a rule's failure to give its value, err, does to the
// scrape: nil when the rule's error mode carries on past it, after it is
// logged or counted as the mode says (handleMetricError), and else the
// failure the scrape fails with (ruleFailure).
func ruleError(ctx context.Context, c *model.Collector, rule model.MetricRule, err error) error {
	if handleMetricError(ctx, c, rule, err) {
		return nil
	}
	return ruleFailure(c, rule, err)
}

// ruleProblem is a rule's failure to give its value, which a step of
// forEachRule returns for the rule's error mode to decide (problem).
// failure, when set, is what the scrape fails with in place of err.
type ruleProblem struct{ err, failure error }

func (p *ruleProblem) Error() string { return p.err.Error() }

// problem is err as the failure of the rule a step of forEachRule is on.
func problem(err error) error { return &ruleProblem{err: err} }

// forEachRule runs step for each rule in order, the loop each transform's
// rules share. A problem step returns is the rule's error mode's to decide
// (ruleError): the next rule follows when the mode carries on, and the
// scrape fails when it does not. Any other error, such as a rule's failure
// already decided or the scrape's deadline, ends the loop as it is.
func forEachRule(ctx context.Context, c *model.Collector, rules []model.MetricRule, step func(rule model.MetricRule) error) error {
	for _, rule := range rules {
		err := step(rule)
		p, isProblem := err.(*ruleProblem) //nolint:errorlint // a step's own problem, never one it wrapped
		if !isProblem {
			if err != nil {
				return err
			}
			continue
		}
		if handleMetricError(ctx, c, rule, p.err) {
			continue
		}
		if p.failure != nil {
			return ruleFailure(c, rule, p.failure)
		}
		return ruleFailure(c, rule, p.err)
	}
	return nil
}

// collectorName keeps a logging path from panicking on an absent collector,
// which would turn a reported metric failure into a crashed scrape.
func collectorName(c *model.Collector) string {
	if c == nil {
		return ""
	}
	return c.Name
}

func applyPreScript(ctx context.Context, d *decode.Decoded, r *fetch.HTTPResponse, c *model.Collector, pythonPath string) (*decode.Decoded, error) {
	data, err := executePythonPreScript(ctx, pythonPath, c.Transform.PreScript, d, r, c)
	if err != nil {
		return nil, err
	}
	if jqFamily(c.Transform.Type) && structuredValue(data) {
		return &decode.Decoded{Kind: "json", Data: data, Raw: d.Raw}, nil
	}
	if d.Kind == "prometheus" {
		// The script was given the series as {"metrics": [...]}; what it
		// left is read back into series for the prometheus transform.
		set, err := prometheusFromPython(data)
		if err != nil {
			return nil, model.MarkError(fmt.Errorf("python pre-script: %w", err), model.ErrScriptFailed)
		}
		return &decode.Decoded{Kind: "prometheus", Data: set, Raw: d.Raw}, nil
	}
	if d.Kind == "html" || d.Kind == "xml" {
		// Markup is parsed again from the text the script left. A mapping or a
		// list is not markup. Rendered as Go writes it, it would parse into a
		// document in which every rule matches nothing, and the mistake would
		// look like a selector's.
		if _, ok := data.(string); !ok {
			return nil, model.MarkError(fmt.Errorf("python pre-script of a %s transform must leave data as a string of %s, not %s; to hand the rules structured data, use a jq or yq transform, which reads a mapping or a list from a pre-script", c.Transform.Type, strings.ToUpper(d.Kind), pythonTypeName(data)), model.ErrScriptFailed)
		}
	}
	if d.Kind == "html" {
		raw := fmt.Append(nil, data)
		doc, parseErr := decode.ParseHTML(raw)
		if parseErr != nil {
			return nil, fmt.Errorf("HTML pre-script output: %w", parseErr)
		}
		return &decode.Decoded{Kind: "html", Data: &decode.HTMLDecoded{Document: doc, Raw: raw}, Raw: raw}, nil
	}
	if d.Kind == "xml" {
		raw := fmt.Append(nil, data)
		node, parseErr := decode.ParseXML(raw)
		if parseErr != nil {
			return nil, fmt.Errorf("XML pre-script output: %w", parseErr)
		}
		return &decode.Decoded{Kind: "xml", Data: node, Raw: raw}, nil
	}
	return &decode.Decoded{Kind: d.Kind, Data: data, Raw: d.Raw}, nil
}

// pythonTypeName names a value a script left as Python calls its type.
func pythonTypeName(v any) string {
	switch v.(type) {
	case map[string]any:
		return "a dict"
	case []any:
		return "a list"
	case nil:
		return "None"
	case bool:
		return "a bool"
	case float64, int, *big.Int:
		return "a number"
	}
	return fmt.Sprintf("%T", v)
}

// structuredValue reports whether a pre-script returned an object or an array.
// Scalars leave the decoded format alone, so a pre-script that rewrites text,
// HTML, or XML keeps its existing behavior.
func structuredValue(value any) bool {
	switch value.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

// missingRequiredLabel finishes a series' labels. An expression label with an
// empty value is left off, the same as one the expression gave no value for.
// The two are the same series to Prometheus, and OTLP should not tell them
// apart either. It then reports the first label of rule marked required that
// the series has no value for. The error is a missing value, so it is counted
// as one, and the rule's error_mode decides what happens to the series.
func missingRequiredLabel(rule model.MetricRule, labels map[string]string) error {
	for _, label := range rule.Labels {
		if !label.Static() && labels[label.Name] == "" {
			delete(labels, label.Name)
		}
	}
	for _, label := range rule.Labels {
		if label.Required {
			if _, ok := labels[label.Name]; !ok {
				return model.MarkError(fmt.Errorf("metric %q label %q is missing", rule.Name, label.Name), model.ErrMissingValue)
			}
		}
	}
	return nil
}

// blankValue reports whether a value an expression gave is no value: none at
// all, or text of nothing but whitespace. Every transform treats it as a
// missing value, handled by required and error_mode, rather than as text that
// failed to read as a number.
func blankValue(v any) bool {
	if text, ok := v.(string); ok {
		return isBlank(text)
	}
	return v == nil
}

func isBlank(text string) bool { return strings.TrimSpace(text) == "" }

func requiredRule(rule model.MetricRule, c *model.Collector) bool {
	return (rule.Required == nil || *rule.Required) && !c.ErrorHandling.AllowMissingKeys
}
