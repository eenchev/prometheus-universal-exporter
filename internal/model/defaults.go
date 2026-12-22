package model

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// A file of many similar collectors repeats the same limits, retries and
// target policies in each. A top-level defaults block, in the configuration
// and in each collector file, writes them once for the collectors of that
// file. YAML merge keys cannot do this. A key written beside <<: replaces
// the merged one whole, so a collector that sets one limit of a merged
// limits block loses the others. A merge also brings in whole blocks, not
// the keys nested in them.
//
// The keys defaults may set are listed here (DefaultsKeys); they are not
// every key of a collector. Each is a setting that is the same for
// collectors of different request types and decoders, so one block can
// serve a whole file. The load gives each collector of the file every key of
// the block that it does not write itself, key by key at every depth. A
// collector that writes limits.max_metrics keeps the defaults' other limits.
// A list, such as request.allowed_targets, is one key and is replaced whole,
// never joined with the collector's.

// CollectorDefaults is the defaults block of a configuration file or of a
// collector file.
type CollectorDefaults struct {
	Request        DefaultsRequest       `yaml:"request"`
	Limits         Limits                `yaml:"limits"`
	ErrorHandling  ErrorHandling         `yaml:"error_handling"`
	FailureBackoff *FailureBackoffConfig `yaml:"failure_backoff"`
	Cache          CacheConfig           `yaml:"cache"`
	// Keys are the keys the block sets (DefaultableKeys), by their paths
	// in a collector, in the order the file has them, which is the order
	// they are given to a collector in.
	Keys []string `yaml:"-"`
}

// DefaultsRequest is the request block of defaults: the keys of a
// collector's request block that defaults may set.
type DefaultsRequest struct {
	TLS              TLSConfig   `yaml:"tls"`
	Retry            RetryConfig `yaml:"retry"`
	MaxResponseBytes ByteSize    `yaml:"max_response_bytes"`
	AllowedTargets   []string    `yaml:"allowed_targets"`
	DeniedTargets    []string    `yaml:"denied_targets"`
	// ProxyURL, ProxyBasicAuthFile and ProxyResolve are taken by the
	// collectors whose request type takes them, http and graphite among
	// them. The proxy depends more on
	// where the exporter runs than on what a collector asks, and a file of
	// collectors behind one proxy names it once.
	ProxyURL           string              `yaml:"proxy_url"`
	ProxyBasicAuthFile *ProxyBasicAuthFile `yaml:"proxy_basic_auth_file"`
	ProxyResolve       string              `yaml:"proxy_resolve"`
}

// DefaultsKeys are the keys defaults may set, as blocks of a collector and
// keys of its request block: every key of each.
var DefaultsKeys = []string{"request.tls", "request.retry", "request.max_response_bytes", "request.allowed_targets", "request.denied_targets", "request.proxy_url", "request.proxy_basic_auth_file", "request.proxy_resolve", "limits", "error_handling", "failure_backoff", "cache"}

// defaultsBlocks are the blocks of a collector defaults may set keys of, and
// defaultsRequestKeys the keys of its request block.
var (
	defaultsBlocks      = []string{"request", "limits", "error_handling", "failure_backoff", "cache"}
	defaultsRequestKeys = []string{"tls", "retry", "max_response_bytes", "allowed_targets", "denied_targets", "proxy_url", "proxy_basic_auth_file", "proxy_resolve"}
)

