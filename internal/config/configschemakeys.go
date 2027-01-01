package config

import "strings"

// schemaKeyDescriptions describe the keys that mean the same wherever they
// are, by the end of their path. The rules of a path (configSchemaRules)
// describe a key that means something of its own there, and win over these; of
// two that fit, the longer does.
var schemaKeyDescriptions = map[string]string{ //nolint:gosec // G101: descriptions of keys, no credentials
	"allowed_schemes":                "http and graphite: the schemes a target may have, http, https or both; both when left out.",
	"basic_auth.password":            "The password of the credential. Not with password_file.",
	"basic_auth.username":            "The username of the credential. Not with username_file.",
	"bearer_token":                   "A token sent as Authorization: Bearer. Not with bearer_token_file, which keeps it out of this file, nor with basic_auth.",
	"bearer_token_file":              "A file holding a token to authenticate with, read again at every request, such as a mounted Secret. Not with bearer_token or basic_auth.",
	"request.body":                   "http: replaces the collector's request.body for this target, as written. It cannot hold {{param_...}} placeholders.",
	"created_timestamps":             "Write a _created sample, the time the series began counting, after each of the exporter's own counters, histograms and summaries in an OpenMetrics answer; false when left out.",
	"decoder":                        "How the answer is read into a document before the transform. Its type may be left out where the transform implies it. See docs/DECODERS.md.",
	"decoder.csv":                    "csv decoder: how its rows are read.",
	"decoder.csv.header":             "csv decoder: the first row names the columns, true when left out; false reads every row as data, its fields by number.",
	"decoder.csv.trim_space":         "csv decoder: trim the blanks on both sides of every field; false when left out. With a space as the delimiter, a run of spaces is then one.",
	"decoder.graphite":               "graphite decoder: which value of a series is read, and what is done with one too old or a line that cannot be read.",
	"decoder.yaml":                   "yaml decoder: how a stream of several documents is read.",
	"enable_http2":                   "http and graphite: offer HTTP/2 to an https target; false when left out, which speaks HTTP/1.1.",
	"error_handling":                 "What a scrape does when a stage before its metrics fails: fail it, or log or ignore the failure. See docs/FAILURES.md.",
	"allow_missing_keys":             "Leave out a metric whose value the answer lacks, as if its rule had required: false; false when left out.",
	"follow_redirects":               "http and graphite: follow a target's redirects; false when left out, which takes a redirect as the answer.",
	"forward_authorization":          "http, graphite and grpc: send the probe's own Authorization header to the target; false when left out. Not on an exporter that asks for Basic Auth itself. See docs/AUTHENTICATION.md.",
	"insecure_skip_verify":           "Do not verify the server's certificate, so that anyone in between can pose as it; false when left out.",
	"new_connection":                 "http and graphite: send every request on a new connection, closed after its answer, so that each looks the name up and verifies the certificate served now; false when left out.",
	"limits":                         "Bounds on what a scrape of the collector may read, make and take.",
	"max_cache_entries":              "The most answers kept for the collector while cache is on, 1000 by default; the ones that expire soonest make room.",
	"max_document_nodes":             "The most values a decoded answer may hold, counting objects, lists and scalars, XML nodes and attributes, or CSV cells; a larger one fails the scrape. 0, the default, is no limit.",
	"max_help_length":                "The most bytes of a metric's help text, 2000 by default.",
	"max_label_name_length":          "The most bytes of a label's name, 200 by default.",
	"max_label_value_length":         "The most bytes of a label's value, 500 by default.",
	"max_labels_per_metric":          "The most labels a metric may have, 20 by default.",
	"max_metric_name_length":         "The most bytes of a metric's name, metrics_prefix included, 200 by default.",
	"max_metrics":                    "The most series a scrape may make, 10000 by default; one past it fails the scrape.",
	"max_series_per_metric":          "The most series of one metric name a scrape may make; one past it fails the scrape. 0, the default, leaves max_metrics alone.",
	"metrics[].description":          "The metric's help text, at most limits.max_help_length bytes.",
	"metrics[].labels":               "The labels of the rule's series, each read from the item or written out.",
	"metrics[].type":                 "The metric's type: gauge, the default, counter, or another of the list.",
	"value_map_file":                 "A YAML file of further entries of value_map, read when the configuration loads; value_map's own win. An absolute path.",
	"proxy_basic_auth.password_file": "A file holding the password sent to the proxy, read again at every request.",
	"proxy_basic_auth.username_file": "A file holding the username sent to the proxy, read again at every request.",
	"retry":                          "Asking a target again after a failure that may pass: how often, how long after and for how long. Off when left out. See docs/REQUESTS-RETRIES.md.",
	"resource_attributes":            "Resource attributes of what is exported over OTLP, by name, such as deployment.environment.name. Not service.name, which service_name sets.",
	"otlp.service_name":              "The service.name of what is exported over OTLP.",
	"tls":                            "TLS of the connection: the CA the server is verified with, a client certificate and the name expected.",
	"tls.ca_file":                    "A PEM file of the CAs the server's certificate is verified with, besides the system's.",
	"tls.cert_file":                  "A PEM file of the client certificate sent to the server. Needs key_file.",
	"tls.key_file":                   "A PEM file of the client certificate's private key. Needs cert_file.",
	"tls.server_name":                "The name the server's certificate is checked against and that is sent as SNI, where the address is another, such as an IP address.",
	"transform":                      "How metrics are made from the answer. See docs/METRICS.md.",
	"transform.libraries":            "python: the libraries the script imports, of lxml, PyYAML and python-dateutil, loaded before it runs.",
	"transform.remove_labels":        "Labels dropped from every metric, by name.",
	"transform.rename":               "prometheus: metrics given another name, each by its name in the answer.",
	"transform.rename_labels":        "Labels of every metric given another name, each by the name it has.",
	"web":                            "The exporter's own endpoints: who may read them, and what it says of itself.",
	"web.ui":                         "The web pages of the exporter, and of the target allocator that serves this configuration. A reload applies every key at once and touches nothing else. See docs/ENDPOINTS.md#switching-the-pages-on-and-off.",
	"web.self_metrics":               "Which of the exporter's own metrics are published, and how. See docs/SELF-METRICS.md.",
}

// schemaKeyDescription is the description of the key at path that has none of
// its own, "" for a key that has no common one.
func schemaKeyDescription(path string) string {
	for end := path; end != ""; {
		if description, ok := schemaKeyDescriptions[end]; ok {
			return description
		}
		_, end, _ = strings.Cut(end, ".")
	}
	return ""
}
