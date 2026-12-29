package exporter

import (
	"crypto/sha256"
	"encoding/binary"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// otlpBatch holds the metrics pending export for one OTLP resource.
type otlpBatch struct {
	identity otlpResourceIdentity
	metrics  map[string]pendingMetric
}

// pendingMetric is a metric waiting for export, with its age.
type pendingMetric struct {
	metric model.Metric
	seq    int64
}

// scrapeTime is when the series of a result queued for OTLP were scraped. A
// data point carries the time its value came from the target. An answer
// from the cache, fresh or stale (cache.go), holds values that came from the
// target before the answer was given. Exported with the answer's time, an
// old value would look newly measured each time it was served again.
//
// The first data series of the result came from the target at at. The rest
// are the exporter's own account of the result as it is queued (a static
// target's health metrics). So are the freshness series of a collector with
// cache.stale_if_error, wherever they stand, which say how old the result is
// now. Those are as of now, as every series is when at is zero.
type scrapeTime struct {
	at        time.Time
	data      int
	freshness bool
}

// scraped is scrapeTime for a result that is all the target's but for its
// freshness series, as a probe's answer is.
func scraped(set model.MetricSet, c *model.Collector, at time.Time) scrapeTime {
	return scrapeTime{at: at, data: len(set.Metrics), freshness: model.StaleIfError(c) > 0}
}

// covers reports whether the i-th series of the result, m, came from the
// target at t.at.
func (t scrapeTime) covers(i int, m model.Metric) bool {
	if t.at.IsZero() || i >= t.data {
		return false
	}
	if _, own := resultFreshnessHelp[m.Name]; own && t.freshness {
		return false
	}
	return true
}

// Probes of every target and collector are queued under the one
// exporter-wide resource, where a series is identified by its name, type and
// labels alone. Two probes that answer the same series (two targets behind
// one collector, two collectors naming a metric alike) then give one series,
// and the later probe's point replaces the earlier one before the export.
// With otlp.probe_attributes, each probe's points carry collector and target
// attributes, so they stay apart. A series' own label with either name is
// kept. Some things two probes write are one stream to a receiver without
// being one series here: a gauge and an untyped series of one name, or a
// name that is a gauge in one and a counter in the other. These are settled
// where the export is made (otlpMetricsWith).

// Probe attribute names.
const (
	probeCollectorAttribute = "collector"
	probeTargetAttribute    = "target"
)

// queueProbeOTLP stages a probe's answer under the exporter-wide resource,
// with collector and target attributes when otlp.probe_attributes says so.
// fetched is when the answer's data came from the target: the trip just
// made, or the earlier one whose result the cache answered with.
func (s *Server) queueProbeOTLP(set model.MetricSet, c *model.Collector, target string, fetched time.Time) {
	cfg := s.manager.Get().OTLP
	if !cfg.Enabled || len(set.Metrics) == 0 {
		return
	}
	at := scraped(set, c, fetched)
	s.queueOTLPResource(otlpProbeSet(cfg, set, c, target), defaultResourceIdentity(cfg), at)
}

// otlpProbeSet is a probe's answer as it is exported. When
// otlp.probe_attributes says so, its series get collector and target
// attributes, and a series' own label with either name is kept. The Collectors
// page shows a run's points made from it (debugotlp.go).
func otlpProbeSet(cfg model.OTLPConfig, set model.MetricSet, c *model.Collector, target string) model.MetricSet {
	if !cfg.ProbeAttributes {
		return set
	}
	attributes := map[string]string{probeCollectorAttribute: c.Name}
	if target != "" {
		// The target is the probe's query's, and may be a part of the
		// request's line, which a point waiting would keep whole: the
		// probe's points share a copy of the target alone.
		attributes[probeTargetAttribute] = strings.Clone(target)
	}
	return withTargetLabels(set, attributes)
}

// queueOTLPResource stages metrics under a specific resource, so a static
// target's own service name and resource attributes survive to the exporter.
// at says when they were scraped.
func (s *Server) queueOTLPResource(set model.MetricSet, identity otlpResourceIdentity, at scrapeTime) {
	cfg := s.manager.Get().OTLP
	if !cfg.Enabled || cfg.Endpoint == "" || len(set.Metrics) == 0 {
		return
	}
	// The points and their keys are made before the lock is taken, which
	// every other probe and scrape queues its result under.
	type keyedPoint struct {
		key   string
		point model.Metric
	}
	points := make([]keyedPoint, len(set.Metrics))
	queued, fetched := time.Now().UnixMilli(), at.at.UnixMilli()
	for i, metric := range set.Metrics {
		// The point shares the labels, buckets and quantiles of the series:
		// no one changes them any more, neither those a probe answered with
		// nor those the cache or the static targets endpoint keeps.
		point := metric
		// A point is exported with the time it was scraped, not the time the
		// export is sent. The queue keeps that time through the wait for the
		// next export and any retries. For a result answered from the cache,
		// it is when the cached trip was made (scrapeTime).
		switch {
		case point.Timestamp != nil:
		case at.covers(i, metric):
			point.Timestamp = &fetched
		default:
			point.Timestamp = &queued
		}
		points[i] = keyedPoint{otlpPendingKey(&point), point}
	}
	s.otlpMu.Lock()
	defer s.otlpMu.Unlock()
	batch := s.pendingBatchLocked(identity)
	for i := range points {
		s.otlpSeq++
		s.putPendingLocked(batch, points[i].key, pendingMetric{metric: points[i].point, seq: s.otlpSeq})
	}
	s.capPendingLocked(cfg.MaxPendingPoints)
}

// otlpPointTime returns a point's time as an export writes it, in
// nanoseconds. ms is the milliseconds since the epoch that the queue keeps
// for the point (queueOTLPResource), the precision of a Prometheus sample's
// timestamp. So an export's times are whole milliseconds.
func otlpPointTime(ms int64) string {
	return strconv.FormatInt(ms*int64(time.Millisecond), 10)
}

func (s *Server) pendingBatchLocked(identity otlpResourceIdentity) *otlpBatch {
	key := identity.key()
	batch := s.otlpPending[key]
	if batch == nil {
		batch = &otlpBatch{identity: identity, metrics: map[string]pendingMetric{}}
		s.otlpPending[key] = batch
	}
	return batch
}

func (s *Server) putPendingLocked(batch *otlpBatch, key string, m pendingMetric) {
	if _, exists := batch.metrics[key]; !exists {
		s.otlpPoints++
	}
	batch.metrics[key] = m
}

// capPendingLocked keeps the pending data points within otlp.max_pending_points
// while exports are failing. Past it, the oldest points are dropped down to
// nine tenths of it, so the sort is paid once per tenth of the buffer rather
// than on every point, and are counted and logged.
func (s *Server) capPendingLocked(limit int) {
	if limit <= 0 {
		limit = model.DefaultOTLPMaxPendingPoints
	}
	if s.otlpPoints <= limit {
		return
	}
	type aged struct {
		batch, key string
		seq        int64
	}
	all := make([]aged, 0, s.otlpPoints)
	for batchKey, batch := range s.otlpPending {
		for key, m := range batch.metrics {
			all = append(all, aged{batchKey, key, m.seq})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].seq < all[j].seq })
	drop := s.otlpPoints - limit*9/10
	for _, a := range all[:drop] {
		batch := s.otlpPending[a.batch]
		delete(batch.metrics, a.key)
		if len(batch.metrics) == 0 {
			delete(s.otlpPending, a.batch)
		}
	}
	s.otlpPoints -= drop
	s.otlp.drop(drop, otlpDropPendingCap)
	s.logger.Warn("OTLP data points waiting for export reached otlp.max_pending_points; the oldest were dropped", "max_pending_points", limit, "dropped_points", drop)
}

