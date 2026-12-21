package exporter

import (
	"slices"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
)

// landingSelfMetrics is the landing page's card of the exporter's own
// metrics: the groups of families web.self_metrics.groups publishes, each
// on or off and whether the configuration writes it or leaves it at its
// default, and where they are published. It only shows: nothing on the
// page changes the configuration.
type landingSelfMetrics struct {
	// OTLPEvery is the OTLP export's interval when it is on, which sends
	// the same groups; empty when it is off.
	OTLPEvery    string
	Groups       []landingSelfMetricGroup
	Integrations []landingSelfMetricGroup
	// Types is how many request types the build has; TypesOff are those
	// whose own families are switched off.
	Types    int
	TypesOff []string
	// GroupsOn counts the groups published, of Groups and Integrations.
	GroupsOn, GroupsAll int
}

// landingSelfMetricGroup is one group: its name as web.self_metrics.groups
// writes it, whether it is published, and how: "always" for core, which
// has no switch, "set" when the configuration writes it, "default".
type landingSelfMetricGroup struct {
	Name string
	On   bool
	How  string
}

// The groups in the order docs/SELF-METRICS.md lists them.
var (
	landingGroups = []model.SelfMetricGroup{
		model.SelfMetricsCore, model.SelfMetricsErrors, model.SelfMetricsCapacity, model.SelfMetricsFeatures,
		model.SelfMetricsRuntime, model.SelfMetricsDetails, model.SelfMetricsPython, model.SelfMetricsHistograms,
		model.SelfMetricsAnswers, model.SelfMetricsPerRequest,
	}
	landingIntegrations = []model.SelfMetricGroup{
		model.SelfMetricsOTLP, model.SelfMetricsAllocator, model.SelfMetricsDiscovery,
		model.SelfMetricsSecretStores, model.SelfMetricsDebug,
	}
)

// selfMetricsSummary is the card of cfg. In allocator mode the Target
// Allocator asks the discovery sources and sends the targets they make, so
// the exporter publishes no discovery integration (selfMetricsConfig) and
// the card leaves it out; on its own the exporter has no allocator to
// report on, and the card leaves the allocator integration out.
func (s *Server) selfMetricsSummary(cfg *model.Config, fromAllocator bool) *landingSelfMetrics {
	sm := s.selfMetricsConfig()
	out := &landingSelfMetrics{}
	row := func(group model.SelfMetricGroup, name string) landingSelfMetricGroup {
		on, written := sm.State(group)
		how := "default"
		switch {
		case group == model.SelfMetricsCore:
			how = "always"
		case written:
			how = "set"
		}
		if on {
			out.GroupsOn++
		}
		out.GroupsAll++
		return landingSelfMetricGroup{Name: name, On: on, How: how}
	}
	for _, g := range landingGroups {
		out.Groups = append(out.Groups, row(g, string(g)))
	}
	for _, g := range landingIntegrations {
		if g == model.SelfMetricsDiscovery && fromAllocator || g == model.SelfMetricsAllocator && !fromAllocator {
			continue
		}
		out.Integrations = append(out.Integrations, row(g, string(g)[len("integrations."):]))
	}
	for name := range fetch.RequestTypes {
		out.Types++
		if !sm.On(model.SelfMetricsType(name)) {
			out.TypesOff = append(out.TypesOff, name)
		}
	}
	slices.Sort(out.TypesOff)
	if o := cfg.OTLP; o.Enabled && o.Endpoint != "" {
		interval := time.Duration(o.Interval)
		if interval <= 0 {
			interval = 30 * time.Second
		}
		out.OTLPEvery = pagekit.Duration(interval)
	}
	return out
}
