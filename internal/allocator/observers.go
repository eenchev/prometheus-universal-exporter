package allocator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// The discovery rules of the allocator's input files, in a build that has
// them (docs/DISCOVERY-RULES.md): the observers of the static target file
// and the probe targets file, and the rules that name them, which are
// discovered_targets entries and probe jobs.
//   - An observer is a discovery source of the inputs (sourceSpec of kind
//     observer). Only the leader asks it; the other instances take what it
//     found from the leader's snapshot, as they take every source's.
//   - What an observer found travels as a source's answer does: each
//     endpoint a discovered target whose address is its key and whose one
//     label, discovery.EndpointLabel, is its document. The label's name holds the
//     document's format version, so an instance that takes a snapshot of
//     another version keeps what it holds (takeSnapshot).
//   - Every instance evaluates the rules itself (expandRules), in file
//     order, the static target file's before the probe targets file's,
//     each observer's endpoints in key order. So the same snapshot and
//     files make the same targets, bundles and service discovery answers
//     on every instance.

// endpointLabel carries an endpoint's document in an observer's answer
// (discovery.EndpointLabel).
var endpointLabel = discovery.EndpointLabel

// ObserverConfig is an observer of an input file: exactly one of the kinds
// of discovery source, with their keys, and max_endpoints for max_targets.
type ObserverConfig struct {
	Name         string                    `yaml:"name"`
	FileSD       *FileSDConfig             `yaml:"file_sd"`
	HTTPSD       *HTTPSDConfig             `yaml:"http_sd"`
	Kubernetes   *ObserverKubernetesConfig `yaml:"kubernetes"`
	DNSSD        *DNSSDConfig              `yaml:"dns_sd"`
	MaxEndpoints int                       `yaml:"max_endpoints"`
}

// ObserverKubernetesConfig is a kubernetes observer.
type ObserverKubernetesConfig = model.ObserverKubernetesConfig

// readObservers reads an observers list of file (static or probe), each
// named, checked as a discovery source is, with base the file's directory.
func readObservers(node *yaml.Node, base string, defaultRefresh time.Duration) ([]DiscoveryConfig, error) {
	var list []ObserverConfig
	if err := discovery.DecodeStrict(node, &list); err != nil {
		return nil, fmt.Errorf("observers: %w", err)
	}
	if len(list) == 0 {
		return nil, errors.New("observers must not be empty")
	}
	var out []DiscoveryConfig
	for i, o := range list {
		if o.Name == "" {
			return nil, fmt.Errorf("observer %d has no name; the rules name an observer by it", i)
		}
		d := DiscoveryConfig{DiscoverySource: model.DiscoverySource{Name: o.Name, FileSD: o.FileSD, HTTPSD: o.HTTPSD, DNSSD: o.DNSSD, MaxTargets: o.MaxEndpoints}, observer: true}
		if o.Kubernetes != nil {
			d.Kubernetes, d.Role = &o.Kubernetes.KubernetesConfig, cmp.Or(o.Kubernetes.Role, "endpointslice")
		}
		out = append(out, d)
	}
	if defaultRefresh == 0 {
		for i := range out {
			out[i].defaultObserverRefresh()
		}
	}
	if err := checkDiscovery(out, base, defaultRefresh); err != nil {
		return nil, fmt.Errorf("observers: %s", strings.NewReplacer("discovery source", "observer", "max_targets", "max_endpoints").Replace(err.Error()))
	}
	return out, nil
}

// defaultObserverRefresh gives an observer that sets no refresh_interval
// discovery.DefaultObserverRefresh, so a new endpoint makes its target
// within it, where a source of its kind takes its kind's default.
func (d *DiscoveryConfig) defaultObserverRefresh() {
	if set, _ := d.refreshInterval(); set != nil && *set == 0 {
		*set = model.Duration(discovery.DefaultObserverRefresh)
	}
}

// observerOf is the observer as the rules see it.
func observerOf(d *DiscoveryConfig) discovery.Observer {
	return discovery.Observer{Name: d.Name, Kind: d.kind(), Role: d.Role}
}

// observe asks an observer once: its endpoints, as an answer
// (discovery.Observe).
func observe(ctx context.Context, d *DiscoveryConfig, files *discovery.Files, limit int, logger *slog.Logger) ([]discovered, error) {
	return discovery.Observe(ctx, &d.DiscoverySource, files, d.refresh(), d.timeout(), limit, logger)
}

// endpointsOf reads an observer's answer back into endpoints
// (discovery.EndpointsOf).
func endpointsOf(found []discovered) ([]discovery.Endpoint, bool) {
	return discovery.EndpointsOf(found)
}