// UnmarshalYAML reads a defaults block. A key defaults may not set is
// refused by name, whether it is a key of a collector or of nothing. The
// file's decoder does not look into a type that decodes itself, so the keys
// of its blocks are checked here as it would check them. Each block is
// decoded on its own. So the error of a block that checks its own keys (tls,
// cache, failure_backoff), which may end the decoding of everything around
// it, loses none of the others. Every problem is reported in file order.
func (d *CollectorDefaults) UnmarshalYAML(n *yaml.Node) error {
	type plain CollectorDefaults
	n = resolveAlias(n)
	if n.Kind != yaml.MappingNode {
		return notAMapping(n, "model.CollectorDefaults")
	}
	var problems []keyProblem
	refuse := func(key *yaml.Node, path string, known bool) {
		why := fmt.Sprintf("unknown key %q in defaults", path)
		if known {
			why = "defaults cannot set " + path
		}
		problems = append(problems, keyProblem{key.Line, key.Column, fmt.Sprintf("line %d: %s; defaults set the keys of %s", key.Line, why, AndList(DefaultsKeys))})
	}
	seen := map[string]bool{}
	var out plain
	blocks := reflect.ValueOf(&out).Elem()
	collector := reflect.TypeFor[Collector]()
	for _, entry := range MappingEntries(n) {
		block := KeyName(entry.Key)
		if !slices.Contains(defaultsBlocks, block) {
			_, known := fieldByKey(reflect.New(collector).Elem(), block)
			refuse(entry.Key, block, known && block != "-")
			continue
		}
		switch block {
		case "request":
			if value := resolveAlias(entry.Value); value != nil && value.Kind == yaml.MappingNode {
				view := reflect.New(RequestViewType()).Elem()
				for _, inner := range MappingEntries(value) {
					key := KeyName(inner.Key)
					if !slices.Contains(defaultsRequestKeys, key) {
						_, known := fieldByKey(view, key)
						refuse(inner.Key, "request."+key, known && key != "-")
						continue
					}
					if key == "proxy_basic_auth_file" {
						problems = append(problems, unknownKeys(inner.Value, reflect.TypeFor[ProxyBasicAuthFile](), "model.ProxyBasicAuthFile")...)
					}
				}
			}
		case "limits":
			problems = append(problems, unknownKeys(entry.Value, reflect.TypeFor[Limits](), "model.Limits")...)
		case "error_handling":
			problems = append(problems, unknownKeys(entry.Value, reflect.TypeFor[ErrorHandling](), "model.ErrorHandling")...)
		}
		// Each value of the block is decoded on its own, so a message
		// the decoder gives with only its line is placed at its key
		// (placedDecodeProblems). On a line with several, it is reported
		// where the file has it, not where the block's mapping begins.
		field, _ := fieldByKey(blocks, block)
		for _, problem := range placedDecodeProblems(entry.Value, field.Type(), keyAt{"", entry.Key.Line, entry.Key.Column}) {
			seen[problem.message] = true
			problems = append(problems, problem)
		}
	}
	// The block decoded whole is what the collectors take; what it finds
	// that no block on its own did, a key written twice, is reported too.
	for _, message := range errorMessages(n.Decode(&out)) {
		if !seen[message] {
			problems = append(problems, placedProblem(n, message))
		}
	}
	if len(problems) > 0 {
		sortProblems(problems)
		messages := make([]string, 0, len(problems))
		for _, problem := range problems {
			messages = append(messages, problem.message)
		}
		return &yaml.TypeError{Errors: messages}
	}
	*d = CollectorDefaults(out)
	d.Keys = DefaultableKeys(n)
	return nil
}

// errorMessages are the messages of a decoding error: each of a
// *yaml.TypeError's, or the error's own.
func errorMessages(err error) []string {
	if typeErr, ok := err.(*yaml.TypeError); ok { //nolint:errorlint // the decoder's own, as it returns it
		return typeErr.Errors
	}
	if err != nil {
		return []string{err.Error()}
	}
	return nil
}

// linePrefix is the line a decoding message starts by naming.
var linePrefix = regexp.MustCompile(`^line (\d+):`)

// placedProblem is a message of decoding value, placed at the line it names,
// and on value's own line at value's column, so it sorts among the keys
// refused around it.
func placedProblem(value *yaml.Node, message string) keyProblem {
	value = resolveAlias(value)
	line, column := value.Line, value.Column
	if m := linePrefix.FindStringSubmatch(message); m != nil {
		if named, err := strconv.Atoi(m[1]); err == nil && named != line {
			line, column = named, 0
		}
	}
	return keyProblem{line, column, message}
}

// WholeBlocks are the blocks defaults may set whose writing, even empty, is
// a setting of its own beside their keys: TLS spoken, a retry written (which
// gcpmonitoring, retrying unless told otherwise, takes for none), a backoff
// with its defaults. Each is a key of its own (DefaultableKeys), which a
// collector given it from defaults is marked by (ApplyTo), and a block of
// defaults that applies to no collector is refused as a whole, its keys with
// it (config.applyDefaults).
var WholeBlocks = []string{"request.tls", "request.retry", "failure_backoff"}

