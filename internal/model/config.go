package model

import (
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a Go duration as the configuration writes it: 500ms, 30s, 1m30s.
type Duration time.Duration

// UnmarshalYAML reads a duration, reporting a bad one with its line like any
// other decoding error, so every problem in the file is reported at once.
//
// A negative amount stays negative however small. Go reads -0.4ns as zero,
// which a key that takes zero would accept while the schemas refuse the minus
// sign. A text with a minus sign and a nonzero digit that comes to zero is
// therefore read as -1ns, which each key refuses like -5s. A signed zero,
// -0s, has no such digit and stays zero.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return lineError(n, "expected a duration such as 30s, not %s", describeNode(n))
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return lineError(n, "%q is not a duration; write one such as 500ms, 30s or 1m30s", n.Value)
	}
	if v == 0 && strings.HasPrefix(n.Value, "-") && strings.ContainsAny(n.Value, "123456789") {
		v = -1
	}
	*d = Duration(v)
	return nil
}

// Config is the configuration file: its collectors, the files of further
// collectors, the OTLP export and the settings of the exporter's own web
// endpoints.
type Config struct {
	Collectors []Collector `yaml:"collectors"`
	// CollectorFiles lists further files of collectors, as paths or glob
	// patterns relative to the configuration file (config/collectorfiles.go).
	CollectorFiles []string `yaml:"collector_files"`
	// Defaults are what the collectors of the configuration file take for
	// the keys they do not write (defaults.go); nil when it has no defaults
	// block. Each collector file has its own.
	Defaults *CollectorDefaults `yaml:"defaults"`
	OTLP     OTLPConfig         `yaml:"otlp"`
	Web      WebConfig          `yaml:"web"`
	// DeniedTargets are hosts, globs, addresses and networks no collector
	// may reach, added to each one's own request.denied_targets but an
	// s3file collector's (fetch.MergeDeniedTargets).
	DeniedTargets []string `yaml:"denied_targets"`
	// RateLimits bounds how fast the http and graphite requests of every
	// collector together ask a host, for an API whose quota is the host's
	// rather than one collector's (fetch/hostratelimit.go).
	RateLimits []HostRateLimit `yaml:"rate_limits"`
	// SecretStores are the stores a credential may be read from in place
	// of a file: a key that names a credential file may hold a reference,
	// secret://<store>/<path>#<field>, to one (fetch/secretstore.go).
	SecretStores []SecretStore `yaml:"secret_stores"`
	// CollectorSources records the file each collector was defined in, and
	// LoadedCollectorFiles the collector files read, in order. Neither is read
	// from the document.
	CollectorSources     map[string]string `yaml:"-"`
	LoadedCollectorFiles []string          `yaml:"-"`
	// Deprecations lists the deprecated spellings that Validate accepted
	// and normalised, one message each, for startup, reload and --dry-run to
	// report. None exists at present. Not read from the document.
	Deprecations []string `yaml:"-"`
	// Warnings lists what Validate accepted but the operator should know
	// about, such as a collector that leaves its decoder to each response, one
	// message each, reported like Deprecations.
	Warnings []string `yaml:"-"`
}

// WebConfig is the web block: the exporter's own HTTP endpoints.
type WebConfig struct {
	BasicAuth   *ExporterBasicAuth `yaml:"basic_auth"`
	SelfMetrics SelfMetricsConfig  `yaml:"self_metrics"`
}

// SelfMetricsConfig controls how much the exporter reports about itself.
type SelfMetricsConfig struct {
	// Groups chooses the groups of families published, each on or off, a
	// group left out at its default (On).
	Groups SelfMetricGroups `yaml:"groups"`
	// CreatedTimestamps writes a _created sample, the time the series began
	// counting, after each of the exporter's own counters, histograms and
	// summaries in an OpenMetrics answer. Opt-in, as in Prometheus' Go
	// client: a Prometheus without the created-timestamp feature stores
	// every _created line as another series.
	CreatedTimestamps bool `yaml:"created_timestamps"`
	// NativeHistograms answers a scraper that asks for Prometheus's protobuf
	// format in that format, with native buckets on the exporter's own
	// duration histograms beside the classic ones. Unset means true (only a
	// scraper that asks for protobuf gets it; the text formats are
	// unchanged); false answers every scraper in text. See
	// NativeHistogramsEnabled.
	NativeHistograms *bool `yaml:"native_histograms"`
}

// NativeHistogramsEnabled reports whether the self-metrics answer in
// protobuf, with native histograms, a scraper that asks for it.
func (c SelfMetricsConfig) NativeHistogramsEnabled() bool {
	return c.NativeHistograms == nil || *c.NativeHistograms
}

