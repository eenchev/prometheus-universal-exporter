package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// Decoding errors name keys and places in the file, not the Go types behind
// them, and every problem in the file is reported at once.
func TestDecodingErrorsUseTheFilesTerms(t *testing.T) {
	collector := "collectors:\n  - name: a\n    request: {type: http}\n    transform: {type: regex}\n    metrics: [{name: x, expression: 'v=(\\d+)'}]\n"
	for name, test := range map[string]struct {
		document string
		want     string
	}{
		"unknown key":          {strings.Replace(collector, "    request:", "    requst: {}\n    request:", 1), `line 3: unknown key "requst" in a collector (did you mean "request"?)`},
		"two unknown keys":     {strings.Replace(collector, "    request:", "    requst: {}\n    respnse: {}\n    request:", 1), `line 3: unknown key "requst" in a collector (did you mean "request"?); line 4: unknown key "respnse" in a collector`},
		"unknown label key":    {strings.Replace(collector, "expression: 'v=(\\d+)'}", "expression: 'v=(\\d+)', labels: [{nme: y}]}", 1), `line 5: unknown key "nme" in a label (did you mean "name"?)`},
		"unknown top key":      {collector + "otlpp: {}\n", `line 6: unknown key "otlpp" in the configuration (did you mean "otlp"?)`},
		"list for a mapping":   {strings.Replace(collector, "request: {type: http}", "request: [http]", 1), "line 3: request must be a mapping, not a list"},
		"string for a number":  {collector + "    max_concurrent_probes: lots\n", `line 6: expected a whole number, not a string`},
		"string for a boolean": {collector + "    coalesce: maybe\n", `line 6: expected true or false, not a string`},
		"number for a list":    {"collectors: 5\n", "line 1: expected a list of collectors, not the number 5"},
		"mapping for a string": {collector + "    name_escaping: {a: 1}\n", "line 6: expected a single value, not a mapping"},
		"list for a type":      {strings.Replace(collector, "{name: x,", "{name: x, type: [gauge],", 1), "line 5: expected a metric type: gauge, counter, histogram, summary or untyped, not a list"},
		"bad duration":         {collector + "    limits: {script_timeout: soon}\n", `line 6: "soon" is not a duration; write one such as 500ms, 30s or 1m30s`},
		"list for a duration":  {collector + "    limits:\n      script_timeout: [1s]\n", "line 7: expected a duration such as 30s, not a list"},
		"bad size":             {collector + "    limits:\n      max_response_bytes: 10 parsecs\n", `line 7: size "10 parsecs" is not a number of bytes or a number with a unit such as 512KiB, 10MB or 1.5GiB`},
		"errors of all kinds":  {collector + "    limits: {script_timeout: soon}\n    coalesce: maybe\n", `line 6: "soon" is not a duration; write one such as 500ms, 30s or 1m30s; line 7: expected true or false, not a string`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(testutil.WriteFile(t, "config.yaml", test.document))
			if err == nil || err.Error() != test.want {
				t.Fatalf("error %v, want %q", err, test.want)
			}
			if strings.Contains(err.Error(), "model.") || strings.Contains(err.Error(), "!!") {
				t.Fatalf("the error names Go or YAML internals: %v", err)
			}
		})
	}
}

// Every type a file decodes into has a name in the file's terms, so that no
// block, of whichever request type, is called by its Go type.
func TestEveryDecodedTypeIsNamedInTheFilesTerms(t *testing.T) {
	var inside []reflect.Type
	var visit func(typ reflect.Type, path string)
	visit = func(typ reflect.Type, path string) {
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if slices.Contains(inside, typ) {
			return
		}
		inside = append(inside, typ)
		defer func() { inside = inside[:len(inside)-1] }()
		message := yamlMessage("line 1: cannot unmarshal !!str `x` into " + typ.String())
		if strings.Contains(message, "another kind of value") || strings.Contains(message, "this mapping") || strings.Contains(message, "model.") {
			// A duration and a size read themselves, and say what they take.
			if typ != durationType && typ != byteSizeType {
				t.Errorf("%s: %s", path, message)
			}
		}
		switch typ.Kind() {
		case reflect.Slice, reflect.Map:
			visit(typ.Elem(), path+"[]")
		case reflect.Struct:
			if typ == requestConfigType {
				typ = model.RequestViewType()
			}
			unknown := yamlMessage("line 1: field x not found in type " + inside[len(inside)-1].String())
			if typ.Name() != "" && (strings.Contains(unknown, typ.Name()+" ") || strings.HasSuffix(unknown, typ.Name()) || strings.Contains(unknown, "this mapping")) {
				t.Errorf("%s: %s", path, unknown)
			}
			for name, field := range yamlFieldsOf(typ) {
				visit(typ.Field(field).Type, path+"."+name)
			}
		}
	}
	for _, file := range []reflect.Type{reflect.TypeFor[model.Config](), reflect.TypeFor[model.StaticTargetFile]()} {
		visit(file, file.Name())
	}
	visit(discoveredTargetsDocument.Field(0).Type, "discovered_targets")
}

