package repository

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"gopkg.in/yaml.v3"
)

// strictProblems checks what the validator of schema_test.go lets through
// and a validator of JSON Schema does not: maxLength, the length of a string
// in characters, so a character of several bytes is one.
func strictProblems(schema map[string]any, value any, path string) []string {
	var problems []string
	switch x := value.(type) {
	case string:
		if most, ok := schema["maxLength"].(float64); ok && float64(utf8.RuneCountInString(x)) > most {
			problems = append(problems, fmt.Sprintf("%s: %q is longer than %v", path, x, most))
		}
	case map[string]any:
		properties, _ := schema["properties"].(map[string]any)
		for key, item := range x {
			if sub, ok := properties[key].(map[string]any); ok {
				problems = append(problems, strictProblems(sub, item, path+"."+key)...)
			}
		}
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i, item := range x {
				problems = append(problems, strictProblems(items, item, fmt.Sprintf("%s[%d]", path, i))...)
			}
		}
	}
	return problems
}

// schemaProblems are the problems a schema finds in a document.
func schemaProblems(t *testing.T, schema map[string]any, document string) []string {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(document), &doc); err != nil {
		t.Fatalf("not YAML: %v\n%s", err, document)
	}
	var value any
	if len(doc.Content) > 0 {
		value = documentValue(doc.Content[0])
	}
	return append(validateAgainstSchema(schema, value), strictProblems(schema, value, "")...)
}

// documentValue is a YAML document as a validator of JSON Schema is handed
// it by an editor, made of the document as it is written: a mapping is an
// object of the keys the decoder reads (model.DecodedEntries), each by its
// text, since a key of JSON is text however YAML reads it, so that
// value_map: {1: running} has the key "1"; a key YAML reads as none is
// dropped with its value, as the decoder drops it; a scalar is null, a
// boolean or a number where YAML reads it as one, and its text otherwise,
// which is what a date written without quotes is to YAML 1.2 and to an
// editor. Decoding the document into a value of any kind, as the validator
// was handed it before, made of such a date a time, which is none of the
// types of JSON, and of a mapping with a key that is not text something
// that was no object: the schemas were then said to refuse what they take.
func documentValue(n *yaml.Node) any {
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	switch n.Kind {
	case yaml.MappingNode:
		object := map[string]any{}
		for _, entry := range model.DecodedEntries(n) {
			// A key that is an alias is the key its anchor holds, as YAML,
			// and so an editor, reads it.
			key := entry.Key
			for key.Kind == yaml.AliasNode {
				key = key.Alias
			}
			if key.Kind == yaml.ScalarNode && key.ShortTag() == "!!null" {
				continue
			}
			object[model.KeyName(entry.Key)] = documentValue(entry.Value)
		}
		return object
	case yaml.SequenceNode:
		list := make([]any, len(n.Content))
		for i, item := range n.Content {
			list[i] = documentValue(item)
		}
		return list
	}
	switch n.ShortTag() {
	case "!!null":
		return nil
	case "!!bool":
		var boolean bool
		if n.Decode(&boolean) == nil {
			return boolean
		}
	case "!!int", "!!float":
		var number float64
		if n.Decode(&number) == nil {
			return number
		}
	}
	return n.Value
}

// The validator takes maximum as it takes minimum: a number above it is
// refused, one at it or below it taken, and text is not a number's to
// bound. A duration's schema is made of both: the number 0 and no other.
func TestTheSchemaValidatorChecksMaximum(t *testing.T) {
	schema := map[string]any{"type": []any{"string", "integer"}, "minimum": float64(0), "maximum": float64(0), "pattern": "^[0-9]+s$"}
	for _, taken := range []any{float64(0), "30s", "0s"} {
		if errs := validateAgainstSchema(schema, taken); len(errs) != 0 {
			t.Errorf("%v is refused: %v", taken, errs)
		}
	}
	for _, refused := range []any{float64(1), float64(30), float64(-1), 1.5, "30", true} {
		if errs := validateAgainstSchema(schema, refused); len(errs) == 0 {
			t.Errorf("%v is taken", refused)
		}
	}
	if errs := validateAgainstSchema(map[string]any{"maximum": float64(10)}, float64(11)); len(errs) != 1 || !strings.Contains(errs[0], "11 is above 10") {
		t.Errorf("11 under a maximum of 10: %v", errs)
	}
	if errs := validateAgainstSchema(map[string]any{"maximum": float64(10)}, float64(10)); len(errs) != 0 {
		t.Errorf("10 under a maximum of 10: %v", errs)
	}
}

