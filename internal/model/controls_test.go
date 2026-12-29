package model

import "testing"

// A control character is one of ASCII's, a tab and a line's end among them;
// a blank and any character beyond ASCII are none.
func TestHasControlFindsASCIIsControlCharacters(t *testing.T) {
	for text, want := range map[string]bool{"": false, "a b": false, "é\u0085": false, "a\tb": true, "a\r\n": true, "\x00": true, "a\x7f": true, "~": false} {
		if got := HasControl(text); got != want {
			t.Errorf("HasControl(%q) = %v, want %v", text, got, want)
		}
	}
}
