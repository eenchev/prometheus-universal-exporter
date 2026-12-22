package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// otlpServiceNameAttribute is the resource attribute otlp.service_name, and a
// static target's otlp.service_name, are exported as.
const otlpServiceNameAttribute = "service.name"

// validateOTLP checks the OTLP export settings and fills in their defaults.
// options.namedFilesUnread leaves the TLS files unread (validate).
func validateOTLP(o *model.OTLPConfig, options loadOptions) error {
	if !o.Enabled {
		return nil
	}
	namedFilesUnread := options.namedFilesUnread
	if strings.TrimSpace(o.Endpoint) == "" {
		return errors.New("otlp.endpoint is required when OTLP is enabled")
	}
	u, ok := otlpEndpointURL(o.Endpoint)
	if !ok {
		return errors.New("otlp.endpoint must be an http or https URL")
	}
	// What the export sends and connects with is held to what a collector's
	// request is: a header Go would refuse, or half a client certificate,
	// would otherwise load and then fail every export.
	if err := fetch.CheckHeaders(o.Headers); err != nil {
		return fmt.Errorf("otlp.headers %w", err)
	}
	checkTLS := fetch.CheckClientTLS
	if namedFilesUnread {
		checkTLS = fetch.CheckClientTLSKeys
	}
	if err := checkTLS(o.TLS); err != nil {
		return fmt.Errorf("otlp.tls %w", err)
	}
	switch {
	case o.Timeout < 0:
		return fmt.Errorf("otlp.timeout must not be negative; got %s", time.Duration(o.Timeout))
	case o.Timeout == 0:
		o.Timeout = model.Duration(5 * time.Second)
	}
	// An export may retry for up to an interval, and each is a request of
	// every pending point: under a second it would be a busy loop.
	switch {
	case o.Interval == 0:
		o.Interval = model.Duration(30 * time.Second)
	case o.Interval < model.Duration(time.Second):
		return fmt.Errorf("otlp.interval %s is under the least, 1s; leave it out for the default, 30s", time.Duration(o.Interval))
	}
	// service_name is the resource's service.name; set among the attributes
	// too, the resource would carry the key twice.
	if _, twice := o.ResourceAttributes[otlpServiceNameAttribute]; twice {
		return fmt.Errorf("otlp.resource_attributes sets %s, which otlp.service_name sets; write the name as service_name", otlpServiceNameAttribute)
	}
	if o.ServiceName == "" {
		o.ServiceName = "prometheus-universal-exporter"
	}
	if err := validateOTLPBatches(o); err != nil {
		return err
	}
	if o.Compression == "" {
		o.Compression = model.OTLPCompressionGzip
	}
	if !slices.Contains(model.OTLPCompressions, o.Compression) {
		return fmt.Errorf("otlp.compression must be %s, not %q", model.Choices(model.OTLPCompressions), o.Compression)
	}
	if o.MetricNames == "" {
		o.MetricNames = model.OTLPMetricNamesPrometheus
	}
	if !slices.Contains(model.OTLPMetricNamings, o.MetricNames) {
		return fmt.Errorf("otlp.metric_names must be %s, not %q", model.Choices(model.OTLPMetricNamings), o.MetricNames)
	}
	if err := checkOTLPScope(o.Scope); err != nil {
		return err
	}
	if err := checkExporterInstance(&o.ExporterInstance, o.ResourceAttributes, options); err != nil {
		return err
	}
	if err := validateOTLPLogs(&o.Logs, u); err != nil {
		return err
	}
	return validateOTLPTraces(&o.Traces, u)
}

// validateOTLPBatches checks how many points wait for an export, how many
// points and bytes a request of one holds, and after how many failed
// exports the exporter is unready, and fills in their defaults.
func validateOTLPBatches(o *model.OTLPConfig) error {
	if o.MaxPendingPoints < 0 {
		return errors.New("otlp.max_pending_points must not be negative")
	}
	if o.MaxPendingPoints == 0 {
		o.MaxPendingPoints = model.DefaultOTLPMaxPendingPoints
	}
	switch {
	case o.BatchMaxSize < 0:
		return fmt.Errorf("otlp.batch_max_size must not be negative; got %d, and leaving it out, or 0, is the default, %d", o.BatchMaxSize, model.DefaultOTLPBatchMaxSize)
	case o.BatchMaxSize == 0:
		o.BatchMaxSize = model.DefaultOTLPBatchMaxSize
	}
	// Under the least, a request would hold little more than its resource
	// and the names of its metrics.
	switch {
	case o.BatchMaxBytes == 0:
		o.BatchMaxBytes = model.DefaultOTLPBatchMaxBytes
	case o.BatchMaxBytes < model.MinOTLPBatchMaxBytes:
		return fmt.Errorf("otlp.batch_max_bytes is %d bytes, under the least, 64KiB; set at least 64KiB, or leave it out, or 0, for the default, 4MiB", o.BatchMaxBytes)
	}
	switch {
	case o.UnreadyAfterFailures < 0:
		return errors.New("otlp.unready_after_failures must not be negative")
	case o.UnreadyAfterFailures > model.MaxOTLPUnreadyAfterFailures:
		return fmt.Errorf("otlp.unready_after_failures is %d, over the most, %d", o.UnreadyAfterFailures, model.MaxOTLPUnreadyAfterFailures)
	}
	if !(o.RetryJitter >= 0 && o.RetryJitter <= 1) {
		return fmt.Errorf("otlp.retry_jitter is %v; set a fraction from 0, waiting exactly, the default, to 1, a wait anywhere up to the backoff", o.RetryJitter)
	}
	return nil
}

