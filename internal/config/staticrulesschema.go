package config

import (
	"maps"
	"reflect"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The schemas of a build with the discovery_rules tag describe the
// discovery rules' keys; the committed schemas are the default build's,
// without them (docs/DISCOVERY-RULES.md).

// rulesNote ends the description of each key of the discovery rules.
const rulesNote = " Read by a build with the discovery_rules tag alone. See docs/DISCOVERY-RULES.md."

// RuleKeysSchema are the keys a rule reads itself, beside a static target's
// or a probe job's: allocator for the allocator's files, which take
// weight_template and shard_key, and probe for a probe job.
func RuleKeysSchema(allocator, probe bool) map[string]any {
	keys := map[string]any{
		ObserversKey: map[string]any{
			"type": "array", "minItems": 1, "uniqueItems": true, "items": map[string]any{"type": "string", "minLength": 1},
			"description": "The observers of the file whose endpoints the rule reads, in the order it reads them." + rulesNote,
		},
		"match": map[string]any{
			"type": "object", "minProperties": 1,
			"description": "Field paths of an endpoint, such as type, port_name or pod.labels.app, and what each must be: a value, ~ and an RE2 expression the whole value matches, a list of these, or a mapping of a map's keys. An endpoint without a field never matches it." + rulesNote,
		},
		"when": map[string]any{
			"type": "string", "minLength": 1,
			"description": "A jq program run on the endpoint's document; the endpoint matches when its first value is true. It may not read the clock, the environment, its input or a file." + rulesNote,
		},
		"target_template": map[string]any{
			"type":        "string",
			"description": "The target, {{endpoint.<path>}} standing for a field and {{endpoint.<path>:-<default>}} for a field or a default. Defaults to {{endpoint.address}}." + rulesNote,
		},
		"labels_from_endpoint": map[string]any{"type": "boolean", "description": "Add the labels namespace, pod, container, node and service of the endpoint's fields; the rule's own labels win." + rulesNote},
		"exclusive":            map[string]any{"type": "boolean", "description": "An endpoint the rule matches is no later rule's, of this file or the probe targets file." + rulesNote},
		"max_targets":          map[string]any{"type": "integer", "minimum": 1, "description": "How many targets the rule makes at most; those past it are skipped as over_bound. Defaults to --discovery.max-targets, 10000 in the exporter." + rulesNote},
	}
	keys["from_annotations"] = map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"prefix", "collectors"},
		"properties": map[string]any{
			"prefix":     map[string]any{"type": "string", "pattern": annotationPrefixPattern, "description": "The annotations' prefix, such as prometheus.io/."},
			"collectors": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string", "minLength": 1}, "description": "The collectors an annotation may name."},
		},
		"description": "Make a target of each pod or service whose annotations under prefix ask for one: <prefix>scrape: \"true\", <prefix>collector, and for a pod <prefix>port." + rulesNote,
	}
	if !allocator {
		keys["shard_key"] = map[string]any{"type": "string", "enum": OptionalEnum([]string{"address", "endpoint"}), "description": "The target allocator's; the exporter ignores it." + rulesNote}
		keys["weight_template"] = map[string]any{"type": "string", "description": "The target allocator's; the exporter ignores it." + rulesNote}
		return keys
	}
	shardKeys := []string{"address", "endpoint"}
	if probe {
		shardKeys = []string{"target", "address", "endpoint"}
	}
	keys["shard_key"] = map[string]any{"type": "string", "enum": OptionalEnum(shardKeys), "description": "What a target is allocated by: endpoint is the endpoint's key without its port, so every port of a pod goes to one replica." + rulesNote}
	keys["weight_template"] = map[string]any{"type": "string", "description": "A target's weight, filled from the endpoint as target_template is; one that is no number above 0 leaves the rule's weight." + rulesNote}
	return keys
}

// annotationPrefixPattern is a from_annotations prefix.
const annotationPrefixPattern = `^[a-z0-9]([a-z0-9.-]*[a-z0-9])?/([A-Za-z0-9][A-Za-z0-9._-]*)?$`

// ruleChoice is the rule that a rule has exactly one of match, when and
// from_annotations.
var ruleChoice = map[string]any{"oneOf": []any{
	map[string]any{"required": []string{"match"}}, map[string]any{"required": []string{"when"}}, map[string]any{"required": []string{"from_annotations"}},
}}

