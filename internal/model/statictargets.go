package model

import (
	"cmp"
	"math"
	"reflect"
	"time"

	"gopkg.in/yaml.v3"
)

// StaticTargetFile is the optional static target document, loaded with
// --static-targets.file. Its targets are scraped by the exporter itself, each
// on its own interval, and their latest results are served together on the
// static targets endpoint (--web.static-targets-path) for Prometheus to scrape.
// A target with export_via_otlp is also delivered over OTLP.
type StaticTargetFile struct {
	// Interval is how often a target that sets none is scraped. Required.
	Interval Duration `yaml:"interval"`
	// Concurrency is how many targets are scraped at once; when unset or 0,
	// ScrapeConcurrency works it out from the targets.
	Concurrency int            `yaml:"concurrency"`
	Targets     []StaticTarget `yaml:"targets"`
	// Discovered are the file's discovered_targets entries, and Written how
	// many of Targets the file writes; those after them are the entries'
	// targets, as their sources last found them (config/staticdiscovery.go).
	Discovered []DiscoveredEntry `yaml:"-"`
	Written    int               `yaml:"-"`
	// Observers and Rules are the file's discovery rules, in a build that
	// has them (config/staticrules.go): its dns_sd observers, and its
	// discovered_targets entries that name them, which make the targets
	// after the entries'. Rules is the config package's own.
	Observers []DiscoverySource `yaml:"-"`
	Rules     any               `yaml:"-"`
}

// DefaultStaticTargetConcurrency is the least number of static targets that
// are scraped at once when the file does not say.
const DefaultStaticTargetConcurrency = 8

// defaultScrapeTime is how long the file's scrapes may take on average with
// the concurrency a file is given that sets none, in seconds. Most take
// milliseconds, and a few that wait for a dead target take their whole
// timeout.
const defaultScrapeTime = 2

// ScrapeConcurrency is how many of the file's targets are scraped at once.
// For a file that does not say, it is what its targets need: as many as come
// due in defaultScrapeTime, and at least DefaultStaticTargetConcurrency. With
// a fixed number, a file of many targets lost turns for want of a slot. It
// goes through the targets.
func (f *StaticTargetFile) ScrapeConcurrency() int {
	switch {
	case f == nil:
		return DefaultStaticTargetConcurrency
	case f.Concurrency > 0:
		return f.Concurrency
	}
	perSecond := 0.0
	for i := range f.Targets {
		if interval := time.Duration(f.Targets[i].Interval); interval > 0 {
			perSecond += 1 / interval.Seconds()
		}
	}
	return max(DefaultStaticTargetConcurrency, int(math.Ceil(perSecond*defaultScrapeTime-1e-9)))
}

// StaticTarget describes one fully specified request. Every per-scrape
// parameter the /probe endpoint accepts is available here, alongside the labels
// and, for a target exported over OTLP, the resource identity it carries.
type StaticTarget struct {
	Name      string `yaml:"name"`
	Collector string `yaml:"collector"`
	Target    string `yaml:"target"`
	// Interval is how often the target is scraped, whatever Prometheus scrapes
	// the endpoint on and otlp.interval exports on. Validation fills it from
	// the file's interval, so it is always set on a loaded target.
	Interval Duration            `yaml:"interval"`
	Request  TargetRequestConfig `yaml:"request"`
	Labels   map[string]string   `yaml:"labels"`
	// ExportViaOTLP delivers the target's results over OTLP as well, on
	// otlp.interval, besides serving them on the static targets endpoint.
	ExportViaOTLP bool `yaml:"export_via_otlp"`
	// OTLP is the target's OTLP resource identity; only with ExportViaOTLP.
	OTLP TargetOTLPConfig `yaml:"otlp"`
	// Params fills the collector's {{param_<name>}} placeholders, as the
	// param_<name> probe parameters fill them for a probe
	// (fetch/requesttemplate.go).
	Params map[string]string `yaml:"params"`
	// ShardKey is what the target allocator (cmd/pue-allocator) hashes to
	// choose the replica that scrapes the target, in place of its name, so
	// targets that share a key share a replica. The exporter itself does
	// not read it.
	ShardKey string `yaml:"shard_key"`
}

