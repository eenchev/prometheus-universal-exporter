package pagekit

import (
	"regexp"
	"testing"
)

// Chrome and Edge name a Mac "macOS" (navigator.userAgentData), Safari and
// Firefox "MacIntel" (navigator.platform): the shortcut hints are ⌘ on both.
func TestThemeHeadKnowsAMacInEveryBrowser(t *testing.T) {
	found := regexp.MustCompile(`if \(/([^/]+)/(i?)\.test\(navigator\.userAgentData`).FindStringSubmatch(ThemeHead)
	if found == nil {
		t.Fatal("ThemeHead has no test of the platform")
	}
	pattern := found[1]
	if found[2] == "i" {
		pattern = "(?i)" + pattern
	}
	mac := regexp.MustCompile(pattern)
	for platform, want := range map[string]bool{"macOS": true, "MacIntel": true, "iPhone": true, "Windows": false, "Win32": false, "Linux x86_64": false, "Android": false} {
		if got := mac.MatchString(platform); got != want {
			t.Errorf("platform %s: a Mac %t, want %t (%s)", platform, got, want, pattern)
		}
	}
}
