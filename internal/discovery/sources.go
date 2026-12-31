package discovery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/redact"
)

// The kinds of discovery source, which the exporter's static target file
// and the target allocator's input files both read (model.DiscoverySource),
// and how each is checked and asked.

// The kinds of source beside those an observer may be (rulesapi.go).
const (
	KindGCPProjects      = "gcp_projects"
	KindGCPShards        = "gcp_shards"
	KindKafkaShards      = "kafka_shards"
	KindBACnetWhoIs      = "bacnet_who_is"
	KindOPCUAFindServers = "opcua_find_servers"
	KindSolarmanScan     = "solarman_scan"
)

// SourceKinds are the kinds of source, in the order the documentation
// lists them.
var SourceKinds = []string{KindFileSD, KindHTTPSD, KindKubernetes, KindDNSSD, KindGCPProjects, KindGCPShards, KindKafkaShards, KindBACnetWhoIs, KindOPCUAFindServers, KindSolarmanScan}

// SourceKindsText names the kinds of source, for a refusal of a source that
// sets none of them, or more than one.
var SourceKindsText = model.AndList(SourceKinds)

// targetTypes are the request types whose targets a kind of source finds,
// for the kinds that find one type's alone: a build without that type
// would have no collector to scrape them with.
var targetTypes = map[string]string{
	KindGCPProjects:      "gcpmonitoring",
	KindGCPShards:        "gcpmonitoring",
	KindKafkaShards:      "kafka",
	KindBACnetWhoIs:      "bacnet",
	KindOPCUAFindServers: "opcua",
	KindSolarmanScan:     "solarmanv5",
}

// How often each kind of source is asked by default.
const (
	// DefaultFileSDRefresh is how often file_sd files are read again.
	DefaultFileSDRefresh = time.Minute
	// DefaultHTTPSDRefresh is Prometheus's own for HTTP SD.
	DefaultHTTPSDRefresh = time.Minute
	// DefaultKubernetesRefresh is how often EndpointSlices are listed.
	DefaultKubernetesRefresh = 30 * time.Second
)

// Kind is d's kind, "" for none.
func Kind(d *model.DiscoverySource) string {
	switch {
	case d.FileSD != nil:
		return KindFileSD
	case d.HTTPSD != nil:
		return KindHTTPSD
	case d.Kubernetes != nil:
		return KindKubernetes
	case d.DNSSD != nil:
		return KindDNSSD
	case d.GCPProjects != nil:
		return KindGCPProjects
	case d.GCPShards != nil:
		return KindGCPShards
	case d.KafkaShards != nil:
		return KindKafkaShards
	case d.BACnetWhoIs != nil:
		return KindBACnetWhoIs
	case d.OPCUAFindServers != nil:
		return KindOPCUAFindServers
	case d.SolarmanScan != nil:
		return KindSolarmanScan
	}
	return ""
}

// kinds counts the kinds d sets.
func kinds(d *model.DiscoverySource) int {
	n := 0
	for _, set := range []bool{d.FileSD != nil, d.HTTPSD != nil, d.Kubernetes != nil, d.DNSSD != nil, d.GCPProjects != nil, d.GCPShards != nil, d.KafkaShards != nil, d.BACnetWhoIs != nil, d.OPCUAFindServers != nil, d.SolarmanScan != nil} {
		if set {
			n++
		}
	}
	return n
}

// RefreshInterval is d's refresh_interval as set, nil for a source of no
// kind or of one that asks nothing, and its kind's default.
func RefreshInterval(d *model.DiscoverySource) (*model.Duration, time.Duration) {
	switch {
	case d.FileSD != nil:
		return &d.FileSD.RefreshInterval, DefaultFileSDRefresh
	case d.HTTPSD != nil:
		return &d.HTTPSD.RefreshInterval, DefaultHTTPSDRefresh
	case d.Kubernetes != nil:
		return &d.Kubernetes.RefreshInterval, DefaultKubernetesRefresh
	case d.DNSSD != nil:
		return &d.DNSSD.RefreshInterval, DefaultDNSSDRefresh
	case d.GCPProjects != nil:
		return &d.GCPProjects.RefreshInterval, DefaultGCPProjectsRefresh
	case d.GCPShards != nil, d.KafkaShards != nil:
		return nil, defaultShardsRefresh
	case d.BACnetWhoIs != nil:
		return &d.BACnetWhoIs.RefreshInterval, DefaultBACnetWhoIsRefresh
	case d.OPCUAFindServers != nil:
		return &d.OPCUAFindServers.RefreshInterval, DefaultOPCUAFindServersRefresh
	case d.SolarmanScan != nil:
		return &d.SolarmanScan.RefreshInterval, DefaultSolarmanScanRefresh
	}
	return nil, 0
}