// inputRules are the discovery rules of the inputs: their observers, and
// the rules of the static target file and of the probe targets file.
type inputRules struct {
	observers     []DiscoveryConfig
	static, probe discovery.RuleSet
	// staticNames are the static target file's rules, by name.
	staticNames map[string]bool
}

// readInputRules reads the rules of both files. staticEntries are the
// static target file's rule entries, and probeJobs the probe targets file's
// rule jobs. inline are the names of the inline discovered_targets entries.
func (in *Inputs) readInputRules(staticObservers, probeObservers *yaml.Node, staticEntries []*yaml.Node, p Paths) error {
	var probeJobs []*yaml.Node
	if in.Probes != nil {
		probeJobs = in.Probes.ruleNodes
	}
	if staticObservers == nil && probeObservers == nil && len(staticEntries) == 0 && len(probeJobs) == 0 {
		return nil
	}
	if discovery.Rules == nil {
		return discovery.RulesNotBuilt("observers, and the rules that name them,")
	}
	r := &inputRules{staticNames: map[string]bool{}}
	for _, file := range []struct {
		node       *yaml.Node
		name, path string
	}{{staticObservers, "static target file", p.StaticTargets}, {probeObservers, "probe targets file", p.ProbeTargets}} {
		if file.node == nil {
			continue
		}
		list, err := readObservers(file.node, filepath.Dir(file.path), p.DiscoveryRefresh)
		if err != nil {
			return fmt.Errorf("%s %s: %w", file.name, file.path, err)
		}
		for _, o := range list {
			if slices.ContainsFunc(r.observers, func(other DiscoveryConfig) bool { return other.Name == o.Name }) {
				return fmt.Errorf("observer %q is defined twice; define it once, in either file, and the rules of both files name it", o.Name)
			}
			r.observers = append(r.observers, o)
		}
	}
	var observers []discovery.Observer
	for i := range r.observers {
		observers = append(observers, observerOf(&r.observers[i]))
	}
	collector := func(name string) (string, bool) {
		c := model.CollectorByName(in.Config, name)
		if c == nil {
			return "", false
		}
		return cmp.Or(c.Request.Type, "http"), true
	}
	var err error
	if len(staticEntries) > 0 {
		r.static, err = discovery.Rules.ReadRules(staticEntries, discovery.RuleOptions{
			Observers: observers, DefaultMaxTargets: cmp.Or(p.MaxDiscoveredTargets, DefaultMaxDiscoveredTargets), Collector: collector,
			Check: func(m *discovery.Made) error { _, err := in.checkStaticRuleTarget(m); return err },
		})
		if err != nil {
			return fmt.Errorf("static target file %s: %w", p.StaticTargets, err)
		}
		for _, name := range r.static.Names() {
			r.staticNames[name] = true
		}
	}
	if len(probeJobs) > 0 {
		r.probe, err = discovery.Rules.ReadRules(probeJobs, discovery.RuleOptions{
			Probe: true, Observers: observers, DefaultMaxTargets: cmp.Or(p.MaxDiscoveredTargets, DefaultMaxDiscoveredTargets), Collector: collector,
			Check: func(m *discovery.Made) error { return in.checkProbeRuleTarget(m, nil) },
		})
		if err != nil {
			return fmt.Errorf("probe targets file %s: %w", p.ProbeTargets, err)
		}
		// A rule is known by its name alone, in its metrics, its errors
		// and its explanation, so two files' rules may not share one.
		for _, name := range r.probe.Names() {
			if r.staticNames[name] {
				return fmt.Errorf("probe targets file %s: probe job %q is a discovery rule named as a rule of the static target file; give each rule its own name", p.ProbeTargets, name)
			}
		}
	}
	var used []string
	for _, set := range []discovery.RuleSet{r.static, r.probe} {
		if set != nil {
			used = append(used, set.Observers()...)
		}
	}
	for _, o := range r.observers {
		if !slices.Contains(used, o.Name) {
			return fmt.Errorf("observer %q is named by no rule; remove it, or name it in a rule's observers", o.Name)
		}
	}
	names := in.entryNames()
	if r.static != nil {
		names = append(names, r.static.Names()...)
	}
	if err := discovery.CheckEntryNames(names); err != nil {
		return err
	}
	in.rules = r
	return nil
}

// entryNames are the names of the inline discovered_targets entries.
func (in *Inputs) entryNames() []string {
	out := make([]string, len(in.entries))
	for i, e := range in.entries {
		out[i] = e.name
	}
	return out
}

