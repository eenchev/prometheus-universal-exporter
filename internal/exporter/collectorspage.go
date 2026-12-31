package exporter

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The collectors page at /collectors lists the configured collectors and
// opens one of them, ?collector=<name>, beside the list: a form that probes
// a target through it. The form takes what the collector takes from a
// probe: the target, its parameters, the headers it forwards and, when it
// forwards the probe's Authorization, a credential for the target.
//
// The page's script sends the form: it calls /probe and shows the answer in
// place. That way a credential reaches the target without being written
// into a URL. It travels as the probe's Authorization header, the way
// Prometheus sends a monitor's. Without the script, the collector opened
// has a plain form that GETs /probe, which leaves the credential out rather
// than put it in the address bar and the history. Forwarded headers are
// probe parameters, header_<name>, as Prometheus sends them too, so they
// are not for secrets. A credential held by the collector's own
// configuration is used by the exporter itself. The page says it is there,
// never what it is.
//
// web.ui.debug adds its tools to the same page, and none of them, nor their
// script, is in it with debugging off:
//
//   - at edit, the collector's YAML, the playground (a collector written on
//     the page, ?playground=1), and running either on a pasted response;
//   - at full, a debug run of the probe the form describes, and a debug
//     scrape of a static target (?static_target=<name> opens the page on
//     one, with its collector).
//
// A debug run (debugpage.go) shows the series a probe would answer, as a
// table and as text, and with OTLP on, what the next export would send of
// them; the requests, the response, the stages, the metric lint's advice,
// the log lines and the whole debug report. Nothing is probed or run until
// its button is pressed: a link on any page can name a collector and a
// target.

// collectorEntry is a collector as the page's list has it.
type collectorEntry struct {
	Name, RequestType, Transform string
	// Chain says what a collector with request.then asks per trip: its
	// steps, and the requests its last trip sent; "" for another.
	Chain string
}

type collectorsPage struct {
	// Chrome is the bar at the top of the page (pagechrome.go).
	Chrome     pageChrome
	Collectors []collectorEntry
	// Detail is whether the page opens on a collector or the playground,
	// rather than on the list alone.
	Detail bool
	// Unknown is the name the page's address gives that no collector has.
	Unknown string
	// ProbeTimeoutSeconds is the timeout a form starts with, sent as the
	// scrape timeout Prometheus would send, and MaxTimeoutSeconds the most
	// it may be (pageTimeouts).
	ProbeTimeoutSeconds, MaxTimeoutSeconds float64
	// FromAllocator is where the collectors came from in allocator mode,
	// nil when they are the configuration file's (allocatormode.go).
	FromAllocator *configSource
	// Chosen is the configured collector the page opens on, "" for the
	// list or the playground. ChosenYAML is that collector as the page shows
	// it with debugging on (debugcollector.go). ChosenCopy is what Edit a
	// copy puts in the playground instead, and ChosenCopyNote is what the
	// page says about it (debugcopy.go).
	Chosen, ChosenYAML         string
	ChosenCopy, ChosenCopyNote string
	// Forms are what the page asks for each collector, and Form that of the
	// one it opens on: Chosen, or the playground.
	Forms collectorForms
	Form  collectorForm
	// BasicAuth is whether the exporter asks for web.basic_auth, which the
	// probe's Copy as says to give.
	BasicAuth bool
	// Debug is web.ui.debug at edit or full, and Full at full, which offers
	// a debug run of a probe and of a static target's scrape.
	Debug, Full bool
	// Dangerous is web.ui.debug: dangerous: the playground runs Python, names
	// the server's files and probes a target with its own request.
	Dangerous bool
	// Example and ExampleBody are what the playground starts with.
	Example, ExampleBody string
	// StaticTargets are the static targets scraped through Chosen, which
	// the page offers to scrape, StaticTarget the one the page's address
	// names, and StaticNote how many there are, or why there is none, at
	// full.
	StaticTargets []debugStaticTarget
	StaticTarget  string
	StaticNote    string
	// OTLP offers the OTLP tab, with debugging on and otlp.enabled, OTLPLogs
	// its log records, with otlp.logs on too, and OTLPTraces its spans, with
	// otlp.traces on (debugotlp.go).
	OTLP, OTLPLogs, OTLPTraces bool
}

