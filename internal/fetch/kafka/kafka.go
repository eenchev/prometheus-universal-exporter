package kafka

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The kafka request type asks a Kafka cluster, over Kafka's own protocol,
// how it stands: its brokers, its topics and their partitions' leaders,
// replicas and offsets, and its consumer groups, their members and their
// lag. It reads no message and writes nothing, and needs nothing outside
// the standard library: every request it sends is one of the admin APIs
// (kafkaproto.go), and it logs in with SASL (kafkasasl.go). Its target is
// a broker to begin with, host or host:port (port 9092), or tls://host:port
// for a listener that speaks TLS, which host:port is too when the collector
// has a tls block.
//
//	request:
//	  type: kafka
//	  username: monitor
//	  password_file: /etc/exporter/kafka-password
//	  sasl_mechanism: SCRAM-SHA-512
//	  include_groups: [billing, 'orders-.*']
//
// A scrape connects to the target and asks for the cluster's metadata,
// which lists the brokers, the topics and each partition's leader and
// replicas. It then connects to the brokers it needs, every one of them,
// each through the collector's target policy and with the same login, and
// asks:
//
//   - every broker for the consumer groups it coordinates (ListGroups);
//   - the broker that listed each chosen group, its coordinator, for the
//     group's state and members (DescribeGroups) and for its committed
//     offsets (OffsetFetch);
//   - each partition's leader for the partition's newest and oldest
//     offsets (ListOffsets), after the committed ones, so that a lag read
//     at once does not go below zero.
//
// The brokers are asked at once, each on its own connection, and every
// connection is closed when the scrape ends, or, with
// request.keep_connection, kept for the next one. The answer is one JSON
// document: the brokers, the chosen topics with their partitions, and the
// chosen groups with their lag by topic and by partition. A broker that
// cannot be reached once the metadata is read does not fail the scrape:
// what it would have answered is missing, and errors says why, so a rule
// sees a partial answer as one. The target failing does.

// KafkaConfig is a kafka collector's own request keys.
type KafkaConfig struct {
	// SASLMechanism is the login's mechanism: PLAIN, SCRAM-SHA-256,
	// SCRAM-SHA-512, OAUTHBEARER or AWS_MSK_IAM. Left out, it is PLAIN with
	// a username and OAUTHBEARER with a bearer_token_file.
	SASLMechanism string `yaml:"sasl_mechanism"`
	// AWSRegion is the region an AWS_MSK_IAM login signs for; left out, the
	// region of the target's MSK name, else the AWS SDK's configuration's.
	AWSRegion string `yaml:"region"`
	// IncludeTopics and IncludeGroups are regular expressions, one of
	// which a topic's or a group's whole name matches to be reported, every
	// one when left out; ExcludeTopics and ExcludeGroups leave out those one
	// of theirs matches.
	IncludeTopics []string `yaml:"include_topics"`
	ExcludeTopics []string `yaml:"exclude_topics"`
	IncludeGroups []string `yaml:"include_groups"`
	ExcludeGroups []string `yaml:"exclude_groups"`
	// InternalTopics reports Kafka's own topics too, such as
	// __consumer_offsets.
	InternalTopics bool `yaml:"internal_topics"`
	// LogDirs asks every broker for the disk its log directories and its
	// replicas take (DescribeLogDirs), and TopicConfigs the settings of
	// each chosen topic it names, such as retention.ms (DescribeConfigs)
	// (kafkadisk.go).
	LogDirs      bool     `yaml:"log_dirs"`
	TopicConfigs []string `yaml:"topic_configs"`
	// OffsetCommits reads the groups' offset commits in __consumer_offsets
	// (kafkacommits.go).
	OffsetCommits bool `yaml:"offset_commits"`
	// LagTimestamps reads a lagging group's lag in seconds from the message
	// at its committed offset, when it was written (kafkalagtimes.go).
	LagTimestamps bool `yaml:"lag_timestamps"`
	// MaxGroups and MaxPartitions bound the groups and the partitions a
	// scrape reports, kafkaMaxGroups and kafkaMaxPartitions when 0.
	MaxGroups     int `yaml:"max_groups"`
	MaxPartitions int `yaml:"max_partitions"`
	// MetadataTTL has the shards of a cluster that one exporter reads share
	// its metadata, kept for so long, instead of each reading it; 0 for not (kafkaview.go).
	MetadataTTL model.Duration `yaml:"metadata_ttl"`
}

// kafkaRequest is a kafka collector's own keys.
func kafkaRequest(c *model.Collector) KafkaConfig {
	own, _ := c.Request.Own.(KafkaConfig)
	return own
}

const (
	kafkaMethod  = "METADATA"
	kafkaTimeout = 30 * time.Second
	// kafkaMaxGroups and kafkaMaxPartitions bound the groups and the
	// partitions a scrape reports, which are each a series or more, unless
	// request.max_groups and max_partitions say otherwise, which
	// kafkaMostGroups and kafkaMostPartitions bound.
	kafkaMaxGroups      = 1000
	kafkaMaxPartitions  = 10_000
	kafkaMostGroups     = 100_000
	kafkaMostPartitions = 1_000_000
	// kafkaMaxPatterns and kafkaMaxPattern bound the patterns of a key and
	// the length of each.
	kafkaMaxPatterns = 100
	kafkaMaxPattern  = 1000
	// kafkaGroupsPerRequest bounds the groups one request asks a coordinator
	// about, so that no answer of a cluster of many is one huge frame.
	kafkaGroupsPerRequest = 500
	// kafkaMaxConfigs bounds the settings request.topic_configs names.
	kafkaMaxConfigs = 100
)

// kafkaPorts gives each scheme of a target its port.
var kafkaPorts = map[string]int{"": 9092, "kafka": 9092, "tls": 9092}

func init() {
	rt := kafkaConns.Register(&fetch.RequestType{
		Name:              fetch.RequestTypeKafka,
		Counters:          []fetch.TypeCounter{{Suffix: "broker_connects_total", Help: "Connections this collector made to brokers, the bootstrap broker's and each broker it asked."}, {Suffix: "requests_total", Help: "Requests this collector sent to brokers, its login's included."}},
		Fields:            []string{"retry", "username", "password_file", "bearer_token_file", "tls", "allowed_targets", "denied_targets", "keep_connection", "idle_timeout", "connections"},
		Config:            KafkaConfig{},
		KeyRules:          kafkaKeyRules,
		RetriesConnecting: true,
		Overrides:         []string{"timeout", fetch.PathParamPrefix},
		TargetFields:      []string{"retry", "timeout", "connections"},
		Requester:         kafkaRequester{},
		JSONAnswer:        true,
		TargetHint: func(*model.Collector) (string, string) {
			return "Kafka broker", "host, host:9092 or tls://host:9093, or a shard of its cluster: host:9092/shards/1of4"
		},
		AnswerHint:   "Paste the answer as the JSON document the exporter makes of it, as the Response of a run shows it",
		UnusedParams: fetch.UnusedParamsInLabels,
		Stage:        "kafka",
		CheckFiles:   fetch.BrokerFileWarnings,
		// How many it made is among broker_connects_total, which counts every
		// connection to a broker, kept or not.
		ConnectsCounted: true,
	})
	connections := rt.Follow
	rt.Follow = func(collectors []model.Collector, targets []model.StaticTarget) {
		connections(collectors, targets)
		kafkaTargets.follow(collectors, targets)
	}
	fetch.RegisterRequestType(rt)
}

// kafkaRequester is the kafka request type's Requester.
type kafkaRequester struct {
	fetch.BrokerTarget[kafkaTarget]
}

// kafkaTarget is how the targets of the type are written.
type kafkaTarget struct{}

// Syntax is the two schemes of a target and their ports.
func (kafkaTarget) Syntax() fetch.BrokerSyntax {
	return fetch.BrokerSyntax{Type: "kafka", TLS: "tls", Ports: kafkaPorts}
}

// Method is the http_method label of a kafka request: what a scrape asks
// first.
func (kafkaRequester) Method(*model.Collector, fetch.RequestOverrides) string { return kafkaMethod }

// kafkaMechanism is the mechanism a collector logs in with, "" for none.
func kafkaMechanism(c *model.Collector) string {
	switch m := kafkaRequest(c).SASLMechanism; {
	case m != "":
		return m
	case c.Request.BearerTokenFile != "":
		return kafkaOAuthBearer
	case c.Request.Username != "":
		return kafkaPlain
	}
	return ""
}

