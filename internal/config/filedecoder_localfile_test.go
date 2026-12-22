//go:build !select_request_types || request_type_localfile

package config

import (
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// localFileDecoderConfig is a localfile collector whose request ends in
// request, with transform and decoder, and a rule the transform takes.
func localFileDecoderConfig(request, transform, decoder string) string {
	doc := "collectors:\n  - name: files\n    request:\n      type: localfile\n      root: /srv\n" + request + "    transform:\n      type: " + transform + "\n"
	if decoder != "" {
		doc += "    decoder:\n      type: " + decoder + "\n"
	}
	expression := map[string]string{"jq": ".a", "yq": ".a", "xpath": "//a"}[transform]
	return doc + "    metrics:\n      - name: m\n        expression: " + expression + "\n"
}

// A file collector left to choose its decoder by extension is refused when
// the extension of the file it names picks a decoder its transform cannot
// read, as that decoder.type written out would be, since every read of the
// file would fail. Where the extension cannot be known, or picks none, the
// file is checked when it is read.
func TestAFileExtensionPickingADecoderTheTransformCannotReadIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ request, transform, want string }{
		"csv with jq":        {"      path: meters.csv\n", "jq", `collector "files" decodes with csv, chosen by the extension of its request.path "meters.csv" as decoder.type is auto, which its jq transform cannot read: it reads json, yaml, graphite, ndjson, sse, logfmt, toml, ini, influx, binary, protobuf or none; set decoder.type to one of them, give the transform a pre_script that leaves its rules a mapping or a list, or use a transform that reads csv: csv or python`},
		"xml with yq":        {"      path: dir/a.XML\n", "yq", `decodes with xml, chosen by the extension of its request.path "dir/a.XML"`},
		"prom with jq":       {"      path: a.prom\n", "jq", `decodes with prometheus, chosen by the extension`},
		"json with xpath":    {"      path: a.json\n", "xpath", `decodes with json, chosen by the extension of its request.path "a.json" as decoder.type is auto, which its xpath transform cannot read: it reads xml or html; set decoder.type to one of them, or use`},
		"placeholder before": {"      path: '{{param_host}}.csv'\n", "jq", `request.path "{{param_host}}.csv"`},
		"placeholder dir":    {"      path: '{{param_dir}}/a.csv'\n", "jq", `request.path "{{param_dir}}/a.csv"`},
		"pattern":            {"      files: ['*.json', '*.csv']\n", "jq", `chosen by the extension of its request.files pattern "*.csv"`},
		"loads":              {"      path: a.json\n", "jq", ""},
		"html with xpath":    {"      path: a.htm\n", "xpath", ""},
		"unknown extension":  {"      path: a.txt\n", "jq", ""},
		"no extension":       {"      path: status\n", "jq", ""},
		"placeholder after":  {"      path: 'a.{{param_ext}}'\n", "jq", ""},
		"placeholder name":   {"      path: '{{param_file:a.csv}}'\n", "jq", ""},
		"no path":            {"", "jq", ""},
		"glob extension":     {"      files: ['*.[cj]s*', 'a.*']\n", "jq", ""},
	} {
		_, err := Load(testutil.WriteFile(t, "config.yaml", localFileDecoderConfig(tc.request, tc.transform, "")))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want an error holding %q", name, err, tc.want)
		}
	}
	// decoder.type, written out, is what is read, and a jq transform with a
	// pre_script reads what the script leaves, as for a decoder written out.
	if _, err := Load(testutil.WriteFile(t, "config.yaml", localFileDecoderConfig("      path: a.csv\n", "jq", "json"))); err != nil {
		t.Errorf("decoder.type json: %v", err)
	}
	doc := strings.Replace(localFileDecoderConfig("      path: a.csv\n", "jq", ""), "      type: jq\n", "      type: jq\n      pre_script: 'data = {\"a\": 1}'\n", 1)
	if _, err := Load(testutil.WriteFile(t, "config.yaml", doc)); err != nil {
		t.Errorf("pre_script: %v", err)
	}
}

// A static target's request.path is held to the same rule, and only its
// own: one that names a file of another extension loads when its
// collector's does.
func TestAStaticTargetFileExtensionPickingADecoderTheTransformCannotReadIsRefused(t *testing.T) {
	cfg, err := Load(testutil.WriteFile(t, "config.yaml", localFileDecoderConfig("      path: a.json\n", "jq", "")))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"b.csv":  `collector "files" decodes with csv, chosen by the extension of target "nightly" request.path "b.csv" as decoder.type is auto, which its jq transform cannot read`,
		"b.yaml": "",
		"b.txt":  "",
	} {
		file, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", "interval: 1m\ntargets:\n  - name: nightly\n    collector: files\n    request:\n      path: "+path+"\n"))
		if err == nil {
			if err = ValidateStaticTargets(file); err == nil {
				err = ValidateStaticTargetsAgainst(file, cfg)
			}
		}
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", path, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want an error holding %q", path, err, want)
		}
	}
}
