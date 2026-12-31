//go:build !select_request_types || request_type_kafka

package repository

import "strings"

// kafkaCollector is a configuration of one kafka collector, with a comment
// where a row writes a key of its request.
const kafkaCollector = `collectors:
  - name: demo
    request:
      type: kafka
      # request
    transform:
      type: jq
    metrics:
      - name: v
        expression: .brokers | length
`

// kafkaLoginCollector is kafkaCollector with an account, which every
// mechanism but OAUTHBEARER sends.
var kafkaLoginCollector = strings.Replace(kafkaCollector, "      # request\n", "      username: monitor\n      password_file: /etc/kafka-password\n      # request\n", 1)

// kafkaIAMCollector is kafkaCollector with an AWS_MSK_IAM login, whose
// region region is.
var kafkaIAMCollector = strings.Replace(kafkaCollector, "      # request\n", "      sasl_mechanism: AWS_MSK_IAM\n      # request\n", 1)

// kafkaSchemaKeys are the keys of a kafka collector that a schema holds to
// a rule: the SASL mechanism, one of five; the patterns of topics and
// groups, each at most 1000 characters; an AWS_MSK_IAM login's region; and
// the names of the topics' settings to report, the limits of what a scrape
// reports, and the keys of the kafka_shards source.
func kafkaSchemaKeys() []schemaKey {
	request := "      # request\n"
	long := `"` + strings.Repeat("a", 1001) + `"`
	rows := []schemaKey{
		{key: "collectors[].request.sasl_mechanism", of: "kafka", document: kafkaLoginCollector, at: request, setting: "      sasl_mechanism: %s\n", valid: "SCRAM-SHA-512", invalid: "GSSAPI", absent: true, empty: true, built: true},
		{key: "collectors[].request.include_topics[]", of: "kafka", document: kafkaCollector, at: request, setting: "      include_topics: [%s]\n", valid: "'orders\\..*'", invalid: long, absent: true, built: true},
		{key: "collectors[].request.exclude_topics[]", of: "kafka", document: kafkaCollector, at: request, setting: "      exclude_topics: [%s]\n", valid: "'__.*'", invalid: long, absent: true, built: true},
		{key: "collectors[].request.include_groups[]", of: "kafka", document: kafkaCollector, at: request, setting: "      include_groups: [%s]\n", valid: "billing", invalid: long, absent: true, built: true},
		{key: "collectors[].request.region", of: "kafka", document: kafkaIAMCollector, at: request, setting: "      region: %s\n", valid: "eu-west-1", invalid: `"EU West"`, absent: true, empty: true, built: true},
		{key: "collectors[].request.topic_configs[]", of: "kafka", document: kafkaCollector, at: request, setting: "      topic_configs: [%s]\n", valid: "retention.ms", invalid: "Retention.MS", absent: true, built: true},
		{key: "collectors[].request.exclude_groups[]", of: "kafka", document: kafkaCollector, at: request, setting: "      exclude_groups: [%s]\n", valid: "'console-.*'", invalid: long, absent: true, built: true},
		{key: "collectors[].request.max_groups", of: "kafka", document: kafkaCollector, at: request, setting: "      max_groups: %s\n", valid: "5000", invalid: "100001", absent: true, built: true},
		{key: "collectors[].request.max_partitions", of: "kafka", document: kafkaCollector, at: request, setting: "      max_partitions: %s\n", valid: "50000", invalid: "-1", absent: true, built: true},
		{key: "collectors[].request.metadata_ttl", of: "kafka", document: kafkaCollector, at: request, setting: "      metadata_ttl: %s\n", valid: "5m", invalid: "long", absent: true, duration: true, built: true},
	}
	// Its source of the static target file's discovered_targets.
	rows = append(rows, sourceRows("kafka_shards", sourceEntry("kafka_shards", "shards: 4", "{{address}}"), kafkaCollector, schemaKey{key: "targets[]", at: "          # kind\n", setting: "          targets: [%s]\n", valid: "tls://kafka1:9093", invalid: "http://kafka1"})...)
	return append(rows, sourceRows("kafka_shards", sourceEntry("kafka_shards", "targets: [kafka1]", "{{address}}"), kafkaCollector, schemaKey{key: "shards", at: "          # kind\n", setting: "          shards: %s\n", valid: "16", invalid: "0"})...)
}
