package config

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// fieldSchemas are the schemas of the keys of the struct type t, by the
// names its fields' yaml tags give them, for the block at path.
func fieldSchemas(t reflect.Type, path string, rules map[string]map[string]any) map[string]any {
	schemas := map[string]any{}
	for field := range t.Fields() {
		key, options, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if inline := field.Type; key == "" && options == "inline" && inline.Kind() == reflect.Struct {
			// An inline struct's keys are the struct's own.
			maps.Copy(schemas, fieldSchemas(inline, path, rules))
			continue
		}
		if key == "" || key == "-" || !field.IsExported() {
			continue
		}
		schemas[key] = schemaFor(field.Type, joinSchemaPath(path, key), rules)
	}
	return schemas
}

// schemaFor describes t, found at path, with rules adding what the type
// cannot say (configSchemaRules, staticTargetsSchemaRules).
func schemaFor(t reflect.Type, path string, rules map[string]map[string]any) map[string]any {
	var schema map[string]any
	switch t {
	case durationType:
		schema = durationSchema()
	case byteSizeType:
		schema = map[string]any{"type": []string{"integer", "string"}, "minimum": 0, "pattern": model.ByteSizePattern, "description": "A size: a whole number of bytes, or a number with a unit such as 512KiB, 10MB or 1.5GiB. Under 2^63 bytes, which the exporter checks when the configuration loads."}
	case metricTypeType:
		schema = map[string]any{"type": "string", "enum": optionalEnum(model.MetricTypes)}
	default:
		switch t.Kind() {
		case reflect.Pointer:
			return schemaFor(t.Elem(), path, rules)
		case reflect.Struct:
			properties := fieldSchemas(t, path, rules)
			if t == requestConfigType {
				ownRequestKeys(properties, path, rules)
			}
			schema = map[string]any{"type": "object", "additionalProperties": false, "properties": properties}
			if t == tlsConfigType && !slices.Contains(unpairedTLSPaths, path) {
				schema["allOf"] = clientCertificatePair()["allOf"]
			}
		case reflect.Slice:
			schema = map[string]any{"type": "array", "items": schemaFor(t.Elem(), path+"[]", rules)}
		case reflect.Map:
			schema = map[string]any{"type": "object", "additionalProperties": schemaFor(t.Elem(), path+".*", rules)}
		case reflect.Bool:
			schema = map[string]any{"type": "boolean"}
		case reflect.Int, reflect.Int64:
			schema = map[string]any{"type": "integer", "minimum": 0}
		case reflect.Float64:
			schema = map[string]any{"type": "number"}
		case reflect.String:
			// YAML reads an unquoted 1 or true as a number or a boolean, and the
			// exporter takes it as the string it spells, so a plain string
			// accepts them too. A key with allowed values or a pattern is
			// string-only, and the load refuses a number or a boolean there
			// as the schema does (schemaKinds, yamlvalues.go).
			schema = map[string]any{"type": []string{"string", "number", "boolean"}}
		}
	}
	if rule, ok := rules[path]; ok {
		// A rule's nil takes away what the type said: the least of a whole
		// number that a rule of the block around it sets instead.
		for key, value := range rule {
			if value == nil {
				delete(schema, key)
				continue
			}
			schema[key] = value
		}
		if _, restricted := rule["enum"]; restricted {
			schema["type"] = "string"
		}
		// A duration keeps its own types under another pattern: the number
		// 0 is one whatever the text may be.
		if _, restricted := rule["pattern"]; restricted && t != durationType {
			schema["type"] = "string"
		}
	}
	if schema["description"] == nil {
		if description := schemaKeyDescription(path); description != "" {
			schema["description"] = description
		}
	}
	return schema
}

// leastOutputRule is the rule of limits.max_output_bytes. Besides the rule
// for every size, the value is 0 (the default) or at least the answer of a
// Python script that emits no metric (transform.MinPythonOutputBytes), as in
// the exporter (leastSizeRule).
func leastOutputRule() map[string]any {
	return leastSizeRule(int64(transform.MinPythonOutputBytes), "The most bytes one answer of the collector's Python worker may be, a script's metrics or a pre-script's data. A size: a whole number of bytes, or a number with a unit such as 512KiB, 10MB or 1.5GiB, under 2^63 bytes. At least "+strconv.Itoa(transform.MinPythonOutputBytes)+" bytes, the answer of a script that emits no metric; 0, like the key left out, is the default, 1MiB. The range is checked by the exporter when the configuration loads.")
}

// enabledSwitchRule is the rule of a block that does nothing until its
// enabled key turns it on: every other key it takes requires enabled beside
// it, as the exporter does when it reads the block
// (model.decodeSwitchedBlock), so an editor flags credentials or an endpoint
// that nothing would use.
func enabledSwitchRule(t reflect.Type, description string) map[string]any {
	dependent := map[string]any{}
	for field := range t.Fields() {
		key, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if key != "" && key != "-" && key != "enabled" {
			dependent[key] = []string{"enabled"}
		}
	}
	return map[string]any{"dependentRequired": dependent, "description": description}
}

func joinSchemaPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// configSchemaRules adds, by path, what the struct cannot say. A path is the
// chain of keys, with [] for a list item and .* for any map value.
func configSchemaRules() map[string]map[string]any {
	rules := withDefaultsRules(collectorSchemaRules())
	// The keys of an entry of secret_stores that are of a type of store
	// are described by that type (fetch.SecretStoreType.KeyRules).
	for key, rule := range fetch.SecretStoreKeyRules() {
		rules["secret_stores[]."+key] = rule
	}
	return rules
}

// withDefaultsRules adds to rules those of a defaults block, the same, key
// for key, as those of the collector keys it sets (model.DefaultsKeys), so
// an editor holds a value of defaults to what it holds the collector's to.
func withDefaultsRules(rules map[string]map[string]any) map[string]map[string]any {
	for path, rule := range rules {
		key, ok := strings.CutPrefix(path, "collectors[].")
		if !ok {
			continue
		}
		for _, block := range model.DefaultsKeys {
			if key == block || strings.HasPrefix(key, block+".") || strings.HasPrefix(key, block+"[]") {
				rules["defaults."+key] = rule
			}
		}
	}
	rules["defaults"] = map[string]any{"description": "What every collector of this file takes for a key of these it does not set itself, key by key: one that sets limits.max_metrics keeps the other limits written here. A list is replaced whole. A request key applies to the collectors whose request type takes it. Collectors of other files do not take it. See docs/CONFIGURATION-FILES.md#defaults-for-the-collectors-of-a-file."}
	// Defaults that turn the backoff off would give every collector the same
	// as leaving failure_backoff out; a collector turns it off itself. The
	// schema leaves the value to the exporter, because for a boolean it checks
	// only the key's kind.
	rules["defaults.failure_backoff.enabled"] = map[string]any{"description": "Only true, which leaving it out says too: false, which would give every collector what leaving failure_backoff out of defaults gives, is refused by the exporter when the configuration loads. A collector writes failure_backoff: {enabled: false} to turn off the backoff these defaults give it."}
	rules["defaults.request"] = map[string]any{"description": "The request keys every collector of this file takes when it does not set them and its request type takes them."}
	return rules
}

// collectorSchemaRules are configSchemaRules but for those of a defaults
// block.
func collectorSchemaRules() map[string]map[string]any {
	rules := configRootSchemaRules()
	maps.Copy(rules, collectorKeySchemaRules())
	maps.Copy(rules, otlpWebAndConnectionSchemaRules())
	return withLoginRules("collectors[].request", "http and graphite: log in before the request and send the token the login gives, in Authorization as a bearer token unless header says otherwise. type json posts a JSON object of fields and field_files to url and reads the token from the answer; type oauth2 asks the token endpoint url with the OAuth 2.0 client credentials grant. No probe parameter sets or changes it. See docs/AUTHENTICATION.md#logging-in-to-a-target.", rules)
}

// configRootSchemaRules are the rules of the configuration's own keys,
// its collector files, secret stores and rate limits.
func configRootSchemaRules() map[string]map[string]any {
	return map[string]map[string]any{
		"": {
			"anyOf": []any{
				map[string]any{"required": []string{"collectors"}, "properties": map[string]any{"collectors": map[string]any{"minItems": 1}}},
				map[string]any{"required": []string{"collector_files"}, "properties": map[string]any{"collector_files": map[string]any{"minItems": 1}}},
			},
			"allOf":       collectorTLSPairRule(),
			"description": "The exporter configuration. See docs/CONFIGURATION.md. Collectors are defined under collectors, in the files collector_files lists, or both.",
		},
		"collectors":                                   {"description": "The collectors. A probe names one with its collector parameter. A name must be unique across this list and every collector file."},
		"collector_files":                              {"description": "Further files of collectors, as paths or glob patterns such as collectors.d/*.yaml, relative to this file. A collector file holds a collectors list and their defaults, and nothing else. See docs/CONFIGURATION-FILES.md#collector-files."},
		"collector_files[]":                            {"type": "string", "minLength": 1},
		"secret_stores":                                {"description": "Secret stores a credential is read from in place of a file, where a secret may not be written to disk. A key that names a credential file, such as password_file or bearer_token_file, takes a reference to one: secret://<name>/<path>#<field>. What a store answered is kept in memory for cache_ttl. See docs/AUTHENTICATION.md#secret-stores."},
		"secret_stores[]":                              {"required": []string{"name", "type"}},
		"secret_stores[].name":                         {"pattern": `^[a-zA-Z0-9][a-zA-Z0-9_-]*$`, "description": "Required. Unique name of the store, which a reference names it by and its self-metrics are labelled with: letters, digits, hyphens and underscores."},
		"secret_stores[].type":                         {"enum": fetch.SecretStoreTypeNames(), "description": "Required. The kind of store: vault, HashiCorp Vault; gcp, Google Cloud Secret Manager; aws, AWS Secrets Manager, in the builds that have the s3file request type. Each takes the keys described with its name."},
		"secret_stores[].cache_ttl":                    {"description": "How long a secret read is used before the store is asked again; 5m when left out, 0s to ask at every read."},
		"secret_stores[].max_stale":                    {"description": "How long past cache_ttl a secret read before is still used while the store cannot be asked; 1h when left out, 0s for never."},
		"secret_stores[].timeout":                      {"description": "The most one request to the store takes, at most 1m; 5s when left out."},
		"denied_targets":                               {"description": "Hosts, globs, IP addresses and CIDR networks no collector may reach, such as the private networks and loopback for an exporter whose /probe others can call: added to the request.denied_targets of every collector whose target is a host, and of one run on the Collectors page, so a collector cannot drop them and its allowed_targets cannot lift them; an s3file collector's lists, which name buckets, are left alone. A target the exporter cannot look up behind a proxy is then refused. Written in ASCII, as a collector's are. See docs/REQUESTS-CONNECTIONS.md#restricting-targets."},
		"rate_limits":                                  {"description": "Rate limits per host, shared by every collector: every http and graphite request to one of an entry's hosts, each attempt, page, followed redirect and login request counted, from any collector, probe or static target, takes a turn under the entry's rate_limit, as well as under its collector's own request.rate_limit. The first entry whose hosts match applies. Other request types are not limited. See docs/REQUESTS-PAGINATION.md#rate-limits-per-host."},
		"rate_limits[]":                                {"required": []string{"name", "hosts", "rate_limit"}},
		"rate_limits[].name":                           {"pattern": `^[a-zA-Z_][a-zA-Z0-9_]*$`, "description": "Unique name of the entry, the rule label of its self-metrics http_exporter_host_rate_limit_waits_total and http_exporter_host_rate_limit_refused_total."},
		"rate_limits[].hosts":                          {"minItems": 1, "description": "The hosts the entry limits, all ports and schemes of each together: host names, in any case, IP addresses, and *.example.com wildcards, which match every subdomain of example.com but not example.com itself. No scheme, port or path. A host may be listed in one entry only."},
		"rate_limits[].hosts[]":                        {"minLength": 1},
		"rate_limits[].rate_limit":                     {"required": []string{"requests_per_second"}, "description": "The most requests a second sent to the entry's hosts together, written as request.rate_limit is. A request waits within its deadline for its turn, and one whose turn would come at or past its deadline fails at once."},
		"rate_limits[].rate_limit.requests_per_second": {"exclusiveMinimum": 0, "description": "Required. The requests a second on average, greater than 0, such as 5, or 0.5 for one every 2 seconds."},
		"rate_limits[].share":                          {"enum": optionalEnum([]string{"instance", "cluster"}), "description": "cluster makes the rate the whole cluster's: an exporter in allocator mode takes its share of it, its capacity over the total of the instances the Target Allocator places targets on, and a new share when one joins or leaves; outside allocator mode, the whole rate. instance, the default, is each instance's own. See docs/REQUESTS-PAGINATION.md#rate-limits-per-host."},
		"rate_limits[].rate_limit.burst":               {"minimum": 1, "description": "How many requests may be sent at once after a pause, before the rest wait their turn. 1 when left out."},
	}
}

