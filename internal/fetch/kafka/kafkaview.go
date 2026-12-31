package kafka

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Every shard of a cluster needs the metadata of all of it, to know which
// topics are its own and who leads the partitions its groups read, so of a
// cluster of many partitions the shards ask one broker for many megabytes at
// every scrape.
//
// With request.metadata_ttl, the shards of a cluster that one exporter reads
// share a view of it, its metadata as one of them read it while the others
// waited, kept for that long. What a shard reports is never taken from a view
// older than its scrape, but which topics there are:
//
//   - A shard that has such a view asks the metadata of its own topics and of
//     __consumer_offsets, a part of the whole, which lists the brokers too.
//   - Who leads the topics of the other shards, whose newest offsets the lag
//     needs, is the view's until a leader refuses or does not answer, when
//     their metadata is asked for and the leaders are asked again
//     (otherOffsets).
//   - The first shard, which reports the brokers and how many of all the
//     partitions each leads, reads the view at each of its scrapes.
//
// So a topic made since shows up to metadata_ttl late, and nothing else does.
// The brokers' lists of groups are not shared, though each shard asks for
// them too: a broker that has just become the coordinator of groups lists
// those it has loaded so far, without a word of the rest, and lists kept from
// then would miss the others for as long. A view is shared by the scrapes of
// one collector, broker and login alone, as another login may be shown other
// topics.

// kafkaView is a cluster's metadata as a scrape read it, at at, whose answer
// was of bytes. One that is shared is read by many scrapes and changed by
// none.
type kafkaView struct {
	meta  *kafkaMeta
	at    time.Time
	bytes int64
}

// kafkaMeta is an answer to Metadata, each topic's partitions in order.
type kafkaMeta struct {
	brokers    []kafkaBrokerDoc
	clusterID  *string
	controller int32
	topics     []kafkaTopicDoc
}

// kafkaViewKey is whose a shared view is: the collector, the broker it was
// asked of, and the login as it was read, which says what the cluster shows.
type kafkaViewKey struct {
	collector, broker, region string
	username, mechanism       string
	secrets                   [sha256.Size]byte
	tls                       model.TLSConfig
}

// kafkaSharedView is the view kept by a key, nil until one was read. reading
// is held by the scrape that reads it, and used is when a scrape last had it.
type kafkaSharedView struct {
	view    *kafkaView
	reading chan struct{}
	used    time.Time
	expire  *time.Timer
}

// kafkaMaxViewBytes bounds what the views kept take together, about, by the
// size of the answers they were read from, but for the one last read.
var kafkaMaxViewBytes = hook.New[int64](32 << 20)

// kafkaViewsNow is the clock of the views; a test sets it.
var kafkaViewsNow = hook.New(time.Now)

// kafkaViews are the shared views.
var kafkaViews = struct {
	sync.Mutex
	kept map[kafkaViewKey]*kafkaSharedView
}{kept: map[kafkaViewKey]*kafkaSharedView{}}

// viewKey is the key of the views k may share.
func (k *kafkaCluster) viewKey() kafkaViewKey {
	return kafkaViewKey{collector: k.c.Name, broker: k.bootAddress.URL(), region: kafkaRequest(k.c).AWSRegion, username: k.login.username, mechanism: k.login.mechanism,
		secrets: sha256.Sum256([]byte(fetch.LoginIdentity(k.c, k.login.password, k.login.token))), tls: k.c.Request.TLS}
}

// shares says the scrape shares its view: a whole cluster has no other shard
// to share it with.
func (k *kafkaCluster) shares() bool {
	return kafkaRequest(k.c).MetadataTTL > 0 && !k.part.Whole()
}

