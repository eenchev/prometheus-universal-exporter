package allocator

import "testing"

// What a table leaves out is said of one row or exporter and of several.
func TestWhatATableLeavesOutIsCounted(t *testing.T) {
	for want, got := range map[string]string{
		"1 row is left out for room.":       leftOut(1),
		"2 rows are left out for room.":     leftOut(2),
		"1 more exporter leaves rows out.":  moreLeaveOut(1),
		"12 more exporters leave rows out.": moreLeaveOut(12),
	} {
		if got != want {
			t.Errorf("said %q, want %q", got, want)
		}
	}
}