// SelfMetricGroups is web.self_metrics.groups: each group of the
// self-metric families on or off, nil for its default. The core group,
// whether the exporter and its collectors work, is always on and has no
// switch.
type SelfMetricGroups struct {
	Errors     *bool `yaml:"errors"`
	Capacity   *bool `yaml:"capacity"`
	Features   *bool `yaml:"features"`
	Runtime    *bool `yaml:"runtime"`
	Details    *bool `yaml:"details"`
	Python     *bool `yaml:"python"`
	Histograms *bool `yaml:"histograms"`
	Answers    *bool `yaml:"answers"`
	// PerRequest copies every per-collector family per collector, request
	// URL and method. Section 22 warns against unbounded self-metric
	// labels, so it is off by default and the requests tracked are capped.
	PerRequest   *bool                  `yaml:"per_request"`
	Integrations SelfMetricIntegrations `yaml:"integrations"`
	// Types switches the families of one request type, by its name, such
	// as sql: false; a type left out is on, and one switched on must be of
	// the build.
	Types map[string]bool `yaml:"types"`
}

// SelfMetricIntegrations is web.self_metrics.groups.integrations: the
// families of each integration on or off, nil for its default. Each is
// published only while its integration is in use.
type SelfMetricIntegrations struct {
	OTLP         *bool `yaml:"otlp"`
	Allocator    *bool `yaml:"allocator"`
	Discovery    *bool `yaml:"discovery"`
	SecretStores *bool `yaml:"secret_stores"`
	Debug        *bool `yaml:"debug"`
}

// SelfMetricGroup names a group of self-metric families, an integration's
// as integrations.<name>.
type SelfMetricGroup string

// The groups of the self-metric families.
const (
	SelfMetricsCore         SelfMetricGroup = "core"
	SelfMetricsErrors       SelfMetricGroup = "errors"
	SelfMetricsCapacity     SelfMetricGroup = "capacity"
	SelfMetricsFeatures     SelfMetricGroup = "features"
	SelfMetricsRuntime      SelfMetricGroup = "runtime"
	SelfMetricsDetails      SelfMetricGroup = "details"
	SelfMetricsPython       SelfMetricGroup = "python"
	SelfMetricsHistograms   SelfMetricGroup = "histograms"
	SelfMetricsAnswers      SelfMetricGroup = "answers"
	SelfMetricsPerRequest   SelfMetricGroup = "per_request"
	SelfMetricsOTLP         SelfMetricGroup = "integrations.otlp"
	SelfMetricsAllocator    SelfMetricGroup = "integrations.allocator"
	SelfMetricsDiscovery    SelfMetricGroup = "integrations.discovery"
	SelfMetricsSecretStores SelfMetricGroup = "integrations.secret_stores"
	SelfMetricsDebug        SelfMetricGroup = "integrations.debug"
)

// SelfMetricsType is the group of a request type's own families,
// types.<type>, which is on unless web.self_metrics.groups.types switches
// it off.
func SelfMetricsType(requestType string) SelfMetricGroup {
	return SelfMetricGroup(selfMetricsTypePrefix + requestType)
}

const selfMetricsTypePrefix = "types."

// On reports whether group is published: as written, or by its default.
// The core group, and a request type's left out, are always on; those an
// operator alerts on are on by default, the details and what costs many
// series off.
func (c SelfMetricsConfig) On(group SelfMetricGroup) bool {
	on, _ := c.State(group)
	return on
}

// State reports whether group is published, and whether the configuration
// writes it (false for a group at its default, and for core, which has no
// switch).
func (c SelfMetricsConfig) State(group SelfMetricGroup) (bool, bool) {
	if requestType, ok := strings.CutPrefix(string(group), selfMetricsTypePrefix); ok {
		on, set := c.Groups.Types[requestType]
		return on || !set, set
	}
	g, i := c.Groups, c.Groups.Integrations
	written, byDefault := (*bool)(nil), true
	switch group {
	case SelfMetricsCore:
	case SelfMetricsErrors:
		written = g.Errors
	case SelfMetricsCapacity:
		written = g.Capacity
	case SelfMetricsFeatures:
		written = g.Features
	case SelfMetricsRuntime:
		written = g.Runtime
	case SelfMetricsDetails:
		written, byDefault = g.Details, false
	case SelfMetricsPython:
		written, byDefault = g.Python, false
	case SelfMetricsHistograms:
		written, byDefault = g.Histograms, false
	case SelfMetricsAnswers:
		written, byDefault = g.Answers, false
	case SelfMetricsPerRequest:
		written, byDefault = g.PerRequest, false
	case SelfMetricsOTLP:
		written = i.OTLP
	case SelfMetricsAllocator:
		written = i.Allocator
	case SelfMetricsDiscovery:
		written = i.Discovery
	case SelfMetricsSecretStores:
		written = i.SecretStores
	case SelfMetricsDebug:
		written = i.Debug
	}
	if written != nil {
		return *written, true
	}
	return byDefault, false
}