// hostname is os.Hostname; a variable for the tests.
var hostname = hook.New(os.Hostname)

// checkExporterInstance checks otlp.exporter_instance of an enabled otlp
// block and fills in its defaults. The attribute defaults to
// model.DefaultOTLPExporterInstanceAttribute. The value defaults to the name
// WithExporterInstanceName gave, the --allocator.member name in allocator
// mode, or else the host name, read once here at each load. A pod's host name
// is its name, and a replica's host name is what tells it from the others.
// Without a value there is nothing to name the replica with, so the
// configuration is refused instead of leaving the attribute out, which would
// silently merge the replicas' data under one resource. The target allocator
// reads the configuration it serves without the named files, and is not the
// replica whose name the value is, so it leaves the value as written.
//
// The attribute is added to every resource (exporter/otlp.go), so it may not
// be service.name, which otlp.service_name sets, or a key of
// otlp.resource_attributes, written "" or not. The resource would carry the
// key twice, or one of the two would silently win. A static target's
// resource is checked against it with the targets (checkTargetResourceKeys).
func checkExporterInstance(e *model.OTLPExporterInstanceConfig, attributes map[string]string, options loadOptions) error {
	if !e.Enabled {
		return nil
	}
	switch {
	case e.Attribute == "":
		e.Attribute = model.DefaultOTLPExporterInstanceAttribute
	case strings.TrimSpace(e.Attribute) == "":
		return errors.New("otlp.exporter_instance.attribute is blanks alone; name an attribute, or leave it out for the default, " + model.DefaultOTLPExporterInstanceAttribute)
	}
	for _, key := range []struct{ name, value string }{{"attribute", e.Attribute}, {"value", e.Value}} {
		if err := checkNoControl("otlp.exporter_instance."+key.name, key.value); err != nil {
			return err
		}
	}
	if e.Attribute == otlpServiceNameAttribute {
		return fmt.Errorf("otlp.exporter_instance.attribute is %s, which otlp.service_name sets; name another attribute, or leave it out for the default, %s", otlpServiceNameAttribute, model.DefaultOTLPExporterInstanceAttribute)
	}
	if _, twice := attributes[e.Attribute]; twice {
		return fmt.Errorf("otlp.exporter_instance.attribute is %s, which otlp.resource_attributes sets too; leave one of the two out", e.Attribute)
	}
	if e.Value != "" || options.namedFilesUnread {
		return nil
	}
	if options.exporterInstance != "" {
		e.Value = options.exporterInstance
		return nil
	}
	host, err := hostname.Get()()
	if err == nil && host == "" {
		err = errors.New("it is empty")
	}
	if err != nil {
		return fmt.Errorf("otlp.exporter_instance.value is left out and the host name, its default, cannot be read (%w); set the value, such as ${POD_NAME} with --config.expand-env", err)
	}
	e.Value = host
	return nil
}

// checkNoControl refuses value, key's, with a control character in it.
func checkNoControl(key, value string) error {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s has the control character %q in it", key, r)
		}
	}
	return nil
}

// checkOTLPScope checks otlp.scope when it is written. A scope is identified
// by its name, so the name must not be empty. The name and the version are
// sent as written, and a backend does not show a control character.
func checkOTLPScope(scope *model.OTLPScopeConfig) error {
	if scope == nil {
		return nil
	}
	if scope.Name == "" {
		return fmt.Errorf("otlp.scope.name is required when otlp.scope is written; leave scope out for the default, %s", model.DefaultOTLPScopeName)
	}
	for _, key := range []struct{ name, value string }{{"name", scope.Name}, {"version", scope.Version}} {
		if err := checkNoControl("otlp.scope."+key.name, key.value); err != nil {
			return err
		}
	}
	return nil
}

