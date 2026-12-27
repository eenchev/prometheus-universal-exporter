package model

// MetricRule is one entry of a collector's metrics: a metric, the expression
// that produces its value and the labels it carries.
type MetricRule struct {
	Name string `yaml:"name"`
	// Items, for the jq, yq and css transforms, selects the things the metric
	// is about; the expression and the labels are then evaluated once per
	// item. See transformJQItems and transformCSSItems.
	Items       string      `yaml:"items"`
	Description string      `yaml:"description"`
	Type        MetricType  `yaml:"type"`
	Labels      []LabelRule `yaml:"labels"`
	// LabelsFrom, for the jq and yq transforms with items, is an expression
	// that gives an object of each item, whose keys become labels of the
	// item's series with their values. See transformJQItems.
	LabelsFrom string `yaml:"labels_from"`
	Expression string `yaml:"expression"`
	ErrorMode  string `yaml:"error_mode"`
	Required   *bool  `yaml:"required"`
	// ValueMap turns the text an expression gives into the value, such as
	// {up: 1, down: 0}, with "*" for any other text. Scale multiplies the
	// value, mapped or read as a number, such as 0.001 for milliseconds to
	// seconds.
	ValueMap map[string]float64 `yaml:"value_map"`
	// ValueMapFile names a file that holds more of the map, a YAML or JSON
	// mapping, read when the configuration loads and joined with ValueMap,
	// whose entries win (config/valuemapfiles.go).
	ValueMapFile string   `yaml:"value_map_file"`
	Scale        *float64 `yaml:"scale"`
	// TimeFormat says the text the expression gives is a time, and the value
	// that time in Unix seconds: rfc3339, rfc1123, or a layout, the reference
	// time Mon Jan 2 15:04:05 MST 2006 written as the text writes its times,
	// such as "2006-01-02 15:04". TimeZone is the zone a text that names none
	// is read in, an IANA name such as Europe/Sofia; UTC when unset.
	TimeFormat string `yaml:"time_format"`
	TimeZone   string `yaml:"time_zone"`
	// Histogram, on a rule of type histogram, makes the values the rule
	// reads the observations of a histogram instead of separate series
	// (transform.observeValue). Only prometheus rules can otherwise be
	// histograms, so the block is how a rule asks for one.
	Histogram *HistogramRule `yaml:"histogram"`
}

// DerivedRule is one entry of a collector's derived list: a metric family
// computed from families that the collector's rules, or earlier entries,
// produce. It sets exactly one of Sum, Difference and Ratio, each a list of
// the names of the families it reads. By, only for Sum, adds the series of
// its one family into one series per set of values of the labels By keeps
// (written as [], into one series). Hidden computes the family for later
// entries without exporting it.
type DerivedRule struct {
	Name        string     `yaml:"name"`
	Type        MetricType `yaml:"type"`
	Description string     `yaml:"description"`
	Sum         []string   `yaml:"sum"`
	By          *[]string  `yaml:"by"`
	Difference  []string   `yaml:"difference"`
	Ratio       []string   `yaml:"ratio"`
	Hidden      bool       `yaml:"hidden"`
}

// HistogramRule is a metric rule's histogram block: the upper bounds of the
// buckets the rule's values are counted in, in increasing order, without
// +Inf, whose bucket every histogram has.
type HistogramRule struct {
	Buckets []float64 `yaml:"buckets"`
}

// MaxHistogramBuckets bounds a histogram block's buckets. Each bucket is a
// sample of every histogram the rule makes on every scrape, and each value
// is counted in every bucket from its own upwards, so thousands of buckets
// would cost every scrape and query far more than the distribution is
// worth; client libraries default to about a dozen.
const MaxHistogramBuckets = 100

// What a metric rule does when it cannot produce its value. The first two keep
// the scrape going without that metric, so the response carries every metric
// that could be extracted, or none at all; fail stops the scrape at the first
// failure, so a response is either complete or an error.
const (
	// ErrorModeIgnore drops the metric silently.
	ErrorModeIgnore = "ignore"
	// ErrorModeLog drops the metric and logs why. It is the default.
	ErrorModeLog = "log"
	// ErrorModeFail logs the failure and fails the whole scrape.
	ErrorModeFail = "fail"
)