// Validate checks a kafka collector's request: a mechanism that has the
// credential it sends, and patterns that compile.
func (kafkaRequester) Validate(c *model.Collector) error {
	r, req := kafkaRequest(c), &c.Request
	switch mechanism := kafkaMechanism(c); {
	case r.SASLMechanism != "" && !slices.Contains(kafkaMechanisms, r.SASLMechanism):
		return fmt.Errorf("request.sasl_mechanism %q is none of %s", r.SASLMechanism, strings.Join(kafkaMechanisms, ", "))
	case req.BearerTokenFile != "" && (req.Username != "" || req.PasswordFile != ""):
		return errors.New("sets request.bearer_token_file beside request.username or password_file; a kafka login sends a token or a user and a password")
	case fetch.HasPathParams(req.BearerTokenFile):
		return errors.New("request.bearer_token_file has a placeholder; the token is the configuration's")
	case mechanism == kafkaOAuthBearer && req.BearerTokenFile == "":
		return errors.New("request.sasl_mechanism is OAUTHBEARER, which sends a token: set request.bearer_token_file")
	case r.AWSRegion != "" && mechanism != kafkaAWSMSKIAM:
		return errors.New("sets request.region without request.sasl_mechanism AWS_MSK_IAM, the login it signs for")
	case r.AWSRegion != "" && !kafkaRegionName.MatchString(r.AWSRegion):
		return fmt.Errorf("request.region is %q; want a region's name, such as eu-west-1", r.AWSRegion)
	case mechanism == kafkaAWSMSKIAM && (req.Username != "" || req.PasswordFile != "" || req.BearerTokenFile != ""):
		return errors.New("sets request.sasl_mechanism AWS_MSK_IAM beside request.username, password_file or bearer_token_file; the login signs its token with the AWS credentials the AWS SDK finds")
	case mechanism == kafkaAWSMSKIAM && fetch.KafkaAWSBuilt() != nil:
		return fmt.Errorf("request.sasl_mechanism: %w", fetch.KafkaAWSBuilt())
	case mechanism != "" && mechanism != kafkaOAuthBearer && mechanism != kafkaAWSMSKIAM && req.Username == "":
		return fmt.Errorf("request.sasl_mechanism is %s, which sends a user and a password: set request.username and password_file", mechanism)
	}
	for _, p := range []struct {
		key      string
		patterns []string
	}{{"include_topics", r.IncludeTopics}, {"exclude_topics", r.ExcludeTopics}, {"include_groups", r.IncludeGroups}, {"exclude_groups", r.ExcludeGroups}} {
		if len(p.patterns) > kafkaMaxPatterns {
			return fmt.Errorf("request.%s has more than %d patterns", p.key, kafkaMaxPatterns)
		}
		for i, pattern := range p.patterns {
			if pattern == "" {
				return fmt.Errorf("request.%s[%d] is empty; a pattern that matches every name is .*", p.key, i)
			}
			if len(pattern) > kafkaMaxPattern {
				return fmt.Errorf("request.%s[%d] is longer than %d characters", p.key, i, kafkaMaxPattern)
			}
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf("request.%s[%d] %q is not a regular expression: %w", p.key, i, pattern, err)
			}
		}
		if _, err := kafkaPattern(p.patterns); err != nil {
			return fmt.Errorf("request.%s does not compile as one regular expression: %w; end each \\Q with \\E", p.key, err)
		}
	}
	if len(r.TopicConfigs) > kafkaMaxConfigs {
		return fmt.Errorf("request.topic_configs names more than %d settings", kafkaMaxConfigs)
	}
	if r.MaxGroups < 0 || r.MaxGroups > kafkaMostGroups {
		return fmt.Errorf("request.max_groups is %d; want 1 to %d", r.MaxGroups, kafkaMostGroups)
	}
	if r.MaxPartitions < 0 || r.MaxPartitions > kafkaMostPartitions {
		return fmt.Errorf("request.max_partitions is %d; want 1 to %d", r.MaxPartitions, kafkaMostPartitions)
	}
	if r.MetadataTTL < 0 {
		return errors.New("request.metadata_ttl is negative")
	}
	for i, name := range r.TopicConfigs {
		if !kafkaConfigName.MatchString(name) {
			return fmt.Errorf("request.topic_configs[%d] is %q; want the name of a topic's setting, such as retention.ms or cleanup.policy", i, name)
		}
		if slices.Index(r.TopicConfigs, name) != i {
			return fmt.Errorf("request.topic_configs names %q twice", name)
		}
	}
	if err := fetch.CheckKeepConnection(c); err != nil {
		return err
	}
	return fetch.CheckBrokerAccount(c)
}

// kafkaConfigName is the name of a topic's setting.
var kafkaConfigName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)

// kafkaPattern compiles patterns of names, one of which a name matches
// whole; none is nil, which kafkaChosen reads as its default. Patterns that
// each compile may not together, as \Q without \E quotes what follows it too.
func kafkaPattern(patterns []string) (*regexp.Regexp, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	whole := make([]string, len(patterns))
	for i, pattern := range patterns {
		whole[i] = "(?:" + pattern + ")"
	}
	return regexp.Compile("^(?:" + strings.Join(whole, "|") + ")$")
}

// kafkaChoice is the patterns of names to include and to exclude, which
// Validate checked.
func kafkaChoice(include, exclude []string) (in, out *regexp.Regexp) {
	in, _ = kafkaPattern(include)
	out, _ = kafkaPattern(exclude)
	return in, out
}

// kafkaKeyRules is what the configuration schema says of a kafka
// collector's own keys.
func kafkaKeyRules() map[string]map[string]any {
	pattern := func(what string) map[string]any {
		return map[string]any{"maxItems": kafkaMaxPatterns, "description": "kafka: " + what}
	}
	item := map[string]any{"minLength": 1, "maxLength": kafkaMaxPattern}
	return map[string]map[string]any{
		"sasl_mechanism":   {"enum": append(slices.Clone(kafkaMechanisms), ""), "description": "kafka: the SASL mechanism of the login. PLAIN, SCRAM-SHA-256 and SCRAM-SHA-512 send username and password_file, OAUTHBEARER sends bearer_token_file, and AWS_MSK_IAM a token signed with the AWS credentials the AWS SDK finds, to an Amazon MSK listener of IAM's logins over TLS. Left out, PLAIN with a username, OAUTHBEARER with a bearer_token_file, and no login without either."},
		"region":           {"pattern": `^([a-z0-9][a-z0-9-]*)?$`, "description": "kafka: the region an AWS_MSK_IAM login signs for, such as eu-west-1; left out, the region of the target's MSK name, such as b-1.prod.abc123.c2.kafka.eu-west-1.amazonaws.com, else the AWS SDK's configuration's, such as AWS_REGION."},
		"include_topics":   pattern("regular expressions, one of which the whole name of a topic matches to be reported, at most 100; every topic when left out."),
		"include_topics[]": item,
		"exclude_topics":   pattern("regular expressions whose topics are left out, whole names matched, at most 100."),
		"exclude_topics[]": item,
		"include_groups":   pattern("regular expressions, one of which the whole name of a consumer group matches to be reported, at most 100; every group when left out."),
		"include_groups[]": item,
		"exclude_groups":   pattern("regular expressions whose consumer groups are left out, whole names matched, at most 100."),
		"exclude_groups[]": item,
		"internal_topics":  {"description": "kafka: report Kafka's own topics too, such as __consumer_offsets; false when left out."},
		"log_dirs":         {"description": "kafka: ask every broker the disk its log directories and its replicas take (DescribeLogDirs), for each broker's log_dirs and disk_bytes, each topic's disk_bytes and each partition's size_bytes. Needs the DESCRIBE permission on the cluster. false when left out."},
		"topic_configs":    {"maxItems": kafkaMaxConfigs, "uniqueItems": true, "description": "kafka: the settings of each chosen topic to report in its configs, such as retention.ms, retention.bytes and cleanup.policy, at most 100 (DescribeConfigs); none when left out. Needs the DESCRIBE_CONFIGS permission on the topics."},
		"topic_configs[]":  {"pattern": `^[a-z0-9][a-z0-9._-]{0,99}$`},
		"lag_timestamps":   {"description": "kafka: read a lagging group's lag_seconds from the message at its committed offset, when its record batch was written, asking each leader for the batch's header (Fetch), in place of the estimate from the scrapes' offsets; a partition whose message cannot be read keeps the estimate. Needs the READ permission on the topics. false when left out."},
		"max_groups":       {"minimum": 0, "maximum": kafkaMostGroups, "description": "kafka: the most consumer groups a scrape reports, of a shard its own; one of more fails, so that a cluster that grows does not make series without end unseen. 1000 when left out or 0, at most 100000."},
		"max_partitions":   {"minimum": 0, "maximum": kafkaMostPartitions, "description": "kafka: the most partitions the topics a scrape reports have together, of a shard its own topics'; one of more fails. 10000 when left out or 0, at most 1000000."},
		"metadata_ttl":     {"description": "kafka: let the shards of a cluster that one exporter reads share its metadata, kept for so long, such as 5m, instead of each shard reading all of it at every scrape. A topic made since shows up to this late; what is reported of the others is as new as without it. Off when left out or 0, and for a target that is no shard."},
		"offset_commits":   {"description": "kafka: read the consumer groups' offset commits in __consumer_offsets, Kafka's own topic, each scrape what it gained since the scrape before (Fetch), and count them by group and topic in offset_commits, from the first scrape of the cluster on. Needs the READ permission on the topic. false when left out."},
	}
}