// The validator takes for an integer what a validator of JSON Schema does: a
// number without a fraction, however large, since a schema is handed a
// number and not its spelling. It once asked whether the number came back
// from an int64, which 2^63 and 1e19 do not, so that a size past the range
// was said to be refused by a schema that takes it. Infinity and
// not-a-number, which YAML can write and JSON cannot, are no integers.
func TestTheSchemaValidatorTakesAWholeNumberForAnIntegerHoweverLarge(t *testing.T) {
	schema := map[string]any{"type": "integer"}
	for _, taken := range []float64{0, -3, 1e3, 1 << 53, 1 << 63, 1e19, 1e300} {
		if errs := validateAgainstSchema(schema, taken); len(errs) != 0 {
			t.Errorf("%v is refused: %v", taken, errs)
		}
	}
	for _, refused := range []any{1.5, 0.1, 1e-300, math.Inf(1), math.Inf(-1), math.NaN(), "1", true} {
		if errs := validateAgainstSchema(schema, refused); len(errs) == 0 {
			t.Errorf("%v is taken", refused)
		}
	}
}

// A key of one of the files that have a schema, for the tables that hold the
// schemas and the exporter to one verdict on a key left out, written "",
// written well and written badly (checkSchemaKeys). The tables are the list
// of the keys a schema holds to allowed values, a pattern or a length, each
// type's in the file with that type's build constraint, and a test of the
// build with every type fails when a schema has such a key that no table
// has (TestEveryConstrainedKeyOfTheSchemasIsInATable).

// keyFile is the file a key is written in.
type keyFile int

const (
	// inConfiguration is the configuration, and a collector file too when
	// the document holds collectors alone.
	inConfiguration keyFile = iota
	// inTargetFile is the static target file, loaded beside the row's
	// configuration.
	inTargetFile
)

type schemaKey struct {
	// key is the key as the schema's path names it, with [] for an entry
	// of a list and {} for a key of a mapping; of tells apart the rows of
	// one key.
	key, of string
	file    keyFile
	// document is the file with the place of the key, at, which setting
	// takes with the key's value for its %s. A row of the target file
	// names the configuration its collectors are in.
	document, at, setting string
	configuration         string
	// valid and invalid are a value both take and one both refuse, where
	// the key has such a value: free text has no invalid one.
	valid, invalid string
	// absent and empty say whether both take the file without the key,
	// and with the key written "". A key taken both ways loads as the
	// same thing both ways: "" is the key left out.
	absent, empty bool
	// duration marks a duration key, which is put through the ways a
	// duration is written too; zero is what the exporter refuses a zero
	// with in a key that needs more, which the schemas refuse too, and
	// empty where zero is taken.
	duration bool
	zero     string
	// size marks a key that takes a size, which is put through the ways a
	// number of bytes is written too (sizeForms).
	size bool
	// built marks a row of an opt-in request type, whose collector the
	// committed schemas, the default build's, have no type for: its
	// documents are checked against the schemas this binary generates, in
	// a build with the type (builtKeySchemas).
	built bool
	// booleanAlone and numberAlone are what the exporter alone refuses the
	// key with, written as the boolean true and as the number 1, where the
	// key takes more than text and what is wrong with that text is not a
	// schema's to tell: a collector of that name there is none of, a
	// directory that is not absolute.
	booleanAlone, numberAlone string
}

// name is the key with what tells its row apart.
func (k schemaKey) name() string {
	if k.of == "" {
		return k.key
	}
	return k.key + ", " + k.of
}

// written is the row's file with the key written as value, and without the
// key for a value of nothing.
func (k schemaKey) written(t *testing.T, value string) string {
	t.Helper()
	if strings.Count(k.document, k.at) != 1 {
		t.Fatalf("%s: the document has %q %d times", k.name(), k.at, strings.Count(k.document, k.at))
	}
	if value == "" {
		return strings.Replace(k.document, k.at, "", 1)
	}
	return strings.Replace(k.document, k.at, fmt.Sprintf(k.setting, value), 1)
}

