package transform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/decode"
	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// csvTransformRun is what one run of a csv transform gave: its series, each
// as its sample line with the place of the rule that made it, the error, the
// rules' failures in the order they are reported, and what was logged.
type csvTransformRun struct {
	series   []string
	err      string
	failures []string
	logged   []string
}

// runCSVTransform runs a csv transform over decoded rows as Transform runs
// it: with the collector's series limit, and its rules' failures gathered
// and then reported and logged. Each rule's description is its place among
// the rules, which every series it makes then carries as its help.
func runCSVTransform(t *testing.T, transform func(context.Context, any, []model.MetricRule, *model.Collector) (*model.MetricSet, error), data any, c model.Collector) csvTransformRun {
	t.Helper()
	logs := testutil.CaptureLogs(t)
	c.Metrics = slices.Clone(c.Metrics)
	for i := range c.Metrics {
		c.Metrics[i].Description = strconv.Itoa(i)
	}
	ctx, report := WithRuleReport(t.Context())
	ctx = withSeriesBudget(ctx, c.Limits.MaxMetrics, 0)
	ctx, failures := withRuleFailures(ctx)
	set, err := transform(ctx, data, c.Metrics, &c)
	failures.finish(&c, report)
	var run csvTransformRun
	if err != nil {
		run.err = err.Error()
		if failure, ok := errors.AsType[*MetricFailure](err); ok {
			run.err = "metric " + failure.Metric + " of " + failure.Collector + ": " + run.err
		}
	}
	if set != nil {
		if set.Metrics == nil {
			run.series = append(run.series, "no series")
		}
		for _, m := range set.Metrics {
			run.series = append(run.series, m.Help+" "+string(m.Type)+" "+seriesLine(m))
		}
	}
	for _, f := range report.Failures() {
		run.failures = append(run.failures, fmt.Sprintf("%s: %d failed, %d missing, logged %v: %v", f.Metric, f.Failures, f.Missing, f.Logged, f.First))
	}
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		// Each line but for its time, which is its first field.
		if _, rest, found := strings.Cut(line, `,"level":`); found {
			run.logged = append(run.logged, rest)
		}
	}
	return run
}

// csvDocument is data as the csv decoder once gave its rows, a list of maps
// or of lists (decode.CSVRows.Document), and other data as it is.
func csvDocument(data any) any {
	if rows, ok := data.(*decode.CSVRows); ok {
		return rows.Document()
	}
	return data
}

// csvRuleByRule runs the csv transform over decoded rows, and says whether
// its series are rule by rule: each rule's together, in the order of the
// rules.
func csvRuleByRule(t *testing.T, data any, c model.Collector) (ruleByRule bool, run csvTransformRun) {
	t.Helper()
	now := runCSVTransform(t, transformCSV, data, c)
	// Each series starts with the place of its rule: a stable sort by it
	// has each rule's series together, in the order they were in.
	sorted := slices.Clone(now.series)
	slices.SortStableFunc(sorted, func(a, b string) int {
		ruleA, _, _ := strings.Cut(a, " ")
		ruleB, _, _ := strings.Cut(b, " ")
		placeA, _ := strconv.Atoi(ruleA)
		placeB, _ := strconv.Atoi(ruleB)
		return placeA - placeB
	})
	return slices.Equal(now.series, sorted), now
}

// A csv collector's series are kept rule by rule: all the rows' series of
// the first rule, in the order of the rows, then those of the second, as
// the other transforms keep theirs and the text format wants them. They
// were kept row by row, a series of each rule for the first row and then
// for the second, which the text format has no place for: a metric's lines
// are one group there. A row a rule makes nothing of leaves no gap, and the
// failures are the same ones.
func TestCSVSeriesAreKeptRuleByRule(t *testing.T) {
	optional := false
	c := csvFixtureCollector(t, model.ResponseConfig{},
		model.MetricRule{Name: "host_cpu", Expression: "cpu", Labels: columns("host", "host")},
		model.MetricRule{Name: "host_mem", Expression: "mem", Required: &optional, Labels: columns("host", "host")},
		model.MetricRule{Name: "host_disk", Expression: "disk", Labels: columns("host", "host")},
	)
	result := transformCSVBody(t, c, "text/csv", []byte("host,cpu,mem,disk\nweb01,1,2,3\nweb02,4,,6\nweb03,x,8,9\nweb04,10,11,\n"))
	if result.err != nil {
		t.Fatal(result.err)
	}
	want := []string{
		`host_cpu{host="web01"} 1`, `host_cpu{host="web02"} 4`, `host_cpu{host="web04"} 10`,
		`host_mem{host="web01"} 2`, `host_mem{host="web03"} 8`, `host_mem{host="web04"} 11`,
		`host_disk{host="web01"} 3`, `host_disk{host="web02"} 6`, `host_disk{host="web03"} 9`,
	}
	if !slices.Equal(result.inOrder, want) {
		t.Errorf("series:\n%s\nwant\n%s", strings.Join(result.inOrder, "\n"), strings.Join(want, "\n"))
	}
	result.holds(t, want,
		`host_cpu: 1 failed, 0 missing, logged: value "x" is not a number; map text to numbers with value_map`,
		`host_disk: 1 failed, 1 missing, logged: CSV column "disk" is empty in row 4`,
	)
}