// checkStaticRuleTarget checks a static target a rule made, as a target of
// the file, against the configuration.
func (in *Inputs) checkStaticRuleTarget(m *discovery.Made) (*model.StaticTarget, error) {
	t, err := config.CheckDiscoveredTarget(in.static.head, m.Node)
	if err == nil {
		err = config.ValidateStaticTargetsAgainst(&model.StaticTargetFile{Targets: []model.StaticTarget{*t}}, in.Config)
	}
	return t, err
}

// checkProbeRuleTarget checks a probe target a rule made of job, the rule's
// own job when nil: its collector takes it, and its parameters are ones a
// probe of that collector may be sent.
func (in *Inputs) checkProbeRuleTarget(m *discovery.Made, job *ProbeJob) error {
	if job == nil {
		job = in.Probes.job(m.Rule)
	}
	name := cmp.Or(m.Collector, job.Collector)
	collector := model.CollectorByName(in.Config, name)
	if collector == nil {
		return fmt.Errorf("collector %q is not a collector of the configuration", name)
	}
	if err := fetch.CheckTarget(collector, m.Target, true); err != nil {
		return fmt.Errorf("target %q: %w", m.Target, err)
	}
	for _, label := range model.SortedKeys(m.Labels) {
		if err := checkProbeLabel(label); err != nil {
			return err
		}
	}
	params := map[string]string{}
	maps.Copy(params, job.Params)
	maps.Copy(params, m.Params)
	return checkProbeParams(collector, params)
}

// ruleOutcomes are what the rules made at the last expansion, for the
// status page and the metrics: the static target file's rules, then the
// probe targets file's.
type ruleOutcomes struct {
	rules []*discovery.RuleOutcome
	// endpoints counts each observer's endpoints, by type.
	endpoints map[string]map[string]int
}

// staticRuleHost is the static target file's side of evaluating rules:
// a made target is checked as a target of the file, at most once for its
// text, and takes no name another target has.
type staticRuleHost struct {
	in           *Inputs
	index        map[string]int
	checked, now map[string]checkedTarget
	loaded       map[*discovery.Made]checkedTarget
}

func (h *staticRuleHost) Written(name string) bool {
	_, taken := h.index[name]
	return taken
}

func (h *staticRuleHost) Check(m *discovery.Made) error {
	key := nodeKey(m.Node)
	result, known := h.checked[key]
	if !known {
		result = checkTarget(m.Node, func() (*model.StaticTarget, error) { return h.in.checkStaticRuleTarget(m) })
	}
	h.now[key] = result
	if result.err == nil {
		h.loaded[m] = result
	}
	return result.err
}

// probeRuleHost is the probe targets file's: a made target is checked as
// its job's, and one its job lists already is refused.
type probeRuleHost struct {
	in   *Inputs
	jobs map[string]*ProbeJob
	seen map[string]map[string]bool
}

func (h *probeRuleHost) Written(string) bool { return false }

func (h *probeRuleHost) Check(m *discovery.Made) error {
	job := h.jobs[m.Rule]
	if h.seen[m.Rule][m.Target] {
		return fmt.Errorf("target %q is listed already", m.Target)
	}
	if err := h.in.checkProbeRuleTarget(m, job); err != nil {
		return err
	}
	h.seen[m.Rule][m.Target] = true
	return nil
}

// expandRules adds the targets the rules make of what the observers found
// to out, after the targets out has: the static target file's rules' to
// its targets, and each rule job's to its job. Called by expand.
func (in *Inputs) expandRules(out *Inputs, found sourcesFound, checked, now map[string]checkedTarget, skipped *[]string, trace *discovery.Trace) {
	if in.rules == nil {
		return
	}
	endpoints := in.ruleEndpoints(found)
	claimed := map[string]bool{}
	outcomes := &ruleOutcomes{endpoints: map[string]map[string]int{}}
	for o, list := range endpoints {
		outcomes.endpoints[o] = map[string]int{}
		for _, e := range list {
			outcomes.endpoints[o][e.Type]++
		}
	}
	if in.rules.static != nil {
		host := &staticRuleHost{in: in, index: cloneIndex(out.targetIndex), checked: checked, now: now, loaded: map[*discovery.Made]checkedTarget{}}
		ev := in.rules.static.Evaluate(endpoints, host, claimed, trace)
		in.addStaticRuleTargets(out, ev, host)
		outcomes.rules = append(outcomes.rules, ev.Rules...)
		*skipped = append(*skipped, discovery.LeftOut(ev, "rule")...)
	}
	if in.rules.probe != nil && out.Probes != nil {
		host := in.probeHost(out)
		ev := in.rules.probe.Evaluate(endpoints, host, claimed, trace)
		for _, r := range ev.Rules {
			addProbeRuleTargets(host.jobs[r.Name], r)
		}
		outcomes.rules = append(outcomes.rules, ev.Rules...)
		*skipped = append(*skipped, discovery.LeftOut(ev, "probe job")...)
	}
	out.outcomes = outcomes
}

