//go:build !select_request_types || request_type_http

package exporter

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// The workflow diagram draws its states in the pages' status colours: its
// amber, of a fan-out whose failed items were skipped and of a cut fan-out's
// note, is --warn, which reads against the page and every surface at 4.5:1
// or more in both themes, as the light theme's amber does where a page sets
// no theme. Where a page sets none, the text and the block the stack's
// cards hide behind are the browser's own text and background, which read
// against each other, not the page's text on white.
func TestTheWorkflowDiagramsAmberReadsInBothThemes(t *testing.T) {
	for _, rule := range []string{
		".chain-warned{stroke:var(--warn,#a15c00);fill:var(--warn-bg,",
		".chain-note{fill:var(--warn,#a15c00)}",
		".chain-base{fill:var(--bg,Canvas);",
		".chain-text{fill:var(--text-primary,CanvasText);",
	} {
		if !strings.Contains(statusviews.DiagramStyle, rule) {
			t.Errorf("the diagram's style lacks %q", rule)
		}
	}
	colour := func(theme, name string) string {
		t.Helper()
		m := regexp.MustCompile(`--` + name + `: (#[0-9a-f]{6});`).FindStringSubmatch(theme)
		if m == nil {
			t.Fatalf("the theme sets no --%s", name)
		}
		return m[1]
	}
	if colour(pagekit.LightColours, "warn") != "#a15c00" {
		t.Errorf("the diagram's fallback amber is not the light theme's --warn, %s", colour(pagekit.LightColours, "warn"))
	}
	for _, theme := range []string{pagekit.LightColours, pagekit.DarkColours} {
		for _, back := range []string{"bg", "surface-1", "surface-2"} {
			amber := colour(theme, "warn")
			if r := contrastRatio(amber, colour(theme, back)); r < 4.5 {
				t.Errorf("the amber %s on --%s %s is %.2f:1, under 4.5:1", amber, back, colour(theme, back), r)
			}
		}
	}
}

// An open chain's diagram, wider than the cell that holds it, widens the
// cell rather than run over the next columns, and scrolls within the cell
// where the table has no room left. A table that scrolls sideways keeps the
// text kept out of sight for screen readers inside its box, so a column
// beyond the page's edge does not widen the page.
func TestTheStatusPagesChainStaysInItsCell(t *testing.T) {
	page := getPath(statusTargets(t), http.MethodGet, "/static-targets/status").Body.String()
	requireContains(t, page,
		"td.what:has(> details.chain[open]) { max-width: none; }",
		"td.what details.chain { overflow-x: auto; }",
		".scroll { overflow-x: auto; position: relative; }")
}
