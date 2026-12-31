package jmx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The jmx request type reads a JVM's MBeans through Jolokia, the agent
// that serves JMX over HTTP as JSON: what jmx_exporter reads, from a JVM
// that runs the Jolokia agent (or an application that embeds it, such as
// ActiveMQ), with nothing to run
// beside the JVM and nothing but the standard library. JMX's own remote
// connector, RMI, carries Java serialization, which the exporter does not
// speak.
//
//	request:
//	  type: jmx
//	  mbeans:
//	    - mbean: java.lang:type=*
//	    - mbean: kafka.server:type=BrokerTopicMetrics,*
//	      attributes: [Count, OneMinuteRate]
//
// The probe's target is the agent's base URL, http://host:8778, as an http
// collector's target is; request.path, /jolokia/ by default, is added to
// it. A scrape is one POST of a bulk request: Jolokia's version, then a
// read of each entry of request.mbeans, every MBean the pattern matches
// with every attribute, or those listed. Everything about the connection
// (authentication, TLS, retries, the response limit, the proxy) comes from
// http, since it is the same request.
//
// The answer is a JSON document of the MBeans read, their attributes as
// Jolokia gives them, and each number or boolean among them as a sample
// (jmxDocument). With request.format jmx_exporter, it is instead the
// samples as Prometheus text, named as jmx_exporter names them without
// rules (exposition.go), for the prometheus decoder and transform.

// JMXConfig is a jmx collector's own request keys: the MBeans read. What
// the answer is, request.format, is a key of the common part, which
// gcpmonitoring takes too.
type JMXConfig struct {
	MBeans []JMXMBean `yaml:"mbeans"`
}

// JMXMBean is an entry of request.mbeans: an ObjectName or a pattern of
// them, and the attributes read of each, all when left out.
type JMXMBean struct {
	MBean      string   `yaml:"mbean"`
	Attributes []string `yaml:"attributes"`
}

// jmxRequest is a jmx collector's own keys.
func jmxRequest(c *model.Collector) JMXConfig {
	own, _ := c.Request.Own.(JMXConfig)
	return own
}

const (
	jmxDefaultPath = "/jolokia/"
	// The values of request.format.
	formatDocument    = "document"
	formatJMXExporter = "jmx_exporter"
	// jmxMaxEntries bounds request.mbeans and an entry's attributes,
	// jmxMaxMBeans the MBeans an answer may hold and jmxMaxDepth how deep
	// an attribute's values are read for samples.
	jmxMaxEntries    = 100
	jmxMaxAttributes = 1000
	jmxMaxMBeans     = 10_000
	jmxMaxDepth      = 16
	// jmxMaxCollection is how many entries of an array or a map Jolokia is
	// asked to give at most, as its maxCollectionSize. The MBeans a pattern
	// matches are such a map too, which it cuts without saying so: one more
	// than jmxMaxMBeans, so that an answer it cut is refused.
	jmxMaxCollection = jmxMaxMBeans + 1
)

var jmxFormats = []string{formatDocument, formatJMXExporter}

// jmxDefaultMBeans is what a collector without request.mbeans reads: every
// MBean, as jmx_exporter does without includeObjectNames.
var jmxDefaultMBeans = []JMXMBean{{MBean: "*:*"}}

// jmxObjectName is what the schema holds an ObjectName to: a domain, a
// colon, and a property list with a key=value or a pattern's *.
// checkObjectName holds it to JMX's grammar.
var jmxObjectName = regexp.MustCompile(`^[^:\x00-\x1f]*:[^\x00-\x1f]*[=*][^\x00-\x1f]*$`)