// collectorKeySchemaRules are the rules of a collector's keys, its decoder,
// transform and metrics rules among them.
func collectorKeySchemaRules() map[string]map[string]any {
	errorPolicy := map[string]any{"enum": optionalEnum(model.ErrorPolicies), "description": "fail stops the probe, log carries on and logs why, ignore carries on quietly. Defaults to fail."}
	rules := map[string]map[string]any{
		// What a collector must have, and each of its rules a name.
		"collectors[]":                                   collectorSchemaRule(),
		"collectors[].name":                              {"pattern": `^[a-zA-Z_][a-zA-Z0-9_]*$`, "description": "Unique name, used as the collector parameter of /probe."},
		"collectors[].metrics_prefix":                    {"pattern": optionalPattern(transform.MetricsPrefixRE.String()), "description": "Joined with _ to the front of every metric the collector exports, such as grafana for grafana_statuspage_status. Letters and digits, in parts joined by single underscores."},
		"collectors[].cache":                             {"description": "The collector's response cache. See docs/RUNNING.md#response-caching."},
		"collectors[].cache.ttl":                         {"description": "Answer a repeat of the same probe from memory for this long. Omit or 0s to always go to the target."},
		"collectors[].cache.stale_if_error":              {"description": "After ttl, keep a result this much longer to answer a probe whose trip to the target fails, marked by http_exporter_result_stale 1. Omit or 0s to answer the failure."},
		"collectors[].cache.revalidate":                  {"description": "http and graphite: once a cached result has expired, ask the target with If-None-Match and If-Modified-Since whether its response, kept with it when it had an ETag or Last-Modified, is still current; a 304 Not Modified reuses the kept body, which the transforms read again. Defaults to true. See docs/RUNNING.md#revalidating-expired-responses."},
		"collectors[].max_concurrent_probes":             {"description": "How many trips to its targets the collector makes at once; a probe over the limit is answered 503 at once, a static target waits. Omit or 0 for the default, 32, or for the scrapes of static targets the file's concurrency when that is more."},
		"collectors[].coalesce":                          {"description": "Share one request to the target among identical probes that arrive while it is in flight. Defaults to true."},
		"collectors[].answer":                            {"enum": optionalEnum(model.ChainAnswers), "description": "http, with request.then: what the trip's response is. last, the default: the last step's answer, read by any decoder. all: one JSON document of every answer, keyed by step name, first for the collector's own request, each {status, body}, or for a fan-out a list of {each, status, body} or {each, error}; the decoder is json. See docs/REQUESTS-PAGINATION.md#chained-requests."},
		"collectors[].report_failures":                   {"description": "Answer a failed probe 200 with series saying so instead of 502: http_exporter_probe_success 0, http_exporter_probe_elapsed_seconds and http_exporter_probe_failed_stage{stage} 1, and a successful one with its series, http_exporter_probe_success 1 and http_exporter_probe_elapsed_seconds. The collector's rules may not produce those names. Static targets are not changed by it. Defaults to false. See docs/FAILURES.md#reporting-failed-probes-as-metrics."},
		"collectors[].lint":                              {"description": "The metric lint: advice --dry-run and the debug report give about the series the collector makes, which never fails anything. See docs/DEBUGGING.md#metric-lint."},
		"collectors[].lint.ignore":                       {"description": "The ids of the lint rules whose advice is not given for this collector."},
		"collectors[].lint.ignore[]":                     {"enum": model.LintRules},
		"collectors[].failure_backoff":                   {"description": "Stop contacting a target that keeps failing: after `after` consecutive failed scrapes its probes and static target scrapes fail at once, as a failed fetch, for `initial`, the wait doubling with each further failure up to `max`. Left out, or with enabled false, every scrape contacts the target. See docs/FAILURES.md#backing-off-from-failing-targets."},
		"collectors[].failure_backoff.enabled":           {"description": "false turns the backoff off, the one the file's defaults give the collector included: every scrape contacts the target, as without the block. Defaults to true. The other keys written beside false are checked all the same."},
		"collectors[].failure_backoff.after":             {"minimum": 1, "description": "How many consecutive failed scrapes of a target start the backoff. At least 1; defaults to 3."},
		"collectors[].failure_backoff.initial":           {"not": positiveDuration(), "description": "The first wait, after the scrape that starts the backoff. A positive duration; defaults to 30s."},
		"collectors[].failure_backoff.max":               {"not": positiveDuration(), "description": "The longest wait, which doubling stops at. A positive duration, not shorter than initial, which the exporter checks when the configuration loads; defaults to 10m, or initial when that is longer."},
		"collectors[].failure_backoff.min_budget":        {"not": positiveDuration(), "description": "The least budget a scrape that timed out must have had for its timeout to count as a failure. A probe's budget comes from its caller's scrape timeout, so one asking for less time than the target needs cannot back the target off for everyone; other failures count whatever the budget. A positive duration; defaults to 1s."},
		"collectors[].error_handling.on_fetch_error":     errorPolicy,
		"collectors[].error_handling.on_decode_error":    errorPolicy,
		"collectors[].error_handling.on_transform_error": errorPolicy,
		"collectors[].metrics":                           {"description": "The metric rules. No two of them may be the same rule, alike in name, expression, items, labels, value_map and time_format: each would make every series the other makes, and every scrape would fail on a duplicate series. Nor, under a prometheus transform, may the expression of one rule match the name another rule passes on the metric of, where the two give its series one name and the same labels: each would make every series of that metric. A rule with an expression whose type is histogram or summary and whose error_mode is not fail is about the metrics of that type alone, and may match such a name unless the rule of the name sets that type too. The exporter checks both when the configuration loads. A python collector's rules make no series and are not held to it."},
		"collectors[].metrics[].name":                    {"type": "string", "not": onlyBlanks(), "description": "The metric name, before metrics_prefix: letters, digits, _ and :, not starting with a digit. Under the collector's name_escaping underscores or values it may be any name, such as http.server.duration, and is exported escaped; under its metric_name_validation_scheme utf8 any name too, written as each scraper asks. Text: a name YAML reads as a number or a boolean, such as 404 or true, is written in quotes."},
		"collectors[].metrics[].labels_from":             {"description": "jq and yq: an expression that gives an object, such as .metadata.labels, read of each item of a rule with items and of the whole document otherwise; each key becomes a label of the item's series, or of every series of the rule, with the key's value as its value. A key whose value is null or empty leaves no label, and a label of the rule's labels with a key's name replaces it. The names are held to name_escaping as every label name is."},
		"collectors[].metrics[].items":                   {"description": "jq, yq and css only: selects the things the metric is about, such as table rows. The expression and labels are then evaluated once per item: for jq and yq with the item as . and the whole document as $root, for css as selectors within the item."},
		"collectors[].metrics[].expression":              {"description": "Where the value comes from, in the transform's language: jq, a regex, a CSS selector, an XPath expression, a CSV column or a source metric pattern."},
		"collectors[].metrics[].error_mode": {
			"enum":        optionalEnum(model.ErrorModes),
			"description": "What happens when this metric cannot be extracted. Defaults to log. Not for the python transform, whose script fails the scrape itself, with fail(...).",
		},
		"collectors[].metrics[].required":      {"description": "When false, a missing value is skipped without an error. Defaults to true. Not for the python transform, whose rules read no value."},
		"collectors[].metrics[].labels[].name": {"type": "string", "minLength": 1, "not": onlyBlanks(), "description": "The label's name: letters, digits and _, not starting with a digit. Under the collector's name_escaping underscores or values it may be any name, such as service.name, and is exported escaped; under its metric_name_validation_scheme utf8 any name too, written as each scraper asks. A name transform.rename_labels renames or transform.remove_labels removes is not exported, and may be any name. Text: a name YAML reads as a number or a boolean is written in quotes."},
		// A name, and one of value and expression.
		"collectors[].metrics[].labels[]":                     labelSchemaRule(),
		"collectors[].metrics[].labels[].value":               {"description": "A static label value, exported as written. May contain {{param_name}} placeholders, filled from the probe's parameters; see docs/REQUESTS-PATH-PARAMETERS.md#in-label-values."},
		"collectors[].metrics[].labels[].expression":          {"not": onlyBlanks(), "description": "Reads the label from the response, in the transform's language, like the metric's expression. Not blanks alone: a constant is a value."},
		"collectors[].metrics[].labels[].truncate":            {"description": "Cut a value longer than limits.max_label_value_length to fit, ending in …, instead of failing the scrape."},
		"collectors[].metrics[].labels[].required":            {"description": "expression labels only: a series the expression gives no value, or an empty one, fails the metric under its error_mode instead of being exported without the label. Defaults to false."},
		"collectors[].request.rate_limit":                     {"required": []string{"requests_per_second"}, "description": "http and graphite: the most requests a second the collector sends to one origin (scheme, host and port) of its targets, every attempt, page, followed redirect and login request counted where it is sent. A request waits within its deadline for its turn, and one whose turn would come at or past its deadline fails at once. Each collector has its own limit for an origin. No probe parameter sets or changes it. See docs/REQUESTS-PAGINATION.md#rate-limiting."},
		"collectors[].request.rate_limit.requests_per_second": {"exclusiveMinimum": 0, "description": "Required. The requests a second on average, greater than 0, such as 5, or 0.5 for one every 2 seconds."},
		"collectors[].request.rate_limit.burst":               {"minimum": 1, "description": "How many requests may be sent at once after a pause, before the rest wait their turn. 1 when left out."},
		"collectors[].request.proxy_url":                      {"pattern": fetch.ProxyURLPattern, "description": "http and graphite: the proxy every request of the collector goes through, its login's, redirects' and pages' included, in place of the one HTTP_PROXY, HTTPS_PROXY and NO_PROXY name: http://host:port, https://host:port, over TLS to the proxy, or socks5://host:port, without credentials, which go in proxy_basic_auth. direct reaches the targets without a proxy. Left out, the environment's proxy applies. allowed_targets and denied_targets apply to the target, not to the proxy. No probe parameter or static target sets it. See docs/REQUESTS-CONNECTIONS.md#a-collectors-own-proxy."},
		"collectors[].request.proxy_basic_auth":               {"required": []string{"username_file", "password_file"}, "description": "http and graphite, with proxy_url: the files the username and the password sent to the proxy are read from, at every request, such as a mounted Secret."},
		"collectors[].request.proxy_resolve":                  {"enum": optionalEnum(fetch.ProxyResolves), "description": "http, graphite, jmx, gcpmonitoring and grpc: who looks a target's name up when a request goes through a proxy, the collector's proxy_url or the environment's. exporter, the default: the exporter looks it up, holds every address to allowed_targets, denied_targets and the cloud metadata addresses, and asks the proxy for the address it checked, the TLS handshake still naming the host; a name it cannot look up is not sent. proxy: the proxy is asked for the name and looks it up itself, for a proxy that allows targets by name alone or a network whose names only the proxy can look up; the name is still checked, and the addresses when the exporter can look them up. See docs/REQUESTS-CONNECTIONS.md#who-looks-the-name-up."},
		"collectors[].request.accept_status":                  acceptStatusSchema("The HTTP statuses whose answers are decoded, such as [200, 503] or [\"2xx\", 503], or [any] alone for every status from 100 to 599; every 2xx when left out. Any other status fails the scrape in the http_status stage. An accepted status is not retried. http and graphite."),
		"collectors[].request.allowed_targets":                {"description": "Hosts, globs such as *.example.com, IP addresses and CIDR networks the collector's requests may reach: a target is allowed when its host matches by name, or every address it resolves to is in an allowed network. Checked before the request, on every redirect and on every connection. Written in ASCII, as a target's host is: an internationalised name is listed, and requested, in its xn-- form. http, graphite, grpc, sshfile, sql, tlscert, redis, tcp and ldap; dns matches its names by name alone, and a PTR target by address; for s3file, whose target is a bucket, the buckets it may read, by name or glob, and no address."},
		"collectors[].request.denied_targets":                 {"description": "Hosts, globs, IP addresses and CIDR networks the collector's requests may not reach: a target matching by name, or resolving to any address in a denied network, is refused with 403. Wins over allowed_targets. Written in ASCII, as allowed_targets is."},
		"collectors[].metrics[].labels[].value_map":           {"propertyNames": valueMapKeys(), "description": "Turns the value the label's expression gives into another, such as {\"1\": running}; \"*\" maps any value it does not list, and a value mapped to \"\" leaves the label off. Without a match and without \"*\", the value is kept."},
		"collectors[].metrics[].value_map":                    {"propertyNames": valueMapKeys(), "description": "Turns the text the expression gives into the value, such as {up: 1, down: 0}; \"*\" maps any value it does not list, numbers included. Without a match and without \"*\", the value is read as a number. Not for the prometheus and python transforms."},
		"collectors[].metrics[].scale":                        {"not": map[string]any{"const": 0}, "description": "Multiplies the value, mapped or read as a number, such as 0.001 for milliseconds to seconds. Finite and not 0. Not for the python transform; for prometheus, plain samples only."},
		"collectors[].metrics[].time_format":                  {"description": "Reads the text the expression gives as a time; the value is that time in Unix seconds. rfc3339, rfc1123, or a layout: the reference time Mon Jan 2 15:04:05 MST 2006 written as the text writes its times, such as \"2006-01-02 15:04:05\", with a year, a month and a day. scale applies after. Not with value_map, and not for the prometheus and python transforms."},
		"collectors[].metrics[].time_zone":                    {"type": "string", "description": "With time_format: the zone a text that names none of its own is read in, as an IANA name such as Europe/Sofia. Defaults to UTC."},
		"collectors[].metrics[]":                              metricRuleSchemaRule(),
		"collectors[].derived":                                {"description": "Series computed from the collector's own series once its transform made them, in order, so an entry may read an earlier one: a sum, a difference or a ratio, such as a hit ratio of hits and misses. See docs/METRICS.md#derived-series."},
		"collectors[].derived[]":                              derivedSchemaRule(),
		"collectors[].derived[].name":                         {"type": "string", "not": onlyBlanks(), "description": "The derived metric's name, before metrics_prefix, which no rule of the collector and no other entry has. Letters, digits, _ and :, not starting with a digit, unless the collector's name_escaping is underscores or values or its metric_name_validation_scheme utf8."},
		"collectors[].derived[].type":                         {"enum": optionalEnum(model.DerivedMetricTypes), "description": "gauge, the default, counter or untyped, for series of one number each. A sum with by of a histogram is a histogram, whether type is left out or says so."},
		"collectors[].derived[].description":                  {"description": "The help text of the derived metric."},
		"collectors[].derived[].sum":                          {"minItems": 1, "description": "Adds up the series of the families listed, two or more, matched by their label sets; with by, the series of the one family listed. Each a rule's name, as written, or an earlier entry's; of a histogram or a summary x, x_sum or x_count."},
		"collectors[].derived[].sum[]":                        derivedOperandRule(),
		"collectors[].derived[].difference":                   {"minItems": 2, "maxItems": 2, "description": "[a, b]: a - b, of the series of a and b matched by their label sets. Each a rule's name, as written, or an earlier entry's; of a histogram or a summary x, x_sum or x_count."},
		"collectors[].derived[].difference[]":                 derivedOperandRule(),
		"collectors[].derived[].ratio":                        {"minItems": 2, "maxItems": 2, "description": "[a, b]: a / b, of the series of a and b matched by their label sets. A ratio over 0 makes no series. Each a rule's name, as written, or an earlier entry's; of a histogram or a summary x, x_sum or x_count."},
		"collectors[].derived[].ratio[]":                      derivedOperandRule(),
		"collectors[].derived[].by":                           {"uniqueItems": true, "description": "With a sum of one family: adds up its series into one for each set of values of these labels, as the rules name them, the others dropped; [] makes one series of them all. A histogram is added up into one histogram for each, bucket by bucket."},
		"collectors[].derived[].by[]":                         {"type": "string", "minLength": 1, "not": onlyBlanks()},
		"collectors[].derived[].hidden":                       {"description": "Computes the entry for later entries to read, without exporting it. Defaults to false."},
		"collectors[].metrics[].histogram": {
			"required":    []string{"buckets"},
			"description": "With type: histogram: counts the values the rule reads — every value its expression gives, or one per item, node, element, match or row — in a histogram, one for each set of label values, instead of making each a series. The values of this response alone: the histogram is made anew on every scrape. Not for the prometheus and python transforms.",
		},
		"collectors[].metrics[].histogram.buckets": {
			"minItems":    1,
			"maxItems":    model.MaxHistogramBuckets,
			"description": "The upper bounds of the histogram's buckets, finite numbers in increasing order, each once, at most " + strconv.Itoa(model.MaxHistogramBuckets) + "; a value is counted in every bucket whose bound it is at most. The bucket +Inf is added. scale applies to each value before it is counted. The order and that each bound is finite are checked by the exporter when the configuration loads.",
		},
		"collectors[].limits.max_script_memory":         leastSizeRule(minScriptMemory, "The most memory, as address space, each of the collector's Python workers may use, the interpreter and its libraries included, such as 256MiB. A script that needs more fails with a MemoryError. A size: a whole number of bytes, or a number with a unit such as 512KiB, 10MB or 1.5GiB, under 2^63 bytes. At least 32MiB; 0, the default, leaves it unbounded. Enforced on Linux."),
		"collectors[].limits.max_expression_memory":     leastSizeRule(minExpressionMemory, "jq and yq: the most the exporter's memory may grow by while the collector's transform runs, or a jq expression of its pagination or its login, such as 64MiB. One that takes it past that is stopped and its scrape fails as a limit exceeded. The memory is the whole exporter's, so scrapes running beside it count. A size: a whole number of bytes, or a number with a unit such as 512KiB, 10MB or 1.5GiB, under 2^63 bytes. At least 1MiB; 0, or left out, is the default, 256MiB."),
		"collectors[].limits.max_output_bytes":          leastOutputRule(),
		"collectors[].limits.script_timeout":            {"not": schemarule.LeastDuration(MinScriptTimeout, true), "description": "How long a Python script may run. Starting the interpreter is not counted. At least 1ms; defaults to 100ms."},
		"collectors[].limits.max_response_bytes":        leastResponseRule("The most bytes of an answer the collector reads, decompressed; 10MiB by default. Of a request type that makes several requests or reads several files, its page says what one limit covers."),
		"collectors[].transform.namespaces":             {"propertyNames": map[string]any{"pattern": `^[^\s:0-9.-][^\s:]*$`}, "description": "xpath: the prefixes of the collector's expressions, each with its namespace URI, such as {a: \"http://www.w3.org/2005/Atom\"}. A prefix is not empty: a document's default namespace gets one too. A prefix with the URI \"\" matches the names in no namespace."},
		"collectors[].request.headers":                  {"propertyNames": headerNames(), "description": "http and graphite: headers sent to the target. A name is an HTTP token, letters, digits and !#$%&'*+-.^_`|~, set once whatever its case, and not Accept-Encoding, which the exporter sets itself. Values may contain {{param_name}} placeholders."},
		"collectors[].request.forward_headers":          {"description": "http, graphite and grpc: the headers a probe forwards to the target, from its header_<name> parameters. Not Authorization, which forward_authorization forwards, Accept-Encoding, which the exporter sets itself, or Host, Connection, Content-Length, Transfer-Encoding, Trailer, TE, Upgrade and any Proxy- header, which describe the connection to the exporter; each would never be forwarded."},
		"collectors[].request.forward_headers[]":        forwardHeaderEntry(),
		"collectors[].request.basic_auth":               basicAuthRule("http, graphite, grpc and jmx: the Basic credential sent to the target: a username and a password, each written here or read from a file. Not with a bearer token."),
		"collectors[].request.basic_auth.username":      {"not": basicUsernameColon(), "description": "http, graphite and grpc: the username sent in the Basic credential. Not with username_file, and not with a colon, which ends the username in the credential (RFC 7617)."},
		"collectors[].request.basic_auth.username_file": credentialFileRule("Read the username from this file instead of username, at every request, such as a mounted Secret. An empty file fails the request."),
		"collectors[].request.basic_auth.password":      {"description": "The password sent in the Basic credential. Not with password_file."},
		"collectors[].request.basic_auth.password_file": credentialFileRule("Read the password from this file instead of password, at every request, such as a mounted Secret. An empty file fails the request."),
		"collectors[].request.query":                    {"propertyNames": queryNames(), "description": "http and graphite: query parameters added to the request, after the target's own query, each name and value sent escaped. A name is not empty and holds no control character. Values may contain {{param_name}} placeholders."},
	}
	maps.Copy(rules, collectorRequestKeySchemaRules())
	maps.Copy(rules, collectorFormatKeySchemaRules())
	return rules
}

