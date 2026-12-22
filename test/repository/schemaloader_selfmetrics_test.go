//go:build !select_request_types || request_type_http

package repository

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// web.self_metrics holds switches, and its groups block switches nested
// under it: groups and groups.integrations. Every switch, created_timestamps
// among them, is accepted by the schema and the exporter alike as true and
// as false, and refused by both as anything else: a number, a word, text
// that reads true, a list. A key a block does not have is refused by both
// too, as is a request type that does not exist under groups.types. The
// keys are read from the blocks' types, so one added to them is held to the
// same.
func TestSchemaAndExporterAgreeOnSelfMetrics(t *testing.T) {
	schema := loadSchema(t)
	keys := map[string]bool{}
	var walk func(block reflect.Type, at string)
	walk = func(block reflect.Type, at string) {
		for field := range block.Fields() {
			key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
			path := at + "." + key
			kind := field.Type
			switch {
			case kind.Kind() == reflect.Struct:
				walk(kind, path)
				continue
			case kind.Kind() == reflect.Map && kind.Elem().Kind() == reflect.Bool:
				keys[path] = true
				continue
			// A *bool is a switch with a default.
			case kind.Kind() != reflect.Bool && (kind.Kind() != reflect.Pointer || kind.Elem().Kind() != reflect.Bool):
				t.Fatalf("%s is no switch; say here what it takes", path)
			}
			keys[path] = true
			for written, accepted := range map[string]bool{
				"true": true, "false": true,
				"1": false, "0": false, "sometimes": false, `"true"`: false, "[true]": false, "{}": false, "~": false,
			} {
				agree(t, schema, path+": "+written, nested(path, written), accepted)
			}
		}
	}
	walk(reflect.TypeFor[model.SelfMetricsConfig](), "web.self_metrics")
	for _, want := range []string{"web.self_metrics.created_timestamps", "web.self_metrics.native_histograms", "web.self_metrics.groups.runtime", "web.self_metrics.groups.per_request", "web.self_metrics.groups.integrations.otlp", "web.self_metrics.groups.types"} {
		if !keys[want] {
			t.Fatalf("the keys tried are %v, without %s", keys, want)
		}
	}
	agree(t, schema, "a request type switched off", nested("web.self_metrics.groups.types", "{sql: false}"), true)
	agree(t, schema, "no request type", nested("web.self_metrics.groups.types", "{nope: false}"), false)
	agree(t, schema, "a request type's switch that is no switch", nested("web.self_metrics.groups.types", "{sql: 1}"), false)
	agree(t, schema, "core, which has no switch", nested("web.self_metrics.groups.core", "true"), false)
	agree(t, schema, "a key the block does not have", "web: {self_metrics: {created_timestamp: true}}\n"+testutil.MinimalConfig, false)
}

// nested is a configuration that writes value at path, a dotted path of
// mappings.
func nested(path, value string) string {
	parts := strings.Split(path, ".")
	doc := value
	for _, part := range slices.Backward(parts) {
		doc = "{" + part + ": " + doc + "}"
	}
	return strings.TrimSuffix(strings.TrimPrefix(doc, "{"), "}") + "\n" + testutil.MinimalConfig
}