// look gives the scrape a view: its own, or with request.metadata_ttl the
// shared one, read again when the scrape has it already.
func (k *kafkaCluster) look() error {
	if !k.shares() {
		view, err := k.readView()
		k.view = view
		return err
	}
	if k.view != nil {
		k.budget.left.Add(k.view.bytes) // it is had no more
	}
	key, before := k.viewKey(), k.view
	kafkaViews.Lock()
	shared := kafkaViews.kept[key]
	if shared == nil {
		shared = &kafkaSharedView{reading: make(chan struct{}, 1)}
		kafkaViews.kept[key] = shared
	}
	shared.used = kafkaViewsNow.Get()()
	kafkaViews.Unlock()
	alone, err := k.awaitView(shared)
	if err != nil {
		return err
	}
	if !alone {
		defer func() { <-shared.reading }()
		kafkaViews.Lock()
		view := shared.view
		kafkaViews.Unlock()
		if view != nil && k.takes(view, before != nil) {
			// It counts as if the scrape had read it, so that one near its
			// limit does not fail or pass by which shard came first.
			if k.budget.left.Add(-view.bytes) < 0 {
				return kafkaTooLarge(k.limit)
			}
			k.view, k.old = view, view.at.Before(k.began)
			return nil
		}
	}
	view, err := k.readView()
	if err != nil {
		// Nothing is kept of a cluster that may never answer.
		kafkaViews.Lock()
		defer kafkaViews.Unlock()
		if shared.view == nil && kafkaViews.kept[key] == shared {
			delete(kafkaViews.kept, key)
		}
		return err
	}
	k.view, k.old = view, false
	keepView(key, shared, view, time.Duration(kafkaRequest(k.c).MetadataTTL))
	return nil
}

// takes says whether a scrape may have a shared view: one read since the
// scrape began, or, but for the first shard and a scrape that had one, one
// that is not older than request.metadata_ttl.
func (k *kafkaCluster) takes(view *kafkaView, again bool) bool {
	return !view.at.Before(k.began) || !again && !k.part.HasNumber(0) && k.began.Sub(view.at) < time.Duration(kafkaRequest(k.c).MetadataTTL)
}

// awaitView waits until no other scrape reads the shared view, after which
// the caller has it to read, for at most half of the time the scrape has
// left: past it the scrape reads a view alone, as the one that reads it may be
// held up by what does not hold up this one. While it waits it holds no
// connection the other may need.
func (k *kafkaCluster) awaitView(shared *kafkaSharedView) (alone bool, _ error) {
	select {
	case shared.reading <- struct{}{}:
		return false, nil
	default:
	}
	if k.c.Request.KeepConnection {
		defer k.waits()()
	}
	wait := k.ctx
	if deadline, ok := k.ctx.Deadline(); ok {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(k.ctx, time.Until(deadline)/2)
		defer cancel()
	}
	select {
	case shared.reading <- struct{}{}:
		return false, nil
	case <-wait.Done():
		if err := k.ctx.Err(); err != nil {
			return false, fmt.Errorf("waiting for the cluster's metadata, which the scrape of another shard reads: %w", err)
		}
		return true, nil
	}
}

// keepView keeps view as shared's for ttl, and drops the views least recently
// used while those kept are too large.
func keepView(key kafkaViewKey, shared *kafkaSharedView, view *kafkaView, ttl time.Duration) {
	kafkaViews.Lock()
	defer kafkaViews.Unlock()
	kafkaViews.kept[key] = shared
	shared.view = view
	if shared.expire != nil {
		shared.expire.Stop()
	}
	shared.expire = time.AfterFunc(ttl, func() {
		kafkaViews.Lock()
		defer kafkaViews.Unlock()
		if shared.view == view {
			dropView(key, shared)
		}
	})
	total := func() (n int64) {
		for _, s := range kafkaViews.kept {
			if s.view != nil {
				n += s.view.bytes
			}
		}
		return n
	}
	for total() > kafkaMaxViewBytes.Get() {
		oldest, found := fetch.OldestEntry(kafkaViews.kept, func(s *kafkaSharedView) time.Time { return s.used }, func(_ kafkaViewKey, s *kafkaSharedView) bool { return s != shared && s.view != nil })
		if !found {
			return
		}
		dropView(oldest, kafkaViews.kept[oldest])
	}
}

// dropView forgets a view, under the views' lock. A scrape that has it goes on
// with it.
func dropView(key kafkaViewKey, shared *kafkaSharedView) {
	shared.view = nil
	if shared.expire != nil {
		shared.expire.Stop()
	}
	if kafkaViews.kept[key] == shared {
		delete(kafkaViews.kept, key)
	}
}

// readView asks the cluster its metadata.
func (k *kafkaCluster) readView() (*kafkaView, error) {
	before := k.budget.left.Load()
	meta, err := k.readMetadata(nil)
	if err != nil {
		return nil, err
	}
	return &kafkaView{meta: meta, at: kafkaViewsNow.Get()(), bytes: before - k.budget.left.Load()}, nil
}

// kafkaNoTopic says a topic's error in an answer that was asked about it by
// name is that of one the metadata of every topic leaves out: the topic is
// gone, or the login may not see it.
func kafkaNoTopic(code int16) bool { return code == 3 || code == 29 }

