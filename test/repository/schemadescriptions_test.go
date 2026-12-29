package repository

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// Every key of the published schemas has a description, which an editor shows
// beside it: a new key gets one from its rules or, when it means the same
// everywhere, from schemaKeyDescriptions (internal/config/configschemakeys.go).
func TestEveryKeyOfTheSchemasIsDescribed(t *testing.T) {
	files, err := filepath.Glob("configs/*.schema.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no schemas: %v", err)
	}
	for _, file := range files {
		var schema map[string]any
		if err := json.Unmarshal([]byte(read(t, file)), &schema); err != nil {
			t.Fatal(err)
		}
		for _, key := range keysWithoutDescription(schema, "") {
			t.Errorf("%s: %s has no description", file, key)
		}
	}
}

// keysWithoutDescription are the paths of the keys of schema, found at path,
// that have none.
func keysWithoutDescription(schema map[string]any, path string) []string {
	var found []string
	properties, _ := schema["properties"].(map[string]any)
	for name, value := range properties {
		key, ok := value.(map[string]any)
		if !ok {
			continue
		}
		at := path + name
		if description, _ := key["description"].(string); description == "" {
			found = append(found, at)
		}
		found = append(found, keysWithoutDescription(key, at+".")...)
	}
	for keyword, suffix := range map[string]string{"items": "[].", "additionalProperties": "*."} {
		if inner, ok := schema[keyword].(map[string]any); ok {
			found = append(found, keysWithoutDescription(inner, path+suffix)...)
		}
	}
	return found
}