// drainOTLP takes every waiting point from the queue. It puts them in order
// once the lock is released: for a million points that takes seconds, which
// every probe and scrape with a result to queue would wait.
func (s *Server) drainOTLP() []otlpResourceSet {
	s.otlpMu.Lock()
	pending := s.otlpPending
	s.otlpPending = make(map[string]*otlpBatch)
	s.otlpPoints = 0
	s.otlpMu.Unlock()
	out := make([]otlpResourceSet, 0, len(pending))
	for _, key := range model.SortedKeys(pending) {
		batch := pending[key]
		set := model.MetricSet{Metrics: make([]model.Metric, 0, len(batch.metrics))}
		seqs := make([]int64, 0, len(batch.metrics))
		for _, metricKey := range otlpPendingOrder(batch.metrics) {
			waiting := batch.metrics[metricKey]
			set.Metrics = append(set.Metrics, waiting.metric)
			seqs = append(seqs, waiting.seq)
		}
		out = append(out, otlpResourceSet{Identity: batch.identity, Set: set, seqs: seqs})
	}
	return out
}

// otlpQueueOrder returns the series of set as the queue would hold them if
// they were queued one after another under one resource and drained: each
// series once, by its place in set, with its last point in set, in the
// order drainOTLP gives. The Collectors page shows a run's points in this order
// (debugotlp.go), which the export's checks of a resource's points depend on.
func otlpQueueOrder(set model.MetricSet) []int {
	pending := make(map[string]pendingMetric, len(set.Metrics))
	place := make(map[string]int, len(set.Metrics))
	for i := range set.Metrics {
		key := otlpPendingKey(&set.Metrics[i])
		pending[key] = pendingMetric{metric: set.Metrics[i], seq: int64(i)}
		place[key] = i
	}
	keys := otlpPendingOrder(pending)
	out := make([]int, len(keys))
	for k, key := range keys {
		out[k] = place[key]
	}
	return out
}

