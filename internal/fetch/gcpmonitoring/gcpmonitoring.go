package gcpmonitoring

import (
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/schemarule"
)

// The gcpmonitoring request type reads Google Cloud Monitoring's metrics
// over its REST API, as stackdriver_exporter does, but as a probe of a
// target: a project, a folder or an organization. So the Target Allocator
// spreads the projects over the exporter's instances, each target keeps
// its own point within its interval, and a scoping project is read with
// one call per metric type for every project its metrics scope monitors.
//
//	request:
//	  type: gcpmonitoring
//	  metrics:
//	    - prefix: compute.googleapis.com/instance/cpu/
//	    - type: loadbalancing.googleapis.com/https/request_count
//	      aggregation: {alignment_period: 60s, aligner: ALIGN_DELTA, reducer: REDUCE_SUM}
//	  scope: scope
//
// A scrape lists the metric types under each prefix
// (metricDescriptors.list, kept for descriptor_ttl and shared by every
// collector and target that lists the same prefix of the same project),
// then reads each type's time series over a window that ends its ingest
// delay ago (timeSeries.list), a few types at once, page after page. Each
// call is an HTTP request made as http makes one (FetchOverHTTP), so TLS,
// retries, proxies and rate limits are http's; it carries a token from the
// key file or the metadata server (fetch.GCPTokens), which needs no Google
// library.
//
// The answer keeps the newest point of each series: a JSON document of the
// series (document), or Prometheus text in stackdriver_exporter's names
// (format stackdriver_exporter, exposition.go). A DELTA point is a gauge of
// its change, and a DISTRIBUTION is a histogram.
//
// A collector with promql in place of metrics asks PromQL instant queries
// of the target project instead, through Cloud Monitoring's Prometheus API,
// which read every project of its metrics scope (promql.go).

// GCPMonitoringConfig is a gcpmonitoring collector's own request keys.
// What the answer is, request.format, is a key of the common part, which
// jmx takes too.
type GCPMonitoringConfig struct {
	// APIURL is the API's URL, https://monitoring.googleapis.com unless
	// set: a private endpoint, or a stand-in in tests.
	APIURL          string   `yaml:"api_url"`
	CredentialsFile string   `yaml:"credentials_file"`
	Metrics         []Metric `yaml:"metrics"`
	// PromQL are the PromQL queries a collector asks in place of Metrics.
	PromQL []PromQL `yaml:"promql"`
	// Scope is own, the target project's series alone, or scope, every
	// project its metrics scope monitors.
	Scope string `yaml:"scope"`
	// UserProject is the project a call is billed to.
	UserProject string `yaml:"user_project"`
	// ActiveOnly lists only the types with data in about the last 25
	// hours; true unless set false.
	ActiveOnly     *bool    `yaml:"active_only"`
	MetadataLabels []string `yaml:"metadata_labels"`
	// Lookback is how far back a read looks: a duration, or one a
	// {{param_<name>}} placeholder fills, so a target can set its own.
	Lookback string `yaml:"lookback"`
	// IngestDelay is auto, each type's own, or a duration for every type.
	IngestDelay   string         `yaml:"ingest_delay"`
	DescriptorTTL model.Duration `yaml:"descriptor_ttl"`
	Concurrency   int            `yaml:"concurrency"`
	PageSize      int            `yaml:"page_size"`
	Timestamps    bool           `yaml:"timestamps"`
}

// Metric is an entry of request.metrics: every type under a prefix, or one
// type, with a filter ANDed with it and an aggregation.
type Metric struct {
	Prefix      string       `yaml:"prefix"`
	Type        string       `yaml:"type"`
	Filter      string       `yaml:"filter"`
	Aggregation *Aggregation `yaml:"aggregation"`
	// ShardBy is what splits the entry's reads over a target's shards:
	// type, the default, or project (shards.go).
	ShardBy string `yaml:"shard_by"`
}

// PromQL is an entry of request.promql: an instant query, and the name of
// its series, which a series keeps its own (__name__) when it is left out.
type PromQL struct {
	Query string `yaml:"query"`
	Name  string `yaml:"name"`
}

// Aggregation is a read's aggregation, as the API names its parts.
type Aggregation struct {
	AlignmentPeriod model.Duration `yaml:"alignment_period"`
	Aligner         string         `yaml:"aligner"`
	Reducer         string         `yaml:"reducer"`
	GroupBy         []string       `yaml:"group_by"`
}

