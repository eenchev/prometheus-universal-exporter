package exporter

import (
	"container/list"
	"context"
	"sync"
)

// The static target file's concurrency bounds the scrapes in progress of all
// collectors together. A scrape holds its slot until it ends, at its
// deadline at the latest. Handed out first come, first served, all slots
// would go to whichever collector's targets are slow. A database that hangs,
// scraped every minute with a timeout of a minute, would hold every slot,
// and every other collector's targets would be skipped turn after turn. So
// the slots are shared between the collectors the file names:
//
//   - Each collector may hold its share whenever it asks: concurrency
//     divided by the number of collectors the file names, at least one.
//   - Beyond its share, a collector takes a slot only while that leaves one
//     free for every other collector holding none, and at most half the
//     slots. So a collector that comes for a slot finds one at once, however
//     the others' targets behave.
//   - A freed slot goes to the waiting scrape whose collector holds the
//     fewest slots, and among those to the first to wait. So a collector
//     with many slots does not take it from one with few.
//
// A file with a single collector, or one whose collectors are all busy
// within their shares, uses every slot, as before. A file with more
// collectors than slots gives each at least one slot, and lets one take
// half of them while the others are idle.

// staticSlots are the static target file's slots.
type staticSlots struct {
	mu sync.Mutex
	// limit is the file's concurrency, and collectors the number of
	// collectors its targets name.
	limit, collectors int
	// held is how many slots each collector holds that holds any, and total
	// their sum.
	held  map[string]int
	total int
	// waiting are the scrapes that wait, by their collector, the first to
	// wait first; a collector with none has no entry. Of one collector's
	// only the first can be next, so a slot is given by looking at the
	// collectors, not at every waiting scrape. arrivals numbers them all.
	waiting  map[string]*list.List
	arrivals uint64
}

// staticSlotWaiter is a scrape waiting for a slot: granted is closed once
// it holds one.
type staticSlotWaiter struct {
	arrival uint64
	granted chan struct{}
}

func newStaticSlots() *staticSlots {
	return &staticSlots{held: map[string]int{}, waiting: map[string]*list.List{}, limit: 1, collectors: 1}
}

// shape sets the concurrency and the number of collectors, as a reload
// leaves them; scrapes in progress keep their slots, and a larger limit
// hands slots to those waiting.
func (s *staticSlots) shape(limit, collectors int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit, s.collectors = max(limit, 1), max(collectors, 1)
	s.grantLocked()
}

// mayTakeLocked says whether collector may take a slot now.
func (s *staticSlots) mayTakeLocked(collector string) bool {
	free := s.limit - s.total
	if free <= 0 {
		return false
	}
	if s.held[collector] < max(1, s.limit/s.collectors) {
		return true
	}
	// Beyond its share: one slot stays free for each other collector the
	// file names that holds none, half the slots at most, so that a file
	// of more collectors than slots still lets one collector run several.
	holding := len(s.held)
	if s.held[collector] > 0 {
		holding--
	}
	idle := min(max(0, s.collectors-1-holding), s.limit/2)
	return free-1 >= idle
}

// acquire waits for a slot for a scrape of collector until ctx ends.
func (s *staticSlots) acquire(ctx context.Context, collector string) error {
	s.mu.Lock()
	if len(s.waiting) == 0 && s.mayTakeLocked(collector) {
		s.held[collector]++
		s.total++
		s.mu.Unlock()
		return nil
	}
	queue := s.waiting[collector]
	if queue == nil {
		queue = list.New()
		s.waiting[collector] = queue
	}
	s.arrivals++
	w := &staticSlotWaiter{arrival: s.arrivals, granted: make(chan struct{})}
	place := queue.PushBack(w)
	// One waiting may take a slot that the queue ahead of it, all of
	// collectors over their shares, may not.
	s.grantLocked()
	s.mu.Unlock()
	select {
	case <-w.granted:
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		defer s.mu.Unlock()
		select {
		case <-w.granted:
		default:
			s.leaveLocked(collector, place)
			return ctx.Err()
		}
		// Granted as the context ended: the slot is given back.
		s.releaseLocked(collector)
		return ctx.Err()
	}
}

// release gives back a slot of collector.
func (s *staticSlots) release(collector string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseLocked(collector)
}

func (s *staticSlots) releaseLocked(collector string) {
	s.held[collector]--
	if s.held[collector] <= 0 {
		delete(s.held, collector)
	}
	s.total--
	s.grantLocked()
}

// leaveLocked takes the scrape at place out of those of collector that wait.
func (s *staticSlots) leaveLocked(collector string, place *list.Element) {
	queue := s.waiting[collector]
	queue.Remove(place)
	if queue.Len() == 0 {
		delete(s.waiting, collector)
	}
}

// grantLocked hands free slots to the waiting scrapes that may take them.
// Each goes to the scrape whose collector holds the fewest, and among those
// to the first to wait. So a collector over its share does not win a slot
// from one under it by having waited longer.
func (s *staticSlots) grantLocked() {
	for s.total < s.limit {
		var best *staticSlotWaiter
		var from string
		for collector, queue := range s.waiting {
			if !s.mayTakeLocked(collector) {
				continue
			}
			first, _ := queue.Front().Value.(*staticSlotWaiter)
			if best == nil || s.held[collector] < s.held[from] || s.held[collector] == s.held[from] && first.arrival < best.arrival {
				best, from = first, collector
			}
		}
		if best == nil {
			return
		}
		s.held[from]++
		s.total++
		close(best.granted)
		s.leaveLocked(from, s.waiting[from].Front())
	}
}
