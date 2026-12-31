package kafka

// Which Kafka release a broker is. Kafka says no such thing in its
// protocol, but each release raises the versions of some requests or adds
// requests, and a broker lists, in its answer to ApiVersions, the newest
// version of each request it speaks. So a broker speaks every request of a
// release at its version, from 2.1 on, as far as that release raised them.
// kafkaReleases names, for each release, requests a client sends that it
// raised or added, at the version it raised them to: the release's markers.
// The versions are those of franz-go's kversion tables (BSD 3-clause),
// which KMinion reads the version by, and, from 4.2 on, what the releases'
// own brokers list; requests between brokers, or of a
// controller, are left out, since a broker does not list them to a client
// in every mode. 3.4 raised none a client sends, and 4.1's share groups are
// a preview a cluster turns on; neither release has markers, and a broker
// of either reads as the release before it.

// kafkaMarker is a request a release added or raised, by key, at version.
type kafkaMarker struct {
	key, version int16
}

// kafkaRelease is a release and its markers.
type kafkaRelease struct {
	name    string
	markers []kafkaMarker
}

// The keys of the markers that are not among kafkaAPIs.
const (
	kafkaKeyProduce                 = 0
	kafkaKeyFetch                   = 1
	kafkaKeyOffsetCommit            = 8
	kafkaKeyFindCoordinator         = 10
	kafkaKeyJoinGroup               = 11
	kafkaKeyAddPartitionsToTxn      = 24
	kafkaKeyDescribeACLs            = 29
	kafkaKeyCreatePartitions        = 37
	kafkaKeyElectLeaders            = 43
	kafkaKeyIncrementalAlterConfigs = 44
	kafkaKeyOffsetDelete            = 47
	kafkaKeyDescribeClientQuotas    = 48
	kafkaKeyDescribeUserSCRAM       = 50
	kafkaKeyDescribeCluster         = 60
	kafkaKeyDescribeProducers       = 61
	kafkaKeyDescribeTransactions    = 65
	kafkaKeyDescribeTopicPartitions = 75
	kafkaKeyListOffsets             = 2
	kafkaKeyMetadata                = 3
	kafkaKeyOffsetFetch             = 9
	kafkaKeyDescribeGroups          = 15
	kafkaKeyListGroups              = 16
	kafkaKeyAPIVersions             = 18
	kafkaKeyDescribeLogDirs         = 35
)

// kafkaReleases are the releases from 2.2 on, oldest first, with markers.
var kafkaReleases = []kafkaRelease{
	{"2.2", []kafkaMarker{{kafkaKeyListOffsets, 5}, {kafkaKeyElectLeaders, 0}}},
	{"2.3", []kafkaMarker{{kafkaKeyFetch, 11}, {kafkaKeyMetadata, 8}, {kafkaKeyIncrementalAlterConfigs, 0}}},
	{"2.4", []kafkaMarker{{kafkaKeyMetadata, 9}, {kafkaKeyOffsetFetch, 6}, {kafkaKeyAPIVersions, 3}, {kafkaKeyOffsetDelete, 0}}},
	{"2.5", []kafkaMarker{{kafkaKeyOffsetFetch, 7}, {kafkaKeyCreatePartitions, 2}}},
	{"2.6", []kafkaMarker{{kafkaKeyListGroups, 4}, {kafkaKeyDescribeClientQuotas, 0}}},
	{"2.7", []kafkaMarker{{kafkaKeyFetch, 12}, {kafkaKeyDescribeUserSCRAM, 0}}},
	{"2.8", []kafkaMarker{{kafkaKeyMetadata, 11}, {kafkaKeyDescribeCluster, 0}, {kafkaKeyDescribeProducers, 0}}},
	{"3.0", []kafkaMarker{{kafkaKeyOffsetFetch, 8}, {kafkaKeyDescribeTransactions, 0}}},
	{"3.1", []kafkaMarker{{kafkaKeyFetch, 13}, {kafkaKeyMetadata, 12}}},
	{"3.2", []kafkaMarker{{kafkaKeyJoinGroup, 9}, {kafkaKeyDescribeLogDirs, 3}}},
	{"3.3", []kafkaMarker{{kafkaKeyDescribeACLs, 3}, {kafkaKeyDescribeLogDirs, 4}}},
	{"3.5", []kafkaMarker{{kafkaKeyFetch, 15}, {kafkaKeyListOffsets, 8}}},
	{"3.6", []kafkaMarker{{kafkaKeyAddPartitionsToTxn, 4}}},
	{"3.7", []kafkaMarker{{kafkaKeyProduce, 10}, {kafkaKeyFetch, 16}, {kafkaKeyOffsetCommit, 9}, {kafkaKeyOffsetFetch, 9}, {kafkaKeyDescribeCluster, 1}}},
	{"3.8", []kafkaMarker{{kafkaKeyProduce, 11}, {kafkaKeyFindCoordinator, 5}, {kafkaKeyListGroups, 5}}},
	{"3.9", []kafkaMarker{{kafkaKeyFetch, 17}, {kafkaKeyListOffsets, 9}, {kafkaKeyAPIVersions, 4}}},
	{"4.0", []kafkaMarker{{kafkaKeyProduce, 12}, {kafkaKeyListOffsets, 10}, {kafkaKeyMetadata, 13}, {kafkaKeyDescribeGroups, 6}, {kafkaKeyDescribeTopicPartitions, 0}}},
	{"4.2", []kafkaMarker{{kafkaKeyListOffsets, 11}, {kafkaKeyOffsetCommit, 10}, {kafkaKeyOffsetFetch, 10}}},
	{"4.3", []kafkaMarker{{kafkaKeyDescribeLogDirs, 5}}},
	{"4.4", []kafkaMarker{{kafkaKeyAPIVersions, 5}}},
}

// kafkaVersionAtLeast is the newest release whose markers, and every older
// release's, the versions a broker speaks, by key, reach: "2.1" for a
// broker the kafka type takes that reaches none.
func kafkaVersionAtLeast(spoken map[int16][2]int16) string {
	version := "2.1"
	for _, release := range kafkaReleases {
		for _, m := range release.markers {
			if versions, ok := spoken[m.key]; !ok || versions[1] < m.version {
				return version
			}
		}
		version = release.name
	}
	return version
}
