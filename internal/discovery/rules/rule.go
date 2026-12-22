package rules

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/itchyny/gojq"
	"gopkg.in/yaml.v3"
)

// A rule is a discovered_targets entry, or a probe job, that names
// observers: it makes a target of each endpoint of theirs that it matches.
// It matches by exactly one of match (match.go), when (when.go) and
// from_annotations (annotations.go). Its target is target_template filled
// with the endpoint's fields ({{endpoint.address}} when left out), and the
// values of its labels and params, and its request's strings, may hold
// placeholders too (template.go). Its other keys are the static target's,
// or the probe job's, as written.

// The keys a rule reads itself. Every other key of a discovered_targets
// rule is the static target's, and of a probe job rule the job's.
const (
	keyName               = "name"
	keyObservers          = discovery.ObserversKey
	keyMatch              = "match"
	keyWhen               = "when"
	keyFromAnnotations    = "from_annotations"
	keyTargetTemplate     = "target_template"
	keyLabelsFromEndpoint = "labels_from_endpoint"
	keyExclusive          = "exclusive"
	keyMaxTargets         = "max_targets"
	keyShardKey           = "shard_key"
	keyWeight             = "weight"
	keyWeightTemplate     = "weight_template"
	keyLabels             = "labels"
	keyParams             = "params"
	keyRequest            = "request"
	keyCollector          = "collector"
	keyInterval           = "interval"
)

// The values of shard_key a rule takes beside a static target's and a probe
// job's own.
const (
	ShardKeyEndpoint = "endpoint"
	shardKeyAddress  = "address"
	shardKeyTarget   = "target"
)

// rule is a rule as read and checked.
type rule struct {
	name      string
	observers []string
	// shapes are the endpoints the rule can see: its observers', of the
	// types its match allows.
	shapes []shape

	match       *matcher
	when        *gojq.Code
	annotations *annotationRule

	target         *template
	labels, params map[string]*template
	// request is a discovered_targets rule's request, its strings filled
	// for each endpoint by requestTemplates, which holds each of its scalars
	// that has a placeholder, and keys its other keys, as written.
	request          *yaml.Node
	requestTemplates map[*yaml.Node]*template
	keys             []*yaml.Node

	labelsFromEndpoint, exclusive bool
	maxTargets                    int
	shardKey                      string
	weight                        float64
	hasWeight                     bool
	weightTemplate                *template
}

// ruleName is a rule's name: the names of its targets begin with it.
var ruleName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// readRule reads one rule's mapping.
func readRule(node *yaml.Node, o *discovery.RuleOptions) (*rule, error) {
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("it is not a mapping")
	}
	r := &rule{maxTargets: o.DefaultMaxTargets}
	values := map[string]*yaml.Node{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		switch key {
		case keyName, keyObservers, keyMatch, keyWhen, keyFromAnnotations, keyTargetTemplate, keyLabelsFromEndpoint,
			keyExclusive, keyMaxTargets, keyShardKey, keyWeightTemplate, keyLabels, keyParams:
			values[key] = value
		case keyWeight:
			if o.Standalone {
				r.keys = append(r.keys, node.Content[i], value)
			} else {
				values[key] = value
			}
		case keyRequest:
			if o.Probe {
				r.keys = append(r.keys, node.Content[i], value)
			} else {
				r.request = value
			}
		default:
			r.keys = append(r.keys, node.Content[i], value)
		}
	}
	if v := values[keyName]; v != nil {
		r.name = v.Value
	}
	if !ruleName.MatchString(r.name) {
		return nil, fmt.Errorf("name %q is required and must be letters, digits and underscores, not starting with a digit: each target is named <name>_<endpoint key>", r.name)
	}
	if err := r.read(values, o); err != nil {
		return nil, fmt.Errorf("rule %q: %w", r.name, err)
	}
	return r, nil
}

