package config

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// A value YAML reads as none — nothing after a colon or a dash, null or ~ —
// is refused where a file takes a value: a key's, an entry of a list, a
// value of a mapping. The decoder took each without a word: the key as if
// it were left out, the entry as if its dash were not there, so that a rule
// meant under a bare dash was missing with nothing said, and the mapping's
// value as "" or 0, so that value_map: {up: } mapped up to 0. Each is told
// by its line, with the key, the list and the entry's place in it or the
// mapping and its key, how it is written, and what to do; several are all
// told, in the order of the file, after whatever the decoder itself
// refuses. The checks of the configuration, which come after the file is
// read, are not reached.
func TestAKeyAnEntryOrAMappingValueWithNoValueIsRefused(t *testing.T) {
	const key, entry = ", which YAML reads as no value at all; write its value, or take the key out", ", which YAML reads as no value at all, so the entry would be left out without a word; write %s there, or take the entry out"
	for name, tc := range map[string]struct {
		document string
		want     []string
	}{
		"a bare dash among the rules": {"collectors:\n  - name: node\n    metrics:\n      -\n      - name: up\n", []string{"line 4: metrics entry 1 is a dash with nothing after it" + fmt.Sprintf(entry, "a metric rule")}},
		"a dash written null and one ~": {"collectors:\n  - name: node\n    metrics:\n      - name: up\n      - null\n      - ~\n", []string{
			"line 5: metrics entry 2 is written null" + fmt.Sprintf(entry, "a metric rule"), "line 6: metrics entry 3 is written ~" + fmt.Sprintf(entry, "a metric rule"),
		}},
		"a label, a collector and a file": {"collector_files:\n  -\ncollectors:\n  -\n  - name: node\n    metrics:\n      - name: up\n        labels:\n          -\n", []string{
			"line 2: collector_files entry 1 is a dash with nothing after it" + fmt.Sprintf(entry, "a value"),
			"line 4: collectors entry 1 is a dash with nothing after it" + fmt.Sprintf(entry, "a collector"),
			"line 9: labels entry 1 is a dash with nothing after it" + fmt.Sprintf(entry, "a label"),
		}},
		"entries in a flow list": {"collectors:\n  - name: node\n    transform: {include: [up, ~, null]}\n", []string{"line 3: include entry 2 is written ~" + fmt.Sprintf(entry, "a value"), "line 3: include entry 3 is written null" + fmt.Sprintf(entry, "a value")}},
		"keys of text and of a number": {"collectors:\n  - name: node\n    name_escaping:\n    max_concurrent_probes: null\n    request:\n      max_age: ~\n", []string{
			"line 3: name_escaping has nothing after its colon" + key, "line 4: max_concurrent_probes is written null" + key, "line 6: max_age is written ~" + key,
		}},
		"a required key": {"collectors:\n  - name:\n    request:\n      type:\n", []string{"line 2: name has nothing after its colon" + key, "line 4: type has nothing after its colon" + key}},
		"mappings and lists as a whole": {"collectors:\n  - name: node\n    request:\n    transform: ~\n    limits: Null\n    metrics:\n", []string{
			"line 3: request has nothing after its colon" + key, "line 4: transform is written ~" + key, "line 5: limits is written Null" + key, "line 6: metrics has nothing after its colon" + key,
		}},
		"the top level": {"collectors:\ncollector_files: NULL\nweb:\notlp:\n", []string{"line 1: collectors has nothing after its colon" + key, "line 2: collector_files is written NULL" + key, "line 3: web has nothing after its colon" + key, "line 4: otlp has nothing after its colon" + key}},
		"a value of a mapping": {"collectors:\n  - name: node\n    metrics:\n      - name: state\n        value_map: {up: , down: 0}\n    transform:\n      labels:\n        site: ~\n", []string{
			`line 5: value_map key "up" has nothing after its colon` + key, `line 8: labels key "site" is written ~` + key,
		}},
		"a block that enabled switches on": {"otlp:\n  enabled:\n  endpoint: http://collector:4318/v1/metrics\nweb:\n  basic_auth:\n    enabled: true\n    username:\n", []string{
			"line 3: otlp sets endpoint but not enabled; say enabled: true to turn it on, or enabled: false to keep the settings without using them",
			"line 2: enabled has nothing after its colon" + key, "line 7: username has nothing after its colon" + key,
		}},
		"beside what the decoder refuses": {"collectors:\n  - name: node\n    requst: {}\n    limits:\n      max_metrics: 0.5\n      max_help_length:\n    metrics:\n      - name: m\n        value_map: {null: 1}\n", []string{
			`line 3: unknown key "requst" in a collector (did you mean "request"?)`, "line 5: max_metrics is 0.5, which is not a whole number", "line 6: max_help_length has nothing after its colon" + key,
			"line 9: value_map has the key null, which YAML reads as no key at all, so the entry would be dropped; to use that text as the key, quote it",
		}},
		// The value an alias names is the value: it is told where the key
		// that takes it is written.
		"through an alias": {"x-none: &none ~\ncollectors:\n  - name: node\n    metrics_prefix: *none\n    metrics: [*none]\n", []string{"line 4: metrics_prefix is written ~" + key, "line 5: metrics entry 1 is written ~" + fmt.Sprintf(entry, "a metric rule")}},
		// A key the mapping writes with no value is the one the decoder
		// reads, over the one a merge key would supply.
		"over a merged key":   {"x-request: &request {type: http, max_age: 5s}\ncollectors:\n  - name: node\n    request:\n      <<: *request\n      max_age:\n", []string{"line 6: max_age has nothing after its colon" + key}},
		"in a merged mapping": {"x-request: &request {type: http, max_age: }\ncollectors:\n  - name: node\n    request:\n      <<: *request\n", []string{"line 1: max_age has nothing after its colon" + key}},
	} {
		_, err := Load(testutil.WriteFile(t, "config.yaml", tc.document))
		if want := strings.Join(tc.want, "; "); err == nil || err.Error() != want {
			t.Errorf("%s: the load says\n%v\nwant\n%s", name, err, want)
		}
	}
	// A collector file's and the target file's are told the same way.
	dir := t.TempDir()
	file := testutil.WriteIn(t, dir, "collectors.yaml", "collectors:\n  - name: node\n    metrics:\n      -\n    request:\n      type:\n")
	want := "collector file " + file + ": line 4: metrics entry 1 is a dash with nothing after it" + fmt.Sprintf(entry, "a metric rule") + "; line 6: type has nothing after its colon" + key
	if _, err := Load(testutil.WriteIn(t, dir, "config.yaml", "collector_files: [collectors.yaml]\n")); err == nil || err.Error() != want {
		t.Errorf("in a collector file: %v\nwant %s", err, want)
	}
	want = "line 1: interval has nothing after its colon" + key + "; line 3: targets entry 1 is a dash with nothing after it" + fmt.Sprintf(entry, "a static target") + "; line 6: path is written ~" + key + `; line 7: labels key "site" has nothing after its colon` + key
	if _, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", "interval:\ntargets:\n  -\n  - collector: node\n    request:\n      path: ~\n    labels: {site: }\n")); err == nil || err.Error() != want {
		t.Errorf("in the target file: %v\nwant %s", err, want)
	}

	// What is not refused: a value an anchor holds and the mapping that
	// merges it in overrides, which the decoder never reads there; a file's
	// own x- key, whatever it holds; a document after --- that is empty;
	// and text that is empty, which is a value.
	for name, document := range map[string]string{
		"overridden":        "x-request: &request {type: http, max_age: }\ncollectors:\n  - name: node\n    request:\n      <<: *request\n      max_age: 5s\n",
		"the file's own":    "x-own:\nx-list: [~, null]\nx-map: {a: }\ncollectors:\n  - name: node\n",
		"an empty document": "collectors:\n  - name: node\n---\n",
		"empty text":        "collectors:\n  - name: node\n    name_escaping: \"\"\n    metrics_prefix: ''\n    limits: {}\n    metrics: []\n    transform: {labels: {site: \"\"}, include: []}\n",
	} {
		if got := valueProblems([]byte(document), reflect.TypeFor[model.Config]()); got != nil {
			t.Errorf("%s: %q", name, got)
		}
	}
}
