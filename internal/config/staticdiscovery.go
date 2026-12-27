package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// A static target file's discovered_targets are static targets written once
// for every target their discovery finds. The exporter reads every kind of
// source the target allocator reads (internal/discovery), asks them itself
// (staticdiscoveryrun.go), and puts the targets they make in force beside
// the file's own, as a reload would. The keys, the names of the targets and
// the checks are the allocator's, so one file reads alike in both.

// DefaultMaxDiscoveredTargets bounds the targets of one source's answer
// that sets no max_targets, as the allocator's --discovery.max-targets does
// by default.
const DefaultMaxDiscoveredTargets = 10000

// discoverySourceName is what a source may be called: it is a label value,
// and a word in logs.
var discoverySourceName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// SplitDiscoveredTargets takes discovered_targets, and observers, out of a
// static target file's text. It returns the text of the rest, which the
// exporter's loader reads, and the entries and the observers, with aliases
// and merge keys replaced by what they stand for; nil for a key the file
// does not have. Text that is no mapping is given back as it is.
func SplitDiscoveredTargets(raw []byte) (rest []byte, entries, observers *yaml.Node) {
	var doc yaml.Node
	if yaml.Unmarshal(raw, &doc) != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return raw, nil, nil
	}
	root := doc.Content[0]
	content := MergedContent(root)
	kept := content[:0:0]
	for i := 0; i+1 < len(content); i += 2 {
		switch content[i].Value {
		case DiscoveredTargetsKey:
			entries = ResolvedNode(content[i+1])
		case ObserversKey:
			observers = ResolvedNode(content[i+1])
		default:
			kept = append(kept, content[i], content[i+1])
		}
	}
	if entries == nil && observers == nil {
		return raw, nil, nil
	}
	root.Content = kept
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if enc.Encode(&doc) != nil || enc.Close() != nil {
		return raw, nil, nil
	}
	return b.Bytes(), entries, observers
}

// discoveredTargetsDocument is the type the values written in a file's
// discovered_targets are checked by, as checkValues checks those of the
// rest of the file: its one key, discovered_targets, of entries of every key
// of a static target but target, and the entry's own. The checks read the
// file's schema, which describes the entries.
var discoveredTargetsDocument = func() reflect.Type {
	target := reflect.TypeFor[model.StaticTarget]()
	var fields []reflect.StructField
	for f := range target.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("yaml"), ","); f.IsExported() && name != "target" && name != "-" && name != "" {
			fields = append(fields, reflect.StructField{Name: f.Name, Type: f.Type, Tag: f.Tag})
		}
	}
	fields = append(fields,
		reflect.StructField{Name: "TargetTemplate", Type: reflect.TypeFor[string](), Tag: `yaml:"target_template"`},
		reflect.StructField{Name: "Discovery", Type: reflect.TypeFor[[]model.DiscoverySource](), Tag: `yaml:"discovery"`},
	)
	return reflect.StructOf([]reflect.StructField{{Name: "Entries", Type: reflect.SliceOf(reflect.StructOf(fields)), Tag: `yaml:"discovered_targets"`}})
}()

// discoveredValueProblems are the values written in raw's
// discovered_targets that are not of the kind their keys take, such as a
// boolean where a name goes, each with its line in raw.
func discoveredValueProblems(raw []byte, document *yaml.Node) error {
	// Decoded on its own, which other keys of the file it leaves alone, the
	// document says what is of the wrong kind for the decoder too, such as
	// a boolean where a port goes.
	v := reflect.New(discoveredTargetsDocument)
	return yamlError(withValueProblems(yaml.Unmarshal(raw, v.Interface()), document, v.Interface()))
}

// fileHead are the top-level keys of a static target file and their
// values, other than targets and the file's x- keys: those every target of
// an entry is read with.
func fileHead(doc *yaml.Node) []*yaml.Node {
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	content := MergedContent(doc.Content[0])
	var head []*yaml.Node
	for i := 0; i+1 < len(content); i += 2 {
		if key := content[i]; key.Value != "targets" && key.Value != DiscoveredTargetsKey && key.Value != ObserversKey && !strings.HasPrefix(key.Value, "x-") {
			head = append(head, ResolvedNode(key), ResolvedNode(content[i+1]))
		}
	}
	return head
}

