package allocator

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/allocapi"
	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// discoveredEntry is a discovered_targets entry of the static target file:
// a static target written once for every target its discovery finds.
type discoveredEntry struct {
	// name is the entry's name, which each of its targets' names begins
	// with.
	name string
	// template is target_template, and byAddress says shard_key: address.
	template  string
	byAddress bool
	discovery []DiscoveryConfig
	// keys are the entry's other keys and their values, every target's;
	// labels are its labels, which win over a discovered target's.
	keys   []*yaml.Node
	labels map[string]string
	// weight is every target's weight, in thousandths, and weightLabel
	// the discovered label a target's own weight is read from, when set.
	weight      int64
	weightLabel string
}

// sampleOf is what stands for a discovered address of sources when their
// entry is checked at load (discovery.SampleOf).
func sampleOf(sources []DiscoveryConfig) string {
	plain := make([]model.DiscoverySource, len(sources))
	for i := range sources {
		plain[i] = sources[i].DiscoverySource
	}
	return discovery.SampleOf(plain)
}

// targetName is a static target's name (config's targetNameRE).
var targetName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// readDiscoveredEntries reads and checks the discovered_targets entries.
// Each entry is checked as a static target of the file, with head as its
// top-level keys and sampleOf its sources in place of a discovered address. So
// whatever the entry writes is checked at load. Only the target and the
// labels of a discovered target are left to check when it is found.
func readDiscoveredEntries(list *yaml.Node, head []*yaml.Node, conf *model.Config, base string, defaultRefresh time.Duration, defaultWeight int64) ([]*discoveredEntry, error) {
	if list.Kind != yaml.SequenceNode || len(list.Content) == 0 {
		return nil, fmt.Errorf("%s must be a list of entries, each a static target with discovery", config.DiscoveredTargetsKey)
	}
	var out []*discoveredEntry
	var names []string
	for i, node := range list.Content {
		e, err := readDiscoveredEntry(node, head, conf, base, defaultRefresh, defaultWeight)
		if err != nil {
			return nil, fmt.Errorf("%s entry %d: %w", config.DiscoveredTargetsKey, i, err)
		}
		out = append(out, e)
		names = append(names, e.name)
	}
	if err := discovery.CheckEntryNames(names); err != nil {
		return nil, err
	}
	return out, nil
}

func readDiscoveredEntry(node *yaml.Node, head []*yaml.Node, conf *model.Config, base string, defaultRefresh time.Duration, defaultWeight int64) (*discoveredEntry, error) {
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("it is not a mapping")
	}
	e := &discoveredEntry{weight: defaultWeight}
	var shardKey string
	var sources, weight *yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		switch key.Value {
		case "name":
			e.name = value.Value
		case weightKey:
			weight = value
		case weightLabelKey:
			e.weightLabel = value.Value
		case "target_template":
			e.template = value.Value
		case "shard_key":
			shardKey = value.Value
		case "discovery":
			sources = value
		case "target":
			return nil, errors.New("target is set, but an entry's targets are the ones its discovery finds; write target_template to make a target of each discovered address")
		default:
			e.keys = append(e.keys, key, value)
		}
	}
	if !targetName.MatchString(e.name) {
		return nil, fmt.Errorf("name %q is required and must be letters, digits and underscores, not starting with a digit: each discovered target is named <name>_<address>", e.name)
	}
	if sources == nil {
		return nil, fmt.Errorf("entry %q has no discovery; a target of its own belongs under targets", e.name)
	}
	if weight != nil {
		w, err := nodeWeight(weight, fmt.Sprintf("entry %q weight", e.name))
		if err != nil {
			return nil, err
		}
		e.weight = w
	}
	if e.weightLabel != "" && !model.ValidLabelName(e.weightLabel) {
		return nil, fmt.Errorf("entry %q weight_label %q is not a label name; name the discovered label a target's weight is read from, such as __meta_pue_weight", e.name, e.weightLabel)
	}
	if err := discovery.DecodeStrict(sources, &e.discovery); err != nil {
		return nil, fmt.Errorf("entry %q discovery: %w", e.name, err)
	}
	if len(e.discovery) == 0 {
		return nil, fmt.Errorf("entry %q discovery must not be empty", e.name)
	}
	if err := checkDiscovery(e.discovery, base, defaultRefresh); err != nil {
		return nil, fmt.Errorf("entry %q: %w", e.name, err)
	}
	if err := discovery.CheckTemplate(e.template); err != nil {
		return nil, fmt.Errorf("entry %q: %w", e.name, err)
	}
	switch shardKey {
	case "":
	case ShardKeyAddress:
		e.byAddress = true
	default:
		return nil, fmt.Errorf("entry %q shard_key %q is not %s; leave it out to allocate each target by its name", e.name, shardKey, ShardKeyAddress)
	}
	sample := sampleOf(e.discovery)
	t, err := config.CheckDiscoveredTarget(head, config.DiscoveredTargetNode(e.keys, e.name, discovery.FromTemplate(e.template, sample), nil))
	if err == nil {
		var checked model.StaticTarget
		checked, sample = config.DiscoverySample(*t, e.template, sample, conf)
		err = config.ValidateStaticTargetsAgainst(&model.StaticTargetFile{Targets: []model.StaticTarget{checked}}, conf)
	}
	if err != nil {
		return nil, fmt.Errorf("entry %q, checked with the address %s in place of a discovered one: %w", e.name, sample, err)
	}
	e.labels = t.Labels
	return e, nil
}

