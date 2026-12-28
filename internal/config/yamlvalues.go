package config

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"gopkg.in/yaml.v3"
)

// The YAML decoder silently turns some values into others. A number with a
// fraction where a whole number belongs loses the fraction, so max_metrics:
// 0.5 is 0, the default, and max_concurrent_probes: 1.9 is 1. A key YAML
// reads as no value at all (null, ~ or nothing before the colon) is dropped
// from a mapping with its value, so value_map: {null: 0} maps nothing.
// Neither is what the file says, so both are refused, naming the key, the
// value and the line, in addition to whatever the decoder itself refuses.
//
// So is a value YAML reads as none (noValue): nothing after a colon or a
// dash, null or ~. The decoder drops such an entry of a list, so a rule meant
// under a bare dash goes missing silently. It treats the key of such a value
// as if it were not written. It takes such a value in a mapping for "" or 0,
// so value_map: {up: } maps up to that. The schemas refuse each, since a null
// is none of the types a key takes. So does the load, at every key, list and
// mapping of the files: the walk follows the types the schemas are generated
// from (configSchema), so a key added to them is checked without anyone
// remembering to.
//
// A value that YAML reads as a different kind than its key takes is refused
// too, although the decoder accepts it. The decoder hands a text key the
// text of whatever is written, so name: true is the name "true" and
// delimiter: 1 the character 1. Where a key takes a boolean, it reads the
// YAML 1.1 boolean words (yes, no, on, off, y and n) as booleans, though they
// are text to YAML now and to anything else that reads the file. The schemas
// say which keys take what. A free-text key, an expression among them, takes
// a number or a boolean as the text it spells, as the decoder reads it, so
// value: 1 and description: 404 need no quotes. A key the schemas restrict
// to text (one with allowed values or a pattern, which is a name, a host or
// one of a few words) takes neither, and a boolean is true or false. The
// load checks each key against its schema (schemaKinds), so an editor and
// the exporter flag the same value. A number or a boolean where only text is
// accepted is refused, with a hint to quote it if the text is meant or, for
// a key that takes one of a few words, which words they are. A word that is
// not a boolean where one is expected is refused, saying which of true and
// false it would have been read as.
//
// A number that YAML reads with a point or an exponent is read by its digits
// where a whole number is expected. The decoder makes a float64 of it and
// converts that, so 9007199254740993.0 became the whole number below it, and
// one past the range of the key's integer wrapped around or was refused as
// no whole number, depending on the platform's conversion: 9.3e18 was a
// negative number on amd64. Such a number is the whole number it is written
// as (model.ReadWholeNumber), as it is to a schema, which is handed the
// number and not how it was written. A number the key's integer does not
// hold is refused, naming the key, the number and the range. So is one past
// the range of a float64, such as 1e400, which the decoder takes for text
// (pastFloat64). One with a fraction is refused as before, however small the
// fraction. A number written with digits alone is left to the decoder, as
// before. An entry of request.accept_status, which the schemas take as a
// status written as a number or as text, is also read as the number it is
// (wholeNumberText). The decoder handed the exporter the number as written,
// 200.0 or 0xC8, which is no status to it, while it is the status 200 to a
// schema.

// valueKinds is what a schema says of a place in its file where a value is
// written, and of the places under it: whether the place takes only text,
// the values it is held to (if any), and what the keys of a block there, the
// entries of a list and the values of a mapping take in turn.
type valueKinds struct {
	textOnly bool
	allowed  []string
	// number is set of a place of text that takes a whole number too, from
	// least to most: an entry of request.accept_status.
	number      bool
	least, most int64
	// nameOrNumber is set of such a place whose text is a name, held to a
	// pattern (anyOf): a kubernetes source's port. It takes no boolean.
	nameOrNumber    bool
	keys            map[string]*valueKinds
	entries, values *valueKinds
}

// A place the schema does not have takes what the decoder takes.
func (k *valueKinds) key(name string) *valueKinds {
	if k == nil {
		return nil
	}
	return k.keys[name]
}

func (k *valueKinds) entry() *valueKinds {
	if k == nil {
		return nil
	}
	return k.entries
}

func (k *valueKinds) value() *valueKinds {
	if k == nil {
		return nil
	}
	return k.values
}

