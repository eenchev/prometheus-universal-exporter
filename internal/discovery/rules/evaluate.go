package rules

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// ruleSet is the rules of one file, in file order.
type ruleSet struct {
	rules []*rule
	opts  discovery.RuleOptions
}

func (s *ruleSet) Names() []string {
	out := make([]string, len(s.rules))
	for i, r := range s.rules {
		out[i] = r.name
	}
	return out
}

func (s *ruleSet) ObserversOf(rule string) []string {
	for _, r := range s.rules {
		if r.name == rule {
			return slices.Clone(r.observers)
		}
	}
	return nil
}

func (s *ruleSet) Observers() []string {
	var out []string
	for _, r := range s.rules {
		for _, o := range r.observers {
			if !slices.Contains(out, o) {
				out = append(out, o)
			}
		}
	}
	return out
}

// tracer is told what a rule makes of one endpoint, line by line, for
// Explain.
type tracer struct {
	rule, key string
	lines     []string
	seen      bool
}

func (t *tracer) on(r *rule, e *discovery.Endpoint) bool {
	return t != nil && r.name == t.rule && e.Key == t.key
}

func (t *tracer) say(format string, args ...any) {
	t.lines = append(t.lines, fetch.RedactText(fmt.Sprintf(format, args...)))
}

func (s *ruleSet) Evaluate(endpoints map[string][]discovery.Endpoint, host discovery.Host, claimed map[string]bool, trace *discovery.Trace) *discovery.Evaluation {
	if trace == nil || trace.Known || !slices.Contains(s.Names(), trace.Rule) {
		return s.evaluate(endpoints, host, claimed, nil)
	}
	t := &tracer{rule: trace.Rule, key: trace.Key}
	ev := s.evaluate(endpoints, host, claimed, t)
	if !t.seen {
		t.say("none of the rule's observers has an endpoint of the key %q", trace.Key)
	}
	trace.Lines, trace.Known = t.lines, true
	return ev
}

// evaluate makes the rules' targets: each rule in file order, each of its
// observers in the order it lists them, each endpoint in key order. So the
// same endpoints and files make the same targets, whatever order the
// endpoints came in.
func (s *ruleSet) evaluate(endpoints map[string][]discovery.Endpoint, host discovery.Host, claimed map[string]bool, t *tracer) *discovery.Evaluation {
	out := &discovery.Evaluation{}
	collectorOf := s.opts.Collector
	if h, ok := host.(discovery.CollectorHost); ok {
		collectorOf = h.Collector
	}
	for _, r := range s.rules {
		o := &discovery.RuleOutcome{Name: r.name, File: discovery.FileOf(s.opts.Probe), Observers: r.observers, Skipped: map[string]int{}}
		out.Rules = append(out.Rules, o)
		names := map[string]bool{}
		var mine []string
		// targetOf are the targets made, by their endpoints' keys.
		targetOf := map[string]string{}
		for _, observer := range r.observers {
			list := slices.Clone(endpoints[observer])
			slices.SortFunc(list, func(a, b discovery.Endpoint) int { return strings.Compare(a.Key, b.Key) })
			for i := range list {
				e := &list[i]
				tracing := t.on(r, e)
				if tracing {
					t.seen = true
					t.say("observer %s has the endpoint %s, of type %s", observer, e.Key, e.Type)
				}
				matched, why, err := r.matches(e, collectorOf)
				switch {
				case err != nil:
					o.Errors++
					o.LastError = fetch.RedactText(fmt.Sprintf("endpoint %s: %v", e.Key, err))
					if tracing {
						t.say("the rule failed on it: %v", err)
					}
					continue
				case !matched:
					if tracing {
						t.say("the rule does not match it: %s", why)
					}
					continue
				}
				o.Matched++
				id := observer + "\x00" + e.Key
				if claimed[id] {
					o.Skipped[discovery.SkipExclusive]++
					if tracing {
						t.say("the rule matches it, but an exclusive rule before it took it")
					}
					continue
				}
				mine = append(mine, id)
				if tcp, other := samePortOverTCP(e.Key); other && targetOf[tcp] != "" {
					// The port over TCP, whose key sorts before, is this
					// target already, unless the rule tells the two apart.
					if m, err := r.fill(e, observer, s.opts.Probe, collectorOf, lookup); err == nil && m.Target == targetOf[tcp] {
						o.Matched--
						if tracing {
							t.say("the rule matches it, but made the target %s of the same port over TCP already", m.Target)
						}
						continue
					}
				}
				reason, m, err := s.make(r, e, observer, host, collectorOf, names, len(o.Made))
				if reason != "" {
					o.Skipped[reason]++
					if tracing {
						t.say("the rule matches it but makes no target (%s): %v", reason, err)
					}
					continue
				}
				targetOf[e.Key] = m.Target
				names[m.Name] = true
				o.Made = append(o.Made, m)
				if tracing {
					t.say("the rule matches it and makes the target %s, of %s", m.Name, m.Target)
				}
			}
		}
		if r.exclusive {
			for _, id := range mine {
				claimed[id] = true
			}
		}
	}
	return out
}

