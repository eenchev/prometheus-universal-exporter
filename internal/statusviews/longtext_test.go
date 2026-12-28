package statusviews

import (
	"strings"
	"testing"
)

// A text is long past LongPreviewRunes characters or longPreviewLines
// lines, and its preview is its start, cut at whole characters, with an
// ellipsis; a shorter text is not cut.
func TestALongTextIsPreviewedByItsStart(t *testing.T) {
	short := strings.Repeat("é", LongPreviewRunes)
	if got := ClipLong("error", short); got.Long || got.Preview != "" || got.Text != short {
		t.Errorf("a text of %d characters is cut: %+v", LongPreviewRunes, got)
	}
	if got := ClipLong("error", "one\ntwo\nthree"); got.Long {
		t.Errorf("a text of three lines is cut: %+v", got)
	}
	long := strings.Repeat("é", LongPreviewRunes+1)
	if got := ClipLong("error", long); !got.Long || got.Preview != strings.Repeat("é", LongPreviewRunes)+"…" || got.Text != long || got.Kind != "error" {
		t.Errorf("a text of %d characters is %+v", LongPreviewRunes+1, got)
	}
	if got := ClipLong("target", "one\ntwo\nthree\nfour"); !got.Long || got.Preview != "one\ntwo\nthree…" {
		t.Errorf("a text of four lines is %+v", got)
	}
}

// A list of more names than a cell shows has the first two in its row, and
// the whole of it one click away.
func TestALongListOfNamesShowsItsFirst(t *testing.T) {
	if got := longNames("a/, b/, c/"); got.Long || got.Text != "a/, b/, c/" {
		t.Errorf("a short list is %+v", got)
	}
	if got := longNames("a/, b/, c/, d/"); !got.Long || got.Preview != "a/, b/ and 2 more" || got.Text != "a/\nb/\nc/\nd/" {
		t.Errorf("a long list is %+v", got)
	}
}
