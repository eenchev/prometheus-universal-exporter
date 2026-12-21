package exporter

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The collectors page at /collectors lists each collector with a form that
// probes a target through it. The form takes what the collector takes from
// a probe: the target, its request parameters, the headers it forwards and,
// when it forwards the probe's Authorization, a credential for the target.
//
// The page's script sends the form: it calls /probe and shows the answer in
// place. That way a credential reaches the target without being written
// into a URL. It travels as the probe's Authorization header, the way
// Prometheus sends a monitor's. The fields have no name, so without the
// script the form still probes, as a plain GET of /probe, but leaves the
// credential out rather than put it in the address bar and the history.
// Forwarded headers are probe parameters, header_<name>, as Prometheus sends
// them too, so they are not for secrets. A credential held by the
// collector's own configuration is used by the exporter itself. The page
// says it is there, never what it is.

type collectorEntry struct {
	Name, RequestType, Transform string
	// TargetRequired is whether a probe must name a target; a collector whose
	// request type reads a fixed source may leave it out.
	TargetRequired bool
	// TargetLabel and TargetHint are what the form asks for as the target
	// (targetHint).
	TargetLabel, TargetHint string
	// NoTarget is a collector whose type takes no target: the field is
	// offered disabled.
	NoTarget bool
	// Params are the parameters the configuration names, a row each, and
	// OtherParams the names of the others the type takes from a probe,
	// offered as names to choose, but for the headers, which have fields of
	// their own (ForwardHeaders).
	Params      []fetch.RequestParam
	OtherParams []string
	// Credentials names the credentials the collector's configuration sends
	// the target, without their values.
	Credentials          []string
	ForwardAuthorization bool
	ForwardHeaders       []string
	// Chain says what a collector with request.then asks per trip: its
	// steps, and the requests its last trip sent; "" for another.
	Chain string
}

type collectorsPage struct {
	// Chrome is the bar at the top of the page (pagechrome.go).
	Chrome     pageChrome
	Collectors []collectorEntry
	// ProbeTimeoutSeconds is the timeout a form starts with, sent as the
	// scrape timeout Prometheus would send, and MaxTimeoutSeconds the most
	// it may be (pageTimeouts).
	ProbeTimeoutSeconds, MaxTimeoutSeconds float64
	// Debug links each collector into the debug page, --web.debug at edit or
	// full (debugpage.go); DebugTarget, at full, carries the form's target
	// with the link.
	Debug, DebugTarget bool
	// FromAllocator is where the collectors came from in allocator mode,
	// nil when they are the configuration file's (allocatormode.go).
	FromAllocator *configSource
}

// pageProbeTimeoutSeconds is the timeout the collectors page's forms start
// with: as long as a typical scrape timeout, and far shorter than
// --probe.default-timeout, which bounds a probe sent without the page's
// script.
const pageProbeTimeoutSeconds = 10

// pageTimeouts is what a page's timeout starts with and the most it may be,
// in seconds: a probe is given no longer than --probe.max-timeout, so a
// longer one would be cut short without a word. It is never below the
// field's minimum of a second.
func (s *Server) pageTimeouts() (start, most float64) {
	most = max(s.maxProbeTimeout.Seconds(), 1)
	return min(pageProbeTimeoutSeconds, most), most
}

// configuredCredentials names the credentials c's configuration sends its
// target.
func configuredCredentials(c *model.Collector) []string {
	var out []string
	r := c.Request
	if r.BasicAuth != nil {
		out = append(out, "basic auth from the configuration")
	}
	if r.BasicAuthFile != nil {
		out = append(out, "basic auth read from files")
	}
	if r.BearerToken != "" {
		out = append(out, "a bearer token from the configuration")
	}
	if r.BearerTokenFile != "" {
		out = append(out, "a bearer token read from a file")
	}
	if r.TLS.CertFile != "" {
		out = append(out, "a TLS client certificate")
	}
	return out
}

// targetHint names what a target of the collector is and says the forms it
// takes, as its request type says them (fetch.RequestType.TargetHint), and
// whether it may be left out.
func targetHint(c *model.Collector, required bool) (label, hint string) {
	prompt := fetch.TargetPromptOf(c)
	switch {
	case prompt.None:
		return "Target", "none: leave it out"
	case prompt.Label == "":
		prompt.Label, prompt.Hint = "Target", "target"
	}
	if !required {
		prompt.Hint += " (optional)"
	}
	return prompt.Label, prompt.Hint
}

func (s *Server) collectorsHandler(w http.ResponseWriter, _ *http.Request) {
	cfg := s.manager.Get()
	start, most := s.pageTimeouts()
	page := collectorsPage{Chrome: s.chromeFor(pageCollectors), ProbeTimeoutSeconds: start, MaxTimeoutSeconds: most, Debug: s.debug != DebugOff, DebugTarget: s.debug == DebugFull, FromAllocator: s.configSourceOf()}
	for i := range cfg.Collectors {
		c := &cfg.Collectors[i]
		required := errors.Is(fetch.CheckTarget(c, "", false), fetch.ErrMissingTarget)
		label, hint := targetHint(c, required)
		_, others := debugParamsOf(c)
		others = slices.DeleteFunc(others, func(name string) bool { return strings.HasPrefix(name, "header_") })
		page.Collectors = append(page.Collectors, collectorEntry{
			Name: c.Name, RequestType: c.Request.Type, Transform: c.Transform.Type,
			TargetRequired:       required,
			TargetLabel:          label,
			NoTarget:             fetch.TargetPromptOf(c).None,
			TargetHint:           hint,
			Params:               fetch.RequestParams(c),
			OtherParams:          others,
			Credentials:          configuredCredentials(c),
			ForwardAuthorization: c.Request.ForwardAuthorization,
			ForwardHeaders:       forwardableHeaders(c.Request),
			Chain:                s.chainSummary(c),
		})
	}
	s.renderPage(w, collectorsTemplate, page)
}

var collectorsTemplate = pageTemplate("collectors", page("collectors.html"))

// chainSummary is what the collectors page says of c's chain: how many
// requests make it, and how many its last trip sent, fan-out items
// included; "" for a collector without request.then.
func (s *Server) chainSummary(c *model.Collector) string {
	steps := fetch.CollectorPolicy(c).Chain
	if steps == nil {
		return ""
	}
	summary := fmt.Sprintf("a chain of %d requests", len(steps)+1)
	if trip, ok := s.chains.ofCollector(c.Name); ok {
		summary += fmt.Sprintf("; the last trip sent %d requests", trip.requests())
	}
	return summary
}
