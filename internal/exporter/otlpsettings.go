package exporter

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The status page's OTLP section folds the settings the export is made with
// under Settings, read only: the values in force, a default where the
// configuration writes none. The signals share them all but a few, so they
// are one list and not a column for each signal. What the section shows
// elsewhere, such as the intervals, the pending bounds and the sampling
// rules, is not repeated.
//
// No credential is among them. Of otlp.headers only the number is given, of
// otlp.resource_attributes only the names, and of otlp.tls only whether the
// certificate is verified and whether a client certificate is presented.

// otlpSettings is the settings in force, as the JSON has them.
type otlpSettings struct {
	Timeout       string  `json:"timeout"`
	BatchMaxSize  int     `json:"batch_max_size"`
	BatchMaxBytes int64   `json:"batch_max_bytes"`
	Compression   string  `json:"compression"`
	RetryJitter   float64 `json:"retry_jitter"`
	// Headers is how many otlp.headers there are, never their names or
	// values.
	Headers int `json:"headers_count"`
	// TLS is given while a signal's endpoint is https.
	TLS         *otlpTLSStatus `json:"tls,omitempty"`
	ServiceName string         `json:"service_name"`
	// ResourceAttributes are the names alone.
	ResourceAttributes    []string `json:"resource_attribute_names"`
	ScopeName             string   `json:"scope_name"`
	ScopeVersion          string   `json:"scope_version,omitempty"`
	MetricNames           string   `json:"metric_names"`
	ExponentialHistograms bool     `json:"exponential_histograms"`
	ProbeAttributes       bool     `json:"probe_attributes"`
	// LogLevel is given while the logs are exported, Propagate while the
	// traces are.
	LogLevel  string `json:"log_level,omitempty"`
	Propagate *bool  `json:"propagate,omitempty"`
}

// otlpTLSStatus is what is shown of otlp.tls.
type otlpTLSStatus struct {
	Verified          bool `json:"certificate_verified"`
	ClientCertificate bool `json:"client_certificate"`
}

// otlpSettingRow is a setting's line on the page: Key is what the
// configuration calls it, Default whether Value is its default.
type otlpSettingRow struct {
	Name, Key, Value string
	Default          bool
}

// otlpSettingsFor is the settings in force with cfg, which exports.
func (s *Server) otlpSettingsFor(cfg model.OTLPConfig) otlpSettings {
	points, bytes := otlpBatchBounds(cfg)
	o := otlpSettings{
		Timeout: otlpIntervalOr(cfg.Timeout, defaultOTLPTimeout).String(), BatchMaxSize: points, BatchMaxBytes: int64(bytes),
		Compression: cfg.Compression, RetryJitter: cfg.RetryJitter, Headers: len(cfg.Headers),
		ServiceName: cfg.ServiceName, ResourceAttributes: []string{}, ScopeName: model.DefaultOTLPScopeName,
		MetricNames: cfg.MetricNames, ExponentialHistograms: cfg.ExponentialHistograms, ProbeAttributes: cfg.ProbeAttributes,
	}
	if o.Compression == "" {
		o.Compression = model.OTLPCompressionGzip
	}
	if o.MetricNames == "" {
		o.MetricNames = model.OTLPMetricNamesPrometheus
	}
	if cfg.Scope != nil {
		o.ScopeName, o.ScopeVersion = cfg.Scope.Name, cfg.Scope.Version
	}
	for _, name := range model.SortedKeys(cfg.ResourceAttributes) {
		// One set to "" is left out of the export.
		if cfg.ResourceAttributes[name] != "" {
			o.ResourceAttributes = append(o.ResourceAttributes, name)
		}
	}
	endpoints := []string{cfg.Endpoint}
	if s.otlpLogs != nil && otlpLogsOn(cfg) {
		o.LogLevel = strings.ToLower(cfg.Logs.Level)
		endpoints = append(endpoints, cfg.Logs.Endpoint)
	}
	if otlpTracesOn(cfg) {
		o.Propagate = &cfg.Traces.Propagate
		endpoints = append(endpoints, cfg.Traces.Endpoint)
	}
	for _, endpoint := range endpoints {
		if strings.HasPrefix(strings.ToLower(endpoint), "https:") {
			o.TLS = &otlpTLSStatus{Verified: !cfg.TLS.InsecureSkipVerify, ClientCertificate: cfg.TLS.CertFile != ""}
		}
	}
	return o
}