// checkObjectName says why name is no ObjectName or pattern as JMX reads
// one (javax.management.ObjectName), "" when it is one: no control
// character; a domain without a colon; then a property list, *, or
// key=value properties separated by commas, the last of which may be *; a
// key not empty and without any of ,=:*?, each key once; a value quoted,
// a backslash escaping the character after it, or unquoted, without any
// of ,=:", and with * and ? a pattern. Jolokia refuses a whole bulk
// request for one name it cannot read, so each is checked at load.
func checkObjectName(name string) string {
	_, list, found := strings.Cut(name, ":")
	switch {
	case model.HasControl(name):
		return "it has a control character"
	case !found:
		return "it has no colon between its domain and its properties"
	case list == "":
		return "it has no properties"
	case list == "*":
		return ""
	}
	keys := map[string]bool{}
	for list != "" {
		if list == "*" {
			return ""
		}
		key, rest, found := strings.Cut(list, "=")
		switch {
		case !found:
			return fmt.Sprintf("its property %q has no =", list)
		case key == "" || strings.ContainsAny(key, ",=:*?"):
			return fmt.Sprintf("its property key %q is empty or has one of ,=:*?", key)
		case keys[key]:
			return fmt.Sprintf("it has the key %s twice", key)
		}
		keys[key] = true
		end := strings.IndexByte(rest, ',')
		if strings.HasPrefix(rest, `"`) {
			end = quotedEnd(rest)
			if end < 0 {
				return fmt.Sprintf("the value of %s is a quote that is never closed", key)
			}
			if end < len(rest) && rest[end] != ',' {
				return fmt.Sprintf("the value of %s has text after its closing quote", key)
			}
		} else if end < 0 {
			end = len(rest)
		}
		value := rest[:end]
		if !strings.HasPrefix(value, `"`) && strings.ContainsAny(value, `=:"`) {
			return fmt.Sprintf("the value of %s has one of =:\"; quote it", key)
		}
		if end == len(rest) {
			return ""
		}
		list = rest[end+1:]
		if list == "" {
			return "it ends with a comma"
		}
	}
	return ""
}

// isPattern says whether name, which checkObjectName takes, is a pattern:
// it has a * or a ? but one a backslash escapes, as a quoted value may
// hold, which stands for itself.
func isPattern(name string) bool {
	for i := 0; i < len(name); i++ {
		switch name[i] {
		case '\\':
			i++
		case '*', '?':
			return true
		}
	}
	return false
}

// canonicalName is name with its properties sorted, by which two spellings
// of an ObjectName are the same MBean's.
func canonicalName(name string) string {
	domain, properties := parseObjectName(name)
	list := make([]string, len(properties))
	for i, p := range properties {
		list[i] = p.Key + "=" + p.Value
	}
	slices.Sort(list)
	return domain + ":" + strings.Join(list, ",")
}

// quotedEnd is where the quoted value that begins value ends, after its
// closing quote, or -1 when it does not close; a backslash escapes the
// character after it.
func quotedEnd(value string) int {
	for i := 1; i < len(value); i++ {
		switch value[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return -1
}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:     fetch.RequestTypeJMX,
		Counters: []fetch.TypeCounter{fetch.ResponsesCounter, {Suffix: "mbeans_read_total", Help: "MBeans the agent answered for this collector's reads."}, {Suffix: "unread_attributes_total", Help: "Attributes of those MBeans the agent could not read, left out of the document."}},
		Fields: []string{
			"path", "headers", "format",
			"basic_auth", "bearer_token", "bearer_token_file",
			"tls", "retry",
			"follow_redirects", "enable_http2", "new_connection", "ip_family",
			"allowed_targets", "denied_targets", "rate_limit",
			"proxy_url", "proxy_basic_auth", "proxy_resolve",
		},
		Config:   JMXConfig{},
		KeyRules: jmxKeyRules,
		Overrides: []string{
			"path", "timeout", "insecure_skip_verify",
			"follow_redirects", "enable_http2", "new_connection", "ip_family",
			"header_", fetch.PathParamPrefix,
		},
		TargetFields: []string{
			"path", "timeout", "insecure_skip_verify",
			"follow_redirects", "enable_http2", "new_connection", "ip_family", "retry", "headers",
			"basic_auth", "bearer_token", "bearer_token_file",
			"rate_limit", "tls",
		},
		Requester: jmxRequester{},
		URLPath:   true,
		MethodBody: func(c *model.Collector) (method, body string) {
			return http.MethodPost, jmxBody(jmxRequest(c))
		},
		JSONDocument: func(c *model.Collector) string {
			if c.Request.Format == formatJMXExporter {
				return ""
			}
			return "the JSON document a jmx collector makes of the MBeans it reads"
		},
		PromTextAnswer: func(c *model.Collector) string {
			if c.Request.Format == formatJMXExporter {
				return "request.format jmx_exporter"
			}
			return ""
		},
		CheckOverride:      fetch.HTTP.CheckIPFamilyOverride,
		CheckTargetRequest: func(_ *model.Collector, t *model.StaticTarget) error { return fetch.HTTP.CheckTargetTLS(t) },
		CheckFiles:         fetch.HTTP.CheckFiles,
		TargetHint:         func(*model.Collector) (string, string) { return "Jolokia URL", "http://host:8778" },
		AnswerHint:         "Paste what the exporter makes of the agent's answer, as the Response of a run shows it: the JSON document, or, with format jmx_exporter, the Prometheus text",
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, fmt.Sprintf("its request.path (%q), its header values or its label values", c.Request.Path))
		},
	})
}

