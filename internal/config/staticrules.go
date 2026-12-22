package config

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// The exporter reads the discovery rules of its static target file, in a
// build that has them (docs/DISCOVERY-RULES.md): its observers, each a
// dns_sd, file_sd, http_sd or kubernetes one, and the discovered_targets
// entries that name them. It asks the observers as it asks the sources of
// an inline entry (staticdiscoveryrun.go), and the rules make their targets
// of what the observers last found, after the inline entries' targets. It
// ignores shard_key and weight_template, which only allocate.

// ObserversKey is the static target file's key for its observers.
const ObserversKey = discovery.ObserversKey

// observerKeys are the keys an observer of the exporter's file may have.
var observerKeys = []string{"name", discovery.KindDNSSD, "max_endpoints", discovery.KindKubernetes, discovery.KindFileSD, discovery.KindHTTPSD}

// fileRules are a static target file's discovery rules as read: the rules,
// the file's head they are read with, and the target each rule makes of a
// sample endpoint, which the checks against the configuration read.
type fileRules struct {
	set  discovery.RuleSet
	head string
	// read reads the rules again, collector saying the collectors of the
	// configuration they are checked against, and check checking each
	// target made of a sample endpoint.
	read func(collector func(string) (string, bool), check func(*discovery.Made) error) (discovery.RuleSet, error)
}

// SplitRules takes the rules out of a discovered_targets list: the inline
// entries are left, nil when there are none.
func SplitRules(list *yaml.Node) (inline *yaml.Node, rules []*yaml.Node) {
	if list.Kind != yaml.SequenceNode {
		return list, nil
	}
	kept := &yaml.Node{Kind: yaml.SequenceNode, Tag: list.Tag, Line: list.Line, Column: list.Column}
	for _, entry := range list.Content {
		if discovery.IsRule(entry) {
			rules = append(rules, entry)
		} else {
			kept.Content = append(kept.Content, entry)
		}
	}
	if len(kept.Content) == 0 && len(rules) > 0 {
		return nil, rules
	}
	return kept, rules
}

// observerKindKeys are the keys of each kind of observer: a source's, but a
// kubernetes observer's, which lists by role and takes no port, its
// endpoints carrying every port.
var observerKindKeys = func() map[string][]string {
	out := maps.Clone(kindKeys)
	out[discovery.KindKubernetes] = append(slices.DeleteFunc(slices.Clone(out[discovery.KindKubernetes]), func(k string) bool { return k == "port" }), "role")
	return out
}()

// readObservers reads the file's observers: each named, and a dns_sd,
// file_sd, http_sd or kubernetes one, its paths taken against base, the
// file's directory.
func readObservers(node *yaml.Node, base string) ([]model.DiscoverySource, error) {
	if node.Kind != yaml.SequenceNode || len(node.Content) == 0 {
		return nil, errors.New("observers must be a list of observers, each with a name and dns_sd, file_sd, http_sd or kubernetes")
	}
	if err := checkSourceKeys(node, "an observer", observerKeys, "name, max_endpoints and one of dns_sd, file_sd, http_sd and kubernetes", observerKindKeys); err != nil {
		return nil, err
	}
	var out []model.DiscoverySource
	for i, item := range node.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("observer %d is not a mapping", i)
		}
		o := model.DiscoverySource{}
		for j := 0; j+1 < len(item.Content); j += 2 {
			key, value := item.Content[j], item.Content[j+1]
			var err error
			switch key.Value {
			case "name":
				o.Name = value.Value
			case "max_endpoints":
				if err := value.Decode(&o.MaxTargets); err != nil || o.MaxTargets < 0 {
					return nil, fmt.Errorf("observer %d: max_endpoints must be a whole number, 0 or more", i)
				}
			case discovery.KindDNSSD:
				o.DNSSD = &model.DNSSDConfig{}
				err = value.Decode(o.DNSSD)
			case discovery.KindFileSD:
				o.FileSD = &model.FileSDConfig{}
				err = value.Decode(o.FileSD)
			case discovery.KindHTTPSD:
				o.HTTPSD = &model.HTTPSDConfig{}
				err = value.Decode(o.HTTPSD)
			case discovery.KindKubernetes:
				var k model.ObserverKubernetesConfig
				err = value.Decode(&k)
				o.Kubernetes, o.Role = &k.KubernetesConfig, cmp.Or(k.Role, "endpointslice")
			}
			if err != nil {
				return nil, fmt.Errorf("observer %d %s: %w", i, key.Value, yamlError(err))
			}
		}
		if !discoverySourceName.MatchString(o.Name) {
			return nil, fmt.Errorf("observer %d has the name %q; a name is required, and is letters, digits, _, . and -, not starting with . or -", i, o.Name)
		}
		if slices.ContainsFunc(out, func(other model.DiscoverySource) bool { return other.Name == o.Name }) {
			return nil, fmt.Errorf("observer %q is defined twice; give each observer its own name", o.Name)
		}
		if err := discovery.CheckKinds(&o); err != nil {
			return nil, fmt.Errorf("observer %q %w", o.Name, err)
		}
		if set, _ := discovery.RefreshInterval(&o); *set == 0 {
			// So that a new endpoint makes its target within it.
			*set = model.Duration(discovery.DefaultObserverRefresh)
		}
		if err := checkSource(&o, base, true); err != nil {
			return nil, fmt.Errorf("observer %q: %s", o.Name, strings.Replace(err.Error(), "max_targets", "max_endpoints", 1))
		}
		out = append(out, o)
	}
	return out, nil
}

