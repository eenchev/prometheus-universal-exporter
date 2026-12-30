package pagekit

import (
	"encoding/json"
	"strings"
	"testing"
)

// The pages are swapped in one step, and nothing of the page fades.
func TestALinkSwapsThePagesInOneStep(t *testing.T) {
	for _, want := range []string{"@view-transition { navigation: auto; }", "::view-transition-old(root), ::view-transition-new(root) { animation: none; }"} {
		if !strings.Contains(Style, want) {
			t.Errorf("the pages' style lacks %q", want)
		}
	}
}

// A page is asked for as its link is pressed and no earlier, or it could show
// what was in force minutes ago; a browser ignores rules that are not JSON.
func TestAPageIsAskedForAsItsLinkIsPressed(t *testing.T) {
	text, _, _ := strings.Cut(strings.TrimPrefix(Prefetch, `<script type="speculationrules">`), "</script>")
	var rules struct {
		Prefetch []struct{ Eagerness string }
	}
	if err := json.Unmarshal([]byte(text), &rules); err != nil {
		t.Fatalf("the rules are no JSON: %v", err)
	}
	if len(rules.Prefetch) != 1 || rules.Prefetch[0].Eagerness != "conservative" {
		t.Errorf("the rules are %+v, want one, conservative", rules.Prefetch)
	}
}