// collectorForms are the forms of each configured collector by name and,
// with debugging on, of the playground and of a playground of each request
// type the build has, by its name (collectorForm). The page's script reads
// them.
type collectorForms struct {
	Playground collectorForm            `json:"playground"`
	Types      map[string]collectorForm `json:"types,omitempty"`
	Collectors map[string]collectorForm `json:"collectors"`
}

// collectorForm is what the page asks for of a collector, based on its
// request type, so a form never asks a collector of another type for what
// an http collector takes:
//
//   - for a target: what the type takes as a target (fetch.TargetPromptOf),
//     or nothing if it takes none, the collector's probe parameters
//     (formParamsOf), and a credential when the collector forwards one;
//   - for a pasted response, with debugging on: the body; a Content-Type
//     where the decoder chooses by it; and a status and headers when the
//     answer is an HTTP response (fetch.AnswersHTTP).
//
// The page holds the form of each configured collector and of the
// playground. GET /debug/collector answers it again with the collector, so
// the form follows a reload.
type collectorForm struct {
	RequestType string `json:"request_type"`
	// Kind is the request type, the transform and the chain, as the page
	// says them under a configured collector's name.
	Kind string `json:"kind,omitempty"`
	// Answer is the body's placeholder (fetch.AnswerHintOf).
	Answer         string `json:"answer"`
	ContentType    bool   `json:"content_type,omitempty"`
	HTTPAnswer     bool   `json:"http_answer,omitempty"`
	TargetLabel    string `json:"target_label,omitempty"`
	TargetHint     string `json:"target_hint,omitempty"`
	TargetRequired bool   `json:"target_required,omitempty"`
	NoTarget       bool   `json:"no_target,omitempty"`
	// Params are the collector's own probe parameters, one row each.
	// OtherParams are the names of the other parameters it takes, offered as
	// names to choose (formParamsOf). Both are empty for a collector that
	// takes none.
	Params      []formParam `json:"params,omitempty"`
	OtherParams []string    `json:"other_params,omitempty"`
	// ForwardAuthorization asks for a credential for the target.
	ForwardAuthorization bool `json:"forward_authorization,omitempty"`
	// Credentials names the credentials the collector's configuration sends
	// the target, without their values.
	Credentials []string `json:"credentials,omitempty"`
	// KeepConnection offers a static target's debug run the connection kept
	// between scrapes (request.keep_connection).
	KeepConnection bool `json:"keep_connection,omitempty"`
	// ReadItem and ReadItemHint are what one of the things a scrape reads
	// is called, and an example (fetch.RequestType.ReadItem): a debug run may
	// read one alone. "" for a collector that reads its target whole.
	ReadItem     string `json:"read_item,omitempty"`
	ReadItemHint string `json:"read_item_hint,omitempty"`
}

