package exporter

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// Edit a copy makes the playground a copy of the configured collector the
// page shows. Some collectors name a file of the server's: a request key
// ending in _file or _files (such as tls.ca_file or password_file), or a
// login, which reads its secrets from files. A copy of such a collector
// would be refused until those lines were removed by hand
// (refusedOnDebugPage), and the page shows their paths as <redacted> too.
// The value_map_file of a metric rule or a label is such a file as well.
// So the copy leaves them out. Each line is replaced by a comment that says
// what was dropped and why. A mapping left empty (tls: with only its
// ca_file) is dropped with it, so that the copy loads. With
// web.ui.debug: dangerous the playground may read files and keeps a login,
// but the paths are still withheld: they are dropped anyway, and the comment
// says to write the path in. Python is kept: dropping a script would leave a
// collector that does not load, and the refusal says what to do. The note
// above the editor says so beforehand.

// copiedCollectorYAML is x as Edit a copy puts it in the playground
// (collectorYAML), and the note the page shows above it, "" when nothing
// was left out and nothing will be refused.
func copiedCollectorYAML(x *model.Collector, dangerous bool) (string, string, error) {
	drops := &copyDrops{dangerous: dangerous}
	text, err := collectorYAML(x, drops)
	if err != nil {
		return "", "", err
	}
	var notes []string
	if len(drops.dropped) > 0 {
		names := strings.Join(drops.dropped, ", ")
		if dangerous {
			notes = append(notes, "The copy leaves out "+names+": the page withholds the paths they name, so write each in place of its comment.")
		} else {
			notes = append(notes, "The copy leaves out "+names+": the playground reads no file of the server's, and the comments in their place say so. A target probed through the collector it was copied from is fetched with them.")
		}
	}
	if len(drops.valueMaps) > 0 {
		names := strings.Join(drops.valueMaps, ", ")
		if dangerous {
			notes = append(notes, "It leaves out the value_map_file of "+names+": the page withholds its path, so write it in place of its comment.")
		} else {
			notes = append(notes, "It leaves out the value_map_file of "+names+", a file of the server's too: write the entries it needs in value_map, or its values are as the expression gives them.")
		}
	}
	if p := x.Decoder.Protobuf; !dangerous && (p.ProtosetFile != "" || len(p.ProtoFiles) > 0 || len(p.ProtoImportPaths) > 0) {
		notes = append(notes, "Its decoder.protobuf is described by files of the server's, which the playground does not read: a run of the copy is refused, so run the collector by its name.")
	}
	if runsPython(x) && !dangerous {
		notes = append(notes, "It runs Python, which the playground never runs: a run of the copy is refused until transform.pre_script, or the python transform, is taken out.")
	}
	return text, strings.Join(notes, " "), nil
}

// droppedKey stands in, as a key with no value, for what the copy leaves
// out while it is encoded, and is then replaced with the comments that say
// so.
const droppedKey = "pue-dropped-"

// copyDrops leaves out of a copy what the playground refuses, recording
// what it left out.
type copyDrops struct {
	dangerous bool
	// dropped are the keys left out, by their paths in the collector, in the
	// order they stood in. valueMaps are the metric rules and labels whose
	// value_map_file was left out, as the note names them.
	dropped, valueMaps []string
	// comments are, by droppedKey<i>, the comments that stand in its place.
	comments [][]string
}

// dropFrom leaves out of the collector's mapping n what the playground
// refuses of its request block and of its rules. The files that describe a
// protobuf message are left out only when dangerous, to be written in: a
// decoder.protobuf without them does not load.
func (d *copyDrops) dropFrom(n *yaml.Node) {
	if request := mappingValue(n, "request"); request != nil && request.Kind == yaml.MappingNode {
		paths, _ := d.dropIn(request, "")
		for _, path := range paths {
			d.dropped = append(d.dropped, "request."+path)
		}
	}
	if decoder := mappingValue(n, "decoder"); decoder != nil && d.dangerous {
		if protobuf := mappingValue(decoder, "protobuf"); protobuf != nil && protobuf.Kind == yaml.MappingNode {
			if paths, _ := d.dropIn(protobuf, "decoder.protobuf"); len(paths) > 0 {
				d.dropped = append(d.dropped, paths...)
				decoder.Style &^= yaml.FlowStyle
			}
		}
	}
	if rules := mappingValue(n, "metrics"); rules != nil {
		d.dropValueMaps(rules, "")
	}
	if len(d.comments) > 0 {
		n.Style &^= yaml.FlowStyle
	}
}