// kafkaMSKHost is a broker's name in Amazon MSK, provisioned or
// serverless, which says its region.
var kafkaMSKHost = regexp.MustCompile(`\.kafka(?:-serverless)?\.([a-z0-9-]+)\.amazonaws\.(?:com|com\.cn|eu)\.?$`)

// kafkaRegionName is an AWS region's name.
var kafkaRegionName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// kafkaAWSRegion is the region an AWS_MSK_IAM login to host signs for:
// request.region, else host's, else "" for the AWS SDK's
// configuration's.
func kafkaAWSRegion(c *model.Collector, host string) string {
	if region := kafkaRequest(c).AWSRegion; region != "" {
		return region
	}
	if m := kafkaMSKHost.FindStringSubmatch(strings.ToLower(host)); m != nil {
		return m[1]
	}
	return ""
}

// kafkaTooLarge is the failure of a scrape whose answers pass limit.
func kafkaTooLarge(limit int64) error {
	return model.MarkError(model.Errorf("the brokers' answers come to more than the response limit of %d bytes; raise limits.max_response_bytes, or narrow request.include_topics and request.include_groups", model.Size(limit)), model.ErrLimitExceeded)
}

// The document a kafka scrape hands the transforms.
type (
	kafkaDocument struct {
		// Address is the address the first connection was made to, and TLS
		// whether the connections speak TLS.
		Address   string  `json:"address"`
		TLS       bool    `json:"tls"`
		ClusterID *string `json:"cluster_id"`
		// VersionAtLeast is the newest Kafka release the first broker
		// asked speaks every request of, at its version, as far as the
		// release raised them (kafkaversion.go).
		VersionAtLeast string `json:"kafka_version_at_least"`
		// Shard is the part of the cluster the target names, null for the
		// whole (kafkashards.go).
		Shard      *kafkaShardDoc   `json:"shard"`
		Controller int32            `json:"controller"`
		Brokers    []kafkaBrokerDoc `json:"brokers"`
		Topics     []kafkaTopicDoc  `json:"topics"`
		Groups     []kafkaGroupDoc  `json:"groups"`
		// OffsetCommits are the commits counted of each chosen group and
		// topic with request.offset_commits, null without it
		// (kafkacommits.go).
		OffsetCommits []kafkaCommitDoc `json:"offset_commits"`
		// Errors are what went wrong after the metadata was read, each a
		// sentence naming the broker, the topic or the group.
		Errors          []string `json:"errors"`
		DurationSeconds float64  `json:"duration_seconds"`
	}
	kafkaBrokerDoc struct {
		ID         int32   `json:"id"`
		Host       string  `json:"host"`
		Port       int32   `json:"port"`
		Rack       *string `json:"rack"`
		Controller bool    `json:"controller"`
		// LeaderOf and Replicas count the partitions of every topic,
		// chosen or not, that it leads and that it holds a replica of.
		LeaderOf int `json:"leader_of"`
		Replicas int `json:"replicas"`
		// LogDirs are its log directories and DiskBytes the bytes they hold,
		// null without request.log_dirs or when the broker did not answer.
		LogDirs   []kafkaLogDirDoc `json:"log_dirs"`
		DiskBytes *int64           `json:"disk_bytes"`
	}
	kafkaLogDirDoc struct {
		Dir string `json:"dir"`
		// Bytes is what the directory's replicas take, null when the broker
		// gave the directory an error, such as KAFKA_STORAGE_ERROR for a
		// disk that failed.
		Bytes *int64 `json:"bytes"`
		Error string `json:"error"`
	}
	kafkaTopicDoc struct {
		Name              string `json:"name"`
		Internal          bool   `json:"internal"`
		Error             string `json:"error"`
		PartitionCount    int    `json:"partition_count"`
		ReplicationFactor int    `json:"replication_factor"`
		Offline           int    `json:"offline"`
		UnderReplicated   int    `json:"under_replicated"`
		// NotPreferredLeader counts the partitions led by another broker
		// than the first of their replicas.
		NotPreferredLeader int `json:"not_preferred_leader"`
		// Messages is newest minus oldest over the partitions, null when an
		// offset of one is missing.
		Messages *int64 `json:"messages"`
		// DiskBytes is what every replica of the topic takes on the brokers'
		// disks, null without request.log_dirs, or when a broker holding one
		// did not answer or has it on a disk that failed. Configs are the settings request.topic_configs
		// names, by name, each null when the broker does not show it, as it
		// shows no password, and the whole null without the key.
		DiskBytes  *int64              `json:"disk_bytes"`
		Configs    map[string]*string  `json:"configs"`
		Partitions []kafkaPartitionDoc `json:"partitions"`
	}
	kafkaPartitionDoc struct {
		Partition       int32   `json:"partition"`
		Leader          int32   `json:"leader"`
		Replicas        []int32 `json:"replicas"`
		ISR             []int32 `json:"isr"`
		OfflineReplicas []int32 `json:"offline_replicas"`
		PreferredLeader bool    `json:"preferred_leader"`
		UnderReplicated bool    `json:"under_replicated"`
		Offline         bool    `json:"offline"`
		Newest          *int64  `json:"newest"`
		Oldest          *int64  `json:"oldest"`
		// SizeBytes is what the leader's replica takes on its disk, null
		// without request.log_dirs.
		SizeBytes *int64 `json:"size_bytes"`
		Error     string `json:"error"`
	}
	kafkaGroupDoc struct {
		Group        string `json:"group"`
		ProtocolType string `json:"protocol_type"`
		// GroupProtocol is the rebalance protocol the group runs: classic,
		// described by DescribeGroups, or consumer, Kafka 4's (KIP-848),
		// described by ConsumerGroupDescribe; "" when neither described it,
		// as neither does a share or a streams group.
		GroupProtocol string  `json:"group_protocol"`
		State         *string `json:"state"`
		Members       *int    `json:"members"`
		Coordinator   int32   `json:"coordinator"`
		Error         string  `json:"error"`
		// Assignments are the chosen topics the group's members are given
		// partitions of, by topic: how many members, and how many partitions
		// in all. Null when the group was not described, or is not of
		// consumers, whose assignment is the consumer protocol's.
		Assignments []kafkaAssignmentDoc `json:"assignments"`
		// Topics are the chosen topics the group has committed offsets of.
		Topics []kafkaGroupTopicDoc `json:"topics"`
	}
	kafkaAssignmentDoc struct {
		Topic      string `json:"topic"`
		Members    int    `json:"members"`
		Partitions int    `json:"partitions"`
	}
	kafkaGroupTopicDoc struct {
		Group string `json:"group"`
		Topic string `json:"topic"`
		// CommittedSum adds the committed offsets up, and Lag the lag of
		// the partitions the group committed an offset of, null when there
		// are none or the newest offset of one is missing. LagSeconds is the
		// longest of the partitions', null then too and while one that lags
		// has none (kafkalag.go).
		CommittedSum int64  `json:"committed_sum"`
		Lag          *int64 `json:"lag"`
		// Ahead adds the partitions' up, null when Lag is.
		Ahead      *int64                   `json:"ahead"`
		LagSeconds *float64                 `json:"lag_seconds"`
		Partitions []kafkaGroupPartitionDoc `json:"partitions"`
	}
	kafkaGroupPartitionDoc struct {
		Partition int32 `json:"partition"`
		// Committed is -1, and Lag null, for a partition the group has
		// committed no offset of. LagSeconds is how long ago the first
		// message the group has not read was written, as the scrapes of the
		// partition say, null until they can (kafkalag.go).
		Committed int64  `json:"committed"`
		Lag       *int64 `json:"lag"`
		// Ahead is how far the committed offset is past the newest, 0 for one
		// that is not, null when Lag is. The newest is read after the
		// committed, so one that is past it was committed to a log that has
		// since lost messages, or to a topic deleted and made again.
		Ahead      *int64   `json:"ahead"`
		LagSeconds *float64 `json:"lag_seconds"`
		Error      string   `json:"error"`
	}
)