// mappingText is the YAML of a mapping of the keys and values of content,
// without the lines they were written on, so two files that write an entry
// alike read as the same entry wherever they write it.
func mappingText(content []*yaml.Node) string {
	if len(content) == 0 {
		return ""
	}
	raw, err := yaml.Marshal(&yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: content})
	if err != nil {
		return ""
	}
	return string(raw)
}

// mappingOf is the keys and values of a mapping that mappingText wrote.
func mappingOf(text string) []*yaml.Node {
	var doc yaml.Node
	if text == "" || yaml.Unmarshal([]byte(text), &doc) != nil || len(doc.Content) == 0 {
		return nil
	}
	return doc.Content[0].Content
}

// readDiscoveredEntries reads and checks the exporter's discovered_targets
// entries. Each is checked as a static target of the file, with head as
// its top-level keys and discovery.SampleOf its sources in place of a discovered
// address, so whatever the entry writes is checked at load. Only the target
// and the labels of a discovered target are left to check when it is
// found. base is the file's directory, which the sources' relative paths
// are taken against.
func readDiscoveredEntries(list *yaml.Node, head []*yaml.Node, base string) ([]model.DiscoveredEntry, error) {
	if list.Kind != yaml.SequenceNode || len(list.Content) == 0 {
		return nil, fmt.Errorf("%s must be a list of entries, each a static target with discovery", DiscoveredTargetsKey)
	}
	var out []model.DiscoveredEntry
	var names []string
	for i, node := range list.Content {
		e, err := readDiscoveredEntry(node, head, base)
		if err != nil {
			return nil, fmt.Errorf("%s entry %d: %w", DiscoveredTargetsKey, i, err)
		}
		out = append(out, *e)
		names = append(names, e.Name)
	}
	if err := discovery.CheckEntryNames(names); err != nil {
		return nil, err
	}
	return out, nil
}

func readDiscoveredEntry(node *yaml.Node, head []*yaml.Node, base string) (*model.DiscoveredEntry, error) {
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("it is not a mapping")
	}
	e := &model.DiscoveredEntry{Head: mappingText(head)}
	var keys []*yaml.Node
	var sources *yaml.Node
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]
		switch key.Value {
		case "name":
			e.Name = value.Value
		case "target_template":
			e.Template = value.Value
		case "discovery":
			sources = value
		case "shard_key":
			// The allocator's, which allocates the entry's targets by their
			// addresses; the exporter scrapes every one.
			if value.Value != "" && value.Value != "address" {
				return nil, fmt.Errorf("shard_key %q is not address; leave it out to allocate each target by its name", value.Value)
			}
		case "target":
			return nil, errors.New("target is set, but an entry's targets are the ones its discovery finds; write target_template to make a target of each discovered address")
		default:
			keys = append(keys, key, value)
		}
	}
	if !targetNameRE.MatchString(e.Name) {
		return nil, fmt.Errorf("name %q is required and must be letters, digits and underscores, not starting with a digit: each discovered target is named <name>_<address>", e.Name)
	}
	if sources == nil {
		return nil, fmt.Errorf("entry %q has no discovery; a target of its own belongs under targets", e.Name)
	}
	e.Keys = mappingText(keys)
	if err := decodeSources(sources, &e.Sources); err != nil {
		return nil, fmt.Errorf("entry %q discovery: %w", e.Name, err)
	}
	if len(e.Sources) == 0 {
		return nil, fmt.Errorf("entry %q discovery must not be empty", e.Name)
	}
	if err := checkDiscoverySources(e.Sources, base); err != nil {
		return nil, fmt.Errorf("entry %q: %w", e.Name, err)
	}
	if err := discovery.CheckTemplate(e.Template); err != nil {
		return nil, fmt.Errorf("entry %q: %w", e.Name, err)
	}
	address := discovery.SampleOf(e.Sources)
	sample, err := CheckDiscoveredTarget(mappingOf(e.Head), DiscoveredTargetNode(mappingOf(e.Keys), e.Name, discovery.FromTemplate(e.Template, address), nil))
	if err != nil {
		return nil, fmt.Errorf("entry %q, checked with the address %s in place of a discovered one: %w", e.Name, address, err)
	}
	e.Sample = *sample
	return e, nil
}

