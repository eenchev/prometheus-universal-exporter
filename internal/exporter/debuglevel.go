package exporter

import (
	"sync/atomic"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// Debugging collectors is one feature with three levels, web.ui.debug:
//
//   - edit adds the playground to the Collectors page, where a collector (one
//     written on the page, or one of the configuration in force by name) is
//     run on a pasted response. Nothing is fetched, so nothing a target answers is
//     ever shown;
//   - full adds what shows a target's answer: the page fetching a target
//     through a configured collector, or scraping a static target,
//     /probe?...&debug=true and /static-targets?debug=<name>;
//   - dangerous lifts what full keeps the playground from for the server's
//     sake (below).
//
// Every run is made by one engine (runDebug, probedebug.go) and reported in
// one structure (debugReport), written as text for the two URLs and as JSON
// for the page (debugpage.go). Off, the default, serves none of it.

// DebugLevel is the level of web.ui.debug.
type DebugLevel uint8

// The levels of web.ui.debug.
const (
	DebugOff DebugLevel = iota
	DebugEdit
	DebugFull
	DebugDangerous
)

var debugLevelNames = [...]string{DebugOff: model.DebugLevelOff, DebugEdit: model.DebugLevelEdit, DebugFull: model.DebugLevelFull, DebugDangerous: model.DebugLevelDangerous}

func (l DebugLevel) String() string { return debugLevelNames[l] }

// debugLevelOf is the level a loaded web.ui.debug names. Any other text,
// which a loaded configuration never has, is off.
func debugLevelOf(name string) DebugLevel {
	for level, known := range debugLevelNames {
		if name == known {
			return DebugLevel(level) //nolint:gosec // an index of debugLevelNames
		}
	}
	return DebugOff
}

// web.ui.debug: dangerous lifts what the playground (a collector
// written on the Collectors page) is refused for the server's sake:
//   - it may run Python, a python transform or a pre_script, in the workers
//     a configured collector's scripts run in, bounded by the same limits;
//   - it may name the server's files: any request key ending in _file or
//     _files and a login;
//   - it may make its own request, through its own request block, as a
//     configured collector's probe does, with the target policy and the
//     credentials it writes itself.
//
// That last one is what makes its files of any use: a localfile playground
// reads a file under the root it names, and a credential or TLS file is read
// for the request it is sent with. A pasted response still makes no request.
// Whoever can open the page can then run code on the server, in the workers'
// sandbox, which is no wall against a script written to get out. They can
// also read any file the exporter's user can through a request, and reach any
// host the exporter can. So it is for a debugging session on one's own
// machine, never a shared deployment. ${NAME} references stay unexpanded even
// so: the environment is where a deployment keeps its secrets, and nothing
// written on the page needs them, since it can name a file instead.

// DebugDangerousWarning is what the exporter logs at warn when it starts
// with web.ui.debug: dangerous.
const DebugDangerousWarning = "web.ui.debug: dangerous is on: the Collectors page's playground runs Python and reads the server's files with the exporter's permissions, and makes its own requests to any target it names; never use it on a shared deployment"

// playgroundUnbound reports whether the playground runs with
// web.ui.debug: dangerous's freedoms.
func (s *Server) playgroundUnbound() bool { return s.debugLevel() == DebugDangerous }

// debugKind is what asked for a run: a debug probe, a debug scrape of a
// static target, or the Collectors page.
type debugKind uint8

const (
	debugKindProbe debugKind = iota
	debugKindStatic
	debugKindPage
)

var debugKindNames = [...]string{debugKindProbe: "probe", debugKindStatic: "static", debugKindPage: "page"}

func (k debugKind) String() string { return debugKindNames[k] }

// debugResult is how a run ended: it went through whole; it ran, or was
// taken and could not run, and did not; or it was refused before it ran.
type debugResult uint8

const (
	debugSuccess debugResult = iota
	debugFailure
	debugInvalid
)

var debugResultNames = [...]string{debugSuccess: "success", debugFailure: "failure", debugInvalid: "invalid"}

// result is how the run reported ended.
func (r *debugReport) result() debugResult {
	if r.ok {
		return debugSuccess
	}
	return debugFailure
}

// debugRuns counts the runs by kind and result, for
// http_exporter_debug_runs_total.
type debugRuns [len(debugKindNames)][len(debugResultNames)]atomic.Uint64

// countDebugRun counts a run of kind that ended as result.
func (s *Server) countDebugRun(kind debugKind, result debugResult) {
	s.debugRunCounts[kind][result].Add(1)
}

// debugRunMetrics is http_exporter_debug_runs_total, by kind and result,
// from 0, and nothing with debugging off. A kind the level does not serve
// is not there: at edit, the page alone.
func (s *Server) debugRunMetrics() []model.Metric {
	if s.debugLevel() == DebugOff {
		return nil
	}
	name := "http_exporter_debug_runs_total"
	var out []model.Metric
	for kind := range debugKindNames {
		if !s.debugServes(debugKind(kind)) {
			continue
		}
		for result := range debugResultNames {
			out = append(out, ownMetric(name, model.CounterMetricType, float64(s.debugRunCounts[kind][result].Load()), map[string]string{"kind": debugKindNames[kind], "result": debugResultNames[result]}))
		}
	}
	return out
}

// debugServes reports whether the level serves runs of kind.
func (s *Server) debugServes(kind debugKind) bool {
	if kind == debugKindPage {
		return s.debugLevel() != DebugOff
	}
	return s.debugLevel() >= DebugFull
}

// debugReportsRefused is the refusal of a debug probe or debug scrape below
// web.ui.debug: full: they show what a target answered.
func (s *Server) debugReportsRefused() string {
	refusal := "debug reports of probes and static targets show what a target answered, and need web.ui.debug: full in the configuration, with the pages on, to allow /probe?debug=true and /static-targets?debug=<name>"
	if s.debugLevel() == DebugEdit {
		refusal += "; at edit the Collectors page runs collectors on pasted responses only"
	}
	return refusal
}

// debugPageRunLine is the second line of a report of the Collectors page's run,
// after what it would have answered.
const debugPageRunLine = "A debug run puts nothing in force, skips the response cache, shares no trip, records no self-metric but http_exporter_debug_runs_total and exports nothing over OTLP.\n"
