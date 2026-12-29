package exporter

import (
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The start times of cumulative series (otlpstart.go) through normal
// intervals, resets, restarts of the exporter and points out of order.

// cumulativeKinds makes a series of each cumulative kind that has counted n.
var cumulativeKinds = map[string]func(n uint64) model.Metric{
	"counter": func(n uint64) model.Metric {
		return model.Metric{Name: "c_total", Type: model.CounterMetricType, Value: float64(n)}
	},
	"histogram": func(n uint64) model.Metric {
		return model.Metric{Name: "h", Type: model.HistogramMetricType, Histogram: &model.Histogram{Count: n, Sum: float64(n), Buckets: []model.Bucket{{UpperBound: 1, CumulativeCount: n}}}}
	},
	"summary": func(n uint64) model.Metric {
		return model.Metric{Name: "s", Type: model.SummaryMetricType, Summary: &model.Summary{Count: n, Sum: float64(n)}}
	},
	// A summary the target wrote without a _count is told by its _sum.
	"summary without a count": func(n uint64) model.Metric {
		return model.Metric{Name: "s", Type: model.SummaryMetricType, Summary: &model.Summary{NoCount: true, Sum: float64(n)}}
	},
}

// Every cumulative kind keeps its start while it grows or stands still, and
// starts again at a point that fell; a restarted exporter, which remembers
// none, starts each at its first point, whatever it has counted already.
func TestEveryCumulativeKindStartsAgainAtAReset(t *testing.T) {
	for kind, counted := range cumulativeKinds {
		start := newOTLPStartTimes().forResource("r")
		for _, step := range []struct {
			n         uint64
			at, start string
		}{
			{5, "1000", "1000"}, {9, "2000", "1000"}, {9, "3000", "1000"}, // normal intervals
			{2, "4000", "4000"}, {3, "5000", "4000"}, // a reset, and on from it
			{0, "6000", "6000"}, {1, "7000", "6000"}, // another, to nothing
		} {
			if got := start(counted(step.n), step.at); got != step.start {
				t.Errorf("%s of %d at %s starts at %s, want %s", kind, step.n, step.at, got, step.start)
			}
		}
		restarted := newOTLPStartTimes().forResource("r")
		if got := restarted(counted(9), "8000"); got != "8000" {
			t.Errorf("%s after a restart starts at %s, want its first point's 8000", kind, got)
		}
		if got := restarted(counted(12), "9000"); got != "8000" {
			t.Errorf("%s growing after a restart starts at %s, want 8000", kind, got)
		}
	}
}

// A point older than one already exported, a cached answer's queued after a
// newer trip's or a target's own timestamps gone back, is no reset, however
// much less it counted; and no point starts after its own time, which OTLP
// does not allow.
func TestAnOlderPointIsNoReset(t *testing.T) {
	for kind, counted := range cumulativeKinds {
		start := newOTLPStartTimes().forResource("r")
		for _, step := range []struct {
			n         uint64
			at, start string
		}{
			{5, "1000", "1000"}, {9, "3000", "1000"},
			{7, "2000", "1000"},  // older, and less
			{10, "4000", "1000"}, // the series never fell
			{6, "900", "900"},    // before the first exported
			{11, "5000", "1000"},
			{1, "10000", "10000"}, // a digit more, and a reset
			{12, "6000", "6000"},  // from before the reset
			{2, "11000", "10000"},
		} {
			if got := start(counted(step.n), step.at); got != step.start {
				t.Errorf("%s of %d at %s starts at %s, want %s", kind, step.n, step.at, got, step.start)
			}
		}
	}
}