// ofRequestType is what a key of a request block of type rt takes there: what
// k says, held to the values rt has for it.
func (k *valueKinds) ofRequestType(rt *fetch.RequestType, key string) *valueKinds {
	if k == nil || rt == nil {
		return k
	}
	allowed := allowedByRequestType()[rt.Name][key]
	if len(allowed) == 0 {
		return k
	}
	held := *k
	held.allowed = allowed
	return &held
}

// writtenValues are the values a schema's enum allows, without "", which is
// the key left out (optionalEnum) and not a value to write.
func writtenValues(schema map[string]any) []string {
	var values []string
	allowed, _ := schema["enum"].([]string)
	for _, value := range allowed {
		if value != "" {
			values = append(values, value)
		}
	}
	return values
}

// kindsOf reads out of a schema which of its places take text alone: the
// ones whose type is string and nothing else, which schemaFor gives a key
// with allowed values or a pattern and a rule gives a key by saying so.
func kindsOf(schema map[string]any) *valueKinds {
	kinds := &valueKinds{textOnly: schema["type"] == "string"}
	if types, _ := schema["type"].([]string); slices.Contains(types, "integer") {
		least, hasLeast := schema["minimum"].(int)
		most, hasMost := schema["maximum"].(int)
		kinds.number, kinds.least, kinds.most = hasLeast && hasMost, int64(least), int64(most)
		_, kinds.nameOrNumber = schema["anyOf"]
	}
	if kinds.textOnly {
		kinds.allowed = writtenValues(schema)
	}
	if properties, _ := schema["properties"].(map[string]any); len(properties) > 0 {
		kinds.keys = make(map[string]*valueKinds, len(properties))
		for key, sub := range properties {
			kinds.keys[key] = kindsOf(sub.(map[string]any))
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		kinds.entries = kindsOf(items)
	}
	if values, ok := schema["additionalProperties"].(map[string]any); ok {
		kinds.values = kindsOf(values)
	}
	return kinds
}

// schemaKinds is what the schema of a file of type t says its places take.
// It is read once from the schema the type's rules give, so a key that comes
// to be held to values or a pattern is held to text by the load without
// being listed here. A type that is not a file's type has none.
func schemaKinds(t reflect.Type) *valueKinds {
	return kindsByFile()[t]
}

var kindsByFile = sync.OnceValue(func() map[reflect.Type]*valueKinds {
	return map[reflect.Type]*valueKinds{
		reflect.TypeFor[model.Config]():           kindsOf(configSchema()),
		reflect.TypeFor[collectorFile]():          kindsOf(collectorFileSchema()),
		reflect.TypeFor[model.StaticTargetFile](): kindsOf(staticTargetsSchema()),
		// A static target file's discovered_targets, read apart from the
		// rest (staticdiscovery.go).
		discoveredTargetsDocument: kindsOf(staticTargetsSchema()),
		// One collector on its own, as the Collectors page reads it
		// (ParseCollector): what an entry of a collector file's list takes.
		reflect.TypeFor[model.Collector](): kindsOf(collectorFileSchema()).key(collectorFileKey).entry(),
	}
})

// writtenAt is the place of a value, for a message about what is written
// there: the key, and where the value is an entry of the key's list or a
// value of its mapping, which one.
type writtenAt struct {
	key    string
	entry  int
	mapKey string
	inMap  bool
}

func (at writtenAt) String() string {
	switch {
	case at.entry > 0:
		return fmt.Sprintf("%s entry %d", at.key, at.entry)
	case at.inMap:
		return fmt.Sprintf("%s key %q", at.key, at.mapKey)
	}
	return at.key
}

// yamlBooleanWords are the words the decoder reads as a boolean where a key
// takes one, though YAML reads each as text: what YAML 1.1 had beside true
// and false.
var yamlBooleanWords = map[string]bool{
	"y": true, "Y": true, "yes": true, "Yes": true, "YES": true, "on": true, "On": true, "ON": true,
	"n": false, "N": false, "no": false, "No": false, "NO": false, "off": false, "Off": false, "OFF": false,
}

// withValueProblems adds to a decoding error, or to no error, the values of
// the document that the decoder would change silently. decoded points to
// what the document was decoded into. withValueProblems writes into it the
// whole numbers written with a point or an exponent as the numbers they are,
// and the entries of request.accept_status written as a number as the
// statuses they are.
func withValueProblems(err error, document *yaml.Node, decoded any) error {
	problems, readAgain := checkValues(document, reflect.ValueOf(decoded).Elem())
	var typeErr *yaml.TypeError
	// What the decoder said of a number that is read again here is said
	// here, once, or is no mistake.
	if errors.As(err, &typeErr) && len(readAgain) > 0 {
		kept := slices.DeleteFunc(slices.Clone(typeErr.Errors), func(message string) bool { return readAgain[message] })
		err = nil
		if len(kept) > 0 {
			typeErr = &yaml.TypeError{Errors: kept}
			err = typeErr
		}
	}
	if len(problems) == 0 {
		return err
	}
	switch {
	case err == nil:
		return &yaml.TypeError{Errors: problems}
	case errors.As(err, &typeErr):
		return &yaml.TypeError{Errors: append(slices.Clone(typeErr.Errors), problems...)}
	}
	// Not YAML, or empty: there is nothing to add to that.
	return err
}

// yamlFields holds the yaml keys of the fields of each struct type the walk
// came to, by their keys (yamlFieldsOf).
var yamlFields sync.Map

// yamlFieldsOf is the index of each field of the struct type t that is read
// from YAML, by its key, read from the tags once for each type.
func yamlFieldsOf(t reflect.Type) map[string]int {
	if known, ok := yamlFields.Load(t); ok {
		return known.(map[string]int)
	}
	fields := map[string]int{}
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("yaml"), ",")
		if name != "" && name != "-" {
			fields[name] = i
		}
	}
	known, _ := yamlFields.LoadOrStore(t, fields)
	return known.(map[string]int)
}