// The parts of the csv transform's room that the order of its series rests
// on, each on its own: a rule whose column no row has takes no room and
// makes no series; a rule whose column only later rows have, as a pre-script
// may leave them, has its series after the others'; rows more than the
// series limit has room for are read row by row, and fail at
// the limit or, when enough of them hold nothing, are answered; and without
// rows there are no series.
func TestCSVSeriesOfRulesWithoutRoomOfTheirOwn(t *testing.T) {
	optional := false
	rule := func(name, column string) model.MetricRule {
		return model.MetricRule{Name: name, Expression: column, Type: model.GaugeMetricType, ErrorMode: model.ErrorModeLog, Required: &optional, Labels: columns("row", "row")}
	}
	row := func(n int, cells ...string) any {
		out := map[string]any{"row": strconv.Itoa(n)}
		for i := 0; i < len(cells); i += 2 {
			out[cells[i]] = cells[i+1]
		}
		return out
	}
	for name, tc := range map[string]struct {
		rows  []any
		rules []model.MetricRule
		limit int
		want  []string
		err   string
	}{
		"a column no row has": {
			rows:  []any{row(1, "a", "1", "c", "3"), row(2, "a", "4", "c", "6")},
			rules: []model.MetricRule{rule("a", "a"), rule("b", "b"), rule("c", "c")},
			want:  []string{`a{row="1"} 1`, `a{row="2"} 4`, `c{row="1"} 3`, `c{row="2"} 6`},
		},
		"a column only later rows have": {
			rows:  []any{row(1, "a", "1", "c", "3"), row(2, "a", "4", "b", "5", "c", "6"), row(3, "b", "8", "c", "9")},
			rules: []model.MetricRule{rule("a", "a"), rule("b", "b"), rule("c", "c")},
			want:  []string{`a{row="1"} 1`, `a{row="2"} 4`, `c{row="1"} 3`, `c{row="2"} 6`, `c{row="3"} 9`, `b{row="2"} 5`, `b{row="3"} 8`},
		},
		"no column of the first row's": {
			rows:  []any{row(1), row(2, "a", "4", "b", "5")},
			rules: []model.MetricRule{rule("a", "a"), rule("b", "b")},
			want:  []string{`a{row="2"} 4`, `b{row="2"} 5`},
		},
		"more rows than the series limit has room for, some of them empty": {
			rows:  []any{row(1, "a", "1", "b", "2"), row(2, "a", "", "b", ""), row(3, "a", "5", "b", "")},
			rules: []model.MetricRule{rule("a", "a"), rule("b", "b")}, limit: 3,
			want: []string{`a{row="1"} 1`, `b{row="1"} 2`, `a{row="3"} 5`},
		},
		"more series than the series limit": {
			rows:  []any{row(1, "a", "1", "b", "2"), row(2, "a", "3", "b", "4")},
			rules: []model.MetricRule{rule("a", "a"), rule("b", "b")}, limit: 3,
			err: `metric count 4 exceeds limit 3; metric "a" made 2 of them, the most`,
		},
		"as many series as the series limit": {
			rows:  []any{row(1, "a", "1", "b", "2"), row(2, "a", "3", "b", "4")},
			rules: []model.MetricRule{rule("a", "a"), rule("b", "b")}, limit: 4,
			want: []string{`a{row="1"} 1`, `a{row="2"} 3`, `b{row="1"} 2`, `b{row="2"} 4`},
		},
		"no rows": {rules: []model.MetricRule{rule("a", "a"), rule("b", "b")}},
	} {
		c := model.Collector{Name: "room", Transform: model.TransformConfig{Type: "csv"}, Metrics: tc.rules, Limits: model.Limits{MaxMetrics: tc.limit}}
		_, run := csvRuleByRule(t, tc.rows, c)
		var got []string
		for _, line := range run.series {
			// The sample line, after the rule's place and the type.
			if parts := strings.SplitN(line, " ", 3); len(parts) == 3 {
				got = append(got, parts[2])
			}
		}
		if run.err != tc.err || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, error %q; want %q, error %q", name, got, run.err, tc.want, tc.err)
		}
	}
}

// What is found in the finished set of a csv collector is found in the
// order its series are kept in, rule by rule, not in the order of the rows
// as the rules' own failures are: of two rules that each have a series twice,
// validation names the first rule's metric, though the second rule's pair is
// complete a row earlier; and of two rules that each have a label value that
// is not UTF-8, the warning's first metric is the first rule's, though the
// second rule's value is on an earlier row.
func TestCSVFinishedSetIsCheckedRuleByRule(t *testing.T) {
	c := csvFixtureCollector(t, model.ResponseConfig{},
		model.MetricRule{Name: "m_a", Expression: "a", Labels: columns("l", "la")},
		model.MetricRule{Name: "m_b", Expression: "b", Labels: columns("l", "lb")},
	)
	set, err := runBody(t, c, "text/csv", "la,lb,a,b\nx,p,1,1\ny,p,2,2\nx,q,3,3\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := set.Validate(c.Limits); err == nil || err.Error() != `duplicate metric series "m_a" with labels l="x"` {
		t.Errorf("validation: %v, want the first rule's duplicate series", err)
	}
	r := &fetch.HTTPResponse{StatusCode: http.StatusOK, Body: []byte("la,lb,a,b\nok,bad\xff,1,2\nbad\xfe,ok,3,4\n"), Headers: http.Header{"Content-Type": {"text/csv; charset=utf-8"}}}
	d, err := decode.Decode(r, &c)
	if err != nil {
		t.Fatal(err)
	}
	ctx, report := WithRuleReport(t.Context())
	if _, err := Transform(ctx, d, r, &c, "python3"); err != nil {
		t.Fatal(err)
	}
	if repaired, first := report.UTF8Repairs(); repaired != 2 || first != "m_a" {
		t.Errorf("%d values repaired, the first of %q; want 2 and the first rule's m_a", repaired, first)
	}
}
