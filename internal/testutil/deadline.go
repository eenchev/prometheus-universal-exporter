package testutil

import (
	"context"
	"sync"
	"testing"
	"time"
)

// handDeadline is a context whose deadline the test ends itself.
type handDeadline struct {
	context.Context
	ended chan struct{}
}

// DeadlineEndedByHand is a context that ends like one whose deadline has
// passed, but only when the test calls end. A test of what happens at a
// deadline waits for what must have happened by then, and then ends it. So
// nothing depends on how long the machine took to get there. With a
// deadline on the clock, what had to come first got only that long. The
// context names no time for its deadline, since it has none.
func DeadlineEndedByHand() (ctx context.Context, end func()) {
	c := &handDeadline{Context: context.Background(), ended: make(chan struct{})}
	return c, sync.OnceFunc(func() { close(c.ended) })
}

func (c *handDeadline) Done() <-chan struct{} { return c.ended }

func (c *handDeadline) Err() error {
	select {
	case <-c.ended:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// GrowDeadline calls try with the deadline first, and again with twice as
// long for as long as it fails, up to some 20 seconds. The test fails with
// what try said last. It is for a test of what happens at a deadline that
// has to be on the clock, where something must have happened before it (a
// connection made, a page read): how long that takes is the machine's to
// say, so a try the deadline came too early for is made again with more,
// and code that is wrong fails at every one. Each try starts afresh, with
// its own server where it counts what that was sent.
func GrowDeadline(t testing.TB, first time.Duration, try func(deadline time.Duration) error) {
	t.Helper()
	for deadline := first; ; deadline *= 2 {
		err := try(deadline)
		if err == nil {
			return
		}
		if 2*deadline > 20*time.Second {
			t.Fatalf("with a deadline of %s: %v", deadline, err)
		}
	}
}