// keySchemas are the schemas of the configuration, of a collector file and
// of the static target file.
type keySchemas struct {
	configuration, collectorFile, targetFile map[string]any
}

// loadKeySchemas are the committed schemas.
func loadKeySchemas(t *testing.T) keySchemas {
	t.Helper()
	return keySchemas{configuration: loadSchema(t), collectorFile: loadSchemaFile(t, collectorFileSchemaFile), targetFile: loadSchemaFile(t, staticTargetsSchemaFile)}
}

// builtKeySchemas are the schemas this binary generates (builtSchema), for
// the rows of an opt-in request type, which the committed schemas, the
// default build's, have no type for.
func builtKeySchemas(t *testing.T) keySchemas {
	t.Helper()
	return keySchemas{configuration: builtSchema(t, configSchemaFile), collectorFile: builtSchema(t, collectorFileSchemaFile), targetFile: builtSchema(t, staticTargetsSchemaFile)}
}

// schemaNode is the part of a schema that describes the key at path, written
// as a row's key is.
func schemaNode(t *testing.T, schema map[string]any, path string) map[string]any {
	t.Helper()
	node := schema
	for part := range strings.SplitSeq(path, ".") {
		// A value of a mapping, as keep.* is a login's.
		if part == "*" {
			next, ok := node["additionalProperties"].(map[string]any)
			if !ok {
				t.Fatalf("the schema has no %s", path)
			}
			node = next
			continue
		}
		properties, _ := node["properties"].(map[string]any)
		next, ok := properties[strings.TrimRight(part, "[]{}")].(map[string]any)
		switch {
		case !ok:
			t.Fatalf("the schema has no %s", path)
		case strings.HasSuffix(part, "[]"):
			next, ok = next["items"].(map[string]any)
		case strings.HasSuffix(part, "{}"):
			next, ok = next["propertyNames"].(map[string]any)
		}
		if !ok {
			t.Fatalf("the schema has no %s", path)
		}
		node = next
	}
	return node
}

// writtenRequestType finds the request type of a row's collector.
var writtenRequestType = regexp.MustCompile(`request:\s+(?:\S.*\s+)*?type: (\w+)`)

// heldByRequestType is node, the schema's of a key of a collector's request,
// or what the schema holds the key to under the request type of the row's
// collector, where that names fewer values: starttls has its own for each.
func heldByRequestType(t *testing.T, schema map[string]any, key schemaKey, node map[string]any) map[string]any {
	t.Helper()
	name, ofRequest := strings.CutPrefix(key.key, "collectors[].request.")
	written := writtenRequestType.FindStringSubmatch(key.document)
	if !ofRequest || strings.Contains(name, ".") || written == nil {
		return node
	}
	conditions, _ := schemaNode(t, schema, "collectors[].request")["allOf"].([]any)
	for _, condition := range conditions {
		condition := condition.(map[string]any)
		of, _ := condition["if"].(map[string]any)["properties"].(map[string]any)["type"].(map[string]any)
		properties, _ := condition["then"].(map[string]any)["properties"].(map[string]any)
		if held, ok := properties[name].(map[string]any); ok && of["const"] == written[1] && held["enum"] != nil {
			return held
		}
	}
	return node
}

// checkedFile is one of the files a row's document is: check gives what the
// schema finds wrong with a document, what the exporter loaded and the error
// of loading it.
type checkedFile struct {
	name  string
	check func(t *testing.T, document string) (problems []string, loaded any, err error)
}

// withoutWritten is collectors without the text their file writes each as
// (model.Collector.Written), which differs as the documents compared do:
// what the collectors are is the rest.
func withoutWritten(collectors []model.Collector) []model.Collector {
	for i := range collectors {
		collectors[i].Written = nil
	}
	return collectors
}