// collectorRequestKeySchemaRules are the rules of the keys of a collector's
// request that a schema of every request type has.
func collectorRequestKeySchemaRules() map[string]map[string]any {
	return map[string]map[string]any{
		"collectors[].request":                                 requestSchemaRule(),
		"collectors[].request.type":                            {"enum": fetch.BuiltRequestTypes(), "description": "Required. How the collector reaches its data."},
		"collectors[].request.path":                            {"description": "http and graphite: joined onto the target URL; it cannot hold ? or #, and query parameters go under request.query. localfile: the file, relative to request.root and joined after the target. sshfile: the file on the host, relative to request.root. s3file: the object, relative to request.root, its key the two joined. May contain {{param_name}} or {{param_name:default}} path parameters, filled by param_<name> probe parameters."},
		"collectors[].request.root":                            {"not": map[string]any{"type": "string", "pattern": "^[" + schemarule.SurroundingBlank + "]*[^/" + schemarule.SurroundingBlank + "]"}, "description": "localfile, sshfile and s3file, required: the absolute directory the collector may read files under, on the exporter's filesystem or on the host, or, for s3file, the key prefix written as one, /exports/app for the keys under exports/app/. No read reaches outside it, through .. or a symbolic link. Not / for localfile; / is taken for sshfile, for an account confined to its own tree, and for s3file, for every key of the bucket. See docs/LOCALFILE.md, docs/SSHFILE.md and docs/S3FILE.md."},
		"collectors[].request.files":                           {"description": "localfile, sshfile and s3file: read every file of the directory whose name matches one of these patterns (path.Match syntax, no /), each checked on its own and labelled file. Not with request.path. See docs/LOCALFILE.md#reading-a-directory."},
		"collectors[].request.max_files":                       {"description": "localfile, sshfile and s3file with request.files: the most files one scrape reads, in name order; the rest are skipped and logged. Defaults to 100."},
		"collectors[].request.max_total_bytes":                 {"description": "localfile, sshfile and s3file with request.files: the most one scrape reads across every file; a file that would go past it is refused. Defaults to 64 MiB."},
		"collectors[].request.max_age":                         {"description": "localfile, sshfile and s3file: refuse a file last modified longer ago than this, so a writer that has stopped fails the scrape instead of exporting its last values forever."},
		"collectors[].request.username":                        {"not": onlyBlanks(), "description": "sshfile, sshexec and sql, required: the account the file is read as, or the command runs as, on the host, or the statement runs as on the database. redis, optional, with password_file: the ACL user AUTH logs in as. snmp, with snmp_version 3, required: the SNMPv3 user. smtp, mqtt, ftp, imap and pop3, optional: the account logged in with, ftp's anonymous when left out. radius, required unless mode is status-server: the account the server is asked to authenticate. sip, optional, with password_file: the account a Digest challenge is answered with. amqp and nats, optional, with password_file: the account logged in with, amqp's guest when left out. kafka, optional, with password_file: the account of a PLAIN or SCRAM login. ipmi, required: the BMC's user the session is opened as, at most 16 bytes. mongodb, optional, with password_file: the user of a SCRAM login, of auth_source. opcua, optional, with password_file: the user name of the session's login, anonymous without one. gnmi, optional, with password_file: the account sent as the gRPC metadata username. Not blanks alone."},
		"collectors[].request.private_key_file":                {"not": onlyBlanks(), "description": "sshfile and sshexec: the file of the private key the account authenticates with, tried before password_file. sql, the snowflake driver: the unencrypted PKCS#8 RSA key of key-pair authentication, instead of password_file. Read when a connection is made, so a key replaced on disk is used by the next one. See docs/SSHFILE.md#authentication and docs/SQL.md#authentication."},
		"collectors[].request.password_file":                   {"not": onlyBlanks(), "description": "sshfile and sshexec: the file of the account's password, tried after private_key_file; one of the two is required. sql: the file of the account's password, read when a connection is made. redis: the file of the password AUTH sends, read at every scrape; without it the exporter sends no AUTH. ldap, with bind_dn: the file of the password of the simple bind, read at every scrape; an empty one fails the scrape. smtp, mqtt, ftp, imap and pop3, with username: the file of the account's password, read at every scrape; not beside xoauth2. radius, with username: the file of the account's password, read at every scrape. sip, with username: the file of the account's password, read at every scrape and sent only as a digest. amqp and nats, with username: the file of the account's password, read at every scrape. kafka, with username: the file of the password of a PLAIN or SCRAM login, read at every scrape. ipmi, required: the file of the BMC user's password, at most 20 bytes, read at every scrape and never sent: the RAKP login proves it. mongodb, with username: the file of the user's password, read at every scrape and never sent: the SCRAM login proves it. opcua, with username: the file of the user's password, read at every scrape and sent only encrypted. gnmi, with username: the file of the password sent as the gRPC metadata password, read at every scrape."},
		"collectors[].request.auth":                            {"enum": optionalEnum([]string{"plain", "login", "cram-md5", "xoauth2", "oauthbearer", "user", "apop"}), "description": "smtp, imap and pop3: the mechanism the session logs in with: plain, login or cram-md5, with username and password_file, or xoauth2 or oauthbearer, with username and xoauth2; pop3 also takes user (USER and PASS) and apop, each with username and password_file. Left out, the type's choice of what the server offers, or xoauth2 when xoauth2 is set."},
		"collectors[].request.allow_plaintext":                 {"description": "imap and pop3: log in over a connection that is not TLS, to a server that offers none. gnmi: send username and password in the metadata of a plaintext Get. The password is then sent as it is; left out, such a scrape fails before it logs in."},
		"collectors[].request.xoauth2":                         {"description": "smtp, imap and pop3: where the OAuth 2.0 access token of an XOAUTH2 or OAUTHBEARER login comes from: token_file, a file that holds one, or a grant at token_url, with client_id or client_id_file: the refresh token grant, with refresh_token_file and, for a confidential client, client_secret_file, or grant_type: client_credentials, an application's own token, with client_secret_file. See docs/SMTP.md#xoauth2."},
		"collectors[].request.xoauth2.grant_type":              {"enum": optionalEnum(model.XOAuth2Grants), "description": "How a token is asked of token_url: refresh_token, the default, trades refresh_token_file for one, an account's own consent; client_credentials asks with the client's id and secret alone, an application's token, which logs in to the mailboxes the application was given."},
		"collectors[].request.xoauth2.token_file":              {"description": "A file holding an access token, read at every scrape; whatever wrote it keeps it current."},
		"collectors[].request.xoauth2.token_url":               {"description": "The token endpoint of the grant, an https:// URL, such as https://oauth2.googleapis.com/token."},
		"collectors[].request.xoauth2.client_id":               {"description": "The OAuth client's id, written; or client_id_file."},
		"collectors[].request.xoauth2.client_id_file":          {"description": "A file holding the OAuth client's id."},
		"collectors[].request.xoauth2.client_secret_file":      {"description": "A file holding the OAuth client's secret; left out for a public client."},
		"collectors[].request.xoauth2.refresh_token_file":      {"description": "A file holding the refresh token the endpoint trades for an access token."},
		"collectors[].request.xoauth2.keep_file":               {"pattern": optionalPattern("^/"), "description": "The absolute path of a file, on a volume that is written, where the refresh token the endpoint answers in place of the one sent is kept, readable by the exporter's user alone, so a restart sends it; with the refresh token grant. It holds a secret. See docs/AUTHENTICATION.md#rotated-refresh-tokens."},
		"collectors[].request.xoauth2.scopes":                  {"description": "The scopes asked for, sent as scope; for Gmail, https://mail.google.com/."},
		"collectors[].request.passphrase_file":                 {"not": onlyBlanks(), "description": "sshfile and sshexec, with private_key_file: the file of the passphrase an encrypted private key is decrypted with."},
		"collectors[].request.known_hosts_file":                {"not": onlyBlanks(), "description": "sshfile and sshexec, required: the known_hosts file the host's key is verified against, as ssh-keyscan writes its lines; hashed lines and [host]:port are read. The key is always verified. See docs/SSHFILE.md#host-keys."},
		"collectors[].request.keepalive_interval":              {"not": schemarule.LeastDuration(time.Second, true), "description": "sshfile and sshexec: how often a keepalive is sent on the connection kept to a host, and how long each is given to be answered. At least 1s; defaults to 30s; 0 sends none."},
		"collectors[].request.keepalive_count_max":             {"minimum": 1, "description": "sshfile and sshexec: how many keepalives in a row may go unanswered before the connection is closed and the next scrape makes a new one. At least 1; defaults to 3."},
		"collectors[].request.idle_timeout":                    {"description": "sshfile and sshexec, and a type with keep_connection: how long a connection nothing uses is kept. Defaults to 5m; 0 keeps it as long as the collector is configured."},
		"collectors[].request.keep_connection":                 {"description": "amqp, gnmi, kafka, ldap, mongodb, mqtt, nats, opcua and redis: true keeps the connection, logged in, for the next scrapes, instead of making one for each; false, the default, when left out. Closed after request.idle_timeout without a scrape. mqtt then also remembers the last message of each topic. See docs/REQUESTS-CONNECTIONS.md#kept-connections."},
		"collectors[].request.connections":                     {"description": "sql, and with keep_connection amqp, gnmi, kafka, ldap, mongodb, nats, opcua and redis: how the collector holds connections to a target. sql takes every key, and keeps a pool for each of a server's databases and accounts, the limits counting across them; the others take max_per_target and max_idle_per_target. A static target may set each key but max_targets for itself. See docs/SQL.md#connections and docs/REQUESTS-CONNECTIONS.md#kept-connections."},
		"collectors[].request.connections.max_per_target":      {"minimum": 0, "description": "The most connections open to one target at once, in use or idle; for kafka, to one broker. A scrape beyond waits within its deadline for one. sql: across its databases and accounts, keepalive pings counted, and it bounds the target's pools, one for each database and account, too; defaults to 2, and 0 sets no limit to the connections and keeps at most 64 pools. The other types: defaults to 0, no limit."},
		"collectors[].request.connections.max_idle_per_target": {"minimum": 0, "description": "How many connections to a target are kept idle between scrapes; for kafka, to a broker. sql: across its databases and accounts; defaults to 1. The other types: defaults to 8. 0 keeps none."},
		"collectors[].request.connections.max_targets":         {"minimum": 0, "description": "sql: The most targets, servers or Snowflake accounts, the collector keeps connections to, whatever databases and accounts it reaches there; at the limit the pools of the target used longest ago are closed. Defaults to 50; 0 sets no limit."},
		"collectors[].request.connections.idle_timeout":        {"description": "sql: How long an idle connection is kept. Defaults to 5m; 0 keeps it as long as the collector is configured."},
		"collectors[].request.connections.max_lifetime":        {"description": "sql: How long a connection is used before it is closed and made again. Defaults to 1h; 0 uses it as long as it works."},
		"collectors[].request.connections.keepalive":           {"description": "sql: How a kept connection is found broken."},
		"collectors[].request.connections.keepalive.interval":  {"not": schemarule.LeastDuration(time.Second, true), "description": "sql: How often: the TCP keepalive interval, or how often the idle connections are pinged. At least 1s; defaults to 30s; 0 checks none."},
		"collectors[].request.connections.keepalive.check":     {"enum": optionalEnum(model.SQLKeepaliveChecks), "description": "sql: tcp, the default: TCP keepalives on every connection. ping: every idle connection is pinged every interval."},
		"collectors[].request.max_open_connections":            {"minimum": 0, "description": "sshfile and sshexec: the most SSH connections the collector holds open at once, across its hosts; its connections are then its own, shared with no other collector. A scrape that needs another at the limit closes the one used longest ago that no read or command holds, or waits within its deadline for one to be free. Defaults to 0, no limit. See docs/SSHFILE.md#persistent-connections."},
		"collectors[].request.unit":                            {"minimum": 0, "maximum": 255, "description": "modbus, modbusrtu and solarmanv5: the unit asked, 1 when left out: modbus's unit id, 0 to 255, which tells the devices behind a gateway apart; modbusrtu's and solarmanv5's unit address on the line, 1 to 247. A target may name its own. See docs/MODBUS.md, docs/MODBUSRTU.md and docs/SOLARMANV5.md."},
		"collectors[].request.read":                            {"minItems": 1, "maxItems": model.ModbusMaxReads, "description": "modbus, modbusrtu and solarmanv5, required: the reads of a scrape, one request each, whose values the document holds under each read's name. See docs/MODBUS.md#reads."},
		"collectors[].request.read[]":                          {"required": []string{"name"}},
		"collectors[].request.read[].name":                     {"pattern": model.DocumentName.String(), "not": map[string]any{"const": model.DocumentErrors}, "description": "The name the value is put under in the document: letters, digits and _, not starting with a digit, not errors, unique among the collector's reads."},
		"collectors[].request.read[].table":                    {"enum": optionalEnum([]string{"holding", "input", "coil", "discrete"}), "description": "The table read: holding, the default (function 3), input (4), coil (1) or discrete (2)."},
		"collectors[].request.read[].address":                  {"minimum": 0, "maximum": 65535, "description": "The first address read, as the protocol numbers it, from 0: the register a manual calls 40001 is address 0 of the holding table, and 30001 address 0 of the input table."},
		"collectors[].request.read[].type":                     {"enum": optionalEnum([]string{"u16", "i16", "u32", "i32", "u64", "i64", "f32", "f64", "string", "bool"}), "description": "What a value of a register table is: u16, the default, i16, u32, i32, u64, i64, f32, f64, or string, two characters a register. Not for coil and discrete, whose values are true or false."},
		"collectors[].request.read[].count":                    {"minimum": 0, "description": "How many values are read, 1 when left out; more than 1 makes the value a list. Of a string, how many registers it takes. At most 125 registers or 2000 bits a read."},
		"collectors[].request.read[].order":                    {"enum": optionalEnum([]string{"abcd", "badc", "cdab", "dcba"}), "description": "Where the bytes of a value are in its registers: abcd, the default, big-endian; cdab, the registers swapped; badc, the bytes of each register swapped; dcba, both, little-endian."},
		"collectors[].request.starttls":                        {"enum": optionalEnum(slices.Concat(model.StartTLSProtocols, model.StartTLSModes)), "description": "tcp and tlscert: smtp, imap, pop3 or ftp: begin TLS on the plaintext connection as that protocol asks for it, after the server's greeting, which is read and must be the protocol's ready greeting (220, * OK, +OK, 220): EHLO and STARTTLS, a1 STARTTLS, STLS or AUTH TLS. A server that does not offer STARTTLS, refuses it or answers otherwise fails the scrape; it never goes on in plaintext. tcp: the handshake takes the tls block's settings, or verifies against the system's roots without one; send is written only over TLS, and without it the scrape ends with the handshake; with neither send nor send_hex, neither terminator nor answer_bytes may be set. tlscert: the certificates the handshake presents are the document, as on a TLS port, which names the protocol in starttls, and a target without a port is at the protocol's own, 25, 143, 110 or 21; write :587 for SMTP submission. See docs/TCP.md#starttls and docs/TLSCERT.md#starttls. smtp: auto, the default, begins TLS where the server offers STARTTLS; required fails the scrape where it does not; never leaves the connection plaintext. See docs/SMTP.md. ldap: required begins TLS with the StartTLS operation on a plaintext connection, port 389 when the target names none, verifying the server as request.tls says, and not with an ldaps:// target; never, the default, does not. See docs/LDAP.md#tls."},
		"collectors[].request.retry.attempts":                  {"maximum": fetch.MaxRetryAttempts, "description": "How many times a failed request is retried, from 0, the default, to 10."},
		"collectors[].request.retry.backoff":                   {"description": "The most the wait before the first retry may be. Each wait is a random time from half to all of it, doubled at each retry. Defaults to none."},
		"collectors[].request.retry.max_backoff":               {"description": "The longest any wait between retries may be. Unset, only the probe's time bounds it."},
		"collectors[].request.retry.attempt_timeout":           {"description": "The most time one attempt may take, so a retry is left time when one hangs; an attempt that runs out of it is retried. For the types that retry their connections, each attempt to connect. Unset, an attempt may take what the probe has left."},
		"collectors[].request.retry.budget":                    {"description": "Bounds the collector's retries, its probes' and static targets' together, by its requests, each request, page, chain step, call, connection or question that may be retried: over the last 10 seconds, at most ratio of its requests, and min_per_second more for each second. A retry past it is not made. Left out, ratio 0.2 and min_per_second 1."},
		"collectors[].request.retry.budget.ratio":              {"minimum": 0, "maximum": fetch.MaxRetryAttempts, "description": "The retries allowed for each request of the last 10 seconds, from 0 to 10; 0.2 when left out. 10 never refuses one."},
		"collectors[].request.retry.budget.min_per_second":     {"minimum": 0, "maximum": fetch.MaxRetryAttempts, "description": "The retries allowed for each second of the last 10, whatever the requests, from 0 to 10; 1 when left out."},
		"collectors[].request.retry.non_idempotent":            {"description": "http and graphite: retry a request whose method is not idempotent, such as POST, which sending again may repeat. Unset, only GET, HEAD, OPTIONS, TRACE, PUT and DELETE requests are retried."},
		"collectors[].request.retry.retry_after":               {"description": "http and graphite: wait what a retried answer's Retry-After header asks for, seconds or an HTTP date, instead of backoff. A value that is neither falls back to backoff; one longer than the probe's time left ends the request at once with that answer. Off by default: the header is not read."},
		"collectors[].request.retry.codes":                     {"items": map[string]any{"type": "string", "pattern": grpcCodePattern}, "description": "grpc: the gRPC status codes that are retried, by name, such as [UNAVAILABLE, ABORTED]. Defaults to [UNAVAILABLE]; OK is refused."},
		"collectors[].request.retry.statuses":                  {"items": map[string]any{"type": []string{"integer", "string"}, "minimum": 100, "maximum": 599, "pattern": "^[1-5][xX][xX]$|^[1-5][0-9][0-9]$"}, "description": "http and graphite: the HTTP statuses that are retried, written as accept_status is, such as [404, 503] or [\"5xx\", 429]. Defaults to [408, 425, 429, \"5xx\"]; a list replaces the default, and [] retries no status, while a failed connection is retried still. An entry accept_status accepts whole is refused."},
	}
}

