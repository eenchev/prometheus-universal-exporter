package exporter

import "net/http"

// The endpoints page, linked under Help in every page's sidebar, says what
// each endpoint of the exporter does: its pages and the answers it gives to
// Prometheus and to scripts.

// pageEndpoints is the path of the endpoints page.
const pageEndpoints = "/endpoints"

type endpointsPage struct {
	// Chrome is the bar at the top of the page (pagechrome.go).
	Chrome pageChrome
	// SelfMetricsPath, StaticTargetsPath and StatusPath are the paths the
	// exporter serves them at, and the Hrefs the same as relative links.
	SelfMetricsPath, SelfMetricsHref     string
	StaticTargetsPath, StaticTargetsHref string
	StatusPath, StatusHref               string
	// Lifecycle is --web.enable-lifecycle, and Debug web.ui.debug at edit
	// or full.
	Lifecycle, Debug bool
}

func (p endpointsPage) frame() pageChrome { return p.Chrome }

var endpointsTemplate = pageTemplate("endpoints", page("endpoints.html"))

func (s *Server) endpointsHandler(w http.ResponseWriter, _ *http.Request) {
	s.renderPage(w, endpointsTemplate, endpointsPage{
		Chrome:          s.chromeFor(pageEndpoints),
		SelfMetricsPath: s.selfMetricsEndpoint(), SelfMetricsHref: relativeLink(s.selfMetricsEndpoint()),
		StaticTargetsPath: s.staticTargetsEndpoint(), StaticTargetsHref: relativeLink(s.staticTargetsEndpoint()),
		StatusPath: s.staticTargetsStatusEndpoint(), StatusHref: relativeLink(s.staticTargetsStatusEndpoint()),
		Lifecycle: s.lifecycle, Debug: s.debugLevel() != DebugOff,
	})
}