// matches says whether the rule matches the endpoint, why not when it does
// not, and the error its when or from_annotations failed with.
func (r *rule) matches(e *discovery.Endpoint, collectorOf func(string) (string, bool)) (bool, string, error) {
	switch {
	case r.match != nil:
		ok, why := r.match.matches(e)
		return ok, why, nil
	case r.when != nil:
		ok, err := runWhen(r.when, document(e))
		if err != nil {
			return false, "", fmt.Errorf("when: %w", err)
		}
		return ok, "its when program is not true of it", nil
	}
	if e.Type != TypePod && e.Type != TypeService {
		return false, "from_annotations reads pods and services alone", nil
	}
	if _, err := r.annotations.read(e, collectorOf); err != nil {
		if errors.Is(err, errNotAsked) {
			return false, "its annotations do not ask to be scraped, or ask for another port", nil
		}
		return false, "", err
	}
	return true, "", nil
}

// make makes the target of an endpoint the rule matched, the rule having
// made made targets of the evaluation so far: the reason it made none and
// why, or the target.
func (s *ruleSet) make(r *rule, e *discovery.Endpoint, observer string, host discovery.Host, collectorOf func(string) (string, bool), names map[string]bool, made int) (string, *discovery.Made, error) {
	m, err := r.fill(e, observer, s.opts.Probe, collectorOf, lookup)
	if err != nil {
		if errors.Is(err, errUnfilled) {
			return discovery.SkipUnfilled, nil, err
		}
		return discovery.SkipRefused, nil, err
	}
	if err := host.Check(m); err != nil {
		return discovery.SkipRefused, nil, err
	}
	if names[m.Name] || host.Written(m.Name) {
		return discovery.SkipNameClash, nil, fmt.Errorf("another target is named %s", m.Name)
	}
	if made >= r.maxTargets {
		return discovery.SkipOverBound, nil, fmt.Errorf("the rule made max_targets, %d, already", r.maxTargets)
	}
	return "", m, nil
}

// parts are a made target's parts before they are put together.
type parts struct {
	target, collector, interval string
	labels, params              map[string]string
	request                     []*yaml.Node
}

// endpointLabels are the labels labels_from_endpoint adds, and the fields
// they are read from, the first one an endpoint has.
var endpointLabels = []struct {
	label  string
	fields []string
}{
	{"namespace", []string{"namespace"}},
	{"pod", []string{"pod.name"}},
	{"container", []string{"container"}},
	{"node", []string{"node", "node.name"}},
	{"service", []string{"service.name"}},
}