// sourceSpec is a discovery source of the inputs. It has its key, which stays
// the same while its owner and its configuration do; its kind (probe or
// static); its owner (the probe job or the discovered_targets entry); and the
// owner's weight_label, by which its answers' weights are held (holdWeights).
type sourceSpec struct {
	key, kind, owner string
	cfg              DiscoveryConfig
	weightLabel      string
}

// discoverySources are the discovery sources of the inputs, the probe
// jobs' and then the entries', in file order.
func (in *Inputs) discoverySources() []sourceSpec {
	var out []sourceSpec
	add := func(kind, owner, weightLabel string, list []DiscoveryConfig) {
		for _, d := range list {
			text, _ := json.Marshal(d)
			// A kubernetes observer's role is part of what it is asked.
			out = append(out, sourceSpec{key: kind + "/" + owner + "/" + d.Name + "\x00" + string(text) + "\x00" + weightLabel + "\x00" + d.Role, kind: kind, owner: owner, cfg: d, weightLabel: weightLabel})
		}
	}
	if in.Probes != nil {
		for i := range in.Probes.Jobs {
			add("probe", in.Probes.Jobs[i].Name, in.Probes.Jobs[i].WeightLabel, in.Probes.Jobs[i].Discovery)
		}
	}
	for _, e := range in.entries {
		add("static", e.name, e.weightLabel, e.discovery)
	}
	if in.rules != nil {
		for _, o := range in.rules.observers {
			add(observerKind, o.Name, "", []DiscoveryConfig{o})
		}
	}
	return out
}

// observerKind is the kind of source an observer is.
const observerKind = "observer"

// checkedTarget is a discovered static target as checked: the target loaded
// and its text in a share (renderItem), or why it was refused.
type checkedTarget struct {
	target *model.StaticTarget
	text   string
	err    error
}

// checkTarget checks node, a discovered static target, by check, and writes
// its text.
func checkTarget(node *yaml.Node, check func() (*model.StaticTarget, error)) checkedTarget {
	t, err := check()
	if err != nil {
		return checkedTarget{err: err}
	}
	text, err := renderItem(node)
	return checkedTarget{target: t, text: text, err: err}
}

