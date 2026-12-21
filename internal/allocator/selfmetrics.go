package allocator

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// The allocator's own metrics come in groups, as the exporter's do
// (web.self_metrics.groups): core, whether the allocator works, always; and
// allocation, discovery, peers, runtime and otlp, each on unless
// --self-metrics.config-file switches it off. peers is published only with
// --peers, otlp only while the file's otlp block sends the metrics over
// OTLP. The same file's otlp block is the exporter's, for the metrics alone:
// the allocator sends every series of its /metrics, every interval.

// DefaultOTLPServiceName is the allocator's otlp.service_name when the file
// sets none.
const DefaultOTLPServiceName = "pue-allocator"

// SelfMetricsConfig is the file of --self-metrics.config-file.
type SelfMetricsConfig struct {
	Groups SelfMetricGroups `yaml:"groups"`
	// OTLP is the exporter's otlp block, which sends the allocator's own
	// metrics; logs and traces are the exporter's alone.
	OTLP model.OTLPConfig `yaml:"otlp"`
}

// SelfMetricGroups switches each group on or off, nil for its default, on.
type SelfMetricGroups struct {
	Allocation *bool `yaml:"allocation"`
	Discovery  *bool `yaml:"discovery"`
	Peers      *bool `yaml:"peers"`
	Runtime    *bool `yaml:"runtime"`
	OTLP       *bool `yaml:"otlp"`
}

// The groups, in the order of the status page.
const (
	SelfMetricsCore       = "core"
	SelfMetricsAllocation = "allocation"
	SelfMetricsDiscovery  = "discovery"
	SelfMetricsPeers      = "peers"
	SelfMetricsRuntime    = "runtime"
	SelfMetricsOTLP       = "otlp"
)

// SelfMetricGroupNames are the groups, core first.
var SelfMetricGroupNames = []string{SelfMetricsCore, SelfMetricsAllocation, SelfMetricsDiscovery, SelfMetricsPeers, SelfMetricsRuntime, SelfMetricsOTLP}

// State is whether the group is on, and whether the file sets it: core is
// always on and set by nothing.
func (g SelfMetricGroups) State(group string) (on, set bool) {
	var v *bool
	switch group {
	case SelfMetricsAllocation:
		v = g.Allocation
	case SelfMetricsDiscovery:
		v = g.Discovery
	case SelfMetricsPeers:
		v = g.Peers
	case SelfMetricsRuntime:
		v = g.Runtime
	case SelfMetricsOTLP:
		v = g.OTLP
	}
	if v == nil {
		return true, false
	}
	return *v, true
}

// On is whether the group is published.
func (g SelfMetricGroups) On(group string) bool {
	on, _ := g.State(group)
	return on
}

// LoadSelfMetrics reads the file of --self-metrics.config-file: its keys
// checked as the allocator's other files' are, and its otlp block as the
// exporter's configuration's, with its defaults filled in.
func LoadSelfMetrics(path string) (SelfMetricsConfig, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the operator's own flag names the file
	if err != nil {
		return SelfMetricsConfig{}, err
	}
	return ParseSelfMetrics(raw)
}

// ParseSelfMetrics is LoadSelfMetrics of the file's text.
func ParseSelfMetrics(raw []byte) (SelfMetricsConfig, error) {
	var c SelfMetricsConfig
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return SelfMetricsConfig{}, fmt.Errorf("the self-metrics file: %w", err)
	}
	if c.OTLP.Logs.Enabled || c.OTLP.Traces.Enabled {
		return SelfMetricsConfig{}, errors.New("the self-metrics file: otlp.logs and otlp.traces are the exporter's; the Target Allocator sends its metrics alone")
	}
	if c.OTLP.ProbeAttributes {
		return SelfMetricsConfig{}, errors.New("the self-metrics file: otlp.probe_attributes is the exporter's; the Target Allocator makes no probes")
	}
	if c.OTLP.ServiceName == "" {
		c.OTLP.ServiceName = DefaultOTLPServiceName
	}
	if err := config.ValidateOTLP(&c.OTLP); err != nil {
		return SelfMetricsConfig{}, fmt.Errorf("the self-metrics file: %w", err)
	}
	return c, nil
}

// OTLPExportStatus is how the export of the allocator's metrics went, as the
// command's export loop counts it.
type OTLPExportStatus struct {
	Successes, Failures, Points uint64
	LastAttempt, LastSuccess    time.Time
	LastError                   string
}

// SelfMetricsStatus is the status page's Self-metrics card and its part of
// /v1/status: what the allocator publishes of itself, read only.
type SelfMetricsStatus struct {
	// Groups are every group, in SelfMetricGroupNames' order, but
	// allocation and discovery on an instance that does not lead (Follower),
	// which publishes them in no case.
	Groups []SelfMetricGroupStatus `json:"groups"`
	// Follower says this instance does not lead: it publishes its own
	// series alone, and the members, allocation and discovery are the
	// leader's.
	Follower bool `json:"follower,omitempty"`
	// GroupsOn counts those published.
	GroupsOn int `json:"groups_on"`
	// File is --self-metrics.config-file, "" for none.
	File string `json:"file,omitempty"`
	// OTLP is the export's, nil while the metrics are not sent over OTLP.
	OTLP *SelfMetricsOTLPStatus `json:"otlp,omitempty"`
}

// SelfMetricGroupStatus is one group: on or off, and why. How is always for
// core, set where the file sets it, default otherwise. InUse is false for
// peers without --peers, and for otlp while nothing is sent.
type SelfMetricGroupStatus struct {
	Name  string `json:"name"`
	On    bool   `json:"on"`
	How   string `json:"how"`
	InUse bool   `json:"in_use"`
}