// jmxRequester is the jmx request type's Requester. Its target is a URL
// (URLTarget).
type jmxRequester struct{ fetch.URLTarget }

// Validate checks a jmx collector's request and fills in its defaults: the
// MBeans, every one when left out; the format, document; the path,
// /jolokia/; and http's rules for the connection.
func (jmxRequester) Validate(c *model.Collector) error {
	r := jmxRequest(c)
	if r.MBeans == nil {
		r.MBeans = jmxDefaultMBeans
	}
	if c.Request.Format == "" {
		c.Request.Format = formatDocument
	}
	switch {
	case len(r.MBeans) == 0:
		return errors.New("request.mbeans is empty; list the MBeans to read, such as - mbean: java.lang:type=*, or leave it out for every MBean")
	case len(r.MBeans) > jmxMaxEntries:
		return fmt.Errorf("request.mbeans has %d entries, more than %d", len(r.MBeans), jmxMaxEntries)
	case !slices.Contains(jmxFormats, c.Request.Format):
		return fmt.Errorf("request.format is %q; want document or jmx_exporter", c.Request.Format)
	case c.Request.Format == formatJMXExporter && c.Decoder.Type != "" && c.Decoder.Type != "auto" && c.Decoder.Type != "prometheus":
		return fmt.Errorf("decodes with %s, but request.format jmx_exporter answers Prometheus text; leave decoder.type out, or set prometheus", c.Decoder.Type)
	}
	for i, entry := range r.MBeans {
		where := fmt.Sprintf("request.mbeans[%d]", i)
		if why := checkObjectName(entry.MBean); why != "" {
			return fmt.Errorf("%s.mbean %q is no ObjectName: %s; write domain:key=value, or a pattern such as java.lang:type=* or kafka.server:*", where, entry.MBean, why)
		}
		switch {
		case fetch.HasPathParams(entry.MBean):
			return fmt.Errorf("%s.mbean has a placeholder; the MBeans are read as written", where)
		case len(entry.Attributes) > jmxMaxAttributes:
			return fmt.Errorf("%s.attributes has %d names, more than %d", where, len(entry.Attributes), jmxMaxAttributes)
		case entry.Attributes != nil && len(entry.Attributes) == 0:
			return fmt.Errorf("%s.attributes is empty; list the attributes to read, or leave it out for all of them", where)
		}
		for j, attribute := range entry.Attributes {
			if strings.TrimSpace(attribute) == "" || strings.ContainsFunc(attribute, func(r rune) bool { return r < 0x20 }) {
				return fmt.Errorf("%s.attributes[%d] %q is no attribute's name", where, j, attribute)
			}
			if slices.Contains(entry.Attributes[:j], attribute) {
				return fmt.Errorf("%s.attributes lists %s twice", where, attribute)
			}
		}
	}
	if c.Request.Path == "" {
		c.Request.Path = jmxDefaultPath
	}
	c.Request.Own = r
	return fetch.HTTP.ValidateRequest(c)
}