// mappingValue is the value of key in the mapping n, nil when n has none or
// is no mapping.
func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				return n.Content[i+1]
			}
		}
	}
	return nil
}

// dropValueMaps leaves out the value_map_file of each item of list, the
// metric rules, and of each label they have. of names the rule whose labels
// list is, "" for the rules themselves.
func (d *copyDrops) dropValueMaps(list *yaml.Node, of string) {
	if list.Kind != yaml.SequenceNode {
		return
	}
	before := len(d.comments)
	for i, item := range list.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		name := "rule " + strconv.Itoa(i+1)
		if of != "" {
			name = "label " + strconv.Itoa(i+1) + of
		}
		if written := mappingValue(item, "name"); written != nil && written.Value != "" {
			name = written.Value + of
		}
		at := len(d.comments)
		for k := 0; k+1 < len(item.Content); k += 2 {
			if item.Content[k].Value != "value_map_file" {
				continue
			}
			d.valueMaps = append(d.valueMaps, name)
			why := "value_map_file dropped: the playground reads no file of the server's; write its entries in value_map (web.ui.debug: dangerous lets it)"
			if d.dangerous {
				why = d.why("value_map_file", "value_map_file")
			}
			stand := d.stand([]string{why})
			if rest := slices.Delete(slices.Clone(item.Content), k, k+2); k == 0 && len(rest) > 0 {
				// The first key of a list's item stands on the line of its
				// dash, which a comment cannot: it goes after the next.
				item.Content = slices.Insert(rest, 2, stand...)
			} else {
				item.Content = slices.Insert(rest, k, stand...)
			}
			break
		}
		if labels := mappingValue(item, "labels"); labels != nil && of == "" {
			d.dropValueMaps(labels, " of "+name)
		}
		if len(d.comments) > at {
			item.Style &^= yaml.FlowStyle
		}
	}
	if len(d.comments) > before {
		list.Style &^= yaml.FlowStyle
	}
}

// refused says whether the playground refuses the key at path under
// request (serverFileKeys): login, unless dangerous, and every key ending
// in _file or _files, but max_files, a count.
func (d *copyDrops) refused(path, key string) bool {
	if path == "login" {
		return !d.dangerous
	}
	return key != "max_files" && (strings.HasSuffix(key, "_file") || strings.HasSuffix(key, "_files"))
}

// why is the comment that stands in for the key at path under request,
// named as written where it stands.
func (d *copyDrops) why(path, written string) string {
	switch {
	case path == "login":
		return written + " dropped: a login reads its secrets from the server's files, which the playground reads none of (web.ui.debug: dangerous lets it)"
	case d.dangerous:
		return written + " dropped: the page does not show the path it names; write it here"
	}
	return written + " dropped: the playground reads no file of the server's (web.ui.debug: dangerous lets it)"
}