// Fetch performs one request of a kafka collector.
func (kafkaRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, part, err := kafkaParse(c, target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, kafkaTimeout)
	defer cancel()
	if ctx, err = fetch.NetGuard(ctx, c, "kafka", address.HostPort); err != nil {
		return nil, err
	}
	login := kafkaLogin{mechanism: kafkaMechanism(c), username: c.Request.Username}
	if login.password, err = fetch.NetPassword(c); err != nil {
		return nil, err
	}
	if login.token, err = fetch.NetToken(c); err != nil {
		return nil, err
	}
	if login.mechanism == kafkaAWSMSKIAM && address.Scheme != "tls" {
		return nil, errors.New("an AWS_MSK_IAM login sends a signed token, which MSK takes over TLS only: write the target tls://host:9098, or set request.tls")
	}
	k := &kafkaCluster{ctx: ctx, c: c, target: part.Of(address.URL()), part: part, bootAddress: address, login: login, limit: fetch.ResponseLimit(c), nodes: map[int32]*kafkaNode{}, began: kafkaViewsNow.Get()()}
	k.credentials = sync.OnceValues(k.readCredentials)
	k.kept = fetch.KeptLogin(c, login.password, login.token)
	k.budget.left.Store(k.limit)
	if !c.Request.KeepConnection {
		if _, err := k.credentials(); err != nil {
			return nil, err
		}
	}
	defer k.close()
	at := fetch.TraceRequestAt(ctx, kafkaMethod, k.target, nil, "", false)
	doc, err := k.scrape()
	if err != nil {
		at.Outcome("error: "+err.Error(), true)
		return nil, err
	}
	at.Outcome(fmt.Sprintf("%d brokers, %d topics, %d groups", len(doc.Brokers), len(doc.Topics), len(doc.Groups)), false)
	doc.DurationSeconds = time.Since(start).Seconds()
	return fetch.AnswerJSON(doc, target, c, start)
}

// kafkaCluster is a scrape's view of a cluster: its login, its byte
// budget and a connection to each broker it has asked.
type kafkaCluster struct {
	ctx context.Context
	c   *model.Collector
	// target is the target's url label, which with the collector and the
	// cluster's ID names the history of its offsets (kafkalag.go).
	target string
	// part is the part of the cluster the scrape reports, brokers every
	// broker, and others the chosen topics that are another shard's, whose
	// newest offsets the lag of the shard's groups needs (kafkashards.go).
	part        fetch.Shard
	brokers     []int32
	others      []kafkaTopicDoc
	bootAddress fetch.NetAddress
	login       kafkaLogin
	// kept is the login as a kept connection is compared with, and
	// credentials what one that is made needs besides: a scrape that finds
	// every connection it uses reads no certificate and signs no token.
	kept        string
	credentials func() (kafkaCredentials, error)
	limit       int64
	budget      kafkaBudget
	// view is the cluster as the scrape, begun at began, or with
	// request.metadata_ttl another, read it, and old says it was read before
	// the scrape began (kafkaview.go).
	view  *kafkaView
	old   bool
	began time.Time

	mu    sync.Mutex
	nodes map[int32]*kafkaNode
	boot  *kafkaConn
	// bootShared says a node uses boot, and conns are the connections of the
	// scrape, which close gives back. waiting is how many of its goroutines
	// wait for one (waits).
	bootShared bool
	conns      []*kafkaConn
	waiting    int
	// offsetsTopic are the partitions of __consumer_offsets, chosen or not,
	// whose commits request.offset_commits reads (kafkacommits.go), and
	// without a leader of which the groups kept there are listed by nobody.
	offsetsTopic []kafkaPartitionDoc
}

// kafkaCredentials is what a connection is made with that changes from one
// to the next: the TLS settings, nil in plaintext, and the token of an
// AWS_MSK_IAM login.
type kafkaCredentials struct {
	tls   *tls.Config
	token string
}

func (k *kafkaCluster) readCredentials() (out kafkaCredentials, err error) {
	out.token = k.login.token
	if k.login.mechanism == kafkaAWSMSKIAM {
		if out.token, err = fetch.KafkaMSKToken(k.ctx, kafkaAWSRegion(k.c, k.bootAddress.Host), kafkaClientID); err != nil {
			return out, err
		}
	}
	if k.bootAddress.Scheme == "tls" {
		out.tls, err = fetch.BrokerTLSConfig(k.c)
	}
	return out, err
}

// kafkaOwn is what of a collector's own keys its connections are made with,
// those that say which requests a broker must speak among them (greet).
type kafkaOwn struct {
	mechanism, region       string
	logDirs, configs, fetch bool
}

// kafkaConns are the connections kept between scrapes, one to each broker
// for a scrape at a time.
var kafkaConns = fetch.NewKeptConns[*kafkaSession](fetch.RequestTypeKafka, func(c *model.Collector) any {
	own := kafkaRequest(c)
	return kafkaOwn{kafkaMechanism(c), own.AWSRegion, own.LogDirs, len(own.TopicConfigs) > 0, own.OffsetCommits || own.LagTimestamps}
})

// kafkaNode is a broker of the cluster and its connection, made the first
// time it is asked for. bad says why its address cannot be connected to.
type kafkaNode struct {
	address fetch.NetAddress
	bad     error
	once    sync.Once
	conn    *kafkaConn
	err     error
}

// kafkaSession is a connection to a broker, logged in.
type kafkaSession struct {
	*fetch.NetConn
	broker      string
	correlation int32
	// greeted says the broker has answered ApiVersions, before which an
	// answer larger than kafkaMaxGreeting is no Kafka broker's, and spoken
	// are the versions it said of each API, by key.
	greeted bool
	spoken  map[int16][2]int16
	// expires is when the broker ends the session of the login, zero for
	// never.
	expires time.Time
}

// kafkaConn is a scrape's way to a broker. The session it has is replaced
// when it turns out to be gone, and given back between two requests when the
// scrape waits for a connection to another broker (kafkaCluster.waits).
type kafkaConn struct {
	*kafkaSession
	ctx    context.Context
	budget *kafkaBudget
	limit  int64
	// failure is why the session is not kept: a request on it failed, or
	// has not ended.
	failure error

	// cluster is the scrape's, nil for a session being made. address and key
	// are the broker's. held is the session as it was taken, nil while it is
	// given back, and busy says a request is on it; the cluster's mu guards
	// both, and failure while busy is not set.
	cluster *kafkaCluster
	address fetch.NetAddress
	// hurried says the broker is another than the target, so that a request
	// may take half of the time the scrape has left, and silent is the failure
	// of one that did not answer in it, which every later one fails with.
	hurried bool
	silent  error
	key     fetch.KeptKey
	held    *fetch.Held[*kafkaSession]
	busy    bool
}

// speaks says whether c's broker speaks api at the version it is sent at.
func (c *kafkaConn) speaks(api kafkaAPI) bool {
	versions, ok := c.spoken[api.key]
	return ok && versions[0] <= api.version && api.version <= versions[1]
}

// kafkaMaxGreeting bounds the answer to ApiVersions, a few hundred bytes
// from a broker: what is no Kafka broker, such as a web server, sends a
// first answer whose first bytes read as a size far larger.
const kafkaMaxGreeting = 64 << 10

// fail is the failure of a read or a write of api's request, which had wait
// to be answered in, 0 for the scrape's whole time.
func (c *kafkaConn) fail(api kafkaAPI, doing string, wait time.Duration, err error) error {
	if wait > 0 && errors.Is(err, os.ErrDeadlineExceeded) && c.ctx.Err() == nil && !fetch.RanOut(c.ctx, context.DeadlineExceeded) {
		c.silent = fmt.Errorf("%s did not answer %s within %s, half of the time the scrape had left", c.broker, api.name, wait.Round(time.Millisecond))
		return c.silent
	}
	if fetch.PeerClosed(err) || errors.Is(err, syscall.ECONNRESET) {
		return fmt.Errorf("%s closed the connection while %s %s", c.broker, doing, api.name)
	}
	return fetch.NetFailure(c.ctx, fmt.Errorf("%s %s to %s: %w", doing, api.name, c.broker, err))
}