// collectorFormatKeySchemaRules are the rules of the keys of a collector's
// response, decoder and transform.
func collectorFormatKeySchemaRules() map[string]map[string]any {
	libraries := map[string]any{"enum": model.SortedKeys(transform.PythonLibraries), "description": "A bundled Python library the script uses. Declared libraries are imported when the interpreter starts."}
	return map[string]map[string]any{
		"collectors[].decoder.graphite.value": {
			"enum":        optionalEnum(model.GraphiteValues),
			"description": "graphite decoder: how a series' points become its value: last, the newest point, by default, or max, min, avg or sum.",
		},
		"collectors[].decoder.graphite.max_age": {"description": "graphite decoder: leave out a series whose newest point is older than this, so a series nobody writes any more is not exported with its last value."},
		"collectors[].decoder.graphite.invalid_lines": {
			"enum":        optionalEnum(model.GraphiteInvalidLines),
			"description": "graphite decoder: what a carbon line that cannot be read does: fail the decode, the default, or skip, leaving it out, counted in http_exporter_decoder_lines_skipped_total and logged.",
		},
		"collectors[].decoder.yaml.documents": {
			"enum":        optionalEnum(model.YAMLDocuments),
			"description": "yaml decoder: one, the default, refuses a body of more than one document; list makes the body a list of its documents, in their order, whether it holds one, several or none, as a stream of Kubernetes manifests is read.",
		},
		// What checkCSVDelimiter refuses: more than one character, which a
		// schema counts as the exporter does, and the four that are one and
		// cannot separate fields.
		"collectors[].decoder.csv.delimiter": {
			"type":        "string",
			"maxLength":   1,
			"not":         map[string]any{"enum": []string{`"`, "\r", "\n", "\x00", "\uFFFD"}},
			"description": "csv decoder: the one character between fields, any but a double quote and a line break. Defaults to a comma. For a tab, write \"\\t\" in double quotes, where YAML reads \\t as the tab character.",
		},
		// What checkCSVComment refuses but the delimiter, which a schema
		// cannot compare with another key's value: the characters listed,
		// so that every validator reads them alike, which the classes of a
		// pattern such as \s do not.
		"collectors[].decoder.csv.comment": {
			"type":        "string",
			"maxLength":   1,
			"not":         map[string]any{"enum": csvCommentRefused()},
			"description": "csv decoder: the character that starts a comment line, which is left out, such as # for the annotation lines of InfluxDB's annotated CSV. Only a line that begins with it is a comment. One character, not the delimiter, a double quote, white space or a control character. Unset, no line is a comment.",
		},
		"collectors[].decoder.type": {
			"enum":        optionalEnum(model.DecoderTypes),
			"description": "How to decode the response. Defaults to auto, which the transform or the Content-Type decides. none reads no body: jq and yq rules read null, with $status and $headers, and a Python script's data is None. binary reads the answer of a binary protocol by the layout of decoder.binary, never chosen by auto.",
		},
		"collectors[].decoder.binary":                      {"description": "binary decoder, required with it: the layout a binary answer is read by, its fields in order, into a document of each field's name and value for a jq, yq or python transform. See docs/DECODERS.md#binary-answers."},
		"collectors[].decoder.protobuf":                    {"description": "protobuf decoder: the message a body is read as and the files that describe it, .proto files or a descriptor set, as a grpc request names them. In the builds that have the grpc request type. See docs/DECODERS.md#protobuf-responses."},
		"collectors[].decoder.protobuf.message":            {"description": "protobuf decoder: the message the body is, by its full name, package and all, such as metrics.v1.Report. Required."},
		"collectors[].decoder.protobuf.proto_files":        {"description": "protobuf decoder: the .proto files that define the message, compiled when the configuration loads."},
		"collectors[].decoder.protobuf.proto_import_paths": {"description": "protobuf decoder: the directories the imports of proto_files are resolved in, as protoc -I; each file's own directory when left out."},
		"collectors[].decoder.protobuf.protoset_file":      {"description": "protobuf decoder: in place of proto_files, a descriptor set written with its imports, as protoc --descriptor_set_out --include_imports or buf build -o writes."},
		"collectors[].decoder.binary.byte_order":           {"enum": optionalEnum(model.BinaryByteOrders), "description": "binary decoder: the byte order of the numbers of a field that sets none: big, the default, as network protocols write them, or little."},
		"collectors[].decoder.binary.fields":               {"maxItems": model.MaxBinaryFields, "description": "binary decoder: the fields, read in order, each from the byte after the one before it unless it sets offset. A field past the end of the answer fails the decode; bytes after the last are left unread."},
		"collectors[].decoder.binary.fields[]":             {"required": []string{"type"}},
		"collectors[].decoder.binary.fields[].name":        {"description": "The field's name in the document, unique, such as registers; required but for a skip, which has none."},
		"collectors[].decoder.binary.fields[].type":        {"enum": model.BinaryTypes, "description": "Required. u8, u16, u32, u64: unsigned integers of 1, 2, 4 and 8 bytes; i8 to i64 two's complement ones; f32, f64: IEEE 754 floats; string: length bytes of text; cstring: text up to a NUL byte; skip: length bytes passed over."},
		"collectors[].decoder.binary.fields[].offset":      {"minimum": 0, "description": "The byte the field starts at, from 0 at the start of the answer; left out, right after the field before it."},
		"collectors[].decoder.binary.fields[].count":       {"minimum": 0, "maximum": model.MaxBinaryCount, "description": "Numbers only: the field is a list of this many values of its type, one after another, such as a run of registers; left out, one value and no list."},
		"collectors[].decoder.binary.fields[].length":      {"minimum": 0, "description": "string and skip, required: how many bytes; cstring: the most bytes read for its NUL; no number takes it."},
		"collectors[].decoder.binary.fields[].byte_order":  {"enum": optionalEnum(model.BinaryByteOrders), "description": "The field's byte order, big or little, in place of the layout's."},
		"collectors[].transform.type": {
			"enum":        model.TransformTypes,
			"description": "How metrics are extracted from the decoded response. Required.",
		},
		"collectors[].transform":             {"required": []string{"type"}},
		"collectors[].transform.libraries[]": libraries,
		"collectors[].transform.pre_script":  {"description": "Python run before the transform. It receives data and must leave its result in data."},
		"collectors[].transform.state":       {"description": "python: true gives the collector's scripts a dict named state that the exporter keeps from one run of a script to its next for the same target, in memory: what a run leaves in it, JSON of at most 64KiB, is what the next finds. For a script that counts what is new since it last ran. See docs/PYTHON.md#state-between-runs."},
		"collectors[].transform.script":      {"description": "Python for the python transform. It emits metrics with metric(...)."},
	}
}

