package testutil

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// fatalT is a test that notes what it was failed with.
type fatalT struct {
	testing.TB
	failed string
}

func (*fatalT) Helper() {}

func (f *fatalT) Fatalf(format string, args ...any) {
	f.failed = fmt.Sprintf(format, args...)
	panic(f)
}

// GrowDeadline doubles the deadline until a try succeeds, and fails the
// test with the last try's error when none up to 20 seconds does.
func TestGrowDeadline(t *testing.T) {
	var tried []time.Duration
	GrowDeadline(t, time.Second, func(deadline time.Duration) error {
		tried = append(tried, deadline)
		if deadline < 4*time.Second {
			return errors.New("too early")
		}
		return nil
	})
	if want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}; !slices.Equal(tried, want) {
		t.Errorf("tried %v, want %v", tried, want)
	}
	failing := &fatalT{TB: t}
	Caught(func() {
		GrowDeadline(failing, 5*time.Second, func(deadline time.Duration) error { return fmt.Errorf("wrong at %s", deadline) })
	})
	if !strings.Contains(failing.failed, "with a deadline of 20s: wrong at 20s") {
		t.Errorf("failed with %q", failing.failed)
	}
}