// A block that has no short name is named by the keys that lead to it.
func TestDecodingErrorsNameABlockByItsKeys(t *testing.T) {
	for name, test := range map[string]struct{ request, decoder, want string }{
		"a request block":           {"{type: http, login: {typ: x}}", "", `line 3: unknown key "typ" in login (did you mean "type"?)`},
		"a request block of text":   {"{type: http, login: x}", "", "line 3: login must be a mapping, not a string"},
		"a decoder block":           {"{type: http}", "{type: binary, binary: {order: big}}", `line 4: unknown key "order" in decoder.binary`},
		"an entry of a list":        {"{type: http}", "{type: binary, binary: {fields: [{nme: x}]}}", `line 4: unknown key "nme" in an entry of decoder.binary.fields (did you mean "name"?)`},
		"a mapping for such a list": {"{type: http}", "{type: binary, binary: {fields: {nme: x}}}", "line 4: expected a list of mappings, not a mapping"},
		"a block of a block":        {"{type: http, retry: {budget: {x: 1}}}", "", `line 3: unknown key "x" in retry.budget`},
	} {
		t.Run(name, func(t *testing.T) {
			document := "collectors:\n  - name: a\n    request: " + test.request + "\n"
			if test.decoder != "" {
				document += "    decoder: " + test.decoder + "\n"
			}
			_, err := Load(testutil.WriteFile(t, "config.yaml", document+"    transform: {type: jq}\n    metrics: [{name: x, expression: .x}]\n"))
			if err == nil || err.Error() != test.want {
				t.Fatalf("error %v, want %q", err, test.want)
			}
		})
	}
	for document, want := range map[string]string{
		"discovered_targets: 5":   "line 2: expected a list of mappings, not the number 5",
		"discovered_targets: [5]": "line 2: an entry of discovered_targets must be a mapping, not the number 5",
	} {
		if _, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", "interval: 1m\n"+document+"\n")); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "struct {") {
			t.Errorf("%s: error %v, want %q", document, err, want)
		}
	}
}

// A syntax error is not a decoding error and is reported as the parser gives it.
func TestYAMLSyntaxErrorsAreUnchanged(t *testing.T) {
	_, err := Load(testutil.WriteFile(t, "config.yaml", "collectors: [\n"))
	if err == nil || !strings.HasPrefix(err.Error(), "yaml: line") {
		t.Fatalf("error %v, want the parser's", err)
	}
}

// A static target's request block refuses keys it does not know, at any
// depth, as the rest of the file does, instead of ignoring them.
func TestTargetRequestRefusesUnknownKeys(t *testing.T) {
	for name, test := range map[string]struct {
		request string
		want    string
	}{
		"misspelt key":     {"{pth: /status}", `line 6: unknown key "pth" in a static target's request (did you mean "path"?)`},
		"nested key":       {"{retry: {atempts: 2}}", `line 6: unknown key "atempts" in retry (did you mean "attempts"?)`},
		"basic_auth key":   {"{basic_auth: {user: a}}", `line 6: unknown key "user" in basic_auth`},
		"list for a value": {"{method: [GET]}", "line 6: expected a single value, not a list"},
	} {
		t.Run(name, func(t *testing.T) {
			document := "interval: 1m\ntargets:\n  - name: a\n    collector: c\n    target: http://x\n    request: " + test.request + "\n"
			_, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", document))
			if err == nil || err.Error() != test.want {
				t.Fatalf("error %v, want %q", err, test.want)
			}
		})
	}
	file, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", "interval: 1m\ntargets:\n  - name: a\n    collector: c\n    target: http://x\n    request: {path: /s, retry: {attempts: 2, backoff: 1s}, headers: {X-A: b}}\n"))
	if err != nil {
		t.Fatalf("a valid request block was refused: %v", err)
	}
	if r := file.Targets[0].Request; !r.PathSet || r.Path != "/s" || r.Retry == nil || r.Retry.Attempts == nil || *r.Retry.Attempts != 2 || r.Headers["X-A"] != "b" {
		t.Fatalf("request decoded as %+v", r)
	}
}