// otlpWebAndConnectionSchemaRules are the rules of the otlp and web blocks,
// and of more of a collector's keys: its name escaping and validation, the
// response's charset, the request's connection settings and target lists,
// and the transform's filters and labels.
func otlpWebAndConnectionSchemaRules() map[string]map[string]any {
	return map[string]map[string]any{
		"otlp.headers":                                       {"description": "Headers sent with every export request, such as a tenant or an API key. Once the block is switched on, a name is an HTTP token, set once whatever its case, and not Accept-Encoding."},
		"otlp":                                               otlpSchemaRule(),
		"otlp.enabled":                                       {"description": "Turn the export on. false keeps the block's settings without using them."},
		"web.basic_auth":                                     webBasicAuthRule(),
		"web.basic_auth.enabled":                             {"description": "Require the credentials. false keeps the block's settings without using them."},
		"otlp.endpoint":                                      {"description": "OTLP/HTTP metrics endpoint, such as http://otel-collector:4318/v1/metrics."},
		"web.basic_auth.username_file":                       {"description": "Read the username from this file instead of username, such as a mounted Secret. Read again when it changes."},
		"web.basic_auth.password_file":                       {"description": "Read the password from this file instead of password, such as a mounted Secret. Read again when it changes."},
		"web.ui.enabled":                                     {"description": "Serve the web pages. Defaults to true. false answers every page 404 and turns debug off with them; /probe, the metrics, the static targets, /health, /ready and /-/reload are served either way, and so are the allocator's API and /metrics."},
		"web.ui.debug":                                       {"enum": optionalEnum(model.DebugLevels), "description": "How far collectors can be debugged. off, the default; edit adds tools to the Collectors page that run a collector on a pasted response, nothing fetched; full adds fetching a target or scraping a static target there, /probe?debug=true and /static-targets?debug=<name>, which show what the target answered; dangerous lets the page's playground run Python, read the server's files and make its own requests, never for a shared deployment, and takes effect only in an exporter that started with it: a reload that sets it gives full. See docs/DEBUGGING.md#debugging-collectors."},
		"web.ui.debug_until":                                 {"pattern": debugUntilPattern, "description": "When debug turns itself off, with its time zone, such as 2027-01-02T18:00:00Z. Left out, debug stays as it is set."},
		"web.ui.status_refresh":                              {"pattern": statusRefreshPattern, "description": "The auto-refresh of the status pages when their URL gives none with ?refresh=: off, the default, or whole seconds from 30s to 24h, such as 30s or 5m."},
		"web.ui.show_gone":                                   {"description": "How long the diagram of the target allocator's status page goes on drawing an exporter or an allocator instance that stopped, in grey, or that stopped answering, in red, from 0 to 24h; 0 drops it at once. Defaults to 1h. The exporter does not read it."},
		"web.self_metrics.native_histograms":                 {"description": "Answer a scraper that asks for Prometheus's protobuf format with it, the exporter's own duration histograms carrying native (exponential) buckets beside their classic ones. Defaults to true; the text formats are unchanged either way. See docs/SELF-METRICS.md#native-histograms."},
		"web.self_metrics.groups":                            {"description": "Which groups of the exporter's own families are published, on the self-metrics endpoint and over OTLP; a group left out keeps its default. core is always published. See docs/SELF-METRICS.md#groups."},
		"web.self_metrics.groups.errors":                     {"description": "Where probes fail: parse, transform, script, missing-key, rule and limit errors and refused targets. Defaults to true."},
		"web.self_metrics.groups.capacity":                   {"description": "Probes and trips in progress, rejected, shared and waiting, and the seconds spent on them. Defaults to true."},
		"web.self_metrics.groups.features":                   {"description": "The response cache, retries, failure_backoff, rate limits, logins, pagination, chains and Python state, each for the collectors that use it. Defaults to true."},
		"web.self_metrics.groups.runtime":                    {"description": "The go_ and process_ series of the exporter's own CPU and memory; reading them does not stop the world. Defaults to true."},
		"web.self_metrics.groups.details":                    {"description": "The last scrape's duration, status code and response size, decodes and metrics emitted, script duration and sql rows. Defaults to false."},
		"web.self_metrics.groups.python":                     {"description": "The Python workers of each collector and of the pool, and how their runs ended. Defaults to false."},
		"web.self_metrics.groups.histograms":                 {"description": "Histograms of each collector's trips to its target and of each chain step. Defaults to false."},
		"web.self_metrics.groups.answers":                    {"description": "Bytes of the exporter's answers before and after compression, and the gzip level. Defaults to false."},
		"web.self_metrics.groups.per_request":                {"description": "Every per-collector family again per request, labelled url and http_method, at most 1000 requests tracked. Defaults to false."},
		"web.self_metrics.groups.integrations":               {"description": "The families of each integration, each published only while it is in use. Each defaults to true."},
		"web.self_metrics.groups.integrations.otlp":          {"description": "The OTLP export's own status: its exports, retries and drops of metrics, logs and traces. Defaults to true."},
		"web.self_metrics.groups.integrations.allocator":     {"description": "The target allocator's bundles and syncs. Defaults to true."},
		"web.self_metrics.groups.integrations.discovery":     {"description": "The sources and observers of discovered static targets. Defaults to true."},
		"web.self_metrics.groups.integrations.secret_stores": {"description": "The requests, failures and secrets of each secret store. Defaults to true."},
		"web.self_metrics.groups.integrations.debug":         {"description": "The runs of the debugging engine, with web.ui.debug on. Defaults to true."},
		"web.self_metrics.groups.types":                      {"propertyNames": map[string]any{"enum": fetch.KnownRequestTypes}, "description": "The families of a request type of its own, by its name, such as sql: false; a type left out is published. Its families appear for its collectors alone. A type switched on must be one the build includes."},
		"collectors[].name_escaping":                         {"enum": optionalEnum(transform.NameEscapings), "description": "What to do with a metric or label name that is not a classic Prometheus name, such as http.server.duration: fail the scrape (the default), replace what a classic name may not have with underscores, or use Prometheus's reversible values encoding (U__…). A name the collector writes itself, a rule's or a label's, is held to the same when the configuration loads: refused under fail, exported escaped under the other two. See docs/METRICS.md#utf-8-names."},
		"collectors[].metric_name_validation_scheme":         {"enum": optionalEnum(model.NameValidationSchemes), "description": "Prometheus's setting of the name: legacy, the default, holds metric and label names to letters, digits, _ and, for metrics, :, a name outside them handled by name_escaping; utf8 takes any UTF-8 name, as Prometheus 3 does, and each answer writes it as its scraper's Accept asks, quoted for escaping=allow-utf-8 and escaped otherwise. See docs/METRICS.md#utf-8-names."},
		"collectors[].decoder.charset":                       {"description": "The encoding of the response when the target does not declare it or declares it wrongly, and of local files: a WHATWG name such as windows-1252, iso-8859-2, windows-1251 or shift_jis. See docs/DECODERS.md#character-encodings."},
		"otlp.max_pending_points":                            {"minimum": nil, "description": "The most data points kept waiting for export while the endpoint fails; past it the oldest are dropped and counted. Defaults to 100000."},
		"otlp.batch_max_size":                                {"minimum": nil, "description": "The most data points one export request carries; an export of more is sent as several requests, one after another. Defaults to 8192."},
		"otlp.batch_max_bytes":                               {"description": "The most bytes the body of one export request may hold before compression, such as 4MiB; an export of more is sent as several requests, one after another, and a data point larger alone is sent in a request of its own. A size: a whole number of bytes, or a number with a unit such as 512KiB, 10MB or 1.5GiB. At least 64KiB once the block is switched on; 0, like the key left out, is the default, 4MiB."},
		"otlp.retry_jitter":                                  {"minimum": nil, "description": "The most of each backoff wait between retries of an export request that is left out at random, as a fraction from 0 to 1: 0.5 waits anywhere from half the backoff to all of it, so replicas whose exports failed together do not retry together. 0, the default, waits exactly. A Retry-After the endpoint asks for is waited in full. See docs/OTLP.md#delivery."},
		"otlp.unready_after_failures":                        {"minimum": nil, "description": "Answer /ready with 503 after this many failed exports in a row, until one gets through. 0, the default, never does: an exporter whose exports fail still answers probes. At most 1000."},
		"otlp.logs":                                          enabledSwitchRule(reflect.TypeFor[model.OTLPLogsConfig](), "Export of the exporter's own log lines over OTLP/HTTP, besides stderr, with the block's headers, tls, compression, timeout, batch bounds and resource. Only while the otlp block is switched on too. Off until enabled is true; a block that sets any other key must say enabled, true or false. See docs/OTLP.md#the-exporters-own-log."),
		"otlp.logs.enabled":                                  {"description": "Turn the log export on. false keeps the block's settings without using them."},
		"otlp.logs.endpoint":                                 {"description": "OTLP/HTTP logs endpoint, such as http://otel-collector:4318/v1/logs. Left out, otlp.endpoint with its /v1/metrics made /v1/logs; required when otlp.endpoint does not end in /v1/metrics."},
		"otlp.logs.level":                                    {"description": "The least level of a line exported: debug, info, warn or error, in any case, whatever --log.level writes to stderr. Defaults to info."},
		"otlp.logs.interval":                                 {"pattern": signedDurationPattern, "description": "How often the log records waiting are exported. At least 1s once the block is switched on; defaults to 5s."},
		"otlp.logs.max_pending_records":                      {"minimum": nil, "description": "The most log records kept waiting for export; a line that finds this many waiting is dropped and counted rather than waited for, and a failed export's records past it drop the oldest. Defaults to 10000."},
		"otlp.traces":                                        enabledSwitchRule(reflect.TypeFor[model.OTLPTracesConfig](), "Export over OTLP/HTTP of a trace of each probe and static target scrape that took otlp.traces.threshold or longer, and with errors of each that failed: a span for the probe or scrape and one for each of its stages and requests. With the block's headers, tls, compression, timeout, batch bounds, scope and resource. Only while the otlp block is switched on too. Off until enabled is true; a block that sets any other key must say enabled, true or false. See docs/OTLP.md#traces-of-slow-requests."),
		"otlp.traces.enabled":                                {"description": "Turn the trace export on. false keeps the block's settings without using them."},
		"otlp.traces.endpoint":                               {"description": "OTLP/HTTP traces endpoint, such as http://otel-collector:4318/v1/traces. Left out, otlp.endpoint with its /v1/metrics made /v1/traces; required when otlp.endpoint does not end in /v1/metrics."},
		"otlp.traces.threshold":                              {"pattern": signedDurationPattern, "description": "The least duration of a probe or a static target scrape whose trace is exported. At least 1ms once the block is switched on; defaults to 1s."},
		"otlp.traces.errors":                                 {"description": "Also export the trace of every probe and scrape that failed, however long it took. Defaults to false: only the slow ones."},
		"otlp.traces.parent_based":                           {"description": "Also export the trace of every probe whose caller's W3C traceparent has the sampled flag set (01). Defaults to false. Tried after threshold and errors."},
		"otlp.traces.sample_ratio":                           {"description": "The share, 0 to 1, of the other traces exported, decided from the trace id's last 56 bits as OpenTelemetry's consistent probability sampling decides it; a trace kept so carries its threshold, ot=th, in its tracestate. 1 keeps every trace. Defaults to 0: none. Tried after threshold, errors and parent_based."},
		"otlp.traces.max_per_second":                         {"minimum": nil, "description": "The most traces exported a second, whatever kept them: a token bucket of as many tokens that fills at as many a second. A trace kept by parent_based or sample_ratio needs half the bucket left over, so that slow and failed traces find room. Defaults to 0: no cap."},
		"otlp.traces.interval":                               {"pattern": signedDurationPattern, "description": "How often the spans waiting are exported. At least 1s once the block is switched on; defaults to 5s."},
		"otlp.traces.propagate":                              {"description": "Send the W3C trace context to the targets: each HTTP request, a graphite one's too, and each gRPC call of a probe or a static target scrape carries a traceparent of its trace, under a span id of its own that its span is made with, its sampled flag set only where parent_based or sample_ratio has kept the trace already, and a tracestate. With the trace export off (this block's enabled, or otlp's, false), a probe's caller's traceparent and tracestate are passed on as they came instead. A traceparent the request sets itself, in request.headers or forwarded, is sent as it is, and a login's request carries none. Defaults to false. See docs/OTLP.md#linking-metrics-logs-and-traces."},
		"otlp.traces.max_pending_spans":                      {"minimum": nil, "description": "The most spans kept waiting for export; a trace that finds no room for all of its spans is dropped whole and counted rather than waited for, and a failed export's spans past it drop the oldest. Defaults to 10000."},
		"otlp.exporter_instance":                             enabledSwitchRule(reflect.TypeFor[model.OTLPExporterInstanceConfig](), "An attribute naming the exporter replica that sends the export, on every resource it sends: the probes', the static targets', the exporter's own metrics' and its log records'. Off until enabled is true; a block that sets any other key must say enabled, true or false. See docs/OTLP.md#the-exporter-instance."),
		"otlp.exporter_instance.enabled":                     {"description": "Turn the attribute on. false keeps the block's settings without using them."},
		"otlp.exporter_instance.attribute":                   {"description": "The attribute's key, without a control character and not blanks alone once the block is switched on. Not service.name, a key of otlp.resource_attributes, or, on a static target's resource, a key of its own otlp.resource_attributes or otlp.labels_as_resource, or service.instance.id where the target sets otlp.instance_id. Defaults to pue.exporter.instance."},
		"otlp.exporter_instance.value":                       {"description": "The attribute's value, without a control character once the block is switched on; ${NAME} with --config.expand-env, as every value. Left out, the --allocator.member name in allocator mode, else the host name, read at each load; a host name that cannot be read is refused."},
		"otlp.exponential_histograms":                        {"description": "Send the exporter's own duration histograms as OTLP exponential histograms, whose buckets follow the durations observed, rather than with their fixed buckets. Defaults to false. See docs/OTLP.md#exponential-histograms."},
		"otlp.probe_attributes":                              {"description": "Add collector and target attributes to the points a probe queues, so probes of different targets or collectors answering the same series are exported apart. Off, the default, the later probe's point replaces the earlier's."},
		"collectors[].request.tls.server_name":               {"description": "The name the target's certificate is checked against, and sent as SNI, when the target is addressed by something else, such as an IP address. Unset, the target's host."},
		// A disabled block is unchecked, so compression takes any text there
		// and the two numbers above any whole number, and otlpSchemaRule
		// holds them to their values in a block that is switched on.
		"otlp.compression": {"description": "Compression of the export requests: gzip, the default, or none."},
		// So do metric_names and scope, which otlpSchemaRule holds to
		// their values in a block switched on.
		"otlp.metric_names":  {"description": "How the export names metrics: prometheus, the default, as the exposition writes them; or otel, as OpenTelemetry names them, a counter without its _total and a unit suffix such as _seconds or _bytes moved into the metric's unit. See docs/OTLP.md#metric-names."},
		"otlp.scope":         {"description": "The instrumentation scope the export's metrics and log records are sent under. Left out, the name prometheus-universal-exporter without a version; written, name is required. See docs/OTLP.md#instrumentation-scope."},
		"otlp.scope.name":    {"description": "The scope's name, not empty and without a control character once the block is switched on."},
		"otlp.scope.version": {"description": "The scope's version, without a control character once the block is switched on; left out, the scope has none."},
		// A disabled block may hold any duration, so the two keys take a
		// signed one, and otlpSchemaRule refuses a negative one of a block
		// that is switched on.
		"otlp.timeout": {"pattern": signedDurationPattern, "description": "How long one export attempt may take. Defaults to 5s. Also bounds the last export at shutdown."},
		// A disabled block may hold any interval, and otlpSchemaRule holds
		// the interval of a block that is switched on to its least, 1s, as
		// validateOTLP does.
		"otlp.interval": {"pattern": signedDurationPattern, "description": "How often the points waiting are exported. At least 1s once the block is switched on; defaults to 30s."},
		// What a followed redirect carries (fetch/redirecttrust.go). An entry
		// of the list is what parseTrustedHost accepts, as far as a pattern
		// can express it: "*", or a name or a glob of one, with or without a
		// final dot, that is only digits and dots or contains a letter, a
		// hyphen or an underscore, or text written like an IPv6 address; in
		// brackets or not, with spaces around it. The exporter refuses text of
		// that shape that is not an address.
		"collectors[].request.follow_redirects":         {"description": "http and graphite: follow redirect statuses instead of answering with the redirect itself. A redirect that leaves the origin the request was made to — its scheme, host and port — is sent only Accept, Accept-Language and User-Agent, with the values the first request had, so a token must never be put in those three, and never the request body, and is refused over https when the collector has a tls.cert_file, unless its host is in redirect_trusted_hosts. Defaults to false. See docs/REQUESTS-CONNECTIONS.md#what-a-followed-redirect-carries."},
		"collectors[].request.new_connection":           {"description": "http and graphite: send every request — each attempt, and each redirect followed — on a new connection, closed after its answer, rather than on one kept from an earlier request, so each probe looks the name up, connects and makes the TLS handshake again, and sees the certificate the site serves now. For uptime checks. Defaults to false. See docs/REQUESTS-CONNECTIONS.md#connections."},
		"collectors[].request.unix_socket":              {"pattern": fetch.UnixSocketPattern, "description": "http and tcp: the absolute path of a Unix domain socket the requests are sent over in place of a connection to the target's host, such as /var/run/docker.sock. http: every request of the collector, its login's, redirects' and pages' included, as curl --unix-socket sends it; the URL's host still names the Host header and the TLS server name, and its path and query are sent as usual; not with proxy_url. tcp: the exchange, the target naming the service in labels alone. No probe parameter, static target or defaults block sets it. See docs/REQUESTS-CONNECTIONS.md#over-a-unix-socket and docs/TCP.md#over-a-unix-socket."},
		"collectors[].request.format":                   {"enum": optionalEnum([]string{"document", "jmx_exporter", "stackdriver_exporter", "prometheus"}), "description": "jmx and gcpmonitoring: what the answer is. document, the default, a JSON document the exporter makes of what it read. jmx: jmx_exporter, the samples as Prometheus text named as jmx_exporter names them without rules; see docs/JMX.md#jmx_exporters-names. gcpmonitoring: stackdriver_exporter, the series as Prometheus text in stackdriver_exporter's names; see docs/GCPMONITORING.md#stackdriver_exporters-names; with promql, prometheus, the queries' series as Prometheus text under their own names. Each for the prometheus decoder and transform."},
		"collectors[].request.ip_family":                {"enum": optionalEnum(fetch.IPFamilies), "description": "http and graphite: the address family the requests connect to the target over. ip4 or ip6 connect over that family alone, and fail when the target has no address of it; prefer_ip4 or prefer_ip6 try that family first and the other when it has no address or none takes the connection. Left out, both families, as Go connects. Not with unix_socket or a proxy_url other than direct, and a request with it is refused rather than sent through the environment's proxy. See docs/REQUESTS-CONNECTIONS.md#address-families. icmp: the family of the address a name is pinged at, its first of that family, or of either when left out; see docs/ICMP.md."},
		"collectors[].request.redirect_trusted_hosts":   {"description": "http and graphite: the hosts, besides the origin the request is made to, that a followed redirect may carry the collector's headers, credentials and request body to, and present its TLS client certificate to: host names, globs such as *.example.com, whose star matches dots too, and single IP addresses, each trusted on every port; \"*\" trusts every host. Matched against the host the redirect names as it is written there, which is never looked up: a final dot is part of the name, and an internationalised name is listed, and matched, in its xn-- form. No probe parameter sets it."},
		"collectors[].request.redirect_trusted_hosts[]": {"type": "string", "pattern": fetch.TrustedHostPattern},
		// An entry of allowed_schemes is http or https, in any case
		// (fetch.checkAllowedSchemes), and a pattern of files is not empty or
		// blanks alone (filesource.checkFilePattern).
		"collectors[].request.allowed_schemes[]": {"type": "string", "pattern": "^[hH][tT][tT][pP][sS]?$"},
		"collectors[].request.files[]":           filterEntry(),
		// An entry of allowed_targets or denied_targets is ASCII, which a
		// pattern can check. The exporter checks that it is a name, a glob, an
		// address or a network (fetch/targetpolicy.go). The pattern describes
		// what an entry may not hold, under not, so an entry that YAML reads
		// as a number is still accepted, as the exporter accepts it. An empty
		// entry, "", or one of blanks alone is refused here as there.
		"collectors[].request.allowed_targets[]": targetListEntry(),
		"collectors[].request.denied_targets[]":  targetListEntry(),
		"denied_targets[]":                       targetListEntry(),
		// An entry of include or exclude is neither empty nor only blanks
		// (transform.checkFilterEntry): the empty regular expression matches
		// every name, and one of only blanks matches just the names that hold
		// them. An entry is not a key, so "" does not mean left out. A value of
		// transform.labels is a key, and "" there is the label left out
		// (transform.applyCollectorLabels).
		"collectors[].transform.include":   {"description": "prometheus without metrics rules: keep only the metrics whose name one of these regular expressions matches, anywhere in the name as the target gives it. Left out, every metric is kept. An entry is not empty and not blanks alone: '.*' matches every name."},
		"collectors[].transform.include[]": filterEntry(),
		"collectors[].transform.exclude":   {"description": "prometheus without metrics rules: drop the metrics whose name one of these regular expressions matches, anywhere in the name as the target gives it, also when include matches it. An entry is not empty and not blanks alone: '.*' matches every name."},
		"collectors[].transform.exclude[]": filterEntry(),
		"collectors[].transform.labels":    {"description": "Constant labels given to every metric the collector exports, over a label of the same name a rule gave. A value written \"\" is the label left out. Values may contain {{param_name}} placeholders, filled from the probe's parameters. See docs/METRICS.md#collector-wide-labels."},
	}
}

// otlpSchemaRule is the rule of the otlp block, which enabled switches on
// (enabledSwitchRule). Once it is on, as the exporter checks it
// (validateOTLP):
//   - endpoint is required, an http or https URL with a host;
//   - timeout and interval are not negative, and interval is at least 1s;
//   - compression is one of its values;
//   - max_pending_points, unready_after_failures and batch_max_size are not
//     negative, and unready_after_failures is at most its maximum;
//   - retry_jitter is from 0 to 1;
//   - metric_names is one of its values;
//   - scope has a name and a version, neither with a control character;
//   - batch_max_bytes is 0 or at least its minimum (leastSizeRule);
//   - tls is a client certificate with its key, or neither
//     (clientCertificatePair);
//   - the names of headers are header names (headerNames).
//
// Switched off, the block is left unchecked by both: the keys' own pattern
// accepts any duration, and the keys themselves any compression and any
// whole number. Compression used to be held to its values whatever the
// switch said, and the two numbers to zero and above, so an editor flagged
// what the exporter loads in a block kept for later. A value not of the
// key's type (text for a number, a list for text) is invalid to both,
// switched off or on.
// basicUsernameColon is text with a colon: what the username of a Basic
// credential may not be (fetch.CheckBasicUsername). It goes under not, so
// that "" stays the key left out.
func basicUsernameColon() map[string]any {
	return map[string]any{"type": "string", "pattern": ":"}
}

// debugUntilPattern is the shape of an RFC 3339 time; the exporter also holds
// its parts to the calendar. statusRefreshPattern is off or parts of a
// duration, whose bounds the exporter holds.
const (
	debugUntilPattern    = "^$|^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.,][0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$"
	statusRefreshPattern = "^$|^off$|^\\+?([0-9]+(\\.[0-9]+)?(ns|us|µs|μs|ms|s|m|h))+$"
)

// webBasicAuthRule is web.basic_auth: a block switched on by enabled. Once it
// is on, its username holds no colon, which no client could present
// (validateWebAuth). Switched off, the block is unchecked, as the exporter
// leaves it.
func webBasicAuthRule() map[string]any {
	rule := enabledSwitchRule(reflect.TypeFor[model.ExporterBasicAuth](), "Basic authentication on the exporter's own endpoints. Off until enabled is true; a block that sets any other key must say enabled, true or false. Once enabled, username holds no colon, which ends the username in a Basic credential (RFC 7617).")
	rule["if"] = map[string]any{"properties": map[string]any{"enabled": map[string]any{"const": true}}, "required": []string{"enabled"}}
	rule["then"] = map[string]any{"properties": map[string]any{"username": map[string]any{"not": basicUsernameColon()}}}
	return rule
}

