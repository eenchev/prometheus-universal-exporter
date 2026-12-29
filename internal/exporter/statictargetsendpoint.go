package exporter

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The static targets endpoint, --web.static-targets-path, serves the latest
// result of every static target together, for Prometheus to scrape like any
// other exporter's metrics. Each target is scraped on its own interval
// (statictargetschedule.go). A scrape of the endpoint only reads what the last
// scrape of each target left. The targets are never contacted on Prometheus's
// schedule, and a slow target never slows the endpoint.
//
// A target's result is its metrics with the target's labels, or the last good
// result marked stale under cache.stale_if_error. It also has its health
// metrics: http_exporter_target_up,
// http_exporter_target_scrape_duration_seconds and
// http_exporter_target_last_success_timestamp_seconds, and, of a collector
// whose scrape may read only a part, http_exporter_target_partial.
// Every series carries static_target, the target's name. The targets share
// one endpoint, and the same metric from two targets must stay two series. A
// target not scraped yet is absent. A target removed from the file is dropped
// with the reload. ?targets= narrows a read to the targets it names
// (requestedStaticTargets). The results are held in a compact form
// (staticstore.go), from which each read is merged and written, piece by
// piece (staticview.go).

// DefaultStaticTargetsPath is where the static targets are served unless
// --web.static-targets-path says otherwise.
const DefaultStaticTargetsPath = "/static-targets"

// StaticTargetsPath checks --web.static-targets-path as SelfMetricsPath checks
// its path, and that neither it nor the status page's path beside it
// (staticTargetsStatusEndpoint) is the self-metrics path, selfMetricsPath.
func StaticTargetsPath(path, selfMetricsPath string) (string, error) {
	path, err := endpointPath("--web.static-targets-path", path, "/static-targets")
	if err != nil {
		return "", err
	}
	if path == selfMetricsPath {
		return "", fmt.Errorf("--web.static-targets-path %q is also --web.self-metrics-path; the two endpoints need paths of their own", path)
	}
	// The status page is served beside the endpoint (statictargetstatus.go).
	if status := path + staticTargetsStatusSuffix; status == selfMetricsPath {
		return "", fmt.Errorf("--web.self-metrics-path %q is where the static targets' status page is served with --web.static-targets-path %q; the two endpoints need paths of their own", status, path)
	}
	return path, nil
}

// SetStaticTargetsPath serves the static targets at path, which
// StaticTargetsPath has checked.
func (s *Server) SetStaticTargetsPath(path string) { s.staticTargetsPath = path }

// staticTargetsEndpoint is the path the static targets are served at.
func (s *Server) staticTargetsEndpoint() string {
	if s.staticTargetsPath == "" {
		return DefaultStaticTargetsPath
	}
	return s.staticTargetsPath
}

// publishStaticResult records set as target's latest result for the endpoint,
// and queues it for OTLP when the target is exported that way. Its data came
// from the target at fetched. Its http_exporter_result_age_seconds is worked
// out again at every read of the endpoint, so it gives the data's age when
// Prometheus reads it, not when the scrape made it. fetched is zero for a
// result without that series. at is when the result was scraped, for its
// points over OTLP (scrapeTime).
//
// Over OTLP every series carries static_target too, as on the endpoint. Two
// targets of one collector, without labels or an OTLP identity of their own,
// arrive under the same resource with the same series. Without the label, the
// later target's values would replace the earlier's in the pending export.
//
// read is the configuration in which the scrape read the target and its
// collector. While the scrape was in flight, a reload may have removed the
// target, changed it or its collector, or removed either and brought it back.
// The result then goes nowhere, OTLP included (targetStands). If published,
// it would stand for a target with another definition. Where that target's
// own first scrape had ended sooner, it would replace that result until the
// next turn. The check is made under the lock the result is stored under,
// which is also the lock the followed configuration is replaced under
// (storeFollowed). So a scrape that read what a reload retired stores before
// any scrape that read what the reload put in force has begun, or not at all.
//
// The slice of set's series is publishStaticResult's from the call on, which
// labels them in it: no one else may hold it.
func (s *Server) publishStaticResult(read configRead, target model.StaticTarget, identity otlpResourceIdentity, set model.MetricSet, fetched time.Time, at scrapeTime) {
	// The target is in force by name too: a reload not yet followed has
	// removed it.
	if !s.staticTargetInForce(target.Name) {
		return
	}
	// The result is stored in a form of its own, already labelled with the
	// target (staticstore.go). It never changes after this: readers share it.
	stored := storeStaticResult(target.Name, target.Labels, &set, fetched)
	s.staticMu.Lock()
	if !read.targetStands(target.Collector, target.Name) {
		s.staticMu.Unlock()
		return
	}
	if s.staticResults == nil {
		s.staticResults = map[string]*storedResult{}
	}
	s.staticResults[target.Name] = stored
	s.staticMu.Unlock()
	if target.ExportViaOTLP {
		labelStaticTarget(set.Metrics, target.Name)
		s.queueOTLPResource(withoutResourceLabels(set, target), identity, at)
	}
}