// checkedKey is what a target of entry is remembered by in the targets
// checked: its name, its target and its labels. The rest of it is the
// entry's, which stays the same for as long as the input files do, and the
// targets checked are forgotten when those change (Reload). Every part is
// written with its length, so no two targets have one key.
func checkedKey(entry, name, target string, labels map[string]string) string {
	b := make([]byte, 0, 256)
	b = append(b, "entry"...)
	for _, part := range []string{entry, name, target} {
		b = appendPart(b, part)
	}
	for _, label := range model.SortedKeys(labels) {
		b = appendPart(appendPart(b, label), labels[label])
	}
	return string(b)
}

// nodeKey is what a target of a discovery rule, which may write any key of a
// static target, is remembered by: everything its text is made from.
func nodeKey(node *yaml.Node) string {
	return string(appendNode(append(make([]byte, 0, 512), "node"...), node))
}

func appendNode(b []byte, n *yaml.Node) []byte {
	b = strconv.AppendUint(append(b, ' '), uint64(n.Kind), 10)
	b = strconv.AppendUint(append(b, ' '), uint64(n.Style), 10)
	for _, part := range []string{n.Tag, n.Value, n.Anchor, n.HeadComment, n.LineComment, n.FootComment} {
		b = appendPart(b, part)
	}
	b = strconv.AppendInt(append(b, ' '), int64(len(n.Content)), 10)
	for _, c := range n.Content {
		b = appendNode(b, c)
	}
	if n.Alias != nil {
		b = appendNode(append(b, '*'), n.Alias)
	}
	return b
}

func appendPart(b []byte, part string) []byte {
	b = strconv.AppendInt(append(b, ' '), int64(len(part)), 10)
	return append(append(b, ':'), part...)
}

// expand is in with the targets that the discovery sources found added.
// found is by source key; a source that has not yet answered has none.
//   - A probe job's discovered target comes after those the job writes and
//     those of the sources before it. One already listed, or that the
//     collector refuses, is left out.
//   - An entry's discovered target is named by discovery.Name. When the file
//     writes a target of that name, it is named <entry>_ and discovery.HashedAddress
//     instead. So its name depends on its entry, its address and the file
//     alone, and stays the same from one discovery to the next.
//   - A target the checks refuse is left out.
//
// skipped says what was left out. checked holds the targets checked before,
// by their checkedKey or nodeKey. The targets checked now are returned in its place, so a
// discovery that changes little checks little.
func (in *Inputs) expand(found sourcesFound, checked map[string]checkedTarget) (out *Inputs, skipped []string, now map[string]checkedTarget) {
	return in.expandTraced(found, checked, nil)
}

// expandTraced is expand, telling trace, when not nil, what its rule makes
// of its endpoint.
func (in *Inputs) expandTraced(found sourcesFound, checked map[string]checkedTarget, trace *discovery.Trace) (out *Inputs, skipped []string, now map[string]checkedTarget) {
	now = map[string]checkedTarget{}
	if len(in.sources) == 0 {
		return in, nil, now
	}
	digest := map[string]string{"files": in.digest}
	for _, s := range in.sources {
		if list, ok := found.targets[s.key]; ok {
			known, ok := found.digests[s.key]
			if !ok {
				known = groupsDigest(discovery.GroupsOf(list))
			}
			digest["source/"+s.key] = known
		}
	}
	cp := *in
	out = &cp
	out.fallbacks = nil
	out.digest = allocapi.Generation(digest)
	if in.Probes != nil {
		out.Probes = &ProbeFile{Jobs: make([]ProbeJob, len(in.Probes.Jobs))}
		for i := range in.Probes.Jobs {
			out.Probes.Jobs[i] = in.expandProbeJob(&in.Probes.Jobs[i], found, &skipped, &out.fallbacks)
		}
	}
	if len(in.entries) > 0 {
		in.expandStatic(out, found, checked, now, &skipped)
	}
	in.expandRules(out, found, checked, now, &skipped, trace)
	out.leftOut = skipped
	return out, skipped, now
}

