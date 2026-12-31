package exporter

import (
	"bytes"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/config"
	"github.com/eenchev/prometheus-universal-exporter/internal/discovery"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// The exporter's HTML pages are the landing page at / and the collectors
// page (collectorspage.go). The landing page, as Prometheus exporters
// usually have, says what is running and links the endpoints. On the
// collectors page a target can be probed by hand through each collector.
// Both read the configuration in force, so a reload shows on the next visit.
// Both list the collectors, so they are protected like /probe when the
// exporter's Basic Auth is on.

// landingDocs is where the pages point for documentation.
const landingDocs = "https://github.com/eenchev/prometheus-universal-exporter"

// pageStyle is the pages' shared stylesheet (pagekit.Style), with the
// style of a cell's long text (longtext.go).
var pageStyle = pagekit.Style + statusviews.LongStyle

// landingChanges is a row of the landing page's table of what the last
// reload changed: what of, how, how many, the names it gives and how many
// more it only counts.
type landingChanges struct {
	What, How   string
	Count, More int
	Names       []string
}

// landingInForce is a row of the landing page's table of what is in force:
// the collectors or the static targets, how many, the first
// landingInForceNamed names, how many more it only counts, and where to see
// them all.
type landingInForce struct {
	What  string
	Count int
	Names []string
	More  int
	Href  string
}

// landingInForceNamed bounds the names a row of the in-force table gives.
const landingInForceNamed = 40

// inForceRow is the in-force table's row of names, of what, listed whole at
// href.
func inForceRow(what, href string, names []string) landingInForce {
	shown := names[:min(len(names), landingInForceNamed)]
	return landingInForce{What: what, Count: len(names), Names: shown, More: len(names) - len(shown), Href: href}
}

// landingStyle is the landing page's own: the table of what the last reload
// changed, a list a row, laid out as the status page's tables are.
var landingStyle = pageFile("landing.css")

// pagePolicy is the pages' Content-Security-Policy (pagekit.Policy).
const pagePolicy = pagekit.Policy

// renderPage executes t with data, a page with its bar (pagechrome.go), and
// writes it as HTML. The page is rendered whole before anything is written,
// so a failure is a clean 500 rather than half a page.
func (s *Server) renderPage(w http.ResponseWriter, t *template.Template, data framedPage) {
	s.renderHTML(w, t, data)
}

// renderFragment is renderPage for a part of a page, which a page's script
// swaps in, and which has no bar of its own.
func (s *Server) renderFragment(w http.ResponseWriter, t *template.Template, data any) {
	s.renderHTML(w, t, data)
}

// renderHTML is renderPage and renderFragment.
func (s *Server) renderHTML(w http.ResponseWriter, t *template.Template, data any) {
	var body bytes.Buffer
	if err := t.Execute(&body, data); err != nil {
		s.logger.Error("rendering a page failed", "page", t.Name(), "error", err)
		http.Error(w, "the page could not be rendered", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The pages list the configuration in force; a cached copy would not.
	w.Header().Set("Cache-Control", "no-store")
	// The collectors page takes target credentials, so no other site may
	// frame the pages and steer what is typed into them. The policy also
	// keeps the pages to what they are: their own inline style and script,
	// requests to the exporter itself, and forms sent nowhere else.
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", pagePolicy)
	// The page is HTML whatever a browser would sniff of it, and its links
	// to the documentation tell no other site the exporter's address and
	// the query, such as a Collectors page's target.
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_, _ = w.Write(body.Bytes())
}

// The pages link to each other and to the endpoints relatively — collectors,
// probe, not /collectors, /probe — so they keep working behind a reverse proxy
// that serves the exporter under a path of its own, such as /exporter/. The
// paths shown as text stay absolute: they are what the exporter answers.

type landingPage struct {
	// Chrome is the bar at the top of the page (pagechrome.go).
	Chrome                       pageChrome
	Version, Revision, GoVersion string
	SelfMetricsPath              string
	// SelfMetricsHref and StaticTargetsHref are the paths as relative links.
	SelfMetricsHref, StaticTargetsHref string
	Lifecycle                          bool
	// Debug says the collectors page has the debug tools, web.ui.debug at
	// edit or full.
	Debug                bool
	Collectors           int
	StaticTargetsPath    string
	StaticTargets        int
	StaticTargetsViaOTLP int
	// StaticTargetsFailing is how many of them failed their last scrape.
	StaticTargetsFailing int
	// OTLP is how the OTLP exports are going, as the status page has it.
	OTLP otlpStatusSection
	// StatusPath and StatusHref are the status page
	// (statictargetstatus.go), always linked: it has the recent probes.
	StatusPath, StatusHref string
	// Reloaded says a reload has put something in force since the exporter
	// started; ReloadedAt is when the last did, and ReloadChanges what it
	// changed (config.ReloadSummary).
	Reloaded                  bool
	ReloadedAt, ReloadChanges string
	// ReloadLists are those changes a list a row, and none when the reload
	// changed nothing.
	ReloadLists []landingChanges
	// Refused are the files whose last reload was refused, so that what is
	// in force is older than what they hold. Empty in allocator mode, whose
	// tile says so itself (configSource.ReloadError).
	Refused []landingRefused
	// InForce is what the configuration in force holds, a row for the
	// collectors and one for the static targets, shown beside what the last
	// reload changed.
	InForce []landingInForce
	// FromAllocator is where the configuration came from in allocator
	// mode, nil when it is the files' (allocatormode.go).
	FromAllocator *configSource
	// Discovery is what the static target file in force discovers, nil
	// when it discovers nothing.
	Discovery *landingDiscovery
	// SelfMetrics is the card of the self-metric groups in force.
	SelfMetrics *landingSelfMetrics
}

// landingRefused is a file whose last reload was refused, as a sentence names
// it, and when. Why is left to the log: an error may quote what the file holds.
type landingRefused struct{ What, At string }

// refusedReloads are the files whose last reload was refused.
func (s *Server) refusedReloads() []landingRefused {
	var refused []landingRefused
	for _, r := range s.manager.Reloads.Rejections() {
		what := "configuration"
		if r.File == config.ReloadFileStaticTargets {
			what = "static target file"
		}
		refused = append(refused, landingRefused{What: what, At: r.At.UTC().Format(time.RFC3339)})
	}
	return refused
}

// landingDiscovery is the landing page's summary of discovery: how many
// discovered_targets entries ask how many discovery sources, how many rules
// there are, the targets they make, which sources or observers are failing
// (a few named, More counted), how many have not answered yet, and how many
// targets were left out.
type landingDiscovery struct {
	Entries, Sources, Rules   int
	Targets, Waiting, LeftOut int
	Failing                   []string
	More                      int
}

// landingFailingShown bounds the failing sources the landing page names.
const landingFailingShown = 5

// discoverySummary is the landing page's discovery summary of f, nil when
// f discovers nothing.
func (s *Server) discoverySummary(f *model.StaticTargetFile) *landingDiscovery {
	if f == nil || len(f.Discovered) == 0 && f.Rules == nil {
		return nil
	}
	d := &landingDiscovery{Entries: len(f.Discovered), Targets: len(config.TargetOrigins(f))}
	var failing []string
	sources, leftOut := s.manager.DiscoveryStatus()
	d.LeftOut, d.Rules = len(leftOut), len(s.manager.RulesStatus())
	for _, src := range sources {
		if src.Kind == discovery.FileStatic {
			d.Sources++
		}
		switch src.Result {
		case discovery.ResultFailing:
			failing = append(failing, sourceName(src))
		case discovery.ResultPending:
			d.Waiting++
		}
	}
	d.Failing = failing[:min(len(failing), landingFailingShown)]
	d.More = len(failing) - len(d.Failing)
	return d
}

var landingTemplate = pageTemplate("landing", page("landing.html"))

func (s *Server) landingHandler(w http.ResponseWriter, _ *http.Request) {
	cfg, file := s.manager.InForce()
	build := BuildVersion()
	page := landingPage{
		Chrome:  s.chromeFor(pageHome),
		Version: build.Version, Revision: build.Revision, GoVersion: build.GoVersion,
		SelfMetricsPath:   s.selfMetricsEndpoint(),
		SelfMetricsHref:   relativeLink(s.selfMetricsEndpoint()),
		StaticTargetsHref: relativeLink(s.staticTargetsEndpoint()),
		Lifecycle:         s.lifecycle,
		Debug:             s.debugLevel() != DebugOff,
		Collectors:        len(cfg.Collectors),
		StaticTargetsPath: s.staticTargetsEndpoint(),
		StatusPath:        s.staticTargetsStatusEndpoint(),
		StatusHref:        relativeLink(s.staticTargetsStatusEndpoint()),
	}
	if last, ok := s.manager.LastReload(); ok {
		page.Reloaded = true
		page.ReloadedAt = last.At.UTC().Format(time.RFC3339)
		page.ReloadChanges = last.Changes
		for _, list := range last.Lists {
			page.ReloadLists = append(page.ReloadLists, landingChanges{
				What: strings.ToUpper(list.What[:1]) + list.What[1:], How: list.How,
				Count: list.Count, Names: list.Names, More: list.More(),
			})
		}
	}
	collectors := make([]string, 0, len(cfg.Collectors))
	for i := range cfg.Collectors {
		collectors = append(collectors, cfg.Collectors[i].Name)
	}
	var targets []string
	for _, target := range staticTargetsOf(file) {
		targets = append(targets, target.Name)
	}
	page.InForce = []landingInForce{inForceRow("Collectors", "collectors", collectors), inForceRow("Static targets", page.StatusHref, targets)}
	if page.FromAllocator = s.configSourceOf(); page.FromAllocator == nil {
		page.Refused = s.refusedReloads()
	}
	page.Discovery = s.discoverySummary(file)
	page.SelfMetrics = s.selfMetricsSummary(cfg, page.FromAllocator != nil)
	page.StaticTargets = len(staticTargetsOf(file))
	page.StaticTargetsFailing = s.failingStaticTargets(staticTargetsOf(file))
	for _, target := range staticTargetsOf(file) {
		if target.ExportViaOTLP {
			page.StaticTargetsViaOTLP++
		}
	}
	page.OTLP = s.otlpStatusSectionFor(cfg.OTLP, page.StaticTargetsViaOTLP, time.Now())
	s.renderPage(w, landingTemplate, page)
}

// relativeLink is path, an endpoint's absolute path, as a link relative to the
// pages, which are served at the root.
func relativeLink(path string) string { return strings.TrimPrefix(path, "/") }
