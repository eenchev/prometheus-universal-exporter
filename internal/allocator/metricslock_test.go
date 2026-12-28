package allocator

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// lockSeeker is a client of /metrics that notes, as it is written to, whether
// the allocator's lock is free.
type lockSeeker struct {
	a            *Allocator
	writes, held int
}

func (l *lockSeeker) Write(b []byte) (int, error) {
	l.writes++
	if !l.a.mu.TryLock() {
		l.held++
		return len(b), nil
	}
	l.a.mu.Unlock()
	return len(b), nil
}

// A client that is slow to read /metrics does not hold the lock that every
// heartbeat waits for.
func TestTheMetricsAreWrittenWithoutTheLock(t *testing.T) {
	a := New(inputsOf(), Options{Clock: newFakeClock(), Logger: testutil.QuietLogger(t)})
	t.Cleanup(a.BeginShutdown)
	w := &lockSeeker{a: a}
	if err := a.WriteMetrics(w); err != nil {
		t.Fatal(err)
	}
	if w.writes == 0 || w.held != 0 {
		t.Errorf("of %d writes, %d came with the lock held", w.writes, w.held)
	}
}