// DefaultableKeys returns the keys that a collector or a defaults block,
// written as the mapping n, sets among those defaults may set. They are
// given by path, in the order the decoder reads them (DecodedEntries): the
// keys of each block, such as limits.max_metrics, and each of WholeBlocks
// written, itself before its keys. A key written "" is left out (leftOut).
// The keys of a block within a block, request.retry.budget, are each a key
// of their own, as the docs say a collector takes the block's keys at every
// depth.
func DefaultableKeys(n *yaml.Node) []string {
	var keys []string
	var inner func(path string, n *yaml.Node)
	inner = func(path string, n *yaml.Node) {
		for _, entry := range DecodedEntries(n) {
			key := KeyName(entry.Key)
			switch {
			case key == "" || leftOut(entry.Value):
			case path+"."+key == "request.retry.budget" && resolveAlias(entry.Value).Kind == yaml.MappingNode:
				inner(path+"."+key, entry.Value)
			default:
				keys = append(keys, path+"."+key)
			}
		}
	}
	block := func(path string, n *yaml.Node) {
		if slices.Contains(WholeBlocks, path) {
			keys = append(keys, path)
		}
		inner(path, n)
	}
	for _, entry := range DecodedEntries(n) {
		switch name := KeyName(entry.Key); name {
		case "limits", "error_handling", "cache", "failure_backoff":
			block(name, entry.Value)
		case "request":
			for _, field := range DecodedEntries(entry.Value) {
				switch key := KeyName(field.Key); key {
				case "tls", "retry":
					block("request."+key, field.Value)
				case "max_response_bytes", "allowed_targets", "denied_targets", "proxy_url", "proxy_basic_auth_file", "proxy_resolve":
					if !leftOut(field.Value) {
						keys = append(keys, "request."+key)
					}
				}
			}
		}
	}
	return keys
}

// leftOut says whether a written value means the key is left out. That is
// "", which an optional key takes as left out. So a collector that writes an
// error policy "" takes the defaults' policy, and a policy "" in defaults
// gives none.
func leftOut(value *yaml.Node) bool {
	value = resolveAlias(value)
	return value != nil && value.Kind == yaml.ScalarNode && value.ShortTag() == stringTag && value.Value == ""
}

// ApplyTo gives x a copy of the value of each key of the block (Keys) that x
// does not write itself and that applies says applies to it, and returns
// those keys. written is what x writes: the DefaultableKeys of its mapping.
// A key of the request block given to x joins its Order after the keys x
// writes. So of several keys the validation refuses, it names one x writes
// first, and the others in the block's order.
func (d *CollectorDefaults) ApplyTo(x *Collector, written []string, applies func(key string) bool) []string {
	var given []string
	from := reflect.ValueOf(d).Elem()
	to := reflect.ValueOf(x).Elem()
	for _, key := range d.Keys {
		if slices.Contains(written, key) || !applies(key) {
			continue
		}
		path := strings.Split(key, ".")
		switch {
		case key == "failure_backoff":
			if x.FailureBackoff == nil {
				x.FailureBackoff = &FailureBackoffConfig{}
			}
		case slices.Contains(WholeBlocks, key):
			// The block is marked written, as a collector's own is.
			pathValue(to, path).FieldByName("Set").SetBool(true)
		default:
			pathValue(to, path).Set(copyValue(pathValue(from, path)))
		}
		given = append(given, key)
		if rest, ok := strings.CutPrefix(key, "request."); ok {
			top, _, _ := strings.Cut(rest, ".")
			for _, order := range []string{top, rest} {
				if !slices.Contains(x.Request.Order, order) {
					x.Request.Order = append(x.Request.Order, order)
				}
			}
		}
	}
	return given
}

// pathValue is the field of v at the path of yaml keys, making each nil
// pointer on the way to it, so the field can be set.
func pathValue(v reflect.Value, path []string) reflect.Value {
	for _, key := range path {
		for v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		field, ok := fieldByKey(v, key)
		if !ok {
			panic("model: no key " + strings.Join(path, ".") + " in " + v.Type().String())
		}
		v = field
	}
	return v
}

// copyValue is a copy of v that shares no list or pointer with it, so a
// collector that changes a value it was given, as the validation fills in
// and normalises them, changes no other collector's.
func copyValue(v reflect.Value) reflect.Value {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return v
		}
		out := reflect.New(v.Type().Elem())
		out.Elem().Set(copyValue(v.Elem()))
		return out
	case reflect.Slice:
		if v.IsNil() {
			return v
		}
		out := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		for i := 0; i < v.Len(); i++ {
			out.Index(i).Set(copyValue(v.Index(i)))
		}
		return out
	}
	return v
}

// RequestKeyRefused says whether a request block of the type refuses the
// key, given by path (retry.codes for codes in retry), as one the type does
// not take (RequestKeys.Refuses). It is false for a type the build does not
// have; the validation refuses the block for that.
func RequestKeyRefused(requestType, key string) bool {
	refuses := currentRequestLayout().refuses
	return refuses != nil && refuses(requestType, key)
}
