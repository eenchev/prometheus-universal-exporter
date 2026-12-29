package exporter

import (
	"context"
	"math/rand/v2"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

// takeAll takes n slots of collector, each at once.
func takeAll(t *testing.T, s *staticSlots, collector string, n int) {
	t.Helper()
	for i := range n {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		err := s.acquire(ctx, collector)
		cancel()
		if err != nil {
			t.Fatalf("%s's slot %d: %v", collector, i+1, err)
		}
	}
}

// A collector alone in the file may hold every slot.
func TestAStaticCollectorAloneHoldsEverySlot(t *testing.T) {
	s := newStaticSlots()
	s.shape(4, 1)
	takeAll(t, s, "sql", 4)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := s.acquire(ctx, "sql"); err == nil {
		t.Error("a fifth slot of four was taken")
	}
}

// A collector whose targets are slow cannot hold the slot another
// collector needs: beyond its share it leaves one free for each other
// collector holding none, which takes it at once.
func TestASlowStaticCollectorLeavesASlotForTheOthers(t *testing.T) {
	s := newStaticSlots()
	s.shape(8, 2)
	takeAll(t, s, "sql", 7)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := s.acquire(ctx, "sql"); err == nil {
		t.Error("the slow collector took the last slot, leaving none for the other")
	}
	takeAll(t, s, "http", 1)
	// Of three collectors and eight slots, two holding none: one beyond
	// its share holds six at most.
	s3 := newStaticSlots()
	s3.shape(8, 3)
	takeAll(t, s3, "sql", 6)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel2()
	if err := s3.acquire(ctx2, "sql"); err == nil {
		t.Error("the slow collector took a seventh slot of eight with two others holding none")
	}
	takeAll(t, s3, "http", 1)
	takeAll(t, s3, "dns", 1)
	// Of a hundred collectors and eight slots, one of them busy alone
	// takes half the slots, not one: the other half stays for the others.
	many := newStaticSlots()
	many.shape(8, 100)
	takeAll(t, many, "sql", 4)
	ctx3, cancel3 := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel3()
	if err := many.acquire(ctx3, "sql"); err == nil {
		t.Error("one collector of a hundred took a fifth slot of eight")
	}
	for _, other := range []string{"a", "b", "c", "d"} {
		takeAll(t, many, other, 1)
	}
}

// A slot freed goes to the waiting scrape whose collector holds the fewest,
// before one of a collector holding more that began to wait earlier.
func TestAFreedStaticSlotGoesToACollectorUnderItsShare(t *testing.T) {
	s := newStaticSlots()
	s.shape(4, 2)
	takeAll(t, s, "sql", 3)
	takeAll(t, s, "http", 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sqlGot, httpGot := make(chan error, 1), make(chan error, 1)
	go func() { sqlGot <- s.acquire(ctx, "sql") }()
	time.Sleep(20 * time.Millisecond)
	go func() { httpGot <- s.acquire(ctx, "http") }()
	time.Sleep(20 * time.Millisecond)
	s.release("sql")
	select {
	case err := <-httpGot:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the freed slot did not go to the collector under its share")
	}
	select {
	case <-sqlGot:
		t.Error("the collector over its share took a slot too")
	case <-time.After(20 * time.Millisecond):
	}
	if s.heldBy("sql") != 2 || s.heldBy("http") != 2 {
		t.Errorf("held: sql %d, http %d", s.heldBy("sql"), s.heldBy("http"))
	}
	s.release("http")
	if err := <-sqlGot; err != nil {
		t.Fatal(err)
	}
}

// A waiter whose scrape ends gives up its place; a larger limit hands the
// slots to those waiting.
func TestAStaticSlotWaitEndsWithItsScrapeAndAReloadGrants(t *testing.T) {
	s := newStaticSlots()
	s.shape(1, 1)
	takeAll(t, s, "a", 1)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() { got <- s.acquire(ctx, "a") }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := <-got; err == nil {
		t.Fatal("a cancelled wait took a slot")
	}
	waiting := make(chan error, 1)
	go func() { waiting <- s.acquire(context.Background(), "a") }()
	time.Sleep(20 * time.Millisecond)
	s.shape(2, 1)
	select {
	case err := <-waiting:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a larger concurrency did not hand the waiter a slot")
	}
}

// A freed slot goes to the scrape that looking at every waiting one finds:
// of the collectors that may take a slot, the one holding the fewest, and
// among those the first to wait.
func TestAFreedStaticSlotGoesToTheScrapeAWalkOfAllFinds(t *testing.T) {
	type waiter struct {
		collector string
		granted   chan struct{}
	}
	for seed := range uint64(8) {
		random := rand.New(rand.NewPCG(seed, 2)) //nolint:gosec // G404: a test's choices
		s := newStaticSlots()
		names := []string{"a", "b", "c", "d"}
		s.shape(1+random.IntN(6), len(names))
		var waiting []*waiter
		var holding []string
		for range 200 {
			if random.IntN(2) == 0 || len(holding) == 0 {
				w := &waiter{collector: names[random.IntN(1+random.IntN(len(names)))], granted: make(chan struct{})}
				before := s.arrivals
				go func() {
					if s.acquire(t.Context(), w.collector) == nil {
						close(w.granted)
					}
				}()
				waiting = append(waiting, w)
				for asked := false; !asked; time.Sleep(10 * time.Microsecond) {
					s.mu.Lock()
					asked = s.arrivals > before || s.total > len(holding)
					s.mu.Unlock()
				}
			} else {
				i := random.IntN(len(holding))
				s.release(holding[i])
				holding = slices.Delete(holding, i, i+1)
			}
			// What a walk of every waiting scrape grants, from what is held.
			walk := &staticSlots{limit: s.limit, collectors: s.collectors, held: map[string]int{}}
			for _, name := range holding {
				walk.held[name]++
				walk.total++
			}
			for {
				best := -1
				for i, w := range waiting {
					if walk.mayTakeLocked(w.collector) && (best < 0 || walk.held[w.collector] < walk.held[waiting[best].collector]) {
						best = i
					}
				}
				if best < 0 {
					break
				}
				w := waiting[best]
				select {
				case <-w.granted:
				case <-time.After(5 * time.Second):
					t.Fatalf("seed %d: the scrape of %s a walk grants a slot waits still", seed, w.collector)
				}
				walk.held[w.collector]++
				walk.total++
				holding = append(holding, w.collector)
				waiting = slices.Delete(waiting, best, best+1)
			}
			if s.mu.Lock(); s.total != len(holding) {
				t.Errorf("seed %d: %d slots held, a walk grants %d", seed, s.total, len(holding))
			}
			s.mu.Unlock()
		}
	}
}

// What a slot costs with every slot taken and a scrape of each collector
// waiting, the most a release looks at: b.N slots handed on, one after the
// other, with as many collectors.
func BenchmarkStaticSlotsHandedOn(b *testing.B) {
	for _, collectors := range []int{10, 100, 1000, 5000} {
		b.Run(strconv.Itoa(collectors), func(b *testing.B) {
			const limit = 8
			s := newStaticSlots()
			s.shape(limit, collectors)
			names := make([]string, collectors)
			for i := range names {
				names[i] = "collector-" + strconv.Itoa(i)
			}
			slots := make(chan string, limit)
			for i := range limit {
				if err := s.acquire(b.Context(), names[i%len(names)]); err != nil {
					b.Fatal(err)
				}
				slots <- names[i%len(names)]
			}
			ctx, cancel := context.WithCancel(b.Context())
			var scrapes sync.WaitGroup
			for _, name := range names {
				scrapes.Go(func() {
					for s.acquire(ctx, name) == nil {
						select {
						case slots <- name:
						case <-ctx.Done():
							return
						}
					}
				})
			}
			for waiting := 0; waiting < collectors; time.Sleep(time.Millisecond) {
				s.mu.Lock()
				waiting = len(s.waiting)
				s.mu.Unlock()
			}
			b.ResetTimer()
			for range b.N {
				s.release(<-slots)
			}
			b.StopTimer()
			cancel()
			scrapes.Wait()
		})
	}
}