// writtenRequestType is the request type a request block written as n names, nil
// when it names none this build has, which the validation refuses on its own.
func writtenRequestType(n *yaml.Node) *fetch.RequestType {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for _, entry := range model.DecodedEntries(n) {
		value := resolveAlias(entry.Value)
		if model.KeyName(entry.Key) != "type" || value == nil || value.Kind != yaml.ScalarNode {
			continue
		}
		if rt := fetch.RequestTypes[value.Value]; rt != nil {
			return rt
		}
	}
	return nil
}

// allowedByRequestType are the values of the request keys that a request type
// holds to fewer than the key has over all types, such as starttls, by type
// and then by key.
var allowedByRequestType = sync.OnceValue(func() map[string]map[string][]string {
	shared := sharedKeyRules("collectors[].request", nil)
	allowed := map[string]map[string][]string{}
	for _, name := range fetch.BuiltRequestTypes() {
		keys := commonKeyRules(fetch.RequestTypes[name])
		maps.Copy(keys, shared[name])
		allowed[name] = map[string][]string{}
		for key, rule := range keys {
			if values := writtenValues(rule.(map[string]any)); len(values) > 0 {
				allowed[name][key] = values
			}
		}
	}
	return allowed
})

// checkValues walks the document beside decoded, the value it is decoded
// into, as the decoder does: an alias is what it names, a key that is an
// alias is the key it names (model.KeyName), and a merge key supplies the
// keys of what it merges in that the mapping does not set itself
// (model.DecodedEntries). Only a value the decoder uses is checked, where it
// is written. A value in an anchor that the merging mapping overrides is not
// that mapping's mistake, and a value that is used is reported at its own
// line.
//
// It writes into decoded what is read again here: a whole number written with
// a point or an exponent, and a number at a text place that takes one.
// readAgain holds the decoder's messages about such values, which are
// reported here instead.
func checkValues(document *yaml.Node, decoded reflect.Value) (problems []string, readAgain map[string]bool) {
	if len(document.Content) == 0 {
		return nil, nil
	}
	w := valueWalk{readAgain: map[string]bool{}, visiting: map[*yaml.Node]bool{}}
	w.walk(document.Content[0], decoded.Type(), decoded, writtenAt{key: "the document"}, schemaKinds(decoded.Type()))
	return w.problems, w.readAgain
}