// readMetadata asks the target the cluster's brokers and the topics named,
// every one for nil.
func (k *kafkaCluster) readMetadata(topics []string) (*kafkaMeta, error) {
	w := kafkaWriter{}
	if topics == nil {
		w.array(-1) // every topic
	} else {
		w.array(len(topics))
		for _, topic := range topics {
			w.string(topic)
		}
	}
	w.bool(false) // allow_auto_topic_creation
	r, err := k.boot.roundTrip(kafkaMetadata, kafkaMetadata.version, w.b)
	if err != nil {
		return nil, err
	}
	r.int32() // throttle_time_ms
	meta := &kafkaMeta{}
	byID := map[int32]int{}
	for n := r.array(12); n > 0; n-- {
		b := kafkaBrokerDoc{ID: r.int32(), Host: r.string(), Port: r.int32()}
		if rack, ok := r.nullableString(); ok {
			b.Rack = &rack
		}
		byID[b.ID] = len(meta.brokers)
		meta.brokers = append(meta.brokers, b)
	}
	if id, ok := r.nullableString(); ok {
		meta.clusterID = &id
	}
	meta.controller = r.int32()
	for n := r.array(9); n > 0; n-- {
		t := kafkaTopicDoc{}
		code := r.int16()
		t.Name, t.Internal = r.string(), r.bool()
		if code != 0 {
			t.Error = kafkaError(code)
		}
		count := r.array(26)
		t.Partitions = make([]kafkaPartitionDoc, 0, count)
		for range count {
			p := kafkaPartitionDoc{}
			code := r.int16()
			p.Partition, p.Leader = r.int32(), r.int32()
			r.int32() // leader_epoch
			p.Replicas, p.ISR, p.OfflineReplicas = r.int32s(), r.int32s(), r.int32s()
			if code != 0 && code != 9 { // REPLICA_NOT_AVAILABLE still describes the partition
				p.Error = kafkaError(code)
			}
			p.Offline = p.Leader < 0
			p.PreferredLeader = len(p.Replicas) > 0 && p.Replicas[0] == p.Leader
			p.UnderReplicated = len(p.ISR) < len(p.Replicas)
			if i, ok := byID[p.Leader]; ok {
				meta.brokers[i].LeaderOf++
			}
			for _, replica := range p.Replicas {
				if i, ok := byID[replica]; ok {
					meta.brokers[i].Replicas++
				}
			}
			t.Partitions = append(t.Partitions, p)
		}
		if topics != nil && kafkaNoTopic(code) {
			continue
		}
		t.count()
		meta.topics = append(meta.topics, t)
	}
	if err := k.boot.decoded(kafkaMetadata, r); err != nil {
		return nil, err
	}
	for i := range meta.brokers {
		meta.brokers[i].Controller = meta.brokers[i].ID == meta.controller
	}
	slices.SortFunc(meta.brokers, func(a, b kafkaBrokerDoc) int { return int(a.ID - b.ID) })
	slices.SortFunc(meta.topics, func(a, b kafkaTopicDoc) int { return strings.Compare(a.Name, b.Name) })
	return meta, nil
}

// count sorts a topic's partitions and counts what the document says of them.
func (t *kafkaTopicDoc) count() {
	slices.SortFunc(t.Partitions, func(a, b kafkaPartitionDoc) int { return int(a.Partition - b.Partition) })
	t.PartitionCount = len(t.Partitions)
	for _, p := range t.Partitions {
		t.ReplicationFactor = max(t.ReplicationFactor, len(p.Replicas))
		if p.Offline {
			t.Offline++
		}
		if p.UnderReplicated {
			t.UnderReplicated++
		}
		if !p.PreferredLeader && !p.Offline {
			t.NotPreferredLeader++
		}
	}
}

// kafkaTopicChoice says which topics a collector reports.
type kafkaTopicChoice struct {
	include, exclude *regexp.Regexp
	internal         bool
}

func (k *kafkaCluster) topicChoice() kafkaTopicChoice {
	own := kafkaRequest(k.c)
	include, exclude := kafkaChoice(own.IncludeTopics, own.ExcludeTopics)
	return kafkaTopicChoice{include, exclude, own.InternalTopics}
}

func (c kafkaTopicChoice) has(t *kafkaTopicDoc) bool {
	return (!t.Internal || c.internal) && kafkaChosen(t.Name, c.include, c.exclude)
}

