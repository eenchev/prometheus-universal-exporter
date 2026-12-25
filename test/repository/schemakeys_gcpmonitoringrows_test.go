//go:build !select_request_types || request_type_gcpmonitoring

package repository

// gcpmonitoringCollector is a configuration of one gcpmonitoring collector,
// with a comment where a row writes a key of its request,
// gcpmonitoringNoMetrics one without request.metrics, for the rows that
// write it, and gcpmonitoringPromQL one of a PromQL query, with a comment
// where a row writes a key of its entry.
const (
	gcpmonitoringCollector = `collectors:
  - name: demo
    request:
      type: gcpmonitoring
      metrics: [{prefix: compute.googleapis.com/}]
      # request
    transform:
      type: jq
    metrics:
      - name: v
        items: .series[]
        expression: .value
`
	gcpmonitoringPromQL = `collectors:
  - name: demo
    request:
      type: gcpmonitoring
      promql:
        - query: up
          # entry
    transform:
      type: jq
    metrics:
      - name: v
        items: .series[]
        expression: .value
`
	gcpmonitoringNoMetrics = `collectors:
  - name: demo
    request:
      type: gcpmonitoring
      # request
    transform:
      type: jq
    metrics:
      - name: v
        items: .series[]
        expression: .value
`
)

// gcpmonitoringSchemaKeys are the keys of a gcpmonitoring collector that a
// schema holds to a rule: scope, of two values; lookback, a duration or a
// placeholder; the durations; metadata_labels, system.<name> or user.<name>; and an entry's
// prefix and type, not empty, and its aggregation's aligner, reducer,
// group_by and alignment_period; and a promql entry's query, not empty,
// and its name, a metric name.
func gcpmonitoringSchemaKeys() []schemaKey {
	request := "      # request\n"
	rows := []schemaKey{
		{key: "collectors[].request.scope", document: gcpmonitoringCollector, at: request, setting: "      scope: %s\n", valid: "scope", invalid: "all", absent: true, empty: true, built: true},
		{key: "collectors[].request.lookback", document: gcpmonitoringCollector, at: request, setting: "      lookback: %s\n", valid: "10m", invalid: "long", absent: true, empty: true, built: true},
		{key: "collectors[].request.lookback", document: gcpmonitoringCollector, at: request, setting: "      lookback: %s\n", valid: `"{{param_lookback:10m}}"`, invalid: "-1s", absent: true, empty: true, built: true},
		{key: "collectors[].request.descriptor_ttl", document: gcpmonitoringCollector, at: request, setting: "      descriptor_ttl: %s\n", valid: "2h", invalid: "long", absent: true, duration: true, built: true},
		{key: "collectors[].request.metadata_labels[]", document: gcpmonitoringNoMetrics, at: request, setting: "      metadata_labels: [%s]\n      metrics: [{prefix: compute.googleapis.com/, aggregation: {aligner: ALIGN_MEAN, reducer: REDUCE_SUM, group_by: [metadata.system_labels.machine_type]}}]\n", valid: "system.machine_type", invalid: "machine_type", built: true},
		{key: "collectors[].request.metrics[].prefix", document: gcpmonitoringNoMetrics, at: request, setting: "      metrics: [{prefix: %s}]\n", valid: "compute.googleapis.com/", invalid: `""`, built: true},
		{key: "collectors[].request.metrics[].type", document: gcpmonitoringNoMetrics, at: request, setting: "      metrics: [{type: %s}]\n", valid: "compute.googleapis.com/instance/uptime", invalid: `""`, built: true, booleanAlone: "is no metric type", numberAlone: "is no metric type"},
		{key: "collectors[].request.metrics[].shard_by", document: gcpmonitoringNoMetrics, at: request, setting: "      scope: scope\n      metrics: [{prefix: compute.googleapis.com/, shard_by: %s}]\n", valid: "project", invalid: "zone", empty: true, built: true},
		{key: "collectors[].request.metrics[].shard_by", of: "without scope: scope", document: gcpmonitoringNoMetrics, at: request, setting: "      metrics: [{prefix: compute.googleapis.com/, shard_by: %s}]\n", valid: "type", invalid: "project", empty: true, built: true},
		{key: "collectors[].request.metrics[].aggregation.aligner", document: gcpmonitoringNoMetrics, at: request, setting: "      metrics: [{prefix: compute.googleapis.com/, aggregation: {alignment_period: 60s, aligner: %s}}]\n", valid: "ALIGN_MEAN", invalid: "MEAN", built: true},
		{key: "collectors[].request.metrics[].aggregation.reducer", document: gcpmonitoringNoMetrics, at: request, setting: "      metrics: [{prefix: compute.googleapis.com/, aggregation: {alignment_period: 60s, aligner: ALIGN_MEAN, reducer: %s}}]\n", valid: "REDUCE_SUM", invalid: "SUM", empty: true, built: true},
		{key: "collectors[].request.metrics[].aggregation.group_by[]", document: gcpmonitoringNoMetrics, at: request, setting: "      metrics: [{prefix: compute.googleapis.com/, aggregation: {alignment_period: 60s, aligner: ALIGN_MEAN, reducer: REDUCE_SUM, group_by: [%s]}}]\n", valid: "resource.labels.zone", invalid: "zone", built: true},
		{key: "collectors[].request.metrics[].aggregation.alignment_period", document: gcpmonitoringNoMetrics, at: request, setting: "      metrics: [{prefix: compute.googleapis.com/, aggregation: {aligner: ALIGN_MEAN, alignment_period: %s}}]\n", valid: "2m", invalid: "often", built: true},
		{key: "collectors[].request.metrics[].aggregation.alignment_period", of: "under its least", document: gcpmonitoringNoMetrics, at: request, setting: "      metrics: [{prefix: compute.googleapis.com/, aggregation: {aligner: ALIGN_MEAN, alignment_period: %s}}]\n", valid: "60s", invalid: "30s", built: true},
		{key: "collectors[].request.promql[].query", document: gcpmonitoringNoMetrics, at: request, setting: "      promql: [{query: %s, name: v}]\n", valid: "up", invalid: `""`, built: true},
		{key: "collectors[].request.promql[].name", document: gcpmonitoringPromQL, at: "          # entry\n", setting: "          name: %s\n", valid: "gcp_up", invalid: "9up", absent: true, empty: true, built: true},
	}
	// Its source of the static target file's discovered_targets.
	rows = append(rows, sourceRows("gcp_shards", sourceEntry("gcp_shards", "shards: 4", "{{address}}"), gcpmonitoringCollector, schemaKey{key: "targets[]", at: "          # kind\n", setting: "          targets: [%s]\n", valid: "projects/eu-monitoring", invalid: "eu-monitoring"})...)
	rows = append(rows, sourceRows("gcp_shards", sourceEntry("gcp_shards", "targets: [projects/eu-monitoring]", "{{address}}"), gcpmonitoringCollector, schemaKey{key: "shards", at: "          # kind\n", setting: "          shards: %s\n", valid: "16", invalid: "0"})...)
	return append(rows, sourceRows("gcp_projects", sourceEntry("gcp_projects", "api_url: https://crm.example", "{{address}}"), gcpmonitoringCollector, schemaKey{key: "parents[]", at: "          # kind\n", setting: "          parents: [%s]\n", valid: "folders/10", invalid: "projects/1", absent: true}, schemaKey{key: "query", at: "          # kind\n", setting: "          query: %s\n", valid: "labels.env:prod", invalid: "\"a\\tb\"", absent: true, empty: true})...)
}
