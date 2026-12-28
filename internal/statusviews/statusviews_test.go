package statusviews

import (
	"testing"
	"time"
)

func TestAgeNote(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	for ahead, want := range map[time.Duration]string{
		-12 * time.Second: "12s ago",
		5 * time.Minute:   "in 5m",
		// Another machine's clock is a little ahead.
		2 * time.Second: "now",
	} {
		if got := AgeNote(now.Add(ahead), now); got != want {
			t.Errorf("%s ahead is %q, want %q", ahead, got, want)
		}
	}
}