func (in *Inputs) expandProbeJob(j *ProbeJob, found sourcesFound, skipped *[]string, fallbacks *[]weightFallback) ProbeJob {
	job := *j
	if len(j.Discovery) == 0 && !j.rule {
		return job
	}
	job.Targets = slices.Clone(j.Targets)
	job.labelsOf = map[string]map[string]string{}
	job.weightOf = map[string]int64{}
	if j.rule {
		job.paramsOf, job.collectorOf, job.shardKeys = map[string]map[string]string{}, map[string]string{}, map[string]string{}
		return job
	}
	seen := map[string]bool{}
	for _, target := range j.Targets {
		seen[target] = true
	}
	collector := model.CollectorByName(in.Config, j.Collector)
	for _, s := range in.sources {
		if s.kind != "probe" || s.owner != j.Name {
			continue
		}
		for _, d := range found.targets[s.key] {
			target := discovery.FromTemplate(j.TargetTemplate, d.Address)
			if seen[target] {
				continue
			}
			if err := fetch.CheckTarget(collector, target, true); err != nil {
				*skipped = append(*skipped, fmt.Sprintf("probe job %q: target %q from %s: %v", j.Name, target, s.cfg.Name, err))
				continue
			}
			seen[target] = true
			job.Targets = append(job.Targets, target)
			job.labelsOf[target] = probeLabels(d.Labels)
			if j.WeightLabel != "" {
				value, present := d.Labels[j.WeightLabel]
				if w, reason := labelWeight(value, present); reason != "" {
					*fallbacks = append(*fallbacks, weightFallback{kind: "probe", owner: j.Name, source: s.cfg.Name, target: target, reason: reason})
				} else {
					job.weightOf[target] = w
				}
			}
		}
	}
	return job
}

// probeLabels are the labels of a discovered probe target that reach its
// service discovery group. These are the __meta_ ones, which Prometheus
// offers to relabeling and then drops, and those of a label name other than
// job and instance, which the scrape configuration and the allocator set.
// Never another one starting with __, which would steer the probe itself.
func probeLabels(labels map[string]string) map[string]string {
	out := map[string]string{}
	for name, value := range labels {
		switch {
		case value == "", !model.ValidLabelName(name), discovery.ReservedTargetLabels[name] && name != "static_target", name == MemberMetaLabel:
		case strings.HasPrefix(name, "__") && !strings.HasPrefix(name, "__meta_"):
		default:
			out[name] = value
		}
	}
	return out
}

// weightFallback is a discovered target whose weight_label gave no weight,
// for reason, and which takes its entry's or job's weight: of kind static
// or probe, owner the entry or the job, from source.
type weightFallback struct {
	kind, owner, source, target, reason string
}

// candidate is a target an entry's discovery found.
type candidate struct {
	entry           *discoveredEntry
	address, target string
	labels          map[string]string
	name            string
	// weight is its weight, in thousandths, and fallback why its entry's
	// weight_label gave none, from source, when it did not.
	weight           int64
	fallback, source string
	// key is what it is remembered by once checked (checkedKey).
	key string
}

// node is the static target c is written as.
func (c *candidate) node() *yaml.Node {
	return config.DiscoveredTargetNode(c.entry.keys, c.name, c.target, c.labels)
}

// checkTogether checks the candidates that are not in checked many at a time,
// as the file an exporter would get of them, and returns those that were
// found good, by their key. The others are left to be checked each on its own.
func (in *Inputs) checkTogether(candidates []*candidate, checked map[string]checkedTarget) map[string]checkedTarget {
	good := map[string]checkedTarget{}
	unchecked := slices.DeleteFunc(slices.Clone(candidates), func(c *candidate) bool {
		_, known := checked[c.key]
		return known
	})
	for some := range slices.Chunk(unchecked, config.DiscoveredTogether) {
		texts := make([]string, len(some))
		var err error
		for i := 0; i < len(some) && err == nil; i++ {
			texts[i], err = renderItem(some[i].node())
		}
		if err != nil {
			continue
		}
		for i, target := range config.CheckDiscoveredTogether([]byte(renderShare(in.static.headText, texts)), len(some), in.Config) {
			good[some[i].key] = checkedTarget{target: target, text: texts[i]}
		}
	}
	return good
}