// valueWalk is checkValues's walk of a document beside the value decoded
// from it.
type valueWalk struct {
	problems  []string
	readAgain map[string]bool
	// visiting are the nodes the walk is inside, so a node that holds
	// itself, which the decoder refuses, ends it.
	visiting map[*yaml.Node]bool
	// written counts the values the walk writes into the decoded value,
	// and foreignDepth is above zero within the value of a request key its
	// type does not take.
	written, foreignDepth int
}

func (w *valueWalk) problem(format string, args ...any) {
	w.problems = append(w.problems, fmt.Sprintf(format, args...))
}

// walk checks n, the document's node of a value of type t. at is the
// place for a message, kinds what its schema says the place takes, and out
// the value decoded there, which is not valid where nothing was.
func (w *valueWalk) walk(n *yaml.Node, t reflect.Type, out reflect.Value, at writtenAt, kinds *valueKinds) {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n == nil || w.visiting[n] {
		return
	}
	w.visiting[n] = true
	defer delete(w.visiting, n)
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
		if out.IsValid() {
			out = out.Elem()
		}
	}
	// A request block is walked as it is read: as its common part and
	// every request type's own keys (model.RequestView). What the walk
	// writes into the view is written back into the block. The value of a
	// key that the block's request type does not take is held to no kind.
	// The key is refused for that, whatever its value
	// (fetch.ValidateRequest). It is not told the values of another type's
	// key, which would point the wrong way. A value that is none is refused
	// there as anywhere.
	var rt *fetch.RequestType
	if t == requestConfigType {
		rt = writtenRequestType(n)
		t = model.RequestViewType()
		if out.IsValid() && out.CanAddr() {
			request := out.Addr().Interface().(*model.RequestConfig)
			view, before := model.RequestView(request), w.written
			defer func() {
				if w.written != before {
					model.StoreRequestView(view, request)
				}
			}()
			out = view
		} else {
			out = reflect.Value{}
		}
	}
	switch t.Kind() {
	case reflect.Struct:
		w.structFields(n, t, out, kinds, rt)
	case reflect.Slice:
		w.sliceEntries(n, t, out, at.key, kinds)
	case reflect.Map:
		w.mapEntries(n, t, at.key, kinds)
	case reflect.String:
		w.text(n, out, at, kinds)
	case reflect.Bool:
		if w.foreignDepth > 0 || n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
			return
		}
		if meant, word := yamlBooleanWords[n.Value]; word {
			w.problem("line %d: %s is written %s, which YAML reads as text, not as a boolean; write %t", n.Line, at, n.Value, meant)
		}
	case reflect.Int, reflect.Int64:
		w.wholeNumber(n, t, out, at.key)
	}
}

// structFields walks the keys of a mapping read into a struct of type t.
// rt is the request type of a request block, nil anywhere else and for a type
// this build does not have. The value of a key rt does not take is held to no
// kind.
func (w *valueWalk) structFields(n *yaml.Node, t reflect.Type, out reflect.Value, kinds *valueKinds, rt *fetch.RequestType) {
	if n.Kind != yaml.MappingNode {
		return
	}
	fields := yamlFieldsOf(t)
	for _, entry := range model.DecodedEntries(n) {
		name := model.KeyName(entry.Key)
		field, ok := fields[name]
		switch {
		case !ok:
		case noValue(entry.Value):
			w.problem("line %d: %s %s, which YAML reads as no value at all; write its value, or take the key out", entry.Key.Line, name, noValueAfterColon(entry.Value))
		case rt != nil && name != "type" && !rt.Takes(name):
			w.foreignDepth++
			w.walk(entry.Value, t.Field(field).Type, reflect.Value{}, writtenAt{key: name}, nil)
			w.foreignDepth--
		default:
			var value reflect.Value
			if out.IsValid() {
				value = out.Field(field)
			}
			w.walk(entry.Value, t.Field(field).Type, value, writtenAt{key: name}, kinds.key(name).ofRequestType(rt, name))
		}
	}
}