// SelfMetricsOTLPStatus is the OTLP export of the allocator's metrics.
type SelfMetricsOTLPStatus struct {
	IntervalSeconds float64 `json:"interval_seconds"`
	ServiceName     string  `json:"service_name"`
	Successes       uint64  `json:"successes"`
	Failures        uint64  `json:"failures"`
	Points          uint64  `json:"points"`
	LastSuccess     string  `json:"last_success,omitempty"`
	LastSuccessAgeS float64 `json:"last_success_age_seconds,omitempty"`
	LastError       string  `json:"last_error,omitempty"`
	LastAttempt     string  `json:"last_attempt,omitempty"`
	LastAttemptAgeS float64 `json:"last_attempt_age_seconds,omitempty"`
	interval        time.Duration
	every           string
}

// Every is the interval as the page writes it.
func (o *SelfMetricsOTLPStatus) Every() string { return o.every }

// selfMetricsStatus is the card's, at now. An instance that does not lead
// publishes neither the allocation nor the discovery group, whatever the
// file says (WriteMetrics): they are the leader's, and a sum over the
// instances would count them once each. Its card leaves them out.
func (a *Allocator) selfMetricsStatus(now time.Time, peers *PeersStatus) *SelfMetricsStatus {
	st := &SelfMetricsStatus{File: a.selfMetricsFile}
	st.Follower = peers != nil && peers.Role != "leader"
	for _, name := range SelfMetricGroupNames {
		if st.Follower && (name == SelfMetricsAllocation || name == SelfMetricsDiscovery) {
			continue
		}
		g := SelfMetricGroupStatus{Name: name, On: true, How: "always", InUse: true}
		if name != SelfMetricsCore {
			var set bool
			g.On, set = a.selfMetrics.Groups.State(name)
			g.How = "default"
			if set {
				g.How = "set"
			}
		}
		switch name {
		case SelfMetricsPeers:
			g.InUse = a.peers != nil
		case SelfMetricsOTLP:
			g.InUse = a.selfMetrics.OTLP.Enabled
		}
		if g.On && g.InUse {
			st.GroupsOn++
		}
		st.Groups = append(st.Groups, g)
	}
	if o := a.selfMetrics.OTLP; o.Enabled {
		out := &SelfMetricsOTLPStatus{ServiceName: o.ServiceName, interval: time.Duration(o.Interval)}
		out.IntervalSeconds = out.interval.Seconds()
		out.every = pagekit.Duration(out.interval)
		if a.otlpStatus != nil {
			e := a.otlpStatus()
			out.Successes, out.Failures, out.Points, out.LastError = e.Successes, e.Failures, e.Points, e.LastError
			if !e.LastSuccess.IsZero() {
				out.LastSuccess = e.LastSuccess.UTC().Format(time.RFC3339)
				out.LastSuccessAgeS = ageSeconds(now.Sub(e.LastSuccess).Seconds())
			}
			if !e.LastAttempt.IsZero() {
				out.LastAttempt = e.LastAttempt.UTC().Format(time.RFC3339)
				out.LastAttemptAgeS = ageSeconds(now.Sub(e.LastAttempt).Seconds())
			}
		}
		st.OTLP = out
	}
	return st
}

// writeOTLPFamilies writes the otlp group's families.
func (a *Allocator) writeOTLPFamilies(b *strings.Builder, family func(name, kind, help string)) {
	if !a.selfMetrics.OTLP.Enabled || !a.selfMetrics.Groups.On(SelfMetricsOTLP) || a.otlpStatus == nil {
		return
	}
	e := a.otlpStatus()
	family("pue_allocator_otlp_exports_total", "counter", "Exports of the allocator's own metrics over OTLP (--self-metrics.config-file), by result.")
	fmt.Fprintf(b, "pue_allocator_otlp_exports_total{result=\"failure\"} %d\npue_allocator_otlp_exports_total{result=\"success\"} %d\n", e.Failures, e.Successes)
	family("pue_allocator_otlp_points_sent_total", "counter", "Data points of the allocator's own metrics that its OTLP exports delivered.")
	fmt.Fprintf(b, "pue_allocator_otlp_points_sent_total %d\n", e.Points)
	family("pue_allocator_otlp_last_export_success_timestamp_seconds", "gauge", "When an OTLP export of the allocator's own metrics last succeeded, in Unix seconds; 0 before the first.")
	last := 0.0
	if !e.LastSuccess.IsZero() {
		last = float64(e.LastSuccess.UnixNano()) / 1e9
	}
	fmt.Fprintf(b, "pue_allocator_otlp_last_export_success_timestamp_seconds %s\n", strconv.FormatFloat(last, 'f', -1, 64))
}

// InstanceID is the random ID this instance took at its start, the id of
// instance in /v1/status.
func (a *Allocator) InstanceID() string { return a.id }

// OTLPResource is the otlp block the allocator's metrics are sent under: the
// file's, with the resource attribute service.instance.id set to the
// instance's ID unless the file sets it, so the instances of one cluster,
// which read one file, send their series apart.
func OTLPResource(cfg model.OTLPConfig, instanceID string) model.OTLPConfig {
	if _, set := cfg.ResourceAttributes["service.instance.id"]; set {
		return cfg
	}
	if e := cfg.ExporterInstance; e.Enabled && e.Attribute == "service.instance.id" {
		return cfg
	}
	attributes := make(map[string]string, len(cfg.ResourceAttributes)+1)
	for k, v := range cfg.ResourceAttributes {
		attributes[k] = v
	}
	attributes["service.instance.id"] = instanceID
	cfg.ResourceAttributes = attributes
	return cfg
}