// discoverySourceKeys are the keys a source of an entry may have: those
// every source has and each kind's.
var discoverySourceKeys = append([]string{"name", "labels", "max_targets"}, discovery.SourceKinds...)

// kindKeys are the keys of each kind of source, from their yaml tags.
var kindKeys = func() map[string][]string {
	out := map[string][]string{}
	t := reflect.TypeFor[model.DiscoverySource]()
	for f := range t.Fields() {
		kind, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if f.Type.Kind() != reflect.Pointer || f.Type.Elem().Kind() != reflect.Struct {
			continue
		}
		for field := range f.Type.Elem().Fields() {
			if key, _, _ := strings.Cut(field.Tag.Get("yaml"), ","); key != "" && key != "-" {
				out[kind] = append(out[kind], key)
			}
		}
	}
	return out
}()

// decodeSources decodes an entry's discovery list, as written, into out,
// refusing a key a source does not take, each refusal with the line of the
// file it is on.
func decodeSources(node *yaml.Node, out *[]model.DiscoverySource) error {
	if err := checkSourceKeys(node, "a source", discoverySourceKeys, "name, labels, max_targets and one of "+discovery.SourceKindsText, kindKeys); err != nil {
		return err
	}
	if err := node.Decode(out); err != nil {
		return yamlError(err)
	}
	return nil
}

// checkSourceKeys refuses, at its line, a key of a source of the list node,
// what such as "a source", that is not one of keys, which listed names, and
// a key its kind does not take, of kinds.
func checkSourceKeys(node *yaml.Node, what string, keys []string, listed string, kinds map[string][]string) error {
	if node.Kind != yaml.SequenceNode {
		return nil
	}
	for _, source := range node.Content {
		if source.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(source.Content); i += 2 {
			key, value := source.Content[i], source.Content[i+1]
			if !slices.Contains(keys, key.Value) {
				return fmt.Errorf("line %d: %s has no key %s; it has %s", key.Line, what, key.Value, listed)
			}
			own, isKind := kinds[key.Value]
			if !isKind || value.Kind != yaml.MappingNode {
				continue
			}
			for j := 0; j+1 < len(value.Content); j += 2 {
				if k := value.Content[j]; !slices.Contains(own, k.Value) {
					return fmt.Errorf("line %d: %s has no key %s; it has %s", k.Line, key.Value, k.Value, strings.Join(own, ", "))
				}
			}
		}
	}
	return nil
}

// checkDiscoverySources checks an entry's sources as the allocator checks
// them, its paths taken against base, the file's directory. It fills in
// each source's name, its kind and its place, such as dns_sd_0, when it has
// none.
func checkDiscoverySources(list []model.DiscoverySource, base string) error {
	names := map[string]bool{}
	for i := range list {
		d := &list[i]
		if err := discovery.CheckKinds(d); err != nil {
			return fmt.Errorf("discovery source %d %w", i, err)
		}
		if d.Name == "" {
			d.Name = fmt.Sprintf("%s_%d", discovery.Kind(d), i)
		}
		if !discoverySourceName.MatchString(d.Name) {
			return fmt.Errorf("discovery source %d has the name %q; a name is letters, digits, _, . and -, not starting with . or -", i, d.Name)
		}
		if names[d.Name] {
			return fmt.Errorf("discovery source %q is named twice; give each source its own name", d.Name)
		}
		names[d.Name] = true
		if err := checkSource(d, base, false); err != nil {
			return fmt.Errorf("discovery source %q: %w", d.Name, err)
		}
	}
	return nil
}

