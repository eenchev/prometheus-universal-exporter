package config

import (
	"maps"
	"reflect"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
)

// DNSSDSchemaRules are the rules of a dns_sd source's keys, by path from
// prefix, the path of the source: what the exporter's and the allocator's
// schemas both say of one.
func DNSSDSchemaRules(prefix string) map[string]map[string]any {
	// A refresh_interval is at least 1s, or 0, the default.
	least := schemarule.LeastDuration(time.Second, true)
	return map[string]map[string]any{
		prefix + "dns_sd": {
			"required":    []string{"names"},
			"if":          map[string]any{"properties": map[string]any{"type": map[string]any{"enum": []string{"A", "AAAA"}}}, "required": []string{"type"}},
			"then":        map[string]any{"required": []string{"port"}},
			"else":        map[string]any{"not": map[string]any{"required": []string{"port"}}},
			"description": "Names looked up in the DNS as Prometheus's dns_sd_configs looks them up: each SRV record a target at its target and port, or each A or AAAA record a target at its address and port.",
		},
		prefix + "dns_sd.names":            {"minItems": 1, "uniqueItems": true, "description": "The names looked up, each once, as absolute names, such as _metrics._tcp.example.com."},
		prefix + "dns_sd.names[]":          {"minLength": 1, "pattern": "^[" + schemarule.SurroundingBlank + "]*[A-Za-z0-9_.-]+[" + schemarule.SurroundingBlank + "]*$"},
		prefix + "dns_sd.type":             {"enum": optionalEnum([]string{"SRV", "A", "AAAA"}), "description": "The record type asked for: SRV, the default, A or AAAA."},
		prefix + "dns_sd.port":             {"minimum": 1, "maximum": 65535, "description": "The port of the targets of an A or AAAA source, required for those and refused for SRV, whose records carry their own."},
		prefix + "dns_sd.server":           {"description": "A DNS server, host or host:port (port 53 by default), asked instead of the system's nameservers."},
		prefix + "dns_sd.refresh_interval": {"not": least, "description": "How often the names are looked up, at least 1s. Defaults to 30s."},
		prefix + "dns_sd.timeout":          {"description": "How long the lookups of all the names may take together, no longer than refresh_interval. Defaults to 10s, or refresh_interval when that is shorter."},
	}
}

