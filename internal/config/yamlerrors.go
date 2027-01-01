package config

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The YAML decoder describes a problem in Go's terms — "field requst not
// found in type model.Collector", "cannot unmarshal !!seq into
// model.RequestConfig" — which names the exporter's source rather than the
// file being read. yamlError rewrites each of its messages in the file's own
// terms:
//
//	line 3: unknown key "requst" in a collector (did you mean "request"?)
//	line 4: request must be a mapping, not a list
//	line 7: expected a whole number, not a string

// yamlPlaces names types the files decode into by where they appear. A type
// that is not here is named by the keys that lead to it (yamlTypes).
var yamlPlaces = map[string]string{
	"Config":                     "the configuration",
	"collectorFile":              "a collector file",
	"StaticTargetFile":           "the static target file",
	"staticTargetDocument":       "the static target file",
	"WebConfig":                  "web",
	"SelfMetricsConfig":          "web.self_metrics",
	"SelfMetricGroups":           "web.self_metrics.groups",
	"SelfMetricIntegrations":     "web.self_metrics.groups.integrations",
	"ExporterBasicAuth":          "web.basic_auth",
	"UIConfig":                   "web.ui",
	"Collector":                  "a collector",
	"CollectorDefaults":          "defaults",
	"DefaultsRequest":            "defaults.request",
	"RequestConfig":              "request",
	"RetryConfig":                "retry",
	"TargetRetryConfig":          "retry",
	"BasicAuth":                  "basic_auth",
	"ProxyBasicAuth":             "proxy_basic_auth",
	"TLSConfig":                  "tls",
	"CSVConfig":                  "decoder.csv",
	"GraphiteConfig":             "decoder.graphite",
	"YAMLConfig":                 "decoder.yaml",
	"DecoderConfig":              "decoder",
	"ErrorHandling":              "error_handling",
	"OTLPConfig":                 "otlp",
	"OTLPLogsConfig":             "otlp.logs",
	"OTLPTracesConfig":           "otlp.traces",
	"OTLPScopeConfig":            "otlp.scope",
	"OTLPExporterInstanceConfig": "otlp.exporter_instance",
	"Limits":                     "limits",
	"MetricRule":                 "a metric rule",
	"LabelRule":                  "a label",
	"DerivedRule":                "a derived entry",
	"TransformConfig":            "transform",
	"CacheConfig":                "cache",
	"StaticTarget":               "a static target",
	"TargetRequestConfig":        "a static target's request",
	"TargetOTLPConfig":           "a static target's otlp",
}

// yamlValues describes what a value of each other type must be.
var yamlValues = map[string]string{
	"int":                  "a whole number",
	"int64":                "a whole number",
	"float64":              "a number",
	"bool":                 "true or false",
	"string":               "a single value",
	"[]string":             "a list of values",
	"map[string]string":    "a mapping of names to values",
	"map[string]float64":   "a mapping of values to numbers",
	"[]model.Collector":    "a list of collectors",
	"[]model.MetricRule":   "a list of metric rules",
	"[]model.LabelRule":    "a list of labels",
	"[]model.DerivedRule":  "a list of derived entries",
	"[]model.StaticTarget": "a list of static targets",
	"model.MetricType":     "a metric type: gauge, counter, histogram, summary or untyped",
}

var (
	unknownFieldError = regexp.MustCompile(`^(line \d+): field (\S+) not found in type (\S+)$`)
	wrongKindError    = regexp.MustCompile("^(line \\d+): cannot unmarshal !!(\\w+)(?: `(.*)`)? into (.+)$")
)

// Extension keys: a top-level key that begins with x- in the configuration,
// a collector file or the static target file belongs to the file and is
// ignored by the exporter. It holds what YAML anchors (&name) define for the
// rest of the file to reuse with aliases (*name) and merge keys (<<: *name),
// such as the request and transform several collectors share, without the
// definition itself being read as a setting. Only the top level is open: an
// x- key anywhere else is a misspelt setting like any other unknown key.

