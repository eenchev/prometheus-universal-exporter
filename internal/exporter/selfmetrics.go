package exporter

import (
	"errors"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"maps"
	"net/http"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/expr"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/transform"
)

// statsValues are the exporter's own counters for one collector, or for one
// request when per-request self-metrics are configured. They are separated from the
// mutex so a consistent copy can be taken under the lock and rendered outside
// it.
type statsValues struct {
	probes, success, decodeOK, parseErrors, transformErrors, missing, scriptErrors, limitErrors, emitted, cacheHits, cacheMisses uint64
	// coalesced counts probes answered by sharing another probe's request.
	coalesced uint64
	// rejected counts probes turned away by max_concurrent_probes, and
	// rejectedByExporter those turned away by --probe.max-concurrent.
	rejected, rejectedByExporter uint64
	// refused counts trips request.allowed_targets or denied_targets
	// refused.
	refused uint64
	// staleServed counts failed trips answered with the last good result
	// (cache.stale_if_error).
	staleServed uint64
	// revalidatedNotModified and revalidatedModified count the trips that
	// revalidated a cached response, by the target's answer: 304 Not
	// Modified, or another (http_exporter_cache_revalidations_total).
	revalidatedNotModified, revalidatedModified uint64
	// retries counts the retries of the collector's requests, by reason
	// (fetch.RetryReasons).
	retries [len(fetch.RetryReasons)]uint64
	// retriesRefused counts the retries the collector's retry budget
	// refused.
	retriesRefused uint64
	// typeCounts are the counts of the collector's request type's own
	// counter families (fetch.TypeCounter), by series; nil before the
	// first.
	typeCounts map[fetch.TypeCount]uint64
	// backoffSkipped counts trips failure_backoff kept from their target
	// (backoff.go).
	backoffSkipped uint64
	// invalidUTF8 counts label values and help texts whose invalid UTF-8
	// was replaced.
	invalidUTF8 uint64
	// seriesLeftOut and linesSkipped count what the graphite decoder left
	// out before the rules saw it (graphitereport.go), linesSkipped also the
	// sample lines the prometheus decoder left out (prometheusreport.go).
	seriesLeftOut, linesSkipped uint64
	// pagesFetched counts the pages request.pagination fetched, and
	// pagesStopped the trips that stopped at its max_pages with another
	// page to come (paginationreport.go).
	pagesFetched, pagesStopped uint64
	// memoryStops counts the scrapes whose jq or yq expressions were
	// stopped at limits.max_expression_memory, each of them one of
	// limitErrors too.
	memoryStops uint64
	// lastScriptDuration is how long the Python of the last probe that ran any
	// took, in seconds.
	lastScriptDuration float64
	lastStatus         int
	// grpcCode is the gRPC status code of the last call of a grpc
	// collector, -1 when it made none; grpcCalled says there was a scrape
	// at all, before which the code is -1 too.
	grpcCode     int
	grpcCalled   bool
	lastBytes    int64
	lastDuration float64
	// lastScrape is only kept per request; the per-collector series has no
	// timestamp of its own.
	lastScrape time.Time
	// created is when these counters began to count (selfcreated.go).
	created time.Time
}

type serverStats struct {
	mu sync.Mutex
	statsValues
	// chain counts the steps of an http collector's chain, by step name
	// (chainreport.go). Only the per-collector statistics keep it.
	chain map[string]*chainStepStats
	// ruleFailures counts, per metric name, the series the collector's rules
	// could not produce and carried on without, under error_mode log or
	// ignore. Only the per-collector statistics keep it.
	ruleFailures map[string]uint64
	// durations is the collector's scrape-time histogram of the histograms
	// group (groupmetrics.go). Only the per-collector statistics keep it.
	durations durationHistogram
	// probeDurations and staticDurations are the collector's
	// http_exporter_probe_duration_seconds, of its probes and of its static
	// target scrapes (probedurations.go). Only the per-collector statistics
	// keep them.
	probeDurations, staticDurations durationHistogram
	// retired is set when a reload removed the collector these statistics
	// were of (reconcile.go). What a trip begun before then still counts in
	// them is no longer shown, and starts no tracked request
	// (requestTracker.adopt). A probe or scrape whose collector was removed
	// before it took any statistics gets statistics retired from the start
	// (Server.statsSince).
	retired atomic.Bool
	// since is the generation of the configuration the collector these
	// statistics are kept for has been there from (Server.statsSince). It is
	// set before they are kept and does not change.
	since uint64
}

// ruleFailureCount returns how many series of metric have failed.
func (s *serverStats) ruleFailureCount(metric string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ruleFailures[metric]
}

func (s *serverStats) snapshot() statsValues {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.statsValues
	v.typeCounts = maps.Clone(s.typeCounts)
	return v
}