// A label's kind follows from its keys, so a leftover type says what to write
// instead.
func TestALabelTypeSaysWhatReplacedIt(t *testing.T) {
	path := testutil.WriteIn(t, t.TempDir(), "config.yaml", testutil.MinimalConfig+"        labels:\n          - name: env\n            type: string\n            value: prod\n")
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), `unknown key "type" in a label; a label has no type: set value for a static label, or expression to read it from the response`) {
		t.Fatalf("err=%v", err)
	}
}

// A decoder is named by decoder.type, and an unknown format in the block is
// told so.
func TestADecoderFormatIsToldOfTheType(t *testing.T) {
	path := testutil.WriteIn(t, t.TempDir(), "config.yaml", strings.Replace(testutil.MinimalConfig, "    transform:\n", "    decoder:\n      format: text\n    transform:\n", 1))
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), `unknown key "format" in decoder; the decoder is chosen by decoder.type`) {
		t.Fatalf("err=%v", err)
	}
}

// A key that is nearly one of its block's is told with that one, and a key
// that could be two of them, or is like none, is told alone.
func TestAMisspeltKeyIsToldWithTheOneMeant(t *testing.T) {
	for key, want := range map[string]string{
		"metod": "method", "mehtod": "method", "Method": "method", "type_": "type", "typ": "type", "retires": "",
		"x": "", "tpy": "", "timeouts": "timeout", "tameout": "", "methods_of_it": "",
	} {
		if got := nearestKey(key, []string{"method", "timeout", "tomeout", "type", "retry_max"}); got != want {
			t.Errorf("%q is taken for %q, want %q", key, got, want)
		}
	}
	collector := "collectors:\n  - name: a\n    request: {type: http}\n    decoder: %s\n    transform: {type: jq}\n    metrics:\n      - {name: m, type: gauge, expression: .m%s}\n"
	for name, test := range map[string]struct{ text, want string }{
		"a decoder by its type alone": {fmt.Sprintf(collector, "json", ""), "line 4: decoder must be a mapping, not a string; write its type in one, as in decoder: {type: ...}"},
		"help for description":        {fmt.Sprintf(collector, "{type: json}", ", help: x"), `line 7: unknown key "help" in a metric rule; the metric's help text is its description`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(testutil.WriteFile(t, "config.yaml", test.text)); err == nil || err.Error() != test.want {
				t.Errorf("error %v, want %q", err, test.want)
			}
		})
	}
}

// What is not YAML is refused at the line of the mistake in each file, not
// at that of the block it is in.
func TestAMistakeInTheYAMLIsToldAtItsLine(t *testing.T) {
	const want = "yaml: line 6: did not find expected key; this line or one above it"
	collectors := "collectors:\n  - name: a\n    request:\n      type: http\n      path: /x\n     method: GET\n    decoder: {type: json}\n"
	targets := "interval: 1m\ntargets:\n  - name: a\n    collector: a\n    target: http://x\n   labels: {a: b}\n"
	_, configErr := Load(testutil.WriteFile(t, "config.yaml", collectors))
	_, collectorErr := ParseCollector([]byte("name: a\nrequest:\n  type: http\n  path: /x\n  port: 1\n method: GET\n"), nil)
	_, fileErr := loadCollectorFile(testutil.WriteFile(t, "collectors.yaml", collectors), nil)
	_, secondErr := Load(testutil.WriteFile(t, "config.yaml", "collectors: []\n---\na:\n  b: 1\n  c: 2\n d: 3\n"))
	_, targetsErr := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", targets))
	for name, err := range map[string]error{"the configuration": configErr, "a collector": collectorErr, "a collector file": fileErr, "a second document": secondErr} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", name, err, want)
		}
	}
	if want := "line 6: did not find expected '-' indicator"; targetsErr == nil || !strings.Contains(targetsErr.Error(), want) {
		t.Errorf("the static targets: error %v, want %q", targetsErr, want)
	}
}
