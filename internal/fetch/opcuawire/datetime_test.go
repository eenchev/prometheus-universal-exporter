package opcuawire

import (
	"math"
	"testing"
	"time"
)

// A DateTime is read whatever its year: servers write 9999-12-31 for a time
// that never comes, which no count of nanoseconds since 1970 holds. A tick
// past that year, as the largest number is, is its last moment.
func TestDateTimesFarFromNow(t *testing.T) {
	ticks := func(at time.Time) int64 {
		return at.Unix()*10_000_000 + int64(at.Nanosecond())/100 + epochOffset
	}
	last := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	for _, c := range []struct {
		ticks int64
		want  any
	}{
		{ticks(time.Date(2026, 12, 31, 7, 0, 0, 500_000_000, time.UTC)), "2026-12-31T07:00:00.5Z"},
		{ticks(time.Date(1969, 12, 31, 23, 59, 59, 900_000_000, time.UTC)), "1969-12-31T23:59:59.9Z"},
		{ticks(time.Date(1602, 1, 1, 0, 0, 0, 0, time.UTC)), "1602-01-01T00:00:00Z"},
		{ticks(last), "9999-12-31T23:59:59Z"},
		{math.MaxInt64, "9999-12-31T23:59:59Z"},
		{0, nil},
		{-1, nil},
	} {
		var e encoder
		e.u8(13).i64(c.ticks)
		if v, err := newDecoder(e.bytes()).variant(0); err != nil || v != c.want {
			t.Errorf("%d ticks: %v, %v; want %v", c.ticks, v, err, c.want)
		}
	}
}