// dropIn removes the refused keys from the mapping n, at path under request
// ("" for the block itself), and from the mappings it holds. Each removed
// key is replaced by a droppedKey. A mapping whose keys are all removed is
// removed whole, and its droppedKey says what each key was. It returns the
// removed paths, under path, and whether nothing of n is left.
func (d *copyDrops) dropIn(n *yaml.Node, path string) ([]string, bool) {
	var dropped []string
	kept, left := make([]*yaml.Node, 0, len(n.Content)), 0
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		at := key.Value
		if path != "" {
			at = path + "." + key.Value
		}
		switch {
		case d.refused(at, key.Value):
			dropped = append(dropped, at)
			kept = append(kept, d.stand([]string{d.why(at, key.Value)})...)
		case value.Kind == yaml.MappingNode && len(value.Content) > 0:
			inner, emptied := d.dropIn(value, at)
			dropped = append(dropped, inner...)
			if !emptied {
				kept, left = append(kept, key, value), left+1
				continue
			}
			// Each named as it is under n, where the droppedKey stands.
			comments := make([]string, len(inner))
			for j, p := range inner {
				comments[j] = d.why(p, strings.TrimPrefix(p, path+"."))
			}
			kept = append(kept, d.stand(comments)...)
		case value.Kind == yaml.SequenceNode:
			dropped = append(dropped, d.dropInItems(value, at)...)
			kept, left = append(kept, key, value), left+1
		default:
			kept, left = append(kept, key, value), left+1
		}
	}
	n.Content = kept
	if len(dropped) > 0 {
		// A droppedKey's comments go on lines of their own, and a mapping
		// written in flow style ({ca_file: …, server_name: …}) has no such
		// lines, so the stand-in would be left in it. The mappings it stands
		// in, n and those that hold n, are written in block style.
		n.Style &^= yaml.FlowStyle
	}
	return dropped, left == 0 && len(dropped) > 0
}

// dropInItems removes the refused keys from each mapping in list, at path
// under request, such as the statement_file of an entry of statements, and
// returns their paths. An item keeps a key of its own: one that holds
// refused keys alone is left as it is.
func (d *copyDrops) dropInItems(list *yaml.Node, path string) []string {
	var dropped []string
	for i, item := range list.Content {
		at := path + "[" + strconv.Itoa(i) + "]"
		if item.Kind != yaml.MappingNode || !d.keepsAKey(item, at) {
			continue
		}
		paths, _ := d.dropIn(item, at)
		dropped = append(dropped, paths...)
		// The first key of a list's item stands on the line of its dash,
		// which a comment cannot: a key that is kept goes there.
		for k := 0; k+1 < len(item.Content); k += 2 {
			if !strings.HasPrefix(item.Content[k].Value, droppedKey) {
				first := slices.Clone(item.Content[k : k+2])
				item.Content = slices.Insert(slices.Delete(item.Content, k, k+2), 0, first...)
				break
			}
		}
	}
	if len(dropped) > 0 {
		list.Style &^= yaml.FlowStyle
	}
	return dropped
}

// keepsAKey says whether the mapping n, at path under request, has a key
// that is not refused and holds something other than a mapping, which could
// be left empty.
func (d *copyDrops) keepsAKey(n *yaml.Node, path string) bool {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if key := n.Content[i].Value; n.Content[i+1].Kind != yaml.MappingNode && !d.refused(path+"."+key, key) {
			return true
		}
	}
	return false
}

// stand is a droppedKey<i>, with no value, for comments.
func (d *copyDrops) stand(comments []string) []*yaml.Node {
	d.comments = append(d.comments, comments)
	return []*yaml.Node{
		{Kind: yaml.ScalarNode, Tag: "!!str", Value: droppedKey + strconv.Itoa(len(d.comments)-1)},
		{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"},
	}
}

// Replace writes, in place of each line of the encoded YAML that is a
// droppedKey<i>, its comments, indented as the key was.
func (d *copyDrops) Replace(text string) string {
	if len(d.comments) == 0 {
		return text
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		var i int
		if _, err := fmt.Sscanf(trimmed, droppedKey+"%d: null", &i); err != nil || trimmed != droppedKey+strconv.Itoa(i)+": null" || i < 0 || i >= len(d.comments) {
			out = append(out, line)
			continue
		}
		for _, comment := range d.comments[i] {
			out = append(out, line[:len(line)-len(trimmed)]+"# "+comment)
		}
	}
	return strings.Join(out, "\n")
}