// TargetRequestConfig mirrors the collector request block and the /probe
// override parameters. Values set here replace the collector's own settings for
// this target only.
type TargetRequestConfig struct {
	Method             string             `yaml:"method"`
	Path               string             `yaml:"path"`
	PathSet            bool               `yaml:"-"`
	Body               string             `yaml:"body"`
	BodySet            bool               `yaml:"-"`
	Timeout            Duration           `yaml:"timeout"`
	InsecureSkipVerify *bool              `yaml:"insecure_skip_verify"`
	FollowRedirects    *bool              `yaml:"follow_redirects"`
	EnableHTTP2        *bool              `yaml:"enable_http2"`
	NewConnection      *bool              `yaml:"new_connection"`
	IPFamily           *string            `yaml:"ip_family"`
	Retry              *TargetRetryConfig `yaml:"retry"`
	Headers            map[string]string  `yaml:"headers"`
	BasicAuth          *BasicAuth         `yaml:"basic_auth"`
	BearerToken        string             `yaml:"bearer_token"`
	BearerTokenFile    string             `yaml:"bearer_token_file"`
	// Targets, From and Until replace a graphite collector's own.
	Targets []string `yaml:"targets"`
	From    string   `yaml:"from"`
	Until   string   `yaml:"until"`
	// Message replaces a grpc collector's request message, and Metadata is
	// sent besides its metadata, a key of both taking the target's value.
	Message  string            `yaml:"message"`
	Metadata map[string]string `yaml:"metadata"`
	// AcceptStatus and AcceptCodes replace the collector's
	// request.accept_status and accept_codes for this target.
	AcceptStatus []string `yaml:"accept_status"`
	AcceptCodes  []string `yaml:"accept_codes"`
	// Username and the credential files replace an sshfile, sshexec, sql
	// or redis collector's for this target, and BindDN and PasswordFile an ldap
	// collector's: the account it reads as.
	Username       string `yaml:"username"`
	BindDN         string `yaml:"bind_dn"`
	PrivateKeyFile string `yaml:"private_key_file"`
	PassphraseFile string `yaml:"passphrase_file"`
	PasswordFile   string `yaml:"password_file"`
	// CommunityFile, AuthPasswordFile and PrivPasswordFile replace an snmp
	// collector's: the community of v1 and v2c, and the passwords of a v3
	// user, whose name is Username. ResendInterval and Resends replace the
	// collector's own: how long each request waits for its answer, and how
	// many times an unanswered request is sent again.
	CommunityFile    string    `yaml:"community_file"`
	AuthPasswordFile string    `yaml:"auth_password_file"`
	PrivPasswordFile string    `yaml:"priv_password_file"`
	ResendInterval   *Duration `yaml:"resend_interval"`
	Resends          *int      `yaml:"resends"`
	// TLS replaces, as a whole block, the request.tls of a redis, ldap,
	// tcp, sql, grpc, http or graphite collector for this target. nil keeps
	// the collector's. When written, even as tls: {}, it asks for TLS
	// (TLSConfig.Set). So a target can ask for TLS its collector does not,
	// but cannot leave out TLS its collector asks for. For http and graphite
	// the URL's scheme decides, and tls: {} verifies with the system roots.
	TLS *TLSConfig `yaml:"tls,omitempty"`
	// Connections replaces, key by key, a sql collector's
	// request.connections for this target.
	Connections *Connections `yaml:"connections,omitempty"`
	// Login replaces an http or graphite collector's request.login for
	// this target.
	Login *LoginConfig `yaml:"login,omitempty"`
	// RateLimit replaces an http or graphite collector's
	// request.rate_limit for this target's requests.
	RateLimit *RateLimitConfig `yaml:"rate_limit,omitempty"`
	// Order is the keys the block sets, and those of each mapping it holds
	// directly such as retry.codes, in file order (keyorder.go). So of
	// several keys that the check against the target's collector refuses,
	// it names the first in the file. Two targets that differ only in Order
	// scrape alike (SameStaticTarget).
	Order []string `yaml:"-"`
}

// SameStaticTarget says whether two static targets scrape alike: they are
// equal except for the order of the keys in their request blocks. Only the
// check of a block reads that order (TargetRequestConfig.Order). So a
// reload does not take a target whose keys were moved for a changed one.
func SameStaticTarget(a, b StaticTarget) bool {
	a.Request.Order, b.Request.Order = nil, nil
	return reflect.DeepEqual(a, b)
}

