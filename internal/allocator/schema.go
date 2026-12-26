package allocator

import (
	"maps"
	"reflect"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The allocator's own files have JSON Schemas of their own, for editors, as
// the exporter's files do. configs/allocator-static-targets.schema.json is
// for the static target file the allocator reads, which is the exporter's
// with discovered_targets beside targets. configs/probe-targets.schema.json
// is for the probe targets file. Each is generated from the structs the
// allocator decodes, with rules by path adding what a struct cannot say.
// They are printed by pue-allocator --static-targets-file-schema and
// --probe-targets-file-schema and written by make schemas. A test fails when
// a committed file and its generation differ, and another when a schema's
// keys and the decoder's differ. The exporter's own static target schema
// keeps refusing discovered_targets, as the exporter does. As with the
// exporter's, the allocator's checks at load remain the authority: they also
// check what no schema can, such as that a collector is the configuration's.

// The published schemas' file names, in configs.
const (
	StaticTargetsSchemaFile = "allocator-static-targets.schema.json"
	ProbeTargetsSchemaFile  = "probe-targets.schema.json"
)

// StaticTargetsSchemaJSON renders the schema of the allocator's static
// target file.
func StaticTargetsSchemaJSON() ([]byte, error) {
	return config.RenderSchema(staticTargetsSchema())
}

// ProbeTargetsSchemaJSON renders the schema of the probe targets file.
func ProbeTargetsSchemaJSON() ([]byte, error) {
	return config.RenderSchema(probeTargetsSchema())
}

// staticTargetsSchema is the exporter's static target file schema with
// discovered_targets: targets may then be empty or left out, as the
// allocator takes a file of discovered targets alone.
func staticTargetsSchema() map[string]any {
	schema := config.StaticTargetsSchema()
	properties := schema["properties"].(map[string]any)
	delete(properties["targets"].(map[string]any), "minItems")
	// A target of the allocator's file may weigh more or less than 1; the
	// copies keep the exporter's target, which the entries are made from
	// below, as it is.
	targets := maps.Clone(properties["targets"].(map[string]any))
	item := maps.Clone(targets["items"].(map[string]any))
	itemProperties := maps.Clone(item["properties"].(map[string]any))
	item["properties"], targets["items"] = itemProperties, item
	itemProperties[weightKey] = weightSchema("The target's weight against the other targets: how much of a member it takes. Defaults to default_weight.")
	properties["targets"] = targets
	properties[defaultWeightKey] = weightSchema("The weight of a target or a discovered_targets entry that sets none. Defaults to 1.")
	target := properties["targets"].(map[string]any)["items"].(map[string]any)
	entry := discoveredEntrySchema(target)
	if discovery.Rules != nil {
		properties[config.ObserversKey] = observersSchema()
		entry = config.WithRules(entry, true, false, []string{"discovery", weightLabelKey})
	}
	properties[config.DiscoveredTargetsKey] = map[string]any{
		"type":        "array",
		"minItems":    1,
		"items":       entry,
		"description": "Static targets written once for every target their discovery finds: each entry is a static target without target, whose other keys every target it makes takes. Only the allocator reads it; the exporter refuses it. See docs/ALLOCATOR.md#discovering-targets.",
	}
	schema["required"] = []string{"interval"}
	schema["anyOf"] = []any{
		map[string]any{"required": []string{"targets"}, "properties": map[string]any{"targets": map[string]any{"minItems": 1}}},
		map[string]any{"required": []string{config.DiscoveredTargetsKey}},
	}
	schema["description"] = "The static target file of the target allocator (pue-allocator --static-targets-file): the exporter's static target file, split among the replicas, with discovered_targets beside targets, or in their place. See docs/ALLOCATOR.md#static-targets."
	schema["$id"] = config.SchemaID(StaticTargetsSchemaFile)
	schema["title"] = "prometheus-universal-exporter allocator static target file"
	return schema
}

// discoveredEntrySchema describes a discovered_targets entry from target,
// the schema of a static target. It has the target's keys except target,
// whose value discovery finds, and the keys the entry reads itself
// (readDiscoveredEntry): name, required, discovery, target_template and
// shard_key, which allocates a target by its address.
func discoveredEntrySchema(target map[string]any) map[string]any {
	// The copies are of the two maps changed here: the rest is shared with
	// targets, and left as it is.
	entry := maps.Clone(target)
	properties := maps.Clone(target["properties"].(map[string]any))
	entry["properties"] = properties
	delete(properties, "target")
	properties["name"] = map[string]any{
		"type":        "string",
		"pattern":     targetName.String(),
		"description": "The entry's name, which each target it makes is named after: <name>_<address>, the address escaped (10.0.0.5:9100 is 10_0_0_5_3A9100) or, when it holds other characters or is long, cut and followed by _X and 16 hex digits of its SHA-256. Required, unique among the entries, and not another entry's name followed by _.",
	}
	discovery := discoveryListSchema()
	discovery["minItems"] = 1
	properties["discovery"] = discovery
	properties["target_template"] = targetTemplateSchema()
	properties[weightKey] = weightSchema("The weight of each target the entry makes, unless weight_label gives one of its own. Defaults to the file's default_weight.")
	properties[weightLabelKey] = weightLabelSchema()
	properties["shard_key"] = map[string]any{
		"type":        "string",
		"enum":        config.OptionalEnum([]string{ShardKeyAddress}),
		"description": "address allocates each target by its address, so the targets of several entries at one address share a replica; left out, a target is allocated by its name.",
	}
	entry["required"] = []string{"name", "collector", "discovery"}
	entry["description"] = "A static target written for every target its discovery finds, checked at load with the address 192.0.2.1:9100 in place of a discovered one, projects/sample-project when its sources are all gcp_projects, or solarmanv5://192.0.2.1:8899/1 when they are all solarman_scan."
	return entry
}

// probeTargetsSchema describes the probe targets file (ProbeFile): probe_jobs,
// and x- keys of its own for YAML anchors.
func probeTargetsSchema() map[string]any {
	schema := config.SchemaOf(reflect.TypeFor[ProbeFile](), probeTargetsSchemaRules())
	properties := schema["properties"].(map[string]any)
	job := properties["probe_jobs"].(map[string]any)["items"].(map[string]any)
	job["properties"].(map[string]any)["discovery"] = discoveryListSchema()
	job["properties"].(map[string]any)["target_template"] = targetTemplateSchema()
	job["properties"].(map[string]any)[weightKey] = weightSchema("The weight of each of the job's targets, unless weight_label gives one of its own. Defaults to the file's default_weight.")
	job["properties"].(map[string]any)[weightLabelKey] = weightLabelSchema()
	if discovery.Rules != nil {
		properties["probe_jobs"].(map[string]any)["items"] = config.WithRules(job, true, true, []string{"discovery", weightLabelKey, "targets"})
		properties[config.ObserversKey] = observersSchema()
	}
	properties[defaultWeightKey] = weightSchema("The weight of a job that sets none. Defaults to 1.")
	schema["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	schema["$id"] = config.SchemaID(ProbeTargetsSchemaFile)
	config.AllowExtensionKeys(schema)
	schema["title"] = "prometheus-universal-exporter allocator probe targets file"
	return schema
}

// probeTargetsSchemaRules adds, by path, what the ProbeFile struct cannot say
// (checkProbeFile, checkProbeJob).
func probeTargetsSchemaRules() map[string]map[string]any {
	paramNames := map[string]any{"pattern": labelName.String(), "not": map[string]any{"enum": []string{"target", "collector", "debug"}}}
	labelNames := map[string]any{"pattern": labelName.String(), "not": map[string]any{"anyOf": []any{map[string]any{"pattern": "^__"}, map[string]any{"const": "instance"}}}}
	return map[string]map[string]any{
		"": {
			"required":    []string{"probe_jobs"},
			"description": "The probe targets file of the target allocator (pue-allocator --probe-targets-file): probe jobs, whose targets the allocator hands Prometheus through HTTP service discovery at /v1/sd/<name>, each pointed at the replica that probes it. See docs/ALLOCATOR.md#probe-targets.",
		},
		"probe_jobs": {"minItems": 1, "description": "The probe jobs."},
		"probe_jobs[]": {
			"required": []string{"name", "collector"},
			"anyOf": []any{
				map[string]any{"required": []string{"targets"}, "properties": map[string]any{"targets": map[string]any{"minItems": 1}}},
				map[string]any{"required": []string{"discovery"}, "properties": map[string]any{"discovery": map[string]any{"minItems": 1}}},
			},
			"description": "Targets probed with one collector, at least one written or found by discovery.",
		},
		"probe_jobs[].name":      {"pattern": probeJobName.String(), "description": "Unique: the job's path, /v1/sd/<name>. Letters, digits, _, . and -, not starting with . or -."},
		"probe_jobs[].collector": {"minLength": 1, "description": "The collector of the configuration every probe of the job names."},
		"probe_jobs[].targets":   {"description": "The probes' targets, each listed once and checked as a static target's target is for the collector's request type."},
		"probe_jobs[].targets[]": {"minLength": 1},
		"probe_jobs[].params":    {"propertyNames": paramNames, "description": "Probe parameters sent on every probe, as __param_<name> labels: timeout, path, param_<name> and the others the collector's request type takes, checked as a probe checks them. Not target, collector or debug."},
		"probe_jobs[].labels":    {"propertyNames": labelNames, "description": "Labels on every target of the job; one written \"\" is left out. Not instance, which the allocator sets, nor a name starting with __."},
		"probe_jobs[].shard_key": {"enum": config.OptionalEnum([]string{ShardKeyTarget, ShardKeyAddress}), "description": "What a probe is allocated by: target, the default, its target as written, or address, the host and port it reaches."},
	}
}

// weightSchema describes a weight (weightMilli): a number above 0 and at
// most MaxWeight. That it has at most three decimals is checked at load
// alone. Editors' validators work out a schema's multipleOf of 0.001 in
// floating point, and then refuse 0.3, since 0.3 / 0.001 is not a whole
// number in binary.
func weightSchema(description string) map[string]any {
	return map[string]any{
		"type":             "number",
		"exclusiveMinimum": 0,
		"maximum":          MaxWeight,
		"description":      description + " A number above 0 and at most 1000, with at most three decimals. See docs/ALLOCATOR.md#weights-and-capacity.",
	}
}

// weightLabelSchema describes a weight_label.
func weightLabelSchema() map[string]any {
	return map[string]any{
		"type":        "string",
		"pattern":     config.OptionalPattern(labelName.String()),
		"description": "A label of the discovery sources, such as __meta_pue_weight, whose value is a discovered target's weight; a value that is missing or no weight leaves the target the weight above, and a change of less than 20% from the weight in force is ignored.",
	}
}

// targetTemplateSchema describes a target_template, a probe job's or an
// entry's (discovery.CheckTemplate).
func targetTemplateSchema() map[string]any {
	return map[string]any{
		"type":        "string",
		"pattern":     config.OptionalPattern(`\{\{address\}\}`),
		"description": "Makes a target of each discovered address, " + AddressPlaceholder + " standing for it, such as https://" + AddressPlaceholder + "/health; without one the address is the target.",
	}
}

// discoveryListSchema describes a discovery list, a probe job's or an
// entry's, from DiscoveryConfig, with what checkDiscovery checks that a
// schema can say. A kubernetes source of the list takes no role, which is
// an observer's.
func discoveryListSchema() map[string]any {
	list := config.SchemaOf(reflect.TypeFor[[]DiscoveryConfig](), discoverySchemaRules())
	list["description"] = "Discovery sources, whose targets are allocated as written ones are. See docs/ALLOCATOR.md#sources."
	return list
}

// observersSchema describes an observers list, from ObserverConfig, with
// the rules of a discovery list's sources: each named, a kubernetes one of
// a role and no port, and max_endpoints for max_targets.
func observersSchema() map[string]any {
	rules := map[string]map[string]any{}
	for path, rule := range discoverySchemaRules() {
		switch path {
		case "[].labels", "[].labels.*", "[].max_targets", "[].kubernetes.port":
			continue
		case "[].kubernetes":
			rule = maps.Clone(rule)
			delete(rule, "required")
			rule["description"] = "The pods, EndpointSlices, Services or nodes of the cluster the allocator runs in, by role, listed and never watched."
		case "[].name":
			rule = map[string]any{"pattern": discoveryName.String(), "description": "Unique across the static target file's and the probe targets file's observers; what the rules name the observer by."}
		}
		rules[path] = rule
	}
	rules[""] = map[string]any{"minItems": 1, "description": "Observers, whose endpoints the rules of discovered_targets and probe_jobs read." + " Read by a build with the discovery_rules tag alone. See docs/DISCOVERY-RULES.md."}
	rules["[]"] = maps.Clone(rules["[]"])
	rules["[]"]["required"] = []string{"name"}
	rules["[]"]["description"] = "One observer: a name and exactly one of file_sd, http_sd, kubernetes and dns_sd."
	rules["[].max_endpoints"] = map[string]any{"minimum": 0, "description": "How many endpoints one answer may hold; one with more is a failure. 0 or left out takes --discovery.max-targets."}
	maps.Copy(rules, config.ObserverKubernetesRules())
	schema := config.SchemaOf(reflect.TypeFor[[]ObserverConfig](), rules)
	// A kubernetes observer is a kubernetes source's keys, inline, but
	// port, and its role.
	kubernetes := schema["items"].(map[string]any)["properties"].(map[string]any)["kubernetes"].(map[string]any)
	delete(kubernetes["properties"].(map[string]any), "port")
	return schema
}

// discoverySchemaRules adds, by path from a discovery list, what the
// DiscoveryConfig struct cannot say.
func discoverySchemaRules() map[string]map[string]any {
	reserved := model.SortedKeys(discovery.ReservedTargetLabels)
	labelPattern := labelName.String()
	rules := map[string]map[string]any{
		"[].name": {"pattern": config.OptionalPattern(discoveryName.String()), "description": "Unique in its list, in the metrics and logs. Letters, digits, _, . and -, not starting with . or -. Defaults to the source's kind and place, such as file_sd_1."},
		"[].labels": {
			"propertyNames": map[string]any{"pattern": labelPattern, "not": map[string]any{"anyOf": []any{map[string]any{"pattern": "^__"}, map[string]any{"enum": reserved}}}},
			"description":   "Labels set from the source's own, each target's label of the key taking the value of the label the value names, such as namespace: __meta_kubernetes_namespace. Not job, instance or static_target, nor a name starting with __.",
		},
		"[].labels.*":    {"pattern": labelPattern},
		"[].max_targets": {"description": "How many targets one answer may hold; one with more is a failure. 0 or left out takes --discovery.max-targets."},
	}
	// The kinds of source read alike in the exporter's static target file.
	maps.Copy(rules, config.DiscoverySourceSchemaRules())
	return rules
}

// SelfMetricsSchemaFile is the published schema of the self-metrics file.
const SelfMetricsSchemaFile = "allocator-self-metrics.schema.json"

// SelfMetricsSchemaJSON renders the schema of the file of
// --self-metrics.config-file (SelfMetricsConfig): its groups, and the
// exporter's otlp block without the keys the allocator refuses.
func SelfMetricsSchemaJSON() ([]byte, error) {
	return config.RenderSchema(selfMetricsSchema())
}

func selfMetricsSchema() map[string]any {
	group := func(text string) map[string]any {
		return map[string]any{"type": "boolean", "description": text + " true, the default, publishes it; false leaves it out."}
	}
	otlp := maps.Clone(config.OTLPSchema())
	properties := maps.Clone(otlp["properties"].(map[string]any))
	for _, key := range []string{"logs", "traces", "probe_attributes"} {
		delete(properties, key)
	}
	otlp["properties"] = properties
	otlp["description"] = "Sends every series of /metrics over OTLP/HTTP each interval, as the exporter's otlp block sends its metrics, logs, traces and probe_attributes left out: the allocator sends its metrics alone. service_name defaults to pue-allocator, and resource_attributes gets service.instance.id, the instance's ID, unless it sets it. See docs/ALLOCATOR.md#metrics."
	return map[string]any{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"$id":                  config.SchemaID(SelfMetricsSchemaFile),
		"title":                "prometheus-universal-exporter allocator self-metrics file",
		"description":          "The Target Allocator's own metrics (pue-allocator --self-metrics.config-file), read at the start. See docs/ALLOCATOR.md#metrics.",
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"groups": map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"description":          "Each group of /metrics on or off; a group left out is on. core, whether the allocator works, has no switch.",
				"properties": map[string]any{
					SelfMetricsAllocation: group("What each member is given: the targets, their weight, the capacities, the load ratios and the weight label fallbacks; and how the last scrapes of the static targets went."),
					SelfMetricsDiscovery:  group("The discovery sources' families and, with the discovery rules, the observers' and rules'."),
					SelfMetricsPeers:      group("The families of --peers, published only with it."),
					SelfMetricsRuntime:    group("The go_ and process_ series, as prometheus/client_golang publishes them."),
					SelfMetricsOTLP:       group("The OTLP export's own families, published only while otlp sends the metrics."),
				},
			},
			"otlp": otlp,
		},
	}
}