// checkSource checks d as a source of its kind, its paths taken against
// base, the file's directory: an observer's, with its role, when observer.
func checkSource(d *model.DiscoverySource, base string, observer bool) error {
	if d.MaxTargets < 0 {
		return fmt.Errorf("max_targets must not be negative; leave it out, or 0, for %d", DefaultMaxDiscoveredTargets)
	}
	if err := discovery.CheckLabels(d.Labels); err != nil {
		return err
	}
	refresh, text := discoveryRefresh(d)
	if refresh < time.Second {
		return fmt.Errorf("refresh_interval %s is under the least, 1s", refresh)
	}
	return discovery.CheckSource(d, base, refresh, text, observer, d.Role)
}

// discoveryRefresh is how often a source is asked, its refresh_interval or
// its kind's default, and the words that name it.
func discoveryRefresh(d *model.DiscoverySource) (time.Duration, string) {
	set, def := discovery.RefreshInterval(d)
	if set != nil && *set != 0 {
		return time.Duration(*set), fmt.Sprintf("its refresh_interval %s", time.Duration(*set))
	}
	return def, fmt.Sprintf("%s's default refresh interval %s", discovery.Kind(d), def)
}

// discoveryTimeout is how long one ask of a source may take: its timeout,
// or discovery.DefaultTimeout, cut to its refresh interval.
func discoveryTimeout(d *model.DiscoverySource) time.Duration {
	refresh, _ := discoveryRefresh(d)
	return discovery.Timeout(d, refresh)
}

// discoverySourceKey names a source of an entry for as long as the entry's
// name and the source's configuration stay the same, so a reload that keeps
// both keeps what the source found.
func discoverySourceKey(e *model.DiscoveredEntry, d *model.DiscoverySource) string {
	text, _ := json.Marshal(d)
	return e.Name + "\x00" + string(text)
}

// DiscoveredTargetNode is the static target an entry writes for a
// discovered target: its name, its target, its labels over those found,
// and the entry's other keys, keys being all of them and their values. The
// allocator writes the targets of its entries with it too.
func DiscoveredTargetNode(keys []*yaml.Node, name, target string, found map[string]string) *yaml.Node {
	str := func(v string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v} }
	n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{str("name"), str(name), str("target"), str(target)}}
	labels := map[string]string{}
	maps.Copy(labels, found)
	for i := 0; i+1 < len(keys); i += 2 {
		if keys[i].Value == "labels" {
			// Every label the entry writes wins, and is checked as any
			// target's is, at load.
			var own map[string]string
			_ = keys[i+1].Decode(&own)
			maps.Copy(labels, own)
			continue
		}
		n.Content = append(n.Content, keys[i], keys[i+1])
	}
	if len(labels) > 0 {
		m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, name := range model.SortedKeys(labels) {
			m.Content = append(m.Content, str(name), str(labels[name]))
		}
		n.Content = append(n.Content, str("labels"), m)
	}
	return n
}

// CheckDiscoveredTarget reads target as a static target of a file of head,
// its top-level keys and their values, with the loader and the checks of
// the file alone, and returns it as loaded.
func CheckDiscoveredTarget(head []*yaml.Node, target *yaml.Node) (*model.StaticTarget, error) {
	raw, err := yaml.Marshal(fileOf(head, []*yaml.Node{target}))
	if err != nil {
		return nil, err
	}
	f, err := validStaticTargets("(discovered target)", raw)
	if err != nil {
		return nil, err
	}
	return &f.Targets[0], nil
}

// fileOf is the static target file of head, its top-level keys and their
// values, and targets.
func fileOf(head, targets []*yaml.Node) *yaml.Node {
	root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: slices.Clone(head)}
	root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "targets"}, &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: targets})
	return root
}

