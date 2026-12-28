package allocapi

import (
	"bytes"
	"compress/gzip"
	"errors"
	"strings"
	"testing"
)

func TestAPartIsPackedOnlyWhenItIsNews(t *testing.T) {
	rows := TableRows{Rows: [][]TableCell{{{Text: strings.Repeat("compute.googleapis.com/", 1000)}}}}
	part, err := PackPart(rows, "")
	if err != nil || len(part.Data) == 0 || len(part.Data) > 1000 {
		t.Fatalf("packed into %d bytes, %v", len(part.Data), err)
	}
	var back TableRows
	if err := UnpackPart(part.Data, &back); err != nil || back.Rows[0][0].Text != rows.Rows[0][0].Text {
		t.Fatalf("not read back: %v", err)
	}
	if same, err := PackPart(rows, part.Digest); err != nil || same.Data != nil || same.Digest != part.Digest {
		t.Errorf("a part that is held is packed again: %+v, %v", same, err)
	}
}

// A small body that grows past what a replica sends is refused.
func TestAPartThatGrowsTooLargeIsRefused(t *testing.T) {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(`"` + strings.Repeat("a", 4*MaxViewPartBytes) + `"`))
	_ = w.Close()
	var s string
	if err := UnpackPart(b.Bytes(), &s); !errors.Is(err, errPartTooLarge) {
		t.Errorf("read, %v", err)
	}
	if err := UnpackPart([]byte("plain"), &s); err == nil {
		t.Error("a part that is not compressed is read")
	}
}

func TestRowsAreCutToAPart(t *testing.T) {
	rows := make([]string, 100)
	for i := range rows {
		rows[i] = strings.Repeat("a", 10<<10)
	}
	kept, unlisted := FitRows(rows)
	if len(kept) == 0 || unlisted == 0 || len(kept)+unlisted != 100 {
		t.Fatalf("kept %d and left out %d", len(kept), unlisted)
	}
	if _, err := PackPart(kept, ""); err != nil {
		t.Fatal(err)
	}
	if kept, unlisted := FitRows(rows[:3]); len(kept) != 3 || unlisted != 0 {
		t.Errorf("kept %d and left out %d of 3", len(kept), unlisted)
	}
}

func TestRowsThatFailComeFirst(t *testing.T) {
	ok, bad, partial := []TableCell{{Text: "ok"}}, []TableCell{{Text: "x"}, {Bad: true}}, []TableCell{{Warn: true}}
	if FailingFirst(ok, bad) != 1 || FailingFirst(partial, ok) != -1 || FailingFirst(bad, partial) != 0 || FailingFirst(ok, ok) != 0 {
		t.Error("the order is wrong")
	}
}