// files are the files a row's document is checked as.
func (k schemaKey) files(t *testing.T, schemas keySchemas) []checkedFile {
	t.Helper()
	if k.file == inConfiguration {
		files := []checkedFile{{"the configuration", func(t *testing.T, document string) ([]string, any, error) {
			t.Helper()
			cfg, err := config.Load(testutil.WriteFile(t, "config.yaml", document))
			var loaded any
			if err == nil {
				loaded = []any{withoutWritten(cfg.Collectors), cfg.OTLP, cfg.Web}
			}
			return schemaProblems(t, schemas.configuration, document), loaded, err
		}}}
		if strings.HasPrefix(k.document, "collectors:\n") && strings.HasPrefix(k.key, "collectors[]") || strings.HasPrefix(k.key, "defaults.") {
			// A collector file is loaded as the configuration listing it is.
			files = append(files, checkedFile{"a collector file", func(t *testing.T, document string) ([]string, any, error) {
				t.Helper()
				dir := t.TempDir()
				testutil.WriteIn(t, dir, "collectors.yaml", document)
				cfg, err := config.Load(testutil.WriteIn(t, dir, "config.yaml", "collector_files: [collectors.yaml]\n"))
				var loaded any
				if err == nil {
					loaded = withoutWritten(cfg.Collectors)
				}
				return schemaProblems(t, schemas.collectorFile, document), loaded, err
			}})
		}
		return files
	}
	if k.file != inTargetFile {
		t.Fatalf("%s: the row is of no file that has a schema", k.name())
	}
	cfg, err := config.Load(testutil.WriteFile(t, "config.yaml", k.configuration))
	if err != nil {
		t.Fatalf("%s: its configuration: %v", k.name(), err)
	}
	return []checkedFile{{"the target file", func(t *testing.T, document string) ([]string, any, error) {
		t.Helper()
		file, err := config.LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", document))
		if err == nil {
			err = config.ValidateStaticTargets(file)
		}
		if err == nil {
			err = config.ValidateStaticTargetsAgainst(file, cfg)
		}
		return schemaProblems(t, schemas.targetFile, document), file, err
	}}}
}

// durationForms are the ways a duration is written that are not text to
// YAML, and the text beside them: whether the schemas and the exporter take
// each in a key that takes zero.
var durationForms = []struct {
	written     string
	zero, taken bool
}{
	{`0`, true, true}, {`"0"`, true, true}, {`0s`, true, true}, {`"0s"`, true, true},
	{`-0`, true, true}, {`+0`, true, true},
	{`"30s"`, false, true}, {`30s`, false, true},
	{`30`, false, false}, {`1.5`, false, false}, {`-5`, false, false}, {`true`, false, false},
}

// zerosOfAnotherSpelling are numbers YAML reads as 0 that are not written
// 0: the schemas, which are handed the number, take each for the zero it
// is, and the exporter, which reads how it is written, refuses each as no
// duration. With a duration too long to be held, this is what the schemas
// and the exporter differ on in a duration, and it is documented with the
// schemas (docs/CONFIGURATION.md, Editor support).
var zerosOfAnotherSpelling = []string{`0.0`, `00`, `0x0`, `0e0`, `-0.0`, `0_0`}

// sizeForms are the ways a number of bytes is written at a key that takes a
// size, each large enough for the key that has a least size: whether the
// schemas and the exporter take it, or what the exporter alone refuses it
// with. A number YAML reads as one is a size when it is a whole number of
// bytes, however it is written — with an exponent, with a fraction of zero,
// with a sign — since a schema is handed the number and not its spelling;
// with a fraction, negative, or no number at all, it is refused by both; and
// in quotes it is text, which the pattern of a size holds to a whole number
// or a number with a unit. What is left to the exporter alone is what a
// schema cannot tell: the range, and a fraction that the number a schema is
// handed, a float64, does not hold.
var sizeForms = []struct {
	written string
	taken   bool
	alone   string
}{
	{written: `100000000`, taken: true}, {written: `+100000000`, taken: true}, {written: `"100000000"`, taken: true}, {written: `128MiB`, taken: true},
	{written: `1e8`, taken: true}, {written: `1E8`, taken: true}, {written: `1e+8`, taken: true}, {written: `+1e8`, taken: true},
	{written: `100000000.0`, taken: true}, {written: `100000000.`, taken: true}, {written: `2.5e8`, taken: true}, {written: `2.50e8`, taken: true},
	{written: `.5e9`, taken: true}, {written: `1000000000e-1`, taken: true}, {written: `9007199254740993.0`, taken: true}, {written: `9.223372036854775807e18`, taken: true},
	{written: `1.5`}, {written: `100000000.5`}, {written: `1e-1`}, {written: `2.55e1`}, {written: `-1e8`}, {written: `-100000000.0`}, {written: `-1`},
	{written: `.inf`}, {written: `-.inf`}, {written: `.nan`},
	{written: `"1e8"`}, {written: `'1E8'`}, {written: `"100000000.0"`}, {written: `'2.5e8'`}, {written: `"1.5"`}, {written: `"+100000000"`},
	{written: `1e19`, alone: `size 1e19 is too large; a size is under 8EiB, which is 2^63 bytes`},
	{written: `9223372036854775808`, alone: `size 9223372036854775808 is too large; a size is under 8EiB, which is 2^63 bytes`},
	{written: `9223372036854775808.0`, alone: `size 9223372036854775808.0 is too large; a size is under 8EiB, which is 2^63 bytes`},
	{written: `8388608TiB`, alone: `size "8388608TiB" is too large; a size is under 8EiB, which is 2^63 bytes`},
	{written: `100000000.00000000000000000001`, alone: `size "100000000.00000000000000000001" is not a whole number of bytes`},
}