// DiscoveredTogether is how many discovered targets are checked as one file
// (CheckDiscoveredTogether). One that is refused has only so many others
// checked again on their own.
const DiscoveredTogether = 256

// CheckDiscoveredTogether reads file, a static target file of n discovered
// targets, and checks them against c. It returns them as loaded, or nil when
// any of them is refused: each is then to be checked on its own
// (CheckDiscoveredTarget), which says which and why. A source may find tens
// of thousands of targets at once, and reading each as a file of its own takes
// several times as long, most of all with many collectors to look its own up
// among.
func CheckDiscoveredTogether(file []byte, n int, c *model.Config) []*model.StaticTarget {
	f, err := validStaticTargets("(discovered targets)", file)
	if err != nil || len(f.Targets) != n || checkTargetsAgainst(f.Targets, c) != nil {
		return nil
	}
	out := make([]*model.StaticTarget, n)
	for i := range f.Targets {
		// A copy, so that a target kept does not keep the others.
		target := f.Targets[i]
		out[i] = &target
	}
	return out
}

// discoveryChecks are the discovered targets checked, by their text, with
// the configuration they were checked against, so a discovery that changes
// little checks little.
type discoveryChecks struct {
	config  *model.Config
	targets map[string]discoveryCheck
}

type discoveryCheck struct {
	target *model.StaticTarget
	err    error
}

// against are the targets checked against c, none when they were checked
// against another configuration.
func (d discoveryChecks) against(c *model.Config) map[string]discoveryCheck {
	if d.config != c {
		return nil
	}
	return d.targets
}

// expandDiscovered is f with the targets its entries make of found, by
// source key, after the targets it writes, each checked against c, and
// what was left out, each as a sentence.
//   - An entry's targets are those its sources found, the first source to
//     give an address taking it, in order.
//   - A target is named by discovery.Name, or, when the file writes a target
//     of that name, <entry>_ and discovery.HashedAddress. So its name depends
//     on its entry, its address and the file alone, and stays the same from
//     one discovery to the next.
//   - A target the checks refuse is left out.
//
// checks holds the targets checked before; those checked now are returned
// in its place.
func expandDiscovered(f *model.StaticTargetFile, found map[string][]discovery.Target, c *model.Config, checks discoveryChecks) (*model.StaticTargetFile, []string, discoveryChecks) {
	now := discoveryChecks{config: c, targets: map[string]discoveryCheck{}}
	before := checks.against(c)
	written := f.Targets[:min(f.Written, len(f.Targets))]
	taken := make(map[string]bool, len(written))
	for _, t := range written {
		taken[t.Name] = true
	}
	writtenNames := maps.Clone(taken)
	out := *f
	out.Targets = slices.Clone(written)
	var skipped []string
	for i := range f.Discovered {
		e := &f.Discovered[i]
		head, keys := mappingOf(e.Head), mappingOf(e.Keys)
		candidates := discoveredCandidates(e, keys, found, writtenNames)
		together := checkCandidates(head, candidates, before, c)
		for _, d := range candidates {
			if taken[d.name] {
				skipped = append(skipped, fmt.Sprintf("%s entry %q: target %q from %s is named %s, as another target is", DiscoveredTargetsKey, e.Name, d.target, d.address, d.name))
				continue
			}
			result, known := before[d.text]
			if !known {
				result, known = together[d.text]
			}
			if !known {
				t, err := CheckDiscoveredTarget(head, d.node)
				if err == nil {
					err = checkTargetsAgainst([]model.StaticTarget{*t}, c)
				}
				result = discoveryCheck{target: t, err: err}
			}
			now.targets[d.text] = result
			if result.err != nil {
				skipped = append(skipped, fmt.Sprintf("%s entry %q: target %q from %s: %v", DiscoveredTargetsKey, e.Name, d.target, d.address, result.err))
				continue
			}
			taken[d.name] = true
			out.Targets = append(out.Targets, *result.target)
		}
	}
	return &out, skipped, now
}

