package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// requestConfigType is a collector's request block, whose properties are
// its common part's keys and the own keys of every request type
// (ownRequestKeys).
var requestConfigType = reflect.TypeFor[model.RequestConfig]()

// ownRequestKeys adds each request type's own keys to the properties of the
// request block at path. These are the keys a collector of the type writes
// beside the common part's (fetch.RequestType.Config):
//   - for a built type, as its struct and its KeyRules say;
//   - for a type the build left out, as the catalogue holds them
//     (fetch.UnbuiltRequestKeys).
//
// So the schema describes every key of every type of the tree in every build.
//
// A key that several types have of their own is described by each in turn,
// and held to what holds for all of them (sharedKeySchema). What only one of
// them holds it to is a rule of that type (sharedKeyRules).
func ownRequestKeys(properties map[string]any, path string, rules map[string]map[string]any) {
	for key, owners := range ownKeyOwners(path, rules) {
		properties[key] = sharedKeySchema(owners)
	}
}

// ownKeyOwners are the schemas of every type's own keys, by key and then by
// type, for the request block at path.
func ownKeyOwners(path string, rules map[string]map[string]any) map[string]map[string]map[string]any {
	owners := map[string]map[string]map[string]any{}
	add := func(key, requestType string, schema any) {
		if owners[key] == nil {
			owners[key] = map[string]map[string]any{}
		}
		owners[key][requestType] = schema.(map[string]any)
	}
	for _, rt := range fetch.OwnKeyTypes() {
		for key, schema := range ownKeySchemas(rt, path, rules) {
			add(key, rt.Name, schema)
		}
	}
	for _, entry := range fetch.UnbuiltRequestKeys() {
		var schema any
		if err := json.Unmarshal([]byte(entry.Schema), &schema); err != nil {
			panic(fmt.Sprintf("internal/fetch/requestkeys_catalogue.go: request.%s: %v", entry.Key, err))
		}
		add(entry.Key, entry.Type, asMade(schema))
	}
	return owners
}

// sharedKeySchema is the schema of a key that the types of owners have of
// their own: the one owner's, or, of several, what their schemas agree on,
// the values any of them takes, and their descriptions one after another.
func sharedKeySchema(owners map[string]map[string]any) map[string]any {
	names := slices.Sorted(maps.Keys(owners))
	shared := owners[names[0]]
	for _, name := range names[1:] {
		shared = commonSchema(shared, owners[name])
	}
	return shared
}

// commonSchema is the schema that takes what either of two schemas of one Go
// type takes. The entries of a list are taken so too.
func commonSchema(one, other map[string]any) map[string]any {
	common := map[string]any{}
	for keyword, value := range one {
		beside, ok := other[keyword]
		switch {
		case !ok:
		case keyword == "description":
			common[keyword] = value.(string) + " " + beside.(string)
		case keyword == "enum":
			values := slices.Clone(value.([]string))
			for _, added := range beside.([]string) {
				if !slices.Contains(values, added) {
					values = append(values, added)
				}
			}
			common[keyword] = values
		case keyword == "items":
			common[keyword] = commonSchema(value.(map[string]any), beside.(map[string]any))
		case reflect.DeepEqual(value, beside):
			common[keyword] = value
		}
	}
	return common
}

// sharedKeyRules are, by built type, the schemas of the own keys the type
// shares the name of with another, without their descriptions: what a request
// block of the type holds them to beyond sharedKeySchema.
func sharedKeyRules(path string, rules map[string]map[string]any) map[string]map[string]any {
	held := map[string]map[string]any{}
	for key, owners := range ownKeyOwners(path, rules) {
		if len(owners) < 2 {
			continue
		}
		for requestType, schema := range owners {
			schema = maps.Clone(schema)
			delete(schema, "description")
			if held[requestType] == nil {
				held[requestType] = map[string]any{}
			}
			held[requestType][key] = schema
		}
	}
	return held
}

// asMade is a schema read back from JSON in the shapes schemaFor and the
// rules make it in, which the load reads it by (kindsOf): a list of texts
// as a []string, and a whole number as an int.
func asMade(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, sub := range value {
			value[key] = asMade(sub)
		}
		return value
	case []any:
		texts := make([]string, 0, len(value))
		for i, sub := range value {
			value[i] = asMade(sub)
			if text, ok := value[i].(string); ok {
				texts = append(texts, text)
			}
		}
		if len(texts) == len(value) && len(value) > 0 {
			return texts
		}
		return value
	case float64:
		if whole := int(value); float64(whole) == value {
			return whole
		}
	}
	return value
}

// ownKeySchemas are the schemas of the own keys of rt, by key, for the
// request block at path, with rt's KeyRules beside rules.
func ownKeySchemas(rt *fetch.RequestType, path string, rules map[string]map[string]any) map[string]any {
	if rt.KeyRules != nil {
		own := map[string]map[string]any{}
		maps.Copy(own, rules)
		rules = own
		for at, rule := range rt.KeyRules() {
			rules[joinSchemaPath(path, at)] = rule
		}
	}
	return fieldSchemas(reflect.TypeOf(rt.Config), path, rules)
}

// commonKeyRules are what a request block of the type holds the common part's
// keys to beyond the schema every type has of them, by key, such as the values
// starttls has for the type.
func commonKeyRules(rt *fetch.RequestType) map[string]any {
	held := map[string]any{}
	if rt.KeyRules == nil {
		return held
	}
	for key, rule := range rt.KeyRules() {
		if slices.Contains(rt.Fields, key) {
			held[key] = rule
		}
	}
	return held
}
