package fetch

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// limited sets the collector's max_per_target and max_idle_per_target, and
// returns how many of its connections are open now and were at most.
func (k *keptType) limited(open, idle int) (now, most *atomic.Int32) {
	k.collector.Request.Connections = &model.Connections{MaxPerTarget: &open, MaxIdlePerTarget: &idle}
	now, most = &atomic.Int32{}, &atomic.Int32{}
	k.change = func(_ *keptLine, kept *Kept) {
		n := now.Add(1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		kept.End = func() { now.Add(-1) }
	}
	return now, most
}

// At max_per_target scrapes wait for each other's connections, those of
// other logins being closed to make room, and never hold more.
func TestMaxPerTargetBoundsTheKeptConnections(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	_, most := k.limited(2, 8)
	other := *k
	account := *k.collector
	account.Request.Username, other.collector = "other", &account
	var all sync.WaitGroup
	for i := range 12 {
		all.Go(func() {
			for range 25 {
				one := k
				if i%3 == 0 {
					one = &other
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				if _, err := one.scrape(ctx, "ask"); err != nil {
					t.Error(err)
				}
				cancel()
			}
		})
	}
	all.Wait()
	if got := most.Load(); got > 2 {
		t.Errorf("%d connections were open at once, want at most 2", got)
	}
	if waited, failed := k.limitCounts("c"); waited == 0 || failed != 0 {
		t.Errorf("%d waits and %d failures are counted", waited, failed)
	}
}

// A scrape that gets no connection before its deadline fails naming the
// limit, and one that waits goes on once a connection is given back or lost.
func TestAScrapeWaitsAtMaxPerTargetWithinItsDeadline(t *testing.T) {
	s := newKeptServer(t)
	k := newKeptType(t, s.Addr, 0)
	k.limited(1, 8)
	open := func(ctx context.Context) (*keptLine, *Kept, error) {
		conn, err := NetDial(ctx, k.address, nil)
		return &keptLine{conn}, &Kept{Net: conn}, err
	}
	key := k.Key(k.collector, k.address)
	for _, broken := range []error{nil, errKeptUnasked} {
		held, err := k.Get(t.Context(), key, "", open)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		_, err = k.scrape(ctx, "ask")
		cancel()
		if err == nil || !strings.Contains(err.Error(), `collector "c" has request.connections.max_per_target, 1, connections to `+s.Addr) {
			t.Fatalf("a scrape at the limit: %v", err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := k.scrape(t.Context(), "ask")
			done <- err
		}()
		testutil.WaitFor(t, "the scrape to wait", func() bool {
			waited, failed := k.limitCounts("c")
			return waited == 2*failed
		})
		held.Put(t.Context(), broken)
		if err := <-done; err != nil {
			t.Errorf("the scrape that waited failed: %v", err)
		}
	}
	// One that could not be made gives its place back.
	k.address.HostPort = "127.0.0.1:1"
	for range 3 {
		if _, err := k.scrape(t.Context(), "ask"); err == nil || strings.Contains(err.Error(), "max_per_target") {
			t.Errorf("a scrape of a server that is down: %v", err)
		}
	}
	k.closeAll()
	if len(k.targets) != 0 {
		t.Errorf("%d targets are counted with every connection closed", len(k.targets))
	}
}

// max_idle_per_target bounds what is kept across a target's accounts, and 0
// keeps none.
func TestMaxIdlePerTargetBoundsTheIdleKeptConnections(t *testing.T) {
	for _, idle := range []int{0, 2} {
		s := newKeptServer(t)
		k := newKeptType(t, s.Addr, 0)
		now, _ := k.limited(0, idle)
		for _, account := range []string{"a", "b", "c", "d"} {
			k.collector.Request.Username = account
			k.want(t, "1")
		}
		testutil.WaitFor(t, "the others to close", func() bool { return int(now.Load()) == idle })
		k.wantCounts(t, idle, 4)
	}
}

// A static target's connections replace the collector's key by key, and
// count apart.
func TestAStaticTargetsConnectionsApplyToTheKeptOnes(t *testing.T) {
	k := newKeptType(t, "db:1", 0)
	k.limited(3, 2)
	five := 5
	target := model.StaticTarget{Name: "t", Collector: "c", Request: model.TargetRequestConfig{Connections: &model.Connections{MaxPerTarget: &five}}}
	own := k.Key(withTargetConnections(k.collector, TargetOverrides(&target).Connections), k.address)
	if got := own.definition.limits; got != (keptLimits{open: 5, idle: 2}) {
		t.Errorf("the target's limits are %+v", got)
	}
	k.follow([]model.Collector{*k.collector}, []model.StaticTarget{target})
	if k.ownerLocked(own) == nil || k.ownerLocked(k.Key(k.collector, k.address)) == nil {
		t.Error("the connections of the target, or of the collector, are not kept")
	}
}
