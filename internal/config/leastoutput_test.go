package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// A limits.max_output_bytes that is set is at least the answer of a Python
// script that emits no metric (transform.MinPythonOutputBytes). These tests
// hold the check of the limits to what it was for every other limit, and the
// schemas to the same least as the loader.

// The schemas of the configuration and of a collector file say the least of
// limits.max_output_bytes as the loader has it: beside what a size is held
// to, a number is 0 or at least transform.MinPythonOutputBytes, text under
// it is refused (schemarule.LeastSize), and its description says the
// number. The two response limits say theirs, MinResponseBytes, and
// limits.max_script_memory its 32MiB, the same way. request.max_total_bytes
// is described as every size was: a whole number from 0 or text of the
// pattern, and nothing more.
func TestTheSchemasHoldAnOutputLimitToTheLeastOfTheLoader(t *testing.T) {
	size := map[string]any{"type": []string{"integer", "string"}, "minimum": 0, "pattern": model.ByteSizePattern}
	for name, schema := range map[string]map[string]any{"the configuration": configSchema(), "a collector file": collectorFileSchema()} {
		collector := schema["properties"].(map[string]any)["collectors"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)
		limits := collector["limits"].(map[string]any)["properties"].(map[string]any)
		request := collector["request"].(map[string]any)["properties"].(map[string]any)
		output := limits["max_output_bytes"].(map[string]any)
		want := map[string]any{"type": size["type"], "minimum": 0, "pattern": model.ByteSizePattern, "description": output["description"],
			"anyOf": []any{map[string]any{"const": 0}, map[string]any{"minimum": int64(transform.MinPythonOutputBytes)}}, "not": schemarule.LeastSize(int64(transform.MinPythonOutputBytes))}
		if description, _ := output["description"].(string); !reflect.DeepEqual(output, want) || !containsAll(description, "At least 38 bytes", "0, like the key left out, is the default, 1MiB") {
			t.Errorf("%s: limits.max_output_bytes is described as %v", name, output)
		}
		for key, least := range map[string]struct {
			node  any
			bytes int64
			says  string
		}{
			"limits.max_response_bytes": {limits["max_response_bytes"], MinResponseBytes, "At least 1KiB"},
			"limits.max_script_memory":  {limits["max_script_memory"], minScriptMemory, "At least 32MiB"},
		} {
			described, _ := least.node.(map[string]any)
			want := map[string]any{"type": size["type"], "minimum": 0, "pattern": model.ByteSizePattern, "description": described["description"],
				"anyOf": []any{map[string]any{"const": 0}, map[string]any{"minimum": least.bytes}}, "not": schemarule.LeastSize(least.bytes)}
			if description, _ := described["description"].(string); !reflect.DeepEqual(described, want) || !containsAll(description, least.says, "0, ") {
				t.Errorf("%s: %s is described as %v", name, key, described)
			}
		}
		for key, node := range map[string]any{"request.max_total_bytes": request["max_total_bytes"]} {
			described, _ := node.(map[string]any)
			without := map[string]any{}
			for keyword, value := range described {
				if keyword != "description" {
					without[keyword] = value
				}
			}
			if !reflect.DeepEqual(without, size) {
				t.Errorf("%s: %s is described as %v, want what every size is held to and no more", name, key, described)
			}
		}
	}
}

// containsAll reports whether text has every part.
func containsAll(text string, parts ...string) bool {
	for _, part := range parts {
		if !strings.Contains(text, part) {
			return false
		}
	}
	return true
}
