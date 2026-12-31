package allocator

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// DiscoveryConfig is one discovery source of a probe job's or a
// discovered_targets entry's discovery list: exactly one of the kinds of
// source, as the exporter's static target file has them
// (model.DiscoverySource, internal/discovery), with what the allocator
// makes of its answer.
type DiscoveryConfig struct {
	model.DiscoverySource `yaml:",inline"`
	// observer says the source is an observer (observers.go), whose answer
	// is endpoints.
	observer bool
	// defaultRefresh is --discovery.refresh-interval, which checkDiscovery
	// fills: the refresh_interval of a source that sets none, 0 for its
	// kind's own.
	defaultRefresh time.Duration
}

// The kinds of source are the model's, which internal/discovery asks.
type (
	// FileSDConfig is a file_sd source.
	FileSDConfig = model.FileSDConfig
	// HTTPSDConfig is an http_sd source.
	HTTPSDConfig = model.HTTPSDConfig
	// KubernetesConfig is a kubernetes source.
	KubernetesConfig = model.KubernetesConfig
	// DNSSDConfig is a dns_sd source.
	DNSSDConfig = model.DNSSDConfig
	// GCPProjectsConfig is a gcp_projects source.
	GCPProjectsConfig = model.GCPProjectsConfig
	// GCPShardsConfig is a gcp_shards source.
	GCPShardsConfig = model.GCPShardsConfig
	// KafkaShardsConfig is a kafka_shards source.
	KafkaShardsConfig = model.KafkaShardsConfig
	// BACnetWhoIsConfig is a bacnet_who_is source.
	BACnetWhoIsConfig = model.BACnetWhoIsConfig
	// OPCUAFindServersConfig is an opcua_find_servers source.
	OPCUAFindServersConfig = model.OPCUAFindServersConfig
	// SolarmanScanConfig is a solarman_scan source.
	SolarmanScanConfig = model.SolarmanScanConfig
)

// discovered is one target a source found (internal/discovery).
type discovered = discovery.Target

// TargetGroup is a target group of file_sd and http_sd (internal/discovery).
type TargetGroup = discovery.TargetGroup

// The defaults and bounds of a discovery source.
const (
	// DefaultMaxDiscoveredTargets is --discovery.max-targets's default.
	DefaultMaxDiscoveredTargets = config.DefaultMaxDiscoveredTargets
	// The default refresh intervals of the kinds of source.
	DefaultFileSDRefresh           = discovery.DefaultFileSDRefresh
	DefaultHTTPSDRefresh           = discovery.DefaultHTTPSDRefresh
	DefaultKubernetesRefresh       = discovery.DefaultKubernetesRefresh
	DefaultGCPProjectsRefresh      = discovery.DefaultGCPProjectsRefresh
	DefaultBACnetWhoIsRefresh      = discovery.DefaultBACnetWhoIsRefresh
	DefaultOPCUAFindServersRefresh = discovery.DefaultOPCUAFindServersRefresh
	DefaultSolarmanScanRefresh     = discovery.DefaultSolarmanScanRefresh
	// DefaultDiscoveryTimeout bounds an http_sd request, a Kubernetes
	// listing or a dns_sd source's lookups, or the source's
	// refresh_interval when that is shorter.
	DefaultDiscoveryTimeout = discovery.DefaultTimeout
	// DefaultDNSSDRefresh and DefaultDNSSDType are a dns_sd source's, which
	// internal/discovery runs.
	DefaultDNSSDRefresh = discovery.DefaultDNSSDRefresh
	DefaultDNSSDType    = discovery.DefaultDNSSDType
	// AddressPlaceholder stands for a discovered target's address in a
	// target_template.
	AddressPlaceholder = discovery.AddressPlaceholder
	// DefaultAddressType is the addressType of the EndpointSlices a
	// kubernetes source takes by default.
	DefaultAddressType = discovery.DefaultAddressType
	// MinDiscoveryRefresh is the shortest refresh_interval taken, and the
	// shortest --discovery.refresh-interval.
	MinDiscoveryRefresh = time.Second
	// MaxDiscoveryRefresh is the longest --discovery.refresh-interval. A day is longer
	// than anyone waits for a change. Bounding them also gives the chart a
	// bound to check, so a value no duration holds fails rendering rather
	// than the allocator's start.
	MaxDiscoveryRefresh = 24 * time.Hour
	// MaxSettle is the longest --members.settle. The targets of a replica that
	// stopped without a word stay with it, unscraped, until the settle time
	// has passed after its member TTL. So an hour is the most worth waiting
	// for it to come back. Like the two above, the bound gives the chart one
	// to check.
	MaxSettle = time.Hour
	// maxDiscoveryAnswerBytes bounds an http_sd answer, a file_sd file and
	// a page of a Kubernetes listing.
	maxDiscoveryAnswerBytes = discovery.MaxAnswerBytes
)

