package config

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// schemaBaseURL is where the published schemas live, for editors to fetch:
// the configs directory of the repository's main branch.
const schemaBaseURL = "https://raw.githubusercontent.com/eenchev/prometheus-universal-exporter/main/configs/"

// configSchemaID is where the published configuration schema lives.
const configSchemaID = schemaBaseURL + "config.schema.json"

// configSchema describes the configuration file as JSON Schema (draft
// 2020-12) for editors. With the yaml-language-server modeline at the top of
// a configuration, VS Code and other editors complete keys, show
// descriptions, and flag unknown keys and bad values as you type.
//
// It is generated from the Config struct by reflection, so a key added to the
// configuration appears in the schema without anyone remembering to add it.
// configSchemaRules adds what the struct cannot express: allowed values,
// patterns, required keys and descriptions. configs/config.schema.json in the
// repository is this function's output for a default build. It is printed by
// --config.schema and written by make schemas, and a test fails when the two
// differ.
//
// The schema describes the canonical spelling, and the exporter accepts the
// words a key holds only in that spelling, so the two agree on them:
// request.type, the error policies and the other keys of a few words in lower
// case, and request.method in upper or lower case. Startup validation remains
// the authority on what is valid. It also checks what a schema cannot, such
// as whether expressions compile. The request types listed are the ones this
// binary was built with.
func configSchema() map[string]any {
	schema := schemaFor(reflect.TypeFor[model.Config](), "", configSchemaRules())
	schema["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	schema["$id"] = configSchemaID
	allowExtensionKeys(schema)
	schema["title"] = "prometheus-universal-exporter configuration"
	return schema
}

// collectorFileSchemaID is where the published collector file schema lives.
const collectorFileSchemaID = schemaBaseURL + "collector-file.schema.json"

// collectorFileSchema describes a collector file (collectorfiles.go): a
// collectors list, required and non-empty, defaults, and no other key. The collectors
// are described exactly as in the configuration schema, from the same rules.
func collectorFileSchema() map[string]any {
	schema := schemaFor(reflect.TypeFor[collectorFile](), "", configSchemaRules())
	delete(schema, "anyOf")
	schema["required"] = []string{collectorFileKey}
	collectors := schema["properties"].(map[string]any)[collectorFileKey].(map[string]any)
	collectors["minItems"] = 1
	schema["description"] = "A collector file of the exporter, listed under collector_files in the configuration. It holds collectors and the defaults they take, and nothing else. See docs/CONFIGURATION-FILES.md#collector-files."
	schema["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	schema["$id"] = collectorFileSchemaID
	allowExtensionKeys(schema)
	schema["title"] = "prometheus-universal-exporter collector file"
	return schema
}

// SchemaJSON renders the schema with sorted keys and a trailing newline,
// so the committed file and a fresh render compare byte for byte.
func SchemaJSON() ([]byte, error) {
	return renderSchema(configSchema())
}

// CollectorFileSchemaJSON renders the collector file schema the same way.
func CollectorFileSchemaJSON() ([]byte, error) {
	return renderSchema(collectorFileSchema())
}

// staticTargetsSchemaID is where the published static target file schema lives.
const staticTargetsSchemaID = schemaBaseURL + "static-targets.schema.json"

// staticTargetsSchema describes the static target file (--static-targets-file).
// It is generated from the StaticTargetFile struct, as configSchema is from
// Config, and staticTargetsSchemaRules adds what the struct cannot express.
// configs/static-targets.schema.json is its output, printed by
// --static-targets-file-schema, and a test fails when the two differ. As with
// the configuration, startup validation remains the authority. It also checks
// the targets against the collectors they name.
func staticTargetsSchema() map[string]any {
	schema := schemaFor(reflect.TypeFor[model.StaticTargetFile](), "", staticTargetsSchemaRules())
	properties := schema["properties"].(map[string]any)
	target := properties["targets"].(map[string]any)["items"].(map[string]any)
	entries := discoveredTargetsSchema(target)
	properties[DiscoveredTargetsKey] = entries
	if discovery.Rules != nil {
		entries["items"] = WithRules(entries["items"].(map[string]any), false, false, []string{"discovery"})
		properties[ObserversKey] = exporterObserversSchema()
	}
	// targets, or discovered_targets, or both.
	delete(properties["targets"].(map[string]any), "minItems")
	schema["anyOf"] = []any{
		map[string]any{"required": []string{"targets"}, "properties": map[string]any{"targets": map[string]any{"minItems": 1}}},
		map[string]any{"required": []string{DiscoveredTargetsKey}},
	}
	schema["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	schema["$id"] = staticTargetsSchemaID
	allowExtensionKeys(schema)
	schema["title"] = "prometheus-universal-exporter static target file"
	return schema
}

// StaticTargetsSchemaJSON renders the static target file schema the same way.
func StaticTargetsSchemaJSON() ([]byte, error) {
	return renderSchema(staticTargetsSchema())
}

// The target allocator (internal/allocator) reads its own files beside the
// exporter's: a static target file with discovered_targets, and a probe
// targets file. The code below describes them, so their schemas are made,
// rendered and published the same way as the exporter's.

// SchemaID is where the published schema of file, in configs, lives.
func SchemaID(file string) string {
	return schemaBaseURL + file
}

// SchemaOf describes t as the exporter's schemas describe their types, with
// rules adding, by path, what the type cannot say.
func SchemaOf(t reflect.Type, rules map[string]map[string]any) map[string]any {
	return schemaFor(t, "", rules)
}

// StaticTargetsSchema is the static target file's schema, made anew at each
// call, so the caller may change it.
func StaticTargetsSchema() map[string]any {
	return staticTargetsSchema()
}

// AllowExtensionKeys lets a document's top level hold x- keys of its own,
// as every file of the exporter's may.
func AllowExtensionKeys(schema map[string]any) {
	allowExtensionKeys(schema)
}

// RenderSchema renders a schema as the exporter's are rendered.
func RenderSchema(schema map[string]any) ([]byte, error) {
	return renderSchema(schema)
}

// OptionalPattern is the pattern of a key that may also be written "", the
// key left out (optionalPattern).
func OptionalPattern(pattern string) string {
	return optionalPattern(pattern)
}

// OptionalEnum is the values of a key that may also be written "", the key
// left out (optionalEnum).
func OptionalEnum(values []string) []string {
	return optionalEnum(values)
}

// allowExtensionKeys lets a document's top level hold x- keys of its own, for
// YAML anchors (yamlerrors.go), whatever they contain.
func allowExtensionKeys(schema map[string]any) {
	schema["patternProperties"] = map[string]any{"^x-.+": map[string]any{"description": "The file's own, ignored by the exporter: a place for YAML anchors (&name) the rest of the file reuses with aliases (*name) and merge keys (<<: *name)."}}
}

func renderSchema(schema map[string]any) ([]byte, error) {
	out, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

var (
	durationType   = reflect.TypeFor[model.Duration]()
	byteSizeType   = reflect.TypeFor[model.ByteSize]()
	metricTypeType = reflect.TypeFor[model.MetricType]()
	tlsConfigType  = reflect.TypeFor[model.TLSConfig]()
)

// unpairedTLSPaths are the tls blocks that are not held to a client
// certificate with its key (clientCertificatePair) in every case:
//   - a defaults block's, because a collector may take one of its two files
//     and write the other;
//   - a collector's, which the file around it holds to the rule
//     (collectorTLSPairRule);
//   - the otlp block's, which is held to it once the block is switched on.
var unpairedTLSPaths = []string{"defaults.request.tls", "collectors[].request.tls", "otlp.tls"}

// A duration is written as time.ParseDuration reads it: a bare 0 or a
// sequence of decimal numbers with units, each number with a digit before or
// after its point, and a sign before it. No key takes a negative duration.
// So durationPattern, the pattern of a duration key, accepts a - only before
// a zero (such as -0s, which equals zero) and a + before any duration, as the
// exporter does. An editor then flags timeout: -5s, which the exporter
// refuses at load.
//
// A key with a minimum, such as the least interval, checks a duration of one
// part against it with a not of its own (fetch.SchemaLeastDuration). A
// pattern cannot check a duration of several parts against a minimum, or
// tell that a duration is too long to hold (2562048h, which the exporter
// refuses as no duration). This is documented with the schemas
// (docs/CONFIGURATION.md). signedDurationPattern matches any duration,
// negative ones too: what a switched-off block holds, unchecked.
//
// A pattern applies only to text, and YAML reads an unquoted 0 as a number.
// The exporter reads a duration from the scalar as written, whatever YAML
// takes it for. So 0, +0 and -0 are zero, and every other number has no unit
// and is not a duration: timeout: 30 is refused, not read as 30 of anything.
// durationSchema therefore accepts the text and also the whole number 0, but
// no other number. It cannot tell how that zero was written: 0.0 and 00 are
// the number 0 to a schema but not a duration to the exporter.
const (
	durationNumber        = `([0-9]+(\.[0-9]*)?|\.[0-9]+)`
	durationZero          = `(0+(\.0*)?|\.0+)`
	durationUnit          = `(ns|us|µs|μs|ms|s|m|h)`
	durationPattern       = `^(\+?(0|(` + durationNumber + durationUnit + `)+)|-(0|(` + durationZero + durationUnit + `)+))$`
	signedDurationPattern = `^[-+]?(0|(` + durationNumber + durationUnit + `)+)$`
)

// durationSchema is the one description every duration key has: text that
// durationPattern takes, or the number 0. A rule of a key may give it another
// pattern, as the otlp block's does, and leaves the number as it is.
func durationSchema() map[string]any {
	return map[string]any{"type": []string{"string", "integer"}, "pattern": durationPattern, "minimum": 0, "maximum": 0, "description": "A duration such as 500ms, 30s or 5m. Zero may be written 0, the one number that needs no unit."}
}

// An optional key that takes one of a set of values, or text matching a
// pattern, counts to the exporter as left out when it is written "":
// name_escaping: "" is the default, like leaving name_escaping out. The
// schemas say the same, each in one form, so an editor does not flag what
// the exporter accepts. grpcCodePattern is what an entry of retry.codes and
// accept_codes takes: the name of a gRPC status code other than OK, in any
// case, with or without blanks around it, as the exporter matches it.
var grpcCodePattern = fetch.SchemaCaselessOneOf(model.GRPCCodeNames[1:]...)

// optionalEnum is the values and "", and optionalPattern the pattern or
// nothing at all. A key the exporter requires, such as transform.type, has
// neither: written "", it is as missing as left out, to both.
// optionalEnum is fetch.SchemaOptionalEnum.
func optionalEnum(values []string) []string { return fetch.SchemaOptionalEnum(values) }

// optionalPattern is fetch.SchemaOptionalPattern.
func optionalPattern(pattern string) string { return fetch.SchemaOptionalPattern(pattern) }

// writtenKey is the rule that an object has the key and that it is not ""
// (fetch.SchemaWrittenKey).
func writtenKey(key string) map[string]any { return fetch.SchemaWrittenKey(key) }

// surroundingBlank is the class of the characters strings.TrimSpace takes
// off a text (fetch.SchemaSurroundingBlank).
const surroundingBlank = fetch.SchemaSurroundingBlank

// valueMapKeys is what the exporter refuses as a key of a value_map, for a
// metric rule and a label alike (transform.checkValueRules): the empty key,
// and a key with blanks around it, since a value is looked up without them
// and would never be found. To a schema, "*" is a key like any other. A
// schema cannot see a key written twice, or one that YAML reads as no key
// at all (null, ~): a validator is handed the mapping YAML made of them.
func valueMapKeys() map[string]any {
	return map[string]any{"minLength": 1, "pattern": "^([^" + surroundingBlank + "]([\\s\\S]*[^" + surroundingBlank + "])?)?$"}
}

// onlyBlanks is text of one or more blanks and nothing else, which a label's
// expression may not be (validateMetricRule). It goes under not, so the key
// keeps the types it takes (among them an unquoted 1 for a capture group),
// and "" still means the key is left out (fetch.SchemaOnlyBlanks).
func onlyBlanks() map[string]any { return fetch.SchemaOnlyBlanks() }

// placeholder is the rule of a value holding a {{param_...}} placeholder,
// for a key a static target writes out in full.
func placeholder() map[string]any {
	return map[string]any{"type": "string", "pattern": `\{\{`}
}

// blanksOrPlaceholder is onlyBlanks, or text containing {{. A static
// target's account and credential files may be neither, because a
// placeholder there is used as written (sql's checkSQLTargetRequest and
// sshclient's CheckTargetAccount).
func blanksOrPlaceholder() map[string]any {
	return map[string]any{"anyOf": []any{onlyBlanks(), placeholder()}}
}

// headerNameChars are the characters of a header name, an HTTP token
// (RFC 9110), as a regular expression class; httpguts.ValidHeaderFieldName,
// which the exporter asks, takes these and no others.
const headerNameChars = fetch.SchemaHeaderNameChars

// caseless is a regular expression of text matched without regard to case
// (fetch.SchemaCaseless).
func caseless(text string) string { return fetch.SchemaCaseless(text) }

// headerNames is what the exporter accepts as a name in request.headers (of
// a collector or a static target) and in otlp.headers
// (fetch.checkHeaderNames): an HTTP token that is not Accept-Encoding, in
// any case, since the exporter sets that one itself. Only the exporter
// refuses two names that are one header in different case: a schema sees
// each name on its own.
func headerNames() map[string]any { return fetch.SchemaHeaderNames() }

// forwardHeaderEntry is what the exporter accepts as an entry of
// request.forward_headers (fetch.checkForwardHeaders): a header name, with or
// without blanks around it (a probe's forwarding trims them), that is not
// one of the headers a probe never forwards, in any case. It is text, like
// every key with a pattern: both refuse an entry that YAML reads as a number
// or a boolean, and the exporter says to quote it.
func forwardHeaderEntry() map[string]any {
	never := []string{caseless(fetch.UnforwardablePrefix) + "[" + headerNameChars + "]*"}
	for _, name := range fetch.UnforwardableHeaderNames() {
		never = append(never, caseless(name))
	}
	blanks := "[" + surroundingBlank + "]*"
	return map[string]any{
		"pattern": "^" + blanks + "[" + headerNameChars + "]+" + blanks + "$",
		"not":     map[string]any{"type": "string", "pattern": "^" + blanks + "(" + strings.Join(never, "|") + ")" + blanks + "$"},
	}
}

// queryNames is what the exporter takes as a name of request.query
// (fetch.checkQueryNames): one of at least a character, none of them a
// control character. Any other is sent escaped.
func queryNames() map[string]any { return fetch.SchemaQueryNames() }

// leastResponseRule is the rule of request.max_response_bytes and
// limits.max_response_bytes. Besides the rule for every size, the value is
// 0 (the default) or at least config.MinResponseBytes, as in the exporter
// (leastSizeRule).
func leastResponseRule(description string) map[string]any {
	return leastSizeRule(MinResponseBytes, description+" A size: a whole number of bytes, or a number with a unit such as 512KiB, 10MB or 1.5GiB, under 2^63 bytes. At least 1KiB, since a limit under it is one whose unit was left out; 0, like the key left out, is the default. The range is checked by the exporter when the configuration loads.")
}

// leastSizeRule is the rule of a size that is 0 (the default) or at least
// least bytes. Written as a number, it is checked by its minimum. Written as
// text, in quotes or with a unit, it is checked by a not of the text below
// least (fetch.SchemaLeastSize).
func leastSizeRule(least int64, description string) map[string]any {
	return map[string]any{
		"anyOf":       []any{map[string]any{"const": 0}, map[string]any{"minimum": least}},
		"not":         fetch.SchemaLeastSize(least),
		"description": description,
	}
}

// collectorTLSPairRule is the rule of a file of collectors (the
// configuration or a collector file): each collector's request.tls writes a
// client certificate with its key, or neither. The exception is the one of
// the two files that the file's defaults write: a collector takes that one
// from them (model.CollectorDefaults.ApplyTo) and writes the other itself.
// When the defaults write one of the two and a collector writes neither, the
// schema cannot tell whether the collector's request type takes tls, and so
// the defaults. Refusing that is left to the exporter.
func collectorTLSPairRule() []any {
	var rules []any
	for _, pair := range [][2]string{{"cert_file", "key_file"}, {"key_file", "cert_file"}} {
		written, needed := pair[0], pair[1]
		inDefaults := map[string]any{"required": []string{"defaults"}, "properties": map[string]any{"defaults": map[string]any{
			"required": []string{"request"}, "properties": map[string]any{"request": map[string]any{
				"required": []string{"tls"}, "properties": map[string]any{"tls": writtenKey(needed)},
			}},
		}}}
		rules = append(rules, map[string]any{
			"if": map[string]any{"not": inDefaults},
			"then": map[string]any{"properties": map[string]any{"collectors": map[string]any{"items": map[string]any{"properties": map[string]any{"request": map[string]any{"properties": map[string]any{
				"tls": map[string]any{"if": writtenKey(written), "then": writtenKey(needed)},
			}}}}}}},
		})
	}
	return rules
}

// credentialsRule is what the exporter refuses in a request's credentials,
// for a collector and a static target (fetch.validateCredentials,
// validateStaticTargets), and which the schemas accepted: bearer_token
// beside bearer_token_file, basic_auth beside basic_auth_file, either of
// those beside a bearer token, and a basic_auth_file without a username or a
// password file written with something other than blanks. To both, a token
// written "" is no token, and a basic_auth block counts if written at all.
func credentialsRule() map[string]any {
	basic := map[string]any{"anyOf": []any{map[string]any{"required": []string{"basic_auth"}}, map[string]any{"required": []string{"basic_auth_file"}}}}
	bearer := map[string]any{"anyOf": []any{writtenKey("bearer_token"), writtenKey("bearer_token_file")}}
	return map[string]any{"not": map[string]any{"anyOf": []any{
		map[string]any{"allOf": []any{writtenKey("bearer_token"), writtenKey("bearer_token_file")}},
		map[string]any{"required": []string{"basic_auth", "basic_auth_file"}},
		map[string]any{"allOf": []any{basic, bearer}},
	}}}
}

// withCredentialsRule is rule with credentialsRule's beside what it says.
func withCredentialsRule(rule map[string]any) map[string]any {
	maps.Copy(rule, credentialsRule())
	return rule
}

// basicAuthFileRule is a basic_auth_file block's: both files named, each
// with something other than blanks. The rule is under allOf, so that the
// keys keep the types the struct gives them.
func basicAuthFileRule(description string) map[string]any {
	named := map[string]any{"not": map[string]any{"anyOf": []any{map[string]any{"const": ""}, onlyBlanks()}}}
	return map[string]any{
		"required":    []string{"username", "password"},
		"allOf":       []any{map[string]any{"properties": map[string]any{"username": named, "password": named}}},
		"description": description,
	}
}

// positiveDuration is what a duration that must be more than zero refuses,
// under not, such as failure_backoff.initial: zero, written in any way, and
// one part under a nanosecond, which is the zero the exporter reads it as.
func positiveDuration() map[string]any {
	return fetch.SchemaLeastDuration(time.Nanosecond, false)
}

// acceptStatusSchema describes request.accept_status of a collector or a
// static target: statuses from 100 to 599 and classes such as 2xx, written
// as numbers or text, or fetch.AcceptAnyStatus as the only entry. The load
// refuses fetch.AcceptAnyStatus beside another entry
// (normalizeAcceptedStatuses). retry.statuses takes only statuses and
// classes, because retrying "any" would retry what accept_status accepts.
func acceptStatusSchema(description string) map[string]any {
	return map[string]any{
		"items": map[string]any{"type": []string{"integer", "string"}, "minimum": 100, "maximum": 599, "pattern": "^[1-5][xX][xX]$|^[1-5][0-9][0-9]$|^" + fetch.AcceptAnyStatus + "$"},
		// "any" alone, or a list without it.
		"anyOf":       []any{map[string]any{"maxItems": 1}, map[string]any{"items": map[string]any{"not": map[string]any{"const": fetch.AcceptAnyStatus}}}},
		"description": description,
	}
}

// clientCertificatePair is the rule of a tls block that the exporter holds
// to a client certificate with its key, or neither (fetch.CheckClientTLSKeys
// and the request types' checks): cert_file and key_file are both written or
// neither is, and "" counts as a file left out. A defaults block is not held
// to it, since a collector that takes one of the two from it may write the
// other itself.
func clientCertificatePair() map[string]any {
	return map[string]any{"allOf": []any{
		map[string]any{"if": writtenKey("cert_file"), "then": writtenKey("key_file")},
		map[string]any{"if": writtenKey("key_file"), "then": writtenKey("cert_file")},
	}}
}

// filterEntry is what an entry of transform.include or transform.exclude may
// not be: the empty string, and blanks alone. The key keeps the types it
// takes, as a label's expression does under onlyBlanks: an unquoted 1 is the
// pattern it spells.
func filterEntry() map[string]any {
	return map[string]any{"minLength": 1, "not": onlyBlanks()}
}

// OTLPSchema is the configuration schema's otlp block, made anew at each
// call: the Target Allocator's self-metrics file holds one
// (allocator.SelfMetricsSchemaJSON).
func OTLPSchema() map[string]any {
	return configSchema()["properties"].(map[string]any)["otlp"].(map[string]any)
}
