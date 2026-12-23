package fetch

import (
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"weak"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Probes that ask at once for the policy of lists no probe asked for before
// all get the same one: a policy of their own each would put each probe's
// connection under a key of its own, so a gRPC server got a reflection
// question, and a connection, per probe that started at once.
func TestProbesCompilingAPolicyAtOnceShareIt(t *testing.T) {
	const probes = 8
	for i := range 200 {
		c := &model.Collector{}
		c.Request.DeniedTargets = []string{"policy-of-" + strconv.Itoa(i) + ".example"}
		start := make(chan struct{})
		got := make([]*TargetPolicy, probes)
		var wg sync.WaitGroup
		for p := range probes {
			wg.Go(func() {
				<-start
				got[p] = PolicyOf(c)
			})
		}
		close(start)
		wg.Wait()
		for p := range probes {
			if got[p] == nil || got[p] != got[0] {
				t.Fatalf("lists %d: probe %d got policy %p, probe 0 %p", i, p, got[p], got[0])
			}
		}
	}
}

// policyKept reports whether the policy of c's lists is kept.
func policyKept(c *model.Collector) bool {
	_, kept := targetPolicies.Load(strings.Join(c.Request.AllowedTargets, "\x01") + "\x00" + strings.Join(c.Request.DeniedTargets, "\x01"))
	return kept
}

// A reload lets go of the policies it leaves behind, once no connection has
// them, and keeps those in force: a scrape finds the same one again.
func TestReloadsDoNotAddUpPolicies(t *testing.T) {
	defer followPolicies(nil)
	collector := func(i int) *model.Collector {
		c := &model.Collector{}
		c.Request.AllowedTargets = []string{"reload-" + strconv.Itoa(i) + ".example"}
		return c
	}
	stays := collector(-1)
	followPolicies([]model.Collector{*stays})
	first := weak.Make(PolicyOf(stays))
	held := PolicyOf(collector(0)) // as a connection's key holds it
	const reloads = 100
	for i := range reloads {
		followPolicies([]model.Collector{*stays, *collector(i)})
	}
	obsolete := func() (kept int) {
		for i := 1; i < reloads-1; i++ {
			if policyKept(collector(i)) {
				kept++
			}
		}
		return kept
	}
	for deadline := time.Now().Add(20 * time.Second); obsolete() > 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d of the policies %d reloads left behind are kept", obsolete(), reloads)
		}
		runtime.GC()
	}
	if p := first.Value(); p == nil || p != PolicyOf(stays) {
		t.Error("the policy in force all along was compiled again")
	}
	if !policyKept(collector(reloads - 1)) {
		t.Error("the policy now in force is not kept")
	}
	if PolicyOf(collector(0)) != held {
		t.Error("a policy still held was compiled again, so its connections would not be found")
	}
}
