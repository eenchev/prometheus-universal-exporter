//go:build !select_request_types || request_type_http

package exporter

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// storableSets are results of two targets with every sort of series there
// is, among them those that OpenMetrics writes as another type, and labels
// that are the target's, the target's with another value, and missing.
func storableSets(labels map[string]string) []namedSet {
	r := rand.New(rand.NewPCG(1, 2))
	at, fine := int64(1700000000123), &model.OpenMetricsFamily{Unit: "seconds"}
	exemplar := &model.Exemplar{TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef", Value: 0.5, Time: time.UnixMilli(at)}
	var sets []namedSet
	for _, name := range []string{"a", "b"} {
		var set model.MetricSet
		add := func(m model.Metric, own ...string) {
			m.Labels = map[string]string{}
			for k, v := range labels {
				m.Labels[k] = v
			}
			for i := 0; i < len(own); i += 2 {
				m.Labels[own[i]] = own[i+1]
			}
			set.Metrics = append(set.Metrics, m)
		}
		for i := range 3 {
			own := []string{"z", strconv.Itoa(i), "code", `with "quotes", \ and` + "\nlines"}
			add(model.Metric{Name: "requests_total", Help: `a "help" \ of` + "\nlines", Type: model.CounterMetricType, Value: r.Float64(), Exemplar: exemplar}, own...)
			add(model.Metric{Name: "wait_seconds", Type: model.GaugeMetricType, Value: -1, Timestamp: &at, OpenMetrics: fine}, own...)
			add(model.Metric{Name: "took", Type: model.HistogramMetricType, Histogram: &model.Histogram{Buckets: []model.Bucket{{UpperBound: 2, CumulativeCount: 3, Exemplar: exemplar}, {UpperBound: 1, CumulativeCount: 1}}, Sum: 3, Count: 4}}, own...)
			add(model.Metric{Name: "partly", Type: model.HistogramMetricType, Histogram: &model.Histogram{Buckets: []model.Bucket{{UpperBound: 2, CumulativeCount: 3}}, Count: 4, Sum: float64(i), NoSum: i == 1}}, own...)
			add(model.Metric{Name: "sizes", Type: model.SummaryMetricType, Summary: &model.Summary{Quantiles: []model.Quantile{{Quantile: 0.9, Value: 3}, {Quantile: 0.5, Value: 1}}, Sum: 9, Count: 2, NoCount: i == 2}}, own...)
			add(model.Metric{Name: "odd", Type: model.SummaryMetricType, Summary: &model.Summary{Quantiles: []model.Quantile{{Quantile: 1.5, Value: 3}}, Sum: 9, Count: 2, NoSum: true}}, own...)
		}
		add(model.Metric{Name: "negative_total", Type: model.CounterMetricType, Value: -2})
		add(model.Metric{Name: "requests", Type: model.UntypedMetricType, Value: 1}, "site", "of the series")
		add(model.Metric{Name: "build_info", Type: model.GaugeMetricType, Value: 1, OpenMetrics: &model.OpenMetricsFamily{Kind: model.GaugeKindInfo}})
		add(model.Metric{Name: resultAgeMetric, Type: model.GaugeMetricType, Value: 0})
		add(model.Metric{Name: "bare", Type: model.GaugeMetricType, Value: 1})
		set.Metrics[len(set.Metrics)-1].Labels = nil
		sets = append(sets, namedSet{name: name, set: set})
	}
	return sets
}

// A stored result is the series it was made from, labelled with its target
// and family by family, and the endpoint's answer is what these series are
// written as, to the byte, in both formats, with and without names that are
// not classic, and of some targets as of all.
func TestAStoredResultIsWrittenAsItsSeriesAre(t *testing.T) {
	for title, tc := range map[string]struct {
		labels map[string]string
		utf8   bool
	}{
		"no labels":          {nil, false},
		"labels":             {map[string]string{"site": "x", "zone": "", "aa": `"`}, false},
		"a name not classic": {map[string]string{"site.name": "x"}, true},
	} {
		t.Run(title, func(t *testing.T) {
			server := newStaticServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}}, nil)
			server.logger = testutil.QuietLogger(t)
			carried := map[string]string{}
			for k, v := range tc.labels {
				if v != "" {
					carried[k] = v
				}
			}
			now := time.Now()
			var (
				stored []*storedResult
				whole  model.MetricSet
			)
			for _, named := range storableSets(carried) {
				result := storeStaticResult(named.name, tc.labels, &named.set, now.Add(-time.Minute))
				if result.utf8Names != tc.utf8 {
					t.Errorf("utf8Names is %v, want %v", result.utf8Names, tc.utf8)
				}
				labelled := withStaticTargetLabel(named.set, named.name)
				var want model.MetricSet
				for _, i := range seriesByFamily(&labelled) {
					m := labelled.Metrics[i]
					if m.Name == resultAgeMetric {
						m.Value = 60
					}
					want.Metrics = append(want.Metrics, m)
				}
				if got := result.metricSet(now); !reflect.DeepEqual(got, want) {
					t.Fatalf("stored\n%+v\ncame back as\n%+v", want, got)
				}
				stored = append(stored, result)
				whole.Metrics = append(whole.Metrics, want.Metrics...)
			}
			view := server.mergeStaticTargets(stored)
			for _, accept := range []string{"", "application/openmetrics-text; version=1.0.0", "text/plain; escaping=allow-utf-8", "application/openmetrics-text; escaping=dots"} {
				for _, names := range []map[string]bool{nil, {"b": true}} {
					of, set := view, whole
					if names != nil {
						of = view.only(names)
						set = model.MetricSet{Metrics: whole.Metrics[len(whole.Metrics)/2:]}
					}
					request := httptest.NewRequest(http.MethodGet, "/", nil)
					request.Header.Set("Accept", accept)
					got, want := httptest.NewRecorder(), httptest.NewRecorder()
					of.write(got, request, now)
					writeMetricSet(want, request, &set, true)
					if got.Body.String() != want.Body.String() || !reflect.DeepEqual(got.Header(), want.Header()) {
						t.Errorf("Accept %q of %v: headers %v and\n%s\nwant %v and\n%s", accept, names, got.Header(), got.Body, want.Header(), want.Body)
					}
				}
			}
		})
	}
}

