package decode

import (
	"net/http"
	"runtime"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/tier"
)

// What a row read by name has, by the CSVRows the decoder gives: every
// column the header names, the cell "" where the row is short of it, and
// no column it does not name, also the one an unnamed empty column has; a
// row read by number has the columns from "1" to its length, written as a
// number is written. Any row has a column when one has it.
func TestCSVRowsHaveTheColumnsOfTheirHeader(t *testing.T) {
	d, err := decodeCSVBody([]byte("host,used,,free\nweb01,72\ndb1,5,,9\n"))
	if err != nil {
		t.Fatal(err)
	}
	rows := d.Data.(*CSVRows)
	for _, tc := range []struct {
		row          int
		column, want string
		has          bool
	}{
		{0, "host", "web01", true}, {0, "used", "72", true}, {0, "free", "", true},
		{1, "free", "9", true}, {1, "", "", false}, {1, "3", "", false}, {1, "nope", "", false},
	} {
		if got, has := rows.Cell(tc.row, tc.column); got != tc.want || has != tc.has {
			t.Errorf("row %d column %q is %q, %v; want %q, %v", tc.row, tc.column, got, has, tc.want, tc.has)
		}
	}
	if !rows.Has("free") || rows.Has("") || rows.Has("1") {
		t.Errorf("the rows have free %v, \"\" %v, 1 %v; want true, false, false", rows.Has("free"), rows.Has(""), rows.Has("1"))
	}
	c := &model.Collector{Name: "c", Decoder: model.DecoderConfig{Type: "csv"}, Response: model.ResponseConfig{CSV: model.CSVConfig{Header: new(false)}}}
	d, err = Decode(&fetch.HTTPResponse{StatusCode: http.StatusOK, Body: []byte("a,b,c\nd\n"), Headers: http.Header{}}, c)
	if err != nil {
		t.Fatal(err)
	}
	rows = d.Data.(*CSVRows)
	if got, has := rows.Cell(0, "3"); got != "c" || !has {
		t.Errorf("row 1 column 3 is %q, %v", got, has)
	}
	if _, has := rows.Cell(1, "2"); has || !rows.Has("3") || rows.Has("4") || rows.Has("03") || rows.Has("+1") {
		t.Errorf("the rows by number have the columns %v of row 2, 3 %v, 4 %v, 03 %v, +1 %v", has, rows.Has("3"), rows.Has("4"), rows.Has("03"), rows.Has("+1"))
	}
}

// A header of k named columns over k rows of one field each is decoded at
// a cost of the cells the body holds, not k times k of them: a row is not
// given an empty cell for every column it is short of. At k = 2,000, a body
// of 15 kB, the decode allocates under 1.5 MB, a hundred bytes for each of
// the body's (it is 0.7 MB), where it allocated 649 MB, and a 39 kB body of
// 5,000 columns took the exporter to 2 GB; at 4,000 columns, a body of 31
// kB, the bound is twice as large, where the decode allocated 2.6 GB. This
// happens before the transform, so limits.max_metrics never stood in the
// way of it.
func TestCSVShortRowsUnderAWideHeaderCostTheCellsTheyHold(t *testing.T) {
	for _, k := range []int{2000, 4000} {
		body := csvWideHeaderShortRows(k)
		most := uint64(100 * len(body))
		var decodeErr error
		allocated := alloctest.BytesAtMost(1, most, func() { _, decodeErr = decodeCSVBody(body) })
		if decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if allocated > most {
			t.Errorf("a header of %d columns over %d short rows, %d bytes, allocated %d bytes to decode, more than %d", k, k, len(body), allocated, most)
		}
	}
}

// The rows of a CSV of one short column hold a small multiple of the body:
// of a body of 2 MiB, a header and lines of "1", the decoded rows, a
// collection later, hold under 32 times its size (about 23, the reader's
// own slice of fields and string for each line and its place in the list
// of rows: some 48 bytes for a line of two), where a map for each row held
// 184 times its size, 1.9 GB for a body of 10 MiB that is 80 MB as a JSON
// array.
func TestCSVRowsOfOneColumnHoldASmallMultipleOfTheBody(t *testing.T) {
	tier.Slow(t)
	body := csvOneColumn(alloctest.UnlessRaced(2<<20, 256<<10))
	// The least of three, since the heap of a test holds what other code
	// left on it, each run's rows let go of before the next.
	held, rows := ^uint64(0), 0
	for range 3 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		d, err := decodeCSVBody(body)
		if err != nil {
			t.Fatal(err)
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		runtime.KeepAlive(d)
		grown := uint64(0)
		if after.HeapAlloc > before.HeapAlloc {
			grown = after.HeapAlloc - before.HeapAlloc
		}
		held, rows = min(held, grown), len(csvDocument(d.Data).([]any))
	}
	t.Logf("the rows of a body of %d bytes hold %d bytes", len(body), held)
	if most := uint64(32 * len(body)); held > most {
		t.Errorf("the rows of a body of %d bytes hold %d bytes, more than %d", len(body), held, most)
	}
	if rows != len(body)/2-1 {
		t.Errorf("%d rows, want %d", rows, len(body)/2-1)
	}
}