// close gives back every connection of the scrape, which ends those that
// are not kept.
func (k *kafkaCluster) close() {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, conn := range k.conns {
		conn.giveBackLocked()
	}
}

// waits gives back the connections no request is on, and each other one once
// its request ends, for as long as the scrape waits for a connection. So a
// scrape that waits at max_per_target holds none that another waits for,
// but one whose request will end.
func (k *kafkaCluster) waits() func() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.waiting++
	for _, conn := range k.conns {
		if !conn.busy {
			conn.giveBackLocked()
		}
	}
	return func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.waiting--
	}
}

// holds says the scrape has a connection to another broker.
func (k *kafkaCluster) holds() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.conns, func(conn *kafkaConn) bool { return conn.held != nil })
}

// dial gives the scrape a connection to a broker: one kept since an earlier
// scrape, or a new one.
func (k *kafkaCluster) dial(address fetch.NetAddress) (*kafkaConn, error) {
	// A broker is one, named as the target or as the metadata names it.
	conn := &kafkaConn{ctx: k.ctx, budget: &k.budget, limit: k.limit, cluster: k, address: address, hurried: k.hurries(address),
		key: kafkaConns.Key(k.c, fetch.NetAddress{Scheme: k.bootAddress.Scheme, Host: address.Host, HostPort: address.HostPort})}
	if err := conn.take(false); err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.conns = append(k.conns, conn)
	k.mu.Unlock()
	conn.end()
	return conn, nil
}

// take gives conn a session, a fresh one or any, for a request.
func (c *kafkaConn) take(fresh bool) error {
	k := c.cluster
	held, err := kafkaConns.Take(k.ctx, c.key, k.kept, fetch.KeptTake{Fresh: fresh, Waits: k.waits}, func(context.Context) (*kafkaSession, *fetch.Kept, error) { return k.connect(c.address) })
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	c.kafkaSession, c.held, c.failure, c.busy = held.Conn, held, nil, true
	return nil
}

// begin has conn a session for a request, taking one again when it was given
// back, and end ends the request.
func (c *kafkaConn) begin() error {
	if c.cluster == nil {
		return nil
	}
	c.cluster.mu.Lock()
	c.busy = c.held != nil
	has := c.busy
	c.cluster.mu.Unlock()
	if has {
		return nil
	}
	return c.take(false)
}

func (c *kafkaConn) end() {
	if c.cluster == nil {
		return
	}
	c.cluster.mu.Lock()
	defer c.cluster.mu.Unlock()
	c.busy = false
	if c.cluster.waiting > 0 {
		c.giveBackLocked()
	}
}

// renew replaces conn's session, on which a request failed so, with a new
// one. The old one is ended first, since it counts at max_per_target.
func (c *kafkaConn) renew(failure error) error {
	c.cluster.mu.Lock()
	c.failure = failure
	c.giveBackLocked()
	c.cluster.mu.Unlock()
	return c.take(true)
}

// giveBackLocked gives conn's session back, if it has one.
func (c *kafkaConn) giveBackLocked() {
	if c.held != nil {
		c.held.Put(c.ctx, c.failure)
		c.held, c.busy = nil, false
	}
}

// hurries says whether the broker at address may take only half of the time
// the scrape has left, to connect to and for each request: one whose host is
// gone, or whose process hangs, answers nothing at all, and the scrape reports
// the others. The target is waited for, as nothing is known without it.
func (k *kafkaCluster) hurries(address fetch.NetAddress) bool {
	return address.HostPort != k.bootAddress.HostPort
}

// connect connects to a broker through the target policy, which judges its
// name as it judges the target's, asks which versions it speaks, and logs
// in.
func (k *kafkaCluster) connect(address fetch.NetAddress) (*kafkaSession, *fetch.Kept, error) {
	ctx := k.ctx
	if k.holds() {
		ctx = fetch.HoldingSocket(ctx)
	}
	if guard, ok := ctx.Value(fetch.PolicyGuardKey{}).(*fetch.PolicyGuard); ok {
		if err := guard.Check(ctx, &url.URL{Scheme: "kafka", Host: address.HostPort}); err != nil {
			return nil, nil, err
		}
	}
	credentials, err := k.credentials()
	if err != nil {
		return nil, nil, err
	}
	dialing, cancel := ctx, context.CancelFunc(func() {})
	if deadline, ok := ctx.Deadline(); ok && k.hurries(address) {
		dialing, cancel = context.WithTimeout(ctx, time.Until(deadline)/2)
	}
	defer cancel()
	plain, err := fetch.NetDial(dialing, address, credentials.tls)
	if err != nil {
		return nil, nil, err
	}
	// The connection is the scrape's from here on, not the dialing's.
	if !plain.Stop() {
		plain.End()
		return nil, nil, fmt.Errorf("connecting to %s: %w", address.HostPort, context.DeadlineExceeded)
	}
	plain.Stop = fetch.BindDeadline(ctx, plain.Conn)
	fetch.CountType(k.ctx, "broker_connects_total", "", 1)
	conn := &kafkaConn{kafkaSession: &kafkaSession{NetConn: plain, broker: address.HostPort}, ctx: k.ctx, budget: &k.budget, limit: k.limit, hurried: k.hurries(address)}
	if err := k.greet(conn, credentials.token); err != nil {
		conn.End()
		return nil, nil, err
	}
	return conn.kafkaSession, &fetch.Kept{Net: plain, Expires: conn.expires}, nil
}

// greet asks conn's broker which versions of each API it speaks, refuses
// one that does not speak those a scrape sends, and logs in.
func (k *kafkaCluster) greet(conn *kafkaConn, token string) error {
	r, err := conn.roundTrip(kafkaAPIVersions, kafkaAPIVersions.version, nil)
	if err != nil {
		if strings.Contains(err.Error(), "closed the connection") {
			return fmt.Errorf("%w; a listener that speaks TLS closes a plaintext connection so, and a target of one is written tls://host:port", err)
		}
		return err
	}
	conn.greeted = true
	// An error answers in version 0's layout, which begins as version 2's.
	code := r.int16()
	spoken := map[int16][2]int16{}
	for n := r.array(6); n > 0; n-- {
		key, low, high := r.int16(), r.int16(), r.int16()
		spoken[key] = [2]int16{low, high}
	}
	if r.err != nil {
		if code == 0 {
			return fmt.Errorf("%s answered ApiVersions with what does not decode, and may not be a Kafka broker: %w", conn.broker, r.err)
		}
	}
	if code != 0 {
		return fmt.Errorf("%s refused ApiVersions v%d (%s): it is older than Kafka 2.1, which the kafka type needs", conn.broker, kafkaAPIVersions.version, kafkaError(code))
	}
	conn.spoken = spoken
	needed := slices.Clone(kafkaAPIs)
	own := kafkaRequest(k.c)
	if own.LogDirs {
		needed = append(needed, kafkaDescribeLogDirs)
	}
	if len(own.TopicConfigs) > 0 {
		needed = append(needed, kafkaDescribeConfigs)
	}
	if own.OffsetCommits || own.LagTimestamps {
		needed = append(needed, kafkaFetch)
	}
	if k.login.mechanism != "" {
		needed = append(needed, kafkaSaslHandshake, kafkaSaslAuthenticate)
	}
	for _, api := range needed {
		versions, ok := spoken[api.key]
		switch {
		case !ok:
			return fmt.Errorf("%s does not speak %s, which the kafka type needs; it needs Kafka 2.1 or later", conn.broker, api.name)
		case api.version < versions[0] || api.version > versions[1]:
			return fmt.Errorf("%s speaks %s v%d to v%d, not v%d, which the kafka type sends; it needs Kafka 2.1 or later", conn.broker, api.name, versions[0], versions[1], api.version)
		}
	}
	if k.login.mechanism == "" {
		return nil
	}
	authenticate := int16(0)
	if spoken[kafkaSaslAuthenticate.key][1] >= 1 {
		authenticate = 1
	}
	login := k.login
	login.token = token
	return conn.login(login, authenticate)
}