// CheckTarget checks a jmx collector's target, as an http collector's.
func (jmxRequester) CheckTarget(c *model.Collector, target string, static bool) error {
	return fetch.HTTP.CheckTarget(c, target, static)
}

// jmxKeyRules is what the configuration schema says of the type's own keys.
func jmxKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"mbeans":              {"minItems": 1, "maxItems": jmxMaxEntries, "description": "jmx: the MBeans read, each an ObjectName or a pattern of them, such as java.lang:type=* or kafka.server:*, with the attributes read of each, all when left out; every MBean (*:*) when the key is left out. See docs/JMX.md#a-collector."},
		"mbeans[].mbean":      {"pattern": jmxObjectName.String(), "description": "An ObjectName, domain:key=value,..., or a pattern of them, with * and ? in the domain, a property list ending in ,* or * in a value."},
		"mbeans[].attributes": {"minItems": 1, "maxItems": jmxMaxAttributes, "uniqueItems": true, "items": map[string]any{"type": "string", "minLength": 1}, "description": "The attributes read of each MBean the entry matches; every attribute when left out."},
	}
}

// jmxReadConfig are the processing parameters of every read: an attribute
// that fails is left out rather than failing the read; names keep their
// properties in the order they were registered in, which jmx_exporter's
// names follow; no stack trace comes back; and an array or a map gives at
// most jmxMaxCollection entries.
var jmxReadConfig = map[string]any{
	"ignoreErrors":       true,
	"canonicalNaming":    false,
	"includeStackTrace":  false,
	"serializeException": false,
	"maxCollectionSize":  jmxMaxCollection,
}

// jmxBody is the bulk request of a scrape: the agent's version, then a
// read of each entry of request.mbeans.
func jmxBody(r JMXConfig) string {
	requests := []map[string]any{{"type": "version"}}
	for _, entry := range r.MBeans {
		read := map[string]any{"type": "read", "mbean": entry.MBean, "config": jmxReadConfig}
		if entry.Attributes != nil {
			read["attribute"] = entry.Attributes
		}
		requests = append(requests, read)
	}
	body, _ := json.Marshal(requests)
	return string(body)
}

// Fetch performs one request of a jmx collector: the bulk request over
// HTTP, its answer read into the document or jmx_exporter's text.
func (jmxRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	resp, err := fetch.FetchOverHTTP(ctx, target, c, overrides, forwarded)
	if err != nil {
		return nil, err
	}
	if !fetch.AcceptedStatus(c, overrides, resp.StatusCode) {
		return resp, nil // failed by its status, as an http request's is
	}
	r := jmxRequest(c)
	if err := fetch.RoomToDecode(ctx, len(resp.Body)); err != nil {
		return nil, err
	}
	doc, err := readJolokia(resp.Body, r)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", jmxRequester{}.Display(target), err)
	}
	doc.DurationSeconds = time.Since(start).Seconds()
	fetch.CountType(ctx, "mbeans_read_total", "", uint64(len(doc.MBeans)))
	fetch.CountType(ctx, "unread_attributes_total", "", uint64(max(doc.UnreadAttributes, 0)))
	if c.Request.Format == formatJMXExporter {
		resp.Body = jmxExposition(doc)
		resp.Headers = http.Header{"Content-Type": {fetch.PromTextContentType}}
		return resp, nil
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	resp.Body = body
	resp.Headers = http.Header{"Content-Type": {"application/json"}}
	return resp, nil
}

// jmxDocument is what a scrape found, as the transforms read it.
type jmxDocument struct {
	// Agent is Jolokia's version answer: agent, protocol and info, its
	// configuration left out.
	Agent  map[string]any `json:"agent"`
	MBeans []jmxMBeanDoc  `json:"mbeans"`
	// Samples are the numbers and booleans among the MBeans' attributes,
	// each with where it was found.
	Samples []jmxSample `json:"samples"`
	Errors  []string    `json:"errors"`
	// UnreadAttributes counts the attributes the agent could not read,
	// which each MBean's unread names.
	UnreadAttributes int     `json:"unread_attributes"`
	DurationSeconds  float64 `json:"duration_seconds"`
}