// appendToResource adds metrics to the matching resource in resources, creating
// the entry when the identity is not present yet.
func appendToResource(resources []otlpResourceSet, identity otlpResourceIdentity, set model.MetricSet) []otlpResourceSet {
	if len(set.Metrics) == 0 {
		return resources
	}
	key := identity.key()
	for i := range resources {
		if resources[i].Identity.key() == key {
			resources[i].Set.Metrics = append(resources[i].Set.Metrics, set.Metrics...)
			return resources
		}
	}
	return append(resources, otlpResourceSet{Identity: identity, Set: set})
}

func countPoints(resources []otlpResourceSet) int {
	n := 0
	for _, resource := range resources {
		n += len(resource.Set.Metrics)
	}
	return n
}

// otlpMetricKey identifies a series of a resource among all others
// (otlpKey): its name, its type, and each label's name and value. A queued
// point replaces the one waiting under the same key, and a resource's points
// are exported in key order.
func otlpMetricKey(metric model.Metric) string {
	return otlpSeriesKey("", &metric)
}

// otlpSeriesKey is otlpMetricKey written after before: where the start
// times are kept, the key of the series' resource (otlpStartTimes).
func otlpSeriesKey(before string, metric *model.Metric) string {
	return otlpKey(before, metric.Labels, metric.Name, string(metric.Type))
}

// A key is stored where a point waits for the export (otlpBatch) and where
// a series' start time is kept (otlpStartTimes). It is stored as itself
// when it is at most otlpKeyLongest bytes long, as nearly every key is, and
// otherwise as its SHA-256 digest. A series' labels are the target's, and
// with otlp.probe_attributes its target attribute is what the probe's caller
// wrote, up to 8 KiB. Stored as themselves, every waiting point (up to
// otlp.max_pending_points) held a copy of its target, and so did twice as
// many start times, for an hour: about 1.5 GiB of them at 8 KiB. A digest
// has the same length whatever the key. Keys of up to otlpKeyLongest bytes
// (a series with a few labels and a target of a hundred bytes) are not
// digested because a digest costs: about half a microsecond for a key of
// 100 bytes, which would make a point a fifth slower where it waits and a
// quarter slower where its start time is found (BenchmarkOTLPPoints).
//
// A key of exactly the digest's length is also stored as its digest. So a
// key stored as itself is never as long as a digest, no key is stored as
// another key's digest, and a digest is recognized by its length
// (otlpKeyDigested).
const otlpKeyLongest = 256

