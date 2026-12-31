package exporter

import "strings"

// kafkaMatchers hold a series of examples/kafka to the dashboard's job and
// cluster.
const kafkaMatchers = `job=~"$job",cluster=~"$cluster"`

// once is name's series, each counted once: the max of those that differ in
// nothing but where they were read. A cluster in shards has each series on one
// exporter, but for the while in which the target allocator hands a shard
// over and both exporters serve it, and an exporter or a Prometheus of which
// there are two serves every series twice.
func once(labels, name string, extra ...string) string {
	return maxBy(kafkaLabels(labels), name+"{"+strings.Join(append([]string{kafkaMatchers}, extra...), ",")+"}")
}

// onceRate is once of the per-second rates of name, so that a series that
// begins anew on another exporter is no reset of the other's.
func onceRate(labels, name string, extra ...string) string {
	return maxBy(kafkaLabels(labels), rate(name+"{"+strings.Join(append([]string{kafkaMatchers}, extra...), ",")+"}"))
}

// kafkaLabels are the labels given and the cluster's.
func kafkaLabels(labels string) string {
	if labels == "" {
		return "cluster"
	}
	return "cluster, " + labels
}

// top is the twenty largest series of expr, as a large cluster has thousands
// of topics and groups.
func top(expr string) string { return "topk(20, " + expr + ")" }