// TimeoutSet is d's timeout as set, 0 for none or a kind without one.
func TimeoutSet(d *model.DiscoverySource) model.Duration {
	switch {
	case d.HTTPSD != nil:
		return d.HTTPSD.Timeout
	case d.Kubernetes != nil:
		return d.Kubernetes.Timeout
	case d.DNSSD != nil:
		return d.DNSSD.Timeout
	case d.GCPProjects != nil:
		return d.GCPProjects.Timeout
	case d.BACnetWhoIs != nil:
		return d.BACnetWhoIs.Timeout
	case d.OPCUAFindServers != nil:
		return d.OPCUAFindServers.Timeout
	case d.SolarmanScan != nil:
		return d.SolarmanScan.Timeout
	}
	return 0
}

// Timeout is how long one ask of d may take: its timeout, or
// DefaultTimeout, cut to refresh, how often it is asked.
func Timeout(d *model.DiscoverySource, refresh time.Duration) time.Duration {
	if set := TimeoutSet(d); set != 0 {
		return time.Duration(set)
	}
	return min(DefaultTimeout, refresh)
}

// CheckKinds refuses a source that sets no kind, or more than one.
func CheckKinds(d *model.DiscoverySource) error {
	if kinds(d) != 1 {
		return fmt.Errorf("must set exactly one of %s", SourceKindsText)
	}
	return nil
}

// CheckLabels refuses a source's labels mapping that sets a label no
// target may have, or reads one that is no label.
func CheckLabels(labels map[string]string) error {
	for _, name := range model.SortedKeys(labels) {
		from := labels[name]
		switch {
		case !model.ValidLabelName(name):
			return fmt.Errorf("labels sets %q, which is not a label name", name)
		case strings.HasPrefix(name, "__"):
			return fmt.Errorf("labels sets %q; a label starting with __ is Prometheus's own", name)
		case ReservedTargetLabels[name]:
			return fmt.Errorf("labels sets %s, which the allocator, the exporter or Prometheus sets on every target", name)
		case !model.ValidLabelName(from):
			return fmt.Errorf("labels sets %s from %q, which is not a label name", name, from)
		}
	}
	return nil
}

// CheckSource checks the keys of d's kind and fills in their defaults. Its
// files are taken against base, the directory of the file that names them.
// refresh is how often it is asked, which refreshText names; observer and
// role are an observer's (a kubernetes one's role). A kind that finds the
// targets of one request type alone is refused by a build without that
// type, which could not scrape them.
func CheckSource(d *model.DiscoverySource, base string, refresh time.Duration, refreshText string, observer bool, role string) error {
	kind := Kind(d)
	if t := targetTypes[kind]; t != "" {
		if err := fetch.UnbuiltTypeError(fmt.Sprintf("its kind, %s, finds the targets of request.type %s", kind, t), t); err != nil {
			return err
		}
	}
	switch kind {
	case KindFileSD:
		return CheckFileSD(d.FileSD, base)
	case KindHTTPSD:
		return CheckHTTPSD(d.HTTPSD, base, refresh, refreshText)
	case KindKubernetes:
		return CheckKubernetes(d.Kubernetes, refresh, refreshText, observer, role)
	case KindDNSSD:
		return CheckDNSSD(d.DNSSD, refresh, refreshText)
	}
	if observer {
		return fmt.Errorf("%s is no observer's source: it finds targets, not endpoints", kind)
	}
	switch kind {
	case KindGCPProjects:
		return CheckGCPProjects(d.GCPProjects, base, refresh, refreshText)
	case KindGCPShards:
		return CheckGCPShards(d.GCPShards)
	case KindKafkaShards:
		return CheckKafkaShards(d.KafkaShards)
	case KindBACnetWhoIs:
		return CheckBACnetWhoIs(d.BACnetWhoIs, refresh, refreshText)
	case KindOPCUAFindServers:
		return CheckOPCUAFindServers(d.OPCUAFindServers, refresh, refreshText)
	default:
		return CheckSolarmanScan(d.SolarmanScan, refresh, refreshText)
	}
}