// otlpEndpointPattern is an http or https URL with a host, its scheme in
// any case, as otlpEndpointURL takes it.
const otlpEndpointPattern = "^[hH][tT][tT][pP][sS]?://[^/?#]"

// otlpSignalEndpointRule is otlp.logs.endpoint or otlp.traces.endpoint in
// a block switched on: blanks alone, the key left out, or an http or https
// URL with a host (otlpSignalEndpoint).
func otlpSignalEndpointRule() map[string]any {
	return map[string]any{"type": "string", "pattern": "^(?:[" + schemarule.SurroundingBlank + "]*$|" + otlpEndpointPattern[1:] + ")"}
}

// targetListEntry is an entry of allowed_targets or denied_targets.
func targetListEntry() map[string]any {
	return map[string]any{"minLength": 1, "not": map[string]any{"anyOf": []any{
		map[string]any{"type": "string", "pattern": fetch.OutsideASCIIPattern},
		onlyBlanks(),
	}}}
}

func otlpSchemaRule() map[string]any {
	rule := enabledSwitchRule(reflect.TypeFor[model.OTLPConfig](), "OTLP export of probe results, self-metrics and static targets with export_via_otlp. Off until enabled is true; a block that sets any other key must say enabled, true or false. See docs/OTLP.md.")
	notNegative := map[string]any{"pattern": durationPattern}
	fromZero := map[string]any{"minimum": 0}
	batchBytes := leastSizeRule(model.MinOTLPBatchMaxBytes, "")
	delete(batchBytes, "description")
	rule["if"] = map[string]any{"properties": map[string]any{"enabled": map[string]any{"const": true}}, "required": []string{"enabled"}}
	rule["then"] = map[string]any{"required": []string{"enabled", "endpoint"}, "properties": map[string]any{
		"endpoint":           map[string]any{"type": "string", "pattern": otlpEndpointPattern},
		"timeout":            notNegative,
		"interval":           map[string]any{"pattern": durationPattern, "not": schemarule.LeastDuration(time.Second, true)},
		"compression":        map[string]any{"enum": optionalEnum(model.OTLPCompressions)},
		"max_pending_points": fromZero, "batch_max_size": fromZero,
		"unready_after_failures": map[string]any{"minimum": 0, "maximum": model.MaxOTLPUnreadyAfterFailures},
		"retry_jitter":           map[string]any{"minimum": 0, "maximum": 1},
		"batch_max_bytes":        batchBytes,
		"headers":                map[string]any{"propertyNames": headerNames()},
		"tls":                    clientCertificatePair(),
		"logs":                   otlpLogsOnRule(),
		"traces":                 otlpTracesOnRule(),
		"metric_names":           map[string]any{"enum": optionalEnum(model.OTLPMetricNamings)},
		"scope": map[string]any{"required": []string{"name"}, "properties": map[string]any{
			"name":    map[string]any{"minLength": 1, "pattern": noControlCharacters},
			"version": map[string]any{"pattern": noControlCharacters},
		}},
		"exporter_instance": otlpExporterInstanceOnRule(),
	}}
	return rule
}

// otlpExporterInstanceOnRule is what otlp.exporter_instance is held to when
// the otlp block and it are both switched on, as checkExporterInstance holds
// it: its attribute ("" being the default) is not only blanks and not
// service.name, and neither the attribute nor the value holds a control
// character. Only the exporter refuses an attribute that is a key of
// otlp.resource_attributes or of a static target's resource: a schema
// cannot compare a value with the keys of another setting or of another
// document.
func otlpExporterInstanceOnRule() map[string]any {
	return map[string]any{
		"if": map[string]any{"properties": map[string]any{"enabled": map[string]any{"const": true}}, "required": []string{"enabled"}},
		"then": map[string]any{"properties": map[string]any{
			"attribute": map[string]any{"pattern": noControlCharacters, "not": map[string]any{"anyOf": []any{onlyBlanks(), map[string]any{"const": otlpServiceNameAttribute}}}},
			"value":     map[string]any{"pattern": noControlCharacters},
		}},
	}
}

// noControlCharacters is text without a control character of ASCII, which
// otlp.scope's name and version may not hold (checkOTLPScope).
const noControlCharacters = `^[^\x00-\x1F\x7F]*$`

// otlpLogsOnRule is what otlp.logs is held to when the otlp block and it are
// both switched on, as validateOTLPLogs holds it: its level is one of the
// levels, in any case, or left out; its endpoint, written, is an http or
// https URL; its interval is at least 1s; and its max_pending_records is not
// negative. Switched off, it is unchecked, and
// so is all of it in a switched-off otlp block.
func otlpLogsOnRule() map[string]any {
	var levels []string
	for _, level := range []string{"debug", "info", "warn", "error"} {
		var caseless strings.Builder
		for _, r := range level {
			fmt.Fprintf(&caseless, "[%c%c]", r, unicode.ToUpper(r))
		}
		levels = append(levels, caseless.String())
	}
	return map[string]any{
		"if": map[string]any{"properties": map[string]any{"enabled": map[string]any{"const": true}}, "required": []string{"enabled"}},
		"then": map[string]any{"properties": map[string]any{
			"endpoint":            otlpSignalEndpointRule(),
			"level":               map[string]any{"type": "string", "pattern": "^(|" + strings.Join(levels, "|") + ")$"},
			"interval":            map[string]any{"pattern": durationPattern, "not": schemarule.LeastDuration(time.Second, true)},
			"max_pending_records": map[string]any{"minimum": 0},
		}},
	}
}

// otlpTracesOnRule is what otlp.traces is held to when the otlp block and it
// are both switched on, as validateOTLPTraces holds it: its endpoint,
// written, is an http or https URL; its threshold is at least 1ms, its interval at least 1s, its max_pending_spans and
// max_per_second are not negative, and its sample_ratio is from 0 to 1.
// Switched off, it is unchecked, and so is all of it in a switched-off otlp
// block.
func otlpTracesOnRule() map[string]any {
	return map[string]any{
		"if": map[string]any{"properties": map[string]any{"enabled": map[string]any{"const": true}}, "required": []string{"enabled"}},
		"then": map[string]any{"properties": map[string]any{
			"endpoint":          otlpSignalEndpointRule(),
			"threshold":         map[string]any{"pattern": durationPattern, "not": schemarule.LeastDuration(model.MinOTLPTracesThreshold, true)},
			"interval":          map[string]any{"pattern": durationPattern, "not": schemarule.LeastDuration(time.Second, true)},
			"max_pending_spans": map[string]any{"minimum": 0},
			"sample_ratio":      map[string]any{"minimum": 0, "maximum": 1},
			"max_per_second":    map[string]any{"minimum": 0},
		}},
	}
}

// metricRuleSchemaRule is what the exporter refuses in a metric rule's
// time_format and time_zone that a schema can tell (transform.CheckMetricRuleAt):
// time_zone without time_format, and time_format beside value_map, since
// each of those turns the text into the value. Either key written "" counts
// as left out, to the exporter and so here, like any optional free-text key
// in the configuration. So a time_zone of "" needs no time_format, and a
// time_format of "" is none, beside time_zone and beside value_map.
// dependentRequired and required alone go by whether the key is written,
// whatever its value, so they took time_zone: "" for a zone and
// time_format: "" for a format.
func metricRuleSchemaRule() map[string]any {
	timeFormatBesideValueMap := writtenKey("time_format")
	timeFormatBesideValueMap["required"] = []string{"time_format", "value_map"}
	return map[string]any{
		"if":   writtenKey("time_zone"),
		"then": writtenKey("time_format"),
		"not":  timeFormatBesideValueMap,
		// A histogram block makes a histogram, so its rule is of that type
		// (config.checkHistogramRule).
		"allOf": []any{map[string]any{
			"if":   map[string]any{"required": []string{"histogram"}},
			"then": map[string]any{"required": []string{"type"}, "properties": map[string]any{"type": map[string]any{"const": string(model.HistogramMetricType)}}},
		}},
	}
}

// collectorSchemaRule requires what a collector must have, and a name for
// each of its rules, as the exporter does (validateMetricRule,
// checkPythonRule). This holds for every transform but prometheus, whose
// rules may pass series through under their own names. To both, a name
// written "" is no name, so the rule refuses it, not the key's pattern, and
// only where a name is needed.
//
// A rule of a python collector names a series the script makes, and says
// nothing the script says itself (checkPythonRule): no type, description,
// required or error_mode. Each of its labels names a label of that series to
// cut, so it sets truncate: true and no value (checkPythonRuleLabels). A
// text key written "" is the key left out, there as everywhere. required is
// a boolean and counts when it is written.
//
// A rule's name, a derived entry's name and the names of a rule's labels are
// classic Prometheus names, unless the collector's name_escaping is
// underscores or values, or its metric_name_validation_scheme is utf8. Under
// those, a scrape exports any name escaped and the exporter accepts any
// written name (transform.TakesLabelName). So the patterns of the two keys
// apply where the collector sets neither of those two. A label name that the
// collector's transform.rename_labels renames or remove_labels removes is
// accepted whatever its characters (transform.TakesLabelNameBeforeRenames).
// A schema cannot tell this, since it would have to find the name among the
// keys of one setting or the entries of the other. So the pattern of a
// label's name applies where the collector writes neither of the two. Where
// it writes one, only the exporter refuses a name that neither takes off.
// The two keys are text under every name_escaping, like every key with a
// pattern, by their own type (configSchemaRules). The schemas refuse a name
// that YAML reads as a number or a boolean, and so does the load, which
// reads it from them. Such a name is written in quotes where it is meant,
// such as "404" under values.
//
// A prometheus rule's expression is not only blanks, as the exporter
// refuses one (transform.checkRulePattern): it is a regular expression over
// metric names, like an entry of transform.include. The rule also has a
// name or an expression written with something other than "". With neither,
// nothing says which metrics it is about, and the exporter refuses it
// (checkPrometheusRuleSelects).
func collectorSchemaRule() map[string]any {
	transformIs := func(name string) map[string]any {
		return map[string]any{"properties": map[string]any{"transform": map[string]any{"properties": map[string]any{"type": map[string]any{"const": name}}, "required": []string{"type"}}}, "required": []string{"transform"}}
	}
	rules := func(rule map[string]any) map[string]any {
		return map[string]any{"properties": map[string]any{"metrics": map[string]any{"items": rule}}}
	}
	pythonRule := map[string]any{
		"not":        map[string]any{"anyOf": []any{writtenKey("type"), writtenKey("description"), writtenKey("required"), writtenKey("error_mode"), map[string]any{"required": []string{"histogram"}}}},
		"properties": map[string]any{"labels": map[string]any{"items": map[string]any{"not": writtenKey("value"), "required": []string{"truncate"}, "properties": map[string]any{"truncate": map[string]any{"const": true}}}}},
	}
	prometheusRule := map[string]any{
		"properties": map[string]any{"expression": map[string]any{"not": onlyBlanks()}},
		"anyOf":      []any{writtenKey("name"), writtenKey("expression")},
		"not":        map[string]any{"required": []string{"histogram"}},
	}
	escapesNames := map[string]any{"anyOf": []any{
		map[string]any{"properties": map[string]any{"name_escaping": map[string]any{"enum": []string{transform.NameEscapingUnderscores, transform.NameEscapingValues}}}, "required": []string{"name_escaping"}},
		map[string]any{"properties": map[string]any{"metric_name_validation_scheme": map[string]any{"const": model.NameValidationUTF8}}, "required": []string{"metric_name_validation_scheme"}},
	}}
	classicNames := map[string]any{"properties": map[string]any{
		"name": map[string]any{"type": "string", "pattern": optionalPattern(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)},
	}}
	classicLabelNames := map[string]any{"properties": map[string]any{
		"labels": map[string]any{"items": map[string]any{"properties": map[string]any{"name": map[string]any{"type": "string", "pattern": `^[a-zA-Z_][a-zA-Z0-9_]*$`}}}},
	}}
	takesOffLabels := map[string]any{"properties": map[string]any{"transform": map[string]any{"anyOf": []any{
		map[string]any{"properties": map[string]any{"rename_labels": map[string]any{"minProperties": 1}}, "required": []string{"rename_labels"}},
		map[string]any{"properties": map[string]any{"remove_labels": map[string]any{"minItems": 1}}, "required": []string{"remove_labels"}},
	}}}, "required": []string{"transform"}}
	collector := map[string]any{
		"required":    []string{"name", "request", "transform"},
		"description": "How to reach a kind of target and turn its response into metrics.",
		"if":          map[string]any{"properties": map[string]any{"transform": map[string]any{"properties": map[string]any{"type": map[string]any{"not": map[string]any{"const": "prometheus"}}}}}},
		"then":        rules(writtenKey("name")),
		"allOf": []any{
			map[string]any{"if": transformIs("python"), "then": rules(pythonRule)},
			// A python transform runs its script, which it requires,
			// written with something other than blanks (normalizeFormats).
			map[string]any{"if": transformIs("python"), "then": map[string]any{"properties": map[string]any{"transform": map[string]any{"required": []string{"script"}, "properties": map[string]any{"script": map[string]any{"not": map[string]any{"anyOf": []any{map[string]any{"const": ""}, onlyBlanks()}}}}}}}},
			map[string]any{"if": transformIs("prometheus"), "then": rules(prometheusRule)},
			map[string]any{"if": map[string]any{"not": escapesNames}, "then": rules(classicNames)},
			map[string]any{"if": map[string]any{"not": escapesNames}, "then": map[string]any{"properties": map[string]any{"derived": map[string]any{"items": classicNames}}}},
			map[string]any{"if": map[string]any{"not": map[string]any{"anyOf": []any{escapesNames, takesOffLabels}}}, "then": rules(classicLabelNames)},
		},
	}
	collector["allOf"] = append(collector["allOf"].([]any), chainCollectorRules()...)
	return collector
}

// chainCollectorRules are the rules of a collector with request.then that
// span its keys, as the exporter checks them (fetch.validateChain,
// checkChainAnswer): answer only beside request.then; no
// request.pagination, request.redirect_trusted_hosts or cache.revalidate
// true beside it; and under answer: all, the decoder json or auto.
func chainCollectorRules() []any {
	chained := map[string]any{"properties": map[string]any{"request": map[string]any{"required": []string{"then"}}}, "required": []string{"request"}}
	return []any{
		map[string]any{"if": map[string]any{"not": chained}, "then": map[string]any{"not": map[string]any{"required": []string{"answer"}}}},
		map[string]any{"if": chained, "then": map[string]any{"properties": map[string]any{
			"request": map[string]any{"not": map[string]any{"anyOf": []any{
				map[string]any{"required": []string{"pagination"}},
				map[string]any{"properties": map[string]any{"redirect_trusted_hosts": map[string]any{"minItems": 1}}, "required": []string{"redirect_trusted_hosts"}},
			}}},
			"cache": map[string]any{"properties": map[string]any{"revalidate": map[string]any{"not": map[string]any{"const": true}}}},
		}}},
		map[string]any{
			"if":   map[string]any{"properties": map[string]any{"answer": map[string]any{"const": model.ChainAnswerAll}}, "required": []string{"answer"}},
			"then": map[string]any{"properties": map[string]any{"decoder": map[string]any{"properties": map[string]any{"type": map[string]any{"enum": []string{"auto", "json"}}}}}},
		},
	}
}

// derivedSchemaRule is the rule of a derived entry, as the exporter checks it
// (transform.CheckDerived): a name that is not "", and exactly one of sum,
// difference and ratio. by is allowed only beside sum, which then reads one
// family; without by, a sum reads two or more, and no entry is a histogram.
func derivedSchemaRule() map[string]any {
	required := func(key string) map[string]any { return map[string]any{"required": []string{key}} }
	return map[string]any{
		"required": []string{"name"},
		"allOf":    []any{writtenKey("name")},
		"oneOf":    []any{required("sum"), required("difference"), required("ratio")},
		"if":       required("by"),
		"then":     map[string]any{"required": []string{"sum"}, "properties": map[string]any{"sum": map[string]any{"maxItems": 1}}},
		"else": map[string]any{"properties": map[string]any{
			"sum":  map[string]any{"minItems": 2},
			"type": map[string]any{"not": map[string]any{"const": string(model.HistogramMetricType)}},
		}},
	}
}