// otlpKeyOf is what key is remembered by: key itself, or its digest,
// written in digest.
func otlpKeyOf(key []byte, digest *[sha256.Size]byte) []byte {
	if len(key) <= otlpKeyLongest && len(key) != sha256.Size {
		return key
	}
	*digest = sha256.Sum256(key)
	return digest[:]
}

// otlpKeyDigested says whether a key remembered is a digest.
func otlpKeyDigested(remembered string) bool {
	return len(remembered) == sha256.Size
}

// otlpPendingKey is what a point waits under in its resource's queue: its
// series key (otlpMetricKey) as it is remembered (otlpKeyOf).
func otlpPendingKey(metric *model.Metric) string {
	var room [otlpKeyRoom]byte
	var digest [sha256.Size]byte
	return string(otlpKeyOf(appendOTLPKey(room[:0], "", metric.Labels, metric.Name, string(metric.Type)), &digest))
}

// otlpPendingOrder returns the keys of a resource's waiting points in the
// order of their series keys, which is the order the points are exported in.
// A key stored as its digest is rebuilt just while the order is found, so
// the order is the one the original keys had.
func otlpPendingOrder(pending map[string]pendingMetric) []string {
	keys := make([]string, 0, len(pending))
	var long map[string]string
	for key, m := range pending {
		keys = append(keys, key)
		if otlpKeyDigested(key) {
			if long == nil {
				long = map[string]string{}
			}
			long[key] = otlpMetricKey(m.metric)
		}
	}
	if long == nil {
		sort.Strings(keys)
		return keys
	}
	series := func(key string) string {
		if made, digested := long[key]; digested {
			return made
		}
		return key
	}
	slices.SortFunc(keys, func(a, b string) int { return strings.Compare(series(a), series(b)) })
	return keys
}

// What a key of the export has after each NUL of its join, and what ends
// the join (otlpKey).
const (
	otlpKeyNUL = "\x00\x01"
	otlpKeyEnd = "\x00\x00"
)

// otlpKey is the key of a resource or a series. The export uses it to tell
// one from every other: where points wait for it (otlpBatch), among the
// resources of an export (appendToResource), and where start times are kept
// (otlpStartTimes). head holds the parts every one has (a resource's service
// name; a series' name and type), and pairs its attributes or labels.
// before is written first, as it is.
//
// The key used to be the parts joined: the head with a NUL between its
// parts, then, for each pair in name order, a NUL, the name, = and the
// value. But a label value is the target's and resource attributes are the
// operator's, of any bytes. m{a="1\x00b=2"} and m{a="1",b="2"} joined to the
// same bytes, as did the attribute a=b of value c and the attribute a of
// value b=c, and a resource whose last attribute held what another's series
// began with. Two series with one key were one in the queue: the later point
// replaced the other and that series was never exported. Two resources with
// one key were exported as one, under the first one's attributes. Two series
// with one key among the start times each took the other's count as its
// own, and got a start time and a reset that the other had.
//
// So the key is the join followed by the length of every part, each a
// varint (binary.AppendUvarint), in join order. The lengths say where each
// part lies within the join, so nothing is read from a part's content, and
// no two subjects share a key whatever their parts hold. The end of the
// join is found without a length before it: every NUL of the join, a part's
// own or a separator, is followed by 0x01 (otlpKeyNUL), and two NULs end it
// (otlpKeyEnd), which the join written this way never contains.
//
// The join is kept (the failure log's keys instead put each part after its
// own length, appendKeyPart), and it ends this way, because an export's
// resources and the points of each are exported in key order (drainOTLP),
// which was join order. Written this way, keys still sort in join order. Up
// to where two joins first differ, their keys are the same. There the
// smaller byte is the smaller byte of the keys, a NUL too. A join that is
// a prefix of another ends with two NULs where the other goes on with a
// byte that is not a NUL, or with a NUL and 0x01. Only subjects whose parts
// join to the same bytes, which shared a key, are ordered by the lengths.
//
// A key of up to otlpKeyRoom bytes is built in the one allocation that holds
// it, where the old key took one for the names in order and several as it
// grew. The parts are placed in join order, in place, for all but a subject
// with more pairs than any is likely to have, and written where the caller
// has room (appendOTLPKey). A longer key takes one more allocation.
func otlpKey(before string, pairs map[string]string, head ...string) string {
	var room [otlpKeyRoom]byte
	return string(appendOTLPKey(room[:0], before, pairs, head...))
}