// metadata is the metadata a scrape reports from: its view's, with what the
// cluster now says of its own topics when the view is older than the scrape.
// A view of another cluster, which the broker is one of now, is read again.
func (k *kafkaCluster) metadata(choice kafkaTopicChoice) (*kafkaMeta, error) {
	if !k.old {
		return k.view.meta, nil
	}
	names := []string{}
	mine := map[string]bool{}
	for i := range k.view.meta.topics {
		if t := &k.view.meta.topics[i]; t.Name == kafkaOffsetsTopic || k.part.Has(t.Name) && choice.has(t) {
			mine[t.Name] = true
			names = append(names, t.Name)
		}
	}
	now, err := k.readMetadata(names)
	if err != nil {
		return nil, err
	}
	if clusterName(now.clusterID) != clusterName(k.view.meta.clusterID) {
		if err := k.look(); err != nil {
			return nil, err
		}
		return k.view.meta, nil
	}
	for _, t := range k.view.meta.topics {
		if !mine[t.Name] {
			now.topics = append(now.topics, t)
		}
	}
	slices.SortFunc(now.topics, func(a, b kafkaTopicDoc) int { return strings.Compare(a.Name, b.Name) })
	return now, nil
}

// clusterName is a cluster's ID, "" for none.
func clusterName(id *string) string {
	if id == nil {
		return ""
	}
	return *id
}

// offsets are the partitions of __consumer_offsets, none when the cluster has
// not made it yet or does not show it.
func (m *kafkaMeta) offsets() []kafkaPartitionDoc {
	for i := range m.topics {
		if m.topics[i].Name == kafkaOffsetsTopic {
			return m.topics[i].Partitions
		}
	}
	return nil
}

// otherOffsets asks again, with a view older than the scrape, for the newest
// offsets of the partitions of other shards' topics that the view's leaders
// did not give, and of those the view does not know or has no leader of: it
// asks the target who leads them now. newest is corrected, and failures, why
// each broker that failed did, are those of the brokers that still matter.
func (k *kafkaCluster) otherOffsets(doc *kafkaDocument, asked map[int32]*kafkaAsk, newest map[kafkaPartitionKey]kafkaOffset, failures map[int32]error) error {
	known := func(key kafkaPartitionKey) bool {
		n, ok := newest[key]
		return ok && n.err == ""
	}
	names := []string{}
	at := map[string]int{}
	for i, t := range k.others {
		at[t.Name] = i
	}
	seen := map[string]bool{}
	for _, g := range doc.Groups {
		for _, t := range g.Topics {
			if _, other := at[t.Topic]; !other || seen[t.Topic] {
				continue
			}
			for _, p := range t.Partitions {
				if p.Committed >= 0 && !known(kafkaPartitionKey{t.Topic, p.Partition}) {
					seen[t.Topic] = true
					names = append(names, t.Topic)
					break
				}
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	now, err := k.readMetadata(names)
	if err != nil {
		if !k.ends(err) {
			doc.Errors = append(doc.Errors, fmt.Sprintf("asking who leads the partitions of %d topics now: %v", len(names), err))
			return nil
		}
		return err
	}
	k.learnAll(now)
	for _, t := range now.topics {
		if i, ok := at[t.Name]; ok {
			k.others[i] = t
			delete(seen, t.Name)
		}
	}
	// A topic that is gone has no lag, whatever its groups committed.
	k.others = slices.DeleteFunc(k.others, func(t kafkaTopicDoc) bool { return seen[t.Name] })
	for i := range doc.Groups {
		g := &doc.Groups[i]
		g.Topics = slices.DeleteFunc(g.Topics, func(t kafkaGroupTopicDoc) bool { return seen[t.Topic] })
		g.Assignments = slices.DeleteFunc(g.Assignments, func(a kafkaAssignmentDoc) bool { return seen[a.Topic] })
	}
	again := k.asks(doc)
	for id, ask := range again {
		ask.own = nil
		if ask.others = slices.DeleteFunc(ask.others, known); len(ask.others) == 0 {
			delete(again, id)
		}
	}
	for id := range failures {
		if len(asked[id].own) == 0 {
			delete(failures, id)
		}
	}
	corrected, _, failed, err := k.endOffsets(again)
	if err != nil {
		return err
	}
	for key, n := range corrected {
		newest[key] = n
	}
	for id, err := range failed {
		failures[id] = err
	}
	return nil
}

// ends says err is of the whole scrape: its time ran out, or it passed its
// response limit.
func (k *kafkaCluster) ends(err error) bool {
	return k.ctx.Err() != nil || errors.Is(err, model.ErrLimitExceeded)
}