// goneClient is a client that reads some of an answer.
type goneClient struct {
	http.ResponseWriter
	writes int
}

func (g *goneClient) Write(p []byte) (int, error) {
	if g.writes++; g.writes > 2 {
		return 0, http.ErrHandlerTimeout
	}
	return len(p), nil
}

// An answer is written piece by piece, and no further once the client is
// gone.
func TestAnAnswerStopsWhenItsClientIsGone(t *testing.T) {
	server := newStaticServer(t, &model.Config{Collectors: []model.Collector{testutil.Collector("text", "text")}}, nil)
	var set model.MetricSet
	for i := range 20000 {
		set.Metrics = append(set.Metrics, model.Metric{Name: "m", Type: model.GaugeMetricType, Labels: map[string]string{"i": strconv.Itoa(i)}})
	}
	view := server.mergeStaticTargets([]*storedResult{storeStaticResult("a", nil, &set, time.Time{})})
	for _, accept := range []string{"", "application/openmetrics-text"} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Header.Set("Accept", accept)
		client := &goneClient{ResponseWriter: httptest.NewRecorder()}
		view.write(client, request, time.Now())
		if client.writes != 3 {
			t.Errorf("Accept %q: %d writes, want two pieces and the one that failed", accept, client.writes)
		}
	}
}

// Targets of one kind have the same families and mostly the same labels of
// their own, which are held once. What is left for each series is small, so an
// exporter holds millions.
func TestTheSameSeriesOfManyTargetsTakeLittleMemory(t *testing.T) {
	const targets, series = 300, 100
	labels := map[string]string{"env": "production", "datacenter": "dc1", "rack": "r1", "team": "infra", "hostname": "h"}
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	measure := func() int64 {
		held := make([]*storedResult, targets)
		for i := range held {
			var set model.MetricSet
			for j := range series {
				set.Metrics = append(set.Metrics, model.Metric{Name: fmt.Sprintf("demo_%d", j%10), Type: model.GaugeMetricType, Value: 1, Labels: map[string]string{"device": strconv.Itoa(j)}})
			}
			set = withTargetLabels(set, labels)
			held[i] = storeStaticResult(strconv.Itoa(i), labels, &set, time.Time{})
		}
		// What the heap loses when they are let go, not what it gained since
		// they were made: what earlier tests left may go in between.
		remembered := heap()
		runtime.KeepAlive(held)
		return (remembered - heap()) / (targets * series)
	}
	// The heap is the process's: a goroutine an earlier test left running may
	// let go of megabytes, or take them, between the two looks. It does so
	// once, while series that take too much do so every time.
	var each int64
	for range 5 {
		if each = measure(); each >= 1 && each <= 60 {
			return
		}
	}
	t.Errorf("a series takes %d bytes, want 1 to 60", each)
}