// gcpRequest is a gcpmonitoring collector's own keys.
func gcpRequest(c *model.Collector) GCPMonitoringConfig {
	own, _ := c.Request.Own.(GCPMonitoringConfig)
	return own
}

const (
	defaultEndpoint      = "https://monitoring.googleapis.com"
	scopeOwn             = "own"
	scopeScope           = "scope"
	formatDocument       = "document"
	formatStackdriver    = "stackdriver_exporter"
	formatPrometheus     = "prometheus"
	ingestDelayAuto      = "auto"
	defaultLookback      = "5m"
	defaultDescriptorTTL = 5 * time.Minute
	defaultConcurrency   = 4
	maxConcurrency       = 32
	defaultPageSize      = 10_000
	maxPageSize          = 100_000
	maxMetrics           = 100
	maxQueries           = 100
	maxMetadataLabels    = 20
	// minAlignmentPeriod is the least the API takes, and the default.
	minAlignmentPeriod = time.Minute
	// templateKind is the kind of the type's templated keys
	// (fetch.TemplateField), whose values are held to gcpValue.
	templateKind = "gcpmonitoring"
)

var (
	scopes  = []string{scopeOwn, scopeScope}
	formats = []string{formatDocument, formatStackdriver}
	// promqlFormats are a promql collector's: its series under their own
	// names, stackdriver_exporter's being for metric types.
	promqlFormats = []string{formatDocument, formatPrometheus}
	// aligners and reducers are the API's, as its reference lists them.
	aligners = []string{"ALIGN_NONE", "ALIGN_DELTA", "ALIGN_RATE", "ALIGN_INTERPOLATE", "ALIGN_NEXT_OLDER", "ALIGN_MIN", "ALIGN_MAX", "ALIGN_MEAN", "ALIGN_COUNT", "ALIGN_SUM", "ALIGN_STDDEV", "ALIGN_COUNT_TRUE", "ALIGN_COUNT_FALSE", "ALIGN_FRACTION_TRUE", "ALIGN_PERCENTILE_99", "ALIGN_PERCENTILE_95", "ALIGN_PERCENTILE_50", "ALIGN_PERCENTILE_05", "ALIGN_PERCENT_CHANGE"}
	reducers = []string{"REDUCE_NONE", "REDUCE_MEAN", "REDUCE_MIN", "REDUCE_MAX", "REDUCE_SUM", "REDUCE_STDDEV", "REDUCE_COUNT", "REDUCE_COUNT_TRUE", "REDUCE_COUNT_FALSE", "REDUCE_FRACTION_TRUE", "REDUCE_PERCENTILE_99", "REDUCE_PERCENTILE_95", "REDUCE_PERCENTILE_50", "REDUCE_PERCENTILE_05"}
	// metricTypePattern is a metric type, or the start of one for a prefix:
	// a service's domain, a slash, and the type's path, none of whose parts
	// is . or .., which a call's path would take for a step up. A Managed
	// Prometheus recording rule's name has colons.
	metricTypePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_./:-]*)?$`)
	// lookbackPattern is what the schema takes of lookback: a duration,
	// text that holds a placeholder, or "", the default.
	lookbackPattern = `^$|^([0-9]+(\.[0-9]*)?(ns|us|µs|ms|s|m|h))+$|\{\{`
	// metadataLabelPattern is an entry of metadata_labels.
	metadataLabelPattern = regexp.MustCompile(`^(system\.[A-Za-z0-9_.-]{1,100}|user\.[A-Za-z0-9_./-]{1,100})$`)
	// projectPattern is a project's ID, with the domain some older ones
	// have, or its number.
	projectPattern = regexp.MustCompile(`^(([a-z0-9.-]+:)?[a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]{1,20})$`)
	// numberPattern is a folder's or an organization's number.
	numberPattern = regexp.MustCompile(`^[0-9]{1,20}$`)
	// gcpValue is what a placeholder's value may hold, so it cannot change
	// the filter it lands in: letters, digits and _ - . / : @ % + ~.
	gcpValue = regexp.MustCompile(`^[A-Za-z0-9_./:@%+~-]*$`)
)

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name: fetch.RequestTypeGCPMonitoring,
		Fields: []string{
			"format", "tls", "retry",
			"enable_http2", "new_connection", "ip_family", "rate_limit",
			"proxy_url", "proxy_basic_auth", "proxy_resolve",
		},
		Config:   GCPMonitoringConfig{},
		KeyRules: gcpKeyRules,
		SchemaRule: func() map[string]any {
			// shard_by: project splits a metrics scope's projects, so it
			// needs scope: scope.
			byProject := map[string]any{"required": []string{"shard_by"}, "properties": map[string]any{"shard_by": map[string]any{"const": shardByProject}}}
			return map[string]any{
				"oneOf": []any{map[string]any{"required": []string{"metrics"}}, map[string]any{"required": []string{"promql"}}},
				"anyOf": []any{
					map[string]any{"required": []string{"scope"}, "properties": map[string]any{"scope": map[string]any{"const": scopeScope}}},
					map[string]any{"properties": map[string]any{"metrics": map[string]any{"items": map[string]any{"not": byProject}}}},
				},
			}
		},
		Overrides:    []string{"timeout", "insecure_skip_verify", "ip_family", fetch.PathParamPrefix},
		TargetFields: []string{"timeout", "insecure_skip_verify", "retry", "rate_limit", "tls", "ip_family"},
		Requester:    gcpRequester{},
		Families: []string{
			"http_exporter_gcpmonitoring_calls_total", "http_exporter_gcpmonitoring_refused_calls_total", "http_exporter_gcpmonitoring_series_returned_total",
			"http_exporter_gcpmonitoring_failed_reads_total", "http_exporter_gcpmonitoring_duplicate_series_total", "http_exporter_gcpmonitoring_dropped_series_total",
		},
		Counters:    []fetch.TypeCounter{fetch.ResponsesCounter},
		Counts:      collectorCount,
		Status:      statusSection,
		StatusTitle: statusTitle,
		// A 429, the deadline or one type's failure leaves the rest read.
		ReadsInParts: true,
		ReadItem:     readItem,
		ReadPart:     readPart,
		Reads:        reads,
		ReadsNamed:   readsNamed,
		JSONDocument: func(c *model.Collector) string {
			if c.Request.Format != formatDocument && c.Request.Format != "" {
				return ""
			}
			return "the JSON document a gcpmonitoring collector makes of the time series it reads"
		},
		PromTextAnswer: func(c *model.Collector) string {
			if c.Request.Format == formatStackdriver || c.Request.Format == formatPrometheus {
				return "request.format " + c.Request.Format
			}
			return ""
		},
		CheckOverride:      fetch.HTTP.CheckIPFamilyOverride,
		CheckTargetRequest: func(_ *model.Collector, t *model.StaticTarget) error { return fetch.HTTP.CheckTargetTLS(t) },
		CheckFiles:         checkFiles,
		Follow:             follow,
		Templates:          gcpTemplates,
		TargetHint: func(*model.Collector) (string, string) {
			return "Project, folder or organization", "projects/my-project, folders/123 or organizations/456, or a shard of one: projects/my-project/shards/1of8"
		},
		AnswerHint: "Paste what the exporter makes of Cloud Monitoring's answers, as the Response of a run shows it: the JSON document, or, with format stackdriver_exporter or prometheus, the Prometheus text",
		UnusedParams: func(c *model.Collector, _ fetch.RequestOverrides, unused string) error {
			return fetch.UnusedParamsIn(c, unused, "its request.metrics' prefix, type and filter, its request.promql's queries, its user_project and lookback, or its label values")
		},
	})
	fetch.TemplateEscapers[templateKind] = func(where, name, value string) (string, error) {
		if !gcpValue.MatchString(value) {
			return "", fmt.Errorf("%s: the value of %s, %q, may hold only letters, digits and _ - . / : @ %% + ~, since it lands in a Cloud Monitoring filter or a PromQL query, where anything else could change it", where, name, value)
		}
		return value, nil
	}
}

// defaultRetry is a collector's retry when its own sets no key: twice, 2s
// apart, or as long as Google's Retry-After asks.
var defaultRetry = model.RetryConfig{Attempts: 2, Backoff: model.Duration(2 * time.Second), RetryAfter: true}

// gcpRequester is the gcpmonitoring request type's Requester.
type gcpRequester struct{}

// Validate checks a gcpmonitoring collector's request and fills in its
// defaults.
func (gcpRequester) Validate(c *model.Collector) error {
	r := gcpRequest(c)
	at := "request"
	if r.APIURL == "" {
		r.APIURL = defaultEndpoint
	}
	r.APIURL = strings.TrimRight(r.APIURL, "/")
	if u, err := url.Parse(r.APIURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s.api_url %q is no http or https URL of the API, without credentials, query or fragment", at, r.APIURL)
	}
	if fetch.IsSecretReference(r.CredentialsFile) {
		return fmt.Errorf("%s.credentials_file is a reference to a secret store; name the service account's key file", at)
	}
	// A call answered 429 or 503 is sent again, after what Google's
	// Retry-After asks, unless the collector writes a retry block of its
	// own; retry: {} sends none again.
	if reflect.ValueOf(c.Request.Retry).IsZero() {
		c.Request.Retry = defaultRetry
	}
	if c.Request.Format == "" {
		c.Request.Format = formatDocument
	}
	if len(r.PromQL) > 0 {
		return validatePromQL(c, at, r)
	}
	defaults(&r)
	if err := checkKeys(at, c, &r); err != nil {
		return err
	}
	if r.IngestDelay != ingestDelayAuto {
		if d, err := time.ParseDuration(r.IngestDelay); err != nil || d < 0 {
			return fmt.Errorf("%s.ingest_delay is %q; want auto, each type's own delay, or a duration such as 4m", at, r.IngestDelay)
		}
	}
	if err := checkUserProject(at, r.UserProject); err != nil {
		return err
	}
	for i, label := range r.MetadataLabels {
		if !metadataLabelPattern.MatchString(label) {
			return fmt.Errorf("%s.metadata_labels[%d] %q is no label of a series' metadata; write system.<name> or user.<name>, as system.machine_type", at, i, label)
		}
		if slices.Contains(r.MetadataLabels[:i], label) {
			return fmt.Errorf("%s.metadata_labels lists %s twice", at, label)
		}
		if field := metadataField(label); !slices.ContainsFunc(r.Metrics, func(m Metric) bool {
			return m.Aggregation != nil && slices.Contains(m.Aggregation.GroupBy, field)
		}) {
			return fmt.Errorf("%s.metadata_labels[%d] %s would always be empty: Cloud Monitoring returns only the metadata labels a reducer groups by; add %s to the aggregation.group_by of an entry of metrics", at, i, label, field)
		}
	}
	// A lookback a placeholder fills is checked when it is filled, the
	// alignment periods against it then.
	var lookback time.Duration
	if !fetch.HasPathParams(r.Lookback) {
		var err error
		if lookback, err = parseLookback(r.Lookback); err != nil {
			return fmt.Errorf("%s.lookback %w", at, err)
		}
	}
	for i, m := range r.Metrics {
		if a := m.Aggregation; a != nil && a.AlignmentPeriod == 0 && a.Aligner != "" && a.Aligner != "ALIGN_NONE" {
			aligned := *a
			aligned.AlignmentPeriod = model.Duration(minAlignmentPeriod)
			r.Metrics[i].Aggregation, m.Aggregation = &aligned, &aligned
		}
		if err := checkMetric(fmt.Sprintf("%s.metrics[%d]", at, i), m, lookback); err != nil {
			return err
		}
		if err := checkShardBy(fmt.Sprintf("%s.metrics[%d]", at, i), r.Scope, m); err != nil {
			return err
		}
		for j, before := range r.Metrics[:i] {
			if before.covers(m) {
				return fmt.Errorf("%s.metrics[%d] reads nothing: metrics[%d], %s, reads its types already, and a type is read once; write the narrower entry first, or read it in a collector of its own", at, i, j, before.Prefix+before.Type)
			}
		}
	}
	c.Request.Own = r
	return fetch.HTTP.ValidateRequest(c)
}

// covers says every type m may read is one e, an entry before it, reads
// already, as far as their text says: an entry a placeholder fills is not
// known before.
func (e Metric) covers(m Metric) bool {
	what := m.Prefix + m.Type
	if fetch.HasPathParams(e.Prefix+e.Type) || fetch.HasPathParams(what) {
		return false
	}
	if e.Type != "" {
		return e.Type == m.Type
	}
	return strings.HasPrefix(what, e.Prefix)
}

// metadataField is the group_by field of an entry of metadata_labels.
func metadataField(label string) string {
	group, name, _ := strings.Cut(label, ".")
	return "metadata." + group + "_labels." + name
}

// checkUserProject checks user_project as written: a project, or text a
// placeholder fills, held to one when it is filled.
func checkUserProject(at, u string) error {
	if u != "" && !fetch.HasPathParams(u) && !projectPattern.MatchString(strings.TrimPrefix(u, "projects/")) {
		return fmt.Errorf("%s.user_project %q is no project; write its ID, as my-project or projects/my-project", at, u)
	}
	return nil
}

// checkKeys checks the request's keys of one value each, at at.
func checkKeys(at string, c *model.Collector, r *GCPMonitoringConfig) error {
	switch {
	case len(r.Metrics) == 0:
		return fmt.Errorf("%s.metrics is required: list what to read, as - prefix: compute.googleapis.com/instance/cpu/, or ask PromQL queries in promql", at)
	case len(r.Metrics) > maxMetrics:
		return fmt.Errorf("%s.metrics has %d entries, more than %d", at, len(r.Metrics), maxMetrics)
	case !slices.Contains(scopes, r.Scope):
		return fmt.Errorf("%s.scope is %q; want own or scope", at, r.Scope)
	case c.Request.Format == formatPrometheus:
		return fmt.Errorf("%s.format prometheus is for promql, whose series keep their own names; metrics are answered in stackdriver_exporter's", at)
	case !slices.Contains(formats, c.Request.Format):
		return fmt.Errorf("%s.format is %q; want document or stackdriver_exporter", at, c.Request.Format)
	case c.Request.Format == formatStackdriver && c.Decoder.Type != "" && c.Decoder.Type != "auto" && c.Decoder.Type != "prometheus":
		return fmt.Errorf("decodes with %s, but request.format stackdriver_exporter answers Prometheus text; leave decoder.type out, or set prometheus", c.Decoder.Type)
	case r.Timestamps && c.Request.Format != formatStackdriver:
		return fmt.Errorf("%s.timestamps is for format stackdriver_exporter; a document carries each point's time as its end_time", at)
	case r.DescriptorTTL < 0:
		return fmt.Errorf("%s.descriptor_ttl is negative", at)
	case r.Concurrency < 1 || r.Concurrency > maxConcurrency:
		return fmt.Errorf("%s.concurrency is %d; want 1 to %d", at, r.Concurrency, maxConcurrency)
	case r.PageSize < 1 || r.PageSize > maxPageSize:
		return fmt.Errorf("%s.page_size is %d; want 1 to %d", at, r.PageSize, maxPageSize)
	case len(r.MetadataLabels) > maxMetadataLabels:
		return fmt.Errorf("%s.metadata_labels has %d entries, more than %d", at, len(r.MetadataLabels), maxMetadataLabels)
	}
	return nil
}

// defaults fills in what a request leaves out.
func defaults(r *GCPMonitoringConfig) {
	if r.Scope == "" {
		r.Scope = scopeOwn
	}
	if r.ActiveOnly == nil {
		yes := true
		r.ActiveOnly = &yes
	}
	if r.Lookback == "" {
		r.Lookback = defaultLookback
	}
	if r.IngestDelay == "" {
		r.IngestDelay = ingestDelayAuto
	}
	if r.DescriptorTTL == 0 {
		r.DescriptorTTL = model.Duration(defaultDescriptorTTL)
	}
	if r.Concurrency == 0 {
		r.Concurrency = defaultConcurrency
	}
	if r.PageSize == 0 {
		r.PageSize = defaultPageSize
	}
}

// parseLookback is a lookback as written, or as a placeholder filled it:
// a duration above zero.
func parseLookback(text string) (time.Duration, error) {
	d, err := time.ParseDuration(text)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("is %q; want a duration above zero, such as 5m", text)
	}
	return d, nil
}

// checkMetric checks an entry of request.metrics, where at names it, and
// its alignment period against window, the lookback, when it is known.
func checkMetric(at string, m Metric, window time.Duration) error {
	switch {
	case (m.Prefix == "") == (m.Type == ""):
		return fmt.Errorf("%s needs one of prefix, every type under it, and type, one type", at)
	case m.Prefix != "" && !fetch.HasPathParams(m.Prefix) && !isMetricType(m.Prefix):
		return fmt.Errorf("%s.prefix %q is no start of a metric type, such as compute.googleapis.com/instance/", at, m.Prefix)
	case m.Type != "" && !fetch.HasPathParams(m.Type) && (!isMetricType(m.Type) || !strings.Contains(m.Type, "/") || strings.HasSuffix(m.Type, "/")):
		return fmt.Errorf("%s.type %q is no metric type, such as compute.googleapis.com/instance/cpu/utilization", at, m.Type)
	case strings.ContainsFunc(m.Filter, func(r rune) bool { return r < 0x20 }):
		return fmt.Errorf("%s.filter has a control character", at)
	}
	a := m.Aggregation
	if a == nil {
		return nil
	}
	period := time.Duration(a.AlignmentPeriod)
	switch {
	case a.Aligner == "":
		return fmt.Errorf("%s.aggregation needs an aligner, and a reducer to combine series", at)
	case a.Aligner != "" && !slices.Contains(aligners, a.Aligner):
		return fmt.Errorf("%s.aggregation.aligner %q is none of Cloud Monitoring's, such as ALIGN_MEAN, ALIGN_RATE or ALIGN_DELTA", at, a.Aligner)
	case a.Reducer != "" && !slices.Contains(reducers, a.Reducer):
		return fmt.Errorf("%s.aggregation.reducer %q is none of Cloud Monitoring's, such as REDUCE_SUM or REDUCE_MEAN", at, a.Reducer)
	case a.Reducer != "" && a.Reducer != "REDUCE_NONE" && a.Aligner == "ALIGN_NONE":
		return fmt.Errorf("%s.aggregation.reducer %s needs an aligner other than ALIGN_NONE, as the API requires", at, a.Reducer)
	case len(a.GroupBy) > 0 && (a.Reducer == "" || a.Reducer == "REDUCE_NONE"):
		return fmt.Errorf("%s.aggregation.group_by needs a reducer, which combines the series of each group", at)
	case window > 0 && period > window:
		return fmt.Errorf("%s.aggregation.alignment_period %s is longer than request.lookback %s, which would read no aligned point; lengthen the lookback", at, period, window)
	case period < 0 || period%time.Second != 0:
		return fmt.Errorf("%s.aggregation.alignment_period %s is not whole seconds", at, period)
	case period > 0 && period < minAlignmentPeriod:
		return fmt.Errorf("%s.aggregation.alignment_period %s is shorter than %s, the least Cloud Monitoring takes", at, period, minAlignmentPeriod)
	}
	for j, field := range a.GroupBy {
		if !groupByPattern.MatchString(field) {
			return fmt.Errorf("%s.aggregation.group_by[%d] %q is no label, such as resource.labels.zone or metric.labels.response_code", at, j, field)
		}
	}
	return nil
}

// isMetricType says text is a metric type, or the start of one, with no
// part . or ..
func isMetricType(text string) bool {
	return metricTypePattern.MatchString(text) && !slices.ContainsFunc(strings.Split(text, "/"), func(part string) bool { return part == "." || part == ".." })
}

// groupByPattern is a field a reducer groups by.
var groupByPattern = regexp.MustCompile(`^(resource\.labels|metric\.labels|metadata\.system_labels)\.[A-Za-z0-9_.-]+$|^metadata\.user_labels\.[A-Za-z0-9_./-]+$|^(resource\.type|metric\.type|project)$`)

// CheckTarget checks a target: projects/<id>, a bare project ID,
// folders/<number> or organizations/<number>, the last two with scope scope
// and user_project, or a shard of one of them.
func (gcpRequester) CheckTarget(c *model.Collector, target string, _ bool) error {
	name, part, err := parseTarget(target)
	if err != nil {
		return err
	}
	r := gcpRequest(c)
	if !strings.HasPrefix(name, "projects/") {
		if len(r.PromQL) > 0 {
			return fmt.Errorf("names %s, but a PromQL query runs on a project, and reads every project its metrics scope monitors; name the scoping project", target)
		}
		if r.Scope == scopeOwn {
			return fmt.Errorf("names %s, but scope own reads one project's series; read a folder or an organization with scope scope", target)
		}
		if r.UserProject == "" {
			return fmt.Errorf("names %s, but a folder or an organization needs request.user_project, the project its metric types are listed in, which Cloud Monitoring lists for a project alone", target)
		}
		if slices.ContainsFunc(r.Metrics, func(m Metric) bool { return m.ShardBy == shardByProject }) {
			return fmt.Errorf("names %s, but shard_by project splits the projects a scoping project's metrics scope monitors, which a folder or an organization has none of; name the scoping project, or leave shard_by out", target)
		}
	}
	if len(r.PromQL) > 0 && part.Count > len(r.PromQL) {
		return fmt.Errorf("names shard %d of %d, but a PromQL query is one shard's, and the collector asks %d; make no more shards than queries", part.Index+1, part.Count, len(r.PromQL))
	}
	return nil
}

// resourceName is the name a target gives a call, projects/<id>,
// folders/<number> or organizations/<number>.
func resourceName(target string) (string, error) {
	kind, id, found := strings.Cut(strings.TrimSpace(target), "/")
	if !found {
		kind, id = "projects", kind
	}
	switch {
	case kind == "projects" && projectPattern.MatchString(id),
		(kind == "folders" || kind == "organizations") && numberPattern.MatchString(id):
		return kind + "/" + id, nil
	}
	return "", fmt.Errorf("has the target %q, which is no project, folder or organization; write projects/<id>, a project's ID alone, folders/<number> or organizations/<number>", target)
}

// Label is the url label of a request: its target's name.
func (gcpRequester) Label(target string, _ *model.Collector, _ fetch.RequestOverrides) (string, error) {
	return targetName(target)
}

// Method is the http_method label of a request.
func (gcpRequester) Method(*model.Collector, fetch.RequestOverrides) string { return "READ" }

// Display is a target as logs show it.
func (gcpRequester) Display(target string) string {
	if name, err := targetName(target); err == nil {
		return name
	}
	return fetch.WithoutControls(target)
}

// gcpTemplates are the type's templated keys: each entry's prefix, type
// and filter, user_project and lookback.
func gcpTemplates(c *model.Collector, _ fetch.RequestOverrides) []fetch.TemplateField {
	r := gcpRequest(c)
	var out []fetch.TemplateField
	add := func(where, text string) {
		if fetch.HasPathParams(text) {
			out = append(out, fetch.TemplateField{Where: where, Text: text, Kind: templateKind})
		}
	}
	for i, m := range r.Metrics {
		add(fmt.Sprintf("request.metrics[%d].prefix", i), m.Prefix)
		add(fmt.Sprintf("request.metrics[%d].type", i), m.Type)
		add(fmt.Sprintf("request.metrics[%d].filter", i), m.Filter)
	}
	for i, q := range r.PromQL {
		add(fmt.Sprintf("request.promql[%d].query", i), q.Query)
	}
	add("request.user_project", r.UserProject)
	add("request.lookback", r.Lookback)
	return out
}

// checkFiles reads the key file a collector names, as a scrape would, for
// --dry-run.
func checkFiles(c *model.Collector, _ *model.StaticTarget) []string {
	file := gcpRequest(c).CredentialsFile
	if file == "" {
		return nil
	}
	if _, err := fetch.ReadCredentialFile(file); err != nil {
		return []string{fmt.Sprintf("collector %q request.credentials_file: %v", c.Name, err)}
	}
	return nil
}

// gcpKeyRules is what the configuration schema says of the type's own keys.
func gcpKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"api_url":                                {"description": "gcpmonitoring: the URL of Cloud Monitoring's API, https://monitoring.googleapis.com unless set, such as a private endpoint."},
		"credentials_file":                       {"description": "gcpmonitoring: a service account's key file, used in place of the metadata server's token (Workload Identity, the VM's account); the GOOGLE_APPLICATION_CREDENTIALS environment variable names one when left out. The account needs roles/monitoring.viewer."},
		"metrics":                                {"minItems": 1, "maxItems": maxMetrics, "description": "gcpmonitoring, required unless promql is written: what is read, each entry every type under a prefix or one type, with a filter and an aggregation. See docs/GCPMONITORING.md#a-collector."},
		"promql":                                 {"minItems": 1, "maxItems": maxQueries, "description": "gcpmonitoring, in place of metrics: PromQL instant queries asked of the target project, which read every project its metrics scope monitors, each answering an instant vector or a scalar. See docs/GCPMONITORING.md#promql-queries."},
		"promql[].query":                         {"minLength": 1, "description": "A PromQL query, as Cloud Monitoring names metrics in PromQL, such as sum by (zone) (compute_googleapis_com:instance_cpu_utilization). May hold {{param_<name>}} placeholders, whose values may hold only letters, digits and _ - . / : @ % + ~."},
		"promql[].name":                          {"pattern": promNameSchema, "description": "The name of the query's series, in place of each series' own; required for a query whose series have none, as an aggregation's, or that answers a scalar."},
		"metrics[].prefix":                       {"minLength": 1, "description": "Every metric type that starts with it, as metricDescriptors.list lists them, such as compute.googleapis.com/instance/cpu/. May hold {{param_<name>}} placeholders."},
		"metrics[].type":                         {"minLength": 1, "description": "One metric type, such as loadbalancing.googleapis.com/https/request_count. May hold {{param_<name>}} placeholders."},
		"metrics[].filter":                       {"description": "A Cloud Monitoring filter ANDed with the entry's type, such as resource.labels.zone = starts_with(\"europe-\"). May hold {{param_<name>}} placeholders, whose values may not change the filter."},
		"metrics[].shard_by":                     {"enum": schemarule.OptionalEnum(shardBys), "description": "What splits the entry's reads over the shards of a target, such as projects/eu-monitoring/shards/1of8: type, the default, reads each type in one shard; project, with scope: scope, reads each in every shard, of a part of the monitored projects, for types with more series than one shard should read. See docs/GCPMONITORING.md#shards."},
		"metrics[].aggregation":                  {"description": "The read's aggregation, as the API names its parts: alignment_period, aligner (ALIGN_...), reducer (REDUCE_...) and group_by. A reducer returns one series per group, the lever on what a read costs."},
		"metrics[].aggregation.aligner":          {"enum": aligners, "description": "The per-series aligner."},
		"metrics[].aggregation.alignment_period": {"not": schemarule.LeastDuration(minAlignmentPeriod, true), "description": "The period the aligner makes one point of, whole seconds, 60s unless set and at least; no longer than lookback."},
		"metrics[].aggregation.reducer":          {"enum": schemarule.OptionalEnum(reducers), "description": "The cross-series reducer; it needs an aligner."},
		"metrics[].aggregation.group_by":         {"items": map[string]any{"type": "string", "pattern": groupByPattern.String()}, "description": "The labels a reducer keeps a series for each value of, such as resource.labels.zone."},
		"scope":                                  {"enum": schemarule.OptionalEnum(scopes), "description": "gcpmonitoring: own, the default, reads the target project's series alone; scope reads every project the target's metrics scope monitors, one call per metric type, each series keeping its own project_id. See docs/GCPMONITORING.md#regional-scoping-projects."},
		"user_project":                           {"description": "gcpmonitoring: the project a call is billed to, sent as X-Goog-User-Project; the project the call names when left out. Required for a folder or an organization target, whose metric types are listed in it. May hold {{param_<name>}} placeholders."},
		"active_only":                            {"description": "gcpmonitoring: list only the types with data in about the last 25 hours (activeOnly), so a prefix's unused types cost no call; true unless set false."},
		"metadata_labels":                        {"maxItems": maxMetadataLabels, "uniqueItems": true, "items": map[string]any{"type": "string", "pattern": metadataLabelPattern.String()}, "description": "gcpmonitoring: labels from each series' metadata, system.<name> or user.<name>, such as system.machine_type, written metadata_system_<name> and metadata_user_<name>. Cloud Monitoring returns only those a reducer groups by, so each must be in an entry's aggregation.group_by, as metadata.system_labels.machine_type."},
		"lookback":                               {"pattern": lookbackPattern, "description": "gcpmonitoring: how far back a read looks, 5m unless set; the newest point of each series in it is kept. May be a {{param_<name>}} placeholder, so a static target sets its own, such as {{param_lookback:5m}}."},
		"ingest_delay":                           {"description": "gcpmonitoring: auto, the default, ends each type's window its descriptor's ingest delay ago; a duration ends every type's that long ago."},
		"descriptor_ttl":                         {"description": "gcpmonitoring: how long a listing of a prefix's types is kept, and so the longest a new metric type waits to be read, 5m unless set. Collectors and targets that list the same prefix of the same project share a listing, kept for the shortest they set."},
		"concurrency":                            {"minimum": 0, "maximum": maxConcurrency, "description": "gcpmonitoring: how many types a scrape reads at once, 4 unless set."},
		"page_size":                              {"minimum": 0, "maximum": maxPageSize, "description": "gcpmonitoring: the points a page of a read holds at most, 10000 unless set."},
		"timestamps":                             {"description": "gcpmonitoring, with format stackdriver_exporter: each sample carries its point's end time, so Prometheus stores when Google measured it."},
	}
}

// follow drops the kept state of the collectors no longer in force, and the
// status page's rows of the static targets that are not.
func follow(collectors []model.Collector, targets []model.StaticTarget) {
	names := map[string]bool{}
	files := map[string]bool{}
	for i := range collectors {
		if collectors[i].Request.Type == fetch.RequestTypeGCPMonitoring {
			names[collectors[i].Name] = true
			files[gcpRequest(&collectors[i]).CredentialsFile] = true
		}
	}
	keepAccounts(func(collector string) bool { return names[collector] })
	keepStatus(func(collector string) bool { return names[collector] }, targets)
	fetch.ForgetSharedGCPTokens(fetch.GCPMonitoringReadScope, func(file string) bool { return files[file] })
}
