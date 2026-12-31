package exporter

import (
	"html/template"
	"maps"
	"strings"

	"github.com/eenchev/prometheus-universal-exporter/internal/pagekit"
	"github.com/eenchev/prometheus-universal-exporter/internal/statusviews"
)

// Every HTML page of the exporter (the landing page, the collectors page
// and the status page among them) is framed the same way: the bar at the
// top (pageChrome), the stylesheet (pageStyle) in the theme chosen in
// the bar (themeHead), and the headers renderPage sets. From any page, the
// bar leads back to the landing page and to every other page, so no page is
// a dead end. A page added later gets the bar just by being rendered:
// renderPage takes only data that carries a bar (framedPage).

// pageChrome is the app shell of a page: the top bar and the sidebar. Home
// is the landing page as a link relative to the page, "./" on the landing
// page itself, which the logo and the name lead to. Links are the pages,
// the sections of the top bar: Overview, Status and Collectors, with the
// current one marked. Endpoints are what the sidebar links under Endpoints: the
// exporter's machine-readable answers. Docs is the documentation, which
// the sidebar links under Help.
// Dangerous is web.ui.debug: dangerous, which every page's bar warns of, as
// the Collectors page's playground then runs Python and reads the server's files.
type pageChrome struct {
	Home      string
	Links     []chromeLink
	Endpoints []chromeLink
	// Insights is what the sidebar links under Insights: the status page's
	// views that the configuration has collectors for (statusviews.go).
	Insights []chromeLink
	// OTLP is what the sidebar links under OTLP: the endpoint test's page,
	// with web.ui.debug on and OTLP export enabled with an endpoint.
	OTLP []chromeLink
	// Help is what the sidebar links under Help before Docs, the
	// documentation: the endpoints page.
	Help      []chromeLink
	Docs      string
	Dangerous bool
}

// chromeLink is a page the bar links, Current on the page itself.
type chromeLink struct {
	Label, Href string
	Current     bool
}

// framedPage is what renderPage renders: a page's data, which carries its
// bar as its Chrome field, where the template places it.
type framedPage interface{ frame() pageChrome }

func (p landingPage) frame() pageChrome      { return p.Chrome }
func (p collectorsPage) frame() pageChrome   { return p.Chrome }
func (p staticStatusPage) frame() pageChrome { return p.Chrome }

// The pages a bar names, by the path each is served at.
const (
	pageHome       = "/"
	pageCollectors = "/collectors"
)

// chromeFor is the bar of the page served at path. Its links are relative to
// that path, like every link of the pages, so they work behind a reverse
// proxy that serves the exporter under a path of its own. The status page is
// under the static targets path, one or more segments down.
func (s *Server) chromeFor(path string) pageChrome {
	up := rootLink(path)
	prefix := up
	if prefix == "./" {
		prefix = ""
	}
	link := func(label, endpoint string) chromeLink {
		return chromeLink{Label: label, Href: prefix + relativeLink(endpoint), Current: endpoint == path}
	}
	chrome := pageChrome{Home: up, Docs: landingDocs, Dangerous: s.playgroundUnbound()}
	chrome.Links = append(chrome.Links, chromeLink{Label: "Overview", Href: up, Current: path == pageHome})
	chrome.Links = append(chrome.Links, link("Status", s.staticTargetsStatusEndpoint()), link("Collectors", pageCollectors))
	if s.debugLevel() != DebugOff {
		// The endpoint test's page is linked only while there is an
		// endpoint to test.
		if otlp := s.manager.Get().OTLP; otlp.Enabled && otlp.Endpoint != "" {
			chrome.OTLP = []chromeLink{link("Test the endpoints", debugOTLPPagePath)}
		}
	}
	status := link("Status as JSON", s.staticTargetsStatusEndpoint())
	status.Href += "?format=json"
	status.Current = false
	chrome.Endpoints = []chromeLink{
		link("Static targets", s.staticTargetsEndpoint()), status,
		link("Self-metrics", s.selfMetricsEndpoint()), link("Health", "/health"), link("Ready", "/ready"),
	}
	if s.allocatorStatus == nil {
		chrome.Insights = statusViewLinks(s.manager.Get().Collectors, link("Status", s.staticTargetsStatusEndpoint()).Href)
	}
	chrome.Help = []chromeLink{link("Endpoints", pageEndpoints)}
	return chrome
}

// chromeTemplate is the shell, which each page's template places first in
// its body as {{template "chrome" .Chrome}}, then its main element, then
// {{template "chromeEnd"}}, which closes the shell and runs its script.
var chromeTemplate = pagekit.Fill(pageFile("chrome.html"), map[string]string{
	"themeToggle": pagekit.ThemeToggle, "logo": pagekit.LogoImage, "shellScript": pagekit.ShellScript,
	"pageSwitch": pagekit.PageSwitch, "prefetch": pagekit.Prefetch,
})

// The theme is chosen in the top bar of every page, as on the allocator's
// pages (pagekit). themeHead applies the stored choice before the page is
// first drawn, and the theme button, in the bar, changes it. The status
// page's refresh swaps in only its content and keeps the theme.
const themeHead = pagekit.ThemeHead

// pageIcon is the pages' browser-tab icon, the project's logo as a data:
// URL (pagekit.Icon), which no request of the browser needs the exporter's
// Basic Auth for.
var pageIcon = pagekit.Icon

// pageFuncs are the functions the pages' templates may call.
var pageFuncs = func() template.FuncMap {
	funcs := template.FuncMap{"lastError": statusLastError, "duration": pagekit.DurationText,
		"underscored": func(s string) []string { return strings.SplitAfter(s, "_") }}
	maps.Copy(funcs, statusviews.Funcs)
	return funcs
}()

// pageTemplate parses a page's template, text, with the bar it places and
// the templates of statusviews.
func pageTemplate(name, text string) *template.Template {
	t := template.Must(template.New(name).Funcs(pageFuncs).Parse(chromeTemplate))
	return template.Must(template.Must(t.Parse(statusviews.Templates)).Parse(text))
}