// node is the connection to broker id, made now if it was not.
func (k *kafkaCluster) node(id int32) (*kafkaConn, error) {
	k.mu.Lock()
	n := k.nodes[id]
	k.mu.Unlock()
	switch {
	case n == nil:
		return nil, fmt.Errorf("broker %d is not among the brokers the metadata lists", id)
	case n.bad != nil:
		return nil, n.bad
	}
	n.once.Do(func() {
		if n.conn = k.shareBoot(n.address); n.conn == nil {
			n.conn, n.err = k.dial(n.address)
		}
	})
	return n.conn, n.err
}

// shareBoot is the connection to the target when it is the one to address
// too and connections are kept, so that one is kept to the broker rather than
// two. The scrape uses it for the target only while it asks no broker as one
// of the cluster's. It is nil for another address, and for all but the first
// of brokers that say they have the same.
func (k *kafkaCluster) shareBoot(address fetch.NetAddress) *kafkaConn {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.c.Request.KeepConnection || k.bootShared || address.HostPort != k.bootAddress.HostPort {
		return nil
	}
	k.bootShared = true
	return k.boot
}

// learn records where broker id is. An address that cannot be connected
// to is the broker's failure, met when it is asked for (node), so that one
// broker's does not fail the scrape.
func (k *kafkaCluster) learn(id int32, host string, port int32) {
	k.mu.Lock()
	defer k.mu.Unlock()
	written := net.JoinHostPort(host, strconv.Itoa(int(port)))
	canonical, err := fetch.CanonicalHost(host)
	switch {
	case err != nil:
		k.nodes[id] = &kafkaNode{bad: fmt.Errorf("broker %d's address %s: %w", id, fetch.BrokerSaid(written), err)}
	case host == "" || port < 1 || port > 65535:
		k.nodes[id] = &kafkaNode{bad: fmt.Errorf("broker %d has the address %s, which no connection can use", id, fetch.BrokerSaid(written))}
	default:
		address := fetch.NetAddress{Host: canonical, HostPort: net.JoinHostPort(canonical, strconv.Itoa(int(port)))}
		// One learned again is the same, with its connection or why it has
		// none.
		if n := k.nodes[id]; n == nil || n.address != address {
			k.nodes[id] = &kafkaNode{address: address}
		}
	}
}

// learnAll records where the brokers of meta are, which are the cluster's.
func (k *kafkaCluster) learnAll(meta *kafkaMeta) {
	k.brokers = k.brokers[:0:0]
	for _, b := range meta.brokers {
		k.learn(b.ID, b.Host, b.Port)
		k.brokers = append(k.brokers, b.ID)
	}
}

