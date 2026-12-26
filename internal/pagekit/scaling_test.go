package pagekit

import (
	"regexp"
	"strings"
	"testing"
)

// The text follows the size set in the browser or the system, so its sizes
// are in rem, with 16px only as the least of a field on a touch screen, and
// the widths at which the layout changes are in em, so they follow it too.
// What the keyboard goes to stops below the sticky bar (WCAG 2.4.11), and
// the shared style answers less motion, more contrast and forced colours.
func TestThePagesStyleFollowsTheReadersSettings(t *testing.T) {
	style := Style + SortableStyle + RefreshStyle
	if px := regexp.MustCompile(`(--fs(-sm)?|font-size): *\d+px`).FindAllString(style, -1); len(px) > 0 {
		t.Errorf("text sizes in px, which ignore the reader's text size: %v", px)
	}
	if px := regexp.MustCompile(`@media[^{]*\dpx`).FindAllString(style, -1); len(px) > 0 {
		t.Errorf("breakpoints in px, which ignore the reader's text size: %v", px)
	}
	for _, want := range []string{"html { scroll-padding: ", "(prefers-reduced-motion: reduce)", "(prefers-contrast: more)", "(forced-colors: active)"} {
		if !strings.Contains(style, want) {
			t.Errorf("the pages' style lacks %q", want)
		}
	}
}