// sliceEntries walks the entries of a sequence read into a list of type t,
// the value of key.
func (w *valueWalk) sliceEntries(n *yaml.Node, t reflect.Type, out reflect.Value, key string, kinds *valueKinds) {
	if n.Kind != yaml.SequenceNode {
		return
	}
	for i, item := range n.Content {
		if entry := resolveAlias(item); noValue(entry) {
			how := "is written " + entry.Value
			if entry.Value == "" {
				how = "is a dash with nothing after it"
			}
			w.problem("line %d: %s entry %d %s, which YAML reads as no value at all, so the entry would be left out without a word; write %s there, or take the entry out", item.Line, key, i+1, how, yamlEntry(t.Elem()))
			continue
		}
		var value reflect.Value
		// The decoder leaves out of the list what it takes for no value,
		// which is refused above: past one, the entries are not where the
		// document has them.
		if out.IsValid() && out.Len() == len(n.Content) {
			value = out.Index(i)
		}
		w.walk(item, t.Elem(), value, writtenAt{key: key, entry: i + 1}, kinds.entry())
	}
}

// mapEntries walks the entries of a mapping read into a map of type t, the
// value of key.
func (w *valueWalk) mapEntries(n *yaml.Node, t reflect.Type, key string, kinds *valueKinds) {
	if n.Kind != yaml.MappingNode {
		return
	}
	for _, entry := range model.DecodedEntries(n) {
		if named := resolveAlias(entry.Key); named != nil && named.Kind == yaml.ScalarNode && named.ShortTag() == "!!null" {
			written := named.Value
			if written == "" {
				written = "nothing"
			}
			w.problem("line %d: %s has the key %s, which YAML reads as no key at all, so the entry would be dropped; to use that text as the key, quote it", entry.Key.Line, key, written)
		}
		if noValue(entry.Value) {
			w.problem("line %d: %s key %q %s, which YAML reads as no value at all; write its value, or take the key out", entry.Key.Line, key, model.KeyName(entry.Key), noValueAfterColon(entry.Value))
			continue
		}
		// A value of a mapping is not one to write into: no mapping of the
		// files has whole numbers or statuses.
		w.walk(entry.Value, t.Elem(), reflect.Value{}, writtenAt{key: key, mapKey: model.KeyName(entry.Key), inMap: true}, kinds.value())
	}
}

// text checks a scalar read into a string: a whole number written another
// way at a place that takes one is written into out as its digits, and a
// number or a boolean at a place that takes text alone is refused.
func (w *valueWalk) text(n *yaml.Node, out reflect.Value, at writtenAt, kinds *valueKinds) {
	if w.foreignDepth > 0 {
		return
	}
	if n.Kind == yaml.ScalarNode && kinds != nil && kinds.number && out.CanSet() {
		if text, ok := wholeNumberText(n, kinds.least, kinds.most); ok {
			out.SetString(text)
			w.written++
		}
		// A name or a whole number, never a boolean, which the schema
		// refuses too.
		if kinds.nameOrNumber && n.ShortTag() == "!!bool" {
			w.problem("line %d: %s is written %s, which YAML reads as a boolean; write text or a whole number", n.Line, at, n.Value)
		}
		return
	}
	if n.Kind != yaml.ScalarNode || kinds == nil || !kinds.textOnly {
		return
	}
	var reads string
	switch n.ShortTag() {
	case "!!bool":
		reads = "a boolean"
	case "!!int", "!!float":
		reads = "a number"
	default:
		return
	}
	// Quoted, a number or a boolean is no value of a key that takes one of
	// a few words, so that key is told the words.
	advice := fmt.Sprintf("to use that text there, quote it: %q", n.Value)
	if len(kinds.allowed) > 0 {
		advice = "write one of " + strings.Join(kinds.allowed, ", ")
	}
	w.problem("line %d: %s is written %s, which YAML reads as %s, not as text; %s", n.Line, at, n.Value, reads, advice)
}