// discoveredCandidate is a target an entry makes of a discovered address,
// not checked yet: its node, and the text it is remembered by.
type discoveredCandidate struct {
	name, target, address string
	node                  *yaml.Node
	text                  string
}

// discoveredCandidates are the targets e makes of found, each address once.
func discoveredCandidates(e *model.DiscoveredEntry, keys []*yaml.Node, found map[string][]discovery.Target, writtenNames map[string]bool) []discoveredCandidate {
	var out []discoveredCandidate
	addresses := map[string]bool{}
	for j := range e.Sources {
		for _, d := range found[discoverySourceKey(e, &e.Sources[j])] {
			if addresses[d.Address] {
				continue
			}
			addresses[d.Address] = true
			target := discovery.FromTemplate(e.Template, d.Address)
			name := discovery.Name(e.Name, d.Address)
			if writtenNames[name] {
				name = e.Name + "_" + discovery.HashedAddress(d.Address)
			}
			node := DiscoveredTargetNode(keys, name, target, discovery.StaticLabels(d.Labels))
			text, _ := yaml.Marshal(node)
			out = append(out, discoveredCandidate{name: name, target: target, address: d.Address, node: node, text: string(text)})
		}
	}
	return out
}

// checkCandidates checks the candidates that are not in before many at a
// time, and returns those that were found good, by their text. The others
// are left to be checked each on its own.
func checkCandidates(head []*yaml.Node, candidates []discoveredCandidate, before map[string]discoveryCheck, c *model.Config) map[string]discoveryCheck {
	good := map[string]discoveryCheck{}
	unchecked := slices.DeleteFunc(slices.Clone(candidates), func(d discoveredCandidate) bool {
		_, known := before[d.text]
		return known
	})
	for some := range slices.Chunk(unchecked, DiscoveredTogether) {
		nodes := make([]*yaml.Node, len(some))
		for i := range some {
			nodes[i] = some[i].node
		}
		file, err := yaml.Marshal(fileOf(head, nodes))
		if err != nil {
			continue
		}
		for i, target := range CheckDiscoveredTogether(file, len(some), c) {
			good[some[i].text] = discoveryCheck{target: target}
		}
	}
	return good
}

// ResolvedNode is a copy of n with every alias replaced by a copy of what it
// names, every merge key (<<) replaced by the keys it merges in, and no
// anchors or comments. So a part of a document holds none of the nodes an alias
// could point into elsewhere, and reads as the decoder read the whole.
func ResolvedNode(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	out := &yaml.Node{Kind: n.Kind, Style: n.Style, Tag: n.Tag, Value: n.Value, Line: n.Line, Column: n.Column}
	if n.Kind != yaml.MappingNode {
		for _, child := range n.Content {
			out.Content = append(out.Content, ResolvedNode(child))
		}
		return out
	}
	// A key written out wins over a merged one, and of two merged ones the
	// first, as the decoder has them.
	taken := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if !isMergeKey(n.Content[i]) {
			taken[model.KeyName(n.Content[i])] = true
		}
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if !isMergeKey(key) {
			out.Content = append(out.Content, ResolvedNode(key), ResolvedNode(value))
			continue
		}
		for _, entry := range model.MappingEntries(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{key, value}}) {
			if name := model.KeyName(entry.Key); !taken[name] {
				taken[name] = true
				out.Content = append(out.Content, ResolvedNode(entry.Key), ResolvedNode(entry.Value))
			}
		}
	}
	return out
}

// MergedContent is the keys and values of the mapping n, with those a merge
// key brings in written out among them, as the decoder reads them. Without a
// merge key they are the nodes of n themselves.
func MergedContent(n *yaml.Node) []*yaml.Node {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if isMergeKey(n.Content[i]) {
			return ResolvedNode(n).Content
		}
	}
	return n.Content
}

// isMergeKey reports whether key is a merge key, <<, written out.
func isMergeKey(key *yaml.Node) bool {
	return key.Kind == yaml.ScalarNode && key.Tag == "!!merge"
}