// staticTargetInForce reports whether a target of that name is in force: one
// of the static target file the manager holds when asked, whether or not that
// file is followed yet. When the file in force is the followed file, the name
// is looked up where the followed file's names were noted
// (followedConfig.targetNames). It is that file except between a reload that
// puts another file in force and the following of that reload, which the
// reload makes at once. Every scrape asks this when it ends, and scanning the
// targets for it made a scrape take as long as the file is large. For a file
// not followed, the targets are scanned as before.
func (s *Server) staticTargetInForce(name string) bool {
	file := s.manager.StaticTargetFile()
	if names, noted := s.followed.Load().targetNames(file); noted {
		_, named := names[name]
		return named
	}
	return staticTargetNamedByScan(file, name)
}

// staticTargetNamedByScan reports whether file has a target named name, by
// going through its targets: what the names noted for a file followed say
// without going through them.
func staticTargetNamedByScan(file *model.StaticTargetFile, name string) bool {
	targetsScanned()
	targets := staticTargetsOf(file)
	for i := range targets {
		if targets[i].Name == name {
			return true
		}
	}
	return false
}

// staticTargetNamesByScan is the names the targets of file have, noted by
// going through them, for a read that asks about several names of a file
// that is not followed.
func staticTargetNamesByScan(file *model.StaticTargetFile) map[string]bool {
	targetsScanned()
	known := map[string]bool{}
	targets := staticTargetsOf(file)
	for i := range targets {
		known[targets[i].Name] = true
	}
	return known
}

// withStaticTargetLabel is set with every series labelled static_target, the
// target's name, over any label of that name the series had, as the endpoint
// labels it (mergeStaticTargets). set itself is left alone. Series with the
// same labels share one map (model.SharedLabels), so none may be changed.
func withStaticTargetLabel(set model.MetricSet, name string) model.MetricSet {
	set.Metrics = slices.Clone(set.Metrics)
	labelStaticTarget(set.Metrics, name)
	return set
}

// labelStaticTarget is withStaticTargetLabel for series whose slice is the
// caller's own: they are labelled in place, each given another label map.
func labelStaticTarget(metrics []model.Metric, name string) {
	var labels model.SharedLabels
	for i := range metrics {
		metrics[i].Labels = labels.With(metrics[i].Labels, config.StaticTargetLabel, name)
	}
}

// storedStaticResults returns the latest result of each target of file, by
// name. It forgets the results of targets no longer in force.
func (s *Server) storedStaticResults(file *model.StaticTargetFile) []*storedResult {
	targets := staticTargetsOf(file)
	current := make(map[string]bool, len(targets))
	out := make([]*storedResult, 0, len(targets))
	s.staticMu.Lock()
	for i := range targets {
		name := targets[i].Name
		current[name] = true
		if result, ok := s.staticResults[name]; ok {
			out = append(out, result)
		}
	}
	// Only the file in force says which targets are gone: one a reload has
	// just replaced would forget the result of a target it added, published
	// since.
	if file == s.manager.StaticTargetFile() {
		for name := range s.staticResults {
			if !current[name] {
				delete(s.staticResults, name)
			}
		}
		for name := range s.staticLastSuccess {
			if !current[name] {
				delete(s.staticLastSuccess, name)
			}
		}
		for name := range s.staticStatus {
			if !current[name] {
				delete(s.staticStatus, name)
			}
		}
	}
	s.staticMu.Unlock()
	slices.SortFunc(out, func(a, b *storedResult) int { return strings.Compare(a.name, b.name) })
	return out
}