var (
	// discoveryName is what a source may be called: it is a label value,
	// and a word in logs.
	discoveryName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
)

// kind is the source's kind, "" for none.
func (d *DiscoveryConfig) kind() string { return discovery.Kind(&d.DiscoverySource) }

// refresh is how often the source is asked again: its refresh_interval. For
// a source that sets none, it is --discovery.refresh-interval
// (defaultRefresh), or, without that, its kind's own default: 1m for file_sd
// and http_sd, 30s for kubernetes and dns_sd.
func (d *DiscoveryConfig) refresh() time.Duration {
	set, def := d.refreshInterval()
	switch {
	case set != nil && *set != 0:
		return time.Duration(*set)
	case d.defaultRefresh > 0:
		return d.defaultRefresh
	}
	return def
}

// refreshInterval is the source's refresh_interval, nil for a source of no
// kind, and its kind's default.
func (d *DiscoveryConfig) refreshInterval() (*model.Duration, time.Duration) {
	return discovery.RefreshInterval(&d.DiscoverySource)
}

// timeout is how long one ask of the source may take: its timeout, or
// DefaultDiscoveryTimeout when that is unset. It is cut to its
// refresh_interval when that is shorter, so an ask never outlasts the
// interval to the next one. Only a timeout written longer than the interval
// is refused, as a mistake. A short interval alone needs no timeout written
// beside it.
func (d *DiscoveryConfig) timeout() time.Duration {
	return discovery.Timeout(&d.DiscoverySource, d.refresh())
}

// refreshText names the interval refresh is, and where it comes from, for a
// refusal of a setting that has to fit in it: a source that sets no
// refresh_interval has none of its own to be told of.
func (d *DiscoveryConfig) refreshText() string {
	set, _ := d.refreshInterval()
	switch {
	case set != nil && *set != 0:
		return fmt.Sprintf("its refresh_interval %s", d.refresh())
	case d.defaultRefresh > 0:
		return fmt.Sprintf("the default refresh interval %s (--discovery.refresh-interval)", d.refresh())
	}
	return fmt.Sprintf("%s's default refresh interval %s", d.kind(), d.refresh())
}

// checkDiscovery checks a discovery list. It fills in each source's name,
// and the refresh_interval of a source that sets none with defaultRefresh
// (0 for its kind's own). base is the directory of the file the list is in.
// A relative path is taken against it, and each path is rewritten so.
func checkDiscovery(list []DiscoveryConfig, base string, defaultRefresh time.Duration) error {
	names := map[string]bool{}
	for i := range list {
		d := &list[i]
		d.defaultRefresh = defaultRefresh
		if err := discovery.CheckKinds(&d.DiscoverySource); err != nil {
			return fmt.Errorf("discovery source %d %w", i, err)
		}
		if d.Name == "" {
			d.Name = d.kind() + "_" + strconv.Itoa(i)
		}
		if !discoveryName.MatchString(d.Name) {
			return fmt.Errorf("discovery source %d has the name %q; a name is letters, digits, _, . and -, not starting with . or -", i, d.Name)
		}
		if names[d.Name] {
			return fmt.Errorf("discovery source %q is named twice; give each source its own name", d.Name)
		}
		names[d.Name] = true
		if err := d.check(base); err != nil {
			return fmt.Errorf("discovery source %q: %w", d.Name, err)
		}
	}
	return nil
}

func (d *DiscoveryConfig) check(base string) error {
	if d.MaxTargets < 0 {
		return errors.New("max_targets must not be negative; leave it out, or 0, for --discovery.max-targets")
	}
	if err := discovery.CheckLabels(d.Labels); err != nil {
		return err
	}
	if d.refresh() < MinDiscoveryRefresh {
		return fmt.Errorf("refresh_interval %s is under the least, %s", d.refresh(), MinDiscoveryRefresh)
	}
	return discovery.CheckSource(&d.DiscoverySource, base, d.refresh(), d.refreshText(), d.observer, d.Role)
}