func (in *Inputs) expandStatic(out *Inputs, found sourcesFound, checked, now map[string]checkedTarget, skipped *[]string) {
	var candidates []*candidate
	for _, e := range in.entries {
		addresses := map[string]bool{}
		for _, s := range in.sources {
			if s.kind != "static" || s.owner != e.name {
				continue
			}
			for _, d := range found.targets[s.key] {
				if addresses[d.Address] {
					continue
				}
				addresses[d.Address] = true
				c := &candidate{entry: e, address: d.Address, target: discovery.FromTemplate(e.template, d.Address), labels: discovery.StaticLabels(d.Labels), name: discovery.Name(e.name, d.Address), weight: e.weight}
				if e.weightLabel != "" {
					value, present := d.Labels[e.weightLabel]
					if w, reason := labelWeight(value, present); reason != "" {
						c.fallback, c.source = reason, s.cfg.Name
					} else {
						c.weight = w
					}
				}
				candidates = append(candidates, c)
			}
		}
	}
	if len(candidates) == 0 {
		return
	}
	for _, c := range candidates {
		// A target the file writes keeps its name, and the discovered one
		// takes the form that is the address's digest: it stays so while
		// the file does, whatever else discovery finds.
		if _, written := in.targetIndex[c.name]; written {
			c.name = c.entry.name + "_" + discovery.HashedAddress(c.address)
		}
		c.key = checkedKey(c.entry.name, c.name, c.target, c.labels)
	}
	together := in.checkTogether(candidates, checked)
	targets := &model.StaticTargetFile{Interval: in.Targets.Interval, Concurrency: in.Targets.Concurrency, Targets: slices.Clone(in.Targets.Targets)}
	static := &staticDocument{head: in.static.head, headText: in.static.headText, targets: slices.Clone(in.static.targets)}
	shardKeys := slices.Clone(in.shardKeys)
	weights := slices.Clone(in.weights)
	origins := make([]string, len(in.Targets.Targets), len(in.Targets.Targets)+len(candidates))
	copy(origins, in.origins)
	index := make(map[string]int, len(targets.Targets)+len(candidates))
	maps.Copy(index, in.targetIndex)
	for _, c := range candidates {
		if _, taken := index[c.name]; taken {
			*skipped = append(*skipped, fmt.Sprintf("%s entry %q: target %q from %s is named %s, as another target is", config.DiscoveredTargetsKey, c.entry.name, c.target, c.address, c.name))
			continue
		}
		result, known := checked[c.key]
		if !known {
			result, known = together[c.key]
		}
		if !known {
			node := c.node()
			result = checkTarget(node, func() (*model.StaticTarget, error) {
				t, err := config.CheckDiscoveredTarget(in.static.head, node)
				if err == nil {
					err = config.ValidateStaticTargetsAgainst(&model.StaticTargetFile{Targets: []model.StaticTarget{*t}}, in.Config)
				}
				return t, err
			})
		}
		now[c.key] = result
		if result.err != nil {
			*skipped = append(*skipped, fmt.Sprintf("%s entry %q: target %q from %s: %v", config.DiscoveredTargetsKey, c.entry.name, c.target, c.address, result.err))
			continue
		}
		index[c.name] = len(targets.Targets)
		targets.Targets = append(targets.Targets, *result.target)
		static.targets = append(static.targets, result.text)
		shardKey := c.name
		if c.entry.byAddress {
			shardKey = c.address
		}
		shardKeys = append(shardKeys, shardKey)
		weights = append(weights, c.weight)
		origins = append(origins, c.entry.name)
		if c.fallback != "" {
			out.fallbacks = append(out.fallbacks, weightFallback{kind: "static", owner: c.entry.name, source: c.source, target: c.name, reason: c.fallback})
		}
	}
	out.Targets, out.static, out.shardKeys, out.targetIndex, out.weights, out.origins = targets, static, shardKeys, index, weights, origins
}