// fill makes the rule's target of the endpoint, reading its fields with
// get. An errUnfilled says a placeholder needed a field the endpoint lacks.
func (r *rule) fill(e *discovery.Endpoint, observer string, probe bool, collectorOf func(string) (string, bool), get func(*discovery.Endpoint, string) (string, bool)) (*discovery.Made, error) {
	field := func(path string) (string, bool) {
		if v, ok := own(e, path); ok {
			return v, true
		}
		return get(e, path)
	}
	p := &parts{labels: map[string]string{}, params: map[string]string{}}
	if r.annotations != nil {
		s, err := r.annotations.read(e, collectorOf)
		if err != nil {
			return nil, err
		}
		s.apply(e, probe, p)
	} else {
		var err error
		if p.target, err = r.target.fill(field); err != nil {
			return nil, err
		}
	}
	if r.labelsFromEndpoint {
		for _, l := range endpointLabels {
			for _, f := range l.fields {
				if v, ok := field(f); ok && v != "" {
					p.labels[l.label] = v
					break
				}
			}
		}
	}
	for _, m := range []struct {
		from      map[string]*template
		to        map[string]string
		keepGiven bool
	}{{r.labels, p.labels, false}, {r.params, p.params, true}} {
		for _, name := range model.SortedKeys(m.from) {
			if _, set := m.to[name]; set && m.keepGiven {
				// A parameter an annotation gives wins.
				continue
			}
			v, err := m.from[name].fill(field)
			if err != nil {
				return nil, err
			}
			m.to[name] = v
		}
	}
	m := &discovery.Made{Rule: r.name, Endpoint: e.Key, Observer: observer, Name: discovery.Name(r.name, e.Key), Target: p.target}
	switch r.shardKey {
	case ShardKeyEndpoint:
		m.ShardKey = shardKeyOf(e.Key)
	case shardKeyAddress:
		if !probe {
			m.ShardKey, _ = field("address")
		}
	}
	m.Weight, m.HasWeight = r.weight, r.hasWeight
	if r.weightTemplate != nil {
		if text, err := r.weightTemplate.fill(field); err == nil {
			if w, err := strconv.ParseFloat(text, 64); err == nil && w > 0 {
				m.Weight, m.HasWeight = w, true
			}
		}
	}
	if probe {
		m.Labels, m.Params, m.Collector = p.labels, p.params, p.collector
		return m, nil
	}
	node, err := r.node(m.Name, p, field)
	if err != nil {
		return nil, err
	}
	m.Node = node
	return m, nil
}

// node is a discovered_targets rule's static target: its name and target,
// its collector and interval when annotations gave them, its labels and
// params, its request with its strings filled, and the rule's other keys.
func (r *rule) node(name string, p *parts, field func(string) (string, bool)) (*yaml.Node, error) {
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{scalar("name"), scalar(name), scalar("target"), scalar(p.target)}}
	if p.collector != "" {
		n.Content = append(n.Content, scalar(keyCollector), scalar(p.collector))
	}
	interval := p.interval
	for i := 0; i+1 < len(r.keys); i += 2 {
		if interval != "" && r.keys[i].Value == keyInterval {
			continue
		}
		n.Content = append(n.Content, r.keys[i], r.keys[i+1])
	}
	if interval != "" {
		n.Content = append(n.Content, scalar(keyInterval), scalar(interval))
	}
	for _, m := range []struct {
		key    string
		values map[string]string
	}{{keyLabels, p.labels}, {keyParams, p.params}} {
		if len(m.values) == 0 {
			continue
		}
		mapping := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, k := range model.SortedKeys(m.values) {
			mapping.Content = append(mapping.Content, scalar(k), scalar(m.values[k]))
		}
		n.Content = append(n.Content, scalar(m.key), mapping)
	}
	if r.request != nil || len(p.request) > 0 {
		request := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if r.request != nil {
			filled, err := fillNode(r.request, r.requestTemplates, field)
			if err != nil {
				return nil, err
			}
			if filled.Kind != yaml.MappingNode {
				return nil, errors.New("request is not a mapping")
			}
			request = filled
		}
		for i := 0; i+1 < len(p.request); i += 2 {
			kept := request.Content[:0]
			for j := 0; j+1 < len(request.Content); j += 2 {
				if request.Content[j].Value != p.request[i].Value {
					kept = append(kept, request.Content[j], request.Content[j+1])
				}
			}
			request.Content = append(kept, p.request[i], p.request[i+1])
		}
		n.Content = append(n.Content, scalar(keyRequest), request)
	}
	return n, nil
}

// fillNode is a copy of node with each scalar of templates filled.
func fillNode(node *yaml.Node, templates map[*yaml.Node]*template, field func(string) (string, bool)) (*yaml.Node, error) {
	cp := *node
	if node.Kind == yaml.ScalarNode {
		t := templates[node]
		if t == nil {
			return &cp, nil
		}
		var err error
		if cp.Value, err = t.fill(field); err != nil {
			return nil, err
		}
		cp.Tag, cp.Style = "!!str", 0
		return &cp, nil
	}
	cp.Content = make([]*yaml.Node, len(node.Content))
	for i, c := range node.Content {
		filled, err := fillNode(c, templates, field)
		if err != nil {
			return nil, err
		}
		cp.Content[i] = filled
	}
	return &cp, nil
}