// ExporterBasicAuth is web.basic_auth, the credentials a client must present
// to the exporter's endpoints.
type ExporterBasicAuth struct {
	Enabled  bool   `yaml:"enabled"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	// UsernameFile and PasswordFile read the credential from files instead,
	// such as a mounted Kubernetes Secret, so it stays out of the
	// configuration; see config/webauth.go.
	UsernameFile string `yaml:"username_file"`
	PasswordFile string `yaml:"password_file"`
}

// UnmarshalYAML reads web.basic_auth, refusing credentials that enabled does
// not switch on or off (decodeSwitchedBlock).
func (a *ExporterBasicAuth) UnmarshalYAML(n *yaml.Node) error {
	type plain ExporterBasicAuth
	return decodeSwitchedBlock(n, (*plain)(a), "model.ExporterBasicAuth", "web.basic_auth")
}

// Collector is one entry of collectors: how to reach a target, read its
// response and turn it into metrics. Probes name it with ?collector=.
type Collector struct {
	Name string `yaml:"name"`
	// MetricsPrefix, when set, is joined with "_" to the front of every metric
	// the collector exports; see transform/metricsprefix.go.
	MetricsPrefix string        `yaml:"metrics_prefix"`
	Request       RequestConfig `yaml:"request"`
	// Answer is what an http collector with request.then reads: last, the
	// last step's answer, or all, one JSON document of every answer
	// (ChainAnswerLast when left out). See fetch/chain.go.
	Answer    string          `yaml:"answer"`
	Response  ResponseConfig  `yaml:"response"`
	Decoder   DecoderConfig   `yaml:"decoder"`
	Transform TransformConfig `yaml:"transform"`
	Metrics   []MetricRule    `yaml:"metrics"`
	// Derived computes series from the collector's own series once its
	// transform made them; see transform/derived.go.
	Derived       []DerivedRule `yaml:"derived,omitempty"`
	ErrorHandling ErrorHandling `yaml:"error_handling"`
	Limits        Limits        `yaml:"limits"`
	// Cache answers repeats of a probe from memory, and can stand in for a
	// trip that fails; see exporter/cache.go.
	Cache CacheConfig `yaml:"cache"`
	// Coalesce shares one upstream request among identical probes that arrive
	// while it is in flight. Unset means true; see exporter/probeflight.go.
	Coalesce *bool `yaml:"coalesce"`
	// MaxConcurrentProbes bounds the collector's trips to its targets at
	// once; unset or 0 means DefaultMaxConcurrentProbes. See exporter/triplimit.go.
	MaxConcurrentProbes int `yaml:"max_concurrent_probes"`
	// FailureBackoff, when set, stops the collector's probes and static
	// target scrapes from contacting a target that keeps failing, for a
	// while that grows with each further failure. Nil leaves every trip to
	// the target. See exporter/backoff.go.
	FailureBackoff *FailureBackoffConfig `yaml:"failure_backoff,omitempty"`
	// ReportFailures answers every probe of the collector with an
	// exposition and 200, never 502: the ProbeSeriesNames series report
	// success, duration and the failed stage, for an uptime check that
	// alerts on them instead of on the scrape failing. Static targets are
	// unaffected. See exporter/probereport.go.
	ReportFailures bool `yaml:"report_failures"`
	// NameEscaping says what to do with a metric or label name that is not a
	// classic Prometheus name: fail, the default, underscores or values. See
	// transform/nameescaping.go.
	NameEscaping string `yaml:"name_escaping"`
	// MetricNameValidationScheme is Prometheus's name setting: legacy, the
	// default, restricts exported names to the classic characters, with
	// NameEscaping handling others; utf8 accepts any UTF-8 name, as
	// Prometheus 3 does, escaped per scraper (exporter/nameescaping.go).
	MetricNameValidationScheme string `yaml:"metric_name_validation_scheme"`
	// Lint says which rules of the metric lint (transform/lint.go) are not
	// applied to the collector's series: advice --dry-run and the debug
	// report give, which never fails anything.
	Lint LintConfig `yaml:"lint"`
	// LabelParams is the {{param_...}} placeholders of the collector's label
	// values, parsed once at load (labelparams.go); nil when there are none,
	// as for nearly every collector. Derived from transform.labels and the
	// rules' labels; not a configuration key.
	LabelParams *LabelParams `yaml:"-"`
	// ExpressionParams is what the collector's jq or yq expressions read of
	// the probe's parameters as $params, nil when they read nothing of it.
	ExpressionParams *ExpressionParams `yaml:"-"`
	// TransformClock is what the collector's expressions and scripts read
	// of the scrape's clock ($scrape_time and $last_success, or
	// scrape_time and last_success; fetch.TransformClockUseOf). Since is
	// set when one reads the last success, which the exporter then keeps
	// for each of the collector's targets.
	TransformClock ClockUse `yaml:"-"`
	// Clock says what the collector's request holds of clock placeholders
	// ({{date}} and the rest), found once when the configuration loads
	// (fetch.ClockUseOf); the zero value, as nearly every collector's, when
	// it holds none. It is no key of the configuration.
	Clock ClockUse `yaml:"-"`
	// DescriptorFilesUnread says the configuration was loaded without
	// opening the files it names (config.WithoutNamedFiles), as the target
	// allocator loads it: a grpc collector's protoset_file and proto_files
	// are not read, so its method and messages, and those of its static
	// targets, are not checked against them. Not a configuration key.
	DescriptorFilesUnread bool `yaml:"-"`
	// RequestNotMade says the collector's request block is never sent: the
	// debug page's playground (config.ParseCollector), which reads only a
	// pasted response or what a configured collector fetched. The file keys
	// that a request would read, which the playground may not set, are then
	// not required. Not a configuration key.
	RequestNotMade bool `yaml:"-"`
	// TimingsUnread says no rule or script of the collector reads $timings
	// or $remote_ip (transform.ReadsTimings), so its requests are traced only
	// in a debug run (fetch). It is set at load; a collector built otherwise
	// has it false and is timed. Not a configuration key.
	TimingsUnread bool `yaml:"-"`
	// FromDefaults are the paths of the keys that the collector took from
	// its file's defaults block (CollectorDefaults.ApplyTo), for errors and
	// the dry run to mention. Not a configuration key, and not part of the
	// collector's identity: writing a value is the same as taking it from
	// defaults.
	FromDefaults []string `yaml:"-"`
	// Written is the mapping that the collector's file writes, with its
	// references unexpanded, aliases and merge keys resolved and the keys
	// from defaults added (config.recordWritten), for the debug page; nil
	// for a collector not read from a file. Not a configuration key, and
	// not part of the collector's identity.
	Written *yaml.Node `yaml:"-" json:"-"`
	// WrittenBlocks are the folded block scalars (>, >-) of Written as the
	// file writes them, in Written's order, depth first: the header and the
	// lines, which the folded value no longer has, so the debug page can
	// show a statement on its original lines. Empty for one whose lines
	// could not be determined; nil when Written has none.
	WrittenBlocks []WrittenBlock `yaml:"-" json:"-"`
	// RetryBudget is what the collector's retry budget counted
	// (request.retry.budget), its probes' and static target scrapes'
	// together: fetch's, which checking the request gives each collector,
	// so a reload starts it afresh. Not a configuration key, and not part of
	// the collector's identity.
	RetryBudget any `yaml:"-" json:"-"`
}

// The series a probe of a collector with report_failures carries besides
// the collector's own, which no rule of such a collector may produce.
const (
	ProbeSuccessMetric     = "http_exporter_probe_success"
	ProbeElapsedMetric     = "http_exporter_probe_elapsed_seconds"
	ProbeFailedStageMetric = "http_exporter_probe_failed_stage"
)

// ProbeSeriesNames are the names of the series of report_failures.
var ProbeSeriesNames = []string{ProbeSuccessMetric, ProbeElapsedMetric, ProbeFailedStageMetric}

// SecretStore is an entry of secret_stores: a store that the exporter reads
// credentials from, kept in memory for CacheTTL and never written to disk.
// Type is a kind registered by the fetch package (fetch.SecretStoreType):
// vault, HashiCorp Vault's HTTP API at Address, logged in to as Auth says;
// gcp, Google Cloud Secret Manager for Project; or aws, AWS Secrets Manager
// in Region. Name, Type, CacheTTL, MaxStale and Timeout apply to every type;
// each other key belongs to the types that list it (SecretStoreType.Keys),
// and a new type adds its keys here.
type SecretStore struct {
	// Name is what a reference names the store by, and the store label of
	// its self-metrics.
	Name string `yaml:"name"`
	Type string `yaml:"type"`
	// Address, Namespace, Auth and TLS are vault's: the server's URL, the
	// Vault Enterprise namespace, how the exporter logs in and how the
	// server's certificate is verified.
	Address   string           `yaml:"address"`
	Namespace string           `yaml:"namespace"`
	Auth      *SecretStoreAuth `yaml:"auth"`
	TLS       TLSConfig        `yaml:"tls"`
	// Project and CredentialsFile are gcp's: the project whose secrets are
	// read, and a service account's key file, in place of the metadata
	// server's token.
	Project         string `yaml:"project"`
	CredentialsFile string `yaml:"credentials_file"`
	// Region is aws's; the SDK's own configuration says it when left out.
	Region string `yaml:"region"`
	// Endpoint is the API's URL in place of the public one, of gcp and
	// aws: a private endpoint.
	Endpoint string `yaml:"endpoint"`
	// CacheTTL is how long a secret is used before the store is asked
	// again (5m when unset). MaxStale is how long beyond that it is still
	// used while the store cannot be reached (1h when unset, never when 0).
	// Timeout bounds one request to the store (5s when unset).
	CacheTTL *Duration `yaml:"cache_ttl"`
	MaxStale *Duration `yaml:"max_stale"`
	Timeout  Duration  `yaml:"timeout"`
}

// SecretStoreAuth is a vault store's auth block. Method is token (the token
// of TokenFile or of VAULT_TOKEN), kubernetes (logs in as Role with the
// service account token of JWTFile), or approle (logs in with RoleID and the
// secret id of SecretIDFile or of VAULT_SECRET_ID). Mount is where the auth
// method is mounted, kubernetes or approle when unset.
type SecretStoreAuth struct {
	Method       string `yaml:"method"`
	TokenFile    string `yaml:"token_file"`
	Role         string `yaml:"role"`
	Mount        string `yaml:"mount"`
	JWTFile      string `yaml:"jwt_file"`
	RoleID       string `yaml:"role_id"`
	SecretIDFile string `yaml:"secret_id_file"`
}

// SecretStoreAuthMethods are the values of a vault store's auth.method.
var SecretStoreAuthMethods = []string{"token", "kubernetes", "approle"}

// ErrorHandling is a collector's error_handling block: the policy, fail, log
// or ignore, for a failed fetch, decode or transform, and whether a missing
// value fails its metric rule.
type ErrorHandling struct {
	OnFetchError     string `yaml:"on_fetch_error"`
	OnDecodeError    string `yaml:"on_decode_error"`
	OnTransformError string `yaml:"on_transform_error"`
	AllowMissingKeys bool   `yaml:"allow_missing_keys"`
}

// Limits is a collector's limits block: bounds on what one scrape may read,
// produce and spend. Zero means the default.
type Limits struct {
	MaxResponseBytes ByteSize `yaml:"max_response_bytes"`
	MaxMetrics       int      `yaml:"max_metrics"`
	// MaxSeriesPerMetric bounds the series of one metric name in a scrape;
	// 0 leaves only MaxMetrics.
	MaxSeriesPerMetric int `yaml:"max_series_per_metric"`
	// MaxDocumentNodes bounds the values a decoded response holds
	// (decode/nodecount.go); 0 leaves them unbounded.
	MaxDocumentNodes    int      `yaml:"max_document_nodes"`
	MaxLabelsPerMetric  int      `yaml:"max_labels_per_metric"`
	MaxLabelValueLength int      `yaml:"max_label_value_length"`
	MaxMetricNameLength int      `yaml:"max_metric_name_length"`
	MaxLabelNameLength  int      `yaml:"max_label_name_length"`
	MaxHelpLength       int      `yaml:"max_help_length"`
	ScriptTimeout       Duration `yaml:"script_timeout"`
	MaxOutputBytes      ByteSize `yaml:"max_output_bytes"`
	// MaxScriptMemory bounds the address space of the collector's Python
	// workers; 0 leaves it unbounded.
	MaxScriptMemory ByteSize `yaml:"max_script_memory"`
	// MaxExpressionMemory bounds what the exporter's memory may grow by
	// while a jq or yq transform of the collector runs.
	MaxExpressionMemory ByteSize `yaml:"max_expression_memory"`
	MaxCacheEntries     int      `yaml:"max_cache_entries"`
}

// CollectorByName returns the collector of cfg with the given name, or nil.
func CollectorByName(cfg *Config, name string) *Collector {
	for i := range cfg.Collectors {
		if cfg.Collectors[i].Name == name {
			return &cfg.Collectors[i]
		}
	}
	return nil
}