// extensionKeyTypes are the documents whose top level takes x- keys.
var extensionKeyTypes = map[string]bool{"Config": true, "collectorFile": true, "StaticTargetFile": true, "staticTargetDocument": true}

// isExtensionKey says whether a top-level key is the file's own.
func isExtensionKey(key string) bool { return strings.HasPrefix(key, "x-") && len(key) > len("x-") }

// withoutExtensionKeys drops from a decoding error the unknown top-level x-
// keys, which the decoder reports but reads the rest of the document past;
// nil when nothing else is wrong.
func withoutExtensionKeys(err error) error {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		return err
	}
	kept := typeErr.Errors[:0:0]
	for _, message := range typeErr.Errors {
		if m := unknownFieldError.FindStringSubmatch(message); m != nil && isExtensionKey(m[2]) && extensionKeyTypes[shortTypeName(m[3])] {
			continue
		}
		kept = append(kept, message)
	}
	if len(kept) == 0 {
		return nil
	}
	return &yaml.TypeError{Errors: kept}
}

// yamlError rewrites a decoding error in the file's terms. Any other error is
// returned as it is.
func yamlError(err error) error {
	var typeErr *yaml.TypeError
	if !errors.As(err, &typeErr) {
		return err
	}
	out := make([]string, 0, len(typeErr.Errors))
	for _, message := range typeErr.Errors {
		out = append(out, yamlMessage(message))
	}
	return errors.New(strings.Join(out, "; "))
}

func yamlMessage(message string) string {
	if m := unknownFieldError.FindStringSubmatch(message); m != nil {
		out := fmt.Sprintf("%s: unknown key %q in %s", m[1], m[2], yamlPlace(m[3]))
		switch {
		case m[2] == "type" && shortTypeName(m[3]) == "LabelRule":
			out += "; a label has no type: set value for a static label, or expression to read it from the response"
		case m[2] == "format" && shortTypeName(m[3]) == "DecoderConfig":
			out += "; the decoder is chosen by decoder.type"
		case m[2] == "help" && shortTypeName(m[3]) == "MetricRule":
			out += "; the metric's help text is its description"
		default:
			if key := nearestKey(m[2], yamlTypes()[m[3]].keys); key != "" {
				out += fmt.Sprintf(" (did you mean %q?)", key)
			}
		}
		return out
	}
	if m := wrongKindError.FindStringSubmatch(message); m != nil {
		found := yamlFound(m[2], m[3])
		goType := strings.TrimPrefix(m[4], "*")
		if place, ok := yamlPlaces[shortTypeName(goType)]; ok && !strings.HasPrefix(goType, "[]") && !strings.HasPrefix(goType, "map[") {
			out := fmt.Sprintf("%s: %s must be a mapping, not %s", m[1], place, found)
			if m[2] == "str" && slices.Contains([]string{"decoder", "transform", "request"}, place) {
				out += fmt.Sprintf("; write its type in one, as in %s: {type: ...}", place)
			}
			return out
		}
		if known := yamlTypes()[goType]; known.place != "" {
			return fmt.Sprintf("%s: %s must be a mapping, not %s", m[1], known.place, found)
		}
		want, ok := yamlValues[goType]
		if !ok {
			want = cmp.Or(yamlTypes()[goType].value, "another kind of value")
		}
		return fmt.Sprintf("%s: expected %s, not %s", m[1], want, found)
	}
	return message
}

// yamlPlace names a type by where it appears in the files.
func yamlPlace(goType string) string {
	if place, ok := yamlPlaces[shortTypeName(goType)]; ok {
		return place
	}
	return cmp.Or(yamlTypes()[goType].place, "this mapping")
}

// yamlType is what a message calls a type that the files decode into: a
// block by its place, and any other value by what it must be.
type yamlType struct {
	place, value string
	// keys are those of a block.
	keys []string
}