// Refresh asks d, a source of targets, once: refresh is how often it is
// asked, which an http_sd source tells its server, timeout bounds the ask,
// and an answer of more than limit targets is a failure. logger takes what
// is logged on the way, and files is what the source keeps between the asks.
// A panic is a failure of the ask (failOnPanic).
func Refresh(ctx context.Context, d *model.DiscoverySource, files *Files, refresh, timeout time.Duration, limit int, logger *slog.Logger) (found []Target, err error) {
	defer failOnPanic(&err)
	switch Kind(d) {
	case KindFileSD:
		groups, err := files.Refresh(d.FileSD)
		if err != nil {
			return nil, err
		}
		return Flatten(groups, d.Labels, limit)
	case KindHTTPSD:
		groups, err := RefreshHTTPSD(ctx, d.HTTPSD, refresh, timeout)
		if err != nil {
			return nil, err
		}
		return Flatten(groups, d.Labels, limit)
	case KindKubernetes:
		return RefreshKubernetes(ctx, d.Kubernetes, d.Labels, limit, timeout, logger)
	case KindDNSSD:
		return RefreshDNSSD(ctx, d.DNSSD, d.Labels, limit, timeout)
	case KindGCPProjects:
		return RefreshGCPProjects(ctx, d.GCPProjects, d.Labels, limit, timeout)
	case KindGCPShards:
		return RefreshGCPShards(d.GCPShards, d.Labels, limit)
	case KindKafkaShards:
		return RefreshKafkaShards(d.KafkaShards, d.Labels, limit)
	case KindBACnetWhoIs:
		return RefreshBACnet(ctx, d.BACnetWhoIs, d.Labels, limit, timeout)
	case KindOPCUAFindServers:
		return RefreshOPCUA(ctx, d.OPCUAFindServers, d.Labels, limit, timeout)
	case KindSolarmanScan:
		return RefreshSolarman(ctx, d.SolarmanScan, d.Labels, limit, timeout)
	}
	return nil, errors.New("the source sets no kind")
}

// failOnPanic, deferred in an ask, makes a panic of it its error. A source is
// asked on a goroutine of its own, and reads what a file, a server or a
// device says: a panic there would end the process, with every scrape and
// every member it serves.
func failOnPanic(err *error) {
	if recovered := recover(); recovered != nil {
		text := model.CutTo(fmt.Sprint(recovered), model.MaxFailureBytes, false)
		slog.Default().Error("asking a discovery source panicked", "panic", text, "stack", string(debug.Stack()))
		*err = errors.New("asking the source panicked: " + text)
	}
}

// CheckFileSD checks a file_sd source, taking its files against base.
func CheckFileSD(f *model.FileSDConfig, base string) error {
	if len(f.Files) == 0 {
		return errors.New("file_sd.files must not be empty")
	}
	for i, file := range f.Files {
		if strings.TrimSpace(file) == "" {
			return errors.New("file_sd.files has an empty entry")
		}
		if _, err := filepath.Match(file, ""); err != nil {
			return fmt.Errorf("file_sd.files entry %q is not a pattern: %w", file, err)
		}
		switch strings.ToLower(filepath.Ext(file)) {
		case ".json", ".yml", ".yaml":
		default:
			return fmt.Errorf("file_sd.files entry %q must end in .json, .yml or .yaml, which tells how its files are read", file)
		}
		f.Files[i] = ResolvePath(base, file)
	}
	return nil
}