// selfMetricDescriptors are the exporter's per-collector metric families, in
// the order they are exposed. Each has its name, type and help text, how
// its value is read, and which request types' collectors have it when not
// every type's do. They are the single source of all of it for both the
// text exposition and OTLP (selfMetricSet), so a
// family cannot be declared a gauge in one and a counter in the other. A
// shared placeholder help would make the endpoint self-documenting in name
// only: HELP is what a reader sees in Grafana's metric browser or `curl`.
var selfMetricDescriptors = []selfMetricDescriptor{
	{Name: "http_exporter_scrapes_total", Group: model.SelfMetricsCore, Type: model.CounterMetricType, Help: "Probes served for this collector, including those answered from the response cache.", Value: func(v statsValues) float64 { return float64(v.probes) }},
	{Name: "http_exporter_scrape_success_total", Group: model.SelfMetricsCore, Type: model.CounterMetricType, Help: "Probes for this collector that completed without a fatal error.", Value: func(v statsValues) float64 { return float64(v.success) }},
	{Name: "http_exporter_scrape_duration_seconds", Group: model.SelfMetricsDetails, Type: model.GaugeMetricType, Help: "Duration of the most recent probe of this collector, in seconds.", Value: func(v statsValues) float64 { return v.lastDuration }},
	{Name: "http_exporter_scrape_http_status_code", Group: model.SelfMetricsDetails, Type: model.GaugeMetricType, Help: "HTTP status the target returned on the most recent scrape, or 0 when the request failed before a response arrived.", Value: func(v statsValues) float64 { return float64(v.lastStatus) }},
	{Name: "http_exporter_scrape_grpc_status_code", Group: model.SelfMetricsDetails, Type: model.GaugeMetricType, Help: "gRPC status code of the most recent call of this grpc collector: 0 for OK, 14 for UNAVAILABLE; -1 before the first call, or when a scrape made none, as when the message did not encode.", Value: func(v statsValues) float64 {
		if !v.grpcCalled {
			return -1
		}
		return float64(v.grpcCode)
	}, Has: statusCodes},
	{Name: "http_exporter_scrape_response_bytes", Group: model.SelfMetricsDetails, Type: model.GaugeMetricType, Help: "Size of the most recent response body for this collector, in bytes.", Value: func(v statsValues) float64 { return float64(v.lastBytes) }},
	{Name: "http_exporter_decode_success_total", Group: model.SelfMetricsDetails, Type: model.CounterMetricType, Help: "Responses this collector decoded into its configured format.", Value: func(v statsValues) float64 { return float64(v.decodeOK) }},
	{Name: "http_exporter_parse_errors_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Responses this collector's decoder could not parse.", Value: func(v statsValues) float64 { return float64(v.parseErrors) }},
	{Name: "http_exporter_transform_errors_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Transforms that failed for this collector.", Value: func(v statsValues) float64 { return float64(v.transformErrors) }},
	{Name: "http_exporter_missing_keys_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Values the response did not contain: a failed transform's, and each series a metric rule carried on without.", Value: func(v statsValues) float64 { return float64(v.missing) }},
	{Name: "http_exporter_script_errors_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Python script failures during this collector's transform.", Value: func(v statsValues) float64 { return float64(v.scriptErrors) }},
	{Name: "http_exporter_script_duration_seconds", Group: model.SelfMetricsDetails, Type: model.GaugeMetricType, Help: "Duration of the most recent Python script run for this collector, in seconds.", Value: func(v statsValues) float64 { return v.lastScriptDuration }},
	{Name: "http_exporter_metrics_emitted_total", Group: model.SelfMetricsDetails, Type: model.CounterMetricType, Help: "Metrics this collector has produced across its scrapes.", Value: func(v statsValues) float64 { return float64(v.emitted) }},
	{Name: "http_exporter_invalid_utf8_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Label values and help texts this collector produced that were not valid UTF-8, whose invalid bytes were replaced with U+FFFD.", Value: func(v statsValues) float64 { return float64(v.invalidUTF8) }},
	{Name: "http_exporter_decoder_series_left_out_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Series the graphite decoder left out before the metric rules saw them: with no point that has a value, with the newest point older than decoder.graphite.max_age, or answered twice.", Value: func(v statsValues) float64 { return float64(v.seriesLeftOut) }},
	{Name: "http_exporter_decoder_lines_skipped_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Lines a decoder left out and read on: carbon lines the graphite decoder could not read, under decoder.graphite.invalid_lines: skip, and sample lines the prometheus decoder found to be no part of their histogram or summary family.", Value: func(v statsValues) float64 { return float64(v.linesSkipped) }},
	{Name: "http_exporter_pages_fetched_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.pagination }, Type: model.CounterMetricType, Help: "Pages this http collector's request.pagination fetched, the first of each trip included, in trips that ended with an answer.", Value: func(v statsValues) float64 { return float64(v.pagesFetched) }, Has: takesKey("pagination")},
	{Name: "http_exporter_pagination_max_pages_reached_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.pagination }, Type: model.CounterMetricType, Help: "Trips of this http collector that stopped at request.pagination.max_pages with another page to come; their series are of the pages fetched.", Value: func(v statsValues) float64 { return float64(v.pagesStopped) }, Has: takesKey("pagination")},
	{Name: "http_exporter_series_limit_exceeded_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Scrapes rejected for exceeding this collector's response size or series limits.", Value: func(v statsValues) float64 { return float64(v.limitErrors) }},
	{Name: "http_exporter_expression_memory_exceeded_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Scrapes of this collector stopped at limits.max_expression_memory, for what a jq or yq expression of its transform, its pagination or its login held; each is counted in http_exporter_series_limit_exceeded_total too.", Value: func(v statsValues) float64 { return float64(v.memoryStops) }},
	{Name: "http_exporter_cache_hits_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.cache }, Type: model.CounterMetricType, Help: "Probes answered from this collector's response cache.", Value: func(v statsValues) float64 { return float64(v.cacheHits) }},
	{Name: "http_exporter_cache_misses_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.cache }, Type: model.CounterMetricType, Help: "Probes that found no usable cache entry and went to the target; a probe that shared another's trip is counted in http_exporter_probes_coalesced_total instead, and one a concurrency limit turned away only as rejected.", Value: func(v statsValues) float64 { return float64(v.cacheMisses) }},
	{Name: "http_exporter_cache_stale_served_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.cache }, Type: model.CounterMetricType, Help: "Probes and static target scrapes whose trip to the target failed and that were answered with the last successful result instead, under cache.stale_if_error.", Value: func(v statsValues) float64 { return float64(v.staleServed) }},
	// What a collector's cache holds belongs to the collector, not to any one
	// request, so it has no per-request value.
	{Name: "http_exporter_cache_entries", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.cache }, Type: model.GaugeMetricType, Help: "Entries currently held in this collector's response cache, including stale ones kept for cache.stale_if_error and expired ones kept to be revalidated (cache.revalidate).", Of: cacheEntriesOf},
	{Name: "http_exporter_probes_in_flight", Group: model.SelfMetricsCapacity, Type: model.GaugeMetricType, Help: "Trips to this collector's targets in progress, which max_concurrent_probes bounds.", Of: probesInFlight},
	{Name: "http_exporter_probes_rejected_total", Group: model.SelfMetricsCapacity, Type: model.CounterMetricType, Help: "Probes answered 503, and static target scrapes that found no slot in time, because this collector already had max_concurrent_probes trips to its targets in progress.", Value: func(v statsValues) float64 { return float64(v.rejected) }},
	{Name: "http_exporter_probes_rejected_exporter_limit_total", Group: model.SelfMetricsCapacity, Type: model.CounterMetricType, Help: "Probes of this collector answered 503, and static target scrapes that found no slot in time, because the exporter already had --probe.max-concurrent trips to targets in progress.", Value: func(v statsValues) float64 { return float64(v.rejectedByExporter) }},
	// A collector that reads files, or lists what its configuration names,
	// takes no target lists, and has no target to refuse.
	{Name: "http_exporter_targets_refused_total", Group: model.SelfMetricsErrors, Type: model.CounterMetricType, Help: "Probes and static target scrapes whose target, or a redirect's, this collector's request.allowed_targets or denied_targets refused; a probe is answered 403.", Value: func(v statsValues) float64 { return float64(v.refused) }, Has: takesKey("allowed_targets")},
	{Name: "http_exporter_backoff_skipped_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.backoff }, Type: model.CounterMetricType, Help: "Probes and static target scrapes of this collector that failed at once without contacting their target, because failure_backoff was backing off from it after its consecutive failed scrapes.", Value: func(v statsValues) float64 { return float64(v.backoffSkipped) }},
	// Which targets are backing off is the collector's to know, not any
	// one request's.
	{Name: "http_exporter_targets_backing_off", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.backoff }, Type: model.GaugeMetricType, Help: "Targets of this collector whose probes and static target scrapes failure_backoff keeps from them now, within their wait or with the one trip after it in progress.", Of: targetsBackingOff},
	{Name: "http_exporter_probes_coalesced_total", Group: model.SelfMetricsCapacity, Type: model.CounterMetricType, Help: "Probes answered by sharing an identical probe already in flight instead of going to the target.", Value: func(v statsValues) float64 { return float64(v.coalesced) }},
	// The connections an sshfile collector keeps belong to the collector,
	// shared by its requests and those of other collectors with the same
	// settings, so they have no per-request value.
	{Name: "http_exporter_sshfile_connections", Type: model.GaugeMetricType, Help: "SSH connections this sshfile collector's scrapes use that are open now; a connection collectors with the same host and settings share is counted for each of them.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_sshfile_connects_total", Type: model.CounterMetricType, Help: "SSH connections this sshfile collector's scrapes made: the first to a host, and each made again after one broke, was closed idle or by keepalives, or had a file change.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_sshfile_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this sshfile collector that waited for room at its request.max_open_connections before they had a connection; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_sshfile_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this sshfile collector that failed at its request.max_open_connections: every connection it may open was held by a read or being made when their deadline came.", Of: limitFailures, Has: ownFamily},
	// An sshexec collector's connections are kept as an sshfile
	// collector's are, and counted apart, by families of its own.
	{Name: "http_exporter_sshexec_connections", Type: model.GaugeMetricType, Help: "SSH connections this sshexec collector's scrapes use that are open now; a connection collectors with the same host and settings share is counted for each of them.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_sshexec_connects_total", Type: model.CounterMetricType, Help: "SSH connections this sshexec collector's scrapes made: the first to a host, and each made again after one broke, was closed idle or by keepalives, or had a file change.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_sshexec_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this sshexec collector that waited for room at its request.max_open_connections before they had a connection; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_sshexec_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this sshexec collector that failed at its request.max_open_connections: every connection it may open was held by a command or being made when their deadline came.", Of: limitFailures, Has: ownFamily},
	// The connections an mqtt collector with keep_connection keeps.
	{Name: "http_exporter_mqtt_connections", Type: model.GaugeMetricType, Help: "Connections to brokers this mqtt collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_mqtt_connects_total", Type: model.CounterMetricType, Help: "Connections this mqtt collector made to keep, with request.keep_connection: the first to a broker, and each made again after one ended or was closed idle.", Of: connectionsMade, Has: ownFamily},
	// The connections a collector of the other types that keep them does
	// (fetch.KeptConns). A kafka collector's are made beside those it does not
	// keep, all in http_exporter_kafka_broker_connects_total.
	{Name: "http_exporter_amqp_connections", Type: model.GaugeMetricType, Help: "Connections to AMQP brokers this amqp collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_amqp_connects_total", Type: model.CounterMetricType, Help: "Connections this amqp collector made to keep, with request.keep_connection: the first to a server, one more for each scrape made at the same time as another, and each made again after one ended or was closed idle.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_amqp_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this amqp collector that waited for a connection at request.connections.max_per_target before they had one; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_amqp_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this amqp collector that failed at request.connections.max_per_target, no connection having been free before their deadline.", Of: limitFailures, Has: ownFamily},
	{Name: "http_exporter_gnmi_connections", Type: model.GaugeMetricType, Help: "Connections to devices this gnmi collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_gnmi_connects_total", Type: model.CounterMetricType, Help: "Connections this gnmi collector made to keep, with request.keep_connection: the first to a server, one more for each scrape made at the same time as another, and each made again after one ended or was closed idle.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_gnmi_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this gnmi collector that waited for a connection at request.connections.max_per_target before they had one; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_gnmi_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this gnmi collector that failed at request.connections.max_per_target, no connection having been free before their deadline.", Of: limitFailures, Has: ownFamily},
	{Name: "http_exporter_ldap_connections", Type: model.GaugeMetricType, Help: "Connections to LDAP servers this ldap collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_ldap_connects_total", Type: model.CounterMetricType, Help: "Connections this ldap collector made to keep, with request.keep_connection: the first to a server, one more for each scrape made at the same time as another, and each made again after one ended or was closed idle.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_ldap_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this ldap collector that waited for a connection at request.connections.max_per_target before they had one; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_ldap_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this ldap collector that failed at request.connections.max_per_target, no connection having been free before their deadline.", Of: limitFailures, Has: ownFamily},
	{Name: "http_exporter_mongodb_connections", Type: model.GaugeMetricType, Help: "Connections to MongoDB servers this mongodb collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_mongodb_connects_total", Type: model.CounterMetricType, Help: "Connections this mongodb collector made to keep, with request.keep_connection: the first to a server, one more for each scrape made at the same time as another, and each made again after one ended or was closed idle.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_mongodb_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this mongodb collector that waited for a connection at request.connections.max_per_target before they had one; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_mongodb_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this mongodb collector that failed at request.connections.max_per_target, no connection having been free before their deadline.", Of: limitFailures, Has: ownFamily},
	{Name: "http_exporter_nats_connections", Type: model.GaugeMetricType, Help: "Connections to NATS servers this nats collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_nats_connects_total", Type: model.CounterMetricType, Help: "Connections this nats collector made to keep, with request.keep_connection: the first to a server, one more for each scrape made at the same time as another, and each made again after one ended or was closed idle.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_nats_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this nats collector that waited for a connection at request.connections.max_per_target before they had one; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_nats_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this nats collector that failed at request.connections.max_per_target, no connection having been free before their deadline.", Of: limitFailures, Has: ownFamily},
	{Name: "http_exporter_opcua_connections", Type: model.GaugeMetricType, Help: "Connections to OPC UA servers, each with its session, this opcua collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_opcua_connects_total", Type: model.CounterMetricType, Help: "Connections this opcua collector made to keep, with request.keep_connection: the first to a server, one more for each scrape made at the same time as another, and each made again after one ended or was closed idle.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_opcua_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this opcua collector that waited for a connection at request.connections.max_per_target before they had one; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_opcua_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this opcua collector that failed at request.connections.max_per_target, no connection having been free before their deadline.", Of: limitFailures, Has: ownFamily},
	{Name: "http_exporter_redis_connections", Type: model.GaugeMetricType, Help: "Connections to Redis servers, and to Sentinels, this redis collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_redis_connects_total", Type: model.CounterMetricType, Help: "Connections this redis collector made to keep, with request.keep_connection: the first to a server, one more for each scrape made at the same time as another, and each made again after one ended or was closed idle.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_redis_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this redis collector that waited for a connection at request.connections.max_per_target before they had one; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_redis_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this redis collector that failed at request.connections.max_per_target, no connection having been free before their deadline.", Of: limitFailures, Has: ownFamily},
	{Name: "http_exporter_kafka_connections", Type: model.GaugeMetricType, Help: "Connections to brokers this kafka collector keeps open now, with request.keep_connection; 0 without it.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_kafka_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this kafka collector that waited for a connection to a broker at request.connections.max_per_target before they had one; 0 without the limit.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_kafka_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this kafka collector that failed at request.connections.max_per_target, no connection having been free before their deadline.", Of: limitFailures, Has: ownFamily},
	// What a gcpmonitoring collector's calls to Cloud Monitoring cost: the
	// calls, each page counted, and the series they returned, which is what
	// Google bills a read by.
	{Name: "http_exporter_gcpmonitoring_calls_total", Type: model.CounterMetricType, Help: "Calls this gcpmonitoring collector made to Cloud Monitoring's API, each page of a listing of metric types or a read of time series counted, whether answered or refused.", Of: typeCount("http_exporter_gcpmonitoring_calls_total"), Has: ownFamily},
	{Name: "http_exporter_gcpmonitoring_refused_calls_total", Type: model.CounterMetricType, Help: "Calls this gcpmonitoring collector made to Cloud Monitoring's API that it answered with another status than 200, such as 403 or 429.", Of: typeCount("http_exporter_gcpmonitoring_refused_calls_total"), Has: ownFamily},
	{Name: "http_exporter_gcpmonitoring_series_returned_total", Type: model.CounterMetricType, Help: "Time series the reads and queries of this gcpmonitoring collector returned, the unit Google bills a read by, which the status page's GCP Cloud Monitoring section gives a month of at the last hour's rate.", Of: typeCount("http_exporter_gcpmonitoring_series_returned_total"), Has: ownFamily},
	{Name: "http_exporter_gcpmonitoring_failed_reads_total", Type: model.CounterMetricType, Help: "Listings, reads of a metric type and PromQL queries of this gcpmonitoring collector that failed, came back incomplete or were not made since a 429 or the deadline cut the scrape short. A scrape that read anything answers without them, so a rate above 0 says that series are missing.", Of: typeCount("http_exporter_gcpmonitoring_failed_reads_total"), Has: ownFamily},
	{Name: "http_exporter_gcpmonitoring_duplicate_series_total", Type: model.CounterMetricType, Help: "Time series the API returned twice in one read of this gcpmonitoring collector, of which its answer kept the newest point, or that two of its PromQL queries returned, of which it kept the first.", Of: typeCount("http_exporter_gcpmonitoring_duplicate_series_total"), Has: ownFamily},
	{Name: "http_exporter_gcpmonitoring_dropped_series_total", Type: model.CounterMetricType, Help: "Time series of this gcpmonitoring collector's reads left out of its answer: of a STRING or MONEY value, which is no sample, or with no point; in stackdriver_exporter's names, one that is another series there; of its PromQL queries, one whose name, labels or value its answer cannot carry.", Of: typeCount("http_exporter_gcpmonitoring_dropped_series_total"), Has: ownFamily},
	// The pools of connections a sql collector keeps are the collector's,
	// one to a target, so they have no per-request value either.
	{Name: "http_exporter_sql_connections", Type: model.GaugeMetricType, Help: "Database connections this sql collector's pools have open now, in use or idle, across its targets.", Of: openConnections, Has: ownFamily},
	{Name: "http_exporter_sql_idle_connections", Type: model.GaugeMetricType, Help: "Database connections this sql collector's pools keep idle now, across its targets.", Of: poolIdle, Has: ownFamily},
	{Name: "http_exporter_sql_targets", Type: model.GaugeMetricType, Help: "Targets this sql collector has connections open to now, a server or Snowflake account, with the connection settings it reached it with, whatever databases and accounts it reached there; request.connections.max_targets bounds them.", Of: poolTargets, Has: ownFamily},
	{Name: "http_exporter_sql_connects_total", Type: model.CounterMetricType, Help: "Database connections this sql collector's pools made: the first to a target, and each made again after one broke, was closed idle or at its max_lifetime, or its pool was closed.", Of: connectionsMade, Has: ownFamily},
	{Name: "http_exporter_sql_keepalive_failures_total", Type: model.CounterMetricType, Help: "Pings of an idle connection of this sql collector's pools, with request.connections.keepalive.check ping, that failed, and idle connections found broken as they were taken to be pinged; 0 with check tcp.", Of: poolKeepaliveFailures, Has: ownFamily},
	{Name: "http_exporter_sql_limit_waits_total", Type: model.CounterMetricType, Help: "Scrapes of this sql collector that waited for a connection at request.connections.max_per_target before they had one.", Of: limitWaits, Has: ownFamily},
	{Name: "http_exporter_sql_limit_failures_total", Type: model.CounterMetricType, Help: "Scrapes of this sql collector that failed at request.connections.max_per_target, no connection having been free before their deadline, or at max_targets, every target being in use.", Of: limitFailures, Has: ownFamily},
	{Name: "http_exporter_sql_rows", Group: model.SelfMetricsDetails, Type: model.GaugeMetricType, Help: "Rows the last statement of this sql collector that succeeded returned, whichever target it ran on; 0 before one has.", Of: poolRows, Has: ownFamily},
	// The tokens request.login keeps are the collector's, shared by its
	// requests, so its logins have no per-request value either.
	{Name: "http_exporter_logins_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.login }, Type: model.CounterMetricType, Help: "Logins this http or graphite collector's request.login, or a static target's, made for a token: the first, each made again before the token expired or after the target refused it with 401, or a status of relogin_on. A token a steps login read from its keep_file is no login.", Of: loginsMade, Has: logsIn},
	{Name: "http_exporter_login_failures_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.login }, Type: model.CounterMetricType, Help: "Logins of this http or graphite collector that failed: the scrapes that needed their token failed in the login stage, unless the token kept was still valid and was used instead.", Of: loginsFailed, Has: logsIn},
	{Name: "http_exporter_login_refreshes_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.login }, Type: model.CounterMetricType, Help: "Logins of this http or graphite collector, of those counted in http_exporter_logins_total, that a steps login's refresh_steps made with the values kept, in place of its whole steps; 0 without refresh_steps.", Of: loginRefreshes, Has: logsIn},
	// The buckets of request.rate_limit are the collector's, shared by its
	// requests to an origin, so their waits have no per-request value
	// either. They are counted by collector, never by the target or origin
	// a probe names.
	{Name: "http_exporter_rate_limit_waits_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.rateLimit }, Type: model.CounterMetricType, Help: "Requests of this http or graphite collector, each attempt, page, redirect and login request counted, that waited for their turn under its request.rate_limit, or a static target's, before they were sent.", Of: rateLimitWaits, Has: takesKey("rate_limit")},
	{Name: "http_exporter_rate_limit_refused_total", Group: model.SelfMetricsFeatures, Uses: func(f collectorFeatures) bool { return f.rateLimit }, Type: model.CounterMetricType, Help: "Requests of this http or graphite collector that its request.rate_limit, or a static target's, refused before they were sent, because their turn would have come at or past their deadline; the scrape failed with them.", Of: rateLimitRefused, Has: takesKey("rate_limit")},
}

// takesKey gives a family to the types that take the request key.
func takesKey(key string) func(*fetch.RequestType, string) bool {
	return func(rt *fetch.RequestType, _ string) bool { return rt.Takes(key) }
}

// ownFamily gives a family to the types that list it as their own.
func ownFamily(rt *fetch.RequestType, family string) bool {
	return slices.Contains(rt.Families, family)
}

// logsIn gives a family to the types that log in.
func logsIn(rt *fetch.RequestType, _ string) bool { return rt.Logins != nil }

// statusCodes gives a family to the types that report a status code.
func statusCodes(rt *fetch.RequestType, _ string) bool { return rt.StatusCodes }

// typeHasFamily reports whether the collectors of a request type have the
// family d, which only some types' have when it says which (Has).
func typeHasFamily(requestType string, d selfMetricDescriptor) bool {
	if d.Has == nil {
		return true
	}
	rt := fetch.RequestTypes[requestType]
	return rt != nil && d.Has(rt, d.Name)
}

// selfMetricDescriptor describes one per-collector self-metric family.
type selfMetricDescriptor struct {
	Name string
	Type model.MetricType
	Help string
	// Value reads the family's value from a collector's or a request's
	// counters. Of reads it, in its place, for a family that belongs to the
	// collector rather than to a request, which has no per-request value.
	Value func(statsValues) float64
	Of    func(v collectorView, collector string) float64
	// Group is the group the family is published in (selfmetricgroups.go);
	// unset for a family of one request type's own (Has: ownFamily), which
	// is in that type's group.
	Group model.SelfMetricGroup
	// Uses, when set, says a collector has the family only while it uses
	// the feature the family counts, as a response cache: a collector
	// without one has no series in it.
	Uses func(collectorFeatures) bool
	// Has, when set, says which request types' collectors have the family,
	// from the type's registration (fetch.RequestType). A collector of
	// another type has no series in it, so an exporter without such
	// collectors, or built without the types, does not show the family at
	// all. Which types have it is for the types to say.
	Has func(rt *fetch.RequestType, family string) bool
}

// created is the creation time of the family's series of the counters v:
// theirs for a counter, and none for a gauge.
func (d selfMetricDescriptor) created(v statsValues) int64 {
	if d.Type != model.CounterMetricType {
		return 0
	}
	return createdMillis(v.created)
}

// newServerStats returns counters that began to count at created.
func newServerStats(created time.Time) *serverStats {
	return &serverStats{statsValues: statsValues{created: created}}
}

// exporterMetricHelp describes the exporter-wide families, which carry no
// collector's counters.
var exporterMetricHelp = map[string]string{
	"http_exporter_build_info":                                 "1, with the exporter's version, revision, Go version, built request types and built sql drivers as labels.",
	probeDurationName:                                          probeDurationHelp,
	"http_exporter_collector_config_valid":                     "1 for every collector of the configuration in force; a rejected reload shows in http_exporter_config_last_reload_successful, not here.",
	"http_exporter_rule_failures_total":                        "Series a metric rule could not produce and the probe carried on without, under error_mode log or ignore.",
	"http_exporter_cache_revalidations_total":                  "Trips of this http or graphite collector that revalidated an expired cached response with If-None-Match or If-Modified-Since (cache.revalidate), by result: not_modified (the target answered 304 and the cached body was transformed again) or modified (it sent a new response the collector accepts).",
	"http_exporter_retries_total":                              "Retries of this collector's requests that were sent, by reason: status (an answer, a grpc status code or a DNS server's SERVFAIL the collector retries), timeout (an attempt that ran out of time, its retry.attempt_timeout or the connection's), connection (a connection that could not be made or broke), protocol (an HTTP/2 connection closed for a protocol error) or dns (a name the resolver could not look up for now). For a type that retries only its connections, the connections made again. Present for the collectors of the types with request.retry.",
	"http_exporter_retries_refused_total":                      "Retries of this collector's requests that its retry budget refused (request.retry.budget): over the last 10 seconds, its retries had come to the most its requests allow. Each request ended with what its last attempt got. Present for the collectors of the types with request.retry.",
	"http_exporter_host_rate_limit_waits_total":                "Requests of every http and graphite collector together, each attempt, page, redirect and login request counted, that waited for their turn under this entry of rate_limits before they were sent.",
	"http_exporter_host_rate_limit_refused_total":              "Requests of every http and graphite collector together that this entry of rate_limits refused before they were sent, because their turn would have come at or past their deadline; the scrape failed with them.",
	"http_exporter_secret_store_secrets":                       "Secrets this entry of secret_stores keeps in memory now: those it has read and a credential may still be read from, within cache_ttl and max_stale of the reading.",
	"http_exporter_secret_store_bytes":                         "About how many bytes of memory the secrets this entry of secret_stores holds take, those no longer of use and not yet dropped included. The sum over the stores is what all of them take.",
	"http_exporter_python_states":                              "States the exporter keeps of the Python scripts of this collector, which sets transform.state: one for each script, target and set of probe parameters that left one.",
	"http_exporter_python_state_bytes":                         "Bytes of those states, as the JSON they are kept as, together.",
	"http_exporter_python_states_dropped_total":                "States of this collector's scripts that the exporter dropped to keep the states of every collector within their number and size, those used longest ago first; the script of each started from an empty state at its next run.",
	"http_exporter_secret_store_requests_total":                "Requests the exporter made to this entry of secret_stores for a secret: the reads its cache did not answer.",
	"http_exporter_secret_store_failures_total":                "Requests to this entry of secret_stores that failed: the store could not be reached, refused the exporter, or had no such secret.",
	"http_exporter_secret_store_stale_reads_total":             "Credentials read from a secret this entry of secret_stores answered more than cache_ttl ago, because the store could not be asked again; max_stale bounds how long one is.",
	"http_exporter_trips_in_flight":                            "Trips to targets in progress, probes and static target scrapes of every collector together, which --probe.max-concurrent bounds.",
	"http_exporter_trips_max_concurrent":                       "--probe.max-concurrent: how many trips to targets may be in progress at once; 0 for no limit across collectors.",
	"http_exporter_connections_open":                           "Connections the exporter has open to targets, those being made, in use and idle, of every request type together, which http_exporter_connections_max bounds.",
	"http_exporter_connections_max":                            "The most connections the exporter has open to targets at once, half of the files the process may open (ulimit -n); 0 where the system does not tell how many that is.",
	"http_exporter_connections_waiting":                        "Connections that wait to be made until others are closed, because http_exporter_connections_max are open.",
	"http_exporter_connection_wait_failures_total":             "Connections that were not made, because http_exporter_connections_max were open and none was closed in time; the scrape failed in its fetch, and its target was not asked.",
	"http_exporter_response_memory_bytes":                      "Bytes that the answers of the trips in progress take in memory, by estimate: the answers, what is decoded of them and the requests under way, which http_exporter_response_memory_max_bytes bounds.",
	"http_exporter_response_memory_max_bytes":                  "The most memory the answers of the trips in progress may take together: half of the memory limit of the container or of the Go runtime, whichever is smaller, or 1 GiB where there is neither.",
	"http_exporter_response_memory_waiting":                    "Requests, answers and decodings of trips in progress that wait for others to end, because the answers in memory take http_exporter_response_memory_max_bytes.",
	"http_exporter_response_memory_wait_failures_total":        "Waits for memory for an answer that ended without, because no other trip gave enough back in time; the scrape failed in its fetch, or, of a fan-out, the item did.",
	"http_exporter_static_targets":                             "Static targets in force, those the static target file writes and those its discovered_targets found, served on the static targets endpoint.",
	"http_exporter_static_targets_exported_via_otlp":           "Static targets with export_via_otlp, also delivered over OTLP.",
	"http_exporter_static_targets_scrape_seconds_total":        "Seconds spent on static target scrapes, from the start of each to its end, waiting for a slot included; its rate is the average number of static target scrapes in progress.",
	"http_exporter_probes_seconds_total":                       "Seconds spent serving probes, from the start of each to its answer being ready, cache hits and shared probes included; its rate is the average number of probes in progress.",
	"http_exporter_answer_bytes_total":                         "Bytes of the answers of this endpoint (probe, self_metrics or static_targets) as its handler wrote them, before compression, errors and refusals included.",
	"http_exporter_answer_sent_bytes_total":                    "Bytes of the answers of this endpoint (probe, self_metrics or static_targets) written on to the client, after compression; the same as http_exporter_answer_bytes_total for an answer sent uncompressed.",
	"http_exporter_debug_runs_total":                           "Runs of the debug engine (web.ui.debug), by kind (probe: /probe?debug=true, static: /static-targets?debug=<name>, page: the Collectors page) and result: success (the trip went through whole), failure (it ran, or was taken and could not run, and did not go through whole) or invalid (it was refused before it ran); present only with web.ui.debug on, for the kinds its level serves.",
	"http_exporter_otlp_exports_total":                         "OTLP exports, each a delivery of everything pending with its retries, by result: success or failure.",
	"http_exporter_otlp_export_retries_total":                  "OTLP export attempts repeated after a network error, 429, 502, 503 or 504.",
	"http_exporter_otlp_points_sent_total":                     "Data points the OTLP endpoint accepted.",
	"http_exporter_otlp_points_dropped_total":                  "Data points given up on: refused by the OTLP endpoint with a status that is not retried, rejected by an export it accepted (partialSuccess), the oldest waiting past otlp.max_pending_points, or those of the last export before exiting when it failed.",
	"http_exporter_otlp_export_duration_seconds":               "Duration of the most recent OTLP export, its retries included.",
	"http_exporter_otlp_last_export_success_timestamp_seconds": "Unix time of the last OTLP export that got through; 0 before the first.",
	"http_exporter_otlp_log_exports_total":                     "OTLP exports of the exporter's own log (otlp.logs), each a delivery of the log records waiting with its retries, by result: success or failure.",
	"http_exporter_otlp_log_records_sent_total":                "Log records of the exporter's own log the OTLP endpoint accepted.",
	"http_exporter_otlp_log_records_dropped_total":             "Log records of the exporter's own log given up on: a line that found otlp.logs.max_pending_records waiting, records refused by the OTLP endpoint with a status that is not retried or rejected by an export it accepted (partialSuccess), or those of the last export before exiting when it failed.",
	"http_exporter_otlp_trace_exports_total":                   "Exports of the traces of slow and failed probes and static target scrapes over OTLP (otlp.traces), by result: success or failure. A retried export that got through is one success. Present while the trace export is on.",
	"http_exporter_otlp_spans_sent_total":                      "Spans the OTLP endpoint accepted of the trace export.",
	"http_exporter_otlp_spans_dropped_total":                   "Spans of the trace export given up on: those of a trace that found no room under otlp.traces.max_pending_spans, spans refused by the OTLP endpoint with a status that is not retried or rejected by an export it accepted (partialSuccess), or those of the last export before exiting when it failed.",
	"http_exporter_otlp_traces_kept_total":                     "Traces of probes and static target scrapes the trace export kept and queued (otlp.traces), whole traces, not spans, by reason: slow (otlp.traces.threshold), error (otlp.traces.errors), parent (otlp.traces.parent_based) or ratio (otlp.traces.sample_ratio). A kept trace the queue has no room for is counted in http_exporter_otlp_traces_dropped_total{reason=\"queue\"} too. Present while the trace export is on.",
	"http_exporter_otlp_traces_dropped_total":                  "Traces of probes and static target scrapes the trace export dropped whole, not spans, by reason: not_sampled (no rule of otlp.traces kept it), rate (kept, and over otlp.traces.max_per_second) or queue (kept, and no room under otlp.traces.max_pending_spans, when queued or when a failed export put it back). Present while the trace export is on.",
	"http_exporter_allocator_generation_info":                  "1, with the generation of the bundle from the target allocator whose configuration is in force as a label; absent before the first.",
	"http_exporter_allocator_last_sync_timestamp_seconds":      "Unix time the exporter last heard from the target allocator which bundle is its own, unchanged or new; 0 before the first.",
	"http_exporter_allocator_sync_errors_total":                "Failed exchanges with the target allocator, by stage: heartbeat, fetch (of the bundle), write (into the cache directory) or views (what the allocator's leader shows of the chained and Google Cloud collectors).",
	"http_exporter_allocator_bundle_refused_total":             "Bundles from the target allocator the exporter refused to put in force; the bundle in force stays.",
	"http_exporter_allocator_missing_request_type":             "1 for each request type of the target allocator's collectors this build lacks, which keeps the exporter out of its members; absent while it lacks none.",
	"http_exporter_allocator_required_version":                 "1, labelled with the target allocator's version, while the allocator keeps this exporter, of another version, out of its members (--members.same-version); absent otherwise.",
}

// selfMetricHelp indexes the help of every family the self-metrics carry
// but the runtime's, the per-request group's own and those of
// groupmetrics.go but its queues and gzip level.
var selfMetricHelp = func() map[string]string {
	out := make(map[string]string, len(selfMetricDescriptors)+len(exporterMetricHelp)+len(config.ReloadMetricHelp))
	for _, d := range selfMetricDescriptors {
		out[d.Name] = d.Help
	}
	maps.Copy(out, exporterMetricHelp)
	maps.Copy(out, config.ReloadMetricHelp)
	out["http_exporter_trips_waiting"] = tripsWaitingHelp
	out["http_exporter_python_pool_runs_waiting"] = pythonPoolWaitingHelp
	out["http_exporter_answer_gzip_level"] = answerGzipLevelHelp
	return out
}()

// metricsHandler serves the self-metrics. The text is rendered from the same
// set OTLP exports, by the same code as collector output, so the two cannot
// disagree about a family's type or help, and every family is one contiguous
// block with one HELP and one TYPE line.
//
// The series' creation times are written, as OpenMetrics' _created samples,
// only with web.self_metrics.created_timestamps (selfcreated.go).
//
// A scraper that prefers Prometheus's protobuf format is answered in it, with
// native histograms, unless web.self_metrics.native_histograms is false
// (protobuf.go).
func (s *Server) metricsHandler(w http.ResponseWriter, r *http.Request) {
	// The self-metrics are read as the probes and the static targets are:
	// any other method is refused, before anything is gathered.
	if !readOnly(w, r, "use GET or HEAD to read the self-metrics") {
		return
	}
	set := s.selfMetricSet()
	cfg := s.manager.Get().Web.SelfMetrics
	if !cfg.CreatedTimestamps {
		withoutCreated(&set)
	}
	if cfg.NativeHistogramsEnabled() && prefersProtobuf(r.Header.Get("Accept")) {
		writeProtobufMetricSet(w, &set)
		return
	}
	writeMetricSet(w, r, &set, false)
}

// collectorStats returns the counters of every configured collector, sorted
// by name, and the statistics they were read from. A collector a reload
// removed is not among them: its series stop, and Prometheus marks them stale
// (reconcile.go).
//
// Every probe takes the statistics lock to find its collector's statistics,
// so the only work done under it here is finding each collector's. Before the
// lock is taken, the names are read from the configuration by index (a
// collector is too large to copy for its name), and the slices and the map
// are made at their size. The map is filled once the lock is released
// (BenchmarkCollectorStats reports how long it is held). The first read
// after a reload that brought collectors in finds no statistics for them:
// it makes theirs with the lock released, and takes it again to keep them,
// so making them, the bulk of that read, is not done under it.
func (s *Server) collectorStats() (names []string, values map[string]statsValues, stats map[string]*serverStats) {
	followed := s.reconcile()
	collectors := followed.config.Collectors
	names = slices.Grow(names, len(collectors))
	for i := range collectors {
		names = append(names, collectors[i].Name)
	}
	found := make([]*serverStats, len(names))
	stats = make(map[string]*serverStats, len(names))
	read := statsReadHook.Get()
	lock := func() {
		read(true)
		s.statsMu.Lock()
	}
	unlock := func() {
		s.statsMu.Unlock()
		read(false)
	}
	missing := 0
	lock()
	for i, name := range names {
		if found[i] = s.statsFoundLocked(followed.generation, name); found[i] == nil {
			missing++
		}
	}
	unlock()
	if missing > 0 {
		// A collector first heard of here has its statistics made now; one
		// another reload removed since the configuration was read is shown
		// in this answer with none kept for it (statsSince). They are made
		// without the lock. A probe may have made some meanwhile, and those
		// are kept instead: statsSinceLockedWith returns the statistics the
		// map holds by then.
		fresh := make([]*serverStats, len(names))
		now := time.Now()
		for i := range names {
			if found[i] == nil {
				fresh[i] = newServerStats(now)
			}
		}
		lock()
		for i, name := range names {
			if found[i] == nil {
				found[i] = s.statsSinceLockedWith(followed.generation, name, fresh[i])
			}
		}
		unlock()
	}
	for i, name := range names {
		stats[name] = found[i]
	}
	sort.Strings(names)
	values = make(map[string]statsValues, len(names))
	for _, name := range names {
		values[name] = stats[name].snapshot()
	}
	return names, values, stats
}

// statsReadHook, set by tests, is called with true each time the read of
// every collector's statistics is about to take the statistics lock, and with
// false each time it has released it, so a benchmark can tell how long the
// lock is held.
var statsReadHook = hook.New(func(bool) {})

// selfMetricSet is every self-metric, grouped by family: each per-collector
// family with the collectors' series and then, with the per-request group,
// the per-request ones; then the exporter-wide families; then those of
// groupmetrics.go and the runtime's; and leaves out those of the groups that
// are off (selfmetricgroups.go).
func (s *Server) selfMetricSet() model.MetricSet {
	names, values, stats := s.collectorStats()
	cacheEntries := s.cache.Stats(time.Now())
	requests, requestFamilies := s.perRequestSamples()
	// The families that belong to a collector rather than to a request.
	requestTypes := map[string]string{}
	collectors := s.manager.Get().Collectors
	for i := range collectors {
		requestTypes[collectors[i].Name] = collectors[i].Request.Type
	}
	view := collectorView{s: s, requestTypes: requestTypes, cacheEntries: cacheEntries}
	features := featuresOf(collectors, s.manager.StaticTargets())
	has := func(d selfMetricDescriptor, collector string) bool {
		return typeHasFamily(requestTypes[collector], d) && (d.Uses == nil || d.Uses(features[collector]))
	}
	var out []model.Metric
	for _, d := range selfMetricDescriptors {
		for _, name := range names {
			if !has(d, name) {
				continue
			}
			var value float64
			if d.Value != nil {
				value = d.Value(values[name])
			} else {
				value = d.Of(view, name)
			}
			out = append(out, model.Metric{Name: d.Name, Help: d.Help, Type: d.Type, Value: value, Labels: map[string]string{"collector": name}, Created: d.created(values[name])})
		}
		if d.Value == nil {
			continue
		}
		for _, sample := range requests {
			if !has(d, sample.Key.Collector) {
				continue
			}
			out = append(out, model.Metric{Name: d.Name, Help: d.Help, Type: d.Type, Value: d.Value(sample.Values), Labels: requestLabels(sample.Key), Created: d.created(sample.Values)})
		}
	}
	out = append(out, s.probeDurationMetrics(names, stats)...)
	out = append(out, buildInfoMetric())
	collectors = s.manager.Get().Collectors
	for i := range collectors {
		out = append(out, ownMetric("http_exporter_collector_config_valid", model.GaugeMetricType, 1, map[string]string{"collector": collectors[i].Name}))
	}
	out = append(out, s.ruleFailureMetrics()...)
	out = append(out, s.chainMetrics()...)
	out = append(out, cacheRevalidationMetrics(names, values, requestTypes, features)...)
	out = append(out, retryMetrics(names, values, requestTypes)...)
	out = append(out, typeCounterMetrics(names, values, requestTypes)...)
	out = append(out, hostRateLimitMetrics()...)
	out = append(out, secretStoreMetrics()...)
	out = append(out, s.pythonStateMetrics(values)...)
	out = append(out, s.staticTargetCountMetrics()...)
	out = append(out, s.tripTotalMetrics()...)
	out = append(out, countingSince(connectionMetrics(), exporterStart())...)
	out = append(out, countingSince(s.loadMetrics(), exporterStart())...)
	out = append(out, countingSince(s.answerMetrics(), exporterStart())...)
	// The reload counters are the configuration manager's, and the OTLP ones
	// are the server's; a reload replaces neither. The go_ and process_ ones
	// are the runtime's and the kernel's. All count since the exporter
	// started.
	started := exporterStart()
	out = append(out, countingSince(s.manager.ReloadMetrics(), started)...)
	out = append(out, countingSince(s.manager.DiscoveryMetrics(), started)...)
	out = append(out, countingSince(s.otlpStatusMetrics(), started)...)
	out = append(out, countingSince(s.otlpLogStatusMetrics(), started)...)
	out = append(out, countingSince(s.otlpTraceStatusMetrics(), started)...)
	out = append(out, countingSince(s.allocatorStatusMetrics(), started)...)
	out = append(out, countingSince(s.debugRunMetrics(), started)...)
	out = append(out, requestFamilies...)
	out = append(out, s.collectorGroupMetrics(stats)...)
	out = append(out, countingSince(s.runtimeMetrics(), started)...)
	return model.MetricSet{Metrics: s.inGroupsOn(out)}
}

// collectorView is what the families that belong to a collector are read
// from (selfMetricDescriptor.Of) at one scrape of the self-metrics: the
// server, the collectors' request types, and their entries in the response
// cache.
type collectorView struct {
	s            *Server
	requestTypes map[string]string
	cacheEntries map[string]int
}

func cacheEntriesOf(v collectorView, name string) float64 { return float64(v.cacheEntries[name]) }
func probesInFlight(v collectorView, name string) float64 { return float64(v.s.trips.count(name)) }
func targetsBackingOff(v collectorView, name string) float64 {
	return float64(v.s.backoffs.backingOff(name))
}

// typeCount is a count of a family of a collector that its type gives
// (fetch.CollectorCount).
func typeCount(family string) func(collectorView, string) float64 {
	return func(v collectorView, name string) float64 {
		return fetch.CollectorCount(v.requestTypes[name], name, family)
	}
}

// The connections a collector keeps, and the waits and failures at its
// limit of them (fetch.CollectorConnections, CollectorConnectionLimit).
func openConnections(v collectorView, name string) float64 {
	open, _ := fetch.CollectorConnections(v.requestTypes[name], name)
	return float64(open)
}
func connectionsMade(v collectorView, name string) float64 {
	_, made := fetch.CollectorConnections(v.requestTypes[name], name)
	return float64(made)
}
func limitWaits(v collectorView, name string) float64 {
	waited, _ := fetch.CollectorConnectionLimit(v.requestTypes[name], name)
	return float64(waited)
}
func limitFailures(v collectorView, name string) float64 {
	_, failed := fetch.CollectorConnectionLimit(v.requestTypes[name], name)
	return float64(failed)
}

// The pools of a sql collector (fetch.CollectorPools).
func poolIdle(v collectorView, name string) float64 {
	return float64(fetch.CollectorPools(v.requestTypes[name], name).Idle)
}
func poolTargets(v collectorView, name string) float64 {
	return float64(fetch.CollectorPools(v.requestTypes[name], name).Targets)
}
func poolKeepaliveFailures(v collectorView, name string) float64 {
	return float64(fetch.CollectorPools(v.requestTypes[name], name).KeepaliveFailures)
}
func poolRows(v collectorView, name string) float64 {
	if rows := fetch.CollectorPools(v.requestTypes[name], name).Rows; rows != nil {
		return float64(*rows)
	}
	return 0
}

// The logins of a collector's request.login, and the waits and refusals of
// its request.rate_limit.
func loginsMade(v collectorView, name string) float64 {
	made, _ := fetch.CollectorLogins(v.requestTypes[name], name)
	return float64(made)
}
func loginsFailed(v collectorView, name string) float64 {
	_, failed := fetch.CollectorLogins(v.requestTypes[name], name)
	return float64(failed)
}
func loginRefreshes(v collectorView, name string) float64 {
	return float64(fetch.CollectorLoginRefreshes(v.requestTypes[name], name))
}
func rateLimitWaits(_ collectorView, name string) float64 {
	waited, _ := fetch.CollectorRateLimit(name)
	return float64(waited)
}
func rateLimitRefused(_ collectorView, name string) float64 {
	_, refused := fetch.CollectorRateLimit(name)
	return float64(refused)
}

// recordScriptDuration keeps the duration of a probe's Python, when it ran
// any, on the collector and the request.
func recordScriptDuration(rec statsRecorder, timer *transform.ScriptTimer) {
	if seconds, ran := timer.Seconds(); ran {
		rec.update(func(x *serverStats) { x.lastScriptDuration = seconds })
	}
}

// revalidationResults are the results http_exporter_cache_revalidations_total
// counts, and how each is read from a collector's counters.
var revalidationResults = []struct {
	result string
	value  func(statsValues) uint64
}{
	{"modified", func(v statsValues) uint64 { return v.revalidatedModified }},
	{"not_modified", func(v statsValues) uint64 { return v.revalidatedNotModified }},
}

// cacheRevalidationMetrics is http_exporter_cache_revalidations_total. It has
// a series, from zero, for each result of every http and graphite collector
// (the types whose responses are revalidated, fetch.Revalidable), so a rate
// works from the start. Like http_exporter_rule_failures_total, it is by
// collector only, with no per-request series.
func cacheRevalidationMetrics(names []string, values map[string]statsValues, requestTypes map[string]string, features map[string]collectorFeatures) []model.Metric {
	const name = "http_exporter_cache_revalidations_total"
	var out []model.Metric
	for _, collector := range names {
		if rt := fetch.RequestTypes[requestTypes[collector]]; rt == nil || !rt.Revalidates || !features[collector].cache {
			continue
		}
		v := values[collector]
		for _, r := range revalidationResults {
			out = append(out, model.Metric{
				Name: name, Help: exporterMetricHelp[name], Type: model.CounterMetricType,
				Value: float64(r.value(v)), Labels: map[string]string{"collector": collector, "result": r.result}, Created: createdMillis(v.created),
			})
		}
	}
	return out
}

// retryMetrics are http_exporter_retries_total, a series of each reason, and
// http_exporter_retries_refused_total for every collector whose type has
// request.retry, from zero, by collector only, as
// http_exporter_cache_revalidations_total is.
func retryMetrics(names []string, values map[string]statsValues, requestTypes map[string]string) []model.Metric {
	const made, refused = "http_exporter_retries_total", "http_exporter_retries_refused_total"
	var retrying []string
	for _, collector := range names {
		if rt := fetch.RequestTypes[requestTypes[collector]]; rt != nil && rt.Takes("retry") {
			retrying = append(retrying, collector)
		}
	}
	// Each family's series follow one another (otlpPoints).
	var out []model.Metric
	for _, collector := range retrying {
		v := values[collector]
		for reason, label := range fetch.RetryReasons {
			out = append(out, model.Metric{
				Name: made, Help: exporterMetricHelp[made], Type: model.CounterMetricType,
				Value: float64(v.retries[reason]), Labels: map[string]string{"collector": collector, "reason": label}, Created: createdMillis(v.created),
			})
		}
	}
	for _, collector := range retrying {
		v := values[collector]
		out = append(out, model.Metric{
			Name: refused, Help: exporterMetricHelp[refused], Type: model.CounterMetricType,
			Value: float64(v.retriesRefused), Labels: map[string]string{"collector": collector}, Created: createdMillis(v.created),
		})
	}
	return out
}

// ownMetric is a series of the exporter's own family name.
func ownMetric(name string, kind model.MetricType, value float64, labels map[string]string) model.Metric {
	return model.Metric{Name: name, Help: exporterMetricHelp[name], Type: kind, Value: value, Labels: labels}
}

// secretStoreMetrics are the families of secret_stores: one series of each
// for every store in force, labelled by its name, from zero. A store belongs
// to the exporter and is read by any collector, so the families have no
// collector label.
func secretStoreMetrics() []model.Metric {
	var out []model.Metric
	counts := fetch.SecretStoreCounts()
	for _, count := range counts {
		const name = "http_exporter_secret_store_secrets"
		out = append(out, ownMetric(name, model.GaugeMetricType, float64(count.Secrets), map[string]string{"store": count.Name}))
	}
	for _, count := range counts {
		const name = "http_exporter_secret_store_bytes"
		out = append(out, ownMetric(name, model.GaugeMetricType, float64(count.Bytes), map[string]string{"store": count.Name}))
	}
	storeOf := func(c fetch.SecretStoreCount) (string, time.Time) { return c.Name, c.Since }
	return append(out, entryCounters(counts, "store", storeOf,
		entryCounterFamily[fetch.SecretStoreCount]{"http_exporter_secret_store_requests_total", func(c fetch.SecretStoreCount) uint64 { return c.Requests }},
		entryCounterFamily[fetch.SecretStoreCount]{"http_exporter_secret_store_failures_total", func(c fetch.SecretStoreCount) uint64 { return c.Failed }},
		entryCounterFamily[fetch.SecretStoreCount]{"http_exporter_secret_store_stale_reads_total", func(c fetch.SecretStoreCount) uint64 { return c.Stale }},
	)...)
}

// entryCounterFamily is a counter family of the entries of a part of the
// configuration, such as secret_stores or rate_limits, and its value of
// each.
type entryCounterFamily[C any] struct {
	name  string
	value func(C) uint64
}

// entryCounters are a series of each family for every one of counts,
// labelled by its entry's name under label. entry gives the name, and when
// the entry began to count: an entry the exporter started with counts since
// its start, one a reload added since then.
func entryCounters[C any](counts []C, label string, entry func(C) (string, time.Time), families ...entryCounterFamily[C]) []model.Metric {
	var out []model.Metric
	for _, family := range families {
		for _, count := range counts {
			name, since := entry(count)
			created := exporterStart()
			if !since.IsZero() {
				created = since
			}
			out = append(out, model.Metric{Name: family.name, Help: exporterMetricHelp[family.name], Type: model.CounterMetricType, Value: float64(family.value(count)), Labels: map[string]string{label: name}, Created: createdMillis(created)})
		}
	}
	return out
}

// pythonStateMetrics are the families of transform.state: one series of each
// for every collector whose scripts keep a state, from zero. A collector
// without the key has none. The states are counted where they are kept
// (transform.PythonStateCounts), and follow a reload as the collector's other
// counts do (transform.FollowPythonStates). The dropped ones count since the
// collector's counters began, which values says.
func (s *Server) pythonStateMetrics(values map[string]statsValues) []model.Metric {
	var out []model.Metric
	collectors := s.manager.Get().Collectors
	var counts map[string]transform.PythonStateCount
	for i := range collectors {
		c := &collectors[i]
		if !c.Transform.State {
			continue
		}
		if counts == nil {
			counts = transform.PythonStateCounts()
		}
		count := counts[c.Name]
		labels := map[string]string{"collector": c.Name}
		for _, family := range []struct {
			name  string
			kind  model.MetricType
			value float64
		}{
			{"http_exporter_python_states", model.GaugeMetricType, float64(count.States)},
			{"http_exporter_python_state_bytes", model.GaugeMetricType, float64(count.Bytes)},
			{"http_exporter_python_states_dropped_total", model.CounterMetricType, float64(count.Dropped)},
		} {
			m := ownMetric(family.name, family.kind, family.value, labels)
			if family.kind == model.CounterMetricType {
				created := exporterStart()
				if v, counted := values[c.Name]; counted && !v.created.IsZero() {
					created = v.created
				}
				m.Created = createdMillis(created)
			}
			out = append(out, m)
		}
	}
	return out
}

// hostRateLimitMetrics are http_exporter_host_rate_limit_waits_total and
// http_exporter_host_rate_limit_refused_total: a series of each for every
// entry of rate_limits in force, labelled by its name, from zero. The
// buckets are the exporter's, shared by every collector, so the families
// have no collector label.
func hostRateLimitMetrics() []model.Metric {
	ruleOf := func(c fetch.HostRateLimitCount) (string, time.Time) { return c.Name, c.Since }
	return entryCounters(fetch.HostRateLimitCounts(), "rule", ruleOf,
		entryCounterFamily[fetch.HostRateLimitCount]{"http_exporter_host_rate_limit_waits_total", func(c fetch.HostRateLimitCount) uint64 { return c.Waited }},
		entryCounterFamily[fetch.HostRateLimitCount]{"http_exporter_host_rate_limit_refused_total", func(c fetch.HostRateLimitCount) uint64 { return c.Refused }},
	)
}

// ruleFailureMetrics is http_exporter_rule_failures_total: a series for every
// metric rule and derived entry of every collector, from zero. So a rate works
// from the start and a rule that never fails still has its series. Two rules
// exporting one metric name share it.
func (s *Server) ruleFailureMetrics() []model.Metric {
	var out []model.Metric
	collectors := s.manager.Get().Collectors
	for i := range collectors {
		c := &collectors[i]
		stats := s.statsFor(c.Name)
		// The failures are counted in the collector's statistics, and for as
		// long as those are kept, whenever the rule was added.
		created := createdMillis(stats.snapshot().created)
		seen := map[string]bool{}
		for _, rule := range transform.ReportedRules(c) {
			if rule.Name == "" || seen[rule.Name] {
				continue
			}
			seen[rule.Name] = true
			out = append(out, model.Metric{
				Name: "http_exporter_rule_failures_total", Help: exporterMetricHelp["http_exporter_rule_failures_total"], Type: model.CounterMetricType,
				Value: float64(stats.ruleFailureCount(rule.Name)), Labels: map[string]string{"collector": c.Name, "metric": rule.Name}, Created: created,
			})
		}
	}
	return out
}

// limitExceeded counts a scrape that err rejected for a limit, and, where
// the limit is limits.max_expression_memory, that too.
func (v *statsValues) limitExceeded(err error) {
	v.limitErrors++
	if _, ok := errors.AsType[*expr.MemoryExceeded](err); ok {
		v.memoryStops++
	}
}