// WithRules is the schema of a discovered_targets entry or a probe job,
// entry, that takes a rule's keys too: with observers it is a rule, of
// exactly one of match, when and from_annotations, without the keys of
// inline discovery (inlineOnly), and without them it is what entry
// describes, required keys and all. A key both have, such as
// target_template, is the rule's, and the entry's own schema of it holds
// when it has no observers.
func WithRules(entry map[string]any, allocator, probe bool, inlineOnly []string) map[string]any {
	out := maps.Clone(entry)
	properties := maps.Clone(entry["properties"].(map[string]any))
	out["properties"] = properties
	inline, rule := map[string]any{}, map[string]any{}
	for key, schema := range RuleKeysSchema(allocator, probe) {
		if own, has := properties[key]; has {
			inline[key] = own
		} else {
			inline[key] = false
		}
		properties[key] = schema
	}
	for _, key := range inlineOnly {
		rule[key] = false
	}
	required, _ := entry["required"].([]string)
	out["required"] = []string{"name"}
	// A rule names its collector, but for one of from_annotations, whose
	// targets' annotations name theirs.
	collector := map[string]any{"if": map[string]any{"not": map[string]any{"required": []string{"from_annotations"}}}, "then": map[string]any{"required": []string{"collector"}}}
	out["if"] = map[string]any{"required": []string{ObserversKey}}
	out["then"] = map[string]any{"allOf": []any{ruleChoice, collector}, "properties": rule}
	otherwise := map[string]any{"required": required, "properties": inline}
	if anyOf, ok := entry["anyOf"]; ok {
		delete(out, "anyOf")
		otherwise["anyOf"] = anyOf
	}
	out["else"] = otherwise
	out["description"] = entry["description"].(string) + " With observers, a discovery rule: a target for every endpoint of its observers it matches." + rulesNote
	return out
}

// exporterObserver is an observer of the exporter's static target file, as
// its schema describes it: a dns_sd, file_sd, http_sd or kubernetes one.
type exporterObserver struct {
	Name         string                          `yaml:"name"`
	DNSSD        *model.DNSSDConfig              `yaml:"dns_sd"`
	FileSD       *model.FileSDConfig             `yaml:"file_sd"`
	HTTPSD       *model.HTTPSDConfig             `yaml:"http_sd"`
	Kubernetes   *model.ObserverKubernetesConfig `yaml:"kubernetes"`
	MaxEndpoints int                             `yaml:"max_endpoints"`
}

// ObserverRoles are what a kubernetes observer may list.
var ObserverRoles = []string{"pod", "endpointslice", "service", "node"}

// ObserverKubernetesRules are, by path from an observers list, the rules of
// a kubernetes observer beside a kubernetes source's.
func ObserverKubernetesRules() map[string]map[string]any {
	return map[string]map[string]any{
		"[].kubernetes.role":         {"enum": OptionalEnum(ObserverRoles), "description": "What is listed: pod, endpointslice (the default), service or node. Each needs the list permission on its objects; node a ClusterRole."},
		"[].kubernetes.address_type": {"enum": OptionalEnum([]string{"IPv4", "IPv6", "any"}), "description": "The endpointslice role's: the addressType of the EndpointSlices taken, IPv4, the default, IPv6, or any."},
	}
}

// exporterObserversSchema describes the exporter's observers.
func exporterObserversSchema() map[string]any {
	rules := map[string]map[string]any{
		"":                 {"minItems": 1, "description": "dns_sd, file_sd, http_sd and kubernetes observers, whose endpoints the rules of discovered_targets read." + rulesNote},
		"[]":               {"required": []string{"name"}, "oneOf": []any{map[string]any{"required": []string{"dns_sd"}}, map[string]any{"required": []string{"file_sd"}}, map[string]any{"required": []string{"http_sd"}}, map[string]any{"required": []string{discovery.KindKubernetes}}}},
		"[].name":          {"pattern": discoverySourceName.String(), "description": "Unique; what the rules name the observer by. Letters, digits, _, . and -, not starting with . or -."},
		"[].max_endpoints": {"minimum": 0, "description": "How many endpoints one answer may hold; one with more is a failure. 0 or left out takes 10000."},
	}
	for path, rule := range DiscoverySourceSchemaRules() {
		switch {
		case path == "[].kubernetes.port":
		case path == "[].kubernetes":
			rule = maps.Clone(rule)
			delete(rule, "required")
			rule["description"] = "The pods, EndpointSlices, Services or nodes of the cluster the exporter runs in, by role, listed and never watched."
			rules[path] = rule
		case strings.HasPrefix(path, "[].dns_sd"), strings.HasPrefix(path, "[].file_sd"), strings.HasPrefix(path, "[].http_sd"), strings.HasPrefix(path, "[].kubernetes."):
			rules[path] = rule
		}
	}
	maps.Copy(rules, ObserverKubernetesRules())
	schema := schemaFor(reflect.TypeFor[[]exporterObserver](), "", rules)
	// A kubernetes observer is a kubernetes source's keys, inline, but
	// port, and its role.
	kubernetes := schema["items"].(map[string]any)["properties"].(map[string]any)[discovery.KindKubernetes].(map[string]any)
	delete(kubernetes["properties"].(map[string]any), "port")
	return schema
}