// DiscoverySourceSchemaRules are the rules of a discovery source's kinds,
// by path from a discovery list ([]): what the exporter's and the
// allocator's schemas both say of one. The keys every source has, name,
// labels and max_targets, are each schema's own.
func DiscoverySourceSchemaRules() map[string]map[string]any {
	// A refresh_interval is at least 1s, or 0, the default.
	refreshLeast := schemarule.LeastDuration(time.Second, true)
	// written is the rule that an object has the key and that it is not
	// "", which is taken for the key left out.
	written := func(key string) map[string]any {
		return map[string]any{"required": []string{key}, "properties": map[string]any{key: map[string]any{"not": map[string]any{"const": ""}}}}
	}
	var oneOf []any
	for _, kind := range discovery.SourceKinds {
		oneOf = append(oneOf, map[string]any{"required": []string{kind}})
	}
	rules := map[string]map[string]any{
		"[]":               {"oneOf": oneOf, "description": "One source: exactly one of " + discovery.SourceKindsText + "."},
		"[].file_sd":       {"required": []string{"files"}, "description": "Prometheus file_sd files: JSON or YAML lists of target groups."},
		"[].file_sd.files": {"minItems": 1, "description": "Paths or patterns, relative to the directory of the file that names them; a pattern that matches nothing gives no targets."},
		"[].file_sd.files[]": {
			"pattern":     `\.(` + caseless("json") + "|" + caseless("yml") + "|" + caseless("yaml") + `)$`,
			"description": "Ends in .json, .yml or .yaml, which tells how its files are read.",
		},
		"[].file_sd.refresh_interval":  {"not": refreshLeast, "description": "How often the files are read again, at least 1s. Defaults to 1m."},
		"[].http_sd":                   {"required": []string{"url"}, "description": "A URL asked for target groups as Prometheus's HTTP service discovery asks it."},
		"[].http_sd.url":               {"pattern": "^" + caseless("http") + "[sS]?://[^/?#@]+([/?#]|$)", "description": "An absolute http or https URL, without credentials."},
		"[].http_sd.refresh_interval":  {"not": refreshLeast, "description": "How often the URL is asked, at least 1s. Defaults to 1m."},
		"[].http_sd.timeout":           {"description": "How long a request may take, no longer than refresh_interval. Defaults to 10s, or refresh_interval when that is shorter."},
		"[].http_sd.bearer_token_file": {"description": "A file holding a token sent as Authorization: Bearer, read again at every refresh. Relative to the directory of the file that names it."},
		"[].http_sd.tls": {"allOf": []any{
			map[string]any{"if": written("cert_file"), "then": written("key_file")},
			map[string]any{"if": written("key_file"), "then": written("cert_file")},
		}, "description": "TLS for an https URL, as the exporter's tls block: ca_file, cert_file with key_file, server_name and insecure_skip_verify."},
		"[].kubernetes": {
			"required":    []string{"port"},
			"not":         map[string]any{"required": []string{"namespaces", "all_namespaces"}, "properties": map[string]any{"namespaces": map[string]any{"minItems": 1}, "all_namespaces": map[string]any{"const": true}}},
			"description": "The discovery.k8s.io/v1 EndpointSlices of the cluster the exporter or the allocator runs in, listed with its pod's service account.",
		},
		"[].kubernetes.namespaces":     {"uniqueItems": true, "description": "The namespaces listed, each once; none lists its own pod's. Not with all_namespaces."},
		"[].kubernetes.namespaces[]":   {"pattern": discovery.DNSLabel.String(), "maxLength": 63},
		"[].kubernetes.all_namespaces": {"description": "List the EndpointSlices of every namespace, which needs a ClusterRole."},
		"[].kubernetes.label_selector": {"description": "A Kubernetes label selector, checked at load."},
		// A number is held to the bounds, which apply to numbers alone, and
		// a name to the pattern.
		"[].kubernetes.port": {
			"type": []string{"string", "integer"}, "minimum": 1, "maximum": 65535,
			"anyOf":       []any{map[string]any{"type": "integer"}, map[string]any{"type": "string", "pattern": discovery.PortName.String(), "maxLength": discovery.MaxPortName}},
			"description": "The endpoint port the targets are at: its name, as the Service names it, or its number.",
		},
		"[].kubernetes.include_not_ready":        {"description": "Take the endpoints that are not ready too."},
		"[].kubernetes.address_type":             {"enum": optionalEnum([]string{"IPv4", "IPv6", "any"}), "description": "The addressType of the EndpointSlices taken: IPv4, the default, IPv6, or any, which takes FQDN slices too. A dual-stack Service has a slice of each family."},
		"[].kubernetes.refresh_interval":         {"not": refreshLeast, "description": "How often the EndpointSlices are listed, at least 1s. Defaults to 30s."},
		"[].kubernetes.timeout":                  {"description": "How long a listing, every page of it, may take, no longer than refresh_interval. Defaults to 10s, or refresh_interval when that is shorter."},
		"[].gcp_projects":                        {"description": "Google Cloud projects, listed with Resource Manager's projects.search: each active project a target, projects/<project ID>, for a gcpmonitoring collector. See docs/GCPMONITORING.md#discovering-the-projects."},
		"[].gcp_projects.parents":                {"maxItems": discovery.MaxGCPParents, "uniqueItems": true, "description": "The folders and organizations whose direct children are listed, each folders/<number> or organizations/<number>; none lists every project the account may see."},
		"[].gcp_projects.parents[]":              {"pattern": discovery.GCPParent.String()},
		"[].gcp_projects.query":                  {"pattern": discovery.GCPQuery.String(), "description": "More of projects.search's query, ANDed with the parents and state:ACTIVE, such as labels.env:prod."},
		"[].gcp_projects.credentials_file":       {"description": "A service account's key file, used in place of the metadata server's token; GOOGLE_APPLICATION_CREDENTIALS names one when left out. Relative to the directory of the file that names it."},
		"[].gcp_projects.api_url":                {"description": "Resource Manager's URL, https://cloudresourcemanager.googleapis.com unless set."},
		"[].gcp_projects.refresh_interval":       {"not": refreshLeast, "description": "How often the projects are listed, at least 1s. Defaults to 5m."},
		"[].gcp_projects.timeout":                {"description": "How long a listing, every page of it, may take, no longer than refresh_interval. Defaults to 10s, or refresh_interval when that is shorter."},
		"[].gcp_shards":                          {"required": []string{"targets", "shards"}, "description": "The shards of projects, folders or organizations, each a target of its own, <target>/shards/<number>of<shards>, for a gcpmonitoring collector: together they read what the whole target would. See docs/GCPMONITORING.md#shards."},
		"[].gcp_shards.targets":                  {"minItems": 1, "maxItems": discovery.MaxGCPParents, "uniqueItems": true, "description": "What is split, each projects/<id>, such as a scoping project, folders/<number> or organizations/<number>."},
		"[].gcp_shards.targets[]":                {"pattern": discovery.GCPShardTarget.String()},
		"[].gcp_shards.shards":                   {"minimum": 1, "maximum": fetch.MaxShards, "description": "How many shards each target is split into."},
		"[].kafka_shards":                        {"required": []string{"targets", "shards"}, "description": "The shards of Kafka clusters, each a target of its own, <broker>/shards/<number>of<shards>, for a kafka collector: together they report what the whole cluster would. See docs/KAFKA.md#shards."},
		"[].kafka_shards.targets":                {"minItems": 1, "maxItems": discovery.MaxKafkaClusters, "uniqueItems": true, "description": "A broker of each cluster that is split: host, host:port or tls://host:port, port 9092 when it names none."},
		"[].kafka_shards.targets[]":              {"pattern": discovery.KafkaShardTarget.String()},
		"[].kafka_shards.shards":                 {"minimum": 1, "maximum": fetch.MaxShards, "description": "How many shards each cluster is split into."},
		"[].bacnet_who_is":                       {"required": []string{"broadcast"}, "description": "BACnet devices, found with a Who-Is broadcast: each device whose I-Am comes back a target, bacnet://<address>:<port>, and /<network>:<mac> for one behind a router, for a bacnet collector. See docs/BACNET.md#discovering-the-devices."},
		"[].bacnet_who_is.broadcast":             {"description": "Where the Who-Is is sent: the network's broadcast address, such as 192.168.10.255, port 47808 when it names none."},
		"[].bacnet_who_is.listen":                {"description": "The address the I-Am come to, 0.0.0.0:47808 unless set: many devices answer to BACnet's port."},
		"[].bacnet_who_is.global":                {"description": "Ask the devices of every network, through the BACnet routers, as well as the local ones."},
		"[].bacnet_who_is.wait":                  {"description": "How long the I-Am are taken, shorter than timeout. Defaults to 3s."},
		"[].bacnet_who_is.refresh_interval":      {"not": refreshLeast, "description": "How often the Who-Is is sent, at least 1s. Defaults to 10m."},
		"[].bacnet_who_is.timeout":               {"description": "How long one ask may take, no longer than refresh_interval. Defaults to 10s, or refresh_interval when that is shorter."},
		"[].opcua_find_servers":                  {"required": []string{"url"}, "description": "OPC UA servers, as a discovery server knows them with FindServers: each opc.tcp discovery URL of a server a target for an opcua collector. See docs/OPCUA.md#discovering-the-servers."},
		"[].opcua_find_servers.url":              {"pattern": "^opc\\.tcp://", "description": "The discovery server's endpoint, opc.tcp://host:port, such as a local discovery server's at port 4840."},
		"[].opcua_find_servers.refresh_interval": {"not": refreshLeast, "description": "How often the servers are asked, at least 1s. Defaults to 5m."},
		"[].opcua_find_servers.timeout":          {"description": "How long one ask may take, no longer than refresh_interval. Defaults to 10s, or refresh_interval when that is shorter."},
		"[].solarman_scan":                       {"required": []string{"broadcast"}, "description": "Inverters' Solarman data loggers, found with the loggers' own broadcast: each logger that answers a target, solarmanv5://<address>:8899/<serial>, for a solarmanv5 collector. See docs/SOLARMANV5.md#discovering-the-loggers."},
		"[].solarman_scan.broadcast":             {"description": "Where the broadcast is sent: the network's broadcast address, such as 192.168.1.255, port 48899 when it names none."},
		"[].solarman_scan.wait":                  {"description": "How long the answers are taken, shorter than timeout. Defaults to 3s."},
		"[].solarman_scan.refresh_interval":      {"not": refreshLeast, "description": "How often the broadcast is sent, at least 1s. Defaults to 10m."},
		"[].solarman_scan.timeout":               {"description": "How long one ask may take, no longer than refresh_interval. Defaults to 10s, or refresh_interval when that is shorter."},
	}
	maps.Copy(rules, DNSSDSchemaRules("[]."))
	return rules
}

