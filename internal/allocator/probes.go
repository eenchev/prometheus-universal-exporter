package allocator

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// ProbeFile is the probe targets file (--probe-targets-file): the probe
// targets the allocator hands Prometheus through HTTP service discovery,
// each already pointed at the replica that probes it.
type ProbeFile struct {
	// DefaultWeight is the weight of a job that sets none; 1 when left
	// out.
	DefaultWeight *float64   `yaml:"default_weight"`
	Jobs          []ProbeJob `yaml:"probe_jobs"`
	// observers is the file's observers, and ruleNodes its rule jobs as
	// written, which the discovery rules read (observers.go).
	observers *yaml.Node
	ruleNodes []*yaml.Node
}

// collectorOf is the collector that probes target, the job's own or, of a
// discovery rule's target, the one its annotations named.
func (j *ProbeJob) collectorOfTarget(target string) string {
	if c := j.collectorOf[target]; c != "" {
		return c
	}
	return j.Collector
}

// shownCollector is the job's collector as the pages show it: of a rule of
// from_annotations, which names none, the collectors its annotations may
// name.
func (j *ProbeJob) shownCollector() string {
	if j.Collector == "" && len(j.collectors) > 0 {
		return strings.Join(j.collectors, " or ")
	}
	return j.Collector
}

// job is the job of the name, nil when there is none.
func (f *ProbeFile) job(name string) *ProbeJob {
	for i := range f.Jobs {
		if f.Jobs[i].Name == name {
			return &f.Jobs[i]
		}
	}
	return nil
}

// ProbeJob is one /v1/sd/<name> answer: targets probed with one collector.
type ProbeJob struct {
	// Name is the job's place in the API, /v1/sd/<name>.
	Name string `yaml:"name"`
	// Collector is the collector of the configuration every probe of the
	// job names.
	Collector string `yaml:"collector"`
	// Params are sent as query parameters on every probe, as
	// __param_<name> labels.
	Params map[string]string `yaml:"params"`
	// Labels go on every target of the job; one written "" is left out.
	Labels map[string]string `yaml:"labels"`
	// Targets are the probes' targets, each its own instance.
	Targets []string `yaml:"targets"`
	// ShardKey is what a target is allocated by: ShardKeyTarget, the
	// default, or ShardKeyAddress.
	ShardKey string `yaml:"shard_key"`
	// Discovery are sources whose targets are probed besides Targets.
	Discovery []DiscoveryConfig `yaml:"discovery"`
	// TargetTemplate makes a discovered address a target, {{address}}
	// standing for it, such as https://{{address}}/health; the address as
	// it is without one.
	TargetTemplate string `yaml:"target_template"`
	// Weight is the weight of each of the job's targets; the file's
	// default_weight when left out.
	Weight *float64 `yaml:"weight"`
	// WeightLabel names the label of a discovery source a discovered
	// target's own weight is read from; the job's weight when the label
	// gives none.
	WeightLabel string `yaml:"weight_label"`
	// labelsOf are the labels each discovered target brings from its
	// source, by target; nil for a job as the file wrote it.
	labelsOf map[string]map[string]string
	// weight is Weight, or the default, in thousandths, and weightOf the
	// weights a discovered target's weight_label gave, by target.
	weight   int64
	weightOf map[string]int64
	// rule says the job is a discovery rule (observers.go), whose targets
	// its rule makes; collectors are its from_annotations collectors. A
	// target it makes may have parameters, a collector and a shard key of
	// its own, by target.
	rule        bool
	collectors  []string
	paramsOf    map[string]map[string]string
	collectorOf map[string]string
	shardKeys   map[string]string
}

// The values of a probe job's shard_key.
const (
	// ShardKeyTarget allocates a probe by its target as written.
	ShardKeyTarget = "target"
	// ShardKeyAddress allocates a probe by the host and port it reaches,
	// so every probe of one server, whatever the path or scheme, goes to
	// one replica and shares its pool.
	ShardKeyAddress = "address"
)