// derivedOperandRule is an operand of a derived entry: the name of a family,
// text that is not blanks alone.
func derivedOperandRule() map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "not": onlyBlanks()}
}

// labelSchemaRule is the rule of a label: a name, and exactly one of value
// and expression. Either of those written "" counts as left out, as it does
// to the exporter (validateMetricRule). So a label with expression and
// value: "" reads the response, and one with both "" has neither. A required
// label takes no value_map that maps a value to "", which would leave the
// label off (transform.checkLabelValueMaps).
func labelSchemaRule() map[string]any {
	return map[string]any{
		"required":    []string{"name"},
		"oneOf":       []any{writtenKey("value"), writtenKey("expression")},
		"if":          map[string]any{"properties": map[string]any{"required": map[string]any{"const": true}}, "required": []string{"required"}},
		"then":        map[string]any{"properties": map[string]any{"value_map": map[string]any{"additionalProperties": map[string]any{"not": map[string]any{"const": ""}}}}},
		"description": "Set value for a static label, or expression to read it from the response.",
	}
}

// requestSchemaRule requires type, and for each built request type with a
// rule of its own beyond its keys (fetch.RequestType.SchemaRule), that rule
// when the type is chosen, with what it holds the keys to that another type
// has too (sharedKeyRules).
func requestSchemaRule() map[string]any {
	rule := withCredentialsRule(map[string]any{"required": []string{"type"}, "description": "How the collector reaches its data. See docs/REQUESTS.md, docs/LOCALFILE.md for localfile, docs/GRAPHITE.md for graphite, docs/GRPC.md for grpc, docs/SSHFILE.md for sshfile, docs/SQL.md for sql, docs/DNS.md for dns, docs/TLSCERT.md for tlscert, docs/S3FILE.md for s3file, docs/KUBERNETES.md for kubernetes, docs/REDIS.md for redis, docs/TCP.md for tcp and docs/LDAP.md for ldap."})
	var conditions []any
	add := func(name string, then map[string]any) {
		conditions = append(conditions, map[string]any{
			"if":   map[string]any{"properties": map[string]any{"type": map[string]any{"const": name}}, "required": []string{"type"}},
			"then": then,
		})
	}
	shared := sharedKeyRules("collectors[].request", nil)
	for _, name := range fetch.BuiltRequestTypes() {
		if rt := fetch.RequestTypes[name]; rt.SchemaRule != nil {
			add(name, rt.SchemaRule())
		}
		keys := commonKeyRules(fetch.RequestTypes[name])
		maps.Copy(keys, shared[name])
		if len(keys) > 0 {
			add(name, map[string]any{"properties": keys})
		}
	}
	if len(conditions) > 0 {
		rule["allOf"] = conditions
	}
	return rule
}

// staticTargetsSchemaRules adds, by path, what the StaticTargetFile struct cannot say.
func staticTargetsSchemaRules() map[string]map[string]any {
	return withLoginRules("targets[].request", "http and graphite: replaces the collector's request.login for this target, as its own credential replaces the collector's. See docs/AUTHENTICATION.md#logging-in-to-a-target.", map[string]map[string]any{
		"": {
			"required":    []string{"interval"},
			"description": "Static targets of the exporter, scraped by the exporter itself on their intervals and served together on the static targets endpoint (--web.static-targets-path); a target with export_via_otlp is also delivered over OTLP. Passed with --static-targets.file. See docs/STATIC-TARGETS.md.",
		},
		"interval":            {"not": schemarule.LeastDuration(time.Second, false), "description": "How often a target that sets no interval is scraped, such as 1m. Required; at least 1s."},
		"concurrency":         {"minimum": 0, "description": "How many targets are scraped at once. A target due while all are busy waits for a slot within its interval, and is skipped if none frees. Omit or 0 for the default: twice the scrapes due in a second, and at least 8."},
		"targets":             {"minItems": 1, "description": "The targets. Each is scraped on its own interval with one collector of the configuration."},
		"targets[]":           {"required": []string{"collector"}, "description": "One target: a collector of the configuration, the address it reads, and what this target overrides."},
		"targets[].name":      {"pattern": optionalPattern(targetNameRE.String()), "description": "Unique name, in logs and the static_target label. Defaults to <collector>_<index>."},
		"targets[].collector": {"minLength": 1, "not": onlyBlanks(), "description": "The collector of the configuration that scrapes this target."},
		"targets[].target":    {"description": "What the collector reads: a URL for an http collector, the Graphite server's URL for a graphite one, host:port or a grpc:// or grpcs:// URL of it for a grpc one, a file under request.root for a localfile one, the host, host:port or ssh://host:port for an sshfile one, the bucket or s3://bucket for an s3file one, the database server, host or host:port, for a sql one, or the account identifier for a snowflake one, the name to resolve, or for PTR the address, for a dns one, or host, host:port or [v6]:port for a tlscert one, or host, host:port, [v6]:port or a redis:// or rediss:// URL of one for a redis one, host:port or [v6]:port, the port required, for a tcp one, or host, host:port, [v6]:port or an ldap:// or ldaps:// URL of one for an ldap one. A kubernetes collector takes none: leave it out."},
		"targets[].interval":  {"not": schemarule.LeastDuration(time.Second, true), "description": "How often this target is scraped, whatever Prometheus scrapes the endpoint on and otlp.interval exports on. At least 1s, and no shorter than request.timeout; defaults to the file's interval."},
		"targets[].params": {
			"propertyNames": map[string]any{"pattern": fetch.PathParamName.String()},
			"description":   "Values of the collector's {{param_<name>}} placeholders, as a probe's param_<name> parameters give them. Each must be used by a placeholder. A value may hold clock placeholders, such as {{date@Europe/Sofia}}, which each scrape fills in, and no {{param_...}} one. See docs/STATIC-TARGETS.md#dates-and-times-in-a-parameter.",
		},
		"targets[].labels": {
			"propertyNames": map[string]any{"minLength": 1, "not": map[string]any{"enum": []string{StaticTargetLabel, "job", "instance"}}},
			"description":   "Added to every metric the target produces, without overwriting a label the collector extracted. A label written \"\" is the label left out. static_target is set by the endpoint, and job and instance by Prometheus when it scrapes the endpoint, so none of the three can be used.",
		},
		"targets[].export_via_otlp":                  {"description": "Also deliver this target's results over OTLP, on otlp.interval, besides serving them on the static targets endpoint. Needs otlp.enabled. Defaults to false."},
		"targets[].request":                          withCredentialsRule(map[string]any{"description": "Overrides of the collector's request for this target, as the /probe parameters override it for a probe."}),
		"targets[].request.method":                   {"enum": optionalEnum(fetch.HTTPMethodSpellings()), "description": "Replaces the collector's HTTP method: GET, POST, PUT, PATCH, DELETE or HEAD, in upper case or lower case, and sent in upper case."},
		"targets[].request.path":                     {"description": "Replaces the collector's request.path. It cannot hold {{param_...}} placeholders."},
		"targets[].request.ip_family":                {"enum": fetch.IPFamilies, "description": "http and graphite: replaces the collector's request.ip_family: ip4, ip6, prefer_ip4 or prefer_ip6."},
		"targets[].request.timeout":                  {"description": "How long a scrape of this target may take. At most the target's interval."},
		"targets[].request.targets":                  {"description": "graphite: replaces the collector's request.targets for this target. It cannot hold {{param_...}} placeholders."},
		"targets[].request.from":                     {"description": "graphite: replaces the collector's request.from for this target."},
		"targets[].request.until":                    {"description": "graphite: replaces the collector's request.until for this target."},
		"targets[].request.message":                  {"description": "grpc: replaces the collector's request.message for this target. It cannot hold {{param_...}} placeholders."},
		"targets[].request.headers":                  {"propertyNames": headerNames(), "description": "http and graphite: headers sent to this target, as written, without placeholders. A name is an HTTP token, set once whatever its case, and not Accept-Encoding."},
		"targets[].request.metadata":                 {"propertyNames": map[string]any{"pattern": "^[0-9a-z_.-]+$"}, "description": "grpc: metadata sent besides the collector's; a key of both takes this value. It cannot hold {{param_...}} placeholders."},
		"targets[].request.basic_auth":               basicAuthRule("http, graphite, grpc and jmx: the target's own Basic credential, in place of the collector's: a username and a password, each written here or read from a file. Not with a bearer token."),
		"targets[].request.basic_auth.username":      {"not": basicUsernameColon(), "description": "http, graphite and grpc: the username of the target's own Basic credential. Not with username_file, and not with a colon, which ends the username in the credential (RFC 7617)."},
		"targets[].request.basic_auth.username_file": credentialFileRule("Read the username from this file instead of username, at every request, such as a mounted Secret. An empty file fails the request."),
		"targets[].request.basic_auth.password":      {"description": "The password sent in the Basic credential. Not with password_file."},
		"targets[].request.basic_auth.password_file": credentialFileRule("Read the password from this file instead of password, at every request, such as a mounted Secret. An empty file fails the request."),
		"targets[].request.username":                 {"not": blanksOrPlaceholder(), "description": "sshfile and sql: replaces the collector's request.username for this target. redis: replaces the collector's ACL user for this target, with the target's own password_file, which it requires. snmp: replaces an SNMPv3 collector's user for this target. Neither it nor a credential file key of a target holds {{param_...}} placeholders: they are used as written."},
		"targets[].request.community_file":           {"description": "snmp, of snmp_version 1 or 2: replaces the collector's community_file for this target. No {{param_...}} placeholder."},
		"targets[].request.auth_password_file":       {"description": "snmp, of snmp_version 3 with authNoPriv or authPriv: replaces the collector's auth_password_file for this target, the password of the target's own username or, without one, of the collector's. No {{param_...}} placeholder."},
		"targets[].request.priv_password_file":       {"description": "snmp, of snmp_version 3 with authPriv: replaces the collector's priv_password_file for this target. No {{param_...}} placeholder."},
		"targets[].request.resend_interval":          {"not": schemarule.LeastDuration(10*time.Millisecond, true), "description": "snmp: replaces the collector's resend_interval for this target: how long each request waits for its answer before it is sent again, at least 10ms; 0 keeps the collector's. The scrape as a whole ends at timeout."},
		"targets[].request.resends":                  {"description": "snmp: replaces the collector's resends for this target: how many times a request unanswered is sent again, from 0 to 5."},
		"targets[].request.bind_dn":                  {"not": blanksOrPlaceholder(), "description": "ldap: replaces the collector's bind_dn for this target, with the target's own password_file, which it requires."},
		"targets[].request.tls": {
			"description": "redis, ldap, tcp, sql, grpc, http and graphite: replaces the collector's whole request.tls block for this target, keys it leaves out not being taken from the collector's. Written, even as tls: {}, it asks for TLS, so a target cannot leave out TLS its collector asks for; for http and graphite, whose URL's scheme decides, it is the block every https request of the target's trips is made with, its redirects' and its login's, and is not written beside the target's insecure_skip_verify. A client certificate is cert_file and key_file together. Its values hold no {{param_...}} placeholders. See docs/STATIC-TARGETS.md#credentials-and-tls-of-a-target.",
		},
		"targets[].request.tls.ca_file":                     {"not": placeholder()},
		"targets[].request.tls.cert_file":                   {"not": placeholder()},
		"targets[].request.tls.key_file":                    {"not": placeholder()},
		"targets[].request.tls.server_name":                 {"not": placeholder()},
		"targets[].request.private_key_file":                {"not": blanksOrPlaceholder(), "description": "sshfile: the target's own private key file. A target that sets any of private_key_file, passphrase_file and password_file replaces all three of the collector's with its own. sql, the snowflake driver: the target's own key, which replaces the collector's credential file as password_file does."},
		"targets[].request.passphrase_file":                 {"not": blanksOrPlaceholder(), "description": "sshfile, with the target's private_key_file: the file of its passphrase."},
		"targets[].request.password_file":                   {"not": blanksOrPlaceholder(), "description": "sshfile and sql: the target's own password file; see private_key_file. redis and ldap: replaces the collector's password_file for this target: the password of the target's own username or bind_dn, or, without one, of the collector's."},
		"targets[].request.connections":                     {"not": map[string]any{"required": []string{"max_targets"}}, "description": "sql, and the types with keep_connection but mqtt, which take max_per_target and max_idle_per_target: replaces, key by key, the collector's request.connections for this target; not max_targets, which is the collector's and refused here."},
		"targets[].request.connections.max_per_target":      {"minimum": 0, "description": "The most connections open to this target at once; 0 sets no limit."},
		"targets[].request.connections.max_idle_per_target": {"minimum": 0, "description": "How many connections to this target are kept idle; 0 keeps none."},
		"targets[].request.connections.max_targets":         {"description": "A collector's setting, which a static target cannot set: refused here, whatever its value."},
		"targets[].request.connections.keepalive":           {"description": "sql: how a kept connection to this target is found broken."},
		"targets[].request.connections.idle_timeout":        {"description": "sql: how long an idle connection to this target is kept; 0 keeps it."},
		"targets[].request.connections.max_lifetime":        {"description": "sql: how long a connection to this target is used; 0 uses it as long as it works."},
		"targets[].request.connections.keepalive.interval":  {"not": schemarule.LeastDuration(time.Second, true), "description": "sql: how often a connection to this target is checked; at least 1s, 0 for none."},
		"targets[].request.connections.keepalive.check":     {"enum": optionalEnum(model.SQLKeepaliveChecks), "description": "sql: tcp or ping."},
		"targets[].request.rate_limit":                      {"required": []string{"requests_per_second"}, "description": "http and graphite: replaces the collector's request.rate_limit for this target's requests, which have a limit of their own for each origin they go to, apart from the collector's other targets'. See docs/REQUESTS-PAGINATION.md#rate-limiting."},
		"targets[].request.rate_limit.requests_per_second":  {"exclusiveMinimum": 0, "description": "Required. The requests a second on average, greater than 0."},
		"targets[].request.rate_limit.burst":                {"minimum": 1, "description": "How many requests may be sent at once after a pause. 1 when left out."},
		"targets[].request.accept_status":                   acceptStatusSchema("http and graphite: replaces the collector's request.accept_status for this target; [any] alone accepts every status from 100 to 599."),
		"targets[].request.accept_codes":                    {"items": map[string]any{"type": "string", "pattern": grpcCodePattern}, "description": "grpc: replaces the collector's request.accept_codes for this target."},
		"targets[].request.retry.attempts":                  {"maximum": fetch.MaxRetryAttempts, "description": "Replaces the collector's request.retry.attempts for this target: from 0 to 10."},
		"targets[].request.retry.max_backoff":               {"description": "Replaces the collector's request.retry.max_backoff for this target."},
		"targets[].request.retry.attempt_timeout":           {"description": "Replaces the collector's request.retry.attempt_timeout for this target."},
		"targets[].request.retry.codes":                     {"items": map[string]any{"type": "string", "pattern": grpcCodePattern}, "description": "grpc: replaces the collector's request.retry.codes for this target."},
		"targets[].request.retry.statuses":                  {"items": map[string]any{"type": []string{"integer", "string"}, "minimum": 100, "maximum": 599, "pattern": "^[1-5][xX][xX]$|^[1-5][0-9][0-9]$"}, "description": "http and graphite: replaces the collector's request.retry.statuses for this target."},
		"targets[].request.retry":                           {"description": "Each key set replaces the collector's request.retry key for this target; each left out keeps the collector's."},
		"targets[].request.retry.retry_after":               {"description": "http and graphite: replaces the collector's request.retry.retry_after for this target."},
		"targets[].request.retry.non_idempotent":            {"description": "Retry a request whose method is not idempotent, such as POST, which sending again may repeat."},
		"targets[].otlp":                                    {"description": "The OTLP resource this target's metrics are exported under, over the exporter-wide otlp settings. Only with export_via_otlp: true."},
		"targets[].otlp.labels_as_resource":                 {"uniqueItems": true, "description": "Labels of the target's labels that its resource carries as attributes in place of the target's data points, each named once. Not one its resource has as an attribute already, from otlp.resource_attributes here or exporter-wide; that, and a name that is not among the target's labels, the exporter checks. See docs/OTLP.md#static-target-labels-as-resource-attributes."},
		"targets[].otlp.instance_id":                        {"description": "Give the target's resource the attribute service.instance.id, the target's name, so every target is a resource of its own. Not beside a service.instance.id of otlp.resource_attributes. Defaults to false."},
		"targets[].shard_key":                               {"description": "For the target allocator (pue-allocator): what it hashes to choose the replica that scrapes this target, in place of the target's name, so targets with one key share a replica. The exporter itself ignores it. See docs/ALLOCATOR.md."},
	})
}