// nearestKey is the one of keys that key is most likely a misspelling of: the
// one that the fewest letters added, left out, changed or swapped with the
// next make of it. It is "" when that takes more than one for each three
// letters, or more than two, and when two keys are as near.
func nearestKey(key string, keys []string) string {
	nearest, least, tied := "", min(len(key)/3, 2)+1, false
	for _, known := range keys {
		switch d := misspelt(key, known); {
		case d < least:
			nearest, least, tied = known, d, false
		case d == least:
			tied = true
		}
	}
	if tied {
		return ""
	}
	return nearest
}

// misspelt is how many letters added, left out, changed or swapped with the
// next make a of b.
func misspelt(a, b string) int {
	if d := len(a) - len(b); d > 2 || d < -2 {
		return max(d, -d)
	}
	rows := make([][]int, len(a)+1)
	for i := range rows {
		rows[i] = make([]int, len(b)+1)
		rows[i][0] = i
	}
	for j := range rows[0] {
		rows[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			changed := rows[i-1][j-1]
			if a[i-1] != b[j-1] {
				changed++
			}
			rows[i][j] = min(changed, rows[i-1][j]+1, rows[i][j-1]+1)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				rows[i][j] = min(rows[i][j], rows[i-2][j-2]+1)
			}
		}
	}
	return rows[len(a)][len(b)]
}

// yamlTypes are the types the files decode into that yamlPlaces and
// yamlValues leave out, by the name Go gives them. They are read from the
// types themselves, so a block added to a file or to a request type is named
// without anyone remembering to:
//
//	login                      a block of the request
//	decoder.binary             a block of another block
//	an entry of login.steps    a mapping in a list or a mapping
//
// A block of the request is named without request, as yamlPlaces does.
var yamlTypes = sync.OnceValue(func() map[string]yamlType {
	places := map[string][]string{}
	keys := map[string][]string{}
	types := map[string]yamlType{}
	var inside []reflect.Type
	var visit func(t reflect.Type, path string, entry bool)
	visit = func(t reflect.Type, path string, entry bool) {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if slices.Contains(inside, t) {
			return
		}
		inside = append(inside, t)
		defer func() { inside = inside[:len(inside)-1] }()
		switch t.Kind() {
		case reflect.Slice, reflect.Map:
			types[t.String()] = yamlType{value: yamlWords(t)}
			visit(t.Elem(), path, true)
			return
		case reflect.Struct:
		default:
			return
		}
		place, named := yamlPlaces[t.Name()]
		if !named && path != "" {
			place = path
			if entry {
				place = "an entry of " + path
			}
			if !slices.Contains(places[t.String()], place) {
				places[t.String()] = append(places[t.String()], place)
			}
		}
		// The keys of a list's entries, of the request and of a whole file
		// are named alone.
		prefix := place + "."
		if place == "" || strings.Contains(place, " ") || t == requestConfigType {
			prefix = ""
		}
		goType := t.String()
		if t == requestConfigType {
			t = model.RequestViewType()
		}
		keys[goType] = slices.Sorted(maps.Keys(yamlFieldsOf(t)))
		for name, field := range yamlFieldsOf(t) {
			visit(t.Field(field).Type, prefix+name, false)
		}
	}
	for _, file := range []reflect.Type{reflect.TypeFor[model.Config](), reflect.TypeFor[model.StaticTargetFile](), discoveredTargetsDocument} {
		visit(file, "", false)
	}
	for goType, found := range places {
		slices.Sort(found)
		types[goType] = yamlType{place: strings.Join(found, " or ")}
	}
	for goType, of := range keys {
		known := types[goType]
		known.keys = of
		types[goType] = known
	}
	return types
})

// yamlWords says what a value of type t must be, as yamlValues does.
func yamlWords(t reflect.Type) string {
	if t.Kind() == reflect.Map {
		return "a mapping of names to " + yamlWordsOfMany(t.Elem())
	}
	return "a list of " + yamlWordsOfMany(t.Elem())
}

// yamlWordsOfMany is yamlWords of the entries of a list or a mapping.
func yamlWordsOfMany(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Struct, reflect.Map:
		return "mappings"
	case reflect.Slice:
		return "lists"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Float64:
		return "numbers"
	}
	return "values"
}

