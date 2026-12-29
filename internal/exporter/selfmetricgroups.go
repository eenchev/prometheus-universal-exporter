package exporter

import (
	"reflect"
	"strings"
	"sync"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Every self-metric family belongs to one group (model.SelfMetricGroup),
// which web.self_metrics.groups switches on or off as a whole, for the
// self-metrics endpoint and the OTLP export alike: a per-collector family
// by its descriptor's Group (selfmetrics.go), any other by its name here.
// selfMetricSet builds every family and leaves out those of the groups that
// are off. One of no group is published, and is a mistake
// (selfMetricMistake), which fails the package's tests.

// familyGroups are the groups of the families that have no descriptor, by
// name.
var familyGroups = map[string]model.SelfMetricGroup{
	"http_exporter_build_info":                                   model.SelfMetricsCore,
	probeDurationName:                                            model.SelfMetricsCore,
	"http_exporter_collector_config_valid":                       model.SelfMetricsCore,
	"http_exporter_config_reloads_total":                         model.SelfMetricsCore,
	"http_exporter_config_last_reload_successful":                model.SelfMetricsCore,
	"http_exporter_config_last_reload_success_timestamp_seconds": model.SelfMetricsCore,
	"http_exporter_static_targets":                               model.SelfMetricsCore,
	"http_exporter_static_targets_exported_via_otlp":             model.SelfMetricsCore,
	"http_exporter_rule_failures_total":                          model.SelfMetricsErrors,
	"http_exporter_trips_in_flight":                              model.SelfMetricsCapacity,
	"http_exporter_trips_max_concurrent":                         model.SelfMetricsCapacity,
	"http_exporter_trips_waiting":                                model.SelfMetricsCapacity,
	"http_exporter_connections_open":                             model.SelfMetricsCapacity,
	"http_exporter_connections_max":                              model.SelfMetricsCapacity,
	"http_exporter_connections_waiting":                          model.SelfMetricsCapacity,
	"http_exporter_connection_wait_failures_total":               model.SelfMetricsCapacity,
	"http_exporter_response_memory_bytes":                        model.SelfMetricsCapacity,
	"http_exporter_response_memory_max_bytes":                    model.SelfMetricsCapacity,
	"http_exporter_response_memory_waiting":                      model.SelfMetricsCapacity,
	"http_exporter_response_memory_wait_failures_total":          model.SelfMetricsCapacity,
	"http_exporter_python_pool_runs_waiting":                     model.SelfMetricsCapacity,
	"http_exporter_probes_seconds_total":                         model.SelfMetricsCapacity,
	"http_exporter_static_targets_scrape_seconds_total":          model.SelfMetricsCapacity,
	"http_exporter_cache_revalidations_total":                    model.SelfMetricsFeatures,
	"http_exporter_retries_total":                                model.SelfMetricsFeatures,
	"http_exporter_retries_refused_total":                        model.SelfMetricsFeatures,
	"http_exporter_host_rate_limit_waits_total":                  model.SelfMetricsFeatures,
	"http_exporter_host_rate_limit_refused_total":                model.SelfMetricsFeatures,
	"http_exporter_python_states":                                model.SelfMetricsFeatures,
	"http_exporter_python_state_bytes":                           model.SelfMetricsFeatures,
	"http_exporter_python_states_dropped_total":                  model.SelfMetricsFeatures,
	chainRequestsName:                                            model.SelfMetricsFeatures,
	chainStepFailuresName:                                        model.SelfMetricsFeatures,
	chainItemsName:                                               model.SelfMetricsFeatures,
	chainItemsCutName:                                            model.SelfMetricsFeatures,
	chainStepDurationsName:                                       model.SelfMetricsHistograms,
	"http_exporter_collector_scrape_duration_seconds":            model.SelfMetricsHistograms,
	"http_exporter_debug_runs_total":                             model.SelfMetricsDebug,
}

// familyPrefixes are the groups of the families named with a prefix, of
// those familyGroups does not name; no prefix is another's.
var familyPrefixes = []struct {
	prefix string
	group  model.SelfMetricGroup
}{
	{"http_exporter_secret_store_", model.SelfMetricsSecretStores},
	{"http_exporter_python_", model.SelfMetricsPython},
	{"http_exporter_allocator_", model.SelfMetricsAllocator},
	{"http_exporter_discovery_", model.SelfMetricsDiscovery},
	{"http_exporter_observer_", model.SelfMetricsDiscovery},
	// The discovery rules' families (discovery.RuleFamilies);
	// http_exporter_rule_failures_total, named above, is not one.
	{"http_exporter_rule_", model.SelfMetricsDiscovery},
	{"http_exporter_request_", model.SelfMetricsPerRequest},
	{"http_exporter_answer_", model.SelfMetricsAnswers},
	{"http_exporter_otlp_", model.SelfMetricsOTLP},
	{"process_", model.SelfMetricsRuntime},
	{"go_", model.SelfMetricsRuntime},
}

// descriptorGroups are the groups of the per-collector families, by name:
// a family of a request type's own that names no group is in its type's, as
// the type's registration lists it (fetch.RequestType.Families); one of a
// type the build left out is in none. It is read once the types have
// registered.
var descriptorGroups = sync.OnceValue(func() map[string]model.SelfMetricGroup {
	out := make(map[string]model.SelfMetricGroup, len(selfMetricDescriptors))
	for name, rt := range fetch.RequestTypes {
		for _, family := range rt.Families {
			out[family] = model.SelfMetricsType(name)
		}
		for _, counter := range rt.Counters {
			out[typeCounterName(name, counter.Suffix)] = model.SelfMetricsType(name)
		}
	}
	for _, d := range selfMetricDescriptors {
		if d.Group != "" {
			out[d.Name] = d.Group
		}
	}
	return out
})

// familyGroup is the group of the family name; false for a family of no
// group, which selfMetricSet keeps as a mistake.
func familyGroup(name string) (model.SelfMetricGroup, bool) {
	if g, ok := descriptorGroups()[name]; ok {
		return g, true
	}
	if g, ok := familyGroups[name]; ok {
		return g, true
	}
	for _, p := range familyPrefixes {
		if strings.HasPrefix(name, p.prefix) {
			return p.group, true
		}
	}
	return "", false
}

// selfMetricMistake is told of a self-metric the code got wrong, which no
// configuration can: a family of no group, or a request type's count in a
// series it does not declare. The exporter goes on; the package's tests
// fail on it (TestMain).
var selfMetricMistake = hook.New(func(string) {})

// selfMetricsConfig is the web.self_metrics block in force, as
// selfMetricsHook, set by the package's tests, changes it, and as the
// exporter's mode switches it: in allocator mode the Target Allocator asks
// the discovery sources and publishes what they found, so the exporter's
// integrations.discovery is off whatever the configuration says, and a sum
// of the exporter's and the allocator's series counts no source twice. It
// is read from the configuration in force at each use, so a reload changes
// it at once.
func (s *Server) selfMetricsConfig() model.SelfMetricsConfig {
	cfg := selfMetricsHook.Get()(s.manager.Get().Web.SelfMetrics)
	if s.allocatorStatus != nil {
		off := false
		cfg.Groups.Integrations.Discovery = &off
	}
	return cfg
}

// selfMetricsHook, set by the package's tests, changes the web.self_metrics
// block a test's server reads; as it is, the block in force.
var selfMetricsHook = hook.New(func(cfg model.SelfMetricsConfig) model.SelfMetricsConfig { return cfg })

// selfMetricGroupOn reports whether the running configuration publishes
// group.
func (s *Server) selfMetricGroupOn(group model.SelfMetricGroup) bool {
	return s.selfMetricsConfig().On(group)
}

// inGroupsOn leaves out of metrics the families of the groups that are off.
func (s *Server) inGroupsOn(metrics []model.Metric) []model.Metric {
	cfg := s.selfMetricsConfig()
	on := map[model.SelfMetricGroup]bool{}
	kept := metrics[:0]
	for _, m := range metrics {
		g, ok := familyGroup(m.Name)
		if !ok {
			selfMetricMistake.Get()(m.Name + " belongs to no self-metric group")
			kept = append(kept, m)
			continue
		}
		groupOn, seen := on[g]
		if !seen {
			groupOn = cfg.On(g)
			on[g] = groupOn
		}
		if groupOn {
			kept = append(kept, m)
		}
	}
	return kept
}

// collectorFeatures are the features a collector uses, its static targets
// in force included, whose families are published for it alone
// (selfMetricDescriptor.Uses).
type collectorFeatures struct {
	cache, backoff, login, rateLimit, pagination bool
}

// featuresOf is the features of every configured collector, by name, of
// targets the static targets in force.
func featuresOf(collectors []model.Collector, targets []model.StaticTarget) map[string]collectorFeatures {
	out := make(map[string]collectorFeatures, len(collectors))
	for i := range collectors {
		c := &collectors[i]
		out[c.Name] = collectorFeatures{
			cache:      model.UsesCache(c),
			backoff:    c.FailureBackoff != nil,
			login:      c.Request.Login != nil,
			rateLimit:  c.Request.RateLimit != nil,
			pagination: setsOwnKey(c.Request.Own, "pagination"),
		}
	}
	for i := range targets {
		t := &targets[i]
		f, ok := out[t.Collector]
		if !ok {
			continue
		}
		f.login = f.login || t.Request.Login != nil
		f.rateLimit = f.rateLimit || t.Request.RateLimit != nil
		out[t.Collector] = f
	}
	return out
}

// setsOwnKey reports whether own, a request type's own keys
// (model.RequestConfig.Own), sets key: the field read from it is not its
// zero value. A type without the key does not set it.
func setsOwnKey(own any, key string) bool {
	v := reflect.ValueOf(own)
	if !v.IsValid() {
		return false
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return false
	}
	for i := range v.NumField() {
		name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("yaml"), ",")
		if name == key {
			return !v.Field(i).IsZero()
		}
	}
	return false
}