// kafkaDashboard is the dashboard of Kafka clusters as examples/kafka reads
// them, whole or in shards. Its series are the clusters', not the exporter's
// own, so its rows are of no self-metric group.
func kafkaDashboard() dashboard {
	const topic, group = `topic=~"$topic"`, `consumergroup=~"$consumergroup"`
	const largest = " The 20 largest."
	byGroup := func(expr string) []dashTarget {
		return []dashTarget{{top(sumBy("cluster, consumergroup", expr)), "{{cluster}} {{consumergroup}}"}}
	}
	byTopic := func(expr string) []dashTarget {
		return []dashTarget{{top(sumBy("cluster, topic", expr)), "{{cluster}} {{topic}}"}}
	}
	stat := func(title, description, expr string) dashPanel {
		return dashPanel{title: title, description: description, kind: "stat", width: 4, targets: []dashTarget{{expr, "{{cluster}}"}}}
	}
	return dashboard{
		file: "examples/kafka.json", uid: "pue-example-kafka", title: "Kafka clusters",
		description: "Kafka clusters as examples/kafka reads them, whole or split into shards over several exporters: each series is counted once, whichever exporters serve it. kafka_exporter's series of the same names show here too.",
		tags:        []string{dashTag, "example", "kafka"},
		vars: []dashVar{
			{name: "job", label: "Job", query: `label_values(kafka_topic_partitions, job)`},
			{name: "cluster", label: "Cluster", query: `label_values(kafka_topic_partitions{job=~"$job"}, cluster)`, all: ".*"},
			{name: "topic", label: "Topic", query: `label_values(kafka_topic_partitions{` + kafkaMatchers + `}, topic)`, all: ".+"},
			{name: "consumergroup", label: "Consumer group", query: `label_values(kafka_consumergroup_current_offset_sum{` + kafkaMatchers + `}, consumergroup)`, all: ".+"},
		},
		rows: []dashRow{
			{title: "Clusters", empty: "No Kafka cluster picked is read.", panels: []dashPanel{
				stat("Brokers", "The brokers of each cluster (kafka_brokers).", once("", "kafka_brokers")),
				stat("Topics", "The topics read of each cluster.", "count by (cluster) ("+once("topic", "kafka_topic_partitions")+")"),
				stat("Partitions", "The partitions of the topics read (kafka_topic_partitions).", sumBy("cluster", once("topic", "kafka_topic_partitions"))),
				stat("Consumer groups", "The consumer groups read of each cluster.", "count by (cluster) ("+once("consumergroup", "kafka_consumergroup_state")+")").emptyWhen("No consumer group was described, or kafka_exporter, which has no kafka_consumergroup_state, reads the cluster."),
				stat("Lag", "The messages that all consumer groups have yet to read, together (kafka_consumergroup_lag_sum).", sumBy("cluster", once("consumergroup, topic", "kafka_consumergroup_lag_sum"))).emptyWhen("No consumer group has a lag that is known."),
				stat("Shards read", "How many shards each cluster is read in, 1 for one that is not split. Fewer than kafka_shards writes out: the others' scrapes fail, and their groups and topics are missing here.", "count by (cluster) ("+once("shard", "kafka_scrape_errors")+")").emptyWhen("No cluster picked is read by examples/kafka."),
				{title: "Partitions in trouble", description: "Partitions with fewer replicas in sync than they have (kafka_topic_partition_under_replicated_partition), and without a leader (kafka_topic_partition_leader of -1).", targets: []dashTarget{
					{sumBy("cluster", once("topic, partition", "kafka_topic_partition_under_replicated_partition")), "{{cluster}} under-replicated"},
					{"count by (cluster) (" + once("topic, partition", "kafka_topic_partition_leader") + " == -1)", "{{cluster}} without a leader"},
				}},
				{title: "Scrape errors", empty: "No cluster picked is read by examples/kafka.", description: "The brokers, groups and partitions that a scrape could not ask, whose series are missing (kafka_scrape_errors), by shard. A broker that is down is an error of every shard, so the shards are not summed.", targets: []dashTarget{{once("shard", "kafka_scrape_errors"), "{{cluster}} {{shard}}"}}},
			}},
			{title: "Topics", empty: "No topic picked has a series of this.", panels: []dashPanel{
				{title: "Messages in per second", description: "The messages written to each topic a second (kafka_topic_partition_current_offset)." + largest, unit: "ops", targets: byTopic(onceRate("topic, partition", "kafka_topic_partition_current_offset", topic))},
				{title: "Messages kept", description: "The newest offset minus the oldest of each topic's partitions (kafka_topic_partition_current_offset, kafka_topic_partition_oldest_offset)." + largest, targets: byTopic(once("topic, partition", "kafka_topic_partition_current_offset", topic) + " - " + once("topic, partition", "kafka_topic_partition_oldest_offset", topic))},
			}},
			{title: "Consumer groups", empty: "No consumer group picked has a series of this.", panels: []dashPanel{
				{title: "Lag by group", description: "The messages each group has yet to read, over the topics picked (kafka_consumergroup_lag_sum). A group whose lag on a topic is not known, as while a partition's leader is down, has a gap for that topic." + largest, targets: byGroup(once("consumergroup, topic", "kafka_consumergroup_lag_sum", group, topic))},
				{title: "Lag by group and topic", description: "The same, by topic (kafka_consumergroup_lag_sum)." + largest, targets: []dashTarget{{top(once("consumergroup, topic", "kafka_consumergroup_lag_sum", group, topic)), "{{cluster}} {{consumergroup}} {{topic}}"}}},
				{title: "Lag in seconds", empty: "No consumer group picked has a lag in seconds, which is known from a partition's second scrape on; kafka_exporter has none.", description: "How long ago the first message that a group has not read was written (kafka_consumergroup_lag_seconds)." + largest, unit: "s", targets: []dashTarget{{top(once("consumergroup, topic", "kafka_consumergroup_lag_seconds", group, topic)), "{{cluster}} {{consumergroup}} {{topic}}"}}},
				{title: "Messages read per second", description: "How fast each group's committed offsets go on (kafka_consumergroup_current_offset_sum)." + largest, unit: "ops", targets: byGroup(onceRate("consumergroup, topic", "kafka_consumergroup_current_offset_sum", group, topic))},
				{title: "Members", description: "The members of each group (kafka_consumergroup_members)." + largest, targets: []dashTarget{{top(once("consumergroup", "kafka_consumergroup_members", group)), "{{cluster}} {{consumergroup}}"}}},
				{title: "Groups by state", empty: "No consumer group picked was described; kafka_exporter has no kafka_consumergroup_state.", description: "How many groups are in each state (kafka_consumergroup_state).", targets: []dashTarget{{"count by (cluster, state) (" + once("consumergroup, state", "kafka_consumergroup_state", group) + ")", "{{cluster}} {{state}}"}}},
				{title: "Offsets past the end of the topic", empty: "No group has committed an offset past the end of a topic, as it should be.", description: "How far a group's committed offsets are past the newest ones, while its lag reads 0: the topic lost messages, or was deleted and made again (kafka_consumergroup_ahead_sum)." + largest, targets: []dashTarget{{top(once("consumergroup, topic", "kafka_consumergroup_ahead_sum", group, topic) + " > 0"), "{{cluster}} {{consumergroup}} {{topic}}"}}},
			}},
		},
	}
}