// shortTypeName drops a Go type's package: model.Collector is Collector.
func shortTypeName(goType string) string {
	return goType[strings.LastIndex(goType, ".")+1:]
}

// yamlFound describes the value the file has, from its YAML tag and text. A
// string is not quoted back: under --config.expand-env it may be a secret an
// environment reference put there, such as a password where a mapping
// belongs, and the error reaches the log and the reload status. The line
// number says where it is.
func yamlFound(tag, value string) string {
	switch tag {
	case "seq":
		return "a list"
	case "map":
		return "a mapping"
	case "str":
		return "a string"
	case "int", "float":
		return "the number " + value
	case "bool":
		return value
	case "null":
		return "an empty value"
	}
	return "!!" + tag
}

// parsedDocument is the first YAML document of b as nodes, one without any for
// b that is not YAML or is empty. A file is read by several checks before and
// beside the decoder, which reads the text. They share these nodes, and only
// read them: a file of tens of thousands of targets takes long to parse.
func parsedDocument(b []byte) *yaml.Node {
	var doc yaml.Node
	if yaml.Unmarshal(b, &doc) != nil {
		return &yaml.Node{}
	}
	return &doc
}

// refuseNotScalarKeys is notScalarKeys; tests set it to one that refuses
// nothing, to load a document as the loader did before it.
var refuseNotScalarKeys = hook.New(notScalarKeys)

// notScalarKeys refuses a document with a mapping key that is a sequence or
// a mapping, or an alias of one, anywhere in it, naming the line of every
// such key. It returns nil for a document without one, and for one that is
// not YAML (parsedDocument), which the decoder refuses in its own words.
//
// The files are read as the JSON their schemas describe, whose keys are
// text, and such a key has no text. The decoder refuses it in words that do
// not say so: as a value where a single one belongs, at the key's line
// ("expected a single value, not a list"), and two of them in one mapping
// as one key written twice (`mapping key "" already defined`), since it
// tells keys apart by their text and these have none. A key in an x- block
// that nobody merges in is refused too: the block is YAML of the file,
// written to be reused.
func notScalarKeys(doc *yaml.Node) error {
	var problems []string
	said := map[string]bool{}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		for i, child := range n.Content {
			if n.Kind == yaml.MappingNode && i%2 == 0 {
				// Two such keys of a kind on one line, as a flow mapping
				// writes them, are said once.
				if what := notScalarKind(child); what != "" {
					problem := fmt.Sprintf("line %d: a mapping key is %s; only scalar keys (text, numbers, booleans, null) can be read", child.Line, what)
					if !said[problem] {
						said[problem] = true
						problems = append(problems, problem)
					}
				}
			}
			walk(child)
		}
	}
	walk(doc)
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "; "))
}

// notScalarKind names what key is when it is a sequence or a mapping, or an
// alias of one, and is "" for any other key. An alias is not followed
// further: what it names is walked where it is written.
func notScalarKind(key *yaml.Node) string {
	kind, alias := key, ""
	if key.Kind == yaml.AliasNode && key.Alias != nil {
		kind, alias = key.Alias, "an alias of "
	}
	switch kind.Kind {
	case yaml.SequenceNode:
		return alias + "a sequence"
	case yaml.MappingNode:
		return alias + "a mapping"
	}
	return ""
}

// oneDocument refuses a second YAML document after the one dec has read of
// text: a file that goes on after --- would have everything after it ignored
// without a word. An empty document after a final --- is nothing, and is let be.
func oneDocument(dec *yaml.Decoder, text []byte) error {
	var next yaml.Node
	err := dec.Decode(&next)
	switch {
	case errors.Is(err, io.EOF):
		return nil
	case err != nil:
		return yamlError(model.YAMLSyntaxError(text, err))
	case len(next.Content) == 0 || next.Content[0].Kind == yaml.ScalarNode && next.Content[0].Tag == "!!null":
		return oneDocument(dec, text)
	}
	return fmt.Errorf("line %d: a second document starts here, after ---; the file must hold one, since the rest would be ignored", next.Content[0].Line)
}