// validateOTLPLogs checks otlp.logs of an enabled block whose endpoint is
// metrics, and fills in its defaults. The logs go to the same collector as
// the metrics, at its standard path for logs, unless the block names another
// endpoint. An endpoint that does not end in /v1/metrics has no standard
// path to derive one from, so the block must then name one.
func validateOTLPLogs(l *model.OTLPLogsConfig, metrics *url.URL) error {
	if !l.Enabled {
		return nil
	}
	if err := otlpSignalEndpoint("logs", &l.Endpoint, metrics, otlpLogsPath); err != nil {
		return err
	}
	level, ok := model.LogLevel(l.Level)
	switch {
	case l.Level == "":
		l.Level = "info"
	case !ok:
		return fmt.Errorf("otlp.logs.level %q is not a level; use debug, info, warn or error", l.Level)
	default:
		l.Level = strings.ToLower(level.String())
	}
	if err := otlpSignalInterval("logs", &l.Interval, model.DefaultOTLPLogsInterval); err != nil {
		return err
	}
	switch {
	case l.MaxPendingRecords < 0:
		return errors.New("otlp.logs.max_pending_records must not be negative")
	case l.MaxPendingRecords == 0:
		l.MaxPendingRecords = model.DefaultOTLPLogsMaxPendingRecords
	}
	return nil
}

// validateOTLPTraces checks otlp.traces of an enabled block whose endpoint
// is metrics, and fills in its defaults. Like the logs, the traces go to the
// same collector as the metrics, at its standard path for traces, unless the
// block names another endpoint. It must name one where otlp.endpoint does
// not end in /v1/metrics.
func validateOTLPTraces(t *model.OTLPTracesConfig, metrics *url.URL) error {
	if !t.Enabled {
		return nil
	}
	if err := otlpSignalEndpoint("traces", &t.Endpoint, metrics, otlpTracesPath); err != nil {
		return err
	}
	// A threshold under a millisecond would export the trace of nearly
	// every probe, which is no longer the slow ones.
	switch {
	case t.Threshold == 0:
		t.Threshold = model.Duration(model.DefaultOTLPTracesThreshold)
	case t.Threshold < model.Duration(model.MinOTLPTracesThreshold):
		return fmt.Errorf("otlp.traces.threshold %s is under the least, 1ms; leave it out for the default, %s", time.Duration(t.Threshold), model.DefaultOTLPTracesThreshold)
	}
	if err := otlpSignalInterval("traces", &t.Interval, model.DefaultOTLPTracesInterval); err != nil {
		return err
	}
	// A ratio outside 0 to 1 is no share of the traces; NaN is none either,
	// and fails both comparisons.
	if !(t.SampleRatio >= 0 && t.SampleRatio <= 1) {
		return fmt.Errorf("otlp.traces.sample_ratio %v is not between 0 and 1", t.SampleRatio)
	}
	if t.MaxPerSecond < 0 {
		return errors.New("otlp.traces.max_per_second must not be negative")
	}
	switch {
	case t.MaxPendingSpans < 0:
		return errors.New("otlp.traces.max_pending_spans must not be negative")
	case t.MaxPendingSpans == 0:
		t.MaxPendingSpans = model.DefaultOTLPTracesMaxPendingSpans
	}
	return nil
}

// otlpSignalEndpoint checks otlp.<signal>.endpoint, or, left out, makes it
// that of the metrics with path in place of their standard path, which an
// endpoint that does not end in it lacks.
func otlpSignalEndpoint(signal string, endpoint *string, metrics *url.URL, path string) error {
	switch {
	case strings.TrimSpace(*endpoint) != "":
		if _, ok := otlpEndpointURL(*endpoint); !ok {
			return fmt.Errorf("otlp.%s.endpoint must be an http or https URL", signal)
		}
	case strings.HasSuffix(metrics.Path, otlpMetricsPath):
		derived := *metrics
		derived.Path = strings.TrimSuffix(metrics.Path, otlpMetricsPath) + path
		derived.RawPath = ""
		*endpoint = derived.String()
	default:
		return fmt.Errorf("otlp.%s.endpoint is required when otlp.endpoint does not end in %s, which would be made %s for the %s", signal, otlpMetricsPath, path, signal)
	}
	return nil
}

// otlpSignalInterval checks otlp.<signal>.interval, at least a second, and
// makes it fallback where it is left out.
func otlpSignalInterval(signal string, interval *model.Duration, fallback time.Duration) error {
	switch {
	case *interval == 0:
		*interval = model.Duration(fallback)
	case *interval < model.Duration(time.Second):
		return fmt.Errorf("otlp.%s.interval %s is under the least, 1s; leave it out for the default, %s", signal, time.Duration(*interval), fallback)
	}
	return nil
}

// otlpEndpointURL reads an OTLP/HTTP endpoint, which is an http or https
// URL with a host.
func otlpEndpointURL(endpoint string) (*url.URL, bool) {
	u, err := url.Parse(endpoint)
	return u, err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// The standard paths of OTLP/HTTP's metrics, logs and traces.
const (
	otlpMetricsPath = "/v1/metrics"
	otlpLogsPath    = "/v1/logs"
	otlpTracesPath  = "/v1/traces"
)

// ValidateOTLP checks an otlp block outside the configuration, and fills in
// its defaults, as the configuration's is checked: the Target Allocator's,
// which sends its own metrics (allocator.LoadSelfMetrics).
func ValidateOTLP(o *model.OTLPConfig) error {
	return validateOTLP(o, loadOptions{})
}