// TargetRetryConfig is a static target's request.retry. Each key it sets
// replaces the collector's, and each it leaves out keeps the collector's.
type TargetRetryConfig struct {
	Attempts       *int      `yaml:"attempts"`
	Backoff        *Duration `yaml:"backoff"`
	MaxBackoff     *Duration `yaml:"max_backoff"`
	AttemptTimeout *Duration `yaml:"attempt_timeout"`
	NonIdempotent  *bool     `yaml:"non_idempotent"`
	// Codes replaces a grpc collector's retry.codes.
	Codes []string `yaml:"codes"`
	// Statuses replaces an http or graphite collector's retry.statuses.
	Statuses []string `yaml:"statuses"`
	// RetryAfter replaces an http or graphite collector's retry.retry_after.
	RetryAfter *bool `yaml:"retry_after"`
}

// Over is the retry a target makes: its own settings over the collector's.
func (r *TargetRetryConfig) Over(collector RetryConfig) RetryConfig {
	out := collector
	if r == nil {
		return out
	}
	if r.Attempts != nil {
		out.Attempts = *r.Attempts
	}
	if r.Backoff != nil {
		out.Backoff = *r.Backoff
	}
	if r.MaxBackoff != nil {
		out.MaxBackoff = *r.MaxBackoff
	}
	if r.AttemptTimeout != nil {
		out.AttemptTimeout = *r.AttemptTimeout
	}
	if r.NonIdempotent != nil {
		out.NonIdempotent = *r.NonIdempotent
	}
	if r.Codes != nil {
		out.Codes = r.Codes
	}
	if r.Statuses != nil {
		out.Statuses = r.Statuses
	}
	if r.RetryAfter != nil {
		out.RetryAfter = *r.RetryAfter
	}
	return out
}

// TargetOTLPConfig overrides the exporter-wide OTLP resource identity for one
// target, so metrics from different targets arrive as distinct resources.
type TargetOTLPConfig struct {
	ServiceName        string            `yaml:"service_name"`
	ResourceAttributes map[string]string `yaml:"resource_attributes"`
	// LabelsAsResource names labels of the target's own that its resource
	// carries as attributes in place of every data point of the target.
	LabelsAsResource []string `yaml:"labels_as_resource"`
	// InstanceID gives the target's resource the attribute
	// service.instance.id, the target's name.
	InstanceID bool `yaml:"instance_id"`
}

// Set reports whether the block sets anything.
func (o TargetOTLPConfig) Set() bool {
	return o.ServiceName != "" || len(o.ResourceAttributes) > 0 || len(o.LabelsAsResource) > 0 || o.InstanceID
}

// UnmarshalYAML records whether path and body were present, because an empty
// string is a meaningful override for both. A key that a merge key (<<)
// supplies counts as present, like one written out. A key that is an alias
// is the key its anchor holds (KeyName): *p : x with &p body sets the body.
// It also records the order of the keys (Order).
func (t *TargetRequestConfig) UnmarshalYAML(n *yaml.Node) error {
	type plain TargetRequestConfig
	// Node.Decode does not refuse unknown keys as the file's decoder does,
	// so they are checked here; otherwise a misspelt key would be ignored.
	// The values are still decoded, so a value of the wrong kind is
	// reported beside them, in file order (decodeBlock).
	n = resolveAlias(n)
	if n.Kind != yaml.MappingNode {
		return notAMapping(n, "model.TargetRequestConfig")
	}
	var out plain
	problems, err := decodeBlock(n, &out, unknownKeys(n, reflect.TypeOf(out), "model.TargetRequestConfig"))
	if err != nil || len(problems) > 0 {
		return cmp.Or(err, keyProblemsError(problems))
	}
	*t = TargetRequestConfig(out)
	for _, entry := range MappingEntries(n) {
		switch KeyName(entry.Key) {
		case "path":
			t.PathSet = true
		case "body":
			t.BodySet = true
		}
	}
	// A path or a body written "" is set too (PathSet, BodySet).
	t.Order = keyOrder(n, reflect.ValueOf(t).Elem(), "path", "body")
	return nil
}