// formParam is a {{param_<name>}} placeholder of a collector: its name,
// param_<name>, its default, and whether a probe must give it.
type formParam struct {
	Name     string `json:"name"`
	Default  string `json:"default"`
	Required bool   `json:"required,omitempty"`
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
	if b := r.BasicAuth; b != nil {
		switch {
		case b.UsernameFile != "" && b.PasswordFile != "":
			out = append(out, "basic auth read from files")
		case b.PasswordFile != "":
			out = append(out, "basic auth with its password read from a file")
		case b.UsernameFile != "":
			out = append(out, "basic auth with its username read from a file")
		default:
			out = append(out, "basic auth from the configuration")
		}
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

func (s *Server) collectorsHandler(w http.ResponseWriter, r *http.Request) {
	start, most := s.pageTimeouts()
	page := collectorsPage{
		Chrome: s.chromeFor(pageCollectors), ProbeTimeoutSeconds: start, MaxTimeoutSeconds: most, FromAllocator: s.configSourceOf(),
		Debug: s.debugLevel() != DebugOff, Full: s.debugLevel() >= DebugFull, Dangerous: s.playgroundUnbound(),
		Forms: collectorForms{Collectors: map[string]collectorForm{}},
	}
	// The collectors and the static targets in force, read together, as a
	// run reads them (prepareDebugRun, staticDebugProbe).
	followed := s.reconcile()
	cfg := followed.config
	query := r.URL.Query()
	asked := query.Get("collector")
	// A link that names a static target opens the page on that target's
	// collector, whatever collector the link also names. The page offers
	// only the static targets of the chosen collector.
	if named := query.Get("static_target"); page.Full && named != "" {
		if target, c := staticDebugTarget(followed, named); target != nil && c != nil {
			asked, page.StaticTarget = c.Name, target.Name
		}
	}
	for i := range cfg.Collectors {
		c := &cfg.Collectors[i]
		page.Collectors = append(page.Collectors, collectorEntry{Name: c.Name, RequestType: c.Request.Type, Transform: c.Transform.Type, Chain: s.chainSummary(c)})
		page.Forms.Collectors[c.Name] = s.configuredForm(c)
		if asked == c.Name && page.Chosen == "" && s.showChosen(&page, c) {
			page.Detail, page.Form = true, page.Forms.Collectors[c.Name]
		}
	}
	if asked != "" && page.Chosen == "" {
		page.Unknown = asked
	}
	// The page's Copy as says to give curl and Prometheus a credential when
	// the exporter asks for one; it is never given the credential itself.
	if auth := cfg.Web.BasicAuth; auth != nil && auth.Enabled {
		page.BasicAuth = true
	}
	if page.Debug {
		s.addDebugTools(r, &page, followed)
	}
	s.renderPage(w, collectorsTemplate, page)
}

// showChosen makes c the collector page opens on, with its YAML when
// debugging is on, and reports whether it did: a collector whose YAML
// cannot be shown is logged and not opened.
func (s *Server) showChosen(page *collectorsPage, c *model.Collector) bool {
	if !page.Debug {
		page.Chosen = c.Name
		return true
	}
	shown, err := shownCollectorYAML(c)
	copied, note := "", ""
	if err == nil {
		copied, note, err = copiedCollectorYAML(c, s.playgroundUnbound())
	}
	if err != nil {
		s.logger.Error("showing a collector on the collectors page failed", "collector", c.Name, "error", err)
		return false
	}
	page.Chosen, page.ChosenYAML, page.ChosenCopy, page.ChosenCopyNote = c.Name, shown, copied, note
	return true
}

// addDebugTools adds what web.ui.debug puts on the collectors page: the
// playground, and at full the static targets of the collector chosen.
func (s *Server) addDebugTools(r *http.Request, page *collectorsPage, followed *followedConfig) {
	page.Example, page.ExampleBody = debugExample, debugExampleBody
	page.Forms.Playground, page.Forms.Types = playgroundForm(), typeForms()
	if page.Chosen == "" {
		page.Form = page.Forms.Playground
		page.Detail = page.Unknown == "" && r.URL.Query().Has("playground")
	}
	if otlp := followed.config.OTLP; otlp.Enabled && otlp.Endpoint != "" {
		page.OTLP, page.OTLPLogs, page.OTLPTraces = true, otlpLogsOn(otlp), otlpTracesOn(otlp)
	}
	if !page.Full {
		return
	}
	page.StaticTargets = debugStaticTargets(followed, page.Chosen)
	switch {
	case page.FromAllocator != nil && page.Chosen != "" && len(page.StaticTargets) == 0:
		// Whether others scrape some, the page's script asks
		// (debugelsewhere.go).
		page.StaticNote = "No static targets on this exporter."
	case len(staticTargetsOf(followed.targets)) == 0:
		page.StaticNote = "No static target is configured."
	case page.Chosen != "" && len(page.StaticTargets) == 0:
		page.StaticNote = "No static target uses " + page.Chosen + "."
	case len(page.StaticTargets) == 1:
		page.StaticNote = "1 static target on this exporter."
	case len(page.StaticTargets) > 1:
		page.StaticNote = strconv.Itoa(len(page.StaticTargets)) + " static targets on this exporter."
	}
}

// HeaderParams are the header_<name> parameters of the headers the collector
// forwards, which the form without JavaScript asks for beside its own. The
// others are left out of it: that form sends a field left empty as an empty
// value, which /probe refuses of some, such as insecure_skip_verify.
func (f collectorForm) HeaderParams() []string {
	var headers []string
	for _, name := range f.OtherParams {
		if strings.HasPrefix(name, "header_") {
			headers = append(headers, name)
		}
	}
	return headers
}

// configuredForm is the form of a collector of the configuration in force,
// with what the page says of it beside.
func (s *Server) configuredForm(c *model.Collector) collectorForm {
	f := collectorFormOf(c)
	f.Kind = c.Request.Type + " · " + c.Transform.Type
	if chain := s.chainSummary(c); chain != "" {
		f.Kind += " · " + chain
	}
	f.Credentials = configuredCredentials(c)
	return f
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
		summary += fmt.Sprintf("; the last trip sent %d request%s", trip.requests(), model.Plural(trip.requests()))
	}
	return summary
}