// checkSchemaKeys puts each row's file through the committed schema and the
// exporter four ways — without the key, with the key written "", with a
// value both take and with one both refuse — and fails unless both give the
// verdict the row says; a key taken both left out and written "" must load
// as the same thing both ways. A fifth way has one verdict for every row:
// written with no value, as null or ~, the key is refused by both. And a
// sixth is read from the schema: written as a boolean and as a number, true
// and 1, a key whose schema takes text alone is refused by both, and any
// other key gets one verdict of both. A duration key goes through the ways
// a duration is written too, and a size key through the ways a number of
// bytes is. Each row is logged as a line of a table: the key, what the
// exporter does with "", and what the schema does.
func checkSchemaKeys(t *testing.T, keys []schemaKey) {
	t.Helper()
	committed := loadKeySchemas(t)
	var built keySchemas
	builtSchemas := map[keyFile]map[string]any{inConfiguration: builtSchema(t, configSchemaFile), inTargetFile: builtSchema(t, staticTargetsSchemaFile)}
	verdict := func(accepted bool) string {
		if accepted {
			return "takes it"
		}
		return "refuses it"
	}
	for _, key := range keys {
		schemas := committed
		if key.built {
			if built.configuration == nil {
				built = builtKeySchemas(t)
			}
			schemas = built
		}
		for i, file := range key.files(t, schemas) {
			name := file.name + "'s " + key.name()
			expect := func(what, written string, accepted bool) (any, error) {
				t.Helper()
				document := key.written(t, written)
				now, loaded, err := file.check(t, document)
				if (len(now) == 0) != accepted || (err == nil) != accepted {
					t.Errorf("%s, %s: want accepted %v by both; the schema says %v, the exporter %v\n%s", name, what, accepted, now, err, document)
				}
				return loaded, err
			}
			without, _ := expect("left out", "", key.absent)
			with, err := expect(`written ""`, `""`, key.empty)
			if key.absent && key.empty && !reflect.DeepEqual(with, without) {
				t.Errorf("%s: written \"\" it loads as %+v, and left out as %+v", name, with, without)
			}
			if key.valid != "" {
				expect("as "+key.valid, key.valid, true)
			}
			if key.invalid != "" {
				expect("as "+key.invalid, key.invalid, false)
			}
			// Written with no value at all, null or ~, the key is refused
			// by both, as every key is. A key of a
			// mapping is no value: one YAML reads as none is refused by
			// another rule.
			for _, none := range []string{"null", "~"} {
				if strings.HasSuffix(key.key, "{}") {
					break
				}
				if _, err := expect("written "+none, none, false); err != nil && !strings.Contains(err.Error(), "which YAML reads as no value at all") {
					t.Errorf("%s, written %s: the exporter refuses it for something else: %v", name, none, err)
				}
			}
			// Written as a boolean and as a number, true and 1, a key the
			// schema holds to text alone is refused by both, the exporter
			// saying how YAML reads it and to quote it, or which values
			// the key takes where the schema holds it to some; any other key is
			// taken by both, as the text it spells or as the number it is,
			// or refused by both, but for what the row says is the
			// exporter's alone to tell, and is never told that it is not
			// text. A key of a mapping is text however it is written.
			node := schemaNode(t, map[keyFile]map[string]any{inConfiguration: schemas.configuration, inTargetFile: schemas.targetFile}[key.file], key.key)
			textOnly := node["type"] == "string" && !strings.HasSuffix(key.key, "{}")
			built := heldByRequestType(t, builtSchemas[key.file], key, schemaNode(t, builtSchemas[key.file], key.key))
			for _, form := range []struct{ written, kind, alone string }{{"true", "a boolean", key.booleanAlone}, {"1", "a number", key.numberAlone}} {
				document := key.written(t, form.written)
				now, _, err := file.check(t, document)
				notText := err != nil && strings.Contains(err.Error(), "is written "+form.written+", which YAML reads as "+form.kind+", not as text; "+notTextAdvice(built, form.written))
				// A key of another type than the row's collector's is
				// refused for that, whatever its value is: told how YAML
				// read it, it was told the values of a key that does not
				// apply.
				name := key.key[strings.LastIndex(key.key, ".")+1:]
				foreign := err != nil && strings.Contains(err.Error(), "sets request."+name+", which does not apply to request.type")
				switch {
				case textOnly && foreign && len(now) != 0 && form.alone == "":
				case textOnly && (form.alone != "" || len(now) == 0 || !notText):
					t.Errorf("%s, written %s: want it refused by both, the exporter saying that YAML reads it as %s; the schema says %v, the exporter %v\n%s", name, form.written, form.kind, now, err, document)
				case textOnly:
				case notText:
					t.Errorf("%s, written %s: the exporter says it is not text, of a key whose schema takes more than text: %v\n%s", name, form.written, err, document)
				case form.alone != "" && (len(now) != 0 || err == nil || !strings.Contains(err.Error(), form.alone)):
					t.Errorf("%s, written %s: want it past the schema and refused by the exporter with %q; the schema says %v, the exporter %v\n%s", name, form.written, form.alone, now, err, document)
				case form.alone == "" && (len(now) == 0) != (err == nil):
					t.Errorf("%s, written %s: want one verdict of both; the schema says %v, the exporter %v\n%s", name, form.written, now, err, document)
				}
			}
			if i == 0 {
				exporter := `takes it as the key left out`
				if err != nil {
					text := err.Error()
					exporter = "refuses it: " + text[strings.LastIndex(text, ".yaml: ")+1:]
				}
				t.Logf("| %s | %s | %s |", key.name(), exporter, verdict(key.empty))
			}
			for _, form := range sizeForms {
				if !key.size {
					break
				}
				document := key.written(t, form.written)
				now, _, err := file.check(t, document)
				switch {
				case form.alone != "":
					if len(now) != 0 || err == nil || !strings.Contains(err.Error(), form.alone) {
						t.Errorf("%s: %s: want it past the schema and refused by the exporter with %q; the schema says %v, the exporter %v", name, form.written, form.alone, now, err)
					}
				case (len(now) == 0) != form.taken || (err == nil) != form.taken:
					t.Errorf("%s: %s: want accepted %v by both; the schema says %v, the exporter %v", name, form.written, form.taken, now, err)
				}
			}
			if !key.duration {
				continue
			}
			for _, form := range durationForms {
				document := key.written(t, form.written)
				now, _, err := file.check(t, document)
				switch {
				case form.zero && key.zero != "":
					// A zero where more is needed is refused by both, the
					// schemas by the key's not (fetch.SchemaLeastDuration),
					// where a zero once passed them.
					if len(now) == 0 || err == nil || !strings.Contains(err.Error(), key.zero) {
						t.Errorf("%s: %s: want it refused by the schema and by the exporter with %q; the schema says %v, the exporter %v", name, form.written, key.zero, now, err)
					}
				case (len(now) == 0) != form.taken || (err == nil) != form.taken:
					t.Errorf("%s: %s: want accepted %v by both; the schema says %v, the exporter %v", name, form.written, form.taken, now, err)
				}
			}
			for _, written := range zerosOfAnotherSpelling {
				now, _, err := file.check(t, key.written(t, written))
				// The number 0 is no value of a key that needs more than
				// zero, to its schema, however YAML was handed it.
				if (len(now) != 0) != (key.zero != "") || err == nil || !strings.Contains(err.Error(), "is not a duration") {
					t.Errorf("%s: %s: want it past the schema but where the key needs more than zero, and refused by the exporter as no duration; the schema says %v, the exporter %v", name, written, now, err)
				}
			}
		}
	}
}