// each runs work on the connection of each broker of ids at once, and
// returns the failures by broker. A broker it cannot connect to fails too.
func (k *kafkaCluster) each(ids []int32, work func(id int32, conn *kafkaConn) error) map[int32]error {
	var (
		wg     sync.WaitGroup
		panics fetch.GoroutinePanics
		mu     sync.Mutex
		failed = map[int32]error{}
	)
	for _, id := range ids {
		wg.Go(func() {
			defer panics.Keep()
			conn, err := k.node(id)
			if err == nil {
				err = work(id, conn)
			}
			if err != nil {
				mu.Lock()
				failed[id] = err
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	panics.Raise()
	return failed
}

// kafkaChosen says whether name is reported: the include pattern matches
// it, or there is none, and the exclude pattern does not.
func kafkaChosen(name string, include, exclude *regexp.Regexp) bool {
	return (include == nil || include.MatchString(name)) && (exclude == nil || !exclude.MatchString(name))
}

// kafkaPartitionKey names a partition.
type kafkaPartitionKey struct {
	topic     string
	partition int32
}

// scrape asks the cluster what a scrape reports.
func (k *kafkaCluster) scrape() (*kafkaDocument, error) {
	boot, err := k.dial(k.bootAddress)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.boot = boot
	k.mu.Unlock()
	doc := &kafkaDocument{Address: boot.RemoteAddr().String(), TLS: k.bootAddress.Scheme == "tls", VersionAtLeast: kafkaVersionAtLeast(boot.spoken), Brokers: []kafkaBrokerDoc{}, Topics: []kafkaTopicDoc{}, Groups: []kafkaGroupDoc{}, Errors: []string{}}
	if err := k.look(); err != nil {
		return nil, err
	}
	failed := func(err error) bool {
		if k.ends(err) {
			return true
		}
		doc.Errors = append(doc.Errors, err.Error())
		return false
	}
	if err := k.topics(doc); err != nil {
		return nil, err
	}
	if err := k.groups(doc, failed); err != nil {
		return nil, err
	}
	if err := k.offsets(doc, failed); err != nil {
		return nil, err
	}
	if err := k.logDirs(doc, failed); err != nil {
		return nil, err
	}
	if err := k.configs(boot, doc, failed); err != nil {
		return nil, err
	}
	if err := k.commits(doc, failed); err != nil {
		return nil, err
	}
	if err := k.ctx.Err(); err != nil {
		return nil, err
	}
	k.trimToShard(doc)
	slices.Sort(doc.Errors)
	return doc, nil
}

// topics writes the cluster's brokers and the chosen topics that are the
// scrape's into doc, and keeps the chosen topics of other shards.
func (k *kafkaCluster) topics(doc *kafkaDocument) error {
	choice := k.topicChoice()
	meta, err := k.metadata(choice)
	if err != nil {
		return err
	}
	k.learnAll(meta)
	k.offsetsTopic = meta.offsets()
	doc.ClusterID, doc.Controller, doc.Brokers = meta.clusterID, meta.controller, append([]kafkaBrokerDoc{}, meta.brokers...)
	doc.Topics, k.others = []kafkaTopicDoc{}, nil
	partitions := 0
	for i := range meta.topics {
		t := meta.topics[i]
		switch {
		case !choice.has(&t):
		case !k.part.Has(t.Name):
			k.others = append(k.others, t)
		default:
			partitions += t.PartitionCount
			// The scrape writes into them, and the view is others' too.
			t.Partitions = slices.Clone(t.Partitions)
			doc.Topics = append(doc.Topics, t)
		}
	}
	if most := cmp.Or(kafkaRequest(k.c).MaxPartitions, kafkaMaxPartitions); partitions > most {
		return fmt.Errorf("the chosen topics%s have %d partitions, more than the %d a scrape reports; raise request.max_partitions, %s, or narrow request.include_topics or set request.exclude_topics", k.ofShard(), partitions, most, k.moreShards())
	}
	if k.part.Count > 0 {
		doc.Shard = &kafkaShardDoc{Number: k.part.Index + 1, Of: k.part.Count}
	}
	return nil
}

// groups lists the consumer groups on every broker, finds each chosen
// one's coordinator, and asks it the group's state, members and committed
// offsets, into doc.
func (k *kafkaCluster) groups(doc *kafkaDocument, failed func(error) bool) error {
	own := kafkaRequest(k.c)
	include, exclude := kafkaChoice(own.IncludeGroups, own.ExcludeGroups)
	// A broker lists the groups it coordinates, so the broker that lists
	// a group is the one to ask about it.
	type listing struct {
		protocol    string
		coordinator int32
	}
	var mu sync.Mutex
	listed := map[string]listing{}
	for id, err := range k.each(k.brokers, func(id int32, conn *kafkaConn) error {
		r, err := conn.roundTrip(kafkaListGroups, kafkaListGroups.version, nil)
		if err != nil {
			return err
		}
		r.int32() // throttle_time_ms
		code := r.int16()
		found := map[string]string{}
		for n := r.array(4); n > 0; n-- {
			group := r.string()
			found[group] = r.string()
		}
		if err := conn.decoded(kafkaListGroups, r); err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("%s refused ListGroups: %s", conn.broker, kafkaError(code))
		}
		mu.Lock()
		for group, protocol := range found {
			listed[group] = listing{protocol, id}
		}
		mu.Unlock()
		return nil
	}) {
		if failed(fmt.Errorf("listing the groups of broker %d: %w", id, err)) {
			return err
		}
	}
	// The groups kept in a partition without a leader have no coordinator,
	// so no broker lists them, and nothing else would say they are missing.
	leaderless := 0
	for _, p := range k.offsetsTopic {
		if p.Offline {
			leaderless++
		}
	}
	if leaderless > 0 && failed(fmt.Errorf("%d of the %d partitions of %s have no leader: the consumer groups kept in them are missing", leaderless, len(k.offsetsTopic), kafkaOffsetsTopic)) {
		return k.ctx.Err()
	}
	names := []string{}
	for group := range listed {
		if k.part.Has(group) && kafkaChosen(group, include, exclude) {
			names = append(names, group)
		}
	}
	slices.Sort(names)
	if most := cmp.Or(own.MaxGroups, kafkaMaxGroups); len(names) > most {
		return fmt.Errorf("%d consumer groups%s are chosen, more than the %d a scrape reports; raise request.max_groups, %s, or narrow request.include_groups or set request.exclude_groups", len(names), k.ofShard(), most, k.moreShards())
	}
	doc.Groups = make([]kafkaGroupDoc, len(names))
	byCoordinator := map[int32][]int{}
	for i, name := range names {
		g := &doc.Groups[i]
		l := listed[name]
		g.Group, g.ProtocolType, g.Coordinator, g.Topics = name, l.protocol, l.coordinator, []kafkaGroupTopicDoc{}
		byCoordinator[l.coordinator] = append(byCoordinator[l.coordinator], i)
	}
	chosen := map[string]bool{}
	for _, topics := range [][]kafkaTopicDoc{doc.Topics, k.others} {
		for _, t := range topics {
			chosen[t.Name] = true
		}
	}
	for id, err := range k.each(slices.Sorted(maps.Keys(byCoordinator)), func(id int32, conn *kafkaConn) error {
		for some := range slices.Chunk(byCoordinator[id], kafkaGroupsPerRequest) {
			if err := k.describe(conn, doc.Groups, some, chosen); err != nil {
				return err
			}
		}
		return nil
	}) {
		err = fmt.Errorf("asking broker %d about its groups: %w", id, err)
		if failed(err) {
			return err
		}
		for _, i := range byCoordinator[id] {
			if doc.Groups[i].Error == "" {
				doc.Groups[i].Error = err.Error()
			}
		}
	}
	// A group its coordinator refused to describe, or to give the offsets
	// of, is among the errors too.
	said := map[string]bool{}
	for _, e := range doc.Errors {
		said[e] = true
	}
	for _, g := range doc.Groups {
		if g.Error != "" && !said[g.Error] {
			said[g.Error] = true
			doc.Errors = append(doc.Errors, g.Error)
		}
	}
	return nil
}

// describe asks a coordinator the state and the members of the groups of
// doc at indexes, then their committed offsets of the chosen topics.
func (k *kafkaCluster) describe(conn *kafkaConn, groups []kafkaGroupDoc, indexes []int, chosen map[string]bool) error {
	w := kafkaWriter{}
	w.array(len(indexes))
	for _, i := range indexes {
		w.string(groups[i].Group)
	}
	r, err := conn.roundTrip(kafkaDescribeGroups, kafkaDescribeGroups.version, w.b)
	if err != nil {
		return err
	}
	r.int32() // throttle_time_ms
	at := map[string]int{}
	for _, i := range indexes {
		at[groups[i].Group] = i
	}
	var other []int
	for n := r.array(12); n > 0; n-- {
		code := r.int16()
		name, state := r.string(), r.string()
		r.string() // protocol_type, which ListGroups gave
		r.string() // protocol_data
		members := r.array(14)
		assigned := kafkaAssigned{}
		for range members {
			r.string() // member_id
			r.string() // client_id
			r.string() // client_host
			r.bytes()  // member_metadata
			assigned.classic(r.bytes())
		}
		i, ok := at[name]
		if !ok || r.err != nil {
			continue
		}
		// Kafka 4 answers DescribeGroups below v6 of a group of the consumer
		// protocol (KIP-848) as of one that is dead, and later versions with
		// GROUP_ID_NOT_FOUND: ConsumerGroupDescribe describes it.
		gone := code == 69 || (code == 0 && state == "Dead")
		if gone && kafkaOtherGroup(groups[i].ProtocolType) {
			continue
		}
		if gone {
			other = append(other, i)
		}
		if code != 0 {
			groups[i].Error = fmt.Sprintf("describing group %q: %s", name, kafkaError(code))
			continue
		}
		groups[i].GroupProtocol, groups[i].State, groups[i].Members = "classic", &state, &members
		if groups[i].ProtocolType == "consumer" {
			groups[i].Assignments = assigned.of(chosen)
		}
	}
	if err := conn.decoded(kafkaDescribeGroups, r); err != nil {
		return err
	}
	// A broker that does not speak ConsumerGroupDescribe has no group of
	// the consumer protocol.
	// Its failure is the failure of those groups alone, so that the others
	// keep their offsets and lag.
	if len(other) > 0 && conn.speaks(kafkaConsumerGroupDescribe) {
		if err := consumerGroups(conn, groups, other, chosen); err != nil {
			if k.ctx.Err() != nil || errors.Is(err, model.ErrLimitExceeded) {
				return err
			}
			for _, i := range other {
				groups[i].Error = fmt.Sprintf("describing group %q: %v", groups[i].Group, err)
			}
		}
	}
	return committed(conn, groups, indexes, chosen)
}

// kafkaOtherGroup says whether a group of the type ListGroups gives it is one
// that neither DescribeGroups nor ConsumerGroupDescribe describes: a share
// group (KIP-932), or a group of Kafka Streams' own protocol (KIP-1071).
// DescribeGroups answers for one as for a dead group, which it is not.
func kafkaOtherGroup(protocolType string) bool {
	return protocolType == "share" || protocolType == "streams"
}

// kafkaAsk is what a leader is asked the offsets of: the partitions the
// scrape reports, and those of the topics of other shards that its groups
// committed offsets of, of which the lag needs the newest alone.
type kafkaAsk struct{ own, others []kafkaPartitionKey }

// asks is what each leader is asked the offsets of.
func (k *kafkaCluster) asks(doc *kafkaDocument) map[int32]*kafkaAsk {
	byLeader := map[int32]*kafkaAsk{}
	of := func(leader int32) *kafkaAsk {
		if byLeader[leader] == nil {
			byLeader[leader] = &kafkaAsk{}
		}
		return byLeader[leader]
	}
	for _, t := range doc.Topics {
		for _, p := range t.Partitions {
			if !p.Offline {
				of(p.Leader).own = append(of(p.Leader).own, kafkaPartitionKey{t.Name, p.Partition})
			}
		}
	}
	if len(k.others) == 0 {
		return byLeader
	}
	committed := map[kafkaPartitionKey]bool{}
	for _, g := range doc.Groups {
		for _, t := range g.Topics {
			for _, p := range t.Partitions {
				if p.Committed >= 0 {
					committed[kafkaPartitionKey{t.Topic, p.Partition}] = true
				}
			}
		}
	}
	for _, t := range k.others {
		for _, p := range t.Partitions {
			if key := (kafkaPartitionKey{t.Name, p.Partition}); !p.Offline && committed[key] {
				of(p.Leader).others = append(of(p.Leader).others, key)
			}
		}
	}
	return byLeader
}

// endOffsets asks each leader what byLeader has for it: the newest and the
// oldest offset of a partition, or why it is not known. The oldest are read
// first: of a partition whose messages are deleted as they are read, as those
// of a Kafka Streams repartition topic are, the oldest offset read last could
// be past the newest. failures are those of
// the brokers that did not answer, but for one of the whole scrape, which is
// the error.
func (k *kafkaCluster) endOffsets(byLeader map[int32]*kafkaAsk) (newest, oldest map[kafkaPartitionKey]kafkaOffset, failures map[int32]error, _ error) {
	var mu sync.Mutex
	newest, oldest = map[kafkaPartitionKey]kafkaOffset{}, map[kafkaPartitionKey]kafkaOffset{}
	failures = k.each(slices.Sorted(maps.Keys(byLeader)), func(id int32, conn *kafkaConn) error {
		ask := byLeader[id]
		for _, at := range []struct {
			timestamp  int64
			partitions []kafkaPartitionKey
			into       map[kafkaPartitionKey]kafkaOffset
		}{{-2, ask.own, oldest}, {-1, slices.Concat(ask.own, ask.others), newest}} {
			if len(at.partitions) == 0 {
				continue
			}
			got, err := listOffsets(conn, at.partitions, at.timestamp)
			if err != nil {
				return err
			}
			mu.Lock()
			maps.Copy(at.into, got)
			mu.Unlock()
		}
		return nil
	})
	for id, err := range failures {
		err = fmt.Errorf("asking broker %d for its partitions' offsets: %w", id, err)
		if k.ends(err) {
			return nil, nil, nil, err
		}
		failures[id] = err
		for _, key := range slices.Concat(byLeader[id].own, byLeader[id].others) {
			newest[key] = kafkaOffset{err: err.Error()}
		}
	}
	return newest, oldest, failures, nil
}

// offsets asks each leader the newest and the oldest offsets of the chosen
// topics' partitions it leads, and works out the messages of each topic
// and the lag of each group.
func (k *kafkaCluster) offsets(doc *kafkaDocument, failed func(error) bool) error {
	asked := k.asks(doc)
	newest, oldest, failures, err := k.endOffsets(asked)
	if err != nil {
		return err
	}
	if k.old {
		if err := k.otherOffsets(doc, asked, newest, failures); err != nil {
			return err
		}
	}
	for _, err := range failures {
		if failed(err) {
			return err
		}
	}
	read := kafkaNow.Get()()
	latest := map[kafkaPartitionKey]int64{}
	unread := map[kafkaPartitionKey]bool{} // no newest offset
	for i := range doc.Topics {
		t := &doc.Topics[i]
		var messages int64
		whole := true
		for j := range t.Partitions {
			p := &t.Partitions[j]
			key := kafkaPartitionKey{t.Name, p.Partition}
			n, o := newest[key], oldest[key]
			switch {
			case p.Offline:
			case n.err != "" || o.err != "":
				// What the metadata said of the partition comes first.
				if p.Error == "" {
					p.Error = cmp.Or(n.err, o.err)
				}
			default:
				p.Newest, p.Oldest = &n.offset, &o.offset
				latest[key] = n.offset
			}
			if p.Newest == nil || p.Oldest == nil {
				whole, unread[key] = false, true
				continue
			}
			messages += *p.Newest - *p.Oldest
		}
		if whole && len(t.Partitions) > 0 {
			t.Messages = &messages
		}
	}
	for _, t := range k.others {
		for _, p := range t.Partitions {
			key := kafkaPartitionKey{t.Name, p.Partition}
			if n, asked := newest[key]; asked && n.err == "" {
				latest[key] = n.offset
			} else {
				unread[key] = true
			}
		}
	}
	// The history of the partitions a group lags on is wanted.
	wanted := kafkaLagging(doc.Groups, latest)
	history := kafkaRecord(k.clusterKey(doc), latest, read, wanted)
	written, err := k.lagTimes(doc, latest, wanted, failed)
	if err != nil {
		return err
	}
	for i := range doc.Groups {
		for j := range doc.Groups[i].Topics {
			t := &doc.Groups[i].Topics[j]
			// A topic's lag in seconds is its slowest partition's, unknown
			// while a partition that lags has none.
			unknown, unasked := false, false
			for m := range t.Partitions {
				p := &t.Partitions[m]
				key := kafkaPartitionKey{t.Topic, p.Partition}
				end, known := latest[key]
				if p.Committed < 0 {
					continue
				}
				t.CommittedSum += p.Committed
				if !known {
					unasked = unasked || unread[key]
					continue
				}
				lag, ahead := max(end-p.Committed, 0), max(p.Committed-end, 0)
				p.Lag, p.Ahead = &lag, &ahead
				if t.Lag == nil {
					t.Lag, t.Ahead = new(int64), new(int64)
				}
				*t.Lag += lag
				*t.Ahead += ahead
				switch at, ok := written[kafkaMessageAt{key, p.Committed}]; {
				case lag == 0:
					p.LagSeconds = new(float64)
				case ok:
					p.LagSeconds = kafkaLagSince(at, read)
				default:
					p.LagSeconds = kafkaLagSeconds(history[key], p.Committed, read)
				}
				switch {
				case p.LagSeconds == nil:
					unknown = true
				case t.LagSeconds == nil || *p.LagSeconds > *t.LagSeconds:
					t.LagSeconds = p.LagSeconds
				}
			}
			if unknown || unasked {
				t.LagSeconds = nil
			}
			// The lag of the other partitions would read as the group having
			// caught up on one whose leader is down.
			if unasked {
				t.Lag, t.Ahead = nil, nil
			}
		}
	}
	return nil
}

// kafkaLagging is the partitions a group lags on: its committed offset of
// one is before the newest.
func kafkaLagging(groups []kafkaGroupDoc, latest map[kafkaPartitionKey]int64) map[kafkaPartitionKey]bool {
	lagging := map[kafkaPartitionKey]bool{}
	for _, g := range groups {
		for _, t := range g.Topics {
			for _, p := range t.Partitions {
				key := kafkaPartitionKey{t.Topic, p.Partition}
				if end, known := latest[key]; known && p.Committed >= 0 && p.Committed < end {
					lagging[key] = true
				}
			}
		}
	}
	return lagging
}

// clusterKey is what the state kept of a cluster is kept by: the
// collector, the target and the cluster's ID.
func (k *kafkaCluster) clusterKey(doc *kafkaDocument) string {
	id := ""
	if doc.ClusterID != nil {
		id = *doc.ClusterID
	}
	return kafkaTargetKey(k.c.Name, k.target) + id
}

// lagTimes is, with request.lag_timestamps, when the message at each
// committed offset of wanted, the partitions a group lags on, was written
// (kafkalagtimes.go); nil without it.
func (k *kafkaCluster) lagTimes(doc *kafkaDocument, latest map[kafkaPartitionKey]int64, wanted map[kafkaPartitionKey]bool, failed func(error) bool) (map[kafkaMessageAt]int64, error) {
	if !kafkaRequest(k.c).LagTimestamps || len(wanted) == 0 {
		return nil, nil
	}
	leaders := map[kafkaPartitionKey]int32{}
	for _, topics := range [][]kafkaTopicDoc{doc.Topics, k.others} {
		for _, t := range topics {
			for _, p := range t.Partitions {
				leaders[kafkaPartitionKey{t.Name, p.Partition}] = p.Leader
			}
		}
	}
	var messages []kafkaMessageAt
	seen := map[kafkaMessageAt]bool{}
	for _, g := range doc.Groups {
		for _, t := range g.Topics {
			for _, p := range t.Partitions {
				m := kafkaMessageAt{kafkaPartitionKey{t.Topic, p.Partition}, p.Committed}
				if wanted[m.key] && p.Committed >= 0 && p.Committed < latest[m.key] && !seen[m] {
					seen[m] = true
					messages = append(messages, m)
				}
			}
		}
	}
	return k.messageTimes(messages, leaders, failed)
}

// kafkaOffset is a partition's offset as ListOffsets answered it, or its
// error.
type kafkaOffset struct {
	offset int64
	err    string
}

// listOffsets asks a leader the offsets of partitions at timestamp: -1 for
// the newest, -2 for the oldest.
func listOffsets(conn *kafkaConn, partitions []kafkaPartitionKey, timestamp int64) (map[kafkaPartitionKey]kafkaOffset, error) {
	byTopic := map[string][]int32{}
	for _, p := range partitions {
		byTopic[p.topic] = append(byTopic[p.topic], p.partition)
	}
	topics := slices.Sorted(maps.Keys(byTopic))
	w := kafkaWriter{}
	w.int32(-1) // replica_id: a client
	w.int8(0)   // isolation_level: read uncommitted, the high watermark
	w.array(len(topics))
	for _, topic := range topics {
		w.string(topic)
		w.array(len(byTopic[topic]))
		for _, p := range byTopic[topic] {
			w.int32(p)
			w.int32(-1) // current_leader_epoch: not checked
			w.int64(timestamp)
		}
	}
	r, err := conn.roundTrip(kafkaListOffsets, kafkaListOffsets.version, w.b)
	if err != nil {
		return nil, err
	}
	r.int32() // throttle_time_ms
	out := map[kafkaPartitionKey]kafkaOffset{}
	for n := r.array(6); n > 0; n-- {
		topic := r.string()
		for m := r.array(26); m > 0; m-- {
			key := kafkaPartitionKey{topic, r.int32()}
			code := r.int16()
			r.int64() // timestamp
			offset := r.int64()
			r.int32() // leader_epoch
			if code != 0 {
				out[key] = kafkaOffset{err: kafkaError(code)}
			} else {
				out[key] = kafkaOffset{offset: offset}
			}
		}
	}
	if err := conn.decoded(kafkaListOffsets, r); err != nil {
		return nil, err
	}
	for _, p := range partitions {
		if _, ok := out[p]; !ok {
			out[p] = kafkaOffset{err: "not in the leader's answer"}
		}
	}
	return out, nil
}
