package exporter

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// staticView is the static targets' results put into one exposition: for
// each family, in the order the families first appear, where each target's
// series of it are. It holds none of the series, so one is made for every
// read of the endpoint, and an answer is written from it piece by piece. An
// answer of tens of thousands of targets is hundreds of megabytes of text,
// which is never in memory as a whole.
type staticView struct {
	families []*staticFamily
	// utf8Names says a result has a name that is not classic.
	utf8Names bool
}

type staticFamily struct {
	name string
	typ  model.MetricType
	runs []storedRun
}

// storedRun is the series of one family of a result.
type storedRun struct {
	result *storedResult
	family int
}

func (r storedRun) stored() *storedFamily { return &r.result.families[r.family] }

// mergeStaticTargets puts the targets' results into one exposition. Each
// family's series are together, as the text format requires, in the order the
// families first appear. If a target exports a family with another type than
// an earlier target, the family is left out for that target and logged, since
// one family cannot have two types. The same holds for a family named like a
// series of an earlier target's histogram or summary, and for a histogram or
// summary with a series named like an earlier target's family
// (errFamilyNameClash). The rest of both targets is served.
func (s *Server) mergeStaticTargets(results []*storedResult) *staticView {
	clashes := map[subjectKey]staticClash{}
	view := &staticView{}
	families := map[string]*staticFamily{}
	// derived is, for the name of every series of a histogram or summary
	// on the endpoint, the family it is a series of.
	derived := map[string]string{}
	// A name can be as long as its collector's
	// limits.max_metric_name_length allows, and the operator may raise that.
	// So the lines show it the way an error shows a name (model.ShownName).
	// The clash is remembered under the whole name, so two names that start
	// alike are two clashes.
	leftOut := func(target string, f familyInfo, clash error, attrs ...any) {
		key := staticClashKey(target, f.name)
		clashes[key] = staticClash{target: target, metric: f.name}
		s.failures.failed(s.logger, slog.LevelWarn, key,
			"static target metric left out of the static targets endpoint", "exposition", clash,
			append([]any{"target", target, "metric", model.ShownName(f.name), "type", string(f.typ)}, attrs...)...)
	}
	for _, result := range results {
		view.utf8Names = view.utf8Names || result.utf8Names
		for i := range result.families {
			info := result.families[i].info.Value()
			f := families[info.name]
			if f == nil {
				// A family new to the endpoint: its name, and the names
				// of its series, must be nobody else's.
				if owner, taken := derived[info.name]; taken {
					leftOut(result.name, info, errFamilyNameClash, "clashes_with", model.ShownName(owner), "type_in_use", string(families[owner].typ))
					continue
				}
				clash := ""
				for _, name := range derivedSeriesNames(info.name, info.typ) {
					if _, taken := families[name]; taken {
						clash = name
						break
					}
				}
				if clash != "" {
					leftOut(result.name, info, errFamilyNameClash, "clashes_with", model.ShownName(clash), "type_in_use", string(families[clash].typ))
					continue
				}
				f = &staticFamily{name: info.name, typ: info.typ}
				families[info.name] = f
				view.families = append(view.families, f)
				for _, name := range derivedSeriesNames(info.name, info.typ) {
					derived[name] = info.name
				}
			}
			if f.typ != info.typ {
				leftOut(result.name, info, errFamilyTypeClash, "type_in_use", string(f.typ))
				continue
			}
			f.runs = append(f.runs, storedRun{result: result, family: i})
		}
	}
	s.settleStaticClashes(clashes, results)
	return view
}

// only is the part of the view that is of the targets named.
func (v *staticView) only(names map[string]bool) *staticView {
	out := &staticView{utf8Names: v.utf8Names}
	for _, f := range v.families {
		kept := &staticFamily{name: f.name, typ: f.typ}
		for _, run := range f.runs {
			if names[run.result.name] {
				kept.runs = append(kept.runs, run)
			}
		}
		if len(kept.runs) > 0 {
			out.families = append(out.families, kept)
		}
	}
	return out
}

// metricSet is the view's series.
func (v *staticView) metricSet(now time.Time) model.MetricSet {
	var set model.MetricSet
	for _, f := range v.families {
		for _, run := range f.runs {
			set.Metrics = run.result.appendMetrics(set.Metrics, run.family, now)
		}
	}
	return set
}