// withLoginRules adds to rules those of the login block under request, for a
// collector or a static target, as the exporter checks it
// (fetch.validateLogin). type and url are required. For json: exactly one of
// token, token_header and token_cookie, and field_files. For oauth2:
// client_secret_file and exactly one of client_id and client_id_file. No key
// of the other kind, and neither header nor prefix beside token_cookie. To
// both, "" is a key left out (writtenKey), except for prefix, where "" means
// the token is sent alone.
func withLoginRules(request, description string, rules map[string]map[string]any) map[string]map[string]any {
	kind := func(name string) map[string]any {
		return map[string]any{"properties": map[string]any{"type": map[string]any{"const": name}}, "required": []string{"type"}}
	}
	none := func(keys ...string) map[string]any {
		var written []any
		for _, key := range keys {
			written = append(written, writtenKey(key))
		}
		return map[string]any{"not": map[string]any{"anyOf": written}}
	}
	oneOf := func(keys ...string) map[string]any {
		var written []any
		for _, key := range keys {
			written = append(written, writtenKey(key))
		}
		return map[string]any{"oneOf": written}
	}
	login := request + ".login"
	rules[login] = map[string]any{
		"description": description,
		"allOf": []any{
			writtenKey("type"),
			// A steps login sends each step to its own url.
			map[string]any{"if": kind("steps"), "then": map[string]any{"allOf": []any{
				writtenKey("token"), map[string]any{"required": []string{"steps"}, "properties": map[string]any{"steps": map[string]any{"minItems": 1}}},
				none("url", "fields", "field_files", "token_header", "token_cookie", "client_id", "client_id_file", "client_secret_file", "grant_type", "refresh_token_file", "scopes", "endpoint_params", "auth_style", "signing_key_file", "issuer", "subject", "audience", "key_id", "claims", "lifetime", "exchange"),
				map[string]any{"not": map[string]any{"allOf": []any{writtenKey("expires_in"), writtenKey("expires_at")}}},
				// keep and refresh_steps go together.
				map[string]any{"if": writtenKey("refresh_steps"), "then": writtenKey("keep"), "else": none("keep")},
			}}, "else": map[string]any{"allOf": []any{writtenKey("url"), none("steps", "refresh_steps", "values", "secret_files", "expires_at", "keep")}}},
			map[string]any{"if": kind("json"), "then": map[string]any{"allOf": []any{oneOf("token", "token_header", "token_cookie"), map[string]any{"required": []string{"field_files"}, "properties": map[string]any{"field_files": map[string]any{"minProperties": 1}}}, none("keep_file", "client_id", "client_id_file", "client_secret_file", "grant_type", "refresh_token_file", "scopes", "endpoint_params", "auth_style", "signing_key_file", "issuer", "subject", "audience", "key_id", "claims", "lifetime", "exchange")}}},
			// A jwt login signs with its key, and reads the token as a
			// json login's answer is read, from the body alone.
			map[string]any{"if": kind("jwt"), "then": map[string]any{"allOf": []any{writtenKey("signing_key_file"), none("fields", "field_files", "token_header", "token_cookie", "client_id", "client_id_file", "client_secret_file", "grant_type", "refresh_token_file", "endpoint_params", "auth_style", "keep_file")}}},
			map[string]any{"if": kind("oauth2"), "then": map[string]any{"allOf": []any{oneOf("client_id", "client_id_file"), none("fields", "field_files", "token", "token_header", "token_cookie", "expires_in", "signing_key_file", "issuer", "subject", "audience", "key_id", "claims", "lifetime", "exchange"),
				// The refresh token grant sends the refresh token from its
				// file. A public client of that grant has no secret and sends
				// its id as a parameter. The client credentials grant
				// (grant_type left out) sends the secret and no refresh
				// token.
				map[string]any{
					"if":   map[string]any{"properties": map[string]any{"grant_type": map[string]any{"const": "refresh_token"}}, "required": []string{"grant_type"}},
					"then": map[string]any{"allOf": []any{writtenKey("refresh_token_file"), map[string]any{"if": none("client_secret_file"), "then": map[string]any{"not": map[string]any{"properties": map[string]any{"auth_style": map[string]any{"const": "header"}}, "required": []string{"auth_style"}}}}}},
					"else": map[string]any{"allOf": []any{writtenKey("client_secret_file"), none("refresh_token_file", "keep_file")}},
				}}}},
			// prefix written "" is a prefix of nothing, not one left out.
			map[string]any{"if": writtenKey("token_cookie"), "then": map[string]any{"allOf": []any{none("header"), map[string]any{"not": map[string]any{"required": []string{"prefix"}}}}}},
		},
	}
	for _, steps := range []string{"steps", "refresh_steps"} {
		step := login + "." + steps + "[]"
		rules[step] = map[string]any{"required": []string{"url"}, "allOf": []any{writtenKey("url"), map[string]any{"not": map[string]any{"required": []string{"form", "json"}}}}}
		for key, rule := range map[string]map[string]any{
			"url":                    {"pattern": `^([A-Za-z][A-Za-z0-9+.-]*:|/([^/]|$))`, "description": "Required. Where the step is sent: an absolute http or https URL, or a path from the root resolved against the target's scheme, host and port, as login.url is. Without placeholders: a value the step sends goes in its query."},
			"method":                 {"enum": optionalEnum([]string{"GET", "POST", "PUT", "PATCH"}), "description": "GET, or POST when the step sends form or json, when left out."},
			"query":                  {"description": "Parameters added to the url's query, their values holding {{login.<name>}} as need be."},
			"headers":                {"description": "Headers sent, such as User-Agent or Accept, their values holding {{login.<name>}} as need be. Not Host, Content-Type, Content-Length, Transfer-Encoding, Connection, Cookie or Accept-Encoding, which the step sets, nor Authorization with oauth1."},
			"form":                   {"description": "The fields of a form body, sent as application/x-www-form-urlencoded. Not with json."},
			"json":                   {"description": "The members of a JSON object body, each text. Not with form."},
			"oauth1":                 {"required": []string{"consumer_key", "consumer_secret"}, "description": "Signs the step with OAuth 1.0a's HMAC-SHA1 (RFC 5849), in its Authorization header. See docs/AUTHENTICATION.md#signing-a-step-with-oauth-10a."},
			"oauth1.consumer_key":    {"minLength": 1, "description": "The consumer's key, or {{login.<name>}}."},
			"oauth1.consumer_secret": {"minLength": 1, "description": "The consumer's secret, or {{login.<name>}}, best a secret_files value."},
			"oauth1.token":           {"description": "The token the step is signed with, such as {{login.oauth_token}}; with token_secret."},
			"oauth1.token_secret":    {"description": "The token's secret; with token."},
			"status":                 {"description": "The statuses that answer the step when it succeeds: 2xx when left out. A redirect, which a login never follows, is read when listed, such as [302], its Location with a header extract."},
			"status[]":               {"type": "integer", "minimum": 100, "maximum": 599},
			"extract":                {"propertyNames": map[string]any{"pattern": `^[A-Za-z_][A-Za-z0-9_]*$`}, "description": "The values the step reads from its answer, by name, each from exactly one of regex, json, form, header and cookie. The last step reads the token."},
			"extract.*":              {"minProperties": 1, "maxProperties": 1},
			"extract.*.regex":        {"description": "A regular expression on the body: its first group, or the whole match without one."},
			"extract.*.json":         {"description": "A jq expression on the body read as JSON, giving text or a number."},
			"extract.*.form":         {"description": "A field of the body read as a form, as an OAuth 1.0a token endpoint answers."},
			"extract.*.header":       {"description": "A header of the answer."},
			"extract.*.cookie":       {"description": "A cookie the answer sets; its Max-Age or Expires is the value's expiry."},
		} {
			rules[step+"."+key] = rule
		}
	}
	for key, rule := range map[string]map[string]any{
		"type":               {"enum": model.LoginTypes, "description": "Required. json: post a JSON object of fields and field_files to url and read the token from the answer. oauth2: ask the token endpoint url for a token with the client credentials grant (RFC 6749 section 4.4), or the refresh token grant (section 6) with grant_type: refresh_token. steps: make the requests of steps in order, one cookie jar between them, each reading values of its answer that the steps after it send, one of them the token. See docs/AUTHENTICATION.md#a-login-of-several-steps."},
		"url":                {"pattern": `^([A-Za-z][A-Za-z0-9+.-]*:|/([^/]|$))`, "description": "Required, but for steps, whose steps each have one. Where the login is sent: an absolute http or https URL, the same for every target, or a path from the root such as /api/login, resolved against the target's scheme, host and port alone, so each target is logged in to; a path relative to the target's is refused. Of a scheme allowed_schemes allows, held to allowed_targets and denied_targets; without credentials, a fragment or placeholders. A login follows no redirect."},
		"fields":             {"description": "json: members of the JSON object posted, as written: for what is no secret, such as a tenant."},
		"field_files":        {"description": "json: members of the JSON object posted, each read from its file at every login, such as {username: /var/run/secrets/login/username, password: /var/run/secrets/login/password}. Required: at least one. A field is in fields or here, not both."},
		"token":              {"description": "json: the jq expression of the token in the answer's JSON body, such as .access_token, with $status and $headers as in a rule. Exactly one of token, token_header and token_cookie. steps: required, the name of the value that is the token, which a step reads."},
		"token_header":       {"pattern": optionalPattern("^[" + headerNameChars + "]+$"), "description": "json: the header of the answer that holds the token, such as X-Subject-Token."},
		"token_cookie":       {"pattern": optionalPattern("^[" + headerNameChars + "]+$"), "description": "json: the cookie the answer sets that is the session, such as JSESSIONID; it is sent back in the Cookie header, and its Max-Age or Expires is its lifetime."},
		"expires_in":         {"description": "json: the jq expression of the token's lifetime in seconds in the answer's body, such as .expires_in; null when the answer does not say. steps: the name of the value that is the token's lifetime in seconds. Left out, or null, the token's own expiry, as its cookie or its JWT exp claim says it, then ttl, applies."},
		"expires_at":         {"description": "steps: the name of the value that is when the token expires: seconds or milliseconds since 1970, RFC 3339 or an HTTP date. Not with expires_in."},
		"relogin_on":         {"description": "The statuses of the target's answer, 4xx, that drop the token it was sent and send the request again, once, with a new login's: [401] when left out. Such as [401, 403], for a target that answers an expired session 403. The list replaces 401."},
		"relogin_on[]":       {"type": "integer", "minimum": 400, "maximum": 499},
		"values":             {"propertyNames": map[string]any{"pattern": `^[A-Za-z_][A-Za-z0-9_]*$`}, "description": "steps: values the steps send as {{login.<name>}}, as written: for what is no secret, such as a user name or an app's client id."},
		"secret_files":       {"propertyNames": map[string]any{"pattern": `^[A-Za-z_][A-Za-z0-9_]*$`}, "description": "steps: values the steps send as {{login.<name>}}, each read from its file at every login, such as {password: /var/run/secrets/site/password}. A name is in values or here, not both."},
		"steps":              {"description": "steps: required, the requests of a whole login, made in order, at most 16. Each step's query, headers, form, json and oauth1 values may hold {{login.<name>}}, a value given or read by a step before it."},
		"refresh_steps":      {"description": "steps: the requests that make a new token of the values kept (keep), as a long-lived token traded for a short-lived one: made in place of steps while the values kept last, and steps made when they fail. With keep."},
		"keep":               {"description": "steps: the values of steps that refresh_steps send, each with how long it is used, such as {refresh_token: 720h}; 0 for as long as refresh_steps succeed with it. A value's cookie or JWT expiry shortens it. With refresh_steps."},
		"keep_file":          {"pattern": optionalPattern("^/"), "description": "oauth2 with grant_type: refresh_token: an absolute path the refresh token the endpoint answers in place of the one sent is written to, so a restart sends it, not the spent one of refresh_token_file. steps: an absolute path the token and the values kept are written to after each login, readable by the exporter's user alone, and read at each login, so that a restart, or another exporter sharing the file, makes no login while they last. Its directory must exist and be writable, such as a volume of its own. It holds secrets."},
		"client_id":          {"description": "oauth2: the client's id. Exactly one of client_id and client_id_file."},
		"client_id_file":     {"description": "oauth2: the file holding the client's id, read at every login."},
		"client_secret_file": {"description": "oauth2: the file holding the client's secret, read at every login. Required with the client credentials grant; with refresh_token, left out for a public client, which sends its id as a form parameter."},
		"grant_type":         {"enum": optionalEnum(model.LoginGrantTypes), "description": "oauth2: client_credentials, the default, for a service's own access, or refresh_token, to act on a user's account with the refresh token of refresh_token_file, which the user's consent gave once, such as Gmail's API's. See docs/AUTHENTICATION.md#a-users-refresh-token."},
		"refresh_token_file": {"description": "oauth2, with grant_type: refresh_token: required. The file holding the refresh token, read at every login; one the endpoint answers in its place is used until the file changes."},
		"scopes":             {"description": "oauth2: the scopes asked for, sent as the scope parameter. jwt: the scopes asked for, the JWT's scope claim."},
		"scopes[]":           {"type": "string", "pattern": `^[^\s"\\]+$`},
		"endpoint_params":    {"propertyNames": map[string]any{"minLength": 1, "not": map[string]any{"enum": []string{"grant_type", "scope", "client_id", "client_secret", "refresh_token"}}}, "description": "oauth2: further parameters of the token request, such as audience or resource. Not grant_type, scope, client_id, client_secret or refresh_token, which the grant sets."},
		"auth_style":         {"enum": optionalEnum(model.LoginAuthStyles), "description": "oauth2: how the client's id and secret are sent: header, as a Basic credential, the default, or params, as parameters of the form."},
		"signing_key_file":   {"description": "jwt: required. The file of the private key the JWT is signed with, read at every login: a PEM key, RSA (RS256), elliptic curve P-256 or P-384 (ES256, ES384) or Ed25519 (EdDSA), or the JSON key file of a Google service account, whose client_email and private_key_id are the issuer and the key's id unless the login says its own."},
		"issuer":             {"description": "jwt: who the JWT is from, its iss claim: a service account's address, an app's id. Required unless the key file is a service account's JSON key."},
		"subject":            {"description": "jwt: who the JWT is about, its sub claim, such as the user a service account acts for; none when left out."},
		"audience":           {"description": "jwt: whom the JWT is meant for, its aud claim; the login's url when left out, as RFC 7523 has it."},
		"key_id":             {"description": "jwt: the kid of the JWT's header, which tells the endpoint which of the issuer's keys signed it."},
		"claims":             {"propertyNames": map[string]any{"minLength": 1, "not": map[string]any{"enum": []string{"iss", "sub", "aud", "iat", "exp", "scope"}}}, "description": "jwt: further claims of the JWT, each text; not those the login sets itself."},
		"lifetime":           {"description": "jwt: how long the JWT is valid, at most 1h; 5m when left out. It is not the lifetime of the token the endpoint answers, which the answer, or ttl, says."},
		"exchange":           {"enum": optionalEnum(model.LoginExchanges), "description": "jwt: how the JWT is handed to url: form, the default, as the assertion of a JWT bearer grant (RFC 7523), answered as an OAuth 2.0 token is; or bearer, as the request's own credential, Authorization: Bearer, with no body, as a GitHub App asks for an installation's token."},
		"ttl":                {"description": "How long a token is used when the answer does not say: no expires_in, an oauth2 answer without expires_in, a cookie without Max-Age or Expires, a token_header. Left out, such a token is used until the target answers 401."},
		"header":             {"pattern": optionalPattern("^[" + headerNameChars + "]+$"), "description": "The header the token is sent in, Authorization when left out. Its name reads as a credential's — it has auth, token, key, session or the like in it — so that what shows a request's headers withholds it. Not with token_cookie, whose cookie is sent in Cookie."},
		"prefix":             {"description": "What the token is sent after: \"Bearer \" in Authorization and nothing in another header when left out; \"\" sends the token alone. Not with token_cookie."},
		"tls":                {"description": "The login's own tls settings, for a login server whose certificate the collector's request.tls does not verify; left out, request.tls. Never what a probe or a static target changes of request.tls."},
	} {
		rules[login+"."+key] = rule
	}
	return rules
}

// csvCommentRefused are the characters checkCSVComment refuses as
// decoder.csv.comment, the delimiter aside: a double quote, the replacement
// character, and every character that is white space or a control
// character.
func csvCommentRefused() []string {
	refused := []string{`"`, "\uFFFD"}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			refused = append(refused, string(r))
		}
	}
	return refused
}
