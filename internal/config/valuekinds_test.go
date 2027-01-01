package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
	"gopkg.in/yaml.v3"
)

// A value is written as the kind its key takes. The decoder hands a key of
// text the text of whatever is written, so that name: true was the name
// "true" and delimiter: 1 the character 1, and reads the words YAML 1.1 had
// for a boolean — yes, no, on, off, y, n — as one where a key takes a
// boolean, quoted or not, which are text to YAML and to an editor. The
// schemas refuse both, and so does the load: a boolean or a number at a key
// the schemas hold to text alone — a name, a word of a few, a host, the
// delimiter — is told by its line, with the key, the list and the entry's
// place in it, how it is written, how YAML reads it and how to write the
// text if the text is meant, or, at a key that takes one of a few words,
// which quoting would not make it one of, the words; and such a word at a
// key that takes a boolean is told with which of true and false it was read
// as. Several are all told,
// in the order of the file, after whatever the decoder itself refuses, and
// the checks of the configuration, which come after, are not reached.
func TestAValueOfAnotherKindThanItsKeyTakesIsRefused(t *testing.T) {
	notText := func(line int, place, written, kind string) string {
		return fmt.Sprintf("line %d: %s is written %s, which YAML reads as %s, not as text; to use that text there, quote it: %q", line, place, written, kind, written)
	}
	oneOf := func(line int, place, written, kind string, values ...string) string {
		return fmt.Sprintf("line %d: %s is written %s, which YAML reads as %s, not as text; write one of %s", line, place, written, kind, strings.Join(values, ", "))
	}
	methods := []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "get", "post", "put", "patch", "delete", "head"}
	noBoolean := func(line int, place, written string, meant bool) string {
		return fmt.Sprintf("line %d: %s is written %s, which YAML reads as text, not as a boolean; write %t", line, place, written, meant)
	}
	for name, tc := range map[string]struct {
		document string
		want     []string
	}{
		"a rule's name": {"collectors:\n  - name: node\n    metrics:\n      - name: true\n", []string{notText(4, "name", "true", "a boolean")}},
		"names of each kind": {"collectors:\n  - name: True\n    metrics_prefix: FALSE\n    metrics:\n      - name: 1\n        labels:\n          - name: 0x1F\n            value: x\n          - name: false\n            value: x\n", []string{
			notText(2, "name", "True", "a boolean"), notText(3, "metrics_prefix", "FALSE", "a boolean"), notText(5, "name", "1", "a number"), notText(7, "name", "0x1F", "a number"), notText(9, "name", "false", "a boolean"),
		}},
		"words of a few": {"collectors:\n  - name: node\n    name_escaping: false\n    request:\n      type: 1\n      method: 1.5\n    decoder: {type: true}\n    transform: {type: 2}\n    error_handling:\n      on_fetch_error: false\n    metrics:\n      - name: up\n        type: 1e3\n        error_mode: true\n        time_zone: +1\n", []string{
			oneOf(3, "name_escaping", "false", "a boolean", "fail", "underscores", "values"), oneOf(5, "type", "1", "a number", fetch.BuiltRequestTypes()...), oneOf(6, "method", "1.5", "a number", methods...),
			oneOf(7, "type", "true", "a boolean", model.DecoderTypes...), oneOf(8, "type", "2", "a number", model.TransformTypes...),
			oneOf(10, "on_fetch_error", "false", "a boolean", "fail", "log", "ignore"), oneOf(13, "type", "1e3", "a number", "gauge", "counter", "histogram", "summary", "untyped"), oneOf(14, "error_mode", "true", "a boolean", "fail", "log", "ignore"),
			notText(15, "time_zone", "+1", "a number"),
		}},
		"entries of lists": {"collector_files: [a.yaml, 1, true]\ncollectors:\n  - name: node\n    request:\n      redirect_trusted_hosts:\n        - 10\n        - cdn.example.com\n        - .5\n      accept_codes: [5]\n      retry: {codes: [NOT_FOUND, 14]}\n    transform:\n      libraries: [lxml, 3.12]\n", []string{
			notText(1, "collector_files entry 2", "1", "a number"), notText(1, "collector_files entry 3", "true", "a boolean"),
			notText(6, "redirect_trusted_hosts entry 1", "10", "a number"), notText(8, "redirect_trusted_hosts entry 3", ".5", "a number"), notText(9, "accept_codes entry 1", "5", "a number"), notText(10, "codes entry 2", "14", "a number"),
			oneOf(12, "libraries entry 2", "3.12", "a number", model.SortedKeys(transform.PythonLibraries)...),
		}},
		"the delimiter": {"collectors:\n  - name: node\n    decoder:\n      csv:\n        delimiter: 1\n", []string{notText(5, "delimiter", "1", "a number")}},
		"words that are no boolean": {"collectors:\n  - name: node\n    coalesce: yes\n    request:\n      follow_redirects: On\n      tls: {insecure_skip_verify: n}\n    decoder:\n      csv: {header: NO, trim_space: \"y\"}\n    metrics:\n      - name: up\n        required: 'off'\n        labels:\n          - name: site\n            truncate: Yes\n", []string{
			noBoolean(3, "coalesce", "yes", true), noBoolean(5, "follow_redirects", "On", true), noBoolean(6, "insecure_skip_verify", "n", false), noBoolean(8, "header", "NO", false), noBoolean(8, "trim_space", "y", true),
			noBoolean(11, "required", "off", false), noBoolean(14, "truncate", "Yes", true),
		}},
		"the switch of a block": {"otlp:\n  enabled: yes\n  endpoint: http://collector:4318/v1/metrics\nweb:\n  basic_auth:\n    enabled: off\n  self_metrics: {created_timestamps: on}\n", []string{
			noBoolean(2, "enabled", "yes", true), noBoolean(6, "enabled", "off", false), noBoolean(7, "created_timestamps", "on", true),
		}},
		"beside what the decoder refuses": {"collectors:\n  - name: true\n    requst: {}\n    coalesce: maybe\n    limits:\n      max_metrics: 0.5\n      max_help_length:\n    request:\n      enable_http2: yes\n", []string{
			`line 3: unknown key "requst" in a collector (did you mean "request"?)`, "line 4: expected true or false, not a string", notText(2, "name", "true", "a boolean"), "line 6: max_metrics is 0.5, which is not a whole number",
			"line 7: max_help_length has nothing after its colon, which YAML reads as no value at all; write its value, or take the key out", noBoolean(9, "enable_http2", "yes", true),
		}},
		// The value an alias names is the value, told where it is written,
		// and a key the mapping writes is the one read, over a merged one.
		"through an alias":    {"x-name: &name true\nx-on: &on yes\ncollectors:\n  - name: *name\n    coalesce: *on\n", []string{notText(1, "name", "true", "a boolean"), noBoolean(2, "coalesce", "yes", true)}},
		"over a merged key":   {"x-request: &request {type: http, method: GET}\ncollectors:\n  - name: node\n    request:\n      <<: *request\n      method: 1\n", []string{oneOf(6, "method", "1", "a number", methods...)}},
		"in a merged mapping": {"x-request: &request {type: http, method: 1, follow_redirects: yes}\ncollectors:\n  - name: node\n    request:\n      <<: *request\n", []string{oneOf(1, "method", "1", "a number", methods...), noBoolean(1, "follow_redirects", "yes", true)}},
	} {
		_, err := Load(testutil.WriteFile(t, "config.yaml", tc.document))
		if want := strings.Join(tc.want, "; "); err == nil || err.Error() != want {
			t.Errorf("%s: the load says\n%v\nwant\n%s", name, err, want)
		}
	}
	// A collector file's and the target file's are told the same way.
	dir := t.TempDir()
	file := testutil.WriteIn(t, dir, "collectors.yaml", "collectors:\n  - name: 7\n    coalesce: no\n")
	want := "collector file " + file + ": " + notText(2, "name", "7", "a number") + "; " + noBoolean(3, "coalesce", "no", false)
	if _, err := Load(testutil.WriteIn(t, dir, "config.yaml", "collector_files: [collectors.yaml]\n")); err == nil || err.Error() != want {
		t.Errorf("in a collector file: %v\nwant %s", err, want)
	}
	want = notText(3, "name", "1", "a number") + "; " + noBoolean(5, "export_via_otlp", "yes", true) + "; " + oneOf(7, "method", "true", "a boolean", methods...) + "; " + notText(8, "accept_codes entry 1", "5", "a number") + "; " + noBoolean(9, "non_idempotent", "N", false)
	if _, err := LoadStaticTargets(testutil.WriteFile(t, "targets.yaml", "interval: 1m\ntargets:\n  - name: 1\n    collector: node\n    export_via_otlp: yes\n    request:\n      method: true\n      accept_codes: [5]\n      retry: {non_idempotent: N}\n")); err == nil || err.Error() != want {
		t.Errorf("in the target file: %v\nwant %s", err, want)
	}

	// What is not refused. Free text takes a boolean and a number as the
	// text they spell, in a key, an entry and a mapping's value, and a key
	// of a mapping is text however it is written; text is text at a key
	// held to it, a date written without quotes and a word of YAML 1.1's
	// among it, and so is what is quoted; a boolean is true or false in
	// any of the three cases YAML takes; a value an anchor holds and the
	// mapping that merges it in overrides is never read there; and a
	// file's own x- key holds what it likes.
	for name, document := range map[string]string{
		"free text":       "collectors:\n  - name: node\n    request:\n      path: 1\n      body: true\n      bearer_token: 12345\n      headers: {X-Shard: 3, X-Debug: true}\n      query: {page: 1}\n      allowed_targets: [10, true]\n    transform:\n      labels: {shard: 3, canary: false}\n      include: [1]\n    metrics:\n      - name: up\n        description: 404\n        expression: 1\n        items: true\n        labels:\n          - name: site\n            value: 1\n          - name: code\n            expression: 2\n            value_map: {1: 1.5, 2: true}\n",
		"keys of mapping": "collectors:\n  - name: node\n    metrics:\n      - name: state\n        value_map: {1: 0, true: 1, 2.5: 2}\n",
		"text":            "collectors:\n  - name: yes\n    metrics_prefix: on\n    metrics:\n      - name: 2026-10-06\n        time_zone: no\n        labels:\n          - name: y\n            value: x\n",
		"quoted":          "collectors:\n  - name: \"true\"\n    metrics_prefix: '1'\n    request: {type: \"1\", redirect_trusted_hosts: ['10', \"true\"]}\n    decoder: {csv: {delimiter: \"1\"}}\n    metrics:\n      - name: !!str 1\n",
		"booleans":        "collectors:\n  - name: node\n    coalesce: True\n    request: {follow_redirects: FALSE, enable_http2: true}\n    metrics:\n      - name: up\n        required: false\n",
		"overridden":      "x-request: &request {type: http, method: 1, follow_redirects: yes}\ncollectors:\n  - name: node\n    request:\n      <<: *request\n      method: GET\n      follow_redirects: true\n",
		"the file's own":  "x-name: true\nx-list: [yes, 1]\ncollectors:\n  - name: node\n",
	} {
		if got := valueProblems([]byte(document), reflect.TypeFor[model.Config]()); got != nil {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := valueProblems([]byte("interval: 1m\ntargets:\n  - name: yes\n    collector: 1\n    target: true\n    labels: {shard: 3, 1: one}\n    params: {param_id: 7}\n    request: {path: 1, body: false, headers: {X-Shard: 3}}\n"), reflect.TypeFor[model.StaticTargetFile]()); got != nil {
		t.Errorf("the target file's free text: %q", got)
	}
}

// The words refused where a boolean is taken are the ones the decoder reads
// as a boolean there, each as the one it says, and no others: any other
// text, a word in another case among it, the decoder refuses itself, as it
// does a number.
func TestTheWordsRefusedAsBooleansAreTheOnesTheDecoderReadsAsOne(t *testing.T) {
	if len(yamlBooleanWords) != 16 {
		t.Fatalf("%d words", len(yamlBooleanWords))
	}
	for word, meant := range yamlBooleanWords {
		for _, written := range []string{word, `"` + word + `"`} {
			var read struct {
				Switch bool `yaml:"switch"`
			}
			if err := yaml.Unmarshal([]byte("switch: "+written+"\n"), &read); err != nil || read.Switch != meant {
				t.Errorf("the decoder reads %s as %v, %v; want %v", written, read.Switch, err, meant)
			}
			want := []string{fmt.Sprintf("line 3: coalesce is written %s, which YAML reads as text, not as a boolean; write %t", word, meant)}
			if got := valueProblems([]byte("collectors:\n  - name: node\n    coalesce: "+written+"\n"), reflect.TypeFor[model.Config]()); !slices.Equal(got, want) {
				t.Errorf("coalesce: %s: %q, want %q", written, got, want)
			}
		}
	}
	for _, written := range []string{"maybe", "t", "f", "yEs", "oN", "nO", "ja", "enabled", `"true"`, "'False'", "0", "1"} {
		var read struct {
			Switch bool `yaml:"switch"`
		}
		if err := yaml.Unmarshal([]byte("switch: "+written+"\n"), &read); err == nil {
			t.Errorf("the decoder reads %s as the boolean %v", written, read.Switch)
		}
		if got := valueProblems([]byte("collectors:\n  - name: node\n    coalesce: "+written+"\n"), reflect.TypeFor[model.Config]()); got != nil {
			t.Errorf("coalesce: %s, which the decoder refuses itself: %q", written, got)
		}
	}
}

// A value an environment variable supplies is the kind it reads as, as one
// written in the file is: a name taken from a variable set to true is a
// boolean where the reference stands unquoted, and is refused as one
// written so is, and in quotes it is the text.
func TestAValueFromAVariableIsTheKindItReadsAs(t *testing.T) {
	t.Setenv("KINDS_NAME", "true")
	t.Setenv("KINDS_SWITCH", "yes")
	for document, want := range map[string]string{
		"collectors:\n  - name: ${KINDS_NAME}\n":                       `line 2: name is written true, which YAML reads as a boolean, not as text; to use that text there, quote it: "true"`,
		"collectors:\n  - name: node\n    coalesce: ${KINDS_SWITCH}\n": "line 3: coalesce is written yes, which YAML reads as text, not as a boolean; write true",
	} {
		if _, err := Load(testutil.WriteFile(t, "config.yaml", document), WithEnvExpansion()); err == nil || err.Error() != want {
			t.Errorf("the load says %v\nwant %s\n%s", err, want, document)
		}
	}
	_, err := Load(testutil.WriteFile(t, "config.yaml", "collectors:\n  - name: \"${KINDS_NAME}\"\n    metrics_prefix: '${KINDS_SWITCH}'\n"), WithEnvExpansion())
	if err == nil || strings.Contains(err.Error(), "YAML reads") || !strings.Contains(err.Error(), `collector "true"`) {
		t.Errorf("a quoted reference: the load says %v, want it past the reading of the file, as the collector \"true\"", err)
	}
}

// textOnlyKeys are the keys of a file of type t that the load holds to text
// alone, each by the path its schema has it at, [] for an entry of a list
// and .* for a value of a mapping, with the words it is held to, where it is
// held to some.
func textOnlyKeys(t reflect.Type) map[string][]string {
	keys := map[string][]string{}
	var walk func(kinds *valueKinds, path string)
	walk = func(kinds *valueKinds, path string) {
		if kinds == nil {
			return
		}
		if kinds.textOnly {
			keys[path] = kinds.allowed
		}
		for key, sub := range kinds.keys {
			walk(sub, joinSchemaPath(path, key))
		}
		walk(kinds.entries, path+"[]")
		walk(kinds.values, path+".*")
	}
	walk(schemaKinds(t), "")
	return keys
}

// The keys the load holds to text alone are the ones the schemas hold to
// it, read from the schemas and not listed in the code: a key with allowed
// values or a pattern, which the schemas make text alone, and the few they
// say are text themselves. One collector on its own, as the Collectors page
// reads it (ParseCollector), is held to what an entry of the collectors list
// is. They are named here, so that a key that comes to
// be among them, or to leave them, is a change someone has seen: a number
// or a boolean written there was taken as its text, and is refused.
func TestTheKeysHeldToTextAloneAreTheSchemas(t *testing.T) {
	collector := []string{
		"answer", "decoder.type", "derived[].by[]", "derived[].difference[]", "derived[].name", "derived[].ratio[]", "derived[].sum[]", "derived[].type", "error_handling.on_decode_error", "error_handling.on_fetch_error", "error_handling.on_transform_error",
		"lint.ignore[]", "metrics[].error_mode", "metrics[].labels[].name", "metrics[].name", "metrics[].time_zone", "metrics[].type", "metric_name_validation_scheme", "metrics_prefix", "name", "name_escaping",
		"request.accept_codes[]", "request.allowed_schemes[]", "request.api_server", "request.auth", "request.auth_protocol", "request.checksums", "request.commands[].name", "request.connections.keepalive.check", "request.descriptors", "request.driver", "request.endpoint", "request.forward_headers[]", "request.get.*", "request.group", "request.info_sections[]", "request.ip_family", "request.kubelet", "request.proxy_resolve", "request.kubelet_ca_file",
		"request.login.auth_style", "request.login.exchange", "request.login.grant_type", "request.login.header", "request.login.scopes[]", "request.login.token_cookie", "request.login.token_header", "request.login.type", "request.login.url",
		"request.login.keep_file", "request.login.steps[].method", "request.login.steps[].url", "request.login.refresh_steps[].method", "request.login.refresh_steps[].url",
		"request.read[].name", "request.read[].order", "request.read[].table", "request.read[].type", "request.starttls", "request.xoauth2.grant_type", "request.xoauth2.keep_file",
		"request.compression", "request.consumers[]", "request.queues[]", "request.streams[]", "request.vhost", "request.sasl_mechanism", "request.region", "request.auth_mechanism", "request.auth_source", "request.databases[]", "request.format", "request.lookback", "request.metadata_labels[]", "request.metrics[].aggregation.aligner", "request.metrics[].aggregation.group_by[]", "request.metrics[].aggregation.reducer", "request.metrics[].shard_by", "request.promql[].name", "request.scope", "request.mbeans[].mbean", "request.mbeans[].attributes[]", "request.topic_configs[]", "request.aws_sigv4.region", "request.aws_sigv4.service", "request.signature.algorithm", "request.signature.encoding", "request.signature.secret_encoding", "request.method", "request.mode", "request.namespaces[]", "request.nas_identifier", "request.query_prefix", "request.transport", "request.request_uri", "request.from_uri", "request.user_agent", "request.pagination.type", "request.priv_protocol", "request.privilege", "request.proxy_url", "request.record_type", "request.redirect_trusted_hosts[]", "request.resource", "request.retry.codes[]", "request.rpc", "request.searches[].attributes[]", "request.searches[].name", "request.searches[].scope", "request.security_level", "request.security_mode", "request.security_policy", "request.serial.device", "request.serial.parity", "request.nodes[].name", "request.nodes[].node_id", "request.points[].name", "request.points[].object", "request.points[].property", "request.paths[]", "request.prefix", "request.encoding", "request.data_type", "request.statement_file", "request.statements[].name", "request.statements[].statement_file", "request.then[].method", "request.then[].name", "request.then[].on_item_error", "request.then[].url", "request.type", "request.unix_socket", "request.version", "request.walk.*.*",
		"decoder.binary.byte_order", "decoder.binary.fields[].byte_order", "decoder.binary.fields[].type", "decoder.csv.comment", "decoder.csv.delimiter", "decoder.graphite.invalid_lines", "decoder.graphite.value", "decoder.yaml.documents", "transform.libraries[]", "transform.type",
	}
	var ofCollectors []string
	for _, key := range collector {
		ofCollectors = append(ofCollectors, "collectors[]."+key)
	}
	// A defaults block holds a key to what a collector's is held to.
	ofCollectors = append(ofCollectors, "defaults.error_handling.on_decode_error", "defaults.error_handling.on_fetch_error", "defaults.error_handling.on_transform_error", "defaults.request.proxy_url", "defaults.request.proxy_resolve", "defaults.request.retry.codes[]")
	for name, tc := range map[string]struct {
		file reflect.Type
		want []string
	}{
		"the configuration": {reflect.TypeFor[model.Config](), append([]string{"collector_files[]", "rate_limits[].name", "rate_limits[].share", "secret_stores[].auth.method", "secret_stores[].name", "secret_stores[].type", "web.ui.debug", "web.ui.debug_until", "web.ui.status_refresh"}, ofCollectors...)},
		"a collector file":  {reflect.TypeFor[collectorFile](), ofCollectors},
		"one collector":     {reflect.TypeFor[model.Collector](), slices.Clone(collector)},
		"the static target file": {reflect.TypeFor[model.StaticTargetFile](), []string{"targets[].name", "targets[].request.accept_codes[]", "targets[].request.connections.keepalive.check", "targets[].request.ip_family",
			"targets[].request.login.auth_style", "targets[].request.login.exchange", "targets[].request.login.grant_type", "targets[].request.login.header", "targets[].request.login.scopes[]", "targets[].request.login.token_cookie", "targets[].request.login.token_header", "targets[].request.login.type", "targets[].request.login.url",
			"targets[].request.login.keep_file", "targets[].request.login.steps[].method", "targets[].request.login.steps[].url", "targets[].request.login.refresh_steps[].method", "targets[].request.login.refresh_steps[].url",
			"targets[].request.method", "targets[].request.retry.codes[]"}},
	} {
		// An entry of discovered_targets holds every key of a target but
		// target to what the target holds it to, and has keys of its own.
		if tc.file == reflect.TypeFor[model.StaticTargetFile]() {
			for _, key := range slices.Clone(tc.want) {
				if rest, ok := strings.CutPrefix(key, "targets[]."); ok && rest != "target" {
					tc.want = append(tc.want, "discovered_targets[]."+rest)
				}
			}
			tc.want = append(tc.want, "discovered_targets[].discovery[].dns_sd.names[]", "discovered_targets[].discovery[].dns_sd.type", "discovered_targets[].discovery[].labels.*", "discovered_targets[].discovery[].name", "discovered_targets[].shard_key", "discovered_targets[].target_template",
				"discovered_targets[].discovery[].file_sd.files[]", "discovered_targets[].discovery[].gcp_projects.parents[]", "discovered_targets[].discovery[].gcp_projects.query", "discovered_targets[].discovery[].gcp_shards.targets[]", "discovered_targets[].discovery[].http_sd.url", "discovered_targets[].discovery[].kafka_shards.targets[]", "discovered_targets[].discovery[].kubernetes.address_type", "discovered_targets[].discovery[].kubernetes.namespaces[]", "discovered_targets[].discovery[].opcua_find_servers.url")
			// A build with the discovery rules has their keys too.
			if discovery.Rules != nil {
				tc.want = append(tc.want, "discovered_targets[].from_annotations.collectors[]", "discovered_targets[].from_annotations.prefix", "discovered_targets[].observers[]", "discovered_targets[].weight_template", "discovered_targets[].when", "observers[].dns_sd.names[]", "observers[].dns_sd.type", "observers[].file_sd.files[]", "observers[].http_sd.url", "observers[].kubernetes.address_type", "observers[].kubernetes.namespaces[]", "observers[].kubernetes.role", "observers[].name")
			}
		}
		got := model.SortedKeys(textOnlyKeys(tc.file))
		slices.Sort(tc.want)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s holds to text alone\n%q\nwant\n%q", name, got, tc.want)
		}
	}
	if got := textOnlyKeys(reflect.TypeFor[model.MetricRule]()); len(got) != 0 {
		t.Errorf("a type that is no file's holds %v to text", got)
	}
}