// LabelRule is one label of a metric rule. It sets exactly one of Value, a
// static value exported as written, and Expression, evaluated against the
// response in the collector's transform language.
type LabelRule struct {
	Name       string `yaml:"name"`
	Value      string `yaml:"value"`
	Expression string `yaml:"expression"`
	// Truncate cuts a value longer than limits.max_label_value_length to fit,
	// instead of failing the scrape. See truncateLabelValue.
	Truncate bool `yaml:"truncate"`
	// Required makes a series whose expression gives this label no value, or
	// an empty one, a failure of the metric rule, handled by its error_mode.
	// Unset, such a series is exported without the label.
	Required bool `yaml:"required"`
	// ValueMap turns the value the expression gives into another, such as
	// {"1": running, "2": stopped}, with "*" for any other value; a value it
	// maps to "" leaves the label off.
	ValueMap map[string]string `yaml:"value_map"`
	// ValueMapFile names a file that holds more of the map, as a rule's
	// does.
	ValueMapFile string `yaml:"value_map_file"`
}

// Static reports whether the label has a static value rather than an
// expression.
func (l LabelRule) Static() bool { return l.Expression == "" }

// LintConfig is a collector's lint block.
type LintConfig struct {
	// Ignore lists the ids of the lint rules (LintRules) whose advice is
	// not given for the collector.
	Ignore []string `yaml:"ignore"`
}

// The ids of the metric lint's rules, as a finding names its rule and
// lint.ignore lists the rules it silences. Validation and the JSON Schema
// both read LintRules, and a test keeps the transform package applying
// every rule in it (transform/lint.go).
const (
	LintCounterTotal   = "counter-total"
	LintUnitSuffix     = "unit-suffix"
	LintTimestampValue = "timestamp-value"
	LintReservedSuffix = "reserved-suffix"
	LintNameStyle      = "name-style"
	LintMissingHelp    = "missing-help"
	LintTargetLabel    = "target-label"
	LintUnboundedLabel = "unbounded-label"
	LintNameClash      = "name-clash"
)

// LintRules are the ids of the metric lint's rules.
var LintRules = []string{
	LintCounterTotal, LintUnitSuffix, LintTimestampValue, LintReservedSuffix, LintNameStyle,
	LintMissingHelp, LintTargetLabel, LintUnboundedLabel, LintNameClash,
}

// TransformTypes are the values of transform.type, which a collector must set.
// Validation and the JSON Schema both read this list, and a test keeps the
// transform package handling every type in it.
var TransformTypes = []string{"jq", "yq", "xpath", "css", "csv", "regex", "python", "prometheus"}

// TransformConfig is a collector's transform block: the language its
// expressions are written in, the scripts, and the renaming and filtering
// applied to the metrics produced.
type TransformConfig struct {
	Type      string   `yaml:"type"`
	PreScript string   `yaml:"pre_script"`
	Script    string   `yaml:"script"`
	Libraries []string `yaml:"libraries"`
	// Namespaces are the prefixes an xpath transform's expressions use for
	// XML namespaces, by prefix.
	Namespaces map[string]string `yaml:"namespaces"`
	// State gives the collector's Python scripts a dict named state that
	// is kept from one run of a script to its next, for each target
	// (transform/pythonstate.go).
	State        bool              `yaml:"state"`
	Include      []string          `yaml:"include"`
	Exclude      []string          `yaml:"exclude"`
	Rename       map[string]string `yaml:"rename"`
	Labels       map[string]string `yaml:"labels"`
	RemoveLabels []string          `yaml:"remove_labels"`
	RenameLabels map[string]string `yaml:"rename_labels"`
}

// Configuration validation checks everything about a metric rule that can be
// known before a scrape: that its name is a Prometheus metric name, and that
// every expression compiles in its transform's language. Compiling here also
// fills the expression caches (expr/exprcache.go), so a scrape runs existing
// programs. A mistake is reported at startup, on reload and by --dry-run,
// naming the collector, the rule and the label, instead of failing (or, for
// a CSS selector, silently matching nothing) on every scrape.

// The error policy vocabulary is shared by error_handling and error_mode:
// fail stops the scrape, log carries on and logs why, ignore carries on
// quietly.
const (
	ErrorPolicyFail   = ErrorModeFail
	ErrorPolicyLog    = ErrorModeLog
	ErrorPolicyIgnore = ErrorModeIgnore
)