// staticAnswerPiece is about how much of an answer is written at a time.
const staticAnswerPiece = 64 << 10

// write answers r with the view's series, each data's age as of now, in the
// format its Accept header prefers, as writeMetricSet would answer it with
// metricSet.
func (v *staticView) write(w http.ResponseWriter, r *http.Request, now time.Time) {
	if v.utf8Names {
		// Two names may be one once they are escaped as the reader asks
		// (nameescaping.go), so the answer is not written family by family.
		set := v.metricSet(now)
		writeMetricSet(w, r, &set, true)
		return
	}
	format := negotiateFormat(r.Header.Get("Accept"))
	format.escaping = ""
	w.Header().Set("Content-Type", format.contentType())
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Add("Vary", "Accept")
	pooled := expositionBuffers.Get().(*[]byte)
	a := staticAnswer{w: w, b: (*pooled)[:0], now: now}
	if format.openMetrics {
		a.openMetrics(v)
	} else {
		a.text(v)
	}
	if a.err == nil {
		_, _ = w.Write(a.b) //nolint:gosec // G705: text/plain with nosniff, never rendered as HTML
	}
	if cap(a.b) <= maxPooledExposition {
		*pooled = a.b[:0]
		expositionBuffers.Put(pooled)
	}
}

// staticAnswer is an answer being written: b is what is still to go to w, and
// err why nothing more can.
type staticAnswer struct {
	w   http.ResponseWriter
	b   []byte
	err error
	e   expositionWriter
	now time.Time
}

// sent writes what there is once it is a piece, and reports whether there is
// a client to go on for.
func (a *staticAnswer) sent() bool {
	if len(a.b) >= staticAnswerPiece && a.err == nil {
		_, a.err = a.w.Write(a.b) //nolint:gosec // G705: text/plain with nosniff, never rendered as HTML
		a.b = a.b[:0]
	}
	return a.err == nil
}

// series calls write with each series of the run, its labels being those the
// answer's expositionWriter writes, until the client is gone.
func (a *staticAnswer) series(run storedRun, write func(m model.Metric)) bool {
	stored := run.stored()
	info := stored.info.Value()
	for i := run.result.start(run.family); i < stored.end; i++ {
		a.e.pairs = run.result.labels(a.e.pairs, i)
		write(run.result.metric(&info, i, a.now))
		if !a.sent() {
			return false
		}
	}
	return true
}

func (a *staticAnswer) text(v *staticView) {
	write := func(m model.Metric) { a.b = a.e.appendSeries(a.b, m) }
	for _, f := range v.families {
		first := f.runs[0].stored().info.Value()
		a.b = a.e.appendFamilyLines(a.b, model.Metric{Name: first.name, Help: first.help, Type: first.typ})
		for _, run := range f.runs {
			if !a.series(run, write) {
				return
			}
		}
	}
}

func (a *staticAnswer) openMetrics(v *staticView) {
	// The plan is made of the runs, numbered through the families, as a
	// metric set's is of its series.
	var (
		runs  []storedRun
		order = make([]*textFamily, 0, len(v.families))
	)
	for _, f := range v.families {
		first := f.runs[0].stored().info.Value()
		of := newTextFamily(first.name, first.typ, first.help, first.openMetricsInfo)
		for _, run := range f.runs {
			stored := run.stored()
			info := stored.info.Value()
			of.add(len(runs), info.openMetricsInfo, stored.unfit, stored.offKind)
			runs = append(runs, run)
		}
		order = append(order, of)
	}
	hasLine := func(run int, kind omPartKind) bool {
		r := runs[run]
		info := r.stored().info.Value()
		for i := r.result.start(r.family); i < r.stored().end; i++ {
			if hasOpenMetricsLine(r.result.metric(&info, i, a.now), kind) {
				return true
			}
		}
		return false
	}
	for _, f := range planOpenMetricsFamilies(order, hasLine) {
		a.b = a.e.appendOpenMetricsFamilyLines(a.b, f)
		for _, p := range f.parts {
			if !a.series(runs[p.index], func(m model.Metric) {
				if hasOpenMetricsLine(m, p.kind) {
					a.b = a.e.appendOpenMetricsPart(a.b, f, p.kind, m)
				}
			}) {
				return
			}
		}
	}
	a.b = append(a.b, openMetricsEnd...)
}