// addStaticRuleTargets puts the static rules' targets after out's, each
// with its shard key and weight, the rule its origin.
func (in *Inputs) addStaticRuleTargets(out *Inputs, ev *discovery.Evaluation, host *staticRuleHost) {
	targets := &model.StaticTargetFile{Interval: out.Targets.Interval, Concurrency: out.Targets.Concurrency, Targets: slices.Clone(out.Targets.Targets)}
	static := &staticDocument{head: out.static.head, headText: out.static.headText, targets: slices.Clone(out.static.targets)}
	shardKeys, weights := slices.Clone(out.shardKeys), slices.Clone(out.weights)
	origins := make([]string, len(out.Targets.Targets))
	copy(origins, out.origins)
	index := cloneIndex(out.targetIndex)
	for _, r := range ev.Rules {
		for _, m := range r.Made {
			index[m.Name] = len(targets.Targets)
			targets.Targets = append(targets.Targets, *host.loaded[m].target)
			static.targets = append(static.targets, host.loaded[m].text)
			shardKeys = append(shardKeys, cmp.Or(m.ShardKey, m.Name))
			weights = append(weights, in.ruleWeight(m))
			origins = append(origins, r.Name)
		}
	}
	out.Targets, out.static, out.shardKeys, out.targetIndex, out.weights, out.origins = targets, static, shardKeys, index, weights, origins
}

// ruleWeight is a made target's weight in thousandths: its own, or the
// file's default_weight.
func (in *Inputs) ruleWeight(m *discovery.Made) int64 {
	if m.HasWeight {
		if w, reason := weightMilli(m.Weight); reason == "" {
			return w
		}
	}
	return in.defaultWeight
}

// addProbeRuleTargets puts a rule job's targets into it, in the order the
// rule made them, each with its labels, parameters, collector, shard key
// and weight.
func addProbeRuleTargets(j *ProbeJob, r *discovery.RuleOutcome) {
	if j == nil {
		return
	}
	for _, m := range r.Made {
		j.Targets = append(j.Targets, m.Target)
		j.labelsOf[m.Target] = m.Labels
		if len(m.Params) > 0 {
			j.paramsOf[m.Target] = m.Params
		}
		if m.Collector != "" {
			j.collectorOf[m.Target] = m.Collector
		}
		if m.ShardKey != "" {
			j.shardKeys[m.Target] = m.ShardKey
		}
		if m.HasWeight {
			if w, reason := weightMilli(m.Weight); reason == "" {
				j.weightOf[m.Target] = w
			}
		}
	}
}

// cloneIndex is a copy of m.
func cloneIndex(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	maps.Copy(out, m)
	return out
}

// ruleStatusLocked is the status of the rule of the name and file, nil
// when the last expansion has no such rule. Called under mu.
func (a *Allocator) ruleStatusLocked(name, file string) *discovery.RuleStatus {
	if a.inputs == nil || a.inputs.outcomes == nil {
		return nil
	}
	for _, r := range a.inputs.outcomes.rules {
		if r.Name == name && r.File == file {
			st := discovery.StatusOf(r, a.ruleErrors[r.Name])
			return &st
		}
	}
	return nil
}

// rulesStatus are the rules of the inputs in force.
func (a *Allocator) rulesStatus() []discovery.RuleStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.inputs == nil || a.inputs.outcomes == nil {
		return nil
	}
	var out []discovery.RuleStatus
	for _, r := range a.inputs.outcomes.rules {
		out = append(out, discovery.StatusOf(r, a.ruleErrors[r.Name]))
	}
	return out
}

// RuleExplanation says what a rule made of one endpoint, line by line.
type RuleExplanation struct {
	Rule     string   `json:"rule"`
	Endpoint string   `json:"endpoint"`
	Lines    []string `json:"lines"`
}

