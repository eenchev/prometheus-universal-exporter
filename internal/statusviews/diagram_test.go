package statusviews

import "testing"

// LineChars characters of 12px monospace, 7.2 units each, fit a block's width
// less its padding.
func TestALineFitsInsideABlock(t *testing.T) {
	if width := float64(LineChars) * 12 * 0.6; width > blockWidth-2*blockPadding {
		t.Fatalf("%d characters are %.0f units, wider than a block's %d", LineChars, width, blockWidth-2*blockPadding)
	}
}