// jmxMBeanDoc is an MBean and its attributes as Jolokia gave them.
type jmxMBeanDoc struct {
	Name   string `json:"name"`
	Domain string `json:"domain"`
	// Properties are its key properties in the order of its name.
	Properties []jmxProperty  `json:"properties"`
	Attributes map[string]any `json:"attributes"`
	// Unread are the attributes the agent could not read, left out of
	// Attributes, by name.
	Unread []string `json:"unread"`
}

type jmxProperty struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// jmxSample is a number or a boolean, as 1 or 0, of an MBean's attribute:
// the attribute's own value, or one found within it, by the keys of Path.
type jmxSample struct {
	MBean      string            `json:"mbean"`
	Domain     string            `json:"domain"`
	Properties map[string]string `json:"properties"`
	Attribute  string            `json:"attribute"`
	Path       []string          `json:"path"`
	Value      float64           `json:"value"`

	// ordered keeps the properties' order, for jmx_exporter's names.
	ordered []jmxProperty
}

// jolokiaFailed begins the value ignoreErrors gives an attribute that
// could not be read: ERROR: and the exception's message.
const jolokiaFailed = "ERROR: "

// jolokiaUnsupported is what Jolokia 2.1 gives in its place for an attribute
// whose getter threw UnsupportedOperationException, as a memory pool's
// UsageThreshold in a pool without one.
const jolokiaUnsupported = "Unsupported"

// jolokiaResponse is one response of a bulk answer.
type jolokiaResponse struct {
	Request   map[string]any  `json:"request"`
	Value     json.RawMessage `json:"value"`
	Status    int             `json:"status"`
	Error     string          `json:"error"`
	ErrorType string          `json:"error_type"`
}