// probeDocument is the file as read: probe_jobs, and x- keys of its own for
// YAML anchors, which rest catches so that any other key can be refused by
// name. Everything below the top level is decoded strictly.
type probeDocument struct {
	DefaultWeight *float64       `yaml:"default_weight"`
	Jobs          []yaml.Node    `yaml:"probe_jobs"`
	Observers     yaml.Node      `yaml:"observers"`
	Rest          map[string]any `yaml:",inline"`
}

// ruleJobKeys are the keys of a probe job that makes it a discovery rule,
// which the rule reads and the job's own decoding leaves out.
var ruleJobKeys = []string{"observers", "match", "when", "from_annotations", "labels_from_endpoint", "exclusive", "max_targets", "weight_template"}

// parseProbeFile reads a probe targets file's text.
func parseProbeFile(path string, raw []byte) (*ProbeFile, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var doc probeDocument
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("probe targets file %s is empty; it must define probe_jobs", path)
		}
		return nil, fmt.Errorf("probe targets file %s: %w", path, err)
	}
	var next yaml.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("probe targets file %s holds more than one YAML document; keep one", path)
	}
	for _, key := range model.SortedKeys(doc.Rest) {
		if !strings.HasPrefix(key, "x-") {
			return nil, fmt.Errorf("probe targets file %s: %q is not allowed; the file holds probe_jobs, observers, and x- keys of its own for YAML anchors", path, key)
		}
	}
	f := &ProbeFile{DefaultWeight: doc.DefaultWeight}
	if doc.Observers.Kind != 0 {
		f.observers = config.ResolvedNode(&doc.Observers)
	}
	for i := range doc.Jobs {
		node := config.ResolvedNode(&doc.Jobs[i])
		job, rule, err := readProbeJob(node)
		if err != nil {
			return nil, fmt.Errorf("probe targets file %s: probe job %d: %w", path, i, err)
		}
		if rule {
			f.ruleNodes = append(f.ruleNodes, node)
		}
		f.Jobs = append(f.Jobs, job)
	}
	return f, nil
}

// readProbeJob decodes a job strictly. A job with a rule's key
// (discovery.IsRule) is a rule: its
// rule's keys are left to the rule, and its from_annotations collectors are
// kept for routing.
func readProbeJob(node *yaml.Node) (ProbeJob, bool, error) {
	var job ProbeJob
	own := node
	if node.Kind == yaml.MappingNode {
		own = &yaml.Node{Kind: yaml.MappingNode, Tag: node.Tag, Line: node.Line, Column: node.Column}
		job.rule = discovery.IsRule(node)
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if key.Value == "from_annotations" {
				var a struct {
					Collectors []string `yaml:"collectors"`
				}
				_ = value.Decode(&a)
				job.collectors = a.Collectors
			}
			if !slices.Contains(ruleJobKeys, key.Value) {
				own.Content = append(own.Content, key, value)
			}
		}
		if !job.rule {
			own = node
		}
	}
	rule, collectors := job.rule, job.collectors
	if err := discovery.DecodeStrict(own, &job); err != nil {
		return job, false, err
	}
	job.rule, job.collectors = rule, collectors
	return job, rule, nil
}

