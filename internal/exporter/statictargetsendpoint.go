package exporter

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
// (requestedStaticTargets). The merge of the results is kept until a scrape
// publishes a result or a reload changes the targets (currentStaticView), so
// reads between two scrapes only write it.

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
	// The series are stored already labelled with the target, as the
	// endpoint and OTLP serve them. A read of the endpoint then only merges
	// and writes, and labelling happens once per scrape, not once per read.
	// The stored series never change after this: readers share them.
	labelled := set
	labelStaticTarget(labelled.Metrics, target.Name)
	s.staticMu.Lock()
	if !read.targetStands(target.Collector, target.Name) {
		s.staticMu.Unlock()
		return
	}
	if s.staticResults == nil {
		s.staticResults = map[string]model.MetricSet{}
		s.staticFetched = map[string]time.Time{}
	}
	s.staticResults[target.Name] = labelled
	s.staticGeneration++
	if fetched.IsZero() {
		delete(s.staticFetched, target.Name)
	} else {
		s.staticFetched[target.Name] = fetched
	}
	s.staticMu.Unlock()
	if target.ExportViaOTLP {
		s.queueOTLPResource(withoutResourceLabels(labelled, target), identity, at)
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
// name, with the generation of those results. It forgets the results of
// targets no longer in force. Each result's data is aged as of now. With a
// zero now it is left as stored, for the endpoint's view, which ages it at
// every read.
func (s *Server) storedStaticResults(file *model.StaticTargetFile, now time.Time) ([]namedSet, uint64) {
	var targets []model.StaticTarget
	if file != nil {
		targets = file.Targets
	}
	current := make(map[string]bool, len(targets))
	var out []namedSet
	s.staticMu.Lock()
	generation := s.staticGeneration
	for _, target := range targets {
		current[target.Name] = true
		if set, ok := s.staticResults[target.Name]; ok {
			if fetched, aged := s.staticFetched[target.Name]; aged && !now.IsZero() {
				set = withResultAge(set, now.Sub(fetched))
			}
			out = append(out, namedSet{name: target.Name, set: set, labelled: true})
		}
	}
	// Only the file in force says which targets are gone: one a reload has
	// just replaced would forget the result of a target it added, published
	// since.
	if file == s.manager.StaticTargetFile() {
		for name := range s.staticResults {
			if !current[name] {
				delete(s.staticResults, name)
				delete(s.staticFetched, name)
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
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, generation
}

// staticTargetsView is the endpoint's merge of the targets' results. It is
// kept until a scrape publishes a result or a reload changes the targets, so
// a read between two scrapes does not merge again and mostly does not render
// again. merged holds the series as stored. aged holds the series whose value
// is the data's age, set at each read. rendered and renderedOM are the
// exposition of merged, in the text format and in OpenMetrics, when merged
// has no such series. They are served as they are to unfiltered reads. Each
// is written at the first read that asks for its format (rendering): one
// Prometheus reads one format, and with many targets each is tens of
// megabytes and seconds of work.
type staticTargetsView struct {
	generation uint64
	file       *model.StaticTargetFile
	merged     model.MetricSet
	aged       []agedSeries
	textOnce   sync.Once
	rendered   []byte
	omOnce     sync.Once
	renderedOM []byte
	// utf8Names says merged holds a name that is not classic, of a
	// collector that keeps or kept UTF-8 names: it is then written for each
	// read as the reader asks (nameescaping.go), not rendered ahead.
	utf8Names bool
}

// agedSeries is a series of the view whose value is its target's data's age.
type agedSeries struct {
	index  int
	target string
}

// currentStaticView returns the view of the results in force, merging them
// again only when they changed since the last one. Reads wait for a merge in
// progress rather than merging too, so a clash is logged once per change.
func (s *Server) currentStaticView() *staticTargetsView {
	// The file is read once the view is this read's to build, so a read
	// that waited for another's does not build from a file replaced since.
	s.staticViewMu.Lock()
	defer s.staticViewMu.Unlock()
	file := s.manager.StaticTargetFile()
	s.staticMu.Lock()
	generation := s.staticGeneration
	s.staticMu.Unlock()
	if v := s.staticView; v != nil && v.generation == generation && v.file == file {
		return v
	}
	results, generation := s.storedStaticResults(file, time.Time{})
	v := &staticTargetsView{generation: generation, file: file, merged: s.mergeStaticTargets(results)}
	for i, m := range v.merged.Metrics {
		if m.Name == resultAgeMetric {
			v.aged = append(v.aged, agedSeries{index: i, target: m.Labels[config.StaticTargetLabel]})
		}
	}
	// An answer with a non-classic name is written as each reader's Accept
	// asks (nameescaping.go), so it is not rendered ahead. The stored
	// results decide this, not the configuration in force: a reload that
	// takes a collector off utf8 keeps its targets' results, UTF-8 names
	// and all, until they are scraped again.
	v.utf8Names = hasUTF8Names(&v.merged)
	s.staticView = v
	return v
}

// keepsRendering reports whether the view's exposition is the same for every
// unfiltered read of a format, so that it is written once and kept.
func (v *staticTargetsView) keepsRendering() bool { return len(v.aged) == 0 && !v.utf8Names }

// rendering is the view's exposition in OpenMetrics or in the text format,
// written at the first read that asks for it; a read that comes meanwhile
// waits for it. It is for a view that keepsRendering. The buffer is made as
// large as the last view's exposition was, and a little more: growing it to
// tens of megabytes would copy it, and leave garbage, several times over.
func (v *staticTargetsView) rendering(s *Server, openMetrics bool) []byte {
	if openMetrics {
		v.omOnce.Do(func() {
			var e expositionWriter
			v.renderedOM = e.appendOpenMetrics(sizedAsBefore(&s.staticSizeOM), &v.merged)
			s.staticSizeOM.Store(int64(len(v.renderedOM)))
		})
		return v.renderedOM
	}
	v.textOnce.Do(func() {
		v.rendered = appendMetricSet(sizedAsBefore(&s.staticSizeText), &v.merged)
		s.staticSizeText.Store(int64(len(v.rendered)))
	})
	return v.rendered
}

// sizedAsBefore is an empty buffer with room for an exposition of the size
// noted, and a sixteenth more for values that got longer since.
func sizedAsBefore(noted *atomic.Int64) []byte {
	size := noted.Load()
	return make([]byte, 0, size+size/16)
}

// read is the view's series for one read: the view's own when none is
// aged, else a copy with each age as of now. The view's series are shared
// between reads and never changed.
func (v *staticTargetsView) read(s *Server, now time.Time) model.MetricSet {
	if len(v.aged) == 0 {
		return v.merged
	}
	out := model.MetricSet{Metrics: make([]model.Metric, len(v.merged.Metrics))}
	copy(out.Metrics, v.merged.Metrics)
	s.staticMu.Lock()
	for _, a := range v.aged {
		if fetched, ok := s.staticFetched[a.target]; ok {
			out.Metrics[a.index].Value = max(now.Sub(fetched).Seconds(), 0)
		}
	}
	s.staticMu.Unlock()
	return out
}

// withResultAge is set with its http_exporter_result_age_seconds set to age,
// in a copy of its series, so the stored result is left as it was.
func withResultAge(set model.MetricSet, age time.Duration) model.MetricSet {
	out := model.MetricSet{Metrics: make([]model.Metric, len(set.Metrics))}
	copy(out.Metrics, set.Metrics)
	for i := range out.Metrics {
		if out.Metrics[i].Name == resultAgeMetric {
			out.Metrics[i].Value = max(age.Seconds(), 0)
		}
	}
	return out
}

// namedSet is a target's result; labelled when its series already carry
// static_target, as the stored results do.
type namedSet struct {
	name     string
	set      model.MetricSet
	labelled bool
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
	// exactly the named targets' part of an unfiltered read. The merge is
	// kept between scrapes (currentStaticView), so most reads only write it.
	view := s.currentStaticView()
	if names == nil && view.keepsRendering() {
		format := negotiateFormat(r.Header.Get("Accept"))
		format.escaping = ""
		rendered := view.rendering(s, format.openMetrics)
		w.Header().Set("Content-Type", format.contentType())
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Add("Vary", "Accept")
		_, _ = w.Write(rendered) //nolint:gosec // G705: text/plain with nosniff, never rendered as HTML
		return
	}
	merged := view.read(s, time.Now())
	if names != nil {
		kept := make([]model.Metric, 0, len(merged.Metrics))
		for _, m := range merged.Metrics {
			if names[m.Labels[config.StaticTargetLabel]] {
				kept = append(kept, m)
			}
		}
		merged.Metrics = kept
	}
	writeMetricSet(w, r, &merged, view.utf8Names)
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

// mergeStaticTargets puts the targets' results into one exposition. Every
// series is labelled with its target, and each family's series are together,
// as the text format requires, in the order the families first appear. If a
// target exports a family with another type than an earlier target, the
// family is left out for that target and logged, since one family cannot have
// two types. The same holds for a family named like a series of an earlier
// target's histogram or summary, and for a histogram or summary with a series
// named like an earlier target's family (errFamilyNameClash). The rest of
// both targets is served.
func (s *Server) mergeStaticTargets(results []namedSet) model.MetricSet {
	clashes := map[subjectKey]staticClash{}
	type family struct {
		typ     model.MetricType
		metrics []model.Metric
	}
	families := map[string]*family{}
	// derived is, for the name of every series of a histogram or summary
	// on the endpoint, the family it is a series of.
	derived := map[string]string{}
	// A name can be as long as its collector's
	// limits.max_metric_name_length allows, and the operator may raise that.
	// So the lines show it the way an error shows a name (model.ShownName).
	// The clash is remembered under the whole name, so two names that start
	// alike are two clashes.
	leftOut := func(target string, m model.Metric, clash error, attrs ...any) {
		key := staticClashKey(target, m.Name)
		clashes[key] = staticClash{target: target, metric: m.Name}
		s.failures.failed(s.logger, slog.LevelWarn, key,
			"static target metric left out of the static targets endpoint", "exposition", clash,
			append([]any{"target", target, "metric", model.ShownName(m.Name), "type", string(m.Type)}, attrs...)...)
	}
	var order []string
	for _, result := range results {
		set := result.set
		if !result.labelled {
			set = withStaticTargetLabel(set, result.name)
		}
		for _, m := range set.Metrics {
			f := families[m.Name]
			if f == nil {
				// A family new to the endpoint: its name, and the names
				// of its series, must be nobody else's.
				if owner, taken := derived[m.Name]; taken {
					leftOut(result.name, m, errFamilyNameClash, "clashes_with", model.ShownName(owner), "type_in_use", string(families[owner].typ))
					continue
				}
				clash := ""
				for _, name := range derivedSeriesNames(m.Name, m.Type) {
					if _, taken := families[name]; taken {
						clash = name
						break
					}
				}
				if clash != "" {
					leftOut(result.name, m, errFamilyNameClash, "clashes_with", model.ShownName(clash), "type_in_use", string(families[clash].typ))
					continue
				}
				f = &family{typ: m.Type}
				families[m.Name] = f
				order = append(order, m.Name)
				for _, name := range derivedSeriesNames(m.Name, m.Type) {
					derived[name] = m.Name
				}
			}
			if f.typ != m.Type {
				leftOut(result.name, m, errFamilyTypeClash, "type_in_use", string(f.typ))
				continue
			}
			f.metrics = append(f.metrics, m)
		}
	}
	s.settleStaticClashes(clashes, results)
	series := 0
	for _, f := range families {
		series += len(f.metrics)
	}
	out := model.MetricSet{Metrics: make([]model.Metric, 0, series)}
	for _, name := range order {
		out.Metrics = append(out.Metrics, families[name].metrics...)
	}
	return out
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
func (s *Server) settleStaticClashes(clashes map[subjectKey]staticClash, results []namedSet) {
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