func (r *rule) read(values map[string]*yaml.Node, o *discovery.RuleOptions) error {
	if err := r.readObservers(values[keyObservers], o); err != nil {
		return err
	}
	chosen := 0
	for _, k := range []string{keyMatch, keyWhen, keyFromAnnotations} {
		if values[k] != nil {
			chosen++
		}
	}
	if chosen != 1 {
		return errors.New("a rule must have exactly one of match, when and from_annotations")
	}
	var err error
	switch {
	case values[keyMatch] != nil:
		if r.match, err = readMatch(values[keyMatch]); err != nil {
			return err
		}
		if types := r.match.types(); types != nil {
			r.shapes = slices.DeleteFunc(r.shapes, func(s shape) bool { return !slices.Contains(types, s.typ) })
			if len(r.shapes) == 0 {
				return fmt.Errorf("match type %v is no type of endpoint its observers find", types)
			}
		}
		for _, c := range r.match.conditions {
			if err := r.defined("match", c.path); err != nil {
				return err
			}
		}
		// An endpoint without a field the match names never matches, so
		// the rule sees only the endpoints that have them all.
		r.shapes = slices.DeleteFunc(r.shapes, func(s shape) bool {
			return slices.ContainsFunc(r.match.conditions, func(c condition) bool {
				_, isOwn := own(&discovery.Endpoint{}, c.path)
				return !isOwn && !s.defines(c.path)
			})
		})
		if len(r.shapes) == 0 {
			return errors.New("match names fields that no one type of endpoint of its observers has all of, so it matches nothing")
		}
	case values[keyWhen] != nil:
		if values[keyWhen].Kind != yaml.ScalarNode {
			return errors.New("when must be a jq program")
		}
		if r.when, err = compileWhen(values[keyWhen].Value); err != nil {
			return err
		}
	default:
		if err := r.readAnnotations(values, o); err != nil {
			return err
		}
	}
	if err := r.readTemplates(values, o); err != nil {
		return err
	}
	if err := r.readSettings(values, o); err != nil {
		return err
	}
	return r.checkPlaceholders(o)
}

func (r *rule) readObservers(node *yaml.Node, o *discovery.RuleOptions) error {
	if node == nil || node.Kind != yaml.SequenceNode || len(node.Content) == 0 {
		return errors.New("observers must list the observers whose endpoints the rule reads")
	}
	for _, item := range node.Content {
		name := item.Value
		if slices.Contains(r.observers, name) {
			return fmt.Errorf("observers names %q twice", name)
		}
		i := slices.IndexFunc(o.Observers, func(ob discovery.Observer) bool { return ob.Name == name })
		if i < 0 {
			return fmt.Errorf("observers names %q, which is no observer of the file", name)
		}
		r.observers = append(r.observers, name)
		r.shapes = append(r.shapes, shapesOf(o.Observers[i])...)
	}
	return nil
}

func (r *rule) readAnnotations(values map[string]*yaml.Node, o *discovery.RuleOptions) error {
	r.annotations = &annotationRule{}
	if err := discovery.DecodeStrict(values[keyFromAnnotations], r.annotations); err != nil {
		return fmt.Errorf("from_annotations: %w", err)
	}
	if err := r.annotations.check(o); err != nil {
		return err
	}
	r.shapes = slices.DeleteFunc(r.shapes, func(s shape) bool { return s.typ != TypePod && s.typ != TypeService })
	if len(r.shapes) == 0 {
		return errors.New("from_annotations reads the annotations of pods and services, but none of the rule's observers is a kubernetes observer of the pod or service role")
	}
	if values[keyTargetTemplate] != nil {
		return errors.New("target_template is set, but a from_annotations target is the endpoint's own host and port")
	}
	for i := 0; i+1 < len(r.keys); i += 2 {
		if r.keys[i].Value == keyCollector {
			return errors.New("collector is set, but a from_annotations target's collector is the one its annotations name, of from_annotations collectors")
		}
	}
	return nil
}

func (r *rule) readTemplates(values map[string]*yaml.Node, o *discovery.RuleOptions) error {
	var err error
	if r.annotations == nil {
		text := "{{endpoint.address}}"
		if v := values[keyTargetTemplate]; v != nil {
			text = v.Value
		}
		if strings.Contains(text, discovery.AddressPlaceholder) {
			return fmt.Errorf("target_template %q holds %s, an inline discovery's placeholder; a rule's is {{endpoint.address}}", text, discovery.AddressPlaceholder)
		}
		if r.target, err = parseTemplate(text); err != nil {
			return fmt.Errorf("target_template: %w", err)
		}
	}
	if r.labels, err = templateMap(values[keyLabels], keyLabels); err != nil {
		return err
	}
	if r.params, err = templateMap(values[keyParams], keyParams); err != nil {
		return err
	}
	if r.request != nil {
		r.requestTemplates = map[*yaml.Node]*template{}
		if err := walkScalarNodes(r.request, func(n *yaml.Node) error {
			if !hasPlaceholder(n.Value) {
				return nil
			}
			t, err := parseTemplate(n.Value)
			r.requestTemplates[n] = t
			return err
		}); err != nil {
			return fmt.Errorf("request: %w", err)
		}
	}
	if v := values[keyWeightTemplate]; v != nil && !o.Standalone {
		if r.weightTemplate, err = parseTemplate(v.Value); err != nil {
			return fmt.Errorf("weight_template: %w", err)
		}
	}
	return nil
}