var (
	// probeJobName is what a job may be called: its name is a segment of
	// the path Prometheus asks, /v1/sd/<name>, written as is.
	probeJobName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	// labelName is a Prometheus label name; a parameter is sent as the
	// label __param_<name>, so its name must make one too.
	labelName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// checkProbeFile checks the probe jobs against the configuration they will
// be probed with: each names a collector it has, each target is one that
// collector's request type takes, and each parameter one a probe of that
// collector may be sent.
func checkProbeFile(f *ProbeFile, c *model.Config, base string, defaultRefresh time.Duration) error {
	if len(f.Jobs) == 0 {
		return errors.New("probe_jobs must not be empty")
	}
	defaultWeight := int64(milli)
	if f.DefaultWeight != nil {
		w, reason := weightMilli(*f.DefaultWeight)
		if reason != "" {
			return fmt.Errorf("default_weight %s is not a weight; %s", formatWeight(*f.DefaultWeight), weightRule)
		}
		defaultWeight = w
	}
	seen := map[string]bool{}
	for i := range f.Jobs {
		job := &f.Jobs[i]
		if !probeJobName.MatchString(job.Name) {
			return fmt.Errorf("probe job %d has the name %q; a name is letters, digits, _, . and -, not starting with . or -, as it is part of the path /v1/sd/<name>", i, job.Name)
		}
		if seen[job.Name] {
			return fmt.Errorf("probe job %q is defined twice; give each job its own name", job.Name)
		}
		seen[job.Name] = true
		check := checkProbeJob
		if job.rule {
			check = checkRuleJob
		}
		if err := check(job, c, base, defaultRefresh); err != nil {
			return fmt.Errorf("probe job %q: %w", job.Name, err)
		}
		job.weight = defaultWeight
		if job.Weight != nil {
			w, reason := weightMilli(*job.Weight)
			if reason != "" {
				return fmt.Errorf("probe job %q: weight %s is not a weight; %s", job.Name, formatWeight(*job.Weight), weightRule)
			}
			job.weight = w
		}
		switch {
		case job.WeightLabel != "" && !labelName.MatchString(job.WeightLabel):
			return fmt.Errorf("probe job %q: weight_label %q is not a label name; name the discovered label a target's weight is read from, such as __meta_pue_weight", job.Name, job.WeightLabel)
		case job.WeightLabel != "" && len(job.Discovery) == 0:
			return fmt.Errorf("probe job %q: weight_label is set without discovery, whose targets' labels it reads", job.Name)
		}
	}
	return nil
}

func checkProbeJob(job *ProbeJob, c *model.Config, base string, defaultRefresh time.Duration) error {
	collector := model.CollectorByName(c, job.Collector)
	if strings.TrimSpace(job.Collector) == "" {
		return errors.New("collector is required: the collector of the configuration that probes the job's targets")
	}
	if collector == nil {
		return fmt.Errorf("collector %q is not a collector of the configuration", job.Collector)
	}
	switch job.ShardKey {
	case "", ShardKeyTarget, ShardKeyAddress:
	default:
		return fmt.Errorf("shard_key %q is neither %s nor %s", job.ShardKey, ShardKeyTarget, ShardKeyAddress)
	}
	if len(job.Targets) == 0 && len(job.Discovery) == 0 {
		return errors.New("targets must not be empty, unless discovery finds them")
	}
	if err := checkDiscovery(job.Discovery, base, defaultRefresh); err != nil {
		return err
	}
	if err := discovery.CheckTemplate(job.TargetTemplate); err != nil {
		return err
	}
	if job.TargetTemplate != "" && len(job.Discovery) == 0 {
		return errors.New("target_template is set without discovery, whose targets it makes")
	}
	targets := map[string]bool{}
	for _, target := range job.Targets {
		if strings.TrimSpace(target) == "" {
			return errors.New("targets has an empty entry")
		}
		if targets[target] {
			return fmt.Errorf("target %q is listed twice", target)
		}
		targets[target] = true
		// Checked as a static target's is, not as a probe's: the target is
		// known now, so one that every probe would fail with is refused
		// here, rather than at every probe.
		if err := fetch.CheckTarget(collector, target, true); err != nil {
			return fmt.Errorf("target %q: %w", target, err)
		}
	}
	if err := checkProbeParams(collector, job.Params); err != nil {
		return err
	}
	for _, name := range model.SortedKeys(job.Labels) {
		if err := checkProbeLabel(name); err != nil {
			return err
		}
	}
	return nil
}

// checkProbeParams refuses a parameter a probe of the collector may not be
// sent, or that the allocator sets itself.
func checkProbeParams(collector *model.Collector, params map[string]string) error {
	query := url.Values{}
	for _, name := range model.SortedKeys(params) {
		if err := checkParamName(name); err != nil {
			return err
		}
		query.Set(name, params[name])
	}
	if _, err := fetch.ParseRequestOverrides(query); err != nil {
		return fmt.Errorf("params: %w", err)
	}
	return fetch.CheckOverrideParams(collector, query)
}

// checkParamName refuses a parameter's name that cannot be sent as a label,
// or names one the allocator sets itself.
func checkParamName(name string) error {
	switch {
	case !labelName.MatchString(name):
		return fmt.Errorf("params has %q, which cannot be sent as the label __param_%s; a parameter name is letters, digits and underscores", name, name)
	case name == "target" || name == "collector":
		return fmt.Errorf("params has %q, which the allocator sets itself on every probe", name)
	case name == "debug":
		return errors.New("params has debug, which turns a probe into a report rather than metrics")
	}
	return nil
}

// checkProbeLabel refuses a label a probe job may not set.
func checkProbeLabel(name string) error {
	switch {
	case !labelName.MatchString(name):
		return fmt.Errorf("labels has %q, which is not a label name: letters, digits and underscores, not starting with a digit", name)
	case strings.HasPrefix(name, "__"):
		return fmt.Errorf("labels has %q; a label starting with __ is Prometheus's own", name)
	case name == "instance":
		return errors.New("labels has instance, which the allocator sets to each probe's target")
	}
	return nil
}

// checkRuleJob checks a job that is a discovery rule as far as the job
// alone goes; the rule checks the targets it makes (observers.go). Its
// labels and params may hold placeholders, so their names alone are checked
// here, and its values with each target, filled. They are the targets'
// then, and the job keeps none of its own.
func checkRuleJob(job *ProbeJob, c *model.Config, _ string, _ time.Duration) error {
	switch {
	case len(job.Targets) > 0 || len(job.Discovery) > 0:
		return errors.New("a probe job with observers is a discovery rule, whose targets are the ones the rule makes; write targets and discovery in a job of their own")
	case job.WeightLabel != "":
		return errors.New("weight_label is set, but a discovery rule's targets take their weight from weight_template")
	case job.Collector == "" && len(job.collectors) == 0:
		return errors.New("collector is required: the collector of the configuration that probes the targets the rule makes, unless from_annotations names it")
	case job.Collector != "" && model.CollectorByName(c, job.Collector) == nil:
		return fmt.Errorf("collector %q is not a collector of the configuration", job.Collector)
	}
	for _, name := range model.SortedKeys(job.Params) {
		if err := checkParamName(name); err != nil {
			return err
		}
	}
	for _, name := range model.SortedKeys(job.Labels) {
		if err := checkProbeLabel(name); err != nil {
			return err
		}
	}
	job.Labels, job.Params, job.TargetTemplate = nil, nil, ""
	if job.ShardKey == "endpoint" {
		job.ShardKey = ""
	}
	return nil
}

// formatWeight writes a weight a file gave, for a message.
func formatWeight(f float64) string { return strconv.FormatFloat(f, 'g', -1, 64) }

// shardKeyOf is what the probe of target in job is allocated by.
func shardKeyOf(job *ProbeJob, target string) string {
	if key, ok := job.shardKeys[target]; ok {
		return key
	}
	if job.ShardKey == ShardKeyAddress {
		return addressOf(target)
	}
	return target
}

// addressOf is the host and port a target reaches. For a URL it is its host,
// with :80 or :443 for an http or https URL that names no port. Anything
// else, host:port or a host alone, is taken as written. Host names are
// compared without their case.
func addressOf(target string) string {
	if !strings.Contains(target, "://") {
		return strings.ToLower(target)
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return strings.ToLower(target)
	}
	host := strings.ToLower(u.Host)
	if u.Port() == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			host += ":80"
		case "https":
			host += ":443"
		}
	}
	return host
}
