package kafka

import (
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// kafkaClusters keeps what is kept of each cluster from one scrape to the
// next, by collector, target and cluster ID: the newest offsets of the lag
// in seconds (kafkalag.go) and the offset commits counted
// (kafkacommits.go). A cluster not read for kafkaHistoryIdle is dropped,
// and past kafkaMaxHistories the least recently read are. used is when
// each was last read. Every method is called under the lock.
type kafkaClusters[T any] struct {
	sync.Mutex
	clusters map[string]T
	used     map[string]time.Time
}

func newKafkaClusters[T any]() *kafkaClusters[T] {
	return &kafkaClusters[T]{clusters: map[string]T{}, used: map[string]time.Time{}}
}

// of is what is kept of cluster, made by fresh when nothing is, and read at
// at; the clusters not read for kafkaHistoryIdle are dropped first.
func (s *kafkaClusters[T]) of(cluster string, at time.Time, fresh func() T) T {
	for key := range s.clusters {
		if at.Sub(s.used[key]) > kafkaHistoryIdle {
			s.drop(key)
		}
	}
	kept, ok := s.clusters[cluster]
	if !ok {
		kept = fresh()
		s.clusters[cluster] = kept
	}
	s.used[cluster] = at
	return kept
}

// trim drops the least recently read clusters, never keep, the one being
// read, while more than kafkaMaxHistories, and one for each static target,
// are kept, or while over, when
// set, says what is kept is too much.
func (s *kafkaClusters[T]) trim(keep string, over func() bool) {
	for len(s.clusters) > kafkaMaxHistories+fetch.StaticTargets() || (over != nil && over()) {
		oldest, found := fetch.OldestEntry(s.used, func(at time.Time) time.Time { return at }, func(key string, _ time.Time) bool { return key != keep })
		if !found {
			return
		}
		s.drop(oldest)
	}
}

func (s *kafkaClusters[T]) drop(key string) {
	delete(s.clusters, key)
	delete(s.used, key)
}