// readJolokia reads a bulk answer to jmxBody(r). An answer that is not one
// fails; a read the agent refused is among the document's errors, but for
// a pattern that matched no MBean, which reads none.
func readJolokia(body []byte, r JMXConfig) (*jmxDocument, error) {
	var responses []jolokiaResponse
	if err := json.Unmarshal(body, &responses); err != nil {
		var single jolokiaResponse
		if json.Unmarshal(body, &single) == nil && single.Status != 0 {
			return nil, fmt.Errorf("the agent refused the request with status %d: %s", single.Status, fetch.BrokerSaid(single.Error))
		}
		return nil, fmt.Errorf("the answer is not Jolokia's: %w", err)
	}
	if len(responses) != len(r.MBeans)+1 {
		return nil, fmt.Errorf("the agent answered %d of the %d requests sent, which is not Jolokia's protocol", len(responses), len(r.MBeans)+1)
	}
	doc := &jmxDocument{MBeans: []jmxMBeanDoc{}, Samples: []jmxSample{}, Errors: []string{}}
	if version := responses[0]; version.Status == 200 {
		if json.Unmarshal(version.Value, &doc.Agent) == nil {
			delete(doc.Agent, "config")
		}
	} else {
		doc.Errors = append(doc.Errors, fmt.Sprintf("the agent answered version with status %d: %s", version.Status, fetch.BrokerSaid(version.Error)))
	}
	seen := map[string]bool{}
	for i, entry := range r.MBeans {
		response := responses[i+1]
		pattern := isPattern(entry.MBean)
		if response.Status != 200 {
			if !pattern || response.Status != http.StatusNotFound {
				doc.Errors = append(doc.Errors, fmt.Sprintf("the agent answered the read of %s with status %d: %s", entry.MBean, response.Status, fetch.BrokerSaid(response.Error)))
			}
			continue
		}
		// A pattern's value is each MBean's attributes by its name; a
		// name's is its attributes.
		byName := map[string]map[string]any{}
		if pattern {
			if err := json.Unmarshal(response.Value, &byName); err != nil {
				return nil, fmt.Errorf("the read of %s is not one of MBeans by name: %w", entry.MBean, err)
			}
		} else {
			var attributes map[string]any
			if err := json.Unmarshal(response.Value, &attributes); err != nil {
				return nil, fmt.Errorf("the read of %s is not one of attributes by name: %w", entry.MBean, err)
			}
			byName[entry.MBean] = attributes
		}
		for name, attributes := range byName {
			key := canonicalName(name)
			if seen[key] {
				continue // read by an entry before, which keeps it
			}
			seen[key] = true
			if len(doc.MBeans) == jmxMaxMBeans {
				return nil, fmt.Errorf("the agent answered more than %d MBeans; narrow request.mbeans", jmxMaxMBeans)
			}
			// An attribute that failed is its error's text, which
			// ignoreErrors puts in its place: it is left out and named
			// unread, and is an error of the document when the entry
			// named the attribute.
			unread := []string{}
			for _, attribute := range model.SortedKeys(attributes) {
				if said, failed := attributes[attribute].(string); failed && (strings.HasPrefix(said, jolokiaFailed) || said == jolokiaUnsupported) {
					delete(attributes, attribute)
					unread = append(unread, attribute)
					if entry.Attributes != nil {
						doc.Errors = append(doc.Errors, fmt.Sprintf("the agent could not read %s of %s: %s", attribute, name, fetch.BrokerSaid(strings.TrimPrefix(said, jolokiaFailed))))
					}
				}
			}
			doc.UnreadAttributes += len(unread)
			domain, properties := parseObjectName(name)
			doc.MBeans = append(doc.MBeans, jmxMBeanDoc{Name: name, Domain: domain, Properties: properties, Attributes: attributes, Unread: unread})
		}
	}
	slices.SortFunc(doc.MBeans, func(a, b jmxMBeanDoc) int { return strings.Compare(a.Name, b.Name) })
	for _, mbean := range doc.MBeans {
		labels := make(map[string]string, len(mbean.Properties))
		for _, p := range mbean.Properties {
			labels[p.Key] = p.Value
		}
		for _, attribute := range model.SortedKeys(mbean.Attributes) {
			sample := jmxSample{MBean: mbean.Name, Domain: mbean.Domain, Properties: labels, Attribute: attribute, ordered: mbean.Properties}
			doc.Samples = appendSamples(doc.Samples, sample, mbean.Attributes[attribute], nil, 0)
		}
	}
	return doc, nil
}

// appendSamples appends the samples of value, found at path within the
// attribute: itself when it is a number or a boolean, those of each of its
// keys when it is an object; anything else, as a string, an array or null,
// has none, as jmx_exporter exports none of it.
func appendSamples(samples []jmxSample, sample jmxSample, value any, path []string, depth int) []jmxSample {
	if v, ok := value.(bool); ok {
		value = 0.0
		if v {
			value = 1.0
		}
	}
	switch v := value.(type) {
	case float64:
		sample.Path, sample.Value = append([]string{}, path...), v
		return append(samples, sample)
	case map[string]any:
		if depth == jmxMaxDepth {
			return samples
		}
		for _, key := range model.SortedKeys(v) {
			samples = appendSamples(samples, sample, v[key], append(path, key), depth+1)
		}
	}
	return samples
}

// parseObjectName reads an ObjectName's domain and its key properties, in
// the order it writes them. A quoted value keeps its quotes, and a comma
// within them is the value's.
func parseObjectName(name string) (string, []jmxProperty) {
	domain, list, _ := strings.Cut(name, ":")
	var properties []jmxProperty
	for list != "" {
		key, rest, found := strings.Cut(list, "=")
		if !found {
			break
		}
		end := 0
		if strings.HasPrefix(rest, `"`) {
			if end = quotedEnd(rest); end < 0 {
				end = len(rest)
			}
		}
		if comma := strings.IndexByte(rest[end:], ','); comma >= 0 {
			end += comma
		} else {
			end = len(rest)
		}
		properties = append(properties, jmxProperty{Key: key, Value: rest[:end]})
		list = strings.TrimPrefix(rest[end:], ",")
	}
	return domain, properties
}
