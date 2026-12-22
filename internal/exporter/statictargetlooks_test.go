package exporter

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// planLookingAtAll is plan, for the configuration and targets the schedule has
// already, looking at every target and not only at those it expects something
// to do for.
func planLookingAtAll(s *targetSchedule, now time.Time) (due, skipped []dueTarget, next time.Time) {
	all := make([]*staticTargetState, 0, len(s.states))
	for _, state := range s.states {
		all = append(all, state)
	}
	slices.SortFunc(all, func(a, b *staticTargetState) int { return a.index - b.index })
	s.looks, s.awaiting = nil, nil
	return s.examine(all, now)
}

func scheduledTargets(n int, intervals ...time.Duration) []model.StaticTarget {
	targets := make([]model.StaticTarget, n)
	for i := range targets {
		targets[i] = model.StaticTarget{Name: fmt.Sprintf("t%05d", i), Collector: "c", Interval: model.Duration(intervals[i%len(intervals)])}
	}
	return targets
}

// A plan between two reloads looks only at the targets whose time has come
// and those that wait for a scrape. It decides the same, in the same order,
// as one that looks at every target: with scrapes that end at once, late, or
// after the turn after them, and with reloads that change, add and remove
// targets in between.
func TestAPlanLooksAtFewTargetsAndDecidesTheSame(t *testing.T) {
	for seed := range uint64(20) {
		random := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // G404: a test's choices
		few, all := newTargetSchedule(), newTargetSchedule()
		targets := scheduledTargets(60, 2*time.Second, 7*time.Second, 30*time.Second, 11*time.Minute)
		now := time.Unix(1_700_000_000, 0)
		// ends is when each scrape in flight ends, by its target's name.
		ends := map[string]time.Time{}
		waited, lost := 0, 0
		for step := range 1500 {
			if step%300 == 299 {
				// A reload: one target gone, one new and one changed.
				targets = slices.Clone(targets)
				targets = slices.Delete(targets, random.IntN(10), 11)
				targets = append(targets, model.StaticTarget{Name: fmt.Sprintf("new%d", step), Collector: "c", Interval: model.Duration(3 * time.Second)})
				targets[random.IntN(len(targets))].Target = fmt.Sprintf("http://changed/%d", step)
			}
			for name, end := range ends {
				if !end.After(now) {
					delete(ends, name)
					for _, s := range []*targetSchedule{few, all} {
						if state := s.states[name]; state != nil {
							state.scrapeEnded()
						}
					}
				}
			}
			due, skipped, next := few.plan(nil, targets, now)
			var allDue, allSkipped []dueTarget
			var allNext time.Time
			if len(all.targets) != len(targets) || &all.targets[0] != &targets[0] {
				allDue, allSkipped, allNext = all.plan(nil, targets, now)
			} else {
				allDue, allSkipped, allNext = planLookingAtAll(all, now)
			}
			if got, want := planned(due), planned(allDue); got != want {
				t.Fatalf("seed %d step %d: due %s, looking at all %s", seed, step, got, want)
			}
			if got, want := planned(skipped), planned(allSkipped); got != want {
				t.Fatalf("seed %d step %d: skipped %s, looking at all %s", seed, step, got, want)
			}
			if !next.Equal(allNext) {
				t.Fatalf("seed %d step %d: next look %s, looking at all %s", seed, step, next, allNext)
			}
			if len(few.looks)+len(few.awaiting) != len(targets) {
				t.Fatalf("seed %d step %d: %d targets by time and %d waiting, of %d", seed, step, len(few.looks), len(few.awaiting), len(targets))
			}
			waited, lost = waited+len(few.awaiting), lost+len(skipped)
			for i, d := range due {
				d.state.running.Store(true)
				allDue[i].state.running.Store(true)
				interval := time.Duration(d.target.Interval)
				ends[d.target.Name] = now.Add([]time.Duration{0, interval / 3, interval + time.Millisecond, 3 * interval}[random.IntN(4)])
			}
			now = now.Add(time.Duration(random.Int64N(int64(400 * time.Millisecond))))
		}
		if waited == 0 || lost == 0 {
			t.Fatalf("seed %d: no turn waited (%d) or was lost (%d), so the test proves nothing of those", seed, waited, lost)
		}
	}
}

func planned(due []dueTarget) string {
	var out strings.Builder
	for _, d := range due {
		_, _ = fmt.Fprintf(&out, " %s until %d", d.target.Name, d.deadline.UnixNano())
	}
	return out.String()
}

// BenchmarkPlanOfManyTargets is one look of the loop at 20,000 targets on a
// minute's interval, as it makes one for each scrape that comes due.
func BenchmarkPlanOfManyTargets(b *testing.B) {
	schedule, targets := newTargetSchedule(), scheduledTargets(20_000, time.Minute)
	now := time.Unix(1_700_000_000, 0)
	_, _, next := schedule.plan(nil, targets, now)
	b.ReportAllocs()
	for b.Loop() {
		_, _, next = schedule.plan(nil, targets, next)
	}
}