// CheckHTTPSD checks an http_sd source, taking its files against base.
func CheckHTTPSD(h *model.HTTPSDConfig, base string, refresh time.Duration, refreshText string) error {
	u, err := url.Parse(h.URL)
	if err != nil {
		// Not a URL, so a token in it cannot be found to mask: the text,
		// shown with a refused reload, is left out.
		return errors.New("http_sd.url must be an absolute http or https URL; it is not a URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("http_sd.url %q must be an absolute http or https URL", redact.URL(u, redact.MaskCredentialQueryValues))
	}
	if u.User != nil {
		return errors.New("http_sd.url must not carry credentials; give a bearer_token_file")
	}
	if err := CheckTimeout("http_sd", h.Timeout, refresh, refreshText); err != nil {
		return err
	}
	if err := fetch.CheckClientTLSKeys(h.TLS); err != nil {
		return fmt.Errorf("http_sd.tls %w", err)
	}
	if h.TLS != (model.TLSConfig{}) && u.Scheme != "https" {
		return errors.New("http_sd.tls is set for an http URL, which never uses it")
	}
	h.BearerTokenFile = ResolvePath(base, h.BearerTokenFile)
	h.TLS.CAFile = ResolvePath(base, h.TLS.CAFile)
	h.TLS.CertFile = ResolvePath(base, h.TLS.CertFile)
	h.TLS.KeyFile = ResolvePath(base, h.TLS.KeyFile)
	return nil
}

// ResolvePath is path taken against base when it is relative; "" stays "".
func ResolvePath(base, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}

// The addresses that stand for a discovered one when an entry is checked at
// load: SampleAddress, of TEST-NET-1 (RFC 5737), which reaches nothing, and
// the sample of the kinds that find targets of another form: a project, a
// Solarman logger and its serial number.
const (
	SampleAddress = "192.0.2.1:9100"
	sampleProject = "projects/sample-project"
	sampleLogger  = "solarmanv5://192.0.2.1:8899/1"
)

// SampleOf is what stands for a discovered address of sources: the sample
// of the first when they all find targets of one request type's own form,
// and SampleAddress otherwise. A gcp_shards or kafka_shards source's is its
// first shard, so what it splits is checked with the collector when the file loads.
func SampleOf(sources []model.DiscoverySource) string {
	sample, form := SampleAddress, ""
	for i := range sources {
		kind := Kind(&sources[i])
		var own string
		switch kind {
		case KindGCPProjects:
			own = sampleProject
		case KindGCPShards:
			own = fetch.Shard{Count: sources[i].GCPShards.Shards}.Of(sources[i].GCPShards.Targets[0])
		case KindKafkaShards:
			own = fetch.Shard{Count: sources[i].KafkaShards.Shards}.Of(kafkaBroker(sources[i].KafkaShards.Targets[0]))
		case KindSolarmanScan:
			own = sampleLogger
		default:
			return SampleAddress
		}
		if i == 0 {
			sample, form = own, targetTypes[kind]
		} else if targetTypes[kind] != form {
			return SampleAddress
		}
	}
	return sample
}

// Describe is what d asks, in a few words, for a status page: its kind and
// what it names, without credentials.
func Describe(d *model.DiscoverySource) string {
	switch Kind(d) {
	case KindFileSD:
		return "file_sd " + strings.Join(d.FileSD.Files, ", ")
	case KindHTTPSD:
		return "http_sd " + redact.URLString(d.HTTPSD.URL, redact.MaskCredentialQueryValues)
	case KindKubernetes:
		k := d.Kubernetes
		where := "its own namespace"
		switch {
		case k.AllNamespaces:
			where = "every namespace"
		case len(k.Namespaces) > 0:
			where = strings.Join(k.Namespaces, ", ")
		}
		switch d.Role {
		case "":
			return "kubernetes EndpointSlices of " + where + ", port " + k.Port
		case "node":
			return "kubernetes nodes"
		case "endpointslice":
			return "kubernetes EndpointSlices of " + where
		}
		return "kubernetes " + d.Role + "s of " + where
	case KindDNSSD:
		return "dns_sd " + cmp.Or(d.DNSSD.Type, DefaultDNSSDType) + " " + strings.Join(d.DNSSD.Names, ", ")
	case KindGCPProjects:
		if len(d.GCPProjects.Parents) == 0 {
			return "gcp_projects the account may see"
		}
		return "gcp_projects of " + strings.Join(d.GCPProjects.Parents, ", ")
	case KindGCPShards:
		return fmt.Sprintf("gcp_shards, %d of each of %s", d.GCPShards.Shards, strings.Join(d.GCPShards.Targets, ", "))
	case KindKafkaShards:
		return fmt.Sprintf("kafka_shards, %d of each of %s", d.KafkaShards.Shards, strings.Join(d.KafkaShards.Targets, ", "))
	case KindBACnetWhoIs:
		return "bacnet_who_is to " + d.BACnetWhoIs.Broadcast
	case KindOPCUAFindServers:
		return "opcua_find_servers of " + d.OPCUAFindServers.URL
	case KindSolarmanScan:
		return "solarman_scan to " + d.SolarmanScan.Broadcast
	}
	return ""
}