// ExplainRule says what the rule makes of the endpoint of the key, as the
// observers last found it: whether it matches, and the target it makes or
// why none. known is false when the input files have no such rule.
func (a *Allocator) ExplainRule(rule, key string) (RuleExplanation, bool) {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()
	base := a.base
	if base == nil || base.rules == nil {
		return RuleExplanation{}, false
	}
	// What the last expansion checked, by text, which only an expansion
	// under reloadMu changes, so the explanation checks only what is new.
	lines, ok := base.explainRule(a.foundBySource(), a.checked, rule, key)
	return RuleExplanation{Rule: rule, Endpoint: key, Lines: lines}, ok
}

// explainRule is what expanding the inputs makes of the endpoint of the key
// by the rule, line by line, as expandRules evaluates it, checked holding
// the targets checked before, as expand takes them.
func (in *Inputs) explainRule(found sourcesFound, checked map[string]checkedTarget, rule, key string) ([]string, bool) {
	trace := &discovery.Trace{Rule: rule, Key: key}
	in.expandTraced(found, checked, trace)
	return trace.Lines, trace.Known
}

// ruleEndpoints are the endpoints each observer last found, by name.
func (in *Inputs) ruleEndpoints(found sourcesFound) map[string][]discovery.Endpoint {
	endpoints := map[string][]discovery.Endpoint{}
	for _, s := range in.sources {
		if s.kind == observerKind {
			endpoints[s.owner] = found.endpoints[s.key]
		}
	}
	return endpoints
}

// probeHost is the probe targets file's host for out's rule jobs.
func (in *Inputs) probeHost(out *Inputs) *probeRuleHost {
	host := &probeRuleHost{in: in, jobs: map[string]*ProbeJob{}, seen: map[string]map[string]bool{}}
	for i := range out.Probes.Jobs {
		if j := &out.Probes.Jobs[i]; j.rule {
			host.jobs[j.Name] = j
			host.seen[j.Name] = map[string]bool{}
		}
	}
	return host
}

// logRuleChanges logs each target a rule makes now that it did not in
// before, and each it no longer makes. Called under mu.
func (a *Allocator) logRuleChanges(before, now *Inputs) {
	made := func(in *Inputs) map[string]string {
		out := map[string]string{}
		if in == nil || in.outcomes == nil {
			return out
		}
		for _, r := range in.outcomes.rules {
			for _, m := range r.Made {
				out[r.Name+"\x00"+m.Name] = m.Target
			}
		}
		return out
	}
	old, current := made(before), made(now)
	for _, id := range model.SortedKeys(current) {
		if _, had := old[id]; !had {
			rule, name, _ := strings.Cut(id, "\x00")
			a.logger.Info("discovery rule made a target", "rule", rule, "target", name, "address", redact.Text(current[id]))
		}
	}
	for _, id := range model.SortedKeys(old) {
		if _, has := current[id]; !has {
			rule, name, _ := strings.Cut(id, "\x00")
			a.logger.Info("discovery rule no longer makes a target", "rule", rule, "target", name)
		}
	}
}

// writeRuleMetricsLocked writes the observers' endpoints by type and what
// each rule matched, made and left out, under a.mu.
func (a *Allocator) writeRuleMetricsLocked(b *strings.Builder, family func(name, kind, help string)) {
	in := a.inputs
	if in == nil || in.outcomes == nil {
		return
	}
	family("pue_allocator_observer_endpoints", "gauge", "Endpoints each observer last found, or this instance took from the leader's snapshot, by type.")
	for _, o := range model.SortedKeys(in.outcomes.endpoints) {
		for _, typ := range model.SortedKeys(in.outcomes.endpoints[o]) {
			fmt.Fprintf(b, "pue_allocator_observer_endpoints{observer=\"%s\",type=\"%s\"} %d\n", escape(o), typ, in.outcomes.endpoints[o][typ])
		}
	}
	writeRuleFamilies(b, family, "pue_allocator_", discovery.RuleFamilies(in.outcomes.rules, a.ruleErrors))
}

// writeRuleFamilies writes the rules' families, each name after prefix.
func writeRuleFamilies(b *strings.Builder, family func(name, kind, help string), prefix string, families []discovery.MetricFamily) {
	for _, f := range families {
		family(prefix+f.Name, f.Kind, f.Help)
		for _, sample := range f.Samples {
			b.WriteString(prefix)
			b.WriteString(f.Name)
			b.WriteString("{")
			for i := 0; i+1 < len(sample.Labels); i += 2 {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(b, "%s=\"%s\"", sample.Labels[i], escape(sample.Labels[i+1]))
			}
			fmt.Fprintf(b, "} %d\n", uint64(sample.Value))
		}
	}
}