// defaultOTLPTimeout is otlp.timeout when unset (config.validateOTLP).
const defaultOTLPTimeout = 5 * time.Second

// Rows are the settings as the page lists them.
func (o otlpSettings) Rows() []otlpSettingRow {
	rows := []otlpSettingRow{
		{"Request timeout", "otlp.timeout", o.Timeout, o.Timeout == defaultOTLPTimeout.String()},
		{"Batch size", "otlp.batch_max_size", strconv.Itoa(o.BatchMaxSize), o.BatchMaxSize == model.DefaultOTLPBatchMaxSize},
		{"Batch bytes", "otlp.batch_max_bytes", byteSizeText(o.BatchMaxBytes), o.BatchMaxBytes == model.DefaultOTLPBatchMaxBytes},
		{"Compression", "otlp.compression", o.Compression, o.Compression == model.OTLPCompressionGzip},
		{"Retry jitter", "otlp.retry_jitter", jitterText(o.RetryJitter), o.RetryJitter == 0},
		{"Headers", "otlp.headers", headersText(o.Headers), o.Headers == 0},
	}
	if o.TLS != nil {
		value := "certificate verified"
		if !o.TLS.Verified {
			value = "certificate not verified"
		}
		if o.TLS.ClientCertificate {
			value += ", client certificate presented"
		}
		rows = append(rows, otlpSettingRow{"TLS", "otlp.tls", value, *o.TLS == otlpTLSStatus{Verified: true}})
	}
	attributes := strings.Join(o.ResourceAttributes, ", ")
	if attributes == "" {
		attributes = "none"
	}
	scope := o.ScopeName
	if o.ScopeVersion != "" {
		scope += " " + o.ScopeVersion
	}
	rows = append(rows,
		otlpSettingRow{"Service name", "otlp.service_name", o.ServiceName, o.ServiceName == defaultOTLPServiceName},
		otlpSettingRow{"Resource attributes", "otlp.resource_attributes", attributes, len(o.ResourceAttributes) == 0},
		otlpSettingRow{"Scope", "otlp.scope", scope, o.ScopeName == model.DefaultOTLPScopeName && o.ScopeVersion == ""},
		otlpSettingRow{"Metric names", "otlp.metric_names", o.MetricNames, o.MetricNames == model.OTLPMetricNamesPrometheus},
		otlpSettingRow{"Exponential histograms", "otlp.exponential_histograms", onOff(o.ExponentialHistograms), !o.ExponentialHistograms},
		otlpSettingRow{"Probe attributes", "otlp.probe_attributes", onOff(o.ProbeAttributes), !o.ProbeAttributes},
	)
	if o.LogLevel != "" {
		rows = append(rows, otlpSettingRow{"Log level", "otlp.logs.level", o.LogLevel, o.LogLevel == "info"})
	}
	if o.Propagate != nil {
		rows = append(rows, otlpSettingRow{"Trace propagation", "otlp.traces.propagate", onOff(*o.Propagate), !*o.Propagate})
	}
	return rows
}

// defaultOTLPServiceName is otlp.service_name when unset
// (config.validateOTLP).
const defaultOTLPServiceName = "prometheus-universal-exporter"

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func jitterText(jitter float64) string {
	if jitter == 0 {
		return "none"
	}
	return "up to " + ratioText(jitter) + " off each wait"
}

// headersText says how many headers are sent, and of any that they are not
// shown.
func headersText(n int) string {
	if n == 0 {
		return "none"
	}
	return fmt.Sprintf("%d (hidden)", n)
}

// byteSizeText is n bytes in the largest unit that holds it whole, as the
// configuration writes a size.
func byteSizeText(n int64) string {
	for _, unit := range []struct {
		name string
		size int64
	}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
		if n >= unit.size && n%unit.size == 0 {
			return strconv.FormatInt(n/unit.size, 10) + unit.name
		}
	}
	return strconv.FormatInt(n, 10) + " bytes"
}
