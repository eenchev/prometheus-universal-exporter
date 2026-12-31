package exporter

import (
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// An exemplar's time that OTLP cannot write, nanoseconds since 1970 in 64
// unsigned bits, is its point's: a negative one makes a receiver refuse the
// whole request. A client that writes milliseconds where OpenMetrics has
// seconds gives such a time.
func TestAnExemplarsTimeOTLPCannotWriteIsItsPoints(t *testing.T) {
	const at = "1798700000000000000"
	for want, x := range map[string]time.Time{
		"1798700000123000000": time.UnixMilli(1798700000123),
		"0":                   time.UnixMilli(0),
		at:                    {},
	} {
		if got := otlpExemplarOf(&model.Exemplar{Time: x}, at).TimeUnixNano; got != want {
			t.Errorf("%v is %s, want %s", x, got, want)
		}
	}
	for _, x := range []time.Time{time.UnixMilli(1798700000123 * 1000), time.UnixMilli(-1), time.UnixMilli(9223372036855)} {
		if got := otlpExemplarOf(&model.Exemplar{Time: x}, at).TimeUnixNano; got != at {
			t.Errorf("%v is %s, want its point's time %s", x, got, at)
		}
	}
}