// readFileRules reads the file's observers and rules, with head as the
// file's top-level keys. inline are the names of its inline entries, which
// no rule may share or begin with followed by _, nor the other way about.
func readFileRules(observers *yaml.Node, rules []*yaml.Node, head []*yaml.Node, inline []string, base string) ([]model.DiscoverySource, *fileRules, error) {
	if discovery.Rules == nil {
		what := ObserversKey
		if observers == nil {
			what = DiscoveredTargetsKey + " entries with observers"
		}
		return nil, nil, discovery.RulesNotBuilt(what)
	}
	if observers == nil {
		return nil, nil, fmt.Errorf("%s has rules, which read the endpoints of observers, but the file has no %s", DiscoveredTargetsKey, ObserversKey)
	}
	list, err := readObservers(observers, base)
	if err != nil {
		return nil, nil, err
	}
	fr := &fileRules{head: mappingText(head)}
	var seen []discovery.Observer
	for _, o := range list {
		seen = append(seen, discovery.Observer{Name: o.Name, Kind: discovery.Kind(&o), Role: o.Role})
	}
	fr.read = func(collector func(string) (string, bool), check func(*discovery.Made) error) (discovery.RuleSet, error) {
		return discovery.Rules.ReadRules(rules, discovery.RuleOptions{
			Standalone: true, Observers: seen, DefaultMaxTargets: DefaultMaxDiscoveredTargets, Collector: collector, Check: check,
		})
	}
	// Read without the configuration, any collector is taken, of no request
	// type; checkRuleSamples checks the rules against the configuration, and
	// ruleHost says its collectors as they are evaluated.
	top := mappingOf(fr.head)
	fr.set, err = fr.read(func(string) (string, bool) { return "", true }, func(m *discovery.Made) error {
		_, err := CheckDiscoveredTarget(top, m.Node)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	used := fr.set.Observers()
	for _, o := range list {
		if !slices.Contains(used, o.Name) {
			return nil, nil, fmt.Errorf("observer %q is named by no rule; remove it, or name it in a rule's observers", o.Name)
		}
	}
	if err := discovery.CheckEntryNames(append(slices.Clone(inline), fr.set.Names()...)); err != nil {
		return nil, nil, err
	}
	return list, fr, nil
}

// checkRuleSamples checks the target each rule makes of a sample endpoint
// against the configuration, as an inline entry's sample is.
func checkRuleSamples(f *model.StaticTargetFile, c *model.Config) error {
	fr, ok := f.Rules.(*fileRules)
	if !ok {
		return nil
	}
	top := mappingOf(fr.head)
	_, err := fr.read(collectorOf(c), func(m *discovery.Made) error {
		t, err := CheckDiscoveredTarget(top, m.Node)
		if err == nil {
			err = checkTargetsAgainst([]model.StaticTarget{*t}, c)
		}
		return err
	})
	return err
}

// collectorOf says whether c has the collector, and its request type.
func collectorOf(c *model.Config) func(string) (string, bool) {
	return func(name string) (string, bool) {
		collector := model.CollectorByName(c, name)
		if collector == nil {
			return "", false
		}
		return collector.Request.Type, true
	}
}

// observerSourceKey names an observer for as long as its configuration
// stays the same, as discoverySourceKey names an entry's source.
func observerSourceKey(o *model.DiscoverySource) string {
	return "\x00observer\x00" + discoverySourceKey(&model.DiscoveredEntry{Name: o.Name}, o)
}

// ruleHost is the exporter's side of evaluating rules: each made target is
// checked as an inline entry's discovered target is, and may take no name
// a target before it has.
type ruleHost struct {
	head    string
	config  *model.Config
	taken   map[string]bool
	checks  discoveryChecks
	now     discoveryChecks
	results map[*discovery.Made]*model.StaticTarget
}

func (h *ruleHost) Written(name string) bool { return h.taken[name] }

func (h *ruleHost) Collector(name string) (string, bool) { return collectorOf(h.config)(name) }

func (h *ruleHost) Check(m *discovery.Made) error {
	text, _ := yaml.Marshal(m.Node)
	// A target checked against another configuration is checked again.
	result, known := h.checks.against(h.config)[string(text)]
	if !known {
		t, err := CheckDiscoveredTarget(mappingOf(h.head), m.Node)
		if err == nil {
			err = checkTargetsAgainst([]model.StaticTarget{*t}, h.config)
		}
		result = discoveryCheck{target: t, err: err}
	}
	h.now.targets[string(text)] = result
	if result.err == nil {
		h.results[m] = result.target
	}
	return result.err
}

// ruleEvaluation is the last evaluation of the file's rules, for the
// self-metrics and the status page, with what the observers found.
type ruleEvaluation struct {
	evaluation *discovery.Evaluation
	endpoints  map[string][]discovery.Endpoint
}

// endpointsOf are the endpoints each observer of f last found, by name; an
// observer that has not answered has none.
func endpointsOf(f *model.StaticTargetFile, found map[string][]discovery.Target) map[string][]discovery.Endpoint {
	out := map[string][]discovery.Endpoint{}
	for i := range f.Observers {
		o := &f.Observers[i]
		// An answer of another format, as of a build before, is none.
		out[o.Name], _ = discovery.EndpointsOf(found[observerSourceKey(o)])
	}
	return out
}

// expandRules adds to out the targets f's rules make of what the observers
// found, after out's own, and returns what each rule made and the
// sentences of what was left out. checks and now are as expandDiscovered's.
func expandRules(f, out *model.StaticTargetFile, found map[string][]discovery.Target, c *model.Config, checks, now discoveryChecks, trace *discovery.Trace) (*ruleEvaluation, []string) {
	fr, ok := f.Rules.(*fileRules)
	if !ok || discovery.Rules == nil {
		return nil, nil
	}
	host := &ruleHost{head: fr.head, config: c, taken: map[string]bool{}, checks: checks, now: now, results: map[*discovery.Made]*model.StaticTarget{}}
	for _, t := range out.Targets {
		host.taken[t.Name] = true
	}
	endpoints := endpointsOf(f, found)
	ev := fr.set.Evaluate(endpoints, host, map[string]bool{}, trace)
	for _, r := range ev.Rules {
		for _, m := range r.Made {
			out.Targets = append(out.Targets, *host.results[m])
		}
	}
	skipped := discovery.LeftOut(ev, "rule")
	return &ruleEvaluation{evaluation: ev, endpoints: endpoints}, skipped
}

// takePending is the rules' evaluation that made f, nil when f was made by
// none (a file without rules, or one put in force without discovered).
func (m *Manager) takePending(f *model.StaticTargetFile) *ruleEvaluation {
	m.discovery.mu.Lock()
	defer m.discovery.mu.Unlock()
	if m.discovery.pendingFile != f {
		m.discovery.leftOut = nil
		return nil
	}
	ev := m.discovery.pending
	m.discovery.leftOut = m.discovery.pendingLeftOut
	m.discovery.pendingFile, m.discovery.pending, m.discovery.pendingLeftOut = nil, nil, nil
	return ev
}

// noteRules keeps the rules' last evaluation, counts their failures, and
// logs each target a rule makes that it did not before, and each it no
// longer makes. reloadMu is held.
func (m *Manager) noteRules(ev *ruleEvaluation) {
	m.discovery.mu.Lock()
	before := m.discovery.rules
	m.discovery.rules = ev
	if m.discovery.ruleErrors == nil {
		m.discovery.ruleErrors = map[string]uint64{}
	}
	if ev != nil {
		for _, r := range ev.evaluation.Rules {
			m.discovery.ruleErrors[r.Name] += r.Errors
		}
	}
	m.discovery.mu.Unlock()
	if ev == nil {
		return
	}
	old := map[string]string{}
	if before != nil {
		for _, r := range before.evaluation.Rules {
			for _, made := range r.Made {
				old[made.Name] = r.Name
			}
		}
	}
	now := map[string]bool{}
	for _, r := range ev.evaluation.Rules {
		for _, made := range r.Made {
			now[made.Name] = true
			if _, had := old[made.Name]; !had {
				m.logger.Info("discovery rule made a target", "rule", r.Name, "target", made.Name, "endpoint", made.Endpoint, "address", fetch.RedactText(made.Target))
			}
		}
	}
	for _, name := range model.SortedKeys(old) {
		if !now[name] {
			m.logger.Info("discovery rule no longer makes a target", "rule", old[name], "target", name)
		}
	}
}

// ruleMetricsLocked renders the observers' and the rules' families, one
// family at a time. discovery.mu is held.
func (m *Manager) ruleMetricsLocked(observers []*discoverySourceState) []model.Metric {
	var endpoints []model.Metric
	for _, s := range observers {
		name := s.source.Name
		// By type, as the last evaluation of the rules read them; a dns_sd
		// observer, whose endpoints are of one type, counts 0 of it before
		// it has answered.
		byType := map[string]int{}
		if s.source.DNSSD != nil {
			byType[discovery.EndpointTypeDNS] = 0
		}
		if m.discovery.rules != nil {
			for _, e := range m.discovery.rules.endpoints[name] {
				byType[e.Type]++
			}
		}
		for _, typ := range model.SortedKeys(byType) {
			endpoints = append(endpoints, discoveryMetric("http_exporter_observer_endpoints", model.GaugeMetricType, float64(byType[typ]), "observer", name, "type", typ))
		}
	}
	refreshes, last := sourceFamilies(observers, "http_exporter_observer_", func(s *discoverySourceState) []string {
		return []string{"observer", s.source.Name}
	})
	out := append(append(endpoints, refreshes...), last...)
	if m.discovery.rules == nil {
		return out
	}
	for _, f := range discovery.RuleFamilies(m.discovery.rules.evaluation.Rules, m.discovery.ruleErrors) {
		kind := model.GaugeMetricType
		if f.Kind == "counter" {
			kind = model.CounterMetricType
		}
		for _, sample := range f.Samples {
			l := map[string]string{}
			for i := 0; i+1 < len(sample.Labels); i += 2 {
				l[sample.Labels[i]] = sample.Labels[i+1]
			}
			out = append(out, model.Metric{Name: "http_exporter_" + f.Name, Help: f.Help, Type: kind, Value: sample.Value, Labels: l})
		}
	}
	return out
}

// RulesStatus is the rules of the static target file in force, for the
// pages: as of their last evaluation, or, before one, of nothing.
func (m *Manager) RulesStatus() []discovery.RuleStatus {
	m.discovery.mu.Lock()
	defer m.discovery.mu.Unlock()
	var rules []discovery.RuleStatus
	if m.discovery.rules != nil {
		for _, r := range m.discovery.rules.evaluation.Rules {
			rules = append(rules, discovery.StatusOf(r, m.discovery.ruleErrors[r.Name]))
		}
		return rules
	}
	if f := m.StaticTargetFile(); f != nil {
		if fr, ok := f.Rules.(*fileRules); ok {
			for _, name := range fr.set.Names() {
				rules = append(rules, discovery.RuleStatus{Name: name, File: discovery.FileStatic, Observers: fr.set.ObserversOf(name)})
			}
		}
	}
	return rules
}

// readBy are the rules that read each observer, by observer name, in file
// order.
func (fr *fileRules) readBy() map[string][]string {
	out := map[string][]string{}
	for _, name := range fr.set.Names() {
		for _, o := range fr.set.ObserversOf(name) {
			out[o] = append(out[o], name)
		}
	}
	return out
}

// ExplainRule says what the rule made of the endpoint of the key, at the
// observers' last answers, line by line; ok is false when the file in force
// has no such rule.
func (m *Manager) ExplainRule(rule, key string) ([]string, bool) {
	m.reloadMu.Lock()
	defer m.reloadMu.Unlock()
	c, f := m.InForce()
	if f == nil || discovery.Rules == nil {
		return nil, false
	}
	if _, ok := f.Rules.(*fileRules); !ok {
		return nil, false
	}
	found := map[string][]discovery.Target{}
	m.discovery.mu.Lock()
	for key, s := range m.discovery.sources {
		if s.answered {
			found[key] = s.found
		}
	}
	checks := m.discovery.checks
	m.discovery.mu.Unlock()
	// The targets before the rules' are those the file writes and those
	// its inline entries make, as discovered makes them. A target the file
	// writes may have a name that begins with a rule's and _, and still
	// takes its name from that rule's target.
	out, _, _ := expandDiscovered(f, found, c, checks)
	trace := &discovery.Trace{Rule: rule, Key: key}
	expandRules(f, out, found, c, checks, discoveryChecks{targets: map[string]discoveryCheck{}}, trace)
	return trace.Lines, trace.Known
}