// templateMap reads a mapping of names to templates, labels or params.
func templateMap(node *yaml.Node, what string) (map[string]*template, error) {
	if node == nil {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of names to values", what)
	}
	out := map[string]*template{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		name, value := node.Content[i].Value, node.Content[i+1]
		if value.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("%s %s must be a value", what, name)
		}
		t, err := parseTemplate(value.Value)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", what, name, err)
		}
		out[name] = t
	}
	return out, nil
}

func (r *rule) readSettings(values map[string]*yaml.Node, o *discovery.RuleOptions) error {
	for _, k := range []string{keyLabelsFromEndpoint, keyExclusive} {
		v := values[k]
		if v == nil {
			continue
		}
		b, err := strconv.ParseBool(v.Value)
		if err != nil || v.Kind != yaml.ScalarNode {
			return fmt.Errorf("%s must be true or false", k)
		}
		if k == keyExclusive {
			r.exclusive = b
		} else {
			r.labelsFromEndpoint = b
		}
	}
	if v := values[keyMaxTargets]; v != nil {
		n, err := strconv.Atoi(v.Value)
		if err != nil || n <= 0 {
			return fmt.Errorf("max_targets %q must be a positive whole number", v.Value)
		}
		r.maxTargets = n
	}
	if v := values[keyShardKey]; v != nil && !o.Standalone {
		r.shardKey = v.Value
		allowed := []string{"", shardKeyAddress, ShardKeyEndpoint}
		if o.Probe {
			allowed = append(allowed, shardKeyTarget)
		}
		if !slices.Contains(allowed, r.shardKey) {
			return fmt.Errorf("shard_key %q is none of %s; leave it out to allocate each target by its name", r.shardKey, strings.Join(allowed[1:], ", "))
		}
	}
	if v := values[keyWeight]; v != nil {
		w, err := strconv.ParseFloat(v.Value, 64)
		if err != nil || !(w > 0) {
			return fmt.Errorf("weight %q must be a positive number", v.Value)
		}
		r.weight, r.hasWeight = w, true
	}
	return nil
}

// checkPlaceholders refuses a placeholder anywhere a rule does not fill
// one, and one that reads a field none of the rule's endpoints has.
func (r *rule) checkPlaceholders(o *discovery.RuleOptions) error {
	for i := 0; i+1 < len(r.keys); i += 2 {
		key := r.keys[i].Value
		if err := walkScalars(r.keys[i+1], func(s string) error {
			if hasPlaceholder(s) {
				where := "target_template, labels, params and request"
				if o.Probe {
					where = "target_template, labels and params"
				}
				return fmt.Errorf("%s holds an endpoint placeholder, which a rule fills only in %s", key, where)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	var templates []*template
	if r.target != nil {
		templates = append(templates, r.target)
	}
	if r.weightTemplate != nil {
		templates = append(templates, r.weightTemplate)
	}
	for _, m := range []map[string]*template{r.labels, r.params} {
		for _, name := range model.SortedKeys(m) {
			templates = append(templates, m[name])
		}
	}
	if r.request != nil {
		// In the request's order, so the first placeholder refused is the
		// first written.
		_ = walkScalarNodes(r.request, func(n *yaml.Node) error {
			if t := r.requestTemplates[n]; t != nil {
				templates = append(templates, t)
			}
			return nil
		})
	}
	for _, t := range templates {
		all, _ := t.paths()
		for _, path := range all {
			if err := r.defined("placeholder {{endpoint."+path+"}}", path); err != nil {
				return err
			}
		}
	}
	return nil
}

// defined refuses a path that no endpoint the rule can see has.
func (r *rule) defined(what, path string) error {
	if path == "type" || path == "key" || path == "observer" {
		return nil
	}
	for _, s := range r.shapes {
		if s.defines(path) {
			return nil
		}
	}
	types := []string{}
	for _, s := range r.shapes {
		if !slices.Contains(types, s.typ) {
			types = append(types, s.typ)
		}
	}
	return fmt.Errorf("%s reads %s, which no endpoint of the rule's observers has (of type %s); see the fields of each type in docs/DISCOVERY-RULES.md", what, path, strings.Join(types, ", "))
}

// walkScalars calls f with every scalar's value under node.
func walkScalars(node *yaml.Node, f func(string) error) error {
	return walkScalarNodes(node, func(n *yaml.Node) error { return f(n.Value) })
}

// walkScalarNodes calls f with each scalar node of node, in order, until
// one fails.
func walkScalarNodes(node *yaml.Node, f func(*yaml.Node) error) error {
	if node.Kind == yaml.ScalarNode {
		return f(node)
	}
	for _, c := range node.Content {
		if err := walkScalarNodes(c, f); err != nil {
			return err
		}
	}
	return nil
}