// otlpKeyRoom is the room a key is written in where it is made (otlpKey,
// otlpKeyOf): as much as a key is remembered by as itself, otlpKeyLongest.
const otlpKeyRoom = otlpKeyLongest

// appendOTLPKey appends the key otlpKey makes to dst, growing it once at
// most.
func appendOTLPKey(dst []byte, before string, pairs map[string]string, head ...string) []byte {
	// The head, and then each pair's name and value. A subject has few
	// pairs, so each is moved down to its place among those before it.
	var few [2 + 2*8]string
	parts := append(few[:0], head...)
	for name, value := range pairs {
		parts = append(parts, name, value)
		for at := len(parts) - 2; at > len(head) && parts[at] < parts[at-2]; at -= 2 {
			parts[at], parts[at-2] = parts[at-2], parts[at]
			parts[at+1], parts[at-1] = parts[at-1], parts[at+1]
		}
	}
	// What the key takes: before a name and between the parts of the head
	// a NUL as a key has it, and before a value an =; of each part its
	// bytes, one more for each NUL among them, and its length.
	size := len(before) + len(otlpKeyNUL)*(len(head)-1+len(pairs)) + len(pairs) + len(otlpKeyEnd)
	nuls := 0
	for _, part := range parts {
		nuls += strings.Count(part, "\x00")
		size += len(part) + 1
		for more := len(part) >> 7; more > 0; more >>= 7 {
			size++
		}
	}
	// Grown by hand, where slices.Grow would take two allocations under the
	// race detector.
	b := dst
	if cap(b)-len(b) < size+nuls {
		b = make([]byte, len(dst), len(dst)+size+nuls)
		copy(b, dst)
	}
	b = append(b, before...)
	for i, part := range parts {
		switch {
		case i == 0:
		case i >= len(head) && (i-len(head))%2 == 1:
			b = append(b, '=')
		default:
			b = append(b, otlpKeyNUL...)
		}
		// Hardly any subject has a NUL in a part, and then none is looked
		// for again.
		if nuls > 0 {
			for nul := strings.IndexByte(part, 0); nul >= 0; nul = strings.IndexByte(part, 0) {
				b = append(b, part[:nul]...)
				b = append(b, otlpKeyNUL...)
				part = part[nul+1:]
			}
		}
		b = append(b, part...)
	}
	b = append(b, otlpKeyEnd...)
	for _, part := range parts {
		b = binary.AppendUvarint(b, uint64(len(part)))
	}
	return b
}

// withoutExponential leaves the exporter's own histograms with only their
// classic buckets, which the OTLP export sends as explicit-bucket histograms
// unless otlp.exponential_histograms is on. A histogram is copied before it
// is changed, since the set may share it.
func withoutExponential(set *model.MetricSet) {
	for i := range set.Metrics {
		if h := set.Metrics[i].Histogram; h != nil && h.Exponential != nil {
			classic := *h
			classic.Exponential = nil
			set.Metrics[i].Histogram = &classic
		}
	}
}
