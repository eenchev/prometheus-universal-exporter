package model

import "strings"

// The values a configuration key may take, where the loader checks a key
// against them and the configuration schema lists them as the key's enum
// (config/configschema.go): each list is written once, here, and both read
// it, so a value added to one is in the other.
var (
	// MetricTypes are the types a metric rule and a series may have.
	MetricTypes = []string{string(GaugeMetricType), string(CounterMetricType), string(HistogramMetricType), string(SummaryMetricType), string(UntypedMetricType)}
	// DerivedMetricTypes are the types of a derived family: one number a
	// series, or a histogram added up by labels.
	DerivedMetricTypes = []string{string(GaugeMetricType), string(CounterMetricType), string(UntypedMetricType), string(HistogramMetricType)}
	// ErrorModes are a metric rule's error_mode, and ErrorPolicies the
	// values of error_handling, the same words.
	ErrorModes    = []string{ErrorModeFail, ErrorModeLog, ErrorModeIgnore}
	ErrorPolicies = ErrorModes
	// OTLPCompressions are otlp.compression's values, and OTLPMetricNamings
	// otlp.metric_names'.
	OTLPCompressions  = []string{OTLPCompressionGzip, OTLPCompressionNone}
	OTLPMetricNamings = []string{OTLPMetricNamesPrometheus, OTLPMetricNamesOTel}
	// NameValidationSchemes are metric_name_validation_scheme's values.
	NameValidationSchemes = []string{NameValidationLegacy, NameValidationUTF8}
	// XOAuth2Grants are request.xoauth2.grant_type's values: the grants a token
	// is asked for at token_url with.
	XOAuth2Grants = []string{XOAuth2GrantRefreshToken, XOAuth2GrantClientCredentials}
	// SQLKeepaliveChecks are request.connections.keepalive.check's values.
	SQLKeepaliveChecks = []string{SQLKeepaliveCheckTCP, SQLKeepaliveCheckPing}
)

// The values of request.xoauth2.grant_type and request.connections.keepalive.check.
const (
	XOAuth2GrantRefreshToken      = "refresh_token"
	XOAuth2GrantClientCredentials = "client_credentials"
	SQLKeepaliveCheckTCP          = "tcp"
	SQLKeepaliveCheckPing         = "ping"
)

// Choices writes values as an error names what a key takes: "a, b or c".
func Choices(values []string) string { return listed(values, "or") }

// AndList writes values as prose: "a", "a and b", "a, b and c".
func AndList(values []string) string { return listed(values, "and") }

// listed writes values with commas between them, and with word before the
// last.
func listed(values []string, word string) string {
	if len(values) < 2 {
		return strings.Join(values, "")
	}
	last := len(values) - 1
	return strings.Join(values[:last], ", ") + " " + word + " " + values[last]
}