// currentStaticView returns the view of the results in force. Reads make
// theirs one after the other, so what one logs of the clashes, and settles,
// is of results no older than the read's before it.
func (s *Server) currentStaticView() *staticView {
	s.staticViewMu.Lock()
	defer s.staticViewMu.Unlock()
	return s.mergeStaticTargets(s.storedStaticResults(s.manager.StaticTargetFile()))
}

// errFamilyTypeClash is a target's family whose type another target's family
// of the same name already has otherwise.
var errFamilyTypeClash = errors.New("another static target exports this metric with a different type")

// errFamilyNameClash is a target's family whose name matches a series of
// another target's histogram or summary, or the reverse. A histogram x is
// written as x_bucket, x_sum and x_count, and a summary x as x, x_sum and
// x_count. So a gauge x_sum of another target would be a second family with a
// name the first already writes, which no parser accepts. One target's result
// cannot hold both (model.MetricSet.Validate), but two targets' results can.
var errFamilyNameClash = errors.New("another static target exports a histogram or summary whose series have this metric's name")

// derivedSeriesNames are the names a family of name and typ is written
// under, beside its own: those of a histogram's or a summary's series.
func derivedSeriesNames(name string, typ model.MetricType) []string {
	switch typ {
	case model.HistogramMetricType:
		return []string{name + "_bucket", name + "_sum", name + "_count"}
	case model.SummaryMetricType:
		return []string{name + "_sum", name + "_count"}
	}
	return nil
}

