package exporter

import (
	"sort"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The dashboards of dashboards/, as the generator writes them
// (dashboardrender_test.go). A row's title ends with the self-metric group
// whose families it shows, as web.self_metrics.groups names it, which
// TestEachDashboardRowHoldsItsGroupsFamilies reads.

// h is the help of a self-metric family, which a panel of it says.
func h(name string) string {
	if help, ok := selfMetricHelp[name]; ok {
		return help
	}
	help, ok := extraHelp[name]
	if !ok {
		panic("no help of " + name + ", for its panel's description")
	}
	return help
}

// extraHelp is the help of the families selfMetricHelp has none of.
var extraHelp = map[string]string{
	"http_exporter_python_workers":                          pythonWorkersHelp,
	"http_exporter_python_worker_starts_total":              pythonWorkerStartsHelp,
	"http_exporter_python_worker_start_failures_total":      pythonStartFailuresHelp,
	"http_exporter_python_worker_stops_total":               pythonWorkerStopsHelp,
	"http_exporter_python_runs_total":                       pythonRunsHelp,
	"http_exporter_python_pool_workers":                     pythonPoolWorkersHelp,
	"http_exporter_python_pool_worker_starts_total":         pythonPoolStartsHelp,
	"http_exporter_python_pool_worker_start_failures_total": pythonPoolStartFailuresHelp,
	"http_exporter_python_pool_worker_stops_total":          pythonPoolStopsHelp,
	"http_exporter_python_pool_runs_total":                  pythonPoolRunsHelp,
	"http_exporter_collector_scrape_duration_seconds":       targetScrapeDurationHelp,
	chainRequestsName:                                       chainRequestsHelp,
	chainStepFailuresName:                                   chainStepFailuresHelp,
	chainItemsName:                                          chainItemsHelp,
	chainItemsCutName:                                       chainItemsCutHelp,
	chainStepDurationsName:                                  chainStepDurationHelp,
}

// exporterVars are the variables of the exporter's dashboards: the job and
// instances of one or many exporters, and their collectors, of a type when
// typeFamily, one of the type's families, is given.
func exporterVars(typeFamily string) []dashVar {
	collectors := `label_values(http_exporter_collector_config_valid{` + instanceMatchers + `}, collector)`
	if typeFamily != "" {
		collectors = `label_values(` + typeFamily + `{` + instanceMatchers + `}, collector)`
	}
	all := ""
	if typeFamily == "" {
		all = ".+"
	}
	return []dashVar{
		{name: "job", label: "Job", query: `label_values(http_exporter_build_info, job)`},
		{name: "instance", label: "Instance", query: `label_values(http_exporter_build_info{job=~"$job"}, instance)`},
		// Every collector is listed on the exporter's dashboard, so there All
		// is .+ and its queries stay short with many collectors. On a type's,
		// All is the collectors listed, those of the type.
		{name: "collector", label: "Collector", query: collectors, all: all},
	}
}

// exporterDashboard is the dashboard of every group but the request types'
// own, a row a group.
func exporterDashboard() dashboard {
	c := csel
	return dashboard{
		file: "exporter.json", uid: "pue-exporter", title: "Universal exporter",
		description: "The self-metrics of one or many prometheus-universal-exporter instances, a row for each group of web.self_metrics.groups: collapse or remove the row of a group that is off. The request types' own families have a dashboard each.",
		tags:        []string{dashTag, "exporter"},
		vars:        exporterVars(""),
		rows: []dashRow{
			{title: "Probes · groups.core", empty: "No exporter picked has a series of this.", panels: []dashPanel{
				counterPanel("Probes per second", h("http_exporter_scrapes_total"), "", "collector", c("http_exporter_scrapes_total")),
				{title: "Failed probes", empty: "No collector picked has a series of this.", description: "The share of probes that did not complete: 1 - http_exporter_scrape_success_total / http_exporter_scrapes_total.", unit: "percentunit", max: 1, targets: []dashTarget{{"1 - " + sumBy("collector", rate(c("http_exporter_scrape_success_total"))) + " / " + sumBy("collector", rate(c("http_exporter_scrapes_total"))), "{{collector}}"}}},
				quantilePanel("Probe duration", h(probeDurationName), "collector, kind", c("http_exporter_probe_duration_seconds_bucket")).emptyWhen("No collector picked was probed in this time."),
				{title: "Collectors", description: h("http_exporter_collector_config_valid"), kind: "stat", width: 6, targets: []dashTarget{{"count by (instance) (" + sel("http_exporter_collector_config_valid") + ")", "{{instance}}"}}},
				{title: "Static targets", description: h("http_exporter_static_targets") + " " + h("http_exporter_static_targets_exported_via_otlp"), kind: "stat", width: 6, targets: []dashTarget{
					{sumBy("instance", sel("http_exporter_static_targets")), "{{instance}}"},
					{sumBy("instance", sel("http_exporter_static_targets_exported_via_otlp")), "{{instance}} via OTLP"},
				}},
				{title: "Builds", description: h("http_exporter_build_info"), kind: "table", width: 24, columns: []string{"instance", "version", "revision", "goversion", "request_types", "sql_drivers"}, targets: []dashTarget{{maxBy("instance, version, revision, goversion, request_types, sql_drivers", sel("http_exporter_build_info")), ""}}},
				counterPanel("Configuration reloads", h("http_exporter_config_reloads_total"), "", "instance, file, result", sel("http_exporter_config_reloads_total")),
				{title: "Last reload", description: h("http_exporter_config_last_reload_successful") + " The time is since the last load that was put in force.", units: map[int]string{1: "s"}, targets: []dashTarget{
					{maxBy("instance, file", sel("http_exporter_config_last_reload_successful")), "{{instance}} {{file}} successful"},
					{since("instance, file", sel("http_exporter_config_last_reload_success_timestamp_seconds")), "{{instance}} {{file}} seconds since"},
				}},
			}},
			{title: "Errors · groups.errors", empty: "No collector picked has a series of this, or groups.errors is off.", panels: []dashPanel{
				counterPanel("Parse errors", h("http_exporter_parse_errors_total"), "", "collector", c("http_exporter_parse_errors_total")),
				counterPanel("Transform errors", h("http_exporter_transform_errors_total"), "", "collector", c("http_exporter_transform_errors_total")),
				counterPanel("Script errors", h("http_exporter_script_errors_total"), "", "collector", c("http_exporter_script_errors_total")),
				counterPanel("Missing keys", h("http_exporter_missing_keys_total"), "", "collector", c("http_exporter_missing_keys_total")),
				counterPanel("Rule failures", h("http_exporter_rule_failures_total"), "", "collector, metric", c("http_exporter_rule_failures_total")).emptyWhen("No collector picked has a metric rule with a name, or groups.errors is off."),
				counterPanel("Series limits exceeded", h("http_exporter_series_limit_exceeded_total"), "", "collector", c("http_exporter_series_limit_exceeded_total")),
				counterPanel("Expression memory exceeded", h("http_exporter_expression_memory_exceeded_total"), "", "collector", c("http_exporter_expression_memory_exceeded_total")),
				counterPanel("Invalid UTF-8", h("http_exporter_invalid_utf8_total"), "", "collector", c("http_exporter_invalid_utf8_total")),
				counterPanel("Targets refused", h("http_exporter_targets_refused_total"), "", "collector", c("http_exporter_targets_refused_total")),
				{title: "Decoder left out", description: h("http_exporter_decoder_series_left_out_total") + " " + h("http_exporter_decoder_lines_skipped_total"), unit: "ops", targets: []dashTarget{
					{sumBy("collector", rate(c("http_exporter_decoder_series_left_out_total"))), "{{collector}} series left out"},
					{sumBy("collector", rate(c("http_exporter_decoder_lines_skipped_total"))), "{{collector}} lines skipped"},
				}},
			}},
			{title: "Capacity · groups.capacity", empty: "No collector or exporter picked has a series of this, or groups.capacity is off.", panels: []dashPanel{
				gaugePanel("Probes in flight", h("http_exporter_probes_in_flight"), "", "collector", c("http_exporter_probes_in_flight")),
				{title: "Trips in flight", description: h("http_exporter_trips_in_flight") + " " + h("http_exporter_trips_max_concurrent") + " Without a limit it has no series here.", targets: []dashTarget{
					{sumBy("instance", sel("http_exporter_trips_in_flight")), "{{instance}} in flight"},
					{maxBy("instance", sel("http_exporter_trips_max_concurrent")) + " > 0", "{{instance}} --probe.max-concurrent"},
				}},
				{title: "Probes rejected", description: h("http_exporter_probes_rejected_total") + " " + h("http_exporter_probes_rejected_exporter_limit_total"), unit: "ops", targets: []dashTarget{
					{sumBy("collector", rate(c("http_exporter_probes_rejected_total"))), "{{collector}} max_concurrent_probes"},
					{sumBy("collector", rate(c("http_exporter_probes_rejected_exporter_limit_total"))), "{{collector}} --probe.max-concurrent"},
				}},
				counterPanel("Probes coalesced", h("http_exporter_probes_coalesced_total"), "", "collector", c("http_exporter_probes_coalesced_total")),
				{title: "Waiting", description: h("http_exporter_trips_waiting") + " " + h("http_exporter_python_pool_runs_waiting"), targets: []dashTarget{
					{sumBy("instance", sel("http_exporter_trips_waiting")), "{{instance}} static target scrapes"},
					{sumBy("instance", sel("http_exporter_python_pool_runs_waiting")), "{{instance}} Python runs"},
				}},
				{title: "Connections to targets", description: h("http_exporter_connections_open") + " " + h("http_exporter_connections_max") + " " + h("http_exporter_connections_waiting"), targets: []dashTarget{
					{sumBy("instance", sel("http_exporter_connections_open")), "{{instance}} open"},
					{maxBy("instance", sel("http_exporter_connections_max")) + " > 0", "{{instance}} most"},
					{sumBy("instance", sel("http_exporter_connections_waiting")), "{{instance}} waiting"},
				}},
				counterPanel("Connections not made", h("http_exporter_connection_wait_failures_total"), "", "instance", sel("http_exporter_connection_wait_failures_total")),
				{title: "Memory of answers", description: h("http_exporter_response_memory_bytes") + " " + h("http_exporter_response_memory_max_bytes"), unit: "bytes", targets: []dashTarget{
					{sumBy("instance", sel("http_exporter_response_memory_bytes")), "{{instance}} taken"},
					{maxBy("instance", sel("http_exporter_response_memory_max_bytes")), "{{instance}} most"},
				}},
				{title: "Waiting for memory", description: h("http_exporter_response_memory_waiting") + " " + h("http_exporter_response_memory_wait_failures_total"), targets: []dashTarget{
					{sumBy("instance", sel("http_exporter_response_memory_waiting")), "{{instance}} waiting"},
					{sumBy("instance", rate(sel("http_exporter_response_memory_wait_failures_total"))), "{{instance}} failed a second"},
				}},
				{title: "Busy", description: "The average number of probes and of static target scrapes in progress: the rates of http_exporter_probes_seconds_total and http_exporter_static_targets_scrape_seconds_total, the autoscaling counters.", targets: []dashTarget{
					{sumBy("instance", rate(sel("http_exporter_probes_seconds_total"))), "{{instance}} probes"},
					{sumBy("instance", rate(sel("http_exporter_static_targets_scrape_seconds_total"))), "{{instance}} static target scrapes"},
				}},
			}},
			{title: "Features · groups.features", empty: "No collector picked uses this, or groups.features is off.", panels: []dashPanel{
				{title: "Cache hit ratio", empty: "No collector picked has a response cache (cache.ttl).", description: "The share of the response cache's lookups that it answered: http_exporter_cache_hits_total / (http_exporter_cache_hits_total + http_exporter_cache_misses_total).", unit: "percentunit", max: 1, targets: []dashTarget{{sumBy("collector", rate(c("http_exporter_cache_hits_total"))) + " / (" + sumBy("collector", rate(c("http_exporter_cache_hits_total"))) + " + " + sumBy("collector", rate(c("http_exporter_cache_misses_total"))) + ")", "{{collector}}"}}},
				gaugePanel("Cache entries", h("http_exporter_cache_entries"), "", "collector", c("http_exporter_cache_entries")).emptyWhen("No collector picked has a response cache (cache.ttl)."),
				counterPanel("Stale results served", h("http_exporter_cache_stale_served_total"), "", "collector", c("http_exporter_cache_stale_served_total")).emptyWhen("No collector picked has a response cache (cache.ttl)."),
				counterPanel("Revalidations", h("http_exporter_cache_revalidations_total"), "", "collector, result", c("http_exporter_cache_revalidations_total")).emptyWhen("No http or graphite collector picked has a response cache (cache.ttl)."),
				counterPanel("Retries", h("http_exporter_retries_total"), "", "collector, reason", c("http_exporter_retries_total")).emptyWhen("No collector picked is of a request type that retries."),
				counterPanel("Retries refused", h("http_exporter_retries_refused_total"), "", "collector", c("http_exporter_retries_refused_total")).emptyWhen("No collector picked is of a request type that retries."),
				counterPanel("Probes backed off", h("http_exporter_backoff_skipped_total"), "", "collector", c("http_exporter_backoff_skipped_total")).emptyWhen("No collector picked has failure_backoff."),
				gaugePanel("Targets backing off", h("http_exporter_targets_backing_off"), "", "collector", c("http_exporter_targets_backing_off")).emptyWhen("No collector picked has failure_backoff."),
				{title: "Rate limits", empty: "No collector picked has request.rate_limit.", description: h("http_exporter_rate_limit_waits_total") + " " + h("http_exporter_rate_limit_refused_total"), unit: "ops", targets: []dashTarget{
					{sumBy("collector", rate(c("http_exporter_rate_limit_waits_total"))), "{{collector}} waited"},
					{sumBy("collector", rate(c("http_exporter_rate_limit_refused_total"))), "{{collector}} refused"},
				}},
				{title: "Rate limits per host", empty: "No exporter picked has rate_limits.", description: h("http_exporter_host_rate_limit_waits_total") + " " + h("http_exporter_host_rate_limit_refused_total"), unit: "ops", targets: []dashTarget{
					{sumBy("rule", rate(sel("http_exporter_host_rate_limit_waits_total"))), "{{rule}} waited"},
					{sumBy("rule", rate(sel("http_exporter_host_rate_limit_refused_total"))), "{{rule}} refused"},
				}},
				{title: "Logins", empty: "No collector picked has request.login.", description: h("http_exporter_logins_total") + " " + h("http_exporter_login_failures_total") + " " + h("http_exporter_login_refreshes_total"), unit: "ops", targets: []dashTarget{
					{sumBy("collector", rate(c("http_exporter_logins_total"))), "{{collector}} logins"},
					{sumBy("collector", rate(c("http_exporter_login_failures_total"))), "{{collector}} failed"},
					{sumBy("collector", rate(c("http_exporter_login_refreshes_total"))), "{{collector}} refreshed"},
				}},
				{title: "Pagination", empty: "No collector picked has request.pagination.", description: h("http_exporter_pages_fetched_total") + " " + h("http_exporter_pagination_max_pages_reached_total"), unit: "ops", targets: []dashTarget{
					{sumBy("collector", rate(c("http_exporter_pages_fetched_total"))), "{{collector}} pages"},
					{sumBy("collector", rate(c("http_exporter_pagination_max_pages_reached_total"))), "{{collector}} at max_pages"},
				}},
				{title: "Chain requests", empty: "No collector picked has request.then.", description: h(chainRequestsName) + " " + h(chainStepFailuresName), unit: "ops", targets: []dashTarget{
					{sumBy("collector, step", rate(c(chainRequestsName))), "{{collector}} {{step}}"},
					{sumBy("collector, step", rate(c(chainStepFailuresName))), "{{collector}} {{step}} failed"},
				}},
				{title: "Chain fan-out", empty: "No collector picked has request.then with a fan-out.", description: h(chainItemsName) + " " + h(chainItemsCutName), units: map[int]string{1: "ops"}, targets: []dashTarget{
					{sumBy("collector, step", c(chainItemsName)), "{{collector}} {{step}} items"},
					{sumBy("collector, step", rate(c(chainItemsCutName))), "{{collector}} {{step}} cut per second"},
				}},
				{title: "Python states", empty: "No collector picked has transform.state.", description: h("http_exporter_python_states") + " " + h("http_exporter_python_state_bytes"), units: map[int]string{1: "bytes"}, targets: []dashTarget{
					{sumBy("collector", c("http_exporter_python_states")), "{{collector}} states"},
					{sumBy("collector", c("http_exporter_python_state_bytes")), "{{collector}} bytes"},
				}},
				counterPanel("Python states dropped", h("http_exporter_python_states_dropped_total"), "", "collector", c("http_exporter_python_states_dropped_total")).emptyWhen("No collector picked has transform.state."),
			}},
			{title: "OTLP export · groups.integrations.otlp", empty: "No exporter picked sends metrics over OTLP (otlp.enabled).", collapsed: true, panels: []dashPanel{
				{title: "Metric exports", description: h("http_exporter_otlp_exports_total") + " " + h("http_exporter_otlp_export_retries_total"), unit: "ops", targets: []dashTarget{
					{sumBy("instance, result", rate(sel("http_exporter_otlp_exports_total"))), "{{instance}} {{result}}"},
					{sumBy("instance", rate(sel("http_exporter_otlp_export_retries_total"))), "{{instance}} retries"},
				}},
				{title: "Data points", description: h("http_exporter_otlp_points_sent_total") + " " + h("http_exporter_otlp_points_dropped_total"), unit: "ops", targets: []dashTarget{
					{sumBy("instance", rate(sel("http_exporter_otlp_points_sent_total"))), "{{instance}} sent"},
					{sumBy("instance", rate(sel("http_exporter_otlp_points_dropped_total"))), "{{instance}} dropped"},
				}},
				gaugePanel("Metric export duration", h("http_exporter_otlp_export_duration_seconds"), "s", "instance", sel("http_exporter_otlp_export_duration_seconds")),
				{title: "Since the last metric export", empty: "No OTLP export of the exporters picked has got through.", description: "Seconds since the last OTLP export that got through (http_exporter_otlp_last_export_success_timestamp_seconds); no series before the first.", unit: "s", targets: []dashTarget{{since("instance", sel("http_exporter_otlp_last_export_success_timestamp_seconds")), "{{instance}}"}}},
				counterPanel("Log exports", h("http_exporter_otlp_log_exports_total"), "", "instance, result", sel("http_exporter_otlp_log_exports_total")).emptyWhen("No exporter picked sends its log over OTLP (otlp.logs)."),
				{title: "Log records", empty: "No exporter picked sends its log over OTLP (otlp.logs).", description: h("http_exporter_otlp_log_records_sent_total") + " " + h("http_exporter_otlp_log_records_dropped_total"), unit: "ops", targets: []dashTarget{
					{sumBy("instance", rate(sel("http_exporter_otlp_log_records_sent_total"))), "{{instance}} sent"},
					{sumBy("instance", rate(sel("http_exporter_otlp_log_records_dropped_total"))), "{{instance}} dropped"},
				}},
				counterPanel("Trace exports", h("http_exporter_otlp_trace_exports_total"), "", "instance, result", sel("http_exporter_otlp_trace_exports_total")).emptyWhen("No exporter picked sends traces over OTLP (otlp.traces)."),
				{title: "Spans", empty: "No exporter picked sends traces over OTLP (otlp.traces).", description: h("http_exporter_otlp_spans_sent_total") + " " + h("http_exporter_otlp_spans_dropped_total"), unit: "ops", targets: []dashTarget{
					{sumBy("instance", rate(sel("http_exporter_otlp_spans_sent_total"))), "{{instance}} sent"},
					{sumBy("instance", rate(sel("http_exporter_otlp_spans_dropped_total"))), "{{instance}} dropped"},
				}},
				{title: "Traces", empty: "No exporter picked sends traces over OTLP (otlp.traces).", description: h("http_exporter_otlp_traces_kept_total") + " " + h("http_exporter_otlp_traces_dropped_total"), unit: "ops", width: 24, targets: []dashTarget{
					{sumBy("reason", rate(sel("http_exporter_otlp_traces_kept_total"))), "kept {{reason}}"},
					{sumBy("reason", rate(sel("http_exporter_otlp_traces_dropped_total"))), "dropped {{reason}}"},
				}},
			}},
			{title: "Target allocator · groups.integrations.allocator", empty: "No exporter picked takes its configuration from the target allocator.", collapsed: true, panels: []dashPanel{
				{title: "Bundles in force", description: "The generation of the bundle whose configuration each exporter has in force (http_exporter_allocator_generation_info).", kind: "table", columns: []string{"instance", "generation"}, targets: []dashTarget{{maxBy("instance, generation", sel("http_exporter_allocator_generation_info")), ""}}},
				{title: "Since the last sync", description: "Seconds since each exporter last heard from the allocator which bundle is its own (http_exporter_allocator_last_sync_timestamp_seconds); no series before the first.", unit: "s", targets: []dashTarget{{since("instance", sel("http_exporter_allocator_last_sync_timestamp_seconds")), "{{instance}}"}}},
				counterPanel("Sync errors", "Failed exchanges with the allocator, by stage: heartbeat, fetch, write or views (http_exporter_allocator_sync_errors_total).", "", "instance, stage", sel("http_exporter_allocator_sync_errors_total")),
				counterPanel("Bundles refused", "Bundles the exporter would not load; the bundle in force stays (http_exporter_allocator_bundle_refused_total).", "", "instance", sel("http_exporter_allocator_bundle_refused_total")),
				{title: "Kept out of the members", empty: "None is, as it should be. An exporter kept out before its first bundle answers 503 here: the allocator's dashboard counts it under Members.", description: "The request types of the allocator's collectors an exporter's build lacks (http_exporter_allocator_missing_request_type), and the allocator's version of an exporter of another version under --members.same-version (http_exporter_allocator_required_version).", kind: "table", width: 24, columns: []string{"instance", "request_type", "version"}, targets: []dashTarget{
					{maxBy("instance, request_type", sel("http_exporter_allocator_missing_request_type")), ""},
					{maxBy("instance, version", sel("http_exporter_allocator_required_version")), ""},
				}},
			}},
			{title: "Discovered static targets · groups.integrations.discovery", empty: "No static target file of the exporters picked has discovered_targets. In allocator mode the allocator asks the sources: see its dashboard.", collapsed: true, panels: []dashPanel{
				gaugePanel("Targets found", "Targets the source's last answer gave (http_exporter_discovery_targets).", "", "instance, entry, source", sel("http_exporter_discovery_targets")),
				counterPanel("Lookups", "Lookups of each source, by result (http_exporter_discovery_refreshes_total).", "", "instance, entry, source, result", sel("http_exporter_discovery_refreshes_total")),
				{title: "Since the last answer", description: "Seconds since each source last answered (http_exporter_discovery_last_success_timestamp_seconds); no series before the first.", unit: "s", targets: []dashTarget{{since("instance, entry, source", sel("http_exporter_discovery_last_success_timestamp_seconds")), "{{instance}} {{entry}} {{source}}"}}},
				gaugePanel("Observed endpoints", "Endpoints each observer last found, by type (http_exporter_observer_endpoints).", "", "instance, observer, type", sel("http_exporter_observer_endpoints")).emptyWhen("No static target file of the exporters picked has observers. In allocator mode the allocator runs them: see its dashboard."),
				counterPanel("Observer refreshes", "Refreshes of each observer, by result (http_exporter_observer_refreshes_total).", "", "instance, observer, result", sel("http_exporter_observer_refreshes_total")).emptyWhen("No static target file of the exporters picked has observers. In allocator mode the allocator runs them: see its dashboard."),
				{title: "Since each observer's last answer", empty: "No static target file of the exporters picked has observers, or none has answered. In allocator mode the allocator runs them: see its dashboard.", description: "Seconds since each observer last answered (http_exporter_observer_last_success_timestamp_seconds); no series before the first.", unit: "s", targets: []dashTarget{{since("instance, observer", sel("http_exporter_observer_last_success_timestamp_seconds")), "{{instance}} {{observer}}"}}},
				{title: "Discovery rules", empty: "No static target file of the exporters picked has discovery rules. In allocator mode the allocator runs them: see its dashboard.", description: "Endpoints each rule matched, targets it made, endpoints it skipped by reason, and its errors (http_exporter_rule_endpoints_matched, http_exporter_rule_targets, http_exporter_rule_endpoints_skipped, http_exporter_rule_errors_total).", units: map[int]string{3: "ops"}, targets: []dashTarget{
					{sumBy("instance, rule", sel("http_exporter_rule_endpoints_matched")), "{{instance}} {{rule}} matched"},
					{sumBy("instance, rule", sel("http_exporter_rule_targets")), "{{instance}} {{rule}} targets"},
					{sumBy("instance, rule, reason", sel("http_exporter_rule_endpoints_skipped")), "{{instance}} {{rule}} skipped {{reason}}"},
					{sumBy("instance, rule", rate(sel("http_exporter_rule_errors_total"))), "{{instance}} {{rule}} errors per second"},
				}},
			}},
			{title: "Secret stores · groups.integrations.secret_stores", empty: "No exporter picked has secret_stores.", collapsed: true, panels: []dashPanel{
				{title: "Store requests", description: h("http_exporter_secret_store_requests_total") + " " + h("http_exporter_secret_store_failures_total"), unit: "ops", targets: []dashTarget{
					{sumBy("store", rate(sel("http_exporter_secret_store_requests_total"))), "{{store}} requests"},
					{sumBy("store", rate(sel("http_exporter_secret_store_failures_total"))), "{{store}} failed"},
				}},
				counterPanel("Stale reads", h("http_exporter_secret_store_stale_reads_total"), "", "store", sel("http_exporter_secret_store_stale_reads_total")),
				gaugePanel("Secrets kept", h("http_exporter_secret_store_secrets"), "", "instance, store", sel("http_exporter_secret_store_secrets")),
				gaugePanel("Memory of the secrets", h("http_exporter_secret_store_bytes"), "bytes", "instance, store", sel("http_exporter_secret_store_bytes")),
			}},
			{title: "Debug runs · groups.integrations.debug", empty: "No exporter picked has a series of this, or groups.integrations.debug is off.", collapsed: true, panels: []dashPanel{
				counterPanel("Debug runs", h("http_exporter_debug_runs_total"), "", "instance, kind, result", sel("http_exporter_debug_runs_total")),
			}},
			{title: "Resources · groups.runtime", empty: "No exporter picked has a series of this, or groups.runtime is off.", panels: []dashPanel{
				counterPanel("CPU", "CPU seconds per second the process used (process_cpu_seconds_total).", "short", "instance", sel("process_cpu_seconds_total")),
				{title: "Memory", description: "The process's resident memory and the Go heap in use (process_resident_memory_bytes, go_memstats_heap_inuse_bytes).", unit: "bytes", targets: []dashTarget{
					{sumBy("instance", sel("process_resident_memory_bytes")), "{{instance}} resident"},
					{sumBy("instance", sel("go_memstats_heap_inuse_bytes")), "{{instance}} heap in use"},
				}},
				{title: "Goroutines and threads", description: "go_goroutines and go_threads.", targets: []dashTarget{
					{sumBy("instance", sel("go_goroutines")), "{{instance}} goroutines"},
					{sumBy("instance", sel("go_threads")), "{{instance}} threads"},
				}},
				gaugePanel("Open files", "File descriptors the process has open (process_open_fds).", "", "instance", sel("process_open_fds")),
			}},
			{title: "Last scrape details · groups.details", empty: "The details group is off by default: web.self_metrics.groups.details turns it on.", collapsed: true, panels: []dashPanel{
				gaugePanel("Last probe duration", h("http_exporter_scrape_duration_seconds"), "s", "collector", c("http_exporter_scrape_duration_seconds")),
				{title: "Last status", description: h("http_exporter_scrape_http_status_code") + " " + h("http_exporter_scrape_grpc_status_code"), belowZero: true, targets: []dashTarget{
					{maxBy("collector", c("http_exporter_scrape_http_status_code")), "{{collector}} status"},
					{maxBy("collector", c("http_exporter_scrape_grpc_status_code")), "{{collector}} gRPC code"},
				}},
				gaugePanel("Last response size", h("http_exporter_scrape_response_bytes"), "bytes", "collector", c("http_exporter_scrape_response_bytes")),
				counterPanel("Responses decoded", h("http_exporter_decode_success_total"), "", "collector", c("http_exporter_decode_success_total")),
				counterPanel("Metrics emitted", h("http_exporter_metrics_emitted_total"), "", "collector", c("http_exporter_metrics_emitted_total")),
				gaugePanel("Last script duration", h("http_exporter_script_duration_seconds"), "s", "collector", c("http_exporter_script_duration_seconds")).emptyWhen("The details group is off by default (web.self_metrics.groups.details)."),
				gaugePanel("Rows of the last statement", h("http_exporter_sql_rows"), "", "collector", c("http_exporter_sql_rows")).emptyWhen("The details group is off by default (web.self_metrics.groups.details), or no collector picked is of the type sql."),
			}},
			{title: "Python workers · groups.python", empty: "The python group is off by default (web.self_metrics.groups.python), or no collector picked runs Python.", collapsed: true, panels: []dashPanel{
				gaugePanel("Workers", h("http_exporter_python_workers"), "", "collector, state", c("http_exporter_python_workers")),
				counterPanel("Runs", h("http_exporter_python_runs_total"), "", "collector, outcome", c("http_exporter_python_runs_total")),
				{title: "Worker starts and stops", description: h("http_exporter_python_worker_starts_total") + " " + h("http_exporter_python_worker_start_failures_total") + " " + h("http_exporter_python_worker_stops_total"), unit: "ops", targets: []dashTarget{
					{sumBy("collector", rate(c("http_exporter_python_worker_starts_total"))), "{{collector}} started"},
					{sumBy("collector", rate(c("http_exporter_python_worker_start_failures_total"))), "{{collector}} failed to start"},
					{sumBy("collector, reason", rate(c("http_exporter_python_worker_stops_total"))), "{{collector}} stopped: {{reason}}"},
				}},
				gaugePanel("Pool workers", h("http_exporter_python_pool_workers"), "", "instance, state", sel("http_exporter_python_pool_workers")).emptyWhen("The python group is off by default (web.self_metrics.groups.python)."),
				counterPanel("Pool runs", h("http_exporter_python_pool_runs_total"), "", "instance, outcome", sel("http_exporter_python_pool_runs_total")).emptyWhen("The python group is off by default (web.self_metrics.groups.python)."),
				{title: "Pool worker starts and stops", empty: "The python group is off by default (web.self_metrics.groups.python).", description: h("http_exporter_python_pool_worker_starts_total") + " " + h("http_exporter_python_pool_worker_start_failures_total") + " " + h("http_exporter_python_pool_worker_stops_total"), unit: "ops", targets: []dashTarget{
					{sumBy("instance", rate(sel("http_exporter_python_pool_worker_starts_total"))), "{{instance}} started"},
					{sumBy("instance", rate(sel("http_exporter_python_pool_worker_start_failures_total"))), "{{instance}} failed to start"},
					{sumBy("instance, reason", rate(sel("http_exporter_python_pool_worker_stops_total"))), "{{instance}} stopped: {{reason}}"},
				}},
			}},
			{title: "Scrape-time histograms · groups.histograms", empty: "The histograms group is off by default (web.self_metrics.groups.histograms), or no collector picked was scraped in this time.", collapsed: true, panels: []dashPanel{
				quantilePanel("Trip duration", h("http_exporter_collector_scrape_duration_seconds"), "collector", c("http_exporter_collector_scrape_duration_seconds_bucket")),
				quantilePanel("Chain step duration", h(chainStepDurationsName), "collector, step", c(chainStepDurationsName+"_bucket")).emptyWhen("The histograms group is off by default (web.self_metrics.groups.histograms), or no collector picked with request.then was scraped in this time."),
			}},
			{title: "Answer sizes · groups.answers", empty: "The answers group is off by default: web.self_metrics.groups.answers turns it on.", collapsed: true, panels: []dashPanel{
				{title: "Answer bytes", description: h("http_exporter_answer_bytes_total") + " " + h("http_exporter_answer_sent_bytes_total"), unit: "Bps", targets: []dashTarget{
					{sumBy("endpoint", rate(sel("http_exporter_answer_bytes_total"))), "{{endpoint}} written"},
					{sumBy("endpoint", rate(sel("http_exporter_answer_sent_bytes_total"))), "{{endpoint}} sent"},
				}},
				{title: "Compression", description: "What gzip saves, by endpoint, and --web.gzip-level (http_exporter_answer_gzip_level).", belowZero: true, units: map[int]string{0: "percentunit"}, targets: []dashTarget{
					{"1 - " + sumBy("endpoint", rate(sel("http_exporter_answer_sent_bytes_total"))) + " / " + sumBy("endpoint", rate(sel("http_exporter_answer_bytes_total"))), "{{endpoint}} saved"},
					{maxBy("instance", sel("http_exporter_answer_gzip_level")), "{{instance}} gzip level"},
				}},
			}},
			{title: "Per request · groups.per_request", empty: "The per_request group is off by default: web.self_metrics.groups.per_request turns it on.", collapsed: true, panels: []dashPanel{
				{title: "Probes per second by request", description: "The per-request series of http_exporter_scrapes_total, those with http_method: the 20 busiest requests.", unit: "ops", width: 24, targets: []dashTarget{{"topk(20, " + sumBy("collector, http_method, url", rate(sel("http_exporter_scrapes_total", `collector=~"$collector"`, `http_method!=""`))) + ")", "{{collector}} {{http_method}} {{url}}"}}},
				{title: "Since each request's last scrape", description: "Seconds since the last scrape of each request (http_exporter_request_last_scrape_timestamp_seconds): the 20 longest.", unit: "s", targets: []dashTarget{{"topk(20, " + since("collector, http_method, url", sel("http_exporter_request_last_scrape_timestamp_seconds", `collector=~"$collector"`, `http_method!=""`)) + ")", "{{collector}} {{http_method}} {{url}}"}}},
				{title: "Requests tracked", description: "The requests that have series of their own, and those past the limit that have none (http_exporter_request_series_tracked, http_exporter_request_series_capped).", targets: []dashTarget{
					{sumBy("instance", sel("http_exporter_request_series_tracked")), "{{instance}} tracked"},
					{sumBy("instance", sel("http_exporter_request_series_capped")), "{{instance}} capped"},
				}},
			}},
		},
	}
}

// typeDashboards are the dashboards of the request types the build has
// that have families of their own, a dashboard a type: the probes of the
// type's collectors and the type's families, in groups.types.<type>.
func typeDashboards() []dashboard {
	var names []string
	for name, rt := range fetch.RequestTypes {
		if len(rt.Families) > 0 || len(rt.Counters) > 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var out []dashboard
	for _, name := range names {
		out = append(out, typeDashboard(name, fetch.RequestTypes[name]))
	}
	return out
}

// typeDashboard is the dashboard of the request type name.
func typeDashboard(name string, rt *fetch.RequestType) dashboard {
	var families []dashPanel
	first := ""
	for _, family := range rt.Families {
		if g, _ := familyGroup(family); g != model.SelfMetricsType(name) {
			continue
		}
		if first == "" {
			first = family
		}
		if strings.HasSuffix(family, "_total") {
			families = append(families, counterPanel(familyTitle(name, family), h(family), counterUnit(family), "collector", csel(family)))
		} else {
			families = append(families, gaugePanel(familyTitle(name, family), h(family), "", "collector", csel(family)))
		}
	}
	for _, counter := range rt.Counters {
		family := typeCounterName(name, counter.Suffix)
		if first == "" {
			first = family
		}
		labels := "collector"
		if counter.Label != "" {
			labels += ", " + counter.Label
		}
		families = append(families, counterPanel(familyTitle(name, family), counter.Help, counterUnit(family), labels, csel(family)))
	}
	// The probes of the type's collectors: its collector variable lists
	// those with series of the type's first family.
	probes := []dashPanel{
		counterPanel("Probes per second", h("http_exporter_scrapes_total"), "", "collector", csel("http_exporter_scrapes_total")),
		{title: "Failed probes", description: "The share of probes that did not complete: 1 - http_exporter_scrape_success_total / http_exporter_scrapes_total.", unit: "percentunit", max: 1, targets: []dashTarget{{"1 - " + sumBy("collector", rate(csel("http_exporter_scrape_success_total"))) + " / " + sumBy("collector", rate(csel("http_exporter_scrapes_total"))), "{{collector}}"}}},
		quantilePanel("Probe duration", h(probeDurationName), "collector, kind", csel("http_exporter_probe_duration_seconds_bucket")).emptyWhen("No " + name + " collector picked was probed in this time."),
	}
	empty := "The exporters picked have no " + name + " collectors, or groups.types." + name + " is off."
	return dashboard{
		file: "types/" + name + ".json", uid: "pue-type-" + name, title: "Universal exporter: " + name,
		description: "The " + name + " collectors of one or many prometheus-universal-exporter instances: their probes, and the " + name + " type's own families, web.self_metrics.groups.types." + name + ".",
		tags:        []string{dashTag, "exporter", "request-type"},
		vars:        exporterVars(first),
		rows: []dashRow{
			{title: "Probes · groups.core", empty: empty, panels: probes},
			{title: name + " · groups.types." + name, empty: empty, panels: families},
		},
	}
}

// familyTitle is a panel's title for a type's family: its name without the
// prefix and the type's name, its abbreviations as they are written.
func familyTitle(typeName, family string) string {
	title := strings.TrimPrefix(family, "http_exporter_"+typeName+"_")
	words := strings.Split(strings.TrimSuffix(title, "_total"), "_")
	for i, word := range words {
		if written, ok := abbreviations[word]; ok {
			words[i] = written
		} else if i == 0 {
			words[i] = strings.ToUpper(word[:1]) + word[1:]
		}
	}
	return strings.Join(words, " ")
}

// abbreviations are the words of the types' families that are not written in
// lower case.
var abbreviations = map[string]string{"crc": "CRC", "jetstream": "JetStream", "mbeans": "MBeans", "ocsp": "OCSP", "tcp": "TCP"}

// counterUnit is the unit of a type's counter's rate: bytes per second for
// a counter of bytes, otherwise the default.
func counterUnit(family string) string {
	if strings.Contains(family, "_bytes_") {
		return "Bps"
	}
	return ""
}

// allocatorDashboard is the dashboard of one or many target allocator
// instances, a row a group of its self-metrics. Only the leader publishes
// the members, the allocation and the discovery, so those take the max of
// the instances, which reads on when another comes to lead; what each
// instance does alone, its reloads, its peers and whether it leads, is by
// instance.
func allocatorDashboard() dashboard {
	return dashboard{
		file: "allocator.json", uid: "pue-allocator", title: "Universal exporter: target allocator",
		description: "The metrics of one or many pue-allocator instances. The members, the allocation and the discovery are the leader's, whichever instance leads; what each instance does alone is by instance.",
		tags:        []string{dashTag, "allocator"},
		vars: []dashVar{
			// Every instance publishes its reloads, a follower too; the
			// members are the leader's alone.
			{name: "job", label: "Job", query: `label_values(pue_allocator_reloads_total, job)`},
			{name: "instance", label: "Instance", query: `label_values(pue_allocator_reloads_total{job=~"$job"}, instance)`},
		},
		rows: []dashRow{
			{title: "Members · allocator groups.core", empty: "No instance picked leads: the members are the leader's alone.", panels: []dashPanel{
				{title: "Members", description: "Members in the member list allocation uses, and live replicas kept out of it: for request types their build lacks, for another version, or under a name two exporters share (pue_allocator_members, pue_allocator_members_missing_request_types, pue_allocator_members_other_version, pue_allocator_members_same_name).", targets: []dashTarget{
					{maxBy("", sel("pue_allocator_members")), "members"},
					{maxBy("", sel("pue_allocator_members_missing_request_types")), "kept out: missing request types"},
					{maxBy("", sel("pue_allocator_members_other_version")), "kept out: other version"},
					{maxBy("", sel("pue_allocator_members_same_name")), "shared names"},
				}},
				{title: "Member list changes", description: "Changes of the member list, and heartbeats of new members refused at --members.max (pue_allocator_member_changes_total, pue_allocator_members_refused_total).", unit: "ops", targets: []dashTarget{
					{maxBy("", rate(sel("pue_allocator_member_changes_total"))), "changes"},
					{maxBy("", rate(sel("pue_allocator_members_refused_total"))), "refused"},
				}},
				counterPanel("Reloads", "Reloads of the input files that changed them, by result (pue_allocator_reloads_total).", "", "instance, result", sel("pue_allocator_reloads_total")).emptyWhen("No instance picked has a series of this."),
				{title: "Bundles", description: "The generation of the bundle each member is to have (pue_allocator_generation_info).", kind: "table", columns: []string{"member", "generation"}, targets: []dashTarget{{maxBy("member, generation", sel("pue_allocator_generation_info")), ""}}},
			}},
			{title: "Allocation · allocator groups.allocation", empty: "No instance picked leads, or the allocation group is off: the allocation is the leader's alone.", panels: []dashPanel{
				{title: "Targets", description: "Targets of the input files, by kind, and per member on average (pue_allocator_targets, pue_allocator_targets_per_member).", targets: []dashTarget{
					{maxBy("kind", sel("pue_allocator_targets")), "{{kind}}"},
					{maxBy("kind", sel("pue_allocator_targets_per_member")), "{{kind}} per member"},
				}},
				{title: "Targets per member", description: "Targets allocated to each member, by kind (pue_allocator_assigned).", targets: []dashTarget{{maxBy("member, kind", sel("pue_allocator_assigned")), "{{member}} {{kind}}"}}},
				{title: "Weight per member", description: "The weight of the targets allocated to each member, by kind (pue_allocator_assigned_weight).", targets: []dashTarget{{maxBy("member, kind", sel("pue_allocator_assigned_weight")), "{{member}} {{kind}}"}}},
				{title: "Load", description: "Each member's weight over its fair share, and how many members are overloaded by a unit too heavy for any member's room (pue_allocator_member_load_ratio, pue_allocator_overloaded_members).", targets: []dashTarget{
					{maxBy("member", sel("pue_allocator_member_load_ratio")), "{{member}} load"},
					{maxBy("", sel("pue_allocator_overloaded_members")), "overloaded members"},
				}},
				{title: "Capacity", description: "The capacity each member is placed by (pue_allocator_member_capacity).", targets: []dashTarget{{maxBy("member", sel("pue_allocator_member_capacity")), "{{member}}"}}},
				{title: "Weight label fallbacks", empty: "None, as it should be: every discovered target got its weight, or no weight_label is set. A follower does not publish this.", description: "Discovered targets whose owner's weight_label gave no weight, by kind, owner and reason (pue_allocator_weight_label_fallbacks_total).", unit: "ops", targets: []dashTarget{{maxBy("kind, owner, reason", rate(sel("pue_allocator_weight_label_fallbacks_total"))), "{{kind}} {{owner}} {{reason}}"}}},
				{title: "Static target results", description: "Static targets by the result of their last scrape, as the exporters told the allocator (pue_allocator_static_target_results). The allocator's page names the targets that need attention.", width: 24, targets: []dashTarget{{maxBy("result", sel("pue_allocator_static_target_results")), "{{result}}"}}},
			}},
			{title: "Peers and leadership · allocator groups.peers", empty: "The allocator runs without --peers, as one instance.", collapsed: true, panels: []dashPanel{
				{title: "Leader", description: "1 while an instance leads, and the instance each takes for the leader (pue_allocator_is_leader, pue_allocator_leader).", targets: []dashTarget{
					{maxBy("instance", sel("pue_allocator_is_leader")), "{{instance}} leads"},
					{maxBy("instance, peer", sel("pue_allocator_leader")), "{{instance}} follows {{peer}}"},
				}},
				{title: "Peers", description: "Instances live among the peers, how many must be for one to lead, and each other instance's liveness as each instance sees it (pue_allocator_peers, pue_allocator_peers_needed, pue_allocator_peer_up). With fewer live than needed, none leads and no new targets are discovered.", targets: []dashTarget{
					{maxBy("instance", sel("pue_allocator_peers")), "{{instance}} live peers"},
					{maxBy("", sel("pue_allocator_peers_needed")), "needed for a leader"},
					{maxBy("instance, peer", sel("pue_allocator_peer_up")), "{{instance}} sees {{peer}}"},
				}},
				{title: "Leader changes and peer failures", description: "Changes of the leader, and requests to the peers that failed, by request (pue_allocator_leader_changes_total, pue_allocator_peer_failures_total).", unit: "ops", targets: []dashTarget{
					{sumBy("instance", rate(sel("pue_allocator_leader_changes_total"))), "{{instance}} leader changes"},
					{sumBy("instance, request", rate(sel("pue_allocator_peer_failures_total"))), "{{instance}} {{request}} failures"},
				}},
				gaugePanel("Snapshot age", "Seconds since a follower last held the leader's snapshot; 0 while it leads. Up to about 12 seconds with the default timings while it is up to date (pue_allocator_snapshot_age_seconds).", "s", "instance", sel("pue_allocator_snapshot_age_seconds")),
			}},
			{title: "Discovery · allocator groups.discovery", empty: "No instance picked leads, or the allocator's files name no discovery source.", collapsed: true, panels: []dashPanel{
				{title: "Targets found", description: "Targets in the last good answer of each discovery source (pue_allocator_discovered_targets).", targets: []dashTarget{{maxBy("kind, owner, source", sel("pue_allocator_discovered_targets")), "{{kind}} {{owner}} {{source}}"}}},
				counterPanel("Refreshes", "Refreshes of each discovery source, by result, by the instance that asked (pue_allocator_discovery_refreshes_total).", "", "instance, kind, owner, source, result", sel("pue_allocator_discovery_refreshes_total")),
				{title: "Since the last answer", description: "Seconds since each discovery source last answered (pue_allocator_discovery_last_success_timestamp_seconds); no series before the first.", unit: "s", targets: []dashTarget{{since("kind, owner, source", sel("pue_allocator_discovery_last_success_timestamp_seconds")), "{{kind}} {{owner}} {{source}}"}}},
				{title: "Observed endpoints", empty: "No instance picked leads, or the allocator's files have no observers.", description: "Endpoints each observer last found, by type (pue_allocator_observer_endpoints).", targets: []dashTarget{{maxBy("observer, type", sel("pue_allocator_observer_endpoints")), "{{observer}} {{type}}"}}},
				counterPanel("Observer refreshes", "Refreshes of each observer, by result, by the instance that asked (pue_allocator_observer_refreshes_total).", "", "instance, observer, result", sel("pue_allocator_observer_refreshes_total")).emptyWhen("The allocator's files have no observers."),
				{title: "Since each observer's last answer", empty: "No instance picked leads, or no observer has answered.", description: "Seconds since each observer last answered (pue_allocator_observer_last_success_timestamp_seconds); no series before the first.", unit: "s", targets: []dashTarget{{since("observer", sel("pue_allocator_observer_last_success_timestamp_seconds")), "{{observer}}"}}},
				{title: "Discovery rules", empty: "No instance picked leads, or the allocator's files have no discovery rules.", description: "Endpoints each rule matched, targets it made, endpoints it skipped by reason, and its errors (pue_allocator_rule_endpoints_matched, pue_allocator_rule_targets, pue_allocator_rule_endpoints_skipped, pue_allocator_rule_errors_total).", width: 24, units: map[int]string{3: "ops"}, targets: []dashTarget{
					{maxBy("rule", sel("pue_allocator_rule_endpoints_matched")), "{{rule}} matched"},
					{maxBy("rule", sel("pue_allocator_rule_targets")), "{{rule}} targets"},
					{maxBy("rule, reason", sel("pue_allocator_rule_endpoints_skipped")), "{{rule}} skipped {{reason}}"},
					{maxBy("rule", rate(sel("pue_allocator_rule_errors_total"))), "{{rule}} errors per second"},
				}},
			}},
			{title: "Resources · allocator groups.runtime", empty: "No instance picked has a series of this, or the runtime group is off.", panels: []dashPanel{
				counterPanel("CPU", "CPU seconds per second each instance used (process_cpu_seconds_total).", "short", "instance", sel("process_cpu_seconds_total")),
				{title: "Memory", description: "Each instance's resident memory and the Go heap in use (process_resident_memory_bytes, go_memstats_heap_inuse_bytes).", unit: "bytes", targets: []dashTarget{
					{sumBy("instance", sel("process_resident_memory_bytes")), "{{instance}} resident"},
					{sumBy("instance", sel("go_memstats_heap_inuse_bytes")), "{{instance}} heap in use"},
				}},
				{title: "Goroutines and threads", description: "go_goroutines and go_threads.", targets: []dashTarget{
					{sumBy("instance", sel("go_goroutines")), "{{instance}} goroutines"},
					{sumBy("instance", sel("go_threads")), "{{instance}} threads"},
				}},
				gaugePanel("Open files", "File descriptors each instance has open (process_open_fds).", "", "instance", sel("process_open_fds")),
			}},
			{title: "OTLP export · allocator groups.otlp", empty: "No instance picked sends its metrics over OTLP (otlp.enabled of --self-metrics.file).", collapsed: true, panels: []dashPanel{
				counterPanel("Exports", "Exports of each instance's own metrics over OTLP, by result (pue_allocator_otlp_exports_total).", "", "instance, result", sel("pue_allocator_otlp_exports_total")),
				counterPanel("Points sent", "Data points each instance's OTLP exports delivered (pue_allocator_otlp_points_sent_total).", "", "instance", sel("pue_allocator_otlp_points_sent_total")),
				{title: "Since the last export", empty: "No OTLP export of the instances picked has got through.", description: "Seconds since each instance's OTLP export last succeeded (pue_allocator_otlp_last_export_success_timestamp_seconds); no series before the first.", unit: "s", width: 24, targets: []dashTarget{{since("instance", sel("pue_allocator_otlp_last_export_success_timestamp_seconds")), "{{instance}}"}}},
			}},
		},
	}
}