// wholeNumber checks a scalar read into a whole number of type t, the
// value of key: one written with a point or an exponent, or past a
// float64's range, is read here, and written into out, and the decoder's
// message about it is left out (readAgain).
func (w *valueWalk) wholeNumber(n *yaml.Node, t reflect.Type, out reflect.Value, key string) {
	// A duration and a size read themselves, and say what they take.
	if w.foreignDepth > 0 || t == durationType || t == byteSizeType || n.Kind != yaml.ScalarNode || (n.ShortTag() != "!!float" && !pastFloat64(n)) {
		return
	}
	whole, isWhole := model.ReadWholeNumber(n.Value)
	if !isWhole && n.ShortTag() != "!!float" {
		return
	}
	if !isWhole {
		// A fraction, however small, is refused as it was; what is no
		// number at all, infinity and not-a-number, is the decoder's to
		// refuse.
		if _, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64); err == nil {
			w.readAgain[decoderRefusal(n, t)] = true
			w.problem("line %d: %s is %s, which is not a whole number", n.Line, key, n.Value)
		}
		return
	}
	w.readAgain[decoderRefusal(n, t)] = true
	value, held := whole.Int(t.Bits())
	if !held {
		least := int64(-1) << (t.Bits() - 1)
		w.problem("line %d: %s is %s, which is past the whole numbers it holds, %d to %d; write a whole number in that range", n.Line, key, n.Value, least, -(least + 1))
		return
	}
	if out.CanSet() {
		out.SetInt(value)
		w.written++
	}
}

// yamlFloat is a number as YAML 1.2 writes one with a point or an exponent,
// as the YAML decoder matches it, its underscores left out.
var yamlFloat = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)

// pastFloat64 reports whether a scalar is a number written with a point or
// an exponent past the range of a float64, such as 1e400. The YAML decoder
// fails to make a float64 of it and reads it as text. The scalar is plain
// and untagged, since quoted or tagged !!str it is text to YAML too. To YAML
// 1.2, and to a schema in an editor, it is a number.
func pastFloat64(n *yaml.Node) bool {
	return n.Tag == "!!str" && n.Style == 0 && yamlFloat.MatchString(strings.ReplaceAll(n.Value, "_", ""))
}

// decoderRefusal is what the YAML decoder says of a scalar it cannot decode
// into a value of type t, as its decode.go words it, the value cut short.
func decoderRefusal(n *yaml.Node, t reflect.Type) string {
	value := n.Value
	if len(value) > 10 {
		value = value[:7] + "..."
	}
	return fmt.Sprintf("line %d: cannot unmarshal %s `%s` into %s", n.Line, n.ShortTag(), value, t)
}

// wholeNumberText is the text of the whole number that a scalar YAML reads as
// a number stands for, at a text place that takes a whole number from least
// to most beside text, when it is one in that range. 200.0, 2e2, 0xC8, 0o310
// and 2_00 are 200, which an entry of request.accept_status takes as a
// number, while the text it was handed as written is no status. Digits
// alone, with a sign or leading zeros, are the decimal number they spell:
// +200 and 0200 are 200, as YAML 1.2 reads them, while the text as written
// passed the load and matched no status. A number out of the range, or not
// a whole number, is left as written, for whatever reads the text to refuse.
func wholeNumberText(n *yaml.Node, least, most int64) (string, bool) {
	// Text, quoted, is what reads it to take or refuse as it is.
	tag := n.ShortTag()
	if tag != "!!int" && tag != "!!float" {
		return "", false
	}
	var v int64
	switch decimal, err := strconv.ParseInt(n.Value, 10, 64); {
	case err == nil:
		v = decimal
	case tag == "!!int":
		if n.Decode(&v) != nil {
			return "", false
		}
	default:
		whole, isWhole := model.ReadWholeNumber(n.Value)
		var held bool
		if v, held = whole.Int(64); !isWhole || !held {
			return "", false
		}
	}
	if v < least || v > most {
		return "", false
	}
	return strconv.FormatInt(v, 10), true
}

// resolveAlias is the node an alias stands for, and any other node itself.
func resolveAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// noValue reports whether a node, an alias followed to what it names, is a
// value YAML reads as none: nothing at all, null or ~, in any of the
// spellings YAML takes for them. Text that is empty, "", is a value.
func noValue(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

// noValueAfterColon says how a key's value that is none was written.
func noValueAfterColon(value *yaml.Node) string {
	if value.Value == "" {
		return "has nothing after its colon"
	}
	return "is written " + value.Value
}

// yamlEntry names what an entry of a list of t is, for a message that says
// what to write in the place of one that is empty.
func yamlEntry(t reflect.Type) string {
	if place, ok := yamlPlaces[t.Name()]; ok && t.Kind() == reflect.Struct {
		return place
	}
	return "a value"
}