func (s *Server) staticTargetsHandler(w http.ResponseWriter, r *http.Request) {
	if !readOnly(w, r, "use GET or HEAD to read the static targets") {
		return
	}
	// ?debug=<name> scrapes one target and reports the trip, as a debug
	// probe does (probedebug.go).
	if values, debug := r.URL.Query()[probeDebugParam]; debug {
		if !s.debugServes(debugKindStatic) {
			http.Error(w, s.debugReportsRefused(), http.StatusForbidden)
			return
		}
		name := strings.TrimSpace(values[len(values)-1])
		if len(values) != 1 || name == "" || r.URL.Query().Has(staticTargetsParam) {
			s.countDebugRun(debugKindStatic, debugInvalid)
			http.Error(w, "the debug parameter takes the name of one static target, and no targets parameter", http.StatusBadRequest)
			return
		}
		s.serveStaticTargetDebug(w, r, name)
		return
	}
	names, err := s.requestedStaticTargets(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Every target is merged, whether the read is filtered or not. So which
	// family keeps its type in a clash, and what is logged about it, does
	// not depend on which targets a read asked for. A filtered read serves
	// exactly the named targets' part of an unfiltered read.
	view := s.currentStaticView()
	if names != nil {
		view = view.only(names)
	}
	view.write(w, r, time.Now())
}

// staticTargetsParam is the query parameter that narrows the endpoint to some
// targets: ?targets=eu,us, or repeated, ?targets=eu&targets=us, which is how
// Prometheus renders a scrape config's params list.
const staticTargetsParam = "targets"

// requestedStaticTargets reads the targets parameter. It returns nil when
// there is none, so every target is served, and otherwise the names it gives.
// A name that no target in force has is refused rather than served as
// nothing, so a misspelt or removed target fails the scrape where it can be
// seen. A parameter that names no target at all is refused too.
func (s *Server) requestedStaticTargets(query url.Values) (map[string]bool, error) {
	values, given := query[staticTargetsParam]
	if !given {
		return nil, nil
	}
	names := map[string]bool{}
	for _, value := range values {
		for name := range strings.SplitSeq(value, ",") {
			if name = strings.TrimSpace(name); name != "" {
				names[name] = true
			}
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the %s parameter names no static target; give one or more names, separated by commas, or leave it out to read every target", staticTargetsParam)
	}
	// Every name is looked up in one file, the one in force now, where the
	// followed file's names were noted (followedConfig.targetNames). A read
	// that names a few targets then costs in proportion to the names, not to
	// the file's size. Only for a file not followed yet are its targets
	// scanned, once for the read, as they were before for every read.
	file := s.manager.StaticTargetFile()
	noted, kept := s.followed.Load().targetNames(file)
	var known map[string]bool
	if !kept {
		known = staticTargetNamesByScan(file)
	}
	var unknown []string
	for name := range names {
		named := known[name]
		if kept {
			_, named = noted[name]
		}
		if !named {
			unknown = append(unknown, strconv.Quote(name))
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("no static target is named %s", strings.Join(unknown, ", "))
	}
	return names, nil
}

// staticClash is a target's metric left out of the endpoint for its type.
type staticClash struct{ target, metric string }

// settleStaticClashes ends the clashes of the previous read that this read,
// with results, no longer has. A clash whose target is still served is logged
// as back on the endpoint, the way a failure that stopped is logged as
// recovered. A clash whose target is gone is forgotten silently, since nothing
// was fixed. Without this, a clash that went away was never reported as gone,
// and one that came back within the failure log's memory looked like the old
// one continuing.
func (s *Server) settleStaticClashes(clashes map[subjectKey]staticClash, results []*storedResult) {
	served := make(map[string]bool, len(results))
	for _, result := range results {
		served[result.name] = true
	}
	s.staticClashMu.Lock()
	previous := s.staticClashes
	s.staticClashes = clashes
	s.staticClashMu.Unlock()
	for key, clash := range previous {
		if _, still := clashes[key]; still {
			continue
		}
		if !served[clash.target] {
			s.failures.forget(key)
			continue
		}
		s.failures.recovered(s.logger, key, "static target metric back on the static targets endpoint", "target", clash.target, "metric", model.ShownName(clash.metric))
	}
}

// staticTargetCountMetrics are the self-metrics counting the static targets:
// all of them, and those also exported over OTLP.
func (s *Server) staticTargetCountMetrics() []model.Metric {
	targets := s.manager.StaticTargets()
	viaOTLP := 0
	for _, target := range targets {
		if target.ExportViaOTLP {
			viaOTLP++
		}
	}
	return []model.Metric{
		ownMetric("http_exporter_static_targets", model.GaugeMetricType, float64(len(targets)), nil),
		ownMetric("http_exporter_static_targets_exported_via_otlp", model.GaugeMetricType, float64(viaOTLP), nil),
	}
}

// recordStaticTargetOutcome notes a scrape of target at now, with the outcome
// status gives. It returns when the target last succeeded: now for a success,
// else the earlier success, or zero if there was none. stands reports whether
// the target and its collector are still those the scrape read, as read says
// (targetStands). When they are not, nothing is noted, because the scrape is
// not one of the target now under the name.
func (s *Server) recordStaticTargetOutcome(read configRead, target model.StaticTarget, status staticScrapeStatus, now time.Time) (lastSuccess time.Time, stands bool) {
	ok := status.ok
	s.staticMu.Lock()
	defer s.staticMu.Unlock()
	if !read.targetStands(target.Collector, target.Name) {
		return time.Time{}, false
	}
	if s.staticLastSuccess == nil {
		s.staticLastSuccess = map[string]time.Time{}
	}
	if ok {
		s.staticLastSuccess[target.Name] = now
	}
	s.noteStaticStatusLocked(target.Name, status)
	return s.staticLastSuccess[target.Name], true
}

// unixSeconds is t as Unix seconds, 0 for the zero time, which would otherwise
// read as a moment in year 1.
func unixSeconds(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(t.UnixNano()) / 1e9
}
