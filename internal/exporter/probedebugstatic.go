package exporter

import (
	"fmt"
	"net/http"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// staticDebugVerdict is what a static target's scrape would have published,
// as scrapeStaticTarget would publish it, and its series with the target's
// labels, as the endpoint serves them.
func (s *Server) staticDebugVerdict(result collected, p debugProbe) (string, *model.MetricSet) {
	labelled := func(set model.MetricSet) *model.MetricSet {
		out := withStaticTargetLabel(withTargetLabels(set, p.static.Labels), p.static.Name)
		return &out
	}
	var reason string
	switch {
	case result.aborted:
		return "nothing: the scrape was cancelled", nil
	case result.metric != "":
		reason = fmt.Sprintf("metric %s failed: %v", result.metric, result.err)
	case result.refused:
		reason = fmt.Sprintf("collector %s refused the target: %v", p.collector.Name, result.err)
	case result.failed():
		reason = fmt.Sprintf("%s failed: %v", result.stage, result.err)
	case result.carriedOn:
		return "target up 1 with no series: a stage failed and error_handling carried on", nil
	default:
		return fmt.Sprintf("target up 1 with %d series", len(result.answer.Metrics)) + partialNote(result.answer), labelled(result.answer)
	}
	if result.unauthorized {
		return "target up 0: " + reason + " (no stale result: the target refused the credential)", nil
	}
	if result.refused {
		return "target up 0: " + reason + " (no stale result: the target policy refused the target)", nil
	}
	if model.StaleIfError(p.collector) > 0 && p.staleKey != "" {
		now := time.Now()
		if cached, fetched, found := s.cache.GetStale(p.staleKey, p.budget, now); found {
			if answer, err := withFreshness(cached, p.collector, true, fetched, now); err == nil {
				return fmt.Sprintf("target up 0 with the last good result, %s old, marked stale (cache.stale_if_error): %s",
					now.Sub(fetched).Round(time.Second), reason), labelled(answer)
			}
		}
	}
	return "target up 0: " + reason, nil
}

// serveStaticTargetDebug answers /static-targets?debug=<name>: one scrape of
// the static target of that name, as its schedule would make it, reported as
// a debug probe is. It publishes nothing: the endpoint keeps serving the
// target's last scheduled result.
func (s *Server) serveStaticTargetDebug(w http.ResponseWriter, r *http.Request, name string) {
	p, code, err := s.staticDebugProbe(name)
	if err != nil {
		// A credential file that cannot be read is the scrape's failure, as
		// it is when the schedule scrapes; a name is the caller's mistake.
		result := debugInvalid
		if code >= http.StatusInternalServerError {
			result = debugFailure
		}
		s.countDebugRun(debugKindStatic, result)
		http.Error(w, err.Error(), code)
		return
	}
	p.kind = debugKindStatic
	s.serveDebugProbe(w, r, p)
}

// staticDebugProbe resolves a scrape of the static target named name, as its
// schedule would make it, for a debug scrape or a Collectors page's run on it; it
// says with which status to refuse a name it cannot.
func (s *Server) staticDebugProbe(name string) (debugProbe, int, error) {
	// The target and its collector are read together, as its scrape reads
	// them, along with the generation of the configuration they are in
	// (followedInForce). That generation says, below, under whose worker
	// statistics the scrape's scripts count. If it were asked for after the
	// target's credential files are read, a reload in between would make it
	// that of another configuration, or of none: the scripts of a collector the
	// reload kept would then be counted under no collector, in its own worker.
	followed := s.followedInForce()
	cfg := followed.config
	target, c := staticDebugTarget(followed, name)
	if target == nil {
		return debugProbe{}, http.StatusNotFound, fmt.Errorf("no static target is named %q", name)
	}
	if c == nil {
		return debugProbe{}, http.StatusNotFound, fmt.Errorf("static target %q references unknown collector %q", target.Name, target.Collector)
	}
	headers, err := fetch.TargetHeaders(target)
	if err != nil {
		return debugProbe{}, http.StatusInternalServerError, fmt.Errorf("static target %q: %w", target.Name, err)
	}
	overrides := fetch.TargetOverrides(target)
	p := debugProbe{
		upstreamProbe: upstreamProbe{
			collector: c, target: target.Target, logTarget: fetch.DisplayTarget(c, target.Target),
			overrides: overrides, forwarded: headers,
			budget: time.Duration(target.Interval), budgetSource: budgetFromInterval,
		},
		method: fetch.RequestMethodFor(c, overrides),
		static: target, generation: followed.generation,
	}
	if label, err := fetch.RequestLabelFor(target.Target, c, overrides); err == nil {
		p.requestURL = label
	}
	if model.UsesCache(c) || c.FailureBackoff != nil {
		key := s.probeCacheKey(cfg, c, target.Target, targetCacheQuery(target), headers, targetOwnRequest(target)...)
		if model.UsesCache(c) {
			p.staleKey = key
		}
		if c.FailureBackoff != nil {
			p.backoffKey = key
		}
	}
	return p, 0, nil
}

// staticDebugTarget is the static target of followed named name (the first so
// named, or nil when its file has none), and the collector of followed's
// configuration that it references (nil when the configuration has none of
// that name). The target is the one in the file in force, not a copy. Going
// through the targets by value copied each of them to the heap, because its
// pointer was kept. For 10,000 targets that took milliseconds before the one
// asked for was found. Nothing the debug scrape does with it writes to it.
// The collector is found where followed keeps its place
// (followedConfig.collectorOf), as a scrape finds it, without going through
// the collectors.
func staticDebugTarget(followed *followedConfig, name string) (*model.StaticTarget, *model.Collector) {
	targets := staticTargetsOf(followed.targets)
	for i := range targets {
		if targets[i].Name == name {
			return &targets[i], followed.collectorOf(followed.config, targets[i].Collector)
		}
	}
	return nil, nil
}