// discoveredTargetsSchema describes discovered_targets as the exporter
// reads it, from target, the schema of a static target: each entry has the
// target's keys but target, whose value discovery finds, and its own,
// name, discovery, target_template and shard_key.
func discoveredTargetsSchema(target map[string]any) map[string]any {
	entry := maps.Clone(target)
	properties := maps.Clone(target["properties"].(map[string]any))
	entry["properties"] = properties
	delete(properties, "target")
	properties["name"] = map[string]any{
		"type":        "string",
		"pattern":     targetNameRE.String(),
		"description": "The entry's name, which each target it makes is named after: <name>_<address>, the address escaped (10.0.0.5:9100 is 10_0_0_5_3A9100) or, when it holds other characters or is long, cut and followed by _X and 16 hex digits of its SHA-256. Required, unique among the entries, and not another entry's name followed by _.",
	}
	reserved := model.SortedKeys(discovery.ReservedTargetLabels)
	labelName := `^[a-zA-Z_][a-zA-Z0-9_]*$`
	rules := map[string]map[string]any{
		"":        {"minItems": 1, "description": "The sources the exporter asks itself, of every kind the target allocator asks. See docs/STATIC-TARGETS.md#discovering-targets."},
		"[].name": {"pattern": optionalPattern(discoverySourceName.String()), "description": "Unique in its list, in the self-metrics and logs. Letters, digits, _, . and -, not starting with . or -. Defaults to the source's kind and its place, such as dns_sd_0."},
		"[].labels": {
			"propertyNames": map[string]any{"pattern": labelName, "not": map[string]any{"anyOf": []any{map[string]any{"pattern": "^__"}, map[string]any{"enum": reserved}}}},
			"description":   "Labels set from the source's own, each target's label of the key taking the value of the label the value names, such as service: __meta_dns_name. Not job, instance or static_target, nor a name starting with __.",
		},
		"[].labels.*":    {"pattern": labelName},
		"[].max_targets": {"minimum": 0, "description": "How many targets one answer may hold; one with more is a failure. 0 or left out takes 10000."},
	}
	maps.Copy(rules, DiscoverySourceSchemaRules())
	properties["discovery"] = schemaFor(reflect.TypeFor[[]model.DiscoverySource](), "", rules)
	properties["target_template"] = map[string]any{
		"type":        "string",
		"pattern":     optionalPattern(`\{\{address\}\}`),
		"description": "Makes a target of each discovered address, " + discovery.AddressPlaceholder + " standing for it, such as http://" + discovery.AddressPlaceholder + "/metrics; without one the address is the target.",
	}
	properties["shard_key"] = map[string]any{
		"type":        "string",
		"enum":        optionalEnum([]string{"address"}),
		"description": "The target allocator's: address allocates each target by its address. The exporter scrapes every target, and reads it for the file to be the allocator's too.",
	}
	entry["required"] = []string{"name", "collector", "discovery"}
	entry["description"] = "A static target written for every target its discovery finds, checked at load with the address 192.0.2.1:9100 in place of a discovered one, projects/sample-project when its sources are all gcp_projects, or solarmanv5://192.0.2.1:8899/1 when they are all solarman_scan."
	return map[string]any{
		"type":        "array",
		"minItems":    1,
		"items":       entry,
		"description": "Static targets written once for every target that their discovery sources find, beside or in place of targets. The exporter asks the sources itself, and puts the targets in force as they change. See docs/STATIC-TARGETS.md#discovering-targets.",
	}
}
