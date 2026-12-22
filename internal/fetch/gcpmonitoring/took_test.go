package gcpmonitoring

import "testing"

// TestAReadsTimeIsNeverZero checks that the status page writes a quick read
// as less than a millisecond, not as 0.00s, and a slow one to a hundredth of
// a second.
func TestAReadsTimeIsNeverZero(t *testing.T) {
	for seconds, want := range map[float64]string{0: "<1ms", 0.0004: "<1ms", 0.0042: "4ms", 0.35: "350ms", 2.3456: "2.35s", 90: "1m30s"} {
		if got := took(seconds); got != want {
			t.Errorf("took(%v) = %q, want %q", seconds, got, want)
		}
	}
}
