package kafka

import (
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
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

// dropTargets drops what is kept of the clusters of targets, by
// kafkaTargetKey.
func (s *kafkaClusters[T]) dropTargets(targets map[string]bool) {
	s.Lock()
	defer s.Unlock()
	for key := range s.clusters {
		if targets[key[:strings.LastIndexByte(key, 0)+1]] {
			s.drop(key)
		}
	}
}

// trim drops the least recently read clusters, never keep, the one being
// read, while more than kafkaMaxHistories, and one for each static target,
// are kept, or while over, when set, says what is kept is too much.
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

// kafkaTargetKey is what the keys of a collector's target begin with, the
// cluster's ID after it.
func kafkaTargetKey(collector, target string) string { return collector + "\x00" + target + "\x00" }

// kafkaTargetsInForce are the kafka collectors' static targets in force, by
// kafkaTargetKey.
type kafkaTargetsInForce struct {
	sync.Mutex
	keys map[string]bool
}

var kafkaTargets kafkaTargetsInForce

// follow forgets what is kept of the static targets that are in force no
// more, as when the target allocator gives a shard to another exporter. Were
// such a target back within kafkaHistoryIdle, its offset commits would
// otherwise be read on from where they stopped, and those made meanwhile
// counted here though the other exporter counted them.
func (k *kafkaTargetsInForce) follow(collectors []model.Collector, targets []model.StaticTarget) {
	byName := map[string]*model.Collector{}
	for i := range collectors {
		if c := &collectors[i]; c.Request.Type == fetch.RequestTypeKafka {
			byName[c.Name] = c
		}
	}
	now := map[string]bool{}
	for _, t := range targets {
		c := byName[t.Collector]
		if c == nil {
			continue
		}
		if address, part, err := kafkaParse(c, t.Target); err == nil {
			now[kafkaTargetKey(c.Name, part.Of(address.URL()))] = true
		}
	}
	k.Lock()
	defer k.Unlock()
	gone, changed := map[string]bool{}, map[string]bool{}
	for key := range k.keys {
		if !now[key] {
			gone[key], changed[key] = true, true
		}
	}
	// A scrape that had begun when its target went may have kept its commits
	// after they were dropped, so those of a target that comes are dropped too.
	for key := range now {
		if !k.keys[key] {
			changed[key] = true
		}
	}
	k.keys = now
	if len(gone) > 0 {
		kafkaHistories.dropTargets(gone)
	}
	if len(changed) > 0 {
		kafkaCommitStates.dropTargets(changed)
	}
}
